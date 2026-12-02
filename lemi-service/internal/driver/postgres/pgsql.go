package postgres

// 在 pgx 之上实现的 database/sql 驱动（docs/drivers/postgres.md §1）。不用 pgx/stdlib，是为了：
//   - 没有参数的语句也走扩展查询协议（一次只能一条语句，服务器拒绝 `SET …; DELETE …` 这类拼接）；
//   - 结果一律取文本格式（服务器原文，bytea 解成字节，布尔写成 true/false）；
//   - 主干生成的 `?` 占位符改写成 `$n`，`IS NOT DISTINCT FROM ?` 按参数改成能用索引的写法；
//   - 禁止项（sqlclass.Info.Forbidden）在最底层拦截；
//   - 只读会话里不允许开读写事务、改 transaction_read_only，执行 SET/RESET 后重新设回只读；
//   - 改过会话状态的连接回池前回滚并 DISCARD ALL。

import (
	"context"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// 只读会话的初始化语句（Hooks.Init 执行；驱动据此把连接标为只读会话）。
const roSessionSQL = "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"

// maxParams 是扩展协议一条语句最多的参数个数。
const maxParams = 65535

// connector 实现 driver.Connector。
type connector struct {
	cfg   *pgx.ConnConfig
	ro    bool       // 连接级只读：每条连接一开始就是只读会话
	types *typeCache // 结果列类型名（整个连接池共用）
	noEq  func(key string) bool
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	pc, err := pgx.ConnectConfig(ctx, c.cfg.Copy())
	if err != nil {
		return nil, err
	}
	return &sqlConn{pc: pc, pg: pc.PgConn(), types: c.types, roSession: c.ro, noEq: c.noEq}, nil
}

func (c *connector) Driver() driver.Driver { return sqlDriver{} }

type sqlDriver struct{}

func (sqlDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("postgres：请通过 Lemi 的连接器打开")
}

// sqlConn 是一条数据库连接。
type sqlConn struct {
	pc    *pgx.Conn
	pg    *pgconn.PgConn
	types *typeCache
	eqb   pgx.ExtendedQueryBuilder
	// dirty 执行过会改变会话状态的语句，回池前要 DISCARD ALL
	dirty bool
	// roSession 只读会话（执行过 roSessionSQL 或连接级只读）
	roSession bool
	// noEq 没有相等运算符的列（"模式"."表"."列"），乐观并发时按文本比较
	noEq func(key string) bool
}

// PgConn 底层的 pgconn 连接（导出导入器用 COPY）。调用方负责不与其他语句并发。
func (c *sqlConn) PgConn() *pgconn.PgConn { return c.pg }

// TypeMap pgx 的类型表。
func (c *sqlConn) TypeMap() *pgtype.Map { return c.pc.TypeMap() }

func (c *sqlConn) Prepare(query string) (driver.Stmt, error) {
	return &sqlStmt{c: c, query: query}, nil
}

func (c *sqlConn) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.pc.Close(ctx)
}

func (c *sqlConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *sqlConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	q := "BEGIN"
	switch opts.Isolation {
	case driver.IsolationLevel(0):
	case driver.IsolationLevel(1): // sql.LevelReadUncommitted
		q += " ISOLATION LEVEL READ UNCOMMITTED"
	case driver.IsolationLevel(2): // sql.LevelReadCommitted
		q += " ISOLATION LEVEL READ COMMITTED"
	case driver.IsolationLevel(4), driver.IsolationLevel(5): // sql.LevelRepeatableRead / LevelSnapshot
		q += " ISOLATION LEVEL REPEATABLE READ"
	case driver.IsolationLevel(6): // sql.LevelSerializable
		q += " ISOLATION LEVEL SERIALIZABLE"
	default:
		return nil, fmt.Errorf("不支持的隔离级别 %d", opts.Isolation)
	}
	if opts.ReadOnly {
		q += " READ ONLY"
	}
	if _, err := c.exec(ctx, q); err != nil {
		return nil, err
	}
	return &sqlTx{c: c}, nil
}

type sqlTx struct{ c *sqlConn }

func (t *sqlTx) Commit() error {
	_, err := t.c.exec(context.Background(), "COMMIT")
	return err
}

func (t *sqlTx) Rollback() error {
	_, err := t.c.exec(context.Background(), "ROLLBACK")
	return err
}

// exec 不经检查执行一条内部语句（扩展协议、无参数）。
func (c *sqlConn) exec(ctx context.Context, q string) (pgconn.CommandTag, error) {
	return c.pg.ExecParams(ctx, q, nil, nil, nil, nil).Close()
}

func (c *sqlConn) Ping(ctx context.Context) error {
	if c.pg.IsClosed() {
		return driver.ErrBadConn
	}
	_, err := c.exec(ctx, "SELECT 1")
	return err
}

// ResetSession 连接从池里再次取出前调用：回滚没结束的事务，执行过改会话状态的语句时 DISCARD ALL。
func (c *sqlConn) ResetSession(ctx context.Context) error {
	if c.pg.IsClosed() {
		return driver.ErrBadConn
	}
	if st := c.pg.TxStatus(); st != 'I' {
		if _, err := c.exec(ctx, "ROLLBACK"); err != nil {
			return driver.ErrBadConn
		}
	}
	if c.dirty {
		if _, err := c.exec(ctx, "DISCARD ALL"); err != nil {
			return driver.ErrBadConn
		}
		c.dirty = false
		if c.roSession {
			// 连接级只读的启动参数 default_transaction_read_only=on 是会话默认值，DISCARD ALL 之后仍在；
			// 会话级只读（Hooks.Init）的连接不会回池（会话关闭时丢弃）
			if _, err := c.exec(ctx, roSessionSQL); err != nil {
				return driver.ErrBadConn
			}
		}
	}
	return nil
}

func (c *sqlConn) IsValid() bool { return !c.pg.IsClosed() }

// CheckNamedValue 参数原样交给 pgx 编码（字符串按文本格式交给服务器按列类型解析）。
func (c *sqlConn) CheckNamedValue(nv *driver.NamedValue) error {
	if v, ok := nv.Value.(driver.Valuer); ok {
		x, err := v.Value()
		if err != nil {
			return err
		}
		nv.Value = x
	}
	return nil
}

func namedArgs(args []driver.NamedValue) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a.Value
	}
	return out
}

// GuardError 是驱动在执行前拒绝语句的错误（禁止项、协议上不支持、只读会话限制）。只影响这一条语句，连接仍然可用。
type GuardError struct{ Msg string }

func (e *GuardError) Error() string { return e.Msg }

func guardErr(msg string) error { return &GuardError{Msg: msg} }

// guard 检查并改写一条语句：占位符改写、禁止项、协议上不支持的语句、只读会话的额外限制。
func (c *sqlConn) guard(query string, args []any) (string, []any, sqlclass.Info, error) {
	var textCmp func(string) bool
	if len(args) > 0 && c.noEq != nil {
		if target := dmlTarget(query); target != "" {
			textCmp = func(col string) bool { return c.noEq(target + "." + col) }
		}
	}
	q, a := rewritePlaceholders(query, args, textCmp)
	q = rewriteEmptyInsert(q)
	info := sqlclass.Classify(q, "postgres")
	if info.Forbidden != "" {
		return "", nil, info, guardErr("出于安全原因，Lemi 不允许执行这条语句：" + info.Forbidden)
	}
	switch info.Keyword {
	case "COPY":
		return "", nil, info, guardErr("COPY … FROM STDIN / TO STDOUT 需要数据流，控制台里不能执行；导入导出请用 Lemi 的导入、导出功能")
	case "\\":
		return "", nil, info, guardErr("不支持 psql 元命令（以反斜杠开头的命令，例如 \\d）")
	}
	if c.roSession {
		up := strings.ToUpper(q)
		if info.Keyword != "SHOW" && strings.Contains(up, "TRANSACTION_READ_ONLY") {
			return "", nil, info, guardErr("当前是只读会话，不能修改 transaction_read_only")
		}
		if (info.Kind == sqlclass.Tx || info.Keyword == "SET") && readWriteRe(up) {
			return "", nil, info, guardErr("当前是只读会话，不能开启读写事务")
		}
	}
	return q, a, info, nil
}

// readWriteRe 语句里有 READ WRITE（允许中间有多个空白）。
func readWriteRe(up string) bool {
	f := strings.Fields(up)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "READ" && strings.HasPrefix(f[i+1], "WRITE") {
			return true
		}
	}
	return false
}

// after 语句执行成功之后：记录会话状态是否被改动；只读会话执行 SET/RESET 后重新设回只读。
func (c *sqlConn) after(ctx context.Context, q string, info sqlclass.Info) {
	if q == roSessionSQL {
		c.roSession = true
		c.dirty = true
		return
	}
	if dirtyStatement(q, info) {
		c.dirty = true
	}
	if c.roSession && (info.Kind == sqlclass.Session || strings.Contains(strings.ToUpper(q), "SET_CONFIG")) {
		_, _ = c.exec(ctx, roSessionSQL)
	}
}

// dirtyStatement 语句是否可能改变会话状态（SET、SET ROLE、PREPARE、DECLARE、LISTEN、临时表、咨询锁、DO/CALL …）。
func dirtyStatement(q string, info sqlclass.Info) bool {
	switch info.Kind {
	case sqlclass.Tx, sqlclass.DML:
		return false
	case sqlclass.Read:
		up := strings.ToUpper(q)
		return strings.Contains(up, "SET_CONFIG") || strings.Contains(up, "ADVISORY_LOCK") || strings.Contains(up, "SETSEED")
	case sqlclass.DDL:
		up := strings.ToUpper(q)
		return strings.Contains(up, "TEMP")
	}
	return true
}

type sqlResult struct{ n int64 }

func (r sqlResult) LastInsertId() (int64, error) {
	return 0, errors.New("PostgreSQL 没有 LastInsertId，请用 RETURNING")
}
func (r sqlResult) RowsAffected() (int64, error) { return r.n, nil }

func (c *sqlConn) ExecContext(ctx context.Context, query string, nargs []driver.NamedValue) (driver.Result, error) {
	q, args, info, err := c.guard(query, namedArgs(nargs))
	if err != nil {
		return nil, err
	}
	var tag pgconn.CommandTag
	switch {
	case len(args) == 0:
		tag, err = c.exec(ctx, q)
	case len(args) > maxParams:
		lit, lerr := interpolate(q, args)
		if lerr != nil {
			return nil, lerr
		}
		tag, err = c.exec(ctx, lit)
	default:
		var sd *pgconn.StatementDescription
		sd, err = c.pg.Prepare(ctx, "", q, nil)
		if err == nil {
			if err = c.eqb.Build(c.pc.TypeMap(), sd, args); err == nil {
				tag, err = c.pg.ExecPrepared(ctx, "", c.eqb.ParamValues, c.eqb.ParamFormats, nil).Close()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	c.after(ctx, q, info)
	return sqlResult{n: tag.RowsAffected()}, nil
}

func (c *sqlConn) QueryContext(ctx context.Context, query string, nargs []driver.NamedValue) (driver.Rows, error) {
	q, args, info, err := c.guard(query, namedArgs(nargs))
	if err != nil {
		return nil, err
	}
	idle := c.pg.TxStatus() == 'I'
	var rr *pgconn.ResultReader
	switch {
	case len(args) == 0:
		rr = c.pg.ExecParams(ctx, q, nil, nil, nil, nil)
	case len(args) > maxParams:
		lit, lerr := interpolate(q, args)
		if lerr != nil {
			return nil, lerr
		}
		rr = c.pg.ExecParams(ctx, lit, nil, nil, nil, nil)
	default:
		sd, perr := c.pg.Prepare(ctx, "", q, nil)
		if perr != nil {
			return nil, perr
		}
		if err := c.eqb.Build(c.pc.TypeMap(), sd, args); err != nil {
			return nil, err
		}
		rr = c.pg.ExecPrepared(ctx, "", c.eqb.ParamValues, c.eqb.ParamFormats, []int16{pgx.TextFormatCode})
	}
	fields := rr.FieldDescriptions()
	if fields == nil {
		// 没有结果集（出错，或不返回行的语句）：读完拿到错误
		if _, err := rr.Close(); err != nil {
			return nil, err
		}
		c.after(ctx, q, info)
		return &sqlRows{c: c, done: true, finished: true}, nil
	}
	c.after(ctx, q, info)
	cols := make([]pgconn.FieldDescription, len(fields))
	copy(cols, fields)
	return &sqlRows{c: c, rr: rr, fields: cols, idle: idle}, nil
}

// sqlRows 是文本格式的结果集。
type sqlRows struct {
	c        *sqlConn
	rr       *pgconn.ResultReader
	fields   []pgconn.FieldDescription
	idle     bool // 语句开始前连接不在事务里（提前关闭时可以安全地取消）
	done     bool
	finished bool
}

func (r *sqlRows) Columns() []string {
	out := make([]string, len(r.fields))
	for i, f := range r.fields {
		out[i] = f.Name
	}
	return out
}

func (r *sqlRows) Close() error {
	if r.done {
		return nil
	}
	r.done = true
	if r.finished || r.rr == nil {
		return nil
	}
	if r.idle {
		// 没读完就关闭：先取消服务器上的语句，免得把剩下的行全部收下来再丢掉
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = r.c.pg.CancelRequest(ctx)
		cancel()
		_, err := r.rr.Close()
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "57014" {
			return nil
		}
		return err
	}
	_, err := r.rr.Close()
	return err
}

func (r *sqlRows) Next(dest []driver.Value) error {
	if r.done || r.finished {
		return io.EOF
	}
	if !r.rr.NextRow() {
		r.finished = true
		if _, err := r.rr.Close(); err != nil {
			return err
		}
		return io.EOF
	}
	vals := r.rr.Values()
	for i := range dest {
		if i >= len(vals) || vals[i] == nil {
			dest[i] = nil
			continue
		}
		v := vals[i]
		switch r.fields[i].DataTypeOID {
		case pgtype.ByteaOID:
			b, err := decodeBytea(v)
			if err != nil {
				return err
			}
			dest[i] = b
		case pgtype.BoolOID:
			if len(v) == 1 && v[0] == 't' {
				dest[i] = "true"
			} else if len(v) == 1 && v[0] == 'f' {
				dest[i] = "false"
			} else {
				dest[i] = string(v)
			}
		default:
			dest[i] = string(v)
		}
	}
	return nil
}

// ColumnTypeDatabaseTypeName 类型名（pg_type.typname 大写，数组写成 INT4[]）。
func (r *sqlRows) ColumnTypeDatabaseTypeName(i int) string {
	return r.c.types.name(r.fields[i].DataTypeOID)
}

// decodeBytea 解码 bytea 的文本表示（hex 格式 \x…；兼容 escape 格式）。
func decodeBytea(v []byte) ([]byte, error) {
	if len(v) >= 2 && v[0] == '\\' && v[1] == 'x' {
		out := make([]byte, hex.DecodedLen(len(v)-2))
		_, err := hex.Decode(out, v[2:])
		return out, err
	}
	// escape 格式：\\ 与 \ooo
	out := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' {
			out = append(out, v[i])
			continue
		}
		if i+1 < len(v) && v[i+1] == '\\' {
			out = append(out, '\\')
			i++
			continue
		}
		if i+3 < len(v) {
			n := (int(v[i+1]-'0') << 6) | (int(v[i+2]-'0') << 3) | int(v[i+3]-'0')
			out = append(out, byte(n))
			i += 3
			continue
		}
		return nil, errors.New("bytea 格式不正确")
	}
	return out, nil
}

type sqlStmt struct {
	c     *sqlConn
	query string
}

func (s *sqlStmt) Close() error  { return nil }
func (s *sqlStmt) NumInput() int { return -1 }
func (s *sqlStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), toNamed(args))
}
func (s *sqlStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), toNamed(args))
}
func (s *sqlStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.c.ExecContext(ctx, s.query, args)
}
func (s *sqlStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.c.QueryContext(ctx, s.query, args)
}

func toNamed(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, a := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return out
}

var (
	_ driver.ConnBeginTx                    = (*sqlConn)(nil)
	_ driver.ExecerContext                  = (*sqlConn)(nil)
	_ driver.QueryerContext                 = (*sqlConn)(nil)
	_ driver.Pinger                         = (*sqlConn)(nil)
	_ driver.SessionResetter                = (*sqlConn)(nil)
	_ driver.Validator                      = (*sqlConn)(nil)
	_ driver.NamedValueChecker              = (*sqlConn)(nil)
	_ driver.RowsColumnTypeDatabaseTypeName = (*sqlRows)(nil)
)
