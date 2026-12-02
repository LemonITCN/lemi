package lang

import "strings"

// 词的类别（着色与格式化共用的判断）。
type wclass uint8

const (
	wcIdent wclass = iota
	wcKeyword
	wcType
	wcFunction
)

var castFuncs = wordSet(`CAST CONVERT TRY_CAST SAFE_CAST`)

// classifyWords 给每个 kWord 记号判定类别（按下标对应 toks；非词记号的值无意义）。
// 规则：点号前后是标识符；PG 的 :: 后、CAST(… AS 后是类型；紧跟 ( 的已知函数是函数、表名位置（INTO t(…)）是标识符、
// 结构关键字（VALUES、IN、EXISTS…）仍是关键字、其他词后跟 ( 视为自定义函数；表名引导词后的非保留词是标识符；
// 其余按类型表、关键字表判断。
func classifyWords(src string, toks []stok, d dialect) []wclass {
	w := words(d)
	out := make([]wclass, len(toks))
	var castStack []bool // 每层括号是不是 CAST(…)
	// 大写缓冲：map 用 string(字节切片) 查找不分配内存
	var cur, prevw []byte
	prev := -1
	text := func(i int) string { return src[toks[i].s:toks[i].e] }
	isPunct := func(i int, p string) bool { return i >= 0 && toks[i].k == kPunct && text(i) == p }
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if !t.sig() {
			continue
		}
		next := -1
		for j := i + 1; j < len(toks); j++ {
			if toks[j].sig() {
				next = j
				break
			}
		}
		switch t.k {
		case kPunct:
			switch text(i) {
			case "(":
				castStack = append(castStack, castFuncs[string(prevw)])
			case ")":
				if len(castStack) > 0 {
					castStack = castStack[:len(castStack)-1]
				}
			}
		case kWord:
			cur = appendUpper(cur[:0], text(i))
			call := isPunct(next, "(")
			var c wclass
			switch {
			case isPunct(prev, "."):
				if call {
					c = wcFunction
				} else {
					c = wcIdent
				}
			case isPunct(next, "."):
				c = wcIdent
			case d == dPostgres && prev >= 0 && toks[prev].k == kOp && text(prev) == "::":
				c = wcType
			case string(prevw) == "AS" && len(castStack) > 0 && castStack[len(castStack)-1]:
				c = wcType
			case call:
				switch {
				case tableIntro[string(prevw)] && !w.reserved[string(cur)]:
					c = wcIdent
				case structuralKW[string(cur)]:
					c = wcKeyword
				case w.funcs[string(cur)].Name != "":
					c = wcFunction
				case w.types[string(cur)]:
					c = wcType
				case w.reserved[string(cur)]:
					c = wcKeyword
				default:
					c = wcFunction
				}
			case string(cur) == "IF" && next >= 0 && toks[next].k == kWord && (strings.EqualFold(text(next), "NOT") || strings.EqualFold(text(next), "EXISTS")):
				c = wcKeyword
			case tableIntro[string(prevw)] && !w.reserved[string(cur)]:
				c = wcIdent
			case w.types[string(cur)]:
				c = wcType
			case w.keywords[string(cur)]:
				c = wcKeyword
			default:
				c = wcIdent
			}
			out[i] = c
		}
		if t.k == kWord {
			prevw, cur = cur, prevw
		} else {
			prevw = prevw[:0]
		}
		prev = i
	}
	return out
}

// appendUpper 把 ASCII 字母转大写追加到 b（非 ASCII 原样）。
func appendUpper(b []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		b = append(b, c)
	}
	return b
}

// sqlHighlight 输出 SQL 的着色记号（字节偏移）。
func sqlHighlight(src string, d dialect) []rtok {
	toks := lexSQL(src, d)
	cls := classifyWords(src, toks, d)
	out := make([]rtok, 0, len(toks))
	for i, t := range toks {
		var typ string
		switch t.k {
		case kWS:
			continue
		case kWord:
			switch cls[i] {
			case wcKeyword:
				typ = TKeyword
			case wcType:
				typ = TType
			case wcFunction:
				typ = TFunction
			default:
				typ = TIdent
			}
		case kQIdent:
			typ = TQuoted
		case kString:
			typ = TString
		case kNumber:
			typ = TNumber
		case kLineComment, kBlockComment, kCondOpen, kCondClose:
			typ = TComment
		case kOp:
			typ = TOperator
		case kPunct, kDelim:
			typ = TPunct
		case kVar:
			typ = TVariable
		case kDirective:
			// DELIMITER $$：关键字 + 分隔符
			txt := src[t.s:t.e]
			kwEnd := t.s + len("delimiter")
			out = append(out, rtok{t.s, kwEnd, TKeyword})
			rest := strings.TrimLeft(txt[len("delimiter"):], " \t")
			rest = strings.TrimRight(rest, " \t")
			if rest != "" {
				rs := kwEnd + strings.Index(txt[len("delimiter"):], rest)
				out = append(out, rtok{rs, rs + len(rest), TPunct})
			}
			continue
		default:
			typ = TError
		}
		out = append(out, rtok{t.s, t.e, typ})
	}
	return out
}
