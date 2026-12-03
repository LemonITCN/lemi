package mshell

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 词法记号。
type tokKind int

const (
	tkEOF tokKind = iota
	tkIdent
	tkNumber
	tkBigInt // 123n
	tkString
	tkRegex
	tkPunct
)

type token struct {
	kind  tokKind
	text  string // 标识符、标点的原文；字符串为解码后的值；数字为原文
	flags string // 正则的标志
	pos   int    // 在语句里的字节偏移
}

// SyntaxError 是解析错误（返回给用户看）。
type SyntaxError struct {
	Pos int
	Msg string
}

func (e *SyntaxError) Error() string {
	if e.Pos >= 0 {
		return fmt.Sprintf("第 %d 个字符附近：%s", e.Pos+1, e.Msg)
	}
	return e.Msg
}

func synErr(pos int, format string, args ...any) *SyntaxError {
	return &SyntaxError{Pos: pos, Msg: fmt.Sprintf(format, args...)}
}

// 多字符标点（按长度从长到短匹配）。不支持的运算符也要能认出来，以便给出明确的错误。
var puncts = []string{"===", "!==", "**=", "...", "=>", "==", "!=", "<=", ">=", "&&", "||", "??", "?.", "++", "--", "+=", "-=", "*=", "/=", "%=", "**",
	"{", "}", "[", "]", "(", ")", ",", ":", ";", ".", "?", "+", "-", "*", "/", "%", "!", "=", "<", ">", "&", "|", "^", "~", "@", "#"}

// lex 把一条语句切成记号（不跨语句）。
func lex(src string) ([]token, error) {
	var out []token
	n := len(src)
	i := 0
	prevValue := func() bool {
		if len(out) == 0 {
			return false
		}
		t := out[len(out)-1]
		switch t.kind {
		case tkIdent, tkNumber, tkBigInt, tkString, tkRegex:
			return true
		case tkPunct:
			return t.text == ")" || t.text == "]" || t.text == "}"
		}
		return false
	}
	for i < n {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return nil, synErr(i, "块注释没有结束")
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`':
			s, j, err := lexString(src, i)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tkString, text: s, pos: i})
			i = j
		case c == '/' && !prevValue():
			pat, flags, j, err := lexRegex(src, i)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tkRegex, text: pat, flags: flags, pos: i})
			i = j
		case (c >= '0' && c <= '9') || (c == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9'):
			j := i
			for j < n && (isWordByte(src[j]) || src[j] == '.' || ((src[j] == '+' || src[j] == '-') && j > i && (src[j-1] == 'e' || src[j-1] == 'E') && !strings.HasPrefix(strings.ToLower(src[i:j]), "0x"))) {
				j++
			}
			raw := src[i:j]
			if strings.HasSuffix(raw, "n") && !strings.ContainsAny(raw, ".eE") {
				out = append(out, token{kind: tkBigInt, text: raw[:len(raw)-1], pos: i})
			} else {
				out = append(out, token{kind: tkNumber, text: raw, pos: i})
			}
			i = j
		case isIdentStart(src, i):
			j := i
			for j < n {
				r, size := utf8.DecodeRuneInString(src[j:])
				if r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) || (j > i && (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r))) {
					j += size
					continue
				}
				break
			}
			out = append(out, token{kind: tkIdent, text: src[i:j], pos: i})
			i = j
		default:
			matched := false
			for _, p := range puncts {
				if strings.HasPrefix(src[i:], p) {
					out = append(out, token{kind: tkPunct, text: p, pos: i})
					i += len(p)
					matched = true
					break
				}
			}
			if !matched {
				r, _ := utf8.DecodeRuneInString(src[i:])
				return nil, synErr(i, "不认识的字符 %q", r)
			}
		}
	}
	out = append(out, token{kind: tkEOF, pos: n})
	return out, nil
}

func isIdentStart(src string, i int) bool {
	r, _ := utf8.DecodeRuneInString(src[i:])
	return r == '_' || r == '$' || unicode.IsLetter(r)
}

// lexString 解码字符串字面量（单引号、双引号、模板字符串），返回值与结束位置。模板字符串里的 ${} 替换一律拒绝。
func lexString(src string, i int) (string, int, error) {
	q := src[i]
	n := len(src)
	var b strings.Builder
	j := i + 1
	for j < n {
		c := src[j]
		switch {
		case c == q:
			return b.String(), j + 1, nil
		case c == '\n' && q != '`':
			return "", 0, synErr(i, "字符串没有结束")
		case c == '$' && q == '`' && j+1 < n && src[j+1] == '{':
			return "", 0, synErr(j, "模板字符串不支持 ${} 替换（Lemi 的控制台不执行 JavaScript）")
		case c == '\\':
			if j+1 >= n {
				return "", 0, synErr(j, "字符串没有结束")
			}
			e := src[j+1]
			j += 2
			switch e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'v':
				b.WriteByte('\v')
			case '0':
				if j < n && src[j] >= '0' && src[j] <= '9' {
					return "", 0, synErr(j-2, "字符串里不支持八进制转义")
				}
				b.WriteByte(0)
			case '\n':
				// 续行：什么也不写
			case '\r':
				if j < n && src[j] == '\n' {
					j++
				}
			case 'x':
				if j+2 > n {
					return "", 0, synErr(j-2, "\\x 转义不完整")
				}
				v, err := strconv.ParseUint(src[j:j+2], 16, 8)
				if err != nil {
					return "", 0, synErr(j-2, "\\x 转义不正确")
				}
				b.WriteRune(rune(v))
				j += 2
			case 'u':
				r, k, err := lexUnicodeEscape(src, j)
				if err != nil {
					return "", 0, err
				}
				j = k
				// 代理对：😀
				if r >= 0xD800 && r <= 0xDBFF && j+1 < n && src[j] == '\\' && src[j+1] == 'u' {
					if r2, k2, err2 := lexUnicodeEscape(src, j+2); err2 == nil && r2 >= 0xDC00 && r2 <= 0xDFFF {
						r = (r-0xD800)<<10 + (r2 - 0xDC00) + 0x10000
						j = k2
					}
				}
				if r >= 0xD800 && r <= 0xDFFF {
					r = utf8.RuneError
				}
				b.WriteRune(r)
			default:
				// 其他字符（含 \' \" \\ \/ 与多字节字符）原样
				j--
				_, size := utf8.DecodeRuneInString(src[j:])
				b.WriteString(src[j : j+size])
				j += size
			}
		default:
			b.WriteByte(c)
			j++
		}
	}
	return "", 0, synErr(i, "字符串没有结束")
}

// lexUnicodeEscape 解析 \u 之后的 HHHH 或 {H…}，j 指向 u 后面的字符。
func lexUnicodeEscape(src string, j int) (rune, int, error) {
	n := len(src)
	if j < n && src[j] == '{' {
		end := strings.IndexByte(src[j:], '}')
		if end < 2 || end > 7 {
			return 0, 0, synErr(j, "\\u{…} 转义不正确")
		}
		v, err := strconv.ParseUint(src[j+1:j+end], 16, 32)
		if err != nil || v > unicode.MaxRune {
			return 0, 0, synErr(j, "\\u{…} 转义不正确")
		}
		return rune(v), j + end + 1, nil
	}
	if j+4 > n {
		return 0, 0, synErr(j, "\\u 转义不完整")
	}
	v, err := strconv.ParseUint(src[j:j+4], 16, 32)
	if err != nil {
		return 0, 0, synErr(j, "\\u 转义不正确")
	}
	return rune(v), j + 4, nil
}

// lexRegex 解析正则字面量 /pattern/flags。
func lexRegex(src string, i int) (string, string, int, error) {
	n := len(src)
	j := i + 1
	inClass := false
	for j < n {
		c := src[j]
		switch {
		case c == '\n':
			return "", "", 0, synErr(i, "正则表达式没有结束")
		case c == '\\' && j+1 < n:
			j += 2
			continue
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			pat := src[i+1 : j]
			if pat == "" {
				return "", "", 0, synErr(i, "正则表达式为空")
			}
			k := j + 1
			for k < n && ((src[k] >= 'a' && src[k] <= 'z') || (src[k] >= 'A' && src[k] <= 'Z')) {
				k++
			}
			return pat, src[j+1 : k], k, nil
		}
		j++
	}
	return "", "", 0, synErr(i, "正则表达式没有结束")
}
