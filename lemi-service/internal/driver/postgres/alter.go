package postgres

// 表结构设计器：目标结构与现有结构的差异 → DDL（docs/drivers/postgres.md §10）。
// 修改已有表时全部语句包在 BEGIN … COMMIT 里（PostgreSQL 的 DDL 是事务性的，任何一条失败整体回滚），
// CONCURRENTLY 的索引语句放在 COMMIT 之后。

import (
	"context"
	"errors"
	"fmt"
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

// checkExpr 检查约束 → CHECK (…) 完整写法。
func checkExpr(e string) string {
	e = strings.TrimSpace(e)
	if strings.HasPrefix(strings.ToUpper(e), "CHECK") {
		return e
	}
	return "CHECK (" + e + ")"
}

func normCheck(e string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(strings.ReplaceAll(checkExpr(e), "(", " ( "), ")", " ) ")), " "))
}

var indexMethods = map[string]string{"": "", "BTREE": "", "HASH": "hash", "GIN": "gin", "GIST": "gist", "BRIN": "brin", "SPGIST": "spgist", "SPATIAL": "gist"}

// createIndexSQL 新索引（设计器给的）。
func createIndexSQL(tbl string, ix *driver.IndexInfo, concurrently bool) (string, error) {
	if ix.Definition != "" && len(ix.Columns) > 0 && strings.Contains(strings.Join(ix.Columns, ","), "(表达式)") {
		// 锁定的表达式索引只能原样保留
		return ix.Definition, nil
	}
	method, ok := indexMethods[strings.ToUpper(ix.Type)]
	if !ok {
		if strings.EqualFold(ix.Type, "FULLTEXT") {
			return "", fmt.Errorf("索引 %s：PostgreSQL 没有 FULLTEXT 索引，请用 GIN 索引配合 to_tsvector 表达式", ix.Name)
		}
		method = strings.ToLower(ix.Type)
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
		lines = append(lines, l+checkExpr(ck.Expr))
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
			if n, ok := newCk[ck.Name]; !ok || normCheck(n.Expr) != normCheck(ck.Expr) {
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
			if o, ok := oldCk[ck.Name]; ok && normCheck(o.Expr) == normCheck(ck.Expr) {
				continue
			}
			s := "ALTER TABLE " + tbl + " ADD "
			if ck.Name != "" {
				s += "CONSTRAINT " + QuoteIdent(ck.Name) + " "
			}
			s += checkExpr(ck.Expr)
			if ck.NotValid {
				s += " NOT VALID"
			}
			adds = append(adds, s)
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
