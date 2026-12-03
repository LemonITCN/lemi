package elasticsearch

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// ImportOptions 是导入选项。
type ImportOptions struct {
	// BatchDocs 每批最多篇数（默认 1000）；BatchBytes 每批最多字节（默认 10 MB）。
	BatchDocs  int
	BatchBytes int
	// Overwrite 目标上已有同名的索引、数据流或别名时先删掉（别名是从原来指向的索引上去掉），同名模板替换
	// （还原前已经由用户确认）；为 false 时同名的索引、数据流、别名存在即报错。
	Overwrite bool
	// Mapping 还原时的名称映射：备份里的索引、数据流、别名名称 → 目标名称（没有的按原名）。模板按原名还原，
	// 模板 index_patterns 里写明的索引名随映射改写，改了名的数据流加进它所用模板的 index_patterns。
	Mapping map[string]string
	// Rename 还原校验用：索引与数据流的目标名（lemi_verify_<随机>_<名>）；设置了 Rename 时不用 Mapping。
	Rename func(name string) string
	// VerifyMode 还原校验：数据流还原成普通索引；不建模板与别名，不设阻塞、管道、生命周期、分配规则；副本数 0。
	VerifyMode bool
	// Progress 每写完一批调用：当前对象、累计已写入篇数、累计失败篇数。
	Progress func(name string, docs, failed int64)
}

// ImportStats 是导入结果。
type ImportStats struct {
	Indices     int      `json:"indices"`
	DataStreams int      `json:"data_streams"`
	Templates   int      `json:"templates"`
	Docs        int64    `json:"documents"`
	Failed      int64    `json:"failed"`
	Errors      []string `json:"errors,omitempty"`
	// Created 建出来的索引名（还原校验结束时删除）。
	Created []string `json:"-"`
	// Summary 包里的 summary.json（读到时）。
	Summary *Summary `json:"-"`
}

const maxErrors = 50

type importer struct {
	ctx      context.Context
	r        esapi.Requester
	o        ImportOptions
	st       *ImportStats
	hdr      *Header
	tpls     []pendingTemplate // 包里的模板：读到第一个索引、数据流（或包尾）时统一改写、检查后写入
	prepared bool
	claimed  map[string]bool // 已经清过同名对象的别名目标名
	cur      *target         // 正在导入的对象
	batch    bytes.Buffer
	n        int
}

// pendingTemplate 是还没写入的模板。
type pendingTemplate struct {
	kind string // component | index | legacy（包里的目录名）
	name string
	body json.RawMessage
}

// target 是正在导入文档的索引或数据流。
type target struct {
	name     string // 包里的名称
	dest     string // 写入的目标名
	stream   bool   // 写入数据流（create 动作写到数据流名上）
	def      *IndexDef
	docs     int64
	finished bool
}

func (im *importer) errorf(format string, a ...any) {
	if len(im.st.Errors) < maxErrors {
		im.st.Errors = append(im.st.Errors, fmt.Sprintf(format, a...))
	}
}

// dest 索引或数据流写入的目标名。
func (im *importer) dest(n string) string {
	if im.o.Rename != nil {
		return im.o.Rename(n)
	}
	return im.mapped(n)
}

// mapped 按映射的目标名（索引、数据流、别名）。
func (im *importer) mapped(n string) string {
	if v := strings.TrimSpace(im.o.Mapping[n]); v != "" {
		return v
	}
	return n
}

// Import 读 .lemies 包（tar）并写入目标集群。文档写入失败不中断，最后汇总报错；建索引、模板等结构错误立即中断。
func Import(ctx context.Context, r esapi.Requester, src io.Reader, o ImportOptions) (*ImportStats, error) {
	if o.BatchDocs <= 0 {
		o.BatchDocs = 1000
	}
	if o.BatchBytes <= 0 {
		o.BatchBytes = 10 << 20
	}
	im := &importer{ctx: ctx, r: r, o: o, st: &ImportStats{}}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return im.st, fmt.Errorf("备份包损坏：%w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := ctx.Err(); err != nil {
			return im.st, err
		}
		if err := im.entry(h.Name, tr); err != nil {
			return im.st, err
		}
	}
	if err := im.finish(); err != nil {
		return im.st, err
	}
	if im.hdr == nil {
		return im.st, errors.New("不是 Lemi 的 Elasticsearch 备份包（缺少 lemies.json）")
	}
	if im.st.Summary == nil {
		return im.st, errors.New("备份包不完整（缺少 summary.json）")
	}
	if im.st.Failed > 0 {
		return im.st, fmt.Errorf("%d 篇文档写入失败（已写入 %d 篇，不会撤销）：%s", im.st.Failed, im.st.Docs, strings.Join(im.st.Errors[:min(3, len(im.st.Errors))], "；"))
	}
	return im.st, nil
}

func readAll(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("备份包里的条目太大")
	}
	return b, nil
}

func (im *importer) entry(name string, r io.Reader) error {
	parts := strings.Split(name, "/")
	switch {
	case name == "lemies.json":
		b, err := readAll(r, 64<<20)
		if err != nil {
			return err
		}
		var h Header
		if err := json.Unmarshal(b, &h); err != nil || h.Format != Format {
			return fmt.Errorf("不支持的备份包格式 %q", h.Format)
		}
		im.hdr = &h
		return nil
	case name == "summary.json":
		if err := im.prepare(); err != nil {
			return err
		}
		b, err := readAll(r, 64<<20)
		if err != nil {
			return err
		}
		var s Summary
		if err := json.Unmarshal(b, &s); err != nil {
			return errors.New("summary.json 损坏")
		}
		im.st.Summary = &s
		return nil
	}
	if im.hdr == nil {
		return errors.New("不是 Lemi 的 Elasticsearch 备份包（lemies.json 不在开头）")
	}
	switch {
	case len(parts) == 3 && parts[0] == "templates" && strings.HasSuffix(parts[2], ".json"):
		n, err := decName(strings.TrimSuffix(parts[2], ".json"))
		if err != nil {
			return err
		}
		body, err := readAll(r, 64<<20)
		if err != nil {
			return err
		}
		return im.template(parts[1], n, body)
	case len(parts) == 3 && (parts[0] == "indices" || parts[0] == "datastreams"):
		n, err := decName(parts[1])
		if err != nil {
			return err
		}
		if err := im.prepare(); err != nil {
			return err
		}
		switch {
		case parts[2] == "index.json" && parts[0] == "indices":
			b, err := readAll(r, 256<<20)
			if err != nil {
				return err
			}
			var def IndexDef
			if err := json.Unmarshal(b, &def); err != nil {
				return fmt.Errorf("索引 %s 的定义损坏", n)
			}
			return im.startIndex(n, &def)
		case parts[2] == "stream.json" && parts[0] == "datastreams":
			b, err := readAll(r, 256<<20)
			if err != nil {
				return err
			}
			var def StreamDef
			if err := json.Unmarshal(b, &def); err != nil {
				return fmt.Errorf("数据流 %s 的定义损坏", n)
			}
			return im.startStream(n, &def)
		case strings.HasPrefix(parts[2], "docs-") && strings.HasSuffix(parts[2], ".ndjson"):
			if im.cur == nil || im.cur.name != n {
				return fmt.Errorf("备份包里 %s 的文档出现在定义之前", n)
			}
			return im.docs(r)
		}
	}
	return fmt.Errorf("备份包里有不认识的条目 %s", name)
}

// call 发 JSON 请求。
func (im *importer) call(method string, path []string, q url.Values, body any, out any) error {
	return esapi.Call(im.ctx, im.r, method, path, q, body, out)
}

var templateAPI = map[string]string{"component": "_component_template", "index": "_index_template", "legacy": "_template"}

// template 记下包里的模板（还原校验不建模板）。模板在所有索引之前，prepare 时统一写入。
func (im *importer) template(kind, name string, body []byte) error {
	if templateAPI[kind] == "" {
		return fmt.Errorf("不认识的模板类型 %s", kind)
	}
	if im.prepared {
		return fmt.Errorf("备份包里模板 %s 出现在索引之后", name)
	}
	if !im.o.VerifyMode {
		im.tpls = append(im.tpls, pendingTemplate{kind, name, esapi.CleanTemplate(json.RawMessage(body))})
	}
	return nil
}

// prepare 在写任何索引之前做一次：对照包头检查映射；按映射改写模板（index_patterns 里写明的索引名换成新名称，
// 改了名的数据流加进它所用模板的 index_patterns）；检查每个数据流的目标名都有开启 data_stream 的模板匹配；
// 写入模板；最后清掉目标上与别名同名的对象（覆盖，已确认）。前三步失败时还没有写过东西。
func (im *importer) prepare() error {
	if im.prepared {
		return nil
	}
	im.prepared = true
	if im.hdr == nil {
		return errors.New("不是 Lemi 的 Elasticsearch 备份包（lemies.json 不在开头）")
	}
	if im.o.VerifyMode {
		return nil
	}
	objs := objectsOfHeader(im.hdr)
	targets, err := objs.resolve(im.o.Mapping, false)
	if err != nil {
		return err
	}
	// index_patterns 里写明的名称：索引与数据流按映射换成新名称
	rename := func(n string) string {
		if to, ok := targets[n]; ok && objs.kinds[n] != KindAlias {
			return to
		}
		return n
	}
	// 改了名的数据流：它所用的模板（在包里时）改写后匹配不上新名称，就把新名称加进去
	pkg := map[string]tplInfo{}
	for _, t := range im.tpls {
		if t.kind == "index" {
			pkg[t.name] = tplInfoOf(t.name, t.body)
		}
	}
	extra := map[string][]string{}
	for _, ds := range im.hdr.DataStreams {
		to, tn := im.dest(ds), im.hdr.StreamTemplates[ds]
		t, ok := pkg[tn]
		if to == ds || !ok {
			continue
		}
		var renamed []string
		for _, p := range t.patterns {
			if !strings.Contains(p, "*") {
				p = rename(p)
			}
			renamed = append(renamed, p)
		}
		if !matchesAny(renamed, to) {
			extra[tn] = append(extra[tn], to)
		}
	}
	for i, t := range im.tpls {
		if t.kind == "component" {
			continue
		}
		var add []string
		if t.kind == "index" {
			add = extra[t.name]
		}
		body, _, err := rewritePatterns(t.body, rename, add)
		if err != nil {
			return fmt.Errorf("模板 %s 的定义损坏：%w", t.name, err)
		}
		im.tpls[i].body = body
		if t.kind == "index" {
			pkg[t.name] = tplInfoOf(t.name, body)
		}
	}
	// 每个数据流的目标名要有开启 data_stream 的组合式模板匹配：目标上已有的模板加上包里改写后的（同名的以包里为准）
	if len(im.hdr.DataStreams) > 0 {
		all, err := im.clusterIndexTemplates()
		if err != nil {
			return err
		}
		for n, t := range pkg {
			all[n] = t
		}
		for _, ds := range im.hdr.DataStreams {
			to := im.dest(ds)
			w, ok := winner(all, to)
			what := "数据流 " + ds
			if to != ds {
				what += " 还原成 " + to + " 时"
			}
			switch {
			case !ok:
				return fmt.Errorf("%s在目标上没有匹配的索引模板（建数据流需要开启了 data_stream 的索引模板）", what)
			case !w.dataStream:
				return fmt.Errorf("%s匹配到的索引模板 %s 没有开启 data_stream，建不了数据流", what, w.name)
			}
		}
	}
	for _, kind := range []string{"component", "index", "legacy"} {
		for _, t := range im.tpls {
			if t.kind != kind {
				continue
			}
			if err := im.call(http.MethodPut, []string{templateAPI[kind], t.name}, nil, t.body, nil); err != nil {
				return fmt.Errorf("还原模板 %s 失败：%w", t.name, err)
			}
			im.st.Templates++
		}
	}
	im.tpls = nil
	// 别名覆盖：目标上已有同名的别名先从原来指向的索引上去掉，同名的索引或数据流删掉（包头里没列出的别名在 finish 时补做）
	for _, a := range im.hdr.Aliases {
		if err := im.claimAlias(im.mapped(a)); err != nil {
			return err
		}
	}
	return nil
}

// claimAlias 第一次用到某个别名的目标名时清掉目标上的同名对象；之后还原的索引都加进这个别名，不再清。
func (im *importer) claimAlias(name string) error {
	if im.claimed[name] {
		return nil
	}
	if err := im.clear(name); err != nil {
		return err
	}
	if im.claimed == nil {
		im.claimed = map[string]bool{}
	}
	im.claimed[name] = true
	return nil
}

// existing 目标上同名的对象：是索引、数据流还是别名（别名另给它指向的索引）。都没有时 kind 为空。
func (im *importer) existing(name string) (kind string, aliasIndices []string, err error) {
	var out struct {
		Indices []struct {
			Name string `json:"name"`
		} `json:"indices"`
		Aliases []struct {
			Name    string   `json:"name"`
			Indices []string `json:"indices"`
		} `json:"aliases"`
		DataStreams []struct {
			Name string `json:"name"`
		} `json:"data_streams"`
	}
	err = im.call(http.MethodGet, []string{"_resolve", "index", name}, esapi.Q("expand_wildcards", "all"), nil, &out)
	if esapi.IsStatus(err, http.StatusNotFound) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	for _, x := range out.DataStreams {
		if x.Name == name {
			return "datastream", nil, nil
		}
	}
	for _, x := range out.Indices {
		if x.Name == name {
			return "index", nil, nil
		}
	}
	for _, x := range out.Aliases {
		if x.Name == name {
			return "alias", x.Indices, nil
		}
	}
	return "", nil, nil
}

// clear 覆盖前按类型删掉同名的数据流或索引；同名的别名从它指向的索引上去掉（索引本身不动）。
// 注意 OpenSearch 删除不存在的数据流也回 acknowledged，所以先查清楚是什么再删。
func (im *importer) clear(name string) error {
	kind, aliasIdx, err := im.existing(name)
	if err != nil || kind == "" {
		return err
	}
	if !im.o.Overwrite {
		return fmt.Errorf("目标上已经有 %s", name)
	}
	switch kind {
	case "datastream":
		err = im.call(http.MethodDelete, []string{"_data_stream", name}, nil, nil, nil)
	case "index":
		err = im.call(http.MethodDelete, []string{name}, nil, nil, nil)
	case "alias":
		var actions []any
		for _, idx := range aliasIdx {
			actions = append(actions, map[string]any{"remove": map[string]any{"index": idx, "alias": name}})
		}
		err = im.call(http.MethodPost, []string{"_aliases"}, nil, map[string]any{"actions": actions}, nil)
	}
	if err != nil {
		return fmt.Errorf("删除已有的 %s 失败：%w", name, err)
	}
	return nil
}

// verifySettings 还原校验时去掉会影响写入或依赖目标环境的设置，副本数 0。
func verifySettings(s map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range s {
		if strings.HasPrefix(k, "index.lifecycle.") || strings.HasPrefix(k, "index.routing.allocation.") || k == "index.auto_expand_replicas" ||
			strings.HasPrefix(k, "index.plugins.index_state_management.") || strings.HasPrefix(k, "index.opendistro.") || k == "index.hidden" {
			continue
		}
		out[k] = v
	}
	out["index.number_of_replicas"] = json.RawMessage(`"0"`)
	return out
}

// stripStreamMeta 去掉映射里只有数据流后备索引才能有的 _data_stream_timestamp。
func stripStreamMeta(m json.RawMessage) json.RawMessage {
	fs, err := esapi.Object(m)
	if err != nil {
		return m
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, f := range fs {
		if f.Key == "_data_stream_timestamp" {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		k, _ := esapi.Marshal(f.Key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.Value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func (im *importer) createIndex(dest string, settings map[string]json.RawMessage, mappings, aliases json.RawMessage) error {
	body := map[string]any{"settings": settings}
	if len(mappings) > 0 && string(mappings) != "null" && string(mappings) != "{}" {
		body["mappings"] = mappings
	}
	if len(aliases) > 0 && string(aliases) != "null" && string(aliases) != "{}" {
		body["aliases"] = aliases
	}
	if err := im.call(http.MethodPut, []string{dest}, nil, body, nil); err != nil {
		return fmt.Errorf("建索引 %s 失败：%w", dest, err)
	}
	im.st.Created = append(im.st.Created, dest)
	return nil
}

// rolloverAliasSettings 引用别名名称的设置（ILM / ISM 的滚动别名）：别名改了名时随映射改写。
var rolloverAliasSettings = []string{"index.lifecycle.rollover_alias", "index.plugins.index_state_management.rollover_alias",
	"index.opendistro.index_state_management.rollover_alias"}

func (im *importer) startIndex(name string, def *IndexDef) error {
	if err := im.finish(); err != nil {
		return err
	}
	dest := im.dest(name)
	if err := im.clear(dest); err != nil {
		return err
	}
	settings := map[string]json.RawMessage{}
	for k, v := range def.Settings {
		settings[k] = v
	}
	if im.o.VerifyMode {
		settings = verifySettings(settings)
	} else {
		// 写入期间不跑管道（导出的 _source 已经是处理过的结果），写完再设回去
		settings["index.default_pipeline"] = json.RawMessage(`"_none"`)
		settings["index.final_pipeline"] = json.RawMessage(`"_none"`)
		for _, k := range rolloverAliasSettings {
			var a string
			if v, ok := settings[k]; ok && json.Unmarshal(v, &a) == nil && im.mapped(a) != a {
				settings[k], _ = esapi.Marshal(im.mapped(a))
			}
		}
	}
	if err := im.createIndex(dest, settings, def.Mappings, nil); err != nil {
		return err
	}
	if err := im.dropAutoAliases(dest); err != nil {
		return err
	}
	im.st.Indices++
	im.cur = &target{name: name, dest: dest, def: def}
	return nil
}

func (im *importer) startStream(name string, def *StreamDef) error {
	if err := im.finish(); err != nil {
		return err
	}
	dest := im.dest(name)
	if err := im.clear(dest); err != nil {
		return err
	}
	if im.o.VerifyMode {
		settings := verifySettings(def.Settings)
		delete(settings, "index.default_pipeline")
		delete(settings, "index.final_pipeline")
		if err := im.createIndex(dest, settings, stripStreamMeta(def.Mappings), nil); err != nil {
			return err
		}
		if err := im.dropAutoAliases(dest); err != nil {
			return err
		}
		im.cur = &target{name: name, dest: dest}
	} else {
		if err := im.call(http.MethodPut, []string{"_data_stream", dest}, nil, nil, nil); err != nil {
			return fmt.Errorf("建数据流 %s 失败（需要有匹配的、开启了 data_stream 的索引模板）：%w", dest, err)
		}
		im.cur = &target{name: name, dest: dest, stream: true}
	}
	im.st.DataStreams++
	return nil
}

func (im *importer) docs(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 512<<20)
	for sc.Scan() {
		raw := sc.Bytes()
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var l Line
		if err := json.Unmarshal(raw, &l); err != nil {
			return fmt.Errorf("%s 的文档行损坏：%w", im.cur.name, err)
		}
		meta := map[string]any{"_index": im.cur.dest}
		if l.ID != "" {
			meta["_id"] = l.ID
		}
		if l.Routing != "" {
			meta["routing"] = l.Routing
		}
		action, _ := esapi.Marshal(map[string]any{"create": meta})
		im.batch.Write(action)
		im.batch.WriteByte('\n')
		src := l.Source
		if len(src) == 0 || string(src) == "null" {
			src = json.RawMessage("{}")
		}
		im.batch.Write(src)
		im.batch.WriteByte('\n')
		im.n++
		if im.n >= im.o.BatchDocs || im.batch.Len() >= im.o.BatchBytes {
			if err := im.flush(); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("读 %s 的文档失败：%w", im.cur.name, err)
	}
	return nil
}

// flush 写出当前这一批；单篇失败计数并记录错误，不中断。
func (im *importer) flush() error {
	if im.n == 0 {
		return nil
	}
	defer func() {
		im.batch.Reset()
		im.n = 0
	}()
	q := url.Values{"refresh": {"false"}, "pipeline": {"_none"}}
	resp, err := im.r.ESRequest(im.ctx, &esapi.Request{Method: http.MethodPost, Path: []string{"_bulk"}, Query: q, Body: append([]byte(nil), im.batch.Bytes()...), NDJSON: true})
	if err != nil {
		return err
	}
	if !resp.OK() {
		return fmt.Errorf("写入 %s 失败：%w", im.cur.name, esapi.ParseError(resp.Status, resp.Body))
	}
	var out struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			ID     string          `json:"_id"`
			Status int             `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return err
	}
	ok := int64(0)
	for _, it := range out.Items {
		for _, x := range it {
			if x.Status >= 300 {
				im.st.Failed++
				im.errorf("%s 的文档 %s：%v", im.cur.name, x.ID, esapi.ParseError(x.Status, []byte(`{"error":`+string(x.Error)+`}`)))
			} else {
				ok++
			}
		}
	}
	im.st.Docs += ok
	im.cur.docs += ok
	if im.o.Progress != nil {
		im.o.Progress(im.cur.name, im.st.Docs, im.st.Failed)
	}
	return nil
}

// finish 结束当前对象：写完剩下的一批、刷新，索引再设别名、管道、阻塞与关闭状态。
func (im *importer) finish() error {
	t := im.cur
	if t == nil || t.finished {
		return nil
	}
	if err := im.flush(); err != nil {
		return err
	}
	t.finished = true
	if err := im.call(http.MethodPost, []string{t.dest, "_refresh"}, nil, nil, nil); err != nil {
		return fmt.Errorf("刷新 %s 失败：%w", t.dest, err)
	}
	if t.def == nil || im.o.VerifyMode {
		return nil
	}
	if len(t.def.Aliases) > 0 && string(t.def.Aliases) != "{}" && string(t.def.Aliases) != "null" {
		var aliases map[string]json.RawMessage
		if err := json.Unmarshal(t.def.Aliases, &aliases); err == nil && len(aliases) > 0 {
			var actions []any
			for a, d := range aliases {
				if err := im.claimAlias(im.mapped(a)); err != nil {
					return err
				}
				add := map[string]any{"index": t.dest, "alias": im.mapped(a)}
				var m map[string]json.RawMessage
				_ = json.Unmarshal(d, &m)
				for k, v := range m {
					add[k] = v
				}
				actions = append(actions, map[string]any{"add": add})
			}
			if err := im.call(http.MethodPost, []string{"_aliases"}, nil, map[string]any{"actions": actions}, nil); err != nil {
				return fmt.Errorf("设置 %s 的别名失败：%w", t.dest, err)
			}
		}
	}
	reset := map[string]any{"index.default_pipeline": nil, "index.final_pipeline": nil}
	for k, v := range t.def.Deferred {
		reset[k] = v
	}
	if err := im.call(http.MethodPut, []string{t.dest, "_settings"}, nil, reset, nil); err != nil {
		return fmt.Errorf("设置 %s 的管道与写入阻塞失败：%w", t.dest, err)
	}
	if t.def.Closed {
		if err := im.call(http.MethodPost, []string{t.dest, "_close"}, nil, nil, nil); err != nil {
			return fmt.Errorf("关闭 %s 失败：%w", t.dest, err)
		}
	}
	return nil
}

// dropAutoAliases 建索引时目标上的模板可能自动加上别名：还原的索引只要备份里的别名（finish 时按映射加），
// 这里先全部去掉，免得还原的副本（特别是改了名的）混进目标上已有的别名。
func (im *importer) dropAutoAliases(dest string) error {
	var out map[string]struct {
		Aliases map[string]json.RawMessage `json:"aliases"`
	}
	if err := im.call(http.MethodGet, []string{dest, "_alias"}, nil, nil, &out); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil
		}
		return fmt.Errorf("读取 %s 的别名失败：%w", dest, err)
	}
	var actions []any
	for idx, v := range out {
		for a := range v.Aliases {
			actions = append(actions, map[string]any{"remove": map[string]any{"index": idx, "alias": a}})
		}
	}
	if len(actions) == 0 {
		return nil
	}
	if err := im.call(http.MethodPost, []string{"_aliases"}, nil, map[string]any{"actions": actions}, nil); err != nil {
		return fmt.Errorf("去掉模板给 %s 加上的别名失败：%w", dest, err)
	}
	return nil
}

// VerifyName 还原校验的临时索引名：lemi_verify_<tag>_<原名>，超过 255 字节时截断并加哈希后缀。
func VerifyName(tag, name string) string {
	n := "lemi_verify_" + tag + "_" + strings.ToLower(name)
	if len(n) <= 255 {
		return n
	}
	sum := sha256.Sum256([]byte(name))
	cut := 255 - 9
	for cut > 0 && (n[cut]&0xC0) == 0x80 {
		cut--
	}
	return n[:cut] + "_" + hex.EncodeToString(sum[:4])
}

// HashOf 按导出时同样的方法重新读一遍目标，算文档数与内容哈希。
func HashOf(ctx context.Context, r esapi.Requester, name string) (int64, string, error) {
	var sum esapi.SumHash
	err := esapi.Scan(ctx, r, esapi.ScanOptions{Target: name}, func(hits []esapi.Hit) error {
		for _, h := range hits {
			d, err := esapi.DocDigest(h.ID, h.Routing, h.Source)
			if err != nil {
				return err
			}
			sum.Add(d)
		}
		return nil
	})
	return sum.Count(), sum.Hex(), err
}

// DeleteIndices 删除索引（即使 ctx 已经取消也会尝试），返回删除失败的说明。
func DeleteIndices(ctx context.Context, r esapi.Requester, names []string) []string {
	var errs []string
	for _, n := range names {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		err := esapi.Call(cctx, r, http.MethodDelete, []string{n}, nil, nil, nil)
		cancel()
		if err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
			errs = append(errs, n+"："+err.Error())
		}
	}
	return errs
}
