package chart

import (
	"math"
	"sort"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// maxItemTips 是逐项提示的上限：数据点太多时不再给每个点挂提示（绘制指令会过大）。
const maxItemTips = 4000

func (c *cart) drawSeries() {
	slots := c.barSlots()
	// 按坐标轴触发时，汇总在坐标轴提示里的系列不再挂逐项提示；其余系列（例如时间轴上的散点）照常逐项提示
	axisBase := c.axisTipBase()
	itemTips := c.r.c.trigger == "item" || (c.r.c.trigger == "axis" && axisBase == nil)
	total := 0
	for _, s := range c.series {
		total += len(s.items)
	}
	tooMany := total > maxItemTips
	// 先画面积与柱，再画折线与散点（折线压在柱子上面，和 ECharts 的默认层级一致）
	order := append([]*series{}, c.series...)
	sort.SliceStable(order, func(i, j int) bool { return zOrder(order[i].typ) < zOrder(order[j].typ) })
	for _, s := range order {
		tips := itemTips || (c.r.c.trigger == "axis" && !c.onAxisTips(s, axisBase))
		if tooMany {
			tips = false
		}
		switch s.typ {
		case "bar":
			c.drawBars(s, slots[s.idx], tips)
		case "line":
			c.drawLine(s, tips)
		case "scatter":
			c.drawScatter(s, tips)
		case "heatmap":
			c.drawHeatmap(s, tips)
		case "boxplot":
			c.drawBoxplot(s, tips)
		case "candlestick":
			c.drawCandles(s, tips)
		}
	}
}

func zOrder(t string) int {
	switch t {
	case "heatmap":
		return 0
	case "bar", "boxplot", "candlestick":
		return 1
	case "line":
		return 2
	}
	return 3
}

type barSlot struct{ offset, width float64 }

// barSlots 计算同一基轴上各柱系列的位置：同一堆叠共用一格；barWidth / barGap / barCategoryGap 与 ECharts 规则一致。
func (c *cart) barSlots() map[int]barSlot {
	out := map[int]barSlot{}
	type group struct {
		series []*series
		width  float64 // 指定的宽度（像素），0 = 自动
		maxW   float64
	}
	byBase := map[*axis][]*group{}
	var bases []*axis
	keyOf := map[*axis]map[string]*group{}
	catGap := map[*axis]any{}
	barGap := map[*axis]any{}
	for _, s := range c.series {
		if s.typ != "bar" {
			continue
		}
		base, _, _ := c.axesOf(s)
		if _, ok := keyOf[base]; !ok {
			keyOf[base] = map[string]*group{}
			bases = append(bases, base)
		}
		k := s.stack
		if k == "" {
			k = "\x00" + fmtPlain(float64(s.idx))
		}
		g := keyOf[base][k]
		if g == nil {
			g = &group{}
			keyOf[base][k] = g
			byBase[base] = append(byBase[base], g)
		}
		g.series = append(g.series, s)
		band := c.baseBand(base)
		if w, ok := s.opt["barWidth"]; ok && w != nil {
			if v := length(w, band, 0); v > 0 && g.width == 0 {
				g.width = v
			}
		}
		if w, ok := s.opt["barMaxWidth"]; ok && w != nil {
			if v := length(w, band, 0); v > 0 {
				g.maxW = v
			}
		}
		if v, ok := s.opt["barCategoryGap"]; ok && v != nil {
			catGap[base] = v
		}
		if v, ok := s.opt["barGap"]; ok && v != nil {
			barGap[base] = v
		}
	}
	for _, base := range bases {
		groups := byBase[base]
		band := c.baseBand(base)
		gapPct := 0.3
		if v, ok := barGap[base]; ok {
			gapPct = length(v, 1, 0.3)
			if s, ok := v.(string); !ok || len(s) == 0 || s[len(s)-1] != '%' {
				gapPct = length(v, 1, 30) / 100
			}
		}
		cg := band * 0.2
		if v, ok := catGap[base]; ok {
			cg = length(v, band, band*0.2)
		}
		remained := math.Max(band-cg, 1)
		fixedSum, fixedN := 0.0, 0
		for _, g := range groups {
			if g.width > 0 {
				fixedSum += g.width
				fixedN++
			}
		}
		n := len(groups)
		autoN := n - fixedN
		auto := 0.0
		if autoN > 0 {
			auto = (remained - fixedSum) / (float64(autoN) + float64(n-1)*gapPct)
			auto = math.Max(auto, 1)
		}
		widths := make([]float64, n)
		total := 0.0
		for i, g := range groups {
			w := g.width
			if w <= 0 {
				w = auto
			}
			if g.maxW > 0 && w > g.maxW {
				w = g.maxW
			}
			widths[i] = math.Max(w, 1)
		}
		avg := 0.0
		for _, w := range widths {
			avg += w
		}
		avg /= float64(max(n, 1))
		gap := avg * gapPct
		for _, w := range widths {
			total += w
		}
		total += gap * float64(n-1)
		x := -total / 2
		for i, g := range groups {
			for _, s := range g.series {
				out[s.idx] = barSlot{offset: x, width: widths[i]}
			}
			x += widths[i] + gap
		}
	}
	return out
}

// baseBand 基轴每格的像素宽度；数值、时间轴上的柱子按相邻数据点的最小间距估算。
func (c *cart) baseBand(base *axis) float64 {
	if base.kind == "category" {
		return base.band()
	}
	var ps []float64
	for _, s := range c.series {
		b, _, by := c.axesOf(s)
		if b != base {
			continue
		}
		for _, it := range s.items {
			v := it.val(0)
			if by {
				v = it.val(1)
			}
			if p := base.px(v); !math.IsNaN(p) {
				ps = append(ps, p)
			}
		}
	}
	sort.Float64s(ps)
	minD := math.Abs(base.span())
	for i := 1; i < len(ps); i++ {
		if d := ps[i] - ps[i-1]; d > 0.5 && d < minD {
			minD = d
		}
	}
	if len(ps) <= 1 {
		minD = math.Abs(base.span()) / 4
	}
	return minD * 0.8
}

// styleColor 解析 itemStyle.color：字符串或线性渐变对象（相对 box 换算）。
func styleColor(st obj, x, y, w, h float64) (string, *scene.Gradient) {
	v := st["color"]
	if s := colorOf(v); s != "" {
		return s, nil
	}
	if g, first := gradientOf(v, x, y, w, h); g != nil || first != "" {
		return first, g
	}
	return "", nil
}

// itemFill 取数据项的纯色（提示、图例、标签用）：数据项 itemStyle → visualMap → 按数据着色 → 系列色。
func (r *renderer) itemFill(s *series, it *item, i int) string {
	if it != nil {
		if col := colorOf(it.style["color"]); col != "" {
			return col
		}
		if _, first := gradientOf(it.style["color"], 0, 0, 1, 1); first != "" {
			return first
		}
	}
	if vm := r.visualFor(s); vm != nil && it != nil {
		if col, ok := vm.colorOf(s, it); ok {
			return col
		}
	}
	if getStr(s.opt, "", "colorBy") == "data" {
		return r.palColor(i)
	}
	if _, first := gradientOf(getObj(s.opt, "itemStyle")["color"], 0, 0, 1, 1); first != "" {
		return first
	}
	return r.seriesColor(s)
}

// fillOf 取数据项在给定外框上的填充（含渐变）。
func (r *renderer) fillOf(s *series, it *item, i int, x, y, w, h float64) (string, *scene.Gradient) {
	if it != nil {
		if col, g := styleColor(it.style, x, y, w, h); col != "" || g != nil {
			return col, g
		}
	}
	if vm := r.visualFor(s); vm != nil && it != nil {
		if col, ok := vm.colorOf(s, it); ok {
			return col, nil
		}
	}
	if getStr(s.opt, "", "colorBy") == "data" {
		return r.palColor(i), nil
	}
	if col, g := styleColor(getObj(s.opt, "itemStyle"), x, y, w, h); col != "" || g != nil {
		return col, g
	}
	return r.seriesColor(s), nil
}

// opacityOf 取 itemStyle.opacity（数据项优先）。
func opacityOf(s *series, it *item, def float64) float64 {
	if it != nil {
		if f, ok := toNum(it.style["opacity"]); ok {
			return clamp(f, 0, 1)
		}
	}
	return clamp(getNum(s.opt, def, "itemStyle", "opacity"), 0, 1)
}

func applyOpacity(col string, g *scene.Gradient, op float64) (string, *scene.Gradient) {
	if op >= 1 {
		return col, g
	}
	if g != nil {
		ng := &scene.Gradient{Lin: g.Lin}
		for _, st := range g.Stops {
			ng.Stops = append(ng.Stops, scene.Stop{Off: st.Off, Color: scene.Alpha(st.Color, op)})
		}
		g = ng
	}
	if col != "" {
		col = scene.Alpha(col, op)
	}
	return col, g
}

// radiiOf 解析 itemStyle.borderRadius（数字或 [左上, 右上, 右下, 左下]）。
func radiiOf(st obj, def [4]float64) [4]float64 {
	v, ok := st["borderRadius"]
	if !ok {
		v, ok = st["barBorderRadius"]
	}
	if !ok || v == nil {
		return def
	}
	if f, ok := toNum(v); ok {
		return [4]float64{f, f, f, f}
	}
	if arr := asArr(v); len(arr) > 0 {
		var out [4]float64
		for i := 0; i < 4; i++ {
			out[i] = numOrNaN(arr[i%len(arr)])
			if math.IsNaN(out[i]) {
				out[i] = 0
			}
		}
		return out
	}
	return def
}

// rectItem 画矩形；四角圆角不同时用路径。
func rectItem(x, y, w, h float64, rad [4]float64, fill string, g *scene.Gradient, stroke string, sw float64) scene.Item {
	lim := math.Min(w, h) / 2
	for i := range rad {
		rad[i] = clamp(rad[i], 0, lim)
	}
	if rad[0] == rad[1] && rad[1] == rad[2] && rad[2] == rad[3] {
		return &scene.Rect{X: x, Y: y, W: w, H: h, R: rad[0], Fill: fill, FillG: g, Stroke: stroke, SW: sw}
	}
	p := scene.P()
	p.M(x+rad[0], y).L(x+w-rad[1], y)
	if rad[1] > 0 {
		p.Arc(x+w-rad[1], y+rad[1], rad[1], -math.Pi/2, 0, false)
	}
	p.L(x+w, y+h-rad[2])
	if rad[2] > 0 {
		p.Arc(x+w-rad[2], y+h-rad[2], rad[2], 0, math.Pi/2, false)
	}
	p.L(x+rad[3], y+h)
	if rad[3] > 0 {
		p.Arc(x+rad[3], y+h-rad[3], rad[3], math.Pi/2, math.Pi, false)
	}
	p.L(x, y+rad[0])
	if rad[0] > 0 {
		p.Arc(x+rad[0], y+rad[0], rad[0], math.Pi, 3*math.Pi/2, false)
	}
	p.Z()
	return &scene.Path{D: p.D, Fill: fill, FillG: g, Stroke: stroke, SW: sw}
}

// clipRect 把矩形裁到绘图区里。
func (c *cart) clipRect(x, y, w, h float64) (float64, float64, float64, float64, bool) {
	p := c.plot
	x0, y0 := math.Max(x, p[0]-0.5), math.Max(y, p[1]-0.5)
	x1, y1 := math.Min(x+w, p[0]+p[2]+0.5), math.Min(y+h, p[1]+p[3]+0.5)
	if x1 <= x0 || y1 <= y0 {
		return 0, 0, 0, 0, false
	}
	return x0, y0, x1 - x0, y1 - y0, true
}

func (c *cart) drawBars(s *series, slot barSlot, tips bool) {
	r := c.r
	base, val, baseY := c.axesOf(s)
	spans := c.stacks[s.idx]
	sStyle := getObj(s.opt, "itemStyle")
	radDef := radiiOf(sStyle, [4]float64{})
	showBg := getBool(s.opt, false, "showBackground")
	bgCol := colorOf(get(s.opt, "backgroundStyle", "color"))
	if bgCol == "" {
		bgCol = "#b4b4b433"
	}
	stroke := colorOf(sStyle["borderColor"])
	sw := getNum(sStyle, 0, "borderWidth")
	for i, it := range s.items {
		bv := it.val(0)
		if baseY {
			bv = it.val(1)
		}
		if !base.inView(bv) || i >= len(spans) || math.IsNaN(spans[i].hi) {
			continue
		}
		sp := spans[i]
		lo := sp.lo
		if s.stack == "" {
			lo = val.baseValue()
		}
		if val.kind == "log" && lo <= 0 {
			lo = val.min
		}
		center := base.px(bv)
		if math.IsNaN(center) {
			continue
		}
		v0, v1 := val.px(lo), val.px(sp.hi)
		if math.IsNaN(v0) || math.IsNaN(v1) {
			continue
		}
		var x, y, w, h float64
		var bx, by, bw, bh float64
		if baseY {
			// 横向：基轴为 y，slot 偏移沿 y 向下为正（y 轴像素方向与值相反）
			y = center + slot.offset
			h = slot.width
			x, w = math.Min(v0, v1), math.Abs(v1-v0)
			bx, by, bw, bh = c.plot[0], y, c.plot[2], h
		} else {
			x = center + slot.offset
			w = slot.width
			y, h = math.Min(v0, v1), math.Abs(v1-v0)
			bx, by, bw, bh = x, c.plot[1], w, c.plot[3]
		}
		if showBg {
			r.mid = append(r.mid, &scene.Rect{X: bx, Y: by, W: bw, H: bh, Fill: bgCol})
		}
		var ok bool
		x, y, w, h, ok = c.clipRect(x, y, w, h)
		if !ok {
			continue
		}
		fill, g := r.fillOf(s, it, i, x, y, w, h)
		fill, g = applyOpacity(fill, g, opacityOf(s, it, 1))
		rad := radiiOf(it.style, radDef)
		neg := sp.hi < lo
		if neg {
			// 负值的柱子圆角朝下（或朝左）
			if baseY {
				rad = [4]float64{rad[1], rad[0], rad[3], rad[2]}
			} else {
				rad = [4]float64{rad[3], rad[2], rad[1], rad[0]}
			}
		}
		st := stroke
		if col := colorOf(it.style["borderColor"]); col != "" {
			st = col
		}
		el := rectItem(x, y, w, h, rad, fill, g, st, sw)
		v := it.val(1) // 数据项自己的值（堆叠时也显示本项的值）
		if baseY {
			v = it.val(0)
		}
		if tips {
			setTip(el, r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: r.itemFill(s, it, i), Label: it.name, Value: c.coordVal(s, val, v, true)}}}))
		}
		r.mid = append(r.mid, el)
		if lb := mergeLabel(s.opt, it); getBool(lb, false, "show") {
			c.barLabel(s, it, i, lb, x, y, w, h, v, baseY, neg, fill)
		}
	}
}

func setTip(el scene.Item, tip *int) {
	switch x := el.(type) {
	case *scene.Rect:
		x.Tip = tip
	case *scene.Path:
		x.Tip = tip
	case *scene.Circle:
		x.Tip = tip
	case *scene.Text:
		x.Tip = tip
	}
}

// mergeLabel 合并系列与数据项的 label 配置（数据项优先）。
func mergeLabel(so obj, it *item) obj {
	out := obj{}
	for k, v := range getObj(so, "label") {
		out[k] = v
	}
	if it != nil {
		for k, v := range it.label {
			out[k] = v
		}
	}
	return out
}

// labelText 按 formatter 生成标签文字。
func (r *renderer) labelText(lb obj, s *series, it *item, cval string, pct string) string {
	ctx := tplCtx{a: s.name, c: cval, d: pct, dims: s.dims}
	if it != nil {
		ctx.b = it.name
		ctx.vals = it.raw
	}
	if f, ok := lb["formatter"].(string); ok {
		return applyTpl(f, ctx)
	}
	return cval
}

func (c *cart) barLabel(s *series, it *item, i int, lb obj, x, y, w, h, v float64, baseY, neg bool, fill string) {
	r := c.r
	size, col, weight := textStyle(lb, 12, "", false)
	_, valAx, _ := c.axesOf(s)
	text := r.labelText(lb, s, it, r.labelVal(s, valAx, v), "")
	if text == "" {
		return
	}
	pos := getStr(lb, "inside", "position")
	dist := getNum(lb, 5, "distance")
	t := &scene.Text{S: text, Size: size, Weight: weight}
	inside := true
	cx, cy := x+w/2, y+h/2
	switch pos {
	case "top":
		t.X, t.Y, t.Anchor, t.Baseline, inside = cx, y-dist, "middle", "bottom", false
	case "bottom":
		t.X, t.Y, t.Anchor, t.Baseline, inside = cx, y+h+dist, "middle", "top", false
	case "left":
		t.X, t.Y, t.Anchor, t.Baseline, inside = x-dist, cy, "end", "middle", false
	case "right":
		t.X, t.Y, t.Anchor, t.Baseline, inside = x+w+dist, cy, "start", "middle", false
	case "insideTop":
		t.X, t.Y, t.Anchor, t.Baseline = cx, y+dist, "middle", "top"
	case "insideBottom":
		t.X, t.Y, t.Anchor, t.Baseline = cx, y+h-dist, "middle", "bottom"
	case "insideLeft":
		t.X, t.Y, t.Anchor, t.Baseline = x+dist, cy, "start", "middle"
	case "insideRight":
		t.X, t.Y, t.Anchor, t.Baseline = x+w-dist, cy, "end", "middle"
	default:
		t.X, t.Y, t.Anchor, t.Baseline = cx, cy, "middle", "middle"
	}
	// 负值柱子的外侧标签翻到另一边
	if neg && !inside {
		switch pos {
		case "top":
			t.Y, t.Baseline = y+h+dist, "top"
		case "right":
			t.X, t.Anchor = x-dist, "end"
		}
	}
	if rot := getNum(lb, 0, "rotate"); rot != 0 {
		t.Rot = -rot
	}
	if col == "" {
		if inside {
			col = scene.Contrast(fill, "#333333", "#ffffff")
		} else {
			col = r.th.Chart.Text
		}
	}
	t.Color = col
	if inside {
		// 放不下的内部标签不画
		tw := r.textW(text, size)
		if (!baseY && (tw > w+8 || r.lineH(size) > h+2) && t.Rot == 0) || (baseY && (tw > w || r.lineH(size) > h+4)) {
			return
		}
	}
	r.labels = append(r.labels, t)
}

// ---------- 折线 ----------

type pt struct {
	x, y float64
	ok   bool
	i    int
}

func smoothOf(v any) float64 {
	switch x := v.(type) {
	case bool:
		if x {
			return 0.5
		}
	case float64:
		return clamp(x, 0, 1)
	}
	return 0
}

// linePath 生成折线路径（直线、阶梯或 ECharts 的平滑算法），pts 中不含空值。first 为 false 时第一个点用 L 接上。
func linePath(p *scene.PathBuilder, pts []pt, smooth float64, step string, first bool) {
	if len(pts) == 0 {
		return
	}
	if first {
		p.M(pts[0].x, pts[0].y)
	} else {
		p.L(pts[0].x, pts[0].y)
	}
	if step != "" {
		for i := 1; i < len(pts); i++ {
			a, b := pts[i-1], pts[i]
			switch step {
			case "end":
				p.L(a.x, b.y)
			case "middle":
				m := (a.x + b.x) / 2
				p.L(m, a.y).L(m, b.y)
			default:
				p.L(b.x, a.y)
			}
			p.L(b.x, b.y)
		}
		return
	}
	if smooth <= 0 || len(pts) < 3 {
		for _, q := range pts[1:] {
			p.L(q.x, q.y)
		}
		return
	}
	// 与 ECharts poly.ts 的 drawSegment 相同：控制点限制在相邻两点的包围盒里，不会冲过极值
	cpx0, cpy0 := pts[0].x, pts[0].y
	prevX, prevY := pts[0].x, pts[0].y
	for k := 1; k < len(pts); k++ {
		x, y := pts[k].x, pts[k].y
		var cpx1, cpy1, nextCpx0, nextCpy0 float64
		if k+1 >= len(pts) {
			cpx1, cpy1 = x, y
			nextCpx0, nextCpy0 = x, y
		} else {
			nx, ny := pts[k+1].x, pts[k+1].y
			vx, vy := nx-prevX, ny-prevY
			dx0, dy0 := x-prevX, y-prevY
			dx1, dy1 := nx-x, ny-y
			lenPrev := math.Hypot(dx0, dy0)
			lenNext := math.Hypot(dx1, dy1)
			if lenPrev+lenNext == 0 || lenPrev == 0 || lenNext == 0 {
				cpx1, cpy1 = x, y
				nextCpx0, nextCpy0 = x, y
			} else {
				ratio := lenNext / (lenNext + lenPrev)
				nextCpx0 = x + vx*smooth*ratio
				nextCpy0 = y + vy*smooth*ratio
				nextCpx0 = math.Min(nextCpx0, math.Max(nx, x))
				nextCpy0 = math.Min(nextCpy0, math.Max(ny, y))
				nextCpx0 = math.Max(nextCpx0, math.Min(nx, x))
				nextCpy0 = math.Max(nextCpy0, math.Min(ny, y))
				vx, vy = nextCpx0-x, nextCpy0-y
				cpx1 = x - vx*lenPrev/lenNext
				cpy1 = y - vy*lenPrev/lenNext
				cpx1 = math.Min(cpx1, math.Max(prevX, x))
				cpy1 = math.Min(cpy1, math.Max(prevY, y))
				cpx1 = math.Max(cpx1, math.Min(prevX, x))
				cpy1 = math.Max(cpy1, math.Min(prevY, y))
				vx, vy = x-cpx1, y-cpy1
				nextCpx0 = x + vx*lenNext/lenPrev
				nextCpy0 = y + vy*lenNext/lenPrev
			}
		}
		p.C(cpx0, cpy0, cpx1, cpy1, x, y)
		cpx0, cpy0 = nextCpx0, nextCpy0
		prevX, prevY = x, y
	}
}

func stepOf(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "start"
		}
	case string:
		switch x {
		case "start", "middle", "end":
			return x
		}
	}
	return ""
}

func (c *cart) drawLine(s *series, tips bool) {
	r := c.r
	base, val, baseY := c.axesOf(s)
	spans := c.stacks[s.idx]
	color := r.seriesColor(s)
	ls := getObj(s.opt, "lineStyle")
	lw := getNum(ls, 2, "width")
	lcol := colorOf(ls["color"])
	if lcol == "" {
		lcol = color
	}
	lop := clamp(getNum(ls, 1, "opacity"), 0, 1)
	dash := dashOf(ls["type"], lw)
	smooth := smoothOf(s.opt["smooth"])
	step := stepOf(s.opt["step"])
	connect := getBool(s.opt, false, "connectNulls")
	// 各点的像素位置
	var all []pt
	var lows []pt
	for i, it := range s.items {
		bv := it.val(0)
		if baseY {
			bv = it.val(1)
		}
		if base.kind == "category" && !base.inView(bv) {
			continue
		}
		if base.kind != "category" && !base.inView(bv) {
			continue
		}
		q := pt{i: i}
		lo := pt{i: i}
		if i < len(spans) && !math.IsNaN(spans[i].hi) {
			bp := base.px(bv)
			vp := val.px(spans[i].hi)
			lv := spans[i].lo
			if s.stack == "" {
				lv = val.baseValue()
			}
			if val.kind == "log" && lv <= 0 {
				lv = val.min
			}
			lp := val.px(lv)
			if !math.IsNaN(bp) && !math.IsNaN(vp) {
				if baseY {
					q.x, q.y, lo.x, lo.y = vp, bp, lp, bp
				} else {
					q.x, q.y, lo.x, lo.y = bp, vp, bp, lp
				}
				q.ok, lo.ok = true, true
			}
		}
		all = append(all, q)
		lows = append(lows, lo)
	}
	// 按空值切段（connectNulls 时跳过空值连起来）
	var segs [][]pt
	var lowSegs [][]pt
	var cur, curLow []pt
	for k, q := range all {
		if !q.ok {
			if !connect && len(cur) > 0 {
				segs, lowSegs = append(segs, cur), append(lowSegs, curLow)
				cur, curLow = nil, nil
			}
			continue
		}
		cur, curLow = append(cur, q), append(curLow, lows[k])
	}
	if len(cur) > 0 {
		segs, lowSegs = append(segs, cur), append(lowSegs, curLow)
	}
	// 点数远多于像素时按像素列抽稀（保留每列的首、末、最高、最低点，形状不变）
	if !baseY && smooth == 0 && step == "" {
		limit := int(math.Max(c.plot[2], 100) * 2)
		for k := range segs {
			if len(segs[k]) > limit {
				segs[k] = decimate(segs[k])
				lowSegs[k] = decimate(lowSegs[k])
			}
		}
	}
	// 面积
	if as, ok := s.opt["areaStyle"]; ok && as != nil {
		ao := asObj(as)
		op := clamp(getNum(ao, 0.7, "opacity"), 0, 1)
		for k, seg := range segs {
			if len(seg) < 1 {
				continue
			}
			p := scene.P()
			linePath(p, seg, smooth, step, true)
			low := lowSegs[k]
			rev := make([]pt, len(low))
			for j := range low {
				rev[j] = low[len(low)-1-j]
			}
			if s.stack != "" {
				linePath(p, rev, smooth, reverseStep(step), false)
			} else {
				p.L(rev[0].x, rev[0].y).L(rev[len(rev)-1].x, rev[len(rev)-1].y)
			}
			p.Z()
			x0, y0, x1, y1, _ := scene.Bounds(p.D)
			fill, g := styleColor(ao, x0, y0, x1-x0, y1-y0)
			if fill == "" && g == nil {
				fill = color
			}
			fill, g = applyOpacity(fill, g, op)
			r.mid = append(r.mid, &scene.Path{D: p.D, Fill: fill, FillG: g})
		}
	}
	// 线
	for _, seg := range segs {
		if len(seg) < 2 {
			continue
		}
		p := scene.P()
		linePath(p, seg, smooth, step, true)
		r.mid = append(r.mid, &scene.Path{D: p.D, Stroke: scene.Alpha(lcol, lop), SW: lw, Dash: dash, Join: "round", Cap: "round"})
	}
	// 拐点与提示
	symbol := getStr(s.opt, "emptyCircle", "symbol")
	size := symbolSizeOf(s.opt["symbolSize"], 4)
	n := 0
	for _, q := range all {
		if q.ok {
			n++
		}
	}
	show := getBool(s.opt, true, "showSymbol")
	if show && !getBool(s.opt, false, "showAllSymbol") {
		// 点太密时不画拐点（ECharts showAllSymbol: 'auto' 的效果）
		if n > 1 && math.Abs(base.span())/float64(n) < size[0]+6 {
			show = false
		}
	}
	for _, q := range all {
		if !q.ok {
			continue
		}
		it := s.items[q.i]
		if show && symbol != "none" {
			fill := r.itemFill(s, it, q.i)
			r.mid = append(r.mid, symbolItem(symbol, q.x, q.y, size[0], size[1], fill, r.th.Bg, getNum(s.opt, 2, "itemStyle", "borderWidth")))
		}
		if tips {
			hr := math.Max(size[0]/2+3, 6)
			v := it.val(1)
			if baseY {
				v = it.val(0)
			}
			tip := r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: r.itemFill(s, it, q.i), Label: it.name, Value: c.coordVal(s, val, v, true)}}})
			r.hits = append(r.hits, &scene.Circle{Base: scene.Base{Tip: tip}, CX: q.x, CY: q.y, R: hr})
		}
		if lb := mergeLabel(s.opt, it); getBool(lb, false, "show") {
			v := it.val(1)
			if baseY {
				v = it.val(0)
			}
			c.pointLabel(s, it, lb, q.x, q.y, size[1], r.labelVal(s, val, v), "top")
		}
	}
	_ = val
}

// decimate 按整数像素列合并连续的点：每列保留首、末、最高、最低点（M4 抽稀）。
func decimate(seg []pt) []pt {
	out := make([]pt, 0, 1024)
	for i := 0; i < len(seg); {
		bx := math.Floor(seg[i].x)
		j, mn, mx := i, i, i
		for j < len(seg) && math.Floor(seg[j].x) == bx {
			if seg[j].y < seg[mn].y {
				mn = j
			}
			if seg[j].y > seg[mx].y {
				mx = j
			}
			j++
		}
		idx := []int{i, mn, mx, j - 1}
		sort.Ints(idx)
		last := -1
		for _, k := range idx {
			if k != last {
				out = append(out, seg[k])
				last = k
			}
		}
		i = j
	}
	return out
}

func reverseStep(step string) string {
	switch step {
	case "start":
		return "end"
	case "end":
		return "start"
	}
	return step
}

// pointLabel 点上的标签（折线、散点）。
func (c *cart) pointLabel(s *series, it *item, lb obj, x, y, symH float64, cval, defPos string) {
	r := c.r
	size, col, weight := textStyle(lb, 12, r.th.Chart.Text, false)
	text := r.labelText(lb, s, it, cval, "")
	if text == "" {
		return
	}
	dist := getNum(lb, 5, "distance")
	t := &scene.Text{S: text, Size: size, Color: col, Weight: weight}
	switch getStr(lb, defPos, "position") {
	case "bottom":
		t.X, t.Y, t.Anchor, t.Baseline = x, y+symH/2+dist, "middle", "top"
	case "left":
		t.X, t.Y, t.Anchor, t.Baseline = x-symH/2-dist, y, "end", "middle"
	case "right":
		t.X, t.Y, t.Anchor, t.Baseline = x+symH/2+dist, y, "start", "middle"
	case "inside":
		t.X, t.Y, t.Anchor, t.Baseline = x, y, "middle", "middle"
	default:
		t.X, t.Y, t.Anchor, t.Baseline = x, y-symH/2-dist, "middle", "bottom"
	}
	if rot := getNum(lb, 0, "rotate"); rot != 0 {
		t.Rot = -rot
	}
	r.labels = append(r.labels, t)
}

// ---------- 散点 ----------

func (c *cart) drawScatter(s *series, tips bool) {
	r := c.r
	xa, ya := c.xa(s), c.ya(s)
	symbol := getStr(s.opt, "circle", "symbol")
	defSize := symbolSizeOf(s.opt["symbolSize"], 10)
	vm := r.visualFor(s)
	for i, it := range s.items {
		x, y := it.val(0), it.val(1)
		if !xa.inView(x) || !ya.inView(y) {
			continue
		}
		px, py := xa.px(x), ya.px(y)
		if math.IsNaN(px) || math.IsNaN(py) {
			continue
		}
		if px < c.plot[0]-1 || px > c.plot[0]+c.plot[2]+1 || py < c.plot[1]-1 || py > c.plot[1]+c.plot[3]+1 {
			continue
		}
		size := defSize
		if v, ok := it.opt["symbolSize"]; ok && it.opt != nil {
			size = symbolSizeOf(v, size[0])
		}
		if vm != nil {
			if sz, ok := vm.sizeOf(s, it); ok {
				size = [2]float64{sz, sz}
			}
		}
		sym := symbol
		if it.opt != nil {
			sym = getStr(it.opt, sym, "symbol")
		}
		fill := r.itemFill(s, it, i)
		fill = scene.Alpha(fill, opacityOf(s, it, 0.8))
		el := symbolItem(sym, px, py, size[0], size[1], fill, r.th.Bg, getNum(s.opt, 0, "itemStyle", "borderWidth"))
		if col := colorOf(getObj(s.opt, "itemStyle")["borderColor"]); col != "" {
			setStroke(el, col, math.Max(getNum(s.opt, 1, "itemStyle", "borderWidth"), 0.5))
		}
		if tips {
			title := s.name
			label := it.name
			tip := r.sc.AddTip(scene.Tip{Title: title, Rows: []scene.TipRow{{Color: r.itemFill(s, it, i), Label: label, Value: c.coordVal(s, xa, x, false) + ", " + c.coordVal(s, ya, y, true)}}})
			setTip(el, tip)
		}
		r.mid = append(r.mid, el)
		if lb := mergeLabel(s.opt, it); getBool(lb, false, "show") {
			c.pointLabel(s, it, lb, px, py, size[1], c.coordValLabel(s, ya, y), "top")
		}
	}
}

func setStroke(el scene.Item, col string, w float64) {
	switch x := el.(type) {
	case *scene.Circle:
		x.Stroke, x.SW = col, w
	case *scene.Rect:
		x.Stroke, x.SW = col, w
	case *scene.Path:
		x.Stroke, x.SW = col, w
	}
}

// ---------- 热力图 ----------

func (c *cart) drawHeatmap(s *series, tips bool) {
	r := c.r
	xa, ya := c.xa(s), c.ya(s)
	cw, ch := xa.band(), ya.band()
	if cw == 0 {
		cw = 10
	}
	if ch == 0 {
		ch = 10
	}
	st := getObj(s.opt, "itemStyle")
	bw := getNum(st, 0, "borderWidth")
	bc := colorOf(st["borderColor"])
	if bc == "" && bw > 0 {
		bc = r.th.Bg
	}
	vm := r.visualFor(s)
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, it := range s.items {
		if v := it.val(2); !math.IsNaN(v) {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	for i, it := range s.items {
		x, y, v := it.val(0), it.val(1), it.val(2)
		if !xa.inView(x) || !ya.inView(y) {
			continue
		}
		px, py := xa.px(x), ya.px(y)
		if math.IsNaN(px) || math.IsNaN(py) {
			continue
		}
		var fill string
		if col := colorOf(it.style["color"]); col != "" {
			fill = col
		} else if vm != nil {
			col, ok := vm.colorOf(s, it)
			if !ok {
				continue // 超出范围且没有 outOfRange 颜色：不画
			}
			fill = col
		} else if !math.IsNaN(v) {
			t := 0.5
			if hi > lo {
				t = (v - lo) / (hi - lo)
			}
			fill = lerpColors([]string{r.th.Chart.VisualLow, r.th.Chart.VisualMid, r.th.Chart.VisualHigh}, t)
		} else {
			continue
		}
		rx, ry, rw, rh, ok := c.clipRect(px-cw/2, py-ch/2, cw, ch)
		if !ok {
			continue
		}
		el := &scene.Rect{X: rx, Y: ry, W: rw, H: rh, Fill: fill, Stroke: bc, SW: bw}
		if tips {
			tip := r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: fill, Label: c.coordText(xa, x) + " / " + c.coordText(ya, y), Value: r.tipVal(s, nil, v)}}})
			el.Tip = tip
		}
		r.mid = append(r.mid, el)
		if lb := mergeLabel(s.opt, it); getBool(lb, false, "show") && !math.IsNaN(v) {
			size, col, weight := textStyle(lb, 12, "", false)
			if col == "" {
				col = scene.Contrast(fill, "#333333", "#ffffff")
			}
			text := r.labelText(lb, s, it, r.labelVal(s, nil, v), "")
			if r.textW(text, size) <= cw+2 && r.lineH(size) <= ch+4 {
				r.labels = append(r.labels, &scene.Text{X: px, Y: py, S: text, Size: size, Color: col, Weight: weight, Anchor: "middle", Baseline: "middle"})
			}
		}
		_ = i
	}
}

// ---------- 箱线图与 K 线 ----------

func (c *cart) drawBoxplot(s *series, tips bool) {
	r := c.r
	base, val, baseY := c.axesOf(s)
	band := c.baseBand(base)
	bwMin, bwMax := 7.0, 50.0
	if arr := asArr(s.opt["boxWidth"]); len(arr) == 2 {
		bwMin, bwMax = length(arr[0], band, 7), length(arr[1], band, 50)
	}
	bw := clamp(band*0.6, bwMin, bwMax)
	st := getObj(s.opt, "itemStyle")
	stroke := colorOf(st["borderColor"])
	if stroke == "" {
		stroke = r.seriesColor(s)
	}
	fill := colorOf(st["color"])
	if fill == "" {
		fill = r.th.Bg
	}
	sw := getNum(st, 1, "borderWidth")
	for i, it := range s.items {
		if !base.inView(it.val(0)) || len(it.vals) < 6 {
			continue
		}
		center := base.px(it.val(0))
		ps := make([]float64, 5)
		bad := false
		for k := 0; k < 5; k++ {
			ps[k] = val.px(it.val(k + 1))
			if math.IsNaN(ps[k]) {
				bad = true
			}
		}
		if bad || math.IsNaN(center) {
			continue
		}
		stc := stroke
		if col := colorOf(it.style["borderColor"]); col != "" {
			stc = col
		}
		var els []scene.Item
		if baseY {
			els = append(els,
				&scene.Line{X1: ps[0], Y1: center, X2: ps[1], Y2: center, Stroke: stc, SW: sw},
				&scene.Line{X1: ps[3], Y1: center, X2: ps[4], Y2: center, Stroke: stc, SW: sw},
				&scene.Line{X1: ps[0], Y1: center - bw/2, X2: ps[0], Y2: center + bw/2, Stroke: stc, SW: sw},
				&scene.Line{X1: ps[4], Y1: center - bw/2, X2: ps[4], Y2: center + bw/2, Stroke: stc, SW: sw})
			box := &scene.Rect{X: math.Min(ps[1], ps[3]), Y: center - bw/2, W: math.Abs(ps[3] - ps[1]), H: bw, Fill: fill, Stroke: stc, SW: sw}
			els = append(els, box, &scene.Line{X1: ps[2], Y1: center - bw/2, X2: ps[2], Y2: center + bw/2, Stroke: stc, SW: sw})
		} else {
			els = append(els,
				&scene.Line{X1: center, Y1: ps[0], X2: center, Y2: ps[1], Stroke: stc, SW: sw},
				&scene.Line{X1: center, Y1: ps[3], X2: center, Y2: ps[4], Stroke: stc, SW: sw},
				&scene.Line{X1: center - bw/2, Y1: ps[0], X2: center + bw/2, Y2: ps[0], Stroke: stc, SW: sw},
				&scene.Line{X1: center - bw/2, Y1: ps[4], X2: center + bw/2, Y2: ps[4], Stroke: stc, SW: sw})
			box := &scene.Rect{X: center - bw/2, Y: math.Min(ps[1], ps[3]), W: bw, H: math.Abs(ps[3] - ps[1]), Fill: fill, Stroke: stc, SW: sw}
			els = append(els, box, &scene.Line{X1: center - bw/2, Y1: ps[2], X2: center + bw/2, Y2: ps[2], Stroke: stc, SW: sw})
		}
		r.mid = append(r.mid, els...)
		if tips {
			title := it.name
			if title == "" {
				title = s.name
			}
			rows := []scene.TipRow{{Color: stc, Label: s.name}}
			for k, nm := range []string{"max", "Q3", "median", "Q1", "min"} {
				rows = append(rows, scene.TipRow{Label: nm, Value: r.tipVal(s, c.valAxisOf(s), it.val(5-k))})
			}
			tip := r.sc.AddTip(scene.Tip{Title: title, Rows: rows})
			var hit *scene.Rect
			if baseY {
				lo, hi := math.Min(ps[0], ps[4]), math.Max(ps[0], ps[4])
				hit = &scene.Rect{X: lo, Y: center - bw/2, W: hi - lo, H: bw}
			} else {
				lo, hi := math.Min(ps[0], ps[4]), math.Max(ps[0], ps[4])
				hit = &scene.Rect{X: center - bw/2, Y: lo, W: bw, H: hi - lo}
			}
			hit.Tip = tip
			r.hits = append(r.hits, hit)
		}
		_ = i
	}
}

func (c *cart) drawCandles(s *series, tips bool) {
	r := c.r
	base, val, baseY := c.axesOf(s)
	band := c.baseBand(base)
	bw := band * 0.7
	if v, ok := s.opt["barWidth"]; ok {
		bw = length(v, band, bw)
	}
	if v, ok := s.opt["barMaxWidth"]; ok {
		bw = math.Min(bw, length(v, band, bw))
	} else {
		bw = math.Min(bw, 20)
	}
	bw = math.Max(bw, 1)
	st := getObj(s.opt, "itemStyle")
	up := colorOf(st["color"])
	if up == "" {
		up = "#eb5454"
	}
	down := colorOf(st["color0"])
	if down == "" {
		down = "#47b262"
	}
	upB := colorOf(st["borderColor"])
	if upB == "" {
		upB = up
	}
	downB := colorOf(st["borderColor0"])
	if downB == "" {
		downB = down
	}
	for i, it := range s.items {
		if !base.inView(it.val(0)) || len(it.vals) < 5 {
			continue
		}
		center := base.px(it.val(0))
		o, cl, lo, hi := it.val(1), it.val(2), it.val(3), it.val(4)
		po, pc, pl, ph := val.px(o), val.px(cl), val.px(lo), val.px(hi)
		if math.IsNaN(center) || math.IsNaN(po) || math.IsNaN(pc) {
			continue
		}
		fill, border := up, upB
		if cl < o {
			fill, border = down, downB
		}
		var els []scene.Item
		if !math.IsNaN(pl) && !math.IsNaN(ph) {
			if baseY {
				els = append(els, &scene.Line{X1: pl, Y1: center, X2: ph, Y2: center, Stroke: border})
			} else {
				els = append(els, &scene.Line{X1: center, Y1: pl, X2: center, Y2: ph, Stroke: border})
			}
		}
		var body *scene.Rect
		if baseY {
			body = &scene.Rect{X: math.Min(po, pc), Y: center - bw/2, W: math.Max(math.Abs(pc-po), 1), H: bw, Fill: fill, Stroke: border}
		} else {
			body = &scene.Rect{X: center - bw/2, Y: math.Min(po, pc), W: bw, H: math.Max(math.Abs(pc-po), 1), Fill: fill, Stroke: border}
		}
		els = append(els, body)
		if tips {
			title := it.name
			if title == "" {
				title = s.name
			}
			tip := r.sc.AddTip(scene.Tip{Title: title, Rows: []scene.TipRow{
				{Color: fill, Label: s.name},
				{Label: "open", Value: r.tipVal(s, c.valAxisOf(s), o)}, {Label: "close", Value: r.tipVal(s, c.valAxisOf(s), cl)},
				{Label: "lowest", Value: r.tipVal(s, c.valAxisOf(s), lo)}, {Label: "highest", Value: r.tipVal(s, c.valAxisOf(s), hi)}}})
			body.Tip = tip
			if len(els) > 1 {
				if l, ok := els[0].(*scene.Line); ok {
					l.Tip = tip
				}
			}
		}
		r.mid = append(r.mid, els...)
		_ = i
	}
}

// lerpColors 在一组颜色间按 t（0~1）插值。
func lerpColors(cols []string, t float64) string {
	if len(cols) == 0 {
		return "#000000"
	}
	if len(cols) == 1 || math.IsNaN(t) {
		return cols[0]
	}
	t = clamp(t, 0, 1)
	f := t * float64(len(cols)-1)
	i := int(math.Floor(f))
	if i >= len(cols)-1 {
		return cols[len(cols)-1]
	}
	return scene.Mix(cols[i], cols[i+1], f-float64(i))
}
