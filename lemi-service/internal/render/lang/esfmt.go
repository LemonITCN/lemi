package lang

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Elasticsearch 的格式化与网页版 lemi-console/src/drivers/elasticsearch/devtools.ts 的 formatES 逐条一致：
// 只替换请求本身，请求之间的注释与空行不动；请求行原样（方法名不改大小写、路径不动）；
// 请求体缩进（缺省 2 格，与 JSON.stringify(v, null, 2) 同一风格，字符串与数字保留原文），
// NDJSON 接口（路径里有 _bulk 或 _msearch）每个 JSON 压成一行；请求体有注释、三引号、不是合法 JSON
// 或（非 NDJSON 时）不止一个值时原样；换行风格（CRLF / LF）跟着原文。

var esLeadRe = regexp.MustCompile(`(?i)^(GET|POST|PUT|DELETE|HEAD|PATCH)(\s|$)`)
var esReqLineRe = regexp.MustCompile(`(?i)^(GET|POST|PUT|DELETE|HEAD|PATCH)(?:\s+(\S+))?`)

func esIsCommentLine(t string) bool { return strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") }

type esRange struct{ start, end int }

// esSplitWeb 同网页版 splitES：三引号里的行属于当前请求；否则空行与注释行跳过，以方法开头的行开始新请求，
// 其他行属于当前请求（还没有请求时自己开始一条）。范围从请求行第一个非空白字符到最后一个属于它的行的最后一个非空白字符。
func esSplitWeb(src string) []esRange {
	var out []esRange
	var cur *esRange
	inTriple := false
	s := 0
	for {
		e := strings.IndexByte(src[s:], '\n')
		last := e < 0
		if last {
			e = len(src)
		} else {
			e += s
		}
		ce := e
		if e > s && src[e-1] == '\r' {
			ce = e - 1
		}
		text := src[s:ce]
		t := strings.TrimSpace(text)
		start := s + (len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace)))
		end := s + len(strings.TrimRightFunc(text, unicode.IsSpace))
		member := false
		switch {
		case inTriple:
			member = true
			if cur != nil && t != "" {
				cur.end = end
			}
		case t == "" || esIsCommentLine(t):
		case esLeadRe.MatchString(t):
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &esRange{start, end}
			member = true
		default:
			if cur != nil {
				cur.end = end
			} else {
				cur = &esRange{start, end}
			}
			member = true
		}
		if member && strings.Count(text, `"""`)%2 == 1 {
			inTriple = !inTriple
		}
		if last {
			break
		}
		s = e + 1
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

// esRequestSegments 解析请求行的路径各段（URL 解码，去掉空段）；第一行不是「方法 路径」时 ok 为假。
func esRequestSegments(text string) (segs []string, ok bool) {
	first := text
	if nl := strings.IndexByte(text, '\n'); nl >= 0 {
		first = text[:nl]
	}
	first = strings.TrimSpace(strings.TrimSuffix(first, "\r"))
	m := esReqLineRe.FindStringSubmatch(first)
	if m == nil {
		return nil, false
	}
	raw := m[2]
	if strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "//") {
		raw = ""
	}
	if q := strings.IndexByte(raw, '?'); q >= 0 {
		raw = raw[:q]
	}
	for _, p := range strings.Split(raw, "/") {
		if p == "" {
			continue
		}
		if d, err := url.PathUnescape(p); err == nil {
			p = d
		}
		segs = append(segs, p)
	}
	return segs, true
}

func esIsNdjson(segs []string) bool {
	for _, s := range segs {
		if s == "_bulk" || s == "_msearch" {
			return true
		}
	}
	return false
}

// esHasComment 请求体里在字符串外面有没有注释（# 、//、/* ）。
func esHasComment(body string) bool {
	inStr := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if inStr {
			if c == '\\' {
				i++
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
		case c == '#':
			return true
		case c == '/' && i+1 < len(body) && (body[i+1] == '/' || body[i+1] == '*'):
			return true
		}
	}
	return false
}

// ---------- 保留原文的 JSON：分词、解析、缩进（数字按原文，不丢大整数精度） ----------

type esTok struct {
	k byte // p 标点 / s 字符串 / l 字面量
	v string
}

var esLitRe = regexp.MustCompile(`^(?:-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null)`)

func esTokenize(src string) ([]esTok, bool) {
	var out []esTok
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case strings.IndexByte("{}[]:,", c) >= 0:
			out = append(out, esTok{'p', string(c)})
			i++
			continue
		case c == '"':
			j := i + 1
			for ; j < len(src); j++ {
				if src[j] == '\\' {
					j++
					continue
				}
				if src[j] == '"' {
					break
				}
				if src[j] == '\n' {
					return nil, false
				}
			}
			if j >= len(src) {
				return nil, false
			}
			out = append(out, esTok{'s', src[i : j+1]})
			i = j + 1
			continue
		}
		end := min(len(src), i+400)
		m := esLitRe.FindString(src[i:end])
		if m == "" {
			return nil, false
		}
		out = append(out, esTok{'l', m})
		i += len(m)
	}
	return out, true
}

type esNode struct {
	kind byte // o 对象 / a 数组 / l 字面量
	v    string
	keys []string
	vals []*esNode
}

// esParseValues 把一段文本解析成若干个 JSON 值；不是合法 JSON 时 ok 为假。
func esParseValues(src string) ([]*esNode, bool) {
	toks, ok := esTokenize(src)
	if !ok {
		return nil, false
	}
	i := 0
	isP := func(k int, v string) bool { return k < len(toks) && toks[k].k == 'p' && toks[k].v == v }
	var value func(depth int) *esNode
	value = func(depth int) *esNode {
		if i >= len(toks) || depth > 512 {
			return nil
		}
		tk := toks[i]
		if tk.k == 's' || tk.k == 'l' {
			i++
			return &esNode{kind: 'l', v: tk.v}
		}
		switch tk.v {
		case "{":
			i++
			n := &esNode{kind: 'o'}
			if isP(i, "}") {
				i++
				return n
			}
			for {
				if i >= len(toks) || toks[i].k != 's' {
					return nil
				}
				key := toks[i].v
				i++
				if !isP(i, ":") {
					return nil
				}
				i++
				v := value(depth + 1)
				if v == nil {
					return nil
				}
				n.keys = append(n.keys, key)
				n.vals = append(n.vals, v)
				if isP(i, ",") {
					i++
					continue
				}
				if isP(i, "}") {
					i++
					return n
				}
				return nil
			}
		case "[":
			i++
			n := &esNode{kind: 'a'}
			if isP(i, "]") {
				i++
				return n
			}
			for {
				v := value(depth + 1)
				if v == nil {
					return nil
				}
				n.vals = append(n.vals, v)
				if isP(i, ",") {
					i++
					continue
				}
				if isP(i, "]") {
					i++
					return n
				}
				return nil
			}
		}
		return nil
	}
	var out []*esNode
	for i < len(toks) {
		v := value(0)
		if v == nil {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

// esPretty 与 JSON.stringify(v, null, 2) 相同的缩进风格（缩进单位 unit）。
func esPretty(n *esNode, indent, unit string, b *strings.Builder) {
	switch n.kind {
	case 'l':
		b.WriteString(n.v)
	case 'a':
		if len(n.vals) == 0 {
			b.WriteString("[]")
			return
		}
		inner := indent + unit
		b.WriteString("[\n")
		for i, v := range n.vals {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner)
			esPretty(v, inner, unit, b)
		}
		b.WriteString("\n" + indent + "]")
	default:
		if len(n.vals) == 0 {
			b.WriteString("{}")
			return
		}
		inner := indent + unit
		b.WriteString("{\n")
		for i, v := range n.vals {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner + n.keys[i] + ": ")
			esPretty(v, inner, unit, b)
		}
		b.WriteString("\n" + indent + "}")
	}
}

// esCompact 紧凑形式（NDJSON 的一行）。
func esCompact(n *esNode, b *strings.Builder) {
	switch n.kind {
	case 'l':
		b.WriteString(n.v)
	case 'a':
		b.WriteByte('[')
		for i, v := range n.vals {
			if i > 0 {
				b.WriteByte(',')
			}
			esCompact(v, b)
		}
		b.WriteByte(']')
	default:
		b.WriteByte('{')
		for i, v := range n.vals {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(n.keys[i] + ":")
			esCompact(v, b)
		}
		b.WriteByte('}')
	}
}

// esFormatRequest 格式化一条请求（同网页版 formatRequest）。
func esFormatRequest(text, unit string) string {
	nl := strings.IndexByte(text, '\n')
	if nl < 0 {
		return text
	}
	segs, ok := esRequestSegments(text)
	if !ok {
		return text
	}
	head := strings.TrimSuffix(text[:nl], "\r")
	body := text[nl+1:]
	if strings.TrimSpace(body) == "" || strings.Contains(body, `"""`) || esHasComment(body) {
		return text
	}
	values, ok := esParseValues(body)
	if !ok || len(values) == 0 {
		return text
	}
	nd := esIsNdjson(segs)
	if !nd && len(values) != 1 {
		return text
	}
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := make([]string, len(values))
	for i, v := range values {
		var b strings.Builder
		if nd {
			esCompact(v, &b)
		} else {
			esPretty(v, "", unit, &b)
		}
		lines[i] = b.String()
	}
	return head + eol + strings.ReplaceAll(strings.Join(lines, "\n"), "\n", eol)
}

// formatES 格式化一段 Dev Tools 文本：逐条替换请求，请求之间的注释与空行不动。
func formatES(src string, o FormatOptions) string {
	n := o.Indent
	if n < 1 || n > 8 {
		n = 2
	}
	unit := strings.Repeat(" ", n)
	list := esSplitWeb(src)
	out := src
	for i := len(list) - 1; i >= 0; i-- {
		st := list[i]
		text := src[st.start:st.end]
		if f := esFormatRequest(text, unit); f != text {
			out = out[:st.start] + f + out[st.end:]
		}
	}
	return out
}
