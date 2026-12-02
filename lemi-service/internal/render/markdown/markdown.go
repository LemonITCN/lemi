// Package markdown 把 Markdown 解析成三端原生渲染用的块与行内结构（docs/desktop.md §8.7，md.parse）。
//
// 口径与网页版一致：CommonMark + GFM（表格、删除线、任务列表、自动链接），不支持 HTML（原样当文字，等同 markdown-it 的
// html: false）；先按行切出 lemi 引用块与 mermaid 图（splitBlocks），其余交给 goldmark；链接只允许 http / https / mailto。
package markdown

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Highlighter 给代码块着色：lang 是围栏上写的语言名（小写，可能为空），返回值原样放进代码块的 tokens 字段；
// 返回 nil 表示不着色（不认识的语言）。render.go 传入调 lang.Tokens 的闭包，语言名映射也在那里做。
type Highlighter func(lang, code string) any

// Block 是块级元素。
type Block struct {
	T       string       // h p code mermaid lemi ul ol quote table hr
	Level   int          // h
	Inl     []Inline     // h、p
	Lang    string       // code
	Text    string       // code
	Tokens  any          // code（可无）
	Code    string       // mermaid
	Kind    string       // lemi：chart | table | diagram
	ID      string       // lemi
	Caption string       // lemi
	Items   []Item       // ul、ol
	Start   int          // ol
	Blocks  []Block      // quote
	Align   []string     // table：每列 l / c / r
	Head    [][]Inline   // table：表头每格
	Rows    [][][]Inline // table：每行每格
}

// Item 是列表项；Checked 为 nil 表示不是任务项。
type Item struct {
	Blocks  []Block
	Checked *bool
}

// Inline 是行内元素。
type Inline struct {
	T    string   // text b i del code a br
	S    string   // text、code
	Inl  []Inline // b、i、del、a
	Href string   // a
}

func nzInl(v []Inline) []Inline {
	if v == nil {
		return []Inline{}
	}
	return v
}

func nzBlocks(v []Block) []Block {
	if v == nil {
		return []Block{}
	}
	return v
}

// MarshalJSON 按 §8.7 输出每种块该有的字段。
func (b Block) MarshalJSON() ([]byte, error) {
	switch b.T {
	case "h":
		return json.Marshal(struct {
			T     string   `json:"t"`
			Level int      `json:"level"`
			Inl   []Inline `json:"inl"`
		}{b.T, b.Level, nzInl(b.Inl)})
	case "p":
		return json.Marshal(struct {
			T   string   `json:"t"`
			Inl []Inline `json:"inl"`
		}{b.T, nzInl(b.Inl)})
	case "code":
		return json.Marshal(struct {
			T      string `json:"t"`
			Lang   string `json:"lang"`
			Text   string `json:"text"`
			Tokens any    `json:"tokens,omitempty"`
		}{b.T, b.Lang, b.Text, b.Tokens})
	case "mermaid":
		return json.Marshal(struct {
			T    string `json:"t"`
			Code string `json:"code"`
		}{b.T, b.Code})
	case "lemi":
		return json.Marshal(struct {
			T       string `json:"t"`
			Kind    string `json:"kind"`
			ID      string `json:"id"`
			Caption string `json:"caption"`
		}{b.T, b.Kind, b.ID, b.Caption})
	case "ul":
		return json.Marshal(struct {
			T     string `json:"t"`
			Items []Item `json:"items"`
		}{b.T, nzItems(b.Items)})
	case "ol":
		return json.Marshal(struct {
			T     string `json:"t"`
			Start int    `json:"start"`
			Items []Item `json:"items"`
		}{b.T, b.Start, nzItems(b.Items)})
	case "quote":
		return json.Marshal(struct {
			T      string  `json:"t"`
			Blocks []Block `json:"blocks"`
		}{b.T, nzBlocks(b.Blocks)})
	case "table":
		head := b.Head
		if head == nil {
			head = [][]Inline{}
		}
		for i := range head {
			head[i] = nzInl(head[i])
		}
		rows := b.Rows
		if rows == nil {
			rows = [][][]Inline{}
		}
		for i := range rows {
			for j := range rows[i] {
				rows[i][j] = nzInl(rows[i][j])
			}
		}
		align := b.Align
		if align == nil {
			align = []string{}
		}
		return json.Marshal(struct {
			T     string       `json:"t"`
			Align []string     `json:"align"`
			Head  [][]Inline   `json:"head"`
			Rows  [][][]Inline `json:"rows"`
		}{b.T, align, head, rows})
	}
	return json.Marshal(struct {
		T string `json:"t"`
	}{b.T})
}

func nzItems(v []Item) []Item {
	if v == nil {
		return []Item{}
	}
	return v
}

// MarshalJSON 输出 {"blocks": [...], "checked": null | true | false}。
func (it Item) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Blocks  []Block `json:"blocks"`
		Checked *bool   `json:"checked"`
	}{nzBlocks(it.Blocks), it.Checked})
}

// MarshalJSON 按 §8.7 输出每种行内元素该有的字段。
func (in Inline) MarshalJSON() ([]byte, error) {
	switch in.T {
	case "text", "code":
		return json.Marshal(struct {
			T string `json:"t"`
			S string `json:"s"`
		}{in.T, in.S})
	case "a":
		return json.Marshal(struct {
			T    string   `json:"t"`
			Href string   `json:"href"`
			Inl  []Inline `json:"inl"`
		}{in.T, in.Href, nzInl(in.Inl)})
	case "b", "i", "del":
		return json.Marshal(struct {
			T   string   `json:"t"`
			Inl []Inline `json:"inl"`
		}{in.T, nzInl(in.Inl)})
	}
	return json.Marshal(struct {
		T string `json:"t"`
	}{in.T})
}

var md = newMarkdown()

// newMarkdown 建 goldmark 实例：去掉 HTML 块与行内 HTML 的解析器（HTML 当普通文字，同 markdown-it html: false），加 GFM。
func newMarkdown() goldmark.Markdown {
	htmlBlock := reflect.TypeOf(parser.NewHTMLBlockParser())
	rawHTML := reflect.TypeOf(parser.NewRawHTMLParser())
	var blocks, inlines []util.PrioritizedValue
	for _, v := range parser.DefaultBlockParsers() {
		if reflect.TypeOf(v.Value) != htmlBlock {
			blocks = append(blocks, v)
		}
	}
	for _, v := range parser.DefaultInlineParsers() {
		if reflect.TypeOf(v.Value) != rawHTML {
			inlines = append(inlines, v)
		}
	}
	p := parser.NewParser(
		parser.WithBlockParsers(blocks...),
		parser.WithInlineParsers(inlines...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
	)
	return goldmark.New(goldmark.WithParser(p), goldmark.WithExtensions(extension.GFM))
}

// Parse 解析 Markdown（md.parse）。hl 为 nil 时代码块不带 tokens。
func Parse(src string, hl Highlighter) []Block {
	out := []Block{}
	for _, seg := range splitBlocks(src) {
		switch seg.kind {
		case "lemi":
			out = append(out, Block{T: "lemi", Kind: seg.ref, ID: seg.id, Caption: seg.caption})
		case "mermaid":
			out = append(out, Block{T: "mermaid", Code: seg.text})
		default:
			source := []byte(seg.text)
			doc := md.Parser().Parse(text.NewReader(source))
			c := &conv{src: source, hl: hl}
			out = append(out, c.blocks(doc)...)
		}
	}
	return out
}

type conv struct {
	src []byte
	hl  Highlighter
}

func (c *conv) blocks(parent ast.Node) []Block {
	var out []Block
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if b, ok := c.block(n); ok {
			out = append(out, b)
		}
	}
	return out
}

func (c *conv) lines(n ast.Node) string {
	var b bytes.Buffer
	ls := n.Lines()
	for i := 0; i < ls.Len(); i++ {
		s := ls.At(i)
		b.Write(s.Value(c.src))
	}
	return b.String()
}

func (c *conv) block(n ast.Node) (Block, bool) {
	switch x := n.(type) {
	case *ast.Heading:
		return Block{T: "h", Level: x.Level, Inl: c.textInlines(x)}, true
	case *ast.Paragraph:
		return Block{T: "p", Inl: c.textInlines(x)}, true
	case *ast.TextBlock:
		return Block{T: "p", Inl: c.textInlines(x)}, true
	case *ast.ThematicBreak:
		return Block{T: "hr"}, true
	case *ast.FencedCodeBlock:
		lang := ""
		if x.Info != nil {
			lang = strings.ToLower(string(x.Language(c.src)))
		}
		return c.code(lang, c.lines(x)), true
	case *ast.CodeBlock:
		return c.code("", c.lines(x)), true
	case *ast.Blockquote:
		return Block{T: "quote", Blocks: c.blocks(x)}, true
	case *ast.List:
		b := Block{T: "ul"}
		if x.IsOrdered() {
			b.T = "ol"
			b.Start = x.Start
		}
		for it := x.FirstChild(); it != nil; it = it.NextSibling() {
			b.Items = append(b.Items, c.item(it))
		}
		return b, true
	case *east.Table:
		return c.table(x), true
	case *ast.HTMLBlock:
		// 不会出现（已去掉 HTML 块解析器），保险起见当文字
		return Block{T: "p", Inl: []Inline{{T: "text", S: strings.TrimRight(c.lines(x), "\n")}}}, true
	}
	return Block{}, false
}

func (c *conv) code(lang, body string) Block {
	body = strings.TrimSuffix(body, "\n")
	b := Block{T: "code", Lang: lang, Text: body}
	if c.hl != nil {
		if toks := c.hl(lang, body); toks != nil {
			b.Tokens = toks
		}
	}
	return b
}

// item 转列表项：GFM 任务项的勾选框是第一个段落里的第一个行内元素。
func (c *conv) item(n ast.Node) Item {
	var it Item
	if first := n.FirstChild(); first != nil {
		if cb, ok := first.FirstChild().(*east.TaskCheckBox); ok {
			v := cb.IsChecked
			it.Checked = &v
		}
	}
	it.Blocks = c.blocks(n)
	return it
}

func (c *conv) table(t *east.Table) Block {
	b := Block{T: "table"}
	for _, a := range t.Alignments {
		b.Align = append(b.Align, alignName(a))
	}
	for row := t.FirstChild(); row != nil; row = row.NextSibling() {
		var cells [][]Inline
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, nzInl(c.textInlines(cell)))
		}
		if _, ok := row.(*east.TableHeader); ok {
			b.Head = cells
			continue
		}
		b.Rows = append(b.Rows, cells)
	}
	// 每列都要有对齐方式
	for len(b.Align) < len(b.Head) {
		b.Align = append(b.Align, "l")
	}
	return b
}

func alignName(a east.Alignment) string {
	switch a {
	case east.AlignCenter:
		return "c"
	case east.AlignRight:
		return "r"
	}
	return "l"
}

// ---------- 行内 ----------

func (c *conv) inlines(parent ast.Node) []Inline {
	var out []Inline
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		out = append(out, c.inline(n)...)
	}
	return merge(out)
}

// textInlines 是段落、标题、表格单元格的行内内容：在 goldmark 的结果上再补一遍自动链接（见 linkify）。
func (c *conv) textInlines(parent ast.Node) []Inline {
	return linkify(c.inlines(parent))
}

func (c *conv) inline(n ast.Node) []Inline {
	switch x := n.(type) {
	case *ast.Text:
		var out []Inline
		v := x.Segment.Value(c.src)
		s := ""
		if x.IsRaw() {
			s = string(v)
		} else {
			s = resolve(v)
		}
		if s != "" {
			out = append(out, Inline{T: "text", S: s})
		}
		if x.HardLineBreak() {
			out = append(out, Inline{T: "br"})
		} else if x.SoftLineBreak() {
			out = append(out, Inline{T: "text", S: " "})
		}
		return out
	case *ast.String:
		s := string(x.Value)
		if !x.IsRaw() && !x.IsCode() {
			s = resolve(x.Value)
		}
		if s == "" {
			return nil
		}
		return []Inline{{T: "text", S: s}}
	case *ast.CodeSpan:
		var b strings.Builder
		for ch := x.FirstChild(); ch != nil; ch = ch.NextSibling() {
			switch t := ch.(type) {
			case *ast.Text:
				b.Write(t.Segment.Value(c.src))
			case *ast.String:
				b.Write(t.Value)
			}
		}
		return []Inline{{T: "code", S: strings.ReplaceAll(b.String(), "\n", " ")}}
	case *ast.Emphasis:
		t := "i"
		if x.Level >= 2 {
			t = "b"
		}
		return []Inline{{T: t, Inl: c.inlines(x)}}
	case *east.Strikethrough:
		return []Inline{{T: "del", Inl: c.inlines(x)}}
	case *ast.Link:
		href := linkHref(x.Destination)
		inl := c.inlines(x)
		if href == "" {
			return inl
		}
		return []Inline{{T: "a", Href: href, Inl: inl}}
	case *ast.AutoLink:
		label := string(x.Label(c.src))
		url := string(x.URL(c.src))
		if x.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(url), "mailto:") {
			url = "mailto:" + url
		}
		href := linkHref([]byte(url))
		if href == "" {
			return []Inline{{T: "text", S: label}}
		}
		return []Inline{{T: "a", Href: href, Inl: []Inline{{T: "text", S: label}}}}
	case *ast.Image:
		// 不显示图片：降级为替代文字
		alt := plain(c.inlines(x))
		if alt == "" {
			return nil
		}
		return []Inline{{T: "text", S: alt}}
	case *east.TaskCheckBox:
		return nil
	case *ast.RawHTML:
		// 不会出现（已去掉行内 HTML 解析器），保险起见当文字
		var b strings.Builder
		for i := 0; i < x.Segments.Len(); i++ {
			s := x.Segments.At(i)
			b.Write(s.Value(c.src))
		}
		return []Inline{{T: "text", S: b.String()}}
	}
	// 其他（扩展节点等）：取子节点
	if n.HasChildren() {
		return c.inlines(n)
	}
	return nil
}

// merge 合并相邻的文字。
func merge(in []Inline) []Inline {
	var out []Inline
	for _, x := range in {
		if x.T == "text" && len(out) > 0 && out[len(out)-1].T == "text" {
			out[len(out)-1].S += x.S
			continue
		}
		out = append(out, x)
	}
	return out
}

// plain 取行内元素的纯文字。
func plain(in []Inline) string {
	var b strings.Builder
	for _, x := range in {
		switch x.T {
		case "text", "code":
			b.WriteString(x.S)
		case "br":
			b.WriteByte(' ')
		default:
			b.WriteString(plain(x.Inl))
		}
	}
	return b.String()
}

// linkHref 解析链接地址（反斜杠转义、实体引用、百分号编码），只允许 http / https / mailto；其他返回空串。
func linkHref(dest []byte) string {
	u := strings.TrimSpace(string(util.URLEscape(dest, true)))
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "mailto:") {
		if len(u) > len("mailto:") {
			return u
		}
	}
	return ""
}

// resolve 还原文字里的反斜杠转义与实体引用（与 goldmark HTML 渲染器的 Writer.Write 规则一致，但输出原字符而不是 HTML）。
func resolve(source []byte) string {
	var b strings.Builder
	escaped := false
	limit := len(source)
	n := 0
	for i := 0; i < limit; i++ {
		c := source[i]
		if escaped {
			if util.IsPunct(c) {
				b.Write(source[n : i-1])
				n = i
				escaped = false
				continue
			}
		}
		if c == 0 {
			b.Write(source[n:i])
			b.WriteRune(utf8.RuneError)
			n = i + 1
			escaped = false
			continue
		}
		if c == '&' {
			pos := i
			next := i + 1
			if next < limit && source[next] == '#' {
				nnext := next + 1
				if nnext < limit {
					nc := source[nnext]
					if nc == 'x' || nc == 'X' {
						start := nnext + 1
						j, ok := util.ReadWhile(source, [2]int{start, limit}, util.IsHexDecimal)
						if ok && j < limit && source[j] == ';' && j-start < 7 {
							v, _ := strconv.ParseUint(string(source[start:j]), 16, 32)
							b.Write(source[n:pos])
							n = j + 1
							i = j
							b.WriteRune(util.ToValidRune(rune(v)))
							continue
						}
					} else if nc >= '0' && nc <= '9' {
						start := nnext
						j, ok := util.ReadWhile(source, [2]int{start, limit}, util.IsNumeric)
						if ok && j < limit && j-start < 8 && source[j] == ';' {
							v, _ := strconv.ParseUint(string(source[start:j]), 10, 32)
							b.Write(source[n:pos])
							n = j + 1
							i = j
							b.WriteRune(util.ToValidRune(rune(v)))
							continue
						}
					}
				}
			} else {
				start := next
				j, ok := util.ReadWhile(source, [2]int{start, limit}, util.IsAlphaNumeric)
				if ok && j < limit && source[j] == ';' {
					if entity, found := util.LookUpHTML5EntityByName(string(source[start:j])); found {
						b.Write(source[n:pos])
						n = j + 1
						i = j
						b.Write(entity.Characters)
						continue
					}
				}
			}
		}
		if c == '\\' {
			escaped = true
			continue
		}
		escaped = false
	}
	b.Write(source[n:])
	return b.String()
}
