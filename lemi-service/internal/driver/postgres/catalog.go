package postgres

// 从系统目录批量读取一个模式（或其中一个对象）的结构。表结构页、DDL、设计器与自研导出器共用；
// 每类信息一条查询（按模式过滤），一个模式有上千张表时也只是十来次往返。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Querier 是 *sql.DB、*sql.Conn、*sql.Tx 的公共部分。
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Column 是一列（系统目录的原始信息）。
type Column struct {
	Num        int
	Name       string
	Type       string // format_type
	TypName    string
	TypType    string
	TypCat     string
	BaseName   string // 域的基类型
	BaseType   string
	BaseCat    string
	NotNull    bool
	Default    string // pg_get_expr，空 = 没有默认值（生成列的表达式也在这里）
	HasDefault bool
	Identity   string // a = ALWAYS，d = BY DEFAULT
	Generated  string // s = STORED，v = VIRTUAL（PostgreSQL 18）
	Comment    string
	Collation  string // 与类型默认不同时的排序规则（已引用）
	TypMod     int
	Enum       []string
	Sequence   string // serial / identity 列的序列（已引用的限定名）
	IsLocal    bool
	InhCount   int
}

// Kind 前端用的 kind。
func (c *Column) Kind() string {
	if c.TypType == "d" && c.BaseName != "" {
		return kindOf(c.BaseName, c.BaseType, c.BaseCat)
	}
	return kindOf(c.TypName, c.TypType, c.TypCat)
}

// Constraint 是约束（主键 p、唯一 u、外键 f、检查 c、排除 x）。
type Constraint struct {
	Name       string
	Type       string
	Def        string
	Validated  bool
	NoInherit  bool
	IsLocal    bool
	InhCount   int
	Cols       []string
	RefSchema  string
	RefTable   string
	RefCols    []string
	UpdType    string
	DelType    string
	MatchType  string
	Deferrable bool
	Deferred   bool
	Index      string
	Comment    string
	HasParent  bool // 分区表上的约束由父表约束带出来（conparentid ≠ 0）
}

// Index 是索引。
type Index struct {
	Name        string
	Unique      bool
	Primary     bool
	AM          string
	Def         string
	Pred        string
	KeyCols     []string // 表达式元素为空串
	IncCols     []string
	Comment     string
	ConType     string // 由约束建出：p / u / x
	Tablespace  string
	Valid       bool
	IsPartition bool // 分区表父索引的子索引（随父索引自动创建）
}

// HasExpr 是否含表达式元素。
func (ix *Index) HasExpr() bool {
	for _, c := range ix.KeyCols {
		if c == "" {
			return true
		}
	}
	return false
}

// Trigger 是触发器。
type Trigger struct {
	Name    string
	Def     string
	Enabled string // O 启用 / D 禁用 / R 复制时 / A 总是
	Type    int
	Comment string
	Cloned  bool // 分区从父表复制的触发器
}

// Policy 是行级安全策略。
type Policy struct {
	Name       string
	Cmd        string
	Permissive bool
	Roles      []string
	Using      string
	Check      string
}

// QName 是带模式的名字。
type QName struct{ Schema, Name string }

// String 引用后的限定名。
func (q QName) String() string { return QuoteIdent(q.Schema) + "." + QuoteIdent(q.Name) }

// Relation 是表、视图、物化视图、外部表或序列。
type Relation struct {
	OID         int64
	Schema      string
	Name        string
	Kind        string // r 表、p 分区表、f 外部表、v 视图、m 物化视图、S 序列
	Persistence string // p 普通、u unlogged
	Comment     string
	Rows        int64
	Tablespace  string
	AM          string
	RLS         bool
	ForceRLS    bool
	IsPartition bool
	Options     []string // reloptions，例如 fillfactor=70
	PartKey     string
	PartBound   string
	ViewDef     string
	Populated   bool
	Parent      *QName  // 分区子表的父表
	Inherits    []QName // 普通继承的父表
	Columns     []Column
	Constraints []Constraint
	Indexes     []Index
	Triggers    []Trigger
	Policies    []Policy
	// 外部表
	FtServer  string
	FtOptions []string
	// 视图选项（check_option 在 reloptions 里）
}

// Q 限定名。
func (r *Relation) Q() QName { return QName{r.Schema, r.Name} }

func (r *Relation) column(name string) *Column {
	for i := range r.Columns {
		if r.Columns[i].Name == name {
			return &r.Columns[i]
		}
	}
	return nil
}

func jsonStrings(s string) []string {
	var out []string
	if s == "" || s == "null" {
		return nil
	}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// LoadRelations 读取模式里的关系（table 非空时只读这一个对象），带列、约束、索引、触发器、策略、继承关系。
// kinds 为空表示 r、p、f、v、m、S 全部。
func LoadRelations(ctx context.Context, q Querier, versionNum int, schema, table string) ([]*Relation, error) {
	args := []any{schema}
	filter := ""
	if table != "" {
		args = append(args, table)
		filter = " AND c.relname = $2"
	}
	rows, err := q.QueryContext(ctx, `SELECT c.oid::bigint, c.relname, c.relkind::text, c.relpersistence::text, COALESCE(obj_description(c.oid, 'pg_class'), ''),
		GREATEST(c.reltuples, 0)::bigint, COALESCE(ts.spcname, ''), COALESCE(am.amname, ''), c.relrowsecurity, c.relforcerowsecurity,
		c.relispartition, COALESCE(to_json(c.reloptions)::text, '[]'),
		CASE WHEN c.relkind = 'p' THEN pg_get_partkeydef(c.oid) ELSE '' END,
		CASE WHEN c.relispartition THEN COALESCE(pg_get_expr(c.relpartbound, c.oid), '') ELSE '' END,
		CASE WHEN c.relkind IN ('v', 'm') THEN COALESCE(pg_get_viewdef(c.oid, true), '') ELSE '' END,
		c.relispopulated,
		COALESCE((SELECT s.srvname FROM pg_foreign_table ft JOIN pg_foreign_server s ON s.oid = ft.ftserver WHERE ft.ftrelid = c.oid), ''),
		COALESCE((SELECT to_json(ft.ftoptions)::text FROM pg_foreign_table ft WHERE ft.ftrelid = c.oid), '[]')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_tablespace ts ON ts.oid = c.reltablespace LEFT JOIN pg_am am ON am.oid = c.relam
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S')`+filter+` ORDER BY c.relname`, args...)
	if err != nil {
		return nil, err
	}
	var list []*Relation
	byOID := map[int64]*Relation{}
	for rows.Next() {
		r := &Relation{Schema: schema}
		var opts, ftopts string
		if err := rows.Scan(&r.OID, &r.Name, &r.Kind, &r.Persistence, &r.Comment, &r.Rows, &r.Tablespace, &r.AM, &r.RLS, &r.ForceRLS,
			&r.IsPartition, &opts, &r.PartKey, &r.PartBound, &r.ViewDef, &r.Populated, &r.FtServer, &ftopts); err != nil {
			rows.Close()
			return nil, err
		}
		r.Options = jsonStrings(opts)
		r.FtOptions = jsonStrings(ftopts)
		list = append(list, r)
		byOID[r.OID] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	if err := loadColumns(ctx, q, args, filter, byOID); err != nil {
		return nil, err
	}
	if err := loadConstraints(ctx, q, args, filter, byOID); err != nil {
		return nil, err
	}
	if err := loadIndexes(ctx, q, args, filter, byOID); err != nil {
		return nil, err
	}
	if err := loadTriggers(ctx, q, versionNum, args, filter, byOID); err != nil {
		return nil, err
	}
	if err := loadPolicies(ctx, q, args, filter, byOID); err != nil {
		return nil, err
	}
	if err := loadInherits(ctx, q, args, filter, byOID); err != nil {
		return nil, err
	}
	return list, nil
}

func loadColumns(ctx context.Context, q Querier, args []any, filter string, byOID map[int64]*Relation) error {
	rows, err := q.QueryContext(ctx, `SELECT a.attrelid::bigint, a.attnum, a.attname, format_type(a.atttypid, a.atttypmod), t.typname, t.typtype::text, t.typcategory::text,
		COALESCE(bt.typname, ''), COALESCE(bt.typtype::text, ''), COALESCE(bt.typcategory::text, ''),
		a.attnotnull, ad.adbin IS NOT NULL, COALESCE(pg_get_expr(ad.adbin, ad.adrelid), ''), a.attidentity::text, a.attgenerated::text,
		COALESCE(col_description(a.attrelid, a.attnum), ''),
		CASE WHEN a.attcollation <> 0 AND a.attcollation <> t.typcollation THEN
			(SELECT CASE WHEN cn.nspname = 'pg_catalog' THEN quote_ident(co.collname) ELSE quote_ident(cn.nspname) || '.' || quote_ident(co.collname) END
			 FROM pg_collation co JOIN pg_namespace cn ON cn.oid = co.collnamespace WHERE co.oid = a.attcollation) ELSE '' END,
		a.atttypmod,
		COALESCE((SELECT to_json(array_agg(e.enumlabel ORDER BY e.enumsortorder))::text FROM pg_enum e
			WHERE e.enumtypid = CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.oid END), '[]'),
		CASE WHEN c.relkind IN ('r', 'p') THEN COALESCE(pg_get_serial_sequence(quote_ident(n.nspname) || '.' || quote_ident(c.relname), a.attname), '') ELSE '' END,
		a.attislocal, a.attinhcount
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_type t ON t.oid = a.atttypid LEFT JOIN pg_type bt ON bt.oid = t.typbasetype
		LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm') AND a.attnum > 0 AND NOT a.attisdropped`+filter+`
		ORDER BY a.attrelid, a.attnum`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var col Column
		var enum string
		if err := rows.Scan(&oid, &col.Num, &col.Name, &col.Type, &col.TypName, &col.TypType, &col.TypCat, &col.BaseName, &col.BaseType, &col.BaseCat,
			&col.NotNull, &col.HasDefault, &col.Default, &col.Identity, &col.Generated, &col.Comment, &col.Collation, &col.TypMod, &enum, &col.Sequence,
			&col.IsLocal, &col.InhCount); err != nil {
			return err
		}
		col.Enum = jsonStrings(enum)
		if r := byOID[oid]; r != nil {
			r.Columns = append(r.Columns, col)
		}
	}
	return rows.Err()
}

func loadConstraints(ctx context.Context, q Querier, args []any, filter string, byOID map[int64]*Relation) error {
	rows, err := q.QueryContext(ctx, `SELECT con.conrelid::bigint, con.conname, con.contype::text, pg_get_constraintdef(con.oid, true), con.convalidated, con.connoinherit,
		con.conislocal, con.coninhcount,
		COALESCE(to_json(ARRAY(SELECT a.attname FROM unnest(con.conkey) WITH ORDINALITY u(k, o) JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = u.k ORDER BY u.o))::text, '[]'),
		COALESCE(fn.nspname, ''), COALESCE(fc.relname, ''),
		COALESCE(to_json(ARRAY(SELECT a.attname FROM unnest(con.confkey) WITH ORDINALITY u(k, o) JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = u.k ORDER BY u.o))::text, '[]'),
		con.confupdtype::text, con.confdeltype::text, con.confmatchtype::text, con.condeferrable, con.condeferred,
		COALESCE(ic.relname, ''), COALESCE(obj_description(con.oid, 'pg_constraint'), ''), con.conparentid <> 0
		FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_class fc ON fc.oid = con.confrelid LEFT JOIN pg_namespace fn ON fn.oid = fc.relnamespace
		LEFT JOIN pg_class ic ON ic.oid = con.conindid
		WHERE n.nspname = $1 AND con.contype IN ('p', 'u', 'f', 'c', 'x')`+filter+`
		ORDER BY con.conrelid, con.contype, con.conname`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var k Constraint
		var cols, refCols string
		if err := rows.Scan(&oid, &k.Name, &k.Type, &k.Def, &k.Validated, &k.NoInherit, &k.IsLocal, &k.InhCount, &cols, &k.RefSchema, &k.RefTable, &refCols,
			&k.UpdType, &k.DelType, &k.MatchType, &k.Deferrable, &k.Deferred, &k.Index, &k.Comment, &k.HasParent); err != nil {
			return err
		}
		k.Cols, k.RefCols = jsonStrings(cols), jsonStrings(refCols)
		if r := byOID[oid]; r != nil {
			r.Constraints = append(r.Constraints, k)
		}
	}
	return rows.Err()
}

func loadIndexes(ctx context.Context, q Querier, args []any, filter string, byOID map[int64]*Relation) error {
	rows, err := q.QueryContext(ctx, `SELECT i.indrelid::bigint, ic.relname, i.indisunique, i.indisprimary, am.amname, pg_get_indexdef(i.indexrelid),
		COALESCE(pg_get_expr(i.indpred, i.indrelid), ''), i.indnkeyatts, i.indnatts,
		COALESCE(to_json(ARRAY(SELECT CASE WHEN i.indkey[k - 1] = 0 THEN '' ELSE
			(SELECT a.attname FROM pg_attribute a WHERE a.attrelid = i.indrelid AND a.attnum = i.indkey[k - 1]) END
			FROM generate_series(1, i.indnatts) k ORDER BY k))::text, '[]'),
		COALESCE(obj_description(ic.oid, 'pg_class'), ''),
		COALESCE((SELECT con.contype::text FROM pg_constraint con WHERE con.conindid = i.indexrelid AND con.conrelid = i.indrelid AND con.contype IN ('p', 'u', 'x') LIMIT 1), ''),
		COALESCE(ts.spcname, ''), i.indisvalid, ic.relispartition
		FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_am am ON am.oid = ic.relam LEFT JOIN pg_tablespace ts ON ts.oid = ic.reltablespace
		WHERE n.nspname = $1`+filter+`
		ORDER BY i.indrelid, i.indisprimary DESC, ic.relname`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var ix Index
		var nkey, nall int
		var cols string
		if err := rows.Scan(&oid, &ix.Name, &ix.Unique, &ix.Primary, &ix.AM, &ix.Def, &ix.Pred, &nkey, &nall, &cols, &ix.Comment, &ix.ConType, &ix.Tablespace,
			&ix.Valid, &ix.IsPartition); err != nil {
			return err
		}
		all := jsonStrings(cols)
		if nkey > len(all) {
			nkey = len(all)
		}
		ix.KeyCols = append([]string{}, all[:nkey]...)
		ix.IncCols = append([]string{}, all[nkey:]...)
		if r := byOID[oid]; r != nil {
			r.Indexes = append(r.Indexes, ix)
		}
	}
	return rows.Err()
}

func loadTriggers(ctx context.Context, q Querier, versionNum int, args []any, filter string, byOID map[int64]*Relation) error {
	cloned := "false"
	if versionNum >= 130000 {
		cloned = "t.tgparentid <> 0"
	}
	rows, err := q.QueryContext(ctx, `SELECT t.tgrelid::bigint, t.tgname, pg_get_triggerdef(t.oid, true), t.tgenabled::text, t.tgtype::int,
		COALESCE(obj_description(t.oid, 'pg_trigger'), ''), `+cloned+`
		FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND NOT t.tgisinternal`+filter+` ORDER BY t.tgrelid, t.tgname`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var t Trigger
		if err := rows.Scan(&oid, &t.Name, &t.Def, &t.Enabled, &t.Type, &t.Comment, &t.Cloned); err != nil {
			return err
		}
		if r := byOID[oid]; r != nil {
			r.Triggers = append(r.Triggers, t)
		}
	}
	return rows.Err()
}

func loadPolicies(ctx context.Context, q Querier, args []any, filter string, byOID map[int64]*Relation) error {
	rows, err := q.QueryContext(ctx, `SELECT p.polrelid::bigint, p.polname, p.polcmd::text, p.polpermissive,
		CASE WHEN p.polroles = '{0}'::oid[] THEN '["public"]' ELSE COALESCE(to_json(ARRAY(SELECT r.rolname FROM pg_roles r WHERE r.oid = ANY(p.polroles) ORDER BY r.rolname))::text, '[]') END,
		COALESCE(pg_get_expr(p.polqual, p.polrelid), ''), COALESCE(pg_get_expr(p.polwithcheck, p.polrelid), '')
		FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1`+filter+` ORDER BY p.polrelid, p.polname`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var p Policy
		var roles string
		if err := rows.Scan(&oid, &p.Name, &p.Cmd, &p.Permissive, &roles, &p.Using, &p.Check); err != nil {
			return err
		}
		p.Roles = jsonStrings(roles)
		if r := byOID[oid]; r != nil {
			r.Policies = append(r.Policies, p)
		}
	}
	return rows.Err()
}

func loadInherits(ctx context.Context, q Querier, args []any, filter string, byOID map[int64]*Relation) error {
	rows, err := q.QueryContext(ctx, `SELECT i.inhrelid::bigint, pn.nspname, p.relname, c.relispartition
		FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_class p ON p.oid = i.inhparent JOIN pg_namespace pn ON pn.oid = p.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f')`+filter+` ORDER BY i.inhrelid, i.inhseqno`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var qn QName
		var isPart bool
		if err := rows.Scan(&oid, &qn.Schema, &qn.Name, &isPart); err != nil {
			return err
		}
		r := byOID[oid]
		if r == nil {
			continue
		}
		if isPart {
			p := qn
			r.Parent = &p
		} else {
			r.Inherits = append(r.Inherits, qn)
		}
	}
	return rows.Err()
}

// Sequence 是序列。
type Sequence struct {
	Schema, Name string
	Type         string
	Start, Inc   int64
	Min, Max     int64
	Cache        int64
	Cycle        bool
	OwnerTable   string // 拥有它的列所在表（同模式时只写表名）
	OwnerSchema  string
	OwnerColumn  string
	Identity     bool // identity 列的序列（随表创建）
	Comment      string
}

// LoadSequences 读取模式里的序列（name 非空时只读一个）。
func LoadSequences(ctx context.Context, q Querier, schema, name string) ([]*Sequence, error) {
	args := []any{schema}
	filter := ""
	if name != "" {
		args = append(args, name)
		filter = " AND c.relname = $2"
	}
	rows, err := q.QueryContext(ctx, `SELECT c.relname, format_type(s.seqtypid, NULL), s.seqstart, s.seqincrement, s.seqmin, s.seqmax, s.seqcache, s.seqcycle,
		COALESCE(tn.nspname, ''), COALESCE(t.relname, ''), COALESCE(a.attname, ''), COALESCE(d.deptype = 'i', false),
		COALESCE(obj_description(c.oid, 'pg_class'), '')
		FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
		LEFT JOIN pg_class t ON t.oid = d.refobjid LEFT JOIN pg_namespace tn ON tn.oid = t.relnamespace
		LEFT JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
		WHERE n.nspname = $1`+filter+` ORDER BY c.relname`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Sequence
	for rows.Next() {
		s := &Sequence{Schema: schema}
		if err := rows.Scan(&s.Name, &s.Type, &s.Start, &s.Inc, &s.Min, &s.Max, &s.Cache, &s.Cycle, &s.OwnerSchema, &s.OwnerTable, &s.OwnerColumn, &s.Identity, &s.Comment); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SequenceValue 读取序列的当前值（last_value, is_called）。
func SequenceValue(ctx context.Context, q Querier, schema, name string) (int64, bool, error) {
	var v int64
	var called bool
	err := q.QueryRowContext(ctx, "SELECT last_value, is_called FROM "+QuoteIdent(schema)+"."+QuoteIdent(name)).Scan(&v, &called)
	return v, called, err
}

// Routine 是函数、过程或聚合。
type Routine struct {
	OID      int64
	Schema   string
	Name     string
	Kind     string // f 函数、p 过程、a 聚合、w 窗口函数
	Args     string // pg_get_function_identity_arguments
	ArgTypes string // oidvectortypes(proargtypes)：只有类型的参数列表
	Result   string
	Lang     string
	Def      string // pg_get_functiondef（聚合为空，另行拼接）
	Comment  string
	ExtOwned bool
}

// Signature 名字(参数)。
func (r *Routine) Signature() string { return r.Name + "(" + r.Args + ")" }

// LoadRoutines 读取模式里的函数与过程（不含扩展里的）。withDef 为真时带完整定义。
func LoadRoutines(ctx context.Context, q Querier, schema, name string, withDef bool) ([]*Routine, error) {
	args := []any{schema}
	filter := ""
	if name != "" {
		args = append(args, name)
		filter = " AND p.proname = $2"
	}
	def := "''"
	if withDef {
		def = "CASE WHEN p.prokind IN ('f', 'p', 'w') THEN pg_get_functiondef(p.oid) ELSE '' END"
	}
	rows, err := q.QueryContext(ctx, `SELECT p.oid::bigint, p.proname, p.prokind::text, pg_get_function_identity_arguments(p.oid), oidvectortypes(p.proargtypes),
		COALESCE(pg_get_function_result(p.oid), ''), l.lanname, `+def+`, COALESCE(obj_description(p.oid, 'pg_proc'), '')
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace JOIN pg_language l ON l.oid = p.prolang
		WHERE n.nspname = $1`+filter+`
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype IN ('e', 'i'))
		ORDER BY p.proname, 4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Routine
	for rows.Next() {
		r := &Routine{Schema: schema}
		if err := rows.Scan(&r.OID, &r.Name, &r.Kind, &r.Args, &r.ArgTypes, &r.Result, &r.Lang, &r.Def, &r.Comment); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TypeDef 是用户定义的类型（枚举 e、组合 c、域 d、范围 r）。
type TypeDef struct {
	OID     int64
	Schema  string
	Name    string
	Kind    string
	Labels  []string // 枚举
	Attrs   []Column // 组合类型的属性（Name、Type、Collation）
	Base    string   // 域的基类型（format_type）
	NotNull bool
	Default string
	Checks  []string // 域约束定义 CONSTRAINT x CHECK (…)
	Collate string
	// 范围
	Subtype, Opclass, Collation, Canonical, Diff, Multirange string
	Comment                                                  string
}

// LoadTypes 读取模式里的用户类型（不含扩展里的、表的行类型、数组类型、自动生成的多范围类型）。
func LoadTypes(ctx context.Context, q Querier, versionNum int, schema, name string) ([]*TypeDef, error) {
	args := []any{schema}
	filter := ""
	if name != "" {
		args = append(args, name)
		filter = " AND t.typname = $2"
	}
	mr := "''"
	if versionNum >= 140000 {
		mr = "COALESCE((SELECT quote_ident(mt.typname) FROM pg_type mt WHERE mt.oid = rg.rngmultitypid), '')"
	}
	rows, err := q.QueryContext(ctx, `SELECT t.oid::bigint, t.typname, t.typtype::text,
		COALESCE((SELECT to_json(array_agg(e.enumlabel ORDER BY e.enumsortorder))::text FROM pg_enum e WHERE e.enumtypid = t.oid), '[]'),
		CASE WHEN t.typtype = 'd' THEN format_type(t.typbasetype, t.typtypmod) ELSE '' END,
		t.typnotnull, COALESCE(t.typdefault, ''),
		COALESCE(to_json(ARRAY(SELECT 'CONSTRAINT ' || quote_ident(con.conname) || ' ' || pg_get_constraintdef(con.oid, true)
			FROM pg_constraint con WHERE con.contypid = t.oid AND con.contype = 'c' ORDER BY con.conname))::text, '[]'),
		CASE WHEN t.typtype = 'r' THEN format_type(rg.rngsubtype, NULL) ELSE '' END,
		CASE WHEN t.typtype = 'r' THEN COALESCE((SELECT quote_ident(oc.opcname) FROM pg_opclass oc WHERE oc.oid = rg.rngsubopc AND NOT oc.opcdefault), '') ELSE '' END,
		CASE WHEN t.typtype = 'r' AND rg.rngcollation <> 0 THEN COALESCE((SELECT quote_ident(co.collname) FROM pg_collation co WHERE co.oid = rg.rngcollation), '') ELSE '' END,
		CASE WHEN t.typtype = 'r' AND rg.rngcanonical <> 0 THEN rg.rngcanonical::regproc::text ELSE '' END,
		CASE WHEN t.typtype = 'r' AND rg.rngsubdiff <> 0 THEN rg.rngsubdiff::regproc::text ELSE '' END,
		CASE WHEN t.typtype = 'r' THEN `+mr+` ELSE '' END,
		COALESCE(obj_description(t.oid, 'pg_type'), ''),
		CASE WHEN t.typtype = 'd' AND t.typcollation <> 0 AND t.typcollation <> bt.typcollation THEN COALESCE((SELECT quote_ident(co.collname) FROM pg_collation co WHERE co.oid = t.typcollation), '') ELSE '' END
		FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
		LEFT JOIN pg_range rg ON rg.rngtypid = t.oid LEFT JOIN pg_type bt ON bt.oid = t.typbasetype
		WHERE n.nspname = $1 AND t.typtype IN ('e', 'c', 'd', 'r')`+filter+`
		AND (t.typtype <> 'c' OR (SELECT c.relkind FROM pg_class c WHERE c.oid = t.typrelid) = 'c')
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
		ORDER BY t.typname`, args...)
	if err != nil {
		return nil, err
	}
	var out []*TypeDef
	byOID := map[int64]*TypeDef{}
	for rows.Next() {
		t := &TypeDef{Schema: schema}
		var labels, checks string
		if err := rows.Scan(&t.OID, &t.Name, &t.Kind, &labels, &t.Base, &t.NotNull, &t.Default, &checks, &t.Subtype, &t.Opclass, &t.Collation,
			&t.Canonical, &t.Diff, &t.Multirange, &t.Comment, &t.Collate); err != nil {
			rows.Close()
			return nil, err
		}
		t.Labels, t.Checks = jsonStrings(labels), jsonStrings(checks)
		out = append(out, t)
		byOID[t.OID] = t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 组合类型的属性
	rows, err = q.QueryContext(ctx, `SELECT t.oid::bigint, a.attname, format_type(a.atttypid, a.atttypmod),
		CASE WHEN a.attcollation <> 0 AND a.attcollation <> at.typcollation THEN COALESCE((SELECT quote_ident(co.collname) FROM pg_collation co WHERE co.oid = a.attcollation), '') ELSE '' END
		FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace JOIN pg_attribute a ON a.attrelid = t.typrelid
		JOIN pg_type at ON at.oid = a.atttypid
		WHERE n.nspname = $1 AND t.typtype = 'c'`+filter+` AND a.attnum > 0 AND NOT a.attisdropped ORDER BY t.oid, a.attnum`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var oid int64
		var c Column
		if err := rows.Scan(&oid, &c.Name, &c.Type, &c.Collation); err != nil {
			return nil, err
		}
		if t := byOID[oid]; t != nil {
			t.Attrs = append(t.Attrs, c)
		}
	}
	return out, rows.Err()
}

// Extension 是扩展。
type Extension struct {
	Name, Schema, Version, Comment string
}

// LoadExtensions 读取对象装在 schema 里的扩展（schema 为空表示当前库的全部扩展）。
func LoadExtensions(ctx context.Context, q Querier, schema string) ([]*Extension, error) {
	where := ""
	var args []any
	if schema != "" {
		where = " WHERE n.nspname = $1"
		args = append(args, schema)
	}
	rows, err := q.QueryContext(ctx, `SELECT e.extname, n.nspname, e.extversion, COALESCE(obj_description(e.oid, 'pg_extension'), '')
		FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace`+where+` ORDER BY e.extname`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Extension
	for rows.Next() {
		e := &Extension{}
		if err := rows.Scan(&e.Name, &e.Schema, &e.Version, &e.Comment); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// triggerDetail 由 tgtype 位拼出「BEFORE INSERT OR UPDATE」。
func triggerDetail(tgtype int) string {
	timing := "AFTER"
	switch {
	case tgtype&2 != 0:
		timing = "BEFORE"
	case tgtype&64 != 0:
		timing = "INSTEAD OF"
	}
	var ev []string
	if tgtype&4 != 0 {
		ev = append(ev, "INSERT")
	}
	if tgtype&16 != 0 {
		ev = append(ev, "UPDATE")
	}
	if tgtype&8 != 0 {
		ev = append(ev, "DELETE")
	}
	if tgtype&32 != 0 {
		ev = append(ev, "TRUNCATE")
	}
	s := timing + " " + strings.Join(ev, " OR ")
	if tgtype&1 != 0 {
		s += " · ROW"
	}
	return s
}

// qualifyIfOther 同模式时只写名字，否则写 模式.名字（展示用，未引用）。
func qualifyIfOther(schema string, q QName) string {
	if q.Schema == schema {
		return q.Name
	}
	return q.Schema + "." + q.Name
}

// sortStrings 排序后返回（复制）。
func sortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

var _ = fmt.Sprintf
