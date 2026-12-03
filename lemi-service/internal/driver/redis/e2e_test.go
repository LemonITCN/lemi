package redis_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/redis"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
	goredis "github.com/redis/go-redis/v9"
)

// HTTP 端到端：真实服务器 + 完整的 HTTP 栈（连接、对象树、控制台、键视图、导入导出、对象动作、监控、账号、备份与还原）。
//
//	internal/driver/redis/testdata/docker-redis.sh up
//	LEMI_TEST_REDIS=... LEMI_TEST_REDIS_PASSWORD=... go test ./internal/driver/redis -run HTTP
//
// 用库 10（数据）与 11（还原目标）；还原校验在同一台服务器上找最大号的空库。

const (
	e2eDB      = 10
	e2eRestore = 11
)

type api struct {
	t    *testing.T
	base string
	tok  string
	csrf string
}

func (c *api) raw(method, path string, body io.Reader, ctype string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, body)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-Lemi-CSRF", c.csrf)
	req.AddCookie(&http.Cookie{Name: web.SessionCookie, Value: c.tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *api) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	code, raw := c.raw(method, "/api/v1"+path, r, "application/json")
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return code, out
}

func (c *api) ok(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, path, code, out)
	}
	return out
}

type e2e struct {
	ws            string
	owner, viewer *api
	bk            *backup.Service
	dir           string
}

func setupE2E(t *testing.T) *e2e {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(bytes.Repeat([]byte{3}, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	set := settings.New(st)
	sys := set.System(ctx)
	sys.AllowPrivateEgress = true // 测试服务器在 127.0.0.1
	set.SetSystem(ctx, sys)
	owner := &accounts.User{Username: "owner", PasswordHash: "x", Role: accounts.RoleAdmin} // 本地目录类存储目标只能由实例管理员配置
	viewer := &accounts.User{Username: "viewer", PasswordHash: "x"}
	for _, u := range []*accounts.User{owner, viewer} {
		if err := acc.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := acc.CreateWorkspace(ctx, "测试", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	acc.SetMember(ctx, ws.ID, viewer.ID, accounts.WSViewer)
	os.MkdirAll(filepath.Join(dir, "sqlite"), 0o700)
	cs := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { cs.Close() })
	dl := downloads.New()
	conns.Downloads = dl
	conns.TmpDir = filepath.Join(dir, "tmp")
	hub := realtime.New(log)
	bk := backup.New(backup.Deps{Store: st, Conns: cs, Accounts: acc, Settings: set, Box: box, Audit: au, Hub: hub, Log: log, Downloads: dl, DataDir: dir})
	t.Cleanup(func() { bk.Close() })
	ath := auth.New(st, acc, set, box)
	srv := web.NewServer(web.Deps{Log: log, Cfg: &config.Config{DataDir: dir}, Store: st, Auth: ath, Accounts: acc, Settings: set,
		Audit: au, Hub: hub, Box: box, Started: time.Now(), SetupToken: func() string { return "" }, OnSetupDone: func() {}})
	srv.AddMount(dl.Routes)
	srv.AddMount(cs.Routes)
	srv.AddMount(bk.Routes)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	login := func(u *accounts.User) *api {
		tok, sess, err := ath.CreateSession(ctx, u, auth.StageDone, "127.0.0.1", "test")
		if err != nil {
			t.Fatal(err)
		}
		return &api{t: t, base: ts.URL, tok: tok, csrf: sess.CSRF}
	}
	return &e2e{ws: ws.ID, owner: login(owner), viewer: login(viewer), bk: bk, dir: dir}
}

// wait 等备份服务的后台任务（备份、校验、还原）全部结束。
func (f *e2e) wait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if f.bk.Active() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待后台任务超时")
}

// e2eServer 挑一台服务器：优先 Redis 8，没有时用最后一台（datadump 的校验测试用第一台，避免两个包并行时抢同一个空库）。
func e2eServer(t *testing.T) (host string, port int) {
	t.Helper()
	spec := os.Getenv("LEMI_TEST_REDIS")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS（见 testdata/docker-redis.sh）")
	}
	addr := ""
	for _, kv := range strings.Split(spec, ",") {
		name, a, _ := strings.Cut(kv, "=")
		if name == "8" {
			addr = a
			break
		}
		addr = a
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ = strconv.Atoi(p)
	return h, port
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func TestRedisHTTP(t *testing.T) {
	host, port := e2eServer(t)
	pw := os.Getenv("LEMI_TEST_REDIS_PASSWORD")
	ctx := context.Background()
	raw := func(db int) *goredis.Client {
		cl := goredis.NewClient(&goredis.Options{Addr: net.JoinHostPort(host, strconv.Itoa(port)), Password: pw, DB: db, DisableIdentity: true})
		t.Cleanup(func() { cl.Close() })
		return cl
	}
	rc, rr := raw(e2eDB), raw(e2eRestore)
	for _, cl := range []*goredis.Client{rc, rr} {
		if err := cl.FlushDB(ctx).Err(); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { rc.FlushDB(ctx); rr.FlushDB(ctx) })
	p := rc.Pipeline()
	p.Set(ctx, "user:1", "alice", time.Hour)
	p.HSet(ctx, "user:1:profile", "name", "alice", "age", "30")
	p.HSet(ctx, "user:2:profile", "name", "bob")
	p.RPush(ctx, "queue", "a", "b", "c")
	p.SAdd(ctx, "tags", "x", "y")
	p.ZAdd(ctx, "rank", goredis.Z{Score: 1, Member: "one"}, goredis.Z{Score: 2, Member: "two"})
	p.XAdd(ctx, &goredis.XAddArgs{Stream: "events", ID: "1-1", Values: []any{"k", "v"}})
	for i := 0; i < 30; i++ {
		p.Set(ctx, fmt.Sprintf("log:%02d", i), "x", 0)
	}
	if _, err := p.Exec(ctx); err != nil {
		t.Fatal(err)
	}

	f := setupE2E(t)
	owner, viewer := f.owner, f.viewer
	db := strconv.Itoa(e2eDB)

	// 驱动描述
	found := false
	for _, d := range list(owner.ok("GET", "/drivers", nil)["drivers"]) {
		m := obj(d)
		if m["id"] != "redis" {
			continue
		}
		found = true
		if m["model"] != "keyvalue" || obj(m["console"])["language"] != "redis" || fmt.Sprint(m["methods"]) != "[lemi commands]" {
			t.Fatalf("redis 描述不对：%v", m)
		}
	}
	if !found {
		t.Fatal("驱动列表里没有 redis")
	}

	// 建连接：主连接默认库 10；还原校验连接不指定库
	conn := owner.ok("POST", "/workspaces/"+f.ws+"/connections", map[string]any{"name": "Redis", "driver": "redis",
		"params": map[string]any{"mode": "standalone", "host": host, "port": port, "password": pw, "database": e2eDB}})
	base := "/connections/" + conn["id"].(string)
	owner.ok("POST", base+"/test", nil)

	// 对象树：根层有库 10；名称过滤透传到 SCAN；文件夹分页
	var db10 map[string]any
	for _, n := range list(owner.ok("GET", base+"/nav", nil)["nodes"]) {
		if obj(n)["name"] == db {
			db10 = obj(n)
		}
	}
	if db10 == nil || db10["kind"] != "database" || db10["count"].(float64) != 37 {
		t.Fatalf("根层应有库 10（37 个键）：%v", db10)
	}
	nodes := list(owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["10"]`)+"&filter=LOG", nil)["nodes"])
	if len(nodes) != 1 || obj(nodes[0])["kind"] != "folder" || obj(nodes[0])["name"] != "log" || obj(nodes[0])["count"].(float64) != 30 {
		t.Fatalf("过滤后应只剩文件夹 log（30 个键）：%v", nodes)
	}
	page := owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["10","log:"]`)+"&limit=10", nil)
	if len(list(page["nodes"])) < 10 || page["next_cursor"] == "" {
		t.Fatalf("文件夹第一页应有 10 个以上的键且有续取游标：%v", page)
	}

	// 控制台：结果编码、KEYS 与脚本被拒绝、SELECT 切库
	sess := owner.ok("POST", base+"/sessions", map[string]any{"db": db})
	sid := sess["id"].(string)
	if sess["language"] != "redis" || sess["model"] != "keyvalue" || sess["read_only"] != false {
		t.Fatalf("会话描述不对：%v", sess)
	}
	ex := owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"stop_on_error": false,
		"text": "SET e2e:s hello\nGET e2e:s\nHGETALL user:1:profile\nKEYS *\nEVAL \"return 1\" 0\nSELECT 11\nDBSIZE"})
	results := list(ex["results"])
	if len(results) != 7 {
		t.Fatalf("应执行 7 条：%v", ex)
	}
	if r := obj(results[0]); r["kind"] != "text" || r["text"] != "OK" {
		t.Fatalf("SET：%v", r)
	}
	if r := obj(results[1]); r["kind"] != "text" || r["text"] != "hello" {
		t.Fatalf("GET：%v", r)
	}
	if r := obj(results[2]); r["kind"] != "rows" || len(list(r["rows"])) != 2 || obj(list(r["columns"])[0])["name"] != "field" {
		t.Fatalf("HGETALL 应为 field / value 两列：%v", r)
	}
	if r := obj(results[3]); r["kind"] != "error" || !strings.Contains(r["error"].(string), "SCAN") {
		t.Fatalf("KEYS 应被拒绝并提示 SCAN：%v", r)
	}
	if r := obj(results[4]); r["kind"] != "error" || !strings.Contains(r["error"].(string), "安全") {
		t.Fatalf("EVAL 应被拒绝：%v", r)
	}
	if r := obj(results[6]); r["text"] != "(integer) 0" || ex["database"] != "11" {
		t.Fatalf("SELECT 后应在库 11：%v %v", r, ex["database"])
	}
	owner.ok("DELETE", "/sessions/"+sid, nil)
	rc.Del(ctx, "e2e:s")

	// 查看者：只读会话按分类拒绝写命令，读命令照常
	vs := viewer.ok("POST", base+"/sessions", map[string]any{"db": db})
	if vs["read_only"] != true {
		t.Fatalf("查看者的会话应只读：%v", vs)
	}
	ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": "SET e2e:v 1\nGET user:1", "stop_on_error": false})
	if r := obj(list(ex["results"])[0]); r["kind"] != "error" {
		t.Fatalf("只读会话不能写：%v", r)
	}
	if r := obj(list(ex["results"])[1]); r["text"] != "alice" {
		t.Fatalf("只读会话能读：%v", r)
	}
	if n, _ := rc.Exists(ctx, "e2e:v").Result(); n != 0 {
		t.Fatal("只读会话的写命令不应生效")
	}

	// 键视图：浏览、编辑（通用 insert 与 Redis 扩展操作 hset）、查看者不能改
	data := owner.ok("POST", base+"/data/query", map[string]any{"db": db, "table": "user:1:profile", "limit": 50})
	res := obj(data["result"])
	if len(list(res["rows"])) != 2 || obj(data["key_info"])["type"] != "hash" || obj(res["editable"])["ok"] != true {
		t.Fatalf("hash 键视图不对：%v", data)
	}
	ap := owner.ok("POST", base+"/data/apply", map[string]any{"db": db, "table": "user:1:profile", "changes": []any{
		map[string]any{"op": "insert", "values": map[string]any{"field": "email", "value": "a@x"}},
		map[string]any{"op": "hset", "args": map[string]any{"field": "city", "value": "上海"}},
	}})
	if ap["failed_at"].(float64) != -1 {
		t.Fatalf("提交失败：%v", ap)
	}
	if m := rc.HGetAll(ctx, "user:1:profile").Val(); m["email"] != "a@x" || m["city"] != "上海" {
		t.Fatalf("hash 修改没有生效：%v", m)
	}
	if code, _ := viewer.do("POST", base+"/data/apply", map[string]any{"db": db, "table": "queue", "changes": []any{
		map[string]any{"op": "rpush", "args": map[string]any{"value": "z"}}}}); code == 200 {
		t.Fatal("查看者不能修改")
	}
	big := strings.Repeat("0123456789", 10000) // 超过单元格上限，取完整值走 /data/cell
	rc.Set(ctx, "big", big, 0)
	data = owner.ok("POST", base+"/data/query", map[string]any{"db": db, "table": "big"})
	if cell := obj(list(list(obj(data["result"])["rows"])[0])[0]); cell["$trunc"] == nil {
		t.Fatalf("大字符串应截断：%.200v", data)
	}
	cell := owner.ok("POST", base+"/data/cell", map[string]any{"db": db, "table": "big", "column": "value", "key": map[string]any{}})
	if cell["value"] != big {
		t.Fatalf("取完整值不对：%.100v", cell["value"])
	}
	rc.Del(ctx, "big")

	// 导出（键视图同样的列）与导入（追加到已有的 list）
	exp := owner.ok("POST", base+"/export", map[string]any{"db": db, "table": "user:1:profile", "format": "ndjson"})
	code, body := owner.raw("GET", exp["url"].(string), nil, "")
	if code != 200 || strings.Count(strings.TrimSpace(string(body)), "\n") != 3 || !strings.Contains(string(body), `"上海"`) {
		t.Fatalf("导出不对：%d %s", code, body)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "items.json")
	fw.Write([]byte(`[{"value": "x1"}, {"value": "x2"}]`))
	mw.Close()
	code, rawPv := owner.raw("POST", "/api/v1"+base+"/import/preview", &buf, mw.FormDataContentType())
	var pv map[string]any
	json.Unmarshal(rawPv, &pv)
	if code != 200 || pv["import_id"] == nil {
		t.Fatalf("导入预览失败：%d %s", code, rawPv)
	}
	owner.ok("POST", base+"/import/run", map[string]any{"import_id": pv["import_id"], "db": db, "table": "queue"})
	if l := rc.LRange(ctx, "queue", 0, -1).Val(); strings.Join(l, ",") != "a,b,c,x1,x2" {
		t.Fatalf("导入后的 list 不对：%v", l)
	}

	// 对象动作：先预览后执行；按模式删除先给数量
	pvw := owner.ok("POST", base+"/actions", map[string]any{"action": "ttl", "db": db, "table": "queue", "params": map[string]any{"ttl": 100}})
	if fmt.Sprint(pvw["statements"]) != "[EXPIRE queue 100]" {
		t.Fatalf("设置过期时间的预览：%v", pvw)
	}
	if rc.TTL(ctx, "queue").Val() > 0 {
		t.Fatal("预览不应执行")
	}
	if code, _ := viewer.do("POST", base+"/actions", map[string]any{"action": "ttl", "db": db, "table": "queue", "params": map[string]any{"ttl": 100}, "execute": true}); code == 200 {
		t.Fatal("查看者不能执行动作")
	}
	owner.ok("POST", base+"/actions", map[string]any{"action": "ttl", "db": db, "table": "queue", "params": map[string]any{"ttl": 100}, "execute": true})
	if ttl := rc.TTL(ctx, "queue").Val(); ttl <= 0 || ttl > 100*time.Second {
		t.Fatalf("过期时间没有生效：%v", ttl)
	}
	rc.Persist(ctx, "queue")
	pvw = owner.ok("POST", base+"/actions", map[string]any{"action": "delete_keys", "db": db, "table": "log:*", "params": map[string]any{"pattern": "log:*"}})
	if c, _ := pvw["count"].(float64); c != 30 || !strings.Contains(fmt.Sprint(pvw["warnings"]), "log:") {
		t.Fatalf("按模式删除的预览应给出数量：%v", pvw)
	}
	owner.ok("POST", base+"/actions", map[string]any{"action": "delete_keys", "db": db, "table": "log:*", "params": map[string]any{"pattern": "log:*"}, "execute": true})
	if n := rc.Exists(ctx, "log:00", "log:29").Val(); n != 0 {
		t.Fatal("按模式删除没有删干净")
	}

	// 监控：通用分区；查看者看不到需要管理权限的分区
	secs := owner.ok("GET", base+"/monitor", nil)
	ids := map[string]bool{}
	for _, s := range list(secs["sections"]) {
		ids[obj(s)["id"].(string)] = true
	}
	if secs["generic"] != true || !ids["status"] || !ids["keyspace"] || !ids["bigkeys"] || !ids["processes"] || !ids["slow"] {
		t.Fatalf("监控分区不对：%v", secs)
	}
	if st := obj(owner.ok("GET", base+"/monitor/status", nil)["data"]); len(list(st["metrics"])) == 0 && len(obj(st["values"])) == 0 {
		t.Fatalf("状态分区没有数据：%v", st)
	}
	if ks := obj(owner.ok("GET", base+"/monitor/keyspace", nil)["data"]); len(list(ks["rows"])) == 0 {
		t.Fatalf("键空间分区没有数据：%v", ks)
	}
	for _, s := range list(viewer.ok("GET", base+"/monitor", nil)["sections"]) {
		if id := obj(s)["id"]; id == "processes" || id == "slow" {
			t.Fatalf("查看者不应看到 %v", id)
		}
	}

	// 账号（ACL）：预览里口令打码，执行后出现在列表里，最后删掉
	user := "lemi_e2e_ro"
	upw := "E2e-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	owner.do("POST", base+"/accounts/plan", map[string]any{"op": "drop", "params": map[string]any{"user": user}, "execute": true})
	plan := owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "readonly", "params": map[string]any{"user": user, "password": upw}})
	if s := fmt.Sprint(plan["statements"]); strings.Contains(s, upw) || !strings.Contains(s, "******") {
		t.Fatalf("预览里口令应打码：%s", s)
	}
	owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "readonly", "params": map[string]any{"user": user, "password": upw}, "execute": true})
	accs := owner.ok("GET", base+"/accounts", nil)
	if !strings.Contains(fmt.Sprint(accs["accounts"]), user) || len(list(obj(accs["info"])["ops"])) == 0 {
		t.Fatalf("账号列表里没有新用户：%v", accs)
	}
	if code, _ := viewer.do("GET", base+"/accounts", nil); code == 200 {
		t.Fatal("查看者不能看账号")
	}
	owner.ok("POST", base+"/accounts/plan", map[string]any{"op": "drop", "params": map[string]any{"user": user}, "execute": true})

	// ---------------- 备份、校验、还原 ----------------
	dbsize := rc.DBSize(ctx).Val()
	nas := filepath.Join(f.dir, "nas")
	os.MkdirAll(nas, 0o700)
	tg := owner.ok("POST", "/workspaces/"+f.ws+"/backups/targets", map[string]any{"name": "nas", "kind": "local", "config": map[string]any{"path": nas}})
	vc := owner.ok("POST", "/workspaces/"+f.ws+"/connections", map[string]any{"name": "Redis 校验", "driver": "redis",
		"params": map[string]any{"mode": "standalone", "host": host, "port": port, "password": pw}})
	owner.ok("PUT", "/workspaces/"+f.ws+"/backups/settings", map[string]any{"verify_connections": map[string]any{"redis": vc["id"]}})
	backupRun := func(method string) map[string]any {
		t.Helper()
		pl := owner.ok("POST", "/workspaces/"+f.ws+"/backups/plans", map[string]any{"connection_id": conn["id"], "name": "计划-" + method, "method": method,
			"databases": []string{db}, "targets": []any{tg["id"]}, "schedule": map[string]any{"kind": "manual"}})
		run := owner.ok("POST", "/workspaces/"+f.ws+"/backups/plans/"+pl["id"].(string)+"/run", nil)
		f.wait(t)
		run = owner.ok("GET", "/workspaces/"+f.ws+"/backups/runs/"+run["id"].(string), nil)
		if run["status"] != "success" || run["method"] != method || fmt.Sprint(run["databases"]) != "[10]" {
			t.Fatalf("备份（%s）失败：%v", method, run)
		}
		man := obj(run["manifest"])
		// 清单里库与表的字段沿用 sqldump 的结构（没有 json 标签，首字母大写）
		tables := list(obj(list(man["databases"])[0])["Tables"])
		if len(tables) != 1 || obj(tables[0])["Rows"] != float64(dbsize) || obj(tables[0])["Hash"] == "" || man["hash_algorithm"] != "lemi-redis-sum256/1" {
			t.Fatalf("清单（%s）不对：%v", method, man)
		}
		return run
	}
	if code, _ := viewer.do("POST", "/workspaces/"+f.ws+"/backups/plans", map[string]any{"connection_id": conn["id"], "name": "x", "method": "lemi"}); code == 200 {
		t.Fatal("查看者不能建备份计划")
	}
	run := backupRun("lemi")
	runPath := "/workspaces/" + f.ws + "/backups/runs/" + run["id"].(string)
	if !strings.Contains(run["file_name"].(string), ".lemiredis") {
		t.Fatalf("备份文件名不对：%v", run["file_name"])
	}
	// 还原校验：在校验连接上找空库还原并比对
	owner.ok("POST", runPath+"/verify", nil)
	f.wait(t)
	if run = owner.ok("GET", runPath, nil); run["verify_status"] != "ok" {
		t.Fatalf("还原校验没有通过：%v", run["verify"])
	}
	// 还原到库 11：空库不用确认；再还原一次要输入 db11
	pc := owner.ok("POST", runPath+"/restore/precheck", map[string]any{"database_map": map[string]any{db: "11"}})
	if it := obj(list(pc["items"])[0]); it["target"] != "11" || it["need_confirm"] != false {
		t.Fatalf("空目标库的预检不对：%v", pc)
	}
	restore := func(confirm map[string]any) (int, map[string]any) {
		code, rec := owner.do("POST", runPath+"/restore", map[string]any{"database_map": map[string]any{db: "11"}, "confirm": confirm})
		if code != 200 {
			return code, rec
		}
		f.wait(t)
		return code, owner.ok("GET", "/workspaces/"+f.ws+"/backups/restores/"+rec["id"].(string), nil)
	}
	_, rec := restore(nil)
	if rec["status"] != "success" || rec["method"] != "lemi" || obj(rec["result"])["keys"].(float64) != float64(dbsize) {
		t.Fatalf("还原失败：%v", rec)
	}
	checkRestored := func() {
		t.Helper()
		if n := rr.DBSize(ctx).Val(); n != dbsize {
			t.Fatalf("还原后的键数：%d / %d", n, dbsize)
		}
		if m := rr.HGetAll(ctx, "user:1:profile").Val(); m["city"] != "上海" || len(m) != 4 {
			t.Fatalf("还原后的 hash：%v", m)
		}
		if ttl := rr.PTTL(ctx, "user:1").Val(); ttl <= 0 {
			t.Fatalf("还原后应保留 TTL：%v", ttl)
		}
		if l := rr.LRange(ctx, "queue", 0, -1).Val(); strings.Join(l, ",") != "a,b,c,x1,x2" {
			t.Fatalf("还原后的 list：%v", l)
		}
		if n := rr.XLen(ctx, "events").Val(); n != 1 {
			t.Fatalf("还原后的 stream：%d", n)
		}
	}
	checkRestored()
	pc = owner.ok("POST", runPath+"/restore/precheck", map[string]any{"database_map": map[string]any{db: "11"}})
	if it := obj(list(pc["items"])[0]); it["need_confirm"] != true || it["confirm_text"] != "db11" {
		t.Fatalf("非空目标库应要求输入 db11：%v", pc)
	}
	if code, _ := restore(nil); code == 200 {
		t.Fatal("非空目标库没有确认不能还原")
	}
	rr.Set(ctx, "user:1", "changed", 0)
	if _, rec = restore(map[string]any{"11": "db11"}); rec["status"] != "success" {
		t.Fatalf("确认后还原失败：%v", rec)
	}
	if v := rr.Get(ctx, "user:1").Val(); v != "alice" {
		t.Fatalf("同名键应被覆盖：%s", v)
	}
	checkRestored()

	// 命令文本：可以下载为可读的命令
	run = backupRun("commands")
	dlr := owner.ok("POST", "/workspaces/"+f.ws+"/backups/runs/"+run["id"].(string)+"/download", map[string]any{"format": "sql"})
	code, body = owner.raw("GET", dlr["url"].(string), nil, "")
	if code != 200 || !bytes.HasPrefix(body, []byte("# Lemi Redis")) || !bytes.Contains(body, []byte("\nSELECT 10\n")) || !bytes.Contains(body, []byte("\nRPUSH queue a b c x1 x2\n")) {
		t.Fatalf("命令文本不对：%d %.300s", code, body)
	}
}

// 驱动描述里的备份方式与备份注册表一致（不需要服务器）。
func TestBackupKitMatchesDriver(t *testing.T) {
	k, ok := backup.KitFor("redis")
	d, ok2 := driver.Get("redis")
	if !ok || !ok2 {
		t.Fatal("redis 的驱动或备份方式没有注册")
	}
	if got, want := strings.Join(k.MethodIDs(), ","), strings.Join(driver.Describe(d).Methods, ","); got != want {
		t.Fatalf("Info.Methods（%s）应与备份注册表（%s）一致", want, got)
	}
	if !k.SelectDatabases || !k.VerifyConnection {
		t.Fatal("Redis 备份应能选库，并使用空间设置里的校验连接")
	}
}
