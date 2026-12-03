package mongodb

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// 连接串（docs/drivers/mongodb.md §2）：只接受 mongodb:// 与 mongodb+srv://，选项只接受白名单。
// 会让驱动读 Lemi 主机文件（tlsCAFile、tlsCertificateKeyFile）、绕过 Lemi 拨号器（proxyHost…）、访问云元数据地址
// （authMechanismProperties、MONGODB-AWS、MONGODB-OIDC）的选项一律拒绝。

// uriOptions 允许的连接串选项（小写 → 规范写法）。
var uriOptions = map[string]string{}

func init() {
	for _, k := range []string{"replicaSet", "authSource", "authMechanism", "tls", "ssl", "tlsInsecure", "tlsAllowInvalidCertificates",
		"tlsAllowInvalidHostnames", "directConnection", "readPreference", "readPreferenceTags", "maxStalenessSeconds", "retryWrites",
		"retryReads", "w", "wtimeoutMS", "journal", "readConcernLevel", "appName", "compressors", "zlibCompressionLevel",
		"connectTimeoutMS", "socketTimeoutMS", "serverSelectionTimeoutMS", "heartbeatFrequencyMS", "localThresholdMS", "maxPoolSize",
		"minPoolSize", "maxIdleTimeMS", "maxConnecting", "loadBalanced", "srvMaxHosts", "srvServiceName", "timeoutMS"} {
		uriOptions[strings.ToLower(k)] = k
	}
}

// 允许的认证机制。
var authMechanisms = map[string]bool{"SCRAM-SHA-256": true, "SCRAM-SHA-1": true, "MONGODB-X509": true}

// parsedURI 是校验过的连接串。
type parsedURI struct {
	SRV      bool
	User     string
	Password string
	HasUser  bool
	Hosts    []string // host:port（SRV 为域名）
	Database string   // 路径里的默认认证库
	Options  map[string][]string
	// rawOpts 原样保留的选项（k=v，转义不变），重新拼连接串时用
	rawOpts []string
}

// parseURI 解析并校验连接串（不连网）。
func parseURI(raw string) (*parsedURI, error) {
	s := strings.TrimSpace(raw)
	p := &parsedURI{Options: map[string][]string{}}
	switch {
	case strings.HasPrefix(s, "mongodb+srv://"):
		p.SRV = true
		s = s[len("mongodb+srv://"):]
	case strings.HasPrefix(s, "mongodb://"):
		s = s[len("mongodb://"):]
	default:
		return nil, errors.New("连接串要以 mongodb:// 或 mongodb+srv:// 开头")
	}
	// authority 到第一个 / 或 ? 为止
	end := strings.IndexAny(s, "/?")
	authority, rest := s, ""
	if end >= 0 {
		authority, rest = s[:end], s[end:]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		info := authority[:at]
		authority = authority[at+1:]
		user, pass, hasPass := strings.Cut(info, ":")
		u, err := url.PathUnescape(user)
		if err != nil {
			return nil, errors.New("连接串里的用户名转义不正确")
		}
		p.User, p.HasUser = u, true
		if hasPass {
			pw, err := url.PathUnescape(pass)
			if err != nil {
				return nil, errors.New("连接串里的口令转义不正确")
			}
			p.Password = pw
		}
	}
	if authority == "" {
		return nil, errors.New("连接串里没有主机")
	}
	for _, h := range strings.Split(authority, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			return nil, errors.New("连接串里的主机列表不正确")
		}
		host, err := url.PathUnescape(h)
		if err != nil {
			return nil, errors.New("连接串里的主机不正确")
		}
		if strings.HasSuffix(host, ".sock") || strings.HasPrefix(host, "/") {
			return nil, errors.New("不支持 Unix 套接字")
		}
		p.Hosts = append(p.Hosts, host)
	}
	if p.SRV && (len(p.Hosts) != 1 || strings.Contains(stripBrackets(p.Hosts[0]), ":")) {
		return nil, errors.New("mongodb+srv 连接串只能写一个不带端口的域名")
	}
	if strings.HasPrefix(rest, "/") {
		rest = rest[1:]
		db := rest
		if q := strings.IndexByte(rest, '?'); q >= 0 {
			db, rest = rest[:q], rest[q:]
		} else {
			rest = ""
		}
		d, err := url.PathUnescape(db)
		if err != nil {
			return nil, errors.New("连接串里的库名转义不正确")
		}
		p.Database = d
	}
	if strings.HasPrefix(rest, "?") {
		for _, kv := range strings.Split(rest[1:], "&") {
			if kv == "" {
				continue
			}
			k, v, _ := strings.Cut(kv, "=")
			key, err1 := url.QueryUnescape(k)
			val, err2 := url.QueryUnescape(v)
			if err1 != nil || err2 != nil {
				return nil, errors.New("连接串里的选项转义不正确")
			}
			canon, ok := uriOptions[strings.ToLower(key)]
			if !ok {
				return nil, fmt.Errorf("连接串选项 %s 不允许（证书请填在表单的 PEM 字段，代理与 SSH 隧道请用连接的网络设置）", key)
			}
			if canon == "authMechanism" && !authMechanisms[strings.ToUpper(val)] {
				return nil, fmt.Errorf("不支持的认证机制 %s（支持 SCRAM-SHA-256、SCRAM-SHA-1、MONGODB-X509）", val)
			}
			p.Options[canon] = append(p.Options[canon], val)
			if canon != "appName" {
				p.rawOpts = append(p.rawOpts, kv)
			}
		}
	}
	return p, nil
}

// String 重新拼出不带账号的连接串（选项原样保留，appName 去掉，由驱动固定为 Lemi）。账号由调用方另外设置。
func (p *parsedURI) String() string {
	var b strings.Builder
	if p.SRV {
		b.WriteString("mongodb+srv://")
	} else {
		b.WriteString("mongodb://")
	}
	b.WriteString(strings.Join(p.Hosts, ","))
	b.WriteByte('/')
	b.WriteString(url.PathEscape(p.Database))
	if len(p.rawOpts) > 0 {
		b.WriteByte('?')
		b.WriteString(strings.Join(p.rawOpts, "&"))
	}
	return b.String()
}

// opt 取选项的最后一个值。
func (p *parsedURI) opt(k string) (string, bool) {
	v := p.Options[k]
	if len(v) == 0 {
		return "", false
	}
	return v[len(v)-1], true
}

func stripBrackets(h string) string {
	if strings.HasPrefix(h, "[") {
		if i := strings.IndexByte(h, ']'); i > 0 {
			return h[1:i] + h[i+1:]
		}
	}
	return h
}

// splitHostPort 拆 host:port（IPv6 用方括号），没有端口时用默认端口。
func splitHostPort(h string, def int) (string, int, error) {
	h = strings.TrimSpace(h)
	if h == "" {
		return "", 0, errors.New("主机为空")
	}
	if host, port, err := net.SplitHostPort(h); err == nil {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return "", 0, fmt.Errorf("端口不正确：%s", h)
		}
		return host, n, nil
	}
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		return h[1 : len(h)-1], def, nil
	}
	if strings.Count(h, ":") > 1 {
		return h, def, nil // 不带方括号的 IPv6
	}
	return h, def, nil
}

// joinHostPort host:port（IPv6 加方括号）。
func joinHostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
