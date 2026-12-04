package desktop

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/selfupdate"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// 客户端在线升级（docs/desktop.md §11.4）：
//
//   - update.check：同时查官网镜像与 GitHub 上 v* 标签里版本号最大的正式版，取较新的（一样新用官网，官网文件下载失败回退 GitHub）（挑选规则同服务器版，internal/selfupdate），算出这台电脑该用哪个
//     安装包、能不能在线安装。联网查询最短间隔 1 分钟；不带 refresh 的自动检查在设置关了 check_update 时不联网。
//   - update.download：先下载 SHA256SUMS 与 SHA256SUMS.sig 并用内置公钥验签，再下载安装包、边下边算 SHA-256，对上了才留下。
//   - update.apply：再核对一次安装包，把核心程序拷到数据目录里当替换程序（lemi-core desktop-update）并独立启动，告诉界面立即退出；
//     替换程序等界面与核心退出后安装、重新打开 Lemi（updatehelper.go）。deb / rpm 只给出包管理器命令。
//
// 不接受降级与同版本；update.apply 只在用户点「安装并重启」时由界面调用，核心自己从不调用。

// 安装方式（core.hello 的 install_kind，由界面报告）。
const (
	installAppBundle = "app_bundle" // macOS：Lemi.app（DMG 里拖进「应用程序」）
	installInstaller = "installer"  // Windows：安装程序装的
	installPortable  = "portable"   // Windows：免安装 zip 解压的
	installDeb       = "deb"        // Linux：deb 包
	installRPM       = "rpm"        // Linux：rpm 包
	installTarball   = "tarball"    // Linux：tar.gz 解压的
)

var installKinds = map[string]bool{installAppBundle: true, installInstaller: true, installPortable: true, installDeb: true, installRPM: true, installTarball: true}

// 安装动作（update.check 的 action、update.apply 返回的 action）。
const (
	updateActionRestart = "restart" // 自动替换后重新打开（update.apply 返回 quit：界面立即退出）
	updateActionManual  = "manual"  // 下载校验后给出命令，用户自己用包管理器安装
	updateActionQuit    = "quit"
)

const (
	updateDirName      = "update"
	updateManifestName = "verified.json" // 已下载并校验过的安装包
	updateResultName   = "last.json"     // 替换程序写下的结果，核心下次启动时读走
	updateLockName     = "helper.lock"   // 同一时间只运行一个替换程序
	updateMinInterval  = time.Minute     // 联网查询的最短间隔
	updateAutoInterval = 6 * time.Hour   // 自动检查时，上次查询超过这么久才再查
	maxUpdatePackage   = 1 << 30
)

// UpdateOptions 客户端在线升级的设置。零值就是正式配置；测试用它换掉 GitHub、公钥、版本与平台。
type UpdateOptions struct {
	APIURL    string            // 版本列表接口（空为 GitHub，同服务器版）
	// PortalBase 官网发布镜像（与 GitHub 同时查，取较新）。APIURL 也没设置时默认 selfupdate.PortalBase()；
	// 测试换了 APIURL 而没设置它时不查官网
	PortalBase string
	Client    *http.Client      // 空为 selfupdate.DefaultClient()（跟随代理环境变量，重定向只许 HTTPS）
	PublicKey ed25519.PublicKey // 空为内置的发布签名公钥
	Current   string            // 当前版本（空为编进程序的版本）
	GOOS      string            // 平台（空为本机）
	GOARCH    string
	// Exe 核心程序的路径（空为本进程的可执行文件），据此推出安装位置
	Exe string
	// NoRelaunch 测试用：装完不重新打开程序
	NoRelaunch bool
	// NoWaitCore 测试用：替换程序不等核心进程退出（测试里核心与测试在同一个进程）
	NoWaitCore bool
}

// updateResult 替换程序写下的上次结果（<数据目录>/update/last.json）。
type updateResult struct {
	OK        bool   `json:"ok"`
	From      string `json:"from"`
	To        string `json:"to"`
	Message   string `json:"message,omitempty"`    // 中文说明
	MessageEn string `json:"message_en,omitempty"` // 英文说明（替换程序不知道界面语言，两种都写，hello 时按语言取）
	At        int64  `json:"at"`
}

// updateManifest 已下载并校验过的安装包（<数据目录>/update/verified.json）。
type updateManifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	At      int64  `json:"at"`
}

type updater struct {
	c       *Core
	o       UpdateOptions
	dir     string
	checkMu sync.Mutex // 联网查询串行

	mu        sync.Mutex
	rel       *selfupdate.Release
	checkedAt time.Time
	checkErr  *T // 上次联网查询失败的原因（成功为 nil）

	downloading atomic.Bool
	applying    atomic.Bool
	last        *updateResult // 启动时读到的上次结果
}

func newUpdater(c *Core) *updater {
	o := c.opts.Update
	if o.APIURL == "" && o.PortalBase == "" {
		o.PortalBase = selfupdate.PortalBase()
	}
	if o.APIURL == "" {
		o.APIURL = selfupdate.DefaultAPIURL
	}
	if o.Client == nil {
		o.Client = selfupdate.DefaultClient()
	}
	if len(o.PublicKey) == 0 {
		o.PublicKey = selfupdate.ReleasePublicKey()
	}
	if o.Current == "" {
		o.Current = version.Version
	}
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	if o.GOARCH == "" {
		o.GOARCH = runtime.GOARCH
	}
	return &updater{c: c, o: o, dir: filepath.Join(c.dataDir, updateDirName)}
}

// startup 核心启动时（已拿到数据目录锁）：读走替换程序上次留下的结果；清理用过的替换程序、没下完的文件与不再需要的安装包。
func (u *updater) startup() {
	resultPath := filepath.Join(u.dir, updateResultName)
	if b, err := os.ReadFile(resultPath); err == nil {
		var r updateResult
		if json.Unmarshal(b, &r) == nil && r.To != "" {
			u.last = &r
			if r.OK {
				u.c.log.Info("客户端已更新", "from", r.From, "to", r.To)
			} else {
				u.c.log.Warn("上次客户端更新没有完成", "version", r.To, "err", r.Message)
			}
		}
		_ = os.Remove(resultPath)
	}
	m := u.manifest()
	if m != nil && selfupdate.Compare(m.Version, u.o.Current) <= 0 {
		m = nil
		_ = os.Remove(filepath.Join(u.dir, updateManifestName))
	}
	keep := ""
	if m != nil {
		keep = m.Name
	}
	u.prune(keep)
}

// prune 删掉更新目录里除 keep（已校验的安装包）与清单以外的东西：用过的替换程序、没下完的文件、旧版本的安装包。
// 删不掉的（Windows 上还在运行的替换程序）留到下次。
func (u *updater) prune(keep string) {
	entries, err := os.ReadDir(u.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if name == updateManifestName || name == updateResultName || name == updateLockName || (keep != "" && name == keep) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(u.dir, name))
	}
}

func (u *updater) manifest() *updateManifest {
	b, err := os.ReadFile(filepath.Join(u.dir, updateManifestName))
	if err != nil {
		return nil
	}
	var m updateManifest
	if json.Unmarshal(b, &m) != nil || m.Name == "" || m.Name != filepath.Base(m.Name) || strings.ContainsAny(m.Name, `/\`) || len(m.SHA256) != 64 {
		return nil
	}
	return &m
}

func (u *updater) dropDownload(m *updateManifest) {
	_ = os.Remove(filepath.Join(u.dir, updateManifestName))
	if m != nil {
		_ = os.Remove(filepath.Join(u.dir, m.Name))
	}
}

func (c *Core) installKind() string {
	c.envMu.Lock()
	defer c.envMu.Unlock()
	return c.installKindV
}

func (c *Core) checkUpdateEnabled() bool { return c.client.settingBool("check_update", true) }

// ---------- 安装包与安装位置 ----------

// kindFits 安装方式与系统相符。
func kindFits(kind, goos string) bool {
	switch goos {
	case "darwin":
		return kind == installAppBundle
	case "windows":
		return kind == installInstaller || kind == installPortable
	case "linux":
		return kind == installDeb || kind == installRPM || kind == installTarball
	}
	return false
}

// updatePackageName 某个安装方式、版本、架构的安装包文件名（docs/desktop.md §11.3）；没有这个架构的包时为空。
func updatePackageName(kind, ver, goarch string) string {
	ver = strings.TrimPrefix(ver, "v")
	if ver == "" {
		return ""
	}
	pick := func(amd64, arm64 string) string {
		switch goarch {
		case "amd64":
			return amd64
		case "arm64":
			return arm64
		}
		return ""
	}
	var a string
	switch kind {
	case installAppBundle:
		return "Lemi-" + ver + "-macos-universal.dmg"
	case installInstaller:
		if a = pick("x64", "arm64"); a != "" {
			return "Lemi-" + ver + "-windows-" + a + "-setup.exe"
		}
	// 解压版带 -portable：同一个 Release 里服务器版的 lemi-<版本>-windows-arm64.zip、lemi-<版本>-linux-arm64.tar.gz
	// 与它们只差大小写，不区分大小写的文件系统上会互相覆盖
	case installPortable:
		if a = pick("x64", "arm64"); a != "" {
			return "Lemi-" + ver + "-windows-" + a + "-portable.zip"
		}
	case installTarball:
		if a = pick("x64", "arm64"); a != "" {
			return "Lemi-" + ver + "-linux-" + a + "-portable.tar.gz"
		}
	case installDeb:
		if a = pick("amd64", "arm64"); a != "" {
			return "lemi_" + pkgFileVersion(ver) + "_" + a + ".deb"
		}
	case installRPM:
		if a = pick("x86_64", "aarch64"); a != "" {
			return "lemi-" + pkgFileVersion(ver) + "." + a + ".rpm"
		}
	}
	return ""
}

// pkgFileVersion 发布出去的 deb / rpm 文件名里的版本：包里的版本把预发布的「-」写成「~」（排在正式版之前），GitHub 会改写
// 文件名里的「~」，所以发布时文件名一律改用「.」（0.3.0-beta.1 → lemi_0.3.0.beta.1_amd64.deb），正式版不受影响。
func pkgFileVersion(ver string) string { return strings.ReplaceAll(ver, "-", ".") }

// installPlan 这台电脑怎么在线安装。
type installPlan struct {
	kind     string
	asset    string // 安装包文件名（还不知道版本时为空）
	target   string // 要替换的：Lemi.app 或程序目录
	relaunch string // 装好后打开的：Lemi.app 或界面程序
	action   string // restart | manual
	reason   *T     // 不能在线安装的原因（nil 表示可以）
}

func (u *updater) plan(ver string) installPlan {
	kind := u.c.installKind()
	p := installPlan{kind: kind, action: updateActionRestart}
	if kind == installDeb || kind == installRPM {
		p.action = updateActionManual
	}
	switch {
	case kind == "":
		p.reason = ptrT(Tf("界面没有报告安装方式（开发版不能在线升级）"))
		return p
	case !kindFits(kind, u.o.GOOS):
		p.reason = ptrT(Tf("安装方式 %s 与系统不符", kind))
		return p
	}
	p.asset = updatePackageName(kind, ver, u.o.GOARCH)
	if ver != "" && p.asset == "" {
		p.reason = ptrT(Tf("没有 %s 架构的安装包", u.o.GOARCH))
		return p
	}
	if p.action == updateActionManual {
		return p
	}
	target, relaunch, err := u.locate(kind)
	if err != nil {
		p.reason = ptrT(asT(err))
		return p
	}
	p.target, p.relaunch = target, relaunch
	if kind != installInstaller { // 安装程序按用户安装，自己处理位置与权限
		if err := canWriteDir(filepath.Dir(target)); err != nil {
			p.reason = ptrT(asT(err))
		}
	}
	return p
}

// locate 按核心程序的位置推出要替换的东西（docs/desktop.md §2.2）。
func (u *updater) locate(kind string) (target, relaunch string, err error) {
	exe := u.o.Exe
	if exe == "" {
		if exe, err = os.Executable(); err != nil {
			return "", "", Tf("找不到核心程序：%v", err)
		}
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	dir := filepath.Dir(exe)
	switch kind {
	case installAppBundle:
		// <X>.app/Contents/Helpers/lemi-core
		app := filepath.Dir(filepath.Dir(dir))
		if filepath.Base(dir) != "Helpers" || filepath.Base(filepath.Dir(dir)) != "Contents" || !strings.HasSuffix(app, ".app") {
			return "", "", Tf("核心不在 Lemi.app 里运行（开发版），不能在线升级")
		}
		if strings.Contains(app, "/AppTranslocation/") || strings.HasPrefix(app, "/Volumes/") {
			return "", "", Tf("Lemi 是直接从下载位置或 DMG 里运行的，请先把 Lemi.app 拖进「应用程序」文件夹再升级")
		}
		return app, app, nil
	case installInstaller, installPortable:
		ui := filepath.Join(dir, "Lemi.exe")
		if st, err := os.Stat(ui); err != nil || !st.Mode().IsRegular() {
			return "", "", Tf("程序目录里没有 Lemi.exe（开发版不能在线升级）")
		}
		return dir, ui, nil
	case installTarball:
		ui := filepath.Join(dir, "Lemi")
		if st, err := os.Stat(ui); err != nil || !st.Mode().IsRegular() {
			return "", "", Tf("程序目录里没有 Lemi（开发版不能在线升级）")
		}
		return dir, ui, nil
	}
	return "", "", Tf("安装方式 %s 不能自动替换", kind)
}

// canWriteDir 能在 dir 里建文件（替换时在旁边建临时目录再改名）。
func canWriteDir(dir string) error {
	f, err := os.CreateTemp(dir, ".lemi-write-test-*")
	if err != nil {
		return Tf("没有权限写入 %s（用安装 Lemi 的账号运行，或者手动下载新版本安装）", dir)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

func findAsset(rel *selfupdate.Release, name string) *selfupdate.Asset {
	if rel == nil || name == "" {
		return nil
	}
	for i := range rel.Assets {
		if rel.Assets[i].Name == name {
			return &rel.Assets[i]
		}
	}
	return nil
}

// ---------- update.check ----------

// update.check {refresh?} → 见 docs/desktop.md §11.4
func (c *Core) mUpdateCheck(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Refresh bool `json:"refresh"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if err := c.updater.check(ctx, in.Refresh); err != nil {
		return nil, err
	}
	return c.updater.view(), nil
}

// check 需要时联网查询。refresh（用户点「检查更新」）：距上次查询不到 1 分钟时用上次的结果；
// 自动检查（不带 refresh）：设置关了 check_update 时不联网，开着时上次查询超过 6 小时才再查，失败不报错（结果的 error 里带原因）。
func (u *updater) check(ctx context.Context, refresh bool) error {
	u.checkMu.Lock()
	defer u.checkMu.Unlock()
	u.mu.Lock()
	at, cerr := u.checkedAt, u.checkErr
	u.mu.Unlock()
	need := false
	if refresh {
		need = at.IsZero() || time.Since(at) >= updateMinInterval
	} else if u.c.checkUpdateEnabled() {
		need = at.IsZero() || time.Since(at) >= updateAutoInterval
	}
	if !need {
		if refresh && cerr != nil {
			return errT(CodeUpdateFailed, *cerr)
		}
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	su := &selfupdate.Updater{APIURL: u.o.APIURL, PortalBase: u.o.PortalBase, Client: u.o.Client, Current: u.o.Current, GOOS: u.o.GOOS, GOARCH: u.o.GOARCH}
	rel, err := su.Check(cctx)
	if ctx.Err() != nil {
		// 界面取消了：不算一次查询
		return toRPCError(ctx.Err())
	}
	u.mu.Lock()
	u.checkedAt = time.Now()
	if err != nil {
		u.checkErr = ptrT(checkErrT(err))
	} else {
		u.rel, u.checkErr = rel, nil
	}
	u.mu.Unlock()
	if err != nil {
		u.c.log.Info("检查客户端更新失败", "err", err)
		if refresh {
			return errT(CodeUpdateFailed, checkErrT(err))
		}
		return nil
	}
	latest := ""
	if rel != nil {
		latest = rel.Version
	}
	u.c.log.Info("检查客户端更新", "current", u.o.Current, "latest", latest)
	return nil
}

func (u *updater) release() *selfupdate.Release {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.rel
}

// view 是 update.check 的返回。
func (u *updater) view() map[string]any {
	u.mu.Lock()
	rel, at, cerr := u.rel, u.checkedAt, u.checkErr
	u.mu.Unlock()
	out := map[string]any{"current": u.o.Current, "latest": "", "newer": false, "notes": "", "url": "", "published_at": int64(0),
		"asset": nil, "can_install": false, "reason": "", "action": updateActionRestart, "install_kind": u.c.installKind(),
		"checked_at": int64(0), "error": "", "downloaded": ""}
	lang := u.c.effectiveLang()
	if cerr != nil {
		out["error"] = cerr.In(lang)
	}
	if !at.IsZero() {
		out["checked_at"] = at.UnixMilli()
	}
	ver := ""
	if rel != nil {
		ver = rel.Version
		out["latest"], out["notes"], out["url"] = rel.Version, rel.Notes, rel.URL
		if !rel.PublishedAt.IsZero() {
			out["published_at"] = rel.PublishedAt.UnixMilli()
		}
	}
	p := u.plan(ver)
	out["action"] = p.action
	newer := rel != nil && selfupdate.Compare(rel.Version, u.o.Current) > 0
	out["newer"] = newer
	var reason *T
	switch {
	case rel == nil && cerr != nil:
		reason = cerr // 已经是「检查新版本失败：…」
	case rel == nil && at.IsZero():
		reason = ptrT(Tf("还没有检查过更新"))
	case rel == nil:
		reason = ptrT(Tf("还没有发布任何正式版"))
	case !newer:
		reason = ptrT(Tf("已是最新版本"))
	case p.reason != nil:
		reason = p.reason
	default:
		if a := findAsset(rel, p.asset); a != nil {
			out["asset"] = map[string]any{"name": a.Name, "size": a.Size}
		} else {
			reason = ptrT(Tf("这个版本没有本平台的安装包（%s）", p.asset))
		}
		if reason == nil && (findAsset(rel, selfupdate.SumsName) == nil || findAsset(rel, selfupdate.SigName) == nil) {
			reason = ptrT(Tf("这个版本缺少签名清单（SHA256SUMS、SHA256SUMS.sig），不能在线安装"))
		}
	}
	out["can_install"], out["reason"] = reason == nil, ""
	if reason != nil {
		out["reason"] = reason.In(lang)
	}
	if m := u.manifest(); m != nil && rel != nil && m.Version == rel.Version && m.Name == p.asset {
		if st, err := os.Stat(filepath.Join(u.dir, m.Name)); err == nil && st.Mode().IsRegular() {
			out["downloaded"] = filepath.Join(u.dir, m.Name)
		}
	}
	return out
}

// ---------- update.download ----------

// update.download {op?} → {path, version, size, sha256}
func (c *Core) mUpdateDownload(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Op string `json:"op"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	u := c.updater
	if !u.downloading.CompareAndSwap(false, true) {
		return nil, Errf(CodeUpdateFailed, "正在下载新版本，请等这次下载结束")
	}
	defer u.downloading.Store(false)
	if u.release() == nil {
		// 还没查过：用户主动要下载，按「检查更新」联网查一次
		if err := u.check(ctx, true); err != nil {
			return nil, err
		}
	}
	rel := u.release()
	if rel == nil {
		return nil, Errf(CodeUpdateUnavailable, "还没有发布任何正式版")
	}
	if selfupdate.Compare(rel.Version, u.o.Current) <= 0 {
		return nil, Errf(CodeUpdateUnavailable, "已是最新版本（不接受降级或重复安装）")
	}
	plan := u.plan(rel.Version)
	if plan.reason != nil {
		return nil, errT(CodeUpdateUnavailable, *plan.reason)
	}
	pkg, sumsA, sigA := findAsset(rel, plan.asset), findAsset(rel, selfupdate.SumsName), findAsset(rel, selfupdate.SigName)
	if pkg == nil {
		return nil, Errf(CodeUpdateUnavailable, "这个版本没有本平台的安装包（%s）", plan.asset)
	}
	if sumsA == nil || sigA == nil {
		return nil, Errf(CodeUpdateUnavailable, "这个版本缺少签名清单（SHA256SUMS、SHA256SUMS.sig），不能在线安装")
	}
	return u.download(ctx, rel.Version, pkg, sumsA, sigA, in.Op)
}

func (u *updater) download(ctx context.Context, ver string, pkg, sumsA, sigA *selfupdate.Asset, op string) (map[string]any, error) {
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return nil, Errf(CodeIOError, "无法创建 %s：%v", u.dir, err)
	}
	dest := filepath.Join(u.dir, pkg.Name)
	// 先验签名清单，再下载大文件
	sums, err := u.fetchAsset(ctx, sumsA, 1<<20)
	if err != nil {
		return nil, err
	}
	sig, err := u.fetchAsset(ctx, sigA, 4<<10)
	if err != nil {
		return nil, err
	}
	if err := selfupdate.VerifySums(u.o.PublicKey, sums, sig); err != nil {
		u.c.log.Warn("客户端更新的签名清单验签失败", "version", ver)
		return nil, Errf(CodeUpdateBadSignature, "发布签名无效：SHA256SUMS 不是 Lemi 官方签发的，拒绝安装")
	}
	list, err := selfupdate.ParseSums(sums)
	if err != nil {
		return nil, Errf(CodeUpdateBadSignature, "签名清单格式不正确：%v", err)
	}
	want, ok := list[pkg.Name]
	if !ok {
		return nil, Errf(CodeUpdateBadSignature, "签名清单里没有 %s（清单与版本 %s 不符），拒绝安装", pkg.Name, ver)
	}
	result := func(n int64) map[string]any {
		return map[string]any{"path": dest, "version": ver, "size": n, "sha256": want}
	}
	// 已经下载并校验过同一个包
	if m := u.manifest(); m != nil && m.Name == pkg.Name && m.Version == ver && m.SHA256 == want {
		if got, n, err := sha256File(dest); err == nil && got == want {
			prog := u.c.newProgress(op, n)
			prog.done = n
			prog.finish()
			return result(n), nil
		}
	}
	u.dropDownload(u.manifest())
	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, Errf(CodeIOError, "无法写入 %s：%v", u.dir, err)
	}
	saved := false
	defer func() {
		if !saved {
			_ = f.Close()
			_ = os.Remove(part)
		}
	}()
	resp, err := u.getAsset(ctx, pkg)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	total := pkg.Size
	if total <= 0 {
		total = resp.ContentLength
	}
	if total <= 0 {
		total = -1
	}
	prog := u.c.newProgress(op, total)
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), &countingReader{r: io.LimitReader(resp.Body, maxUpdatePackage+1), p: prog})
	if err != nil {
		if ctx.Err() != nil {
			return nil, toRPCError(ctx.Err())
		}
		return nil, Errf(CodeUpdateFailed, "下载 %s 失败：%v", pkg.Name, err)
	}
	if n > maxUpdatePackage {
		return nil, Errf(CodeUpdateFailed, "%s 超过大小上限", pkg.Name)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		u.c.log.Warn("客户端更新的安装包与签名清单不一致，已删除", "name", pkg.Name)
		return nil, Errf(CodeUpdateBadSignature, "安装包 %s 的 SHA-256 与签名清单不一致，已删除", pkg.Name)
	}
	if err := f.Sync(); err != nil {
		return nil, Errf(CodeIOError, "写入失败：%v", err)
	}
	if err := f.Close(); err != nil {
		return nil, Errf(CodeIOError, "写入失败：%v", err)
	}
	if err := os.Rename(part, dest); err != nil {
		return nil, Errf(CodeIOError, "保存失败：%v", err)
	}
	saved = true
	m := updateManifest{Name: pkg.Name, Version: ver, SHA256: want, Size: n, At: time.Now().UnixMilli()}
	b, _ := json.Marshal(m)
	if err := writeFileAtomic(filepath.Join(u.dir, updateManifestName), b, 0o600); err != nil {
		_ = os.Remove(dest)
		return nil, Errf(CodeIOError, "保存失败：%v", err)
	}
	u.prune(pkg.Name)
	prog.finish()
	u.c.log.Info("已下载并校验客户端新版本", "version", ver, "name", pkg.Name, "size", n)
	return result(n), nil
}

// getAsset 先从文件自己的地址（官网镜像或 GitHub）取，失败且有备用地址（GitHub）时改用备用地址。
func (u *updater) getAsset(ctx context.Context, a *selfupdate.Asset) (*http.Response, error) {
	resp, err := u.get(ctx, a.URL)
	if err != nil && a.Fallback != "" && a.Fallback != a.URL && ctx.Err() == nil {
		u.c.log.Info("官网镜像下载失败，改从 GitHub 下载", "name", a.Name, "err", err)
		return u.get(ctx, a.Fallback)
	}
	return resp, err
}

func (u *updater) fetchAsset(ctx context.Context, a *selfupdate.Asset, limit int64) ([]byte, error) {
	b, err := u.fetch(ctx, a.URL, limit)
	if err != nil && a.Fallback != "" && a.Fallback != a.URL && ctx.Err() == nil {
		u.c.log.Info("官网镜像下载失败，改从 GitHub 下载", "name", a.Name, "err", err)
		return u.fetch(ctx, a.Fallback, limit)
	}
	return b, err
}

// get 下载用：只许 HTTPS。
func (u *updater) get(ctx context.Context, rawURL string) (*http.Response, error) {
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, Errf(CodeUpdateFailed, "下载地址不是 HTTPS，已拒绝")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, Errf(CodeUpdateFailed, "下载地址不正确：%v", err)
	}
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := u.o.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, toRPCError(ctx.Err())
		}
		return nil, Errf(CodeUpdateFailed, "下载 %s 失败：%v", path.Base(rawURL), shortNetErr(err))
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, Errf(CodeUpdateFailed, "下载 %s 失败：HTTP %d", path.Base(rawURL), resp.StatusCode)
	}
	return resp, nil
}

func (u *updater) fetch(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	resp, err := u.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, toRPCError(ctx.Err())
		}
		return nil, Errf(CodeUpdateFailed, "下载 %s 失败：%v", path.Base(rawURL), err)
	}
	if int64(len(b)) > limit {
		return nil, Errf(CodeUpdateFailed, "%s 超过大小上限", path.Base(rawURL))
	}
	return b, nil
}

// sha256File 文件的 SHA-256（小写十六进制）与大小。
func sha256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ---------- update.apply ----------

// update.apply {path, pid?} → {action: "quit", version, helper} | {action: "manual", version, path, command, message}
func (c *Core) mUpdateApply(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Path string `json:"path"`
		PID  int    `json:"pid"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	u := c.updater
	m := u.manifest()
	if m == nil {
		return nil, Errf(CodeUpdateUnavailable, "还没有下载新版本（先用 update.download 下载）")
	}
	pkg := filepath.Join(u.dir, m.Name)
	if in.Path == "" || filepath.Clean(in.Path) != pkg {
		return nil, badRequest("只能安装 update.download 下载并校验过的安装包")
	}
	if selfupdate.Compare(m.Version, u.o.Current) <= 0 {
		return nil, Errf(CodeUpdateUnavailable, "不接受降级或重复安装（当前 %s，安装包 %s）", u.o.Current, m.Version)
	}
	plan := u.plan(m.Version)
	if plan.reason != nil {
		return nil, errT(CodeUpdateUnavailable, *plan.reason)
	}
	if plan.asset != m.Name {
		return nil, Errf(CodeUpdateUnavailable, "安装包 %s 不适用于这台电脑（应为 %s）", m.Name, plan.asset)
	}
	// 再核对一次：下载之后文件不能被动过
	if got, _, err := sha256File(pkg); err != nil || got != m.SHA256 {
		u.dropDownload(m)
		return nil, Errf(CodeUpdateBadSignature, "安装包已损坏或被改动，已删除，请重新下载")
	}
	if plan.action == updateActionManual {
		cmd := manualInstallCommand(plan.kind, pkg)
		return map[string]any{"action": updateActionManual, "version": m.Version, "path": pkg, "command": cmd,
			"message": c.tr(Tf("Lemi %s 的安装包已下载并校验。Lemi 是用包管理器安装的，请在终端里运行下面的命令完成升级，然后重新打开 Lemi。", m.Version))}, nil
	}
	if !u.applying.CompareAndSwap(false, true) {
		return nil, Errf(CodeUpdateFailed, "已经在安装了")
	}
	helper, err := u.prepareHelper()
	if err != nil {
		u.applying.Store(false)
		return nil, err
	}
	var pids []int
	ui := in.PID
	if ui <= 0 {
		ui = os.Getppid()
	}
	if ui > 1 {
		pids = append(pids, ui)
	}
	if !u.o.NoWaitCore {
		pids = append(pids, os.Getpid())
	}
	hp := helperParams{data: c.dataDir, kind: plan.kind, pkg: pkg, sum: m.SHA256, ver: m.Version, target: plan.target, pids: pids}
	if !u.o.NoRelaunch {
		hp.relaunch = plan.relaunch
	}
	args := helperArgs(hp)
	if err := selfupdate.SpawnDetached(helper, args...); err != nil {
		u.applying.Store(false)
		_ = os.RemoveAll(filepath.Dir(helper))
		return nil, Errf(CodeUpdateFailed, "启动替换程序失败：%v", err)
	}
	c.log.Info("已启动替换程序，等界面退出后安装", "version", m.Version, "kind", plan.kind, "target", plan.target)
	return map[string]any{"action": updateActionQuit, "version": m.Version, "helper": append([]string{helper}, args...)}, nil
}

// prepareHelper 把核心程序拷到 <数据目录>/update/helper-*/ 当替换程序：Windows 上运行中的 lemi-core.exe 不能被覆盖，
// 替换程序不能在要替换的目录里运行；其他系统一样处理。
func (u *updater) prepareHelper() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", Errf(CodeUpdateFailed, "找不到核心程序：%v", err)
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return "", Errf(CodeIOError, "无法创建 %s：%v", u.dir, err)
	}
	dir, err := os.MkdirTemp(u.dir, "helper-")
	if err != nil {
		return "", Errf(CodeIOError, "无法创建替换程序目录：%v", err)
	}
	name := "lemi-core"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dst := filepath.Join(dir, name)
	if err := copyFile(exe, dst, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return "", Errf(CodeIOError, "准备替换程序失败：%v", err)
	}
	return dst, nil
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// helperParams 替换程序的参数。
type helperParams struct {
	data, kind, pkg, sum, ver, target, relaunch string
	pids                                        []int
}

// helperArgs 替换程序的命令行（lemi-core desktop-update …，见 RunUpdateHelper）。
func helperArgs(p helperParams) []string {
	args := []string{"desktop-update", "--data", p.data, "--kind", p.kind, "--package", p.pkg, "--sha256", p.sum, "--version", p.ver, "--target", p.target}
	for _, pid := range p.pids {
		args = append(args, "--wait-pid", strconv.Itoa(pid))
	}
	if p.relaunch != "" {
		args = append(args, "--relaunch", p.relaunch)
	}
	return args
}

// manualInstallCommand deb / rpm 的安装命令：用这台电脑上有的包管理器装刚下载并校验过的包。
func manualInstallCommand(kind, pkg string) string {
	q := shellQuote(pkg)
	has := func(bin string) bool {
		_, err := exec.LookPath(bin)
		return err == nil
	}
	switch kind {
	case installDeb:
		if has("apt") {
			return "sudo apt install " + q
		}
		return "sudo dpkg -i " + q
	case installRPM:
		switch {
		case has("dnf"):
			return "sudo dnf install " + q
		case has("zypper"):
			return "sudo zypper install " + q
		case has("yum"):
			return "sudo yum install " + q
		}
		return "sudo rpm -U " + q
	}
	return ""
}

// shellQuote 用单引号包起来（POSIX shell）。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// helloFields core.hello 里上次更新的结果：成功 updated，失败 update_error（核心这次运行内一直带着）。
func (u *updater) helloFields(out map[string]any, lang string) {
	if u == nil || u.last == nil {
		return
	}
	r := u.last
	if r.OK {
		out["updated"] = map[string]any{"from": r.From, "to": r.To, "at": r.At}
	} else {
		msg := r.Message
		if lang == "en" && r.MessageEn != "" {
			msg = r.MessageEn
		}
		out["update_error"] = map[string]any{"version": r.To, "message": msg, "at": r.At}
	}
}

func ptrT(t T) *T { return &t }

// selfupdate 检查新版本失败的几种写法（中文）：按格式重建成可本地化的文字，界面语言是英文时也能给出英文说明。
const checkFailedPrefix = "检查新版本失败："

var (
	reCheckRateLimited = regexp.MustCompile(`^检查新版本失败：GitHub 接口限流（HTTP (\d+)），稍后再试$`)
	reCheckHTTPStatus  = regexp.MustCompile(`^检查新版本失败：HTTP (\d+)$`)
	reCheckBadBody     = regexp.MustCompile(`^检查新版本失败：返回内容无法解析：(.*)$`)
)

func checkErrT(err error) T {
	s := err.Error()
	if m := reCheckRateLimited.FindStringSubmatch(s); m != nil {
		return Tf("检查新版本失败：GitHub 接口限流（HTTP %s），稍后再试", m[1])
	}
	if m := reCheckHTTPStatus.FindStringSubmatch(s); m != nil {
		return Tf("检查新版本失败：HTTP %s", m[1])
	}
	if m := reCheckBadBody.FindStringSubmatch(s); m != nil {
		return Tf("检查新版本失败：返回内容无法解析：%s", m[1])
	}
	if strings.HasPrefix(s, checkFailedPrefix) {
		if inner := errors.Unwrap(err); inner != nil {
			return Tf("检查新版本失败：%v", shortNetErr(inner))
		}
	}
	return Tf("%v", err)
}
