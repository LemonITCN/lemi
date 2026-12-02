package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/version"
	"github.com/coder/websocket"
)

// 远程 Lemi 服务器（docs/desktop.md §3、§4.4、§4.6、§6）：模拟浏览器（Cookie、X-Lemi-CSRF、Origin），
// 每台服务器一个 Cookie 罐与一条 WebSocket，断线 1、2、4 … 最长 30 秒退避重连。

// 服务器状态。
const (
	stateConnecting = "connecting"
	stateConnected  = "connected"
	stateAuth       = "auth_required"
	stateOffline    = "offline"
	stateError      = "error"
)

// 登录阶段（servers.login 等的 stage，以及 auth_required 状态下 Server.stage 的值）。
const (
	stageNone       = ""
	stageTOTP       = "totp"       // 输入两步验证码或恢复码
	stageTOTPSetup  = "totp_setup" // 必须先绑定两步验证
	stageMustChange = "must_change_password"
	stageDone       = "done"
)

const sessionCookie = "lemi_session"

type remote struct {
	c       *Core
	id      string
	origin  string // scheme://host[:port]，不带路径
	host    string // 证书校验用的主机名
	jar     *cookiejar.Jar
	tr      *http.Transport
	client  *http.Client
	probe   bool       // 只用于探测（servers.add / servers.trust），不发事件
	loginMu sync.Mutex // 登录流程的各步串行

	mu       sync.Mutex
	cfg      serverConfig
	csrf     string
	state    string
	stage    string
	errMsg   string
	errCode  string
	errExtra any
	version  string
	user     json.RawMessage
	boot     json.RawMessage
	connID   string // WebSocket hello 给的连接 ID（X-Lemi-Conn：智能体的工作区工具优先发到这个连接）
	ws       *websocket.Conn
	wake     chan struct{}
	cancel   context.CancelFunc
	done     chan struct{}
}

// normalizeServerURL 服务器地址只能是 http(s)://主机[:端口]，没有路径、查询、用户信息；默认端口去掉。
func normalizeServerURL(raw string) (origin, host string, err error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, perr := url.Parse(raw)
	if perr != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", badRequest("服务器地址应为 https://主机[:端口]（不带路径）")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", badRequest("服务器地址只支持 http:// 与 https://")
	}
	host = strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
			return "", "", badRequest("端口不正确")
		}
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	hp := host
	if strings.Contains(host, ":") {
		hp = "[" + host + "]"
	}
	if port != "" {
		hp += ":" + port
	}
	return scheme + "://" + hp, host, nil
}

// insecureHost 明文 HTTP 且不是本机或内网地址（界面据此显示警告）。
func insecureHost(origin, host string) bool {
	if !strings.HasPrefix(origin, "http://") {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return !(a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast())
	}
	return !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".lan")
}

func newRemote(c *Core, cfg serverConfig, pin func() string, probe bool) (*remote, error) {
	origin, host, err := normalizeServerURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	cfg.URL = origin
	jar, _ := cookiejar.New(nil)
	r := &remote{c: c, id: cfg.ID, origin: origin, host: host, jar: jar, cfg: cfg, probe: probe, state: stateConnecting, wake: make(chan struct{}, 1)}
	if pin == nil {
		pin = func() string {
			if c.secrets == nil {
				return ""
			}
			return c.secrets.pin(origin)
		}
	}
	r.tr = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tlsConfig(host, pin),
		TLSHandshakeTimeout:   15 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   8,
		ExpectContinueTimeout: time.Second,
	}
	r.client = &http.Client{Transport: r.tr, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if !probe && c.secrets != nil {
		if tok := c.secrets.session(cfg.ID); tok != "" {
			r.setSessionCookie(tok)
		}
	}
	return r, nil
}

func (r *remote) originURL() *url.URL {
	u, _ := url.Parse(r.origin + "/")
	return u
}

func (r *remote) setSessionCookie(tok string) {
	r.jar.SetCookies(r.originURL(), []*http.Cookie{{Name: sessionCookie, Value: tok, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(r.origin, "https://")}})
}

func (r *remote) sessionToken() string {
	for _, ck := range r.jar.Cookies(r.originURL()) {
		if ck.Name == sessionCookie {
			return ck.Value
		}
	}
	return ""
}

// clearSession 丢掉本地的会话（Cookie、CSRF、已存的令牌）。
func (r *remote) clearSession() {
	r.jar.SetCookies(r.originURL(), []*http.Cookie{{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1}})
	r.mu.Lock()
	r.csrf, r.user = "", nil
	r.mu.Unlock()
	if !r.probe {
		_ = r.c.secrets.setSession(r.id, "")
	}
}

func (c *Core) userAgent() string {
	c.envMu.Lock()
	osv := c.osVersion
	c.envMu.Unlock()
	if osv == "" {
		osv = runtime.GOOS + "/" + runtime.GOARCH
	}
	return "Lemi-Desktop/" + version.Version + " (" + osv + ")"
}

func (r *remote) endpoint() *endpoint {
	return &endpoint{id: r.id, base: r.origin, client: r.client, remote: r, decorate: func(req *http.Request) {
		req.Header.Set("Origin", r.origin)
		req.Header.Set("User-Agent", r.c.userAgent())
		req.Header.Set("X-Requested-With", "lemi")
		r.mu.Lock()
		csrf, conn := r.csrf, r.connID
		r.mu.Unlock()
		if req.Method != http.MethodGet && req.Method != http.MethodHead && csrf != "" {
			req.Header.Set("X-Lemi-CSRF", csrf)
		}
		if conn != "" {
			req.Header.Set("X-Lemi-Conn", conn)
		}
	}}
}

// ---------- 状态 ----------

// setState 改状态并在变化时发 server.state。
func (r *remote) setState(state, stage, code, msg string, extra any) {
	r.mu.Lock()
	changed := r.state != state || r.stage != stage || r.errCode != code || r.errMsg != msg
	r.state, r.stage, r.errCode, r.errMsg, r.errExtra = state, stage, code, msg, extra
	user := r.user
	r.mu.Unlock()
	if !changed || r.probe {
		return
	}
	ev := map[string]any{"server": r.id, "state": state, "stage": stage, "error": msg}
	if code != "" {
		ev["error_code"] = code
	}
	if extra != nil {
		ev["error_extra"] = extra
	}
	if len(user) > 0 && string(user) != "null" && state == stateConnected {
		ev["user"] = userBrief(user)
	}
	r.c.emit("server.state", ev)
}

func (r *remote) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// authLost 会话失效（401）：丢掉本地会话，状态改为 auth_required，断开实时通道，等用户重新登录。
func (r *remote) authLost(msg string) {
	r.clearSession()
	r.setState(stateAuth, stageNone, "", msg, nil)
	r.closeWS()
}

// needStage 会话还在但需要先完成某一步（必须改口令 / 绑定两步验证）。
func (r *remote) needStage(stage string) {
	r.setState(stateAuth, stage, "", "", nil)
}

// tlsFailed 证书不受信或变了：状态改为 error，断开，等用户确认（servers.trust）。
func (r *remote) tlsFailed(tu *TLSUntrustedError) {
	e := tu.rpcError()
	r.setState(stateError, stageNone, CodeTLSUntrusted, e.Message, e.Extra)
	r.closeWS()
}

func (r *remote) closeWS() {
	r.mu.Lock()
	ws := r.ws
	r.mu.Unlock()
	if ws != nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
}

// userBrief Server.user：{id, username, display_name, is_admin}。
func userBrief(raw json.RawMessage) map[string]any {
	var u struct {
		ID          string `json:"id"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
		MustChange  bool   `json:"must_change_password"`
		LocalOwner  bool   `json:"local_owner"`
	}
	if json.Unmarshal(raw, &u) != nil || u.ID == "" {
		return nil
	}
	return map[string]any{"id": u.ID, "username": u.Username, "display_name": u.DisplayName, "is_admin": u.Role == "admin"}
}

// view 是 servers.list 里的 Server 对象。
func (r *remote) view() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := map[string]any{"id": r.id, "kind": "remote", "name": r.cfg.Name, "url": r.origin, "color": r.cfg.Color,
		"state": r.state, "stage": r.stage, "error": r.errMsg, "version": r.version, "user": nil, "username": r.cfg.Username,
		"bootstrap": nil, "insecure": insecureHost(r.origin, r.host)}
	if r.errCode != "" {
		v["error_code"] = r.errCode
	}
	if r.errExtra != nil {
		v["error_extra"] = r.errExtra
	}
	if len(r.user) > 0 && string(r.user) != "null" {
		v["user"] = userBrief(r.user)
	}
	if len(r.boot) > 0 {
		v["bootstrap"] = r.boot
	}
	return v
}

// ---------- 版本 ----------

// parseVersion 取 x.y.z（忽略前缀 v 与 -dev 等后缀）。
func parseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+ "); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// versionOK 服务器版本不低于 MinServerVersion（解析不了的版本号按可以连接处理，界面遇到不认识的字段忽略）。
func versionOK(v string) bool {
	got, ok := parseVersion(v)
	if !ok {
		return true
	}
	want, _ := parseVersion(MinServerVersion)
	for i := 0; i < 3; i++ {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

// ---------- bootstrap ----------

type bootInfo struct {
	Version string          `json:"version"`
	User    json.RawMessage `json:"user"`
	Stage   string          `json:"stage"`
	CSRF    string          `json:"csrf"`
}

// applyBoot 解析 /api/v1/bootstrap（或登录、两步验证等接口返回的同样内容），记下 CSRF、用户、版本，返回登录阶段。
func (r *remote) applyBoot(data []byte) (string, error) {
	var b bootInfo
	if err := json.Unmarshal(data, &b); err != nil || b.Version == "" {
		return "", badRequest("这个地址不是 Lemi 服务器")
	}
	if !versionOK(b.Version) {
		return "", &Error{Code: CodeVersionUnsupported, Message: "服务器版本 " + b.Version + " 太旧，客户端需要 " + MinServerVersion + " 或更新，请先升级服务器",
			Extra: map[string]any{"version": b.Version, "min_version": MinServerVersion}}
	}
	stage := stageNone
	user := b.User
	if len(bytes.TrimSpace(user)) == 0 || string(bytes.TrimSpace(user)) == "null" {
		user = nil
	} else {
		switch b.Stage {
		case "mfa":
			stage = stageTOTP
		case "totp_setup":
			stage = stageTOTPSetup
		case "done":
			stage = stageDone
			var u struct {
				MustChange bool `json:"must_change_password"`
			}
			if json.Unmarshal(user, &u) == nil && u.MustChange {
				stage = stageMustChange
			}
		}
	}
	// 去掉 recovery_codes 之类一次性字段后再存成 bootstrap（Server.bootstrap 给界面看）
	var m map[string]json.RawMessage
	_ = json.Unmarshal(data, &m)
	delete(m, "recovery_codes")
	delete(m, "csrf")
	clean, _ := json.Marshal(m)
	r.mu.Lock()
	r.version, r.csrf, r.user, r.boot = b.Version, b.CSRF, user, clean
	r.mu.Unlock()
	return stage, nil
}

// loginDone 登录完成（或只差改口令）：保存会话令牌，叫醒连接循环建实时通道。
func (r *remote) loginDone(stage string) {
	if tok := r.sessionToken(); tok != "" {
		if err := r.c.secrets.setSession(r.id, tok); err != nil {
			r.c.log.Warn("保存远程会话失败", "server", r.id, "err", err)
		}
	}
	if stage == stageDone {
		r.setState(stateConnecting, stageNone, "", "", nil)
	} else {
		r.setState(stateAuth, stage, "", "", nil)
	}
	r.wakeUp()
}

// ---------- 连接循环 ----------

func (r *remote) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.cancel, r.done = cancel, make(chan struct{})
	r.mu.Unlock()
	go r.run(ctx)
}

func (r *remote) stop() {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	r.closeWS()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	r.tr.CloseIdleConnections()
}

var errWSAuth = errors.New("实时通道需要登录")

// run 连接循环：取 bootstrap → 已登录则建 WebSocket 并保持；断开后退避重连；需要登录、证书不受信、版本太旧时等用户操作（wake）。
func (r *remote) run(ctx context.Context) {
	defer close(r.done)
	backoff := time.Second
	wsRejected := 0
	for ctx.Err() == nil {
		stage, err := r.refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		var re *Error
		switch {
		case err != nil && errors.As(err, &re) && (re.Code == CodeTLSUntrusted || re.Code == CodeVersionUnsupported || re.Code == CodeBadRequest):
			if re.Code != CodeTLSUntrusted { // 证书问题 tlsFailed 已经设好状态
				r.setState(stateError, stageNone, re.Code, re.Message, re.Extra)
			}
			r.waitWake(ctx, 0)
			continue
		case err != nil:
			r.setState(stateOffline, stageNone, CodeServerOffline, err.Error(), nil)
			r.waitWake(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		case stage != stageDone:
			if stage == stageNone {
				// 服务器上没有这个会话了（过期、被踢、服务器换了数据）：丢掉本地令牌
				r.clearSession()
			}
			r.setState(stateAuth, stage, "", "", nil)
			r.waitWake(ctx, 0)
			continue
		}
		connected, err := r.connectWS(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff, wsRejected = time.Second, 0
		}
		switch {
		case errors.Is(err, errWSAuth):
			wsRejected++
			if wsRejected < 2 {
				continue // 马上重新取 bootstrap：多半是会话失效了
			}
			// 会话有效但实时通道一直被拒绝（例如反向代理改写了 Host，来源校验不通过）：退避重试，不空转
			r.setState(stateOffline, stageNone, CodeServerOffline, "实时通道被服务器拒绝（请检查反向代理是否保留了 Host 与 Origin）", nil)
			r.waitWake(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		case err != nil:
			var tu *TLSUntrustedError
			if errors.As(err, &tu) {
				r.tlsFailed(tu)
				r.waitWake(ctx, 0)
				continue
			}
		}
		r.mu.Lock()
		st := r.state
		r.mu.Unlock()
		if st == stateAuth || st == stateError {
			r.waitWake(ctx, 0)
			continue
		}
		msg := "实时通道已断开，正在重连"
		if err != nil {
			msg = "实时通道已断开：" + shortNetErr(err)
		}
		r.setState(stateOffline, stageNone, CodeServerOffline, msg, nil)
		r.waitWake(ctx, backoff)
		backoff = min(backoff*2, 30*time.Second)
	}
}

// waitWake 等 d（0 表示一直等）或被叫醒或 ctx 结束。
func (r *remote) waitWake(ctx context.Context, d time.Duration) {
	var timer <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-ctx.Done():
	case <-r.wake:
	case <-timer:
	}
}

// refresh 取 /api/v1/bootstrap，返回登录阶段。
func (r *remote) refresh(ctx context.Context) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := r.c.doJSON(rctx, r.endpoint(), http.MethodGet, "/api/v1/bootstrap", nil, nil, true)
	if err != nil {
		return "", err
	}
	return r.applyBoot(data)
}

// connectWS 建立实时通道并一直读，直到断开。connected 表示这次曾经连上过。
func (r *remote) connectWS(ctx context.Context) (connected bool, err error) {
	wsURL := "ws" + strings.TrimPrefix(r.origin, "http") + "/api/v1/ws"
	hdr := http.Header{}
	hdr.Set("Origin", r.origin)
	hdr.Set("User-Agent", r.c.userAgent())
	hdr.Set("X-Requested-With", "lemi")
	dctx, dcancel := context.WithTimeout(ctx, 20*time.Second)
	conn, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{HTTPClient: r.client, HTTPHeader: hdr})
	dcancel()
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return false, errWSAuth
		}
		return false, err
	}
	conn.SetReadLimit(64 << 20)
	r.mu.Lock()
	r.ws = conn
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if r.ws == conn {
			r.ws, r.connID = nil, ""
		}
		r.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	r.mu.Lock()
	user := r.user
	r.mu.Unlock()
	r.setState(stateConnected, stageNone, "", "", nil)
	if len(user) > 0 {
		r.c.log.Info("已连上远程服务器", "server", r.id)
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var last sync.Mutex
	lastRecv := time.Now()
	// 应用层心跳：每 25 秒发一次 ping（服务端回 pong），70 秒收不到任何消息就断开重连
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
			}
			last.Lock()
			idle := time.Since(lastRecv)
			last.Unlock()
			if idle > 70*time.Second {
				_ = conn.Close(websocket.StatusGoingAway, "heartbeat timeout")
				return
			}
			wctx, wcancel := context.WithTimeout(rctx, 10*time.Second)
			_ = conn.Write(wctx, websocket.MessageText, []byte(`{"t":"ping"}`))
			wcancel()
		}
	}()
	first := true
	for {
		_, data, err := conn.Read(rctx)
		if err != nil {
			return true, err
		}
		last.Lock()
		lastRecv = time.Now()
		last.Unlock()
		var m struct {
			T string          `json:"t"`
			D json.RawMessage `json:"d"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.T {
		case "hello":
			var h struct {
				ConnID string `json:"conn_id"`
			}
			_ = json.Unmarshal(m.D, &h)
			r.mu.Lock()
			r.connID = h.ConnID
			r.mu.Unlock()
			if first {
				first = false
				r.c.resumeWatches(r.id)
			}
		case "pong":
		default:
			r.c.forwardEvent(r.id, m.T, m.D)
		}
	}
}

// sendWS 经实时通道发一条消息（client_result、presence）。
func (r *remote) sendWS(ctx context.Context, t string, d any) error {
	r.mu.Lock()
	ws := r.ws
	r.mu.Unlock()
	if ws == nil {
		return Errf(CodeServerOffline, "实时通道没有连上")
	}
	b, err := json.Marshal(map[string]any{"t": t, "d": d})
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := ws.Write(wctx, websocket.MessageText, b); err != nil {
		return Errf(CodeServerOffline, "发送失败：%v", err)
	}
	return nil
}
