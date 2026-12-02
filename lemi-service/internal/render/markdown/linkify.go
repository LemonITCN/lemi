package markdown

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// GFM 的自动链接要求网址前面是行首、空白或 * _ ~ (，中文里常见的「访问：https://…」「、www.…」不会被识别；
// 网页版用的 linkify-it 会识别。这里在 goldmark 的结果上补一遍：在普通文字（不在链接与行内代码里）中找
// http(s):// 与 www. 开头的网址、电子邮件地址，网址遇到中日韩文字或全角标点即结束，结尾的标点按 GFM 规则去掉。
var (
	urlRe   = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s<>\x{2E80}-\x{9FFF}\x{AC00}-\x{D7AF}\x{F900}-\x{FAFF}\x{FE10}-\x{FE6F}\x{FF00}-\x{FFEF}\x{2014}\x{2018}\x{2019}\x{201C}\x{201D}\x{2026}]+`)
	emailRe = regexp.MustCompile(`[A-Za-z0-9._+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
)

func linkify(in []Inline) []Inline {
	var out []Inline
	for _, x := range in {
		switch x.T {
		case "text":
			out = append(out, linkifyText(x.S)...)
		case "b", "i", "del":
			x.Inl = linkify(x.Inl)
			out = append(out, x)
		default:
			out = append(out, x)
		}
	}
	return merge(out)
}

type span struct {
	start, end int
	href       string
}

func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// isWideOrCJKPunct 判断是否是中日韩文字或全角标点（网址在这里结束）。
func isWideOrCJKPunct(r rune) bool {
	return r >= 0x2E80 && r <= 0x9FFF || r >= 0xAC00 && r <= 0xD7AF || r >= 0xF900 && r <= 0xFAFF ||
		r >= 0xFE10 && r <= 0xFE6F || r >= 0xFF00 && r <= 0xFFEF || r == 0x2014 || r == 0x2018 || r == 0x2019 ||
		r == 0x201C || r == 0x201D || r == 0x2026
}

// trimURL 去掉网址结尾不属于网址的部分。
func trimURL(u string) string {
	for i, r := range u {
		if isWideOrCJKPunct(r) {
			u = u[:i]
			break
		}
	}
	for len(u) > 0 {
		last := u[len(u)-1]
		switch {
		case strings.IndexByte("?!.,:*_~'\";", last) >= 0:
			u = u[:len(u)-1]
			continue
		case last == ')' && strings.Count(u, "(") < strings.Count(u, ")"):
			u = u[:len(u)-1]
			continue
		}
		break
	}
	return u
}

func linkifyText(s string) []Inline {
	if !strings.ContainsAny(s, ":.@") {
		return []Inline{{T: "text", S: s}}
	}
	var spans []span
	for _, m := range urlRe.FindAllStringIndex(s, -1) {
		if m[0] > 0 && (isASCIIAlnum(s[m[0]-1]) || s[m[0]-1] == '@' || s[m[0]-1] == '/') {
			continue
		}
		u := trimURL(s[m[0]:m[1]])
		low := strings.ToLower(u)
		var href string
		switch {
		case strings.HasPrefix(low, "www."):
			if len(u) <= 4 {
				continue
			}
			href = "http://" + u
		default:
			if i := strings.Index(u, "://"); i < 0 || len(u) <= i+3 {
				continue
			}
			href = u
		}
		spans = append(spans, span{m[0], m[0] + len(u), href})
	}
	for _, m := range emailRe.FindAllStringIndex(s, -1) {
		if m[0] > 0 && (isASCIIAlnum(s[m[0]-1]) || strings.IndexByte("._+-/:", s[m[0]-1]) >= 0) {
			continue
		}
		e := strings.TrimRight(s[m[0]:m[1]], ".")
		if strings.HasSuffix(e, "-") || strings.HasSuffix(e, "_") || !strings.Contains(e[strings.IndexByte(e, '@'):], ".") {
			continue
		}
		overlap := false
		for _, sp := range spans {
			if m[0] < sp.end && m[0]+len(e) > sp.start {
				overlap = true
				break
			}
		}
		if !overlap {
			spans = append(spans, span{m[0], m[0] + len(e), "mailto:" + e})
		}
	}
	if len(spans) == 0 {
		return []Inline{{T: "text", S: s}}
	}
	// 按位置排序（数量很少，插入排序）
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].start < spans[j-1].start; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	var out []Inline
	pos := 0
	for _, sp := range spans {
		if sp.start < pos || !utf8.ValidString(s[sp.start:sp.end]) {
			continue
		}
		if sp.start > pos {
			out = append(out, Inline{T: "text", S: s[pos:sp.start]})
		}
		out = append(out, Inline{T: "a", Href: sp.href, Inl: []Inline{{T: "text", S: s[sp.start:sp.end]}}})
		pos = sp.end
	}
	if pos < len(s) {
		out = append(out, Inline{T: "text", S: s[pos:]})
	}
	return out
}
