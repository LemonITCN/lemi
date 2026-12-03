package elasticsearch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// Dev Tools 写法（docs/drivers/elasticsearch.md §5）：一行「方法 路径」开始一条请求，之后直到下一个方法行的内容是请求体；
// # 与 // 开头的整行是注释；请求体里可以有 Kibana 的三引号字符串与 // 、/* */ 注释。

var methods = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "HEAD": true, "PATCH": true}

// leadMethod 一行（去掉行首空白后）是不是方法行：方法名（不区分大小写）后面是空白或行尾。
func leadMethod(t string) bool {
	end := 0
	for end < len(t) && ((t[end] >= 'a' && t[end] <= 'z') || (t[end] >= 'A' && t[end] <= 'Z')) {
		end++
	}
	if end == 0 || !methods[strings.ToUpper(t[:end])] {
		return false
	}
	return end == len(t) || t[end] == ' ' || t[end] == '\t'
}

func isCommentLine(t string) bool { return strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") }

// Split 把控制台文本切成一条条请求（sqlsplit.LangSplitter，规则与网页版 src/drivers/elasticsearch 一致）。
func Split(text string) []sqlsplit.Statement {
	var out []sqlsplit.Statement
	type cur struct{ start, end, line int }
	var c *cur
	inTriple := false
	pos, lineNo := 0, 1
	for pos <= len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		lineEnd := len(text)
		if nl >= 0 {
			lineEnd = pos + nl
		}
		content := text[pos:lineEnd]
		content = strings.TrimSuffix(content, "\r")
		lead := len(content) - len(strings.TrimLeft(content, " \t"))
		trimmed := strings.TrimRight(content, " \t")
		t := strings.TrimSpace(content)
		belongs := false
		switch {
		case inTriple:
			if c == nil {
				c = &cur{start: pos + lead, end: pos + len(trimmed), line: lineNo}
			} else if t != "" {
				c.end = pos + len(trimmed)
			}
			belongs = true
		case t == "" || isCommentLine(t):
		case leadMethod(t):
			if c != nil {
				out = append(out, stmtOf(text, c.start, c.end, c.line))
			}
			c = &cur{start: pos + lead, end: pos + len(trimmed), line: lineNo}
			belongs = true
		default:
			if c == nil {
				c = &cur{start: pos + lead, end: pos + len(trimmed), line: lineNo}
			} else {
				c.end = pos + len(trimmed)
			}
			belongs = true
		}
		if belongs && strings.Count(content, `"""`)%2 == 1 {
			inTriple = !inTriple
		}
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
		lineNo++
	}
	if c != nil {
		out = append(out, stmtOf(text, c.start, c.end, c.line))
	}
	return out
}

func stmtOf(text string, start, end, line int) sqlsplit.Statement {
	return sqlsplit.Statement{Text: text[start:end], StartLine: line, StartOffset: int64(start), EndOffset: int64(end), Terminated: true}
}

// Request 是解析后的一条请求。
type Request struct {
	Method string
	// Path 路径分段（已解码）。
	Path []string
	// Query 查询参数（已解码，保持顺序）。
	Query []QueryParam
	// Body 发送的请求体：普通接口为紧凑的 JSON，NDJSON 接口为每行一个 JSON 并以换行结尾；nil 表示没有。
	Body []byte
	// Bodies 请求体里的各个 JSON 值（分类、表引用用）。
	Bodies []json.RawMessage
	NDJSON bool
}

// QueryParam 是一个查询参数。
type QueryParam struct{ Key, Value string }

// Param 取查询参数（最后一个同名的）。
func (r *Request) Param(k string) (string, bool) {
	v, ok := "", false
	for _, p := range r.Query {
		if p.Key == k {
			v, ok = p.Value, true
		}
	}
	return v, ok
}

// SetParam 设置查询参数（覆盖同名的）。
func (r *Request) SetParam(k, v string) {
	for i := range r.Query {
		if r.Query[i].Key == k {
			r.Query[i].Value = v
			return
		}
	}
	r.Query = append(r.Query, QueryParam{k, v})
}

// Values 查询参数转成 url.Values。
func (r *Request) Values() url.Values {
	q := url.Values{}
	for _, p := range r.Query {
		q.Add(p.Key, p.Value)
	}
	return q
}

// Text 规范化后的请求行（审计、预览用）。
func (r *Request) Text() string {
	var b strings.Builder
	b.WriteString(r.Method)
	b.WriteByte(' ')
	b.WriteString(PathText(r.Path, r.Values()))
	return b.String()
}

// PathText 把路径分段与查询参数写成 Dev Tools 的路径（每段编码）。
func PathText(path []string, q url.Values) string {
	parts := make([]string, len(path))
	for i, s := range path {
		parts[i] = escapeSegment(s)
	}
	s := strings.Join(parts, "/")
	if len(q) > 0 {
		s += "?" + q.Encode()
	}
	return s
}

// ParseRequest 解析一条请求：请求行（方法与相对路径，路径安全检查见 checkPath）与请求体（去注释、三引号转字符串、校验 JSON）。
func ParseRequest(stmt string) (*Request, error) {
	stmt = strings.TrimLeft(stmt, " \t\r\n")
	first, rest, _ := strings.Cut(stmt, "\n")
	first = strings.TrimSpace(strings.TrimSuffix(first, "\r"))
	fields := strings.Fields(first)
	if len(fields) == 0 || !leadMethod(first) {
		return nil, errors.New("第一行必须是「方法 路径」，例如 GET _search")
	}
	r := &Request{Method: strings.ToUpper(fields[0])}
	path := "/"
	if len(fields) > 1 {
		// 方法后面的第一段一定是路径（以 // 开头的也是路径，会在 parsePath 里按协议相对地址拒绝）
		path = fields[1]
	}
	if len(fields) > 2 && !isCommentLine(fields[2]) {
		return nil, errors.New("请求行只能包含方法与路径（路径里的空格请写成 %20）")
	}
	segs, query, err := parsePath(path)
	if err != nil {
		return nil, err
	}
	r.Path, r.Query = segs, query
	r.NDJSON = isNDJSON(segs)
	body, err := cleanBody(rest)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(body) == "" {
		return r, nil
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var buf bytes.Buffer
	for {
		var v json.RawMessage
		err := dec.Decode(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("请求体不是合法的 JSON：%v", err)
		}
		cv, err := esapi.Compact(v)
		if err != nil {
			return nil, fmt.Errorf("请求体不是合法的 JSON：%v", err)
		}
		r.Bodies = append(r.Bodies, cv)
	}
	if len(r.Bodies) > 1 && !r.NDJSON {
		return nil, errors.New("请求体只能有一个 JSON（_bulk、_msearch 等 NDJSON 接口除外）")
	}
	for _, v := range r.Bodies {
		buf.Write(v)
		if r.NDJSON {
			buf.WriteByte('\n')
		}
	}
	r.Body = buf.Bytes()
	return r, nil
}

// isNDJSON 接口的请求体是不是每行一个 JSON。
func isNDJSON(segs []string) bool {
	n := len(segs)
	if n == 0 {
		return false
	}
	last := segs[n-1]
	switch last {
	case "_bulk", "_msearch":
		return true
	case "template":
		return n >= 2 && segs[n-2] == "_msearch"
	}
	return false
}

// parsePath 检查并解析请求路径（docs/drivers/elasticsearch.md §5.3）：只能是相对路径；拒绝绝对 URL、//、反斜杠、#、
// 控制字符与空白、解码后为 . 或 .. 的段。返回解码后的分段与查询参数。
func parsePath(p string) ([]string, []QueryParam, error) {
	if strings.Contains(p, "://") || strings.HasPrefix(p, "//") {
		return nil, nil, errors.New("路径只能是相对路径（例如 /index/_search），不能写完整地址")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '\\' || r == '#' || r == ' ' || r == '\t' {
			return nil, nil, errors.New("路径里有不允许的字符（反斜杠、#、空白或控制字符）")
		}
	}
	if !utf8.ValidString(p) {
		return nil, nil, errors.New("路径不是合法的 UTF-8")
	}
	rawPath, rawQuery, _ := strings.Cut(p, "?")
	var segs []string
	for _, s := range strings.Split(strings.TrimPrefix(rawPath, "/"), "/") {
		if s == "" {
			continue
		}
		d, err := url.PathUnescape(s)
		if err != nil {
			return nil, nil, fmt.Errorf("路径「%s」的百分号编码不正确", s)
		}
		if d == "." || d == ".." {
			return nil, nil, errors.New("路径不能包含 . 或 .. 段")
		}
		for _, r := range d {
			if r < 0x20 || r == 0x7f {
				return nil, nil, errors.New("路径里有控制字符")
			}
		}
		if strings.Contains(d, "/..") || strings.Contains(d, "../") || strings.Contains(d, "\\") {
			return nil, nil, errors.New("路径不能包含 . 或 .. 段")
		}
		segs = append(segs, d)
	}
	var q []QueryParam
	if rawQuery != "" {
		for _, kv := range strings.Split(rawQuery, "&") {
			if kv == "" {
				continue
			}
			k, v, _ := strings.Cut(kv, "=")
			dk, err1 := url.QueryUnescape(k)
			dv, err2 := url.QueryUnescape(v)
			if err1 != nil || err2 != nil {
				return nil, nil, fmt.Errorf("查询参数「%s」的编码不正确", kv)
			}
			if dk == "" {
				return nil, nil, errors.New("查询参数缺少名称")
			}
			q = append(q, QueryParam{dk, dv})
		}
	}
	return segs, q, nil
}

// cleanBody 处理请求体：去掉字符串外面的 # 、// 行尾注释与 /* */ 块注释，把三引号字符串转成 JSON 字符串。
func cleanBody(s string) (string, error) {
	var b strings.Builder
	i, n := 0, len(s)
	for i < n {
		c := s[i]
		switch {
		case strings.HasPrefix(s[i:], `"""`):
			end := strings.Index(s[i+3:], `"""`)
			if end < 0 {
				return "", errors.New("三引号字符串没有闭合")
			}
			content := s[i+3 : i+3+end]
			enc, _ := esapi.Marshal(content)
			b.Write(enc)
			i += 3 + end + 3
		case c == '"':
			j := i + 1
			for j < n {
				if s[j] == '\\' {
					j += 2
					continue
				}
				if s[j] == '"' {
					j++
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			b.WriteString(s[i:j])
			i = j
		case c == '#' || strings.HasPrefix(s[i:], "//"):
			for i < n && s[i] != '\n' {
				i++
			}
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}
