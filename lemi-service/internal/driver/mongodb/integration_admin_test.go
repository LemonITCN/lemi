package mongodb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func runPlan(t testing.TB, p *driver.Plan) {
	t.Helper()
	for i, s := range p.Steps {
		if err := s.Run(ctxT(t)); err != nil {
			t.Fatalf("第 %d 步 %s 失败：%v", i+1, s.Text, err)
		}
	}
}

func design(t testing.TB, c *Conn, db, table string, spec any) *driver.Plan {
	t.Helper()
	b, _ := json.Marshal(spec)
	p, err := c.PlanDesign(ctxT(t), driver.DesignRequest{Database: db, Table: table, Spec: b})
	if err != nil {
		t.Fatalf("设计失败：%v", err)
	}
	return p
}

func indexNames(t testing.TB, c *Conn, db, coll string) map[string]bson.Raw {
	t.Helper()
	cur, err := c.client.Database(db).Collection(coll).Indexes().List(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bson.Raw{}
	for cur.Next(ctxT(t)) {
		n, _ := cur.Current.Lookup("name").StringValueOK()
		out[n] = append(bson.Raw(nil), cur.Current...)
	}
	return out
}

func TestIntegrationDesigner(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	// 新建：选项 + 校验规则 + 索引（复合索引的键顺序保留）
	spec := map[string]any{
		"name":              "orders",
		"options":           json.RawMessage(`{"collation": {"locale": "zh"}}`),
		"validator":         json.RawMessage(`{"$jsonSchema": {"bsonType": "object", "required": ["user"]}}`),
		"validation_level":  "moderate",
		"validation_action": "warn",
		"indexes": []any{
			map[string]any{"name": "user_1_created_-1", "keys": json.RawMessage(`{"user": 1, "created": -1}`), "unique": true},
			map[string]any{"keys": json.RawMessage(`{"expires": 1}`), "ttl": 3600},
		},
	}
	p := design(t, c, db, "", spec)
	if len(p.Steps) != 3 || !strings.Contains(p.Steps[0].Text, "createCollection") || p.Atomic {
		t.Fatalf("新建的步骤不对：%+v", p.Texts())
	}
	runPlan(t, p)
	ix := indexNames(t, c, db, "orders")
	if len(ix) != 3 {
		t.Fatalf("应有 3 个索引：%v", ix)
	}
	keys, _ := ix["user_1_created_-1"].Lookup("key").DocumentOK()
	if el, _ := keys.Elements(); len(el) != 2 || el[0].Key() != "user" || el[1].Key() != "created" {
		t.Fatalf("复合索引的键顺序不对：%v", keys)
	}
	if ttl, _ := ix["expires_1"].Lookup("expireAfterSeconds").AsInt64OK(); ttl != 3600 {
		t.Fatalf("TTL 不对：%v", ix["expires_1"])
	}
	// 没有变化：空计划
	spec["name"] = ""
	if p := design(t, c, db, "orders", spec); len(p.Steps) != 0 {
		t.Fatalf("没有变化应是空计划：%v", p.Texts())
	}
	// 修改：TTL 与隐藏用 collMod，改键先删后建，删掉一个，加一个；校验级别改回 strict
	spec["indexes"] = []any{
		map[string]any{"name": "user_1_created_-1", "keys": json.RawMessage(`{"user": 1, "created": -1}`), "unique": true, "hidden": true},
		map[string]any{"name": "expires_1", "keys": json.RawMessage(`{"expires": 1}`), "ttl": 60},
		map[string]any{"name": "status_1", "keys": json.RawMessage(`{"status": 1}`)},
	}
	spec["validation_level"] = "strict"
	p = design(t, c, db, "orders", spec)
	texts := strings.Join(p.Texts(), "\n")
	if !strings.Contains(texts, `"validationLevel":"strict"`) || !strings.Contains(texts, `"hidden":true`) || !strings.Contains(texts, `"expireAfterSeconds":60`) ||
		!strings.Contains(texts, "createIndex") {
		t.Fatalf("修改的步骤不对：\n%s", texts)
	}
	runPlan(t, p)
	ix = indexNames(t, c, db, "orders")
	if h, _ := ix["user_1_created_-1"].Lookup("hidden").BooleanOK(); !h {
		t.Fatal("索引应已隐藏")
	}
	if _, ok := ix["status_1"]; !ok {
		t.Fatal("应新建 status_1")
	}
	// 去掉一个索引
	spec["indexes"] = []any{map[string]any{"name": "status_1", "keys": json.RawMessage(`{"status": 1}`)}}
	p = design(t, c, db, "orders", spec)
	if len(p.Steps) != 2 || !strings.Contains(p.Steps[0].Text, "dropIndex") {
		t.Fatalf("删除索引的步骤不对：%v", p.Texts())
	}
	runPlan(t, p)
	// 建集合时才能定的选项不能改
	b, _ := json.Marshal(map[string]any{"options": json.RawMessage(`{"capped": true, "size": 1024}`)})
	if _, err := c.PlanDesign(ctxT(t), driver.DesignRequest{Database: db, Table: "orders", Spec: b}); err == nil || !strings.Contains(err.Error(), "建集合时") {
		t.Fatalf("改 capped 应报错：%v", err)
	}
	// 未知字段、$where 拒绝
	if _, err := c.PlanDesign(ctxT(t), driver.DesignRequest{Database: db, Table: "orders", Spec: []byte(`{"bogus": 1}`)}); err == nil {
		t.Fatal("未知字段应报错")
	}
	if _, err := c.PlanDesign(ctxT(t), driver.DesignRequest{Database: db, Table: "orders", Spec: []byte(`{"validator": {"$where": "1"}}`)}); err == nil {
		t.Fatal("$where 校验规则应拒绝")
	}
	// 去掉校验规则
	p = design(t, c, db, "orders", map[string]any{"validator": nil})
	if len(p.Steps) != 0 {
		// validator: null 在 JSON 里与「不传」不同：这里传的是 Go 的 nil，Marshal 后为 null
		runPlan(t, p)
	}
}

func TestIntegrationActions(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	act := func(a, table string, params map[string]any) *driver.Plan {
		t.Helper()
		p, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: a, Database: db, Table: table, Params: params})
		if err != nil {
			t.Fatalf("%s：%v", a, err)
		}
		return p
	}
	runPlan(t, act(driver.ActNewCollection, "", map[string]any{"name": "a"}))
	// 带选项新建：固定集合 + 校验规则（文本里的字段顺序原样保留）
	p0 := act(driver.ActNewCollection, "", map[string]any{"name": "capped", "options": `{"capped": true, "size": 65536, "max": 10, "validator": {"$jsonSchema": {"required": ["x"]}}}`})
	if !strings.Contains(p0.Texts()[0], `createCollection("capped", {"capped":true,"size":65536,"max":10,"validator"`) {
		t.Fatalf("带选项新建的预览不对：%v", p0.Texts())
	}
	runPlan(t, p0)
	if capped, _ := c.client.Database(db).RunCommand(ctxT(t), bson.D{{Key: "collStats", Value: "capped"}}).Raw(); !capped.Lookup("capped").Boolean() {
		t.Fatal("固定集合没有建成")
	}
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActNewCollection, Database: db, Params: map[string]any{"name": "v", "options": `{"viewOn": "a"}`}}); err == nil {
		t.Fatal("新建集合的选项里不能建视图")
	}
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActNewCollection, Database: db, Params: map[string]any{"name": "w", "options": `{"validator": {"$where": "true"}}`}}); err == nil {
		t.Fatal("集合选项里的 $where 应拒绝")
	}
	runPlan(t, act(driver.ActDrop, "capped", nil))
	c.client.Database(db).Collection("a").InsertMany(ctxT(t), []any{bson.D{{Key: "x", Value: 1}}, bson.D{{Key: "x", Value: 2}}})
	p := act(driver.ActTruncate, "a", nil)
	if p.Count == nil || *p.Count != 2 {
		t.Fatalf("清空的数量不对：%+v", p)
	}
	runPlan(t, p)
	if n, _ := c.client.Database(db).Collection("a").CountDocuments(ctxT(t), bson.D{}); n != 0 {
		t.Fatal("清空没有生效")
	}
	runPlan(t, act(driver.ActNewIndex, "a", map[string]any{"name": "xy", "body": `{"x": 1, "y": -1}`}))
	if _, ok := indexNames(t, c, db, "a")["xy"]; !ok {
		t.Fatal("新建索引没有生效")
	}
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActNewIndex, Database: db, Table: "a", Params: map[string]any{"body": map[string]any{"x": 1.0, "y": 1.0}}}); err == nil {
		t.Fatal("对象形式的复合索引键应要求传文本")
	}
	runPlan(t, act(driver.ActNewIndex, "a", map[string]any{"body": map[string]any{"keys": map[string]any{"z": 1.0}, "unique": true}}))
	runPlan(t, act(driver.ActRename, "a", map[string]any{"new_name": "b"}))
	if names, _ := c.client.Database(db).ListCollectionNames(ctxT(t), bson.D{}); len(names) != 1 || names[0] != "b" {
		t.Fatalf("改名没有生效：%v", names)
	}
	runPlan(t, act(driver.ActDrop, "b", nil))
	if names, _ := c.client.Database(db).ListCollectionNames(ctxT(t), bson.D{}); len(names) != 0 {
		t.Fatalf("删除没有生效：%v", names)
	}
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActDrop, Database: db, Table: "nope"}); err != driver.ErrNotFound {
		t.Fatalf("删除不存在的集合应 ErrNotFound：%v", err)
	}
	other := db + "_x"
	p, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActCreateDatabase, Database: db, Params: map[string]any{"name": other + ".first"}})
	if err != nil {
		t.Fatal(err)
	}
	runPlan(t, p)
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActCreateDatabase, Database: db, Params: map[string]any{"name": "nocoll"}}); err == nil {
		t.Fatal("新建库不填集合应报错")
	}
	p, err = c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActDropDatabase, Database: other})
	if err != nil || len(p.Warnings) == 0 {
		t.Fatalf("删库计划不对：%+v %v", p, err)
	}
	runPlan(t, p)
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActDropDatabase, Database: "admin"}); err == nil {
		t.Fatal("不能删系统库")
	}
	if _, err := c.PlanAction(ctxT(t), driver.ActionRequest{Action: driver.ActFlush, Database: db}); err != driver.ErrUnsupported {
		t.Fatalf("不支持的动作应 ErrUnsupported：%v", err)
	}
	// GridFS 桶：删除时 files 与 chunks 一起删
	c.client.Database(db).Collection("fs.files").InsertOne(ctxT(t), bson.D{{Key: "f", Value: 1}})
	c.client.Database(db).Collection("fs.chunks").InsertOne(ctxT(t), bson.D{{Key: "c", Value: 1}})
	p = act(driver.ActDrop, "fs", nil)
	if len(p.Steps) != 2 {
		t.Fatalf("删 GridFS 桶应两步：%v", p.Texts())
	}
	runPlan(t, p)
}

func TestIntegrationMonitor(t *testing.T) {
	c := openConn(t, testURI(t, false), nil)
	db := testDB(t, c)
	secs, err := c.MonitorSections(ctxT(t))
	if err != nil || len(secs) < 5 {
		t.Fatalf("分区不对：%+v %v", secs, err)
	}
	for _, s := range secs {
		if s.ID == "repl" {
			t.Fatal("单机不应有副本集分区")
		}
	}
	st, err := c.MonitorData(ctxT(t), "status", nil)
	if err != nil || st.Values["op_command"] == "" || st.Values["conn_current"] == "" || st.Values["mem_resident"] == "" {
		t.Fatalf("状态指标不对：%v %v", st, err)
	}
	vars, err := c.MonitorData(ctxT(t), "variables", nil)
	if err != nil || len(vars.Values) < 50 {
		t.Fatalf("参数不对：%d %v", len(vars.Values), err)
	}
	c.client.Database(db).Collection("big").InsertOne(ctxT(t), bson.D{{Key: "x", Value: strings.Repeat("a", 1000)}})
	sizes, err := c.MonitorData(ctxT(t), "sizes", map[string]string{"limit": "500"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range sizes.Rows {
		if r["db"] == db && r["collection"] == "big" {
			found = true
		}
	}
	if !found {
		t.Fatalf("集合大小里应有测试集合：%v", sizes.Rows)
	}
	// 慢查询：打开 profiler（全部记录）后执行一条查询
	c.client.Database(db).RunCommand(ctxT(t), bson.D{{Key: "profile", Value: 2}})
	c.client.Database(db).Collection("big").FindOne(ctxT(t), bson.D{{Key: "x", Value: "zz"}})
	slow, err := c.MonitorData(ctxT(t), "slow", nil)
	if err != nil {
		t.Fatal(err)
	}
	prof := false
	for _, r := range slow.Rows {
		if r["source"] == "profiler" && strings.HasPrefix(r["ns"].(string), db) {
			prof = true
		}
	}
	if !prof {
		t.Fatalf("慢查询里应有 profiler 的记录：%v", slow.Rows)
	}
	c.client.Database(db).RunCommand(ctxT(t), bson.D{{Key: "profile", Value: 0}})
	// 当前操作：起一个长操作，按 opid 终止
	coll := c.client.Database(db).Collection("big")
	var docs []any
	for i := 0; i < 20000; i++ {
		docs = append(docs, bson.D{{Key: "k", Value: i % 1000}})
	}
	coll.InsertMany(ctxT(t), docs)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cur, err := coll.Aggregate(ctx, bson.A{bson.D{{Key: "$lookup", Value: bson.D{{Key: "from", Value: "big"}, {Key: "localField", Value: "k"}, {Key: "foreignField", Value: "x"}, {Key: "as", Value: "y"}}}},
			bson.D{{Key: "$count", Value: "n"}}}, options.Aggregate().SetComment("lemi-kill-test"))
		if err == nil {
			cur.Close(ctx)
		}
	}()
	var opid string
	for i := 0; i < 50 && opid == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		ops, err := c.MonitorData(ctxT(t), "processes", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ops.Rows {
			if cmd, _ := r["command"].(string); strings.Contains(cmd, "lemi-kill-test") {
				opid = r["opid"].(string)
			}
		}
	}
	if opid == "" {
		t.Fatal("当前操作里找不到长操作")
	}
	if err := c.MonitorAction(ctxT(t), "processes", "kill", opid); err != nil {
		t.Fatal(err)
	}
	if err := c.MonitorAction(ctxT(t), "processes", "bogus", opid); err != driver.ErrUnsupported {
		t.Fatalf("未知动作应 ErrUnsupported：%v", err)
	}
	// 副本集分区
	rs := openConn(t, testURI(t, true), nil)
	secs, _ = rs.MonitorSections(ctxT(t))
	hasRepl := false
	for _, s := range secs {
		hasRepl = hasRepl || s.ID == "repl"
	}
	if !hasRepl {
		t.Fatal("副本集应有副本集分区")
	}
	repl, err := rs.MonitorData(ctxT(t), "repl", nil)
	if err != nil || len(repl.Rows) != 1 || repl.Rows[0]["state"] != "PRIMARY" {
		t.Fatalf("副本集成员不对：%+v %v", repl, err)
	}
}

func TestIntegrationAccounts(t *testing.T) {
	uri := testURI(t, false)
	c := openConn(t, uri, nil)
	db := testDB(t, c)
	info, err := c.AccountsInfo(ctxT(t))
	if err != nil || len(info.Ops) < 8 {
		t.Fatalf("账号页描述不对：%+v %v", info, err)
	}
	user := "lemi_ro_" + db[len(db)-6:]
	pw := "s3cret-pass-123"
	p, err := c.PlanAccount(ctxT(t), "readonly_user", map[string]any{"name": user, "password": pw, "scope_db": db})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(p.Texts()); strings.Contains(string(b), pw) || !strings.Contains(string(b), "******") {
		t.Fatalf("预览里应打码口令：%s", b)
	}
	runPlan(t, p)
	t.Cleanup(func() {
		c.client.Database("admin").RunCommand(context.Background(), bson.D{{Key: "dropUser", Value: user}})
	})
	role := "lemi_role_" + db[len(db)-6:]
	runPlan(t, mustPlan(t, c, "create_role", map[string]any{"name": role, "db": "admin", "privileges": `[{"resource": {"db": "` + db + `", "collection": ""}, "actions": ["find"]}]`, "roles": ""}))
	t.Cleanup(func() {
		c.client.Database("admin").RunCommand(context.Background(), bson.D{{Key: "dropRole", Value: role}})
	})
	runPlan(t, mustPlan(t, c, "grant", map[string]any{"kind": "user", "name": user, "db": "admin", "roles": role + "@admin"}))
	list, err := c.ListAccounts(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var row, rrow map[string]any
	for _, a := range list {
		if a["name"] == user {
			row = a
		}
		if a["name"] == role {
			rrow = a
		}
	}
	if row == nil || !strings.Contains(row["roles"].(string), "read@"+db) || !strings.Contains(row["roles"].(string), role+"@admin") {
		t.Fatalf("账号列表不对：%v", row)
	}
	if rrow == nil || rrow["kind"] != "role" || rrow["privileges"] != 1 {
		t.Fatalf("角色不对：%v", rrow)
	}
	det, err := c.AccountDetail(ctxT(t), map[string]string{"kind": "user", "name": user, "db": "admin"})
	if err != nil || len(det.Lines) != 1 || !strings.Contains(det.Lines[0], "******") || det.Language != "mongo" {
		t.Fatalf("账号详情不对：%+v %v", det, err)
	}
	// 只读账号：只读凭据建池，写被服务器拒绝
	ro := openConn(t, uri, map[string]any{"ro_user": user, "ro_password": pw, "ro_auth_source": "admin", "_ro_pool": true})
	c.client.Database(db).Collection("x").InsertOne(ctxT(t), bson.D{{Key: "a", Value: 1}})
	s := openSess(t, ro, db, false)
	if !s.opts.ReadOnly {
		t.Fatal("只读凭据的池里会话应强制只读")
	}
	if r := exec1(t, s, `db.x.find()`); len(r.Rows) != 1 {
		t.Fatalf("只读账号应能读：%+v", r)
	}
	if _, err := ro.client.Database(db).Collection("x").InsertOne(ctxT(t), bson.D{{Key: "b", Value: 1}}); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("只读账号的写入应被服务器拒绝：%v", err)
	}
	runPlan(t, mustPlan(t, c, "password", map[string]any{"kind": "user", "name": user, "db": "admin", "password": "another-pass-456"}))
	runPlan(t, mustPlan(t, c, "revoke", map[string]any{"kind": "user", "name": user, "db": "admin", "roles": role + "@admin"}))
	if _, err := c.PlanAccount(ctxT(t), "create_user", map[string]any{"name": "x", "password": "short"}); err == nil {
		t.Fatal("短口令应拒绝")
	}
	runPlan(t, mustPlan(t, c, "drop", map[string]any{"kind": "role", "name": role, "db": "admin"}))
	runPlan(t, mustPlan(t, c, "drop", map[string]any{"kind": "user", "name": user, "db": "admin"}))
}

func mustPlan(t testing.TB, c *Conn, op string, params map[string]any) *driver.Plan {
	t.Helper()
	p, err := c.PlanAccount(ctxT(t), op, params)
	if err != nil {
		t.Fatalf("%s：%v", op, err)
	}
	return p
}
