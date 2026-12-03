package scene

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Metrics 是界面字体的度量（docs/desktop.md §4.3），核心排版用它测量文字宽度：
// ASCII 字符查表、中日韩等宽字符用 CJK、其余用 Default；等宽字体每字符 Mono.Char。
// 所有宽度都是 Size 字号下的值，其他字号按比例缩放。
type Metrics struct {
	Font       string    `json:"font"`
	Size       float64   `json:"size"`
	LineHeight float64   `json:"line_height"`
	Ascent     float64   `json:"ascent"`
	Descent    float64   `json:"descent"`
	ASCII      []float64 `json:"ascii"` // 32~126 共 95 个
	CJK        float64   `json:"cjk"`
	Default    float64   `json:"default"`
	Mono       MonoFont  `json:"mono"`
}

// MonoFont 是等宽字体度量。
type MonoFont struct {
	Font string  `json:"font"`
	Char float64 `json:"char"`
}

// Font 是测量用的字体参数。
type Font struct {
	Size float64
	Bold bool
	Mono bool
}

// Helvetica 的 AFM 字宽（千分之一 em），字符 32~126。没有界面度量时（测试、金样）用它，结果确定。
var helvetica = [95]float64{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278, // 空格 ! " # $ % & ' ( ) * + , - . /
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, // 0-9
	278, 278, 584, 584, 584, 556, 1015, // : ; < = > ? @
	667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, // A-M
	722, 778, 667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, // N-Z
	278, 278, 278, 469, 556, 333, // [ \ ] ^ _ `
	556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, // a-m
	556, 556, 556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, // n-z
	334, 260, 334, 584, // { | } ~
}

// DefaultMetrics 返回内置度量（Helvetica 字宽，12 号字）。
func DefaultMetrics() *Metrics {
	m := &Metrics{Font: "Helvetica", Size: 12, LineHeight: 16, Ascent: 11, Descent: 3, CJK: 12, Default: 7.2,
		Mono: MonoFont{Font: "Menlo", Char: 7.22}}
	m.ASCII = make([]float64, 95)
	for i, w := range helvetica {
		m.ASCII[i] = w * 12 / 1000
	}
	return m
}

// ParseMetrics 解析并校验界面传来的度量；缺的字段用内置值补齐。
func ParseMetrics(raw json.RawMessage) (*Metrics, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return DefaultMetrics(), nil
	}
	var m Metrics
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m.normalized()
}

func (m Metrics) normalized() (*Metrics, error) {
	def := DefaultMetrics()
	if m.Size <= 0 || m.Size > 200 {
		if m.Size != 0 {
			return nil, errors.New("metrics.size 不合理")
		}
		m.Size = def.Size
	}
	k := m.Size / def.Size
	if len(m.ASCII) != 95 {
		if len(m.ASCII) != 0 {
			return nil, errors.New("metrics.ascii 应有 95 个数（字符 32~126）")
		}
		m.ASCII = make([]float64, 95)
		for i, w := range def.ASCII {
			m.ASCII[i] = w * k
		}
	} else {
		cp := make([]float64, 95)
		for i, w := range m.ASCII {
			if w < 0 || w > m.Size*4 {
				w = def.ASCII[i] * k
			}
			cp[i] = w
		}
		m.ASCII = cp
	}
	if m.LineHeight <= 0 {
		m.LineHeight = m.Size * 4 / 3
	}
	if m.Ascent <= 0 {
		m.Ascent = m.Size * 0.92
	}
	if m.Descent <= 0 {
		m.Descent = m.Size * 0.25
	}
	if m.CJK <= 0 {
		m.CJK = m.Size
	}
	if m.Default <= 0 {
		m.Default = m.Size * 0.6
	}
	if m.Mono.Char <= 0 {
		m.Mono.Char = m.Size * 0.6
	}
	return &m, nil
}

// IsWide 判断是否是全宽字符（中日韩文字、全角符号、常见表情）。
func IsWide(r rune) bool {
	switch {
	case r < 0x1100:
		return false
	case r <= 0x115F, r == 0x2329, r == 0x232A:
		return true
	case r >= 0x2E80 && r <= 0xA4CF && r != 0x303F:
		return true
	case r >= 0xAC00 && r <= 0xD7A3:
		return true
	case r >= 0xF900 && r <= 0xFAFF:
		return true
	case r >= 0xFE10 && r <= 0xFE19, r >= 0xFE30 && r <= 0xFE6F:
		return true
	case r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6:
		return true
	case r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F900 && r <= 0x1F9FF:
		return true
	case r >= 0x20000 && r <= 0x3FFFD:
		return true
	}
	return false
}

func (m *Metrics) runeWidth(r rune) float64 {
	switch {
	case r >= 32 && r <= 126:
		return m.ASCII[r-32]
	case r == '\t':
		return m.ASCII[0] * 4
	case r < 32 || r == 0x7f || unicode.Is(unicode.Mn, r) || r == 0x200B || r == 0xFEFF:
		return 0
	case IsWide(r):
		return m.CJK
	}
	return m.Default
}

// Width 测量单行文字宽度。
func (m *Metrics) Width(s string, f Font) float64 {
	if f.Size <= 0 {
		f.Size = m.Size
	}
	k := f.Size / m.Size
	if f.Mono {
		n := 0.0
		for _, r := range s {
			if IsWide(r) {
				n += 2
			} else if r >= 32 && r != 0x7f {
				n++
			}
		}
		return n * m.Mono.Char * k
	}
	w := 0.0
	for _, r := range s {
		w += m.runeWidth(r)
	}
	w *= k
	if f.Bold {
		w *= 1.06
	}
	return w
}

// TextWidth 测量多行文字中最宽一行的宽度。
func (m *Metrics) TextWidth(s string, f Font) float64 {
	w := 0.0
	for _, l := range Lines(s) {
		w = max(w, m.Width(l, f))
	}
	return w
}

// LineH 返回某字号下的行高。
func (m *Metrics) LineH(size float64) float64 { return m.LineHeight * size / m.Size }

// AscentAt 返回某字号下的上伸高度。
func (m *Metrics) AscentAt(size float64) float64 { return m.Ascent * size / m.Size }

// DescentAt 返回某字号下的下伸高度。
func (m *Metrics) DescentAt(size float64) float64 { return m.Descent * size / m.Size }

// TextHeight 多行文字的总高度。
func (m *Metrics) TextHeight(s string, size float64) float64 {
	return float64(len(Lines(s))) * m.LineH(size)
}

// Truncate 把单行文字截到 maxW 以内，超出时末尾加省略号。
func (m *Metrics) Truncate(s string, f Font, maxW float64) string {
	if maxW <= 0 || m.Width(s, f) <= maxW {
		return s
	}
	ell := "…"
	ew := m.Width(ell, f)
	if ew >= maxW {
		return ""
	}
	w := 0.0
	k := f.Size / m.Size
	if f.Size <= 0 {
		k = 1
	}
	for i, r := range s {
		var rw float64
		if f.Mono {
			rw = m.Mono.Char * k
			if IsWide(r) {
				rw *= 2
			}
		} else {
			rw = m.runeWidth(r) * k
			if f.Bold {
				rw *= 1.06
			}
		}
		if w+rw+ew > maxW {
			return strings.TrimRight(s[:i], " ") + ell
		}
		w += rw
	}
	return s
}

// Wrap 按 maxW 折行：英文按单词、中日韩按字；单个超长单词按字符截断折行。保留原有的 \n。
func (m *Metrics) Wrap(s string, f Font, maxW float64) []string {
	var out []string
	for _, line := range Lines(s) {
		if maxW <= 0 || m.Width(line, f) <= maxW {
			out = append(out, line)
			continue
		}
		out = append(out, m.wrapLine(line, f, maxW)...)
	}
	return out
}

func (m *Metrics) wrapLine(line string, f Font, maxW float64) []string {
	// 切成「片」：连续的非空白非宽字符为一个单词，宽字符各自成片，空白单独成片
	var pieces []string
	start := -1
	for i, r := range line {
		switch {
		case unicode.IsSpace(r):
			if start >= 0 {
				pieces = append(pieces, line[start:i])
				start = -1
			}
			pieces = append(pieces, string(r))
		case IsWide(r):
			if start >= 0 {
				pieces = append(pieces, line[start:i])
				start = -1
			}
			pieces = append(pieces, string(r))
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		pieces = append(pieces, line[start:])
	}
	var out []string
	cur := ""
	for _, p := range pieces {
		if cur == "" && strings.TrimSpace(p) == "" {
			continue
		}
		if m.Width(cur+p, f) <= maxW {
			cur += p
			continue
		}
		if strings.TrimSpace(p) == "" {
			out = append(out, strings.TrimRight(cur, " "))
			cur = ""
			continue
		}
		if cur != "" {
			out = append(out, strings.TrimRight(cur, " "))
			cur = ""
		}
		// 单个片段比一行还宽：按字符硬折
		for m.Width(p, f) > maxW {
			cut := 0
			w := 0.0
			for i, r := range p {
				rw := m.Width(string(r), f)
				if w+rw > maxW && i > 0 {
					break
				}
				w += rw
				cut = i + utf8.RuneLen(r)
			}
			if cut <= 0 || cut >= len(p) {
				break
			}
			out = append(out, p[:cut])
			p = p[cut:]
		}
		cur = p
	}
	if strings.TrimSpace(cur) != "" || len(out) == 0 {
		out = append(out, strings.TrimRight(cur, " "))
	}
	return out
}

// Baseline 把文字的定位点 y 换算成第一行的字母基线（多行文字按整体对齐）。
func (m *Metrics) Baseline(y float64, base string, size float64, lines int) float64 {
	if lines < 1 {
		lines = 1
	}
	asc, desc, lh := m.AscentAt(size), m.DescentAt(size), m.LineH(size)
	// 每行的字身高度 asc+desc 放在行高中间
	pad := (lh - asc - desc) / 2
	total := lh * float64(lines)
	switch base {
	case "top":
		return y + pad + asc
	case "middle":
		return y - total/2 + pad + asc
	case "bottom":
		return y - total + pad + asc
	}
	return y
}

// TextBox 估算文字的外框（未旋转）：左上角与宽高。
func (m *Metrics) TextBox(t *Text) (x, y, w, h float64) {
	lines := Lines(t.S)
	f := Font{Size: t.Size, Bold: t.Weight >= 600, Mono: t.Font == "mono"}
	for _, l := range lines {
		lw := m.Width(l, f)
		if t.MaxW > 0 {
			lw = min(lw, t.MaxW)
		}
		w = max(w, lw)
	}
	lh := m.LineH(t.Size)
	h = lh * float64(len(lines))
	b := m.Baseline(t.Y, t.Baseline, t.Size, len(lines))
	pad := (lh - m.AscentAt(t.Size) - m.DescentAt(t.Size)) / 2
	y = b - m.AscentAt(t.Size) - pad
	switch t.Anchor {
	case "middle":
		x = t.X - w/2
	case "end":
		x = t.X - w
	default:
		x = t.X
	}
	return
}
