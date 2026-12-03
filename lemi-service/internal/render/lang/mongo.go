package lang

import (
	"strings"
)

// Mongo shell 语言：着色、切分、格式化、参数提示、补全。

func mongoText(src string, t jtok) string { return src[t.s:t.e] }

func mongoSigIdx(toks []jtok) []int {
	out := make([]int, 0, len(toks)/2+1)
	for i, t := range toks {
		if t.sig() {
			out = append(out, i)
		}
	}
	return out
}

// mongoHighlight：db 为变量色；点号后紧跟 ( 的方法名、行首的 show / use 为命令；对象的键为字段（$ 开头的操作符为关键字）；
// 其他紧跟 ( 的名字（ObjectId、ISODate 等）为函数；正则与模板字符串按字符串着色。
func mongoHighlight(src string) []rtok {
	toks := lexJS(src)
	starts := map[int]bool{}
	for _, st := range mongoStatements(src, toks) {
		starts[st.s] = true
	}
	sig := mongoSigIdx(toks)
	pos := make([]int, len(toks)) // 记号下标 → 在 sig 里的位置
	for si, ti := range sig {
		pos[ti] = si
	}
	out := make([]rtok, 0, len(toks))
	var stack []byte
	for ti, t := range toks {
		if t.k == jWS {
			continue
		}
		if t.k == jLineComment || t.k == jBlockComment {
			out = append(out, rtok{t.s, t.e, TComment})
			continue
		}
		si := pos[ti]
		s := mongoText(src, t)
		var prev, next string
		var prevK, nextK jkind = jWS, jWS
		if si > 0 {
			prev = mongoText(src, toks[sig[si-1]])
			prevK = toks[sig[si-1]].k
		}
		if si+1 < len(sig) {
			next = mongoText(src, toks[sig[si+1]])
			nextK = toks[sig[si+1]].k
		}
		top := byte(0)
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		isKey := top == '{' && nextK == jPunct && next == ":" && prevK == jPunct && (prev == "{" || prev == ",")
		var typ string
		switch t.k {
		case jIdent:
			switch {
			case prevK == jPunct && (prev == "." || prev == "?."):
				if nextK == jPunct && next == "(" {
					typ = TCommand
				} else {
					typ = TIdent
				}
			case isKey:
				if strings.HasPrefix(s, "$") {
					typ = TKeyword
				} else {
					typ = TField
				}
			case s == "db":
				typ = TVariable
			case starts[t.s] && (s == "show" || s == "use" || s == "it" || s == "exit" || s == "help"):
				typ = TCommand
			case jsKeywords[s]:
				typ = TKeyword
			case nextK == jPunct && next == "(":
				typ = TFunction
			default:
				typ = TIdent
			}
		case jString:
			typ = TString
			if isKey {
				if strings.HasPrefix(s[1:], "$") {
					typ = TKeyword
				} else {
					typ = TField
				}
			}
		case jTemplate, jRegex:
			typ = TString
		case jNumber:
			typ = TNumber
		case jPunct:
			typ = TPunct
			switch s {
			case "{", "[", "(":
				stack = append(stack, s[0])
			case "}", "]", ")":
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		case jOp:
			typ = TOperator
		default:
			typ = TError
		}
		out = append(out, rtok{t.s, t.e, typ})
	}
	return out
}

type mstmt struct {
	s, e int
	semi int // 分号结束位置（没有时为 -1）
}

// mongoStatements 按 docs/drivers/mongodb.md §5.3 切分，与服务端 mshell.Split、网页版 split.ts 同一规则
// （共用用例 mshell/testdata/split_cases.json）：顶层（不在括号、字符串、模板字符串、正则、注释里）的 ; 结束一条语句；
// 顶层换行结束一条语句，除非这一行最后一个有效记号没完（运算符、逗号、点、开括号、正则，见 complete），
// 或者下一个非空、非注释的字符是 .（不是 .5 这样的数字）或 ?.（方法链换行）。
func mongoStatements(src string, toks []jtok) []mstmt {
	var out []mstmt
	depth := 0
	start, last := -1, -1
	lastTok := jtok{k: jWS}
	for _, t := range toks {
		switch t.k {
		case jWS:
			if depth == 0 && start >= 0 && strings.Contains(src[t.s:t.e], "\n") && complete(src, lastTok) && !mongoNextStartsWithDot(src, t.e) {
				out = append(out, mstmt{start, last, -1})
				start = -1
			}
			continue
		case jLineComment, jBlockComment:
			continue
		}
		s := src[t.s:t.e]
		if t.k == jPunct && s == ";" && depth == 0 {
			if start >= 0 {
				out = append(out, mstmt{start, last, t.e})
				start = -1
			}
			lastTok = t
			continue
		}
		if start < 0 {
			start = t.s
		}
		last = t.e
		lastTok = t
		if t.k == jPunct {
			switch s {
			case "{", "[", "(":
				depth++
			case "}", "]", ")":
				if depth > 0 {
					depth--
				}
			}
		}
	}
	if start >= 0 {
		out = append(out, mstmt{start, last, -1})
	}
	return out
}

// complete 判断以 t 结尾的表达式在行尾是否可以结束。与服务端 mshell 按最后一个字符判断的结果相同
// （. , ( [ { + - * / % = : ? & | ! < > ~ ^ 说明没完）：运算符（最后一个字符都在这些里面，++ 也算）、
// 除 ) ] } 之外的标点、正则（服务端记作 /）、以 . 结尾的数字都没完。
func complete(src string, t jtok) bool {
	switch t.k {
	case jOp, jRegex:
		return false
	case jPunct:
		s := src[t.s:t.e]
		return s == ")" || s == "]" || s == "}"
	case jNumber:
		return !strings.HasSuffix(src[t.s:t.e], ".")
	}
	return true
}

// mongoNextStartsWithDot 从 i 起跳过空白与注释后，下一个字符是不是 .（不是 .5 这样的数字）或 ?.（服务端 nextStartsWithDot）。
func mongoNextStartsWithDot(src string, i int) bool {
	n := len(src)
	for i < n {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v':
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += 2 + end + 2
		case c == '.':
			return !(i+1 < n && isDigit(src[i+1]))
		case c == '?' && i+1 < n && src[i+1] == '.':
			return true
		default:
			return false
		}
	}
	return false
}

func mongoSpans(src string) []span {
	st := mongoStatements(src, lexJS(src))
	out := make([]span, len(st))
	for i, s := range st {
		out[i] = span{s.s, s.e}
	}
	return out
}

// ---------- 格式化 ----------

type mtok struct {
	k     jkind
	txt   string
	sp    bool
	lead  []fcmt
	trail []fcmt
	key   bool // 对象键后的冒号
}

type mnode struct {
	t     *mtok
	open  *mtok
	kids  []*mnode
	close *mtok
}

func (n *mnode) leaf() bool { return n.t != nil }

func (n *mnode) is(p string) bool { return n.t != nil && n.t.k == jPunct && n.t.txt == p }

func mongoFtoks(src string, toks []jtok) []*mtok {
	var out []*mtok
	var lead []fcmt
	sawNL, sp := false, false
	for _, t := range toks {
		s := src[t.s:t.e]
		switch t.k {
		case jWS:
			sp = true
			if strings.ContainsAny(s, "\n\r") {
				sawNL = true
			}
		case jLineComment, jBlockComment:
			c := fcmt{txt: strings.TrimRight(s, " \t\r\n"), line: t.k == jLineComment}
			if len(out) > 0 && !sawNL && len(lead) == 0 {
				out[len(out)-1].trail = append(out[len(out)-1].trail, c)
			} else {
				lead = append(lead, c)
			}
			if c.line {
				sawNL = true
			}
			sp = true
		default:
			out = append(out, &mtok{k: t.k, txt: s, sp: sp, lead: lead})
			lead = nil
			sawNL, sp = false, false
		}
	}
	if len(lead) > 0 && len(out) > 0 {
		out[len(out)-1].trail = append(out[len(out)-1].trail, lead...)
	}
	return out
}

func mongoTree(ts []*mtok) []*mnode {
	root := &mnode{}
	stack := []*mnode{root}
	pairs := map[string]string{")": "(", "]": "[", "}": "{"}
	for _, t := range ts {
		top := stack[len(stack)-1]
		if t.k == jPunct && (t.txt == "(" || t.txt == "[" || t.txt == "{") {
			g := &mnode{open: t}
			top.kids = append(top.kids, g)
			stack = append(stack, g)
			continue
		}
		if t.k == jPunct && pairs[t.txt] != "" && len(stack) > 1 && top.open.txt == pairs[t.txt] {
			top.close = t
			stack = stack[:len(stack)-1]
			continue
		}
		top.kids = append(top.kids, &mnode{t: t})
	}
	return root.kids
}

func mtokDoc(t *mtok) doc {
	if t == nil {
		return nil
	}
	if len(t.lead) == 0 && len(t.trail) == 0 {
		return text(t.txt)
	}
	parts := dCat{}
	for _, c := range t.lead {
		parts = append(parts, text(c.txt), hard)
	}
	parts = append(parts, text(t.txt))
	for _, c := range t.trail {
		parts = append(parts, text(" "+c.txt))
		if c.line {
			parts = append(parts, hard)
		}
	}
	return parts
}

type mongoFmt struct{ ind int }

func splitMongo(nodes []*mnode) ([][]*mnode, []*mnode) {
	var items [][]*mnode
	var seps []*mnode
	start := 0
	for i, n := range nodes {
		if n.is(",") {
			items = append(items, nodes[start:i])
			seps = append(seps, n)
			start = i + 1
		}
	}
	items = append(items, nodes[start:])
	return items, seps
}

func moperand(t *mtok) bool {
	switch t.k {
	case jIdent:
		return !jsKeywords[t.txt] || t.txt == "true" || t.txt == "false" || t.txt == "null" || t.txt == "undefined" || t.txt == "this"
	case jString, jTemplate, jRegex, jNumber:
		return true
	case jPunct:
		return t.txt == ")" || t.txt == "]" || t.txt == "}"
	}
	return false
}

// seq 排一串同层节点。
func (m *mongoFmt) seq(nodes []*mnode) doc {
	parts := dCat{}
	var prev *mtok
	prevOperand, prevUnary := false, false
	for _, n := range nodes {
		if !n.leaf() {
			sp := ""
			if prev != nil {
				switch {
				case prev.k == jPunct && (prev.txt == "(" || prev.txt == "[" || prev.txt == "." || prev.txt == "?."):
				case n.open.txt == "(" || n.open.txt == "[":
					if prev.k == jIdent && !jsKeywords[prev.txt] || prev.k == jPunct && (prev.txt == ")" || prev.txt == "]") {
						if n.open.sp {
							sp = " "
						}
					} else {
						sp = " "
					}
				default:
					sp = " "
				}
				if prevUnary {
					sp = ""
				}
			}
			if sp != "" {
				parts = append(parts, text(sp))
			}
			parts = append(parts, m.group(n, prev))
			prev = n.close
			if prev == nil {
				prev = n.open
			}
			prevOperand, prevUnary = true, false
			continue
		}
		t := n.t
		if prev != nil {
			parts = append(parts, text(m.space(prev, t, prevOperand, prevUnary)))
		}
		parts = append(parts, mtokDoc(t))
		unary := t.k == jOp && (!prevOperand || t.txt == "!" || t.txt == "~" || t.txt == "...") && t.txt != "=>"
		if t.k == jIdent && (t.txt == "typeof" || t.txt == "new" || t.txt == "void" || t.txt == "delete" || t.txt == "await") {
			unary = false
		}
		prev, prevUnary = t, unary
		if t.k == jOp {
			prevOperand = (t.txt == "++" || t.txt == "--") && prevOperand
		} else {
			prevOperand = moperand(t)
		}
	}
	return parts
}

func (m *mongoFmt) space(prev, cur *mtok, prevOperand, prevUnary bool) string {
	isP := func(t *mtok, s string) bool { return t.k == jPunct && t.txt == s }
	switch {
	case isP(cur, ",") || isP(cur, ";") || isP(cur, ".") || isP(cur, "?."):
		return ""
	case isP(cur, ":"):
		if cur.key {
			return ""
		}
		return " "
	case isP(prev, ".") || isP(prev, "?."):
		return ""
	case isP(prev, ","):
		return " "
	case isP(prev, ":"):
		return " "
	}
	if prev.k == jOp && cur.k == jOp {
		return " "
	}
	if cur.k == jOp {
		if cur.txt == "++" || cur.txt == "--" {
			if prevOperand {
				return spaceIf(cur.sp)
			}
		}
		if !prevOperand && cur.txt != "=>" {
			if prev.k == jIdent || prev.k == jPunct {
				return " "
			}
			return spaceIf(cur.sp)
		}
		return " "
	}
	if prev.k == jOp {
		if prevUnary {
			return ""
		}
		return " "
	}
	if (prev.k == jIdent || prev.k == jNumber || prev.k == jString) && (cur.k == jIdent || cur.k == jNumber || cur.k == jString) {
		return " "
	}
	return spaceIf(cur.sp)
}

// markKeys 标出对象各属性里的第一个顶层冒号（键后的冒号）。
func markKeys(items [][]*mnode) {
	for _, it := range items {
		for _, n := range it {
			if n.is(":") {
				n.t.key = true
				break
			}
		}
	}
}

func (m *mongoFmt) items(kids []*mnode) ([]doc, []*mtok, bool) {
	items, seps := splitMongo(kids)
	trailing := false
	if len(items) > 1 && len(items[len(items)-1]) == 0 {
		items = items[:len(items)-1]
		trailing = true
	}
	docs := make([]doc, len(items))
	for i, it := range items {
		docs[i] = m.seq(it)
	}
	st := make([]*mtok, len(seps))
	for i, s := range seps {
		st[i] = s.t
	}
	return docs, st, trailing
}

func joinWithSeps(docs []doc, seps []*mtok, trailing bool, brk doc) doc {
	parts := dCat{}
	for i, d := range docs {
		if i > 0 {
			parts = append(parts, mtokDoc(seps[i-1]), brk)
		}
		parts = append(parts, d)
	}
	if trailing && len(seps) > 0 {
		parts = append(parts, mtokDoc(seps[len(seps)-1]))
	}
	return parts
}

func (m *mongoFmt) group(n *mnode, prev *mtok) doc {
	open := mtokDoc(n.open)
	var closeD doc = text("")
	if n.close != nil {
		closeD = mtokDoc(n.close)
	}
	if len(n.kids) == 0 {
		return cat(open, closeD)
	}
	switch n.open.txt {
	case "{":
		items, _ := splitMongo(n.kids)
		markKeys(items)
		docs, seps, trailing := m.items(n.kids)
		return group(cat(open, nest(m.ind, cat(line, joinWithSeps(docs, seps, trailing, line))), line, closeD))
	case "[":
		docs, seps, trailing := m.items(n.kids)
		return group(cat(open, nest(m.ind, cat(softline, joinWithSeps(docs, seps, trailing, line))), softline, closeD))
	}
	// ( … )：调用参数。只有一个参数且是对象或数组时，放不下就「抱住」它（db.c.find({ … }) 的写法）；
	// 多个参数放不下时每个参数一行
	items, _ := splitMongo(n.kids)
	docs, seps, trailing := m.items(n.kids)
	call := prev != nil && (prev.k == jIdent || prev.k == jPunct && (prev.txt == ")" || prev.txt == "]"))
	hug := call && !trailing && len(items) == 1 && len(items[0]) == 1 && !items[0][0].leaf() &&
		(items[0][0].open.txt == "{" || items[0][0].open.txt == "[")
	if hug {
		return cat(open, docs[0], closeD)
	}
	broken := cat(open, nest(m.ind, cat(softline, joinWithSeps(docs, seps, trailing, line))), softline, closeD)
	return group(broken)
}

func formatMongo(src string, o FormatOptions) string {
	toks := lexJS(src)
	stmts := mongoStatements(src, toks)
	m := &mongoFmt{ind: o.Indent}
	var b strings.Builder
	ti := 0
	prevEnd := -1
	for _, st := range stmts {
		// 语句之间：保留注释；原文有空行时保留一个空行
		var gapCmts []string
		blank := false
		trailing := ""
		sameLine := prevEnd >= 0
		for ti < len(toks) && toks[ti].s < st.s {
			t := toks[ti]
			s := src[t.s:t.e]
			switch t.k {
			case jWS:
				if n := strings.Count(s, "\n"); n > 0 {
					if n > 1 && (prevEnd >= 0 || len(gapCmts) > 0) {
						blank = true
					}
					sameLine = false
				}
			case jLineComment, jBlockComment:
				c := strings.TrimRight(s, " \t\r\n")
				if sameLine && !strings.Contains(c, "\n") {
					trailing += " " + c
				} else {
					gapCmts = append(gapCmts, c)
				}
			}
			ti++
		}
		if trailing != "" {
			b.WriteString(trailing)
		}
		if prevEnd >= 0 {
			b.WriteString("\n")
			if blank {
				b.WriteString("\n")
			}
		}
		for _, c := range gapCmts {
			b.WriteString(c)
			b.WriteString("\n")
		}
		i0 := ti
		end := st.e
		if st.semi > 0 {
			end = st.semi
		}
		for ti < len(toks) && toks[ti].e <= end {
			ti++
		}
		stmtToks := toks[i0:ti]
		orig := src[st.s:st.e]
		var body []jtok
		for _, t := range stmtToks {
			if t.e <= st.e {
				body = append(body, t)
			}
		}
		out := renderDoc(m.seq(mongoTree(mongoFtoks(src, body))), fmtWidth)
		if !sameJSTokens(orig, out) {
			out = orig
		}
		b.WriteString(out)
		if st.semi > 0 {
			b.WriteString(";")
		}
		prevEnd = st.e
	}
	// 末尾的注释
	trailing := ""
	sameLine := prevEnd >= 0
	var tail []string
	for ; ti < len(toks); ti++ {
		t := toks[ti]
		s := src[t.s:t.e]
		switch t.k {
		case jWS:
			if strings.Contains(s, "\n") {
				sameLine = false
			}
		case jLineComment, jBlockComment:
			c := strings.TrimRight(s, " \t\r\n")
			if sameLine && !strings.Contains(c, "\n") {
				trailing += " " + c
			} else {
				tail = append(tail, c)
			}
		default:
			tail = append(tail, strings.TrimRight(s, " \t"))
		}
	}
	b.WriteString(trailing)
	for _, c := range tail {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(c)
	}
	out := b.String()
	if out != "" && strings.HasSuffix(src, "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

// sameJSTokens 比对两段代码的记号（忽略空白，注释去掉行尾空白后比较）。
func sameJSTokens(a, b string) bool {
	ta, tb := lexJS(a), lexJS(b)
	clean := func(src string, ts []jtok) (code, cmts []string) {
		for _, t := range ts {
			s := src[t.s:t.e]
			switch t.k {
			case jWS:
			case jLineComment, jBlockComment:
				cmts = append(cmts, strings.TrimRight(s, " \t\r\n"))
			default:
				code = append(code, string(rune('a'+t.k))+s)
			}
		}
		return
	}
	ca, ma := clean(a, ta)
	cb, mb := clean(b, tb)
	return equalStrings(ca, cb) && equalStrings(ma, mb)
}

// ---------- 参数提示与补全 ----------

// mongoChain 从下标 i（含）往前收集成员访问链：db . users . find ( … ) . sort ( … ) → [db users find() sort()]。
func mongoChain(src string, toks []jtok, sig []int, si int) []string {
	var chain []string
	stop := si - 4096 // 最多往回看这么多个记号，避免超长链式调用时每个括号都从头扫
	for si >= 0 && si > stop && len(chain) < 64 {
		t := toks[sig[si]]
		s := src[t.s:t.e]
		switch {
		case t.k == jPunct && (s == ")" || s == "]"):
			open := "("
			if s == "]" {
				open = "["
			}
			depth := 0
			j := si
			for ; j >= 0; j-- {
				tj := toks[sig[j]]
				sj := src[tj.s:tj.e]
				if tj.k == jPunct && sj == s {
					depth++
				} else if tj.k == jPunct && sj == open {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if j < 0 {
				return chain
			}
			if open == "[" {
				// db["coll"]
				if j+1 < si {
					tj := toks[sig[j+1]]
					if tj.k == jString {
						v := src[tj.s:tj.e]
						if len(v) >= 2 {
							chain = append([]string{v[1 : len(v)-1]}, chain...)
						}
					}
				}
				si = j - 1
				continue
			}
			// 调用：前面是名字
			if j-1 >= 0 && toks[sig[j-1]].k == jIdent {
				name := src[toks[sig[j-1]].s:toks[sig[j-1]].e]
				arg := ""
				if name == "getCollection" && j+1 < si && toks[sig[j+1]].k == jString {
					v := src[toks[sig[j+1]].s:toks[sig[j+1]].e]
					if len(v) >= 2 {
						arg = v[1 : len(v)-1]
					}
				}
				chain = append([]string{name + "(" + arg + ")"}, chain...)
				si = j - 2
			} else {
				return chain
			}
		case t.k == jIdent:
			chain = append([]string{s}, chain...)
			si--
		default:
			return chain
		}
		// 再往前必须是点号
		if si < 0 {
			return chain
		}
		p := toks[sig[si]]
		ps := src[p.s:p.e]
		if p.k == jPunct && (ps == "." || ps == "?.") {
			si--
			continue
		}
		if p.k == jPunct && ps == "[" {
			continue
		}
		return chain
	}
	return chain
}

// mongoChainKind 判断成员链的类型：db、coll（集合）、cursor（游标）；coll 同时返回集合名。
func mongoChainKind(chain []string) (string, string) {
	if len(chain) == 0 || chain[0] != "db" {
		return "", ""
	}
	if len(chain) == 1 {
		return "db", ""
	}
	coll := ""
	k := 1
	c1 := chain[1]
	switch {
	case strings.HasPrefix(c1, "getCollection("):
		coll = strings.TrimSuffix(strings.TrimPrefix(c1, "getCollection("), ")")
	case strings.HasSuffix(c1, ")"):
		return "dbcall", ""
	default:
		coll = c1
	}
	kind := "coll"
	for _, c := range chain[k+1:] {
		name := strings.TrimSuffix(c, "()")
		if i := strings.IndexByte(name, '('); i >= 0 {
			name = name[:i]
		}
		if !strings.HasSuffix(c, ")") {
			return "", coll
		}
		switch {
		case kind == "coll" && mongoCursorReturning[name]:
			kind = "cursor"
		case kind == "cursor" && mongoWords().cursor[name].Name != "":
		default:
			return "", coll
		}
	}
	return kind, coll
}

type mframe struct {
	kind      byte // { [ (
	method    string
	recv      string // db / coll / cursor / ""
	arg       int
	key       string // 这个对象或数组是哪个键的值
	expectKey bool
	lastKey   string
}

// mongoFrames 计算光标处的括号栈（只看光标所在语句里光标之前的记号）。
func mongoFrames(src string, toks []jtok, sig []int, a, b int) ([]mframe, string) {
	var st []mframe
	coll := ""
	for si := a; si < b; si++ {
		t := toks[sig[si]]
		s := src[t.s:t.e]
		top := -1
		if len(st) > 0 {
			top = len(st) - 1
		}
		switch {
		case t.k == jPunct && s == "{":
			f := mframe{kind: '{', expectKey: true}
			if top >= 0 {
				switch st[top].kind {
				case '{':
					f.key = st[top].lastKey
				case '[':
					f.key = st[top].key
				}
			}
			st = append(st, f)
		case t.k == jPunct && s == "[":
			f := mframe{kind: '['}
			if top >= 0 && st[top].kind == '{' {
				f.key = st[top].lastKey
			}
			st = append(st, f)
		case t.k == jPunct && s == "(":
			f := mframe{kind: '('}
			if si > a && toks[sig[si-1]].k == jIdent {
				f.method = src[toks[sig[si-1]].s:toks[sig[si-1]].e]
				if si-2 >= a {
					pt := toks[sig[si-2]]
					ps := src[pt.s:pt.e]
					if pt.k == jPunct && (ps == "." || ps == "?.") {
						kind, c := mongoChainKind(mongoChain(src, toks, sig, si-3))
						f.recv = kind
						if c != "" {
							coll = c
						}
					}
				}
			}
			st = append(st, f)
		case t.k == jPunct && (s == "}" || s == "]" || s == ")"):
			if top >= 0 {
				st = st[:top]
			}
		case t.k == jPunct && s == ",":
			if top >= 0 {
				switch st[top].kind {
				case '(':
					st[top].arg++
				case '{':
					st[top].expectKey = true
				case '[':
					st[top].arg++
				}
			}
		case t.k == jPunct && s == ":":
			if top >= 0 && st[top].kind == '{' {
				st[top].expectKey = false
			}
		case (t.k == jIdent || t.k == jString) && top >= 0 && st[top].kind == '{' && st[top].expectKey:
			k := s
			if t.k == jString && len(k) >= 2 {
				k = k[1 : len(k)-1]
			}
			st[top].lastKey = k
		}
	}
	return st, coll
}

func mongoSignature(src string, pos int) Signature {
	if pos > len(src) {
		pos = len(src)
	}
	toks := lexJS(src)
	for _, t := range toks {
		if t.s < pos && pos < t.e && (t.k == jString || t.k == jLineComment || t.k == jBlockComment || t.k == jTemplate || t.k == jRegex) {
			return emptySignature()
		}
	}
	sig := mongoSigIdx(toks)
	a, b := mongoStmtSig(src, toks, sig, pos)
	st, _ := mongoFrames(src, toks, sig, a, b)
	w := mongoWords()
	for i := len(st) - 1; i >= 0; i-- {
		f := st[i]
		if f.kind != '(' || f.method == "" {
			continue
		}
		var fs fnSig
		switch f.recv {
		case "db":
			fs = w.db[f.method]
		case "coll":
			fs = w.coll[f.method]
		case "cursor":
			fs = w.cursor[f.method]
		case "":
			fs = w.ctor[f.method]
		}
		if fs.Name == "" {
			continue
		}
		return makeSignature(fs.label(), fs.Params, f.arg)
	}
	return emptySignature()
}

// mongoStmtSig 返回光标所在语句在有效记号下标里的范围 [a, b)（b 只到光标）。
func mongoStmtSig(src string, toks []jtok, sig []int, pos int) (int, int) {
	stmts := mongoStatements(src, toks)
	start := 0
	for _, st := range stmts {
		if st.s <= pos {
			start = st.s
			if st.semi > 0 && st.semi <= pos {
				start = st.semi
			}
		}
	}
	a, b := len(sig), len(sig)
	for i, ti := range sig {
		if toks[ti].s >= start && a == len(sig) {
			a = i
		}
		if toks[ti].e > pos || (toks[ti].s >= pos) {
			b = i
			break
		}
	}
	if a > b {
		a = b
	}
	return a, b
}

func mongoComplete(src string, pos int, schema map[string]any, explicit bool) compResult {
	if pos > len(src) {
		pos = len(src)
	}
	r := compResult{from: pos, to: pos}
	toks := lexJS(src)
	w := mongoWords()
	colls := schemaMap(schema, "tables", "collections")
	ci := -1
	for i, t := range toks {
		if t.s < pos && pos <= t.e {
			ci = i
			break
		}
	}
	inString := false
	if ci >= 0 {
		t := toks[ci]
		s := src[t.s:t.e]
		switch t.k {
		case jLineComment, jBlockComment, jRegex, jTemplate:
			if t.k == jBlockComment && pos == t.e && strings.HasSuffix(s, "*/") {
				ci = -1
				break
			}
			return r
		case jString:
			closed := len(s) >= 2 && s[len(s)-1] == s[0]
			if pos == t.e && closed {
				ci = -1
				break
			}
			inString = true
			r.from, r.prefix = t.s+1, src[t.s+1:pos]
		case jIdent:
			r.from, r.prefix = t.s, src[t.s:pos]
		case jPunct:
			if s != "." && s != "?." {
				ci = -1
			}
		default:
			ci = -1
		}
	}
	if ci < 0 && !explicit {
		return r
	}
	sig := mongoSigIdx(toks)
	// 光标之前的有效记号（不含光标所在的词）
	limitPos := pos
	if ci >= 0 && (toks[ci].k == jIdent || toks[ci].k == jString) {
		limitPos = toks[ci].s
	}
	a, b := mongoStmtSig(src, toks, sig, limitPos)
	// 成员访问：xxx.|
	if b > a {
		pt := toks[sig[b-1]]
		ps := src[pt.s:pt.e]
		if pt.k == jPunct && (ps == "." || ps == "?.") && !inString {
			kind, _ := mongoChainKind(mongoChain(src, toks, sig, b-2))
			switch kind {
			case "db":
				for _, c := range sortedKeys(colls) {
					ins := c
					if !jsIdentOK(c) {
						ins = "getCollection(\"" + c + "\")"
					}
					r.add(c, KCollection, "", ins, 0)
				}
				for _, f := range w.dbList {
					r.add(f.Name, KMethod, f.label(), "", 1)
				}
			case "coll":
				for _, f := range w.collList {
					r.add(f.Name, KMethod, f.label(), "", 0)
				}
			case "cursor":
				for _, f := range w.cursorList {
					r.add(f.Name, KMethod, f.label(), "", 0)
				}
			}
			return r
		}
	}
	// 语句开头
	if b == a && !inString {
		r.add("db", KKeyword, "", "", 0)
		for _, c := range mongoShellCmds {
			r.add(c, KCommand, "", "", 1)
		}
		for _, f := range w.ctorList {
			r.add(f.Name, KFunction, f.label(), "", 2)
		}
		return r
	}
	frames, coll := mongoFrames(src, toks, sig, a, b)
	fields, _, _ := lookupFold(colls, coll)
	if len(frames) == 0 {
		for _, f := range w.ctorList {
			r.add(f.Name, KFunction, f.label(), "", 0)
		}
		return r
	}
	top := frames[len(frames)-1]
	// 字符串里：$ 开头的字段路径给 "$字段"
	if inString {
		if strings.HasPrefix(r.prefix, "$") {
			for _, f := range fields {
				r.add("$"+f, KField, coll, "", 0)
			}
			return r
		}
		if top.kind == '{' && top.expectKey {
			mongoKeyItems(&r, frames, fields, coll, true)
		}
		return r
	}
	if top.kind == '{' && top.expectKey {
		mongoKeyItems(&r, frames, fields, coll, false)
		return r
	}
	// 值的位置
	for _, f := range w.ctorList {
		r.add(f.Name, KFunction, f.label(), "", 0)
	}
	for _, k := range []string{"true", "false", "null"} {
		r.add(k, KKeyword, "", "", 1)
	}
	return r
}

func jsIdentOK(s string) bool {
	if s == "" || !isJSIdentStart(s[0]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isJSIdentPart(s[i]) {
			return false
		}
	}
	return true
}

// mongoKeyItems 给对象键位置的候选：按所在方法、参数位置与父键判断是查询条件、更新操作、聚合阶段等。
func mongoKeyItems(r *compResult, frames []mframe, fields []string, coll string, quoted bool) {
	top := frames[len(frames)-1]
	// 最近的方法调用与它的参数位置；对象嵌套深度（相对这个参数）
	method, recv, arg := "", "", 0
	var path []mframe // 从参数开始的对象/数组链
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].kind == '(' {
			method, recv, arg = frames[i].method, frames[i].recv, frames[i].arg
			path = frames[i+1:]
			break
		}
	}
	addKeys := func(list []string, kind string, group int) {
		for _, k := range list {
			ins := k
			if !quoted && !jsIdentOK(k) {
				ins = "\"" + k + "\""
			}
			r.add(k, kind, "", ins, group)
		}
	}
	addFields := func(group int) {
		for _, f := range fields {
			ins := f
			if !quoted && !jsIdentOK(f) {
				ins = "\"" + f + "\""
			}
			r.add(f, KField, coll, ins, group)
		}
	}
	// 聚合管道：aggregate([ {阶段}, … ])
	inPipeline := (method == "aggregate" || method == "watch") && arg == 0
	if inPipeline && len(path) >= 2 && path[0].kind == '[' {
		stageObj := path[1]
		if len(path) == 2 {
			addKeys(mongoStages, KOperator, 0)
			return
		}
		stage := stageObj.lastKey
		rest := path[2:]
		switch stage {
		case "$match":
			mongoFilterKeys(r, rest, addFields, addKeys)
		case "$sort", "$project", "$addFields", "$set", "$unset":
			if len(rest) == 1 {
				addFields(0)
				return
			}
			addKeys(mongoExprOps, KOperator, 0)
		case "$group":
			if len(rest) == 1 {
				addKeys([]string{"_id"}, KField, 0)
				return
			}
			addKeys(mongoAccumulators, KOperator, 0)
			addKeys(mongoExprOps, KOperator, 1)
		default:
			if keys, ok := mongoStageKeys[stage]; ok && len(rest) == 1 {
				addKeys(keys, KKeyword, 0)
				return
			}
			if top.key != "" {
				if keys, ok := mongoStageKeys[top.key]; ok {
					addKeys(keys, KKeyword, 0)
					return
				}
			}
			addKeys(mongoExprOps, KOperator, 0)
		}
		return
	}
	switch {
	case recv == "cursor" && (method == "sort" || method == "project" || method == "projection" || method == "hint" || method == "min" || method == "max"):
		addFields(0)
	case recv == "coll" && (method == "createIndex" || method == "createIndexes"):
		if arg == 0 {
			addFields(0)
		} else {
			addKeys(mongoIndexOptions, KKeyword, 0)
		}
	case recv == "coll" && (method == "updateOne" || method == "updateMany" || method == "findOneAndUpdate" || method == "update") && arg == 1:
		if len(path) <= 1 {
			addKeys(mongoUpdateOps, KOperator, 0)
		} else if top.key != "" && strings.HasPrefix(top.key, "$") && len(path) == 2 {
			addFields(0)
		} else {
			addKeys(mongoUpdateMods, KOperator, 0)
			addFields(1)
		}
	case recv == "coll" && (method == "find" || method == "findOne") && arg == 1:
		addFields(0)
	case recv == "coll" && (method == "find" || method == "findOne") && arg == 2,
		recv == "coll" && (method == "updateOne" || method == "updateMany" || method == "replaceOne" || method == "deleteOne" ||
			method == "deleteMany" || method == "findOneAndUpdate" || method == "findOneAndReplace" || method == "findOneAndDelete" ||
			method == "insertOne" || method == "insertMany" || method == "bulkWrite") && arg == argCount(method)-1:
		if method == "find" || method == "findOne" {
			addKeys(mongoFindOptions, KKeyword, 0)
		} else {
			addKeys(mongoWriteOptions, KKeyword, 0)
		}
	case recv == "coll" && (method == "insertOne" || method == "insertMany" || method == "replaceOne" && arg == 1):
		addFields(0)
	default:
		mongoFilterKeys(r, path, addFields, addKeys)
	}
}

func argCount(method string) int {
	if f, ok := mongoWords().coll[method]; ok {
		return len(f.Params)
	}
	return 0
}

// mongoFilterKeys：查询条件里的键。最外层给字段与 $and/$or 等；字段值里的对象给比较操作符；$and/$or 数组里的对象同最外层。
func mongoFilterKeys(r *compResult, path []mframe, addFields func(int), addKeys func([]string, string, int)) {
	if len(path) == 0 {
		addFields(0)
		addKeys(mongoQueryTop, KOperator, 1)
		return
	}
	top := path[len(path)-1]
	parent := top.key
	switch {
	case len(path) == 1:
		addFields(0)
		addKeys(mongoQueryTop, KOperator, 1)
	case parent == "$and" || parent == "$or" || parent == "$nor":
		addFields(0)
		addKeys(mongoQueryTop, KOperator, 1)
	case parent == "$expr":
		addKeys(mongoExprOps, KOperator, 0)
	case parent == "$elemMatch":
		addFields(1)
		addKeys(mongoQueryField, KOperator, 0)
	case parent == "$text":
		addKeys(mongoStageKeys["$text"], KKeyword, 0)
	case parent == "$not":
		addKeys(mongoQueryField, KOperator, 0)
	case strings.HasPrefix(parent, "$"):
		addKeys(mongoExprOps, KOperator, 0)
	default:
		addKeys(mongoQueryField, KOperator, 0)
	}
}
