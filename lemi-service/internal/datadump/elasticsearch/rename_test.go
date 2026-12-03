package elasticsearch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	esdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/elasticsearch"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 改名还原（真实服务器）：在同一个集群上把备份按映射还原成副本，原对象不受影响。
// 覆盖：索引改名、别名改名（过滤条件与写索引保留、ILM / ISM 滚动别名设置随映射改写）、模板 index_patterns 里写明的索引名改写、
// 目标上的模板给新索引自动加的别名被去掉、数据流改名（新名称加进它所用模板的 index_patterns）、目标名冲突与数据流没有模板时
// 在写入任何东西之前报错。

func TestImportRename(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) { renameRoundTrip(t, tg) })
	}
}

// patternsOf 一个组合式或旧版模板的 index_patterns。
func patternsOf(t *testing.T, r esapi.Requester, api, name string) []string {
	t.Helper()
	raw := call(t, r, "GET", api+"/"+name, nil)
	var v struct {
		IndexTemplates []struct {
			IndexTemplate struct {
				IndexPatterns []string `json:"index_patterns"`
			} `json:"index_template"`
		} `json:"index_templates"`
	}
	if api == "_template" {
		var m map[string]struct {
			IndexPatterns []string `json:"index_patterns"`
		}
		_ = json.Unmarshal(raw, &m)
		return m[name].IndexPatterns
	}
	_ = json.Unmarshal(raw, &v)
	if len(v.IndexTemplates) == 0 {
		t.Fatalf("没有模板 %s/%s", api, name)
	}
	return v.IndexTemplates[0].IndexTemplate.IndexPatterns
}

// aliasesOf 一个索引上的别名与定义。
func aliasesOf(t *testing.T, r esapi.Requester, idx string) map[string]map[string]any {
	t.Helper()
	var v map[string]struct {
		Aliases map[string]map[string]any `json:"aliases"`
	}
	_ = json.Unmarshal(call(t, r, "GET", idx+"/_alias", nil), &v)
	return v[idx].Aliases
}

func keys[V any](m map[string]V) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func renameRoundTrip(t *testing.T, tg target) {
	r := open(t, tg.params)
	ctx := context.Background()
	p := rnd("lemi-ren")
	q := rnd("lemi-renq") // 名称不带 p 前缀的模板：导出时不在包里
	t.Cleanup(func() {
		dropAll(r, p)
		dropAll(r, q)
		_ = esapi.Call(context.Background(), r, "DELETE", []string{"_template", p + "-legacy"}, nil, nil, nil)
	})
	isOS := r.ESFlavor().OpenSearch()
	rollKey := "index.lifecycle.rollover_alias"
	if isOS {
		rollKey = "index.plugins.index_state_management.rollover_alias"
	}

	orders, keep := p+"-orders", p+"-keep"
	call(t, r, "PUT", orders, map[string]any{"settings": map[string]any{"number_of_replicas": 0, rollKey: p + "-w"},
		"aliases": map[string]any{p + "-all": map[string]any{"filter": map[string]any{"range": map[string]any{"v": map[string]any{"gte": 5}}}}, p + "-w": map[string]any{"is_write_index": true}}})
	call(t, r, "PUT", keep, map[string]any{"settings": map[string]any{"number_of_replicas": 0}, "aliases": map[string]any{p + "-all": map[string]any{}}})
	var b strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "{\"index\":{\"_index\":%q,\"_id\":\"o%d\"}}\n{\"v\":%d,\"s\":\"订单 %d\"}\n", orders, i, i, i)
		fmt.Fprintf(&b, "{\"index\":{\"_index\":%q,\"_id\":\"k%d\"}}\n{\"v\":%d}\n", keep, i, i)
	}
	bulk(t, r, b.String())
	// 建完原索引再建模板：模板写明原索引名（还原时改写），并带一个别名（新索引被它自动加上，还原时要去掉）
	call(t, r, "PUT", "_index_template/"+p+"-tpl", map[string]any{"index_patterns": []string{orders, p + "-x-*"}, "priority": 310,
		"template": map[string]any{"aliases": map[string]any{p + "-auto": map[string]any{}}}})
	legacy := esapi.Call(ctx, r, "PUT", []string{"_template", p + "-legacy"}, nil, map[string]any{"index_patterns": []string{orders}, "order": 3}, nil) == nil
	// 数据流与它的模板
	call(t, r, "PUT", "_index_template/"+p+"-dst", map[string]any{"index_patterns": []string{p + "-ds-*"}, "data_stream": map[string]any{}, "priority": 311,
		"template": map[string]any{"settings": map[string]any{"number_of_replicas": 0}}})
	ds := p + "-ds-app"
	call(t, r, "PUT", "_data_stream/"+ds, nil)
	b.Reset()
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&b, "{\"create\":{\"_index\":%q}}\n{\"@timestamp\":\"2026-12-01T00:00:%02dZ\",\"n\":%d}\n", ds, i, i)
	}
	bulk(t, r, b.String())
	for _, x := range []string{orders, keep, ds} {
		call(t, r, "POST", x+"/_refresh", nil)
	}

	var buf bytes.Buffer
	res, err := esdump.Export(ctx, r, &buf, esdump.ExportOptions{Include: func(n string) bool { return strings.HasPrefix(n, p) }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Aliases, ",") != p+"-all,"+p+"-w" || strings.Join(res.Header.Aliases, ",") != p+"-all,"+p+"-w" || res.Header.StreamTemplates[ds] != p+"-dst" {
		t.Fatalf("包头与导出结果里的别名、数据流模板不对：%v %v %v", res.Aliases, res.Header.Aliases, res.Header.StreamTemplates)
	}
	want := map[string]esdump.Counted{}
	for _, c := range append(append([]esdump.Counted(nil), res.Summary.Indices...), res.Summary.DataStreams...) {
		want[c.Name] = c
	}
	// exists 目标上有没有这个名称的索引、数据流或别名
	exists := func(name string) bool {
		var v struct {
			Indices     []json.RawMessage `json:"indices"`
			Aliases     []json.RawMessage `json:"aliases"`
			DataStreams []json.RawMessage `json:"data_streams"`
		}
		err := esapi.Call(ctx, r, "GET", []string{"_resolve", "index", name}, esapi.Q("expand_wildcards", "all"), nil, &v)
		return err == nil && len(v.Indices)+len(v.Aliases)+len(v.DataStreams) > 0
	}

	// 目标名与没改名的对象冲突：报错，什么都没写
	_, err = esdump.Import(ctx, r, bytes.NewReader(buf.Bytes()), esdump.ImportOptions{Overwrite: true, Mapping: map[string]string{orders: keep}})
	if err == nil || !strings.Contains(err.Error(), "不能还原成同一个名称") {
		t.Fatalf("目标名冲突应报错：%v", err)
	}
	// 数据流改成模板匹配不上的名称、而它的模板不在包里：报错，什么都没写
	call(t, r, "PUT", "_index_template/"+q+"-dst", map[string]any{"index_patterns": []string{p + "-ds2-*"}, "data_stream": map[string]any{}, "priority": 312})
	ds2 := p + "-ds2-app"
	call(t, r, "PUT", "_data_stream/"+ds2, nil)
	bulk(t, r, fmt.Sprintf("{\"create\":{\"_index\":%q}}\n{\"@timestamp\":\"2026-12-01T00:00:00Z\"}\n", ds2))
	var buf2 bytes.Buffer
	if _, err := esdump.Export(ctx, r, &buf2, esdump.ExportOptions{Include: func(n string) bool { return n == ds2 }}); err != nil {
		t.Fatal(err)
	}
	_, err = esdump.Import(ctx, r, bytes.NewReader(buf2.Bytes()), esdump.ImportOptions{Overwrite: true, Mapping: map[string]string{ds2: q + "-zz"}})
	if err == nil || !strings.Contains(err.Error(), "没有匹配的索引模板") || exists(q+"-zz") {
		t.Fatalf("数据流改名后没有模板匹配应在写入前报错：%v", err)
	}

	// 改名还原成副本（目标上同名的 keep 与模板按覆盖处理）
	m := map[string]string{orders: p + "-orders-r", p + "-all": p + "-all-r", p + "-w": p + "-w-r", ds: p + "-restored-app"}
	st, err := esdump.Import(ctx, r, bytes.NewReader(buf.Bytes()), esdump.ImportOptions{Overwrite: true, Mapping: m})
	if err != nil {
		t.Fatalf("改名还原失败：%v（%+v）", err, st)
	}
	for src, dst := range map[string]string{orders: p + "-orders-r", keep: keep, ds: p + "-restored-app"} {
		n, h, err := esdump.HashOf(ctx, r, dst)
		if err != nil || n != want[src].Docs || h != want[src].Hash {
			t.Fatalf("%s 还原成 %s 后内容不一致：%d/%d %v", src, dst, n, want[src].Docs, err)
		}
	}
	// 原对象不受影响
	if n, h, _ := esdump.HashOf(ctx, r, orders); n != want[orders].Docs || h != want[orders].Hash {
		t.Fatalf("原索引被改动了：%d", n)
	}
	if n, _, _ := esdump.HashOf(ctx, r, ds); n != want[ds].Docs {
		t.Fatalf("原数据流被改动了：%d", n)
	}
	if got := keys(aliasesOf(t, r, orders)); got != p+"-all,"+p+"-w" {
		t.Fatalf("原索引的别名被改动了：%s", got)
	}
	// 副本的别名：按映射改名，过滤条件与写索引保留，模板自动加的别名去掉；滚动别名设置随映射改写
	al := aliasesOf(t, r, p+"-orders-r")
	if keys(al) != p+"-all-r,"+p+"-w-r" || al[p+"-all-r"]["filter"] == nil || al[p+"-w-r"]["is_write_index"] != true {
		t.Fatalf("副本的别名不对：%v", al)
	}
	if got := keys(aliasesOf(t, r, keep)); got != p+"-all-r" {
		t.Fatalf("覆盖的索引应按映射带别名：%s", got)
	}
	var sv map[string]struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(call(t, r, "GET", p+"-orders-r/_settings?flat_settings=true", nil), &sv)
	if got := sv[p+"-orders-r"].Settings[rollKey]; got != p+"-w-r" {
		t.Fatalf("滚动别名设置应随映射改写：%v", got)
	}
	// 模板：写明的索引名改写，通配模式不动；改了名的数据流加进它所用的模板
	if got := strings.Join(patternsOf(t, r, "_index_template", p+"-tpl"), ","); got != p+"-orders-r,"+p+"-x-*" {
		t.Fatalf("模板里写明的索引名应改写：%s", got)
	}
	if got := strings.Join(patternsOf(t, r, "_index_template", p+"-dst"), ","); got != p+"-ds-*,"+p+"-restored-app" {
		t.Fatalf("改名的数据流应加进它所用的模板：%s", got)
	}
	if legacy {
		if got := strings.Join(patternsOf(t, r, "_template", p+"-legacy"), ","); got != p+"-orders-r" {
			t.Fatalf("旧版模板里写明的索引名应改写：%s", got)
		}
	}
	var dsv struct {
		DataStreams []struct {
			Name     string `json:"name"`
			Template string `json:"template"`
		} `json:"data_streams"`
	}
	_ = json.Unmarshal(call(t, r, "GET", "_data_stream/"+p+"-restored-app", nil), &dsv)
	if len(dsv.DataStreams) != 1 || dsv.DataStreams[0].Template != p+"-dst" {
		t.Fatalf("改名的数据流应是数据流、用原来的模板：%+v", dsv)
	}
	if exists(p + "-auto") {
		t.Fatal("模板给副本自动加的别名不应留下")
	}
}
