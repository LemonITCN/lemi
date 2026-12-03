package chart

import (
	"math"
	"sort"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type snode struct {
	it      *item
	name    string
	idx     int
	value   float64
	depth   int
	fixed   bool
	in, out []*slink
	x, y, h float64
	color   string
}

type slink struct {
	l       *link
	src     *snode
	dst     *snode
	w       float64 // 像素粗细
	sy, ty  float64 // 在源、目标节点上的起点 y
	opt     obj
	visible bool
}

// drawSankey 桑基图：按深度分列（justify 对齐）、按流量算节点高度、多轮松弛减少交叉，与 d3-sankey / ECharts 的做法一致。
func (r *renderer) drawSankey(s *series) {
	r.drawn = true
	o := s.opt
	W, H := r.w, r.h
	left := length(o["left"], W, W*0.05)
	top := length(o["top"], H, H*0.05)
	right := length(o["right"], W, W*0.2)
	bottom := length(o["bottom"], H, H*0.05)
	top = math.Max(top, r.usedTop+6)
	x0, y0 := left, top
	w, h := W-left-right, H-top-bottom
	if v := length(o["width"], W, -1); v > 0 {
		w = v
	}
	if v := length(o["height"], H, -1); v > 0 {
		h = v
	}
	if w < 20 || h < 20 {
		return
	}
	nw := getNum(o, 20, "nodeWidth")
	gap := getNum(o, 8, "nodeGap")
	vertical := getStr(o, "horizontal", "orient") == "vertical"
	if vertical {
		// 竖排：交换宽高计算，最后转回
		w, h = h, w
	}
	nodes := map[string]*snode{}
	var list []*snode
	for i, it := range s.items {
		n := &snode{it: it, name: it.name, idx: i, depth: -1}
		if it.depth > 0 {
			n.depth, n.fixed = it.depth-1, true
		}
		nodes[it.name] = n
		list = append(list, n)
	}
	var links []*slink
	for _, l := range s.links {
		a, b := nodes[l.source], nodes[l.target]
		if a == nil || b == nil {
			continue
		}
		sl := &slink{l: l, src: a, dst: b, opt: l.opt}
		a.out = append(a.out, sl)
		b.in = append(b.in, sl)
		links = append(links, sl)
	}
	for _, n := range list {
		sin, sout := 0.0, 0.0
		for _, l := range n.in {
			sin += l.l.value
		}
		for _, l := range n.out {
			sout += l.l.value
		}
		n.value = math.Max(sin, sout)
		if v := n.it.val(0); !math.IsNaN(v) && v > n.value {
			n.value = v
		}
	}
	// 深度：从源头开始的最长路径（有环时最多走 n 轮）
	maxDepth := 0
	for _, n := range list {
		if !n.fixed && len(n.in) == 0 {
			n.depth = 0
		}
	}
	for iter := 0; iter < len(list)+1; iter++ {
		changed := false
		for _, n := range list {
			if n.depth < 0 {
				continue
			}
			for _, l := range n.out {
				if !l.dst.fixed && l.dst.depth < n.depth+1 && n.depth+1 <= len(list) {
					l.dst.depth = n.depth + 1
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	for _, n := range list {
		if n.depth < 0 {
			n.depth = 0
		}
		maxDepth = max(maxDepth, n.depth)
	}
	switch getStr(o, "justify", "nodeAlign") {
	case "right":
		// 按到终点的最长路径对齐右侧
		height := map[*snode]int{}
		for iter := 0; iter < len(list)+1; iter++ {
			changed := false
			for _, n := range list {
				for _, l := range n.in {
					if height[l.src] < height[n]+1 && height[n]+1 <= len(list) {
						height[l.src] = height[n] + 1
						changed = true
					}
				}
			}
			if !changed {
				break
			}
		}
		for _, n := range list {
			if !n.fixed {
				n.depth = maxDepth - height[n]
			}
		}
	case "left":
	default:
		for _, n := range list {
			if !n.fixed && len(n.out) == 0 {
				n.depth = maxDepth
			}
		}
	}
	cols := make([][]*snode, maxDepth+1)
	for _, n := range list {
		cols[n.depth] = append(cols[n.depth], n)
	}
	colX := func(d int) float64 {
		if maxDepth == 0 {
			return 0
		}
		return float64(d) * (w - nw) / float64(maxDepth)
	}
	ky := math.Inf(1)
	for _, col := range cols {
		sum := 0.0
		for _, n := range col {
			sum += n.value
		}
		if sum > 0 {
			ky = math.Min(ky, (h-float64(len(col)-1)*gap)/sum)
		}
	}
	if math.IsInf(ky, 0) || ky <= 0 {
		ky = 1
	}
	for _, col := range cols {
		y := 0.0
		for _, n := range col {
			n.x = colX(n.depth)
			n.h = math.Max(n.value*ky, 1)
			n.y = y
			y += n.h + gap
		}
	}
	for _, l := range links {
		l.w = l.l.value * ky
	}
	iters := int(getNum(o, 32, "layoutIterations"))
	if iters < 0 || iters > 200 {
		iters = 32
	}
	resolve := func() {
		for _, col := range cols {
			sort.SliceStable(col, func(i, j int) bool { return col[i].y < col[j].y })
			y := 0.0
			for _, n := range col {
				if n.y < y {
					n.y = y
				}
				y = n.y + n.h + gap
			}
			// 超出底部时往上推
			if over := y - gap - h; over > 0 {
				y = h
				for i := len(col) - 1; i >= 0; i-- {
					n := col[i]
					if n.y+n.h > y {
						n.y = y - n.h
					}
					y = n.y - gap
				}
			}
		}
	}
	center := func(n *snode) float64 { return n.y + n.h/2 }
	alpha := 1.0
	for i := 0; i < iters; i++ {
		alpha *= 0.99
		// 从右往左：按下游节点的加权中心
		for d := maxDepth; d >= 0; d-- {
			for _, n := range cols[d] {
				if len(n.out) == 0 {
					continue
				}
				sum, wsum := 0.0, 0.0
				for _, l := range n.out {
					sum += center(l.dst) * l.l.value
					wsum += l.l.value
				}
				if wsum > 0 {
					n.y += (sum/wsum - center(n)) * alpha
				}
			}
		}
		resolve()
		// 从左往右：按上游节点
		for d := 0; d <= maxDepth; d++ {
			for _, n := range cols[d] {
				if len(n.in) == 0 {
					continue
				}
				sum, wsum := 0.0, 0.0
				for _, l := range n.in {
					sum += center(l.src) * l.l.value
					wsum += l.l.value
				}
				if wsum > 0 {
					n.y += (sum/wsum - center(n)) * alpha
				}
			}
		}
		resolve()
	}
	// 连线在节点上的排布：出边按目标的位置、入边按来源的位置排序
	for _, n := range list {
		sort.SliceStable(n.out, func(i, j int) bool { return n.out[i].dst.y < n.out[j].dst.y })
		sort.SliceStable(n.in, func(i, j int) bool { return n.in[i].src.y < n.in[j].src.y })
		y := n.y
		for _, l := range n.out {
			l.sy = y
			y += l.w
		}
		y = n.y
		for _, l := range n.in {
			l.ty = y
			y += l.w
		}
	}
	// 坐标换算到画布
	tr := func(x, y float64) (float64, float64) {
		if vertical {
			return x0 + y, y0 + x
		}
		return x0 + x, y0 + y
	}
	for _, n := range list {
		col := colorOf(n.it.style["color"])
		if col == "" {
			col = r.palColor(n.idx)
		}
		n.color = col
	}
	ls := getObj(o, "lineStyle")
	curv := getNum(ls, 0.5, "curveness")
	lop := clamp(getNum(ls, 0.2, "opacity"), 0, 1)
	baseLink := colorOf(ls["color"])
	mode, _ := ls["color"].(string)
	for _, l := range links {
		lo := mergeObj(ls, getObj(l.opt, "lineStyle"))
		col := colorOf(lo["color"])
		m := mode
		if s, ok := lo["color"].(string); ok {
			m = s
		}
		var grad *scene.Gradient
		switch m {
		case "source":
			col = l.src.color
		case "target":
			col = l.dst.color
		case "gradient":
			col = l.src.color
		}
		if col == "" {
			col = baseLink
		}
		if col == "" {
			col = "#314656"
			if r.th.Dark {
				col = "#b9b8ce"
			}
		}
		op := clamp(getNum(lo, lop, "opacity"), 0, 1)
		sx := l.src.x + nw
		tx := l.dst.x
		var p *scene.PathBuilder
		if l.src.depth >= l.dst.depth {
			// 回流的边：画在节点之间的直带
			tx = l.dst.x
		}
		xi := sx + (tx-sx)*curv
		xj := tx - (tx-sx)*curv
		ax, ay := tr(sx, l.sy)
		c1x, c1y := tr(xi, l.sy)
		c2x, c2y := tr(xj, l.ty)
		bx, by := tr(tx, l.ty)
		ex, ey := tr(tx, l.ty+l.w)
		c3x, c3y := tr(xj, l.ty+l.w)
		c4x, c4y := tr(xi, l.sy+l.w)
		fx, fy := tr(sx, l.sy+l.w)
		p = scene.P().M(ax, ay).C(c1x, c1y, c2x, c2y, bx, by).L(ex, ey).C(c3x, c3y, c4x, c4y, fx, fy).Z()
		if m == "gradient" {
			gx1, gy1 := tr(sx, l.sy)
			gx2, gy2 := tr(tx, l.sy)
			grad = &scene.Gradient{Lin: [4]float64{gx1, gy1, gx2, gy2}, Stops: []scene.Stop{{Off: 0, Color: scene.Alpha(l.src.color, op)}, {Off: 1, Color: scene.Alpha(l.dst.color, op)}}}
		}
		el := &scene.Path{D: p.D, Fill: scene.Alpha(col, op), FillG: grad}
		el.Tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: l.src.color, Label: l.src.name + " > " + l.dst.name, Value: r.tipVal(s, nil, l.l.value)}}})
		r.mid = append(r.mid, el)
	}
	st := getObj(o, "itemStyle")
	bc := colorOf(st["borderColor"])
	bw := getNum(st, 0, "borderWidth")
	lb := getObj(o, "label")
	for _, n := range list {
		x, y := tr(n.x, n.y)
		ww, hh := nw, n.h
		if vertical {
			ww, hh = n.h, nw
		}
		el := &scene.Rect{X: x, Y: y, W: ww, H: hh, Fill: n.color, Stroke: bc, SW: bw}
		el.Tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: n.color, Label: n.name, Value: r.tipVal(s, nil, n.value)}}})
		r.mid = append(r.mid, el)
		ilb := mergeObj(lb, n.it.label)
		if !getBool(ilb, true, "show") {
			continue
		}
		size, col, weight := textStyle(ilb, 12, r.th.Chart.Text, false)
		text := n.name
		if f, ok := ilb["formatter"].(string); ok {
			text = applyTpl(f, tplCtx{a: s.name, b: n.name, c: r.labelVal(s, nil, n.value)})
		}
		t := &scene.Text{S: text, Size: size, Color: col, Weight: weight, Baseline: "middle"}
		pos := getStr(ilb, "right", "position")
		if vertical {
			t.X, t.Y, t.Anchor, t.Baseline = x+ww/2, y+hh+5, "middle", "top"
		} else if pos == "left" || (pos == "right" && x+ww+5+r.textW(text, size) > W-4 && x > W/2) {
			t.X, t.Y, t.Anchor = x-5, y+hh/2, "end"
		} else if pos == "inside" {
			t.X, t.Y = x+3, y+hh/2
		} else {
			t.X, t.Y = x+ww+5, y+hh/2
			t.MaxW = math.Max(W-t.X-4, 30)
		}
		r.labels = append(r.labels, t)
	}
}
