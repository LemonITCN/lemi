package chart

import (
	"math"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// axis 是一次渲染中的直角坐标轴（范围、刻度、像素映射、标签布局）。
type axis struct {
	def     *axisDef
	o       obj
	kind    string
	horiz   bool   // x 轴
	pos     string // bottom | top | left | right
	inverse bool
	show    bool

	// 数据范围
	dmin, dmax float64
	has        bool
	fixMin     bool
	fixMax     bool
	scale      bool
	logBase    float64

	// 刻度结果
	min, max  float64
	ticks     []float64
	labels    []string
	tticks    []timeTick
	timeLv    int
	prec      int
	unitScale float64 // lemi_format 的统一单位：刻度值 / unitScale 后显示
	unit      string
	unitPrec  int // 统一单位下刻度间隔的小数位（标签按它保留小数）
	cats      []string
	c0, c1    int // 类目可见范围 [c0, c1)
	boundary  bool
	zoomed    bool // dataZoom 限定了数值范围
	zoomMin   float64
	zoomMax   float64
	zoomStart float64 // dataZoom 百分比（-1 = 没有）
	zoomEnd   float64

	// 像素
	a0, a1   float64 // 最小值与最大值的像素位置
	line     float64 // 轴线位置（x 轴为 y 坐标，y 轴为 x 坐标）
	edge     float64 // 标签所在的边（绘图区边缘 + offset）
	offset   float64
	moved    bool // 轴线因 onZero 移到了 0 处
	interval int  // 类目标签每隔几个显示一个
	rotate   float64
	maxLabel float64 // 标签最大宽度（超出省略）
	outward  float64 // 标签（含边距）向外占的尺寸
	lsize    float64
	lcolor   string
	lshow    bool
	margin   float64
	inside   bool
}

func (a *axis) span() float64 { return a.a1 - a.a0 }

func (a *axis) ncat() int { return a.c1 - a.c0 }

// px 把轴上的值换成像素坐标。
func (a *axis) px(v float64) float64 {
	if math.IsNaN(v) {
		return math.NaN()
	}
	switch a.kind {
	case "category":
		n := a.ncat()
		if n <= 0 {
			return (a.a0 + a.a1) / 2
		}
		if a.boundary {
			return a.a0 + (v-float64(a.c0)+0.5)*a.span()/float64(n)
		}
		if n == 1 {
			return (a.a0 + a.a1) / 2
		}
		return a.a0 + (v-float64(a.c0))*a.span()/float64(n-1)
	case "log":
		if v <= 0 {
			return math.NaN()
		}
		lmin, lmax := math.Log(a.min)/math.Log(a.logBase), math.Log(a.max)/math.Log(a.logBase)
		if lmax == lmin {
			return a.a0
		}
		return a.a0 + (math.Log(v)/math.Log(a.logBase)-lmin)/(lmax-lmin)*a.span()
	}
	if a.max == a.min {
		return a.a0
	}
	return a.a0 + (v-a.min)/(a.max-a.min)*a.span()
}

// band 返回类目轴每个类目占的像素宽度（非类目轴返回 0）。
func (a *axis) band() float64 {
	if a.kind != "category" {
		return 0
	}
	n := a.ncat()
	if n <= 0 {
		return math.Abs(a.span())
	}
	if !a.boundary && n > 1 {
		return math.Abs(a.span()) / float64(n-1)
	}
	return math.Abs(a.span()) / float64(n)
}

// inView 判断类目序号是否在可见范围内。
func (a *axis) inView(v float64) bool {
	if math.IsNaN(v) {
		return false
	}
	if a.kind == "category" {
		i := int(math.Round(v))
		return i >= a.c0 && i < a.c1
	}
	if a.zoomed {
		return v >= a.zoomMin && v <= a.zoomMax
	}
	return true
}

// baseValue 返回数值轴上柱子、面积的起点（0 或对数轴的最小值）。
func (a *axis) baseValue() float64 {
	if a.kind == "log" {
		return a.min
	}
	if a.min > 0 {
		return a.min
	}
	if a.max < 0 {
		return a.max
	}
	return 0
}

// cart 是一次直角坐标系的渲染上下文。
type cart struct {
	r      *renderer
	xs, ys []*axis
	series []*series
	plot   [4]float64 // x, y, w, h
	stacks map[int][]span
	vert   map[int]bool // 系列是否竖直（基轴为 x）

	mlLabels []markLabel  // 标记线的标签（标记点画完后再放）
	pinBoxes [][4]float64 // 标记点气球的外框 x0, y0, x1, y1
}

type span struct{ lo, hi float64 }

func (c *cart) xa(s *series) *axis { return c.xs[s.xi] }
func (c *cart) ya(s *series) *axis { return c.ys[s.yi] }

// baseAxis 返回系列的基轴（类目轴）与值轴；baseY 为真表示横向（基轴为 y）。
func (c *cart) axesOf(s *series) (base, val *axis, baseY bool) {
	xa, ya := c.xa(s), c.ya(s)
	if ya.kind == "category" && xa.kind != "category" {
		return ya, xa, true
	}
	return xa, ya, false
}

func (r *renderer) drawCartesian(all []*series) {
	c := &cart{r: r, stacks: map[int][]span{}, vert: map[int]bool{}}
	for i, d := range r.c.xAxes {
		c.xs = append(c.xs, newAxis(d, true, i))
	}
	for i, d := range r.c.yAxes {
		c.ys = append(c.ys, newAxis(d, false, i))
	}
	fixSides(c.xs, "bottom", "top")
	fixSides(c.ys, "left", "right")
	for _, s := range all {
		if r.seriesVisible(s) {
			c.series = append(c.series, s)
		}
	}
	if len(c.series) > 0 {
		r.drawn = true
	}
	c.applyZoom()
	c.computeStacks()
	c.computeExtents()
	c.layout()
	c.drawGridBack()
	c.drawSeries()
	c.drawAxes()
	c.drawMarks()
	c.drawAxisTips()
}

func newAxis(d *axisDef, horiz bool, idx int) *axis {
	o := d.opt
	a := &axis{def: d, o: o, kind: d.kind, horiz: horiz, show: getBool(o, true, "show"), inverse: getBool(o, false, "inverse"),
		zoomStart: -1, zoomEnd: -1, logBase: getNum(o, 10, "logBase")}
	if a.logBase <= 1 {
		a.logBase = 10
	}
	a.pos = getStr(o, "", "position")
	a.offset = getNum(o, 0, "offset")
	a.cats = d.cats
	a.c0, a.c1 = 0, len(d.cats)
	a.boundary = true
	if b, ok := o["boundaryGap"].(bool); ok && a.kind == "category" {
		a.boundary = b
	}
	a.scale = getBool(o, false, "scale")
	a.lshow = getBool(o, true, "axisLabel", "show")
	a.inside = getBool(o, false, "axisLabel", "inside")
	a.margin = getNum(o, 8, "axisLabel", "margin")
	a.rotate = getNum(o, 0, "axisLabel", "rotate")
	return a
}

// fixSides 给没写 position 的轴分配位置：第一根在默认边，其余在第一根的对边。
func fixSides(list []*axis, first, second string) {
	for i, a := range list {
		if a.pos != first && a.pos != second {
			a.pos = ""
		}
		if a.pos != "" {
			continue
		}
		switch {
		case i == 0:
			a.pos = first
		case list[0].pos == first:
			a.pos = second
		default:
			a.pos = first
		}
	}
}

// applyZoom 读取 dataZoom 的初始范围（不画拖条）。
func (c *cart) applyZoom() {
	for _, z := range asList(c.r.c.opt["dataZoom"]) {
		zo := asObj(z)
		if zo == nil || getBool(zo, true, "show") == false && getStr(zo, "", "type") == "slider" && !has(zo, "start") && !has(zo, "end") {
			continue
		}
		var targets []*axis
		pick := func(key string, list []*axis) bool {
			v, ok := zo[key]
			if !ok || v == nil {
				return false
			}
			for _, e := range asListAny(v) {
				if f, ok := toNum(e); ok {
					if i := int(f); i >= 0 && i < len(list) {
						targets = append(targets, list[i])
					}
				}
			}
			return true
		}
		hx := pick("xAxisIndex", c.xs)
		hy := pick("yAxisIndex", c.ys)
		if !hx && !hy {
			if getStr(zo, "horizontal", "orient") == "vertical" {
				if len(c.ys) > 0 {
					targets = append(targets, c.ys[0])
				}
			} else if len(c.xs) > 0 {
				targets = append(targets, c.xs[0])
			}
		}
		start, end := getNum(zo, 0, "start"), getNum(zo, 100, "end")
		start, end = clamp(start, 0, 100), clamp(end, 0, 100)
		if start > end {
			start, end = end, start
		}
		for _, a := range targets {
			if a.kind == "category" {
				n := len(a.cats)
				c0 := int(math.Floor(float64(n) * start / 100))
				c1 := int(math.Ceil(float64(n) * end / 100))
				if v, ok := zo["startValue"]; ok && v != nil {
					if f := a.def.resolve(v); !math.IsNaN(f) {
						c0 = int(f)
					}
				}
				if v, ok := zo["endValue"]; ok && v != nil {
					if f := a.def.resolve(v); !math.IsNaN(f) {
						c1 = int(f) + 1
					}
				}
				c0 = max(0, min(c0, n))
				c1 = max(c0, min(c1, n))
				if c1 == c0 && c0 < n {
					c1 = c0 + 1
				}
				a.c0, a.c1 = c0, c1
				continue
			}
			a.zoomStart, a.zoomEnd = start, end
			if v, ok := zo["startValue"]; ok && v != nil {
				if f := a.def.resolve(v); !math.IsNaN(f) {
					a.zoomed, a.zoomMin = true, f
					a.zoomMax = math.Inf(1)
				}
			}
			if v, ok := zo["endValue"]; ok && v != nil {
				if f := a.def.resolve(v); !math.IsNaN(f) {
					if !a.zoomed {
						a.zoomMin = math.Inf(-1)
					}
					a.zoomed, a.zoomMax = true, f
				}
			}
		}
	}
}

// computeStacks 计算堆叠（同号堆叠：正负值分别累加）。
func (c *cart) computeStacks() {
	type key struct {
		base  *axis
		val   *axis
		stack string
		at    float64
		neg   bool
	}
	sums := map[key]float64{}
	for _, s := range c.series {
		base, val, baseY := c.axesOf(s)
		c.vert[s.idx] = !baseY
		if s.typ != "bar" && s.typ != "line" {
			continue
		}
		spans := make([]span, len(s.items))
		for i, it := range s.items {
			bv, vv := it.val(0), it.val(1)
			if baseY {
				bv, vv = it.val(1), it.val(0)
			}
			if math.IsNaN(vv) || math.IsNaN(bv) {
				spans[i] = span{math.NaN(), math.NaN()}
				continue
			}
			if s.stack == "" {
				spans[i] = span{0, vv}
				continue
			}
			k := key{base, val, s.stack, bv, vv < 0}
			lo := sums[k]
			sums[k] = lo + vv
			spans[i] = span{lo, lo + vv}
		}
		c.stacks[s.idx] = spans
	}
}

// computeExtents 统计各数值轴的数据范围。
func (c *cart) computeExtents() {
	add := func(a *axis, v float64) {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return
		}
		if a.kind == "log" && v <= 0 {
			return
		}
		if !a.has {
			a.dmin, a.dmax, a.has = v, v, true
			return
		}
		a.dmin, a.dmax = math.Min(a.dmin, v), math.Max(a.dmax, v)
	}
	for _, s := range c.series {
		xa, ya := c.xa(s), c.ya(s)
		base, val, baseY := c.axesOf(s)
		for i, it := range s.items {
			switch s.typ {
			case "bar", "line":
				bv := it.val(0)
				if baseY {
					bv = it.val(1)
				}
				if !base.inView(bv) {
					continue
				}
				// 时间轴、数值轴的范围包含空值点的时刻（监控曲线只有一个有效取样点时，轴仍按整段时间展开）
				if base.kind != "category" {
					add(base, bv)
				}
				sp := c.stacks[s.idx][i]
				if math.IsNaN(sp.hi) {
					continue
				}
				add(val, sp.hi)
				if s.stack != "" || s.typ == "bar" {
					if s.typ == "bar" && val.kind != "log" {
						add(val, sp.lo)
					} else if s.stack != "" {
						add(val, sp.lo)
					}
				}
			case "scatter":
				x, y := it.val(0), it.val(1)
				if !xa.inView(x) || !ya.inView(y) {
					continue
				}
				if xa.kind != "category" {
					add(xa, x)
				}
				if ya.kind != "category" {
					add(ya, y)
				}
			case "heatmap":
				if xa.kind != "category" {
					add(xa, it.val(0))
				}
				if ya.kind != "category" {
					add(ya, it.val(1))
				}
			case "boxplot", "candlestick":
				if !base.inView(it.val(0)) {
					continue
				}
				for _, v := range it.vals[1:] {
					add(val, v)
				}
			}
		}
		_ = baseY
	}
	for _, a := range append(append([]*axis{}, c.xs...), c.ys...) {
		c.finishExtent(a)
	}
}

func (c *cart) finishExtent(a *axis) {
	if a.kind == "category" {
		return
	}
	dmin, dmax := a.dmin, a.dmax
	if !a.has {
		dmin, dmax = 0, 1
		if a.kind == "log" {
			dmin, dmax = 1, 10
		}
		if a.kind == "time" {
			dmin, dmax = 0, msDay
		}
	}
	// zoom 百分比在数据范围上截取
	if a.zoomStart >= 0 && !a.zoomed && (a.zoomStart > 0 || a.zoomEnd < 100) {
		sp := dmax - dmin
		a.zoomed, a.zoomMin, a.zoomMax = true, dmin+sp*a.zoomStart/100, dmin+sp*a.zoomEnd/100
	}
	if a.zoomed {
		if !math.IsInf(a.zoomMin, 0) {
			dmin = a.zoomMin
			a.fixMin = true
		}
		if !math.IsInf(a.zoomMax, 0) {
			dmax = a.zoomMax
			a.fixMax = true
		}
	}
	if v, ok := c.boundValue(a, "min", dmin, dmax); ok {
		dmin, a.fixMin = v, true
	}
	if v, ok := c.boundValue(a, "max", dmin, dmax); ok {
		dmax, a.fixMax = v, true
	}
	if a.kind == "value" && !a.scale {
		if dmin > 0 && !a.fixMin {
			dmin = 0
		}
		if dmax < 0 && !a.fixMax {
			dmax = 0
		}
	}
	a.dmin, a.dmax = dmin, dmax
}

// boundValue 解析轴的 min / max：数值、'dataMin'、'dataMax'（函数无法出现在 JSON 里）。
func (c *cart) boundValue(a *axis, key string, dmin, dmax float64) (float64, bool) {
	v, ok := a.o[key]
	if !ok || v == nil {
		return 0, false
	}
	if s, ok := v.(string); ok {
		switch s {
		case "dataMin":
			return dmin, true
		case "dataMax":
			return dmax, true
		}
		if a.kind == "time" {
			if f, ok := parseTime(s); ok {
				return f, true
			}
			return 0, false
		}
	}
	if f, ok := toNum(v); ok {
		return f, true
	}
	return 0, false
}

// computeTicks 按当前像素长度算刻度与标签。
func (c *cart) computeTicks(a *axis) {
	length := math.Abs(a.span())
	if length <= 0 {
		length = 300
	}
	split := int(getNum(a.o, 5, "splitNumber"))
	if split <= 0 || split > 50 {
		split = 5
	}
	a.labels = nil
	a.ticks = nil
	switch a.kind {
	case "category":
		for i := a.c0; i < a.c1; i++ {
			a.labels = append(a.labels, c.fmtAxisLabel(a, float64(i), i))
		}
		return
	case "log":
		ts := logTicks(a.dmin, a.dmax, a.logBase, split)
		a.min, a.max, a.ticks = ts.min, ts.max, ts.vals
		if a.fixMin && a.dmin > 0 {
			a.min = a.dmin
		}
		if a.fixMax && a.dmax > 0 {
			a.max = a.dmax
		}
		var keep []float64
		for _, t := range a.ticks {
			if t >= a.min*(1-1e-9) && t <= a.max*(1+1e-9) {
				keep = append(keep, t)
			}
		}
		a.ticks = keep
	case "time":
		a.min, a.max = a.dmin, a.dmax
		if a.min == a.max {
			half := singleTimeHalfSpan(a.min)
			a.min -= half
			a.max += half
		}
		// 刻度数按标签宽度估算（横轴约 90 像素一个，竖轴约 45 像素一个）
		per := 90.0
		if !a.horiz {
			per = 45
		}
		target := int(clamp(math.Floor(length/per), 2, 12))
		a.tticks, a.timeLv = timeTicks(a.min, a.max, target)
		for _, t := range a.tticks {
			a.ticks = append(a.ticks, t.v)
		}
	default:
		minIv := getNum(a.o, 0, "minInterval")
		maxIv := getNum(a.o, 0, "maxInterval")
		if iv := getNum(a.o, 0, "interval"); iv > 0 {
			minIv, maxIv = iv, iv
		}
		// lemi_format：整根轴用同一个单位（按最大绝对值选），刻度在该单位下取整齐数（0.5 GB、1 GB 而不是 477 MB、954 MB）
		a.unitScale, a.unit = 1, ""
		if a.def != nil && a.def.nf.set() {
			a.unitScale, a.unit = a.def.nf.axisUnit(math.Max(math.Abs(a.dmin), math.Abs(a.dmax)))
		}
		sc := a.unitScale
		ticksFor := func(split int) tickSet {
			ts := valueTicks(a.dmin/sc, a.dmax/sc, split, a.fixMin, a.fixMax, minIv/sc, maxIv/sc)
			if sc != 1 {
				ts.min, ts.max = ts.min*sc, ts.max*sc
				vals := make([]float64, len(ts.vals))
				for i, v := range ts.vals {
					vals[i] = v * sc
				}
				ts.vals = vals
			}
			return ts
		}
		ts := ticksFor(split)
		ivPrec := func(ts tickSet) int { return precisionOf(roundTo(ts.interval, 10)) }
		// 轴太短、标签挤在一起时减少分段（用户写了 splitNumber / interval 时照办）
		if !has(a.o, "splitNumber") && minIv == 0 && maxIv == 0 {
			lsize := getNum(getObj(a.o, "axisLabel"), 12, "fontSize")
			for split > 1 && len(ts.vals) > 2 {
				need := c.r.lineH(lsize) + 6
				if a.horiz {
					w := 0.0
					probe := &axis{kind: a.kind, o: a.o, prec: ts.prec, def: a.def, unitScale: a.unitScale, unit: a.unit, unitPrec: ivPrec(ts)}
					for _, v := range ts.vals {
						w = math.Max(w, c.r.textW(c.fmtAxisLabel(probe, v, 0), lsize))
					}
					need = w + 12
				}
				if length/float64(len(ts.vals)-1) >= need {
					break
				}
				split--
				ts = ticksFor(split)
			}
		}
		a.min, a.max, a.ticks, a.prec = ts.min, ts.max, ts.vals, ts.prec
		a.unitPrec = ivPrec(ts)
	}
	for i, t := range a.ticks {
		a.labels = append(a.labels, c.fmtAxisLabel(a, t, i))
	}
}

// fmtAxisLabel 格式化刻度标签：axisLabel.formatter 支持字符串模板（{value}、时间占位符）与时间轴的分级对象。
func (c *cart) fmtAxisLabel(a *axis, v float64, i int) string {
	f := get(a.o, "axisLabel", "formatter")
	var base string
	switch a.kind {
	case "category":
		if int(v) >= 0 && int(v) < len(a.cats) {
			base = a.cats[int(v)]
		}
	case "time":
		b := false
		for _, t := range a.tticks {
			if t.v == v {
				b = t.boundary
				break
			}
		}
		if fo := asObj(f); fo != nil {
			key := map[int]string{lvYear: "year", lvMonth: "month", lvDay: "day", lvHour: "hour", lvMinute: "minute", lvSecond: "second", lvMilli: "millisecond"}[a.timeLv]
			if tpl, ok := fo[key].(string); ok {
				return fmtTimeTpl(tpl, v)
			}
		}
		if tpl, ok := f.(string); ok {
			if strings.Contains(tpl, "{value}") {
				return strings.ReplaceAll(tpl, "{value}", fmtTimeLevel(v, a.timeLv, b))
			}
			return fmtTimeTpl(tpl, v)
		}
		return fmtTimeLevel(v, a.timeLv, b)
	case "log":
		base = fmtNum(v)
		if a.def != nil && a.def.nf.set() {
			base = a.def.nf.one(v)
		}
	default:
		base = fmtNum(roundTo(v, a.prec))
		if a.def != nil && a.def.nf.set() {
			base = a.def.nf.axisLabel(v, a.unitScale, a.unit, a.unitPrec)
		}
	}
	if tpl, ok := f.(string); ok {
		if strings.Contains(tpl, "{value}") {
			return strings.ReplaceAll(tpl, "{value}", base)
		}
		return applyTpl(tpl, tplCtx{value: base, b: base, c: base})
	}
	return base
}

// ---------- 布局 ----------

func (c *cart) layout() {
	r := c.r
	g := asObj(asList(r.c.opt["grid"]))
	if gl := asList(r.c.opt["grid"]); len(gl) > 0 {
		g = asObj(gl[0])
	}
	if g == nil {
		g = obj{}
	}
	W, H := r.w, r.h
	contain := getBool(g, false, "containLabel")
	// 外框：默认与 ECharts 相同（左右 10%，上下 60）；画布矮于 300 时上下边距按比例缩小
	defV := 60.0
	gap := 12.0
	if H < 300 {
		defV = math.Max(24, H*0.15)
		gap = 8
	}
	left := length(g["left"], W, W*0.1)
	right := length(g["right"], W, W*0.1)
	top := length(g["top"], H, defV)
	bottom := length(g["bottom"], H, defV)
	if s, ok := g["left"].(string); ok && (s == "center" || s == "auto") {
		left = W * 0.1
	}
	if s, ok := g["top"].(string); ok && (s == "middle" || s == "auto") {
		top = defV
	}
	if _, ok := g["top"]; !ok {
		top = defV
		if r.usedTop == 0 {
			top = math.Min(36, defV)
		}
		top = math.Max(top, r.usedTop+gap)
	}
	if _, ok := g["bottom"]; !ok {
		bottom = math.Max(bottom, r.usedBottom+gap)
	}
	if _, ok := g["left"]; !ok {
		left = math.Max(left, r.usedLeft+12)
	}
	if _, ok := g["right"]; !ok {
		right = math.Max(right, r.usedRight+12)
	}
	if w, ok := g["width"]; ok {
		if wv := length(w, W, -1); wv > 0 {
			if _, hasL := g["left"]; hasL || !has(g, "right") {
				right = W - left - wv
			} else {
				left = W - right - wv
			}
		}
	}
	if h, ok := g["height"]; ok {
		if hv := length(h, H, -1); hv > 0 {
			if _, hasT := g["top"]; hasT || !has(g, "bottom") {
				bottom = H - top - hv
			} else {
				top = H - bottom - hv
			}
		}
	}
	outer := [4]float64{left, top, W - right, H - bottom}
	if outer[2]-outer[0] < 40 {
		outer[0], outer[2] = W*0.1, W*0.9
	}
	if outer[3]-outer[1] < 40 {
		outer[1], outer[3] = H*0.15, H*0.85
	}
	// 标记线末端的标签在绘图区外侧：留出位置，免得被画布边缘裁掉
	mlRight, mlTop := c.markLineRoom()
	// 两遍：先按外框估标签，再按实际绘图区重算（类目标签的间隔与旋转、时间刻度数都与长度有关）
	plot := outer
	for pass := 0; pass < 3; pass++ {
		c.setPixels(plot)
		need := c.measureAxes()
		np := outer
		if contain {
			np[0] += need[0]
			np[1] += need[1]
			np[2] -= need[2]
			np[3] -= need[3]
		} else {
			// 标签、轴名称要落在画布内，且不压住标题与图例
			np[0] = math.Max(np[0], need[0]+r.usedLeft+4)
			np[1] = math.Max(np[1], need[1]+r.usedTop+4)
			np[2] = math.Min(np[2], W-need[2]-r.usedRight-4)
			np[3] = math.Min(np[3], H-need[3]-r.usedBottom-4)
		}
		if mlRight > 0 {
			np[2] = math.Min(np[2], W-r.usedRight-mlRight-2)
		}
		if mlTop > 0 {
			np[1] = math.Max(np[1], r.usedTop+mlTop+2)
		}
		if np[2]-np[0] < 30 {
			mid := (outer[0] + outer[2]) / 2
			np[0], np[2] = mid-15, mid+15
		}
		if np[3]-np[1] < 30 {
			mid := (outer[1] + outer[3]) / 2
			np[1], np[3] = mid-15, mid+15
		}
		if np == plot && pass > 0 {
			break
		}
		plot = np
	}
	c.setPixels(plot)
	c.measureAxes()
	c.plot = [4]float64{plot[0], plot[1], plot[2] - plot[0], plot[3] - plot[1]}
}

// setPixels 按绘图区设置各轴的像素范围并算刻度。
func (c *cart) setPixels(p [4]float64) {
	for _, a := range c.xs {
		a.a0, a.a1 = p[0], p[2]
		if a.inverse {
			a.a0, a.a1 = a.a1, a.a0
		}
		if a.pos == "top" {
			a.edge = p[1] - a.offset
		} else {
			a.edge = p[3] + a.offset
		}
		a.line = a.edge
		c.computeTicks(a)
	}
	for _, a := range c.ys {
		a.a0, a.a1 = p[3], p[1]
		if a.inverse {
			a.a0, a.a1 = a.a1, a.a0
		}
		if a.pos == "right" {
			a.edge = p[2] + a.offset
		} else {
			a.edge = p[0] - a.offset
		}
		a.line = a.edge
		c.computeTicks(a)
	}
	// onZero：类目轴（或数值轴）的轴线放到另一根数值轴的 0 处
	for _, list := range [][]*axis{c.xs, c.ys} {
		for _, a := range list {
			a.moved = false
			if !getBool(a.o, true, "axisLine", "onZero") || a.offset != 0 {
				continue
			}
			var other *axis
			if a.horiz && len(c.ys) > 0 {
				other = c.ys[0]
			} else if !a.horiz && len(c.xs) > 0 {
				other = c.xs[0]
			}
			if other == nil || other.kind != "value" || !(other.min < 0 && other.max > 0) {
				continue
			}
			a.line = other.px(0)
			a.moved = true
		}
	}
}

// measureAxes 决定标签的间隔、旋转与截断，返回四边需要的空间（左、上、右、下，从画布边缘算起）。
func (c *cart) measureAxes() [4]float64 {
	r := c.r
	var need [4]float64
	for _, a := range append(append([]*axis{}, c.xs...), c.ys...) {
		a.lsize, a.lcolor, _ = textStyle(getObj(a.o, "axisLabel"), 12, r.th.Chart.AxisLabel, false)
		a.outward = 0
		if !a.show {
			continue
		}
		if a.lshow && !a.inside {
			if a.horiz {
				a.outward = c.layoutXLabels(a)
			} else {
				a.outward = c.layoutYLabels(a)
			}
		}
		ext := a.outward
		// 轴名称
		name := getStr(a.o, "", "name")
		loc := getStr(a.o, "end", "nameLocation")
		gap := getNum(a.o, 15, "nameGap")
		nsize, _, _ := textStyle(getObj(a.o, "nameTextStyle"), 12, "", false)
		if name != "" {
			nw, nh := r.textW(name, nsize), r.m.TextHeight(name, nsize)
			switch {
			case a.horiz && (loc == "middle" || loc == "center"):
				ext = math.Max(ext, gap+nh+a.outward)
			case a.horiz && loc != "start":
				// 名称在轴的右端外侧
				need[2] = math.Max(need[2], gap+nw)
			case a.horiz:
				need[0] = math.Max(need[0], gap+nw)
			case loc == "middle" || loc == "center":
				ext = math.Max(ext, gap+nh+a.outward)
			case loc == "start":
				if a.pos == "right" {
					need[3] = math.Max(need[3], gap+nh)
				} else {
					need[3] = math.Max(need[3], gap+nh)
				}
			default:
				need[1] = math.Max(need[1], gap+nh)
				_ = nw
			}
		}
		switch a.pos {
		case "bottom":
			need[3] = math.Max(need[3], ext+a.offset)
		case "top":
			need[1] = math.Max(need[1], ext+a.offset)
		case "left":
			need[0] = math.Max(need[0], ext+a.offset)
		case "right":
			need[2] = math.Max(need[2], ext+a.offset)
		}
		// 横轴首尾标签居中对齐时会伸出绘图区
		if a.horiz && a.lshow && len(a.labels) > 0 && a.rotate == 0 && a.kind != "category" {
			fw := r.textW(a.labels[0], a.lsize) / 2
			lw := r.textW(a.labels[len(a.labels)-1], a.lsize) / 2
			need[0] = math.Max(need[0], fw)
			need[2] = math.Max(need[2], lw)
		}
		if !a.horiz && a.lshow && a.kind != "category" {
			need[1] = math.Max(need[1], r.lineH(a.lsize)/2)
		}
	}
	return need
}

// layoutXLabels 横轴标签：先试全部水平显示；放不下时，类目不多就旋转 45°，否则隔几个显示一个；过长的省略。
func (c *cart) layoutXLabels(a *axis) float64 {
	r := c.r
	lh := r.lineH(a.lsize)
	n := len(a.labels)
	a.interval = 1
	if n == 0 {
		return a.margin + lh
	}
	maxW := 0.0
	for _, l := range a.labels {
		maxW = math.Max(maxW, r.textW(firstLine(l), a.lsize))
	}
	slot := math.Abs(a.span()) / float64(max(n, 1))
	if a.kind == "category" {
		slot = a.band()
	} else if n > 1 {
		slot = math.Abs(a.px(a.ticks[1]) - a.px(a.ticks[0]))
	}
	userRotate := has(a.o, "axisLabel", "rotate")
	if iv, ok := toNum(get(a.o, "axisLabel", "interval")); ok && iv >= 0 {
		a.interval = int(iv) + 1
	}
	rot := getNum(a.o, 0, "axisLabel", "rotate") // 每一遍布局都从用户的设置开始，不沿用上一遍的自动旋转
	a.maxLabel = 0
	if a.kind == "category" {
		if rot == 0 && !userRotate {
			if !has(a.o, "axisLabel", "interval") {
				gap := 6.0
				if maxW+gap > slot {
					// 先试旋转：类目不多、旋转后能全部放下
					foot := lh / math.Sin(math.Pi/4)
					if n <= 12 && foot+2 <= slot {
						rot = 45
					} else {
						k := int(math.Ceil((math.Min(maxW, 160) + gap) / math.Max(slot, 1)))
						a.interval = max(1, k)
					}
				}
			}
		}
		if rot == 0 {
			a.maxLabel = math.Max(slot*float64(a.interval)-6, 24)
			if a.interval > 1 {
				a.maxLabel = math.Min(a.maxLabel, 160)
			}
		} else {
			a.maxLabel = math.Min(140, r.h*0.3)
		}
	} else if rot == 0 && n > 1 {
		// 数值、时间轴：标签相互挤时隔一个显示
		gap := 8.0
		if maxW+gap > slot {
			a.interval = int(math.Ceil((maxW + gap) / math.Max(slot, 1)))
		}
	}
	a.rotate = rot
	if rot == 0 {
		lines := 1
		for _, l := range a.labels {
			lines = max(lines, len(scene.Lines(l)))
		}
		return a.margin + lh*float64(lines)
	}
	ang := math.Abs(rot) * math.Pi / 180
	w := math.Min(maxW, a.maxLabel)
	return a.margin + w*math.Sin(ang) + lh*math.Cos(ang)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// layoutYLabels 竖轴标签：右对齐在轴左侧；类目太密时隔几个显示一个；过长省略。
func (c *cart) layoutYLabels(a *axis) float64 {
	r := c.r
	lh := r.lineH(a.lsize)
	a.interval = 1
	maxW := 0.0
	for _, l := range a.labels {
		maxW = math.Max(maxW, r.textW(firstLine(l), a.lsize))
	}
	if iv, ok := toNum(get(a.o, "axisLabel", "interval")); ok && iv >= 0 {
		a.interval = int(iv) + 1
	} else if a.kind == "category" {
		slot := a.band()
		if lh+2 > slot && slot > 0 {
			a.interval = int(math.Ceil((lh + 2) / slot))
		}
	}
	limit := math.Max(60, r.w*0.28)
	a.maxLabel = limit
	if maxW > limit {
		maxW = limit
	}
	if a.rotate != 0 {
		ang := math.Abs(a.rotate) * math.Pi / 180
		return a.margin + maxW*math.Cos(ang) + lh*math.Sin(ang)
	}
	return a.margin + maxW
}

// ---------- 绘制坐标轴 ----------

func (c *cart) drawGridBack() {
	r := c.r
	g := asObj(r.c.opt["grid"])
	if gl := asList(r.c.opt["grid"]); len(gl) > 0 {
		g = asObj(gl[0])
	}
	if g != nil && getBool(g, false, "show") {
		bg := colorOf(g["backgroundColor"])
		bc := colorOf(g["borderColor"])
		if bc == "" {
			bc = r.th.Chart.SplitLine
		}
		r.back = append(r.back, &scene.Rect{X: c.plot[0], Y: c.plot[1], W: c.plot[2], H: c.plot[3], Fill: bg, Stroke: bc, SW: getNum(g, 1, "borderWidth")})
	}
	for _, list := range [][]*axis{c.xs, c.ys} {
		for i, a := range list {
			c.drawSplit(a, i)
		}
	}
}

// splitPositions 返回分隔线的像素位置。
func (c *cart) splitPositions(a *axis) []float64 {
	var out []float64
	if a.kind == "category" {
		n := a.ncat()
		if a.boundary {
			for i := 0; i <= n; i++ {
				out = append(out, a.a0+float64(i)*a.span()/float64(max(n, 1)))
			}
		} else {
			for i := a.c0; i < a.c1; i++ {
				out = append(out, a.px(float64(i)))
			}
		}
		return out
	}
	for _, t := range a.ticks {
		if p := a.px(t); !math.IsNaN(p) {
			out = append(out, p)
		}
	}
	return out
}

func (c *cart) drawSplit(a *axis, idx int) {
	r := c.r
	if !a.show && !has(a.o, "splitLine", "show") {
		return
	}
	p := c.plot
	pos := c.splitPositions(a)
	// 分隔区域
	if getBool(a.o, false, "splitArea", "show") {
		cols := []string{"#fafafa33", "#c8c8c833"}
		if r.th.Dark {
			cols = []string{"#ffffff05", "#ffffff0c"}
		}
		if cl := asArr(get(a.o, "splitArea", "areaStyle", "color")); len(cl) > 0 {
			cols = nil
			for _, x := range cl {
				if s := colorOf(x); s != "" {
					cols = append(cols, s)
				}
			}
		}
		for i := 0; i+1 < len(pos) && len(cols) > 0; i++ {
			a0, a1 := pos[i], pos[i+1]
			if a.horiz {
				r.back = append(r.back, &scene.Rect{X: math.Min(a0, a1), Y: p[1], W: math.Abs(a1 - a0), H: p[3], Fill: cols[i%len(cols)]})
			} else {
				r.back = append(r.back, &scene.Rect{X: p[0], Y: math.Min(a0, a1), W: p[2], H: math.Abs(a1 - a0), Fill: cols[i%len(cols)]})
			}
		}
	}
	defShow := (a.kind == "value" || a.kind == "log") && idx == 0
	if !getBool(a.o, defShow, "splitLine", "show") {
		return
	}
	ls := getObj(a.o, "splitLine", "lineStyle")
	col := colorOf(ls["color"])
	if col == "" {
		if arr := asArr(ls["color"]); len(arr) > 0 {
			col = colorOf(arr[0])
		}
	}
	if col == "" {
		col = r.th.Chart.SplitLine
	}
	w := getNum(ls, 1, "width")
	dash := dashOf(ls["type"], w)
	for _, x := range pos {
		if a.horiz {
			if math.Abs(x-p[0]) < 0.5 && c.hasYAxisLineAt(p[0]) {
				continue
			}
			r.back = append(r.back, &scene.Line{X1: x, Y1: p[1], X2: x, Y2: p[1] + p[3], Stroke: col, SW: w, Dash: dash})
		} else {
			r.back = append(r.back, &scene.Line{X1: p[0], Y1: x, X2: p[0] + p[2], Y2: x, Stroke: col, SW: w, Dash: dash})
		}
	}
}

func (c *cart) hasYAxisLineAt(x float64) bool {
	for _, a := range c.ys {
		if a.show && a.kind == "category" && math.Abs(a.line-x) < 0.5 {
			return true
		}
	}
	return false
}

func (c *cart) drawAxes() {
	for _, a := range c.xs {
		c.drawAxis(a)
	}
	for _, a := range c.ys {
		c.drawAxis(a)
	}
}

func (c *cart) drawAxis(a *axis) {
	r := c.r
	if !a.show {
		return
	}
	p := c.plot
	lineCol := colorOf(get(a.o, "axisLine", "lineStyle", "color"))
	if lineCol == "" {
		lineCol = r.th.Chart.AxisLine
	}
	defLine := a.kind == "category" || a.kind == "time"
	// 轴线
	if getBool(a.o, defLine, "axisLine", "show") {
		w := getNum(getObj(a.o, "axisLine", "lineStyle"), 1, "width")
		dash := dashOf(get(a.o, "axisLine", "lineStyle", "type"), w)
		if a.horiz {
			r.axes = append(r.axes, &scene.Line{X1: p[0], Y1: a.line, X2: p[0] + p[2], Y2: a.line, Stroke: lineCol, SW: w, Dash: dash})
		} else {
			r.axes = append(r.axes, &scene.Line{X1: a.line, Y1: p[1], X2: a.line, Y2: p[1] + p[3], Stroke: lineCol, SW: w, Dash: dash})
		}
	}
	// 刻度线
	if getBool(a.o, defLine, "axisTick", "show") && !a.moved {
		tl := getNum(a.o, 5, "axisTick", "length")
		tcol := colorOf(get(a.o, "axisTick", "lineStyle", "color"))
		if tcol == "" {
			tcol = lineCol
		}
		dir := 1.0
		if a.pos == "top" || a.pos == "left" {
			dir = -1
		}
		if getBool(a.o, false, "axisTick", "inside") {
			dir = -dir
		}
		var pos []float64
		if a.kind == "category" && a.boundary && !getBool(a.o, false, "axisTick", "alignWithLabel") {
			all := c.splitPositions(a)
			for i, x := range all {
				if i%a.interval == 0 || i == len(all)-1 {
					pos = append(pos, x)
				}
			}
		} else if a.kind == "category" {
			for i := a.c0; i < a.c1; i++ {
				if (i-a.c0)%a.interval == 0 {
					pos = append(pos, a.px(float64(i)))
				}
			}
		} else {
			pos = c.splitPositions(a)
		}
		for _, x := range pos {
			if a.horiz {
				r.axes = append(r.axes, &scene.Line{X1: x, Y1: a.edge, X2: x, Y2: a.edge + dir*tl, Stroke: tcol})
			} else {
				r.axes = append(r.axes, &scene.Line{X1: a.edge, Y1: x, X2: a.edge + dir*tl, Y2: x, Stroke: tcol})
			}
		}
	}
	// 标签
	if a.lshow {
		c.drawAxisLabels(a)
	}
	// 名称
	if name := getStr(a.o, "", "name"); name != "" {
		c.drawAxisName(a, name)
	}
}

func (c *cart) drawAxisLabels(a *axis) {
	r := c.r
	n := len(a.labels)
	for i := 0; i < n; i++ {
		if i%a.interval != 0 {
			continue
		}
		label := a.labels[i]
		if label == "" {
			continue
		}
		var at float64
		if a.kind == "category" {
			at = a.px(float64(a.c0 + i))
		} else {
			at = a.px(a.ticks[i])
		}
		if math.IsNaN(at) {
			continue
		}
		t := &scene.Text{S: label, Size: a.lsize, Color: a.lcolor}
		if a.maxLabel > 0 {
			t.MaxW = a.maxLabel
		}
		dir := 1.0
		if a.pos == "top" || a.pos == "left" {
			dir = -1
		}
		if a.inside {
			dir = -dir
		}
		if a.horiz {
			t.X, t.Y = at, a.edge+dir*a.margin
			if a.rotate != 0 {
				t.Rot = -a.rotate
				if (a.rotate > 0) == (dir > 0) {
					t.Anchor = "end"
				} else {
					t.Anchor = "start"
				}
				t.Baseline = "middle"
			} else {
				t.Anchor = "middle"
				if dir > 0 {
					t.Baseline = "top"
				} else {
					t.Baseline = "bottom"
				}
			}
		} else {
			t.Y = at
			if a.pos == "right" {
				t.X = a.edge + a.margin
			} else {
				t.X = a.edge - a.margin
			}
			if a.inside {
				if a.pos == "right" {
					t.X = a.edge - a.margin
				} else {
					t.X = a.edge + a.margin
				}
			}
			t.Baseline = "middle"
			t.Anchor = "end"
			if (a.pos == "right") != a.inside {
				t.Anchor = "start"
			}
			if a.rotate != 0 {
				t.Rot = -a.rotate
			}
		}
		r.axes = append(r.axes, t)
	}
}

func (c *cart) drawAxisName(a *axis, name string) {
	r := c.r
	size, col, weight := textStyle(getObj(a.o, "nameTextStyle"), 12, r.th.Chart.AxisLabel, false)
	gap := getNum(a.o, 15, "nameGap")
	loc := getStr(a.o, "end", "nameLocation")
	t := &scene.Text{S: name, Size: size, Color: col, Weight: weight}
	lo, hi := math.Min(a.a0, a.a1), math.Max(a.a0, a.a1)
	if a.horiz {
		dir := 1.0
		if a.pos == "top" {
			dir = -1
		}
		switch loc {
		case "middle", "center":
			t.X, t.Y, t.Anchor = (lo+hi)/2, a.edge+dir*(a.outward+gap-a.margin+a.margin), "middle"
			if dir > 0 {
				t.Baseline = "top"
			} else {
				t.Baseline = "bottom"
			}
		case "start":
			t.X, t.Y, t.Anchor, t.Baseline = lo-gap, a.line, "end", "middle"
		default:
			t.X, t.Y, t.Anchor, t.Baseline = hi+gap, a.line, "start", "middle"
		}
	} else {
		dir := -1.0
		if a.pos == "right" {
			dir = 1
		}
		switch loc {
		case "middle", "center":
			t.X, t.Y, t.Anchor, t.Baseline = a.edge+dir*(a.outward+gap), (lo+hi)/2, "middle", "middle"
			t.Rot = -90
			if dir > 0 {
				t.Rot = 90
			}
		case "start":
			t.X, t.Y, t.Anchor, t.Baseline = a.line, hi+gap, "middle", "top"
		default:
			t.X, t.Y, t.Anchor, t.Baseline = a.line, lo-gap, "middle", "bottom"
		}
	}
	r.axes = append(r.axes, t)
}

// axisTipBase 返回按坐标轴触发提示（tooltip.trigger = axis）时的基轴：第一个能参与的系列的基轴——类目轴（类目不超过 3000 个），
// 或折线、柱的时间轴与数值轴（监控曲线）。没有时返回 nil（改为逐项提示）。
func (c *cart) axisTipBase() *axis {
	if c.r.c.trigger != "axis" {
		return nil
	}
	for _, s := range c.series {
		b, _, _ := c.axesOf(s)
		switch b.kind {
		case "category":
			if b.ncat() == 0 || b.ncat() > 3000 {
				return nil
			}
			return b
		case "time", "value", "log":
			if s.typ == "line" || s.typ == "bar" {
				return b
			}
		}
	}
	return nil
}

// onAxisTips 判断系列的值是否汇总在按坐标轴的提示里（是则不再给它挂逐项提示）。
func (c *cart) onAxisTips(s *series, base *axis) bool {
	if base == nil {
		return false
	}
	b, _, _ := c.axesOf(s)
	if b != base {
		return false
	}
	return base.kind == "category" || s.typ == "line" || s.typ == "bar"
}

// axisSeg 是按坐标轴提示的一个分段：at 为指示线位置，[a0, a1] 为分段范围（基轴方向的像素）。
type axisSeg struct {
	at, a0, a1 float64
	tip        scene.Tip
}

// drawAxisTips 提示框按坐标轴触发时，沿基轴分段（类目轴每个类目一段；时间轴、数值轴按数据点，以相邻点的中点为界），
// 每段一个提示汇总各系列在该处的值：输出 scene.AxisTips 与指示器样式（tooltip.axisPointer），
// 同时每段放一条透明命中区（只做命中测试的界面照样能显示提示）。
func (c *cart) drawAxisTips() {
	r := c.r
	base := c.axisTipBase()
	if base == nil {
		return
	}
	baseY := !base.horiz
	p := c.plot
	var segs []axisSeg
	if base.kind == "category" {
		band := base.band()
		for ci := base.c0; ci < base.c1; ci++ {
			tip := scene.Tip{Title: ""}
			if ci < len(base.cats) {
				tip.Title = base.cats[ci]
			}
			for _, s := range c.series {
				b, v, by := c.axesOf(s)
				if b != base || by != baseY {
					continue
				}
				for ii, it := range s.items {
					bv := it.val(0)
					if by && s.typ != "boxplot" && s.typ != "candlestick" {
						bv = it.val(1)
					}
					if math.IsNaN(bv) || int(math.Round(bv)) != ci {
						continue
					}
					tip.Rows = append(tip.Rows, scene.TipRow{Color: r.itemFill(s, it, ii), Label: s.name, Value: c.itemValueText(s, it, by, v)})
					break
				}
			}
			if len(tip.Rows) == 0 {
				continue
			}
			at := base.px(float64(ci))
			segs = append(segs, axisSeg{at: at, a0: at - band/2, a1: at + band/2, tip: tip})
		}
	} else {
		segs = c.valueAxisSegs(base, baseY)
	}
	if len(segs) == 0 {
		return
	}
	// 分段按像素从小到大，限制在绘图区内
	lo, hi := p[0], p[0]+p[2]
	if baseY {
		lo, hi = p[1], p[1]+p[3]
	}
	for i := range segs {
		a0, a1 := math.Min(segs[i].a0, segs[i].a1), math.Max(segs[i].a0, segs[i].a1)
		segs[i].a0, segs[i].a1 = math.Max(a0, lo), math.Min(a1, hi)
	}
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].a0 < segs[j].a0 })
	// 指示器样式：tooltip.axisPointer.type = line（缺省，虚线）/ shadow / none；cross 按 line
	ap := getObj(r.c.opt, "tooltip", "axisPointer")
	pt := &scene.AxisPointer{Type: "line"}
	switch getStr(ap, "line", "type") {
	case "shadow":
		pt.Type = "shadow"
		pt.Color = colorOf(get(ap, "shadowStyle", "color"))
		if pt.Color == "" {
			pt.Color = r.th.Chart.Shadow
		}
	case "none":
		pt.Type = "none"
	default:
		pt.Color = colorOf(get(ap, "lineStyle", "color"))
		if pt.Color == "" {
			pt.Color = r.th.Chart.Pointer
		}
		pt.SW = getNum(ap, 1, "lineStyle", "width")
		lt := get(ap, "lineStyle", "type")
		if lt == nil {
			lt = "dashed"
		}
		pt.Dash = dashOf(lt, pt.SW)
	}
	r.sc.AxisPointer = pt
	for _, sg := range segs {
		if sg.a1-sg.a0 <= 0 {
			continue
		}
		tip := r.sc.AddTip(sg.tip)
		rect := &scene.Rect{}
		at := scene.AxisTip{Line: sg.at, Tip: *tip}
		if baseY {
			rect.X, rect.Y, rect.W, rect.H = p[0], sg.a0, p[2], sg.a1-sg.a0
			at.X0, at.X1, at.Y0, at.Y1, at.Horiz = p[0], p[0]+p[2], sg.a0, sg.a1, true
		} else {
			rect.X, rect.Y, rect.W, rect.H = sg.a0, p[1], sg.a1-sg.a0, p[3]
			at.X0, at.X1, at.Y0, at.Y1 = sg.a0, sg.a1, p[1], p[1]+p[3]
		}
		rect.Tip = tip
		r.hits = append(r.hits, rect)
		r.sc.AxisTips = append(r.sc.AxisTips, at)
	}
}

// valueAxisSegs 时间轴、数值轴上按数据点分段：取参与提示的系列（折线、柱）在基轴上出现过的所有值，
// 数据点太密时按像素抽样（每段至少约 3 像素）；每段提示列出各系列离该处最近的数据（不在本段内的不列）。
func (c *cart) valueAxisSegs(base *axis, baseY bool) []axisSeg {
	r := c.r
	type entry struct {
		bv float64
		it *item
		i  int
	}
	type member struct {
		s   *series
		val *axis
		es  []entry
	}
	var ms []member
	var xs []float64
	for _, s := range c.series {
		if !c.onAxisTips(s, base) {
			continue
		}
		_, val, _ := c.axesOf(s)
		m := member{s: s, val: val}
		for i, it := range s.items {
			bv := it.val(0)
			if baseY {
				bv = it.val(1)
			}
			if math.IsNaN(bv) || !base.inView(bv) {
				continue
			}
			m.es = append(m.es, entry{bv, it, i})
			xs = append(xs, bv)
		}
		sort.SliceStable(m.es, func(i, j int) bool { return m.es[i].bv < m.es[j].bv })
		ms = append(ms, m)
	}
	if len(xs) == 0 {
		return nil
	}
	sort.Float64s(xs)
	uniq := xs[:1]
	for _, x := range xs[1:] {
		if x != uniq[len(uniq)-1] {
			uniq = append(uniq, x)
		}
	}
	length := math.Abs(base.a1 - base.a0)
	maxSegs := int(math.Max(20, length/3))
	reps := uniq
	if len(uniq) > maxSegs {
		reps = make([]float64, 0, maxSegs)
		step := float64(len(uniq)) / float64(maxSegs)
		for k := 0; k < maxSegs; k++ {
			reps = append(reps, uniq[int(float64(k)*step)])
		}
	}
	pxs := make([]float64, len(reps))
	for i, v := range reps {
		pxs[i] = base.px(v)
	}
	segs := make([]axisSeg, 0, len(reps))
	for i, v := range reps {
		at := pxs[i]
		a0, a1 := math.Inf(-1), math.Inf(1)
		if i > 0 {
			a0 = (pxs[i-1] + at) / 2
		}
		if i+1 < len(reps) {
			a1 = (pxs[i+1] + at) / 2
		}
		if a0 > a1 { // 轴反向时像素从大到小
			a0, a1 = a1, a0
		}
		tip := scene.Tip{Title: c.coordText(base, v)}
		for _, m := range ms {
			// 离 v 最近的数据点
			k := sort.Search(len(m.es), func(j int) bool { return m.es[j].bv >= v })
			best := -1
			for _, j := range []int{k - 1, k} {
				if j < 0 || j >= len(m.es) {
					continue
				}
				if best < 0 || math.Abs(m.es[j].bv-v) < math.Abs(m.es[best].bv-v) {
					best = j
				}
			}
			if best < 0 {
				continue
			}
			e := m.es[best]
			if px := base.px(e.bv); px < a0-1 || px > a1+1 {
				continue
			}
			vv := e.it.val(1)
			if baseY {
				vv = e.it.val(0)
			}
			tip.Rows = append(tip.Rows, scene.TipRow{Color: r.itemFill(m.s, e.it, e.i), Label: m.s.name, Value: c.coordVal(m.s, m.val, vv, true)})
		}
		if len(tip.Rows) == 0 {
			continue
		}
		segs = append(segs, axisSeg{at: at, a0: a0, a1: a1, tip: tip})
	}
	return segs
}

// itemValueText 提示里的数值文字。
func (c *cart) itemValueText(s *series, it *item, baseY bool, val *axis) string {
	r := c.r
	switch s.typ {
	case "boxplot":
		return r.tipVal(s, val, it.val(1)) + " ~ " + r.tipVal(s, val, it.val(5))
	case "candlestick":
		return r.tipVal(s, val, it.val(1)) + " → " + r.tipVal(s, val, it.val(2))
	case "scatter":
		return c.coordVal(s, c.xa(s), it.val(0), false) + ", " + c.coordVal(s, c.ya(s), it.val(1), true)
	}
	v := it.val(1)
	if baseY {
		v = it.val(0)
	}
	return c.coordVal(s, val, v, true)
}

// valAxisOf 返回系列的值轴。
func (c *cart) valAxisOf(s *series) *axis {
	_, v, _ := c.axesOf(s)
	return v
}

// coordValLabel 数据标签里一个坐标值的文字（类目、时间照旧，数值按 lemi_format）。
func (c *cart) coordValLabel(s *series, a *axis, v float64) string {
	if a != nil && (a.kind == "category" || a.kind == "time") {
		return c.coordText(a, v)
	}
	return c.r.labelVal(s, a, v)
}

// coordVal 提示里一个坐标值的文字：类目名、时间照旧；数值按 lemi_format（useSeries 为真时系列与 tooltip 的格式优先）
// 再套 valueFormatter 模板。
func (c *cart) coordVal(s *series, a *axis, v float64, useSeries bool) string {
	if math.IsNaN(v) {
		return "-"
	}
	if a != nil && (a.kind == "category" || a.kind == "time") {
		return c.coordText(a, v)
	}
	if useSeries {
		return c.r.tipVal(s, a, v)
	}
	if a.def != nil && a.def.nf.set() {
		return a.def.nf.one(v)
	}
	return fmtNum(v)
}

// coordText 轴上一个值的提示文字（类目名、时间或数值）。
func (c *cart) coordText(a *axis, v float64) string {
	if math.IsNaN(v) {
		return "-"
	}
	switch a.kind {
	case "category":
		if i := int(math.Round(v)); i >= 0 && i < len(a.cats) {
			return a.cats[i]
		}
	case "time":
		return fmtTimeFull(v)
	}
	return fmtNum(v)
}
