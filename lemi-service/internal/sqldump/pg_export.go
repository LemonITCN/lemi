package sqldump

// PostgreSQL 自研导出（docs/drivers/postgres.md §13）：Navicat PG 转储风格的注释头与分节注释，
// 结构按 pg_depend 拓扑排序（pre-data）→ 数据（INSERT 或 COPY）→ 约束、索引、外键、触发器等（post-data）。
// 全部在一个 REPEATABLE READ READ ONLY 事务里读取；数据用 COPY … TO STDOUT 读出，边读边写、边算哈希。

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	pg "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
)

// Postgres 是 PostgreSQL 方言。
const Postgres Dialect = "postgres"

// pgSessionSettings 导出、校验、导入共用的会话设置：值的文本表示与服务器配置无关，逐值往返一致。
var pgSessionSettings = []string{
	"SET client_encoding = 'UTF8'",
	"SET standard_conforming_strings = on",
	"SET TimeZone = 'UTC'",
	"SET DateStyle = 'ISO, YMD'",
	"SET IntervalStyle = 'postgres'",
	"SET extra_float_digits = 3",
	"SET bytea_output = 'hex'",
}

// pgRawConn 取底层 pgconn（driver/postgres 的连接实现了它）。
type pgRawConn interface{ PgConn() *pgconn.PgConn }

func withPgConn(conn *sql.Conn, fn func(*pgconn.PgConn) error) error {
	return conn.Raw(func(dc any) error {
		rc, ok := dc.(pgRawConn)
		if !ok {
			return errors.New("内部错误：不是 Lemi 的 PostgreSQL 连接")
		}
		return fn(rc.PgConn())
	})
}

func pgSetSession(ctx context.Context, conn *sql.Conn) error {
	for _, q := range pgSessionSettings {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

func pgSearchPath(ctx context.Context, conn *sql.Conn, schema string) error {
	_, err := conn.ExecContext(ctx, "SET search_path = "+pg.QuoteIdent(schema)+", pg_catalog")
	return err
}

// pgSchemaObjects 是一个模式里要导出的对象。
type pgSchemaObjects struct {
	name     string
	rels     []*pg.Relation
	seqs     []*pg.Sequence
	routines []*pg.Routine
	types    []*pg.TypeDef
	exts     []*pg.Extension
}

// pgObj 是参与拓扑排序的 pre-data 对象。
type pgObj struct {
	key    string // type:<oid> / proc:<oid> / rel:<oid> / seq:<schema>.<name>
	prio   int
	schema string
	name   string
	rel    *pg.Relation
	seq    *pg.Sequence
	rt     *pg.Routine
	typ    *pg.TypeDef
	deps   map[string]bool
	order  int
}

type pgExporter struct {
	ctx    context.Context
	conn   *sql.Conn
	o      *out
	opts   ExportOptions
	man    *Manifest
	prog   progressor
	verNum int
	cur    string // 文件里当前的 search_path 模式
	multi  bool   // 多个模式（每个模式写 CREATE SCHEMA 与 SET search_path）
	st     pg.DDLStyle
}

func exportPostgres(ctx context.Context, conn *sql.Conn, w io.Writer, opts ExportOptions) (*Manifest, error) {
	e := &pgExporter{ctx: ctx, conn: conn, o: newOut(w), opts: opts}
	e.prog.fn = opts.Progress
	started := opts.Now()
	var verNum, verText, catalog string
	if err := conn.QueryRowContext(ctx, "SELECT current_setting('server_version_num'), current_setting('server_version'), current_database()").Scan(&verNum, &verText, &catalog); err != nil {
		return nil, isCanceled(ctx, err)
	}
	e.verNum, _ = strconv.Atoi(verNum)
	if i := strings.IndexAny(verText, " ("); i > 0 {
		verText = verText[:i]
	}
	e.man = &Manifest{Tool: ToolName, Dialect: string(Postgres), ServerVersion: verText, StartedAt: started.UnixMilli()}
	if err := pgSetSession(ctx, conn); err != nil {
		return nil, isCanceled(ctx, err)
	}
	// 大对象（lo_*）不属于任何模式，自研导出不包含：有的话写进警告（在事务外查，兼容库没有这张表时出错也不影响导出）
	var hasLO bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_largeobject_metadata)").Scan(&hasLO); err == nil && hasLO {
		e.man.Warnings = append(e.man.Warnings, "数据库里有大对象（large object），自研导出不包含，需要时请用 pg_dump 备份")
	}
	for _, q := range []string{"SET statement_timeout = 0", "SET lock_timeout = 0", "SET idle_in_transaction_session_timeout = 0",
		"BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return nil, isCanceled(ctx, fmt.Errorf("%s: %w", q, err))
		}
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(c, "ROLLBACK")
	}()
	schemas := opts.Databases
	if len(schemas) == 0 {
		rows, err := conn.QueryContext(ctx, `SELECT nspname FROM pg_namespace WHERE nspname NOT IN ('pg_catalog', 'information_schema')
			AND nspname NOT LIKE 'pg\_toast%' AND nspname NOT LIKE 'pg\_temp\_%' ORDER BY nspname`)
		if err != nil {
			return nil, isCanceled(ctx, err)
		}
		for rows.Next() {
			var s string
			if rows.Scan(&s) == nil {
				schemas = append(schemas, s)
			}
		}
		rows.Close()
	}
	if len(schemas) == 0 {
		return nil, errNoDatabases
	}
	if len(opts.Tables) > 0 && len(schemas) > 1 {
		return nil, errors.New("只导部分表时只能选一个模式")
	}
	e.multi = len(schemas) > 1 || opts.CreateDatabase
	// 读取结构：每个模式在 search_path = 该模式 时读，服务器生成的定义里同模式的引用不带前缀
	var all []*pgSchemaObjects
	for _, s := range schemas {
		so, err := e.load(s)
		if err != nil {
			return nil, isCanceled(ctx, err)
		}
		all = append(all, so)
	}
	objs, err := e.order(all)
	if err != nil {
		return nil, isCanceled(ctx, err)
	}
	for _, so := range all {
		for _, r := range so.rels {
			if dataTable(r) {
				e.prog.p.TablesTotal++
			}
		}
	}

	e.header(opts, verNum, verText, catalog, strings.Join(schemas, ", "), started)
	e.o.str("SET client_encoding = 'UTF8';\nSET standard_conforming_strings = on;\nSET check_function_bodies = false;\n" +
		"SET client_min_messages = warning;\nSET row_security = off;\nSET TimeZone = 'UTC';\nSET DateStyle = 'ISO, YMD';\n" +
		"SET IntervalStyle = 'postgres';\nSET extra_float_digits = 3;\n")

	dbm := map[string]*DBManifest{}
	for _, s := range schemas {
		d := &DBManifest{Name: s}
		dbm[s] = d
	}
	if e.multi {
		for _, s := range schemas {
			e.o.section("Schema structure for " + s)
			e.o.str("CREATE SCHEMA IF NOT EXISTS " + pg.QuoteIdent(s) + ";\n")
		}
	}
	if !opts.NoStructure {
		// 扩展：只作提示与兜底（导入器在目标库已有该扩展时跳过）
		for _, so := range all {
			for _, x := range so.exts {
				e.setPath(so.name)
				e.o.section("Extension structure for " + x.Name)
				e.o.str("CREATE EXTENSION IF NOT EXISTS " + pg.QuoteIdent(x.Name) + " WITH SCHEMA " + pg.QuoteIdent(x.Schema) + ";\n")
			}
		}
		if !opts.NoDrop {
			e.drops(objs)
		}
		for _, ob := range objs {
			if err := e.preData(ob, dbm[ob.schema]); err != nil {
				return nil, isCanceled(ctx, err)
			}
			if e.o.err != nil {
				return nil, e.o.err
			}
		}
	}
	if !opts.NoData {
		for _, ob := range objs {
			if ob.rel == nil || !dataTable(ob.rel) {
				continue
			}
			tm, err := e.data(ob.rel)
			if err != nil {
				return nil, isCanceled(ctx, err)
			}
			dbm[ob.schema].Tables = append(dbm[ob.schema].Tables, tm)
		}
		for _, so := range all {
			if err := e.sequenceValues(so); err != nil {
				return nil, isCanceled(ctx, err)
			}
		}
	} else {
		for _, ob := range objs {
			if ob.rel != nil && dataTable(ob.rel) {
				dbm[ob.schema].Tables = append(dbm[ob.schema].Tables, TableManifest{Name: ob.rel.Name})
			}
		}
	}
	if !opts.NoStructure {
		e.postData(objs, dbm)
	}
	for _, s := range schemas {
		d := dbm[s]
		sort.Slice(d.Tables, func(i, j int) bool { return d.Tables[i].Name < d.Tables[j].Name })
		e.man.Databases = append(e.man.Databases, *d)
	}
	finished := opts.Now()
	e.o.footer(finished)
	if err := e.o.flush(); err != nil {
		return nil, err
	}
	e.man.FinishedAt = finished.UnixMilli()
	e.man.Bytes = e.o.n
	e.prog.emit(true)
	return e.man, nil
}

// dataTable 有自己数据的表：普通表、分区表的叶子、继承父表（只导自己的行）。分区父表、外部表、视图没有。
func dataTable(r *pg.Relation) bool { return r.Kind == "r" }

func (e *pgExporter) header(opts ExportOptions, verNum, verText, catalog, schema string, now time.Time) {
	o := e.o
	o.str("/*\n " + headerTitle + "\n\n")
	o.str(" Source Server         : " + commentSafe(opts.ConnectionName) + "\n")
	o.str(" Source Server Type    : PostgreSQL\n")
	o.str(" Source Server Version : " + verNum + " (" + commentSafe(verText) + ")\n")
	o.str(" Source Host           : " + commentSafe(opts.HostLabel) + "\n")
	o.str(" Source Catalog        : " + commentSafe(catalog) + "\n")
	o.str(" Source Schema         : " + commentSafe(schema) + "\n\n")
	o.str(" Target Server Type    : PostgreSQL\n")
	o.str(" Target Server Version : " + verNum + " (" + commentSafe(verText) + ")\n")
	o.str(" File Encoding         : 65001\n\n")
	o.str(" Date: " + now.UTC().Format("02/01/2006 15:04:05") + " UTC\n*/\n\n")
}

// setPath 文件里切换到某个模式（只有多模式导出时写）。
func (e *pgExporter) setPath(schema string) {
	if !e.multi || e.cur == schema {
		return
	}
	e.cur = schema
	e.o.str("SET search_path = " + pg.QuoteIdent(schema) + ", pg_catalog;\n")
}

func (e *pgExporter) load(schema string) (*pgSchemaObjects, error) {
	ctx, q := e.ctx, e.conn
	if err := pgSearchPath(ctx, e.conn, schema); err != nil {
		return nil, err
	}
	so := &pgSchemaObjects{name: schema}
	var err error
	if so.rels, err = pg.LoadRelations(ctx, q, e.verNum, schema, ""); err != nil {
		return nil, err
	}
	if len(e.opts.Tables) > 0 {
		want := map[string]bool{}
		for _, t := range e.opts.Tables {
			want[t] = true
		}
		var keep []*pg.Relation
		for _, r := range so.rels {
			if want[r.Name] {
				keep = append(keep, r)
			}
		}
		so.rels = keep
	}
	if so.seqs, err = pg.LoadSequences(ctx, q, schema, ""); err != nil {
		return nil, err
	}
	if len(e.opts.Tables) == 0 {
		if so.routines, err = pg.LoadRoutines(ctx, q, schema, "", true); err != nil {
			return nil, err
		}
		if so.types, err = pg.LoadTypes(ctx, q, e.verNum, schema, ""); err != nil {
			return nil, err
		}
		if so.exts, err = pg.LoadExtensions(ctx, q, schema); err != nil {
			return nil, err
		}
	} else {
		// 只导部分表：只带这些表拥有的序列
		owned := map[string]bool{}
		for _, r := range so.rels {
			owned[r.Name] = true
		}
		var keep []*pg.Sequence
		for _, s := range so.seqs {
			if s.OwnerSchema == schema && owned[s.OwnerTable] {
				keep = append(keep, s)
			}
		}
		so.seqs = keep
	}
	return so, nil
}

// order 把 pre-data 对象按依赖排序（Kahn 拓扑排序，同层按 类型 → 函数 → 序列 → 表 → 视图 → 物化视图 与名称）。
func (e *pgExporter) order(all []*pgSchemaObjects) ([]*pgObj, error) {
	var objs []*pgObj
	byKey := map[string]*pgObj{}
	add := func(o *pgObj) {
		o.deps = map[string]bool{}
		objs = append(objs, o)
		byKey[o.key] = o
	}
	schemaIdx := map[string]int{}
	for i, so := range all {
		schemaIdx[so.name] = i
		for _, t := range so.types {
			add(&pgObj{key: "type:" + strconv.FormatInt(t.OID, 10), prio: 1, schema: so.name, name: t.Name, typ: t})
		}
		for _, r := range so.routines {
			add(&pgObj{key: "proc:" + strconv.FormatInt(r.OID, 10), prio: 2, schema: so.name, name: r.Signature(), rt: r})
		}
		for _, s := range so.seqs {
			if s.Identity {
				continue // identity 序列随表创建
			}
			add(&pgObj{key: "seq:" + so.name + "." + s.Name, prio: 3, schema: so.name, name: s.Name, seq: s})
		}
		for _, r := range so.rels {
			p := 4
			switch r.Kind {
			case "S":
				continue
			case "v":
				p = 5
			case "m":
				p = 6
			}
			add(&pgObj{key: "rel:" + strconv.FormatInt(r.OID, 10), prio: p, schema: so.name, name: r.Name, rel: r})
		}
	}
	if len(objs) == 0 {
		return nil, nil
	}
	// 关系 oid → 序列对象（序列也是 pg_class）
	relOID := map[int64]string{}
	var names []string
	for _, so := range all {
		names = append(names, so.name)
	}
	rows, err := e.conn.QueryContext(e.ctx, `SELECT c.oid::bigint, n.nspname, c.relname, c.relkind::text, COALESCE(c.reltype, 0)::bigint FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S', 'c')`, names)
	if err != nil {
		return nil, err
	}
	rowType := map[int64]string{} // 表的行类型 oid → rel 键
	for rows.Next() {
		var oid, reltype int64
		var ns, name, kind string
		if err := rows.Scan(&oid, &ns, &name, &kind, &reltype); err != nil {
			rows.Close()
			return nil, err
		}
		switch kind {
		case "S":
			relOID[oid] = "seq:" + ns + "." + name
		case "c":
			// 组合类型的 pg_class：映射到它的 pg_type（类型键在下面由 reltype 补上）
			relOID[oid] = "type:" + strconv.FormatInt(reltype, 10)
		default:
			relOID[oid] = "rel:" + strconv.FormatInt(oid, 10)
			rowType[reltype] = "rel:" + strconv.FormatInt(oid, 10)
		}
	}
	rows.Close()
	// 数组类型 → 元素类型
	arrayOf := map[int64]int64{}
	if rows, err := e.conn.QueryContext(e.ctx, `SELECT t.typarray::bigint, t.oid::bigint FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
		WHERE n.nspname = ANY($1) AND t.typarray <> 0`, names); err == nil {
		for rows.Next() {
			var arr, elem int64
			if rows.Scan(&arr, &elem) == nil {
				arrayOf[arr] = elem
			}
		}
		rows.Close()
	}
	typeKey := func(oid int64) string {
		if el, ok := arrayOf[oid]; ok {
			oid = el
		}
		if k, ok := rowType[oid]; ok {
			return k
		}
		return "type:" + strconv.FormatInt(oid, 10)
	}
	// 依赖的「拥有者」：视图的规则、列默认值、检查约束、域约束
	owner := map[string]string{}
	if rows, err := e.conn.QueryContext(e.ctx, `SELECT 'pg_rewrite', r.oid::bigint, r.ev_class::bigint FROM pg_rewrite r JOIN pg_class c ON c.oid = r.ev_class JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = ANY($1)
		UNION ALL SELECT 'pg_attrdef', ad.oid::bigint, ad.adrelid::bigint FROM pg_attrdef ad JOIN pg_class c ON c.oid = ad.adrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = ANY($1)
		UNION ALL SELECT 'pg_constraint', con.oid::bigint, con.conrelid::bigint FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = ANY($1) AND con.contype = 'c'
		UNION ALL SELECT 'pg_constraint_t', con.oid::bigint, con.contypid::bigint FROM pg_constraint con JOIN pg_type t ON t.oid = con.contypid JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = ANY($1)`, names); err == nil {
		for rows.Next() {
			var cls string
			var oid, target int64
			if rows.Scan(&cls, &oid, &target) != nil {
				continue
			}
			switch cls {
			case "pg_rewrite", "pg_attrdef", "pg_constraint":
				if k, ok := relOID[target]; ok {
					owner[strings.TrimSuffix(cls, "_t")+":"+strconv.FormatInt(oid, 10)] = k
				}
			case "pg_constraint_t":
				owner["pg_constraint:"+strconv.FormatInt(oid, 10)] = "type:" + strconv.FormatInt(target, 10)
			}
		}
		rows.Close()
	}
	keyOf := func(cls string, oid int64) string {
		switch cls {
		case "pg_class":
			return relOID[oid]
		case "pg_type":
			return typeKey(oid)
		case "pg_proc":
			return "proc:" + strconv.FormatInt(oid, 10)
		case "pg_rewrite", "pg_attrdef", "pg_constraint":
			return owner[cls+":"+strconv.FormatInt(oid, 10)]
		}
		return ""
	}
	drows, err := e.conn.QueryContext(e.ctx, `SELECT d.classid::regclass::text, d.objid::bigint, d.refclassid::regclass::text, d.refobjid::bigint FROM pg_depend d
		WHERE d.deptype = 'n' AND d.classid IN ('pg_class'::regclass, 'pg_type'::regclass, 'pg_proc'::regclass, 'pg_rewrite'::regclass, 'pg_attrdef'::regclass, 'pg_constraint'::regclass)
		AND d.refclassid IN ('pg_class'::regclass, 'pg_type'::regclass, 'pg_proc'::regclass)`)
	if err != nil {
		return nil, err
	}
	for drows.Next() {
		var cls, rcls string
		var oid, roid int64
		if err := drows.Scan(&cls, &oid, &rcls, &roid); err != nil {
			drows.Close()
			return nil, err
		}
		from, to := keyOf(cls, oid), keyOf(rcls, roid)
		if from == "" || to == "" || from == to {
			continue
		}
		if a, b := byKey[from], byKey[to]; a != nil && b != nil {
			a.deps[to] = true
		}
	}
	drows.Close()
	// 继承与分区：子表在父表之后
	relKey := map[string]string{}
	for _, o := range objs {
		if o.rel != nil {
			relKey[o.schema+"\x00"+o.name] = o.key
		}
	}
	for _, o := range objs {
		if o.rel == nil {
			continue
		}
		var parents []pg.QName
		if o.rel.Parent != nil {
			parents = append(parents, *o.rel.Parent)
		}
		parents = append(parents, o.rel.Inherits...)
		for _, p := range parents {
			if k, ok := relKey[p.Schema+"\x00"+p.Name]; ok {
				o.deps[k] = true
			}
		}
	}
	// Kahn 排序
	less := func(a, b *pgObj) bool {
		if a.prio != b.prio {
			return a.prio < b.prio
		}
		if schemaIdx[a.schema] != schemaIdx[b.schema] {
			return schemaIdx[a.schema] < schemaIdx[b.schema]
		}
		return a.name < b.name
	}
	indeg := map[string]int{}
	rdeps := map[string][]*pgObj{}
	for _, o := range objs {
		for d := range o.deps {
			indeg[o.key]++
			rdeps[d] = append(rdeps[d], o)
		}
	}
	var ready, out []*pgObj
	for _, o := range objs {
		if indeg[o.key] == 0 {
			ready = append(ready, o)
		}
	}
	done := map[string]bool{}
	for len(out) < len(objs) {
		if len(ready) == 0 {
			// 有环：按优先级取一个没排的（服务器建对象时自己会报错，比静默丢对象好）
			var rest []*pgObj
			for _, o := range objs {
				if !done[o.key] {
					rest = append(rest, o)
				}
			}
			sort.Slice(rest, func(i, j int) bool { return less(rest[i], rest[j]) })
			ready = append(ready, rest[0])
			indeg[rest[0].key] = 0
		}
		sort.Slice(ready, func(i, j int) bool { return less(ready[i], ready[j]) })
		o := ready[0]
		ready = ready[1:]
		if done[o.key] {
			continue
		}
		done[o.key] = true
		o.order = len(out)
		out = append(out, o)
		for _, r := range rdeps[o.key] {
			indeg[r.key]--
			if indeg[r.key] == 0 && !done[r.key] {
				ready = append(ready, r)
			}
		}
	}
	return out, nil
}

// drops 按依赖倒序删掉已有对象（DROP … IF EXISTS，不加 CASCADE，不误删依赖它们的其他对象）。
// 先删这些表上的外键（表之间可能互相引用），再删对象。
func (e *pgExporter) drops(objs []*pgObj) {
	if len(objs) == 0 {
		return
	}
	e.o.section("Drop existing objects")
	for _, ob := range objs {
		if ob.rel == nil {
			continue
		}
		for _, k := range ob.rel.Constraints {
			if k.Type == "f" && k.IsLocal && !k.HasParent {
				e.setPath(ob.schema)
				e.o.str("ALTER TABLE IF EXISTS ONLY " + pg.QuoteIdent(ob.rel.Name) + " DROP CONSTRAINT IF EXISTS " + pg.QuoteIdent(k.Name) + ";\n")
			}
		}
	}
	for i := len(objs) - 1; i >= 0; i-- {
		ob := objs[i]
		e.setPath(ob.schema)
		switch {
		case ob.rel != nil:
			if ob.rel.Parent != nil {
				continue // 删父表时一起删
			}
			kind := map[string]string{"r": "TABLE", "p": "TABLE", "f": "FOREIGN TABLE", "v": "VIEW", "m": "MATERIALIZED VIEW"}[ob.rel.Kind]
			e.o.str("DROP " + kind + " IF EXISTS " + pg.QuoteIdent(ob.rel.Name) + ";\n")
		case ob.seq != nil:
			e.o.str("DROP SEQUENCE IF EXISTS " + pg.QuoteIdent(ob.seq.Name) + ";\n")
		case ob.rt != nil:
			kind := map[string]string{"p": "PROCEDURE", "a": "AGGREGATE"}[ob.rt.Kind]
			if kind == "" {
				kind = "FUNCTION"
			}
			e.o.str("DROP " + kind + " IF EXISTS " + pg.QuoteIdent(ob.rt.Name) + "(" + ob.rt.Args + ");\n")
		case ob.typ != nil:
			kind := "TYPE"
			if ob.typ.Kind == "d" {
				kind = "DOMAIN"
			}
			e.o.str("DROP " + kind + " IF EXISTS " + pg.QuoteIdent(ob.typ.Name) + ";\n")
		}
	}
}

func (e *pgExporter) preData(ob *pgObj, dbm *DBManifest) error {
	e.setPath(ob.schema)
	st := e.st
	switch {
	case ob.typ != nil:
		t := ob.typ
		kind := "Type"
		if t.Kind == "d" {
			kind = "Domain"
		}
		e.o.section(kind + " structure for " + t.Name)
		e.o.str(st.CreateType(t) + ";\n")
		if t.Comment != "" {
			obj := "TYPE"
			if t.Kind == "d" {
				obj = "DOMAIN"
			}
			e.o.str("COMMENT ON " + obj + " " + pg.QuoteIdent(t.Name) + " IS " + pg.QuoteString(t.Comment) + ";\n")
		}
	case ob.rt != nil:
		r := ob.rt
		kind := "Function"
		obj := "FUNCTION"
		switch r.Kind {
		case "p":
			kind, obj = "Procedure", "PROCEDURE"
		case "a":
			kind, obj = "Aggregate", "AGGREGATE"
		}
		e.o.section(kind + " structure for " + r.Name)
		if r.Kind == "a" {
			def, err := pgAggregateDef(e.ctx, e.conn, r)
			if err != nil {
				return err
			}
			e.o.str(def + ";\n")
		} else {
			e.o.str(st.FunctionDef(r) + ";\n")
		}
		if r.Comment != "" {
			e.o.str("COMMENT ON " + obj + " " + pg.QuoteIdent(r.Name) + "(" + r.Args + ") IS " + pg.QuoteString(r.Comment) + ";\n")
		}
		dbm.Routines++
	case ob.seq != nil:
		s := ob.seq
		e.o.section("Sequence structure for " + s.Name)
		e.o.str(st.CreateSequence(s) + ";\n")
		if s.Comment != "" {
			e.o.str("COMMENT ON SEQUENCE " + pg.QuoteIdent(s.Name) + " IS " + pg.QuoteString(s.Comment) + ";\n")
		}
	case ob.rel != nil:
		r := ob.rel
		switch r.Kind {
		case "v", "m":
			kind := "View"
			if r.Kind == "m" {
				kind = "Materialized View"
			}
			e.o.section(kind + " structure for " + r.Name)
			e.o.str(st.CreateView(r, false) + ";\n")
			for _, c := range st.Comments(r, false) {
				e.o.str(c + ";\n")
			}
			dbm.Views++
		default:
			e.o.section("Table structure for " + r.Name)
			e.o.str(st.CreateTable(r, e.identitySeqs(r), false, false) + ";\n")
			if r.Tablespace != "" {
				e.o.str("-- Tablespace: " + commentSafe(r.Tablespace) + "\n")
			}
			for _, c := range st.Comments(r, false) {
				if strings.HasPrefix(c, "COMMENT ON CONSTRAINT") || strings.HasPrefix(c, "COMMENT ON TRIGGER") {
					continue // 约束与触发器在 post-data 之后才有
				}
				e.o.str(c + ";\n")
			}
		}
	}
	return e.o.err
}

// identitySeqs 表的 identity 列用到的序列（导出时带完整参数）。
func (e *pgExporter) identitySeqs(r *pg.Relation) []*pg.Sequence {
	rows, err := e.conn.QueryContext(e.ctx, `SELECT c.relname, format_type(s.seqtypid, NULL), s.seqstart, s.seqincrement, s.seqmin, s.seqmax, s.seqcache, s.seqcycle, a.attname
		FROM pg_depend d JOIN pg_class c ON c.oid = d.objid JOIN pg_sequence s ON s.seqrelid = c.oid
		JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
		WHERE d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass AND d.refobjid = $1::oid AND d.deptype = 'i'`, r.OID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*pg.Sequence
	for rows.Next() {
		s := &pg.Sequence{Schema: r.Schema, OwnerSchema: r.Schema, OwnerTable: r.Name, Identity: true}
		if rows.Scan(&s.Name, &s.Type, &s.Start, &s.Inc, &s.Min, &s.Max, &s.Cache, &s.Cycle, &s.OwnerColumn) == nil {
			out = append(out, s)
		}
	}
	return out
}

func pgAggregateDef(ctx context.Context, conn *sql.Conn, r *pg.Routine) (string, error) {
	var sfunc, stype, ffunc, initcond, combine string
	err := conn.QueryRowContext(ctx, `SELECT a.aggtransfn::regproc::text, format_type(a.aggtranstype, NULL),
		CASE WHEN a.aggfinalfn <> 0 THEN a.aggfinalfn::regproc::text ELSE '' END, COALESCE(a.agginitval, ''),
		CASE WHEN a.aggcombinefn <> 0 THEN a.aggcombinefn::regproc::text ELSE '' END
		FROM pg_aggregate a WHERE a.aggfnoid = $1::oid`, r.OID).Scan(&sfunc, &stype, &ffunc, &initcond, &combine)
	if err != nil {
		return "", err
	}
	opts := []string{"SFUNC = " + sfunc, "STYPE = " + stype}
	if ffunc != "" {
		opts = append(opts, "FINALFUNC = "+ffunc)
	}
	if initcond != "" {
		opts = append(opts, "INITCOND = "+pg.QuoteString(initcond))
	}
	if combine != "" {
		opts = append(opts, "COMBINEFUNC = "+combine)
	}
	return "CREATE AGGREGATE " + pg.QuoteIdent(r.Name) + "(" + r.Args + ") (\n  " + strings.Join(opts, ",\n  ") + "\n)", nil
}

// pgCol 是导出数据时一列的处理方式。
type pgCol struct {
	name    string
	numeric bool // 数值类型：INSERT 里不加引号（NaN、Infinity 除外）
	boolean bool
}

func pgDataColumns(r *pg.Relation) []pgCol {
	var cols []pgCol
	for _, c := range r.Columns {
		if c.Generated != "" {
			continue
		}
		tn, tt := c.TypName, c.TypType
		if tt == "d" && c.BaseName != "" {
			tn = c.BaseName
		}
		pc := pgCol{name: c.Name}
		switch tn {
		case "int2", "int4", "int8", "numeric", "oid":
			// 浮点数一律加引号：不加引号的 -0 会被当成整数 0，丢掉负号
			pc.numeric = true
		case "bool":
			pc.boolean = true
		}
		cols = append(cols, pc)
	}
	return cols
}

func pgHasIdentityAlways(r *pg.Relation) bool {
	for _, c := range r.Columns {
		if c.Identity == "a" {
			return true
		}
	}
	return false
}

// copyCommand COPY 表 (列) TO STDOUT（表名限定模式，不受 search_path 影响）。
func copyCommand(r *pg.Relation, cols []pgCol, dir string) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = pg.QuoteIdent(c.name)
	}
	return "COPY " + pg.QuoteIdent(r.Schema) + "." + pg.QuoteIdent(r.Name) + " (" + strings.Join(names, ", ") + ") " + dir
}

// copyLineWriter 把 COPY 文本输出按行交给 fn（行不含换行符）。
type copyLineWriter struct {
	buf []byte
	fn  func(line []byte) error
}

func (w *copyLineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.buf = append(w.buf, p...)
			break
		}
		var line []byte
		if len(w.buf) > 0 {
			w.buf = append(w.buf, p[:i]...)
			line = w.buf
		} else {
			line = p[:i]
		}
		if err := w.fn(line); err != nil {
			return 0, err
		}
		w.buf = w.buf[:0]
		p = p[i+1:]
	}
	return n, nil
}

// copyFields 解析一行 COPY 文本：返回每个字段（nil 表示 NULL）。字段内容已去掉转义。
func copyFields(line []byte, dst [][]byte, scratch []byte) ([][]byte, []byte) {
	dst = dst[:0]
	scratch = scratch[:0]
	start := 0
	for i := 0; i <= len(line); i++ {
		if i < len(line) && line[i] != '\t' {
			continue
		}
		f := line[start:i]
		if len(f) == 2 && f[0] == '\\' && f[1] == 'N' {
			dst = append(dst, nil)
		} else if bytes.IndexByte(f, '\\') < 0 {
			dst = append(dst, f)
		} else {
			s := len(scratch)
			for j := 0; j < len(f); j++ {
				c := f[j]
				if c != '\\' || j+1 >= len(f) {
					scratch = append(scratch, c)
					continue
				}
				j++
				switch f[j] {
				case 'b':
					scratch = append(scratch, '\b')
				case 'f':
					scratch = append(scratch, '\f')
				case 'n':
					scratch = append(scratch, '\n')
				case 'r':
					scratch = append(scratch, '\r')
				case 't':
					scratch = append(scratch, '\t')
				case 'v':
					scratch = append(scratch, '\v')
				case 'x':
					v := 0
					k := 0
					for k < 2 && j+1 < len(f) && isHex(f[j+1]) {
						v = v*16 + hexVal(f[j+1])
						j++
						k++
					}
					scratch = append(scratch, byte(v))
				default:
					if f[j] >= '0' && f[j] <= '7' {
						v := 0
						k := 0
						for k < 3 && j < len(f) && f[j] >= '0' && f[j] <= '7' {
							v = v*8 + int(f[j]-'0')
							j++
							k++
						}
						j--
						scratch = append(scratch, byte(v))
					} else {
						scratch = append(scratch, f[j])
					}
				}
			}
			dst = append(dst, scratch[s:len(scratch):len(scratch)])
		}
		start = i + 1
	}
	return dst, scratch
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	}
	return int(c-'A') + 10
}

// hashCopyRow 把一行（解析后的字段）计入哈希。与 pgChecksum 共用。
func hashCopyRow(h *rowHasher, fields [][]byte) {
	h.reset()
	for _, f := range fields {
		if f == nil {
			h.null()
		} else {
			h.val('s', f)
		}
	}
	h.endRow()
}

// appendPGLiteral 写出一个值的 SQL 字面量。
func appendPGLiteral(b []byte, c pgCol, v []byte) []byte {
	if v == nil {
		return append(b, "NULL"...)
	}
	switch {
	case c.numeric:
		s := string(v)
		if s == "NaN" || s == "Infinity" || s == "-Infinity" {
			return append(append(append(b, '\''), v...), '\'')
		}
		return append(b, v...)
	case c.boolean:
		if len(v) == 1 && v[0] == 't' {
			return append(b, "true"...)
		}
		if len(v) == 1 && v[0] == 'f' {
			return append(b, "false"...)
		}
	}
	b = append(b, '\'')
	for _, ch := range v {
		if ch == '\'' {
			b = append(b, '\'', '\'')
		} else {
			b = append(b, ch)
		}
	}
	return append(b, '\'')
}

// data 导出一张表的数据，返回清单（行数与内容哈希）。
func (e *pgExporter) data(r *pg.Relation) (TableManifest, error) {
	tm := TableManifest{Name: r.Name}
	cols := pgDataColumns(r)
	e.setPath(r.Schema)
	e.prog.p.Database, e.prog.p.Table = r.Schema, r.Name
	e.o.section("Records of " + r.Name)
	var h rowHasher
	if len(cols) == 0 {
		// 没有可导出的列（零列表或全是生成列）：每行写一条 DEFAULT VALUES（pg_dump 在这种表上会丢行）
		var n int64
		if err := e.conn.QueryRowContext(e.ctx, "SELECT count(*) FROM ONLY "+pg.QuoteIdent(r.Schema)+"."+pg.QuoteIdent(r.Name)).Scan(&n); err != nil {
			return tm, err
		}
		if n > 0 {
			e.o.str("BEGIN;\n")
			line := "INSERT INTO " + pg.QuoteIdent(r.Name) + " DEFAULT VALUES;\n"
			for i := int64(0); i < n; i++ {
				h.reset()
				h.endRow()
				e.o.str(line)
			}
			e.o.str("COMMIT;\n")
		}
		tm.Rows, tm.Hash = h.rows, h.String()
		e.prog.p.TablesDone++
		e.prog.emit(false)
		return tm, nil
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = pg.QuoteIdent(c.name)
	}
	target := pg.QuoteIdent(r.Name)
	insertHead := "INSERT INTO " + target + " (" + strings.Join(names, ", ") + ")"
	if pgHasIdentityAlways(r) {
		insertHead += " OVERRIDING SYSTEM VALUE"
	}
	insertHead += " VALUES "
	useCopy := e.opts.PGCopy
	var fields [][]byte
	var scratch []byte
	var stmt []byte
	stmtRows := 0
	var txBytes int64
	maxStmt := e.opts.MaxStatementBytes
	flushStmt := func() {
		if stmtRows > 0 {
			stmt = append(stmt, ";\n"...)
			e.o.write(stmt)
			txBytes += int64(len(stmt))
			stmt, stmtRows = stmt[:0], 0
		}
	}
	if useCopy {
		e.o.str("COPY " + target + " (" + strings.Join(names, ", ") + ") FROM stdin;\n")
	} else {
		e.o.str("BEGIN;\n")
	}
	var row []byte
	err := withPgConn(e.conn, func(pc *pgconn.PgConn) error {
		lw := &copyLineWriter{fn: func(line []byte) error {
			fields, scratch = copyFields(line, fields, scratch)
			hashCopyRow(&h, fields)
			e.prog.p.Rows++
			if useCopy {
				e.o.write(line)
				e.o.str("\n")
			} else {
				row = row[:0]
				row = append(row, '(')
				for i, f := range fields {
					if i > 0 {
						row = append(row, ", "...)
					}
					// bytea 的 COPY 文本去掉一层转义后是 \x…，正好是 bytea 的输入格式，按字符串字面量写
					row = appendPGLiteral(row, cols[min(i, len(cols)-1)], f)
				}
				row = append(row, ')')
				if e.opts.ExtendedInsert {
					if stmtRows > 0 && len(stmt)+len(row)+2 > maxStmt {
						flushStmt()
					}
					if stmtRows == 0 {
						stmt = append(stmt, insertHead...)
					} else {
						stmt = append(stmt, ", "...)
					}
					stmt = append(stmt, row...)
					stmtRows++
				} else {
					e.o.str(insertHead)
					e.o.write(row)
					e.o.str(";\n")
					txBytes += int64(len(insertHead) + len(row) + 2)
				}
				if txBytes >= txnChunkBytes {
					flushStmt()
					e.o.str("COMMIT;\nBEGIN;\n")
					txBytes = 0
				}
			}
			e.prog.p.Bytes = e.o.n
			e.prog.emit(false)
			return e.o.err
		}}
		_, err := pc.CopyTo(e.ctx, lw, copyCommand(r, cols, "TO STDOUT"))
		return err
	})
	if err != nil {
		return tm, fmt.Errorf("读取 %s.%s 的数据：%w", r.Schema, r.Name, err)
	}
	if useCopy {
		e.o.str("\\.\n")
	} else {
		flushStmt()
		e.o.str("COMMIT;\n")
	}
	tm.Rows, tm.Hash = h.rows, h.String()
	e.prog.p.TablesDone++
	e.prog.emit(false)
	return tm, e.o.err
}

// sequenceValues 写出序列的当前值（含 identity 序列）。
func (e *pgExporter) sequenceValues(so *pgSchemaObjects) error {
	first := true
	for _, s := range so.seqs {
		v, called, err := pg.SequenceValue(e.ctx, e.conn, s.Schema, s.Name)
		if err != nil {
			return err
		}
		if first {
			e.setPath(so.name)
			e.o.section("Sequence values for " + so.name)
			first = false
		}
		e.o.str("SELECT setval(" + pg.QuoteString(pg.QuoteIdent(s.Name)) + ", " + strconv.FormatInt(v, 10) + ", " + strconv.FormatBool(called) + ");\n")
	}
	return nil
}

// postData 约束、索引、外键、触发器、物化视图刷新、RLS、序列归属、注释。
func (e *pgExporter) postData(objs []*pgObj, dbm map[string]*DBManifest) {
	st := e.st
	var rels []*pg.Relation
	for _, ob := range objs {
		if ob.rel != nil {
			rels = append(rels, ob.rel)
		}
	}
	// 主键、唯一、排除约束
	for _, r := range rels {
		var lines []string
		for i := range r.Constraints {
			k := &r.Constraints[i]
			if !k.IsLocal || k.HasParent || (k.Type != "p" && k.Type != "u" && k.Type != "x") {
				continue
			}
			lines = append(lines, st.AddConstraint(r, k)+";")
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.section(constraintTitle(r) + " for table " + r.Name)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
	}
	// 索引
	for _, r := range rels {
		var lines []string
		for i := range r.Indexes {
			ix := &r.Indexes[i]
			if ix.ConType != "" || ix.IsPartition {
				continue
			}
			def := st.IndexDef(r, ix)
			if r.Kind == "p" {
				def = strings.Replace(def, " ON ONLY ", " ON ", 1)
			}
			lines = append(lines, def+";")
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.section("Indexes structure for table " + r.Name)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
	}
	// 外键、没校验过的检查约束
	for _, r := range rels {
		var lines []string
		for i := range r.Constraints {
			k := &r.Constraints[i]
			if !k.IsLocal || k.HasParent {
				continue
			}
			if k.Type == "f" || k.Type == "c" && !k.Validated {
				lines = append(lines, st.AddConstraint(r, k)+";")
			}
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.section("Foreign Keys structure for table " + r.Name)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
	}
	// 触发器
	for _, r := range rels {
		var lines []string
		for i := range r.Triggers {
			t := &r.Triggers[i]
			if t.Cloned {
				continue
			}
			lines = append(lines, t.Def+";")
			if x := st.TriggerExtra(r, t); x != "" {
				lines = append(lines, x+";")
			}
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.section("Triggers structure for table " + r.Name)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
		for _, t := range r.Triggers {
			if !t.Cloned && dbm[r.Schema] != nil {
				dbm[r.Schema].Triggers++
			}
		}
	}
	// 物化视图数据
	for _, r := range rels {
		if r.Kind == "m" && r.Populated && !e.opts.NoData {
			e.setPath(r.Schema)
			e.o.section("Materialized View data for " + r.Name)
			e.o.str("REFRESH MATERIALIZED VIEW " + pg.QuoteIdent(r.Name) + ";\n")
		}
	}
	// 行级安全
	for _, r := range rels {
		var lines []string
		if r.RLS {
			lines = append(lines, "ALTER TABLE "+st.RelName(r)+" ENABLE ROW LEVEL SECURITY;")
		}
		if r.ForceRLS {
			lines = append(lines, "ALTER TABLE "+st.RelName(r)+" FORCE ROW LEVEL SECURITY;")
		}
		for i := range r.Policies {
			lines = append(lines, st.PolicyDef(r, &r.Policies[i])+";")
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.section("Row Level Security for table " + r.Name)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
	}
	// 序列归属
	var owned []string
	cur := ""
	for _, ob := range objs {
		if ob.seq != nil {
			if o := st.SequenceOwnedBy(ob.seq); o != "" {
				if ob.schema != cur && e.multi {
					owned = append(owned, "SET search_path = "+pg.QuoteIdent(ob.schema)+", pg_catalog;")
					cur = ob.schema
				}
				owned = append(owned, o+";")
			}
		}
	}
	if len(owned) > 0 {
		e.o.section("Alter sequences owned by")
		e.o.str(strings.Join(owned, "\n") + "\n")
		if cur != "" {
			e.cur = cur
		}
	}
	// 约束、索引、触发器上的注释
	for _, r := range rels {
		var lines []string
		for _, c := range st.Comments(r, true) {
			if strings.HasPrefix(c, "COMMENT ON CONSTRAINT") || strings.HasPrefix(c, "COMMENT ON INDEX") || strings.HasPrefix(c, "COMMENT ON TRIGGER") {
				lines = append(lines, c+";")
			}
		}
		if len(lines) > 0 {
			e.setPath(r.Schema)
			e.o.str(strings.Join(lines, "\n") + "\n")
		}
	}
}

func constraintTitle(r *pg.Relation) string {
	for _, k := range r.Constraints {
		if k.Type == "p" {
			return "Primary Key structure"
		}
	}
	return "Uniques structure"
}

// pgChecksum 一张表的行数与内容哈希（与导出时写进清单的算法相同）。
func pgChecksum(ctx context.Context, conn *sql.Conn, schema, table string) (int64, string, error) {
	if err := pgSetSession(ctx, conn); err != nil {
		return 0, "", err
	}
	var vn string
	if err := conn.QueryRowContext(ctx, "SELECT current_setting('server_version_num')").Scan(&vn); err != nil {
		return 0, "", err
	}
	n, _ := strconv.Atoi(vn)
	rels, err := pg.LoadRelations(ctx, conn, n, schema, table)
	if err != nil {
		return 0, "", err
	}
	var r *pg.Relation
	for _, x := range rels {
		if x.Kind != "S" {
			r = x
		}
	}
	if r == nil {
		return 0, "", fmt.Errorf("表 %s.%s 不存在", schema, table)
	}
	cols := pgDataColumns(r)
	var h rowHasher
	if len(cols) == 0 {
		var cnt int64
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM ONLY "+pg.QuoteIdent(schema)+"."+pg.QuoteIdent(table)).Scan(&cnt); err != nil {
			return 0, "", err
		}
		for i := int64(0); i < cnt; i++ {
			h.reset()
			h.endRow()
		}
		return h.rows, h.String(), nil
	}
	var fields [][]byte
	var scratch []byte
	err = withPgConn(conn, func(pc *pgconn.PgConn) error {
		lw := &copyLineWriter{fn: func(line []byte) error {
			fields, scratch = copyFields(line, fields, scratch)
			hashCopyRow(&h, fields)
			return nil
		}}
		_, err := pc.CopyTo(ctx, lw, copyCommand(r, cols, "TO STDOUT"))
		return err
	})
	if err != nil {
		return 0, "", isCanceled(ctx, err)
	}
	return h.rows, h.String(), nil
}
