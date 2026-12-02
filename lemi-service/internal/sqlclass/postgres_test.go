package sqlclass

import (
	"reflect"
	"testing"
)

func TestClassifyPostgresKinds(t *testing.T) {
	cases := []struct {
		sql     string
		kind    Kind
		kw      string
		rows    bool
		roOK    bool
		danger  bool
		forbid  bool
		comment string
	}{
		{sql: "SELECT 1", kind: Read, kw: "SELECT", rows: true, roOK: true},
		{sql: "  (SELECT 1) UNION SELECT 2", kind: Read, kw: "SELECT", rows: true, roOK: true},
		{sql: "TABLE users", kind: Read, kw: "TABLE", rows: true, roOK: true},
		{sql: "VALUES (1), (2)", kind: Read, kw: "VALUES", rows: true, roOK: true},
		{sql: "SHOW search_path", kind: Read, kw: "SHOW", rows: true, roOK: true},
		{sql: "WITH a AS (SELECT 1) SELECT * FROM a", kind: Read, kw: "WITH", rows: true, roOK: true},
		{sql: "WITH d AS (DELETE FROM t RETURNING *) SELECT count(*) FROM d", kind: DML, kw: "DELETE", rows: true},
		{sql: "WITH x AS (SELECT * FROM t FOR UPDATE) SELECT * FROM x", kind: Read, kw: "WITH", rows: true, roOK: true},
		{sql: "WITH s AS (SELECT 1) INSERT INTO t SELECT * FROM s", kind: DML, kw: "INSERT"},
		{sql: "SELECT * INTO newtab FROM t", kind: DDL, kw: "SELECT"},
		{sql: "SELECT a FROM t WHERE b IN (SELECT c INTO x FROM y)", kind: Read, kw: "SELECT", rows: true, roOK: true, comment: "括号里的 INTO 不算"},
		{sql: "EXPLAIN SELECT 1", kind: Read, kw: "EXPLAIN", rows: true, roOK: true},
		{sql: "EXPLAIN (FORMAT JSON) DELETE FROM t", kind: Read, kw: "EXPLAIN", rows: true, roOK: true},
		{sql: "EXPLAIN ANALYZE DELETE FROM t WHERE id = 1", kind: DML, kw: "EXPLAIN", rows: true},
		{sql: "EXPLAIN (ANALYZE, BUFFERS) UPDATE t SET a = 1 WHERE id = 2", kind: DML, kw: "EXPLAIN", rows: true},
		{sql: "EXPLAIN (ANALYZE false) UPDATE t SET a = 1 WHERE id = 2", kind: Read, kw: "EXPLAIN", rows: true, roOK: true},
		{sql: "EXPLAIN ANALYZE SELECT 1", kind: Read, kw: "EXPLAIN", rows: true, roOK: true},
		{sql: "INSERT INTO t VALUES (1)", kind: DML, kw: "INSERT"},
		{sql: "INSERT INTO t VALUES (1) RETURNING id", kind: DML, kw: "INSERT", rows: true},
		{sql: "INSERT INTO t VALUES (1) ON CONFLICT (id) DO UPDATE SET a = 2", kind: DML, kw: "INSERT"},
		{sql: "UPDATE t SET a = 1", kind: DML, kw: "UPDATE", danger: true},
		{sql: "DELETE FROM t", kind: DML, kw: "DELETE", danger: true},
		{sql: "MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", kind: DML, kw: "MERGE"},
		{sql: "COPY t FROM STDIN", kind: DML, kw: "COPY"},
		{sql: "COPY (SELECT 1) TO STDOUT", kind: Read, kw: "COPY", roOK: true},
		{sql: "COPY t TO '/tmp/x.csv'", kind: Admin, kw: "COPY", forbid: true, danger: true},
		{sql: "COPY t FROM PROGRAM 'curl evil'", kind: DML, kw: "COPY", forbid: true, danger: true},
		{sql: "copy t (a, b) to program 'cat > /tmp/x'", kind: Admin, kw: "COPY", forbid: true, danger: true},
		{sql: "CREATE TABLE t (id int)", kind: DDL, kw: "CREATE"},
		{sql: "CREATE EXTENSION dblink", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "create extension if not exists pg_trgm", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "CREATE TRUSTED LANGUAGE plx", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "CREATE ROLE bob LOGIN", kind: Admin, kw: "CREATE"},
		{sql: "CREATE FUNCTION f() RETURNS int LANGUAGE plpython3u AS $$ import os $$", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "CREATE OR REPLACE FUNCTION f() RETURNS int AS 'lib', 'sym' LANGUAGE 'c'", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT pg_read_file('/etc/passwd') $$", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$BEGIN RETURN 1; END$$", kind: DDL, kw: "CREATE"},
		{sql: "CREATE FOREIGN TABLE f (a text) SERVER files OPTIONS (filename '/etc/passwd')", kind: DDL, kw: "CREATE", forbid: true, danger: true},
		{sql: "ALTER FOREIGN TABLE f OPTIONS (SET program 'id')", kind: DDL, kw: "ALTER", forbid: true, danger: true},
		{sql: "ALTER SYSTEM SET work_mem = '1GB'", kind: DDL, kw: "ALTER", forbid: true, danger: true},
		{sql: "ALTER TABLE t ADD COLUMN c int", kind: DDL, kw: "ALTER"},
		{sql: "ALTER ROLE bob PASSWORD NULL", kind: Admin, kw: "ALTER"},
		{sql: "DROP TABLE t", kind: DDL, kw: "DROP", danger: true},
		{sql: "DROP ROLE bob", kind: Admin, kw: "DROP", danger: true},
		{sql: "TRUNCATE t", kind: DDL, kw: "TRUNCATE", danger: true},
		{sql: "GRANT SELECT ON t TO bob", kind: DDL, kw: "GRANT"},
		{sql: "COMMENT ON TABLE t IS 'x'", kind: DDL, kw: "COMMENT"},
		{sql: "REFRESH MATERIALIZED VIEW mv", kind: DDL, kw: "REFRESH"},
		{sql: "VACUUM ANALYZE t", kind: Admin, kw: "VACUUM"},
		{sql: "ANALYZE t", kind: Admin, kw: "ANALYZE"},
		{sql: "CHECKPOINT", kind: Admin, kw: "CHECKPOINT"},
		{sql: "LISTEN ch", kind: Admin, kw: "LISTEN"},
		{sql: "LOAD 'auto_explain'", kind: Admin, kw: "LOAD", forbid: true, danger: true},
		{sql: "BEGIN", kind: Tx, kw: "BEGIN", roOK: true},
		{sql: "BEGIN ISOLATION LEVEL SERIALIZABLE", kind: Tx, kw: "BEGIN", roOK: true},
		{sql: "START TRANSACTION READ ONLY", kind: Tx, kw: "START", roOK: true},
		{sql: "COMMIT", kind: Tx, kw: "COMMIT", roOK: true},
		{sql: "END", kind: Tx, kw: "END", roOK: true},
		{sql: "ABORT", kind: Tx, kw: "ROLLBACK", roOK: true},
		{sql: "ROLLBACK TO SAVEPOINT a", kind: Tx, kw: "ROLLBACK", roOK: true},
		{sql: "PREPARE TRANSACTION 'x'", kind: Tx, kw: "PREPARE", roOK: true},
		{sql: "SET search_path = app, public", kind: Session, kw: "SET", roOK: true},
		{sql: "SET LOCAL statement_timeout = '5s'", kind: Session, kw: "SET", roOK: true},
		{sql: "RESET ALL", kind: Session, kw: "RESET", roOK: true},
		{sql: "SET ROLE postgres", kind: Admin, kw: "SET"},
		{sql: "SET SESSION AUTHORIZATION alice", kind: Admin, kw: "SET"},
		{sql: "SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE", kind: Admin, kw: "SET"},
		{sql: "SET TRANSACTION READ WRITE", kind: Admin, kw: "SET"},
		{sql: "SET transaction_read_only = off", kind: Admin, kw: "SET"},
		{sql: "SET default_transaction_read_only TO 'false'", kind: Admin, kw: "SET"},
		{sql: "SET default_transaction_read_only = on", kind: Session, kw: "SET", roOK: true},
		{sql: "SELECT pg_terminate_backend(123)", kind: Admin, kw: "SELECT", rows: true},
		{sql: "SELECT nextval('s')", kind: DML, kw: "SELECT", rows: true},
		{sql: "SELECT pg_read_file('/etc/passwd')", kind: Admin, kw: "SELECT", rows: true, forbid: true, danger: true},
		{sql: "SELECT * FROM pg_catalog.pg_ls_dir('.')", kind: Admin, kw: "SELECT", rows: true, forbid: true, danger: true},
		{sql: "SELECT lo_import('/etc/hosts')", kind: Admin, kw: "SELECT", rows: true, forbid: true, danger: true},
		{sql: "SELECT dblink_exec('dbname=x', 'DELETE FROM t')", kind: Admin, kw: "SELECT", rows: true, forbid: true, danger: true},
		{sql: "SELECT query_to_xml('select pg_read_file(''/etc/passwd'')', true, true, '')", kind: Admin, kw: "SELECT", rows: true, forbid: true, danger: true},
		{sql: "SELECT 'pg_read_file(x)' AS doc", kind: Read, kw: "SELECT", rows: true, roOK: true, comment: "普通字符串数据不检查"},
		{sql: "INSERT INTO docs VALUES ('call pg_read_file(path)')", kind: DML, kw: "INSERT"},
		{sql: "DO $$ BEGIN PERFORM pg_read_file('x'); END $$", kind: Call, kw: "DO", forbid: true, danger: true},
		{sql: "DO $$ BEGIN RAISE NOTICE 'hi'; END $$", kind: Call, kw: "DO"},
		{sql: "CALL p(1)", kind: Call, kw: "CALL", rows: true},
		{sql: "EXECUTE stmt(1)", kind: Call, kw: "EXECUTE", rows: true},
		{sql: "FETCH 10 FROM c", kind: Read, kw: "FETCH", rows: true, roOK: true},
		{sql: "\\d users", kind: Other, kw: "\\"},
	}
	for _, c := range cases {
		info := Classify(c.sql, "postgres")
		if info.Kind != c.kind || info.Keyword != c.kw || info.ReturnsRows != c.rows || info.ReadOnlyOK() != c.roOK ||
			(info.Dangerous != "") != c.danger || (info.Forbidden != "") != c.forbid {
			t.Errorf("%s（%s）：得到 %+v（只读可执行 %v）", c.sql, c.comment, info, info.ReadOnlyOK())
		}
	}
}

func TestPostgresTableRefs(t *testing.T) {
	cases := map[string][]TableRef{
		"SELECT * FROM users": {{Table: "users"}},
		"SELECT * FROM app.users u JOIN \"App\".\"Orders\" o ON u.id = o.uid":    {{Database: "app", Table: "users"}, {Database: "App", Table: "Orders"}},
		"SELECT * FROM mydb.app.users":                                           {{Database: "app", Table: "users"}},
		"SELECT * FROM ONLY parent":                                              {{Table: "parent"}},
		"SELECT * FROM a, b AS x, c y":                                           {{Table: "a"}, {Table: "b"}, {Table: "c"}},
		"SELECT * FROM generate_series(1, 10) g":                                 nil,
		"SELECT * FROM t WHERE a IS DISTINCT FROM b":                             {{Table: "t"}},
		"SELECT * FROM t WHERE a IS NOT DISTINCT FROM b":                         {{Table: "t"}},
		"SELECT EXTRACT(year FROM created_at) FROM orders":                       {{Table: "orders"}},
		"SELECT * FROM t1 LEFT JOIN LATERAL (SELECT * FROM t2) s ON true":        {{Table: "t1"}, {Table: "t2"}},
		"SELECT * FROM t AS a (x, y) JOIN u ON true":                             {{Table: "t"}, {Table: "u"}},
		"INSERT INTO app.t (a, b) VALUES (1, 2)":                                 {{Database: "app", Table: "t"}},
		"UPDATE ONLY t * SET a = 1 WHERE id = 2":                                 {{Table: "t"}},
		"UPDATE t SET a = s.a FROM s WHERE t.id = s.id":                          {{Table: "t"}, {Table: "s"}},
		"DELETE FROM t USING a, b WHERE t.x = a.x":                               {{Table: "t"}, {Table: "a"}, {Table: "b"}},
		"MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE":           {{Table: "t"}, {Table: "s"}},
		"TRUNCATE ONLY a, b RESTART IDENTITY":                                    {{Table: "a"}, {Table: "b"}},
		"TRUNCATE TABLE a":                                                       {{Table: "a"}},
		"COPY app.t (a, b) FROM STDIN":                                           {{Database: "app", Table: "t"}},
		"LOCK TABLE a, b IN EXCLUSIVE MODE":                                      {{Table: "a"}, {Table: "b"}},
		"DROP TABLE IF EXISTS a, b CASCADE":                                      {{Table: "a"}, {Table: "b"}},
		"ALTER TABLE IF EXISTS ONLY t ADD COLUMN c int":                          {{Table: "t"}},
		"CREATE TABLE t (id int)":                                                {{Table: "t"}},
		"CREATE OR REPLACE VIEW v AS SELECT * FROM t":                            {{Table: "v"}, {Table: "t"}},
		"CREATE MATERIALIZED VIEW mv AS SELECT * FROM t":                         {{Table: "mv"}, {Table: "t"}},
		"CREATE INDEX i ON app.t USING btree (a)":                                {{Database: "app", Table: "t"}},
		"CREATE TRIGGER tr BEFORE INSERT ON t FOR EACH ROW EXECUTE FUNCTION f()": {{Table: "t"}},
		"GRANT SELECT ON TABLE a, b TO bob":                                      {{Table: "a"}, {Table: "b"}},
		"GRANT SELECT ON a TO bob":                                               {{Table: "a"}},
		"REVOKE SELECT ON t FROM bob":                                            {{Table: "t"}},
		"GRANT USAGE ON SCHEMA app TO bob":                                       nil,
		"VACUUM (VERBOSE, ANALYZE) t":                                            {{Table: "t"}},
		"ANALYZE t (a, b)":                                                       {{Table: "t"}},
		"REFRESH MATERIALIZED VIEW CONCURRENTLY mv":                              {{Table: "mv"}},
		"COMMENT ON TABLE t IS 'x'":                                              {{Table: "t"}},
		"FETCH NEXT FROM cur":                                                    nil,
		"TABLE app.t":                                                            {{Database: "app", Table: "t"}},
		"WITH x AS (SELECT * FROM a) SELECT * FROM x JOIN b ON true":             {{Table: "a"}, {Table: "x"}, {Table: "b"}},
	}
	for sql, want := range cases {
		info := Classify(sql, "postgres")
		if !reflect.DeepEqual(info.Tables, want) || !info.TablesComplete {
			t.Errorf("%s：表引用 %+v（完整 %v），应为 %+v", sql, info.Tables, info.TablesComplete, want)
		}
	}
	if info := Classify("GRANT SELECT ON ALL TABLES IN SCHEMA app TO bob", "postgres"); info.TablesComplete {
		t.Errorf("ON ALL TABLES IN SCHEMA 应标为不完整：%+v", info)
	}
}

func TestPostgresTokenizer(t *testing.T) {
	ts := tokenizePG(`SELECT E'a\'b', 'c''d', $x$ e;f $x$, "Q""x", U&'u', $1::int /* a /* b */ c */ -- z`)
	var got []string
	for _, x := range ts {
		got = append(got, string(x.t)+":"+x.v)
	}
	want := []string{"w:SELECT", "s:a'b", "p:,", "s:c'd", "p:,", "s: e;f ", "p:,", `q:Q"x`, "p:,", "s:u", "p:,", "n:$1", "p::", "p::", "w:INT"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestPostgresSimpleSelectAndCTE(t *testing.T) {
	sel, reason := ParseSimpleSelect(`SELECT "Id", name AS n FROM app."Users" WHERE id > 3`, "postgres")
	if sel == nil || sel.Database != "app" || sel.Table != "Users" || len(sel.Cols) != 2 || sel.Cols[0].Name != "Id" || sel.Cols[1].Alias != "n" {
		t.Fatalf("%+v %s", sel, reason)
	}
	if sel, _ := ParseSimpleSelect(`SELECT id::text FROM t`, "postgres"); sel != nil {
		t.Fatalf("类型转换列不能回写：%+v", sel)
	}
	if got := CTENames(`WITH "A" AS (SELECT 1), b AS MATERIALIZED (SELECT 2) SELECT * FROM "A", b`, "postgres"); !reflect.DeepEqual(got, []string{"A", "b"}) {
		t.Fatalf("%v", got)
	}
}

func TestUntrustedLang(t *testing.T) {
	for l, want := range map[string]bool{"c": true, "C": true, "internal": true, "plpython3u": true, "plperlu": true, "pltclu": true,
		"plpgsql": false, "sql": false, "plv8": false, "plperl": false} {
		if untrustedLang(l) != want {
			t.Errorf("%s 应为 %v", l, want)
		}
	}
}
