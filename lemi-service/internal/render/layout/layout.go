// Package layout 是分层布局（Sugiyama 框架），Mermaid 的流程图、状态图、类图、ER 图与 ER 标签页的自动布局共用：
//
//  1. 去环：深度优先找回边并反向（按输入顺序，先写的方向优先）；
//  2. 分层：网络单纯形（总边长最短），层号翻倍，连线文字占中间一层（同 dagre）；
//  3. 长边插虚拟节点；
//  4. 交叉最小化：重心法上下多轮扫描，子图在每一层都是连续的一块，兄弟子图在各层的先后一致；
//  5. 坐标分配：在辅助图上再跑一次网络单纯形（让连线尽量直，Gansner 等人的做法），再在不增加总长的前提下把节点
//     挪到邻居的中位区间中点（父节点居中）；子图的左右边框是共享变量，所以子图框住自己的节点、不压别的节点；
//  6. 方向 TB/BT/LR/RL 由 TB 布局旋转、翻转得到。
//
// 结果里的连线是折线点（起止点在节点中心，由调用方按节点形状裁到边框上）。
package layout

import (
	"math"
	"sort"
	"strings"
)

// Graph 是要布局的图。尺寸都是屏幕方向上的宽高（LR/RL 时由本包内部换轴）。
type Graph struct {
	Dir        string  // TB（默认）/ TD / BT / LR / RL
	NodeSep    float64 // 同一层相邻节点的间距，默认 50
	EdgeSep    float64 // 同一层相邻连线的间距，默认 20
	RankSep    float64 // 相邻两层节点的间距，默认 50
	ClusterPad float64 // 子图边框到里面节点的距离，默认 12
	Nodes      []Node
	Edges      []Edge
	Clusters   []Cluster
}

// Node 是节点。
type Node struct {
	ID      string
	W, H    float64
	Cluster string // 所在的最内层子图，空 = 不在子图里
}

// Cluster 是子图。标题放在框的上边（在框内，占 LabelH 高）。
type Cluster struct {
	ID             string
	Parent         string
	LabelW, LabelH float64
}

// Edge 是连线。From/To 可以是节点也可以是子图。
type Edge struct {
	From, To       string
	LabelW, LabelH float64 // 连线文字尺寸，0 = 没有
	MinLen         int     // 至少跨几层，默认 1
	Weight         float64 // 拉直的权重，默认 1
}

// Rect 是矩形：左上角与宽高。
type Rect struct{ X, Y, W, H float64 }

// CX 中心 x。
func (r Rect) CX() float64 { return r.X + r.W/2 }

// CY 中心 y。
func (r Rect) CY() float64 { return r.Y + r.H/2 }

// Route 是一条连线的走向（按输入的 From → To 方向）。
type Route struct {
	Points      [][2]float64 // 起点、拐点、终点；节点端点在节点中心，子图端点已裁到子图边框上
	Label       [2]float64   // 文字中心（HasLabel 时）
	HasLabel    bool
	Loop        bool // 自环：Points 已落在节点边框上，不要再裁
	FromCluster bool
	ToCluster   bool
}

// Result 是布局结果，坐标从 (0, 0) 起。
type Result struct {
	W, H     float64
	Nodes    map[string]Rect
	Clusters map[string]Rect
	Edges    []Route // 与输入的 Edges 一一对应；端点不存在的连线 Points 为空
}

// 分层图里的节点类型。
const (
	kReal = iota
	kDummy
	kLabel
	kBorderL
	kBorderR
)

type lnode struct {
	kind    int
	rank    int
	w, h    float64 // 内部方向：w 沿层内（x），h 沿层间（y）
	cl      int     // 所在子图（边框标记为它所属的子图）
	orig    int     // 实节点：节点下标；边框：子图下标
	loopExt float64 // 右侧为自环预留的宽度
}

type ledge struct {
	u, v int
	w    float64
}

type endp struct{ node, cl int }

type routeInfo struct {
	ok       bool
	loop     bool
	flat     bool
	reversed bool
	from, to endp
	chain    []int // 分层图节点链（低层 → 高层）
	label    int   // 文字虚拟节点，-1 = 没有
}

type loopInfo struct {
	edge, node int
	lw, lh     float64
	k          int // 同一节点上的第几个自环
}

type lay struct {
	g                     *Graph
	dir                   string
	nsep, esep, rsep, pad float64

	// 子图
	clIdx      map[string]int
	clParent   []int
	clDepth    []int
	clChildren [][]int
	clMembers  [][]int // 子树里全部实节点
	clTop      []int
	clBottom   []int
	titleRank  []float64 // 标题占层间方向的高度（TB/BT）
	titleOrder []float64 // 标题占层内方向的宽度（LR/RL）
	minOrderW  []float64 // 子图在层内方向的最小宽度（TB/BT 时容纳标题）
	markL      [][]int   // [子图][层 - clTop] → 左边框标记
	markR      [][]int
	gorder     []int // 兄弟子图之间的全局先后

	// 实节点（含空子图的占位节点）
	nodeIdx map[string]int
	nodeIDs []string
	nodeCl  []int
	nodeW   []float64 // 内部方向
	nodeH   []float64
	holder  []bool // 空子图的占位节点
	rank    []int

	// 分层图
	ln      []lnode
	le      []ledge
	out, in [][]int
	layers  [][]int
	pos     []int
	maxRank int

	routes []routeInfo
	loops  []loopInfo

	x              []float64 // 分层图节点的 x（内部方向）
	clX            [][2]float64
	y              []float64 // 每层中心 y
	hmax           []float64
	topExt, botExt []float64 // 子图边框在层外占的距离
}

// Layout 布局。
func Layout(g *Graph) *Result {
	s := &lay{g: g}
	s.init()
	s.build()
	s.rankNodes()
	s.buildLayered()
	s.order()
	s.positionX()
	s.positionY()
	return s.output()
}

func (s *lay) init() {
	s.dir = strings.ToUpper(strings.TrimSpace(s.g.Dir))
	switch s.dir {
	case "BT", "LR", "RL":
	default:
		s.dir = "TB"
	}
	def := func(v, d float64) float64 {
		if v <= 0 {
			return d
		}
		return v
	}
	s.nsep = def(s.g.NodeSep, 50)
	s.esep = def(s.g.EdgeSep, 20)
	s.rsep = def(s.g.RankSep, 50)
	s.pad = def(s.g.ClusterPad, 12)
}

func (s *lay) horizontal() bool { return s.dir == "LR" || s.dir == "RL" }

// inner 把屏幕方向的宽高换成内部方向（层内 w、层间 h）。
func (s *lay) inner(w, h float64) (float64, float64) {
	if s.horizontal() {
		return h, w
	}
	return w, h
}

func (s *lay) build() {
	g := s.g
	s.clIdx = map[string]int{}
	for _, c := range g.Clusters {
		if c.ID == "" {
			continue
		}
		if _, dup := s.clIdx[c.ID]; dup {
			continue
		}
		s.clIdx[c.ID] = len(s.clParent)
		s.clParent = append(s.clParent, -1)
	}
	nc := len(s.clParent)
	s.titleRank = make([]float64, nc)
	s.titleOrder = make([]float64, nc)
	s.minOrderW = make([]float64, nc)
	seen := map[string]bool{}
	for _, c := range g.Clusters {
		i, ok := s.clIdx[c.ID]
		if !ok || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		if p, ok := s.clIdx[c.Parent]; ok && p != i {
			s.clParent[i] = p
		}
		if s.horizontal() {
			s.titleOrder[i] = c.LabelH
		} else {
			s.titleRank[i] = c.LabelH
			s.minOrderW[i] = c.LabelW + 2*s.pad
		}
	}
	// 断开父子关系里的环
	for i := range s.clParent {
		steps := 0
		for p := s.clParent[i]; p >= 0; p = s.clParent[p] {
			steps++
			if p == i || steps > nc {
				s.clParent[i] = -1
				break
			}
		}
	}
	s.clDepth = make([]int, nc)
	s.clChildren = make([][]int, nc)
	for i := range s.clParent {
		for p := s.clParent[i]; p >= 0; p = s.clParent[p] {
			s.clDepth[i]++
		}
		if p := s.clParent[i]; p >= 0 {
			s.clChildren[p] = append(s.clChildren[p], i)
		}
	}
	s.nodeIdx = map[string]int{}
	addNode := func(id string, w, h float64, cl int, holder bool) {
		iw, ih := s.inner(w, h)
		s.nodeIdx[id] = len(s.nodeIDs)
		s.nodeIDs = append(s.nodeIDs, id)
		s.nodeW = append(s.nodeW, math.Max(iw, 0))
		s.nodeH = append(s.nodeH, math.Max(ih, 0))
		s.nodeCl = append(s.nodeCl, cl)
		s.holder = append(s.holder, holder)
	}
	for _, n := range g.Nodes {
		if _, dup := s.nodeIdx[n.ID]; dup || n.ID == "" {
			continue
		}
		if _, isCl := s.clIdx[n.ID]; isCl {
			continue // 与子图同名：当子图处理
		}
		cl := -1
		if c, ok := s.clIdx[n.Cluster]; ok {
			cl = c
		}
		addNode(n.ID, n.W, n.H, cl, false)
	}
	s.clMembers = make([][]int, nc)
	for v, cl := range s.nodeCl {
		for c := cl; c >= 0; c = s.clParent[c] {
			s.clMembers[c] = append(s.clMembers[c], v)
		}
	}
	// 空子图放一个看不见的占位节点，保证画得出框
	for c := 0; c < nc; c++ {
		if len(s.clMembers[c]) == 0 {
			id := "\x00holder:" + itoa(c)
			addNode(id, 60, 24, c, true)
			v := len(s.nodeIDs) - 1
			for p := c; p >= 0; p = s.clParent[p] {
				s.clMembers[p] = append(s.clMembers[p], v)
			}
		}
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}

func (s *lay) resolve(id string) (endp, bool) {
	if c, ok := s.clIdx[id]; ok {
		return endp{node: -1, cl: c}, true
	}
	if v, ok := s.nodeIdx[id]; ok {
		return endp{node: v, cl: -1}, true
	}
	return endp{}, false
}

func (s *lay) isAncestor(a, b int) bool { // a 是 b 的祖先（或相同）
	for c := b; c >= 0; c = s.clParent[c] {
		if c == a {
			return true
		}
	}
	return false
}

func (s *lay) members(e endp) []int {
	if e.node >= 0 {
		return []int{e.node}
	}
	return s.clMembers[e.cl]
}

// rankNodes 分层：子图端点经过一个「闸门」顶点连到子图的全部成员，保证整组在另一端之前/之后。
func (s *lay) rankNodes() {
	g := s.g
	n := len(s.nodeIDs)
	verts := n
	var edges []nsEdge
	s.routes = make([]routeInfo, len(g.Edges))
	loopCount := map[int]int{}
	for i, e := range g.Edges {
		a, ok1 := s.resolve(e.From)
		b, ok2 := s.resolve(e.To)
		if !ok1 || !ok2 {
			continue
		}
		r := &s.routes[i]
		r.from, r.to, r.label = a, b, -1
		minlen := float64(max(1, e.MinLen)) * 2
		w := e.Weight
		if w <= 0 {
			w = 1
		}
		if a.node >= 0 && b.node >= 0 {
			r.ok = true
			if a.node == b.node {
				r.loop = true
				lw, lh := s.inner(e.LabelW, e.LabelH)
				s.loops = append(s.loops, loopInfo{edge: i, node: a.node, lw: lw, lh: lh, k: loopCount[a.node]})
				loopCount[a.node]++
				continue
			}
			edges = append(edges, nsEdge{a.node, b.node, minlen, w})
			continue
		}
		// 子图端点：子图与自己的成员或子孙子图相连时不约束分层
		if a.cl >= 0 && b.cl >= 0 && (s.isAncestor(a.cl, b.cl) || s.isAncestor(b.cl, a.cl)) {
			continue
		}
		if a.cl >= 0 && b.node >= 0 && s.isAncestor(a.cl, s.nodeCl[b.node]) {
			continue
		}
		if b.cl >= 0 && a.node >= 0 && s.isAncestor(b.cl, s.nodeCl[a.node]) {
			continue
		}
		r.ok = true
		us, vs := s.members(a), s.members(b)
		gate := verts
		verts++
		for _, u := range us {
			edges = append(edges, nsEdge{u, gate, minlen / 2, w / float64(len(us))})
		}
		for _, v := range vs {
			edges = append(edges, nsEdge{gate, v, minlen / 2, w / float64(len(vs))})
		}
	}
	edges = removeCycles(verts, edges)
	val := networkSimplex(verts, edges, 20*verts+200)
	s.rank = make([]int, n)
	for v := 0; v < n; v++ {
		s.rank[v] = int(math.Round(val[v]))
	}
}

// removeCycles 深度优先找回边并反向（顶点与出边都按输入顺序访问）。
func removeCycles(n int, edges []nsEdge) []nsEdge {
	out := make([][]int, n)
	for i, e := range edges {
		out[e.u] = append(out[e.u], i)
	}
	state := make([]uint8, n)
	rev := make([]bool, len(edges))
	type frame struct{ v, i int }
	for s := 0; s < n; s++ {
		if state[s] != 0 {
			continue
		}
		state[s] = 1
		stack := []frame{{s, 0}}
		for len(stack) > 0 {
			f := &stack[len(stack)-1]
			if f.i < len(out[f.v]) {
				e := out[f.v][f.i]
				f.i++
				w := edges[e].v
				switch state[w] {
				case 1:
					rev[e] = true
				case 0:
					state[w] = 1
					stack = append(stack, frame{w, 0})
				}
				continue
			}
			state[f.v] = 2
			stack = stack[:len(stack)-1]
		}
	}
	res := make([]nsEdge, len(edges))
	for i, e := range edges {
		if rev[i] {
			e.u, e.v = e.v, e.u
		}
		res[i] = e
	}
	return res
}

func (s *lay) lca(a, b int) int {
	for a >= 0 && b >= 0 && a != b {
		if s.clDepth[a] >= s.clDepth[b] {
			a = s.clParent[a]
		} else {
			b = s.clParent[b]
		}
	}
	if a < 0 || b < 0 {
		return -1
	}
	return a
}

// ctx 是连线端点所在的子图层级：节点为它所在的子图，子图端点为它的父子图（连线画在子图外面）。
func (s *lay) ctx(e endp) int {
	if e.node >= 0 {
		return s.nodeCl[e.node]
	}
	return s.clParent[e.cl]
}

func (s *lay) addLNode(n lnode) int {
	s.ln = append(s.ln, n)
	s.out = append(s.out, nil)
	s.in = append(s.in, nil)
	return len(s.ln) - 1
}

func (s *lay) addLEdge(u, v int, w float64) {
	s.le = append(s.le, ledge{u, v, w})
	i := len(s.le) - 1
	s.out[u] = append(s.out[u], i)
	s.in[v] = append(s.in[v], i)
}

func (s *lay) buildLayered() {
	n := len(s.nodeIDs)
	for v := 0; v < n; v++ {
		s.addLNode(lnode{kind: kReal, rank: s.rank[v], w: s.nodeW[v], h: s.nodeH[v], cl: s.nodeCl[v], orig: v})
		s.maxRank = max(s.maxRank, s.rank[v])
	}
	for _, lp := range s.loops {
		ext := 25 + 14*float64(lp.k) + lp.lw
		if lp.lw > 0 {
			ext += 6
		}
		s.ln[lp.node].loopExt = math.Max(s.ln[lp.node].loopExt, ext)
	}
	for i := range s.routes {
		r := &s.routes[i]
		if !r.ok || r.loop {
			continue
		}
		e := s.g.Edges[i]
		u := s.pickRep(r.from, true)
		v := s.pickRep(r.to, false)
		ru, rv := s.rank[u], s.rank[v]
		if ru > rv {
			u, v, ru, rv = v, u, rv, ru
			r.reversed = true
		}
		w := e.Weight
		if w <= 0 {
			w = 1
		}
		if ru == rv {
			r.flat = true
			r.chain = []int{u, v}
			continue
		}
		cl := s.lca(s.ctx(r.from), s.ctx(r.to))
		mid := (ru + rv) / 2
		hasLabel := e.LabelW > 0 && e.LabelH > 0
		chain := []int{u}
		prev := u
		for k := ru + 1; k < rv; k++ {
			d := lnode{kind: kDummy, rank: k, cl: cl, orig: i}
			if hasLabel && k == mid {
				d.kind = kLabel
				d.w, d.h = s.inner(e.LabelW, e.LabelH)
			}
			id := s.addLNode(d)
			if d.kind == kLabel {
				r.label = id
			}
			s.addLEdge(prev, id, w)
			chain = append(chain, id)
			prev = id
		}
		s.addLEdge(prev, v, w)
		r.chain = append(chain, v)
	}
	// 子图的层跨度与边框标记
	nc := len(s.clParent)
	s.clTop = make([]int, nc)
	s.clBottom = make([]int, nc)
	s.markL = make([][]int, nc)
	s.markR = make([][]int, nc)
	for c := 0; c < nc; c++ {
		top, bot := math.MaxInt, -1
		for _, v := range s.clMembers[c] {
			top = min(top, s.rank[v])
			bot = max(bot, s.rank[v])
		}
		s.clTop[c], s.clBottom[c] = top, bot
		for r := top; r <= bot; r++ {
			s.markL[c] = append(s.markL[c], s.addLNode(lnode{kind: kBorderL, rank: r, cl: c, orig: c}))
			s.markR[c] = append(s.markR[c], s.addLNode(lnode{kind: kBorderR, rank: r, cl: c, orig: c}))
		}
	}
}

// pickRep 选子图端点的代表成员：起点取层号最大的成员，终点取层号最小的成员。
func (s *lay) pickRep(e endp, source bool) int {
	if e.node >= 0 {
		return e.node
	}
	best := -1
	for _, v := range s.clMembers[e.cl] {
		if best < 0 || (source && s.rank[v] > s.rank[best]) || (!source && s.rank[v] < s.rank[best]) {
			best = v
		}
	}
	return best
}

// ---------- 交叉最小化 ----------

func (s *lay) isMarker(v int) bool { return s.ln[v].kind == kBorderL || s.ln[v].kind == kBorderR }

// ownerAt 返回 v 在子图 c 这一级属于哪个子子图；-1 表示 v 直接在 c 里。
func (s *lay) ownerAt(v, c int) int {
	n := s.ln[v]
	d := n.cl
	if !s.isMarker(v) && d == c {
		return -1
	}
	for d >= 0 && s.clParent[d] != c {
		d = s.clParent[d]
	}
	if d < 0 {
		return -1
	}
	return d
}

func (s *lay) order() {
	s.layers = make([][]int, s.maxRank+1)
	// 初始顺序：按层号从小到大深度优先
	idx := make([]int, 0, len(s.ln))
	for v := range s.ln {
		if !s.isMarker(v) {
			idx = append(idx, v)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool { return s.ln[idx[a]].rank < s.ln[idx[b]].rank })
	visited := make([]bool, len(s.ln))
	var stack []int
	for _, start := range idx {
		if visited[start] {
			continue
		}
		stack = append(stack[:0], start)
		for len(stack) > 0 {
			v := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if visited[v] {
				continue
			}
			visited[v] = true
			s.layers[s.ln[v].rank] = append(s.layers[s.ln[v].rank], v)
			for k := len(s.out[v]) - 1; k >= 0; k-- {
				if w := s.le[s.out[v][k]].v; !visited[w] {
					stack = append(stack, w)
				}
			}
		}
	}
	for v := range s.ln {
		if s.isMarker(v) {
			s.layers[s.ln[v].rank] = append(s.layers[s.ln[v].rank], v)
		}
	}
	s.pos = make([]int, len(s.ln))
	s.updatePos()
	// 兄弟子图的初始先后：按第一次出现
	s.gorder = make([]int, len(s.clParent))
	seen := make([]bool, len(s.clParent))
	cnt := 0
	for _, layer := range s.layers {
		for _, v := range layer {
			for c := s.ln[v].cl; c >= 0; c = s.clParent[c] {
				if !seen[c] {
					seen[c] = true
					s.gorder[c] = cnt
					cnt++
				}
			}
		}
	}
	for r := range s.layers {
		s.sortLayer(r, nil, 0, false)
	}
	s.updatePos()
	if len(s.le) == 0 {
		return
	}
	best := s.copyLayers()
	bestCC := s.crossings()
	for i, lastBest := 0, 0; lastBest < 4 && i < 24 && bestCC > 0; i, lastBest = i+1, lastBest+1 {
		biasRight := i%4 >= 2
		if i%2 == 0 {
			for r := 1; r <= s.maxRank; r++ {
				s.sortLayer(r, s.bary(r, true), len(s.layers[r-1]), biasRight)
				s.updatePos()
			}
		} else {
			for r := s.maxRank - 1; r >= 0; r-- {
				s.sortLayer(r, s.bary(r, false), len(s.layers[r+1]), biasRight)
				s.updatePos()
			}
		}
		s.updateGorder()
		if cc := s.crossings(); cc < bestCC {
			best, bestCC, lastBest = s.copyLayers(), cc, 0
		}
	}
	s.layers = best
	s.updatePos()
	s.updateGorder()
	for r := range s.layers {
		s.sortLayer(r, nil, 0, false)
	}
	s.updatePos()
}

func (s *lay) copyLayers() [][]int {
	out := make([][]int, len(s.layers))
	for i, l := range s.layers {
		out[i] = append([]int(nil), l...)
	}
	return out
}

func (s *lay) updatePos() {
	for _, l := range s.layers {
		for i, v := range l {
			s.pos[v] = i
		}
	}
}

// bary 计算第 r 层各节点相对相邻固定层的重心；没有邻居的为 NaN。
func (s *lay) bary(r int, down bool) []float64 {
	out := make([]float64, len(s.layers[r]))
	for i, v := range s.layers[r] {
		sum, wsum := 0.0, 0.0
		var list []int
		if down {
			list = s.in[v]
		} else {
			list = s.out[v]
		}
		for _, e := range list {
			o := s.le[e].u
			if !down {
				o = s.le[e].v
			}
			sum += s.le[e].w * float64(s.pos[o])
			wsum += s.le[e].w
		}
		if wsum > 0 {
			out[i] = sum / wsum
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}

// sortLayer 按重心排第 r 层：子图成块、兄弟子图按全局先后。keys 为 nil 时只按现有顺序整理成块。
func (s *lay) sortLayer(r int, keys []float64, adjLen int, biasRight bool) {
	layer := s.layers[r]
	key := map[int]float64{}
	scale := 1.0
	if keys != nil {
		for i, v := range layer {
			if !math.IsNaN(keys[i]) {
				key[v] = keys[i]
			}
		}
		// 没有邻居的节点按现在的相对位置折算到相邻层的坐标，尽量留在原处
		if len(layer) > 1 && adjLen > 1 {
			scale = float64(adjLen-1) / float64(len(layer)-1)
		}
	}
	cur := map[int]float64{}
	for i, v := range layer {
		cur[v] = float64(i) * scale
	}
	s.layers[r] = s.arrange(-1, layer, key, cur, r, biasRight)
}

type unit struct {
	node  int
	cl    int
	items []int
	k     float64
	first int
}

func (s *lay) arrange(c int, items []int, key, cur map[int]float64, r int, biasRight bool) []int {
	var units []*unit
	clUnit := map[int]*unit{}
	for i, v := range items {
		o := s.ownerAt(v, c)
		if o < 0 {
			units = append(units, &unit{node: v, cl: -1, first: i})
			continue
		}
		u := clUnit[o]
		if u == nil {
			u = &unit{node: -1, cl: o, first: i}
			clUnit[o] = u
			units = append(units, u)
		}
		u.items = append(u.items, v)
	}
	for _, u := range units {
		if u.cl < 0 {
			if k, ok := key[u.node]; ok {
				u.k = k
			} else {
				u.k = cur[u.node]
			}
			continue
		}
		sum, n := 0.0, 0
		for _, v := range u.items {
			if k, ok := key[v]; ok && !s.isMarker(v) {
				sum += k
				n++
			}
		}
		if n == 0 {
			for _, v := range u.items {
				sum += cur[v]
				n++
			}
		}
		u.k = sum / float64(max(n, 1))
	}
	sort.SliceStable(units, func(a, b int) bool {
		ka, kb := units[a].k, units[b].k
		if math.Abs(ka-kb) > 1e-9 {
			return ka < kb
		}
		if biasRight {
			return units[a].first > units[b].first
		}
		return units[a].first < units[b].first
	})
	// 兄弟子图在各层的先后一致：子图块占的位置按全局先后重新填
	var slots []int
	var cls []*unit
	for i, u := range units {
		if u.cl >= 0 {
			slots = append(slots, i)
			cls = append(cls, u)
		}
	}
	sort.SliceStable(cls, func(a, b int) bool { return s.gorder[cls[a].cl] < s.gorder[cls[b].cl] })
	for i, si := range slots {
		units[si] = cls[i]
	}
	out := make([]int, 0, len(items))
	for _, u := range units {
		if u.cl < 0 {
			out = append(out, u.node)
			continue
		}
		var inner []int
		for _, v := range u.items {
			if s.isMarker(v) && s.ln[v].cl == u.cl {
				continue
			}
			inner = append(inner, v)
		}
		k := r - s.clTop[u.cl]
		out = append(out, s.markL[u.cl][k])
		out = append(out, s.arrange(u.cl, inner, key, cur, r, biasRight)...)
		out = append(out, s.markR[u.cl][k])
	}
	return out
}

// updateGorder 按各子图在各层的平均相对位置重排兄弟子图的全局先后。
func (s *lay) updateGorder() {
	nc := len(s.clParent)
	if nc == 0 {
		return
	}
	avg := make([]float64, nc)
	for c := 0; c < nc; c++ {
		sum := 0.0
		for k := range s.markL[c] {
			r := s.clTop[c] + k
			n := float64(max(len(s.layers[r])-1, 1))
			sum += (float64(s.pos[s.markL[c][k]]) + float64(s.pos[s.markR[c][k]])) / 2 / n
		}
		avg[c] = sum / float64(max(len(s.markL[c]), 1))
	}
	groups := map[int][]int{}
	for c := 0; c < nc; c++ {
		groups[s.clParent[c]] = append(groups[s.clParent[c]], c)
	}
	for _, list := range groups {
		sort.SliceStable(list, func(a, b int) bool {
			if math.Abs(avg[list[a]]-avg[list[b]]) > 1e-9 {
				return avg[list[a]] < avg[list[b]]
			}
			return s.gorder[list[a]] < s.gorder[list[b]]
		})
		for i, c := range list {
			s.gorder[c] = i
		}
	}
	s.updatePos()
}

// crossings 统计相邻两层之间的加权交叉数（树状数组）。
func (s *lay) crossings() float64 {
	s.updatePos()
	total := 0.0
	type pe struct {
		a, b int
		w    float64
	}
	for r := 0; r < s.maxRank; r++ {
		var list []pe
		for _, v := range s.layers[r] {
			for _, e := range s.out[v] {
				w := s.le[e].v
				if s.ln[w].rank == r+1 {
					list = append(list, pe{s.pos[v], s.pos[w], s.le[e].w})
				}
			}
		}
		if len(list) < 2 {
			continue
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].a != list[j].a {
				return list[i].a < list[j].a
			}
			return list[i].b < list[j].b
		})
		n := len(s.layers[r+1])
		tree := make([]float64, n+1)
		sumAll := 0.0
		for _, p := range list {
			// 已加入的、下端位置 > p.b 的权重和
			le := 0.0
			for i := p.b + 1; i > 0; i -= i & -i {
				le += tree[i]
			}
			total += p.w * (sumAll - le)
			for i := p.b + 1; i <= n; i += i & -i {
				tree[i] += p.w
			}
			sumAll += p.w
		}
	}
	return total
}
