package lang

import (
	"strings"
	"unicode/utf8"
)

// 一个小型的 Wadler 式排版器：格式化器先把代码描述成文档（文字、软换行、强制换行、缩进、对齐、组、填充），
// 再按行宽决定组是排成一行还是展开。组放得下就整组排一行，放不下组里的软换行全部换行；填充只在放不下时换行。

type doc interface{}

type dText struct {
	s     string
	w     int  // 显示宽度（最后一行）
	multi bool // 含换行（多行块注释）
	fw    int  // 第一行宽度
}

type dLine struct{ flat string } // 排一行时输出 flat（" " 或 ""），展开时换行

type dHard struct{} // 强制换行

type dNest struct {
	n int
	d doc
}

type dAlign struct{ d doc } // 缩进到当前列

type dGroup struct{ d doc }

type dCat []doc

type dFill struct {
	items []doc
	sep   doc // 分隔（通常是 "," + 软换行）
}

type fillRest struct {
	items []doc
	sep   doc
}

// dIfFits：flat 排一行放得下就用它，否则按展开方式输出 alt。
type dIfFits struct {
	flat doc
	alt  doc
}

var (
	line     = dLine{flat: " "}
	softline = dLine{flat: ""}
	hard     = dHard{}
)

func text(s string) doc {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		first := s
		if j := strings.IndexByte(s, '\n'); j >= 0 {
			first = s[:j]
		}
		return dText{s: s, w: dispWidth(s[i+1:]), multi: true, fw: dispWidth(first)}
	}
	w := dispWidth(s)
	return dText{s: s, w: w, fw: w}
}

func cat(ds ...doc) doc { return dCat(ds) }

func nest(n int, d doc) doc { return dNest{n, d} }

func group(d doc) doc { return dGroup{d} }

func align(d doc) doc { return dAlign{d} }

// join 用分隔把文档连起来。
func join(items []doc, sep doc) doc {
	out := make(dCat, 0, len(items)*2)
	for i, it := range items {
		if i > 0 {
			out = append(out, sep)
		}
		out = append(out, it)
	}
	return out
}

func dispWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c == '\t' {
				w += 4
			} else {
				w++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if wideRune(r) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func wideRune(r rune) bool {
	switch {
	case r < 0x1100:
		return false
	case r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF && r != 0x303F, r >= 0xAC00 && r <= 0xD7A3, r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE30 && r <= 0xFE4F, r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6, r >= 0x1F300 && r <= 0x1F64F,
		r >= 0x1F900 && r <= 0x1F9FF, r >= 0x20000 && r <= 0x3FFFD:
		return true
	}
	return false
}

type pcmd struct {
	ind  int
	flat bool
	d    doc
}

type printer struct {
	width     int
	buf       []byte
	col       int
	lineEmpty bool // 当前行还没有内容（缩进先不写）
	pending   int  // 当前行的缩进
	stack     []pcmd
}

// renderDoc 按行宽排版文档。行首不会出现多余空格，不会产生空行，行尾空白会去掉。
func renderDoc(d doc, width int) string {
	p := &printer{width: width, lineEmpty: true}
	p.stack = append(p.stack, pcmd{0, false, d})
	for len(p.stack) > 0 {
		c := p.stack[len(p.stack)-1]
		p.stack = p.stack[:len(p.stack)-1]
		p.step(c)
	}
	return strings.TrimRight(string(p.buf), " \t")
}

func (p *printer) writeText(t dText) {
	if t.s == "" {
		return
	}
	if p.lineEmpty {
		for i := 0; i < p.pending; i++ {
			p.buf = append(p.buf, ' ')
		}
		p.col = p.pending
		p.lineEmpty = false
	}
	p.buf = append(p.buf, t.s...)
	if t.multi {
		p.col = t.w
	} else {
		p.col += t.w
	}
}

func (p *printer) newline(ind int) {
	if p.lineEmpty {
		p.pending = ind
		return
	}
	n := len(p.buf)
	for n > 0 && (p.buf[n-1] == ' ' || p.buf[n-1] == '\t') {
		n--
	}
	p.buf = append(p.buf[:n], '\n')
	p.lineEmpty = true
	p.pending = ind
	p.col = ind
}

func (p *printer) curCol() int {
	if p.lineEmpty {
		return p.pending
	}
	return p.col
}

func (p *printer) push(c pcmd) { p.stack = append(p.stack, c) }

func (p *printer) step(c pcmd) {
	switch x := c.d.(type) {
	case nil:
	case dText:
		p.writeText(x)
	case string:
		p.writeText(text(x).(dText))
	case dLine:
		if c.flat {
			if !p.lineEmpty && x.flat != "" {
				p.buf = append(p.buf, x.flat...)
				p.col += len(x.flat)
			}
		} else {
			p.newline(c.ind)
		}
	case dHard:
		p.newline(c.ind)
	case dNest:
		p.push(pcmd{c.ind + x.n, c.flat, x.d})
	case dAlign:
		p.push(pcmd{p.curCol(), c.flat, x.d})
	case dGroup:
		if c.flat {
			p.push(pcmd{c.ind, true, x.d})
			return
		}
		flat := pcmd{c.ind, true, x.d}
		if p.fits(flat) {
			p.push(flat)
		} else {
			p.push(pcmd{c.ind, false, x.d})
		}
	case dCat:
		for i := len(x) - 1; i >= 0; i-- {
			p.push(pcmd{c.ind, c.flat, x[i]})
		}
	case dIfFits:
		flat := pcmd{c.ind, true, x.flat}
		if c.flat || p.fits(flat) {
			p.push(flat)
		} else {
			p.push(pcmd{c.ind, false, x.alt})
		}
	case dFill:
		if len(x.items) == 0 {
			return
		}
		if c.flat {
			p.push(pcmd{c.ind, true, join(x.items, x.sep)})
			return
		}
		p.push(pcmd{c.ind, false, fillRest{x.items[1:], x.sep}})
		p.push(pcmd{c.ind, false, x.items[0]})
	case fillRest:
		if len(x.items) == 0 {
			return
		}
		next := x.items[0]
		p.push(pcmd{c.ind, false, fillRest{x.items[1:], x.sep}})
		// 下一项连同分隔排一行放得下就不换行
		if p.fitsOnly(cat(x.sep, next)) {
			p.push(pcmd{c.ind, false, next})
			p.push(pcmd{c.ind, true, x.sep})
		} else {
			p.push(pcmd{c.ind, false, next})
			p.push(pcmd{c.ind, false, x.sep})
		}
	}
}

// fits 判断把 first 排成一行后，到下一个换行点之前是否超出行宽（会接着看栈里后面的内容）。
func (p *printer) fits(first pcmd) bool {
	rem := p.width - p.curCol()
	local := []pcmd{first}
	si := len(p.stack) - 1
	for steps := 0; steps < 100000; steps++ {
		if rem < 0 {
			return false
		}
		var c pcmd
		if len(local) > 0 {
			c = local[len(local)-1]
			local = local[:len(local)-1]
		} else {
			if si < 0 {
				return true
			}
			c = p.stack[si]
			si--
		}
		switch x := c.d.(type) {
		case dText:
			if x.multi {
				if c.flat {
					return false
				}
				return rem-x.fw >= 0
			}
			rem -= x.w
		case string:
			rem -= dispWidth(x)
		case dLine:
			if !c.flat {
				return true
			}
			rem -= len(x.flat)
		case dHard:
			if c.flat {
				return false
			}
			return true
		case dNest:
			local = append(local, pcmd{c.ind + x.n, c.flat, x.d})
		case dAlign:
			local = append(local, pcmd{c.ind, c.flat, x.d})
		case dGroup:
			// 栈里后面的组按展开估计：只要它自己里面有换行点，就在那里停
			local = append(local, pcmd{c.ind, c.flat, x.d})
		case dCat:
			for i := len(x) - 1; i >= 0; i-- {
				local = append(local, pcmd{c.ind, c.flat, x[i]})
			}
		case dIfFits:
			if c.flat {
				local = append(local, pcmd{c.ind, true, x.flat})
			} else {
				local = append(local, pcmd{c.ind, false, x.alt})
			}
		case dFill:
			if c.flat {
				local = append(local, pcmd{c.ind, true, join(x.items, x.sep)})
			} else if len(x.items) > 0 {
				local = append(local, pcmd{c.ind, false, x.items[0]})
			}
		case fillRest:
			if len(x.items) > 0 {
				local = append(local, pcmd{c.ind, false, cat(x.sep, x.items[0])})
			}
		}
	}
	return false
}

// fitsOnly 只看 d 本身排成一行是否放得下（不看后面的内容）。
func (p *printer) fitsOnly(d doc) bool {
	w, ok := flatWidth(d, p.width)
	return ok && p.curCol()+w <= p.width
}

// flatWidth 计算文档排成一行的宽度；含强制换行或多行文字时返回 false。
func flatWidth(d doc, limit int) (int, bool) {
	w := 0
	var walk func(d doc) bool
	walk = func(d doc) bool {
		if w > limit*4 {
			return false
		}
		switch x := d.(type) {
		case nil:
		case dText:
			if x.multi {
				return false
			}
			w += x.w
		case string:
			w += dispWidth(x)
		case dLine:
			w += len(x.flat)
		case dHard:
			return false
		case dNest:
			return walk(x.d)
		case dAlign:
			return walk(x.d)
		case dGroup:
			return walk(x.d)
		case dCat:
			for _, c := range x {
				if !walk(c) {
					return false
				}
			}
		case dFill:
			return walk(join(x.items, x.sep))
		case fillRest:
			return walk(join(x.items, x.sep))
		case dIfFits:
			return walk(x.flat)
		}
		return true
	}
	ok := walk(d)
	return w, ok
}
