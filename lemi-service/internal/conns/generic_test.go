package conns

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/drivertest/memdoc"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

// 用内存文档驱动（drivertest/memdoc）经 HTTP 验证通用路径：对象树、控制台、表格浏览与编辑、结构、补全、导入导出、
// 通用监控与账号、对象管理动作、连接池键。

type api struct {
	t    *testing.T
	base string
	tok  string
	csrf string
}

func (c *api) raw(method, path string, body io.Reader, ctype string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, body)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-Lemi-CSRF", c.csrf)
	req.AddCookie(&http.Cookie{Name: web.SessionCookie, Value: c.tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *api) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	code, raw := c.raw(method, "/api/v1"+path, r, "application/json")
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return code, out
}

// ok 要求 200 并返回响应体。
func (c *api) ok(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, path, code, out)
	}
	return out
}

type httpFixture struct {
	*fixture
	login func(u *accounts.User) *api
	st    *store.Store
}

func setupHTTP(t *testing.T) *httpFixture {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(make([]byte, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	set := settings.New(st)
	owner := &accounts.User{Username: "owner", PasswordHash: "x"}
	viewer := &accounts.User{Username: "viewer", PasswordHash: "x"}
	for _, u := range []*accounts.User{owner, viewer} {
		if err := acc.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := acc.CreateWorkspace(ctx, "测试", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	acc.SetMember(ctx, ws.ID, viewer.ID, accounts.WSViewer)
	os.MkdirAll(filepath.Join(dir, "sqlite"), 0o700)
	s := New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { s.Close() })
	dl := downloads.New()
	Downloads = dl
	TmpDir = filepath.Join(dir, "tmp")
	ath := auth.New(st, acc, set, box)
	srv := web.NewServer(web.Deps{Log: log, Cfg: &config.Config{DataDir: dir}, Store: st, Auth: ath, Accounts: acc, Settings: set,
		Audit: au, Hub: realtime.New(log), Box: box, Started: time.Now(), SetupToken: func() string { return "" }, OnSetupDone: func() {}})
	srv.AddMount(dl.Routes)
	srv.AddMount(s.Routes)
	srv.AddMount(s.DumpRoutes)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	login := func(u *accounts.User) *api {
		tok, sess, err := ath.CreateSession(ctx, u, auth.StageDone, "127.0.0.1", "test")
		if err != nil {
			t.Fatal(err)
		}
		return &api{t: t, base: ts.URL, tok: tok, csrf: sess.CSRF}
	}
	return &httpFixture{fixture: &fixture{s: s, owner: owner, viewer: viewer, ws: ws.ID, dir: dir}, login: login, st: st}
}

// memConn 建一个 memdoc 连接（存储名唯一，测试之间不共享数据）。
func (f *httpFixture) memConn(t *testing.T, params map[string]any) (*Connection, *memdoc.Store) {
	t.Helper()
	name := "s-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + time.Now().Format("150405.000000000")
	p := map[string]any{"store": name}
	for k, v := range params {
		p[k] = v
	}
	c, err := f.s.Create(context.Background(), f.ws, f.owner.ID, &Input{Name: "文档库", Driver: "memdoc", Params: p, AIAllow: nil})
	if err != nil {
		t.Fatal(err)
	}
	st := memdoc.Get(name)
	st.Seed("main", "app", "users",
		map[string]any{"_id": map[string]any{"$oid": "000000000000000000000001"}, "name": "alice", "age": 30.0, "address": map[string]any{"city": "上海"}},
		map[string]any{"_id": map[string]any{"$oid": "000000000000000000000002"}, "name": "bob", "age": 17.0},
		map[string]any{"_id": map[string]any{"$oid": "000000000000000000000003"}, "name": "carol", "age": 45.0, "vip": true},
	)
	st.Seed("main", "app", "orders", map[string]any{"item": "book", "qty": 2.0})
	st.Seed("other", "logs", "events", map[string]any{"msg": "hi"})
	return c, st
}

func rowsOf(t *testing.T, res map[string]any) []any {
	t.Helper()
	rows, _ := res["rows"].([]any)
	return rows
}

func TestGenericDriverHTTP(t *testing.T) {
	f := setupHTTP(t)
	c, st := f.memConn(t, nil)
	owner, viewer := f.login(f.owner), f.login(f.viewer)
	base := "/connections/" + c.ID

	// 驱动描述：补全了 model / levels / console
	drv := owner.ok("GET", "/drivers", nil)
	found := false
	for _, d := range drv["drivers"].([]any) {
		m := d.(map[string]any)
		switch m["id"] {
		case "memdoc":
			found = true
			if m["model"] != "document" || m["query_language"] != "memdoc" || m["levels"].(map[string]any)["catalog"] != "实例" {
				t.Fatalf("memdoc 描述不对：%v", m)
			}
		case "mysql":
			if m["model"] != "relational" || m["console"].(map[string]any)["language"] != "sql:mysql" || len(m["methods"].([]any)) != 2 {
				t.Fatalf("mysql 描述不对：%v", m)
			}
		}
	}
	if !found {
		t.Fatal("驱动列表里没有 memdoc")
	}

	// 对象树：根层 → 库；库 → 集合（过滤、分页）；catalog 参数切换到另一组数据
	nav := owner.ok("GET", base+"/nav", nil)
	nodes := nav["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "app" || nodes[0].(map[string]any)["kind"] != "database" {
		t.Fatalf("根层应只有库 app：%v", nav)
	}
	path, _ := json.Marshal(nodes[0].(map[string]any)["path"])
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(path))+"&limit=1", nil)
	nodes = nav["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "orders" || nav["next_cursor"] == "" {
		t.Fatalf("分页第一页应是 orders 且有 next_cursor：%v", nav)
	}
	n0 := nodes[0].(map[string]any)
	if n0["open"] != "data" || n0["ref"].(map[string]any)["table"] != "orders" || !strings.Contains(strings.Join(strs(n0["actions"]), ","), "drop") {
		t.Fatalf("集合节点不对：%v", n0)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(path))+"&limit=1&cursor="+nav["next_cursor"].(string), nil)
	if nodes = nav["nodes"].([]any); len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "users" {
		t.Fatalf("分页第二页应是 users：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(path))+"&filter=ORD", nil)
	if nodes = nav["nodes"].([]any); len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "orders" {
		t.Fatalf("名称过滤不对：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?catalog=other", nil)
	if nodes = nav["nodes"].([]any); len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "logs" || nodes[0].(map[string]any)["ref"].(map[string]any)["catalog"] != "other" {
		t.Fatalf("catalog=other 应看到库 logs：%v", nav)
	}
	if code, _ := owner.do("GET", base+"/nav?path=%5B%22nope%22%5D", nil); code != 404 {
		t.Fatalf("不存在的路径应 404，实际 %d", code)
	}
	// 关系库专用接口对文档库给出明确错误
	if code, _ := owner.do("GET", base+"/databases", nil); code != 400 {
		t.Fatalf("/databases 对文档库应 400，实际 %d", code)
	}

	// 控制台：text 字段，多条语句按语言切分，doc / text 两种结果，结果集续取与整篇文档
	sess := owner.ok("POST", base+"/sessions", map[string]any{"db": "app"})
	sid := sess["id"].(string)
	if sess["language"] != "memdoc" || sess["model"] != "document" || sess["read_only"] != false {
		t.Fatalf("会话描述不对：%v", sess)
	}
	ex := owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "ping\n# 注释\nstats\nfind users {\"age\": {\"$gte\": 18}}", "max_rows": 1})
	results := ex["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("应执行 3 条：%v", ex)
	}
	if r0 := results[0].(map[string]any); r0["kind"] != "text" || r0["text"] != "PONG" {
		t.Fatalf("ping 应返回 text：%v", r0)
	}
	if r1 := results[1].(map[string]any); r1["kind"] != "doc" || r1["doc"].(map[string]any)["collections"].(float64) != 2 {
		t.Fatalf("stats 应返回 doc：%v", r1)
	}
	r2 := results[2].(map[string]any)
	if r2["kind"] != "rows" || r2["model"] != "document" || len(rowsOf(t, r2)) != 1 || r2["has_more"] != true {
		t.Fatalf("find 首批 1 行且还有更多：%v", r2)
	}
	cols := r2["columns"].([]any)
	if cols[0].(map[string]any)["name"] != "_id" {
		t.Fatalf("_id 应在第一列：%v", cols)
	}
	row0 := rowsOf(t, r2)[0].([]any)
	col := func(name string) int {
		for i, c := range cols {
			if c.(map[string]any)["name"] == name {
				return i
			}
		}
		t.Fatalf("没有列 %s：%v", name, cols)
		return -1
	}
	if id, ok := row0[0].(map[string]any); !ok || id["$ext"] != "ObjectId" || id["v"] != "000000000000000000000001" {
		t.Fatalf("_id 应编码为 $ext ObjectId：%v", row0[0])
	}
	if age, ok := row0[col("age")].(map[string]any); !ok || age["$json"].(float64) != 30 {
		t.Fatalf("数字字段应编码为 $json：%v", row0)
	}
	if addr, ok := row0[col("address")].(map[string]any); !ok || addr["$json"].(map[string]any)["city"] != "上海" {
		t.Fatalf("子文档应编码为 $json：%v", row0)
	}
	fetch := owner.ok("POST", "/sessions/"+sid+"/fetch", map[string]any{"n": 10})
	frows := fetch["rows"].([]any)
	if len(frows) != 1 || fetch["has_more"] != false {
		t.Fatalf("续取应得到剩下 1 行：%v", fetch)
	}
	// carol 没有 address 字段：$none；有 vip 字段但不在首批的列里
	if none, ok := frows[0].([]any)[col("address")].(map[string]any); !ok || none["$none"] != true {
		t.Fatalf("缺少的字段应为 $none：%v", frows[0])
	}
	doc := owner.ok("GET", "/sessions/"+sid+"/document?row=1", nil)["document"].(map[string]any)
	if doc["vip"].(map[string]any)["$json"] != true || doc["name"] != "carol" {
		t.Fatalf("整篇文档应包含首批列以外的字段：%v", doc)
	}
	// 旧字段名 sql 继续接受；解释计划
	ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"sql": "count users {}"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "text" || r["text"] != "3" {
		t.Fatalf("count 应返回 3：%v", r)
	}
	expl := owner.ok("POST", "/sessions/"+sid+"/explain", map[string]any{"text": "find users {}"})
	if expl["format"] != "json" {
		t.Fatalf("执行计划格式不对：%v", expl)
	}
	// 一律禁止的命令不执行
	ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "shutdown"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "error" || !strings.Contains(r["error"].(string), "安全") {
		t.Fatalf("shutdown 应被拒绝：%v", r)
	}
	owner.ok("DELETE", "/sessions/"+sid, nil)

	// 查看者：只读会话按分类拒绝写命令
	vs := viewer.ok("POST", base+"/sessions", map[string]any{"db": "app"})
	if vs["read_only"] != true {
		t.Fatalf("查看者的会话应只读：%v", vs)
	}
	ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": "insert users {\"name\": \"x\"}"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "error" {
		t.Fatalf("只读会话不能写：%v", r)
	}
	if st.Count("main", "app", "users") != 3 {
		t.Fatal("只读会话的写命令不应生效")
	}

	// 表格浏览：where 为过滤器 JSON、order_by 为排序 JSON；精确计数
	data := owner.ok("POST", base+"/data/query", map[string]any{"db": "app", "table": "users", "where": `{"age": {"$gt": 18}}`, "order_by": `{"age": -1}`, "limit": 10})
	res := data["result"].(map[string]any)
	rows := rowsOf(t, res)
	nameIdx := -1
	for i, c := range res["columns"].([]any) {
		if c.(map[string]any)["name"] == "name" {
			nameIdx = i
		}
	}
	if len(rows) != 2 || nameIdx < 0 || rows[0].([]any)[nameIdx] != "carol" || res["editable"].(map[string]any)["ok"] != true || res["model"] != "document" {
		t.Fatalf("浏览结果不对：%v", res)
	}
	vdata := viewer.ok("POST", base+"/data/query", map[string]any{"db": "app", "table": "users"})
	if vdata["result"].(map[string]any)["editable"].(map[string]any)["ok"] != false {
		t.Fatal("查看者看到的表格不应可编辑")
	}
	cnt := owner.ok("POST", base+"/data/count", map[string]any{"db": "app", "table": "users", "where": `{"age": {"$lt": 18}}`})
	if cnt["count"].(float64) != 1 {
		t.Fatalf("计数不对：%v", cnt)
	}
	if code, _ := owner.do("POST", base+"/data/query", map[string]any{"db": "app", "table": "users", "where": `{bad`}); code != 400 {
		t.Fatalf("错误的过滤器应 400，实际 %d", code)
	}

	// 表格编辑：预览、修改（$none 删字段）、新增、删除；乐观并发冲突整体回滚；查看者不能提交
	alice := map[string]any{"_id": map[string]any{"$ext": "ObjectId", "v": "000000000000000000000001"}}
	changes := []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "alice2", "address": map[string]any{"$none": true}}, "old": map[string]any{"name": "alice"}},
		{"op": "insert", "values": map[string]any{"name": "dave", "age": map[string]any{"$json": 20}}},
		{"op": "delete", "key": map[string]any{"_id": map[string]any{"$ext": "ObjectId", "v": "000000000000000000000002"}}},
	}
	pv := owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": changes, "dry_run": true})
	if len(pv["statements"].([]any)) != 3 || st.Count("main", "app", "users") != 3 {
		t.Fatalf("预览不应执行：%v", pv)
	}
	if code, _ := viewer.do("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": changes}); code != 403 {
		t.Fatalf("查看者提交应 403，实际 %d", code)
	}
	ap := owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": changes})
	if ap["failed_at"].(float64) != -1 || ap["applied"].(float64) != 3 || ap["atomic"] != true {
		t.Fatalf("提交结果不对：%v", ap)
	}
	if d := st.Doc("main", "app", "users", "000000000000000000000001"); d["name"] != "alice2" || d["address"] != nil {
		t.Fatalf("修改没有生效或 $none 没有删字段：%v", d)
	}
	if st.Count("main", "app", "users") != 3 {
		t.Fatal("一增一删后应仍是 3 篇")
	}
	conflict := []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "z"}, "old": map[string]any{"name": "alice"}},
	}
	ap = owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": conflict})
	if ap["failed_at"].(float64) != 0 || !strings.Contains(ap["error"].(string), "已被别人修改") {
		t.Fatalf("旧值不符应报冲突：%v", ap)
	}
	// 取完整值
	cell := owner.ok("POST", base+"/data/cell", map[string]any{"db": "app", "table": "users", "column": "name", "key": alice})
	if cell["value"] != "alice2" {
		t.Fatalf("取完整值不对：%v", cell)
	}

	// 结构：CollectionInfo；补全：集合 → 字段
	ci := owner.ok("GET", base+"/databases/app/tables/users", nil)
	if ci["kind"] != "collection" || ci["name"] != "users" || len(ci["indexes"].([]any)) != 1 {
		t.Fatalf("结构不对：%v", ci)
	}
	idx := ci["indexes"].([]any)[0].(map[string]any)
	if idx["keys"].(map[string]any)["_id"].(float64) != 1 {
		t.Fatalf("索引键不对：%v", idx)
	}
	var nameField map[string]any
	for _, fl := range ci["fields"].([]any) {
		if fl.(map[string]any)["name"] == "name" {
			nameField = fl.(map[string]any)
		}
	}
	if nameField == nil || nameField["types"].(map[string]any)["string"].(float64) != 1 {
		t.Fatalf("字段类型分布不对：%v", ci["fields"])
	}
	comp := owner.ok("GET", base+"/databases/app/completion", nil)
	if fields := strs(comp["tables"].(map[string]any)["users"]); len(fields) == 0 || fields[0] != "_id" {
		t.Fatalf("补全不对：%v", comp)
	}

	// 设计器：先预览后执行（新建索引）
	spec := map[string]any{"indexes": []any{map[string]any{"name": "age_1", "keys": map[string]any{"age": 1}}}}
	dz := owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "users", "spec": spec})
	if len(dz["statements"].([]any)) != 1 || !strings.Contains(dz["statements"].([]any)[0].(string), "createIndex") {
		t.Fatalf("设计器预览不对：%v", dz)
	}
	if code, _ := viewer.do("POST", base+"/designer", map[string]any{"db": "app", "table": "users", "spec": spec, "execute": true}); code != 403 {
		t.Fatalf("查看者执行设计应 403，实际 %d", code)
	}
	dz = owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "users", "spec": spec, "execute": true})
	if dz["applied"].(float64) != 1 || dz["failed_at"].(float64) != -1 {
		t.Fatalf("设计器执行不对：%v", dz)
	}
	if ci = owner.ok("GET", base+"/databases/app/tables/users", nil); len(ci["indexes"].([]any)) != 2 {
		t.Fatalf("执行后应有 2 个索引：%v", ci)
	}

	// 对象管理动作：改名（预览 → 执行）；危险动作要写权限
	act := owner.ok("POST", base+"/actions", map[string]any{"action": "rename", "db": "app", "table": "orders", "params": map[string]any{"new_name": "orders2"}})
	if len(act["statements"].([]any)) != 1 || st.Count("main", "app", "orders") != 1 {
		t.Fatalf("改名预览不应执行：%v", act)
	}
	if code, _ := viewer.do("POST", base+"/actions", map[string]any{"action": "drop", "db": "app", "table": "orders", "execute": true}); code != 403 {
		t.Fatalf("查看者删集合应 403，实际 %d", code)
	}
	owner.ok("POST", base+"/actions", map[string]any{"action": "rename", "db": "app", "table": "orders", "params": map[string]any{"new_name": "orders2"}, "execute": true})
	if st.Count("main", "app", "orders") != -1 || st.Count("main", "app", "orders2") != 1 {
		t.Fatal("改名没有生效")
	}
	if code, _ := owner.do("POST", base+"/actions", map[string]any{"action": "flush", "db": "app"}); code != 400 {
		t.Fatalf("不支持的动作应 400，实际 %d", code)
	}

	// 通用监控：分区元数据（管理分区只给管理者）、取数、行动作
	ms := owner.ok("GET", base+"/monitor", nil)
	if ms["generic"] != true || len(ms["sections"].([]any)) != 3 {
		t.Fatalf("监控分区不对：%v", ms)
	}
	vms := viewer.ok("GET", base+"/monitor", nil)
	if len(vms["sections"].([]any)) != 2 {
		t.Fatalf("查看者不应看到会话分区：%v", vms)
	}
	md := owner.ok("GET", base+"/monitor/status", nil)
	if md["data"].(map[string]any)["values"].(map[string]any)["docs"] == nil {
		t.Fatalf("状态取数不对：%v", md)
	}
	if code, _ := viewer.do("GET", base+"/monitor/processes", nil); code != 403 {
		t.Fatalf("查看者看会话列表应 403，实际 %d", code)
	}
	ks := owner.ok("POST", base+"/sessions", map[string]any{"db": "app"})
	procs := owner.ok("GET", base+"/monitor/processes", nil)["data"].(map[string]any)["rows"].([]any)
	if len(procs) == 0 {
		t.Fatal("会话列表不应为空")
	}
	owner.ok("POST", base+"/monitor/action", map[string]any{"section": "processes", "action": "kill", "id": ks["id"]})
	if code, _ := owner.do("POST", base+"/monitor/action", map[string]any{"section": "processes", "action": "bogus", "id": "x"}); code != 400 {
		t.Fatalf("未声明的动作应 400，实际 %d", code)
	}

	// 通用账号：列表、详情、新建（口令打码）
	st.AddAccount("reader", "read")
	acc := owner.ok("GET", base+"/accounts", nil)
	if len(acc["accounts"].([]any)) != 1 || acc["info"].(map[string]any)["key"].([]any)[0] != "user" {
		t.Fatalf("账号列表不对：%v", acc)
	}
	det := owner.ok("GET", base+"/accounts/detail?key="+url.QueryEscape(`{"user":"reader"}`), nil)
	if len(det["lines"].([]any)) != 1 {
		t.Fatalf("账号详情不对：%v", det)
	}
	plan := owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "create", "params": map[string]any{"user": "u2", "password": "s3cret-pass"}, "execute": true})
	if b, _ := json.Marshal(plan); strings.Contains(string(b), "s3cret") || plan["applied"].(float64) != 1 {
		t.Fatalf("账号操作结果不对或泄露了口令：%v", plan)
	}
	if code, _ := viewer.do("GET", base+"/accounts", nil); code != 403 {
		t.Fatalf("查看者看账号应 403，实际 %d", code)
	}
}

func strs(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestGenericExportImport(t *testing.T) {
	f := setupHTTP(t)
	c, st := f.memConn(t, nil)
	owner := f.login(f.owner)
	base := "/connections/" + c.ID

	// 整个集合导出为 NDJSON：$ext 写成 Extended JSON，$none 的字段省略
	ex := owner.ok("POST", base+"/export", map[string]any{"db": "app", "table": "users", "format": "ndjson"})
	code, body := owner.raw("GET", ex["url"].(string), nil, "")
	if code != 200 {
		t.Fatalf("下载失败：%d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"_id":{"$oid":"000000000000000000000001"}`) || !strings.Contains(lines[0], `"address":{"city":"上海"}`) {
		t.Fatalf("NDJSON 不对：%s", body)
	}
	if strings.Contains(lines[1], "address") {
		t.Fatalf("没有的字段不应导出：%s", lines[1])
	}
	// 查询结果导出为 CSV；SQL 格式不支持
	ex = owner.ok("POST", base+"/export", map[string]any{"db": "app", "text": `find users {"age": {"$gt": 18}}`, "format": "csv"})
	_, body = owner.raw("GET", ex["url"].(string), nil, "")
	if !strings.Contains(string(body), "_id,address,age,name") || strings.Count(string(body), "\n") != 3 {
		t.Fatalf("CSV 不对：%s", body)
	}
	if code, _ := owner.do("POST", base+"/export", map[string]any{"db": "app", "table": "users", "format": "sql"}); code != 400 {
		t.Fatalf("文档库导出 SQL 应 400，实际 %d", code)
	}
	if code, _ := owner.do("POST", base+"/export", map[string]any{"db": "app", "text": "insert users {}", "format": "json"}); code != 400 {
		t.Fatalf("写命令不能导出，实际 %d", code)
	}

	// 导入 JSON 数组：数字、布尔、子文档保持类型
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "docs.json")
	fw.Write([]byte(`[{"name": "eve", "age": 22, "tags": ["a"], "ok": true}, {"name": "frank", "age": 33}]`))
	mw.Close()
	code, raw := owner.raw("POST", "/api/v1"+base+"/import/preview", &buf, mw.FormDataContentType())
	if code != 200 {
		t.Fatalf("导入预览失败：%d %s", code, raw)
	}
	var pv map[string]any
	json.Unmarshal(raw, &pv)
	if pv["format"] != "json" || len(pv["docs"].([]any)) != 2 || len(pv["fields"].([]any)) != 4 {
		t.Fatalf("导入预览不对：%v", pv)
	}
	res := owner.ok("POST", base+"/import/run", map[string]any{"import_id": pv["import_id"], "db": "app", "table": "people"})
	if res["inserted"].(float64) != 2 || st.Count("main", "app", "people") != 2 {
		t.Fatalf("导入结果不对：%v", res)
	}
	data := owner.ok("POST", base+"/data/query", map[string]any{"db": "app", "table": "people", "where": `{"age": {"$gt": 30}}`})
	if rows := rowsOf(t, data["result"].(map[string]any)); len(rows) != 1 {
		t.Fatalf("导入后数字应能比较（类型保持）：%v", data)
	}
}

func TestPoolKeysByCatalog(t *testing.T) {
	f := setupHTTP(t)
	ctx := context.Background()
	c, st := f.memConn(t, map[string]any{"ro_user": "reader"})
	s := f.s
	// 默认 catalog（空、写出默认名 main）是同一个池
	k1 := s.KeyFor(c, "", false)
	k2 := s.KeyFor(c, "main", false)
	if k1 != k2 || k1.Catalog != "" {
		t.Fatalf("默认 catalog 应归一为空：%+v %+v", k1, k2)
	}
	if k3 := s.KeyFor(c, "other", false); k3.Catalog != "other" || k3 == k1 {
		t.Fatalf("别的 catalog 应是另一个池：%+v", k3)
	}
	if k4 := s.KeyFor(c, "", true); !k4.ReadOnly {
		t.Fatalf("驱动要求时只读会话应单独建池：%+v", k4)
	}
	for _, cat := range []string{"", "main", "other", "other"} {
		conn, _, err := s.OpenAt(ctx, c, cat, false)
		if err != nil {
			t.Fatal(err)
		}
		want := "main"
		if cat == "other" {
			want = "other"
		}
		if got := conn.(*memdoc.Conn).Catalog(); got != want {
			t.Fatalf("catalog %q 打开的池在 %q 上", cat, got)
		}
	}
	if _, _, err := s.OpenAt(ctx, c, "", true); err != nil {
		t.Fatal(err)
	}
	opens := st.Opens()
	if len(opens) != 3 {
		t.Fatalf("应打开 3 个池（默认、other、只读），实际 %+v", opens)
	}
	if keys := s.PoolKeys(c.ID); len(keys) != 3 {
		t.Fatalf("池表里应有 3 个键：%+v", keys)
	}
	// 只读会话用只读池；读写会话用默认池
	cs, err := s.OpenConsoleAt(ctx, f.owner, c, LevelManage, Target{Database: "app"}, "ui", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !cs.pool.ReadOnly || cs.Catalog != "" {
		t.Fatalf("只读会话的池键不对：%+v", cs.pool)
	}
	s.CloseConsole(cs.ID)
	cs, err = s.OpenConsoleAt(ctx, f.owner, c, LevelManage, Target{Catalog: "other", Database: "logs"}, "ui", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if cs.pool.ReadOnly || cs.Catalog != "other" {
		t.Fatalf("读写会话的池键不对：%+v", cs.pool)
	}
	res := s.Exec(ctx, cs, "find events {}", ExecOptions{})
	if len(res) != 1 || res[0].Kind != "rows" || len(res[0].Rows) != 1 {
		t.Fatalf("catalog=other 的会话应查到 events：%+v", res)
	}
	s.CloseConsole(cs.ID)
	// 改配置：这个连接的全部池作废
	in := &Input{Name: c.Name, Driver: "memdoc", Params: map[string]any{"store": "x-" + c.ID}}
	if err := s.Update(ctx, c, in); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if keys := s.PoolKeys(c.ID); len(keys) != 0 {
		t.Fatalf("改配置后应关闭全部池：%+v", keys)
	}
	// 没有 catalog 层的驱动忽略 catalog（SQLite 不会因为请求里带了 catalog 多开池）
	sq := f.fixture.sqliteConnIn(t, filepath.Join(f.dir, "sqlite"), "a.db")
	if k := s.KeyFor(sq, "whatever", true); k.Catalog != "" || k.ReadOnly {
		t.Fatalf("SQLite 的池键应忽略 catalog 与只读：%+v", k)
	}
}

// sqliteConnIn 在 dir 里建一个 SQLite 文件并创建上传类连接（白名单为空时用上传目录）。
func (f *fixture) sqliteConnIn(t *testing.T, dir, file string) *Connection {
	t.Helper()
	id := "abc" + strings.ToLower(strings.ReplaceAll(file, ".", ""))
	path := filepath.Join(dir, id+".db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := f.s.Create(context.Background(), f.ws, f.owner.ID, &Input{Name: "s", Driver: "sqlite", Params: map[string]any{"file": "upload:" + id}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSQLNavHTTP(t *testing.T) {
	f := setupHTTP(t)
	owner := f.login(f.owner)
	c := f.fixture.sqliteConnIn(t, filepath.Join(f.dir, "sqlite"), "n.db")
	ctx := context.Background()
	cs, err := f.s.OpenConsole(ctx, f.owner, c, LevelManage, "", "ui", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Exec(ctx, cs, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT); CREATE VIEW v AS SELECT * FROM users; CREATE TRIGGER trg AFTER INSERT ON users BEGIN SELECT 1; END;", ExecOptions{StopOnError: true})
	f.s.CloseConsole(cs.ID)
	base := "/connections/" + c.ID
	nav := owner.ok("GET", base+"/nav", nil)
	nodes := nav["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "main" {
		t.Fatalf("SQLite 根层应只有 main：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["main"]`), nil)
	nodes = nav["nodes"].([]any)
	var groups []string
	for _, n := range nodes {
		m := n.(map[string]any)
		groups = append(groups, m["group"].(string))
		if m["kind"] != "folder" || len(m["children"].([]any)) != int(m["count"].(float64)) {
			t.Fatalf("分组文件夹应带 children 与 count：%v", m)
		}
	}
	if strings.Join(groups, ",") != "tables,views,triggers" {
		t.Fatalf("分组顺序不对：%v", groups)
	}
	leaf := nodes[0].(map[string]any)["children"].([]any)[0].(map[string]any)
	if leaf["name"] != "users" || leaf["open"] != "data" || leaf["ref"].(map[string]any)["db"] != "main" || leaf["ref"].(map[string]any)["type"] != "table" {
		t.Fatalf("表节点不对：%v", leaf)
	}
	trg := nodes[2].(map[string]any)["children"].([]any)[0].(map[string]any)
	if trg["open"] != "ddl" {
		t.Fatalf("触发器双击应打开 DDL：%v", trg)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["main","views"]`), nil)
	if nodes = nav["nodes"].([]any); len(nodes) != 1 || nodes[0].(map[string]any)["name"] != "v" {
		t.Fatalf("展开视图分组不对：%v", nav)
	}
	// 控制台会话描述带语言
	sess := owner.ok("POST", base+"/sessions", map[string]any{})
	if sess["language"] != "sql:sqlite" || sess["dialect"] != "sqlite" || sess["model"] != "relational" {
		t.Fatalf("SQLite 会话描述不对：%v", sess)
	}
	ex := owner.ok("POST", "/sessions/"+sess["id"].(string)+"/execute", map[string]any{"text": "SELECT name FROM users"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "rows" {
		t.Fatalf("text 字段应可执行 SQL：%v", r)
	}
	// 关系库没有通用监控分区（界面用专门页面）
	if ms := owner.ok("GET", base+"/monitor", nil); ms["generic"] != false {
		t.Fatalf("SQLite 的监控应是专门页面：%v", ms)
	}
}
