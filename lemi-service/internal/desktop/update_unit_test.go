package desktop

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/selfupdate"
	"github.com/gofrs/flock"
)

func TestUpdatePackageName(t *testing.T) {
	cases := []struct{ kind, arch, want string }{
		{installAppBundle, "arm64", "Lemi-0.3.0-macos-universal.dmg"},
		{installAppBundle, "amd64", "Lemi-0.3.0-macos-universal.dmg"},
		{installInstaller, "amd64", "Lemi-0.3.0-windows-x64-setup.exe"},
		{installInstaller, "arm64", "Lemi-0.3.0-windows-arm64-setup.exe"},
		{installPortable, "amd64", "Lemi-0.3.0-windows-x64-portable.zip"},
		{installPortable, "arm64", "Lemi-0.3.0-windows-arm64-portable.zip"},
		{installTarball, "amd64", "Lemi-0.3.0-linux-x64-portable.tar.gz"},
		{installTarball, "arm64", "Lemi-0.3.0-linux-arm64-portable.tar.gz"},
		{installDeb, "amd64", "lemi_0.3.0_amd64.deb"},
		{installDeb, "arm64", "lemi_0.3.0_arm64.deb"},
		{installRPM, "amd64", "lemi-0.3.0.x86_64.rpm"},
		{installRPM, "arm64", "lemi-0.3.0.aarch64.rpm"},
		{installTarball, "riscv64", ""},
		{"unknown", "amd64", ""},
	}
	for _, c := range cases {
		if got := updatePackageName(c.kind, "v0.3.0", c.arch); got != c.want {
			t.Errorf("%s/%s：%q，应为 %q", c.kind, c.arch, got, c.want)
		}
	}
	if updatePackageName(installTarball, "", "amd64") != "" {
		t.Error("没有版本号时不应有包名")
	}
	// 同一个 Release 里客户端安装包不能与服务器版的包只差大小写（不区分大小写的文件系统上会互相覆盖）
	for kind := range installKinds {
		for _, arch := range []string{"amd64", "arm64"} {
			c := updatePackageName(kind, "0.3.0", arch)
			for _, goos := range []string{"linux", "darwin", "windows"} {
				for _, goarch := range []string{"amd64", "arm64"} {
					if s := selfupdate.PackageName("0.3.0", goos, goarch); strings.EqualFold(c, s) {
						t.Errorf("客户端安装包 %s 与服务器版的 %s 只差大小写", c, s)
					}
				}
			}
		}
	}
	// 预发布版本：deb / rpm 文件名里用「.」（发布时把 build-linux.sh 写的「~」改掉，GitHub 会改写「~」）
	for kind, want := range map[string]string{installDeb: "lemi_0.3.0.beta.1_amd64.deb", installRPM: "lemi-0.3.0.beta.1.x86_64.rpm",
		installTarball: "Lemi-0.3.0-beta.1-linux-x64-portable.tar.gz"} {
		if got := updatePackageName(kind, "0.3.0-beta.1", "amd64"); got != want {
			t.Errorf("预发布 %s：%q，应为 %q", kind, got, want)
		}
	}
	for kind, oses := range map[string][]string{installAppBundle: {"darwin"}, installInstaller: {"windows"}, installPortable: {"windows"},
		installDeb: {"linux"}, installRPM: {"linux"}, installTarball: {"linux"}} {
		for _, goos := range []string{"darwin", "windows", "linux", "freebsd"} {
			if want := goos == oses[0]; kindFits(kind, goos) != want {
				t.Errorf("kindFits(%s, %s) 应为 %v", kind, goos, want)
			}
		}
	}
}

func TestInstallerArgs(t *testing.T) {
	log := `C:\Users\a b\AppData\Local\LemiDesktop\logs\update-setup.log`
	want := []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/CLOSEAPPLICATIONS", "/SP-", "/LOG=" + log}
	if got := installerArgs(log); !reflect.DeepEqual(got, want) {
		t.Fatalf("安装程序参数：%q", got)
	}
}

func TestHelperArgs(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	p := helperParams{data: "/d", kind: installInstaller, pkg: "/d/update/Lemi-0.3.0-windows-x64-setup.exe", sum: sum, ver: "0.3.0",
		target: "/opt/Lemi", relaunch: "/opt/Lemi/Lemi.exe", pids: []int{100, 200}}
	want := []string{"desktop-update", "--data", "/d", "--kind", "installer", "--package", "/d/update/Lemi-0.3.0-windows-x64-setup.exe",
		"--sha256", sum, "--version", "0.3.0", "--target", "/opt/Lemi", "--wait-pid", "100", "--wait-pid", "200", "--relaunch", "/opt/Lemi/Lemi.exe"}
	args := helperArgs(p)
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("替换程序参数：%q", args)
	}
	if runtime.GOOS == "windows" {
		return // 下面用的是 Unix 绝对路径
	}
	h, err := parseHelperArgs(args[1:])
	if err != nil {
		t.Fatal(err)
	}
	if h.data != p.data || h.kind != p.kind || h.pkg != p.pkg || h.sum != sum || h.ver != "0.3.0" || h.target != p.target ||
		h.relaunch != p.relaunch || !reflect.DeepEqual([]int(h.pids), p.pids) {
		t.Fatalf("解析回来不一致：%+v", h)
	}
	p.relaunch, p.pids = "", nil
	if h, err := parseHelperArgs(helperArgs(p)[1:]); err != nil || h.relaunch != "" || len(h.pids) != 0 {
		t.Fatalf("不重新打开、不等进程：%+v %v", h, err)
	}
	for _, bad := range [][]string{
		{"--data", "/d"},
		{"--data", "rel", "--kind", "tarball", "--package", "/p", "--sha256", sum, "--version", "1", "--target", "/t"},
		{"--data", "/d", "--kind", "tarball", "--package", "/p", "--sha256", sum, "--version", "1", "--target", "/t", "--wait-pid", "x"},
		{"--data", "/d", "--kind", "tarball", "--package", "/p", "--sha256", sum, "--version", "1", "--target", "/t", "extra"},
	} {
		if _, err := parseHelperArgs(bad); err == nil {
			t.Errorf("应拒绝：%q", bad)
		}
	}
}

func TestParseDesignatedRequirement(t *testing.T) {
	cases := map[string]string{
		"# designated => cdhash H\"12\" or cdhash H\"34\"\n":                                                                   `cdhash H"12" or cdhash H"34"`,
		"Executable=/A.app/Contents/MacOS/Lemi\ndesignated => identifier \"cn.lemonit.lemi\" and certificate leaf = H\"ab\"\n": `identifier "cn.lemonit.lemi" and certificate leaf = H"ab"`,
		"":              "",
		"designated =>": "",
	}
	for in, want := range cases {
		if got := parseDesignatedRequirement(in); got != want {
			t.Errorf("%q → %q，应为 %q", in, got, want)
		}
	}
}

func TestManualInstallCommand(t *testing.T) {
	p := "/home/a/.local/share/lemi-desktop/update/it's lemi_0.3.0_amd64.deb"
	q := shellQuote(p)
	if q != `'/home/a/.local/share/lemi-desktop/update/it'\''s lemi_0.3.0_amd64.deb'` {
		t.Fatalf("引号：%s", q)
	}
	for _, kind := range []string{installDeb, installRPM} {
		cmd := manualInstallCommand(kind, p)
		if !strings.HasPrefix(cmd, "sudo ") || !strings.HasSuffix(cmd, " "+q) {
			t.Errorf("%s 的命令：%s", kind, cmd)
		}
	}
}

func tarGzBytes(t *testing.T, hdrs []*tar.Header, bodies []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i, h := range hdrs {
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(bodies[i]))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte(bodies[i]))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestExtractArchive(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.tar.gz")
	_ = os.WriteFile(good, tarGzBytes(t, []*tar.Header{
		{Name: "Lemi-0.3.0-linux-x64/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "Lemi-0.3.0-linux-x64/Lemi", Typeflag: tar.TypeReg, Mode: 0o700},
		{Name: "Lemi-0.3.0-linux-x64/sub/README.md", Typeflag: tar.TypeReg, Mode: 0o644},
	}, []string{"", "ui", "readme"}), 0o644)
	out := filepath.Join(dir, "out")
	if err := extractArchive(good, false, out); err != nil {
		t.Fatal(err)
	}
	root := singleRoot(out)
	if filepath.Base(root) != "Lemi-0.3.0-linux-x64" {
		t.Fatalf("应去掉一层同名目录：%s", root)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "sub", "README.md")); string(b) != "readme" {
		t.Fatal("子目录里的文件")
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(filepath.Join(root, "Lemi")); st.Mode().Perm() != 0o755 {
			t.Fatalf("可执行文件的权限：%v", st.Mode())
		}
	}

	bad := []*tar.Header{
		{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "/abs/evil", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "a/../../evil", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "a/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		{Name: "a/hard", Typeflag: tar.TypeLink, Linkname: "a/x"},
	}
	for i, h := range bad {
		p := filepath.Join(dir, "bad.tar.gz")
		_ = os.WriteFile(p, tarGzBytes(t, []*tar.Header{h}, []string{"x"}), 0o644)
		dest := filepath.Join(dir, "bad", strings.Repeat("x", i+1))
		if err := extractArchive(p, false, dest); err == nil {
			t.Errorf("应拒绝 %s", h.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "evil")); err == nil {
		t.Fatal("文件跑到了解压目录外面")
	}

	// zip：Windows 上打的包用反斜杠、不带权限
	for i, name := range []string{`..\evil.exe`, `C:\evil.exe`, "/evil.exe"} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte("x"))
		_ = zw.Close()
		p := filepath.Join(dir, "bad.zip")
		_ = os.WriteFile(p, buf.Bytes(), 0o644)
		if err := extractArchive(p, true, filepath.Join(dir, "badzip", strings.Repeat("z", i+1))); err == nil {
			t.Errorf("zip 应拒绝 %s", name)
		}
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{`Lemi-0.3.0-windows-x64\Lemi.exe`, `Lemi-0.3.0-windows-x64\lemi-core.exe`} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte("exe"))
	}
	_ = zw.Close()
	zp := filepath.Join(dir, "good.zip")
	_ = os.WriteFile(zp, buf.Bytes(), 0o644)
	zout := filepath.Join(dir, "zout")
	if err := extractArchive(zp, true, zout); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(singleRoot(zout), "lemi-core.exe")); string(b) != "exe" {
		t.Fatal("反斜杠路径的 zip 应正常解压")
	}
}

func TestSwapIn(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "Lemi")
	_ = os.MkdirAll(target, 0o755)
	_ = os.WriteFile(filepath.Join(target, "v"), []byte("1"), 0o644)
	stage := filepath.Join(parent, ".Lemi-update-x")
	newDir := filepath.Join(stage, "new")
	_ = os.MkdirAll(newDir, 0o755)
	_ = os.WriteFile(filepath.Join(newDir, "v"), []byte("2"), 0o644)
	stranded, err := swapIn(newDir, target)
	if err != nil || stranded != "" {
		t.Fatal(err, stranded)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "v")); string(b) != "2" {
		t.Fatal("应换成新的")
	}
	// 换下来的旧版本留在临时目录里（随临时目录删除）
	found := false
	_ = filepath.Walk(stage, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(p); string(b) == "1" {
				found = true
			}
		}
		return nil
	})
	if !found {
		t.Fatal("旧版本应在临时目录里")
	}
}

// TestHelperRefuses 替换程序自己也不接受降级、同版本与被改动过的安装包，并把原因写进 last.json。
func TestHelperRefuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用的是 Unix 路径")
	}
	data := t.TempDir()
	pkg := filepath.Join(data, "update", "Lemi-9.9.9-linux-x64.tar.gz")
	_ = os.MkdirAll(filepath.Dir(pkg), 0o700)
	_ = os.WriteFile(pkg, []byte("pkg"), 0o600)
	sum, _, _ := sha256File(pkg)
	target := filepath.Join(data, "app")
	_ = os.MkdirAll(target, 0o755)
	run := func(ver, sum string) (updateResult, error) {
		err := RunUpdateHelper([]string{"--data", data, "--kind", installTarball, "--package", pkg, "--sha256", sum, "--version", ver, "--target", target})
		var r updateResult
		b, _ := os.ReadFile(filepath.Join(data, updateDirName, updateResultName))
		_ = json.Unmarshal(b, &r)
		return r, err
	}
	for _, ver := range []string{"0.0.1", "0.1.0-dev"} {
		r, err := run(ver, sum)
		if err == nil || !strings.Contains(err.Error(), "降级") || r.OK || r.To != ver || !strings.Contains(r.Message, "降级") {
			t.Fatalf("%s：%v %+v", ver, err, r)
		}
	}
	if r, err := run("99.0.0", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "SHA-256") || r.OK {
		t.Fatalf("哈希不对：%v %+v", err, r)
	}
	if _, err := os.Stat(filepath.Join(target)); err != nil {
		t.Fatal("原来的程序目录不能动")
	}
	if b, _ := os.ReadFile(filepath.Join(data, logsDirName, "update.log")); !bytes.Contains(b, []byte("没有安装")) {
		t.Fatalf("应写日志：%s", b)
	}
	// 已有替换程序在运行：后来的什么都不做，也不改写结果
	lock := flock.New(filepath.Join(data, updateDirName, updateLockName))
	if ok, err := lock.TryLock(); err != nil || !ok {
		t.Fatal(err)
	}
	defer func() { _ = lock.Unlock() }()
	_ = os.Remove(filepath.Join(data, updateDirName, updateResultName))
	if _, err := run("99.0.0", sum); err == nil || !strings.Contains(err.Error(), "另一个替换程序") {
		t.Fatalf("应拒绝第二个替换程序：%v", err)
	}
	if _, err := os.Stat(filepath.Join(data, updateDirName, updateResultName)); err == nil {
		t.Fatal("第二个替换程序不应写结果")
	}
}
