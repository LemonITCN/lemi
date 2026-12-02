package lang

import (
	"strings"
)

// JSON（以及 ES 请求体）的词法与美化。宽松：允许 // 与 /* */ 注释、Kibana 的 """三引号字符串"""（着色时）。

type jxKind byte

const (
	jxWS jxKind = iota
	jxComment
	jxString
	jxNumber
	jxKeyword // true false null
	jxPunct   // { } [ ] , :
	jxOther
)

type jxTok struct {
	k    jxKind
	s, e int
}

// lexJSONish 切 [from, to) 范围内的记号。
func lexJSONish(src string, from, to int) []jxTok {
	var out []jxTok
	i := from
	for i < to {
		c := src[i]
		s := i
		switch {
		case isSpaceByte(c):
			for i < to && isSpaceByte(src[i]) {
				i++
			}
			out = append(out, jxTok{jxWS, s, i})
		case c == '/' && i+1 < to && src[i+1] == '/', c == '#':
			for i < to && src[i] != '\n' {
				i++
			}
			out = append(out, jxTok{jxComment, s, i})
		case c == '/' && i+1 < to && src[i+1] == '*':
			j := strings.Index(src[i+2:to], "*/")
			if j < 0 {
				i = to
			} else {
				i = i + 2 + j + 2
			}
			out = append(out, jxTok{jxComment, s, i})
		case c == '"':
			if strings.HasPrefix(src[i:to], `"""`) {
				j := strings.Index(src[i+3:to], `"""`)
				if j < 0 {
					i = to
				} else {
					i = i + 3 + j + 3
				}
				out = append(out, jxTok{jxString, s, i})
				continue
			}
			i++
			for i < to && src[i] != '"' && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i < to && src[i] == '"' {
				i++
			}
			if i > to {
				i = to
			}
			out = append(out, jxTok{jxString, s, i})
		case c == '-' || isDigit(c):
			i++
			for i < to && (isDigit(src[i]) || src[i] == '.' || src[i] == 'e' || src[i] == 'E' || src[i] == '+' || src[i] == '-') {
				i++
			}
			out = append(out, jxTok{jxNumber, s, i})
		case strings.IndexByte("{}[],:", c) >= 0:
			i++
			out = append(out, jxTok{jxPunct, s, i})
		case isLetter(c) || c == '_' || c == '$':
			for i < to && isWordByte(src[i]) {
				i++
			}
			w := src[s:i]
			if w == "true" || w == "false" || w == "null" {
				out = append(out, jxTok{jxKeyword, s, i})
			} else {
				out = append(out, jxTok{jxOther, s, i})
			}
		default:
			i++
			for i < to && src[i]&0xC0 == 0x80 {
				i++
			}
			out = append(out, jxTok{jxOther, s, i})
		}
	}
	return out
}

// jsonHighlight 着色 [from, to)：后面跟冒号的字符串是字段名。
func jsonHighlight(src string, from, to int) []rtok {
	toks := lexJSONish(src, from, to)
	out := make([]rtok, 0, len(toks))
	for i, t := range toks {
		var typ string
		switch t.k {
		case jxWS:
			continue
		case jxComment:
			typ = TComment
		case jxString:
			typ = TString
			for j := i + 1; j < len(toks); j++ {
				if toks[j].k == jxWS || toks[j].k == jxComment {
					continue
				}
				if toks[j].k == jxPunct && src[toks[j].s] == ':' {
					typ = TField
				}
				break
			}
		case jxNumber:
			typ = TNumber
		case jxKeyword:
			typ = TKeyword
		case jxPunct:
			typ = TPunct
		default:
			typ = TIdent
		}
		out = append(out, rtok{t.s, t.e, typ})
	}
	return out
}

// jsonSpans：json 语言整段是一条。
func jsonSpans(src string) []span {
	s, e := 0, len(src)
	for s < e && isSpaceByte(src[s]) {
		s++
	}
	for e > s && isSpaceByte(src[e-1]) {
		e--
	}
	if s == e {
		return nil
	}
	return []span{{s, e}}
}

// jval 是解析出的 JSON 值（标量保留原文）。
type jval struct {
	kind  byte // 'o' 对象 'a' 数组 's' 标量
	text  string
	keys  []string
	items []*jval
}

type jparser struct {
	src  string
	toks []jxTok
	i    int
}

func (p *jparser) next() (jxTok, bool) {
	for p.i < len(p.toks) && p.toks[p.i].k == jxWS {
		p.i++
	}
	if p.i >= len(p.toks) {
		return jxTok{}, false
	}
	return p.toks[p.i], true
}

func (p *jparser) value(depth int) (*jval, bool) {
	if depth > 200 {
		return nil, false
	}
	t, ok := p.next()
	if !ok {
		return nil, false
	}
	s := p.src[t.s:t.e]
	switch t.k {
	case jxString:
		if strings.HasPrefix(s, `"""`) || len(s) < 2 || s[len(s)-1] != '"' {
			return nil, false
		}
		p.i++
		return &jval{kind: 's', text: s}, true
	case jxNumber, jxKeyword:
		p.i++
		return &jval{kind: 's', text: s}, true
	case jxPunct:
		switch s {
		case "{":
			p.i++
			v := &jval{kind: 'o'}
			if t2, ok := p.next(); ok && p.src[t2.s:t2.e] == "}" {
				p.i++
				return v, true
			}
			for {
				kt, ok := p.next()
				if !ok || kt.k != jxString {
					return nil, false
				}
				ks := p.src[kt.s:kt.e]
				if strings.HasPrefix(ks, `"""`) || len(ks) < 2 || ks[len(ks)-1] != '"' {
					return nil, false
				}
				p.i++
				ct, ok := p.next()
				if !ok || p.src[ct.s:ct.e] != ":" {
					return nil, false
				}
				p.i++
				item, ok := p.value(depth + 1)
				if !ok {
					return nil, false
				}
				v.keys = append(v.keys, ks)
				v.items = append(v.items, item)
				st, ok := p.next()
				if !ok {
					return nil, false
				}
				p.i++
				switch p.src[st.s:st.e] {
				case ",":
					continue
				case "}":
					return v, true
				}
				return nil, false
			}
		case "[":
			p.i++
			v := &jval{kind: 'a'}
			if t2, ok := p.next(); ok && p.src[t2.s:t2.e] == "]" {
				p.i++
				return v, true
			}
			for {
				item, ok := p.value(depth + 1)
				if !ok {
					return nil, false
				}
				v.items = append(v.items, item)
				st, ok := p.next()
				if !ok {
					return nil, false
				}
				p.i++
				switch p.src[st.s:st.e] {
				case ",":
					continue
				case "]":
					return v, true
				}
				return nil, false
			}
		}
	}
	return nil, false
}

// parseJSONValues 解析一段文本里的一个或多个 JSON 值（NDJSON）。有注释或语法不对时返回 false。
func parseJSONValues(src string) ([]*jval, bool) {
	toks := lexJSONish(src, 0, len(src))
	for _, t := range toks {
		if t.k == jxComment || t.k == jxOther {
			return nil, false
		}
	}
	p := &jparser{src: src, toks: toks}
	var out []*jval
	for {
		if _, ok := p.next(); !ok {
			break
		}
		v, ok := p.value(0)
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, len(out) > 0
}

// writeJSON 美化输出：对象总是展开（空对象除外），只含标量的数组放得下时排一行。
func writeJSON(b *strings.Builder, v *jval, ind, step int) {
	pad := strings.Repeat(" ", ind+step)
	switch v.kind {
	case 's':
		b.WriteString(v.text)
	case 'o':
		if len(v.items) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, it := range v.items {
			b.WriteString(pad)
			b.WriteString(v.keys[i])
			b.WriteString(": ")
			writeJSON(b, it, ind+step, step)
			if i < len(v.items)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat(" ", ind))
		b.WriteByte('}')
	case 'a':
		if len(v.items) == 0 {
			b.WriteString("[]")
			return
		}
		scalars := true
		w := ind + 2
		for _, it := range v.items {
			if it.kind != 's' {
				scalars = false
				break
			}
			w += dispWidth(it.text) + 2
		}
		if scalars && w <= fmtWidth {
			b.WriteByte('[')
			for i, it := range v.items {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(it.text)
			}
			b.WriteByte(']')
			return
		}
		b.WriteString("[\n")
		for i, it := range v.items {
			b.WriteString(pad)
			writeJSON(b, it, ind+step, step)
			if i < len(v.items)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat(" ", ind))
		b.WriteByte(']')
	}
}

// prettyJSON 美化一段只含一个 JSON 值的文本；不是合法 JSON（或含多个值）时返回 false。
func prettyJSON(src string, step int) (string, bool) {
	vals, ok := parseJSONValues(src)
	if !ok || len(vals) != 1 {
		return "", false
	}
	var b strings.Builder
	writeJSON(&b, vals[0], 0, step)
	return b.String(), true
}

func formatJSONText(src string, o FormatOptions) string {
	if out, ok := prettyJSON(src, o.Indent); ok {
		if strings.HasSuffix(src, "\n") {
			out += "\n"
		}
		return out
	}
	return src
}
