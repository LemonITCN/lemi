package markdown

import (
	"regexp"
	"strings"
)

// segment 是按行切出的一段：普通 Markdown、lemi 引用块或 mermaid 图（与网页版 splitBlocks 一致）。
type segment struct {
	kind    string // md | lemi | mermaid
	text    string // md 的原文、mermaid 的代码
	ref     string // lemi：chart | table | diagram
	id      string
	caption string
}

var (
	lemiRe      = regexp.MustCompile("^```lemi-(chart|table|diagram)[ \\t]+([A-Za-z0-9]+)[ \\t]*(```)?[ \\t]*$")
	fenceOpenRe = regexp.MustCompile("^(```+|~~~+)\\s*([A-Za-z0-9_-]*)")
	// 流式输出时最后一行还在写：引用块开头的任何前缀先不显示，免得拿半截 ID 去取图表
	partialLemiRe = regexp.MustCompile("^`{1,3}(l(e(m(i(-[a-z]*([ \\t]+[A-Za-z0-9]*)?)?)?)?)?)?[ \\t]*$")
	fullIDRe      = regexp.MustCompile(`^(?i)[0-9a-z]{26}$`)
)

// splitBlocks 把正文切成 Markdown 段、引用块（```lemi-chart <id>``` 单行或多行带说明）与 mermaid 图。
// 规则逐条照搬网页版 lemi-console/src/components/rich/markdown.ts 的 splitBlocks。
func splitBlocks(src string) []segment {
	lines := strings.Split(src, "\n")
	var out []segment
	var buf []string
	flush := func() {
		if len(buf) > 0 && strings.TrimSpace(strings.Join(buf, "\n")) != "" {
			out = append(out, segment{kind: "md", text: strings.Join(buf, "\n")})
		}
		buf = nil
	}
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		last := i == len(lines)-1
		m := lemiRe.FindStringSubmatch(line)
		if last && partialLemiRe.MatchString(line) && !(m != nil && (m[3] != "" || fullIDRe.MatchString(m[2]))) {
			break
		}
		if m != nil {
			flush()
			caption := ""
			if m[3] == "" {
				var capLines []string
				j := i + 1
				for ; j < len(lines); j++ {
					if strings.TrimSpace(lines[j]) == "```" {
						break
					}
					capLines = append(capLines, lines[j])
				}
				caption = strings.TrimSpace(strings.Join(capLines, "\n"))
				i = j
			}
			out = append(out, segment{kind: "lemi", ref: m[1], id: strings.ToLower(m[2]), caption: caption})
			continue
		}
		if f := fenceOpenRe.FindStringSubmatch(line); f != nil {
			fence := f[1]
			lang := strings.ToLower(f[2])
			closing := strings.Repeat(fence[:1], len(fence))
			var body []string
			j := i + 1
			for ; j < len(lines); j++ {
				t := strings.TrimSpace(lines[j])
				if strings.HasPrefix(t, closing) && strings.Trim(t, "`~") == "" {
					break
				}
				body = append(body, lines[j])
			}
			if lang == "mermaid" {
				flush()
				out = append(out, segment{kind: "mermaid", text: strings.Join(body, "\n")})
				i = j
				continue
			}
			// 其他代码块原样留给 Markdown 解析
			buf = append(buf, line)
			buf = append(buf, body...)
			if j < len(lines) {
				buf = append(buf, lines[j])
			}
			i = j
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return out
}
