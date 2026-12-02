package scene

import "math"

// Hit 是命中测试的结果。
type Hit struct {
	Found bool
	Tip   int // -1 = 没有
	Act   int // -1 = 没有
	ID    string
}

// HitTest 按 §8.4 的规则找鼠标点 (x, y) 下面的元素：按 items 倒序找第一个包含该点、且带 tip / act / id 的元素
// （矩形、圆按几何判断；路径有填充时按点在多边形内、只描边时按到线的距离；文字按估算框）。
// 三端界面各自实现同一规则，这里的实现给测试与对照用。
func (s *Scene) HitTest(x, y float64, m *Metrics) Hit {
	if m == nil {
		m = DefaultMetrics()
	}
	if h, ok := hitItems(s.Items, x, y, m); ok {
		return h
	}
	return Hit{Tip: -1, Act: -1}
}

func hitItems(items []Item, x, y float64, m *Metrics) (Hit, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if g, ok := it.(*Group); ok {
			if g.Clip != nil {
				c := g.Clip
				if x < c[0] || y < c[1] || x > c[0]+c[2] || y > c[1]+c[3] {
					continue
				}
			}
			if h, ok := hitItems(g.Items, x-g.TX, y-g.TY, m); ok {
				return h, true
			}
			if hasTarget(&g.Base) && groupContains(g, x-g.TX, y-g.TY, m) {
				return makeHit(&g.Base), true
			}
			continue
		}
		b := it.base()
		if !hasTarget(b) {
			continue
		}
		if contains(it, x, y, m) {
			return makeHit(b), true
		}
	}
	return Hit{}, false
}

func hasTarget(b *Base) bool { return b.Tip != nil || b.Act != nil || b.ID != "" }

func makeHit(b *Base) Hit {
	h := Hit{Found: true, Tip: -1, Act: -1, ID: b.ID}
	if b.Tip != nil {
		h.Tip = *b.Tip
	}
	if b.Act != nil {
		h.Act = *b.Act
	}
	return h
}

func groupContains(g *Group, x, y float64, m *Metrics) bool {
	for _, it := range g.Items {
		if sub, ok := it.(*Group); ok {
			if groupContains(sub, x-sub.TX, y-sub.TY, m) {
				return true
			}
			continue
		}
		if contains(it, x, y, m) {
			return true
		}
	}
	return false
}

const hitSlop = 3 // 细线的命中容差（逻辑像素）

func contains(it Item, x, y float64, m *Metrics) bool {
	switch v := it.(type) {
	case *Rect:
		return x >= v.X && x <= v.X+v.W && y >= v.Y && y <= v.Y+v.H
	case *Circle:
		r := v.R
		if v.Stroke != "" {
			r += max(v.SW, 1) / 2
		}
		return math.Hypot(x-v.CX, y-v.CY) <= r
	case *Line:
		return segDist(x, y, v.X1, v.Y1, v.X2, v.Y2) <= max(max(v.SW, 1)/2, hitSlop)
	case *Path:
		polys := Flatten(v.D)
		if v.Fill != "" || v.FillG != nil {
			if pointInPolys(x, y, polys) {
				return true
			}
		}
		if v.Stroke != "" || (v.Fill == "" && v.FillG == nil) {
			tol := max(max(v.SW, 1)/2, hitSlop)
			for _, p := range polys {
				for i := 1; i < len(p); i++ {
					if segDist(x, y, p[i-1][0], p[i-1][1], p[i][0], p[i][1]) <= tol {
						return true
					}
				}
			}
		}
		return false
	case *Text:
		px, py := x, y
		if v.Rot != 0 {
			a := -v.Rot * math.Pi / 180
			dx, dy := x-v.X, y-v.Y
			px = v.X + dx*math.Cos(a) - dy*math.Sin(a)
			py = v.Y + dx*math.Sin(a) + dy*math.Cos(a)
		}
		bx, by, bw, bh := m.TextBox(v)
		return px >= bx && px <= bx+bw && py >= by && py <= by+bh
	}
	return false
}

func segDist(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(px-x1, py-y1)
	}
	t := ((px-x1)*dx + (py-y1)*dy) / l2
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

// Flatten 把路径拆成折线（贝塞尔按 12 段逼近），每个 M 开始一条新的子路径。
func Flatten(d []Seg) [][][2]float64 {
	var out [][][2]float64
	var cur [][2]float64
	var cx, cy, sx, sy float64
	flush := func() {
		if len(cur) > 1 {
			out = append(out, cur)
		}
		cur = nil
	}
	for _, s := range d {
		switch s.Op {
		case 'M':
			flush()
			cx, cy = s.V[0], s.V[1]
			sx, sy = cx, cy
			cur = append(cur, [2]float64{cx, cy})
		case 'L':
			if cur == nil {
				cur = append(cur, [2]float64{cx, cy})
			}
			cx, cy = s.V[0], s.V[1]
			cur = append(cur, [2]float64{cx, cy})
		case 'Q':
			if cur == nil {
				cur = append(cur, [2]float64{cx, cy})
			}
			for i := 1; i <= 12; i++ {
				t := float64(i) / 12
				u := 1 - t
				cur = append(cur, [2]float64{u*u*cx + 2*u*t*s.V[0] + t*t*s.V[2], u*u*cy + 2*u*t*s.V[1] + t*t*s.V[3]})
			}
			cx, cy = s.V[2], s.V[3]
		case 'C':
			if cur == nil {
				cur = append(cur, [2]float64{cx, cy})
			}
			for i := 1; i <= 12; i++ {
				t := float64(i) / 12
				u := 1 - t
				cur = append(cur, [2]float64{
					u*u*u*cx + 3*u*u*t*s.V[0] + 3*u*t*t*s.V[2] + t*t*t*s.V[4],
					u*u*u*cy + 3*u*u*t*s.V[1] + 3*u*t*t*s.V[3] + t*t*t*s.V[5]})
			}
			cx, cy = s.V[4], s.V[5]
		case 'Z':
			if cur != nil {
				cur = append(cur, [2]float64{sx, sy})
			}
			cx, cy = sx, sy
			flush()
		}
	}
	flush()
	return out
}

// pointInPolys 非零环绕规则判断点是否在（多个子路径组成的）多边形内。
func pointInPolys(x, y float64, polys [][][2]float64) bool {
	wn := 0
	for _, p := range polys {
		n := len(p)
		for i := 0; i < n; i++ {
			a, b := p[i], p[(i+1)%n]
			if a[1] <= y {
				if b[1] > y && cross(a, b, x, y) > 0 {
					wn++
				}
			} else if b[1] <= y && cross(a, b, x, y) < 0 {
				wn--
			}
		}
	}
	return wn != 0
}

func cross(a, b [2]float64, x, y float64) float64 {
	return (b[0]-a[0])*(y-a[1]) - (x-a[0])*(b[1]-a[1])
}
