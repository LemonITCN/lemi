package sqldump

// PostgreSQL 导入（docs/drivers/postgres.md §13）：能导入 Lemi、Navicat、pg_dump plain 三种文件。
//   - COPY … FROM stdin 段用 CopyFrom 原样流给服务器；只接受 STDIN 形式。
//   - psql 元命令：\restrict、\unrestrict、\set 等跳过；\connect 报错（多库文件请分库导入）。
//   - CREATE EXTENSION：目标库已有该扩展时跳过，没有时按语句错误处理（Lemi 不执行 CREATE EXTENSION）；
//     备份的还原校验（CreateExtensions）在临时库里按名字与模式重新拼出语句创建。
//   - 事务：尊重文件自己的 BEGIN/COMMIT；否则每 1000 条语句或 16 MiB 提交一次。出错即停时，出错批次里之前成功的
//     语句重新执行并提交（与逐条自动提交的结果一致）；「跳过并记录」时每条语句包在 SAVEPOINT 里。
//   - 不能在事务里执行的语句（CREATE DATABASE、VACUUM、… CONCURRENTLY 等）先提交当前批次再单独执行。

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	pg "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// detectPGFormat 识别 PostgreSQL 转储文件的来源：lemi / navicat / pg_dump / unknown。
func detectPGFormat(head []byte) string {
	if f := detectFormat(head); f == "lemi" || f == "navicat" {
		return f
	}
	s := string(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))
	if i := strings.Index(s, "PostgreSQL database dump"); i >= 0 && i < 64 {
		return "pg_dump"
	}
	return "unknown"
}

type pgPending struct {
	text string
	st   sqlsplit.Statement
}

type pgImporter struct {
	ctx  context.Context
	conn *sql.Conn
	opts ImportOptions
	res  *ImportResult
	sp   *sqlsplit.Splitter

	inFileTx   bool
	autoTx     bool
	pending    []pgPending
	pendingLen int
	table      string
	lastProg   time.Time
}

var (
	reCopyStdin   = regexp.MustCompile(`(?is)^\s*COPY\s+.+\s+FROM\s+STDIN\b`)
	reCreateExt   = regexp.MustCompile(`(?is)^\s*CREATE\s+EXTENSION\s+(?:IF\s+NOT\s+EXISTS\s+)?("(?:[^"]|"")*"|[^\s;]+)`)
	reExtSchema   = regexp.MustCompile(`(?is)\bSCHEMA\s+("(?:[^"]|"")*"|[A-Za-z_][A-Za-z0-9_$]*)`)
	reSearchPath  = regexp.MustCompile(`(?is)^(\s*SET\s+(?:SESSION\s+|LOCAL\s+)?search_path\s*(?:=|TO)\s*)(.*)$`)
	reSetConfigSP = regexp.MustCompile(`(?is)^(\s*SELECT\s+(?:pg_catalog\.)?set_config\(\s*'search_path'\s*,\s*')((?:[^']|'')*)('.*)$`)
)

func importPostgres(ctx context.Context, conn *sql.Conn, r io.Reader, opts ImportOptions) (*ImportResult, error) {
	if opts.CommitEvery <= 0 {
		opts.CommitEvery = defaultCommitEvery
	}
	br := bufio.NewReaderSize(r, 64<<10)
	head, _ := br.Peek(4096)
	res := &ImportResult{Format: detectPGFormat(head)}
	res.LemiDump = res.Format == "lemi"
	tr := &tailReader{r: br}
	im := &pgImporter{ctx: ctx, conn: conn, opts: opts, res: res}
	for _, q := range []string{"SET client_encoding = 'UTF8'", "SET standard_conforming_strings = on"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return res, isCanceled(ctx, err)
		}
	}
	if t := strings.TrimSpace(opts.TargetDatabase); t != "" {
		path := pg.QuoteIdent(t)
		if t != "public" {
			path += ", public"
		}
		if _, err := conn.ExecContext(ctx, "SET search_path = "+path); err != nil {
			return res, isCanceled(ctx, fmt.Errorf("切换到目标模式 %s: %w", t, err))
		}
	}
	im.sp = sqlsplit.NewSplitter(tr, sqlsplit.Postgres)
	err := im.run()
	res.Bytes = im.sp.Offset()
	if err != nil {
		im.abort(err)
		im.progress(true)
		return res, err
	}
	if im.inFileTx {
		_ = im.exec("ROLLBACK")
		im.progress(true)
		return res, fmt.Errorf("%w（文件末尾的事务没有 COMMIT，已回滚）", ErrIncomplete)
	}
	if err := im.commit(); err != nil {
		return res, isCanceled(ctx, err)
	}
	switch res.Format {
	case "lemi":
		res.Complete = strings.HasPrefix(tr.lastLine(), endMarkerPrefix)
	case "pg_dump":
		res.Complete = strings.Contains(string(tr.tail), "PostgreSQL database dump complete")
	default:
		res.Complete = true
	}
	im.progress(true)
	if !res.Complete {
		return res, ErrIncomplete
	}
	return res, nil
}

func (im *pgImporter) exec(q string) error {
	_, err := im.conn.ExecContext(im.ctx, q)
	return err
}

// execRaw 绕过驱动层的禁止项，直接在这条连接上执行（只用于还原校验时创建扩展，语句由导入器自己拼）。
func (im *pgImporter) execRaw(q string) error {
	return withPgConn(im.conn, func(pc *pgconn.PgConn) error {
		_, err := pc.Exec(im.ctx, q).ReadAll()
		return err
	})
}

func (im *pgImporter) progress(force bool) {
	if im.opts.Progress == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(im.lastProg) < 200*time.Millisecond {
		return
	}
	im.lastProg = now
	im.opts.Progress(ImportProgress{Bytes: im.sp.Offset(), TotalBytes: im.opts.TotalBytes, Statements: im.res.Statements, Errors: im.res.Errors, Table: im.table})
}

// commit 提交我们开的批量事务。
func (im *pgImporter) commit() error {
	im.pending, im.pendingLen = im.pending[:0], 0
	if im.autoTx {
		im.autoTx = false
		return im.exec("COMMIT")
	}
	return nil
}

// abort 停止导入时收尾：文件自己的事务回滚；我们的批量事务回滚后把出错之前成功的语句重新执行并提交（等同逐条自动提交）；
// 致命错误一律回滚。
func (im *pgImporter) abort(err error) {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = im.conn.ExecContext(c, "ROLLBACK")
	var se *stmtFailure
	if !errors.As(err, &se) || se.fatal || im.inFileTx || !im.autoTx || len(im.pending) == 0 || im.ctx.Err() != nil {
		return
	}
	if _, e := im.conn.ExecContext(c, "BEGIN"); e != nil {
		return
	}
	for _, p := range im.pending {
		if _, e := im.conn.ExecContext(c, p.text); e != nil {
			_, _ = im.conn.ExecContext(c, "ROLLBACK")
			return
		}
	}
	_, _ = im.conn.ExecContext(c, "COMMIT")
}

// pgFatal 必须停止导入的错误：连接断开、取消、死锁（整个事务被回滚）、服务器关闭等。驱动拒绝的语句不算。
func pgFatal(err error) bool {
	var ge *pg.GuardError
	if errors.As(err, &ge) {
		return false
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch {
		case strings.HasPrefix(pe.Code, "08"), strings.HasPrefix(pe.Code, "57P"), pe.Code == "40P01", pe.Code == "40001", pe.Code == "53300", pe.Code == "25P02":
			return true
		}
		return false
	}
	return true
}

func (im *pgImporter) fail(st sqlsplit.Statement, idx int64, err error, fatal bool) error {
	res := im.res
	res.Errors++
	e := StmtError{Index: idx, Line: st.StartLine, Snippet: snippet(st.Text), Error: err.Error()}
	if len(res.ErrorList) < maxErrorList {
		res.ErrorList = append(res.ErrorList, e)
	}
	if fatal || !im.opts.ContinueOnError {
		return &stmtFailure{e: e, fatal: fatal, err: err}
	}
	return nil
}

// pgNonTx 不能在事务块里执行的语句。
func pgNonTx(ts []tok) bool {
	if len(ts) == 0 {
		return false
	}
	has := func(w string) bool {
		for _, t := range ts {
			if t.is(w) {
				return true
			}
		}
		return false
	}
	switch {
	case ts[0].is("VACUUM"):
		return true
	case (ts[0].is("CREATE") || ts[0].is("DROP")) && len(ts) > 1 && (ts[1].is("DATABASE") || ts[1].is("TABLESPACE") || ts[1].is("SUBSCRIPTION")):
		return true
	case has("CONCURRENTLY") && (ts[0].is("CREATE") || ts[0].is("DROP") || ts[0].is("REINDEX")):
		return true
	case ts[0].is("ALTER") && len(ts) > 1 && (ts[1].is("SYSTEM") || ts[1].is("SUBSCRIPTION")):
		return true
	}
	return false
}

// pgCommitAfter 执行后要立即提交的语句（ALTER TYPE … ADD VALUE：新枚举值在提交前不能用）。
func pgCommitAfter(ts []tok) bool {
	if len(ts) < 3 || !ts[0].is("ALTER") || !ts[1].is("TYPE") {
		return false
	}
	for i := 2; i+1 < len(ts); i++ {
		if ts[i].is("ADD") && ts[i+1].is("VALUE") {
			return true
		}
	}
	return false
}

// mapSchemaName 按 DatabaseMap 映射模式名（不在映射里的原样返回）。
func (im *pgImporter) mapSchemaName(name string) (string, bool) {
	if to, ok := im.opts.DatabaseMap[name]; ok {
		return to, true
	}
	return name, false
}

// mapSchemas 改写 CREATE/DROP/ALTER/COMMENT ON SCHEMA 与 SET search_path、set_config('search_path') 里的模式名。
func (im *pgImporter) mapSchemas(text string, ts []tok) string {
	if len(im.opts.DatabaseMap) == 0 || len(ts) < 2 {
		return text
	}
	replaceTok := func(t tok) string {
		to, ok := im.mapSchemaName(identOf(text, t))
		if !ok {
			return text
		}
		return text[:t.start] + pg.QuoteIdent(to) + text[t.end:]
	}
	switch {
	case (ts[0].is("CREATE") || ts[0].is("DROP") || ts[0].is("ALTER")) && ts[1].is("SCHEMA"):
		i := 2
		for i < len(ts) && (ts[i].is("IF") || ts[i].is("NOT") || ts[i].is("EXISTS")) {
			i++
		}
		if i < len(ts) && !ts[i].is("AUTHORIZATION") {
			return replaceTok(ts[i])
		}
	case ts[0].is("COMMENT") && len(ts) > 3 && ts[1].is("ON") && ts[2].is("SCHEMA"):
		return replaceTok(ts[3])
	}
	mapList := func(list string) string {
		parts := splitPathList(list)
		for i, p := range parts {
			name := strings.TrimSpace(p)
			un := name
			if strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) && len(name) >= 2 {
				un = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
			}
			if to, ok := im.mapSchemaName(un); ok {
				parts[i] = pg.QuoteIdent(to)
			} else {
				parts[i] = name
			}
		}
		return strings.Join(parts, ", ")
	}
	if m := reSearchPath.FindStringSubmatch(text); m != nil {
		return m[1] + mapList(m[2])
	}
	if m := reSetConfigSP.FindStringSubmatch(text); m != nil {
		inner := strings.ReplaceAll(m[2], "''", "'")
		return m[1] + strings.ReplaceAll(mapList(inner), "'", "''") + m[3]
	}
	return text
}

// splitPathList 按逗号拆分搜索路径（双引号里的逗号不算）。
func splitPathList(s string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQ = !inQ
			cur.WriteByte(c)
		case c == ',' && !inQ:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if strings.TrimSpace(cur.String()) != "" {
		out = append(out, cur.String())
	}
	return out
}

func (im *pgImporter) run() error {
	res := im.res
	for {
		if err := im.ctx.Err(); err != nil {
			return err
		}
		st, err := im.sp.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取 SQL 文件: %w", err)
		}
		text := st.Text
		if strings.HasPrefix(text, "\\") {
			if err := im.meta(st); err != nil {
				return err
			}
			continue
		}
		ts := leadTokens(text, 10, false)
		if len(ts) == 0 {
			continue
		}
		if t := tableOf(text, ts); t != "" {
			im.table = t
		}
		kw := ts[0].s
		if ts[0].quoted {
			kw = ""
		}
		text = im.mapSchemas(text, ts)
		// 扩展
		if kw == "CREATE" && len(ts) > 1 && ts[1].is("EXTENSION") {
			if m := reCreateExt.FindStringSubmatch(text); m != nil {
				name := m[1]
				if strings.HasPrefix(name, `"`) {
					name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
				}
				var one int
				if im.conn.QueryRowContext(im.ctx, "SELECT 1 FROM pg_extension WHERE extname = $1", name).Scan(&one) == nil {
					res.Skipped++
					continue
				}
				res.Statements++
				if im.opts.CreateExtensions {
					stmt := "CREATE EXTENSION IF NOT EXISTS " + pg.QuoteIdent(name)
					if sm := reExtSchema.FindStringSubmatch(text[len(m[0]):]); sm != nil {
						schema := sm[1]
						if strings.HasPrefix(schema, `"`) {
							schema = strings.ReplaceAll(schema[1:len(schema)-1], `""`, `"`)
						}
						stmt += " WITH SCHEMA " + pg.QuoteIdent(schema)
					}
					if im.autoTx {
						if err := im.commit(); err != nil {
							return isCanceled(im.ctx, err)
						}
					}
					if err := im.execRaw(stmt); err != nil {
						if ferr := im.fail(st, res.Statements, fmt.Errorf("创建扩展 %s 失败：%w", name, err), pgFatal(err)); ferr != nil {
							return ferr
						}
					}
					continue
				}
				if ferr := im.fail(st, res.Statements, fmt.Errorf("需要扩展 %s：Lemi 不执行 CREATE EXTENSION，请由数据库管理员先在目标库创建该扩展", name), false); ferr != nil {
					return ferr
				}
				continue
			}
		}
		if kw == "COMMENT" && len(ts) > 2 && ts[1].is("ON") && ts[2].is("EXTENSION") {
			res.Skipped++
			continue
		}
		control := false
		switch kw {
		case "BEGIN", "END", "ABORT":
			control = true
		case "COMMIT", "ROLLBACK":
			control = !(len(ts) > 1 && (ts[1].is("PREPARED") || ts[1].is("TO")))
		case "START":
			control = len(ts) > 1 && ts[1].is("TRANSACTION")
		}
		nonTx := pgNonTx(ts)
		if (control || nonTx || kw == "COPY") && im.autoTx {
			if err := im.commit(); err != nil {
				return isCanceled(im.ctx, err)
			}
		}
		if kw == "COPY" {
			if err := im.copy(st, text); err != nil {
				return err
			}
			im.progress(false)
			continue
		}
		useTx := !control && !nonTx
		if useTx && !im.inFileTx && !im.autoTx {
			if err := im.exec("BEGIN"); err != nil {
				return isCanceled(im.ctx, err)
			}
			im.autoTx = true
		}
		res.Statements++
		err = im.execStmt(text, useTx)
		if err != nil {
			if cerr := im.ctx.Err(); cerr != nil {
				return cerr
			}
			if ferr := im.fail(st, res.Statements, err, pgFatal(err)); ferr != nil {
				return ferr
			}
		} else if control {
			switch kw {
			case "BEGIN", "START":
				im.inFileTx = true
			case "COMMIT", "END", "ROLLBACK", "ABORT":
				im.inFileTx = false
			}
		}
		if useTx && im.autoTx && err == nil {
			im.pending = append(im.pending, pgPending{text: text, st: st})
			im.pendingLen += len(text)
			if len(im.pending) >= im.opts.CommitEvery || im.pendingLen >= commitBytes || pgCommitAfter(ts) {
				if err := im.commit(); err != nil {
					return isCanceled(im.ctx, err)
				}
			}
		}
		im.progress(false)
	}
}

// execStmt 执行一条语句；「跳过并记录」时在事务里包一层 SAVEPOINT，出错只回滚这一条。
// useTx 为假（事务控制语句、不能在事务里执行的语句）时直接执行。
func (im *pgImporter) execStmt(text string, useTx bool) error {
	if !im.opts.ContinueOnError || !useTx || !(im.autoTx || im.inFileTx) {
		return im.exec(text)
	}
	if err := im.exec("SAVEPOINT lemi_import"); err != nil {
		return err
	}
	if err := im.exec(text); err != nil {
		if rerr := im.exec("ROLLBACK TO SAVEPOINT lemi_import"); rerr != nil {
			return rerr
		}
		return err
	}
	return im.exec("RELEASE SAVEPOINT lemi_import")
}

// meta 处理 psql 元命令。
func (im *pgImporter) meta(st sqlsplit.Statement) error {
	cmd := st.Text
	name := cmd
	if i := strings.IndexAny(cmd, " \t"); i > 0 {
		name = cmd[:i]
	}
	switch name {
	case "\\connect", "\\c":
		im.res.Statements++
		return im.fail(st, im.res.Statements, errors.New("文件里有 \\connect（多个数据库的转储），请按数据库分别导入"), true)
	case "\\restrict", "\\unrestrict", "\\set", "\\unset", "\\pset", "\\encoding", "\\echo", "\\qecho", "\\.", "\\timing", "\\x":
		im.res.Skipped++
		return nil
	}
	im.res.Statements++
	return im.fail(st, im.res.Statements, fmt.Errorf("不支持 psql 元命令 %s", name), false)
}

// copy 执行 COPY … FROM stdin 段（数据原样流给服务器）。
func (im *pgImporter) copy(st sqlsplit.Statement, text string) error {
	res := im.res
	res.Statements++
	info := sqlclass.Classify(text, "postgres")
	if info.Forbidden != "" || !reCopyStdin.MatchString(text) {
		msg := "导入文件里只支持 COPY … FROM stdin"
		if info.Forbidden != "" {
			msg = info.Forbidden
		}
		return im.fail(st, res.Statements, errors.New(msg), false)
	}
	if im.opts.ContinueOnError && (im.inFileTx || im.autoTx) {
		if err := im.exec("SAVEPOINT lemi_import"); err != nil {
			return isCanceled(im.ctx, err)
		}
	}
	pr, pw := io.Pipe()
	readDone := make(chan error, 1)
	go func() {
		// 攒成大块再交给 CopyFrom（逐行写会变成逐行一个 CopyData 消息）
		bw := bufio.NewWriterSize(pw, 256<<10)
		_, err := im.sp.ReadCopyData(bw)
		if err == nil {
			err = bw.Flush()
		}
		pw.CloseWithError(err)
		readDone <- err
	}()
	copyErr := withPgConn(im.conn, func(pc *pgconn.PgConn) error {
		_, err := pc.CopyFrom(im.ctx, pr, text)
		return err
	})
	// 不管 COPY 成功与否都读完这一段数据，切分器才能接着往下切
	_, _ = io.Copy(io.Discard, pr)
	readErr := <-readDone
	if readErr != nil {
		if errors.Is(readErr, sqlsplit.ErrCopyNotTerminated) {
			return fmt.Errorf("%w（%v）", ErrIncomplete, readErr)
		}
		return fmt.Errorf("读取 COPY 数据: %w", readErr)
	}
	if copyErr != nil {
		if cerr := im.ctx.Err(); cerr != nil {
			return cerr
		}
		if im.opts.ContinueOnError && (im.inFileTx || im.autoTx) {
			if err := im.exec("ROLLBACK TO SAVEPOINT lemi_import"); err != nil {
				return isCanceled(im.ctx, err)
			}
		}
		return im.fail(st, res.Statements, copyErr, pgFatal(copyErr))
	}
	if im.opts.ContinueOnError && (im.inFileTx || im.autoTx) {
		if err := im.exec("RELEASE SAVEPOINT lemi_import"); err != nil {
			return isCanceled(im.ctx, err)
		}
	}
	return nil
}
