package elasticsearch

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
)

// 还原改名的纯逻辑：映射规范化、对照备份对象的检查、模板 index_patterns 的改写、模板匹配、备份清单的写法。

func TestMappingNormalize(t *testing.T) {
	m, err := mapping([]string{DB}, map[string]string{"orders": " orders-r ", "logs": "logs", "keep": "", DB: DB, "_index_template/t": "_index_template/t", "All": "All-R"})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(m) != "map[All:All-R orders:orders-r]" {
		t.Fatalf("只留下真正改名的项：%v", m)
	}
	for name, in := range map[string]map[string]string{
		"模板不能改名":    {"_index_template/t": "_index_template/t2"},
		"整个集群不能改名":  {DB: "x"},
		"非法字符":      {"a": "a b"},
		"不能以下划线开头":  {"a": "_a"},
		"两个对象同一个目标": {"a": "c", "b": "c"},
		"超长":        {"a": strings.Repeat("x", 256)},
		"控制字符":      {"a": "a\u0001"},
	} {
		if _, err := mapping([]string{DB}, in); err == nil {
			t.Fatalf("%s：应报错", name)
		}
	}
}

func TestResolveAgainstObjects(t *testing.T) {
	s := &objectSet{}
	s.add(KindIndex, "orders", "users")
	s.add(KindDataStream, "logs-app")
	s.add(KindAlias, "all")
	s.add(KindIndexTemplate, "orders") // 模板与索引同名不冲突
	got, err := s.resolve(map[string]string{"orders": "orders-r", "all": "All-R", "logs-app": "logs-app-r"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got["orders"] != "orders-r" || got["users"] != "users" || got["all"] != "All-R" || got["logs-app"] != "logs-app-r" || len(got) != 4 {
		t.Fatalf("目标名不对：%v", got)
	}
	for name, in := range map[string]map[string]string{
		"备份里没有":         {"nope": "x"},
		"与没改名的对象重名":     {"orders": "users"},
		"索引名要小写":        {"orders": "Orders"},
		"数据流名要小写":       {"logs-app": "Logs"},
		"数据流不能以 .ds-开头": {"logs-app": ".ds-x"},
		"别名与索引重名":       {"all": "orders"},
	} {
		if _, err := s.resolve(in, true); err == nil {
			t.Fatalf("%s：应报错", name)
		}
	}
	// 导入时不按包头拒绝不认识的键（个别别名只出现在索引定义里）
	if _, err := s.resolve(map[string]string{"hidden-alias": "x"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestRewritePatterns(t *testing.T) {
	names := map[string]string{"orders": "orders-r", "logs-app": "logs-app-r"}
	rename := func(n string) string {
		if to, ok := names[n]; ok {
			return to
		}
		return n
	}
	body := json.RawMessage(`{"index_patterns":["orders","orders-*","other"],"priority":5,"template":{"settings":{"number_of_replicas":0}}}`)
	out, ps, err := rewritePatterns(body, rename, []string{"logs-app-r", "orders-r"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ps, ",") != "orders-r,orders-*,other,logs-app-r" {
		t.Fatalf("改写后的模式不对：%v", ps)
	}
	if !strings.Contains(string(out), `"index_patterns":["orders-r","orders-*","other","logs-app-r"]`) || !strings.Contains(string(out), `"priority":5`) ||
		!strings.Contains(string(out), `"template":{"settings":{"number_of_replicas":0}}`) {
		t.Fatalf("改写后的定义不对：%s", out)
	}
	// 没有改动时原样返回
	same := json.RawMessage(`{"index_patterns":"x-*","order":1}`)
	out, ps, err = rewritePatterns(same, rename, nil)
	if err != nil || string(out) != string(same) || strings.Join(ps, ",") != "x-*" {
		t.Fatalf("没有改动应原样返回：%s %v %v", out, ps, err)
	}
	// 单个字符串写法也能改
	out, _, _ = rewritePatterns(json.RawMessage(`{"index_patterns":"orders"}`), rename, nil)
	if string(out) != `{"index_patterns":["orders-r"]}` {
		t.Fatalf("单个字符串的写法：%s", out)
	}
	// 组件模板没有 index_patterns
	comp := json.RawMessage(`{"template":{}}`)
	if out, _, _ := rewritePatterns(comp, rename, []string{"x"}); string(out) != string(comp) {
		t.Fatalf("没有 index_patterns 的定义应原样返回：%s", out)
	}
}

func TestSimpleMatchAndWinner(t *testing.T) {
	for _, c := range []struct {
		p, s string
		ok   bool
	}{
		{"*", "anything", true}, {"logs-*", "logs-app", true}, {"logs-*", "log", false}, {"*-default", "logs-app-default", true},
		{"a*b*c", "aXbYc", true}, {"a*b*c", "acb", false}, {"ab*ba", "aba", false}, {"ab*ba", "abba", true}, {"exact", "exact", true},
		{"exact", "exact2", false}, {"a**b", "ab", true}, {"logs-*-*", "logs-app-default", true}, {"logs-*-*", "logs-app", false},
	} {
		if simpleMatch(c.p, c.s) != c.ok {
			t.Fatalf("simpleMatch(%q, %q) 应为 %v", c.p, c.s, c.ok)
		}
	}
	tpls := map[string]tplInfo{
		"low":  {name: "low", patterns: []string{"logs-*"}, priority: 1, dataStream: true},
		"high": {name: "high", patterns: []string{"logs-app*"}, priority: 9},
		"none": {name: "none", patterns: []string{"x"}},
	}
	if w, ok := winner(tpls, "logs-app-default"); !ok || w.name != "high" {
		t.Fatalf("应选 priority 最高的：%+v", w)
	}
	if w, ok := winner(tpls, "logs-other"); !ok || w.name != "low" || !w.dataStream {
		t.Fatalf("只有一个匹配：%+v", w)
	}
	if _, ok := winner(tpls, "metrics"); ok {
		t.Fatal("没有匹配的模板")
	}
	if ti := tplInfoOf("t", json.RawMessage(`{"index_patterns":["a"],"priority":7,"data_stream":{}}`)); ti.priority != 7 || !ti.dataStream {
		t.Fatalf("模板信息：%+v", ti)
	}
	if ti := tplInfoOf("t", json.RawMessage(`{"index_patterns":["a"],"data_stream":null}`)); ti.dataStream || ti.priority != 0 {
		t.Fatalf("data_stream 为 null 不算：%+v", ti)
	}
}

func TestManifestLayout(t *testing.T) {
	res := &ExportResult{
		Header:  Header{Templates: Templates{Component: []string{"c1"}, Index: []string{"orders"}}},
		Summary: Summary{Indices: []Counted{{Name: "orders", Docs: 3, Hash: "h1"}}, DataStreams: []Counted{{Name: "logs-app", Docs: 2, Hash: "h2"}}},
		Aliases: []string{"all"},
	}
	dbs := manifestOf(res)
	var names []string
	for _, d := range dbs {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "_,_data_stream,_alias,_component_template,_index_template" || dbs[0].Tables[0].Rows != 3 || dbs[1].Tables[0].Hash != "h2" {
		t.Fatalf("清单的库不对：%v %+v", names, dbs)
	}
	man := &backup.BackupManifest{Databases: dbs}
	s := objectsOfManifest(man)
	var got []string
	for _, o := range s.list {
		got = append(got, Key(o.kind, o.name))
	}
	if strings.Join(got, ",") != "orders,logs-app,all,_component_template/c1,_index_template/orders" {
		t.Fatalf("清单里的对象不对：%v", got)
	}
	if s.kinds["orders"] != KindIndex || s.kinds["logs-app"] != KindDataStream || s.kinds["all"] != KindAlias {
		t.Fatalf("类型不对：%v", s.kinds)
	}
	// 早期的清单只有库 _（索引与数据流都当索引）
	var old backup.BackupManifest
	_ = json.Unmarshal([]byte(`{"databases":[{"Name":"_","Tables":[{"Name":"a","Rows":1,"Hash":"x"},{"Name":"logs-x","Rows":2,"Hash":"y"}]}]}`), &old)
	if s := objectsOfManifest(&old); len(s.list) != 2 || s.kinds["logs-x"] != KindIndex {
		t.Fatalf("早期清单：%+v", s)
	}
}

func TestPathBatches(t *testing.T) {
	var names []string
	for i := 0; i < 120; i++ {
		names = append(names, fmt.Sprintf("idx-%03d", i))
	}
	bs := pathBatches(names)
	if len(bs) != 3 || len(bs[0]) != 50 || len(bs[2]) != 20 {
		t.Fatalf("按个数分批不对：%d", len(bs))
	}
	long := []string{strings.Repeat("a", 255), strings.Repeat("b", 255), strings.Repeat("索", 80), "c"}
	total := 0
	for _, b := range pathBatches(long) {
		size := 0
		for _, n := range b {
			size += len(url.PathEscape(n)) + 1
		}
		if len(b) > 1 && size > 2000 {
			t.Fatalf("一批太长：%d", size)
		}
		total += len(b)
	}
	if total != len(long) || len(pathBatches(nil)) != 0 {
		t.Fatal("分批丢了名称")
	}
}
