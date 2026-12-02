// Package mermaid 解析并排版 Mermaid 图（docs/desktop.md §8.6），输出绘制指令：
// flowchart/graph、sequenceDiagram、erDiagram、classDiagram、stateDiagram(-v2)、pie、gantt。
// 流程图、类图、状态图、ER 图用 layout 包的分层布局，连线是过节点边框的平滑曲线；时序图、饼图、甘特图各自排版。
// 配色接近 Mermaid default 主题（深色用 dark 的对应值），文字按界面度量测量。
//
// 语法错误时在图里画出行号与说明，同时返回 *Error；不认识的图类型（mindmap、timeline、gitGraph 等）也当作错误。
package mermaid

import (
	"fmt"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/scene"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// Error 是语法错误。Line 从 1 开始（按传入代码的行号）。
type Error struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("第 %d 行：%s", e.Line, e.Message) }

// srcLine 是去掉注释与空行后的一行代码（已去掉首尾空白）。
type srcLine struct {
	no int
	s  string
}

// margin 是图四周的留白。
const margin = 8

type ctx struct {
	th    *theme.Theme
	maxW  float64 // 调用方给的最大宽度（0 = 不限）
	title string  // front matter 里的标题
	kind  string  // 图类型
}

// Render 解析并排版 Mermaid 代码。场景背景为空（透明）；W/H 为自然大小，界面放不下时自己整体缩放。
// maxWidth > 0 时甘特图的宽度取它（缺省 800），长文字按它折行。语法错误时 scene 里画出错误信息，同时返回 *Error。
func Render(code string, th *theme.Theme, maxWidth float64) (*scene.Scene, *Error) {
	if th == nil {
		th = theme.Get("light", nil)
	}
	lines, title, raw := prepare(code)
	c := &ctx{th: th, maxW: maxWidth, title: title}
	if len(lines) == 0 {
		e := &Error{Line: 1, Message: "图的代码为空"}
		return errorScene(c, e, raw, false), e
	}
	head := lines[0]
	kw := firstWord(head.s)
	c.kind = strings.ToLower(kw)
	var sc *scene.Scene
	var err *Error
	switch c.kind {
	case "graph", "flowchart", "flowchart-elk", "flowchart-v2":
		sc, err = renderFlowchart(c, lines)
	case "sequencediagram":
		sc, err = renderSequence(c, lines)
	case "erdiagram":
		sc, err = renderER(c, lines)
	case "classdiagram", "classdiagram-v2":
		sc, err = renderClass(c, lines)
	case "statediagram", "statediagram-v2":
		sc, err = renderState(c, lines)
	case "pie":
		sc, err = renderPie(c, lines)
	case "gantt":
		sc, err = renderGantt(c, lines)
	default:
		e := &Error{Line: head.no, Message: "不支持的图类型：" + kw}
		return errorScene(c, e, raw, true), e
	}
	if err != nil {
		return errorScene(c, err, raw, false), err
	}
	return sc, nil
}

// SVG 导出单张图（报告内嵌用）：背景用 th.Bg，idPrefix 传给 scene.SVGOptions。语法错误时导出错误图。
func SVG(code string, th *theme.Theme, idPrefix string) string {
	if th == nil {
		th = theme.Get("light", nil)
	}
	sc, _ := Render(code, th, 0)
	sc.Bg = th.Bg
	return scene.SVG(sc, th.M, scene.SVGOptions{IDPrefix: idPrefix})
}

// prepare 去掉代码围栏、front matter（取出 title）、注释、指令与空行，保留原行号。
func prepare(code string) ([]srcLine, string, []string) {
	code = strings.ReplaceAll(code, "\r\n", "\n")
	code = strings.ReplaceAll(code, "\r", "\n")
	raw := strings.Split(code, "\n")
	var out []srcLine
	title := ""
	start := 0
	// 首个非空行是 ```mermaid 时跳过围栏
	for start < len(raw) && strings.TrimSpace(raw[start]) == "" {
		start++
	}
	end := len(raw)
	if start < len(raw) && strings.HasPrefix(strings.TrimSpace(raw[start]), "```") {
		start++
		for k := end - 1; k >= start; k-- {
			t := strings.TrimSpace(raw[k])
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "```") {
				end = k
			}
			break
		}
	}
	// front matter
	for start < end && strings.TrimSpace(raw[start]) == "" {
		start++
	}
	if start < end && strings.TrimSpace(raw[start]) == "---" {
		for k := start + 1; k < end; k++ {
			t := strings.TrimSpace(raw[k])
			if t == "---" {
				start = k + 1
				break
			}
			if strings.HasPrefix(t, "title:") {
				title = unquote(strings.TrimSpace(strings.TrimPrefix(t, "title:")))
			}
		}
	}
	for k := start; k < end; k++ {
		t := strings.TrimSpace(raw[k])
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		// 行尾的 %% 注释（不在引号里）
		if i := commentIndex(t); i >= 0 {
			t = strings.TrimSpace(t[:i])
			if t == "" {
				continue
			}
		}
		out = append(out, srcLine{no: k + 1, s: t})
	}
	return out, title, raw
}

func commentIndex(s string) int {
	inQ := false
	for i := 0; i+1 < len(s); i++ {
		switch {
		case s[i] == '"':
			inQ = !inQ
		case !inQ && s[i] == '%' && s[i+1] == '%':
			return i
		}
	}
	return -1
}

func firstWord(s string) string {
	for i, r := range s {
		if r == ' ' || r == '\t' || r == ':' || r == ';' || r == '{' {
			return s[:i]
		}
	}
	return s
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// errorScene 画出错误信息：标题、行号与说明、出错的那一行代码。
func errorScene(c *ctx, e *Error, raw []string, unsupported bool) *scene.Scene {
	th := c.th
	m := th.M
	head := "Mermaid 语法错误"
	if unsupported {
		head = "无法绘制"
	}
	msg := fmt.Sprintf("第 %d 行：%s", e.Line, e.Message)
	if unsupported {
		msg = e.Message
	}
	src := ""
	if e.Line >= 1 && e.Line <= len(raw) {
		src = strings.TrimSpace(raw[e.Line-1])
		if r := []rune(src); len(r) > 80 {
			src = string(r[:79]) + "…"
		}
	}
	fh := scene.Font{Size: 14, Bold: true}
	fm := scene.Font{Size: 13}
	fc := scene.Font{Size: 12, Mono: true}
	w := max(m.Width(head, fh)+24, m.Width(msg, fm), m.Width(src, fc)) + 32
	w = max(w, 260)
	h := 16 + m.LineH(14) + 6 + m.LineH(13)
	if src != "" {
		h += 8 + m.LineH(12) + 8
	}
	h += 14
	sc := scene.New(w+2*margin, h+2*margin, "")
	x, y := float64(margin), float64(margin)
	sc.Add(&scene.Rect{X: x, Y: y, W: w, H: h, R: 6, Fill: th.Diagram.ErrorBg, Stroke: th.Diagram.Error, SW: 1})
	// 警告图标：圆里一个感叹号
	cy := y + 16 + m.LineH(14)/2
	sc.Add(&scene.Circle{CX: x + 22, CY: cy, R: 8, Fill: th.Diagram.Error})
	sc.Add(&scene.Line{X1: x + 22, Y1: cy - 4, X2: x + 22, Y2: cy + 1, Stroke: th.Bg, SW: 1.8, Cap: "round"})
	sc.Add(&scene.Circle{CX: x + 22, CY: cy + 4.2, R: 1.1, Fill: th.Bg})
	sc.Add(&scene.Text{X: x + 36, Y: cy, S: head, Size: 14, Weight: 700, Color: th.Diagram.Error, Baseline: "middle"})
	yy := y + 16 + m.LineH(14) + 6
	sc.Add(&scene.Text{X: x + 16, Y: yy, S: msg, Size: 13, Color: th.Text, Baseline: "top"})
	yy += m.LineH(13)
	if src != "" {
		yy += 8
		sc.Add(&scene.Rect{X: x + 12, Y: yy - 3, W: w - 24, H: m.LineH(12) + 6, R: 3, Fill: scene.Alpha(th.Bg, 0.7)})
		sc.Add(&scene.Text{X: x + 16, Y: yy, S: src, Size: 12, Font: "mono", Color: th.Text2, Baseline: "top"})
	}
	return sc
}
