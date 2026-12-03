package chart

import (
	"math"
)

// axisDef 是一根坐标轴的配置与类目（Prepare 时解析，渲染时只读）。
type axisDef struct {
	opt      obj
	kind     string // category | value | time | log
	dim      string // x | y | z
	index    int
	explicit bool // 写了 data（类目由配置给出）
	cats     []string
	catIdx   map[string]int
	nf       numFmt // lemi_format
}

func parseAxisDefs(v any, dim string) []*axisDef {
	var out []*axisDef
	for i, a := range asList(v) {
		ao := asObj(a)
		if ao == nil {
			ao = obj{}
		}
		def := "value"
		if dim == "x" {
			def = "category"
		}
		k := getStr(ao, def, "type")
		switch k {
		case "category", "value", "time", "log":
		default:
			k = def
		}
		d := &axisDef{opt: ao, kind: k, dim: dim, index: i, catIdx: map[string]int{}, nf: parseNumFmt(ao["lemi_format"])}
		if k == "category" {
			if data := asArr(ao["data"]); data != nil {
				d.explicit = true
				for _, e := range data {
					d.addCat(toStr(e))
				}
			}
		}
		out = append(out, d)
	}
	return out
}

func (a *axisDef) addCat(s string) int {
	if i, ok := a.catIdx[s]; ok && !a.explicit {
		return i
	}
	a.cats = append(a.cats, s)
	i := len(a.cats) - 1
	if _, ok := a.catIdx[s]; !ok {
		a.catIdx[s] = i
	}
	return i
}

// ordIdx 是「按顺序第几个类目」的坐标（标量数据在类目轴上的位置）。
type ordIdx int

// legendByItem 表示该类型的图例项是数据项（按名字开关）而不是系列。
func legendByItem(t string) bool { return t == "pie" || t == "funnel" || t == "radar" }

func (c *Chart) prepareSeries() {
	if len(c.xAxes) == 0 {
		c.xAxes = parseAxisDefs(obj{}, "x")
	}
	if len(c.yAxes) == 0 {
		c.yAxes = parseAxisDefs(obj{}, "y")
	}
	counter := map[int]int{}
	for i, raw := range asList(c.opt["series"]) {
		so := asObj(raw)
		if so == nil {
			so = obj{}
		}
		t := getStr(so, "", "type")
		s := &series{idx: i, raw: t, typ: normType(t), name: getStr(so, "", "name"), opt: so,
			nf: parseNumFmt(so["lemi_format"]), tipTpl: getStr(so, "", "tooltip", "valueFormatter")}
		c.series = append(c.series, s)
		switch {
		case cartesianTypes[s.typ]:
			switch getStr(so, "cartesian2d", "coordinateSystem") {
			case "polar":
				s.coord, s.unsupported = "polar", true
				continue
			case "calendar":
				s.coord, s.unsupported = "calendar", true
				continue
			case "geo", "bmap", "singleAxis", "single", "parallel":
				s.coord, s.unsupported = "geo", true
				continue
			}
			s.coord = "cartesian"
			s.xi = clampIdx(int(getNum(so, 0, "xAxisIndex")), len(c.xAxes))
			s.yi = clampIdx(int(getNum(so, 0, "yAxisIndex")), len(c.yAxes))
			if st, ok := so["stack"]; ok && st != nil {
				s.stack = toStr(st)
			}
			c.loadCartesian(s, counter)
		case s.typ == "pie" || s.typ == "funnel" || s.typ == "gauge":
			s.coord = "none"
			c.loadNamed(s, counter)
		case s.typ == "radar":
			s.coord = "radar"
			c.loadRadar(s)
		case s.typ == "treemap" || s.typ == "sunburst":
			s.coord = "none"
			for _, d := range asArr(so["data"]) {
				if it := loadTree(d, 1, 0); it != nil {
					s.items = append(s.items, it)
				}
			}
		case s.typ == "sankey":
			s.coord = "none"
			c.loadSankey(s)
		case glTypes[s.typ]:
			s.coord = "gl"
			c.load3D(s, counter)
		default:
			s.unsupported = true
		}
	}
}

func clampIdx(i, n int) int {
	if i < 0 || i >= n {
		return 0
	}
	return i
}

func (c *Chart) datasetFor(s *series) *dataset {
	if _, ok := s.opt["data"]; ok {
		return nil
	}
	if len(c.datasets) == 0 {
		return nil
	}
	di := clampIdx(int(getNum(s.opt, 0, "datasetIndex")), len(c.datasets))
	ds := c.datasets[di]
	if getStr(s.opt, "column", "seriesLayoutBy") == "row" {
		ds = ds.transposed()
	}
	return ds
}

func (c *Chart) datasetIndex(s *series) int {
	return clampIdx(int(getNum(s.opt, 0, "datasetIndex")), max(1, len(c.datasets)))
}

func firstOther(n, not int) int {
	for i := 0; i < n; i++ {
		if i != not {
			return i
		}
	}
	return 0
}

// 数据项的通用字段（名字、样式、标签）。
func newItem(o obj) *item {
	it := &item{opt: o}
	if o != nil {
		it.name = getStr(o, "", "name")
		it.style = getObj(o, "itemStyle")
		it.label = getObj(o, "label")
	}
	return it
}

func (c *Chart) loadCartesian(s *series, counter map[int]int) {
	xa, ya := c.xAxes[s.xi], c.yAxes[s.yi]
	baseY := ya.kind == "category" && xa.kind != "category"
	if ds := c.datasetFor(s); ds != nil {
		c.loadCartesianDataset(s, ds, baseY, counter)
		return
	}
	for i, d := range asArr(s.opt["data"]) {
		v, o := valueOf(d)
		it := newItem(o)
		arr := asArr(v)
		var pre []any
		switch s.typ {
		case "bar", "line", "scatter":
			if len(arr) >= 2 {
				pre = []any{arr[0], arr[1]}
				it.raw = arr
			} else {
				val := v
				if len(arr) == 1 {
					val = arr[0]
				}
				if baseY {
					pre = []any{val, ordIdx(i)}
				} else {
					pre = []any{ordIdx(i), val}
				}
				it.raw = []any{val}
			}
		case "heatmap":
			if len(arr) >= 3 {
				pre = []any{arr[0], arr[1], arr[2]}
			} else if len(arr) == 2 {
				pre = []any{arr[0], arr[1], nil}
			} else {
				continue
			}
			it.raw = arr
		case "boxplot":
			switch {
			case len(arr) >= 6:
				pre = append([]any{arr[0]}, arr[1:6]...)
			case len(arr) == 5:
				pre = append([]any{ordIdx(i)}, arr...)
			default:
				pre = []any{ordIdx(i), nil, nil, nil, nil, nil}
			}
			it.raw = arr
		case "candlestick":
			switch {
			case len(arr) >= 5:
				pre = append([]any{arr[0]}, arr[1:5]...)
			case len(arr) == 4:
				pre = append([]any{ordIdx(i)}, arr...)
			default:
				pre = []any{ordIdx(i), nil, nil, nil, nil}
			}
			it.raw = arr
		}
		it.vals = nil
		s.items = append(s.items, it)
		c.pend = append(c.pend, pending{s: s, it: it, pre: pre, baseY: baseY})
	}
}

func (c *Chart) loadCartesianDataset(s *series, ds *dataset, baseY bool, counter map[int]int) {
	enc := getObj(s.opt, "encode")
	s.dims = ds.dims
	di := c.datasetIndex(s)
	nd := len(ds.dims)
	xd, yd := encodeDims(enc, "x", ds), encodeDims(enc, "y", ds)
	nameDims := encodeDims(enc, "itemName", ds)
	switch s.typ {
	case "bar", "line", "scatter":
		if len(xd) == 0 && len(yd) == 0 {
			k := counter[di]
			counter[di]++
			if baseY {
				yd, xd = []int{0}, []int{min(1+k, max(nd-1, 0))}
			} else {
				xd, yd = []int{0}, []int{min(1+k, max(nd-1, 0))}
			}
		} else if len(xd) == 0 {
			xd = []int{firstOther(nd, yd[0])}
		} else if len(yd) == 0 {
			yd = []int{firstOther(nd, xd[0])}
		}
		valDim := yd[0]
		if baseY {
			valDim = xd[0]
		}
		if s.name == "" && valDim < len(ds.dims) {
			s.name = ds.dims[valDim]
		}
		for _, row := range ds.rows {
			it := &item{raw: row}
			if len(nameDims) > 0 {
				it.name = toStr(cellAt(row, nameDims[0]))
			}
			c.pend = append(c.pend, pending{s: s, it: it, pre: []any{cellAt(row, xd[0]), cellAt(row, yd[0])}, baseY: baseY})
			s.items = append(s.items, it)
		}
	case "heatmap":
		if len(xd) == 0 {
			xd = []int{0}
		}
		if len(yd) == 0 {
			yd = []int{1}
		}
		vd := encodeDims(enc, "value", ds)
		if len(vd) == 0 {
			vd = []int{min(2, max(nd-1, 0))}
		}
		for _, row := range ds.rows {
			it := &item{raw: row}
			c.pend = append(c.pend, pending{s: s, it: it, pre: []any{cellAt(row, xd[0]), cellAt(row, yd[0]), cellAt(row, vd[0])}})
			s.items = append(s.items, it)
		}
	case "boxplot", "candlestick":
		need := 5
		if s.typ == "candlestick" {
			need = 4
		}
		base, vals := xd, yd
		if baseY {
			base, vals = yd, xd
		}
		if len(base) == 0 {
			base = []int{0}
		}
		if len(vals) < need {
			vals = nil
			for i := 0; len(vals) < need && i < nd; i++ {
				if i != base[0] {
					vals = append(vals, i)
				}
			}
		}
		for _, row := range ds.rows {
			it := &item{raw: row}
			pre := []any{cellAt(row, base[0])}
			for k := 0; k < need; k++ {
				if k < len(vals) {
					pre = append(pre, cellAt(row, vals[k]))
				} else {
					pre = append(pre, nil)
				}
			}
			c.pend = append(c.pend, pending{s: s, it: it, pre: pre, baseY: baseY})
			s.items = append(s.items, it)
		}
	}
}

// pending 是等类目收集完再解析坐标的数据项。
type pending struct {
	s     *series
	it    *item
	pre   []any
	baseY bool
}

func (c *Chart) loadNamed(s *series, counter map[int]int) {
	if ds := c.datasetFor(s); ds != nil {
		enc := getObj(s.opt, "encode")
		s.dims = ds.dims
		nd := encodeDims(enc, "itemName", ds)
		vd := encodeDims(enc, "value", ds)
		if len(vd) == 0 {
			vd = encodeDims(enc, "y", ds)
		}
		if len(nd) == 0 {
			nd = encodeDims(enc, "x", ds)
		}
		if len(nd) == 0 {
			nd = []int{0}
		}
		if len(vd) == 0 {
			k := counter[c.datasetIndex(s)]
			counter[c.datasetIndex(s)]++
			vd = []int{min(1+k, max(len(ds.dims)-1, 0))}
		}
		if s.name == "" && vd[0] < len(ds.dims) && s.typ != "gauge" {
			s.name = ds.dims[vd[0]]
		}
		for _, row := range ds.rows {
			it := &item{raw: row, name: toStr(cellAt(row, nd[0])), vals: []float64{numOrNaN(cellAt(row, vd[0]))}}
			s.items = append(s.items, it)
		}
		return
	}
	data := asArr(s.opt["data"])
	if data == nil && s.typ == "gauge" {
		if v, ok := s.opt["data"]; ok {
			data = []any{v}
		}
	}
	for _, d := range data {
		v, o := valueOf(d)
		it := newItem(o)
		val := math.NaN()
		if arr := asArr(v); arr != nil {
			for _, e := range arr {
				if f, ok := toNum(e); ok {
					val = f
					break
				}
			}
			it.raw = arr
		} else {
			val = numOrNaN(v)
			it.raw = []any{v}
		}
		it.vals = []float64{val}
		s.items = append(s.items, it)
	}
}

func (c *Chart) loadRadar(s *series) {
	for _, d := range asArr(s.opt["data"]) {
		v, o := valueOf(d)
		it := newItem(o)
		for _, e := range asListAny(v) {
			it.vals = append(it.vals, numOrNaN(e))
		}
		it.raw = asListAny(v)
		s.items = append(s.items, it)
	}
}

func loadTree(d any, depth int, guard int) *item {
	if guard > 50 {
		return nil
	}
	o := asObj(d)
	if o == nil {
		if f, ok := toNum(d); ok {
			return &item{vals: []float64{f}, depth: depth}
		}
		return nil
	}
	it := newItem(o)
	it.depth = depth
	v := o["value"]
	if arr := asArr(v); arr != nil && len(arr) > 0 {
		v = arr[0]
	}
	it.vals = []float64{numOrNaN(v)}
	for _, ch := range asArr(o["children"]) {
		if ci := loadTree(ch, depth+1, guard+1); ci != nil {
			it.children = append(it.children, ci)
		}
	}
	return it
}

func (c *Chart) loadSankey(s *series) {
	nodes := asArr(s.opt["data"])
	if nodes == nil {
		nodes = asArr(s.opt["nodes"])
	}
	seen := map[string]bool{}
	var names []string
	for _, n := range nodes {
		var it *item
		if no := asObj(n); no != nil {
			it = newItem(no)
			it.vals = []float64{numOrNaN(no["value"])}
			if d, ok := toNum(no["depth"]); ok {
				it.depth = int(d) + 1
			}
		} else {
			it = &item{name: toStr(n), vals: []float64{math.NaN()}}
		}
		if it.name == "" || seen[it.name] {
			continue
		}
		seen[it.name] = true
		names = append(names, it.name)
		s.items = append(s.items, it)
	}
	links := asArr(s.opt["links"])
	if links == nil {
		links = asArr(s.opt["edges"])
	}
	ref := func(v any) string {
		if f, ok := v.(float64); ok {
			i := int(f)
			if i >= 0 && i < len(names) {
				return names[i]
			}
		}
		return toStr(v)
	}
	for _, l := range links {
		lo := asObj(l)
		if lo == nil {
			continue
		}
		lk := &link{source: ref(lo["source"]), target: ref(lo["target"]), value: numOrNaN(lo["value"]), opt: lo}
		if lk.source == "" || lk.target == "" || lk.source == lk.target || math.IsNaN(lk.value) || lk.value <= 0 {
			continue
		}
		for _, n := range []string{lk.source, lk.target} {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
				s.items = append(s.items, &item{name: n, vals: []float64{math.NaN()}})
			}
		}
		s.links = append(s.links, lk)
	}
}

func (c *Chart) load3D(s *series, counter map[int]int) {
	if ds := c.datasetFor(s); ds != nil {
		enc := getObj(s.opt, "encode")
		s.dims = ds.dims
		xd, yd, zd := encodeDims(enc, "x", ds), encodeDims(enc, "y", ds), encodeDims(enc, "z", ds)
		if len(xd) == 0 {
			xd = []int{0}
		}
		if len(yd) == 0 {
			yd = []int{1}
		}
		if len(zd) == 0 {
			zd = []int{2}
		}
		if s.name == "" && zd[0] < len(ds.dims) {
			s.name = ds.dims[zd[0]]
		}
		for _, row := range ds.rows {
			it := &item{raw: row}
			c.pend3 = append(c.pend3, pending{s: s, it: it, pre: []any{cellAt(row, xd[0]), cellAt(row, yd[0]), cellAt(row, zd[0])}})
			s.items = append(s.items, it)
		}
		return
	}
	for _, d := range asArr(s.opt["data"]) {
		v, o := valueOf(d)
		arr := asArr(v)
		if len(arr) < 3 {
			continue
		}
		it := newItem(o)
		it.raw = arr
		c.pend3 = append(c.pend3, pending{s: s, it: it, pre: []any{arr[0], arr[1], arr[2]}})
		s.items = append(s.items, it)
	}
}

// collectCategories 给没写 data 的类目轴按数据出现顺序收集类目。
func (c *Chart) collectCategories() {
	add := func(a *axisDef, v any) {
		if a == nil || a.kind != "category" || a.explicit || v == nil {
			return
		}
		if _, ok := v.(ordIdx); ok {
			return
		}
		a.addCat(toStr(v))
	}
	for _, p := range c.pend {
		xa, ya := c.xAxes[p.s.xi], c.yAxes[p.s.yi]
		switch p.s.typ {
		case "boxplot", "candlestick":
			if p.baseY {
				add(ya, p.pre[0])
			} else {
				add(xa, p.pre[0])
			}
		default:
			add(xa, p.pre[0])
			if len(p.pre) > 1 {
				add(ya, p.pre[1])
			}
		}
	}
	for _, p := range c.pend3 {
		for i := 0; i < 3; i++ {
			add(c.gl[i], p.pre[i])
		}
	}
	// 只有按序号的标量数据时，类目用序号
	for _, list := range [][]*axisDef{c.xAxes, c.yAxes, c.gl[:]} {
		for _, a := range list {
			if a == nil || a.kind != "category" || a.explicit || len(a.cats) > 0 {
				continue
			}
			n := 0
			for _, p := range c.pend {
				for _, v := range p.pre {
					if o, ok := v.(ordIdx); ok {
						n = max(n, int(o)+1)
					}
				}
			}
			for i := 0; i < n; i++ {
				a.addCat(fmtPlain(float64(i)))
			}
		}
	}
}

// resolve 把原始坐标值换成数值：类目轴为类目序号，时间轴为毫秒，数值轴为数值；缺失为 NaN。
func (a *axisDef) resolve(v any) float64 {
	if v == nil {
		return math.NaN()
	}
	if o := asObj(v); o != nil {
		v = o["value"]
	}
	switch a.kind {
	case "category":
		switch x := v.(type) {
		case ordIdx:
			return float64(x)
		case string:
			if i, ok := a.catIdx[x]; ok {
				return float64(i)
			}
			return math.NaN()
		case float64:
			if a.explicit {
				i := math.Round(x)
				if i >= 0 && int(i) < len(a.cats) {
					return i
				}
				return math.NaN()
			}
			if i, ok := a.catIdx[fmtPlain(x)]; ok {
				return float64(i)
			}
			return math.NaN()
		}
		if i, ok := a.catIdx[toStr(v)]; ok {
			return float64(i)
		}
		return math.NaN()
	case "time":
		if o, ok := v.(ordIdx); ok {
			return float64(o)
		}
		if f, ok := parseTime(v); ok {
			return f
		}
		return math.NaN()
	}
	if o, ok := v.(ordIdx); ok {
		return float64(o)
	}
	return numOrNaN(v)
}

func (c *Chart) resolveCoords() {
	for _, p := range c.pend {
		xa, ya := c.xAxes[p.s.xi], c.yAxes[p.s.yi]
		it := p.it
		switch p.s.typ {
		case "boxplot", "candlestick":
			base := xa
			if p.baseY {
				base = ya
			}
			it.vals = []float64{base.resolve(p.pre[0])}
			for _, v := range p.pre[1:] {
				it.vals = append(it.vals, numOrNaN(v))
			}
		case "heatmap":
			it.vals = []float64{xa.resolve(p.pre[0]), ya.resolve(p.pre[1]), numOrNaN(p.pre[2])}
		default:
			it.vals = []float64{xa.resolve(p.pre[0]), ya.resolve(p.pre[1])}
		}
		if it.name == "" {
			// 数据名默认取类目名
			if xa.kind == "category" && !math.IsNaN(it.vals[0]) && p.s.typ != "heatmap" && !p.baseY {
				if i := int(it.vals[0]); i >= 0 && i < len(xa.cats) {
					it.name = xa.cats[i]
				}
			} else if p.baseY && ya.kind == "category" {
				bi := 1
				if p.s.typ == "boxplot" || p.s.typ == "candlestick" {
					bi = 0
				}
				if v := it.vals[bi]; !math.IsNaN(v) {
					if i := int(v); i >= 0 && i < len(ya.cats) {
						it.name = ya.cats[i]
					}
				}
			}
		}
	}
	for _, p := range c.pend3 {
		it := p.it
		it.vals = []float64{c.gl[0].resolve(p.pre[0]), c.gl[1].resolve(p.pre[1]), c.gl[2].resolve(p.pre[2])}
	}
	c.pend, c.pend3 = nil, nil
}
