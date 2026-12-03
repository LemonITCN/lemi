package desktop_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
	"github.com/LemonITCN/lemi/lemi-service/internal/selfupdate"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

const fakeCoreVersionEnv = "LEMI_TEST_FAKE_CORE_VERSION"

// TestMain 测试程序兼当「新版本的 lemi-core」与替换程序（update.apply 把本程序拷出去当替换程序运行）：
// 参数是 version 时打印 LEMI_TEST_FAKE_CORE_VERSION 里的版本（没有就是编进程序的版本）；参数是 desktop-update 时运行替换程序。
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			v := os.Getenv(fakeCoreVersionEnv)
			if v == "" {
				v = version.Version
			}
			fmt.Println("lemi " + v)
			os.Exit(0)
		case "desktop-update":
			if err := desktop.RunUpdateHelper(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

// ---------- 假 GitHub 与发布签名 ----------

// fakeGitHub 冒充 GitHub：/releases 是版本列表（混着工具版本、预发布版与更早的正式版），/dl/<文件名> 下载文件。
type fakeGitHub struct {
	srv   *httptest.Server
	mu    sync.Mutex
	tag   string
	files map[string][]byte
	hits  map[string]int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{files: map[string][]byte{}, hits: map[string]int{}}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.hits[r.URL.Path]++
		switch {
		case r.URL.Path == "/releases":
			names := make([]string, 0, len(g.files))
			for n := range g.files {
				names = append(names, n)
			}
			sort.Strings(names)
			assets := []map[string]any{}
			for _, n := range names {
				assets = append(assets, map[string]any{"name": n, "size": len(g.files[n]), "browser_download_url": g.srv.URL + "/dl/" + n})
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "tools-mysql-9.7.4.1", "name": "MySQL 工具", "published_at": "2026-12-01T00:00:00Z", "assets": []any{}},
				{"tag_name": "v99.0.0-rc.1", "name": "预发布", "prerelease": true, "published_at": "2026-12-01T00:00:00Z", "assets": []any{}},
				{"tag_name": g.tag, "name": "Lemi " + strings.TrimPrefix(g.tag, "v"), "body": "## 更新内容\n- 测试", "html_url": g.srv.URL + "/release",
					"published_at": "2026-12-01T08:00:00Z", "assets": assets},
				{"tag_name": "v0.0.1", "name": "Lemi 0.0.1", "published_at": "2026-01-01T00:00:00Z", "assets": []any{}},
			})
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			b, ok := g.files[strings.TrimPrefix(r.URL.Path, "/dl/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) hitCount(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits[path]
}

func (g *fakeGitHub) edit(fn func(files map[string][]byte)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(g.files)
}

// releaseKit 测试用的发布签名密钥（内置公钥对应的私钥只在发布环境里）。
type releaseKit struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newReleaseKit(t *testing.T) *releaseKit {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &releaseKit{pub: pub, priv: priv}
}

// publish 在假 GitHub 上发布版本 ver：SHA256SUMS 列出全部安装包并签名。
func (k *releaseKit) publish(g *fakeGitHub, ver string, packages map[string][]byte) {
	names := make([]string, 0, len(packages))
	for n := range packages {
		names = append(names, n)
	}
	sort.Strings(names)
	var sums strings.Builder
	for _, n := range names {
		h := sha256.Sum256(packages[n])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	files := map[string][]byte{selfupdate.SumsName: []byte(sums.String()), selfupdate.SigName: selfupdate.SignSums(k.priv, []byte(sums.String()))}
	for n, b := range packages {
		files[n] = b
	}
	g.mu.Lock()
	g.tag, g.files = "v"+ver, files
	g.mu.Unlock()
}

// ---------- 安装包与「已安装的」程序 ----------

type archiveEntry struct {
	name string
	body []byte
	mode int64 // 0 表示目录
}

func tarGzOf(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.mode == 0 {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.mode != 0 {
			_, _ = tw.Write(e.body)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func zipOf(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		if e.mode == 0 {
			continue
		}
		h := &zip.FileHeader{Name: e.name, Method: zip.Store}
		h.SetMode(os.FileMode(e.mode))
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(e.body)
	}
	_ = zw.Close()
	return buf.Bytes()
}

// uiScript 冒充界面程序：运行时在程序目录里留下 launched（内容是 tag），证明被重新打开的是哪个版本。
func uiScript(tag string) []byte {
	return []byte("#!/bin/sh\necho " + tag + " > \"$(dirname \"$0\")/launched\"\n")
}

func selfBinary(t *testing.T) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, p string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, mode); err != nil {
		t.Fatal(err)
	}
}

func archName(t *testing.T) string {
	t.Helper()
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	}
	t.Skip("这个架构没有客户端安装包")
	return ""
}

func updateOpts(g *fakeGitHub, k *releaseKit, goos, exe, current string) func(*desktop.Options) {
	return func(o *desktop.Options) {
		o.Update = desktop.UpdateOptions{APIURL: g.srv.URL + "/releases", Client: g.srv.Client(), PublicKey: k.pub, GOOS: goos, Exe: exe,
			Current: current, NoWaitCore: true}
	}
}

func helloKind(t *testing.T, c *rpctest.Client, ui, kind string) map[string]any {
	t.Helper()
	return mustCall(t, c, "core.hello", map[string]any{"ui": ui, "ui_version": "0.1", "os_version": "test", "lang": "zh-CN", "theme": "light",
		"install_kind": kind})
}

// waitFor 等条件成立（最多 d）。
func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("等%s超时", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// helperDone 替换程序跑完：它最后删掉自己所在的 helper-* 目录。
func helperDone(data string) bool {
	m, _ := filepath.Glob(filepath.Join(data, "update", "helper-*"))
	return len(m) == 0
}

// fakeUI 冒充界面进程：update.apply 的 pid；kill 后替换程序才开始安装。
func fakeUI(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

func quitUI(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// ---------- 测试 ----------

// TestUpdateTarball 解压版端到端：检查（1 分钟内不重复联网）→ 下载（进度、签名与 SHA-256）→ 安装并重启：替换程序等界面退出后
// 整目录换成新版本并打开新版本的界面；核心重启后 core.hello 带回 updated。
func TestUpdateTarball(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本冒充界面程序")
	}
	arch := archName(t)
	t.Setenv(fakeCoreVersionEnv, "0.2.0")
	g, k := newFakeGitHub(t), newReleaseKit(t)
	root := t.TempDir()
	app := filepath.Join(root, "opt", "Lemi")
	writeFile(t, filepath.Join(app, "Lemi"), uiScript("old"), 0o755)
	writeFile(t, filepath.Join(app, "lemi-core"), []byte("old core"), 0o755)
	name := "Lemi-0.2.0-linux-" + arch + "-portable.tar.gz"
	top := "Lemi-0.2.0-linux-" + arch + "/"
	self := selfBinary(t)
	k.publish(g, "0.2.0", map[string][]byte{
		name: tarGzOf(t, []archiveEntry{{top, nil, 0}, {top + "Lemi", uiScript("new"), 0o755}, {top + "lemi-core", self, 0o755},
			{top + "README.md", []byte("readme"), 0o644}}),
		"Lemi-0.2.0-macos-universal.dmg": []byte("别的平台"),
	})
	data := filepath.Join(root, "data")
	c, wait := startCore(t, data, updateOpts(g, k, "linux", filepath.Join(app, "lemi-core"), ""))
	h := helloKind(t, c, "linux", "tarball")
	if h["install_kind"] != "tarball" || h["updated"] != nil || h["update_error"] != nil {
		t.Fatalf("hello：%v", h)
	}

	chk := mustCall(t, c, "update.check", map[string]any{"refresh": true})
	asset, _ := chk["asset"].(map[string]any)
	if chk["latest"] != "0.2.0" || chk["newer"] != true || chk["can_install"] != true || chk["action"] != "restart" || asset["name"] != name ||
		chk["current"] != version.Version || !strings.Contains(chk["notes"].(string), "更新内容") || chk["published_at"].(float64) <= 0 {
		t.Fatalf("检查更新：%v", chk)
	}
	mustCall(t, c, "update.check", map[string]any{"refresh": true})
	if n := g.hitCount("/releases"); n != 1 {
		t.Fatalf("1 分钟内再检查不应联网：%d 次", n)
	}

	after := c.LastSeq()
	dl := mustCall(t, c, "update.download", map[string]any{"op": "up1"})
	pkg := dl["path"].(string)
	if filepath.Dir(pkg) != filepath.Join(data, "update") || filepath.Base(pkg) != name || dl["version"] != "0.2.0" {
		t.Fatalf("下载：%v", dl)
	}
	if _, err := c.WaitEvent(ctxT(t), "file.progress", after, func(p json.RawMessage) bool {
		return strings.Contains(string(p), `"op":"up1"`) && strings.Contains(string(p), `"finished":true`)
	}); err != nil {
		t.Fatal(err)
	}
	// 再下载一次：已经下载并校验过，不重复下载安装包
	mustCall(t, c, "update.download", map[string]any{})
	if n := g.hitCount("/dl/" + name); n != 1 {
		t.Fatalf("已下载过不应再下载安装包：%d 次", n)
	}
	if chk := mustCall(t, c, "update.check", nil); chk["downloaded"] != pkg {
		t.Fatalf("检查结果应带上已下载的安装包：%v", chk)
	}
	if _, err := c.Call(ctxT(t), "update.apply", map[string]any{"path": filepath.Join(root, "other.tar.gz")}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("只能安装下载并校验过的安装包")
	}

	ui := fakeUI(t)
	ap := mustCall(t, c, "update.apply", map[string]any{"path": pkg, "pid": ui.Process.Pid})
	helper := fmt.Sprint(ap["helper"])
	realApp, _ := filepath.EvalSymlinks(app) // 核心按真实路径替换（临时目录在 macOS 上经过 /var → /private/var 的链接）
	if ap["action"] != "quit" || ap["version"] != "0.2.0" || !strings.Contains(helper, fmt.Sprintf("--wait-pid %d", ui.Process.Pid)) ||
		!strings.Contains(helper, "--target "+realApp+" ") || !strings.Contains(helper, "--relaunch "+filepath.Join(realApp, "Lemi")) ||
		strings.Contains(helper, fmt.Sprintf("--wait-pid %d", os.Getpid())) {
		t.Fatalf("安装并重启：%v", ap)
	}
	// 界面还没退出：替换程序在等，什么都不动
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(app, "launched")); err == nil {
		t.Fatal("界面退出前不应安装")
	}
	if _, err := os.Stat(filepath.Join(app, "README.md")); err == nil {
		t.Fatal("界面退出前不应安装")
	}
	quitUI(ui)
	waitFor(t, 60*time.Second, "新版本被打开", func() bool {
		b, _ := os.ReadFile(filepath.Join(app, "launched"))
		return strings.TrimSpace(string(b)) == "new"
	})
	waitFor(t, 30*time.Second, "替换程序结束", func() bool { return helperDone(data) })
	if b, _ := os.ReadFile(filepath.Join(app, "README.md")); string(b) != "readme" {
		t.Fatal("程序目录应整个换成新版本")
	}
	if st, _ := os.Stat(filepath.Join(app, "lemi-core")); st == nil || st.Size() != int64(len(self)) {
		t.Fatal("核心应换成新版本")
	}
	if m, _ := filepath.Glob(filepath.Join(root, "opt", ".Lemi-update-*")); len(m) != 0 {
		t.Fatalf("临时目录应清理掉：%v", m)
	}
	if _, err := os.Stat(pkg); err == nil {
		t.Fatal("装好后应删掉安装包")
	}

	// 核心重启：core.hello 带回 updated（这次运行内一直带着），last.json 读走
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	c, _ = startCore(t, data, updateOpts(g, k, "linux", filepath.Join(app, "lemi-core"), "0.2.0"))
	for i := 0; i < 2; i++ {
		h = helloKind(t, c, "linux", "tarball")
		up, _ := h["updated"].(map[string]any)
		if up["to"] != "0.2.0" || up["from"] != version.Version || h["update_error"] != nil {
			t.Fatalf("重启后的 hello：%v", h)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "update", "last.json")); err == nil {
		t.Fatal("last.json 应被读走")
	}
	if b, _ := os.ReadFile(filepath.Join(data, "logs", "update.log")); !bytes.Contains(b, []byte("已安装 0.2.0")) {
		t.Fatalf("更新日志：%s", b)
	}
}

// TestUpdatePortableFailureKeepsOld 免安装 zip：新包里的核心报告的版本不对 → 不安装、原来的程序不动并重新打开旧版本，
// 核心重启后 core.hello 带回 update_error；安装包留着可以重试。
func TestUpdatePortableFailureKeepsOld(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本冒充界面程序")
	}
	arch := archName(t)
	t.Setenv(fakeCoreVersionEnv, "0.1.9")
	g, k := newFakeGitHub(t), newReleaseKit(t)
	root := t.TempDir()
	app := filepath.Join(root, "Lemi")
	writeFile(t, filepath.Join(app, "Lemi.exe"), uiScript("old"), 0o755)
	writeFile(t, filepath.Join(app, "lemi-core.exe"), []byte("old core"), 0o755)
	name := "Lemi-0.2.0-windows-" + arch + "-portable.zip"
	top := "Lemi-0.2.0-windows-" + arch + "/"
	k.publish(g, "0.2.0", map[string][]byte{name: zipOf(t, []archiveEntry{{top + "Lemi.exe", uiScript("new"), 0o755}, {top + "lemi-core.exe", selfBinary(t), 0o755}})})
	data := filepath.Join(root, "data")
	c, wait := startCore(t, data, updateOpts(g, k, "windows", filepath.Join(app, "lemi-core.exe"), ""))
	helloKind(t, c, "windows", "portable")
	if chk := mustCall(t, c, "update.check", map[string]any{"refresh": true}); chk["can_install"] != true || chk["asset"].(map[string]any)["name"] != name {
		t.Fatalf("检查更新：%v", chk)
	}
	pkg := mustCall(t, c, "update.download", nil)["path"].(string)
	ui := fakeUI(t)
	if ap := mustCall(t, c, "update.apply", map[string]any{"path": pkg, "pid": ui.Process.Pid}); ap["action"] != "quit" {
		t.Fatalf("安装并重启：%v", ap)
	}
	quitUI(ui)
	waitFor(t, 60*time.Second, "旧版本被重新打开", func() bool {
		b, _ := os.ReadFile(filepath.Join(app, "launched"))
		return strings.TrimSpace(string(b)) == "old"
	})
	waitFor(t, 30*time.Second, "替换程序结束", func() bool { return helperDone(data) })
	if b, _ := os.ReadFile(filepath.Join(app, "Lemi.exe")); !bytes.Equal(b, uiScript("old")) {
		t.Fatal("失败时原来的程序不能动")
	}
	if m, _ := filepath.Glob(filepath.Join(root, ".Lemi-update-*")); len(m) != 0 {
		t.Fatalf("临时目录应清理掉：%v", m)
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	c, _ = startCore(t, data, updateOpts(g, k, "windows", filepath.Join(app, "lemi-core.exe"), ""))
	h := helloKind(t, c, "windows", "portable")
	ue, _ := h["update_error"].(map[string]any)
	if ue["version"] != "0.2.0" || !strings.Contains(fmt.Sprint(ue["message"]), "版本") || h["updated"] != nil {
		t.Fatalf("hello 应带回 update_error：%v", h)
	}
	// 替换程序不知道界面语言，两种说明都记下：英文界面拿到英文
	h = mustCall(t, c, "core.hello", map[string]any{"ui": "windows", "lang": "en", "install_kind": "portable"})
	ue, _ = h["update_error"].(map[string]any)
	englishOnly(t, "英文界面的 update_error.message", ue["message"])
	if chk := mustCall(t, c, "update.check", map[string]any{"refresh": true}); chk["downloaded"] != pkg {
		t.Fatalf("安装包应留着可以重试：%v", chk)
	}
}

// TestUpdateVerification 签名与哈希校验、降级与同版本拒绝、检查的联网规则、deb 给出包管理器命令。
func TestUpdateVerification(t *testing.T) {
	arch := archName(t)
	name := "Lemi-0.2.0-linux-" + arch + "-portable.tar.gz"
	pkg := tarGzOf(t, []archiveEntry{{"Lemi", []byte("ui"), 0o755}, {"lemi-core", []byte("core"), 0o755}})
	setup := func(t *testing.T, current, kind string) (*fakeGitHub, *releaseKit, *rpctest.Client, string) {
		g, k := newFakeGitHub(t), newReleaseKit(t)
		root := t.TempDir()
		app := filepath.Join(root, "opt", "Lemi")
		writeFile(t, filepath.Join(app, "Lemi"), []byte("ui"), 0o755)
		writeFile(t, filepath.Join(app, "lemi-core"), []byte("core"), 0o755)
		data := filepath.Join(root, "data")
		c, _ := startCore(t, data, updateOpts(g, k, "linux", filepath.Join(app, "lemi-core"), current))
		helloKind(t, c, "linux", kind)
		return g, k, c, data
	}
	updateFiles := func(data string) []string {
		var out []string
		entries, _ := os.ReadDir(filepath.Join(data, "update"))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	expectDownloadErr := func(t *testing.T, c *rpctest.Client, data, code, msg string) {
		t.Helper()
		_, err := c.Call(ctxT(t), "update.download", map[string]any{"op": "x"})
		e := rpcErr(t, err)
		if e.Code != code || !strings.Contains(e.Message, msg) {
			t.Fatalf("应回 %s（%s）：%+v", code, msg, e)
		}
		if f := updateFiles(data); len(f) != 0 {
			t.Fatalf("校验失败不应留下文件：%v", f)
		}
	}

	t.Run("签名无效", func(t *testing.T) {
		g, k, c, data := setup(t, "", "tarball")
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		other := newReleaseKit(t)
		g.edit(func(f map[string][]byte) {
			f[selfupdate.SigName] = selfupdate.SignSums(other.priv, f[selfupdate.SumsName])
		})
		expectDownloadErr(t, c, data, "update_bad_signature", "签名")
		if n := g.hitCount("/dl/" + name); n != 0 {
			t.Fatal("签名不对时不应下载安装包")
		}
	})
	t.Run("安装包被改动", func(t *testing.T) {
		g, k, c, data := setup(t, "", "tarball")
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		g.edit(func(f map[string][]byte) { f[name] = append(append([]byte(nil), pkg...), 'x') })
		expectDownloadErr(t, c, data, "update_bad_signature", "SHA-256")
	})
	t.Run("清单里没有这个包", func(t *testing.T) {
		g, k, c, data := setup(t, "", "tarball")
		k.publish(g, "0.2.0", map[string][]byte{"Lemi-0.2.0-macos-universal.dmg": []byte("dmg")})
		g.edit(func(f map[string][]byte) { f[name] = pkg })
		expectDownloadErr(t, c, data, "update_bad_signature", "清单里没有")
	})
	t.Run("缺少签名文件", func(t *testing.T) {
		g, k, c, data := setup(t, "", "tarball")
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		g.edit(func(f map[string][]byte) { delete(f, selfupdate.SigName) })
		chk := mustCall(t, c, "update.check", map[string]any{"refresh": true})
		if chk["can_install"] != false || !strings.Contains(chk["reason"].(string), "签名清单") {
			t.Fatalf("检查更新：%v", chk)
		}
		expectDownloadErr(t, c, data, "update_unavailable", "签名清单")
	})
	t.Run("降级与同版本", func(t *testing.T) {
		for _, tc := range []struct{ current, release string }{{"", "0.0.9"}, {"0.2.0", "0.2.0"}} {
			g, k, c, data := setup(t, tc.current, "tarball")
			k.publish(g, tc.release, map[string][]byte{"Lemi-" + tc.release + "-linux-" + arch + "-portable.tar.gz": pkg})
			chk := mustCall(t, c, "update.check", map[string]any{"refresh": true})
			if chk["latest"] != tc.release || chk["newer"] != false || chk["can_install"] != false || chk["reason"] != "已是最新版本" {
				t.Fatalf("%v：%v", tc, chk)
			}
			expectDownloadErr(t, c, data, "update_unavailable", "不接受降级")
			if _, err := c.Call(ctxT(t), "update.apply", map[string]any{"path": filepath.Join(data, "update", "x")}); rpcErr(t, err).Code != "update_unavailable" {
				t.Fatal("没有下载过时 update.apply 应回 update_unavailable")
			}
		}
	})
	t.Run("检查的联网规则", func(t *testing.T) {
		g, k, c, _ := setup(t, "", "tarball")
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		mustCall(t, c, "core.settings.set", map[string]any{"check_update": false})
		if chk := mustCall(t, c, "update.check", nil); chk["latest"] != "" || chk["checked_at"].(float64) != 0 || g.hitCount("/releases") != 0 {
			t.Fatalf("关了自动检查时不应联网：%v", chk)
		}
		if chk := mustCall(t, c, "update.check", map[string]any{"refresh": true}); chk["latest"] != "0.2.0" || g.hitCount("/releases") != 1 {
			t.Fatalf("手动检查：%v", chk)
		}
		mustCall(t, c, "core.settings.set", map[string]any{"check_update": true})
		if mustCall(t, c, "update.check", nil); g.hitCount("/releases") != 1 {
			t.Fatal("自动检查在 6 小时内不重复联网")
		}
	})
	t.Run("开发版不能在线升级", func(t *testing.T) {
		g, k, c, _ := setup(t, "", "")
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		chk := mustCall(t, c, "update.check", map[string]any{"refresh": true})
		if chk["newer"] != true || chk["can_install"] != false || !strings.Contains(chk["reason"].(string), "安装方式") {
			t.Fatalf("没有报告安装方式：%v", chk)
		}
		if _, err := c.Call(ctxT(t), "core.hello", map[string]any{"ui": "linux", "install_kind": "snap"}); rpcErr(t, err).Code != "bad_request" {
			t.Fatal("不认识的 install_kind 应拒绝")
		}
	})
	t.Run("deb 给出包管理器命令", func(t *testing.T) {
		g, k, c, data := setup(t, "", "deb")
		debArch := map[string]string{"x64": "amd64", "arm64": "arm64"}[arch]
		deb := "lemi_0.2.0_" + debArch + ".deb"
		k.publish(g, "0.2.0", map[string][]byte{deb: []byte("deb package"), name: pkg})
		chk := mustCall(t, c, "update.check", map[string]any{"refresh": true})
		if chk["action"] != "manual" || chk["can_install"] != true || chk["asset"].(map[string]any)["name"] != deb {
			t.Fatalf("检查更新：%v", chk)
		}
		p := mustCall(t, c, "update.download", nil)["path"].(string)
		ap := mustCall(t, c, "update.apply", map[string]any{"path": p})
		if ap["action"] != "manual" || !strings.HasPrefix(ap["command"].(string), "sudo ") || !strings.Contains(ap["command"].(string), p) {
			t.Fatalf("deb：%v", ap)
		}
		if helperDone(data) == false {
			t.Fatal("deb 不应启动替换程序")
		}
	})
}
