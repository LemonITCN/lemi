// Package theme 是公共引擎的主题：语义颜色表（core.palette，docs/desktop.md §8.3）、图表与图的配色，以及文字度量。
// 颜色与网页版 lemi-console/src/styles 的令牌一致；图表配色取 ECharts 默认主题与 dark 主题，图的配色接近 Mermaid 默认主题。
package theme

import (
	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
)

// Theme 是一套主题（浅色或深色）加文字度量。
type Theme struct {
	Name string // light | dark
	Dark bool
	M    *scene.Metrics

	// 语义色（core.palette 的同名键）
	Accent, Danger, Warning, Success, Info string
	Text, Text2, Text3                     string // text / text_secondary / text_tertiary
	Border, BorderStrong                   string
	Bg, BgAlt, BgHover                     string
	Selection                              string
	GridModified, GridInserted             string
	GridDeleted, GridNull                  string
	ProdBorder, EnvTest, EnvDev            string
	HealthUp, HealthDown                   string
	HealthPartial, HealthNone              string
	SuccessSoft, DangerSoft, WarningSoft   string            // 状态的浅底色（徽标、提示条）
	Syntax                                 map[string]string // 词法类型 → 颜色（§8.8）
	Series                                 []string          // 图表系列色
	Monitor                                []string          // 监控曲线与健康检查延迟曲线的主色、次色（网页版 --viz-1 / --viz-2）

	Chart   ChartColors
	Diagram DiagramColors
}

// ChartColors 是图表组件的颜色（ECharts 默认主题 / dark 主题的取值）。
type ChartColors struct {
	Title       string // 标题
	Subtext     string // 副标题
	Text        string // 数据标签等正文
	AxisLabel   string // 坐标轴文字
	AxisLine    string // 坐标轴线与刻度
	SplitLine   string // 网格分隔线
	SplitArea   string // 分隔区域（雷达图）
	Legend      string // 图例文字
	LegendOff   string // 关闭的图例
	TipBg       string // 提示框底色（界面画提示时可参考）
	TipText     string
	Border      string // 扇区、矩形块之间的分隔描边
	Gauge       string // 仪表盘底轨
	Zero        string // 3D 坐标框
	VisualLow   string // visualMap 默认低值色
	VisualHigh  string // visualMap 默认高值色
	VisualMid   string
	Unsupported string
	Pointer     string // 提示指示线（tooltip.axisPointer type=line）
	Shadow      string // 提示指示阴影（type=shadow）
}

// DiagramColors 是 Mermaid 图与 ER 图的颜色。
type DiagramColors struct {
	NodeFill, NodeStroke, NodeText   string
	Line, EdgeLabelBg, EdgeText      string
	ClusterFill, ClusterStroke       string
	ClusterText                      string
	NoteFill, NoteStroke, NoteText   string
	ActorFill, ActorStroke           string
	ActivationFill, ActivationStroke string
	BlockStroke, BlockLabelFill      string // 时序图 loop/alt 框
	StartFill                        string // 状态图起止点
	EntityHeader, EntityStroke       string // ER 实体
	RowOdd, RowEven                  string
	KeyPK, KeyFK                     string // 主键、外键标记
	Muted                            string // 类型等次要文字
	Grid                             string // 甘特图网格线
	Today                            string
	Error, ErrorBg                   string
}

var light = Theme{
	Name: "light", Dark: false,
	Accent: "#b59a12", Danger: "#d44c47", Warning: "#c27c0e", Success: "#2f8a5b", Info: "#337ea9",
	Text: "#2b2b2a", Text2: "#64635f", Text3: "#9a9994",
	Border: "#37352f1a", BorderStrong: "#37352f2e",
	Bg: "#ffffff", BgAlt: "#f8f8f7", BgHover: "#37352f0f",
	Selection:    "#2f6fde33",
	GridModified: "#cb912f2e", GridInserted: "#4483611f", GridDeleted: "#d44c471a", GridNull: "#9a9994",
	ProdBorder: "#d44c47", EnvTest: "#c27c0e", EnvDev: "#2f8a5b",
	HealthUp: "#3f9b6b", HealthDown: "#d9534f", HealthPartial: "#e0a33a", HealthNone: "#37352f1a",
	SuccessSoft: "#2f8a5b1f", DangerSoft: "#d44c471a", WarningSoft: "#c27c0e21",
	Syntax: map[string]string{
		"keyword": "#1f5fbf", "function": "#7a3fb0", "type": "#0f7b8a", "ident": "#2b2b2a", "quoted_ident": "#8a5a0b",
		"string": "#2a7a3b", "number": "#b0531a", "comment": "#8a8984", "operator": "#5d5c58", "punct": "#64635f",
		"variable": "#8a5a0b", "field": "#0f7b8a", "command": "#1f5fbf", "error": "#d44c47",
	},
	Series:  []string{"#5470c6", "#91cc75", "#fac858", "#ee6666", "#73c0de", "#3ba272", "#fc8452", "#9a60b4", "#ea7ccc"},
	Monitor: []string{"#2a78d6", "#eb6834"},
	Chart: ChartColors{
		Title: "#464646", Subtext: "#6e7079", Text: "#464646", AxisLabel: "#6e7079", AxisLine: "#6e7079",
		SplitLine: "#e0e6f1", SplitArea: "#fafafa", Legend: "#333333", LegendOff: "#cccccc",
		TipBg: "#ffffff", TipText: "#666666", Border: "#ffffff", Gauge: "#e6ebf8", Zero: "#c9cbd4",
		VisualLow: "#f6efa6", VisualMid: "#e9a25f", VisualHigh: "#bf444c", Unsupported: "#9a9994", Pointer: "#b9bec9", Shadow: "#d2dbee33",
	},
	Diagram: DiagramColors{
		NodeFill: "#ececff", NodeStroke: "#9370db", NodeText: "#333333",
		Line: "#333333", EdgeLabelBg: "#e8e8e8e6", EdgeText: "#333333",
		ClusterFill: "#ffffde", ClusterStroke: "#aaaa33", ClusterText: "#333333",
		NoteFill: "#fff5ad", NoteStroke: "#aaaa33", NoteText: "#333333",
		ActorFill: "#ececff", ActorStroke: "#9370db",
		ActivationFill: "#f4f4f4", ActivationStroke: "#666666",
		BlockStroke: "#9370db", BlockLabelFill: "#ececff",
		StartFill:    "#333333",
		EntityHeader: "#ececff", EntityStroke: "#9370db", RowOdd: "#ffffff", RowEven: "#f7f7fb",
		KeyPK: "#cb912f", KeyFK: "#337ea9", Muted: "#8a8984", Grid: "#e5e5e5", Today: "#dd4422",
		Error: "#d44c47", ErrorBg: "#fdebec",
	},
}

var dark = Theme{
	Name: "dark", Dark: true,
	Accent: "#b59a12", Danger: "#e66a64", Warning: "#e0a53a", Success: "#4fb37f", Info: "#5e87c9",
	Text: "#e6e6e3", Text2: "#a3a29e", Text3: "#73726e",
	Border: "#ffffff17", BorderStrong: "#ffffff29",
	Bg: "#191919", BgAlt: "#202020", BgHover: "#ffffff0e",
	Selection:    "#5e87c959",
	GridModified: "#cb912f2e", GridInserted: "#4483611f", GridDeleted: "#d44c471a", GridNull: "#73726e",
	ProdBorder: "#e66a64", EnvTest: "#e0a53a", EnvDev: "#4fb37f",
	HealthUp: "#4fb37f", HealthDown: "#e66a64", HealthPartial: "#e0a53a", HealthNone: "#ffffff17",
	SuccessSoft: "#4fb37f24", DangerSoft: "#e66a6424", WarningSoft: "#e0a53a24",
	Syntax: map[string]string{
		"keyword": "#7aa7f0", "function": "#c49ae8", "type": "#6ec5cf", "ident": "#e6e6e3", "quoted_ident": "#d9b56c",
		"string": "#8ac78f", "number": "#e2a272", "comment": "#7c7b76", "operator": "#b0afab", "punct": "#a3a29e",
		"variable": "#d9b56c", "field": "#6ec5cf", "command": "#7aa7f0", "error": "#e66a64",
	},
	Series:  []string{"#4992ff", "#7cffb2", "#fddd60", "#ff6e76", "#58d9f9", "#05c091", "#ff8a45", "#8d48e3", "#dd79ff"},
	Monitor: []string{"#3987e5", "#d95926"},
	Chart: ChartColors{
		Title: "#eef1fa", Subtext: "#b9b8ce", Text: "#eef1fa", AxisLabel: "#b9b8ce", AxisLine: "#b9b8ce",
		SplitLine: "#484753", SplitArea: "#ffffff08", Legend: "#b9b8ce", LegendOff: "#555555",
		TipBg: "#2b2b2b", TipText: "#e6e6e3", Border: "#191919", Gauge: "#33334a", Zero: "#5a5a66",
		VisualLow: "#4a3f8f", VisualMid: "#b4568f", VisualHigh: "#f2a65a", Unsupported: "#73726e", Pointer: "#6e7079", Shadow: "#ffffff14",
	},
	Diagram: DiagramColors{
		NodeFill: "#1f2020", NodeStroke: "#81b1db", NodeText: "#e6e6e3",
		Line: "#c8c8c8", EdgeLabelBg: "#2b2b2be6", EdgeText: "#e6e6e3",
		ClusterFill: "#262833", ClusterStroke: "#5f6478", ClusterText: "#e6e6e3",
		NoteFill: "#3d3a28", NoteStroke: "#8f8a5a", NoteText: "#e6e6e3",
		ActorFill: "#1f2020", ActorStroke: "#81b1db",
		ActivationFill: "#2f3035", ActivationStroke: "#9a9a9a",
		BlockStroke: "#81b1db", BlockLabelFill: "#24303d",
		StartFill:    "#e6e6e3",
		EntityHeader: "#24303d", EntityStroke: "#81b1db", RowOdd: "#1f2020", RowEven: "#252628",
		KeyPK: "#ca9849", KeyFK: "#5e87c9", Muted: "#8f8e8a", Grid: "#333333", Today: "#e66a64",
		Error: "#e66a64", ErrorBg: "#3a2424",
	},
}

// Get 取主题（"dark" 为深色，其余为浅色）；m 为 nil 时用内置度量。返回的是副本，可以放心修改。
func Get(name string, m *scene.Metrics) *Theme {
	var t Theme
	if name == "dark" {
		t = dark
	} else {
		t = light
	}
	t.Syntax = copyMap(t.Syntax)
	t.Series = append([]string(nil), t.Series...)
	t.Monitor = append([]string(nil), t.Monitor...)
	if m == nil {
		m = scene.DefaultMetrics()
	}
	t.M = m
	return &t
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SeriesColor 取第 i 个系列色（循环使用）。
func (t *Theme) SeriesColor(i int) string {
	if len(t.Series) == 0 {
		return "#5470c6"
	}
	if i < 0 {
		i = -i
	}
	return t.Series[i%len(t.Series)]
}

// Palette 返回 core.palette 的颜色表：键是 §8.3 的语义名（扁平，带点号），值是 #rrggbb / #rrggbbaa，
// chart.series 是数组。
func (t *Theme) Palette() map[string]any {
	p := map[string]any{
		"accent": t.Accent, "danger": t.Danger, "warning": t.Warning, "success": t.Success, "info": t.Info,
		"text": t.Text, "text_secondary": t.Text2, "text_tertiary": t.Text3,
		"border": t.Border, "border_strong": t.BorderStrong,
		"bg": t.Bg, "bg_alt": t.BgAlt, "bg_hover": t.BgHover, "selection": t.Selection,
		"grid_modified": t.GridModified, "grid_inserted": t.GridInserted, "grid_deleted": t.GridDeleted, "grid_null": t.GridNull,
		"prod_border": t.ProdBorder, "env_test": t.EnvTest, "env_dev": t.EnvDev,
		"health.up": t.HealthUp, "health.down": t.HealthDown, "health.partial": t.HealthPartial, "health.none": t.HealthNone,
		"success_soft": t.SuccessSoft, "danger_soft": t.DangerSoft, "warning_soft": t.WarningSoft,
		"chart.series":  append([]string(nil), t.Series...),
		"chart.monitor": append([]string(nil), t.Monitor...),
		"chart.axis":    t.Chart.AxisLine, "chart.grid": t.Chart.SplitLine, "chart.label": t.Chart.AxisLabel,
		"chart.tooltip_bg": t.Chart.TipBg, "chart.tooltip_text": t.Chart.TipText,
		"chart.pointer": t.Chart.Pointer, "chart.pointer_shadow": t.Chart.Shadow,
	}
	for k, v := range t.Syntax {
		p["syntax."+k] = v
	}
	return p
}

// Font 返回某字号的普通字体。
func Font(size float64) scene.Font { return scene.Font{Size: size} }

// Bold 返回某字号的粗体。
func Bold(size float64) scene.Font { return scene.Font{Size: size, Bold: true} }

// Mono 返回某字号的等宽字体。
func Mono(size float64) scene.Font { return scene.Font{Size: size, Mono: true} }
