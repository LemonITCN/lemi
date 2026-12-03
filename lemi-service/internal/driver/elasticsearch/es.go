// Package elasticsearch 是 Elasticsearch / OpenSearch 驱动（docs/drivers/elasticsearch.md）。
//
// 直接用 net/http 调 REST 接口，不引官方客户端；所有出站连接经 ConnConfig.Dialer（网络策略、代理、SSH 隧道），
// 多个地址轮询与故障切换。数据模型 search，查询语言 es（Kibana Dev Tools 写法），库固定为 _。
package elasticsearch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"

	// 备份方式 lemi（.lemies）在导出器包里注册
	_ "github.com/LemonITCN/lemi/lemi-service/internal/datadump/elasticsearch"
)

// ID 驱动 ID；Language 控制台语言。
const (
	ID       = "elasticsearch"
	Language = "es"
	// DB 是固定的第二级（库）名。
	DB = "_"
)

func init() {
	driver.Register(&Driver{})
	sqlsplit.RegisterLanguage(Language, Split)
	sqlclass.RegisterLanguage(Language, sqlclass.Language{Classify: Classify})
}

// Driver 是 Elasticsearch / OpenSearch 驱动。
type Driver struct{}

const example = "GET logs-*/_search\n{\"query\": {\"match\": {\"message\": \"timeout\"}}, \"size\": 20}\n\nPOST _sql\n{\"query\": \"SELECT status, COUNT(*) AS n FROM \\\"logs-*\\\" GROUP BY status\"}"

// Info 驱动描述。
func (d *Driver) Info() driver.Info {
	basic := map[string][]string{"auth": {"basic"}}
	return driver.Info{
		ID: ID, Name: "Elasticsearch / OpenSearch", Category: driver.ModelSearch, Model: driver.ModelSearch, QueryLanguage: Language, DefaultPort: 9200,
		Levels: driver.Levels{DB: "集群", Table: "索引"}, LevelsEN: driver.Levels{DB: "Cluster", Table: "Index"},
		Console:     driver.ConsoleInfo{Language: Language, Split: true, Explain: true, Example: example},
		EditKeyHint: "_id（另带 _index、_routing）", Methods: []string{"lemi"}, NavGroups: navGroupIDs(),
		// 不声明 dump：主干的整库导出 / 运行 SQL 文件只对关系库；ES 的整体导出导入走备份方式 lemi（.lemies）
		Capabilities: []string{driver.CapNavigate, driver.CapIntrospect, driver.CapQuery, driver.CapEdit, driver.CapDDL,
			driver.CapBackup, driver.CapMonitor, driver.CapUsers, driver.CapReadOnly},
		Form: []driver.FormField{
			{Key: "hosts", Label: "地址", LabelEN: "Addresses", Type: "textarea", Group: "basic", Required: true, Placeholder: "https://127.0.0.1:9200",
				Help: "一行一个 http(s)://主机:端口，可以带路径前缀；多个地址轮询并在出错时切换"},
			{Key: "auth", Label: "认证方式", LabelEN: "Authentication", Type: "select", Group: "basic", Default: "basic", Options: []driver.Option{
				{Value: "basic", Label: "用户名与口令"}, {Value: "api_key", Label: "API Key"}, {Value: "bearer", Label: "Bearer 令牌"}, {Value: "none", Label: "不认证"}}},
			{Key: "username", Label: "用户名", LabelEN: "Username", Type: "text", Group: "basic", ShowIf: basic, Placeholder: "elastic"},
			{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Group: "basic", Secret: true, ShowIf: basic},
			{Key: "api_key", Label: "API Key", LabelEN: "API key", Type: "password", Group: "basic", Secret: true, ShowIf: map[string][]string{"auth": {"api_key"}},
				Help: "Base64 编码形式（创建时返回的 encoded），也可以填 id:api_key"},
			{Key: "bearer_token", Label: "Bearer 令牌", LabelEN: "Bearer token", Type: "password", Group: "basic", Secret: true, ShowIf: map[string][]string{"auth": {"bearer"}}},
			{Key: "tls_mode", Label: "证书校验", LabelEN: "Certificate verification", Type: "select", Group: "tls", Default: "verify", Options: []driver.Option{
				{Value: "verify", Label: "校验证书（系统 CA）"}, {Value: "ca", Label: "校验证书（自定义 CA）"}, {Value: "fingerprint", Label: "按 CA 证书指纹校验"},
				{Value: "insecure", Label: "不校验证书（不安全）"}}, Help: "只对 https 地址生效"},
			{Key: "tls_ca", Label: "CA 证书（PEM）", LabelEN: "CA certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"ca"}}},
			{Key: "tls_fingerprint", Label: "CA 证书 SHA-256 指纹", LabelEN: "CA certificate SHA-256 fingerprint", Type: "text", Group: "tls",
				ShowIf: map[string][]string{"tls_mode": {"fingerprint"}}, Help: "Elasticsearch 8 首次启动时打印的 HTTP CA 指纹"},
			{Key: "tls_server_name", Label: "证书主机名（可选）", LabelEN: "TLS server name", Type: "text", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"verify", "ca"}},
				Help: "经 SSH 隧道或用 IP 连接时，用它校验证书"},
			{Key: "tls_cert", Label: "客户端证书（PEM，可选）", LabelEN: "Client certificate (PEM)", Type: "textarea", Group: "tls"},
			{Key: "tls_key", Label: "客户端私钥（PEM，可选）", LabelEN: "Client key (PEM)", Type: "textarea", Group: "tls", Secret: true},
			{Key: "ro_api_key", Label: "只读 API Key（可选）", LabelEN: "Read-only API key", Type: "password", Group: "advanced", Secret: true,
				Help: "只读会话、表格浏览、导出与智能体的只读查询改用它，由服务器拒绝写操作；不填时只按命令白名单拦截"},
			{Key: "distribution", Label: "兼容模式", LabelEN: "Compatibility", Type: "select", Group: "advanced", Default: "auto", Options: []driver.Option{
				{Value: "auto", Label: "自动探测"}, {Value: esapi.Elasticsearch, Label: "Elasticsearch"}, {Value: esapi.OpenSearch, Label: "OpenSearch"}}},
			{Key: "timeout", Label: "请求超时（秒）", LabelEN: "Request timeout (s)", Type: "number", Group: "advanced", Default: 60},
			{Key: "show_hidden", Label: "显示隐藏与系统索引", LabelEN: "Show hidden and system indices", Type: "bool", Group: "advanced"},
		},
	}
}

// HostPort 实现 driver.NetworkDriver：返回规范化后的全部地址，地址变了旧口令作废。
func (d *Driver) HostPort(p map[string]any) (string, int) {
	cfg := &driver.ConnConfig{Params: p}
	nodes, err := parseHosts(cfg.Str("hosts"))
	if err != nil {
		return strings.TrimSpace(cfg.Str("hosts")), 0
	}
	parts := make([]string, len(nodes))
	for i, n := range nodes {
		parts[i] = n.label()
	}
	return strings.Join(parts, ","), 0
}

// SeparateReadOnlyPool 实现 driver.ReadOnlyPooler：填了只读 API Key 时只读会话单独建池。
func (d *Driver) SeparateReadOnlyPool(params map[string]any) bool {
	v, _ := params["ro_api_key"].(string)
	return strings.TrimSpace(v) != ""
}

// Conn 是一组连接（一个连接池）。
type Conn struct {
	cfg        *driver.ConnConfig
	cl         *client
	auth       string // 这组池实际用的认证头（只读池为只读 Key）
	flavor     esapi.Flavor
	server     driver.ServerInfo
	readOnly   bool // 连接设为只读
	roPool     bool // 只读池
	showHidden bool
	timeout    time.Duration

	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
	seq      int64

	secMu   sync.Mutex
	secInfo *securityInfo
}

// Open 打开数据源：探测服务器的发行版与版本。
func (d *Driver) Open(ctx context.Context, cfg *driver.ConnConfig) (driver.Conn, error) {
	main, err := authHeader(cfg)
	if err != nil {
		return nil, err
	}
	cl, err := newClient(cfg, main)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(cfg.Int("timeout", 60)) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	c := &Conn{cfg: cfg, cl: cl, auth: main, readOnly: cfg.ReadOnly, roPool: cfg.ReadOnlyPool, showHidden: cfg.Bool("show_hidden"), timeout: timeout,
		sessions: map[string]*session{}}
	if err := c.detect(ctx, main); err != nil {
		if !cfg.ReadOnlyPool || strings.TrimSpace(cfg.Str("ro_api_key")) == "" {
			cl.close()
			return nil, err
		}
		// 只读池：主凭据探测失败时用只读 Key 再试一次
		if err2 := c.detect(ctx, "ApiKey "+encodeAPIKey(cfg.Str("ro_api_key"))); err2 != nil {
			cl.close()
			return nil, err
		}
	}
	if cfg.ReadOnlyPool {
		if k := strings.TrimSpace(cfg.Str("ro_api_key")); k != "" {
			c.auth = "ApiKey " + encodeAPIKey(k)
		}
	}
	return c, nil
}

// detect 请求 GET / 读发行版与版本。403（凭据有效但没有 monitor 权限）时按 Elasticsearch 8 继续。
func (c *Conn) detect(ctx context.Context, auth string) error {
	dctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	resp, err := c.cl.do(dctx, auth, &esapi.Request{Method: http.MethodGet, Idempotent: true})
	if err != nil {
		return err
	}
	want := c.cfg.Str("distribution")
	switch {
	case resp.Status == http.StatusUnauthorized:
		return errors.New("认证失败：用户名、口令、API Key 或令牌不正确")
	case resp.Status == http.StatusForbidden:
		dist := esapi.Elasticsearch
		if want == esapi.OpenSearch {
			dist = esapi.OpenSearch
		}
		c.flavor = esapi.ParseVersion(dist, "8.0.0")
		if dist == esapi.OpenSearch {
			c.flavor = esapi.ParseVersion(dist, "2.11.0")
		}
		c.server = driver.ServerInfo{Product: c.flavor.Product(), Version: "", Extra: map[string]any{"warning": "当前凭据没有 monitor 权限，无法读取版本号"}}
		return nil
	case !resp.OK():
		return esapi.ParseError(resp.Status, resp.Body)
	}
	var root struct {
		Name        string `json:"name"`
		ClusterName string `json:"cluster_name"`
		ClusterUUID string `json:"cluster_uuid"`
		Tagline     string `json:"tagline"`
		Version     struct {
			Number        string `json:"number"`
			Distribution  string `json:"distribution"`
			BuildFlavor   string `json:"build_flavor"`
			LuceneVersion string `json:"lucene_version"`
		} `json:"version"`
	}
	if err := esapi.Decode(resp.Body, &root); err != nil || root.Version.Number == "" {
		return errors.New("对方不像是 Elasticsearch / OpenSearch：GET / 没有返回版本号")
	}
	dist := esapi.Elasticsearch
	if strings.EqualFold(root.Version.Distribution, esapi.OpenSearch) {
		dist = esapi.OpenSearch
	}
	extra := map[string]any{"cluster_name": root.ClusterName, "cluster_uuid": root.ClusterUUID, "distribution": dist, "lucene_version": root.Version.LuceneVersion,
		"node": root.Name, "addresses": c.cl.addresses()}
	if root.Version.BuildFlavor != "" {
		extra["build_flavor"] = root.Version.BuildFlavor
	}
	if (want == esapi.Elasticsearch || want == esapi.OpenSearch) && want != dist {
		extra["warning"] = fmt.Sprintf("连接设置的兼容模式是 %s，服务器自报是 %s，按设置处理", want, dist)
		dist = want
	}
	c.flavor = esapi.ParseVersion(dist, root.Version.Number)
	if !c.flavor.OpenSearch() && c.flavor.Major > 0 && !c.flavor.AtLeast(7, 10) {
		return fmt.Errorf("不支持 Elasticsearch %s：需要 7.10 及以上（推荐 7.17、8.x、9.x）", root.Version.Number)
	}
	c.server = driver.ServerInfo{Product: c.flavor.Product(), Version: root.Version.Number, Extra: extra}
	return nil
}

// Ping 检查连通：GET /（403 表示凭据有效但缺少 monitor 权限，也算连通）。
func (c *Conn) Ping(ctx context.Context) error {
	resp, err := c.request(ctx, &esapi.Request{Method: http.MethodGet, Idempotent: true})
	if err != nil {
		return err
	}
	switch {
	case resp.OK(), resp.Status == http.StatusForbidden:
		return nil
	case resp.Status == http.StatusUnauthorized:
		return errors.New("认证失败：用户名、口令、API Key 或令牌不正确")
	}
	return esapi.ParseError(resp.Status, resp.Body)
}

// Server 服务器信息。
func (c *Conn) Server(ctx context.Context) (driver.ServerInfo, error) {
	s := c.server
	extra := map[string]any{}
	for k, v := range s.Extra {
		extra[k] = v
	}
	if sec, err := c.security(ctx); err == nil {
		extra["security"] = sec.enabled
	}
	s.Extra = extra
	return s, nil
}

// Close 关闭全部会话与空闲连接。
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	list := make([]*session, 0, len(c.sessions))
	for _, s := range c.sessions {
		list = append(list, s)
	}
	c.mu.Unlock()
	for _, s := range list {
		s.Close()
	}
	c.cl.close()
	return nil
}

// request 发一个请求（用这组池的认证，没有截止时间时加上连接设置的请求超时）。
func (c *Conn) request(ctx context.Context, r *esapi.Request) (*esapi.Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	return c.cl.do(ctx, c.auth, r)
}

// ESRequest 实现 esapi.Requester。
func (c *Conn) ESRequest(ctx context.Context, r *esapi.Request) (*esapi.Response, error) {
	return c.request(ctx, r)
}

// ESFlavor 实现 esapi.Requester。
func (c *Conn) ESFlavor() esapi.Flavor { return c.flavor }

// call 发 JSON 请求并解码（见 esapi.Call）。
func (c *Conn) call(ctx context.Context, method, path string, q map[string]string, body any, out any) error {
	vals := map[string][]string{}
	for k, v := range q {
		vals[k] = []string{v}
	}
	return esapi.Call(ctx, c, method, esapi.Path(path), vals, body, out)
}

// callPath 同 call，路径按分段给出（含用户提供的名称时用它，名称不会被当成多段）。
func (c *Conn) callPath(ctx context.Context, method string, path []string, q map[string]string, body any, out any) error {
	vals := map[string][]string{}
	for k, v := range q {
		vals[k] = []string{v}
	}
	return esapi.Call(ctx, c, method, path, vals, body, out)
}

// expandWildcards 对象树与备份列出索引时的 expand_wildcards。
func (c *Conn) expandWildcards() string {
	if c.showHidden {
		return "all"
	}
	return "open,closed"
}

var (
	_ driver.Driver         = (*Driver)(nil)
	_ driver.NetworkDriver  = (*Driver)(nil)
	_ driver.ReadOnlyPooler = (*Driver)(nil)
	_ esapi.Requester       = (*Conn)(nil)
)
