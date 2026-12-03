package mermaid

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type gTask struct {
	name, id                      string
	section                       int
	crit, done, active, milestone bool
	startSpec, endSpec            string
	start, end                    time.Time
	ok                            bool
	no                            int
}

type gantt struct {
	dateFormat   string
	axisFormat   string
	tickInterval time.Duration
	tickUnit     string
	tickN        int
	weekends     bool
	excluded     map[string]bool
	inclusive    bool
	sections     []string
	tasks        []*gTask
	byID         map[string]*gTask
}

var (
	durRe   = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*(ms|s|m|h|d|w|M|y)$`)
	tickRe  = regexp.MustCompile(`^([1-9][0-9]*)\s*(millisecond|second|minute|hour|day|week|month)s?$`)
	afterRe = regexp.MustCompile(`^after\s+(.+)$`)
	untilRe = regexp.MustCompile(`^until\s+(\S+)$`)
)

func renderGantt(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	g := &gantt{dateFormat: "YYYY-MM-DD", axisFormat: "%Y-%m-%d", excluded: map[string]bool{}, byID: map[string]*gTask{}}
	section := -1
	title := ""
	for _, l := range lines[1:] {
		s := l.s
		word := strings.ToLower(firstWord(s))
		rest := strings.TrimSpace(s[len(firstWord(s)):])
		switch word {
		case "title":
			title = cleanLabel(rest)
			continue
		case "dateformat":
			g.dateFormat = rest
			continue
		case "axisformat":
			g.axisFormat = rest
			continue
		case "tickinterval":
			m := tickRe.FindStringSubmatch(rest)
			if m == nil {
				return nil, &Error{Line: l.no, Message: "tickInterval 写法应为 1day、2week、1month 等"}
			}
			g.tickN, _ = strconv.Atoi(m[1])
			g.tickUnit = m[2]
			continue
		case "excludes":
			for _, p := range strings.FieldsFunc(rest, func(r rune) bool { return r == ',' || r == ' ' }) {
				p = strings.ToLower(strings.TrimSpace(p))
				if p == "weekends" {
					g.weekends = true
				} else if t, ok := parseDate(g.dateFormat, p); ok {
					g.excluded[t.Format("2006-01-02")] = true
				}
			}
			continue
		case "inclusiveenddates":
			g.inclusive = true
			continue
		case "todaymarker", "weekday", "topaxis", "acctitle", "accdescr", "includes", "displaymode", "click":
			continue
		case "section":
			g.sections = append(g.sections, cleanLabel(rest))
			section = len(g.sections) - 1
			continue
		}
		name, meta, ok := strings.Cut(s, ":")
		if !ok {
			return nil, &Error{Line: l.no, Message: "任务写法应为 名称 : [crit, done, active, milestone,] [id,] 开始, 结束或时长"}
		}
		t := &gTask{name: cleanLabel(name), section: section, no: l.no}
		var items []string
		for _, p := range strings.Split(meta, ",") {
			if p = strings.TrimSpace(p); p != "" {
				items = append(items, p)
			}
		}
	tags:
		for len(items) > 0 {
			switch strings.ToLower(items[0]) {
			case "crit":
				t.crit = true
			case "done":
				t.done = true
			case "active":
				t.active = true
			case "milestone":
				t.milestone = true
			default:
				break tags
			}
			items = items[1:]
		}
		switch len(items) {
		case 0:
			return nil, &Error{Line: l.no, Message: "任务缺少时间"}
		case 1:
			t.endSpec = items[0]
		case 2:
			if g.isStart(items[0]) {
				t.startSpec, t.endSpec = items[0], items[1]
			} else {
				t.id, t.endSpec = items[0], items[1]
			}
		default:
			t.id, t.startSpec, t.endSpec = items[0], items[1], items[2]
		}
		if t.id != "" {
			g.byID[t.id] = t
		}
		if section < 0 {
			g.sections = append(g.sections, "")
			section = 0
			t.section = 0
		}
		g.tasks = append(g.tasks, t)
	}
	if len(g.tasks) == 0 {
		return nil, &Error{Line: lines[0].no, Message: "甘特图里没有任务"}
	}
	if err := g.resolve(); err != nil {
		return nil, err
	}
	if title != "" && c.title == "" {
		c.title = title
	}
	return g.render(c), nil
}

func (g *gantt) isStart(s string) bool {
	if afterRe.MatchString(s) {
		return true
	}
	_, ok := parseDate(g.dateFormat, s)
	return ok
}

// resolve 推算每个任务的起止（after 依赖可以引用后面的任务，多轮直到不再变化）。
func (g *gantt) resolve() *Error {
	for round := 0; round <= len(g.tasks); round++ {
		progress := false
		pending := 0
		for i, t := range g.tasks {
			if t.ok {
				continue
			}
			var start time.Time
			switch {
			case t.startSpec == "":
				if i == 0 {
					return &Error{Line: t.no, Message: "第一个任务缺少开始时间"}
				}
				prev := g.tasks[i-1]
				if !prev.ok {
					pending++
					continue
				}
				start = prev.end
			default:
				if m := afterRe.FindStringSubmatch(t.startSpec); m != nil {
					ready := true
					for _, id := range strings.Fields(m[1]) {
						dep, ok := g.byID[id]
						if !ok {
							return &Error{Line: t.no, Message: "找不到任务 " + id}
						}
						if !dep.ok {
							ready = false
							break
						}
						if dep.end.After(start) {
							start = dep.end
						}
					}
					if !ready {
						pending++
						continue
					}
				} else if d, ok := parseDate(g.dateFormat, t.startSpec); ok {
					start = d
				} else {
					return &Error{Line: t.no, Message: "开始时间不符合 dateFormat（" + g.dateFormat + "）：" + t.startSpec}
				}
			}
			end, err := g.endOf(t, start)
			if err != nil {
				return err
			}
			if end == nil {
				pending++
				continue
			}
			t.start, t.end, t.ok = start, *end, true
			progress = true
		}
		if pending == 0 {
			return nil
		}
		if !progress {
			for _, t := range g.tasks {
				if !t.ok {
					return &Error{Line: t.no, Message: "任务的依赖成环或无法推算"}
				}
			}
		}
	}
	return nil
}

func (g *gantt) endOf(t *gTask, start time.Time) (*time.Time, *Error) {
	spec := t.endSpec
	if m := untilRe.FindStringSubmatch(spec); m != nil {
		dep, ok := g.byID[m[1]]
		if !ok {
			return nil, &Error{Line: t.no, Message: "找不到任务 " + m[1]}
		}
		if !dep.ok {
			return nil, nil
		}
		e := dep.start
		return &e, nil
	}
	if m := durRe.FindStringSubmatch(spec); m != nil {
		v, _ := strconv.ParseFloat(m[1], 64)
		var e time.Time
		switch m[2] {
		case "ms":
			e = start.Add(time.Duration(v * float64(time.Millisecond)))
		case "s":
			e = start.Add(time.Duration(v * float64(time.Second)))
		case "m":
			e = start.Add(time.Duration(v * float64(time.Minute)))
		case "h":
			e = start.Add(time.Duration(v * float64(time.Hour)))
		case "d":
			e = start.Add(time.Duration(v * 24 * float64(time.Hour)))
		case "w":
			e = start.Add(time.Duration(v * 7 * 24 * float64(time.Hour)))
		case "M":
			e = start.AddDate(0, int(v), 0)
		case "y":
			e = start.AddDate(int(v), 0, 0)
		}
		e = g.skipExcluded(start, e)
		return &e, nil
	}
	if d, ok := parseDate(g.dateFormat, spec); ok {
		if g.inclusive {
			d = d.AddDate(0, 0, 1)
		}
		return &d, nil
	}
	return nil, &Error{Line: t.no, Message: "结束时间或时长不对：" + spec + "（时长写法如 3d、1w、5h）"}
}

func (g *gantt) isExcluded(t time.Time) bool {
	if g.weekends && (t.Weekday() == time.Saturday || t.Weekday() == time.Sunday) {
		return true
	}
	return g.excluded[t.Format("2006-01-02")]
}

// skipExcluded 时长跨过排除的日期时把结束时间往后顺延（与 Mermaid 相同）。
func (g *gantt) skipExcluded(start, end time.Time) time.Time {
	if !g.weekends && len(g.excluded) == 0 {
		return end
	}
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	for k := 0; k < 3660 && day.Before(end); k++ {
		if g.isExcluded(day) {
			end = end.AddDate(0, 0, 1)
		}
		day = day.AddDate(0, 0, 1)
	}
	return end
}

// parseDate 按 Moment.js 风格的 dateFormat（YYYY MM DD HH mm ss 等）解析日期，一律当 UTC。
func parseDate(format, s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	switch format {
	case "x":
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.UnixMilli(v).UTC(), true
		}
		return time.Time{}, false
	case "X":
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Unix(v, 0).UTC(), true
		}
		return time.Time{}, false
	}
	year, month, day, hour, min, sec, ms := 1970, 1, 1, 0, 0, 0, 0
	pm, hasAmPm := false, false
	i := 0
	tokens := []string{"YYYY", "SSS", "YY", "MM", "DD", "HH", "hh", "mm", "ss", "M", "D", "H", "h", "m", "s", "A", "a"}
	for f := 0; f < len(format); {
		tok := ""
		for _, t := range tokens {
			if strings.HasPrefix(format[f:], t) {
				tok = t
				break
			}
		}
		if tok == "" {
			if i >= len(s) || s[i] != format[f] {
				return time.Time{}, false
			}
			i++
			f++
			continue
		}
		f += len(tok)
		if tok == "A" || tok == "a" {
			if i+2 > len(s) {
				return time.Time{}, false
			}
			v := strings.ToLower(s[i : i+2])
			if v != "am" && v != "pm" {
				return time.Time{}, false
			}
			pm, hasAmPm = v == "pm", true
			i += 2
			continue
		}
		minD, maxD := 1, 2
		switch tok {
		case "YYYY":
			minD, maxD = 4, 4
		case "SSS":
			minD, maxD = 3, 3
		case "YY", "MM", "DD", "HH", "hh", "mm", "ss":
			minD, maxD = 2, 2
		}
		j := i
		for j < len(s) && j-i < maxD && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j-i < minD {
			return time.Time{}, false
		}
		v, _ := strconv.Atoi(s[i:j])
		i = j
		switch tok {
		case "YYYY":
			year = v
		case "YY":
			year = 2000 + v
			if v >= 69 {
				year = 1900 + v
			}
		case "MM", "M":
			month = v
		case "DD", "D":
			day = v
		case "HH", "H", "hh", "h":
			hour = v
		case "mm", "m":
			min = v
		case "ss", "s":
			sec = v
		case "SSS":
			ms = v
		}
	}
	if i != len(s) {
		return time.Time{}, false
	}
	if hasAmPm {
		if pm && hour < 12 {
			hour += 12
		} else if !pm && hour == 12 {
			hour = 0
		}
	}
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || min > 59 || sec > 60 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, hour, min, sec, ms*int(time.Millisecond), time.UTC)
	if t.Day() != day {
		return time.Time{}, false // 2 月 30 日之类
	}
	return t, true
}

var (
	monthShort = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	monthLong  = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	dayShort   = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	dayLong    = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
)

// strftime 按 D3 / C 的 % 格式输出（axisFormat）。
func strftime(f string, t time.Time) string {
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] != '%' || i+1 >= len(f) {
			b.WriteByte(f[i])
			continue
		}
		i++
		pad := true
		if f[i] == '-' && i+1 < len(f) {
			pad = false
			i++
		}
		two := func(v int) string {
			if pad {
				return fmt.Sprintf("%02d", v)
			}
			return strconv.Itoa(v)
		}
		switch f[i] {
		case 'Y':
			b.WriteString(strconv.Itoa(t.Year()))
		case 'y':
			b.WriteString(fmt.Sprintf("%02d", t.Year()%100))
		case 'm':
			b.WriteString(two(int(t.Month())))
		case 'd':
			b.WriteString(two(t.Day()))
		case 'e':
			b.WriteString(fmt.Sprintf("%2d", t.Day()))
		case 'H':
			b.WriteString(two(t.Hour()))
		case 'I':
			h := t.Hour() % 12
			if h == 0 {
				h = 12
			}
			b.WriteString(two(h))
		case 'M':
			b.WriteString(two(t.Minute()))
		case 'S':
			b.WriteString(two(t.Second()))
		case 'L':
			b.WriteString(fmt.Sprintf("%03d", t.Nanosecond()/1e6))
		case 'p':
			if t.Hour() < 12 {
				b.WriteString("AM")
			} else {
				b.WriteString("PM")
			}
		case 'b':
			b.WriteString(monthShort[t.Month()-1])
		case 'B':
			b.WriteString(monthLong[t.Month()-1])
		case 'a':
			b.WriteString(dayShort[t.Weekday()])
		case 'A':
			b.WriteString(dayLong[t.Weekday()])
		case 'j':
			b.WriteString(fmt.Sprintf("%03d", t.YearDay()))
		case 'U', 'W':
			_, w := t.ISOWeek()
			b.WriteString(two(w))
		case 'w':
			b.WriteString(strconv.Itoa(int(t.Weekday())))
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(f[i])
		}
	}
	return b.String()
}

type tickStep struct {
	unit string // ms s m h d w M y
	n    int
	dur  time.Duration // 近似时长（选步长用）
}

var tickSteps = []tickStep{
	{"s", 1, time.Second}, {"s", 5, 5 * time.Second}, {"s", 15, 15 * time.Second}, {"s", 30, 30 * time.Second},
	{"m", 1, time.Minute}, {"m", 5, 5 * time.Minute}, {"m", 15, 15 * time.Minute}, {"m", 30, 30 * time.Minute},
	{"h", 1, time.Hour}, {"h", 3, 3 * time.Hour}, {"h", 6, 6 * time.Hour}, {"h", 12, 12 * time.Hour},
	{"d", 1, 24 * time.Hour}, {"d", 2, 48 * time.Hour}, {"w", 1, 7 * 24 * time.Hour}, {"w", 2, 14 * 24 * time.Hour},
	{"M", 1, 30 * 24 * time.Hour}, {"M", 3, 91 * 24 * time.Hour}, {"M", 6, 182 * 24 * time.Hour}, {"y", 1, 365 * 24 * time.Hour},
}

// floorTick 把时间按步长对齐（周对齐到周一）。
func floorTick(t time.Time, st tickStep) time.Time {
	switch st.unit {
	case "s":
		return t.Truncate(time.Duration(st.n) * time.Second)
	case "m":
		return t.Truncate(time.Duration(st.n) * time.Minute)
	case "h":
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		return d.Add(time.Duration(t.Hour()/st.n*st.n) * time.Hour)
	case "d":
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	case "w":
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		off := (int(d.Weekday()) + 6) % 7
		return d.AddDate(0, 0, -off)
	case "M":
		m := (int(t.Month()) - 1) / st.n * st.n
		return time.Date(t.Year(), time.Month(m+1), 1, 0, 0, 0, 0, time.UTC)
	case "y":
		return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return t
}

func nextTick(t time.Time, st tickStep) time.Time {
	switch st.unit {
	case "s":
		return t.Add(time.Duration(st.n) * time.Second)
	case "m":
		return t.Add(time.Duration(st.n) * time.Minute)
	case "h":
		return t.Add(time.Duration(st.n) * time.Hour)
	case "d":
		return t.AddDate(0, 0, st.n)
	case "w":
		return t.AddDate(0, 0, 7*st.n)
	case "M":
		return t.AddDate(0, st.n, 0)
	case "y":
		return t.AddDate(st.n, 0, 0)
	}
	return t.Add(24 * time.Hour)
}

func (g *gantt) render(c *ctx) *scene.Scene {
	th := c.th
	d := th.Diagram
	m := th.M
	fs := scene.Font{Size: 12}
	fsec := scene.Font{Size: 13, Bold: true}
	width := 800.0
	if c.maxW > 0 {
		width = math.Max(c.maxW-2*margin, 300)
	}
	leftW := 0.0
	for _, s := range g.sections {
		leftW = math.Max(leftW, m.Width(s, fsec))
	}
	if leftW > 0 {
		leftW = math.Min(leftW+24, width*0.3)
	}
	x0 := leftW
	tmin, tmax := g.tasks[0].start, g.tasks[0].end
	for _, t := range g.tasks {
		if t.start.Before(tmin) {
			tmin = t.start
		}
		if t.end.After(tmax) {
			tmax = t.end
		}
	}
	if !tmax.After(tmin) {
		tmax = tmin.Add(24 * time.Hour)
	}
	// 右侧留出最后一个刻度文字的一半
	chartW := width - leftW - m.Width(strftime(g.axisFormat, tmax), fs)/2 - 4
	span := tmax.Sub(tmin).Seconds()
	xOf := func(t time.Time) float64 { return x0 + t.Sub(tmin).Seconds()/span*chartW }
	const rowH, barH = 28.0, 20.0
	// 各任务按分组排
	type row struct {
		t *gTask
		y float64
	}
	var rows []row
	y := 0.0
	secTop := make([]float64, len(g.sections))
	secBot := make([]float64, len(g.sections))
	for si := range g.sections {
		secTop[si] = y
		for _, t := range g.tasks {
			if t.section == si {
				rows = append(rows, row{t, y})
				y += rowH
			}
		}
		secBot[si] = y
	}
	chartH := y
	b := scene.New(0, 0, "")
	// 分组底色
	for si, s := range g.sections {
		if secBot[si] <= secTop[si] {
			continue
		}
		fill := scene.Alpha(d.NodeStroke, 0.10)
		if si%2 == 1 {
			fill = scene.Alpha(d.NodeStroke, 0.035)
		}
		b.Add(&scene.Rect{X: 0, Y: secTop[si], W: width, H: secBot[si] - secTop[si], Fill: fill})
		if s != "" {
			b.Add(&scene.Text{X: 8, Y: (secTop[si] + secBot[si]) / 2, S: s, Size: 13, Weight: 700, Color: d.NodeText, Baseline: "middle", MaxW: leftW - 12})
		}
	}
	// 排除的周末
	if g.weekends && tmax.Sub(tmin) <= 200*24*time.Hour {
		day := floorTick(tmin, tickStep{unit: "d", n: 1})
		for day.Before(tmax) {
			if g.isExcluded(day) {
				a := math.Max(xOf(day), x0)
				e := math.Min(xOf(day.AddDate(0, 0, 1)), x0+chartW)
				if e > a {
					b.Add(&scene.Rect{X: a, Y: 0, W: e - a, H: chartH, Fill: scene.Alpha(d.Muted, 0.12)})
				}
			}
			day = day.AddDate(0, 0, 1)
		}
	}
	// 刻度
	sample := strftime(g.axisFormat, tmax)
	minGap := m.Width(sample, fs) + 16
	var st tickStep
	if g.tickN > 0 {
		unitMap := map[string]string{"millisecond": "s", "second": "s", "minute": "m", "hour": "h", "day": "d", "week": "w", "month": "M"}
		st = tickStep{unit: unitMap[g.tickUnit], n: g.tickN}
	} else {
		st = tickSteps[len(tickSteps)-1]
		for _, cand := range tickSteps {
			if cand.dur.Seconds()/span*chartW >= minGap {
				st = cand
				break
			}
		}
	}
	axisY := chartH + 4
	count := 0
	for t := floorTick(tmin, st); !t.After(tmax) && count < 400; t = nextTick(t, st) {
		count++
		if t.Before(tmin) {
			continue
		}
		x := xOf(t)
		b.Add(&scene.Line{X1: x, Y1: 0, X2: x, Y2: chartH, Stroke: d.Grid, SW: 1})
		b.Add(&scene.Line{X1: x, Y1: axisY, X2: x, Y2: axisY + 5, Stroke: d.Muted, SW: 1})
		b.Add(&scene.Text{X: x, Y: axisY + 8, S: strftime(g.axisFormat, t), Size: 11, Color: d.Muted, Anchor: "middle", Baseline: "top"})
	}
	b.Add(&scene.Line{X1: x0, Y1: axisY, X2: x0 + chartW, Y2: axisY, Stroke: d.Muted, SW: 1})
	// 任务
	base := th.SeriesColor(0)
	for _, r := range rows {
		t := r.t
		fill := scene.Mix(base, th.Bg, 0.15)
		stroke := scene.Mix(base, "#000000", 0.25)
		tc := scene.Contrast(fill, "#333333", "#ffffff")
		switch {
		case t.done && t.crit:
			fill, stroke = scene.Mix(th.Danger, "#888888", 0.6), th.Danger
		case t.done:
			fill, stroke = scene.Mix(d.Muted, th.Bg, 0.45), d.Muted
		case t.crit && t.active:
			fill, stroke = scene.Mix(th.Danger, th.Bg, 0.55), th.Danger
		case t.crit:
			fill, stroke = th.Danger, scene.Mix(th.Danger, "#000000", 0.25)
		case t.active:
			fill, stroke = scene.Mix(base, th.Bg, 0.6), base
		}
		tc = scene.Contrast(fill, "#333333", "#ffffff")
		ys := r.y + (rowH-barH)/2
		tip := b.AddTip(scene.Tip{Title: t.name, Rows: []scene.TipRow{
			{Color: fill, Label: "开始", Value: t.start.Format("2006-01-02 15:04")},
			{Color: fill, Label: "结束", Value: t.end.Format("2006-01-02 15:04")},
		}})
		if t.milestone {
			mx := xOf(t.start.Add(t.end.Sub(t.start) / 2))
			sz := barH * 0.85
			poly := []pt{{mx, ys + barH/2 - sz/2}, {mx + sz/2, ys + barH/2}, {mx, ys + barH/2 + sz/2}, {mx - sz/2, ys + barH/2}}
			b.Add(&scene.Path{Base: scene.Base{Tip: tip}, D: scene.P().Poly(poly, true).D, Fill: fill, Stroke: stroke, SW: 1.2})
			if mx+sz/2+6+m.Width(t.name, fs) <= width {
				b.Add(&scene.Text{X: mx + sz/2 + 6, Y: ys + barH/2, S: t.name, Size: 12, Color: d.NodeText, Baseline: "middle"})
			} else {
				b.Add(&scene.Text{X: mx - sz/2 - 6, Y: ys + barH/2, S: t.name, Size: 12, Color: d.NodeText, Anchor: "end", Baseline: "middle"})
			}
			continue
		}
		xa, xb := xOf(t.start), xOf(t.end)
		bw := math.Max(xb-xa, 2)
		b.Add(&scene.Rect{Base: scene.Base{Tip: tip}, X: xa, Y: ys, W: bw, H: barH, R: 3, Fill: fill, Stroke: stroke, SW: 1})
		tw := m.Width(t.name, fs)
		switch {
		case tw+12 <= bw:
			b.Add(&scene.Text{X: xa + bw/2, Y: ys + barH/2, S: t.name, Size: 12, Color: tc, Anchor: "middle", Baseline: "middle"})
		case xb+6+tw <= x0+chartW:
			b.Add(&scene.Text{X: xb + 6, Y: ys + barH/2, S: t.name, Size: 12, Color: d.NodeText, Baseline: "middle"})
		default:
			b.Add(&scene.Text{X: xa - 6, Y: ys + barH/2, S: t.name, Size: 12, Color: d.NodeText, Anchor: "end", Baseline: "middle"})
		}
	}
	return c.finish(b.Items, width, axisY+8+m.LineH(11), b.Tips)
}
