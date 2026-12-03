// Package postgres 是 PostgreSQL 驱动（docs/drivers/postgres.md）。
//
// 在 pgx/v5 之上实现了一个很薄的 database/sql 驱动（pgsql.go），通用 SQL 会话引擎、表格、导入导出原样复用；
// 结构、DDL、设计器、监控、账号由系统目录拼出。
package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func init() { driver.Register(&Driver{}) }

// Driver 是 PostgreSQL 驱动。
type Driver struct{}

var tlsModes = []driver.Option{
	{Value: "prefer", Label: "优先加密（服务器支持就加密，不校验证书）"},
	{Value: "disable", Label: "不加密"},
	{Value: "allow", Label: "允许加密（先试不加密，服务器要求时再加密）"},
	{Value: "require", Label: "必须加密（不校验证书；填了 CA 时校验 CA）"},
	{Value: "verify-ca", Label: "加密并校验 CA"},
	{Value: "verify-full", Label: "加密并校验 CA 与主机名"},
}

// Info 驱动描述。
func (d *Driver) Info() driver.Info {
	tlsShow := map[string][]string{"tls_mode": {"require", "verify-ca", "verify-full", "prefer", "allow"}}
	return driver.Info{
		ID: "postgres", Name: "PostgreSQL", Category: driver.ModelRelational, QueryLanguage: "sql:postgres", DefaultPort: 5432,
		Model:    driver.ModelRelational,
		Levels:   driver.Levels{Catalog: "数据库", DB: "模式", Table: "表"},
		LevelsEN: driver.Levels{Catalog: "Database", DB: "Schema", Table: "Table"},
		Console: driver.ConsoleInfo{Language: "sql:postgres", Split: true, Explain: true, Transactions: true,
			Example: "SELECT * FROM users LIMIT 100;"},
		EditKeyHint: "主键或非空唯一键",
		// 备份方式在 internal/driver/postgres/pgbackup 注册（避免 driver → backup → sqldump → driver 的循环引用）
		Methods:   []string{"pg_dump", "lemi"},
		NavGroups: navGroupIDs(),
		Capabilities: []string{driver.CapNavigate, driver.CapIntrospect, driver.CapQuery, driver.CapEdit, driver.CapDDL,
			driver.CapDump, driver.CapBackup, driver.CapMonitor, driver.CapUsers, driver.CapReadOnly},
		Form: []driver.FormField{
			{Key: "host", Label: "主机", LabelEN: "Host", Type: "text", Group: "basic", Required: true, Placeholder: "127.0.0.1"},
			{Key: "port", Label: "端口", LabelEN: "Port", Type: "number", Group: "basic", Required: true, Default: 5432},
			{Key: "user", Label: "用户名", LabelEN: "User", Type: "text", Group: "basic", Required: true, Placeholder: "postgres"},
			{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Group: "basic", Secret: true},
			{Key: "database", Label: "默认数据库", LabelEN: "Default database", Type: "text", Group: "basic", Default: "postgres", Placeholder: "postgres",
				Help: "要连的数据库；PostgreSQL 不能跨数据库查询，其他数据库在对象树里另开"},
			{Key: "show_all_databases", Label: "显示全部数据库", LabelEN: "Show all databases", Type: "bool", Group: "basic",
				Help: "对象树根层列出服务器上的全部数据库；不勾选时只显示默认数据库里的模式"},
			{Key: "tls_mode", Label: "加密方式（sslmode）", LabelEN: "SSL mode", Type: "select", Group: "tls", Default: "prefer", Options: tlsModes},
			{Key: "tls_ca", Label: "CA 证书（PEM）", LabelEN: "CA certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"require", "verify-ca", "verify-full"}}},
			{Key: "tls_cert", Label: "客户端证书（PEM，可选）", LabelEN: "Client certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: tlsShow},
			{Key: "tls_key", Label: "客户端私钥（PEM，可选）", LabelEN: "Client key (PEM)", Type: "textarea", Group: "tls", Secret: true, ShowIf: tlsShow},
			{Key: "application_name", Label: "应用名", LabelEN: "Application name", Type: "text", Group: "advanced", Default: "Lemi", Help: "显示在 pg_stat_activity 里"},
			{Key: "search_path", Label: "搜索路径", LabelEN: "Search path", Type: "text", Group: "advanced", Placeholder: "app, public", Help: "留空用服务器默认"},
			{Key: "timezone", Label: "会话时区", LabelEN: "Session time zone", Type: "text", Group: "advanced", Placeholder: "Asia/Shanghai", Help: "timestamptz 按这个时区显示与写入；留空用服务器默认"},
			{Key: "connect_timeout", Label: "连接超时（秒）", LabelEN: "Connect timeout (s)", Type: "number", Group: "advanced", Default: 15},
		},
	}
}

// DefaultCatalog 实现 driver.CatalogDriver：连接设置里的默认数据库（没填为 postgres）。
func (d *Driver) DefaultCatalog(p map[string]any) string {
	cfg := &driver.ConnConfig{Params: p}
	if s := strings.TrimSpace(cfg.Str("database")); s != "" {
		return s
	}
	return "postgres"
}

// HostPort 实现 driver.NetworkDriver。
func (d *Driver) HostPort(p map[string]any) (string, int) {
	cfg := &driver.ConnConfig{Params: p}
	return strings.TrimSpace(cfg.Str("host")), cfg.Int("port", 5432)
}

// Conn 是打开的 PostgreSQL 数据源（连接池）。
type Conn struct {
	db      *sql.DB
	cfg     *driver.ConnConfig
	pcfg    *pgx.ConnConfig
	catalog string
	types   *typeCache

	mu         sync.Mutex
	info       *driver.ServerInfo
	versionNum int
	basePath   []string // Use 切换模式时排在后面的搜索路径
	// noEq 没有相等运算符的列（"模式"."表"."列" 的引用写法）：乐观并发时按文本比较
	noEq map[string]bool
}

var (
	reSafeName = regexp.MustCompile(`^[\p{L}\p{N}_ .,$"'\-+:/]*$`)
	reTZOffset = regexp.MustCompile(`^([+-])(\d{1,2})(?::?(\d{2}))?$`)
)

// pgTimeZone 把表单里的时区转成 PostgreSQL 的写法：+08:00 这类偏移量在 PostgreSQL 的 TimeZone 里会被当成
// POSIX 规则（正数表示格林尼治以西），这里转成 <+0800>-08:00 的 POSIX 写法，含义与 ISO 8601 一致（东八区）。
func pgTimeZone(tz string) (string, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return "", nil
	}
	if m := reTZOffset.FindStringSubmatch(tz); m != nil {
		h, _ := strconv.Atoi(m[2])
		mm := 0
		if m[3] != "" {
			mm, _ = strconv.Atoi(m[3])
		}
		if h > 15 || mm > 59 {
			return "", errors.New("会话时区偏移量不正确")
		}
		inv := "-"
		if m[1] == "-" {
			inv = "+"
		}
		return fmt.Sprintf("<%s%02d%02d>%s%02d:%02d", m[1], h, mm, inv, h, mm), nil
	}
	for _, r := range tz {
		if !(r == '+' || r == '-' || r == '/' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return "", errors.New("会话时区格式不正确（例如 Asia/Shanghai、UTC 或 +08:00）")
		}
	}
	if len(tz) > 64 {
		return "", errors.New("会话时区太长")
	}
	return tz, nil
}

// splitSearchPath 拆分搜索路径（逗号分隔，双引号里的逗号不算）。
func splitSearchPath(s string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQ = !inQ
			cur.WriteByte(c)
		case c == ',' && !inQ:
			if p := strings.TrimSpace(cur.String()); p != "" {
				out = append(out, p)
			}
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if p := strings.TrimSpace(cur.String()); p != "" {
		out = append(out, p)
	}
	return out
}

// buildTLS 按 sslmode 生成主 TLS 配置与回退配置（语义同 libpq）。
func buildTLS(cfg *driver.ConnConfig, host string, port uint16) (*tls.Config, []*pgconn.FallbackConfig, error) {
	mode := cfg.Str("tls_mode")
	if mode == "" {
		mode = "prefer"
	}
	sni := ""
	if net.ParseIP(strings.Trim(host, "[]")) == nil {
		sni = host
	}
	var certs []tls.Certificate
	if certPEM, keyPEM := cfg.Str("tls_cert"), cfg.Str("tls_key"); certPEM != "" || keyPEM != "" {
		cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
		if err != nil {
			return nil, nil, fmt.Errorf("客户端证书或私钥无法解析（不支持带口令的私钥）：%w", err)
		}
		certs = []tls.Certificate{cert}
	}
	insecure := func() *tls.Config {
		return &tls.Config{InsecureSkipVerify: true, ServerName: sni, Certificates: certs, MinVersion: tls.VersionTLS12}
	}
	verify := func(full bool) (*tls.Config, error) {
		pool := x509.NewCertPool()
		if ca := cfg.Str("tls_ca"); ca != "" {
			if !pool.AppendCertsFromPEM([]byte(ca)) {
				return nil, errors.New("CA 证书无法解析（需要 PEM 格式）")
			}
		} else if sys, err := x509.SystemCertPool(); err == nil {
			pool = sys
		}
		tc := &tls.Config{RootCAs: pool, ServerName: host, Certificates: certs, MinVersion: tls.VersionTLS12}
		if !full {
			tc.ServerName = sni
			tc.InsecureSkipVerify = true
			tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("服务器没有提供证书")
				}
				list := make([]*x509.Certificate, len(raw))
				for i, b := range raw {
					c, err := x509.ParseCertificate(b)
					if err != nil {
						return err
					}
					list[i] = c
				}
				inter := x509.NewCertPool()
				for _, c := range list[1:] {
					inter.AddCert(c)
				}
				_, err := list[0].Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter})
				return err
			}
		}
		return tc, nil
	}
	switch mode {
	case "disable":
		return nil, nil, nil
	case "allow":
		return nil, []*pgconn.FallbackConfig{{Host: host, Port: port, TLSConfig: insecure()}}, nil
	case "prefer":
		return insecure(), []*pgconn.FallbackConfig{{Host: host, Port: port}}, nil
	case "require":
		if cfg.Str("tls_ca") != "" {
			tc, err := verify(false)
			return tc, nil, err
		}
		return insecure(), nil, nil
	case "verify-ca":
		tc, err := verify(false)
		return tc, nil, err
	case "verify-full":
		tc, err := verify(true)
		return tc, nil, err
	}
	return nil, nil, fmt.Errorf("未知的加密方式 %q", mode)
}

// buildConfig 生成 pgx 连接配置。只用一个固定的配置串解析（不读证书文件），随后整体覆盖全部字段，
// Lemi 进程的 PG* 环境变量、~/.pgpass、pg_service.conf 都不会影响连接目标、口令与 TLS。
func buildConfig(cfg *driver.ConnConfig, catalog string) (*pgx.ConnConfig, error) {
	host, port := (&Driver{}).HostPort(cfg.Params)
	if host == "" {
		return nil, errors.New("请填写主机")
	}
	if port <= 0 || port > 65535 {
		return nil, errors.New("端口不正确")
	}
	if cfg.Dialer == nil {
		return nil, errors.New("内部错误：缺少网络拨号器")
	}
	pc, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return nil, fmt.Errorf("初始化 PostgreSQL 连接配置失败（检查 Lemi 进程的 PGSERVICE 等环境变量）：%w", err)
	}
	p := uint16(port)
	pc.Host, pc.Port = host, p
	pc.User = cfg.Str("user")
	pc.Password = cfg.Str("password")
	pc.Database = catalog
	pc.KerberosSrvName, pc.KerberosSpn = "", ""
	pc.ValidateConnect, pc.AfterConnect, pc.AfterNetConnect = nil, nil, nil
	pc.OAuthTokenProvider = nil
	pc.SSLNegotiation = ""
	pc.SSLCertMode = "allow"
	pc.MinProtocolVersion, pc.MaxProtocolVersion = "3.0", "3.0"
	pc.ChannelBinding = "prefer"
	pc.RequireAuth = ""
	pc.OnNotice, pc.OnNotification = nil, nil
	pc.StatementCacheCapacity, pc.DescriptionCacheCapacity = 0, 0
	pc.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	to := cfg.Int("connect_timeout", 15)
	if to <= 0 || to > 120 {
		to = 15
	}
	pc.ConnectTimeout = time.Duration(to) * time.Second
	// 取消 context 时先发协议层的 CancelRequest，让语句以「已取消」结束、连接继续可用；服务器 10 秒没反应才强行断开
	pc.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: c, DeadlineDelay: 10 * time.Second}
	}
	pc.DialFunc = cfg.Dialer.DialContext
	pc.LookupFunc = func(_ context.Context, h string) ([]string, error) { return []string{h}, nil }
	tc, fallbacks, err := buildTLS(cfg, host, p)
	if err != nil {
		return nil, err
	}
	pc.TLSConfig, pc.Fallbacks = tc, fallbacks
	app := strings.TrimSpace(cfg.Str("application_name"))
	if app == "" {
		app = "Lemi"
	}
	if len(app) > 63 || !reSafeName.MatchString(app) {
		return nil, errors.New("应用名只能包含字母、数字、空格与常见标点，最多 63 个字符")
	}
	rp := map[string]string{
		"application_name":            app,
		"datestyle":                   "ISO, YMD",
		"intervalstyle":               "postgres",
		"extra_float_digits":          "3",
		"bytea_output":                "hex",
		"standard_conforming_strings": "on",
		"client_encoding":             "UTF8",
	}
	if sp := strings.TrimSpace(cfg.Str("search_path")); sp != "" {
		if len(sp) > 1024 || !reSafeName.MatchString(sp) || strings.ContainsAny(sp, "'\\") {
			return nil, errors.New("搜索路径格式不正确（例如 app, public）")
		}
		rp["search_path"] = sp
	}
	tz, err := pgTimeZone(cfg.Str("timezone"))
	if err != nil {
		return nil, err
	}
	if tz != "" {
		rp["timezone"] = tz
	}
	if cfg.ReadOnly {
		rp["default_transaction_read_only"] = "on"
	}
	pc.RuntimeParams = rp
	return pc, nil
}

// Open 打开数据源。
func (d *Driver) Open(ctx context.Context, cfg *driver.ConnConfig) (driver.Conn, error) {
	catalog := strings.TrimSpace(cfg.Catalog)
	if catalog == "" {
		catalog = d.DefaultCatalog(cfg.Params)
	}
	pcfg, err := buildConfig(cfg, catalog)
	if err != nil {
		return nil, err
	}
	c := &Conn{cfg: cfg, pcfg: pcfg, catalog: catalog, noEq: map[string]bool{}}
	c.types = newTypeCache(func() *sql.DB { return c.db })
	db := sql.OpenDB(&connector{cfg: pcfg, ro: cfg.ReadOnly, types: c.types, noEq: c.isNoEq})
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(3)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(time.Hour)
	c.db = db
	if err := c.Ping(ctx); err != nil {
		db.Close()
		return nil, friendlyErr(err)
	}
	if _, err := c.Server(ctx); err != nil {
		db.Close()
		return nil, friendlyErr(err)
	}
	return c, nil
}

func friendlyErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "28P01":
			return errors.New("用户名或口令不正确（PostgreSQL 28P01）")
		case "3D000":
			return fmt.Errorf("数据库不存在：%s", pe.Message)
		case "28000":
			return fmt.Errorf("服务器拒绝了连接（pg_hba.conf 没有允许这个地址、用户或加密方式）：%s", pe.Message)
		case "42501":
			return fmt.Errorf("没有连接该数据库的权限：%s", pe.Message)
		case "53300":
			return errors.New("服务器连接数已满（too many connections）")
		}
	}
	return err
}

// Ping 检查连通。
func (c *Conn) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return c.db.PingContext(ctx)
}

// Server 服务器信息。
func (c *Conn) Server(ctx context.Context) (driver.ServerInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info != nil {
		return *c.info, nil
	}
	var full, num, ver, db, user, sp string
	if err := c.db.QueryRowContext(ctx, `SELECT version(), current_setting('server_version_num'), current_setting('server_version'),
		current_database(), current_user, current_setting('search_path')`).Scan(&full, &num, &ver, &db, &user, &sp); err != nil {
		return driver.ServerInfo{}, err
	}
	product := "PostgreSQL"
	lf := strings.ToLower(full)
	switch {
	case strings.Contains(lf, "cockroachdb"):
		product = "CockroachDB"
	case strings.Contains(lf, "greenplum"):
		product = "Greenplum"
	case strings.Contains(lf, "opengauss"):
		product = "openGauss"
	case strings.Contains(lf, "kingbase"):
		product = "KingbaseES"
	}
	short := ver
	if i := strings.IndexAny(short, " ("); i > 0 {
		short = short[:i]
	}
	c.versionNum, _ = strconv.Atoi(num)
	c.basePath = splitSearchPath(sp)
	info := driver.ServerInfo{Product: product, Version: short, Extra: map[string]any{
		"version_full": full, "server_version_num": c.versionNum, "catalog": db, "user": user, "search_path": sp}}
	c.info = &info
	return info, nil
}

func (c *Conn) isNoEq(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noEq[key]
}

// VersionNum 服务器版本号（server_version_num，例如 160004）。
func (c *Conn) VersionNum() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.versionNum
}

// Catalog 本连接实际连的数据库。
func (c *Conn) Catalog() string { return c.catalog }

// ShowAllDatabases 连接设置里的「显示全部数据库」。
func (c *Conn) ShowAllDatabases() bool { return c.cfg.Bool("show_all_databases") }

// Close 关闭连接池。
func (c *Conn) Close() error { return c.db.Close() }

// Dialect 方言。
func (c *Conn) Dialect() string { return "postgres" }

// DB 连接池。
func (c *Conn) DB() *sql.DB { return c.db }

// ReadDB 只读也用同一个池（只读靠会话设置与每条语句外层的只读事务保证）。
func (c *Conn) ReadDB() *sql.DB { return c.db }

// QuoteIdent 双引号引用标识符。
func (c *Conn) QuoteIdent(s string) string { return QuoteIdent(s) }

// QuoteIdent 双引号引用标识符（双写内部的双引号）。
func QuoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// QuoteString 单引号字符串字面量。
func (c *Conn) QuoteString(s string) string { return QuoteString(s) }

// QuoteString 单引号字符串字面量（standard_conforming_strings=on：只双写单引号，反斜杠是普通字符）。
func QuoteString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// ExplainSQL 执行计划。
func (c *Conn) ExplainSQL(stmt string) (string, string) {
	return "EXPLAIN (FORMAT JSON) " + stmt, "json"
}

// Hooks 会话钩子。
func (c *Conn) Hooks() driver.SessionHooks { return hooks{c: c} }

type hooks struct{ c *Conn }

func (h hooks) Init(ctx context.Context, conn *sql.Conn, o driver.SessionOptions) error {
	if o.ReadOnly {
		if _, err := conn.ExecContext(ctx, roSessionSQL); err != nil {
			return fmt.Errorf("设置只读会话失败：%w", err)
		}
	}
	if o.Timeout > 0 {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET statement_timeout = %d", o.Timeout*1000)); err != nil {
			return err
		}
	}
	if o.Database != "" {
		if err := h.Use(ctx, conn, o.Database); err != nil {
			return err
		}
	}
	return nil
}

func (h hooks) SessionID(ctx context.Context, conn *sql.Conn) string {
	var id string
	_ = conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&id)
	return id
}

func (h hooks) Cancel(ctx context.Context, db *sql.DB, id string) error {
	pid, err := strconv.ParseInt(id, 10, 32)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = db.ExecContext(ctx, "SELECT pg_cancel_backend($1)", int32(pid))
	return err
}

// searchPathFor 切换到某个模式时的搜索路径：模式在最前，后面是连接设置或服务器默认的路径（去重）。
func (c *Conn) searchPathFor(schema string) string {
	parts := []string{QuoteIdent(schema)}
	c.mu.Lock()
	base := append([]string(nil), c.basePath...)
	c.mu.Unlock()
	for _, p := range base {
		if strings.Trim(p, `"`) == schema {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

func (h hooks) Use(ctx context.Context, conn *sql.Conn, schema string) error {
	_, err := conn.ExecContext(ctx, "SET search_path = "+h.c.searchPathFor(schema))
	return err
}

func (h hooks) Current(ctx context.Context, conn *sql.Conn) string {
	var s sql.NullString
	_ = conn.QueryRowContext(ctx, "SELECT current_schema()").Scan(&s)
	return s.String
}

func (h hooks) WrapReadOnly() (string, string) { return "BEGIN READ ONLY", "COMMIT" }

func (h hooks) NullSafeEq(col string) string { return col + " " + isndf + " ?" }
