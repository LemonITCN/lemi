package render

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
)

var _ = golden.Updating

func call(t *testing.T, name string, params any) map[string]any {
	t.Helper()
	fn, ok := Methods()[name]
	if !ok {
		t.Fatalf("没有方法 %s", name)
	}
	raw, _ := json.Marshal(params)
	res, err := fn(context.Background(), raw)
	if err != nil {
		t.Fatalf("%s 出错：%v", name, err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("%s 的返回不能编码成 JSON：%v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s 的返回不是对象：%s", name, b)
	}
	return out
}

func callErr(t *testing.T, name string, params string) error {
	t.Helper()
	_, err := Methods()[name](context.Background(), json.RawMessage(params))
	return err
}

func chartJSON(t *testing.T, file string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("chart/testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMethodNames(t *testing.T) {
	want := []string{"core.icons", "core.palette", "render.chart", "render.chart_svg", "render.mermaid", "render.erd", "render.erd_edges",
		"render.erd_svg", "render.scene_svg", "render.report_html", "md.parse", "lang.tokens", "lang.split", "lang.statement_at", "lang.format",
		"lang.signature", "lang.classify", "grid.copy", "grid.parse_paste", "grid.cell_text", "grid.parse_value", "grid.changeset",
		"explain.parse", "selftest.samples"}
	m := Methods()
	for _, n := range want {
		if m[n] == nil {
			t.Errorf("缺少方法 %s", n)
		}
	}
	if len(m) != len(want) {
		t.Errorf("方法数 %d，期望 %d", len(m), len(want))
	}
}

func TestCoreAndCharts(t *testing.T) {
	icons := call(t, "core.icons", map[string]any{})["icons"].(map[string]any)
	if icons["database"] == nil || icons["mysql"] == nil {
		t.Fatal("图标缺少 database / mysql")
	}
	pal := call(t, "core.palette", map[string]any{"theme": "dark"})
	if pal["bg"] != "#191919" || len(pal["chart.series"].([]any)) == 0 || pal["syntax.keyword"] == nil {
		t.Fatalf("深色颜色表：%v", pal)
	}
	for _, th := range []string{"light", "dark"} {
		p := call(t, "core.palette", map[string]any{"theme": th})
		if mon, _ := p["chart.monitor"].([]any); len(mon) != 2 {
			t.Fatalf("%s 缺少 chart.monitor 两色：%v", th, p["chart.monitor"])
		}
		for _, k := range []string{"success_soft", "danger_soft", "warning_soft", "chart.pointer", "chart.pointer_shadow"} {
			if v, _ := p[k].(string); len(v) != 7 && len(v) != 9 {
				t.Fatalf("%s 的 %s 不是颜色：%v", th, k, p[k])
			}
		}
	}
	// 按坐标轴触发的提示：场景里带 axis_pointer 与 axis_tips
	mon := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "monitor-bytes.json"), "width": 640, "height": 240})["scene"].(map[string]any)
	if ap, _ := mon["axis_pointer"].(map[string]any); ap == nil || ap["type"] != "line" {
		t.Fatalf("axis_pointer：%v", mon["axis_pointer"])
	}
	if tips, _ := mon["axis_tips"].([]any); len(tips) != 60 || tips[0].(map[string]any)["line_x"] == nil {
		t.Fatalf("axis_tips：%d", len(tips))
	}
	sc := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json"), "width": 640, "height": 360, "theme": "light"})["scene"].(map[string]any)
	if sc["w"] != float64(640) || len(sc["items"].([]any)) == 0 || len(sc["acts"].([]any)) == 0 {
		t.Fatalf("图表场景：%v", sc["w"])
	}
	// state：数组与 {acts} 两种写法结果相同
	act := sc["acts"].([]any)[0]
	a := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json"), "state": []any{act}})
	b := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json"), "state": map[string]any{"acts": []any{act}}})
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	jc, _ := json.Marshal(call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json")}))
	if string(ja) != string(jb) || string(ja) == string(jc) {
		t.Fatal("state 的两种写法应等价，且关掉图例后画面应变化")
	}
	// 3D：带 camera 重新请求
	s3 := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar3d.json"), "camera": map[string]any{"alpha": 10, "beta": 80, "distance": 200}})["scene"].(map[string]any)
	if cam, ok := s3["camera"].(map[string]any); !ok || cam["beta"] != float64(80) {
		t.Fatalf("3D 视角：%v", s3["camera"])
	}
	svg := call(t, "render.chart_svg", map[string]any{"chart": chartJSON(t, "pie-basic.json"), "width": 400, "height": 300})["svg"].(string)
	if !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, `width="400"`) {
		t.Fatal("图表 SVG")
	}
	mm := call(t, "render.chart", map[string]any{"chart": map[string]any{"kind": "mermaid", "code": "graph TD\nA-->B"}})
	if mm["scene"] == nil {
		t.Fatal("kind=mermaid 的图也能画")
	}
	if err := callErr(t, "render.chart", `{"chart": {"kind": "echarts", "option": "x"}}`); err != nil {
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.Code != "bad_request" {
			t.Fatalf("坏图表应为 bad_request：%v", err)
		}
	}
	if err := callErr(t, "render.chart", `{"chart": null}`); err == nil {
		t.Fatal("缺少 chart 应报错")
	}
}

func TestMermaidERD(t *testing.T) {
	ok := call(t, "render.mermaid", map[string]any{"code": "sequenceDiagram\nA->>B: hi", "theme": "light"})
	if ok["error"] != nil || ok["w"].(float64) <= 0 {
		t.Fatalf("Mermaid：%v", ok["error"])
	}
	bad := call(t, "render.mermaid", map[string]any{"code": "graph TD\nA-->", "theme": "light"})
	if e, _ := bad["error"].(map[string]any); e == nil || e["line"] == nil || bad["scene"] == nil {
		t.Fatalf("语法错误应同时给 scene 与 error：%v", bad["error"])
	}
	req := map[string]any{
		"tables": []any{
			map[string]any{"key": "users", "name": "users", "columns": []any{map[string]any{"name": "id", "type": "int", "pk": true}}},
			map[string]any{"key": "orders", "name": "orders", "columns": []any{map[string]any{"name": "id", "type": "int", "pk": true}, map[string]any{"name": "user_id", "type": "int", "fk": true}}},
		},
		"fks": []any{map[string]any{"from": "orders", "from_cols": []any{"user_id"}, "to": "users", "to_cols": []any{"id"}, "name": "fk_u"}},
	}
	res := call(t, "render.erd", req)
	nodes := res["nodes"].(map[string]any)
	if nodes["users"] == nil || nodes["orders"] == nil || len(res["fks"].([]any)) != 1 {
		t.Fatalf("ER：%v", res)
	}
	// 每张表的 group 的 id 等于 key（界面拖动靠它）
	ids := map[string]bool{}
	for _, it := range res["scene"].(map[string]any)["items"].([]any) {
		if m := it.(map[string]any); m["t"] == "group" {
			id, _ := m["id"].(string)
			ids[id] = true
		}
	}
	if !ids["users"] || !ids["orders"] || !ids["__edges"] {
		t.Fatalf("分组 id：%v", ids)
	}
	// 没给 options 时显示类型
	svg := call(t, "render.erd_svg", req)["svg"].(string)
	if !strings.Contains(svg, ">int<") {
		t.Fatal("默认应显示列类型")
	}
	edges := call(t, "render.erd_edges", map[string]any{"nodes": res["nodes"], "fks": res["fks"]})
	if len(edges["scene"].(map[string]any)["items"].([]any)) == 0 {
		t.Fatal("只重算连线")
	}
	// scene_svg 往返
	out := call(t, "render.scene_svg", map[string]any{"scene": res["scene"]})
	if !strings.HasPrefix(out["svg"].(string), "<svg") {
		t.Fatal("scene_svg")
	}
}

func TestMarkdownLangGrid(t *testing.T) {
	blocks := call(t, "md.parse", map[string]any{"text": "# 标题\n\n```sql\nSELECT 1\n```\n"})["blocks"].([]any)
	code := blocks[1].(map[string]any)
	if code["t"] != "code" || code["tokens"] == nil {
		t.Fatalf("代码块应带词法：%v", code)
	}
	nt := call(t, "md.parse", map[string]any{"text": "```sql\nSELECT 1\n```", "lang_tokens": false})["blocks"].([]any)
	if nt[0].(map[string]any)["tokens"] != nil {
		t.Fatal("lang_tokens=false 时不带词法")
	}
	toks := call(t, "lang.tokens", map[string]any{"language": "sql:mysql", "text": "SELECT 1"})["tokens"].([]any)
	if len(toks) == 0 || toks[0].([]any)[2] != "keyword" {
		t.Fatalf("词法：%v", toks)
	}
	if st := call(t, "lang.split", map[string]any{"language": "redis", "text": "GET a\nSET b 1"})["statements"].([]any); len(st) != 2 {
		t.Fatal("切分")
	}
	at := call(t, "lang.statement_at", map[string]any{"language": "sql:mysql", "text": "SELECT 1;\nSELECT 2", "pos": 12})
	if at["start"] != float64(10) || at["found"] != true {
		t.Fatalf("当前语句：%v", at)
	}
	if none := call(t, "lang.statement_at", map[string]any{"language": "sql:mysql", "text": "  ", "pos": 1}); none["found"] != false {
		t.Fatal("空文本没有语句")
	}
	f := call(t, "lang.format", map[string]any{"language": "sql:mysql", "text": "select a,b from t where x=1", "keyword_case": "upper"})["text"].(string)
	if !strings.Contains(f, "SELECT") || !strings.Contains(f, "\nFROM") {
		t.Fatalf("格式化：%q", f)
	}
	if err := callErr(t, "lang.format", `{"language": "cobol", "text": "x"}`); err == nil {
		t.Fatal("未知语言格式化应报错")
	}
	sig := call(t, "lang.signature", map[string]any{"language": "sql:mysql", "text": "SELECT SUBSTRING('abc', ", "pos": 24})
	if sig["label"] == "" || sig["active"] != float64(1) {
		t.Fatalf("参数提示：%v", sig)
	}
	cl := call(t, "lang.classify", map[string]any{"language": "sql:mysql", "text": "DELETE FROM t"})["statements"].([]any)
	if c := cl[0].(map[string]any); c["dangerous"] != true || c["read_only"] != false {
		t.Fatalf("分类：%v", c)
	}
	cp := call(t, "grid.copy", map[string]any{"format": "insert", "language": "sql:postgres", "table": "t",
		"columns": []any{map[string]any{"name": "id", "kind": "int"}}, "rows": []any{[]any{"1"}}})["text"].(string)
	if cp != `INSERT INTO "t" ("id") VALUES (1);` {
		t.Fatalf("复制：%s", cp)
	}
	rows := call(t, "grid.parse_paste", map[string]any{"text": "a\tb\n1\t2\n"})["rows"].([]any)
	if len(rows) != 2 {
		t.Fatal("粘贴")
	}
	ct := call(t, "grid.cell_text", map[string]any{"value": nil, "kind": "int"})
	if ct["display"] != "NULL" || ct["style"] != "null" {
		t.Fatalf("单元格文本：%v", ct)
	}
	pv := call(t, "grid.parse_value", map[string]any{"text": "0xABCD", "kind": "binary"})["value"].(map[string]any)
	if pv["$bin"] != "q80=" {
		t.Fatalf("十六进制转二进制：%v", pv)
	}
	if err := callErr(t, "grid.parse_value", `{"text": "abc", "kind": "int"}`); err == nil {
		t.Fatal("非数字应报错")
	}
	cs := call(t, "grid.changeset", map[string]any{"db": "app", "table": "t", "key": []any{"id"},
		"columns": []any{map[string]any{"name": "id", "origin": "id", "table": "t"}, map[string]any{"name": "n", "origin": "n", "table": "t"}},
		"edits":   []any{map[string]any{"op": "update", "row": []any{"1", "a"}, "set": map[string]any{"1": "b"}}}})
	if ch := cs["changes"].([]any); len(ch) != 1 || ch[0].(map[string]any)["old"].(map[string]any)["n"] != "a" {
		t.Fatalf("变更集：%v", cs)
	}
}

func TestExplainSamplesReport(t *testing.T) {
	ex := call(t, "explain.parse", map[string]any{"language": "sql:sqlite", "format": "table", "plan": map[string]any{"rows": []any{[]any{"2", "0", "0", "SCAN t"}}}})
	if n := ex["nodes"].([]any); len(n) != 1 || n[0].(map[string]any)["warning"] != "full_scan" {
		t.Fatalf("执行计划：%v", ex)
	}
	s := call(t, "selftest.samples", map[string]any{})
	if len(s["charts"].([]any)) < 19 || len(s["mermaid"].([]any)) < 7 || !strings.Contains(s["markdown"].(string), "```mermaid") || len(s["erd"].([]any)) == 0 {
		t.Fatal("自测样例数量不够")
	}
	// 每个样例都能渲染
	for _, c := range s["charts"].([]any) {
		cm := c.(map[string]any)
		sc := call(t, "render.chart", map[string]any{"chart": cm["chart"], "width": 640, "height": 360})["scene"].(map[string]any)
		if len(sc["items"].([]any)) == 0 {
			t.Errorf("样例 %s 没有画出东西", cm["title"])
		}
	}
	for _, c := range s["mermaid"].([]any) {
		cm := c.(map[string]any)
		if r := call(t, "render.mermaid", map[string]any{"code": cm["code"]}); r["error"] != nil {
			t.Errorf("样例 %s 有语法错误：%v", cm["title"], r["error"])
		}
	}
	html := call(t, "render.report_html", map[string]any{"report": map[string]any{"title": "T", "body": "# 你好\n\n```mermaid\ngraph TD\nA-->B\n```", "snapshot": map[string]any{}}, "theme": "light"})["html"].(string)
	if !strings.Contains(html, "<h1>你好</h1>") || !strings.Contains(html, "<svg") {
		t.Fatal("报告 HTML")
	}
}

func TestEnvAndComplete(t *testing.T) {
	defer SetEnv("light", json.RawMessage(`null`))
	before := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json")})
	SetEnv("dark", nil)
	if pal := call(t, "core.palette", map[string]any{}); pal["bg"] != "#191919" {
		t.Fatal("SetEnv 的主题应生效")
	}
	if pal := call(t, "core.palette", map[string]any{"theme": "light"}); pal["bg"] != "#ffffff" {
		t.Fatal("参数里的主题优先")
	}
	// 更宽的字体：文字排版应变化
	wide := make([]float64, 95)
	for i := range wide {
		wide[i] = 11
	}
	m, _ := json.Marshal(map[string]any{"size": 12, "line_height": 18, "ascent": 12, "descent": 4, "ascii": wide, "cjk": 14, "default": 9, "mono": map[string]any{"char": 8}})
	SetEnv("light", m)
	after := call(t, "render.chart", map[string]any{"chart": chartJSON(t, "bar-basic.json")})
	jb, _ := json.Marshal(before)
	ja, _ := json.Marshal(after)
	if string(ja) == string(jb) {
		t.Fatal("换了字体度量后排版应变化")
	}
	SetEnv("", json.RawMessage(`{"size": -1}`)) // 坏度量忽略，主题不变
	if pal := call(t, "core.palette", map[string]any{}); pal["bg"] != "#ffffff" {
		t.Fatal("空主题不应改主题")
	}

	res, err := Complete("sql:mysql", "SELECT * FROM us", 16, map[string]any{"tables": map[string]any{"users": []any{"id", "name"}, "orders": []any{"id"}}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"label":"users"`) || !strings.Contains(string(b), `"from":14`) {
		t.Fatalf("补全：%s", b)
	}
	if _, err := Complete("", "x", 0, nil); err == nil {
		t.Fatal("缺少语言应报错")
	}
}

// lang.classify 的原因按 lang 参数给出，缺省用 SetLang 记下的界面语言。
func TestClassifyReasonLang(t *testing.T) {
	defer SetLang("zh-CN")
	reason := func(params map[string]any) string {
		st := call(t, "lang.classify", params)["statements"].([]any)
		return st[0].(map[string]any)["reason"].(string)
	}
	p := map[string]any{"language": "sql:mysql", "text": "DELETE FROM t"}
	if r := reason(p); r != "没有 WHERE 条件，会影响整张表" {
		t.Fatalf("缺省中文：%q", r)
	}
	SetLang("en-US")
	if r := reason(p); r != "No WHERE clause; affects the whole table" {
		t.Fatalf("SetLang 英文：%q", r)
	}
	p["lang"] = "zh-CN"
	if r := reason(p); r != "没有 WHERE 条件，会影响整张表" {
		t.Fatalf("参数优先：%q", r)
	}
	SetLang("fr") // 不认识的语言不改
	delete(p, "lang")
	if r := reason(p); r != "No WHERE clause; affects the whole table" {
		t.Fatalf("不认识的语言应忽略：%q", r)
	}
}

func TestGuard(t *testing.T) {
	fn := guard("x.boom", func(context.Context, json.RawMessage) (any, error) { panic("boom") })
	_, err := fn(context.Background(), nil)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != "render_failed" || !strings.Contains(ae.Message, "boom") {
		t.Fatalf("panic 应转成错误：%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Methods()["core.palette"](ctx, nil); !errors.As(err, &ae) || ae.Code != "canceled" {
		t.Fatalf("已取消：%v", err)
	}
}

func TestConcurrentRender(t *testing.T) {
	raw := chartJSON(t, "scatter3d.json")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p, _ := json.Marshal(map[string]any{"chart": raw, "camera": map[string]any{"alpha": i * 5, "beta": i * 10, "distance": 200}})
			if _, err := Methods()["render.chart"](context.Background(), p); err != nil {
				t.Error(err)
			}
			if i%4 == 0 {
				SetEnv("dark", nil)
			}
		}(i)
	}
	wg.Wait()
	SetEnv("light", nil)
}
