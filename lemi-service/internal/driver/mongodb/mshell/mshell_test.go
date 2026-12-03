package mshell

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type splitCase struct {
	Name       string   `json:"name"`
	Input      string   `json:"input"`
	Statements []string `json:"statements"`
	StartLines []int    `json:"startLines"`
}

func TestSplitCases(t *testing.T) {
	b, err := os.ReadFile("testdata/split_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []splitCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got := Split(c.Input)
		var texts []string
		var lines []int
		for _, s := range got {
			texts = append(texts, s.Text)
			lines = append(lines, s.StartLine)
			if c.Input[s.Start:s.End] != s.Text {
				t.Errorf("%s：偏移与文本不一致：%q", c.Name, s.Text)
			}
		}
		if strings.Join(texts, "\x00") != strings.Join(c.Statements, "\x00") || len(texts) != len(c.Statements) {
			t.Errorf("%s：切分结果 %q，应为 %q", c.Name, texts, c.Statements)
			continue
		}
		if c.StartLines != nil {
			for i := range c.StartLines {
				if lines[i] != c.StartLines[i] {
					t.Errorf("%s：第 %d 条起始行 %d，应为 %d", c.Name, i+1, lines[i], c.StartLines[i])
				}
			}
		}
	}
}

func mustParse(t *testing.T, s string) *Stmt {
	t.Helper()
	st, err := Parse(s)
	if err != nil {
		t.Fatalf("解析 %q 失败：%v", s, err)
	}
	return st
}

func bsonOf(t *testing.T, v any) any {
	t.Helper()
	b, err := ToBSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseTargets(t *testing.T) {
	cases := []struct {
		in, db, coll, method string
		calls                int
	}{
		{"db.users.find()", "", "users", "find", 1},
		{"db.system.profile.find().limit(5)", "", "system.profile", "find", 2},
		{`db["my coll"].find()`, "", "my coll", "find", 1},
		{`db.getCollection("a.b").countDocuments({})`, "", "a.b", "countDocuments", 1},
		{`db.getSiblingDB("other").logs.find()`, "other", "logs", "find", 1},
		{`db.getSiblingDB('x').getCollection('y').drop()`, "x", "y", "drop", 1},
		{`db.getMongo().getDB("z").stats()`, "z", "", "stats", 1},
		{"db.stats()", "", "", "stats", 1},
		{"db.stats.find()", "", "stats", "find", 1},
		{"db.a.explain('executionStats').find({x: 1})", "", "a", "explain", 2},
		{"db.用户.find({名字: '张三'})", "", "用户", "find", 1},
	}
	for _, c := range cases {
		st := mustParse(t, c.in)
		if st.DB != c.db || st.Coll != c.coll || st.Method() != c.method || len(st.Calls) != c.calls {
			t.Errorf("%s：得到 db=%q coll=%q method=%q calls=%d", c.in, st.DB, st.Coll, st.Method(), len(st.Calls))
		}
	}
	if st := mustParse(t, "use app"); st.Kind != StmtUse || st.Arg != "app" {
		t.Errorf("use：%+v", st)
	}
	if st := mustParse(t, "show dbs"); st.Kind != StmtShow || st.Arg != "dbs" {
		t.Errorf("show：%+v", st)
	}
	if st := mustParse(t, "  begin  transaction ;"); st.Kind != StmtTx || st.Arg != "BEGIN" {
		t.Errorf("begin：%+v", st)
	}
	if st := mustParse(t, "db"); st.Kind != StmtCurrentDB {
		t.Errorf("db：%+v", st)
	}
	if st := mustParse(t, "rs.status()"); st.Root != "rs" || st.Method() != "status" {
		t.Errorf("rs：%+v", st)
	}
}

func TestParseValues(t *testing.T) {
	st := mustParse(t, `db.c.insertOne({
		i: 1, neg: -2, big: 3000000000, f: 1.5, half: .5, e: 1e3, hex: 0xff, sep: 1_000, bi: 12n,
		s: 'a\'b', d: "x\ny", u: "中\u{1F600}", tpl: `+"`a\nb`"+`,
		t: true, n: null, un: undefined, nan: NaN, inf: -Infinity,
		oid: ObjectId("5f1d7f3e1c9d440000a1b2c3"), date: ISODate("2026-12-02T08:00:00.123Z"), date2: new Date(0),
		long: NumberLong("9007199254740993"), int: NumberInt(7), dec: NumberDecimal("1.10"), dbl: Double(2),
		ts: Timestamp(1700000000, 2), bin: BinData(0, "AQID"), uuid: UUID("0123456789abcdef0123456789abcdef"),
		re: /ab+c/im, min: MinKey(), max: MaxKey, code: Code("function(){}"), arr: [1, "x", [2]], nested: {a: {b: 1}},
		sum: 1 + 2 * 3, cat: "a" + 1, ext: {$oid: "5f1d7f3e1c9d440000a1b2c3"}, extl: {"$numberLong": "5"},
		"quoted key": 1, 42: "num key",
	})`)
	doc, ok := bsonOf(t, st.Calls[0].Args[0]).(bson.D)
	if !ok {
		t.Fatal("不是文档")
	}
	m := map[string]any{}
	for _, e := range doc {
		m[e.Key] = e.Value
	}
	oid, _ := bson.ObjectIDFromHex("5f1d7f3e1c9d440000a1b2c3")
	checks := map[string]any{
		"i": int32(1), "neg": int32(-2), "big": float64(3000000000), "f": 1.5, "half": 0.5, "e": int32(1000), "hex": int32(255), "sep": int32(1000),
		"bi": int64(12), "s": "a'b", "d": "x\ny", "u": "中😀", "tpl": "a\nb", "t": true, "n": nil, "un": nil,
		"oid": oid, "date2": bson.DateTime(0), "long": int64(9007199254740993), "int": int32(7), "dbl": float64(2),
		"ts": bson.Timestamp{T: 1700000000, I: 2}, "min": bson.MinKey{}, "max": bson.MaxKey{}, "code": bson.JavaScript("function(){}"),
		"sum": int32(7), "cat": "a1", "ext": oid, "extl": int64(5), "quoted key": int32(1), "42": "num key",
	}
	for k, want := range checks {
		if got := m[k]; got != want {
			t.Errorf("%s：得到 %#v（%T），应为 %#v（%T）", k, got, got, want, want)
		}
	}
	if f, _ := m["nan"].(float64); !math.IsNaN(f) {
		t.Errorf("NaN：%v", m["nan"])
	}
	if f, _ := m["inf"].(float64); !math.IsInf(f, -1) {
		t.Errorf("-Infinity：%v", m["inf"])
	}
	if d := m["date"].(bson.DateTime); FormatDate(d) != "2026-12-02T08:00:00.123Z" {
		t.Errorf("日期：%s", FormatDate(d))
	}
	if d := m["dec"].(bson.Decimal128); d.String() != "1.10" {
		t.Errorf("Decimal128：%s", d.String())
	}
	if b := m["bin"].(bson.Binary); b.Subtype != 0 || string(b.Data) != "\x01\x02\x03" {
		t.Errorf("BinData：%v", b)
	}
	if b := m["uuid"].(bson.Binary); b.Subtype != 4 || FormatUUID(b.Data) != "01234567-89ab-cdef-0123-456789abcdef" {
		t.Errorf("UUID：%v", b)
	}
	if r := m["re"].(bson.Regex); r.Pattern != "ab+c" || r.Options != "im" {
		t.Errorf("正则：%v", r)
	}
	if a := m["arr"].(bson.A); len(a) != 3 || a[0] != int32(1) {
		t.Errorf("数组：%v", a)
	}
	// 字段顺序与书写顺序一致
	if doc[0].Key != "i" || doc[len(doc)-1].Key != "42" {
		t.Errorf("字段顺序不对：%v", doc)
	}
}

func TestParseErrors(t *testing.T) {
	bad := []string{
		"var x = 1", "x = db.a.find()", "db.a.find().forEach(function(d) { print(d) })", "db.a.find().map(d => d.x)",
		"db.a.find({x: y})", "db.a.find({[k]: 1})", "db.a.find({a})", "db.a.find({...o})", "db.a.find(`${1}`)",
		"db.a.find({x: 1 == 1})", "db.a.find({x: process.env})", "db.a.find({x: this})", "db.a.find({x: new Function('1')})",
		"db.a.find({x: require('fs')})", "load('x.js')", "print(1)", "while(true){}", "db.a.find(", "db.a.find({)",
		"db.a.find({x: [1,,2]})", "db.a", "db.a.b", "db.getSiblingDB(x).c.find()", "db.getSiblingDB('a/b').c.find()",
		"use", "use a b c/", "show logs", "db.a.find(/x/g)", "db.a.find({x: 010})", "it", "exit",
		"db.a.find({x: Math.random()})", "db.a.find({x: constructor.constructor('return process')()})",
		"db.a.find({x: ObjectId('xyz')})", "db.a.find({x: NumberLong(9007199254740993)})", "db.a.find({x: ISODate('nope')})",
		"db.a.find().length", "db.a.find({x: 'abc})", "db.a.find(/* 没结束", "db.a.find({x: /abc})", "DB.a.find()",
		"db.a.find({x: Date})", "db.a.find(new db.a.find())", "db.a['b' + c].find()", "db.a.find({toString() {}})",
	}
	for _, s := range bad {
		if _, err := Parse(s); err == nil {
			t.Errorf("%q 应该解析失败", s)
		}
	}
}

func TestParseDeepNesting(t *testing.T) {
	deep := "db.a.find(" + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + ")"
	if _, err := Parse(deep); err == nil || !strings.Contains(err.Error(), "嵌套") {
		t.Fatalf("深层嵌套应被拒绝：%v", err)
	}
	deepObj := "db.a.find(" + strings.Repeat("{a:", 3000) + "1" + strings.Repeat("}", 3000) + ")"
	if _, err := Parse(deepObj); err == nil {
		t.Fatal("深层嵌套对象应被拒绝")
	}
	unary := "db.a.find({x: " + strings.Repeat("-", 5000) + "1})"
	if _, err := Parse(unary); err == nil {
		t.Fatal("过多的一元运算应被拒绝")
	}
	// 很长但不深的输入可以解析
	wide := "db.a.insertMany([" + strings.Repeat("{x: 1},", 20000) + "])"
	if _, err := Parse(wide); err != nil {
		t.Fatalf("宽而不深的输入应能解析：%v", err)
	}
}

func cls(t *testing.T, s string) sqlclass.Info {
	t.Helper()
	return Classify(s)
}

func TestClassify(t *testing.T) {
	cases := []struct {
		in        string
		kind      sqlclass.Kind
		keyword   string
		complete  bool
		danger    bool
		confirm   bool
		forbidden bool
		tables    string
	}{
		{"db.users.find({age: {$gt: 18}})", sqlclass.Read, "FIND", true, false, false, false, ".users"},
		{"db.users.find().sort({a: 1}).limit(3).explain('executionStats')", sqlclass.Read, "EXPLAIN", true, false, false, false, ".users"},
		{"db.users.explain().deleteMany({})", sqlclass.Read, "EXPLAIN", true, false, false, false, ".users"},
		{"db.users.aggregate([{$match: {}}, {$lookup: {from: 'orders', localField: 'a', foreignField: 'b', as: 'o'}}])", sqlclass.Read, "AGGREGATE", true, false, false, false, ".users,.orders"},
		{"db.users.aggregate([{$unionWith: {coll: 'x', pipeline: [{$lookup: {from: 'y', pipeline: [], as: 'z'}}]}}])", sqlclass.Read, "AGGREGATE", true, false, false, false, ".users,.x,.y"},
		{"db.users.aggregate([{$facet: {a: [{$lookup: {from: {db: 'd', coll: 'c'}, as: 'q', pipeline: []}}]}}])", sqlclass.Read, "AGGREGATE", true, false, false, false, ".users,d.c"},
		{"db.users.aggregate([{$out: 'copy'}])", sqlclass.DML, "AGGREGATE", true, true, false, false, ".users,.copy"},
		{"db.users.aggregate([{$merge: {into: {db: 'r', coll: 'm'}}}])", sqlclass.DML, "AGGREGATE", true, false, false, false, ".users,r.m"},
		{"db.users.aggregate(pipeline)", sqlclass.Other, "DB", false, false, false, false, ""},
		{"db.users.insertOne({a: 1})", sqlclass.DML, "INSERTONE", true, false, false, false, ".users"},
		{"db.users.deleteMany({})", sqlclass.DML, "DELETEMANY", true, true, false, false, ".users"},
		{"db.users.deleteMany({a: 1})", sqlclass.DML, "DELETEMANY", true, false, false, false, ".users"},
		{"db.users.updateMany({}, {$set: {a: 1}})", sqlclass.DML, "UPDATEMANY", true, true, false, false, ".users"},
		{"db.users.update({}, {$set: {a: 1}}, {multi: true})", sqlclass.DML, "UPDATE", true, true, false, false, ".users"},
		{"db.users.drop()", sqlclass.DDL, "DROP", true, true, false, false, ".users"},
		{"db.users.createIndex({a: 1})", sqlclass.DDL, "CREATEINDEX", true, false, false, false, ".users"},
		{"db.users.dropIndex('a_1')", sqlclass.DDL, "DROPINDEX", true, true, false, false, ".users"},
		{"db.users.renameCollection('people', true)", sqlclass.DDL, "RENAMECOLLECTION", true, true, false, false, ".users,.people"},
		{"db.getSiblingDB('logs').events.find()", sqlclass.Read, "FIND", true, false, false, false, "logs.events"},
		{"db.dropDatabase()", sqlclass.DDL, "DROPDATABASE", false, true, true, false, ""},
		{"db.runCommand({dropDatabase: 1})", sqlclass.DDL, "DROPDATABASE", false, true, true, false, ""},
		{"db.getCollectionNames()", sqlclass.Read, "GETCOLLECTIONNAMES", false, false, false, false, ""},
		{"show collections", sqlclass.Read, "SHOW", false, false, false, false, ""},
		{"use other", sqlclass.Session, "USE", true, false, false, false, ""},
		{"BEGIN", sqlclass.Tx, "BEGIN", true, false, false, false, ""},
		{"session.commitTransaction()", sqlclass.Tx, "COMMIT", true, false, false, false, ""},
		{"db.runCommand({ping: 1})", sqlclass.Read, "PING", true, false, false, false, ""},
		{"db.runCommand('buildInfo')", sqlclass.Read, "BUILDINFO", true, false, false, false, ""},
		{"db.runCommand({find: 'users', filter: {a: 1}})", sqlclass.Read, "FIND", true, false, false, false, ".users"},
		{"db.runCommand({explain: {delete: 'users', deletes: [{q: {}, limit: 0}]}})", sqlclass.Read, "EXPLAIN", true, false, false, false, ".users"},
		{"db.runCommand({delete: 'users', deletes: [{q: {}, limit: 0}]})", sqlclass.DML, "DELETE", true, true, false, false, ".users"},
		{"db.runCommand({aggregate: 'u', pipeline: [{$out: 'v'}], cursor: {}})", sqlclass.DML, "AGGREGATE", true, true, false, false, ".u,.v"},
		{"db.runCommand({aggregate: 1, pipeline: [{$currentOp: {}}], cursor: {}})", sqlclass.Read, "AGGREGATE", false, false, false, false, ""},
		{"db.adminCommand({renameCollection: 'a.b', to: 'c.d'})", sqlclass.DDL, "RENAMECOLLECTION", true, true, false, false, "a.b,c.d"},
		{"db.adminCommand({renameCollection: 'a.b', to: 'c.d', dropTarget: true})", sqlclass.DDL, "RENAMECOLLECTION", true, true, false, false, "a.b,c.d"},
		{"db.runCommand({deleteIndexes: 'users', index: '*'})", sqlclass.DDL, "DELETEINDEXES", true, true, false, false, ".users"},
		{"db.runCommand({delete: 'users', deletes: [{q: {a: 1}, limit: 1}]})", sqlclass.DML, "DELETE", true, true, false, false, ".users"},
		{"db.runCommand({dropUser: 'bob'})", sqlclass.Admin, "DROPUSER", false, true, false, false, ""},
		{"db.runCommand({dropRole: 'r'})", sqlclass.Admin, "DROPROLE", false, true, false, false, ""},
		{"db.adminCommand({killOp: 1, op: 123})", sqlclass.Admin, "KILLOP", false, true, false, false, ""},
		{"db.runCommand({dropAllUsersFromDatabase: 1})", sqlclass.Admin, "DROPALLUSERSFROMDATABASE", false, true, true, false, ""},
		{"db.adminCommand({fsync: 1})", sqlclass.Admin, "FSYNC", false, true, false, false, ""},
		{"db.killOp(123)", sqlclass.Admin, "KILLOP", false, true, false, false, ""},
		{"db.fsyncLock()", sqlclass.Admin, "FSYNCLOCK", false, true, true, false, ""},
		{"db.adminCommand({listDatabases: 1})", sqlclass.Read, "LISTDATABASES", false, false, false, false, ""},
		{"db.runCommand({someUnknownCmd: 1})", sqlclass.Other, "SOMEUNKNOWNCMD", false, false, false, false, ""},
		{"db.adminCommand({shutdown: 1})", sqlclass.Admin, "SHUTDOWN", true, false, false, true, ""},
		{"db.runCommand({applyOps: []})", sqlclass.Admin, "APPLYOPS", true, false, false, true, ""},
		{"db.adminCommand({fsync: 1, lock: true})", sqlclass.Admin, "FSYNC", false, true, true, false, ""},
		{"db.adminCommand({replSetStepDown: 60})", sqlclass.Admin, "REPLSETSTEPDOWN", false, true, true, false, ""},
		{"rs.stepDown()", sqlclass.Admin, "STEPDOWN", false, true, true, false, ""},
		{"rs.status()", sqlclass.Read, "STATUS", false, false, false, false, ""},
		{"db.users.find({$where: 'this.a > 1'})", sqlclass.Read, "FIND", true, false, false, true, ".users"},
		{"db.users.find({a: {$elemMatch: {$where: 'x'}}})", sqlclass.Read, "FIND", true, false, false, true, ".users"},
		{"db.users.aggregate([{$addFields: {x: {$function: {body: 'function(){}', args: [], lang: 'js'}}}}])", sqlclass.Read, "AGGREGATE", true, false, false, true, ".users"},
		{"db.users.aggregate([{$group: {_id: 1, x: {$accumulator: {}}}}])", sqlclass.Read, "AGGREGATE", true, false, false, true, ".users"},
		{"db.users.mapReduce('function(){}', 'function(){}', {out: 'x'})", sqlclass.Other, "MAPREDUCE", true, false, false, true, ".users"},
		{"db.runCommand({mapReduce: 'users', map: 'x', reduce: 'y'})", sqlclass.Other, "MAPREDUCE", true, false, false, true, ""},
		{"db.eval('1')", sqlclass.Other, "EVAL", true, false, false, true, ""},
		{"db.system.js.insertOne({_id: 'f', value: Code('function(){}')})", sqlclass.DML, "INSERTONE", true, false, false, true, ".system.js"},
		{"db.dropAllUsers()", sqlclass.Admin, "DROPALLUSERS", false, true, true, false, ""},
		{"db.createUser({user: 'u', pwd: 'p', roles: []})", sqlclass.Admin, "CREATEUSER", false, false, false, false, ""},
		{"db.users.findOneAndDelete({a: 1})", sqlclass.DML, "FINDONEANDDELETE", true, false, false, false, ".users"},
		{"db.users.bulkWrite([{deleteMany: {filter: {}}}])", sqlclass.DML, "BULKWRITE", true, true, false, false, ".users"},
		{"db.users.nosuchmethod()", sqlclass.Other, "NOSUCHMETHOD", false, false, false, false, ".users"},
		{"garbage here", sqlclass.Other, "GARBAGE", false, false, false, false, ""},
	}
	for _, c := range cases {
		i := cls(t, c.in)
		var tables []string
		for _, r := range i.Tables {
			tables = append(tables, r.Database+"."+r.Table)
		}
		got := strings.Join(tables, ",")
		if i.Kind != c.kind || i.Keyword != c.keyword || i.TablesComplete != c.complete || (i.Dangerous != "") != c.danger ||
			(i.Confirm != "") != c.confirm || (i.Forbidden != "") != c.forbidden || got != c.tables {
			t.Errorf("%s：得到 kind=%s keyword=%s complete=%v danger=%q confirm=%q forbidden=%q tables=%s", c.in, i.Kind, i.Keyword, i.TablesComplete,
				i.Dangerous, i.Confirm, i.Forbidden, got)
		}
		if i.Kind == sqlclass.Read && !i.ReturnsRows {
			t.Errorf("%s：只读语句应 ReturnsRows", c.in)
		}
	}
}

// 恶意输入：任何写法都不会执行 JavaScript——要么解析失败，要么一律禁止。
func TestMaliciousInputs(t *testing.T) {
	inputs := []string{
		`db.a.find({$where: "while(true){}"})`,
		`db.a.find({$expr: {$function: {body: "return 1", args: [], lang: "js"}}})`,
		`db.a.aggregate([{$project: {x: {$accumulator: {init: "function(){}"}}}}])`,
		`db.a.find({}).forEach(printjson)`,
		`db.a.find({x: (function(){ return 1 })()})`,
		`db.a.find({x: eval("1")})`,
		`db.a.find({x: this.constructor.constructor("return process")()})`,
		`db.a.find({x: globalThis})`,
		`db.a.find({x: ` + "`${process.exit()}`" + `})`,
		`db.a.find({x: Object.keys({})})`,
		`db.a.find({x: JSON.parse("1")})`,
		`db.a.find({x: require("child_process")})`,
		`db.a.find({x: new Proxy({}, {})})`,
		`db.a.find({__proto__: {polluted: 1}})`,
		`db.runCommand({eval: "db.dropDatabase()"})`,
		`db.runCommand({$eval: "1"})`,
		`db.getSiblingDB("admin").runCommand({applyOps: [{op: "c", ns: "a.$cmd", o: {drop: "x"}}]})`,
		`db.system.js.save({_id: "f", value: Code("function(){}")})`,
		`db.a.insertOne({x: 1}); db.dropDatabase()`,
	}
	for _, s := range inputs {
		for _, st := range Split(s) {
			i := Classify(st.Text)
			if _, err := Parse(st.Text); err == nil && i.Forbidden == "" && i.Kind != sqlclass.Other {
				// 能解析的只能是普通数据（例如 __proto__ 只是一个键名）或者需要确认的命令
				if strings.Contains(st.Text, "__proto__") || strings.Contains(st.Text, "insertOne({x: 1})") || st.Text == "db.dropDatabase()" {
					continue
				}
				t.Errorf("%q 应被拒绝或无法解析：%+v", st.Text, i)
			}
		}
	}
	// __proto__ 只是普通键名，不会污染任何东西
	st := mustParse(t, `db.a.find({__proto__: {polluted: 1}})`)
	d := bsonOf(t, st.Calls[0].Args[0]).(bson.D)
	if d[0].Key != "__proto__" {
		t.Fatalf("__proto__ 应作为普通键：%v", d)
	}
}
