package mongodb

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
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// 经 HTTP 的端到端（与 internal/conns/generic_test.go 同一套接口）：驱动描述、对象树、控制台、表格浏览与编辑、
// 结构与补全、设计器、对象动作、监控、账号、导出导入，以及查看者（只读）的权限边界。

type mapi struct {
	t    *testing.T
	base string
	tok  string
	csrf string
}

func (c *mapi) raw(method, path string, body io.Reader, ctype string) (int, []byte) {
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

func (c *mapi) do(method, path string, body any) (int, map[string]any) {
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

func (c *mapi) ok(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, path, code, out)
	}
	return out
}

type httpEnv struct {
	cs     *conns.Service
	owner  *accounts.User
	viewer *accounts.User
	ws     string
	login  func(u *accounts.User) *mapi
}

func setupMongoHTTP(t *testing.T) *httpEnv {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(bytes.Repeat([]byte{5}, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	set := settings.New(st)
	sys := set.System(ctx)
	sys.AllowPrivateEgress = true
	if err := set.SetSystem(ctx, sys); err != nil {
		t.Fatal(err)
	}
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
	cs := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { cs.Close() })
	dl := downloads.New()
	conns.Downloads = dl
	conns.TmpDir = filepath.Join(dir, "tmp")
	ath := auth.New(st, acc, set, box)
	srv := web.NewServer(web.Deps{Log: log, Cfg: &config.Config{DataDir: dir}, Store: st, Auth: ath, Accounts: acc, Settings: set,
		Audit: au, Hub: realtime.New(log), Box: box, Started: time.Now(), SetupToken: func() string { return "" }, OnSetupDone: func() {}})
	srv.AddMount(dl.Routes)
	srv.AddMount(cs.Routes)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	login := func(u *accounts.User) *mapi {
		tok, sess, err := ath.CreateSession(ctx, u, auth.StageDone, "127.0.0.1", "test")
		if err != nil {
			t.Fatal(err)
		}
		return &mapi{t: t, base: ts.URL, tok: tok, csrf: sess.CSRF}
	}
	return &httpEnv{cs: cs, owner: owner, viewer: viewer, ws: ws.ID, login: login}
}

func listOf(v any) []any {
	l, _ := v.([]any)
	return l
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strList(v any) []string {
	var out []string
	for _, x := range listOf(v) {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func colIdx(t *testing.T, cols any, name string) int {
	t.Helper()
	for i, c := range listOf(cols) {
		if mapOf(c)["name"] == name {
			return i
		}
	}
	t.Fatalf("没有列 %s：%v", name, cols)
	return -1
}

func TestIntegrationHTTP(t *testing.T) {
	uri := testURI(t, false)
	direct := openConn(t, uri, nil)
	db := testDB(t, direct)
	ctx := ctxT(t)
	oid := func(h string) bson.ObjectID { id, _ := bson.ObjectIDFromHex(h); return id }
	users := direct.client.Database(db).Collection("users")
	if _, err := users.InsertMany(ctx, []any{
		bson.D{{Key: "_id", Value: oid("000000000000000000000001")}, {Key: "name", Value: "alice"}, {Key: "age", Value: int32(30)}, {Key: "address", Value: bson.D{{Key: "city", Value: "上海"}, {Key: "zip", Value: int64(200000)}}}},
		bson.D{{Key: "_id", Value: oid("000000000000000000000002")}, {Key: "name", Value: "bob"}, {Key: "age", Value: int32(17)}},
		bson.D{{Key: "_id", Value: oid("000000000000000000000003")}, {Key: "name", Value: "carol"}, {Key: "age", Value: int32(45)}, {Key: "vip", Value: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := direct.client.Database(db).Collection("orders").InsertOne(ctx, bson.D{{Key: "item", Value: "book"}, {Key: "qty", Value: int32(2)}}); err != nil {
		t.Fatal(err)
	}
	if err := direct.client.Database(db).CreateView(ctx, "adults", "users", mongo.Pipeline{{{Key: "$match", Value: bson.D{{Key: "age", Value: bson.D{{Key: "$gte", Value: 18}}}}}}}); err != nil {
		t.Fatal(err)
	}

	e := setupMongoHTTP(t)
	c, err := e.cs.Create(context.Background(), e.ws, e.owner.ID, &conns.Input{Name: "mongo", Driver: "mongodb", Params: map[string]any{"mode": "uri", "uri": uri}})
	if err != nil {
		t.Fatal(err)
	}
	owner, viewer := e.login(e.owner), e.login(e.viewer)
	base := "/connections/" + c.ID

	// 驱动描述
	found := false
	for _, d := range listOf(owner.ok("GET", "/drivers", nil)["drivers"]) {
		m := mapOf(d)
		if m["id"] != "mongodb" {
			continue
		}
		found = true
		methods := strings.Join(strList(m["methods"]), ",")
		if m["model"] != "document" || m["query_language"] != "mongo" || mapOf(m["console"])["language"] != "mongo" || methods != "mongodump,lemi" {
			t.Fatalf("mongodb 描述不对：%v", m)
		}
	}
	if !found {
		t.Fatal("驱动列表里没有 mongodb")
	}
	// 连接串整串是密文：读连接时不回显口令
	if got := owner.ok("GET", base, nil); strings.Contains(mustJSON(got), "lemi-local-test") {
		t.Fatalf("读连接时不应回显连接串里的口令：%v", got)
	}
	if srv := owner.ok("GET", base+"/server", nil); srv["product"] != "MongoDB" || srv["version"] == "" {
		t.Fatalf("服务器信息不对：%v", srv)
	}

	// 对象树：根层 → 库（系统库排在后面）；库 → 分组文件夹；分组 → 分页与过滤
	nodes := listOf(owner.ok("GET", base+"/nav", nil)["nodes"])
	var dbNode map[string]any
	sawSystem := false
	for _, n := range nodes {
		m := mapOf(n)
		if m["name"] == db {
			if sawSystem {
				t.Fatal("用户库应排在系统库前面")
			}
			dbNode = m
		}
		if m["system"] == true {
			sawSystem = true
		}
	}
	if dbNode == nil || dbNode["kind"] != "database" || !strings.Contains(strings.Join(strList(dbNode["actions"]), ","), "drop_database") {
		t.Fatalf("根层应有测试库：%v", nodes)
	}
	path, _ := json.Marshal([]string{db})
	folders := listOf(owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(path)), nil)["nodes"])
	var groups []string
	for _, f := range folders {
		m := mapOf(f)
		groups = append(groups, m["group"].(string))
		if m["kind"] != "folder" || len(listOf(m["children"])) != int(m["count"].(float64)) {
			t.Fatalf("分组文件夹应带 children 与 count：%v", m)
		}
	}
	if strings.Join(groups, ",") != "collections,views,system" { // 建视图会产生 system.views
		t.Fatalf("分组不对：%v", groups)
	}
	leaf := mapOf(listOf(mapOf(folders[0])["children"])[0])
	if leaf["name"] != "orders" || leaf["open"] != "data" || mapOf(leaf["ref"])["table"] != "orders" || !strings.Contains(strings.Join(strList(leaf["actions"]), ","), "drop") {
		t.Fatalf("集合节点不对：%v", leaf)
	}
	gpath, _ := json.Marshal([]string{db, "collections"})
	nav := owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(gpath))+"&limit=1", nil)
	if n := listOf(nav["nodes"]); len(n) != 1 || mapOf(n[0])["name"] != "orders" || nav["next_cursor"] != "1" {
		t.Fatalf("分页第一页不对：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(gpath))+"&limit=1&cursor=1", nil)
	if n := listOf(nav["nodes"]); len(n) != 1 || mapOf(n[0])["name"] != "users" {
		t.Fatalf("分页第二页不对：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(string(gpath))+"&filter=USE", nil)
	if n := listOf(nav["nodes"]); len(n) != 1 || mapOf(n[0])["name"] != "users" {
		t.Fatalf("名称过滤不对：%v", nav)
	}
	if code, _ := owner.do("GET", base+"/nav?path="+url.QueryEscape(`["`+db+`","nope"]`), nil); code != 404 {
		t.Fatalf("不存在的分组应 404，实际 %d", code)
	}
	if code, _ := owner.do("GET", base+"/databases", nil); code != 400 {
		t.Fatalf("/databases 对文档库应 400，实际 %d", code)
	}

	// 控制台：多条语句、续取、整篇文档、执行计划、事务语句在单机上报错、禁止的语句不执行
	sess := owner.ok("POST", base+"/sessions", map[string]any{"db": db})
	sid := sess["id"].(string)
	if sess["language"] != "mongo" || sess["model"] != "document" || sess["read_only"] != false || sess["database"] != db {
		t.Fatalf("会话描述不对：%v", sess)
	}
	ex := owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "// 注释\ndb.users.countDocuments({})\ndb.users.find({ age: { $gte: 18 } }).sort({ age: 1 })", "max_rows": 1})
	results := listOf(ex["results"])
	if len(results) != 2 {
		t.Fatalf("应执行 2 条：%v", ex)
	}
	if r0 := mapOf(results[0]); r0["kind"] != "text" || r0["text"] != "3" {
		t.Fatalf("countDocuments 应返回 text 3：%v", r0)
	}
	r1 := mapOf(results[1])
	if r1["kind"] != "rows" || r1["model"] != "document" || len(listOf(r1["rows"])) != 1 || r1["has_more"] != true {
		t.Fatalf("find 首批 1 行且还有更多：%v", r1)
	}
	row0 := listOf(listOf(r1["rows"])[0])
	if id := mapOf(row0[0]); id["$ext"] != "ObjectId" || id["v"] != "000000000000000000000001" {
		t.Fatalf("_id 应编码为 $ext ObjectId：%v", row0)
	}
	if age := mapOf(row0[colIdx(t, r1["columns"], "age")]); age["$ext"] != "Int32" || age["v"] != "30" {
		t.Fatalf("int32 应编码为 $ext Int32：%v", row0)
	}
	if addr := mapOf(row0[colIdx(t, r1["columns"], "address")]); mapOf(addr["$json"])["city"] != "上海" || mustJSON(mapOf(addr["$json"])["zip"]) != `{"$numberLong":"200000"}` {
		t.Fatalf("子文档应编码为类型精确的 $json：%v", row0)
	}
	fetch := owner.ok("POST", "/sessions/"+sid+"/fetch", map[string]any{"n": 10})
	if frows := listOf(fetch["rows"]); len(frows) != 1 || fetch["has_more"] != false {
		t.Fatalf("续取应得到剩下 1 行：%v", fetch)
	}
	doc := mapOf(owner.ok("GET", "/sessions/"+sid+"/document?row=1", nil)["document"])
	if mapOf(doc["vip"])["$json"] != true || doc["name"] != "carol" {
		t.Fatalf("整篇文档应包含首批列以外的字段：%v", doc)
	}
	expl := owner.ok("POST", "/sessions/"+sid+"/explain", map[string]any{"text": "db.users.find({ age: 1 })"})
	if expl["format"] != "json" || !strings.Contains(mustJSON(expl), "COLLSCAN") {
		t.Fatalf("执行计划不对：%v", expl)
	}
	for stmt, want := range map[string]string{
		`db.users.find({ $where: "sleep(100) || true" })`:                                                                       "安全",
		`db.users.aggregate([{ $addFields: { x: { $function: { body: "function() { return 1 }", args: [], lang: "js" } } } }])`: "安全",
		`db.users.find(function () { return true })`:                                                                            "JavaScript",
		`db.adminCommand({ shutdown: 1 })`:                                                                                      "安全",
		`db.users.mapReduce("function(){}", "function(){}", {})`:                                                                "安全",
	} {
		ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": stmt})
		if r := mapOf(listOf(ex["results"])[0]); r["kind"] != "error" || !strings.Contains(r["error"].(string), want) {
			t.Fatalf("%s 应被拒绝（含 %q）：%v", stmt, want, r)
		}
	}
	if n, _ := users.CountDocuments(ctx, bson.D{}); n != 3 {
		t.Fatal("被拒绝的语句不应有副作用")
	}
	owner.ok("DELETE", "/sessions/"+sid, nil)

	// 查看者：只读会话按分类拒绝写命令
	vs := viewer.ok("POST", base+"/sessions", map[string]any{"db": db})
	if vs["read_only"] != true {
		t.Fatalf("查看者的会话应只读：%v", vs)
	}
	for _, stmt := range []string{`db.users.insertOne({ name: "x" })`, `db.users.drop()`, `db.dropDatabase()`, `db.users.aggregate([{ $out: "copy" }])`} {
		ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": stmt})
		if r := mapOf(listOf(ex["results"])[0]); r["kind"] != "error" {
			t.Fatalf("只读会话不能执行 %s：%v", stmt, r)
		}
	}
	if n, _ := users.CountDocuments(ctx, bson.D{}); n != 3 {
		t.Fatal("只读会话的写命令不应生效")
	}

	// 表格浏览：shell 字面量写的过滤与排序；精确计数；错误的过滤器 400
	data := owner.ok("POST", base+"/data/query", map[string]any{"db": db, "table": "users", "where": `{ age: { $gt: 18 } }`, "order_by": `{ age: -1 }`, "limit": 10})
	res := mapOf(data["result"])
	rows := listOf(res["rows"])
	if len(rows) != 2 || listOf(rows[0])[colIdx(t, res["columns"], "name")] != "carol" || mapOf(res["editable"])["ok"] != true || res["model"] != "document" {
		t.Fatalf("浏览结果不对：%v", res)
	}
	if v := viewer.ok("POST", base+"/data/query", map[string]any{"db": db, "table": "users"}); mapOf(mapOf(v["result"])["editable"])["ok"] != false {
		t.Fatal("查看者看到的表格不应可编辑")
	}
	if cnt := owner.ok("POST", base+"/data/count", map[string]any{"db": db, "table": "users", "where": `{ age: { $lt: 18 } }`}); cnt["count"].(float64) != 1 {
		t.Fatalf("计数不对：%v", cnt)
	}
	if code, _ := owner.do("POST", base+"/data/query", map[string]any{"db": db, "table": "users", "where": `{bad`}); code != 400 {
		t.Fatalf("错误的过滤器应 400，实际 %d", code)
	}
	if code, _ := owner.do("POST", base+"/data/query", map[string]any{"db": db, "table": "users", "where": `{ $where: "true" }`}); code != 400 {
		t.Fatalf("过滤器里的 $where 应 400，实际 %d", code)
	}

	// 表格编辑：预览、修改（$none 删字段）、新增、删除；乐观并发冲突；查看者不能提交；取完整值
	alice := map[string]any{"_id": map[string]any{"$ext": "ObjectId", "v": "000000000000000000000001"}}
	changes := []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "alice2", "address": map[string]any{"$none": true}}, "old": map[string]any{"name": "alice", "address": map[string]any{"$json": map[string]any{"city": "上海", "zip": map[string]any{"$numberLong": "200000"}}}}},
		{"op": "insert", "values": map[string]any{"name": "dave", "age": map[string]any{"$ext": "Int32", "v": "20"}}},
		{"op": "delete", "key": map[string]any{"_id": map[string]any{"$ext": "ObjectId", "v": "000000000000000000000002"}}, "old": map[string]any{"name": "bob"}},
	}
	pv := owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "users", "changes": changes, "dry_run": true})
	if len(listOf(pv["statements"])) != 3 || !strings.Contains(strList(pv["statements"])[0], "updateOne") {
		t.Fatalf("预览不对：%v", pv)
	}
	if n, _ := users.CountDocuments(ctx, bson.D{}); n != 3 {
		t.Fatal("预览不应执行")
	}
	if code, _ := viewer.do("POST", base+"/data/apply", map[string]any{"db": db, "table": "users", "changes": changes}); code != 403 {
		t.Fatalf("查看者提交应 403，实际 %d", code)
	}
	ap := owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "users", "changes": changes})
	if ap["failed_at"].(float64) != -1 || ap["applied"].(float64) != 3 || len(listOf(ap["inserted_keys"])) != 1 {
		t.Fatalf("提交结果不对：%v", ap)
	}
	var got bson.M
	if err := users.FindOne(ctx, bson.D{{Key: "_id", Value: oid("000000000000000000000001")}}).Decode(&got); err != nil || got["name"] != "alice2" || got["address"] != nil {
		t.Fatalf("修改没有生效或 $none 没有删字段：%v %v", got, err)
	}
	if err := users.FindOne(ctx, bson.D{{Key: "name", Value: "dave"}}).Decode(&got); err != nil || got["age"] != int32(20) {
		t.Fatalf("新增的文档不对（age 应为 int32）：%v %v", got, err)
	}
	ap = owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "users", "changes": []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "z"}, "old": map[string]any{"name": "alice"}},
	}})
	if ap["failed_at"].(float64) != 0 || !strings.Contains(ap["error"].(string), "已被别人修改") {
		t.Fatalf("旧值不符应报冲突：%v", ap)
	}
	if cell := owner.ok("POST", base+"/data/cell", map[string]any{"db": db, "table": "users", "column": "name", "key": alice}); cell["value"] != "alice2" {
		t.Fatalf("取完整值不对：%v", cell)
	}
	whole := owner.ok("POST", base+"/data/cell", map[string]any{"db": db, "table": "users", "column": "", "key": alice})
	if !strings.Contains(mustJSON(whole["value"]), `"name":"alice2"`) {
		t.Fatalf("取整篇文档不对：%v", whole)
	}

	// 结构与补全
	ci := owner.ok("GET", base+"/databases/"+db+"/tables/users", nil)
	if ci["kind"] != "collection" || ci["name"] != "users" || len(listOf(ci["indexes"])) != 1 {
		t.Fatalf("结构不对：%v", ci)
	}
	var nameField map[string]any
	for _, fl := range listOf(ci["fields"]) {
		if mapOf(fl)["name"] == "name" {
			nameField = mapOf(fl)
		}
	}
	if nameField == nil || mapOf(nameField["types"])["string"].(float64) != 1 {
		t.Fatalf("字段类型分布不对：%v", ci["fields"])
	}
	if vi := owner.ok("GET", base+"/databases/"+db+"/tables/adults", nil); vi["kind"] != "view" || !strings.Contains(mustJSON(vi), "$match") {
		t.Fatalf("视图结构应带管道：%v", vi)
	}
	comp := owner.ok("GET", base+"/databases/"+db+"/completion", nil)
	if fields := strList(mapOf(comp["tables"])["users"]); len(fields) == 0 || fields[0] != "_id" {
		t.Fatalf("补全不对：%v", comp)
	}

	// 设计器：预览（createIndex + 校验规则 collMod）→ 查看者不能执行 → 执行 → 再预览没有变化
	spec := map[string]any{
		"indexes":           []any{map[string]any{"name": "age_1", "keys": map[string]any{"age": 1}}},
		"validator":         map[string]any{"$jsonSchema": map[string]any{"bsonType": "object", "required": []any{"name"}}},
		"validation_level":  "moderate",
		"validation_action": "error",
	}
	dz := owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "users", "spec": spec})
	stmts := strings.Join(strList(dz["statements"]), "\n")
	if len(listOf(dz["statements"])) != 2 || !strings.Contains(stmts, "createIndex") || !strings.Contains(stmts, "collMod") {
		t.Fatalf("设计器预览不对：%v", dz)
	}
	if code, _ := viewer.do("POST", base+"/designer", map[string]any{"db": db, "table": "users", "spec": spec, "execute": true}); code != 403 {
		t.Fatalf("查看者执行设计应 403，实际 %d", code)
	}
	dz = owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "users", "spec": spec, "execute": true})
	if dz["applied"].(float64) != 2 || dz["failed_at"].(float64) != -1 {
		t.Fatalf("设计器执行不对：%v", dz)
	}
	if dz = owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "users", "spec": spec}); len(listOf(dz["statements"])) != 0 {
		t.Fatalf("执行后再预览应没有变化：%v", dz)
	}
	if ci = owner.ok("GET", base+"/databases/"+db+"/tables/users", nil); len(listOf(ci["indexes"])) != 2 || ci["validator"] == nil {
		t.Fatalf("执行后应有 2 个索引和校验规则：%v", ci)
	}

	// 对象动作：改名（预览 → 执行）；查看者删集合 403；不支持的动作 400；删库的预览要求写权限才能执行
	act := owner.ok("POST", base+"/actions", map[string]any{"action": "rename", "db": db, "table": "orders", "params": map[string]any{"new_name": "orders2"}})
	if len(listOf(act["statements"])) != 1 {
		t.Fatalf("改名预览不对：%v", act)
	}
	if code, _ := viewer.do("POST", base+"/actions", map[string]any{"action": "drop", "db": db, "table": "orders", "execute": true}); code != 403 {
		t.Fatalf("查看者删集合应 403，实际 %d", code)
	}
	owner.ok("POST", base+"/actions", map[string]any{"action": "rename", "db": db, "table": "orders", "params": map[string]any{"new_name": "orders2"}, "execute": true})
	names, _ := direct.client.Database(db).ListCollectionNames(ctx, bson.D{{Key: "name", Value: "orders2"}})
	if len(names) != 1 {
		t.Fatal("改名没有生效")
	}
	if code, _ := owner.do("POST", base+"/actions", map[string]any{"action": "flush", "db": db}); code != 400 {
		t.Fatalf("不支持的动作应 400，实际 %d", code)
	}
	if code, _ := owner.do("POST", base+"/actions", map[string]any{"action": "drop_database", "db": "admin"}); code != 400 {
		t.Fatalf("不能删系统库，实际 %d", code)
	}
	if code, _ := viewer.do("POST", base+"/actions", map[string]any{"action": "drop_database", "db": db, "execute": true}); code != 403 {
		t.Fatalf("查看者删库应 403，实际 %d", code)
	}

	// 监控：分区（管理分区只给管理者）、取数、终止操作
	ms := owner.ok("GET", base+"/monitor", nil)
	var secIDs []string
	for _, s := range listOf(ms["sections"]) {
		secIDs = append(secIDs, mapOf(s)["id"].(string))
	}
	if ms["generic"] != true || strings.Join(secIDs, ",") != "status,processes,variables,sizes,slow" {
		t.Fatalf("监控分区不对：%v", secIDs)
	}
	if vms := viewer.ok("GET", base+"/monitor", nil); len(listOf(vms["sections"])) != 3 {
		t.Fatalf("查看者只应看到 3 个分区：%v", vms)
	}
	md := owner.ok("GET", base+"/monitor/status", nil)
	if vals := mapOf(mapOf(md["data"])["values"]); vals["conn_current"] == nil || vals["op_query"] == nil {
		t.Fatalf("状态取数不对：%v", md)
	}
	if code, _ := viewer.do("GET", base+"/monitor/processes", nil); code != 403 {
		t.Fatalf("查看者看当前操作应 403，实际 %d", code)
	}
	owner.ok("GET", base+"/monitor/processes", nil)
	if sz := owner.ok("GET", base+"/monitor/sizes", nil); !strings.Contains(mustJSON(sz), db) {
		t.Fatalf("集合大小应包含测试库：%v", sz)
	}
	if code, _ := owner.do("POST", base+"/monitor/action", map[string]any{"section": "processes", "action": "bogus", "id": "1"}); code != 400 {
		t.Fatalf("未声明的动作应 400，实际 %d", code)
	}

	// 账号：列表、新建用户（口令打码）、详情、删除；查看者 403
	uname := "lemi_http_" + db[len(db)-6:]
	t.Cleanup(func() {
		direct.client.Database(db).RunCommand(context.Background(), bson.D{{Key: "dropUser", Value: uname}})
	})
	plan := owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "create_user", "params": map[string]any{"name": uname, "db": db, "password": "s3cret-pass-123", "roles": "read@" + db}, "execute": true})
	if b := mustJSON(plan); strings.Contains(b, "s3cret") || plan["applied"].(float64) != 1 {
		t.Fatalf("账号操作结果不对或泄露了口令：%v", plan)
	}
	acc := owner.ok("GET", base+"/accounts", nil)
	if !strings.Contains(mustJSON(acc["accounts"]), uname) || strings.Join(strList(mapOf(acc["info"])["key"]), ",") != "kind,name,db" {
		t.Fatalf("账号列表不对：%v", acc)
	}
	key, _ := json.Marshal(map[string]any{"kind": "user", "name": uname, "db": db})
	if det := owner.ok("GET", base+"/accounts/detail?key="+url.QueryEscape(string(key)), nil); !strings.Contains(mustJSON(det), "read") {
		t.Fatalf("账号详情不对：%v", det)
	}
	owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "drop", "params": map[string]any{"kind": "user", "name": uname, "db": db}, "execute": true})
	if code, _ := viewer.do("GET", base+"/accounts", nil); code != 403 {
		t.Fatalf("查看者看账号应 403，实际 %d", code)
	}

	// 导出：整个集合 NDJSON（类型用 Extended JSON 表达）；查询结果 CSV；不能导出 SQL 与写命令
	exp := owner.ok("POST", base+"/export", map[string]any{"db": db, "table": "users", "format": "ndjson", "order_by": "{ _id: 1 }"})
	code, body := owner.raw("GET", exp["url"].(string), nil, "")
	if code != 200 {
		t.Fatalf("下载失败：%d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"_id":{"$oid":"000000000000000000000001"}`) || !strings.Contains(lines[0], `"age":{"$numberInt":"30"}`) {
		t.Fatalf("NDJSON 不对：%s", body)
	}
	exp = owner.ok("POST", base+"/export", map[string]any{"db": db, "text": `db.users.find({ age: { $gt: 18 } }, { name: 1 })`, "format": "csv"})
	if _, body = owner.raw("GET", exp["url"].(string), nil, ""); !strings.Contains(string(body), "_id,name") || strings.Count(string(body), "\n") != 4 {
		t.Fatalf("CSV 不对：%s", body)
	}
	if code, _ := owner.do("POST", base+"/export", map[string]any{"db": db, "table": "users", "format": "sql"}); code != 400 {
		t.Fatalf("导出 SQL 应 400，实际 %d", code)
	}
	if code, _ := owner.do("POST", base+"/export", map[string]any{"db": db, "text": `db.users.insertOne({})`, "format": "json"}); code != 400 {
		t.Fatalf("写命令不能导出，实际 %d", code)
	}

	// 导入 JSON 数组：数字、布尔、子文档与 Extended JSON 包装保持类型
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "docs.json")
	fw.Write([]byte(`[{"name": "eve", "age": 22, "tags": ["a"], "ok": true, "at": {"$date": "2026-01-02T03:04:05.006Z"}}, {"name": "frank", "age": 33, "big": {"$numberLong": "9007199254740993"}}]`))
	mw.Close()
	code, raw := owner.raw("POST", "/api/v1"+base+"/import/preview", &buf, mw.FormDataContentType())
	if code != 200 {
		t.Fatalf("导入预览失败：%d %s", code, raw)
	}
	var ipv map[string]any
	json.Unmarshal(raw, &ipv)
	irun := owner.ok("POST", base+"/import/run", map[string]any{"import_id": ipv["import_id"], "db": db, "table": "people"})
	if irun["inserted"].(float64) != 2 {
		t.Fatalf("导入结果不对：%v", irun)
	}
	people := direct.client.Database(db).Collection("people")
	var eve, frank bson.M
	if err := people.FindOne(ctx, bson.D{{Key: "name", Value: "eve"}}).Decode(&eve); err != nil {
		t.Fatal(err)
	}
	if err := people.FindOne(ctx, bson.D{{Key: "name", Value: "frank"}}).Decode(&frank); err != nil {
		t.Fatal(err)
	}
	if eve["age"] != int32(22) || eve["ok"] != true || frank["big"] != int64(9007199254740993) {
		t.Fatalf("导入后类型不对：%v %v", eve, frank)
	}
	if at, ok := eve["at"].(bson.DateTime); !ok || at.Time().UTC().Format(time.RFC3339Nano) != "2026-01-02T03:04:05.006Z" {
		t.Fatalf("$date 应导入为日期：%#v", eve["at"])
	}
}
