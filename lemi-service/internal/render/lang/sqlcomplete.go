package lang

import (
	"regexp"
	"strings"
)

// SQL 补全与参数提示。规则对齐网页版（@codemirror/lang-sql 的 schemaCompletionSource + keywordCompletionSource）：
// 「表.」「别名.」后给该表的列；其余位置给别名、表、列、关键字（大写）、函数，并按上下文排序：
// FROM / JOIN / UPDATE / INTO / TABLE 后表优先；语句开头只给语句关键字；表达式位置给本语句引用到的表的列。
// 字符串与注释里不补全；需要引号的名字按方言加引号（MySQL 反引号，其余双引号）。

var tableCtxKW = wordSet(`FROM JOIN UPDATE INTO TABLE DESCRIBE TRUNCATE STRAIGHT_JOIN REFERENCES`)

var fromEnd = wordSet(`WHERE GROUP ORDER HAVING LIMIT OFFSET UNION INTERSECT EXCEPT SET ON USING VALUES SELECT WINDOW
RETURNING FOR LOCK INTO FETCH QUALIFY`)

var stmtKeywords = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "CREATE", "ALTER", "DROP", "SHOW", "EXPLAIN",
	"DESCRIBE", "SET", "USE", "BEGIN", "START", "COMMIT", "ROLLBACK", "TRUNCATE", "GRANT", "REVOKE", "CALL", "REPLACE",
	"ANALYZE", "VALUES", "TABLE", "PRAGMA", "VACUUM", "COPY", "LOCK", "UNLOCK", "OPTIMIZE", "COMMENT", "MERGE", "DO",
	"DECLARE", "PREPARE", "EXECUTE", "DEALLOCATE", "RENAME", "LISTEN", "NOTIFY", "REINDEX", "ATTACH", "DETACH", "SAVEPOINT",
	"RELEASE", "KILL", "FLUSH", "CHECKPOINT", "CLUSTER", "LOAD", "HANDLER", "XA"}

var plainIdentCI = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*$`)
var plainIdentLower = regexp.MustCompile(`^[a-z_][a-z_0-9$]*$`)

// quoteName 需要时给名字加引号：MySQL 反引号；PG 名字含大写或特殊字符要双引号；SQLite 双引号。保留字也加引号。
func quoteName(name string, d dialect) string {
	w := words(d)
	plain := false
	switch d {
	case dPostgres:
		plain = plainIdentLower.MatchString(name)
	default:
		plain = plainIdentCI.MatchString(name)
	}
	if plain && !w.reserved[strings.ToUpper(name)] {
		return name
	}
	q := "\""
	if d == dMySQL {
		q = "`"
	}
	return q + strings.ReplaceAll(name, q, q+q) + q
}

// sqlStmtRange 返回光标所在语句的记号下标范围 [a, b)：上一个分隔符之后到下一个分隔符之前。
func sqlStmtRange(toks []stok, pos int) (int, int) {
	a, b := 0, len(toks)
	for i, t := range toks {
		if t.k == kDelim {
			if t.e <= pos {
				a = i + 1
			} else if t.s >= pos {
				b = i
				break
			}
		}
	}
	return a, b
}

type sqlRef struct {
	table string // 表名（最后一段）
	alias string
}

// sqlRefs 从语句的记号里找 FROM / JOIN / UPDATE / INTO 引用的表与别名，以及 WITH 定义的名字。
func sqlRefs(src string, toks []stok, d dialect) ([]sqlRef, []string) {
	w := words(d)
	var sig []stok
	for _, t := range toks {
		if t.sig() {
			sig = append(sig, t)
		}
	}
	txt := func(i int) string { return src[sig[i].s:sig[i].e] }
	up := func(i int) string {
		if i < len(sig) && sig[i].k == kWord {
			return strings.ToUpper(txt(i))
		}
		return ""
	}
	name := func(i int) string {
		t := sig[i]
		s := txt(i)
		if t.k == kQIdent && len(s) >= 2 {
			return s[1 : len(s)-1]
		}
		return s
	}
	isName := func(i int) bool {
		if i >= len(sig) {
			return false
		}
		if sig[i].k == kQIdent {
			return true
		}
		return sig[i].k == kWord && !w.reserved[up(i)] && !fromEnd[up(i)]
	}
	var refs []sqlRef
	var ctes []string
	depthOf := make([]int, len(sig))
	depth := 0
	for i := range sig {
		if sig[i].k == kPunct && txt(i) == ")" {
			depth--
		}
		depthOf[i] = depth
		if sig[i].k == kPunct && txt(i) == "(" {
			depth++
		}
	}
	for i := 0; i < len(sig); i++ {
		u := up(i)
		// WITH name AS (…) / , name AS (…)
		if (u == "WITH" || u == "RECURSIVE" || (sig[i].k == kPunct && txt(i) == ",")) && isName(i+1) && up(i+2) == "AS" {
			ctes = append(ctes, name(i+1))
		}
		if !(u == "FROM" || u == "JOIN" || u == "UPDATE" || u == "INTO" || u == "STRAIGHT_JOIN") {
			continue
		}
		j := i + 1
		for {
			if j < len(sig) && (up(j) == "LATERAL" || up(j) == "ONLY") {
				j++
			}
			if j >= len(sig) {
				break
			}
			ref := sqlRef{}
			if sig[j].k == kPunct && txt(j) == "(" {
				// 派生表：跳过括号
				d0 := depthOf[j]
				j++
				for j < len(sig) && !(sig[j].k == kPunct && txt(j) == ")" && depthOf[j] == d0) {
					j++
				}
				j++
			} else if isName(j) {
				ref.table = name(j)
				j++
				for j+1 < len(sig) && sig[j].k == kPunct && txt(j) == "." && (sig[j+1].k == kWord || sig[j+1].k == kQIdent) {
					ref.table = name(j + 1)
					j += 2
				}
			} else {
				break
			}
			if up(j) == "AS" && isName(j+1) {
				ref.alias = name(j + 1)
				j += 2
			} else if isName(j) {
				ref.alias = name(j)
				j++
			}
			if ref.table != "" || ref.alias != "" {
				refs = append(refs, ref)
			}
			if u == "FROM" && j < len(sig) && sig[j].k == kPunct && txt(j) == "," {
				j++
				continue
			}
			break
		}
	}
	return refs, ctes
}

func sqlComplete(src string, pos int, d dialect, schema map[string]any, explicit bool) compResult {
	if pos > len(src) {
		pos = len(src)
	}
	r := compResult{from: pos, to: pos}
	toks := lexSQL(src, d)
	a, b := sqlStmtRange(toks, pos)
	stmt := toks[a:b]
	// 光标所在的记号
	ci := -1
	for i, t := range stmt {
		if t.s < pos && pos <= t.e {
			ci = i
			break
		}
	}
	quote := ""
	var before int // 光标所在词之前的记号下标（用来找上下文）
	if ci >= 0 {
		t := stmt[ci]
		switch t.k {
		case kLineComment, kCondOpen:
			return r
		case kBlockComment:
			if pos < t.e || t.e-t.s < 4 || !strings.HasSuffix(src[t.s:t.e], "*/") {
				return r
			}
			ci = -1
		case kString:
			if pos < t.e || !closedQuote(src[t.s:t.e]) {
				return r
			}
			ci = -1
		case kWord:
			r.from, r.prefix = t.s, src[t.s:pos]
		case kQIdent:
			quote = src[t.s : t.s+1]
			r.from, r.prefix = t.s, src[t.s+1:pos]
			if pos == t.e-1 && t.e-t.s >= 2 {
				r.to = t.e
			}
			if pos == t.e && closedQuote(src[t.s:t.e]) {
				r.prefix = src[t.s+1 : t.e-1]
				r.to = t.e
			}
		case kPunct:
			if src[t.s:t.e] != "." {
				ci = -1
			}
		default:
			ci = -1
		}
	}
	// 上下文：光标所在词之前的有效记号
	before = -1
	limit := len(stmt)
	if ci >= 0 {
		limit = ci
		if stmt[ci].k == kPunct { // 光标紧跟在点号后
			limit = ci + 1
		}
	}
	for i := limit - 1; i >= 0; i-- {
		if stmt[i].e <= pos && stmt[i].sig() {
			before = i
			break
		}
	}
	if ci < 0 && !explicit {
		return r
	}
	// 父级：表.列 / 别名.列 / 库.表.列
	var parents []string
	k := before
	for k >= 0 && stmt[k].k == kPunct && src[stmt[k].s:stmt[k].e] == "." {
		p := k - 1
		for p >= 0 && !stmt[p].sig() {
			p--
		}
		if p < 0 || (stmt[p].k != kWord && stmt[p].k != kQIdent) {
			break
		}
		s := src[stmt[p].s:stmt[p].e]
		if stmt[p].k == kQIdent && len(s) >= 2 {
			s = s[1 : len(s)-1]
		}
		parents = append([]string{s}, parents...)
		k = p - 1
		for k >= 0 && !stmt[k].sig() {
			k--
		}
	}
	tables := schemaMap(schema, "tables")
	refs, ctes := sqlRefs(src, stmt, d)
	if quote != "" && ci >= 0 && !closedQuote(src[stmt[ci].s:stmt[ci].e]) {
		// 没闭合的引号会吞掉后面的 FROM：在光标处补上引号再找表与别名
		closeQ := quote
		if closeQ == "[" {
			closeQ = "]"
		}
		src2 := src[:pos] + closeQ + src[pos:]
		toks2 := lexSQL(src2, d)
		a2, b2 := sqlStmtRange(toks2, pos)
		refs, ctes = sqlRefs(src2, toks2[a2:b2], d)
	}
	w := words(d)
	addName := func(name, kind, detail string, group int) {
		ins := quoteName(name, d)
		if quote != "" {
			q := quote
			closeQ := q
			if q == "[" {
				closeQ = "]"
			}
			ins = q + name + closeQ
		}
		r.add(name, kind, detail, ins, group)
	}
	if len(parents) > 0 {
		target := parents[len(parents)-1]
		for _, ref := range refs {
			if ref.alias != "" && strings.EqualFold(ref.alias, target) && ref.table != "" {
				target = ref.table
				break
			}
		}
		if cols, tname, ok := lookupFold(tables, target); ok {
			for _, c := range cols {
				addName(c, KColumn, tname, 0)
			}
		} else if len(parents) == 1 {
			// 可能是库名 / 模式名：给表
			for _, t := range sortedKeys(tables) {
				addName(t, KTable, "", 0)
			}
		}
		return r
	}
	prevUp := ""
	prevPunct := ""
	if before >= 0 {
		t := stmt[before]
		if t.k == kWord {
			prevUp = strings.ToUpper(src[t.s:t.e])
		} else if t.k == kPunct {
			prevPunct = src[t.s:t.e]
		}
	}
	inFrom := false
	for i := before; i >= 0; i-- {
		t := stmt[i]
		if t.k != kWord {
			continue
		}
		u := strings.ToUpper(src[t.s:t.e])
		if u == "FROM" || u == "JOIN" {
			inFrom = true
			break
		}
		if fromEnd[u] {
			break
		}
	}
	tableCtx := tableCtxKW[prevUp] || (prevPunct == "," && inFrom)
	stmtStart := before < 0
	if quote != "" {
		// 引号里只给名字
		if tableCtx {
			for _, t := range sortedKeys(tables) {
				addName(t, KTable, "", 0)
			}
			return r
		}
		for _, ref := range refs {
			if cols, tname, ok := lookupFold(tables, ref.table); ok {
				for _, c := range cols {
					addName(c, KColumn, tname, 0)
				}
			}
		}
		for _, t := range sortedKeys(tables) {
			addName(t, KTable, "", 1)
		}
		return r
	}
	switch {
	case stmtStart:
		for _, k := range stmtKeywords {
			if w.keywords[k] || k == "PRAGMA" && d == dSQLite || k == "VALUES" || k == "TABLE" {
				r.add(k, KKeyword, "", "", 0)
			}
		}
		for _, k := range w.kwList {
			r.add(k, KKeyword, "", "", 1)
		}
	case tableCtx:
		for _, c := range ctes {
			addName(c, KTable, "WITH", 0)
		}
		for _, t := range sortedKeys(tables) {
			addName(t, KTable, "", 0)
		}
		for _, k := range w.kwList {
			r.add(k, KKeyword, "", "", 3)
		}
	default:
		for _, ref := range refs {
			if ref.alias != "" {
				r.add(ref.alias, KAlias, ref.table, quoteName(ref.alias, d), 0)
			}
		}
		for _, ref := range refs {
			if cols, tname, ok := lookupFold(tables, ref.table); ok {
				for _, c := range cols {
					addName(c, KColumn, tname, 1)
				}
			}
		}
		for _, c := range ctes {
			addName(c, KTable, "WITH", 2)
		}
		for _, t := range sortedKeys(tables) {
			addName(t, KTable, "", 2)
		}
		for _, f := range w.fnList {
			r.add(f.Name, KFunction, f.label(), f.Name, 3)
		}
		for _, k := range w.kwList {
			r.add(k, KKeyword, "", "", 4)
		}
		for _, k := range w.typeList {
			r.add(k, KType, "", "", 5)
		}
	}
	return r
}

func closedQuote(s string) bool {
	if len(s) < 2 {
		return false
	}
	q := s[0]
	switch q {
	case '\'', '"', '`':
	case '[':
		return s[len(s)-1] == ']'
	default:
		// N'…'、E'…'、$tag$…$tag$ 等
		if i := strings.IndexAny(s, "'\"$"); i >= 0 {
			q = s[i]
			if q == '$' {
				j := strings.IndexByte(s[i+1:], '$')
				if j < 0 {
					return false
				}
				tag := s[i : i+j+2]
				return len(s) >= 2*len(tag) && strings.HasSuffix(s, tag)
			}
			s = s[i:]
		} else {
			return true
		}
	}
	if len(s) < 2 || s[len(s)-1] != q {
		return false
	}
	// 末尾引号是否被转义（双写的情况由词法保证）
	n := 0
	for i := len(s) - 2; i >= 1 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 0
}

// sqlSignature 找光标外层最近的已知函数调用，给出签名与当前参数位置。
func sqlSignature(src string, pos int, d dialect) Signature {
	if pos > len(src) {
		pos = len(src)
	}
	toks := lexSQL(src, d)
	w := words(d)
	type frame struct {
		name   string
		commas int
	}
	var stack []frame
	var prevWord string
	for _, t := range toks {
		if t.s >= pos {
			break
		}
		switch t.k {
		case kString, kLineComment, kBlockComment, kQIdent:
			if pos < t.e || (pos == t.e && t.k == kLineComment) {
				return emptySignature()
			}
		}
		if !t.sig() {
			continue
		}
		if t.e > pos {
			break
		}
		s := src[t.s:t.e]
		switch {
		case t.k == kDelim:
			stack = stack[:0]
			prevWord = ""
			continue
		case t.k == kPunct && s == "(":
			stack = append(stack, frame{name: prevWord})
		case t.k == kPunct && s == ")":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case t.k == kPunct && s == ",":
			if len(stack) > 0 {
				stack[len(stack)-1].commas++
			}
		}
		if t.k == kWord {
			prevWord = strings.ToUpper(s)
		} else {
			prevWord = ""
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		f, ok := w.funcs[stack[i].name]
		if !ok {
			continue
		}
		return makeSignature(f.label(), f.Params, stack[i].commas)
	}
	return emptySignature()
}

// makeSignature 按参数个数夹住当前位置；可变参数（...）之后都算它。
func makeSignature(label string, params []string, active int) Signature {
	ps := append([]string{}, params...)
	if len(ps) == 0 {
		return Signature{Label: label, Params: []string{}, Active: -1}
	}
	for i, p := range ps {
		if strings.Contains(p, "...") && active >= i {
			active = i
			break
		}
	}
	if active >= len(ps) {
		active = len(ps) - 1
	}
	return Signature{Label: label, Params: ps, Active: active}
}
