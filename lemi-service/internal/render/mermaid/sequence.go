package mermaid

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type seqActor struct {
	id, label string
	actor     bool // actor（小人）还是 participant（方框）
	idx       int
	w, h      float64
	x         float64 // 生命线 x
	box       int     // 所在 box 分组，-1 = 没有
}

type seqBox struct {
	title, color string
	first, last  int
}

type seqEvent struct {
	kind     string // msg note act deact start else end
	from, to int
	arrow    string // ->> -->> -> --> -x --x -) --) <<->> <<-->>
	text     string
	pos      string // 注释：left right over
	block    string // loop alt opt par critical break rect
	number   int    // 自动编号，0 = 不编号
	activate int    // 消息后激活的参与者（-1 = 没有）
	deact    int    // 消息后取消激活的参与者
	no       int
}

var (
	seqMsgRe  = regexp.MustCompile(`^(.+?)\s*(<<-->>|<<->>|-->>|->>|--x|-x|--\)|-\)|-->|->)\s*([+-]?)\s*([^:]+?)\s*(?::(.*))?$`)
	seqNoteRe = regexp.MustCompile(`(?i)^note\s+(left of|right of|over)\s+([^:]+?)\s*:(.*)$`)
)

type seqParser struct {
	actors  []*seqActor
	byID    map[string]*seqActor
	boxes   []*seqBox
	inBox   int
	events  []*seqEvent
	auto    bool
	next    int
	step    int
	title   string
	depth   int
	stackNo []int
}

func (p *seqParser) actor(id string) *seqActor {
	id = strings.TrimSpace(id)
	if a, ok := p.byID[id]; ok {
		return a
	}
	a := &seqActor{id: id, label: id, idx: len(p.actors), box: p.inBox}
	p.actors = append(p.actors, a)
	p.byID[id] = a
	if p.inBox >= 0 {
		p.boxes[p.inBox].last = a.idx
	}
	return a
}

func renderSequence(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	p := &seqParser{byID: map[string]*seqActor{}, inBox: -1, step: 1, next: 1}
	for _, l := range lines[1:] {
		if err := p.line(l); err != nil {
			return nil, err
		}
	}
	if p.depth > 0 {
		return nil, &Error{Line: p.stackNo[len(p.stackNo)-1], Message: "块缺少 end"}
	}
	if p.inBox >= 0 {
		return nil, &Error{Line: lines[len(lines)-1].no, Message: "box 缺少 end"}
	}
	if len(p.actors) == 0 {
		return nil, &Error{Line: lines[0].no, Message: "时序图里没有参与者"}
	}
	if p.title != "" && c.title == "" {
		c.title = p.title
	}
	return p.render(c), nil
}

func isColorWord(s string) bool {
	if strings.HasPrefix(s, "#") || strings.HasPrefix(strings.ToLower(s), "rgb") || strings.HasPrefix(strings.ToLower(s), "hsl") {
		return true
	}
	if strings.EqualFold(s, "transparent") {
		return true
	}
	_, ok := scene.ParseColor(s)
	return ok
}

func (p *seqParser) line(l srcLine) *Error {
	s := l.s
	low := strings.ToLower(s)
	word := strings.ToLower(firstWord(s))
	rest := strings.TrimSpace(s[len(firstWord(s)):])
	switch word {
	case "participant", "actor":
		return p.declare(rest, word == "actor", l.no)
	case "create":
		w2 := strings.ToLower(firstWord(rest))
		if w2 == "participant" || w2 == "actor" {
			return p.declare(strings.TrimSpace(rest[len(w2):]), w2 == "actor", l.no)
		}
		return &Error{Line: l.no, Message: "create 后面应是 participant 或 actor"}
	case "destroy", "links", "link", "properties", "details", "acctitle", "accdescr":
		return nil
	case "box":
		if p.inBox >= 0 {
			return &Error{Line: l.no, Message: "box 不能嵌套"}
		}
		b := &seqBox{first: len(p.actors), last: len(p.actors) - 1}
		parts := strings.SplitN(rest, " ", 2)
		if len(parts) > 0 && parts[0] != "" && isColorWord(parts[0]) && !strings.EqualFold(parts[0], rest) {
			b.color = parts[0]
			if len(parts) > 1 {
				b.title = cleanLabel(parts[1])
			}
		} else if rest != "" && isColorWord(rest) && !strings.Contains(rest, " ") {
			b.color = rest
		} else {
			b.title = cleanLabel(rest)
		}
		p.boxes = append(p.boxes, b)
		p.inBox = len(p.boxes) - 1
		return nil
	case "autonumber":
		if strings.EqualFold(rest, "off") {
			p.auto = false
			return nil
		}
		p.auto = true
		f := strings.Fields(rest)
		if len(f) > 0 {
			if n, err := strconv.Atoi(f[0]); err == nil {
				p.next = n
			}
		}
		if len(f) > 1 {
			if n, err := strconv.Atoi(f[1]); err == nil && n != 0 {
				p.step = n
			}
		}
		return nil
	case "title":
		p.title = cleanLabel(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(s[5:], ":")), ":"))
		return nil
	case "activate", "deactivate":
		if rest == "" {
			return &Error{Line: l.no, Message: word + " 缺少参与者"}
		}
		a := p.actor(rest)
		kind := "act"
		if word == "deactivate" {
			kind = "deact"
		}
		p.events = append(p.events, &seqEvent{kind: kind, from: a.idx, no: l.no})
		return nil
	case "loop", "alt", "opt", "par", "critical", "break", "rect", "par_over":
		p.depth++
		p.stackNo = append(p.stackNo, l.no)
		blk := word
		if blk == "par_over" {
			blk = "par"
		}
		p.events = append(p.events, &seqEvent{kind: "start", block: blk, text: cleanLabel(rest), no: l.no})
		return nil
	case "else", "and", "option":
		if p.depth == 0 {
			return &Error{Line: l.no, Message: word + " 不在任何块里"}
		}
		p.events = append(p.events, &seqEvent{kind: "else", text: cleanLabel(rest), no: l.no})
		return nil
	case "end":
		if p.inBox >= 0 && p.depth == 0 {
			p.inBox = -1
			return nil
		}
		if p.depth == 0 {
			return &Error{Line: l.no, Message: "多余的 end"}
		}
		p.depth--
		p.stackNo = p.stackNo[:len(p.stackNo)-1]
		p.events = append(p.events, &seqEvent{kind: "end", no: l.no})
		return nil
	}
	if strings.HasPrefix(low, "note") {
		m := seqNoteRe.FindStringSubmatch(s)
		if m == nil {
			return &Error{Line: l.no, Message: "注释写法应为 Note left of / right of / over 参与者: 文字"}
		}
		ids := strings.Split(m[2], ",")
		ev := &seqEvent{kind: "note", text: cleanLabel(m[3]), pos: strings.Fields(strings.ToLower(m[1]))[0], no: l.no}
		ev.from = p.actor(ids[0]).idx
		ev.to = ev.from
		if len(ids) > 1 {
			ev.to = p.actor(ids[1]).idx
		}
		p.events = append(p.events, ev)
		return nil
	}
	m := seqMsgRe.FindStringSubmatch(s)
	if m == nil {
		return &Error{Line: l.no, Message: "无法识别：" + s}
	}
	a := p.actor(m[1])
	b := p.actor(m[4])
	ev := &seqEvent{kind: "msg", from: a.idx, to: b.idx, arrow: m[2], text: cleanLabel(m[5]), activate: -1, deact: -1, no: l.no}
	switch m[3] {
	case "+":
		ev.activate = b.idx
	case "-":
		ev.deact = a.idx
	}
	if p.auto {
		ev.number = p.next
		p.next += p.step
	}
	p.events = append(p.events, ev)
	return nil
}

func (p *seqParser) declare(rest string, isActor bool, no int) *Error {
	if rest == "" {
		return &Error{Line: no, Message: "缺少参与者名字"}
	}
	id, alias := rest, ""
	if i := strings.Index(rest, " as "); i > 0 {
		id, alias = strings.TrimSpace(rest[:i]), strings.TrimSpace(rest[i+4:])
	}
	id = unquote(id)
	a := p.actor(id)
	a.actor = isActor
	if alias != "" {
		a.label = cleanLabel(alias)
	}
	return nil
}

// ---------- 排版 ----------

const (
	seqActorGap = 50.0
	seqFont     = 14.0
	seqMsgFont  = 13.0
)

func (p *seqParser) render(c *ctx) *scene.Scene {
	th := c.th
	d := th.Diagram
	m := th.M
	fa := scene.Font{Size: seqFont}
	fm := scene.Font{Size: seqMsgFont}
	// 参与者尺寸
	for _, a := range p.actors {
		a.label = c.wrapText(a.label, fa, 180)
		tw, tht := c.textBox(a.label, fa)
		a.w = math.Max(tw+28, 90)
		a.h = math.Max(tht+20, 40)
		if a.actor {
			a.h = 36 + tht + 6
			a.w = math.Max(tw+12, 60)
		}
	}
	n := len(p.actors)
	// 相邻参与者之间至少要的距离
	need := make([]float64, n) // need[i]：第 i 与 i+1 之间
	for i := 0; i+1 < n; i++ {
		need[i] = p.actors[i].w/2 + seqActorGap + p.actors[i+1].w/2
	}
	type span struct {
		i, j int
		w    float64
	}
	var spans []span
	leftExtra, rightExtra := 0.0, 0.0
	for _, ev := range p.events {
		switch ev.kind {
		case "msg":
			txt := c.wrapText(ev.text, fm, 260)
			ev.text = txt
			tw, _ := c.textBox(txt, fm)
			if ev.number > 0 {
				tw += 18
			}
			if ev.from == ev.to {
				w := tw + 46
				if ev.from+1 < n {
					spans = append(spans, span{ev.from, ev.from + 1, w + p.actors[ev.from+1].w/2})
				} else {
					rightExtra = math.Max(rightExtra, w)
				}
				continue
			}
			i, j := min(ev.from, ev.to), max(ev.from, ev.to)
			spans = append(spans, span{i, j, tw + 30})
		case "note":
			txt := c.wrapText(ev.text, fm, 220)
			ev.text = txt
			tw, _ := c.textBox(txt, fm)
			w := tw + 20
			switch ev.pos {
			case "right":
				if ev.from+1 < n {
					spans = append(spans, span{ev.from, ev.from + 1, w + 25 + p.actors[ev.from+1].w/2})
				} else {
					rightExtra = math.Max(rightExtra, w+25)
				}
			case "left":
				if ev.from > 0 {
					spans = append(spans, span{ev.from - 1, ev.from, w + 25 + p.actors[ev.from-1].w/2})
				} else {
					leftExtra = math.Max(leftExtra, w+25)
				}
			default:
				i, j := min(ev.from, ev.to), max(ev.from, ev.to)
				if i != j {
					spans = append(spans, span{i, j, w - 20})
				}
			}
		case "start", "else":
			ev.text = c.wrapText(ev.text, fm, 260)
		}
	}
	x := make([]float64, n)
	x[0] = math.Max(p.actors[0].w/2, leftExtra)
	for i := 1; i < n; i++ {
		x[i] = x[i-1] + need[i-1]
	}
	for round := 0; round < 3; round++ {
		sortStable(len(spans), func(a, b int) bool { return spans[a].j-spans[a].i < spans[b].j-spans[b].i },
			func(a, b int) { spans[a], spans[b] = spans[b], spans[a] })
		for _, sp := range spans {
			if have := x[sp.j] - x[sp.i]; have < sp.w {
				extra := sp.w - have
				for k := sp.j; k < n; k++ {
					x[k] += extra
				}
			}
		}
	}
	for i, a := range p.actors {
		a.x = x[i]
	}
	right := x[n-1] + math.Max(p.actors[n-1].w/2, rightExtra)
	left := 0.0
	// 有 box 分组时留出边距
	boxPad := 0.0
	if len(p.boxes) > 0 {
		boxPad = 12
	}
	topH := 0.0
	for _, a := range p.actors {
		topH = math.Max(topH, a.h)
	}
	boxTitleH := 0.0
	for _, b := range p.boxes {
		if b.title != "" {
			boxTitleH = m.LineH(13) + 6
		}
	}
	y0 := boxTitleH + boxPad*0.5
	b := scene.New(0, 0, "")
	var back []scene.Item // 背景（rect 块、box 分组），最先画
	var mid []scene.Item  // 生命线
	var front []scene.Item

	// 纵向排各事件
	y := y0 + topH + 20
	type actState struct{ starts []float64 }
	acts := make([]actState, n)
	type activation struct {
		actor, level int
		y0, y1       float64
	}
	var activations []activation
	activate := func(i int, at float64) { acts[i].starts = append(acts[i].starts, at) }
	deactivate := func(i int, at float64) {
		st := acts[i].starts
		if len(st) == 0 {
			return
		}
		activations = append(activations, activation{actor: i, level: len(st) - 1, y0: st[len(st)-1], y1: at})
		acts[i].starts = st[:len(st)-1]
	}
	// 第 L 层激活条占 [x-5+5L, x+5+5L]；消息从最上层激活条的外沿出入
	edgeX := func(i int, toRight bool) float64 {
		k := len(acts[i].starts)
		if k == 0 {
			return x[i]
		}
		if toRight {
			return x[i] + 5 + float64(k-1)*5
		}
		return x[i] - 5 + float64(k-1)*5
	}
	type block struct {
		kind, text string
		top        float64
		lo, hi     int // 涉及的参与者范围
		depth      int
		seps       []struct {
			y    float64
			text string
		}
	}
	var stack []*block
	involve := func(i int) {
		for _, bl := range stack {
			bl.lo = min(bl.lo, i)
			bl.hi = max(bl.hi, i)
		}
	}
	lh := m.LineH(seqMsgFont)
	type frame struct {
		bl     *block
		bottom float64
	}
	var frames []frame
	for _, ev := range p.events {
		switch ev.kind {
		case "msg":
			involve(ev.from)
			involve(ev.to)
			_, tht := c.textBox(ev.text, fm)
			if ev.text == "" {
				tht = 0
			}
			y += tht + 6
			col := d.Line
			dashed := strings.HasPrefix(ev.arrow, "--") || strings.HasPrefix(ev.arrow, "<<--")
			var dash []float64
			if dashed {
				dash = []float64{4, 3}
			}
			headKind := headNone
			switch strings.TrimLeft(ev.arrow, "-<") {
			case ">>":
				headKind = headArrow
			case "x":
				headKind = headCross
			case ")":
				headKind = headOpen
			}
			both := strings.HasPrefix(ev.arrow, "<<")
			if ev.from == ev.to {
				x1 := edgeX(ev.from, true)
				lw := 34.0
				pts := []pt{{x1, y}, {x1 + lw, y}, {x1 + lw, y + 22}, {x1, y + 22}}
				line := pts
				if headKind != headNone {
					line = shortenEnd(pts, headInset(headKind, 1.5))
				}
				front = append(front, &scene.Path{D: polyline(line), Stroke: col, SW: 1.5, Dash: dash, Join: "round"})
				if headKind != headNone {
					hb := scene.New(0, 0, "")
					drawHead(hb, headKind, pts[3], pts[2], col, th.Bg, 1.5)
					front = append(front, hb.Items...)
				}
				tx := x1 + 6
				if ev.number > 0 {
					front = append(front, numberBadge(x1, y, ev.number, d.Line, th.Bg)...)
					tx += 14
				}
				if ev.text != "" {
					front = append(front, text(tx, y-4, ev.text, seqMsgFont, d.EdgeText, "start", "bottom", false))
				}
				y += 22
			} else {
				toRight := ev.to > ev.from
				x1 := edgeX(ev.from, toRight)
				x2 := edgeX(ev.to, !toRight)
				if ev.activate == ev.to && ev.activate >= 0 {
					// 消息让目标激活：箭头落在新激活条的外沿
					k := float64(len(acts[ev.to].starts))
					if toRight {
						x2 = x[ev.to] - 5 + 5*k
					} else {
						x2 = x[ev.to] + 5 + 5*k
					}
				}
				pts := []pt{{x1, y}, {x2, y}}
				line := pts
				if headKind != headNone {
					line = shortenEnd(line, headInset(headKind, 1.5))
				}
				if both {
					line = shortenStart(line, headInset(headArrow, 1.5))
				}
				front = append(front, &scene.Line{X1: line[0][0], Y1: y, X2: line[1][0], Y2: y, Stroke: col, SW: 1.5, Dash: dash})
				hb := scene.New(0, 0, "")
				if headKind != headNone {
					drawHead(hb, headKind, pts[1], pts[0], col, th.Bg, 1.5)
				}
				if both {
					drawHead(hb, headArrow, pts[0], pts[1], col, th.Bg, 1.5)
				}
				front = append(front, hb.Items...)
				cx := (x1 + x2) / 2
				if ev.number > 0 {
					front = append(front, numberBadge(x1, y, ev.number, d.Line, th.Bg)...)
				}
				if ev.text != "" {
					front = append(front, text(cx, y-4, ev.text, seqMsgFont, d.EdgeText, "middle", "bottom", false))
				}
			}
			if ev.activate >= 0 {
				activate(ev.activate, y)
			}
			if ev.deact >= 0 {
				deactivate(ev.deact, y)
			}
			y += 18
		case "note":
			involve(ev.from)
			involve(ev.to)
			tw, tht := c.textBox(ev.text, fm)
			w, h := tw+20, tht+14
			var nx float64
			switch ev.pos {
			case "right":
				nx = x[ev.from] + 15
			case "left":
				nx = x[ev.from] - 15 - w
			default:
				i, j := min(ev.from, ev.to), max(ev.from, ev.to)
				if i == j {
					w = math.Max(w, p.actors[i].w*0.8)
					nx = x[i] - w/2
				} else {
					w = math.Max(w, x[j]-x[i]+40)
					nx = (x[i]+x[j])/2 - w/2
				}
			}
			y += 4
			front = append(front, &scene.Path{D: notePath(nx, y, w, h), Fill: d.NoteFill, Stroke: d.NoteStroke, SW: 1})
			front = append(front, text(nx+w/2, y+h/2, ev.text, seqMsgFont, d.NoteText, "middle", "middle", false))
			left = math.Min(left, nx)
			right = math.Max(right, nx+w)
			y += h + 12
		case "act":
			activate(ev.from, y-6)
		case "deact":
			deactivate(ev.from, y-6)
		case "start":
			bl := &block{kind: ev.block, text: ev.text, top: y + 2, lo: n, hi: -1, depth: len(stack)}
			stack = append(stack, bl)
			if ev.block == "rect" {
				y += 8
			} else {
				_, tht := c.textBox(ev.text, fm)
				y += math.Max(tht, lh) + 20
			}
		case "else":
			if len(stack) == 0 {
				continue
			}
			bl := stack[len(stack)-1]
			y += 4
			bl.seps = append(bl.seps, struct {
				y    float64
				text string
			}{y, ev.text})
			_, tht := c.textBox(ev.text, fm)
			y += math.Max(tht, lh) + 14
		case "end":
			if len(stack) == 0 {
				continue
			}
			bl := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			y += 6
			frames = append(frames, frame{bl, y})
			y += 10
		}
	}
	// 没关的激活条画到最后
	for i := range acts {
		for len(acts[i].starts) > 0 {
			deactivate(i, y)
		}
	}
	bottomY := y + 10
	for _, fr := range frames {
		bl := fr.bl
		lo, hi := bl.lo, bl.hi
		if hi < 0 {
			lo, hi = 0, n-1
		}
		inset := float64(bl.depth) * 8
		bx0 := x[lo] - p.actors[lo].w/2 - 10 + inset
		bx1 := x[hi] + p.actors[hi].w/2 + 10 - inset
		// 块里有自调用消息或右侧注释时，右边适当放宽
		bx1 = math.Max(bx1, x[hi]+60-inset)
		if bl.kind == "rect" {
			col := scene.NormColor(bl.text, "")
			if col == "" {
				col = scene.Alpha(d.NodeStroke, 0.12)
			} else if th.Dark {
				col = scene.Mix(col, th.Bg, 0.72) // 深色主题里把浅色底压暗，保证文字看得清
			}
			back = append(back, &scene.Rect{X: bx0, Y: bl.top, W: bx1 - bx0, H: fr.bottom - bl.top, Fill: col})
			continue
		}
		front = append(front, &scene.Rect{X: bx0, Y: bl.top, W: bx1 - bx0, H: fr.bottom - bl.top, Stroke: d.BlockStroke, SW: 1.2})
		lab := bl.kind
		lw := m.Width(lab, scene.Font{Size: 12, Bold: true}) + 16
		th0 := math.Max(lh, 18) + 2
		tab := scene.P().M(bx0, bl.top).L(bx0+lw+6, bl.top).L(bx0+lw+6, bl.top+th0-6).L(bx0+lw, bl.top+th0).L(bx0, bl.top+th0).Z()
		front = append(front, &scene.Path{D: tab.D, Fill: d.BlockLabelFill, Stroke: d.BlockStroke, SW: 1.2, Join: "round"})
		front = append(front, text(bx0+8, bl.top+th0/2, lab, 12, d.NodeText, "start", "middle", true))
		if bl.text != "" {
			front = append(front, text((bx0+bx1)/2+lw/2, bl.top+th0/2, "["+bl.text+"]", 12, d.NodeText, "middle", "middle", true))
		}
		for _, sp := range bl.seps {
			front = append(front, &scene.Line{X1: bx0, Y1: sp.y, X2: bx1, Y2: sp.y, Stroke: d.BlockStroke, SW: 1.2, Dash: []float64{4, 3}})
			if sp.text != "" {
				front = append(front, text((bx0+bx1)/2, sp.y+4, "["+sp.text+"]", 12, d.NodeText, "middle", "top", true))
			}
		}
		left = math.Min(left, bx0)
		right = math.Max(right, bx1)
	}
	// 激活条
	for _, a := range activations {
		ax := x[a.actor] - 5 + float64(a.level)*5
		h := math.Max(a.y1-a.y0, 6)
		mid = append(mid, &scene.Rect{X: ax, Y: a.y0, W: 10, H: h, Fill: d.ActivationFill, Stroke: d.ActivationStroke, SW: 1})
	}
	// 参与者与生命线
	var lifelines []scene.Item
	for _, a := range p.actors {
		lifelines = append(lifelines, &scene.Line{X1: a.x, Y1: y0 + topH, X2: a.x, Y2: bottomY, Stroke: scene.Alpha(d.Line, 0.45), SW: 1, Dash: []float64{3, 3}})
	}
	var heads []scene.Item
	for _, a := range p.actors {
		heads = append(heads, drawActor(c, a, a.x, y0+topH-a.h, false)...)
		heads = append(heads, drawActor(c, a, a.x, bottomY, true)...)
	}
	// box 分组
	for _, bx := range p.boxes {
		if bx.last < bx.first {
			continue
		}
		a0, a1 := p.actors[bx.first], p.actors[bx.last]
		x0 := a0.x - a0.w/2 - boxPad
		x1 := a1.x + a1.w/2 + boxPad
		col := scene.NormColor(bx.color, "")
		if col == "" || strings.EqualFold(bx.color, "transparent") {
			col = scene.Alpha(d.ClusterStroke, 0.08)
		} else {
			col = scene.Alpha(col, 0.25)
		}
		bh := bottomY + topH + boxPad - 0
		back = append([]scene.Item{&scene.Rect{X: x0, Y: 0, W: x1 - x0, H: bh, Fill: col, Stroke: scene.Alpha(d.ClusterStroke, 0.5), SW: 1}}, back...)
		if bx.title != "" {
			back = append(back, text((x0+x1)/2, 4, bx.title, 13, d.ClusterText, "middle", "top", true))
		}
		left = math.Min(left, x0)
		right = math.Max(right, x1)
	}
	for _, it := range back {
		b.Add(it)
	}
	for _, it := range lifelines {
		b.Add(it)
	}
	for _, it := range mid {
		b.Add(it)
	}
	for _, it := range front {
		b.Add(it)
	}
	for _, it := range heads {
		b.Add(it)
	}
	totalH := bottomY + topH
	if len(p.boxes) > 0 {
		totalH += boxPad
	}
	w := right - left
	g := &scene.Group{Items: b.Items, TX: -left}
	return c.finish([]scene.Item{g}, w, totalH, b.Tips)
}

// numberBadge 自动编号：消息起点上的实心圆加数字。
func numberBadge(x, y float64, n int, fill, color string) []scene.Item {
	s := strconv.Itoa(n)
	r := 8.0
	if len(s) > 2 {
		r = 10
	}
	return []scene.Item{
		&scene.Circle{CX: x, CY: y, R: r, Fill: fill},
		text(x, y, s, 10, color, "middle", "middle", true),
	}
}

// notePath 注释框：右上角折角。
func notePath(x, y, w, h float64) []scene.Seg {
	k := math.Min(8, h/3)
	return scene.P().M(x, y).L(x+w-k, y).L(x+w, y+k).L(x+w, y+h).L(x, y+h).Z().D
}

// drawActor 画参与者：participant 为方框，actor 为小人（名字在下方）。y 为顶边。
func drawActor(c *ctx, a *seqActor, cx, y float64, bottom bool) []scene.Item {
	d := c.th.Diagram
	if !a.actor {
		return []scene.Item{
			&scene.Rect{X: cx - a.w/2, Y: y, W: a.w, H: a.h, R: 3, Fill: d.ActorFill, Stroke: d.ActorStroke, SW: 1.2},
			text(cx, y+a.h/2, a.label, seqFont, d.NodeText, "middle", "middle", false),
		}
	}
	col := d.ActorStroke
	sw := 1.6
	hy := y + 7
	return []scene.Item{
		&scene.Circle{CX: cx, CY: hy, R: 6.5, Fill: d.ActorFill, Stroke: col, SW: sw},
		&scene.Line{X1: cx, Y1: hy + 6.5, X2: cx, Y2: hy + 20, Stroke: col, SW: sw},
		&scene.Line{X1: cx - 11, Y1: hy + 11, X2: cx + 11, Y2: hy + 11, Stroke: col, SW: sw},
		&scene.Line{X1: cx, Y1: hy + 20, X2: cx - 9, Y2: hy + 30, Stroke: col, SW: sw, Cap: "round"},
		&scene.Line{X1: cx, Y1: hy + 20, X2: cx + 9, Y2: hy + 30, Stroke: col, SW: sw, Cap: "round"},
		text(cx, y+38, a.label, seqFont, d.NodeText, "middle", "top", false),
	}
}
