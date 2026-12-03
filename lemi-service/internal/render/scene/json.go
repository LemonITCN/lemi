package scene

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// 绘制指令的 JSON 由手写编码器输出：字段顺序固定、数值保留两位小数、省略默认值，保证金样稳定且体积小。

type jw struct {
	b     *bytes.Buffer
	first bool
}

func (w *jw) key(k string) {
	if !w.first {
		w.b.WriteByte(',')
	}
	w.first = false
	w.b.WriteByte('"')
	w.b.WriteString(k)
	w.b.WriteString(`":`)
}

func (w *jw) num(k string, v float64) {
	w.key(k)
	writeNum(w.b, v)
}

func (w *jw) numNZ(k string, v float64) {
	if Round2(v) != 0 {
		w.num(k, v)
	}
}

func (w *jw) str(k, v string) {
	w.key(k)
	writeStr(w.b, v)
}

func (w *jw) strNZ(k, v string) {
	if v != "" {
		w.str(k, v)
	}
}

func (w *jw) intp(k string, v *int) {
	if v != nil {
		w.key(k)
		w.b.WriteString(strconv.Itoa(*v))
	}
}

func (w *jw) nums(k string, v []float64) {
	if len(v) == 0 {
		return
	}
	w.key(k)
	w.b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			w.b.WriteByte(',')
		}
		writeNum(w.b, x)
	}
	w.b.WriteByte(']')
}

func writeNum(b *bytes.Buffer, v float64) {
	b.WriteString(strconv.FormatFloat(Round2(v), 'f', -1, 64))
}

// FormatNum 按绘制指令的精度格式化数值（SVG 也用）。
func FormatNum(v float64) string { return strconv.FormatFloat(Round2(v), 'f', -1, 64) }

func writeStr(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				b.WriteByte('\\')
				b.WriteByte(c)
			case c == '\n':
				b.WriteString(`\n`)
			case c == '\r':
				b.WriteString(`\r`)
			case c == '\t':
				b.WriteString(`\t`)
			case c < 0x20:
				b.WriteString(`\u00`)
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&0xF])
			default:
				b.WriteByte(c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteString("\x5cufffd") // �（写成 \x5c 免得被工具转成字面字符）
			i++
			continue
		}
		if r == ' ' || r == ' ' {
			b.WriteString(`\u202`)
			b.WriteByte(hex[r&0xF])
			i += size
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	b.WriteByte('"')
}

func writePaint(w *jw, k, color string, g *Gradient) {
	if g != nil {
		w.key(k)
		w.b.WriteString(`{"lin":[`)
		for i, v := range g.Lin {
			if i > 0 {
				w.b.WriteByte(',')
			}
			writeNum(w.b, v)
		}
		w.b.WriteString(`],"stops":[`)
		for i, s := range g.Stops {
			if i > 0 {
				w.b.WriteByte(',')
			}
			w.b.WriteByte('[')
			writeNum(w.b, s.Off)
			w.b.WriteByte(',')
			writeStr(w.b, s.Color)
			w.b.WriteByte(']')
		}
		w.b.WriteString(`]}`)
		return
	}
	w.strNZ(k, color)
}

func writeCommon(w *jw, b *Base) {
	w.intp("tip", b.Tip)
	w.intp("act", b.Act)
	w.strNZ("id", b.ID)
}

func writeItem(b *bytes.Buffer, it Item) {
	w := &jw{b: b, first: true}
	b.WriteByte('{')
	w.str("t", it.kind())
	switch x := it.(type) {
	case *Rect:
		w.num("x", x.X)
		w.num("y", x.Y)
		w.num("w", x.W)
		w.num("h", x.H)
		w.numNZ("r", x.R)
		writePaint(w, "fill", x.Fill, x.FillG)
		w.strNZ("stroke", x.Stroke)
		w.numNZ("sw", x.SW)
		w.nums("dash", x.Dash)
	case *Line:
		w.num("x1", x.X1)
		w.num("y1", x.Y1)
		w.num("x2", x.X2)
		w.num("y2", x.Y2)
		w.str("stroke", x.Stroke)
		w.numNZ("sw", x.SW)
		w.nums("dash", x.Dash)
		w.strNZ("cap", x.Cap)
	case *Path:
		w.key("d")
		b.WriteByte('[')
		for i, s := range x.D {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`["`)
			b.WriteByte(s.Op)
			b.WriteByte('"')
			for j := 0; j < s.N(); j++ {
				b.WriteByte(',')
				writeNum(b, s.V[j])
			}
			b.WriteByte(']')
		}
		b.WriteByte(']')
		writePaint(w, "fill", x.Fill, x.FillG)
		w.strNZ("stroke", x.Stroke)
		w.numNZ("sw", x.SW)
		w.nums("dash", x.Dash)
		w.strNZ("cap", x.Cap)
		w.strNZ("join", x.Join)
	case *Circle:
		w.num("cx", x.CX)
		w.num("cy", x.CY)
		w.num("r", x.R)
		writePaint(w, "fill", x.Fill, x.FillG)
		w.strNZ("stroke", x.Stroke)
		w.numNZ("sw", x.SW)
	case *Text:
		w.num("x", x.X)
		w.num("y", x.Y)
		w.str("s", x.S)
		w.num("size", x.Size)
		w.str("color", x.Color)
		if x.Weight != 0 && x.Weight != 400 {
			w.key("weight")
			b.WriteString(strconv.Itoa(x.Weight))
		}
		if x.Font != "" && x.Font != "sans" {
			w.str("font", x.Font)
		}
		if x.Anchor != "" && x.Anchor != "start" {
			w.str("anchor", x.Anchor)
		}
		if x.Baseline != "" && x.Baseline != "alphabetic" {
			w.str("base", x.Baseline)
		}
		w.numNZ("rot", x.Rot)
		w.numNZ("max_w", x.MaxW)
	case *Group:
		w.key("items")
		writeItems(b, x.Items)
		if x.Clip != nil {
			w.nums("clip", x.Clip[:])
		}
		if x.Opacity > 0 && x.Opacity < 1 {
			w.num("opacity", x.Opacity)
		}
		w.numNZ("tx", x.TX)
		w.numNZ("ty", x.TY)
	}
	writeCommon(w, it.base())
	b.WriteByte('}')
}

func writeItems(b *bytes.Buffer, items []Item) {
	b.WriteByte('[')
	n := 0
	for _, it := range items {
		if it == nil {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		writeItem(b, it)
		n++
	}
	b.WriteByte(']')
}

// MarshalJSON 输出 §8.4 的绘制指令。
func (s *Scene) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	w := &jw{b: &b, first: true}
	b.WriteByte('{')
	w.num("w", s.W)
	w.num("h", s.H)
	w.str("bg", s.Bg)
	w.key("items")
	writeItems(&b, s.Items)
	if len(s.Tips) > 0 {
		w.key("tips")
		tb, err := json.Marshal(s.Tips)
		if err != nil {
			return nil, err
		}
		b.Write(tb)
	}
	if len(s.Acts) > 0 {
		w.key("acts")
		ab, err := json.Marshal(s.Acts)
		if err != nil {
			return nil, err
		}
		b.Write(ab)
	}
	if s.Camera != nil {
		w.key("camera")
		b.WriteString(`{"alpha":`)
		writeNum(&b, s.Camera.Alpha)
		b.WriteString(`,"beta":`)
		writeNum(&b, s.Camera.Beta)
		b.WriteString(`,"distance":`)
		writeNum(&b, s.Camera.Distance)
		b.WriteByte('}')
	}
	if s.AxisPointer != nil && len(s.AxisTips) > 0 {
		p := s.AxisPointer
		w.key("axis_pointer")
		pw := &jw{b: &b, first: true}
		b.WriteByte('{')
		typ := p.Type
		if typ == "" {
			typ = "line"
		}
		pw.str("type", typ)
		pw.strNZ("color", p.Color)
		pw.numNZ("sw", p.SW)
		pw.nums("dash", p.Dash)
		b.WriteByte('}')
	}
	if len(s.AxisTips) > 0 {
		w.key("axis_tips")
		b.WriteByte('[')
		for i, t := range s.AxisTips {
			if i > 0 {
				b.WriteByte(',')
			}
			tw := &jw{b: &b, first: true}
			b.WriteByte('{')
			tw.num("x0", t.X0)
			tw.num("x1", t.X1)
			tw.num("y0", t.Y0)
			tw.num("y1", t.Y1)
			if t.Horiz {
				tw.num("line_y", t.Line)
			} else {
				tw.num("line_x", t.Line)
			}
			tw.key("tip")
			b.WriteString(strconv.Itoa(t.Tip))
			b.WriteByte('}')
		}
		b.WriteByte(']')
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// ---------- 解码（render.scene_svg 收到的绘制指令） ----------

type rawItem struct {
	T      string            `json:"t"`
	X      float64           `json:"x"`
	Y      float64           `json:"y"`
	W      float64           `json:"w"`
	H      float64           `json:"h"`
	R      float64           `json:"r"`
	X1     float64           `json:"x1"`
	Y1     float64           `json:"y1"`
	X2     float64           `json:"x2"`
	Y2     float64           `json:"y2"`
	CX     float64           `json:"cx"`
	CY     float64           `json:"cy"`
	D      []json.RawMessage `json:"d"`
	Fill   json.RawMessage   `json:"fill"`
	Stroke string            `json:"stroke"`
	SW     float64           `json:"sw"`
	Dash   []float64         `json:"dash"`
	Cap    string            `json:"cap"`
	Join   string            `json:"join"`
	S      string            `json:"s"`
	Size   float64           `json:"size"`
	Color  string            `json:"color"`
	Weight int               `json:"weight"`
	Font   string            `json:"font"`
	Anchor string            `json:"anchor"`
	Base   string            `json:"base"`
	Rot    float64           `json:"rot"`
	MaxW   float64           `json:"max_w"`
	Items  []json.RawMessage `json:"items"`
	Clip   []float64         `json:"clip"`
	Op     float64           `json:"opacity"`
	TX     float64           `json:"tx"`
	TY     float64           `json:"ty"`
	Tip    *int              `json:"tip"`
	Act    *int              `json:"act"`
	ID     string            `json:"id"`
}

type rawScene struct {
	W           float64           `json:"w"`
	H           float64           `json:"h"`
	Bg          string            `json:"bg"`
	Items       []json.RawMessage `json:"items"`
	Tips        []Tip             `json:"tips"`
	Acts        []Act             `json:"acts"`
	Camera      *Camera           `json:"camera"`
	AxisPointer *struct {
		Type  string    `json:"type"`
		Color string    `json:"color"`
		SW    float64   `json:"sw"`
		Dash  []float64 `json:"dash"`
	} `json:"axis_pointer"`
	AxisTips []struct {
		X0    float64  `json:"x0"`
		X1    float64  `json:"x1"`
		Y0    float64  `json:"y0"`
		Y1    float64  `json:"y1"`
		LineX *float64 `json:"line_x"`
		LineY *float64 `json:"line_y"`
		Tip   int      `json:"tip"`
	} `json:"axis_tips"`
}

// 解码上限，防止界面传来的超大或过深的绘制指令拖垮核心。
const (
	maxDecodeItems = 2_000_000
	maxDecodeDepth = 64
)

// UnmarshalJSON 解析绘制指令。
func (s *Scene) UnmarshalJSON(data []byte) error {
	var r rawScene
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	s.W, s.H, s.Bg, s.Tips, s.Acts, s.Camera = r.W, r.H, r.Bg, r.Tips, r.Acts, r.Camera
	s.AxisPointer, s.AxisTips = nil, nil
	if p := r.AxisPointer; p != nil {
		s.AxisPointer = &AxisPointer{Type: p.Type, Color: p.Color, SW: p.SW, Dash: p.Dash}
	}
	for _, t := range r.AxisTips {
		at := AxisTip{X0: t.X0, X1: t.X1, Y0: t.Y0, Y1: t.Y1, Tip: t.Tip}
		switch {
		case t.LineY != nil:
			at.Horiz, at.Line = true, *t.LineY
		case t.LineX != nil:
			at.Line = *t.LineX
		}
		s.AxisTips = append(s.AxisTips, at)
	}
	count := 0
	items, err := decodeItems(r.Items, 0, &count)
	if err != nil {
		return err
	}
	s.Items = items
	return nil
}

func decodeItems(raw []json.RawMessage, depth int, count *int) ([]Item, error) {
	if depth > maxDecodeDepth {
		return nil, errors.New("绘制指令嵌套过深")
	}
	out := make([]Item, 0, len(raw))
	for _, m := range raw {
		*count++
		if *count > maxDecodeItems {
			return nil, errors.New("绘制指令元素过多")
		}
		var r rawItem
		if err := json.Unmarshal(m, &r); err != nil {
			return nil, err
		}
		b := Base{ID: r.ID, Tip: r.Tip, Act: r.Act}
		fill, grad, err := decodePaint(r.Fill)
		if err != nil {
			return nil, err
		}
		switch r.T {
		case "rect":
			out = append(out, &Rect{Base: b, X: r.X, Y: r.Y, W: r.W, H: r.H, R: r.R, Fill: fill, FillG: grad, Stroke: r.Stroke, SW: r.SW, Dash: r.Dash})
		case "line":
			out = append(out, &Line{Base: b, X1: r.X1, Y1: r.Y1, X2: r.X2, Y2: r.Y2, Stroke: r.Stroke, SW: r.SW, Dash: r.Dash, Cap: r.Cap})
		case "path":
			d, err := decodeSegs(r.D)
			if err != nil {
				return nil, err
			}
			out = append(out, &Path{Base: b, D: d, Fill: fill, FillG: grad, Stroke: r.Stroke, SW: r.SW, Dash: r.Dash, Cap: r.Cap, Join: r.Join})
		case "circle":
			out = append(out, &Circle{Base: b, CX: r.CX, CY: r.CY, R: r.R, Fill: fill, FillG: grad, Stroke: r.Stroke, SW: r.SW})
		case "text":
			out = append(out, &Text{Base: b, X: r.X, Y: r.Y, S: r.S, Size: r.Size, Color: r.Color, Weight: r.Weight, Font: r.Font,
				Anchor: r.Anchor, Baseline: r.Base, Rot: r.Rot, MaxW: r.MaxW})
		case "group":
			items, err := decodeItems(r.Items, depth+1, count)
			if err != nil {
				return nil, err
			}
			g := &Group{Base: b, Items: items, Opacity: r.Op, TX: r.TX, TY: r.TY}
			if len(r.Clip) == 4 {
				g.Clip = &[4]float64{r.Clip[0], r.Clip[1], r.Clip[2], r.Clip[3]}
			}
			out = append(out, g)
		default:
			// 不认识的元素忽略（新版核心可能增加类型）
		}
	}
	return out, nil
}

func decodePaint(raw json.RawMessage) (string, *Gradient, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	if raw[0] == '"' {
		var s string
		err := json.Unmarshal(raw, &s)
		return s, nil, err
	}
	var g struct {
		Lin   []float64         `json:"lin"`
		Stops []json.RawMessage `json:"stops"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return "", nil, err
	}
	if len(g.Lin) != 4 {
		return "", nil, errors.New("渐变需要 lin: [x1, y1, x2, y2]")
	}
	out := &Gradient{Lin: [4]float64{g.Lin[0], g.Lin[1], g.Lin[2], g.Lin[3]}}
	for _, st := range g.Stops {
		var pair []any
		if err := json.Unmarshal(st, &pair); err != nil || len(pair) != 2 {
			return "", nil, errors.New("渐变色标应为 [位置, 颜色]")
		}
		off, _ := pair[0].(float64)
		col, _ := pair[1].(string)
		out.Stops = append(out.Stops, Stop{Off: off, Color: col})
	}
	return "", out, nil
}

func decodeSegs(raw []json.RawMessage) ([]Seg, error) {
	out := make([]Seg, 0, len(raw))
	for _, m := range raw {
		var arr []any
		if err := json.Unmarshal(m, &arr); err != nil || len(arr) == 0 {
			return nil, errors.New("路径命令格式不对")
		}
		op, _ := arr[0].(string)
		if len(op) != 1 {
			return nil, fmt.Errorf("不认识的路径命令 %v", arr[0])
		}
		s := Seg{Op: op[0]}
		n := s.N()
		if s.Op != 'M' && s.Op != 'L' && s.Op != 'Q' && s.Op != 'C' && s.Op != 'Z' {
			return nil, fmt.Errorf("不认识的路径命令 %s", op)
		}
		if len(arr)-1 < n {
			return nil, fmt.Errorf("路径命令 %s 参数不够", op)
		}
		for i := 0; i < n; i++ {
			v, _ := arr[i+1].(float64)
			s.V[i] = v
		}
		out = append(out, s)
	}
	return out, nil
}
