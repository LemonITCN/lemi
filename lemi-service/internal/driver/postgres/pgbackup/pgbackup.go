// Package pgbackup 是 PostgreSQL 的备份方式（docs/drivers/postgres.md §13、§14，docs/drivers.md §12.10）：
// pg_dump（官方客户端，plain 格式，按服务器主版本选客户端）与 lemi（自研导出器，COPY 格式），以及还原与还原校验。
//
// 放在单独的包里：备份引擎依赖 sqldump，sqldump 依赖驱动包，驱动包不能反过来依赖备份引擎。装配在 internal/app/mod_backup.go。
//
// 一份备份是连接的默认数据库（catalog）里的若干模式（Lemi 的「库」）。还原校验在校验连接上新建临时数据库
// lemi_verify_<随机>（CREATE DATABASE … TEMPLATE template0），还原进去逐表比对行数与内容哈希，结束时一定删除
// （DROP DATABASE … WITH (FORCE)，12 先断开会话再删）。
package pgbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	pg "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
)

// 备份与还原方式 ID。
const (
	MethodPgDump = "pg_dump"
	MethodLemi   = "lemi"
	RestorePsql  = "psql"
	RestoreLemi  = "lemi"
)

const (
	sqlContentType = "application/sql; charset=utf-8"
	hashAlgorithm  = "lemi-sqldump v1"
)

func init() {
	backup.RegisterKit(&backup.Kit{
		Driver:           "postgres",
		Methods:          []backup.Method{pgDumpMethod{}, lemiMethod{}},
		SelectDatabases:  true,
		Scope:            scope,
		Mapping:          mapping,
		Precheck:         precheck,
		VerifyConnection: true,
		MethodError:      "PostgreSQL 连接的备份方式只能是 pg_dump 或 Lemi 自研导出器",
	})
}

// ---------------- 范围、映射、预检 ----------------

// userSchemas 默认数据库里的用户模式（不含 pg_catalog、information_schema、pg_toast*、pg_temp_*）。
func userSchemas(ctx context.Context, sc driver.SQLConn) ([]string, error) {
	list, err := sc.Databases(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取模式清单失败：%w", err)
	}
	var out []string
	for _, d := range list {
		if !d.System {
			out = append(out, d.Name)
		}
	}
	return out, nil
}

// scope 计划没选模式时备份默认数据库里的全部用户模式；选了的模式必须存在。
func scope(ctx context.Context, env *backup.Env, selected []string) ([]string, error) {
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	all, err := userSchemas(ctx, sc)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		if len(all) == 0 {
			return nil, errors.New("没有可备份的模式")
		}
		return all, nil
	}
	have := map[string]bool{}
	for _, s := range all {
		have[s] = true
	}
	for _, s := range selected {
		if !have[s] {
			return nil, apperr.Bad("模式「%s」不存在", s)
		}
	}
	return selected, nil
}

func validSchemaName(n string) bool {
	return n != "" && len(n) <= 63 && !strings.ContainsRune(n, 0) && strings.TrimSpace(n) == n && !strings.HasPrefix(strings.ToLower(n), "pg_")
}

// mapping 备份里的每个模式 → 目标模式（没给的用原名），目标模式不能重复。
func mapping(dbs []string, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, db := range dbs {
		to := db
		if v, ok := in[db]; ok && strings.TrimSpace(v) != "" {
			to = strings.TrimSpace(v)
		}
		if !validSchemaName(to) {
			return nil, apperr.Bad("目标模式名「%s」不正确", to)
		}
		out[db] = to
	}
	seen := map[string]bool{}
	for _, to := range out {
		if seen[to] {
			return nil, apperr.Bad("两个模式不能还原到同一个目标模式「%s」", to)
		}
		seen[to] = true
	}
	return out, nil
}

// renamed 映射里有没有改名。
func renamed(m map[string]string) bool {
	for k, v := range m {
		if k != v {
			return true
		}
	}
	return false
}

// precheck 目标模式是否存在、里面有没有对象（有就要输入模式名确认覆盖）。
func precheck(ctx context.Context, env *backup.RestoreEnv) ([]backup.PrecheckItem, error) {
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	var items []backup.PrecheckItem
	for _, db := range env.Run.DatabaseList() {
		to := db
		if v, ok := env.Mapping[db]; ok {
			to = v
		}
		it := backup.PrecheckItem{Source: db, Target: to}
		if err := sc.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, to).Scan(&it.Exists); err != nil {
			return nil, apperr.Wrap("precheck_failed", err)
		}
		if it.Exists {
			var objs int
			// 扩展自带的对象（public 里的 pg_trgm 函数等）不算
			_ = sc.DB().QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm') AND NOT c.relispartition
					AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')),
				(SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S')
					AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e'))
				+ (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1
					AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'))`, to).Scan(&it.Tables, &objs)
			it.NeedConfirm = objs > 0
			if it.NeedConfirm {
				it.ConfirmText = to
			}
		}
		items = append(items, it)
	}
	return items, nil
}

// ---------------- 客户端工具 ----------------

// resolveTool 按服务器版本选（必要时下载）pg_dump / psql。
func resolveTool(ctx context.Context, env *backup.Env, server driver.ServerInfo) (*dumptools.PGTool, []string, error) {
	tm := env.Tools()
	if tm == nil {
		return nil, nil, errors.New("pg_dump 不可用")
	}
	env.Progress.Phase("preparing_tool")
	ft, warns, err := tm.ResolveFamily(ctx, "postgres", server.Product, server.Version, true, func(done, total int64) {
		env.Progress.Phase("downloading_tool")
	})
	if err != nil {
		return nil, warns, err
	}
	t, err := dumptools.PGToolFrom(ft)
	env.Progress.Phase("running")
	return t, warns, err
}

// clientConn 客户端工具的连接参数：一律经备份引擎开的本机转发（SSH 隧道、代理、网络策略都在转发的拨号里），
// 连接串里 host 仍是真实主机名，verify-full 照样校验证书。catalog 为空时连连接设置里的默认数据库。
func clientConn(ctx context.Context, env *backup.Env, catalog string) (dumptools.PGConn, func(), error) {
	p, err := env.Params()
	if err != nil {
		return dumptools.PGConn{}, nil, err
	}
	cfg := &driver.ConnConfig{Params: p}
	host, port := strings.TrimSpace(cfg.Str("host")), cfg.Int("port", 5432)
	addr, closeFn, err := env.Forward(ctx, host, port)
	if err != nil {
		return dumptools.PGConn{}, nil, err
	}
	if catalog == "" {
		catalog = (&pg.Driver{}).DefaultCatalog(p)
	}
	return dumptools.PGConn{Host: host, Port: port, User: cfg.Str("user"), Password: cfg.Str("password"), Database: catalog,
		SSLMode: cfg.Str("tls_mode"), SSLCA: cfg.Str("tls_ca"), SSLCert: cfg.Str("tls_cert"), SSLKey: cfg.Str("tls_key"),
		AppName: cfg.Str("application_name"), Forwarded: addr}, closeFn, nil
}

func toolsAvailable(env *backup.Env) (bool, string) {
	tm := env.Tools()
	if tm == nil {
		return false, "pg_dump 不可用"
	}
	return tm.AvailableFamily("postgres")
}

// ---------------- 备份方式：pg_dump ----------------

type pgDumpMethod struct{}

func (pgDumpMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodPgDump, Ext: ".sql", PlainContentType: sqlContentType}
}

// Available 本平台没有 pg_dump、清单里没有适用于这个服务器版本的客户端时不可用；PG 协议兼容的其他数据库不作为默认。
func (pgDumpMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	a := backup.Availability{Available: true}
	if ok, why := toolsAvailable(env); !ok {
		return backup.Availability{Reason: why}
	}
	// 管理员指定了服务器上的客户端时不按清单选版本（客户端比服务器旧时 pg_dump 自己会报错）
	if env.Server.Version != "" && !env.Tools().HasCustom("postgres") {
		platform, err := dumptools.Platform()
		if err != nil {
			return backup.Availability{Reason: err.Error()}
		}
		_, warns, err := env.Tools().Manifest.PickFamily("postgres", env.Server.Product, env.Server.Version, platform)
		if err != nil {
			return backup.Availability{Reason: err.Error()}
		}
		a.Warnings = warns
	}
	a.Default = env.Server.Product == "" || env.Server.Product == "PostgreSQL"
	return a
}

// CheckPlan 保存计划时：本平台根本没有 pg_dump 就不让选。
func (pgDumpMethod) CheckPlan(env *backup.Env) error {
	if ok, why := toolsAvailable(env); !ok {
		return apperr.Bad("%s", why)
	}
	return nil
}

// Backup 用 pg_dump 导出 plain 格式（--clean --if-exists，还原时覆盖同名对象）。计划选的是全部用户模式时导出整个数据库
// （含扩展），否则按模式导出（不含扩展）。边写边从 COPY 段统计每张表的行数与内容哈希写进清单。
func (pgDumpMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	tool, warns, err := resolveTool(ctx, env, env.Server)
	for _, x := range warns {
		env.Warn(x)
	}
	if err != nil {
		return err
	}
	all, err := userSchemas(ctx, sc)
	if err != nil {
		return err
	}
	cc, closeFn, err := clientConn(ctx, env, "")
	if err != nil {
		return err
	}
	defer closeFn()
	obs := sqldump.NewPGDumpObserver()
	obs.OnTable = func(schema, table string) { env.Progress.Table(schema, table) }
	obs.OnRows = env.Progress.AddRows
	opts := dumptools.PGDumpOptions{Format: "plain", Clean: true, FixedSession: true}
	var dst io.Writer = io.MultiWriter(w, obs)
	if !sameSet(all, env.Databases) {
		opts.Schemas = env.Databases
		// 按模式导出时 pg_dump 会写 DROP SCHEMA IF EXISTS public / CREATE SCHEMA public：public 里有扩展等没导出的对象时
		// 还原会失败，而且任何库都自带 public，这两句去掉
		dst = newLineFilter(dst, map[string]bool{"DROP SCHEMA IF EXISTS public;": true, "CREATE SCHEMA public;": true})
	} else {
		env.Warn("计划包含全部模式，按整个数据库导出（含扩展）")
	}
	dw, err := tool.Dump(ctx, cc, opts, env.TmpDir("pg-client"), dst)
	for _, x := range dw {
		env.Warn(x)
	}
	if err != nil {
		return err
	}
	if f, ok := dst.(*lineFilter); ok {
		if err := f.Close(); err != nil {
			return err
		}
	}
	out.Tool = "pg_dump " + tool.Version
	out.Databases = completeManifest(obs.Manifest(), env.Databases)
	out.HashAlgorithm = hashAlgorithm
	return nil
}

func (pgDumpMethod) Restorers() []backup.Restorer {
	return []backup.Restorer{psqlRestorer{}, lemiRestorer{}}
}

// Verify psql 可用时用它还原到临时库，否则用自研导入器（它能导入 pg_dump 的 plain 文件）。
func (pgDumpMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	usePsql, _ := psqlRestorer{}.Available(ctx, &env.Env)
	return verify(ctx, env, src, res, usePsql)
}

// ---------------- 备份方式：Lemi 自研导出器 ----------------

type lemiMethod struct{}

func (lemiMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodLemi, Ext: ".sql", PlainContentType: sqlContentType}
}

// Available 总是可用；pg_dump 不作为默认时（不可用、兼容库）它是默认。
func (lemiMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	return backup.Availability{Available: true, Default: !pgDumpMethod{}.Available(ctx, env).Default}
}

// Backup 自研导出器（COPY 格式，可重复导入：先删外键再按依赖倒序删除），一个 REPEATABLE READ 快照，每张表带内容哈希。
func (lemiMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	conn, err := sc.DB().Conn(ctx)
	if err != nil {
		return fmt.Errorf("连接数据库失败：%w", err)
	}
	defer conn.Close()
	host := ""
	if p, err := env.Params(); err == nil {
		cfg := &driver.ConnConfig{Params: p}
		if h := cfg.Str("host"); h != "" {
			host = net.JoinHostPort(h, strconv.Itoa(cfg.Int("port", 5432)))
		}
	}
	man, err := sqldump.Export(ctx, conn, w, sqldump.ExportOptions{Dialect: sqldump.Postgres, Databases: env.Databases, PGCopy: true, CreateDatabase: true,
		ConnectionName: env.Conn.Name, HostLabel: host, Progress: func(p sqldump.Progress) {
			env.Progress.Table(p.Database, p.Table)
			env.Progress.Tables(p.TablesDone, p.TablesTotal)
			env.Progress.Rows(p.Rows)
		}})
	if err != nil {
		return err
	}
	out.Tool = man.Tool
	out.Databases = man.Databases
	out.HashAlgorithm = hashAlgorithm
	out.Warnings = append(out.Warnings, man.Warnings...)
	return nil
}

func (lemiMethod) Restorers() []backup.Restorer { return []backup.Restorer{lemiRestorer{}} }

func (lemiMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	return verify(ctx, env, src, res, false)
}

// ---------------- 还原方式 ----------------

type psqlRestorer struct{}

func (psqlRestorer) ID() string { return RestorePsql }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (psqlRestorer) Name() (string, string) { return "psql 客户端", "psql client" }

// CanRename pg_dump 的文件里模式名写死在每个对象上，psql 还原不能改名。
func (psqlRestorer) CanRename() bool { return false }

func (psqlRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	if ok, why := toolsAvailable(env); !ok {
		return false, why + "；可以改用 Lemi 自研导入器还原"
	}
	return true, ""
}

// Restore 用对应版本的 psql 还原（整个文件一个事务，出错即停并整体回滚）。pg_dump 的文件里模式名写死在每个对象上，不能改名。
func (psqlRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	if renamed(env.Mapping) {
		return nil, apperr.Bad("pg_dump 的备份不能改模式名还原：请按原名还原，或改用 Lemi 自研导入器")
	}
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	info, err := sc.Server(ctx)
	if err != nil {
		return nil, err
	}
	tool, warns, err := resolveTool(ctx, &env.Env, info)
	if err != nil {
		return nil, err
	}
	cc, closeFn, err := clientConn(ctx, &env.Env, "")
	if err != nil {
		return nil, err
	}
	defer closeFn()
	w2, err := tool.Restore(ctx, cc, "plain", env.TmpDir("pg-client"), restoreInput(src))
	warns = append(warns, w2...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tool": "psql " + tool.Version, "warnings": warns}, nil
}

type lemiRestorer struct{}

func (lemiRestorer) ID() string                                                    { return RestoreLemi }
func (lemiRestorer) Name() (string, string)                                        { return "Lemi 自研导入器", "Lemi importer" }
func (lemiRestorer) CanRename() bool                                               { return true }
func (lemiRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) { return true, "" }

// Restore 用自研导入器执行（Lemi 与 pg_dump 的 plain 文件都能导入；模式映射作用于 CREATE / DROP / ALTER SCHEMA 与 search_path）。
func (lemiRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := sc.DB().Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	dm := map[string]string{}
	for k, v := range env.Mapping {
		if k != v {
			dm[k] = v
		}
	}
	if env.Run != nil && env.Run.Method == MethodPgDump {
		src = restoreInput(src)
	}
	res, err := sqldump.Import(ctx, conn, src, sqldump.ImportOptions{Dialect: sqldump.Postgres, DatabaseMap: dm, Progress: func(p sqldump.ImportProgress) {
		env.Progress.Statements(p.Statements, p.Errors)
		env.Progress.Table("", p.Table)
	}})
	out := map[string]any{"import": res}
	if err != nil {
		if errors.Is(err, sqldump.ErrIncomplete) {
			return out, fmt.Errorf("备份文件不完整（可能被截断）：%w", err)
		}
		return out, err
	}
	return out, nil
}

// ---------------- 还原校验 ----------------

// verify 在校验连接上新建临时数据库，还原进去，按清单逐表比对行数与内容哈希，最后删除临时库（即使 ctx 已取消）。
func verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult, usePsql bool) error {
	if env.Target == nil {
		return errors.New("还没有设置 PostgreSQL 校验连接")
	}
	res.Connection = env.Target.Name
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	var vnum int
	if err := sc.DB().QueryRowContext(ctx, "SELECT current_setting('server_version_num')::int").Scan(&vnum); err != nil {
		return err
	}
	tmp := "lemi_verify_" + strings.ToLower(ids.RandomToken(8))
	res.TempDatabases = []string{tmp}
	if _, err := sc.DB().ExecContext(ctx, "CREATE DATABASE "+pg.QuoteIdent(tmp)+" TEMPLATE template0 ENCODING 'UTF8'"); err != nil {
		res.TempDatabases = nil
		return fmt.Errorf("在校验连接上创建临时库失败（校验连接的角色需要 CREATEDB）：%w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		res.TempDBDropped = true
		if err := dropDatabase(dctx, sc, tmp, vnum); err != nil {
			res.TempDBDropped = false
			res.TempDropErrors = append(res.TempDropErrors, tmp+"："+err.Error())
		}
	}()
	if usePsql {
		info, err := sc.Server(ctx)
		if err != nil {
			return err
		}
		tool, _, err := resolveTool(ctx, &env.Env, info)
		if err != nil {
			return err
		}
		cc, closeFn, err := clientConn(ctx, &env.Env, tmp)
		if err != nil {
			return err
		}
		res.Method = "psql " + tool.Version
		_, err = tool.Restore(ctx, cc, "plain", env.TmpDir("pg-client"), restoreInput(src))
		closeFn()
		if err != nil {
			return fmt.Errorf("还原到临时库失败：%w", err)
		}
	} else {
		res.Method = sqldump.ToolName
		tsc, err := sqlAt(ctx, &env.Env, tmp)
		if err != nil {
			return err
		}
		conn, err := tsc.DB().Conn(ctx)
		if err != nil {
			return err
		}
		_, err = sqldump.Import(ctx, conn, src, sqldump.ImportOptions{Dialect: sqldump.Postgres, CreateExtensions: true, Progress: func(p sqldump.ImportProgress) {
			env.Progress.Statements(p.Statements, p.Errors)
		}})
		conn.Close()
		if err != nil {
			return fmt.Errorf("还原到临时库失败：%w", err)
		}
	}
	env.Progress.Phase("comparing")
	tsc, err := sqlAt(ctx, &env.Env, tmp)
	if err != nil {
		return err
	}
	conn, err := tsc.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, dbm := range env.Manifest.Databases {
		got := map[string]bool{}
		rows, err := conn.QueryContext(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind = 'r'`, dbm.Name)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				got[n] = true
			}
		}
		rows.Close()
		for _, t := range dbm.Tables {
			if err := ctx.Err(); err != nil {
				return err
			}
			res.TablesChecked++
			env.Progress.Table(dbm.Name, t.Name)
			if !got[t.Name] {
				res.Mismatches = append(res.Mismatches, backup.Mismatch{Database: dbm.Name, Table: t.Name, ExpectedRows: t.Rows, Error: "还原后缺少这张表"})
				continue
			}
			delete(got, t.Name)
			mm := backup.Mismatch{Database: dbm.Name, Table: t.Name, ExpectedRows: t.Rows, ExpectedHash: t.Hash}
			n, h, err := sqldump.TableChecksum(ctx, conn, sqldump.Postgres, dbm.Name, t.Name)
			if err != nil {
				mm.Error = err.Error()
				res.Mismatches = append(res.Mismatches, mm)
				continue
			}
			mm.GotRows = n
			if t.Hash != "" {
				res.HashChecked = true
				mm.GotHash = h
			}
			res.RowsChecked += n
			if n != t.Rows || (t.Hash != "" && h != t.Hash) {
				res.Mismatches = append(res.Mismatches, mm)
			}
		}
		extra := make([]string, 0, len(got))
		for n := range got {
			extra = append(extra, n)
		}
		sort.Strings(extra)
		for _, n := range extra {
			res.Mismatches = append(res.Mismatches, backup.Mismatch{Database: dbm.Name, Table: n, Error: "还原后多出了清单里没有的表"})
		}
	}
	return nil
}

// sqlAt 校验连接在某个数据库（catalog）上的数据源。
func sqlAt(ctx context.Context, env *backup.Env, catalog string) (driver.SQLConn, error) {
	ds, err := env.DataSourceAt(ctx, catalog)
	if err != nil {
		return nil, err
	}
	sc, ok := ds.(driver.SQLConn)
	if !ok {
		return nil, errors.New("不是 PostgreSQL 连接")
	}
	return sc, nil
}

// dropDatabase 删除临时库：13+ 用 WITH (FORCE) 断开残留会话，12 先逐个断开再删。
func dropDatabase(ctx context.Context, sc driver.SQLConn, name string, vnum int) error {
	q := "DROP DATABASE IF EXISTS " + pg.QuoteIdent(name)
	if vnum >= 130000 {
		_, err := sc.DB().ExecContext(ctx, q+" WITH (FORCE)")
		return err
	}
	_, _ = sc.DB().ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
	_, err := sc.DB().ExecContext(ctx, q)
	return err
}

// ---------------- 小工具 ----------------

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

// completeManifest 按备份范围的顺序整理清单：范围里没有表的模式也列出（还原校验与界面按它显示），范围外的去掉。
func completeManifest(got []sqldump.DBManifest, scope []string) []sqldump.DBManifest {
	by := map[string]sqldump.DBManifest{}
	for _, d := range got {
		by[d.Name] = d
	}
	out := make([]sqldump.DBManifest, 0, len(scope))
	for _, s := range scope {
		d, ok := by[s]
		if !ok {
			d = sqldump.DBManifest{Name: s}
		}
		out = append(out, d)
	}
	return out
}
