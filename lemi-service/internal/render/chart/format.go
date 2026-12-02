package chart

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// fmtPlain 把数值转成去掉浮点噪声的文字（0.1+0.2 → 0.3），不加千分位。
func fmtPlain(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "-"
	}
	a := math.Abs(f)
	if a != 0 && (a >= 1e21 || a < 1e-9) {
		return strconv.FormatFloat(f, 'g', 6, 64)
	}
	// 保留 12 位有效数字去掉噪声
	s := strconv.FormatFloat(f, 'g', 12, 64)
	if strings.ContainsAny(s, "eE") {
		v, _ := strconv.ParseFloat(s, 64)
		s = strconv.FormatFloat(v, 'f', -1, 64)
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

// addCommas 给数字文字加千分位（只处理整数部分）。
func addCommas(s string) string {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	intPart, frac := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, frac = s[:i], s[i:]
	}
	if len(intPart) > 3 && !strings.ContainsAny(intPart, "eE") {
		var b strings.Builder
		pre := len(intPart) % 3
		if pre > 0 {
			b.WriteString(intPart[:pre])
		}
		for i := pre; i < len(intPart); i += 3 {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(intPart[i : i+3])
		}
		intPart = b.String()
	}
	if neg {
		return "-" + intPart + frac
	}
	return intPart + frac
}

// fmtNum 数值加千分位：1204 → 1,204。
func fmtNum(f float64) string { return addCommas(fmtPlain(f)) }

// fmtFixed 按固定小数位输出并加千分位（坐标轴刻度用）。
func fmtFixed(f float64, prec int) string {
	if prec < 0 {
		prec = 0
	}
	if prec > 12 {
		prec = 12
	}
	s := strconv.FormatFloat(f, 'f', prec, 64)
	if strings.HasPrefix(s, "-") && strings.Trim(s, "-0.") == "" {
		s = s[1:]
	}
	return addCommas(s)
}

// fmtValue 把数据值转成提示与标签里的文字：数值加千分位，空值为 -。
func fmtValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case float64:
		return fmtNum(x)
	case string:
		if f, ok := toNum(x); ok && looksNumeric(x) {
			return fmtNum(f)
		}
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = fmtValue(e)
		}
		return strings.Join(parts, ", ")
	}
	return toStr(v)
}

var numericRe = regexp.MustCompile(`^\s*[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?\s*$`)

func looksNumeric(s string) bool { return numericRe.MatchString(s) }

// precisionOf 返回数值的小数位数（最多 12）。
func precisionOf(f float64) int {
	if f == math.Trunc(f) {
		return 0
	}
	s := strconv.FormatFloat(math.Abs(f), 'f', -1, 64)
	i := strings.IndexByte(s, '.')
	if i < 0 {
		return 0
	}
	return min(len(s)-i-1, 12)
}

// ---------- 标签模板 ----------

// tplCtx 是标签/提示模板的变量：{a} 系列名、{b} 数据名、{c} 数值、{d} 百分比、{value}、{@维度名}、{@[下标]}。
type tplCtx struct {
	a, b, c, d string
	value      string
	dims       []string // 维度名
	vals       []any    // 维度值
}

var richOpenRe = regexp.MustCompile(`^\{[A-Za-z_][\w-]*\|`)
var varRe = regexp.MustCompile(`\{(@\[\d+\]|@[^{}]+|[a-e]|value|name)\}`)

// stripRich 去掉富文本标记 {样式名|文字}，只保留文字（文字里可以嵌套 {b} 等变量）。
func stripRich(s string) string {
	if !strings.Contains(s, "|") {
		return s
	}
	var b strings.Builder
	var stack []bool // true 表示富文本的开括号
	for i := 0; i < len(s); {
		switch s[i] {
		case '{':
			if m := richOpenRe.FindStringIndex(s[i:]); m != nil {
				stack = append(stack, true)
				i += m[1]
				continue
			}
			stack = append(stack, false)
		case '}':
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if top {
					i++
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// applyTpl 套用字符串模板（formatter）。富文本写法 {样式名|文字} 只保留文字。
func applyTpl(tpl string, c tplCtx) string {
	s := stripRich(tpl)
	s = varRe.ReplaceAllStringFunc(s, func(m string) string {
		key := m[1 : len(m)-1]
		switch key {
		case "a":
			return c.a
		case "b", "name":
			return c.b
		case "c":
			return c.c
		case "d":
			return c.d
		case "e":
			return ""
		case "value":
			if c.value != "" {
				return c.value
			}
			return c.c
		}
		if strings.HasPrefix(key, "@[") {
			i, err := strconv.Atoi(key[2 : len(key)-1])
			if err == nil && i >= 0 && i < len(c.vals) {
				return fmtValue(c.vals[i])
			}
			return "-"
		}
		if strings.HasPrefix(key, "@") {
			name := key[1:]
			for i, d := range c.dims {
				if d == name && i < len(c.vals) {
					return fmtValue(c.vals[i])
				}
			}
			return "-"
		}
		return m
	})
	return strings.ReplaceAll(s, "<br/>", "\n")
}

// ---------- 时间 ----------

// 时间一律按「墙上时间」处理：不带时区的文字按字面时间，带时区的取其字面时间（不换算），
// 数值按毫秒时间戳（UTC）。这样与数据库里存的日期时间文字一致，且结果与运行机器的时区无关。
var timeLayouts = []string{
	"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05 -0700", "2006-01-02 15:04", "2006-01-02T15:04",
	"2006-01-02", "2006/01/02 15:04:05", "2006/01/02 15:04", "2006/01/02", "2006-01", "2006/01", "2006.01.02",
	"20060102", "Jan 2, 2006", "2 Jan 2006",
}

func parseTime(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if len(s) == 4 {
			if y, err := strconv.Atoi(s); err == nil && y > 0 && y < 10000 {
				return float64(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()), true
			}
		}
		if looksNumeric(s) && len(s) != 8 {
			f, _ := strconv.ParseFloat(s, 64)
			return f, true
		}
		for _, l := range timeLayouts {
			if t, err := time.Parse(l, s); err == nil {
				wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
				return float64(wall.UnixMilli()), true
			}
		}
	}
	return 0, false
}

func msTime(ms float64) time.Time { return time.UnixMilli(int64(math.Round(ms))).UTC() }

// 时间刻度的级别。
const (
	lvMilli = iota
	lvSecond
	lvMinute
	lvHour
	lvDay
	lvMonth
	lvYear
)

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// fmtTimeTpl 套用 {yyyy}-{MM}-{dd} 一类的时间模板。
func fmtTimeTpl(tpl string, ms float64) string {
	t := msTime(ms)
	r := strings.NewReplacer(
		"{yyyy}", strconv.Itoa(t.Year()), "{yy}", pad2(t.Year()%100),
		"{MMMM}", t.Month().String(), "{MMM}", t.Month().String()[:3], "{MM}", pad2(int(t.Month())), "{M}", strconv.Itoa(int(t.Month())),
		"{dd}", pad2(t.Day()), "{d}", strconv.Itoa(t.Day()),
		"{HH}", pad2(t.Hour()), "{H}", strconv.Itoa(t.Hour()), "{hh}", pad2((t.Hour()+11)%12+1), "{h}", strconv.Itoa((t.Hour()+11)%12+1),
		"{mm}", pad2(t.Minute()), "{m}", strconv.Itoa(t.Minute()), "{ss}", pad2(t.Second()), "{s}", strconv.Itoa(t.Second()),
		"{SSS}", strconv.Itoa(t.Nanosecond()/1e6 + 1000)[1:], "{S}", strconv.Itoa(t.Nanosecond()/1e6),
		"{eeee}", t.Weekday().String(), "{ee}", t.Weekday().String()[:3], "{e}", strconv.Itoa(int(t.Weekday())),
		"{A}", map[bool]string{true: "PM", false: "AM"}[t.Hour() >= 12], "{a}", map[bool]string{true: "pm", false: "am"}[t.Hour() >= 12],
	)
	return r.Replace(tpl)
}

// fmtTimeLevel 按刻度级别输出时间文字；boundary 为真表示这是上一级的边界（例如跨天的第一个小时刻度），显示上一级的值。
func fmtTimeLevel(ms float64, lv int, boundary bool) string {
	t := msTime(ms)
	switch lv {
	case lvYear:
		return strconv.Itoa(t.Year())
	case lvMonth:
		if boundary || t.Month() == time.January {
			return strconv.Itoa(t.Year())
		}
		return strconv.Itoa(t.Year()) + "-" + pad2(int(t.Month()))
	case lvDay:
		if boundary && t.Month() == time.January && t.Day() == 1 {
			return strconv.Itoa(t.Year())
		}
		return pad2(int(t.Month())) + "-" + pad2(t.Day())
	case lvHour, lvMinute:
		if boundary && t.Hour() == 0 && t.Minute() == 0 {
			return pad2(int(t.Month())) + "-" + pad2(t.Day())
		}
		return pad2(t.Hour()) + ":" + pad2(t.Minute())
	case lvSecond:
		return pad2(t.Hour()) + ":" + pad2(t.Minute()) + ":" + pad2(t.Second())
	}
	return pad2(t.Minute()) + ":" + pad2(t.Second()) + "." + strconv.Itoa(t.Nanosecond()/1e6 + 1000)[1:]
}

// fmtTimeFull 提示框里的完整时间。
func fmtTimeFull(ms float64) string {
	t := msTime(ms)
	s := t.Format("2006-01-02")
	if t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 {
		s += " " + t.Format("15:04")
		if t.Second() != 0 {
			s += ":" + pad2(t.Second())
		}
	}
	return s
}
