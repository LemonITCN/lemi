package redis

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	goredis "github.com/redis/go-redis/v9"
)

// 集群（3 主）与哨兵。

func clusterConn(t *testing.T) (*Conn, *goredis.ClusterClient) {
	t.Helper()
	spec := os.Getenv("LEMI_TEST_REDIS_CLUSTER")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS_CLUSTER（见 testdata/docker-redis.sh）")
	}
	addrs := strings.Split(spec, ",")
	c := openParams(t, map[string]any{"mode": "cluster", "cluster_nodes": strings.Join(addrs[:1], "\n")}, false)
	rc := goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: addrs, Protocol: 3, DisableIdentity: true})
	t.Cleanup(func() { rc.Close() })
	return c, rc
}

func TestCluster(t *testing.T) {
	c, rc := clusterConn(t)
	ctx := context.Background()
	if err := rc.ForEachMaster(ctx, func(ctx context.Context, m *goredis.Client) error { return m.FlushDB(ctx).Err() }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		rc.Set(ctx, fmt.Sprintf("c:%02d", i), i, 0)
	}
	rc.HSet(ctx, "c:hash", "f", "v")
	info, err := c.Server(ctx)
	if err != nil || info.Extra["mode"] != "cluster" || info.Extra["masters"] != 3 {
		t.Fatalf("集群信息：%v %+v", err, info)
	}
	// 对象树：只有逻辑库 0；跨主节点分页
	root, err := c.Navigate(ctx, driver.NavRequest{})
	if err != nil || len(root.Nodes) != 1 || root.Nodes[0].Name != "0" || root.Nodes[0].Count != 61 {
		t.Fatalf("根层：%v %+v", err, root)
	}
	total, cur, pages := 0, "", 0
	for {
		lv, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"0", "c:"}, Limit: 10, Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		total += len(lv.Nodes)
		pages++
		if lv.NextCursor == "" {
			break
		}
		if !strings.Contains(lv.NextCursor, ":") {
			t.Fatalf("集群的游标应是 节点:游标：%s", lv.NextCursor)
		}
		cur = lv.NextCursor
	}
	if total < 61 || pages < 3 {
		t.Fatalf("跨主节点分页：%d 个键、%d 页", total, pages)
	}
	if _, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"1"}}); err == nil {
		t.Fatal("集群没有逻辑库 1")
	}
	// 控制台：键命令按槽路由；无键命令发到全部主节点；SCAN 跨节点续取；不支持事务
	qs, err := c.OpenSession(ctx, "c1", driver.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer qs.Close()
	if r := exec(t, qs, "GET c:07"); r.Text != "7" {
		t.Fatalf("GET：%+v", r)
	}
	r := exec(t, qs, "DBSIZE")
	doc, _ := r.Doc.(map[string]any)
	if r.Kind != driver.KindDoc || len(doc) != 4 || doc["total"] != int64(61) {
		t.Fatalf("DBSIZE 应按节点列出并给合计：%+v", r)
	}
	sc, err := qs.Exec(ctx, "SCAN 0 COUNT 5", nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	n := len(sc.Rows)
	for more := sc.HasMore; more; {
		var rows [][]any
		rows, more, err = qs.Fetch(ctx, 7)
		if err != nil {
			t.Fatal(err)
		}
		n += len(rows)
	}
	if n < 61 {
		t.Fatalf("集群 SCAN 续取应取完：%d", n)
	}
	if err := execErr(t, qs, "MULTI"); !strings.Contains(err.Error(), "集群") {
		t.Fatalf("集群不支持事务：%v", err)
	}
	execErr(t, qs, "SELECT 1")
	exec(t, qs, "SELECT 0")
	// 键视图与编辑
	if _, err := c.BrowseData(ctx, driver.DataRequest{Database: "0", Table: "c:hash", Limit: 10}); err != nil {
		t.Fatal(err)
	}
	applyOK0 := func(table string, ch driver.DataChange) {
		t.Helper()
		res, err := c.ApplyData(ctx, driver.DataApply{Database: "0", Table: table, Changes: []driver.DataChange{ch}})
		if err != nil || res.FailedAt >= 0 {
			t.Fatalf("%s：%v %+v", table, err, res)
		}
	}
	applyOK0("c:hash", driver.DataChange{Op: "update", Key: map[string]any{"field": "f"}, Set: map[string]any{"value": "v2"}, Old: map[string]any{"value": "v"}})
	// 跨槽改名：不在同一事务里
	res, err := c.ApplyData(ctx, driver.DataApply{Database: "0", Table: "c:hash", Changes: []driver.DataChange{{Op: "rename", Args: map[string]any{"new_name": "other:hash"}}}})
	if err != nil || res.FailedAt >= 0 || res.Atomic {
		t.Fatalf("跨槽改名：%v %+v", err, res)
	}
	if v, _ := rc.HGet(ctx, "other:hash", "f").Result(); v != "v2" {
		t.Fatal("跨槽改名后值不对")
	}
	// 按模式删除（全部主节点）与清空
	p, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActDeleteKeys, Database: "0", Params: map[string]any{"pattern": "c:1*"}})
	if err != nil || *p.Count != 10 {
		t.Fatalf("按模式删除的计数：%v %+v", err, p)
	}
	runPlan(t, p)
	if keys, _ := rc.Keys(ctx, "c:1*").Result(); len(keys) != 0 {
		// 用 KEYS 核对（测试数据很少）
		t.Fatalf("没有删干净：%v", keys)
	}
	fp, err := c.PlanAction(ctx, driver.ActionRequest{Action: driver.ActFlush, Database: "0"})
	if err != nil || len(fp.Steps) != 3 || fp.Atomic {
		t.Fatalf("集群清空应每个主节点一步：%v %+v", err, fp)
	}
	runPlan(t, fp)
	if n, _ := c.dbKeyCounts(ctx); n[0] != 0 {
		t.Fatalf("清空后还有键：%v", n)
	}
	// 监控：客户端列表带节点列；状态为各主节点之和
	pr, err := c.MonitorData(ctx, "processes", nil)
	if err != nil || len(pr.Rows) == 0 || pr.Rows[0]["node"] == nil || !strings.Contains(pr.Rows[0]["id"].(string), "/") {
		t.Fatalf("集群的客户端列表：%v %+v", err, pr)
	}
	st, err := c.MonitorData(ctx, "status", nil)
	if err != nil || st.Values["connected_clients"] == "" {
		t.Fatalf("集群状态：%v", err)
	}
}

func TestSentinel(t *testing.T) {
	spec := os.Getenv("LEMI_TEST_REDIS_SENTINEL")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS_SENTINEL（见 testdata/docker-redis.sh）")
	}
	master, addr, _ := strings.Cut(spec, "@")
	c := openParams(t, map[string]any{"mode": "sentinel", "sentinels": addr, "master_name": master, "database": float64(2)}, false)
	ctx := context.Background()
	info, err := c.Server(ctx)
	if err != nil || info.Extra["mode"] != "sentinel" || info.Extra["role"] != "master" {
		t.Fatalf("哨兵：%v %+v", err, info)
	}
	qs, err := c.OpenSession(ctx, "s", driver.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer qs.Close()
	exec(t, qs, "FLUSHDB")
	exec(t, qs, "SET s:1 v")
	exec(t, qs, "MULTI")
	exec(t, qs, "INCR s:n")
	if r := exec(t, qs, "EXEC"); r.Kind != driver.KindDoc {
		t.Fatalf("哨兵模式的事务：%+v", r)
	}
	lv, err := c.Navigate(ctx, driver.NavRequest{Path: []string{"2"}})
	if err != nil || len(lv.Nodes) != 1 || lv.Nodes[0].Name != "s" || lv.Nodes[0].Count != 2 {
		t.Fatalf("哨兵的对象树：%v %+v", err, lv)
	}
	res, err := c.ApplyData(ctx, driver.DataApply{Database: "2", Table: "s:1", Changes: []driver.DataChange{{Op: "update", Set: map[string]any{"value": "v2"}, Old: map[string]any{"value": "v"}}}})
	if err != nil || res.FailedAt >= 0 {
		t.Fatalf("哨兵的编辑：%v %+v", err, res)
	}
	if r := exec(t, qs, "GET s:1"); r.Text != "v2" {
		t.Fatalf("编辑没有生效：%+v", r)
	}
	// 哨兵本身没有开认证时，填了错误的哨兵口令也能连（服务器会忽略）；主节点名错误报错
	ctx2, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := (&Driver{}).Open(ctx2, &driver.ConnConfig{Params: map[string]any{"mode": "sentinel", "sentinels": addr, "master_name": "nope"}, Dialer: testDialer()}); err == nil {
		t.Fatal("不存在的主节点名应报错")
	}
}
