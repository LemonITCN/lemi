// Package rsyntax 是 Redis 命令文本的语法工具（docs/drivers/redis.md §5、§6.1、§6.2）：按行切分语句、
// 按 redis-cli（sdssplitargs）的规则解析参数、把参数写回成可执行的文本、键名的二进制安全编码、glob 模式。
// 驱动（控制台、表格提交的命令预览）与 datadump/redis（命令文本的导出与还原）共用，前端 src/drivers/redis/syntax.ts
// 是同一套规则，两边共用 testdata/split_cases.json。
package rsyntax

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Statement 是切分出的一条命令（与 sqlsplit.Statement 字段一致，偏移是字节下标）。
type Statement struct {
	Text        string
	StartLine   int
	StartOffset int
	EndOffset   int
	// Terminated 是否以换行结束（最后一条没有换行时为 false）。
	Terminated bool
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v'
}

// Split 把控制台文本切成命令：一行一条；空行跳过；语句开头的 # 到行尾是注释；引号内的换行不切断
// （双引号里反斜杠转义下一个字节，单引号里只有 \' 是转义）；引号外行尾的反斜杠续行。
func Split(text string) []Statement {
	var out []Statement
	n := len(text)
	i, line := 0, 1
	for i < n {
		// 跳过空白与空行
		for i < n && (text[i] == ' ' || text[i] == '\t' || text[i] == '\r' || text[i] == '\f' || text[i] == '\v' || text[i] == '\n') {
			if text[i] == '\n' {
				line++
			}
			i++
		}
		if i >= n {
			break
		}
		if text[i] == '#' {
			for i < n && text[i] != '\n' {
				i++
			}
			continue
		}
		start, startLine := i, line
		var quote byte
		for i < n {
			c := text[i]
			if quote == '"' {
				if c == '\\' && i+1 < n {
					if text[i+1] == '\n' {
						line++
					}
					i += 2
					continue
				}
				if c == '"' {
					quote = 0
				} else if c == '\n' {
					line++
				}
				i++
				continue
			}
			if quote == '\'' {
				if c == '\\' && i+1 < n && text[i+1] == '\'' {
					i += 2
					continue
				}
				if c == '\'' {
					quote = 0
				} else if c == '\n' {
					line++
				}
				i++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				i++
				continue
			}
			if c == '\\' {
				if i+1 < n && text[i+1] == '\n' {
					i += 2
					line++
					continue
				}
				if i+2 < n && text[i+1] == '\r' && text[i+2] == '\n' {
					i += 3
					line++
					continue
				}
			}
			if c == '\n' {
				break
			}
			i++
		}
		end := i
		for end > start && isSpace(text[end-1]) {
			end--
		}
		if end > start {
			out = append(out, Statement{Text: text[start:end], StartLine: startLine, StartOffset: start, EndOffset: end, Terminated: i < n})
		}
	}
	return out
}

// ParseError 是参数解析错误。
type ParseError struct {
	Pos int
	Msg string
}

func (e *ParseError) Error() string { return e.Msg }

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// Parse 按 redis-cli 的规则把一条命令拆成参数（字节串）。双引号内支持 \xHH、\n、\r、\t、\b、\a，其他 \c 得到 c；
// 单引号内只有 \' 是转义；闭合引号后面必须是空白或结束；引号可以从参数中间开始。引号外「反斜杠 + 换行」是续行（视为空白）。
func Parse(s string) ([][]byte, error) {
	var args [][]byte
	n := len(s)
	i := 0
	for {
		// 跳过空白与续行
		for i < n {
			if isSpace(s[i]) {
				i++
				continue
			}
			if s[i] == '\\' && i+1 < n && s[i+1] == '\n' {
				i += 2
				continue
			}
			if s[i] == '\\' && i+2 < n && s[i+1] == '\r' && s[i+2] == '\n' {
				i += 3
				continue
			}
			break
		}
		if i >= n {
			return args, nil
		}
		var cur []byte
		inq, insq, done := false, false, false
		for !done {
			if inq {
				if i >= n {
					return nil, &ParseError{Pos: i, Msg: "双引号没有闭合"}
				}
				c := s[i]
				switch {
				case c == '\\' && i+3 < n && s[i+1] == 'x' && isHex(s[i+2]) && isHex(s[i+3]):
					cur = append(cur, hexVal(s[i+2])<<4|hexVal(s[i+3]))
					i += 4
				case c == '\\' && i+1 < n:
					var b byte
					switch s[i+1] {
					case 'n':
						b = '\n'
					case 'r':
						b = '\r'
					case 't':
						b = '\t'
					case 'b':
						b = '\b'
					case 'a':
						b = '\a'
					default:
						b = s[i+1]
					}
					cur = append(cur, b)
					i += 2
				case c == '"':
					if i+1 < n && !isSpace(s[i+1]) && !continuationAt(s, i+1) {
						return nil, &ParseError{Pos: i + 1, Msg: "闭合的引号后面必须是空白"}
					}
					i++
					done = true
				default:
					cur = append(cur, c)
					i++
				}
				continue
			}
			if insq {
				if i >= n {
					return nil, &ParseError{Pos: i, Msg: "单引号没有闭合"}
				}
				c := s[i]
				switch {
				case c == '\\' && i+1 < n && s[i+1] == '\'':
					cur = append(cur, '\'')
					i += 2
				case c == '\'':
					if i+1 < n && !isSpace(s[i+1]) && !continuationAt(s, i+1) {
						return nil, &ParseError{Pos: i + 1, Msg: "闭合的引号后面必须是空白"}
					}
					i++
					done = true
				default:
					cur = append(cur, c)
					i++
				}
				continue
			}
			if i >= n {
				done = true
				continue
			}
			c := s[i]
			switch {
			case isSpace(c):
				done = true
			case continuationAt(s, i):
				done = true
			case c == '"':
				inq = true
				i++
			case c == '\'':
				insq = true
				i++
			default:
				cur = append(cur, c)
				i++
			}
		}
		if cur == nil {
			cur = []byte{}
		}
		args = append(args, cur)
	}
}

// continuationAt i 处是否是续行（反斜杠后紧跟换行或 \r\n）。
func continuationAt(s string, i int) bool {
	if i >= len(s) || s[i] != '\\' {
		return false
	}
	return (i+1 < len(s) && s[i+1] == '\n') || (i+2 < len(s) && s[i+1] == '\r' && s[i+2] == '\n')
}

// ---------------- 写回成文本 ----------------

// needsQuote 参数原样写出会不会被解析成别的样子。
func needsQuote(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	if !utf8.Valid(b) {
		return true
	}
	for _, c := range b {
		if c <= ' ' || c == 0x7f || c == '"' || c == '\'' || c == '\\' {
			return true
		}
	}
	return false
}

// Quote 把字节串写成双引号形式（redis-cli 风格）：合法的多字节 UTF-8 字符原样保留，控制字符与非法字节写 \xHH。
func Quote(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b) + 2)
	sb.WriteByte('"')
	for i := 0; i < len(b); {
		c := b[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && size <= 1 {
				sb.WriteString(`\x`)
				sb.WriteString(hex2(c))
				i++
				continue
			}
			sb.Write(b[i : i+size])
			i += size
			continue
		}
		switch c {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case '\a':
			sb.WriteString(`\a`)
		case '\b':
			sb.WriteString(`\b`)
		default:
			if c < ' ' || c == 0x7f {
				sb.WriteString(`\x`)
				sb.WriteString(hex2(c))
			} else {
				sb.WriteByte(c)
			}
		}
		i++
	}
	sb.WriteByte('"')
	return sb.String()
}

func hex2(c byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[c>>4], digits[c&15]})
}

// Arg 把一个参数写成控制台文本：需要时加双引号。
func Arg(b []byte) string {
	if needsQuote(b) {
		return Quote(b)
	}
	return string(b)
}

// ArgString 同 Arg（字符串参数）。
func ArgString(s string) string { return Arg([]byte(s)) }

// Command 把参数写成一条命令文本。
func Command(args ...[]byte) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = Arg(a)
	}
	return strings.Join(parts, " ")
}

// CommandStrings 同 Command（字符串参数）。
func CommandStrings(args ...string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = ArgString(a)
	}
	return strings.Join(parts, " ")
}

// ArgPreview 预览用：超过 limit 字节的值只写前 limit 字节，后面注明总长度（审计与预览不放整个大值）。
func ArgPreview(b []byte, limit int) string {
	if limit <= 0 || len(b) <= limit {
		return Arg(b)
	}
	cut := limit
	for cut > 0 && cut < len(b) && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return Quote(b[:cut]) + "…(共 " + strconv.Itoa(len(b)) + " 字节)"
}

// ---------------- 键名编码（§5） ----------------

// EncodeKey 键名的接口表示：合法 UTF-8、不含控制字符、首尾没有空格、不以 " 开头、非空时原样；否则写成双引号形式。
func EncodeKey(b []byte) string {
	if len(b) == 0 {
		return `""`
	}
	if !utf8.Valid(b) || b[0] == '"' || b[0] == ' ' || b[len(b)-1] == ' ' {
		return Quote(b)
	}
	for _, c := range b {
		if c < ' ' || c == 0x7f {
			return Quote(b)
		}
	}
	return string(b)
}

// EncodeKeyString 同 EncodeKey。
func EncodeKeyString(s string) string { return EncodeKey([]byte(s)) }

// DecodeKey EncodeKey 的逆：以 " 开头、以 " 结尾且能按双引号规则完整解析的取解析结果，否则原样。
func DecodeKey(s string) []byte {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if b, ok := unquote(s); ok {
			return b
		}
	}
	return []byte(s)
}

// DecodeKeyString 同 DecodeKey，返回字符串（Go 字符串可以装任意字节）。
func DecodeKeyString(s string) string { return string(DecodeKey(s)) }

// unquote 解析一个完整的双引号字符串（整个 s 必须恰好是一个双引号参数）。
func unquote(s string) ([]byte, bool) {
	args, err := Parse(s)
	if err != nil || len(args) != 1 {
		return nil, false
	}
	// Parse 允许引号从参数中间开始、也允许续行；这里要求整段就是 "…"
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return nil, false
	}
	// 确认最后一个引号是闭合引号：重新扫描，闭合位置必须是最后一个字节
	i := 1
	for i < len(s) {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if c == '"' {
			return args[0], i == len(s)-1
		}
		i++
	}
	return nil, false
}

// ---------------- glob ----------------

// GlobEscape 转义 glob 的特殊字符（* ? [ ] \），用于把前缀拼成模式。
func GlobEscape(b []byte) []byte {
	out := make([]byte, 0, len(b)+4)
	for _, c := range b {
		switch c {
		case '*', '?', '[', ']', '\\':
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return out
}

// HasGlob 模式里有没有通配符（* ? [）。
func HasGlob(s string) bool { return strings.ContainsAny(s, "*?[") }

// CaseInsensitiveContains 把一段文字转成「包含它、不区分大小写」的 glob 模式：*[uU][sS]er*（特殊字符转义）。
func CaseInsensitiveContains(s string) []byte {
	out := []byte{'*'}
	for _, r := range s {
		lo, up := strings.ToLower(string(r)), strings.ToUpper(string(r))
		if lo != up && len(lo) == 1 && len(up) == 1 {
			out = append(out, '[', up[0], lo[0], ']')
			continue
		}
		out = append(out, GlobEscape([]byte(string(r)))...)
	}
	return append(out, '*')
}

// globTok 是 glob 模式的一个单元：星号，或者匹配恰好一个字节的匹配器。
type globTok struct {
	star  bool
	any   bool      // ?
	lit   byte      // 普通字节（含转义的）
	class []byte    // [..] 里的单个字节
	rng   [][2]byte // [..] 里的区间
	not   bool
	isCls bool
}

func (t *globTok) one(c byte) bool {
	switch {
	case t.any:
		return true
	case t.isCls:
		m := false
		for _, x := range t.class {
			if x == c {
				m = true
				break
			}
		}
		if !m {
			for _, r := range t.rng {
				if c >= r[0] && c <= r[1] {
					m = true
					break
				}
			}
		}
		return m != t.not
	}
	return t.lit == c
}

// compileGlob 按 Redis stringmatchlen 的规则把模式拆成单元：* ? [abc] [^a] [a-z]（区间两端可以反着写）与 \ 转义。
func compileGlob(p []byte) []globTok {
	var out []globTok
	for i := 0; i < len(p); {
		switch p[i] {
		case '*':
			if len(out) == 0 || !out[len(out)-1].star {
				out = append(out, globTok{star: true})
			}
			i++
		case '?':
			out = append(out, globTok{any: true})
			i++
		case '[':
			t := globTok{isCls: true}
			i++
			if i < len(p) && p[i] == '^' {
				t.not = true
				i++
			}
			for i < len(p) {
				if p[i] == '\\' && i+1 < len(p) {
					t.class = append(t.class, p[i+1])
					i += 2
					continue
				}
				if p[i] == ']' {
					break
				}
				if i+2 < len(p) && p[i+1] == '-' {
					lo, hi := p[i], p[i+2]
					if lo > hi {
						lo, hi = hi, lo
					}
					t.rng = append(t.rng, [2]byte{lo, hi})
					i += 3
					continue
				}
				t.class = append(t.class, p[i])
				i++
			}
			if i < len(p) {
				i++ // 跳过 ]
			}
			out = append(out, t)
		case '\\':
			if i+1 < len(p) {
				out = append(out, globTok{lit: p[i+1]})
				i += 2
			} else {
				out = append(out, globTok{lit: '\\'})
				i++
			}
		default:
			out = append(out, globTok{lit: p[i]})
			i++
		}
	}
	return out
}

// Match 与 Redis 的 stringmatchlen 相同语义的 glob 匹配（区分大小写）：* ? [abc] [^a] [a-z] 与 \ 转义。
// 用「回到最近一个星号」的线性回溯实现，最坏 O(模式长度 × 文本长度)，不会因为病态模式指数爆炸。
func Match(pattern, s []byte) bool { return NewMatcher(pattern).Match(s) }

// Matcher 预编译的 glob（对大量键重复匹配时用）。
type Matcher struct{ toks []globTok }

// NewMatcher 编译模式。
func NewMatcher(pattern []byte) *Matcher { return &Matcher{toks: compileGlob(pattern)} }

// Match 是否匹配。
func (m *Matcher) Match(s []byte) bool {
	toks := m.toks
	ti, si := 0, 0
	starT, starS := -1, 0
	for si < len(s) {
		if ti < len(toks) && !toks[ti].star && toks[ti].one(s[si]) {
			ti++
			si++
			continue
		}
		if ti < len(toks) && toks[ti].star {
			starT, starS = ti, si
			ti++
			continue
		}
		if starT >= 0 {
			starS++
			si = starS
			ti = starT + 1
			continue
		}
		return false
	}
	for ti < len(toks) && toks[ti].star {
		ti++
	}
	return ti == len(toks)
}

// ErrEmpty 命令为空。
var ErrEmpty = errors.New("命令为空")
