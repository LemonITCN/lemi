package driver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// fakeSQL 只实现对象树用到的两个方法。
type fakeSQL struct {
	SQLConn
	dbs  []DatabaseInfo
	objs map[string]*ObjectList
}

func (f *fakeSQL) Databases(ctx context.Context) ([]DatabaseInfo, error) { return f.dbs, nil }
func (f *fakeSQL) Objects(ctx context.Context, db string) (*ObjectList, error) {
	if o, ok := f.objs[db]; ok {
		return o, nil
	}
	return &ObjectList{}, nil
}

func TestNavigateSQL(t *testing.T) {
	f := &fakeSQL{
		dbs: []DatabaseInfo{{Name: "app", SizeBytes: 3 << 20}, {Name: "mysql", System: true}},
		objs: map[string]*ObjectList{"app": {
			Tables:     []ObjectInfo{{Name: "orders", Comment: "订单"}, {Name: "users"}},
			Views:      []ObjectInfo{{Name: "v_users"}},
			Procedures: []ObjectInfo{{Name: "p"}},
		}},
	}
	info := Info{ID: "x", Category: "relational", Capabilities: []string{CapIntrospect, CapEdit, CapDDL, CapDump}}
	ctx := context.Background()
	res, err := NavigateSQL(ctx, f, info, NavRequest{}, SQLNavOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 2 || res.Nodes[0].Detail != "3.0 MB" || !res.Nodes[1].System || res.Nodes[0].Kind != NavDatabase {
		t.Fatalf("根层不对：%+v", res.Nodes)
	}
	// 只显示默认库（MySQL 连接设置了默认库）
	res, _ = NavigateSQL(ctx, f, info, NavRequest{}, SQLNavOptions{OnlyDatabase: "app", Catalog: "c1"})
	if len(res.Nodes) != 1 || res.Nodes[0].Ref.Catalog != "c1" {
		t.Fatalf("只显示默认库：%+v", res.Nodes)
	}
	res, _ = NavigateSQL(ctx, f, info, NavRequest{Path: []string{"app"}}, SQLNavOptions{})
	var groups []string
	for _, n := range res.Nodes {
		groups = append(groups, n.Group)
	}
	if strings.Join(groups, ",") != "tables,views,procedures" {
		t.Fatalf("分组不对（空分组不出现，顺序固定）：%v", groups)
	}
	tbl := res.Nodes[0].Children[0]
	if tbl.Name != "orders" || tbl.Comment != "订单" || tbl.Open != ActData || tbl.Key != "app/tables/orders" || tbl.Ref.Table != "orders" || tbl.Ref.Type != NavTable {
		t.Fatalf("表节点不对：%+v", tbl)
	}
	if a := strings.Join(tbl.Actions, ","); !strings.Contains(a, ActDesign) || !strings.Contains(a, ActDrop) || !strings.Contains(a, ActImport) {
		t.Fatalf("表的动作不对：%s", a)
	}
	if p := res.Nodes[2].Children[0]; p.Open != ActDDL || strings.Contains(strings.Join(p.Actions, ","), ActData) {
		t.Fatalf("存储过程双击应打开 DDL：%+v", p)
	}
	// 展开分组、过滤
	res, _ = NavigateSQL(ctx, f, info, NavRequest{Path: []string{"app", "tables"}, Filter: "USE"}, SQLNavOptions{})
	if len(res.Nodes) != 1 || res.Nodes[0].Name != "users" {
		t.Fatalf("过滤不对：%+v", res.Nodes)
	}
	if _, err := NavigateSQL(ctx, f, info, NavRequest{Path: []string{"app", "bogus"}}, SQLNavOptions{}); err != ErrNotFound {
		t.Fatalf("不存在的分组应返回 ErrNotFound：%v", err)
	}
	// 名字里有斜杠时键要转义
	if k := NavKey("a/b", "c%d"); k != "a%2Fb/c%25d" {
		t.Fatalf("键转义不对：%s", k)
	}
}

func TestNormalize(t *testing.T) {
	i := Normalize(Info{ID: "x", Category: "document", QueryLanguage: "mongo"})
	if i.Model != ModelDocument || i.Console.Language != "mongo" || i.Levels.Table != "集合" || i.LevelsEN.Table != "Collection" || i.Methods == nil {
		t.Fatalf("默认值不对：%+v", i)
	}
	if i.HasCatalogs() || i.Relational() {
		t.Fatal("文档库没有 catalog 层、不是关系库")
	}
	j := Normalize(Info{ID: "pg", Model: ModelRelational, QueryLanguage: "sql:postgres", Levels: Levels{Catalog: "数据库", DB: "模式", Table: "表"}})
	if !j.HasCatalogs() || j.Category != "relational" || j.LevelsEN.Catalog == "" {
		t.Fatalf("PG 的描述不对：%+v", j)
	}
	if SQLDialect("sql:postgres") != "postgres" || SQLDialect("mongo") != "" {
		t.Fatal("SQLDialect 不对")
	}
}

func TestCellEncoding(t *testing.T) {
	// $json 编码与截断
	if v, ok := EncodeJSON(map[string]any{"a": 1}, 0).(JSONValue); !ok {
		t.Fatalf("应为 JSONValue：%#v", v)
	}
	b, _ := json.Marshal(EncodeJSON(map[string]any{"a": []any{1, 2}}, 0))
	if string(b) != `{"$json":{"a":[1,2]}}` {
		t.Fatalf("$json 编码不对：%s", b)
	}
	if tr, ok := EncodeJSON(strings.Repeat("x", 100), 10).(TruncValue); !ok || tr.Len != 102 {
		t.Fatalf("超长应截断：%#v", tr)
	}
	b, _ = json.Marshal(EncodeExt(ExtObjectID, "abc"))
	if string(b) != `{"$ext":"ObjectId","v":"abc"}` {
		t.Fatalf("$ext 编码不对：%s", b)
	}
	b, _ = json.Marshal(None)
	if string(b) != `{"$none":true}` {
		t.Fatalf("$none 编码不对：%s", b)
	}
	// 前端传回的值
	var wire map[string]any
	json.Unmarshal([]byte(`{"a":{"$json":{"x":1}},"b":{"$ext":"Date","v":"2026-01-01T00:00:00Z"},"c":{"$none":true},"d":{"$bin":"AAE="},"e":null,"f":"s","g":{"$default":true},"h":{"$trunc":"x","len":9},"i":[1]}`), &wire)
	want := map[string]string{"a": "JSONValue", "b": "ExtValue", "c": "NoneValue", "d": "[]uint8", "e": "<nil>", "f": "string", "g": "DefaultValue", "i": "JSONValue"}
	for k, typ := range want {
		v, err := DecodeWire(wire[k])
		if err != nil {
			t.Fatalf("%s：%v", k, err)
		}
		got := "<nil>"
		switch v.(type) {
		case JSONValue:
			got = "JSONValue"
		case ExtValue:
			got = "ExtValue"
		case NoneValue:
			got = "NoneValue"
		case DefaultValue:
			got = "DefaultValue"
		case []byte:
			got = "[]uint8"
		case string:
			got = "string"
		}
		if got != typ {
			t.Fatalf("%s 应解析为 %s，实际 %s", k, typ, got)
		}
	}
	if _, err := DecodeWire(wire["h"]); err == nil {
		t.Fatal("截断的值不能写回")
	}
	// 文本与普通 JSON
	if CellText(EncodeExt(ExtObjectID, "abc")) != `ObjectId("abc")` || CellText(None) != "" || CellText(JSONValue{V: []any{1}}) != "[1]" {
		t.Fatal("CellText 不对")
	}
	if CellText(map[string]any{"$ext": "Int64", "v": "5"}) != "5" {
		t.Fatal("从 JSON 读回的 $ext 的文本不对")
	}
	if v, ok := PlainJSON(EncodeExt(ExtObjectID, "abc")); !ok || v.(map[string]any)["$oid"] != "abc" {
		t.Fatalf("PlainJSON 的 ObjectId 不对：%v", v)
	}
	if _, ok := PlainJSON(None); ok {
		t.Fatal("$none 应省略")
	}
}

func TestIndexKeysOrder(t *testing.T) {
	var k IndexKeys
	if err := json.Unmarshal([]byte(`{"b": 1, "a": -1, "loc": "2dsphere"}`), &k); err != nil {
		t.Fatal(err)
	}
	if len(k) != 3 || k[0].Field != "b" || k[1].Order != int64(-1) || k[2].Order != "2dsphere" {
		t.Fatalf("顺序或值不对：%+v", k)
	}
	b, _ := json.Marshal(k)
	if string(b) != `{"b":1,"a":-1,"loc":"2dsphere"}` {
		t.Fatalf("编码应保持顺序：%s", b)
	}
}
