package lang

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// tokAt 找 UTF-16 偏移处开始的记号。
func tokAt(toks []Token, start int) (Token, bool) {
	for _, t := range toks {
		if t.Start == start {
			return t, true
		}
	}
	return Token{}, false
}

// u16Index 返回子串在文本里第 n 次（从 0 数）出现的 UTF-16 偏移。
func u16Index(s, sub string, n int) int {
	off := 0
	for i := 0; i <= n; i++ {
		j := strings.Index(s[off:], sub)
		if j < 0 {
			return -1
		}
		if i == n {
			return u16Len(s[:off+j])
		}
		off += j + len(sub)
	}
	return -1
}

func expectTok(t *testing.T, lang, src, sub string, nth int, typ string) {
	t.Helper()
	toks := Tokens(lang, src, -1, -1)
	at := u16Index(src, sub, nth)
	if at < 0 {
		t.Fatalf("用例里找不到 %q", sub)
	}
	tk, ok := tokAt(toks, at)
	if !ok {
		t.Fatalf("%s：%q（UTF-16 %d）处没有记号；记号：%v", lang, sub, at, toks)
	}
	if tk.Type != typ {
		t.Errorf("%s：%q 的类型是 %s，期望 %s", lang, sub, tk.Type, typ)
	}
	if tk.Len != u16Len(sub) {
		t.Errorf("%s：%q 的长度是 %d，期望 %d", lang, sub, tk.Len, u16Len(sub))
	}
}

func TestTokensMySQL(t *testing.T) {
	src := "-- 注释😀\nSELECT `用户`.name, count(*) AS cnt, @x := 0x1F, b'01', x'ff', @@global.max_connections, 'it\\'s' # 尾注释\n" +
		"FROM t WHERE count > 1 AND d = DATE '2026-01-01' /*! STRAIGHT_JOIN */;\nDELIMITER $$\nSELECT 1$$\n"
	expectTok(t, LangMySQL, src, "-- 注释😀", 0, TComment)
	expectTok(t, LangMySQL, src, "SELECT", 0, TKeyword)
	expectTok(t, LangMySQL, src, "`用户`", 0, TQuoted)
	expectTok(t, LangMySQL, src, "name", 0, TIdent)
	expectTok(t, LangMySQL, src, "count", 0, TFunction)
	expectTok(t, LangMySQL, src, "count", 1, TIdent)
	expectTok(t, LangMySQL, src, "@x", 0, TVariable)
	expectTok(t, LangMySQL, src, ":=", 0, TOperator)
	expectTok(t, LangMySQL, src, "0x1F", 0, TNumber)
	expectTok(t, LangMySQL, src, "b'01'", 0, TNumber)
	expectTok(t, LangMySQL, src, "x'ff'", 0, TNumber)
	expectTok(t, LangMySQL, src, "@@global.max_connections", 0, TVariable)
	expectTok(t, LangMySQL, src, "'it\\'s'", 0, TString)
	expectTok(t, LangMySQL, src, "# 尾注释", 0, TComment)
	expectTok(t, LangMySQL, src, "DATE", 0, TType)
	expectTok(t, LangMySQL, src, "/*!", 0, TComment)
	expectTok(t, LangMySQL, src, "STRAIGHT_JOIN", 0, TKeyword)
	expectTok(t, LangMySQL, src, "DELIMITER", 0, TKeyword)
	expectTok(t, LangMySQL, src, "$$", 0, TPunct)
	expectTok(t, LangMySQL, src, "$$", 1, TPunct)
	// 过滤区间
	all := Tokens(LangMySQL, src, -1, -1)
	part := Tokens(LangMySQL, src, u16Index(src, "FROM", 0), u16Index(src, "WHERE", 0))
	if len(part) == 0 || len(part) >= len(all) || part[0].Start != u16Index(src, "FROM", 0) {
		t.Fatalf("区间过滤不对：%v", part)
	}
	b, _ := json.Marshal(all[0])
	if string(b) != `[0,7,"comment"]` {
		t.Fatalf("记号 JSON：%s", b)
	}
}

func TestTokensPostgresSQLite(t *testing.T) {
	pg := "SELECT $1::int, E'a\\'b', $fn$ body $fn$, U&'d\\0061t', B'101', x::text, data->>'k' /* 外 /* 内 */ 仍是注释 */ FROM \"T\" WHERE a ILIKE b"
	expectTok(t, LangPostgres, pg, "$1", 0, TVariable)
	expectTok(t, LangPostgres, pg, "::", 0, TOperator)
	expectTok(t, LangPostgres, pg, "int", 0, TType)
	expectTok(t, LangPostgres, pg, "E'a\\'b'", 0, TString)
	expectTok(t, LangPostgres, pg, "$fn$ body $fn$", 0, TString)
	expectTok(t, LangPostgres, pg, "U&'d\\0061t'", 0, TString)
	expectTok(t, LangPostgres, pg, "B'101'", 0, TNumber)
	expectTok(t, LangPostgres, pg, "text", 0, TType)
	expectTok(t, LangPostgres, pg, "->>", 0, TOperator)
	expectTok(t, LangPostgres, pg, "/* 外 /* 内 */ 仍是注释 */", 0, TComment)
	expectTok(t, LangPostgres, pg, "\"T\"", 0, TQuoted)
	expectTok(t, LangPostgres, pg, "ILIKE", 0, TKeyword)
	lite := "SELECT [a b], \"c\" FROM t WHERE x = ?1 AND y = :name AND z = @v AND w = $w --c"
	expectTok(t, LangSQLite, lite, "[a b]", 0, TQuoted)
	expectTok(t, LangSQLite, lite, "\"c\"", 0, TQuoted)
	expectTok(t, LangSQLite, lite, "?1", 0, TVariable)
	expectTok(t, LangSQLite, lite, ":name", 0, TVariable)
	expectTok(t, LangSQLite, lite, "@v", 0, TVariable)
	expectTok(t, LangSQLite, lite, "$w", 0, TVariable)
	expectTok(t, LangSQLite, lite, "--c", 0, TComment)
}

func TestTokensMongoRedisESJSON(t *testing.T) {
	m := "db.users.find({ name: \"张三\", $or: [{ age: { $gt: 18 } }], re: /ab+c/i, t: `x${1}` }) // 注释\nshow dbs"
	expectTok(t, LangMongo, m, "db", 0, TVariable)
	expectTok(t, LangMongo, m, "users", 0, TIdent)
	expectTok(t, LangMongo, m, "find", 0, TCommand)
	expectTok(t, LangMongo, m, "name", 0, TField)
	expectTok(t, LangMongo, m, "\"张三\"", 0, TString)
	expectTok(t, LangMongo, m, "$or", 0, TKeyword)
	expectTok(t, LangMongo, m, "$gt", 0, TKeyword)
	expectTok(t, LangMongo, m, "18", 0, TNumber)
	expectTok(t, LangMongo, m, "/ab+c/i", 0, TString)
	expectTok(t, LangMongo, m, "`x${1}`", 0, TString)
	expectTok(t, LangMongo, m, "// 注释", 0, TComment)
	expectTok(t, LangMongo, m, "show", 0, TCommand)
	r := "# 注释\nset k \"v 值\" EX 10\nclient list\nget 键😀"
	expectTok(t, LangRedis, r, "# 注释", 0, TComment)
	expectTok(t, LangRedis, r, "set", 0, TCommand)
	expectTok(t, LangRedis, r, "k", 0, TIdent)
	expectTok(t, LangRedis, r, "\"v 值\"", 0, TString)
	expectTok(t, LangRedis, r, "EX", 0, TKeyword)
	expectTok(t, LangRedis, r, "10", 0, TNumber)
	expectTok(t, LangRedis, r, "client", 0, TCommand)
	expectTok(t, LangRedis, r, "list", 0, TCommand)
	expectTok(t, LangRedis, r, "键😀", 0, TIdent)
	e := "# 搜索\nGET logs-*/_search?size=1&pretty\n{\"query\": {\"match\": {\"msg\": \"错误\"}}, \"size\": 10, \"ok\": true}"
	expectTok(t, LangES, e, "# 搜索", 0, TComment)
	expectTok(t, LangES, e, "GET", 0, TKeyword)
	expectTok(t, LangES, e, "logs-*", 0, TIdent)
	expectTok(t, LangES, e, "_search", 0, TFunction)
	expectTok(t, LangES, e, "size", 0, TField)
	expectTok(t, LangES, e, "\"query\"", 0, TField)
	expectTok(t, LangES, e, "\"错误\"", 0, TString)
	expectTok(t, LangES, e, "10", 0, TNumber)
	expectTok(t, LangES, e, "true", 0, TKeyword)
	// 请求行末尾的注释；上一条请求体括号没配平时下一个方法行照样是请求行
	e = "GET _search # 全部\n{}\nPOST a/_doc\n{\"x\": [1,\nget b/_count // 计数\n# 请求之间的注释"
	expectTok(t, LangES, e, "_search", 0, TFunction)
	expectTok(t, LangES, e, "# 全部", 0, TComment)
	expectTok(t, LangES, e, "get", 0, TKeyword)
	expectTok(t, LangES, e, "_count", 0, TFunction)
	expectTok(t, LangES, e, "// 计数", 0, TComment)
	expectTok(t, LangES, e, "# 请求之间的注释", 0, TComment)
	// Redis：引号里的换行与 # 属于值，续行的反斜杠是标点，续行后以 # 开头的是参数
	r = "SET k 'a\n# b'\nHSET h f \\\n  # v\n# 注释"
	expectTok(t, LangRedis, r, "'a\n# b'", 0, TString)
	expectTok(t, LangRedis, r, "\\", 0, TPunct)
	expectTok(t, LangRedis, r, "#", 1, TIdent)
	expectTok(t, LangRedis, r, "# 注释", 0, TComment)
	j := `{"a": [1, "b", null]}`
	expectTok(t, LangJSON, j, `"a"`, 0, TField)
	expectTok(t, LangJSON, j, `"b"`, 0, TString)
	expectTok(t, LangJSON, j, "null", 0, TKeyword)
	if len(Tokens("nosuch", "x", -1, -1)) != 0 {
		t.Fatal("未知语言应返回空")
	}
}

type splitCase struct {
	Name               string   `json:"name"`
	Dialect            string   `json:"dialect"`
	NoBackslashEscapes bool     `json:"noBackslashEscapes"`
	Input              string   `json:"input"`
	Statements         []string `json:"statements"`
}

// UTF-16 偏移换回字节偏移校验 Text。
func checkStatements(t *testing.T, name, src string, sts []Statement, want []string) {
	t.Helper()
	got := make([]string, len(sts))
	units := utf16.Encode([]rune(src))
	for i, s := range sts {
		got[i] = s.Text
		if s.Start < 0 || s.End > len(units) || s.Start > s.End {
			t.Fatalf("%s：第 %d 条偏移越界 %d..%d", name, i, s.Start, s.End)
		}
		if string(utf16.Decode(units[s.Start:s.End])) != s.Text {
			t.Fatalf("%s：第 %d 条 UTF-16 偏移与文本不一致：%q vs %q", name, i, string(utf16.Decode(units[s.Start:s.End])), s.Text)
		}
	}
	if want == nil {
		want = []string{}
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("%s：切分结果\n%q\n期望\n%q", name, got, want)
	}
}

func TestSplitSharedCases(t *testing.T) {
	b, err := os.ReadFile("../../sqlsplit/testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cs []splitCase
	if err := json.Unmarshal(b, &cs); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range cs {
		if c.NoBackslashEscapes {
			continue
		}
		l := LangMySQL
		switch c.Dialect {
		case "sqlite":
			l = LangSQLite
		case "postgres":
			l = LangPostgres
		}
		// 前面加中文与表情，验证 UTF-16 换算（BOM 用例除外：BOM 只在文件开头才当空白）
		src := "-- 中文😀\n" + c.Input
		if strings.HasPrefix(c.Input, "\xef\xbb\xbf") {
			src = c.Input
		}
		checkStatements(t, c.Name, src, Split(l, src), c.Statements)
		n++
	}
	if n < 60 {
		t.Fatalf("用例太少：%d", n)
	}
}

func TestSplitPostgres(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"SELECT 1; SELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{"SELECT 'a;b'; SELECT \"x;y\"", []string{"SELECT 'a;b'", "SELECT \"x;y\""}},
		{"SELECT $$a;b$$; SELECT $tag$ c; $$ $tag$", []string{"SELECT $$a;b$$", "SELECT $tag$ c; $$ $tag$"}},
		{"SELECT E'it\\'s;'; SELECT 2", []string{"SELECT E'it\\'s;'", "SELECT 2"}},
		{"SELECT x::int; -- c;\nSELECT 2", []string{"SELECT x::int", "SELECT 2"}},
		{"/* a /* b; */ c; */ SELECT 1;", []string{"SELECT 1"}},
		{"SELECT 1 -- 尾注释\n;", []string{"SELECT 1"}},
		{";;", nil},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END; SELECT 3",
			[]string{"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END", "SELECT 3"}},
		{"COPY t FROM stdin;", []string{"COPY t FROM stdin"}},
		{"SELECT '中文😀';SELECT 2", []string{"SELECT '中文😀'", "SELECT 2"}},
		{"SELECT 1 /* 未闭合", []string{"SELECT 1"}},
		{"SELECT 'unterminated; x", []string{"SELECT 'unterminated; x"}},
	}
	for i, c := range cases {
		checkStatements(t, fmt.Sprintf("pg#%d", i), c.in, Split(LangPostgres, c.in), c.want)
	}
}

func TestSplitMongo(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"db.a.find()\ndb.b.find()", []string{"db.a.find()", "db.b.find()"}},
		{"db.a.find(); db.b.find();", []string{"db.a.find()", "db.b.find()"}},
		{"db.a.find({\n  x: 1\n})\n.sort({x: -1})\n.limit(5)", []string{"db.a.find({\n  x: 1\n})\n.sort({x: -1})\n.limit(5)"}},
		{"db.a.find({s: \"a;b\\\"\"})", []string{"db.a.find({s: \"a;b\\\"\"})"}},
		{"db.a.find({r: /a;\\/b/})\nshow dbs", []string{"db.a.find({r: /a;\\/b/})", "show dbs"}},
		{"db.a.find({t: `x\n${y};`})", []string{"db.a.find({t: `x\n${y};`})"}},
		{"// 注释\ndb.a.count() // 尾\n\nuse test", []string{"db.a.count()", "use test"}},
		{"var x = 1 +\n2\nx", []string{"var x = 1 +\n2", "x"}},
		{"db.a.find(\n{a:1},\n{b:1}\n)", []string{"db.a.find(\n{a:1},\n{b:1}\n)"}},
		{"db.a.find({a: '中文😀'}); db.b.drop()", []string{"db.a.find({a: '中文😀'})", "db.b.drop()"}},
		// 与服务端 mshell 一致：行尾是运算符时续行；下一行以 . 或 ?. 开头时续行；以 ? : && 等开头的行是新语句
		{"x = a ?\n  b :\n  c", []string{"x = a ?\n  b :\n  c"}},
		{"db.a.find()\n  ?.sort({})\n  // 注释\n  .limit(1)", []string{"db.a.find()\n  ?.sort({})\n  // 注释\n  .limit(1)"}},
		{"x = a\n  ? b\n  : c", []string{"x = a", "? b", ": c"}},
		{"x = 1\n.5", []string{"x = 1", ".5"}},
		{"x++\ny", []string{"x++\ny"}},
		{"db.a.insertOne({a: [1, 2,\n3]})", []string{"db.a.insertOne({a: [1, 2,\n3]})"}},
	}
	for i, c := range cases {
		checkStatements(t, fmt.Sprintf("mongo#%d", i), c.in, Split(LangMongo, c.in), c.want)
	}
}

func TestSplitRedis(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"GET a\nSET b 1", []string{"GET a", "SET b 1"}},
		{"  GET a  \n\n# 注释\nPING", []string{"GET a", "PING"}},
		{"SET k \"a b\\\" c\"\nGET k", []string{"SET k \"a b\\\" c\"", "GET k"}},
		{"ZADD z 1 a \\\n  2 b\nZCARD z", []string{"ZADD z 1 a \\\n  2 b", "ZCARD z"}},
		{"SET k '中文 😀'", []string{"SET k '中文 😀'"}},
		// 与服务端 rsyntax 一致：引号里的换行不切断命令，没闭合的引号一直到文本末尾；引号外行尾的反斜杠续行
		{"SET k \"未闭合\nGET x", []string{"SET k \"未闭合\nGET x"}},
		{"SET k '多\n行'\nGET k", []string{"SET k '多\n行'", "GET k"}},
		{"SET a\\\nb\nGET b", []string{"SET a\\\nb", "GET b"}},
		{"\r\nGET a\r\nGET b\r\n", []string{"GET a", "GET b"}},
		{"ECHO a#b", []string{"ECHO a#b"}},
		{"", nil},
		{"# 只有注释", nil},
		{"SET k v ;", []string{"SET k v ;"}},
		{"HSET h f1 v1 f2 v2", []string{"HSET h f1 v1 f2 v2"}},
	}
	for i, c := range cases {
		checkStatements(t, fmt.Sprintf("redis#%d", i), c.in, Split(LangRedis, c.in), c.want)
	}
}

func TestSplitES(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"GET _cat/indices\nGET _cluster/health", []string{"GET _cat/indices", "GET _cluster/health"}},
		{"GET idx/_search\n{\n  \"query\": {\"match_all\": {}}\n}\n\nGET idx/_count", []string{"GET idx/_search\n{\n  \"query\": {\"match_all\": {}}\n}", "GET idx/_count"}},
		{"# 注释\nPOST idx/_doc\n{\"a\": 1}\n// 另一条注释\nDELETE idx", []string{"POST idx/_doc\n{\"a\": 1}", "DELETE idx"}},
		{"POST _bulk\n{\"index\":{}}\n{\"a\":1}\n", []string{"POST _bulk\n{\"index\":{}}\n{\"a\":1}"}},
		{"GET idx/_search\n{\"query\": {\"match\": {\"text\": \"GET x\"}}}", []string{"GET idx/_search\n{\"query\": {\"match\": {\"text\": \"GET x\"}}}"}},
		{"get idx/_search", []string{"get idx/_search"}},
		{"POST _scripts/s\n{\"script\": {\"source\": \"\"\"\nGET y\n\"\"\"}}", []string{"POST _scripts/s\n{\"script\": {\"source\": \"\"\"\nGET y\n\"\"\"}}"}},
		{"PUT idx\n{\n  \"mappings\": {}\n", []string{"PUT idx\n{\n  \"mappings\": {}"}},
		{"孤儿行\nGET a", []string{"孤儿行", "GET a"}},
		{"GET idx/_search\n{\"q\": \"中文😀\"}", []string{"GET idx/_search\n{\"q\": \"中文😀\"}"}},
		{"HEAD idx\nPUT idx2", []string{"HEAD idx", "PUT idx2"}},
		// 与服务端、网页版一致只看三引号：请求体括号没配平、块注释没闭合时，下一个方法行照样开始新请求
		{"POST a/_search\n{\n  \"query\": {\nGET b/_search\n{}", []string{"POST a/_search\n{\n  \"query\": {", "GET b/_search\n{}"}},
		{"POST a/_doc\n{\"x\": [1,\n  GET b", []string{"POST a/_doc\n{\"x\": [1,", "GET b"}},
		{"POST a\n/* 块注释\nGET b\n*/", []string{"POST a\n/* 块注释", "GET b\n*/"}},
		{"POST a\n{\"s\": \"未闭合\nGET b", []string{"POST a\n{\"s\": \"未闭合", "GET b"}},
		{"GET _search # 全部\n{} // 尾注释", []string{"GET _search # 全部\n{} // 尾注释"}},
	}
	for i, c := range cases {
		checkStatements(t, fmt.Sprintf("es#%d", i), c.in, Split(LangES, c.in), c.want)
	}
}

func TestStatementAt(t *testing.T) {
	src := "SELECT 1;\nSELECT 2;\n\nSELECT 3"
	at := func(pos int) string {
		s, e, ok := StatementAt(LangMySQL, src, pos)
		if !ok {
			return "<none>"
		}
		u := utf16.Encode([]rune(src))
		return string(utf16.Decode(u[s:e]))
	}
	// 19 是第二条分号后的换行处（同一行，仍算第二条），20 是空行（后面到下一条只有空白，取下一条）
	for pos, want := range map[int]string{3: "SELECT 1", 9: "SELECT 1", 12: "SELECT 2", 19: "SELECT 2", 20: "SELECT 3", 21: "SELECT 3", len(src): "SELECT 3", 0: "SELECT 1"} {
		if got := at(pos); got != want {
			t.Errorf("pos %d：%q，期望 %q", pos, got, want)
		}
	}
	zh := "SELECT '中文😀';\nSELECT 2"
	s, e, ok := StatementAt(LangPostgres, zh, u16Len("SELECT '中文😀';\nSEL"))
	if !ok || s != u16Len("SELECT '中文😀';\n") || e != u16Len(zh) {
		t.Fatalf("UTF-16 偏移：%d %d %v", s, e, ok)
	}
	if _, _, ok := StatementAt(LangMySQL, "  -- 只有注释", 2); ok {
		t.Fatal("没有语句时应返回 false")
	}
	ms, me, ok := StatementAt(LangRedis, "GET a\nGET b", 8)
	if !ok || ms != 6 || me != 11 {
		t.Fatalf("redis 当前语句 %d %d", ms, me)
	}
	// ES 请求体括号没配平：光标在后一条上只取后一条（与服务端执行时切分一致，不会把两条一起发出）
	es := "POST a/_search\n{\n  \"query\": {\nGET b/_search\n{}"
	if s, e, ok := StatementAt(LangES, es, len(es)-1); !ok || es[s:e] != "GET b/_search\n{}" {
		t.Fatalf("es 当前语句 %d %d", s, e)
	}
	if s, e, ok := StatementAt(LangES, es, 3); !ok || es[s:e] != "POST a/_search\n{\n  \"query\": {" {
		t.Fatalf("es 前一条 %d %d", s, e)
	}
}

func TestSignature(t *testing.T) {
	sig := func(l, src string) Signature {
		return SignatureAt(l, strings.Replace(src, "|", "", 1), u16Len(src[:strings.Index(src, "|")]))
	}
	s := sig(LangMySQL, "SELECT SUBSTRING(name, 2|")
	if s.Label != "SUBSTRING(str, pos, [len])" || s.Active != 1 || len(s.Params) != 3 {
		t.Fatalf("SUBSTRING：%+v", s)
	}
	s = sig(LangMySQL, "SELECT CONCAT('a', 'b', 'c', |")
	if s.Active != 2 || s.Params[s.Active] != "..." {
		t.Fatalf("可变参数：%+v", s)
	}
	s = sig(LangMySQL, "SELECT ROUND((a + |b), 2)")
	if !strings.HasPrefix(s.Label, "ROUND(") || s.Active != 0 {
		t.Fatalf("外层函数：%+v", s)
	}
	s = sig(LangMySQL, "SELECT 'COUNT(|'")
	if s.Label != "" || s.Active != -1 || s.Params == nil {
		t.Fatalf("字符串里不提示：%+v", s)
	}
	s = sig(LangPostgres, "select date_trunc('day', |now())")
	if s.Label != "date_trunc(field, source, [time_zone])" || s.Active != 1 {
		t.Fatalf("PG：%+v", s)
	}
	s = sig(LangSQLite, "select substr(x, |")
	if s.Label != "substr(X, Y, [Z])" || s.Active != 1 {
		t.Fatalf("SQLite：%+v", s)
	}
	s = sig(LangMongo, "db.users.find({ a: 1 }, |")
	if s.Label != "find(filter, projection, options)" || s.Active != 1 {
		t.Fatalf("mongo：%+v", s)
	}
	s = sig(LangMongo, "db.users.find({ a: { $in: [1, 2] }|")
	if s.Label != "find(filter, projection, options)" || s.Active != 0 {
		t.Fatalf("mongo 嵌套：%+v", s)
	}
	s = sig(LangMongo, "db.users.find().sort(|")
	if s.Label != "sort(sort)" {
		t.Fatalf("mongo 游标：%+v", s)
	}
	s = sig(LangMongo, "x = ObjectId(|")
	if s.Label != "ObjectId(hex)" {
		t.Fatalf("mongo 构造：%+v", s)
	}
	s = sig(LangRedis, "SET k |")
	if !strings.HasPrefix(s.Label, "SET key value") || s.Active != 1 {
		t.Fatalf("redis：%+v", s)
	}
	s = sig(LangRedis, "DEL a b c |")
	if s.Params[s.Active] != "[key ...]" {
		t.Fatalf("redis 可变参数：%+v", s)
	}
	s = sig(LangRedis, "CLIENT KILL |")
	if !strings.HasPrefix(s.Label, "CLIENT KILL") {
		t.Fatalf("redis 两词命令：%+v", s)
	}
	if s := sig(LangES, "GET x|"); s.Label != "" || s.Active != -1 {
		t.Fatalf("es 不提示：%+v", s)
	}
}

func bigSQL() string {
	var b strings.Builder
	for b.Len() < 1<<20 {
		b.WriteString("SELECT u.id, u.name, count(*) AS n FROM users u JOIN orders o ON o.user_id = u.id WHERE u.email LIKE '%@x.com' -- 注释\n  AND o.total > 10.5 GROUP BY u.id ORDER BY n DESC;\n")
	}
	return b.String()
}

func BenchmarkTokens1MB(b *testing.B) {
	src := bigSQL()
	b.SetBytes(int64(len(src)))
	for i := 0; i < b.N; i++ {
		Tokens(LangMySQL, src, -1, -1)
	}
}

func TestTokensSpeed(t *testing.T) {
	src := bigSQL()
	start := time.Now()
	toks := Tokens(LangMySQL, src, -1, -1)
	el := time.Since(start)
	if len(toks) < 100000 {
		t.Fatalf("记号太少：%d", len(toks))
	}
	limit := 500 * time.Millisecond // 本机约 20 ms；CI 的 Windows 机器慢好几倍，留足余量，只防退化成平方级
	if raceEnabled {
		limit *= 20
	}
	if el > limit {
		t.Fatalf("1 MB SQL 着色用了 %v", el)
	}
	t.Logf("1 MB SQL 着色 %v，%d 个记号", el, len(toks))
}
