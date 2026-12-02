package mermaid

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type pieSlice struct {
	label string
	value float64
}

var pieRe = regexp.MustCompile(`^"([^"]*)"\s*:\s*([-+]?[0-9]*\.?[0-9]+(?:[eE][-+]?[0-9]+)?)\s*$`)

func renderPie(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	showData := false
	title := ""
	head := strings.Fields(lines[0].s)
	for i := 1; i < len(head); i++ {
		switch {
		case strings.EqualFold(head[i], "showData"):
			showData = true
		case strings.EqualFold(head[i], "title"):
			title = cleanLabel(strings.Join(head[i+1:], " "))
			i = len(head)
		}
	}
	var slices []pieSlice
	for _, l := range lines[1:] {
		s := l.s
		if strings.EqualFold(s, "showData") {
			showData = true
			continue
		}
		if rest, ok := hasKeyword(s, "title"); ok {
			title = cleanLabel(rest)
			continue
		}
		if strings.HasPrefix(s, "accTitle") || strings.HasPrefix(s, "accDescr") {
			continue
		}
		m := pieRe.FindStringSubmatch(s)
		if m == nil {
			return nil, &Error{Line: l.no, Message: `饼图数据应写成 "标签" : 数值`}
		}
		v, err := strconv.ParseFloat(m[2], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, &Error{Line: l.no, Message: "数值不对：" + m[2]}
		}
		if v < 0 {
			return nil, &Error{Line: l.no, Message: "饼图的数值不能是负数"}
		}
		slices = append(slices, pieSlice{label: cleanLabel(m[1]), value: v})
	}
	if title != "" && c.title == "" {
		c.title = title
	}
	return c.pie(slices, showData), nil
}

func fmtNum(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		s := strconv.FormatInt(int64(v), 10)
		// 千分位
		neg := strings.HasPrefix(s, "-")
		s = strings.TrimPrefix(s, "-")
		var b strings.Builder
		for i, ch := range s {
			if i > 0 && (len(s)-i)%3 == 0 {
				b.WriteByte(',')
			}
			b.WriteRune(ch)
		}
		if neg {
			return "-" + b.String()
		}
		return b.String()
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// pctText 百分比：整数不带小数，否则保留一位（42.5%）。
func pctText(p float64) string {
	r := math.Round(p*10) / 10
	if r == math.Trunc(r) {
		return strconv.FormatFloat(r, 'f', 0, 64) + "%"
	}
	return strconv.FormatFloat(r, 'f', 1, 64) + "%"
}

func (c *ctx) pie(slices []pieSlice, showData bool) *scene.Scene {
	th := c.th
	m := th.M
	total := 0.0
	for _, s := range slices {
		total += s.value
	}
	r := 120.0
	b := scene.New(0, 0, "")
	const legendRow = 22.0
	totalH := math.Max(2*r+8, float64(len(slices))*legendRow)
	cx, cy := r+4, totalH/2
	fl := scene.Font{Size: 13}
	// 图例
	type entry struct {
		text, color string
	}
	var legend []entry
	legendW := 0.0
	for i, s := range slices {
		pct := 0.0
		if total > 0 {
			pct = s.value / total * 100
		}
		t := s.label
		if showData {
			t += " [" + fmtNum(s.value) + "]"
		}
		t += "  " + strconv.FormatFloat(pct, 'f', 1, 64) + "%"
		legend = append(legend, entry{t, th.SeriesColor(i)})
		legendW = math.Max(legendW, m.Width(t, fl))
	}
	if total <= 0 {
		b.Add(&scene.Circle{CX: cx, CY: cy, R: r, Fill: th.Diagram.ClusterFill, Stroke: th.Diagram.ClusterStroke, SW: 1})
		b.Add(text(cx, cy, "没有数据", 13, th.Diagram.Muted, "middle", "middle", false))
	} else {
		a0 := -math.Pi / 2
		for i, s := range slices {
			if s.value <= 0 {
				continue
			}
			a1 := a0 + s.value/total*2*math.Pi
			col := th.SeriesColor(i)
			pct := s.value / total * 100
			tip := b.AddTip(scene.Tip{Title: s.label, Rows: []scene.TipRow{{Color: col, Label: fmtNum(s.value), Value: strconv.FormatFloat(pct, 'f', 1, 64) + "%"}}})
			var d []scene.Seg
			if a1-a0 >= 2*math.Pi-1e-9 {
				b.Add(&scene.Circle{Base: scene.Base{Tip: tip}, CX: cx, CY: cy, R: r, Fill: col, Stroke: th.Bg, SW: 1.5})
			} else {
				d = scene.P().M(cx, cy).Arc(cx, cy, r, a0, a1, false).Z().D
				b.Add(&scene.Path{Base: scene.Base{Tip: tip}, D: d, Fill: col, Stroke: th.Bg, SW: 1.5, Join: "round"})
			}
			if a1-a0 > 0.22 {
				mid := (a0 + a1) / 2
				lx, ly := cx+math.Cos(mid)*r*0.66, cy+math.Sin(mid)*r*0.66
				lc := scene.Contrast(col, "#333333", "#ffffff")
				b.Add(text(lx, ly, pctText(pct), 12, lc, "middle", "middle", true))
			}
			a0 = a1
		}
	}
	lx := cx + r + 36
	lh := 22.0
	ly := cy - float64(len(legend))*lh/2
	for i, e := range legend {
		y := ly + float64(i)*lh + lh/2
		b.Add(&scene.Rect{X: lx, Y: y - 7, W: 14, H: 14, R: 2, Fill: e.color})
		b.Add(text(lx+22, y, e.text, 13, th.Diagram.NodeText, "start", "middle", false))
	}
	w := lx + 22 + legendW
	return c.finish(b.Items, w, totalH, b.Tips)
}
