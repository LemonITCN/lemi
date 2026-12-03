package elasticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 每个集群各跑一遍：连接与探测、控制台各种结果、只读与禁止、表格浏览与编辑（含乐观并发冲突、_bulk 中途失败的撤销）、深分页。

func TestESIntegration(t *testing.T) {
	for _, tg := range esTargets(t) {
		t.Run(tg.name, func(t *testing.T) {
			c := openES(t, tg.params, false)
			p := randName("lemi-t")
			cleanup(t, c, p)
			t.Run("连接", func(t *testing.T) { testConnInfo(t, c) })
			books := p + "-books"
			seedBooks(t, c, books)
			t.Run("控制台", func(t *testing.T) { testConsole(t, c, books) })
			t.Run("表格", func(t *testing.T) { testBrowseEdit(t, c, books) })
			t.Run("深分页", func(t *testing.T) { testDeepPaging(t, c, p+"-big") })
		})
	}
}

func testConnInfo(t *testing.T, c *Conn) {
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	si, err := c.Server(ctx)
	if err != nil || si.Version == "" || (si.Product != "Elasticsearch" && si.Product != "OpenSearch") {
		t.Fatalf("服务器信息不对：%+v %v", si, err)
	}
	nav, err := c.Navigate(ctx, driver.NavRequest{})
	if err != nil || len(nav.Nodes) != 4 || nav.Nodes[0].Group != groupIndexes || nav.Nodes[0].Kind != driver.NavFolder {
		t.Fatalf("根层应是四个分组：%+v %v", nav, err)
	}
	if _, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"nope"}}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的路径应 ErrNotFound：%v", err)
	}
	// 认证失败
	if c.cfg.Str("auth") == "basic" {
		bad := map[string]any{}
		for k, v := range c.cfg.Params {
			bad[k] = v
		}
		bad["password"] = "wrong-password"
		_, err := (&Driver{}).Open(ctx, &driver.ConnConfig{Params: bad})
		if err == nil || !strings.Contains(err.Error(), "认证失败") {
			t.Fatalf("口令错误应报认证失败：%v", err)
		}
	}
}

func seedBooks(t *testing.T, c *Conn, books string) {
	t.Helper()
	s := openSession(t, c, false)
	mustExec(t, s, "PUT "+books+"\n"+`{"settings": {"number_of_shards": 2, "number_of_replicas": 0},
 "mappings": {"properties": {"title": {"type": "text", "fields": {"keyword": {"type": "keyword"}}}, "n": {"type": "long"},
   "obj": {"properties": {"a": {"type": "keyword"}}}, "tags": {"type": "keyword"}, "big": {"type": "keyword"}}}}`)
	bulk := mustExec(t, s, `POST _bulk?refresh=true
{"index": {"_index": "`+books+`", "_id": "1"}}
{"title": "红楼梦", "n": 1, "obj": {"a": "x", "b": 1}, "tags": ["a", "b"]}
{"index": {"_index": "`+books+`", "_id": "2"}}
{"title": "西游记", "n": 2}
{"index": {"_index": "`+books+`", "_id": "3"}}
{"title": "水浒传", "n": 3, "big": 12345678901234567890}
{"index": {"_index": "`+books+`", "_id": "4", "routing": "r1"}}
{"title": "三国演义", "n": 4}
{"index": {"_index": "`+books+`", "_id": "5"}}
{"title": "聊斋", "n": 5, "_score": "源字段与元数据同名"}`)
	if bulk.Affected != 5 {
		t.Fatalf("种子数据没有全部写入：%s", bulk.Doc)
	}
}

func testConsole(t *testing.T, c *Conn, books string) {
	s := openSession(t, c, false)
	ctx := context.Background()
	// 搜索：文档行、首批之后续取（服务器端按 from 续查）、整篇文档
	res, err := s.Exec(ctx, "GET "+books+"/_search\n{\"size\": 3, \"sort\": [{\"n\": \"asc\"}]}", nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != driver.KindRows || res.Model != driver.ModelDocument || len(res.Rows) != 2 || !res.HasMore {
		t.Fatalf("搜索结果不对：%+v", res)
	}
	if res.Columns[0].Name != "_id" || res.Columns[1].Name != "_index" || res.Columns[2].Name != "_score" || colIndex(res, "_routing") >= 0 {
		t.Fatalf("前三列应为 _id、_index、_score：%+v", res.Columns)
	}
	if res.Editable == nil || !res.Editable.OK || res.Editable.Table != books || strings.Join(res.Editable.Key, ",") != "_id,_index,_score" {
		t.Fatalf("可编辑信息不对：%+v", res.Editable)
	}
	if v := res.Rows[0][colIndex(res, "title")]; v != "红楼梦" {
		t.Fatalf("字符串应为文本：%v", v)
	}
	if v, ok := res.Rows[0][colIndex(res, "n")].(driver.JSONValue); !ok || string(v.V.(json.RawMessage)) != "1" {
		t.Fatalf("数字应为 $json 原文：%#v", res.Rows[0][colIndex(res, "n")])
	}
	rows, more, err := s.Fetch(ctx, 10)
	if err != nil || len(rows) != 3 || more {
		t.Fatalf("续取应得到剩下 3 行（含服务器续查的 2 行）：%d %v %v", len(rows), more, err)
	}
	doc, err := s.(driver.DocumentSession).Document(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if big, ok := doc.(map[string]any)["big"].(driver.JSONValue); !ok || string(big.V.(json.RawMessage)) != "12345678901234567890" {
		t.Fatalf("整篇文档里的大整数应保留原文：%#v", doc)
	}
	// _source 里与元数据同名的字段
	res = mustExec(t, s, "GET "+books+"/_search\n{\"query\": {\"ids\": {\"values\": [\"5\"]}}}")
	if colIndex(res, "_source._score") < 0 {
		t.Fatalf("与 _score 同名的源字段应写成 _source._score：%+v", res.Columns)
	}
	// 路由字段
	res = mustExec(t, s, "GET "+books+"/_search\n{\"query\": {\"ids\": {\"values\": [\"4\"]}}}")
	if i := colIndex(res, "_routing"); i < 0 || res.Rows[0][i] != "r1" {
		t.Fatalf("有路由时应有 _routing 列：%+v", res)
	}
	// _cat：表格行
	res = mustExec(t, s, "GET _cat/indices/"+books+"?h=index,docs.count")
	if res.Kind != driver.KindRows || len(res.Rows) != 1 || res.Rows[0][colIndex(res, "index")] != books {
		t.Fatalf("_cat 应展开为表格：%+v", res)
	}
	// 用户指定了 format 时原样返回文本
	res = mustExec(t, s, "GET _cat/indices/"+books+"?format=txt&v")
	if res.Kind != driver.KindText || !strings.Contains(res.Text, books) {
		t.Fatalf("format=txt 应返回文本：%+v", res)
	}
	// SQL：ES 的 _sql、OpenSearch 的 _plugins/_sql
	sql := "POST _sql\n{\"query\": \"SELECT n FROM \\\"" + books + "\\\" ORDER BY n\", \"fetch_size\": 2}"
	if c.flavor.OpenSearch() {
		sql = "POST _plugins/_sql\n{\"query\": \"SELECT n FROM `" + books + "` ORDER BY n\", \"fetch_size\": 2}"
	}
	res, err = s.Exec(ctx, sql, nil, 500)
	if err != nil {
		t.Fatal(err)
	}
	all := res.Rows
	for more := res.HasMore; more; {
		var r [][]any
		r, more, err = s.Fetch(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, r...)
	}
	if res.Kind != driver.KindRows || len(all) != 5 || all[0][0] != "1" || all[4][0] != "5" {
		t.Fatalf("SQL 结果不对：%+v %v", res.Columns, all)
	}
	// 单篇文档：kind=doc；没找到也是 doc（不是错误）
	res = mustExec(t, s, "GET "+books+"/_doc/1")
	if res.Kind != driver.KindDoc || !strings.Contains(string(res.Doc.(json.RawMessage)), "红楼梦") {
		t.Fatalf("取文档应为 doc：%+v", res)
	}
	res = mustExec(t, s, "GET "+books+"/_doc/nope")
	if res.Kind != driver.KindDoc || !strings.Contains(string(res.Doc.(json.RawMessage)), `"found":false`) {
		t.Fatalf("没找到的文档也是 doc：%+v", res)
	}
	res = mustExec(t, s, "HEAD "+books)
	if res.Kind != driver.KindText || res.Text != "200 OK" {
		t.Fatalf("HEAD 应返回状态文本：%+v", res)
	}
	if _, err := s.Exec(ctx, "GET lemi-no-such-index/_search", nil, 10); err == nil || !strings.Contains(err.Error(), "index_not_found_exception") {
		t.Fatalf("不存在的索引应报 index_not_found：%v", err)
	}
	// 聚合：整个响应作为文档
	res = mustExec(t, s, "GET "+books+"/_search\n{\"size\": 0, \"aggs\": {\"m\": {\"max\": {\"field\": \"n\"}}}}")
	if res.Kind != driver.KindDoc {
		t.Fatalf("聚合应返回 doc：%+v", res.Kind)
	}
	// 写：影响数量
	res = mustExec(t, s, "POST _bulk?refresh=true\n{\"index\": {\"_index\": \""+books+"\", \"_id\": \"tmp\"}}\n{\"n\": 99}\n{\"delete\": {\"_index\": \""+books+"\", \"_id\": \"tmp\"}}")
	if res.Affected != 2 {
		t.Fatalf("_bulk 应影响 2 条：%d", res.Affected)
	}
	// 执行计划
	format, ex, err := s.(driver.Explainer).Explain(ctx, "GET "+books+"/_search\n{\"query\": {\"match\": {\"title\": \"红楼梦\"}}}")
	if err != nil || format != "json" || !strings.Contains(ex.Rows[0][0].(string), "profile") {
		t.Fatalf("执行计划不对：%v %v", err, ex)
	}
	// 禁止的请求、只读会话
	if _, err := s.Exec(ctx, "POST _nodes/_shutdown", nil, 1); err == nil || !strings.Contains(err.Error(), "安全") {
		t.Fatalf("关闭节点应被拒绝：%v", err)
	}
	ro := openSession(t, c, true)
	if _, err := ro.Exec(ctx, "PUT "+books+"/_doc/9\n{}", nil, 1); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("只读会话应拒绝写：%v", err)
	}
	if res := mustExec(t, ro, "GET "+books+"/_count"); res.Kind != driver.KindDoc {
		t.Fatalf("只读会话可以读：%+v", res)
	}
	if err := ro.Use(ctx, "other"); err == nil {
		t.Fatal("ES 只有一个库 _")
	}
}

func testBrowseEdit(t *testing.T, c *Conn, books string) {
	ctx := context.Background()
	page, err := c.BrowseData(ctx, driver.DataRequest{Database: DB, Table: books, Where: "n:>1", OrderBy: "n:desc", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	r := page.Result
	if len(r.Rows) != 2 || !r.HasMore || r.Cursor == "" || colIndex(r, "_score") >= 0 || r.Editable == nil || !r.Editable.OK {
		t.Fatalf("第一页不对：%+v", r)
	}
	ni := colIndex(r, "n")
	if string(r.Rows[0][ni].(driver.JSONValue).V.(json.RawMessage)) != "5" {
		t.Fatalf("排序不对：%v", r.Rows)
	}
	page, err = c.BrowseData(ctx, driver.DataRequest{Database: DB, Table: books, Where: "n:>1", OrderBy: "n:desc", Limit: 2, Cursor: r.Cursor})
	if err != nil || len(page.Result.Rows) != 2 || page.Result.HasMore {
		t.Fatalf("第二页不对：%+v %v", page, err)
	}
	if n, err := c.CountData(ctx, driver.DataRequest{Table: books, Where: `{"query": {"range": {"n": {"gte": 4}}}}`}); err != nil || n != 2 {
		t.Fatalf("计数不对：%d %v", n, err)
	}
	if _, err := c.BrowseData(ctx, driver.DataRequest{Table: books, Where: "{bad"}); err == nil {
		t.Fatal("错误的条件应报错")
	}
	key := func(id string) map[string]any { return map[string]any{"_id": id, "_index": books} }
	// 预览不写
	pv, err := c.ApplyData(ctx, driver.DataApply{Database: DB, Table: books, DryRun: true, Changes: []driver.DataChange{
		{Op: "update", Key: key("1"), Set: map[string]any{"title": "新"}, Old: map[string]any{"title": "红楼梦"}},
		{Op: "update", Key: key("1"), Set: map[string]any{"obj": map[string]any{"$json": map[string]any{"a": "y"}}}},
	}})
	if err != nil || len(pv.Statements) != 2 || !strings.Contains(pv.Statements[0], "_update/1") || !strings.Contains(pv.Statements[1], "PUT "+books+"/_doc/1") {
		t.Fatalf("预览不对：%+v %v", pv, err)
	}
	// 修改：标量（部分更新）、对象（整篇写入，不是递归合并）、删字段、新增（指定与自动 _id）、删除
	ap, err := c.ApplyData(ctx, driver.DataApply{Database: DB, Table: books, Changes: []driver.DataChange{
		{Op: "update", Key: key("1"), Set: map[string]any{"title": "红楼梦（新）"}, Old: map[string]any{"title": "红楼梦"}},
		{Op: "update", Key: key("1"), Set: map[string]any{"obj": map[string]any{"$json": map[string]any{"a": "y"}}, "tags": map[string]any{"$none": true}},
			Old: map[string]any{"obj": map[string]any{"$json": map[string]any{"a": "x", "b": 1}}}},
		{Op: "insert", Values: map[string]any{"_id": "10", "title": "新书", "n": map[string]any{"$json": 10}}},
		{Op: "insert", Values: map[string]any{"title": "自动编号", "n": map[string]any{"$json": 11}, "_score": "忽略"}},
		{Op: "delete", Key: key("2")},
		{Op: "update", Key: map[string]any{"_id": "4", "_index": books, "_routing": "r1"}, Set: map[string]any{"n": map[string]any{"$json": 40}},
			Old: map[string]any{"n": map[string]any{"$json": 4}}},
		{Op: "update", Key: key("3"), Set: map[string]any{"title": "改"}, Old: map[string]any{"big": map[string]any{"$json": 12345678901234567000.0}}},
	}})
	if err != nil || ap.FailedAt != -1 || ap.Applied != 7 || ap.Atomic || len(ap.InsertedKeys) != 2 || ap.InsertedKeys[0] != "10" {
		t.Fatalf("提交结果不对：%+v %v", ap, err)
	}
	d, _ := c.getDoc(ctx, docKey{id: "1", index: books})
	var src map[string]any
	_ = json.Unmarshal(d.Source, &src)
	if src["title"] != "红楼梦（新）" || src["tags"] != nil || fmt.Sprint(src["obj"]) != "map[a:y]" {
		t.Fatalf("修改没有生效：%v", src)
	}
	if d, _ := c.getDoc(ctx, docKey{id: "2", index: books}); d.Found {
		t.Fatal("删除没有生效")
	}
	if d, _ := c.getDoc(ctx, docKey{id: "4", index: books, routing: "r1"}); !strings.Contains(string(d.Source), `"n":40`) {
		t.Fatalf("带路由的文档修改没有生效：%s", d.Source)
	}
	// 乐观并发：旧值不符、文档已删除
	ap, _ = c.ApplyData(ctx, driver.DataApply{Table: books, Changes: []driver.DataChange{
		{Op: "update", Key: key("1"), Set: map[string]any{"title": "x"}, Old: map[string]any{"title": "红楼梦"}},
	}})
	if ap.FailedAt != 0 || !strings.Contains(ap.Error, "已被别人修改") {
		t.Fatalf("旧值不符应报冲突：%+v", ap)
	}
	ap, _ = c.ApplyData(ctx, driver.DataApply{Table: books, Changes: []driver.DataChange{
		{Op: "delete", Key: key("2")},
	}})
	if ap.FailedAt != 0 || !strings.Contains(ap.Error, "已被别人修改") {
		t.Fatalf("删已删除的文档应报冲突：%+v", ap)
	}
	ap, err = c.ApplyData(ctx, driver.DataApply{Table: books, Changes: []driver.DataChange{{Op: "update", Key: key("1"), Set: map[string]any{"_index": "x"}}}})
	if err != nil || ap.FailedAt != 0 || !strings.Contains(ap.Error, "不能修改") {
		t.Fatalf("不能修改元数据：%+v %v", ap, err)
	}
	// _bulk 中途失败：第 2 篇的 _id 已存在；第 3 篇写进去后要被撤销
	ap, err = c.ApplyData(ctx, driver.DataApply{Table: books, Changes: []driver.DataChange{
		{Op: "insert", Values: map[string]any{"_id": "20", "title": "a"}},
		{Op: "insert", Values: map[string]any{"_id": "1", "title": "重复"}},
		{Op: "insert", Values: map[string]any{"_id": "21", "title": "c"}},
	}})
	if err != nil || ap.FailedAt != 1 || ap.Applied != 1 || !strings.Contains(ap.Error, "version_conflict") {
		t.Fatalf("中途失败的报告不对：%+v %v", ap, err)
	}
	if d, _ := c.getDoc(ctx, docKey{id: "21", index: books}); d.Found {
		t.Fatal("失败那篇后面已写入的文档应被撤销")
	}
	if d, _ := c.getDoc(ctx, docKey{id: "20", index: books}); !d.Found {
		t.Fatal("失败那篇前面的文档应保留")
	}
	// 取完整值：整篇 _source 与单个字段
	v, _, err := c.ReadCell(ctx, driver.CellRequest{Table: books, Column: "_source", Key: key("1"), Limit: 16 << 20})
	if jv, ok := v.(driver.JSONValue); err != nil || !ok || !strings.Contains(string(jv.V.(json.RawMessage)), "红楼梦（新）") {
		t.Fatalf("取整篇 _source 不对：%#v %v", v, err)
	}
	if v, _, _ := c.ReadCell(ctx, driver.CellRequest{Table: books, Column: "title", Key: key("1"), Limit: 100}); v != "红楼梦（新）" {
		t.Fatalf("取字段不对：%v", v)
	}
	if v, _, _ := c.ReadCell(ctx, driver.CellRequest{Table: books, Column: "nope", Key: key("1"), Limit: 100}); !driver.IsNone(v) {
		t.Fatalf("没有的字段应为 $none：%v", v)
	}
	if _, _, err := c.ReadCell(ctx, driver.CellRequest{Table: books, Column: "title", Key: key("nope"), Limit: 100}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("没有的文档应 ErrNotFound：%v", err)
	}
}

// testDeepPaging 超过 1 万篇：从第一页起改用 PIT，导出式逐页读取不重不漏。
func testDeepPaging(t *testing.T, c *Conn, idx string) {
	ctx := context.Background()
	const total = 12345
	if err := c.callPath(ctx, http.MethodPut, []string{idx}, nil, map[string]any{"settings": map[string]any{"number_of_shards": 3, "number_of_replicas": 0}}, nil); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < total; i++ {
		fmt.Fprintf(&b, "{\"index\":{\"_id\":\"d%d\"}}\n{\"i\":%d,\"g\":%d}\n", i, i, i%7)
		if (i+1)%5000 == 0 || i == total-1 {
			resp, err := c.request(ctx, &esapi.Request{Method: http.MethodPost, Path: []string{idx, "_bulk"}, Body: []byte(b.String()), NDJSON: true})
			if err != nil || !resp.OK() || strings.Contains(string(resp.Body[:min(200, len(resp.Body))]), `"errors":true`) {
				t.Fatalf("写入失败：%v", err)
			}
			b.Reset()
		}
	}
	_ = c.callPath(ctx, http.MethodPost, []string{idx, "_refresh"}, nil, nil, nil)
	seen := map[string]bool{}
	q := driver.DataRequest{Table: idx, Limit: 5000, OrderBy: "g:asc"}
	pages := 0
	var cursors []string
	defer func() {
		// 读到最后一页之后往回翻：前面的游标仍然可用（PIT 没有被提前关闭）
		if len(cursors) > 0 {
			page, err := c.BrowseData(ctx, driver.DataRequest{Table: idx, Limit: 5000, OrderBy: "g:asc", Cursor: cursors[0]})
			if err != nil || len(page.Result.Rows) != 5000 {
				t.Fatalf("往回翻页不对：%v", err)
			}
		}
	}()
	for {
		page, err := c.BrowseData(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		r := page.Result
		for _, row := range r.Rows {
			id := row[0].(string)
			if seen[id] {
				t.Fatalf("重复的文档 %s", id)
			}
			seen[id] = true
		}
		pages++
		if !r.HasMore {
			break
		}
		if r.Cursor == "" {
			t.Fatal("超过 1 万篇时应给游标")
		}
		cursors = append(cursors, r.Cursor)
		q.Cursor = r.Cursor
	}
	if len(seen) != total || pages != 3 {
		t.Fatalf("应不重不漏读到 %d 篇（3 页），实际 %d 篇 %d 页", total, len(seen), pages)
	}
	// 直接用偏移跳到 1 万篇以后：报错并提示逐页翻
	if _, err := c.BrowseData(ctx, driver.DataRequest{Table: idx, Limit: 100, Offset: 10000}); err == nil {
		t.Fatal("偏移超过 1 万应报错")
	}
	// 过期的游标
	bad := browseCursor{P: "bm90LWEtcGl0", A: []json.RawMessage{json.RawMessage("1")}}.encode()
	if _, err := c.BrowseData(ctx, driver.DataRequest{Table: idx, Limit: 10, Cursor: bad}); err == nil {
		t.Fatal("无效的 PIT 游标应报错")
	}
}
