package grid

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
)

var _ = golden.Updating

func mustJSON(t *testing.T, s string) any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("测试数据不是 JSON：%s：%v", s, err)
	}
	return v
}

func rowsJSON(t *testing.T, s string) [][]any {
	t.Helper()
	v := mustJSON(t, s).([]any)
	out := make([][]any, len(v))
	for i, r := range v {
		out[i] = r.([]any)
	}
	return out
}

// ---------- 与网页版 model.test.ts 逐条对照 ----------

func TestTSVFromWeb(t *testing.T) {
	got := ParseTSV("a\tb\r\n\"多行\n内容\"\t\"有\"\"引号\"\"\"\r\n")
	want := [][]string{{"a", "b"}, {"多行\n内容", "有\"引号\""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Excel 风格的多行单元格与引号：%q", got)
	}
	rows := [][]string{{"x\ty", "line1\nline2", "q\""}, {"", "plain", "1"}}
	if back := ParseTSV(ToTSV(rows)); !reflect.DeepEqual(back, rows) {
		t.Fatalf("往返：%q", back)
	}
	if got := ParseTSV("hello"); !reflect.DeepEqual(got, [][]string{{"hello"}}) {
		t.Fatalf("单个值：%q", got)
	}
}

func TestChangesetFromWeb(t *testing.T) {
	cols := []Column{{Name: "id", Type: "INT", Kind: "int", Origin: "id", Table: "t", PK: true}, {Name: "n", Type: "TEXT", Kind: "text", Origin: "name", Table: "t"}}
	req := ChangesetRequest{DB: "app", Table: "t", Key: []string{"id"}, Columns: cols, Edits: []Edit{
		{Op: "update", Orig: []any{"1", "a"}, Set: [][]any{{float64(1), "A"}}},
		{Op: "insert", Values: []any{map[string]any{"$default": true}, "new"}},
		{Op: "delete", Orig: []any{"2", "b"}},
	}}
	out, err := Changeset(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	want := `{"changes":[{"op":"update","key":{"id":"1"},"set":{"name":"A"},"old":{"name":"a"}},{"op":"insert","values":{"name":"new"}},{"op":"delete","key":{"id":"2"}}],"db":"app","dry_run":false,"key":["id"],"table":"t"}`
	if string(b) != want {
		t.Fatalf("改、增、删：\n%s\n%s", b, want)
	}
}

func TestCopyFromWeb(t *testing.T) {
	cols := []Column{{Name: "id", Type: "INT", Kind: "int"}, {Name: "s", Type: "VARCHAR", Kind: "string"}}
	got, err := Copy(CopyRequest{Format: "insert", Columns: cols, Rows: [][]any{{"1", "it's"}, {"2", nil}}, Dialect: "mysql", Table: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "INSERT INTO `t` (`id`, `s`) VALUES (1, 'it''s');\nINSERT INTO `t` (`id`, `s`) VALUES (2, NULL);"; got != want {
		t.Fatalf("INSERT：\n%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "where", Columns: cols, Rows: [][]any{{"1", nil}}, Dialect: "sqlite"})
	if got != `("id" = 1 AND "s" IS NULL)` {
		t.Fatalf("WHERE：%s", got)
	}
}

// ---------- 复制：每种格式 × 三种方言 ----------

func TestCopyFormats(t *testing.T) {
	cols := []Column{{Name: "id", Kind: "int", Origin: "id"}, {Name: "名称", Kind: "string", Origin: "name"}, {Name: "data", Kind: "binary"}, {Name: "amount", Kind: "decimal"}}
	rows := rowsJSON(t, `[["1", "a\tb \"q\"", {"$bin": "AQL/", "len": 3}, "12.50"], ["2", null, {"$hex": "0xff"}, "abc"], ["3", "x|y\nz", {"$default": true}, {"$trunc": "前缀", "len": 9999}]]`)
	cases := []struct {
		format, dialect, want string
	}{
		{"tsv", "mysql", "1\t\"a\tb \"\"q\"\"\"\t0x0102FF\t12.50\n2\t\t0xFF\tabc\n3\t\"x|y\nz\"\t\t前缀"},
		{"csv", "mysql", "id,name,data,amount\n1,\"a\tb \"\"q\"\"\",0x0102FF,12.50\n2,,0xFF,abc\n3,\"x|y\nz\",,前缀"},
		{"markdown", "mysql", "| id | name | data | amount |\n| --- | --- | --- | --- |\n| 1 | a\tb \"q\" | 0x0102FF | 12.50 |\n| 2 | NULL | 0xFF | abc |\n| 3 | x\\|y<br>z |  | 前缀 |"},
		{"insert", "mysql", "INSERT INTO `orders` (`id`, `name`, `data`, `amount`) VALUES (1, 'a\tb \"q\"', 0x0102ff, 12.50);\n" +
			"INSERT INTO `orders` (`id`, `name`, `data`, `amount`) VALUES (2, NULL, 0xff, 'abc');\n" +
			"INSERT INTO `orders` (`id`, `name`, `data`, `amount`) VALUES (3, 'x|y\\nz', DEFAULT, '前缀');"},
		{"insert", "sqlite", "INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (1, 'a\tb \"q\"', X'0102ff', 12.50);\n" +
			"INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (2, NULL, X'ff', 'abc');\n" +
			"INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (3, 'x|y\nz', DEFAULT, '前缀');"},
		{"insert", "postgres", "INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (1, 'a\tb \"q\"', '\\x0102ff'::bytea, 12.50);\n" +
			"INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (2, NULL, '\\xff'::bytea, 'abc');\n" +
			"INSERT INTO \"orders\" (\"id\", \"name\", \"data\", \"amount\") VALUES (3, 'x|y\nz', DEFAULT, '前缀');"},
		{"where", "mysql", "(`id` = 1 AND `name` = 'a\tb \"q\"' AND `data` = 0x0102ff AND `amount` = 12.50) OR (`id` = 2 AND `name` IS NULL AND `data` = 0xff AND `amount` = 'abc') OR (`id` = 3 AND `name` = 'x|y\\nz' AND `data` = DEFAULT AND `amount` = '前缀')"},
		{"where", "sql:postgres", "(\"id\" = 1 AND \"name\" = 'a\tb \"q\"' AND \"data\" = '\\x0102ff'::bytea AND \"amount\" = 12.50) OR (\"id\" = 2 AND \"name\" IS NULL AND \"data\" = '\\xff'::bytea AND \"amount\" = 'abc') OR (\"id\" = 3 AND \"name\" = 'x|y\nz' AND \"data\" = DEFAULT AND \"amount\" = '前缀')"},
	}
	for _, c := range cases {
		got, err := Copy(CopyRequest{Format: c.format, Dialect: c.dialect, Columns: cols, Rows: rows, Table: "orders", DB: "ignored"})
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s/%s：\n得到 %q\n期望 %q", c.format, c.dialect, got, c.want)
		}
	}
}

func TestCopyJSON(t *testing.T) {
	cols := []Column{{Name: "id", Kind: "int"}, {Name: "s"}, {Name: "s"}}
	got, err := Copy(CopyRequest{Format: "json", Columns: cols, Rows: rowsJSON(t, `[["1", "<b>& ", null], ["2", null]]`)})
	if err != nil {
		t.Fatal(err)
	}
	want := "[\n  {\n    \"id\": \"1\",\n    \"s\": null\n  },\n  {\n    \"id\": \"2\",\n    \"s\": null\n  }\n]"
	if got != want {
		t.Fatalf("JSON（同名列后者覆盖、行不够补 NULL）：\n%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "json", Columns: []Column{{Name: "x"}}, Rows: rowsJSON(t, `[["<b>& \"\\\n"]]`)})
	if want := "[\n  {\n    \"x\": \"<b>& \\\"\\\\\\n\"\n  }\n]"; got != want {
		t.Fatalf("JSON 转义与 JSON.stringify 一致：\n%s", got)
	}
	if got, _ := Copy(CopyRequest{Format: "json", Columns: cols}); got != "[]" {
		t.Fatalf("空：%s", got)
	}
}

func TestCopyUpdate(t *testing.T) {
	cols := []Column{{Name: "id", Kind: "int"}, {Name: "s", Kind: "string"}}
	rows := [][]any{{"1", "a"}, {"2", nil}}
	got, _ := Copy(CopyRequest{Format: "update", Columns: cols, Rows: rows, Table: "t", Key: []string{"id"}, KeyRows: [][]any{{"1"}, {"2"}}})
	want := "UPDATE `t` SET `id` = 1, `s` = 'a' WHERE `id` = 1;\nUPDATE `t` SET `id` = 2, `s` = NULL WHERE `id` = 2;"
	if got != want {
		t.Fatalf("UPDATE（键列在所选列里时按它的种类写键值，数值不加引号，与网页版一致）：\n%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "update", Columns: cols[1:], Rows: [][]any{{"a"}}, Table: "t", Key: []string{"id"}, KeyRows: [][]any{{"9"}}, KeyColumns: []Column{{Name: "id", Kind: "int"}}})
	if got != "UPDATE `t` SET `s` = 'a' WHERE `id` = 9;" {
		t.Fatalf("键列不在所选列里时按 key_columns 的种类：%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "update", Columns: cols[1:], Rows: [][]any{{"a"}}, Table: "t", Key: []string{"id"}, KeyRows: [][]any{{"9"}}})
	if got != "UPDATE `t` SET `s` = 'a' WHERE `id` = '9';" {
		t.Fatalf("不知道键列种类时按字符串：%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "update", Columns: cols, Rows: rows, Table: "t", Key: []string{"id"}})
	if got != want {
		t.Fatalf("没给 key_rows 时从行里取键值：\n%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "update", Columns: cols[1:], Rows: [][]any{{"a"}}})
	if got != "UPDATE `table_name` SET `s` = 'a' WHERE /* 条件 */;" {
		t.Fatalf("没有键：%s", got)
	}
	got, _ = Copy(CopyRequest{Format: "update", Columns: cols[1:], Rows: [][]any{{"a"}}, Key: []string{"id"}})
	if got != "UPDATE `table_name` SET `s` = 'a' WHERE `id` = NULL;" {
		t.Fatalf("键列不在所选列里又没给键值（同网页版）：%s", got)
	}
	if _, err := Copy(CopyRequest{Format: "xml"}); err == nil {
		t.Fatal("不认识的格式应报错")
	}
}

func TestQuoting(t *testing.T) {
	if got := QuoteString("a\\b'c\x00\n\r\x1a", MySQL); got != `'a\\b''c\0\n\r\Z'` {
		t.Fatalf("MySQL 字符串：%s", got)
	}
	if got := QuoteString("a\\b'c", SQLite); got != `'a\b''c'` {
		t.Fatalf("SQLite 字符串：%s", got)
	}
	if QuoteIdent("a`b", MySQL) != "`a``b`" || QuoteIdent(`a"b`, Postgres) != `"a""b"` {
		t.Fatal("标识符引用不对")
	}
	if HexLiteral("", MySQL) != "''" || HexLiteral("0xAB", SQLite) != "X'AB'" || HexLiteral("ab", Postgres) != `'\xab'::bytea` {
		t.Fatal("十六进制字面量不对")
	}
	for s, want := range map[string]bool{"1": true, "-1.5": true, ".5": true, "1e10": true, " 2 ": true, "1.": true, "abc": false, "": false, "0x1": false, "1e": false} {
		if IsNumericText(s) != want {
			t.Errorf("IsNumericText(%q) 应为 %v", s, want)
		}
	}
	if got := FilterFor(Column{Name: "n", Origin: "name", Kind: "string"}, "x", Postgres); got != `"name" = 'x'` {
		t.Fatalf("按此值筛选：%s", got)
	}
}

// ---------- 粘贴 ----------

func TestParsePaste(t *testing.T) {
	cases := []struct {
		in   string
		want [][]string
	}{
		{"a\tb\nc\td\n", [][]string{{"a", "b"}, {"c", "d"}}},
		{"a,b\nc,d", [][]string{{"a", "b"}, {"c", "d"}}},
		{"name,note\n\"Smith, J\",\"多行\n备注\"\nLee,\"说 \"\"你好\"\"\"\n", [][]string{{"name", "note"}, {"Smith, J", "多行\n备注"}, {"Lee", "说 \"你好\""}}},
		{"Hello, world", [][]string{{"Hello, world"}}},
		{"a,b\tc\nd,e\tf", [][]string{{"a,b", "c"}, {"d,e", "f"}}},
		{"x,y\nsingle\nz,w", [][]string{{"x", "y"}, {"single"}, {"z", "w"}}},
		{"one\ntwo, three\nfour", [][]string{{"one"}, {"two, three"}, {"four"}}},
		{"", [][]string{}},
		{"a\r\nb\r\n\r\n", [][]string{{"a"}, {"b"}}},
	}
	for _, c := range cases {
		got := ParsePaste(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParsePaste(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// ---------- 单元格文本 ----------

func TestCellText(t *testing.T) {
	long := strings.Repeat("长", 310)
	cases := []struct {
		v                    string
		text, display, style string
	}{
		{`null`, "", "NULL", "null"},
		{`"123.45"`, "123.45", "123.45", ""},
		{`"a\r\nb\tc\rd"`, "a\r\nb\tc\rd", "a ↵ b c\rd", ""},
		{`{"$bin": "AQID", "len": 3}`, "0x010203", "0x010203", "special"},
		{`{"$bin": "AAECAwQFBgcICQoLDA0ODxAR", "len": 4096}`, "0x000102030405060708090A0B0C0D0E0F1011", "0x000102030405060708090A0B0C0D0E0F… (4096 B)", "special"},
		{`{"$trunc": "前64KB\n…", "len": 1048576}`, "前64KB\n…", "前64KB ↵ ……", "special"},
		{`{"$default": true}`, "", "DEFAULT", "special"},
		{`{"$hex": "0xabCD"}`, "0xABCD", "0xABCD", "special"},
		{`{"$json": {"b": [1, 2.5, "x"], "a": null}}`, "{\n  \"a\": null,\n  \"b\": [\n    1,\n    2.5,\n    \"x\"\n  ]\n}", `{"a":null,"b":[1,2.5,"x"]}`, "special"},
		{`{"$ext": "ObjectId", "v": "65f0c0ffee0000000000abcd"}`, "65f0c0ffee0000000000abcd", "ObjectId('65f0c0ffee0000000000abcd')", "special"},
		{`{"$ext": "Date", "v": "2026-12-01T08:30:00.000Z"}`, "2026-12-01T08:30:00.000Z", "2026-12-01T08:30:00.000Z", "special"},
		{`{"$ext": "Int64", "v": "9007199254740993"}`, "9007199254740993", "9007199254740993", "special"},
		{`{"$ext": "Decimal128", "v": "1.10"}`, "1.10", "1.10", "special"},
		{`{"$ext": "UUID", "v": "123e4567-e89b-12d3-a456-426614174000"}`, "123e4567-e89b-12d3-a456-426614174000", "UUID('123e4567-e89b-12d3-a456-426614174000')", "special"},
		{`{"$ext": "Timestamp", "v": "{\"t\":1,\"i\":2}"}`, `{"t":1,"i":2}`, `Timestamp({"t":1,"i":2})`, "special"},
		{`{"$ext": "Binary", "v": "AQI="}`, "AQI=", "Binary(AQI=)", "special"},
		{`{"$ext": "MinKey", "v": ""}`, "", "MinKey", "special"},
		{`{"$ext": "Code", "v": "function(){}"}`, "function(){}", "Code(function(){})", "special"},
		{`{"$ext": "Regex", "v": "/^a/i"}`, "/^a/i", "/^a/i", "special"},
		{`{"$none": true}`, "", "", "none"},
		{`12`, "12", "12", ""},
		{`true`, "true", "true", ""},
	}
	for _, c := range cases {
		got := Cell(mustJSON(t, c.v), "")
		if got.Text != c.text || got.Display != c.display || got.Style != c.style {
			t.Errorf("Cell(%s) = %+v，期望 {%q %q %q}", c.v, got, c.text, c.display, c.style)
		}
	}
	got := Cell(long, "text")
	if []rune(got.Display)[299] != '长' || len([]rune(got.Display)) != 300 || got.Text != long {
		t.Fatalf("长文本显示截到 300 个字")
	}
	emoji := strings.Repeat("a", 299) + "😀b"
	if got := DisplayText(emoji); got != strings.Repeat("a", 299) {
		t.Fatalf("不切开代理对：%q", got)
	}
	if DisplayText(float64(1e21)) != "1e+21" || DisplayText(float64(1e20)) != "100000000000000000000" || DisplayText(1.5e-7) != "1.5e-7" {
		t.Fatal("数值按 JavaScript 的格式显示")
	}
	if TextWidth("ab中文") != 6 {
		t.Fatal("宽度估算")
	}
}

// ---------- 编辑文本转值 ----------

func TestParseValue(t *testing.T) {
	type tc struct {
		text, kind string
		nullable   bool
		orig       string
		want       string // 期望值的 JSON；空串表示期望报错
	}
	cases := []tc{
		{"hello", "string", true, `"x"`, `"hello"`},
		{"", "string", true, `"x"`, `""`},
		{"", "text", true, `null`, `""`},
		{"0x0A ff 10", "binary", true, `null`, `{"$bin":"Cv8Q","len":3}`},
		{"", "binary", false, `null`, `{"$bin":"","len":0}`},
		{"abc", "binary", true, `null`, ""},
		{"zz", "binary", true, `null`, ""},
		{"01 02", "", true, `{"$bin":"AQ==","len":1}`, `{"$bin":"AQI=","len":2}`},
		{"{\n \"a\": [1, 2.50] }", "json", true, `null`, `"{\"a\":[1,2.50]}"`},
		{"  ", "json", true, `null`, `"  "`},
		{"{a:1}", "json", true, `null`, ""},
		{" 42 ", "int", false, `"1"`, `"42"`},
		{"", "int", true, `"1"`, `null`},
		{"", "decimal", false, `"1"`, ""},
		{"1.2.3", "decimal", true, `"1"`, ""},
		{"-1.5e3", "float", false, `"1"`, `"-1.5e3"`},
		{"TRUE", "bool", false, `"1"`, `"1"`},
		{"false", "bool", false, `"1"`, `"0"`},
		{"65F0C0FFEE0000000000ABCD", "", true, `{"$ext":"ObjectId","v":"65f0c0ffee0000000000abcd"}`, `{"$ext":"ObjectId","v":"65f0c0ffee0000000000abcd"}`},
		{"65f0", "", true, `{"$ext":"ObjectId","v":"x"}`, ""},
		{"2026-12-01 08:30:00", "", true, `{"$ext":"Date","v":"x"}`, `{"$ext":"Date","v":"2026-12-01T08:30:00.000Z"}`},
		{"2026-12-01T16:30:00+08:00", "", true, `{"$ext":"Date","v":"x"}`, `{"$ext":"Date","v":"2026-12-01T08:30:00.000Z"}`},
		{"2026-12-01", "", true, `{"$ext":"Date","v":"x"}`, `{"$ext":"Date","v":"2026-12-01T00:00:00.000Z"}`},
		{"昨天", "", true, `{"$ext":"Date","v":"x"}`, ""},
		{"2147483647", "", true, `{"$ext":"Int32","v":"1"}`, `{"$ext":"Int32","v":"2147483647"}`},
		{"2147483648", "", true, `{"$ext":"Int32","v":"1"}`, ""},
		{"+9223372036854775807", "", true, `{"$ext":"Int64","v":"1"}`, `{"$ext":"Int64","v":"9223372036854775807"}`},
		{"1.5", "", true, `{"$ext":"Int64","v":"1"}`, ""},
		{"1e3", "", true, `{"$ext":"Double","v":"1"}`, `{"$ext":"Double","v":"1e3"}`},
		{"-infinity", "", true, `{"$ext":"Double","v":"1"}`, `{"$ext":"Double","v":"-Infinity"}`},
		{"abc", "", true, `{"$ext":"Double","v":"1"}`, ""},
		{"123.4500", "", true, `{"$ext":"Decimal128","v":"1"}`, `{"$ext":"Decimal128","v":"123.4500"}`},
		{"123E4567E89B12D3A456426614174000", "", true, `{"$ext":"UUID","v":"x"}`, `{"$ext":"UUID","v":"123e4567-e89b-12d3-a456-426614174000"}`},
		{"not-a-uuid", "", true, `{"$ext":"UUID","v":"x"}`, ""},
		{"/a+/i", "", true, `{"$ext":"Regex","v":"x"}`, `{"$ext":"Regex","v":"/a+/i"}`},
		{`{"x": [1, {"y": 12345678901234567890}]}`, "", true, `{"$json":{}}`, `{"$json":{"x":[1,{"y":12345678901234567890}]}}`},
		{`[1, 2]`, "document", true, `null`, `{"$json":[1,2]}`},
		{`{"x": }`, "object", true, `null`, ""},
		{"", "document", true, `{"$json":{}}`, `""`},
	}
	for _, c := range cases {
		got, err := ParseValue(c.text, c.kind, c.nullable, mustJSON(t, c.orig))
		if c.want == "" {
			if err == nil {
				t.Errorf("ParseValue(%q, %s, orig=%s) 应报错，得到 %v", c.text, c.kind, c.orig, got)
			} else if _, ok := apperr.As(err); !ok {
				t.Errorf("错误应是 apperr：%v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseValue(%q, %s, orig=%s) 报错：%v", c.text, c.kind, c.orig, err)
			continue
		}
		if g := compactJSON(got); g != c.want {
			t.Errorf("ParseValue(%q, %s, orig=%s) = %s，期望 %s", c.text, c.kind, c.orig, g, c.want)
		}
	}
	_, err := ParseValue("{\n\"a\": 1,\n}", "json", true, nil)
	if err == nil || !strings.Contains(err.Error(), "第 3 行") {
		t.Fatalf("JSON 错误带行号：%v", err)
	}
}

// ---------- 变更集 ----------

func TestChangesetRules(t *testing.T) {
	raw := json.RawMessage(`{
		"db": "app", "table": "users", "key": ["id"],
		"columns": [
			{"name": "id", "kind": "int", "origin": "id", "table": "users"},
			{"name": "名字", "kind": "string", "origin": "name", "table": "users"},
			{"name": "cnt", "kind": "int"},
			{"name": "avatar", "kind": "binary", "origin": "avatar", "table": "users"}
		],
		"edits": [
			{"op": "delete", "orig": ["9", "z", "0", null]},
			{"op": "update", "orig": ["12345678901234567890", "a", "3", null], "set": [[1, "b"], [2, "4"], [3, {"$hex": "ABCD"}]]},
			{"op": "update", "orig": ["2", "a", "3", null], "set": [[1, "a"], [2, "9"]]},
			{"op": "update", "orig": ["9", "z", "0", null], "set": [[1, "will be dropped"]]},
			{"op": "insert", "values": [{"$default": true}, "new", "7", null]},
			{"op": "insert", "values": [{"$default": true}, {"$default": true}]},
			{"op": "delete", "orig": ["1", "q", "0", null]}
		]
	}`)
	req, err := DecodeChangeset(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Changeset(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out["changes"])
	want := `[{"op":"update","key":{"id":"12345678901234567890"},"set":{"avatar":{"$hex":"ABCD"},"name":"b"},"old":{"avatar":null,"name":"a"}},` +
		`{"op":"insert","values":{"avatar":null,"name":"new"}},{"op":"insert","values":{}},` +
		`{"op":"delete","key":{"id":"9"}},{"op":"delete","key":{"id":"1"}}]`
	if string(b) != want {
		t.Fatalf("跳过规则与顺序：\n%s\n%s", b, want)
	}
	if out["dry_run"] != false || out["db"] != "app" || out["table"] != "users" {
		t.Fatalf("请求体：%v", out)
	}
	// 键列不在结果列里
	req.Key = []string{"uid"}
	if _, err := Changeset(req); err == nil {
		t.Fatal("键列不在结果列里应报错")
	}
	// 没有键时不能改
	req.Key = nil
	if _, err := Changeset(req); err == nil {
		t.Fatal("没有键列时 update/delete 应报错")
	}
	// 只插入不需要键
	if _, err := Changeset(ChangesetRequest{Table: "t", Columns: []Column{{Name: "a", Table: "t"}}, Edits: []Edit{{Op: "insert", Values: []any{"1"}}}}); err != nil {
		t.Fatal(err)
	}
	// 列下标越界、op 不对
	bad := []Edit{{Op: "update", Orig: []any{"1"}, Set: [][]any{{float64(5), "x"}}}}
	if _, err := Changeset(ChangesetRequest{Key: []string{"a"}, Columns: []Column{{Name: "a", Table: "t"}}, Edits: bad}); err == nil {
		t.Fatal("列下标越界应报错")
	}
	if _, err := Changeset(ChangesetRequest{Columns: []Column{{Name: "a"}}, Edits: []Edit{{Op: "upsert"}}}); err == nil {
		t.Fatal("不认识的 op 应报错")
	}
	// 结果列都没有来源信息（文档结果）：按列名照常生成
	doc := ChangesetRequest{Key: []string{"_id"}, Columns: []Column{{Name: "_id"}, {Name: "age"}},
		Edits: []Edit{{Op: "update", Orig: []any{map[string]any{"$ext": "ObjectId", "v": "65f0c0ffee0000000000abcd"}, "1"}, Set: [][]any{{float64(1), "2"}}}}}
	out, err = Changeset(doc)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(out["changes"])
	if string(b) != `[{"op":"update","key":{"_id":{"$ext":"ObjectId","v":"65f0c0ffee0000000000abcd"}},"set":{"age":"2"},"old":{"age":"1"}}]` {
		t.Fatalf("文档结果：%s", b)
	}
}

func TestDecodeKeepsNumbers(t *testing.T) {
	var p struct {
		Value any    `json:"value"`
		Kind  string `json:"kind"`
	}
	if err := Decode(json.RawMessage(`{"value": 12345678901234567890, "kind": "int"}`), &p); err != nil {
		t.Fatal(err)
	}
	if c := Cell(p.Value, p.Kind); c.Text != "12345678901234567890" || c.Style != "" {
		t.Fatalf("大整数不丢精度：%+v", c)
	}
	var req CopyRequest
	if err := Decode(json.RawMessage(`{"format":"insert","columns":[{"name":"n","kind":"int"}],"rows":[[12345678901234567890]],"table":"t"}`), &req); err != nil {
		t.Fatal(err)
	}
	if got, _ := Copy(req); got != "INSERT INTO `t` (`n`) VALUES (12345678901234567890);" {
		t.Fatalf("复制大整数：%s", got)
	}
	if err := Decode(json.RawMessage(`{"format":`), &req); err == nil {
		t.Fatal("坏参数应报错")
	}
}

// 三端（Windows 第一轮）按这种写法传 edits：row + set 对象、insert 的 values 对象。
func TestChangesetDesktopShape(t *testing.T) {
	raw := json.RawMessage(`{"db":"app","table":"t","key":["id"],
		"columns":[{"name":"id","kind":"int","origin":"id","table":"t","pk":true},{"name":"n","kind":"text","origin":"name","table":"t"},{"name":"big","kind":"int","origin":"big","table":"t"}],
		"edits":[
			{"op":"update","row":["1","a","9007199254740993"],"set":{"1":"A","2":12345678901234567890}},
			{"op":"insert","values":{"1":"new"}},
			{"op":"delete","row":["2","b",null]}]}`)
	req, err := DecodeChangeset(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Changeset(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	want := `{"changes":[{"op":"update","key":{"id":"1"},"set":{"big":12345678901234567890,"name":"A"},"old":{"big":"9007199254740993","name":"a"}},{"op":"insert","values":{"name":"new"}},{"op":"delete","key":{"id":"2"}}],"db":"app","dry_run":false,"key":["id"],"table":"t"}`
	if string(b) != want {
		t.Fatalf("三端写法：\n%s\n%s", b, want)
	}
	if _, err := DecodeChangeset(json.RawMessage(`{"edits":[{"op":"update","row":["1"],"set":{"x":"1"}}]}`)); err == nil {
		t.Fatal("列序号不是整数应报错")
	}
}

func TestCopyLanguage(t *testing.T) {
	cols := []Column{{Name: "id", Kind: "int"}, {Name: "s", Kind: "string"}}
	got, err := Copy(CopyRequest{Format: "where", Columns: cols, Rows: [][]any{{"1", "x"}}, Dialect: "mysql", Language: "sql:postgres"})
	if err != nil || got != `("id" = 1 AND "s" = 'x')` {
		t.Fatalf("language 应优先：%q %v", got, err)
	}
	if _, err := Copy(CopyRequest{Format: "insert", Columns: cols, Rows: [][]any{{"1", "x"}}, Language: "mongo"}); err == nil {
		t.Fatal("mongo 不能复制为 INSERT")
	}
	if got, err := Copy(CopyRequest{Format: "tsv", Columns: cols, Rows: [][]any{{"1", "x"}}, Language: "mongo"}); err != nil || got != "1\tx" {
		t.Fatalf("mongo 复制为 TSV：%q %v", got, err)
	}
}
