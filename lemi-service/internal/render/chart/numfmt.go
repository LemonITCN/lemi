package chart

import (
	"math"
	"strings"
)

// numFmt 是数值格式：Lemi 对 ECharts 的扩展 lemi_format，可写在坐标轴（xAxis / yAxis）、系列（series）与 tooltip 上，
// 写法是字符串（"bytes"）或对象（{"type": "bytes", "decimals": 1, "suffix": "/s"}）。监控曲线与健康检查延迟曲线用它。
// 单个值（提示、数据标签、标记）的写法与网页版 lemi-console 监控页的 formatBytes / formatRate / formatMs / formatCompact /
// 百分比完全一致；坐标轴刻度则整根轴用同一个单位（按轴上最大的绝对值选），刻度落在该单位的整齐数上。
type numFmt struct {
	kind     string // bytes | bytes_rate | percent | duration_ms | number | compact | ops；空 = 默认（千分位，去掉浮点噪声）
	decimals int    // 固定小数位；< 0 = 自动
	suffix   string // 追加在最后（单位之后）
}

var noFmt = numFmt{decimals: -1}

func parseNumFmt(v any) numFmt {
	f := numFmt{decimals: -1}
	switch x := v.(type) {
	case string:
		f.kind = fmtKind(x)
	case map[string]any:
		f.kind = fmtKind(getStr(x, "", "type"))
		f.suffix = getStr(x, "", "suffix")
		if d, ok := toNum(x["decimals"]); ok && d >= 0 {
			f.decimals = int(math.Min(d, 10))
		}
	}
	return f
}

func fmtKind(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "bytes", "byte", "size":
		return "bytes"
	case "bytes_rate", "bytes/s", "byte_rate":
		return "bytes_rate"
	case "percent", "%", "pct":
		return "percent"
	case "duration_ms", "duration", "ms", "latency":
		return "duration_ms"
	case "number", "num":
		return "number"
	case "compact", "short":
		return "compact"
	case "ops", "per_second", "rate", "qps":
		return "ops"
	}
	return ""
}

func (f numFmt) set() bool { return f.kind != "" || f.decimals >= 0 || f.suffix != "" }

// toFixed 与 JavaScript 的 Number.prototype.toFixed 一致（四舍五入，远离零）。
func toFixed(v float64, n int) string {
	n = max(0, min(n, 12))
	p := math.Pow(10, float64(n))
	r := math.Round(v*p) / p
	return fmtFixedPlain(r, n)
}

func fmtFixedPlain(v float64, n int) string {
	s := fmtFixed(v, n) // 带千分位
	return strings.ReplaceAll(s, ",", "")
}

// one 格式化单个值（提示、数据标签、标记线与标记点）。
func (f numFmt) one(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "-"
	}
	var s string
	switch f.kind {
	case "bytes":
		s = fmtBytes(v, f.decimals, false)
	case "bytes_rate":
		s = fmtBytes(v, f.decimals, true)
	case "percent":
		s = fmtPercent(v, f.decimals)
	case "duration_ms":
		s = fmtDurationMS(v, f.decimals)
	case "compact":
		s = fmtCompact(v, f.decimals)
	case "ops":
		s = fmtCompact(v, f.decimals) + "/s"
	case "number":
		if f.decimals >= 0 {
			s = fmtFixed(v, f.decimals)
		} else {
			s = fmtNum(roundTo(v, 2))
		}
	default:
		if f.decimals >= 0 {
			s = fmtFixed(v, f.decimals)
		} else {
			s = fmtNum(v)
		}
	}
	return s + f.suffix
}

var byteUnits = []string{"B", "KB", "MB", "GB", "TB"}

// fmtBytes 同网页版 formatBytes（1024 进位；B 原样，其余小于 10 保留 1 位小数）与 formatRate（B/s 取整）。
func fmtBytes(v float64, dec int, rate bool) string {
	i := 0
	x := v
	for math.Abs(x) >= 1024 && i < len(byteUnits)-1 {
		x /= 1024
		i++
	}
	var num string
	switch {
	case i == 0 && rate:
		num = toFixed(x, 0)
	case i == 0:
		num = fmtPlain(x)
	default:
		d := 0
		if math.Abs(x) < 10 {
			d = 1
		}
		if dec >= 0 {
			d = dec
		}
		num = toFixed(x, d)
	}
	u := byteUnits[i]
	if rate {
		u += "/s"
	}
	return num + " " + u
}

// fmtPercent 同网页版监控页的百分比：小于 10 且有小数时保留 1 位，否则保留到 0.1。值本身是百分数（12.5 表示 12.5%）。
func fmtPercent(v float64, dec int) string {
	if dec >= 0 {
		return toFixed(v, dec) + "%"
	}
	if math.Abs(v) < 10 && v != math.Trunc(v) {
		return toFixed(v, 1) + "%"
	}
	return fmtPlain(math.Round(v*10)/10) + "%"
}

// fmtDurationMS 同网页版 formatMs：850 ms / 1.20 s / 3.5 min / 2.1 h。
func fmtDurationMS(ms float64, dec int) string {
	pick := func(auto int) int {
		if dec >= 0 {
			return dec
		}
		return auto
	}
	switch {
	case ms < 1:
		if ms == 0 {
			return "0 ms"
		}
		return toFixed(ms, pick(2)) + " ms"
	case ms < 1000:
		if ms < 10 {
			return toFixed(ms, pick(1)) + " ms"
		}
		return toFixed(ms, pick(0)) + " ms"
	}
	s := ms / 1000
	switch {
	case s < 60:
		if s < 10 {
			return toFixed(s, pick(2)) + " s"
		}
		return toFixed(s, pick(1)) + " s"
	case s < 3600:
		return toFixed(s/60, pick(1)) + " min"
	}
	return toFixed(s/3600, pick(1)) + " h"
}

// fmtCompact 同网页版 formatCompact：1,284 → 1.3K、4.2M（千进位 K、M、B、T）。
func fmtCompact(v float64, dec int) string {
	digits := 1
	if dec >= 0 {
		digits = dec
	}
	a := math.Abs(v)
	if a < 1000 {
		if a < 10 && a != math.Trunc(a) {
			return toFixed(v, digits)
		}
		return fmtPlain(math.Round(v*10) / 10)
	}
	units := []string{"K", "M", "B", "T"}
	x := v
	i := -1
	for math.Abs(x) >= 1000 && i < len(units)-1 {
		x /= 1000
		i++
	}
	if math.Abs(x) < 10 {
		return toFixed(x, digits) + units[i]
	}
	return fmtPlain(math.Round(x)) + units[i]
}

// axisUnit 按轴上最大的绝对值给整根轴选一个单位：返回换算系数与单位文字（含前导空格）。
func (f numFmt) axisUnit(absMax float64) (float64, string) {
	switch f.kind {
	case "bytes", "bytes_rate":
		i := 0
		for absMax >= 1024 && i < len(byteUnits)-1 {
			absMax /= 1024
			i++
		}
		u := " " + byteUnits[i]
		if f.kind == "bytes_rate" {
			u += "/s"
		}
		return math.Pow(1024, float64(i)), u
	case "compact", "ops":
		units := []string{"", "K", "M", "B", "T"}
		i := 0
		for absMax >= 1000 && i < len(units)-1 {
			absMax /= 1000
			i++
		}
		u := units[i]
		if f.kind == "ops" {
			u += "/s"
		}
		return math.Pow(1000, float64(i)), u
	case "duration_ms":
		switch {
		case absMax >= 3600000:
			return 3600000, " h"
		case absMax >= 60000:
			return 60000, " min"
		case absMax >= 1000:
			return 1000, " s"
		}
		return 1, " ms"
	case "percent":
		return 1, "%"
	}
	return 1, ""
}

// axisLabel 坐标轴刻度文字：值换算到轴的单位，按刻度间隔的小数位（或 decimals）保留小数，整根轴一致（0.5 GB、1.0 GB、1.5 GB）；
// 0 刻度只写 0（不带 K/s、GB 这类单位，也不补小数），百分比写 0%。
func (f numFmt) axisLabel(v, scale float64, unit string, prec int) string {
	if scale == 0 {
		scale = 1
	}
	x := v / scale
	if math.Abs(x) < 1e-12 {
		if f.kind == "percent" {
			return "0%" + f.suffix
		}
		return "0"
	}
	d := prec
	if f.decimals >= 0 {
		d = f.decimals
	}
	return fmtFixed(x, d) + unit + f.suffix
}

// ---------- 渲染时取格式 ----------

// valFmt 取数值格式：系列的 lemi_format 优先；提示里其次是 tooltip 的；再其次是值轴的；都没有用默认。
func (r *renderer) valFmt(s *series, a *axis, forTip bool) numFmt {
	if s != nil && s.nf.set() {
		return s.nf
	}
	if forTip && r.c.tipNF.set() {
		return r.c.tipNF
	}
	if a != nil && a.def != nil && a.def.nf.set() {
		return a.def.nf
	}
	return noFmt
}

// tipVal 提示里的数值文字：按数值格式，再套 valueFormatter 模板（{value}）。
func (r *renderer) tipVal(s *series, a *axis, v float64) string {
	return r.tipTpl(s, r.valFmt(s, a, true).one(v))
}

// tipTpl 套用 valueFormatter 字符串模板：系列的 tooltip.valueFormatter 优先，其次顶层 tooltip.valueFormatter。
// 模板里写 {value}（也认 {c}）；空值（-）不套。
func (r *renderer) tipTpl(s *series, text string) string {
	tpl := ""
	if s != nil {
		tpl = s.tipTpl
	}
	if tpl == "" {
		tpl = r.c.tipTpl
	}
	if tpl == "" || text == "-" {
		return text
	}
	switch {
	case strings.Contains(tpl, "{value}"):
		return strings.ReplaceAll(tpl, "{value}", text)
	case strings.Contains(tpl, "{c}"):
		return strings.ReplaceAll(tpl, "{c}", text)
	}
	return text
}

// labelVal 数据标签里的数值文字（模板的 {c}）。
func (r *renderer) labelVal(s *series, a *axis, v float64) string {
	return r.valFmt(s, a, false).one(v)
}

// markVal 标记线、标记点的数值文字：没有数值格式时保留两位小数（与原来一致）。
func (r *renderer) markVal(s *series, a *axis, v float64) string {
	f := r.valFmt(s, a, false)
	if !f.set() {
		return fmtNum(roundTo(v, 2))
	}
	return f.one(v)
}
