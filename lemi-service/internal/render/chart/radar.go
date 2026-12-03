package chart

import (
	"math"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type indicator struct {
	name     string
	min, max float64
	color    string
}

type radarCoord struct {
	o      obj
	cx, cy float64
	r      float64
	ind    []indicator
	start  float64 // 起始角（屏幕坐标弧度）
	shape  string
	split  int
}

// angle 第 i 个指示器的屏幕角度（顺时针排列，与 ECharts 一致：从 startAngle 开始逆时针……ECharts 的雷达指示器按逆时针排列）。
func (rc *radarCoord) angle(i int) float64 {
	n := len(rc.ind)
	if n == 0 {
		return 0
	}
	// ECharts：startAngle 90 表示第一个指示器朝上，后续逆时针排列（屏幕上表现为向左转）
	return rc.start - float64(i)*2*math.Pi/float64(n)
}

func (rc *radarCoord) point(i int, v float64) (float64, float64) {
	ind := rc.ind[i]
	t := 0.0
	if ind.max > ind.min {
		t = (v - ind.min) / (ind.max - ind.min)
	}
	t = clamp(t, 0, 1.2)
	a := rc.angle(i)
	return rc.cx + rc.r*t*math.Cos(a), rc.cy + rc.r*t*math.Sin(a)
}

func (r *renderer) radarCoords(series []*series) []*radarCoord {
	var out []*radarCoord
	for _, ro := range asList(r.c.opt["radar"]) {
		o := asObj(ro)
		if o == nil {
			o = obj{}
		}
		rc := &radarCoord{o: o}
		size := math.Min(r.w, r.h) / 2
		rc.cx = length(asArrAt(o["center"], 0), r.w, r.w/2)
		rc.cy = length(asArrAt(o["center"], 1), r.h, r.h/2)
		rv := o["radius"]
		if arr := asArr(rv); len(arr) >= 2 {
			rv = arr[1]
		}
		rc.r = length(rv, size, size*0.75)
		var k float64
		rc.cx, rc.cy, k = r.fitRound(rc.cx, rc.cy, rc.r, has(o, "center"), getNum(o, 15, "nameGap")+r.lineH(12))
		rc.r *= k
		rc.start = -getNum(o, 90, "startAngle") * math.Pi / 180
		rc.shape = getStr(o, "polygon", "shape")
		rc.split = int(getNum(o, 5, "splitNumber"))
		if rc.split <= 0 || rc.split > 30 {
			rc.split = 5
		}
		for _, in := range asArr(o["indicator"]) {
			io := asObj(in)
			if io == nil {
				continue
			}
			ind := indicator{name: getStr(io, "", "name"), min: getNum(io, 0, "min"), max: math.NaN(), color: colorOf(io["color"])}
			if f, ok := toNum(io["max"]); ok {
				ind.max = f
			}
			rc.ind = append(rc.ind, ind)
		}
		out = append(out, rc)
	}
	// 没写 max 的指示器按数据取 nice 的最大值
	for ri, rc := range out {
		for i := range rc.ind {
			if !math.IsNaN(rc.ind[i].max) {
				continue
			}
			m := math.Inf(-1)
			for _, s := range series {
				if clampIdx(int(getNum(s.opt, 0, "radarIndex")), len(out)) != ri {
					continue
				}
				for _, it := range s.items {
					if v := it.val(i); !math.IsNaN(v) {
						m = math.Max(m, v)
					}
				}
			}
			if math.IsInf(m, -1) || m <= rc.ind[i].min {
				m = rc.ind[i].min + 1
			}
			rc.ind[i].max = valueTicks(rc.ind[i].min, m, rc.split, true, false, 0, 0).max
		}
	}
	return out
}

func (r *renderer) drawRadar(series []*series) {
	coords := r.radarCoords(series)
	if len(coords) == 0 {
		return
	}
	r.drawn = true
	for _, rc := range coords {
		r.drawRadarAxes(rc)
	}
	tips := r.c.trigger != "none"
	for _, s := range series {
		if !r.seriesVisible(s) {
			continue
		}
		rc := coords[clampIdx(int(getNum(s.opt, 0, "radarIndex")), len(coords))]
		if len(rc.ind) == 0 {
			continue
		}
		lw := getNum(s.opt, 2, "lineStyle", "width")
		symbol := getStr(s.opt, "emptyCircle", "symbol")
		size := symbolSizeOf(s.opt["symbolSize"], 4)
		for i, it := range s.items {
			if r.hiddenNames[it.name] {
				continue
			}
			col := r.dataItemColor(s, it, i)
			var pts [][2]float64
			for k := range rc.ind {
				v := it.val(k)
				if math.IsNaN(v) {
					v = rc.ind[k].min
				}
				x, y := rc.point(k, v)
				pts = append(pts, [2]float64{x, y})
			}
			if len(pts) < 2 {
				continue
			}
			p := scene.P().Poly(pts, true)
			area := mergeObj(asObj(s.opt["areaStyle"]), asObj(get(it.opt, "areaStyle")))
			_, hasArea := s.opt["areaStyle"]
			if _, ok := it.opt["areaStyle"]; ok {
				hasArea = true
			}
			fill := ""
			if hasArea {
				fill = colorOf(area["color"])
				if fill == "" {
					fill = col
				}
				fill = scene.Alpha(fill, clamp(getNum(area, 0.7, "opacity"), 0, 1))
			}
			lcol := colorOf(get(it.opt, "lineStyle", "color"))
			if lcol == "" {
				lcol = colorOf(get(s.opt, "lineStyle", "color"))
			}
			if lcol == "" {
				lcol = col
			}
			el := &scene.Path{D: p.D, Fill: fill, Stroke: lcol, SW: lw, Join: "round", Dash: dashOf(get(s.opt, "lineStyle", "type"), lw)}
			if tips {
				rows := []scene.TipRow{}
				for k, ind := range rc.ind {
					rows = append(rows, scene.TipRow{Label: ind.name, Value: r.tipVal(s, nil, it.val(k))})
				}
				title := it.name
				if title == "" {
					title = s.name
				}
				rows = append([]scene.TipRow{{Color: col, Label: s.name}}, rows...)
				el.Tip = r.sc.AddTip(scene.Tip{Title: title, Rows: rows})
			}
			r.mid = append(r.mid, el)
			if symbol != "none" && getBool(s.opt, true, "showSymbol") {
				for _, q := range pts {
					r.mid = append(r.mid, symbolItem(symbol, q[0], q[1], size[0], size[1], lcol, r.th.Bg, 2))
				}
			}
			if lb := mergeLabel(s.opt, it); getBool(lb, false, "show") {
				lsize, tcol, weight := textStyle(lb, 12, r.th.Chart.Text, false)
				for k, q := range pts {
					v := it.val(k)
					if math.IsNaN(v) {
						continue
					}
					a := rc.angle(k)
					r.labels = append(r.labels, &scene.Text{X: q[0] + 8*math.Cos(a), Y: q[1] + 8*math.Sin(a), S: r.labelVal(s, nil, v), Size: lsize, Color: tcol, Weight: weight,
						Anchor: anchorFor(a), Baseline: "middle"})
				}
			}
		}
	}
}

func numOrNil(v float64) any {
	if math.IsNaN(v) {
		return nil
	}
	return v
}

func (r *renderer) drawRadarAxes(rc *radarCoord) {
	n := len(rc.ind)
	if n == 0 {
		return
	}
	o := rc.o
	// 分隔区域与分隔线
	ringRev := func(t float64, rev bool) *scene.PathBuilder {
		if rc.shape == "circle" {
			if rev {
				return scene.P().Arc(rc.cx, rc.cy, rc.r*t, 0, -2*math.Pi, true).Z()
			}
			return scene.P().Arc(rc.cx, rc.cy, rc.r*t, 0, 2*math.Pi, true).Z()
		}
		var pts [][2]float64
		for i := 0; i < n; i++ {
			a := rc.angle(i)
			pts = append(pts, [2]float64{rc.cx + rc.r*t*math.Cos(a), rc.cy + rc.r*t*math.Sin(a)})
		}
		if rev {
			for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
				pts[i], pts[j] = pts[j], pts[i]
			}
		}
		return scene.P().Poly(pts, true)
	}
	ring := func(t float64) *scene.PathBuilder { return ringRev(t, false) }
	if getBool(o, true, "splitArea", "show") {
		cols := colorList(get(o, "splitArea", "areaStyle", "color"))
		if len(cols) == 0 {
			if r.th.Dark {
				cols = []string{"#ffffff05", "#ffffff0d"}
			} else {
				cols = []string{"#fafafa4d", "#c8c8c84d"}
			}
		}
		for k := rc.split; k >= 1; k-- {
			t := float64(k) / float64(rc.split)
			// 用环形：外圈减内圈（偶奇规则用两条反向路径）
			p := ring(t)
			if k > 1 {
				p.D = append(p.D, ringRev(float64(k-1)/float64(rc.split), true).D...)
			}
			r.back = append(r.back, &scene.Path{D: p.D, Fill: cols[(k-1)%len(cols)]})
		}
	}
	lcol := colorOf(get(o, "splitLine", "lineStyle", "color"))
	if lcol == "" {
		if arr := colorList(get(o, "splitLine", "lineStyle", "color")); len(arr) > 0 {
			lcol = arr[0]
		}
	}
	if lcol == "" {
		lcol = r.th.Chart.SplitLine
		if !r.th.Dark {
			lcol = "#cccccc"
		}
	}
	if getBool(o, true, "splitLine", "show") {
		for k := 1; k <= rc.split; k++ {
			r.back = append(r.back, &scene.Path{D: ring(float64(k) / float64(rc.split)).D, Stroke: lcol, SW: 1})
		}
	}
	acol := colorOf(get(o, "axisLine", "lineStyle", "color"))
	if acol == "" {
		acol = lcol
	}
	if getBool(o, true, "axisLine", "show") {
		for i := 0; i < n; i++ {
			a := rc.angle(i)
			r.back = append(r.back, &scene.Line{X1: rc.cx, Y1: rc.cy, X2: rc.cx + rc.r*math.Cos(a), Y2: rc.cy + rc.r*math.Sin(a), Stroke: acol})
		}
	}
	// 指示器名称
	nameObj := getObj(o, "axisName")
	if nameObj == nil {
		nameObj = getObj(o, "name")
	}
	if getBool(nameObj, true, "show") {
		size, col, weight := textStyle(nameObj, 12, r.th.Chart.AxisLabel, false)
		gap := getNum(o, 15, "nameGap")
		for i, ind := range rc.ind {
			a := rc.angle(i)
			x := rc.cx + (rc.r+gap)*math.Cos(a)
			y := rc.cy + (rc.r+gap)*math.Sin(a)
			c := col
			if ind.color != "" {
				c = ind.color
			}
			text := ind.name
			if f, ok := nameObj["formatter"].(string); ok {
				text = applyTpl(f, tplCtx{value: ind.name, b: ind.name})
			}
			base := "middle"
			if math.Sin(a) < -0.5 {
				base = "bottom"
			} else if math.Sin(a) > 0.5 {
				base = "top"
			}
			r.axes = append(r.axes, &scene.Text{X: x, Y: y, S: text, Size: size, Color: c, Weight: weight, Anchor: anchorFor(a), Baseline: base, MaxW: math.Max(r.w*0.3, 60)})
		}
	}
}
