package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/drivertest/memdoc"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
)

// withVerifyKit 让测试驱动的备份需要校验连接（测试结束恢复）。
func withVerifyKit(t *testing.T, driverID string) {
	t.Helper()
	orig := mustKit(t, driverID)
	k := *orig
	k.VerifyConnection = true
	RegisterKit(&k)
	t.Cleanup(func() { RegisterKit(orig) })
}

func (f *fixture) conn(t *testing.T, name, drv string, params map[string]any, readOnly bool) string {
	t.Helper()
	c, err := f.cs.Create(context.Background(), f.ws, f.owner.ID, &conns.Input{Name: name, Driver: drv, Params: params, ReadOnly: readOnly})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// 空间备份设置是部分更新：没给的字段保持原值，verify_connections 按驱动逐项合并，显式 null 或空串才清除。
func TestWSSettingsPartialUpdate(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	withVerifyKit(t, "memdoc")
	login := newAPI(t, f)
	owner, viewer := login(f.owner), login(f.viewer)
	mp := map[string]any{"host": "127.0.0.1", "port": 1, "user": "u", "password": "p"}
	my1, my2 := f.conn(t, "my1", "mysql", mp, false), f.conn(t, "my2", "mysql", mp, false)
	myRO := f.conn(t, "my-ro", "mysql", mp, true)
	doc1 := f.conn(t, "doc1", "memdoc", map[string]any{"store": fmt.Sprintf("vs1-%d", time.Now().UnixNano())}, false)
	doc2 := f.conn(t, "doc2", "memdoc", map[string]any{"store": fmt.Sprintf("vs2-%d", time.Now().UnixNano())}, false)
	path := "/workspaces/" + f.ws + "/backups/settings"

	check := func(step string, out map[string]any, mysql string, others map[string]string) {
		t.Helper()
		vc, _ := out["verify_connections"].(map[string]any)
		id, _ := out["verify_connection_id"].(string)
		ok := id == mysql && len(vc) == len(others)
		for k, v := range others {
			ok = ok && vc[k] == v
		}
		if !ok {
			t.Fatalf("%s：应为 mysql=%q 其他=%v，实际 %v", step, mysql, others, out)
		}
	}
	put := func(step string, body any, mysql string, others map[string]string) {
		t.Helper()
		code, out := owner.do("PUT", path, body)
		if code != 200 {
			t.Fatalf("%s：%d %v", step, code, out)
		}
		check(step, out, mysql, others)
		_, got := owner.do("GET", path, nil)
		check(step+"（重新读取）", got, mysql, others)
	}
	doc := func(id string) map[string]string { return map[string]string{"memdoc": id} }

	put("设 MySQL", map[string]any{"verify_connection_id": my1}, my1, nil)
	put("只改其他驱动不动 MySQL", map[string]any{"verify_connections": map[string]any{"memdoc": doc1}}, my1, doc(doc1))
	put("空请求不改", map[string]any{}, my1, doc(doc1))
	put("verify_connections 为 null 不改", map[string]any{"verify_connections": nil}, my1, doc(doc1))
	put("只改 MySQL 不动其他驱动", map[string]any{"verify_connection_id": my2}, my2, doc(doc1))
	put("verify_connections.mysql 等同 verify_connection_id", map[string]any{"verify_connections": map[string]any{"mysql": my1, "memdoc": doc2}}, my1, doc(doc2))
	put("null 清除该驱动", map[string]any{"verify_connections": map[string]any{"memdoc": nil}}, my1, nil)
	put("重新设", map[string]any{"verify_connections": map[string]any{"memdoc": doc1}}, my1, doc(doc1))
	put("空串清除该驱动", map[string]any{"verify_connections": map[string]any{"memdoc": ""}}, my1, nil)
	put("再设", map[string]any{"verify_connections": map[string]any{"memdoc": doc1}}, my1, doc(doc1))
	put("null 清除 MySQL", map[string]any{"verify_connection_id": nil}, "", doc(doc1))
	put("再设 MySQL", map[string]any{"verify_connection_id": my1}, my1, doc(doc1))
	put("空串清除 MySQL", map[string]any{"verify_connection_id": ""}, "", doc(doc1))
	put("清除没设过的驱动不报错", map[string]any{"verify_connections": map[string]any{"sqlite": nil}}, "", doc(doc1))

	for i, bad := range []map[string]any{
		{"verify_connection_id": doc1},                                                     // 不是 MySQL 连接
		{"verify_connection_id": myRO},                                                     // 只读
		{"verify_connection_id": "nope"},                                                   // 不存在
		{"verify_connections": map[string]any{"memdoc": my1}},                              // 类型不对
		{"verify_connections": map[string]any{"sqlite": doc1}},                             // SQLite 不需要校验连接
		{"verify_connection_id": my2, "verify_connections": map[string]any{"mysql": my1}},  // 两处不一致
		{"verify_connection_id": my1, "verify_connections": map[string]any{"memdoc": my1}}, // 一项不合法：整个请求不生效
		{"verify_connection_id": 123},
		{"verify_connections": map[string]any{"memdoc": 1}},
		{"verify_connections": []any{"x"}},
	} {
		if code, out := owner.do("PUT", path, bad); code != 400 {
			t.Errorf("第 %d 个错误请求应 400：%d %v", i, code, out)
		}
	}
	_, got := owner.do("GET", path, nil)
	check("错误请求不改任何项", got, "", doc(doc1))

	// 没改动的项不重新校验：校验连接后来改成只读，仍能只改别的项、或整份写回
	if _, err := f.st.Exec(ctx, `UPDATE connections SET read_only = 1 WHERE id = ?`, doc1); err != nil {
		t.Fatal(err)
	}
	put("整份写回", map[string]any{"verify_connection_id": my1, "verify_connections": map[string]any{"memdoc": doc1}}, my1, doc(doc1))
	if code, _ := owner.do("PUT", path, map[string]any{"verify_connections": map[string]any{"memdoc": doc1 + " "}}); code != 200 {
		t.Fatal("前后空白不算改动")
	}

	if code, _ := viewer.do("PUT", path, map[string]any{"verify_connection_id": ""}); code != 403 {
		t.Fatalf("viewer 不能改设置：%d", code)
	}
	// Go 接口：SetWSSettings 只改给出的项，VerifyConnectionID 为空表示不改
	if err := f.s.SetWSSettings(ctx, f.ws, WSSettings{VerifyConnections: map[string]string{"memdoc": doc2}}); err != nil {
		t.Fatal(err)
	}
	if s := f.s.GetWSSettings(ctx, f.ws); s.VerifyConnectionID != my1 || s.VerifyConnectionFor("memdoc") != doc2 || s.VerifyConnectionFor("mysql") != my1 {
		t.Fatalf("SetWSSettings 不应清掉 MySQL：%+v", s)
	}
	if err := f.s.SetWSSettings(ctx, f.ws, WSSettings{VerifyConnectionID: my2}); err != nil {
		t.Fatal(err)
	}
	if s := f.s.GetWSSettings(ctx, f.ws); s.VerifyConnectionID != my2 || s.VerifyConnectionFor("memdoc") != doc2 {
		t.Fatalf("SetWSSettings 不应清掉其他驱动：%+v", s)
	}
}

type namedRestorer struct {
	lemiRestorer
	id, zh, en string
}

func (r namedRestorer) ID() string             { return r.id }
func (r namedRestorer) Name() (string, string) { return r.zh, r.en }

// GET /backups/methods 的每个方式带产出扩展名与可用的还原方式（ID、名称、是否可用）。
func TestMethodsExtAndRestoreMethods(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	login := newAPI(t, f)
	owner := login(f.owner)
	type rv struct {
		id, name, nameEN string
		rename           bool
	}
	type mv struct {
		id, ext  string
		restores []rv
	}
	parse := func(out map[string]any) []mv {
		var res []mv
		for _, m := range out["methods"].([]any) {
			mm := m.(map[string]any)
			x := mv{id: mm["id"].(string), ext: fmt.Sprint(mm["ext"])}
			for _, r := range mm["restore_methods"].([]any) {
				rr := r.(map[string]any)
				if rr["available"] != true {
					t.Errorf("%s 的还原方式 %v 应可用", x.id, rr)
				}
				rename, ok := rr["rename"].(bool)
				if !ok {
					t.Errorf("%s 的还原方式 %v 应带 rename", x.id, rr)
				}
				x.restores = append(x.restores, rv{rr["id"].(string), rr["name"].(string), rr["name_en"].(string), rename})
			}
			res = append(res, x)
		}
		return res
	}
	// SQLite：两种还原都不能改名（Kit 没有 Mapping）
	sqlite := f.sqliteDB(t, "m.db", true)
	code, out := owner.do("GET", "/workspaces/"+f.ws+"/backups/methods?connection="+sqlite.ID, nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	got := fmt.Sprint(parse(out))
	want := fmt.Sprint([]mv{
		{"sqlite_file", ".db", []rv{{"sqlite_file", "替换数据库文件", "Replace the database file", false}}},
		{"lemi", ".sql", []rv{{"lemi", "Lemi 自研导入器", "Lemi importer", false}}},
	})
	if got != want {
		t.Fatalf("SQLite 的方式：\n实际 %s\n应为 %s", got, want)
	}
	// 没有实现 RestorerNamer 的还原方式：lemi 用通用名称
	doc := f.conn(t, "doc", "memdoc", map[string]any{"store": fmt.Sprintf("mx-%d", time.Now().UnixNano())}, false)
	_, out = owner.do("GET", "/workspaces/"+f.ws+"/backups/methods?connection="+doc, nil)
	if got, want := fmt.Sprint(parse(out)), fmt.Sprint([]mv{{"lemi", ".ndjson", []rv{{"lemi", "Lemi 自研导入器", "Lemi importer", false}}}}); got != want {
		t.Fatalf("文档库的方式：实际 %s 应为 %s", got, want)
	}
	// MySQL：没有客户端工具时 mysql 客户端还原不可用，并说明原因；两种还原都能改库名
	my := f.conn(t, "my", "mysql", map[string]any{"host": "127.0.0.1", "port": 1, "user": "u", "password": "p"}, false)
	c, _ := f.cs.Get(ctx, my)
	views := f.s.availability(ctx, mustKit(t, "mysql"), c)
	if len(views) != 2 || views[0].ID != MethodMysqldump || views[0].Ext != ".sql" || len(views[0].RestoreMethods) != 2 {
		t.Fatalf("MySQL 的方式：%+v", views)
	}
	if r := views[0].RestoreMethods[0]; r.ID != RestoreMySQLClient || r.Name != "mysql 客户端" || r.Available || r.Reason == "" || !r.Rename {
		t.Fatalf("mysql 客户端还原：%+v", r)
	}
	if r := views[0].RestoreMethods[1]; r.ID != RestoreLemi || !r.Rename {
		t.Fatalf("mysqldump 备份的自研导入器还原：%+v", r)
	}
	if r := views[1].RestoreMethods; len(r) != 1 || r[0].ID != RestoreLemi || !r[0].Available || !r[0].Rename {
		t.Fatalf("自研备份只能用自研导入器还原：%+v", r)
	}
	// 名称：实现了 RestorerNamer 的用它（英文缺省用中文），否则用 ID
	if zh, en := RestorerName(namedRestorer{id: "x", zh: "某工具"}); zh != "某工具" || en != "某工具" {
		t.Fatalf("名称：%s %s", zh, en)
	}
	if zh, en := RestorerName(namedRestorer{id: "x"}); zh != "x" || en != "x" {
		t.Fatalf("没有名称时用 ID：%s %s", zh, en)
	}
}

type noRenameRestorer struct{ docRestorer }

func (noRenameRestorer) CanRename() bool { return false }

type noRenameMethod struct{ docMethod }

func (noRenameMethod) Restorers() []Restorer { return []Restorer{noRenameRestorer{}} }

// 还原方式能否改名：Kit 有 Mapping 时默认能，还原方式可以声明不能；不能改名的还原方式收到改名的映射时，
// 预检给出 method_error，发起还原 400；按原名还原不受影响。
func TestRestoreRenameCapability(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	owner := newAPI(t, f)(f.owner)
	orig := mustKit(t, "memdoc")
	t.Cleanup(func() { RegisterKit(orig) })
	withMapping := *orig
	withMapping.Mapping = func(dbs []string, in map[string]string) (map[string]string, error) {
		out := map[string]string{}
		for _, d := range dbs {
			out[d] = d
			if v := strings.TrimSpace(in[d]); v != "" {
				out[d] = v
			}
		}
		return out, nil
	}
	RegisterKit(&withMapping)

	name := fmt.Sprintf("rn-%d", time.Now().UnixNano())
	memdoc.Get(name).Seed("main", "app", "users", map[string]any{"name": "alice"})
	src, err := f.cs.Create(ctx, f.ws, f.owner.ID, &conns.Input{Name: "源", Driver: "memdoc", Params: map[string]any{"store": name}})
	if err != nil {
		t.Fatal(err)
	}
	dst, err := f.cs.Create(ctx, f.ws, f.owner.ID, &conns.Input{Name: "目标", Driver: "memdoc", Params: map[string]any{"store": name + "-dst"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := f.s.availability(ctx, mustKit(t, "memdoc"), src); !v[0].RestoreMethods[0].Rename {
		t.Fatalf("Kit 有 Mapping、还原方式没有声明时应能改名：%+v", v)
	}
	r := f.runBackup(t, f.plan(t, src, "lemi", false, f.localTarget(t, "nas")))
	if r.Status != StatusSuccess {
		t.Fatalf("备份失败：%s", r.Error)
	}
	ws := "/workspaces/" + f.ws + "/backups/runs/" + r.ID
	renameBody := map[string]any{"connection_id": dst.ID, "database_map": map[string]string{"app": "app2"}}
	if code, pc := owner.do("POST", ws+"/restore/precheck", renameBody); code != 200 || pc["method_error"] != nil {
		t.Fatalf("能改名的还原方式预检不应报错：%d %v", code, pc)
	}

	noRename := withMapping
	noRename.Methods = []Method{noRenameMethod{}}
	RegisterKit(&noRename)
	if v := f.s.availability(ctx, mustKit(t, "memdoc"), src); v[0].RestoreMethods[0].Rename {
		t.Fatalf("声明了不能改名：%+v", v)
	}
	if _, pc := owner.do("POST", ws+"/restore/precheck", renameBody); !strings.Contains(fmt.Sprint(pc["method_error"]), "不能改名") {
		t.Fatalf("预检应给出不能改名：%v", pc)
	}
	if code, out := owner.do("POST", ws+"/restore", renameBody); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "不能改名") {
		t.Fatalf("不能改名的还原方式收到改名的映射应 400：%d %v", code, out)
	}
	if code, out := owner.do("POST", ws+"/restore", map[string]any{"connection_id": dst.ID, "database_map": map[string]string{"app": "app"}}); code != 200 {
		t.Fatalf("按原名还原：%d %v", code, out)
	}
	f.wait(t)
	if memdoc.Get(name+"-dst").Count("main", "app", "users") != 1 {
		t.Fatal("按原名还原后文档数不对")
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func script(t *testing.T, dir, name, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func famOf(t *testing.T, st map[string]any, id string) map[string]any {
	t.Helper()
	list, _ := st["families"].([]any)
	for _, x := range list {
		if m := x.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("没有工具族 %s：%v", id, st)
	return nil
}

// /admin/dumptools 按工具族管理：状态分节、按族安装删除、按族保存自定义路径；旧字段与旧路由（mysql 族）保持兼容。
func TestDumpToolsFamiliesHTTP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本模拟客户端")
	}
	platform, err := dumptools.Platform()
	if err != nil {
		t.Skip(err)
	}
	f := setup(t)
	ctx := context.Background()
	login := newAPI(t, f)
	admin := &accounts.User{Username: "root", PasswordHash: "x", Role: accounts.RoleAdmin}
	if err := f.acc.CreateUser(ctx, admin); err != nil {
		t.Fatal(err)
	}
	root, owner := login(admin), login(f.owner)

	pkg := tarGz(t, map[string]string{
		"bin/mongodump":    "#!/bin/sh\necho 'mongodump version: 100.10.0'\n",
		"bin/mongorestore": "#!/bin/sh\necho 'mongorestore version: 100.10.0'\n",
	})
	sum := sha256.Sum256(pkg)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tools-mongo-100.10.0/mongo-tools.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(pkg)
	}))
	t.Cleanup(srv.Close)
	m := dumptools.NewManager(filepath.Join(f.dir, "tools"), srv.URL)
	m.Manifest = &dumptools.Manifest{
		Versions: []dumptools.Version{{Version: "8.4.13.1", Series: "8.4", Tag: "tools-mysql-8.4.13.1",
			Files: map[string]dumptools.File{"plan9-mips": {Name: "x.tar.gz", SHA256: strings.Repeat("a", 64)}}}},
		Families: map[string]dumptools.FamilyManifest{"mongo": {Versions: []dumptools.Version{{Version: "100.10.0", Series: "100.10", Tag: "tools-mongo-100.10.0",
			Files: map[string]dumptools.File{platform: {Name: "mongo-tools.tar.gz", SHA256: hex.EncodeToString(sum[:])}}}}}},
	}
	m.Custom = f.s.CustomTools
	m.FamilyCustom = f.s.FamilyCustomTools
	f.s.Tools = m

	if code, _ := owner.do("GET", "/admin/dumptools", nil); code != 403 {
		t.Fatalf("非实例管理员应 403：%d", code)
	}
	status := func() map[string]any {
		t.Helper()
		code, st := root.do("GET", "/admin/dumptools", nil)
		if code != 200 {
			t.Fatalf("%d %v", code, st)
		}
		return st
	}
	st := status()
	var ids []string
	for _, x := range st["families"].([]any) {
		ids = append(ids, x.(map[string]any)["id"].(string))
	}
	if strings.Join(ids, ",") != "mysql,postgres,mongo" {
		t.Fatalf("工具族：%v", ids)
	}
	// 旧字段（mysql 族）
	if st["platform"] != platform || st["base_url"] != srv.URL || len(st["versions"].([]any)) != 1 {
		t.Fatalf("旧字段不对：%v", st)
	}
	if c, ok := st["custom"].(map[string]any); !ok || c["mysqldump_path"] != "" {
		t.Fatalf("旧字段 custom：%v", st["custom"])
	}
	if pg := famOf(t, st, "postgres"); pg["versions"] == nil || len(pg["versions"].([]any)) != 0 || fmt.Sprint(pg["programs"]) != "[pg_dump pg_restore psql]" {
		t.Fatalf("postgres 族：%v", pg)
	}
	mg := famOf(t, st, "mongo")
	v0 := mg["versions"].([]any)[0].(map[string]any)
	if mg["name"] != "MongoDB Database Tools" || mg["platform"] != platform || v0["available"] != true || v0["installed"] == true {
		t.Fatalf("mongo 族：%v", mg)
	}

	// 按族安装、删除
	code, res := root.do("POST", "/admin/dumptools/mongo/100.10.0/install", nil)
	if code != 200 || res["family"] != "mongo" || res["source"] != "bundled" {
		t.Fatalf("安装：%d %v", code, res)
	}
	if v := famOf(t, status(), "mongo")["versions"].([]any)[0].(map[string]any); v["installed"] != true {
		t.Fatalf("安装后状态：%v", v)
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/admin/dumptools/100.10.0/install"}, // 旧路由是 mysql 族
		{"POST", "/admin/dumptools/nope/1.0/install"},
		{"POST", "/admin/dumptools/mongo/9.9.9/install"},
		{"DELETE", "/admin/dumptools/mongo/9.9.9"},
		{"DELETE", "/admin/dumptools/100.10.0"},
	} {
		if code, out := root.do(c.method, c.path, nil); code != 404 {
			t.Errorf("%s %s 应 404：%d %v", c.method, c.path, code, out)
		}
	}
	if code, out := root.do("DELETE", "/admin/dumptools/mongo/100.10.0", nil); code != 200 {
		t.Fatalf("删除：%d %v", code, out)
	}
	if v := famOf(t, status(), "mongo")["versions"].([]any)[0].(map[string]any); v["installed"] == true {
		t.Fatalf("删除后状态：%v", v)
	}

	// 自定义路径按族保存，ResolveFamily 优先用它
	dir := t.TempDir()
	dump := script(t, dir, "mongodump", "mongodump version: 100.9.4")
	restore := script(t, dir, "mongorestore", "mongorestore version: 100.9.4")
	code, res = root.do("PUT", "/admin/dumptools/mongo/custom", map[string]any{"mongodump": dump, "mongorestore": restore})
	if code != 200 || res["version"] != "100.9.4" {
		t.Fatalf("保存自定义路径：%d %v", code, res)
	}
	st = status()
	mg = famOf(t, st, "mongo")
	if c, _ := mg["custom"].(map[string]any); c["mongodump"] != dump || c["mongorestore"] != restore || mg["custom_version"] != "100.9.4" {
		t.Fatalf("自定义路径：%v", mg)
	}
	if _, ok := famOf(t, st, "mysql")["custom"]; ok {
		t.Fatal("mysql 族没有指定")
	}
	if tool, _, err := m.ResolveFamily(ctx, "mongo", "MongoDB", "8.0.1", false, nil); err != nil || tool.Source != "custom" || tool.Program("mongodump") != dump {
		t.Fatalf("应使用指定的程序：%+v %v", tool, err)
	}
	for _, bad := range []map[string]any{
		{"mongodump": dump},                             // 缺一个
		{"mongodump": dump, "bsondump": restore},        // 不认识的程序
		{"mongodump": restore, "mongorestore": restore}, // 程序不对
		{"mongodump": "relative/mongodump", "mongorestore": restore},
	} {
		if code, out := root.do("PUT", "/admin/dumptools/mongo/custom", bad); code != 400 {
			t.Errorf("错误的路径应 400：%v → %d %v", bad, code, out)
		}
	}
	if code, out := root.do("PUT", "/admin/dumptools/nope/custom", map[string]any{}); code != 404 {
		t.Errorf("未知工具族应 404：%d %v", code, out)
	}
	if c, _ := famOf(t, status(), "mongo")["custom"].(map[string]any); c["mongodump"] != dump {
		t.Fatal("错误的请求不应改掉已保存的路径")
	}
	if code, _ := root.do("PUT", "/admin/dumptools/mongo/custom", map[string]any{"mongodump": "", "mongorestore": nil}); code != 200 {
		t.Fatal("取消自定义路径")
	}
	if _, ok := famOf(t, status(), "mongo")["custom"]; ok || m.HasCustom("mongo") {
		t.Fatal("取消后不应再有自定义路径")
	}

	// mysql 族：按族的路由与旧路由读写同一份设置
	md := script(t, dir, "mysqldump", "mysqldump  Ver 8.4.3 for Linux on x86_64 (MySQL Community Server - GPL)")
	mc := script(t, dir, "mysql", "mysql  Ver 8.4.3 for Linux on x86_64 (MySQL Community Server - GPL)")
	if code, res := root.do("PUT", "/admin/dumptools/mysql/custom", map[string]any{"mysqldump": md, "mysql": mc}); code != 200 || res["version"] != "8.4.3" {
		t.Fatalf("mysql 族自定义路径：%d %v", code, res)
	}
	st = status()
	if c := st["custom"].(map[string]any); c["mysqldump_path"] != md || c["mysql_path"] != mc || st["custom_version"] != "8.4.3" {
		t.Fatalf("旧字段应反映 mysql 族的自定义路径：%v", st)
	}
	if c, _ := famOf(t, st, "mysql")["custom"].(map[string]any); c["mysqldump"] != md || c["mysql"] != mc {
		t.Fatalf("mysql 族的 custom：%v", famOf(t, st, "mysql"))
	}
	if code, _ := root.do("PUT", "/admin/dumptools/custom", map[string]any{"mysqldump_path": "", "mysql_path": ""}); code != 200 {
		t.Fatal("旧路由取消")
	}
	if _, ok := famOf(t, status(), "mysql")["custom"]; ok {
		t.Fatal("旧路由取消后 mysql 族不应再有自定义路径")
	}

	// 自定义路径会被执行：要求二次验证；非实例管理员不行
	if code, _ := owner.do("PUT", "/admin/dumptools/mongo/custom", map[string]any{}); code != 403 {
		t.Fatalf("非实例管理员应 403：%d", code)
	}
	if _, err := f.st.Exec(ctx, `UPDATE sessions SET reauth_at = 0`); err != nil {
		t.Fatal(err)
	}
	if code, out := root.do("PUT", "/admin/dumptools/mongo/custom", map[string]any{"mongodump": dump, "mongorestore": restore}); code != 403 || !strings.Contains(fmt.Sprint(out["error"]), "reauth_required") {
		t.Fatalf("没有二次验证应 403：%d %v", code, out)
	}
}
