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
	"reflect"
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
//
// 状态的并发规则（§4.4「事件与快照按 seq 取新」）：
//   - 改状态与发 server.state 在 stateMu 内一起完成：同一台服务器的事件按 seq 递增的顺序写出，最后一个事件就是当前状态。
//   - 状态有两个来源：连接循环（run，按它自己的观察：bootstrap、实时通道的建立与断开）与外部（登录流程、接口结果、用户操作）。
//     外部的决定优先：主动断开实时通道让「这一代」实时通道作废（wsGen），读协程看到后不改状态；外部干预（epoch）让连接循环
//     这一轮的观察作废；登录流程进行中（loginEnd）连接循环不改状态、不动会话。
//   - auth_required 与 error 状态下没有实时通道；停止（移除、改地址、核心退出）后不再改状态、不再发事件。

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
	loginMu sync.Mutex // 登录流程的各步串行（lockLogin）
	stateMu sync.Mutex // 改状态与发 server.state 一起完成（先于 mu 加锁）

	mu       sync.Mutex
	cfg      serverConfig
	csrf     string
	state    string
	stage    string
	errMsg   T // 状态说明：事件与快照里按界面语言渲染
	errCode  string
	errExtra any
	seq      int64 // 状态序号（Server.seq、server.state 的 seq）
	version  string
	user     json.RawMessage
	boot     json.RawMessage
	connID   string // WebSocket hello 给的连接 ID（X-Lemi-Conn：智能体的工作区工具优先发到这个连接）
	ws       *websocket.Conn
	wsGen    uint64        // 实时通道的代号：主动断开（detachWSLocked）时加一
	epoch    uint64        // 外部干预的次数（主动断开、外部改状态、登录流程的一步结束）：连接循环据此丢弃过期的观察
	loginEnd chan struct{} // 登录流程的一步进行中时不为空，这一步结束时关闭
	stopped  bool          // 已停止：不再改状态、不再发事件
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
	r := &remote{c: c, id: cfg.ID, origin: origin, host: host, jar: jar, cfg: cfg, probe: probe, state: stateConnecting,
		seq: c.nextStateSeq(), wake: make(chan struct{}, 1)}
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

// clearSessionLocked 丢掉内存里的会话（Cookie、CSRF、用户），调用方持有 mu；存着的令牌随后用 persistSession("") 删掉。
func (r *remote) clearSessionLocked() {
	r.jar.SetCookies(r.originURL(), []*http.Cookie{{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1}})
	r.csrf, r.user = "", nil
}

// persistSession 把会话令牌加密存进 secrets.db（空串表示删掉）。
func (r *remote) persistSession(tok string) {
	if r.probe || r.c.secrets == nil {
		return
	}
	if err := r.c.secrets.setSession(r.id, tok); err != nil {
		r.c.log.Warn("保存远程会话失败", "server", r.id, "err", err)
	}
}

// clearSession 丢掉本地的会话（Cookie、CSRF、已存的令牌）。
func (r *remote) clearSession() {
	r.mu.Lock()
	r.clearSessionLocked()
	r.mu.Unlock()
	r.persistSession("")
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

// stateValue 一个服务器状态（Server 的 state、stage、error、error_code、error_extra）。
type stateValue struct {
	state, stage, code string
	msg                T
	extra              any
}

// nextStateSeq 取下一个状态序号。核心这次运行内全局递增，同一台服务器（包括改地址后重建的连接）的 seq 因此只增不减。
func (c *Core) nextStateSeq() int64 { return c.stateSeq.Add(1) }

// putLocked 改状态（调用方持有 stateMu 与 mu）：有变化时取新的 seq，返回要发的 server.state（没有变化或已停止返回 nil）。
// 改成 auth_required 或 error 时同时作废并摘下实时通道（这两种状态下没有实时通道），返回要关闭的连接（调用方解锁后关闭）。
func (r *remote) putLocked(v stateValue) (map[string]any, *websocket.Conn) {
	if r.stopped {
		return nil, nil
	}
	var ws *websocket.Conn
	if v.state == stateAuth || v.state == stateError {
		ws = r.detachWSLocked()
	}
	if r.state == v.state && r.stage == v.stage && r.errCode == v.code && sameT(r.errMsg, v.msg) && reflect.DeepEqual(r.errExtra, v.extra) {
		return nil, ws
	}
	r.state, r.stage, r.errCode, r.errMsg, r.errExtra = v.state, v.stage, v.code, v.msg, v.extra
	r.seq = r.c.nextStateSeq()
	return r.stateEventLocked(), ws
}

// stateEventLocked 当前状态的 server.state 事件（调用方持有 mu）。
func (r *remote) stateEventLocked() map[string]any {
	lang := r.c.effectiveLang()
	ev := map[string]any{"server": r.id, "seq": r.seq, "state": r.state, "stage": r.stage, "error": r.errMsg.In(lang)}
	if r.errCode != "" {
		ev["error_code"] = r.errCode
	}
	if r.errExtra != nil {
		ev["error_extra"] = localizeValue(r.errExtra, lang)
	}
	if r.state == stateConnected && len(r.user) > 0 && string(r.user) != "null" {
		ev["user"] = userBrief(r.user)
	}
	return ev
}

// publish 发 server.state（调用方持有 stateMu、不持有 mu；ev 为 nil 时不发）。
func (r *remote) publish(ev map[string]any) {
	if ev != nil && !r.probe {
		r.c.emit("server.state", ev)
	}
}

// change 外部改状态（登录流程、接口结果、用户操作）。cond 不为空时先在锁内检查（持有 mu 时调用，返回 false 什么都不做）；
// detach 同时主动断开实时通道，clear 同时丢掉本地会话。改了状态或断开了实时通道都算外部干预，连接循环这一轮的观察随之作废。
// 返回 cond 是否通过。
func (r *remote) change(cond func() bool, detach, clear bool, v stateValue) bool {
	r.stateMu.Lock()
	r.mu.Lock()
	if cond != nil && !cond() {
		r.mu.Unlock()
		r.stateMu.Unlock()
		return false
	}
	var old *websocket.Conn
	if detach {
		old = r.detachWSLocked()
	}
	if clear {
		r.clearSessionLocked()
	}
	ev, ws := r.putLocked(v)
	if ev != nil {
		r.epoch++
	}
	r.mu.Unlock()
	if clear {
		r.persistSession("")
	}
	r.publish(ev)
	r.stateMu.Unlock()
	closeConn(old)
	closeConn(ws)
	return true
}

// setState 外部改状态，有变化时发 server.state。
func (r *remote) setState(state, stage, code string, msg T, extra any) {
	r.change(nil, false, false, stateValue{state, stage, code, msg, extra})
}

func (r *remote) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// currentSessionLocked tok（某个请求带的会话令牌）就是现在的会话，且没有登录流程在进行（调用方持有 mu）。
// 不是时这个请求的 401 / 403 属于旧会话，不能拿它丢掉刚登录的新会话。
func (r *remote) currentSessionLocked(tok string) bool {
	return r.loginEnd == nil && r.sessionToken() == tok
}

// authLost 会话失效（接口回 401）：丢掉本地会话，断开实时通道，状态改为 auth_required，等用户重新登录。tok 是那个请求带的会话令牌。
func (r *remote) authLost(msg, tok string) {
	r.change(func() bool { return r.currentSessionLocked(tok) }, true, true, stateValue{state: stateAuth, msg: plainT(msg)})
}

// needStage 会话还在但需要先完成某一步（必须改口令 / 绑定两步验证）：断开实时通道，状态改为 auth_required + stage。
func (r *remote) needStage(stage, tok string) {
	r.change(func() bool { return r.currentSessionLocked(tok) }, true, false, stateValue{state: stateAuth, stage: stage})
}

// tlsFailed 证书不受信或变了：断开实时通道，状态改为 error，等用户确认（servers.trust）。
func (r *remote) tlsFailed(tu *TLSUntrustedError) {
	e := tu.rpcError()
	r.change(nil, true, false, stateValue{stateError, stageNone, CodeTLSUntrusted, asT(e), e.Extra})
}

// loginFailed servers.login 没成功：本地会话已经丢掉了，状态改为需要登录（证书、版本问题照旧显示 error）。
func (r *remote) loginFailed() {
	r.change(func() bool { return r.state != stateError }, false, false, stateValue{state: stateAuth})
}

// detachWSLocked 作废当前这一代实时通道并摘下连接（调用方持有 mu），返回要关闭的连接。读协程看到代号变了就知道是主动断开，
// 不再改状态；拨号中的连接建好后同样会被丢掉。
func (r *remote) detachWSLocked() *websocket.Conn {
	r.wsGen++
	r.epoch++
	ws := r.ws
	r.ws, r.connID = nil, ""
	return ws
}

// closeWS 主动断开实时通道（重新登录、退出登录、重连）。之后由调用方改状态或叫醒连接循环。
func (r *remote) closeWS() {
	r.mu.Lock()
	ws := r.detachWSLocked()
	r.mu.Unlock()
	closeConn(ws)
}

func closeConn(ws *websocket.Conn) {
	if ws != nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
}

// lockLogin 登录流程（登录、两步验证、绑定两步验证、改口令、退出）的一步开始：各步串行；进行中连接循环不改状态、不动会话，
// 结束时连接循环在这期间的观察一律作废（免得拿过期的结果盖掉刚登录的会话）。返回结束函数。
func (r *remote) lockLogin() func() {
	r.loginMu.Lock()
	r.mu.Lock()
	r.loginEnd = make(chan struct{})
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		close(r.loginEnd)
		r.loginEnd = nil
		r.epoch++
		r.mu.Unlock()
		r.loginMu.Unlock()
	}
}

// announce 发一次当前状态（改地址后新连接的初始状态：此后这台服务器的事件都来自新连接）。
func (r *remote) announce() {
	r.stateMu.Lock()
	r.mu.Lock()
	ev := r.stateEventLocked()
	r.mu.Unlock()
	r.publish(ev)
	r.stateMu.Unlock()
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
	lang := r.c.effectiveLang()
	r.mu.Lock()
	defer r.mu.Unlock()
	v := map[string]any{"id": r.id, "kind": "remote", "name": r.cfg.Name, "url": r.origin, "color": r.cfg.Color,
		"seq": r.seq, "state": r.state, "stage": r.stage, "error": r.errMsg.In(lang), "version": r.version, "user": nil, "username": r.cfg.Username,
		"bootstrap": nil, "insecure": insecureHost(r.origin, r.host)}
	if r.errCode != "" {
		v["error_code"] = r.errCode
	}
	if r.errExtra != nil {
		v["error_extra"] = localizeValue(r.errExtra, lang)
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

// bootState 是解析好、还没有记到 remote 上的 bootstrap。
type bootState struct {
	stage   string
	version string
	csrf    string
	user    json.RawMessage
	clean   json.RawMessage // 去掉一次性字段后的完整内容（Server.bootstrap）
}

// parseBoot 解析 /api/v1/bootstrap（或登录、两步验证等接口返回的同样内容）并检查版本，不改 remote。
func parseBoot(data []byte) (*bootState, error) {
	var b bootInfo
	if err := json.Unmarshal(data, &b); err != nil || b.Version == "" {
		return nil, badRequest("这个地址不是 Lemi 服务器")
	}
	if !versionOK(b.Version) {
		e := Errf(CodeVersionUnsupported, "服务器版本 %s 太旧，客户端需要 %s 或更新，请先升级服务器", b.Version, MinServerVersion)
		e.Extra = map[string]any{"version": b.Version, "min_version": MinServerVersion}
		return nil, e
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
	return &bootState{stage: stage, version: b.Version, csrf: b.CSRF, user: user, clean: clean}, nil
}

// applyBootLocked 记下 CSRF、用户、版本与 bootstrap（调用方持有 mu）。
func (r *remote) applyBootLocked(b *bootState) {
	r.version, r.csrf, r.user, r.boot = b.version, b.csrf, b.user, b.clean
}

// applyBoot 解析并记下 bootstrap（登录流程、探测用），返回登录阶段。
func (r *remote) applyBoot(data []byte) (string, error) {
	b, err := parseBoot(data)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.applyBootLocked(b)
	r.mu.Unlock()
	return b.stage, nil
}

// loginDone 登录完成（或只差改口令）：保存会话令牌，叫醒连接循环建实时通道。实时通道还连着时（已登录时重新绑定两步验证、
// 改口令）保持已连接。令牌在 stateMu 内保存，与连接循环丢掉旧令牌的先后有保证。
func (r *remote) loginDone(stage string) {
	tok := r.sessionToken()
	r.stateMu.Lock()
	if tok != "" {
		r.persistSession(tok)
	}
	r.mu.Lock()
	var ev map[string]any
	var ws *websocket.Conn
	wake := true
	switch {
	case stage != stageDone:
		ev, ws = r.putLocked(stateValue{state: stateAuth, stage: stage})
	case r.state == stateConnected && r.ws != nil:
		wake = false
	default:
		ev, ws = r.putLocked(stateValue{state: stateConnecting})
	}
	if ev != nil {
		r.epoch++
	}
	r.mu.Unlock()
	r.publish(ev)
	r.stateMu.Unlock()
	closeConn(ws)
	if wake {
		r.wakeUp()
	}
}

// ---------- 连接循环 ----------

func (r *remote) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.cancel, r.done = cancel, make(chan struct{})
	r.mu.Unlock()
	go r.run(ctx)
}

// stop 停止连接循环并断开实时通道（移除、改地址、核心退出）。拿 stateMu 等进行中的改状态把事件发完：
// stop 返回后这台服务器不再改状态、不再发 server.state。
func (r *remote) stop() {
	r.stateMu.Lock()
	r.mu.Lock()
	r.stopped = true
	cancel, done := r.cancel, r.done
	ws := r.detachWSLocked()
	r.mu.Unlock()
	r.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	closeConn(ws)
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	r.tr.CloseIdleConnections()
}

var (
	errWSAuth       = errors.New("实时通道需要登录")
	errWSIntervened = errors.New("实时通道已被主动断开")
)

// loopMark 连接循环一轮开始时记下的外部干预次数与实时通道代号。
type loopMark struct{ epoch, ws uint64 }

// loopStart 开始新的一轮：清掉积压的叫醒（这一轮的观察覆盖了之前的请求），返回标记；登录流程进行中时同时返回它的结束通道。
func (r *remote) loopStart() (loopMark, chan struct{}) {
	select {
	case <-r.wake:
	default:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return loopMark{r.epoch, r.wsGen}, r.loginEnd
}

// observe 连接循环按这一轮的观察更新：从 mark 起有过外部干预、登录流程正在进行或已停止时什么都不做，返回 false。
// boot 不为空时记下 bootstrap；clear 丢掉本地会话；next 不为空时改状态（有变化时发 server.state）。
func (r *remote) observe(mark loopMark, boot *bootState, clear bool, next *stateValue) bool {
	r.stateMu.Lock()
	r.mu.Lock()
	if r.epoch != mark.epoch || r.loginEnd != nil || r.stopped {
		r.mu.Unlock()
		r.stateMu.Unlock()
		return false
	}
	if boot != nil {
		r.applyBootLocked(boot)
	}
	if clear {
		r.clearSessionLocked()
	}
	var ev map[string]any
	var ws *websocket.Conn
	if next != nil {
		ev, ws = r.putLocked(*next)
	}
	r.mu.Unlock()
	if clear {
		r.persistSession("")
	}
	r.publish(ev)
	r.stateMu.Unlock()
	closeConn(ws)
	return true
}

// afterIntervention 这一轮的观察作废了（外部干预过）：登录流程进行中就等它结束；需要登录或出错时等用户操作；
// 其他状态过一会儿重新看（被叫醒则立即）。
func (r *remote) afterIntervention(ctx context.Context) {
	r.mu.Lock()
	st, end := r.state, r.loginEnd
	r.mu.Unlock()
	switch {
	case end != nil:
		select {
		case <-ctx.Done():
		case <-end:
		}
	case st == stateAuth || st == stateError:
		r.waitWake(ctx, 0)
	default:
		r.waitWake(ctx, time.Second)
	}
}

// run 连接循环：取 bootstrap → 已登录则建 WebSocket 并保持；断开后退避重连；需要登录、证书不受信、版本太旧时等用户操作（wake）。
// 每一轮的观察只在这期间没有外部干预时生效（observe），否则按外部改成的状态决定下一步（afterIntervention）。
func (r *remote) run(ctx context.Context) {
	defer close(r.done)
	backoff := time.Second
	wsRejected := 0
	retry := func() {
		r.waitWake(ctx, backoff)
		backoff = min(backoff*2, 30*time.Second)
	}
	for ctx.Err() == nil {
		mark, loginEnd := r.loopStart()
		if loginEnd != nil {
			// 登录流程进行中：等这一步结束（结束时会改好状态，或者叫醒）
			select {
			case <-ctx.Done():
			case <-loginEnd:
			}
			continue
		}
		boot, err := r.fetchBoot(ctx)
		if ctx.Err() != nil {
			return
		}
		var re *Error
		switch {
		case err != nil && errors.As(err, &re) && re.Code == CodeTLSUntrusted:
			// 证书问题 tlsFailed 已经设好状态
			r.waitWake(ctx, 0)
			continue
		case err != nil && errors.As(err, &re) && (re.Code == CodeVersionUnsupported || re.Code == CodeBadRequest):
			if r.observe(mark, nil, false, &stateValue{stateError, stageNone, re.Code, asT(re), re.Extra}) {
				r.waitWake(ctx, 0)
			} else {
				r.afterIntervention(ctx)
			}
			continue
		case err != nil:
			if r.observe(mark, nil, false, &stateValue{state: stateOffline, code: CodeServerOffline, msg: asT(err)}) {
				retry()
			} else {
				r.afterIntervention(ctx)
			}
			continue
		case boot.stage != stageDone:
			// 阶段为空：服务器上没有这个会话了（过期、被踢、服务器换了数据），丢掉本地令牌
			if r.observe(mark, boot, boot.stage == stageNone, &stateValue{state: stateAuth, stage: boot.stage}) {
				r.waitWake(ctx, 0)
			} else {
				r.afterIntervention(ctx)
			}
			continue
		}
		if !r.observe(mark, boot, false, nil) {
			r.afterIntervention(ctx)
			continue
		}
		connected, err := r.connectWS(ctx, mark.ws)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff, wsRejected = time.Second, 0
		}
		var tu *TLSUntrustedError
		switch {
		case errors.Is(err, errWSIntervened):
			// 主动断开（退出登录、重新登录、会话失效、重连……）：状态由断开的一方决定
			r.afterIntervention(ctx)
		case errors.Is(err, errWSAuth):
			wsRejected++
			if wsRejected < 2 {
				continue // 马上重新取 bootstrap：多半是会话失效了
			}
			// 会话有效但实时通道一直被拒绝（例如反向代理改写了 Host，来源校验不通过）：退避重试，不空转
			if r.observe(mark, nil, false, &stateValue{state: stateOffline, code: CodeServerOffline, msg: Tf("实时通道被服务器拒绝（请检查反向代理是否保留了 Host 与 Origin）")}) {
				retry()
			} else {
				r.afterIntervention(ctx)
			}
		case errors.As(err, &tu):
			r.tlsFailed(tu)
			r.waitWake(ctx, 0)
		case !connected:
			// 拨号失败
			if r.observe(mark, nil, false, &stateValue{state: stateOffline, code: CodeServerOffline, msg: Tf("实时通道已断开：%v", shortNetErr(err))}) {
				retry()
			} else {
				r.afterIntervention(ctx)
			}
		default:
			// 连上以后意外断线：connectWS 已经改成 offline
			retry()
		}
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

// fetchBoot 取 /api/v1/bootstrap 并解析（不改 remote，由 observe 决定记不记下）。
func (r *remote) fetchBoot(ctx context.Context) (*bootState, error) {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := r.c.doJSON(rctx, r.endpoint(), http.MethodGet, "/api/v1/bootstrap", nil, nil, true)
	if err != nil {
		return nil, err
	}
	return parseBoot(data)
}

// connectWS 建立实时通道并一直读，直到断开。connected 表示这次曾经连上过。gen 是这一轮开始时实时通道的代号：期间被主动断开
// （代号变了）时丢掉连接、不改状态，返回 errWSIntervened；连上以后意外断线时改成 offline 并返回读到的错误。
func (r *remote) connectWS(ctx context.Context, gen uint64) (connected bool, err error) {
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
	// 拨号期间没有被主动断开才算连上；挂上连接与改状态一起完成
	r.stateMu.Lock()
	r.mu.Lock()
	if r.wsGen != gen || r.stopped {
		r.mu.Unlock()
		r.stateMu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return false, errWSIntervened
	}
	r.ws = conn
	ev, _ := r.putLocked(stateValue{state: stateConnected})
	hasUser := len(r.user) > 0
	r.mu.Unlock()
	r.publish(ev)
	r.stateMu.Unlock()
	defer func() {
		r.mu.Lock()
		if r.ws == conn {
			r.ws, r.connID = nil, ""
		}
		r.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	if hasUser {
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
			return true, r.wsEnded(conn, gen, err)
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
			current := r.ws == conn
			if current {
				r.connID = h.ConnID
			}
			r.mu.Unlock()
			if current && first {
				first = false
				r.c.resumeWatches(r.id)
			}
		case "pong":
		default:
			// 已被主动断开（例如刚退出登录）的通道上还没读完的消息不再转发
			if r.attached(conn) {
				r.c.forwardEvent(r.id, m.T, m.D)
			}
		}
	}
}

// attached conn 还是这台服务器当前的实时通道。
func (r *remote) attached(conn *websocket.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ws == conn
}

// wsEnded 实时通道断了：被主动断开的（代号变了、已停止，或者已经改成需要登录 / 出错）不改状态，返回 errWSIntervened；
// 意外断线（网络、服务端关闭、心跳超时）改成 offline，返回读到的错误。
func (r *remote) wsEnded(conn *websocket.Conn, gen uint64, err error) error {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	if r.wsGen != gen || r.stopped || r.state == stateAuth || r.state == stateError {
		r.mu.Unlock()
		return errWSIntervened
	}
	if r.ws == conn {
		r.ws, r.connID = nil, ""
	}
	ev, _ := r.putLocked(stateValue{state: stateOffline, code: CodeServerOffline, msg: Tf("实时通道已断开：%v", shortNetErr(err))})
	r.mu.Unlock()
	r.publish(ev)
	return err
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
