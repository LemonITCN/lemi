package dumptools

// PostgreSQL 工具族（docs/drivers/postgres.md §14）：pg_dump / pg_restore / psql 13–18，按服务器主版本选择，
// 清单单独放在 manifest_postgres.json（{"postgres": {"versions": […]}}，与主干分节后的 manifest.json 形状一致，合并时挪进去）。
// 口令经临时 PGPASSFILE（0600，用完删除），连接参数全部在 --dbname 连接串里，子进程环境去掉全部 PG* 变量；
// 经 SSH 隧道或代理的连接在本机回环地址开临时转发。

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed manifest_postgres.json
var pgManifestJSON []byte

// PGMinMajor 是工具族里最老的客户端主版本（更老的服务器用它）。
const PGMinMajor = 13

// ParsePGManifest 解析 PostgreSQL 工具清单（{"postgres": {"versions": […]}}）。
func ParsePGManifest(b []byte) (*Manifest, error) {
	var doc struct {
		Postgres Manifest `json:"postgres"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("PostgreSQL 工具清单格式不正确：%w", err)
	}
	m := &doc.Postgres
	for i, v := range m.Versions {
		if !validVersion(v.Version) || v.Tag == "" || strings.ContainsAny(v.Tag, "/\\") {
			return nil, fmt.Errorf("PostgreSQL 工具清单第 %d 项不正确", i+1)
		}
		if v.Series == "" {
			m.Versions[i].Series = strings.SplitN(v.Version, ".", 2)[0]
		}
		if _, err := strconv.Atoi(m.Versions[i].Series); err != nil {
			return nil, fmt.Errorf("PostgreSQL 工具清单 %s 的主版本不正确", v.Version)
		}
		for p, f := range v.Files {
			if f.Name == "" || strings.ContainsAny(f.Name, "/\\") || len(f.SHA256) != 64 {
				return nil, fmt.Errorf("PostgreSQL 工具清单 %s/%s 不正确", v.Version, p)
			}
		}
	}
	return m, nil
}

// BuiltinPG 返回随程序发布的 PostgreSQL 工具清单。
func BuiltinPG() *Manifest {
	m, err := ParsePGManifest(pgManifestJSON)
	if err != nil {
		panic(err)
	}
	return m
}

// PGServerMajor 由 server_version_num（例如 160004）取主版本；9.x 及更早返回 9（按最老的客户端处理）。
func PGServerMajor(versionNum int) int { return versionNum / 10000 }

// PickPG 为服务器主版本选客户端：pg_dump 不能导出比自己新的服务器，所以用不低于服务器主版本的最老客户端
// （12 及以下用 13）；服务器比清单里最新的客户端还新时返回错误。
func (m *Manifest) PickPG(serverMajor int, platform string) (*Version, []string, error) {
	var warns []string
	want := serverMajor
	if want < PGMinMajor {
		if serverMajor > 0 && serverMajor < 12 {
			warns = append(warns, fmt.Sprintf("服务器是 PostgreSQL %d，低于 Lemi 支持的 12，改用 %d 的客户端，可能有不兼容", serverMajor, PGMinMajor))
		}
		want = PGMinMajor
	}
	var cands []*Version
	for i := range m.Versions {
		if _, ok := m.Versions[i].Files[platform]; ok {
			cands = append(cands, &m.Versions[i])
		}
	}
	if len(cands) == 0 {
		return nil, warns, fmt.Errorf("PostgreSQL 工具清单里没有适用于本平台（%s）的客户端，请改用 Lemi 自研导出器，或由实例管理员指定服务器上已安装的 pg_dump", platform)
	}
	sort.Slice(cands, func(i, j int) bool { return CompareVersions(cands[i].Version, cands[j].Version) < 0 })
	major := func(v *Version) int { n, _ := strconv.Atoi(v.Series); return n }
	var best *Version
	for _, v := range cands {
		if major(v) == want {
			best = v // 同主版本取最新
		}
	}
	if best != nil {
		return best, warns, nil
	}
	next := 0
	for _, v := range cands {
		if mj := major(v); mj > want && (next == 0 || mj < next) {
			next = mj
		}
	}
	for _, v := range cands {
		if major(v) == next {
			best = v // 不低于目标的最老主版本里取最新
		}
	}
	if best != nil {
		warns = append(warns, fmt.Sprintf("工具清单里没有 PostgreSQL %d 的客户端，改用 %s", want, best.Version))
		return best, warns, nil
	}
	return nil, warns, fmt.Errorf("服务器 PostgreSQL %d 比工具清单里最新的客户端（%s）还新，pg_dump 不能导出更新的服务器，请改用 Lemi 自研导出器", serverMajor, cands[len(cands)-1].Version)
}

// PGTool 是一套可用的 PostgreSQL 客户端。
type PGTool struct {
	Version   string `json:"version"`
	Major     int    `json:"major"`
	PgDump    string `json:"pg_dump"`
	PgRestore string `json:"pg_restore"`
	Psql      string `json:"psql"`
	Source    string `json:"source"` // bundled | preinstalled | custom
}

// PGCustom 是管理员指定的服务器上已安装的客户端。
type PGCustom struct {
	PgDump    string `json:"pg_dump_path"`
	PgRestore string `json:"pg_restore_path"`
	Psql      string `json:"psql_path"`
}

// PGManager 管理 PostgreSQL 客户端的下载与查找（布局同 mysql：<Dir>/postgres-<版本>/<平台>/bin/…）。
type PGManager struct {
	Dir          string
	BaseURL      string
	Client       *http.Client
	Manifest     *Manifest
	Preinstalled string
	Custom       func() PGCustom
	mu           sync.Mutex
	locks        map[string]*sync.Mutex
}

// NewPGManager 创建管理器。
func NewPGManager(dir, baseURL string) *PGManager {
	return &PGManager{Dir: dir, BaseURL: strings.TrimRight(baseURL, "/"), Manifest: BuiltinPG(), Client: &http.Client{Timeout: downloadTimout}}
}

func (m *PGManager) lock(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks == nil {
		m.locks = map[string]*sync.Mutex{}
	}
	l := m.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[key] = l
	}
	return l
}

// InstallDir 某版本某平台的解压目录。
func (m *PGManager) InstallDir(version, platform string) string {
	return filepath.Join(m.Dir, "postgres-"+version, platform)
}

func pgToolAt(dir string, v *Version, platform string, needMarker bool) *PGTool {
	major, _ := strconv.Atoi(v.Series)
	t := &PGTool{Version: v.Version, Major: major, Source: "bundled",
		PgDump: filepath.Join(dir, "bin", exeName("pg_dump", platform)), PgRestore: filepath.Join(dir, "bin", exeName("pg_restore", platform)),
		Psql: filepath.Join(dir, "bin", exeName("psql", platform))}
	for _, p := range []string{t.PgDump, t.PgRestore, t.Psql} {
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return nil
		}
	}
	if needMarker {
		if _, err := os.Stat(filepath.Join(dir, ".lemi-ok")); err != nil {
			return nil
		}
	}
	return t
}

// Installed 已安装的工具：先看数据目录里下载的（带完成标记），再看只读的预装目录。
func (m *PGManager) Installed(v *Version, platform string) *PGTool {
	if t := pgToolAt(m.InstallDir(v.Version, platform), v, platform, true); t != nil {
		return t
	}
	if m.Preinstalled != "" {
		if t := pgToolAt(filepath.Join(m.Preinstalled, "postgres-"+v.Version, platform), v, platform, false); t != nil {
			t.Source = "preinstalled"
			return t
		}
	}
	return nil
}

// Install 下载、校验 SHA-256 并安全解压一个版本（已安装则直接返回）。
func (m *PGManager) Install(ctx context.Context, v *Version, platform string, progress func(done, total int64)) (*PGTool, error) {
	f, ok := v.Files[platform]
	if !ok {
		return nil, fmt.Errorf("PostgreSQL 客户端 %s 没有本平台（%s）的工具包", v.Version, platform)
	}
	l := m.lock(v.Version + "/" + platform)
	l.Lock()
	defer l.Unlock()
	if t := m.Installed(v, platform); t != nil {
		return t, nil
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp(m.Dir, ".download-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	archive := filepath.Join(tmpDir, "pkg")
	dl := &Manager{BaseURL: m.BaseURL, Client: m.Client}
	if err := dl.download(ctx, v.Tag, f, archive, progress); err != nil {
		return nil, err
	}
	stage := filepath.Join(tmpDir, "stage")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, err
	}
	if strings.HasSuffix(f.Name, ".zip") {
		err = extractZip(archive, stage)
	} else {
		err = extractTarGz(archive, stage)
	}
	if err != nil {
		return nil, fmt.Errorf("解压 PostgreSQL 客户端工具包失败：%w", err)
	}
	for _, name := range []string{"pg_dump", "pg_restore", "psql"} {
		p := filepath.Join(stage, "bin", exeName(name, platform))
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("PostgreSQL 客户端工具包里缺少 bin/%s", exeName(name, platform))
		}
		_ = os.Chmod(p, 0o755)
	}
	if err := pgSelfTest(ctx, filepath.Join(stage, "bin", exeName("pg_dump", platform)), v.Version); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(stage, ".lemi-ok"), []byte(f.SHA256+"\n"), 0o600); err != nil {
		return nil, err
	}
	final := m.InstallDir(v.Version, platform)
	_ = os.RemoveAll(final)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, final); err != nil {
		return nil, err
	}
	t := m.Installed(v, platform)
	if t == nil {
		return nil, errors.New("安装 PostgreSQL 客户端后找不到程序")
	}
	return t, nil
}

// pgSelfTest 在本机运行一次解压出来的 pg_dump --version 再标记安装完成：Linux 包要求 glibc 不低于提取时的发行版
// （docs/drivers/postgres.md §14），系统太旧、数据目录挂载为 noexec 等情况在这里就报出来，而不是等到备份时。
func pgSelfTest(ctx context.Context, exe, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Env = cleanPGEnv()
	out, err := cmd.CombinedOutput()
	msg := strings.TrimSpace(string(out))
	if r := []rune(msg); len(r) > 500 {
		msg = string(r[:500]) + "…"
	}
	if err != nil {
		if ctx.Err() != nil && msg == "" {
			msg = "运行超时"
		} else if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("下载的 PostgreSQL 客户端 %s 在本机无法运行：%s（Linux 版对 glibc 版本有最低要求，见工具包里的 README-lemi.txt；"+
			"可改用 Lemi 自研导出器，或由实例管理员指定服务器上已安装的 pg_dump）", version, msg)
	}
	got, _, perr := parsePGVersion(msg)
	if perr != nil || got != version {
		return fmt.Errorf("PostgreSQL 客户端工具包里的 pg_dump 自报版本与清单（%s）不符：%s", version, msg)
	}
	return nil
}

// Remove 删除已安装的版本（所有平台）。
func (m *PGManager) Remove(version string) error {
	if !validVersion(version) {
		return errors.New("版本号不正确")
	}
	return os.RemoveAll(filepath.Join(m.Dir, "postgres-"+version))
}

var rePGVer = regexp.MustCompile(`\(PostgreSQL\)\s+(\d+)(?:\.(\d+))?`)

// DetectPGVersion 运行 `<程序> --version` 读取版本号（例如 pg_dump (PostgreSQL) 17.2）。
func DetectPGVersion(ctx context.Context, exe string) (string, int, error) {
	if !filepath.IsAbs(exe) {
		return "", 0, errors.New("请填写程序的绝对路径")
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return "", 0, fmt.Errorf("程序不存在：%w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", 0, errors.New("不是普通文件")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Env = cleanPGEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", 0, fmt.Errorf("运行 %s --version 失败：%v", filepath.Base(exe), err)
	}
	return parsePGVersion(string(out))
}

func parsePGVersion(s string) (string, int, error) {
	m := rePGVer.FindStringSubmatch(s)
	if m == nil {
		return "", 0, errors.New("不是可用的 PostgreSQL 客户端程序")
	}
	major, _ := strconv.Atoi(m[1])
	v := m[1]
	if m[2] != "" {
		v += "." + m[2]
	}
	return v, major, nil
}

// CustomPGTool 校验并返回管理员指定的客户端（都没填返回 nil）。
func CustomPGTool(ctx context.Context, c PGCustom) (*PGTool, error) {
	if c.PgDump == "" && c.PgRestore == "" && c.Psql == "" {
		return nil, nil
	}
	if c.PgDump == "" || c.PgRestore == "" || c.Psql == "" {
		return nil, errors.New("请同时指定 pg_dump、pg_restore 与 psql 的路径")
	}
	v, major, err := DetectPGVersion(ctx, c.PgDump)
	if err != nil {
		return nil, fmt.Errorf("pg_dump：%w", err)
	}
	for _, p := range []string{c.PgRestore, c.Psql} {
		if _, _, err := DetectPGVersion(ctx, p); err != nil {
			return nil, fmt.Errorf("%s：%w", filepath.Base(p), err)
		}
	}
	return &PGTool{Version: v, Major: major, PgDump: c.PgDump, PgRestore: c.PgRestore, Psql: c.Psql, Source: "custom"}, nil
}

// Resolve 为服务器选一套客户端：管理员指定了路径就用它（主版本低于服务器时报错）；否则按清单选，没装且 autoInstall 时下载安装。
func (m *PGManager) Resolve(ctx context.Context, serverVersionNum int, autoInstall bool, progress func(done, total int64)) (*PGTool, []string, error) {
	major := PGServerMajor(serverVersionNum)
	if m.Custom != nil {
		if c := m.Custom(); c.PgDump != "" || c.PgRestore != "" || c.Psql != "" {
			t, err := CustomPGTool(ctx, c)
			if err != nil {
				return nil, nil, fmt.Errorf("系统设置里指定的 PostgreSQL 客户端不可用：%w", err)
			}
			if t.Major < major {
				return nil, nil, fmt.Errorf("系统设置里指定的 pg_dump 是 %d，低于服务器的 %d，pg_dump 不能导出更新的服务器", t.Major, major)
			}
			return t, nil, nil
		}
	}
	platform, err := Platform()
	if err != nil {
		return nil, nil, err
	}
	v, warns, err := m.Manifest.PickPG(major, platform)
	if err != nil {
		return nil, warns, err
	}
	if t := m.Installed(v, platform); t != nil {
		return t, warns, nil
	}
	if !autoInstall {
		return nil, warns, fmt.Errorf("PostgreSQL 客户端 %s 尚未下载", v.Version)
	}
	t, err := m.Install(ctx, v, platform, progress)
	return t, warns, err
}

// Available 当前平台是否可能用 pg_dump。
func (m *PGManager) Available() (bool, string) {
	if m.Custom != nil {
		if c := m.Custom(); c.PgDump != "" {
			return true, ""
		}
	}
	platform, err := Platform()
	if err != nil {
		return false, err.Error()
	}
	for _, v := range m.Manifest.Versions {
		if _, ok := v.Files[platform]; ok {
			return true, ""
		}
	}
	return false, fmt.Sprintf("PostgreSQL 工具清单里还没有本平台（%s）的 pg_dump，请改用 Lemi 自研导出器，或由实例管理员指定服务器上已安装的 pg_dump", platform)
}

// ---------------- 运行 ----------------

// PGConn 是 PostgreSQL 客户端的连接参数（密钥已解密）。
type PGConn struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string // 要连的数据库（catalog）
	// SSLMode 与 Lemi 连接设置一致：disable | allow | prefer | require | verify-ca | verify-full
	SSLMode string
	SSLCA   string // PEM
	SSLCert string // PEM
	SSLKey  string // PEM
	AppName string
	// Dial 非空时客户端连本机回环地址上的临时转发，转发经 Dial 拨真实目标（SSH 隧道、代理、网络策略都在 Dial 里）。
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

type pgSession struct {
	dir      string
	conninfo string
	env      []string
	fwd      *Forwarder
	warnings []string
}

func (s *pgSession) close() {
	if s.fwd != nil {
		s.fwd.Close()
	}
	if s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
}

// connValue 按 libpq 连接串规则给值加单引号并转义 \ 与 '。
func connValue(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// pgpassEscape 按 .pgpass 规则转义 \ 与 :。
func pgpassEscape(v string) string {
	return strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(v)
}

// cleanPGEnv 去掉会影响 libpq 连接目标、口令、证书与服务文件的环境变量。
func cleanPGEnv() []string {
	var out []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(strings.ToUpper(k), "PG") {
			continue
		}
		out = append(out, e)
	}
	return out
}

// preparePG 写临时口令文件与证书（0600），按需开转发，拼连接串与环境。tmpRoot 为空时用系统临时目录。
func (t *PGTool) preparePG(ctx context.Context, c PGConn, tmpRoot string) (*pgSession, error) {
	if tmpRoot != "" {
		if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(tmpRoot, "pg-client-")
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	s := &pgSession{dir: dir}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	host, port := c.Host, c.Port
	if port == 0 {
		port = 5432
	}
	if c.Database == "" {
		c.Database = "postgres"
	}
	if c.Dial != nil {
		fwd, err := Forward(c.Dial, net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return nil, err
		}
		s.fwd = fwd
		h, p, _ := net.SplitHostPort(fwd.Addr())
		host = h
		port, _ = strconv.Atoi(p)
	}
	mode := c.SSLMode
	if mode == "" {
		mode = "prefer"
	}
	switch mode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("未知的加密方式 %q", c.SSLMode)
	}
	if mode == "verify-full" && c.Dial != nil {
		mode = "verify-ca"
		s.warnings = append(s.warnings, "经 SSH 隧道或代理时 PostgreSQL 客户端无法校验证书主机名，本次只校验 CA")
	}
	writePEM := func(name, pem string) (string, error) {
		p := filepath.Join(dir, name)
		return p, os.WriteFile(p, []byte(pem), 0o600)
	}
	parts := []string{
		"host=" + connValue(host), "port=" + strconv.Itoa(port), "dbname=" + connValue(c.Database), "user=" + connValue(c.User),
		"sslmode=" + mode, "connect_timeout=30",
	}
	app := c.AppName
	if app == "" {
		app = "Lemi"
	}
	parts = append(parts, "application_name="+connValue(app))
	if mode == "verify-ca" || mode == "verify-full" || (mode == "require" && c.SSLCA != "") {
		if c.SSLCA != "" {
			p, err := writePEM("root.crt", c.SSLCA)
			if err != nil {
				return nil, err
			}
			parts = append(parts, "sslrootcert="+connValue(p))
		} else if t.Major >= 16 {
			parts = append(parts, "sslrootcert=system")
		} else {
			return nil, fmt.Errorf("加密方式 %s 需要在连接设置里填写 CA 证书（PostgreSQL %d 的客户端不能使用系统根证书）", mode, t.Major)
		}
	} else {
		// 不校验证书时也不要读 ~/.postgresql/root.crt
		parts = append(parts, "sslrootcert="+connValue(filepath.Join(dir, "no-root.crt")))
	}
	if c.SSLCert != "" && c.SSLKey != "" {
		cp, err := writePEM("client.crt", c.SSLCert)
		if err != nil {
			return nil, err
		}
		kp, err := writePEM("client.key", c.SSLKey)
		if err != nil {
			return nil, err
		}
		parts = append(parts, "sslcert="+connValue(cp), "sslkey="+connValue(kp))
	} else {
		parts = append(parts, "sslcert="+connValue(filepath.Join(dir, "no-client.crt")), "sslkey="+connValue(filepath.Join(dir, "no-client.key")))
	}
	pass := filepath.Join(dir, "pgpass")
	line := "*:*:*:*:" + pgpassEscape(c.Password) + "\n"
	if err := os.WriteFile(pass, []byte(line), 0o600); err != nil {
		return nil, err
	}
	s.conninfo = strings.Join(parts, " ")
	s.env = append(cleanPGEnv(), "PGPASSFILE="+pass, "PGSYSCONFDIR="+dir, "PGSERVICEFILE="+filepath.Join(dir, "no-service.conf"))
	ok = true
	return s, nil
}

// PGDumpOptions 是 pg_dump 选项。
type PGDumpOptions struct {
	Format  string   // plain（默认）| custom
	Schemas []string // 空 = 整个数据库
}

// PGDumpArgs 返回 pg_dump 参数。
func PGDumpArgs(conninfo string, o PGDumpOptions) ([]string, error) {
	args := []string{"--dbname=" + conninfo, "--no-password", "--no-owner", "--no-privileges", "--encoding=UTF8"}
	switch o.Format {
	case "", "plain":
		args = append(args, "--format=plain")
	case "custom":
		args = append(args, "--format=custom", "--compress=0")
	default:
		return nil, fmt.Errorf("未知的 pg_dump 格式 %q", o.Format)
	}
	for _, s := range o.Schemas {
		if s == "" || strings.ContainsRune(s, 0) {
			return nil, fmt.Errorf("模式名 %q 不能用于 pg_dump", s)
		}
		// --schema 的值是模式匹配：用双引号精确匹配（引号内的 " 写成 ""）
		args = append(args, "--schema="+`"`+strings.ReplaceAll(s, `"`, `""`)+`"`)
	}
	return args, nil
}

// Dump 运行 pg_dump，把输出流式写进 out。返回警告。
func (t *PGTool) Dump(ctx context.Context, c PGConn, o PGDumpOptions, tmpRoot string, out io.Writer) ([]string, error) {
	s, err := t.preparePG(ctx, c, tmpRoot)
	if err != nil {
		return nil, err
	}
	defer s.close()
	args, err := PGDumpArgs(s.conninfo, o)
	if err != nil {
		return s.warnings, err
	}
	cmd := exec.CommandContext(ctx, t.PgDump, args...)
	cmd.Env = s.env
	cmd.Dir = s.dir
	cmd.Stdout = out
	stderr := &limitedBuffer{max: 64 << 10}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return s.warnings, ctx.Err()
		}
		return s.warnings, pgClientErr("pg_dump", err, stderr.String())
	}
	for _, l := range strings.Split(stderr.String(), "\n") {
		if l = strings.TrimSpace(l); l != "" && len(s.warnings) < 20 {
			s.warnings = append(s.warnings, "pg_dump："+l)
		}
	}
	return s.warnings, nil
}

// Restore 还原：plain 用 psql（单事务、出错即停、不读 .psqlrc），custom 用 pg_restore（出错即停）。
func (t *PGTool) Restore(ctx context.Context, c PGConn, format, tmpRoot string, in io.Reader) ([]string, error) {
	s, err := t.preparePG(ctx, c, tmpRoot)
	if err != nil {
		return nil, err
	}
	defer s.close()
	var cmd *exec.Cmd
	switch format {
	case "", "plain":
		cmd = exec.CommandContext(ctx, t.Psql, "--no-psqlrc", "--no-password", "--quiet", "--set=ON_ERROR_STOP=1", "--single-transaction",
			"--dbname="+s.conninfo, "--file=-")
	case "custom":
		cmd = exec.CommandContext(ctx, t.PgRestore, "--no-password", "--no-owner", "--no-privileges", "--exit-on-error", "--single-transaction",
			"--dbname="+s.conninfo)
	default:
		return s.warnings, fmt.Errorf("未知的还原格式 %q", format)
	}
	cmd.Env = s.env
	cmd.Dir = s.dir
	cmd.Stdin = in
	cmd.Stdout = io.Discard
	stderr := &limitedBuffer{max: 64 << 10}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return s.warnings, ctx.Err()
		}
		return s.warnings, pgClientErr(filepath.Base(cmd.Path), err, stderr.String())
	}
	return s.warnings, nil
}

func pgClientErr(name string, err error, stderr string) error {
	var lines []string
	for _, l := range strings.Split(stderr, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > 8 {
		lines = append(lines[:8], "…")
	}
	if len(lines) == 0 {
		return fmt.Errorf("%s 运行失败：%v", name, err)
	}
	msg := fmt.Sprintf("%s 运行失败：%s", name, strings.Join(lines, "；"))
	if strings.Contains(stderr, "server version") && strings.Contains(stderr, "version mismatch") {
		msg += "。pg_dump 的版本低于服务器，请在设置里指定更新的客户端或改用 Lemi 自研导出器"
	}
	return errors.New(msg)
}
