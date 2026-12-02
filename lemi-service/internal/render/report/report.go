// Package report 生成报告的单文件 HTML（render.report_html，docs/desktop.md §8.10）。规则与网页版
// lemi-console/src/modules/reports/export.ts 一致：正文是 Markdown，引用块按报告快照渲染（图表与图为内嵌 SVG、结果表为 HTML 表格），
// 引用不到的显示「图表缺失」等提示；不带任何脚本，打开即看，打印即 PDF。
package report

import (
	"encoding/json"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/chart"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/grid"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/markdown"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/mermaid"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

// 图表在报告里的尺寸（与网页版导出相同）。
const (
	ChartW = 760
	ChartH = 380
)

// Report 是报告对象（GET /reports/{id} 的 report，或公开链接接口的 report）。
type Report struct {
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Snapshot  Snapshot `json:"snapshot"`
	UpdatedAt int64    `json:"updated_at"`
}

// Snapshot 是引用块的数据快照（spec §24.9）。
type Snapshot struct {
	Charts   map[string]json.RawMessage `json:"charts"`
	Tables   map[string]TableSnap       `json:"tables"`
	Diagrams map[string]DiagramView     `json:"diagrams"`
}

// TableSnap 是结果表快照。
type TableSnap struct {
	Title     string        `json:"title"`
	SQL       string        `json:"sql"`
	Columns   []grid.Column `json:"columns"`
	Rows      [][]any       `json:"rows"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated"`
}

// DiagramView 是图（Mermaid）的快照。
type DiagramView struct {
	Title string `json:"title"`
	Code  string `json:"code"`
}

type chartTitle struct {
	Title string `json:"title"`
}

var texts = map[string]map[string]string{
	"zh-CN": {"missingChart": "图表缺失", "missingTable": "表格缺失", "missingDiagram": "图缺失", "firstRows": "只列出前 {n} 行"},
	"en":    {"missingChart": "Chart missing", "missingTable": "Table missing", "missingDiagram": "Diagram missing", "firstRows": "Showing the first {n} rows"},
}

// Decode 解析报告：接受 report 对象本身，也接受 {"report": {...}} 外层。
func Decode(raw json.RawMessage) (*Report, error) {
	var wrap struct {
		Report json.RawMessage `json:"report"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && len(wrap.Report) > 0 && string(wrap.Report) != "null" {
		raw = wrap.Report
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	var r Report
	if err := d.Decode(&r); err != nil {
		return nil, fmt.Errorf("报告格式不对：%w", err)
	}
	return &r, nil
}

// HTML 生成单文件 HTML。lang 为界面语言（zh-CN / en，决定缺失提示等少量文字与 html lang），loc 为显示更新时间用的时区（nil 为本地）。
func HTML(r *Report, th *theme.Theme, lang string, loc *time.Location) string {
	if lang != "en" {
		lang = "zh-CN"
	}
	tx := texts[lang]
	if loc == nil {
		loc = time.Local
	}
	var out []string
	fig := 0
	prefix := func() string {
		fig++
		return "f" + strconv.Itoa(fig) + "_"
	}
	for _, b := range markdown.Parse(r.Body, nil) {
		switch {
		case b.T == "mermaid":
			out = append(out, `<div class="fig">`+mermaid.SVG(b.Code, th, prefix())+`</div>`)
		case b.T == "lemi" && b.Kind == "chart":
			raw, ok := r.Snapshot.Charts[b.ID]
			if !ok {
				out = append(out, `<p class="missing">`+esc(tx["missingChart"])+`</p>`)
				continue
			}
			var ct chartTitle
			_ = json.Unmarshal(raw, &ct)
			svg, err := chart.SVG(raw, ChartW, ChartH, th, prefix())
			if err != nil {
				out = append(out, `<p class="missing">`+esc(tx["missingChart"])+`</p>`)
				continue
			}
			out = append(out, `<div class="fig">`+svg+`<div class="cap">`+esc(first(b.Caption, ct.Title))+`</div></div>`)
		case b.T == "lemi" && b.Kind == "diagram":
			v, ok := r.Snapshot.Diagrams[b.ID]
			if !ok {
				out = append(out, `<p class="missing">`+esc(tx["missingDiagram"])+`</p>`)
				continue
			}
			out = append(out, `<div class="fig">`+mermaid.SVG(v.Code, th, prefix())+`<div class="cap">`+esc(first(b.Caption, v.Title))+`</div></div>`)
		case b.T == "lemi":
			v, ok := r.Snapshot.Tables[b.ID]
			if !ok {
				out = append(out, `<p class="missing">`+esc(tx["missingTable"])+`</p>`)
				continue
			}
			h := ""
			if b.Caption != "" {
				h = `<p class="cap">` + esc(b.Caption) + `</p>`
			}
			out = append(out, h+tableHTML(v, tx))
		default:
			out = append(out, blockHTML(b))
		}
	}
	date := ""
	if r.UpdatedAt > 0 {
		ms := r.UpdatedAt
		if ms < 1e12 { // 秒
			ms *= 1000
		}
		date = time.UnixMilli(ms).In(loc).Format("2006-01-02 15:04:05")
	}
	return `<!doctype html><html lang="` + lang + `"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` +
		esc(r.Title) + `</title><style>` + css(th) + `</style></head><body><main><h1>` + esc(r.Title) + `</h1><div class="meta">` + esc(date) + `</div>` +
		strings.Join(out, "\n") + `</main></body></html>`
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func esc(s string) string { return html.EscapeString(s) }

// css 与网页版导出的样式一致；深色主题换成对应的深色值。
func css(th *theme.Theme) string {
	bg, text, text2, text3 := "#fff", "#2b2b2a", "#64635f", "#9a9994"
	soft, border, border2, link, codeBg, codeText, danger := "#f8f8f7", "rgba(55,53,47,.1)", "rgba(55,53,47,.14)", "#2e6bd9", "rgba(135,131,120,.14)", "#c4554d", "#d44c47"
	quote := "rgba(55,53,47,.18)"
	if th.Dark {
		bg, text, text2, text3 = th.Bg, th.Text, th.Text2, th.Text3
		soft, border, border2, link, codeBg, codeText, danger = th.BgAlt, "rgba(255,255,255,.09)", "rgba(255,255,255,.14)", "#6b9be8", "rgba(135,131,120,.2)", "#e8837b", th.Danger
		quote = "rgba(255,255,255,.16)"
	}
	return `*{box-sizing:border-box}body{margin:0;background:` + bg + `;color:` + text + `;font:15px/1.7 -apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}` +
		`main{max-width:860px;margin:0 auto;padding:48px 32px 64px}h1{font-size:28px;line-height:1.3;margin:0 0 6px}.meta{color:` + text3 + `;font-size:13px;margin-bottom:28px}` +
		`h2{font-size:21px;margin:1.6em 0 .6em}h3{font-size:17px;margin:1.3em 0 .5em}p{margin:0 0 .8em}ul,ol{padding-left:1.4em}a{color:` + link + `}` +
		`code{font-family:"SF Mono",Menlo,Consolas,monospace;font-size:.88em;background:` + codeBg + `;color:` + codeText + `;padding:1px 4px;border-radius:3px}` +
		`pre{background:` + soft + `;border:1px solid ` + border + `;border-radius:6px;padding:10px 12px;overflow:auto}pre code{background:none;color:inherit;padding:0}` +
		`blockquote{margin:0 0 .8em;padding:2px 14px;border-left:3px solid ` + quote + `;color:` + text2 + `}` +
		`table{border-collapse:collapse;font-size:12.5px;width:100%}th,td{border:1px solid ` + border2 + `;padding:5px 8px;text-align:left;vertical-align:top}th{background:` + soft + `;font-weight:600}` +
		`.tbl{overflow:auto;margin:12px 0}.fig{margin:16px 0;text-align:center}.fig svg{max-width:100%;height:auto}.cap{color:` + text2 + `;font-size:13px;margin-top:4px}.note{color:` + text3 + `;font-size:12px}` +
		`.missing{color:` + danger + `;font-size:13px;border:1px dashed ` + danger + `;padding:8px 12px;border-radius:6px}.task{display:inline-block;width:1.2em}` +
		`hr{border:0;border-top:1px solid ` + border + `;margin:1em 0}` +
		`@media print{main{padding:0;max-width:none}.fig,.tbl,table{break-inside:avoid}a{color:inherit}}`
}

// cellText 与网页版 components/rich/markdown.ts 的 cellText 一致；扩展编码（$json、$ext、$none）按表格的显示文本。
func cellText(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return x
	case json.Number:
		return x.String()
	case map[string]any:
		if t, ok := x["$trunc"].(string); ok {
			return t + "…"
		}
		if _, ok := x["$bin"]; ok {
			return "0x(" + str(x["len"]) + " B)"
		}
		if _, ok := x["$json"]; ok {
			return grid.DisplayText(x)
		}
		if _, ok := x["$ext"]; ok {
			return grid.DisplayText(x)
		}
		if _, ok := x["$none"]; ok {
			return ""
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func str(v any) string {
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	}
	return fmt.Sprint(v)
}

func tableHTML(t TableSnap, tx map[string]string) string {
	var b strings.Builder
	b.WriteString(`<div class="tbl"><table><thead><tr>`)
	for _, c := range t.Columns {
		b.WriteString("<th>" + esc(c.Name) + "</th>")
	}
	b.WriteString("</tr></thead><tbody>")
	for _, r := range t.Rows {
		b.WriteString("<tr>")
		for _, v := range r {
			b.WriteString("<td>" + esc(cellText(v)) + "</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</tbody></table></div>")
	if t.Truncated {
		b.WriteString(`<p class="note">` + esc(strings.ReplaceAll(tx["firstRows"], "{n}", strconv.Itoa(len(t.Rows)))) + `</p>`)
	}
	return b.String()
}

// ---------- Markdown 块 → HTML（与 markdown-it 的输出结构一致） ----------

func blockHTML(b markdown.Block) string {
	var s strings.Builder
	writeBlock(&s, b, false)
	return s.String()
}

func writeBlocks(s *strings.Builder, bs []markdown.Block, tight bool) {
	for i, b := range bs {
		if i > 0 {
			s.WriteByte('\n')
		}
		writeBlock(s, b, tight)
	}
}

func writeBlock(s *strings.Builder, b markdown.Block, tight bool) {
	switch b.T {
	case "h":
		lv := min(max(b.Level, 1), 6)
		s.WriteString("<h" + strconv.Itoa(lv) + ">")
		writeInlines(s, b.Inl)
		s.WriteString("</h" + strconv.Itoa(lv) + ">")
	case "p":
		if tight {
			writeInlines(s, b.Inl)
			return
		}
		s.WriteString("<p>")
		writeInlines(s, b.Inl)
		s.WriteString("</p>")
	case "code":
		s.WriteString("<pre><code")
		if b.Lang != "" {
			s.WriteString(` class="language-` + esc(b.Lang) + `"`)
		}
		s.WriteString(">" + esc(b.Text) + "\n</code></pre>")
	case "mermaid":
		s.WriteString(`<pre><code class="language-mermaid">` + esc(b.Code) + "\n</code></pre>")
	case "ul", "ol":
		tag := b.T
		if tag == "ol" && b.Start != 0 && b.Start != 1 {
			s.WriteString(`<ol start="` + strconv.Itoa(b.Start) + `">`)
		} else {
			s.WriteString("<" + tag + ">")
		}
		for _, it := range b.Items {
			s.WriteString("<li>")
			if it.Checked != nil {
				if *it.Checked {
					s.WriteString(`<span class="task">☑</span>`)
				} else {
					s.WriteString(`<span class="task">☐</span>`)
				}
			}
			// 只有一段文字的项按紧凑列表输出（不包 <p>）
			itTight := len(it.Blocks) == 1 && it.Blocks[0].T == "p" || len(it.Blocks) > 1 && it.Blocks[0].T == "p" && it.Blocks[1].T != "p"
			if itTight && len(it.Blocks) > 0 {
				writeBlock(s, it.Blocks[0], true)
				if len(it.Blocks) > 1 {
					s.WriteByte('\n')
					writeBlocks(s, it.Blocks[1:], false)
				}
			} else {
				writeBlocks(s, it.Blocks, false)
			}
			s.WriteString("</li>")
		}
		s.WriteString("</" + tag + ">")
	case "quote":
		s.WriteString("<blockquote>")
		writeBlocks(s, b.Blocks, false)
		s.WriteString("</blockquote>")
	case "table":
		align := func(i int) string {
			if i < len(b.Align) {
				switch b.Align[i] {
				case "c":
					return ` style="text-align:center"`
				case "r":
					return ` style="text-align:right"`
				}
			}
			return ""
		}
		s.WriteString("<table><thead><tr>")
		for i, c := range b.Head {
			s.WriteString("<th" + align(i) + ">")
			writeInlines(s, c)
			s.WriteString("</th>")
		}
		s.WriteString("</tr></thead><tbody>")
		for _, r := range b.Rows {
			s.WriteString("<tr>")
			for i, c := range r {
				s.WriteString("<td" + align(i) + ">")
				writeInlines(s, c)
				s.WriteString("</td>")
			}
			s.WriteString("</tr>")
		}
		s.WriteString("</tbody></table>")
	case "hr":
		s.WriteString("<hr>")
	}
}

func writeInlines(s *strings.Builder, in []markdown.Inline) {
	for _, x := range in {
		switch x.T {
		case "text":
			s.WriteString(esc(x.S))
		case "code":
			s.WriteString("<code>" + esc(x.S) + "</code>")
		case "b":
			s.WriteString("<strong>")
			writeInlines(s, x.Inl)
			s.WriteString("</strong>")
		case "i":
			s.WriteString("<em>")
			writeInlines(s, x.Inl)
			s.WriteString("</em>")
		case "del":
			s.WriteString("<s>")
			writeInlines(s, x.Inl)
			s.WriteString("</s>")
		case "a":
			s.WriteString(`<a href="` + esc(x.Href) + `" target="_blank" rel="noopener noreferrer">`)
			writeInlines(s, x.Inl)
			s.WriteString("</a>")
		case "br":
			s.WriteString("<br>\n")
		}
	}
}
