package desktop

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/selfupdate"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
	"github.com/gofrs/flock"
)

// 替换程序 `lemi-core desktop-update`（docs/desktop.md §11.4）：由 update.apply 拷到数据目录里独立启动，
// 等界面与核心进程退出 → 再核对一次安装包 → 按安装方式安装 → 写下结果（核心下次启动时 core.hello 带回）→ 重新打开 Lemi。
//
//   - app_bundle（macOS）：hdiutil 挂载 DMG（不出现在 Finder）→ ditto 拷出 Lemi.app 到同一卷上的临时目录 → 校验代码签名完整、
//     且满足当前 .app 的签名要求（同一签名身份）→ 新核心能运行且版本对 → 与当前 .app 原子交换 → 卸载 DMG → open 重新打开。
//   - installer（Windows）：静默运行安装程序（/VERYSILENT /SUPPRESSMSGBOXES /NORESTART /CLOSEAPPLICATIONS），再打开 Lemi.exe。
//   - portable（Windows zip）/ tarball（Linux tar.gz）：解压到程序目录旁边的临时目录 → 检查 → 整目录换掉 → 打开界面程序。
//
// 任何一步失败都保留原来的程序（安装前的检查都在临时目录里做，换目录失败时改回去），失败原因写进
// <数据目录>/logs/update.log 与 <数据目录>/update/last.json，并照样重新打开（旧的）Lemi。

const updateWaitTimeout = 10 * time.Minute

type pidList []int

func (p *pidList) String() string {
	s := make([]string, len(*p))
	for i, v := range *p {
		s[i] = strconv.Itoa(v)
	}
	return strings.Join(s, ",")
}

func (p *pidList) Set(v string) error {
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fmt.Errorf("进程号不正确：%s", v)
	}
	*p = append(*p, n)
	return nil
}

type updateHelper struct {
	data, kind, pkg, sum, ver, target, relaunch string
	pids                                        pidList

	logMu sync.Mutex
	log   *os.File
}

// RunUpdateHelper 是 `lemi-core desktop-update` 子命令（只由客户端的 update.apply 启动）。
func RunUpdateHelper(args []string) error {
	h, err := parseHelperArgs(args)
	if err != nil {
		return err
	}
	return h.run()
}

func parseHelperArgs(args []string) (*updateHelper, error) {
	fs := flag.NewFlagSet("desktop-update", flag.ContinueOnError)
	h := &updateHelper{}
	fs.StringVar(&h.data, "data", "", "客户端数据目录")
	fs.StringVar(&h.kind, "kind", "", "安装方式：app_bundle | installer | portable | tarball")
	fs.StringVar(&h.pkg, "package", "", "已下载并校验过的安装包")
	fs.StringVar(&h.sum, "sha256", "", "安装包的 SHA-256")
	fs.StringVar(&h.ver, "version", "", "新版本号")
	fs.StringVar(&h.target, "target", "", "要替换的 Lemi.app 或程序目录")
	fs.StringVar(&h.relaunch, "relaunch", "", "装好后打开的程序（不给就不打开）")
	fs.Var(&h.pids, "wait-pid", "先等这个进程退出（可以写多次）")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 || h.data == "" || h.kind == "" || h.pkg == "" || h.sum == "" || h.ver == "" || h.target == "" {
		return nil, errors.New("用法：lemi-core desktop-update --data <目录> --kind <安装方式> --package <安装包> --sha256 <哈希> --version <版本> --target <位置> [--wait-pid <进程号>]… [--relaunch <程序>]（由客户端的 update.apply 启动）")
	}
	for _, p := range []string{h.data, h.pkg, h.target} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("路径必须是绝对路径：%s", p)
		}
	}
	if h.relaunch != "" && !filepath.IsAbs(h.relaunch) {
		return nil, fmt.Errorf("路径必须是绝对路径：%s", h.relaunch)
	}
	return h, nil
}

func (h *updateHelper) run() error {
	h.openLog()
	defer h.closeLog()
	// 同一时间只运行一个替换程序（例如界面又按返回的命令行启动了一次）：后来的什么都不做
	dir := filepath.Join(h.data, updateDirName)
	_ = os.MkdirAll(dir, 0o700)
	lock := flock.New(filepath.Join(dir, updateLockName))
	if ok, err := lock.TryLock(); err != nil || !ok {
		h.logf("另一个替换程序正在运行，这一个退出")
		return errors.New("另一个替换程序正在运行")
	}
	defer func() { _ = lock.Unlock() }()
	h.logf("替换程序启动：%s → %s，安装方式 %s，位置 %s", version.Version, h.ver, h.kind, h.target)
	if err := h.waitPIDs(time.Now().Add(updateWaitTimeout)); err != nil {
		// 界面没有退出：不安装，也不重新打开（它还开着）
		h.logf("没有安装：%v", err)
		h.record(err)
		return err
	}
	err := h.install()
	if err != nil {
		h.logf("没有安装，保留原来的程序：%v", err)
	} else {
		h.logf("已安装 %s", h.ver)
		_ = os.Remove(h.pkg)
		_ = os.Remove(filepath.Join(h.data, updateDirName, updateManifestName))
	}
	h.record(err)
	if h.relaunch != "" {
		if rerr := relaunchApp(h.kind, h.relaunch); rerr != nil {
			h.logf("重新打开 %s 失败：%v", h.relaunch, rerr)
		} else {
			h.logf("已重新打开 %s", h.relaunch)
		}
	}
	h.removeSelf()
	return err
}

func (h *updateHelper) openLog() {
	dir := filepath.Join(h.data, logsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "update.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		h.log = f
	}
}

func (h *updateHelper) closeLog() {
	if h.log != nil {
		_ = h.log.Close()
	}
}

func (h *updateHelper) logf(format string, a ...any) {
	line := time.Now().Format(time.RFC3339) + " " + fmt.Sprintf(format, a...) + "\n"
	h.logMu.Lock()
	defer h.logMu.Unlock()
	if h.log != nil {
		_, _ = h.log.WriteString(line)
	}
	_, _ = os.Stderr.WriteString(line)
}

// waitPIDs 等界面与核心进程退出（最多到 deadline）。
func (h *updateHelper) waitPIDs(deadline time.Time) error {
	for _, pid := range h.pids {
		if pid == os.Getpid() {
			continue
		}
		if !waitProcessExit(pid, deadline) {
			return fmt.Errorf("等 Lemi 退出超时（进程 %d 还在运行），没有安装", pid)
		}
	}
	return nil
}

// record 写下结果（<数据目录>/update/last.json），核心下次启动时读走并在 core.hello 里带回。
func (h *updateHelper) record(err error) {
	r := updateResult{OK: err == nil, From: version.Version, To: h.ver, At: time.Now().UnixMilli()}
	if err != nil {
		r.Message = err.Error()
	}
	b, _ := json.Marshal(r)
	if werr := writeFileAtomic(filepath.Join(h.data, updateDirName, updateResultName), b, 0o600); werr != nil {
		h.logf("写结果失败：%v", werr)
	}
}

// removeSelf 删掉 update.apply 拷出来的替换程序（Windows 上运行中的程序删不掉，留给核心下次启动时清理）。
func (h *updateHelper) removeSelf() {
	if runtime.GOOS == "windows" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := realPath(filepath.Dir(exe))
	if filepath.Dir(dir) == realPath(filepath.Join(h.data, updateDirName)) && strings.HasPrefix(filepath.Base(dir), "helper-") {
		_ = os.RemoveAll(dir)
	}
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func (h *updateHelper) install() error {
	if selfupdate.Compare(h.ver, version.Version) <= 0 {
		return fmt.Errorf("不接受降级或重复安装（当前 %s，安装包 %s）", version.Version, h.ver)
	}
	got, _, err := sha256File(h.pkg)
	if err != nil {
		return fmt.Errorf("读取安装包失败：%w", err)
	}
	if !strings.EqualFold(got, h.sum) {
		return errors.New("安装包的 SHA-256 与核心校验过的不一致（文件被改动过），拒绝安装")
	}
	switch h.kind {
	case installAppBundle:
		return h.installApp()
	case installInstaller:
		return h.runInstaller()
	case installPortable:
		return h.replaceDir(true)
	case installTarball:
		return h.replaceDir(false)
	}
	return fmt.Errorf("替换程序不支持安装方式 %s", h.kind)
}

// installerArgs 静默运行安装程序（Inno Setup，lemi-desktop/windows/installer/Lemi.iss）的参数：不显示界面与提示框、
// 不重启系统、用重启管理器关掉还开着的 Lemi，安装日志写到 logFile。
func installerArgs(logFile string) []string {
	return []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/CLOSEAPPLICATIONS", "/SP-", "/LOG=" + logFile}
}

// replaceDir 解压版：解压到程序目录旁边的临时目录（同一个卷，换目录是改名），检查后整目录换掉。
func (h *updateHelper) replaceDir(isZip bool) error {
	ui, core := "Lemi", "lemi-core"
	if h.kind == installPortable {
		ui, core = "Lemi.exe", "lemi-core.exe"
	}
	parent := filepath.Dir(h.target)
	stage, err := os.MkdirTemp(parent, ".Lemi-update-")
	if err != nil {
		return fmt.Errorf("没有权限写入 %s：%w", parent, err)
	}
	keep := false
	defer func() {
		if !keep {
			if err := os.RemoveAll(stage); err != nil {
				h.logf("清理临时目录 %s 失败：%v", stage, err)
			}
		}
	}()
	unpacked := filepath.Join(stage, "new")
	if err := extractArchive(h.pkg, isZip, unpacked); err != nil {
		return err
	}
	root := singleRoot(unpacked)
	for _, name := range []string{ui, core} {
		st, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("安装包里没有 %s", name)
		}
	}
	if err := checkCoreVersion(filepath.Join(root, core), h.ver); err != nil {
		return err
	}
	stranded, err := swapIn(root, h.target)
	if stranded != "" {
		keep = true
		h.logf("旧程序留在 %s，请手动移回 %s", stranded, h.target)
	}
	return err
}

// swapIn 把 newPath（与 target 在同一个目录下的临时目录里）换到 target：能原子交换的文件系统直接交换（交换后 newPath 是旧的，
// 随临时目录删掉）；否则先把 target 改名移开、再把新的改名过去，第二步失败时改回去。stranded 不为空表示改回也失败了，
// 旧程序还在那个位置，调用方不能删它。
func swapIn(newPath, target string) (stranded string, err error) {
	if exchangePaths(newPath, target) == nil {
		return "", nil
	}
	old := newPath + ".old"
	if err := os.Rename(target, old); err != nil {
		return "", fmt.Errorf("移开旧程序失败（旧程序没有改动）：%w", err)
	}
	if err := os.Rename(newPath, target); err != nil {
		if rerr := os.Rename(old, target); rerr != nil {
			return old, fmt.Errorf("放入新程序失败：%v；改回旧程序也失败：%v", err, rerr)
		}
		return "", fmt.Errorf("放入新程序失败（已改回旧程序）：%w", err)
	}
	return "", nil
}

// parseDesignatedRequirement 从 codesign -d -r- 的输出里取 designated 要求（隐式生成的那一行前面带「# 」）。
func parseDesignatedRequirement(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "# ")
		if r, ok := strings.CutPrefix(line, "designated => "); ok {
			return strings.TrimSpace(r)
		}
	}
	return ""
}

// singleRoot 解压出来只有一个目录时用它（安装包里带一层同名目录）。
func singleRoot(dir string) string {
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(dir, entries[0].Name())
	}
	return dir
}

// checkCoreVersion 运行新核心的 version：确认它能在这台电脑上运行，且版本号对得上。
func checkCoreVersion(core, want string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, core, "version")
	hideConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("新版本的核心无法在这台电脑上运行：%v", err)
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "lemi" || strings.TrimPrefix(f[1], "v") != strings.TrimPrefix(want, "v") {
		return fmt.Errorf("新版本的核心报告的版本与 %s 不符：%s", want, line)
	}
	return nil
}

const (
	maxUnpackSize  = 4 << 30
	maxUnpackFiles = 20000
)

// extractArchive 解压安装包到 dest：只接受普通文件与目录（链接、设备等一律拒绝），路径不能是绝对路径或跳出 dest，
// 总大小与文件数有上限。
func extractArchive(pkg string, isZip bool, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	var total int64
	files := 0
	target := func(name string) (string, bool, error) {
		n := path.Clean(strings.ReplaceAll(name, `\`, "/"))
		if n == "." || n == "/" {
			return "", false, nil
		}
		if path.IsAbs(n) || n == ".." || strings.HasPrefix(n, "../") || strings.ContainsAny(n, ":\x00") {
			return "", false, fmt.Errorf("安装包里有不安全的路径：%s", name)
		}
		return filepath.Join(dest, filepath.FromSlash(n)), true, nil
	}
	write := func(p string, r io.Reader, mode os.FileMode) error {
		files++
		if files > maxUnpackFiles {
			return errors.New("安装包里的文件太多")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return fmt.Errorf("解压失败：%w", err)
		}
		n, err := io.Copy(f, io.LimitReader(r, maxUnpackSize-total+1))
		total += n
		if err == nil && total > maxUnpackSize {
			err = errors.New("安装包解压后超过大小上限")
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
	perm := func(m os.FileMode) os.FileMode {
		m = m.Perm() | 0o600
		if m&0o100 != 0 {
			m |= 0o055 // 可执行文件给组与其他人读和执行（同 0755）
		}
		return m
	}
	if isZip {
		zr, err := zip.OpenReader(pkg)
		if err != nil {
			return fmt.Errorf("安装包不是有效的 zip：%w", err)
		}
		defer zr.Close()
		for _, f := range zr.File {
			p, ok, err := target(f.Name)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			mode := f.Mode()
			switch {
			case mode.IsDir() || strings.HasSuffix(f.Name, "/"):
				if err := os.MkdirAll(p, 0o755); err != nil {
					return err
				}
			case mode.IsRegular():
				rc, err := f.Open()
				if err != nil {
					return fmt.Errorf("安装包已损坏：%w", err)
				}
				m := perm(mode)
				if mode.Perm() == 0 {
					m = 0o644 // Windows 上打的 zip 不带权限
				}
				err = write(p, rc, m)
				rc.Close()
				if err != nil {
					return err
				}
			default:
				return fmt.Errorf("安装包里有不支持的文件类型：%s", f.Name)
			}
		}
		return nil
	}
	fh, err := os.Open(pkg)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return fmt.Errorf("安装包不是有效的 tar.gz：%w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("安装包不是有效的 tar.gz：%w", err)
		}
		p, ok, err := target(hd.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		switch hd.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := write(p, tr, perm(os.FileMode(hd.Mode))); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
		default:
			return fmt.Errorf("安装包里有不支持的文件类型：%s", hd.Name)
		}
	}
}
