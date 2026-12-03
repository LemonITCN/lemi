package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
)

// MySQL（mysqldump、lemi）与 SQLite（sqlite_file、lemi）的备份方式，接在 methods.go 的注册表上。
// 行为与改成注册表之前一致（docs/spec.md §12、§23）。

func init() {
	RegisterKit(&Kit{
		Driver:           "mysql",
		Methods:          []Method{mysqldumpMethod{}, lemiMySQLMethod{}},
		SelectDatabases:  true,
		Scope:            mysqlScope,
		Mapping:          mysqlMapping,
		Precheck:         mysqlPrecheck,
		VerifyConnection: true,
		MethodError:      "MySQL 连接的备份方式只能是 mysqldump 或 Lemi 自研导出器",
	})
	RegisterKit(&Kit{
		Driver:      "sqlite",
		Methods:     []Method{sqliteFileMethod{}, lemiSQLiteMethod{}},
		Precheck:    sqlitePrecheck,
		MethodError: "SQLite 连接的备份方式只能是 Lemi 自研导出器或文件快照",
	})
}

const sqlContentType = "application/sql; charset=utf-8"

// ---------------- 范围、映射、预检 ----------------

// mysqlScope 计划没选库时备份全部用户库（不含 mysql、sys、information_schema、performance_schema）。
func mysqlScope(ctx context.Context, env *Env, selected []string) ([]string, error) {
	if len(selected) > 0 {
		return selected, nil
	}
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	all, err := sc.Databases(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取库清单失败：%w", err)
	}
	var dbs []string
	for _, d := range all {
		if !d.System {
			dbs = append(dbs, d.Name)
		}
	}
	if len(dbs) == 0 {
		return nil, errors.New("没有可备份的库")
	}
	return dbs, nil
}

// mysqlMapping 备份里的每个库 → 目标库名（没给的用原名），目标库名不能重复。
func mysqlMapping(dbs []string, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, db := range dbs {
		to := db
		if v, ok := in[db]; ok && strings.TrimSpace(v) != "" {
			to = strings.TrimSpace(v)
		}
		if !validDBName(to) {
			return nil, apperr.Bad("目标库名「%s」不正确", to)
		}
		out[db] = to
	}
	seen := map[string]bool{}
	for _, to := range out {
		if seen[strings.ToLower(to)] {
			return nil, apperr.Bad("两个库不能还原到同一个目标库「%s」", to)
		}
		seen[strings.ToLower(to)] = true
	}
	return out, nil
}

// mysqlPrecheck 目标库是否存在、是否有表或例程（有就要输入库名确认覆盖）。
func mysqlPrecheck(ctx context.Context, env *RestoreEnv) ([]PrecheckItem, error) {
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	var items []PrecheckItem
	for _, db := range env.Run.DatabaseList() {
		to := env.Mapping[db]
		it := PrecheckItem{Source: db, Target: to}
		var cnt int
		if err := sc.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?`, to).Scan(&cnt); err != nil {
			return nil, apperr.Wrap("precheck_failed", err)
		}
		it.Exists = cnt > 0
		if it.Exists {
			_ = sc.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ?`, to).Scan(&it.Tables)
			var routines int
			_ = sc.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = ?`, to).Scan(&routines)
			it.NeedConfirm = it.Tables+routines > 0
			if it.NeedConfirm {
				it.ConfirmText = to
			}
		}
		items = append(items, it)
	}
	return items, nil
}

// sqlitePrecheck 目标文件里有表或视图时要输入连接名确认覆盖。
func sqlitePrecheck(ctx context.Context, env *RestoreEnv) ([]PrecheckItem, error) {
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	var n int
	_ = sc.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`).Scan(&n)
	return []PrecheckItem{{Source: "main", Target: "main", Exists: true, Tables: n, NeedConfirm: n > 0, ConfirmText: env.Conn.Name}}, nil
}

// ---------------- 还原方式 ----------------

type mysqlClientRestorer struct{}

func (mysqlClientRestorer) ID() string             { return RestoreMySQLClient }
func (mysqlClientRestorer) Name() (string, string) { return "mysql 客户端", "mysql client" }

// CanRename 按映射改写 CREATE DATABASE 与 USE 行，能改库名。
func (mysqlClientRestorer) CanRename() bool { return true }

func (mysqlClientRestorer) Available(ctx context.Context, env *Env) (bool, string) {
	if t := env.s.Tools; t != nil {
		if ok, _ := t.Available(); ok {
			return true, ""
		}
	}
	return false, "本平台没有可用的 mysql 客户端，请改用 Lemi 自研导入器"
}

// Restore 用对应版本的 mysql 客户端还原（库名映射改写 CREATE DATABASE 与 USE 行）。
func (mysqlClientRestorer) Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error) {
	s := env.s
	sc, err := env.SQL(ctx)
	if err != nil {
		return nil, err
	}
	info, err := sc.Server(ctx)
	if err != nil {
		return nil, err
	}
	tool, warns, err := s.Tools.Resolve(ctx, info.Product, info.Version, true, nil)
	if err != nil {
		return nil, err
	}
	cc, closeFn, err := s.clientConn(ctx, env.Conn)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	in := src
	if renamed(env.Mapping) {
		in = newDBRenamer(src, env.Mapping)
	}
	w2, err := tool.Restore(ctx, cc, "", s.tmpDir("client"), in)
	warns = append(warns, w2...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tool": "mysql " + tool.Version, "warnings": warns}, nil
}

type lemiRestorer struct{}

func (lemiRestorer) ID() string                                             { return RestoreLemi }
func (lemiRestorer) Name() (string, string)                                 { return "Lemi 自研导入器", "Lemi importer" }
func (lemiRestorer) Available(ctx context.Context, env *Env) (bool, string) { return true, "" }

// CanRename 库名映射作用于 CREATE / DROP / ALTER DATABASE 与 USE（SQLite 的 Kit 没有 Mapping，不会改名）。
func (lemiRestorer) CanRename() bool { return true }

// Restore 用自研导入器执行 SQL（库名映射作用于 CREATE / DROP / ALTER DATABASE 与 USE）。
func (lemiRestorer) Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error) {
	return env.s.importLemi(ctx, env.Conn, src, env.Mapping, env.prog)
}

type sqliteFileRestorer struct{}

func (sqliteFileRestorer) ID() string { return RestoreSQLiteFile }
func (sqliteFileRestorer) Name() (string, string) {
	return "替换数据库文件", "Replace the database file"
}
func (sqliteFileRestorer) Available(ctx context.Context, env *Env) (bool, string) { return true, "" }
func (sqliteFileRestorer) CanRename() bool                                        { return false }

// Restore 用快照替换 SQLite 文件（原文件改名保留）。
func (sqliteFileRestorer) Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error) {
	bak, err := env.s.replaceSQLiteFile(ctx, env.Conn, src)
	if err != nil {
		return nil, err
	}
	return map[string]any{"previous_file": bak}, nil
}

// ---------------- 备份方式 ----------------

// mysqldumpMethod 官方 mysqldump（按服务器版本选客户端，经本机回环转发连库）。
type mysqldumpMethod struct{}

func (mysqldumpMethod) Info() MethodInfo {
	return MethodInfo{ID: MethodMysqldump, Ext: ".sql", PlainContentType: sqlContentType}
}

// Available 本平台没有 mysqldump、清单里没有适用于这个服务器版本的客户端时不可用；MariaDB 不作为默认（建议自研导出器）。
func (mysqldumpMethod) Available(ctx context.Context, env *Env) Availability {
	s := env.s
	md := Availability{Available: true}
	if s.Tools == nil {
		md.Available, md.Reason = false, "mysqldump 不可用"
	} else if ok, why := s.Tools.Available(); !ok {
		md.Available, md.Reason = false, why
	}
	mariadb := false
	if info := env.Server; info.Product != "" {
		mariadb = info.Product == "MariaDB"
		if s.Tools != nil && md.Available && (s.Tools.Custom == nil || s.Tools.Custom().Mysqldump == "") {
			platform, _ := dumptools.Platform()
			if _, warns, err := s.Tools.Manifest.Pick(info.Product, info.Version, platform); err != nil {
				md.Available, md.Reason = false, err.Error()
			} else {
				md.Warnings = warns
			}
		}
	}
	md.Default = md.Available && !mariadb
	return md
}

// CheckPlan 保存计划时：本平台根本没有 mysqldump 就不让选。
func (mysqldumpMethod) CheckPlan(env *Env) error {
	if t := env.s.Tools; t != nil {
		if ok, why := t.Available(); !ok {
			return apperr.Bad("%s", why)
		}
	}
	return nil
}

func (mysqldumpMethod) Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error {
	return env.s.produceMysqldump(ctx, env.Conn, env.Server, env.Databases, w, out, env.prog, env.warnings)
}

func (mysqldumpMethod) Restorers() []Restorer {
	return []Restorer{mysqlClientRestorer{}, lemiRestorer{}}
}

// Verify mysql 客户端可用时用它还原到校验连接的临时库，否则用自研导入器。
func (mysqldumpMethod) Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error {
	useClient, _ := mysqlClientRestorer{}.Available(ctx, &env.Env)
	return env.s.verifyMySQL(ctx, env.Run, env.Target, env.Manifest, src, useClient, res, env.prog)
}

// lemiMySQLMethod 自研导出器（Navicat 格式 SQL，带每张表的内容哈希）。
type lemiMySQLMethod struct{}

func (lemiMySQLMethod) Info() MethodInfo {
	return MethodInfo{ID: MethodLemi, Ext: ".sql", PlainContentType: sqlContentType}
}

// Available 总是可用；mysqldump 不作为默认时（不可用、MariaDB）它是默认。
func (lemiMySQLMethod) Available(ctx context.Context, env *Env) Availability {
	return Availability{Available: true, Default: !mysqldumpMethod{}.Available(ctx, env).Default}
}

func (lemiMySQLMethod) Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error {
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	return env.s.produceLemi(ctx, sc, env.Conn, env.Databases, w, out, env.prog)
}

func (lemiMySQLMethod) Restorers() []Restorer { return []Restorer{lemiRestorer{}} }

func (lemiMySQLMethod) Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error {
	return env.s.verifyMySQL(ctx, env.Run, env.Target, env.Manifest, src, false, res, env.prog)
}

// sqliteFileMethod 文件快照（VACUUM INTO，得到 .db 文件）。
type sqliteFileMethod struct{}

func (sqliteFileMethod) Info() MethodInfo {
	return MethodInfo{ID: MethodSQLiteFile, Ext: ".db", PlainContentType: "application/vnd.sqlite3"}
}

func (sqliteFileMethod) Available(ctx context.Context, env *Env) Availability {
	return Availability{Available: true, Default: true}
}

func (sqliteFileMethod) Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error {
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	return env.s.produceSQLiteFile(ctx, sc, w, out, env.prog)
}

func (sqliteFileMethod) Restorers() []Restorer { return []Restorer{sqliteFileRestorer{}} }

func (sqliteFileMethod) Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error {
	return env.s.verifySQLite(ctx, env.Run, env.Manifest, src, res, env.prog)
}

// lemiSQLiteMethod 自研导出器（SQLite 格式 SQL）。
type lemiSQLiteMethod struct{}

func (lemiSQLiteMethod) Info() MethodInfo {
	return MethodInfo{ID: MethodLemi, Ext: ".sql", PlainContentType: sqlContentType}
}

func (lemiSQLiteMethod) Available(ctx context.Context, env *Env) Availability {
	return Availability{Available: true}
}

func (lemiSQLiteMethod) Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error {
	sc, err := env.SQL(ctx)
	if err != nil {
		return err
	}
	return env.s.produceLemi(ctx, sc, env.Conn, env.Databases, w, out, env.prog)
}

func (lemiSQLiteMethod) Restorers() []Restorer { return []Restorer{lemiRestorer{}} }

func (lemiSQLiteMethod) Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error {
	return env.s.verifySQLite(ctx, env.Run, env.Manifest, src, res, env.prog)
}
