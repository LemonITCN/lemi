package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// 服务器管理（docs/desktop.md §3、§4.4、§6）。

func (c *Core) remote(id string) *remote {
	c.srvMu.Lock()
	defer c.srvMu.Unlock()
	return c.remotes[id]
}

// startRemotes 本机内核启动后为每台远程服务器起连接循环（会话令牌在 secrets.db 里时自动恢复登录）。
func (c *Core) startRemotes() {
	for _, cfg := range c.client.servers() {
		if c.remote(cfg.ID) != nil {
			continue
		}
		r, err := newRemote(c, cfg, nil, false)
		if err != nil {
			c.log.Warn("服务器地址不正确，已跳过", "server", cfg.ID, "err", err)
			continue
		}
		c.srvMu.Lock()
		c.remotes[cfg.ID] = r
		c.srvMu.Unlock()
		r.start()
	}
}

// 本机的 Server.seq：本机不发 server.state，状态只在内核启动结束时变一次（connecting → connected / error）。
const (
	localSeqStarting = 1
	localSeqReady    = 2
)

// localView 本机的 Server 对象。
func (c *Core) localView(ctx context.Context) map[string]any {
	v := map[string]any{"id": LocalID, "kind": "local", "name": c.text("server.local", "本机"), "url": "", "color": "",
		"seq": localSeqReady, "state": stateConnected, "stage": "", "error": "", "version": version.Version, "user": nil, "bootstrap": nil, "service": nil}
	select {
	case <-c.ready:
		if c.readyErr != nil {
			v["state"], v["error"], v["error_code"] = stateError, text(c.readyErr, c.effectiveLang()), CodeCoreNotReady
			return v
		}
	default:
		v["seq"], v["state"] = localSeqStarting, stateConnecting
		return v
	}
	k := c.kernel
	if data, err := c.doJSON(ctx, k.endpoint(), http.MethodGet, "/api/v1/bootstrap", nil, nil, false); err == nil {
		v["bootstrap"] = json.RawMessage(data)
		var b bootInfo
		if json.Unmarshal(data, &b) == nil {
			if u := userBrief(b.User); u != nil {
				v["user"] = u
			}
		}
	}
	v["service"] = k.svc.state()
	return v
}

// serverList 本机在前，远程服务器按用户排的顺序。
func (c *Core) serverList(ctx context.Context) []any {
	out := []any{c.localView(ctx)}
	for _, cfg := range c.client.servers() {
		if r := c.remote(cfg.ID); r != nil {
			out = append(out, r.view())
		}
	}
	return out
}

func (c *Core) hostname() string {
	if c.opts.Hostname != "" {
		return c.opts.Hostname
	}
	h, _ := os.Hostname()
	return strings.TrimSuffix(h, ".local")
}

func (c *Core) platform() string {
	if ui := c.uiName(); ui != "" {
		return ui
	}
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows", "linux":
		return runtime.GOOS
	}
	return ""
}

var colorRe = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

func cleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 64 {
		return "", badRequest("名称不超过 64 个字符")
	}
	return s, nil
}

// probeServer 探测一个地址是不是 Lemi 服务器（不带 Cookie）。pin 不为空时只认这个指纹。
func (c *Core) probeServer(ctx context.Context, rawURL string, pin string) (*remote, []byte, error) {
	probe, err := newRemote(c, serverConfig{URL: rawURL}, func() string {
		if pin != "" {
			return pin
		}
		return c.secrets.pin(mustOrigin(rawURL))
	}, true)
	if err != nil {
		return nil, nil, err
	}
	defer probe.tr.CloseIdleConnections()
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	data, err := c.doJSON(pctx, probe.endpoint(), http.MethodGet, "/api/v1/bootstrap", nil, nil, true)
	if err != nil {
		return probe, nil, err
	}
	if _, err := probe.applyBoot(data); err != nil {
		return probe, nil, err
	}
	return probe, data, nil
}

func mustOrigin(raw string) string {
	o, _, _ := normalizeServerURL(raw)
	return o
}

// servers.add {name, url} → {server}
func (c *Core) mServersAdd(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if _, err := c.kernelReady(ctx, true); err != nil {
		return nil, err
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	probe, _, err := c.probeServer(ctx, in.URL, "")
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = probe.host
	}
	cfg := serverConfig{ID: ids.New(), Name: name, URL: probe.origin, AddedAt: store.Now()}
	if err := c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) { return append(list, cfg), nil }); err != nil {
		return nil, err
	}
	r, err := newRemote(c, cfg, nil, false)
	if err != nil {
		return nil, err
	}
	r.state = stateAuth
	c.srvMu.Lock()
	c.remotes[cfg.ID] = r
	c.srvMu.Unlock()
	r.start()
	return map[string]any{"server": r.view()}, nil
}

// servers.trust {id?, url, fingerprint} → {server?}：确认服务器现在出示的证书就是这个指纹后固定它。
func (c *Core) mServersTrust(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID          string `json:"id"`
		URL         string `json:"url"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if _, err := c.kernelReady(ctx, true); err != nil {
		return nil, err
	}
	fp := strings.TrimSpace(in.Fingerprint)
	if !strings.HasPrefix(fp, "SHA256:") || len(fp) > 100 {
		return nil, badRequest("证书指纹应为 SHA256:… 形式")
	}
	var r *remote
	target := in.URL
	if in.ID != "" {
		if r = c.remote(in.ID); r == nil {
			return nil, Errf(CodeServerUnknown, "没有这台服务器")
		}
		if target != "" && mustOrigin(target) != r.origin {
			return nil, badRequest("url 与这台服务器的地址不一致")
		}
		target = r.origin
	}
	origin, _, err := normalizeServerURL(target)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(origin, "https://") {
		return nil, badRequest("只有 https 地址需要确认证书")
	}
	if _, _, err := c.probeServer(ctx, origin, fp); err != nil {
		return nil, err
	}
	if err := c.secrets.setPin(origin, fp); err != nil {
		return nil, err
	}
	c.log.Info("已固定服务器证书", "origin", origin)
	c.srvMu.Lock()
	var same []*remote
	for _, x := range c.remotes {
		if x.origin == origin {
			same = append(same, x)
		}
	}
	c.srvMu.Unlock()
	for _, x := range same {
		x.tr.CloseIdleConnections()
		x.change(func() bool { return x.state == stateError }, false, false, stateValue{state: stateConnecting})
		x.wakeUp()
	}
	if r != nil {
		return map[string]any{"server": r.view()}, nil
	}
	return map[string]any{}, nil
}

// servers.update {id, name?, url?, color?} → {server}；改地址会清除登录状态与受信指纹。
func (c *Core) mServersUpdate(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID    string  `json:"id"`
		Name  *string `json:"name"`
		URL   *string `json:"url"`
		Color *string `json:"color"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r := c.remote(in.ID)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()
	if in.Name != nil {
		n, err := cleanName(*in.Name)
		if err != nil {
			return nil, err
		}
		if n == "" {
			n = r.host
		}
		cfg.Name = n
	}
	if in.Color != nil {
		col := strings.TrimSpace(*in.Color)
		if col != "" && !colorRe.MatchString(col) {
			return nil, badRequest("颜色应为 #rrggbb")
		}
		cfg.Color = col
	}
	newOrigin := r.origin
	if in.URL != nil {
		o, _, err := normalizeServerURL(*in.URL)
		if err != nil {
			return nil, err
		}
		newOrigin = o
	}
	if newOrigin == r.origin {
		if err := c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) {
			for i := range list {
				if list[i].ID == cfg.ID {
					list[i] = cfg
				}
			}
			return list, nil
		}); err != nil {
			return nil, err
		}
		r.mu.Lock()
		r.cfg = cfg
		r.mu.Unlock()
		return map[string]any{"server": r.view()}, nil
	}
	// 换地址：先停掉旧连接（之后它不再改状态、不再发事件），注销旧地址上的会话，丢掉本地会话与旧地址的受信指纹，重新建连接
	r.stop()
	c.remoteLogout(r)
	r.clearSession()
	c.dropPinIfUnused(r.origin, r.id)
	cfg.URL = newOrigin
	if err := c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) {
		for i := range list {
			if list[i].ID == cfg.ID {
				list[i] = cfg
			}
		}
		return list, nil
	}); err != nil {
		return nil, err
	}
	nr, err := newRemote(c, cfg, nil, false)
	if err != nil {
		return nil, err
	}
	c.srvMu.Lock()
	c.remotes[cfg.ID] = nr
	c.srvMu.Unlock()
	c.invalidateServer(cfg.ID)
	// 新连接的初始状态也发一次 server.state（seq 比旧连接的都大），界面只看事件也能跟上
	nr.announce()
	nr.start()
	return map[string]any{"server": nr.view()}, nil
}

// remoteLogout 尽力注销远程会话（最多等 5 秒，失败不报错）。
func (c *Core) remoteLogout(r *remote) {
	if r.sessionToken() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/auth/logout", nil, nil, true); err != nil {
		c.log.Info("注销远程会话失败（已忽略）", "server", r.id, "err", err)
	}
}

// dropPinIfUnused 没有别的服务器用这个地址时删掉它的受信指纹。
func (c *Core) dropPinIfUnused(origin, exceptID string) {
	c.srvMu.Lock()
	used := false
	for id, x := range c.remotes {
		if id != exceptID && x.origin == origin {
			used = true
		}
	}
	c.srvMu.Unlock()
	if !used {
		_ = c.secrets.setPin(origin, "")
	}
}

// servers.remove {id} → {}：先注销远程会话。
func (c *Core) mServersRemove(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r := c.remote(in.ID)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	r.stop() // 先停掉连接循环：之后不再改状态、不再发事件
	c.remoteLogout(r)
	r.clearSession()
	c.srvMu.Lock()
	delete(c.remotes, in.ID)
	c.srvMu.Unlock()
	c.dropPinIfUnused(r.origin, in.ID)
	c.invalidateServer(in.ID)
	c.dropWatches(in.ID)
	if err := c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) {
		return slices.DeleteFunc(list, func(s serverConfig) bool { return s.ID == in.ID }), nil
	}); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// servers.reorder {ids} → {}：远程服务器的新顺序（本机永远在第一个，ids 里有 local 时忽略）。
func (c *Core) mServersReorder(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	order := slices.DeleteFunc(slices.Clone(in.IDs), func(s string) bool { return s == LocalID })
	return map[string]any{}, c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) {
		if len(order) != len(list) {
			return nil, badRequest("ids 应包含全部远程服务器")
		}
		byID := map[string]serverConfig{}
		for _, s := range list {
			byID[s.ID] = s
		}
		out := make([]serverConfig, 0, len(list))
		for _, id := range order {
			s, ok := byID[id]
			if !ok {
				return nil, badRequest("ids 里有不存在或重复的服务器")
			}
			out = append(out, s)
			delete(byID, id)
		}
		return out, nil
	})
}

// loginRemote 取登录流程用的远程服务器（本机免登录）。
func (c *Core) loginRemote(id string) (*remote, error) {
	if id == LocalID || id == "" {
		return nil, badRequest("本机不需要登录")
	}
	r := c.remote(id)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	return r, nil
}

// finishStage 登录流程每一步之后：完成（或只差改口令）就保存会话并建实时通道，否则停在这一步。
func (c *Core) finishStage(r *remote, stage string) {
	switch stage {
	case stageDone, stageMustChange:
		r.loginDone(stage)
	default:
		r.setState(stateAuth, stage, "", T{}, nil)
	}
}

// servers.login {id, username, password} → {stage}
func (c *Core) mServersLogin(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	// 重新登录：先作废实时通道（读协程不会因此改成 offline），丢掉旧会话
	r.closeWS()
	r.clearSession()
	body := map[string]any{"username": in.Username, "password": in.Password,
		"client": map[string]any{"kind": "desktop", "name": c.hostname(), "platform": c.platform(), "version": version.Version}}
	data, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/auth/login", nil, body, true)
	if err != nil {
		r.loginFailed()
		return nil, err
	}
	stage, err := r.applyBoot(data)
	if err != nil {
		r.loginFailed()
		return nil, err
	}
	if u := strings.TrimSpace(in.Username); u != "" {
		_ = c.client.updateServers(func(list []serverConfig) ([]serverConfig, error) {
			for i := range list {
				if list[i].ID == r.id {
					list[i].Username = u
				}
			}
			return list, nil
		})
		r.mu.Lock()
		r.cfg.Username = u
		r.mu.Unlock()
	}
	c.finishStage(r, stage)
	return map[string]any{"stage": stage}, nil
}

// servers.totp {id, code} → {stage}：两步验证码或恢复码。
func (c *Core) mServersTOTP(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	data, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/auth/mfa", nil, map[string]any{"code": strings.TrimSpace(in.Code)}, true)
	if err != nil {
		return nil, err
	}
	stage, err := r.applyBoot(data)
	if err != nil {
		return nil, err
	}
	c.finishStage(r, stage)
	return map[string]any{"stage": stage}, nil
}

// servers.totp_setup {id} → {secret, uri, qr}：首次登录必须绑定两步验证时生成密钥。
func (c *Core) mServersTOTPSetup(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	data, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/auth/totp/begin", nil, nil, true)
	if err != nil {
		return nil, err
	}
	var out struct {
		Secret string `json:"secret"`
		URI    string `json:"otpauth_uri"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.URI == "" {
		return nil, Errf(CodeInternal, "服务器返回的两步验证密钥不正确")
	}
	q, err := makeQR(out.URI)
	if err != nil {
		return nil, err
	}
	return map[string]any{"secret": out.Secret, "uri": out.URI, "qr": q}, nil
}

// servers.totp_confirm {id, code} → {recovery_codes, stage}
func (c *Core) mServersTOTPConfirm(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	data, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/auth/totp/confirm", nil, map[string]any{"code": strings.TrimSpace(in.Code)}, true)
	if err != nil {
		return nil, err
	}
	var rc struct {
		Codes []string `json:"recovery_codes"`
	}
	_ = json.Unmarshal(data, &rc)
	stage, err := r.applyBoot(data)
	if err != nil {
		return nil, err
	}
	c.finishStage(r, stage)
	if rc.Codes == nil {
		rc.Codes = []string{}
	}
	return map[string]any{"recovery_codes": rc.Codes, "stage": stage}, nil
}

// servers.change_password {id, old, new} → {stage}
func (c *Core) mServersChangePassword(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID  string `json:"id"`
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	if _, err := c.doJSON(ctx, r.endpoint(), http.MethodPost, "/api/v1/me/password", nil, map[string]any{"current": in.Old, "new": in.New}, true); err != nil {
		return nil, err
	}
	data, err := c.doJSON(ctx, r.endpoint(), http.MethodGet, "/api/v1/bootstrap", nil, nil, true)
	if err != nil {
		return nil, err
	}
	stage, err := r.applyBoot(data)
	if err != nil {
		return nil, err
	}
	c.finishStage(r, stage)
	return map[string]any{"stage": stage}, nil
}

// servers.logout {id} → {}：吊销远程会话并清除本地令牌。
func (c *Core) mServersLogout(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	r, err := c.loginRemote(in.ID)
	if err != nil {
		return nil, err
	}
	defer r.lockLogin()()
	// 先作废实时通道：读协程看到是主动断开，不会再改成 offline（否则它的事件可能晚于 auth_required 到达界面）
	r.closeWS()
	c.remoteLogout(r)
	r.clearSession()
	r.setState(stateAuth, stageNone, "", T{}, nil)
	c.invalidateServer(r.id)
	return map[string]any{}, nil
}

// servers.reconnect {id} → {}：立即重连（退避等待中也立刻开始）。
func (c *Core) mServersReconnect(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.ID == LocalID {
		return map[string]any{}, nil
	}
	r := c.remote(in.ID)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	r.tr.CloseIdleConnections()
	r.mu.Lock()
	connected := r.state == stateConnected
	r.mu.Unlock()
	if !connected {
		r.closeWS()
	}
	r.wakeUp()
	return map[string]any{}, nil
}

// servers.presence {id, visible, workspace} → {}：同网页版的 presence（智能体选择执行工作区工具的连接时，优先前台的）。
func (c *Core) mServersPresence(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		ID        string `json:"id"`
		Visible   bool   `json:"visible"`
		Workspace string `json:"workspace"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	d := map[string]any{"visible": in.Visible, "workspace": in.Workspace}
	if in.ID == LocalID || in.ID == "" {
		k, err := c.kernelReady(ctx, true)
		if err != nil {
			return nil, err
		}
		if cn := k.conn(); cn != nil {
			b, _ := json.Marshal(map[string]any{"t": "presence", "d": d})
			cn.Receive(b)
		}
		return map[string]any{}, nil
	}
	r := c.remote(in.ID)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	return map[string]any{}, r.sendWS(ctx, "presence", d)
}

// client_result {server, id, result?, error?} → {}：界面执行完 client_call 后回传。
func (c *Core) mClientResult(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string          `json:"server"`
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.ID == "" {
		return nil, badRequest("缺少 id")
	}
	d := map[string]any{"id": in.ID}
	if len(in.Result) > 0 && string(in.Result) != "null" {
		d["result"] = in.Result
	}
	if in.Error != "" {
		d["error"] = in.Error
	}
	if in.Server == LocalID || in.Server == "" {
		k, err := c.kernelReady(ctx, true)
		if err != nil {
			return nil, err
		}
		cn := k.conn()
		if cn == nil {
			return nil, Errf(CodeCoreNotReady, "本机实时连接不可用")
		}
		b, _ := json.Marshal(map[string]any{"t": "client_result", "d": d})
		cn.Receive(b)
		return map[string]any{}, nil
	}
	r := c.remote(in.Server)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	return map[string]any{}, r.sendWS(ctx, "client_result", d)
}
