package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// Databases 当前数据库（catalog）里的模式。大小是按页数估算的（relpages × block_size），精确大小看监控的表大小排行。
func (c *Conn) Databases(ctx context.Context) ([]driver.DatabaseInfo, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT n.nspname,
		(SELECT count(*) FROM pg_class c WHERE c.relnamespace = n.oid AND c.relkind IN ('r', 'p', 'f', 'v', 'm') AND NOT c.relispartition),
		COALESCE((SELECT sum(c.relpages)::bigint FROM pg_class c WHERE c.relnamespace = n.oid AND c.relkind IN ('r', 'm', 'i', 't')), 0) * current_setting('block_size')::bigint
		FROM pg_namespace n
		WHERE n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
		ORDER BY n.nspname = 'information_schema' OR n.nspname = 'pg_catalog', n.nspname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []driver.DatabaseInfo
	for rows.Next() {
		var d driver.DatabaseInfo
		var tables int
		if err := rows.Scan(&d.Name, &tables, &d.SizeBytes); err != nil {
			return nil, err
		}
		d.Tables = tables
		d.System = d.Name == "pg_catalog" || d.Name == "information_schema"
		out = append(out, d)
	}
	return out, rows.Err()
}

// Catalogs 服务器上的全部数据库（允许连接的非模板库）。实现 /nav 用的 CatalogLister。
func (c *Conn) Catalogs(ctx context.Context) ([]driver.DatabaseInfo, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT d.datname, pg_encoding_to_char(d.encoding), d.datcollate,
		CASE WHEN has_database_privilege(d.oid, 'CONNECT') THEN pg_database_size(d.oid) ELSE 0 END
		FROM pg_database d WHERE d.datallowconn AND NOT d.datistemplate ORDER BY d.datname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []driver.DatabaseInfo
	for rows.Next() {
		var d driver.DatabaseInfo
		if err := rows.Scan(&d.Name, &d.Charset, &d.Collation, &d.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Objects 一个模式里的对象。
func (c *Conn) Objects(ctx context.Context, schema string) (*driver.ObjectList, error) {
	out, _, err := c.objects(ctx, schema)
	return out, err
}

// objects 一个模式里的对象，另外返回函数与过程（对象树要用参数类型区分重载）。
func (c *Conn) objects(ctx context.Context, schema string) (*driver.ObjectList, []*Routine, error) {
	out := &driver.ObjectList{Tables: []driver.ObjectInfo{}, Views: []driver.ObjectInfo{}, Procedures: []driver.ObjectInfo{}, Functions: []driver.ObjectInfo{},
		Triggers: []driver.ObjectInfo{}, Events: []driver.ObjectInfo{}, MatViews: []driver.ObjectInfo{}, Sequences: []driver.ObjectInfo{},
		Types: []driver.ObjectInfo{}, Extensions: []driver.ObjectInfo{}}
	rows, err := c.db.QueryContext(ctx, `SELECT c.relname, c.relkind::text, COALESCE(obj_description(c.oid, 'pg_class'), ''), GREATEST(c.reltuples, 0)::bigint,
		CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid)
		     WHEN c.relkind = 'p' THEN COALESCE((SELECT sum(pg_total_relation_size(t.relid))::bigint FROM pg_partition_tree(c.oid) t), 0)
		     ELSE 0 END,
		COALESCE(am.amname, ''),
		(SELECT count(*) FROM pg_inherits i WHERE i.inhparent = c.oid)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_am am ON am.oid = c.relam
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm') AND NOT c.relispartition
		ORDER BY c.relname`, schema)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var o driver.ObjectInfo
		var kind string
		var children int
		if err := rows.Scan(&o.Name, &kind, &o.Comment, &o.Rows, &o.SizeBytes, &o.Engine, &children); err != nil {
			rows.Close()
			return nil, nil, err
		}
		switch kind {
		case "v":
			o.Rows, o.SizeBytes = 0, 0
			out.Views = append(out.Views, o)
		case "m":
			out.MatViews = append(out.MatViews, o)
		case "p":
			o.Engine = "partitioned"
			o.Detail = fmt.Sprintf("分区表 · %d 个分区", children)
			out.Tables = append(out.Tables, o)
		case "f":
			o.Engine, o.Detail = "foreign", "外部表"
			out.Tables = append(out.Tables, o)
		default:
			if children > 0 {
				o.Detail = fmt.Sprintf("%d 个子表", children)
			}
			out.Tables = append(out.Tables, o)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if seqs, err := LoadSequences(ctx, c.db, schema, ""); err == nil {
		for _, s := range seqs {
			o := driver.ObjectInfo{Name: s.Name, Comment: s.Comment}
			if s.OwnerTable != "" {
				owner := qualifyIfOther(schema, QName{s.OwnerSchema, s.OwnerTable}) + "." + s.OwnerColumn
				if s.Identity {
					o.Detail = "identity · " + owner
				} else {
					o.Detail = "owned by " + owner
				}
			}
			out.Sequences = append(out.Sequences, o)
		}
	}
	routines, err := LoadRoutines(ctx, c.db, schema, "", false)
	if err == nil {
		for _, r := range routines {
			o := driver.ObjectInfo{Name: r.Name, Comment: r.Comment, Detail: "(" + r.Args + ")"}
			switch r.Kind {
			case "p":
				out.Procedures = append(out.Procedures, o)
				continue
			case "a":
				o.Detail += " · 聚合"
			case "w":
				o.Detail += " · 窗口"
			}
			if r.Result != "" {
				o.Detail += " → " + r.Result
			}
			out.Functions = append(out.Functions, o)
		}
	}
	cloned := "false"
	if c.VersionNum() >= 130000 {
		cloned = "t.tgparentid <> 0"
	}
	if r, err := c.db.QueryContext(ctx, `SELECT t.tgname, c.relname, t.tgtype::int, t.tgenabled::text
		FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND NOT t.tgisinternal AND NOT (`+cloned+`) ORDER BY t.tgname, c.relname`, schema); err == nil {
		for r.Next() {
			var o driver.ObjectInfo
			var typ int
			var en string
			if r.Scan(&o.Name, &o.Table, &typ, &en) == nil {
				o.Detail = triggerDetail(typ)
				if en == "D" {
					o.Detail += " · 已禁用"
				}
				out.Triggers = append(out.Triggers, o)
			}
		}
		r.Close()
	}
	if types, err := LoadTypes(ctx, c.db, c.VersionNum(), schema, ""); err == nil {
		for _, t := range types {
			o := driver.ObjectInfo{Name: t.Name, Comment: t.Comment}
			switch t.Kind {
			case "e":
				o.Detail = "枚举"
			case "c":
				o.Detail = "组合"
			case "d":
				o.Detail = "域 · " + t.Base
			case "r":
				o.Detail = "范围 · " + t.Subtype
			}
			out.Types = append(out.Types, o)
		}
	}
	if exts, err := LoadExtensions(ctx, c.db, schema); err == nil {
		for _, e := range exts {
			out.Extensions = append(out.Extensions, driver.ObjectInfo{Name: e.Name, Comment: e.Comment, Detail: e.Version})
		}
	}
	return out, routines, nil
}

// partition 是一个子分区。
type partition struct {
	Schema, Name, Bound, Kind, Comment string
	Rows                               int64
}

// partitions 分区表的直接子分区（模式、名字、分区边界、relkind、注释、估计行数）。
func (c *Conn) partitions(ctx context.Context, schema, table string) ([]partition, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT cn.nspname, ch.relname, COALESCE(pg_get_expr(ch.relpartbound, ch.oid), ''), GREATEST(ch.reltuples, 0)::bigint,
		ch.relkind::text, COALESCE(obj_description(ch.oid, 'pg_class'), '')
		FROM pg_inherits i JOIN pg_class ch ON ch.oid = i.inhrelid JOIN pg_namespace cn ON cn.oid = ch.relnamespace
		JOIN pg_class p ON p.oid = i.inhparent JOIN pg_namespace pn ON pn.oid = p.relnamespace
		WHERE pn.nspname = $1 AND p.relname = $2 AND ch.relispartition ORDER BY ch.relname`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []partition
	for rows.Next() {
		var x partition
		if err := rows.Scan(&x.Schema, &x.Name, &x.Bound, &x.Rows, &x.Kind, &x.Comment); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Partitions 分区表的直接子分区（名字、分区边界、估计行数）。子分区在别的模式里时名字写成 模式.表。
func (c *Conn) Partitions(ctx context.Context, schema, table string) ([]driver.ObjectInfo, error) {
	list, err := c.partitions(ctx, schema, table)
	if err != nil {
		return nil, err
	}
	out := []driver.ObjectInfo{}
	for _, x := range list {
		o := driver.ObjectInfo{Name: qualifyIfOther(schema, QName{x.Schema, x.Name}), Detail: x.Bound, Rows: x.Rows, Comment: x.Comment}
		if x.Kind == "p" {
			o.Engine = "partitioned"
		}
		out = append(out, o)
	}
	return out, nil
}

// Completion 实现 driver.Completer：补全用的结构快照（模式里的表、视图、物化视图 → 列）。catalog 由连接池决定（主干按它打开）。
func (c *Conn) Completion(ctx context.Context, catalog, schema string) (map[string][]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT c.relname, a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm') AND NOT c.relispartition AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY c.relname, a.attnum`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var t, col string
		if rows.Scan(&t, &col) == nil {
			out[t] = append(out[t], col)
		}
	}
	return out, rows.Err()
}

var fkActions = map[string]string{"a": "NO ACTION", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}

// simpleDefault 默认值是简单常量时返回去掉类型转换的值：'abc'::text → abc、42、-1、true。
func simpleDefault(expr string) (string, bool) {
	e := strings.TrimSpace(expr)
	// 去掉外层括号：(-1)
	for strings.HasPrefix(e, "(") && strings.HasSuffix(e, ")") && balanced(e[1:len(e)-1]) {
		e = strings.TrimSpace(e[1 : len(e)-1])
	}
	if strings.HasPrefix(e, "'") {
		// '...'::type（可能多层转换）
		end := -1
		for i := 1; i < len(e); i++ {
			if e[i] == '\'' {
				if i+1 < len(e) && e[i+1] == '\'' {
					i++
					continue
				}
				end = i
				break
			}
		}
		if end < 0 {
			return "", false
		}
		rest := strings.TrimSpace(e[end+1:])
		for rest != "" {
			if !strings.HasPrefix(rest, "::") {
				return "", false
			}
			rest = strings.TrimSpace(rest[2:])
			j := 0
			depth := 0
			for j < len(rest) {
				ch := rest[j]
				if ch == '(' {
					depth++
				} else if ch == ')' {
					depth--
				} else if ch == ':' && depth == 0 {
					break
				}
				j++
			}
			typ := strings.TrimSpace(rest[:j])
			if typ == "" || strings.ContainsAny(typ, "'") {
				return "", false
			}
			rest = strings.TrimSpace(rest[j:])
		}
		return strings.ReplaceAll(e[1:end], "''", "'"), true
	}
	if e == "true" || e == "false" {
		return e, true
	}
	if _, err := strconv.ParseFloat(e, 64); err == nil && !strings.ContainsAny(e, "eE") || isNumericLiteral(e) {
		return e, true
	}
	return "", false
}

func isNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' || s[0] == '+' {
		i++
	}
	digits := false
	dot := false
	for ; i < len(s); i++ {
		switch {
		case s[i] >= '0' && s[i] <= '9':
			digits = true
		case s[i] == '.' && !dot:
			dot = true
		default:
			return false
		}
	}
	return digits
}

func balanced(s string) bool {
	d := 0
	inQ := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			inQ = !inQ
		case inQ:
		case s[i] == '(':
			d++
		case s[i] == ')':
			d--
			if d < 0 {
				return false
			}
		}
	}
	return d == 0 && !inQ
}

// typmodLength 由 atttypmod 算长度、精度、小数位。
func typmodLength(col *Column) (length int64, prec, scale int) {
	name := col.TypName
	if col.TypType == "d" && col.BaseName != "" {
		name = col.BaseName
	}
	if col.TypMod < 0 {
		return
	}
	switch name {
	case "varchar", "bpchar":
		length = int64(col.TypMod - 4)
	case "numeric":
		m := col.TypMod - 4
		prec, scale = (m>>16)&0xffff, m&0xffff
	case "bit", "varbit":
		length = int64(col.TypMod)
	case "timestamp", "timestamptz", "time", "timetz", "interval":
		prec = col.TypMod & 0xffff
		if name == "interval" {
			prec = col.TypMod & 0xffff
		}
	}
	return
}

// Table 表（或视图、物化视图、外部表）的完整结构。
func (c *Conn) Table(ctx context.Context, schema, table string) (*driver.TableInfo, error) {
	rels, err := LoadRelations(ctx, c.db, c.VersionNum(), schema, table)
	if err != nil {
		return nil, err
	}
	var r *Relation
	for _, x := range rels {
		if x.Kind != "S" {
			r = x
		}
	}
	if r == nil {
		return nil, fmt.Errorf("表 %s.%s 不存在", schema, table)
	}
	seqs, _ := LoadSequences(ctx, c.db, schema, "")
	t := &driver.TableInfo{Database: schema, Name: r.Name, Kind: "table", Comment: r.Comment, RowsEst: r.Rows, Engine: r.AM,
		Columns: []driver.ColumnInfo{}, Indexes: []driver.IndexInfo{}, ForeignKeys: []driver.ForeignKeyInfo{}, Referenced: []driver.ForeignKeyInfo{},
		Triggers: []driver.ObjectInfo{}, Tablespace: r.Tablespace, RLS: r.RLS, ForceRLS: r.ForceRLS, Options: map[string]string{}}
	relkind := map[string]string{"r": "table", "p": "partitioned", "f": "foreign", "v": "view", "m": "matview"}[r.Kind]
	t.Options["relkind"] = relkind
	if r.Kind == "v" || r.Kind == "m" {
		t.Kind = "view"
	}
	if r.Persistence == "u" {
		t.Options["persistence"] = "unlogged"
	}
	if r.AM != "" {
		t.Options["access_method"] = r.AM
	}
	for _, o := range r.Options {
		k, v, _ := strings.Cut(o, "=")
		t.Options[k] = v
	}
	if r.Kind == "p" {
		t.Engine = "partitioned"
	}
	pk := map[string]bool{}
	for _, k := range r.Constraints {
		if k.Type == "p" {
			for _, col := range k.Cols {
				pk[col] = true
			}
		}
	}
	noEq := map[string]bool{}
	for i := range r.Columns {
		col := &r.Columns[i]
		ci := driver.ColumnInfo{Name: col.Name, Type: col.Type, DataType: col.TypName, Kind: col.Kind(), Nullable: !col.NotNull, Comment: col.Comment,
			Collation: strings.Trim(col.Collation, `"`), EnumValues: col.Enum, PrimaryKey: pk[col.Name]}
		ci.Length, ci.Precision, ci.Scale = typmodLength(col)
		switch col.Identity {
		case "a":
			ci.Identity, ci.AutoIncrement, ci.Extra = "always", true, "identity always"
		case "d":
			ci.Identity, ci.AutoIncrement, ci.Extra = "by default", true, "identity by default"
		}
		switch col.Generated {
		case "s":
			ci.Generated, ci.GenerationExpr = "stored", col.Default
		case "v":
			ci.Generated, ci.GenerationExpr = "virtual", col.Default
		}
		if col.HasDefault && col.Generated == "" {
			d := col.Default
			if v, ok := simpleDefault(d); ok {
				ci.Default = &v
			} else {
				ci.Default, ci.DefaultIsExpr = &d, true
			}
			if col.Sequence != "" && strings.HasPrefix(d, "nextval(") {
				ci.AutoIncrement, ci.Sequence, ci.Extra = true, col.Sequence, "serial"
			}
		}
		if col.Kind() == "enum" && len(col.Enum) == 0 {
			ci.Kind = "other"
		}
		if !hasEquality(col) {
			noEq[QuoteIdent(col.Name)] = true
		}
		t.Columns = append(t.Columns, ci)
	}
	c.rememberNoEq(schema, r.Name, noEq)
	for _, k := range r.Constraints {
		switch k.Type {
		case "f":
			t.ForeignKeys = append(t.ForeignKeys, driver.ForeignKeyInfo{Name: k.Name, Table: r.Name, Database: schema, Columns: k.Cols, RefDB: k.RefSchema,
				RefTable: k.RefTable, RefColumns: k.RefCols, OnDelete: fkActions[k.DelType], OnUpdate: fkActions[k.UpdType], Deferrable: k.Deferrable,
				Match: map[string]string{"f": "FULL", "p": "PARTIAL", "s": "SIMPLE"}[k.MatchType]})
		case "c":
			t.Checks = append(t.Checks, driver.CheckInfo{Name: k.Name, Expr: k.Def, NotValid: !k.Validated, NoInherit: k.NoInherit, Inherited: !k.IsLocal})
		case "x":
			t.Excludes = append(t.Excludes, driver.CheckInfo{Name: k.Name, Expr: k.Def, Inherited: !k.IsLocal || k.HasParent})
		}
	}
	for i := range r.Indexes {
		ix := &r.Indexes[i]
		ii := driver.IndexInfo{Name: ix.Name, Unique: ix.Unique, Primary: ix.Primary, Type: strings.ToUpper(ix.AM), Comment: ix.Comment,
			Where: ix.Pred, Include: ix.IncCols, Definition: ix.Def, Constraint: ix.ConType}
		for _, col := range ix.KeyCols {
			if col == "" {
				col = "(表达式)"
			}
			ii.Columns = append(ii.Columns, col)
		}
		t.Indexes = append(t.Indexes, ii)
	}
	// 引用本表的外键
	if rows, err := c.db.QueryContext(ctx, `SELECT sn.nspname, s.relname, con.conname,
		COALESCE(to_json(ARRAY(SELECT a.attname FROM unnest(con.conkey) WITH ORDINALITY u(k, o) JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = u.k ORDER BY u.o))::text, '[]'),
		COALESCE(to_json(ARRAY(SELECT a.attname FROM unnest(con.confkey) WITH ORDINALITY u(k, o) JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = u.k ORDER BY u.o))::text, '[]'),
		con.confdeltype::text, con.confupdtype::text
		FROM pg_constraint con JOIN pg_class s ON s.oid = con.conrelid JOIN pg_namespace sn ON sn.oid = s.relnamespace
		JOIN pg_class tt ON tt.oid = con.confrelid JOIN pg_namespace tn ON tn.oid = tt.relnamespace
		WHERE con.contype = 'f' AND tn.nspname = $1 AND tt.relname = $2 AND con.conparentid = 0
		ORDER BY s.relname, con.conname`, schema, r.Name); err == nil {
		for rows.Next() {
			var sn, sname, name, cols, refCols, del, upd string
			if rows.Scan(&sn, &sname, &name, &cols, &refCols, &del, &upd) == nil {
				t.Referenced = append(t.Referenced, driver.ForeignKeyInfo{Name: name, Table: sname, Database: sn, Columns: jsonStrings(cols),
					RefDB: schema, RefTable: r.Name, RefColumns: jsonStrings(refCols), OnDelete: fkActions[del], OnUpdate: fkActions[upd]})
			}
		}
		rows.Close()
	}
	for _, tr := range r.Triggers {
		if tr.Cloned {
			continue
		}
		d := triggerDetail(tr.Type)
		if tr.Enabled == "D" {
			d += " · 已禁用"
		}
		t.Triggers = append(t.Triggers, driver.ObjectInfo{Name: tr.Name, Table: r.Name, Detail: d, Comment: tr.Comment})
	}
	for _, p := range r.Policies {
		cmd := map[string]string{"r": "SELECT", "a": "INSERT", "w": "UPDATE", "d": "DELETE", "*": "ALL"}[p.Cmd]
		t.Policies = append(t.Policies, driver.PolicyInfo{Name: p.Name, Command: cmd, Permissive: p.Permissive, Roles: p.Roles, Using: p.Using, WithCheck: p.Check})
	}
	for _, in := range r.Inherits {
		t.Inherits = append(t.Inherits, qualifyIfOther(schema, in))
	}
	if r.Kind == "p" || r.Parent != nil {
		pi := &driver.PartitionInfo{Bound: r.PartBound}
		if r.Kind == "p" {
			pi.Key = r.PartKey
			if i := strings.IndexByte(r.PartKey, ' '); i > 0 {
				pi.Strategy = strings.ToLower(r.PartKey[:i])
			}
			pi.Children, _ = c.Partitions(ctx, schema, r.Name)
		}
		if r.Parent != nil {
			pi.Parent = r.Parent.Schema + "." + r.Parent.Name
		}
		t.Partition = pi
	}
	// 行键：主键，否则第一个全部列非空、没有谓词与表达式的唯一索引
	notNull := map[string]bool{}
	for _, col := range r.Columns {
		notNull[col.Name] = col.NotNull
	}
	for _, ix := range r.Indexes {
		if ix.Primary {
			t.Key, t.KeyKind = ix.KeyCols, "primary"
			break
		}
	}
	if len(t.Key) == 0 && t.Kind == "table" {
		for _, ix := range r.Indexes {
			if !ix.Unique || ix.Pred != "" || ix.HasExpr() || !ix.Valid {
				continue
			}
			ok := len(ix.KeyCols) > 0
			for _, col := range ix.KeyCols {
				if !notNull[col] {
					ok = false
				}
			}
			if ok {
				t.Key, t.KeyKind = ix.KeyCols, "unique"
				break
			}
		}
	}
	if t.Key == nil {
		t.Key = []string{}
	}
	st := DDLStyle{Qualify: true}
	switch r.Kind {
	case "v", "m":
		t.DDL = st.CreateView(r, r.Populated) + ";\n"
	default:
		t.DDL = st.TableScript(r, seqs)
	}
	return t, nil
}

// hasEquality 列的类型有没有能用于 IS NOT DISTINCT FROM 的相等运算符（xml、json、point 等没有）。
func hasEquality(col *Column) bool {
	name, typtype := col.TypName, col.TypType
	if typtype == "d" && col.BaseName != "" {
		name, typtype = col.BaseName, col.BaseType
	}
	switch name {
	case "xml", "json", "point", "polygon", "path", "line", "_xml", "_json", "_point", "_polygon", "_path", "_line":
		return false
	}
	return true
}

// rememberNoEq 记下某张表里没有相等运算符的列，乐观并发比较时按文本比较（见 rewrite 的使用处）。
func (c *Conn) rememberNoEq(schema, table string, cols map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := QuoteIdent(schema) + "." + QuoteIdent(table) + "."
	for k := range c.noEq {
		if strings.HasPrefix(k, prefix) {
			delete(c.noEq, k)
		}
	}
	for col := range cols {
		c.noEq[prefix+col] = true
	}
}
