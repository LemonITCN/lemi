package desktop_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	_ "modernc.org/sqlite"
)

// loginAdmin 首次登录实例管理员：口令 → 必须绑定两步验证（二维码）→ 恢复码 → 已连接。返回恢复码。
func loginAdmin(t *testing.T, c *rpctest.Client, id string) []string {
	t.Helper()
	after := c.LastSeq()
	r := mustCall(t, c, "servers.login", map[string]any{"id": id, "username": "admin", "password": adminPassword})
	if r["stage"] != "totp_setup" {
		t.Fatalf("管理员首次登录应要求绑定两步验证：%v", r)
	}
	setup := mustCall(t, c, "servers.totp_setup", map[string]any{"id": id})
	qr := setup["qr"].(map[string]any)
	if setup["secret"] == "" || !strings.HasPrefix(setup["uri"].(string), "otpauth://totp/") || qr["size"].(float64) < 21 || qr["bits"] == "" {
		t.Fatalf("绑定两步验证的返回：%v", setup)
	}
	conf := mustCall(t, c, "servers.totp_confirm", map[string]any{"id": id, "code": auth.CodeAt(setup["secret"].(string), time.Now())})
	codes := conf["recovery_codes"].([]any)
	if conf["stage"] != "done" || len(codes) != 10 {
		t.Fatalf("确认绑定：%v", conf)
	}
	st := waitState(t, c, id, "connected", after)
	if st["user"].(map[string]any)["username"] != "admin" {
		t.Fatalf("server.state 里的用户：%v", st)
	}
	out := make([]string, len(codes))
	for i, x := range codes {
		out[i] = x.(string)
	}
	return out
}

func addServer(t *testing.T, c *rpctest.Client, url string) string {
	t.Helper()
	r := mustCall(t, c, "servers.add", map[string]any{"name": "测试服务器", "url": url})
	srv := r["server"].(map[string]any)
	if srv["kind"] != "remote" || srv["state"] != "auth_required" {
		t.Fatalf("添加服务器：%v", srv)
	}
	return srv["id"].(string)
}

// TestRemoteServer 远程服务器：登录全流程（含两步验证绑定）、客户端会话、CSRF 与 Cookie、WebSocket 转发与重连、
// client_call 往返、重启后恢复登录、401 → auth_required、恢复码登录、退出登录。
func TestRemoteServer(t *testing.T) {
	rk := startRemote(t, false)
	dir := t.TempDir()
	c, wait := startCore(t, dir, nil)
	hello(t, c)
	ctx := ctxT(t)

	if _, err := c.Call(ctx, "servers.add", map[string]any{"url": rk.url + "/lemi"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("带路径的地址应拒绝")
	}
	if _, err := c.Call(ctx, "servers.add", map[string]any{"url": "http://127.0.0.1:1"}); rpcErr(t, err).Code != "server_offline" {
		t.Fatalf("连不上的地址：%v", err)
	}
	id := addServer(t, c, rk.url)
	if _, err := c.Call(ctx, "servers.login", map[string]any{"id": id, "username": "admin", "password": "wrong-password-x"}); rpcErr(t, err).Code != "bad_credentials" {
		t.Fatalf("口令错误：%v", err)
	}
	recovery := loginAdmin(t, c, id)

	// 客户端会话：最长 30 天，登录设备里带客户端信息
	var sess struct {
		Kind, Name, Platform string
		Expires              int64
	}
	if err := rk.app.Store.GetW(ctx, &sess, `SELECT client_kind AS kind, client_name AS name, client_platform AS platform, expires_at AS expires FROM sessions LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	if sess.Kind != "desktop" || sess.Name != "test-host" || sess.Platform != "macos" || sess.Expires < time.Now().Add(29*24*time.Hour).UnixMilli() {
		t.Fatalf("应建立客户端会话：%+v", sess)
	}
	me := api(t, c, id, "GET", "/api/v1/me/sessions", nil)
	s0 := me["sessions"].([]any)[0].(map[string]any)
	if s0["client"].(map[string]any)["name"] != "test-host" || s0["current"] != true {
		t.Fatalf("登录设备：%v", s0)
	}
	// 改动类请求带上了 CSRF 与 Origin
	if ws := api(t, c, id, "POST", "/api/v1/workspaces", map[string]any{"name": "远程空间"}); ws["name"] != "远程空间" {
		t.Fatalf("远程 POST：%v", ws)
	}
	if e := apiErr(t, c, id, "GET", "/api/v1/workspaces/nope", nil); e.Code != "not_found" || e.Status != 404 {
		t.Fatalf("错误体应映射为 e：%+v", e)
	}

	// WebSocket：服务器推的消息原样转发
	after := c.LastSeq()
	rk.app.Hub.SendToUser(rk.admin.ID, "notice", map[string]any{"kind": "test", "n": 1})
	ev, err := c.WaitEvent(ctx, "server.event", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"notice"`) })
	if err != nil {
		t.Fatal(err)
	}
	var se struct {
		Server string          `json:"server"`
		T      string          `json:"t"`
		D      json.RawMessage `json:"d"`
	}
	_ = json.Unmarshal(ev.P, &se)
	if se.Server != id || se.T != "notice" || !strings.Contains(string(se.D), `"n":1`) {
		t.Fatalf("server.event：%s", ev.P)
	}

	// client_call 往返：服务端（智能体的工作区工具）调到客户端界面，界面经 client_result 回传
	type callRes struct {
		raw json.RawMessage
		err error
	}
	done := make(chan callRes, 1)
	go func() {
		raw, err := rk.app.Hub.CallClient(context.Background(), rk.admin.ID, "", "workspace_read_view", map[string]any{"max_rows": 5})
		done <- callRes{raw, err}
	}()
	ev, err = c.WaitEvent(ctx, "server.event", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"client_call"`) })
	if err != nil {
		t.Fatal(err)
	}
	var cc struct {
		D struct {
			ID   string `json:"id"`
			Tool string `json:"tool"`
		} `json:"d"`
	}
	_ = json.Unmarshal(ev.P, &cc)
	if cc.D.Tool != "workspace_read_view" {
		t.Fatalf("client_call：%s", ev.P)
	}
	mustCall(t, c, "client_result", map[string]any{"server": id, "id": cc.D.ID, "result": map[string]any{"tab_id": "t1", "kind": "table"}})
	select {
	case r := <-done:
		if r.err != nil || !strings.Contains(string(r.raw), `"t1"`) {
			t.Fatalf("CallClient 结果：%s %v", r.raw, r.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("CallClient 没有收到结果")
	}

	// 断线重连：服务端断开全部 WebSocket，核心退避后重连并发 server.state
	after = c.LastSeq()
	rk.app.Hub.CloseNetwork()
	waitState(t, c, id, "offline", after)
	waitState(t, c, id, "connected", after)
	after = c.LastSeq()
	rk.app.Hub.SendToUser(rk.admin.ID, "notice", map[string]any{"n": 2})
	if _, err := c.WaitEvent(ctx, "server.event", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"n":2`) }); err != nil {
		t.Fatal("重连后应继续收到消息")
	}

	// 重启核心：会话令牌从 secrets.db 恢复，自动连上
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "client.json")); bytes.Contains(b, []byte("lemi_session")) || !bytes.Contains(b, []byte(`"username": "admin"`)) {
		t.Fatalf("client.json 不能有令牌，应记住用户名：%s", b)
	}
	c, _ = startCore(t, dir, nil)
	after = c.LastSeq()
	h := hello(t, c)
	if len(h["servers"].([]any)) != 2 {
		t.Fatalf("重启后的服务器清单：%v", h["servers"])
	}
	waitState(t, c, id, "connected", after)

	// 服务端吊销会话：下一次请求回 auth_required，服务器状态随之改变
	after = c.LastSeq()
	if _, err := rk.app.Store.Exec(ctx, `DELETE FROM sessions`); err != nil {
		t.Fatal(err)
	}
	if e := apiErr(t, c, id, "GET", "/api/v1/workspaces", nil); e.Code != "auth_required" || e.Status != 401 {
		t.Fatalf("会话失效应回 auth_required：%+v", e)
	}
	st := waitState(t, c, id, "auth_required", after)
	if st["stage"] != "" {
		t.Fatalf("会话失效后的阶段：%v", st)
	}
	list := mustCall(t, c, "servers.list", nil)["servers"].([]any)
	if list[1].(map[string]any)["username"] != "admin" {
		t.Fatalf("登录框应能预填用户名：%v", list[1])
	}

	// 已绑定两步验证：口令 → 输入恢复码
	after = c.LastSeq()
	r := mustCall(t, c, "servers.login", map[string]any{"id": id, "username": "admin", "password": adminPassword})
	if r["stage"] != "totp" {
		t.Fatalf("应要求两步验证：%v", r)
	}
	if _, err := c.Call(ctx, "servers.totp", map[string]any{"id": id, "code": "000000"}); rpcErr(t, err).Code != "bad_code" {
		t.Fatalf("错误的验证码：%v", err)
	}
	if r := mustCall(t, c, "servers.totp", map[string]any{"id": id, "code": recovery[0]}); r["stage"] != "done" {
		t.Fatalf("恢复码登录：%v", r)
	}
	waitState(t, c, id, "connected", after)

	// 退出登录：吊销远程会话、清掉本地令牌
	mustCall(t, c, "servers.logout", map[string]any{"id": id})
	var n int
	_ = rk.app.Store.GetW(ctx, &n, `SELECT COUNT(*) FROM sessions`)
	if n != 0 {
		t.Fatalf("退出后服务端不应还有会话：%d", n)
	}
	if e := apiErr(t, c, id, "GET", "/api/v1/workspaces", nil); e.Code != "auth_required" {
		t.Fatalf("退出后：%+v", e)
	}
	mustCall(t, c, "servers.remove", map[string]any{"id": id})
	if list := mustCall(t, c, "servers.list", nil)["servers"].([]any); len(list) != 1 {
		t.Fatalf("移除后：%v", list)
	}
}

// TestRemoteMustChangePassword 临时口令登录：必须改口令后才算登录完成。
func TestRemoteMustChangePassword(t *testing.T) {
	rk := startRemote(t, false)
	c, _ := startCore(t, t.TempDir(), nil)
	hello(t, c)
	adminID := addServer(t, c, rk.url)
	loginAdmin(t, c, adminID)
	sys := api(t, c, adminID, "GET", "/api/v1/admin/settings", nil)
	sys["require_member_totp"] = false
	api(t, c, adminID, "PUT", "/api/v1/admin/settings", sys)
	created := api(t, c, adminID, "POST", "/api/v1/admin/users", map[string]any{"username": "bob"})
	tmp := created["temp_password"].(string)

	bobID := addServer(t, c, rk.url) // 同一台服务器的第二个账号
	after := c.LastSeq()
	r := mustCall(t, c, "servers.login", map[string]any{"id": bobID, "username": "bob", "password": tmp})
	if r["stage"] != "must_change_password" {
		t.Fatalf("临时口令登录：%v", r)
	}
	st := waitState(t, c, bobID, "auth_required", after)
	if st["stage"] != "must_change_password" {
		t.Fatalf("状态应停在改口令：%v", st)
	}
	if _, err := c.Call(ctxT(t), "servers.change_password", map[string]any{"id": bobID, "old": tmp, "new": "short"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatalf("弱口令：%v", err)
	}
	r = mustCall(t, c, "servers.change_password", map[string]any{"id": bobID, "old": tmp, "new": "Bob-Strong-Pass-1"})
	if r["stage"] != "done" {
		t.Fatalf("改口令后：%v", r)
	}
	waitState(t, c, bobID, "connected", after)
	if me := api(t, c, bobID, "GET", "/api/v1/me", nil); me["user"].(map[string]any)["username"] != "bob" {
		t.Fatalf("两个账号各用各的 Cookie：%v", me["user"])
	}
	if me := api(t, c, adminID, "GET", "/api/v1/me", nil); me["user"].(map[string]any)["username"] != "admin" {
		t.Fatalf("两个账号各用各的 Cookie：%v", me["user"])
	}
	// 改顺序、改名
	mustCall(t, c, "servers.reorder", map[string]any{"ids": []string{bobID, adminID}})
	mustCall(t, c, "servers.update", map[string]any{"id": bobID, "name": "Bob", "color": "#ff0000"})
	list := mustCall(t, c, "servers.list", nil)["servers"].([]any)
	if list[1].(map[string]any)["id"] != bobID || list[1].(map[string]any)["name"] != "Bob" || list[1].(map[string]any)["color"] != "#ff0000" {
		t.Fatalf("顺序与名称：%v", list)
	}
	if _, err := c.Call(ctxT(t), "servers.reorder", map[string]any{"ids": []string{bobID}}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("reorder 必须包含全部服务器")
	}
}

// TestRemoteFiles 远程服务器的上传（multipart 流式、进度）、一次性链接下载、返回文件流的接口、取消下载不留半截文件。
func TestRemoteFiles(t *testing.T) {
	rk := startRemote(t, false)
	c, _ := startCore(t, t.TempDir(), nil)
	hello(t, c)
	id := addServer(t, c, rk.url)
	loginAdmin(t, c, id)
	ctx := ctxT(t)
	ws := api(t, c, id, "GET", "/api/v1/workspaces", nil)["workspaces"].([]any)[0].(map[string]any)["id"].(string)
	dir := t.TempDir()

	// 上传一个 SQLite 文件
	dbPath := filepath.Join(dir, "up.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('a'), ('b')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	after := c.LastSeq()
	up := mustCall(t, c, "file.upload", map[string]any{"server": id, "path": "/api/v1/workspaces/" + ws + "/sqlite-files", "file": dbPath, "op": "u1"})
	if !strings.HasPrefix(up["ref"].(string), "upload:") {
		t.Fatalf("上传：%v", up)
	}
	if _, err := c.WaitEvent(ctx, "file.progress", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"u1"`) }); err != nil {
		t.Fatal("应有上传进度")
	}
	bad := filepath.Join(dir, "bad.db")
	_ = os.WriteFile(bad, []byte("not a sqlite file at all"), 0o644)
	if _, err := c.Call(ctx, "file.upload", map[string]any{"server": id, "path": "/api/v1/workspaces/" + ws + "/sqlite-files", "file": bad}); rpcErr(t, err).Code != "bad_request" {
		t.Fatalf("服务端校验失败应以 e 返回：%v", err)
	}

	// 一次性链接下载
	content := bytes.Repeat([]byte("Lemi 下载测试\n"), 50000)
	tok := rk.app.Downloads().Add(&downloads.Job{UserID: rk.admin.ID, Filename: "data 中文.txt", Size: int64(len(content)),
		Write: func(ctx context.Context, w io.Writer) error { _, err := w.Write(content); return err }})
	dest := filepath.Join(dir, "got.txt")
	got := mustCall(t, c, "file.download", map[string]any{"server": id, "url": "/api/v1/downloads/" + tok, "dest": dest, "op": "d1"})
	if got["filename"] != "data 中文.txt" || int(got["size"].(float64)) != len(content) {
		t.Fatalf("下载：%v", got)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, content) {
		t.Fatal("下载内容不一致")
	}
	if _, err := c.Call(ctx, "file.download", map[string]any{"server": id, "url": "https://evil.example/api/v1/downloads/" + tok, "dest": dest}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("别的地址的链接应拒绝")
	}

	// 取消进行中的下载：不留文件
	started := make(chan struct{})
	tok2 := rk.app.Downloads().Add(&downloads.Job{UserID: rk.admin.ID, Filename: "slow.bin", Size: -1, Write: func(ctx context.Context, w io.Writer) error {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 64<<10))
		if f, ok := w.(interface{ Flush() }); ok {
			f.Flush()
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}})
	slowDest := filepath.Join(dir, "slow.bin")
	p, _ := c.Go("file.download", map[string]any{"server": id, "url": "/api/v1/downloads/" + tok2, "dest": slowDest})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("下载没有开始")
	}
	time.Sleep(100 * time.Millisecond)
	_ = c.Cancel(ctx, p.ID)
	if _, err := p.Wait(ctx); rpcErr(t, err).Code != "canceled" {
		t.Fatalf("取消下载：%v", err)
	}
	if _, err := os.Stat(slowDest); err == nil {
		t.Fatal("取消的下载不应留下文件")
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("不应留下临时文件：%s", e.Name())
		}
	}

	// 返回文件流的接口：报告导出 Markdown
	rep := api(t, c, id, "POST", "/api/v1/workspaces/"+ws+"/reports", map[string]any{"title": "周报", "body": "# 标题\n\n正文"})
	rid := rep["report"].(map[string]any)["id"].(string)
	md := filepath.Join(dir, "r.md")
	got = mustCall(t, c, "file.api_to_file", map[string]any{"server": id, "path": "/api/v1/reports/" + rid + "/export.md", "dest": md})
	if b, _ := os.ReadFile(md); !bytes.Contains(b, []byte("正文")) || got["filename"] == "" {
		t.Fatalf("报告导出：%v %s", got, b)
	}
}

// TestRemoteTLSPinning 自签名证书：首次报 tls_untrusted 并给出指纹，确认后固定；证书变了拒绝，重新确认后恢复。
func TestRemoteTLSPinning(t *testing.T) {
	rk := startRemote(t, true)
	c, _ := startCore(t, t.TempDir(), nil)
	hello(t, c)
	ctx := ctxT(t)
	_, err := c.Call(ctx, "servers.add", map[string]any{"name": "自签名", "url": rk.url})
	e := rpcErr(t, err)
	var extra struct {
		Fingerprint string `json:"fingerprint"`
		Subject     string `json:"subject"`
		Changed     bool   `json:"changed"`
	}
	_ = json.Unmarshal(e.Extra, &extra)
	certA := rk.cert.Load()
	fpA := desktop.CertFingerprint(certA.Certificate[0])
	if e.Code != "tls_untrusted" || extra.Fingerprint != fpA || extra.Changed || !strings.Contains(extra.Subject, "lemi-a") {
		t.Fatalf("自签名证书应报 tls_untrusted 并给指纹：%+v %s", e, e.Extra)
	}
	certB := selfSigned(t, "lemi-b")
	fpB := desktop.CertFingerprint(certB.Certificate[0])
	if _, err := c.Call(ctx, "servers.trust", map[string]any{"url": rk.url, "fingerprint": fpB}); rpcErr(t, err).Code != "tls_untrusted" {
		t.Fatal("指纹与服务器出示的不一致时不能固定")
	}
	mustCall(t, c, "servers.trust", map[string]any{"url": rk.url, "fingerprint": fpA})
	id := addServer(t, c, rk.url)
	loginAdmin(t, c, id)

	// 换证书：新的连接被拒绝，状态进入 error
	rk.cert.Store(&certB)
	mustCall(t, c, "servers.reconnect", map[string]any{"id": id})
	after := c.LastSeq()
	ae := apiErr(t, c, id, "GET", "/api/v1/workspaces", nil)
	_ = json.Unmarshal(ae.Extra, &extra)
	if ae.Code != "tls_untrusted" || !extra.Changed || extra.Fingerprint != fpB {
		t.Fatalf("证书变了应拒绝：%+v %s", ae, ae.Extra)
	}
	st := waitState(t, c, id, "error", after)
	if st["error_code"] != "tls_untrusted" {
		t.Fatalf("状态：%v", st)
	}
	// 用户核对后信任新证书：恢复连接（会话还在）
	after = c.LastSeq()
	mustCall(t, c, "servers.trust", map[string]any{"id": id, "url": rk.url, "fingerprint": fpB})
	waitState(t, c, id, "connected", after)
	if ws := api(t, c, id, "GET", "/api/v1/workspaces", nil); ws["workspaces"] == nil {
		t.Fatal("信任新证书后应恢复")
	}
}
