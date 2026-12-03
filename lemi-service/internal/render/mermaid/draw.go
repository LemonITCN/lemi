package mermaid

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/layout"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type pt = [2]float64

// ---------- 文字 ----------

var (
	brRe     = regexp.MustCompile(`(?i)<br\s*/?>`)
	tagRe    = regexp.MustCompile(`</?[a-zA-Z][^<>]*>`)
	entityRe = regexp.MustCompile(`#([a-zA-Z]+|[0-9]+);`)
	faRe     = regexp.MustCompile(`\bfa[bklrs]?:fa-[a-z0-9-]+\s*`)
)

var namedEntity = map[string]string{"quot": `"`, "amp": "&", "lt": "<", "gt": ">", "nbsp": " ", "apos": "'", "colon": ":", "semi": ";", "hash": "#"}

// cleanLabel 把 Mermaid 的标签文字转成纯文本：去引号与 Markdown 字符串的反引号、<br> 换行、实体编码、HTML 标签与图标。
func cleanLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, "**", "")
		s = strings.ReplaceAll(s, "__", "")
	}
	s = brRe.ReplaceAllString(s, "\n")
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = tagRe.ReplaceAllString(s, "")
	s = faRe.ReplaceAllString(s, "")
	s = entityRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := namedEntity[strings.ToLower(name)]; ok {
			return v
		}
		if n, err := strconv.Atoi(name); err == nil && n > 0 && n < 0x110000 {
			return string(rune(n))
		}
		return m
	})
	r := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&#39;", "'", "&nbsp;", " ")
	s = r.Replace(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return strings.Join(lines, "\n")
}

// wrapText 把文字按 maxW 折行（保留原有换行）。
func (c *ctx) wrapText(s string, f scene.Font, maxW float64) string {
	if maxW <= 0 {
		return s
	}
	return strings.Join(c.th.M.Wrap(s, f, maxW), "\n")
}

// textBox 测量多行文字的宽高。
func (c *ctx) textBox(s string, f scene.Font) (float64, float64) {
	if s == "" {
		return 0, 0
	}
	return c.th.M.TextWidth(s, f), c.th.M.TextHeight(s, f.Size)
}

// labelWrapW 是节点与连线文字的折行宽度：按界面字体度量，约 20 个汉字宽（size 为文字字号）；
// 给了 max_width 时不超过它的 45%（至少 80）。
func (c *ctx) labelWrapW(size float64) float64 {
	w := 20 * c.th.M.Width("中", scene.Font{Size: size})
	if c.maxW > 0 {
		w = math.Max(80, math.Min(w, c.maxW*0.45))
	}
	return w
}

// compactSpacing 图太扁或太高时收紧长边方向的间距，让自然尺寸紧凑些（界面整体缩小后字不至于太小）：
// 宽高比超过 2.5 时，长边方向的间距（LR/RL 是层间距，TB/BT 是同层节点间距；太高时反过来）按 √(2.5/比例) 缩小，
// 最小到原来的 45%、且不小于 16。返回是否改了间距（需要重新布局）。
func compactSpacing(g *layout.Graph, res *layout.Result) bool {
	if res == nil || res.W <= 0 || res.H <= 0 {
		return false
	}
	rankAlongX := g.Dir == "LR" || g.Dir == "RL"
	ratio := res.W / res.H
	changed := false
	shrink := func(sep *float64, def, r float64) {
		if *sep == 0 {
			*sep = def
		}
		k := math.Max(0.45, math.Sqrt(2.5/r))
		nv := math.Max(16, math.Round(*sep*k))
		if nv < *sep {
			*sep = nv
			changed = true
		}
	}
	switch {
	case ratio > 2.5 && rankAlongX:
		shrink(&g.RankSep, 50, ratio)
	case ratio > 2.5:
		shrink(&g.NodeSep, 50, ratio)
	case ratio < 1/2.5 && rankAlongX:
		shrink(&g.NodeSep, 50, 1/ratio)
	case ratio < 1/2.5:
		shrink(&g.RankSep, 50, 1/ratio)
	}
	return changed
}

func text(x, y float64, s string, size float64, color, anchor, base string, bold bool) *scene.Text {
	t := &scene.Text{X: x, Y: y, S: s, Size: size, Color: color, Anchor: anchor, Baseline: base}
	if bold {
		t.Weight = 700
	}
	return t
}

// ---------- 形状与裁剪 ----------

// shape 是节点的外形，用来画与求连线落在边框上的点。
type shape struct {
	kind   string
	cx, cy float64
	w, h   float64
}

func (s shape) rect() layout.Rect {
	return layout.Rect{X: s.cx - s.w/2, Y: s.cy - s.h/2, W: s.w, H: s.h}
}

// polygon 返回多边形外形的顶点（顺时针）；不是多边形的形状返回 nil。
func (s shape) polygon() []pt {
	x0, y0, x1, y1 := s.cx-s.w/2, s.cy-s.h/2, s.cx+s.w/2, s.cy+s.h/2
	switch s.kind {
	case "diamond":
		return []pt{{s.cx, y0}, {x1, s.cy}, {s.cx, y1}, {x0, s.cy}}
	case "hexagon":
		k := s.h / 4
		return []pt{{x0 + k, y0}, {x1 - k, y0}, {x1, s.cy}, {x1 - k, y1}, {x0 + k, y1}, {x0, s.cy}}
	case "para":
		k := s.h / 3
		return []pt{{x0 + k, y0}, {x1, y0}, {x1 - k, y1}, {x0, y1}}
	case "paraAlt":
		k := s.h / 3
		return []pt{{x0, y0}, {x1 - k, y0}, {x1, y1}, {x0 + k, y1}}
	case "trap":
		k := s.h / 3
		return []pt{{x0 + k, y0}, {x1 - k, y0}, {x1, y1}, {x0, y1}}
	case "trapAlt":
		k := s.h / 3
		return []pt{{x0, y0}, {x1, y0}, {x1 - k, y1}, {x0 + k, y1}}
	case "flag":
		k := s.h / 3
		return []pt{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}, {x0 + k, s.cy}}
	}
	return nil
}

func (s shape) contains(p pt) bool {
	switch s.kind {
	case "circle", "dcircle", "point", "end":
		return math.Hypot(p[0]-s.cx, p[1]-s.cy) <= s.w/2+0.01
	}
	return math.Abs(p[0]-s.cx) <= s.w/2+0.01 && math.Abs(p[1]-s.cy) <= s.h/2+0.01
}

// boundary 求从中心射向 p 的射线与外形边框的交点。
func (s shape) boundary(p pt) pt {
	dx, dy := p[0]-s.cx, p[1]-s.cy
	if dx == 0 && dy == 0 {
		return pt{s.cx, s.cy}
	}
	switch s.kind {
	case "circle", "dcircle", "point", "end":
		r := s.w / 2
		d := math.Hypot(dx, dy)
		return pt{s.cx + dx/d*r, s.cy + dy/d*r}
	}
	if poly := s.polygon(); poly != nil {
		best := math.Inf(1)
		for i := range poly {
			a, b := poly[i], poly[(i+1)%len(poly)]
			if t, ok := raySeg(s.cx, s.cy, dx, dy, a, b); ok && t < best {
				best = t
			}
		}
		if !math.IsInf(best, 0) {
			return pt{s.cx + dx*best, s.cy + dy*best}
		}
	}
	// 矩形类
	t := math.Inf(1)
	if dx != 0 {
		t = math.Min(t, (s.w/2)/math.Abs(dx))
	}
	if dy != 0 {
		t = math.Min(t, (s.h/2)/math.Abs(dy))
	}
	return pt{s.cx + dx*t, s.cy + dy*t}
}

// raySeg 求射线 (ox,oy)+t·(dx,dy) 与线段 ab 的交点参数 t（t > 0）。
func raySeg(ox, oy, dx, dy float64, a, b pt) (float64, bool) {
	ex, ey := b[0]-a[0], b[1]-a[1]
	den := dx*ey - dy*ex
	if math.Abs(den) < 1e-12 {
		return 0, false
	}
	t := ((a[0]-ox)*ey - (a[1]-oy)*ex) / den
	u := ((a[0]-ox)*dy - (a[1]-oy)*dx) / den
	if t <= 1e-9 || u < -1e-9 || u > 1+1e-9 {
		return 0, false
	}
	return t, true
}

// clipRoute 把从起点中心到终点中心的折线裁到两端外形的边框上（中间落在外形里的点去掉）。
func clipRoute(pts []pt, a, b *shape) []pt {
	if len(pts) < 2 {
		return pts
	}
	out := append([]pt(nil), pts...)
	if a != nil {
		i := 1
		for i < len(out)-1 && a.contains(out[i]) {
			i++
		}
		p := a.boundary(out[i])
		out = append([]pt{p}, out[i:]...)
	}
	if b != nil && len(out) >= 2 {
		j := len(out) - 2
		for j > 0 && b.contains(out[j]) {
			j--
		}
		p := b.boundary(out[j])
		out = append(out[:j+1], p)
	}
	return out
}

// ---------- 曲线与箭头 ----------

// basis 是 D3 curveBasis（Mermaid 连线默认的平滑曲线）：经过首尾点、中间点作控制点的三次 B 样条。
func basis(p []pt) []scene.Seg {
	b := scene.P()
	switch len(p) {
	case 0:
		return nil
	case 1:
		return b.M(p[0][0], p[0][1]).D
	case 2:
		return b.M(p[0][0], p[0][1]).L(p[1][0], p[1][1]).D
	}
	b.M(p[0][0], p[0][1])
	x0, y0 := p[0][0], p[0][1]
	x1, y1 := p[1][0], p[1][1]
	b.L((5*x0+x1)/6, (5*y0+y1)/6)
	seg := func(x, y float64) {
		b.C((2*x0+x1)/3, (2*y0+y1)/3, (x0+2*x1)/3, (y0+2*y1)/3, (x0+4*x1+x)/6, (y0+4*y1+y)/6)
		x0, y0, x1, y1 = x1, y1, x, y
	}
	for i := 2; i < len(p); i++ {
		seg(p[i][0], p[i][1])
	}
	seg(x1, y1)
	b.L(x1, y1)
	return b.D
}

// polyline 折线。
func polyline(p []pt) []scene.Seg {
	b := scene.P()
	for i, q := range p {
		if i == 0 {
			b.M(q[0], q[1])
		} else {
			b.L(q[0], q[1])
		}
	}
	return b.D
}

func unit(a, b pt) (float64, float64) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	d := math.Hypot(dx, dy)
	if d < 1e-9 {
		return 0, 1
	}
	return dx / d, dy / d
}

// shorten 把折线的终点沿最后一段往回缩 d（给箭头让位）。
func shortenEnd(p []pt, d float64) []pt {
	if len(p) < 2 || d <= 0 {
		return p
	}
	out := append([]pt(nil), p...)
	n := len(out)
	ux, uy := unit(out[n-2], out[n-1])
	l := math.Hypot(out[n-1][0]-out[n-2][0], out[n-1][1]-out[n-2][1])
	d = math.Min(d, l*0.9)
	out[n-1] = pt{out[n-1][0] - ux*d, out[n-1][1] - uy*d}
	return out
}

func shortenStart(p []pt, d float64) []pt {
	if len(p) < 2 {
		return p
	}
	r := reverse(p)
	return reverse(shortenEnd(r, d))
}

func reverse(p []pt) []pt {
	out := make([]pt, len(p))
	for i := range p {
		out[i] = p[len(p)-1-i]
	}
	return out
}

// 端点标记的种类。
const (
	headNone   = ""
	headArrow  = "arrow"  // 实心三角
	headOpen   = "open"   // 开口箭头（两条线）
	headCircle = "circle" // 圆头 o
	headCross  = "cross"  // 叉 x
	headTri    = "tri"    // 空心三角（继承、实现）
	headDiaF   = "diaF"   // 实心菱形（组合）
	headDiaH   = "diaH"   // 空心菱形（聚合）
)

// headInset 是画端点标记时线要往回缩的长度。
func headInset(kind string, sw float64) float64 {
	switch kind {
	case headArrow:
		return 7 + sw
	case headOpen:
		return sw / 2
	case headCircle:
		return 9
	case headCross:
		return 3
	case headTri:
		return 13
	case headDiaF, headDiaH:
		return 18
	}
	return 0
}

// drawHead 在 tip（落在边框上）画端点标记，from 是线上靠前的一点（决定方向）。
func drawHead(sc *scene.Scene, kind string, tip, from pt, color, bg string, sw float64) {
	ux, uy := unit(from, tip)
	nx, ny := -uy, ux
	at := func(back, side float64) pt { return pt{tip[0] - ux*back + nx*side, tip[1] - uy*back + ny*side} }
	switch kind {
	case headArrow:
		l := 9 + sw*1.2
		hw := l * 0.45
		a, b := at(l, hw), at(l, -hw)
		sc.Add(&scene.Path{D: scene.P().M(tip[0], tip[1]).L(a[0], a[1]).L(b[0], b[1]).Z().D, Fill: color, Stroke: color, SW: 1, Join: "round"})
	case headOpen:
		l := 9 + sw
		a, b := at(l, l*0.5), at(l, -l*0.5)
		sc.Add(&scene.Path{D: scene.P().M(a[0], a[1]).L(tip[0], tip[1]).L(b[0], b[1]).D, Stroke: color, SW: math.Max(sw, 1.3), Cap: "round", Join: "round"})
	case headCircle:
		c := at(5, 0)
		sc.Add(&scene.Circle{CX: c[0], CY: c[1], R: 4, Fill: bg, Stroke: color, SW: math.Max(sw*0.8, 1.2)})
	case headCross:
		c := at(5, 0)
		d := 4.0
		p1, p2 := pt{c[0] + (ux+nx)*d, c[1] + (uy+ny)*d}, pt{c[0] - (ux+nx)*d, c[1] - (uy+ny)*d}
		p3, p4 := pt{c[0] + (ux-nx)*d, c[1] + (uy-ny)*d}, pt{c[0] - (ux-nx)*d, c[1] - (uy-ny)*d}
		sc.Add(&scene.Line{X1: p1[0], Y1: p1[1], X2: p2[0], Y2: p2[1], Stroke: color, SW: math.Max(sw, 1.5)})
		sc.Add(&scene.Line{X1: p3[0], Y1: p3[1], X2: p4[0], Y2: p4[1], Stroke: color, SW: math.Max(sw, 1.5)})
	case headTri:
		l := 13.0
		a, b := at(l, 7), at(l, -7)
		sc.Add(&scene.Path{D: scene.P().M(tip[0], tip[1]).L(a[0], a[1]).L(b[0], b[1]).Z().D, Fill: bg, Stroke: color, SW: 1.2, Join: "round"})
	case headDiaF, headDiaH:
		l := 18.0
		a, b, c := at(l/2, 6), at(l, 0), at(l/2, -6)
		fill := color
		if kind == headDiaH {
			fill = bg
		}
		sc.Add(&scene.Path{D: scene.P().M(tip[0], tip[1]).L(a[0], a[1]).L(b[0], b[1]).L(c[0], c[1]).Z().D, Fill: fill, Stroke: color, SW: 1.2, Join: "round"})
	}
}

// labelBox 在 (cx, cy) 画带底色的连线文字。
func (c *ctx) labelBox(sc *scene.Scene, cx, cy float64, s string, size float64, color, bg string) {
	if s == "" {
		return
	}
	w, h := c.textBox(s, scene.Font{Size: size})
	sc.Add(&scene.Rect{X: cx - w/2 - 3, Y: cy - h/2 - 1, W: w + 6, H: h + 2, R: 2, Fill: bg})
	sc.Add(text(cx, cy, s, size, color, "middle", "middle", false))
}

// ---------- 样式（classDef / style） ----------

type style struct {
	fill, stroke, color string
	sw                  float64
	dash                []float64
	bold                bool
}

// parseStyle 解析 "fill:#f9f,stroke:#333,stroke-width:4px" 这样的样式（逗号不在括号里时才分隔）。
func parseStyle(s string) map[string]string {
	out := map[string]string{}
	depth := 0
	start := 0
	add := func(part string) {
		part = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(part), ";"))
		k, v, ok := strings.Cut(part, ":")
		if !ok {
			return
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "!important"))
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',', ';':
			if depth == 0 {
				add(s[start:i])
				start = i + 1
			}
		}
	}
	add(s[start:])
	return out
}

func (st *style) apply(m map[string]string) {
	if v, ok := m["fill"]; ok {
		st.fill = scene.NormColor(v, st.fill)
	}
	if v, ok := m["stroke"]; ok {
		st.stroke = scene.NormColor(v, st.stroke)
	}
	if v, ok := m["color"]; ok {
		st.color = scene.NormColor(v, st.color)
	}
	if v, ok := m["stroke-width"]; ok {
		if f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "px"), 64); err == nil && f >= 0 && f < 20 {
			st.sw = f
		}
	}
	if v, ok := m["stroke-dasharray"]; ok {
		st.dash = nil
		for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' }) {
			if f, err := strconv.ParseFloat(strings.TrimSuffix(p, "px"), 64); err == nil && f >= 0 {
				st.dash = append(st.dash, f)
			}
		}
	}
	if v, ok := m["font-weight"]; ok {
		st.bold = v == "bold" || v == "700" || v == "800" || v == "900"
	}
}

// nearestOnPath 返回路径上离 p 最近的点（平滑曲线不一定经过文字虚拟节点，文字挪到曲线上）。
func nearestOnPath(d []scene.Seg, p pt) pt {
	best, bestD := p, math.Inf(1)
	for _, poly := range scene.Flatten(d) {
		for i := 1; i < len(poly); i++ {
			a, b := poly[i-1], poly[i]
			dx, dy := b[0]-a[0], b[1]-a[1]
			l2 := dx*dx + dy*dy
			t := 0.0
			if l2 > 0 {
				t = clampF(((p[0]-a[0])*dx+(p[1]-a[1])*dy)/l2, 0, 1)
			}
			q := pt{a[0] + t*dx, a[1] + t*dy}
			if dd := math.Hypot(q[0]-p[0], q[1]-p[1]); dd < bestD {
				best, bestD = q, dd
			}
		}
	}
	return best
}

// titleSpot 给子图标题挑一个不压连线的位置：居中、靠左、靠右依次试，返回 x 与对齐方式；
// 都会压到连线时 ok 为假（调用方把标题画在连线上面并加底色）。band 是标题所在的横条高度（从框的上边算起），tw 是标题宽度。
func titleSpot(rc layout.Rect, band, tw float64, paths [][]scene.Seg) (float64, string, bool) {
	type span struct{ a, b float64 }
	var hits []span
	y0, y1 := rc.Y-12, rc.Y+band // 往上多看一点：连线在箭头处缩短了，箭头本身压到框边
	for _, d := range paths {
		for _, poly := range scene.Flatten(d) {
			for i := 1; i < len(poly); i++ {
				a, b := poly[i-1], poly[i]
				if math.Max(a[1], b[1]) < y0 || math.Min(a[1], b[1]) > y1 {
					continue
				}
				// 线段在横条里的 x 范围
				xa, xb := a[0], b[0]
				if a[1] != b[1] {
					ta := clampF((y0-a[1])/(b[1]-a[1]), 0, 1)
					tb := clampF((y1-a[1])/(b[1]-a[1]), 0, 1)
					xa, xb = a[0]+(b[0]-a[0])*ta, a[0]+(b[0]-a[0])*tb
				}
				if xa > xb {
					xa, xb = xb, xa
				}
				if xb < rc.X || xa > rc.X+rc.W {
					continue
				}
				hits = append(hits, span{xa, xb})
			}
		}
	}
	free := func(x0, x1 float64) bool {
		for _, h := range hits {
			if h.b >= x0-6 && h.a <= x1+6 {
				return false
			}
		}
		return true
	}
	cx := rc.X + rc.W/2
	if free(cx-tw/2, cx+tw/2) {
		return cx, "middle", true
	}
	if l := rc.X + 8; free(l, l+tw) {
		return l, "start", true
	}
	if r := rc.X + rc.W - 8; free(r-tw, r) {
		return r, "end", true
	}
	return cx, "middle", false
}

// haloText 画在连线上面的文字：先铺一块底色再写字。
func (c *ctx) haloText(b *scene.Scene, t *scene.Text, bg string) {
	x, y, w, h := c.th.M.TextBox(t)
	if t.MaxW > 0 {
		w = math.Min(w, t.MaxW)
		if t.Anchor == "middle" {
			x = t.X - w/2
		} else if t.Anchor == "end" {
			x = t.X - w
		}
	}
	b.Add(&scene.Rect{X: x - 4, Y: y - 1, W: w + 8, H: h + 2, R: 3, Fill: bg})
	b.Add(t)
}

// ---------- 其他 ----------

func clampF(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// finish 把内容整体平移到留白之内，加上标题，给出场景尺寸。
func (c *ctx) finish(items []scene.Item, w, h float64, tips []scene.Tip) *scene.Scene {
	th := c.th
	top := float64(margin)
	if c.title != "" {
		top += th.M.LineH(16) + 10
	}
	sc := scene.New(w+2*margin, h+top+margin, "")
	sc.Tips = tips
	if c.title != "" {
		sc.W = math.Max(sc.W, th.M.Width(c.title, scene.Font{Size: 16, Bold: true})+2*margin)
		sc.Add(text(sc.W/2, margin+th.M.LineH(16)/2, c.title, 16, th.Diagram.NodeText, "middle", "middle", true))
	}
	g := &scene.Group{Items: items, TX: (sc.W - w) / 2, TY: top}
	sc.Add(g)
	return sc
}
