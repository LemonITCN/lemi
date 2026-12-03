package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/app"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

// 对外服务（docs/desktop.md §5.2）：在本机内核上打开监听，提供完整的 Web 服务（网页版界面 + API + MCP），等同 lemi serve，
// 安全策略完全相同（同一套路由与中间件；本机所有者不能经网络登录）。设置存在本机内核的系统设置里（键 desktop.service），
// 客户端启动时按设置自动打开。关闭时停止监听，并让经网络建立的登录会话全部失效。

const serviceKey = "desktop.service"

// DefaultServiceListen 对外服务的默认监听地址。
const DefaultServiceListen = "0.0.0.0:7700"

type serviceSettings struct {
	Enabled     bool     `json:"enabled"`
	Listen      string   `json:"listen"`
	PublicURL   string   `json:"public_url"`
	TLSMode     string   `json:"tls_mode"` // off | manual | acme
	TLSCert     string   `json:"tls_cert"` // manual：证书文件路径
	TLSKey      string   `json:"tls_key"`  // manual：私钥文件路径
	ACMEDomains []string `json:"acme_domains"`
	ACMEEmail   string   `json:"acme_email"`
}

func (s *serviceSettings) normalize() {
	if s.Listen == "" {
		s.Listen = DefaultServiceListen
	}
	if s.TLSMode == "" {
		s.TLSMode = "off"
	}
	if s.ACMEDomains == nil {
		s.ACMEDomains = []string{}
	}
}

// readServiceSettings 在装配本机内核之前读出对外服务设置（对外地址要在装配时定下来）。
func readServiceSettings(cfg *config.Config) (serviceSettings, error) {
	var s serviceSettings
	defer s.normalize()
	st, err := store.Open(context.Background(), cfg.Path("lemi.db"))
	if err != nil {
		return s, err
	}
	defer st.Close()
	_, err = settings.New(st).GetJSON(context.Background(), serviceKey, &s)
	return s, err
}

type serviceManager struct {
	k  *localKernel
	mu sync.Mutex
	// set 是保存的设置；running 是当前生效的（监听中时）
	set      serviceSettings
	listener *app.Listener
	running  serviceSettings
	err      *T // 打开或运行中的错误：service.get / service.state 里按界面语言给出
	warning  string
	startPub string // 内核装配时用的对外地址（改了要重启核心才完全生效）
}

func newServiceManager(k *localKernel, s serviceSettings) *serviceManager {
	s.normalize()
	return &serviceManager{k: k, set: s, startPub: s.PublicURL}
}

// autoStart 客户端启动时按设置自动打开。
func (m *serviceManager) autoStart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.set.Enabled {
		return
	}
	if err := m.startLocked(m.set); err != nil {
		m.err = ptrT(asT(err))
		m.k.c.log.Warn("对外服务没有打开", "err", err)
	}
}

func (m *serviceManager) startLocked(s serviceSettings) error {
	l, err := m.k.app.StartListener(app.ListenConfig{Listen: s.Listen, TLS: config.TLS{Mode: s.TLSMode, Cert: s.TLSCert, Key: s.TLSKey,
		ACMEDomains: s.ACMEDomains, ACMEEmail: s.ACMEEmail}})
	if err != nil {
		return err
	}
	m.listener, m.running, m.err, m.warning = l, s, nil, ""
	if l.Scheme == "http" && !loopbackListen(s.Listen) {
		m.warning = "insecure_http"
	}
	m.k.c.log.Info("对外服务已打开", "listen", l.Addr.String(), "scheme", l.Scheme)
	m.k.app.Audit.Record(audit.Entry{UserID: m.k.app.LocalOwnerID(), Action: "service.start", IP: web.LocalIP, Source: audit.SrcUI, OK: true},
		map[string]any{"listen": s.Listen, "tls_mode": s.TLSMode})
	go func(l *app.Listener) {
		for {
			select {
			case err := <-l.RedirectErr:
				m.mu.Lock()
				if m.listener == l {
					m.warning = "acme_redirect_failed: " + err.Error()
				}
				m.mu.Unlock()
				m.k.c.emit("service.state", m.state())
			case err := <-l.Err():
				if err == nil {
					return
				}
				m.mu.Lock()
				if m.listener == l {
					m.listener, m.err = nil, ptrT(Tf("监听意外停止：%v", err))
				}
				m.mu.Unlock()
				m.k.c.log.Error("对外服务监听意外停止", "err", err)
				m.k.c.emit("service.state", m.state())
				return
			}
		}
	}(l)
	return nil
}

// stopLocked 停止监听；revoke 时让经网络建立的登录会话全部失效、断开网络上的实时连接。
func (m *serviceManager) stopLocked(revoke bool) {
	if m.listener != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		m.listener.Stop(ctx)
		cancel()
		m.listener = nil
		m.k.c.log.Info("对外服务已关闭")
	}
	if revoke {
		m.k.app.Hub.CloseNetwork()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := m.k.app.Store.Exec(ctx, `DELETE FROM sessions`); err != nil {
			m.k.c.log.Warn("吊销网络会话失败", "err", err)
		}
		m.k.app.Audit.Record(audit.Entry{UserID: m.k.app.LocalOwnerID(), Action: "service.stop", IP: web.LocalIP, Source: audit.SrcUI, OK: true}, nil)
	}
}

// shutdown 核心退出：只停止监听（会话保留，下次启动按设置重新打开，与服务器重启一样）。
func (m *serviceManager) shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked(false)
}

// localHost 进程内请求的 Host：对外服务开着时用它的地址，接口里按请求推断出来的链接（MCP 配置片段等）才能用。
func (m *serviceManager) localHost() (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listener == nil {
		return "localhost", false
	}
	_, port, _ := net.SplitHostPort(m.listener.Addr.String())
	host := "localhost:" + port
	if m.running.TLSMode == "acme" && len(m.running.ACMEDomains) > 0 {
		host = m.running.ACMEDomains[0]
		if port != "443" {
			host += ":" + port
		}
	}
	return host, m.listener.Scheme == "https"
}

func loopbackListen(listen string) bool {
	h, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

// urls 访问地址：设置了对外地址时排第一；监听所有地址时列出本机各网卡的 IPv4 地址与 localhost。
func (m *serviceManager) urlsLocked() []string {
	if m.listener == nil {
		return []string{}
	}
	var out []string
	if m.running.PublicURL != "" {
		out = append(out, m.running.PublicURL)
	}
	scheme := m.listener.Scheme
	host, port, _ := net.SplitHostPort(m.listener.Addr.String())
	add := func(h string) {
		hp := net.JoinHostPort(h, port)
		if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
			hp = h
			if strings.Contains(h, ":") {
				hp = "[" + h + "]"
			}
		}
		u := scheme + "://" + hp
		for _, x := range out {
			if x == u {
				return
			}
		}
		out = append(out, u)
	}
	if m.running.TLSMode == "acme" {
		for _, d := range m.running.ACMEDomains {
			add(d)
		}
		return out
	}
	a, err := netip.ParseAddr(host)
	if err == nil && a.IsUnspecified() {
		var ips []string
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, ad := range addrs {
				if pn, ok := ad.(*net.IPNet); ok {
					if ip, ok := netip.AddrFromSlice(pn.IP); ok {
						ip = ip.Unmap()
						if ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
							ips = append(ips, ip.String())
						}
					}
				}
			}
		}
		sort.Strings(ips)
		for _, ip := range ips {
			add(ip)
		}
		add("localhost")
		return out
	}
	if err == nil && a.IsLoopback() {
		add("localhost")
		return out
	}
	add(host)
	return out
}

func (m *serviceManager) adminExists() bool {
	var n int
	_ = m.k.app.Store.GetW(context.Background(), &n, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active' AND local_owner = 0`)
	return n > 0
}

// state 是 service.get 的返回与 service.state 事件的内容。
func (m *serviceManager) state() map[string]any {
	admin := m.adminExists()
	lang := m.k.c.effectiveLang()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.set
	out := map[string]any{"enabled": s.Enabled, "running": m.listener != nil, "listen": s.Listen, "public_url": s.PublicURL,
		"tls_mode": s.TLSMode, "tls_cert": s.TLSCert, "tls_key": s.TLSKey, "acme_domains": s.ACMEDomains, "acme_email": s.ACMEEmail,
		"urls": m.urlsLocked(), "admin_exists": admin, "restart_required": s.PublicURL != m.startPub}
	if m.listener != nil {
		out["address"] = m.listener.Addr.String()
		out["scheme"] = m.listener.Scheme
	}
	if m.err != nil {
		out["error"] = m.err.In(lang)
	}
	if m.warning != "" {
		out["warning"] = m.warning
	}
	return out
}

// service.get {} → 状态
func (c *Core) mServiceGet(ctx context.Context, p json.RawMessage) (any, error) {
	k, err := c.kernelReady(ctx, true)
	if err != nil {
		return nil, err
	}
	return k.svc.state(), nil
}

var hostLabel = func(s string) bool {
	if len(s) == 0 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func validDomain(d string) bool {
	parts := strings.Split(d, ".")
	if len(parts) < 2 || len(d) > 253 {
		return false
	}
	for _, p := range parts {
		if !hostLabel(p) {
			return false
		}
	}
	return true
}

// service.set {enabled, listen?, public_url?, tls_mode?, tls_cert?, tls_key?, acme_domains?, acme_email?} → 状态。
// 打开失败（端口被占用、证书加载失败等）时恢复原来的监听并返回错误，设置不变。
func (c *Core) mServiceSet(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Enabled     *bool     `json:"enabled"`
		Listen      *string   `json:"listen"`
		PublicURL   *string   `json:"public_url"`
		TLSMode     *string   `json:"tls_mode"`
		TLSCert     *string   `json:"tls_cert"`
		TLSKey      *string   `json:"tls_key"`
		ACMEDomains *[]string `json:"acme_domains"`
		ACMEEmail   *string   `json:"acme_email"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	k, err := c.kernelReady(ctx, true)
	if err != nil {
		return nil, err
	}
	m := k.svc
	m.mu.Lock()
	next := m.set
	m.mu.Unlock()
	if in.Enabled != nil {
		next.Enabled = *in.Enabled
	}
	if in.Listen != nil {
		next.Listen = strings.TrimSpace(*in.Listen)
	}
	if in.PublicURL != nil {
		next.PublicURL = strings.TrimRight(strings.TrimSpace(*in.PublicURL), "/")
	}
	if in.TLSMode != nil {
		next.TLSMode = strings.ToLower(strings.TrimSpace(*in.TLSMode))
	}
	if in.TLSCert != nil {
		next.TLSCert = strings.TrimSpace(*in.TLSCert)
	}
	if in.TLSKey != nil {
		next.TLSKey = strings.TrimSpace(*in.TLSKey)
	}
	if in.ACMEDomains != nil {
		next.ACMEDomains = nil
		for _, d := range *in.ACMEDomains {
			if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
				next.ACMEDomains = append(next.ACMEDomains, d)
			}
		}
	}
	if in.ACMEEmail != nil {
		next.ACMEEmail = strings.TrimSpace(*in.ACMEEmail)
	}
	next.normalize()
	if err := validateService(next); err != nil {
		return nil, err
	}
	m.mu.Lock()
	prev := m.set
	wasRunning := m.listener != nil
	prevRunning := m.running
	if wasRunning {
		m.stopLocked(!next.Enabled)
	} else if !next.Enabled && prev.Enabled {
		m.stopLocked(true)
	}
	if next.Enabled {
		if err := m.startLocked(next); err != nil {
			if wasRunning {
				if rerr := m.startLocked(prevRunning); rerr != nil {
					m.err = ptrT(Tf("恢复原来的监听失败：%v", rerr))
				}
			}
			m.mu.Unlock()
			c.emit("service.state", m.state())
			return nil, Errf(CodeBadRequest, "打开对外服务失败：%v", err)
		}
	} else {
		m.err, m.warning = nil, ""
	}
	m.set = next
	m.mu.Unlock()
	if err := k.app.Settings.SetJSON(ctx, serviceKey, next); err != nil {
		return nil, err
	}
	if prev.Enabled != next.Enabled || prev.Listen != next.Listen || prev.TLSMode != next.TLSMode {
		k.app.Audit.Record(audit.Entry{UserID: k.app.LocalOwnerID(), Action: "service.settings", IP: web.LocalIP, Source: audit.SrcUI, OK: true},
			map[string]any{"enabled": next.Enabled, "listen": next.Listen, "tls_mode": next.TLSMode, "public_url": next.PublicURL})
	}
	st := m.state()
	c.emit("service.state", st)
	return st, nil
}

func validateService(s serviceSettings) error {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return badRequest("监听地址应为 地址:端口，例如 0.0.0.0:7700")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return badRequest("端口不正确")
	}
	if host != "" && host != "localhost" {
		if _, err := netip.ParseAddr(host); err != nil {
			return badRequest("监听地址只能是 IP 地址（0.0.0.0 表示所有网卡）")
		}
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			return badRequest("对外地址应为 https://域名[:端口]")
		}
	}
	switch s.TLSMode {
	case "off":
	case "manual":
		if s.TLSCert == "" || s.TLSKey == "" {
			return badRequest("手动证书需要证书文件与私钥文件")
		}
		if !filepath.IsAbs(s.TLSCert) || !filepath.IsAbs(s.TLSKey) {
			return badRequest("证书与私钥文件要用绝对路径")
		}
	case "acme":
		if len(s.ACMEDomains) == 0 {
			return badRequest("自动证书需要至少一个域名")
		}
		for _, d := range s.ACMEDomains {
			if !validDomain(d) {
				return badRequest("域名不正确：%s", d)
			}
		}
		if s.ACMEEmail != "" && !strings.Contains(s.ACMEEmail, "@") {
			return badRequest("邮箱格式不正确")
		}
	default:
		return badRequest("tls_mode 只能是 off、manual、acme")
	}
	return nil
}

// service.create_admin {username, password, email?} → {user, state}：打开对外服务前，除本机所有者外还没有可经网络登录的
// 实例管理员时建一个（口令按服务端策略校验；首次网页登录时按 spec §5.1 强制绑定两步验证）。已有时拒绝，改到「设置 → 用户」里管理。
func (c *Core) mServiceCreateAdmin(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	k, err := c.kernelReady(ctx, true)
	if err != nil {
		return nil, err
	}
	if k.svc.adminExists() {
		e := Errf("conflict", "已经有可以经网络登录的实例管理员，请在「设置 → 用户」里管理")
		e.Status = 409
		return nil, e
	}
	username := accounts.NormalizeUsername(in.Username)
	if err := auth.CheckPasswordPolicy(in.Password, username); err != nil {
		return nil, errT(CodeBadRequest, accountErrT(err))
	}
	email := strings.TrimSpace(in.Email)
	if email != "" && (!strings.Contains(email, "@") || len(email) > 200) {
		return nil, badRequest("邮箱格式不正确")
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	u := &accounts.User{Username: username, Email: email, Role: accounts.RoleAdmin, PasswordHash: hash}
	if err := k.app.Accounts.CreateUser(ctx, u); err != nil {
		return nil, errT(CodeBadRequest, accountErrT(err))
	}
	k.app.Audit.Record(audit.Entry{UserID: k.app.LocalOwnerID(), Action: "user.create", Target: u.Username, IP: web.LocalIP, Source: audit.SrcUI, OK: true},
		map[string]any{"role": u.Role, "from": "desktop.service"})
	st := k.svc.state()
	c.emit("service.state", st)
	return map[string]any{"user": map[string]any{"id": u.ID, "username": u.Username, "email": u.Email, "role": u.Role}, "state": st}, nil
}

var errServiceNotRunning = errors.New("对外服务没有打开")

// serviceBaseURL 对外服务的第一个访问地址（测试与自测用）。
func (m *serviceManager) baseURL() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listener == nil {
		return "", errServiceNotRunning
	}
	_, port, _ := net.SplitHostPort(m.listener.Addr.String())
	return fmt.Sprintf("%s://127.0.0.1:%s", m.listener.Scheme, port), nil
}

// 内核账号校验的几种说明（中文，见 auth.CheckPasswordPolicy、accounts.CreateUser）：换成可本地化的文字，界面是英文时给出英文；
// 不认识的原样。
var rePasswordMin = regexp.MustCompile(`^口令至少 (\d+) 位$`)

func accountErrT(err error) T {
	s := err.Error()
	if m := rePasswordMin.FindStringSubmatch(s); m != nil {
		return Tf("口令至少 %s 位", m[1])
	}
	for _, t := range []T{Tf("口令太长"), Tf("口令不能与用户名过于相似"), Tf("这是常见的弱口令，请换一个"), Tf("口令不能全是同一个字符"),
		Tf("口令至少要包含字母、数字、符号中的两类（或不少于 16 位）"), Tf("用户名只能是 3–32 位小写字母、数字、下划线、点、减号"), Tf("用户名已存在")} {
		if t.format == s {
			return t
		}
	}
	return plainT(s)
}
