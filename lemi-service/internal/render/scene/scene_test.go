package scene_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

func sample() *scene.Scene {
	s := scene.New(200, 120, "#ffffff")
	tip := s.AddTip(scene.Tip{Title: "2026-12-01", Rows: []scene.TipRow{{Color: "#5470c6", Label: "订单数", Value: "1,204"}}})
	act := s.AddAct(scene.Act{"kind": "toggle_series", "index": 2})
	s.Add(
		&scene.Rect{Base: scene.Base{Tip: tip}, X: 10, Y: 20, W: 30, H: 40, R: 2, FillG: &scene.Gradient{Lin: [4]float64{0, 20, 0, 60}, Stops: []scene.Stop{{0, "#5470c6ff"}, {1, "#5470c600"}}}},
		&scene.Line{X1: 0, Y1: 100.123, X2: 200, Y2: 100.127, Stroke: "#e0e6f1", Dash: []float64{4, 2}},
		&scene.Path{D: scene.P().M(50, 50).L(80, 20).C(90, 10, 100, 10, 110, 20).Q(120, 30, 130, 20).Z().D, Fill: "#91cc7580", Stroke: "#333333", SW: 1.5, Join: "round"},
		&scene.Circle{Base: scene.Base{Act: act}, CX: 160, CY: 40, R: 8, Fill: "#ee6666"},
		&scene.Text{X: 100, Y: 110, S: "图表 Chart\n第二行", Size: 12, Color: "#333333", Anchor: "middle", Baseline: "middle", Weight: 700},
		&scene.Group{Items: []scene.Item{&scene.Text{X: 0, Y: 0, S: "rot", Size: 10, Color: "#c00", Rot: -45, MaxW: 30}}, Clip: &[4]float64{0, 0, 200, 120}, Opacity: 0.5, TX: 170, TY: 100},
	)
	s.Camera = &scene.Camera{Alpha: 30, Beta: 40, Distance: 200}
	s.AxisPointer = &scene.AxisPointer{Type: "line", Color: "#b9bec9", SW: 1, Dash: []float64{4, 4}}
	s.AxisTips = []scene.AxisTip{{X0: 0, X1: 100, Y0: 10, Y1: 110, Line: 50, Tip: 0}, {X0: 100, X1: 200, Y0: 10, Y1: 110, Line: 150.004, Tip: 0}}
	return s
}

func TestAxisTips(t *testing.T) {
	s := sample()
	b, _ := json.Marshal(s)
	for _, want := range []string{`"axis_pointer":{"type":"line","color":"#b9bec9","sw":1,"dash":[4,4]}`,
		`"axis_tips":[{"x0":0,"x1":100,"y0":10,"y1":110,"line_x":50,"tip":0},{"x0":100,"x1":200,"y0":10,"y1":110,"line_x":150,"tip":0}]`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("缺少 %s：%s", want, b)
		}
	}
	if i := s.AxisTipAt(120, 50); i != 1 {
		t.Fatalf("分段命中：%d", i)
	}
	if i := s.AxisTipAt(120, 200); i != -1 {
		t.Fatalf("绘图区外不应命中：%d", i)
	}
	// 横向（条形图）分段：line_y
	h := scene.New(100, 100, "")
	h.AxisPointer = &scene.AxisPointer{Type: "shadow", Color: "#d2dbee33"}
	h.AxisTips = []scene.AxisTip{{X0: 10, X1: 90, Y0: 0, Y1: 50, Line: 25, Horiz: true, Tip: 0}}
	hb, _ := json.Marshal(h)
	if !strings.Contains(string(hb), `"line_y":25`) || strings.Contains(string(hb), `"line_x"`) {
		t.Fatalf("横向分段：%s", hb)
	}
	var back scene.Scene
	if err := json.Unmarshal(hb, &back); err != nil || len(back.AxisTips) != 1 || !back.AxisTips[0].Horiz || back.AxisPointer.Type != "shadow" {
		t.Fatalf("解码：%+v %v", back.AxisTips, err)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	s := sample()
	b1, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back scene.Scene
	if err := json.Unmarshal(b1, &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(&back)
	if string(b1) != string(b2) {
		t.Fatalf("往返不一致：\n%s\n%s", b1, b2)
	}
	for _, want := range []string{`"t":"rect"`, `"fill":{"lin":[0,20,0,60],"stops":[[0,"#5470c6ff"],[1,"#5470c600"]]}`, `"y1":100.12`,
		`["C",90,10,100,10,110,20]`, `["Z"]`, `"base":"middle"`, `"weight":700`, `"clip":[0,0,200,120]`, `"opacity":0.5`,
		`"tips":[{"title":"2026-12-01","rows":[{"color":"#5470c6","label":"订单数","value":"1,204"}]}]`, `"acts":[{"index":2,"kind":"toggle_series"}]`,
		`"camera":{"alpha":30,"beta":40,"distance":200}`, `"tip":0`, `"act":0`} {
		if !strings.Contains(string(b1), want) {
			t.Errorf("JSON 缺少 %s：%s", want, b1)
		}
	}
}

func TestSVGGolden(t *testing.T) {
	svg := scene.SVG(sample(), nil, scene.SVGOptions{})
	golden.Assert(t, "testdata/sample.svg", []byte(svg))
	for _, want := range []string{`fill-opacity="0.502"`, `url(#sg1)`, `clip-path="url(#sc2)"`, `text-anchor="middle"`, `rotate(-45 0 0)`} {
		if !strings.Contains(svg, want) {
			t.Errorf("SVG 缺少 %s", want)
		}
	}
}

func TestHitTest(t *testing.T) {
	s := sample()
	m := scene.DefaultMetrics()
	if h := s.HitTest(20, 30, m); !h.Found || h.Tip != 0 || h.Act != -1 {
		t.Fatalf("应命中矩形：%+v", h)
	}
	if h := s.HitTest(160, 45, m); !h.Found || h.Act != 0 {
		t.Fatalf("应命中圆：%+v", h)
	}
	if h := s.HitTest(5, 5, m); h.Found {
		t.Fatalf("空白处不应命中：%+v", h)
	}
}

func TestMetrics(t *testing.T) {
	m := scene.DefaultMetrics()
	f := scene.Font{Size: 12}
	if w := m.Width("0", f); math.Abs(w-6.672) > 0.01 {
		t.Fatalf("数字宽度 %v", w)
	}
	if w := m.Width("中文", scene.Font{Size: 24}); w != 48 {
		t.Fatalf("中文宽度 %v", w)
	}
	if w := m.Width("ab", scene.Font{Size: 12, Mono: true}); math.Abs(w-14.44) > 0.01 {
		t.Fatalf("等宽宽度 %v", w)
	}
	s := m.Truncate("abcdefghijklmnopqrstuvwxyz", f, 50)
	if !strings.HasSuffix(s, "…") || m.Width(s, f) > 50 {
		t.Fatalf("截断 %q", s)
	}
	lines := m.Wrap("the quick brown fox jumps over the lazy dog 中文也要能够折行显示", f, 80)
	if len(lines) < 3 {
		t.Fatalf("折行 %q", lines)
	}
	for _, l := range lines {
		if m.Width(l, f) > 80.01 {
			t.Fatalf("折行超宽 %q", l)
		}
	}
	if _, err := scene.ParseMetrics(json.RawMessage(`{"size":13,"ascii":[1,2]}`)); err == nil {
		t.Fatal("ascii 个数不对应报错")
	}
	mm, err := scene.ParseMetrics(json.RawMessage(`{"size":13,"cjk":13}`))
	if err != nil || mm.LineHeight <= 0 || len(mm.ASCII) != 95 {
		t.Fatalf("缺省字段应补齐：%+v %v", mm, err)
	}
}

func TestColor(t *testing.T) {
	cases := map[string]string{"#abc": "#aabbcc", "rgba(255, 0, 0, 0.5)": "#ff000080", "red": "#ff0000", "hsl(0, 100%, 50%)": "#ff0000", "#11223344": "#11223344"}
	for in, want := range cases {
		if got := scene.NormColor(in, ""); got != want {
			t.Errorf("%s → %s，期望 %s", in, got, want)
		}
	}
	if scene.Alpha("#ffffff", 0.5) != "#ffffff80" || scene.Mix("#000000", "#ffffff", 0.5) != "#808080" {
		t.Fatal("透明度或混合不对")
	}
}

func TestGoldenNumericTolerance(t *testing.T) {
	if !golden.Equal([]byte(`<rect x="1.01" fill="#5470c6"/>`), []byte(`<rect x="1.02" fill="#5470c6"/>`)) {
		t.Fatal("0.01 的差应视为相同")
	}
	if golden.Equal([]byte(`x="1.01"`), []byte(`x="1.2"`)) || golden.Equal([]byte(`fill="#5470c6"`), []byte(`fill="#5470c7"`)) {
		t.Fatal("明显不同的值不应视为相同")
	}
}
