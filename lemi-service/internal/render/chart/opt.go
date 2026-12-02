package chart

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// option 来自 JSON（服务端已清洗），这里的取值函数一律防御性：类型不对就当没写，绝不 panic。

type obj = map[string]any

func asObj(v any) obj {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// asList 把数组原样返回；单个对象包成一项的数组（ECharts 允许 xAxis、series 等写成对象或数组）。
func asList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		return []any{x}
	}
	return nil
}

// asArr 只认数组。
func asArr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func get(o obj, path ...string) any {
	var cur any = o
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

func getObj(o obj, path ...string) obj { return asObj(get(o, path...)) }

func toNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" || s == "-" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func getNum(o obj, def float64, path ...string) float64 {
	if f, ok := toNum(get(o, path...)); ok {
		return f
	}
	return def
}

func getStr(o obj, def string, path ...string) string {
	switch x := get(o, path...).(type) {
	case string:
		return x
	case float64:
		return fmtPlain(x)
	}
	return def
}

func getBool(o obj, def bool, path ...string) bool {
	if b, ok := get(o, path...).(bool); ok {
		return b
	}
	return def
}

func has(o obj, path ...string) bool { return get(o, path...) != nil }

// toStr 把任意值转成显示文字。
func toStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return fmtPlain(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case map[string]any:
		if s, ok := x["value"]; ok {
			return toStr(s)
		}
		if s, ok := x["name"]; ok {
			return toStr(s)
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// length 解析长度：数字为像素、"10%" 相对 ref、数字字符串为像素；解析不了返回 def。
func length(v any, ref, def float64) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		s := strings.TrimSpace(x)
		if strings.HasSuffix(s, "%") {
			if f, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64); err == nil {
				return ref * f / 100
			}
			return def
		}
		if f, err := strconv.ParseFloat(strings.TrimSuffix(s, "px"), 64); err == nil {
			return f
		}
	}
	return def
}

// placeH 计算组件在水平方向的位置：left/right 可为像素、百分比、'left'/'center'/'right'。
// 返回组件左边 x；都没写时按 defAlign。
func placeH(o obj, total, size float64, defAlign string) float64 {
	if v, ok := o["left"]; ok && v != nil {
		switch s := v.(type) {
		case string:
			switch s {
			case "left":
				return 0
			case "center":
				return (total - size) / 2
			case "right":
				return total - size
			case "auto":
			default:
				return length(s, total, 0)
			}
		default:
			return length(v, total, 0)
		}
	}
	if v, ok := o["right"]; ok && v != nil {
		if s, ok := v.(string); ok && s == "auto" {
		} else {
			return total - size - length(v, total, 0)
		}
	}
	switch defAlign {
	case "center":
		return (total - size) / 2
	case "right":
		return total - size
	}
	return 0
}

// placeV 同 placeH，竖直方向（top/bottom，'top'/'middle'/'bottom'）。
func placeV(o obj, total, size float64, defAlign string) float64 {
	if v, ok := o["top"]; ok && v != nil {
		switch s := v.(type) {
		case string:
			switch s {
			case "top":
				return 0
			case "middle", "center":
				return (total - size) / 2
			case "bottom":
				return total - size
			case "auto":
			default:
				return length(s, total, 0)
			}
		default:
			return length(v, total, 0)
		}
	}
	if v, ok := o["bottom"]; ok && v != nil {
		if s, ok := v.(string); ok && s == "auto" {
		} else {
			return total - size - length(v, total, 0)
		}
	}
	switch defAlign {
	case "middle", "center":
		return (total - size) / 2
	case "bottom":
		return total - size
	}
	return 0
}

// pad 解析 padding（数字或 [上, 右, 下, 左] 等 CSS 写法）。
func pad(v any, def float64) [4]float64 {
	switch x := v.(type) {
	case float64:
		return [4]float64{x, x, x, x}
	case []any:
		var n []float64
		for _, e := range x {
			if f, ok := toNum(e); ok {
				n = append(n, f)
			}
		}
		switch len(n) {
		case 1:
			return [4]float64{n[0], n[0], n[0], n[0]}
		case 2:
			return [4]float64{n[0], n[1], n[0], n[1]}
		case 3:
			return [4]float64{n[0], n[1], n[2], n[1]}
		case 4:
			return [4]float64{n[0], n[1], n[2], n[3]}
		}
	}
	return [4]float64{def, def, def, def}
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// dashOf 把 lineStyle.type（'solid' / 'dashed' / 'dotted' / 数组）转成虚线数组。
func dashOf(v any, width float64) []float64 {
	if width <= 0 {
		width = 1
	}
	switch x := v.(type) {
	case string:
		switch x {
		case "dashed":
			return []float64{max(4, width*4), max(4, width*4)}
		case "dotted":
			return []float64{max(1, width), max(2, width*2)}
		}
	case []any:
		var out []float64
		for _, e := range x {
			if f, ok := toNum(e); ok && f >= 0 {
				out = append(out, f)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}
