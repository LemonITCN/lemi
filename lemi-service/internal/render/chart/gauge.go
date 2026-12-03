package chart

import (
	"math"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type colorStop struct {
	at    float64
	color string
}

func (r *renderer) drawGauge(s *series) {
	r.drawn = true
	o := s.opt
	W, H := r.w, r.h
	cx := length(asArrAt(o["center"], 0), W, W/2)
	cy := length(asArrAt(o["center"], 1), H, H/2)
	size := math.Min(W, H) / 2
	rad := length(o["radius"], size, size*0.75)
	var k float64
	cx, cy, k = r.fitRound(cx, cy, rad, has(o, "center"), 0)
	rad *= k
	start := getNum(o, 225, "startAngle")
	end := getNum(o, -45, "endAngle")
	clockwise := getBool(o, true, "clockwise")
	minV, maxV := getNum(o, 0, "min"), getNum(o, 100, "max")
	if maxV == minV {
		maxV = minV + 1
	}
	split := int(getNum(o, 10, "splitNumber"))
	if split <= 0 || split > 100 {
		split = 10
	}
	// 屏幕角度（弧度）：数学角取负；顺时针时角度递增
	sa := -start * math.Pi / 180
	ea := -end * math.Pi / 180
	if clockwise {
		for ea <= sa {
			ea += 2 * math.Pi
		}
		for ea-sa > 2*math.Pi+1e-9 {
			ea -= 2 * math.Pi
		}
	} else {
		for ea >= sa {
			ea -= 2 * math.Pi
		}
	}
	angleOf := func(v float64) float64 {
		t := clamp((v-minV)/(maxV-minV), 0, 1)
		return sa + (ea-sa)*t
	}
	arc := func(r0, r1, a0, a1 float64) *scene.PathBuilder {
		if a1 < a0 {
			a0, a1 = a1, a0
		}
		return sectorPath(cx, cy, r0, r1, a0, a1)
	}
	al := getObj(o, "axisLine")
	aw := getNum(al, 10, "lineStyle", "width")
	stops := []colorStop{{1, r.th.Chart.Gauge}}
	if cs := asArr(get(al, "lineStyle", "color")); len(cs) > 0 {
		stops = nil
		for _, c := range cs {
			pair := asArr(c)
			if len(pair) < 2 {
				continue
			}
			at, ok := toNum(pair[0])
			col := colorOf(pair[1])
			if !ok || col == "" {
				continue
			}
			stops = append(stops, colorStop{clamp(at, 0, 1), col})
		}
		if len(stops) == 0 {
			stops = []colorStop{{1, r.th.Chart.Gauge}}
		}
	}
	multi := len(stops) > 1
	if getBool(al, true, "show") {
		prev := 0.0
		for _, st := range stops {
			if st.at <= prev {
				continue
			}
			a0 := sa + (ea-sa)*prev
			a1 := sa + (ea-sa)*st.at
			r.back = append(r.back, &scene.Path{D: arc(rad-aw, rad, a0, a1).D, Fill: st.color})
			prev = st.at
		}
	}
	colorAt := func(v float64) string {
		t := clamp((v-minV)/(maxV-minV), 0, 1)
		for _, st := range stops {
			if t <= st.at+1e-9 {
				return st.color
			}
		}
		return stops[len(stops)-1].color
	}
	// 分隔线与刻度
	sl := getObj(o, "splitLine")
	slLen := length(sl["length"], aw, 10)
	slDist := getNum(sl, 10, "distance")
	slCol := colorOf(get(sl, "lineStyle", "color"))
	if slCol == "" {
		slCol = "#63677a"
		if r.th.Dark {
			slCol = "#b9b8ce"
		}
	}
	slW := getNum(sl, 3, "lineStyle", "width")
	tk := getObj(o, "axisTick")
	tkLen := length(tk["length"], aw, 6)
	tkDist := getNum(tk, 10, "distance")
	tkCol := colorOf(get(tk, "lineStyle", "color"))
	if tkCol == "" {
		tkCol = slCol
	}
	tkSplit := int(getNum(tk, 5, "splitNumber"))
	if tkSplit <= 0 || tkSplit > 50 {
		tkSplit = 5
	}
	inner := rad - aw
	radial := func(a, r0, r1 float64) (float64, float64, float64, float64) {
		return cx + r0*math.Cos(a), cy + r0*math.Sin(a), cx + r1*math.Cos(a), cy + r1*math.Sin(a)
	}
	for i := 0; i <= split; i++ {
		a := sa + (ea-sa)*float64(i)/float64(split)
		if getBool(sl, true, "show") {
			x1, y1, x2, y2 := radial(a, inner-slDist, inner-slDist-slLen)
			r.axes = append(r.axes, &scene.Line{X1: x1, Y1: y1, X2: x2, Y2: y2, Stroke: slCol, SW: slW})
		}
		if i < split && getBool(tk, true, "show") {
			for k := 1; k < tkSplit; k++ {
				ta := a + (ea-sa)/float64(split)*float64(k)/float64(tkSplit)
				x1, y1, x2, y2 := radial(ta, inner-tkDist, inner-tkDist-tkLen)
				r.axes = append(r.axes, &scene.Line{X1: x1, Y1: y1, X2: x2, Y2: y2, Stroke: tkCol, SW: getNum(tk, 1, "lineStyle", "width")})
			}
		}
	}
	// 刻度标签
	lb := getObj(o, "axisLabel")
	if getBool(lb, true, "show") {
		size, col, weight := textStyle(lb, 12, r.th.Chart.Text, false)
		dist := getNum(lb, 15, "distance")
		lr := inner - slDist - slLen - dist + 6
		fullCircle := math.Abs(ea-sa) >= 2*math.Pi-1e-6
		for i := 0; i <= split; i++ {
			if fullCircle && i == split {
				break
			}
			v := minV + (maxV-minV)*float64(i)/float64(split)
			a := sa + (ea-sa)*float64(i)/float64(split)
			text := fmtNum(roundTo(v, 6))
			if s.nf.set() {
				text = s.nf.one(v)
			}
			if f, ok := lb["formatter"].(string); ok {
				text = strings.ReplaceAll(f, "{value}", text)
			}
			if lc := colorOf(lb["color"]); lc == "" && col == "" {
				col = r.th.Chart.Text
			}
			c := col
			if isAutoColor(lb["color"]) {
				c = colorAt(v)
			}
			r.axes = append(r.axes, &scene.Text{X: cx + lr*math.Cos(a), Y: cy + lr*math.Sin(a), S: text, Size: size, Color: c, Weight: weight,
				Anchor: "middle", Baseline: "middle"})
		}
	}
	// 进度条、指针、标题与数值
	prog := getObj(o, "progress")
	showProg := getBool(prog, false, "show")
	pw := getNum(prog, aw, "width")
	ptr := getObj(o, "pointer")
	showPtr := getBool(ptr, true, "show")
	plen := length(ptr["length"], rad, rad*0.6)
	pwid := getNum(ptr, 6, "width")
	n := 0
	for _, it := range s.items {
		if !math.IsNaN(it.val(0)) {
			n++
		}
	}
	idx := 0
	for i, it := range s.items {
		v := it.val(0)
		if math.IsNaN(v) {
			continue
		}
		a := angleOf(v)
		col := colorOf(it.style["color"])
		if col == "" {
			col = colorOf(get(o, "itemStyle", "color"))
		}
		if col == "" {
			if multi {
				col = colorAt(v)
			} else if n > 1 {
				col = r.palColor(i)
			} else {
				col = r.palColor(s.idx)
			}
		}
		tip := r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: col, Label: it.name, Value: r.tipVal(s, nil, v)}}})
		if showProg {
			pr := rad
			if n > 1 {
				pr = rad - float64(idx)*(pw+2)
			}
			p := &scene.Path{D: arc(pr-pw, pr, sa, a).D, Fill: col}
			p.Tip = tip
			r.mid = append(r.mid, p)
		}
		if showPtr {
			pc := colorOf(get(ptr, "itemStyle", "color"))
			if pc == "" || isAutoColor(get(ptr, "itemStyle", "color")) {
				pc = col
			}
			tx, ty := cx+plen*math.Cos(a), cy+plen*math.Sin(a)
			nx, ny := -math.Sin(a), math.Cos(a)
			bx, by := cx-plen*0.08*math.Cos(a), cy-plen*0.08*math.Sin(a)
			p := scene.P().M(tx, ty).L(cx+nx*pwid/2, cy+ny*pwid/2).L(bx, by).L(cx-nx*pwid/2, cy-ny*pwid/2).Z()
			el := &scene.Path{D: p.D, Fill: pc, Join: "round"}
			el.Tip = tip
			r.mid = append(r.mid, el)
		}
		// 标题（数据名）与数值
		tt := mergeObj(getObj(o, "title"), getObj(it.opt, "title"))
		if getBool(tt, true, "show") && it.name != "" {
			size, tcol, weight := textStyle(tt, 16, r.th.Chart.Text, false)
			ox, oy := offsetCenter(tt["offsetCenter"], rad, 0, 0.2, n, idx)
			r.labels = append(r.labels, &scene.Text{X: cx + ox, Y: cy + oy, S: it.name, Size: size, Color: tcol, Weight: weight, Anchor: "middle", Baseline: "middle"})
		}
		dt := mergeObj(getObj(o, "detail"), getObj(it.opt, "detail"))
		if getBool(dt, true, "show") {
			size, dcol, weight := textStyle(dt, 30, r.th.Chart.Text, true)
			if isAutoColor(dt["color"]) {
				dcol = col
			}
			text := fmtNum(roundTo(v, 6))
			if s.nf.set() {
				text = s.nf.one(v)
			}
			if f, ok := dt["formatter"].(string); ok {
				text = strings.ReplaceAll(f, "{value}", text)
				text = applyTpl(text, tplCtx{a: s.name, b: it.name, c: r.labelVal(s, nil, v)})
			}
			ox, oy := offsetCenter(dt["offsetCenter"], rad, 0, 0.4, n, idx)
			r.labels = append(r.labels, &scene.Text{X: cx + ox, Y: cy + oy, S: text, Size: size, Color: dcol, Weight: weight, Anchor: "middle", Baseline: "middle"})
		}
		idx++
	}
	// 指针中心的小圆
	if showPtr && n > 0 && getBool(getObj(o, "anchor"), false, "show") {
		as := getNum(o, 6, "anchor", "size")
		r.mid = append(r.mid, &scene.Circle{CX: cx, CY: cy, R: as / 2, Fill: r.th.Bg, Stroke: r.palColor(s.idx), SW: 2})
	}
}

// isAutoColor 判断颜色写成了 'auto' / 'inherit'（跟随轴线分段或系列颜色）。
func isAutoColor(v any) bool {
	s, ok := v.(string)
	return ok && (s == "auto" || s == "inherit")
}

// offsetCenter 解析 [x, y] 偏移（百分比相对半径）；多个数据项默认水平错开，避免文字重叠。
func offsetCenter(v any, rad, defX, defY float64, n, idx int) (float64, float64) {
	if arr := asArr(v); len(arr) >= 2 {
		return length(arr[0], rad, defX*rad), length(arr[1], rad, defY*rad)
	}
	x := defX * rad
	if n > 1 {
		x = (float64(idx) - float64(n-1)/2) * rad * 0.6
	}
	return x, defY * rad
}
