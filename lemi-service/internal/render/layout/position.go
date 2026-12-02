package layout

import (
	"math"
	"sort"
)

// ---------- 横坐标（内部方向的 x） ----------

func (s *lay) left(v int) float64 {
	if s.isMarker(v) {
		return 0
	}
	return s.ln[v].w / 2
}

func (s *lay) right(v int) float64 {
	if s.isMarker(v) {
		return 0
	}
	return s.ln[v].w/2 + s.ln[v].loopExt
}

func (s *lay) margin(v int) float64 {
	switch s.ln[v].kind {
	case kDummy, kLabel:
		return s.esep / 2
	}
	return s.nsep / 2
}

// gap 是同一层相邻两项之间（a 在左、b 在右）除了半宽之外还要留的距离。
func (s *lay) gap(a, b int) float64 {
	na, nb := s.ln[a], s.ln[b]
	if na.kind == kBorderL && nb.kind == kBorderR {
		return 2 * s.pad // 空子图块
	}
	if na.kind == kBorderL {
		return s.pad + s.titleOrder[na.orig]
	}
	if nb.kind == kBorderR {
		return s.pad
	}
	return s.margin(a) + s.margin(b)
}

// varOf 是分层图节点在辅助图里的变量：边框标记映射到所属子图的左右边框变量。
func (s *lay) varOf(v int) int {
	n := s.ln[v]
	switch n.kind {
	case kBorderL:
		return len(s.ln) + 2*n.orig
	case kBorderR:
		return len(s.ln) + 2*n.orig + 1
	}
	return v
}

func (s *lay) positionX() {
	nl := len(s.ln)
	nc := len(s.clParent)
	nv := nl + 2*nc
	var edges []nsEdge
	// 同层相邻两项的最小距离
	for _, layer := range s.layers {
		for i := 1; i < len(layer); i++ {
			a, b := layer[i-1], layer[i]
			d := s.right(a) + s.left(b) + s.gap(a, b)
			edges = append(edges, nsEdge{s.varOf(a), s.varOf(b), d, 0})
		}
	}
	// 子图：框至少容纳标题，并尽量收紧
	for c := 0; c < nc; c++ {
		edges = append(edges, nsEdge{nl + 2*c, nl + 2*c + 1, math.Max(s.minOrderW[c], 2*s.pad), 1})
	}
	// 拉直：每条分层边一个辅助顶点，最小化 Σ ω·Ω·|x_u - x_v|（虚拟节点之间的段权重更大，长边更直）
	for _, e := range s.le {
		omega := 1.0
		du, dv := s.ln[e.u].kind != kReal, s.ln[e.v].kind != kReal
		switch {
		case du && dv:
			omega = 8
		case du || dv:
			omega = 2
		}
		aux := nv
		nv++
		edges = append(edges, nsEdge{aux, e.u, 0, e.w * omega}, nsEdge{aux, e.v, 0, e.w * omega})
	}
	val := networkSimplex(nv, edges, 20*nv+500)
	s.x = make([]float64, nl)
	for v := 0; v < nl; v++ {
		s.x[v] = val[s.varOf(v)]
	}
	s.clX = make([][2]float64, nc)
	for c := 0; c < nc; c++ {
		s.clX[c] = [2]float64{val[nl+2*c], val[nl+2*c+1]}
	}
	s.balance()
	// 归一：最左边从 0 开始
	lo := math.Inf(1)
	for _, layer := range s.layers {
		for _, v := range layer {
			if s.isMarker(v) {
				lo = math.Min(lo, s.markerX(v))
			} else {
				lo = math.Min(lo, s.x[v]-s.left(v))
			}
		}
	}
	if math.IsInf(lo, 0) {
		lo = 0
	}
	for v := range s.x {
		s.x[v] -= lo
	}
	for c := range s.clX {
		s.clX[c][0] -= lo
		s.clX[c][1] -= lo
	}
}

func (s *lay) markerX(v int) float64 {
	n := s.ln[v]
	if n.kind == kBorderL {
		return s.clX[n.orig][0]
	}
	return s.clX[n.orig][1]
}

func (s *lay) xOf(v int) float64 {
	if s.isMarker(v) {
		return s.markerX(v)
	}
	return s.x[v]
}

// balance 在不增加加权总长的前提下，把每个节点挪到邻居加权中位区间的中点（父节点居中于子节点之上等）。
func (s *lay) balance() {
	type nb struct{ x, w float64 }
	for round := 0; round < 4; round++ {
		order := make([]int, 0, len(s.layers))
		for r := range s.layers {
			order = append(order, r)
		}
		if round%2 == 1 {
			sort.Sort(sort.Reverse(sort.IntSlice(order)))
		}
		for _, r := range order {
			layer := s.layers[r]
			for i, v := range layer {
				if s.isMarker(v) {
					continue
				}
				var list []nb
				total := 0.0
				for _, e := range s.in[v] {
					list = append(list, nb{s.x[s.le[e].u], s.le[e].w})
					total += s.le[e].w
				}
				for _, e := range s.out[v] {
					list = append(list, nb{s.x[s.le[e].v], s.le[e].w})
					total += s.le[e].w
				}
				if len(list) == 0 {
					continue
				}
				sort.Slice(list, func(a, b int) bool { return list[a].x < list[b].x })
				// 加权中位区间 [lo, hi]
				acc := 0.0
				lo, hi := list[0].x, list[len(list)-1].x
				for _, p := range list {
					acc += p.w
					if acc >= total/2-1e-9 {
						lo = p.x
						break
					}
				}
				acc = 0
				for k := len(list) - 1; k >= 0; k-- {
					acc += list[k].w
					if acc >= total/2-1e-9 {
						hi = list[k].x
						break
					}
				}
				if lo > hi {
					lo, hi = hi, lo
				}
				cur := s.x[v]
				if cur < lo-1e-6 || cur > hi+1e-6 {
					continue // 不在最优区间里（被别的约束卡住），不动
				}
				lb, ub := math.Inf(-1), math.Inf(1)
				if i > 0 {
					a := layer[i-1]
					lb = s.xOf(a) + s.right(a) + s.gap(a, v) + s.left(v)
				}
				if i+1 < len(layer) {
					b := layer[i+1]
					ub = s.xOf(b) - s.left(b) - s.gap(v, b) - s.right(v)
				}
				lo2, hi2 := math.Max(lo, lb), math.Min(hi, ub)
				if lo2 > hi2 {
					continue
				}
				target := (lo + hi) / 2
				s.x[v] = math.Max(lo2, math.Min(hi2, target))
			}
		}
	}
}

// ---------- 纵坐标（层） ----------

func (s *lay) positionY() {
	nr := s.maxRank + 1
	s.hmax = make([]float64, nr)
	for _, n := range s.ln {
		if n.kind == kBorderL || n.kind == kBorderR {
			continue
		}
		s.hmax[n.rank] = math.Max(s.hmax[n.rank], n.h)
	}
	// 子图边框在层外占的距离（内层子图与外层同一层开始 / 结束时叠加）
	nc := len(s.clParent)
	s.topExt = make([]float64, nc)
	s.botExt = make([]float64, nc)
	titleEnd := s.dir == "BT" // BT 翻转后标题在内部方向的下边
	byDepth := make([]int, nc)
	for i := range byDepth {
		byDepth[i] = i
	}
	sort.Slice(byDepth, func(a, b int) bool { return s.clDepth[byDepth[a]] > s.clDepth[byDepth[b]] })
	for _, c := range byDepth {
		t, b := s.pad, s.pad
		if titleEnd {
			b += s.titleRank[c]
		} else {
			t += s.titleRank[c]
		}
		for _, d := range s.clChildren[c] {
			if s.clTop[d] == s.clTop[c] {
				t = math.Max(t, s.pad+s.topExt[d]+boolf(!titleEnd)*s.titleRank[c])
			}
			if s.clBottom[d] == s.clBottom[c] {
				b = math.Max(b, s.pad+s.botExt[d]+boolf(titleEnd)*s.titleRank[c])
			}
		}
		s.topExt[c], s.botExt[c] = t, b
	}
	above := make([]float64, nr) // 第 r 层上方要额外留的距离
	below := make([]float64, nr)
	for c := 0; c < nc; c++ {
		above[s.clTop[c]] = math.Max(above[s.clTop[c]], s.topExt[c])
		below[s.clBottom[c]] = math.Max(below[s.clBottom[c]], s.botExt[c])
	}
	s.y = make([]float64, nr)
	yy := above[0]
	for r := 0; r < nr; r++ {
		if r > 0 {
			yy += s.rsep/2 + below[r-1] + above[r]
		}
		s.y[r] = yy + s.hmax[r]/2
		yy += s.hmax[r]
	}
}

func boolf(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// ---------- 输出 ----------

type ipt = [2]float64

func (s *lay) output() *Result {
	res := &Result{Nodes: map[string]Rect{}, Clusters: map[string]Rect{}, Edges: make([]Route, len(s.g.Edges))}
	// 内部坐标里的矩形
	nodeRect := func(v int) Rect {
		n := s.ln[v]
		return Rect{s.x[v] - n.w/2, s.y[n.rank] - n.h/2, n.w, n.h}
	}
	clRect := make([]Rect, len(s.clParent))
	for c := range s.clParent {
		top := s.y[s.clTop[c]] - s.hmax[s.clTop[c]]/2 - s.topExt[c]
		bot := s.y[s.clBottom[c]] + s.hmax[s.clBottom[c]]/2 + s.botExt[c]
		clRect[c] = Rect{s.clX[c][0], top, s.clX[c][1] - s.clX[c][0], bot - top}
	}
	routes := make([][]ipt, len(s.g.Edges))
	labels := make([]ipt, len(s.g.Edges))
	for i := range s.routes {
		r := &s.routes[i]
		if !r.ok || r.loop || len(r.chain) == 0 {
			continue
		}
		pts := make([]ipt, 0, len(r.chain))
		for _, v := range r.chain {
			pts = append(pts, ipt{s.x[v], s.y[s.ln[v].rank]})
		}
		if r.label >= 0 {
			labels[i] = ipt{s.x[r.label], s.y[s.ln[r.label].rank]}
		}
		if r.reversed {
			for a, b := 0, len(pts)-1; a < b; a, b = a+1, b-1 {
				pts[a], pts[b] = pts[b], pts[a]
			}
		}
		if r.from.cl >= 0 {
			pts = clipStart(pts, clRect[r.from.cl])
		}
		if r.to.cl >= 0 {
			pts = reversePts(clipStart(reversePts(pts), clRect[r.to.cl]))
		}
		routes[i] = pts
	}
	for _, lp := range s.loops {
		v := lp.node
		rc := nodeRect(v)
		cy := rc.CY()
		d := 25 + 14*float64(lp.k)
		hh := math.Min(rc.H/4, 12)
		x0 := rc.X + rc.W
		pts := []ipt{{x0, cy - hh}, {x0 + d, cy - hh - 4}, {x0 + d, cy + hh + 4}, {x0, cy + hh}}
		routes[lp.edge] = pts
		if lp.lw > 0 {
			labels[lp.edge] = ipt{x0 + d + 4 + lp.lw/2, cy}
		}
	}
	// 变换到屏幕方向
	var iw, ih float64
	for v := range s.ln {
		if s.isMarker(v) {
			continue
		}
		rc := nodeRect(v)
		iw = math.Max(iw, rc.X+rc.W+s.ln[v].loopExt)
		ih = math.Max(ih, rc.Y+rc.H)
	}
	for _, rc := range clRect {
		iw = math.Max(iw, rc.X+rc.W)
		ih = math.Max(ih, rc.Y+rc.H)
	}
	for _, pts := range routes {
		for _, p := range pts {
			iw = math.Max(iw, p[0])
			ih = math.Max(ih, p[1])
		}
	}
	tp := func(p ipt) ipt {
		switch s.dir {
		case "BT":
			return ipt{p[0], ih - p[1]}
		case "LR":
			return ipt{p[1], p[0]}
		case "RL":
			return ipt{ih - p[1], p[0]}
		}
		return p
	}
	tr := func(r Rect) Rect {
		a := tp(ipt{r.X, r.Y})
		b := tp(ipt{r.X + r.W, r.Y + r.H})
		return Rect{math.Min(a[0], b[0]), math.Min(a[1], b[1]), math.Abs(b[0] - a[0]), math.Abs(b[1] - a[1])}
	}
	for v, id := range s.nodeIDs {
		if s.holder[v] {
			continue
		}
		res.Nodes[id] = tr(nodeRect(v))
	}
	for id, c := range s.clIdx {
		rc := tr(clRect[c])
		// 横向布局时标题宽度不参与排版：框比标题窄就向两边放宽
		if s.horizontal() {
			need := s.g.Clusters[s.clSrc(id)].LabelW + 2*s.pad
			if rc.W < need {
				rc.X -= (need - rc.W) / 2
				rc.W = need
			}
		}
		res.Clusters[id] = rc
	}
	for i := range s.routes {
		r := s.routes[i]
		if !r.ok || routes[i] == nil {
			continue
		}
		route := Route{Loop: r.loop, FromCluster: r.from.cl >= 0, ToCluster: r.to.cl >= 0}
		for _, p := range routes[i] {
			route.Points = append(route.Points, tp(p))
		}
		e := s.g.Edges[i]
		if e.LabelW > 0 && e.LabelH > 0 && (r.label >= 0 || r.loop) {
			route.HasLabel = true
			route.Label = tp(labels[i])
		} else if e.LabelW > 0 && e.LabelH > 0 && len(route.Points) >= 2 {
			// 同层连线：文字放中点
			a, b := route.Points[0], route.Points[len(route.Points)-1]
			route.HasLabel = true
			route.Label = ipt{(a[0] + b[0]) / 2, (a[1] + b[1]) / 2}
		}
		res.Edges[i] = route
	}
	// 整体平移到 (0, 0) 起，求总尺寸
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	grow := func(x0, y0, x1, y1 float64) {
		minX, minY = math.Min(minX, x0), math.Min(minY, y0)
		maxX, maxY = math.Max(maxX, x1), math.Max(maxY, y1)
	}
	for _, rc := range res.Nodes {
		grow(rc.X, rc.Y, rc.X+rc.W, rc.Y+rc.H)
	}
	for _, rc := range res.Clusters {
		grow(rc.X, rc.Y, rc.X+rc.W, rc.Y+rc.H)
	}
	for i, r := range res.Edges {
		for _, p := range r.Points {
			grow(p[0], p[1], p[0], p[1])
		}
		if r.HasLabel {
			e := s.g.Edges[i]
			grow(r.Label[0]-e.LabelW/2, r.Label[1]-e.LabelH/2, r.Label[0]+e.LabelW/2, r.Label[1]+e.LabelH/2)
		}
	}
	if math.IsInf(minX, 0) {
		return res
	}
	for id, rc := range res.Nodes {
		rc.X -= minX
		rc.Y -= minY
		res.Nodes[id] = rc
	}
	for id, rc := range res.Clusters {
		rc.X -= minX
		rc.Y -= minY
		res.Clusters[id] = rc
	}
	for i := range res.Edges {
		for k := range res.Edges[i].Points {
			res.Edges[i].Points[k][0] -= minX
			res.Edges[i].Points[k][1] -= minY
		}
		res.Edges[i].Label[0] -= minX
		res.Edges[i].Label[1] -= minY
	}
	res.W, res.H = maxX-minX, maxY-minY
	return res
}

func (s *lay) clSrc(id string) int {
	for i, c := range s.g.Clusters {
		if c.ID == id {
			return i
		}
	}
	return 0
}

func reversePts(p []ipt) []ipt {
	out := make([]ipt, len(p))
	for i := range p {
		out[i] = p[len(p)-1-i]
	}
	return out
}

func inRect(p ipt, r Rect) bool {
	return p[0] >= r.X && p[0] <= r.X+r.W && p[1] >= r.Y && p[1] <= r.Y+r.H
}

// clipStart 把从子图内部出发的折线裁到子图边框：去掉框内的部分，起点放在出框处。
func clipStart(pts []ipt, r Rect) []ipt {
	if len(pts) < 2 || !inRect(pts[0], r) {
		return pts
	}
	for i := 1; i < len(pts); i++ {
		if inRect(pts[i], r) {
			continue
		}
		a, b := pts[i-1], pts[i]
		p := segRectExit(a, b, r)
		out := []ipt{p}
		return append(out, pts[i:]...)
	}
	return pts
}

// segRectExit 求从框内点 a 到框外点 b 的线段离开矩形的交点。
func segRectExit(a, b ipt, r Rect) ipt {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t := 1.0
	if dx > 0 {
		t = math.Min(t, (r.X+r.W-a[0])/dx)
	} else if dx < 0 {
		t = math.Min(t, (r.X-a[0])/dx)
	}
	if dy > 0 {
		t = math.Min(t, (r.Y+r.H-a[1])/dy)
	} else if dy < 0 {
		t = math.Min(t, (r.Y-a[1])/dy)
	}
	t = math.Max(0, t)
	return ipt{a[0] + dx*t, a[1] + dy*t}
}
