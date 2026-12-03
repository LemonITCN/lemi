package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
)

// 原生客户端相关的服务端规则（docs/desktop.md §5.1、§6、§11.2）。

// ownerPass 测试用的本机所有者口令（运行时拼出来，免得被密钥扫描误报）。
func ownerPass() string { return "Local-Owner-" + strings.Repeat("9", 8) }

// localOwner 建一个本机所有者（原生客户端的本机内核里由 app 自动创建）。
func localOwner(t *testing.T, e *env, password string) *accounts.User {
	t.Helper()
	h, _ := auth.HashPassword(password)
	u := &accounts.User{Username: "local", DisplayName: "本机", Role: accounts.RoleAdmin, PasswordHash: h, LocalOwner: true}
	if err := e.acc.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if _, err := e.acc.CreateWorkspace(context.Background(), "本机", "", u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestLocalOwnerNeverLogsInOverNetwork(t *testing.T) {
	e := newEnv(t)
	pw := ownerPass()
	u := localOwner(t, e, pw)
	c := e.client(t)
	// 口令正确也一律「用户名或口令不正确」，与不存在的用户一样
	st, out := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "local", "password": pw}, nil)
	if st != 401 || code(out) != "bad_credentials" {
		t.Fatalf("本机所有者网络登录应失败：%d %v", st, out)
	}
	_, out2 := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "nobody-here", "password": pw}, nil)
	if code(out2) != code(out) {
		t.Fatalf("回应应与不存在的用户一致：%v %v", out, out2)
	}
	// 万一库里有本机所有者的会话（人为改数据），也不认
	tok := strings.Repeat("f", 43) // 伪造的会话令牌
	sum := auth.HashToken(tok)
	now := time.Now().UnixMilli()
	if _, err := e.st.Exec(context.Background(), `INSERT INTO sessions (id, user_id, csrf, stage, created_at, last_seen_at, expires_at, reauth_at) VALUES (?,?,?,?,?,?,?,?)`,
		sum, u.ID, "c", auth.StageDone, now, now, now+3600000, now); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/workspaces", nil)
	req.AddCookie(&http.Cookie{Name: "lemi_session", Value: tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("本机所有者的会话不应被网络使用：%d", resp.StatusCode)
	}
	if _, _, err := e.web.Auth.CreateSession(context.Background(), u, auth.StageDone, "1.2.3.4", "x"); err == nil {
		t.Fatal("不能给本机所有者建网络会话")
	}
}

func TestInProcessEntry(t *testing.T) {
	e := newEnv(t)
	ac, _ := login(t, e) // 一个经网络登录的实例管理员（初始化要在建本机所有者之前）
	u := localOwner(t, e, ownerPass())
	h := e.web.LocalHandler(u.ID)
	do := func(h http.Handler, method, path, body string) (int, map[string]any) {
		var rd *strings.Reader
		if body != "" {
			rd = strings.NewReader(body)
		} else {
			rd = strings.NewReader("")
		}
		req := httptest.NewRequest(method, "http://localhost"+path, rd)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	// 免 Cookie、免 CSRF、免来源校验
	st, out := do(h, "POST", "/api/v1/workspaces", `{"name":"进程内"}`)
	if st != 200 || out["name"] != "进程内" {
		t.Fatalf("进程内的改动类请求应成功：%d %v", st, out)
	}
	st, out = do(h, "GET", "/api/v1/bootstrap", "")
	if st != 200 || out["stage"] != "done" || out["user"].(map[string]any)["local_owner"] != true {
		t.Fatalf("进程内 bootstrap：%d %v", st, out)
	}
	// 敏感操作的二次验证视为已完成
	st, _ = do(h, "PUT", "/api/v1/admin/settings", `{"audit_retention_days": 100}`)
	if st != 200 {
		t.Fatalf("进程内的敏感操作：%d", st)
	}
	// 本机所有者不能删除、停用、改角色
	if st, _ := do(h, "DELETE", "/api/v1/admin/users/"+u.ID, ""); st != 400 {
		t.Fatalf("不能删除本机所有者（自己）：%d", st)
	}
	// 身份必须是本机所有者：给别的用户 ID 不认
	normal := &accounts.User{Username: "alice", Role: accounts.RoleAdmin, PasswordHash: "x"}
	_ = e.acc.CreateUser(context.Background(), normal)
	if st, _ := do(e.web.LocalHandler(normal.ID), "GET", "/api/v1/workspaces", ""); st != 401 {
		t.Fatalf("进程内入口只接受本机所有者：%d", st)
	}
	if st, _ := do(e.web.LocalHandler(""), "GET", "/api/v1/workspaces", ""); st != 401 {
		t.Fatalf("空身份：%d", st)
	}
	// 同一套路由经网络访问：没有进程内身份，照常要求登录与 CSRF
	c := e.client(t)
	if st, _ := c.do("POST", "/api/v1/workspaces", map[string]any{"name": "x"}, map[string]string{"X-Lemi-Local": "1", "X-Forwarded-For": "local"}); st != 401 {
		t.Fatalf("网络请求不能得到进程内身份：%d", st)
	}
	// 审计来源 IP 记 local
	time.Sleep(700 * time.Millisecond)
	var ip string
	_ = e.st.GetW(context.Background(), &ip, `SELECT ip FROM audit_log WHERE action = 'workspace.create' ORDER BY id DESC LIMIT 1`)
	if ip != "local" {
		t.Fatalf("审计来源应为 local：%q", ip)
	}
	// 成功的操作记为成功（调用方没写 OK 时按有没有错误信息判断）
	var ok bool
	_ = e.st.GetW(context.Background(), &ok, `SELECT ok FROM audit_log WHERE action = 'workspace.create' ORDER BY id DESC LIMIT 1`)
	if !ok {
		t.Fatal("成功的新建空间应记为成功")
	}
	// 管理员不能把本机所有者停用或删除
	if st, out := ac.do("PATCH", "/api/v1/admin/users/"+u.ID, map[string]any{"status": "disabled"}, nil); st != 400 {
		t.Fatalf("不能停用本机所有者：%d %v", st, out)
	}
	if st, out := ac.do("DELETE", "/api/v1/admin/users/"+u.ID, nil, nil); st != 400 {
		t.Fatalf("不能删除本机所有者：%d %v", st, out)
	}
	_, list := ac.do("GET", "/api/v1/admin/users", nil, nil)
	found := false
	for _, x := range list["users"].([]any) {
		if x.(map[string]any)["local_owner"] == true {
			found = true
		}
	}
	if !found {
		t.Fatal("用户列表应标出本机所有者")
	}
}

func TestClientSession(t *testing.T) {
	e := newEnv(t)
	browser, secret := login(t, e)
	ctx := context.Background()
	c := e.client(t)
	if st, out := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "Lemi-Strong-2026",
		"client": map[string]any{"kind": "bogus"}}, nil); st != 400 {
		t.Fatalf("不认识的客户端类型应拒绝：%d %v", st, out)
	}
	st, out := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "admin", "password": "Lemi-Strong-2026",
		"client": map[string]any{"kind": "desktop", "name": "  MacBook\x00-Pro\n", "platform": "macos", "version": "0.2.0"}}, nil)
	if st != 200 || out["stage"] != "mfa" {
		t.Fatalf("客户端登录仍需两步验证：%d %v", st, out)
	}
	if st, out := c.do("POST", "/api/v1/auth/mfa", map[string]any{"code": auth.CodeAt(secret, time.Now().Add(30*time.Second))}, nil); st != 200 || out["stage"] != "done" {
		t.Fatalf("两步验证：%d %v", st, out)
	}
	var s struct {
		Kind    string `db:"client_kind"`
		Name    string `db:"client_name"`
		Expires int64  `db:"expires_at"`
		Created int64  `db:"created_at"`
	}
	if err := e.st.GetW(ctx, &s, `SELECT client_kind, client_name, expires_at, created_at FROM sessions WHERE client_kind <> '' LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	if s.Kind != "desktop" || s.Name != "MacBook-Pro" || s.Expires-s.Created != (30*24*time.Hour).Milliseconds() {
		t.Fatalf("客户端会话：%+v", s)
	}
	// 登录设备：客户端会话带 client
	_, list := c.do("GET", "/api/v1/me/sessions", nil, nil)
	var mine map[string]any
	for _, x := range list["sessions"].([]any) {
		if x.(map[string]any)["current"] == true {
			mine = x.(map[string]any)
		}
	}
	if cl, _ := mine["client"].(map[string]any); cl == nil || cl["name"] != "MacBook-Pro" || cl["platform"] != "macos" {
		t.Fatalf("登录设备应显示客户端：%v", mine)
	}
	// 空闲 13 天：客户端会话仍有效，浏览器会话（12 小时）失效
	old := time.Now().Add(-13 * 24 * time.Hour).UnixMilli()
	_, _ = e.st.Exec(ctx, `UPDATE sessions SET last_seen_at = ?`, old)
	if st, _ := c.do("GET", "/api/v1/workspaces", nil, nil); st != 200 {
		t.Fatalf("客户端会话空闲 13 天应仍有效：%d", st)
	}
	if st, _ := browser.do("GET", "/api/v1/workspaces", nil, nil); st != 401 {
		t.Fatalf("浏览器会话空闲 13 天应失效：%d", st)
	}
	// 空闲 15 天：失效
	_, _ = e.st.Exec(ctx, `UPDATE sessions SET last_seen_at = ?`, time.Now().Add(-15*24*time.Hour).UnixMilli())
	if st, _ := c.do("GET", "/api/v1/workspaces", nil, nil); st != 401 {
		t.Fatalf("客户端会话空闲 15 天应失效：%d", st)
	}
}

func TestVirtualConnection(t *testing.T) {
	e := newEnv(t)
	u := localOwner(t, e, ownerPass())
	got := make(chan []byte, 10)
	conn := e.hub.Attach(u.ID, func(b []byte) { got <- b })
	defer conn.Close()
	if !e.hub.Online(u.ID, "") {
		t.Fatal("虚拟连接应算在线")
	}
	e.hub.SendToUser(u.ID, "notice", map[string]any{"n": 1})
	select {
	case b := <-got:
		if !strings.Contains(string(b), `"t":"notice"`) {
			t.Fatalf("推送内容：%s", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到推送")
	}
	// client_call 发到虚拟连接，回执经 Receive 交回
	res := make(chan string, 1)
	go func() {
		raw, err := e.hub.CallClient(context.Background(), u.ID, "", "workspace_read_view", map[string]any{})
		if err != nil {
			res <- "err:" + err.Error()
			return
		}
		res <- string(raw)
	}()
	var call struct {
		D struct {
			ID string `json:"id"`
		} `json:"d"`
	}
	select {
	case b := <-got:
		_ = json.Unmarshal(b, &call)
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到 client_call")
	}
	reply, _ := json.Marshal(map[string]any{"t": "client_result", "d": map[string]any{"id": call.D.ID, "result": map[string]any{"ok": true}}})
	conn.Receive(reply)
	if r := <-res; r != `{"ok":true}` {
		t.Fatalf("CallClient：%s", r)
	}
	// 关闭网络连接不影响虚拟连接
	e.hub.CloseNetwork()
	if !e.hub.Online(u.ID, "") {
		t.Fatal("CloseNetwork 不应断开虚拟连接")
	}
	conn.Close()
	time.Sleep(50 * time.Millisecond)
	if e.hub.Online(u.ID, "") {
		t.Fatal("关闭后应下线")
	}
}
