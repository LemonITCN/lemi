package mermaid

import (
	"math"
	"regexp"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/layout"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type stNode struct {
	id, label string
	desc      []string
	kind      string // state start end fork join choice composite
	parent    string
	note      *stNote
	classes   []string
	order     int
}

type stNote struct {
	side string // left right
	text string
}

type stEdge struct {
	from, to, label string
}

var (
	stTransRe = regexp.MustCompile(`^(\S+?)\s*-->\s*(\S+?)\s*(?::\s*(.*))?$`)
	stAsRe    = regexp.MustCompile(`^state\s+"([^"]*)"\s+as\s+([^\s{]+)\s*(\{)?$`)
	stAs2Re   = regexp.MustCompile(`^state\s+([^\s{"]+)\s+as\s+"([^"]*)"\s*(\{)?$`)
	stTypeRe  = regexp.MustCompile(`^state\s+([^\s{]+)\s*<<\s*(fork|join|choice)\s*>>$`)
	stDeclRe  = regexp.MustCompile(`^state\s+([^\s{]+)\s*(\{)?$`)
	stNoteRe  = regexp.MustCompile(`(?i)^note\s+(left|right)\s+of\s+(\S+?)\s*(?::\s*(.*))?$`)
	stDescRe  = regexp.MustCompile(`^([^\s:]+)\s*:\s*(.*)$`)
)

type stModel struct {
	dir      string
	nodes    map[string]*stNode
	order    []string
	edges    []stEdge
	stack    []string
	classDef map[string]map[string]string
}

func (m *stModel) scope() string {
	if len(m.stack) == 0 {
		return ""
	}
	return m.stack[len(m.stack)-1]
}

// ref 取（必要时创建）状态；[*] 按所在作用域区分起点与终点。
func (m *stModel) ref(raw string, source bool) *stNode {
	id := raw
	var classes []string
	if i := strings.Index(id, ":::"); i > 0 {
		classes = append(classes, id[i+3:])
		id = id[:i]
	}
	kind := "state"
	if id == "[*]" {
		if source {
			id, kind = "[*]start@"+m.scope(), "start"
		} else {
			id, kind = "[*]end@"+m.scope(), "end"
		}
	}
	n := m.nodes[id]
	if n == nil {
		n = &stNode{id: id, label: id, kind: kind, parent: m.scope(), order: len(m.order)}
		m.nodes[id] = n
		m.order = append(m.order, id)
	}
	n.classes = append(n.classes, classes...)
	return n
}

func renderState(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	m := &stModel{dir: "TB", nodes: map[string]*stNode{}, classDef: map[string]map[string]string{}}
	var note *stNote
	var noteLines []string
	noteNo := 0
	stackNo := []int{}
	for _, l := range lines[1:] {
		s := l.s
		if note != nil {
			if strings.EqualFold(s, "end note") {
				note.text = cleanLabel(strings.Join(noteLines, "\n"))
				note, noteLines = nil, nil
				continue
			}
			noteLines = append(noteLines, s)
			continue
		}
		if s == "}" {
			if len(m.stack) == 0 {
				return nil, &Error{Line: l.no, Message: "多余的 }"}
			}
			m.stack = m.stack[:len(m.stack)-1]
			stackNo = stackNo[:len(stackNo)-1]
			continue
		}
		if rest, ok := hasKeyword(s, "direction"); ok {
			switch d := strings.ToUpper(rest); d {
			case "TB", "TD", "BT", "LR", "RL":
				m.dir = d
			}
			continue
		}
		if s == "--" || strings.HasPrefix(s, "hide ") || strings.HasPrefix(s, "scale ") || strings.HasPrefix(s, "accTitle") || strings.HasPrefix(s, "accDescr") {
			continue
		}
		if rest, ok := hasKeyword(s, "classDef"); ok {
			name, body, _ := strings.Cut(rest, " ")
			m.classDef[name] = parseStyle(body)
			continue
		}
		if rest, ok := hasKeyword(s, "class"); ok {
			ids, cls, _ := strings.Cut(rest, " ")
			for _, id := range strings.Split(ids, ",") {
				if id = strings.TrimSpace(id); id != "" {
					n := m.ref(id, true)
					n.classes = append(n.classes, strings.TrimSpace(cls))
				}
			}
			continue
		}
		open := func(n *stNode) {
			n.kind = "composite"
			m.stack = append(m.stack, n.id)
			stackNo = append(stackNo, l.no)
		}
		if mm := stAsRe.FindStringSubmatch(s); mm != nil {
			n := m.ref(mm[2], true)
			n.label = cleanLabel(mm[1])
			if mm[3] == "{" {
				open(n)
			}
			continue
		}
		if mm := stAs2Re.FindStringSubmatch(s); mm != nil {
			n := m.ref(mm[1], true)
			n.label = cleanLabel(mm[2])
			if mm[3] == "{" {
				open(n)
			}
			continue
		}
		if mm := stTypeRe.FindStringSubmatch(s); mm != nil {
			n := m.ref(mm[1], true)
			n.kind = strings.ToLower(mm[2])
			continue
		}
		if mm := stDeclRe.FindStringSubmatch(s); mm != nil {
			n := m.ref(mm[1], true)
			if mm[2] == "{" {
				open(n)
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(s), "note ") {
			mm := stNoteRe.FindStringSubmatch(s)
			if mm == nil {
				return nil, &Error{Line: l.no, Message: "注释写法应为 note left of / right of 状态 : 文字"}
			}
			n := m.ref(mm[2], true)
			n.note = &stNote{side: strings.ToLower(mm[1])}
			if strings.Contains(s, ":") {
				n.note.text = cleanLabel(mm[3])
			} else {
				note = n.note
				noteNo = l.no
			}
			continue
		}
		if mm := stTransRe.FindStringSubmatch(s); mm != nil {
			a := m.ref(mm[1], true)
			b := m.ref(mm[2], false)
			m.edges = append(m.edges, stEdge{from: a.id, to: b.id, label: cleanLabel(mm[3])})
			continue
		}
		if mm := stDescRe.FindStringSubmatch(s); mm != nil {
			n := m.ref(mm[1], true)
			if d := cleanLabel(mm[2]); d != "" {
				n.desc = append(n.desc, d)
			}
			continue
		}
		if !strings.ContainsAny(s, " \t") {
			m.ref(s, true)
			continue
		}
		return nil, &Error{Line: l.no, Message: "无法识别：" + s}
	}
	if note != nil {
		return nil, &Error{Line: noteNo, Message: "注释缺少 end note"}
	}
	if len(m.stack) > 0 {
		return nil, &Error{Line: stackNo[len(stackNo)-1], Message: "复合状态 " + m.stack[len(m.stack)-1] + " 缺少 }"}
	}
	if len(m.order) == 0 {
		return nil, &Error{Line: lines[0].no, Message: "状态图里没有状态"}
	}
	return m.render(c), nil
}

type stBox struct {
	w, h         float64 // 状态本身
	lw, lh       float64 // 布局用的整体（含注释）
	label, desc  string
	noteW, noteH float64
	noteText     string
	style        style
}

func (m *stModel) render(c *ctx) *scene.Scene {
	th := c.th
	d := th.Diagram
	horiz := m.dir == "LR" || m.dir == "RL"
	g := &layout.Graph{Dir: m.dir, NodeSep: 50, RankSep: 50, ClusterPad: 14}
	boxes := map[string]*stBox{}
	fn := scene.Font{Size: 14}
	fd := scene.Font{Size: 12}
	for _, id := range m.order {
		n := m.nodes[id]
		if n.kind == "composite" {
			tw, tht := c.textBox(n.label, scene.Font{Size: 13, Bold: true})
			g.Clusters = append(g.Clusters, layout.Cluster{ID: id, Parent: n.parent, LabelW: tw + 16, LabelH: tht + 8})
			continue
		}
		bx := &stBox{style: style{fill: d.NodeFill, stroke: d.NodeStroke, color: d.NodeText, sw: 1.2}}
		for _, cl := range n.classes {
			if st, ok := m.classDef[cl]; ok {
				bx.style.apply(st)
			}
		}
		switch n.kind {
		case "start", "end":
			bx.w, bx.h = 16, 16
		case "fork", "join":
			bx.w, bx.h = 70, 8
			if horiz {
				bx.w, bx.h = 8, 70
			}
		case "choice":
			bx.w, bx.h = 28, 28
		default:
			bx.label = c.wrapText(n.label, fn, c.labelWrapW(fn.Size))
			tw, tht := c.textBox(bx.label, fn)
			bx.w, bx.h = math.Max(tw+30, 60), math.Max(tht+16, 36)
			if len(n.desc) > 0 {
				bx.desc = c.wrapText(strings.Join(n.desc, "\n"), fd, c.labelWrapW(fd.Size))
				dw, dh := c.textBox(bx.desc, fd)
				bx.w = math.Max(bx.w, dw+24)
				bx.h = tht + 12 + dh + 14
			}
		}
		bx.lw, bx.lh = bx.w, bx.h
		if n.note != nil && n.note.text != "" {
			bx.noteText = c.wrapText(n.note.text, fd, 200)
			nw, nh := c.textBox(bx.noteText, fd)
			bx.noteW, bx.noteH = nw+20, nh+14
			bx.lw = bx.w + 24 + bx.noteW
			bx.lh = math.Max(bx.h, bx.noteH)
		}
		boxes[id] = bx
		g.Nodes = append(g.Nodes, layout.Node{ID: id, W: bx.lw, H: bx.lh, Cluster: n.parent})
	}
	for _, e := range m.edges {
		le := layout.Edge{From: e.from, To: e.to}
		if e.label != "" {
			w, h := c.textBox(e.label, scene.Font{Size: 12})
			le.LabelW, le.LabelH = w+8, h+4
		}
		g.Edges = append(g.Edges, le)
	}
	res := layout.Layout(g)
	if compactSpacing(g, res) {
		res = layout.Layout(g)
	}
	// 状态本身的位置（有注释时偏到一侧）
	stateShape := map[string]*shape{}
	for id, bx := range boxes {
		rc, ok := res.Nodes[id]
		if !ok {
			continue
		}
		n := m.nodes[id]
		cx := rc.CX()
		if n.note != nil && bx.noteW > 0 {
			if n.note.side == "left" {
				cx = rc.X + rc.W - bx.w/2
			} else {
				cx = rc.X + bx.w/2
			}
		}
		kind := "rect"
		switch n.kind {
		case "start", "end":
			kind = "circle"
		case "choice":
			kind = "diamond"
		}
		stateShape[id] = &shape{kind: kind, cx: cx, cy: rc.CY(), w: bx.w, h: bx.h}
	}
	b := scene.New(0, 0, "")
	eb := scene.New(0, 0, "") // 连线先排，复合状态的标题要避开它们
	var paths [][]scene.Seg
	type lbl struct {
		x, y float64
		s    string
	}
	var labels []lbl
	for i, e := range m.edges {
		rt := res.Edges[i]
		if len(rt.Points) < 2 {
			continue
		}
		pts := append([]pt(nil), rt.Points...)
		if !rt.Loop {
			var a, bb *shape
			if !rt.FromCluster {
				a = stateShape[e.from]
				if a != nil {
					pts[0] = pt{a.cx, a.cy}
				}
			}
			if !rt.ToCluster {
				bb = stateShape[e.to]
				if bb != nil {
					pts[len(pts)-1] = pt{bb.cx, bb.cy}
				}
			}
			pts = clipRoute(pts, a, bb)
		}
		if len(pts) < 2 {
			continue
		}
		n := len(pts)
		tip, from := pts[n-1], pts[n-2]
		pd := basis(shortenEnd(pts, headInset(headArrow, 1.4)))
		paths = append(paths, pd)
		eb.Add(&scene.Path{D: pd, Stroke: d.Line, SW: 1.4})
		drawHead(eb, headArrow, tip, from, d.Line, th.Bg, 1.4)
		if rt.HasLabel && e.label != "" {
			p := nearestOnPath(pd, rt.Label)
			labels = append(labels, lbl{p[0], p[1], e.label})
		}
	}
	// 复合状态（外层先画）
	depthOf := func(id string) int {
		k := 0
		for p := m.nodes[id].parent; p != ""; p = m.nodes[p].parent {
			k++
		}
		return k
	}
	var comps []string
	for _, id := range m.order {
		if m.nodes[id].kind == "composite" {
			comps = append(comps, id)
		}
	}
	sortStable(len(comps), func(i, j int) bool { return depthOf(comps[i]) < depthOf(comps[j]) }, func(i, j int) { comps[i], comps[j] = comps[j], comps[i] })
	var late []*scene.Text // 躲不开连线的标题：画在连线上面
	for _, id := range comps {
		rc, ok := res.Clusters[id]
		if !ok {
			continue
		}
		n := m.nodes[id]
		fb := scene.Font{Size: 13, Bold: true}
		tw, tht := c.textBox(n.label, fb)
		head := tht + 8 + 6
		b.Add(&scene.Rect{X: rc.X, Y: rc.Y, W: rc.W, H: rc.H, R: 8, Fill: d.NodeFill, Stroke: d.NodeStroke, SW: 1.2})
		b.Add(&scene.Rect{X: rc.X + 4, Y: rc.Y + head, W: rc.W - 8, H: rc.H - head - 4, R: 5, Fill: scene.Mix(th.Bg, d.NodeFill, 0.25)})
		tx, anchor, free := titleSpot(rc, head, math.Min(tw, rc.W-16), paths)
		t := &scene.Text{X: tx, Y: rc.Y + head/2 + 1, S: n.label, Size: 13, Weight: 700, Color: d.NodeText, Anchor: anchor, Baseline: "middle", MaxW: rc.W - 16}
		if free {
			b.Add(t)
		} else {
			late = append(late, t)
		}
	}
	b.Add(eb.Items...)
	for _, t := range late {
		c.haloText(b, t, d.NodeFill)
	}
	for _, l := range labels {
		c.labelBox(b, l.x, l.y, l.s, 12, d.EdgeText, d.EdgeLabelBg)
	}
	for _, id := range m.order {
		n := m.nodes[id]
		bx := boxes[id]
		sh := stateShape[id]
		if bx == nil || sh == nil {
			continue
		}
		x0, y0 := sh.cx-sh.w/2, sh.cy-sh.h/2
		switch n.kind {
		case "start":
			b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: 7, Fill: d.StartFill})
		case "end":
			b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: 8, Fill: th.Bg, Stroke: d.StartFill, SW: 1.5})
			b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: 4.5, Fill: d.StartFill})
		case "fork", "join":
			b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, R: 2, Fill: d.StartFill})
		case "choice":
			b.Add(&scene.Path{D: scene.P().Poly(sh.polygon(), true).D, Fill: bx.style.fill, Stroke: bx.style.stroke, SW: 1.2})
		default:
			b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, R: 6, Fill: bx.style.fill, Stroke: bx.style.stroke, SW: bx.style.sw, Dash: bx.style.dash})
			if bx.desc == "" {
				b.Add(text(sh.cx, sh.cy, bx.label, 14, bx.style.color, "middle", "middle", false))
			} else {
				_, tht := c.textBox(bx.label, fn)
				b.Add(text(sh.cx, y0+6, bx.label, 14, bx.style.color, "middle", "top", true))
				ly := y0 + tht + 12
				b.Add(&scene.Line{X1: x0, Y1: ly, X2: x0 + sh.w, Y2: ly, Stroke: bx.style.stroke, SW: 1})
				b.Add(text(x0+12, ly+7, bx.desc, 12, bx.style.color, "start", "top", false))
			}
		}
		if bx.noteW > 0 {
			var nx float64
			if n.note.side == "left" {
				nx = x0 - 24 - bx.noteW
			} else {
				nx = x0 + sh.w + 24
			}
			ny := sh.cy - bx.noteH/2
			lx1, lx2 := x0+sh.w, nx // 状态右边 → 注释左边
			if n.note.side == "left" {
				lx1, lx2 = nx+bx.noteW, x0
			}
			b.Add(&scene.Line{X1: lx1, Y1: sh.cy, X2: lx2, Y2: sh.cy, Stroke: d.NoteStroke, SW: 1, Dash: []float64{3, 3}})
			b.Add(&scene.Path{D: notePath(nx, ny, bx.noteW, bx.noteH), Fill: d.NoteFill, Stroke: d.NoteStroke, SW: 1})
			b.Add(text(nx+10, ny+7, bx.noteText, 12, d.NoteText, "start", "top", false))
		}
	}
	return c.finish(b.Items, res.W, res.H, b.Tips)
}
