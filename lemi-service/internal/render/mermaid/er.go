package mermaid

import (
	"math"
	"regexp"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/layout"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type erAttr struct {
	typ, name, keys, comment string
}

type erEntity struct {
	id, label string
	attrs     []erAttr
}

type erRel struct {
	a, b       string
	ca, cb     string // 基数：one zeroOne many0 many1
	identified bool   // -- 实线；.. 虚线
	label      string
}

var (
	erRelRe   = regexp.MustCompile(`^(\S+?)\s*(\|o|\|\||\}o|\}\||o\||o\{|\|\{)(--|\.\.)(o\||\|\||o\{|\|\{|\|o|\}o|\}\|)\s*(\S+)\s*(?::\s*(.*))?$`)
	erWordRe  = regexp.MustCompile(`(?i)^(\S+)\s+(one or zero|zero or one|one or more|one or many|many\(1\)|1\+|zero or more|zero or many|many\(0\)|0\+|only one|1)\s+(optionally to|to)\s+(one or zero|zero or one|one or more|one or many|many\(1\)|1\+|zero or more|zero or many|many\(0\)|0\+|only one|1)\s+(\S+)\s*(?::\s*(.*))?$`)
	erEntRe   = regexp.MustCompile(`^([^\s\[{]+)\s*(?:\[\s*"?([^"\]]*)"?\s*\])?\s*\{\s*(\})?$`)
	erAliasRe = regexp.MustCompile(`^([^\s\[{]+)\s*\[\s*"?([^"\]]*)"?\s*\]$`)
)

func erCard(tok string) string {
	switch strings.ToLower(tok) {
	case "|o", "o|", "one or zero", "zero or one":
		return "zeroOne"
	case "||", "only one", "1":
		return "one"
	case "}o", "o{", "zero or more", "zero or many", "many(0)", "0+":
		return "many0"
	case "}|", "|{", "one or more", "one or many", "many(1)", "1+":
		return "many1"
	}
	return "one"
}

type erModel struct {
	dir   string
	ents  map[string]*erEntity
	order []string
	rels  []erRel
}

func (m *erModel) entity(id string) *erEntity {
	id = unquote(id)
	if e, ok := m.ents[id]; ok {
		return e
	}
	e := &erEntity{id: id, label: id}
	m.ents[id] = e
	m.order = append(m.order, id)
	return e
}

func renderER(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	m := &erModel{dir: "TB", ents: map[string]*erEntity{}}
	var cur *erEntity
	curNo := 0
	for _, l := range lines[1:] {
		s := l.s
		if cur != nil {
			if s == "}" {
				cur = nil
				continue
			}
			a, ok := parseERAttr(s)
			if !ok {
				return nil, &Error{Line: l.no, Message: "无法识别的属性：" + s}
			}
			cur.attrs = append(cur.attrs, a)
			continue
		}
		if rest, ok := hasKeyword(s, "direction"); ok {
			switch d := strings.ToUpper(rest); d {
			case "TB", "TD", "BT", "LR", "RL":
				m.dir = d
			}
			continue
		}
		if strings.HasPrefix(s, "accTitle") || strings.HasPrefix(s, "accDescr") || strings.HasPrefix(s, "title") {
			continue
		}
		if mm := erEntRe.FindStringSubmatch(s); mm != nil {
			e := m.entity(mm[1])
			if mm[2] != "" {
				e.label = cleanLabel(mm[2])
			}
			if mm[3] == "" {
				cur = e
				curNo = l.no
			}
			continue
		}
		if mm := erRelRe.FindStringSubmatch(s); mm != nil {
			m.entity(mm[1])
			m.entity(mm[5])
			m.rels = append(m.rels, erRel{a: unquote(mm[1]), b: unquote(mm[5]), ca: erCard(mm[2]), cb: erCard(mm[4]), identified: mm[3] == "--", label: cleanLabel(mm[6])})
			continue
		}
		if mm := erWordRe.FindStringSubmatch(s); mm != nil {
			m.entity(mm[1])
			m.entity(mm[5])
			m.rels = append(m.rels, erRel{a: unquote(mm[1]), b: unquote(mm[5]), ca: erCard(mm[2]), cb: erCard(mm[4]), identified: strings.EqualFold(mm[3], "to"), label: cleanLabel(mm[6])})
			continue
		}
		if mm := erAliasRe.FindStringSubmatch(s); mm != nil {
			e := m.entity(mm[1])
			e.label = cleanLabel(mm[2])
			continue
		}
		if !strings.ContainsAny(s, " \t{}:|") {
			m.entity(s)
			continue
		}
		return nil, &Error{Line: l.no, Message: "无法识别：" + s}
	}
	if cur != nil {
		return nil, &Error{Line: curNo, Message: "实体 " + cur.id + " 的属性块缺少 }"}
	}
	if len(m.order) == 0 {
		return nil, &Error{Line: lines[0].no, Message: "ER 图里没有实体"}
	}
	return m.render(c), nil
}

// parseERAttr 解析属性行：类型 名称 [PK, FK, UK] ["注释"]。
func parseERAttr(s string) (erAttr, bool) {
	var a erAttr
	if i := strings.IndexByte(s, '"'); i >= 0 {
		j := strings.LastIndexByte(s, '"')
		if j > i {
			a.comment = cleanLabel(s[i+1 : j])
		}
		s = strings.TrimSpace(s[:i])
	}
	f := strings.Fields(s)
	if len(f) < 2 {
		return a, false
	}
	a.typ, a.name = f[0], f[1]
	if len(f) > 2 {
		var keys []string
		for _, k := range strings.Split(strings.Join(f[2:], ""), ",") {
			k = strings.ToUpper(strings.TrimSpace(k))
			switch k {
			case "PK", "FK", "UK":
				keys = append(keys, k)
			case "":
			default:
				return a, false
			}
		}
		a.keys = strings.Join(keys, ", ")
	}
	a.typ = generic(a.typ)
	return a, true
}

const (
	erHeadH = 32.0
	erRowH  = 22.0
)

type erBox struct {
	e    *erEntity
	w, h float64
	cols [4]float64 // 类型、名称、键、注释列宽
	name string
}

func (m *erModel) render(c *ctx) *scene.Scene {
	th := c.th
	d := th.Diagram
	fh := scene.Font{Size: 14, Bold: true}
	fa := scene.Font{Size: 12}
	boxes := map[string]*erBox{}
	g := &layout.Graph{Dir: m.dir, NodeSep: 60, RankSep: 70, ClusterPad: 12}
	for _, id := range m.order {
		e := m.ents[id]
		bx := &erBox{e: e, name: e.label}
		nw, _ := c.textBox(bx.name, fh)
		for _, a := range e.attrs {
			bx.cols[0] = math.Max(bx.cols[0], th.M.Width(a.typ, fa))
			bx.cols[1] = math.Max(bx.cols[1], th.M.Width(a.name, fa))
			bx.cols[2] = math.Max(bx.cols[2], th.M.Width(a.keys, fa))
			bx.cols[3] = math.Max(bx.cols[3], th.M.Width(a.comment, fa))
		}
		total := 0.0
		for k, cw := range bx.cols {
			if cw > 0 || k < 2 {
				bx.cols[k] = cw + 20
				total += bx.cols[k]
			}
		}
		if len(e.attrs) == 0 {
			bx.w = math.Max(nw+40, 100)
			bx.h = 56
		} else {
			bx.w = math.Max(nw+40, total)
			bx.h = erHeadH + float64(len(e.attrs))*erRowH
			// 多出来的宽度给名称列
			if extra := bx.w - total; extra > 0 {
				bx.cols[1] += extra
			}
		}
		boxes[id] = bx
		g.Nodes = append(g.Nodes, layout.Node{ID: id, W: bx.w, H: bx.h})
	}
	for _, r := range m.rels {
		le := layout.Edge{From: r.a, To: r.b}
		if r.label != "" {
			w, h := c.textBox(r.label, scene.Font{Size: 12})
			le.LabelW, le.LabelH = w+8, h+4
		}
		g.Edges = append(g.Edges, le)
	}
	res := layout.Layout(g)
	if compactSpacing(g, res) {
		res = layout.Layout(g)
	}
	b := scene.New(0, 0, "")
	// 关系线
	type lbl struct {
		x, y float64
		s    string
	}
	var labels []lbl
	for i, r := range m.rels {
		rt := res.Edges[i]
		if len(rt.Points) < 2 {
			continue
		}
		var pts []pt
		if rt.Loop {
			pts = rt.Points
		} else {
			ra, rb := res.Nodes[r.a], res.Nodes[r.b]
			sa := &shape{kind: "rect", cx: ra.CX(), cy: ra.CY(), w: ra.W, h: ra.H}
			sb := &shape{kind: "rect", cx: rb.CX(), cy: rb.CY(), w: rb.W, h: rb.H}
			pts = clipRoute(rt.Points, sa, sb)
		}
		var dash []float64
		if !r.identified {
			dash = []float64{5, 4}
		}
		pd := basis(pts)
		b.Add(&scene.Path{D: pd, Stroke: d.Line, SW: 1.4, Dash: dash})
		n := len(pts)
		erMarker(b, r.ca, pts[0], pts[1], d.Line, th.Bg)
		erMarker(b, r.cb, pts[n-1], pts[n-2], d.Line, th.Bg)
		if rt.HasLabel && r.label != "" {
			lp := nearestOnPath(pd, rt.Label)
			labels = append(labels, lbl{lp[0], lp[1], r.label})
		}
	}
	for _, l := range labels {
		c.labelBox(b, l.x, l.y, l.s, 12, d.EdgeText, d.EdgeLabelBg)
	}
	// 实体
	for _, id := range m.order {
		bx := boxes[id]
		rc, ok := res.Nodes[id]
		if !ok {
			continue
		}
		x0, y0 := rc.X, rc.Y
		if len(bx.e.attrs) == 0 {
			b.Add(&scene.Rect{X: x0, Y: y0, W: bx.w, H: bx.h, Fill: d.EntityHeader, Stroke: d.EntityStroke, SW: 1.2})
			b.Add(text(x0+bx.w/2, y0+bx.h/2, bx.name, 14, d.NodeText, "middle", "middle", true))
			continue
		}
		b.Add(&scene.Rect{X: x0, Y: y0, W: bx.w, H: erHeadH, Fill: d.EntityHeader})
		b.Add(text(x0+bx.w/2, y0+erHeadH/2, bx.name, 14, d.NodeText, "middle", "middle", true))
		for k, a := range bx.e.attrs {
			ry := y0 + erHeadH + float64(k)*erRowH
			fill := d.RowOdd
			if k%2 == 1 {
				fill = d.RowEven
			}
			b.Add(&scene.Rect{X: x0, Y: ry, W: bx.w, H: erRowH, Fill: fill})
			cx := x0
			vals := [4]string{a.typ, a.name, a.keys, a.comment}
			for ci, cw := range bx.cols {
				if cw == 0 {
					continue
				}
				if vals[ci] != "" {
					col := d.NodeText
					if ci == 0 || ci == 3 {
						col = d.Muted
					}
					b.Add(&scene.Text{X: cx + 10, Y: ry + erRowH/2, S: vals[ci], Size: 12, Color: col, Baseline: "middle", Weight: boolWeight(ci == 2)})
				}
				if ci > 0 {
					b.Add(&scene.Line{X1: cx, Y1: ry, X2: cx, Y2: ry + erRowH, Stroke: scene.Alpha(d.EntityStroke, 0.35), SW: 1})
				}
				cx += cw
			}
		}
		b.Add(&scene.Line{X1: x0, Y1: y0 + erHeadH, X2: x0 + bx.w, Y2: y0 + erHeadH, Stroke: d.EntityStroke, SW: 1})
		b.Add(&scene.Rect{X: x0, Y: y0, W: bx.w, H: bx.h, Stroke: d.EntityStroke, SW: 1.2})
	}
	return c.finish(b.Items, res.W, res.H, b.Tips)
}

// erMarker 在连线端点画 ER 基数符号（鸟足表示法）：tip 在实体边框上，from 是线上靠外的一点。
func erMarker(sc *scene.Scene, kind string, tip, from pt, color, bg string) {
	ux, uy := unit(from, tip)
	nx, ny := -uy, ux
	at := func(back, side float64) pt { return pt{tip[0] - ux*back + nx*side, tip[1] - uy*back + ny*side} }
	bar := func(back float64) {
		a, b := at(back, 7), at(back, -7)
		sc.Add(&scene.Line{X1: a[0], Y1: a[1], X2: b[0], Y2: b[1], Stroke: color, SW: 1.4})
	}
	circle := func(back float64) {
		p := at(back, 0)
		sc.Add(&scene.Circle{CX: p[0], CY: p[1], R: 4.5, Fill: bg, Stroke: color, SW: 1.4})
	}
	crow := func() {
		a := at(13, 0)
		for _, side := range []float64{-7, 0, 7} {
			b := at(0, side)
			sc.Add(&scene.Line{X1: a[0], Y1: a[1], X2: b[0], Y2: b[1], Stroke: color, SW: 1.4})
		}
	}
	switch kind {
	case "one":
		bar(7)
		bar(13)
	case "zeroOne":
		bar(7)
		circle(18)
	case "many0":
		crow()
		circle(19)
	case "many1":
		crow()
		bar(17)
	}
}
