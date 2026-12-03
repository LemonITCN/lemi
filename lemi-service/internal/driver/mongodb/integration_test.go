package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 集成测试连真实服务器（docs/drivers/mongodb.md §13）：
//
//	LEMI_TEST_MONGO     单机（建议开认证），例如 mongodb://root:口令@127.0.0.1:37017/?authSource=admin
//	LEMI_TEST_MONGO_RS  单节点副本集，例如 mongodb://127.0.0.1:37018/?replicaSet=rs0
//	LEMI_TEST_MONGO_TOOLS  MongoDB Database Tools 的目录（bin/mongodump、bin/mongorestore），有它时跑官方工具的交叉测试
//
// 没有设置时跳过。

func testURI(t testing.TB, rs bool) string {
	t.Helper()
	key := "LEMI_TEST_MONGO"
	if rs {
		key = "LEMI_TEST_MONGO_RS"
	}
	u := os.Getenv(key)
	if u == "" {
		t.Skipf("没有设置 %s，跳过 MongoDB 集成测试", key)
	}
	return u
}

// openConn 用连接串打开一组连接池（经不限制网络策略的直连拨号器）。extra 覆盖表单参数。
func openConn(t testing.TB, uri string, extra map[string]any) *Conn {
	t.Helper()
	params := map[string]any{"mode": "uri", "uri": uri}
	for k, v := range extra {
		params[k] = v
	}
	cfg := &driver.ConnConfig{ID: "test", Params: params, Dialer: netdial.New(netdial.Config{})}
	if ro, ok := extra["_read_only"].(bool); ok {
		cfg.ReadOnly = ro
	}
	if ro, ok := extra["_ro_pool"].(bool); ok {
		cfg.ReadOnlyPool = ro
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := (&Driver{}).Open(ctx, cfg)
	if err != nil {
		t.Fatalf("打开连接失败：%v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*Conn)
}

// testDB 本测试专用的库名（结束时删除）。
func testDB(t testing.TB, c *Conn) string {
	t.Helper()
	name := fmt.Sprintf("lemi_t_%s_%d", strings.ToLower(strings.NewReplacer("/", "_", "Test", "").Replace(t.Name())), time.Now().UnixNano()%1e6)
	if len(name) > 60 {
		name = name[:60]
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = c.client.Database(name).Drop(ctx)
	})
	return name
}

func ctxT(t testing.TB) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func openSess(t testing.TB, c *Conn, db string, ro bool) *session {
	t.Helper()
	s, err := c.OpenSession(ctxT(t), "s-"+t.Name(), driver.SessionOptions{Database: db, ReadOnly: ro, Timeout: 60})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s.(*session)
}

func exec1(t testing.TB, s *session, stmt string) *driver.Result {
	t.Helper()
	r, err := s.Exec(ctxT(t), stmt, nil, 500)
	if err != nil {
		t.Fatalf("执行 %s 失败：%v", stmt, err)
	}
	return r
}

func execErr(t testing.TB, s *session, stmt, want string) {
	t.Helper()
	_, err := s.Exec(ctxT(t), stmt, nil, 500)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s 应报错（含 %q）：%v", stmt, want, err)
	}
}

func docOf(t testing.TB, r *driver.Result) map[string]any {
	t.Helper()
	b, _ := json.Marshal(r.Doc)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("结果不是对象：%s", b)
	}
	return m
}

func docText(r *driver.Result) string {
	b, _ := json.Marshal(r.Doc)
	return string(b)
}

func colIndex(r *driver.Result, name string) int {
	for i, c := range r.Columns {
		if c.Name == name {
			return i
		}
	}
	return -1
}

func TestIntegrationConnect(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	info, err := c.Server(ctxT(t))
	if err != nil || info.Product != "MongoDB" || info.Version == "" || info.Extra["topology"] != topoStandalone {
		t.Fatalf("服务器信息不对：%+v %v", info, err)
	}
	rs := openConn(t, testURI(t, true), nil)
	info, err = rs.Server(ctxT(t))
	if err != nil || info.Extra["topology"] != topoReplicaSet || info.Extra["transactions"] != true {
		t.Fatalf("副本集的服务器信息不对：%+v %v", info, err)
	}
	// 错误的口令：认证失败，错误里不出现口令
	bad := strings.Replace(testURI(t, false), "@", "x@", 1)
	cfg := &driver.ConnConfig{Params: map[string]any{"mode": "uri", "uri": bad}, Dialer: netdial.New(netdial.Config{})}
	_, err = (&Driver{}).Open(ctxT(t), cfg)
	if err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("错误口令应认证失败：%v", err)
	}
	// 网络策略：拒绝的网段连不上
	cfg = &driver.ConnConfig{Params: map[string]any{"mode": "uri", "uri": testURI(t, false)},
		Dialer: netdial.New(netdial.Config{Policy: netdial.ParsePolicy(nil, []string{"127.0.0.0/8"}), Timeout: 3 * time.Second})}
	cfg.Params["connect_timeout"] = 3
	if _, err := (&Driver{}).Open(ctxT(t), cfg); err == nil {
		t.Fatal("被网络策略拒绝的地址不应能连上")
	}
}

func TestIntegrationConsole(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	s := openSess(t, c, db, false)

	r := exec1(t, s, `db.users.insertMany([{_id: 1, name: "alice", age: 30, tags: ["a"]}, {_id: 2, name: "bob", age: 17}, {_id: 3, name: "carol", age: 45, vip: true, address: {city: "上海"}}])`)
	if r.Kind != driver.KindDoc || r.Affected != 3 {
		t.Fatalf("insertMany 结果不对：%+v", r)
	}
	r = exec1(t, s, `db.users.find({age: {$gte: 18}}).sort({age: -1})`)
	if r.Kind != driver.KindRows || r.Model != driver.ModelDocument || len(r.Rows) != 2 || r.Editable == nil || !r.Editable.OK {
		t.Fatalf("find 结果不对：%+v", r)
	}
	if r.Columns[0].Name != "_id" || r.Rows[0][colIndex(r, "name")] != "carol" {
		t.Fatalf("列或排序不对：%+v", r)
	}
	if v, ok := r.Rows[0][colIndex(r, "age")].(driver.ExtValue); !ok || v.Type != "Int32" || v.V != "45" {
		t.Fatalf("数字应编码为 $ext Int32：%#v", r.Rows[0][colIndex(r, "age")])
	}
	// 首批 1 行，续取，整篇文档
	r, err := s.Exec(ctxT(t), `db.users.find().sort({_id: 1})`, nil, 1)
	if err != nil || len(r.Rows) != 1 || !r.HasMore {
		t.Fatalf("首批应 1 行且有更多：%+v %v", r, err)
	}
	rows, more, err := s.Fetch(ctxT(t), 10)
	if err != nil || len(rows) != 2 || more {
		t.Fatalf("续取应得到 2 行：%v %v %v", rows, more, err)
	}
	doc, err := s.Document(ctxT(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(doc)
	if !strings.Contains(string(b), `"vip":{"$json":true}`) || !strings.HasPrefix(string(b), `{"_id":`) {
		t.Fatalf("整篇文档不对：%s", b)
	}
	// 各种结果形式
	if r = exec1(t, s, `db.users.countDocuments({age: {$gt: 18}})`); r.Kind != driver.KindText || r.Text != "2" {
		t.Fatalf("countDocuments：%+v", r)
	}
	if r = exec1(t, s, `db.users.find({age: {$gt: 18}}).count()`); r.Text != "2" {
		t.Fatalf("count()：%+v", r)
	}
	if r = exec1(t, s, `db.users.estimatedDocumentCount()`); r.Text != "3" {
		t.Fatalf("estimatedDocumentCount：%+v", r)
	}
	if r = exec1(t, s, `db.users.distinct("name", {age: {$lt: 40}})`); r.Kind != driver.KindDoc {
		t.Fatalf("distinct：%+v", r)
	}
	if r = exec1(t, s, `db.users.aggregate([{$group: {_id: null, total: {$sum: "$age"}}}])`); r.Kind != driver.KindRows || len(r.Rows) != 1 {
		t.Fatalf("aggregate：%+v", r)
	}
	if r = exec1(t, s, `db.users.findOne({_id: 2})`); len(r.Rows) != 1 || r.Rows[0][colIndex(r, "name")] != "bob" {
		t.Fatalf("findOne：%+v", r)
	}
	r = exec1(t, s, `db.users.updateOne({_id: 2}, {$set: {age: NumberLong("18")}, $inc: {v: 1}})`)
	if m := docOf(t, r); m["matchedCount"].(float64) != 1 || m["modifiedCount"].(float64) != 1 {
		t.Fatalf("updateOne：%v", m)
	}
	r = exec1(t, s, `db.users.findOneAndUpdate({_id: 2}, {$set: {name: "bobby"}}, {returnDocument: "after"})`)
	if m := docOf(t, r); m["name"] != "bobby" {
		t.Fatalf("findOneAndUpdate：%v", m)
	}
	r = exec1(t, s, `db.users.bulkWrite([{insertOne: {document: {_id: 9, name: "x"}}}, {deleteOne: {filter: {_id: 9}}}])`)
	if m := docOf(t, r); m["insertedCount"].(float64) != 1 || m["deletedCount"].(float64) != 1 {
		t.Fatalf("bulkWrite：%v", m)
	}
	exec1(t, s, `db.users.createIndex({name: 1, age: -1}, {unique: true})`)
	r = exec1(t, s, `db.users.getIndexes()`)
	if len(r.Rows) != 2 {
		t.Fatalf("getIndexes 应有 2 个：%+v", r)
	}
	exec1(t, s, `db.users.dropIndex("name_1_age_-1")`)
	if r = exec1(t, s, `db.users.explain("executionStats").find({age: {$gt: 1}})`); r.Kind != driver.KindDoc || !strings.Contains(docText(r), "executionStats") {
		t.Fatalf("explain：%+v", r)
	}
	if r = exec1(t, s, `db.users.find({age: {$gt: 1}}).explain()`); r.Kind != driver.KindDoc {
		t.Fatalf("find().explain()：%+v", r)
	}
	format, er, err := s.Explain(ctxT(t), `db.users.deleteMany({age: {$gt: 100}})`)
	if err != nil || format != "json" || len(er.Rows) != 1 {
		t.Fatalf("执行计划按钮：%v %+v", err, er)
	}
	if n, _ := c.client.Database(db).Collection("users").CountDocuments(ctxT(t), bson.D{}); n != 3 {
		t.Fatal("解释写命令不应改数据")
	}
	exec1(t, s, `db.runCommand({ping: 1})`)
	if r = exec1(t, s, `show collections`); r.Kind != driver.KindRows || len(r.Rows) != 1 {
		t.Fatalf("show collections：%+v", r)
	}
	if r = exec1(t, s, `show dbs`); r.Kind != driver.KindRows {
		t.Fatalf("show dbs：%+v", r)
	}
	if r = exec1(t, s, `db`); r.Text != db {
		t.Fatalf("db：%+v", r)
	}
	exec1(t, s, `use other_`+db)
	if s.Database(ctxT(t)) != "other_"+db {
		t.Fatal("use 没有切换库")
	}
	exec1(t, s, `use `+db)
	if r = exec1(t, s, `db.getSiblingDB("admin").runCommand({buildInfo: 1})`); r.Kind != driver.KindDoc {
		t.Fatalf("getSiblingDB：%+v", r)
	}
	exec1(t, s, `db.users.deleteMany({_id: {$in: [1, 2]}})`)
	if n, _ := c.client.Database(db).Collection("users").CountDocuments(ctxT(t), bson.D{}); n != 1 {
		t.Fatal("deleteMany 没有生效")
	}
	// 一律禁止与解析错误
	execErr(t, s, `db.users.find({$where: "sleep(100)"})`, "安全原因")
	execErr(t, s, `db.users.find({a: b})`, "不支持变量")
	execErr(t, s, `db.users.find().forEach(function(d){})`, "不支持函数")
	execErr(t, s, `BEGIN`, "单机")
	execErr(t, s, `db.users.nosuch()`, "不支持集合方法")
	execErr(t, s, `db.users.insertOne({_id: 3})`, "duplicate key")

	// 只读会话：写命令拒绝（驱动自己检查）
	ro := openSess(t, c, db, true)
	if _, err := ro.Exec(ctxT(t), `db.users.insertOne({x: 1})`, nil, 10); err != driver.ErrReadOnly {
		t.Fatalf("只读会话应拒绝写：%v", err)
	}
	if _, err := ro.Exec(ctxT(t), `db.runCommand({drop: "users"})`, nil, 10); err != driver.ErrReadOnly {
		t.Fatalf("只读会话应拒绝 runCommand 里的写命令：%v", err)
	}
	if r := exec1(t, ro, `db.users.find()`); r.Editable == nil || r.Editable.OK {
		t.Fatalf("只读会话的结果不应可编辑：%+v", r.Editable)
	}
}

func TestIntegrationTransactions(t *testing.T) {
	c := openConn(t, testURI(t, true), nil)
	db := testDB(t, c)
	s := openSess(t, c, db, false)
	exec1(t, s, `db.t.insertOne({_id: 0})`)
	exec1(t, s, `BEGIN`)
	if !s.InTx() {
		t.Fatal("BEGIN 后应在事务里")
	}
	exec1(t, s, `db.t.insertOne({_id: 1})`)
	exec1(t, s, `ROLLBACK`)
	if n, _ := c.client.Database(db).Collection("t").CountDocuments(ctxT(t), bson.D{}); n != 1 {
		t.Fatalf("回滚后应只有 1 篇：%d", n)
	}
	exec1(t, s, `session.startTransaction()`)
	exec1(t, s, `db.t.insertOne({_id: 2})`)
	exec1(t, s, `db.t.updateOne({_id: 0}, {$set: {x: 1}})`)
	if n, _ := c.client.Database(db).Collection("t").CountDocuments(ctxT(t), bson.D{}); n != 1 {
		t.Fatalf("提交前外面看不到：%d", n)
	}
	exec1(t, s, `COMMIT`)
	if n, _ := c.client.Database(db).Collection("t").CountDocuments(ctxT(t), bson.D{}); n != 2 {
		t.Fatalf("提交后应有 2 篇：%d", n)
	}
	// 事务里不能 use
	exec1(t, s, `BEGIN`)
	execErr(t, s, `use x`, "事务进行中")
	s.Close()
	if s.InTx() {
		t.Fatal("关闭会话应回滚事务")
	}
}

func TestIntegrationCancel(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	coll := c.client.Database(db).Collection("big")
	var docs []any
	for i := 0; i < 20000; i++ {
		docs = append(docs, bson.D{{Key: "_id", Value: i}, {Key: "k", Value: i % 1000}, {Key: "pad", Value: strings.Repeat("x", 50)}})
	}
	if _, err := coll.InsertMany(ctxT(t), docs); err != nil {
		t.Fatal(err)
	}
	s := openSess(t, c, db, false)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		// 没有索引的自连接：O(n²)，要跑很久
		_, err := s.Exec(context.Background(), `db.big.aggregate([{$lookup: {from: "big", localField: "k", foreignField: "pad", as: "x"}}, {$count: "n"}])`, nil, 10)
		done <- err
	}()
	time.Sleep(800 * time.Millisecond)
	if err := s.Cancel(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("取消后应返回错误")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("取消后 20 秒还没返回")
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("取消太慢")
	}
	// 服务器上不应还有这个会话的操作
	time.Sleep(300 * time.Millisecond)
	cur, err := c.client.Database("admin").Aggregate(ctxT(t), bson.A{bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: true}}}},
		bson.D{{Key: "$match", Value: bson.D{{Key: "ns", Value: db + ".big"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if cur.Next(ctxT(t)) {
		t.Fatalf("取消后服务器上还有操作：%s", cur.Current)
	}
	cur.Close(ctxT(t))
	// 会话还能继续用
	if r := exec1(t, s, `db.big.countDocuments({k: 1})`); r.Text != "20" {
		t.Fatalf("取消后会话应能继续用：%+v", r)
	}
}
