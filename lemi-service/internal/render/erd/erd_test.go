package erd

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

var darkCases = map[string]bool{"auto": true}

func load(t *testing.T, f string) Request {
	t.Helper()
	raw, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("没有测试数据：%v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		t.Run(name, func(t *testing.T) {
			req := load(t, f)
			th := theme.Get("light", nil)
			golden.Assert(t, filepath.Join("testdata", name+".svg"), []byte(SVG(req, th, "")))
			if darkCases[name] {
				golden.Assert(t, filepath.Join("testdata", name+".dark.svg"), []byte(SVG(req, theme.Get("dark", nil), "")))
			}
			res := Render(req, th)
			checkStructure(t, req, res)
		})
	}
}

func overlap(a, b [4]float64) bool {
	return a[0] < b[0]+b[2] && b[0] < a[0]+a[2] && a[1] < b[1]+b[3] && b[1] < a[1]+a[3]
}

// checkStructure 检查场景结构（连线组在最底下、每张表一个 group）、给定位置照用、自动布局不重叠。
func checkStructure(t *testing.T, req Request, res Result) {
	t.Helper()
	if len(res.Nodes) != len(req.Tables) {
		t.Fatalf("表数 %d，期望 %d", len(res.Nodes), len(req.Tables))
	}
	items := res.Scene.Items
	if g, ok := items[0].(*scene.Group); !ok || g.ID != EdgesID {
		t.Fatal("第一个元素应是连线组")
	}
	for _, it := range items[1:] {
		g, ok := it.(*scene.Group)
		if !ok {
			t.Fatal("表应是 group")
		}
		n, ok := res.Nodes[g.ID]
		if !ok || n[0] != g.TX || n[1] != g.TY {
			t.Fatalf("group %s 的位置与 nodes 不一致", g.ID)
		}
	}
	for k, p := range req.Positions {
		if n := res.Nodes[k]; n[0] != p[0] || n[1] != p[1] {
			t.Fatalf("给定位置没有照用：%s %v %v", k, n, p)
		}
	}
	keys := make([]string, 0, len(res.Nodes))
	for k := range res.Nodes {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			a, b := res.Nodes[keys[i]], res.Nodes[keys[j]]
			_, ga := req.Positions[keys[i]]
			_, gb := req.Positions[keys[j]]
			if !(ga && gb) && overlap(a, b) {
				t.Fatalf("表 %s %v 与 %s %v 重叠", keys[i], a, keys[j], b)
			}
		}
	}
	// 连线的提示与外键一一对应，且 Edges 单独算出来的与整图里的一致
	e := Edges(res.Nodes, res.FKs, theme.Get("light", nil))
	inScene := items[0].(*scene.Group)
	if len(e.Items) != len(inScene.Items) {
		t.Fatalf("Edges 结果与整图的连线不一致：%d %d", len(e.Items), len(inScene.Items))
	}
	for i := range e.Tips {
		if e.Tips[i].Title != res.Scene.Tips[i].Title {
			t.Fatal("连线提示的顺序应与整图前几个提示一致")
		}
	}
}

func TestRowsAndMarkers(t *testing.T) {
	req := load(t, "testdata/auto.json")
	res := Render(req, theme.Get("light", nil))
	var fk FK
	for _, f := range res.FKs {
		if f.Name == "fk_users_org" {
			fk = f
		}
	}
	// users 的 org_id 是第 3 行：30 + 2*22 + 11
	if fk.FromY != 85 || fk.ToY != 41 || !fk.Nullable {
		t.Fatalf("外键行位置/可空不对：%+v", fk)
	}
	if !strings.Contains(fk.Label, "users(org_id) → orgs(id)") {
		t.Fatalf("提示文字：%s", fk.Label)
	}
	// 自动布局：被引用的 orgs 在 users 左边
	if res.Nodes["orgs"][0] >= res.Nodes["users"][0] {
		t.Fatalf("被引用的表应在左边：%v %v", res.Nodes["orgs"], res.Nodes["users"])
	}
	// 命中：表头命中返回表 key
	n := res.Nodes["orders"]
	h := res.Scene.HitTest(n[0]+n[2]/2, n[1]+10, nil)
	if h.ID != "orders" {
		t.Fatalf("应命中 orders：%+v", h)
	}
}

func TestCompactAndTypes(t *testing.T) {
	req := load(t, "testdata/compact.json")
	res := Render(req, theme.Get("light", nil))
	// compact：users 只剩 id 与 org_id 两行
	if h := res.Nodes["users"][3]; h != headH+2*rowH+padB {
		t.Fatalf("只显示键列时高度不对：%v", h)
	}
	if w := res.Nodes["tags"][2]; w > maxW {
		t.Fatalf("超长表名应截断：%v", w)
	}
}

func TestEmpty(t *testing.T) {
	res := Render(Request{}, nil)
	if res.Scene == nil || len(res.Nodes) != 0 {
		t.Fatal("空图")
	}
	if s := SVG(Request{}, nil, ""); !strings.HasPrefix(s, "<svg") {
		t.Fatal("空图 SVG")
	}
	// 外键指向不存在的表时忽略
	res = Render(Request{Tables: []Table{{Key: "a", Name: "a"}}, FKs: []FK{{From: "a", To: "zz"}}}, nil)
	if len(res.FKs) != 0 {
		t.Fatal("悬空外键应忽略")
	}
}

func bigCase(n, m int) (map[string][4]float64, []FK) {
	rng := rand.New(rand.NewSource(1))
	nodes := map[string][4]float64{}
	for i := 0; i < n; i++ {
		nodes[fmt.Sprintf("t%d", i)] = [4]float64{float64(i%10) * 300, float64(i/10) * 260, 180, 30 + 22*float64(1+rng.Intn(8))}
	}
	var fks []FK
	for i := 0; i < m; i++ {
		fks = append(fks, FK{From: fmt.Sprintf("t%d", rng.Intn(n)), To: fmt.Sprintf("t%d", rng.Intn(n)), FromCols: []string{"x_id"}, ToCols: []string{"id"},
			Name: fmt.Sprintf("fk%d", i), FromY: 63, ToY: 41})
	}
	return nodes, fks
}

func TestEdgesFast(t *testing.T) {
	nodes, fks := bigCase(100, 200)
	th := theme.Get("light", nil)
	Edges(nodes, fks, th)
	const runs = 50
	start := time.Now()
	for i := 0; i < runs; i++ {
		Edges(nodes, fks, th)
	}
	avg := time.Since(start) / runs
	t.Logf("100 张表、200 条外键：每次 %v", avg)
	if avg > 10*time.Millisecond { // 本机约 0.15 ms；CI 与竞态检测下慢很多，只防退化
		t.Fatalf("重算连线太慢：%v", avg)
	}
}

func BenchmarkEdges(b *testing.B) {
	nodes, fks := bigCase(100, 200)
	th := theme.Get("light", nil)
	for i := 0; i < b.N; i++ {
		Edges(nodes, fks, th)
	}
}

func TestAutoLayoutLarge(t *testing.T) {
	var req Request
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 80; i++ {
		tb := Table{Key: fmt.Sprintf("t%d", i), Name: fmt.Sprintf("table_%d", i)}
		for c := 0; c < 2+rng.Intn(10); c++ {
			tb.Columns = append(tb.Columns, Column{Name: fmt.Sprintf("col_%d", c), Type: "INT", PK: c == 0})
		}
		req.Tables = append(req.Tables, tb)
	}
	for i := 1; i < 80; i++ {
		if rng.Intn(3) > 0 {
			req.FKs = append(req.FKs, FK{From: fmt.Sprintf("t%d", i), FromCols: []string{"col_1"}, To: fmt.Sprintf("t%d", rng.Intn(i)), ToCols: []string{"col_0"}})
		}
	}
	start := time.Now()
	res := Render(req, nil)
	d := time.Since(start)
	t.Logf("80 张表自动布局：%v", d)
	if d > 3*time.Second {
		t.Fatalf("80 张表自动布局太慢：%v", d)
	}
	checkStructure(t, req, res)
	for _, n := range res.Nodes {
		if math.IsNaN(n[0]) || math.IsNaN(n[1]) {
			t.Fatal("位置有 NaN")
		}
	}
}
