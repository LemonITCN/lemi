package lang

import (
	"encoding/json"
	"strings"
	"testing"
)

func comp(l, src string, schema map[string]any, explicit bool) (Completion, int) {
	i := strings.Index(src, "|")
	text := src[:i] + src[i+1:]
	pos := u16Len(src[:i])
	return Complete(l, text, pos, schema, explicit), pos
}

func labels(c Completion) []string {
	out := make([]string, len(c.Items))
	for i, it := range c.Items {
		out[i] = it.Label
	}
	return out
}

func find(c Completion, label string) (Item, bool) {
	for _, it := range c.Items {
		if it.Label == label {
			return it, true
		}
	}
	return Item{}, false
}

func idx(c Completion, label string) int {
	for i, it := range c.Items {
		if it.Label == label {
			return i
		}
	}
	return -1
}

func sqlSchema() map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(`{"tables": {"users": ["id", "name", "email", "count_total"], "user_roles": ["user_id", "role"],
		"orders": ["id", "user_id", "amount"], "order items": ["id"], "order": ["id"], "Users2": ["Id"]}}`), &m)
	return m
}

func TestCompleteSQLTables(t *testing.T) {
	c, _ := comp(LangMySQL, "SELECT * FROM us|", sqlSchema(), true)
	if len(c.Items) < 2 || c.Items[0].Kind != KTable || c.Items[0].Label != "user_roles" && c.Items[0].Label != "users" {
		t.Fatalf("FROM 后应先给表：%v", labels(c))
	}
	if c.From != len("SELECT * FROM ") || c.To != len("SELECT * FROM us") {
		t.Fatalf("替换范围 %d..%d", c.From, c.To)
	}
	for i, it := range c.Items {
		if it.Sort != i {
			t.Fatal("Sort 应为 0..n-1")
		}
		if !strings.Contains(strings.ToLower(it.Label), "us") {
			t.Fatalf("没过滤：%v", labels(c))
		}
	}
	c, _ = comp(LangMySQL, "SELECT * FROM or|", sqlSchema(), true)
	if it, ok := find(c, "order items"); !ok || it.Insert != "`order items`" {
		t.Fatalf("含空格的表名要加反引号：%+v", it)
	}
	if it, ok := find(c, "order"); !ok || it.Insert != "`order`" {
		t.Fatalf("保留字表名要加反引号：%+v", it)
	}
	c, _ = comp(LangPostgres, "SELECT * FROM Us|", sqlSchema(), true)
	if it, ok := find(c, "Users2"); !ok || it.Insert != `"Users2"` {
		t.Fatalf("PG 含大写的名字要加双引号：%+v %v", it, labels(c))
	}
	c, _ = comp(LangPostgres, "SELECT * FROM public.|", sqlSchema(), true)
	if _, ok := find(c, "orders"); !ok {
		t.Fatalf("模式名后给表：%v", labels(c))
	}
}

func TestCompleteSQLColumnsAliases(t *testing.T) {
	c, pos := comp(LangMySQL, "SELECT u.| FROM users u", sqlSchema(), false)
	if strings.Join(labels(c), ",") != "id,name,email,count_total" || c.From != pos || c.Items[0].Kind != KColumn {
		t.Fatalf("别名点号后给列：%v", labels(c))
	}
	c, _ = comp(LangMySQL, "SELECT orders.am| FROM orders", sqlSchema(), false)
	if strings.Join(labels(c), ",") != "amount" {
		t.Fatalf("表名点号后给列：%v", labels(c))
	}
	c, _ = comp(LangMySQL, "SELECT | FROM users AS u JOIN orders o ON o.user_id = u.id", sqlSchema(), true)
	l := labels(c)
	if len(l) < 4 || l[0] != "u" || l[1] != "o" || c.Items[0].Kind != KAlias || len(l) > MaxItems {
		t.Fatalf("表达式位置先给别名：%v", l)
	}
	if idx(c, "amount") < 0 || idx(c, "user_roles") < idx(c, "amount") || idx(c, "COUNT") < idx(c, "user_roles") {
		t.Fatalf("别名、列、表、函数的顺序不对：%v", l)
	}
	c, _ = comp(LangMySQL, "SELECT * FROM users WHERE c|", sqlSchema(), false)
	if idx(c, "count_total") != 0 || idx(c, "COUNT") < 0 || idx(c, "CASE") < idx(c, "COUNT") {
		t.Fatalf("列、函数、关键字的顺序不对：%v", labels(c))
	}
	c, _ = comp(LangMySQL, "SELECT `na|", sqlSchema(), true)
	_ = c
	c, _ = comp(LangMySQL, "SELECT `na| FROM users", sqlSchema(), true)
	if it, ok := find(c, "name"); !ok || it.Insert != "`name`" || c.From != len("SELECT ") {
		t.Fatalf("引号里补全：%+v from=%d %v", it, c.From, labels(c))
	}
}

func TestCompleteSQLContext(t *testing.T) {
	c, _ := comp(LangMySQL, "sel|", sqlSchema(), false)
	if len(c.Items) == 0 || c.Items[0].Label != "SELECT" || c.Items[0].Kind != KKeyword {
		t.Fatalf("语句开头给语句关键字（大写）：%v", labels(c))
	}
	if c, _ := comp(LangMySQL, "SELECT 'us|'", sqlSchema(), true); len(c.Items) != 0 {
		t.Fatalf("字符串里不补全：%v", labels(c))
	}
	if c, _ := comp(LangMySQL, "SELECT 1 -- us|", sqlSchema(), true); len(c.Items) != 0 {
		t.Fatalf("注释里不补全：%v", labels(c))
	}
	if c, _ := comp(LangMySQL, "SELECT * FROM |", sqlSchema(), false); len(c.Items) != 0 {
		t.Fatalf("不是手动触发、光标不在词上时不给：%v", labels(c))
	}
	c, _ = comp(LangMySQL, "SELECT 1; SELECT * FROM users u WHERE |; SELECT 2 FROM orders o", sqlSchema(), true)
	if idx(c, "o") >= 0 || idx(c, "u") != 0 {
		t.Fatalf("别名只看当前语句：%v", labels(c))
	}
	c, _ = comp(LangSQLite, "SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE am|", sqlSchema(), false)
	if idx(c, "amount") < 0 {
		t.Fatalf("子查询里的表：%v", labels(c))
	}
	c, _ = comp(LangMySQL, "SELECT x|", nil, false)
	if len(c.Items) == 0 {
		t.Fatal("没有 schema 时也应给关键字与函数")
	}
	b, _ := json.Marshal(c)
	if !strings.Contains(string(b), `"items":[`) {
		t.Fatalf("JSON：%s", b)
	}
	var weird map[string]any
	_ = json.Unmarshal([]byte(`{"tables": {"t": "not a list", "u": [1, "ok"]}, "x": 1}`), &weird)
	c, _ = comp(LangMySQL, "SELECT * FROM |", weird, true)
	if idx(c, "t") < 0 || idx(c, "u") < 0 {
		t.Fatalf("类型不对的 schema 当空：%v", labels(c))
	}
}

func mongoSchema() map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(`{"collections": {"users": ["_id", "name", "age", "address.city"], "orders": ["_id", "amount", "customerId", "status"], "my-logs": ["msg"]}}`), &m)
	return m
}

func TestCompleteMongo(t *testing.T) {
	c, _ := comp(LangMongo, "db.|", mongoSchema(), false)
	if len(c.Items) < 3 || c.Items[0].Kind != KCollection || idx(c, "getCollection") < 0 {
		t.Fatalf("db. 后给集合与 db 方法：%v", labels(c))
	}
	if it, ok := find(c, "my-logs"); !ok || it.Insert != `getCollection("my-logs")` {
		t.Fatalf("集合名不是合法标识符时用 getCollection：%+v", it)
	}
	c, _ = comp(LangMongo, "db.users.fi|", mongoSchema(), false)
	if strings.Join(labels(c), ",") != "find,findOne,findOneAndUpdate,findOneAndReplace,findOneAndDelete" || c.Items[0].Kind != KMethod {
		t.Fatalf("集合方法：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.users.find({}).so|", mongoSchema(), false)
	if idx(c, "sort") != 0 || idx(c, "noCursorTimeout") != 1 {
		t.Fatalf("游标方法（前缀匹配在子串匹配前）：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.getCollection('users').cou|", mongoSchema(), false)
	if idx(c, "countDocuments") < 0 {
		t.Fatalf("getCollection 后给集合方法：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.users.find({ |", mongoSchema(), true)
	if idx(c, "name") < 0 || idx(c, "$or") < 0 || idx(c, "name") > idx(c, "$or") || idx(c, "address.city") < 0 {
		t.Fatalf("查询条件给字段与 $or：%v", labels(c))
	}
	if it, _ := find(c, "address.city"); it.Insert != `"address.city"` {
		t.Fatalf("带点的字段要加引号：%+v", it)
	}
	c, _ = comp(LangMongo, "db.users.find({ age: { $g| } })", mongoSchema(), false)
	if strings.Join(labels(c), ",") != "$gt,$gte,$geoWithin,$geoIntersects,$geometry" {
		t.Fatalf("字段值里给比较操作符：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.orders.aggregate([{ $m|", mongoSchema(), false)
	if idx(c, "$match") != 0 || idx(c, "$merge") < 0 {
		t.Fatalf("聚合阶段：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.orders.aggregate([{ $match: { st| } }])", mongoSchema(), false)
	if idx(c, "status") != 0 {
		t.Fatalf("$match 里给字段：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.orders.aggregate([{ $group: { _id: \"$customerId\", total: { $su| } } }])", mongoSchema(), false)
	if idx(c, "$sum") != 0 {
		t.Fatalf("$group 的累加器：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.orders.aggregate([{ $group: { _id: \"$am|\" } }])", mongoSchema(), false)
	if strings.Join(labels(c), ",") != "$amount" || c.Items[0].Insert != "$amount" {
		t.Fatalf("字符串里的字段路径：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.users.updateOne({ _id: 1 }, { $s| })", mongoSchema(), false)
	if idx(c, "$set") != 0 || idx(c, "$setOnInsert") < 0 {
		t.Fatalf("更新操作符：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.users.updateOne({ _id: 1 }, { $set: { na| } })", mongoSchema(), false)
	if strings.Join(labels(c), ",") != "name" {
		t.Fatalf("$set 里给字段：%v", labels(c))
	}
	c, _ = comp(LangMongo, "d|", mongoSchema(), false)
	if idx(c, "db") != 0 {
		t.Fatalf("语句开头给 db：%v", labels(c))
	}
	if c, _ := comp(LangMongo, "db.users.find({ a: 'x| ' })", mongoSchema(), true); len(c.Items) != 0 {
		t.Fatalf("普通字符串里不补全：%v", labels(c))
	}
	c, _ = comp(LangMongo, "db.users.find({ a: |", mongoSchema(), true)
	if idx(c, "ObjectId") < 0 {
		t.Fatalf("值的位置给构造函数：%v", labels(c))
	}
}

func TestCompleteRedis(t *testing.T) {
	schema := map[string]any{"prefixes": []any{"user:", "session:"}, "keys": []any{"user:1", "counter"}}
	c, _ := comp(LangRedis, "ge|", schema, false)
	if idx(c, "GET") != 0 || c.Items[0].Kind != KCommand || c.Items[0].Detail != "key" || c.From != 0 {
		t.Fatalf("命令：%+v", c.Items)
	}
	c, _ = comp(LangRedis, "GET us|", schema, false)
	if strings.Join(labels(c), ",") != "user:,user:1" || c.Items[0].Kind != KKey || c.From != 4 {
		t.Fatalf("键：%v", labels(c))
	}
	c, _ = comp(LangRedis, "CLIENT K|", schema, false)
	if idx(c, "KILL") != 0 {
		t.Fatalf("子命令：%v", labels(c))
	}
	c, _ = comp(LangRedis, "SET k v |", schema, true)
	if idx(c, "EX") < 0 || idx(c, "NX") < 0 || idx(c, "user:") >= 0 {
		t.Fatalf("选项：%v", labels(c))
	}
	c, _ = comp(LangRedis, "MSET a 1 |", schema, true)
	if idx(c, "user:") < 0 {
		t.Fatalf("MSET 的第三个参数是键：%v", labels(c))
	}
	if c, _ := comp(LangRedis, "# GE|", schema, true); len(c.Items) != 0 {
		t.Fatalf("注释里不补全：%v", labels(c))
	}
	c, _ = comp(LangRedis, "GET a\nhg|", schema, false)
	if idx(c, "HGET") != 0 {
		t.Fatalf("第二行的命令：%v", labels(c))
	}
}

func esSchema() map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(`{"indices": {"logs-2026": ["msg", "level", "@timestamp"], "users": ["name", "age"]}, "aliases": ["logs"]}`), &m)
	return m
}

func TestCompleteES(t *testing.T) {
	c, _ := comp(LangES, "g|", esSchema(), false)
	if strings.Join(labels(c), ",") != "GET" {
		t.Fatalf("方法：%v", labels(c))
	}
	c, _ = comp(LangES, "GET |", esSchema(), true)
	if idx(c, "logs-2026") != 0 || idx(c, "logs") < 0 || idx(c, "_search") < 0 || c.Items[0].Kind != KIndex {
		t.Fatalf("路径第一段：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_s|", esSchema(), false)
	if idx(c, "_search") != 0 || idx(c, "_settings") < 0 || c.Items[0].Kind != KPath {
		t.Fatalf("索引后的端点：%v", labels(c))
	}
	c, _ = comp(LangES, "GET _cat/in|", esSchema(), false)
	if idx(c, "indices") != 0 {
		t.Fatalf("_cat：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search?pre|", esSchema(), false)
	if strings.Join(labels(c), ",") != "pretty" {
		t.Fatalf("查询串：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"q|", esSchema(), false)
	if idx(c, "query") != 0 || c.Items[0].Insert != "query" {
		t.Fatalf("请求体根：%+v", c.Items)
	}
	c, _ = comp(LangES, "GET users/_search\n{\"query\": {\"bool\": {\"m|", esSchema(), false)
	if strings.Join(labels(c), ",") != "must,must_not,minimum_should_match" {
		t.Fatalf("bool：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"query\": {\"match\": {\"|", esSchema(), false)
	if strings.Join(labels(c), ",") != "name,age" || c.Items[0].Kind != KField {
		t.Fatalf("match 里给字段：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"query\": {\"bool\": {\"filter\": [{\"te|", esSchema(), false)
	if idx(c, "term") != 0 || idx(c, "terms") < 0 {
		t.Fatalf("filter 数组里的查询：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"aggs\": {\"by_age\": {\"t|", esSchema(), false)
	if idx(c, "terms") != 0 || idx(c, "top_hits") < 0 {
		t.Fatalf("聚合类型：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"aggs\": {\"by_age\": {\"terms\": {\"f|", esSchema(), false)
	if strings.Join(labels(c), ",") != "field" {
		t.Fatalf("terms 参数：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\"aggs\": {\"by_age\": {\"terms\": {\"field\": \"a|", esSchema(), false)
	if idx(c, "age") != 0 || c.Items[0].Insert != "age" {
		t.Fatalf("field 的值给字段：%v", labels(c))
	}
	c, _ = comp(LangES, "PUT users\n{\"mappings\": {\"properties\": {\"title\": {\"type\": \"te|", esSchema(), false)
	if idx(c, "text") != 0 {
		t.Fatalf("字段类型：%v", labels(c))
	}
	c, _ = comp(LangES, "PUT users\n{\"s|", esSchema(), false)
	if idx(c, "settings") != 0 {
		t.Fatalf("建索引的根：%v", labels(c))
	}
	c, _ = comp(LangES, "GET users/_search\n{\n  qu|", esSchema(), false)
	if it, ok := find(c, "query"); !ok || it.Insert != `"query"` {
		t.Fatalf("没有引号时插入带引号的键：%+v", it)
	}
	if c, _ := comp(LangES, "# GE|", esSchema(), true); len(c.Items) != 0 {
		t.Fatalf("注释里不补全：%v", labels(c))
	}
	// 上一条请求体括号没配平：方法行照样开始新请求，补全按新请求自己的请求体与路径
	c, _ = comp(LangES, "POST logs-2026/_search\n{\n  \"query\": {\nGET users/_search\n{\"q|", esSchema(), false)
	if idx(c, "query") != 0 {
		t.Fatalf("新请求的请求体根：%v", labels(c))
	}
	c, _ = comp(LangES, "POST logs-2026/_search\n{\n  \"query\": {\nGET users/_search\n{\"query\": {\"match\": {\"|", esSchema(), false)
	if strings.Join(labels(c), ",") != "name,age" {
		t.Fatalf("新请求的索引字段：%v", labels(c))
	}
	c, _ = comp(LangES, "POST logs-2026/_search\n{\n  \"query\": {\nGET users/_s|", esSchema(), false)
	if idx(c, "_search") != 0 {
		t.Fatalf("新请求的路径：%v", labels(c))
	}
}

// 行尾续行、引号里的换行与服务端 rsyntax 一致：续行后面的参数接着数，引号里的 # 不是注释。
func TestCompleteRedisMultiline(t *testing.T) {
	schema := map[string]any{"prefixes": []any{"user:"}, "keys": []any{"user:1"}}
	c, _ := comp(LangRedis, "MSET a 1 \\\n  |", schema, true)
	if idx(c, "user:") < 0 {
		t.Fatalf("续行后 MSET 的第三个参数是键：%v", labels(c))
	}
	c, _ = comp(LangRedis, "SET k 'a\n# b' |", schema, true)
	if idx(c, "EX") < 0 {
		t.Fatalf("引号里的换行不切断命令：%v", labels(c))
	}
	c, _ = comp(LangRedis, "SET k \"x\nGE|", schema, false)
	if len(c.Items) != 0 {
		t.Fatalf("没闭合的引号里不给命令：%v", labels(c))
	}
	src := "HSET h f1 v1 \\\n  f2 "
	if s := SignatureAt(LangRedis, src, u16Len(src)); !strings.HasPrefix(s.Label, "HSET") || s.Active < 0 {
		t.Fatalf("续行后仍有参数提示：%+v", s)
	}
}
