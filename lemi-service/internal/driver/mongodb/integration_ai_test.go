package mongodb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/aitest"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/tools"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 智能体工具对 MongoDB（docs/drivers/mongodb.md §12）：语言与示例、结构工具、run_query 只读与白名单（库.集合）、
// 禁止的语句一律拒绝、dropDatabase 在「完全放开」档也要确认、MCP 下拒绝必须确认的命令。

func aiCall(t *testing.T, env *tools.Env, name string, args any) *tools.Result {
	t.Helper()
	tl, ok := tools.Default.Get(name)
	if !ok {
		t.Fatalf("没有工具 %s", name)
	}
	b, _ := json.Marshal(args)
	return tools.Default.Call(env, tl, b)
}

func aiOK(t *testing.T, r *tools.Result) *tools.Result {
	t.Helper()
	if r.IsError {
		t.Fatalf("工具出错：%s", r.Text)
	}
	return r
}

func aiErr(t *testing.T, r *tools.Result, contains string) {
	t.Helper()
	if !r.IsError {
		t.Fatalf("应当出错，实际成功：%s", r.Text)
	}
	if contains != "" && !strings.Contains(r.Text, contains) {
		t.Fatalf("错误应包含 %q，实际：%s", contains, r.Text)
	}
}

func aiFixture(t *testing.T) (*aitest.Fixture, string, string, *Conn) {
	t.Helper()
	uri := testURI(t, false)
	direct := openConn(t, uri, nil)
	db := testDB(t, direct)
	ctx := ctxT(t)
	if _, err := direct.client.Database(db).Collection("users").InsertMany(ctx, []any{
		bson.D{{Key: "name", Value: "alice"}, {Key: "age", Value: int32(30)}},
		bson.D{{Key: "name", Value: "bob"}, {Key: "age", Value: int32(17)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := direct.client.Database(db).Collection("secrets").InsertOne(ctx, bson.D{{Key: "k", Value: "v"}}); err != nil {
		t.Fatal(err)
	}
	f := aitest.New(t)
	sys := f.Settings.System(context.Background())
	sys.AllowPrivateEgress = true
	if err := f.Settings.SetSystem(context.Background(), sys); err != nil {
		t.Fatal(err)
	}
	return f, uri, db, direct
}

func TestIntegrationAITools(t *testing.T) {
	f, uri, db, direct := aiFixture(t)
	c, err := f.Conns.Create(context.Background(), f.WS, f.Owner.ID, &conns.Input{Name: "mongo", Driver: "mongodb", Params: map[string]any{"mode": "uri", "uri": uri},
		AILevel: conns.AIWriteAuto, AIAllow: []string{db + ".users"}})
	if err != nil {
		t.Fatal(err)
	}
	env := f.Env(f.Owner)

	r := aiOK(t, aiCall(t, env, "list_connections", map[string]any{}))
	if !strings.Contains(r.Text, "查询语言 mongo") || !strings.Contains(r.Text, Example) {
		t.Fatalf("连接列表应给出查询语言与示例：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "list_databases", map[string]any{"connection_id": c.ID}))
	if !strings.Contains(r.Text, "- "+db) {
		t.Fatalf("库列表应来自对象树：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "list_tables", map[string]any{"connection_id": c.ID, "db": db}))
	if !strings.Contains(r.Text, "users") || strings.Contains(r.Text, "secrets") {
		t.Fatalf("集合列表应按白名单过滤：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "describe_tables", map[string]any{"connection_id": c.ID, "db": db, "tables": []string{"users", "secrets"}}))
	if !strings.Contains(r.Text, db+".users（collection") || !strings.Contains(r.Text, "- age int") || !strings.Contains(r.Text, "secrets\n对象不存在或不在 AI 库表白名单内") {
		t.Fatalf("结构摘要不对：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "search_schema", map[string]any{"query": "age", "connection_id": c.ID}))
	if !strings.Contains(r.Text, db+".users.age") {
		t.Fatalf("搜索字段不对：%s", r.Text)
	}

	// run_query：query 参数（sql 兼容）、只读、白名单（db.<集合> 与 getSiblingDB 都按库.集合检查）
	r = aiOK(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": `db.users.find({ age: { $gt: 18 } })`}))
	if !strings.Contains(r.Text, "共 1 行") || !strings.Contains(r.Text, "alice") {
		t.Fatalf("run_query 结果不对：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "sql": "db.users.countDocuments({})"}))
	if !strings.Contains(r.Text, "2") {
		t.Fatalf("text 结果应转成一列：%s", r.Text)
	}
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": "db.secrets.find()"}), "白名单")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": `db.getSiblingDB("admin").system.users.find()`}), "白名单")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": `db.users.insertOne({ name: "x" })`}), "只执行只读查询")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": `db.users.aggregate([{ $out: "copy" }])`}), "只执行只读查询")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db}), "请提供 query")
	r = aiOK(t, aiCall(t, env, "explain_query", map[string]any{"connection_id": c.ID, "db": db, "query": "db.users.find({ age: 1 })"}))
	if !strings.Contains(r.Text, "COLLSCAN") {
		t.Fatalf("执行计划不对：%s", r.Text)
	}

	// 写入：增删改自动档的 insert 自动执行；禁止的命令一律拒绝；白名单外的集合不能写
	r = aiOK(t, aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": `db.users.insertOne({ name: "carol" })`, "reason": "测试"}))
	if !strings.Contains(r.Text, "insertedId") {
		t.Fatalf("insertOne 应自动执行：%s", r.Text)
	}
	if n, _ := direct.client.Database(db).Collection("users").CountDocuments(context.Background(), bson.D{}); n != 3 {
		t.Fatalf("insertOne 没有生效：%d", n)
	}
	for _, stmt := range []string{`db.users.find({ $where: "true" })`, `db.users.updateMany({}, [{ $set: { x: { $function: { body: "function(){}", args: [], lang: "js" } } } }])`} {
		r = aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "query": stmt, "reason": "测试"})
		if !strings.Contains(r.Text, "出于安全原因") {
			t.Fatalf("禁止的命令应拒绝：%s → %s", stmt, r.Text)
		}
	}
	r = aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "query": `db.secrets.deleteMany({})`, "reason": "测试"})
	if !r.IsError || !strings.Contains(r.Text, "白名单") {
		t.Fatalf("白名单外的集合不能写：%s", r.Text)
	}
}

func TestIntegrationAIConfirm(t *testing.T) {
	f, uri, db, direct := aiFixture(t)
	f.AllowFull(t, true)
	c, err := f.Conns.Create(context.Background(), f.WS, f.Owner.ID, &conns.Input{Name: "mongo", Driver: "mongodb", Params: map[string]any{"mode": "uri", "uri": uri},
		AILevel: conns.AIFull})
	if err != nil {
		t.Fatal(err)
	}
	env := f.Env(f.Owner)
	var asked []*tools.ApprovalRequest
	env.Approve = func(ctx context.Context, req *tools.ApprovalRequest) error {
		asked = append(asked, req)
		return tools.ErrRejected
	}
	// 完全放开档：删集合不用确认
	aiOK(t, aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": "db.secrets.drop()", "reason": "清理"}))
	if len(asked) != 0 {
		t.Fatalf("完全放开档删集合不应确认：%+v", asked)
	}
	// dropDatabase 在完全放开档也要确认，且没有「总是允许」的记忆键
	for i, stmt := range []string{"db.dropDatabase()", `db.getSiblingDB("` + db + `").dropDatabase()`, `db.runCommand({ dropDatabase: 1 })`} {
		r := aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": stmt, "reason": "清理"})
		if len(asked) != i+1 || !r.Rejected || asked[i].Key != "" || asked[i].Language != "mongo" {
			t.Fatalf("%s 应弹审批（语言 mongo、无记忆键）：%+v %s", stmt, asked, r.Text)
		}
	}
	names, _ := direct.client.ListDatabaseNames(context.Background(), bson.D{{Key: "name", Value: db}})
	if len(names) != 1 {
		t.Fatal("被拒绝的 dropDatabase 不应执行")
	}
	// MCP：没有 Lemi 的审批界面，这类命令拒绝
	env.Approval = tools.ApprovalDelegated
	r := aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": "db.dropDatabase()", "reason": "清理"})
	if !strings.Contains(r.Text, "必须由用户在 Lemi 里逐条确认") {
		t.Fatalf("MCP 不能执行必须确认的命令：%s", r.Text)
	}
}
