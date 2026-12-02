package lang

import (
	"strings"
	"testing"
)

type wantClass struct {
	kind      string
	keyword   string
	readOnly  bool
	dangerous bool
	forbidden bool
}

func checkClasses(t *testing.T, language, text string, want []wantClass) []Class {
	t.Helper()
	got := Classify(language, text)
	if len(got) != len(want) {
		t.Fatalf("%s 语句数 %d，期望 %d：%+v", language, len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.Keyword != w.keyword || g.ReadOnly != w.readOnly || g.Dangerous != w.dangerous || g.Forbidden != w.forbidden {
			t.Errorf("%s 第 %d 条（%q）：%+v，期望 %+v", language, i+1, text[u16ToByte(text, g.Start):u16ToByte(text, g.End)], g, w)
		}
	}
	return got
}

func TestClassifySQL(t *testing.T) {
	got := checkClasses(t, "sql:mysql", "-- 中文注释\nSELECT * FROM `用户`; UPDATE t SET a = 1;\nDROP TABLE x;\nSET GLOBAL max_connections = 10", []wantClass{
		{"read", "SELECT", true, false, false},
		{"dml", "UPDATE", false, true, false},
		{"ddl", "DROP", false, true, false},
		{"admin", "SET", false, false, false},
	})
	if got[0].Start != 8 || got[0].End != 26 || !got[0].ReturnsRows || len(got[0].Tables) != 1 || got[0].Tables[0].Table != "用户" {
		t.Fatalf("偏移与表引用（UTF-16）：%+v", got[0])
	}
	checkClasses(t, "sql:sqlite", "PRAGMA table_info(t); PRAGMA journal_mode = WAL; ATTACH 'x.db' AS x", []wantClass{
		{"read", "PRAGMA", true, false, false},
		{"admin", "PRAGMA", false, false, false},
		{"admin", "ATTACH", false, true, false},
	})
}

func TestClassifyPostgres(t *testing.T) {
	src := `WITH gone AS (DELETE FROM logs WHERE ts < now() RETURNING *) SELECT count(*) FROM gone;
SELECT * FROM t FOR UPDATE;
CREATE FUNCTION f() RETURNS int AS $$ BEGIN DROP TABLE x; RETURN 1; END $$ LANGUAGE plpgsql;
COPY t TO PROGRAM 'gzip > /tmp/t.gz';
COPY t FROM STDIN;
COPY (SELECT 1) TO STDOUT;
VACUUM ANALYZE t;
CREATE EXTENSION dblink;
EXPLAIN ANALYZE DELETE FROM t;
SELECT pg_read_file('/etc/passwd');
SHOW search_path;
TRUNCATE big;
ALTER SYSTEM SET work_mem = '1GB'`
	checkClasses(t, "sql:postgres", src, []wantClass{
		{"dml", "WITH", false, false, false},
		{"read", "SELECT", true, false, false},
		{"ddl", "CREATE", false, false, false},
		{"admin", "COPY", false, true, true},
		{"dml", "COPY", false, false, false},
		{"read", "COPY", true, false, false},
		{"admin", "VACUUM", false, false, false},
		{"admin", "CREATE", false, true, true},
		{"dml", "EXPLAIN", false, false, false},
		{"admin", "SELECT", false, true, true},
		{"read", "SHOW", true, false, false},
		{"ddl", "TRUNCATE", false, true, false},
		{"admin", "ALTER", false, true, true},
	})
}

func TestClassifyMongo(t *testing.T) {
	src := `db.users.find({age: {$gt: 18}}).sort({age: -1})
db.users.insertOne({name: "张三"})
db.users.aggregate([{$match: {}}, {$out: "x"}])
db.getCollection("orders").deleteMany({})
db.users.drop()
db.runCommand({ping: 1})
db.dropDatabase()
show dbs
db.users.find({$where: "this.a > 1"})
db.createCollection("logs")
db.runCommand({eval: "1"})`
	got := checkClasses(t, "mongo", src, []wantClass{
		{"read", "find", true, false, false},
		{"dml", "insertOne", false, false, false},
		{"dml", "aggregate", false, false, false},
		{"dml", "deleteMany", false, true, false},
		{"ddl", "drop", false, true, false},
		{"read", "runCommand:ping", true, false, false},
		{"ddl", "dropDatabase", false, true, false},
		{"read", "show dbs", true, false, false},
		{"read", "find", true, true, false},
		{"ddl", "createCollection", false, false, false},
		{"admin", "runCommand:eval", false, true, true},
	})
	if len(got[3].Tables) != 1 || got[3].Tables[0].Table != "orders" {
		t.Fatalf("集合：%+v", got[3])
	}
}

func TestClassifyRedis(t *testing.T) {
	src := "GET user:1\nset session:a 1 EX 60\nFLUSHALL\nSHUTDOWN NOSAVE\nCONFIG GET maxmemory\nCONFIG SET maxmemory 1gb\nMULTI\nSELECT 2\nMSET a 1 b 2\nKEYS *"
	got := checkClasses(t, "redis", src, []wantClass{
		{"read", "GET", true, false, false},
		{"dml", "SET", false, false, false},
		{"admin", "FLUSHALL", false, true, false},
		{"admin", "SHUTDOWN", false, true, true},
		{"read", "CONFIG GET", true, false, false},
		{"admin", "CONFIG SET", false, true, false},
		{"tx", "MULTI", true, false, false},
		{"session", "SELECT", true, false, false},
		{"dml", "MSET", false, false, false},
		{"read", "KEYS", true, true, false},
	})
	if len(got[0].Tables) != 1 || got[0].Tables[0].Table != "user:1" || len(got[8].Tables) != 2 || got[8].Tables[1].Table != "b" {
		t.Fatalf("键参数：%+v / %+v", got[0].Tables, got[8].Tables)
	}
}

func TestClassifyES(t *testing.T) {
	src := "GET _cat/indices\nPOST logs-*/_search\n{\"query\": {\"match_all\": {}}}\nPUT orders\n{\"mappings\": {}}\nDELETE orders\nPOST _bulk\n{\"index\": {}}\nPUT _cluster/settings\n{}\nPOST orders/_delete_by_query\n{\"query\": {\"match_all\": {}}}\nDELETE *"
	got := checkClasses(t, "es", src, []wantClass{
		{"read", "GET _cat/indices", true, false, false},
		{"read", "POST _search", true, false, false},
		{"ddl", "PUT <index>", false, false, false},
		{"ddl", "DELETE <index>", false, true, false},
		{"dml", "POST _bulk", false, false, false},
		{"admin", "PUT _cluster/settings", false, true, false},
		{"dml", "POST _delete_by_query", false, true, false},
		{"ddl", "DELETE <index>", false, true, false},
	})
	if len(got[1].Tables) != 1 || got[1].Tables[0].Table != "logs-*" || !strings.Contains(got[7].Reason, "全部") {
		t.Fatalf("索引：%+v %+v", got[1], got[7])
	}
	if len(Classify("unknown", "x")) != 0 {
		t.Fatal("未知语言应返回空")
	}
}
