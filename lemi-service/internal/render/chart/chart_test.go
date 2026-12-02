package chart

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// 测试数据里可选的附加字段（Prepare 会忽略它们）：_state 回放的动作、_camera 3D 视角、_size [宽, 高]。
type caseExtra struct {
	State  State         `json:"_state"`
	Camera *scene.Camera `json:"_camera"`
	Size   []float64     `json:"_size"`
}

// 这几个用例另外生成深色版本。
var darkCases = map[string]bool{"bar-basic": true, "pie-basic": true, "bar3d": true}

func renderCase(t *testing.T, raw []byte, th *theme.Theme) (*scene.Scene, string) {
	t.Helper()
	var ex caseExtra
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	c, err := Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	w, h := 640.0, 360.0
	if len(ex.Size) == 2 {
		w, h = ex.Size[0], ex.Size[1]
	}
	sc := c.Render(w, h, th, ex.State, ex.Camera)
	sc.Bg = th.Bg
	return sc, scene.SVG(sc, th.M, scene.SVGOptions{})
}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("没有测试数据：%v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			sc, svg := renderCase(t, raw, theme.Get("light", nil))
			golden.Assert(t, filepath.Join("testdata", name+".svg"), []byte(svg))
			// 绘制指令能往返 JSON
			b, err := json.Marshal(sc)
			if err != nil {
				t.Fatal(err)
			}
			var back scene.Scene
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatalf("绘制指令解析失败：%v", err)
			}
			checkIndexes(t, sc)
			if darkCases[name] {
				_, dsvg := renderCase(t, raw, theme.Get("dark", nil))
				golden.Assert(t, filepath.Join("testdata", name+".dark.svg"), []byte(dsvg))
			}
		})
	}
}

// checkIndexes 确认所有 tip / act 下标都在范围内。
func checkIndexes(t *testing.T, sc *scene.Scene) {
	t.Helper()
	scene.Walk(sc.Items, func(it scene.Item) bool {
		var b *scene.Base
		switch x := it.(type) {
		case *scene.Rect:
			b = &x.Base
		case *scene.Path:
			b = &x.Base
		case *scene.Circle:
			b = &x.Base
		case *scene.Line:
			b = &x.Base
		case *scene.Text:
			b = &x.Base
		case *scene.Group:
			b = &x.Base
		}
		if b.Tip != nil && (*b.Tip < 0 || *b.Tip >= len(sc.Tips)) {
			t.Errorf("tip 下标越界：%d / %d", *b.Tip, len(sc.Tips))
		}
		if b.Act != nil && (*b.Act < 0 || *b.Act >= len(sc.Acts)) {
			t.Errorf("act 下标越界：%d / %d", *b.Act, len(sc.Acts))
		}
		return true
	})
}

func TestNiceTicks(t *testing.T) {
	cases := []struct {
		min, max float64
		want     []float64
	}{
		{0, 1204, []float64{0, 200, 400, 600, 800, 1000, 1200, 1400}},
		{0, 1, []float64{0, 0.2, 0.4, 0.6, 0.8, 1}},
		{-35, 80, []float64{-40, -20, 0, 20, 40, 60, 80}},
		{0.001, 0.0093, []float64{0, 0.002, 0.004, 0.006, 0.008, 0.01}},
		{100, 100, []float64{40, 60, 80, 100, 120, 140, 160}},
	}
	for _, c := range cases {
		ts := valueTicks(c.min, c.max, 5, false, false, 0, 0)
		if len(ts.vals) != len(c.want) {
			t.Errorf("%v~%v 刻度 %v，期望 %v", c.min, c.max, ts.vals, c.want)
			continue
		}
		for i := range ts.vals {
			if math.Abs(ts.vals[i]-c.want[i]) > 1e-9 {
				t.Errorf("%v~%v 刻度 %v，期望 %v", c.min, c.max, ts.vals, c.want)
				break
			}
		}
	}
	// 固定端点时不扩展
	ts := valueTicks(3, 97, 5, true, true, 0, 0)
	if ts.min != 3 || ts.max != 97 || ts.vals[0] != 3 || ts.vals[len(ts.vals)-1] != 97 {
		t.Errorf("固定端点 %+v", ts)
	}
	if lt := logTicks(3, 120000, 10, 5); lt.min != 1 || lt.max != 1e6 || len(lt.vals) != 7 {
		t.Errorf("对数刻度 %+v", lt)
	}
	if fmtNum(1204) != "1,204" || fmtNum(-1234567.5) != "-1,234,567.5" || fmtNum(0.1+0.2) != "0.3" {
		t.Errorf("千分位：%s %s %s", fmtNum(1204), fmtNum(-1234567.5), fmtNum(0.1+0.2))
	}
}

func TestTimeTicks(t *testing.T) {
	day := func(s string) float64 {
		v, ok := parseTime(s)
		if !ok {
			t.Fatalf("解析不了 %s", s)
		}
		return v
	}
	// 两周：按天或两天
	tt, lv := timeTicks(day("2026-03-01"), day("2026-03-14"), 7)
	if lv != lvDay || len(tt) < 5 || len(tt) > 14 {
		t.Fatalf("两周的刻度 %v %d", tt, lv)
	}
	if fmtTimeLevel(tt[0].v, lv, tt[0].boundary) != "03-01" {
		t.Errorf("第一个刻度 %s", fmtTimeLevel(tt[0].v, lv, tt[0].boundary))
	}
	// 一天：按小时，跨天显示日期
	tt, lv = timeTicks(day("2026-03-01 18:00"), day("2026-03-02 12:00"), 6)
	if lv != lvHour {
		t.Fatalf("级别 %d", lv)
	}
	found := false
	for _, x := range tt {
		if x.boundary && fmtTimeLevel(x.v, lv, true) == "03-02" {
			found = true
		}
	}
	if !found {
		t.Errorf("跨天的刻度应显示日期：%v", tt)
	}
	// 三年：按年
	tt, lv = timeTicks(day("2023-02-01"), day("2026-01-01"), 5)
	if lv != lvYear && lv != lvMonth {
		t.Fatalf("三年的级别 %d", lv)
	}
	if _, ok := parseTime("2026-03-01T10:00:00+08:00"); !ok {
		t.Error("带时区的时间应能解析")
	}
	if v, _ := parseTime("2026-03-01T10:00:00+08:00"); fmtTimeFull(v) != "2026-03-01 10:00" {
		t.Errorf("带时区的时间按字面显示：%s", fmtTimeFull(v))
	}
}

func TestLabelTemplate(t *testing.T) {
	ctx := tplCtx{a: "销量", b: "1月", c: "1,204", d: "12.5", dims: []string{"month", "sales"}, vals: []any{"1月", 1204.0}}
	cases := map[string]string{
		"{b}: {c} ({d}%)":       "1月: 1,204 (12.5%)",
		"{a}\n{b}":              "销量\n1月",
		"{@sales} 件":            "1,204 件",
		"{@[0]}":                "1月",
		"{title|{b}} {c}":       "1月 1,204",
		"{b}<br/>{c}":           "1月\n1,204",
		"{value} °C":            "1,204 °C",
		"no placeholder {x}":    "no placeholder {x}",
		"{@missing} and {@[9]}": "- and -",
	}
	for tpl, want := range cases {
		if got := applyTpl(tpl, ctx); got != want {
			t.Errorf("%q → %q，期望 %q", tpl, got, want)
		}
	}
}

func TestStateReplayAndHit(t *testing.T) {
	raw := []byte(`{"kind":"echarts","option":{"legend":{},"tooltip":{"trigger":"axis"},"xAxis":{"type":"category","data":["a","b","c"]},"yAxis":{},
		"series":[{"type":"bar","name":"甲","data":[1,2,3]},{"type":"bar","name":"乙","data":[3,2,1]},{"type":"line","name":"丙","data":[2,2,2]}]}}`)
	c, err := Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	th := theme.Get("light", nil)
	sc := c.Render(640, 360, th, State{}, nil)
	if len(sc.Acts) != 3 {
		t.Fatalf("应有 3 个图例动作：%v", sc.Acts)
	}
	// 找「乙」的图例并点它
	var act scene.Act
	for _, a := range sc.Acts {
		if idx, _ := actIndex(a["index"]); idx == 1 {
			act = a
		}
	}
	if act == nil {
		t.Fatal("没有乙的图例动作")
	}
	hidden := c.Render(640, 360, th, State{Acts: []scene.Act{act}}, nil)
	if countFill(hidden, th.Series[1]) != 0 {
		t.Error("关闭的系列不应再画柱子")
	}
	if countFill(sc, th.Series[1]) != 3 {
		t.Errorf("乙应有 3 根柱子，实际 %d", countFill(sc, th.Series[1]))
	}
	again := c.Render(640, 360, th, State{Acts: []scene.Act{act, act}}, nil)
	if countFill(again, th.Series[1]) != 3 {
		t.Error("点两次应恢复")
	}
	// 命中：类目 b 的提示条带汇总三个系列
	m := th.M
	found := false
	for y := 100.0; y < 300 && !found; y += 10 {
		for x := 100.0; x < 560; x += 5 {
			h := sc.HitTest(x, y, m)
			if h.Found && h.Tip >= 0 && sc.Tips[h.Tip].Title == "b" {
				if len(sc.Tips[h.Tip].Rows) != 3 {
					t.Fatalf("提示应有 3 行：%+v", sc.Tips[h.Tip])
				}
				found = true
				break
			}
		}
	}
	if !found {
		t.Error("没有命中类目 b 的提示")
	}
	// 图例命中返回动作
	legendHit := false
	for x := 0.0; x < 640 && !legendHit; x += 4 {
		if h := sc.HitTest(x, 12, m); h.Found && h.Act >= 0 {
			legendHit = true
		}
	}
	if !legendHit {
		t.Error("图例应能命中动作")
	}
}

func countFill(sc *scene.Scene, col string) int {
	n := 0
	scene.Walk(sc.Items, func(it scene.Item) bool {
		if r, ok := it.(*scene.Rect); ok && r.Fill == col && r.R == 0 && r.W > 3 && r.W < 200 {
			n++
		}
		return true
	})
	return n
}

func TestPrepareBadInput(t *testing.T) {
	bad := []string{
		``, `null`, `[]`, `"x"`, `{"kind":"mermaid","code":"graph TD"}`,
	}
	for _, s := range bad {
		if _, err := Prepare(json.RawMessage(s)); err == nil {
			t.Errorf("%q 应报错", s)
		}
	}
	// 结构乱七八糟也不能 panic
	weird := []string{
		`{"kind":"echarts","option":{"series":"x","xAxis":5,"yAxis":[null,{"type":7}],"dataset":{"source":"y"}}}`,
		`{"kind":"echarts","option":{"series":[{"type":"bar","data":[null,{"value":"a"},[1],[1,2,3],{"value":[null]}]},{"type":"pie","data":[1,"x",{"name":3}]}]}}`,
		`{"kind":"echarts","option":{"series":[{"type":"line","data":[1,2,3],"smooth":"yes","markLine":{"data":[{"type":"average"},[{"coord":[0]},{}],"x"]},"markPoint":{"data":[{"type":"max"},{"coord":"x"}]}}],"xAxis":{"type":"time"}}}`,
		`{"kind":"echarts","option":{"series":[{"type":"sankey","data":[{"name":"a"},{"name":"b"}],"links":[{"source":"a","target":"b","value":1},{"source":"b","target":"a","value":1}]}]}}`,
		`{"kind":"echarts","option":{"series":[{"type":"treemap","data":[{"name":"a","children":[{"name":"b","value":-1}]}]},{"type":"sunburst","data":[{"value":"x"}]}]}}`,
		`{"kind":"echarts","option":{"series":[{"type":"surface","data":[[1,1,1]]},{"type":"bar3D","data":[[0,0,0],["a","b","c"]]}],"grid3D":{"viewControl":{"distance":-5}}}}`,
		`{"kind":"echarts","option":{"visualMap":[{"type":"piecewise","pieces":[{"gt":5},{"lte":5}]},{"min":"a"}],"series":[{"type":"heatmap","data":[[0,0,1],[1,1]]}],"xAxis":{"type":"category"},"yAxis":{"type":"category"}}}`,
		`{"kind":"echarts","option":{"series":[{"type":"gauge","data":5,"axisLine":{"lineStyle":{"color":[[0.5],[1,"red"]]}}},{"type":"radar","data":[{"value":[1,2]}]}],"radar":{"indicator":[{"name":"a"},{"name":"b","max":0}]}}}`,
		`{"kind":"echarts","option":{"series":[{"type":"bar","stack":"s","data":[1,-2,3]},{"type":"bar","stack":"s","data":[-1,2,null]}],"yAxis":{"type":"log"},"dataZoom":[{"start":200,"end":-5},{"type":"slider","xAxisIndex":[9]}]}}`,
	}
	th := theme.Get("dark", nil)
	for _, s := range weird {
		c, err := Prepare(json.RawMessage(s))
		if err != nil {
			t.Errorf("%s: %v", s, err)
			continue
		}
		for _, sz := range [][2]float64{{640, 360}, {50, 30}, {0, 0}} {
			sc := c.Render(sz[0], sz[1], th, State{Acts: []scene.Act{{"kind": "toggle_series", "index": 99.0}, {"kind": "toggle_item", "name": 3}}}, &scene.Camera{Alpha: 500, Beta: -900, Distance: 1e9})
			checkIndexes(t, sc)
			_ = scene.SVG(sc, th.M, scene.SVGOptions{})
		}
	}
}

func TestConcurrentRender(t *testing.T) {
	raw, err := os.ReadFile("testdata/bar3d.json")
	if err != nil {
		t.Skip("没有 bar3d 用例")
	}
	c, err := Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	th := theme.Get("light", nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sc := c.Render(640, 360, th, State{}, &scene.Camera{Alpha: float64(10 + i), Beta: float64(20 * i), Distance: 200})
			if sc.Camera == nil || sc.Camera.Beta != float64(20*i) {
				t.Errorf("视角不对：%+v", sc.Camera)
			}
		}(i)
	}
	wg.Wait()
}

func TestDatasetLayouts(t *testing.T) {
	// 按行布局：每行一个系列，第一行是类目
	raw := []byte(`{"kind":"echarts","option":{"color":["#112233","#445566"],"dataset":[{"source":[["品类","一月","二月","三月"],["甲",1,2,3],["乙",4,5,6]]}],
		"xAxis":{"type":"category"},"yAxis":{},"series":[{"type":"bar","seriesLayoutBy":"row"},{"type":"bar","seriesLayoutBy":"row"}]}}`)
	c, err := Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.xAxes[0].cats; strings.Join(got, ",") != "一月,二月,三月" {
		t.Fatalf("按行布局的类目 %v", got)
	}
	if c.series[0].name != "甲" || c.series[1].name != "乙" || len(c.series[1].items) != 3 || c.series[1].items[2].val(1) != 6 {
		t.Fatalf("按行布局的系列 %+v %+v", c.series[0], c.series[1])
	}
	sc := c.Render(640, 360, theme.Get("light", nil), State{}, nil)
	if countFill(sc, "#112233") != 3 || countFill(sc, "#445566") != 3 {
		t.Error("option.color 应覆盖调色板")
	}
	// 多个 dataset + datasetIndex + 年份数值当类目
	raw = []byte(`{"kind":"echarts","option":{"dataset":[{"source":[["y","v"],[2020,1],[2021,2]]},{"source":[["y","v"],[2020,5],[2021,6]]}],
		"xAxis":{"type":"category"},"yAxis":{},"series":[{"type":"line","datasetIndex":1,"encode":{"x":"y","y":"v"}}]}}`)
	c, err = Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.xAxes[0].cats, ",") != "2020,2021" || c.series[0].items[1].val(1) != 6 || c.series[0].items[0].name != "2020" {
		t.Fatalf("多 dataset：%v %+v", c.xAxes[0].cats, c.series[0].items[1])
	}
	// 饼图图例按数据项开关
	raw = []byte(`{"kind":"echarts","option":{"legend":{},"series":[{"type":"pie","data":[{"name":"甲","value":1},{"name":"乙","value":2}]}]}}`)
	c, _ = Prepare(raw)
	sc = c.Render(640, 360, theme.Get("light", nil), State{}, nil)
	if len(sc.Acts) != 2 || sc.Acts[0]["kind"] != "toggle_item" || sc.Acts[0]["name"] != "甲" {
		t.Fatalf("饼图图例动作 %v", sc.Acts)
	}
	off := c.Render(640, 360, theme.Get("light", nil), State{Acts: []scene.Act{{"kind": "toggle_item", "name": "甲"}}}, nil)
	tips := 0
	for _, tp := range off.Tips {
		if len(tp.Rows) > 0 && tp.Rows[0].Label == "甲" {
			tips++
		}
	}
	if tips != 0 {
		t.Error("关闭的数据项不应再画扇区")
	}
}

// 5 万个点（服务端上限）也要在可接受的时间内排完，且逐点提示自动关闭。
func TestLargeData(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"kind":"echarts","option":{"tooltip":{},"xAxis":{"type":"value"},"yAxis":{},"series":[{"type":"line","data":[`)
	for i := 0; i < 50000; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("[" + fmtPlain(float64(i)) + "," + fmtPlain(math.Sin(float64(i)/500)*100) + "]")
	}
	b.WriteString(`]}]}}`)
	c, err := Prepare(json.RawMessage(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	sc := c.Render(640, 360, theme.Get("light", nil), State{}, nil)
	if len(sc.Tips) != 0 {
		t.Errorf("数据点过多时不应逐点挂提示：%d", len(sc.Tips))
	}
	if n := scene.CountItems(sc.Items); n > 200 {
		t.Errorf("5 万点的折线应只有少量元素，实际 %d", n)
	}
}

func BenchmarkRenderBar(b *testing.B) {
	raw, err := os.ReadFile("testdata/bar-basic.json")
	if err != nil {
		b.Skip()
	}
	c, _ := Prepare(raw)
	th := theme.Get("light", nil)
	for i := 0; i < b.N; i++ {
		c.Render(640, 360, th, State{}, nil)
	}
}

func TestSVGExport(t *testing.T) {
	raw := json.RawMessage(`{"kind":"echarts","option":{"title":{"text":"导出"},"series":[{"type":"pie","data":[{"name":"甲","value":1},{"name":"乙","value":2}]}]}}`)
	svg, err := SVG(raw, 400, 300, theme.Get("light", nil), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, `fill="#ffffff"`) || !strings.Contains(svg, "导出") {
		t.Fatalf("SVG 不对：%s", svg[:min(200, len(svg))])
	}
	if _, err := SVG(json.RawMessage(`{"kind":"mermaid"}`), 400, 300, nil, ""); err == nil {
		t.Fatal("Mermaid 对象应报错")
	}
}
