// Package icons 是三端共用的图标集（docs/desktop.md §8.2）：与网页版同一套（lemi-console/src/components/icons/icons.ts，
// 24×24、描边风格），由生成器把 SVG 转成绝对坐标的 M / L / C / Z 路径命令，三端不需要 SVG 解析器；
// 另有数据库类型图标（mysql、postgres、mongodb、redis、elasticsearch、sqlite），带品牌色。
package icons

//go:generate go run gen/main.go

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"sync"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// genPart / genIcon 是生成文件里的紧凑写法：d 为 "M12 5L12 19C…Z" 形式的绝对命令串。
type genPart struct {
	d       string
	stroke  bool
	fill    bool
	opacity float64
	dash    []float64
}

type genIcon struct {
	color string
	parts []genPart
}

// Icon 是一个图标。坐标在 W×H（24×24）视窗里。
type Icon struct {
	W, H  float64
	Color string // 彩色图标的颜色；空 = 用当前文字色
	Parts []Part
}

// Part 是图标的一个部件。
type Part struct {
	D       []scene.Seg // 只有 M、L、C、Z
	Stroke  bool        // 描边：线宽 1.6（24 视窗下，按实际尺寸缩放），圆角端点与连接
	Fill    bool        // 填充
	Opacity float64     // 0 或 1 = 不透明
	Dash    []float64   // 虚线（24 视窗下的长度）
	Color   string      // 部件自己的颜色；优先于 Icon.Color 与当前文字色
}

// StrokeWidth 是 24 视窗下的描边线宽（与网页版 Icon.vue 一致）。
const StrokeWidth = 1.6

var (
	once sync.Once
	all  map[string]Icon
)

func load() {
	all = make(map[string]Icon, len(generated))
	for name, g := range generated {
		ic := Icon{W: 24, H: 24, Color: g.color}
		for _, p := range g.parts {
			d, err := parseCmds(p.d)
			if err != nil {
				panic(fmt.Sprintf("图标 %s 的生成数据有误：%v", name, err))
			}
			ic.Parts = append(ic.Parts, Part{D: d, Stroke: p.stroke, Fill: p.fill, Opacity: p.opacity, Dash: p.dash})
		}
		all[name] = ic
	}
}

// All 返回全部图标（名字 → 图标）。返回的是副本，可以放心修改 map 本身；Part 里的切片是共享的，不要改。
func All() map[string]Icon {
	once.Do(load)
	out := make(map[string]Icon, len(all))
	for k, v := range all {
		out[k] = v
	}
	return out
}

// Get 取一个图标。
func Get(name string) (Icon, bool) {
	once.Do(load)
	ic, ok := all[name]
	return ic, ok
}

// Names 返回全部图标名（按字母排序）。
func Names() []string {
	once.Do(load)
	out := make([]string, 0, len(all))
	for k := range all {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// parseCmds 解析生成文件里的绝对命令串（M x y、L x y、C x1 y1 x2 y2 x y、Z）。
func parseCmds(s string) ([]scene.Seg, error) {
	var out []scene.Seg
	i := 0
	readNum := func() (float64, error) {
		for i < len(s) && (s[i] == ' ' || s[i] == ',') {
			i++
		}
		j := i
		if j < len(s) && (s[j] == '-' || s[j] == '+') {
			j++
		}
		for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' || s[j] == 'e') {
			j++
		}
		if j == i {
			return 0, fmt.Errorf("位置 %d 应为数字", i)
		}
		v, err := strconv.ParseFloat(s[i:j], 64)
		i = j
		return v, err
	}
	for i < len(s) {
		c := s[i]
		if c == ' ' {
			i++
			continue
		}
		seg := scene.Seg{Op: c}
		n := seg.N()
		if c != 'M' && c != 'L' && c != 'C' && c != 'Z' {
			return nil, fmt.Errorf("不认识的命令 %q", c)
		}
		i++
		for k := 0; k < n; k++ {
			v, err := readNum()
			if err != nil {
				return nil, err
			}
			seg.V[k] = v
		}
		out = append(out, seg)
	}
	return out, nil
}

// MarshalJSON 输出 §8.2 的图标格式：{"w":24,"h":24,"color"?,"parts":[{"d":[["M",x,y],…],"stroke":true,"fill":false,"opacity"?,"dash"?,"color"?}]}。
func (ic Icon) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"w":`)
	b.WriteString(scene.FormatNum(ic.W))
	b.WriteString(`,"h":`)
	b.WriteString(scene.FormatNum(ic.H))
	if ic.Color != "" {
		b.WriteString(`,"color":`)
		b.WriteString(strconv.Quote(ic.Color))
	}
	b.WriteString(`,"parts":[`)
	for i, p := range ic.Parts {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"d":[`)
		for j, s := range p.D {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`["`)
			b.WriteByte(s.Op)
			b.WriteByte('"')
			for k := 0; k < s.N(); k++ {
				b.WriteByte(',')
				b.WriteString(scene.FormatNum(s.V[k]))
			}
			b.WriteByte(']')
		}
		b.WriteString(`],"stroke":`)
		b.WriteString(strconv.FormatBool(p.Stroke))
		b.WriteString(`,"fill":`)
		b.WriteString(strconv.FormatBool(p.Fill))
		if p.Opacity > 0 && p.Opacity < 1 {
			b.WriteString(`,"opacity":`)
			b.WriteString(scene.FormatNum(p.Opacity))
		}
		if len(p.Dash) > 0 {
			b.WriteString(`,"dash":[`)
			for k, d := range p.Dash {
				if k > 0 {
					b.WriteByte(',')
				}
				b.WriteString(scene.FormatNum(d))
			}
			b.WriteByte(']')
		}
		if p.Color != "" {
			b.WriteString(`,"color":`)
			b.WriteString(strconv.Quote(p.Color))
		}
		b.WriteByte('}')
	}
	b.WriteString("]}")
	return b.Bytes(), nil
}

// Draw 把图标画进场景：左上角 (x, y)、边长 size，按 size/24 缩放；描边线宽 1.6×缩放、圆角端点与连接。
// 颜色优先级：部件 color > 图标 color > 参数 color（当前文字色）。不认识的名字画 page-empty（同网页版 Icon.vue）。
func Draw(name string, x, y, size float64, color string) []scene.Item {
	ic, ok := Get(name)
	if !ok {
		if ic, ok = Get("page-empty"); !ok {
			return nil
		}
	}
	k := size / ic.W
	out := make([]scene.Item, 0, len(ic.Parts))
	for _, p := range ic.Parts {
		col := color
		if ic.Color != "" {
			col = ic.Color
		}
		if p.Color != "" {
			col = p.Color
		}
		if p.Opacity > 0 && p.Opacity < 1 {
			col = scene.Alpha(col, p.Opacity)
		}
		d := make([]scene.Seg, len(p.D))
		for i, s := range p.D {
			ns := scene.Seg{Op: s.Op}
			for j := 0; j+1 < s.N(); j += 2 {
				ns.V[j] = x + s.V[j]*k
				ns.V[j+1] = y + s.V[j+1]*k
			}
			d[i] = ns
		}
		path := &scene.Path{D: d, Cap: "round", Join: "round"}
		if p.Fill {
			path.Fill = col
		}
		if p.Stroke {
			path.Stroke = col
			path.SW = StrokeWidth * k
			if len(p.Dash) > 0 {
				path.Dash = make([]float64, len(p.Dash))
				for i, v := range p.Dash {
					path.Dash[i] = v * k
				}
			}
		}
		out = append(out, path)
	}
	return out
}
