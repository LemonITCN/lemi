package mongodb

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func mongoIndex(keys bson.D, unique bool) mongo.IndexModel {
	return mongo.IndexModel{Keys: keys, Options: options.Index().SetUnique(unique)}
}

// wireOf 模拟 HTTP：单元格 JSON 编码再解码成 any。
func wireOf(t testing.TB, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func storedRaw(t testing.TB, c *Conn, db, coll string, id any) bson.Raw {
	t.Helper()
	raw, err := c.client.Database(db).Collection(coll).FindOne(ctxT(t), bson.D{{Key: "_id", Value: id}}).Raw()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// 全部 BSON 类型：表格读出来的单元格原样写回（每个字段都当作修改提交），库里的字节完全不变。
func TestIntegrationBSONRoundTrip(t *testing.T) {
	for _, rs := range []bool{false, true} {
		c := openConn(t, testURI(t, rs), nil)
		db := testDB(t, c)
		orig := allTypes(t)
		// 去掉服务器不接受的顶层字段名（带点的字段名 5.0+ 可以插入，保留）
		if _, err := c.client.Database(db).Collection("all").InsertOne(ctxT(t), orig); err != nil {
			t.Fatal(err)
		}
		before := storedRaw(t, c, db, "all", orig[0].Value)
		page, err := c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "all", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		res := page.Result
		if len(res.Rows) != 1 || res.Editable == nil || !res.Editable.OK {
			t.Fatalf("浏览结果不对：%+v", res)
		}
		row := res.Rows[0]
		set := map[string]any{}
		old := map[string]any{}
		for i, col := range res.Columns {
			if col.Name == "_id" {
				continue
			}
			set[col.Name] = wireOf(t, row[i])
			old[col.Name] = wireOf(t, row[i])
		}
		key := map[string]any{"_id": wireOf(t, row[0])}
		ar, err := c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "all", Changes: []driver.DataChange{{Op: "update", Key: key, Set: set, Old: old}}})
		if err != nil || ar.FailedAt != -1 || ar.Applied != 1 || ar.Atomic != rs {
			t.Fatalf("原样写回失败：%+v %v", ar, err)
		}
		after := storedRaw(t, c, db, "all", orig[0].Value)
		if !bytes.Equal(before, after) {
			t.Fatalf("原样写回后文档变了：\n前 %s\n后 %s", before, after)
		}
		// 整篇文档：Lemi 文档 JSON → 解析回来字节一致
		v, _, err := c.ReadCell(ctxT(t), driver.CellRequest{Database: db, Table: "all", Column: "", Key: key})
		if err != nil {
			t.Fatal(err)
		}
		jv := v.(driver.JSONValue)
		d, err := extDoc(string(jv.V.(json.RawMessage)))
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := bson.Marshal(d); !bytes.Equal(b, before) {
			t.Fatalf("整篇文档往返不一致：\n%s\n%s", b, before)
		}
		// 整篇替换：同样的文本写回，字节不变
		text := string(jv.V.(json.RawMessage))
		ar, err = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "all", Changes: []driver.DataChange{{Op: "replace", Key: key,
			Args: map[string]any{"doc": text, "old": text}}}})
		if err != nil || ar.FailedAt != -1 {
			t.Fatalf("整篇替换失败：%+v %v", ar, err)
		}
		if after := storedRaw(t, c, db, "all", orig[0].Value); !bytes.Equal(before, after) {
			t.Fatal("整篇替换原样写回后文档变了")
		}
		// 取单个被截断的值
		cell, _, err := c.ReadCell(ctxT(t), driver.CellRequest{Database: db, Table: "all", Column: "s", Key: key})
		if err != nil || cell != orig[1].Value {
			t.Fatalf("取完整值不对：%v %v", cell, err)
		}
		if cell, _, _ := c.ReadCell(ctxT(t), driver.CellRequest{Database: db, Table: "all", Column: "nope", Key: key}); !driver.IsNone(cell) {
			t.Fatalf("没有的字段应为 $none：%v", cell)
		}
	}
}

func TestIntegrationEdit(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	coll := c.client.Database(db).Collection("u")
	cid := bson.D{{Key: "a", Value: int32(1)}, {Key: "b", Value: "x"}}
	if _, err := coll.InsertMany(ctxT(t), []any{
		bson.D{{Key: "_id", Value: int32(1)}, {Key: "name", Value: "alice"}, {Key: "age", Value: int32(30)}, {Key: "addr", Value: bson.D{{Key: "z", Value: "1"}, {Key: "a", Value: "2"}}}},
		bson.D{{Key: "_id", Value: int32(2)}, {Key: "name", Value: "bob"}, {Key: "a.b", Value: "dotted"}},
		bson.D{{Key: "_id", Value: cid}, {Key: "name", Value: "compound"}},
	}); err != nil {
		t.Fatal(err)
	}
	k1 := map[string]any{"_id": map[string]any{"$ext": "Int32", "v": "1"}}
	// 预览不写；修改子文档：字段顺序按库里原值（z 在前）
	changes := []driver.DataChange{
		{Op: "update", Key: k1, Set: map[string]any{"name": "alice2", "addr": map[string]any{"$json": map[string]any{"a": "20", "z": "10", "n": "new"}}, "age": map[string]any{"$none": true}},
			Old: map[string]any{"name": "alice", "age": map[string]any{"$ext": "Int32", "v": "30"}}},
		{Op: "insert", Values: map[string]any{"name": "dave", "n": map[string]any{"$json": 5}, "big": map[string]any{"$json": map[string]any{"$numberLong": "9007199254740993"}}}},
		{Op: "delete", Key: map[string]any{"_id": map[string]any{"$ext": "Int32", "v": "2"}}},
	}
	pv, err := c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: changes, DryRun: true})
	if err != nil || len(pv.Statements) != 3 || !strings.Contains(pv.Statements[0], "updateOne") {
		t.Fatalf("预览不对：%+v %v", pv, err)
	}
	if n, _ := coll.CountDocuments(ctxT(t), bson.D{}); n != 3 {
		t.Fatal("预览不应执行")
	}
	ar, err := c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: changes})
	if err != nil || ar.FailedAt != -1 || ar.Applied != 3 || ar.Atomic || len(ar.InsertedKeys) != 1 {
		t.Fatalf("提交不对：%+v %v", ar, err)
	}
	got := storedRaw(t, c, db, "u", int32(1))
	if s := string(docJSON(got, modeExact)); s != `{"_id":1,"name":"alice2","addr":{"z":"10","a":"20","n":"new"}}` {
		t.Fatalf("修改结果不对：%s", s)
	}
	var dave bson.Raw
	dave, _ = coll.FindOne(ctxT(t), bson.D{{Key: "name", Value: "dave"}}).Raw()
	if v := dave.Lookup("n"); v.Type != bson.TypeInt32 {
		t.Fatalf("导入的整数应为 int32：%v", v)
	}
	if v := dave.Lookup("big"); v.Type != bson.TypeInt64 || v.Int64() != 9007199254740993 {
		t.Fatalf("$numberLong 应为 int64：%v", v)
	}
	// 乐观并发：旧值对不上 → 冲突，不改
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "update", Key: k1, Set: map[string]any{"name": "zzz"}, Old: map[string]any{"name": "alice"}}}})
	if ar.FailedAt != 0 || !strings.Contains(ar.Error, "已被别人修改") {
		t.Fatalf("应报冲突：%+v", ar)
	}
	// 单机：第二条失败时第一条已执行（不在同一事务里）
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "update", Key: k1, Set: map[string]any{"name": "a3"}, Old: map[string]any{"name": "alice2"}},
		{Op: "delete", Key: map[string]any{"_id": map[string]any{"$ext": "Int32", "v": "999"}}}}})
	if ar.FailedAt != 1 || ar.Applied != 1 || ar.Atomic {
		t.Fatalf("单机应逐条执行并报告：%+v", ar)
	}
	// 子文档 _id：前端的字段顺序丢了也能找到
	ck := map[string]any{"_id": map[string]any{"$json": map[string]any{"b": "x", "a": 1}}}
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "update", Key: ck, Set: map[string]any{"name": "c2"}, Old: map[string]any{"name": "compound"}}}})
	if ar.FailedAt != -1 {
		t.Fatalf("子文档 _id 的修改失败：%+v", ar)
	}
	// 带点的字段名（$setField）
	coll.InsertOne(ctxT(t), bson.D{{Key: "_id", Value: int32(3)}, {Key: "a.b", Value: "dotted"}})
	k3 := map[string]any{"_id": map[string]any{"$ext": "Int32", "v": "3"}}
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "update", Key: k3, Set: map[string]any{"a.b": "changed"}, Old: map[string]any{"a.b": "dotted"}}}})
	if ar.FailedAt != -1 {
		t.Fatalf("带点的字段名修改失败：%+v", ar)
	}
	if v := lookupTop(storedRaw(t, c, db, "u", int32(3)), "a.b"); v.StringValue() != "changed" {
		t.Fatalf("带点的字段名没改：%v", v)
	}
	// 整篇替换的并发：旧文档对不上 → 冲突
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "replace", Key: k3, Args: map[string]any{"doc": `{"_id": 3, "x": 1}`, "old": `{"_id": 3, "a.b": "dotted"}`}}}})
	if ar.FailedAt != 0 || !strings.Contains(ar.Error, "已被别人修改") {
		t.Fatalf("整篇替换应报冲突：%+v", ar)
	}
	// 改 _id 不允许
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "replace", Key: k3, Args: map[string]any{"doc": `{"_id": 4}`}}}})
	if ar.FailedAt != 0 || !strings.Contains(ar.Error, "_id") {
		t.Fatalf("改 _id 应拒绝：%+v", ar)
	}
	// 一律禁止的键
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "insert", Values: map[string]any{"q": map[string]any{"$json": map[string]any{"$where": "1"}}}}}})
	if ar.FailedAt != 0 {
		t.Fatalf("$where 应拒绝：%+v", ar)
	}
	// 浏览：过滤（shell 写法与 Extended JSON）、排序、投影、分页、计数
	page, err := c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Where: `{name: /^a|^d/}`, OrderBy: `{"name": 1}`, Limit: 1})
	if err != nil || len(page.Result.Rows) != 1 || !page.Result.HasMore || page.Result.Cursor != "1" {
		t.Fatalf("浏览不对：%+v %v", page, err)
	}
	page, _ = c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Where: `{"_id": {"$numberInt": "1"}}`, Projection: `{name: 1}`})
	if len(page.Result.Rows) != 1 || len(page.Result.Columns) != 2 {
		t.Fatalf("Extended JSON 过滤与投影不对：%+v", page.Result)
	}
	if page, _ = c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Projection: `{_id: 0, name: 1}`}); page.Result.Editable.OK {
		t.Fatal("排除 _id 的投影不应可编辑")
	}
	if _, err := c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Where: `{bad`}); err == nil {
		t.Fatal("错误的过滤器应报错")
	}
	if _, err := c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Where: `{$where: "1"}`}); err == nil {
		t.Fatal("$where 过滤器应拒绝")
	}
	if n, err := c.CountData(ctxT(t), driver.DataRequest{Database: db, Table: "u", Where: `{name: {$exists: true}}`}); err != nil || n != 3 {
		t.Fatalf("计数不对：%d %v", n, err)
	}
	// 视图不可编辑
	c.client.Database(db).CreateView(ctxT(t), "v", "u", bson.A{})
	if page, _ := c.BrowseData(ctxT(t), driver.DataRequest{Database: db, Table: "v"}); page.Result.Editable.OK {
		t.Fatal("视图不应可编辑")
	}
}

// 副本集：整批在一个事务里，冲突时整体回滚。
func TestIntegrationEditAtomic(t *testing.T) {
	c := openConn(t, testURI(t, true), nil)
	db := testDB(t, c)
	coll := c.client.Database(db).Collection("u")
	coll.InsertOne(ctxT(t), bson.D{{Key: "_id", Value: int32(1)}, {Key: "name", Value: "a"}})
	k := map[string]any{"_id": map[string]any{"$ext": "Int32", "v": "1"}}
	ar, err := c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "u", Changes: []driver.DataChange{
		{Op: "update", Key: k, Set: map[string]any{"name": "b"}, Old: map[string]any{"name": "a"}},
		{Op: "insert", Values: map[string]any{"name": "new"}},
		{Op: "update", Key: k, Set: map[string]any{"name": "c"}, Old: map[string]any{"name": "zzz"}},
	}})
	if err != nil || !ar.Atomic || ar.FailedAt != 2 || ar.Applied != 0 {
		t.Fatalf("事务应整体回滚：%+v %v", ar, err)
	}
	if n, _ := coll.CountDocuments(ctxT(t), bson.D{}); n != 1 {
		t.Fatalf("回滚后不应有新文档：%d", n)
	}
	if raw := storedRaw(t, c, db, "u", int32(1)); raw.Lookup("name").StringValue() != "a" {
		t.Fatal("回滚后不应有修改")
	}
	// 新集合也能在事务里插入
	ar, _ = c.ApplyData(ctxT(t), driver.DataApply{Database: db, Table: "fresh", Changes: []driver.DataChange{{Op: "insert", Values: map[string]any{"x": "1"}}}})
	if ar.FailedAt != -1 || !ar.Atomic {
		t.Fatalf("事务里新建集合：%+v", ar)
	}
}

func TestIntegrationNavStructure(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	d := c.client.Database(db)
	d.CreateCollection(ctxT(t), "users", options.CreateCollection().SetValidator(bson.D{{Key: "$jsonSchema", Value: bson.D{{Key: "bsonType", Value: "object"},
		{Key: "required", Value: bson.A{"name"}}}}}))
	d.Collection("users").InsertMany(ctxT(t), []any{bson.D{{Key: "name", Value: "a"}, {Key: "age", Value: int32(1)}, {Key: "addr", Value: bson.D{{Key: "city", Value: "上海"}}}},
		bson.D{{Key: "name", Value: "b"}, {Key: "age", Value: "x"}, {Key: "items", Value: bson.A{bson.D{{Key: "sku", Value: "1"}}}}}})
	d.Collection("users").Indexes().CreateOne(ctxT(t), mongoIndex(bson.D{{Key: "name", Value: 1}}, true))
	d.CreateView(ctxT(t), "adults", "users", bson.A{bson.D{{Key: "$match", Value: bson.D{{Key: "age", Value: bson.D{{Key: "$gt", Value: 0}}}}}}})
	d.Collection("fs.files").InsertOne(ctxT(t), bson.D{{Key: "filename", Value: "a.txt"}})
	d.Collection("fs.chunks").InsertOne(ctxT(t), bson.D{{Key: "n", Value: 0}})
	d.CreateCollection(ctxT(t), "capped", options.CreateCollection().SetCapped(true).SetSizeInBytes(1<<20))

	root, err := c.Navigate(ctxT(t), driver.NavRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range root.Nodes {
		if n.Name == db && n.Kind == driver.NavDatabase && !n.System {
			found = true
		}
		if n.Name == "admin" && !n.System {
			t.Fatal("admin 应是系统库")
		}
	}
	if !found {
		t.Fatalf("根层没有测试库：%+v", root)
	}
	lvl, err := c.Navigate(ctxT(t), driver.NavRequest{Path: []string{db}})
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]driver.NavNode{}
	for _, n := range lvl.Nodes {
		groups[n.Group] = n
	}
	if len(groups["collections"].Children) != 2 || len(groups["views"].Children) != 1 || len(groups["gridfs"].Children) != 1 {
		t.Fatalf("分组不对：%+v", lvl.Nodes)
	}
	for _, n := range groups["collections"].Children {
		if n.Name == "capped" && n.Badge != "固定" {
			t.Fatalf("固定集合应有角标：%+v", n)
		}
		if n.Name == "users" && (n.Open != driver.ActData || !strings.Contains(strings.Join(n.Actions, ","), "drop") || !strings.Contains(n.Detail, "2 篇")) {
			t.Fatalf("集合节点不对：%+v", n)
		}
	}
	pg, err := c.Navigate(ctxT(t), driver.NavRequest{Path: []string{db, "collections"}, Limit: 1})
	if err != nil || len(pg.Nodes) != 1 || pg.NextCursor != "1" {
		t.Fatalf("分页不对：%+v %v", pg, err)
	}
	if pg, _ = c.Navigate(ctxT(t), driver.NavRequest{Path: []string{db, "collections"}, Filter: "CAP"}); len(pg.Nodes) != 1 {
		t.Fatalf("过滤不对：%+v", pg)
	}
	if _, err := c.Navigate(ctxT(t), driver.NavRequest{Path: []string{db, "nope"}}); err != driver.ErrNotFound {
		t.Fatalf("不存在的分组应 ErrNotFound：%v", err)
	}
	ci, err := c.Collection(ctxT(t), "", db, "users")
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]driver.FieldStat{}
	for _, f := range ci.Fields {
		fields[f.Name] = f
	}
	if ci.Kind != "collection" || ci.Sampled != 2 || len(ci.Indexes) != 2 || ci.Validator == nil || ci.Stats == nil || ci.Stats.Count != 2 {
		t.Fatalf("结构不对：%+v", ci)
	}
	if f := fields["age"]; f.Types["int"] != 0.5 || f.Types["string"] != 0.5 {
		t.Fatalf("类型分布不对：%+v", f)
	}
	if _, ok := fields["addr.city"]; !ok {
		t.Fatalf("应有嵌套字段：%+v", ci.Fields)
	}
	if _, ok := fields["items.sku"]; !ok {
		t.Fatalf("应有数组里子文档的字段：%+v", ci.Fields)
	}
	if ci.Fields[0].Name != "_id" {
		t.Fatalf("_id 应在前：%+v", ci.Fields)
	}
	if !ci.Indexes[1].Unique || ci.Indexes[1].Name != "name_1" {
		t.Fatalf("索引不对：%+v", ci.Indexes)
	}
	if v, err := c.Collection(ctxT(t), "", db, "adults"); err != nil || v.Kind != "view" || v.Key != nil {
		t.Fatalf("视图结构不对：%+v %v", v, err)
	}
	if g, err := c.Collection(ctxT(t), "", db, "fs"); err != nil || g.Kind != driver.NavGridFS {
		t.Fatalf("GridFS 桶结构不对：%+v %v", g, err)
	}
	if _, err := c.Collection(ctxT(t), "", db, "nope"); err != driver.ErrNotFound {
		t.Fatalf("不存在的集合应 ErrNotFound：%v", err)
	}
	comp, err := c.Completion(ctxT(t), "", db)
	if err != nil || len(comp["users"]) < 4 {
		t.Fatalf("补全不对：%v %v", comp, err)
	}
}
