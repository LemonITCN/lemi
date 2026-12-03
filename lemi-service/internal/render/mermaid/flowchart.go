package mermaid

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/layout"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

type fnode struct {
	id, label string
	shape     string // rect round stadium sub cyl circle dcircle diamond hexagon para paraAlt trap trapAlt flag
	classes   []string
	style     map[string]string
	cluster   string
	order     int
}

type flink struct {
	line       string // solid dotted thick invis
	head, tail string // 终点、起点的标记
	length     int
	label      string
}

type fedge struct {
	from, to string
	flink
	style map[string]string
	no    int
}

type fcluster struct {
	id, title, parent string
}

type flowchart struct {
	dir      string
	nodes    map[string]*fnode
	order    []string
	edges    []*fedge
	clusters []*fcluster
	clIdx    map[string]*fcluster
	stack    []string
	classDef map[string]map[string]string
	linkSt   map[int]map[string]string
	linkDef  map[string]string
	autoID   int
}

func renderFlowchart(c *ctx, lines []srcLine) (*scene.Scene, *Error) {
	f := &flowchart{dir: "TB", nodes: map[string]*fnode{}, clIdx: map[string]*fcluster{}, classDef: map[string]map[string]string{},
		linkSt: map[int]map[string]string{}}
	head := strings.Fields(lines[0].s)
	if len(head) > 1 {
		d := strings.ToUpper(strings.TrimSuffix(head[1], ";"))
		switch d {
		case "TB", "TD", "BT", "LR", "RL":
			f.dir = d
		default:
			return nil, &Error{Line: lines[0].no, Message: "不认识的方向 " + head[1] + "（可用 TB、TD、BT、LR、RL）"}
		}
	}
	// 头一行后面可能跟着语句（graph TD; A-->B）
	rest := ""
	if i := strings.IndexByte(lines[0].s, ';'); i >= 0 {
		rest = lines[0].s[i+1:]
	}
	if strings.TrimSpace(rest) != "" {
		if err := f.parseLine(rest, lines[0].no); err != nil {
			return nil, err
		}
	}
	for _, l := range lines[1:] {
		if err := f.parseLine(l.s, l.no); err != nil {
			return nil, err
		}
	}
	if len(f.stack) > 0 {
		return nil, &Error{Line: lines[len(lines)-1].no, Message: "子图 " + f.stack[len(f.stack)-1] + " 缺少 end"}
	}
	return f.render(c), nil
}

// splitStatements 按不在引号、括号里的分号切开一行里的多条语句。
func splitStatements(s string) []string {
	var out []string
	depth := 0
	inQ := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; {
		case ch == '"':
			inQ = !inQ
		case inQ:
		case ch == '[' || ch == '(' || ch == '{':
			depth++
		case ch == ']' || ch == ')' || ch == '}':
			if depth > 0 {
				depth--
			}
		case ch == ';' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func (f *flowchart) parseLine(s string, no int) *Error {
	for _, st := range splitStatements(s) {
		st = strings.TrimSpace(st)
		if st == "" {
			continue
		}
		if err := f.statement(st, no); err != nil {
			return err
		}
	}
	return nil
}

func hasKeyword(s, kw string) (string, bool) {
	if len(s) < len(kw) || !strings.EqualFold(s[:len(kw)], kw) {
		return "", false
	}
	if len(s) == len(kw) {
		return "", true
	}
	if r := s[len(kw)]; r == ' ' || r == '\t' {
		return strings.TrimSpace(s[len(kw):]), true
	}
	return "", false
}

func (f *flowchart) current() string {
	if len(f.stack) == 0 {
		return ""
	}
	return f.stack[len(f.stack)-1]
}

func (f *flowchart) statement(s string, no int) *Error {
	if rest, ok := hasKeyword(s, "subgraph"); ok {
		id, title := "", ""
		switch {
		case rest == "":
			f.autoID++
			id = fmt.Sprintf("subGraph%d", f.autoID)
		case strings.HasPrefix(rest, `"`):
			f.autoID++
			id = fmt.Sprintf("subGraph%d", f.autoID)
			title = cleanLabel(rest)
		default:
			if i := strings.IndexAny(rest, "[("); i > 0 && (strings.HasSuffix(rest, "]") || strings.HasSuffix(rest, ")")) {
				id = strings.TrimSpace(rest[:i])
				title = cleanLabel(rest[i+1 : len(rest)-1])
			} else if strings.ContainsAny(rest, " \t") {
				f.autoID++
				id = fmt.Sprintf("subGraph%d", f.autoID)
				title = cleanLabel(rest)
			} else {
				id = rest
			}
		}
		if title == "" {
			title = id
		}
		if _, dup := f.clIdx[id]; dup {
			return &Error{Line: no, Message: "子图 " + id + " 重复定义"}
		}
		cl := &fcluster{id: id, title: title, parent: f.current()}
		f.clusters = append(f.clusters, cl)
		f.clIdx[id] = cl
		f.stack = append(f.stack, id)
		return nil
	}
	if strings.EqualFold(s, "end") {
		if len(f.stack) == 0 {
			return &Error{Line: no, Message: "多余的 end（没有对应的 subgraph）"}
		}
		f.stack = f.stack[:len(f.stack)-1]
		return nil
	}
	if _, ok := hasKeyword(s, "direction"); ok {
		return nil // 子图里的方向：统一按整张图的方向布局
	}
	if rest, ok := hasKeyword(s, "classDef"); ok {
		names, body, _ := strings.Cut(rest, " ")
		st := parseStyle(body)
		for _, n := range strings.Split(names, ",") {
			if n = strings.TrimSpace(n); n != "" {
				f.classDef[n] = st
			}
		}
		return nil
	}
	if rest, ok := hasKeyword(s, "class"); ok {
		ids, cls, _ := strings.Cut(rest, " ")
		cls = strings.TrimSpace(strings.TrimSuffix(cls, ";"))
		for _, id := range strings.Split(ids, ",") {
			if id = strings.TrimSpace(id); id != "" {
				n := f.node(id)
				n.classes = append(n.classes, cls)
			}
		}
		return nil
	}
	if rest, ok := hasKeyword(s, "style"); ok {
		id, body, _ := strings.Cut(rest, " ")
		n := f.node(strings.TrimSpace(id))
		if n.style == nil {
			n.style = map[string]string{}
		}
		for k, v := range parseStyle(body) {
			n.style[k] = v
		}
		return nil
	}
	if rest, ok := hasKeyword(s, "linkStyle"); ok {
		which, body, _ := strings.Cut(rest, " ")
		st := parseStyle(body)
		if which == "default" {
			f.linkDef = st
			return nil
		}
		for _, p := range strings.Split(which, ",") {
			if k, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				f.linkSt[k] = st
			}
		}
		return nil
	}
	for _, kw := range []string{"click", "accTitle", "accDescr", "callback", "link"} {
		if strings.HasPrefix(s, kw+" ") || strings.HasPrefix(s, kw+":") {
			return nil
		}
	}
	return f.chain(s, no)
}

func (f *flowchart) node(id string) *fnode {
	n := f.nodes[id]
	if n == nil {
		n = &fnode{id: id, label: id, shape: "rect", order: len(f.order)}
		f.nodes[id] = n
		f.order = append(f.order, id)
	}
	return n
}

// mention 记录节点在当前子图里出现（第一次在某个子图里出现就归属该子图）。
func (f *flowchart) mention(id string) {
	if _, isCl := f.clIdx[id]; isCl {
		return
	}
	n := f.node(id)
	if cur := f.current(); cur != "" && n.cluster == "" && cur != id {
		n.cluster = cur
	}
}

// ---------- 链式语句：节点组 连线 节点组 … ----------

type cursor struct {
	s string
	p int
}

func (c *cursor) ws() {
	for c.p < len(c.s) && (c.s[c.p] == ' ' || c.s[c.p] == '\t') {
		c.p++
	}
}

func (c *cursor) eof() bool { return c.p >= len(c.s) }

func (c *cursor) peek(k int) byte {
	if c.p+k < len(c.s) {
		return c.s[c.p+k]
	}
	return 0
}

func (c *cursor) has(prefix string) bool { return strings.HasPrefix(c.s[c.p:], prefix) }

func isIDRune(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func (f *flowchart) chain(s string, no int) *Error {
	cur := &cursor{s: s}
	left, err := f.nodeGroup(cur, no)
	if err != nil {
		return err
	}
	for {
		cur.ws()
		if cur.eof() {
			return nil
		}
		lk, ok := parseLink(cur)
		if !ok {
			return &Error{Line: no, Message: "无法识别：" + strings.TrimSpace(cur.s[cur.p:])}
		}
		cur.ws()
		if cur.has("|") {
			end := strings.IndexByte(cur.s[cur.p+1:], '|')
			if end < 0 {
				return &Error{Line: no, Message: "连线文字缺少结尾的 |"}
			}
			lk.label = cleanLabel(cur.s[cur.p+1 : cur.p+1+end])
			cur.p += end + 2
		}
		right, err := f.nodeGroup(cur, no)
		if err != nil {
			return err
		}
		for _, a := range left {
			for _, b := range right {
				f.edges = append(f.edges, &fedge{from: a, to: b, flink: lk, no: no})
			}
		}
		left = right
	}
}

func (f *flowchart) nodeGroup(cur *cursor, no int) ([]string, *Error) {
	var ids []string
	for {
		cur.ws()
		id, err := f.nodeRef(cur, no)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
		cur.ws()
		if cur.has("&") {
			cur.p++
			continue
		}
		return ids, nil
	}
}

// 形状的开口与收口（按长的在前匹配）。
var shapeOpen = []struct{ open, kind string }{
	{"(((", "dcircle"}, {"((", "circle"}, {"([", "stadium"}, {"(", "round"},
	{"[[", "sub"}, {"[(", "cyl"}, {"[/", "slash"}, {`[\`, "bslash"}, {"[", "rect"},
	{"{{", "hexagon"}, {"{", "diamond"}, {">", "flag"},
}

var shapeClose = map[string]string{"dcircle": ")))", "circle": "))", "stadium": "])", "round": ")", "sub": "]]", "cyl": ")]",
	"rect": "]", "hexagon": "}}", "diamond": "}", "flag": "]"}

func (f *flowchart) nodeRef(cur *cursor, no int) (string, *Error) {
	start := cur.p
	for cur.p < len(cur.s) {
		r, size := utf8.DecodeRuneInString(cur.s[cur.p:])
		if isIDRune(r) {
			cur.p += size
			continue
		}
		// 节点 ID 里可以有单个连字符（node-1），连字符后面跟 - . > = 时是连线
		if r == '-' && cur.p > start {
			n := cur.peek(1)
			if n != 0 && n != '-' && n != '.' && n != '>' && n != '=' && n != ' ' && n != '\t' {
				cur.p++
				continue
			}
		}
		break
	}
	id := cur.s[start:cur.p]
	if id == "" {
		if cur.eof() {
			return "", &Error{Line: no, Message: "连线后面缺少节点"}
		}
		return "", &Error{Line: no, Message: "无法识别：" + strings.TrimSpace(cur.s[cur.p:])}
	}
	f.mention(id)
	// 形状与文字
	for _, so := range shapeOpen {
		if !cur.has(so.open) {
			continue
		}
		body := cur.s[cur.p+len(so.open):]
		var label, kind string
		consumed := 0
		if so.kind == "slash" || so.kind == "bslash" {
			t, rest, ok := readQuoted(body)
			i1, i2 := strings.Index(rest, "/]"), strings.Index(rest, `\]`)
			if !ok {
				t = ""
				rest = body
				i1, i2 = strings.Index(body, "/]"), strings.Index(body, `\]`)
			}
			end := -1
			closeSlash := false
			switch {
			case i1 >= 0 && (i2 < 0 || i1 < i2):
				end, closeSlash = i1, true
			case i2 >= 0:
				end = i2
			}
			if end < 0 {
				return "", &Error{Line: no, Message: "节点 " + id + " 的形状没有闭合"}
			}
			if ok {
				label = t
			} else {
				label = rest[:end]
			}
			consumed = len(body) - len(rest) + end + 2
			switch {
			case so.kind == "slash" && closeSlash:
				kind = "para"
			case so.kind == "slash":
				kind = "trap"
			case closeSlash:
				kind = "trapAlt"
			default:
				kind = "paraAlt"
			}
		} else {
			cl := shapeClose[so.kind]
			t, rest, ok := readQuoted(body)
			if ok {
				i := strings.Index(rest, cl)
				if i < 0 || strings.TrimSpace(rest[:i]) != "" {
					return "", &Error{Line: no, Message: "节点 " + id + " 的形状没有闭合"}
				}
				label = t
				consumed = len(body) - len(rest) + i + len(cl)
			} else {
				i := strings.Index(body, cl)
				if i < 0 {
					return "", &Error{Line: no, Message: "节点 " + id + " 的形状没有闭合（缺少 " + cl + "）"}
				}
				label = body[:i]
				consumed = i + len(cl)
			}
			kind = so.kind
		}
		cur.p += len(so.open) + consumed
		n := f.node(id)
		n.shape = kind
		n.label = cleanLabel(label)
		break
	}
	if cur.has(":::") {
		cur.p += 3
		s := cur.p
		for cur.p < len(cur.s) {
			r, size := utf8.DecodeRuneInString(cur.s[cur.p:])
			if !isIDRune(r) && r != '-' {
				break
			}
			cur.p += size
		}
		if cls := cur.s[s:cur.p]; cls != "" {
			n := f.node(id)
			n.classes = append(n.classes, cls)
		}
	}
	return id, nil
}

// readQuoted 读开头的 "…"：返回引号里的文字与剩下的部分。
func readQuoted(s string) (string, string, bool) {
	t := strings.TrimLeft(s, " \t")
	if !strings.HasPrefix(t, `"`) {
		return "", s, false
	}
	end := strings.IndexByte(t[1:], '"')
	if end < 0 {
		return "", s, false
	}
	return t[1 : 1+end], t[end+2:], true
}

// parseLink 识别一条连线：--> --- -.-> -.- ==> === ~~~ <--> o--o x--x --o --x，以及带文字的 -- 文字 --> 等写法。
func parseLink(cur *cursor) (flink, bool) {
	save := cur.p
	lk := flink{line: "solid", length: 1}
	// 起点标记
	switch {
	case cur.has("<") && (cur.peek(1) == '-' || cur.peek(1) == '='):
		lk.tail = headArrow
		cur.p++
	case (cur.has("o") || cur.has("x")) && (cur.peek(1) == '-' || cur.peek(1) == '=') && (cur.peek(2) == '-' || cur.peek(2) == '=' || cur.peek(2) == '.'):
		if cur.has("o") {
			lk.tail = headCircle
		} else {
			lk.tail = headCross
		}
		cur.p++
	}
	count := func(ch byte) int {
		n := 0
		for cur.p < len(cur.s) && cur.s[cur.p] == ch {
			n++
			cur.p++
		}
		return n
	}
	endHead := func() string {
		if cur.eof() {
			return ""
		}
		switch cur.s[cur.p] {
		case '>':
			cur.p++
			return headArrow
		case 'o', 'x':
			// o / x 后面紧跟字母数字时是下一个节点的名字
			n := cur.peek(1)
			if n != 0 && (n == '_' || n >= '0' && n <= '9' || n >= 'a' && n <= 'z' || n >= 'A' && n <= 'Z') {
				return ""
			}
			h := headCircle
			if cur.s[cur.p] == 'x' {
				h = headCross
			}
			cur.p++
			return h
		}
		return ""
	}
	switch {
	case cur.has("~~~"):
		n := count('~')
		lk.line = "invis"
		lk.length = max(1, n-2)
		return lk, true
	case cur.has("-."):
		cur.p++
		dots := count('.')
		if cur.has("-") {
			cur.p++
			lk.line = "dotted"
			lk.length = dots
			lk.head = endHead()
			return lk, true
		}
		// -. 文字 .->
		cur.ws()
		rest := cur.s[cur.p:]
		i := strings.Index(rest, ".-")
		if i < 0 {
			cur.p = save
			return lk, false
		}
		lk.label = cleanLabel(rest[:i])
		cur.p += i
		dots = count('.')
		count('-')
		lk.line = "dotted"
		lk.length = max(1, dots)
		lk.head = endHead()
		return lk, true
	case cur.has("--") || cur.has("=="):
		ch := cur.s[cur.p]
		if ch == '=' {
			lk.line = "thick"
		}
		n := count(ch)
		h := endHead()
		if n == 2 && h == "" && (cur.has(" ") || cur.has("\t")) {
			// -- 文字 --> / == 文字 ==>
			rest := cur.s[cur.p:]
			pat := string([]byte{ch, ch})
			i := strings.Index(rest, pat)
			if i < 0 {
				cur.p = save
				return lk, false
			}
			lk.label = cleanLabel(rest[:i])
			cur.p += i
			n = count(ch)
			h = endHead()
			if h != "" {
				lk.length = max(1, n-1)
			} else {
				lk.length = max(1, n-2)
			}
			lk.head = h
			return lk, true
		}
		if h != "" {
			lk.length = max(1, n-1)
		} else {
			if n < 3 {
				cur.p = save
				return lk, false
			}
			lk.length = max(1, n-2)
		}
		lk.head = h
		return lk, true
	}
	cur.p = save
	return lk, false
}

// ---------- 排版与绘制 ----------

type fstyled struct {
	style
	fontSize float64
}

func (f *flowchart) nodeStyle(c *ctx, n *fnode) fstyled {
	d := c.th.Diagram
	st := fstyled{style: style{fill: d.NodeFill, stroke: d.NodeStroke, color: d.NodeText, sw: 1}, fontSize: 14}
	if def, ok := f.classDef["default"]; ok {
		st.apply(def)
	}
	for _, cl := range n.classes {
		if m, ok := f.classDef[cl]; ok {
			st.apply(m)
		}
	}
	if n.style != nil {
		st.apply(n.style)
	}
	return st
}

// nodeSize 按形状算节点尺寸（文字已折好行）。
func (c *ctx) nodeSize(kind string, tw, th float64) (float64, float64) {
	padX, padY := 15.0, 9.0
	w, h := tw+2*padX, th+2*padY
	h = math.Max(h, 36)
	switch kind {
	case "circle":
		d := math.Max(tw, th) + 2*12
		return d, d
	case "dcircle":
		d := math.Max(tw, th) + 2*12 + 10
		return d, d
	case "diamond":
		s := (tw + 20) + (th + 16)
		s = math.Max(s, 60)
		return s, s
	case "hexagon":
		return w + h/2, h
	case "para", "paraAlt", "trap", "trapAlt":
		return w + h/3, h
	case "flag":
		return w + h/3, h
	case "stadium":
		return tw + h + 10, h
	case "sub":
		return w + 16, h
	case "cyl":
		ry := math.Max(4, math.Min(10, w/2/(2.5+w/50)))
		return w, h + 2*ry
	}
	return w, h
}

func (f *flowchart) render(c *ctx) *scene.Scene {
	th := c.th
	d := th.Diagram
	g := &layout.Graph{Dir: f.dir, NodeSep: 50, RankSep: 50, EdgeSep: 20, ClusterPad: 12}
	type nodeInfo struct {
		n      *fnode
		label  string
		tw, th float64
		st     fstyled
		w, h   float64
	}
	infos := map[string]*nodeInfo{}
	for _, id := range f.order {
		n := f.nodes[id]
		if _, isCl := f.clIdx[id]; isCl {
			continue
		}
		st := f.nodeStyle(c, n)
		font := scene.Font{Size: st.fontSize, Bold: st.bold}
		label := c.wrapText(n.label, font, c.labelWrapW(font.Size))
		tw, tht := c.textBox(label, font)
		w, h := c.nodeSize(n.shape, tw, tht)
		infos[id] = &nodeInfo{n: n, label: label, tw: tw, th: tht, st: st, w: w, h: h}
		g.Nodes = append(g.Nodes, layout.Node{ID: id, W: w, H: h, Cluster: n.cluster})
	}
	clTitle := map[string]string{}
	for _, cl := range f.clusters {
		t := cl.title
		tw, tht := c.textBox(t, scene.Font{Size: 13})
		clTitle[cl.id] = t
		g.Clusters = append(g.Clusters, layout.Cluster{ID: cl.id, Parent: cl.parent, LabelW: tw + 8, LabelH: tht + 6})
	}
	edgeLabel := make([]string, len(f.edges))
	for i, e := range f.edges {
		le := layout.Edge{From: e.from, To: e.to, MinLen: e.length}
		if e.label != "" {
			edgeLabel[i] = c.wrapText(e.label, scene.Font{Size: 12}, c.labelWrapW(12))
			w, h := c.textBox(edgeLabel[i], scene.Font{Size: 12})
			le.LabelW, le.LabelH = w+8, h+4
		}
		g.Edges = append(g.Edges, le)
	}
	res := layout.Layout(g)
	if compactSpacing(g, res) {
		res = layout.Layout(g)
	}
	b := scene.New(0, 0, "")
	eb := scene.New(0, 0, "") // 连线先排在这里，子图标题要避开它们
	var paths [][]scene.Seg
	// 连线
	shapes := map[string]*shape{}
	for id, in := range infos {
		rc, ok := res.Nodes[id]
		if !ok {
			continue
		}
		shapes[id] = &shape{kind: in.n.shape, cx: rc.CX(), cy: rc.CY(), w: in.w, h: in.h}
	}
	type lbl struct {
		x, y float64
		s    string
		col  string
	}
	var labels []lbl
	for i, e := range f.edges {
		r := res.Edges[i]
		if len(r.Points) < 2 || e.line == "invis" {
			continue
		}
		col, sw := d.Line, 1.6
		var dash []float64
		switch e.line {
		case "dotted":
			dash = []float64{3, 3}
		case "thick":
			sw = 3.5
		}
		lst := map[string]string{}
		for k, v := range f.linkDef {
			lst[k] = v
		}
		for k, v := range f.linkSt[i] {
			lst[k] = v
		}
		stc := style{stroke: col, sw: sw, dash: dash, color: d.EdgeText}
		stc.apply(lst)
		col, sw, dash = stc.stroke, stc.sw, stc.dash
		pts := r.Points
		if !r.Loop {
			var a, bb *shape
			if !r.FromCluster {
				a = shapes[e.from]
			}
			if !r.ToCluster {
				bb = shapes[e.to]
			}
			pts = clipRoute(pts, a, bb)
		}
		if len(pts) < 2 {
			continue
		}
		tipEnd, fromEnd := pts[len(pts)-1], pts[len(pts)-2]
		tipStart, fromStart := pts[0], pts[1]
		line := pts
		if e.head != "" {
			line = shortenEnd(line, headInset(e.head, sw))
		}
		if e.tail != "" {
			line = shortenStart(line, headInset(e.tail, sw))
		}
		pd := basis(line)
		paths = append(paths, pd)
		eb.Add(&scene.Path{D: pd, Stroke: col, SW: sw, Dash: dash, Cap: "round", Join: "round"})
		if e.head != "" {
			drawHead(eb, e.head, tipEnd, fromEnd, col, th.Bg, sw)
		}
		if e.tail != "" {
			drawHead(eb, e.tail, tipStart, fromStart, col, th.Bg, sw)
		}
		if r.HasLabel && edgeLabel[i] != "" {
			p := nearestOnPath(pd, r.Label)
			labels = append(labels, lbl{p[0], p[1], edgeLabel[i], stc.color})
		}
	}
	// 子图（外层先画），标题避开穿过的连线
	depth := func(id string) int {
		n := 0
		for p := f.clIdx[id].parent; p != ""; p = f.clIdx[p].parent {
			n++
		}
		return n
	}
	cls := append([]*fcluster(nil), f.clusters...)
	sortStable(len(cls), func(i, j int) bool { return depth(cls[i].id) < depth(cls[j].id) }, func(i, j int) { cls[i], cls[j] = cls[j], cls[i] })
	var late []*scene.Text // 躲不开连线的标题：画在连线上面
	for _, cl := range cls {
		rc, ok := res.Clusters[cl.id]
		if !ok {
			continue
		}
		b.Add(&scene.Rect{X: rc.X, Y: rc.Y, W: rc.W, H: rc.H, R: 4, Fill: d.ClusterFill, Stroke: d.ClusterStroke, SW: 1})
		tw, tht := c.textBox(clTitle[cl.id], scene.Font{Size: 13})
		tx, anchor, free := titleSpot(rc, tht+8, math.Min(tw, rc.W-16), paths)
		t := &scene.Text{X: tx, Y: rc.Y + 6, S: clTitle[cl.id], Size: 13, Color: d.ClusterText, Anchor: anchor, Baseline: "top", MaxW: rc.W - 16}
		if free {
			b.Add(t)
		} else {
			late = append(late, t)
		}
	}
	b.Add(eb.Items...)
	for _, t := range late {
		c.haloText(b, t, d.ClusterFill)
	}
	for _, l := range labels {
		c.labelBox(b, l.x, l.y, l.s, 12, l.col, d.EdgeLabelBg)
	}
	// 节点
	for _, id := range f.order {
		in := infos[id]
		sh := shapes[id]
		if in == nil || sh == nil {
			continue
		}
		drawNode(b, sh, in.st)
		b.Add(&scene.Text{X: sh.cx, Y: sh.cy, S: in.label, Size: in.st.fontSize, Color: in.st.color, Anchor: "middle", Baseline: "middle", Weight: boolWeight(in.st.bold)})
	}
	return c.finish(b.Items, res.W, res.H, b.Tips)
}

func boolWeight(b bool) int {
	if b {
		return 700
	}
	return 0
}

// drawNode 按形状画节点外框。
func drawNode(b *scene.Scene, sh *shape, st fstyled) {
	x0, y0 := sh.cx-sh.w/2, sh.cy-sh.h/2
	fill, stroke, sw, dash := st.fill, st.stroke, st.sw, st.dash
	if sw <= 0 {
		sw = 1
	}
	switch sh.kind {
	case "round":
		b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, R: 5, Fill: fill, Stroke: stroke, SW: sw, Dash: dash})
	case "stadium":
		b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, R: sh.h / 2, Fill: fill, Stroke: stroke, SW: sw, Dash: dash})
	case "circle":
		b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: sh.w / 2, Fill: fill, Stroke: stroke, SW: sw})
	case "dcircle":
		b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: sh.w / 2, Fill: fill, Stroke: stroke, SW: sw})
		b.Add(&scene.Circle{CX: sh.cx, CY: sh.cy, R: sh.w/2 - 5, Fill: fill, Stroke: stroke, SW: sw})
	case "sub":
		b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, Fill: fill, Stroke: stroke, SW: sw, Dash: dash})
		b.Add(&scene.Line{X1: x0 + 8, Y1: y0, X2: x0 + 8, Y2: y0 + sh.h, Stroke: stroke, SW: sw})
		b.Add(&scene.Line{X1: x0 + sh.w - 8, Y1: y0, X2: x0 + sh.w - 8, Y2: y0 + sh.h, Stroke: stroke, SW: sw})
	case "cyl":
		w := sh.w
		ry := math.Max(4, math.Min(10, w/2/(2.5+w/50)))
		rx := w / 2
		top := y0 + ry
		bot := y0 + sh.h - ry
		k := 0.5523
		body := scene.P().M(x0, top).
			C(x0, top-ry*k, sh.cx-rx*k, top-ry, sh.cx, top-ry).
			C(sh.cx+rx*k, top-ry, x0+w, top-ry*k, x0+w, top).
			L(x0+w, bot).
			C(x0+w, bot+ry*k, sh.cx+rx*k, bot+ry, sh.cx, bot+ry).
			C(sh.cx-rx*k, bot+ry, x0, bot+ry*k, x0, bot).Z()
		b.Add(&scene.Path{D: body.D, Fill: fill, Stroke: stroke, SW: sw, Dash: dash})
		front := scene.P().M(x0, top).
			C(x0, top+ry*k, sh.cx-rx*k, top+ry, sh.cx, top+ry).
			C(sh.cx+rx*k, top+ry, x0+w, top+ry*k, x0+w, top)
		b.Add(&scene.Path{D: front.D, Stroke: stroke, SW: sw})
	default:
		if poly := sh.polygon(); poly != nil {
			b.Add(&scene.Path{D: scene.P().Poly(poly, true).D, Fill: fill, Stroke: stroke, SW: sw, Dash: dash, Join: "round"})
			return
		}
		b.Add(&scene.Rect{X: x0, Y: y0, W: sh.w, H: sh.h, Fill: fill, Stroke: stroke, SW: sw, Dash: dash})
	}
}

// sortStable 稳定插入排序（数量很少的子图等用，避免引入 sort 的闭包开销）。
func sortStable(n int, less func(i, j int) bool, swap func(i, j int)) {
	for i := 1; i < n; i++ {
		for j := i; j > 0 && less(j, j-1); j-- {
			swap(j, j-1)
		}
	}
}
