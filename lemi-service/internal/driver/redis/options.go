package redis

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 连接方式。
const (
	modeStandalone = "standalone"
	modeSentinel   = "sentinel"
	modeCluster    = "cluster"
)

// options 是解析好的连接参数（docs/drivers/redis.md §2）。
type options struct {
	mode         string
	addr         string   // 单机 主机:端口
	sentinels    []string // 哨兵地址
	master       string   // 哨兵的主节点名
	nodes        []string // 集群种子节点
	username     string
	password     string
	sentinelUser string
	sentinelPass string
	db           int // 默认逻辑库
	sep          string
	scanCount    int
	nodeMap      map[string]string // 通告地址 → 实际地址
	timeout      time.Duration
	tls          *tls.Config // nil = 不加密
	tlsVerifyCA  bool        // 只校验证书链不校验主机名
}

const maxAddrs = 64

// normAddr 规范化 主机:端口（缺端口时补默认端口）。
func normAddr(s string, defPort int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("地址为空")
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		// 没有端口：IPv6 要写成 [::1]
		if strings.Count(s, ":") > 1 && !strings.HasPrefix(s, "[") {
			return "", fmt.Errorf("地址 %q 格式不对（IPv6 请写成 [::1]:6379）", s)
		}
		host, port = strings.Trim(s, "[]"), strconv.Itoa(defPort)
	}
	if host == "" {
		return "", fmt.Errorf("地址 %q 缺少主机", s)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p <= 0 || p > 65535 {
		return "", fmt.Errorf("地址 %q 的端口不对", s)
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), nil
}

// addrList 解析多行（或逗号分隔）的地址列表。
func addrList(text string, defPort int) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' || r == ' ' || r == '\t' }) {
		a, err := normAddr(part, defPort)
		if err != nil {
			return nil, err
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	if len(out) > maxAddrs {
		return nil, fmt.Errorf("地址太多（最多 %d 个）", maxAddrs)
	}
	return out, nil
}

// parseNodeMap 解析「通告地址=实际地址」，每行一条。
func parseNodeMap(text string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		from, to, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("节点地址映射 %q 应写成 通告地址=实际地址", line)
		}
		f, err := normAddr(from, 6379)
		if err != nil {
			return nil, fmt.Errorf("节点地址映射：%w", err)
		}
		t, err := normAddr(to, 6379)
		if err != nil {
			return nil, fmt.Errorf("节点地址映射：%w", err)
		}
		out[f] = t
	}
	if len(out) > maxAddrs {
		return nil, fmt.Errorf("节点地址映射太多（最多 %d 条）", maxAddrs)
	}
	return out, nil
}

func modeOf(cfg *driver.ConnConfig) string {
	switch m := cfg.Str("mode"); m {
	case modeSentinel, modeCluster:
		return m
	}
	return modeStandalone
}

// parseOptions 校验并解析表单参数。readOnlyPool 时用只读账号。
func parseOptions(cfg *driver.ConnConfig) (*options, error) {
	o := &options{mode: modeOf(cfg), sep: ":", scanCount: 1000, timeout: 10 * time.Second}
	var err error
	switch o.mode {
	case modeStandalone:
		host := strings.TrimSpace(cfg.Str("host"))
		if host == "" {
			return nil, errors.New("请填写主机")
		}
		port := cfg.Int("port", 6379)
		if port <= 0 || port > 65535 {
			return nil, errors.New("端口不对")
		}
		o.addr = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	case modeSentinel:
		if o.sentinels, err = addrList(cfg.Str("sentinels"), 26379); err != nil {
			return nil, fmt.Errorf("哨兵地址：%w", err)
		}
		if len(o.sentinels) == 0 {
			return nil, errors.New("请填写哨兵地址")
		}
		o.master = strings.TrimSpace(cfg.Str("master_name"))
		if o.master == "" {
			o.master = "mymaster"
		}
		o.sentinelUser, o.sentinelPass = cfg.Str("sentinel_username"), cfg.Str("sentinel_password")
	case modeCluster:
		if o.nodes, err = addrList(cfg.Str("cluster_nodes"), 6379); err != nil {
			return nil, fmt.Errorf("集群节点：%w", err)
		}
		if len(o.nodes) == 0 {
			return nil, errors.New("请填写集群节点")
		}
	}
	if o.mode != modeStandalone {
		if o.nodeMap, err = parseNodeMap(cfg.Str("node_map")); err != nil {
			return nil, err
		}
	}
	o.username, o.password = strings.TrimSpace(cfg.Str("username")), cfg.Str("password")
	if cfg.ReadOnlyPool {
		o.username, o.password = strings.TrimSpace(cfg.Str("ro_username")), cfg.Str("ro_password")
	}
	if o.mode != modeCluster {
		o.db = cfg.Int("database", 0)
		if o.db < 0 || o.db > 100000 {
			return nil, errors.New("默认逻辑库不对")
		}
	}
	if _, has := cfg.Params["separator"]; has {
		o.sep = cfg.Str("separator")
	}
	if len(o.sep) > 16 {
		return nil, errors.New("键分隔符太长")
	}
	if n := cfg.Int("scan_count", 1000); n > 0 {
		o.scanCount = min(n, 10000)
	}
	if n := cfg.Int("connect_timeout", 10); n > 0 {
		o.timeout = time.Duration(min(n, 300)) * time.Second
	}
	if o.tls, o.tlsVerifyCA, err = buildTLS(cfg); err != nil {
		return nil, err
	}
	return o, nil
}

// buildTLS 按加密方式生成 TLS 配置（ServerName 留给拨号时按节点地址填）。
func buildTLS(cfg *driver.ConnConfig) (*tls.Config, bool, error) {
	mode := cfg.Str("tls_mode")
	if mode == "" || mode == "disable" {
		return nil, false, nil
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if certPEM, keyPEM := cfg.Str("tls_cert"), cfg.Str("tls_key"); certPEM != "" || keyPEM != "" {
		cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
		if err != nil {
			return nil, false, fmt.Errorf("客户端证书或私钥无法解析：%w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	switch mode {
	case "require":
		tc.InsecureSkipVerify = true
		return tc, false, nil
	case "verify-ca", "verify-full":
		pool := x509.NewCertPool()
		if ca := cfg.Str("tls_ca"); ca != "" {
			if !pool.AppendCertsFromPEM([]byte(ca)) {
				return nil, false, errors.New("CA 证书无法解析（需要 PEM 格式）")
			}
		} else if sys, err := x509.SystemCertPool(); err == nil {
			pool = sys
		}
		tc.RootCAs = pool
		if mode == "verify-full" {
			tc.ServerName = strings.TrimSpace(cfg.Str("tls_server_name"))
			return tc, false, nil
		}
		// 只校验证书链，不校验主机名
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
		return tc, true, nil
	}
	return nil, false, fmt.Errorf("未知的加密方式 %q", mode)
}

// hostPortKey HostPort 用的地址标识：单机为主机与端口；哨兵、集群为连接方式 + 排序后的地址 + 节点映射（任何一项变了旧密钥作废）。
func hostPortKey(p map[string]any) (string, int) {
	cfg := &driver.ConnConfig{Params: p}
	switch modeOf(cfg) {
	case modeSentinel:
		list, _ := addrList(cfg.Str("sentinels"), 26379)
		sort.Strings(list)
		return "sentinel|" + strings.TrimSpace(cfg.Str("master_name")) + "|" + strings.Join(list, ",") + "|" + mapKey(cfg.Str("node_map")), 0
	case modeCluster:
		list, _ := addrList(cfg.Str("cluster_nodes"), 6379)
		sort.Strings(list)
		return "cluster|" + strings.Join(list, ",") + "|" + mapKey(cfg.Str("node_map")), 0
	}
	return strings.TrimSpace(cfg.Str("host")), cfg.Int("port", 6379)
}

func mapKey(text string) string {
	m, err := parseNodeMap(text)
	if err != nil {
		return text
	}
	keys := make([]string, 0, len(m))
	for k, v := range m {
		keys = append(keys, k+"="+v)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// dialFunc 生成 go-redis 用的拨号函数：先按节点映射换成实际地址，经 Lemi 的拨号器（网络策略、代理、SSH）建立连接，再做 TLS。
func dialFunc(d interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}, o *options) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		target := addr
		if m, ok := o.nodeMap[addr]; ok {
			target = m
		}
		nc, err := d.DialContext(ctx, "tcp", target)
		if err != nil {
			return nil, err
		}
		if o.tls == nil {
			return nc, nil
		}
		tc := o.tls.Clone()
		if tc.ServerName == "" && !tc.InsecureSkipVerify {
			host, _, _ := net.SplitHostPort(addr)
			tc.ServerName = host
		}
		conn := tls.Client(nc, tc)
		if dl, ok := ctx.Deadline(); ok {
			_ = nc.SetDeadline(dl)
		}
		if err := conn.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("TLS 握手失败：%w", err)
		}
		_ = nc.SetDeadline(time.Time{})
		return conn, nil
	}
}
