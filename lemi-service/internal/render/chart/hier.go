package chart

import (
	"math"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// tnode 是层级图（树图、旭日图）的节点。
type tnode struct {
	it       *item
	name     string
	v        float64
	children []*tnode
	color    string
	path     []string
	depth    int
	idx      int
}

const maxTreeDepth = 8

// buildTree 把数据项转成节点：值为空的父节点取子节点之和；值为负或空的叶子丢弃。
func buildTree(items []*item, path []string, depth int, sortDir string) []*tnode {
	if depth > maxTreeDepth {
		return nil
	}
	var out []*tnode
	for i, it := range items {
		n := &tnode{it: it, name: it.name, depth: depth, idx: i}
		n.path = append(append([]string{}, path...), it.name)
		n.children = buildTree(it.children, n.path, depth+1, sortDir)
		sum := 0.0
		for _, c := range n.children {
			sum += c.v
		}
		v := it.val(0)
		if math.IsNaN(v) || v < sum {
			v = math.Max(sum, 0)
			if math.IsNaN(it.val(0)) && sum == 0 {
				v = 0
			}
		}
		if v <= 0 && len(n.children) == 0 {
			continue
		}
		n.v = v
		out = append(out, n)
	}
	switch sortDir {
	case "asc":
		sort.SliceStable(out, func(i, j int) bool { return out[i].v < out[j].v })
	case "none", "":
	default:
		sort.SliceStable(out, func(i, j int) bool { return out[i].v > out[j].v })
	}
	return out
}

func treeHeight(ns []*tnode) int {
	h := 0
	for _, n := range ns {
		h = max(h, 1+treeHeight(n.children))
	}
	return h
}

// colorTree 第一层按调色板着色，下层继承父节点颜色并按序号轻微变化明暗（数据项与 levels 的 itemStyle.color 优先）。
func (r *renderer) colorTree(s *series, ns []*tnode, parent string, levels []any) {
	for i, n := range ns {
		col := colorOf(n.it.style["color"])
		if col == "" && n.depth < len(levels) {
			col = colorOf(get(asObj(levels[n.depth]), "itemStyle", "color"))
		}
		if col == "" {
			if parent == "" {
				if vm := r.visualFor(s); vm != nil {
					if c, ok := vm.colorOf(s, n.it); ok {
						col = c
					}
				}
				if col == "" {
					col = r.palColor(n.idx)
				}
			} else if len(ns) > 1 {
				t := float64(i) / float64(len(ns)-1)
				col = scene.Lighten(parent, 0.08+0.22*t)
			} else {
				col = scene.Lighten(parent, 0.12)
			}
			_ = i
		}
		n.color = col
		r.colorTree(s, n.children, col, levels)
	}
}

// squarify 正方化树图布局：values 已按降序排好，返回每项的矩形。
func squarify(values []float64, x, y, w, h float64) [][4]float64 {
	out := make([][4]float64, len(values))
	total := 0.0
	for _, v := range values {
		total += v
	}
	if total <= 0 || w <= 0 || h <= 0 {
		return out
	}
	scale := w * h / total
	areas := make([]float64, len(values))
	for i, v := range values {
		areas[i] = v * scale
	}
	worst := func(row []float64, side float64) float64 {
		s, rmax, rmin := 0.0, 0.0, math.Inf(1)
		for _, a := range row {
			s += a
			rmax = math.Max(rmax, a)
			rmin = math.Min(rmin, a)
		}
		if s == 0 || rmin == 0 {
			return math.Inf(1)
		}
		return math.Max(side*side*rmax/(s*s), s*s/(side*side*rmin))
	}
	i := 0
	for i < len(areas) {
		side := math.Min(w, h)
		j := i + 1
		for j < len(areas) && worst(areas[i:j+1], side) <= worst(areas[i:j], side) {
			j++
		}
		row := areas[i:j]
		sum := 0.0
		for _, a := range row {
			sum += a
		}
		if w >= h {
			cw := sum / h
			yy := y
			for k, a := range row {
				ch := a / cw
				out[i+k] = [4]float64{x, yy, cw, ch}
				yy += ch
			}
			x += cw
			w -= cw
		} else {
			rh := sum / w
			xx := x
			for k, a := range row {
				cw := a / rh
				out[i+k] = [4]float64{xx, y, cw, rh}
				xx += cw
			}
			y += rh
			h -= rh
		}
		i = j
	}
	return out
}

func (r *renderer) drawTreemap(s *series) {
	r.drawn = true
	o := s.opt
	W, H := r.w, r.h
	bw := length(o["width"], W, W*0.8)
	bh := length(o["height"], H, H*0.8)
	bx := placeH(o, W, bw, "center")
	by := placeV(o, H, bh, "middle")
	if by < r.usedTop+6 {
		d := r.usedTop + 6 - by
		by += d
		bh -= d
	}
	if bw < 10 || bh < 10 {
		return
	}
	roots := buildTree(s.items, nil, 0, getStr(o, "desc", "sort"))
	if len(roots) == 0 {
		return
	}
	levels := asArr(o["levels"])
	r.colorTree(s, roots, "", levels)
	leafDepth := int(getNum(o, 0, "leafDepth"))
	visibleMin := getNum(o, 10, "visibleMin")
	lb := getObj(o, "label")
	upper := getObj(o, "upperLabel")
	var walk func(ns []*tnode, x, y, w, h float64)
	walk = func(ns []*tnode, x, y, w, h float64) {
		vals := make([]float64, len(ns))
		for i, n := range ns {
			vals[i] = n.v
		}
		rects := squarify(vals, x, y, w, h)
		for i, n := range ns {
			rc := rects[i]
			if rc[2]*rc[3] < visibleMin || rc[2] < 1 || rc[3] < 1 {
				continue
			}
			var lv obj
			if n.depth < len(levels) {
				lv = asObj(levels[n.depth])
			}
			st := mergeObj(mergeObj(getObj(o, "itemStyle"), getObj(lv, "itemStyle")), n.it.style)
			leaf := len(n.children) == 0 || (leafDepth > 0 && n.depth+1 >= leafDepth)
			defBorder := 1.0
			if n.depth == 0 && !leaf {
				defBorder = 2
			}
			sw := getNum(st, defBorder, "borderWidth")
			bc := colorOf(st["borderColor"])
			if bc == "" {
				bc = r.th.Bg
			}
			gap := getNum(st, 0, "gapWidth")
			el := &scene.Rect{X: rc[0], Y: rc[1], W: rc[2], H: rc[3], Fill: n.color, Stroke: bc, SW: sw}
			if !leaf && !getBool(mergeObj(upper, getObj(lv, "upperLabel")), false, "show") {
				// 有子节点的块只画分隔边，底色由子节点铺满（避免边缘露出一圈父节点颜色）
				el.Fill = ""
			}
			if leaf {
				el.Tip = r.sc.AddTip(scene.Tip{Title: strings.Join(n.path[:len(n.path)-1], " / "), Rows: []scene.TipRow{{Color: n.color, Label: n.name, Value: r.tipVal(s, nil, n.v)}}})
				if el.Tip != nil && r.sc.Tips[*el.Tip].Title == "" {
					r.sc.Tips[*el.Tip].Title = s.name
				}
			}
			r.mid = append(r.mid, el)
			if leaf {
				ilb := mergeObj(mergeObj(lb, getObj(lv, "label")), n.it.label)
				if getBool(ilb, true, "show") {
					r.treemapLabel(s, n, ilb, rc)
				}
				continue
			}
			inset := math.Max(gap, sw)
			top := 0.0
			ulb := mergeObj(upper, getObj(lv, "upperLabel"))
			if getBool(ulb, false, "show") {
				size, col, weight := textStyle(ulb, 12, "", false)
				hh := getNum(ulb, r.lineH(size)+6, "height")
				if col == "" {
					col = scene.Contrast(n.color, "#333333", "#ffffff")
				}
				r.labels = append(r.labels, &scene.Text{X: rc[0] + 5, Y: rc[1] + hh/2, S: n.name, Size: size, Color: col, Weight: weight, Baseline: "middle", MaxW: math.Max(rc[2]-10, 0)})
				top = hh
			}
			walk(n.children, rc[0]+inset, rc[1]+inset+top, rc[2]-2*inset, rc[3]-2*inset-top)
		}
	}
	walk(roots, bx, by, bw, bh)
}

func (r *renderer) treemapLabel(s *series, n *tnode, lb obj, rc [4]float64) {
	size, col, weight := textStyle(lb, 12, "", false)
	if col == "" {
		col = scene.Contrast(n.color, "#333333", "#ffffff")
	}
	text := n.name
	if f, ok := lb["formatter"].(string); ok {
		text = applyTpl(f, tplCtx{a: s.name, b: n.name, c: r.labelVal(s, nil, n.v)})
	}
	if text == "" {
		return
	}
	lh := r.lineH(size)
	if rc[2] < 24 || rc[3] < lh+4 {
		return
	}
	lines := scene.Lines(text)
	maxLines := int((rc[3] - 8) / lh)
	if maxLines < len(lines) {
		lines = lines[:max(maxLines, 1)]
	}
	r.labels = append(r.labels, &scene.Text{X: rc[0] + 5, Y: rc[1] + 5, S: strings.Join(lines, "\n"), Size: size, Color: col, Weight: weight,
		Baseline: "top", MaxW: rc[2] - 10})
}

// ---------- 旭日图 ----------

func (r *renderer) drawSunburst(s *series) {
	r.drawn = true
	o := s.opt
	W, H := r.w, r.h
	cx := length(asArrAt(o["center"], 0), W, W/2)
	cy := length(asArrAt(o["center"], 1), H, H/2)
	size := math.Min(W, H) / 2
	r0, r1 := 0.0, size*0.75
	if arr := asArr(o["radius"]); len(arr) >= 2 {
		r0, r1 = length(arr[0], size, 0), length(arr[1], size, size*0.75)
	} else if v, ok := o["radius"]; ok && v != nil {
		r1 = length(v, size, size*0.75)
	}
	var k float64
	cx, cy, k = r.fitRound(cx, cy, r1, has(o, "center"), 0)
	r0, r1 = r0*k, r1*k
	roots := buildTree(s.items, nil, 0, getStr(o, "desc", "sort"))
	if len(roots) == 0 {
		return
	}
	levels := asArr(o["levels"])
	r.colorTree(s, roots, "", nil)
	// 旭日图子节点默认与父节点同色（ECharts 默认），靠白色描边区分
	var same func(ns []*tnode, parent string)
	same = func(ns []*tnode, parent string) {
		for _, n := range ns {
			if parent != "" && colorOf(n.it.style["color"]) == "" {
				n.color = parent
			}
			same(n.children, n.color)
		}
	}
	same(roots, "")
	height := treeHeight(roots)
	if height == 0 {
		return
	}
	dr := (r1 - r0) / float64(height)
	start := -getNum(o, 90, "startAngle") * math.Pi / 180
	dir := 1.0
	if !getBool(o, true, "clockwise") {
		dir = -1
	}
	st := getObj(o, "itemStyle")
	bc := colorOf(st["borderColor"])
	if bc == "" {
		bc = r.th.Bg
	}
	sw := getNum(st, 1, "borderWidth")
	lb := getObj(o, "label")
	var walk func(ns []*tnode, a0, a1 float64, total float64)
	walk = func(ns []*tnode, a0, a1 float64, total float64) {
		a := a0
		for _, n := range ns {
			if total <= 0 {
				return
			}
			span := (a1 - a0) * n.v / total
			b0, b1 := a, a+span
			a = b1
			lo, hi := math.Min(b0, b1), math.Max(b0, b1)
			ir := r0 + dr*float64(n.depth)
			or := ir + dr
			var lv obj
			if n.depth+1 < len(levels) {
				lv = asObj(levels[n.depth+1])
			}
			if lr := asArr(get(lv, "r")); lr == nil {
				if v, ok := lv["r"]; ok {
					or = length(v, size, or)
				}
				if v, ok := lv["r0"]; ok {
					ir = length(v, size, ir)
				}
			}
			el := &scene.Path{D: sectorPath(cx, cy, ir, or, lo, hi).D, Fill: n.color, Stroke: bc, SW: sw, Join: "round"}
			el.Tip = r.sc.AddTip(scene.Tip{Title: strings.Join(n.path, " / "), Rows: []scene.TipRow{{Color: n.color, Label: n.name, Value: r.tipVal(s, nil, n.v)}}})
			r.mid = append(r.mid, el)
			ilb := mergeObj(mergeObj(lb, getObj(lv, "label")), n.it.label)
			if getBool(ilb, true, "show") && n.name != "" {
				r.sunburstLabel(n, ilb, cx, cy, ir, or, lo, hi)
			}
			if len(n.children) > 0 {
				sum := 0.0
				for _, c := range n.children {
					sum += c.v
				}
				walk(n.children, b0, b0+(b1-b0)*math.Min(1, sum/math.Max(n.v, 1e-12)), sum)
			}
		}
	}
	total := 0.0
	for _, n := range roots {
		total += n.v
	}
	walk(roots, start, start+dir*2*math.Pi, total)
}

func (r *renderer) sunburstLabel(n *tnode, lb obj, cx, cy, ir, or, a0, a1 float64) {
	size, col, weight := textStyle(lb, 12, "", false)
	if col == "" {
		col = scene.Contrast(n.color, "#333333", "#ffffff")
	}
	mid := (a0 + a1) / 2
	lr := (ir + or) / 2
	if ir == 0 {
		lr = or * 0.55
	}
	lh := r.lineH(size)
	// 扇形在标签半径处的弧长要放得下一行字
	if (a1-a0)*lr < lh*0.9 && a1-a0 < 2*math.Pi-1e-6 {
		return
	}
	avail := or - ir - 6
	if ir == 0 {
		avail = or*0.9 - 6
	}
	if avail < 14 {
		return
	}
	rot := mid * 180 / math.Pi
	anchor := "middle"
	rotate := lb["rotate"]
	if s, ok := rotate.(string); ok && s == "tangential" {
		rot += 90
	} else if f, ok := toNum(rotate); ok {
		rot = -f
	}
	for rot > 180 {
		rot -= 360
	}
	for rot < -180 {
		rot += 360
	}
	if rot > 90 || rot < -90 {
		rot += 180
	}
	if a1-a0 >= 2*math.Pi-1e-6 {
		rot = 0
	}
	r.labels = append(r.labels, &scene.Text{X: cx + lr*math.Cos(mid), Y: cy + lr*math.Sin(mid), S: n.name, Size: size, Color: col, Weight: weight,
		Anchor: anchor, Baseline: "middle", Rot: rot, MaxW: avail})
}
