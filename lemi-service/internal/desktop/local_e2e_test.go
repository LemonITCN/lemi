package desktop_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
)

// netClient 模拟浏览器经网络访问对外服务。
type netClient struct {
	t    *testing.T
	base string
	c    *http.Client
	csrf string
}

func newNetClient(t *testing.T, base string) *netClient {
	jar, _ := cookiejar.New(nil)
	return &netClient{t: t, base: base, c: &http.Client{Jar: jar, Timeout: 20 * time.Second}}
}

func (n *netClient) do(method, path string, body any, hdr map[string]string) (int, map[string]any) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, n.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", n.base)
	if n.csrf != "" {
		req.Header.Set("X-Lemi-CSRF", n.csrf)
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := n.c.Do(req)
	if err != nil {
		n.t.Fatalf("%s %s：%v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if s, ok := out["csrf"].(string); ok && s != "" {
		n.csrf = s
	}
	return resp.StatusCode, out
}

func errCode(m map[string]any) string {
	if e, ok := m["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

// TestLocalKernelInProcess 本机内核：本机所有者免登录、进程内免 CSRF、审计来源记 local。
func TestLocalKernelInProcess(t *testing.T) {
	c, _ := startCore(t, t.TempDir(), nil)
	h := hello(t, c)
	local := h["servers"].([]any)[0].(map[string]any)
	user := local["user"].(map[string]any)
	if user["username"] != "local" || user["is_admin"] != true || local["name"] != "本机" {
		t.Fatalf("本机所有者不对：%v", local)
	}
	boot := local["bootstrap"].(map[string]any)
	if boot["stage"] != "done" || boot["needs_setup"] != false || boot["user"].(map[string]any)["local_owner"] != true {
		t.Fatalf("本机 bootstrap：%v", boot)
	}
	ws := api(t, c, "local", "GET", "/api/v1/workspaces", nil)["workspaces"].([]any)
	if len(ws) != 1 || ws[0].(map[string]any)["name"] != "本机" || ws[0].(map[string]any)["my_role"] != "owner" {
		t.Fatalf("应有工作空间「本机」：%v", ws)
	}
	// 进程内的改动类请求不需要 CSRF（核心根本不发 CSRF 头）
	created := api(t, c, "local", "POST", "/api/v1/workspaces", map[string]any{"name": "团队"})
	if created["name"] != "团队" {
		t.Fatalf("新建工作空间：%v", created)
	}
	// 敏感操作的二次验证：进程内视为刚验证过
	sys := api(t, c, "local", "GET", "/api/v1/admin/settings", nil)
	sys["audit_retention_days"] = 400
	if out := api(t, c, "local", "PUT", "/api/v1/admin/settings", sys); out["audit_retention_days"] != 400.0 {
		t.Fatalf("改系统设置：%v", out)
	}
	// 审计里来源 IP 是 local
	deadline := time.Now().Add(10 * time.Second)
	for {
		var out struct {
			Body struct {
				Entries []struct {
					IP       string `json:"ip"`
					Username string `json:"username"`
				} `json:"entries"`
			} `json:"body"`
		}
		_ = c.CallInto(ctxT(t), "api", map[string]any{"server": "local", "path": "/api/v1/admin/audit", "query": map[string]any{"action": "workspace.create"}}, &out)
		if len(out.Body.Entries) > 0 {
			if out.Body.Entries[0].IP != "local" || out.Body.Entries[0].Username != "local" {
				t.Fatalf("审计来源应为 local：%+v", out.Body.Entries[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没等到审计记录")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// 本机所有者不能删除、不能改角色
	if e := apiErr(t, c, "local", "PATCH", "/api/v1/admin/users/"+user["id"].(string), map[string]any{"status": "disabled"}); e.Status != 400 {
		t.Fatalf("不能停用本机所有者：%+v", e)
	}
	// 路径校验：只能调 /api/...
	if _, err := c.Call(ctxT(t), "api", map[string]any{"server": "local", "path": "/oauth/token"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("非 /api 路径应拒绝")
	}
	if _, err := c.Call(ctxT(t), "api", map[string]any{"server": "local", "path": "/api/v1/me", "headers": map[string]string{"Cookie": "x"}}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("不能覆盖 Cookie 头")
	}
	if _, err := c.Call(ctxT(t), "api", map[string]any{"server": "nope", "path": "/api/v1/me"}); rpcErr(t, err).Code != "server_unknown" {
		t.Fatal("未知服务器")
	}
	// 本机的「登录」相关方法
	if _, err := c.Call(ctxT(t), "servers.login", map[string]any{"id": "local", "username": "local", "password": "x"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("本机不需要登录")
	}
}

// TestServiceAndNetworkSecurity 对外服务：开关监听、网络上本机所有者登录一律失败、CSRF 豁免只在进程内、关闭后会话失效、重启按设置自动打开。
func TestServiceAndNetworkSecurity(t *testing.T) {
	dir := t.TempDir()
	c, wait := startCore(t, dir, nil)
	hello(t, c)
	st := mustCall(t, c, "service.get", nil)
	if st["enabled"] != false || st["running"] != false || st["admin_exists"] != false || st["listen"] != desktop.DefaultServiceListen {
		t.Fatalf("初始状态：%v", st)
	}
	if _, err := c.Call(ctxT(t), "service.set", map[string]any{"enabled": true, "listen": "not-an-address"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("监听地址校验")
	}
	if _, err := c.Call(ctxT(t), "service.create_admin", map[string]any{"username": "boss", "password": "short"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("弱口令应拒绝")
	}
	out := mustCall(t, c, "service.create_admin", map[string]any{"username": "boss", "password": adminPassword, "email": "boss@example.com"})
	if out["state"].(map[string]any)["admin_exists"] != true {
		t.Fatalf("建管理员后 admin_exists 应为 true：%v", out)
	}
	if _, err := c.Call(ctxT(t), "service.create_admin", map[string]any{"username": "boss2", "password": adminPassword}); rpcErr(t, err).Code != "conflict" {
		t.Fatal("已有管理员时不能再建")
	}
	after := c.LastSeq()
	st = mustCall(t, c, "service.set", map[string]any{"enabled": true, "listen": "127.0.0.1:0"})
	if st["running"] != true || st["address"] == nil || len(st["urls"].([]any)) == 0 {
		t.Fatalf("打开后的状态：%v", st)
	}
	if _, err := c.WaitEvent(ctxT(t), "service.state", after, nil); err != nil {
		t.Fatal("应发 service.state")
	}
	base := "http://" + st["address"].(string)
	resp, err := http.Get(base + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("对外服务应能访问：%v", err)
	}
	resp.Body.Close()
	// 本机所有者经网络登录：无论口令如何都是「用户名或口令不正确」
	nc := newNetClient(t, base)
	code, body := nc.do("POST", "/api/v1/auth/login", map[string]any{"username": "local", "password": adminPassword}, nil)
	if code != 401 || errCode(body) != "bad_credentials" {
		t.Fatalf("本机所有者网络登录应失败：%d %v", code, body)
	}
	// 未登录的网络请求拿不到进程内身份（伪造各种头也不行）
	for _, hdr := range []map[string]string{nil, {"X-Forwarded-For": "local"}, {"X-Lemi-Conn": "x"}, {"X-Lemi-Local": "1"}} {
		if code, body := nc.do("GET", "/api/v1/workspaces", nil, hdr); code != 401 {
			t.Fatalf("未登录的网络请求应 401：%d %v", code, body)
		}
	}
	// 新建的管理员可以经网络登录（首次要绑定两步验证）
	code, body = nc.do("POST", "/api/v1/auth/login", map[string]any{"username": "boss", "password": adminPassword}, nil)
	if code != 200 || body["stage"] != "totp_setup" {
		t.Fatalf("管理员网络登录：%d %v", code, body)
	}
	_, begin := nc.do("POST", "/api/v1/auth/totp/begin", nil, nil)
	if code, body := nc.do("POST", "/api/v1/auth/totp/confirm", map[string]any{"code": auth.CodeAt(begin["secret"].(string), time.Now())}, nil); code != 200 || body["stage"] != "done" {
		t.Fatalf("绑定两步验证：%d %v", code, body)
	}
	// 网络请求照常校验 CSRF
	if code, body := nc.do("POST", "/api/v1/workspaces", map[string]any{"name": "x"}, map[string]string{"X-Lemi-CSRF": ""}); code != 403 || errCode(body) != "csrf" {
		t.Fatalf("网络请求缺 CSRF 应拒绝：%d %v", code, body)
	}
	if code, _ := nc.do("POST", "/api/v1/workspaces", map[string]any{"name": "x"}, nil); code != 200 {
		t.Fatalf("带 CSRF 的网络请求应成功：%d", code)
	}
	// 关闭：停止监听，已建立的会话失效
	st = mustCall(t, c, "service.set", map[string]any{"enabled": false})
	if st["running"] != false {
		t.Fatalf("关闭后：%v", st)
	}
	if _, err := http.Get(base + "/healthz"); err == nil {
		t.Fatal("关闭后不应再能连上")
	}
	st = mustCall(t, c, "service.set", map[string]any{"enabled": true, "listen": "127.0.0.1:0"})
	nc.base = "http://" + st["address"].(string)
	if code, _ := nc.do("GET", "/api/v1/workspaces", nil, map[string]string{"Origin": nc.base}); code != 401 {
		t.Fatalf("关闭过对外服务后旧会话应失效：%d", code)
	}
	// 重启核心：按设置自动打开
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	c2, _ := startCore(t, dir, nil)
	hello(t, c2)
	st = mustCall(t, c2, "service.get", nil)
	if st["enabled"] != true || st["running"] != true {
		t.Fatalf("重启后应自动打开：%v", st)
	}
	mustCall(t, c2, "service.set", map[string]any{"enabled": false})
}

// TestHelloTimezoneAndQR core.hello 带本机时区；qr.encode 生成与 servers.totp_setup 同格式的二维码。
func TestHelloTimezoneAndQR(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Setenv("TZ", "Europe/Paris")
	}
	c, _ := startCore(t, t.TempDir(), nil)
	h := hello(t, c)
	tz, _ := h["timezone"].(string)
	if g, ok := h["timezone_guessed"].(bool); !ok || tz == "" || (g && tz != "UTC") {
		t.Fatalf("hello 的时区：%v %v", h["timezone"], h["timezone_guessed"])
	}
	if runtime.GOOS != "windows" && (tz != "Europe/Paris" || h["timezone_guessed"] != false) {
		t.Fatalf("TZ 设了 Europe/Paris：%v %v", tz, h["timezone_guessed"])
	}

	var q desktop.QR
	if err := c.CallInto(ctxT(t), "qr.encode", map[string]any{"text": "https://openapi.baidu.com/device?code=abcd1234"}, &q); err != nil {
		t.Fatal(err)
	}
	if q.Size < 21 || (q.Size-17)%4 != 0 || q.Bits == "" {
		t.Fatalf("二维码：%+v", q)
	}
	// 三个角的定位图案
	for _, o := range [][2]int{{0, 0}, {q.Size - 7, 0}, {0, q.Size - 7}} {
		if !q.Black(o[0], o[1]) || q.Black(o[0]+1, o[1]+1) || !q.Black(o[0]+3, o[1]+3) {
			t.Fatalf("定位图案不对：%v", o)
		}
	}
	for _, bad := range []string{"", strings.Repeat("x", 3000)} {
		if _, err := c.Call(ctxT(t), "qr.encode", map[string]any{"text": bad}); rpcErr(t, err).Code != "bad_request" {
			t.Fatalf("应拒绝长度 %d 的内容：%v", len(bad), err)
		}
	}
}

// TestSelftestSeedEnglish 英文界面：回放对话里的文字与工具卡片标题都是英文。
func TestSelftestSeedEnglish(t *testing.T) {
	c, _ := startCore(t, t.TempDir(), nil)
	mustCall(t, c, "core.hello", map[string]any{"ui": "linux", "lang": "en", "theme": "light"})
	var seed desktop.SeedResult
	if err := c.CallInto(ctxT(t), "selftest.seed", nil, &seed); err != nil {
		t.Fatal(err)
	}
	conv := api(t, c, "local", "GET", "/api/v1/agent/conversations/"+seed.ConversationID, nil)
	b, _ := json.Marshal(conv["messages"])
	for _, title := range []string{"Plan", "Run query", "Create chart", "Create diagram"} {
		if !bytes.Contains(b, []byte(`"title":"`+title+`"`)) {
			t.Errorf("缺少英文工具卡片标题 %q", title)
		}
	}
	for _, zh := range []string{"计划清单", "执行查询", "生成图表", "生成图"} {
		if bytes.Contains(b, []byte(zh)) {
			t.Errorf("英文界面里不应出现 %q", zh)
		}
	}
}

// TestSelftestSeedAndComplete selftest.seed 的示例数据可用；lang.complete 缓存结构快照，lang.invalidate 清除。
func TestSelftestSeedAndComplete(t *testing.T) {
	var mu sync.Mutex
	var schemas []string
	c, _ := startCore(t, t.TempDir(), func(o *desktop.Options) {
		o.Complete = func(language, text string, pos int, schema map[string]any) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			schemas = append(schemas, fmt.Sprintf("%p", schema))
			n := 0
			if tb, ok := schema["tables"].([]any); ok {
				n = len(tb)
			} else if tb, ok := schema["tables"].(map[string]any); ok {
				n = len(tb)
			}
			return map[string]any{"from": pos, "to": pos, "items": []any{}, "tables": n, "language": language}, nil
		}
	})
	hello(t, c)
	var seed desktop.SeedResult
	if err := c.CallInto(ctxT(t), "selftest.seed", nil, &seed); err != nil {
		t.Fatal(err)
	}
	if seed.ConnectionID == "" || seed.ChartID == "" || seed.ReportID == "" || seed.ConversationID == "" || seed.ResultID == "" || seed.DiagramID == "" || seed.Rows < 5000 {
		t.Fatalf("seed 结果不完整：%+v", seed)
	}
	// 自测模型供应商：AI 面板显示模型而不是「未配置」，列模型不联网
	if seed.ProviderID == "" || seed.ModelRef != seed.ProviderID+"/"+desktop.SelftestModelID {
		t.Fatalf("自测模型：%+v", seed)
	}
	if boot := api(t, c, "local", "GET", "/api/v1/bootstrap", nil); boot["ai"].(map[string]any)["configured"] != true {
		t.Fatalf("AI 应显示为已配置：%v", boot["ai"])
	}
	models := api(t, c, "local", "GET", "/api/v1/workspaces/"+seed.WorkspaceID+"/ai/models", nil)
	ml := models["models"].([]any)
	errs, _ := models["errors"].([]any) // 没有错误时为 null
	if len(ml) != 1 || ml[0].(map[string]any)["ref"] != seed.ModelRef || models["default"] != seed.ModelRef || len(errs) != 0 {
		t.Fatalf("空间可用模型：%v", models)
	}
	prov := api(t, c, "local", "GET", "/api/v1/admin/ai", nil)
	if p0 := prov["providers"].([]any)[0].(map[string]any); p0["base_url"] != desktop.SelftestLLMBaseURL || p0["auto_models"] != false {
		t.Fatalf("自测供应商：%v", p0)
	}
	sess := api(t, c, "local", "POST", "/api/v1/connections/"+seed.ConnectionID+"/sessions", map[string]any{"db": "main"})
	sid, _ := sess["id"].(string)
	if sid == "" {
		t.Fatalf("开控制台会话：%v", sess)
	}
	res := api(t, c, "local", "POST", "/api/v1/sessions/"+sid+"/execute", map[string]any{"sql": "SELECT COUNT(*) AS n FROM orders; SELECT COUNT(*) FROM order_summary; SELECT name FROM sqlite_master WHERE type = 'trigger' ORDER BY name"})
	results := res["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("执行结果：%v", res)
	}
	if v := results[0].(map[string]any)["rows"].([]any)[0].([]any)[0]; v != "2500" {
		t.Fatalf("orders 行数：%v", v)
	}
	if n := len(results[2].(map[string]any)["rows"].([]any)); n != 2 {
		t.Fatalf("应有 2 个触发器：%d", n)
	}
	chart := api(t, c, "local", "GET", "/api/v1/charts/"+seed.ChartID, nil)["chart"].(map[string]any)
	if chart["kind"] != "echarts" || chart["option"] == nil || chart["refreshable"] != true {
		t.Fatalf("图表：%v", chart)
	}
	if d := api(t, c, "local", "GET", "/api/v1/charts/"+seed.DiagramID, nil)["chart"].(map[string]any); d["kind"] != "mermaid" || !strings.HasPrefix(d["code"].(string), "erDiagram") {
		t.Fatalf("ER 图：%v", d)
	}
	rep := api(t, c, "local", "GET", "/api/v1/reports/"+seed.ReportID, nil)["report"].(map[string]any)
	snap := rep["snapshot"].(map[string]any)
	if len(snap["charts"].(map[string]any)) != 1 || len(snap["tables"].(map[string]any)) != 1 || len(snap["diagrams"].(map[string]any)) != 1 {
		t.Fatalf("报告快照：%v", snap)
	}
	conv := api(t, c, "local", "GET", "/api/v1/agent/conversations/"+seed.ConversationID, nil)
	if msgs := conv["messages"].([]any); len(msgs) < 8 {
		t.Fatalf("对话消息：%d", len(msgs))
	}
	if b, _ := json.Marshal(conv["messages"]); !bytes.Contains(b, []byte(`"title":"执行查询"`)) || !bytes.Contains(b, []byte(`"title":"生成图"`)) {
		t.Fatalf("中文界面的工具卡片标题：%.300s", b)
	}
	if len(conv["todos"].([]any)) != 3 {
		t.Fatalf("计划清单：%v", conv["todos"])
	}
	if m := conv["conversation"].(map[string]any)["settings"].(map[string]any)["model"]; m != seed.ModelRef {
		t.Fatalf("回放对话的模型：%v", m)
	}
	list := api(t, c, "local", "GET", "/api/v1/workspaces/"+seed.WorkspaceID+"/agent/conversations", nil)
	if len(list["conversations"].([]any)) != 1 {
		t.Fatalf("会话列表：%v", list)
	}

	// 补全：同一个连接与库只取一次结构快照，invalidate 后重新取
	comp := func() map[string]any {
		return mustCall(t, c, "lang.complete", map[string]any{"server": "local", "connection_id": seed.ConnectionID, "db": "main", "language": "sql:sqlite", "text": "select * from o", "pos": 15})
	}
	r1 := comp()
	if r1["tables"].(float64) < 8 || r1["language"] != "sql:sqlite" {
		t.Fatalf("补全拿到的结构快照：%v", r1)
	}
	comp()
	mustCall(t, c, "lang.invalidate", map[string]any{"server": "local", "connection_id": seed.ConnectionID})
	comp()
	mu.Lock()
	if len(schemas) != 3 || schemas[0] != schemas[1] || schemas[1] == schemas[2] {
		t.Fatalf("结构快照缓存不对：%v", schemas)
	}
	mu.Unlock()

	// 再调一次：数据另建一套，自测模型供应商复用
	var seed2 desktop.SeedResult
	if err := c.CallInto(ctxT(t), "selftest.seed", nil, &seed2); err != nil {
		t.Fatal(err)
	}
	if seed2.ProviderID != seed.ProviderID || seed2.ModelRef != seed.ModelRef || seed2.ConnectionID == seed.ConnectionID {
		t.Fatalf("第二次 seed：%+v", seed2)
	}
	if n := len(api(t, c, "local", "GET", "/api/v1/admin/ai", nil)["providers"].([]any)); n != 1 {
		t.Fatalf("不应重复建自测供应商：%d", n)
	}
}

// TestLocalFiles 文件读写：BOM、原子写、读本机内核的一次性下载。
func TestLocalFiles(t *testing.T) {
	c, _ := startCore(t, t.TempDir(), nil)
	hello(t, c)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.sql")
	mustCall(t, c, "file.write_text", map[string]any{"path": p, "text": "SELECT 1;\n-- 中文", "bom": true})
	b, _ := os.ReadFile(p)
	if !bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
		t.Fatal("应写入 BOM")
	}
	r := mustCall(t, c, "file.read_text", map[string]any{"path": p})
	if r["text"] != "SELECT 1;\n-- 中文" || r["bom"] != true {
		t.Fatalf("读回：%v", r)
	}
	if _, err := c.Call(ctxT(t), "file.read_text", map[string]any{"path": "relative.sql"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("相对路径应拒绝")
	}
	if _, err := c.Call(ctxT(t), "file.write_text", map[string]any{"path": filepath.Join(dir, "no", "such", "x.sql"), "text": "x"}); rpcErr(t, err).Code != "io_error" {
		t.Fatal("目录不存在应报 io_error")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("不应留下临时文件：%v", ents)
	}
	// 上传本机文件到本机内核（multipart，进程内）
	var seed desktop.SeedResult
	if err := c.CallInto(ctxT(t), "selftest.seed", nil, &seed); err != nil {
		t.Fatal(err)
	}
	csvPath := filepath.Join(dir, "x.csv")
	_ = os.WriteFile(csvPath, []byte("a,b\n1,2\n"), 0o644)
	after := c.LastSeq()
	up := mustCall(t, c, "file.upload", map[string]any{"server": "local", "path": "/api/v1/connections/" + seed.ConnectionID + "/import/preview", "file": csvPath,
		"form": map[string]any{"format": "csv", "db": "main"}, "op": "up-1"})
	if up["error"] != nil {
		t.Fatalf("导入预览：%v", up)
	}
	if _, err := c.WaitEvent(ctxT(t), "file.progress", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"up-1"`) }); err != nil {
		t.Fatal("应有上传进度")
	}
	// 导出：接口给一次性下载链接，file.download 写到本机文件
	exp := api(t, c, "local", "POST", "/api/v1/connections/"+seed.ConnectionID+"/export", map[string]any{"db": "main", "table": "orders", "format": "csv"})
	dest := filepath.Join(dir, "orders.csv")
	after = c.LastSeq()
	got := mustCall(t, c, "file.download", map[string]any{"server": "local", "url": exp["url"], "dest": dest, "op": "dl-1"})
	if got["size"].(float64) <= 0 || got["filename"] == "" {
		t.Fatalf("下载：%v", got)
	}
	if b, _ := os.ReadFile(dest); !bytes.Contains(b, []byte("customer_id")) || bytes.Count(b, []byte("\n")) < 2500 {
		t.Fatalf("导出内容：%.200s", b)
	}
	if _, err := c.WaitEvent(ctxT(t), "file.progress", after, func(p json.RawMessage) bool { return strings.Contains(string(p), `"finished":true`) }); err != nil {
		t.Fatal("下载结束应有进度事件")
	}
	// 同一个链接只能用一次
	if _, err := c.Call(ctxT(t), "file.download", map[string]any{"server": "local", "url": exp["url"], "dest": filepath.Join(dir, "again.csv")}); rpcErr(t, err).Code != "download_expired" {
		t.Fatalf("一次性链接第二次应失效：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "again.csv")); err == nil {
		t.Fatal("失败的下载不应留下文件")
	}
	// 返回文件流的接口：报告导出 Markdown
	md := filepath.Join(dir, "report.md")
	got = mustCall(t, c, "file.api_to_file", map[string]any{"server": "local", "path": "/api/v1/reports/" + seed.ReportID + "/export.md", "dest": md})
	if got["size"].(float64) <= 0 {
		t.Fatalf("报告导出：%v", got)
	}
	if b, _ := os.ReadFile(md); !bytes.Contains(b, []byte("|")) {
		t.Fatalf("报告导出内容：%.200s", b)
	}
}
