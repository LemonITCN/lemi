package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/aitest"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/drivertest/memdoc"
	"github.com/LemonITCN/lemi/lemi-service/internal/tools"
)

// 智能体工具对非关系库（内存文档驱动）：语言与示例、结构工具走对象树与 CollectionInfo、run_query 用 query 参数、
// 白名单按「库.集合」解释、Forbidden 一律拒绝、Confirm 在「完全放开」档也要确认。

func memConn(t *testing.T, f *aitest.Fixture, aiLevel string, allow []string) *conns.Connection {
	t.Helper()
	name := "tools-" + strings.ReplaceAll(t.Name(), "/", "-")
	st := memdoc.Get(name)
	st.Seed("main", "app", "users", map[string]any{"name": "alice", "age": 30.0}, map[string]any{"name": "bob", "age": 17.0})
	st.Seed("main", "app", "secrets", map[string]any{"k": "v"})
	if aiLevel == conns.AIFull {
		f.AllowFull(t, true)
		defer f.AllowFull(t, false)
	}
	c, err := f.Conns.Create(context.Background(), f.WS, f.Owner.ID, &conns.Input{Name: "文档库", Driver: "memdoc", Params: map[string]any{"store": name},
		AILevel: aiLevel, AIAllow: allow})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGenericTools(t *testing.T) {
	f := aitest.New(t)
	c := memConn(t, f, conns.AIWriteAuto, []string{"app.users"})
	env := f.Env(f.Owner)

	r := mustOK(t, call(t, env, "list_connections", map[string]any{}))
	if !strings.Contains(r.Text, "查询语言 memdoc") || !strings.Contains(r.Text, "例：find users") {
		t.Fatalf("连接列表应给出查询语言与示例：%s", r.Text)
	}
	r = mustOK(t, call(t, env, "list_databases", map[string]any{"connection_id": c.ID}))
	if !strings.Contains(r.Text, "- app") {
		t.Fatalf("库列表应来自对象树：%s", r.Text)
	}
	r = mustOK(t, call(t, env, "list_tables", map[string]any{"connection_id": c.ID, "db": "app"}))
	if !strings.Contains(r.Text, "users") || strings.Contains(r.Text, "secrets") {
		t.Fatalf("集合列表应按白名单过滤：%s", r.Text)
	}
	r = mustOK(t, call(t, env, "describe_tables", map[string]any{"connection_id": c.ID, "db": "app", "tables": []string{"users", "secrets"}}))
	if !strings.Contains(r.Text, "app.users（collection") || !strings.Contains(r.Text, "- age number") || !strings.Contains(r.Text, "secrets\n对象不存在或不在 AI 库表白名单内") {
		t.Fatalf("结构摘要不对：%s", r.Text)
	}
	r = mustOK(t, call(t, env, "search_schema", map[string]any{"query": "age", "connection_id": c.ID}))
	if !strings.Contains(r.Text, "字段 "+c.ID+" / app.users.age") {
		t.Fatalf("搜索字段不对：%s", r.Text)
	}

	// run_query：query 参数（sql 兼容）、只读、白名单
	r = mustOK(t, call(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": "app", "query": `find users {"age": {"$gt": 18}}`}))
	if !strings.Contains(r.Text, "共 1 行") || !strings.Contains(r.Text, "alice") {
		t.Fatalf("run_query 结果不对：%s", r.Text)
	}
	r = mustOK(t, call(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": "app", "sql": "count users {}"}))
	if !strings.Contains(r.Text, "2") {
		t.Fatalf("text 结果应转成一列：%s", r.Text)
	}
	mustErr(t, call(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": "app", "query": "find secrets {}"}), "白名单")
	mustErr(t, call(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": "app", "query": `insert users {"name": "x"}`}), "只执行只读查询")
	mustErr(t, call(t, env, "run_query", map[string]any{"connection_id": c.ID, "db": "app"}), "请提供 query")
	r = mustOK(t, call(t, env, "explain_query", map[string]any{"connection_id": c.ID, "db": "app", "query": "find users {}"}))
	if !strings.Contains(r.Text, "COLLSCAN") {
		t.Fatalf("执行计划不对：%s", r.Text)
	}
	mustErr(t, call(t, env, "er_diagram", map[string]any{"connection_id": c.ID, "db": "app"}), "关系库")

	// 写入：增删改自动档的 insert 自动执行；禁止的命令一律拒绝
	r = mustOK(t, call(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": "app", "sql": `insert users {"name": "carol"}`, "reason": "测试"}))
	if !strings.Contains(r.Text, "影响 1 行") {
		t.Fatalf("insert 应自动执行：%s", r.Text)
	}
	r = call(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": "app", "query": "shutdown", "reason": "测试"})
	if !strings.Contains(r.Text, "出于安全原因") {
		t.Fatalf("禁止的命令应拒绝：%s", r.Text)
	}
}

func TestConfirmAlwaysRequired(t *testing.T) {
	f := aitest.New(t)
	c := memConn(t, f, conns.AIFull, nil)
	f.AllowFull(t, true)
	env := f.Env(f.Owner)
	var asked []*tools.ApprovalRequest
	env.Approve = func(ctx context.Context, req *tools.ApprovalRequest) error {
		asked = append(asked, req)
		return tools.ErrRejected
	}
	// 完全放开档：普通写入不用确认
	mustOK(t, call(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": "app", "sql": "drop secrets", "reason": "清理"}))
	if len(asked) != 0 {
		t.Fatalf("完全放开档的 DDL 不应确认：%+v", asked)
	}
	// 带 Confirm 的命令（删除整个库）在完全放开档也要确认，且没有「总是允许」的记忆键
	r := call(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": "app", "sql": "dropdb", "reason": "清理"})
	if len(asked) != 1 || !r.Rejected || asked[0].Key != "" || asked[0].Language != "memdoc" {
		t.Fatalf("dropdb 应弹审批（语言 memdoc、无记忆键）：%+v %s", asked, r.Text)
	}
	// MCP：没有 Lemi 的审批界面，这类命令拒绝
	env.Approval = tools.ApprovalDelegated
	r = call(t, env, "execute_sql", map[string]any{"connection_id": c.ID, "db": "app", "sql": "dropdb", "reason": "清理"})
	if !strings.Contains(r.Text, "必须由用户在 Lemi 里逐条确认") {
		t.Fatalf("MCP 不能执行必须确认的命令：%s", r.Text)
	}
}
