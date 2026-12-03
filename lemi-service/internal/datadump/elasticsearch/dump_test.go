package elasticsearch_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	esdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/elasticsearch"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
)

// 自研导出导入的往返测试（真实服务器，LEMI_TEST_ES 的写法见 internal/driver/elasticsearch/estest_test.go）：
// 随机文档（各种 JSON 类型、中文与特殊字符、大整数、路由）、映射、设置（含导入后才设回去的管道与写入阻塞）、别名、
// 组件模板与索引模板、数据流、10 万篇的大索引。导出 → 删掉原对象 → 导入 → 逐个比对文档数、内容哈希与结构。

type target struct {
	name   string
	params map[string]any
}

func targets(t *testing.T) []target {
	t.Helper()
	spec := strings.TrimSpace(os.Getenv("LEMI_TEST_ES"))
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_ES，跳过 Elasticsearch 导出导入测试")
	}
	var out []target
	for _, part := range strings.Split(spec, ";") {
		name, raw, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		p := map[string]any{"hosts": u.Scheme + "://" + u.Host, "auth": "none"}
		if u.User != nil {
			pw, _ := u.User.Password()
			p["auth"], p["username"], p["password"] = "basic", u.User.Username(), pw
		}
		if tls := u.Query().Get("tls"); tls != "" {
			mode, fp, _ := strings.Cut(tls, ":")
			p["tls_mode"] = mode
			if fp != "" {
				p["tls_fingerprint"] = fp
			}
		}
		out = append(out, target{name, p})
	}
	return out
}

func open(t *testing.T, params map[string]any) esapi.Requester {
	t.Helper()
	d, ok := driver.Get("elasticsearch")
	if !ok {
		t.Fatal("没有注册 elasticsearch 驱动")
	}
	c, err := d.Open(context.Background(), &driver.ConnConfig{Params: params, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(esapi.Requester)
}

func rnd(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func call(t *testing.T, r esapi.Requester, method, path string, body any) json.RawMessage {
	t.Helper()
	var out json.RawMessage
	p, q, _ := strings.Cut(path, "?")
	vals, _ := url.ParseQuery(q)
	if err := esapi.Call(context.Background(), r, method, esapi.Path(p), vals, body, &out); err != nil {
		t.Fatalf("%s %s：%v", method, path, err)
	}
	return out
}

func bulk(t *testing.T, r esapi.Requester, body string) {
	t.Helper()
	resp, err := r.ESRequest(context.Background(), &esapi.Request{Method: http.MethodPost, Path: []string{"_bulk"}, Body: []byte(body), NDJSON: true})
	if err != nil || !resp.OK() {
		t.Fatalf("写入失败：%v", err)
	}
	var v struct {
		Errors bool `json:"errors"`
	}
	_ = json.Unmarshal(resp.Body, &v)
	if v.Errors {
		t.Fatalf("写入有错误：%.500s", resp.Body)
	}
}

// randDoc 随机文档：各种 JSON 类型、嵌套、数组、中文、引号与反斜杠、控制字符转义、大整数、空对象。
func randDoc(rng *mrand.Rand, i int) map[string]any {
	words := []string{"苹果", "banana", "引号\"与'单引号", "反斜杠\\", "换行\n制表\t", "emoji \U0001F600", "<html>&amp;", "", " 空格 ", "\u0001控制"}
	d := map[string]any{"i": i, "w": words[rng.IntN(len(words))]}
	if rng.IntN(2) == 0 {
		d["f"] = rng.Float64()*1e6 - 5e5
	}
	if rng.IntN(3) == 0 {
		d["b"] = rng.IntN(2) == 0
	}
	if rng.IntN(4) == 0 {
		d["n"] = nil
	}
	if rng.IntN(3) == 0 {
		// ES 的数组元素类型要一致
		d["arr"] = []any{rng.IntN(100), rng.IntN(100)}
		d["tags"] = []any{words[rng.IntN(len(words))], words[rng.IntN(len(words))]}
		d["objs"] = []any{map[string]any{"k": rng.IntN(10)}, map[string]any{"k": rng.IntN(10), "m": "x"}}
	}
	if rng.IntN(3) == 0 {
		d["obj"] = map[string]any{"x": map[string]any{"y": words[rng.IntN(len(words))], "z": []any{}}, "e": map[string]any{}}
	}
	if rng.IntN(5) == 0 {
		d["big"] = json.Number("9007199254740993")
		d["neg"] = math.MinInt64
	}
	return d
}

// canonical 规范化的 JSON（比较结构用）。
func canonical(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	c, err := esapi.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(c)
}

// templateOf 一个模板的定义（去掉 ES 9 附带的创建、修改时间，规范化后比较）。
func templateOf(t *testing.T, r esapi.Requester, path string) string {
	t.Helper()
	var v struct {
		IndexTemplates []struct {
			IndexTemplate json.RawMessage `json:"index_template"`
		} `json:"index_templates"`
		ComponentTemplates []struct {
			ComponentTemplate json.RawMessage `json:"component_template"`
		} `json:"component_templates"`
	}
	_ = json.Unmarshal(call(t, r, "GET", path, nil), &v)
	for _, x := range v.IndexTemplates {
		return canonical(t, esapi.CleanTemplate(x.IndexTemplate))
	}
	for _, x := range v.ComponentTemplates {
		return canonical(t, esapi.CleanTemplate(x.ComponentTemplate))
	}
	t.Fatalf("没有模板 %s", path)
	return ""
}

// mappingOf 一个索引的映射、别名与要比较的设置。
func structureOf(t *testing.T, r esapi.Requester, idx string) (mapping, aliases string, settings map[string]string) {
	t.Helper()
	var v map[string]struct {
		Mappings json.RawMessage `json:"mappings"`
		Aliases  json.RawMessage `json:"aliases"`
	}
	_ = json.Unmarshal(call(t, r, "GET", idx, nil), &v)
	var s map[string]struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(call(t, r, "GET", idx+"/_settings?flat_settings=true", nil), &s)
	settings = map[string]string{}
	for k, x := range s[idx].Settings {
		switch {
		case k == "index.uuid", k == "index.creation_date", strings.HasPrefix(k, "index.version."), k == "index.provided_name", k == "index.history.uuid":
			continue
		}
		settings[k] = fmt.Sprint(x)
	}
	return canonical(t, v[idx].Mappings), canonical(t, v[idx].Aliases), settings
}

func TestExportImportRoundTrip(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) { roundTrip(t, tg) })
	}
}

func roundTrip(t *testing.T, tg target) {
	r := open(t, tg.params)
	ctx := context.Background()
	p := rnd("lemi-dump")
	t.Cleanup(func() { dropAll(r, p) })

	rng := mrand.New(mrand.NewPCG(1, 2))
	// 管道：导入时不能再跑一遍（导出的 _source 已经是处理过的）
	call(t, r, "PUT", "_ingest/pipeline/"+p+"-pipe", map[string]any{"processors": []any{map[string]any{"set": map[string]any{"field": "piped", "value": true}}}})
	t.Cleanup(func() {
		_ = esapi.Call(context.Background(), r, "DELETE", []string{"_ingest", "pipeline", p + "-pipe"}, nil, nil, nil)
	})
	// 模板：组件模板 + 索引模板（普通索引用）+ 数据流模板
	call(t, r, "PUT", "_component_template/"+p+"-comp", map[string]any{"template": map[string]any{"mappings": map[string]any{"properties": map[string]any{"c": map[string]any{"type": "keyword"}}}}})
	call(t, r, "PUT", "_index_template/"+p+"-tpl", map[string]any{"index_patterns": []string{p + "-tpl-*"}, "composed_of": []string{p + "-comp"}, "priority": 300,
		"template": map[string]any{"settings": map[string]any{"number_of_replicas": 0}}})
	call(t, r, "PUT", "_index_template/"+p+"-dst", map[string]any{"index_patterns": []string{p + "-ds*"}, "data_stream": map[string]any{}, "priority": 301,
		"template": map[string]any{"settings": map[string]any{"number_of_replicas": 0}}})
	// 主索引：映射、设置、别名、路由、随机文档；写完再设默认管道与写入阻塞
	main := p + "-main"
	call(t, r, "PUT", main, map[string]any{"settings": map[string]any{"number_of_shards": 3, "number_of_replicas": 0, "refresh_interval": "7s"},
		"mappings": map[string]any{"_routing": map[string]any{"required": false}, "properties": map[string]any{"i": map[string]any{"type": "long"},
			"w":   map[string]any{"type": "text", "fields": map[string]any{"raw": map[string]any{"type": "keyword", "ignore_above": 256}}},
			"big": map[string]any{"type": "keyword"}, "neg": map[string]any{"type": "keyword"}}},
		"aliases": map[string]any{p + "-a": map[string]any{"filter": map[string]any{"range": map[string]any{"i": map[string]any{"gte": 10}}}}, p + "-w": map[string]any{"is_write_index": true}}})
	var b strings.Builder
	for i := 0; i < 1500; i++ {
		meta := map[string]any{"_index": main, "_id": fmt.Sprintf("id-%d-%s", i, []string{"普通", "a/b", "空 格", "%2F", "\U0001F600"}[i%5])}
		if i%3 == 0 {
			meta["routing"] = fmt.Sprintf("r%d", i%7)
		}
		ml, _ := json.Marshal(map[string]any{"index": meta})
		dl, _ := json.Marshal(randDoc(rng, i))
		b.Write(ml)
		b.WriteByte('\n')
		b.Write(dl)
		b.WriteByte('\n')
	}
	bulk(t, r, b.String())
	call(t, r, "PUT", main+"/_settings", map[string]any{"index.default_pipeline": p + "-pipe", "index.blocks.write": true})
	// 用模板建的索引、空索引、关闭的索引
	tplIdx := p + "-tpl-1"
	bulk(t, r, fmt.Sprintf("{\"index\":{\"_index\":%q,\"_id\":\"1\"}}\n{\"c\":\"x\"}\n", tplIdx))
	empty := p + "-empty"
	call(t, r, "PUT", empty, map[string]any{"settings": map[string]any{"number_of_replicas": 0}})
	closed := p + "-closed"
	call(t, r, "PUT", closed, map[string]any{"settings": map[string]any{"number_of_replicas": 0}})
	call(t, r, "POST", closed+"/_close", nil)
	// 数据流
	ds := p + "-ds"
	call(t, r, "PUT", "_data_stream/"+ds, nil)
	b.Reset()
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "{\"create\":{\"_index\":%q}}\n{\"@timestamp\":\"2026-12-01T00:%02d:%02dZ\",\"msg\":\"m%d\"}\n", ds, i/60, i%60, i)
	}
	bulk(t, r, b.String())
	// 大索引：10 万篇
	big := p + "-big"
	call(t, r, "PUT", big, map[string]any{"settings": map[string]any{"number_of_shards": 2, "number_of_replicas": 0, "refresh_interval": "-1"}})
	b.Reset()
	for i := 0; i < 100000; i++ {
		fmt.Fprintf(&b, "{\"index\":{\"_index\":%q,\"_id\":\"%d\"}}\n{\"v\":%d,\"s\":\"文本-%d\"}\n", big, i, i, i%97)
		if (i+1)%10000 == 0 {
			bulk(t, r, b.String())
			b.Reset()
		}
	}
	for _, x := range []string{main, tplIdx, empty, ds, big} {
		call(t, r, "POST", x+"/_refresh", nil)
	}
	// 结构快照（导入后比较）
	before := map[string][3]any{}
	for _, x := range []string{main, tplIdx, empty, big} {
		m, a, s := structureOf(t, r, x)
		before[x] = [3]any{m, a, s}
	}
	tplBefore := map[string]string{}
	for _, x := range []string{"_index_template/" + p + "-tpl", "_index_template/" + p + "-dst", "_component_template/" + p + "-comp"} {
		tplBefore[x] = templateOf(t, r, x)
	}

	// 导出
	var buf bytes.Buffer
	start := time.Now()
	res, err := esdump.Export(ctx, r, &buf, esdump.ExportOptions{Include: func(n string) bool { return strings.HasPrefix(n, p) }, ChunkBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("导出 %d 字节，用时 %v", buf.Len(), time.Since(start))
	counts := map[string]esdump.Counted{}
	for _, c := range append(append([]esdump.Counted(nil), res.Summary.Indices...), res.Summary.DataStreams...) {
		counts[c.Name] = c
	}
	if counts[main].Docs != 1500 || counts[big].Docs != 100000 || counts[ds].Docs != 300 || counts[empty].Docs != 0 || counts[tplIdx].Docs != 1 {
		t.Fatalf("导出的文档数不对：%+v", counts)
	}
	if len(res.Header.Templates.Index) != 2 || len(res.Header.Templates.Component) != 1 {
		t.Fatalf("模板清单不对：%+v", res.Header.Templates)
	}
	warned := strings.Join(res.Summary.Warnings, "\n")
	if !strings.Contains(warned, closed) {
		t.Fatalf("关闭的索引应有警告：%s", warned)
	}
	// 包的条目：lemies.json 在最前，summary.json 在最后，大索引分了段
	tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if names[0] != "lemies.json" || names[len(names)-1] != "summary.json" {
		t.Fatalf("包的条目顺序不对：%v", names[:3])
	}
	chunks := 0
	for _, n := range names {
		if strings.HasPrefix(n, "indices/"+big+"/docs-") {
			chunks++
		}
	}
	if chunks < 2 {
		t.Fatalf("大索引应分段：%d", chunks)
	}

	// 删掉原对象，导入，比对
	dropAll(r, p)
	_ = esapi.Call(ctx, r, "DELETE", []string{"_ingest", "pipeline", p + "-pipe"}, nil, nil, nil)
	call(t, r, "PUT", "_ingest/pipeline/"+p+"-pipe", map[string]any{"processors": []any{map[string]any{"set": map[string]any{"field": "piped_again", "value": true}}}})
	start = time.Now()
	st, err := esdump.Import(ctx, r, bytes.NewReader(buf.Bytes()), esdump.ImportOptions{BatchDocs: 700})
	if err != nil {
		t.Fatalf("导入失败：%v（%+v）", err, st)
	}
	t.Logf("导入 %d 篇，用时 %v", st.Docs, time.Since(start))
	if st.Docs != 1500+1+300+100000 || st.Failed != 0 || st.Templates != 3 || st.DataStreams != 1 {
		t.Fatalf("导入统计不对：%+v", st)
	}
	for name, c := range counts {
		n, h, err := esdump.HashOf(ctx, r, name)
		if name == closed {
			continue
		}
		if err != nil || n != c.Docs || h != c.Hash {
			t.Fatalf("%s 往返后不一致：%d/%d %s/%s %v", name, n, c.Docs, h, c.Hash, err)
		}
	}
	for x, want := range before {
		m, a, s := structureOf(t, r, x)
		if m != want[0] || a != want[1] {
			t.Fatalf("%s 的映射或别名往返后不同：\n%s\n%s\n%s\n%s", x, m, want[0], a, want[1])
		}
		ws := want[2].(map[string]string)
		for k, v := range ws {
			if s[k] != v {
				t.Fatalf("%s 的设置 %s 往返后不同：%q vs %q", x, k, s[k], v)
			}
		}
	}
	for x, want := range tplBefore {
		if got := templateOf(t, r, x); got != want {
			t.Fatalf("模板 %s 往返后不同：\n%s\n%s", x, got, want)
		}
	}
	// 写入期间没有跑管道
	var hit struct {
		Hits struct{ Total struct{ Value int } } `json:"hits"`
	}
	_ = json.Unmarshal(call(t, r, "POST", main+"/_search", map[string]any{"query": map[string]any{"exists": map[string]any{"field": "piped_again"}}, "size": 0}), &hit)
	if hit.Hits.Total.Value != 0 {
		t.Fatal("导入时不应运行默认管道")
	}
	// 关闭的索引还原成关闭的；数据流是数据流
	var cat []map[string]string
	_ = json.Unmarshal(call(t, r, "GET", "_cat/indices/"+closed+"?format=json&expand_wildcards=all&h=status", nil), &cat)
	if len(cat) != 1 || cat[0]["status"] != "close" {
		t.Fatalf("关闭的索引应还原成关闭的：%v", cat)
	}
	call(t, r, "GET", "_data_stream/"+ds, nil)
	// 覆盖：不允许覆盖时报错；允许时删掉重建
	if _, err := esdump.Import(ctx, r, bytes.NewReader(buf.Bytes()), esdump.ImportOptions{}); err == nil || !strings.Contains(err.Error(), "已经有") {
		t.Fatalf("没有允许覆盖时应报错：%v", err)
	}
	{
		// 还原校验的写法：改名、数据流还原成普通索引，再删干净
		tag := "t" + hex.EncodeToString([]byte(p))[:6]
		st, err = esdump.Import(ctx, r, bytes.NewReader(buf.Bytes()), esdump.ImportOptions{VerifyMode: true, Rename: func(n string) string { return esdump.VerifyName(tag, n) }})
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range counts {
			if name == closed {
				continue
			}
			n, h, err := esdump.HashOf(ctx, r, esdump.VerifyName(tag, name))
			if err != nil || n != c.Docs || h != c.Hash {
				t.Fatalf("校验写法下 %s 不一致：%d/%d %v", name, n, c.Docs, err)
			}
		}
		if errs := esdump.DeleteIndices(ctx, r, st.Created); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
}

// dropAll 删掉前缀开头的数据流、索引与模板。
func dropAll(r esapi.Requester, p string) {
	ctx := context.Background()
	var res struct {
		Indices []struct {
			Name       string `json:"name"`
			DataStream string `json:"data_stream"`
		} `json:"indices"`
		DataStreams []struct {
			Name string `json:"name"`
		} `json:"data_streams"`
	}
	_ = esapi.Call(ctx, r, "GET", []string{"_resolve", "index", p + "*"}, esapi.Q("expand_wildcards", "all"), nil, &res)
	for _, d := range res.DataStreams {
		_ = esapi.Call(ctx, r, "DELETE", []string{"_data_stream", d.Name}, nil, nil, nil)
	}
	for _, x := range res.Indices {
		if x.DataStream == "" {
			_ = esapi.Call(ctx, r, "DELETE", []string{x.Name}, nil, nil, nil)
		}
	}
	for _, api := range []string{"_index_template", "_component_template"} {
		var names []string
		var it struct {
			IndexTemplates []struct {
				Name string `json:"name"`
			} `json:"index_templates"`
			ComponentTemplates []struct {
				Name string `json:"name"`
			} `json:"component_templates"`
		}
		_ = esapi.Call(ctx, r, "GET", []string{api}, nil, nil, &it)
		for _, x := range it.IndexTemplates {
			names = append(names, x.Name)
		}
		for _, x := range it.ComponentTemplates {
			names = append(names, x.Name)
		}
		sort.Strings(names)
		for _, n := range names {
			if strings.HasPrefix(n, p) {
				_ = esapi.Call(ctx, r, "DELETE", []string{api, n}, nil, nil, nil)
			}
		}
	}
}

func TestImportRejectsBadPackages(t *testing.T) {
	bad := func(entries ...[2]string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range entries {
			_ = tw.WriteHeader(&tar.Header{Name: e[0], Mode: 0o600, Size: int64(len(e[1])), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(e[1]))
		}
		_ = tw.Close()
		return buf.Bytes()
	}
	hdr := `{"format":"lemies/1"}`
	for name, pkg := range map[string][]byte{
		"不是 tar":         []byte("hello"),
		"缺包头":            bad([2]string{"summary.json", "{}"}),
		"格式不对":           bad([2]string{"lemies.json", `{"format":"x"}`}),
		"路径穿越":           bad([2]string{"lemies.json", hdr}, [2]string{"indices/..%2Fx/index.json", "{}"}),
		"文档出现在定义之前":      bad([2]string{"lemies.json", hdr}, [2]string{"indices/a/docs-000001.ndjson", "{}"}),
		"不认识的条目":         bad([2]string{"lemies.json", hdr}, [2]string{"etc/passwd", "x"}),
		"缺 summary（被截断）": bad([2]string{"lemies.json", hdr}),
	} {
		if _, err := esdump.Import(context.Background(), nil, bytes.NewReader(pkg), esdump.ImportOptions{}); err == nil {
			t.Fatalf("%s：应报错", name)
		}
	}
	// 临时索引名：前缀、截断后不超过 255 字节
	if n := esdump.VerifyName("abcd1234", "logs"); n != "lemi_verify_abcd1234_logs" {
		t.Fatalf("临时索引名不对：%s", n)
	}
	if n := esdump.VerifyName("abcd1234", strings.Repeat("索", 120)); len(n) > 255 || !strings.HasPrefix(n, "lemi_verify_abcd1234_") {
		t.Fatalf("超长名称应截断：%d", len(n))
	}
}
