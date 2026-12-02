package icons

import (
	"encoding/json"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.002 }

func seg(t *testing.T, ic Icon, part, i int) scene.Seg {
	t.Helper()
	if part >= len(ic.Parts) || i >= len(ic.Parts[part].D) {
		t.Fatalf("图标部件 %d 命令 %d 不存在", part, i)
	}
	return ic.Parts[part].D[i]
}

func TestAllIcons(t *testing.T) {
	all := All()
	if len(all) < 180 {
		t.Fatalf("图标太少：%d", len(all))
	}
	for name, ic := range all {
		if ic.W != 24 || ic.H != 24 || len(ic.Parts) == 0 {
			t.Errorf("%s：尺寸或部件不对", name)
		}
		for _, p := range ic.Parts {
			if !p.Stroke && !p.Fill {
				t.Errorf("%s：部件既不描边也不填充", name)
			}
			if len(p.D) == 0 || p.D[0].Op != 'M' {
				t.Errorf("%s：路径应以 M 开头", name)
			}
			for _, s := range p.D {
				switch s.Op {
				case 'M', 'L', 'C', 'Z':
				default:
					t.Errorf("%s：出现了命令 %c", name, s.Op)
				}
				for k := 0; k < s.N(); k++ {
					if v := s.V[k]; v < -2 || v > 26 || math.IsNaN(v) {
						t.Errorf("%s：坐标 %v 超出视窗", name, v)
					}
				}
			}
		}
	}
}

func TestShapes(t *testing.T) {
	// 圆：从 (cx+r, cy) 起四段贝塞尔
	s, _ := Get("search")
	if m := seg(t, s, 0, 0); m.Op != 'M' || !near(m.V[0], 17.5) || !near(m.V[1], 11) {
		t.Fatalf("圆的起点 %+v", m)
	}
	if c := seg(t, s, 0, 1); c.Op != 'C' || !near(c.V[4], 11) || !near(c.V[5], 17.5) || !near(c.V[0], 17.5) || !near(c.V[1], 11+6.5*kappaTest) {
		t.Fatalf("圆的第一段 %+v", c)
	}
	if len(s.Parts[0].D) != 6 || s.Parts[0].D[5].Op != 'Z' {
		t.Fatal("圆应为 M + 4C + Z")
	}
	// 圆角矩形
	db, _ := Get("database")
	if m := seg(t, db, 0, 0); !near(m.V[0], 5) || !near(m.V[1], 4.5) {
		t.Fatalf("圆角矩形起点 %+v", m)
	}
	if l := seg(t, db, 0, 1); l.Op != 'L' || !near(l.V[0], 19) || !near(l.V[1], 4.5) {
		t.Fatalf("圆角矩形上边 %+v", l)
	}
	if c := seg(t, db, 0, 2); c.Op != 'C' || !near(c.V[4], 20.5) || !near(c.V[5], 6) {
		t.Fatalf("圆角矩形右上角 %+v", c)
	}
	// 相对命令与弧：home 的 a1 1 0 0 1-1 1 从 (20,19) 画到 (19,20)
	h, _ := Get("home")
	found := false
	for _, x := range h.Parts[0].D {
		if x.Op == 'C' && near(x.V[4], 19) && near(x.V[5], 20) {
			found = true
		}
	}
	if !found {
		t.Fatalf("home 的弧没有落到 (19,20)：%+v", h.Parts[0].D)
	}
	// translate(0 -5)：undo 第二段起点 (4.5,12) → (4.5,7)
	u, _ := Get("undo")
	if m := seg(t, u, 1, 0); !near(m.V[0], 4.5) || !near(m.V[1], 7) {
		t.Fatalf("translate(0 -5) %+v", m)
	}
	// translate(-1,-1)：index 第二段起点 (18,17) → (17,16)
	ix, _ := Get("index")
	if m := seg(t, ix, 1, 0); !near(m.V[0], 17) || !near(m.V[1], 16) {
		t.Fatalf("translate(-1,-1) %+v", m)
	}
	// 虚线、透明度、填充
	tp, _ := Get("template")
	if d := tp.Parts[1].Dash; len(d) != 2 || d[0] != 2 || d[1] != 2 {
		t.Fatalf("虚线 %+v", tp.Parts[1])
	}
	dv, _ := Get("divider")
	if dv.Parts[1].Opacity != 0.35 || dv.Parts[0].Opacity != 0 {
		t.Fatalf("透明度 %+v", dv.Parts)
	}
	st, _ := Get("status")
	if p := st.Parts[1]; !p.Fill || p.Stroke || p.Opacity != 0.5 {
		t.Fatalf("status 填充部件 %+v", p)
	}
	sf, _ := Get("star-filled")
	if p := sf.Parts[0]; !p.Fill || !p.Stroke {
		t.Fatalf("star-filled 应既描边又填充 %+v", p)
	}
	more, _ := Get("more")
	if len(more.Parts) != 3 || more.Parts[0].Stroke || !more.Parts[0].Fill {
		t.Fatalf("more 是三个填充的圆 %+v", more.Parts)
	}
	// H / V 与 S、Q：wrap 有 a3 3 0 0 1 0 6，refresh 有大弧
	r, _ := Get("refresh")
	last := r.Parts[0].D[len(r.Parts[0].D)-1]
	if last.Op != 'C' || !near(last.V[4], 17.3) || !near(last.V[5], 6.7) {
		t.Fatalf("refresh 的大弧终点 %+v", last)
	}
	if n := len(r.Parts[0].D); n < 4 {
		t.Fatalf("大弧应拆成多段 %d", n)
	}
}

const kappaTest = 0.5522847498307936

func TestDBIcons(t *testing.T) {
	want := map[string]string{"mysql": "#00758f", "postgres": "#336791", "mongodb": "#47a248", "redis": "#dc382d", "elasticsearch": "#f0a30a", "sqlite": "#0f80cc"}
	for n, c := range want {
		ic, ok := Get(n)
		if !ok || ic.Color != c {
			t.Errorf("数据库图标 %s：%+v", n, ic.Color)
		}
	}
}

func TestJSON(t *testing.T) {
	ic, _ := Get("plus")
	b, err := json.Marshal(ic)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"w":24,"h":24,"parts":[{"d":[["M",12,5],["L",12,19],["M",5,12],["L",19,12]],"stroke":true,"fill":false}]}` {
		t.Fatalf("plus 的 JSON：%s", b)
	}
	dv, _ := Get("divider")
	b, _ = json.Marshal(dv)
	if !strings.Contains(string(b), `"opacity":0.35`) {
		t.Fatalf("透明度应输出：%s", b)
	}
	tp, _ := Get("template")
	b, _ = json.Marshal(tp)
	if !strings.Contains(string(b), `"dash":[2,2]`) {
		t.Fatalf("虚线应输出：%s", b)
	}
	my, _ := Get("mysql")
	b, _ = json.Marshal(my)
	if !strings.HasPrefix(string(b), `{"w":24,"h":24,"color":"#00758f","parts":[`) {
		t.Fatalf("彩色图标：%s", b)
	}
	// 数值保留两位小数
	all, _ := json.Marshal(All())
	if regexp.MustCompile(`\d\.\d{3}`).Match(all) {
		t.Fatal("数值应保留两位小数")
	}
}

func TestDraw(t *testing.T) {
	items := Draw("plus", 10, 20, 48, "#333333")
	if len(items) != 1 {
		t.Fatalf("部件数 %d", len(items))
	}
	p := items[0].(*scene.Path)
	if p.Stroke != "#333333" || p.Fill != "" || !near(p.SW, 3.2) || p.Cap != "round" || p.Join != "round" {
		t.Fatalf("描边 %+v", p)
	}
	if m := p.D[0]; !near(m.V[0], 34) || !near(m.V[1], 30) {
		t.Fatalf("缩放平移 %+v", m)
	}
	pg := Draw("postgres", 0, 0, 24, "#000000")
	if pg[0].(*scene.Path).Stroke != "#336791" {
		t.Fatal("彩色图标应用自己的颜色")
	}
	dv := Draw("divider", 0, 0, 24, "#000000")
	if dv[1].(*scene.Path).Stroke != "#00000059" {
		t.Fatalf("透明度应乘到颜色上：%s", dv[1].(*scene.Path).Stroke)
	}
	tp := Draw("template", 0, 0, 12, "#000")
	if d := tp[1].(*scene.Path).Dash; len(d) != 2 || !near(d[0], 1) {
		t.Fatalf("虚线应按比例缩放：%v", d)
	}
	if fb := Draw("no-such-icon", 0, 0, 24, "#000"); len(fb) == 0 {
		t.Fatal("不认识的名字画 page-empty")
	}
}

// 全部图标画成一张网格图作为金样（也用来人工核对）。
func gallery(names []string, size float64, draw func(name string, x, y float64) []scene.Item) *scene.Scene {
	const cols = 12
	cellW, cellH := 76.0, 64.0
	rows := (len(names) + cols - 1) / cols
	sc := scene.New(cols*cellW, float64(rows)*cellH, "#ffffff")
	for i, n := range names {
		x := float64(i%cols) * cellW
		y := float64(i/cols) * cellH
		sc.Add(draw(n, x+(cellW-size)/2, y+8)...)
		sc.Add(&scene.Text{X: x + cellW/2, Y: y + 8 + size + 14, S: n, Size: 9, Color: "#64635f", Anchor: "middle", MaxW: cellW - 4})
	}
	return sc
}

func TestGallery(t *testing.T) {
	names := Names()
	sc := gallery(names, 24, func(n string, x, y float64) []scene.Item { return Draw(n, x, y, 24, "#2b2b2a") })
	golden.Assert(t, "testdata/icons.svg", []byte(scene.SVG(sc, nil, scene.SVGOptions{})))
	// 设置 LEMI_ICON_REF=<文件> 时另外输出网页版原始 SVG 拼成的对照图（人工核对用，不进仓库）
	if out := os.Getenv("LEMI_ICON_REF"); out != "" {
		if err := os.WriteFile(out, []byte(referenceSVG(t, names)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 设置 LEMI_ICON_DB=<文件> 时输出数据库图标在浅色、深色底上的多种尺寸（人工核对用）
	if out := os.Getenv("LEMI_ICON_DB"); out != "" {
		db := []string{"mysql", "postgres", "mongodb", "redis", "elasticsearch", "sqlite", "database", "table"}
		sizes := []float64{16, 20, 24, 48, 96}
		sc := scene.New(float64(len(db))*110, 2*250, "")
		for bgi, bg := range []string{"#ffffff", "#191919"} {
			y0 := float64(bgi) * 250
			sc.Add(&scene.Rect{X: 0, Y: y0, W: sc.W, H: 250, Fill: bg})
			fg := "#2b2b2a"
			if bgi == 1 {
				fg = "#e6e6e3"
			}
			for i, n := range db {
				x := float64(i)*110 + 7
				y := y0 + 8
				for _, s := range sizes[:3] {
					sc.Add(Draw(n, x, y, s, fg)...)
					x += s + 6
				}
				x = float64(i)*110 + 7
				sc.Add(Draw(n, x, y0+40, 96, fg)...)
				sc.Add(&scene.Text{X: float64(i)*110 + 55, Y: y0 + 160, S: n, Size: 11, Color: fg, Anchor: "middle"})
				sc.Add(Draw(n, float64(i)*110+31, y0+175, 48, fg)...)
			}
		}
		if err := os.WriteFile(out, []byte(scene.SVG(sc, nil, scene.SVGOptions{})), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func referenceSVG(t *testing.T, names []string) string {
	src, err := os.ReadFile("../../../../lemi-console/src/components/icons/icons.ts")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*(?:'([^']+)'|([A-Za-z_][\w-]*))\s*:\s*'(.*)',?\s*$`)
	ref := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		ref[m[1]+m[2]] = m[3]
	}
	const cols = 12
	cellW, cellH := 76.0, 64.0
	rows := (len(names) + cols - 1) / cols
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="` + scene.FormatNum(cols*cellW) + `" height="` + scene.FormatNum(float64(rows)*cellH) + `"><rect width="100%" height="100%" fill="#ffffff"/>`)
	for i, n := range names {
		x := float64(i%cols)*cellW + (cellW-24)/2
		y := float64(i/cols)*cellH + 8
		body, ok := ref[n]
		if !ok {
			continue
		}
		b.WriteString(`<svg x="` + scene.FormatNum(x) + `" y="` + scene.FormatNum(y) + `" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="#2b2b2a" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" color="#2b2b2a">`)
		b.WriteString(strings.ReplaceAll(body, "currentColor", "#2b2b2a"))
		b.WriteString(`</svg>`)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// 网页版加了图标而没有重新生成 icons_gen.go 时失败（go generate ./internal/render/icons/）。
func TestInSyncWithWeb(t *testing.T) {
	src, err := os.ReadFile("../../../../lemi-console/src/components/icons/icons.ts")
	if err != nil {
		t.Skip("没有网页版源码：", err)
	}
	re := regexp.MustCompile(`(?m)^\s*(?:'([^']+)'|([A-Za-z_][\w-]*))\s*:\s*'<`)
	all := All()
	n := 0
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		n++
		if _, ok := all[m[1]+m[2]]; !ok {
			t.Errorf("网页版有图标 %s，icons_gen.go 里没有：运行 go generate ./internal/render/icons/", m[1]+m[2])
		}
	}
	if n < 100 {
		t.Fatalf("只从 icons.ts 里认出 %d 个图标，解析规则可能失效", n)
	}
}
