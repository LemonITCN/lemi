package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/drivertest/memdoc"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
)

// 用一份只在测试里注册的 Kit（内存文档驱动的 NDJSON 自研导出）证明备份引擎只按注册表分派：
// 计划校验、执行、文件名扩展名、清单、下载为原始格式、还原预检与还原、还原校验都不认识具体驱动。

type docMethod struct{}

func (docMethod) Info() MethodInfo {
	return MethodInfo{ID: "lemi", Ext: ".ndjson", PlainContentType: "application/x-ndjson"}
}
func (docMethod) Available(ctx context.Context, env *Env) Availability {
	return Availability{Available: true, Default: true}
}

type docLine struct {
	DB   string         `json:"db"`
	Coll string         `json:"coll"`
	Doc  map[string]any `json:"doc"`
}

// collections 用对象树列出库里的集合。
func collections(ctx context.Context, env *Env, db string) ([]string, error) {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return nil, err
	}
	res, err := ds.(driver.Navigator).Navigate(ctx, driver.NavRequest{Path: []string{db}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range res.Nodes {
		out = append(out, n.Name)
	}
	return out, nil
}

func (docMethod) Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return err
	}
	b := ds.(driver.DataBrowser)
	enc := json.NewEncoder(w)
	out.Tool, out.HashAlgorithm = "memdoc-ndjson/1", "sha256-ndjson"
	for _, db := range env.Databases {
		colls, err := collections(ctx, env, db)
		if err != nil {
			return err
		}
		dm := sqldump.DBManifest{Name: db}
		for _, coll := range colls {
			env.Progress.Table(db, coll)
			page, err := b.BrowseData(ctx, driver.DataRequest{Database: db, Table: coll, OrderBy: `{"_id": 1}`, Limit: 100000})
			if err != nil {
				return err
			}
			h := sha256.New()
			for _, row := range page.Result.Rows {
				doc := map[string]any{}
				for i, col := range page.Result.Columns {
					if v, ok := driver.PlainJSON(row[i]); ok {
						doc[col.Name] = v
					}
				}
				line := docLine{DB: db, Coll: coll, Doc: doc}
				if err := enc.Encode(line); err != nil {
					return err
				}
				lb, _ := json.Marshal(doc)
				h.Write(lb)
			}
			env.Progress.AddRows(int64(len(page.Result.Rows)))
			dm.Tables = append(dm.Tables, sqldump.TableManifest{Name: coll, Rows: int64(len(page.Result.Rows)), Hash: hex.EncodeToString(h.Sum(nil))})
		}
		out.Databases = append(out.Databases, dm)
	}
	return nil
}

type docRestorer struct{}

func (docRestorer) ID() string                                             { return "lemi" }
func (docRestorer) Available(ctx context.Context, env *Env) (bool, string) { return true, "" }
func (docRestorer) Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error) {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return nil, err
	}
	ed := ds.(driver.DataEditor)
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	n := 0
	for sc.Scan() {
		var l docLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, err
		}
		values := map[string]any{}
		for k, v := range l.Doc {
			if s, ok := v.(string); ok {
				values[k] = s
			} else {
				values[k] = map[string]any{"$json": v}
			}
		}
		res, err := ed.ApplyData(ctx, driver.DataApply{Database: l.DB, Table: l.Coll, Changes: []driver.DataChange{{Op: "insert", Values: values}}})
		if err != nil {
			return nil, err
		}
		if res.FailedAt >= 0 {
			return nil, errors.New(res.Error)
		}
		n++
	}
	return map[string]any{"documents": n}, sc.Err()
}

func (docMethod) Restorers() []Restorer { return []Restorer{docRestorer{}} }

// Verify 不需要校验连接：按清单逐集合比对源连接上的文档数（测试里足够说明分派正确）。
func (docMethod) Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error {
	counts := map[string]int64{}
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var l docLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return err
		}
		counts[l.DB+"."+l.Coll]++
	}
	res.Method = "memdoc-ndjson"
	for _, d := range env.Manifest.Databases {
		for _, tb := range d.Tables {
			res.TablesChecked++
			got := counts[d.Name+"."+tb.Name]
			res.RowsChecked += got
			if got != tb.Rows {
				res.Mismatches = append(res.Mismatches, Mismatch{Database: d.Name, Table: tb.Name, ExpectedRows: tb.Rows, GotRows: got})
			}
		}
	}
	return nil
}

func init() {
	RegisterKit(&Kit{
		Driver:  "memdoc",
		Methods: []Method{docMethod{}},
		Scope: func(ctx context.Context, env *Env, selected []string) ([]string, error) {
			if len(selected) > 0 {
				return selected, nil
			}
			ds, err := env.DataSource(ctx)
			if err != nil {
				return nil, err
			}
			res, err := ds.(driver.Navigator).Navigate(ctx, driver.NavRequest{})
			if err != nil {
				return nil, err
			}
			var out []string
			for _, n := range res.Nodes {
				out = append(out, n.Name)
			}
			return out, nil
		},
		SelectDatabases: true,
		Precheck: func(ctx context.Context, env *RestoreEnv) ([]PrecheckItem, error) {
			var items []PrecheckItem
			for _, db := range env.Run.DatabaseList() {
				colls, _ := collections(ctx, &env.Env, db)
				items = append(items, PrecheckItem{Source: db, Target: db, Exists: len(colls) > 0, Tables: len(colls), NeedConfirm: len(colls) > 0, ConfirmText: db})
			}
			return items, nil
		},
	})
}

func TestKitRegistryDocuments(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	name := fmt.Sprintf("bk-%d", time.Now().UnixNano())
	st := memdoc.Get(name)
	st.Seed("main", "app", "users", map[string]any{"name": "alice", "age": 30.0}, map[string]any{"name": "bob", "tags": []any{"x"}})
	st.Seed("main", "app", "orders", map[string]any{"item": "book"})
	src, err := f.cs.Create(ctx, f.ws, f.owner.ID, &conns.Input{Name: "文档库", Driver: "memdoc", Params: map[string]any{"store": name}})
	if err != nil {
		t.Fatal(err)
	}
	tg := f.localTarget(t, "nas")

	// 计划：方式必须是这个驱动注册的
	if _, err := f.s.CreatePlan(ctx, f.ws, f.owner.ID, &PlanInput{ConnectionID: src.ID, Name: "x", Method: MethodMysqldump, Targets: []string{tg.ID}}); err == nil ||
		!strings.Contains(err.Error(), "lemi") {
		t.Fatalf("不属于驱动的方式应被拒绝：%v", err)
	}
	views := f.s.availability(ctx, mustKit(t, "memdoc"), src)
	if len(views) != 1 || !views[0].Default || views[0].ID != "lemi" {
		t.Fatalf("可用方式不对：%+v", views)
	}
	p := f.plan(t, src, "lemi", true, tg)
	r := f.runBackup(t, p)
	if r.Status != StatusSuccess {
		t.Fatalf("备份失败：%s", r.Error)
	}
	if !strings.HasSuffix(r.FileName, ".ndjson.zst.lemienc") || r.Tool != "memdoc-ndjson/1" || !strings.Contains(r.Databases, "app") {
		t.Fatalf("运行记录不对：%s %s %s", r.FileName, r.Tool, r.Databases)
	}
	var man BackupManifest
	json.Unmarshal([]byte(r.Manifest), &man)
	if man.Driver != "memdoc" || len(man.Databases) != 1 || len(man.Databases[0].Tables) != 2 || man.HashAlgorithm != "sha256-ndjson" {
		t.Fatalf("清单不对：%+v", man)
	}

	// 下载为原始格式：方式声明的 Content-Type 与扩展名
	job, err := f.s.DownloadJob(ctx, r, f.owner.ID, "sql", "")
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	if err := job.Write(ctx, &sb); err != nil {
		t.Fatal(err)
	}
	if job.ContentType != "application/x-ndjson" || !strings.HasSuffix(job.Filename, ".ndjson") || strings.Count(sb.String(), "\n") != 3 {
		t.Fatalf("下载为原始格式不对：%s %s %q", job.ContentType, job.Filename, sb.String())
	}

	// 还原校验（不需要校验连接）
	task, err := f.s.StartVerify(ctx, r, f.owner.ID)
	if err != nil || task == "" {
		t.Fatal(err)
	}
	f.wait(t)
	r, _ = f.s.GetRun(ctx, r.ID)
	if r.VerifyStatus != "ok" {
		t.Fatalf("校验失败：%s", r.VerifyDetail)
	}

	// 还原到另一个空的文档库连接：预检、还原方式、结果
	dstName := name + "-dst"
	dst, err := f.cs.Create(ctx, f.ws, f.owner.ID, &conns.Input{Name: "目标", Driver: "memdoc", Params: map[string]any{"store": dstName}})
	if err != nil {
		t.Fatal(err)
	}
	items, _, err := f.s.Precheck(ctx, r, dst, nil)
	if err != nil || len(items) != 1 || items[0].NeedConfirm {
		t.Fatalf("空目标的预检不对：%+v %v", items, err)
	}
	if _, err := f.s.StartRestore(ctx, r, dst, &RestoreInput{ConnectionID: dst.ID, Method: RestoreMySQLClient}, f.owner.ID); err == nil {
		t.Fatal("这种备份不能用 mysql 客户端还原")
	}
	rec, err := f.s.StartRestore(ctx, r, dst, &RestoreInput{ConnectionID: dst.ID}, f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t)
	rec, _ = f.s.GetRestore(ctx, rec.ID)
	if rec.Status != StatusSuccess || rec.Method != "lemi" {
		t.Fatalf("还原失败：%s %s", rec.Status, rec.Error)
	}
	dstStore := memdoc.Get(dstName)
	if dstStore.Count("main", "app", "users") != 2 || dstStore.Count("main", "app", "orders") != 1 {
		t.Fatal("还原后文档数不对")
	}
	// 目标非空：要确认
	items, _, _ = f.s.Precheck(ctx, r, dst, nil)
	if !items[0].NeedConfirm || items[0].ConfirmText != "app" {
		t.Fatalf("非空目标应要求确认：%+v", items)
	}
	// 其他驱动的校验连接设置：只接受需要校验连接的驱动
	if err := f.s.SetWSSettings(ctx, f.ws, WSSettings{VerifyConnections: map[string]string{"memdoc": src.ID}}); err == nil {
		t.Fatal("不需要校验连接的驱动不能设置校验连接")
	}
}

func mustKit(t *testing.T, id string) *Kit {
	t.Helper()
	k, ok := KitFor(id)
	if !ok {
		t.Fatalf("没有注册 %s", id)
	}
	return k
}

func TestBuiltinKits(t *testing.T) {
	for _, id := range []string{"mysql", "sqlite"} {
		k := mustKit(t, id)
		d, ok := driver.Get(id)
		if !ok {
			t.Fatalf("没有驱动 %s", id)
		}
		if got, want := strings.Join(k.MethodIDs(), ","), strings.Join(driver.Describe(d).Methods, ","); got != want {
			t.Fatalf("%s 的 Info.Methods（%s）应与注册表（%s）一致", id, want, got)
		}
	}
	if methodExt("sqlite", MethodSQLiteFile) != ".db" || methodExt("mysql", MethodMysqldump) != ".sql" || methodExt("nope", "x") != ".sql" {
		t.Fatal("扩展名不对")
	}
}
