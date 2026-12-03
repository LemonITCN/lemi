package mongodb

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	mdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/mongodb"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// 备份（docs/drivers/mongodb.md §11）：mongodump（官方 Database Tools，--archive --gzip）与 lemi（自研 .lemimongo 包）。
// 两种都支持还原与还原校验（还原到校验连接上的临时库，逐集合比对文档数与内容哈希，结束时删除临时库）。

// ToolFamily 是 dumptools 里的工具族名。
const ToolFamily = "mongo"

// 备份方式 ID（与 Info.Methods 一致）。
const (
	MethodMongodump = "mongodump"
	MethodLemi      = "lemi"
)

func init() {
	backup.RegisterKit(&backup.Kit{
		Driver:           "mongodb",
		Methods:          []backup.Method{mongodumpMethod{}, lemiMethod{}},
		SelectDatabases:  true,
		Scope:            scope,
		Mapping:          mapping,
		Precheck:         precheck,
		VerifyConnection: true,
		MethodError:      "MongoDB 连接的备份方式只能是 mongodump 或 Lemi 自研导出器",
	})
}

// conn 取 env 的数据源（本驱动的 Conn）。
func conn(ctx context.Context, env *backup.Env) (*Conn, error) {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return nil, err
	}
	c, ok := ds.(*Conn)
	if !ok {
		return nil, errors.New("不是 MongoDB 连接")
	}
	return c, nil
}

// scope 计划没选库时备份全部用户库（不含 admin、config、local）。
func scope(ctx context.Context, env *backup.Env, selected []string) ([]string, error) {
	if len(selected) > 0 {
		return selected, nil
	}
	c, err := conn(ctx, env)
	if err != nil {
		return nil, err
	}
	list, err := c.databases(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取库清单失败：%w", err)
	}
	var out []string
	for _, d := range list {
		n, _ := d.Lookup("name").StringValueOK()
		if n != "" && !systemDBs[n] {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, errors.New("没有可备份的库")
	}
	return out, nil
}

// mapping 还原的库名映射：目标库名按 MongoDB 规则校验，不能两个库还原到同一个目标。
func mapping(dbs []string, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	seen := map[string]bool{}
	for _, db := range dbs {
		to := db
		if v, ok := in[db]; ok && strings.TrimSpace(v) != "" {
			to = strings.TrimSpace(v)
		}
		if err := mshell.ValidDBName(to); err != nil {
			return nil, apperr.Bad("目标库名「%s」不正确", to)
		}
		if systemDBs[to] {
			return nil, apperr.Bad("不能还原到系统库「%s」", to)
		}
		if seen[strings.ToLower(to)] {
			return nil, apperr.Bad("两个库不能还原到同一个目标库「%s」", to)
		}
		seen[strings.ToLower(to)] = true
		out[db] = to
	}
	return out, nil
}

// precheck 目标库已有集合时要输入库名确认（还原会先删除同名集合）。
func precheck(ctx context.Context, env *backup.RestoreEnv) ([]backup.PrecheckItem, error) {
	c, err := conn(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	var items []backup.PrecheckItem
	for _, db := range env.Run.DatabaseList() {
		to := env.Mapping[db]
		if to == "" {
			to = db
		}
		it := backup.PrecheckItem{Source: db, Target: to}
		names, err := c.db(to).ListCollectionNames(ctx, bson.D{})
		if err != nil {
			return nil, apperr.Wrap("precheck_failed", c.clean(err))
		}
		n := 0
		for _, x := range names {
			if !strings.HasPrefix(x, "system.") {
				n++
			}
		}
		it.Exists, it.Tables = n > 0, n
		if n > 0 {
			it.NeedConfirm, it.ConfirmText = true, to
		}
		items = append(items, it)
	}
	return items, nil
}

// ---------------- 校验（两种方式共用） ----------------

// verifyInto 还原到校验连接上的临时库（每个库一个 lemi_verify_<随机>_<序号>），逐集合比对文档数与内容哈希，结束时删除临时库。
func verifyInto(ctx context.Context, env *backup.VerifyEnv, res *backup.VerifyResult, restore func(ctx context.Context, c *Conn, m map[string]string) error) error {
	if env.Target != nil {
		res.Connection = env.Target.Name
	}
	c, err := conn(ctx, &env.Env)
	if err != nil {
		return err
	}
	if c.cfg.ReadOnly {
		return errors.New("校验连接设为只读，不能还原到临时库")
	}
	tag := "lemi_verify_" + strings.ToLower(ids.RandomToken(8))
	m := map[string]string{}
	for i, db := range env.Run.DatabaseList() {
		name := fmt.Sprintf("%s_%d", tag, i+1)
		m[db] = name
		res.TempDatabases = append(res.TempDatabases, name)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		res.TempDBDropped = true
		for _, name := range res.TempDatabases {
			if err := c.db(name).Drop(dctx); err != nil {
				res.TempDBDropped = false
				res.TempDropErrors = append(res.TempDropErrors, name+"："+c.clean(err).Error())
			}
		}
	}()
	if err := restore(ctx, c, m); err != nil {
		return fmt.Errorf("还原到临时库失败：%w", err)
	}
	env.Progress.Phase("comparing")
	for _, dbm := range env.Manifest.Databases {
		tmp, ok := m[dbm.Name]
		if !ok {
			continue
		}
		got := map[string]bool{}
		timeseries := map[string]bool{}
		list, err := c.listColls(ctx, tmp, bson.D{{Key: "type", Value: bson.D{{Key: "$in", Value: bson.A{"collection", "timeseries"}}}}})
		if err != nil {
			return err
		}
		for _, e := range list {
			if !strings.HasPrefix(e.name, "system.") {
				got[e.name] = true
				timeseries[e.name] = e.typ == "timeseries"
			}
		}
		for _, t := range dbm.Tables {
			if err := ctx.Err(); err != nil {
				return err
			}
			res.TablesChecked++
			env.Progress.Table(dbm.Name, t.Name)
			if !got[t.Name] {
				res.Mismatches = append(res.Mismatches, backup.Mismatch{Database: dbm.Name, Table: t.Name, ExpectedRows: t.Rows, Error: "还原后缺少这个集合"})
				continue
			}
			delete(got, t.Name)
			mm := backup.Mismatch{Database: dbm.Name, Table: t.Name, ExpectedRows: t.Rows, ExpectedHash: t.Hash}
			n, h, err := mdump.Digest(ctx, c.db(tmp).Collection(t.Name))
			if err != nil {
				mm.Error = c.clean(err).Error()
				res.Mismatches = append(res.Mismatches, mm)
				continue
			}
			mm.GotRows, mm.GotHash = n, h
			res.RowsChecked += n
			if t.Hash != "" {
				res.HashChecked = true
			}
			if n != t.Rows || (t.Hash != "" && h != t.Hash) {
				res.Mismatches = append(res.Mismatches, mm)
			}
		}
		for n := range got {
			if timeseries[n] {
				continue // mongodump 备份的清单里不含时序集合（归档里是内部的桶格式）
			}
			res.Mismatches = append(res.Mismatches, backup.Mismatch{Database: dbm.Name, Table: n, Error: "还原后多出了清单里没有的集合"})
		}
	}
	return nil
}

// ---------------- lemi（自研 .lemimongo 包） ----------------

type lemiMethod struct{}

func (lemiMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodLemi, Ext: ".lemimongo", PlainContentType: "application/x-tar"}
}

// Available 总是可用，并且是默认方式（不依赖外部工具，带内容哈希）。
func (lemiMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	return backup.Availability{Available: true, Default: true}
}

func (lemiMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	c, err := conn(ctx, env)
	if err != nil {
		return err
	}
	env.Progress.Phase("running")
	man, err := mdump.Export(ctx, c.client, w, mdump.ExportOptions{Databases: env.Databases, Tool: "lemi-mongo/1", ServerVersion: env.Server.Version,
		ReadPref: c.readPref, Progress: func(db, coll string) { env.Progress.Table(db, coll) }, AddDocs: env.Progress.AddRows})
	if err != nil {
		return c.clean(err)
	}
	out.Tool, out.HashAlgorithm = "lemi-mongo/1", mdump.HashAlgorithm
	out.Databases = manifestOf(man, &out.Warnings)
	return nil
}

// manifestOf 包清单 → 备份清单（视图只计数；时序集合不参与内容哈希）。
func manifestOf(man *mdump.Manifest, warns *[]string) []sqldump.DBManifest {
	var out []sqldump.DBManifest
	for _, d := range man.Databases {
		dm := sqldump.DBManifest{Name: d.Name}
		for _, c := range d.Collections {
			switch c.Type {
			case "view":
				dm.Views++
				continue
			case "timeseries":
				*warns = append(*warns, fmt.Sprintf("时序集合 %s.%s 只比对文档数", d.Name, c.Name))
			}
			dm.Tables = append(dm.Tables, sqldump.TableManifest{Name: c.Name, Rows: c.Docs, Hash: c.Hash})
		}
		out = append(out, dm)
	}
	return out
}

type lemiRestorer struct{}

func (lemiRestorer) ID() string { return MethodLemi }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (lemiRestorer) Name() (string, string) { return "Lemi 自研导入器", "Lemi importer" }

// CanRename 按映射改库名。
func (lemiRestorer) CanRename() bool { return true }
func (lemiRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	return true, ""
}

func (lemiRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	c, err := conn(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	if c.cfg.ReadOnly {
		return nil, driver.ErrReadOnly
	}
	env.Progress.Phase("running")
	res, err := mdump.Import(ctx, c.client, src, mdump.ImportOptions{Mapping: env.Mapping, Only: env.Run.DatabaseList(), Drop: true,
		Progress: func(db, coll string) { env.Progress.Table(db, coll) }, AddDocs: env.Progress.AddRows})
	if err != nil {
		return nil, c.clean(err)
	}
	return map[string]any{"tool": "lemi-mongo/1", "databases": res.Databases, "collections": res.Collections, "views": res.Views,
		"documents": res.Documents, "indexes": res.Indexes, "warnings": res.Warnings}, nil
}

func (lemiMethod) Restorers() []backup.Restorer { return []backup.Restorer{lemiRestorer{}} }

func (lemiMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	res.Method = "lemi-mongo/1"
	return verifyInto(ctx, env, res, func(ctx context.Context, c *Conn, m map[string]string) error {
		_, err := mdump.Import(ctx, c.client, src, mdump.ImportOptions{Mapping: m, Only: env.Run.DatabaseList(), Drop: true,
			AddDocs: env.Progress.AddRows})
		return c.clean(err)
	})
}

// ---------------- mongodump（官方 Database Tools） ----------------

type mongodumpMethod struct{}

func (mongodumpMethod) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: MethodMongodump, Ext: ".archive", PlainContentType: "application/gzip"}
}

// Available 本平台的工具清单里没有 Database Tools、或是 Azure Cosmos DB 时不可用。
func (mongodumpMethod) Available(ctx context.Context, env *backup.Env) backup.Availability {
	a := backup.Availability{Available: true}
	t := env.Tools()
	if t == nil {
		return backup.Availability{Reason: "mongodump 不可用"}
	}
	if ok, why := t.AvailableFamily(ToolFamily); !ok {
		return backup.Availability{Reason: why}
	}
	if env.Server.Product == "Azure Cosmos DB" {
		return backup.Availability{Reason: "Azure Cosmos DB 不支持 mongodump，请用 Lemi 自研导出器"}
	}
	a.Warnings = append(a.Warnings, "mongodump 不带 --oplog，导出期间被修改的文档可能处于修改前或修改后")
	if params, err := env.Params(); err == nil {
		if m, _ := params["tls_mode"].(string); m == "verify-full" || (m == "" && strings.HasPrefix(fmt.Sprint(params["uri"]), "mongodb+srv")) {
			a.Warnings = append(a.Warnings, "经本机转发连接时证书只校验 CA，不校验主机名")
		}
	}
	return a
}

// CheckPlan 保存计划时：本平台根本没有 Database Tools 就不让选。
func (mongodumpMethod) CheckPlan(env *backup.Env) error {
	if t := env.Tools(); t != nil {
		if ok, why := t.AvailableFamily(ToolFamily); !ok {
			return apperr.Bad("%s", why)
		}
	}
	return nil
}

// toolRun 是一次 mongodump / mongorestore 的准备：临时目录里的配置文件（口令）、证书文件、本机转发。
type toolRun struct {
	dir     string
	config  string
	args    []string
	secrets []string
	closeFw func()
}

func (t *toolRun) close() {
	if t.closeFw != nil {
		t.closeFw()
	}
	if t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
}

// userinfoEscape 用于连接串账号部分的百分号转义（只留下不需要转义的字符）。
func userinfoEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// prepareTool 为官方工具准备连接：经本机转发连到当前主节点（读偏好为 secondary 类时连一个从节点），
// 口令只写进 0600 的临时配置文件，证书写成临时文件。
func prepareTool(ctx context.Context, env *backup.Env) (*toolRun, error) {
	c, err := conn(ctx, env)
	if err != nil {
		return nil, err
	}
	params, err := env.Params()
	if err != nil {
		return nil, err
	}
	// 用与驱动相同的规则算出账号与 TLS 设置（不连网）
	opts, _, err := buildOptions(&driver.ConnConfig{Params: params, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		return nil, err
	}
	host, port, err := c.toolTarget(ctx)
	if err != nil {
		return nil, err
	}
	addr, closeFw, err := env.Forward(ctx, host, port)
	if err != nil {
		return nil, err
	}
	t := &toolRun{closeFw: closeFw}
	root := env.TmpDir("mongo")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.close()
		return nil, err
	}
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		t.close()
		return nil, err
	}
	t.dir = dir
	q := url.Values{}
	q.Set("directConnection", "true")
	var userinfo string
	if a := opts.Auth; a != nil {
		if a.Username != "" {
			userinfo = userinfoEscape(a.Username)
			if a.Password != "" {
				userinfo += ":" + userinfoEscape(a.Password)
				t.secrets = append(t.secrets, a.Password)
			}
			userinfo += "@"
		}
		if a.AuthSource != "" {
			q.Set("authSource", a.AuthSource)
		}
		if a.AuthMechanism != "" {
			q.Set("authMechanism", a.AuthMechanism)
		}
	}
	uri := "mongodb://" + userinfo + addr + "/?" + q.Encode()
	cfgPath := filepath.Join(dir, "mongo-tools.yaml")
	if err := os.WriteFile(cfgPath, []byte("uri: '"+strings.ReplaceAll(uri, "'", "''")+"'\n"), 0o600); err != nil {
		t.close()
		return nil, err
	}
	t.config = cfgPath
	t.args = []string{"--config=" + cfgPath}
	if tc := opts.TLSConfig; tc != nil {
		t.args = append(t.args, "--tls")
		mode, _ := params["tls_mode"].(string)
		if tc.InsecureSkipVerify && mode == "required" {
			t.args = append(t.args, "--tlsInsecure")
		} else {
			// 经本机转发：主机名对不上 127.0.0.1，只校验 CA
			t.args = append(t.args, "--tlsAllowInvalidHostnames")
		}
		if ca, _ := params["tls_ca"].(string); strings.TrimSpace(ca) != "" {
			p := filepath.Join(dir, "ca.pem")
			if err := os.WriteFile(p, []byte(ca), 0o600); err != nil {
				t.close()
				return nil, err
			}
			t.args = append(t.args, "--tlsCAFile="+p)
		}
		cert, _ := params["tls_cert"].(string)
		key, _ := params["tls_key"].(string)
		if strings.TrimSpace(cert) != "" {
			p := filepath.Join(dir, "client.pem")
			if err := os.WriteFile(p, []byte(strings.TrimSpace(cert)+"\n"+strings.TrimSpace(key)+"\n"), 0o600); err != nil {
				t.close()
				return nil, err
			}
			t.args = append(t.args, "--tlsCertificateKeyFile="+p)
		}
	}
	return t, nil
}

// toolTarget 官方工具要连的节点：当前主节点（读偏好为 secondary 类时选一个从节点），单机或 mongos 为配置里的主机。
func (c *Conn) toolTarget(ctx context.Context) (string, int, error) {
	raw, err := c.runCmd(ctx, "admin", bson.D{{Key: "hello", Value: 1}})
	pick := ""
	if err == nil {
		primary, _ := raw.Lookup("primary").StringValueOK()
		me, _ := raw.Lookup("me").StringValueOK()
		pick = primary
		if mode := c.readPref.Mode().String(); strings.HasPrefix(mode, "secondary") {
			if hosts, err := raw.LookupErr("hosts"); err == nil {
				vals, _ := bson.Raw(hosts.Value).Values()
				for _, v := range vals {
					if h, ok := v.StringValueOK(); ok && h != primary {
						pick = h
						break
					}
				}
			}
		}
		if pick == "" {
			pick = me
		}
	}
	if pick == "" {
		if c.srv || len(c.hosts) == 0 {
			return "", 0, errors.New("无法确定要连接的节点")
		}
		pick = c.hosts[0]
	}
	h, p, err := splitHostPort(pick, 27017)
	if err != nil {
		return "", 0, err
	}
	return h, p, nil
}

// cleanToolEnv 去掉可能影响工具行为的环境变量。
func cleanToolEnv() []string {
	var out []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(strings.ToUpper(k), "MONGO") {
			continue
		}
		out = append(out, e)
	}
	return out
}

// stderrTail 收集工具的错误输出（最多 64 KB，口令打码）。
type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

func (s *stderrTail) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, p...)
	if len(s.buf) > 64<<10 {
		s.buf = s.buf[len(s.buf)-(64<<10):]
	}
	return len(p), nil
}

func (s *stderrTail) text(secrets []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	msg := string(s.buf)
	for _, x := range secrets {
		if x != "" {
			msg = strings.ReplaceAll(msg, x, "***")
		}
	}
	var lines []string
	for _, l := range strings.Split(msg, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	return strings.Join(lines, "；")
}

// resolveTools 取 Database Tools（没装时下载）。
func resolveTools(ctx context.Context, env *backup.Env) (string, string, string, error) {
	t := env.Tools()
	if t == nil {
		return "", "", "", errors.New("mongodump 不可用")
	}
	env.Progress.Phase("preparing_tool")
	ft, warns, err := t.ResolveFamily(ctx, ToolFamily, env.Server.Product, env.Server.Version, true, func(done, total int64) {
		env.Progress.Phase("downloading_tool")
	})
	for _, w := range warns {
		env.Warn(w)
	}
	if err != nil {
		return "", "", "", err
	}
	return ft.Program("mongodump"), ft.Program("mongorestore"), ft.Version, nil
}

func (mongodumpMethod) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	dumpBin, _, version, err := resolveTools(ctx, env)
	if err != nil {
		return err
	}
	tr, err := prepareTool(ctx, env)
	if err != nil {
		return err
	}
	defer tr.close()
	args := append([]string{}, tr.args...)
	args = append(args, "--archive", "--gzip", "--readPreference=primaryPreferred")
	for _, db := range env.Databases {
		if err := mshell.ValidDBName(db); err != nil {
			return err
		}
	}
	// mongodump 一次只能导出一个库（--db）或全部库：选了多个库时导出全部，还原时只还原选中的库
	if len(env.Databases) == 1 {
		args = append(args, "--db="+env.Databases[0])
	} else {
		env.Warn("mongodump 一次只能导出一个库或全部库：这份备份包含服务器上的全部库（不含 local），还原时只还原选中的库")
	}
	env.Progress.Phase("running")
	cmd := exec.CommandContext(ctx, dumpBin, args...)
	cmd.Env = cleanToolEnv()
	cmd.Dir = tr.dir
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	// 一边写出归档，一边在后台解析（gzip → 归档格式），算出每个集合的文档数与内容哈希
	pr, pw := io.Pipe()
	type scanResult struct {
		sum *mdump.ArchiveSummary
		err error
	}
	done := make(chan scanResult, 1)
	go func() {
		zr, err := gzip.NewReader(pr)
		if err != nil {
			_, _ = io.Copy(io.Discard, pr)
			done <- scanResult{err: err}
			return
		}
		sum, err := mdump.ScanArchive(zr, mdump.ArchiveHandler{Doc: func(ns *mdump.ArchiveNS, doc bson.Raw) error {
			env.Progress.AddRows(1)
			return nil
		}})
		_, _ = io.Copy(io.Discard, pr)
		done <- scanResult{sum: sum, err: err}
	}()
	cmd.Stdout = io.MultiWriter(w, pw)
	runErr := cmd.Run()
	_ = pw.Close()
	scan := <-done
	if runErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return toolErr("mongodump", stderr.text(tr.secrets), runErr)
	}
	out.Tool = "mongodump " + version
	if scan.err != nil {
		env.Warn("解析 mongodump 归档失败，这份备份没有文档数与内容哈希：" + scan.err.Error())
		for _, db := range env.Databases {
			out.Databases = append(out.Databases, sqldump.DBManifest{Name: db})
		}
		return nil
	}
	out.HashAlgorithm = mdump.HashAlgorithm
	byDB := map[string]*sqldump.DBManifest{}
	for _, db := range env.Databases {
		byDB[db] = &sqldump.DBManifest{Name: db}
	}
	for _, ns := range scan.sum.Namespaces {
		dm := byDB[ns.DB]
		if dm == nil || strings.HasPrefix(ns.Coll, "system.") {
			continue
		}
		switch ns.Type {
		case "view":
			dm.Views++
			continue
		case "timeseries":
			env.Warn(fmt.Sprintf("时序集合 %s.%s 不参与还原校验", ns.DB, ns.Coll))
			continue
		}
		dm.Tables = append(dm.Tables, sqldump.TableManifest{Name: ns.Coll, Rows: ns.Docs, Hash: ns.Hash})
	}
	for _, db := range env.Databases {
		dm := byDB[db]
		sort.Slice(dm.Tables, func(i, j int) bool { return dm.Tables[i].Name < dm.Tables[j].Name })
		out.Databases = append(out.Databases, *dm)
	}
	return nil
}

// toolErr 官方工具运行失败的错误（Linux 缺少 Kerberos 库时给出安装提示）。
func toolErr(name, stderr string, err error) error {
	msg := fmt.Sprintf("%s 运行失败：%s", name, firstNonEmpty(stderr, err.Error()))
	if strings.Contains(stderr, "libgssapi_krb5") || strings.Contains(stderr, "libkrb5") {
		msg += "。缺少系统的 Kerberos 库：Debian / Ubuntu 执行 apt install libgssapi-krb5-2，RHEL / Rocky / Alma 执行 dnf install krb5-libs；也可以改用 Lemi 自研导出器备份"
	}
	return errors.New(msg)
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// runRestore 用 mongorestore 还原归档（--drop：先删同名集合）。m 为库名映射（源 → 目标）。
func runRestore(ctx context.Context, env *backup.Env, src io.Reader, dbs []string, m map[string]string) (string, error) {
	_, restoreBin, version, err := resolveTools(ctx, env)
	if err != nil {
		return "", err
	}
	tr, err := prepareTool(ctx, env)
	if err != nil {
		return "", err
	}
	defer tr.close()
	args := append([]string{}, tr.args...)
	args = append(args, "--archive", "--gzip", "--drop", "--stopOnError", "--bypassDocumentValidation")
	for _, db := range dbs {
		if err := mshell.ValidDBName(db); err != nil {
			return "", err
		}
		args = append(args, "--nsInclude="+db+".*")
		if to := m[db]; to != "" && to != db {
			if err := mshell.ValidDBName(to); err != nil {
				return "", err
			}
			args = append(args, "--nsFrom="+db+".*", "--nsTo="+to+".*")
		}
	}
	env.Progress.Phase("running")
	cmd := exec.CommandContext(ctx, restoreBin, args...)
	cmd.Env = cleanToolEnv()
	cmd.Dir = tr.dir
	cmd.Stdin = src
	cmd.Stdout = io.Discard
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", toolErr("mongorestore", stderr.text(tr.secrets), err)
	}
	return "mongorestore " + version, nil
}

type mongorestoreRestorer struct{}

func (mongorestoreRestorer) ID() string { return "mongorestore" }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (mongorestoreRestorer) Name() (string, string) { return "mongorestore", "mongorestore" }

// CanRename 用 --nsFrom / --nsTo 改库名。
func (mongorestoreRestorer) CanRename() bool { return true }

func (mongorestoreRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	t := env.Tools()
	if t == nil {
		return false, "mongorestore 不可用"
	}
	if ok, why := t.AvailableFamily(ToolFamily); !ok {
		return false, why
	}
	return true, ""
}

func (mongorestoreRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	c, err := conn(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	if c.cfg.ReadOnly {
		return nil, driver.ErrReadOnly
	}
	tool, err := runRestore(ctx, &env.Env, src, env.Run.DatabaseList(), env.Mapping)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tool": tool}, nil
}

// archiveRestorer 用 Lemi 自己的实现还原 mongodump 归档（本平台没有 mongorestore 时）。
type archiveRestorer struct{}

func (archiveRestorer) ID() string { return MethodLemi }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (archiveRestorer) Name() (string, string) { return "Lemi 自研导入器", "Lemi importer" }

// CanRename 按映射改库名。
func (archiveRestorer) CanRename() bool { return true }
func (archiveRestorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	return true, ""
}

func (archiveRestorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	c, err := conn(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	if c.cfg.ReadOnly {
		return nil, driver.ErrReadOnly
	}
	zr, err := gzip.NewReader(src)
	if err != nil {
		return nil, fmt.Errorf("归档不是 gzip 格式：%w", err)
	}
	env.Progress.Phase("running")
	res, err := mdump.RestoreArchive(ctx, c.client, zr, mdump.ImportOptions{Mapping: env.Mapping, Only: env.Run.DatabaseList(), Drop: true,
		Progress: func(db, coll string) { env.Progress.Table(db, coll) }, AddDocs: env.Progress.AddRows})
	if err != nil {
		return nil, c.clean(err)
	}
	return map[string]any{"tool": "lemi-mongo-archive/1", "databases": res.Databases, "collections": res.Collections, "views": res.Views,
		"documents": res.Documents, "indexes": res.Indexes, "warnings": res.Warnings}, nil
}

func (mongodumpMethod) Restorers() []backup.Restorer {
	return []backup.Restorer{mongorestoreRestorer{}, archiveRestorer{}}
}

// Verify mongorestore 可用时用它还原到临时库，否则用 Lemi 自己的归档还原。
func (mongodumpMethod) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	useTool, _ := mongorestoreRestorer{}.Available(ctx, &env.Env)
	return verifyInto(ctx, env, res, func(ctx context.Context, c *Conn, m map[string]string) error {
		if useTool {
			tool, err := runRestore(ctx, &env.Env, src, env.Run.DatabaseList(), m)
			res.Method = tool
			return err
		}
		res.Method = "lemi-mongo-archive/1"
		zr, err := gzip.NewReader(src)
		if err != nil {
			return err
		}
		_, err = mdump.RestoreArchive(ctx, c.client, zr, mdump.ImportOptions{Mapping: m, Only: env.Run.DatabaseList(), Drop: true, AddDocs: env.Progress.AddRows})
		return c.clean(err)
	})
}

var (
	_ backup.PlanChecker = mongodumpMethod{}
	_                    = mongo.ErrNoDocuments
)
