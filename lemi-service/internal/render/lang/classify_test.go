package lang

import (
	"strings"
	"testing"

	// 各驱动在 init 里注册语言分类器（客户端核心的可执行文件里它们都在）
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/redis"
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
	got := Classify(language, text, "zh-CN")
	if len(got) != len(want) {
		t.Fatalf("%s 语句数 %d，期望 %d：%+v", language, len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.Keyword != w.keyword || g.ReadOnly != w.readOnly || g.Dangerous != w.dangerous || g.Forbidden != w.forbidden {
			t.Errorf("%s 第 %d 条（%q）：%+v，期望 %+v", language, i+1, text[u16ToByte(text, g.Start):u16ToByte(text, g.End)], g, w)
		}
		if g.Dangerous && g.Reason == "" {
			t.Errorf("%s 第 %d 条危险却没有原因", language, i+1)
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
	checkClasses(t, "sql:sqlite", "PRAGMA table_info(t); ATTACH 'x.db' AS x", []wantClass{
		{"read", "PRAGMA", true, false, false},
		{"admin", "ATTACH", false, true, false},
	})
	// PostgreSQL 走 internal/sqlclass 的规则：美元引号里的 DROP 不算，COPY … PROGRAM 一律禁止
	pg := Classify("sql:postgres", "CREATE FUNCTION f() RETURNS int AS $$ BEGIN DROP TABLE x; RETURN 1; END $$ LANGUAGE plpgsql;\nCOPY t TO PROGRAM 'gzip > /tmp/t.gz';\nSELECT 1", "zh-CN")
	if len(pg) != 3 || pg[0].Kind != "ddl" || pg[0].Dangerous || !pg[1].Forbidden || !pg[2].ReadOnly {
		t.Fatalf("PostgreSQL：%+v", pg)
	}
}

// 与网页版 src/drivers/mongodb/danger.ts 对齐的危险判断（以服务端 mshell 分类器为准）。
func TestClassifyMongo(t *testing.T) {
	src := `db.users.find({age: {$gt: 18}}).sort({age: -1})
db.users.insertOne({name: "张三"})
db.users.dropIndex("age_1")
db.users.renameCollection("people", true)
db.users.renameCollection("people")
db.killOp(1234)
db.fsyncLock()
rs.stepDown()
db.getCollection("orders").deleteMany({})
db.users.drop()
db.runCommand({ping: 1})
db.dropDatabase()
show dbs
db.users.find({$where: "this.a > 1"})
db.runCommand({dropUser: "bob"})
db.adminCommand({renameCollection: "a.b", to: "a.c"})`
	got := checkClasses(t, "mongo", src, []wantClass{
		{"read", "FIND", true, false, false},
		{"dml", "INSERTONE", false, false, false},
		{"ddl", "DROPINDEX", false, true, false},
		{"ddl", "RENAMECOLLECTION", false, true, false},
		{"ddl", "RENAMECOLLECTION", false, false, false},
		{"admin", "KILLOP", false, true, false},
		{"admin", "FSYNCLOCK", false, true, false},
		{"admin", "STEPDOWN", false, true, false},
		{"dml", "DELETEMANY", false, true, false},
		{"ddl", "DROP", false, true, false},
		{"read", "PING", true, false, false},
		{"ddl", "DROPDATABASE", false, true, false},
		{"read", "SHOW", true, false, false},
		{"read", "FIND", true, true, true},
		{"admin", "DROPUSER", false, true, false},
		{"ddl", "RENAMECOLLECTION", false, true, false},
	})
	if len(got[8].Tables) != 1 || got[8].Tables[0].Table != "orders" || !got[11].Confirm {
		t.Fatalf("集合与必须确认：%+v %+v", got[8], got[11])
	}
}

func TestClassifyRedis(t *testing.T) {
	src := "GET user:1\nset session:a 1 EX 60\nFLUSHALL\nSHUTDOWN NOSAVE\nCONFIG GET maxmemory\nMSET a 1 b 2\nDEL a b c"
	got := checkClasses(t, "redis", src, []wantClass{
		{"read", "GET", true, false, false},
		{"dml", "SET", false, false, false},
		{"dml", "FLUSHALL", false, true, false},
		{"admin", "SHUTDOWN", false, true, true},
		{"read", "CONFIG GET", true, false, false},
		{"dml", "MSET", false, false, false},
		{"dml", "DEL", false, true, false},
	})
	if len(got[0].Tables) != 1 || got[0].Tables[0].Table != "user:1" || got[6].Reason != "一次删除 3 个键" {
		t.Fatalf("键参数与原因：%+v / %q", got[0].Tables, got[6].Reason)
	}
	if en := Classify("redis", "DEL a b c", "en"); en[0].Reason != "Deletes 3 keys at once" {
		t.Fatalf("英文原因：%q", en[0].Reason)
	}
}

// 与网页版 src/drivers/elasticsearch 的 dangerOf 对齐（以服务端分类器为准）。
func TestClassifyES(t *testing.T) {
	src := "GET _cat/indices\nPOST logs-*/_search\n{\"query\": {\"match_all\": {}}}\nDELETE orders\nDELETE _data_stream/logs-app\nDELETE _index_template/tpl\n" +
		"DELETE orders/_alias/current\nPOST orders/_delete_by_query\n{\"query\": {\"term\": {\"status\": \"old\"}}}\nPUT _snapshot/repo/snap1\n" +
		"POST _snapshot/repo/snap1/_restore\nPOST _security/_query/api_key\n{}\nPUT _security/user/alice\n{\"password\": \"x\"}\nPUT _cluster/settings\n{}"
	got := checkClasses(t, "es", src, []wantClass{
		{"read", "GET _CAT/INDICES", true, false, false},
		{"read", "POST _SEARCH", true, false, false},
		{"ddl", "DELETE INDEX", false, true, false},
		{"ddl", "DELETE _DATA_STREAM", false, true, false},
		{"ddl", "DELETE _INDEX_TEMPLATE", false, true, false},
		{"ddl", "DELETE _ALIAS", false, true, false},
		{"dml", "POST _DELETE_BY_QUERY", false, true, false},
		{"admin", "PUT _SNAPSHOT", false, true, false},
		{"admin", "POST _SNAPSHOT/_RESTORE", false, true, false},
		{"read", "POST _SECURITY/_QUERY", true, false, false},
		{"admin", "PUT _SECURITY/USER", false, true, false},
		{"admin", "PUT _CLUSTER/SETTINGS", false, true, false},
	})
	if !got[2].Confirm || got[2].Reason != "删除索引（不可撤销）" {
		t.Fatalf("删除索引：%+v", got[2])
	}
	en := Classify("es", "DELETE orders/_alias/current", "en")
	if len(en) != 1 || en[0].Reason != "Deletes an alias" {
		t.Fatalf("英文原因：%+v", en)
	}
	// 请求体括号没配平时下一个方法行照样是新请求：删索引单独成一条、单独确认，不会被并进上一条的请求体
	// （上一条请求体不是合法 JSON，服务端分类器判为无法判断 other）
	two := Classify("es", "POST logs/_search\n{\n  \"query\": {\nDELETE orders", "zh-CN")
	if len(two) != 2 || two[0].Kind != "other" || two[1].Keyword != "DELETE INDEX" || !two[1].Confirm {
		t.Fatalf("没配平的请求体后面的请求：%+v", two)
	}
	if len(Classify("unknown", "x", "zh-CN")) != 0 {
		t.Fatal("未知语言应返回空")
	}
}

func TestReasonTemplates(t *testing.T) {
	cases := map[string]string{
		"不允许调用 pg_read_file：读取数据库服务器上的文件":  "Calling pg_read_file is not allowed: Reads a file on the database server",
		"函数体或动态 SQL 里调用了禁止的函数：写数据库服务器上的文件": "A function body or dynamic SQL calls a forbidden function: Writes a file on the database server",
		"不允许用 C 或不受信任的语言（plpython3u）创建函数":  "Creating functions in C or an untrusted language (plpython3u) is not allowed",
		"批量操作里有没有过滤条件的 deleteMany":         "The bulk write contains a deleteMany without a filter",
		"可在服务器上读写任意文件（dir）":                "Can read or write any file on the server (dir)",
		"没有 WHERE 条件，会影响整张表":               "No WHERE clause; affects the whole table",
		"服务端以后新加、这里还没有翻译的原因":               "服务端以后新加、这里还没有翻译的原因",
	}
	for zh, want := range cases {
		if got := Reason(zh, "en"); got != want {
			t.Errorf("%q → %q，期望 %q", zh, got, want)
		}
		if got := Reason(zh, "zh-CN"); got != zh {
			t.Errorf("中文界面应原样：%q", got)
		}
	}
	if strings.Contains(Reason("删除集合", "en"), "删除") {
		t.Fatal("应翻成英文")
	}
}
