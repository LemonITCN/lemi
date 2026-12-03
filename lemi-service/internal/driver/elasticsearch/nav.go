package elasticsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 对象树（docs/drivers/elasticsearch.md §4）：根层与 ["_"] 是四个分组文件夹，展开后是索引、数据流、别名、模板。

// 分组。
const (
	groupIndexes     = "indexes"
	groupDataStreams = "datastreams"
	groupAliases     = "aliases"
	groupTemplates   = "templates"
)

// navGroups 根层的分组文件夹，按显示顺序。
var navGroups = []struct{ group, name string }{{groupIndexes, "索引"}, {groupDataStreams, "数据流"}, {groupAliases, "别名"}, {groupTemplates, "索引模板"}}

// navGroupIDs 分组类别（Info.NavGroups）。
func navGroupIDs() []string {
	out := make([]string, len(navGroups))
	for i, g := range navGroups {
		out[i] = g.group
	}
	return out
}

// 模板的 table 前缀（索引名不能以 _ 开头也不能含 /，不会混淆）。
const (
	prefixIndexTemplate     = "_index_template/"
	prefixComponentTemplate = "_component_template/"
	prefixLegacyTemplate    = "_template/"
)

// isTemplateRef table 是不是模板（带前缀）。
func isTemplateRef(t string) bool {
	return strings.HasPrefix(t, prefixIndexTemplate) || strings.HasPrefix(t, prefixComponentTemplate) || strings.HasPrefix(t, prefixLegacyTemplate)
}

// templateRef 拆开模板引用：类型（index_template | component_template | legacy_template）与名称。
func templateRef(t string) (kind, name string, ok bool) {
	switch {
	case strings.HasPrefix(t, prefixIndexTemplate):
		return "index_template", strings.TrimPrefix(t, prefixIndexTemplate), true
	case strings.HasPrefix(t, prefixComponentTemplate):
		return "component_template", strings.TrimPrefix(t, prefixComponentTemplate), true
	case strings.HasPrefix(t, prefixLegacyTemplate):
		return "legacy_template", strings.TrimPrefix(t, prefixLegacyTemplate), true
	}
	return "", "", false
}

// templateAPI 模板类型对应的接口名。
func templateAPI(kind string) string {
	switch kind {
	case "component_template":
		return "_component_template"
	case "legacy_template":
		return "_template"
	}
	return "_index_template"
}

func templatePrefix(kind string) string {
	switch kind {
	case "component_template":
		return prefixComponentTemplate
	case "legacy_template":
		return prefixLegacyTemplate
	}
	return prefixIndexTemplate
}

// resolved 是 _resolve/index 的结果。
type resolved struct {
	Indices []struct {
		Name       string   `json:"name"`
		Aliases    []string `json:"aliases"`
		Attributes []string `json:"attributes"`
		DataStream string   `json:"data_stream"`
	} `json:"indices"`
	Aliases []struct {
		Name    string   `json:"name"`
		Indices []string `json:"indices"`
	} `json:"aliases"`
	DataStreams []struct {
		Name           string   `json:"name"`
		BackingIndices []string `json:"backing_indices"`
		TimestampField string   `json:"timestamp_field"`
	} `json:"data_streams"`
}

func (c *Conn) resolve(ctx context.Context, expr, expand string) (*resolved, error) {
	var out resolved
	err := c.callPath(ctx, http.MethodGet, []string{"_resolve", "index", expr}, map[string]string{"expand_wildcards": expand}, nil, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// visibleName 隐藏名称（以 . 开头）在不显示隐藏索引时不列出。
func (c *Conn) visibleName(n string) bool { return c.showHidden || !strings.HasPrefix(n, ".") }

func (c *Conn) folders(ctx context.Context) ([]driver.NavNode, error) {
	r, err := c.resolve(ctx, "*", c.expandWildcards())
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, x := range r.Indices {
		if c.visibleName(x.Name) {
			counts[groupIndexes]++
		}
	}
	for _, x := range r.DataStreams {
		if c.visibleName(x.Name) {
			counts[groupDataStreams]++
		}
	}
	for _, x := range r.Aliases {
		if c.visibleName(x.Name) {
			counts[groupAliases]++
		}
	}
	out := make([]driver.NavNode, 0, len(navGroups))
	for _, g := range navGroups {
		acts := []string{driver.ActRefresh}
		if g.group == groupIndexes {
			acts = []string{driver.ActNewIndex, driver.ActRefresh}
		}
		n := driver.NavNode{Key: driver.NavKey(DB, g.group), Path: []string{DB, g.group}, Kind: driver.NavFolder, Name: g.name, Group: g.group, Icon: "folder",
			Expandable: true, Count: counts[g.group], Actions: acts, Ref: driver.NavRef{DB: DB, Type: g.group}}
		out = append(out, n)
	}
	return out, nil
}

// Navigate 实现 driver.Navigator。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	switch len(req.Path) {
	case 0:
		nodes, err := c.folders(ctx)
		if err != nil {
			return nil, err
		}
		return &driver.NavResult{Nodes: nodes}, nil
	case 1:
		if req.Path[0] != DB {
			return nil, driver.ErrNotFound
		}
		nodes, err := c.folders(ctx)
		if err != nil {
			return nil, err
		}
		return &driver.NavResult{Nodes: nodes}, nil
	case 2:
		if req.Path[0] != DB {
			return nil, driver.ErrNotFound
		}
		var nodes []driver.NavNode
		var err error
		switch req.Path[1] {
		case groupIndexes:
			nodes, err = c.navIndexes(ctx)
		case groupDataStreams:
			nodes, err = c.navDataStreams(ctx)
		case groupAliases:
			nodes, err = c.navAliases(ctx)
		case groupTemplates:
			nodes, err = c.navTemplates(ctx)
		default:
			return nil, driver.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		return page(nodes, req), nil
	}
	return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
}

// page 名称过滤、排序、按 limit 与偏移游标分页。
func page(nodes []driver.NavNode, req driver.NavRequest) *driver.NavResult {
	f := strings.ToLower(strings.TrimSpace(req.Filter))
	kept := nodes[:0]
	for _, n := range nodes {
		if f == "" || strings.Contains(strings.ToLower(n.Name), f) {
			kept = append(kept, n)
		}
	}
	driver.SortNodes(kept)
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	start, _ := strconv.Atoi(req.Cursor)
	if start < 0 || start > len(kept) {
		start = 0
	}
	end := min(start+limit, len(kept))
	out := &driver.NavResult{Nodes: append([]driver.NavNode{}, kept[start:end]...)}
	if end < len(kept) {
		out.NextCursor = strconv.Itoa(end)
	}
	return out
}

func indexActions() []string {
	return []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActMapping, driver.ActSettings, driver.ActStats, driver.ActExport, driver.ActImport,
		driver.ActCopyName, driver.ActRefresh, driver.ActTruncate, driver.ActDrop}
}

func countDetail(docs, size int64) string {
	var parts []string
	if docs >= 0 {
		parts = append(parts, humanCount(docs)+" 篇")
	}
	if s := driver.FormatBytes(size); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

// humanCount 1.2 万、3.4 亿这样的数量。
func humanCount(n int64) string {
	switch {
	case n >= 100000000:
		return strings.TrimSuffix(strings.TrimSuffix(strconv.FormatFloat(float64(n)/1e8, 'f', 1, 64), "0"), ".") + " 亿"
	case n >= 10000:
		return strings.TrimSuffix(strings.TrimSuffix(strconv.FormatFloat(float64(n)/1e4, 'f', 1, 64), "0"), ".") + " 万"
	}
	return strconv.FormatInt(n, 10)
}

// catIndex 是 _cat/indices 的一行。
type catIndex struct {
	Index        string `json:"index"`
	Health       string `json:"health"`
	Status       string `json:"status"`
	Pri          string `json:"pri"`
	Rep          string `json:"rep"`
	DocsCount    string `json:"docs.count"`
	DocsDeleted  string `json:"docs.deleted"`
	StoreSize    string `json:"store.size"`
	PriStoreSize string `json:"pri.store.size"`
	UUID         string `json:"uuid"`
	CreationDate string `json:"creation.date"`
}

func (c *Conn) catIndices(ctx context.Context, expr, expand string) ([]catIndex, error) {
	var rows []catIndex
	path := []string{"_cat", "indices"}
	if expr != "" {
		path = append(path, expr)
	}
	err := c.callPath(ctx, http.MethodGet, path, map[string]string{"format": "json", "bytes": "b", "expand_wildcards": expand,
		"h": "index,health,status,pri,rep,docs.count,docs.deleted,store.size,pri.store.size,uuid,creation.date"}, nil, &rows)
	return rows, err
}

func num(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func (c *Conn) navIndexes(ctx context.Context) ([]driver.NavNode, error) {
	rows, err := c.catIndices(ctx, "", c.expandWildcards())
	if err != nil {
		return nil, err
	}
	out := make([]driver.NavNode, 0, len(rows))
	for _, r := range rows {
		if !c.visibleName(r.Index) {
			continue
		}
		size := num(r.StoreSize)
		n := driver.NavNode{Key: driver.NavKey(DB, groupIndexes, r.Index), Path: []string{DB, groupIndexes, r.Index}, Kind: driver.NavIndex, Name: r.Index,
			Icon: "index", Open: driver.ActData, Actions: indexActions(), Ref: driver.NavRef{DB: DB, Table: r.Index, Type: driver.NavIndex},
			System: strings.HasPrefix(r.Index, "."), Badge: r.Health}
		if size > 0 {
			n.SizeBytes = size
		}
		if r.Status == "close" {
			n.Badge = "closed"
		} else {
			n.Detail = countDetail(num(r.DocsCount), size)
		}
		out = append(out, n)
	}
	return out, nil
}

// dataStreamInfo 是 GET _data_stream 的一项。
type dataStreamInfo struct {
	Name           string `json:"name"`
	TimestampField struct {
		Name string `json:"name"`
	} `json:"timestamp_field"`
	Indices []struct {
		IndexName string `json:"index_name"`
	} `json:"indices"`
	Generation json.Number `json:"generation"`
	Status     string      `json:"status"`
	Template   string      `json:"template"`
	Hidden     bool        `json:"hidden"`
	System     bool        `json:"system"`
}

func (c *Conn) dataStreams(ctx context.Context, name string) ([]dataStreamInfo, error) {
	var out struct {
		DataStreams []dataStreamInfo `json:"data_streams"`
	}
	path := []string{"_data_stream"}
	if name != "" {
		path = append(path, name)
	}
	if err := c.callPath(ctx, http.MethodGet, path, c.flavor.DataStreamQuery(c.expandWildcards()), nil, &out); err != nil {
		return nil, err
	}
	return out.DataStreams, nil
}

func (c *Conn) navDataStreams(ctx context.Context) ([]driver.NavNode, error) {
	list, err := c.dataStreams(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]driver.NavNode, 0, len(list))
	for _, d := range list {
		if !c.visibleName(d.Name) || (d.System && !c.showHidden) {
			continue
		}
		out = append(out, driver.NavNode{Key: driver.NavKey(DB, groupDataStreams, d.Name), Path: []string{DB, groupDataStreams, d.Name}, Kind: driver.NavDataStream,
			Name: d.Name, Icon: "datastream", Open: driver.ActData, Badge: strings.ToLower(d.Status), Detail: fmt.Sprintf("%d 个后备索引", len(d.Indices)),
			Actions: []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActStats, driver.ActExport, driver.ActImport, driver.ActCopyName, driver.ActRefresh, driver.ActDrop},
			Ref:     driver.NavRef{DB: DB, Table: d.Name, Type: driver.NavDataStream}, System: d.Hidden || d.System})
	}
	return out, nil
}

// aliasDef 是一个别名在一个索引上的定义。
type aliasDef struct {
	Index        string
	Filter       json.RawMessage
	IndexRouting string
	SearchRoute  string
	IsWrite      bool
	IsHidden     bool
}

// aliasMap 取别名 → 各索引上的定义（expr 为空 = 全部）。
func (c *Conn) aliasMap(ctx context.Context, alias string) (map[string][]aliasDef, error) {
	var raw map[string]struct {
		Aliases map[string]struct {
			Filter        json.RawMessage `json:"filter"`
			IndexRouting  string          `json:"index_routing"`
			SearchRouting string          `json:"search_routing"`
			IsWriteIndex  *bool           `json:"is_write_index"`
			IsHidden      *bool           `json:"is_hidden"`
		} `json:"aliases"`
	}
	path := []string{"_alias"}
	if alias != "" {
		path = append(path, alias)
	}
	if err := c.callPath(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return map[string][]aliasDef{}, nil
		}
		return nil, err
	}
	out := map[string][]aliasDef{}
	for idx, v := range raw {
		for name, a := range v.Aliases {
			d := aliasDef{Index: idx, Filter: a.Filter, IndexRouting: a.IndexRouting, SearchRoute: a.SearchRouting}
			if a.IsWriteIndex != nil {
				d.IsWrite = *a.IsWriteIndex
			}
			if a.IsHidden != nil {
				d.IsHidden = *a.IsHidden
			}
			out[name] = append(out[name], d)
		}
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool { return list[i].Index < list[j].Index })
	}
	return out, nil
}

func (c *Conn) navAliases(ctx context.Context) ([]driver.NavNode, error) {
	m, err := c.aliasMap(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]driver.NavNode, 0, len(m))
	for name, defs := range m {
		hidden := false
		write := false
		var idx []string
		for _, d := range defs {
			hidden = hidden || d.IsHidden
			write = write || d.IsWrite
			idx = append(idx, d.Index)
		}
		if !c.visibleName(name) || (hidden && !c.showHidden) {
			continue
		}
		detail := "→ " + strings.Join(idx, ", ")
		if len(idx) > 3 {
			detail = fmt.Sprintf("%d 个索引", len(idx))
		}
		n := driver.NavNode{Key: driver.NavKey(DB, groupAliases, name), Path: []string{DB, groupAliases, name}, Kind: driver.NavAlias, Name: name, Icon: "link",
			Open: driver.ActData, Detail: detail, Actions: []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActExport, driver.ActCopyName, driver.ActRefresh, driver.ActDrop},
			Ref: driver.NavRef{DB: DB, Table: name, Type: driver.NavAlias}, System: strings.HasPrefix(name, ".") || hidden}
		if write {
			n.Badge = "写"
		}
		out = append(out, n)
	}
	return out, nil
}

// templateItem 是一个模板。
type templateItem struct {
	Kind     string // index_template | component_template | legacy_template
	Name     string
	Patterns []string
	Def      json.RawMessage // PUT 的请求体
	Managed  bool
}

// templates 列出模板（skipManaged 时跳过内置模板：_meta.managed=true 或名称以 . 开头）。
func (c *Conn) templates(ctx context.Context, skipManaged bool) ([]templateItem, error) {
	var out []templateItem
	var it struct {
		IndexTemplates []struct {
			Name          string          `json:"name"`
			IndexTemplate json.RawMessage `json:"index_template"`
		} `json:"index_templates"`
	}
	if err := c.call(ctx, http.MethodGet, "_index_template", nil, nil, &it); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, err
	}
	for _, t := range it.IndexTemplates {
		var d struct {
			IndexPatterns []string `json:"index_patterns"`
			Meta          struct {
				Managed bool `json:"managed"`
			} `json:"_meta"`
		}
		_ = json.Unmarshal(t.IndexTemplate, &d)
		out = append(out, templateItem{Kind: "index_template", Name: t.Name, Patterns: d.IndexPatterns, Def: esapi.CleanTemplate(t.IndexTemplate), Managed: d.Meta.Managed})
	}
	var ct struct {
		ComponentTemplates []struct {
			Name              string          `json:"name"`
			ComponentTemplate json.RawMessage `json:"component_template"`
		} `json:"component_templates"`
	}
	if err := c.call(ctx, http.MethodGet, "_component_template", nil, nil, &ct); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, err
	}
	for _, t := range ct.ComponentTemplates {
		var d struct {
			Meta struct {
				Managed bool `json:"managed"`
			} `json:"_meta"`
		}
		_ = json.Unmarshal(t.ComponentTemplate, &d)
		out = append(out, templateItem{Kind: "component_template", Name: t.Name, Def: esapi.CleanTemplate(t.ComponentTemplate), Managed: d.Meta.Managed})
	}
	var legacy map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "_template", nil, nil, &legacy); err == nil {
		for name, def := range legacy {
			var d struct {
				IndexPatterns []string `json:"index_patterns"`
			}
			_ = json.Unmarshal(def, &d)
			out = append(out, templateItem{Kind: "legacy_template", Name: name, Patterns: d.IndexPatterns, Def: esapi.CleanTemplate(def)})
		}
	}
	if skipManaged {
		kept := out[:0]
		for _, t := range out {
			if !t.Managed && !strings.HasPrefix(t.Name, ".") {
				kept = append(kept, t)
			}
		}
		out = kept
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind > out[j].Kind // index_template 在前
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (c *Conn) navTemplates(ctx context.Context) ([]driver.NavNode, error) {
	list, err := c.templates(ctx, !c.showHidden)
	if err != nil {
		return nil, err
	}
	out := make([]driver.NavNode, 0, len(list))
	for _, t := range list {
		ref := templatePrefix(t.Kind) + t.Name
		n := driver.NavNode{Key: driver.NavKey(DB, groupTemplates, ref), Path: []string{DB, groupTemplates, ref}, Kind: driver.NavTemplate, Name: t.Name, Icon: "template",
			Open: driver.ActDesign, Detail: strings.Join(t.Patterns, ", "), Actions: []string{driver.ActDesign, driver.ActCopyName, driver.ActRefresh, driver.ActDrop},
			Ref: driver.NavRef{DB: DB, Table: ref, Type: driver.NavTemplate}, System: t.Managed || strings.HasPrefix(t.Name, ".")}
		switch t.Kind {
		case "component_template":
			n.Badge = "组件"
		case "legacy_template":
			n.Badge = "旧版"
		}
		out = append(out, n)
	}
	return out, nil
}

var _ driver.Navigator = (*Conn)(nil)
