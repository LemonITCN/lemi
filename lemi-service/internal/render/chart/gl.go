package chart

import (
	"math"
	"sort"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// 3D 图（bar3D、scatter3D、surface、line3D）：在 grid3D 的盒子里按 camera 做透视/正交投影，
// 面片按深度从远到近排序后输出 2D 路径，按固定在世界坐标里的光源给面片调明暗。
//
// 世界坐标：X 向右（xAxis3D，盒宽）、Y 向里（yAxis3D，盒深）、Z 向上（zAxis3D，盒高），原点在盒子中心。

type vec3 struct{ x, y, z float64 }

type glAxis struct {
	def      *axisDef
	kind     string
	size     float64 // 盒子在该方向的边长
	min, max float64
	ticks    []float64
	labels   []string
	cats     []string
	prec     int
}

// pos 把轴上的值换成世界坐标（-size/2 ~ size/2）。
func (a *glAxis) pos(v float64) float64 {
	if math.IsNaN(v) {
		return math.NaN()
	}
	if a.kind == "category" {
		n := len(a.cats)
		if n == 0 {
			return 0
		}
		return (v+0.5)/float64(n)*a.size - a.size/2
	}
	if a.kind == "log" {
		if v <= 0 || a.min <= 0 {
			return math.NaN()
		}
		lmin, lmax := math.Log10(a.min), math.Log10(a.max)
		if lmax == lmin {
			return 0
		}
		return (math.Log10(v)-lmin)/(lmax-lmin)*a.size - a.size/2
	}
	if a.max == a.min {
		return 0
	}
	return (v-a.min)/(a.max-a.min)*a.size - a.size/2
}

type glView struct {
	alpha, beta, dist float64
	ortho             bool
	ca, sa, cb, sb    float64
	scale             float64
	ox, oy            float64
	cam               vec3
}

func newView(alpha, beta, dist float64, ortho bool) *glView {
	v := &glView{alpha: alpha, beta: beta, dist: dist, ortho: ortho}
	a, b := alpha*math.Pi/180, beta*math.Pi/180
	v.ca, v.sa, v.cb, v.sb = math.Cos(a), math.Sin(a), math.Cos(b), math.Sin(b)
	v.cam = vec3{dist * v.sb * v.ca, -dist * v.cb * v.ca, dist * v.sa}
	return v
}

// view 返回视图坐标：x 向右、z 向上、y 为离相机的深度方向。
func (v *glView) view(p vec3) (float64, float64, float64) {
	x1 := p.x*v.cb + p.y*v.sb
	y1 := -p.x*v.sb + p.y*v.cb
	y2 := y1*v.ca - p.z*v.sa
	z2 := y1*v.sa + p.z*v.ca
	return x1, y2, z2
}

// project 投影到屏幕；返回屏幕坐标与深度（越大越远）。
func (v *glView) project(p vec3) (float64, float64, float64) {
	x, y, z := v.view(p)
	depth := y + v.dist
	if v.ortho {
		return v.ox + x*v.scale, v.oy - z*v.scale, depth
	}
	d := math.Max(depth, v.dist*0.05)
	k := v.dist / d
	return v.ox + x*k*v.scale, v.oy - z*k*v.scale, depth
}

func (r *renderer) glAxis(i int, size float64, series []*series) *glAxis {
	def := r.c.gl[i]
	a := &glAxis{def: def, kind: def.kind, size: size, cats: def.cats}
	if a.kind == "category" {
		for _, c := range a.cats {
			a.labels = append(a.labels, c)
		}
		for k := range a.cats {
			a.ticks = append(a.ticks, float64(k))
		}
		return a
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range series {
		if !r.seriesVisible(s) {
			continue
		}
		for _, it := range s.items {
			v := it.val(i)
			if math.IsNaN(v) || (a.kind == "log" && v <= 0) {
				continue
			}
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	if math.IsInf(lo, 1) {
		lo, hi = 0, 1
	}
	o := def.opt
	fixMin, fixMax := false, false
	if f, ok := toNum(o["min"]); ok {
		lo, fixMin = f, true
	} else if s, ok := o["min"].(string); ok && s == "dataMin" {
		fixMin = true
	}
	if f, ok := toNum(o["max"]); ok {
		hi, fixMax = f, true
	} else if s, ok := o["max"].(string); ok && s == "dataMax" {
		fixMax = true
	}
	if a.kind == "log" {
		ts := logTicks(lo, hi, 10, 5)
		a.min, a.max, a.ticks = ts.min, ts.max, ts.vals
	} else {
		if !getBool(o, false, "scale") {
			if lo > 0 && !fixMin {
				lo = 0
			}
			if hi < 0 && !fixMax {
				hi = 0
			}
		}
		ts := valueTicks(lo, hi, int(getNum(o, 5, "splitNumber")), fixMin, fixMax, 0, 0)
		a.min, a.max, a.ticks, a.prec = ts.min, ts.max, ts.vals, ts.prec
	}
	for _, t := range a.ticks {
		label := fmtNum(roundTo(t, a.prec))
		if f, ok := get(o, "axisLabel", "formatter").(string); ok {
			label = applyTpl(f, tplCtx{value: label, c: label})
		}
		a.labels = append(a.labels, label)
	}
	return a
}

type glFace struct {
	pts    [][2]float64
	depth  float64
	fill   string
	tip    *int
	order  int // 同一根柱子的面一起画
	stroke string
	sw     float64
}

func (r *renderer) drawGL(series []*series, cam *scene.Camera) {
	r.drawn = true
	g := asObj(r.c.opt["grid3D"])
	if gl := asList(r.c.opt["grid3D"]); len(gl) > 0 {
		g = asObj(gl[0])
	}
	vc := getObj(g, "viewControl")
	alpha := getNum(vc, 20, "alpha")
	beta := getNum(vc, 40, "beta")
	dist := getNum(vc, 200, "distance")
	ortho := getStr(vc, "perspective", "projection") == "orthographic"
	if cam != nil {
		alpha, beta, dist = cam.Alpha, cam.Beta, cam.Distance
	}
	alpha = clamp(alpha, -90, 90)
	if dist <= 0 || math.IsNaN(dist) {
		dist = 200
	}
	dist = clamp(dist, 40, 400)
	beta = math.Mod(beta, 360)
	r.sc.Camera = &scene.Camera{Alpha: alpha, Beta: beta, Distance: dist}
	bw := getNum(g, 100, "boxWidth")
	bd := getNum(g, 100, "boxDepth")
	bh := getNum(g, 100, "boxHeight")
	if bw <= 0 {
		bw = 100
	}
	if bd <= 0 {
		bd = 100
	}
	if bh <= 0 {
		bh = 100
	}
	ax := r.glAxis(0, bw, series)
	ay := r.glAxis(1, bd, series)
	az := r.glAxis(2, bh, series)
	// 透视强度固定（相机离盒子中心 3.2 倍包围球半径，近大远小适中）；distance 只当缩放用：200 为 1 倍，越近越大
	rad := 0.5 * math.Sqrt(bw*bw+bd*bd+bh*bh)
	eff := rad * 3.2
	v := newView(alpha, beta, eff, ortho)
	zoom := clamp(200/dist, 0.5, 5)
	// 按包围球缩放到可用区域（旋转时大小不跳）
	top := math.Max(r.usedTop+8, 16)
	bottom := r.h - math.Max(r.usedBottom+8, 16)
	left, right := r.usedLeft+20, r.w-r.usedRight-20
	availW, availH := math.Max(right-left, 40), math.Max(bottom-top, 40)
	var extent float64
	if ortho {
		extent = rad
	} else {
		extent = rad * eff / math.Sqrt(eff*eff-rad*rad)
	}
	v.scale = math.Min(availW, availH) / 2 / (extent * 0.95) * zoom
	v.ox, v.oy = (left+right)/2, (top+bottom)/2
	hw, hd, hh := bw/2, bd/2, bh/2
	// 后面的三个面：地面，以及离相机远的 X 墙与 Y 墙
	xb := -hw
	if v.cam.x < 0 {
		xb = hw
	}
	yb := hd
	if v.cam.y > 0 {
		yb = -hd
	}
	zb := -hh
	if v.cam.z < 0 {
		zb = hh
	}
	xf, yf := -xb, -yb
	gridCol := r.th.Chart.SplitLine
	edgeCol := r.th.Chart.Zero
	line := func(a, b vec3, col string, w float64) {
		x1, y1, _ := v.project(a)
		x2, y2, _ := v.project(b)
		r.back = append(r.back, &scene.Line{X1: x1, Y1: y1, X2: x2, Y2: y2, Stroke: col, SW: w})
	}
	showSplit := getBool(g, true, "splitLine", "show")
	if showSplit {
		for _, t := range ax.ticks {
			x := ax.pos(t)
			if ax.kind == "category" {
				continue
			}
			line(vec3{x, -hd, zb}, vec3{x, hd, zb}, gridCol, 1)
			line(vec3{x, yb, -hh}, vec3{x, yb, hh}, gridCol, 1)
		}
		for _, t := range ay.ticks {
			y := ay.pos(t)
			if ay.kind == "category" {
				continue
			}
			line(vec3{-hw, y, zb}, vec3{hw, y, zb}, gridCol, 1)
			line(vec3{xb, y, -hh}, vec3{xb, y, hh}, gridCol, 1)
		}
		for _, t := range az.ticks {
			z := az.pos(t)
			if az.kind == "category" {
				continue
			}
			line(vec3{-hw, yb, z}, vec3{hw, yb, z}, gridCol, 1)
			line(vec3{xb, -hd, z}, vec3{xb, hd, z}, gridCol, 1)
		}
	}
	// 盒子后面的边
	for _, e := range [][2]vec3{
		{{-hw, -hd, zb}, {hw, -hd, zb}}, {{-hw, hd, zb}, {hw, hd, zb}}, {{-hw, -hd, zb}, {-hw, hd, zb}}, {{hw, -hd, zb}, {hw, hd, zb}},
		{{xb, yb, -hh}, {xb, yb, hh}}, {{xb, -yb, -hh}, {xb, -yb, hh}}, {{-xb, yb, -hh}, {-xb, yb, hh}},
		{{-hw, yb, -zb}, {hw, yb, -zb}}, {{xb, -hd, -zb}, {xb, hd, -zb}},
	} {
		line(e[0], e[1], edgeCol, 1)
	}
	// 刻度标签：x 在前沿、y 在侧沿、z 在前侧的竖边
	size, col, _ := textStyle(getObj(g, "axisLabel", "textStyle"), 12, r.th.Chart.AxisLabel, false)
	cx0, cy0, _ := v.project(vec3{0, 0, 0})
	var placed [][4]float64
	label := func(p vec3, text string, offset float64) {
		x, y, _ := v.project(p)
		dx, dy := x-cx0, y-cy0
		l := math.Hypot(dx, dy)
		if l > 0 {
			x += dx / l * offset
			y += dy / l * offset
		}
		anchor := "middle"
		if dx/math.Max(l, 1) > 0.35 {
			anchor = "start"
		} else if dx/math.Max(l, 1) < -0.35 {
			anchor = "end"
		}
		// 与已放的标签重叠（例如两条轴在角上相遇）时不画
		tw := math.Min(r.textW(text, size), 90)
		th := r.lineH(size)
		bx := x - tw/2
		switch anchor {
		case "start":
			bx = x
		case "end":
			bx = x - tw
		}
		box := [4]float64{bx - 2, y - th/2, tw + 4, th}
		for _, b := range placed {
			if box[0] < b[0]+b[2] && box[0]+box[2] > b[0] && box[1] < b[1]+b[3] && box[1]+box[3] > b[1] {
				return
			}
		}
		placed = append(placed, box)
		r.axes = append(r.axes, &scene.Text{X: x, Y: y, S: text, Size: size, Color: col, Anchor: anchor, Baseline: "middle", MaxW: 90})
	}
	// 轴名称先放（与刻度标签重叠时保留名称）
	names := []string{getStr(ax.def.opt, "", "name"), getStr(ay.def.opt, "", "name"), getStr(az.def.opt, "", "name")}
	if names[0] != "" {
		label(vec3{0, yf * 1.25, zb}, names[0], 26)
	}
	if names[1] != "" {
		label(vec3{xf * 1.25, 0, zb}, names[1], 26)
	}
	if names[2] != "" {
		label(vec3{xb, yf, hh * 1.18}, names[2], 4)
	}
	every := func(n int) int {
		if n > 12 {
			return int(math.Ceil(float64(n) / 10))
		}
		return 1
	}
	for i, t := range ax.ticks {
		if i%every(len(ax.ticks)) == 0 {
			label(vec3{ax.pos(t), yf, zb}, ax.labels[i], 12)
		}
	}
	for i, t := range ay.ticks {
		if i%every(len(ay.ticks)) == 0 {
			label(vec3{xf, ay.pos(t), zb}, ay.labels[i], 12)
		}
	}
	for i, t := range az.ticks {
		if i%every(len(az.ticks)) == 0 {
			label(vec3{xb, yf, az.pos(t)}, az.labels[i], 10)
		}
	}
	// 系列
	light := vec3{0.45, -0.6, 0.66}
	shade := func(col string, n vec3) string {
		d := n.x*light.x + n.y*light.y + n.z*light.z
		f := 0.52 + 0.62*math.Max(d, 0)
		if f >= 1 {
			return scene.Shade(col, math.Min(f-1, 0.3))
		}
		return scene.Shade(col, -(1 - f))
	}
	var faces []glFace
	var dots []glFace
	tips := r.c.trigger != "none"
	order := 0
	for _, s := range series {
		if !r.seriesVisible(s) {
			continue
		}
		base := r.seriesColor(s)
		vm := r.visualFor(s)
		switch s.typ {
		case "bar3D":
			sx, sy := barSize3D(ax, s, 0), barSize3D(ay, s, 1)
			if bs := symbolSizeOf(s.opt["barSize"], -1); bs[0] > 0 {
				sx, sy = bs[0], bs[1]
			}
			z0 := az.pos(math.Max(az.min, math.Min(0, az.max)))
			if az.kind == "log" {
				z0 = -hh
			}
			for i, it := range s.items {
				x, y, z := ax.pos(it.val(0)), ay.pos(it.val(1)), az.pos(it.val(2))
				if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) {
					continue
				}
				col := base
				if c := colorOf(it.style["color"]); c != "" {
					col = c
				} else if vm != nil {
					if c, ok := vm.colorOf(s, it); ok {
						col = c
					}
				}
				var tip *int
				if tips {
					tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: col, Label: glCoord(ax, it.val(0)) + ", " + glCoord(ay, it.val(1)), Value: r.tipVal(s, nil, it.val(2))}}})
				}
				lo, hi := math.Min(z0, z), math.Max(z0, z)
				box := boxFaces(x-sx/2, x+sx/2, y-sy/2, y+sy/2, lo, hi)
				_, dep, _ := v.project(vec3{x, y, (lo + hi) / 2})
				for _, f := range box {
					if !faceVisible(v, f.c, f.n) {
						continue
					}
					var pts [][2]float64
					for _, q := range f.p {
						px, py, _ := v.project(q)
						pts = append(pts, [2]float64{px, py})
					}
					faces = append(faces, glFace{pts: pts, depth: dep, fill: shade(col, f.n), tip: tip, order: order})
				}
				order++
				_ = i
			}
		case "scatter3D":
			sz := symbolSizeOf(s.opt["symbolSize"], 10)
			for _, it := range s.items {
				x, y, z := ax.pos(it.val(0)), ay.pos(it.val(1)), az.pos(it.val(2))
				if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) {
					continue
				}
				col := base
				if c := colorOf(it.style["color"]); c != "" {
					col = c
				} else if vm != nil {
					if c, ok := vm.colorOf(s, it); ok {
						col = c
					}
				}
				size := sz[0]
				if vm != nil {
					if sz2, ok := vm.sizeOf(s, it); ok {
						size = sz2
					}
				}
				px, py, d := v.project(vec3{x, y, z})
				var tip *int
				if tips && len(s.items) <= maxItemTips {
					tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: col, Label: glCoord(ax, it.val(0)) + ", " + glCoord(ay, it.val(1)), Value: r.tipVal(s, nil, it.val(2))}}})
				}
				op := clamp(getNum(s.opt, 0.8, "itemStyle", "opacity"), 0, 1)
				dots = append(dots, glFace{pts: [][2]float64{{px, py}, {size / 2, 0}}, depth: d, fill: scene.Alpha(col, op), tip: tip})
			}
		case "line3D":
			lw := getNum(s.opt, 2, "lineStyle", "width")
			p := scene.P()
			first := true
			for _, it := range s.items {
				x, y, z := ax.pos(it.val(0)), ay.pos(it.val(1)), az.pos(it.val(2))
				if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) {
					first = true
					continue
				}
				px, py, _ := v.project(vec3{x, y, z})
				if first {
					p.M(px, py)
					first = false
				} else {
					p.L(px, py)
				}
			}
			if len(p.D) > 1 {
				r.mid = append(r.mid, &scene.Path{D: p.D, Stroke: base, SW: lw, Join: "round", Cap: "round"})
			}
		case "surface":
			faces = append(faces, r.surfaceFaces(s, v, ax, ay, az, base, vm, shade, tips, &order)...)
		}
	}
	// 从远到近画（同一根柱子的面一起）
	sort.SliceStable(faces, func(i, j int) bool {
		if faces[i].depth != faces[j].depth {
			return faces[i].depth > faces[j].depth
		}
		return faces[i].order < faces[j].order
	})
	for _, f := range faces {
		p := scene.P().Poly(f.pts, true)
		el := &scene.Path{D: p.D, Fill: f.fill, Stroke: f.stroke, SW: f.sw, Join: "round"}
		if f.stroke == "" {
			// 面片之间留一条同色细边，避免抗锯齿露缝
			el.Stroke, el.SW = f.fill, 0.5
		}
		el.Tip = f.tip
		r.mid = append(r.mid, el)
	}
	sort.SliceStable(dots, func(i, j int) bool { return dots[i].depth > dots[j].depth })
	for _, d := range dots {
		c := &scene.Circle{CX: d.pts[0][0], CY: d.pts[0][1], R: d.pts[1][0], Fill: d.fill, Stroke: scene.Alpha(r.th.Bg, 0.6), SW: 0.5}
		c.Tip = d.tip
		r.mid = append(r.mid, c)
	}
}

func glCoord(a *glAxis, v float64) string {
	if a.kind == "category" {
		if i := int(math.Round(v)); i >= 0 && i < len(a.cats) {
			return a.cats[i]
		}
	}
	return fmtValue(numOrNil(v))
}

// barSize3D 柱子在某个方向的宽度：类目轴按每格 60%，数值轴按数据点数估算。
func barSize3D(a *glAxis, s *series, dim int) float64 {
	if a.kind == "category" && len(a.cats) > 0 {
		return a.size / float64(len(a.cats)) * 0.6
	}
	seen := map[float64]bool{}
	for _, it := range s.items {
		seen[it.val(dim)] = true
	}
	n := max(len(seen), 1)
	return a.size / float64(n) * 0.6
}

type face struct {
	p []vec3
	c vec3 // 中心
	n vec3 // 外法线
}

func boxFaces(x0, x1, y0, y1, z0, z1 float64) []face {
	c := func(ps ...vec3) vec3 {
		var s vec3
		for _, p := range ps {
			s.x += p.x
			s.y += p.y
			s.z += p.z
		}
		k := float64(len(ps))
		return vec3{s.x / k, s.y / k, s.z / k}
	}
	mk := func(n vec3, ps ...vec3) face { return face{p: ps, c: c(ps...), n: n} }
	return []face{
		mk(vec3{0, 0, 1}, vec3{x0, y0, z1}, vec3{x1, y0, z1}, vec3{x1, y1, z1}, vec3{x0, y1, z1}),
		mk(vec3{0, 0, -1}, vec3{x0, y0, z0}, vec3{x1, y0, z0}, vec3{x1, y1, z0}, vec3{x0, y1, z0}),
		mk(vec3{0, -1, 0}, vec3{x0, y0, z0}, vec3{x1, y0, z0}, vec3{x1, y0, z1}, vec3{x0, y0, z1}),
		mk(vec3{0, 1, 0}, vec3{x0, y1, z0}, vec3{x1, y1, z0}, vec3{x1, y1, z1}, vec3{x0, y1, z1}),
		mk(vec3{-1, 0, 0}, vec3{x0, y0, z0}, vec3{x0, y1, z0}, vec3{x0, y1, z1}, vec3{x0, y0, z1}),
		mk(vec3{1, 0, 0}, vec3{x1, y0, z0}, vec3{x1, y1, z0}, vec3{x1, y1, z1}, vec3{x1, y0, z1}),
	}
}

// faceVisible 背面剔除：相机在面的外侧才画。
func faceVisible(v *glView, c, n vec3) bool {
	if v.ortho {
		// 正交投影：看视线方向
		_, dy, _ := v.view(vec3{n.x, n.y, n.z})
		return dy < 0
	}
	d := (v.cam.x-c.x)*n.x + (v.cam.y-c.y)*n.y + (v.cam.z-c.z)*n.z
	return d > 0
}

// surfaceFaces 把曲面数据（规则网格上的 [x, y, z]）拆成四边形面片。
func (r *renderer) surfaceFaces(s *series, v *glView, ax, ay, az *glAxis, base string, vm *vmap, shade func(string, vec3) string, tips bool, order *int) []glFace {
	type cell struct {
		p   vec3
		val float64
		it  *item
		ok  bool
	}
	xs := map[float64]bool{}
	ys := map[float64]bool{}
	for _, it := range s.items {
		if !math.IsNaN(it.val(0)) && !math.IsNaN(it.val(1)) {
			xs[it.val(0)] = true
			ys[it.val(1)] = true
		}
	}
	xv := sortedKeys(xs)
	yv := sortedKeys(ys)
	nx, ny := len(xv), len(yv)
	if nx < 2 || ny < 2 {
		return nil
	}
	xi := map[float64]int{}
	for i, x := range xv {
		xi[x] = i
	}
	yi := map[float64]int{}
	for i, y := range yv {
		yi[y] = i
	}
	grid := make([][]cell, nx)
	for i := range grid {
		grid[i] = make([]cell, ny)
	}
	for _, it := range s.items {
		x, y, z := it.val(0), it.val(1), it.val(2)
		if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) {
			continue
		}
		p := vec3{ax.pos(x), ay.pos(y), az.pos(z)}
		if math.IsNaN(p.x) || math.IsNaN(p.y) || math.IsNaN(p.z) {
			continue
		}
		grid[xi[x]][yi[y]] = cell{p: p, val: z, it: it, ok: true}
	}
	// 面片太多时抽稀
	step := 1
	for (nx/step)*(ny/step) > 6000 {
		step++
	}
	wire := getBool(s.opt, true, "wireframe", "show")
	wcol := colorOf(get(s.opt, "wireframe", "lineStyle", "color"))
	if wcol == "" {
		wcol = "#00000040"
		if r.th.Dark {
			wcol = "#ffffff30"
		}
	}
	ww := getNum(s.opt, 0.6, "wireframe", "lineStyle", "width")
	var out []glFace
	cnt := 0
	for i := 0; i+step < nx; i += step {
		for j := 0; j+step < ny; j += step {
			a, b, c, d := grid[i][j], grid[i+step][j], grid[i+step][j+step], grid[i][j+step]
			if !a.ok || !b.ok || !c.ok || !d.ok {
				continue
			}
			ps := []vec3{a.p, b.p, c.p, d.p}
			// 法线：两条对角线叉乘，朝上
			u := vec3{c.p.x - a.p.x, c.p.y - a.p.y, c.p.z - a.p.z}
			w := vec3{d.p.x - b.p.x, d.p.y - b.p.y, d.p.z - b.p.z}
			n := vec3{u.y*w.z - u.z*w.y, u.z*w.x - u.x*w.z, u.x*w.y - u.y*w.x}
			l := math.Sqrt(n.x*n.x + n.y*n.y + n.z*n.z)
			if l > 0 {
				n = vec3{n.x / l, n.y / l, n.z / l}
			}
			if n.z < 0 {
				n = vec3{-n.x, -n.y, -n.z}
			}
			// 从下面看时法线朝相机
			cen := vec3{(a.p.x + c.p.x) / 2, (a.p.y + c.p.y) / 2, (a.p.z + b.p.z + c.p.z + d.p.z) / 4}
			if (v.cam.x-cen.x)*n.x+(v.cam.y-cen.y)*n.y+(v.cam.z-cen.z)*n.z < 0 {
				n = vec3{-n.x, -n.y, -n.z}
			}
			avg := (a.val + b.val + c.val + d.val) / 4
			col := base
			if vm != nil {
				probe := &item{vals: []float64{math.NaN(), math.NaN(), avg}, raw: []any{nil, nil, avg}}
				if cc, ok := vm.colorOf(s, probe); ok {
					col = cc
				}
				col = shadeSoft(col, n, shade)
			} else {
				col = shade(col, n)
			}
			var pts [][2]float64
			for _, q := range ps {
				px, py, _ := v.project(q)
				pts = append(pts, [2]float64{px, py})
			}
			_, _, dep := v.project(cen)
			f := glFace{pts: pts, depth: dep, fill: col, order: *order}
			if wire {
				f.stroke, f.sw = wcol, ww
			}
			if tips && cnt < 2500 {
				f.tip = r.sc.AddTip(scene.Tip{Title: s.name, Rows: []scene.TipRow{{Color: col, Label: glCoord(ax, xv[i]) + ", " + glCoord(ay, yv[j]), Value: r.tipVal(s, nil, a.val)}}})
			}
			cnt++
			out = append(out, f)
		}
	}
	*order++
	return out
}

// shadeSoft 映射色上只叠加一半的明暗，保证颜色仍能读出数值。
func shadeSoft(col string, n vec3, shade func(string, vec3) string) string {
	return scene.Mix(col, shade(col, n), 0.5)
}

func sortedKeys(m map[float64]bool) []float64 {
	out := make([]float64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Float64s(out)
	return out
}
