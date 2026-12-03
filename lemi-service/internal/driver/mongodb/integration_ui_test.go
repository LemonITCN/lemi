package mongodb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// 网页版 MongoDB 面板（lemi-console/src/drivers/mongodb）用到的接口约定，经 HTTP 验证：
//   - 整篇文档编辑：/data/cell 取整篇（column 为空）→ /data/apply 的 replace（args.doc / args.old 为 JSON 原文），
//     旧文档对不上时报冲突；按 JSON 新增（insert 的 args.doc）类型逐值保留；
//   - 结构页：按 CollectionInfo 原样回填的索引定义再提交给 /designer 不产生任何命令（各种索引选项都不会被误判为「变了」），
//     改一个索引只动这一个；校验规则与级别；
//   - 对象树动作：新建库带第一个集合、新建集合带选项（JSON 原文）、新建索引的键按 JSON 原文（复合键顺序不丢）。

func TestIntegrationUIContract(t *testing.T) {
	uri := testURI(t, false)
	direct := openConn(t, uri, nil)
	db := testDB(t, direct)
	ctx := ctxT(t)
	coll := direct.client.Database(db).Collection("items")
	id := bson.NewObjectID()
	orig := bson.D{{Key: "_id", Value: id}, {Key: "b", Value: int32(1)}, {Key: "2023", Value: bson.D{{Key: "n", Value: int64(9007199254740993)}}},
		{Key: "a", Value: 1.5}, {Key: "f", Value: float64(2)}, {Key: "title", Value: "hello world"}, {Key: "at", Value: bson.NewDateTimeFromTime(time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.UTC))},
		{Key: "status", Value: "active"}, {Key: "tags", Value: bson.A{"x", "y"}}}
	if _, err := coll.InsertOne(ctx, orig); err != nil {
		t.Fatal(err)
	}
	// 各种索引：文本、TTL、部分索引、排序规则、隐藏、复合、通配、稀疏唯一
	models := []mongo.IndexModel{
		{Keys: bson.D{{Key: "title", Value: "text"}}, Options: options.Index().SetName("title_text").SetDefaultLanguage("english")},
		{Keys: bson.D{{Key: "at", Value: 1}}, Options: options.Index().SetName("at_ttl").SetExpireAfterSeconds(3600)},
		{Keys: bson.D{{Key: "status", Value: 1}}, Options: options.Index().SetName("status_partial").SetPartialFilterExpression(bson.D{{Key: "status", Value: "active"}})},
		{Keys: bson.D{{Key: "tags", Value: 1}}, Options: options.Index().SetName("tags_zh").SetCollation(&options.Collation{Locale: "zh", Strength: 2})},
		{Keys: bson.D{{Key: "b", Value: 1}, {Key: "a", Value: -1}}, Options: options.Index().SetName("b_a").SetHidden(true)},
		{Keys: bson.D{{Key: "meta.$**", Value: 1}}, Options: options.Index().SetName("meta_wild")},
		{Keys: bson.D{{Key: "code", Value: 1}}, Options: options.Index().SetName("code_u").SetUnique(true).SetSparse(true)},
	}
	if _, err := coll.Indexes().CreateMany(ctx, models); err != nil {
		t.Fatal(err)
	}

	e := setupMongoHTTP(t)
	c, err := e.cs.Create(context.Background(), e.ws, e.owner.ID, &conns.Input{Name: "mongo", Driver: "mongodb", Params: map[string]any{"mode": "uri", "uri": uri}})
	if err != nil {
		t.Fatal(err)
	}
	owner := e.login(e.owner)
	base := "/connections/" + c.ID
	key := map[string]any{"_id": map[string]any{"$ext": "ObjectId", "v": id.Hex()}}

	// 整篇文档：取原文（字段顺序含像整数的字段名、int64 与整数值 double 的包装都在）
	code, raw := owner.raw("POST", "/api/v1"+base+"/data/cell", strings.NewReader(mustJSON(map[string]any{"db": db, "table": "items", "column": "", "key": key})), "application/json")
	if code != 200 {
		t.Fatalf("取整篇文档失败：%d %s", code, raw)
	}
	var cell struct {
		Value struct {
			JSON json.RawMessage `json:"$json"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &cell); err != nil {
		t.Fatal(err)
	}
	old := string(cell.Value.JSON)
	if !strings.Contains(old, `"b":1,"2023":{"n":{"$numberLong":"9007199254740993"}},"a":1.5,"f":{"$numberDouble":"2.0"}`) {
		t.Fatalf("整篇文档的原文不对：%s", old)
	}
	// 改一个字段后整篇替换（新文本里不写 _id 也可以）
	newDoc := strings.Replace(old, `"title":"hello world"`, `"title":"changed"`, 1)
	ap := owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "items", "changes": []any{
		map[string]any{"op": "replace", "key": key, "args": map[string]any{"doc": newDoc, "old": old}}}})
	if ap["failed_at"].(float64) != -1 || ap["applied"].(float64) != 1 {
		t.Fatalf("整篇替换失败：%v", ap)
	}
	var got bson.D
	if err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := append(bson.D{}, orig...)
	for i := range want {
		if want[i].Key == "title" {
			want[i].Value = "changed"
		}
	}
	a, _ := bson.Marshal(got)
	b, _ := bson.Marshal(want)
	if string(a) != string(b) {
		t.Fatalf("替换后的文档应逐字节等于期望：\n%v\n%v", got, want)
	}
	// 用过期的旧文档再替换一次：冲突
	ap = owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "items", "changes": []any{
		map[string]any{"op": "replace", "key": key, "args": map[string]any{"doc": old, "old": old}}}})
	if ap["failed_at"].(float64) != 0 || !strings.Contains(ap["error"].(string), "已被别人修改") {
		t.Fatalf("旧文档对不上应报冲突：%v", ap)
	}
	// 按 JSON 新增：字段顺序与类型逐值保留
	ap = owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "items", "changes": []any{
		map[string]any{"op": "insert", "args": map[string]any{"doc": `{"z": 1, "y": {"$numberLong": "5"}, "x": {"$numberDecimal": "1.10"}, "w": {"$date": "2026-01-01T00:00:00Z"}}`}}}})
	if ap["failed_at"].(float64) != -1 || len(listOf(ap["inserted_keys"])) != 1 {
		t.Fatalf("按 JSON 新增失败：%v", ap)
	}
	var ins bson.Raw
	if err := coll.FindOne(ctx, bson.D{{Key: "z", Value: 1}}).Decode(&ins); err != nil {
		t.Fatal(err)
	}
	els, _ := ins.Elements()
	var order []string
	for _, el := range els {
		order = append(order, el.Key()+":"+el.Value().Type.String())
	}
	if strings.Join(order, ",") != "_id:objectID,z:32-bit integer,y:64-bit integer,x:128-bit decimal,w:UTC datetime" {
		t.Fatalf("新增文档的字段顺序或类型不对：%v", order)
	}

	// 结构页：按 CollectionInfo 原样回填全部索引 → 没有任何命令
	// 浏览器里 JSON.parse 保留字段顺序：这里也按原文取索引键（Go 的 map 会把键排序）
	_, ciRaw := owner.raw("GET", "/api/v1"+base+"/databases/"+db+"/tables/items", nil, "")
	spec := map[string]any{"indexes": uiIndexes(t, ciRaw, nil)}
	dz := owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "items", "spec": spec})
	if n := len(listOf(dz["statements"])); n != 0 {
		t.Fatalf("原样回填索引不应产生命令：%v", dz["statements"])
	}
	// 只把 b_a 取消隐藏、TTL 改成 7200：两条 collMod，不删不建
	spec = map[string]any{"indexes": uiIndexes(t, ciRaw, func(ix map[string]any) {
		switch ix["name"] {
		case "b_a":
			ix["hidden"] = false
		case "at_ttl":
			ix["ttl"] = 7200
		}
	})}
	dz = owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "items", "spec": spec, "execute": true})
	stmts := strings.Join(strList(dz["statements"]), "\n")
	if len(listOf(dz["statements"])) != 2 || strings.Contains(stmts, "dropIndex") || strings.Contains(stmts, "createIndex") || dz["failed_at"].(float64) != -1 {
		t.Fatalf("只改隐藏与 TTL 应是两条 collMod：%v", dz)
	}
	ixs := mongoIndexes(t, direct, db, "items")
	if _, hidden := ixs["b_a"]["hidden"]; hidden || ixs["at_ttl"]["expireAfterSeconds"] != int32(7200) {
		t.Fatalf("collMod 没有生效：%v %v", ixs["b_a"], ixs["at_ttl"])
	}
	// 校验规则与级别（结构页只发改了的部分）
	dz = owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "items", "execute": true, "spec": map[string]any{
		"validator": map[string]any{"$jsonSchema": map[string]any{"bsonType": "object", "required": []any{"b"}}}, "validation_level": "moderate", "validation_action": "warn"}})
	if dz["failed_at"].(float64) != -1 || len(listOf(dz["statements"])) != 1 {
		t.Fatalf("改校验规则不对：%v", dz)
	}
	ci := owner.ok("GET", base+"/databases/"+db+"/tables/items", nil)
	if st := mapOf(ci["settings"]); st["validationLevel"] != "moderate" || st["validationAction"] != "warn" || ci["validator"] == nil {
		t.Fatalf("校验规则没有生效：%v", ci)
	}
	// 去掉校验规则（validator 为 null）
	owner.ok("POST", base+"/designer", map[string]any{"db": db, "table": "items", "execute": true, "spec": map[string]any{"validator": nil}})
	if ci = owner.ok("GET", base+"/databases/"+db+"/tables/items", nil); ci["validator"] != nil && mustJSON(ci["validator"]) != "{}" {
		t.Fatalf("校验规则应已去掉：%v", ci["validator"])
	}

	// 对象树动作（参数与 src/drivers/mongodb/index.ts 的表单一致）
	newDB := db + "_n"
	t.Cleanup(func() { direct.client.Database(newDB).Drop(context.Background()) })
	owner.ok("POST", base+"/actions", map[string]any{"action": "create_database", "db": "", "params": map[string]any{"name": newDB, "collection": "first"}, "execute": true})
	if names, _ := direct.client.Database(newDB).ListCollectionNames(ctx, bson.D{}); len(names) != 1 || names[0] != "first" {
		t.Fatalf("新建库没有带上第一个集合：%v", names)
	}
	owner.ok("POST", base+"/actions", map[string]any{"action": "new_collection", "db": db, "params": map[string]any{"name": "logs", "options": `{"capped": true, "size": 1048576}`}, "execute": true})
	owner.ok("POST", base+"/actions", map[string]any{"action": "new_index", "db": db, "table": "logs", "params": map[string]any{"body": `{"z": 1, "a": -1}`}, "execute": true})
	if ix := mongoIndexes(t, direct, db, "logs"); ix["z_1_a_-1"] == nil {
		t.Fatalf("复合索引的名称或键顺序不对：%v", ix)
	}
}

// uiIndexes 按结构页的写法从 CollectionInfo 的原文生成 designer 的 indexes（hidden 从 options 里拿出来），edit 可以改其中一项。
func uiIndexes(t *testing.T, raw []byte, edit func(map[string]any)) []any {
	t.Helper()
	var ci struct {
		Indexes []struct {
			Name    string                     `json:"name"`
			Keys    json.RawMessage            `json:"keys"`
			Unique  bool                       `json:"unique"`
			Sparse  bool                       `json:"sparse"`
			TTL     *int64                     `json:"ttl"`
			Partial json.RawMessage            `json:"partial"`
			Options map[string]json.RawMessage `json:"options"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal(raw, &ci); err != nil {
		t.Fatal(err)
	}
	var out []any
	for _, ix := range ci.Indexes {
		if ix.Name == "_id_" {
			continue
		}
		opts := map[string]json.RawMessage{}
		hidden := false
		for k, v := range ix.Options {
			if k == "hidden" {
				hidden = string(v) == "true"
				continue
			}
			opts[k] = v
		}
		row := map[string]any{"name": ix.Name, "keys": ix.Keys, "unique": ix.Unique, "sparse": ix.Sparse, "hidden": hidden, "ttl": ix.TTL, "partial": ix.Partial}
		if len(opts) > 0 {
			row["options"] = opts
		}
		if edit != nil {
			edit(row)
		}
		out = append(out, row)
	}
	return out
}

// mongoIndexes 集合的索引（名称 → 定义）。
func mongoIndexes(t *testing.T, c *Conn, db, coll string) map[string]bson.M {
	t.Helper()
	cur, err := c.client.Database(db).Collection(coll).Indexes().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bson.M{}
	for cur.Next(context.Background()) {
		var m bson.M
		cur.Decode(&m)
		out[m["name"].(string)] = m
	}
	return out
}
