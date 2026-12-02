// Package erd 是 ER 图标签页（spec §10，docs/desktop.md §8.6）的排版：表卡片、自动布局与正交连线。
//
// 场景结构方便界面拖动：最底下是 id 为 "__edges" 的连线组，其后每张表一个 group（id = 表 key，tx/ty = 表左上角，
// 组内坐标从 0,0 起）。拖动时界面平移表的 group，并用 Edges（render.erd_edges）的结果替换 "__edges" 组的内容。
// 坐标就是场景坐标，与 positions、Result.Nodes 同一坐标系；自动布局的表从 (40, 40) 开始，给了位置的表不平移。
package erd

import (
	"math"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/layout"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// Column 是表的一列。
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	PK       bool   `json:"pk"`
	FK       bool   `json:"fk"`
	Nullable bool   `json:"nullable"`
}

// Table 是一张表。Key 在本图里唯一（界面用它记位置、拖动）。
type Table struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Columns []Column `json:"columns"`
}

// FK 是外键：From 表（引用方）的 FromCols 引用 To 表的 ToCols。From/To 是表的 key。
// FromY、ToY、Nullable、Label 由 Render 补全并在 Result.FKs 里返回，界面原样传给 Edges（render.erd_edges）。
type FK struct {
	From     string   `json:"from"`
	FromCols []string `json:"from_cols"`
	To       string   `json:"to"`
	ToCols   []string `json:"to_cols"`
	Name     string   `json:"name"`
	FromY    float64  `json:"from_y,omitempty"`   // 外键列所在行的中心（相对表的上边），0 = 连表头
	ToY      float64  `json:"to_y,omitempty"`     // 被引用列所在行的中心
	Nullable bool     `json:"nullable,omitempty"` // 外键列可空：被引用一端画「零或一」
	Label    string   `json:"label,omitempty"`    // 提示里的列映射，如 orders(user_id) → users(id)
}

// Options 是显示选项。Compact 只显示主键与外键列（对应网页版「只显示键列」）。
type Options struct {
	ShowTypes bool `json:"show_types"`
	Compact   bool `json:"compact"`
}

// Request 是 render.erd 的参数。
type Request struct {
	Tables    []Table               `json:"tables"`
	FKs       []FK                  `json:"fks"`
	Positions map[string][2]float64 `json:"positions"`
	Options   Options               `json:"options"`
}

// Result 是排版结果：Nodes 为每张表的 [x, y, w, h]（场景坐标），FKs 为补全了行位置的外键（传给 Edges）。
type Result struct {
	Scene *scene.Scene          `json:"scene"`
	Nodes map[string][4]float64 `json:"nodes"`
	W     float64               `json:"w"`
	H     float64               `json:"h"`
	FKs   []FK                  `json:"fks"`
}

// EdgesID 是连线组的 id。
const EdgesID = "__edges"

const (
	headH   = 30.0
	rowH    = 22.0
	padB    = 4.0
	minW    = 140.0
	maxW    = 420.0
	origin  = 40.0
	markerX = 16.0
	nameX   = 30.0
)

type card struct {
	t        *Table
	rows     []Column
	w, h     float64
	rowIndex map[string]int // 列名 → 行号
}

// buildCard 排一张表的卡片。keyCols 是参与外键的列（只显示键列时也保留，列没标 fk 也一样）。
func buildCard(t *Table, opt Options, keyCols map[string]bool, m *scene.Metrics) *card {
	c := &card{t: t, rowIndex: map[string]int{}}
	for _, col := range t.Columns {
		if opt.Compact && !col.PK && !col.FK && !keyCols[col.Name] {
			continue
		}
		c.rowIndex[col.Name] = len(c.rows)
		c.rows = append(c.rows, col)
	}
	w := m.Width(t.Name, scene.Font{Size: 13, Bold: true}) + 40
	for _, col := range c.rows {
		rw := nameX + m.Width(col.Name, scene.Font{Size: 12}) + 14
		if opt.ShowTypes && col.Type != "" {
			rw += 16 + m.Width(strings.ToLower(col.Type), scene.Font{Size: 11.5})
		}
		w = math.Max(w, rw)
	}
	c.w = math.Round(math.Max(minW, math.Min(maxW, w)))
	c.h = headH + float64(len(c.rows))*rowH + padB
	return c
}

// rowCenter 返回某列所在行的中心 y（相对表的上边）；没有这一行时返回 0。
func (c *card) rowCenter(cols []string) float64 {
	for _, name := range cols {
		if i, ok := c.rowIndex[name]; ok {
			return headH + float64(i)*rowH + rowH/2
		}
	}
	return 0
}

// Render 排版 ER 图（render.erd）。
func Render(req Request, th *theme.Theme) Result {
	if th == nil {
		th = theme.Get("light", nil)
	}
	m := th.M
	keyCols := map[string]map[string]bool{} // 表 key → 参与外键的列
	mark := func(table string, cols []string) {
		if keyCols[table] == nil {
			keyCols[table] = map[string]bool{}
		}
		for _, c := range cols {
			keyCols[table][c] = true
		}
	}
	for _, fk := range req.FKs {
		mark(fk.From, fk.FromCols)
		mark(fk.To, fk.ToCols)
	}
	cards := map[string]*card{}
	var order []string
	for i := range req.Tables {
		t := req.Tables[i] // 拷贝，不改调用方的数据
		if t.Key == "" {
			t.Key = t.Name
		}
		if _, dup := cards[t.Key]; dup || t.Key == "" {
			continue
		}
		cards[t.Key] = buildCard(&t, req.Options, keyCols[t.Key], m)
		order = append(order, t.Key)
	}
	// 外键：只保留两端都在图里的，补全行位置
	var fks []FK
	for _, fk := range req.FKs {
		from, ok1 := cards[fk.From]
		to, ok2 := cards[fk.To]
		if !ok1 || !ok2 {
			continue
		}
		fk.FromY = from.rowCenter(fk.FromCols)
		fk.ToY = to.rowCenter(fk.ToCols)
		fk.Nullable = false
		for _, cn := range fk.FromCols {
			for _, col := range from.t.Columns {
				if col.Name == cn && col.Nullable {
					fk.Nullable = true
				}
			}
		}
		fk.Label = from.t.Name + "(" + strings.Join(fk.FromCols, ", ") + ") → " + to.t.Name + "(" + strings.Join(fk.ToCols, ", ") + ")"
		fks = append(fks, fk)
	}
	pos := place(order, cards, fks, req.Positions)
	nodes := map[string][4]float64{}
	for _, k := range order {
		p := pos[k]
		c := cards[k]
		nodes[k] = [4]float64{p[0], p[1], c.w, c.h}
	}
	edges := Edges(nodes, fks, th)
	sc := scene.New(0, 0, "")
	sc.Tips = edges.Tips
	sc.Add(&scene.Group{Base: scene.Base{ID: EdgesID}, Items: edges.Items})
	maxX, maxY := 0.0, 0.0
	for _, k := range order {
		n := nodes[k]
		sc.Add(drawCard(sc, cards[k], n[0], n[1], req.Options, th))
		maxX = math.Max(maxX, n[0]+n[2])
		maxY = math.Max(maxY, n[1]+n[3])
	}
	// 自环与绕行的连线可能在表的外面
	for _, it := range edges.Items {
		if p, ok := it.(*scene.Path); ok {
			if _, _, x1, y1, ok := scene.Bounds(p.D); ok {
				maxX = math.Max(maxX, x1)
				maxY = math.Max(maxY, y1)
			}
		}
	}
	sc.W, sc.H = maxX+origin, maxY+origin
	return Result{Scene: sc, Nodes: nodes, W: sc.W, H: sc.H, FKs: fks}
}

// SVG 导出（render.erd_svg）：整体平移到边距之内，背景用 th.Bg。
func SVG(req Request, th *theme.Theme, idPrefix string) string {
	if th == nil {
		th = theme.Get("light", nil)
	}
	res := Render(req, th)
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, n := range res.Nodes {
		minX, minY = math.Min(minX, n[0]), math.Min(minY, n[1])
		maxX, maxY = math.Max(maxX, n[0]+n[2]), math.Max(maxY, n[1]+n[3])
	}
	if math.IsInf(minX, 0) {
		sc := scene.New(2*origin, 2*origin, th.Bg)
		return scene.SVG(sc, th.M, scene.SVGOptions{IDPrefix: idPrefix})
	}
	// 自环在右侧多出一点
	for _, it := range res.Scene.Items {
		if g, ok := it.(*scene.Group); ok && g.ID == EdgesID {
			for _, e := range g.Items {
				if p, ok := e.(*scene.Path); ok {
					if _, _, x1, y1, ok := scene.Bounds(p.D); ok {
						maxX, maxY = math.Max(maxX, x1), math.Max(maxY, y1)
					}
				}
			}
		}
	}
	const pad = 24
	out := scene.New(maxX-minX+2*pad, maxY-minY+2*pad, th.Bg)
	out.Tips = res.Scene.Tips
	out.Add(&scene.Group{Items: res.Scene.Items, TX: pad - minX, TY: pad - minY})
	return scene.SVG(out, th.M, scene.SVGOptions{IDPrefix: idPrefix})
}

// ---------- 自动布局 ----------

// place 给出每张表的左上角：给了位置的照用；其余的按外键分层（被引用的表在左），孤立的表排成网格放在下面；
// 有给了位置的表时，自动布局的部分放在它们右边。
func place(order []string, cards map[string]*card, fks []FK, given map[string][2]float64) map[string][2]float64 {
	pos := map[string][2]float64{}
	var auto []string
	for _, k := range order {
		if p, ok := given[k]; ok && !math.IsNaN(p[0]) && !math.IsNaN(p[1]) {
			pos[k] = p
		} else {
			auto = append(auto, k)
		}
	}
	if len(auto) == 0 {
		return pos
	}
	inAuto := map[string]bool{}
	for _, k := range auto {
		inAuto[k] = true
	}
	linked := map[string]bool{}
	var edges []layout.Edge
	for _, fk := range fks {
		if fk.From == fk.To || !inAuto[fk.From] || !inAuto[fk.To] {
			continue
		}
		linked[fk.From], linked[fk.To] = true, true
		edges = append(edges, layout.Edge{From: fk.To, To: fk.From})
	}
	local := map[string][2]float64{}
	blockW, blockH := 0.0, 0.0
	if len(edges) > 0 {
		g := &layout.Graph{Dir: "LR", NodeSep: 36, RankSep: 110, Edges: edges}
		for _, k := range auto {
			if linked[k] {
				c := cards[k]
				g.Nodes = append(g.Nodes, layout.Node{ID: k, W: c.w, H: c.h})
			}
		}
		res := layout.Layout(g)
		for id, r := range res.Nodes {
			local[id] = [2]float64{r.X, r.Y}
		}
		blockW, blockH = res.W, res.H
	}
	// 孤立的表：网格
	var iso []string
	for _, k := range auto {
		if !linked[k] {
			iso = append(iso, k)
		}
	}
	if len(iso) > 0 {
		rowW := math.Max(blockW, 1100)
		x, y := 0.0, 0.0
		if blockH > 0 {
			y = blockH + 60
		}
		rowMax := 0.0
		for _, k := range iso {
			c := cards[k]
			if x > 0 && x+c.w > rowW {
				x = 0
				y += rowMax + 40
				rowMax = 0
			}
			local[k] = [2]float64{x, y}
			x += c.w + 40
			rowMax = math.Max(rowMax, c.h)
		}
	}
	ox, oy := origin, origin
	if len(pos) > 0 {
		right, top := math.Inf(-1), math.Inf(1)
		for k, p := range pos {
			right = math.Max(right, p[0]+cards[k].w)
			top = math.Min(top, p[1])
		}
		ox, oy = right+80, top
	}
	for _, k := range auto {
		p := local[k]
		pos[k] = [2]float64{math.Round(p[0] + ox), math.Round(p[1] + oy)}
	}
	return pos
}

// ---------- 表卡片 ----------

func drawCard(sc *scene.Scene, c *card, x, y float64, opt Options, th *theme.Theme) *scene.Group {
	d := th.Diagram
	g := &scene.Group{Base: scene.Base{ID: c.t.Key}, TX: x, TY: y}
	add := func(it scene.Item) { g.Items = append(g.Items, it) }
	w, h := c.w, c.h
	const r = 5.0
	add(&scene.Rect{X: 1, Y: 2, W: w, H: h, R: r, Fill: scene.Alpha("#000000", 0.06)})
	add(&scene.Rect{X: 0, Y: 0, W: w, H: h, R: r, Fill: d.RowOdd})
	head := scene.P().M(0, headH).L(0, r).Arc(r, r, r, math.Pi, 1.5*math.Pi, false).L(w-r, 0).Arc(w-r, r, r, -math.Pi/2, 0, false).L(w, headH).Z()
	tableTip := sc.AddTip(scene.Tip{Title: c.t.Name, Rows: []scene.TipRow{{Label: "列", Value: itoa(len(c.t.Columns))}}})
	add(&scene.Path{Base: scene.Base{ID: c.t.Key, Tip: tableTip}, D: head.D, Fill: d.EntityHeader})
	add(&scene.Text{X: w / 2, Y: headH / 2, S: c.t.Name, Size: 13, Weight: 700, Color: d.NodeText, Anchor: "middle", Baseline: "middle", MaxW: w - 16})
	for i, col := range c.rows {
		ry := headH + float64(i)*rowH
		fill := ""
		if i%2 == 1 {
			fill = d.RowEven
		}
		nul := "NOT NULL"
		if col.Nullable {
			nul = "NULL"
		}
		var flags []string
		if col.PK {
			flags = append(flags, "PK")
		}
		if col.FK {
			flags = append(flags, "FK")
		}
		tipRows := []scene.TipRow{{Label: strings.ToLower(col.Type), Value: nul}}
		if len(flags) > 0 {
			tipRows = append(tipRows, scene.TipRow{Label: strings.Join(flags, " · ")})
		}
		tip := sc.AddTip(scene.Tip{Title: col.Name, Rows: tipRows})
		add(&scene.Rect{Base: scene.Base{ID: c.t.Key, Tip: tip}, X: 1, Y: ry, W: w - 2, H: rowH, Fill: fill})
		cy := ry + rowH/2
		switch {
		case col.PK:
			drawKey(g, markerX, cy, d.KeyPK)
			if col.FK {
				g.Items = append(g.Items, &scene.Circle{CX: markerX + 6, CY: cy + 4.5, R: 2.2, Fill: d.KeyFK})
			}
		case col.FK:
			drawDiamond(g, markerX, cy, d.KeyFK, !col.Nullable, th.Bg)
		default:
			drawDiamond(g, markerX, cy, scene.Alpha(d.Muted, 0.8), !col.Nullable, th.Bg)
		}
		nameMax := w - nameX - 10
		if opt.ShowTypes && col.Type != "" {
			tw := th.M.Width(strings.ToLower(col.Type), scene.Font{Size: 11.5})
			nameMax = w - nameX - tw - 22
			add(&scene.Text{X: w - 10, Y: cy, S: strings.ToLower(col.Type), Size: 11.5, Color: d.Muted, Anchor: "end", Baseline: "middle", MaxW: w - nameX - 40})
		}
		add(&scene.Text{X: nameX, Y: cy, S: col.Name, Size: 12, Color: d.NodeText, Baseline: "middle", MaxW: math.Max(nameMax, 40)})
	}
	add(&scene.Line{X1: 0, Y1: headH, X2: w, Y2: headH, Stroke: d.EntityStroke, SW: 1})
	add(&scene.Rect{X: 0, Y: 0, W: w, H: h, R: r, Stroke: d.EntityStroke, SW: 1})
	return g
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for n > 0 {
		p--
		b[p] = byte('0' + n%10)
		n /= 10
	}
	return string(b[p:])
}

// drawKey 主键标记：钥匙。
func drawKey(g *scene.Group, cx, cy float64, color string) {
	g.Items = append(g.Items,
		&scene.Circle{CX: cx - 2.5, CY: cy, R: 2.8, Stroke: color, SW: 1.5},
		&scene.Path{D: scene.P().M(cx+0.3, cy).L(cx+6.2, cy).M(cx+4.4, cy).L(cx+4.4, cy+2.6).M(cx+6.2, cy).L(cx+6.2, cy+2).D, Stroke: color, SW: 1.5, Cap: "round", Join: "round"},
	)
}

// drawDiamond 列标记：实心 = NOT NULL，空心 = 可空。
func drawDiamond(g *scene.Group, cx, cy float64, color string, filled bool, bg string) {
	fill := bg
	if filled {
		fill = color
	}
	g.Items = append(g.Items, &scene.Path{D: scene.P().M(cx, cy-4.2).L(cx+3.8, cy).L(cx, cy+4.2).L(cx-3.8, cy).Z().D, Fill: fill, Stroke: color, SW: 1.2, Join: "round"})
}

// ---------- 连线 ----------

type pt = [2]float64

// Edges 只重算连线（render.erd_edges）：nodes 是每张表的 [x, y, w, h]，fks 用 Result.FKs（带行位置）。
// 拖动中每帧调用，只做正交折线与端点符号，不做避让。
func Edges(nodes map[string][4]float64, fks []FK, th *theme.Theme) *scene.Scene {
	if th == nil {
		th = theme.Get("light", nil)
	}
	d := th.Diagram
	col := scene.Mix(d.Line, th.Bg, 0.25)
	sc := scene.New(0, 0, "")
	// 同一对表之间的多条外键错开
	type pair struct{ a, b string }
	count := map[pair]int{}
	seen := map[pair]int{}
	key := func(fk FK) pair {
		if fk.From < fk.To {
			return pair{fk.From, fk.To}
		}
		return pair{fk.To, fk.From}
	}
	for _, fk := range fks {
		count[key(fk)]++
	}
	maxX, maxY := 0.0, 0.0
	for _, fk := range fks {
		a, ok1 := nodes[fk.From]
		b, ok2 := nodes[fk.To]
		if !ok1 || !ok2 {
			continue
		}
		k := key(fk)
		idx := seen[k]
		seen[k]++
		off := (float64(idx) - float64(count[k]-1)/2) * 10
		fy := fk.FromY
		if fy <= 0 || fy > a[3] {
			fy = headH / 2
		}
		ty := fk.ToY
		if ty <= 0 || ty > b[3] {
			ty = headH / 2
		}
		var pts []pt
		switch {
		case fk.From == fk.To:
			xr := a[0] + a[2]
			xo := xr + 22 + float64(idx)*10
			y1, y2 := a[1]+fy, a[1]+ty
			if math.Abs(y1-y2) < 8 {
				y2 = y1 + 12
			}
			pts = []pt{{xr, y1}, {xo, y1}, {xo, y2}, {xr, y2}}
		case b[0] >= a[0]+a[2]+30: // 被引用表在右
			s := pt{a[0] + a[2], a[1] + fy}
			e := pt{b[0], b[1] + ty}
			mx := (s[0]+e[0])/2 + off
			pts = orth(s, e, mx)
		case b[0]+b[2] <= a[0]-30: // 被引用表在左
			s := pt{a[0], a[1] + fy}
			e := pt{b[0] + b[2], b[1] + ty}
			mx := (s[0]+e[0])/2 + off
			pts = orth(s, e, mx)
		default: // 上下重叠：从同一侧绕出去
			right := math.Max(a[0]+a[2], b[0]+b[2]) + 24
			left := math.Min(a[0], b[0]) - 24
			costR := (right - (a[0] + a[2])) + (right - (b[0] + b[2]))
			costL := (a[0] - left) + (b[0] - left)
			if costR <= costL {
				xo := right + math.Abs(off)
				pts = []pt{{a[0] + a[2], a[1] + fy}, {xo, a[1] + fy}, {xo, b[1] + ty}, {b[0] + b[2], b[1] + ty}}
			} else {
				xo := left - math.Abs(off)
				pts = []pt{{a[0], a[1] + fy}, {xo, a[1] + fy}, {xo, b[1] + ty}, {b[0], b[1] + ty}}
			}
		}
		title := fk.Name
		if title == "" {
			title = "外键"
		}
		label := fk.Label
		if label == "" {
			label = fk.From + "(" + strings.Join(fk.FromCols, ", ") + ") → " + fk.To + "(" + strings.Join(fk.ToCols, ", ") + ")"
		}
		tip := sc.AddTip(scene.Tip{Title: title, Rows: []scene.TipRow{{Color: col, Label: label}}})
		sc.Add(&scene.Path{Base: scene.Base{Tip: tip}, D: scene.P().Poly(pts, false).D, Stroke: col, SW: 1.3, Join: "round"})
		n := len(pts)
		// 引用方一端：零或多（圆 + 鸟足）；被引用一端：恰好一（两道竖线），外键可空时为零或一（竖线 + 圆）
		marker(sc, "many0", pts[0], pts[1], col, th.Bg)
		if fk.Nullable {
			marker(sc, "zeroOne", pts[n-1], pts[n-2], col, th.Bg)
		} else {
			marker(sc, "one", pts[n-1], pts[n-2], col, th.Bg)
		}
		for _, p := range pts {
			maxX, maxY = math.Max(maxX, p[0]), math.Max(maxY, p[1])
		}
	}
	for _, n := range nodes {
		maxX, maxY = math.Max(maxX, n[0]+n[2]), math.Max(maxY, n[1]+n[3])
	}
	sc.W, sc.H = maxX+origin, maxY+origin
	return sc
}

// orth 两段或三段的正交折线：从 s 水平到 mx，竖直到 e 的高度，再水平到 e。
func orth(s, e pt, mx float64) []pt {
	if math.Abs(s[1]-e[1]) < 0.5 {
		return []pt{s, e}
	}
	return []pt{s, {mx, s[1]}, {mx, e[1]}, e}
}

func unit(a, b pt) (float64, float64) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	l := math.Hypot(dx, dy)
	if l < 1e-9 {
		return 1, 0
	}
	return dx / l, dy / l
}

// marker 画鸟足表示法的端点符号：tip 在表的边上，from 是线上靠外的一点。
func marker(sc *scene.Scene, kind string, tip, from pt, color, bg string) {
	ux, uy := unit(from, tip)
	nx, ny := -uy, ux
	at := func(back, side float64) pt { return pt{tip[0] - ux*back + nx*side, tip[1] - uy*back + ny*side} }
	bar := func(back float64) {
		a, b := at(back, 6), at(back, -6)
		sc.Add(&scene.Line{X1: a[0], Y1: a[1], X2: b[0], Y2: b[1], Stroke: color, SW: 1.3})
	}
	circle := func(back float64) {
		p := at(back, 0)
		sc.Add(&scene.Circle{CX: p[0], CY: p[1], R: 3.8, Fill: bg, Stroke: color, SW: 1.3})
	}
	switch kind {
	case "one":
		bar(6)
		bar(11)
	case "zeroOne":
		bar(6)
		circle(15)
	case "many0":
		a := at(11, 0)
		for _, side := range []float64{-6, 0, 6} {
			b := at(0, side)
			sc.Add(&scene.Line{X1: a[0], Y1: a[1], X2: b[0], Y2: b[1], Stroke: color, SW: 1.3})
		}
		circle(16)
	}
}
