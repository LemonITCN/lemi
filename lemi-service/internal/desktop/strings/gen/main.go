// gen 把网页版的词条（lemi-console/src/i18n/<语言>/<模块>.ts）转成原生客户端用的扁平键 JSON
// （internal/desktop/strings/web.<语言>.json，键为「模块.键.子键」）。
//
// 用法（仓库任意位置）：
//
//	go run ./internal/desktop/strings/gen            在 lemi-service 目录下
//	go generate ./internal/desktop                    同上
//
// 词条文件只能是 `export default { ... }` 形式的对象字面量：键为标识符或字符串，值为字符串、数字、布尔或嵌套对象。
// 遇到其他写法（函数、模板字符串、展开、数组）直接报错，提醒把词条改成纯数据。
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Langs 网页版的语言。
var Langs = []string{"zh-CN", "en"}

func main() {
	src := flag.String("src", "", "网页版词条目录（默认 <仓库>/lemi-console/src/i18n）")
	out := flag.String("out", "", "输出目录（默认 <仓库>/lemi-service/internal/desktop/strings）")
	check := flag.Bool("check", false, "只检查生成结果是否与已提交的文件一致")
	flag.Parse()
	root, err := repoRoot()
	if err != nil && (*src == "" || *out == "") {
		fail(err)
	}
	if *src == "" {
		*src = filepath.Join(root, "lemi-console", "src", "i18n")
	}
	if *out == "" {
		*out = filepath.Join(root, "lemi-service", "internal", "desktop", "strings")
	}
	flats := map[string]map[string]string{}
	for _, lang := range Langs {
		flat, err := Build(filepath.Join(*src, lang))
		if err != nil {
			fail(err)
		}
		flats[lang] = flat
	}
	for _, k := range missing(flats["zh-CN"], flats["en"]) {
		fmt.Fprintln(os.Stderr, "提示：en 缺少词条", k, "（客户端会退回中文）")
	}
	for _, k := range missing(flats["en"], flats["zh-CN"]) {
		fmt.Fprintln(os.Stderr, "提示：zh-CN 缺少词条", k)
	}
	for _, lang := range Langs {
		b := Render(flats[lang])
		path := filepath.Join(*out, "web."+lang+".json")
		if *check {
			old, _ := os.ReadFile(path)
			if !bytes.Equal(old, b) {
				fail(fmt.Errorf("%s 不是最新的，请运行 go run ./internal/desktop/strings/gen", path))
			}
			continue
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			fail(err)
		}
		fmt.Println("已生成", path)
	}
}

// missing a 有而 b 没有的键。
func missing(a, b map[string]string) []string {
	var out []string
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "错误：", err)
	os.Exit(1)
}

// repoRoot 从当前目录往上找含 lemi-console/src/i18n 的目录。
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, "lemi-console", "src", "i18n")); err == nil && st.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("找不到仓库根目录（含 lemi-console/src/i18n），请用 -src 与 -out 指定")
		}
		dir = parent
	}
}

// Build 读一个语言目录下的全部 .ts 词条文件，返回扁平键（模块.键.子键）到文本的映射。
func Build(dir string) (map[string]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	flat := map[string]string{}
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".test.ts") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		obj, err := ParseModule(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s：%w", filepath.Join(dir, name), err)
		}
		flatten(strings.TrimSuffix(name, ".ts"), obj, flat)
	}
	return flat, nil
}

// Render 排好序、一行一个键的 JSON（便于看差异）。
func Render(flat map[string]string) []byte {
	keys := make([]string, 0, len(flat))
	for k := range flat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, k := range keys {
		kb, _ := marshal(k)
		vb, _ := marshal(flat[k])
		buf.WriteString("  ")
		buf.Write(kb)
		buf.WriteString(": ")
		buf.Write(vb)
		if i < len(keys)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString("}\n")
	return buf.Bytes()
}

func marshal(s string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// Object 是解析出的对象：保持键的出现顺序无关紧要（输出时排序）。
type Object map[string]any

func flatten(prefix string, obj Object, out map[string]string) {
	for k, v := range obj {
		key := prefix + "." + k
		switch x := v.(type) {
		case Object:
			flatten(key, x, out)
		case string:
			out[key] = x
		}
	}
}

// ---------- 对象字面量解析 ----------

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tString
	tNumber
	tPunct
)

type token struct {
	kind tokKind
	text string
	pos  int
}

type lexer struct {
	src string
	pos int
}

func (l *lexer) errorf(pos int, format string, a ...any) error {
	line := 1 + strings.Count(l.src[:min(pos, len(l.src))], "\n")
	return fmt.Errorf("第 %d 行：%s", line, fmt.Sprintf(format, a...))
}

func (l *lexer) skip() error {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			l.pos++
		case strings.HasPrefix(l.src[l.pos:], "//"):
			if i := strings.IndexByte(l.src[l.pos:], '\n'); i >= 0 {
				l.pos += i + 1
			} else {
				l.pos = len(l.src)
			}
		case strings.HasPrefix(l.src[l.pos:], "/*"):
			i := strings.Index(l.src[l.pos+2:], "*/")
			if i < 0 {
				return l.errorf(l.pos, "注释没有结束")
			}
			l.pos += i + 4
		default:
			return nil
		}
	}
	return nil
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

func (l *lexer) next() (token, error) {
	if err := l.skip(); err != nil {
		return token{}, err
	}
	if l.pos >= len(l.src) {
		return token{kind: tEOF, pos: l.pos}, nil
	}
	start := l.pos
	c := l.src[l.pos]
	switch {
	case isIdentStart(c):
		for l.pos < len(l.src) && isIdentPart(l.src[l.pos]) {
			l.pos++
		}
		return token{kind: tIdent, text: l.src[start:l.pos], pos: start}, nil
	case c == '\'' || c == '"':
		s, err := l.str(c)
		return token{kind: tString, text: s, pos: start}, err
	case c == '`':
		return token{}, l.errorf(start, "不支持模板字符串，请改用普通字符串")
	case c >= '0' && c <= '9' || c == '-':
		l.pos++
		for l.pos < len(l.src) && (l.src[l.pos] >= '0' && l.src[l.pos] <= '9' || l.src[l.pos] == '.') {
			l.pos++
		}
		return token{kind: tNumber, text: l.src[start:l.pos], pos: start}, nil
	case strings.ContainsRune("{}:,;()[].", rune(c)):
		l.pos++
		if c == '.' && strings.HasPrefix(l.src[l.pos:], "..") {
			return token{}, l.errorf(start, "不支持展开语法（...）")
		}
		return token{kind: tPunct, text: string(c), pos: start}, nil
	}
	return token{}, l.errorf(start, "无法识别的字符 %q", c)
}

func (l *lexer) str(q byte) (string, error) {
	start := l.pos
	l.pos++
	var b strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == q:
			l.pos++
			return b.String(), nil
		case c == '\n':
			return "", l.errorf(start, "字符串没有结束")
		case c == '\\':
			l.pos++
			if l.pos >= len(l.src) {
				return "", l.errorf(start, "字符串没有结束")
			}
			e := l.src[l.pos]
			l.pos++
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
				b.WriteByte(0)
			case '\n': // 续行
			case 'x':
				if l.pos+2 > len(l.src) {
					return "", l.errorf(start, "\\x 转义不完整")
				}
				n, err := strconv.ParseUint(l.src[l.pos:l.pos+2], 16, 8)
				if err != nil {
					return "", l.errorf(start, "\\x 转义不正确")
				}
				b.WriteRune(rune(n))
				l.pos += 2
			case 'u':
				var hex string
				if l.pos < len(l.src) && l.src[l.pos] == '{' {
					end := strings.IndexByte(l.src[l.pos:], '}')
					if end < 0 {
						return "", l.errorf(start, "\\u{} 转义不完整")
					}
					hex = l.src[l.pos+1 : l.pos+end]
					l.pos += end + 1
				} else {
					if l.pos+4 > len(l.src) {
						return "", l.errorf(start, "\\u 转义不完整")
					}
					hex = l.src[l.pos : l.pos+4]
					l.pos += 4
				}
				n, err := strconv.ParseUint(hex, 16, 32)
				if err != nil {
					return "", l.errorf(start, "\\u 转义不正确")
				}
				r := rune(n)
				// 代理对
				if r >= 0xD800 && r < 0xDC00 && strings.HasPrefix(l.src[l.pos:], "\\u") && l.pos+6 <= len(l.src) {
					if lo, err := strconv.ParseUint(l.src[l.pos+2:l.pos+6], 16, 32); err == nil && lo >= 0xDC00 && lo < 0xE000 {
						r = 0x10000 + (r-0xD800)<<10 + (rune(lo) - 0xDC00)
						l.pos += 6
					}
				}
				b.WriteRune(r)
			default:
				b.WriteByte(e) // \' \" \\ 以及其他字符原样
			}
		default:
			_, size := utf8.DecodeRuneInString(l.src[l.pos:])
			b.WriteString(l.src[l.pos : l.pos+size])
			l.pos += size
		}
	}
	return "", l.errorf(start, "字符串没有结束")
}

type parser struct {
	lx  *lexer
	tok token
}

func (p *parser) advance() error {
	t, err := p.lx.next()
	p.tok = t
	return err
}

func (p *parser) expectPunct(s string) error {
	if p.tok.kind != tPunct || p.tok.text != s {
		return p.lx.errorf(p.tok.pos, "这里应为 %q", s)
	}
	return p.advance()
}

// ParseModule 解析 `export default { ... }`（可带末尾分号或 `as const`）。
func ParseModule(src string) (Object, error) {
	p := &parser{lx: &lexer{src: src}}
	if err := p.advance(); err != nil {
		return nil, err
	}
	for _, w := range []string{"export", "default"} {
		if p.tok.kind != tIdent || p.tok.text != w {
			return nil, p.lx.errorf(p.tok.pos, "词条文件应以 export default { 开始")
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
	}
	obj, err := p.object()
	if err != nil {
		return nil, err
	}
	if p.tok.kind == tIdent && p.tok.text == "as" {
		if err := p.advance(); err != nil {
			return nil, err
		}
		if err := p.advance(); err != nil { // const
			return nil, err
		}
	}
	if p.tok.kind == tPunct && p.tok.text == ";" {
		if err := p.advance(); err != nil {
			return nil, err
		}
	}
	if p.tok.kind != tEOF {
		return nil, p.lx.errorf(p.tok.pos, "对象之后还有多余的内容")
	}
	return obj, nil
}

func (p *parser) object() (Object, error) {
	if err := p.expectPunct("{"); err != nil {
		return nil, err
	}
	obj := Object{}
	for {
		if p.tok.kind == tPunct && p.tok.text == "}" {
			return obj, p.advance()
		}
		var key string
		switch p.tok.kind {
		case tIdent, tString, tNumber:
			key = p.tok.text
		default:
			return nil, p.lx.errorf(p.tok.pos, "这里应为键名")
		}
		kpos := p.tok.pos
		if err := p.advance(); err != nil {
			return nil, err
		}
		if err := p.expectPunct(":"); err != nil {
			return nil, err
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		if _, dup := obj[key]; dup {
			return nil, p.lx.errorf(kpos, "键 %q 重复", key)
		}
		obj[key] = v
		if p.tok.kind == tPunct && p.tok.text == "," {
			if err := p.advance(); err != nil {
				return nil, err
			}
			continue
		}
		if p.tok.kind == tPunct && p.tok.text == "}" {
			continue
		}
		return nil, p.lx.errorf(p.tok.pos, "这里应为 , 或 }")
	}
}

func (p *parser) value() (any, error) {
	switch p.tok.kind {
	case tString:
		s := p.tok.text
		if err := p.advance(); err != nil {
			return nil, err
		}
		// 相邻字符串用 + 拼接的情况不支持：报错让人改成一个字符串
		return s, nil
	case tNumber:
		s := p.tok.text
		return s, p.advance()
	case tIdent:
		switch p.tok.text {
		case "true", "false":
			s := p.tok.text
			return s, p.advance()
		}
		return nil, p.lx.errorf(p.tok.pos, "不支持的值 %s（词条只能是字符串、数字、布尔或对象）", p.tok.text)
	case tPunct:
		if p.tok.text == "{" {
			return p.object()
		}
	}
	return nil, p.lx.errorf(p.tok.pos, "不支持的值（词条只能是字符串、数字、布尔或对象）")
}
