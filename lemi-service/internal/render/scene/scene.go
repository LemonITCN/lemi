// Package scene 是公共引擎输出的「绘制指令」（docs/desktop.md §8.4）：类型、JSON 编解码、转 SVG、命中测试与文字测量。
//
// 图表、Mermaid、ER 图等由核心排好版后输出 Scene，三端界面照着用自己的 2D 接口画；导出与金样测试用 SVG。
// 坐标一律是逻辑像素，颜色是 #rrggbb 或 #rrggbbaa。
package scene

import "strings"

// Scene 是一张图的全部绘制指令。
type Scene struct {
	W, H   float64
	Bg     string // 背景色，空 = 透明
	Items  []Item // 按顺序画，后画的在上
	Tips   []Tip  // 悬停提示，Item 的 Tip 是这里的下标
	Acts   []Act  // 可点的动作，Item 的 Act 是这里的下标
	Camera *Camera

	// 按坐标轴触发的提示（图表 tooltip.trigger = axis）：鼠标落在某个分段里时，界面按 AxisPointer 画指示线或阴影，
	// 并显示该分段的提示。分段按坐标从小到大排列、互不重叠；同一提示也挂在透明命中矩形上（只做命中测试的界面照样能用）。
	AxisPointer *AxisPointer
	AxisTips    []AxisTip
}

// AxisPointer 是指示器的样式。
type AxisPointer struct {
	Type  string    // line（指示线）| shadow（阴影带，填满分段）| none（不画指示，只显示提示）
	Color string    // 线色或阴影色
	SW    float64   // 线宽（type = line）
	Dash  []float64 // 虚线（type = line）
}

// AxisTip 是一个分段：鼠标落在 [X0, X1] × [Y0, Y1] 里时显示 Tips[Tip]，指示线画在 Line 处
// （Horiz 为假时是 x = Line 的竖线，从 Y0 画到 Y1；为真时是 y = Line 的横线，从 X0 画到 X1——条形图按 y 分段）。
type AxisTip struct {
	X0, X1, Y0, Y1 float64
	Line           float64
	Horiz          bool
	Tip            int
}

// AxisTipAt 返回鼠标点所在的分段下标（没有返回 -1）。
func (s *Scene) AxisTipAt(x, y float64) int {
	for i, t := range s.AxisTips {
		if x >= t.X0 && x <= t.X1 && y >= t.Y0 && y <= t.Y1 {
			return i
		}
	}
	return -1
}

// Camera 是 3D 图的视角（界面拖动后带新角度重新请求）。
type Camera struct {
	Alpha    float64 `json:"alpha"`
	Beta     float64 `json:"beta"`
	Distance float64 `json:"distance"`
}

// Tip 是悬停提示。
type Tip struct {
	Title string   `json:"title"`
	Rows  []TipRow `json:"rows,omitempty"`
}

// TipRow 是提示里的一行。
type TipRow struct {
	Color string `json:"color,omitempty"`
	Label string `json:"label,omitempty"`
	Value string `json:"value,omitempty"`
}

// Act 是可点的动作（{"kind": "toggle_series", "index": 2} 等），界面原样带回下一次渲染请求的 state。
type Act map[string]any

// Item 是一个绘制元素：*Rect、*Line、*Path、*Circle、*Text、*Group。
type Item interface {
	base() *Base
	kind() string
}

// Base 是所有元素共有的可选字段。
type Base struct {
	ID  string // 界面用来高亮、拖动（例如 ER 图的表）
	Tip *int   // 悬停时显示 Scene.Tips[*Tip]
	Act *int   // 点击执行 Scene.Acts[*Act]
}

func (b *Base) base() *Base { return b }

// Gradient 是线性渐变填充，坐标与所在元素同一坐标系（含所在 group 的平移）。
type Gradient struct {
	Lin   [4]float64 // x1, y1, x2, y2
	Stops []Stop
}

// Stop 是渐变的一个色标。
type Stop struct {
	Off   float64
	Color string
}

// Rect 矩形。
type Rect struct {
	Base
	X, Y, W, H float64
	R          float64 // 圆角
	Fill       string
	FillG      *Gradient // 渐变填充（优先于 Fill）
	Stroke     string
	SW         float64 // 线宽，0 = 1
	Dash       []float64
}

// Line 线段。
type Line struct {
	Base
	X1, Y1, X2, Y2 float64
	Stroke         string
	SW             float64
	Dash           []float64
	Cap            string // butt（默认）/ round / square
}

// Seg 是路径命令：M、L（1 个点）、Q（2 个点）、C（3 个点）、Z。
type Seg struct {
	Op byte
	V  [6]float64
}

// N 返回命令带的数值个数。
func (s Seg) N() int {
	switch s.Op {
	case 'M', 'L':
		return 2
	case 'Q':
		return 4
	case 'C':
		return 6
	}
	return 0
}

// Path 路径。
type Path struct {
	Base
	D      []Seg
	Fill   string
	FillG  *Gradient
	Stroke string
	SW     float64
	Dash   []float64
	Cap    string
	Join   string // miter（默认）/ round / bevel
}

// Circle 圆。
type Circle struct {
	Base
	CX, CY, R float64
	Fill      string
	FillG     *Gradient
	Stroke    string
	SW        float64
}

// Text 文字。S 可含 \n（多行）。
type Text struct {
	Base
	X, Y     float64
	S        string
	Size     float64
	Color    string
	Weight   int     // 400（默认）/ 700
	Font     string  // sans（默认）/ mono
	Anchor   string  // start（默认）/ middle / end
	Baseline string  // 基线：alphabetic（默认）/ top / middle / bottom；JSON 字段名 base
	Rot      float64 // 绕 (X, Y) 旋转的角度（度，顺时针为正）
	MaxW     float64 // 每行最大宽度，超出用省略号
}

// Group 一组元素：先按 Clip 裁剪（父坐标系），再平移 (TX, TY)，整体透明度 Opacity（0 视为 1）。
type Group struct {
	Base
	Items   []Item
	Clip    *[4]float64
	Opacity float64
	TX, TY  float64
}

func (*Rect) kind() string   { return "rect" }
func (*Line) kind() string   { return "line" }
func (*Path) kind() string   { return "path" }
func (*Circle) kind() string { return "circle" }
func (*Text) kind() string   { return "text" }
func (*Group) kind() string  { return "group" }

// New 创建空场景。
func New(w, h float64, bg string) *Scene { return &Scene{W: w, H: h, Bg: bg} }

// Add 追加元素，返回场景本身。
func (s *Scene) Add(items ...Item) *Scene {
	for _, it := range items {
		if it != nil {
			s.Items = append(s.Items, it)
		}
	}
	return s
}

// AddTip 登记一个悬停提示，返回给 Item.Tip 用的下标。
func (s *Scene) AddTip(t Tip) *int {
	s.Tips = append(s.Tips, t)
	i := len(s.Tips) - 1
	return &i
}

// AddAct 登记一个动作，返回给 Item.Act 用的下标。相同内容的动作只登记一次。
func (s *Scene) AddAct(a Act) *int {
	for i, old := range s.Acts {
		if actEqual(old, a) {
			j := i
			return &j
		}
	}
	s.Acts = append(s.Acts, a)
	i := len(s.Acts) - 1
	return &i
}

func actEqual(a, b Act) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !scalarEqual(v, w) {
			return false
		}
	}
	return true
}

func scalarEqual(a, b any) bool {
	switch x := a.(type) {
	case int:
		switch y := b.(type) {
		case int:
			return x == y
		case float64:
			return float64(x) == y
		}
	case float64:
		switch y := b.(type) {
		case int:
			return x == float64(y)
		case float64:
			return x == y
		}
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return false
}

// PathBuilder 拼路径命令。
type PathBuilder struct{ D []Seg }

// P 开始一条路径。
func P() *PathBuilder { return &PathBuilder{} }

// M 移到。
func (p *PathBuilder) M(x, y float64) *PathBuilder {
	p.D = append(p.D, Seg{Op: 'M', V: [6]float64{x, y}})
	return p
}

// L 直线到。
func (p *PathBuilder) L(x, y float64) *PathBuilder {
	p.D = append(p.D, Seg{Op: 'L', V: [6]float64{x, y}})
	return p
}

// Q 二次贝塞尔。
func (p *PathBuilder) Q(x1, y1, x, y float64) *PathBuilder {
	p.D = append(p.D, Seg{Op: 'Q', V: [6]float64{x1, y1, x, y}})
	return p
}

// C 三次贝塞尔。
func (p *PathBuilder) C(x1, y1, x2, y2, x, y float64) *PathBuilder {
	p.D = append(p.D, Seg{Op: 'C', V: [6]float64{x1, y1, x2, y2, x, y}})
	return p
}

// Z 闭合。
func (p *PathBuilder) Z() *PathBuilder {
	p.D = append(p.D, Seg{Op: 'Z'})
	return p
}

// Arc 以 (cx, cy) 为圆心、半径 r，从角度 a0 画到 a1（弧度，0 指向 x 正方向，y 向下为正，即顺时针），
// 用三次贝塞尔逼近（每段不超过 90°）。first 为真时先 M 到起点，否则 L 到起点。
func (p *PathBuilder) Arc(cx, cy, r, a0, a1 float64, first bool) *PathBuilder {
	x0, y0 := cx+r*cos(a0), cy+r*sin(a0)
	if first {
		p.M(x0, y0)
	} else {
		p.L(x0, y0)
	}
	if r <= 0 || a0 == a1 {
		return p
	}
	n := int(abs(a1-a0)/(pi/2)) + 1
	step := (a1 - a0) / float64(n)
	k := 4.0 / 3.0 * tan(step/4)
	for i := 0; i < n; i++ {
		s := a0 + step*float64(i)
		e := s + step
		sx, sy := cx+r*cos(s), cy+r*sin(s)
		ex, ey := cx+r*cos(e), cy+r*sin(e)
		p.C(sx-k*r*sin(s), sy+k*r*cos(s), ex+k*r*sin(e), ey-k*r*cos(e), ex, ey)
	}
	return p
}

// RoundRect 圆角矩形路径（顺时针）。
func (p *PathBuilder) RoundRect(x, y, w, h, r float64) *PathBuilder {
	r = min(r, w/2, h/2)
	if r <= 0 {
		return p.M(x, y).L(x+w, y).L(x+w, y+h).L(x, y+h).Z()
	}
	p.M(x+r, y).L(x+w-r, y)
	p.Arc(x+w-r, y+r, r, -pi/2, 0, false)
	p.L(x+w, y+h-r)
	p.Arc(x+w-r, y+h-r, r, 0, pi/2, false)
	p.L(x+r, y+h)
	p.Arc(x+r, y+h-r, r, pi/2, pi, false)
	p.L(x, y+r)
	p.Arc(x+r, y+r, r, pi, 3*pi/2, false)
	return p.Z()
}

// Poly 折线（closed 为真时闭合）。
func (p *PathBuilder) Poly(pts [][2]float64, closed bool) *PathBuilder {
	for i, q := range pts {
		if i == 0 {
			p.M(q[0], q[1])
		} else {
			p.L(q[0], q[1])
		}
	}
	if closed && len(pts) > 0 {
		p.Z()
	}
	return p
}

// Bounds 返回路径控制点的包围盒（x0, y0, x1, y1）；空路径返回 ok=false。
func Bounds(d []Seg) (x0, y0, x1, y1 float64, ok bool) {
	for _, s := range d {
		n := s.N()
		for i := 0; i+1 < n; i += 2 {
			x, y := s.V[i], s.V[i+1]
			if !ok {
				x0, y0, x1, y1, ok = x, y, x, y, true
				continue
			}
			x0, y0, x1, y1 = min(x0, x), min(y0, y), max(x1, x), max(y1, y)
		}
	}
	return
}

// Walk 深度优先遍历元素（group 里的也算），fn 返回 false 时不进入该 group。
func Walk(items []Item, fn func(Item) bool) {
	for _, it := range items {
		if !fn(it) {
			continue
		}
		if g, ok := it.(*Group); ok {
			Walk(g.Items, fn)
		}
	}
}

// CountItems 统计元素总数（含 group 内）。
func CountItems(items []Item) int {
	n := 0
	Walk(items, func(Item) bool { n++; return true })
	return n
}

// Lines 把文字按 \n 拆成行（去掉 \r）。
func Lines(s string) []string {
	if !strings.ContainsAny(s, "\r\n") {
		return []string{s}
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}
