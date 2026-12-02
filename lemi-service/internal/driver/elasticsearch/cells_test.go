package elasticsearch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func TestCells(t *testing.T) {
	if v := docCell(json.RawMessage(`"文本"`), 0); v != "文本" {
		t.Fatalf("字符串应为文本：%#v", v)
	}
	if v := docCell(json.RawMessage(`null`), 0); v != nil {
		t.Fatalf("null：%#v", v)
	}
	if v, ok := docCell(json.RawMessage(`12345678901234567890`), 0).(driver.JSONValue); !ok || string(v.V.(json.RawMessage)) != "12345678901234567890" {
		t.Fatalf("数字应为 $json 原文：%#v", v)
	}
	if v, ok := docCell(json.RawMessage(`{"a": [1, 2]}`), 0).(driver.JSONValue); !ok || string(v.V.(json.RawMessage)) != `{"a":[1,2]}` {
		t.Fatalf("对象应为 $json：%#v", v)
	}
	if _, ok := docCell(json.RawMessage(`"`+strings.Repeat("长", 100)+`"`), 30).(driver.TruncValue); !ok {
		t.Fatal("超长文本应截断")
	}
	if v := tableCell(json.RawMessage(`1.5`), 0); v != "1.5" {
		t.Fatalf("表格结果的数字应为文本：%#v", v)
	}
	if v := tableCell(json.RawMessage(`true`), 0); v != "true" {
		t.Fatalf("表格结果的布尔：%#v", v)
	}
	// 界面传回的值 → 写进 _source 的 JSON
	for in, want := range map[string]string{`"s"`: `"s"`, `null`: `null`, `true`: `true`, `{"$json": 1.50}`: `1.50`, `{"$json": {"a": [1]}}`: `{"a":[1]}`,
		`{"$ext": "Int64", "v": "9007199254740993"}`: `9007199254740993`, `{"$hex": "0102"}`: `"AQI="`, `"<a&b>"`: `"<a&b>"`} {
		var v any
		dec := json.NewDecoder(strings.NewReader(in))
		dec.UseNumber()
		_ = dec.Decode(&v)
		raw, unset, err := wireJSON(v)
		if err != nil || unset || string(raw) != want {
			t.Fatalf("%s → %s（%v）", in, raw, err)
		}
	}
	if _, unset, _ := wireJSON(map[string]any{"$none": true}); !unset {
		t.Fatal("$none 表示删字段")
	}
	if _, _, err := wireJSON(map[string]any{"$default": true}); err == nil {
		t.Fatal("文档没有默认值")
	}
	// 旧值比较
	if !sameValue(json.RawMessage(`{"b":1,"a":2}`), true, map[string]any{"$json": map[string]any{"a": json.Number("2"), "b": json.Number("1.0")}}) {
		t.Fatal("对象不分键顺序、数字按数值")
	}
	if sameValue(json.RawMessage(`"x"`), true, "y") || !sameValue(nil, false, map[string]any{"$none": true}) || sameValue(json.RawMessage(`1`), true, map[string]any{"$none": true}) {
		t.Fatal("旧值比较不对")
	}
}

func TestWhereOrderCursor(t *testing.T) {
	q, err := parseWhere(`{"query": {"term": {"a": 1}}}`)
	if err != nil || string(q) != `{"term":{"a":1}}` {
		t.Fatalf("DSL 的 query：%s %v", q, err)
	}
	if q, _ := parseWhere(`{"bool": {"filter": []}}`); string(q) != `{"bool":{"filter":[]}}` {
		t.Fatalf("整个对象就是查询子句：%s", q)
	}
	if q, _ := parseWhere(`status:paid AND "a b"`); string(q) != `{"query_string":{"query":"status:paid AND \"a b\""}}` {
		t.Fatalf("query_string：%s", q)
	}
	if q, _ := parseWhere("  "); q != nil {
		t.Fatal("空条件为全部")
	}
	if _, err := parseWhere(`{"query": 1}`); err == nil {
		t.Fatal("query 必须是对象")
	}
	s, err := parseOrder("created_at:desc, name , score DESC,geo:point:asc")
	if err != nil || len(s) != 4 || string(s[0]) != `{"created_at":{"order":"desc"}}` || string(s[1]) != `{"name":{"order":"asc"}}` ||
		string(s[2]) != `{"score":{"order":"desc"}}` || string(s[3]) != `{"geo:point":{"order":"asc"}}` {
		t.Fatalf("排序解析不对：%s %v", s, err)
	}
	if s, _ := parseOrder(`[{"a": "asc"}, "_score"]`); len(s) != 2 {
		t.Fatalf("排序 JSON 数组：%s", s)
	}
	if _, err := parseOrder("a:sideways"); err != nil {
		t.Fatalf("不是 asc/desc 的后缀属于字段名：%v", err)
	}
	if _, err := parseOrder("a b c"); err == nil {
		t.Fatal("方向不对应报错")
	}
	c := browseCursor{P: "pit", A: []json.RawMessage{json.RawMessage(`[1,"x"]`)}, N: 5}
	got, err := decodeCursor(c.encode())
	if err != nil || got.P != "pit" || got.N != 5 || string(got.A[0]) != `[1,"x"]` {
		t.Fatalf("游标往返不对：%+v %v", got, err)
	}
	if _, err := decodeCursor("!!"); err == nil {
		t.Fatal("坏游标应报错")
	}
}

func TestDesignHelpers(t *testing.T) {
	for _, bad := range []string{"", "A", "_x", "-x", "+x", "a b", "a/b", "a,b", "a*", "a:b", "..", strings.Repeat("a", 256)} {
		if validIndexName(bad) == nil {
			t.Fatalf("应拒绝索引名 %q", bad)
		}
	}
	if validIndexName(".hidden-1") != nil || validIndexName("logs-2026.12") != nil {
		t.Fatal("合法的索引名被拒绝")
	}
	m, err := flatSettings(json.RawMessage(`{"index": {"number_of_replicas": 1, "routing": {"allocation": {"include": {"_tier_preference": "data_hot"}}}}, "refresh_interval": "1s"}`))
	if err != nil || len(m) != 3 || string(m["index.number_of_replicas"]) != "1" || string(m["index.refresh_interval"]) != `"1s"` ||
		string(m["index.routing.allocation.include._tier_preference"]) != `"data_hot"` {
		t.Fatalf("设置展开不对：%v %v", m, err)
	}
	if settingText(json.RawMessage(`1`)) != settingText(json.RawMessage(`"1"`)) {
		t.Fatal("设置值按文本比较")
	}
	if !isDynamicSetting("number_of_replicas") || !isDynamicSetting("index.blocks.write") || isDynamicSetting("index.number_of_shards") {
		t.Fatal("动态设置判断不对")
	}
	if unescapeName("_index_template%2Flogs") != "_index_template/logs" || unescapeName("my%index") != "my%index" {
		t.Fatal("模板引用的解码不对")
	}
	if k, n, ok := templateRef("_component_template/base"); !ok || k != "component_template" || n != "base" {
		t.Fatal("模板引用拆分不对")
	}
}
