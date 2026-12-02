package explain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
)

var _ = golden.Updating

const mysqlJSON = `{"query_block": {"select_id": 1, "cost_info": {"query_cost": "521.36"},
  "ordering_operation": {"using_temporary_table": true, "using_filesort": true,
    "grouping_operation": {"using_filesort": false, "nested_loop": [
      {"table": {"table_name": "c", "access_type": "index", "possible_keys": ["PRIMARY", "idx_email"], "key": "PRIMARY", "used_key_parts": ["id"],
        "rows_examined_per_scan": 1980, "filtered": "33.33", "cost_info": {"prefix_cost": "203.25"}, "attached_condition": "(` + "`shop`.`c`.`level`" + ` = 'gold')"}},
      {"table": {"table_name": "o", "access_type": "ref", "possible_keys": ["idx_cust"], "key": "idx_cust", "used_key_parts": ["customer_id"], "ref": ["shop.c.id"],
        "rows_examined_per_scan": 2, "filtered": "100.00", "using_index": true, "cost_info": {"prefix_cost": "521.36"}}}]}}}}`

func byLabel(r Result, label string) *Node {
	for i := range r.Nodes {
		if r.Nodes[i].Label == label {
			return &r.Nodes[i]
		}
	}
	return nil
}

func hasStat(n *Node, k, v string) bool {
	for _, s := range n.Stats {
		if s[0] == k && s[1] == v {
			return true
		}
	}
	return false
}

// 网页版 explain.test.ts 的用例。
func TestMySQLNested(t *testing.T) {
	// explain 接口的 result 原样传入：rows[0][0] 是 JSON 文本
	res, _ := json.Marshal(map[string]any{"columns": []any{map[string]any{"name": "EXPLAIN"}}, "rows": [][]any{{mysqlJSON}}})
	r := Parse("sql:mysql", "json", res)
	if len(r.Nodes) != 6 {
		t.Fatalf("节点数：%s", r)
	}
	root := r.Nodes[0]
	if root.Label != "SELECT #1" || root.Parent != 0 || !hasStat(&root, "cost", "521.36") || root.Cost == nil || *root.Cost != 521.36 {
		t.Fatalf("根：%+v", root)
	}
	order := r.Nodes[1]
	if order.Kind != "ordering_operation" || strings.Join(order.Warnings, ",") != "temporary,filesort" || order.Warning != "temporary" || order.Parent != 1 {
		t.Fatalf("排序：%+v", order)
	}
	group := r.Nodes[2]
	if group.Kind != "grouping_operation" || len(group.Warnings) != 0 {
		t.Fatalf("分组：%+v", group)
	}
	loop := r.Nodes[3]
	if loop.Kind != "nested_loop" {
		t.Fatalf("连接：%+v", loop)
	}
	c := byLabel(r, "c")
	if c == nil || c.Access != "index" || !strings.Contains(c.Detail, "'gold'") || !hasStat(c, "key", "PRIMARY(id)") || !hasStat(c, "rows", "1980") || c.Parent != loop.ID || c.Depth != 4 {
		t.Fatalf("表 c：%+v", c)
	}
	if o := byLabel(r, "o"); o == nil || !hasStat(o, "ref", "shop.c.id") || !hasStat(o, "using_index", "") {
		t.Fatalf("表 o：%+v", o)
	}
	if !strings.Contains(r.Raw, "\n  \"query_block\"") {
		t.Fatalf("原始内容应美化：%s", r.Raw)
	}
}

func TestMySQLUnionDerived(t *testing.T) {
	r := Parse("sql:mysql", "", json.RawMessage(`{"query_block": {"union_result": {"using_temporary_table": true, "query_specifications": [
		{"query_block": {"select_id": 1, "table": {"table_name": "t1", "access_type": "ALL", "rows_examined_per_scan": 10}}},
		{"query_block": {"select_id": 2, "table": {"table_name": "dt", "access_type": "ALL", "materialized_from_subquery": {"query_block": {"select_id": 3, "table": {"table_name": "t2", "access_type": "range", "key": "k"}}}}}}]}}}`))
	u := r.Nodes[1]
	if u.Kind != "union_result" || u.Warning != "temporary" {
		t.Fatalf("UNION：%s", r)
	}
	if t1 := byLabel(r, "t1"); t1 == nil || t1.Warning != "full_scan" {
		t.Fatalf("全表扫描：%s", r)
	}
	if s3 := byLabel(r, "SELECT #3"); s3 == nil || r.Nodes[s3.Parent-1].Label != "dt" {
		t.Fatalf("派生表：%s", r)
	}
}

func TestBadInput(t *testing.T) {
	for _, in := range []string{`"not json"`, `{}`, `not json`, `[]`, `null`, `{"rows": "x"}`} {
		r := Parse("sql:mysql", "json", json.RawMessage(in))
		if len(r.Nodes) != 0 {
			t.Fatalf("%s 不应有节点：%s", in, r)
		}
	}
}

func TestSQLite(t *testing.T) {
	rows := `{"columns":[{"name":"id"},{"name":"parent"},{"name":"notused"},{"name":"detail"}],"rows":[
		["2","0","0","SCAN o"],
		["5","0","0","SEARCH c USING INTEGER PRIMARY KEY (rowid=?)"],
		["9","0","0","USE TEMP B-TREE FOR GROUP BY"],
		["12","0","0","CORRELATED SCALAR SUBQUERY 1"],
		["15","12","0","SEARCH x USING COVERING INDEX idx (a=?)"]]}`
	r := Parse("sql:sqlite", "table", json.RawMessage(rows))
	if len(r.Nodes) != 5 || r.Nodes[0].Warning != "full_scan" || len(r.Nodes[1].Warnings) != 0 || r.Nodes[2].Warning != "temporary" {
		t.Fatalf("SQLite：%s", r)
	}
	last := r.Nodes[4]
	if !strings.Contains(last.Label, "COVERING INDEX") || last.Parent != r.Nodes[3].ID || last.Kind != "step" {
		t.Fatalf("子查询：%+v", last)
	}
	if !strings.HasPrefix(r.Raw, "2  0  0  SCAN o\n") {
		t.Fatalf("原始内容：%q", r.Raw)
	}
	// 只给行数组也行
	r2 := Parse("sql:sqlite", "", json.RawMessage(`[["2","0","0","SCAN t"]]`))
	if len(r2.Nodes) != 1 || r2.Nodes[0].Warning != "full_scan" {
		t.Fatalf("行数组：%s", r2)
	}
}

func TestMySQLTraditional(t *testing.T) {
	rows := `{"columns":[{"name":"id"},{"name":"select_type"},{"name":"table"},{"name":"partitions"},{"name":"type"},{"name":"possible_keys"},{"name":"key"},{"name":"key_len"},{"name":"ref"},{"name":"rows"},{"name":"filtered"},{"name":"Extra"}],
		"rows":[["1","SIMPLE","users",null,"ALL",null,null,null,null,"1000","10.00","Using where; Using temporary; Using filesort"]]}`
	r := Parse("sql:mysql", "table", json.RawMessage(rows))
	if len(r.Nodes) != 1 || r.Nodes[0].Label != "users" || strings.Join(r.Nodes[0].Warnings, ",") != "full_scan,temporary,filesort" || *r.Nodes[0].Rows != 1000 {
		t.Fatalf("传统 EXPLAIN：%+v", r.Nodes)
	}
}

func TestMySQLV2(t *testing.T) {
	plan := `{"query": "select ...", "query_plan": {"operation": "Sort: t.a", "access_type": "sort", "estimated_rows": 100, "estimated_total_cost": 12.5,
		"actual_rows": 100, "actual_last_row_ms": 0.8, "actual_loops": 1,
		"inputs": [{"operation": "Table scan on t", "access_type": "table", "table_name": "t", "estimated_rows": 100, "actual_rows": 5000, "actual_loops": 1, "estimated_total_cost": 10}]}}`
	r := Parse("sql:mysql", "json", json.RawMessage(plan))
	if len(r.Nodes) != 2 || r.Nodes[0].Warning != "filesort" || *r.Nodes[0].TimeMS != 0.8 {
		t.Fatalf("第 2 版：%+v", r.Nodes)
	}
	scan := r.Nodes[1]
	if scan.Kind != "table" || strings.Join(scan.Warnings, ",") != "full_scan,misestimate" || *scan.ActualRows != 5000 {
		t.Fatalf("表扫描：%+v", scan)
	}
}

func TestPostgres(t *testing.T) {
	plan := `[{"Plan": {"Node Type": "Hash Join", "Join Type": "Left", "Startup Cost": 1.5, "Total Cost": 120.25, "Plan Rows": 1000, "Plan Width": 40,
		"Actual Startup Time": 0.1, "Actual Total Time": 3.5, "Actual Rows": 980, "Actual Loops": 1, "Hash Cond": "(o.user_id = u.id)",
		"Plans": [
			{"Node Type": "Seq Scan", "Parent Relationship": "Outer", "Relation Name": "orders", "Alias": "o", "Schema": "public", "Total Cost": 80, "Startup Cost": 0, "Plan Rows": 1000,
			 "Actual Rows": 1000, "Actual Loops": 1, "Actual Total Time": 1.2, "Filter": "(amount > 0)", "Rows Removed by Filter": 20},
			{"Node Type": "Hash", "Parent Relationship": "Inner", "Total Cost": 30, "Startup Cost": 30, "Plan Rows": 500, "Hash Batches": 4,
			 "Plans": [{"Node Type": "Index Scan", "Relation Name": "users", "Alias": "u", "Index Name": "users_pkey", "Total Cost": 25, "Startup Cost": 0.3,
			   "Plan Rows": 500, "Actual Rows": 50, "Actual Loops": 100, "Actual Total Time": 0.02, "Index Cond": "(id > 10)"}]}]},
		"Planning Time": 0.2, "Execution Time": 4.1}]`
	r := Parse("sql:postgres", "json", json.RawMessage(plan))
	if len(r.Nodes) != 4 {
		t.Fatalf("PG 节点：%s", r)
	}
	root := r.Nodes[0]
	if root.Label != "Hash Left Join" || root.Detail != "Hash Cond: (o.user_id = u.id)" || *root.Cost != 120.25 || *root.TimeMS != 3.5 || !hasStat(&root, "execution_ms", "4.1") {
		t.Fatalf("根：%+v", root)
	}
	seq := r.Nodes[1]
	if seq.Label != "Seq Scan on public.orders o" || seq.Warning != "full_scan" || !hasStat(&seq, "removed", "20") {
		t.Fatalf("顺序扫描：%+v", seq)
	}
	if r.Nodes[2].Warning != "temporary" {
		t.Fatalf("多批哈希：%+v", r.Nodes[2])
	}
	idx := r.Nodes[3]
	if idx.Label != "Index Scan on users u using users_pkey" || *idx.ActualRows != 5000 || *idx.TimeMS != 2 || idx.Depth != 2 || !hasStat(&idx, "loops", "100") {
		t.Fatalf("索引扫描（实际行数与耗时乘以 loops）：%+v", idx)
	}
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"warning":"full_scan"`) || strings.Contains(string(b), `"actual_rows":null`) {
		t.Fatalf("JSON：%s", b)
	}
}
