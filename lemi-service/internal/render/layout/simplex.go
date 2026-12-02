package layout

import "math"

// nsEdge 是网络单纯形的一条边：约束 val[v] - val[u] >= minlen，目标是最小化 Σ weight·(val[v] - val[u])。
// 分层（val = 层号）与横坐标分配（val = x，辅助图见 position.go）共用同一个求解器（Gansner 等人 1993 的做法）。
type nsEdge struct {
	u, v           int
	minlen, weight float64
}

const nsEps = 1e-6

// networkSimplex 求解：返回每个顶点的取值，每个连通分量的最小值归零。输入图必须无环（有环时丢掉成环的边保证结束）。
// maxIter 限制换基次数，超过时返回当前（可行但不一定最优）的解。
func networkSimplex(n int, in []nsEdge, maxIter int) []float64 {
	edges := mergeEdges(in)
	val, edges := longestPath(n, edges)
	adj := make([][]int, n)
	for i, e := range edges {
		adj[e.u] = append(adj[e.u], i)
		adj[e.v] = append(adj[e.v], i)
	}
	ns := &nsState{edges: edges, adj: adj, val: val,
		inTree: make([]bool, n), treeEdge: make([]bool, len(edges)), cut: make([]float64, len(edges)),
		parent: make([]int, n), low: make([]int, n), lim: make([]int, n)}
	for _, comp := range components(n, edges) {
		if len(comp.nodes) > 1 && len(comp.edges) > 0 {
			ns.solve(comp, maxIter)
		}
		lo := math.Inf(1)
		for _, v := range comp.nodes {
			lo = math.Min(lo, val[v])
		}
		for _, v := range comp.nodes {
			val[v] -= lo
		}
	}
	return val
}

// mergeEdges 合并重边（同向）：minlen 取大、权重相加；去掉自环。
func mergeEdges(in []nsEdge) []nsEdge {
	type key struct{ u, v int }
	idx := map[key]int{}
	out := make([]nsEdge, 0, len(in))
	for _, e := range in {
		if e.u == e.v {
			continue
		}
		k := key{e.u, e.v}
		if i, ok := idx[k]; ok {
			out[i].minlen = math.Max(out[i].minlen, e.minlen)
			out[i].weight += e.weight
			continue
		}
		idx[k] = len(out)
		out = append(out, e)
	}
	return out
}

// longestPath 给出初始可行解：源点为 0，其余取所有入边 val[u]+minlen 的最大值。发现环时丢掉环内的边重算。
func longestPath(n int, edges []nsEdge) ([]float64, []nsEdge) {
	for {
		val := make([]float64, n)
		indeg := make([]int, n)
		out := make([][]int, n)
		for i, e := range edges {
			indeg[e.v]++
			out[e.u] = append(out[e.u], i)
		}
		queue := make([]int, 0, n)
		for v := 0; v < n; v++ {
			if indeg[v] == 0 {
				queue = append(queue, v)
			}
		}
		done := make([]bool, n)
		for k := 0; k < len(queue); k++ {
			u := queue[k]
			done[u] = true
			for _, i := range out[u] {
				e := edges[i]
				val[e.v] = math.Max(val[e.v], val[u]+e.minlen)
				indeg[e.v]--
				if indeg[e.v] == 0 {
					queue = append(queue, e.v)
				}
			}
		}
		if len(queue) == n {
			return val, edges
		}
		// 有环：去掉两端都没处理到的边（环与环下游），重新计算
		kept := edges[:0:0]
		for _, e := range edges {
			if done[e.u] || done[e.v] {
				kept = append(kept, e)
			}
		}
		if len(kept) == len(edges) {
			kept = nil
			for _, e := range edges {
				if done[e.u] {
					kept = append(kept, e)
				}
			}
		}
		edges = kept
	}
}

type component struct{ nodes, edges []int }

func components(n int, edges []nsEdge) []component {
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for _, e := range edges {
		a, b := find(e.u), find(e.v)
		if a != b {
			parent[a] = b
		}
	}
	idx := map[int]int{}
	var out []component
	for v := 0; v < n; v++ {
		r := find(v)
		i, ok := idx[r]
		if !ok {
			i = len(out)
			idx[r] = i
			out = append(out, component{})
		}
		out[i].nodes = append(out[i].nodes, v)
	}
	for i, e := range edges {
		c := idx[find(e.u)]
		out[c].edges = append(out[c].edges, i)
	}
	return out
}

type nsState struct {
	edges    []nsEdge
	adj      [][]int
	val      []float64
	inTree   []bool
	treeEdge []bool
	cut      []float64
	parent   []int // 树上通往父节点的边，-1 = 根
	low, lim []int
	post     []int // 后序
	pre      []int // 先序
}

func (s *nsState) slack(e int) float64 {
	x := s.edges[e]
	return s.val[x.v] - s.val[x.u] - x.minlen
}

func (s *nsState) other(e, v int) int {
	if s.edges[e].u == v {
		return s.edges[e].v
	}
	return s.edges[e].u
}

func (s *nsState) solve(c component, maxIter int) {
	root := c.nodes[0]
	s.feasibleTree(c, root)
	s.initLowLim(root)
	s.initCutValues()
	for it := 0; it < maxIter; it++ {
		leave := -1
		for _, e := range c.edges {
			if s.treeEdge[e] && s.cut[e] < -nsEps {
				leave = e
				break
			}
		}
		if leave < 0 {
			return
		}
		enter := s.enterEdge(c, leave)
		if enter < 0 {
			return
		}
		s.treeEdge[leave] = false
		s.treeEdge[enter] = true
		s.initLowLim(root)
		s.initCutValues()
		s.updateValues()
	}
}

// feasibleTree 从根开始长出由紧边（slack = 0）组成的生成树；长不动时把树整体平移到最近的非树边变紧。
func (s *nsState) feasibleTree(c component, root int) {
	tree := []int{root}
	s.inTree[root] = true
	tight := func() {
		stack := append([]int(nil), tree...)
		for len(stack) > 0 {
			v := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, e := range s.adj[v] {
				w := s.other(e, v)
				if !s.inTree[w] && math.Abs(s.slack(e)) < nsEps {
					s.inTree[w] = true
					s.treeEdge[e] = true
					tree = append(tree, w)
					stack = append(stack, w)
				}
			}
		}
	}
	for {
		tight()
		if len(tree) >= len(c.nodes) {
			return
		}
		best, bestSlack := -1, math.Inf(1)
		for _, e := range c.edges {
			x := s.edges[e]
			if s.inTree[x.u] != s.inTree[x.v] {
				if sl := s.slack(e); sl < bestSlack {
					best, bestSlack = e, sl
				}
			}
		}
		if best < 0 {
			return
		}
		delta := bestSlack
		if !s.inTree[s.edges[best].u] {
			delta = -delta
		}
		for _, v := range tree {
			s.val[v] += delta
		}
	}
}

// initLowLim 对树做深度优先编号：lim 为后序号，low 为子树里最小的后序号。
func (s *nsState) initLowLim(root int) {
	type frame struct{ v, i, low int }
	s.post = s.post[:0]
	s.pre = s.pre[:0]
	next := 1
	s.parent[root] = -1
	stack := []frame{{root, 0, next}}
	s.pre = append(s.pre, root)
	for len(stack) > 0 {
		f := &stack[len(stack)-1]
		if f.i < len(s.adj[f.v]) {
			e := s.adj[f.v][f.i]
			f.i++
			if !s.treeEdge[e] || e == s.parent[f.v] {
				continue
			}
			w := s.other(e, f.v)
			s.parent[w] = e
			s.pre = append(s.pre, w)
			stack = append(stack, frame{w, 0, next})
			continue
		}
		s.low[f.v] = f.low
		s.lim[f.v] = next
		next++
		s.post = append(s.post, f.v)
		stack = stack[:len(stack)-1]
	}
}

// initCutValues 按后序计算每条树边的切值（子节点先算）。
func (s *nsState) initCutValues() {
	for _, v := range s.post {
		pe := s.parent[v]
		if pe < 0 {
			continue
		}
		childIsTail := s.edges[pe].u == v
		cut := s.edges[pe].weight
		for _, e := range s.adj[v] {
			if e == pe {
				continue
			}
			isOut := s.edges[e].u == v
			pointsToHead := isOut == childIsTail
			w := s.edges[e].weight
			if pointsToHead {
				cut += w
			} else {
				cut -= w
			}
			if s.treeEdge[e] {
				if pointsToHead {
					cut -= s.cut[e]
				} else {
					cut += s.cut[e]
				}
			}
		}
		s.cut[pe] = cut
	}
}

func (s *nsState) isDesc(x, root int) bool {
	return s.low[root] <= s.lim[x] && s.lim[x] <= s.lim[root]
}

// enterEdge 选进入的边：跨过切开的两部分、方向相反、slack 最小的非树边。
func (s *nsState) enterEdge(c component, leave int) int {
	v, w := s.edges[leave].u, s.edges[leave].v
	tail, flip := v, false
	if s.lim[v] > s.lim[w] {
		tail, flip = w, true
	}
	best, bestSlack := -1, math.Inf(1)
	for _, e := range c.edges {
		if e == leave {
			continue
		}
		x := s.edges[e]
		if flip == s.isDesc(x.u, tail) && flip != s.isDesc(x.v, tail) {
			if sl := s.slack(e); sl < bestSlack {
				best, bestSlack = e, sl
			}
		}
	}
	return best
}

// updateValues 按树边重新推出各顶点的取值（树边都是紧的）。
func (s *nsState) updateValues() {
	for _, v := range s.pre {
		pe := s.parent[v]
		if pe < 0 {
			continue
		}
		p := s.other(pe, v)
		if s.edges[pe].u == v {
			s.val[v] = s.val[p] - s.edges[pe].minlen
		} else {
			s.val[v] = s.val[p] + s.edges[pe].minlen
		}
	}
}
