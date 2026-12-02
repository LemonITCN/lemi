package chart

import (
	"math"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// vmap 是一个 visualMap 组件：把数据值映射成颜色、大小、透明度。
type vmap struct {
	o         obj
	piece     bool
	min, max  float64
	dim       int // -1 = 默认（数据的最后一个维度）
	series    map[int]bool
	inColors  []string
	outColor  string
	sizeRange []float64
	pieces    []piece
	cats      []string
	text      []string
}

type piece struct {
	lo, hi       float64
	loIn, hiIn   bool
	hasLo, hasHi bool
	value        *float64
	color        string
	label        string
	size         float64
}

func (p piece) contains(v float64) bool {
	if p.value != nil {
		return v == *p.value
	}
	if p.hasLo && (v < p.lo || (v == p.lo && !p.loIn)) {
		return false
	}
	if p.hasHi && (v > p.hi || (v == p.hi && !p.hiIn)) {
		return false
	}
	return true
}

func colorList(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		if c := colorOf(x); c != "" {
			out = append(out, c)
		}
	case []any:
		for _, e := range x {
			if c := colorOf(e); c != "" {
				out = append(out, c)
			}
		}
	}
	return out
}

func (r *renderer) prepareVisualMaps() {
	for _, v := range asList(r.c.opt["visualMap"]) {
		o := asObj(v)
		if o == nil {
			continue
		}
		vm := &vmap{o: o, dim: -1, min: getNum(o, 0, "min"), max: getNum(o, 200, "max")}
		if vm.max < vm.min {
			vm.min, vm.max = vm.max, vm.min
		}
		t := getStr(o, "", "type")
		if t == "" {
			pieces := asArr(o["pieces"])
			cats := asArr(o["categories"])
			if cats != nil || len(pieces) > 0 || (getNum(o, 0, "splitNumber") > 0 && !getBool(o, false, "calculable")) {
				t = "piecewise"
			} else {
				t = "continuous"
			}
		}
		vm.piece = t == "piecewise"
		if d, ok := toNum(o["dimension"]); ok {
			vm.dim = int(d)
		}
		if si, ok := o["seriesIndex"]; ok && si != nil {
			vm.series = map[int]bool{}
			for _, e := range asListAny(si) {
				if f, ok := toNum(e); ok {
					vm.series[int(f)] = true
				}
			}
		}
		in := getObj(o, "inRange")
		vm.inColors = colorList(in["color"])
		if len(vm.inColors) == 0 {
			// 旧写法 color：从高到低
			if cl := colorList(o["color"]); len(cl) > 0 {
				for i := len(cl) - 1; i >= 0; i-- {
					vm.inColors = append(vm.inColors, cl[i])
				}
			}
		}
		if len(vm.inColors) == 0 {
			if sz := asArr(in["symbolSize"]); sz != nil && in["color"] == nil {
				vm.inColors = nil
			} else {
				vm.inColors = []string{r.th.Chart.VisualLow, r.th.Chart.VisualMid, r.th.Chart.VisualHigh}
			}
		}
		if sz := asArr(in["symbolSize"]); len(sz) >= 2 {
			a, ok1 := toNum(sz[0])
			b, ok2 := toNum(sz[1])
			if ok1 && ok2 {
				vm.sizeRange = []float64{a, b}
			}
		} else if f, ok := toNum(in["symbolSize"]); ok {
			vm.sizeRange = []float64{f, f}
		}
		if oc := colorList(get(o, "outOfRange", "color")); len(oc) > 0 {
			vm.outColor = oc[0]
		}
		for _, t := range asArr(o["text"]) {
			vm.text = append(vm.text, toStr(t))
		}
		if vm.piece {
			vm.buildPieces(r)
		}
		r.vms = append(r.vms, vm)
	}
}

func (vm *vmap) buildPieces(r *renderer) {
	o := vm.o
	if cats := asArr(o["categories"]); cats != nil {
		for _, c := range cats {
			vm.cats = append(vm.cats, toStr(c))
		}
		for i, c := range vm.cats {
			v := float64(i)
			vm.pieces = append(vm.pieces, piece{value: &v, label: c, color: lerpColors(vm.inColors, frac(i, len(vm.cats)))})
		}
		return
	}
	if ps := asArr(o["pieces"]); len(ps) > 0 {
		for i, p := range ps {
			po := asObj(p)
			if po == nil {
				continue
			}
			pc := piece{color: colorOf(po["color"]), label: getStr(po, "", "label")}
			if v, ok := toNum(po["value"]); ok {
				vv := v
				pc.value = &vv
			}
			if v, ok := toNum(po["min"]); ok {
				pc.lo, pc.loIn, pc.hasLo = v, true, true
			}
			if v, ok := toNum(po["gte"]); ok {
				pc.lo, pc.loIn, pc.hasLo = v, true, true
			}
			if v, ok := toNum(po["gt"]); ok {
				pc.lo, pc.loIn, pc.hasLo = v, false, true
			}
			if v, ok := toNum(po["max"]); ok {
				pc.hi, pc.hiIn, pc.hasHi = v, true, true
			}
			if v, ok := toNum(po["lte"]); ok {
				pc.hi, pc.hiIn, pc.hasHi = v, true, true
			}
			if v, ok := toNum(po["lt"]); ok {
				pc.hi, pc.hiIn, pc.hasHi = v, false, true
			}
			if pc.color == "" {
				pc.color = lerpColors(vm.inColors, frac(i, len(ps)))
			}
			if pc.label == "" {
				pc.label = pieceLabel(pc)
			}
			pc.size = getNum(po, 0, "symbolSize")
			vm.pieces = append(vm.pieces, pc)
		}
		return
	}
	n := int(getNum(o, 5, "splitNumber"))
	if n <= 0 || n > 50 {
		n = 5
	}
	step := (vm.max - vm.min) / float64(n)
	prec := precisionOf(roundTo(step, 6))
	for i := 0; i < n; i++ {
		lo := vm.min + step*float64(i)
		hi := lo + step
		pc := piece{lo: lo, hi: hi, hasLo: true, hasHi: true, loIn: true, hiIn: i == n-1, color: lerpColors(vm.inColors, frac(i, n))}
		pc.label = fmtFixed(lo, prec) + " - " + fmtFixed(hi, prec)
		vm.pieces = append(vm.pieces, pc)
	}
}

func frac(i, n int) float64 {
	if n <= 1 {
		return 0.5
	}
	return float64(i) / float64(n-1)
}

func pieceLabel(p piece) string {
	switch {
	case p.value != nil:
		return fmtNum(*p.value)
	case p.hasLo && p.hasHi:
		return fmtNum(p.lo) + " - " + fmtNum(p.hi)
	case p.hasLo:
		return map[bool]string{true: "≥ ", false: "> "}[p.loIn] + fmtNum(p.lo)
	case p.hasHi:
		return map[bool]string{true: "≤ ", false: "< "}[p.hiIn] + fmtNum(p.hi)
	}
	return ""
}

// visualFor 返回作用于该系列的 visualMap（第一个匹配的）。
func (r *renderer) visualFor(s *series) *vmap {
	for _, vm := range r.vms {
		if vm.series != nil && !vm.series[s.idx] {
			continue
		}
		return vm
	}
	return nil
}

func (vm *vmap) valueOf(s *series, it *item) float64 {
	if vm.dim >= 0 {
		if vm.dim < len(it.raw) {
			if f := numOrNaN(it.raw[vm.dim]); !math.IsNaN(f) {
				return f
			}
		}
		if vm.dim < len(it.vals) {
			return it.vals[vm.dim]
		}
		return math.NaN()
	}
	switch s.typ {
	case "heatmap":
		return it.val(2)
	case "pie", "funnel", "treemap", "sunburst", "gauge":
		return it.val(0)
	case "bar3D", "scatter3D", "surface", "line3D":
		if len(it.raw) > 3 {
			if f := numOrNaN(it.raw[len(it.raw)-1]); !math.IsNaN(f) {
				return f
			}
		}
		return it.val(2)
	}
	if len(it.raw) > 0 {
		if f := numOrNaN(it.raw[len(it.raw)-1]); !math.IsNaN(f) {
			return f
		}
	}
	if len(it.vals) > 0 {
		return it.vals[len(it.vals)-1]
	}
	return math.NaN()
}

// colorOf 按数据值取颜色；ok 为假表示该值不显示（超出范围且没有 outOfRange 颜色的分段映射）。
func (vm *vmap) colorOf(s *series, it *item) (string, bool) {
	if len(vm.inColors) == 0 && len(vm.pieces) == 0 {
		return "", false
	}
	v := vm.valueOf(s, it)
	if math.IsNaN(v) {
		return "", false
	}
	if vm.piece {
		if vm.cats != nil {
			name := it.name
			for i, c := range vm.cats {
				if c == name || c == fmtPlain(v) {
					return vm.pieces[i].color, true
				}
			}
		}
		for _, p := range vm.pieces {
			if p.contains(v) {
				return p.color, true
			}
		}
		if vm.outColor != "" {
			return vm.outColor, true
		}
		return "#cccccc", true
	}
	if (v < vm.min || v > vm.max) && vm.outColor != "" {
		return vm.outColor, true
	}
	t := 0.5
	if vm.max > vm.min {
		t = (v - vm.min) / (vm.max - vm.min)
	}
	return lerpColors(vm.inColors, t), true
}

// sizeOf 按数据值取符号大小（inRange.symbolSize）。
func (vm *vmap) sizeOf(s *series, it *item) (float64, bool) {
	if vm.piece {
		v := vm.valueOf(s, it)
		for _, p := range vm.pieces {
			if p.size > 0 && p.contains(v) {
				return p.size, true
			}
		}
	}
	if len(vm.sizeRange) != 2 {
		return 0, false
	}
	v := vm.valueOf(s, it)
	if math.IsNaN(v) {
		return 0, false
	}
	t := 0.5
	if vm.max > vm.min {
		t = clamp((v-vm.min)/(vm.max-vm.min), 0, 1)
	}
	return vm.sizeRange[0] + (vm.sizeRange[1]-vm.sizeRange[0])*t, true
}

func (r *renderer) drawVisualMaps() {
	for _, vm := range r.vms {
		if !getBool(vm.o, true, "show") || len(vm.inColors) == 0 && len(vm.pieces) == 0 {
			continue
		}
		if vm.piece {
			r.drawPiecewise(vm)
		} else {
			r.drawContinuous(vm)
		}
	}
}

func (r *renderer) drawContinuous(vm *vmap) {
	o := vm.o
	horiz := getStr(o, "vertical", "orient") == "horizontal"
	iw, ih := getNum(o, 20, "itemWidth"), getNum(o, 140, "itemHeight")
	size, col, _ := textStyle(getObj(o, "textStyle"), 12, r.th.Chart.AxisLabel, false)
	pd := pad(o["padding"], 5)
	hiText, loText := fmtNum(vm.max), fmtNum(vm.min)
	if len(vm.text) >= 1 {
		hiText = vm.text[0]
	}
	if len(vm.text) >= 2 {
		loText = vm.text[1]
	}
	gap := getNum(o, 10, "itemGap")
	lh := r.lineH(size)
	var bw, bh float64
	if horiz {
		bw = r.textW(loText, size) + gap + ih + gap + r.textW(hiText, size)
		bh = math.Max(iw, lh)
	} else {
		bw = math.Max(iw, math.Max(r.textW(hiText, size), r.textW(loText, size)))
		bh = lh + gap + ih + gap + lh
	}
	bw += pd[1] + pd[3]
	bh += pd[0] + pd[2]
	x := placeH(o, r.w, bw, "left")
	y := placeV(o, r.h, bh, "bottom")
	x += pd[3]
	y += pd[0]
	stops := make([]scene.Stop, 0, len(vm.inColors))
	for i, c := range vm.inColors {
		stops = append(stops, scene.Stop{Off: frac(i, len(vm.inColors)), Color: c})
	}
	if len(stops) == 1 {
		stops[0].Off = 0
		stops = append(stops, scene.Stop{Off: 1, Color: stops[0].Color})
	}
	if horiz {
		tx := x
		r.comps = append(r.comps, &scene.Text{X: tx, Y: y + bh/2 - pd[0], S: loText, Size: size, Color: col, Baseline: "middle"})
		bx := tx + r.textW(loText, size) + gap
		by := y + (math.Max(iw, lh)-iw)/2
		r.comps = append(r.comps, &scene.Rect{X: bx, Y: by, W: ih, H: iw, FillG: &scene.Gradient{Lin: [4]float64{bx, 0, bx + ih, 0}, Stops: stops}})
		r.comps = append(r.comps, &scene.Text{X: bx + ih + gap, Y: y + bh/2 - pd[0], S: hiText, Size: size, Color: col, Baseline: "middle"})
		return
	}
	cx := x + (bw-pd[1]-pd[3])/2
	r.comps = append(r.comps, &scene.Text{X: cx, Y: y, S: hiText, Size: size, Color: col, Anchor: "middle", Baseline: "top"})
	by := y + lh + gap
	bx := cx - iw/2
	r.comps = append(r.comps, &scene.Rect{X: bx, Y: by, W: iw, H: ih, FillG: &scene.Gradient{Lin: [4]float64{0, by + ih, 0, by}, Stops: stops}})
	r.comps = append(r.comps, &scene.Text{X: cx, Y: by + ih + gap, S: loText, Size: size, Color: col, Anchor: "middle", Baseline: "top"})
}

func (r *renderer) drawPiecewise(vm *vmap) {
	o := vm.o
	horiz := getStr(o, "vertical", "orient") == "horizontal"
	iw, ih := getNum(o, 20, "itemWidth"), getNum(o, 14, "itemHeight")
	size, col, _ := textStyle(getObj(o, "textStyle"), 12, r.th.Chart.AxisLabel, false)
	gap := getNum(o, 10, "itemGap")
	pd := pad(o["padding"], 5)
	lh := math.Max(ih, r.lineH(size))
	// 从高到低排（竖排时上面是大值，与 ECharts 一致）
	ps := make([]piece, len(vm.pieces))
	copy(ps, vm.pieces)
	if !horiz && vm.cats == nil {
		for i, j := 0, len(ps)-1; i < j; i, j = i+1, j-1 {
			ps[i], ps[j] = ps[j], ps[i]
		}
	}
	var bw, bh float64
	for _, p := range ps {
		w := iw + 5 + r.textW(p.label, size)
		if horiz {
			bw += w + gap
		} else {
			bw = math.Max(bw, w)
			bh += lh + gap
		}
	}
	if horiz {
		bw -= gap
		bh = lh
	} else {
		bh -= gap
	}
	bw += pd[1] + pd[3]
	bh += pd[0] + pd[2]
	x := placeH(o, r.w, bw, "left") + pd[3]
	y := placeV(o, r.h, bh, "bottom") + pd[0]
	for _, p := range ps {
		r.comps = append(r.comps, &scene.Rect{X: x, Y: y + (lh-ih)/2, W: iw, H: ih, R: 2, Fill: p.color})
		r.comps = append(r.comps, &scene.Text{X: x + iw + 5, Y: y + lh/2, S: p.label, Size: size, Color: col, Baseline: "middle"})
		if horiz {
			x += iw + 5 + r.textW(p.label, size) + gap
		} else {
			y += lh + gap
		}
	}
}
