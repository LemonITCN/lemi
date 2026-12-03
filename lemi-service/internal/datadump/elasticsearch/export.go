package elasticsearch

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// ExportOptions 是导出选项。
type ExportOptions struct {
	// ShowHidden 也导出隐藏索引与数据流（系统索引永远不导出）。
	ShowHidden bool
	// Batch 每批读取的篇数，默认 1000。
	Batch int
	// ChunkBytes 每个 NDJSON 段的上限，默认 32 MB。
	ChunkBytes int
	// Progress 每读完一批调用：当前对象、已完成对象数、对象总数、这一批的篇数。
	Progress func(name string, done, total int, docs int)
	// Include 只导出名称满足条件的索引、数据流与模板（nil = 全部）。
	Include func(name string) bool
}

func (o ExportOptions) includes(name string) bool { return o.Include == nil || o.Include(name) }

// ExportResult 是导出的结果：每个对象的文档数与哈希、警告、各索引上实际导出的别名（写进备份清单）。
type ExportResult struct {
	Header  Header
	Summary Summary
	Aliases []string
}

// skipSettings 不可移植、导入时不能指定的设置。
var skipSettings = []string{"index.uuid", "index.creation_date", "index.version.", "index.provided_name", "index.history.uuid", "index.resize.",
	"index.routing.allocation.initial_recovery.", "index.store.snapshot.", "index.frozen", "index.search.throttled", "index.verified_before_close",
	"index.shrink.", "index.downsample.", "index.creation_date_string"}

// deferredSettings 导入完数据后再设的设置。
var deferredSettings = []string{"index.blocks.", "index.default_pipeline", "index.final_pipeline"}

func matchAny(k string, list []string) bool {
	for _, p := range list {
		if k == p || (strings.HasSuffix(p, ".") && strings.HasPrefix(k, p)) {
			return true
		}
	}
	return false
}

// cleanSettings 去掉不可移植的设置，把阻塞与管道放进 deferred。分配规则（require / include / exclude）只保留 _tier_preference。
func cleanSettings(flat map[string]json.RawMessage) (keep, deferred map[string]json.RawMessage) {
	keep, deferred = map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for k, v := range flat {
		switch {
		case matchAny(k, skipSettings):
		case (strings.HasPrefix(k, "index.routing.allocation.require.") || strings.HasPrefix(k, "index.routing.allocation.include.") ||
			strings.HasPrefix(k, "index.routing.allocation.exclude.")) && !strings.HasSuffix(k, "._tier_preference"):
		case matchAny(k, deferredSettings):
			deferred[k] = v
		default:
			keep[k] = v
		}
	}
	return keep, deferred
}

type exporter struct {
	ctx     context.Context
	r       esapi.Requester
	tw      *tar.Writer
	o       ExportOptions
	res     *ExportResult
	aliases map[string]bool
	now     time.Time
	total   int
	done    int
}

func (e *exporter) warn(msg string) { e.res.Summary.Warnings = append(e.res.Summary.Warnings, msg) }

func (e *exporter) file(name string, data []byte) error {
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: e.now, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := e.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := e.tw.Write(data)
	return err
}

func (e *exporter) jsonFile(name string, v any) error {
	b, err := esapi.Marshal(v)
	if err != nil {
		return err
	}
	return e.file(name, b)
}

func (e *exporter) expand() string {
	if e.o.ShowHidden {
		return "all"
	}
	return "open,closed"
}

// Export 把集群里的索引、数据流、模板与别名导出成 .lemies 包（tar）写到 w。
func Export(ctx context.Context, r esapi.Requester, w io.Writer, o ExportOptions) (*ExportResult, error) {
	if o.Batch <= 0 {
		o.Batch = 1000
	}
	if o.ChunkBytes <= 0 {
		o.ChunkBytes = 32 << 20
	}
	e := &exporter{ctx: ctx, r: r, tw: tar.NewWriter(w), o: o, res: &ExportResult{}, aliases: map[string]bool{}, now: time.Now().UTC().Truncate(time.Second)}
	f := r.ESFlavor()
	h := Header{Format: Format, Tool: Tool, CreatedAt: e.now.Format(time.RFC3339), HashAlgorithm: esapi.HashAlgorithm,
		Source: SourceRef{Product: f.Product(), Version: f.Number}, Indices: []string{}, DataStreams: []string{}}
	var root struct {
		ClusterName string `json:"cluster_name"`
		ClusterUUID string `json:"cluster_uuid"`
	}
	if esapi.Call(ctx, r, http.MethodGet, nil, nil, nil, &root) == nil {
		h.Source.ClusterName, h.Source.ClusterUUID = root.ClusterName, root.ClusterUUID
	}
	// 对象清单
	var res struct {
		Indices []struct {
			Name       string   `json:"name"`
			Aliases    []string `json:"aliases"`
			Attributes []string `json:"attributes"`
			DataStream string   `json:"data_stream"`
		} `json:"indices"`
		DataStreams []struct {
			Name string `json:"name"`
		} `json:"data_streams"`
	}
	if err := esapi.Call(ctx, r, http.MethodGet, []string{"_resolve", "index", "*"}, esapi.Q("expand_wildcards", e.expand()), nil, &res); err != nil {
		return nil, fmt.Errorf("列出索引失败：%w", err)
	}
	closed := map[string]bool{}
	aliases := map[string]bool{}
	for _, x := range res.Indices {
		if x.DataStream != "" || isSystemName(x.Name) || hasAttr(x.Attributes, "system") || !o.includes(x.Name) {
			continue
		}
		h.Indices = append(h.Indices, x.Name)
		closed[x.Name] = hasAttr(x.Attributes, "closed")
		for _, a := range x.Aliases {
			aliases[a] = true
		}
	}
	for a := range aliases {
		h.Aliases = append(h.Aliases, a)
	}
	sort.Strings(h.Aliases)
	streams, err := e.dataStreams()
	if err != nil {
		return nil, err
	}
	kept := streams[:0]
	for _, d := range streams {
		if o.includes(d.Name) {
			kept = append(kept, d)
			h.DataStreams = append(h.DataStreams, d.Name)
			if d.Template != "" {
				if h.StreamTemplates == nil {
					h.StreamTemplates = map[string]string{}
				}
				h.StreamTemplates[d.Name] = d.Template
			}
		}
	}
	streams = kept
	all, err := listTemplates(ctx, r)
	if err != nil {
		return nil, err
	}
	var tpls []tplItem
	for _, t := range all {
		if o.includes(t.name) {
			tpls = append(tpls, t)
		}
	}
	for _, t := range tpls {
		switch t.kind {
		case "component":
			h.Templates.Component = append(h.Templates.Component, t.name)
		case "index":
			h.Templates.Index = append(h.Templates.Index, t.name)
		case "legacy":
			h.Templates.Legacy = append(h.Templates.Legacy, t.name)
		}
	}
	sort.Strings(h.Indices)
	e.res.Header = h
	e.total = len(h.Indices) + len(h.DataStreams)
	if err := e.jsonFile("lemies.json", h); err != nil {
		return nil, err
	}
	for _, t := range tpls {
		if err := e.file("templates/"+t.kind+"/"+encName(t.name)+".json", t.body); err != nil {
			return nil, err
		}
	}
	for _, name := range h.Indices {
		if err := e.index(name, closed[name]); err != nil {
			if gone(err) {
				e.warn(fmt.Sprintf("索引 %s 在备份过程中被删除，已跳过", name))
				e.done++
				continue
			}
			return nil, fmt.Errorf("导出索引 %s 失败：%w", name, err)
		}
		e.done++
	}
	for _, d := range streams {
		if err := e.stream(d); err != nil {
			if gone(err) {
				e.warn(fmt.Sprintf("数据流 %s 在备份过程中被删除，已跳过", d.Name))
				e.done++
				continue
			}
			return nil, fmt.Errorf("导出数据流 %s 失败：%w", d.Name, err)
		}
		e.done++
	}
	if err := e.jsonFile("summary.json", e.res.Summary); err != nil {
		return nil, err
	}
	for a := range e.aliases {
		e.res.Aliases = append(e.res.Aliases, a)
	}
	sort.Strings(e.res.Aliases)
	if err := e.tw.Close(); err != nil {
		return nil, err
	}
	return e.res, nil
}

// gone 对象在列出之后、读取之前被删掉了（ILM 滚动删除、别人删除）：跳过而不是让整个备份失败。
// 已经写进包里的部分（定义、前几段文档）没有对应的 summary 项，导入时照常建出来。
func gone(err error) bool {
	return esapi.IsType(err, "index_not_found_exception")
}

func hasAttr(list []string, a string) bool {
	for _, x := range list {
		if x == a {
			return true
		}
	}
	return false
}

// isSystemName 系统索引（安全、Kibana、监控、任务等）永远不备份。
func isSystemName(n string) bool {
	for _, p := range []string{".security", ".kibana", ".tasks", ".async-search", ".fleet", ".apm", ".monitoring", ".watches", ".triggered_watches",
		".ml-", ".transform", ".geoip", ".opendistro", ".plugins-", ".opensearch", ".ql-", ".slm", ".enrich", ".internal", ".logs-deprecation"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

type streamInfo struct {
	Name           string `json:"name"`
	Template       string `json:"template"`
	TimestampField struct {
		Name string `json:"name"`
	} `json:"timestamp_field"`
	Indices []struct {
		IndexName string `json:"index_name"`
	} `json:"indices"`
	Hidden bool `json:"hidden"`
	System bool `json:"system"`
}

func (e *exporter) dataStreams() ([]streamInfo, error) {
	var out struct {
		DataStreams []streamInfo `json:"data_streams"`
	}
	q := url.Values{}
	for k, v := range e.r.ESFlavor().DataStreamQuery(e.expand()) {
		q.Set(k, v)
	}
	if err := esapi.Call(e.ctx, e.r, http.MethodGet, []string{"_data_stream"}, q, nil, &out); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) || esapi.IsStatus(err, http.StatusMethodNotAllowed) {
			return nil, nil // 没有数据流功能
		}
		return nil, fmt.Errorf("列出数据流失败：%w", err)
	}
	var list []streamInfo
	for _, d := range out.DataStreams {
		if d.System || isSystemName(d.Name) || (d.Hidden && !e.o.ShowHidden) {
			continue
		}
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

type tplItem struct {
	kind, name string
	body       []byte
}

// listTemplates 用户自建的模板（跳过 _meta.managed=true 与名称以 . 开头的内置模板）：组件模板在前（索引模板可能用到）。
func listTemplates(ctx context.Context, r esapi.Requester) ([]tplItem, error) {
	var out []tplItem
	managed := func(raw json.RawMessage) bool {
		var d struct {
			Meta struct {
				Managed bool `json:"managed"`
			} `json:"_meta"`
		}
		_ = json.Unmarshal(raw, &d)
		return d.Meta.Managed
	}
	var ct struct {
		ComponentTemplates []struct {
			Name              string          `json:"name"`
			ComponentTemplate json.RawMessage `json:"component_template"`
		} `json:"component_templates"`
	}
	if err := esapi.Call(ctx, r, http.MethodGet, []string{"_component_template"}, nil, nil, &ct); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("列出组件模板失败：%w", err)
	}
	for _, t := range ct.ComponentTemplates {
		if !managed(t.ComponentTemplate) && !strings.HasPrefix(t.Name, ".") {
			out = append(out, tplItem{"component", t.Name, esapi.CleanTemplate(t.ComponentTemplate)})
		}
	}
	var it struct {
		IndexTemplates []struct {
			Name          string          `json:"name"`
			IndexTemplate json.RawMessage `json:"index_template"`
		} `json:"index_templates"`
	}
	if err := esapi.Call(ctx, r, http.MethodGet, []string{"_index_template"}, nil, nil, &it); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("列出索引模板失败：%w", err)
	}
	for _, t := range it.IndexTemplates {
		if !managed(t.IndexTemplate) && !strings.HasPrefix(t.Name, ".") {
			out = append(out, tplItem{"index", t.Name, esapi.CleanTemplate(t.IndexTemplate)})
		}
	}
	var legacy map[string]json.RawMessage
	if err := esapi.Call(ctx, r, http.MethodGet, []string{"_template"}, nil, nil, &legacy); err == nil {
		for name, def := range legacy {
			if !strings.HasPrefix(name, ".") {
				out = append(out, tplItem{"legacy", name, esapi.CleanTemplate(def)})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		order := map[string]int{"component": 0, "index": 1, "legacy": 2}
		if order[out[i].kind] != order[out[j].kind] {
			return order[out[i].kind] < order[out[j].kind]
		}
		return out[i].name < out[j].name
	})
	return out, nil
}

// flatSettingsOf 取一个索引的扁平设置。
func flatSettingsOf(ctx context.Context, r esapi.Requester, name string) (map[string]json.RawMessage, error) {
	var out map[string]struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := esapi.Call(ctx, r, http.MethodGet, []string{name, "_settings"}, esapi.Q("flat_settings", "true"), nil, &out); err != nil {
		return nil, err
	}
	if v, ok := out[name]; ok {
		return v.Settings, nil
	}
	for _, v := range out {
		return v.Settings, nil
	}
	return map[string]json.RawMessage{}, nil
}

// indexMeta 取一个索引的映射与别名。
func indexMeta(ctx context.Context, r esapi.Requester, name string) (mappings, aliases json.RawMessage, err error) {
	var out map[string]struct {
		Mappings json.RawMessage `json:"mappings"`
		Aliases  json.RawMessage `json:"aliases"`
	}
	if err := esapi.Call(ctx, r, http.MethodGet, []string{name}, nil, nil, &out); err != nil {
		return nil, nil, err
	}
	v, ok := out[name]
	if !ok {
		for _, x := range out {
			v = x
			break
		}
	}
	return v.Mappings, v.Aliases, nil
}

// sourceState 看映射里的 _source：关闭（只有结构）、有 includes / excludes（只能还原保存下来的部分）。
func sourceState(mappings json.RawMessage) (disabled, partial bool) {
	var m struct {
		Source *struct {
			Enabled  *bool    `json:"enabled"`
			Includes []string `json:"includes"`
			Excludes []string `json:"excludes"`
		} `json:"_source"`
	}
	if json.Unmarshal(mappings, &m) != nil || m.Source == nil {
		return false, false
	}
	if m.Source.Enabled != nil && !*m.Source.Enabled {
		return true, false
	}
	return false, len(m.Source.Includes) > 0 || len(m.Source.Excludes) > 0
}

func (e *exporter) index(name string, closed bool) error {
	flat, err := flatSettingsOf(e.ctx, e.r, name)
	if err != nil {
		return err
	}
	mappings, aliases, err := indexMeta(e.ctx, e.r, name)
	if err != nil {
		return err
	}
	keep, deferred := cleanSettings(flat)
	def := IndexDef{Settings: keep, Mappings: mappings, Aliases: aliases, Closed: closed}
	var names map[string]json.RawMessage
	if json.Unmarshal(aliases, &names) == nil {
		for a := range names {
			e.aliases[a] = true
		}
	}
	if len(deferred) > 0 {
		def.Deferred = deferred
	}
	disabled, partial := sourceState(mappings)
	def.NoSource = disabled
	if disabled {
		e.warn(fmt.Sprintf("索引 %s 关闭了 _source，只备份了结构，没有文档", name))
	} else if partial {
		e.warn(fmt.Sprintf("索引 %s 的 _source 有 includes / excludes，只能还原保存下来的部分字段", name))
	}
	if closed {
		e.warn(fmt.Sprintf("索引 %s 是关闭的，只备份了结构", name))
	}
	if err := e.jsonFile("indices/"+encName(name)+"/index.json", def); err != nil {
		return err
	}
	c := Counted{Name: name}
	if !disabled && !closed {
		if err := e.docs("indices/"+encName(name), name, &c); err != nil {
			return err
		}
	}
	e.res.Summary.Indices = append(e.res.Summary.Indices, c)
	return nil
}

func (e *exporter) stream(d streamInfo) error {
	def := StreamDef{Name: d.Name, Template: d.Template, TimestampField: d.TimestampField.Name}
	if n := len(d.Indices); n > 0 {
		last := d.Indices[n-1].IndexName
		if m, _, err := indexMeta(e.ctx, e.r, last); err == nil {
			def.Mappings = m
		}
		if flat, err := flatSettingsOf(e.ctx, e.r, last); err == nil {
			keep, _ := cleanSettings(flat)
			def.Settings = keep
		}
	}
	if err := e.jsonFile("datastreams/"+encName(d.Name)+"/stream.json", def); err != nil {
		return err
	}
	c := Counted{Name: d.Name}
	if err := e.docs("datastreams/"+encName(d.Name), d.Name, &c); err != nil {
		return err
	}
	e.res.Summary.DataStreams = append(e.res.Summary.DataStreams, c)
	return nil
}

// docs 用 PIT（或 scroll）一致读取一个目标的全部文档，按段写 NDJSON，同时算文档数与内容哈希。
func (e *exporter) docs(dir, target string, c *Counted) error {
	var buf bytes.Buffer
	chunk := 0
	var sum esapi.SumHash
	flush := func() error {
		if buf.Len() == 0 {
			return nil
		}
		chunk++
		err := e.file(fmt.Sprintf("%s/docs-%06d.ndjson", dir, chunk), buf.Bytes())
		buf.Reset()
		return err
	}
	err := esapi.Scan(e.ctx, e.r, esapi.ScanOptions{Target: target, Batch: e.o.Batch}, func(hits []esapi.Hit) error {
		for _, h := range hits {
			src := h.Source
			if len(src) == 0 {
				src = json.RawMessage("null")
			}
			d, err := esapi.DocDigest(h.ID, h.Routing, h.Source)
			if err != nil {
				return fmt.Errorf("文档 %s 的 _source 不是合法的 JSON：%w", h.ID, err)
			}
			sum.Add(d)
			line, err := esapi.Marshal(Line{ID: h.ID, Routing: h.Routing, Source: src})
			if err != nil {
				return err
			}
			buf.Write(line)
			buf.WriteByte('\n')
			if buf.Len() >= e.o.ChunkBytes {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if e.o.Progress != nil {
			e.o.Progress(target, e.done, e.total, len(hits))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	c.Docs, c.Hash = sum.Count(), sum.Hex()
	return nil
}
