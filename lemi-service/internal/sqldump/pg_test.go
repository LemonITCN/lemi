package sqldump

// PostgreSQL 自研导出导入的真实服务器测试（docs/drivers/postgres.md §13）。
//   LEMI_TEST_PG=pg13=postgres://postgres:pw@127.0.0.1:55413/postgres,pg18=…
//   LEMI_TEST_PG_DOCKER=pg13=容器名,pg18=…：有它时额外跑与 pg_dump / psql 的交叉测试（在容器里执行）。
//   LEMI_TEST_PG_BIG=1000000：大表行数（默认 200000）。

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	pg "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
)

type pgTestServer struct {
	name, container string
	u               *url.URL
	major           int
}

func pgTestServers(t *testing.T) []*pgTestServer {
	spec := os.Getenv("LEMI_TEST_PG")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_PG，跳过 PostgreSQL 测试")
	}
	containers := map[string]string{}
	for _, kv := range strings.Split(os.Getenv("LEMI_TEST_PG_DOCKER"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
			containers[k] = v
		}
	}
	var out []*pgTestServer
	for _, kv := range strings.Split(spec, ",") {
		name, dsn, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			t.Fatalf("LEMI_TEST_PG 格式不对：%q", kv)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		s := &pgTestServer{name: name, u: u, container: containers[name]}
		c, err := pgx.Connect(context.Background(), u.String())
		if err != nil {
			t.Fatal(err)
		}
		var v string
		_ = c.QueryRow(context.Background(), "SHOW server_version_num").Scan(&v)
		n, _ := strconv.Atoi(v)
		s.major = n / 10000
		c.Close(context.Background())
		out = append(out, s)
	}
	return out
}

var pgDBSeq atomic.Int64

func (s *pgTestServer) admin(t testing.TB, db string) *pgx.Conn {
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

func (s *pgTestServer) tempDB(t testing.TB) string {
	t.Helper()
	name := fmt.Sprintf("lemi_d_%d_%d", time.Now().UnixNano()%1e9, pgDBSeq.Add(1))
	a := s.admin(t, "postgres")
	if _, err := a.Exec(context.Background(), "CREATE DATABASE "+name+" TEMPLATE template0 ENCODING 'UTF8'"); err != nil {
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

// conn 经 Lemi 的 PostgreSQL 驱动打开一条连接（导出导入器要用它的 PgConn）。
func (s *pgTestServer) conn(t testing.TB, db string) (*sql.Conn, *pg.Conn) {
	t.Helper()
	pw, _ := s.u.User.Password()
	port, _ := strconv.Atoi(s.u.Port())
	dc, err := (&pg.Driver{}).Open(context.Background(), &driver.ConnConfig{Params: map[string]any{"host": s.u.Hostname(), "port": port,
		"user": s.u.User.Username(), "password": pw, "database": db, "tls_mode": "disable"}, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	pc := dc.(*pg.Conn)
	t.Cleanup(func() { pc.Close() })
	c, err := pc.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, pc
}

func pgExec(t testing.TB, c *pgx.Conn, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := c.Exec(context.Background(), q); err != nil {
			t.Fatalf("%.300s：%v", q, err)
		}
	}
}

// pgFixture 建类型夹具（覆盖类型、约束、依赖顺序与各种对象）。
func pgFixture(t testing.TB, s *pgTestServer, db string) {
	a := s.admin(t, db)
	stmts := []string{
		`CREATE SCHEMA app`,
		`CREATE TYPE app.mood AS ENUM ('sad', 'ok', 'happy', 'it''s')`,
		`CREATE DOMAIN app.posint AS integer CHECK (VALUE > 0) DEFAULT 1`,
		`CREATE TYPE app.pair AS (a int, b text)`,
		`CREATE TYPE app.floatrange AS RANGE (subtype = float8, subtype_diff = float8mi)`,
		`CREATE SEQUENCE app.counter START 100 INCREMENT 5`,
		`SELECT nextval('app.counter'), nextval('app.counter')`,
		`CREATE FUNCTION app.slug(t text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT lower(regexp_replace(t, '\s+', '-', 'g')) $$`,
		`CREATE TABLE app."Types" (
			id bigint GENERATED ALWAYS AS IDENTITY (START WITH 10 INCREMENT BY 2) PRIMARY KEY,
			i2 smallint, i4 integer, i8 bigint, n numeric, n2 numeric(10,3), f4 real, f8 double precision, b boolean,
			c char(5), vc varchar(30), tx text, by bytea, d date, ts timestamp(6), tz timestamptz, tm time, ttz timetz, iv interval,
			j json, jb jsonb, x xml, u uuid, arr int[], tarr text[], r int4range, fr app.floatrange, pt point, poly polygon, ip inet, cid cidr, mac macaddr,
			bits bit(4), vb varbit(16), md app.mood, pi app.posint, pr app.pair, tsv tsvector, mon money,
			slug text GENERATED ALWAYS AS (app.slug(tx)) STORED,
			"select" text, "MixedCase" int, "quo""te" text)`,
		`COMMENT ON TABLE app."Types" IS '类型夹具 '' "x" */ --'`,
		`COMMENT ON COLUMN app."Types".tx IS '文本列'`,
		`CREATE TABLE app.parent (id serial PRIMARY KEY, name text NOT NULL DEFAULT 'p', partner int)`,
		`CREATE TABLE app.child (extra text) INHERITS (app.parent)`,
		`CREATE TABLE app.a (id int PRIMARY KEY, b_id int)`,
		`CREATE TABLE app.b (id int PRIMARY KEY, a_id int REFERENCES app.a(id) DEFERRABLE INITIALLY DEFERRED)`,
		`ALTER TABLE app.a ADD CONSTRAINT a_b_fk FOREIGN KEY (b_id) REFERENCES app.b(id) DEFERRABLE INITIALLY DEFERRED`,
		`CREATE TABLE app.events (id bigint, at date NOT NULL, payload jsonb, PRIMARY KEY (id, at)) PARTITION BY RANGE (at)`,
		`CREATE TABLE app.events_2025 PARTITION OF app.events FOR VALUES FROM ('2025-01-01') TO ('2026-01-01')`,
		`CREATE TABLE app.events_2026 PARTITION OF app.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`,
		`CREATE INDEX events_payload ON app.events USING gin (payload)`,
		`CREATE TABLE app.rooms (id int PRIMARY KEY, during tsrange, EXCLUDE USING gist (during WITH &&))`,
		`CREATE UNLOGGED TABLE app.scratch (k text PRIMARY KEY, v text) WITH (fillfactor = 70)`,
		`CREATE TABLE app.checks (id int PRIMARY KEY, v int)`,
		`INSERT INTO app.checks VALUES (1, -5)`,
		`ALTER TABLE app.checks ADD CONSTRAINT v_pos CHECK (v > 0) NOT VALID`,
		`CREATE TABLE app.nocols ()`,
		`INSERT INTO app.nocols DEFAULT VALUES`, `INSERT INTO app.nocols DEFAULT VALUES`,
		`CREATE INDEX types_lower ON app."Types" (lower(vc)) WHERE vc IS NOT NULL`,
		`CREATE INDEX types_inc ON app."Types" (i4) INCLUDE (i8)`,
		`CREATE FUNCTION app.parent_names() RETURNS SETOF app.parent LANGUAGE sql STABLE AS $$ SELECT * FROM app.parent $$`,
		`CREATE VIEW app.v_parent AS SELECT id, app.slug(name) AS s FROM app.parent`,
		`CREATE VIEW app.v_nested AS SELECT s FROM app.v_parent WHERE id > 0 WITH CASCADED CHECK OPTION`,
		`CREATE MATERIALIZED VIEW app.mv AS SELECT count(*) AS n FROM app.parent`,
		`CREATE UNIQUE INDEX mv_n ON app.mv (n)`,
		`CREATE FUNCTION app.touch() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN NEW.name := NEW.name || ''; RETURN NEW; END $f$`,
		`CREATE TRIGGER parent_touch BEFORE INSERT OR UPDATE ON app.parent FOR EACH ROW EXECUTE FUNCTION app.touch()`,
		`CREATE PROCEDURE app.noop(x int) LANGUAGE plpgsql AS $$ BEGIN PERFORM x; END $$`,
		`CREATE AGGREGATE app.textcat(text) (SFUNC = textcat, STYPE = text, INITCOND = '')`,
		`ALTER TABLE app.parent ENABLE ROW LEVEL SECURITY`,
		`CREATE POLICY all_rows ON app.parent FOR ALL TO PUBLIC USING (true) WITH CHECK (true)`,
		`INSERT INTO app.parent (name) VALUES ('Alpha One'), ('Beta  Two')`,
		`INSERT INTO app.child (name, extra) VALUES ('kid', 'x')`,
		`INSERT INTO app.a VALUES (1, NULL)`, `INSERT INTO app.b VALUES (1, 1)`, `UPDATE app.a SET b_id = 1`,
		`INSERT INTO app.events VALUES (1, '2025-05-01', '{"k": "v"}'), (2, '2026-02-03', NULL)`,
		`INSERT INTO app.rooms VALUES (1, '[2026-01-01 10:00, 2026-01-01 11:00)')`,
		`INSERT INTO app.scratch VALUES ('k', E'v\t\n\\')`,
		`REFRESH MATERIALIZED VIEW app.mv`,
		`CREATE SCHEMA other`,
		`CREATE TABLE other.ref (id int PRIMARY KEY, parent_id int REFERENCES app.parent(id))`,
		`INSERT INTO other.ref VALUES (1, 1)`,
	}
	if s.major >= 14 {
		stmts = append(stmts, `CREATE FUNCTION app.atomic_add(a int, b int) RETURNS int LANGUAGE sql IMMUTABLE BEGIN ATOMIC SELECT a + b; END`)
	}
	pgExec(t, a, stmts...)
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	rows := [][]any{
		{int16(-32768), int32(2147483647), int64(-9223372036854775808), "123456789012345678901234567890.123456789", "-0.001", float32(1.5e-45), "-0", true,
			"ab", "中文😀'\"\\%_", "line1\nline2\r\n\ttab \\N \\. end", all, "0044-03-15 BC", "infinity", "2026-12-02 02:11:12.5+00", "24:00:00", "10:00:00+08",
			"-1 year +2 mons -3 days 04:05:06.7", `{"b":1,  "a":[1,2]}`, `{"a": [1, {"x": null}], "b": "é"}`, "<a>1</a>", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
			"{1,NULL,3}", `{"a,b","c\"d",NULL,"NULL",""}`, "[1,10)", "[1.5,2.5]", "(1.5,-2)", "((0,0),(1,1),(1,0))", "192.168.0.1/24", "10.0.0.0/8",
			"08:00:2b:01:02:03", "1010", "101", "it's", 7, "(1,\"x y\")", "'a':1 'b':2", "1234.56", "Hello   World", "s", 3, "q"},
		{nil, nil, nil, "NaN", nil, "NaN", "Infinity", false, "", "", "", []byte{}, "-infinity", "-infinity", "infinity", nil, nil, nil, "null", "[]", "",
			nil, "{}", "{}", "empty", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil},
		{int16(0), int32(0), int64(0), "0", "1.5", "-Infinity", "-1.7976931348623157e+308", nil, "x", "x", strings.Repeat("长文本", 30000), []byte("\\x00"),
			"2026-02-28", "2026-12-31 23:59:59.999999", "1970-01-01 00:00:00+00", "00:00:00", "23:59:59-05:30", "0", "1", "1", "<x/>", nil,
			"{-1}", `{"\\"}`, "(,)", "(,0]", "(0,0)", "((1,2))", "::1", "::/0", "ff:ff:ff:ff:ff:ff", "0000", "", "sad", 1, nil, "", "-0.01", nil, nil, nil, nil},
	}
	cols := `i2, i4, i8, n, n2, f4, f8, b, c, vc, tx, by, d, ts, tz, tm, ttz, iv, j, jb, x, u, arr, tarr, r, fr, pt, poly, ip, cid, mac, bits, vb, md, pi, pr, tsv, mon, tx2, "select", "MixedCase", "quo""te"`
	cols = strings.Replace(cols, "tx2, ", "", 1)
	for _, r := range rows {
		vals := r[:len(r)-1]
		_ = vals
		marks := make([]string, 0, len(r))
		args := make([]any, 0, len(r))
		for i, v := range r {
			if i == 38 { // tx2 不存在：跳过
				continue
			}
			args = append(args, v)
			marks = append(marks, "$"+strconv.Itoa(len(args)))
		}
		if _, err := a.Exec(context.Background(), `INSERT INTO app."Types" (`+cols+`) VALUES (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
			t.Fatalf("插入夹具：%v", err)
		}
	}
}

// pgTables 一个模式里有数据的表（普通表与叶子分区）。
func pgTables(t testing.TB, c *pgx.Conn, schema string) []string {
	rows, err := c.Query(context.Background(), `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind = 'r' ORDER BY c.relname`, schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

// compareDBs 逐表比较行数与内容哈希、表结构 DDL、视图、函数、序列值。
func pgCompareDBs(t *testing.T, s *pgTestServer, srcDB, dstDB string, schemas map[string]string) {
	t.Helper()
	ctx := context.Background()
	srcConn, srcPC := s.conn(t, srcDB)
	dstConn, dstPC := s.conn(t, dstDB)
	srcAdmin, dstAdmin := s.admin(t, srcDB), s.admin(t, dstDB)
	for from, to := range schemas {
		st, dt := pgTables(t, srcAdmin, from), pgTables(t, dstAdmin, to)
		if strings.Join(st, ",") != strings.Join(dt, ",") {
			t.Fatalf("模式 %s 的表不一致：%v / %v", from, st, dt)
		}
		for _, tb := range st {
			r1, h1, err := TableChecksum(ctx, srcConn, Postgres, from, tb)
			if err != nil {
				t.Fatal(err)
			}
			r2, h2, err := TableChecksum(ctx, dstConn, Postgres, to, tb)
			if err != nil {
				t.Fatal(err)
			}
			if r1 != r2 || h1 != h2 {
				t.Errorf("表 %s.%s：%d %s / %d %s", from, tb, r1, h1, r2, h2)
				if from == to {
					pgDiffRows(t, s, srcDB, dstDB, from, tb)
				}
			}
			t1, err := srcPC.Table(ctx, from, tb)
			if err != nil {
				t.Fatal(err)
			}
			t2, err := dstPC.Table(ctx, to, tb)
			if err != nil {
				t.Fatal(err)
			}
			d1 := strings.ReplaceAll(t1.DDL, `"`+from+`"`, `"`+to+`"`)
			if from != to {
				d1 = strings.ReplaceAll(d1, from+".", to+".")
			}
			if d1 != t2.DDL {
				t.Errorf("表 %s 的结构不一致：\n%s\n----\n%s", tb, t1.DDL, t2.DDL)
			}
		}
		q := `SELECT string_agg(x, E'\n' ORDER BY x) FROM (
			SELECT 'view ' || c.relname || ' ' || pg_get_viewdef(c.oid, true) AS x FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind IN ('v', 'm')
			UNION ALL SELECT 'func ' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ') ' || md5(COALESCE(p.prosrc, '')) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1
			UNION ALL SELECT 'seq ' || sequencename || ' ' || COALESCE(last_value::text, 'null') FROM pg_sequences WHERE schemaname = $1
			UNION ALL SELECT 'trig ' || t.tgname || ' ' || t.tgenabled FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND NOT t.tgisinternal
			UNION ALL SELECT 'type ' || t.typname FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = $1 AND t.typtype IN ('e', 'd', 'r', 'c')
			UNION ALL SELECT 'policy ' || polname FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1
		) z`
		var a1, a2 sql.NullString
		_ = srcAdmin.QueryRow(ctx, q, from).Scan(&a1)
		_ = dstAdmin.QueryRow(ctx, q, to).Scan(&a2)
		x1 := strings.ReplaceAll(a1.String, from+".", to+".")
		if x1 != a2.String {
			t.Errorf("模式 %s 的对象不一致：\n%s\n----\n%s", from, a1.String, a2.String)
		}
	}
}

func pgExportTo(t *testing.T, c *sql.Conn, opts ExportOptions) ([]byte, *Manifest) {
	t.Helper()
	var buf bytes.Buffer
	opts.Dialect = Postgres
	if opts.Now == nil {
		opts.Now = time.Now
	}
	m, err := Export(context.Background(), c, &buf, opts)
	if err != nil {
		t.Fatalf("导出：%v", err)
	}
	if dir := os.Getenv("LEMI_TEST_DUMP_DIR"); dir != "" {
		_ = os.WriteFile(fmt.Sprintf("%s/pg-%d.sql", dir, time.Now().UnixNano()), buf.Bytes(), 0o644)
	}
	return buf.Bytes(), m
}

func pgImportInto(t *testing.T, c *sql.Conn, data []byte, opts ImportOptions) *ImportResult {
	t.Helper()
	opts.Dialect = Postgres
	res, err := Import(context.Background(), c, bytes.NewReader(data), opts)
	if err != nil {
		t.Fatalf("导入：%v\n%+v", err, res)
	}
	return res
}

func TestPGExportImportRoundTrip(t *testing.T) {
	for _, s := range pgTestServers(t) {
		t.Run(s.name, func(t *testing.T) {
			src := s.tempDB(t)
			pgFixture(t, s, src)
			sc, _ := s.conn(t, src)
			for _, mode := range []struct {
				name string
				opts ExportOptions
			}{
				{"insert", ExportOptions{Databases: []string{"app", "other"}}},
				{"extended", ExportOptions{Databases: []string{"app", "other"}, ExtendedInsert: true, MaxStatementBytes: 4096}},
				{"copy", ExportOptions{Databases: []string{"app", "other"}, PGCopy: true}},
			} {
				t.Run(mode.name, func(t *testing.T) {
					data, man := pgExportTo(t, sc, mode.opts)
					if !bytes.HasPrefix(data, []byte("/*\n Lemi Dump SQL")) || !bytes.Contains(data, []byte(endMarkerPrefix)) {
						t.Fatalf("文件头尾不对：%.200s", data)
					}
					// 清单里的哈希与 TableChecksum 一致
					for _, d := range man.Databases {
						for _, tm := range d.Tables {
							rows, h, err := TableChecksum(context.Background(), sc, Postgres, d.Name, tm.Name)
							if err != nil || rows != tm.Rows || h != tm.Hash {
								t.Fatalf("%s.%s：清单 %d %s，实际 %d %s %v", d.Name, tm.Name, tm.Rows, tm.Hash, rows, h, err)
							}
						}
					}
					dst := s.tempDB(t)
					dc, _ := s.conn(t, dst)
					res := pgImportInto(t, dc, data, ImportOptions{})
					if res.Format != "lemi" || !res.Complete || res.Errors != 0 {
						t.Fatalf("%+v", res)
					}
					pgCompareDBs(t, s, src, dst, map[string]string{"app": "app", "other": "other"})
					// 同一个文件再导一次（DROP … IF EXISTS 生效）
					pgImportInto(t, dc, data, ImportOptions{})
					pgCompareDBs(t, s, src, dst, map[string]string{"app": "app", "other": "other"})
				})
			}
		})
	}
}

func TestPGSchemaMapAndSingleSchema(t *testing.T) {
	for _, s := range pgTestServers(t) {
		t.Run(s.name, func(t *testing.T) {
			src := s.tempDB(t)
			a := s.admin(t, src)
			pgExec(t, a, `CREATE SCHEMA app`, `CREATE TABLE app.t (id serial PRIMARY KEY, v text)`, `CREATE VIEW app.v AS SELECT v FROM app.t`,
				`INSERT INTO app.t (v) VALUES ('a'), ('b')`)
			sc, _ := s.conn(t, src)
			// 多模式格式（CreateDatabase）：映射到 app2
			data, _ := pgExportTo(t, sc, ExportOptions{Databases: []string{"app"}, CreateDatabase: true})
			dst := s.tempDB(t)
			dc, _ := s.conn(t, dst)
			pgImportInto(t, dc, data, ImportOptions{DatabaseMap: map[string]string{"app": "app2"}})
			pgCompareDBs(t, s, src, dst, map[string]string{"app": "app2"})
			// 单模式格式：没有 CREATE SCHEMA，导入到目标模式
			data, _ = pgExportTo(t, sc, ExportOptions{Databases: []string{"app"}})
			if bytes.Contains(data, []byte("CREATE SCHEMA")) {
				t.Fatal("单模式导出不应写 CREATE SCHEMA")
			}
			pgExec(t, s.admin(t, dst), `CREATE SCHEMA app3`)
			pgImportInto(t, dc, data, ImportOptions{TargetDatabase: "app3"})
			pgCompareDBs(t, s, src, dst, map[string]string{"app": "app3"})
			// 只导部分表
			data, man := pgExportTo(t, sc, ExportOptions{Databases: []string{"app"}, Tables: []string{"t"}, PGCopy: true})
			if len(man.Databases[0].Tables) != 1 || bytes.Contains(data, []byte("View structure")) {
				t.Fatalf("只导部分表：%+v", man)
			}
		})
	}
}

func TestPGRandomTables(t *testing.T) {
	seed := time.Now().UnixNano()
	if v := os.Getenv("LEMI_TEST_SEED"); v != "" {
		seed, _ = strconv.ParseInt(v, 10, 64)
	}
	t.Logf("随机种子 %d（LEMI_TEST_SEED 复现）", seed)
	types := []struct {
		typ string
		gen func(r *rand.Rand) string
	}{
		{"integer", func(r *rand.Rand) string { return strconv.Itoa(r.Intn(1<<31) - 1<<30) }},
		{"bigint", func(r *rand.Rand) string { return strconv.FormatInt(r.Int63()-r.Int63(), 10) }},
		{"numeric(38,10)", func(r *rand.Rand) string { return fmt.Sprintf("%d.%010d", r.Int63()%1e15, r.Int63()%1e10) }},
		{"double precision", func(r *rand.Rand) string { return strconv.FormatFloat(r.NormFloat64()*1e10, 'g', -1, 64) }},
		{"real", func(r *rand.Rand) string { return strconv.FormatFloat(float64(float32(r.NormFloat64())), 'g', -1, 32) }},
		{"text", func(r *rand.Rand) string { return pgRandText(r, 50) }},
		{"varchar(40)", func(r *rand.Rand) string { return pgRandText(r, 40) }},
		{"bytea", func(r *rand.Rand) string {
			b := make([]byte, r.Intn(64))
			r.Read(b)
			return fmt.Sprintf("\\x%x", b)
		}},
		{"boolean", func(r *rand.Rand) string { return strconv.FormatBool(r.Intn(2) == 0) }},
		{"timestamptz", func(r *rand.Rand) string {
			return time.Unix(r.Int63n(4e9), int64(r.Intn(1e6))*1000).UTC().Format("2006-01-02 15:04:05.999999Z07:00")
		}},
		{"date", func(r *rand.Rand) string { return time.Unix(r.Int63n(4e9), 0).UTC().Format("2006-01-02") }},
		{"jsonb", func(r *rand.Rand) string { return fmt.Sprintf(`{"k": %d, "s": %q}`, r.Intn(100), pgRandText(r, 10)) }},
		{"text[]", func(r *rand.Rand) string {
			return `{"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(pgRandText(r, 5)) + `",NULL}`
		}},
		{"uuid", func(r *rand.Rand) string {
			return fmt.Sprintf("%08x-%04x-4%03x-a%03x-%012x", r.Uint32(), r.Intn(1<<16), r.Intn(1<<12), r.Intn(1<<12), r.Int63()&(1<<48-1))
		}},
		{"interval", func(r *rand.Rand) string {
			return fmt.Sprintf("%d days %d:%02d:%02d", r.Intn(1000)-500, r.Intn(24), r.Intn(60), r.Intn(60))
		}},
	}
	for _, s := range pgTestServers(t) {
		t.Run(s.name, func(t *testing.T) {
			r := rand.New(rand.NewSource(seed))
			src := s.tempDB(t)
			a := s.admin(t, src)
			for ti := 0; ti < 6; ti++ {
				n := 2 + r.Intn(8)
				var defs, names []string
				var gens []func(*rand.Rand) string
				for ci := 0; ci < n; ci++ {
					ty := types[r.Intn(len(types))]
					name := fmt.Sprintf("c%d", ci)
					if r.Intn(5) == 0 {
						name = fmt.Sprintf("C %d\"x", ci)
					}
					defs = append(defs, pg.QuoteIdent(name)+" "+ty.typ)
					names = append(names, pg.QuoteIdent(name))
					gens = append(gens, ty.gen)
				}
				tname := fmt.Sprintf("rt_%d", ti)
				pk := ""
				if r.Intn(2) == 0 {
					pk = ", id serial PRIMARY KEY"
				}
				pgExec(t, a, "CREATE TABLE public."+tname+" ("+strings.Join(defs, ", ")+pk+")")
				rows := r.Intn(300)
				for i := 0; i < rows; i++ {
					args := make([]any, len(gens))
					marks := make([]string, len(gens))
					for ci, g := range gens {
						marks[ci] = "$" + strconv.Itoa(ci+1)
						if r.Intn(8) == 0 {
							args[ci] = nil
						} else {
							args[ci] = g(r)
						}
					}
					if _, err := a.Exec(context.Background(), "INSERT INTO public."+tname+" ("+strings.Join(names, ", ")+") VALUES ("+strings.Join(marks, ", ")+")", args...); err != nil {
						t.Fatal(err)
					}
				}
			}
			sc, _ := s.conn(t, src)
			for _, copyMode := range []bool{false, true} {
				data, _ := pgExportTo(t, sc, ExportOptions{Databases: []string{"public"}, PGCopy: copyMode, ExtendedInsert: !copyMode})
				dst := s.tempDB(t)
				dc, _ := s.conn(t, dst)
				pgImportInto(t, dc, data, ImportOptions{})
				pgCompareDBs(t, s, src, dst, map[string]string{"public": "public"})
			}
		})
	}
}

func pgRandText(r *rand.Rand, max int) string {
	pool := []rune("abcXYZ019 \t\n\\'\"%_;$中文😀é​-")
	n := r.Intn(max + 1)
	out := make([]rune, n)
	for i := range out {
		out[i] = pool[r.Intn(len(pool))]
	}
	return string(out)
}

func TestPGBigTable(t *testing.T) {
	n := 200000
	if v := os.Getenv("LEMI_TEST_PG_BIG"); v != "" {
		n, _ = strconv.Atoi(v)
	}
	for _, s := range pgTestServers(t) {
		t.Run(s.name, func(t *testing.T) {
			src := s.tempDB(t)
			pgExec(t, s.admin(t, src), `CREATE TABLE big (id bigint PRIMARY KEY, v text, d timestamptz, j jsonb)`,
				fmt.Sprintf(`INSERT INTO big SELECT g, md5(g::text) || E'\t\n', '2026-01-01'::timestamptz + g * interval '1 second', jsonb_build_object('g', g) FROM generate_series(1, %d) g`, n))
			sc, _ := s.conn(t, src)
			for _, copyMode := range []bool{true, false} {
				dir := t.TempDir()
				f, err := os.Create(dir + "/big.sql")
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				m, err := Export(context.Background(), sc, f, ExportOptions{Dialect: Postgres, Databases: []string{"public"}, PGCopy: copyMode, ExtendedInsert: true, Now: time.Now})
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("导出 %d 行（COPY=%v）%v，%d 字节", n, copyMode, time.Since(start), m.Bytes)
				dst := s.tempDB(t)
				dc, _ := s.conn(t, dst)
				rf, _ := os.Open(dir + "/big.sql")
				start = time.Now()
				res, err := Import(context.Background(), dc, rf, ImportOptions{Dialect: Postgres})
				rf.Close()
				if err != nil {
					t.Fatalf("%v %+v", err, res)
				}
				t.Logf("导入 %v，%d 条语句", time.Since(start), res.Statements)
				pgCompareDBs(t, s, src, dst, map[string]string{"public": "public"})
			}
		})
	}
}

func TestPGImportBehaviour(t *testing.T) {
	for _, s := range pgTestServers(t) {
		t.Run(s.name, func(t *testing.T) {
			ctx := context.Background()
			db := s.tempDB(t)
			pgExec(t, s.admin(t, db), `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
			c, _ := s.conn(t, db)
			count := func(q string) int {
				var n int
				if err := c.QueryRowContext(ctx, q).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			// 出错即停：出错之前的语句保留（等同逐条自动提交），之后的不执行
			file := "CREATE TABLE t (id int PRIMARY KEY);\nINSERT INTO t VALUES (1);\nINSERT INTO t VALUES (1);\nINSERT INTO t VALUES (3);\n"
			res, err := Import(ctx, c, strings.NewReader(file), ImportOptions{Dialect: Postgres})
			var sf *stmtFailure
			if !errors.As(err, &sf) || sf.e.Index != 3 || sf.e.Line != 3 {
				t.Fatalf("应停在第 3 条：%v %+v", err, res)
			}
			if count("SELECT count(*) FROM t") != 1 {
				t.Fatal("出错之前的语句应已提交，之后的不执行")
			}
			// 跳过并记录：坏语句跳过，其余照常（包括文件自己的事务里）
			file = "BEGIN;\nINSERT INTO t VALUES (1);\nINSERT INTO t VALUES (4);\nCOMMIT;\nINSERT INTO nope VALUES (1);\nINSERT INTO t VALUES (5);\n"
			res, err = Import(ctx, c, strings.NewReader(file), ImportOptions{Dialect: Postgres, ContinueOnError: true})
			if err != nil || res.Errors != 2 || count("SELECT count(*) FROM t") != 3 {
				t.Fatalf("%v %+v", err, res)
			}
			// 扩展：已有的跳过，没有的报错；COMMENT ON EXTENSION 跳过；元命令跳过；COPY PROGRAM 拒绝
			file = "\\restrict abc\nCREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;\nCOMMENT ON EXTENSION pg_trgm IS 'x';\nCREATE EXTENSION hstore;\nCOPY t FROM PROGRAM 'id';\n" +
				"COPY t (id) FROM stdin;\n10\n11\n\\.\n\\unrestrict abc\n"
			res, err = Import(ctx, c, strings.NewReader(file), ImportOptions{Dialect: Postgres, ContinueOnError: true})
			if err != nil || res.Errors != 2 || res.Skipped < 4 || count("SELECT count(*) FROM t WHERE id >= 10") != 2 {
				t.Fatalf("%v %+v", err, res)
			}
			// 截断的 Lemi 文件：报不完整
			data, man := pgExportTo(t, c, ExportOptions{Databases: []string{"public"}, PGCopy: true})
			if len(man.Warnings) != 0 {
				t.Fatalf("没有大对象时不应有警告：%v", man.Warnings)
			}
			cut := data[:bytes.LastIndex(data, []byte("\\."))]
			db2 := s.tempDB(t)
			pgExec(t, s.admin(t, db2), `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
			c2, _ := s.conn(t, db2)
			if _, err := Import(ctx, c2, bytes.NewReader(cut), ImportOptions{Dialect: Postgres}); !errors.Is(err, ErrIncomplete) {
				t.Fatalf("截断文件应报不完整：%v", err)
			}
			cut = data[:bytes.LastIndex(data, []byte(endMarkerPrefix))]
			if _, err := Import(ctx, c2, bytes.NewReader(cut), ImportOptions{Dialect: Postgres}); !errors.Is(err, ErrIncomplete) {
				t.Fatalf("没有结束标记应报不完整：%v", err)
			}
			// \connect 停止
			if _, err := Import(ctx, c2, strings.NewReader("\\connect other\nSELECT 1;\n"), ImportOptions{Dialect: Postgres, ContinueOnError: true}); err == nil {
				t.Fatal("\\connect 应报错")
			}
			// 大对象不导出，写进警告
			pgExec(t, s.admin(t, db), "SELECT lo_create(0)")
			if _, man := pgExportTo(t, c, ExportOptions{Databases: []string{"public"}, PGCopy: true}); len(man.Warnings) != 1 || !strings.Contains(man.Warnings[0], "大对象") {
				t.Fatalf("应警告大对象：%v", man.Warnings)
			}
			// 取消
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := Import(cctx, c2, strings.NewReader("SELECT 1;\n"), ImportOptions{Dialect: Postgres}); err == nil {
				t.Fatal("取消后应报错")
			}
		})
	}
}

// 与官方客户端交叉：pg_dump 的 plain 文件用我们的导入器导入；我们的文件用 psql 导入。
func TestPGCrossOfficial(t *testing.T) {
	for _, s := range pgTestServers(t) {
		if s.container == "" {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			src := s.tempDB(t)
			pgFixture(t, s, src)
			user := s.u.User.Username()
			out, err := exec.Command("docker", "exec", s.container, "pg_dump", "-U", user, "-d", src, "--no-owner", "--no-privileges").Output()
			if err != nil {
				t.Fatalf("pg_dump：%v", err)
			}
			dst := s.tempDB(t)
			dc, _ := s.conn(t, dst)
			res := pgImportInto(t, dc, out, ImportOptions{})
			if res.Format != "pg_dump" || !res.Complete {
				t.Fatalf("%+v", res)
			}
			pgCompareChecksums(t, s, src, dst, []string{"app", "other"})
			// 我们的文件（COPY 与 INSERT）用 psql 导入
			sc, _ := s.conn(t, src)
			for _, copyMode := range []bool{true, false} {
				data, _ := pgExportTo(t, sc, ExportOptions{Databases: []string{"app", "other"}, PGCopy: copyMode})
				dst2 := s.tempDB(t)
				cmd := exec.Command("docker", "exec", "-i", s.container, "psql", "-U", user, "-d", dst2, "-v", "ON_ERROR_STOP=1", "-q", "-X")
				cmd.Stdin = bytes.NewReader(data)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("psql 导入失败：%v\n%s", err, out)
				}
				pgCompareDBs(t, s, src, dst2, map[string]string{"app": "app", "other": "other"})
			}
		})
	}
}

func pgCompareChecksums(t *testing.T, s *pgTestServer, srcDB, dstDB string, schemas []string) {
	t.Helper()
	ctx := context.Background()
	srcConn, _ := s.conn(t, srcDB)
	dstConn, _ := s.conn(t, dstDB)
	for _, sch := range schemas {
		tables := pgTables(t, s.admin(t, srcDB), sch)
		sort.Strings(tables)
		for _, tb := range tables {
			if tb == "nocols" {
				continue // pg_dump 不导出零列表的行（COPY 输出是空行，pg_dump 写不出来）
			}
			r1, h1, err := TableChecksum(ctx, srcConn, Postgres, sch, tb)
			if err != nil {
				t.Fatal(err)
			}
			r2, h2, err := TableChecksum(ctx, dstConn, Postgres, sch, tb)
			if err != nil {
				t.Fatalf("%s.%s：%v", sch, tb, err)
			}
			if r1 != r2 || h1 != h2 {
				t.Errorf("%s.%s：%d %s / %d %s", sch, tb, r1, h1, r2, h2)
				pgDiffRows(t, s, srcDB, dstDB, sch, tb)
			}
		}
	}
}

// pgDiffRows 输出两边按文本排序后不同的行（排查用）。
func pgDiffRows(t *testing.T, s *pgTestServer, srcDB, dstDB, sch, tb string) {
	dump := func(db string) []string {
		c := s.admin(t, db)
		for _, q := range pgSessionSettings {
			_, _ = c.Exec(context.Background(), q)
		}
		var buf bytes.Buffer
		if _, err := c.PgConn().CopyTo(context.Background(), &buf, "COPY "+pg.QuoteIdent(sch)+"."+pg.QuoteIdent(tb)+" TO STDOUT"); err != nil {
			t.Logf("COPY：%v", err)
		}
		lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
		sort.Strings(lines)
		return lines
	}
	a, b := dump(srcDB), dump(dstDB)
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			fx, fy := strings.Split(x, "\t"), strings.Split(y, "\t")
			for j := 0; j < len(fx) && j < len(fy); j++ {
				if fx[j] != fy[j] {
					t.Logf("第 %d 行第 %d 列：%.200q / %.200q", i, j, fx[j], fy[j])
				}
			}
		}
	}
}
