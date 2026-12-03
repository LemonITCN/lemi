package mermaid

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// 这几个用例另外生成深色版本。
var darkCases = map[string]bool{"flowchart-basic": true, "sequence-blocks": true}

// 语法错误用例期望的行号。
var errorLines = map[string]int{"error-syntax": 3, "error-unsupported": 2, "error-block": 3}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.mmd")
	if err != nil || len(files) == 0 {
		t.Fatalf("没有测试数据：%v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".mmd")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			th := theme.Get("light", nil)
			sc, e := Render(string(raw), th, 0)
			if want, isErr := errorLines[name]; isErr {
				if e == nil || e.Line != want {
					t.Fatalf("应报第 %d 行的错误，实际 %+v", want, e)
				}
			} else if e != nil {
				t.Fatalf("不应出错：%v", e)
			}
			if sc == nil || sc.W <= 0 || sc.H <= 0 || len(sc.Items) == 0 {
				t.Fatalf("场景为空：%+v", sc)
			}
			golden.Assert(t, filepath.Join("testdata", name+".svg"), []byte(SVG(string(raw), th, "")))
			if darkCases[name] {
				golden.Assert(t, filepath.Join("testdata", name+".dark.svg"), []byte(SVG(string(raw), theme.Get("dark", nil), "")))
			}
			// 绘制指令能往返 JSON
			b, err := json.Marshal(sc)
			if err != nil {
				t.Fatal(err)
			}
			var back scene.Scene
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			b2, _ := json.Marshal(&back)
			if string(b) != string(b2) {
				t.Fatal("JSON 往返不一致")
			}
		})
	}
}

func TestEmptyAndGarbage(t *testing.T) {
	th := theme.Get("light", nil)
	for _, code := range []string{"", "   \n\n", "%% 只有注释", "```mermaid\n```", "graph XY\nA-->B", "flowchart TD\nA[未闭合 --> B",
		"sequenceDiagram\n???", "erDiagram\nA {\n  int\n}", "classDiagram\nclass A {", "stateDiagram-v2\nstate A {", "pie\n\"a\": x",
		"gantt\n  task :", "gantt\ndateFormat YYYY-MM-DD\n  t :after nope, 1d", "flowchart TD\nsubgraph a\nA-->B", "flowchart TD\nend"} {
		sc, e := Render(code, th, 0)
		if e == nil || e.Line < 1 || e.Message == "" {
			t.Errorf("%q 应报错，实际 %+v", code, e)
		}
		if sc == nil || len(sc.Items) == 0 {
			t.Errorf("%q 应画出错误信息", code)
		}
	}
}

func TestParseLinks(t *testing.T) {
	cases := []struct {
		in         string
		line, head string
		tail       string
		length     int
		label      string
	}{
		{"-->", "solid", headArrow, "", 1, ""},
		{"--->", "solid", headArrow, "", 2, ""},
		{"---", "solid", "", "", 1, ""},
		{"-.->", "dotted", headArrow, "", 1, ""},
		{"-..->", "dotted", headArrow, "", 2, ""},
		{"-.-", "dotted", "", "", 1, ""},
		{"==>", "thick", headArrow, "", 1, ""},
		{"===", "thick", "", "", 1, ""},
		{"<-->", "solid", headArrow, headArrow, 1, ""},
		{"--o", "solid", headCircle, "", 1, ""},
		{"--x", "solid", headCross, "", 1, ""},
		{"o--o", "solid", headCircle, headCircle, 1, ""},
		{"~~~", "invis", "", "", 1, ""},
		{"-- 文字 -->", "solid", headArrow, "", 1, "文字"},
		{"-. 虚线 .->", "dotted", headArrow, "", 1, "虚线"},
		{"== 粗 ==>", "thick", headArrow, "", 1, "粗"},
	}
	for _, c := range cases {
		cur := &cursor{s: c.in + " B"}
		lk, ok := parseLink(cur)
		if !ok || lk.line != c.line || lk.head != c.head || lk.tail != c.tail || lk.length != c.length || lk.label != c.label {
			t.Errorf("%s → %+v（ok=%v）", c.in, lk, ok)
		}
	}
}

func TestFlowchartModel(t *testing.T) {
	f := &flowchart{dir: "TB", nodes: map[string]*fnode{}, clIdx: map[string]*fcluster{}, classDef: map[string]map[string]string{}, linkSt: map[int]map[string]string{}}
	for i, l := range []string{`A["引号里 [括号] 也行"] --> B((圆)) & C{判断}`, "subgraph s1 [子图标题]", "D:::x --> E", "end", "node-1 --> D", "A-.->B; B==>C"} {
		if err := f.parseLine(l, i+1); err != nil {
			t.Fatalf("%s：%v", l, err)
		}
	}
	if f.nodes["A"].label != "引号里 [括号] 也行" || f.nodes["B"].shape != "circle" || f.nodes["C"].shape != "diamond" {
		t.Fatalf("节点解析不对：%+v %+v %+v", f.nodes["A"], f.nodes["B"], f.nodes["C"])
	}
	if f.nodes["D"].cluster != "s1" || f.nodes["E"].cluster != "s1" || f.clIdx["s1"].title != "子图标题" {
		t.Fatal("子图归属不对")
	}
	if len(f.nodes["D"].classes) != 1 || f.nodes["D"].classes[0] != "x" {
		t.Fatal(":::类名 没解析")
	}
	if _, ok := f.nodes["node-1"]; !ok {
		t.Fatal("带连字符的节点名")
	}
	if len(f.edges) != 6 {
		t.Fatalf("连线数 %d", len(f.edges))
	}
}

func TestCleanLabel(t *testing.T) {
	cases := map[string]string{
		`"a<br/>b"`:            "a\nb",
		"`**粗体** 文字`":          "粗体 文字",
		"x #quot;y#quot; #35;": `x "y" #`,
		"fa:fa-car Car":        "Car",
		"<b>加粗</b> &lt;x&gt;":  "加粗 <x>",
	}
	for in, want := range cases {
		if got := cleanLabel(in); got != want {
			t.Errorf("%q → %q，期望 %q", in, got, want)
		}
	}
}

func TestDates(t *testing.T) {
	cases := []struct{ f, s, want string }{
		{"YYYY-MM-DD", "2014-01-06", "2014-01-06T00:00:00Z"},
		{"YYYY-MM-DD HH:mm", "2024-03-01 08:30", "2024-03-01T08:30:00Z"},
		{"DD/MM/YYYY", "31/12/2023", "2023-12-31T00:00:00Z"},
		{"YYYYMMDD", "20240229", "2024-02-29T00:00:00Z"},
		{"X", "1700000000", "2023-11-14T22:13:20Z"},
	}
	for _, c := range cases {
		got, ok := parseDate(c.f, c.s)
		if !ok || got.Format(time.RFC3339) != c.want {
			t.Errorf("%s %s → %v %v", c.f, c.s, got, ok)
		}
	}
	for _, bad := range []string{"2014-13-01", "2014-02-30", "2014-1-1x", "abc"} {
		if _, ok := parseDate("YYYY-MM-DD", bad); ok {
			t.Errorf("%s 不应解析成功", bad)
		}
	}
	tm := time.Date(2024, 3, 5, 14, 7, 9, 0, time.UTC)
	if s := strftime("%Y-%m-%d %H:%M:%S %b %a %-d", tm); s != "2024-03-05 14:07:09 Mar Tue 5" {
		t.Fatalf("strftime：%s", s)
	}
}

func TestGanttResolve(t *testing.T) {
	sc, e := Render("gantt\ndateFormat YYYY-MM-DD\nexcludes weekends\nsection s\nA :a1, 2024-01-05, 2d\nB :after a1, 1d\nC :until a1", theme.Get("light", nil), 600)
	if e != nil || sc == nil {
		t.Fatalf("甘特图：%v", e)
	}
	g := &gantt{dateFormat: "YYYY-MM-DD", excluded: map[string]bool{}, weekends: true, byID: map[string]*gTask{}}
	start := time.Date(2024, 1, 5, 0, 0, 0, 0, time.UTC) // 周五
	end := g.skipExcluded(start, start.AddDate(0, 0, 2))
	if end.Format("2006-01-02") != "2024-01-09" {
		t.Fatalf("跳过周末后结束日应为 1 月 9 日，实际 %s", end.Format("2006-01-02"))
	}
}

// TestNoPanic 把每个用例按行、按字符截断，再随机删改字符，都不应 panic（流式输出时代码常常是半截的）。
func TestNoPanic(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.mmd")
	th := theme.Get("light", nil)
	rng := rand.New(rand.NewSource(11))
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		code := string(raw)
		try := func(s string) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s 截断后 panic：%v\n%s", f, r, s)
				}
			}()
			sc, _ := Render(s, th, 0)
			if sc == nil {
				t.Fatalf("%s：没有场景", f)
			}
		}
		for i := 0; i <= len(code); i += 3 {
			try(code[:i])
		}
		for k := 0; k < 60; k++ {
			b := []byte(code)
			for n := 0; n < 4 && len(b) > 0; n++ {
				p := rng.Intn(len(b))
				switch rng.Intn(3) {
				case 0:
					b = append(b[:p], b[p+1:]...)
				case 1:
					b[p] = "[](){}<>|-.=:;\"'x o&\n"[rng.Intn(21)]
				default:
					b = append(b[:p], append([]byte("-->"), b[p:]...)...)
				}
			}
			try(string(b))
		}
	}
}

func TestLargeFlowchart(t *testing.T) {
	var b strings.Builder
	b.WriteString("flowchart TD\n")
	rng := rand.New(rand.NewSource(2))
	for i := 1; i < 150; i++ {
		b.WriteString("  n" + strconv.Itoa(rng.Intn(i)) + " --> n" + strconv.Itoa(i) + "\n")
		if i%7 == 0 {
			b.WriteString("  n" + strconv.Itoa(i) + " -->|回到| n" + strconv.Itoa(rng.Intn(i)) + "\n")
		}
	}
	start := time.Now()
	sc, e := Render(b.String(), theme.Get("light", nil), 0)
	if e != nil || sc == nil {
		t.Fatalf("大图出错：%v", e)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("150 个节点的流程图太慢：%v", d)
	}
}

func TestHitTips(t *testing.T) {
	th := theme.Get("light", nil)
	sc, e := Render("pie\n\"a\": 1\n\"b\": 3", th, 0)
	if e != nil || len(sc.Tips) != 2 {
		t.Fatalf("饼图应给每个扇区一个提示：%v %d", e, len(sc.Tips))
	}
}

// 很扁的 LR 流程图收紧层间距；长标签按度量折行（单行约 20 个汉字宽）。
func TestCompactAndWrap(t *testing.T) {
	th := theme.Get("light", nil)
	raw, err := os.ReadFile("testdata/flowchart-shapes.mmd")
	if err != nil {
		t.Fatal(err)
	}
	sc, e := Render(string(raw), th, 0)
	if e != nil || sc.W > 1500 || sc.W < 1000 {
		t.Fatalf("14 个节点的 LR 链应收紧到约 1460 宽：%v %v", sc.W, e)
	}
	wrapped, e := Render("flowchart TD\n A[收到用户提交的退款申请后先核对订单状态、支付渠道与优惠券使用情况再决定后续流程] --> B[短]", th, 0)
	if e != nil {
		t.Fatal(e)
	}
	lines := 0
	scene.Walk(wrapped.Items, func(it scene.Item) bool {
		tx, ok := it.(*scene.Text)
		if !ok || !strings.HasPrefix(tx.S, "收到") {
			return true
		}
		limit := 20*th.M.Width("中", scene.Font{Size: tx.Size}) + 0.5
		for _, l := range scene.Lines(tx.S) {
			lines++
			if w := th.M.Width(l, scene.Font{Size: tx.Size}); w > limit {
				t.Errorf("一行 %q 宽 %.1f，超过约 20 个汉字宽 %.1f", l, w, limit)
			}
		}
		return true
	})
	if lines < 2 {
		t.Fatalf("长标签应折成多行：%d", lines)
	}
}
