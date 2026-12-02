package elasticsearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 结构与补全（docs/drivers/elasticsearch.md §7）。

// unescapeName 路径参数里带 %2F 时主干拿到的是未解码的原文（模板引用 _index_template%2F<名>），这里解码一次。
func unescapeName(name string) string {
	if strings.HasPrefix(name, "_") && strings.Contains(strings.ToLower(name), "%2f") {
		if d, err := url.PathUnescape(name); err == nil {
			return d
		}
	}
	return name
}

// flattenFields 把映射展开成字段：嵌套对象用点号路径，多字段（fields）写成 title.keyword。
func flattenFields(props map[string]any, prefix string, out *[]driver.FieldStat, seen map[string]bool, max int) {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(*out) >= max {
			return
		}
		def := esapi.Obj(props[k])
		name := prefix + k
		typ := esapi.Str(def["type"])
		sub := esapi.Obj(def["properties"])
		if typ == "" && len(sub) > 0 {
			typ = "object"
		}
		if typ != "" && !seen[name] {
			seen[name] = true
			*out = append(*out, driver.FieldStat{Name: name, Types: map[string]float64{typ: 1}})
		}
		if len(sub) > 0 {
			flattenFields(sub, name+".", out, seen, max)
		}
		for fk, fv := range esapi.Obj(def["fields"]) {
			ft := esapi.Str(esapi.Obj(fv)["type"])
			fn := name + "." + fk
			if ft != "" && !seen[fn] && len(*out) < max {
				seen[fn] = true
				*out = append(*out, driver.FieldStat{Name: fn, Types: map[string]float64{ft: 1}})
			}
		}
	}
}

// mergeProps 把多个索引的映射 properties 合并（同名字段保留第一个）。
func mergeProps(dst, src map[string]any) {
	for k, v := range src {
		cur, ok := dst[k]
		if !ok {
			dst[k] = v
			continue
		}
		cp, sp := esapi.Obj(esapi.Obj(cur)["properties"]), esapi.Obj(esapi.Obj(v)["properties"])
		if len(cp) > 0 && len(sp) > 0 {
			mergeProps(cp, sp)
		}
	}
}

// mappingsOf 取一个目标的映射：索引名 → mappings。
func (c *Conn) mappingsOf(ctx context.Context, target string) (map[string]map[string]any, error) {
	var raw map[string]struct {
		Mappings map[string]any `json:"mappings"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{target, "_mapping"}, map[string]string{"expand_wildcards": "all"}, nil, &raw); err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for idx, v := range raw {
		out[idx] = v.Mappings
	}
	return out, nil
}

// dynamicSettings 已有索引上可以直接修改的设置（精确名或前缀*），给结构页决定哪些设置可编辑。
var dynamicSettings = []string{
	"index.number_of_replicas", "index.auto_expand_replicas", "index.refresh_interval", "index.max_result_window", "index.max_inner_result_window",
	"index.max_rescore_window", "index.max_docvalue_fields_search", "index.max_script_fields", "index.max_ngram_diff", "index.max_shingle_diff",
	"index.max_refresh_listeners", "index.analyze.max_token_count", "index.highlight.max_analyzed_offset", "index.max_terms_count",
	"index.max_regex_length", "index.query.default_field", "index.routing.allocation.*", "index.routing.rebalance.enable", "index.gc_deletes",
	"index.default_pipeline", "index.final_pipeline", "index.hidden", "index.blocks.*", "index.search.slowlog.*", "index.indexing.slowlog.*",
	"index.search.idle.after", "index.lifecycle.*", "index.mapping.total_fields.limit", "index.mapping.depth.limit", "index.mapping.nested_fields.limit",
	"index.mapping.nested_objects.limit", "index.mapping.field_name_length.limit", "index.mapping.dimension_fields.limit", "index.mapping.ignore_malformed",
	"index.mapping.coerce", "index.translog.durability", "index.translog.sync_interval", "index.translog.flush_threshold_size", "index.merge.*",
	"index.unassigned.node_left.delayed_timeout", "index.priority", "index.write.wait_for_active_shards", "index.requests.cache.enable",
	"index.max_slices_per_scroll", "index.max_adjacency_matrix_filters", "index.plugins.index_state_management.*", "index.opendistro.*",
}

// isDynamicSetting 设置名是否在可直接修改的清单里。
func isDynamicSetting(k string) bool {
	if !strings.HasPrefix(k, "index.") {
		k = "index." + k
	}
	for _, d := range dynamicSettings {
		if p, ok := strings.CutSuffix(d, "*"); ok {
			if strings.HasPrefix(k, p) {
				return true
			}
		} else if k == d {
			return true
		}
	}
	return false
}

// Collection 实现 driver.StructureReader：索引、别名、数据流、模板的结构。
func (c *Conn) Collection(ctx context.Context, catalog, db, name string) (*driver.CollectionInfo, error) {
	name = unescapeName(name)
	if db != "" && db != DB {
		return nil, driver.ErrNotFound
	}
	if kind, tname, ok := templateRef(name); ok {
		return c.templateInfo(ctx, kind, tname, name)
	}
	r, err := c.resolve(ctx, name, "all")
	if err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil, driver.ErrNotFound
		}
		return nil, err
	}
	for _, x := range r.Indices {
		if x.Name == name {
			return c.indexInfo(ctx, name)
		}
	}
	for _, x := range r.Aliases {
		if x.Name == name {
			return c.aliasInfo(ctx, name)
		}
	}
	for _, x := range r.DataStreams {
		if x.Name == name {
			return c.dataStreamInfo(ctx, name)
		}
	}
	return nil, driver.ErrNotFound
}

func (c *Conn) statsOf(ctx context.Context, target string) (*driver.Stats, []catIndex) {
	rows, err := c.catIndices(ctx, target, "all")
	if err != nil {
		return nil, nil
	}
	st := &driver.Stats{}
	for _, r := range rows {
		if n := num(r.DocsCount); n > 0 {
			st.Count += n
		}
		if n := num(r.StoreSize); n > 0 {
			st.Size += n
		}
		if n := num(r.PriStoreSize); n > 0 {
			st.StorageSize += n
		}
	}
	return st, rows
}

func (c *Conn) indexInfo(ctx context.Context, name string) (*driver.CollectionInfo, error) {
	var raw map[string]struct {
		Aliases  map[string]json.RawMessage `json:"aliases"`
		Mappings map[string]any             `json:"mappings"`
		Settings map[string]any             `json:"settings"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{name}, nil, nil, &raw); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil, driver.ErrNotFound
		}
		return nil, err
	}
	v, ok := raw[name]
	if !ok {
		for _, x := range raw {
			v = x
			break
		}
	}
	ci := &driver.CollectionInfo{Kind: "index", Name: name, DB: DB, Key: []string{"_id"}, Indexes: []driver.CollectionIndex{}}
	ci.Mapping = v.Mappings
	ci.Settings = v.Settings
	flattenFields(esapi.Obj(v.Mappings["properties"]), "", &ci.Fields, map[string]bool{}, 5000)
	aliasDefs := map[string]any{}
	for a, def := range v.Aliases {
		ci.Aliases = append(ci.Aliases, a)
		aliasDefs[a] = def
	}
	sort.Strings(ci.Aliases)
	st, rows := c.statsOf(ctx, name)
	ci.Stats = st
	idx := esapi.Obj(v.Settings["index"])
	extra := map[string]any{"primaries": esapi.Str(idx["number_of_shards"]), "replicas": esapi.Str(idx["number_of_replicas"]), "uuid": esapi.Str(idx["uuid"]),
		"creation_date": esapi.Str(idx["creation_date"]), "dynamic_settings": dynamicSettings, "alias_defs": aliasDefs}
	if len(rows) > 0 {
		extra["health"], extra["status"] = rows[0].Health, rows[0].Status
		if rows[0].DocsDeleted != "" {
			extra["docs_deleted"] = num(rows[0].DocsDeleted)
		}
	}
	if ds := esapi.Str(esapi.M(v.Settings, "index", "hidden")); ds == "true" {
		extra["hidden"] = true
	}
	ci.Extra = extra
	return ci, nil
}

func (c *Conn) aliasInfo(ctx context.Context, name string) (*driver.CollectionInfo, error) {
	m, err := c.aliasMap(ctx, name)
	if err != nil {
		return nil, err
	}
	defs := m[name]
	if len(defs) == 0 {
		return nil, driver.ErrNotFound
	}
	ci := &driver.CollectionInfo{Kind: "alias", Name: name, DB: DB, Key: []string{"_id"}, Indexes: []driver.CollectionIndex{}}
	var indices []map[string]any
	for _, d := range defs {
		e := map[string]any{"index": d.Index, "is_write_index": d.IsWrite}
		if len(d.Filter) > 0 {
			e["filter"] = d.Filter
		}
		if d.IndexRouting != "" {
			e["index_routing"] = d.IndexRouting
		}
		if d.SearchRoute != "" {
			e["search_routing"] = d.SearchRoute
		}
		indices = append(indices, e)
	}
	maps, err := c.mappingsOf(ctx, name)
	if err == nil {
		merged := map[string]any{}
		keys := make([]string, 0, len(maps))
		for k := range maps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			mergeProps(merged, esapi.Obj(maps[k]["properties"]))
		}
		ci.Mapping = map[string]any{"properties": merged}
		flattenFields(merged, "", &ci.Fields, map[string]bool{}, 5000)
	}
	ci.Stats, _ = c.statsOf(ctx, name)
	ci.Extra = map[string]any{"indices": indices}
	return ci, nil
}

func (c *Conn) dataStreamInfo(ctx context.Context, name string) (*driver.CollectionInfo, error) {
	var out struct {
		DataStreams []dataStreamInfo `json:"data_streams"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{"_data_stream", name}, map[string]string{"expand_wildcards": "all"}, nil, &out); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil, driver.ErrNotFound
		}
		return nil, err
	}
	if len(out.DataStreams) == 0 {
		return nil, driver.ErrNotFound
	}
	d := out.DataStreams[0]
	ci := &driver.CollectionInfo{Kind: "datastream", Name: name, DB: DB, Key: []string{"_id"}, Indexes: []driver.CollectionIndex{}}
	var backing []string
	for _, x := range d.Indices {
		backing = append(backing, x.IndexName)
	}
	if len(backing) > 0 {
		last := backing[len(backing)-1]
		if maps, err := c.mappingsOf(ctx, last); err == nil {
			for _, m := range maps {
				ci.Mapping = m
				flattenFields(esapi.Obj(m["properties"]), "", &ci.Fields, map[string]bool{}, 5000)
			}
		}
	}
	ci.Stats, _ = c.statsOf(ctx, name)
	ci.Extra = map[string]any{"template": d.Template, "timestamp_field": d.TimestampField.Name, "generation": d.Generation, "backing_indices": backing,
		"status": strings.ToLower(d.Status)}
	return ci, nil
}

// templateDef 取一个模板的定义（PUT 的请求体）。
func (c *Conn) templateDef(ctx context.Context, kind, name string) (json.RawMessage, error) {
	switch kind {
	case "index_template":
		var out struct {
			IndexTemplates []struct {
				Name          string          `json:"name"`
				IndexTemplate json.RawMessage `json:"index_template"`
			} `json:"index_templates"`
		}
		if err := c.callPath(ctx, http.MethodGet, []string{"_index_template", name}, nil, nil, &out); err != nil {
			return nil, err
		}
		for _, t := range out.IndexTemplates {
			if t.Name == name {
				return esapi.CleanTemplate(t.IndexTemplate), nil
			}
		}
	case "component_template":
		var out struct {
			ComponentTemplates []struct {
				Name              string          `json:"name"`
				ComponentTemplate json.RawMessage `json:"component_template"`
			} `json:"component_templates"`
		}
		if err := c.callPath(ctx, http.MethodGet, []string{"_component_template", name}, nil, nil, &out); err != nil {
			return nil, err
		}
		for _, t := range out.ComponentTemplates {
			if t.Name == name {
				return esapi.CleanTemplate(t.ComponentTemplate), nil
			}
		}
	case "legacy_template":
		var out map[string]json.RawMessage
		if err := c.callPath(ctx, http.MethodGet, []string{"_template", name}, nil, nil, &out); err != nil {
			return nil, err
		}
		if d, ok := out[name]; ok {
			return esapi.CleanTemplate(d), nil
		}
	}
	return nil, driver.ErrNotFound
}

func (c *Conn) templateInfo(ctx context.Context, kind, name, ref string) (*driver.CollectionInfo, error) {
	def, err := c.templateDef(ctx, kind, name)
	if err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil, driver.ErrNotFound
		}
		return nil, err
	}
	var d map[string]any
	_ = esapi.Decode(def, &d)
	body := d
	if kind != "legacy_template" {
		body = esapi.Obj(d["template"])
	}
	ci := &driver.CollectionInfo{Kind: "template", Name: ref, DB: DB, Indexes: []driver.CollectionIndex{}, Fields: []driver.FieldStat{}}
	if m := esapi.Obj(body["mappings"]); len(m) > 0 {
		ci.Mapping = m
		flattenFields(esapi.Obj(m["properties"]), "", &ci.Fields, map[string]bool{}, 5000)
	}
	if s := esapi.Obj(body["settings"]); len(s) > 0 {
		ci.Settings = s
	}
	for a := range esapi.Obj(body["aliases"]) {
		ci.Aliases = append(ci.Aliases, a)
	}
	sort.Strings(ci.Aliases)
	ci.Extra = map[string]any{"template": def, "template_kind": kind, "name": name}
	return ci, nil
}

// Completion 实现 driver.Completer：索引、别名、数据流 → 字段路径（最多 1000 个对象，每个最多 2000 个字段）。
func (c *Conn) Completion(ctx context.Context, catalog, db string) (map[string][]string, error) {
	out := map[string][]string{}
	r, err := c.resolve(ctx, "*", c.expandWildcards())
	if err != nil {
		return nil, err
	}
	var raw map[string]struct {
		Mappings map[string]any `json:"mappings"`
	}
	if err := c.call(ctx, http.MethodGet, "_mapping", map[string]string{"expand_wildcards": "all"}, nil, &raw); err != nil {
		return nil, err
	}
	fieldsOf := func(indices []string) []string {
		merged := map[string]any{}
		for _, i := range indices {
			if m, ok := raw[i]; ok {
				mergeProps(merged, esapi.Obj(m.Mappings["properties"]))
			}
		}
		var fs []driver.FieldStat
		flattenFields(merged, "", &fs, map[string]bool{}, 2000)
		names := make([]string, len(fs))
		for i, f := range fs {
			names[i] = f.Name
		}
		return names
	}
	add := func(name string, indices []string) {
		if len(out) >= 1000 || !c.visibleName(name) {
			return
		}
		out[name] = fieldsOf(indices)
	}
	for _, x := range r.Indices {
		if x.DataStream == "" {
			add(x.Name, []string{x.Name})
		}
	}
	for _, x := range r.Aliases {
		add(x.Name, x.Indices)
	}
	for _, x := range r.DataStreams {
		add(x.Name, x.BackingIndices)
	}
	return out, nil
}

var (
	_ driver.StructureReader = (*Conn)(nil)
	_ driver.Completer       = (*Conn)(nil)
)
