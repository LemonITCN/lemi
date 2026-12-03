package chart

import (
	"math"
	"time"
)

// niceNum 与 ECharts numberUtil.nice 相同：把数值取到 1、2、3、5、10 乘 10 的整数次幂。
func niceNum(v float64, round bool) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 1
	}
	exp := math.Floor(math.Log10(v))
	exp10 := math.Pow(10, exp)
	f := v / exp10
	var nf float64
	if round {
		switch {
		case f < 1.5:
			nf = 1
		case f < 2.5:
			nf = 2
		case f < 4:
			nf = 3
		case f < 7:
			nf = 5
		default:
			nf = 10
		}
	} else {
		switch {
		case f < 1:
			nf = 1
		case f < 2:
			nf = 2
		case f < 3:
			nf = 3
		case f < 5:
			nf = 5
		default:
			nf = 10
		}
	}
	out := nf * exp10
	if exp < 0 {
		p := math.Pow(10, -exp)
		out = math.Round(out*p) / p
	}
	return out
}

// intervalPrecision 返回刻度间隔需要的小数位数。
func intervalPrecision(iv float64) int {
	if iv <= 0 {
		return 0
	}
	p := -int(math.Floor(math.Log10(iv))) + 1
	// 间隔本身的小数位（例如 2.5）
	p = max(p, precisionOf(roundTo(iv, 12)))
	if p < 0 {
		return 0
	}
	return min(p, 12)
}

func roundTo(v float64, prec int) float64 {
	if prec < 0 {
		prec = 0
	}
	p := math.Pow(10, float64(prec))
	return math.Round(v*p) / p
}

// tickSet 是一根数值轴的刻度：范围、间隔、刻度值与小数位。
type tickSet struct {
	min, max float64
	interval float64
	vals     []float64
	prec     int
}

// valueTicks 按 ECharts 的 IntervalScale 算刻度：间隔取 nice(跨度/分段数)，范围扩到间隔的整数倍（固定的端点不扩）。
func valueTicks(dmin, dmax float64, split int, fixMin, fixMax bool, minInterval, maxInterval float64) tickSet {
	if split <= 0 {
		split = 5
	}
	if math.IsNaN(dmin) || math.IsNaN(dmax) || math.IsInf(dmin, 0) || math.IsInf(dmax, 0) {
		dmin, dmax = 0, 1
	}
	if dmin > dmax {
		dmin, dmax = dmax, dmin
	}
	if dmin == dmax {
		if dmin != 0 {
			e := math.Abs(dmin)
			if !fixMax {
				dmax += e / 2
			}
			if !fixMin {
				dmin -= e / 2
			}
		} else {
			if !fixMax {
				dmax = 1
			} else if !fixMin {
				dmin = -1
			}
		}
	}
	if dmin == dmax {
		dmax = dmin + 1
	}
	span := dmax - dmin
	iv := niceNum(span/float64(split), true)
	if minInterval > 0 && iv < minInterval {
		iv = minInterval
	}
	if maxInterval > 0 && iv > maxInterval {
		iv = maxInterval
	}
	prec := intervalPrecision(iv)
	if !fixMin {
		dmin = roundTo(math.Floor(dmin/iv)*iv, prec)
	}
	if !fixMax {
		dmax = roundTo(math.Ceil(dmax/iv)*iv, prec)
	}
	ts := tickSet{min: dmin, max: dmax, interval: iv, prec: prec}
	start := roundTo(math.Ceil(dmin/iv)*iv, prec)
	if start-dmin > 1e-9*math.Max(1, math.Abs(dmin)) {
		ts.vals = append(ts.vals, dmin)
	}
	for v, n := start, 0; v <= dmax+iv*1e-9 && n < 1000; v, n = roundTo(v+iv, prec), n+1 {
		ts.vals = append(ts.vals, v)
	}
	if last := ts.vals[len(ts.vals)-1]; dmax-last > iv*1e-9 {
		ts.vals = append(ts.vals, dmax)
	}
	return ts
}

// logTicks 对数轴刻度：底数 base 的整数次幂；值不大于 0 的数据忽略。
func logTicks(dmin, dmax, base float64, split int) tickSet {
	if base <= 1 {
		base = 10
	}
	if dmin <= 0 {
		dmin = 1
	}
	if dmax <= 0 || dmax < dmin {
		dmax = dmin * base
	}
	lmin := math.Floor(math.Log(dmin)/math.Log(base) + 1e-9)
	lmax := math.Ceil(math.Log(dmax)/math.Log(base) - 1e-9)
	if lmax <= lmin {
		lmax = lmin + 1
	}
	step := 1.0
	if split <= 0 {
		split = 5
	}
	if n := lmax - lmin; n > float64(split)*1.5 {
		step = math.Ceil(n / float64(split))
	}
	ts := tickSet{min: math.Pow(base, lmin), max: math.Pow(base, lmax), interval: step}
	for e := lmin; e <= lmax+1e-9; e += step {
		ts.vals = append(ts.vals, math.Pow(base, e))
	}
	return ts
}

// ---------- 时间刻度 ----------

const (
	msSecond = 1000.0
	msMinute = 60 * msSecond
	msHour   = 60 * msMinute
	msDay    = 24 * msHour
	msMonth  = 30 * msDay
	msYear   = 365 * msDay
)

type timeStep struct {
	ms    float64 // 近似毫秒数（选间隔用）
	unit  int     // 级别
	count int     // 该级别的倍数
}

var timeSteps = []timeStep{
	{1, lvMilli, 1}, {10, lvMilli, 10}, {100, lvMilli, 100}, {250, lvMilli, 250}, {500, lvMilli, 500},
	{msSecond, lvSecond, 1}, {2 * msSecond, lvSecond, 2}, {5 * msSecond, lvSecond, 5}, {10 * msSecond, lvSecond, 10},
	{15 * msSecond, lvSecond, 15}, {30 * msSecond, lvSecond, 30},
	{msMinute, lvMinute, 1}, {2 * msMinute, lvMinute, 2}, {5 * msMinute, lvMinute, 5}, {10 * msMinute, lvMinute, 10},
	{15 * msMinute, lvMinute, 15}, {30 * msMinute, lvMinute, 30},
	{msHour, lvHour, 1}, {2 * msHour, lvHour, 2}, {3 * msHour, lvHour, 3}, {6 * msHour, lvHour, 6}, {12 * msHour, lvHour, 12},
	{msDay, lvDay, 1}, {2 * msDay, lvDay, 2}, {7 * msDay, lvDay, 7}, {14 * msDay, lvDay, 14},
	{msMonth, lvMonth, 1}, {2 * msMonth, lvMonth, 2}, {3 * msMonth, lvMonth, 3}, {6 * msMonth, lvMonth, 6},
	{msYear, lvYear, 1},
}

// timeTick 是时间轴上的一个刻度。
type timeTick struct {
	v        float64
	boundary bool // 是上一级的边界（跨天、跨年等）
}

// timeTicks 按目标刻度数选间隔（秒、分、时、天、月、年自适应），刻度对齐到日历边界。返回刻度与级别。
func timeTicks(dmin, dmax float64, target int) ([]timeTick, int) {
	if target < 2 {
		target = 2
	}
	span := dmax - dmin
	if span <= 0 {
		return []timeTick{{v: dmin}}, lvDay
	}
	approx := span / float64(target)
	st := timeSteps[len(timeSteps)-1]
	found := false
	for _, s := range timeSteps {
		if s.ms >= approx {
			st, found = s, true
			break
		}
	}
	var out []timeTick
	if !found {
		// 多年：按 nice 的年数
		years := niceNum(approx/msYear, true)
		if years < 1 {
			years = 1
		}
		t0 := msTime(dmin)
		y := int(math.Ceil(float64(t0.Year())/years) * years)
		if float64(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()) < dmin {
			y += int(years)
		}
		for n := 0; n < 500; n++ {
			v := float64(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli())
			if v > dmax {
				break
			}
			out = append(out, timeTick{v: v})
			y += int(years)
		}
		return out, lvYear
	}
	t0 := msTime(dmin)
	var cur time.Time
	switch st.unit {
	case lvYear:
		cur = time.Date(t0.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	case lvMonth:
		m := (int(t0.Month())-1)/st.count*st.count + 1
		cur = time.Date(t0.Year(), time.Month(m), 1, 0, 0, 0, 0, time.UTC)
	case lvDay:
		cur = time.Date(t0.Year(), t0.Month(), t0.Day(), 0, 0, 0, 0, time.UTC)
		if st.count > 1 && st.count < 7 {
			d := (t0.Day()-1)/st.count*st.count + 1
			cur = time.Date(t0.Year(), t0.Month(), d, 0, 0, 0, 0, time.UTC)
		}
	case lvHour:
		h := t0.Hour() / st.count * st.count
		cur = time.Date(t0.Year(), t0.Month(), t0.Day(), h, 0, 0, 0, time.UTC)
	case lvMinute:
		m := t0.Minute() / st.count * st.count
		cur = time.Date(t0.Year(), t0.Month(), t0.Day(), t0.Hour(), m, 0, 0, time.UTC)
	case lvSecond:
		s := t0.Second() / st.count * st.count
		cur = time.Date(t0.Year(), t0.Month(), t0.Day(), t0.Hour(), t0.Minute(), s, 0, time.UTC)
	default:
		cur = time.UnixMilli(int64(math.Floor(dmin/float64(st.count)) * float64(st.count))).UTC()
	}
	prev := time.Time{}
	for n := 0; n < 2000; n++ {
		v := float64(cur.UnixMilli())
		if v > dmax+1e-6 {
			break
		}
		if v >= dmin-1e-6 {
			b := false
			if !prev.IsZero() || n == 0 {
				switch st.unit {
				case lvHour, lvMinute, lvSecond, lvMilli:
					b = cur.Hour() == 0 && cur.Minute() == 0 && cur.Second() == 0 && cur.Nanosecond() == 0
				case lvDay:
					b = cur.Month() == time.January && cur.Day() == 1
				case lvMonth:
					b = cur.Month() == time.January
				}
			}
			out = append(out, timeTick{v: v, boundary: b})
			prev = cur
		}
		switch st.unit {
		case lvYear:
			cur = cur.AddDate(st.count, 0, 0)
		case lvMonth:
			cur = cur.AddDate(0, st.count, 0)
		case lvDay:
			next := cur.AddDate(0, 0, st.count)
			// 2、3 天的间隔每月重新从 1 号对齐，避免月底出现挤在一起的刻度
			if st.count > 1 && st.count < 7 && next.Month() != cur.Month() {
				next = time.Date(next.Year(), next.Month(), 1, 0, 0, 0, 0, time.UTC)
			}
			cur = next
		case lvHour:
			cur = cur.Add(time.Duration(st.count) * time.Hour)
		case lvMinute:
			cur = cur.Add(time.Duration(st.count) * time.Minute)
		case lvSecond:
			cur = cur.Add(time.Duration(st.count) * time.Second)
		default:
			cur = cur.Add(time.Duration(st.count) * time.Millisecond)
		}
	}
	return out, st.unit
}

// singleTimeHalfSpan 时间轴上只有一个时刻（且没有 min / max、dataZoom 给出范围）时，以它为中心展开的半宽，按时刻的精度取：
// 带毫秒的 ±1 秒，到秒的 ±1 分钟，到分钟（或整点）的 ±30 分钟，只有日期（零点）的 ±12 小时；不再一律展开成一整天。
func singleTimeHalfSpan(ms float64) float64 {
	t := msTime(ms)
	switch {
	case t.Nanosecond() != 0:
		return msSecond
	case t.Second() != 0:
		return msMinute
	case t.Hour() != 0 || t.Minute() != 0:
		return 30 * msMinute
	}
	return msDay / 2
}
