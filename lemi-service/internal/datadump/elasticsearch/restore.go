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
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
)

// 还原时的名称映射与预检（docs/drivers/elasticsearch.md §11.3）。
//
// 映射作用于索引的命名空间：键是备份里的索引、数据流或别名的名称，值是还原到的名称（三者在 ES 里共用一个命名空间，
// 名称不会重复，所以不用带类型）。模板按原名还原，不能改名；模板里写明的索引名随映射改写（见 import.go 的 prepare）。

// 对象类型。
const (
	KindIndex             = "index"
	KindDataStream        = "data_stream"
	KindAlias             = "alias"
	KindComponentTemplate = "component_template"
	KindIndexTemplate     = "index_template"
	KindLegacyTemplate    = "template"
)

// templateKinds 模板类型，按还原的顺序。
var templateKinds = []string{KindComponentTemplate, KindIndexTemplate, KindLegacyTemplate}

// manifestDB 备份清单里存放这类对象的「库」：索引在 _ 里，其他类型各一个库 _<类型>（与 ES 的接口路径一致）。
func manifestDB(kind string) string {
	if kind == KindIndex {
		return DB
	}
	return "_" + kind
}

// Key 预检条目里对象的写法：索引、数据流、别名直接写名称；模板写 _<类型>/<名称>（索引名不能以 _ 开头，不会混淆）。
func Key(kind, name string) string {
	switch kind {
	case KindComponentTemplate, KindIndexTemplate, KindLegacyTemplate:
		return "_" + kind + "/" + name
	}
	return name
}

// object 是备份里的一个对象。
type object struct {
	kind string
	name string
}

// objectSet 是备份里的全部对象：顺序为索引、数据流、别名、组件模板、索引模板、旧版模板。
type objectSet struct {
	list []object
	// kinds 索引命名空间里的名称 → 类型（同名只记第一个）。
	kinds map[string]string
}

func (s *objectSet) add(kind string, names ...string) {
	if s.kinds == nil {
		s.kinds = map[string]string{}
	}
	for _, n := range names {
		switch kind {
		case KindIndex, KindDataStream, KindAlias:
			if _, dup := s.kinds[n]; dup {
				continue
			}
			s.kinds[n] = kind
		}
		s.list = append(s.list, object{kind, n})
	}
}

// objectsOfManifest 备份清单里的对象。早期的清单只有库 _（索引与数据流混在一起，都当索引）。
func objectsOfManifest(man *backup.BackupManifest) *objectSet {
	byDB := map[string][]string{}
	for _, d := range man.Databases {
		for _, t := range d.Tables {
			byDB[d.Name] = append(byDB[d.Name], t.Name)
		}
	}
	s := &objectSet{}
	for _, k := range append([]string{KindIndex, KindDataStream, KindAlias}, templateKinds...) {
		s.add(k, byDB[manifestDB(k)]...)
	}
	return s
}

// objectsOfHeader 包头里的对象（导入时对照检查映射）。
func objectsOfHeader(h *Header) *objectSet {
	s := &objectSet{}
	s.add(KindIndex, h.Indices...)
	s.add(KindDataStream, h.DataStreams...)
	s.add(KindAlias, h.Aliases...)
	s.add(KindComponentTemplate, h.Templates.Component...)
	s.add(KindIndexTemplate, h.Templates.Index...)
	s.add(KindLegacyTemplate, h.Templates.Legacy...)
	return s
}

// manifestOf 备份清单：库 _ 是索引（文档数 + 内容哈希，还原校验按它比对），_data_stream 是数据流（同样带哈希）；
// _alias、_component_template、_index_template、_template 只列名称（预检与还原向导用）。
func manifestOf(res *ExportResult) []sqldump.DBManifest {
	tables := func(cs []Counted) []sqldump.TableManifest {
		var out []sqldump.TableManifest
		for _, c := range cs {
			out = append(out, sqldump.TableManifest{Name: c.Name, Rows: c.Docs, Hash: c.Hash})
		}
		return out
	}
	names := func(ns []string) []sqldump.TableManifest {
		var out []sqldump.TableManifest
		for _, n := range ns {
			out = append(out, sqldump.TableManifest{Name: n})
		}
		return out
	}
	dbs := []sqldump.DBManifest{{Name: DB, Tables: tables(res.Summary.Indices)}}
	for _, x := range []struct {
		kind string
		ts   []sqldump.TableManifest
	}{
		{KindDataStream, tables(res.Summary.DataStreams)},
		{KindAlias, names(res.Aliases)},
		{KindComponentTemplate, names(res.Header.Templates.Component)},
		{KindIndexTemplate, names(res.Header.Templates.Index)},
		{KindLegacyTemplate, names(res.Header.Templates.Legacy)},
	} {
		if len(x.ts) > 0 {
			dbs = append(dbs, sqldump.DBManifest{Name: manifestDB(x.kind), Tables: x.ts})
		}
	}
	return dbs
}

// CheckName 检查还原到的名称（ES 的规则：不能以 _ - + 开头，不能包含 \ / * ? " < > | 空格 , # : 与控制字符，
// 不超过 255 字节，不能是 . 或 ..；索引与数据流名只能小写，数据流名不能以 .ds- 开头；别名可以有大写）。
func CheckName(kind, n string) error {
	switch {
	case n == "":
		return errors.New("名称不能为空")
	case n == "." || n == "..":
		return errors.New("名称不能是 . 或 ..")
	case strings.HasPrefix(n, "_") || strings.HasPrefix(n, "-") || strings.HasPrefix(n, "+"):
		return errors.New("名称不能以 _、-、+ 开头")
	case strings.ContainsAny(n, "\\/*?\"<>| ,#:"):
		return errors.New(`名称不能包含 \ / * ? " < > | 空格 , # :`)
	case len(n) > 255:
		return errors.New("名称不能超过 255 字节")
	case kind != KindAlias && n != strings.ToLower(n):
		return errors.New("索引与数据流名只能用小写字母")
	case kind == KindDataStream && strings.HasPrefix(n, ".ds-"):
		return errors.New("数据流名不能以 .ds- 开头")
	}
	for _, c := range n {
		if c < 0x20 || c == 0x7f {
			return errors.New("名称不能包含控制字符")
		}
	}
	return nil
}

// mapping 是 Kit.Mapping：规范化名称映射。只留下真正改名的项（值去掉首尾空白，空值或与原名相同的不写进结果），
// 逐个检查目标名的写法与是否重复；这里看不到备份里有哪些对象，对照检查在预检与还原时做（objectSet.resolve）。
func mapping(dbs []string, in map[string]string) (map[string]string, error) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]string{}
	owner := map[string]string{}
	for _, k := range keys {
		v := strings.TrimSpace(in[k])
		if v == "" || v == k {
			continue
		}
		if k == DB {
			return nil, apperr.Bad("Elasticsearch 按索引、数据流与别名改名，不能给整个集群改名")
		}
		if strings.HasPrefix(k, "_") {
			return nil, apperr.Bad("模板按原名还原，不能改名：%s", k)
		}
		// 这里不知道是哪类对象，先按最宽的规则（别名可以有大写），按类型的检查在 resolve 里
		if err := CheckName(KindAlias, v); err != nil {
			return nil, apperr.Bad("「%s」还原到的名称「%s」不对：%s", k, v, err.Error())
		}
		if o, dup := owner[v]; dup {
			return nil, apperr.Bad("「%s」和「%s」不能还原成同一个名称「%s」", o, k, v)
		}
		owner[v] = k
		out[k] = v
	}
	return out, nil
}

// resolve 对照备份里的对象检查映射，返回索引命名空间里每个对象的目标名：目标名按类型检查写法；改名后（包括没改名的对象）
// 不能有两个对象落到同一个名称上；strict 时键必须是备份里的索引、数据流或别名（按备份清单检查时；导入时包头里的别名
// 取自列出索引时的结果，个别别名可能只出现在索引定义里，所以不按包头拒绝）。
func (s *objectSet) resolve(m map[string]string, strict bool) (map[string]string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := s.kinds[k]; strict && !ok && strings.TrimSpace(m[k]) != k {
			return nil, apperr.Bad("备份里没有索引、数据流或别名「%s」", k)
		}
	}
	targets := map[string]string{}
	owner := map[string]string{}
	for _, o := range s.list {
		if s.kinds[o.name] != o.kind {
			continue // 模板，或同名的第二个对象
		}
		to := o.name
		if v := strings.TrimSpace(m[o.name]); v != "" {
			to = v
		}
		if to != o.name {
			if err := CheckName(o.kind, to); err != nil {
				return nil, apperr.Bad("「%s」还原到的名称「%s」不对：%s", o.name, to, err.Error())
			}
		}
		if prev, dup := owner[to]; dup {
			return nil, apperr.Bad("「%s」和「%s」不能还原成同一个名称「%s」", prev, o.name, to)
		}
		owner[to] = o.name
		targets[o.name] = to
	}
	return targets, nil
}

// manifestOfRun 读还原记录对应备份的清单。
func manifestOfRun(r *backup.Run) (*backup.BackupManifest, error) {
	var man backup.BackupManifest
	if err := json.Unmarshal([]byte(r.Manifest), &man); err != nil {
		return nil, errors.New("备份清单损坏")
	}
	return &man, nil
}

// precheck 每个备份里的对象一项：源名、目标名、目标上是否已有同名对象、已有的文档数（索引、数据流、别名下能查到的文档数）、
// 是否需要确认。目标上已有同名对象时要确认（输入目标连接名），确认后还原会覆盖：同名索引与数据流先删除再重建，
// 同名别名先从原来指向的索引上去掉，同名模板被替换。
func precheck(ctx context.Context, env *backup.RestoreEnv) ([]backup.PrecheckItem, error) {
	r, err := requester(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	man, err := manifestOfRun(env.Run)
	if err != nil {
		return nil, err
	}
	objs := objectsOfManifest(man)
	targets, err := objs.resolve(env.Mapping, true)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, o := range objs.list {
		if to, ok := targets[o.name]; ok && objs.kinds[o.name] == o.kind {
			names = append(names, to)
		}
	}
	found, err := lookup(ctx, r, names)
	if err != nil {
		return nil, err
	}
	var present []string
	for _, n := range names {
		if found[n] != "" {
			present = append(present, n)
		}
	}
	docs, err := countDocs(ctx, r, present)
	if err != nil {
		return nil, err
	}
	var tpls map[string]map[string]bool
	items := []backup.PrecheckItem{}
	for _, o := range objs.list {
		it := backup.PrecheckItem{Source: Key(o.kind, o.name), Target: Key(o.kind, o.name)}
		switch o.kind {
		case KindIndex, KindDataStream, KindAlias:
			if objs.kinds[o.name] != o.kind {
				continue
			}
			to := targets[o.name]
			it.Target = to
			it.Exists = found[to] != ""
			it.Tables = int(docs[to])
		default:
			if tpls == nil {
				if tpls, err = templateNames(ctx, r); err != nil {
					return nil, err
				}
			}
			it.Exists = tpls[o.kind][o.name]
		}
		if it.Exists {
			it.NeedConfirm = true
			it.ConfirmText = env.Conn.Name
		}
		items = append(items, it)
	}
	return items, nil
}

// pathBatches 把名称分成若干批放进 URL 路径：每批最多 50 个、编码后不超过约 2000 字节（ES 默认请求行上限 4 KB）。
func pathBatches(names []string) [][]string {
	var out [][]string
	var cur []string
	size := 0
	for _, n := range names {
		l := len(url.PathEscape(n)) + 1
		if len(cur) > 0 && (len(cur) >= 50 || size+l > 2000) {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, n)
		size += l
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// lookup 目标上这些名称各是什么（索引、数据流或别名；没有的不在结果里）。一次查一批（路径长度有限），
// 带 ignore_unavailable：不存在的名称不会让整批报 404。
func lookup(ctx context.Context, r esapi.Requester, names []string) (map[string]string, error) {
	out := map[string]string{}
	for _, batch := range pathBatches(names) {
		var res struct {
			Indices []struct {
				Name string `json:"name"`
			} `json:"indices"`
			Aliases []struct {
				Name string `json:"name"`
			} `json:"aliases"`
			DataStreams []struct {
				Name string `json:"name"`
			} `json:"data_streams"`
		}
		err := esapi.Call(ctx, r, http.MethodGet, []string{"_resolve", "index", esapi.Join(batch)},
			esapi.Q("expand_wildcards", "all", "ignore_unavailable", "true"), nil, &res)
		if err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
			return nil, err
		}
		want := map[string]bool{}
		for _, n := range batch {
			want[n] = true
		}
		set := func(n, kind string) {
			if want[n] && out[n] == "" {
				out[n] = kind
			}
		}
		for _, x := range res.DataStreams {
			set(x.Name, KindDataStream)
		}
		for _, x := range res.Indices {
			set(x.Name, KindIndex)
		}
		for _, x := range res.Aliases {
			set(x.Name, KindAlias)
		}
	}
	return out, nil
}

// countDocs 这些名称下的文档数（_msearch 每个名称一个 size=0 的查询，track_total_hits 取准确值；嵌套文档不算）。
// 关闭的索引查不到，按 0 算。
func countDocs(ctx context.Context, r esapi.Requester, names []string) (map[string]int64, error) {
	out := map[string]int64{}
	for i := 0; i < len(names); i += 100 {
		batch := names[i:min(i+100, len(names))]
		var body bytes.Buffer
		for _, n := range batch {
			h, _ := esapi.Marshal(map[string]any{"index": n, "ignore_unavailable": true})
			body.Write(h)
			body.WriteString("\n{\"size\":0,\"track_total_hits\":true,\"query\":{\"match_all\":{}}}\n")
		}
		resp, err := r.ESRequest(ctx, &esapi.Request{Method: http.MethodPost, Path: []string{"_msearch"}, Body: body.Bytes(), NDJSON: true})
		if err != nil {
			return nil, err
		}
		if !resp.OK() {
			return nil, fmt.Errorf("统计目标上的文档数失败：%w", esapi.ParseError(resp.Status, resp.Body))
		}
		var res struct {
			Responses []struct {
				Hits struct {
					Total json.RawMessage `json:"total"`
				} `json:"hits"`
			} `json:"responses"`
		}
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			return nil, err
		}
		for j, x := range res.Responses {
			if j < len(batch) {
				out[batch[j]] = totalOf(x.Hits.Total)
			}
		}
	}
	return out, nil
}

// totalOf hits.total：ES 7 起是 {value, relation}，老写法是数字。
func totalOf(raw json.RawMessage) int64 {
	var o struct {
		Value int64 `json:"value"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Value
	}
	var n int64
	_ = json.Unmarshal(raw, &n)
	return n
}

// templateNames 目标上已有的模板名（按类型）。
func templateNames(ctx context.Context, r esapi.Requester) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{KindComponentTemplate: {}, KindIndexTemplate: {}, KindLegacyTemplate: {}}
	var ct struct {
		ComponentTemplates []struct {
			Name string `json:"name"`
		} `json:"component_templates"`
		IndexTemplates []struct {
			Name string `json:"name"`
		} `json:"index_templates"`
	}
	for _, api := range []string{"_component_template", "_index_template"} {
		err := esapi.Call(ctx, r, http.MethodGet, []string{api}, esapi.Q("filter_path", "*.name"), nil, &ct)
		if err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
			return nil, fmt.Errorf("读取目标上的模板失败：%w", err)
		}
	}
	for _, x := range ct.ComponentTemplates {
		out[KindComponentTemplate][x.Name] = true
	}
	for _, x := range ct.IndexTemplates {
		out[KindIndexTemplate][x.Name] = true
	}
	// 旧版模板接口已废弃（以后的版本可能没有），读不到就当没有
	var legacy map[string]json.RawMessage
	err := esapi.Call(ctx, r, http.MethodGet, []string{"_template"}, esapi.Q("filter_path", "*.index_patterns"), nil, &legacy)
	if err != nil && !esapi.IsStatus(err, http.StatusNotFound) && !esapi.IsStatus(err, http.StatusBadRequest) && !esapi.IsStatus(err, http.StatusMethodNotAllowed) {
		return nil, fmt.Errorf("读取目标上的旧版模板失败：%w", err)
	}
	for n := range legacy {
		out[KindLegacyTemplate][n] = true
	}
	return out, nil
}
