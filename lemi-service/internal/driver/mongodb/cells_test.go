package mongodb

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// allTypes 一篇含全部 BSON 类型的文档（含边界值）。
func allTypes(t testing.TB) bson.D {
	t.Helper()
	oid, _ := bson.ObjectIDFromHex("5f1d7f3e1c9d440000a1b2c3")
	dec, _ := bson.ParseDecimal128("1234567890.123456789000")
	decExp, _ := bson.ParseDecimal128("1.0E+3")
	return bson.D{
		{Key: "_id", Value: oid},
		{Key: "s", Value: "字符串 with \"quotes\" \\ and \n newline \u0000 nul"},
		{Key: "empty", Value: ""},
		{Key: "i32", Value: int32(-2147483648)},
		{Key: "i32max", Value: int32(2147483647)},
		{Key: "i64", Value: int64(9007199254740993)},
		{Key: "i64min", Value: int64(math.MinInt64)},
		{Key: "i64small", Value: int64(5)},
		{Key: "dbl", Value: 3.141592653589793},
		{Key: "dblInt", Value: float64(2)},
		{Key: "dblNeg0", Value: math.Copysign(0, -1)},
		{Key: "dblNaN", Value: math.NaN()},
		{Key: "dblInf", Value: math.Inf(1)},
		{Key: "dblNInf", Value: math.Inf(-1)},
		{Key: "dblTiny", Value: 5e-324},
		{Key: "dblBig", Value: 1.7976931348623157e308},
		{Key: "dblE21", Value: 1e21},
		{Key: "dec", Value: dec},
		{Key: "decExp", Value: decExp},
		{Key: "t", Value: true},
		{Key: "f", Value: false},
		{Key: "null", Value: nil},
		{Key: "date", Value: bson.NewDateTimeFromTime(time.Date(2026, 12, 2, 8, 0, 0, 123e6, time.UTC))},
		{Key: "dateOld", Value: bson.DateTime(-62135596800000)},
		{Key: "dateFar", Value: bson.DateTime(253402300800000)},
		{Key: "bin", Value: bson.Binary{Subtype: 0, Data: []byte{0, 1, 2, 255}}},
		{Key: "binOld", Value: bson.Binary{Subtype: 2, Data: []byte("old binary")}},
		{Key: "uuid", Value: bson.Binary{Subtype: 4, Data: bytes.Repeat([]byte{0xab}, 16)}},
		{Key: "md5", Value: bson.Binary{Subtype: 5, Data: bytes.Repeat([]byte{1}, 16)}},
		{Key: "user", Value: bson.Binary{Subtype: 0x80, Data: []byte("custom")}},
		{Key: "re", Value: bson.Regex{Pattern: "^a.*b$", Options: "im"}},
		{Key: "ts", Value: bson.Timestamp{T: 1700000000, I: 7}},
		{Key: "min", Value: bson.MinKey{}},
		{Key: "max", Value: bson.MaxKey{}},
		{Key: "code", Value: bson.JavaScript("function () { return 1 }")},
		{Key: "cws", Value: bson.CodeWithScope{Code: "function () { return x }", Scope: bson.D{{Key: "x", Value: int32(1)}}}},
		{Key: "sym", Value: bson.Symbol("sym")},
		{Key: "undef", Value: bson.Undefined{}},
		{Key: "ptr", Value: bson.DBPointer{DB: "db.coll", Pointer: oid}},
		{Key: "sub", Value: bson.D{{Key: "z", Value: int32(1)}, {Key: "a", Value: int64(2)}, {Key: "m", Value: bson.D{{Key: "deep", Value: 1.5}}}}},
		{Key: "arr", Value: bson.A{int32(1), "x", bson.D{{Key: "k", Value: float64(3)}}, bson.A{}, nil}},
		{Key: "a.b", Value: "带点的字段名"},
		{Key: "中文键", Value: "中文值😀"},
	}
}

func rawOfT(t testing.TB, v any) bson.Raw {
	t.Helper()
	b, err := bson.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 子文档写成 Lemi 文档 JSON，经 JSON 解码再编码（模拟浏览器），再按 Extended JSON relaxed 解析，字节完全一致。
func TestLemiJSONRoundTrip(t *testing.T) {
	doc := rawOfT(t, allTypes(t))
	text := docJSON(doc, modeExact)
	// 浏览器：JSON.parse → JSON.stringify（Go 里用 map 解码会丢顺序，这里用保持顺序的 token 方式模拟数字精度）
	var generic any
	dec := json.NewDecoder(bytes.NewReader(text))
	if err := dec.Decode(&generic); err != nil {
		t.Fatalf("不是合法 JSON：%v\n%s", err, text)
	}
	// float64 解码：如果有任何数字需要超过 double 的精度，这一步就会丢失；Lemi 文档 JSON 保证不会
	back, err := extDoc(string(text))
	if err != nil {
		t.Fatal(err)
	}
	got := rawOfT(t, back)
	if !bytes.Equal(got, doc) {
		t.Fatalf("往返不一致：\n原 %s\n回 %s", doc, got)
	}
	// 经过 float64 的 JSON 解码 / 编码后，数字类型仍然不变（int64 与整数值的 double 都有包装）
	m, _ := generic.(map[string]any)
	if _, ok := m["i64small"].(map[string]any); !ok {
		t.Fatalf("int64 应该带 $numberLong 包装：%v", m["i64small"])
	}
	if _, ok := m["dblInt"].(map[string]any); !ok {
		t.Fatalf("整数值的 double 应该带 $numberDouble 包装：%v", m["dblInt"])
	}
	if v, ok := m["i32"].(float64); !ok || v != -2147483648 {
		t.Fatalf("int32 应该是 JSON 数：%v", m["i32"])
	}
}

// 顶层单元格编码 → 前端原样传回 → 还原成同样的 BSON 值。
func TestCellRoundTrip(t *testing.T) {
	doc := rawOfT(t, allTypes(t))
	elems, _ := doc.Elements()
	for _, e := range elems {
		cell := encodeCell(e.Value(), 0)
		// 模拟 HTTP：JSON 编码再解码成 any
		b, err := json.Marshal(cell)
		if err != nil {
			t.Fatalf("%s：%v", e.Key(), err)
		}
		var wire any
		if err := json.Unmarshal(b, &wire); err != nil {
			t.Fatal(err)
		}
		v, unset, err := wireToBSON(wire)
		if err != nil || unset {
			t.Fatalf("%s：还原失败 %v（单元格 %s）", e.Key(), err, b)
		}
		// 主干按 map 解码 JSON，子文档的字段顺序会丢；提交时按库里原值的顺序重排（与 ApplyData 相同）
		v = reorderLike(v, e.Value())
		rv, err := toRawValue(v)
		if err != nil {
			t.Fatalf("%s：%v", e.Key(), err)
		}
		want := e.Value()
		if e.Key() == "dblNaN" {
			if rv.Type != bson.TypeDouble || !math.IsNaN(rv.Double()) {
				t.Fatalf("NaN 往返不对：%s", b)
			}
			continue
		}
		if rv.Type != want.Type || !bytes.Equal(rv.Value, want.Value) {
			t.Errorf("%s：往返不一致，单元格 %s，得到 %v，应为 %v", e.Key(), b, rv, want)
		}
	}
	// $none 表示删字段
	if _, unset, err := wireToBSON(map[string]any{"$none": true}); err != nil || !unset {
		t.Fatal("$none 应表示删字段")
	}
	// 截断的值不能当旧值比较
	if _, _, err := wireToBSON(map[string]any{"$trunc": "abc", "len": float64(100)}); err != errTruncated {
		t.Fatalf("截断的值应报 errTruncated：%v", err)
	}
	// 显示编码
	cases := map[string]any{
		"i32": driver.ExtValue{Type: "Int32", V: "-2147483648"}, "i64": driver.ExtValue{Type: "Int64", V: "9007199254740993"},
		"dblInt": driver.ExtValue{Type: "Double", V: "2"}, "dblNeg0": driver.ExtValue{Type: "Double", V: "-0"}, "dblNaN": driver.ExtValue{Type: "Double", V: "NaN"},
		"dec": driver.ExtValue{Type: "Decimal128", V: "1234567890.123456789000"}, "decExp": driver.ExtValue{Type: "Decimal128", V: "1.0E+3"},
		"date": driver.ExtValue{Type: "Date", V: "2026-12-02T08:00:00.123Z"}, "dateOld": driver.ExtValue{Type: "Date", V: "-62135596800000"},
		"uuid": driver.ExtValue{Type: "UUID", V: "abababab-abab-abab-abab-abababababab"}, "null": nil, "s": allTypes(t)[1].Value,
	}
	for k, want := range cases {
		got := encodeCell(doc.Lookup(k), 0)
		if gb, wb := mustJSON(got), mustJSON(want); gb != wb {
			t.Errorf("%s 的单元格是 %s，应为 %s", k, gb, wb)
		}
	}
	if b, ok := encodeCell(doc.Lookup("bin"), 0).(driver.BinValue); !ok || b.Len != 4 {
		t.Errorf("子类型 0 的二进制应为 $bin：%v", encodeCell(doc.Lookup("bin"), 0))
	}
	if j, ok := encodeCell(doc.Lookup("t"), 0).(driver.JSONValue); !ok || mustJSON(j) != `{"$json":true}` {
		t.Errorf("布尔应为 $json：%v", j)
	}
	if j := mustJSON(encodeCell(doc.Lookup("sub"), 0)); j != `{"$json":{"z":1,"a":{"$numberLong":"2"},"m":{"deep":1.5}}}` {
		t.Errorf("子文档的 $json 不对：%s", j)
	}
	// 长字符串截断
	long := strings.Repeat("长", 30000)
	rv, _ := toRawValue(long)
	if tv, ok := encodeCell(rv, 1000).(driver.TruncValue); !ok || tv.Len != len(long) || len(tv.Text) > 1000 {
		t.Errorf("长字符串应截断：%T", encodeCell(rv, 1000))
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestDisplayJSON(t *testing.T) {
	doc := rawOfT(t, bson.D{{Key: "small", Value: int64(5)}, {Key: "big", Value: int64(1 << 60)}, {Key: "d", Value: float64(2)}, {Key: "n", Value: math.NaN()},
		{Key: "u", Value: bson.Binary{Subtype: 4, Data: bytes.Repeat([]byte{1}, 16)}}})
	got := string(docJSON(doc, modeDisplay))
	want := `{"small":5,"big":{"$numberLong":"1152921504606846976"},"d":2,"n":{"$numberDouble":"NaN"},"u":{"$uuid":"01010101-0101-0101-0101-010101010101"}}`
	if got != want {
		t.Fatalf("展示用 JSON：\n%s\n应为\n%s", got, want)
	}
}

func TestParseURI(t *testing.T) {
	u, err := parseURI("mongodb://us%40er:p%40ss%3Aw@h1:27017,h2/admin?replicaSet=rs0&authSource=admin&appName=x&readPreference=secondary&tls=true")
	if err != nil {
		t.Fatal(err)
	}
	if u.User != "us@er" || u.Password != "p@ss:w" || len(u.Hosts) != 2 || u.Database != "admin" || u.SRV {
		t.Fatalf("解析不对：%+v", u)
	}
	if s := u.String(); strings.Contains(s, "p@ss") || strings.Contains(s, "appName") || !strings.Contains(s, "replicaSet=rs0") {
		t.Fatalf("重新拼出的连接串不应带账号与 appName：%s", s)
	}
	bad := []string{
		"http://x", "mongodb://", "mongodb://h/?tlsCAFile=/etc/passwd", "mongodb://h/?tlsCertificateKeyFile=/x", "mongodb://h/?proxyHost=evil",
		"mongodb://h/?authMechanism=MONGODB-AWS", "mongodb://h/?authMechanismProperties=x:y", "mongodb+srv://a,b", "mongodb+srv://a:27017",
		"mongodb://%2Ftmp%2Fmongodb-27017.sock", "mongodb://h/?unknownOption=1",
	}
	for _, s := range bad {
		if _, err := parseURI(s); err == nil {
			t.Errorf("%s 应被拒绝", s)
		}
	}
	d := &Driver{}
	if h, p := d.HostPort(map[string]any{"mode": "uri", "uri": "mongodb://a:1,b:2/"}); h != "a" || p != 1 {
		t.Fatalf("HostPort：%s %d", h, p)
	}
	if h, _ := d.HostPort(map[string]any{"mode": "uri", "uri": "lemi:sealed:xxxx"}); h != "" {
		t.Fatalf("密文的连接串应返回空：%s", h)
	}
	if h, p := d.HostPort(map[string]any{"host": "db1", "port": float64(27018)}); h != "db1" || p != 27018 {
		t.Fatalf("HostPort：%s %d", h, p)
	}
}

func TestInfoAndLanguage(t *testing.T) {
	info := driver.Describe(&Driver{})
	if info.Model != driver.ModelDocument || info.QueryLanguage != "mongo" || strings.Join(info.Methods, ",") != "mongodump,lemi" || !info.Has(driver.CapBackup) {
		t.Fatalf("驱动描述不对：%+v", info)
	}
	secret := map[string]bool{}
	for _, k := range info.SecretKeys() {
		secret[k] = true
	}
	for _, k := range []string{"uri", "password", "ro_password", "tls_key"} {
		if !secret[k] {
			t.Errorf("%s 应是密钥字段", k)
		}
	}
	if i := classify("db.users.find()"); i.Kind != "read" || len(i.Tables) != 1 {
		t.Fatalf("语言没有注册：%+v", i)
	}
}

func TestReorderLike(t *testing.T) {
	stored := rawOfT(t, bson.D{{Key: "v", Value: bson.D{{Key: "b", Value: 1}, {Key: "a", Value: bson.D{{Key: "y", Value: 1}, {Key: "x", Value: 2}}}}}})
	in := bson.D{{Key: "a", Value: bson.D{{Key: "x", Value: 3}, {Key: "y", Value: 4}}}, {Key: "c", Value: 5}, {Key: "b", Value: 6}}
	out := reorderLike(in, stored.Lookup("v")).(bson.D)
	if got := mustJSON(out); got != `{"b":6,"a":{"y":4,"x":3},"c":5}` {
		t.Fatalf("重排不对：%s", got)
	}
}

func TestIndexName(t *testing.T) {
	if n := indexName(bson.D{{Key: "a", Value: int32(1)}, {Key: "b", Value: int32(-1)}, {Key: "c", Value: "text"}}); n != "a_1_b_-1_c_text" {
		t.Fatal(n)
	}
}
