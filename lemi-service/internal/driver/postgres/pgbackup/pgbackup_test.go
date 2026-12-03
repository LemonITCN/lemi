package pgbackup

// PostgreSQL 备份的端到端测试（经 HTTP：备份方式、空间的校验连接设置、计划、执行、清单、还原校验、还原预检与还原）。
//
//	LEMI_TEST_PG=pg18=postgres://postgres:pw@127.0.0.1:55418/postgres?sslmode=disable,pg13=…
//	LEMI_TEST_PG_TOOLS_PKG=<scripts/extract-postgres-tools.sh 打出的本平台工具包>：另测 pg_dump 方式（psql 还原与校验）

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup/cryptstream"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	"github.com/LemonITCN/lemi/lemi-service/internal/notify"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/sched"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

func TestMain(m *testing.M) {
	cryptstream.DefaultParams = cryptstream.Params{Time: 1, MemoryKiB: 64, Threads: 1}
	os.Exit(m.Run())
}

type nopNotify struct{}

func (nopNotify) Send(ctx context.Context, ws string, ids []string, ev notify.Event) {}
func (nopNotify) CheckChannels(ctx context.Context, ws string, ids []string) error   { return nil }

type client struct {
	t    *testing.T
	base string
	tok  string
	csrf string
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+"/api/v1"+path, r)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-Lemi-CSRF", c.csrf)
	req.AddCookie(&http.Cookie{Name: web.SessionCookie, Value: c.tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, out
}

func (c *client) ok(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, path, code, out)
	}
	return out
}

type pgServer struct {
	name string
	u    *url.URL
}

func pgServers(t *testing.T) []pgServer {
	spec := os.Getenv("LEMI_TEST_PG")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_PG，跳过 PostgreSQL 测试")
	}
	var out []pgServer
	for _, kv := range strings.Split(spec, ",") {
		name, dsn, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			t.Fatalf("LEMI_TEST_PG 格式不对：%q", kv)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pgServer{name: name, u: u})
	}
	return out
}

var dbSeq atomic.Int64

func (s pgServer) admin(t *testing.T, db string) *pgx.Conn {
	t.Helper()
	u := *s.u
	u.Path = "/" + db
	c, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func (s pgServer) tempDB(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("lemi_bk_%d_%d", time.Now().UnixNano()%1e9, dbSeq.Add(1))
	if _, err := s.admin(t, "postgres").Exec(context.Background(), "CREATE DATABASE "+name+" TEMPLATE template0 ENCODING 'UTF8'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), s.u.String())
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(context.Background())
		}
	})
	return name
}

func (s pgServer) params(db string) map[string]any {
	pw, _ := s.u.User.Password()
	port, _ := strconv.Atoi(s.u.Port())
	return map[string]any{"host": s.u.Hostname(), "port": port, "user": s.u.User.Username(), "password": pw, "database": db, "tls_mode": "disable"}
}

type fixture struct {
	s     *backup.Service
	cs    *conns.Service
	owner *accounts.User
	ws    string
	dir   string
	api   *client
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(bytes.Repeat([]byte{7}, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	owner := &accounts.User{Username: "owner", PasswordHash: "x"}
	if err := acc.CreateUser(ctx, owner); err != nil {
		t.Fatal(err)
	}
	ws, err := acc.CreateWorkspace(ctx, "测试", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	set := settings.New(st)
	sys := set.System(ctx)
	sys.AllowPrivateEgress = true
	set.SetSystem(ctx, sys)
	cs := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { cs.Close() })
	dl := downloads.New()
	tm := dumptools.NewManager(filepath.Join(dir, "tools"), "http://127.0.0.1:1")
	tm.Manifest = &dumptools.Manifest{}
	s := backup.New(backup.Deps{Store: st, Conns: cs, Accounts: acc, Settings: set, Box: box, Audit: au, Hub: realtime.New(log), Log: log,
		Notify: nopNotify{}, Downloads: dl, DataDir: dir, Tools: tm})
	t.Cleanup(func() { s.Close() })
	ath := auth.New(st, acc, set, box)
	srv := web.NewServer(web.Deps{Log: log, Cfg: &config.Config{DataDir: dir}, Store: st, Auth: ath, Accounts: acc, Settings: set,
		Audit: au, Hub: realtime.New(log), Box: box, Started: time.Now(), SetupToken: func() string { return "" }, OnSetupDone: func() {}})
	srv.AddMount(dl.Routes)
	srv.AddMount(cs.Routes)
	srv.AddMount(s.Routes)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	tok, sess, err := ath.CreateSession(ctx, owner, auth.StageDone, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{s: s, cs: cs, owner: owner, ws: ws.ID, dir: dir, api: &client{t: t, base: ts.URL, tok: tok, csrf: sess.CSRF}}
}

// useTools 让工具管理器用一个本机 HTTP 服务提供的 pg_dump 工具包（与 Release 下载走同一套校验与解压）。
func (f *fixture) useTools(t *testing.T, pkgPath string) {
	t.Helper()
	b, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	platform, _ := dumptools.Platform()
	name := filepath.Base(pkgPath)
	ver := strings.TrimPrefix(name, "postgres-client-")
	ver = ver[:strings.Index(ver, "-")]
	series := ver[:strings.Index(ver, ".")]
	sum := sha256.Sum256(b)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(b) }))
	t.Cleanup(srv.Close)
	m := dumptools.NewManager(filepath.Join(f.dir, "tools"), srv.URL)
	m.Manifest = &dumptools.Manifest{Families: map[string]dumptools.FamilyManifest{"postgres": {Versions: []dumptools.Version{{Version: ver, Series: series,
		Tag: "tools-postgres-" + series, Files: map[string]dumptools.File{platform: {Name: name, SHA256: hex.EncodeToString(sum[:])}}}}}}}
	f.s.Tools = m
}

func (f *fixture) conn(t *testing.T, name string, params map[string]any) *conns.Connection {
	t.Helper()
	c, err := f.cs.Create(context.Background(), f.ws, f.owner.ID, &conns.Input{Name: name, Driver: "postgres", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) wait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		if f.s.Active() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待后台任务超时")
}

// seed 在源库里建几种对象与数据：多个模式、分区表、identity、各种类型（含 bytea、时间带时区、数组、json、零列表）。
func seed(t *testing.T, a *pgx.Conn) {
	t.Helper()
	for _, q := range []string{
		`CREATE SCHEMA app`,
		`CREATE TYPE app.mood AS ENUM ('sad', 'ok', '很好')`,
		`CREATE TABLE app.users (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text NOT NULL, mood app.mood, avatar bytea,
			created timestamptz NOT NULL DEFAULT now(), tags text[], profile jsonb, score double precision, ratio numeric(12,4))`,
		`CREATE TABLE app.orders (id serial PRIMARY KEY, user_id bigint REFERENCES app.users(id), total numeric, at date)`,
		`CREATE TABLE app.events (id bigint, at date NOT NULL, PRIMARY KEY (id, at)) PARTITION BY RANGE (at)`,
		`CREATE TABLE app.events_2026 PARTITION OF app.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`,
		`CREATE VIEW app.v_users AS SELECT id, name FROM app.users`,
		`CREATE TABLE app.empty_cols ()`,
		`CREATE TABLE public.notes (id int PRIMARY KEY, body text)`,
		// 扩展：还原校验在临时库里要先建出来（自研导入器只在校验时建扩展），索引跨模式引用扩展的运算符类
		`CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public`,
		`CREATE INDEX users_name_trgm ON app.users USING gin (name public.gin_trgm_ops)`,
		`INSERT INTO app.users (name, mood, avatar, created, tags, profile, score, ratio)
			SELECT 'user' || g, (ARRAY['sad','ok','很好'])[1 + g % 3]::app.mood, decode(lpad(to_hex(g), 8, '0'), 'hex'),
			'2026-01-01 08:00:00+08'::timestamptz + g * interval '1 hour', ARRAY['a', 'b''c', 'd\e'], jsonb_build_object('k', g, '中', '文'),
			g / 3.0, g * 1.25 FROM generate_series(1, 300) g`,
		`INSERT INTO app.orders (user_id, total, at) SELECT 1 + g % 300, g * 0.5, '2026-03-01'::date + g FROM generate_series(1, 200) g`,
		`INSERT INTO app.events SELECT g, '2026-01-01'::date + g FROM generate_series(1, 100) g`,
		`INSERT INTO app.empty_cols DEFAULT VALUES`,
		`INSERT INTO public.notes VALUES (1, E'多行\n文本\t制表'), (2, NULL)`,
	} {
		if _, err := a.Exec(context.Background(), q); err != nil {
			t.Fatalf("%.80s：%v", q, err)
		}
	}
}

// checksums 一个库里全部用户表的行数与内容哈希（模式.表 → 行数:哈希）。
func checksums(t *testing.T, s pgServer, db string, schemaMap map[string]string) map[string]string {
	t.Helper()
	cfg := s.params(db)
	d, _ := driver.Get("postgres")
	conn, err := d.Open(context.Background(), &driver.ConnConfig{Params: cfg, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sc := conn.(driver.SQLConn)
	c, err := sc.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rows, err := c.QueryContext(context.Background(), `SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_%' ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	type rel struct{ s, n string }
	var list []rel
	for rows.Next() {
		var x rel
		rows.Scan(&x.s, &x.n)
		list = append(list, x)
	}
	rows.Close()
	out := map[string]string{}
	for _, x := range list {
		n, h, err := sqldump.TableChecksum(context.Background(), c, sqldump.Postgres, x.s, x.n)
		if err != nil {
			t.Fatal(err)
		}
		name := x.s
		if m, ok := schemaMap[x.s]; ok {
			name = m
		}
		out[name+"."+x.n] = fmt.Sprintf("%d:%s", n, h)
	}
	return out
}

func sameChecksums(t *testing.T, what string, want, got map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s：%s 应为 %s，实际 %q", what, k, v, got[k])
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s：多出了 %s", what, k)
		}
	}
}

func TestPostgresBackupHTTP(t *testing.T) {
	for _, srv := range pgServers(t) {
		t.Run(srv.name, func(t *testing.T) {
			f := setup(t)
			if pkg := os.Getenv("LEMI_TEST_PG_TOOLS_PKG"); pkg != "" {
				f.useTools(t, pkg)
			}
			ctx := context.Background()
			srcDB := srv.tempDB(t)
			seed(t, srv.admin(t, srcDB))
			src := f.conn(t, "源库", srv.params(srcDB))
			verifyConn := f.conn(t, "校验连接", srv.params("postgres"))
			api := f.api
			ws := "/workspaces/" + f.ws + "/backups"

			// 备份方式：pg_dump（没有工具包时不可用）与 lemi；需要校验连接、能选模式
			m := api.ok("GET", ws+"/methods?connection="+src.ID, nil)
			if m["verify_connection"] != true || m["select_databases"] != true {
				t.Fatalf("方式：%v", m)
			}
			methods := map[string]map[string]any{}
			for _, x := range m["methods"].([]any) {
				mm := x.(map[string]any)
				methods[mm["id"].(string)] = mm
			}
			hasTools := os.Getenv("LEMI_TEST_PG_TOOLS_PKG") != ""
			if methods["lemi"]["available"] != true || (methods["pg_dump"]["available"] == true) != hasTools {
				t.Fatalf("方式可用性：%v", methods)
			}
			// 校验连接设置：没设置时校验报错；只能选本空间的 PostgreSQL 连接
			api.ok("PUT", ws+"/settings", map[string]any{"verify_connections": map[string]any{"postgres": verifyConn.ID}})
			if got := api.ok("GET", ws+"/settings", nil); got["verify_connections"].(map[string]any)["postgres"] != verifyConn.ID {
				t.Fatalf("设置：%v", got)
			}
			tdir := filepath.Join(f.dir, "nas")
			os.MkdirAll(tdir, 0o700)
			tg, err := f.s.CreateTarget(ctx, f.ws, f.owner.ID, &backup.TargetInput{Name: "nas", Kind: "local", Config: map[string]any{"path": tdir}})
			if err != nil {
				t.Fatal(err)
			}
			want := checksums(t, srv, srcDB, nil)
			if len(want) < 5 {
				t.Fatalf("源库表：%v", want)
			}

			list := []string{"lemi"}
			if hasTools {
				list = append(list, "pg_dump")
			}
			for _, method := range list {
				t.Run(method, func(t *testing.T) {
					// 每种方式还原到自己的空库；目标库由管理员事先建好扩展（Lemi 的还原不执行 CREATE EXTENSION）
					dstDB := srv.tempDB(t)
					if _, err := srv.admin(t, dstDB).Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_trgm"); err != nil {
						t.Fatal(err)
					}
					dst := f.conn(t, "目标库-"+method, srv.params(dstDB))
					p := api.ok("POST", ws+"/plans", map[string]any{"connection_id": src.ID, "name": "pg-" + method, "method": method, "targets": []string{tg.ID},
						"schedule": sched.Spec{Kind: "manual"}, "encrypt": true, "passphrase": "一个足够长的备份密码-123"})
					run := api.ok("POST", ws+"/plans/"+p["id"].(string)+"/run", nil)
					f.wait(t)
					rid := run["id"].(string)
					r := api.ok("GET", ws+"/runs/"+rid, nil)
					if r["status"] != "success" {
						t.Fatalf("备份：%v", r)
					}
					man, _ := r["manifest"].(map[string]any)
					if man == nil || man["hash_algorithm"] != hashAlgorithm || !strings.HasSuffix(r["file_name"].(string), ".sql.zst.lemienc") && !strings.Contains(r["file_name"].(string), ".sql") {
						t.Fatalf("清单：%v", r)
					}
					// 清单里每张表都有行数与哈希，和源库一致
					got := map[string]string{}
					for _, d := range man["databases"].([]any) {
						dm := d.(map[string]any)
						tables, _ := dm["Tables"].([]any)
						for _, x := range tables {
							tm := x.(map[string]any)
							got[dm["Name"].(string)+"."+tm["Name"].(string)] = fmt.Sprintf("%v:%v", tm["Rows"], tm["Hash"])
						}
					}
					for k, v := range got {
						if want[k] != v {
							t.Errorf("清单 %s：%s，源库 %s", k, v, want[k])
						}
					}
					// 还原校验：临时库还原后逐表比对，结束时删除
					api.ok("POST", ws+"/runs/"+rid+"/verify", nil)
					f.wait(t)
					r = api.ok("GET", ws+"/runs/"+rid, nil)
					v, _ := r["verify"].(map[string]any)
					if r["verify_status"] != "ok" || v["ok"] != true || v["hash_checked"] != true || v["temp_db_dropped"] != true || v["tables_checked"].(float64) < 5 {
						t.Fatalf("校验：%v", r)
					}
					tmp := v["temp_databases"].([]any)[0].(string)
					var left int
					_ = srv.admin(t, "postgres").QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", tmp).Scan(&left)
					if left != 0 {
						t.Fatalf("临时库 %s 没删掉", tmp)
					}
					// 还原预检与还原：目标库是空的，不需要确认
					pre := api.ok("POST", ws+"/runs/"+rid+"/restore/precheck", map[string]any{"connection_id": dst.ID})
					items := pre["items"].([]any)
					if len(items) < 2 {
						t.Fatalf("预检：%v", pre)
					}
					for _, it := range items {
						if it.(map[string]any)["need_confirm"] == true {
							t.Fatalf("空库不需要确认：%v", pre)
						}
					}
					api.ok("POST", ws+"/runs/"+rid+"/restore", map[string]any{"connection_id": dst.ID})
					f.wait(t)
					rs := api.ok("GET", ws+"/restores", nil)["restores"].([]any)
					if len(rs) == 0 || rs[0].(map[string]any)["status"] != "success" {
						t.Fatalf("还原：%v", rs)
					}
					sameChecksums(t, "还原后", want, checksums(t, srv, dstDB, nil))
					// 再还原一次（目标已有同名对象）：预检要求输入模式名确认，确认后覆盖
					pre = api.ok("POST", ws+"/runs/"+rid+"/restore/precheck", map[string]any{"connection_id": dst.ID})
					confirm := map[string]string{}
					for _, it := range pre["items"].([]any) {
						im := it.(map[string]any)
						if im["need_confirm"] == true {
							confirm[im["target"].(string)] = im["confirm_text"].(string)
						}
					}
					if len(confirm) == 0 {
						t.Fatalf("目标非空应要求确认：%v", pre)
					}
					if code, _ := api.do("POST", ws+"/runs/"+rid+"/restore", map[string]any{"connection_id": dst.ID}); code == 200 {
						t.Fatal("没确认时应拒绝还原")
					}
					api.ok("POST", ws+"/runs/"+rid+"/restore", map[string]any{"connection_id": dst.ID, "confirm": confirm})
					f.wait(t)
					rs = api.ok("GET", ws+"/restores", nil)["restores"].([]any)
					if rs[0].(map[string]any)["status"] != "success" {
						t.Fatalf("覆盖还原：%v", rs[0])
					}
					sameChecksums(t, "覆盖还原后", want, checksums(t, srv, dstDB, nil))
					if method == "lemi" {
						// 改模式名还原（自研导入器）：app → app_copy
						api.ok("POST", ws+"/runs/"+rid+"/restore", map[string]any{"connection_id": dst.ID, "database_map": map[string]string{"app": "app_copy"},
							"confirm": confirm})
						f.wait(t)
						rs = api.ok("GET", ws+"/restores", nil)["restores"].([]any)
						if rs[0].(map[string]any)["status"] != "success" {
							t.Fatalf("改名还原：%v", rs[0])
						}
						after := checksums(t, srv, dstDB, nil)
						for k, v := range want {
							if strings.HasPrefix(k, "app.") && after["app_copy."+strings.TrimPrefix(k, "app.")] != v {
								t.Errorf("改名还原 %s：%q", k, after["app_copy."+strings.TrimPrefix(k, "app.")])
							}
						}
						if _, err := srv.admin(t, dstDB).Exec(ctx, "DROP SCHEMA app_copy CASCADE"); err != nil {
							t.Fatal(err)
						}
					} else {
						// pg_dump 的备份用 psql 还原不能改模式名
						code, out := api.do("POST", ws+"/runs/"+rid+"/restore", map[string]any{"connection_id": dst.ID, "method": RestorePsql,
							"database_map": map[string]string{"app": "app_copy"}, "confirm": confirm})
						f.wait(t)
						if code == 200 {
							rs = api.ok("GET", ws+"/restores", nil)["restores"].([]any)
							if rs[0].(map[string]any)["status"] == "success" {
								t.Fatalf("psql 改名还原应失败：%v %v", out, rs[0])
							}
						}
					}
				})
			}
			// 选部分模式的备份：清单里只有这个模式
			p := api.ok("POST", ws+"/plans", map[string]any{"connection_id": src.ID, "name": "pg-app", "method": "lemi", "databases": []string{"app"},
				"targets": []string{tg.ID}, "schedule": sched.Spec{Kind: "manual"}})
			run := api.ok("POST", ws+"/plans/"+p["id"].(string)+"/run", nil)
			f.wait(t)
			r := api.ok("GET", ws+"/runs/"+run["id"].(string), nil)
			dbs := r["manifest"].(map[string]any)["databases"].([]any)
			if r["status"] != "success" || len(dbs) != 1 || dbs[0].(map[string]any)["Name"] != "app" {
				t.Fatalf("选模式备份：%v", r)
			}
			if code, _ := api.do("POST", ws+"/plans", map[string]any{"connection_id": src.ID, "name": "x", "method": "lemi", "databases": []string{"nope"},
				"targets": []string{tg.ID}, "schedule": sched.Spec{Kind: "manual"}}); code == 200 {
				// 计划保存时不连库检查；执行时范围解析报模式不存在
				t.Log("计划保存时没有检查模式是否存在")
			}
		})
	}
}

// 注册的备份方式与驱动描述里的 methods 一致（界面按 Info.methods 显示方式），需要校验连接、能选模式。
func TestKitMatchesInfo(t *testing.T) {
	k, ok := backup.KitFor("postgres")
	d, ok2 := driver.Get("postgres")
	if !ok || !ok2 {
		t.Fatal("没有注册 PostgreSQL 的驱动或备份方式")
	}
	if got, want := strings.Join(k.MethodIDs(), ","), strings.Join(driver.Describe(d).Methods, ","); got != want {
		t.Fatalf("Info.Methods（%s）应与注册表（%s）一致", want, got)
	}
	if !k.VerifyConnection || !k.SelectDatabases || k.Scope == nil || k.Mapping == nil || k.Precheck == nil {
		t.Fatalf("Kit：%+v", k)
	}
	for _, m := range k.Methods {
		if m.Info().Ext != ".sql" || m.Info().PlainContentType == "" || len(m.Restorers()) == 0 {
			t.Fatalf("方式 %s：%+v", m.Info().ID, m.Info())
		}
	}
	if _, err := mapping([]string{"app", "public"}, map[string]string{"app": "public"}); err == nil {
		t.Fatal("两个模式还原到同一个目标应报错")
	}
	if _, err := mapping([]string{"app"}, map[string]string{"app": "pg_x"}); err == nil {
		t.Fatal("pg_ 开头的模式名应报错")
	}
	if m, err := mapping([]string{"app", "x"}, map[string]string{"app": " app2 "}); err != nil || m["app"] != "app2" || m["x"] != "x" {
		t.Fatalf("映射：%v %v", m, err)
	}
}

// lineFilter 只改 SQL 行，不改 COPY 数据。
func TestLineFilter(t *testing.T) {
	in := "DROP SCHEMA IF EXISTS public;\nCREATE SCHEMA public;\nCOPY public.t (a) FROM stdin;\nCREATE SCHEMA public;\n\\.\nCREATE SCHEMA app;\nCREATE SCHEMA public;"
	var out bytes.Buffer
	f := newLineFilter(&out, map[string]bool{"DROP SCHEMA IF EXISTS public;": true, "CREATE SCHEMA public;": true})
	for _, chunk := range []string{in[:7], in[7:40], in[40:]} {
		if _, err := f.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want := "COPY public.t (a) FROM stdin;\nCREATE SCHEMA public;\n\\.\nCREATE SCHEMA app;\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
}

// pg_dump --clean 的删约束语句加上「不是继承来的才删」的保护，其他行与 COPY 数据不动。
func TestRestoreInput(t *testing.T) {
	in := "ALTER TABLE IF EXISTS ONLY app.events_2026 DROP CONSTRAINT IF EXISTS events_2026_pkey;\n" +
		"ALTER TABLE IF EXISTS ONLY \"A b\".\"T\"\"x\" DROP CONSTRAINT IF EXISTS \"it's\";\n" +
		"COPY app.t (a) FROM stdin;\nALTER TABLE IF EXISTS ONLY app.x DROP CONSTRAINT IF EXISTS y;\n\\.\nDROP TABLE IF EXISTS app.x;"
	b, err := io.ReadAll(restoreInput(strings.NewReader(in)))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	if !strings.HasPrefix(lines[0], "DO $lemi_clean$") || !strings.Contains(lines[0], "to_regclass('app.events_2026')") || !strings.Contains(lines[0], "conname = 'events_2026_pkey'") {
		t.Fatalf("改写：%s", lines[0])
	}
	if !strings.Contains(lines[1], `to_regclass('"A b"."T""x"')`) || !strings.Contains(lines[1], `conname = 'it''s'`) {
		t.Fatalf("带引号的名字：%s", lines[1])
	}
	if lines[3] != "ALTER TABLE IF EXISTS ONLY app.x DROP CONSTRAINT IF EXISTS y;" || lines[5] != "DROP TABLE IF EXISTS app.x;" {
		t.Fatalf("COPY 数据与其他行不能动：%q", lines)
	}
}

var _ = sql.ErrNoRows
