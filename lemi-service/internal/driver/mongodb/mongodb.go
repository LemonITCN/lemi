// Package mongodb 是 MongoDB 驱动（docs/drivers/mongodb.md）：连接、对象树、shell 语法控制台、集合浏览与编辑、
// 结构与设计器、监控、账号、备份。查询语言 mongo 的切分与分类在 mshell 子包，这里注册到 sqlsplit / sqlclass。
package mongodb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// Language 是查询语言名。
const Language = "mongo"

// Example 是控制台占位与 AI 环境块里的写法示例。
const Example = "db.users.find({ age: { $gt: 18 } }).limit(20)"

func init() {
	driver.Register(&Driver{})
	sqlsplit.RegisterLanguage(Language, func(text string) []sqlsplit.Statement {
		list := mshell.Split(text)
		out := make([]sqlsplit.Statement, len(list))
		for i, s := range list {
			out[i] = sqlsplit.Statement{Text: s.Text, StartLine: s.StartLine, StartOffset: int64(s.Start), EndOffset: int64(s.End), Terminated: s.Terminated}
		}
		return out
	})
	sqlclass.RegisterLanguage(Language, sqlclass.Language{Classify: mshell.Classify})
}

// Driver 是 MongoDB 驱动。
type Driver struct{}

var tlsModes = []driver.Option{
	{Value: "", Label: "自动（主机端口模式不加密，连接串模式按连接串）"},
	{Value: "disable", Label: "不加密"},
	{Value: "required", Label: "加密，不校验证书"},
	{Value: "verify-ca", Label: "加密并校验 CA"},
	{Value: "verify-full", Label: "加密并校验 CA 与主机名"},
}

var readPrefs = []driver.Option{
	{Value: "", Label: "primary（默认）"},
	{Value: "primaryPreferred", Label: "primaryPreferred"},
	{Value: "secondary", Label: "secondary"},
	{Value: "secondaryPreferred", Label: "secondaryPreferred"},
	{Value: "nearest", Label: "nearest"},
}

// Info 驱动描述。
func (d *Driver) Info() driver.Info {
	host := map[string][]string{"mode": {"host"}}
	uri := map[string][]string{"mode": {"uri"}}
	tlsShow := map[string][]string{"tls_mode": {"", "required", "verify-ca", "verify-full"}}
	return driver.Info{
		ID: "mongodb", Name: "MongoDB", Category: driver.ModelDocument, Model: driver.ModelDocument, QueryLanguage: Language, DefaultPort: 27017,
		Levels: driver.Levels{DB: "数据库", Table: "集合"}, LevelsEN: driver.Levels{DB: "Database", Table: "Collection"},
		Console:     driver.ConsoleInfo{Language: Language, Split: true, Explain: true, Transactions: true, Example: Example},
		EditKeyHint: "_id", Methods: []string{MethodMongodump, MethodLemi}, NavGroups: navGroupIDs(),
		Capabilities: []string{driver.CapNavigate, driver.CapIntrospect, driver.CapQuery, driver.CapEdit, driver.CapDDL, driver.CapBackup,
			driver.CapMonitor, driver.CapUsers, driver.CapReadOnly},
		Form: []driver.FormField{
			{Key: "mode", Label: "连接方式", LabelEN: "Connect with", Type: "select", Group: "basic", Default: "host",
				Options: []driver.Option{{Value: "host", Label: "主机与端口"}, {Value: "uri", Label: "连接串"}}},
			{Key: "host", Label: "主机", LabelEN: "Host", Type: "text", Group: "basic", Placeholder: "127.0.0.1", ShowIf: host},
			{Key: "port", Label: "端口", LabelEN: "Port", Type: "number", Group: "basic", Default: 27017, ShowIf: host},
			{Key: "members", Label: "其他成员", LabelEN: "Other members", Type: "textarea", Group: "basic", Placeholder: "host2:27017\nhost3:27017",
				Help: "副本集的其他成员，每行一个", ShowIf: host},
			{Key: "replica_set", Label: "副本集名", LabelEN: "Replica set", Type: "text", Group: "basic", ShowIf: host},
			{Key: "direct", Label: "直连", LabelEN: "Direct connection", Type: "select", Group: "basic", Default: "", ShowIf: host,
				Options: []driver.Option{{Value: "", Label: "自动（单个主机且没填副本集名时直连）"}, {Value: "true", Label: "直连这个节点"}, {Value: "false", Label: "自动发现副本集成员"}}},
			{Key: "uri", Label: "连接串", LabelEN: "Connection string", Type: "textarea", Group: "basic", Secret: true, ShowIf: uri,
				Placeholder: "mongodb+srv://user:pass@cluster0.example.net/?retryWrites=true"},
			{Key: "user", Label: "用户名", LabelEN: "User", Type: "text", Group: "basic"},
			{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Group: "basic", Secret: true},
			{Key: "auth_source", Label: "认证库", LabelEN: "Auth database", Type: "text", Group: "basic", Placeholder: "admin"},
			{Key: "auth_mechanism", Label: "认证机制", LabelEN: "Auth mechanism", Type: "select", Group: "basic", Default: "",
				Options: []driver.Option{{Value: "", Label: "自动"}, {Value: "SCRAM-SHA-256", Label: "SCRAM-SHA-256"}, {Value: "SCRAM-SHA-1", Label: "SCRAM-SHA-1"},
					{Value: "MONGODB-X509", Label: "X.509 证书"}, {Value: "none", Label: "不认证"}}},
			{Key: "database", Label: "默认库", LabelEN: "Default database", Type: "text", Group: "basic"},
			{Key: "tls_mode", Label: "加密方式", LabelEN: "TLS", Type: "select", Group: "tls", Default: "", Options: tlsModes},
			{Key: "tls_ca", Label: "CA 证书（PEM）", LabelEN: "CA certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"", "verify-ca", "verify-full"}}},
			{Key: "tls_cert", Label: "客户端证书（PEM，可选）", LabelEN: "Client certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: tlsShow},
			{Key: "tls_key", Label: "客户端私钥（PEM，可选）", LabelEN: "Client key (PEM)", Type: "textarea", Group: "tls", Secret: true, ShowIf: tlsShow},
			{Key: "tls_server_name", Label: "证书主机名（可选）", LabelEN: "TLS server name", Type: "text", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"verify-full"}}},
			{Key: "read_preference", Label: "读偏好", LabelEN: "Read preference", Type: "select", Group: "advanced", Default: "", Options: readPrefs},
			{Key: "ro_user", Label: "只读账号", LabelEN: "Read-only user", Type: "text", Group: "advanced", Help: "只读会话与表格浏览用这个账号登录"},
			{Key: "ro_password", Label: "只读账号口令", LabelEN: "Read-only password", Type: "password", Group: "advanced", Secret: true},
			{Key: "ro_auth_source", Label: "只读账号认证库", LabelEN: "Read-only auth database", Type: "text", Group: "advanced", Placeholder: "admin"},
			{Key: "connect_timeout", Label: "连接超时（秒）", LabelEN: "Connect timeout (s)", Type: "number", Group: "advanced", Default: 15},
		},
	}
}

// HostPort 实现 driver.NetworkDriver：主机端口模式取 host、port；连接串模式取连接串里的第一个主机（密文无法解析时为空）。
func (d *Driver) HostPort(p map[string]any) (string, int) {
	cfg := &driver.ConnConfig{Params: p}
	if cfg.Str("mode") == "uri" {
		u, err := parseURI(cfg.Str("uri"))
		if err != nil || len(u.Hosts) == 0 {
			return "", 0
		}
		h, port, err := splitHostPort(u.Hosts[0], 27017)
		if err != nil {
			return "", 0
		}
		if u.SRV {
			return "srv:" + h, 0
		}
		return h, port
	}
	return strings.TrimSpace(cfg.Str("host")), cfg.Int("port", 27017)
}

// SeparateReadOnlyPool 实现 driver.ReadOnlyPooler：填了只读账号时只读会话单独建池。
func (d *Driver) SeparateReadOnlyPool(params map[string]any) bool {
	v, _ := params["ro_user"].(string)
	return strings.TrimSpace(v) != ""
}

// 拓扑。
const (
	topoStandalone = "standalone"
	topoReplicaSet = "replicaset"
	topoSharded    = "sharded"
	topoUnknown    = "unknown"
)

// Conn 是一组连接池（一个 mongo.Client）。
type Conn struct {
	cfg       *driver.ConnConfig
	client    *mongo.Client
	readPref  *readpref.ReadPref
	defaultDB string
	authDB    string
	// readOnly 连接设为只读或这是只读凭据的池：会话一律只读，写操作拒绝
	readOnly bool
	// hosts 配置里的主机（host:port；SRV 为域名），用于识别云服务与 mongodump 的转发
	hosts []string
	srv   bool
	// secrets 错误信息里要打码的值
	secrets []string

	mu       sync.Mutex
	info     *driver.ServerInfo
	topo     string
	txOK     bool
	setName  string
	sessions map[string]*session
	comp     map[string]compEntry
}

type compEntry struct {
	at     time.Time
	fields map[string][]string
}

// noHTTP 驱动自己的 HTTP 请求（OCSP、AWS 认证）一律拒绝：任何出站连接都要经 Lemi 的拨号器。
type noHTTP struct{}

func (noHTTP) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("Lemi 不允许数据库驱动自行发起 HTTP 请求")
}

// Open 打开数据源。
func (d *Driver) Open(ctx context.Context, cfg *driver.ConnConfig) (driver.Conn, error) {
	if cfg.Dialer == nil {
		return nil, errors.New("内部错误：缺少网络拨号器")
	}
	opts, c, err := buildOptions(cfg)
	if err != nil {
		return nil, err
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, c.clean(err)
	}
	c.client = client
	if err := c.Ping(ctx); err != nil {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = client.Disconnect(dctx)
		cancel()
		return nil, err
	}
	if _, err := c.Server(ctx); err != nil {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = client.Disconnect(dctx)
		cancel()
		return nil, err
	}
	return c, nil
}

// buildOptions 从表单参数生成客户端选项（docs/drivers/mongodb.md §2）。
func buildOptions(cfg *driver.ConnConfig) (*options.ClientOptions, *Conn, error) {
	c := &Conn{cfg: cfg, readOnly: cfg.ReadOnly || cfg.ReadOnlyPool, defaultDB: strings.TrimSpace(cfg.Str("database")),
		sessions: map[string]*session{}, comp: map[string]compEntry{}, topo: topoUnknown}
	if c.defaultDB != "" {
		if err := mshell.ValidDBName(c.defaultDB); err != nil {
			return nil, nil, fmt.Errorf("默认库：%w", err)
		}
	}
	opts := options.Client()
	timeout := cfg.Int("connect_timeout", 15)
	if timeout <= 0 || timeout > 120 {
		timeout = 15
	}
	user, password := strings.TrimSpace(cfg.Str("user")), cfg.Str("password")
	authSource := strings.TrimSpace(cfg.Str("auth_source"))
	mech := strings.TrimSpace(cfg.Str("auth_mechanism"))
	var uriTLS bool
	switch cfg.Str("mode") {
	case "uri":
		raw := strings.TrimSpace(cfg.Str("uri"))
		if raw == "" {
			return nil, nil, errors.New("请填写连接串")
		}
		u, err := parseURI(raw)
		if err != nil {
			return nil, nil, err
		}
		if u.Password != "" {
			c.secrets = append(c.secrets, u.Password, raw)
		}
		if u.SRV && !cfg.Dialer.Direct() {
			return nil, nil, errors.New("经 SSH 隧道或代理时不支持 mongodb+srv 连接串：请改用主机与端口方式直连单个节点，或在连接串里列出副本集成员")
		}
		c.hosts, c.srv = u.Hosts, u.SRV
		opts.ApplyURI(u.String())
		if err := opts.Validate(); err != nil {
			return nil, nil, c.clean(fmt.Errorf("连接串不正确：%w", err))
		}
		if v, ok := u.opt("tls"); ok {
			uriTLS = strings.EqualFold(v, "true")
		} else if v, ok := u.opt("ssl"); ok {
			uriTLS = strings.EqualFold(v, "true")
		} else {
			uriTLS = u.SRV
		}
		if authSource == "" {
			if v, ok := u.opt("authSource"); ok {
				authSource = v
			} else if u.Database != "" {
				authSource = u.Database
			}
		}
		if c.defaultDB == "" && u.Database != "" && mshell.ValidDBName(u.Database) == nil {
			c.defaultDB = u.Database
		}
		if user == "" && u.HasUser && mech != "none" {
			user, password = u.User, u.Password
		}
		if mech == "" {
			if v, ok := u.opt("authMechanism"); ok {
				mech = strings.ToUpper(v)
			}
		}
	default:
		host := strings.TrimSpace(cfg.Str("host"))
		if host == "" {
			return nil, nil, errors.New("请填写主机")
		}
		h, port, err := splitHostPort(host, cfg.Int("port", 27017))
		if err != nil {
			return nil, nil, err
		}
		if p := cfg.Int("port", 27017); p > 0 && !strings.Contains(stripBrackets(host), ":") {
			port = p
		}
		hosts := []string{joinHostPort(h, port)}
		for _, line := range strings.FieldsFunc(cfg.Str("members"), func(r rune) bool { return r == '\n' || r == ',' || r == '\r' }) {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			mh, mp, err := splitHostPort(line, 27017)
			if err != nil {
				return nil, nil, fmt.Errorf("其他成员：%w", err)
			}
			hosts = append(hosts, joinHostPort(mh, mp))
		}
		c.hosts = hosts
		opts.SetHosts(hosts)
		rs := strings.TrimSpace(cfg.Str("replica_set"))
		if rs != "" {
			opts.SetReplicaSet(rs)
		}
		switch cfg.Str("direct") {
		case "true":
			if len(hosts) > 1 {
				return nil, nil, errors.New("直连只能连一个主机：请清空「其他成员」或把直连改成自动")
			}
			opts.SetDirect(true)
		case "false":
			opts.SetDirect(false)
		default:
			opts.SetDirect(len(hosts) == 1 && rs == "")
		}
	}
	// 只读凭据的池用只读账号登录
	if cfg.ReadOnlyPool {
		if u := strings.TrimSpace(cfg.Str("ro_user")); u != "" {
			user, password = u, cfg.Str("ro_password")
			if s := strings.TrimSpace(cfg.Str("ro_auth_source")); s != "" {
				authSource = s
			}
			if mech == "MONGODB-X509" || mech == "none" {
				mech = ""
			}
		}
	}
	if password != "" {
		c.secrets = append(c.secrets, password)
	}
	if ro := cfg.Str("ro_password"); ro != "" {
		c.secrets = append(c.secrets, ro)
	}
	switch mech {
	case "none":
		opts.Auth = nil
	case "", "SCRAM-SHA-256", "SCRAM-SHA-1":
		opts.Auth = nil
		if user != "" {
			cred := options.Credential{Username: user, Password: password, PasswordSet: true, AuthSource: authSource, AuthMechanism: mech}
			if authSource == "" {
				cred.AuthSource = "admin"
			}
			opts.SetAuth(cred)
		}
	case "MONGODB-X509":
		src := authSource
		if src == "" {
			src = "$external"
		}
		opts.SetAuth(options.Credential{AuthMechanism: "MONGODB-X509", Username: user, AuthSource: src})
	default:
		return nil, nil, fmt.Errorf("不支持的认证机制 %s", mech)
	}
	if opts.Auth != nil {
		c.authDB = opts.Auth.AuthSource
	}
	// TLS
	tc, err := buildTLS(cfg, c.hosts, uriTLS, opts.TLSConfig)
	if err != nil {
		return nil, nil, err
	}
	opts.TLSConfig = tc
	if mech == "MONGODB-X509" && (tc == nil || len(tc.Certificates) == 0) {
		return nil, nil, errors.New("X.509 认证需要填写客户端证书与私钥，并开启加密")
	}
	// 读偏好
	if rp := cfg.Str("read_preference"); rp != "" {
		p, err := readPrefOf(rp)
		if err != nil {
			return nil, nil, err
		}
		opts.SetReadPreference(p)
	}
	c.readPref = opts.ReadPreference
	if c.readPref == nil {
		c.readPref = readpref.Primary()
	}
	opts.SetDialer(cfg.Dialer)
	opts.SetAppName("Lemi")
	opts.SetConnectTimeout(time.Duration(timeout) * time.Second)
	opts.SetServerSelectionTimeout(time.Duration(timeout) * time.Second)
	opts.SetMaxPoolSize(10)
	opts.SetMaxConnIdleTime(5 * time.Minute)
	opts.SetHTTPClient(&http.Client{Transport: noHTTP{}})
	opts.SetDisableOCSPEndpointCheck(true)
	if err := opts.Validate(); err != nil {
		return nil, nil, c.clean(err)
	}
	return opts, c, nil
}

func readPrefOf(s string) (*readpref.ReadPref, error) {
	switch s {
	case "", "primary":
		return readpref.Primary(), nil
	case "primaryPreferred":
		return readpref.PrimaryPreferred(), nil
	case "secondary":
		return readpref.Secondary(), nil
	case "secondaryPreferred":
		return readpref.SecondaryPreferred(), nil
	case "nearest":
		return readpref.Nearest(), nil
	}
	return nil, fmt.Errorf("不支持的读偏好 %q", s)
}

// buildTLS 按表单生成 TLS 设置。tls_mode 为空（自动）时：主机端口模式不加密；连接串模式按连接串（uriTLS），
// 表单里填了 PEM 时合并进去。
func buildTLS(cfg *driver.ConnConfig, hosts []string, uriTLS bool, fromURI *tls.Config) (*tls.Config, error) {
	mode := cfg.Str("tls_mode")
	caPEM, certPEM, keyPEM := strings.TrimSpace(cfg.Str("tls_ca")), strings.TrimSpace(cfg.Str("tls_cert")), strings.TrimSpace(cfg.Str("tls_key"))
	if mode == "" {
		if cfg.Str("mode") != "uri" || !uriTLS {
			if caPEM != "" || certPEM != "" {
				mode = "verify-full"
			} else {
				return nil, nil
			}
		} else {
			if fromURI == nil {
				fromURI = &tls.Config{}
			}
			tc := fromURI.Clone()
			if tc.MinVersion == 0 {
				tc.MinVersion = tls.VersionTLS12
			}
			if err := addPEM(tc, caPEM, certPEM, keyPEM); err != nil {
				return nil, err
			}
			return tc, nil
		}
	}
	switch mode {
	case "disable":
		return nil, nil
	case "required", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("未知的加密方式 %q", mode)
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if err := addPEM(tc, caPEM, certPEM, keyPEM); err != nil {
		return nil, err
	}
	switch mode {
	case "required":
		tc.InsecureSkipVerify = true
	case "verify-ca":
		pool := tc.RootCAs
		if pool == nil {
			if sys, err := x509.SystemCertPool(); err == nil {
				pool = sys
			}
		}
		tc.InsecureSkipVerify = true
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("服务器没有提供证书")
			}
			certs := make([]*x509.Certificate, len(raw))
			for i, b := range raw {
				c, err := x509.ParseCertificate(b)
				if err != nil {
					return err
				}
				certs[i] = c
			}
			inter := x509.NewCertPool()
			for _, c := range certs[1:] {
				inter.AddCert(c)
			}
			_, err := certs[0].Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter})
			return err
		}
	case "verify-full":
		if sn := strings.TrimSpace(cfg.Str("tls_server_name")); sn != "" {
			tc.ServerName = sn
		}
	}
	return tc, nil
}

func addPEM(tc *tls.Config, caPEM, certPEM, keyPEM string) error {
	if caPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(caPEM)) {
			return errors.New("CA 证书无法解析（需要 PEM 格式）")
		}
		tc.RootCAs = pool
	}
	if certPEM != "" || keyPEM != "" {
		key := keyPEM
		if key == "" {
			key = certPEM // 证书与私钥写在同一个 PEM 里
		}
		cert, err := tls.X509KeyPair([]byte(certPEM), []byte(key))
		if err != nil {
			return fmt.Errorf("客户端证书或私钥无法解析：%w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	return nil
}

// clean 把错误信息里的口令与连接串打码，并把常见错误换成好懂的说法。
func (c *Conn) clean(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, driver.ErrReadOnly) || errors.Is(err, driver.ErrNotFound) || errors.Is(err, driver.ErrUnsupported) || errors.Is(err, driver.ErrBusy) {
		return err
	}
	msg := err.Error()
	for _, s := range c.secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "***")
		}
	}
	var ce mongo.CommandError
	switch {
	case errors.As(err, &ce) && ce.Code == 18:
		return errors.New("认证失败：用户名、口令或认证库不正确")
	case strings.Contains(msg, "auth error") || strings.Contains(msg, "Authentication failed"):
		return fmt.Errorf("认证失败：用户名、口令或认证库不正确（%s）", msg)
	case mongo.IsTimeout(err) && strings.Contains(msg, "server selection"):
		return fmt.Errorf("连不上服务器（选择服务器超时）：%s", msg)
	}
	return errors.New(msg)
}

// Ping 检查连通（按连接设置的读偏好）。
func (c *Conn) Ping(ctx context.Context) error {
	err := c.client.Database("admin").RunCommand(ctx, bson.D{{Key: "ping", Value: 1}}, options.RunCmd().SetReadPreference(c.readPref)).Err()
	return c.clean(err)
}

// Server 服务器信息（产品、版本、拓扑），第一次取后缓存。
func (c *Conn) Server(ctx context.Context) (driver.ServerInfo, error) {
	c.mu.Lock()
	if c.info != nil {
		info := *c.info
		c.mu.Unlock()
		return info, nil
	}
	c.mu.Unlock()
	admin := c.client.Database("admin")
	rp := options.RunCmd().SetReadPreference(c.readPref)
	var hello bson.M
	if err := admin.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}, rp).Decode(&hello); err != nil {
		// 4.4.2 以前没有 hello
		if err2 := admin.RunCommand(ctx, bson.D{{Key: "isMaster", Value: 1}}, rp).Decode(&hello); err2 != nil {
			return driver.ServerInfo{}, c.clean(err)
		}
	}
	var build bson.M
	_ = admin.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}, rp).Decode(&build)
	info := driver.ServerInfo{Product: "MongoDB", Extra: map[string]any{}}
	if v, ok := build["version"].(string); ok {
		info.Version = v
	}
	topo := topoStandalone
	setName, _ := hello["setName"].(string)
	if setName != "" {
		topo = topoReplicaSet
	} else if msg, _ := hello["msg"].(string); msg == "isdbgrid" {
		topo = topoSharded
	}
	_, sessions := hello["logicalSessionTimeoutMinutes"]
	txOK := sessions && topo != topoStandalone
	if p := cloudProduct(c.hosts); p != "" {
		info.Product = p
	}
	if mods, ok := build["modules"].(bson.A); ok {
		for _, m := range mods {
			if m == "enterprise" {
				info.Extra["edition"] = "enterprise"
			}
		}
	}
	info.Extra["topology"] = topo
	if setName != "" {
		info.Extra["set_name"] = setName
	}
	info.Extra["transactions"] = txOK
	if w, ok := hello["maxWireVersion"]; ok {
		info.Extra["wire_version"] = w
	}
	c.mu.Lock()
	c.info, c.topo, c.txOK, c.setName = &info, topo, txOK, setName
	c.mu.Unlock()
	return info, nil
}

// cloudProduct 按主机名识别 Amazon DocumentDB 与 Azure Cosmos DB。
func cloudProduct(hosts []string) string {
	for _, h := range hosts {
		host, _, _ := splitHostPort(h, 27017)
		host = strings.ToLower(host)
		switch {
		case strings.HasSuffix(host, ".docdb.amazonaws.com") || strings.HasSuffix(host, ".docdb-elastic.amazonaws.com"):
			return "Amazon DocumentDB"
		case strings.HasSuffix(host, ".cosmos.azure.com") || strings.HasSuffix(host, ".mongo.cosmos.azure.com"):
			return "Azure Cosmos DB"
		}
	}
	return ""
}

// topology 拓扑与是否支持事务（Server 之后才准确）。
func (c *Conn) topology(ctx context.Context) (string, bool) {
	_, _ = c.Server(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.topo, c.txOK
}

// Close 关闭客户端与全部会话。
func (c *Conn) Close() error {
	c.mu.Lock()
	list := make([]*session, 0, len(c.sessions))
	for _, s := range c.sessions {
		list = append(list, s)
	}
	c.mu.Unlock()
	for _, s := range list {
		s.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.client.Disconnect(ctx)
}

// Client 底层客户端（备份用）。
func (c *Conn) Client() *mongo.Client { return c.client }

// ReadOnly 这组池是否只读（连接设为只读或只读凭据的池）。
func (c *Conn) ReadOnly() bool { return c.readOnly }

// Hosts 配置里的主机（host:port；SRV 为域名）。
func (c *Conn) Hosts() []string { return append([]string(nil), c.hosts...) }

// ReadPref 连接设置的读偏好。
func (c *Conn) ReadPref() *readpref.ReadPref { return c.readPref }

// db 取库。
func (c *Conn) db(name string) *mongo.Database { return c.client.Database(name) }

// runCmd 在库上执行命令（读偏好按连接设置），返回原始结果。
func (c *Conn) runCmd(ctx context.Context, db string, cmd bson.D) (bson.Raw, error) {
	raw, err := c.db(db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(c.readPref)).Raw()
	if err != nil {
		return nil, c.clean(err)
	}
	return raw, nil
}

// runAdmin 在 admin 库执行命令（主节点）。
func (c *Conn) runPrimary(ctx context.Context, db string, cmd bson.D) (bson.Raw, error) {
	raw, err := c.db(db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(readpref.Primary())).Raw()
	if err != nil {
		return nil, c.clean(err)
	}
	return raw, nil
}

var (
	_ driver.Driver         = (*Driver)(nil)
	_ driver.NetworkDriver  = (*Driver)(nil)
	_ driver.ReadOnlyPooler = (*Driver)(nil)
	_ driver.Conn           = (*Conn)(nil)
)
