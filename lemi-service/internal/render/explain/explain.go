// Package explain 把各数据库的执行计划转成统一的计划树（docs/desktop.md §8.11 explain.parse）：
// MySQL / MariaDB 的 EXPLAIN FORMAT=JSON（含 MySQL 8.3 起的 json 第 2 版与 MariaDB ANALYZE）、SQLite 的 EXPLAIN QUERY PLAN 表格、
// MySQL 传统表格、PostgreSQL 的 EXPLAIN (FORMAT JSON)。规则对齐网页版 lemi-console/src/lib/explain.ts 与 ExplainTree.vue：
// 全表扫描、全索引扫描、临时表、文件排序标出来。
package explain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Node 是计划树的一个节点。节点按深度优先先序排列，Parent 指向父节点的 ID（根为 0）。
type Node struct {
	ID         int         `json:"id"`
	Parent     int         `json:"parent"`
	Depth      int         `json:"depth"`
	Kind       string      `json:"kind"`             // query_block / table / nested_loop / ordering_operation … / step（SQLite）/ PG 的 Node Type
	Label      string      `json:"label"`            // 主文字：表名、操作名或 SQLite 的 detail
	Access     string      `json:"access,omitempty"` // 访问方式（MySQL access_type：ALL / index / range / ref …）
	Detail     string      `json:"detail,omitempty"` // 附加条件（MySQL attached_condition；PG 的 Filter / Index Cond / Hash Cond …，多条换行）
	Cost       *float64    `json:"cost,omitempty"`
	Rows       *float64    `json:"rows,omitempty"`        // 估算行数
	ActualRows *float64    `json:"actual_rows,omitempty"` // 实际行数（ANALYZE；PG 为 rows × loops）
	TimeMS     *float64    `json:"time_ms,omitempty"`     // 实际耗时（ANALYZE；PG 为 actual total time × loops）
	Warning    string      `json:"warning,omitempty"`     // 第一条提示（同 warnings[0]）
	Warnings   []string    `json:"warnings,omitempty"`    // full_scan / full_index / temporary / filesort / misestimate
	Stats      [][2]string `json:"stats,omitempty"`       // 关键数值，按显示顺序：[键, 值]（键的文案 explain.stat.<键>）
}

// Result 是 explain.parse 的返回：计划树与原始内容（JSON 美化或表格文本，界面「原始」视图用）。
type Result struct {
	Nodes []Node `json:"nodes"`
	Raw   string `json:"raw"`
}

type tnode struct {
	n        Node
	children []*tnode
}

// Parse 解析执行计划。language 为连接的查询语言（sql:mysql / sql:sqlite / sql:postgres）；format 为 /sessions/{sid}/explain
// 返回的 format（json | table，空则按内容判断）；plan 可以是该接口返回的 result（{columns, rows}）、计划 JSON 文本、
// 已解析的 JSON（对象或数组）或 SQLite 的行数组。认不出的计划返回空 nodes（界面退回显示 raw），不报错。
func Parse(language, format string, plan json.RawMessage) Result {
	v, err := decode(plan)
	if err != nil {
		return Result{Nodes: []Node{}, Raw: string(plan)}
	}
	format = strings.ToLower(strings.TrimSpace(format))
	lang := strings.ToLower(strings.TrimSpace(language))
	// explain 接口的 result：{columns, rows}
	var columns []string
	if m, ok := v.(map[string]any); ok {
		if rows, ok := m["rows"].([]any); ok {
			if cols, ok := m["columns"].([]any); ok {
				for _, c := range cols {
					if cm, ok := c.(map[string]any); ok {
						columns = append(columns, str(cm["name"]))
					} else {
						columns = append(columns, str(c))
					}
				}
			}
			if format != "table" && len(rows) > 0 {
				if r0, ok := rows[0].([]any); ok && len(r0) > 0 {
					if s, ok := r0[0].(string); ok && looksJSON(s) {
						if inner, err := decode(json.RawMessage(s)); err == nil {
							v = inner
							format = "json"
						}
					}
				}
			}
			if format != "json" {
				return tableResult(lang, columns, rows)
			}
		}
	}
	// 文本里装着 JSON
	if s, ok := v.(string); ok {
		if !looksJSON(s) {
			return Result{Nodes: []Node{}, Raw: s}
		}
		inner, err := decode(json.RawMessage(s))
		if err != nil {
			return Result{Nodes: []Node{}, Raw: s}
		}
		v = inner
	}
	// 行数组（SQLite）
	if arr, ok := v.([]any); ok && len(arr) > 0 {
		if _, isRow := arr[0].([]any); isRow {
			return tableResult(lang, nil, arr)
		}
	}
	raw := pretty(v)
	var roots []*tnode
	switch {
	case isPG(v):
		roots = pgPlan(v)
	default:
		if m, ok := v.(map[string]any); ok {
			if qp, ok := m["query_plan"].(map[string]any); ok {
				roots = []*tnode{mysqlV2(qp)}
			} else if _, ok := m["operation"]; ok {
				roots = []*tnode{mysqlV2(m)}
			} else if qb, ok := m["query_block"].(map[string]any); ok {
				roots = []*tnode{queryBlock(qb)}
			}
		}
	}
	return Result{Nodes: flatten(roots), Raw: raw}
}

func looksJSON(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}

func decode(raw json.RawMessage) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func pretty(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

func flatten(roots []*tnode) []Node {
	out := []Node{}
	var walk func(ns []*tnode, parent, depth int)
	walk = func(ns []*tnode, parent, depth int) {
		for _, t := range ns {
			n := t.n
			n.ID = len(out) + 1
			n.Parent = parent
			n.Depth = depth
			if len(n.Warnings) > 0 {
				n.Warning = n.Warnings[0]
			}
			out = append(out, n)
			walk(t.children, n.ID, depth+1)
		}
	}
	walk(roots, 0, 0)
	return out
}

// ---------- 取值工具 ----------

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func numOf(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(x, "%")), 64)
		return f, err == nil
	}
	return 0, false
}

func fp(v any) *float64 {
	f, ok := numOf(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func strList(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		if s := str(v); s != "" {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, str(x))
	}
	return out
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (t *tnode) stat(k, v string) { t.n.Stats = append(t.n.Stats, [2]string{k, v}) }

func (t *tnode) warn(w string) {
	for _, x := range t.n.Warnings {
		if x == w {
			return
		}
	}
	t.n.Warnings = append(t.n.Warnings, w)
}

// ---------- MySQL / MariaDB EXPLAIN FORMAT=JSON（第 1 版，网页版同款） ----------

var ops = map[string]string{
	"ordering_operation": "ORDER BY", "grouping_operation": "GROUP BY", "duplicates_removal": "DISTINCT", "windowing": "WINDOW",
	"nested_loop": "NESTED LOOP", "union_result": "UNION", "buffer_result": "BUFFER",
	// MariaDB
	"filesort": "ORDER BY", "temporary_table": "TEMPORARY TABLE", "read_sorted_file": "READ SORTED FILE",
}

func tableNode(t map[string]any) *tnode {
	name := str(t["table_name"])
	if name == "" {
		name = "?"
	}
	n := &tnode{n: Node{Kind: "table", Label: name, Access: str(t["access_type"])}}
	if k := str(t["key"]); k != "" {
		if parts := strList(t["used_key_parts"]); len(parts) > 0 {
			k += "(" + strings.Join(parts, ", ") + ")"
		}
		n.stat("key", k)
	} else if pk := strList(t["possible_keys"]); len(pk) > 0 {
		n.stat("possible_keys", strings.Join(pk, ", "))
	}
	if ref := strList(t["ref"]); len(ref) > 0 {
		n.stat("ref", strings.Join(ref, ", "))
	}
	rows := t["rows_examined_per_scan"]
	if rows == nil {
		rows = t["rows"] // MariaDB
	}
	if rows != nil {
		n.stat("rows", str(rows))
		n.n.Rows = fp(rows)
	}
	if f, ok := t["filtered"]; ok {
		n.stat("filtered", str(f)+"%")
	}
	if ci := obj(t["cost_info"]); ci != nil && ci["prefix_cost"] != nil {
		n.stat("cost", str(ci["prefix_cost"]))
		n.n.Cost = fp(ci["prefix_cost"])
	} else if c, ok := t["cost"]; ok { // MariaDB 新版
		n.stat("cost", str(c))
		n.n.Cost = fp(c)
	}
	if b, _ := t["using_index"].(bool); b {
		n.stat("using_index", "")
	}
	// MariaDB ANALYZE FORMAT=JSON
	if r, ok := t["r_rows"]; ok {
		if a := fp(r); a != nil {
			if loops := fp(t["r_loops"]); loops != nil && *loops > 1 {
				v := *a * *loops
				a = &v
			}
			n.n.ActualRows = a
		}
	}
	if tm, ok := t["r_total_time_ms"]; ok {
		n.n.TimeMS = fp(tm)
	}
	if c := str(t["attached_condition"]); c != "" {
		n.n.Detail = c
	}
	access := n.n.Access
	if access == "ALL" {
		n.warn("full_scan")
	}
	if access == "index" && t["attached_condition"] == nil && t["using_index"] != true {
		n.warn("full_index")
	}
	if mq := obj(obj(t["materialized_from_subquery"])["query_block"]); mq != nil {
		n.children = append(n.children, queryBlock(mq))
	}
	for _, k := range []string{"attached_subqueries", "optimized_away_subqueries"} {
		for _, q := range asList(t[k]) {
			if qb := obj(obj(q)["query_block"]); qb != nil {
				n.children = append(n.children, queryBlock(qb))
			}
		}
	}
	return n
}

func asList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		return []any{x}
	}
	return nil
}

func expand(o map[string]any, into *[]*tnode) {
	if o == nil {
		return
	}
	if t := obj(o["table"]); t != nil {
		*into = append(*into, tableNode(t))
	}
	if nl, ok := o["nested_loop"].([]any); ok {
		n := &tnode{n: Node{Kind: "nested_loop", Label: ops["nested_loop"]}}
		for _, x := range nl {
			expand(obj(x), &n.children)
		}
		*into = append(*into, n)
	}
	for _, k := range []string{"ordering_operation", "grouping_operation", "duplicates_removal", "windowing", "buffer_result", "filesort", "temporary_table", "read_sorted_file"} {
		v := obj(o[k])
		if v == nil {
			continue
		}
		n := &tnode{n: Node{Kind: k, Label: ops[k]}}
		if b, _ := v["using_temporary_table"].(bool); b || k == "temporary_table" {
			n.warn("temporary")
		}
		if b, _ := v["using_filesort"].(bool); b || k == "filesort" {
			n.warn("filesort")
		}
		expand(v, &n.children)
		*into = append(*into, n)
	}
	if u := obj(o["union_result"]); u != nil {
		label := ops["union_result"]
		if tn := str(u["table_name"]); tn != "" {
			label += " " + tn
		}
		n := &tnode{n: Node{Kind: "union_result", Label: label}}
		if b, _ := u["using_temporary_table"].(bool); b {
			n.warn("temporary")
		}
		for _, q := range asList(u["query_specifications"]) {
			if qb := obj(obj(q)["query_block"]); qb != nil {
				n.children = append(n.children, queryBlock(qb))
			}
		}
		*into = append(*into, n)
	}
	for _, k := range []string{"optimized_away_subqueries", "select_list_subqueries", "having_subqueries", "subqueries"} {
		for _, q := range asList(o[k]) {
			if qb := obj(obj(q)["query_block"]); qb != nil {
				*into = append(*into, queryBlock(qb))
			}
		}
	}
}

func queryBlock(qb map[string]any) *tnode {
	label := "QUERY"
	if id, ok := qb["select_id"]; ok && id != nil {
		label = "SELECT #" + str(id)
	}
	n := &tnode{n: Node{Kind: "query_block", Label: label}}
	if ci := obj(qb["cost_info"]); ci != nil && ci["query_cost"] != nil {
		n.stat("cost", str(ci["query_cost"]))
		n.n.Cost = fp(ci["query_cost"])
	} else if c, ok := qb["cost"]; ok {
		n.stat("cost", str(c))
		n.n.Cost = fp(c)
	}
	if m := str(qb["message"]); m != "" {
		n.stat("message", m)
	}
	if tm, ok := qb["r_total_time_ms"]; ok {
		n.n.TimeMS = fp(tm)
	}
	expand(qb, &n.children)
	return n
}

// ---------- MySQL 8.3 起 explain_json_format_version=2（EXPLAIN [ANALYZE] FORMAT=JSON） ----------

func mysqlV2(m map[string]any) *tnode {
	label := str(m["operation"])
	if label == "" {
		label = "?"
	}
	n := &tnode{n: Node{Kind: "operation", Label: label, Access: str(m["access_type"])}}
	if tn := str(m["table_name"]); tn != "" {
		n.n.Kind = "table"
		n.stat("table", tn)
	}
	if k := str(m["index_name"]); k != "" {
		n.stat("key", k)
	}
	if c, ok := m["estimated_total_cost"]; ok {
		n.n.Cost = fp(c)
		n.stat("cost", str(c))
	}
	if r, ok := m["estimated_rows"]; ok {
		n.n.Rows = fp(r)
		n.stat("rows", str(r))
	}
	if r, ok := m["actual_rows"]; ok {
		if a := fp(r); a != nil {
			if loops := fp(m["actual_loops"]); loops != nil && *loops > 1 {
				v := *a * *loops
				a = &v
			}
			n.n.ActualRows = a
		}
	}
	if t, ok := m["actual_last_row_ms"]; ok {
		if a := fp(t); a != nil {
			if loops := fp(m["actual_loops"]); loops != nil && *loops > 1 {
				v := *a * *loops
				a = &v
			}
			n.n.TimeMS = a
		}
	}
	if c := str(m["condition"]); c != "" {
		n.n.Detail = c
	}
	switch strings.ToLower(n.n.Access) {
	case "table":
		n.warn("full_scan")
	case "index":
		if m["condition"] == nil && m["covering"] != true {
			n.warn("full_index")
		}
	case "sort":
		n.warn("filesort")
	}
	low := strings.ToLower(label)
	if strings.Contains(low, "temporary") || strings.HasPrefix(low, "materialize") {
		n.warn("temporary")
	}
	for _, in := range asList(m["inputs"]) {
		if im := obj(in); im != nil {
			n.children = append(n.children, mysqlV2(im))
		}
	}
	misestimate(n)
	return n
}

// ---------- 表格形式：SQLite EXPLAIN QUERY PLAN（id, parent, notused, detail）与 MySQL 传统 EXPLAIN ----------

func tableResult(lang string, columns []string, rows []any) Result {
	var raw strings.Builder
	for i, r := range rows {
		cells, _ := r.([]any)
		if i > 0 {
			raw.WriteByte('\n')
		}
		parts := make([]string, len(cells))
		for j, c := range cells {
			if c == nil {
				parts[j] = "NULL"
			} else {
				parts[j] = str(c)
			}
		}
		raw.WriteString(strings.Join(parts, "  "))
	}
	low := make([]string, len(columns))
	for i, c := range columns {
		low[i] = strings.ToLower(c)
	}
	colIdx := func(name string) int {
		for i, c := range low {
			if c == name {
				return i
			}
		}
		return -1
	}
	// MySQL 传统 EXPLAIN：按 table 列判断
	if colIdx("select_type") >= 0 && colIdx("table") >= 0 || (lang == "sql:mysql" && colIdx("table") >= 0) {
		return Result{Nodes: flatten(mysqlTable(colIdx, rows)), Raw: raw.String()}
	}
	return Result{Nodes: flatten(sqlitePlan(rows)), Raw: raw.String()}
}

func cell(r []any, i int) string {
	if i < 0 || i >= len(r) {
		return ""
	}
	return str(r[i])
}

func sqlitePlan(rows []any) []*tnode {
	byID := map[string]*tnode{}
	var roots []*tnode
	for _, r := range rows {
		cells, _ := r.([]any)
		id, parent, detail := cell(cells, 0), cell(cells, 1), cell(cells, 3)
		n := &tnode{n: Node{Kind: "step", Label: detail}}
		up := strings.ToUpper(detail)
		if strings.HasPrefix(up, "SCAN ") || up == "SCAN" {
			if !(strings.Contains(up, " USING ") && strings.Contains(up, "INDEX")) {
				n.warn("full_scan")
			}
		}
		if strings.Contains(up, "USE TEMP B-TREE") {
			n.warn("temporary")
		}
		byID[id] = n
		if p := byID[parent]; p != nil && parent != "0" {
			p.children = append(p.children, n)
		} else {
			roots = append(roots, n)
		}
	}
	return roots
}

func mysqlTable(colIdx func(string) int, rows []any) []*tnode {
	var out []*tnode
	for _, r := range rows {
		cells, _ := r.([]any)
		name := cell(cells, colIdx("table"))
		if name == "" {
			name = "?"
		}
		n := &tnode{n: Node{Kind: "table", Label: name, Access: cell(cells, colIdx("type"))}}
		if id := cell(cells, colIdx("id")); id != "" {
			n.stat("select", id+" "+cell(cells, colIdx("select_type")))
		}
		if k := cell(cells, colIdx("key")); k != "" {
			n.stat("key", k)
		} else if pk := cell(cells, colIdx("possible_keys")); pk != "" {
			n.stat("possible_keys", pk)
		}
		if ref := cell(cells, colIdx("ref")); ref != "" {
			n.stat("ref", ref)
		}
		if rws := cell(cells, colIdx("rows")); rws != "" {
			n.stat("rows", rws)
			n.n.Rows = fp(rws)
		}
		if f := cell(cells, colIdx("filtered")); f != "" {
			n.stat("filtered", f+"%")
		}
		extra := cell(cells, colIdx("extra"))
		if extra != "" {
			n.n.Detail = extra
		}
		if n.n.Access == "ALL" {
			n.warn("full_scan")
		}
		if n.n.Access == "index" && !strings.Contains(extra, "Using index") && !strings.Contains(extra, "Using where") {
			n.warn("full_index")
		}
		if strings.Contains(extra, "Using temporary") {
			n.warn("temporary")
		}
		if strings.Contains(extra, "Using filesort") {
			n.warn("filesort")
		}
		out = append(out, n)
	}
	return out
}

// ---------- PostgreSQL EXPLAIN (FORMAT JSON) ----------

func isPG(v any) bool {
	switch x := v.(type) {
	case []any:
		if len(x) > 0 {
			return obj(x[0]) != nil && obj(obj(x[0])["Plan"]) != nil
		}
	case map[string]any:
		return obj(x["Plan"]) != nil || x["Node Type"] != nil
	}
	return false
}

func pgPlan(v any) []*tnode {
	var roots []*tnode
	add := func(top map[string]any) {
		p := obj(top["Plan"])
		if p == nil && top["Node Type"] != nil {
			p = top
		}
		if p == nil {
			return
		}
		n := pgNode(p)
		if t, ok := top["Planning Time"]; ok {
			n.stat("planning_ms", str(t))
		}
		if t, ok := top["Execution Time"]; ok {
			n.stat("execution_ms", str(t))
		}
		roots = append(roots, n)
	}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if m := obj(e); m != nil {
				add(m)
			}
		}
	case map[string]any:
		add(x)
	}
	return roots
}

// PG 的条件类字段，按显示顺序。
var pgConds = []string{"Index Cond", "Recheck Cond", "Hash Cond", "Merge Cond", "Join Filter", "Filter", "One-Time Filter", "TID Cond"}

func pgNode(p map[string]any) *tnode {
	typ := str(p["Node Type"])
	label := typ
	if s := str(p["Strategy"]); s != "" && (typ == "Aggregate" || typ == "SetOp") && s != "Plain" {
		label = s + " " + typ
	}
	// 与 PG 文本格式一致：Hash Join + Left → Hash Left Join，Nested Loop + Anti → Nested Loop Anti Join
	if jt := str(p["Join Type"]); jt != "" && jt != "Inner" {
		switch {
		case strings.HasSuffix(typ, " Join"):
			label = strings.TrimSuffix(typ, " Join") + " " + jt + " Join"
		case typ == "Nested Loop":
			label = typ + " " + jt + " Join"
		}
	}
	if pd, _ := p["Parallel Aware"].(bool); pd {
		label = "Parallel " + label
	}
	rel := str(p["Relation Name"])
	if rel == "" {
		rel = str(p["CTE Name"])
	}
	if rel == "" {
		rel = str(p["Function Name"])
	}
	if rel != "" {
		target := rel
		if sch := str(p["Schema"]); sch != "" {
			target = sch + "." + rel
		}
		label += " on " + target
		if al := str(p["Alias"]); al != "" && al != rel {
			label += " " + al
		}
	} else if al := str(p["Alias"]); al != "" && strings.Contains(typ, "Scan") {
		label += " on " + al
	}
	if ix := str(p["Index Name"]); ix != "" {
		label += " using " + ix
	}
	n := &tnode{n: Node{Kind: typ, Label: label}}
	if ix := str(p["Index Name"]); ix != "" {
		n.stat("key", ix)
	}
	if c, ok := p["Total Cost"]; ok {
		n.n.Cost = fp(c)
		n.stat("cost", str(p["Startup Cost"])+".."+str(c))
	}
	if r, ok := p["Plan Rows"]; ok {
		n.n.Rows = fp(r)
		n.stat("rows", str(r))
	}
	if w, ok := p["Plan Width"]; ok {
		n.stat("width", str(w))
	}
	loops := 1.0
	if l := fp(p["Actual Loops"]); l != nil {
		loops = *l
		if loops > 1 {
			n.stat("loops", str(p["Actual Loops"]))
		}
	}
	if a := fp(p["Actual Rows"]); a != nil {
		v := *a * math.Max(loops, 1)
		n.n.ActualRows = &v
	}
	if t := fp(p["Actual Total Time"]); t != nil {
		v := math.Round(*t*math.Max(loops, 1)*1000) / 1000
		n.n.TimeMS = &v
	}
	if r, ok := p["Rows Removed by Filter"]; ok {
		n.stat("removed", str(r))
	}
	if sk := strList(p["Sort Key"]); len(sk) > 0 {
		n.stat("sort_key", strings.Join(sk, ", "))
	}
	if gk := strList(p["Group Key"]); len(gk) > 0 {
		n.stat("group_key", strings.Join(gk, ", "))
	}
	if sm := str(p["Sort Method"]); sm != "" {
		n.stat("sort_method", sm)
	}
	if pr := str(p["Parent Relationship"]); pr != "" && pr != "Outer" {
		n.stat("relationship", pr)
	}
	if w := str(p["Workers Planned"]); w != "" {
		n.stat("workers", w)
	}
	var conds []string
	for _, k := range pgConds {
		if c := str(p[k]); c != "" {
			conds = append(conds, k+": "+c)
		}
	}
	n.n.Detail = strings.Join(conds, "\n")
	switch typ {
	case "Seq Scan":
		n.warn("full_scan")
	case "Sort", "Incremental Sort":
		if strings.EqualFold(str(p["Sort Space Type"]), "Disk") || strings.Contains(strings.ToLower(str(p["Sort Method"])), "external") {
			n.warn("filesort")
		}
	case "Hash":
		if b := fp(p["Hash Batches"]); b != nil && *b > 1 {
			n.warn("temporary")
		}
	}
	for _, c := range asList(p["Plans"]) {
		if cm := obj(c); cm != nil {
			n.children = append(n.children, pgNode(cm))
		}
	}
	misestimate(n)
	return n
}

// misestimate 估算与实际行数相差 10 倍以上（且都不小）时提示。
func misestimate(n *tnode) {
	if n.n.Rows == nil || n.n.ActualRows == nil {
		return
	}
	e, a := *n.n.Rows, *n.n.ActualRows
	if math.Max(e, a) < 1000 {
		return
	}
	if math.Max(e, a)/math.Max(1, math.Min(e, a)) >= 10 {
		n.warn("misestimate")
	}
}

// String 方便调试：按缩进输出树。
func (r Result) String() string {
	var b strings.Builder
	for _, n := range r.Nodes {
		fmt.Fprintf(&b, "%s%s", strings.Repeat("  ", n.Depth), n.Label)
		if len(n.Warnings) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(n.Warnings, ","))
		}
		b.WriteByte('\n')
	}
	return b.String()
}
