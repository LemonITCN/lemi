package redis_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/aitest"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/tools"
	goredis "github.com/redis/go-redis/v9"
)

// 智能体工具对 Redis（docs/drivers/redis.md §14）：语言与示例、对象树与结构工具、run_query 只读与白名单（库号.键模式）、
// 禁止的命令一律拒绝、FLUSHDB 这类「必须确认」的命令在「完全放开」档也要确认、MCP 下拒绝必须确认的命令。

const aiDB = 12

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

// aiFixture 准备库 12 的数据与智能体测试环境，返回连接参数与直连客户端。
func aiFixture(t *testing.T) (*aitest.Fixture, map[string]any, *goredis.Client) {
	t.Helper()
	host, port := e2eServer(t)
	pw := os.Getenv("LEMI_TEST_REDIS_PASSWORD")
	ctx := context.Background()
	rc := goredis.NewClient(&goredis.Options{Addr: net.JoinHostPort(host, strconv.Itoa(port)), Password: pw, DB: aiDB, DisableIdentity: true})
	t.Cleanup(func() { rc.FlushDB(ctx); rc.Close() })
	if err := rc.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	rc.HSet(ctx, "user:1", "name", "alice", "age", "30")
	rc.HSet(ctx, "user:2", "name", "bob")
	rc.Set(ctx, "secret:1", "s", 0)
	f := aitest.New(t)
	sys := f.Settings.System(ctx)
	sys.AllowPrivateEgress = true // 测试服务器在 127.0.0.1
	if err := f.Settings.SetSystem(ctx, sys); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"mode": "standalone", "host": host, "port": port, "password": pw, "database": aiDB}
	return f, params, rc
}

func TestRedisAITools(t *testing.T) {
	f, params, rc := aiFixture(t)
	db := strconv.Itoa(aiDB)
	c, err := f.Conns.Create(context.Background(), f.WS, f.Owner.ID, &conns.Input{Name: "redis", Driver: "redis", Params: params,
		AILevel: conns.AIWriteAuto, AIAllow: []string{db + ".user:*"}})
	if err != nil {
		t.Fatal(err)
	}
	env := f.Env(f.Owner)

	r := aiOK(t, aiCall(t, env, "list_connections", map[string]any{}))
	if !strings.Contains(r.Text, "查询语言 redis") || !strings.Contains(r.Text, "HGETALL user:1") {
		t.Fatalf("连接列表应给出查询语言与示例：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "list_databases", map[string]any{"connection_id": c.ID}))
	if !strings.Contains(r.Text, db) {
		t.Fatalf("库列表应来自对象树：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "list_tables", map[string]any{"connection_id": c.ID, "db": db}))
	if !strings.Contains(r.Text, "user:1") || strings.Contains(r.Text, "secret:1") {
		t.Fatalf("键列表应按白名单过滤：%s", r.Text)
	}
	r = aiOK(t, aiCall(t, env, "describe_tables", map[string]any{"connection_id": c.ID, "db": db, "tables": []string{"user:1", "secret:1"}}))
	if !strings.Contains(r.Text, "user:1") || !strings.Contains(r.Text, "name") || !strings.Contains(r.Text, "对象不存在或不在 AI 库表白名单内") {
		t.Fatalf("结构摘要不对：%s", r.Text)
	}

	// run_query：只读、白名单按 库号.键模式 检查、禁止的命令拒绝
	r = aiOK(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": "HGETALL user:1"}))
	if !strings.Contains(r.Text, "alice") {
		t.Fatalf("run_query 结果不对：%s", r.Text)
	}
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": "GET secret:1"}), "白名单")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": "HSET user:1 name x"}), "只执行只读查询")
	aiErr(t, aiCall(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": db, "query": "KEYS *"}), "SCAN")
	if v := rc.HGet(context.Background(), "user:1", "name").Val(); v != "alice" {
		t.Fatal("只读查询不应改数据")
	}

	// 写入：增删改自动档自动执行；禁止的命令一律拒绝；白名单外的键不能写
	aiOK(t, aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": "HSET user:3 name carol", "reason": "测试"}))
	if v := rc.HGet(context.Background(), "user:3", "name").Val(); v != "carol" {
		t.Fatalf("HSET 应自动执行：%q", v)
	}
	r = aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "query": `EVAL "return 1" 0`, "reason": "测试"})
	if !strings.Contains(r.Text, "出于安全原因") {
		t.Fatalf("禁止的命令应拒绝：%s", r.Text)
	}
	r = aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "query": "DEL secret:1", "reason": "测试"})
	if !r.IsError || !strings.Contains(r.Text, "白名单") {
		t.Fatalf("白名单外的键不能写：%s", r.Text)
	}
	if rc.Exists(context.Background(), "secret:1").Val() != 1 {
		t.Fatal("白名单外的键不应被删除")
	}
}

func TestRedisAIConfirm(t *testing.T) {
	f, params, rc := aiFixture(t)
	db := strconv.Itoa(aiDB)
	f.AllowFull(t, true)
	c, err := f.Conns.Create(context.Background(), f.WS, f.Owner.ID, &conns.Input{Name: "redis", Driver: "redis", Params: params, AILevel: conns.AIFull})
	if err != nil {
		t.Fatal(err)
	}
	env := f.Env(f.Owner)
	var asked []*tools.ApprovalRequest
	env.Approve = func(ctx context.Context, req *tools.ApprovalRequest) error {
		asked = append(asked, req)
		return tools.ErrRejected
	}
	// 完全放开档：一般的写命令不用确认
	aiOK(t, aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": "DEL user:2", "reason": "清理"}))
	if len(asked) != 0 || rc.Exists(context.Background(), "user:2").Val() != 0 {
		t.Fatalf("完全放开档 DEL 应直接执行：%+v", asked)
	}
	// 必须确认的命令在完全放开档也要确认，且没有「总是允许」的记忆键
	for i, stmt := range []string{"FLUSHDB", "CONFIG SET maxmemory-policy noeviction"} {
		r := aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": stmt, "reason": "清理"})
		if len(asked) != i+1 || !r.Rejected || asked[i].Key != "" || asked[i].Language != "redis" {
			t.Fatalf("%s 应弹审批（语言 redis、无记忆键）：%+v %s", stmt, asked, r.Text)
		}
	}
	if n := rc.DBSize(context.Background()).Val(); n == 0 {
		t.Fatal("被拒绝的 FLUSHDB 不应执行")
	}
	// MCP：没有 Lemi 的审批界面，这类命令拒绝
	env.Approval = tools.ApprovalDelegated
	r := aiCall(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": db, "sql": "FLUSHDB", "reason": "清理"})
	if !strings.Contains(r.Text, "必须由用户在 Lemi 里逐条确认") {
		t.Fatalf("MCP 不能执行必须确认的命令：%s", r.Text)
	}
}
