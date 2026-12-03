package elasticsearch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// maxBody 响应体上限。
const maxBody = 256 << 20

// deadFor 地址出错后多久不再优先选它。
const deadFor = 30 * time.Second

// node 是一个服务器地址。
type node struct {
	scheme string
	host   string // 主机:端口
	prefix string // 路径前缀（不含末尾的 /），例如 /es
	dead   atomic.Int64
}

func (n *node) label() string { return n.scheme + "://" + n.host + n.prefix }

// client 是经 Lemi 拨号器的 HTTP 客户端：多地址轮询与故障切换、认证、TLS。
type client struct {
	nodes []*node
	next  atomic.Uint32
	hc    *http.Client
	tr    *http.Transport
	auth  string // Authorization 头（空 = 不认证）
	ua    string
	mu    sync.Mutex
}

// dialError 拨号失败（请求还没发出去，换地址重试是安全的）。
type dialError struct{ err error }

func (e *dialError) Error() string { return e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// parseHosts 解析地址列表：一行一个或逗号分隔；省略协议按 http，省略端口按 9200。
func parseHosts(s string) ([]*node, error) {
	var out []*node
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' || r == '\r' || r == ' ' || r == '\t' }) {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if !strings.Contains(p, "://") {
			p = "http://" + p
		}
		u, err := url.Parse(p)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("地址「%s」不正确，应为 http(s)://主机:端口", part)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil, fmt.Errorf("地址「%s」的协议只能是 http 或 https", part)
		}
		if u.User != nil {
			return nil, errors.New("地址里不能带用户名与口令，请填在认证设置里")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("地址「%s」不能带查询串", part)
		}
		host := u.Hostname()
		port := u.Port()
		if port == "" {
			port = "9200"
		}
		if pn, err := strconv.Atoi(port); err != nil || pn <= 0 || pn > 65535 {
			return nil, fmt.Errorf("地址「%s」的端口不正确", part)
		}
		prefix := strings.TrimRight(u.EscapedPath(), "/")
		if strings.Contains(prefix, "..") {
			return nil, fmt.Errorf("地址「%s」的路径不正确", part)
		}
		n := &node{scheme: scheme, host: net.JoinHostPort(host, port), prefix: prefix}
		key := n.label()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, errors.New("请填写至少一个地址，例如 https://127.0.0.1:9200")
	}
	return out, nil
}

// encodeAPIKey API Key 可以是 Base64 编码形式，也可以是 id:api_key。
func encodeAPIKey(k string) string {
	k = strings.TrimSpace(k)
	if strings.Contains(k, ":") {
		return base64.StdEncoding.EncodeToString([]byte(k))
	}
	return k
}

// authHeader 按认证方式生成 Authorization 头。
func authHeader(cfg *driver.ConnConfig) (string, error) {
	switch mode := authMode(cfg); mode {
	case "none":
		return "", nil
	case "basic":
		u := cfg.Str("username")
		if u == "" {
			return "", nil
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+cfg.Str("password"))), nil
	case "api_key":
		k := cfg.Str("api_key")
		if k == "" {
			return "", errors.New("请填写 API Key")
		}
		return "ApiKey " + encodeAPIKey(k), nil
	case "bearer":
		t := strings.TrimSpace(cfg.Str("bearer_token"))
		if t == "" {
			return "", errors.New("请填写 Bearer 令牌")
		}
		return "Bearer " + t, nil
	default:
		return "", fmt.Errorf("不支持的认证方式 %q", mode)
	}
}

func authMode(cfg *driver.ConnConfig) string {
	m := cfg.Str("auth")
	if m == "" {
		m = "basic"
	}
	return m
}

// tlsConfig 按证书校验方式生成 TLS 配置。
func tlsConfig(cfg *driver.ConnConfig) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if sn := strings.TrimSpace(cfg.Str("tls_server_name")); sn != "" {
		tc.ServerName = sn
	}
	if certPEM, keyPEM := cfg.Str("tls_cert"), cfg.Str("tls_key"); strings.TrimSpace(certPEM) != "" || strings.TrimSpace(keyPEM) != "" {
		cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
		if err != nil {
			return nil, fmt.Errorf("客户端证书或私钥无法解析：%w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	mode := cfg.Str("tls_mode")
	switch mode {
	case "", "verify":
	case "ca":
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.Str("tls_ca"))) {
			return nil, errors.New("CA 证书无法解析（需要 PEM 格式）")
		}
		tc.RootCAs = pool
	case "fingerprint":
		want := normalizeFingerprint(cfg.Str("tls_fingerprint"))
		if len(want) != 64 {
			return nil, errors.New("CA 证书指纹应为 SHA-256 的 64 位十六进制（可以带冒号）")
		}
		tc.InsecureSkipVerify = true
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			for _, c := range raw {
				sum := sha256.Sum256(c)
				if hex.EncodeToString(sum[:]) == want {
					return nil
				}
			}
			return errors.New("服务器证书链里没有与配置的指纹一致的证书")
		}
	case "insecure":
		tc.InsecureSkipVerify = true
	default:
		return nil, fmt.Errorf("不支持的证书校验方式 %q", mode)
	}
	return tc, nil
}

func normalizeFingerprint(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "sha256:")
	return strings.NewReplacer(":", "", " ", "", "-", "").Replace(s)
}

// newClient 建客户端。dialer 为空时直连（只在测试里出现）。
func newClient(cfg *driver.ConnConfig, auth string) (*client, error) {
	nodes, err := parseHosts(cfg.Str("hosts"))
	if err != nil {
		return nil, err
	}
	tc, err := tlsConfig(cfg)
	if err != nil {
		return nil, err
	}
	d := cfg.Dialer
	if d == nil {
		d = netdial.New(netdial.Config{})
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, &dialError{err}
			}
			return c, nil
		},
		TLSClientConfig:       tc,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &client{nodes: nodes, tr: tr, hc: &http.Client{Transport: tr}, auth: auth, ua: "Lemi/" + version.Version}, nil
}

// order 本次请求尝试地址的顺序：从轮询位置开始，近期出过错的排到后面。
func (c *client) order() []*node {
	n := len(c.nodes)
	start := int(c.next.Add(1)-1) % n
	now := time.Now().UnixNano()
	var alive, dead []*node
	for i := 0; i < n; i++ {
		x := c.nodes[(start+i)%n]
		if x.dead.Load() > now {
			dead = append(dead, x)
		} else {
			alive = append(alive, x)
		}
	}
	return append(alive, dead...)
}

// buildURL 用地址与路径分段拼出请求地址（每段重新编码，不能改写主机）。
func (n *node) buildURL(path []string, q url.Values) string {
	var b strings.Builder
	b.WriteString(n.scheme)
	b.WriteString("://")
	b.WriteString(n.host)
	b.WriteString(n.prefix)
	b.WriteByte('/')
	for i, s := range path {
		if i > 0 {
			b.WriteByte('/')
		}
		b.WriteString(escapeSegment(s))
	}
	if len(q) > 0 {
		b.WriteByte('?')
		b.WriteString(q.Encode())
	}
	return b.String()
}

// escapeSegment 编码一个路径段：除了非保留字符与 ES 常用的逗号、星号、加号、冒号、@，其余全部百分号编码（含 / ? # % 与空白）。
func escapeSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.IndexByte("-._~,*+:@!$'()=", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// do 发请求：拨号失败换下一个地址重试；请求发出后的网络错误与 502/503/504 只对可重试的请求换地址。
func (c *client) do(ctx context.Context, auth string, r *esapi.Request) (*esapi.Response, error) {
	var lastErr error
	order := c.order()
	for i, n := range order {
		var body io.Reader
		if r.Body != nil {
			body = bytes.NewReader(r.Body)
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, n.buildURL(r.Path, r.Query), body)
		if err != nil {
			return nil, err
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		req.Header.Set("User-Agent", c.ua)
		if r.Body != nil {
			if r.NDJSON {
				req.Header.Set("Content-Type", "application/x-ndjson")
			} else {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		if !r.NoAccept {
			req.Header.Set("Accept", "application/json")
		}
		if r.Opaque != "" {
			req.Header.Set("X-Opaque-Id", r.Opaque)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			n.dead.Store(time.Now().Add(deadFor).UnixNano())
			lastErr = netErr(n, err)
			var de *dialError
			if (errors.As(err, &de) || r.Idempotent) && i < len(order)-1 {
				continue
			}
			return nil, lastErr
		}
		data, err := readLimited(resp.Body)
		resp.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = netErr(n, err)
			if r.Idempotent && i < len(order)-1 {
				n.dead.Store(time.Now().Add(deadFor).UnixNano())
				continue
			}
			return nil, lastErr
		}
		if (resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504) && r.Idempotent && i < len(order)-1 {
			n.dead.Store(time.Now().Add(deadFor).UnixNano())
			lastErr = esapi.ParseError(resp.StatusCode, data)
			continue
		}
		n.dead.Store(0)
		return &esapi.Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的地址")
	}
	return nil, lastErr
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("响应超过 %d MB，请缩小 size 或用 _source 过滤字段", maxBody>>20)
	}
	return data, nil
}

// netErr 网络错误：带上出错的地址（不含认证信息），去掉 Go 的 url.Error 包装里重复的完整地址。
func netErr(n *node, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var de *dialError
	if errors.As(err, &de) {
		err = de.err
	}
	return fmt.Errorf("连接 %s 失败：%w", n.label(), err)
}

func (c *client) close() {
	c.tr.CloseIdleConnections()
}

// addresses 全部地址（显示用）。
func (c *client) addresses() []string {
	out := make([]string, len(c.nodes))
	for i, n := range c.nodes {
		out[i] = n.label()
	}
	return out
}
