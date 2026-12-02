package layout

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	_ "github.com/LemonITCN/lemi/lemi-service/internal/render/golden" // 注册 -update 参数
)

func overlap(a, b Rect, gap float64) bool {
	return a.X < b.X+b.W+gap && b.X < a.X+a.W+gap && a.Y < b.Y+b.H+gap && b.Y < a.Y+a.H+gap
}

func checkNoOverlap(t *testing.T, res *Result) {
	t.Helper()
	ids := make([]string, 0, len(res.Nodes))
	for id := range res.Nodes {
		ids = append(ids, id)
	}
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if overlap(res.Nodes[ids[i]], res.Nodes[ids[j]], -0.5) {
				t.Fatalf("节点 %s %v 与 %s %v 重叠", ids[i], res.Nodes[ids[i]], ids[j], res.Nodes[ids[j]])
			}
		}
	}
}

func nodes(ids ...string) []Node {
	out := make([]Node, len(ids))
	for i, id := range ids {
		out[i] = Node{ID: id, W: 60, H: 30}
	}
	return out
}

func TestChainStraight(t *testing.T) {
	g := &Graph{Nodes: nodes("a", "b", "c"), Edges: []Edge{{From: "a", To: "b"}, {From: "b", To: "c"}}}
	res := Layout(g)
	a, b, c := res.Nodes["a"], res.Nodes["b"], res.Nodes["c"]
	if !(a.CY() < b.CY() && b.CY() < c.CY()) {
		t.Fatalf("TB 应自上而下：%v %v %v", a, b, c)
	}
	if math.Abs(a.CX()-b.CX()) > 0.01 || math.Abs(b.CX()-c.CX()) > 0.01 {
		t.Fatalf("链应对齐成直线：%v %v %v", a, b, c)
	}
	if d := b.Y - (a.Y + a.H); math.Abs(d-50) > 0.01 {
		t.Fatalf("层间距应为 50，实际 %v", d)
	}
	for _, r := range res.Edges {
		if len(r.Points) < 2 {
			t.Fatal("连线没有点")
		}
	}
}

func TestDirections(t *testing.T) {
	for _, dir := range []string{"LR", "RL", "BT"} {
		g := &Graph{Dir: dir, Nodes: nodes("a", "b"), Edges: []Edge{{From: "a", To: "b"}}}
		res := Layout(g)
		a, b := res.Nodes["a"], res.Nodes["b"]
		ok := false
		switch dir {
		case "LR":
			ok = a.CX() < b.CX() && math.Abs(a.CY()-b.CY()) < 0.01
		case "RL":
			ok = a.CX() > b.CX()
		case "BT":
			ok = a.CY() > b.CY()
		}
		if !ok {
			t.Fatalf("%s 方向不对：%v %v", dir, a, b)
		}
		if r := res.Edges[0]; r.Points[0] != [2]float64{a.CX(), a.CY()} {
			t.Fatalf("%s 连线应从起点中心出发：%v", dir, r.Points)
		}
	}
}

func TestCycle(t *testing.T) {
	g := &Graph{Nodes: nodes("a", "b", "c"), Edges: []Edge{{From: "a", To: "b"}, {From: "b", To: "c"}, {From: "c", To: "a"}}}
	res := Layout(g)
	if !(res.Nodes["a"].CY() < res.Nodes["b"].CY() && res.Nodes["b"].CY() < res.Nodes["c"].CY()) {
		t.Fatalf("去环应保留先写的方向：%v", res.Nodes)
	}
	back := res.Edges[2]
	if back.Points[0][1] < back.Points[len(back.Points)-1][1] {
		t.Fatalf("回边应从 c 指回 a：%v", back.Points)
	}
}

// 计算输出里相邻层之间的连线交叉数（按段与段相交）。
func crossCount(res *Result) int {
	n := 0
	type seg struct{ a, b [2]float64 }
	var segs []seg
	var owner []int
	for i, r := range res.Edges {
		for k := 1; k < len(r.Points); k++ {
			segs = append(segs, seg{r.Points[k-1], r.Points[k]})
			owner = append(owner, i)
		}
	}
	ccw := func(a, b, c [2]float64) float64 { return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0]) }
	for i := range segs {
		for j := i + 1; j < len(segs); j++ {
			if owner[i] == owner[j] {
				continue
			}
			s1, s2 := segs[i], segs[j]
			d1, d2 := ccw(s1.a, s1.b, s2.a), ccw(s1.a, s1.b, s2.b)
			d3, d4 := ccw(s2.a, s2.b, s1.a), ccw(s2.a, s2.b, s1.b)
			if d1*d2 < -1e-6 && d3*d4 < -1e-6 {
				n++
			}
		}
	}
	return n
}

func TestCrossingsReduced(t *testing.T) {
	// 朴素顺序（输入顺序）下 a→d、b→c、a→e、b→f 有交叉
	g := &Graph{Nodes: nodes("a", "b", "c", "d", "e", "f"), Edges: []Edge{{From: "a", To: "d"}, {From: "b", To: "c"}, {From: "a", To: "f"}, {From: "b", To: "e"}}}
	res := Layout(g)
	if c := crossCount(res); c != 0 {
		t.Fatalf("应能排成无交叉，实际 %d", c)
	}
	checkNoOverlap(t, res)
}

func TestClustersContainMembers(t *testing.T) {
	g := &Graph{
		Nodes: []Node{
			{ID: "a1", W: 50, H: 30, Cluster: "one"}, {ID: "a2", W: 50, H: 30, Cluster: "one"},
			{ID: "b1", W: 50, H: 30, Cluster: "two"}, {ID: "b2", W: 50, H: 30, Cluster: "inner"},
			{ID: "c1", W: 50, H: 30}, {ID: "c2", W: 50, H: 30},
		},
		Clusters: []Cluster{{ID: "one", LabelW: 40, LabelH: 20}, {ID: "two", LabelW: 120, LabelH: 20}, {ID: "inner", Parent: "two", LabelW: 30, LabelH: 18}, {ID: "empty", LabelW: 50, LabelH: 18}},
		Edges:    []Edge{{From: "c1", To: "a2"}, {From: "a1", To: "a2"}, {From: "b1", To: "b2"}, {From: "one", To: "two"}, {From: "c1", To: "c2"}, {From: "two", To: "c2"}, {From: "a1", To: "b2", LabelW: 40, LabelH: 16}},
	}
	res := Layout(g)
	checkNoOverlap(t, res)
	member := map[string][]string{"one": {"a1", "a2"}, "two": {"b1", "b2"}, "inner": {"b2"}}
	for cl, ms := range member {
		rc := res.Clusters[cl]
		for id, n := range res.Nodes {
			in := n.X >= rc.X-0.01 && n.Y >= rc.Y-0.01 && n.X+n.W <= rc.X+rc.W+0.01 && n.Y+n.H <= rc.Y+rc.H+0.01
			isMember := false
			for _, m := range ms {
				if m == id {
					isMember = true
				}
			}
			if isMember && !in {
				t.Fatalf("子图 %s %v 没框住 %s %v", cl, rc, id, n)
			}
			if !isMember && overlap(rc, n, -0.5) {
				t.Fatalf("子图 %s %v 压到了别的节点 %s %v", cl, rc, id, n)
			}
		}
	}
	if two, inner := res.Clusters["two"], res.Clusters["inner"]; !(inner.X >= two.X && inner.Y >= two.Y && inner.X+inner.W <= two.X+two.W && inner.Y+inner.H <= two.Y+two.H) {
		t.Fatalf("内层子图应在外层里面：%v %v", inner, two)
	}
	if one, two := res.Clusters["one"], res.Clusters["two"]; overlap(one, two, -0.5) {
		t.Fatalf("兄弟子图重叠：%v %v", one, two)
	}
	if res.Clusters["two"].W < 120 {
		t.Fatalf("子图应容纳标题宽度：%v", res.Clusters["two"])
	}
	if _, ok := res.Clusters["empty"]; !ok {
		t.Fatal("空子图也要有框")
	}
	// 子图端点的连线裁到框上
	e := res.Edges[3]
	if !e.FromCluster || !e.ToCluster || len(e.Points) < 2 {
		t.Fatalf("子图之间的连线：%+v", e)
	}
	one := res.Clusters["one"]
	if p := e.Points[0]; math.Abs(p[1]-(one.Y+one.H)) > 0.5 && math.Abs(p[0]-one.X) > 0.5 && math.Abs(p[0]-(one.X+one.W)) > 0.5 && math.Abs(p[1]-one.Y) > 0.5 {
		t.Fatalf("连线起点应在子图边框上：%v %v", p, one)
	}
	if !res.Edges[6].HasLabel {
		t.Fatal("带文字的连线应给出文字位置")
	}
}

func TestSelfLoopAndParallel(t *testing.T) {
	g := &Graph{Nodes: nodes("a", "b"), Edges: []Edge{{From: "a", To: "a", LabelW: 30, LabelH: 14}, {From: "a", To: "b"}, {From: "a", To: "b"}}}
	res := Layout(g)
	lp := res.Edges[0]
	a := res.Nodes["a"]
	if !lp.Loop || len(lp.Points) != 4 || lp.Points[1][0] <= a.X+a.W {
		t.Fatalf("自环应画在节点右侧：%+v %v", lp, a)
	}
	if !lp.HasLabel || lp.Label[0] <= a.X+a.W {
		t.Fatalf("自环文字应在右侧：%+v", lp)
	}
	p1, p2 := res.Edges[1].Points, res.Edges[2].Points
	if len(p1) != 3 || len(p2) != 3 || math.Abs(p1[1][0]-p2[1][0]) < 10 {
		t.Fatalf("平行边应分开：%v %v", p1, p2)
	}
	checkNoOverlap(t, res)
}

func TestRandomGraphs(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for k := 0; k < 30; k++ {
		n := 5 + rng.Intn(40)
		g := &Graph{Dir: []string{"TB", "LR", "BT", "RL"}[k%4]}
		ncl := rng.Intn(4)
		for c := 0; c < ncl; c++ {
			cl := Cluster{ID: fmt.Sprintf("c%d", c), LabelW: 30 + float64(rng.Intn(80)), LabelH: 18}
			if c > 0 && rng.Intn(2) == 0 {
				cl.Parent = fmt.Sprintf("c%d", rng.Intn(c))
			}
			g.Clusters = append(g.Clusters, cl)
		}
		for i := 0; i < n; i++ {
			nd := Node{ID: fmt.Sprintf("n%d", i), W: 30 + float64(rng.Intn(90)), H: 20 + float64(rng.Intn(30))}
			if ncl > 0 && rng.Intn(3) == 0 {
				nd.Cluster = fmt.Sprintf("c%d", rng.Intn(ncl))
			}
			g.Nodes = append(g.Nodes, nd)
		}
		m := n + rng.Intn(n)
		for i := 0; i < m; i++ {
			e := Edge{From: fmt.Sprintf("n%d", rng.Intn(n)), To: fmt.Sprintf("n%d", rng.Intn(n))}
			if rng.Intn(4) == 0 {
				e.LabelW, e.LabelH = 40, 14
			}
			if ncl > 0 && rng.Intn(10) == 0 {
				e.To = fmt.Sprintf("c%d", rng.Intn(ncl))
			}
			g.Edges = append(g.Edges, e)
		}
		res := Layout(g)
		checkNoOverlap(t, res)
		if len(res.Nodes) != n {
			t.Fatalf("节点数不对：%d/%d", len(res.Nodes), n)
		}
		for i, r := range res.Edges {
			for _, p := range r.Points {
				if math.IsNaN(p[0]) || math.IsNaN(p[1]) {
					t.Fatalf("第 %d 条连线有 NaN：%v", i, r.Points)
				}
			}
		}
	}
}

func TestPerformance(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	g := &Graph{}
	for i := 0; i < 150; i++ {
		g.Nodes = append(g.Nodes, Node{ID: fmt.Sprintf("t%d", i), W: 160, H: 40 + float64(rng.Intn(200))})
	}
	for i := 1; i < 150; i++ {
		g.Edges = append(g.Edges, Edge{From: fmt.Sprintf("t%d", rng.Intn(i)), To: fmt.Sprintf("t%d", i)})
		if rng.Intn(2) == 0 {
			g.Edges = append(g.Edges, Edge{From: fmt.Sprintf("t%d", rng.Intn(i)), To: fmt.Sprintf("t%d", i)})
		}
	}
	start := time.Now()
	res := Layout(g)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("150 个节点布局太慢：%v", d)
	}
	checkNoOverlap(t, res)
}
