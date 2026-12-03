package dumptools

// PostgreSQL 工具族（docs/drivers/postgres.md §14）：pg_dump / pg_restore / psql 13–18，清单在 manifest.json 的
// families.postgres（下载、校验、安全解压、预装目录用 family.go 的通用实现），这里注册版本选择与安装后的自检，
// 并负责运行：口令经临时 PGPASSFILE（0600，用完删除），连接参数全部在 --dbname 连接串里，子进程环境去掉全部 PG* 变量；
// 经 SSH 隧道、代理或网络策略的连接在本机回环地址开临时转发（libpq 的 hostaddr 指向转发端口、host 仍是真实主机名，
// verify-full 照样校验证书里的主机名）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PGMinMajor 是工具族里最老的客户端主版本（更老的服务器用它）。
const PGMinMajor = 13

func init() {
	RegisterFamily(&Family{ID: "postgres", Name: "pg_dump", Programs: []string{"pg_dump", "pg_restore", "psql"}, Pick: PickPG, Verify: verifyPG, Detect: detectPG})
}

// PGServerMajor 由 server_version_num（例如 160004）取主版本；9.x 及更早返回 9（按最老的客户端处理）。
func PGServerMajor(versionNum int) int { return versionNum / 10000 }

// PickPG 是 postgres 族的版本选择：pg_dump 不能导出比自己新的服务器，所以用「不低于服务器主版本的最老主版本」，
// 同一主版本里取最新的小版本（12 及以下用 13）；服务器比清单里最新的客户端还新时返回错误。
// cands 已按版本号升序、都有本平台的包；serverVersion 是服务器版本（例如 16.4，也接受 server_version_num 160004）。
func PickPG(cands []*Version, product, serverVersion string) (*Version, []string, error) {
	serverMajor := pgMajorOf(serverVersion)
	if serverMajor == 0 {
		return nil, nil, fmt.Errorf("无法识别服务器版本 %q", serverVersion)
	}
	var warns []string
	want := serverMajor
	if want < PGMinMajor {
		if serverMajor < 12 {
			warns = append(warns, fmt.Sprintf("服务器是 PostgreSQL %d，低于 Lemi 支持的 12，改用 %d 的客户端，可能有不兼容", serverMajor, PGMinMajor))
		}
		want = PGMinMajor
	}
	if len(cands) == 0 {
		return nil, warns, errors.New("PostgreSQL 工具清单里没有适用于本平台的客户端，请改用 Lemi 自研导出器")
	}
	major := func(v *Version) int { return pgMajorOf(v.Version) }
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
	return nil, warns, fmt.Errorf("服务器 PostgreSQL %d 比工具清单里最新的客户端（%s）还新，pg_dump 不能导出更新的服务器，请改用 Lemi 自研导出器",
		serverMajor, cands[len(cands)-1].Version)
}

// pgMajorOf 主版本：16.4 → 16，160004 → 16，9.6.24 → 9。
func pgMajorOf(v string) int {
	v = strings.TrimSpace(v)
	head, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(head)
	if err != nil || n <= 0 {
		return 0
	}
	if n >= 10000 {
		return n / 10000
	}
	return n
}

// verifyPG 是 postgres 族安装后的自检：在本机运行一次解压出来的 pg_dump --version，版本与清单一致才算装好。
// Linux 包要求 glibc 不低于提取时的发行版（docs/drivers/postgres.md §14），系统太旧、数据目录挂载为 noexec
// 等情况在安装时就给出带程序原始输出的错误，而不是等到备份时。
func verifyPG(ctx context.Context, dir string, v *Version, platform string) error {
	exe := filepath.Join(dir, "bin", exeName("pg_dump", platform))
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
			"可改用 Lemi 自研导出器）", v.Version, msg)
	}
	got, _, perr := parsePGVersion(msg)
	if perr != nil || got != v.Version {
		return fmt.Errorf("PostgreSQL 客户端工具包里的 pg_dump 自报版本与清单（%s）不符：%s", v.Version, msg)
	}
	return nil
}

// PGTool 是一套可用的 PostgreSQL 客户端。
type PGTool struct {
	Version   string `json:"version"`
	Major     int    `json:"major"`
	PgDump    string `json:"pg_dump"`
	PgRestore string `json:"pg_restore"`
	Psql      string `json:"psql"`
	Source    string `json:"source"` // bundled | preinstalled
}

// PGToolFrom 由工具族里的一套客户端得到 PGTool。
func PGToolFrom(t *FamilyTool) (*PGTool, error) {
	if t == nil || t.Family != "postgres" {
		return nil, errors.New("不是 PostgreSQL 客户端")
	}
	major := pgMajorOf(t.Version)
	if major == 0 {
		return nil, fmt.Errorf("PostgreSQL 客户端版本 %q 不正确", t.Version)
	}
	pt := &PGTool{Version: t.Version, Major: major, PgDump: t.Program("pg_dump"), PgRestore: t.Program("pg_restore"), Psql: t.Program("psql"), Source: t.Source}
	if pt.PgDump == "" || pt.PgRestore == "" || pt.Psql == "" {
		return nil, errors.New("PostgreSQL 客户端工具包不完整")
	}
	return pt, nil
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
	// 这时连接串里 hostaddr 是转发地址、host 仍是真实主机名，verify-full 照样按 host 校验证书。
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Forwarded 调用方已经开好的本机转发地址（127.0.0.1:端口，例如备份引擎的 Env.Forward），用法同 Dial；两个都给时用它。
	Forwarded string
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
	host, port := strings.TrimSpace(c.Host), c.Port
	if port == 0 {
		port = 5432
	}
	if host == "" {
		return nil, errors.New("没有填写主机")
	}
	if c.Database == "" {
		c.Database = "postgres"
	}
	hostaddr := ""
	if c.Forwarded != "" {
		h, p, err := net.SplitHostPort(c.Forwarded)
		if err != nil || net.ParseIP(h) == nil {
			return nil, fmt.Errorf("本机转发地址 %q 不正确", c.Forwarded)
		}
		hostaddr = h
		port, _ = strconv.Atoi(p)
	} else if c.Dial != nil {
		fwd, err := Forward(c.Dial, net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return nil, err
		}
		s.fwd = fwd
		h, p, _ := net.SplitHostPort(fwd.Addr())
		hostaddr = h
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
	writePEM := func(name, pem string) (string, error) {
		p := filepath.Join(dir, name)
		return p, os.WriteFile(p, []byte(pem), 0o600)
	}
	parts := []string{"host=" + connValue(host)}
	if hostaddr != "" {
		parts = append(parts, "hostaddr="+connValue(hostaddr))
	}
	parts = append(parts, "port="+strconv.Itoa(port), "dbname="+connValue(c.Database), "user="+connValue(c.User), "sslmode="+mode, "connect_timeout=30")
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
	// Clean 先删除再创建（--clean --if-exists）：还原到已有这些对象的库时覆盖它们（与 mysqldump 的 DROP TABLE IF EXISTS 相当）。
	Clean bool
	// FixedSession 用固定的会话设置导出（PGTZ=UTC、bytea_output=hex），COPY 数据的文本与 Lemi 自研导出器、TableChecksum 一致，
	// 备份清单里才能记下与还原后比对得上的内容哈希。
	FixedSession bool
}

// PGDumpArgs 返回 pg_dump 参数。
func PGDumpArgs(conninfo string, o PGDumpOptions) ([]string, error) {
	args := []string{"--dbname=" + conninfo, "--no-password", "--no-owner", "--no-privileges", "--encoding=UTF8"}
	if o.Clean {
		args = append(args, "--clean", "--if-exists")
	}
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
	if o.FixedSession {
		cmd.Env = append(append([]string{}, s.env...), "PGTZ=UTC", "PGOPTIONS=-c bytea_output=hex")
	}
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
