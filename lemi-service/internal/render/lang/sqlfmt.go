package lang

import (
	"strings"
)

// SQL 格式化（三种方言共用）：
//   - 按 internal/sqlsplit（PG 用本包的切分）逐条处理，多条语句之间空一行，语句间的注释、DELIMITER 指令原样保留；
//   - 认识的语句（SELECT / WITH / INSERT / REPLACE / UPDATE / DELETE / VALUES / EXPLAIN …、CREATE TABLE、CREATE VIEW、
//     ALTER TABLE）按子句排版：主要子句换行，选择列表、条件放不下时换行缩进，子查询、CASE 缩进，短的括号列表保持一行；
//   - 其他语句（存储过程、触发器、GRANT、SET 等）只改关键字大小写、压缩行内多余空白，保留原有换行与缩进；
//   - 排版结果重新做词法比对（除空白与关键字大小写外必须与原文逐个记号一致），不一致就退回只改大小写的方式，保证不改语义。

const fmtWidth = 80

// ftok 是格式化用的记号（不含空白与注释；注释挂在前后的记号上）。
type ftok struct {
	k     tkind
	txt   string
	up    string
	sp    bool // 原文里前面有空白或注释
	lead  []fcmt
	trail []fcmt
	cls   wclass
	rec   bool // 是否改大小写
	out   string
}

// fcmt 是注释。
type fcmt struct {
	txt  string
	line bool // 行注释（后面必须换行）
}

// buildFtoks 把语句范围内的记号整理成格式化记号：同一行跟在记号后面的注释挂为 trail，独占一行的挂到下一个记号的 lead。
func buildFtoks(src string, toks []stok) []*ftok {
	var out []*ftok
	var lead []fcmt
	sawNL, sp := false, false
	for _, t := range toks {
		s := src[t.s:t.e]
		switch t.k {
		case kWS:
			sp = true
			if strings.ContainsAny(s, "\n\r") {
				sawNL = true
			}
		case kLineComment, kBlockComment:
			c := fcmt{txt: strings.TrimRight(s, " \t\r\n"), line: t.k == kLineComment}
			if len(out) > 0 && !sawNL && len(lead) == 0 {
				last := out[len(out)-1]
				last.trail = append(last.trail, c)
			} else {
				lead = append(lead, c)
			}
			if c.line {
				sawNL = true
			}
			sp = true
		default:
			ft := &ftok{k: t.k, txt: s, sp: sp, lead: lead}
			if t.k == kWord {
				ft.up = strings.ToUpper(s)
			}
			out = append(out, ft)
			lead = nil
			sawNL, sp = false, false
		}
	}
	if len(lead) > 0 && len(out) > 0 {
		last := out[len(out)-1]
		last.trail = append(last.trail, lead...)
	}
	return out
}

// fnode 是括号树的节点：叶子是一个记号，组是 ( … ) 或 [ … ]。
type fnode struct {
	t     *ftok
	open  *ftok
	kids  []*fnode
	close *ftok
}

func (n *fnode) leaf() bool { return n.t != nil }

func (n *fnode) word(u string) bool { return n.t != nil && n.t.k == kWord && n.t.up == u }

func (n *fnode) punct(p string) bool { return n.t != nil && n.t.k == kPunct && n.t.txt == p }

func buildTree(ft []*ftok) []*fnode {
	root := &fnode{}
	stack := []*fnode{root}
	for _, t := range ft {
		top := stack[len(stack)-1]
		if t.k == kPunct && (t.txt == "(" || t.txt == "[") {
			g := &fnode{open: t}
			top.kids = append(top.kids, g)
			stack = append(stack, g)
			continue
		}
		if t.k == kPunct && (t.txt == ")" || t.txt == "]") && len(stack) > 1 {
			want := "("
			if t.txt == "]" {
				want = "["
			}
			if top.open.txt == want {
				top.close = t
				stack = stack[:len(stack)-1]
				continue
			}
		}
		top.kids = append(top.kids, &fnode{t: t})
	}
	return root.kids
}

// ---------- 语句与片段的整体组装 ----------

type sqlFmt struct {
	src string
	d   dialect
	o   FormatOptions
	ind int
}

type fblock struct {
	text   string
	attach bool // 紧贴下一块（中间不空行）
}

func formatSQL(src string, d dialect, o FormatOptions) string {
	toks := lexSQL(src, d)
	stmts := sqlStatements(src, d, toks)
	if d == dMySQL {
		// 以「DELIMITER 空格」开头却不是指令的语句（参数里有反斜杠等）：换行或加空格都可能让它变成指令，整段不动
		for _, st := range stmts {
			s := src[st.s:st.e]
			if len(s) > 9 && strings.EqualFold(s[:9], "delimiter") && (s[9] == ' ' || s[9] == '\t') {
				return src
			}
		}
	}
	f := &sqlFmt{src: src, d: d, o: o, ind: o.Indent}
	var blocks []fblock
	var pendingCmt []string
	ti := 0
	// gap 处理 [from, to) 之间的记号：分隔符、注释、DELIMITER 指令
	gap := func(to int, afterStmt bool) {
		sameLine := afterStmt
		space := false // 上一个输出之后原文里有没有空白（行尾注释照原样决定要不要空格，避免拼出 -- 注释）
		for ti < len(toks) && toks[ti].s < to {
			t := toks[ti]
			s := src[t.s:t.e]
			switch t.k {
			case kWS:
				space = true
				if strings.ContainsAny(s, "\n\r") {
					sameLine = false
				}
			case kDelim:
				// 分隔符已随语句输出
				space = false
			case kLineComment, kBlockComment:
				c := strings.TrimRight(s, " \t\r\n")
				// 同一行的注释（含跨行的块注释）跟在上一条语句后面；已有待放的注释时不再跟（保持注释顺序）。
				// 单独一个词 DELIMITER 后面加空格会变成 DELIMITER 指令，这种情况注释另起一行
				if sameLine && len(blocks) > 0 && len(pendingCmt) == 0 && !strings.EqualFold(blocks[len(blocks)-1].text, "delimiter") {
					if space {
						blocks[len(blocks)-1].text += " "
					}
					blocks[len(blocks)-1].text += c
					space = false
				} else {
					pendingCmt = append(pendingCmt, c)
				}
				if t.k == kLineComment {
					sameLine = false
				}
			case kDirective:
				txt := strings.TrimRight(s, " \t")
				if len(pendingCmt) > 0 {
					txt = strings.Join(pendingCmt, "\n") + "\n" + txt
					pendingCmt = nil
				}
				blocks = append(blocks, fblock{text: txt, attach: true})
				sameLine = false
			default:
				// 不应出现在语句之外的记号，原样保留
				blocks = append(blocks, fblock{text: s})
			}
			ti++
		}
	}
	for _, st := range stmts {
		gap(st.s, len(blocks) > 0)
		i0 := ti
		for ti < len(toks) && toks[ti].e <= st.e {
			ti++
		}
		var text string
		meta := d == dPostgres && strings.HasPrefix(src[st.s:st.e], "\\")
		if meta {
			// psql 反斜杠元命令（\connect、\set …）到行尾为止，原样保留、不加分号
			text = src[st.s:st.e]
			for ti < len(toks) && toks[ti].s < st.e {
				ti++
			}
		} else if i0 < ti && toks[i0].s == st.s && toks[ti-1].e == st.e {
			text = f.statement(toks[i0:ti])
		} else {
			// 记号边界与切分结果对不上（不应发生）：原样保留这条语句
			text = src[st.s:st.e]
			for ti < len(toks) && toks[ti].s < st.e {
				ti++
			}
		}
		if st.term && !meta {
			text += f.terminator(toks, ti, text)
		}
		if len(pendingCmt) > 0 {
			text = strings.Join(pendingCmt, "\n") + "\n" + text
			pendingCmt = nil
		}
		blocks = append(blocks, fblock{text: text})
	}
	gap(len(src)+1, len(blocks) > 0)
	if len(pendingCmt) > 0 {
		blocks = append(blocks, fblock{text: strings.Join(pendingCmt, "\n")})
	}
	var b strings.Builder
	for i, bl := range blocks {
		if i > 0 {
			if blocks[i-1].attach {
				b.WriteString("\n")
			} else {
				b.WriteString("\n\n")
			}
		}
		b.WriteString(bl.text)
	}
	out := b.String()
	if out != "" && strings.HasSuffix(src, "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	// 语句内容以 BOM 开头时（原文里它不在文件开头，是有效字符），不能让它变成文件开头的 BOM（会被当空白）
	if strings.HasPrefix(out, "\xef\xbb\xbf") {
		if strings.HasPrefix(src, "\xef\xbb\xbf") {
			out = "\xef\xbb\xbf" + out
		} else {
			out = "\n" + out
		}
	}
	return out
}

// terminator 找语句后面的分隔符文本。分隔符与语句末尾都是标识符字符时（如 END$$）中间加空格，避免粘成一个词；
// 其他情况紧贴（加空格可能把 -- 变成注释）。
func (f *sqlFmt) terminator(toks []stok, from int, stmt string) string {
	for i := from; i < len(toks); i++ {
		t := toks[i]
		if t.k == kDelim {
			s := f.src[t.s:t.e]
			if s != ";" && s != "" && stmt != "" && f.d.isIdentPart(s[0]) && f.d.isIdentPart(stmt[len(stmt)-1]) &&
				!strings.EqualFold(stmt, "delimiter") { // 「DELIMITER 分隔符」会变成指令
				return " " + s
			}
			return s
		}
		if t.sig() {
			break
		}
	}
	return ";"
}

// statement 格式化一条语句（toks 是这条语句范围内的全部记号）。
func (f *sqlFmt) statement(toks []stok) string {
	ft := buildFtoks(f.src, toks)
	if len(ft) == 0 {
		return ""
	}
	decideCase(ft, f.d)
	for _, t := range ft {
		t.out = t.caseOut(f.o)
	}
	orig := ""
	if len(toks) > 0 {
		orig = f.src[toks[0].s:toks[len(toks)-1].e]
	}
	if f.fullMode(ft) {
		// 行宽留一个字符给语句末尾的分号
		out := renderDoc(f.stmtDoc(buildTree(ft), true), fmtWidth-1)
		if sameTokens(orig, out, f.d) {
			return out
		}
	}
	return f.light(toks, ft)
}

var fullFirst = wordSet(`SELECT WITH INSERT REPLACE UPDATE DELETE VALUES TABLE`)
var explainFirst = wordSet(`EXPLAIN DESCRIBE DESC`)

// fullMode 判断语句是否按子句完整排版。
func (f *sqlFmt) fullMode(ft []*ftok) bool {
	if len(ft) > 20000 {
		return false
	}
	for _, t := range ft {
		switch t.k {
		case kCondOpen, kCondClose, kDelim, kDirective, kError:
			return false
		}
	}
	first := ft[0]
	if first.k == kPunct && first.txt == "(" {
		return true
	}
	if first.k != kWord {
		return false
	}
	u := first.up
	switch {
	case fullFirst[u]:
		return !(u == "TABLE" && f.d != dPostgres)
	case explainFirst[u]:
		for _, t := range ft[1:] {
			if t.k == kWord && (fullFirst[t.up] && t.up != "TABLE") {
				return true
			}
		}
		return false
	case u == "CREATE":
		for _, t := range ft[1:min(len(ft), 8)] {
			if t.k == kWord && (t.up == "TABLE" || t.up == "VIEW") {
				return true
			}
			if t.k == kPunct {
				break
			}
		}
		return false
	case u == "ALTER":
		return len(ft) > 1 && ft[1].k == kWord && ft[1].up == "TABLE"
	}
	return false
}

// light 只改关键字大小写，去掉行尾空白、连续空行合成一个，行内空白与缩进原样保留
// （行内空白也不动：例如 DELIMITER 后面的竖向制表符换成空格就会变成 DELIMITER 指令）。
func (f *sqlFmt) light(toks []stok, ft []*ftok) string {
	var b strings.Builder
	fi := 0
	for _, t := range toks {
		s := f.src[t.s:t.e]
		switch t.k {
		case kWS:
			if strings.ContainsAny(s, "\n\r") {
				s = strings.ReplaceAll(s, "\r\n", "\n")
				s = strings.ReplaceAll(s, "\r", "\n")
				n := strings.Count(s, "\n")
				if n > 2 {
					n = 2
				}
				indent := s[strings.LastIndexByte(s, '\n')+1:]
				b.WriteString(strings.Repeat("\n", n))
				b.WriteString(indent)
			} else {
				b.WriteString(s)
			}
		case kLineComment:
			b.WriteString(strings.TrimRight(s, " \t\r"))
		case kBlockComment:
			b.WriteString(s)
		default:
			if fi < len(ft) {
				b.WriteString(ft[fi].out)
				fi++
			} else {
				b.WriteString(s)
			}
		}
	}
	return b.String()
}

// sameTokens 比对两段 SQL 的记号：空白忽略，词不分大小写，注释去掉行尾空白后比较，其余逐字相同。
func sameTokens(a, b string, d dialect) bool {
	ta, tb := lexSQL(a, d), lexSQL(b, d)
	clean := func(src string, ts []stok) []string {
		out := make([]string, 0, len(ts))
		for _, t := range ts {
			s := src[t.s:t.e]
			switch t.k {
			case kWS:
				continue
			case kWord:
				s = "w:" + strings.ToUpper(s)
			case kLineComment, kBlockComment:
				s = "c:" + strings.TrimRight(s, " \t\r\n")
			default:
				s = string(rune('a'+t.k)) + ":" + s
			}
			out = append(out, s)
		}
		return out
	}
	ca, cb := clean(a, ta), clean(b, tb)
	if len(ca) != len(cb) {
		return false
	}
	// 注释与代码分开比较：排版时逗号可能挪到行注释前面
	var codeA, codeB, cmtA, cmtB []string
	for _, s := range ca {
		if strings.HasPrefix(s, "c:") {
			cmtA = append(cmtA, s)
		} else {
			codeA = append(codeA, s)
		}
	}
	for _, s := range cb {
		if strings.HasPrefix(s, "c:") {
			cmtB = append(cmtB, s)
		} else {
			codeB = append(codeB, s)
		}
	}
	return equalStrings(codeA, codeB) && equalStrings(cmtA, cmtB)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
