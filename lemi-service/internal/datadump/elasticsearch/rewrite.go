package elasticsearch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 还原改名时对模板的改写与数据流的模板检查（docs/drivers/elasticsearch.md §11.3）。

// simpleMatch ES 的 index_patterns 匹配（Regex.simpleMatch：只有 * 是通配符，匹配任意长度）。
func simpleMatch(pattern, s string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == s
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last) && len(s) >= len(last)
}

func matchesAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if simpleMatch(p, s) {
			return true
		}
	}
	return false
}

// patternsOf 模板定义里的 index_patterns（数组或单个字符串）。
func patternsOf(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}

// tplInfo 是组合式索引模板里决定匹配的部分。
type tplInfo struct {
	name       string
	patterns   []string
	priority   int64
	dataStream bool
}

func tplInfoOf(name string, body json.RawMessage) tplInfo {
	var v struct {
		IndexPatterns json.RawMessage `json:"index_patterns"`
		Priority      *int64          `json:"priority"`
		DataStream    json.RawMessage `json:"data_stream"`
	}
	_ = json.Unmarshal(body, &v)
	t := tplInfo{name: name, patterns: patternsOf(v.IndexPatterns)}
	if v.Priority != nil {
		t.priority = *v.Priority
	}
	t.dataStream = len(v.DataStream) > 0 && string(v.DataStream) != "null"
	return t
}

// rewritePatterns 改写模板的 index_patterns：不带通配符的项交给 rename（返回新名称）；extra 里的名称追加在后面（已有的不重复加）。
// 没有改动时原样返回 body。
func rewritePatterns(body json.RawMessage, rename func(string) string, extra []string) (json.RawMessage, []string, error) {
	fs, err := esapi.Object(body)
	if err != nil {
		return nil, nil, err
	}
	idx := -1
	var patterns []string
	for i, f := range fs {
		if f.Key == "index_patterns" {
			idx = i
			patterns = patternsOf(f.Value)
		}
	}
	if idx < 0 {
		return body, nil, nil
	}
	changed := false
	out := make([]string, 0, len(patterns)+len(extra))
	seen := map[string]bool{}
	for _, p := range patterns {
		np := p
		if !strings.Contains(p, "*") {
			np = rename(p)
		}
		if np != p {
			changed = true
		}
		if !seen[np] {
			seen[np] = true
			out = append(out, np)
		}
	}
	for _, x := range extra {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
			changed = true
		}
	}
	if !changed {
		return body, patterns, nil
	}
	v, err := esapi.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	fs[idx].Value = v
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := esapi.Marshal(f.Key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.Value)
	}
	b.WriteByte('}')
	return b.Bytes(), out, nil
}

// clusterIndexTemplates 目标上的组合式索引模板（只取决定匹配的字段）。
func (im *importer) clusterIndexTemplates() (map[string]tplInfo, error) {
	var out struct {
		IndexTemplates []struct {
			Name          string          `json:"name"`
			IndexTemplate json.RawMessage `json:"index_template"`
		} `json:"index_templates"`
	}
	q := esapi.Q("filter_path", "index_templates.name,index_templates.index_template.index_patterns,index_templates.index_template.priority,index_templates.index_template.data_stream")
	if err := im.call(http.MethodGet, []string{"_index_template"}, q, nil, &out); err != nil && !esapi.IsStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("读取目标上的索引模板失败：%w", err)
	}
	m := map[string]tplInfo{}
	for _, t := range out.IndexTemplates {
		m[t.Name] = tplInfoOf(t.Name, t.IndexTemplate)
	}
	return m, nil
}

// winner 按 ES 的规则选出匹配 name 的组合式模板：index_patterns 匹配的模板里 priority 最高的一个。
func winner(tpls map[string]tplInfo, name string) (tplInfo, bool) {
	var best tplInfo
	ok := false
	for _, t := range tpls {
		if matchesAny(t.patterns, name) && (!ok || t.priority > best.priority) {
			best, ok = t, true
		}
	}
	return best, ok
}
