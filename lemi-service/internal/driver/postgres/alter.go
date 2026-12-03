package postgres

// 表结构设计器：目标结构与现有结构的差异 → DDL（docs/drivers/postgres.md §10）。
// 修改已有表时全部语句包在 BEGIN … COMMIT 里（PostgreSQL 的 DDL 是事务性的，任何一条失败整体回滚），
// CONCURRENTLY 的索引语句放在 COMMIT 之后。

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// checkFragment 用户写的类型、默认值、表达式只能是一个片段：不能带分号拼出第二条语句，不能有未闭合的引号或注释。
func checkFragment(what, s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	sts := sqlsplit.Split(s+"\n;", sqlsplit.Postgres)
	if len(sts) != 1 || !sts[0].Terminated || strings.HasPrefix(sts[0].Text, "\\") {
		return fmt.Errorf("%s里不能包含分号、未闭合的引号或注释", what)
	}
	return nil
}

var typeAliases = map[string]string{
	"int": "integer", "int4": "integer", "int8": "bigint", "int2": "smallint", "bool": "boolean", "float8": "double precision",
	"float4": "real", "float": "double precision", "decimal": "numeric", "varchar": "character varying", "char": "character", "bpchar": "character",
	"timestamptz": "timestamp with time zone", "timestamp": "timestamp without time zone", "timetz": "time with time zone",
	"time": "time without time zone", "varbit": "bit varying",
}

// normType 规范化类型写法（别名、大小写、空白），用来判断类型有没有变。
func normType(t string) string {
	t = strings.ToLower(strings.Join(strings.Fields(t), " "))
	arr := ""
	for strings.HasSuffix(t, "[]") {
		arr += "[]"
		t = strings.TrimSpace(strings.TrimSuffix(t, "[]"))
	}
	base, mod := t, ""
	if i := strings.IndexByte(t, '('); i > 0 {
		base, mod = strings.TrimSpace(t[:i]), strings.ReplaceAll(t[i:], " ", "")
	}
	suffix := ""
	for _, s := range []string{" with time zone", " without time zone"} {
		if strings.HasSuffix(mod, s) || strings.HasSuffix(base, s) {
			suffix = s
		}
	}
	if strings.HasPrefix(base, "timestamp") || strings.HasPrefix(base, "time") {
		// timestamp(3) with time zone：修饰在中间
		b := strings.TrimSuffix(strings.TrimSuffix(base, " with time zone"), " without time zone")
		m := strings.TrimSuffix(strings.TrimSuffix(mod, "withtimezone"), "withouttimezone")
		if suffix == "" {
			if strings.Contains(t, "with time zone") {
				suffix = " with time zone"
			} else if strings.Contains(t, "without time zone") {
				suffix = " without time zone"
			}
		}
		switch b {
		case "timestamptz":
			b, suffix = "timestamp", " with time zone"
		case "timetz":
			b, suffix = "time", " with time zone"
		}
		if suffix == "" {
			suffix = " without time zone"
		}
		return b + m + suffix + arr
	}
	if a, ok := typeAliases[base]; ok {
		base = a
	}
	return base + mod + arr
}

// designDefault 设计器里的默认值 → SQL（空 = 没有默认值）。
func designDefault(col *driver.ColumnDesign) string {
	if col.Default == nil {
		return ""
	}
	if col.DefaultIsExpr {
		return strings.TrimSpace(*col.Default)
	}
	if strings.EqualFold(*col.Default, "NULL") {
		return "NULL"
	}
	return QuoteString(*col.Default)
}

// infoDefault 现有列的默认值 → 与 designDefault 可比较的 SQL。
func infoDefault(col *driver.ColumnInfo) string {
	if col.Default == nil || col.Generated != "" {
		return ""
	}
	if col.DefaultIsExpr {
		return strings.TrimSpace(*col.Default)
	}
	if strings.EqualFold(*col.Default, "NULL") {
		return "NULL"
	}
	return QuoteString(*col.Default)
}

func isNextval(expr string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(expr)), "nextval(")
}

// wantIdentity 设计器的列是否要做成 identity（自增但默认值不是 nextval 序列，后者是 serial 写法）。
func wantIdentity(col *driver.ColumnDesign) (bool, string) {
	if !col.AutoIncrement || isNextval(designDefault(col)) {
		return false, ""
	}
	if col.Identity == "always" {
		return true, "ALWAYS"
	}
	return true, "BY DEFAULT"
}

func designColumnDef(col *driver.ColumnDesign) string {
	var b strings.Builder
	b.WriteString(QuoteIdent(col.Name) + " " + strings.TrimSpace(col.Type))
	if col.Collation != "" {
		b.WriteString(" COLLATE " + QuoteIdent(col.Collation))
	}
	if col.Generated != "" && col.GenerationExpr != "" {
		kind := "STORED"
		if col.Generated == "virtual" {
			kind = "VIRTUAL"
		}
		b.WriteString(" GENERATED ALWAYS AS (" + col.GenerationExpr + ") " + kind)
	} else if ok, kind := wantIdentity(col); ok {
		b.WriteString(" GENERATED " + kind + " AS IDENTITY")
	} else if d := designDefault(col); d != "" {
		b.WriteString(" DEFAULT " + d)
	}
	if !col.Nullable || col.PrimaryKey {
		b.WriteString(" NOT NULL")
	}
	return b.String()
}

func quoteList(cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = QuoteIdent(c)
	}
	return strings.Join(q, ", ")
}

// ---------- 检查约束 ----------

// checkDef 是拆开后的检查约束：括号里的表达式与跟在括号后面的约束属性。
// 设计器提交的写法有两种：只写表达式（price > 0），或完整子句（CHECK (price > 0) [NO INHERIT] [NOT VALID]，PostgreSQL 18
// 还有 NOT ENFORCED）。读回来的约束是 pg_get_constraintdef 的原文，属性已经写在括号后面，not_valid / no_inherit 标记也是 true；
// 属性取原文与标记的并集，生成时每个属性只写一次。
type checkDef struct {
	expr        string // 括号里的表达式
	noInherit   bool
	notValid    bool
	notEnforced bool
	raw         string // 以 CHECK 开头但拆不开（括号不配对、括号后面有属性以外的内容）：原样使用，由数据库报错
}

// parseCheck 拆开检查约束的写法。
func parseCheck(s string) checkDef {
	s = strings.TrimSpace(s)
	// CHECK 要是单独的词：checked = true 这类以 check 开头的列名是表达式
	if len(s) < 5 || !strings.EqualFold(s[:5], "CHECK") || (len(s) > 5 && identByte(s[5])) {
		return checkDef{expr: s}
	}
	open := skipSpaceComments(s, 5)
	if open >= len(s) || s[open] != '(' {
		return checkDef{raw: s}
	}
	end := matchParen(s, open)
	if end < 0 {
		return checkDef{raw: s}
	}
	words, ok := attrWords(s[end+1:])
	if !ok {
		return checkDef{raw: s}
	}
	d := checkDef{expr: strings.TrimSpace(s[open+1 : end])}
	for k := 0; k < len(words); k++ {
		pair := ""
		if k+1 < len(words) {
			pair = words[k] + " " + words[k+1]
		}
		switch {
		case pair == "NO INHERIT":
			d.noInherit = true
			k++
		case pair == "NOT VALID":
			d.notValid = true
			k++
		case pair == "NOT ENFORCED":
			d.notEnforced = true
			k++
		case words[k] == "ENFORCED":
		default:
			return checkDef{raw: s}
		}
	}
	return d
}

// checkOf 设计器或数据库给的检查约束 → checkDef，属性取原文与标记的并集。
func checkOf(ck driver.CheckInfo) checkDef {
	d := parseCheck(ck.Expr)
	if d.raw == "" {
		d.notValid = d.notValid || ck.NotValid
		d.noInherit = d.noInherit || ck.NoInherit
	}
	return d
}

// pending 约束还没有校验已有数据（NOT VALID）。不强制的约束（NOT ENFORCED）谈不上校验。
func (d checkDef) pending() bool { return d.notValid && !d.notEnforced }

// clause 生成检查约束子句。inCreate 为 true 时（CREATE TABLE 里）不写 NOT VALID：新表没有数据，PostgreSQL 也会忽略它。
func (d checkDef) clause(inCreate bool) string {
	if d.raw != "" {
		return d.raw
	}
	s := "CHECK (" + d.expr + ")"
	if d.noInherit {
		s += " NO INHERIT"
	}
	switch {
	case d.notEnforced:
		s += " NOT ENFORCED" // 不强制的约束本来就不校验，不再写 NOT VALID
	case d.notValid && !inCreate:
		s += " NOT VALID"
	}
	return s
}

type checkDiff int

const (
	checkChanged  checkDiff = iota // 先删后加
	checkSame                      // 不用动
	checkValidate                  // 只是要校验一条 NOT VALID 的约束：VALIDATE CONSTRAINT，不删不加
)

// compareCheck 比较现有约束 o 与设计器的目标 n：表达式按 normSQL 规范化后比较，属性按并集比较。
// 已经校验过的约束标成 NOT VALID 没有意义（NOT VALID 只影响添加时要不要检查已有数据），当作没变。
func compareCheck(o, n driver.CheckInfo) checkDiff {
	od, nd := checkOf(o), checkOf(n)
	if od.raw != "" || nd.raw != "" {
		if normSQL(o.Expr) == normSQL(n.Expr) {
			return checkSame
		}
		return checkChanged
	}
	if normSQL(od.expr) != normSQL(nd.expr) || od.noInherit != nd.noInherit || od.notEnforced != nd.notEnforced {
		return checkChanged
	}
	if od.pending() && !nd.pending() {
		return checkValidate
	}
	return checkSame
}

const (
	lexPlain   = iota
	lexQuoted  // 字符串、引号标识符、美元引号：内容原样
	lexComment // -- 行注释、/* */ 块注释（可嵌套）
)

// lexAt 从 s[i] 开始的词法单元：注释与引号内容返回整段的结束位置，其他字符返回 i+1。
func lexAt(s string, i int) (int, int) {
	n := len(s)
	c := s[i]
	switch {
	case c == '-' && i+1 < n && s[i+1] == '-':
		if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
			return i + j, lexComment
		}
		return n, lexComment
	case c == '/' && i+1 < n && s[i+1] == '*':
		depth, j := 1, i+2
		for j < n && depth > 0 {
			switch {
			case s[j] == '*' && j+1 < n && s[j+1] == '/':
				depth--
				j += 2
			case s[j] == '/' && j+1 < n && s[j+1] == '*':
				depth++
				j += 2
			default:
				j++
			}
		}
		return j, lexComment
	case c == '\'' || c == '"':
		esc := c == '\'' && i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !identByte(s[i-2]))
		return skipQuoted(s, i, c, esc), lexQuoted
	case c == '$' && (i == 0 || !identByte(s[i-1])):
		k := i + 1
		for k < n && identByte(s[k]) && s[k] != '$' && (k > i+1 || s[k] < '0' || s[k] > '9') {
			k++
		}
		if k < n && s[k] == '$' {
			tag := s[i : k+1]
			if end := strings.Index(s[k+1:], tag); end >= 0 {
				return k + 1 + end + len(tag), lexQuoted
			}
			return n, lexQuoted
		}
	}
	return i + 1, lexPlain
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func skipSpaceComments(s string, i int) int {
	for i < len(s) {
		if isSpace(s[i]) {
			i++
			continue
		}
		if j, kind := lexAt(s, i); kind == lexComment {
			i = j
			continue
		}
		break
	}
	return i
}

// matchParen s[open] 是 '('，返回与它配对的 ')' 的位置（引号、注释里的括号不算）；没有配对返回 -1。
func matchParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); {
		j, kind := lexAt(s, i)
		if kind == lexPlain {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					return i
				}
			}
		}
		i = j
	}
	return -1
}

// attrWords 括号后面的约束属性 → 大写的单词；有单词以外的内容（引号、符号）时 ok 为 false。注释忽略。
func attrWords(s string) ([]string, bool) {
	var words []string
	for i := 0; i < len(s); {
		j, kind := lexAt(s, i)
		c := s[i]
		switch {
		case kind == lexComment || isSpace(c):
		case kind == lexQuoted:
			return nil, false
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
			for j = i; j < len(s) && identByte(s[j]); j++ {
			}
			words = append(words, strings.ToUpper(s[i:j]))
		default:
			return nil, false
		}
		i = j
	}
	return words, true
}

// normSQL 规范化 SQL 片段用于比较：引号外的字母转小写、空白合并、括号两侧留空格、去掉注释；
// 字符串、引号标识符、美元引号里的内容原样保留（大小写、空白的变化都算改动）。
func normSQL(s string) string {
	var b strings.Builder
	space := false
	emit := func(t string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(t)
	}
	for i := 0; i < len(s); {
		j, kind := lexAt(s, i)
		c := s[i]
		switch {
		case kind == lexComment || isSpace(c):
			space = true
		case kind == lexQuoted:
			emit(s[i:j])
		case c == '(' || c == ')':
			space = true
			emit(string(c))
			space = true
		default:
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			emit(string(c))
		}
		i = j
	}
	return b.String()
}

// ---------- 索引 ----------

// indexMethods 设计器的索引类型 → USING 后面的方法名（"" = 默认的 btree）。SPATIAL 是 MySQL 的写法，对应 gist。
var indexMethods = map[string]string{"": "", "BTREE": "", "HASH": "hash", "GIN": "gin", "GIST": "gist", "BRIN": "brin", "SPGIST": "spgist", "SPATIAL": "gist"}

var reMethodName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ixLabel 错误信息里称呼索引：有名字用名字，新索引没起名时用列。
func ixLabel(ix *driver.IndexInfo) string {
	if ix.Name != "" {
		return ix.Name
	}
	if len(ix.Columns) > 0 {
		return "（" + strings.Join(ix.Columns, ", ") + "）"
	}
	return "（未命名）"
}

// indexMethod 设计器给的索引 → USING 后面的方法名，并检查这个方法能不能用在这个索引上。
// PostgreSQL 只有 B-tree 支持唯一（主键、唯一约束建出的索引也都是 B-tree）；唯一索引或主键选了别的方法时，
// 生成预览就拒绝，不等到执行才由数据库报错。
func indexMethod(ix *driver.IndexInfo) (string, error) {
	t := strings.TrimSpace(ix.Type)
	method, ok := indexMethods[strings.ToUpper(t)]
	if !ok {
		if strings.EqualFold(t, "FULLTEXT") {
			return "", fmt.Errorf("索引 %s：PostgreSQL 没有 FULLTEXT 索引，请用 GIN 索引配合 to_tsvector 表达式", ixLabel(ix))
		}
		if !reMethodName.MatchString(t) {
			return "", fmt.Errorf("索引 %s 的方法不正确：%s", ixLabel(ix), t)
		}
		method = strings.ToLower(t)
	}
	if method != "" && ix.Primary {
		return "", fmt.Errorf("主键 %s 不能用 %s 方法：PostgreSQL 的主键只能是 B-tree 索引", ixLabel(ix), strings.ToUpper(t))
	}
	if method != "" && ix.Unique {
		return "", fmt.Errorf("唯一索引 %s 不能用 %s 方法：PostgreSQL 只有 B-tree 索引支持唯一。请把方法改成 B-tree，或者取消「唯一」",
			ixLabel(ix), strings.ToUpper(t))
	}
	return method, nil
}

// createIndexSQL 新索引（设计器给的）。
func createIndexSQL(tbl string, ix *driver.IndexInfo, concurrently bool) (string, error) {
	if ix.Definition != "" && len(ix.Columns) > 0 && strings.Contains(strings.Join(ix.Columns, ","), "(表达式)") {
		// 锁定的表达式索引只能原样保留
		return ix.Definition, nil
	}
	method, err := indexMethod(ix)
	if err != nil {
		return "", err
	}
	if len(ix.Columns) == 0 {
		return "", fmt.Errorf("索引 %s 没有列", ix.Name)
	}
	s := "CREATE "
	if ix.Unique {
		s += "UNIQUE "
	}
	s += "INDEX "
	if concurrently {
		s += "CONCURRENTLY "
	}
	if ix.Name != "" {
		s += QuoteIdent(ix.Name) + " "
	}
	s += "ON " + tbl
	if method != "" {
		s += " USING " + method
	}
	s += " (" + quoteList(ix.Columns) + ")"
	if len(ix.Include) > 0 {
		s += " INCLUDE (" + quoteList(ix.Include) + ")"
	}
	if ix.Where != "" {
		if err := checkFragment("索引条件", ix.Where); err != nil {
			return "", err
		}
		s += " WHERE " + ix.Where
	}
	return s, nil
}

func indexSame(o, n driver.IndexInfo) bool {
	if n.Definition != "" && n.Definition == o.Definition {
		return true
	}
	if o.Unique != n.Unique || strings.Join(o.Columns, "\x00") != strings.Join(n.Columns, "\x00") ||
		strings.Join(o.Include, "\x00") != strings.Join(n.Include, "\x00") || strings.TrimSpace(o.Where) != strings.TrimSpace(n.Where) {
		return false
	}
	om, nm := indexMethods[strings.ToUpper(o.Type)], indexMethods[strings.ToUpper(n.Type)]
	return n.Type == "" || om == nm
}

func fkSQL(tbl, schema string, fk *driver.ForeignKeyInfo) string {
	s := "ALTER TABLE " + tbl + " ADD "
	if fk.Name != "" {
		s += "CONSTRAINT " + QuoteIdent(fk.Name) + " "
	}
	ref := fk.RefDB
	if ref == "" {
		ref = schema
	}
	s += "FOREIGN KEY (" + quoteList(fk.Columns) + ") REFERENCES " + QuoteIdent(ref) + "." + QuoteIdent(fk.RefTable) + " (" + quoteList(fk.RefColumns) + ")"
	if a := strings.ToUpper(strings.TrimSpace(fk.OnDelete)); a != "" && a != "NO ACTION" {
		s += " ON DELETE " + a
	}
	if a := strings.ToUpper(strings.TrimSpace(fk.OnUpdate)); a != "" && a != "NO ACTION" {
		s += " ON UPDATE " + a
	}
	if fk.Deferrable {
		s += " DEFERRABLE"
	}
	return s
}

func fkSame(o, n driver.ForeignKeyInfo, schema string) bool {
	norm := func(a string) string {
		a = strings.ToUpper(strings.TrimSpace(a))
		if a == "" {
			return "NO ACTION"
		}
		return a
	}
	rdb := func(x string) string {
		if x == "" {
			return schema
		}
		return x
	}
	return strings.Join(o.Columns, "\x00") == strings.Join(n.Columns, "\x00") && rdb(o.RefDB) == rdb(n.RefDB) && o.RefTable == n.RefTable &&
		strings.Join(o.RefColumns, "\x00") == strings.Join(n.RefColumns, "\x00") && norm(o.OnDelete) == norm(n.OnDelete) && norm(o.OnUpdate) == norm(n.OnUpdate)
}

var fkActionOK = map[string]bool{"": true, "NO ACTION": true, "RESTRICT": true, "CASCADE": true, "SET NULL": true, "SET DEFAULT": true}

// AlterSQL 按表结构设计器的目标结构生成 DDL。old 为 nil 时生成 CREATE TABLE。
func (c *Conn) AlterSQL(ctx context.Context, schema string, old *driver.TableInfo, next *driver.TableDesign) ([]string, error) {
	if strings.TrimSpace(next.Name) == "" {
		return nil, errors.New("请填写表名")
	}
	if len(next.Columns) == 0 {
		return nil, errors.New("表至少要有一列")
	}
	seen := map[string]bool{}
	for i := range next.Columns {
		col := &next.Columns[i]
		n := strings.TrimSpace(col.Name)
		if n == "" {
			return nil, errors.New("列名不能为空")
		}
		if seen[n] {
			return nil, fmt.Errorf("列名重复：%s", n)
		}
		seen[n] = true
		if strings.TrimSpace(col.Type) == "" {
			return nil, fmt.Errorf("列 %s：请填写类型", n)
		}
		for what, frag := range map[string]string{"类型": col.Type, "生成表达式": col.GenerationExpr, "USING 表达式": col.Using} {
			if err := checkFragment("列 "+n+" 的"+what, frag); err != nil {
				return nil, err
			}
		}
		if col.Default != nil && col.DefaultIsExpr {
			if err := checkFragment("列 "+n+" 的默认值", *col.Default); err != nil {
				return nil, err
			}
		}
	}
	for _, fk := range next.ForeignKeys {
		if !fkActionOK[strings.ToUpper(strings.TrimSpace(fk.OnDelete))] || !fkActionOK[strings.ToUpper(strings.TrimSpace(fk.OnUpdate))] {
			return nil, fmt.Errorf("外键 %s 的动作不正确", fk.Name)
		}
		if len(fk.Columns) == 0 || len(fk.Columns) != len(fk.RefColumns) || fk.RefTable == "" {
			return nil, fmt.Errorf("外键 %s 的列不完整", fk.Name)
		}
	}
	for _, ck := range next.Checks {
		if err := checkFragment("检查约束 "+ck.Name, ck.Expr); err != nil {
			return nil, err
		}
	}
	// 唯一索引、主键配了 B-tree 以外的方法：生成预览时就拒绝
	for i := range next.Indexes {
		if _, err := indexMethod(&next.Indexes[i]); err != nil {
			return nil, err
		}
	}
	var newPK []string
	for _, col := range next.Columns {
		if col.PrimaryKey {
			newPK = append(newPK, col.Name)
		}
	}
	for _, ix := range next.Indexes {
		if ix.Primary {
			newPK = ix.Columns
		}
	}
	if old == nil {
		return createTableSQL(schema, next, newPK)
	}
	return alterTableSQL(schema, old, next, newPK)
}

func createTableSQL(schema string, next *driver.TableDesign, pk []string) ([]string, error) {
	tbl := QuoteIdent(schema) + "." + QuoteIdent(next.Name)
	var lines []string
	for i := range next.Columns {
		lines = append(lines, "  "+designColumnDef(&next.Columns[i]))
	}
	if len(pk) > 0 {
		lines = append(lines, "  PRIMARY KEY ("+quoteList(pk)+")")
	}
	for _, ck := range next.Checks {
		l := "  "
		if ck.Name != "" {
			l += "CONSTRAINT " + QuoteIdent(ck.Name) + " "
		}
		lines = append(lines, l+checkOf(ck).clause(true))
	}
	create := "CREATE TABLE " + tbl + " (\n" + strings.Join(lines, ",\n") + "\n)"
	if next.Tablespace != "" {
		create += " TABLESPACE " + QuoteIdent(next.Tablespace)
	}
	out := []string{"BEGIN", create}
	if next.Comment != "" {
		out = append(out, "COMMENT ON TABLE "+tbl+" IS "+QuoteString(next.Comment))
	}
	for _, col := range next.Columns {
		if col.Comment != "" {
			out = append(out, "COMMENT ON COLUMN "+tbl+"."+QuoteIdent(col.Name)+" IS "+QuoteString(col.Comment))
		}
	}
	var after []string
	for i := range next.Indexes {
		ix := &next.Indexes[i]
		if ix.Primary {
			continue
		}
		s, err := createIndexSQL(tbl, ix, false)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	for i := range next.ForeignKeys {
		out = append(out, fkSQL(tbl, schema, &next.ForeignKeys[i]))
	}
	if next.AutoInc > 0 {
		for _, col := range next.Columns {
			if ok, _ := wantIdentity(&col); ok {
				out = append(out, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s RESTART WITH %d", tbl, QuoteIdent(col.Name), next.AutoInc))
				break
			}
		}
	}
	out = append(out, "COMMIT")
	return append(out, after...), nil
}

func alterTableSQL(schema string, old *driver.TableInfo, next *driver.TableDesign, newPK []string) ([]string, error) {
	tbl := QuoteIdent(schema) + "." + QuoteIdent(old.Name)
	var drops, body, adds, post []string
	conc := next.Concurrently
	// ---------- 删除：外键、检查约束、索引、主键 ----------
	newFK := map[string]driver.ForeignKeyInfo{}
	for _, fk := range next.ForeignKeys {
		if fk.Name != "" {
			newFK[fk.Name] = fk
		}
	}
	for _, fk := range old.ForeignKeys {
		if n, ok := newFK[fk.Name]; !ok || !fkSame(fk, n, schema) {
			drops = append(drops, "ALTER TABLE "+tbl+" DROP CONSTRAINT "+QuoteIdent(fk.Name))
		}
	}
	oldFK := map[string]driver.ForeignKeyInfo{}
	for _, fk := range old.ForeignKeys {
		oldFK[fk.Name] = fk
	}
	if next.Checks != nil {
		newCk := map[string]driver.CheckInfo{}
		for _, ck := range next.Checks {
			newCk[ck.Name] = ck
		}
		for _, ck := range old.Checks {
			if ck.Inherited {
				continue
			}
			if n, ok := newCk[ck.Name]; !ok || compareCheck(ck, n) == checkChanged {
				drops = append(drops, "ALTER TABLE "+tbl+" DROP CONSTRAINT "+QuoteIdent(ck.Name))
			}
		}
	}
	oldIdx := map[string]driver.IndexInfo{}
	oldPKName := ""
	var oldPK []string
	for _, ix := range old.Indexes {
		if ix.Primary {
			oldPKName, oldPK = ix.Name, ix.Columns
			continue
		}
		oldIdx[ix.Name] = ix
	}
	newIdx := map[string]driver.IndexInfo{}
	for _, ix := range next.Indexes {
		if !ix.Primary {
			newIdx[ix.Name] = ix
		}
	}
	dropIndex := func(ix driver.IndexInfo) {
		if ix.Constraint != "" {
			drops = append(drops, "ALTER TABLE "+tbl+" DROP CONSTRAINT "+QuoteIdent(ix.Name))
			return
		}
		if conc {
			post = append(post, "DROP INDEX CONCURRENTLY "+QuoteIdent(schema)+"."+QuoteIdent(ix.Name))
			return
		}
		drops = append(drops, "DROP INDEX "+QuoteIdent(schema)+"."+QuoteIdent(ix.Name))
	}
	for name, ix := range oldIdx {
		if n, ok := newIdx[name]; !ok || !indexSame(ix, n) {
			dropIndex(ix)
		}
	}
	// 主键：列（改名后的新名字）变化时先删后加
	rename := map[string]string{}
	for _, col := range next.Columns {
		if col.OrigName != "" {
			rename[col.OrigName] = col.Name
		}
	}
	var oldPKRenamed []string
	for _, n := range oldPK {
		if r, ok := rename[n]; ok {
			n = r
		}
		oldPKRenamed = append(oldPKRenamed, n)
	}
	pkChanged := strings.Join(oldPKRenamed, "\x00") != strings.Join(newPK, "\x00")
	if pkChanged && oldPKName != "" {
		drops = append(drops, "ALTER TABLE "+tbl+" DROP CONSTRAINT "+QuoteIdent(oldPKName))
	}
	// ---------- 列 ----------
	oldCols := map[string]driver.ColumnInfo{}
	for _, oc := range old.Columns {
		oldCols[oc.Name] = oc
	}
	kept := map[string]bool{}
	for _, col := range next.Columns {
		if col.OrigName == "" {
			continue
		}
		if _, ok := oldCols[col.OrigName]; !ok {
			return nil, fmt.Errorf("原列 %s 不存在（表结构可能已被别人修改，请刷新）", col.OrigName)
		}
		kept[col.OrigName] = true
	}
	for _, oc := range old.Columns {
		if !kept[oc.Name] {
			body = append(body, "ALTER TABLE "+tbl+" DROP COLUMN "+QuoteIdent(oc.Name))
		}
	}
	for _, col := range next.Columns {
		if col.OrigName != "" && col.OrigName != col.Name {
			body = append(body, "ALTER TABLE "+tbl+" RENAME COLUMN "+QuoteIdent(col.OrigName)+" TO "+QuoteIdent(col.Name))
		}
	}
	for i := range next.Columns {
		col := &next.Columns[i]
		if col.OrigName == "" {
			continue
		}
		oc := oldCols[col.OrigName]
		ac := "ALTER TABLE " + tbl + " ALTER COLUMN " + QuoteIdent(col.Name) + " "
		if oc.Generated != "" {
			// 设计器不编辑生成列：只处理注释
			if col.Comment != oc.Comment {
				body = append(body, commentSQL(tbl, col.Name, col.Comment))
			}
			continue
		}
		oldDef, newDef := infoDefault(&oc), designDefault(col)
		typeChanged := normType(oc.Type) != normType(col.Type) || !strings.EqualFold(oc.Collation, strings.Trim(col.Collation, `"`))
		wantID, idKind := wantIdentity(col)
		oldID := oc.Identity
		// 默认值：类型变化时旧默认值可能无法转换，先删掉，改完类型再设；要改成 identity 时也必须先删默认值
		dropDefault := oldDef != "" && (typeChanged || oldDef != newDef || wantID)
		if dropDefault {
			body = append(body, ac+"DROP DEFAULT")
		}
		if typeChanged {
			s := ac + "TYPE " + strings.TrimSpace(col.Type)
			if col.Collation != "" {
				s += " COLLATE " + QuoteIdent(strings.Trim(col.Collation, `"`))
			}
			using := strings.TrimSpace(col.Using)
			if using == "" {
				using = QuoteIdent(col.Name) + "::" + strings.TrimSpace(col.Type)
			}
			body = append(body, s+" USING "+using)
		}
		wantNotNull := !col.Nullable || col.PrimaryKey || inList(newPK, col.Name)
		if wantNotNull && oc.Nullable {
			body = append(body, ac+"SET NOT NULL")
		} else if !wantNotNull && !oc.Nullable {
			body = append(body, ac+"DROP NOT NULL")
		}
		switch {
		case wantID && oldID == "":
			body = append(body, ac+"ADD GENERATED "+idKind+" AS IDENTITY")
		case !wantID && oldID != "":
			body = append(body, ac+"DROP IDENTITY IF EXISTS")
		case wantID && oldID != "" && ((oldID == "always") != (idKind == "ALWAYS")):
			body = append(body, ac+"SET GENERATED "+idKind)
		}
		if !wantID && newDef != "" && (newDef != oldDef || dropDefault || oldID != "") {
			body = append(body, ac+"SET DEFAULT "+newDef)
		}
		if col.Comment != oc.Comment {
			body = append(body, commentSQL(tbl, col.Name, col.Comment))
		}
	}
	for i := range next.Columns {
		col := &next.Columns[i]
		if col.OrigName != "" {
			continue
		}
		body = append(body, "ALTER TABLE "+tbl+" ADD COLUMN "+designColumnDef(col))
		if col.Comment != "" {
			body = append(body, commentSQL(tbl, col.Name, col.Comment))
		}
	}
	// ---------- 新增：主键、索引、检查约束、外键 ----------
	if pkChanged && len(newPK) > 0 {
		adds = append(adds, "ALTER TABLE "+tbl+" ADD PRIMARY KEY ("+quoteList(newPK)+")")
	}
	for i := range next.Indexes {
		ix := next.Indexes[i]
		if ix.Primary {
			continue
		}
		if o, ok := oldIdx[ix.Name]; ok && indexSame(o, ix) {
			continue
		}
		if o, ok := oldIdx[ix.Name]; ok && o.Constraint == "u" && ix.Unique && ix.Where == "" && len(ix.Include) == 0 {
			adds = append(adds, "ALTER TABLE "+tbl+" ADD CONSTRAINT "+QuoteIdent(ix.Name)+" UNIQUE ("+quoteList(ix.Columns)+")")
			continue
		}
		s, err := createIndexSQL(tbl, &ix, conc)
		if err != nil {
			return nil, err
		}
		if conc {
			post = append(post, s)
		} else {
			adds = append(adds, s)
		}
	}
	if next.Checks != nil {
		oldCk := map[string]driver.CheckInfo{}
		for _, ck := range old.Checks {
			oldCk[ck.Name] = ck
		}
		for _, ck := range next.Checks {
			if o, ok := oldCk[ck.Name]; ok {
				switch compareCheck(o, ck) {
				case checkSame:
					continue
				case checkValidate:
					adds = append(adds, "ALTER TABLE "+tbl+" VALIDATE CONSTRAINT "+QuoteIdent(ck.Name))
					continue
				}
			}
			s := "ALTER TABLE " + tbl + " ADD "
			if ck.Name != "" {
				s += "CONSTRAINT " + QuoteIdent(ck.Name) + " "
			}
			adds = append(adds, s+checkOf(ck).clause(false))
		}
	}
	for i := range next.ForeignKeys {
		fk := &next.ForeignKeys[i]
		if o, ok := oldFK[fk.Name]; ok && fk.Name != "" && fkSame(o, *fk, schema) {
			continue
		}
		adds = append(adds, fkSQL(tbl, schema, fk))
	}
	// ---------- 表选项 ----------
	if next.Comment != old.Comment {
		if next.Comment == "" {
			adds = append(adds, "COMMENT ON TABLE "+tbl+" IS NULL")
		} else {
			adds = append(adds, "COMMENT ON TABLE "+tbl+" IS "+QuoteString(next.Comment))
		}
	}
	if next.Tablespace != "" && next.Tablespace != old.Tablespace {
		adds = append(adds, "ALTER TABLE "+tbl+" SET TABLESPACE "+QuoteIdent(next.Tablespace))
	}
	if next.AutoInc > 0 {
		for _, col := range next.Columns {
			oc, has := oldCols[col.OrigName]
			if ok, _ := wantIdentity(&col); ok {
				adds = append(adds, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s RESTART WITH %d", tbl, QuoteIdent(col.Name), next.AutoInc))
				break
			}
			if has && oc.Sequence != "" && col.AutoIncrement {
				adds = append(adds, fmt.Sprintf("SELECT setval(%s, %d, false)", QuoteString(oc.Sequence), next.AutoInc))
				break
			}
		}
	}
	finalTbl := tbl
	if next.Name != old.Name {
		adds = append(adds, "ALTER TABLE "+tbl+" RENAME TO "+QuoteIdent(next.Name))
		finalTbl = QuoteIdent(schema) + "." + QuoteIdent(next.Name)
		for i, s := range post {
			post[i] = strings.Replace(s, " ON "+tbl, " ON "+finalTbl, 1)
		}
	}
	main := append(append(append([]string{}, drops...), body...), adds...)
	if len(main) == 0 && len(post) == 0 {
		return []string{}, nil
	}
	var out []string
	if len(main) > 0 {
		out = append(out, "BEGIN")
		out = append(out, main...)
		out = append(out, "COMMIT")
	}
	return append(out, post...), nil
}

func commentSQL(tbl, col, comment string) string {
	if comment == "" {
		return "COMMENT ON COLUMN " + tbl + "." + QuoteIdent(col) + " IS NULL"
	}
	return "COMMENT ON COLUMN " + tbl + "." + QuoteIdent(col) + " IS " + QuoteString(comment)
}

func inList(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
