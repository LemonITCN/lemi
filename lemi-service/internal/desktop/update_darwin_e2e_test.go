//go:build darwin

package desktop_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
)

const fakeInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>Lemi</string>
<key>CFBundleIdentifier</key><string>cn.lemonit.lemi.updatetest</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>0.1.0</string>
</dict></plist>
`

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v：%v %s", name, args, err, out)
	}
}

// fakeApp 造一个临时签名的 Lemi.app：界面是 /usr/bin/true 的拷贝，核心是测试程序本身（能回答 version）。extra 不为空时多一个资源文件
// （签名随之不同）。只造文件，不打开任何程序。
func fakeApp(t *testing.T, app, extra string) {
	t.Helper()
	writeFile(t, filepath.Join(app, "Contents", "Info.plist"), []byte(fakeInfoPlist), 0o644)
	ui, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "Contents", "MacOS", "Lemi"), ui, 0o755)
	writeFile(t, filepath.Join(app, "Contents", "Helpers", "lemi-core"), selfBinary(t), 0o755)
	if extra != "" {
		writeFile(t, filepath.Join(app, "Contents", "Resources", "extra.txt"), []byte(extra), 0o644)
	}
	run(t, "codesign", "--force", "--sign", "-", "--identifier", "cn.lemonit.lemi.core", filepath.Join(app, "Contents", "Helpers", "lemi-core"))
	run(t, "codesign", "--force", "--sign", "-", app)
}

// makeDMG 把 app 做成发布用的 DMG（卷里是 Lemi.app 与「应用程序」的链接）。
func makeDMG(t *testing.T, app, out string) string {
	t.Helper()
	stage := t.TempDir()
	run(t, "ditto", app, filepath.Join(stage, "Lemi.app"))
	if err := os.Symlink("/Applications", filepath.Join(stage, "Applications")); err != nil {
		t.Fatal(err)
	}
	run(t, "hdiutil", "create", "-volname", "Lemi", "-srcfolder", stage, "-fs", "HFS+", "-format", "UDRO", "-ov", "-quiet", out)
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Sys().(*syscall.Stat_t).Ino
}

func lastResult(t *testing.T, data string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "update", "last.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// TestUpdateAppBundleDMG macOS：替换程序挂载 DMG（不出现在 Finder）、拷出 Lemi.app、校验代码签名与当前 .app 是同一签名身份、
// 原子替换、卸载 DMG；签名身份不同的 DMG 拒绝安装，当前程序不动。不重新打开程序。
func TestUpdateAppBundleDMG(t *testing.T) {
	for _, tool := range []string{"hdiutil", "codesign", "ditto"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("缺少 " + tool)
		}
	}
	t.Setenv(fakeCoreVersionEnv, "0.2.0")
	root := t.TempDir()
	apps := filepath.Join(root, "Applications")
	cur := filepath.Join(apps, "Lemi.app")
	fakeApp(t, cur, "")
	data := filepath.Join(root, "data")
	helper := func(dmg, sum string) error {
		return desktop.RunUpdateHelper([]string{"--data", data, "--kind", "app_bundle", "--package", dmg, "--sha256", sum, "--version", "0.2.0", "--target", cur})
	}
	mounts := func() []string {
		m, _ := filepath.Glob(filepath.Join(os.TempDir(), "lemi-update-mnt-*"))
		return m
	}
	before := mounts()

	// 临时签名的签名要求是 cdhash：与当前程序一模一样的一份才满足（正式版是「标识符 + 证书」）
	okDMG := filepath.Join(root, "ok.dmg")
	sum := makeDMG(t, cur, okDMG)
	ino := inode(t, cur)
	if err := helper(okDMG, sum); err != nil {
		t.Fatalf("同一签名身份应安装成功：%v", err)
	}
	if inode(t, cur) == ino {
		t.Fatal("Lemi.app 应换成 DMG 里拷出来的那一份")
	}
	run(t, "codesign", "--verify", "--deep", "--strict", cur)
	if m, _ := filepath.Glob(filepath.Join(apps, ".Lemi-update-*")); len(m) != 0 {
		t.Fatalf("临时目录应清理掉：%v", m)
	}
	if r := lastResult(t, data); r["ok"] != true || r["to"] != "0.2.0" {
		t.Fatalf("结果：%v", r)
	}
	if _, err := os.Stat(okDMG); err == nil {
		t.Fatal("装好后应删掉安装包")
	}

	// 签名身份不同（多了资源文件后重新签名，cdhash 变了）：拒绝，当前程序不动
	other := filepath.Join(root, "other", "Lemi.app")
	fakeApp(t, other, "changed")
	badDMG := filepath.Join(root, "bad.dmg")
	sum = makeDMG(t, other, badDMG)
	ino = inode(t, cur)
	err := helper(badDMG, sum)
	if err == nil || !strings.Contains(err.Error(), "代码签名") {
		t.Fatalf("签名身份不同应拒绝：%v", err)
	}
	if inode(t, cur) != ino {
		t.Fatal("拒绝安装时当前程序不能动")
	}
	if _, err := os.Stat(filepath.Join(cur, "Contents", "Resources", "extra.txt")); err == nil {
		t.Fatal("拒绝安装时当前程序不能动")
	}
	if r := lastResult(t, data); r["ok"] != false || !strings.Contains(r["message"].(string), "代码签名") {
		t.Fatalf("结果：%v", r)
	}
	if m, _ := filepath.Glob(filepath.Join(apps, ".Lemi-update-*")); len(m) != 0 {
		t.Fatalf("临时目录应清理掉：%v", m)
	}
	if after := mounts(); len(after) != len(before) {
		t.Fatalf("挂载点应清理掉：%v", after)
	}
	real, _ := filepath.EvalSymlinks(root)
	if out, _ := exec.Command("hdiutil", "info").CombinedOutput(); strings.Contains(string(out), root) || (real != "" && strings.Contains(string(out), real)) {
		t.Fatalf("DMG 应卸载：%s", out)
	}
}
