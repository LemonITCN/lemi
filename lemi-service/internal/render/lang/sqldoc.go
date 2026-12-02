package lang

import "strings"

// 把一条语句的括号树排成文档（sqlfmt 调用）。

type clause struct {
	name string   // 规范化的子句名（"" 表示开头没有子句关键字的部分）
	kw   []*fnode // 子句关键字（可能多个词）
	body []*fnode
}

// 子句关键字短语（长的在前）。
var clausePhrases = [][]string{
	{"ON", "DUPLICATE", "KEY", "UPDATE"},
	{"NATURAL", "LEFT", "OUTER", "JOIN"}, {"NATURAL", "RIGHT", "OUTER", "JOIN"}, {"NATURAL", "FULL", "OUTER", "JOIN"},
	{"NATURAL", "LEFT", "JOIN"}, {"NATURAL", "RIGHT", "JOIN"}, {"NATURAL", "FULL", "JOIN"}, {"NATURAL", "INNER", "JOIN"},
	{"NATURAL", "JOIN"},
	{"LEFT", "OUTER", "JOIN"}, {"RIGHT", "OUTER", "JOIN"}, {"FULL", "OUTER", "JOIN"},
	{"LEFT", "JOIN"}, {"RIGHT", "JOIN"}, {"FULL", "JOIN"}, {"INNER", "JOIN"}, {"CROSS", "JOIN"},
	{"STRAIGHT_JOIN"}, {"JOIN"},
	{"INSERT", "IGNORE", "INTO"}, {"INSERT", "INTO"}, {"INSERT"}, {"REPLACE", "INTO"}, {"REPLACE"},
	{"DELETE", "FROM"}, {"DELETE"}, {"UPDATE"},
	{"FOR", "NO", "KEY", "UPDATE"}, {"FOR", "KEY", "SHARE"}, {"FOR", "UPDATE"}, {"FOR", "SHARE"},
	{"LOCK", "IN", "SHARE", "MODE"},
	{"UNION", "ALL"}, {"UNION", "DISTINCT"}, {"UNION"}, {"INTERSECT", "ALL"}, {"INTERSECT", "DISTINCT"}, {"INTERSECT"},
	{"EXCEPT", "ALL"}, {"EXCEPT", "DISTINCT"}, {"EXCEPT"}, {"MINUS"},
	{"WITH", "RECURSIVE"}, {"WITH"},
	{"GROUP", "BY"}, {"ORDER", "BY"},
	{"ON", "CONFLICT"},
	{"SELECT"}, {"FROM"}, {"WHERE"}, {"HAVING"}, {"LIMIT"}, {"OFFSET"}, {"FETCH"}, {"WINDOW"}, {"RETURNING"},
	{"VALUES"}, {"SET"}, {"INTO"},
}

// 只能出现在（子）语句开头的子句。
var startOnly = map[string]bool{"WITH": true, "WITH RECURSIVE": true, "INSERT": true, "INSERT INTO": true, "INSERT IGNORE INTO": true,
	"REPLACE": true, "REPLACE INTO": true, "DELETE": true, "DELETE FROM": true, "UPDATE": true}

// 以「列表」排版的子句：关键字后的逗号分隔项放不下时对齐换行。
var listClauses = map[string]bool{"SELECT": true, "FROM": true, "GROUP BY": true, "ORDER BY": true, "RETURNING": true,
	"SET": true, "ON DUPLICATE KEY UPDATE": true, "VALUES": true, "WINDOW": true}

var selectMods = wordSet(`DISTINCT ALL DISTINCTROW HIGH_PRIORITY STRAIGHT_JOIN SQL_SMALL_RESULT SQL_BIG_RESULT SQL_BUFFER_RESULT
SQL_NO_CACHE SQL_CACHE SQL_CALC_FOUND_ROWS`)

func isJoin(name string) bool { return strings.HasSuffix(name, "JOIN") }

// splitClauses 在顶层按子句关键字切开。
func splitClauses(nodes []*fnode) []clause {
	var out []clause
	cur := -1
	stmtStart := true // 当前位置是不是（子）语句的开头：开头、WITH 子句之后
	for i := 0; i < len(nodes); i++ {
		n := nodes[i]
		if n.leaf() && n.t.k == kWord {
			if ph := matchPhrase(nodes, i); ph != nil {
				name := strings.Join(ph, " ")
				ok := true
				if startOnly[name] && !stmtStart {
					ok = false
				}
				if name == "VALUES" && i > 0 {
					p := nodes[i-1]
					if p.leaf() && (p.t.k == kOp || p.punct(",") || p.punct("(")) {
						ok = false
					}
				}
				if name == "SET" && cur >= 0 && out[cur].name == "" {
					ok = false
				}
				if ok {
					out = append(out, clause{name: name, kw: nodes[i : i+len(ph)]})
					cur = len(out) - 1
					i += len(ph) - 1
					stmtStart = name == "WITH" || name == "WITH RECURSIVE"
					continue
				}
			}
		}
		if cur < 0 {
			out = append(out, clause{})
			cur = 0
		}
		out[cur].body = append(out[cur].body, n)
		switch {
		case out[cur].name == "WITH" || out[cur].name == "WITH RECURSIVE":
		case out[cur].name == "" && out[cur].body[0].leaf() && explainFirst[out[cur].body[0].t.up]:
			// EXPLAIN [ANALYZE] [FORMAT=…] 之后仍是语句开头
		default:
			stmtStart = false
		}
	}
	return out
}

func matchPhrase(nodes []*fnode, i int) []string {
	for _, ph := range clausePhrases {
		if i+len(ph) > len(nodes) {
			continue
		}
		ok := true
		for k, w := range ph {
			if !nodes[i+k].word(w) {
				ok = false
				break
			}
		}
		if ok {
			return ph
		}
	}
	return nil
}

// splitTop 按顶层的分隔记号（逗号）切开，返回各项与分隔记号。
func splitTop(nodes []*fnode, sep string) ([][]*fnode, []*fnode) {
	var items [][]*fnode
	var seps []*fnode
	start := 0
	for i, n := range nodes {
		if n.punct(sep) {
			items = append(items, nodes[start:i])
			seps = append(seps, n)
			start = i + 1
		}
	}
	items = append(items, nodes[start:])
	// 把挂在项末尾的行尾注释挪到逗号后面，让逗号留在注释前
	for k, s := range seps {
		it := items[k]
		if len(it) == 0 {
			continue
		}
		last := lastTok(it[len(it)-1])
		if last != nil && len(last.trail) > 0 && len(s.t.lead) == 0 {
			s.t.trail = append(last.trail, s.t.trail...)
			last.trail = nil
		}
	}
	return items, seps
}

func lastTok(n *fnode) *ftok {
	if n.leaf() {
		return n.t
	}
	if n.close != nil {
		return n.close
	}
	if len(n.kids) > 0 {
		return lastTok(n.kids[len(n.kids)-1])
	}
	return n.open
}

// ---------- 文档 ----------

// tokDoc 输出一个记号连同它的注释。
func tokDoc(t *ftok) doc {
	if t == nil {
		return nil
	}
	if len(t.lead) == 0 && len(t.trail) == 0 {
		return text(t.out)
	}
	parts := dCat{}
	for _, c := range t.lead {
		parts = append(parts, text(c.txt), hard)
	}
	parts = append(parts, text(t.out))
	for _, c := range t.trail {
		parts = append(parts, text(" "+c.txt))
		if c.line {
			parts = append(parts, hard)
		}
	}
	return parts
}

func kwDoc(nodes []*fnode) doc {
	parts := dCat{}
	for i, n := range nodes {
		if i > 0 {
			parts = append(parts, text(" "))
		}
		parts = append(parts, tokDoc(n.t))
	}
	return parts
}

// stmtDoc 排一条（子）语句。top 为真时子句之间强制换行，子查询里用软换行（短的子查询排一行）。
func (f *sqlFmt) stmtDoc(nodes []*fnode, top bool) doc {
	if len(nodes) == 0 {
		return nil
	}
	if nodes[0].word("CREATE") {
		if d := f.createTableDoc(nodes); d != nil {
			return d
		}
	}
	if nodes[0].word("ALTER") && len(nodes) > 1 && nodes[1].word("TABLE") {
		return f.alterTableDoc(nodes)
	}
	return f.clausesDoc(splitClauses(nodes), top)
}

func (f *sqlFmt) clausesDoc(cls []clause, top bool) doc {
	parts := dCat{}
	for i, c := range cls {
		if i > 0 {
			prev := cls[i-1]
			switch {
			case c.name == "OFFSET" && prev.name == "LIMIT":
				parts = append(parts, text(" "))
			case prev.name == "" && len(prev.body) > 0 && prev.body[0].leaf() && explainFirst[prev.body[0].t.up]:
				parts = append(parts, text(" "))
			case top:
				parts = append(parts, hard)
			default:
				parts = append(parts, line)
			}
		}
		parts = append(parts, f.clauseDoc(c))
	}
	return parts
}

func (f *sqlFmt) clauseDoc(c clause) doc {
	if c.name == "" {
		return f.exprDoc(c.body, ectx{normOps: false})
	}
	kw := kwDoc(c.kw)
	body := c.body
	if len(body) == 0 {
		return kw
	}
	switch {
	case c.name == "WITH" || c.name == "WITH RECURSIVE":
		items, seps := splitTop(body, ",")
		parts := dCat{kw, text(" ")}
		for k, it := range items {
			if k > 0 {
				parts = append(parts, tokDoc(seps[k-1].t), hard)
			}
			parts = append(parts, f.exprDoc(it, ectx{normOps: true}))
		}
		return parts
	case c.name == "WHERE" || c.name == "HAVING":
		return group(cat(kw, text(" "), f.exprDoc(body, ectx{normOps: true, cond: true, condNest: f.ind})))
	case isJoin(c.name):
		return group(cat(kw, text(" "), f.exprDoc(body, ectx{normOps: true, cond: true, condNest: f.ind})))
	case listClauses[c.name]:
		head := dCat{kw}
		if c.name == "SELECT" {
			// DISTINCT 等修饰词跟在 SELECT 后面；PG 的 DISTINCT ON (…) 一起
			for len(body) > 0 && body[0].leaf() && body[0].t.k == kWord && selectMods[body[0].t.up] {
				head = append(head, text(" "), tokDoc(body[0].t))
				if body[0].t.up == "DISTINCT" && len(body) > 2 && body[1].word("ON") && !body[2].leaf() {
					head = append(head, text(" "), tokDoc(body[1].t), text(" "), f.groupDoc(body[2], ectx{normOps: true}))
					body = body[3:]
					continue
				}
				body = body[1:]
			}
			if len(body) == 0 {
				return head
			}
		}
		items, seps := splitTop(body, ",")
		docs := make([]doc, 0, len(items)*2)
		for k, it := range items {
			if k > 0 {
				docs = append(docs, tokDoc(seps[k-1].t), line)
			}
			docs = append(docs, f.exprDoc(it, ectx{normOps: true}))
		}
		return group(cat(head, text(" "), align(dCat(docs))))
	}
	return group(cat(kw, text(" "), f.exprDoc(body, ectx{normOps: true})))
}

// createTableDoc 排 CREATE TABLE：列与约束每项一行，表选项跟在右括号后面，AS SELECT 另起子句。
func (f *sqlFmt) createTableDoc(nodes []*fnode) doc {
	ti := -1
	for i, n := range nodes {
		if !n.leaf() {
			break
		}
		if n.word("TABLE") {
			ti = i
			break
		}
		if n.word("VIEW") || n.word("AS") {
			return nil
		}
	}
	if ti < 0 {
		return nil
	}
	gi := -1
	for i := ti + 1; i < len(nodes); i++ {
		n := nodes[i]
		if !n.leaf() {
			if n.open.txt == "(" {
				gi = i
			}
			break
		}
		if n.word("AS") || n.word("LIKE") || n.word("SELECT") {
			break
		}
	}
	if gi < 0 {
		return nil
	}
	g := nodes[gi]
	if len(g.kids) > 0 && (g.kids[0].word("SELECT") || g.kids[0].word("WITH")) {
		return nil
	}
	header := f.exprDoc(nodes[:gi], ectx{})
	items, seps := splitTop(g.kids, ",")
	defs := dCat{}
	for k, it := range items {
		if k > 0 {
			defs = append(defs, tokDoc(seps[k-1].t), hard)
		} else {
			defs = append(defs, hard)
		}
		defs = append(defs, f.exprDoc(it, ectx{normOps: true}))
	}
	parts := dCat{header, text(" "), tokDoc(g.open), nest(f.ind, defs), hard}
	if g.close != nil {
		parts = append(parts, tokDoc(g.close))
	}
	tail := nodes[gi+1:]
	if len(tail) == 0 {
		return parts
	}
	// 表选项；遇到 AS / SELECT / WITH 时后面按子句排
	split := len(tail)
	for i, n := range tail {
		if n.word("SELECT") || n.word("WITH") || (n.word("AS") && i+1 < len(tail) && (tail[i+1].word("SELECT") || tail[i+1].word("WITH") || !tail[i+1].leaf())) {
			split = i
			break
		}
	}
	if split > 0 {
		parts = append(parts, text(" "), f.exprDoc(tail[:split], ectx{}))
	}
	if split < len(tail) {
		rest := tail[split:]
		if rest[0].word("AS") {
			parts = append(parts, text(" "), tokDoc(rest[0].t))
			rest = rest[1:]
		}
		if len(rest) > 0 {
			parts = append(parts, hard, f.stmtDoc(rest, true))
		}
	}
	return parts
}

// alterTableDoc 排 ALTER TABLE：多个改动每项一行。
func (f *sqlFmt) alterTableDoc(nodes []*fnode) doc {
	i := 2
	for i < len(nodes) && (nodes[i].word("IF") || nodes[i].word("EXISTS") || nodes[i].word("ONLY")) {
		i++
	}
	// 表名：名字，或 库.表
	if i < len(nodes) && nodes[i].leaf() {
		i++
		for i+1 < len(nodes) && nodes[i].punct(".") && nodes[i+1].leaf() {
			i += 2
		}
	}
	if i >= len(nodes) {
		return f.exprDoc(nodes, ectx{})
	}
	specs, seps := splitTop(nodes[i:], ",")
	if len(specs) < 2 {
		return f.exprDoc(nodes, ectx{normOps: true})
	}
	body := dCat{}
	for k, it := range specs {
		if k > 0 {
			body = append(body, tokDoc(seps[k-1].t))
		}
		body = append(body, hard, f.exprDoc(it, ectx{normOps: true}))
	}
	return cat(f.exprDoc(nodes[:i], ectx{}), nest(f.ind, body))
}

// ectx 是表达式排版的上下文。
type ectx struct {
	normOps  bool // 运算符两边统一加空格
	cond     bool // 条件：顶层 AND / OR 前可以换行
	condNest int  // 条件换行时的缩进
}

var normOps = map[string]bool{"=": true, "<>": true, "!=": true, "<": true, ">": true, "<=": true, ">=": true, "<=>": true,
	"+": true, "-": true, "*": true, "/": true, "%": true, "||": true, "&&": true, "&": true, "|": true, "^": true,
	"<<": true, ">>": true, ":=": true, "==": true, "~": true, "!~": true, "~*": true, "!~*": true}

var literalKW = wordSet(`NULL TRUE FALSE END CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP LOCALTIME LOCALTIMESTAMP CURRENT_USER
SESSION_USER USER UNKNOWN DEFAULT`)

// operand 判断记号是否是一个操作数的结尾（决定后面的 - * 是二元还是一元）。
func operand(t *ftok) bool {
	switch t.k {
	case kWord:
		return t.cls != wcKeyword || literalKW[t.up]
	case kQIdent, kString, kNumber, kVar:
		return true
	case kPunct:
		return t.txt == ")" || t.txt == "]"
	}
	return false
}

// exprDoc 排一段表达式（同一层的节点）：按原文与规则决定空格，括号组递归，CASE 与条件可以换行。
func (f *sqlFmt) exprDoc(nodes []*fnode, c ectx) doc {
	parts := dCat{}
	var prev *ftok       // 上一个输出的记号
	prevOperand := false // 上一个元素是操作数
	prevUnary := false   // 上一个记号是一元运算符
	between := 0         // 还没遇到配对 AND 的 BETWEEN 个数
	for i := 0; i < len(nodes); i++ {
		n := nodes[i]
		if !n.leaf() {
			sp := f.spaceBeforeGroup(prev, n.open, prevOperand)
			if sp != "" {
				parts = append(parts, text(sp))
			}
			parts = append(parts, f.groupDoc(n, c))
			prev, prevOperand, prevUnary = n.close, true, false
			if prev == nil {
				prev = n.open
			}
			continue
		}
		t := n.t
		if t.k == kWord && t.up == "CASE" {
			j := matchEnd(nodes, i)
			if j > i {
				if prev != nil {
					parts = append(parts, text(f.space(prev, t, prevOperand, prevUnary, c)))
				}
				parts = append(parts, f.caseDoc(nodes[i:j+1], c))
				prev, prevOperand, prevUnary = nodes[j].t, true, false
				i = j
				continue
			}
		}
		if t.k == kWord && t.up == "BETWEEN" {
			between++
		}
		if c.cond && t.k == kWord && (t.up == "AND" || t.up == "OR") && prev != nil {
			if t.up == "AND" && between > 0 {
				between--
			} else {
				parts = append(parts, nest(c.condNest, line), tokDoc(t))
				prev, prevOperand, prevUnary = t, false, false
				continue
			}
		}
		unary := false
		if t.k == kOp && !prevOperand {
			if t.txt == "*" {
				// SELECT *、t.*、COUNT(*) 里的 * 是通配符
				if prev != nil {
					parts = append(parts, text(f.space(prev, t, prevOperand, prevUnary, c)))
				}
				parts = append(parts, tokDoc(t))
				prev, prevOperand, prevUnary = t, true, false
				continue
			}
			unary = true
		}
		if prev != nil {
			parts = append(parts, text(f.space(prev, t, prevOperand, prevUnary, c)))
		}
		parts = append(parts, tokDoc(t))
		prev = t
		prevUnary = unary
		if t.k == kOp {
			prevOperand = false
		} else {
			prevOperand = operand(t)
		}
	}
	return parts
}

// space 决定两个相邻记号之间的空白（"" 或 " "）。
func (f *sqlFmt) space(prev, cur *ftok, prevOperand, prevUnary bool, c ectx) string {
	pt, ct := prev.txt, cur.txt
	isP := func(t *ftok, s string) bool { return t.k == kPunct && t.txt == s }
	switch {
	case isP(cur, ",") || isP(cur, ";"):
		return ""
	case isP(prev, ","):
		return " "
	case isP(cur, ")") || isP(cur, "]"):
		return ""
	case isP(prev, "(") || isP(prev, "["):
		return ""
	case isP(cur, ".") || isP(prev, "."):
		return ""
	case ct == "::" || pt == "::":
		return ""
	}
	if prev.k == kOp && cur.k == kOp {
		return " " // 两个运算符之间总留空格，避免拼成 -- /* <> 这类新记号
	}
	if !c.normOps && (cur.k == kOp || prev.k == kOp) {
		return spaceIf(cur.sp) // 表选项、语句头（ENGINE=InnoDB、DEFINER=…）保持原样
	}
	if cur.k == kOp {
		if !prevOperand {
			if prev.k == kWord || prev.k == kPunct {
				return " "
			}
			return spaceIf(cur.sp)
		}
		if c.normOps && normOps[ct] {
			return " "
		}
		return spaceIf(cur.sp)
	}
	if prev.k == kOp {
		if prevUnary {
			return ""
		}
		if c.normOps && normOps[pt] {
			return " "
		}
		return spaceIf(cur.sp)
	}
	if cur.k == kWord && (isP(prev, ")") || isP(prev, "]") || prev.k == kString || prev.k == kNumber || prev.k == kQIdent) {
		return " "
	}
	if prev.k == kWord && prev.cls == wcKeyword && (cur.k == kNumber || cur.k == kQIdent || cur.k == kWord) {
		return " "
	}
	return spaceIf(cur.sp)
}

func spaceIf(b bool) string {
	if b {
		return " "
	}
	return ""
}

func (f *sqlFmt) spaceBeforeGroup(prev, open *ftok, prevOperand bool) string {
	if prev == nil {
		return ""
	}
	switch {
	case prev.k == kPunct && (prev.txt == "(" || prev.txt == "[" || prev.txt == "."):
		return ""
	case prev.k == kPunct && prev.txt == ",":
		return " "
	case prev.k == kOp:
		if prev.txt == "::" {
			return ""
		}
		return " "
	case open.txt == "[":
		return spaceIf(open.sp) // ARRAY[…]、a[1] 保持原样
	case prev.k == kWord && prev.cls == wcKeyword && (structuralKW[prev.up] || open.sp):
		// IN (…)、EXISTS (…)、VALUES (…)、AS (…) 加空格；ROLLUP(…)、CUBE(…) 这类原样
		return " "
	}
	return spaceIf(open.sp)
}

// groupDoc 排括号组：子查询缩进成块，其他按逗号分项（短的排一行，长的对齐折行）。
func (f *sqlFmt) groupDoc(n *fnode, c ectx) doc {
	open := tokDoc(n.open)
	var closeD doc = text("")
	if n.close != nil {
		closeD = tokDoc(n.close)
	}
	if len(n.kids) == 0 {
		return cat(open, closeD)
	}
	if isSubquery(n) {
		return group(cat(open, nest(f.ind, cat(softline, f.stmtDoc(n.kids, false))), softline, closeD))
	}
	items, seps := splitTop(n.kids, ",")
	if len(items) == 1 {
		inner := ectx{normOps: c.normOps, cond: true, condNest: 0}
		return group(cat(open, align(f.exprDoc(items[0], inner)), closeD))
	}
	docs := make([]doc, len(items))
	for k, it := range items {
		docs[k] = f.exprDoc(it, ectx{normOps: true})
	}
	// 分隔符带注释时逐项处理
	sepDocs := make([]doc, len(seps))
	plain := true
	for k, s := range seps {
		sepDocs[k] = tokDoc(s.t)
		if len(s.t.lead) > 0 || len(s.t.trail) > 0 {
			plain = false
		}
	}
	if plain {
		return group(cat(open, align(dFill{items: docs, sep: cat(text(","), line)}), closeD))
	}
	parts := dCat{}
	for k, d := range docs {
		if k > 0 {
			parts = append(parts, sepDocs[k-1], line)
		}
		parts = append(parts, d)
	}
	return group(cat(open, align(parts), closeD))
}

func isSubquery(n *fnode) bool {
	if n.open == nil || n.open.txt != "(" || len(n.kids) == 0 {
		return false
	}
	k := n.kids[0]
	if k.leaf() {
		return k.word("SELECT") || k.word("WITH") || k.word("VALUES") || k.word("TABLE")
	}
	return isSubquery(k)
}

// matchEnd 找与 nodes[i]（CASE）配对的 END（同一层，考虑嵌套的 CASE）。
func matchEnd(nodes []*fnode, i int) int {
	depth := 0
	for j := i; j < len(nodes); j++ {
		if nodes[j].word("CASE") {
			depth++
		} else if nodes[j].word("END") {
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// caseDoc 排 CASE … END：放得下排一行，否则 WHEN / ELSE 各占一行、END 与 CASE 对齐。
func (f *sqlFmt) caseDoc(nodes []*fnode, c ectx) doc {
	// nodes[0] 是 CASE，最后一个是 END
	inner := nodes[1 : len(nodes)-1]
	var branches [][]*fnode
	var operand []*fnode
	cur := -1
	for j := 0; j < len(inner); j++ {
		n := inner[j]
		if n.word("CASE") {
			e := matchEnd(inner, j)
			if e > j {
				if cur < 0 {
					operand = append(operand, inner[j:e+1]...)
				} else {
					branches[cur] = append(branches[cur], inner[j:e+1]...)
				}
				j = e
				continue
			}
		}
		if n.word("WHEN") || n.word("ELSE") {
			branches = append(branches, nil)
			cur = len(branches) - 1
		}
		if cur < 0 {
			operand = append(operand, n)
		} else {
			branches[cur] = append(branches[cur], n)
		}
	}
	head := dCat{tokDoc(nodes[0].t)}
	if len(operand) > 0 {
		head = append(head, text(" "), f.exprDoc(operand, ectx{normOps: true}))
	}
	body := dCat{}
	for _, b := range branches {
		body = append(body, line, f.exprDoc(b, ectx{normOps: true}))
	}
	return group(cat(head, nest(f.ind, body), line, tokDoc(nodes[len(nodes)-1].t)))
}
