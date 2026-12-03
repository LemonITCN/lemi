package chart

import (
	"math"
	"sort"
	"strings"
)

// ---------- dataset ----------

type dataset struct {
	dims []string
	rows [][]any // 不含表头
}

func (d *dataset) dimIndex(v any) int {
	switch x := v.(type) {
	case float64:
		i := int(x)
		if i >= 0 && (i < len(d.dims) || len(d.dims) == 0) {
			return i
		}
	case string:
		for i, n := range d.dims {
			if n == x {
				return i
			}
		}
		for i, n := range d.dims {
			if strings.EqualFold(n, x) {
				return i
			}
		}
	}
	return -1
}

// transposed 按行布局（seriesLayoutBy: 'row'）时把行列互换：第一列为维度名。
func (d *dataset) transposed() *dataset {
	all := [][]any{}
	hdr := make([]any, len(d.dims))
	for i, n := range d.dims {
		hdr[i] = n
	}
	all = append(all, hdr)
	all = append(all, d.rows...)
	cols := 0
	for _, r := range all {
		cols = max(cols, len(r))
	}
	t := &dataset{}
	for c := 0; c < cols; c++ {
		row := make([]any, len(all))
		for r := range all {
			if c < len(all[r]) {
				row[r] = all[r][c]
			}
		}
		if c == 0 {
			for _, v := range row {
				t.dims = append(t.dims, toStr(v))
			}
			continue
		}
		t.rows = append(t.rows, row)
	}
	return t
}

func parseDatasets(opt obj) []*dataset {
	var out []*dataset
	for _, d := range asList(opt["dataset"]) {
		do := asObj(d)
		if do == nil {
			continue
		}
		out = append(out, parseDataset(do))
	}
	return out
}

func parseDataset(do obj) *dataset {
	ds := &dataset{}
	var dims []string
	for _, d := range asArr(do["dimensions"]) {
		switch x := d.(type) {
		case string:
			dims = append(dims, x)
		case map[string]any:
			dims = append(dims, getStr(x, "", "name"))
		default:
			dims = append(dims, toStr(x))
		}
	}
	src := do["source"]
	switch s := src.(type) {
	case []any:
		if len(s) == 0 {
			ds.dims = dims
			return ds
		}
		if _, ok := s[0].(map[string]any); ok {
			// 对象数组：维度取 dimensions，没写时取所有键（按字母序，JSON 解析后键的原始顺序已不可知）
			if len(dims) == 0 {
				seen := map[string]bool{}
				for _, r := range s {
					for k := range asObj(r) {
						if !seen[k] {
							seen[k] = true
							dims = append(dims, k)
						}
					}
				}
				sort.Strings(dims)
			}
			ds.dims = dims
			for _, r := range s {
				ro := asObj(r)
				if ro == nil {
					continue
				}
				row := make([]any, len(dims))
				for i, k := range dims {
					row[i] = ro[k]
				}
				ds.rows = append(ds.rows, row)
			}
			return ds
		}
		rows := make([][]any, 0, len(s))
		for _, r := range s {
			if a := asArr(r); a != nil {
				rows = append(rows, a)
			} else {
				rows = append(rows, []any{r})
			}
		}
		header := false
		switch h := do["sourceHeader"].(type) {
		case bool:
			header = h
		case float64:
			header = h > 0
		default:
			if len(dims) == 0 && len(rows) > 0 {
				header = true
				for _, c := range rows[0] {
					if c == nil {
						continue
					}
					if _, ok := c.(string); !ok {
						header = false
						break
					}
				}
			}
		}
		if header && len(rows) > 0 {
			if len(dims) == 0 {
				for _, c := range rows[0] {
					dims = append(dims, toStr(c))
				}
			}
			rows = rows[1:]
		}
		ds.dims = dims
		ds.rows = rows
	case map[string]any:
		// 按列存放：{维度: [值...]}
		if len(dims) == 0 {
			for k := range s {
				dims = append(dims, k)
			}
			sort.Strings(dims)
		}
		n := 0
		for _, k := range dims {
			n = max(n, len(asArr(s[k])))
		}
		for i := 0; i < n; i++ {
			row := make([]any, len(dims))
			for j, k := range dims {
				col := asArr(s[k])
				if i < len(col) {
					row[j] = col[i]
				}
			}
			ds.rows = append(ds.rows, row)
		}
		ds.dims = dims
	}
	if len(ds.dims) == 0 {
		cols := 0
		for _, r := range ds.rows {
			cols = max(cols, len(r))
		}
		for i := 0; i < cols; i++ {
			ds.dims = append(ds.dims, "")
		}
	}
	return ds
}

// ---------- 系列与数据项 ----------

// item 是一个数据项。vals 是按坐标解析好的数值（缺失为 NaN），raw 是原始值（提示与模板用）。
type item struct {
	name     string
	vals     []float64
	raw      []any
	style    obj // itemStyle
	label    obj // 数据项自己的 label
	opt      obj // 数据项对象原样
	children []*item
	color    string // 解析后的颜色（层级图等用）
	depth    int
}

func (it *item) val(i int) float64 {
	if it == nil || i < 0 || i >= len(it.vals) {
		return math.NaN()
	}
	return it.vals[i]
}

type series struct {
	idx    int
	typ    string // 规范后的类型（effectScatter → scatter，pictorialBar → bar）
	raw    string // 原始类型
	name   string
	opt    obj
	items  []*item
	dims   []string // 维度名（dataset 来的）
	coord  string   // cartesian | radar | polar | none | gl | calendar
	xi     int      // xAxisIndex
	yi     int      // yAxisIndex
	stack  string
	nf     numFmt // lemi_format
	tipTpl string // tooltip.valueFormatter（字符串模板）
	// 桑基图
	links []*link
	// 不支持
	unsupported bool
}

type link struct {
	source, target string
	value          float64
	opt            obj
}

var cartesianTypes = map[string]bool{"bar": true, "line": true, "scatter": true, "heatmap": true, "boxplot": true, "candlestick": true}
var glTypes = map[string]bool{"bar3D": true, "scatter3D": true, "surface": true, "line3D": true}

func normType(t string) string {
	switch t {
	case "effectScatter":
		return "scatter"
	case "pictorialBar":
		return "bar"
	case "k":
		return "candlestick"
	}
	return t
}

// numOrNaN 把单元格转成数值，转不了为 NaN（'-' 与空值都算缺失）。
func numOrNaN(v any) float64 {
	if m := asObj(v); m != nil {
		v = m["value"]
	}
	if f, ok := toNum(v); ok {
		return f
	}
	return math.NaN()
}

// valueOf 取数据项的 value：对象取 value 字段，其余原样。
func valueOf(d any) (any, obj) {
	if m := asObj(d); m != nil {
		return m["value"], m
	}
	return d, nil
}

// encodeDims 把 encode 的某个键解析成维度下标数组。
func encodeDims(enc obj, key string, ds *dataset) []int {
	v, ok := enc[key]
	if !ok || v == nil {
		return nil
	}
	var out []int
	for _, e := range asListAny(v) {
		if i := ds.dimIndex(e); i >= 0 {
			out = append(out, i)
		}
	}
	return out
}

func asListAny(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return []any{v}
}

func cellAt(row []any, i int) any {
	if i < 0 || i >= len(row) {
		return nil
	}
	return row[i]
}
