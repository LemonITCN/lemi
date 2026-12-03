package chart

import (
	"embed"
	"encoding/json"
)

// 自测样例直接用金样测试的输入（testdata/*.json，结构同 GET /charts/{id} 的 chart 对象），一份数据两处用。
//
//go:embed testdata/bar-basic.json testdata/bar-stack-horizontal.json testdata/line-marks.json testdata/area-stack.json
//go:embed testdata/pie-basic.json testdata/pie-donut.json testdata/pie-rose.json testdata/scatter-basic.json testdata/scatter-bubble.json
//go:embed testdata/heatmap.json testdata/funnel.json testdata/radar.json testdata/sankey.json testdata/treemap.json testdata/sunburst.json
//go:embed testdata/boxplot.json testdata/candlestick.json testdata/gauge.json testdata/bar3d.json testdata/scatter3d.json testdata/surface.json
//go:embed testdata/bar-line-dual-axis.json testdata/dataset-encode.json testdata/monitor-bytes.json testdata/latency-ms.json
//go:embed testdata/percent-area.json testdata/formats.json
var sampleFS embed.FS

// Sample 是一个自测样例。
type Sample struct {
	Title string          `json:"title"`
	Chart json.RawMessage `json:"chart"`
}

var sampleList = []struct{ file, title string }{
	{"bar-basic", "柱状图"},
	{"bar-stack-horizontal", "条形图（横向堆叠）"},
	{"line-marks", "折线图（平均值与最值标记）"},
	{"area-stack", "面积图（堆叠、平滑）"},
	{"pie-basic", "饼图"},
	{"pie-donut", "环形图"},
	{"pie-rose", "玫瑰图"},
	{"scatter-basic", "散点图"},
	{"scatter-bubble", "气泡图"},
	{"heatmap", "热力图"},
	{"funnel", "漏斗图"},
	{"radar", "雷达图"},
	{"sankey", "桑基图"},
	{"treemap", "矩形树图"},
	{"sunburst", "旭日图"},
	{"boxplot", "箱线图"},
	{"candlestick", "K 线图"},
	{"gauge", "仪表盘"},
	{"bar3d", "3D 柱状图"},
	{"scatter3d", "3D 散点图"},
	{"surface", "3D 曲面图"},
	{"bar-line-dual-axis", "柱线混合（双 y 轴）"},
	{"dataset-encode", "dataset + encode"},
	{"monitor-bytes", "监控曲线（字节，按坐标轴提示）"},
	{"latency-ms", "健康检查延迟曲线（毫秒）"},
	{"percent-area", "使用率（百分比）"},
	{"formats", "数值格式（紧凑数与模板）"},
}

// Samples 返回自测样例：19 种类型各至少一个（selftest.samples）。
func Samples() []Sample {
	out := make([]Sample, 0, len(sampleList))
	for _, s := range sampleList {
		b, err := sampleFS.ReadFile("testdata/" + s.file + ".json")
		if err != nil {
			continue
		}
		out = append(out, Sample{Title: s.title, Chart: json.RawMessage(b)})
	}
	return out
}
