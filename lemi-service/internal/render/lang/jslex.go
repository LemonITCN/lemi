package lang

import "strings"

// Mongo shell（JavaScript 风格表达式）的词法。

type jkind uint8

const (
	jWS jkind = iota
	jLineComment
	jBlockComment
	jIdent
	jString
	jTemplate
	jRegex
	jNumber
	jPunct // { } [ ] ( ) , ; : . ?.
	jOp
	jError
)

type jtok struct {
	k    jkind
	s, e int
}

func (t jtok) sig() bool { return t.k != jWS && t.k != jLineComment && t.k != jBlockComment }

var jsRegexAfterKW = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true,
	"delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true}

var jsOps = []string{">>>=", "===", "!==", "**=", "<<=", ">>=", ">>>", "...", "&&=", "||=", "??=", "==", "!=", "<=", ">=",
	"&&", "||", "??", "=>", "**", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<", ">>",
	"+", "-", "*", "/", "%", "=", "<", ">", "!", "~", "&", "|", "^"}

func isJSIdentStart(c byte) bool { return isLetter(c) || c == '_' || c == '$' || c >= 0x80 }

func isJSIdentPart(c byte) bool { return isJSIdentStart(c) || isDigit(c) }

func lexJS(src string) []jtok {
	var out []jtok
	n := len(src)
	i := 0
	lastSig := -1 // out 里最后一个有效记号的下标
	regexOK := func() bool {
		if lastSig < 0 {
			return true
		}
		t := out[lastSig]
		switch t.k {
		case jIdent:
			return jsRegexAfterKW[src[t.s:t.e]]
		case jNumber, jString, jTemplate, jRegex:
			return false
		case jPunct:
			p := src[t.s:t.e]
			return p != ")" && p != "]" && p != "}"
		}
		return true
	}
	emit := func(k jkind, s int) {
		out = append(out, jtok{k, s, i})
		if k != jWS && k != jLineComment && k != jBlockComment {
			lastSig = len(out) - 1
		}
	}
	for i < n {
		c := src[i]
		s := i
		switch {
		case isSpaceByte(c):
			for i < n && isSpaceByte(src[i]) {
				i++
			}
			emit(jWS, s)
		case c == '/' && i+1 < n && src[i+1] == '/':
			for i < n && src[i] != '\n' {
				i++
			}
			emit(jLineComment, s)
		case c == '/' && i+1 < n && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				i = n
			} else {
				i += 2 + j + 2
			}
			emit(jBlockComment, s)
		case c == '"' || c == '\'':
			i++
			for i < n && src[i] != c && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i < n && src[i] == c {
				i++
			}
			if i > n {
				i = n
			}
			emit(jString, s)
		case c == '`':
			i = scanTemplate(src, i)
			emit(jTemplate, s)
		case c == '/' && regexOK():
			if j, ok := scanRegex(src, i); ok {
				i = j
				emit(jRegex, s)
			} else {
				i++
				emit(jOp, s)
			}
		case isDigit(c) || (c == '.' && i+1 < n && isDigit(src[i+1])):
			if c == '0' && i+1 < n && strings.IndexByte("xXbBoO", src[i+1]) >= 0 {
				i += 2
				for i < n && (isHexDigit(src[i]) || src[i] == '_') {
					i++
				}
			} else {
				for i < n && (isDigit(src[i]) || src[i] == '_') {
					i++
				}
				if i < n && src[i] == '.' {
					i++
					for i < n && (isDigit(src[i]) || src[i] == '_') {
						i++
					}
				}
				if i < n && (src[i] == 'e' || src[i] == 'E') {
					j := i + 1
					if j < n && (src[j] == '+' || src[j] == '-') {
						j++
					}
					if j < n && isDigit(src[j]) {
						i = j
						for i < n && isDigit(src[i]) {
							i++
						}
					}
				}
			}
			if i < n && src[i] == 'n' {
				i++
			}
			emit(jNumber, s)
		case isJSIdentStart(c):
			for i < n && isJSIdentPart(src[i]) {
				i++
			}
			emit(jIdent, s)
		case c == '?' && i+1 < n && src[i+1] == '.' && !(i+2 < n && isDigit(src[i+2])):
			i += 2
			emit(jPunct, s)
		case strings.IndexByte("{}[](),;:.?", c) >= 0:
			if c == '.' && strings.HasPrefix(src[i:], "...") {
				i += 3
				emit(jOp, s)
				continue
			}
			if c == '?' && i+1 < n && src[i+1] == '?' {
				i += 2
				if i < n && src[i] == '=' {
					i++
				}
				emit(jOp, s)
				continue
			}
			i++
			if c == '?' {
				emit(jOp, s)
			} else {
				emit(jPunct, s)
			}
		default:
			matched := false
			for _, op := range jsOps {
				if strings.HasPrefix(src[i:], op) {
					i += len(op)
					matched = true
					break
				}
			}
			if !matched {
				i++
				for i < n && src[i]&0xC0 == 0x80 {
					i++
				}
				emit(jError, s)
				continue
			}
			emit(jOp, s)
		}
	}
	return out
}

// scanTemplate 扫描模板字符串（含 ${…} 里嵌套的字符串与模板），返回结束位置。
func scanTemplate(src string, i int) int {
	n := len(src)
	i++
	for i < n {
		switch src[i] {
		case '\\':
			i += 2
			continue
		case '`':
			return i + 1
		case '$':
			if i+1 < n && src[i+1] == '{' {
				i += 2
				depth := 1
				for i < n && depth > 0 {
					switch src[i] {
					case '{':
						depth++
					case '}':
						depth--
					case '`':
						i = scanTemplate(src, i)
						continue
					case '"', '\'':
						q := src[i]
						i++
						for i < n && src[i] != q {
							if src[i] == '\\' {
								i++
							}
							i++
						}
					}
					i++
				}
				continue
			}
		}
		i++
	}
	if i > n {
		i = n
	}
	return i
}

// scanRegex 扫描正则字面量 /…/flags（不跨行）。
func scanRegex(src string, i int) (int, bool) {
	n := len(src)
	j := i + 1
	inClass := false
	for j < n {
		c := src[j]
		if c == '\n' {
			return 0, false
		}
		if c == '\\' {
			j += 2
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			j++
			for j < n && isLetter(src[j]) {
				j++
			}
			if j == i+2 && src[i+1] == '/' {
				return 0, false
			}
			return j, true
		}
		j++
	}
	return 0, false
}
