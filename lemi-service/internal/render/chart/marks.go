package chart

import (
	"math"
	"sort"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// stat 是系列在值轴上的统计结果（标记线、标记点用）。
type stat struct {
	val  float64
	item *item // 最值所在的数据项（平均值、中位数为 nil）
	ok   bool
}

func (c *cart) seriesStat(s *series, kind string) stat {
	base, _, baseY := c.axesOf(s)
	var vals []float64
	var best *item
	bestV := math.NaN()
	for i, it := range s.items {
		bv, vv := it.val(0), it.val(1)
		if baseY {
			bv, vv = it.val(1), it.val(0)
		}
		if s.typ == "scatter" {
			bv, vv = it.val(0), it.val(1)
		}
		if math.IsNaN(vv) || !base.inView(bv) {
			continue
		}
		if sp, ok := c.stacks[s.idx]; ok && i < len(sp) && s.stack != "" {
			vv = sp[i].hi
		}
		vals = append(vals, vv)
		switch kind {
		case "max":
			if math.IsNaN(bestV) || vv > bestV {
				bestV, best = vv, it
			}
		case "min":
			if math.IsNaN(bestV) || vv < bestV {
				bestV, best = vv, it
			}
		}
	}
	if len(vals) == 0 {
		return stat{}
	}
	switch kind {
	case "max", "min":
		return stat{val: bestV, item: best, ok: true}
	case "average":
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		return stat{val: sum / float64(len(vals)), ok: true}
	case "median":
		sort.Float64s(vals)
		n := len(vals)
		if n%2 == 1 {
			return stat{val: vals[n/2], ok: true}
		}
		return stat{val: (vals[n/2-1] + vals[n/2]) / 2, ok: true}
	}
	return stat{}
}

func (c *cart) drawMarks() {
	for _, s := range c.series {
		if ma := getObj(s.opt, "markArea"); ma != nil {
			c.drawMarkArea(s, ma)
		}
		if ml := getObj(s.opt, "markLine"); ml != nil {
			c.drawMarkLine(s, ml)
		}
		if mp := getObj(s.opt, "markPoint"); mp != nil {
			c.drawMarkPoint(s, mp)
		}
	}
}

// markPos 把标记的一个端点（{type}、{coord}、{xAxis, yAxis}）换成像素坐标。
// full 为真表示只给了一个方向的值（整条横线或竖线）；horizontal 表示横线。
func (c *cart) markPos(s *series, o obj) (x, y float64, full, horizontal bool, value float64, ok bool) {
	xa, ya := c.xa(s), c.ya(s)
	_, val, baseY := c.axesOf(s)
	if t := getStr(o, "", "type"); t != "" {
		st := c.seriesStat(s, t)
		if !st.ok {
			return
		}
		value = st.val
		if st.item != nil {
			px, py := xa.px(st.item.val(0)), ya.px(st.item.val(1))
			if sp, has := c.stacks[s.idx]; has && s.stack != "" {
				for i, it := range s.items {
					if it == st.item && i < len(sp) {
						if baseY {
							px = xa.px(sp[i].hi)
						} else {
							py = ya.px(sp[i].hi)
						}
					}
				}
			}
			return px, py, false, !baseY, value, !math.IsNaN(px) && !math.IsNaN(py)
		}
		p := val.px(st.val)
		if baseY {
			return p, 0, true, false, value, !math.IsNaN(p)
		}
		return 0, p, true, true, value, !math.IsNaN(p)
	}
	if co := asArr(o["coord"]); len(co) >= 2 {
		px, py := xa.px(xa.def.resolve(co[0])), ya.px(ya.def.resolve(co[1]))
		value = numOrNaN(o["value"])
		if math.IsNaN(value) {
			value = ya.def.resolve(co[1])
		}
		return px, py, false, true, value, !math.IsNaN(px) && !math.IsNaN(py)
	}
	xv, hasX := o["xAxis"]
	yv, hasY := o["yAxis"]
	switch {
	case hasX && hasY:
		px, py := xa.px(xa.def.resolve(xv)), ya.px(ya.def.resolve(yv))
		value = numOrNaN(o["value"])
		if math.IsNaN(value) {
			value = ya.def.resolve(yv)
		}
		return px, py, false, true, value, !math.IsNaN(px) && !math.IsNaN(py)
	case hasY:
		v := ya.def.resolve(yv)
		py := ya.px(v)
		return 0, py, true, true, v, !math.IsNaN(py)
	case hasX:
		v := xa.def.resolve(xv)
		px := xa.px(v)
		return px, 0, true, false, v, !math.IsNaN(px)
	}
	return
}

func (c *cart) drawMarkLine(s *series, ml obj) {
	r := c.r
	color := r.seriesColor(s)
	baseLS := getObj(ml, "lineStyle")
	syms := []string{"circle", "arrow"}
	switch v := ml["symbol"].(type) {
	case string:
		syms = []string{v, v}
	case []any:
		if len(v) >= 2 {
			syms = []string{toStr(v[0]), toStr(v[1])}
		}
	}
	p := c.plot
	for _, d := range asArr(ml["data"]) {
		var x1, y1, x2, y2, value float64
		var label string
		var lo obj
		if pair := asArr(d); len(pair) >= 2 {
			a, b := asObj(pair[0]), asObj(pair[1])
			if a == nil || b == nil {
				continue
			}
			var ok1, ok2 bool
			x1, y1, _, _, value, ok1 = c.markPos(s, a)
			x2, y2, _, _, _, ok2 = c.markPos(s, b)
			if !ok1 || !ok2 {
				continue
			}
			lo = a
		} else {
			o := asObj(d)
			if o == nil {
				continue
			}
			x, y, full, horiz, v, ok := c.markPos(s, o)
			if !ok {
				continue
			}
			value = v
			lo = o
			if !full {
				horiz = true
				full = true
			}
			if horiz {
				x1, y1, x2, y2 = p[0], y, p[0]+p[2], y
			} else {
				x1, y1, x2, y2 = x, p[1]+p[3], x, p[1]
			}
		}
		ls := mergeObj(baseLS, getObj(lo, "lineStyle"))
		lcol := colorOf(ls["color"])
		if lcol == "" {
			lcol = color
		}
		lw := getNum(ls, 1, "width")
		ltype := ls["type"]
		if ltype == nil {
			ltype = "dashed"
		}
		r.marks = append(r.marks, &scene.Line{X1: x1, Y1: y1, X2: x2, Y2: y2, Stroke: lcol, SW: lw, Dash: dashOf(ltype, lw)})
		ang := math.Atan2(y2-y1, x2-x1)
		for k, sym := range syms {
			px, py := x1, y1
			if k == 1 {
				px, py = x2, y2
			}
			switch sym {
			case "circle", "emptyCircle":
				r.marks = append(r.marks, &scene.Circle{CX: px, CY: py, R: 3, Fill: lcol})
			case "arrow", "triangle":
				a := ang
				if k == 0 {
					a = ang + math.Pi
				}
				r.marks = append(r.marks, arrowHead(px, py, a, 9, lcol))
			}
		}
		// 标签
		lb := mergeObj(getObj(ml, "label"), getObj(lo, "label"))
		if !getBool(lb, true, "show") {
			continue
		}
		name := getStr(lo, "", "name")
		cval := fmtNum(roundTo(value, 2))
		if f, ok := lb["formatter"].(string); ok {
			label = applyTpl(f, tplCtx{a: s.name, b: name, c: cval})
		} else {
			label = cval
		}
		if label == "" {
			continue
		}
		size, tcol, weight := textStyle(lb, 12, lcol, false)
		t := &scene.Text{S: label, Size: size, Color: tcol, Weight: weight}
		switch getStr(lb, "end", "position") {
		case "start":
			t.X, t.Y = x1-5*math.Cos(ang), y1-5*math.Sin(ang)
			t.Anchor, t.Baseline = anchorFor(ang+math.Pi), "middle"
		case "middle", "insideMiddleTop":
			t.X, t.Y, t.Anchor, t.Baseline = (x1+x2)/2, (y1+y2)/2-4, "middle", "bottom"
		case "insideEndTop":
			t.X, t.Y, t.Anchor, t.Baseline = x2, y2-4, "end", "bottom"
		case "insideStartTop":
			t.X, t.Y, t.Anchor, t.Baseline = x1, y1-4, "start", "bottom"
		default:
			t.X, t.Y = x2+5*math.Cos(ang), y2+5*math.Sin(ang)
			t.Anchor, t.Baseline = anchorFor(ang), "middle"
			if math.Abs(math.Sin(ang)) > 0.7 {
				t.Baseline = map[bool]string{true: "top", false: "bottom"}[math.Sin(ang) > 0]
			}
		}
		r.marks = append(r.marks, t)
	}
}

func anchorFor(ang float64) string {
	cs := math.Cos(ang)
	switch {
	case cs > 0.3:
		return "start"
	case cs < -0.3:
		return "end"
	}
	return "middle"
}

func mergeObj(a, b obj) obj {
	out := obj{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func (c *cart) drawMarkPoint(s *series, mp obj) {
	r := c.r
	color := r.seriesColor(s)
	size := symbolSizeOf(mp["symbolSize"], 50)[0]
	sym := getStr(mp, "pin", "symbol")
	for _, d := range asArr(mp["data"]) {
		o := asObj(d)
		if o == nil {
			continue
		}
		x, y, full, _, value, ok := c.markPos(s, o)
		if !ok || full {
			continue
		}
		sz := symbolSizeOf(o["symbolSize"], size)[0]
		col := colorOf(get(o, "itemStyle", "color"))
		if col == "" {
			col = colorOf(get(mp, "itemStyle", "color"))
		}
		if col == "" {
			col = color
		}
		name := getStr(o, "", "name")
		cval := fmtNum(roundTo(value, 2))
		lb := mergeObj(getObj(mp, "label"), getObj(o, "label"))
		text := cval
		if f, ok := lb["formatter"].(string); ok {
			text = applyTpl(f, tplCtx{a: s.name, b: name, c: cval})
		}
		var el scene.Item
		var tx, ty, room float64
		if sym == "pin" {
			el = &scene.Path{D: pinPath(x, y, sz).D, Fill: col}
			tx, ty, room = pinCenter(x, y, sz)
			room *= 2
		} else {
			el = symbolItem(sym, x, y, sz, sz, col, r.th.Bg, 1)
			tx, ty, room = x, y, sz
		}
		tip := r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: col, Label: name, Value: cval}}})
		setTip(el, tip)
		r.marks = append(r.marks, el)
		if getBool(lb, true, "show") && text != "" {
			fs, tcol, weight := textStyle(lb, 12, "#ffffff", false)
			for fs > 8 && r.textW(text, fs) > room-4 {
				fs--
			}
			r.marks = append(r.marks, &scene.Text{X: tx, Y: ty, S: text, Size: fs, Color: tcol, Weight: weight, Anchor: "middle", Baseline: "middle", MaxW: room})
		}
	}
}

// drawMarkArea 标记区域：[{xAxis|yAxis|coord}, {…}] 两个端点围成的矩形，半透明填充。
func (c *cart) drawMarkArea(s *series, ma obj) {
	r := c.r
	p := c.plot
	for _, d := range asArr(ma["data"]) {
		pair := asArr(d)
		if len(pair) < 2 {
			continue
		}
		a, b := asObj(pair[0]), asObj(pair[1])
		if a == nil || b == nil {
			continue
		}
		x1, y1, f1, h1, _, ok1 := c.markPos(s, a)
		x2, y2, f2, h2, _, ok2 := c.markPos(s, b)
		if !ok1 || !ok2 {
			continue
		}
		if f1 && h1 {
			x1 = p[0]
		} else if f1 {
			y1 = p[1] + p[3]
		}
		if f2 && h2 {
			x2 = p[0] + p[2]
		} else if f2 {
			y2 = p[1]
		}
		st := mergeObj(getObj(ma, "itemStyle"), getObj(a, "itemStyle"))
		col := colorOf(st["color"])
		if col == "" {
			col = scene.Alpha(r.seriesColor(s), 0.15)
		}
		rx, ry, rw, rh, ok := c.clipRect(math.Min(x1, x2), math.Min(y1, y2), math.Abs(x2-x1), math.Abs(y2-y1))
		if !ok {
			continue
		}
		r.back = append(r.back, &scene.Rect{X: rx, Y: ry, W: rw, H: rh, Fill: col})
		if name := getStr(a, "", "name"); name != "" {
			r.marks = append(r.marks, &scene.Text{X: rx + rw/2, Y: ry + 4, S: name, Size: 12, Color: r.th.Chart.AxisLabel, Anchor: "middle", Baseline: "top", MaxW: rw})
		}
	}
}
