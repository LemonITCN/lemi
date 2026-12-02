// Package redis 是 Redis 驱动（docs/drivers/redis.md）：单机、哨兵、集群，ACL 用户、SSH 隧道、代理、TLS；
// 对象树按分隔符分组、控制台、键视图、对象动作、监控、ACL 账号。兼容 Valkey、KeyDB、Dragonfly 的协议兼容部分。
// 备份方式（lemi、commands）在 internal/datadump/redis，这里导入它完成注册。
package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/LemonITCN/lemi/lemi-service/internal/datadump/redis"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	goredis "github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
)

func init() { driver.Register(&Driver{}) }

// Driver 是 Redis 驱动。
type Driver struct{}

var (
	modeOptions = []driver.Option{{Value: modeStandalone, Label: "单机"}, {Value: modeSentinel, Label: "哨兵"}, {Value: modeCluster, Label: "集群"}}
	tlsModes    = []driver.Option{
		{Value: "disable", Label: "不加密"},
		{Value: "require", Label: "加密（不校验证书）"},
		{Value: "verify-ca", Label: "加密并校验 CA"},
		{Value: "verify-full", Label: "加密并校验 CA 与主机名"},
	}
)

// Info 驱动描述。
func (d *Driver) Info() driver.Info {
	standalone := map[string][]string{"mode": {modeStandalone}}
	sentinel := map[string][]string{"mode": {modeSentinel}}
	cluster := map[string][]string{"mode": {modeCluster}}
	notCluster := map[string][]string{"mode": {modeStandalone, modeSentinel}}
	multi := map[string][]string{"mode": {modeSentinel, modeCluster}}
	tlsOn := map[string][]string{"tls_mode": {"require", "verify-ca", "verify-full"}}
	return driver.Info{
		ID: "redis", Name: "Redis / Valkey", Category: driver.ModelKeyValue, Model: driver.ModelKeyValue, QueryLanguage: Language, DefaultPort: 6379,
		Levels: driver.Levels{DB: "逻辑库", Table: "键"}, LevelsEN: driver.Levels{DB: "Database", Table: "Key"},
		Console:     driver.ConsoleInfo{Language: Language, Split: true, Explain: false, Transactions: true, Example: "HGETALL user:1"},
		EditKeyHint: "字段 / 成员 / 下标 / 消息 ID", Methods: []string{"lemi", "commands"},
		Capabilities: []string{driver.CapNavigate, driver.CapIntrospect, driver.CapQuery, driver.CapEdit, driver.CapDDL, driver.CapBackup,
			driver.CapMonitor, driver.CapUsers, driver.CapReadOnly},
		Form: []driver.FormField{
			{Key: "mode", Label: "连接方式", LabelEN: "Mode", Type: "select", Group: "basic", Default: modeStandalone, Options: modeOptions},
			{Key: "host", Label: "主机", LabelEN: "Host", Type: "text", Group: "basic", Placeholder: "127.0.0.1", ShowIf: standalone},
			{Key: "port", Label: "端口", LabelEN: "Port", Type: "number", Group: "basic", Default: 6379, ShowIf: standalone},
			{Key: "sentinels", Label: "哨兵地址", LabelEN: "Sentinels", Type: "textarea", Group: "basic", Placeholder: "10.0.0.1:26379\n10.0.0.2:26379", Help: "每行一个 主机:端口", ShowIf: sentinel},
			{Key: "master_name", Label: "主节点名称", LabelEN: "Master name", Type: "text", Group: "basic", Default: "mymaster", ShowIf: sentinel},
			{Key: "cluster_nodes", Label: "集群节点", LabelEN: "Cluster nodes", Type: "textarea", Group: "basic", Placeholder: "10.0.0.1:6379\n10.0.0.2:6379", Help: "每行一个 主机:端口，写几个即可，其余节点自动发现", ShowIf: cluster},
			{Key: "username", Label: "用户名", LabelEN: "Username", Type: "text", Group: "basic", Placeholder: "default", Help: "ACL 用户；留空为 default"},
			{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Group: "basic", Secret: true},
			{Key: "database", Label: "默认逻辑库", LabelEN: "Default database", Type: "number", Group: "basic", Default: 0, ShowIf: notCluster},
			{Key: "sentinel_username", Label: "哨兵用户名", LabelEN: "Sentinel username", Type: "text", Group: "basic", ShowIf: sentinel},
			{Key: "sentinel_password", Label: "哨兵口令", LabelEN: "Sentinel password", Type: "password", Group: "basic", Secret: true, ShowIf: sentinel},
			{Key: "tls_mode", Label: "加密方式", LabelEN: "TLS", Type: "select", Group: "tls", Default: "disable", Options: tlsModes},
			{Key: "tls_ca", Label: "CA 证书（PEM）", LabelEN: "CA certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"verify-ca", "verify-full"}}},
			{Key: "tls_cert", Label: "客户端证书（PEM，可选）", LabelEN: "Client certificate (PEM)", Type: "textarea", Group: "tls", ShowIf: tlsOn},
			{Key: "tls_key", Label: "客户端私钥（PEM，可选）", LabelEN: "Client key (PEM)", Type: "textarea", Group: "tls", Secret: true, ShowIf: tlsOn},
			{Key: "tls_server_name", Label: "证书主机名（可选）", LabelEN: "TLS server name", Type: "text", Group: "tls", ShowIf: map[string][]string{"tls_mode": {"verify-full"}}},
			{Key: "ro_username", Label: "只读用户名", LabelEN: "Read-only username", Type: "text", Group: "advanced", Help: "填了以后只读会话与表格浏览改用这组账号"},
			{Key: "ro_password", Label: "只读口令", LabelEN: "Read-only password", Type: "password", Group: "advanced", Secret: true},
			{Key: "separator", Label: "键分隔符", LabelEN: "Key separator", Type: "text", Group: "advanced", Default: ":", Help: "对象树按它把键分组成文件夹；留空不分组"},
			{Key: "scan_count", Label: "每次扫描键数", LabelEN: "Keys per scan", Type: "number", Group: "advanced", Default: 1000},
			{Key: "node_map", Label: "节点地址映射", LabelEN: "Node address map", Type: "textarea", Group: "advanced", Placeholder: "172.18.0.5:6379=203.0.113.10:16379", Help: "节点通告的地址连不上时（容器、NAT），每行写 通告地址=实际地址", ShowIf: multi},
			{Key: "connect_timeout", Label: "连接超时（秒）", LabelEN: "Connect timeout (s)", Type: "number", Group: "advanced", Default: 10},
		},
	}
}

// HostPort 实现 driver.NetworkDriver。
func (d *Driver) HostPort(p map[string]any) (string, int) { return hostPortKey(p) }

// SeparateReadOnlyPool 实现 driver.ReadOnlyPooler：填了只读账号时只读会话单独建池。
func (d *Driver) SeparateReadOnlyPool(params map[string]any) bool {
	cfg := &driver.ConnConfig{Params: params}
	return strings.TrimSpace(cfg.Str("ro_username")) != "" || cfg.Str("ro_password") != ""
}

// maxSessions 一组池里同时打开的控制台会话上限。
const maxSessions = 32

// Conn 是一组连接池（一个 PoolKey 一个）。
type Conn struct {
	o        *options
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	readOnly bool

	mu      sync.Mutex
	clients map[int]*goredis.Client // 单机 / 哨兵：每个逻辑库一个
	cluster *goredis.ClusterClient
	nsess   int
	closed  bool
	meta    *serverMeta
	big     *bigScan
	counts  countCache
}

// Open 打开数据源（不立即连接；第一次使用时建立连接并认证）。
func (d *Driver) Open(ctx context.Context, cfg *driver.ConnConfig) (driver.Conn, error) {
	if cfg.Dialer == nil {
		return nil, errors.New("内部错误：缺少网络拨号器")
	}
	o, err := parseOptions(cfg)
	if err != nil {
		return nil, err
	}
	c := &Conn{o: o, dial: dialFunc(cfg.Dialer, o), readOnly: cfg.ReadOnly || cfg.ReadOnlyPool, clients: map[int]*goredis.Client{}}
	if o.mode == modeCluster {
		c.cluster = goredis.NewClusterClient(c.clusterOptions(4, "lemi"))
	}
	// 打开时验证一次：认证失败、地址不通在这里报错
	if err := c.Ping(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func disabledMaint() *maintnotifications.Config {
	return &maintnotifications.Config{Mode: maintnotifications.ModeDisabled}
}

// clientOptions 单机客户端的选项。
func (c *Conn) clientOptions(db, pool int, name string) *goredis.Options {
	return &goredis.Options{
		Addr: c.o.addr, Dialer: c.dial, Username: c.o.username, Password: c.o.password, DB: db, Protocol: 3, ClientName: name,
		DisableIdentity: true, MaxRetries: -1, DialTimeout: c.o.timeout, DialerRetries: 1, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, ContextTimeoutEnabled: true, PoolSize: pool, PoolTimeout: 30 * time.Second,
		ConnMaxIdleTime: 5 * time.Minute, PipelinePoolSize: -1, MaintNotificationsConfig: disabledMaint(),
	}
}

func (c *Conn) failoverOptions(db, pool int, name string) *goredis.FailoverOptions {
	return &goredis.FailoverOptions{
		MasterName: c.o.master, SentinelAddrs: c.o.sentinels, SentinelUsername: c.o.sentinelUser, SentinelPassword: c.o.sentinelPass,
		Dialer: c.dial, Username: c.o.username, Password: c.o.password, DB: db, Protocol: 3, ClientName: name,
		DisableIdentity: true, MaxRetries: -1, DialTimeout: c.o.timeout, DialerRetries: 1, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, ContextTimeoutEnabled: true, PoolSize: pool, PoolTimeout: 30 * time.Second,
		ConnMaxIdleTime: 5 * time.Minute, PipelinePoolSize: -1,
	}
}

func (c *Conn) clusterOptions(pool int, name string) *goredis.ClusterOptions {
	return &goredis.ClusterOptions{
		Addrs: c.o.nodes, Dialer: c.dial, Username: c.o.username, Password: c.o.password, Protocol: 3, ClientName: name,
		DisableIdentity: true, MaxRetries: -1, MaxRedirects: 8, DialTimeout: c.o.timeout, DialerRetries: 1, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, ContextTimeoutEnabled: true, PoolSize: pool, PoolTimeout: 30 * time.Second,
		ConnMaxIdleTime: 5 * time.Minute, PipelinePoolSize: -1, MaintNotificationsConfig: disabledMaint(),
	}
}

// errClosed 连接已关闭。
var errClosed = errors.New("连接已关闭")

// client 某个逻辑库的共享客户端（表格浏览、对象树、动作、监控用）。
func (c *Conn) client(db int) (goredis.UniversalClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errClosed
	}
	if c.cluster != nil {
		if db != 0 {
			return nil, fmt.Errorf("集群只有逻辑库 0")
		}
		return c.cluster, nil
	}
	if cl := c.clients[db]; cl != nil {
		return cl, nil
	}
	var cl *goredis.Client
	if c.o.mode == modeSentinel {
		cl = goredis.NewFailoverClient(c.failoverOptions(db, 4, "lemi"))
	} else {
		cl = goredis.NewClient(c.clientOptions(db, 4, "lemi"))
	}
	c.clients[db] = cl
	return cl, nil
}

// node 是一个可以执行无键命令的节点（单机 / 哨兵为主节点本身，集群为各主节点）。
type node struct {
	addr string
	c    goredis.UniversalClient
}

// nodes 执行无键命令、SCAN 的节点：单机 / 哨兵一个，集群为全部主节点（按地址排序）。
func (c *Conn) nodes(ctx context.Context, db int) ([]node, error) {
	cl, err := c.client(db)
	if err != nil {
		return nil, err
	}
	if c.cluster == nil {
		addr := c.o.addr
		if c.o.mode == modeSentinel {
			addr = c.o.master
		}
		return []node{{addr: addr, c: cl}}, nil
	}
	var mu sync.Mutex
	var out []node
	err = c.cluster.ForEachMaster(ctx, func(ctx context.Context, m *goredis.Client) error {
		mu.Lock()
		out = append(out, node{addr: m.Options().Addr, c: m})
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].addr < out[j].addr })
	return out, nil
}

// allNodes 集群里的全部节点（含从节点，ACL 操作用）；非集群同 nodes。
func (c *Conn) allNodes(ctx context.Context) ([]node, error) {
	if c.cluster == nil {
		return c.nodes(ctx, c.o.db)
	}
	var mu sync.Mutex
	var out []node
	err := c.cluster.ForEachShard(ctx, func(ctx context.Context, m *goredis.Client) error {
		mu.Lock()
		out = append(out, node{addr: m.Options().Addr, c: m})
		mu.Unlock()
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].addr < out[j].addr })
	return out, err
}

// writable 只读池、只读连接拒绝写。
func (c *Conn) writable() error {
	if c.readOnly {
		return driver.ErrReadOnly
	}
	return nil
}

// Ping 检查连通：单机 / 哨兵 PING；集群对每个主节点 PING 并检查集群状态。
func (c *Conn) Ping(ctx context.Context) error {
	if c.cluster == nil {
		cl, err := c.client(c.o.db)
		if err != nil {
			return err
		}
		return friendly(cl.Ping(ctx).Err())
	}
	if err := c.cluster.ForEachMaster(ctx, func(ctx context.Context, m *goredis.Client) error { return m.Ping(ctx).Err() }); err != nil {
		return friendly(err)
	}
	info, err := c.cluster.ClusterInfo(ctx).Result()
	if err != nil {
		return friendly(err)
	}
	if st := infoField(info, "cluster_state"); st != "" && st != "ok" {
		return fmt.Errorf("集群状态异常：%s", st)
	}
	return nil
}

// friendly 把常见的连接错误翻译成中文（保留服务器原文）。
func friendly(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "WRONGPASS"), strings.Contains(msg, "invalid password"), strings.Contains(msg, "invalid username-password"):
		return fmt.Errorf("认证失败，用户名或口令不对（%s）", msg)
	case strings.Contains(msg, "NOAUTH"):
		return fmt.Errorf("服务器要求口令（%s）", msg)
	case strings.Contains(msg, "NOPERM"):
		return fmt.Errorf("没有权限（%s）", msg)
	}
	return err
}

// serverMeta 是服务器的产品与版本。
type serverMeta struct {
	Product string
	Version string
	Major   int
	Minor   int
	Mode    string // INFO 里的 redis_mode
	Role    string
	OS      string
	Uptime  int64
	at      time.Time
}

// infoField 从 INFO 文本里取一个字段。
func infoField(info, name string) string {
	for _, line := range strings.Split(info, "\n") {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":"); ok && k == name {
			return v
		}
	}
	return ""
}

// infoSections 取若干个 INFO 分区：Redis 7 以前 INFO 只接受一个分区，所以一个分区一条命令（流水线）再拼起来。
func infoSections(ctx context.Context, cl goredis.UniversalClient, sections ...string) (string, error) {
	if len(sections) <= 1 {
		return cl.Info(ctx, sections...).Result()
	}
	cmds := make([]*goredis.StringCmd, len(sections))
	_, err := cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, s := range sections {
			cmds[i] = p.Info(ctx, s)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, cmd := range cmds {
		b.WriteString(cmd.Val())
		b.WriteString("\r\n")
	}
	return b.String(), nil
}

// parseInfo 把 INFO 文本解析成 分区 → 字段 → 值。
func parseInfo(info string) map[string]map[string]string {
	out := map[string]map[string]string{}
	sec := "default"
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			sec = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "#")))
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if out[sec] == nil {
			out[sec] = map[string]string{}
		}
		out[sec][k] = v
	}
	return out
}

// detectProduct 按 INFO server 识别产品与版本（docs/drivers/redis.md §1）。
func detectProduct(server map[string]string) (product, version string) {
	v := server["redis_version"]
	switch {
	case server["server_name"] == "valkey" || server["valkey_version"] != "":
		if server["valkey_version"] != "" {
			v = server["valkey_version"]
		}
		return "Valkey", v
	case server["dragonfly_version"] != "":
		return "Dragonfly", strings.TrimPrefix(strings.TrimPrefix(server["dragonfly_version"], "df-"), "v")
	case strings.Contains(strings.ToLower(server["executable"]), "keydb") || server["keydb_version"] != "":
		return "KeyDB", v
	}
	return "Redis", v
}

func parseVersion(v string) (major, minor int) {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) >= 1 {
		major, _ = strconv.Atoi(parts[0])
	}
	if len(parts) >= 2 {
		minor, _ = strconv.Atoi(parts[1])
	}
	return
}

// serverInfo 取服务器信息（缓存 1 分钟）。集群取第一个主节点。
func (c *Conn) serverInfo(ctx context.Context) (*serverMeta, error) {
	c.mu.Lock()
	if c.meta != nil && time.Since(c.meta.at) < time.Minute {
		m := c.meta
		c.mu.Unlock()
		return m, nil
	}
	c.mu.Unlock()
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return nil, err
	}
	text, err := infoSections(ctx, ns[0].c, "server", "replication")
	if err != nil {
		return nil, friendly(err)
	}
	info := parseInfo(text)
	m := &serverMeta{Mode: info["server"]["redis_mode"], Role: info["replication"]["role"], OS: info["server"]["os"], at: time.Now()}
	m.Product, m.Version = detectProduct(info["server"])
	m.Major, m.Minor = parseVersion(info["server"]["redis_version"])
	m.Uptime, _ = strconv.ParseInt(info["server"]["uptime_in_seconds"], 10, 64)
	c.mu.Lock()
	c.meta = m
	c.mu.Unlock()
	return m, nil
}

// atLeast 服务器（按 redis_version）是否不低于 major.minor。
func (m *serverMeta) atLeast(major, minor int) bool {
	return m.Major > major || (m.Major == major && m.Minor >= minor)
}

// Server 服务器信息。
func (c *Conn) Server(ctx context.Context) (driver.ServerInfo, error) {
	m, err := c.serverInfo(ctx)
	if err != nil {
		return driver.ServerInfo{}, err
	}
	extra := map[string]any{"mode": c.o.mode, "role": m.Role}
	if m.OS != "" {
		extra["os"] = m.OS
	}
	if c.cluster != nil {
		if ns, err := c.nodes(ctx, 0); err == nil {
			extra["masters"] = len(ns)
		}
	}
	if c.o.mode == modeSentinel {
		extra["master_name"] = c.o.master
	}
	return driver.ServerInfo{Product: m.Product, Version: m.Version, Extra: extra}, nil
}

// Close 关闭全部客户端与后台任务。
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	clients := c.clients
	c.clients = map[int]*goredis.Client{}
	cluster := c.cluster
	big := c.big
	c.mu.Unlock()
	if big != nil {
		big.cancel()
	}
	for _, cl := range clients {
		cl.Close()
	}
	if cluster != nil {
		cluster.Close()
	}
	return nil
}

// parseDB 解析接口里的逻辑库号（"0"…）。集群只有 0。
func (c *Conn) parseDB(s string) (int, error) {
	if s == "" {
		return c.o.db, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "db"))
	if err != nil || n < 0 || n > 100000 {
		return 0, driver.ErrNotFound
	}
	if c.cluster != nil && n != 0 {
		return 0, driver.ErrNotFound
	}
	return n, nil
}

var (
	_ driver.Driver         = (*Driver)(nil)
	_ driver.NetworkDriver  = (*Driver)(nil)
	_ driver.ReadOnlyPooler = (*Driver)(nil)
)
