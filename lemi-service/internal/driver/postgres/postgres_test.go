package postgres

// 真实服务器测试：LEMI_TEST_PG=pg13=postgres://postgres:pw@127.0.0.1:55413/postgres,pg18=postgres://…
// 每个用例在自己的临时数据库里跑，结束删掉。

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
)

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

// admin 用 pgx 直连（不经 Lemi 驱动的禁止项），做建库、建扩展这类测试准备。
func (s pgServer) admin(t testing.TB, db string) *pgx.Conn {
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

// tempDB 建一个临时数据库，结束时删掉。
func (s pgServer) tempDB(t testing.TB) string {
	t.Helper()
	name := fmt.Sprintf("lemi_t_%d_%d", time.Now().UnixNano()%1e9, dbSeq.Add(1))
	a := s.admin(t, "postgres")
	if _, err := a.Exec(context.Background(), "CREATE DATABASE "+name); err != nil {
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
	return map[string]any{"host": s.u.Hostname(), "port": port, "user": s.u.User.Username(), "password": pw, "database": db, "tls_mode": "prefer"}
}

func (s pgServer) open(t testing.TB, db string, mod ...func(*driver.ConnConfig)) *Conn {
	t.Helper()
	cfg := &driver.ConnConfig{ID: "t", Params: s.params(db), Dialer: netdial.New(netdial.Config{})}
	for _, m := range mod {
		m(cfg)
	}
	c, err := (&Driver{}).Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*Conn)
}

func mustExec(t testing.TB, s *driver.Session, sql string, args ...any) *driver.Result {
	t.Helper()
	r, err := s.Exec(context.Background(), sql, args, 1000)
	if err != nil {
		t.Fatalf("%s：%v", sql, err)
	}
	return r
}

func session(t testing.TB, c *Conn, o driver.SessionOptions) *driver.Session {
	t.Helper()
	s, err := driver.OpenSession(context.Background(), c, "s", o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func forEach(t *testing.T, fn func(t *testing.T, s pgServer)) {
	for _, s := range pgServers(t) {
		t.Run(s.name, func(t *testing.T) { fn(t, s) })
	}
}

func TestTypesRoundTrip(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		db := srv.tempDB(t)
		c := srv.open(t, db)
		s := session(t, c, driver.SessionOptions{})
		mustExec(t, s, `CREATE TYPE mood AS ENUM ('sad', 'ok', 'happy')`)
		mustExec(t, s, `CREATE DOMAIN posint AS integer CHECK (VALUE > 0)`)
		mustExec(t, s, `CREATE TABLE t (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			i2 smallint, i4 integer, i8 bigint, n numeric(30,10), f4 real, f8 double precision, m money, b boolean,
			c char(3), vc varchar(20), tx text, by bytea, d date, ts timestamp(6), tz timestamptz, tm time, ttz timetz, iv interval,
			j json, jb jsonb, x xml, u uuid, arr int[], tarr text[], r int4range, pt point, poly polygon, ip inet, cidr cidr, mac macaddr,
			bits bit(4), vb varbit(8), md mood, pi posint, tsv tsvector, gen text GENERATED ALWAYS AS (upper(tx)) STORED)`)
		vals := map[string]string{
			"i2": "-32768", "i4": "2147483647", "i8": "-9223372036854775808", "n": "12345678901234567890.0123456789", "f4": "3.4028235e+38",
			"f8": "-1.7976931348623157e+308", "b": "true", "c": "ab ", "vc": "中文😀'\"\\", "tx": "line1\nline2\ttab\\", "d": "infinity",
			"ts": "2026-12-02 10:11:12.123456", "tz": "2026-12-02 02:11:12.5+00", "tm": "23:59:59.999999", "ttz": "10:00:00+08", "iv": "1 year 2 mons 3 days 04:05:06.7",
			"j": `{"b": 1, "a": [1, 2]}`, "jb": `{"a": [1, 2], "b": 1}`, "x": "<a>1</a>", "u": "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
			"arr": "{1,NULL,3}", "tarr": `{"a,b","c\"d",NULL}`, "r": "[1,10)", "pt": "(1.5,-2)", "poly": "((0,0),(1,1),(1,0))", "ip": "192.168.0.1/24",
			"cidr": "10.0.0.0/8", "mac": "08:00:2b:01:02:03", "bits": "1010", "vb": "101", "md": "happy", "pi": "7", "tsv": "'a' 'b':2",
		}
		var cols, marks []string
		var args []any
		for k, v := range vals {
			cols = append(cols, `"`+k+`"`)
			marks = append(marks, "?")
			args = append(args, v)
		}
		cols = append(cols, `"by"`)
		marks = append(marks, "?")
		raw := make([]byte, 256)
		for i := range raw {
			raw[i] = byte(i)
		}
		args = append(args, raw)
		mustExec(t, s, "INSERT INTO t ("+strings.Join(cols, ", ")+") VALUES ("+strings.Join(marks, ", ")+")", args...)
		r := mustExec(t, s, "SELECT * FROM t")
		if r.Kind != "rows" || len(r.Rows) != 1 {
			t.Fatalf("%+v", r)
		}
		byName := map[string]int{}
		for i, col := range r.Columns {
			byName[col.Name] = i
		}
		get := func(name string) any { return r.Rows[0][byName[name]] }
		for k, want := range vals {
			got, ok := get(k).(string)
			if !ok {
				t.Errorf("%s：%#v", k, get(k))
				continue
			}
			switch k {
			case "j", "c":
				// json 保留原文；char(3) 补空格
			}
			if k == "jb" {
				if got != `{"a": [1, 2], "b": 1}` {
					t.Errorf("jsonb：%q", got)
				}
				continue
			}
			if k == "f4" && got != "3.4028235e+38" {
				t.Errorf("real：%q", got)
				continue
			}
			if k == "tz" {
				if got != "2026-12-02 02:11:12.5+00" && !strings.HasPrefix(got, "2026-12-02") {
					t.Errorf("timestamptz：%q", got)
				}
				continue
			}
			if k == "ip" && got != "192.168.0.1/24" {
				t.Errorf("inet：%q", got)
				continue
			}
			if k == "x" || k == "tsv" || k == "ip" {
				continue
			}
			if got != want {
				t.Errorf("%s：得到 %q，应为 %q", k, got, want)
			}
		}
		if bv, ok := get("by").(driver.BinValue); !ok || bv.Len != 256 {
			t.Fatalf("bytea：%#v", get("by"))
		}
		if get("gen") != "LINE1\nLINE2\tTAB\\" {
			t.Fatalf("生成列：%#v", get("gen"))
		}
		kinds := map[string]string{"i8": "int", "n": "decimal", "f8": "float", "b": "bool", "vc": "string", "tx": "text", "by": "binary", "d": "date",
			"tz": "datetime", "tm": "time", "iv": "interval", "jb": "json", "arr": "array", "r": "range", "pt": "geometry", "ip": "inet", "md": "enum", "pi": "int", "u": "string"}
		for k, want := range kinds {
			if got := r.Columns[byName[k]].Kind; got != want {
				t.Errorf("结果列 %s 的 kind %q，应为 %q（类型 %s）", k, got, want, r.Columns[byName[k]].Type)
			}
		}
		// 表结构
		ti, err := c.Table(context.Background(), "public", "t")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(ti.Key, ",") != "id" || ti.KeyKind != "primary" {
			t.Fatalf("键：%v %s", ti.Key, ti.KeyKind)
		}
		col := func(name string) driver.ColumnInfo {
			for _, x := range ti.Columns {
				if x.Name == name {
					return x
				}
			}
			t.Fatalf("没有列 %s", name)
			return driver.ColumnInfo{}
		}
		if id := col("id"); id.Identity != "always" || !id.AutoIncrement || id.Nullable {
			t.Fatalf("identity 列：%+v", id)
		}
		if md := col("md"); md.Kind != "enum" || strings.Join(md.EnumValues, ",") != "sad,ok,happy" {
			t.Fatalf("枚举列：%+v", md)
		}
		if g := col("gen"); g.Generated != "stored" || !strings.Contains(g.GenerationExpr, "upper") {
			t.Fatalf("生成列：%+v", g)
		}
		if n := col("n"); n.Precision != 30 || n.Scale != 10 {
			t.Fatalf("numeric：%+v", n)
		}
		if vc := col("vc"); vc.Length != 20 || vc.Type != "character varying(20)" {
			t.Fatalf("varchar：%+v", vc)
		}
		// 乐观并发 UPDATE（主干的写法：? 占位符 + IS NOT DISTINCT FROM），含 xml 这类没有相等运算符的列
		res := mustExec(t, s, `UPDATE "public"."t" SET "vc" = ?, "x" = ? WHERE "id" IS NOT DISTINCT FROM ? AND "vc" IS NOT DISTINCT FROM ? AND "x" IS NOT DISTINCT FROM ? AND "j" IS NOT DISTINCT FROM ? AND "by" IS NOT DISTINCT FROM ? AND "i2" IS NOT DISTINCT FROM ?`,
			"new", "<b/>", "1", vals["vc"], "<a>1</a>", vals["j"], raw, vals["i2"])
		if res.Affected != 1 {
			t.Fatalf("乐观并发更新影响 %d 行", res.Affected)
		}
		res = mustExec(t, s, `UPDATE "public"."t" SET "vc" = ? WHERE "id" IS NOT DISTINCT FROM ? AND "vc" IS NOT DISTINCT FROM ?`, "x", "1", "old")
		if res.Affected != 0 {
			t.Fatal("旧值不符时不应更新")
		}
		res = mustExec(t, s, `UPDATE "public"."t" SET "m" = ? WHERE "id" IS NOT DISTINCT FROM ? AND "pi" IS NOT DISTINCT FROM ? AND "m" IS NOT DISTINCT FROM ?`, "1.50", "1", "7", nil)
		if res.Affected != 1 {
			t.Fatal("NULL 旧值的比较应改写成 IS NULL")
		}
		// 新增空行：主干生成 () VALUES ()
		mustExec(t, s, `CREATE TABLE e (id serial PRIMARY KEY, v text DEFAULT 'x')`)
		mustExec(t, s, `INSERT INTO "public"."e" () VALUES ()`)
		if r := mustExec(t, s, `SELECT v FROM e`); len(r.Rows) != 1 || r.Rows[0][0] != "x" {
			t.Fatalf("%+v", r.Rows)
		}
	})
}

func TestReadOnlyAndForbidden(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		db := srv.tempDB(t)
		c := srv.open(t, db)
		rw := session(t, c, driver.SessionOptions{})
		mustExec(t, rw, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
		mustExec(t, rw, `INSERT INTO t VALUES (1, 'a')`)
		mustExec(t, rw, `CREATE FUNCTION w() RETURNS int LANGUAGE plpgsql AS $$BEGIN INSERT INTO t VALUES (2, 'b'); RETURN 1; END$$`)
		// 一次只能一条语句：拼接的第二条语句在协议层被拒绝
		if _, err := rw.Exec(context.Background(), "SELECT 1; DELETE FROM t", nil, 10); err == nil {
			t.Fatal("多条语句应被服务器拒绝")
		}
		if r := mustExec(t, rw, "SELECT count(*) FROM t"); r.Rows[0][0] != "1" {
			t.Fatal("拼接的 DELETE 不应执行")
		}
		ro := session(t, c, driver.SessionOptions{ReadOnly: true, Timeout: 30})
		mustExec(t, ro, "SELECT * FROM t")
		mustExec(t, ro, "SET search_path = public")
		mustExec(t, ro, "SHOW transaction_read_only")
		for _, q := range []string{
			"INSERT INTO t VALUES (3, 'c')",
			"SELECT w()",
			"BEGIN READ WRITE",
			"START TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ WRITE",
			"SET transaction_read_only = off",
			"SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE",
			"SELECT set_config('transaction_read_only', 'off', false)",
		} {
			if _, err := ro.Exec(context.Background(), q, nil, 10); err == nil {
				t.Errorf("只读会话里 %s 应失败", q)
			}
		}
		// RESET ALL 之后仍然只读
		mustExec(t, ro, "RESET ALL")
		mustExec(t, ro, "BEGIN")
		if _, err := ro.Exec(context.Background(), "SELECT w()", nil, 10); err == nil {
			t.Error("RESET ALL 之后开的事务也应只读")
		}
		mustExec(t, ro, "ROLLBACK")
		if r := mustExec(t, rw, "SELECT count(*) FROM t"); r.Rows[0][0] != "1" {
			t.Fatalf("只读会话写进了数据：%v", r.Rows)
		}
		// 禁止项：任何会话都拒绝
		for _, q := range []string{"COPY t FROM PROGRAM 'id'", "SELECT pg_read_file('/etc/passwd')", "CREATE EXTENSION IF NOT EXISTS dblink",
			"ALTER SYSTEM SET work_mem = '1MB'", "COPY t TO '/tmp/x'", "COPY t FROM STDIN", "\\d t"} {
			_, err := rw.Exec(context.Background(), q, nil, 10)
			var ge *GuardError
			if !errors.As(err, &ge) {
				t.Errorf("%s 应被驱动拒绝，得到 %v", q, err)
			}
		}
	})
}

func TestCancelAndCursor(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		c := srv.open(t, srv.tempDB(t))
		s := session(t, c, driver.SessionOptions{})
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			_, err := s.Exec(context.Background(), "SELECT pg_sleep(30)", nil, 10)
			done <- err
		}()
		time.Sleep(500 * time.Millisecond)
		if err := s.Cancel(context.Background()); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("取消后应返回错误")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("取消没有生效")
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("取消太慢")
		}
		// 大结果只读一部分就关闭：不在事务里时取消剩下的部分，连接还能继续用
		r := mustExec(t, s, "SELECT g, repeat('x', 200) FROM generate_series(1, 2000000) g")
		if !r.HasMore || len(r.Rows) != 1000 {
			t.Fatalf("%d %v", len(r.Rows), r.HasMore)
		}
		t0 := time.Now()
		if r := mustExec(t, s, "SELECT 42"); r.Rows[0][0] != "42" {
			t.Fatal(r.Rows)
		}
		if d := time.Since(t0); d > 5*time.Second {
			t.Fatalf("关闭没读完的大结果花了 %v", d)
		}
	})
}

func TestMetaAndDDL(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		db := srv.tempDB(t)
		a := srv.admin(t, db)
		ctx := context.Background()
		setup := []string{
			`CREATE SCHEMA app`,
			`CREATE TYPE app.status AS ENUM ('new', 'done')`,
			`CREATE DOMAIN app.email AS text CHECK (VALUE ~ '@')`,
			`CREATE TYPE app.pair AS (a int, b text)`,
			`CREATE SEQUENCE app.counter START 100`,
			`CREATE TABLE app.users (id serial PRIMARY KEY, email app.email NOT NULL UNIQUE, name text DEFAULT 'anon', st app.status DEFAULT 'new',
				price numeric(10,2) CHECK (price > 0), created timestamptz NOT NULL DEFAULT now())`,
			`COMMENT ON TABLE app.users IS '用户表'`, `COMMENT ON COLUMN app.users.name IS '名字'`,
			`CREATE INDEX users_lower_name ON app.users (lower(name))`,
			`CREATE INDEX users_partial ON app.users (created) INCLUDE (name) WHERE st = 'new'`,
			`CREATE TABLE app.orders (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, user_id int REFERENCES app.users(id) ON DELETE CASCADE, total numeric)`,
			`CREATE VIEW app.v_users AS SELECT id, name FROM app.users WHERE st = 'new'`,
			`CREATE MATERIALIZED VIEW app.mv AS SELECT count(*) AS n FROM app.orders`,
			`CREATE FUNCTION app.add(a int, b int) RETURNS int LANGUAGE sql IMMUTABLE AS $$ SELECT a + b $$`,
			`CREATE FUNCTION app.add(a text, b text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT a || b $$`,
			`CREATE PROCEDURE app.p() LANGUAGE plpgsql AS $$ BEGIN NULL; END $$`,
			`CREATE FUNCTION app.trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$`,
			`CREATE TRIGGER t_users BEFORE INSERT OR UPDATE ON app.users FOR EACH ROW EXECUTE FUNCTION app.trg()`,
			`CREATE TABLE app.events (id bigint, at date NOT NULL, PRIMARY KEY (id, at)) PARTITION BY RANGE (at)`,
			`CREATE TABLE app.events_2026 PARTITION OF app.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`,
			`ALTER TABLE app.users ENABLE ROW LEVEL SECURITY`,
			`CREATE POLICY own ON app.users FOR SELECT TO PUBLIC USING (true)`,
			`CREATE TABLE app.nokey (a int, b int)`,
			`CREATE TABLE app.ukey (a int NOT NULL, b int, UNIQUE (a))`,
		}
		for _, q := range setup {
			if _, err := a.Exec(ctx, q); err != nil {
				t.Fatalf("%s：%v", q, err)
			}
		}
		c := srv.open(t, db)
		dbs, err := c.Databases(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range dbs {
			if d.Name == "app" && !d.System && d.Tables >= 5 {
				found = true
			}
		}
		if !found {
			t.Fatalf("模式列表：%+v", dbs)
		}
		cats, err := c.Catalogs(ctx)
		if err != nil || len(cats) == 0 {
			t.Fatalf("%v %v", cats, err)
		}
		objs, err := c.Objects(ctx, "app")
		if err != nil {
			t.Fatal(err)
		}
		names := func(list []driver.ObjectInfo) string {
			var s []string
			for _, o := range list {
				s = append(s, o.Name)
			}
			return strings.Join(s, ",")
		}
		if got := names(objs.Tables); got != "events,nokey,orders,ukey,users" {
			t.Errorf("表：%s", got)
		}
		if names(objs.Views) != "v_users" || names(objs.MatViews) != "mv" || names(objs.Procedures) != "p" || !strings.Contains(names(objs.Functions), "add,add") {
			t.Errorf("对象：%+v", objs)
		}
		if !strings.Contains(names(objs.Sequences), "counter") || !strings.Contains(names(objs.Types), "status") || names(objs.Triggers) != "t_users" {
			t.Errorf("对象：%+v", objs)
		}
		parts, err := c.Partitions(ctx, "app", "events")
		if err != nil || len(parts) != 1 || !strings.Contains(parts[0].Detail, "2026-01-01") {
			t.Fatalf("分区：%+v %v", parts, err)
		}
		comp, err := c.Completion(ctx, "", "app")
		if err != nil || len(comp["users"]) != 6 {
			t.Fatalf("补全：%v %v", comp, err)
		}
		// 对象树：根层是模式；模式下是分组文件夹（带 children）；分区表可展开；函数按参数类型区分重载
		nav := func(req driver.NavRequest) []driver.NavNode {
			t.Helper()
			r, err := c.Navigate(ctx, req)
			if err != nil {
				t.Fatalf("对象树 %v：%v", req.Path, err)
			}
			return r.Nodes
		}
		var appNode *driver.NavNode
		for _, n := range nav(driver.NavRequest{}) {
			if n.Name == "app" {
				n := n
				appNode = &n
			}
		}
		if appNode == nil || appNode.Kind != driver.NavDatabase || appNode.Ref.DB != "app" || appNode.Ref.Catalog != "" || len(appNode.Path) != 1 {
			t.Fatalf("根层：%+v", appNode)
		}
		groups := map[string]driver.NavNode{}
		for _, n := range nav(driver.NavRequest{Path: []string{"app"}}) {
			groups[n.Group] = n
		}
		for _, g := range []string{"tables", "views", "matviews", "functions", "procedures", "sequences", "types", "triggers"} {
			if groups[g].Kind != driver.NavFolder || len(groups[g].Children) == 0 {
				t.Fatalf("分组 %s：%+v", g, groups[g])
			}
		}
		var events driver.NavNode
		for _, n := range groups["tables"].Children {
			if n.Name == "events" {
				events = n
			}
		}
		if !events.Expandable || events.Open != driver.ActData || events.Badge == "" {
			t.Fatalf("分区表节点：%+v", events)
		}
		parts2 := nav(driver.NavRequest{Path: events.Path})
		if len(parts2) != 1 || parts2[0].Kind != driver.NavPartition || parts2[0].Ref.Table != "events_2026" || parts2[0].Ref.DB != "app" {
			t.Fatalf("分区：%+v", parts2)
		}
		fns := groups["functions"].Children
		refs := map[string]bool{}
		for _, n := range fns {
			refs[n.Ref.Table] = true
		}
		if !refs["add(integer, integer)"] || !refs["add(text, text)"] {
			t.Fatalf("函数重载：%+v", fns)
		}
		ddl, err := c.DDL(ctx, "app", "function", "add(text, text)")
		if err != nil || !strings.Contains(ddl, "a || b") || strings.Contains(ddl, "a + b") {
			t.Fatalf("按参数类型取函数定义：%s %v", ddl, err)
		}
		if mv := groups["matviews"].Children; len(mv) != 1 || mv[0].Open != driver.ActData || mv[0].Kind != driver.NavMatView {
			t.Fatalf("物化视图：%+v", mv)
		}
		if got := nav(driver.NavRequest{Path: []string{"app", "views"}}); len(got) != 1 || got[0].Name != "v_users" {
			t.Fatalf("单个分组：%+v", got)
		}
		if _, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"nope_schema"}}); !errors.Is(err, driver.ErrNotFound) {
			t.Fatalf("不存在的模式应返回 ErrNotFound：%v", err)
		}
		if got := nav(driver.NavRequest{Path: []string{"app", "tables"}, Filter: "ORD"}); len(got) != 1 || got[0].Name != "orders" {
			t.Fatalf("名称过滤：%+v", got)
		}
		// 带 catalog 请求根层：这个数据库里的模式，节点键与 ref 带上 catalog
		for _, n := range nav(driver.NavRequest{Catalog: db}) {
			if n.Ref.Catalog != db || !strings.HasPrefix(n.Key, db+"/") {
				t.Fatalf("带 catalog 的模式节点：%+v", n)
			}
		}
		// 显示全部数据库：根层是 catalog 节点
		all := srv.open(t, db, func(cfg *driver.ConnConfig) { cfg.Params["show_all_databases"] = true })
		r, err := all.Navigate(ctx, driver.NavRequest{})
		if err != nil {
			t.Fatal(err)
		}
		hasDB := false
		for _, n := range r.Nodes {
			if n.Kind != driver.NavCatalog || len(n.Path) != 0 {
				t.Fatalf("catalog 节点：%+v", n)
			}
			hasDB = hasDB || (n.Name == db && n.Ref.Catalog == db)
		}
		if !hasDB {
			t.Fatalf("根层应有当前数据库：%+v", r.Nodes)
		}
		ti, err := c.Table(ctx, "app", "users")
		if err != nil {
			t.Fatal(err)
		}
		if ti.Comment != "用户表" || !ti.RLS || len(ti.Policies) != 1 || len(ti.Checks) != 1 || len(ti.Triggers) != 1 {
			t.Fatalf("users：%+v", ti)
		}
		var nameCol driver.ColumnInfo
		for _, col := range ti.Columns {
			if col.Name == "name" {
				nameCol = col
			}
			if col.Name == "id" && (!col.AutoIncrement || col.Sequence == "") {
				t.Errorf("serial 列：%+v", col)
			}
		}
		if nameCol.Default == nil || *nameCol.Default != "anon" || nameCol.DefaultIsExpr || nameCol.Comment != "名字" {
			t.Fatalf("简单默认值：%+v", nameCol)
		}
		var partial, expr bool
		for _, ix := range ti.Indexes {
			if ix.Name == "users_partial" && ix.Where != "" && len(ix.Include) == 1 {
				partial = true
			}
			if ix.Name == "users_lower_name" && ix.Columns[0] == "(表达式)" {
				expr = true
			}
		}
		if !partial || !expr {
			t.Fatalf("索引：%+v", ti.Indexes)
		}
		if len(ti.Referenced) != 1 || ti.Referenced[0].Table != "orders" {
			t.Fatalf("被引用：%+v", ti.Referenced)
		}
		if !strings.Contains(ti.DDL, `CREATE TABLE "app"."users"`) || !strings.Contains(ti.DDL, "CREATE POLICY") {
			t.Fatalf("DDL：%s", ti.DDL)
		}
		if nk, _ := c.Table(ctx, "app", "nokey"); len(nk.Key) != 0 {
			t.Fatal("没有键的表不可编辑")
		}
		if uk, _ := c.Table(ctx, "app", "ukey"); strings.Join(uk.Key, ",") != "a" || uk.KeyKind != "unique" {
			t.Fatalf("唯一键：%v", uk.Key)
		}
		if ev, _ := c.Table(ctx, "app", "events"); ev.Partition == nil || ev.Partition.Strategy != "range" || len(ev.Partition.Children) != 1 {
			t.Fatalf("分区表：%+v", ev.Partition)
		}
		for kind, name := range map[string]string{"view": "v_users", "matview": "mv", "function": "add(integer, integer)", "procedure": "p", "sequence": "counter",
			"type": "status", "trigger": "users.t_users", "index": "users_partial", "table": "events_2026"} {
			ddl, err := c.DDL(ctx, "app", kind, name)
			if err != nil || ddl == "" {
				t.Errorf("DDL %s %s：%v", kind, name, err)
			}
			if kind == "function" && strings.Count(ddl, "CREATE OR REPLACE FUNCTION") != 1 {
				t.Errorf("指定签名只返回一个重载：%s", ddl)
			}
		}
		if ddl, _ := c.DDL(ctx, "app", "function", "add"); strings.Count(ddl, "CREATE OR REPLACE FUNCTION") != 2 {
			t.Errorf("同名函数应返回全部重载：%s", ddl)
		}
		// 展示用的 DDL 在新库里能原样执行
		db2 := srv.tempDB(t)
		b := srv.admin(t, db2)
		for _, q := range []string{`CREATE SCHEMA app`, `CREATE TYPE app.status AS ENUM ('new', 'done')`, `CREATE DOMAIN app.email AS text CHECK (VALUE ~ '@')`,
			`CREATE FUNCTION app.trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$`} {
			if _, err := b.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := b.Exec(ctx, ti.DDL); err != nil {
			t.Fatalf("表 DDL 不能执行：%v\n%s", err, ti.DDL)
		}
	})
}

func TestAlterSQL(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		ctx := context.Background()
		c := srv.open(t, srv.tempDB(t))
		s := session(t, c, driver.SessionOptions{})
		run := func(stmts []string) {
			t.Helper()
			for _, q := range stmts {
				mustExec(t, s, q)
			}
		}
		def := func(v string) *string { return &v }
		design := &driver.TableDesign{Name: "items", Comment: "物品", Columns: []driver.ColumnDesign{
			{Name: "id", Type: "bigint", AutoIncrement: true, PrimaryKey: true},
			{Name: "name", Type: "varchar(50)", Nullable: false, Default: def("x"), Comment: "名称"},
			{Name: "qty", Type: "integer", Nullable: true, Default: def("0")},
			{Name: "note", Type: "text", Nullable: true},
		}, Indexes: []driver.IndexInfo{{Name: "PRIMARY", Primary: true, Columns: []string{"id"}}, {Name: "items_name", Columns: []string{"name"}, Unique: true}},
			Checks: []driver.CheckInfo{{Name: "qty_pos", Expr: "qty >= 0"}}}
		stmts, err := c.AlterSQL(ctx, "public", nil, design)
		if err != nil {
			t.Fatal(err)
		}
		run(stmts)
		old, err := c.Table(ctx, "public", "items")
		if err != nil {
			t.Fatal(err)
		}
		if old.Comment != "物品" || len(old.Checks) != 1 || old.Columns[0].Identity != "by default" {
			t.Fatalf("新建：%+v", old)
		}
		mustExec(t, s, `INSERT INTO items (name, qty) VALUES ('a', 1), ('b', 2)`)
		// 改名、改类型（USING）、删列、加列、可空、默认值、索引、检查约束、外键、表名
		mustExec(t, s, `CREATE TABLE owners (id int PRIMARY KEY)`)
		mustExec(t, s, `INSERT INTO owners VALUES (1)`)
		next := &driver.TableDesign{Name: "goods", Comment: "", Columns: []driver.ColumnDesign{
			{OrigName: "id", Name: "id", Type: "bigint", AutoIncrement: true, Identity: "always", PrimaryKey: true},
			{OrigName: "name", Name: "title", Type: "text", Nullable: true, Default: def("y"), Comment: "标题"},
			{OrigName: "qty", Name: "qty", Type: "numeric(12,2)", Nullable: false, Default: def("1")},
			{Name: "owner", Type: "integer", Nullable: true, Default: def("1")},
		}, Indexes: []driver.IndexInfo{{Name: "PRIMARY", Primary: true, Columns: []string{"id"}}, {Name: "goods_title", Columns: []string{"title", "qty"}}},
			ForeignKeys: []driver.ForeignKeyInfo{{Name: "goods_owner", Columns: []string{"owner"}, RefTable: "owners", RefColumns: []string{"id"}, OnDelete: "SET NULL"}},
			Checks:      []driver.CheckInfo{{Name: "qty_pos", Expr: "CHECK (qty > 0)"}}}
		stmts, err = c.AlterSQL(ctx, "public", old, next)
		if err != nil {
			t.Fatal(err)
		}
		if stmts[0] != "BEGIN" || stmts[len(stmts)-1] != "COMMIT" {
			t.Fatalf("修改应包在事务里：%v", stmts)
		}
		run(stmts)
		nt, err := c.Table(ctx, "public", "goods")
		if err != nil {
			t.Fatalf("%v\n%s", err, strings.Join(stmts, ";\n"))
		}
		get := func(name string) driver.ColumnInfo {
			for _, x := range nt.Columns {
				if x.Name == name {
					return x
				}
			}
			t.Fatalf("没有列 %s：%s", name, strings.Join(stmts, ";\n"))
			return driver.ColumnInfo{}
		}
		if get("id").Identity != "always" || get("title").Comment != "标题" || get("qty").Type != "numeric(12,2)" || get("qty").Nullable ||
			*get("title").Default != "y" || len(nt.ForeignKeys) != 1 || len(nt.Checks) != 1 || !strings.Contains(nt.Checks[0].Expr, "> 0") || nt.Comment != "" {
			t.Fatalf("修改后：%+v\n%s", nt, strings.Join(stmts, ";\n"))
		}
		for _, col := range nt.Columns {
			if col.Name == "note" {
				t.Fatal("note 应被删除")
			}
		}
		// 没有改动：不生成语句
		same := &driver.TableDesign{Name: "goods", Columns: []driver.ColumnDesign{}}
		for _, col := range nt.Columns {
			cd := driver.ColumnDesign{OrigName: col.Name, Name: col.Name, Type: col.Type, Nullable: col.Nullable, Default: col.Default, DefaultIsExpr: col.DefaultIsExpr,
				AutoIncrement: col.AutoIncrement, Identity: col.Identity, Comment: col.Comment, PrimaryKey: col.PrimaryKey}
			same.Columns = append(same.Columns, cd)
		}
		same.Indexes = nt.Indexes
		same.ForeignKeys = nt.ForeignKeys
		same.Checks = nt.Checks
		if st, err := c.AlterSQL(ctx, "public", nt, same); err != nil || len(st) != 0 {
			t.Fatalf("没有改动时应为空：%v %v", st, err)
		}
		// 不安全的片段被拒绝
		bad := *same
		bad.Columns = append([]driver.ColumnDesign{}, same.Columns...)
		bad.Columns[1].Default, bad.Columns[1].DefaultIsExpr = def("1; DROP TABLE goods"), true
		if _, err := c.AlterSQL(ctx, "public", nt, &bad); err == nil {
			t.Fatal("默认值里带分号应被拒绝")
		}
	})
}

// 检查约束：原文已带 NOT VALID 时只写一次、只差校验时生成 VALIDATE CONSTRAINT；
// 唯一索引与主键配 B-tree 以外的方法：生成预览时就拒绝，说明原因。
func TestAlterSQLConstraintRules(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		ctx := context.Background()
		db := srv.tempDB(t)
		c := srv.open(t, db)
		s := session(t, c, driver.SessionOptions{})
		var verStr string
		if err := srv.admin(t, db).QueryRow(ctx, "SHOW server_version_num").Scan(&verStr); err != nil {
			t.Fatal(err)
		}
		ver, _ := strconv.Atoi(verStr)
		run := func(stmts []string) {
			t.Helper()
			for _, q := range stmts {
				mustExec(t, s, q)
			}
		}
		load := func() *driver.TableInfo {
			t.Helper()
			ti, err := c.Table(ctx, "public", "t")
			if err != nil {
				t.Fatal(err)
			}
			return ti
		}
		// 设计器提交的目标：列与已有索引原样，检查约束与追加的索引由各步给出
		design := func(old *driver.TableInfo, checks []driver.CheckInfo, extra ...driver.IndexInfo) *driver.TableDesign {
			d := &driver.TableDesign{Name: old.Name, Checks: checks, Indexes: append(append([]driver.IndexInfo{}, old.Indexes...), extra...)}
			for _, col := range old.Columns {
				d.Columns = append(d.Columns, driver.ColumnDesign{OrigName: col.Name, Name: col.Name, Type: col.Type, Nullable: col.Nullable,
					Default: col.Default, DefaultIsExpr: col.DefaultIsExpr, PrimaryKey: col.PrimaryKey})
			}
			return d
		}
		check := func(ti *driver.TableInfo, name string) driver.CheckInfo {
			t.Helper()
			for _, ck := range ti.Checks {
				if ck.Name == name {
					return ck
				}
			}
			t.Fatalf("没有检查约束 %s：%+v", name, ti.Checks)
			return driver.CheckInfo{}
		}
		mustExec(t, s, `CREATE TABLE t (id int PRIMARY KEY, qty int, tag text)`)
		mustExec(t, s, `INSERT INTO t VALUES (1, -1, 'a'), (2, 3, 'b')`)
		mustExec(t, s, `ALTER TABLE t ADD CONSTRAINT qty_pos CHECK (qty > 0) NOT VALID`)
		cur := load()
		if ck := check(cur, "qty_pos"); !ck.NotValid || !strings.Contains(ck.Expr, "NOT VALID") {
			t.Fatalf("读回的 NOT VALID 约束：%+v", ck)
		}

		// 原样提交（原文带 NOT VALID、标记 true）与只用标记：都没有改动
		for _, ck := range []driver.CheckInfo{check(cur, "qty_pos"), {Name: "qty_pos", Expr: "qty > 0", NotValid: true}} {
			if st, err := c.AlterSQL(ctx, "public", cur, design(cur, []driver.CheckInfo{ck})); err != nil || len(st) != 0 {
				t.Fatalf("%+v 应没有改动：%v %v", ck, st, err)
			}
		}

		// 改名：先删后加，NOT VALID 只写一次；表里有违反约束的行，只有 NOT VALID 才能执行成功
		ren := check(cur, "qty_pos")
		ren.Name = "qty_positive"
		st, err := c.AlterSQL(ctx, "public", cur, design(cur, []driver.CheckInfo{ren}))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(st, ";\n")
		if strings.Count(all, "NOT VALID") != 1 || !strings.Contains(all, `ADD CONSTRAINT "qty_positive" CHECK (qty > 0) NOT VALID`) {
			t.Fatalf("改名：\n%s", all)
		}
		run(st)
		cur = load()
		if len(cur.Checks) != 1 || !check(cur, "qty_positive").NotValid {
			t.Fatalf("改名后：%+v", cur.Checks)
		}

		// 改表达式（原文仍带 NOT VALID、标记 true）：同样只写一次
		chg := check(cur, "qty_positive")
		chg.Expr = strings.Replace(chg.Expr, "> 0", ">= 0", 1)
		st, err = c.AlterSQL(ctx, "public", cur, design(cur, []driver.CheckInfo{chg}))
		if err != nil {
			t.Fatal(err)
		}
		all = strings.Join(st, ";\n")
		if strings.Count(all, "NOT VALID") != 1 || !strings.Contains(all, `DROP CONSTRAINT "qty_positive"`) {
			t.Fatalf("改表达式：\n%s", all)
		}
		run(st)
		cur = load()
		if ck := check(cur, "qty_positive"); !ck.NotValid || !strings.Contains(ck.Expr, ">= 0") {
			t.Fatalf("改表达式后：%+v", ck)
		}

		// 删掉违反的行，原文与标记都去掉 NOT VALID：只生成 VALIDATE CONSTRAINT，不删不加
		mustExec(t, s, `DELETE FROM t WHERE qty < 0`)
		st, err = c.AlterSQL(ctx, "public", cur, design(cur, []driver.CheckInfo{{Name: "qty_positive", Expr: "CHECK (qty >= 0)"}}))
		want := []string{"BEGIN", `ALTER TABLE "public"."t" VALIDATE CONSTRAINT "qty_positive"`, "COMMIT"}
		if err != nil || strings.Join(st, "\n") != strings.Join(want, "\n") {
			t.Fatalf("校验：%q %v", st, err)
		}
		run(st)
		cur = load()
		if check(cur, "qty_positive").NotValid {
			t.Fatalf("校验后不应再是 NOT VALID：%+v", cur.Checks)
		}
		// 已校验的约束标成 NOT VALID：没有意义，不生成语句
		nv := driver.CheckInfo{Name: "qty_positive", Expr: check(cur, "qty_positive").Expr + " NOT VALID", NotValid: true}
		if st, err := c.AlterSQL(ctx, "public", cur, design(cur, []driver.CheckInfo{nv})); err != nil || len(st) != 0 {
			t.Fatalf("已校验的约束标成 NOT VALID 应没有改动：%v %v", st, err)
		}

		// 唯一索引配非 btree 方法：生成预览就拒绝；数据库执行时确实不接受
		for _, m := range []string{"HASH", "GIN", "GIST", "BRIN", "SPGIST"} {
			_, err := c.AlterSQL(ctx, "public", cur, design(cur, cur.Checks, driver.IndexInfo{Name: "t_tag_u", Columns: []string{"tag"}, Unique: true, Type: m}))
			if err == nil || !strings.Contains(err.Error(), "唯一索引 t_tag_u 不能用 "+m+" 方法") || !strings.Contains(err.Error(), "只有 B-tree 索引支持唯一") {
				t.Fatalf("%s：%v", m, err)
			}
		}
		if _, err := s.Exec(ctx, `CREATE UNIQUE INDEX t_tag_u ON t USING hash (tag)`, nil, 10); err == nil {
			t.Fatal("数据库应不接受唯一的 hash 索引")
		}
		// 已有的普通 hash 索引改成唯一：同样拒绝
		mustExec(t, s, `CREATE INDEX t_tag_h ON t USING hash (tag)`)
		cur = load()
		u := design(cur, cur.Checks)
		found := false
		for i := range u.Indexes {
			if u.Indexes[i].Name == "t_tag_h" {
				if u.Indexes[i].Type != "HASH" {
					t.Fatalf("读回的 hash 索引：%+v", u.Indexes[i])
				}
				u.Indexes[i].Unique, found = true, true
			}
		}
		if !found {
			t.Fatalf("没有读到 t_tag_h：%+v", cur.Indexes)
		}
		if _, err := c.AlterSQL(ctx, "public", cur, u); err == nil || !strings.Contains(err.Error(), "唯一索引 t_tag_h") {
			t.Fatalf("hash 索引改成唯一：%v", err)
		}
		// 主键配 hash：拒绝
		pk := design(cur, cur.Checks)
		for i := range pk.Indexes {
			if pk.Indexes[i].Primary {
				pk.Indexes[i].Type = "HASH"
			}
		}
		if _, err := c.AlterSQL(ctx, "public", cur, pk); err == nil || !strings.Contains(err.Error(), "主键") {
			t.Fatalf("主键配 hash：%v", err)
		}
		// 唯一的 btree 索引、非唯一的 hash 索引照常生成并能执行
		st, err = c.AlterSQL(ctx, "public", cur, design(cur, cur.Checks,
			driver.IndexInfo{Name: "t_tag_u", Columns: []string{"tag"}, Unique: true, Type: "BTREE"}, driver.IndexInfo{Name: "t_qty_h", Columns: []string{"qty"}, Type: "HASH"}))
		if err != nil {
			t.Fatal(err)
		}
		run(st)
		cur = load()
		got := map[string]string{}
		for _, ix := range cur.Indexes {
			got[ix.Name] = fmt.Sprintf("%s/%v", ix.Type, ix.Unique)
		}
		if got["t_tag_u"] != "BTREE/true" || got["t_qty_h"] != "HASH/false" {
			t.Fatalf("新索引：%v\n%s", got, strings.Join(st, ";\n"))
		}

		// PostgreSQL 18：NOT ENFORCED 的检查约束原样提交没有改动，改名后只写 NOT ENFORCED（不另加 NOT VALID）
		if ver >= 180000 {
			mustExec(t, s, `ALTER TABLE t ADD CONSTRAINT tag_len CHECK (length(tag) > 5) NOT ENFORCED`)
			cur = load()
			if ck := check(cur, "tag_len"); !strings.Contains(ck.Expr, "NOT ENFORCED") {
				t.Fatalf("读回的 NOT ENFORCED 约束：%+v", ck)
			}
			if st, err := c.AlterSQL(ctx, "public", cur, design(cur, cur.Checks)); err != nil || len(st) != 0 {
				t.Fatalf("NOT ENFORCED 原样提交应没有改动：%v %v", st, err)
			}
			var checks []driver.CheckInfo
			for _, ck := range cur.Checks {
				if ck.Name == "tag_len" {
					ck.Name = "tag_len2"
				}
				checks = append(checks, ck)
			}
			st, err := c.AlterSQL(ctx, "public", cur, design(cur, checks))
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(st, ";\n")
			if !strings.Contains(all, `ADD CONSTRAINT "tag_len2" CHECK (length(tag) > 5) NOT ENFORCED`) || strings.Contains(all, "NOT VALID") {
				t.Fatalf("NOT ENFORCED 改名：\n%s", all)
			}
			run(st)
		}
	})
}

func TestMonitorAndUsers(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		ctx := context.Background()
		db := srv.tempDB(t)
		a := srv.admin(t, db)
		_, _ = a.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements")
		_, _ = a.Exec(ctx, "CREATE TABLE big (id int PRIMARY KEY, v text)")
		_, _ = a.Exec(ctx, "INSERT INTO big SELECT g, repeat('x', 100) FROM generate_series(1, 1000) g")
		c := srv.open(t, db)
		// 不再走 MySQL 专用的 Monitor / UserAdmin，主干按通用接口渲染
		var x any = c
		if _, ok := x.(driver.Monitor); ok {
			t.Fatal("PostgreSQL 不应实现 driver.Monitor")
		}
		if _, ok := x.(driver.UserAdmin); ok {
			t.Fatal("PostgreSQL 不应实现 driver.UserAdmin")
		}
		secs, err := c.MonitorSections(ctx)
		if err != nil || len(secs) != 5 {
			t.Fatalf("分区：%+v %v", secs, err)
		}
		data := func(sec string) *driver.MonitorData {
			t.Helper()
			d, err := c.MonitorData(ctx, sec, map[string]string{"limit": "10"})
			if err != nil {
				t.Fatalf("%s：%v", sec, err)
			}
			return d
		}
		if d := data("processes"); len(d.Rows) == 0 || d.Rows[0]["id"] == nil || len(d.Columns) == 0 {
			t.Fatalf("进程：%+v", d)
		}
		st := data("status").Values
		if st["xact_commit"] == "" || st["uptime"] == "" || st["connections"] == "" || st["tup_read"] == "" || st["cache_hit_pct"] == "" {
			t.Fatalf("状态：%v", st)
		}
		for _, m := range secs[1].Metrics {
			if _, ok := st[m.Key]; !ok && m.Key != "wal_bytes" {
				t.Fatalf("指标 %s 没有值：%v", m.Key, st)
			}
		}
		if v := data("variables").Values; v["max_connections"] == "" {
			t.Fatal("设置")
		}
		if d := data("sizes"); len(d.Rows) == 0 || d.Rows[0]["name"] != "big" {
			t.Fatalf("表大小：%+v", d.Rows)
		}
		if _, err := c.MonitorData(ctx, "slow", nil); err != nil {
			t.Logf("慢查询（服务器没加载 pg_stat_statements 时预期失败）：%v", err)
		}
		if _, err := c.MonitorData(ctx, "nope", nil); !errors.Is(err, driver.ErrUnsupported) {
			t.Fatalf("未知分区：%v", err)
		}
		// 取消另一个连接的查询
		other := srv.admin(t, db)
		var pid int
		_ = other.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid)
		go func() { _, _ = other.Exec(ctx, "SELECT pg_sleep(20)") }()
		time.Sleep(300 * time.Millisecond)
		if err := c.MonitorAction(ctx, "processes", "cancel", strconv.Itoa(pid)); err != nil {
			t.Fatal(err)
		}
		if err := c.MonitorAction(ctx, "processes", "explode", strconv.Itoa(pid)); !errors.Is(err, driver.ErrUnsupported) {
			t.Fatalf("未知动作：%v", err)
		}
		// 账号：一键只读角色（预览打码、执行后能登录、只能读）
		role := fmt.Sprintf("lemi_ro_%d", rand.Intn(1e6))
		run := func(op string, p map[string]any) []string {
			t.Helper()
			plan, err := c.PlanAccount(ctx, op, p)
			if err != nil {
				t.Fatalf("%s：%v", op, err)
			}
			var texts []string
			for _, st := range plan.Steps {
				if strings.Contains(st.Text, "Passw0rd") || strings.Contains(st.Text, "SCRAM-SHA-256") {
					t.Fatalf("预览里不能有口令：%s", st.Text)
				}
				if err := st.Run(ctx); err != nil {
					t.Fatalf("%s：%v", st.Text, err)
				}
				texts = append(texts, st.Text)
			}
			return texts
		}
		texts := run("readonly", map[string]any{"user": role, "password": "Str0ng-Passw0rd!", "database": "public"})
		if len(texts) < 3 || !strings.Contains(texts[0], "PASSWORD '******'") {
			t.Fatalf("只读角色语句：%v", texts)
		}
		t.Cleanup(func() {
			for _, q := range []string{"REASSIGN OWNED BY " + role + " TO CURRENT_USER", "DROP OWNED BY " + role, "DROP ROLE " + role} {
				_, _ = a.Exec(ctx, q)
			}
		})
		u := *srv.u
		u.User = url.UserPassword(role, "Str0ng-Passw0rd!")
		u.Path = "/" + db
		rc, err := pgx.Connect(ctx, u.String())
		if err != nil {
			t.Fatalf("新角色登录失败：%v", err)
		}
		defer rc.Close(ctx)
		var n int
		if err := rc.QueryRow(ctx, "SELECT count(*) FROM big").Scan(&n); err != nil || n != 1000 {
			t.Fatalf("只读角色读：%d %v", n, err)
		}
		if _, err := rc.Exec(ctx, "DELETE FROM big"); err == nil {
			t.Fatal("只读角色不应能删除")
		}
		info, err := c.AccountsInfo(ctx)
		if err != nil || len(info.Key) != 1 || info.Key[0] != "user" || len(info.Ops) < 8 {
			t.Fatalf("账号页：%+v %v", info, err)
		}
		list, err := c.ListAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, x := range list {
			if x["user"] == role && x["login"] == true && x["superuser"] == false {
				found = true
			}
		}
		if !found {
			t.Fatalf("角色列表：%+v", list)
		}
		det, err := c.AccountDetail(ctx, map[string]string{"user": role})
		if err != nil || det.Language != "sql:postgres" || len(det.Lines) < 4 || !strings.Contains(strings.Join(det.Lines, "\n"), "GRANT SELECT") {
			t.Fatalf("权限：%+v %v", det, err)
		}
		if _, err := c.AccountDetail(ctx, map[string]string{"user": "no_such_role_x"}); !errors.Is(err, driver.ErrNotFound) {
			t.Fatalf("不存在的角色：%v", err)
		}
		run("lock", map[string]any{"user": role})
		run("unlock", map[string]any{"user": role})
		run("password", map[string]any{"user": role, "password": "An0ther-Passw0rd"})
		run("grant", map[string]any{"user": role, "privileges": "insert, update", "object": "table", "database": "public", "table": "big", "with_grant": false})
		run("revoke", map[string]any{"user": role, "privileges": "INSERT", "object": "table", "database": "public", "table": "big"})
		// 属性：不变 / 是 / 否三态，没选的不改
		run("attrs", map[string]any{"user": role, "createdb": "yes", "login": "", "conn_limit": float64(5)})
		var createdb, login bool
		var limit int
		if err := c.DB().QueryRowContext(ctx, "SELECT rolcreatedb, rolcanlogin, rolconnlimit FROM pg_roles WHERE rolname = $1", role).Scan(&createdb, &login, &limit); err != nil ||
			!createdb || !login || limit != 5 {
			t.Fatalf("属性：%v %v %d %v", createdb, login, limit, err)
		}
		if _, err := c.PlanAccount(ctx, "grant", map[string]any{"user": role, "privileges": "SELECT; DROP", "object": "table", "database": "public", "table": "big"}); err == nil {
			t.Fatal("权限名不在白名单应报错")
		}
		if _, err := c.PlanAccount(ctx, "explode", map[string]any{"user": role}); err == nil {
			t.Fatal("未知操作应报错")
		}
	})
}

func TestConnectionOptions(t *testing.T) {
	forEach(t, func(t *testing.T, srv pgServer) {
		ctx := context.Background()
		db := srv.tempDB(t)
		// 环境变量不影响连接
		t.Setenv("PGPASSWORD", "wrong")
		t.Setenv("PGHOST", "203.0.113.1")
		t.Setenv("PGOPTIONS", "-c default_transaction_read_only=on")
		c := srv.open(t, db, func(cfg *driver.ConnConfig) {
			cfg.Params["timezone"] = "+08:00"
			cfg.Params["search_path"] = "public"
			cfg.Params["application_name"] = "lemi-test"
		})
		var tz, app, ro string
		if err := c.DB().QueryRowContext(ctx, "SELECT now()::text, current_setting('application_name'), current_setting('default_transaction_read_only')").Scan(&tz, &app, &ro); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(tz, "+08") || app != "lemi-test" || ro != "off" {
			t.Fatalf("时区 %s 应为东八区；应用名 %s；只读 %s", tz, app, ro)
		}
		// 连接级只读
		cro := srv.open(t, db, func(cfg *driver.ConnConfig) { cfg.ReadOnly = true })
		if _, err := cro.DB().ExecContext(ctx, "CREATE TABLE x (a int)"); err == nil {
			t.Fatal("连接级只读时不能建表")
		}
		// 连 catalog
		c2 := srv.open(t, "postgres", func(cfg *driver.ConnConfig) { cfg.Catalog = db })
		if c2.Catalog() != db {
			t.Fatal(c2.Catalog())
		}
		var cur string
		_ = c2.DB().QueryRowContext(ctx, "SELECT current_database()").Scan(&cur)
		if cur != db {
			t.Fatalf("应连到 %s，实际 %s", db, cur)
		}
		// 口令错误
		_, err := (&Driver{}).Open(ctx, &driver.ConnConfig{Params: map[string]any{"host": srv.u.Hostname(), "port": srv.u.Port(), "user": "postgres", "password": "nope",
			"database": db, "tls_mode": "disable"}, Dialer: netdial.New(netdial.Config{})})
		if err == nil || !strings.Contains(err.Error(), "口令") {
			t.Fatalf("口令错误：%v", err)
		}
	})
}

func TestRewrite(t *testing.T) {
	cases := []struct {
		in   string
		args []any
		out  string
		n    int
	}{
		{`UPDATE "s"."t" SET "a" = ? WHERE "id" IS NOT DISTINCT FROM ? AND "b" IS NOT DISTINCT FROM ?`, []any{"1", "2", nil},
			`UPDATE "s"."t" SET "a" = $1 WHERE "id" = $2 AND "b" IS NULL`, 2},
		{`SELECT '?', "?", $$?$$, ? -- ?` + "\n", []any{1}, `SELECT '?', "?", $$?$$, $1 -- ?` + "\n", 1},
		{`SELECT data ? 'k' FROM t WHERE id = $1`, []any{1}, `SELECT data ? 'k' FROM t WHERE id = $1`, 1},
		{`SELECT ?, ?`, []any{1}, `SELECT ?, ?`, 1},
		{`SELECT E'\'?', ?`, []any{1}, `SELECT E'\'?', $1`, 1},
	}
	for _, c := range cases {
		got, args := rewritePlaceholders(c.in, c.args, nil)
		if got != c.out || len(args) != c.n {
			t.Errorf("%s\n得到 %s（%d 个参数）\n应为 %s", c.in, got, len(args), c.out)
		}
	}
	got, _ := rewritePlaceholders(`UPDATE "s"."t" SET "a" = ? WHERE "id" IS NOT DISTINCT FROM ? AND "x" IS NOT DISTINCT FROM ?`, []any{"1", "2", "<a/>"},
		func(col string) bool { return col == `"x"` })
	if got != `UPDATE "s"."t" SET "a" = $1 WHERE "id" = $2 AND "x"::text = $3::text` {
		t.Fatal(got)
	}
	if dmlTarget(`UPDATE "a""b"."t" SET x = 1`) != `"a""b"."t"` || dmlTarget(`DELETE FROM "s"."t" WHERE 1=1`) != `"s"."t"` {
		t.Fatal("dmlTarget")
	}
	if rewriteEmptyInsert(`INSERT INTO "s"."t" () VALUES ()`) != `INSERT INTO "s"."t" DEFAULT VALUES` {
		t.Fatal("空 INSERT")
	}
	lit, err := interpolate(`INSERT INTO t VALUES ($1, $2, $3, $10)`, []any{"it's", []byte{1, 255}, nil, 4, 5, 6, 7, 8, 9, int64(10)})
	if err != nil || lit != `INSERT INTO t VALUES ('it''s', '\x01ff', NULL, 10)` {
		t.Fatalf("%s %v", lit, err)
	}
	if tz, _ := pgTimeZone("+08:00"); tz != "<+0800>-08:00" {
		t.Fatal(tz)
	}
	if tz, _ := pgTimeZone("-03:30"); tz != "<-0330>+03:30" {
		t.Fatal(tz)
	}
	if _, err := pgTimeZone("Asia/Shanghai'; x"); err == nil {
		t.Fatal("时区注入")
	}
	if v, ok := simpleDefault("'it''s'::character varying"); !ok || v != "it's" {
		t.Fatal(v)
	}
	for _, e := range []string{"(-1)", "42", "3.5", "true"} {
		if _, ok := simpleDefault(e); !ok {
			t.Errorf("%s 应为简单默认值", e)
		}
	}
	for _, e := range []string{"now()", "nextval('s'::regclass)", "'a'::text || 'b'::text", "CURRENT_TIMESTAMP"} {
		if _, ok := simpleDefault(e); ok {
			t.Errorf("%s 不是简单默认值", e)
		}
	}
	if normType("varchar(20)") != normType("character varying(20)") || normType("timestamptz(3)") != normType("timestamp(3) with time zone") ||
		normType("int4[]") != normType("integer[]") || normType("text") == normType("varchar") {
		t.Fatal("normType")
	}
	if v, err := scramVerifier("abc"); err != nil || !strings.HasPrefix(v, "SCRAM-SHA-256$4096:") {
		t.Fatal(v, err)
	}
	if _, err := scramVerifier("口令"); err == nil {
		t.Fatal("非 ASCII 口令应报错")
	}
}
