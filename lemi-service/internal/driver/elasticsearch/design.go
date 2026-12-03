package elasticsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 设计器与对象管理动作（docs/drivers/elasticsearch.md §8）：全部先生成预览（Dev Tools 写法的请求），确认后执行。

// validIndexName 检查新索引名（ES 的规则：小写，不能以 _ - + 开头，不能包含 \ / * ? " < > | 空格 , # :，不超过 255 字节）。
func validIndexName(n string) error {
	switch {
	case n == "":
		return errors.New("请填写索引名")
	case n == "." || n == "..":
		return errors.New("索引名不能是 . 或 ..")
	case n != strings.ToLower(n):
		return errors.New("索引名只能用小写字母")
	case strings.HasPrefix(n, "_") || strings.HasPrefix(n, "-") || strings.HasPrefix(n, "+"):
		return errors.New("索引名不能以 _、-、+ 开头")
	case strings.ContainsAny(n, "\\/*?\"<>| ,#:\t\r\n"):
		return errors.New(`索引名不能包含 \ / * ? " < > | 空格 , # :`)
	case len(n) > 255:
		return errors.New("索引名不能超过 255 字节")
	}
	return nil
}

// validTemplateName 检查模板名。
func validTemplateName(n string) error {
	switch {
	case n == "":
		return errors.New("请填写模板名")
	case strings.ContainsAny(n, "\\/*?\"<>| ,#\t\r\n"):
		return errors.New(`模板名不能包含 \ / * ? " < > | 空格 , #`)
	case strings.HasPrefix(n, "_"):
		return errors.New("模板名不能以 _ 开头")
	}
	return nil
}

// pretty 把请求体缩进 2 格（预览用）。
func pretty(raw []byte) []byte {
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		return raw
	}
	return b.Bytes()
}

// step 生成一步：预览文本为 Dev Tools 写法，执行时发同一个请求。
func (c *Conn) step(method string, path []string, q url.Values, body []byte, after func(resp []byte)) driver.PlanStep {
	text := method + " " + PathText(path, q)
	if body != nil {
		text += "\n" + string(pretty(body))
	}
	return driver.PlanStep{Text: text, Run: func(ctx context.Context) error {
		resp, err := c.request(ctx, &esapi.Request{Method: method, Path: path, Query: q, Body: body})
		if err != nil {
			return err
		}
		if !resp.OK() {
			return esapi.ParseError(resp.Status, resp.Body)
		}
		if after != nil {
			after(resp.Body)
		}
		return nil
	}}
}

// designSpec 是设计器的 spec（docs/drivers/elasticsearch.md §8.1）。
type designSpec struct {
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Mappings  json.RawMessage `json:"mappings"`
	Settings  json.RawMessage `json:"settings"`
	Aliases   json.RawMessage `json:"aliases"`
	AddFields json.RawMessage `json:"add_fields"`
	Template  json.RawMessage `json:"template"`
}

func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

func objectOrErr(raw json.RawMessage, what string) (json.RawMessage, error) {
	if esapi.Kind(raw) != "object" {
		return nil, fmt.Errorf("%s必须是 JSON 对象", what)
	}
	return esapi.Compact(raw)
}

// PlanDesign 实现 driver.Designer。
func (c *Conn) PlanDesign(ctx context.Context, req driver.DesignRequest) (*driver.Plan, error) {
	var spec designSpec
	if len(req.Spec) > 0 && string(req.Spec) != "null" {
		if err := json.Unmarshal(req.Spec, &spec); err != nil {
			return nil, fmt.Errorf("设计不正确：%w", err)
		}
	}
	table := unescapeName(strings.TrimSpace(req.Table))
	if table == "" {
		switch spec.Kind {
		case "", "index":
			return c.planCreateIndex(spec)
		case "index_template", "component_template", "legacy_template":
			return c.planTemplate(ctx, spec.Kind, strings.TrimSpace(spec.Name), spec.Template, true)
		}
		return nil, fmt.Errorf("不支持的类型 %q", spec.Kind)
	}
	if kind, name, ok := templateRef(table); ok {
		return c.planTemplate(ctx, kind, name, spec.Template, false)
	}
	plan := &driver.Plan{}
	if present(spec.AddFields) {
		body, err := objectOrErr(spec.AddFields, "追加的字段")
		if err != nil {
			return nil, err
		}
		fs, _ := esapi.Object(body)
		if len(fs) == 0 {
			return nil, errors.New("请至少追加一个字段")
		}
		if !(len(fs) >= 1 && fs[0].Key == "properties") {
			body = []byte(`{"properties":` + string(body) + `}`)
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodPut, []string{table, "_mapping"}, nil, body, nil))
		plan.Warnings = append(plan.Warnings, "已有字段的类型不能修改，只能追加新字段与多字段")
	}
	if present(spec.Settings) {
		st, err := c.settingsStep(ctx, table, spec.Settings)
		if err != nil {
			return nil, err
		}
		if st != nil {
			plan.Steps = append(plan.Steps, *st)
		}
	}
	if present(spec.Aliases) {
		st, err := c.aliasesStep(ctx, table, spec.Aliases)
		if err != nil {
			return nil, err
		}
		if st != nil {
			plan.Steps = append(plan.Steps, *st)
		}
	}
	plan.Atomic = len(plan.Steps) <= 1
	return plan, nil
}

func (c *Conn) planCreateIndex(spec designSpec) (*driver.Plan, error) {
	name := strings.TrimSpace(spec.Name)
	if err := validIndexName(name); err != nil {
		return nil, err
	}
	body := map[string]json.RawMessage{}
	for _, x := range []struct {
		key  string
		raw  json.RawMessage
		what string
	}{{"settings", spec.Settings, "设置"}, {"mappings", spec.Mappings, "映射"}, {"aliases", spec.Aliases, "别名"}} {
		if !present(x.raw) {
			continue
		}
		v, err := objectOrErr(x.raw, x.what)
		if err != nil {
			return nil, err
		}
		if string(v) != "{}" {
			body[x.key] = v
		}
	}
	var raw []byte
	if len(body) > 0 {
		raw = orderedBody(body, "settings", "mappings", "aliases")
	}
	return &driver.Plan{Atomic: true, Steps: []driver.PlanStep{c.step(http.MethodPut, []string{name}, nil, raw, nil)}}, nil
}

// orderedBody 按给定的键顺序写 JSON 对象（预览好读）。
func orderedBody(m map[string]json.RawMessage, order ...string) []byte {
	var fs []esapi.Field
	for _, k := range order {
		if v, ok := m[k]; ok {
			fs = append(fs, esapi.Field{Key: k, Value: v})
		}
	}
	return fieldsJSON(fs)
}

func (c *Conn) planTemplate(ctx context.Context, kind, name string, tpl json.RawMessage, create bool) (*driver.Plan, error) {
	if err := validTemplateName(name); err != nil {
		return nil, err
	}
	body, err := objectOrErr(esapi.CleanTemplate(tpl), "模板定义")
	if err != nil {
		return nil, err
	}
	if !create {
		if cur, err := c.templateDef(ctx, kind, name); err == nil {
			a, _ := esapi.Canonical(cur)
			b, _ := esapi.Canonical(body)
			if bytes.Equal(a, b) {
				return &driver.Plan{}, nil
			}
		}
	}
	return &driver.Plan{Atomic: true, Steps: []driver.PlanStep{c.step(http.MethodPut, []string{templateAPI(kind), name}, nil, body, nil)}}, nil
}

// flatSettings 把设置（扁平或嵌套）展开成 index.xxx → 值。
func flatSettings(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if esapi.Kind(raw) != "object" {
		return nil, errors.New("设置必须是 JSON 对象")
	}
	out := map[string]json.RawMessage{}
	var walk func(prefix string, raw json.RawMessage) error
	walk = func(prefix string, raw json.RawMessage) error {
		fs, err := esapi.Object(raw)
		if err != nil {
			return err
		}
		for _, f := range fs {
			k := f.Key
			if prefix != "" {
				k = prefix + "." + f.Key
			}
			if esapi.Kind(f.Value) == "object" {
				if err := walk(k, f.Value); err != nil {
					return err
				}
				continue
			}
			out[k] = f.Value
		}
		return nil
	}
	if err := walk("", raw); err != nil {
		return nil, err
	}
	norm := map[string]json.RawMessage{}
	for k, v := range out {
		if !strings.HasPrefix(k, "index.") {
			k = "index." + k
		}
		norm[k] = v
	}
	return norm, nil
}

// settingText 设置值的比较形式：ES 返回的设置值都是字符串（数组为字符串数组）。
func settingText(raw json.RawMessage) string {
	switch esapi.Kind(raw) {
	case "string":
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	case "null", "":
		return ""
	case "array":
		var arr []json.RawMessage
		_ = json.Unmarshal(raw, &arr)
		parts := make([]string, len(arr))
		for i, x := range arr {
			parts[i] = settingText(x)
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	return strings.TrimSpace(string(raw))
}

// staticSettings 只能在建索引时指定的设置。
var staticSettings = []string{"index.number_of_shards", "index.number_of_routing_shards", "index.routing_partition_size", "index.sort.", "index.soft_deletes.",
	"index.store.type", "index.mode", "index.codec", "index.shard.check_on_startup"}

func (c *Conn) settingsStep(ctx context.Context, table string, raw json.RawMessage) (*driver.PlanStep, error) {
	want, err := flatSettings(raw)
	if err != nil {
		return nil, err
	}
	var cur map[string]struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{table, "_settings"}, map[string]string{"flat_settings": "true"}, nil, &cur); err != nil {
		return nil, err
	}
	changed := map[string]json.RawMessage{}
	for k, v := range want {
		diff := len(cur) == 0
		for _, idx := range cur {
			if settingText(idx.Settings[k]) != settingText(v) {
				diff = true
			}
		}
		if !diff {
			continue
		}
		for _, s := range staticSettings {
			if k == s || (strings.HasSuffix(s, ".") && strings.HasPrefix(k, s)) {
				return nil, fmt.Errorf("「%s」是静态设置，只能在新建索引时指定", k)
			}
		}
		changed[k] = v
	}
	if len(changed) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(changed))
	for k := range changed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fs := make([]esapi.Field, len(keys))
	for i, k := range keys {
		fs[i] = esapi.Field{Key: k, Value: changed[k]}
	}
	st := c.step(http.MethodPut, []string{table, "_settings"}, nil, fieldsJSON(fs), nil)
	return &st, nil
}

// aliasesStep 按目标别名全集与现状比较，生成一个 POST _aliases（增删在一个请求里，原子）。
func (c *Conn) aliasesStep(ctx context.Context, table string, raw json.RawMessage) (*driver.PlanStep, error) {
	if esapi.Kind(raw) != "object" {
		return nil, errors.New("别名必须是 JSON 对象：{别名: 定义}")
	}
	want, err := esapi.Object(raw)
	if err != nil {
		return nil, err
	}
	var cur map[string]struct {
		Aliases map[string]json.RawMessage `json:"aliases"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{table, "_alias"}, nil, nil, &cur); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, err
	}
	have := map[string]json.RawMessage{}
	for idx, v := range cur {
		if idx != table && len(cur) > 1 {
			return nil, errors.New("只能修改单个索引的别名")
		}
		for a, d := range v.Aliases {
			have[a] = d
		}
	}
	var actions []any
	wanted := map[string]bool{}
	for _, f := range want {
		name := strings.TrimSpace(f.Key)
		if name == "" {
			return nil, errors.New("别名不能为空")
		}
		wanted[name] = true
		def := f.Value
		if !present(def) {
			def = json.RawMessage("{}")
		}
		if esapi.Kind(def) != "object" {
			return nil, fmt.Errorf("别名 %s 的定义必须是 JSON 对象", name)
		}
		if old, ok := have[name]; ok {
			a, _ := esapi.Canonical(old)
			b, _ := esapi.Canonical(def)
			if bytes.Equal(a, b) {
				continue
			}
		}
		add := map[string]any{"index": table, "alias": name}
		var d map[string]json.RawMessage
		_ = json.Unmarshal(def, &d)
		for k, v := range d {
			add[k] = v
		}
		if _, ok := have[name]; ok {
			actions = append(actions, map[string]any{"remove": map[string]any{"index": table, "alias": name}})
		}
		actions = append(actions, map[string]any{"add": add})
	}
	var gone []string
	for name := range have {
		if !wanted[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	for _, name := range gone {
		actions = append(actions, map[string]any{"remove": map[string]any{"index": table, "alias": name}})
	}
	if len(actions) == 0 {
		return nil, nil
	}
	st := c.step(http.MethodPost, []string{"_aliases"}, nil, esapi.MustMarshal(map[string]any{"actions": actions}), nil)
	return &st, nil
}

// ---------------- 对象管理动作 ----------------

func pstr(p map[string]any, k string) string { return strings.TrimSpace(esapi.Str(p[k])) }

// pjson 取 JSON 参数：可以是 JSON 文本，也可以是已经解析好的对象或数组。
func pjson(p map[string]any, k string) (json.RawMessage, error) {
	v, ok := p[k]
	if !ok || v == nil {
		return nil, nil
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		if !json.Valid([]byte(s)) {
			return nil, fmt.Errorf("%s 不是合法的 JSON", k)
		}
		return esapi.Compact([]byte(s))
	}
	return esapi.Marshal(v)
}

// objKind 对象树上的对象是什么：index | alias | datastream（模板按前缀判断）。
func (c *Conn) objKind(ctx context.Context, name string) (string, error) {
	r, err := c.resolve(ctx, name, "all")
	if err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return "", driver.ErrNotFound
		}
		return "", err
	}
	for _, x := range r.Indices {
		if x.Name == name {
			return "index", nil
		}
	}
	for _, x := range r.DataStreams {
		if x.Name == name {
			return "datastream", nil
		}
	}
	for _, x := range r.Aliases {
		if x.Name == name {
			return "alias", nil
		}
	}
	return "", driver.ErrNotFound
}

// docCount 目标的文档数（预览里的影响数量）。
func (c *Conn) docCount(ctx context.Context, target string) *int64 {
	var out struct {
		Count json.Number `json:"count"`
	}
	if err := c.callPath(ctx, http.MethodGet, []string{target, "_count"}, nil, nil, &out); err != nil {
		return nil
	}
	n, err := out.Count.Int64()
	if err != nil {
		return nil
	}
	return &n
}

// PlanAction 实现 driver.ObjectAdmin（docs/drivers/elasticsearch.md §8.2）。
func (c *Conn) PlanAction(ctx context.Context, req driver.ActionRequest) (*driver.Plan, error) {
	table := unescapeName(strings.TrimSpace(req.Table))
	p := req.Params
	if p == nil {
		p = map[string]any{}
	}
	switch req.Action {
	case driver.ActNewIndex:
		body, err := pjson(p, "body")
		if err != nil {
			return nil, err
		}
		spec := designSpec{Name: pstr(p, "name")}
		if body != nil {
			if esapi.Kind(body) != "object" {
				return nil, errors.New("定义必须是 JSON 对象：{settings, mappings, aliases}")
			}
			var parts map[string]json.RawMessage
			_ = json.Unmarshal(body, &parts)
			for k := range parts {
				if k != "settings" && k != "mappings" && k != "aliases" {
					return nil, fmt.Errorf("定义里只能有 settings、mappings、aliases，不认识 %s", k)
				}
			}
			spec.Settings, spec.Mappings, spec.Aliases = parts["settings"], parts["mappings"], parts["aliases"]
		}
		return c.planCreateIndex(spec)
	case driver.ActDrop:
		return c.planDrop(ctx, table)
	case driver.ActTruncate:
		if _, err := dataTarget(table); err != nil {
			return nil, err
		}
		if _, err := c.objKind(ctx, table); err != nil {
			return nil, err
		}
		plan := &driver.Plan{Atomic: true, Count: c.docCount(ctx, table), Warnings: []string{"删除全部文档，不可撤销"}}
		plan.Steps = []driver.PlanStep{c.step(http.MethodPost, []string{table, "_delete_by_query"}, url.Values{"conflicts": {"proceed"}, "refresh": {"true"}},
			[]byte(`{"query":{"match_all":{}}}`), nil)}
		return plan, nil
	case "es_open", "es_close", "es_refresh", "es_flush", "es_clear_cache", "es_forcemerge", "es_rollover":
		if _, err := dataTarget(table); err != nil {
			return nil, err
		}
		api := map[string][]string{"es_open": {"_open"}, "es_close": {"_close"}, "es_refresh": {"_refresh"}, "es_flush": {"_flush"},
			"es_clear_cache": {"_cache", "clear"}, "es_forcemerge": {"_forcemerge"}, "es_rollover": {"_rollover"}}[req.Action]
		q := url.Values{}
		plan := &driver.Plan{Atomic: true}
		switch req.Action {
		case "es_forcemerge":
			if n := pstr(p, "max_num_segments"); n != "" {
				if v, err := strconv.Atoi(n); err != nil || v <= 0 {
					return nil, errors.New("max_num_segments 必须是正整数")
				}
				q.Set("max_num_segments", n)
			}
			plan.Warnings = []string{"强制合并会占用较多磁盘与 CPU，大索引可能要很久"}
		case "es_close":
			plan.Warnings = []string{"关闭后索引不能读写，直到重新打开"}
		}
		plan.Steps = []driver.PlanStep{c.step(http.MethodPost, append([]string{table}, api...), q, nil, nil)}
		return plan, nil
	case "es_reindex":
		dest := pstr(p, "dest")
		if err := validIndexName(dest); err != nil {
			return nil, fmt.Errorf("目标索引：%w", err)
		}
		if _, err := dataTarget(table); err != nil {
			return nil, err
		}
		src := map[string]any{"index": table}
		if q, err := pjson(p, "query"); err != nil {
			return nil, err
		} else if q != nil {
			if esapi.Kind(q) != "object" {
				return nil, errors.New("查询条件必须是 JSON 对象")
			}
			if fs, _ := esapi.Object(q); len(fs) == 1 && fs[0].Key == "query" {
				q = fs[0].Value
			}
			src["query"] = q
		}
		dst := map[string]any{"index": dest}
		switch op := pstr(p, "op_type"); op {
		case "", "index":
		case "create":
			dst["op_type"] = "create"
		default:
			return nil, errors.New("op_type 只能是 index 或 create")
		}
		plan := &driver.Plan{Atomic: true, Count: c.docCount(ctx, table), Warnings: []string{"重建在服务器后台执行，进度在监控的「任务」里查看"}}
		plan.Steps = []driver.PlanStep{c.step(http.MethodPost, []string{"_reindex"}, url.Values{"wait_for_completion": {"false"}},
			esapi.MustMarshal(map[string]any{"source": src, "dest": dst}), func(resp []byte) {
				var v struct {
					Task string `json:"task"`
				}
				if json.Unmarshal(resp, &v) == nil && v.Task != "" {
					plan.Result = map[string]any{"task": v.Task}
				}
			})}
		return plan, nil
	case "es_add_alias", "es_remove_alias":
		name := pstr(p, "name")
		if name == "" {
			return nil, errors.New("请填写别名")
		}
		if _, err := dataTarget(table); err != nil {
			return nil, err
		}
		var action map[string]any
		if req.Action == "es_add_alias" {
			add := map[string]any{"index": table, "alias": name}
			body, err := pjson(p, "body")
			if err != nil {
				return nil, err
			}
			if body != nil {
				var d map[string]json.RawMessage
				if json.Unmarshal(body, &d) != nil {
					return nil, errors.New("别名定义必须是 JSON 对象")
				}
				for k, v := range d {
					switch k {
					case "filter", "routing", "index_routing", "search_routing", "is_write_index", "is_hidden":
						add[k] = v
					default:
						return nil, fmt.Errorf("别名定义里不认识 %s", k)
					}
				}
			}
			action = map[string]any{"add": add}
		} else {
			action = map[string]any{"remove": map[string]any{"index": table, "alias": name}}
		}
		return &driver.Plan{Atomic: true, Steps: []driver.PlanStep{c.step(http.MethodPost, []string{"_aliases"}, nil,
			esapi.MustMarshal(map[string]any{"actions": []any{action}}), nil)}}, nil
	}
	return nil, driver.ErrUnsupported
}

func (c *Conn) planDrop(ctx context.Context, table string) (*driver.Plan, error) {
	if kind, name, ok := templateRef(table); ok {
		if _, err := c.templateDef(ctx, kind, name); err != nil {
			if errors.Is(err, driver.ErrNotFound) || esapi.IsStatus(err, http.StatusNotFound) {
				return nil, driver.ErrNotFound
			}
			return nil, err
		}
		return &driver.Plan{Atomic: true, Warnings: []string{"删除模板不影响已经建好的索引"},
			Steps: []driver.PlanStep{c.step(http.MethodDelete, []string{templateAPI(kind), name}, nil, nil, nil)}}, nil
	}
	if table == "" || strings.ContainsAny(table, "*,") || table == "_all" {
		return nil, errors.New("只能删除一个具体的对象")
	}
	kind, err := c.objKind(ctx, table)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "index":
		return &driver.Plan{Atomic: true, Count: c.docCount(ctx, table), Warnings: []string{"删除索引会删除其中全部文档，不可撤销"},
			Steps: []driver.PlanStep{c.step(http.MethodDelete, []string{table}, nil, nil, nil)}}, nil
	case "datastream":
		return &driver.Plan{Atomic: true, Count: c.docCount(ctx, table), Warnings: []string{"删除数据流会删除它的全部后备索引与文档，不可撤销"},
			Steps: []driver.PlanStep{c.step(http.MethodDelete, []string{"_data_stream", table}, nil, nil, nil)}}, nil
	}
	m, err := c.aliasMap(ctx, table)
	if err != nil {
		return nil, err
	}
	var actions []any
	for _, d := range m[table] {
		actions = append(actions, map[string]any{"remove": map[string]any{"index": d.Index, "alias": table}})
	}
	if len(actions) == 0 {
		return nil, driver.ErrNotFound
	}
	n := int64(len(actions))
	return &driver.Plan{Atomic: true, Count: &n, Warnings: []string{"只去掉别名，索引与文档不受影响"},
		Steps: []driver.PlanStep{c.step(http.MethodPost, []string{"_aliases"}, nil, esapi.MustMarshal(map[string]any{"actions": actions}), nil)}}, nil
}

var (
	_ driver.Designer    = (*Conn)(nil)
	_ driver.ObjectAdmin = (*Conn)(nil)
)
