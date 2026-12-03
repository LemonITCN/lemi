package redis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
)

// 备份方式（docs/drivers/redis.md §13.2）：lemi（.lemiredis，DUMP + TTL + 类型）与 commands（可读的命令文本）。

// 方式 ID。
const (
	MethodLemi     = "lemi"
	MethodCommands = "commands"
)

func init() {
	backup.RegisterKit(&backup.Kit{
		Driver:           "redis",
		Methods:          []backup.Method{lemiMethod{}, commandsMethod{}},
		SelectDatabases:  true,
		Scope:            scope,
		Mapping:          mapping,
		Precheck:         precheck,
		VerifyConnection: true,
		MethodError:      "Redis 的备份方式是 lemi（DUMP 键包）或 commands（命令文本）",
	})
}

// keyspaceOf 环境里的数据源（必须是 Redis 驱动的连接）。
func keyspaceOf(ctx context.Context, env *backup.Env) (Keyspace, error) {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return nil, err
	}
	ks, ok := ds.(Keyspace)
	if !ok {
		return nil, errors.New("内部错误：不是 Redis 连接")
	}
	return ks, nil
}

func parseDBs(list []string) ([]int, error) {
	seen := map[int]bool{}
	var out []int
	for _, s := range list {
		n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(s), "db"))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("逻辑库 %q 不对", s)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out, nil
}

// scope 计划选的库（空 = 全部有键的库；一个键都没有时为 0）。
func scope(ctx context.Context, env *backup.Env, selected []string) ([]string, error) {
	ks, err := keyspaceOf(ctx, env)
	if err != nil {
		return nil, err
	}
	var dbs []int
	if len(selected) > 0 {
		if dbs, err = parseDBs(selected); err != nil {
			return nil, err
		}
		if max := ks.KeyspaceDatabases(ctx); dbs[len(dbs)-1] >= max {
			return nil, fmt.Errorf("逻辑库 %d 超出范围（这台服务器有 %d 个）", dbs[len(dbs)-1], max)
		}
	} else {
		counts, err := ks.KeyspaceCounts(ctx)
		if err != nil {
			return nil, err
		}
		for db, n := range counts {
			if n > 0 {
				dbs = append(dbs, db)
			}
		}
		sort.Ints(dbs)
		if len(dbs) == 0 {
			dbs = []int{0}
		}
	}
	out := make([]string, len(dbs))
	for i, db := range dbs {
		out[i] = strconv.Itoa(db)
	}
	return out, nil
}

// mapping 还原时源逻辑库 → 目标逻辑库（没写的按原号）。
func mapping(dbs []string, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, db := range dbs {
		target := strings.TrimPrefix(strings.TrimSpace(in[db]), "db")
		if target == "" {
			target = db
		}
		n, err := strconv.Atoi(target)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("目标逻辑库 %q 不对", in[db])
		}
		out[db] = strconv.Itoa(n)
	}
	for k := range in {
		if _, ok := out[k]; !ok {
			return nil, fmt.Errorf("备份里没有逻辑库 %s", k)
		}
	}
	return out, nil
}

func intMapping(m map[string]string) map[int]int {
	out := map[int]int{}
	for k, v := range m {
		a, err1 := strconv.Atoi(k)
		b, err2 := strconv.Atoi(v)
		if err1 == nil && err2 == nil {
			out[a] = b
		}
	}
	return out
}

// precheck 目标逻辑库是否有键：有键时要输入 db<号> 确认（确认后同名键被覆盖，其他键保留）。
func precheck(ctx context.Context, env *backup.RestoreEnv) ([]backup.PrecheckItem, error) {
	ks, err := keyspaceOf(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	counts, err := ks.KeyspaceCounts(ctx)
	if err != nil {
		return nil, err
	}
	var items []backup.PrecheckItem
	for _, src := range env.Run.DatabaseList() {
		dst := src
		if d, ok := env.Mapping[src]; ok {
			dst = d
		}
		n, _ := strconv.Atoi(dst)
		keys := counts[n]
		items = append(items, backup.PrecheckItem{Source: src, Target: dst, Exists: keys > 0, Tables: int(keys), NeedConfirm: keys > 0, ConfirmText: "db" + dst})
	}
	return items, nil
}

// produce 把导出结果写进清单。
func produce(out *backup.Produced, tool string, sums []DBSummary) {
	out.Tool = tool
	out.HashAlgorithm = HashAlgorithm
	for _, s := range sums {
		out.Databases = append(out.Databases, sqldump.DBManifest{Name: strconv.Itoa(s.DB), Tables: []sqldump.TableManifest{{Name: "keys", Rows: s.Keys, Hash: s.Hash}}})
	}
}

func exportOptions(env *backup.Env, dbs []int) ExportOptions {
	var base, last int64
	done := 0
	env.Progress.Tables(0, len(dbs))
	return ExportOptions{Databases: dbs,
		Progress: func(db int, n int64) {
			last = n
			env.Progress.Table(strconv.Itoa(db), "keys")
			env.Progress.Rows(base + n)
		},
		DBDone: func(db int) {
			base, last = base+last, 0
			done++
			env.Progress.Tables(done, len(dbs))
		},
	}
}

// expectations 清单里每个源逻辑库的键数与哈希。
func expectations(man *backup.BackupManifest) map[int]Expect {
	out := map[int]Expect{}
	for _, d := range man.Databases {
		n, err := strconv.Atoi(d.Name)
		if err != nil {
			continue
		}
		e := Expect{}
		for _, t := range d.Tables {
			if t.Name == "keys" {
				e = Expect{Keys: t.Rows, Hash: t.Hash}
			}
		}
		out[n] = e
	}
	return out
}

// verifyWith 还原校验（两种方式共用）。
func verifyWith(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult, commands bool) error {
	ks, err := keyspaceOf(ctx, &env.Env)
	if err != nil {
		return err
	}
	res.Method = MethodLemi
	if commands {
		res.Method = MethodCommands
	}
	if env.Target != nil {
		res.Connection = env.Target.Name
	}
	env.Progress.Phase("running")
	rep, err := Verify(ctx, ks, src, commands, expectations(env.Manifest), env.TmpDir("verify"))
	if rep != nil {
		res.TempDatabases = []string{"db" + strconv.Itoa(rep.TempDB)}
		res.TempDBDropped = rep.Cleaned
		res.TempDropErrors = rep.CleanErrors
		res.HashChecked = true
		for _, d := range rep.Checked {
			res.TablesChecked++
			res.RowsChecked += d.GotKeys
			if d.Err != "" || d.GotKeys != d.ExpectedKeys || (d.ExpectedHash != "" && d.GotHash != d.ExpectedHash) {
				res.Mismatches = append(res.Mismatches, backup.Mismatch{Database: strconv.Itoa(d.Source), Table: "keys", ExpectedRows: d.ExpectedKeys,
					GotRows: d.GotKeys, ExpectedHash: d.ExpectedHash, GotHash: d.GotHash, Error: d.Err})
			}
		}
		if rep.Restore != nil && rep.Restore.Failed > 0 {
			res.Mismatches = append(res.Mismatches, backup.Mismatch{Table: "keys", Error: rep.Restore.Err().Error()})
		}
	}
	return err
}

func restoreWith(ctx context.Context, env *backup.RestoreEnv, src io.Reader, commands bool) (map[string]any, error) {
	ks, err := keyspaceOf(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	env.Progress.Phase("running")
	opt := RestoreOptions{Mapping: intMapping(env.Mapping), Progress: func(n int64) { env.Progress.Rows(n) }}
	var rr *RestoreResult
	if commands {
		rr, err = RestoreCommands(ctx, ks, src, opt)
	} else {
		rr, err = RestoreLemi(ctx, ks, src, opt)
	}
	if rr == nil {
		return nil, err
	}
	for _, w := range rr.Warnings {
		env.Warn(w)
	}
	out := map[string]any{"keys": rr.Keys, "restored": rr.Restored, "rebuilt": rr.Rebuilt, "skipped": rr.Skipped, "failed": rr.Failed}
	if len(rr.Warnings) > 0 {
		out["warnings"] = rr.Warnings
	}
	if len(rr.Errors) > 0 {
		out["errors"] = rr.Errors
	}
	if err != nil {
		return out, err
	}
	return out, rr.Err()
}

// ---------------- lemi ----------------

type lemiMethod struct{}

func (lemiMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodLemi, Ext: ".lemiredis", PlainContentType: "application/x-ndjson; charset=utf-8"}
}

func (lemiMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	return backup.Availability{Available: true, Default: true}
}

func (lemiMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	ks, err := keyspaceOf(ctx, env)
	if err != nil {
		return err
	}
	dbs, err := parseDBs(env.Databases)
	if err != nil {
		return err
	}
	env.Progress.Phase("running")
	_, sums, err := ExportLemi(ctx, ks, w, exportOptions(env, dbs))
	if err != nil {
		return err
	}
	produce(out, "lemi-redis/1", sums)
	return nil
}

func (lemiMethod) Restorers() []backup.Restorer { return []backup.Restorer{lemiRestorer{}} }

func (lemiMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	return verifyWith(ctx, env, src, res, false)
}

type lemiRestorer struct{}

func (lemiRestorer) ID() string { return MethodLemi }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (lemiRestorer) Name() (string, string) { return "Lemi 自研导入器", "Lemi importer" }

// CanRename 按逻辑库号映射还原。
func (lemiRestorer) CanRename() bool { return true }
func (lemiRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	return true, ""
}
func (lemiRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	return restoreWith(ctx, env, src, false)
}

// ---------------- commands ----------------

type commandsMethod struct{}

func (commandsMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodCommands, Ext: ".redis", PlainContentType: "text/plain; charset=utf-8"}
}

func (commandsMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	return backup.Availability{Available: true}
}

func (commandsMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	ks, err := keyspaceOf(ctx, env)
	if err != nil {
		return err
	}
	dbs, err := parseDBs(env.Databases)
	if err != nil {
		return err
	}
	env.Progress.Phase("running")
	_, sums, warns, err := WriteCommands(ctx, ks, w, exportOptions(env, dbs))
	if err != nil {
		return err
	}
	produce(out, "lemi-redis-commands/1", sums)
	out.Warnings = append(out.Warnings, warns...)
	return nil
}

func (commandsMethod) Restorers() []backup.Restorer { return []backup.Restorer{commandsRestorer{}} }

func (commandsMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	return verifyWith(ctx, env, src, res, true)
}

type commandsRestorer struct{}

func (commandsRestorer) ID() string { return MethodCommands }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (commandsRestorer) Name() (string, string) { return "执行命令文本", "Run the command text" }

// CanRename 按逻辑库号映射还原（改写 SELECT）。
func (commandsRestorer) CanRename() bool { return true }
func (commandsRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	return true, ""
}
func (commandsRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	return restoreWith(ctx, env, src, true)
}
