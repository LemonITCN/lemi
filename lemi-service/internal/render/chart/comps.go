package chart

import (
	"math"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// ---------- 标题 ----------

func (r *renderer) drawTitles() {
	for _, t := range asList(r.c.opt["title"]) {
		to := asObj(t)
		if to == nil || !getBool(to, true, "show") {
			continue
		}
		text := getStr(to, "", "text")
		sub := getStr(to, "", "subtext")
		if text == "" && sub == "" {
			continue
		}
		size, col, weight := textStyle(getObj(to, "textStyle"), 18, r.th.Chart.Title, true)
		ssize, scol, sweight := textStyle(getObj(to, "subtextStyle"), 12, r.th.Chart.Subtext, false)
		gap := getNum(to, 10, "itemGap")
		pd := pad(to["padding"], 5)
		maxW := r.w - pd[1] - pd[3] - 10
		tf := scene.Font{Size: size, Bold: weight >= 600}
		tw := math.Min(r.m.TextWidth(text, tf), maxW)
		sw := math.Min(r.m.TextWidth(sub, scene.Font{Size: ssize}), maxW)
		th := 0.0
		if text != "" {
			th += r.m.TextHeight(text, size)
		}
		if sub != "" {
			if text != "" {
				th += gap - 4
			}
			th += r.m.TextHeight(sub, ssize)
		}
		bw := math.Max(tw, sw) + pd[1] + pd[3]
		bh := th + pd[0] + pd[2]
		x := placeH(to, r.w, bw, "left")
		y := placeV(to, r.h, bh, "top")
		align := getStr(to, "", "textAlign")
		if align == "" || align == "auto" {
			switch getStr(to, "", "left") {
			case "center":
				align = "center"
			case "right":
				align = "right"
			default:
				align = "left"
				if _, ok := to["left"]; !ok {
					if _, ok := to["right"]; ok {
						align = "right"
					}
				}
			}
		}
		inner := bw - pd[1] - pd[3]
		var tx float64
		anchor := "start"
		switch align {
		case "center", "middle":
			tx, anchor = x+pd[3]+inner/2, "middle"
		case "right", "end":
			tx, anchor = x+pd[3]+inner, "end"
		default:
			tx = x + pd[3]
		}
		ty := y + pd[0]
		if text != "" {
			r.comps = append(r.comps, &scene.Text{X: tx, Y: ty, S: text, Size: size, Color: col, Weight: weight, Anchor: anchor, Baseline: "top", MaxW: maxW})
			ty += r.m.TextHeight(text, size) + gap - 4
		}
		if sub != "" {
			r.comps = append(r.comps, &scene.Text{X: tx, Y: ty, S: sub, Size: ssize, Color: scol, Weight: sweight, Anchor: anchor, Baseline: "top", MaxW: maxW})
		}
		box := [4]float64{x, y, bw, bh}
		r.titleBoxes = append(r.titleBoxes, box)
		if y+bh/2 < r.h/2 {
			r.usedTop = math.Max(r.usedTop, y+bh)
		} else {
			r.usedBottom = math.Max(r.usedBottom, r.h-y)
		}
	}
}

// ---------- 图例 ----------

type legendEntry struct {
	name   string
	color  string
	icon   string // roundRect | line | circle | rect | ...
	hidden bool
	act    scene.Act
	line   bool // 折线：线 + 空心圆
	lineW  float64
}

func (r *renderer) legendEntries(lo obj) []legendEntry {
	var names []string
	icons := map[string]string{}
	if data := asArr(lo["data"]); data != nil {
		for _, d := range data {
			if do := asObj(d); do != nil {
				n := getStr(do, "", "name")
				names = append(names, n)
				if ic := getStr(do, "", "icon"); ic != "" {
					icons[n] = ic
				}
			} else {
				names = append(names, toStr(d))
			}
		}
	} else {
		seen := map[string]bool{}
		for _, s := range r.c.series {
			if s.unsupported {
				continue
			}
			if legendByItem(s.typ) {
				for _, it := range s.items {
					if it.name != "" && !seen[it.name] {
						seen[it.name] = true
						names = append(names, it.name)
					}
				}
				continue
			}
			if s.name != "" && !seen[s.name] && s.typ != "sankey" && s.typ != "treemap" && s.typ != "sunburst" && s.typ != "gauge" {
				seen[s.name] = true
				names = append(names, s.name)
			}
		}
	}
	selectable := true
	if b, ok := lo["selectedMode"].(bool); ok && !b {
		selectable = false
	}
	defIcon := getStr(lo, "", "icon")
	var out []legendEntry
	for _, n := range names {
		e := legendEntry{name: n, icon: defIcon}
		if ic := icons[n]; ic != "" {
			e.icon = ic
		}
		found := false
		for _, s := range r.c.series {
			if s.unsupported || legendByItem(s.typ) || s.name != n {
				continue
			}
			e.color = r.seriesColor(s)
			if g := getObj(s.opt, "itemStyle")["color"]; e.color == "" || asObj(g) != nil {
				if _, first := gradientOf(g, 0, 0, 1, 1); first != "" {
					e.color = first
				}
			}
			e.hidden = r.hiddenSeries[s.idx]
			if selectable {
				e.act = scene.Act{"kind": "toggle_series", "index": s.idx}
			}
			if e.icon == "" {
				switch s.typ {
				case "line":
					e.line = true
					e.lineW = math.Min(getNum(s.opt, 2, "lineStyle", "width"), 4)
				case "scatter":
					e.icon = "circle"
				}
			}
			found = true
			break
		}
		if !found {
			for _, s := range r.c.series {
				if s.unsupported || !legendByItem(s.typ) {
					continue
				}
				for i, it := range s.items {
					if it.name != n {
						continue
					}
					e.color = r.dataItemColor(s, it, i)
					e.hidden = r.hiddenNames[n]
					if selectable {
						e.act = scene.Act{"kind": "toggle_item", "name": n}
					}
					found = true
					break
				}
				if found {
					break
				}
			}
		}
		if !found {
			continue
		}
		if e.icon == "" {
			e.icon = "roundRect"
		}
		out = append(out, e)
	}
	return out
}

// dataItemColor 饼图、漏斗、雷达的数据项颜色（按名字固定，图例与图一致）。
func (r *renderer) dataItemColor(s *series, it *item, i int) string {
	if col := colorOf(it.style["color"]); col != "" {
		return col
	}
	if s.typ == "radar" {
		if col := colorOf(getObj(s.opt, "itemStyle")["color"]); col != "" {
			return col
		}
		return r.itemColor(it.name, i)
	}
	if vm := r.visualFor(s); vm != nil {
		if col, ok := vm.colorOf(s, it); ok {
			return col
		}
	}
	return r.itemColor(it.name, i)
}

func (r *renderer) drawLegend() {
	for _, l := range asList(r.c.opt["legend"]) {
		lo := asObj(l)
		if lo == nil || !getBool(lo, true, "show") {
			continue
		}
		entries := r.legendEntries(lo)
		if len(entries) == 0 {
			continue
		}
		r.layoutLegend(lo, entries)
	}
}

func (r *renderer) layoutLegend(lo obj, entries []legendEntry) {
	vertical := getStr(lo, "horizontal", "orient") == "vertical"
	iw, ih := getNum(lo, 25, "itemWidth"), getNum(lo, 14, "itemHeight")
	gap := getNum(lo, 10, "itemGap")
	size, tcol, _ := textStyle(getObj(lo, "textStyle"), 12, r.th.Chart.Legend, false)
	pd := pad(lo["padding"], 5)
	rowH := math.Max(ih, r.lineH(size))
	maxText := math.Min(200, r.w*0.4)
	widths := make([]float64, len(entries))
	for i, e := range entries {
		widths[i] = iw + 5 + math.Min(r.textW(e.name, size), maxText)
	}
	avail := r.w - pd[1] - pd[3] - 10
	if wv := length(lo["width"], r.w, 0); wv > 0 {
		avail = wv
	}
	// 分行（竖排为分列）
	type row struct {
		idx []int
		w   float64
	}
	var rows []row
	if vertical {
		availH := r.h - pd[0] - pd[2] - 10
		if hv := length(lo["height"], r.h, 0); hv > 0 {
			availH = hv
		}
		perCol := max(1, int((availH+gap)/(rowH+gap)))
		for i := range entries {
			if i%perCol == 0 {
				rows = append(rows, row{})
			}
			rw := &rows[len(rows)-1]
			rw.idx = append(rw.idx, i)
			rw.w = math.Max(rw.w, widths[i])
		}
	} else {
		cur := row{}
		for i := range entries {
			add := widths[i]
			if len(cur.idx) > 0 {
				add += gap
			}
			if len(cur.idx) > 0 && cur.w+add > avail {
				rows = append(rows, cur)
				cur = row{}
				add = widths[i]
			}
			cur.idx = append(cur.idx, i)
			cur.w += add
		}
		if len(cur.idx) > 0 {
			rows = append(rows, cur)
		}
	}
	var bw, bh float64
	if vertical {
		for i, rw := range rows {
			bw += rw.w
			if i > 0 {
				bw += gap * 2
			}
			bh = math.Max(bh, float64(len(rw.idx))*rowH+float64(len(rw.idx)-1)*gap)
		}
	} else {
		for _, rw := range rows {
			bw = math.Max(bw, rw.w)
		}
		bh = float64(len(rows))*rowH + float64(len(rows)-1)*(gap-2)
	}
	bw += pd[1] + pd[3]
	bh += pd[0] + pd[2]
	x := placeH(lo, r.w, bw, "center")
	y := placeV(lo, r.h, bh, "top")
	_, topSet := lo["top"]
	_, bottomSet := lo["bottom"]
	if !topSet && !bottomSet {
		// 默认在顶部：与标题重叠时放到标题下面
		for _, tb := range r.titleBoxes {
			if x < tb[0]+tb[2] && x+bw > tb[0] && y < tb[1]+tb[3] && y+bh > tb[1] {
				y = tb[1] + tb[3] - pd[0] + 2
			}
		}
	}
	align := "center"
	if s, ok := lo["left"].(string); ok && s == "left" || placeH(lo, r.w, bw, "center") < r.w*0.2 && has(lo, "left") {
		align = "left"
	}
	if s, ok := lo["left"].(string); ok && s == "right" || has(lo, "right") && !has(lo, "left") {
		align = "right"
	}
	inner := bw - pd[1] - pd[3]
	if vertical {
		cx := x + pd[3]
		for _, rw := range rows {
			cy := y + pd[0]
			for _, i := range rw.idx {
				r.legendItem(entries[i], cx, cy, iw, ih, rowH, size, tcol, maxText)
				cy += rowH + gap
			}
			cx += rw.w + gap*2
		}
	} else {
		cy := y + pd[0]
		for _, rw := range rows {
			var cx float64
			switch align {
			case "left":
				cx = x + pd[3]
			case "right":
				cx = x + pd[3] + inner - rw.w
			default:
				cx = x + pd[3] + (inner-rw.w)/2
			}
			for _, i := range rw.idx {
				r.legendItem(entries[i], cx, cy, iw, ih, rowH, size, tcol, maxText)
				cx += widths[i] + gap
			}
			cy += rowH + gap - 2
		}
	}
	// 记录占用的边，避免绘图区压住图例
	switch {
	case vertical && x+bw/2 < r.w*0.35:
		r.usedLeft = math.Max(r.usedLeft, x+bw)
	case vertical && x+bw/2 > r.w*0.65:
		r.usedRight = math.Max(r.usedRight, r.w-x)
	case y+bh/2 < r.h/2:
		r.usedTop = math.Max(r.usedTop, y+bh)
	default:
		r.usedBottom = math.Max(r.usedBottom, r.h-y)
	}
}

func (r *renderer) legendItem(e legendEntry, x, y, iw, ih, rowH, size float64, tcol string, maxText float64) {
	col := e.color
	if e.hidden {
		col = r.th.Chart.LegendOff
		tcol = r.th.Chart.LegendOff
	}
	cy := y + rowH/2
	switch {
	case e.icon == "none":
	case e.line:
		r.comps = append(r.comps, &scene.Line{X1: x, Y1: cy, X2: x + iw, Y2: cy, Stroke: col, SW: math.Max(e.lineW, 1), Cap: "round"})
		r.comps = append(r.comps, &scene.Circle{CX: x + iw/2, CY: cy, R: math.Min(ih, 14) * 0.28, Fill: r.th.Bg, Stroke: col, SW: 2})
	case e.icon == "roundRect":
		r.comps = append(r.comps, &scene.Rect{X: x, Y: cy - ih/2, W: iw, H: ih, R: math.Min(iw, ih) / 4, Fill: col})
	case e.icon == "rect":
		r.comps = append(r.comps, &scene.Rect{X: x, Y: cy - ih/2, W: iw, H: ih, Fill: col})
	default:
		sz := math.Min(iw, ih)
		r.comps = append(r.comps, symbolItem(e.icon, x+iw/2, cy, sz, sz, col, r.th.Bg, 2))
	}
	tx := x + iw + 5
	r.comps = append(r.comps, &scene.Text{X: tx, Y: cy, S: e.name, Size: size, Color: tcol, Baseline: "middle", MaxW: maxText})
	if e.act != nil {
		hit := &scene.Rect{X: x - 2, Y: y - 2, W: iw + 5 + math.Min(r.textW(e.name, size), maxText) + 4, H: rowH + 4}
		hit.Act = r.sc.AddAct(e.act)
		r.hits = append(r.hits, hit)
	}
}
