package scene

import "math"

const pi = math.Pi

func cos(a float64) float64 { return math.Cos(a) }
func sin(a float64) float64 { return math.Sin(a) }
func tan(a float64) float64 { return math.Tan(a) }
func abs(a float64) float64 { return math.Abs(a) }

// Round2 保留两位小数（输出 JSON 与 SVG 时用，让金样稳定、体积小）。
func Round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*100) / 100
	if r == 0 {
		return 0 // 去掉 -0
	}
	return r
}
