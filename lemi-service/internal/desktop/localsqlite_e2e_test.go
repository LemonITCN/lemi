package desktop_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
)

// 本机文件连接（docs/desktop.md §5.3）的端到端测试。

func sqliteFile(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('seed')`); err != nil {
		t.Fatal(err)
	}
}

func localConn(path string) map[string]any {
	return map[string]any{"name": filepath.Base(path), "driver": "sqlite", "params": map[string]any{"file_mode": "local_path", "path": path}}
}

// execSQL 在连接上开一个控制台会话执行，返回各条语句的结果。
func execSQL(t *testing.T, c *rpctest.Client, server, cid, sqlText string) []map[string]any {
	t.Helper()
	sess := api(t, c, server, "POST", "/api/v1/connections/"+cid+"/sessions", map[string]any{"db": "main"})
	sid, _ := sess["id"].(string)
	if sid == "" {
		t.Fatalf("开会话：%v", sess)
	}
	defer api(t, c, server, "DELETE", "/api/v1/sessions/"+sid, nil)
	res := api(t, c, server, "POST", "/api/v1/sessions/"+sid+"/execute", map[string]any{"sql": sqlText, "stop_on_error": false})
	var out []map[string]any
	for _, r := range res["results"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func TestLocalSQLiteFiles(t *testing.T) {
	dir := t.TempDir()
	c, _ := startCore(t, dir, nil)
	hello(t, c)
	ctx := ctxT(t)
	var seed desktop.SeedResult // 一个普通连接（上传的文件）做对照
	if err := c.CallInto(ctx, "selftest.seed", nil, &seed); err != nil {
		t.Fatal(err)
	}
	ws := seed.WorkspaceID
	files := t.TempDir()
	dbPath := filepath.Join(files, "shop.sqlite")
	sqliteFile(t, dbPath)
	realPath, _ := filepath.EvalSymlinks(dbPath)

	// 本机界面建本机文件连接：就地打开，不复制
	in := localConn(dbPath)
	in["folder"] = "私人文件"
	created := api(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/connections", in)
	cid, _ := created["id"].(string)
	params := created["params"].(map[string]any)
	if created["local_only"] != true || params["file_mode"] != "local_path" || params["path"] != realPath || created["reused"] != nil {
		t.Fatalf("新建本机文件连接：%v", created)
	}
	res := execSQL(t, c, "local", cid, "INSERT INTO t (v) VALUES ('from-lemi'); SELECT COUNT(*) FROM t; ATTACH DATABASE '"+filepath.ToSlash(filepath.Join(files, "x.db"))+"' AS x")
	if res[0]["error"] != nil && res[0]["error"] != "" || res[1]["rows"].([]any)[0].([]any)[0] != "2" {
		t.Fatalf("就地读写：%v", res)
	}
	if e, _ := res[2]["error"].(string); !strings.Contains(e, "ATTACH") {
		t.Fatalf("ATTACH 照旧禁止：%v", res[2])
	}
	direct, _ := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
	var n int
	_ = direct.QueryRow(`SELECT COUNT(*) FROM t WHERE v = 'from-lemi'`).Scan(&n)
	direct.Close()
	if n != 1 {
		t.Fatal("写入应直接落在原文件里")
	}
	// 同一个文件再打开：复用已有连接（包括经符号链接打开）
	again := api(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/connections", localConn(dbPath))
	if again["id"] != cid || again["reused"] != true {
		t.Fatalf("同一个文件应复用：%v", again)
	}
	if link := filepath.Join(files, "link.sqlite"); os.Symlink(dbPath, link) == nil {
		if again := api(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/connections", localConn(link)); again["id"] != cid {
			t.Fatalf("经符号链接打开同一个文件也应复用：%v", again)
		}
	}
	// 新建空库：界面先写一个空文件
	newPath := filepath.Join(files, "new.sqlite")
	mustCall(t, c, "file.write_text", map[string]any{"path": newPath, "text": ""})
	nc := api(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/connections", localConn(newPath))
	if res := execSQL(t, c, "local", nc["id"].(string), "CREATE TABLE a (x INTEGER)"); res[0]["error"] != nil && res[0]["error"] != "" {
		t.Fatalf("空文件应能当新库用：%v", res)
	}
	// 打开前的路径检查
	notDB := filepath.Join(files, "notes.txt")
	_ = os.WriteFile(notDB, []byte("this is not a database"), 0o644)
	inData := filepath.Join(dir, "copied.sqlite") // 客户端数据目录（含内核数据目录）里的文件
	sqliteFile(t, inData)
	checks := map[string]string{
		notDB:                                   "not_sqlite_file",
		files:                                   "sqlite_path_invalid",
		"shop.sqlite":                           "sqlite_path_invalid",
		filepath.Join(files, "missing.sqlite"):  "sqlite_file_missing",
		filepath.Join(dir, "kernel", "lemi.db"): "sqlite_path_forbidden",
		inData:                                  "sqlite_path_forbidden",
	}
	if evil := filepath.Join(files, "evil.sqlite"); os.Symlink(filepath.Join(dir, "kernel", "lemi.db"), evil) == nil {
		checks[evil] = "sqlite_path_forbidden"
	}
	for p, want := range checks {
		if e := apiErr(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/connections", localConn(p)); e.Code != want || e.Status != 400 {
			t.Errorf("打开 %s：%+v，应为 %s", p, e, want)
		}
	}

	// 对外服务的网络会话：看不见、用不了，也不能提交 local_path
	mustCall(t, c, "service.create_admin", map[string]any{"username": "boss", "password": adminPassword})
	st := mustCall(t, c, "service.set", map[string]any{"enabled": true, "listen": "127.0.0.1:0"})
	base := "http://" + st["address"].(string)
	nc2 := newNetClient(t, base)
	if code, body := nc2.do("POST", "/api/v1/auth/login", map[string]any{"username": "boss", "password": adminPassword}, nil); code != 200 || body["stage"] != "totp_setup" {
		t.Fatalf("网络登录：%d %v", code, body)
	}
	_, begin := nc2.do("POST", "/api/v1/auth/totp/begin", nil, nil)
	if code, _ := nc2.do("POST", "/api/v1/auth/totp/confirm", map[string]any{"code": auth.CodeAt(begin["secret"].(string), time.Now())}, nil); code != 200 {
		t.Fatal("绑定两步验证失败")
	}
	code, list := nc2.do("GET", "/api/v1/workspaces/"+ws+"/connections", nil, nil)
	b, _ := json.Marshal(list)
	if code != 200 || !strings.Contains(string(b), seed.ConnectionID) || strings.Contains(string(b), cid) || strings.Contains(string(b), "私人文件") {
		t.Fatalf("网络会话的连接列表不应有本机文件连接（连文件夹名也不露）：%d %s", code, b)
	}
	_, missing := nc2.do("GET", "/api/v1/connections/"+ids.New(), nil, nil)
	for _, p := range []string{"/api/v1/connections/" + cid, "/api/v1/connections/" + cid + "/nav", "/api/v1/connections/" + cid + "/server"} {
		code, body := nc2.do("GET", p, nil, nil)
		if code != 404 || errCode(body) != errCode(missing) {
			t.Fatalf("网络会话按 ID 访问应与不存在一样：%s %d %v", p, code, body)
		}
	}
	if code, _ := nc2.do("PUT", "/api/v1/connections/"+cid, localConn(dbPath), nil); code != 404 {
		t.Fatalf("网络会话不能修改：%d", code)
	}
	for _, p := range []string{"/api/v1/workspaces/" + ws + "/connections", "/api/v1/workspaces/" + ws + "/connections/test"} {
		if code, body := nc2.do("POST", p, localConn(dbPath), nil); code != 403 || errCode(body) != "local_only_forbidden" {
			t.Fatalf("网络提交 local_path 应拒绝：%s %d %v", p, code, body)
		}
	}

	// 审计：网络会话（实例管理员）检索与导出都看不到它的记录，本机界面看得到
	deadline := time.Now().Add(10 * time.Second)
	for {
		all, _ := json.Marshal(api(t, c, "local", "GET", "/api/v1/admin/audit?limit=500", nil))
		if strings.Contains(string(all), cid) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("本机界面的审计应有本机文件连接的记录")
		}
		time.Sleep(200 * time.Millisecond)
	}
	_, aud := nc2.do("GET", "/api/v1/admin/audit?limit=500", nil, nil)
	ab, _ := json.Marshal(aud)
	if strings.Contains(string(ab), cid) || !strings.Contains(string(ab), "sql") {
		t.Fatalf("网络会话的审计不应有本机文件连接的记录：%s", ab)
	}
	if resp, err := nc2.c.Get(base + "/api/v1/admin/audit/export.csv"); err != nil {
		t.Fatal(err)
	} else {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(b), cid) {
			t.Fatalf("网络会话导出的审计不应有本机文件连接的记录：%d", resp.StatusCode)
		}
	}

	// MCP：可授权的连接里没有它；授权里硬塞进去也看不见
	choices := api(t, c, "local", "GET", "/api/v1/me/mcp/choices?workspace="+ws, nil)
	cb, _ := json.Marshal(choices)
	if !strings.Contains(string(cb), seed.ConnectionID) || strings.Contains(string(cb), cid) {
		t.Fatalf("MCP 可授权的连接：%s", cb)
	}
	if e := apiErr(t, c, "local", "POST", "/api/v1/me/mcp/tokens", map[string]any{"name": "t", "workspace_id": ws, "levels": map[string]any{cid: "read"}}); e.Status != 400 {
		t.Fatalf("不能给本机文件连接建 MCP 令牌：%+v", e)
	}
	tok := api(t, c, "local", "POST", "/api/v1/me/mcp/tokens", map[string]any{"name": "t", "workspace_id": ws, "levels": map[string]any{seed.ConnectionID: "read"}})
	grantID := tok["grant"].(map[string]any)["id"].(string)
	kdb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "kernel", "lemi.db"))+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := json.Marshal(map[string]string{seed.ConnectionID: "read", cid: "read"})
	if _, err := kdb.Exec(`UPDATE mcp_grants SET levels = ? WHERE id = ?`, string(forged), grantID); err != nil {
		t.Fatal(err)
	}
	kdb.Close()
	out := mcpCall(t, base, tok["token"].(string), "list_connections", map[string]any{})
	if !strings.Contains(out, seed.ConnectionID) || strings.Contains(out, cid) {
		t.Fatalf("MCP 不应看见本机文件连接：%s", out)
	}
	out = mcpCall(t, base, tok["token"].(string), "run_query", map[string]any{"connection_id": cid, "sql": "SELECT 1"})
	if !strings.Contains(out, "不存在或对智能体不可见") {
		t.Fatalf("MCP 按 ID 也用不了：%s", out)
	}

	// 定时智能体任务：不能选它
	task := func(conn string) map[string]any {
		return map[string]any{"name": "日报", "schedule": map[string]any{"kind": "manual"}, "prompt": "统计一下", "model": seed.ModelRef, "connections": map[string]any{conn: "read"}}
	}
	if e := apiErr(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/agent-tasks", task(cid)); e.Status != 400 || !strings.Contains(e.Message, "不存在") {
		t.Fatalf("定时任务不能用本机文件连接：%+v", e)
	}
	api(t, c, "local", "POST", "/api/v1/workspaces/"+ws+"/agent-tasks", task(seed.ConnectionID))

	// 本机界面里照常可用：健康检查列表里有它
	health := api(t, c, "local", "GET", "/api/v1/workspaces/"+ws+"/health", nil)
	hb, _ := json.Marshal(health)
	if !strings.Contains(string(hb), cid) {
		t.Fatalf("本机的健康检查应包含本机文件连接：%s", hb)
	}
	mustCall(t, c, "service.set", map[string]any{"enabled": false})
}

// TestServerRejectsLocalPath 服务器版（lemi serve）不受影响：提交 local_path 一律拒绝；万一库里有这种连接，谁都看不见。
func TestServerRejectsLocalPath(t *testing.T) {
	rk := startRemote(t, false)
	c, _ := startCore(t, t.TempDir(), nil)
	hello(t, c)
	id := addServer(t, c, rk.url)
	loginAdmin(t, c, id)
	ws := api(t, c, id, "GET", "/api/v1/workspaces", nil)["workspaces"].([]any)[0].(map[string]any)["id"].(string)
	p := filepath.Join(t.TempDir(), "a.sqlite")
	sqliteFile(t, p)
	if e := apiErr(t, c, id, "POST", "/api/v1/workspaces/"+ws+"/connections", localConn(p)); e.Code != "local_only_forbidden" || e.Status != 403 {
		t.Fatalf("服务器版应拒绝 local_path：%+v", e)
	}
	up := mustCall(t, c, "file.upload", map[string]any{"server": id, "path": "/api/v1/workspaces/" + ws + "/sqlite-files", "file": p})
	conn := api(t, c, id, "POST", "/api/v1/workspaces/"+ws+"/connections", map[string]any{"name": "a", "driver": "sqlite", "params": map[string]any{"file": up["ref"]}})
	if conn["local_only"] != false {
		t.Fatalf("普通连接：%v", conn)
	}
	if _, err := rk.app.Store.Exec(context.Background(), `UPDATE connections SET local_only = 1 WHERE id = ?`, conn["id"]); err != nil {
		t.Fatal(err)
	}
	if e := apiErr(t, c, id, "GET", "/api/v1/connections/"+conn["id"].(string), nil); e.Status != 404 {
		t.Fatalf("服务器上没有本机所有者，本机文件连接谁都看不见：%+v", e)
	}
}

// mcpCall 用访问令牌调一个 MCP 工具（有会话的旧协议），返回结果的 JSON 文本。
func mcpCall(t *testing.T, base, token, tool string, args map[string]any) string {
	t.Helper()
	post := func(session, body string) (http.Header, string) {
		req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
			req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			sc := bufio.NewScanner(resp.Body)
			sc.Buffer(make([]byte, 1<<20), 8<<20)
			for sc.Scan() {
				if line := sc.Text(); strings.HasPrefix(line, "data:") {
					return resp.Header, strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				}
			}
			return resp.Header, ""
		}
		b, _ := io.ReadAll(resp.Body)
		return resp.Header, string(b)
	}
	hdr, _ := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	sid := hdr.Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("MCP initialize 没有返回会话")
	}
	post(sid, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	_, out := post(sid, string(b))
	return out
}
