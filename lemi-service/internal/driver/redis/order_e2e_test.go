package redis_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	goredis "github.com/redis/go-redis/v9"
)

// 字段顺序（docs/drivers/redis.md §8.2）：经完整 HTTP 栈提交的 JSON 文档与 Stream 消息字段按提交时的顺序写入，不按字母重排。
// 每台测试服务器都跑 Stream；有 JSON 模块的（Redis 8 内置、Redis 7 的 redis-stack）另跑 JSON 文档。请求体按原文发送
// （Go 的 json.Marshal 会把 map 的键排序，测不出问题）。

const orderDB = 13

func TestRedisHTTPFieldOrder(t *testing.T) {
	spec := os.Getenv("LEMI_TEST_REDIS")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS（见 testdata/docker-redis.sh）")
	}
	for _, kv := range strings.Split(spec, ",") {
		name, addr, _ := strings.Cut(kv, "=")
		t.Run(name, func(t *testing.T) { fieldOrder(t, addr) })
	}
}

func fieldOrder(t *testing.T, addr string) {
	ctx := context.Background()
	host, p, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(p)
	pw := os.Getenv("LEMI_TEST_REDIS_PASSWORD")
	rc := goredis.NewClient(&goredis.Options{Addr: addr, Password: pw, DB: orderDB, DisableIdentity: true})
	t.Cleanup(func() { rc.FlushDB(ctx); rc.Close() })
	if err := rc.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	f := setupE2E(t)
	owner := f.owner
	conn := owner.ok("POST", "/workspaces/"+f.ws+"/connections", map[string]any{"name": "Redis", "driver": "redis",
		"params": map[string]any{"mode": "standalone", "host": host, "port": port, "password": pw, "database": orderDB}})
	base := "/connections/" + conn["id"].(string)
	db := strconv.Itoa(orderDB)
	// post 按原文发请求体，返回解码后的响应
	post := func(path, body string) map[string]any {
		t.Helper()
		code, raw := owner.raw("POST", "/api/v1"+base+path, strings.NewReader(body), "application/json")
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		if code != 200 {
			t.Fatalf("POST %s：%d %s", path, code, raw)
		}
		return out
	}
	apply := func(table, changes string) {
		t.Helper()
		r := post("/data/apply", `{"db": "`+db+`", "table": "`+table+`", "changes": [`+changes+`]}`)
		if r["failed_at"].(float64) != -1 {
			t.Fatalf("提交失败：%v", r)
		}
	}
	// entries 原样读出 Stream 的每条消息（字段按存储顺序）
	entries := func(key string) []string {
		t.Helper()
		reply, err := rc.Do(ctx, "XRANGE", key, "-", "+").Slice()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range reply {
			msg := e.([]any)
			out = append(out, fmt.Sprint(msg[1]))
		}
		return out
	}

	// Stream：xadd 的对象（含整数样的字段名）、$json 包装、[[字段, 值], …]（可重复）、通用 insert、新建键
	apply("s", `{"op": "xadd", "args": {"id": "*", "fields": {"zeta": "1", "10": "x", "2": "y", "alpha": {"k": [1, 2]}, "n": 1.50}}}`)
	apply("s", `{"op": "xadd", "args": {"fields": {"$json": {"b": "1", "a": "2"}}}}`)
	apply("s", `{"op": "xadd", "args": {"fields": [["b", "1"], ["a", "2"], ["b", "3"]]}}`)
	apply("s", `{"op": "insert", "values": {"id": "", "fields": {"$json": {"m": "1", "c": "2"}}}}`)
	apply("s", `{"op": "insert", "values": {"z": "1", "id": "", "a": "2"}}`)
	want := []string{`[zeta 1 10 x 2 y alpha {"k":[1,2]} n 1.50]`, `[b 1 a 2]`, `[b 1 a 2 b 3]`, `[m 1 c 2]`, `[z 1 a 2]`}
	if got := entries("s"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Stream 的字段应按提交时的顺序：\n%s\n应为\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	post("/actions", `{"action": "new_key", "db": "`+db+`", "table": "", "params": {"name": "s2", "type": "stream", "value": "{\"zeta\": \"1\", \"10\": \"x\", \"alpha\": \"2\"}"}, "execute": true}`)
	if got := entries("s2"); len(got) != 1 || got[0] != `[zeta 1 10 x alpha 2]` {
		t.Fatalf("新建 Stream 的字段应按写的顺序：%v", got)
	}
	// 预览里的命令文本同样保序
	pv := post("/data/apply", `{"db": "`+db+`", "table": "s", "dry_run": true, "changes": [{"op": "xadd", "args": {"fields": {"b": "1", "a": "2"}}}]}`)
	if fmt.Sprint(pv["statements"]) != `[XADD s * b 1 a 2]` {
		t.Fatalf("预览的字段顺序：%v", pv["statements"])
	}

	// JSON 文档（需要 JSON 模块）
	if rc.Do(ctx, "JSON.SET", "doc", "$", `{"a": 1}`).Err() != nil {
		t.Log("这台服务器没有 JSON 模块，跳过 JSON 文档")
		return
	}
	doc := `{"zeta": 1, "alpha": {"y": 2, "x": [3, {"b": 1, "a": 2}]}, "mid": "<a&b>", "10": true}`
	wantDoc := `{"zeta":1,"alpha":{"y":2,"x":[3,{"b":1,"a":2}]},"mid":"<a&b>","10":true}`
	jsonGet := func(key string) string {
		t.Helper()
		s, err := rc.Do(ctx, "JSON.GET", key).Text()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// 键视图保存（通用 update，带旧值）
	apply("doc", `{"op": "update", "key": {}, "set": {"json": {"$json": `+doc+`}}, "old": {"json": {"$json": {"a": 1}}}}`)
	if got := jsonGet("doc"); got != wantDoc {
		t.Fatalf("JSON 文档应按提交时的字段顺序写入：%s", got)
	}
	// 扩展操作 json_set
	apply("doc", `{"op": "json_set", "args": {"path": "$", "value": {"$json": {"b": [{"d": 1, "c": 2}], "a": null}}}}`)
	if got := jsonGet("doc"); got != `{"b":[{"d":1,"c":2}],"a":null}` {
		t.Fatalf("json_set 应保序：%s", got)
	}
	// 新建 JSON 文档
	post("/actions", `{"action": "new_key", "db": "`+db+`", "table": "", "params": {"name": "doc2", "type": "ReJSON-RL", "value": "{\"b\": 1, \"a\": {\"y\": 1, \"x\": 2}}"}, "execute": true}`)
	if got := jsonGet("doc2"); got != `{"b":1,"a":{"y":1,"x":2}}` {
		t.Fatalf("新建 JSON 文档应按写的顺序：%s", got)
	}
	// 键视图读回来的值也保持顺序（网页版据此编辑）
	code, raw := owner.raw("POST", "/api/v1"+base+"/data/query", strings.NewReader(`{"db": "`+db+`", "table": "doc2"}`), "application/json")
	if code != 200 || !strings.Contains(string(raw), `{"$json":{"b":1,"a":{"y":1,"x":2}}}`) {
		t.Fatalf("读回的 JSON 文档顺序：%d %s", code, raw)
	}
}
