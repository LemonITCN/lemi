package elasticsearch_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/aitest"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/tools"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

// 经 HTTP 的端到端测试（照 internal/conns/generic_test.go）与智能体工具测试，连 LEMI_TEST_ES 里的第一个集群。

func firstTarget(t *testing.T) (map[string]any, bool) {
	t.Helper()
	spec := strings.TrimSpace(os.Getenv("LEMI_TEST_ES"))
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_ES，跳过 Elasticsearch 端到端测试")
	}
	_, raw, _ := strings.Cut(strings.Split(spec, ";")[0], "=")
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]any{"hosts": u.Scheme + "://" + u.Host, "auth": "none"}
	secured := false
	if u.User != nil {
		pw, _ := u.User.Password()
		p["auth"], p["username"], p["password"] = "basic", u.User.Username(), pw
		secured = true
	}
	if tls := u.Query().Get("tls"); tls != "" {
		mode, fp, _ := strings.Cut(tls, ":")
		p["tls_mode"] = mode
		if fp != "" {
			p["tls_fingerprint"] = fp
		}
	}
	return p, secured
}

func rnd(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

type client struct {
	t    *testing.T
	base string
	tok  string
	csrf string
}

func (c *client) raw(method, path string, body io.Reader, ctype string) (int, []byte) {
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

func (c *client) do(method, path string, body any) (int, map[string]any) {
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

func (c *client) ok(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, path, code, out)
	}
	return out
}

type env struct {
	svc           *conns.Service
	owner, viewer *client
	ownerU        *accounts.User
	ws            string
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(make([]byte, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	set := settings.New(st)
	owner := &accounts.User{Username: "owner", PasswordHash: "x"}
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
	_ = acc.SetMember(ctx, ws.ID, viewer.ID, accounts.WSViewer)
	_ = os.MkdirAll(filepath.Join(dir, "sqlite"), 0o700)
	s := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { s.Close() })
	dl := downloads.New()
	conns.Downloads = dl
	conns.TmpDir = filepath.Join(dir, "tmp")
	ath := auth.New(st, acc, set, box)
	srv := web.NewServer(web.Deps{Log: log, Cfg: &config.Config{DataDir: dir}, Store: st, Auth: ath, Accounts: acc, Settings: set,
		Audit: au, Hub: realtime.New(log), Box: box, Started: time.Now(), SetupToken: func() string { return "" }, OnSetupDone: func() {}})
	srv.AddMount(dl.Routes)
	srv.AddMount(s.Routes)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	login := func(u *accounts.User) *client {
		tok, sess, err := ath.CreateSession(ctx, u, auth.StageDone, "127.0.0.1", "test")
		if err != nil {
			t.Fatal(err)
		}
		return &client{t: t, base: ts.URL, tok: tok, csrf: sess.CSRF}
	}
	return &env{svc: s, owner: login(owner), viewer: login(viewer), ownerU: owner, ws: ws.ID}
}

func strs(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestESHTTP(t *testing.T) {
	params, secured := firstTarget(t)
	e := setup(t)
	ctx := context.Background()
	c, err := e.svc.Create(ctx, e.ws, e.ownerU.ID, &conns.Input{Name: "ES", Driver: "elasticsearch", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	base := "/connections/" + c.ID
	owner, viewer := e.owner, e.viewer
	idx := rnd("lemi-h")
	t.Cleanup(func() {
		conn, err := e.svc.Open(context.Background(), c)
		if err == nil {
			if qc, ok := conn.(driver.QueryConn); ok {
				if s, err := qc.OpenSession(context.Background(), "cleanup", driver.SessionOptions{}); err == nil {
					_, _ = s.Exec(context.Background(), "DELETE "+idx+","+idx+"-imp", nil, 1)
					s.Close()
				}
			}
		}
	})

	// 驱动描述
	found := false
	for _, d := range owner.ok("GET", "/drivers", nil)["drivers"].([]any) {
		m := d.(map[string]any)
		if m["id"] == "elasticsearch" {
			found = true
			if m["model"] != "search" || m["query_language"] != "es" || strings.Join(strs(m["methods"]), ",") != "lemi" || m["network"] != true {
				t.Fatalf("驱动描述不对：%v", m)
			}
		}
	}
	if !found {
		t.Fatal("驱动列表里没有 elasticsearch")
	}
	if srvInfo := owner.ok("GET", base+"/server", nil); srvInfo["version"] == "" {
		t.Fatalf("服务器信息不对：%v", srvInfo)
	}

	// 控制台：建索引、写文档、多条请求的各种结果
	sess := owner.ok("POST", base+"/sessions", map[string]any{"db": "_"})
	sid := sess["id"].(string)
	if sess["language"] != "es" || sess["model"] != "search" {
		t.Fatalf("会话描述不对：%v", sess)
	}
	ex := owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "PUT " + idx + "\n{\"settings\": {\"number_of_replicas\": 0}}\n\n" +
		"POST _bulk?refresh=true\n{\"index\": {\"_index\": \"" + idx + "\", \"_id\": \"1\"}}\n{\"name\": \"alice\", \"age\": 30, \"addr\": {\"city\": \"上海\"}}\n" +
		"{\"index\": {\"_index\": \"" + idx + "\", \"_id\": \"2\"}}\n{\"name\": \"bob\", \"age\": 17}\n" +
		"{\"index\": {\"_index\": \"" + idx + "\", \"_id\": \"3\"}}\n{\"name\": \"carol\", \"age\": 45, \"vip\": true}\n\n" +
		"# 注释\nGET " + idx + "/_search\n{\"sort\": [{\"age\": \"asc\"}]}\n\nHEAD " + idx, "max_rows": 1})
	results := ex["results"].([]any)
	if len(results) != 4 {
		t.Fatalf("应执行 4 条：%v", ex)
	}
	if r := results[1].(map[string]any); r["kind"] != "doc" || r["affected"].(float64) != 3 {
		t.Fatalf("_bulk 应为 doc 且影响 3 条：%v", r)
	}
	r2 := results[2].(map[string]any)
	if r2["kind"] != "rows" || r2["model"] != "document" || len(r2["rows"].([]any)) != 1 || r2["has_more"] == true {
		// 不是最后一条：主干把 has_more 标成 false
		t.Fatalf("搜索结果不对：%v", r2)
	}
	if r3 := results[3].(map[string]any); r3["kind"] != "text" || r3["text"] != "200 OK" {
		t.Fatalf("HEAD 结果不对：%v", r3)
	}
	ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "GET " + idx + "/_search\n{\"sort\": [{\"age\": \"asc\"}]}", "max_rows": 1})
	r := ex["results"].([]any)[0].(map[string]any)
	if r["has_more"] != true {
		t.Fatalf("首批 1 行应还有更多：%v", r)
	}
	fetch := owner.ok("POST", "/sessions/"+sid+"/fetch", map[string]any{"n": 10})
	if len(fetch["rows"].([]any)) != 2 || fetch["has_more"] != false {
		t.Fatalf("续取不对：%v", fetch)
	}
	doc := owner.ok("GET", "/sessions/"+sid+"/document?row=2", nil)["document"].(map[string]any)
	if doc["name"] != "carol" || doc["vip"].(map[string]any)["$json"] != true {
		t.Fatalf("整篇文档不对：%v", doc)
	}
	expl := owner.ok("POST", "/sessions/"+sid+"/explain", map[string]any{"text": "GET " + idx + "/_search"})
	if expl["format"] != "json" {
		t.Fatalf("执行计划不对：%v", expl)
	}
	ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "PUT _snapshot/repo\n{\"type\": \"fs\", \"settings\": {\"location\": \"/tmp\"}}"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "error" || !strings.Contains(r["error"].(string), "安全") {
		t.Fatalf("注册快照仓库应被拒绝：%v", r)
	}
	ex = owner.ok("POST", "/sessions/"+sid+"/execute", map[string]any{"text": "GET http://169.254.169.254/latest"})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "error" || !strings.Contains(r["error"].(string), "相对路径") {
		t.Fatalf("绝对地址应被拒绝：%v", r)
	}
	owner.ok("DELETE", "/sessions/"+sid, nil)

	// 查看者：只读会话拒绝写
	vs := viewer.ok("POST", base+"/sessions", map[string]any{"db": "_"})
	ex = viewer.ok("POST", "/sessions/"+vs["id"].(string)+"/execute", map[string]any{"text": "DELETE " + idx})
	if r := ex["results"].([]any)[0].(map[string]any); r["kind"] != "error" {
		t.Fatalf("查看者不能删索引：%v", r)
	}

	// 对象树
	nav := owner.ok("GET", base+"/nav", nil)
	if nodes := nav["nodes"].([]any); len(nodes) != 4 {
		t.Fatalf("根层应是四个分组：%v", nav)
	}
	nav = owner.ok("GET", base+"/nav?path="+url.QueryEscape(`["_","indexes"]`)+"&filter="+idx, nil)
	nodes := nav["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["ref"].(map[string]any)["table"] != idx {
		t.Fatalf("索引节点不对：%v", nav)
	}

	// 表格浏览、计数、编辑（冲突）、取完整值
	data := owner.ok("POST", base+"/data/query", map[string]any{"db": "_", "table": idx, "where": "age:>18", "order_by": "age:desc", "limit": 10})
	res := data["result"].(map[string]any)
	if len(res["rows"].([]any)) != 2 || res["editable"].(map[string]any)["ok"] != true || res["model"] != "document" {
		t.Fatalf("浏览结果不对：%v", res)
	}
	if v := viewer.ok("POST", base+"/data/query", map[string]any{"db": "_", "table": idx}); v["result"].(map[string]any)["editable"].(map[string]any)["ok"] != false {
		t.Fatal("查看者看到的表格不应可编辑")
	}
	if cnt := owner.ok("POST", base+"/data/count", map[string]any{"db": "_", "table": idx, "where": "age:<18"}); cnt["count"].(float64) != 1 {
		t.Fatalf("计数不对：%v", cnt)
	}
	alice := map[string]any{"_id": "1", "_index": idx}
	changes := []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "alice2", "addr": map[string]any{"$none": true}}, "old": map[string]any{"name": "alice"}},
		{"op": "insert", "values": map[string]any{"_id": "4", "name": "dave", "age": map[string]any{"$json": 20}}},
		{"op": "delete", "key": map[string]any{"_id": "2", "_index": idx}},
	}
	pv := owner.ok("POST", base+"/data/apply", map[string]any{"db": "_", "table": idx, "changes": changes, "dry_run": true})
	if len(pv["statements"].([]any)) != 3 {
		t.Fatalf("预览不对：%v", pv)
	}
	if code, _ := viewer.do("POST", base+"/data/apply", map[string]any{"db": "_", "table": idx, "changes": changes}); code != 403 {
		t.Fatalf("查看者提交应 403，实际 %d", code)
	}
	ap := owner.ok("POST", base+"/data/apply", map[string]any{"db": "_", "table": idx, "changes": changes})
	if ap["failed_at"].(float64) != -1 || ap["applied"].(float64) != 3 || ap["atomic"] != false {
		t.Fatalf("提交结果不对：%v", ap)
	}
	ap = owner.ok("POST", base+"/data/apply", map[string]any{"db": "_", "table": idx, "changes": []map[string]any{
		{"op": "update", "key": alice, "set": map[string]any{"name": "z"}, "old": map[string]any{"name": "alice"}}}})
	if ap["failed_at"].(float64) != 0 || !strings.Contains(ap["error"].(string), "已被别人修改") {
		t.Fatalf("旧值不符应报冲突：%v", ap)
	}
	cell := owner.ok("POST", base+"/data/cell", map[string]any{"db": "_", "table": idx, "column": "_source", "key": alice})
	if src, ok := cell["value"].(map[string]any)["$json"].(map[string]any); !ok || src["name"] != "alice2" || src["addr"] != nil {
		t.Fatalf("整篇 _source 不对：%v", cell)
	}

	// 结构、补全、设计器、对象动作
	ci := owner.ok("GET", base+"/databases/_/tables/"+idx, nil)
	if ci["kind"] != "index" || ci["mapping"] == nil {
		t.Fatalf("结构不对：%v", ci)
	}
	comp := owner.ok("GET", base+"/databases/_/completion", nil)
	if fields := comp["tables"].(map[string]any)[idx]; fields == nil || !strings.Contains(strings.Join(strs(fields), ","), "name") {
		t.Fatalf("补全不对：%v", comp["tables"].(map[string]any)[idx])
	}
	dz := owner.ok("POST", base+"/designer", map[string]any{"db": "_", "table": idx, "spec": map[string]any{"add_fields": map[string]any{"properties": map[string]any{"tag": map[string]any{"type": "keyword"}}}}})
	if len(dz["statements"].([]any)) != 1 || !strings.Contains(dz["statements"].([]any)[0].(string), "_mapping") {
		t.Fatalf("设计器预览不对：%v", dz)
	}
	if code, _ := viewer.do("POST", base+"/designer", map[string]any{"db": "_", "table": idx, "spec": map[string]any{}, "execute": true}); code != 403 {
		t.Fatalf("查看者执行设计应 403，实际 %d", code)
	}
	dz = owner.ok("POST", base+"/designer", map[string]any{"db": "_", "table": idx, "execute": true,
		"spec": map[string]any{"add_fields": map[string]any{"properties": map[string]any{"tag": map[string]any{"type": "keyword"}}}}})
	if dz["applied"].(float64) != 1 {
		t.Fatalf("设计器执行不对：%v", dz)
	}
	act := owner.ok("POST", base+"/actions", map[string]any{"action": "es_reindex", "db": "_", "table": idx, "params": map[string]any{"dest": idx + "-imp"}, "execute": true})
	if act["applied"].(float64) != 1 || act["result"].(map[string]any)["task"] == "" {
		t.Fatalf("reindex 的执行结果应带任务 ID：%v", act)
	}
	if code, _ := viewer.do("POST", base+"/actions", map[string]any{"action": "drop", "db": "_", "table": idx, "execute": true}); code != 403 {
		t.Fatalf("查看者删索引应 403，实际 %d", code)
	}
	if code, _ := owner.do("POST", base+"/actions", map[string]any{"action": "rename", "db": "_", "table": idx}); code != 400 {
		t.Fatalf("不支持的动作应 400，实际 %d", code)
	}

	// 监控与账号
	ms := owner.ok("GET", base+"/monitor", nil)
	if ms["generic"] != true || len(ms["sections"].([]any)) != 7 {
		t.Fatalf("监控分区不对：%v", ms)
	}
	if vms := viewer.ok("GET", base+"/monitor", nil); len(vms["sections"].([]any)) != 6 {
		t.Fatalf("查看者不应看到任务分区：%v", vms)
	}
	if md := owner.ok("GET", base+"/monitor/status", nil); md["data"].(map[string]any)["values"].(map[string]any)["docs_count"] == nil {
		t.Fatalf("状态取数不对：%v", md)
	}
	owner.ok("GET", base+"/monitor/processes", nil)
	if code, out := owner.do("GET", base+"/accounts", nil); secured && code != 200 || !secured && (code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "安全")) {
		t.Fatalf("账号接口不对：%d %v", code, out)
	}

	// 导出 NDJSON、导入 JSON
	exp := owner.ok("POST", base+"/export", map[string]any{"db": "_", "table": idx, "format": "ndjson", "order_by": "_doc"})
	code, body := owner.raw("GET", exp["url"].(string), nil, "")
	if code != 200 || strings.Count(string(body), "\n") != 3 || !strings.Contains(string(body), `"_id":"1"`) {
		t.Fatalf("NDJSON 导出不对：%d %s", code, body)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "docs.json")
	_, _ = fw.Write([]byte(`[{"_id": "x1", "name": "eve", "age": 22, "tags": ["a"]}, {"name": "frank", "age": 33}]`))
	_ = mw.Close()
	code, raw := owner.raw("POST", "/api/v1"+base+"/import/preview", &buf, mw.FormDataContentType())
	if code != 200 {
		t.Fatalf("导入预览失败：%d %s", code, raw)
	}
	var pvi map[string]any
	_ = json.Unmarshal(raw, &pvi)
	imp := owner.ok("POST", base+"/import/run", map[string]any{"import_id": pvi["import_id"], "db": "_", "table": idx})
	if imp["inserted"].(float64) != 2 {
		t.Fatalf("导入结果不对：%v", imp)
	}
	if cnt := owner.ok("POST", base+"/data/count", map[string]any{"db": "_", "table": idx, "where": "age:>20"}); cnt["count"].(float64) != 4 {
		t.Fatalf("导入后的数字应能比较：%v", cnt)
	}
}

func TestESTools(t *testing.T) {
	params, _ := firstTarget(t)
	f := aitest.New(t)
	ctx := context.Background()
	idx := rnd("lemi-ai")
	c, err := f.Conns.Create(ctx, f.WS, f.Owner.ID, &conns.Input{Name: "ES", Driver: "elasticsearch", Params: params, AILevel: conns.AIWriteAuto, AIAllow: []string{idx + "*"}})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.Conns.Open(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	s, err := conn.(driver.QueryConn).OpenSession(ctx, "seed", driver.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, stmt := range []string{"PUT " + idx + "\n{\"settings\": {\"number_of_replicas\": 0}}", "PUT " + idx + "-other-x\n{}",
		"POST _bulk?refresh=true\n{\"index\": {\"_index\": \"" + idx + "\"}}\n{\"name\": \"a\", \"n\": 1}\n{\"index\": {\"_index\": \"" + idx + "\"}}\n{\"name\": \"b\", \"n\": 2}"} {
		if _, err := s.Exec(ctx, stmt, nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	secret := rnd("lemi-secret")
	if _, err := s.Exec(ctx, "PUT "+secret+"\n{}", nil, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Exec(context.Background(), "DELETE "+idx+","+idx+"-other-x,"+secret, nil, 1)
	})
	env := f.Env(f.Owner)
	call := func(name string, args any) *tools.Result {
		tl, ok := tools.Default.Get(name)
		if !ok {
			t.Fatalf("没有工具 %s", name)
		}
		b, _ := json.Marshal(args)
		return tools.Default.Call(env, tl, b)
	}
	ok := func(r *tools.Result) *tools.Result {
		t.Helper()
		if r.IsError {
			t.Fatalf("工具出错：%s", r.Text)
		}
		return r
	}
	bad := func(r *tools.Result, contains string) {
		t.Helper()
		if !r.IsError && !strings.Contains(r.Text, contains) {
			t.Fatalf("应当出错（%s），实际：%s", contains, r.Text)
		}
		if contains != "" && !strings.Contains(r.Text, contains) {
			t.Fatalf("错误应包含 %q，实际：%s", contains, r.Text)
		}
	}
	if r := ok(call("list_connections", map[string]any{})); !strings.Contains(r.Text, "查询语言 es") {
		t.Fatalf("连接列表应给出查询语言：%s", r.Text)
	}
	if r := ok(call("list_databases", map[string]any{"connection_id": c.ID})); !strings.Contains(r.Text, "- _") {
		t.Fatalf("库应为 _：%s", r.Text)
	}
	r := ok(call("list_tables", map[string]any{"connection_id": c.ID, "db": "_"}))
	if !strings.Contains(r.Text, idx) || strings.Contains(r.Text, secret) {
		t.Fatalf("索引列表应按白名单过滤：%s", r.Text)
	}
	if r := ok(call("describe_tables", map[string]any{"connection_id": c.ID, "db": "_", "tables": []string{idx}})); !strings.Contains(r.Text, "name") {
		t.Fatalf("结构摘要不对：%s", r.Text)
	}
	if r := ok(call("run_query", map[string]any{"connection_id": c.ID, "db": "_", "query": "GET " + idx + "/_search\n{\"sort\": [{\"n\": \"asc\"}]}"})); !strings.Contains(r.Text, "共 2 行") {
		t.Fatalf("run_query 结果不对：%s", r.Text)
	}
	bad(call("run_query", map[string]any{"connection_id": c.ID, "db": "_", "query": "GET " + secret + "/_search"}), "白名单")
	bad(call("run_query", map[string]any{"connection_id": c.ID, "db": "_", "query": "GET _search"}), "白名单")
	bad(call("run_query", map[string]any{"connection_id": c.ID, "db": "_", "query": "DELETE " + idx}), "只读")
	if r := ok(call("explain_query", map[string]any{"connection_id": c.ID, "db": "_", "query": "GET " + idx + "/_search"})); !strings.Contains(r.Text, "profile") {
		t.Fatalf("执行计划不对：%s", r.Text)
	}
	// 写：增删改自动档的写文档自动执行；删除索引在任何档位都要确认
	if r := ok(call("execute_sql", map[string]any{"connection_id": c.ID, "db": "_", "query": "POST " + idx + "/_doc?refresh=true\n{\"name\": \"c\"}", "reason": "测试"})); r.IsError {
		t.Fatalf("写文档应自动执行：%s", r.Text)
	}
	var asked []*tools.ApprovalRequest
	env.Approve = func(ctx context.Context, req *tools.ApprovalRequest) error {
		asked = append(asked, req)
		return tools.ErrRejected
	}
	r = call("execute_sql", map[string]any{"connection_id": c.ID, "db": "_", "query": "DELETE " + idx + "-other-x", "reason": "清理"})
	if len(asked) != 1 || asked[0].Key != "" || asked[0].Language != "es" || !r.Rejected {
		t.Fatalf("删除索引应弹审批且没有记忆键：%+v %s", asked, r.Text)
	}
	r = call("execute_sql", map[string]any{"connection_id": c.ID, "db": "_", "query": "POST _reindex\n{\"source\": {\"remote\": {\"host\": \"http://x\"}, \"index\": \"" + idx + "\"}, \"dest\": {\"index\": \"" + idx + "-x\"}}", "reason": "x"})
	if !strings.Contains(r.Text, "出于安全原因") {
		t.Fatalf("远程 reindex 应拒绝：%s", r.Text)
	}
}
