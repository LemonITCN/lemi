package scene

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// RGBA 颜色。
type RGBA struct{ R, G, B, A uint8 }

var named = map[string]string{
	"black": "#000000", "white": "#ffffff", "red": "#ff0000", "green": "#008000", "blue": "#0000ff", "yellow": "#ffff00",
	"orange": "#ffa500", "purple": "#800080", "gray": "#808080", "grey": "#808080", "silver": "#c0c0c0", "maroon": "#800000",
	"olive": "#808000", "lime": "#00ff00", "aqua": "#00ffff", "cyan": "#00ffff", "teal": "#008080", "navy": "#000080",
	"fuchsia": "#ff00ff", "magenta": "#ff00ff", "pink": "#ffc0cb", "brown": "#a52a2a", "gold": "#ffd700", "skyblue": "#87ceeb",
	"steelblue": "#4682b4", "tomato": "#ff6347", "coral": "#ff7f50", "salmon": "#fa8072", "orchid": "#da70d6", "violet": "#ee82ee",
	"indigo": "#4b0082", "crimson": "#dc143c", "darkred": "#8b0000", "darkgreen": "#006400", "darkblue": "#00008b",
	"lightgray": "#d3d3d3", "lightgrey": "#d3d3d3", "darkgray": "#a9a9a9", "darkgrey": "#a9a9a9", "lightblue": "#add8e6",
	"lightgreen": "#90ee90", "royalblue": "#4169e1", "seagreen": "#2e8b57", "chocolate": "#d2691e", "tan": "#d2b48c",
	"khaki": "#f0e68c", "turquoise": "#40e0d0", "slategray": "#708090", "dodgerblue": "#1e90ff", "forestgreen": "#228b22",
	"firebrick": "#b22222", "goldenrod": "#daa520", "hotpink": "#ff69b4", "lavender": "#e6e6fa", "beige": "#f5f5dc",
	"ivory": "#fffff0", "mintcream": "#f5fffa", "whitesmoke": "#f5f5f5", "gainsboro": "#dcdcdc", "transparent": "#00000000",
}

// ParseColor 解析 #rgb、#rgba、#rrggbb、#rrggbbaa、rgb()/rgba()、hsl()/hsla() 与常见颜色名。
func ParseColor(s string) (RGBA, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if v, ok := named[s]; ok {
		s = v
	}
	if strings.HasPrefix(s, "#") {
		h := s[1:]
		switch len(h) {
		case 3, 4:
			var b strings.Builder
			for _, c := range h {
				b.WriteRune(c)
				b.WriteRune(c)
			}
			h = b.String()
		}
		if len(h) != 6 && len(h) != 8 {
			return RGBA{}, false
		}
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			return RGBA{}, false
		}
		if len(h) == 6 {
			return RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}, true
		}
		return RGBA{uint8(v >> 24), uint8(v >> 16), uint8(v >> 8), uint8(v)}, true
	}
	open := strings.IndexByte(s, '(')
	if open < 0 || !strings.HasSuffix(s, ")") {
		return RGBA{}, false
	}
	fn := strings.TrimSpace(s[:open])
	body := strings.NewReplacer("/", ",", " ", ",").Replace(s[open+1 : len(s)-1])
	var parts []string
	for _, p := range strings.Split(body, ",") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	num := func(p string, scale float64) (float64, bool) {
		pct := strings.HasSuffix(p, "%")
		p = strings.TrimSuffix(strings.TrimSuffix(p, "%"), "deg")
		f, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0, false
		}
		if pct {
			return f / 100 * scale, true
		}
		return f, true
	}
	alpha := 255.0
	if len(parts) == 4 {
		a, ok := num(parts[3], 1)
		if !ok {
			return RGBA{}, false
		}
		if a > 1 && !strings.HasSuffix(parts[3], "%") {
			a = 1
		}
		alpha = clamp(a, 0, 1) * 255
	} else if len(parts) != 3 {
		return RGBA{}, false
	}
	switch fn {
	case "rgb", "rgba":
		var c [3]float64
		for i := 0; i < 3; i++ {
			v, ok := num(parts[i], 255)
			if !ok {
				return RGBA{}, false
			}
			c[i] = clamp(v, 0, 255)
		}
		return RGBA{uint8(math.Round(c[0])), uint8(math.Round(c[1])), uint8(math.Round(c[2])), uint8(math.Round(alpha))}, true
	case "hsl", "hsla":
		h, ok1 := num(parts[0], 360)
		sat, ok2 := num(parts[1], 1)
		l, ok3 := num(parts[2], 1)
		if !ok1 || !ok2 || !ok3 {
			return RGBA{}, false
		}
		if !strings.HasSuffix(parts[1], "%") && sat > 1 {
			sat /= 100
		}
		if !strings.HasSuffix(parts[2], "%") && l > 1 {
			l /= 100
		}
		r, g, b := hslToRGB(math.Mod(math.Mod(h, 360)+360, 360)/360, clamp(sat, 0, 1), clamp(l, 0, 1))
		return RGBA{r, g, b, uint8(math.Round(alpha))}, true
	}
	return RGBA{}, false
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	if s == 0 {
		v := uint8(math.Round(l * 255))
		return v, v, v
	}
	var q float64
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	hue := func(t float64) float64 {
		if t < 0 {
			t++
		}
		if t > 1 {
			t--
		}
		switch {
		case t < 1.0/6:
			return p + (q-p)*6*t
		case t < 0.5:
			return q
		case t < 2.0/3:
			return p + (q-p)*(2.0/3-t)*6
		}
		return p
	}
	return uint8(math.Round(hue(h+1.0/3) * 255)), uint8(math.Round(hue(h) * 255)), uint8(math.Round(hue(h-1.0/3) * 255))
}

// Hex 输出 #rrggbb（不透明）或 #rrggbbaa。
func (c RGBA) Hex() string {
	if c.A == 255 {
		return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", c.R, c.G, c.B, c.A)
}

// Opaque 返回 #rrggbb 与 0~1 的不透明度（SVG 输出用）。
func (c RGBA) Opaque() (string, float64) {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B), float64(c.A) / 255
}

// NormColor 把任意可识别的颜色规范成 #rrggbb / #rrggbbaa；不认识时返回 fallback。
func NormColor(s, fallback string) string {
	if c, ok := ParseColor(s); ok {
		return c.Hex()
	}
	return fallback
}

// Alpha 给颜色乘上不透明度 a（0~1）。
func Alpha(s string, a float64) string {
	c, ok := ParseColor(s)
	if !ok {
		return s
	}
	c.A = uint8(math.Round(float64(c.A) * clamp(a, 0, 1)))
	return c.Hex()
}

// Mix 按 t（0 = a，1 = b）混合两种颜色。
func Mix(a, b string, t float64) string {
	ca, ok1 := ParseColor(a)
	cb, ok2 := ParseColor(b)
	if !ok1 || !ok2 {
		return a
	}
	t = clamp(t, 0, 1)
	m := func(x, y uint8) uint8 { return uint8(math.Round(float64(x)*(1-t) + float64(y)*t)) }
	return RGBA{m(ca.R, cb.R), m(ca.G, cb.G), m(ca.B, cb.B), m(ca.A, cb.A)}.Hex()
}

// Lighten 向白色混合。
func Lighten(s string, t float64) string { return Mix(s, "#ffffff", t) }

// Darken 向黑色混合。
func Darken(s string, t float64) string { return Mix(s, "#000000", t) }

// Shade 按亮度调整：t > 0 变亮，t < 0 变暗（3D 面片的明暗用）。
func Shade(s string, t float64) string {
	c, ok := ParseColor(s)
	if !ok {
		return s
	}
	a := c.A
	var out string
	if t >= 0 {
		out = Lighten(RGBA{c.R, c.G, c.B, 255}.Hex(), t)
	} else {
		out = Darken(RGBA{c.R, c.G, c.B, 255}.Hex(), -t)
	}
	if a != 255 {
		oc, _ := ParseColor(out)
		oc.A = a
		return oc.Hex()
	}
	return out
}

// Luminance 返回相对亮度（0~1），用来在深色块上选白字、浅色块上选黑字。
func Luminance(s string) float64 {
	c, ok := ParseColor(s)
	if !ok {
		return 1
	}
	f := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*f(c.R) + 0.7152*f(c.G) + 0.0722*f(c.B)
}

// Contrast 在给定底色上选可读的文字色（深色或浅色）。
func Contrast(bg, dark, light string) string {
	if Luminance(bg) > 0.45 {
		return dark
	}
	return light
}
