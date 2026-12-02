package lang

import (
	"sort"
	"strings"
)

// cand 是补全候选：group 越小越靠前（同一匹配程度下），order 是组内的原始顺序。
type cand struct {
	label, kind, detail, insert string
	group                       int
}

// compResult 是各语言补全的中间结果（字节偏移）。prefix 是用来过滤的已输入文本。
type compResult struct {
	from, to int
	prefix   string
	items    []cand
}

func (r *compResult) add(label, kind, detail, insert string, group int) {
	if insert == "" {
		insert = label
	}
	r.items = append(r.items, cand{label: label, kind: kind, detail: detail, insert: insert, group: group})
}

// finish 过滤（前缀匹配优先、再子串匹配，大小写不敏感）、去重、排序，换算成 UTF-16。
func (r compResult) finish(text string) Completion {
	if r.from < 0 {
		r.from = 0
	}
	if r.to < r.from {
		r.to = r.from
	}
	if r.to > len(text) {
		r.to = len(text)
	}
	if r.from > r.to {
		r.from = r.to
	}
	cv := newU16(text)
	out := Completion{From: cv.at(r.from), To: cv.at(r.to), Items: []Item{}}
	p := strings.ToLower(r.prefix)
	type scored struct {
		c      cand
		score  int
		exactC bool // 大小写也吻合的前缀
		idx    int
	}
	var list []scored
	seen := map[string]bool{}
	for i, c := range r.items {
		key := c.kind + "\x00" + c.label
		if seen[key] {
			continue
		}
		l := strings.ToLower(c.label)
		score := 0
		switch {
		case p == "":
			score = 1
		case l == p:
			score = 0
		case strings.HasPrefix(l, p):
			score = 1
		case strings.Contains(l, p):
			score = 2
		default:
			continue
		}
		seen[key] = true
		list = append(list, scored{c, score, r.prefix != "" && strings.HasPrefix(c.label, r.prefix), i})
	}
	// 排序：匹配程度（完全相同 > 前缀 > 子串）→ 类别组（别名、列、表、函数、关键字等，各语言按上下文给）→
	// 大小写也吻合的优先 → Redis 命令按长短（输入 ge 时 GET 在 GEOADD 前面）→ 原有顺序
	// （表的列保持建表顺序，方法、端点、语句关键字保持按常用程度排好的顺序）
	lenKey := func(c cand) int {
		if c.kind == KCommand && p != "" {
			return len(c.label)
		}
		return 0
	}
	sort.SliceStable(list, func(a, b int) bool {
		x, y := list[a], list[b]
		if x.score != y.score {
			return x.score < y.score
		}
		if x.c.group != y.c.group {
			return x.c.group < y.c.group
		}
		if x.exactC != y.exactC {
			return x.exactC
		}
		if lx, ly := lenKey(x.c), lenKey(y.c); lx != ly {
			return lx < ly
		}
		return x.idx < y.idx
	})
	if len(list) > MaxItems {
		list = list[:MaxItems]
	}
	for i, s := range list {
		out.Items = append(out.Items, Item{Label: s.c.label, Kind: s.c.kind, Detail: s.c.detail, Insert: s.c.insert, Sort: i})
	}
	return out
}

// schemaMap 取 schema 里的「名字 → 字段列表」映射（任一键存在即用），类型不对当空。
func schemaMap(schema map[string]any, keys ...string) map[string][]string {
	out := map[string][]string{}
	for _, k := range keys {
		m, ok := schema[k].(map[string]any)
		if !ok {
			continue
		}
		for name, v := range m {
			cols := []string{}
			switch x := v.(type) {
			case []any:
				for _, e := range x {
					if s, ok := e.(string); ok {
						cols = append(cols, s)
					}
				}
			case []string:
				cols = append(cols, x...)
			}
			out[name] = cols
		}
	}
	return out
}

// schemaList 取 schema 里的字符串数组。
func schemaList(schema map[string]any, key string) []string {
	var out []string
	switch x := schema[key].(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// lookupFold 不分大小写查找名字（精确匹配优先）。
func lookupFold(m map[string][]string, name string) ([]string, string, bool) {
	if v, ok := m[name]; ok {
		return v, name, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, k, true
		}
	}
	return nil, "", false
}

func isWordByte(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_' || c == '$' || c >= 0x80
}
