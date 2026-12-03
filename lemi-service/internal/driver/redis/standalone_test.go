package redis

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 单机：每个版本（Redis 6 / 7 / 8、Valkey 8）跑一遍对象树、控制台、键视图、动作、监控、ACL。测试数据放在逻辑库 3。

const testDB = 3

func seed(t *testing.T, cl *goredis.Client) {
	t.Helper()
	ctx := context.Background()
	if err := cl.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	p := cl.Pipeline()
	p.Set(ctx, "str", "hello", 0)
	p.Set(ctx, "user:1", "alice", time.Hour)
	p.Set(ctx, "user:2", "bob", 0)
	p.HSet(ctx, "user:1:profile", "name", "Alice", "age", "30", "city", "上海")
	p.RPush(ctx, "queue", "a", "b", "c", "d", "e")
	p.SAdd(ctx, "tags", "x", "y", "z")
	p.ZAdd(ctx, "rank", goredis.Z{Score: 1, Member: "one"}, goredis.Z{Score: 2.5, Member: "two"}, goredis.Z{Score: 3, Member: "three"})
	p.XAdd(ctx, &goredis.XAddArgs{Stream: "events", ID: "1-1", Values: []any{"type", "login", "uid", "1"}})
	p.XAdd(ctx, &goredis.XAddArgs{Stream: "events", ID: "2-1", Values: []any{"type", "logout"}})
	p.XGroupCreate(ctx, "events", "workers", "0")
	p.Set(ctx, "a:b:c", "deep", 0)
	p.Set(ctx, "\xff\x00bin", "\x00\x01\xfe", 0)
	p.Set(ctx, "big", strings.Repeat("中", 30000), 0) // 90000 字节，超过 64 KB
	if _, err := p.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cl.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: "workers", Consumer: "c1", Streams: []string{"events", ">"}, Count: 1}).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestStandalone(t *testing.T) {
	for _, tg := range standaloneTargets(t) {
		t.Run(tg.name, func(t *testing.T) { standaloneSuite(t, tg) })
	}
}

func standaloneSuite(t *testing.T, tg target) {
	ctx := context.Background()
	rc := raw(t, tg, testDB)
	seed(t, rc)
	c := openParams(t, standaloneParams(tg, map[string]any{"database": float64(testDB)}), false)

	t.Run("server", func(t *testing.T) {
		info, err := c.Server(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := "Redis"
		if strings.HasPrefix(tg.name, "valkey") {
			want = "Valkey"
		}
		if info.Product != want || info.Version == "" || info.Extra["mode"] != "standalone" {
			t.Fatalf("服务器信息不对：%+v", info)
		}
		// 口令错误
		bad := standaloneParams(tg, map[string]any{"password": "wrong-password"})
		_, err = (&Driver{}).Open(ctx, &driver.ConnConfig{Params: bad, Dialer: testDialer()})
		if err == nil || !strings.Contains(err.Error(), "认证失败") {
			t.Fatalf("口令错误应报认证失败：%v", err)
		}
	})

	t.Run("nav", func(t *testing.T) { testNav(t, c) })
	t.Run("session", func(t *testing.T) { testSession(t, c, tg) })
	t.Run("keyview", func(t *testing.T) { testKeyView(t, c, rc) })
	t.Run("apply", func(t *testing.T) { testApply(t, c, rc) })
	t.Run("actions", func(t *testing.T) { testActions(t, c, rc) })
	t.Run("structure", func(t *testing.T) { testStructure(t, c) })
	t.Run("monitor", func(t *testing.T) { testMonitor(t, c, rc) })
	t.Run("acl", func(t *testing.T) { testACL(t, c, tg) })
}

func testNav(t *testing.T, c *Conn) {
	ctx := context.Background()
	root, err := c.Navigate(ctx, driver.NavRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var db3 *driver.NavNode
	for i, n := range root.Nodes {
		if n.Name == "3" {
			db3 = &root.Nodes[i]
		}
	}
	if db3 == nil || db3.Kind != driver.NavDatabase || db3.Count < 10 || root.Nodes[0].Name != "0" {
		t.Fatalf("根层应有逻辑库 0 与 3：%+v", root.Nodes)
	}
	lv, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"3"}})
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Join(nodeNames(lv.Nodes), ",")
	if !strings.HasPrefix(names, "folder:a,folder:user,") || !strings.Contains(names, `key:"\xff\x00bin"`) || !strings.Contains(names, "key:queue") || lv.NextCursor != "" {
		t.Fatalf("库层不对：%s", names)
	}
	for _, n := range lv.Nodes {
		switch n.Name {
		case "user":
			if n.Count != 3 || n.Ref.Table != "user:*" || n.Path[1] != "user:" {
				t.Fatalf("文件夹不对：%+v", n)
			}
		case "queue":
			if n.Badge != "list" || n.Ref.Type != "list" || n.Open != driver.ActData || !strings.Contains(strings.Join(n.Actions, ","), "import") {
				t.Fatalf("键节点不对：%+v", n)
			}
		case "str":
			if strings.Contains(strings.Join(n.Actions, ","), "import") {
				t.Fatal("字符串键不能导入")
			}
		}
	}
	// 文件夹的下一层
	sub, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"3", "user:"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(nodeNames(sub.Nodes), ","); got != "folder:1,key:user:1,key:user:2" {
		t.Fatalf("文件夹下一层不对：%s", got)
	}
	// 过滤：不区分大小写的包含；glob
	f, _ := c.Navigate(ctx, driver.NavRequest{Path: []string{"3"}, Filter: "USER"})
	if got := strings.Join(nodeNames(f.Nodes), ","); got != "folder:user" {
		t.Fatalf("包含过滤不对：%s", got)
	}
	g, _ := c.Navigate(ctx, driver.NavRequest{Path: []string{"3", "user:"}, Filter: "user:?"})
	if got := strings.Join(nodeNames(g.Nodes), ","); got != "key:user:1,key:user:2" {
		t.Fatalf("glob 过滤不对：%s", got)
	}
	// 分页
	p1, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"3"}, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	seen := len(p1.Nodes)
	cur := p1.NextCursor
	for i := 0; cur != "" && i < 100; i++ {
		p, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"3"}, Limit: 2, Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		seen += len(p.Nodes)
		cur = p.NextCursor
	}
	if p1.NextCursor == "" || seen < len(lv.Nodes) {
		t.Fatalf("分页不对：第一页 %d 个、游标 %q，共 %d", len(p1.Nodes), p1.NextCursor, seen)
	}
	if _, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"x"}}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的库应 404：%v", err)
	}
}

func testSession(t *testing.T, c *Conn, tg target) {
	ctx := context.Background()
	qs, err := c.OpenSession(ctx, "s1", driver.SessionOptions{Database: "3", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer qs.Close()
	if qs.Database(ctx) != "3" {
		t.Fatalf("会话应在库 3：%s", qs.Database(ctx))
	}
	if r := exec(t, qs, "GET str"); r.Kind != driver.KindText || r.Text != "hello" {
		t.Fatalf("GET：%+v", r)
	}
	if r := exec(t, qs, "INCR counter"); r.Text != "(integer) 1" {
		t.Fatalf("INCR：%+v", r)
	}
	if r := exec(t, qs, "GET nope"); r.Text != "(nil)" {
		t.Fatalf("不存在的键：%+v", r)
	}
	if r := exec(t, qs, `GET "\xff\x00bin"`); r.Kind != driver.KindRows || r.Rows[0][0].(driver.BinValue).Len != 3 {
		t.Fatalf("二进制值应为 $bin：%+v", r)
	}
	r := exec(t, qs, "HGETALL user:1:profile")
	if r.Kind != driver.KindRows || len(r.Rows) != 3 || r.Columns[0].Name != "field" {
		t.Fatalf("HGETALL：%+v", r)
	}
	r = exec(t, qs, "ZRANGE rank 0 -1 WITHSCORES")
	if r.Kind != driver.KindRows || r.Columns[1].Name != "score" || r.Rows[1][0] != "two" || r.Rows[1][1] != "2.5" {
		t.Fatalf("ZRANGE WITHSCORES：%+v", r)
	}
	r = exec(t, qs, "XRANGE events - +")
	if r.Kind != driver.KindRows || len(r.Rows) != 2 || r.Rows[0][0] != "1-1" {
		t.Fatalf("XRANGE：%+v", r)
	}
	if b, _ := json.Marshal(r.Rows[0][1]); string(b) != `{"$json":{"type":"login","uid":"1"}}` {
		t.Fatalf("消息字段应保持顺序：%s", b)
	}
	// 大数组：首批 + 续取
	exec(t, qs, "DEL nums")
	for i := 0; i < 3; i++ {
		exec(t, qs, "RPUSH nums 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31 32 33 34 35 36 37 38 39 40 41 42 43 44 45 46 47 48 49 50")
	}
	res, err := qs.Exec(ctx, "LRANGE nums 0 -1", nil, 100)
	if err != nil || len(res.Rows) != 100 || !res.HasMore {
		t.Fatalf("首批应 100 行：%v %d", err, len(res.Rows))
	}
	rows, more, err := qs.Fetch(ctx, 100)
	if err != nil || len(rows) != 50 || more {
		t.Fatalf("续取应 50 行：%v %d %v", err, len(rows), more)
	}
	// SCAN：一页一次调用，续取接着扫
	sc, err := qs.Exec(ctx, "SCAN 0 COUNT 3", nil, 100)
	if err != nil || sc.Kind != driver.KindRows || sc.Columns[0].Name != "key" {
		t.Fatalf("SCAN：%v %+v", err, sc)
	}
	total := len(sc.Rows)
	for more := sc.HasMore; more; {
		var rows [][]any
		rows, more, err = qs.Fetch(ctx, 5)
		if err != nil {
			t.Fatal(err)
		}
		total += len(rows)
	}
	if n, _ := raw(t, tg, testDB).DBSize(ctx).Result(); int64(total) < n {
		t.Fatalf("SCAN 续取应取完全部键：%d / %d", total, n)
	}
	// INFO 为文本；CONFIG GET 为两列
	if r := exec(t, qs, "INFO server"); r.Kind != driver.KindText || !strings.Contains(r.Text, "redis_version") {
		t.Fatalf("INFO：%+v", r)
	}
	if r := exec(t, qs, "CONFIG GET maxmemory*"); r.Kind != driver.KindRows || r.Columns[0].Name != "field" {
		t.Fatalf("CONFIG GET：%+v", r)
	}
	// 事务：BEGIN / COMMIT 映射；WATCH 冲突
	exec(t, qs, "BEGIN")
	if !qs.InTx() {
		t.Fatal("应在事务里")
	}
	if r := exec(t, qs, "INCR counter"); r.Text != "QUEUED" {
		t.Fatalf("事务里的命令应排队：%+v", r)
	}
	if err := execErr(t, qs, "SELECT 1"); !strings.Contains(err.Error(), "事务") {
		t.Fatalf("事务里不能切库：%v", err)
	}
	r = exec(t, qs, "COMMIT")
	if r.Kind != driver.KindDoc || qs.InTx() {
		t.Fatalf("EXEC：%+v", r)
	}
	exec(t, qs, "WATCH counter")
	if err := raw(t, tg, testDB).Incr(ctx, "counter").Err(); err != nil {
		t.Fatal(err)
	}
	exec(t, qs, "MULTI")
	exec(t, qs, "INCR counter")
	if r := exec(t, qs, "EXEC"); !strings.Contains(r.Text, "WATCH") {
		t.Fatalf("WATCH 的键被改过，事务不应执行：%+v", r)
	}
	// 事务中断线：下一条命令报错，不在新连接上执行
	exec(t, qs, "MULTI")
	killConsole(t, tg)
	if err := execErr(t, qs, "INCR counter"); !strings.Contains(err.Error(), "事务") {
		t.Fatalf("断线后应报事务被放弃：%v", err)
	}
	if qs.InTx() {
		t.Fatal("断线后不应再在事务里")
	}
	if r := exec(t, qs, "GET str"); r.Text != "hello" {
		t.Fatalf("断线后应能继续使用：%+v", r)
	}
	// 切换逻辑库
	exec(t, qs, "SELECT 0")
	if qs.Database(ctx) != "0" {
		t.Fatal("SELECT 后应在库 0")
	}
	if r := exec(t, qs, "GET str"); r.Text != "(nil)" {
		t.Fatalf("库 0 里不应有 str：%+v", r)
	}
	if err := qs.Use(ctx, "3"); err != nil || exec(t, qs, "GET str").Text != "hello" {
		t.Fatalf("Use 不对：%v", err)
	}
	if err := execErr(t, qs, "SELECT 100000"); err == nil {
		t.Fatal("超出范围的库应报错")
	}
	if qs.Database(ctx) != "3" {
		t.Fatal("切库失败应保持原来的库")
	}
	// 禁止的命令
	if err := execErr(t, qs, "KEYS *"); !strings.Contains(err.Error(), "SCAN") {
		t.Fatalf("KEYS 应提示 SCAN：%v", err)
	}
	execErr(t, qs, "EVAL \"return 1\" 0")
	execErr(t, qs, "SUBSCRIBE ch")
	// 取消阻塞命令
	done := make(chan error, 1)
	go func() {
		_, err := qs.Exec(ctx, "BLPOP never-filled 0", nil, 10)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if !qs.Running() {
		t.Fatal("应在执行中")
	}
	qs.Cancel(ctx)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("取消后应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消没有生效")
	}
	if r := exec(t, qs, "GET str"); r.Text != "hello" {
		t.Fatalf("取消后应能继续使用：%+v", r)
	}
	// 只读会话
	ro, err := c.OpenSession(ctx, "s2", driver.SessionOptions{Database: "3", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec(ctx, "SET str x", nil, 10); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("只读会话不能写：%v", err)
	}
	if r := exec(t, ro, "GET str"); r.Text != "hello" {
		t.Fatalf("只读会话能读：%+v", r)
	}
	exec(t, ro, "MULTI")
	if _, err := ro.Exec(ctx, "DEL str", nil, 10); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("只读会话的事务里也不能写：%v", err)
	}
	exec(t, ro, "DISCARD")
}

// killConsole 断开控制台的连接（模拟网络中断）。
func killConsole(t *testing.T, tg target) {
	t.Helper()
	ctx := context.Background()
	cl := raw(t, tg, 0)
	list, err := cl.ClientList(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(list, "\n") {
		f := parseClientLine(line)
		if f["name"] == "lemi-console" {
			if err := cl.ClientKillByFilter(ctx, "ID", f["id"]).Err(); err == nil {
				n++
			}
		}
	}
	if n == 0 {
		t.Fatal("没有找到控制台的连接")
	}
	time.Sleep(100 * time.Millisecond)
}

func testKeyView(t *testing.T, c *Conn, rc *goredis.Client) {
	ctx := context.Background()
	browse := func(table string, q driver.DataRequest) *driver.DataPage {
		t.Helper()
		q.Database, q.Table = "3", table
		if q.Limit == 0 {
			q.Limit = 100
		}
		p, err := c.BrowseData(ctx, q)
		if err != nil {
			t.Fatalf("%s：%v", table, err)
		}
		return p
	}
	p := browse("str", driver.DataRequest{})
	if p.KeyInfo.Type != "string" || p.KeyInfo.Length != 5 || p.Result.Rows[0][0] != "hello" || !p.Result.Editable.OK {
		t.Fatalf("string：%+v %+v", p.KeyInfo, p.Result)
	}
	p = browse("user:1", driver.DataRequest{})
	if p.KeyInfo.TTL <= 0 || p.KeyInfo.TTL > 3600 {
		t.Fatalf("TTL 不对：%+v", p.KeyInfo)
	}
	// 大值：只取前 64 KB，值面板取完整值
	p = browse("big", driver.DataRequest{})
	tv, ok := p.Result.Rows[0][0].(driver.TruncValue)
	if !ok || tv.Len != 90000 || len(tv.Text) > driver.MaxCellBytes {
		t.Fatalf("大值应截断：%#v", p.Result.Rows[0][0])
	}
	full, _, err := c.ReadCell(ctx, driver.CellRequest{Database: "3", Table: "big", Column: "value", Limit: 16 << 20})
	if err != nil || full.(string) != strings.Repeat("中", 30000) {
		t.Fatalf("完整值不对：%v", err)
	}
	// 二进制键与值
	p = browse(rsyntax.EncodeKey([]byte("\xff\x00bin")), driver.DataRequest{})
	if bv, ok := p.Result.Rows[0][0].(driver.BinValue); !ok || bv.Len != 3 {
		t.Fatalf("二进制值应为 $bin：%#v", p.Result.Rows[0][0])
	}
	// hash：HSCAN、过滤
	p = browse("user:1:profile", driver.DataRequest{})
	if len(p.Result.Rows) != 3 || p.Result.Columns[0].Name != "field" || p.Result.Editable.Key[0] != "field" || p.KeyInfo.Encoding == "" {
		t.Fatalf("hash：%+v %+v", p.Result, p.KeyInfo)
	}
	p = browse("user:1:profile", driver.DataRequest{Where: "NA"})
	if len(p.Result.Rows) != 1 || p.Result.Rows[0][0] != "name" {
		t.Fatalf("hash 过滤：%+v", p.Result.Rows)
	}
	// list：按 offset 分页
	p = browse("queue", driver.DataRequest{Limit: 2, Offset: 2})
	if len(p.Result.Rows) != 2 || p.Result.Rows[0][0] != "2" || p.Result.Rows[0][1] != "c" || !p.Result.HasMore {
		t.Fatalf("list 分页：%+v", p.Result)
	}
	if _, err := c.BrowseData(ctx, driver.DataRequest{Database: "3", Table: "queue", Where: "a"}); err == nil {
		t.Fatal("列表不支持过滤")
	}
	// set
	p = browse("tags", driver.DataRequest{})
	if len(p.Result.Rows) != 3 || p.KeyInfo.Length != 3 {
		t.Fatalf("set：%+v", p.Result)
	}
	// zset：按分数正倒序
	p = browse("rank", driver.DataRequest{OrderBy: "score:desc", Limit: 2})
	if p.Result.Rows[0][0] != "three" || p.Result.Rows[0][1] != "3" || !p.Result.HasMore {
		t.Fatalf("zset 倒序：%+v", p.Result)
	}
	p = browse("rank", driver.DataRequest{Where: "t*"})
	if len(p.Result.Rows) != 2 {
		t.Fatalf("zset 过滤：%+v", p.Result.Rows)
	}
	// stream：cursor 分页与消费组
	p = browse("events", driver.DataRequest{Limit: 1})
	if len(p.Result.Rows) != 1 || p.Result.Cursor != "2-1" || !p.Result.HasMore {
		t.Fatalf("stream 第一页：%+v", p.Result)
	}
	p2 := browse("events", driver.DataRequest{Limit: 1, Cursor: p.Result.Cursor})
	if len(p2.Result.Rows) != 1 || p2.Result.Rows[0][0] != "2-1" || p2.Result.HasMore {
		t.Fatalf("stream 第二页：%+v", p2.Result)
	}
	groups, _ := p.KeyInfo.Extra["groups"].([]any)
	if len(groups) != 1 || groups[0].(map[string]any)["name"] != "workers" {
		t.Fatalf("消费组：%+v", p.KeyInfo.Extra)
	}
	cons := groups[0].(map[string]any)["consumer_list"].([]any)
	if len(cons) != 1 || cons[0].(map[string]any)["name"] != "c1" {
		t.Fatalf("消费者：%+v", cons)
	}
	cell, _, err := c.ReadCell(ctx, driver.CellRequest{Database: "3", Table: "events", Column: "fields", Key: map[string]any{"id": "1-1"}})
	if b, _ := json.Marshal(cell); err != nil || string(b) != `{"$json":{"type":"login","uid":"1"}}` {
		t.Fatalf("消息完整值：%s %v", b, err)
	}
	// 计数
	if n, err := c.CountData(ctx, driver.DataRequest{Database: "3", Table: "user:1:profile", Where: "a*"}); err != nil || n != 1 {
		t.Fatalf("计数：%d %v", n, err)
	}
	if _, err := c.BrowseData(ctx, driver.DataRequest{Database: "3", Table: "nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的键应 404：%v", err)
	}
}

func applyOK(t *testing.T, c *Conn, table string, changes ...driver.DataChange) *driver.DataApplyResult {
	t.Helper()
	res, err := c.ApplyData(context.Background(), driver.DataApply{Database: "3", Table: table, Changes: changes})
	if err != nil {
		t.Fatalf("%s：%v", table, err)
	}
	if res.FailedAt >= 0 {
		t.Fatalf("%s 第 %d 处失败：%s", table, res.FailedAt, res.Error)
	}
	return res
}

func applyFail(t *testing.T, c *Conn, table string, changes ...driver.DataChange) *driver.DataApplyResult {
	t.Helper()
	res, err := c.ApplyData(context.Background(), driver.DataApply{Database: "3", Table: table, Changes: changes})
	if err != nil {
		return &driver.DataApplyResult{FailedAt: 0, Error: err.Error()}
	}
	if res.FailedAt < 0 {
		t.Fatalf("%s 应该失败：%+v", table, res)
	}
	return res
}

func testApply(t *testing.T, c *Conn, rc *goredis.Client) {
	ctx := context.Background()
	// 预览只给命令文本
	pv, err := c.ApplyData(ctx, driver.DataApply{Database: "3", Table: "str", DryRun: true, Changes: []driver.DataChange{
		{Op: "update", Set: map[string]any{"value": "hi there"}, Old: map[string]any{"value": "hello"}}}})
	if err != nil || len(pv.Statements) != 1 || pv.Statements[0] != `SET str "hi there" KEEPTTL` && pv.Statements[0] != `SET str "hi there"` {
		t.Fatalf("预览：%v %+v", err, pv)
	}
	if v, _ := rc.Get(ctx, "str").Result(); v != "hello" {
		t.Fatal("预览不应写")
	}
	// string：乐观并发
	applyOK(t, c, "user:1", driver.DataChange{Op: "update", Set: map[string]any{"value": "alice2"}, Old: map[string]any{"value": "alice"}})
	if v, _ := rc.Get(ctx, "user:1").Result(); v != "alice2" {
		t.Fatal("string 修改没有生效")
	}
	if ttl, _ := rc.TTL(ctx, "user:1").Result(); ttl <= 0 {
		t.Fatal("修改字符串应保留 TTL")
	}
	r := applyFail(t, c, "user:1", driver.DataChange{Op: "update", Set: map[string]any{"value": "x"}, Old: map[string]any{"value": "alice"}})
	if !strings.Contains(r.Error, "修改") {
		t.Fatalf("旧值不符应报冲突：%+v", r)
	}
	// 二进制值写回
	applyOK(t, c, "str", driver.DataChange{Op: "set", Args: map[string]any{"value": map[string]any{"$bin": base64.StdEncoding.EncodeToString([]byte{0, 1, 2})}}})
	if v, _ := rc.Get(ctx, "str").Result(); v != "\x00\x01\x02" {
		t.Fatalf("二进制写回不对：%q", v)
	}
	// hash：增、改值、改字段名、删；字段已存在报错
	applyOK(t, c, "user:1:profile",
		driver.DataChange{Op: "insert", Values: map[string]any{"field": "email", "value": "a@x"}},
		driver.DataChange{Op: "update", Key: map[string]any{"field": "age"}, Set: map[string]any{"value": "31"}, Old: map[string]any{"value": "30"}},
		driver.DataChange{Op: "update", Key: map[string]any{"field": "city"}, Set: map[string]any{"field": "town"}},
		driver.DataChange{Op: "delete", Key: map[string]any{"field": "name"}})
	m, _ := rc.HGetAll(ctx, "user:1:profile").Result()
	if m["email"] != "a@x" || m["age"] != "31" || m["town"] != "上海" || m["city"] != "" || m["name"] != "" {
		t.Fatalf("hash 修改不对：%v", m)
	}
	applyFail(t, c, "user:1:profile", driver.DataChange{Op: "insert", Values: map[string]any{"field": "email", "value": "b"}})
	// 整体原子：第二处冲突时第一处也不生效
	applyFail(t, c, "user:1:profile",
		driver.DataChange{Op: "hset", Args: map[string]any{"field": "new", "value": "1"}},
		driver.DataChange{Op: "update", Key: map[string]any{"field": "age"}, Set: map[string]any{"value": "99"}, Old: map[string]any{"value": "1"}})
	if ok, _ := rc.HExists(ctx, "user:1:profile", "new").Result(); ok {
		t.Fatal("冲突时整体不应生效")
	}
	// list：改、占位删除（两处）、追加、首尾插入
	applyOK(t, c, "queue",
		driver.DataChange{Op: "update", Key: map[string]any{"index": "0"}, Set: map[string]any{"value": "A"}, Old: map[string]any{"value": "a"}},
		driver.DataChange{Op: "insert", Values: map[string]any{"value": "f"}},
		driver.DataChange{Op: "delete", Key: map[string]any{"index": "1"}, Old: map[string]any{"value": "b"}},
		driver.DataChange{Op: "delete", Key: map[string]any{"index": "3"}, Old: map[string]any{"value": "d"}})
	if l, _ := rc.LRange(ctx, "queue", 0, -1).Result(); strings.Join(l, ",") != "A,c,e,f" {
		t.Fatalf("list 修改不对：%v", l)
	}
	applyOK(t, c, "queue", driver.DataChange{Op: "lpush", Args: map[string]any{"value": "head"}}, driver.DataChange{Op: "rpush", Args: map[string]any{"values": []any{"t1", "t2"}}})
	if l, _ := rc.LRange(ctx, "queue", 0, -1).Result(); strings.Join(l, ",") != "head,A,c,e,f,t1,t2" {
		t.Fatalf("首尾插入不对：%v", l)
	}
	applyOK(t, c, "queue", driver.DataChange{Op: "lrem", Args: map[string]any{"index": "1"}, Old: map[string]any{"value": "A"}})
	if l, _ := rc.LRange(ctx, "queue", 0, -1).Result(); strings.Join(l, ",") != "head,c,e,f,t1,t2" {
		t.Fatalf("lrem 不对：%v", l)
	}
	applyFail(t, c, "queue", driver.DataChange{Op: "delete", Key: map[string]any{"index": "0"}, Old: map[string]any{"value": "wrong"}})
	// set
	applyOK(t, c, "tags", driver.DataChange{Op: "update", Key: map[string]any{"member": "x"}, Set: map[string]any{"member": "xx"}},
		driver.DataChange{Op: "delete", Key: map[string]any{"member": "y"}}, driver.DataChange{Op: "insert", Values: map[string]any{"member": "w"}})
	if s, _ := rc.SMembers(ctx, "tags").Result(); len(s) != 3 || !contains(s, "xx") || !contains(s, "w") || contains(s, "y") {
		t.Fatalf("set 修改不对：%v", s)
	}
	// zset：改分数（乐观并发）、改成员、增删
	applyOK(t, c, "rank", driver.DataChange{Op: "update", Key: map[string]any{"member": "one"}, Set: map[string]any{"score": "10"}, Old: map[string]any{"score": "1"}},
		driver.DataChange{Op: "update", Key: map[string]any{"member": "two"}, Set: map[string]any{"member": "TWO"}},
		driver.DataChange{Op: "insert", Values: map[string]any{"member": "four", "score": "-inf"}},
		driver.DataChange{Op: "delete", Key: map[string]any{"member": "three"}})
	zs, _ := rc.ZRangeWithScores(ctx, "rank", 0, -1).Result()
	if len(zs) != 3 || zs[0].Member != "four" || zs[1].Member != "TWO" || zs[1].Score != 2.5 || zs[2].Score != 10 {
		t.Fatalf("zset 修改不对：%+v", zs)
	}
	// stream：新增（返回 ID）、删除；修改不支持
	res := applyOK(t, c, "events", driver.DataChange{Op: "xadd", Args: map[string]any{"fields": map[string]any{"k": "v"}}},
		driver.DataChange{Op: "insert", Values: map[string]any{"id": "99999999999999-1", "fields": map[string]any{"$json": map[string]any{"a": "b"}}}})
	if len(res.InsertedKeys) != 2 || res.InsertedKeys[1] != "99999999999999-1" {
		t.Fatalf("新增消息的 ID：%+v", res.InsertedKeys)
	}
	applyOK(t, c, "events", driver.DataChange{Op: "delete", Key: map[string]any{"id": "99999999999999-1"}})
	applyFail(t, c, "events", driver.DataChange{Op: "update", Key: map[string]any{"id": "1-1"}, Set: map[string]any{"fields": "{}"}})
	applyOK(t, c, "events", driver.DataChange{Op: "xgroup_create", Args: map[string]any{"group": "g2", "id": "0"}})
	if gs, _ := rc.XInfoGroups(ctx, "events").Result(); len(gs) != 2 {
		t.Fatalf("新建消费组不对：%+v", gs)
	}
	applyOK(t, c, "events", driver.DataChange{Op: "xgroup_destroy", Args: map[string]any{"group": "g2"}})
	// 新键：键不存在时由第一处修改创建
	applyOK(t, c, "newhash", driver.DataChange{Op: "hset", Args: map[string]any{"field": "f", "value": "v"}})
	if typ, _ := rc.Type(ctx, "newhash").Result(); typ != "hash" {
		t.Fatal("hset 应创建 hash")
	}
	applyFail(t, c, "missing", driver.DataChange{Op: "hdel", Args: map[string]any{"field": "f"}})
	// 类型不符
	applyFail(t, c, "newhash", driver.DataChange{Op: "rpush", Args: map[string]any{"value": "x"}})
	// TTL 与改名
	applyOK(t, c, "newhash", driver.DataChange{Op: "expire", Args: map[string]any{"ttl": float64(100)}})
	if ttl, _ := rc.TTL(ctx, "newhash").Result(); ttl <= 0 {
		t.Fatal("expire 没有生效")
	}
	applyOK(t, c, "newhash", driver.DataChange{Op: "expire", Args: map[string]any{"ttl": float64(-1)}})
	if ttl, _ := rc.TTL(ctx, "newhash").Result(); ttl != -1 {
		t.Fatal("persist 没有生效")
	}
	applyOK(t, c, "newhash", driver.DataChange{Op: "rename", Args: map[string]any{"new_name": "renamed"}})
	if n, _ := rc.Exists(ctx, "renamed").Result(); n != 1 {
		t.Fatal("改名没有生效")
	}
	applyFail(t, c, "renamed", driver.DataChange{Op: "rename", Args: map[string]any{"new_name": "str"}})
	// 只读池拒绝写
	c.readOnly = true
	_, err = c.ApplyData(ctx, driver.DataApply{Database: "3", Table: "str", Changes: []driver.DataChange{{Op: "set", Args: map[string]any{"value": "x"}}}})
	c.readOnly = false
	if !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("只读池不能写：%v", err)
	}
	// NULL 不能写
	applyFail(t, c, "str", driver.DataChange{Op: "update", Set: map[string]any{"value": nil}})
	// ReJSON（服务器有 JSON 模块时）
	if err := rc.Do(ctx, "JSON.SET", "doc", "$", `{"a":1,"b":[1,2]}`).Err(); err == nil {
		p, err := c.BrowseData(ctx, driver.DataRequest{Database: "3", Table: "doc", Limit: 10})
		if err != nil || p.KeyInfo.Type != "ReJSON-RL" {
			t.Fatalf("JSON 键：%v %+v", err, p)
		}
		applyOK(t, c, "doc", driver.DataChange{Op: "update", Set: map[string]any{"json": map[string]any{"$json": map[string]any{"a": 2}}},
			Old: map[string]any{"json": map[string]any{"$json": map[string]any{"b": []any{1, 2}, "a": 1}}}})
		if v, _ := rc.Do(ctx, "JSON.GET", "doc").Text(); v != `{"a":2}` {
			t.Fatalf("JSON 修改不对：%s", v)
		}
		applyFail(t, c, "doc", driver.DataChange{Op: "update", Set: map[string]any{"json": `{"a":3}`}, Old: map[string]any{"json": `{"a":1}`}})
		applyOK(t, c, "doc", driver.DataChange{Op: "json_set", Args: map[string]any{"path": "$.c", "value": map[string]any{"$json": "x"}}})
		if v, _ := rc.Do(ctx, "JSON.GET", "doc", "$.c").Text(); v != `["x"]` {
			t.Fatalf("json_set 不对：%s", v)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func runPlan(t *testing.T, p *driver.Plan) {
	t.Helper()
	for i, st := range p.Steps {
		if err := st.Run(context.Background()); err != nil {
			t.Fatalf("第 %d 步 %s：%v", i+1, st.Text, err)
		}
	}
}

func testActions(t *testing.T, c *Conn, rc *goredis.Client) {
	ctx := context.Background()
	plan := func(action, table string, params map[string]any) *driver.Plan {
		t.Helper()
		p, err := c.PlanAction(ctx, driver.ActionRequest{Action: action, Database: "3", Table: table, Params: params})
		if err != nil {
			t.Fatalf("%s：%v", action, err)
		}
		return p
	}
	// 新建各种类型的键
	for _, tc := range []struct{ name, typ, value, check string }{
		{"nk:str", "string", "v1", "string"},
		{"nk:hash", "hash", `{"f1": "v1", "f2": 2}`, "hash"},
		{"nk:hash2", "hash", "f1 v1\nf2 v 2", "hash"},
		{"nk:list", "list", `["a", "b"]`, "list"},
		{"nk:set", "set", "a\nb\nc", "set"},
		{"nk:zset", "zset", `{"m1": 1, "m2": 2.5}`, "zset"},
		{"nk:zset2", "zset", "1 m1\n2 m2", "zset"},
		{"nk:stream", "stream", `{"k": "v"}`, "stream"},
	} {
		p := plan(driver.ActNewKey, "", map[string]any{"name": tc.name, "type": tc.typ, "value": tc.value, "ttl": float64(60)})
		if len(p.Steps) != 2 || !strings.HasPrefix(p.Steps[1].Text, "EXPIRE") {
			t.Fatalf("新建 %s 的计划不对：%+v", tc.name, p.Texts())
		}
		runPlan(t, p)
		if typ, _ := rc.Type(ctx, tc.name).Result(); typ != tc.check {
			t.Fatalf("%s 的类型是 %s", tc.name, typ)
		}
		if ttl, _ := rc.TTL(ctx, tc.name).Result(); ttl <= 0 {
			t.Fatalf("%s 没有 TTL", tc.name)
		}
	}
	if v, _ := rc.HGet(ctx, "nk:hash2", "f2").Result(); v != "v 2" {
		t.Fatalf("按行写的 hash 不对：%q", v)
	}
	if _, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActNewKey, Database: "3", Params: map[string]any{"name": "nk:str", "type": "string", "value": "x"}}); err == nil {
		t.Fatal("已存在的键不能新建")
	}
	if _, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActNewKey, Database: "3", Params: map[string]any{"name": "nk:empty", "type": "hash", "value": "{}"}}); err == nil {
		t.Fatal("空 hash 不能新建")
	}
	// TTL、改名、删除
	runPlan(t, plan(driver.ActTTL, "nk:str", map[string]any{"ttl": float64(-1)}))
	if ttl, _ := rc.TTL(ctx, "nk:str").Result(); ttl != -1 {
		t.Fatal("永不过期没有生效")
	}
	runPlan(t, plan(driver.ActRename, "nk:str", map[string]any{"new_name": "nk:str2"}))
	if n, _ := rc.Exists(ctx, "nk:str2").Result(); n != 1 {
		t.Fatal("改名没有生效")
	}
	p := plan(driver.ActDrop, "nk:str2", nil)
	if *p.Count != 1 || p.Steps[0].Text != "UNLINK nk:str2" {
		t.Fatalf("删除计划不对：%+v", p.Texts())
	}
	runPlan(t, p)
	// 按模式删除：先预览数量与示例
	p = plan(driver.ActDeleteKeys, "nk:*", map[string]any{"pattern": ""})
	if p.Count == nil || *p.Count != 7 || len(p.Steps) != 1 || !strings.Contains(strings.Join(p.Warnings, " "), "nk:") {
		t.Fatalf("按模式删除的预览：%+v %v", p.Texts(), p.Warnings)
	}
	runPlan(t, p)
	if n, _ := rc.Exists(ctx, "nk:hash", "nk:list", "nk:stream").Result(); n != 0 {
		t.Fatal("按模式删除没有删干净")
	}
	if _, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActDeleteKeys, Database: "3"}); err == nil {
		t.Fatal("库节点按模式删除必须填模式")
	}
	// 清空库（用另一个库，不影响后面的测试）
	rc4 := goredis.NewClient(&goredis.Options{Addr: rc.Options().Addr, Password: rc.Options().Password, DB: 4})
	defer rc4.Close()
	rc4.Set(ctx, "x", "1", 0)
	fp, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActFlush, Database: "4"})
	if err != nil || *fp.Count != 1 || !strings.HasPrefix(fp.Steps[0].Text, "FLUSHDB") {
		t.Fatalf("清空库的计划：%v %+v", err, fp)
	}
	runPlan(t, fp)
	if n, _ := rc4.DBSize(ctx).Result(); n != 0 {
		t.Fatal("清空库没有生效")
	}
	// 只读池执行动作被拒绝
	rp, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActTTL, Database: "3", Table: "str", Params: map[string]any{"ttl": float64(5)}})
	c.readOnly = true
	runErr := rp.Steps[0].Run(ctx)
	c.readOnly = false
	if err != nil || !errors.Is(runErr, driver.ErrReadOnly) {
		t.Fatalf("只读池不能执行动作：%v %v", err, runErr)
	}
}

func testStructure(t *testing.T, c *Conn) {
	ctx := context.Background()
	ci, err := c.Collection(ctx, "", "3", "user:1:profile")
	if err != nil || ci.Kind != "key" || len(ci.Fields) < 2 || ci.Extra["type"] != "hash" || ci.Stats.Count < 2 {
		t.Fatalf("结构：%v %+v", err, ci)
	}
	comp, err := c.Completion(ctx, "", "3")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := comp["user:"]; !ok {
		t.Fatalf("补全应有键前缀：%v", comp)
	}
	if fields := comp["user:1:profile"]; len(fields) < 2 {
		t.Fatalf("补全应有 hash 字段：%v", comp)
	}
}

func testMonitor(t *testing.T, c *Conn, rc *goredis.Client) {
	ctx := context.Background()
	secs, err := c.MonitorSections(ctx)
	if err != nil || len(secs) < 6 {
		t.Fatal(err)
	}
	st, err := c.MonitorData(ctx, "status", nil)
	if err != nil || st.Values["connected_clients"] == "" || st.Values["used_memory"] == "" || st.Values["keys"] == "" {
		t.Fatalf("状态：%v %+v", err, st)
	}
	pr, err := c.MonitorData(ctx, "processes", nil)
	if err != nil || len(pr.Rows) == 0 {
		t.Fatalf("客户端：%v", err)
	}
	// 断开一个客户端
	victim := goredis.NewClient(&goredis.Options{Addr: rc.Options().Addr, Password: rc.Options().Password, ClientName: "lemi-victim"})
	defer victim.Close()
	victim.Ping(ctx)
	pr, _ = c.MonitorData(ctx, "processes", nil)
	id := ""
	for _, r := range pr.Rows {
		if r["name"] == "lemi-victim" {
			id = r["id"].(string)
		}
	}
	if id == "" {
		t.Fatal("客户端列表里没有测试连接")
	}
	if err := c.MonitorAction(ctx, "processes", "kill", id); err != nil {
		t.Fatal(err)
	}
	if ks, err := c.MonitorData(ctx, "keyspace", nil); err != nil || len(ks.Rows) == 0 {
		t.Fatalf("keyspace：%v", err)
	}
	// 慢日志：把阈值调成 0 记下所有命令
	old, _ := rc.ConfigGet(ctx, "slowlog-log-slower-than").Result()
	rc.ConfigSet(ctx, "slowlog-log-slower-than", "0")
	rc.Get(ctx, "str")
	sl, err := c.MonitorData(ctx, "slow", nil)
	rc.ConfigSet(ctx, "slowlog-log-slower-than", old["slowlog-log-slower-than"])
	if err != nil || len(sl.Rows) == 0 {
		t.Fatalf("慢日志：%v", err)
	}
	if err := c.MonitorAction(ctx, "slow", "reset", "*"); err != nil {
		t.Fatal(err)
	}
	if cs, err := c.MonitorData(ctx, "commandstats", nil); err != nil || len(cs.Rows) == 0 {
		t.Fatalf("命令统计：%v", err)
	}
	if in, err := c.MonitorData(ctx, "info", nil); err != nil || in.Values["server.redis_version"] == "" {
		t.Fatalf("INFO：%v", err)
	}
	vars, err := c.MonitorData(ctx, "variables", nil)
	if err != nil || vars.Values["requirepass"] != "******" {
		t.Fatalf("配置应打码口令：%v %q", err, vars.Values["requirepass"])
	}
	// 大键分析
	b, err := c.MonitorData(ctx, "bigkeys", map[string]string{"op": "start", "db": "3", "limit": "3"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100 && b.Values["state"] == "running"; i++ {
		time.Sleep(50 * time.Millisecond)
		b, _ = c.MonitorData(ctx, "bigkeys", nil)
	}
	if b.Values["state"] != "done" || len(b.Rows) != 3 || b.Rows[0]["key"] != "big" || !strings.Contains(b.Values["by_type"], "string") {
		t.Fatalf("大键分析：%+v %+v", b.Values, b.Rows)
	}
}

func testACL(t *testing.T, c *Conn, tg target) {
	ctx := context.Background()
	info, err := c.AccountsInfo(ctx)
	if err != nil || len(info.Ops) < 5 {
		t.Fatal(err)
	}
	pw := "Ro-" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	exec := func(op string, params map[string]any) *driver.Plan {
		t.Helper()
		p, err := c.PlanAccount(ctx, op, params)
		if err != nil {
			t.Fatalf("%s：%v", op, err)
		}
		runPlan(t, p)
		return p
	}
	if old, err := c.PlanAccount(ctx, "drop", map[string]any{"user": "lemi_ro"}); err == nil {
		runPlan(t, old) // 上一次测试留下的
	}
	p := exec("readonly", map[string]any{"user": "lemi_ro", "password": pw})
	if strings.Contains(strings.Join(p.Texts(), " "), pw) || !strings.Contains(p.Texts()[0], ">******") {
		t.Fatalf("预览里口令应打码：%v", p.Texts())
	}
	list, err := c.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range list {
		if a["user"] == "lemi_ro" && a["enabled"] == "on" && a["passwords"] == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("账号列表里没有只读用户：%v", list)
	}
	d, err := c.AccountDetail(ctx, map[string]string{"user": "lemi_ro"})
	if err != nil || len(d.Lines) != 2 || !strings.Contains(d.Lines[1], "#******") || !strings.Contains(d.Lines[1], "+@read") {
		t.Fatalf("账号详情：%v %+v", err, d)
	}
	// 只读账号作为只读池登录：能浏览，不能写
	ro := openParams(t, standaloneParams(tg, map[string]any{"database": float64(testDB), "ro_username": "lemi_ro", "ro_password": pw}), true)
	if (&Driver{}).SeparateReadOnlyPool(map[string]any{"ro_username": "lemi_ro"}) != true {
		t.Fatal("填了只读账号应单独建池")
	}
	if _, err := ro.BrowseData(ctx, driver.DataRequest{Database: "3", Table: "user:1:profile", Limit: 10}); err != nil {
		t.Fatalf("只读账号应能浏览：%v", err)
	}
	if lv, err := ro.Navigate(ctx, driver.NavRequest{Path: []string{"3"}}); err != nil || len(lv.Nodes) == 0 {
		t.Fatalf("只读账号应能展开对象树：%v", err)
	}
	qs, err := ro.OpenSession(ctx, "ro", driver.SessionOptions{Database: "3"})
	if err != nil {
		t.Fatal(err)
	}
	defer qs.Close()
	if _, err := qs.Exec(ctx, "SET str x", nil, 10); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("只读池的会话不能写：%v", err)
	}
	// 即使绕过白名单，服务器也拒绝（只读账号的 ACL）
	cl, _ := ro.client(3)
	if err := cl.Set(ctx, "str", "x", 0).Err(); err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("只读账号写入应被服务器拒绝：%v", err)
	}
	// 改口令、停用、改规则、删除
	exec("set_password", map[string]any{"user": "lemi_ro", "password": pw + "x"})
	exec("disable", map[string]any{"user": "lemi_ro"})
	exec("set_rules", map[string]any{"user": "lemi_ro", "rules": "resetkeys ~app:* +@read"})
	d, _ = c.AccountDetail(ctx, map[string]string{"user": "lemi_ro"})
	if !strings.Contains(d.Lines[1], " off") || !strings.Contains(d.Lines[1], "~app:*") {
		t.Fatalf("规则修改没有生效：%v", d.Lines)
	}
	exec("drop", map[string]any{"user": "lemi_ro"})
	if _, err := c.AccountDetail(ctx, map[string]string{"user": "lemi_ro"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应不存在：%v", err)
	}
	if _, err := c.PlanAccount(ctx, "drop", map[string]any{"user": "default"}); err == nil {
		t.Fatal("不能删除当前登录的用户")
	}
}
