package conns

// PostgreSQL 经 HTTP 的端到端测试（docs/drivers.md §12.13）：驱动描述、对象树（模式、分组、分区、catalog）、按 catalog 的连接池、
// 控制台（多条语句、禁止项、只读会话、执行计划、事务）、表格浏览与编辑（乐观并发、冲突、二进制字面量）、结构与补全、DDL、
// 设计器（新建、修改、事务性 ALTER）、通用监控与账号、整库导出（默认 COPY）。
//
//	LEMI_TEST_PG=pg18=postgres://postgres:pw@127.0.0.1:55418/postgres?sslmode=disable,pg13=…

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
)

type pgTarget struct {
	name string
	u    *url.URL
}

func pgTargets(t *testing.T) []pgTarget {
	spec := os.Getenv("LEMI_TEST_PG")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_PG，跳过 PostgreSQL 测试")
	}
	var out []pgTarget
	for _, kv := range strings.Split(spec, ",") {
		name, dsn, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			t.Fatalf("LEMI_TEST_PG 格式不对：%q", kv)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pgTarget{name: name, u: u})
	}
	return out
}

var pgSeq atomic.Int64

func (p pgTarget) admin(t *testing.T, db string) *pgx.Conn {
	t.Helper()
	u := *p.u
	u.Path = "/" + db
	c, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func (p pgTarget) tempDB(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("lemi_h_%d_%d", time.Now().UnixNano()%1e9, pgSeq.Add(1))
	if _, err := p.admin(t, "postgres").Exec(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), p.u.String())
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(context.Background())
		}
	})
	return name
}

func (p pgTarget) params(db string, extra map[string]any) map[string]any {
	pw, _ := p.u.User.Password()
	port, _ := strconv.Atoi(p.u.Port())
	out := map[string]any{"host": p.u.Hostname(), "port": port, "user": p.u.User.Username(), "password": pw, "database": db, "tls_mode": "disable"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func firstResult(t *testing.T, ex map[string]any) map[string]any {
	t.Helper()
	rs, _ := ex["results"].([]any)
	if len(rs) == 0 {
		t.Fatalf("没有结果：%v", ex)
	}
	return rs[0].(map[string]any)
}

func TestPostgresHTTP(t *testing.T) {
	for _, pt := range pgTargets(t) {
		t.Run(pt.name, func(t *testing.T) {
			f := setupHTTP(t)
			ctx := context.Background()
			sys := f.s.set.System(ctx)
			sys.AllowPrivateEgress = true
			f.s.set.SetSystem(ctx, sys)
			db, other := pt.tempDB(t), pt.tempDB(t)
			a := pt.admin(t, db)
			for _, q := range []string{
				`CREATE SCHEMA app`,
				`CREATE TABLE app.users (id serial PRIMARY KEY, name text NOT NULL, avatar bytea, score numeric(10,2), meta jsonb, tags text[])`,
				`INSERT INTO app.users (name, avatar, score, meta, tags) VALUES ('alice', '\x0102', 1.50, '{"a": 1}', '{x,y}'), ('bob', NULL, NULL, NULL, NULL)`,
				`CREATE VIEW app.v_users AS SELECT id, name FROM app.users`,
				`CREATE MATERIALIZED VIEW app.mv AS SELECT count(*) AS n FROM app.users`,
				`CREATE FUNCTION app.add(a int, b int) RETURNS int LANGUAGE sql AS $$ SELECT a + b $$`,
				`CREATE FUNCTION app.add(a text, b text) RETURNS text LANGUAGE sql AS $$ SELECT a || b $$`,
				`CREATE TABLE app.events (id bigint, at date NOT NULL, PRIMARY KEY (id, at)) PARTITION BY RANGE (at)`,
				`CREATE TABLE app.events_2026 PARTITION OF app.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`,
				`CREATE SEQUENCE app.counter`,
			} {
				if _, err := a.Exec(ctx, q); err != nil {
					t.Fatalf("%s：%v", q, err)
				}
			}
			if _, err := pt.admin(t, other).Exec(ctx, `CREATE TABLE public.only_in_other (x int); INSERT INTO public.only_in_other VALUES (42)`); err != nil {
				t.Fatal(err)
			}
			owner, viewer := f.login(f.owner), f.login(f.viewer)
			create := func(name string, params map[string]any) string {
				t.Helper()
				c := owner.ok("POST", "/workspaces/"+f.ws+"/connections", map[string]any{"name": name, "driver": "postgres", "params": params})
				return c["id"].(string)
			}
			cid := create("pg", pt.params(db, nil))
			base := "/connections/" + cid

			// 驱动描述
			var info map[string]any
			for _, d := range owner.ok("GET", "/drivers", nil)["drivers"].([]any) {
				if d.(map[string]any)["id"] == "postgres" {
					info = d.(map[string]any)
				}
			}
			lv, _ := info["levels"].(map[string]any)
			if info["model"] != "relational" || lv["catalog"] != "数据库" || lv["db"] != "模式" || fmt.Sprint(info["methods"]) != "[pg_dump lemi]" ||
				info["console"].(map[string]any)["language"] != "sql:postgres" {
				t.Fatalf("驱动描述：%v", info)
			}

			// 对象树：根层是默认库的模式；模式下分组带 children；分区表展开；对象节点带 ref
			root := owner.ok("GET", base+"/nav", nil)["nodes"].([]any)
			var app map[string]any
			for _, n := range root {
				if n.(map[string]any)["name"] == "app" {
					app = n.(map[string]any)
				}
			}
			if app == nil || app["kind"] != "database" || app["icon"] != "schema" {
				t.Fatalf("根层：%v", root)
			}
			folders := owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["app"]`), nil)["nodes"].([]any)
			groups := map[string]map[string]any{}
			for _, n := range folders {
				nm := n.(map[string]any)
				groups[nm["group"].(string)] = nm
			}
			for _, g := range []string{"tables", "views", "matviews", "functions", "sequences"} {
				if groups[g] == nil || len(groups[g]["children"].([]any)) == 0 {
					t.Fatalf("分组 %s：%v", g, folders)
				}
			}
			parts := owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["app","tables","events"]`), nil)["nodes"].([]any)
			if len(parts) != 1 || parts[0].(map[string]any)["kind"] != "partition" {
				t.Fatalf("分区：%v", parts)
			}
			if code, _ := owner.do("GET", base+"/nav?path="+url.QueryEscape(`["no_such_schema"]`), nil); code != 404 {
				t.Fatalf("不存在的模式应 404：%d", code)
			}
			// 显示全部数据库：根层是 catalog 节点；带 catalog 展开是那个库的模式（另一组连接池）
			allID := create("pg-all", pt.params(db, map[string]any{"show_all_databases": true}))
			cats := owner.ok("GET", "/connections/"+allID+"/nav", nil)["nodes"].([]any)
			found := false
			for _, n := range cats {
				nm := n.(map[string]any)
				if nm["kind"] != "catalog" {
					t.Fatalf("catalog 节点：%v", nm)
				}
				found = found || nm["name"] == other
			}
			if !found {
				t.Fatalf("根层应有 %s：%v", other, cats)
			}
			sch := owner.ok("GET", "/connections/"+allID+"/nav?catalog="+other, nil)["nodes"].([]any)
			if len(sch) == 0 || sch[0].(map[string]any)["ref"].(map[string]any)["catalog"] != other {
				t.Fatalf("另一个库的模式：%v", sch)
			}

			// 控制台：会话开在模式上；多条语句逐条执行；禁止项不执行；执行计划；手动事务
			sess := owner.ok("POST", base+"/sessions", map[string]any{"db": "app"})
			sid := sess["id"].(string)
			if sess["language"] != "sql:postgres" || sess["dialect"] != "postgres" {
				t.Fatalf("会话：%v", sess)
			}
			ex := owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "SELECT name FROM users ORDER BY id;\nSELECT $tag$a;b$tag$ AS s"})
			rs := ex["results"].([]any)
			if len(rs) != 2 || rs[0].(map[string]any)["kind"] != "rows" || len(rs[0].(map[string]any)["rows"].([]any)) != 2 {
				t.Fatalf("多条语句：%v", ex)
			}
			ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "COPY users TO PROGRAM 'id'"})
			if r := firstResult(t, ex); r["kind"] != "error" || !strings.Contains(r["error"].(string), "安全") {
				t.Fatalf("禁止项：%v", r)
			}
			expl := owner.ok("POST", "/sessions/"+sid+"/explain", map[string]any{"text": "SELECT * FROM users"})
			if expl["format"] != "json" {
				t.Fatalf("执行计划：%v", expl)
			}
			owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "BEGIN; UPDATE users SET name = 'carol' WHERE id = 2; ROLLBACK;"})
			ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "SELECT name FROM users WHERE id = 2"})
			if r := firstResult(t, ex); fmt.Sprint(r["rows"]) != "[[bob]]" {
				t.Fatalf("回滚：%v", r)
			}
			owner.ok("DELETE", "/sessions/"+sid, nil)
			// 只读成员的会话：写语句被拒绝
			vs := viewer.ok("POST", base+"/sessions", map[string]any{"db": "app"})
			ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": "DELETE FROM users"})
			if r := firstResult(t, ex); r["kind"] != "error" {
				t.Fatalf("只读会话写入：%v", r)
			}
			ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": "SET work_mem = '8MB'; SELECT count(*) FROM users"})
			if rs := ex["results"].([]any); len(rs) != 2 || rs[1].(map[string]any)["kind"] != "rows" {
				t.Fatalf("只读会话允许 SET：%v", ex)
			}
			// 带 catalog 的会话连到另一个库
			cs := owner.ok("POST", "/connections/"+allID+"/sessions", map[string]any{"catalog": other, "db": "public"})
			ex = owner.ok("POST", "/sessions/"+cs["id"].(string)+"/execute", map[string]any{"text": "SELECT current_database(), x FROM only_in_other"})
			if r := firstResult(t, ex); fmt.Sprint(r["rows"]) != fmt.Sprintf("[[%s 42]]", other) {
				t.Fatalf("另一个库的会话：%v", r)
			}

			// 表格：浏览、可编辑、乐观并发、冲突、二进制字面量预览
			data := owner.ok("POST", base+"/data/query", map[string]any{"db": "app", "table": "users", "order_by": "id"})
			res := data["result"].(map[string]any)
			if ed := res["editable"].(map[string]any); ed["ok"] != true || len(res["rows"].([]any)) != 2 {
				t.Fatalf("表格：%v", data)
			}
			apply := owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": []any{
				map[string]any{"op": "update", "key": map[string]any{"id": "1"}, "set": map[string]any{"name": "alice2", "avatar": map[string]any{"$hex": "ff00"}},
					"old": map[string]any{"name": "alice"}},
				map[string]any{"op": "insert", "values": map[string]any{"name": "dave"}},
			}, "dry_run": true})
			if st := fmt.Sprint(apply["statements"]); !strings.Contains(st, `'\xff00'`) || !strings.Contains(st, `"app"."users"`) {
				t.Fatalf("预览：%v", apply)
			}
			apply = owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": []any{
				map[string]any{"op": "update", "key": map[string]any{"id": "1"}, "set": map[string]any{"name": "alice2", "avatar": map[string]any{"$hex": "ff00"}},
					"old": map[string]any{"name": "alice"}},
				map[string]any{"op": "insert", "values": map[string]any{"name": "dave"}},
			}})
			if apply["applied"].(float64) != 2 || apply["failed_at"].(float64) != -1 {
				t.Fatalf("提交：%v", apply)
			}
			apply = owner.ok("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": []any{
				map[string]any{"op": "update", "key": map[string]any{"id": "1"}, "set": map[string]any{"name": "x"}, "old": map[string]any{"name": "alice"}},
			}})
			if apply["failed_at"].(float64) != 0 || !strings.Contains(fmt.Sprint(apply["error"]), "修改") {
				t.Fatalf("冲突：%v", apply)
			}
			var avatar []byte
			_ = a.QueryRow(ctx, "SELECT avatar FROM app.users WHERE id = 1").Scan(&avatar)
			if fmt.Sprintf("%x", avatar) != "ff00" {
				t.Fatalf("bytea：%x", avatar)
			}
			// 只读成员不能改
			if code, _ := viewer.do("POST", base+"/data/apply", map[string]any{"db": "app", "table": "users", "changes": []any{
				map[string]any{"op": "delete", "key": map[string]any{"id": "1"}}}}); code != 403 {
				t.Fatalf("只读成员提交应 403：%d", code)
			}

			// 结构、补全、DDL
			ti := owner.ok("GET", base+"/databases/app/tables/users", nil)
			if ti["name"] != "users" || len(ti["columns"].([]any)) != 6 {
				t.Fatalf("结构：%v", ti)
			}
			comp := owner.ok("GET", base+"/databases/app/completion", nil)["tables"].(map[string]any)
			if len(comp["users"].([]any)) != 6 || comp["mv"] == nil {
				t.Fatalf("补全：%v", comp)
			}
			ddl := owner.ok("GET", base+"/ddl?db=app&kind=function&name="+url.QueryEscape("add(text, text)"), nil)["ddl"].(string)
			if !strings.Contains(ddl, "a || b") || strings.Contains(ddl, "a + b") {
				t.Fatalf("函数定义：%s", ddl)
			}

			// 设计器：新建表（identity 主键、检查约束）→ 修改（加列、改类型 USING、注释），预览后执行
			design := map[string]any{"name": "items", "comment": "物品", "columns": []any{
				map[string]any{"name": "id", "type": "bigint", "auto_increment": true, "primary_key": true},
				map[string]any{"name": "code", "type": "varchar(20)", "nullable": true},
			}, "indexes": []any{}, "foreign_keys": []any{}, "checks": []any{map[string]any{"name": "code_len", "expr": "CHECK (char_length(code) > 1)"}}}
			pv := owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "", "design": design})
			if st := fmt.Sprint(pv["statements"]); !strings.Contains(st, `CREATE TABLE "app"."items"`) || !strings.Contains(st, "IDENTITY") {
				t.Fatalf("新建表预览：%v", pv)
			}
			if code, _ := viewer.do("POST", base+"/designer", map[string]any{"db": "app", "table": "", "design": design, "execute": true}); code != 403 {
				t.Fatalf("只读成员执行设计器应 403：%d", code)
			}
			ok := owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "", "design": design, "execute": true})
			for _, r := range ok["results"].([]any) {
				if r.(map[string]any)["kind"] == "error" {
					t.Fatalf("新建表：%v", ok)
				}
			}
			design["columns"] = []any{
				map[string]any{"orig_name": "id", "name": "id", "type": "bigint", "auto_increment": true, "primary_key": true, "identity": "by default"},
				map[string]any{"orig_name": "code", "name": "code", "type": "varchar(40)", "nullable": true},
				map[string]any{"name": "qty", "type": "integer", "nullable": false, "default": "0"},
			}
			pv = owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "items", "design": design})
			st := fmt.Sprint(pv["statements"])
			if !strings.Contains(st, "BEGIN") || !strings.Contains(st, "ADD COLUMN") || !strings.Contains(st, "TYPE character varying(40)") && !strings.Contains(st, "TYPE varchar(40)") {
				t.Fatalf("修改预览：%v", pv)
			}
			ok = owner.ok("POST", base+"/designer", map[string]any{"db": "app", "table": "items", "design": design, "execute": true})
			for _, r := range ok["results"].([]any) {
				if r.(map[string]any)["kind"] == "error" {
					t.Fatalf("修改表：%v", ok)
				}
			}
			var qtyDefault string
			_ = a.QueryRow(ctx, "SELECT column_default FROM information_schema.columns WHERE table_schema = 'app' AND table_name = 'items' AND column_name = 'qty'").Scan(&qtyDefault)
			if qtyDefault != "0" {
				t.Fatalf("新列默认值：%q", qtyDefault)
			}

			// 通用监控：分区元数据、指标、会话列表与取消（只限连接管理者）
			ms := owner.ok("GET", base+"/monitor", nil)
			if ms["generic"] != true || len(ms["sections"].([]any)) != 5 {
				t.Fatalf("监控分区：%v", ms)
			}
			if vms := viewer.ok("GET", base+"/monitor", nil); len(vms["sections"].([]any)) != 3 {
				t.Fatalf("只读成员看不到会话与慢查询：%v", vms)
			}
			vals := owner.ok("GET", base+"/monitor/status", nil)["data"].(map[string]any)["values"].(map[string]any)
			if vals["xact_commit"] == nil || vals["cache_hit_pct"] == nil {
				t.Fatalf("状态：%v", vals)
			}
			other2 := pt.admin(t, db)
			var pid int
			_ = other2.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid)
			go func() { _, _ = other2.Exec(ctx, "SELECT pg_sleep(20)") }()
			time.Sleep(300 * time.Millisecond)
			procs := owner.ok("GET", base+"/monitor/processes", nil)["data"].(map[string]any)["rows"].([]any)
			seen := false
			for _, p := range procs {
				seen = seen || fmt.Sprint(p.(map[string]any)["id"]) == strconv.Itoa(pid)
			}
			if !seen {
				t.Fatalf("会话列表里没有 %d", pid)
			}
			owner.ok("POST", base+"/monitor/action", map[string]any{"section": "processes", "action": "cancel", "id": strconv.Itoa(pid)})
			if code, _ := viewer.do("POST", base+"/monitor/action", map[string]any{"section": "processes", "action": "cancel", "id": "1"}); code != 403 {
				t.Fatalf("只读成员取消会话应 403：%d", code)
			}

			// 通用账号：只有连接管理者；预览里口令打码；执行后能看到角色与授权
			acc := owner.ok("GET", base+"/accounts", nil)
			if acc["info"].(map[string]any)["title"] != "角色" {
				t.Fatalf("账号页：%v", acc)
			}
			if code, _ := viewer.do("GET", base+"/accounts", nil); code != 403 {
				t.Fatalf("只读成员看账号应 403：%d", code)
			}
			role := fmt.Sprintf("lemi_h_%d", time.Now().UnixNano()%1e6)
			t.Cleanup(func() {
				for _, q := range []string{"DROP OWNED BY " + role, "DROP ROLE IF EXISTS " + role} {
					_, _ = a.Exec(context.Background(), q)
				}
			})
			plan := owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "readonly", "params": map[string]any{"user": role, "password": "Read-0nly-Passw0rd", "database": "app"}})
			if s := fmt.Sprint(plan["statements"]); strings.Contains(s, "Passw0rd") || strings.Contains(s, "SCRAM") || !strings.Contains(s, "******") {
				t.Fatalf("预览里口令要打码：%v", plan)
			}
			plan = owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "readonly", "execute": true,
				"params": map[string]any{"user": role, "password": "Read-0nly-Passw0rd", "database": "app"}})
			if plan["failed_at"].(float64) != -1 {
				t.Fatalf("建只读角色：%v", plan)
			}
			det := owner.ok("GET", base+"/accounts/detail?key="+url.QueryEscape(`{"user":"`+role+`"}`), nil)
			if !strings.Contains(fmt.Sprint(det["lines"]), "GRANT SELECT ON ALL") && !strings.Contains(fmt.Sprint(det["lines"]), "GRANT SELECT ON TABLE") {
				t.Fatalf("授权：%v", det)
			}
			// MySQL 专用的账号接口对 PostgreSQL 返回「不支持」
			if code, _ := owner.do("GET", base+"/users", nil); code != 400 {
				t.Fatalf("/users 应 400：%d", code)
			}

			// 整库导出：默认 COPY 格式；pg_copy=false 用 INSERT
			for _, c := range []struct {
				body map[string]any
				want string
			}{
				{map[string]any{"databases": []string{"app"}}, "FROM stdin;"},
				{map[string]any{"databases": []string{"app"}, "pg_copy": false}, "INSERT INTO"},
			} {
				dl := owner.ok("POST", base+"/dump/export", c.body)
				code, body := owner.raw("GET", dl["url"].(string), nil, "")
				if code != http.StatusOK || !strings.Contains(string(body), c.want) || !strings.Contains(string(body), "Lemi Dump SQL") {
					t.Fatalf("导出（%v）：%d %.300s", c.body, code, body)
				}
			}
			_ = io.EOF
		})
	}
}
