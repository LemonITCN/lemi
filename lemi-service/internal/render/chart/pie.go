package chart

import (
	"math"
	"sort"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// sector 扇形路径：屏幕坐标下 a0→a1 顺时针（弧度，0 指向右）。
func sectorPath(cx, cy, r0, r1, a0, a1 float64) *scene.PathBuilder {
	p := scene.P()
	if a1-a0 >= 2*math.Pi-1e-6 {
		// 整圆（环）：两段半圆，内圈反向
		p.Arc(cx, cy, r1, a0, a0+math.Pi, true)
		p.Arc(cx, cy, r1, a0+math.Pi, a0+2*math.Pi, false)
		p.Z()
		if r0 > 0 {
			p.Arc(cx, cy, r0, a0, a0-math.Pi, true)
			p.Arc(cx, cy, r0, a0-math.Pi, a0-2*math.Pi, false)
			p.Z()
		}
		return p
	}
	p.Arc(cx, cy, r1, a0, a1, true)
	if r0 > 0 {
		p.Arc(cx, cy, r0, a1, a0, false)
	} else {
		p.L(cx, cy)
	}
	p.Z()
	return p
}

type pieLabel struct {
	text      string
	ax, ay    float64 // 扇形外沿的起点
	y         float64 // 标签所在 y（避让后）
	right     bool
	color     string
	mid       float64
	r         float64
	size      float64
	tcol      string
	weight    int
	lineShow  bool
	len1      float64
	len2      float64
	lineColor string
}

func (r *renderer) drawPie(s *series) {
	r.drawn = true
	W, H := r.w, r.h
	cx := length(asArrAt(s.opt["center"], 0), W, W/2)
	cy := length(asArrAt(s.opt["center"], 1), H, H/2)
	size := math.Min(W, H) / 2
	r0, r1 := 0.0, size*0.75
	if rv, ok := s.opt["radius"]; ok && rv != nil {
		if arr := asArr(rv); arr != nil {
			if len(arr) >= 2 {
				r0, r1 = length(arr[0], size, 0), length(arr[1], size, size*0.75)
			} else if len(arr) == 1 {
				r1 = length(arr[0], size, size*0.75)
			}
		} else {
			r1 = length(rv, size, size*0.75)
		}
	}
	if r0 > r1 {
		r0, r1 = r1, r0
	}
	extra := 0.0
	if lb := getObj(s.opt, "label"); getBool(lb, true, "show") {
		if p := getStr(lb, "outside", "position"); p != "inside" && p != "inner" && p != "center" {
			extra = 26
		}
	}
	var k float64
	cx, cy, k = r.fitRound(cx, cy, r1, has(s.opt, "center"), extra)
	r0, r1 = r0*k, r1*k
	rose := getStr(s.opt, "", "roseType")
	if b, ok := s.opt["roseType"].(bool); ok && b {
		rose = "radius"
	}
	startDeg := getNum(s.opt, 90, "startAngle")
	clockwise := getBool(s.opt, true, "clockwise")
	minAngle := getNum(s.opt, 0, "minAngle") * math.Pi / 180
	type slot struct {
		it  *item
		i   int
		v   float64
		col string
	}
	var vis []slot
	sum, maxV := 0.0, 0.0
	for i, it := range s.items {
		col := r.dataItemColor(s, it, i)
		if r.hiddenNames[it.name] {
			continue
		}
		v := it.val(0)
		if math.IsNaN(v) {
			continue
		}
		v = math.Max(v, 0)
		vis = append(vis, slot{it, i, v, col})
		sum += v
		maxV = math.Max(maxV, v)
	}
	st := getObj(s.opt, "itemStyle")
	bc := colorOf(st["borderColor"])
	bw := getNum(st, 0, "borderWidth")
	if sum <= 0 {
		if getBool(s.opt, true, "showEmptyCircle") {
			col := colorOf(get(s.opt, "emptyCircleStyle", "color"))
			if col == "" {
				col = "#d3d3d3"
				if r.th.Dark {
					col = "#3a3a3a"
				}
			}
			r.mid = append(r.mid, &scene.Path{D: sectorPath(cx, cy, r0, r1, 0, 2*math.Pi).D, Fill: col})
		}
		return
	}
	dir := 1.0
	if !clockwise {
		dir = -1
	}
	a := -startDeg * math.Pi / 180
	// 每项的角度（含 minAngle 补偿）
	angles := make([]float64, len(vis))
	total := 2 * math.Pi
	if rose == "area" {
		for i := range vis {
			angles[i] = total / float64(len(vis))
		}
	} else {
		small, rest := 0.0, 0.0
		for i, sl := range vis {
			angles[i] = sl.v / sum * total
			if angles[i] < minAngle {
				small += minAngle
			} else {
				rest += sl.v
			}
		}
		if minAngle > 0 && small < total {
			for i, sl := range vis {
				if angles[i] < minAngle {
					angles[i] = minAngle
				} else {
					angles[i] = sl.v / rest * (total - small)
				}
			}
		}
	}
	lbBase := getObj(s.opt, "label")
	lineBase := getObj(s.opt, "labelLine")
	var labels []*pieLabel
	for k, sl := range vis {
		span := angles[k] * dir
		a0, a1 := a, a+span
		a = a1
		if a1 < a0 {
			a0, a1 = a1, a0
		}
		rr := r1
		if rose != "" && maxV > 0 {
			// 与 ECharts 一致：半径按 [0, 最大值] 线性映射到 [内半径, 外半径]
			rr = r0 + (r1-r0)*sl.v/maxV
		}
		fill := sl.col
		op := opacityOf(s, sl.it, 1)
		fill = scene.Alpha(fill, op)
		ist := mergeObj(st, sl.it.style)
		sb := bc
		if c := colorOf(ist["borderColor"]); c != "" {
			sb = c
		}
		sw := getNum(ist, bw, "borderWidth")
		if sw > 0 && sb == "" {
			sb = r.th.Bg
		}
		el := &scene.Path{D: sectorPath(cx, cy, r0, rr, a0, a1).D, Fill: fill, Stroke: sb, SW: sw, Join: "round"}
		pct := 0.0
		if sum > 0 {
			pct = sl.v / sum * 100
		}
		el.Tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: sl.col, Label: sl.it.name, Value: r.tipVal(s, nil, sl.v) + " (" + fmtFixed(pct, 2) + "%)"}}})
		r.mid = append(r.mid, el)
		// 标签
		lb := mergeObj(lbBase, sl.it.label)
		if !getBool(lb, true, "show") {
			continue
		}
		pctStr := fmtNum(roundTo(pct, int(clamp(getNum(s.opt, 2, "percentPrecision"), 0, 6))))
		text := sl.it.name
		if f, ok := lb["formatter"].(string); ok {
			text = applyTpl(f, tplCtx{a: s.name, b: sl.it.name, c: r.labelVal(s, nil, sl.v), d: pctStr, dims: s.dims, vals: sl.it.raw})
		}
		if text == "" {
			continue
		}
		mid := (a0 + a1) / 2
		size, tcol, weight := textStyle(lb, 12, "", false)
		pos := getStr(lb, "outside", "position")
		switch pos {
		case "inside", "inner":
			lr := (r0 + rr) / 2
			if r0 == 0 {
				lr = rr * 0.6
			}
			if tcol == "" {
				tcol = scene.Contrast(sl.col, "#333333", "#ffffff")
			}
			tx, ty := cx+lr*math.Cos(mid), cy+lr*math.Sin(mid)
			// 扇形太窄放不下就不画
			if (a1-a0)*lr < r.lineH(size)*0.8 {
				continue
			}
			r.labels = append(r.labels, &scene.Text{X: tx, Y: ty, S: text, Size: size, Color: tcol, Weight: weight, Anchor: "middle", Baseline: "middle", MaxW: math.Max(rr-r0, 40)})
		case "center":
			continue
		default:
			if tcol == "" {
				tcol = r.th.Chart.Text
			}
			ll := mergeObj(lineBase, getObj(sl.it.opt, "labelLine"))
			lcol := colorOf(get(ll, "lineStyle", "color"))
			if lcol == "" {
				lcol = sl.col
			}
			labels = append(labels, &pieLabel{text: text, ax: cx + rr*math.Cos(mid), ay: cy + rr*math.Sin(mid), mid: mid, r: rr,
				right: math.Cos(mid) >= 0, color: sl.col, size: size, tcol: tcol, weight: weight,
				lineShow: getBool(ll, true, "show"), len1: getNum(ll, 15, "length"), len2: getNum(ll, 15, "length2"), lineColor: lcol})
		}
	}
	r.layoutPieLabels(cx, cy, labels)
}

// fitRound 圆形图（饼、雷达、仪表盘、旭日）按 ECharts 的默认位置放；没写 center 且会压住顶部或底部的标题、图例时，
// 移到剩余区域的中间并按需缩小。返回新的圆心与半径缩放比例。extra 是圆外还要留的空间（外侧标签等）。
func (r *renderer) fitRound(cx, cy, rad float64, explicit bool, extra float64) (float64, float64, float64) {
	if explicit || rad <= 0 {
		return cx, cy, 1
	}
	top, bottom := r.usedTop, r.h-r.usedBottom
	if cy-rad-extra >= top && cy+rad+extra <= bottom {
		return cx, cy, 1
	}
	ncy := (top + bottom) / 2
	maxR := (bottom-top)/2 - extra
	k := 1.0
	if maxR < rad {
		k = math.Max(maxR, 20) / rad
	}
	return cx, ncy, k
}

func asArrAt(v any, i int) any {
	if a := asArr(v); i < len(a) {
		return a[i]
	}
	return nil
}

// layoutPieLabels 外侧标签避让：左右两侧分别按 y 排序后推开重叠的标签，再画折线引导线。
func (r *renderer) layoutPieLabels(cx, cy float64, labels []*pieLabel) {
	if len(labels) == 0 {
		return
	}
	for _, side := range []bool{false, true} {
		var list []*pieLabel
		for _, l := range labels {
			if l.right == side {
				l.y = l.ay + (l.len1)*math.Sin(l.mid)
				list = append(list, l)
			}
		}
		if len(list) == 0 {
			continue
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].y < list[j].y })
		lh := r.lineH(list[0].size) + 2
		top, bottom := 4+lh/2, r.h-4-lh/2
		// 向下推开
		for i := 1; i < len(list); i++ {
			if list[i].y < list[i-1].y+lh {
				list[i].y = list[i-1].y + lh
			}
		}
		// 超出底部时整体往上推
		if over := list[len(list)-1].y - bottom; over > 0 {
			list[len(list)-1].y = bottom
			for i := len(list) - 2; i >= 0; i-- {
				if list[i].y > list[i+1].y-lh {
					list[i].y = list[i+1].y - lh
				}
			}
		}
		if list[0].y < top {
			list[0].y = top
			for i := 1; i < len(list); i++ {
				if list[i].y < list[i-1].y+lh {
					list[i].y = list[i-1].y + lh
				}
			}
		}
		for _, l := range list {
			rr := l.r + l.len1
			dy := l.y - cy
			var ex float64
			if math.Abs(dy) < rr {
				ex = math.Sqrt(rr*rr - dy*dy)
			} else {
				ex = 0
			}
			sign := 1.0
			if !l.right {
				sign = -1
			}
			elbowX := cx + sign*ex
			// 引导线的拐点不能比扇形外沿更靠里
			if (l.right && elbowX < l.ax) || (!l.right && elbowX > l.ax) {
				elbowX = l.ax
			}
			endX := elbowX + sign*l.len2
			if l.lineShow {
				p := scene.P().M(l.ax, l.ay).L(elbowX, l.y).L(endX, l.y)
				r.labels = append(r.labels, &scene.Path{D: p.D, Stroke: l.lineColor, SW: 1})
			}
			tx := endX + sign*4
			anchor := "start"
			maxW := r.w - tx - 4
			if !l.right {
				anchor = "end"
				maxW = tx - 4
			}
			r.labels = append(r.labels, &scene.Text{X: tx, Y: l.y, S: l.text, Size: l.size, Color: l.tcol, Weight: l.weight, Anchor: anchor, Baseline: "middle", MaxW: math.Max(maxW, 20)})
		}
	}
}

// ---------- 漏斗 ----------

func (r *renderer) drawFunnel(s *series) {
	r.drawn = true
	W, H := r.w, r.h
	left := length(s.opt["left"], W, 80)
	top := length(s.opt["top"], H, 60)
	right := length(s.opt["right"], W, 80)
	bottom := length(s.opt["bottom"], H, 60)
	top = math.Max(top, r.usedTop+10)
	bottom = math.Max(bottom, r.usedBottom+10)
	x0, y0 := left, top
	w, h := W-left-right, H-top-bottom
	if v := length(s.opt["width"], W, -1); v > 0 {
		w = v
	}
	if v := length(s.opt["height"], H, -1); v > 0 {
		h = v
	}
	if w < 20 || h < 20 {
		return
	}
	minV, maxV := getNum(s.opt, 0, "min"), getNum(s.opt, 100, "max")
	minS := length(s.opt["minSize"], w, 0)
	maxS := length(s.opt["maxSize"], w, w)
	gap := getNum(s.opt, 0, "gap")
	sortDir := getStr(s.opt, "descending", "sort")
	align := getStr(s.opt, "center", "funnelAlign")
	type slot struct {
		it  *item
		i   int
		v   float64
		col string
	}
	var vis []slot
	for i, it := range s.items {
		col := r.dataItemColor(s, it, i)
		if r.hiddenNames[it.name] || math.IsNaN(it.val(0)) {
			continue
		}
		vis = append(vis, slot{it, i, it.val(0), col})
	}
	if len(vis) == 0 {
		return
	}
	switch sortDir {
	case "ascending":
		sort.SliceStable(vis, func(i, j int) bool { return vis[i].v < vis[j].v })
	case "none":
	default:
		sort.SliceStable(vis, func(i, j int) bool { return vis[i].v > vis[j].v })
	}
	sizeOf := func(v float64) float64 {
		if maxV == minV {
			return maxS
		}
		t := clamp((v-minV)/(maxV-minV), 0, 1)
		return minS + (maxS-minS)*t
	}
	n := len(vis)
	ih := (h - gap*float64(n-1)) / float64(n)
	lb := getObj(s.opt, "label")
	pos := getStr(lb, "outside", "position")
	sum := 0.0
	for _, sl := range vis {
		sum += sl.v
	}
	for k, sl := range vis {
		y := y0 + float64(k)*(ih+gap)
		wt := sizeOf(sl.v)
		var wb float64
		if k+1 < n {
			wb = sizeOf(vis[k+1].v)
		} else {
			wb = sizeOf(minV)
			if sortDir == "ascending" {
				wb = wt
			}
		}
		if sortDir == "ascending" {
			// 升序：上窄下宽
			if k > 0 {
				wt = sizeOf(vis[k-1].v)
			} else {
				wt = sizeOf(minV)
			}
			wb = sizeOf(sl.v)
		}
		xc := x0 + w/2
		var xt0, xb0 float64
		switch align {
		case "left":
			xt0, xb0 = x0, x0
		case "right":
			xt0, xb0 = x0+w-wt, x0+w-wb
		default:
			xt0, xb0 = xc-wt/2, xc-wb/2
		}
		p := scene.P().M(xt0, y).L(xt0+wt, y).L(xb0+wb, y+ih).L(xb0, y+ih).Z()
		fill := scene.Alpha(sl.col, opacityOf(s, sl.it, 1))
		st := mergeObj(getObj(s.opt, "itemStyle"), sl.it.style)
		bc := colorOf(st["borderColor"])
		bw := getNum(st, 0, "borderWidth")
		if bw > 0 && bc == "" {
			bc = r.th.Bg
		}
		el := &scene.Path{D: p.D, Fill: fill, Stroke: bc, SW: bw, Join: "round"}
		pct := 0.0
		if sum > 0 {
			pct = sl.v / sum * 100
		}
		el.Tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: sl.col, Label: sl.it.name, Value: r.tipVal(s, nil, sl.v)}}})
		r.mid = append(r.mid, el)
		ilb := mergeObj(lb, sl.it.label)
		if !getBool(ilb, true, "show") {
			continue
		}
		text := sl.it.name
		if f, ok := ilb["formatter"].(string); ok {
			text = applyTpl(f, tplCtx{a: s.name, b: sl.it.name, c: r.labelVal(s, nil, sl.v), d: fmtFixed(pct, 2), dims: s.dims, vals: sl.it.raw})
		}
		if text == "" {
			continue
		}
		size, tcol, weight := textStyle(ilb, 12, "", false)
		cyy := y + ih/2
		ipos := getStr(ilb, pos, "position")
		switch ipos {
		case "inside", "inner", "center":
			if tcol == "" {
				tcol = scene.Contrast(sl.col, "#333333", "#ffffff")
			}
			r.labels = append(r.labels, &scene.Text{X: xc, Y: cyy, S: text, Size: size, Color: tcol, Weight: weight, Anchor: "middle", Baseline: "middle", MaxW: math.Max((wt+wb)/2, 30)})
		case "left", "insideLeft":
			if tcol == "" {
				tcol = r.th.Chart.Text
			}
			ex := (xt0 + xb0) / 2
			r.labels = append(r.labels, &scene.Path{D: scene.P().M(ex, cyy).L(ex-20, cyy).D, Stroke: sl.col, SW: 1})
			r.labels = append(r.labels, &scene.Text{X: ex - 24, Y: cyy, S: text, Size: size, Color: tcol, Weight: weight, Anchor: "end", Baseline: "middle", MaxW: math.Max(ex-28, 20)})
		default:
			if tcol == "" {
				tcol = r.th.Chart.Text
			}
			ex := (xt0 + wt + xb0 + wb) / 2
			if getBool(getObj(s.opt, "labelLine"), true, "show") {
				r.labels = append(r.labels, &scene.Path{D: scene.P().M(ex, cyy).L(ex+20, cyy).D, Stroke: sl.col, SW: 1})
			}
			r.labels = append(r.labels, &scene.Text{X: ex + 24, Y: cyy, S: text, Size: size, Color: tcol, Weight: weight, Baseline: "middle", MaxW: math.Max(W-ex-28, 20)})
		}
	}
}
