// Package chart 把 ECharts option 的常用子集排版成绘制指令（docs/desktop.md §8.5）：
// 柱、条形、折线、面积、饼/环/玫瑰、散点、气泡、热力、漏斗、雷达、桑基、树图、旭日、箱线、K 线、仪表盘、3D 柱、3D 散点、3D 曲面，
// 以及标题、图例（可点开关）、提示、直角坐标轴、dataZoom 初始范围、visualMap、dataset + encode、数据标签、标记线与标记点。
//
// 不支持的配置项一律忽略；完全不认识的系列类型在图里画一行「不支持的图表类型：<类型>」。
package chart

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// Chart 是解析与预处理好的图表，可被多个 goroutine 同时 Render（只读）。
type Chart struct {
	opt      obj
	title    string // 图表对象的标题（option.title 没写时不画它）
	datasets []*dataset
	series   []*series
	xAxes    []*axisDef
	yAxes    []*axisDef
	gl       [3]*axisDef // 3D 的 x、y、z 轴
	colors   []string    // option.color
	trigger  string      // tooltip.trigger：item | axis | none
	tipNF    numFmt      // tooltip.lemi_format
	tipTpl   string      // tooltip.valueFormatter（字符串模板）

	// 只在 Prepare 期间用：等类目收集完再解析坐标的数据项
	pend  []pending
	pend3 []pending
}

// State 是界面带回的状态：Acts 为用户依次点过的动作（Scene.Acts 里的对象原样），按顺序重放（同一个图例点两次即恢复）。
type State struct {
	Acts []scene.Act `json:"acts"`
}

// ErrNotChart 表示传入的对象不是 ECharts 图表。
var ErrNotChart = errors.New("不是 ECharts 图表")

// Prepare 解析图表对象：服务端 GET /charts/{id} 返回的 chart 对象原样（{kind:"echarts", option, gl, rows, ...}，option 里 dataset 已填好），
// 或报告快照里的图表对象。kind 不是 echarts 时返回错误；也接受直接传 option。
func Prepare(raw json.RawMessage) (*Chart, error) {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	ro := asObj(root)
	if ro == nil {
		return nil, ErrNotChart
	}
	opt := ro
	title := ""
	if k, ok := ro["kind"].(string); ok && k != "" && k != "echarts" {
		return nil, ErrNotChart
	}
	if o := asObj(ro["option"]); o != nil {
		opt = o
		title = getStr(ro, "", "title")
	} else if _, ok := ro["series"]; !ok {
		if _, ok := ro["kind"]; ok {
			opt = obj{}
			title = getStr(ro, "", "title")
		}
	}
	c := &Chart{opt: opt, title: title}
	c.prepare()
	return c, nil
}

func (c *Chart) prepare() {
	opt := c.opt
	for _, v := range asArr(opt["color"]) {
		if s, ok := v.(string); ok {
			if n := scene.NormColor(s, ""); n != "" {
				c.colors = append(c.colors, n)
			}
		}
	}
	c.trigger = "item"
	if t := getStr(opt, "", "tooltip", "trigger"); t == "axis" || t == "none" {
		c.trigger = t
	}
	if getBool(opt, true, "tooltip", "show") == false {
		c.trigger = "none"
	}
	c.tipNF = parseNumFmt(get(opt, "tooltip", "lemi_format"))
	c.tipTpl = getStr(opt, "", "tooltip", "valueFormatter")
	c.datasets = parseDatasets(opt)
	c.xAxes = parseAxisDefs(opt["xAxis"], "x")
	c.yAxes = parseAxisDefs(opt["yAxis"], "y")
	for i, k := range []string{"xAxis3D", "yAxis3D", "zAxis3D"} {
		defs := parseAxisDefs(opt[k], "xyz"[i:i+1])
		if len(defs) > 0 {
			c.gl[i] = defs[0]
		} else {
			c.gl[i] = &axisDef{opt: obj{}, kind: "value", dim: "xyz"[i : i+1]}
		}
	}
	c.prepareSeries()
	c.collectCategories()
	c.resolveCoords()
}

func (c *Chart) palette(th *theme.Theme) []string {
	if len(c.colors) > 0 {
		return c.colors
	}
	return th.Series
}

// Render 按尺寸与主题排版成绘制指令。场景背景为空（透明，界面画在自己的底色上）。
// 3D 图在返回的 Scene.Camera 里给出当前视角；cam 为 nil 时用 option.grid3D.viewControl（缺省 alpha 20、beta 40、distance 200）。
func (c *Chart) Render(w, h float64, th *theme.Theme, st State, cam *scene.Camera) *scene.Scene {
	if w <= 0 || math.IsNaN(w) {
		w = 640
	}
	if h <= 0 || math.IsNaN(h) {
		h = 360
	}
	w, h = min(w, 20000), min(h, 20000)
	if th == nil {
		th = theme.Get("light", nil)
	}
	r := newRenderer(c, w, h, th)
	r.applyState(st)
	r.render(cam)
	return r.finish()
}

// SVG 导出单张图（render.chart_svg、报告内嵌用）：背景用 th.Bg。
func SVG(raw json.RawMessage, w, h float64, th *theme.Theme, idPrefix string) (string, error) {
	c, err := Prepare(raw)
	if err != nil {
		return "", err
	}
	if th == nil {
		th = theme.Get("light", nil)
	}
	sc := c.Render(w, h, th, State{}, nil)
	sc.Bg = th.Bg
	return scene.SVG(sc, th.M, scene.SVGOptions{IDPrefix: idPrefix}), nil
}

// ---------- 渲染器 ----------

type renderer struct {
	c   *Chart
	th  *theme.Theme
	m   *scene.Metrics
	sc  *scene.Scene
	w   float64
	h   float64
	pal []string

	hiddenSeries map[int]bool
	hiddenNames  map[string]bool

	// 分层：底层（网格、分隔区）→ 系列 → 坐标轴 → 标记 → 标签 → 组件（标题、图例）→ 命中区
	back, mid, axes, marks, labels, comps, hits []scene.Item

	// 标题、图例等占掉的四边（grid 没写对应边距时避让）
	usedTop, usedBottom, usedLeft, usedRight float64
	titleBoxes                               [][4]float64

	vms         []*vmap
	nameColors  map[string]string // 数据项名 → 颜色（饼图等按名取色，图例与多个饼图一致）
	drawn       bool              // 画过任何系列
	notes       []string          // 不支持的提示
	notesBottom float64           // 提示区的底边（有正常系列时提示放在底部）
}

func newRenderer(c *Chart, w, h float64, th *theme.Theme) *renderer {
	r := &renderer{c: c, th: th, m: th.M, w: w, h: h, sc: scene.New(w, h, ""),
		hiddenSeries: map[int]bool{}, hiddenNames: map[string]bool{}, nameColors: map[string]string{}}
	if r.m == nil {
		r.m = scene.DefaultMetrics()
	}
	r.pal = c.palette(th)
	// legend.selected 给出的初始关闭项
	for _, lg := range asList(c.opt["legend"]) {
		for k, v := range asObj(asObj(lg)["selected"]) {
			if b, ok := v.(bool); ok && !b {
				r.toggleName(k, true)
			}
		}
	}
	return r
}

func (r *renderer) toggleName(name string, hide bool) {
	matched := false
	for _, s := range r.c.series {
		if s.name == name && !legendByItem(s.typ) {
			r.hiddenSeries[s.idx] = hide
			matched = true
		}
	}
	if !matched {
		r.hiddenNames[name] = hide
	}
}

func actIndex(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case string:
		i, err := strconv.Atoi(x)
		return i, err == nil
	}
	return 0, false
}

func (r *renderer) applyState(st State) {
	for _, a := range st.Acts {
		switch a["kind"] {
		case "toggle_series":
			i, ok := actIndex(a["index"])
			if !ok || i < 0 || i >= len(r.c.series) {
				continue
			}
			name := r.c.series[i].name
			hide := !r.hiddenSeries[i]
			for _, s := range r.c.series {
				if s.idx == i || (name != "" && s.name == name && !legendByItem(s.typ)) {
					r.hiddenSeries[s.idx] = hide
				}
			}
		case "toggle_item":
			name, ok := a["name"].(string)
			if !ok {
				continue
			}
			r.hiddenNames[name] = !r.hiddenNames[name]
		}
	}
}

func (r *renderer) seriesVisible(s *series) bool { return !r.hiddenSeries[s.idx] }

// seriesColor 取系列颜色：itemStyle.color（字符串）优先，否则按系列下标取调色板。
func (r *renderer) seriesColor(s *series) string {
	if col := colorOf(getObj(s.opt, "itemStyle")["color"]); col != "" {
		return col
	}
	if col := colorOf(getObj(s.opt, "lineStyle")["color"]); col != "" && s.typ == "line" {
		return col
	}
	return r.palColor(s.idx)
}

func (r *renderer) palColor(i int) string {
	if len(r.pal) == 0 {
		return "#5470c6"
	}
	if i < 0 {
		i = -i
	}
	return r.pal[i%len(r.pal)]
}

// itemColor 取数据项按名字的颜色（饼图、漏斗等）：同名的项在多个系列里颜色一致。
func (r *renderer) itemColor(name string, idx int) string {
	if name != "" {
		if c, ok := r.nameColors[name]; ok {
			return c
		}
	}
	c := r.palColor(idx)
	if name != "" {
		r.nameColors[name] = c
	}
	return c
}

// colorOf 把颜色配置（字符串）规范成 #rrggbb；渐变对象等返回空。
func colorOf(v any) string {
	if s, ok := v.(string); ok {
		return scene.NormColor(s, "")
	}
	return ""
}

// gradientOf 把 ECharts 的线性渐变对象（{type:'linear', x, y, x2, y2, colorStops}）换算成绝对坐标的渐变；
// 径向渐变退化为第一个色标的纯色。
func gradientOf(v any, x, y, w, h float64) (*scene.Gradient, string) {
	m := asObj(v)
	if m == nil {
		return nil, ""
	}
	var stops []scene.Stop
	for _, st := range asArr(m["colorStops"]) {
		so := asObj(st)
		if so == nil {
			continue
		}
		col := colorOf(so["color"])
		if col == "" {
			continue
		}
		stops = append(stops, scene.Stop{Off: clamp(getNum(so, 0, "offset"), 0, 1), Color: col})
	}
	if len(stops) == 0 {
		return nil, ""
	}
	if getStr(m, "linear", "type") != "linear" {
		return nil, stops[0].Color
	}
	x1, y1, x2, y2 := getNum(m, 0, "x"), getNum(m, 0, "y"), getNum(m, 1, "x2"), getNum(m, 0, "y2")
	if getBool(m, false, "global") {
		return &scene.Gradient{Lin: [4]float64{x1, y1, x2, y2}, Stops: stops}, stops[0].Color
	}
	return &scene.Gradient{Lin: [4]float64{x + x1*w, y + y1*h, x + x2*w, y + y2*h}, Stops: stops}, stops[0].Color
}

func (r *renderer) render(cam *scene.Camera) {
	r.drawTitles()
	r.drawLegend()
	r.prepareVisualMaps()
	var cart, radar, none, gl []*series
	for _, s := range r.c.series {
		if s.unsupported {
			r.notes = append(r.notes, "不支持的图表类型："+s.raw+unsupportedSuffix(s))
			continue
		}
		switch s.coord {
		case "cartesian":
			cart = append(cart, s)
		case "radar":
			radar = append(radar, s)
		case "gl":
			gl = append(gl, s)
		default:
			none = append(none, s)
		}
	}
	// 有正常系列时，不支持的提示放在底部，先把空间让出来
	if len(r.notes) > 0 && len(cart)+len(radar)+len(none)+len(gl) > 0 {
		r.notesBottom = r.h - r.usedBottom - 4
		r.usedBottom += float64(len(r.notes))*(r.m.LineH(13)+4) + 6
	}
	if len(cart) > 0 {
		r.drawCartesian(cart)
	}
	if len(radar) > 0 {
		r.drawRadar(radar)
	}
	for _, s := range none {
		if !r.seriesVisible(s) {
			continue
		}
		switch s.typ {
		case "pie":
			r.drawPie(s)
		case "funnel":
			r.drawFunnel(s)
		case "gauge":
			r.drawGauge(s)
		case "treemap":
			r.drawTreemap(s)
		case "sunburst":
			r.drawSunburst(s)
		case "sankey":
			r.drawSankey(s)
		}
	}
	if len(gl) > 0 {
		r.drawGL(gl, cam)
	}
	r.drawVisualMaps()
	r.drawNotes()
}

func unsupportedSuffix(s *series) string {
	switch s.coord {
	case "polar":
		return "（极坐标）"
	case "calendar":
		return "（日历坐标）"
	case "geo":
		return "（地理坐标）"
	}
	return ""
}

func (r *renderer) drawNotes() {
	if len(r.notes) == 0 {
		return
	}
	size := 13.0
	lh := r.m.LineH(size) + 4
	var y float64
	if r.drawn && r.notesBottom > 0 {
		y = r.notesBottom - lh/2 - lh*float64(len(r.notes)-1)
	} else if r.drawn {
		y = r.h - 10 - lh*float64(len(r.notes)-1)
	} else {
		y = r.h/2 - lh*float64(len(r.notes)-1)/2
	}
	for i, n := range r.notes {
		r.comps = append(r.comps, &scene.Text{X: r.w / 2, Y: y + float64(i)*lh, S: n, Size: size, Color: r.th.Chart.Unsupported,
			Anchor: "middle", Baseline: "middle", MaxW: r.w - 20})
	}
}

func (r *renderer) finish() *scene.Scene {
	for _, layer := range [][]scene.Item{r.back, r.mid, r.axes, r.marks, r.labels, r.comps, r.hits} {
		r.sc.Add(layer...)
	}
	return r.sc
}

// ---------- 文字小工具 ----------

func (r *renderer) textW(s string, size float64) float64 {
	return r.m.TextWidth(s, scene.Font{Size: size})
}

func (r *renderer) lineH(size float64) float64 { return r.m.LineH(size) }

// textStyle 读取 textStyle 类对象的字号、颜色与粗细。
func textStyle(o obj, defSize float64, defColor string, defBold bool) (float64, string, int) {
	size := getNum(o, defSize, "fontSize")
	if size <= 0 || size > 200 {
		size = defSize
	}
	col := colorOf(o["color"])
	if col == "" {
		col = defColor
	}
	weight := 400
	if defBold {
		weight = 700
	}
	switch fw := o["fontWeight"].(type) {
	case string:
		switch fw {
		case "bold", "bolder":
			weight = 700
		case "normal", "lighter":
			weight = 400
		default:
			if n, err := strconv.Atoi(fw); err == nil {
				weight = map[bool]int{true: 700, false: 400}[n >= 600]
			}
		}
	case float64:
		weight = map[bool]int{true: 700, false: 400}[fw >= 600]
	}
	return size, col, weight
}
