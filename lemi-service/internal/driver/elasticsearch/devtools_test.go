package elasticsearch

import (
	"encoding/json"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// 与网页版共用的切分用例（lemi-console/src/drivers/elasticsearch/devtools.test.ts 读同一个文件）。
func TestSplitSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/devtools_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name       string   `json:"name"`
		Input      string   `json:"input"`
		Statements []string `json:"statements"`
		StartLines []int    `json:"startLines"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("用例太少：%d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := Split(c.Input)
			texts := []string{}
			lines := []int{}
			for _, s := range got {
				texts = append(texts, s.Text)
				lines = append(lines, s.StartLine)
				if c.Input[s.StartOffset:s.EndOffset] != s.Text {
					t.Fatalf("偏移不对：%q vs %q", c.Input[s.StartOffset:s.EndOffset], s.Text)
				}
			}
			want := c.Statements
			if want == nil {
				want = []string{}
			}
			if !reflect.DeepEqual(texts, want) {
				t.Fatalf("切分结果\n got %q\nwant %q", texts, want)
			}
			if c.StartLines != nil && !reflect.DeepEqual(lines, c.StartLines) {
				t.Fatalf("起始行 got %v want %v", lines, c.StartLines)
			}
		})
	}
	// 经 sqlsplit 的语言分派
	if n := len(sqlsplit.SplitLang(Language, "GET a\nGET b")); n != 2 {
		t.Fatalf("SplitLang 应切成 2 条：%d", n)
	}
}

func TestParseRequest(t *testing.T) {
	r, err := ParseRequest("get /logs-*/_search?q=a%20b&size=1 # 注释\n{\n  // 查询\n  \"query\": {\"match_all\": {}}, # 行尾注释\n  /* 块\n 注释 */ \"size\": 2\n}")
	if err != nil {
		t.Fatal(err)
	}
	if r.Method != "GET" || !reflect.DeepEqual(r.Path, []string{"logs-*", "_search"}) {
		t.Fatalf("请求行解析不对：%+v", r)
	}
	if v, _ := r.Param("q"); v != "a b" {
		t.Fatalf("查询参数解码不对：%q", v)
	}
	if string(r.Body) != `{"query":{"match_all":{}},"size":2}` {
		t.Fatalf("请求体不对：%s", r.Body)
	}
	// 三引号转 JSON 字符串，里面的 # 与 // 不是注释
	r, err = ParseRequest("POST _sql\n{\"query\": \"\"\"\nSELECT \"a\" FROM t # x\n// y\n\"\"\"}")
	if err != nil {
		t.Fatal(err)
	}
	var b struct{ Query string }
	json.Unmarshal(r.Body, &b)
	if b.Query != "\nSELECT \"a\" FROM t # x\n// y\n" {
		t.Fatalf("三引号转换不对：%q", b.Query)
	}
	// NDJSON：多行 JSON 压成一行一个，末尾补换行
	r, err = ParseRequest("POST _bulk\n{\"index\": {\"_index\": \"a\"}}\n{\n \"x\": 1\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !r.NDJSON || string(r.Body) != "{\"index\":{\"_index\":\"a\"}}\n{\"x\":1}\n" {
		t.Fatalf("NDJSON 不对：%q", r.Body)
	}
	if r, _ := ParseRequest("POST _msearch/template\n{}\n{}"); r == nil || !r.NDJSON {
		t.Fatal("_msearch/template 是 NDJSON")
	}
	// 数字保留原文
	r, _ = ParseRequest("PUT a/_doc/1\n{\"n\": 12345678901234567890, \"f\": 1.10}")
	if string(r.Body) != `{"n":12345678901234567890,"f":1.10}` {
		t.Fatalf("数字原文丢了：%s", r.Body)
	}
	// 没有路径
	if r, err := ParseRequest("GET"); err != nil || len(r.Path) != 0 {
		t.Fatalf("只有方法应为根路径：%v %v", r, err)
	}
	for _, bad := range []string{
		"{\"a\": 1}",                             // 没有请求行
		"FOO /x",                                 // 不认识的方法
		"GET /a b",                               // 请求行多余内容
		"POST a/_doc\n{bad json}",                // 请求体不是 JSON
		"POST a/_doc\n{}\n{}",                    // 普通接口两个 JSON
		"POST _sql\n{\"query\": \"\"\"SELECT 1}", // 三引号没闭合
	} {
		if _, err := ParseRequest(bad); err == nil {
			t.Fatalf("应报错：%q", bad)
		}
	}
}

// 路径注入：只能是相对路径，不能逃出连接配置的地址。
func TestPathSafety(t *testing.T) {
	bad := []string{
		"GET http://evil.example/_search",
		"GET https://evil.example",
		"GET //evil.example/_search",
		"GET /../_cluster/settings",
		"GET /a/../../b",
		"GET /%2e%2e/x",
		"GET /%2E%2E/x",
		"GET /a/%2e%2e%2fb",
		"GET /a/..%2fb",
		"GET /.",
		"GET a\\b",
		"GET a%5c..",
		"GET /a#frag",
		"GET /%0d%0aHost:%20evil",
		"GET /a%00b",
		"GET /a\x01",
		"GET /a?x=%zz",
		"GET /%zz",
	}
	for _, s := range bad {
		if _, err := ParseRequest(s); err == nil {
			t.Errorf("应拒绝：%q", s)
		}
	}
	// 能接受的写法，最终 URL 的主机与前缀不变
	n := &node{scheme: "https", host: "es.local:9200", prefix: "/es"}
	for in, want := range map[string]string{
		"GET _search":                          "https://es.local:9200/es/_search",
		"GET /logs-*,-old/_count":              "https://es.local:9200/es/logs-*,-old/_count",
		"GET @evil.example/_search":            "https://es.local:9200/es/@evil.example/_search",
		"GET %3Clogs-%7Bnow%2Fd%7D%3E/_search": "https://es.local:9200/es/%3Clogs-%7Bnow%2Fd%7D%3E/_search",
		"GET idx/_doc/a%2Fb":                   "https://es.local:9200/es/idx/_doc/a%2Fb",
		"GET idx/_doc/a%20b?routing=x%26y":     "https://es.local:9200/es/idx/_doc/a%20b?routing=x%26y",
	} {
		r, err := ParseRequest(in)
		if err != nil {
			t.Fatalf("%q：%v", in, err)
		}
		got := n.buildURL(r.Path, r.Values())
		if got != want {
			t.Fatalf("%q\n got %s\nwant %s", in, got, want)
		}
		u, err := url.Parse(got)
		if err != nil || u.Host != "es.local:9200" || !strings.HasPrefix(u.EscapedPath(), "/es/") {
			t.Fatalf("主机或前缀被改写：%s", got)
		}
	}
}

func TestParseHosts(t *testing.T) {
	ns, err := parseHosts("https://a:9201/es/\n b , http://c\nhttps://a:9201/es")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range ns {
		got = append(got, n.label())
	}
	if strings.Join(got, " ") != "https://a:9201/es http://b:9200 http://c:9200" {
		t.Fatalf("地址解析不对：%v", got)
	}
	for _, bad := range []string{"", "ftp://a", "http://u:p@a:9200", "http://a:99999", "http://a?x=1"} {
		if _, err := parseHosts(bad); err == nil {
			t.Fatalf("应拒绝地址 %q", bad)
		}
	}
	if h, p := (&Driver{}).HostPort(map[string]any{"hosts": "a\nb:9300"}); h != "http://a:9200,http://b:9300" || p != 0 {
		t.Fatalf("HostPort 不对：%s %d", h, p)
	}
}

type classCase struct {
	stmt      string
	kind      sqlclass.Kind
	tables    []string // nil 不检查
	complete  bool
	forbidden bool
	confirm   bool
	danger    bool
}

func TestClassify(t *testing.T) {
	R, D, M, A, O := sqlclass.Read, sqlclass.DML, sqlclass.DDL, sqlclass.Admin, sqlclass.Other
	cases := []classCase{
		{stmt: "GET _search", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "GET logs-*/_search", kind: R, tables: []string{"logs-*"}, complete: true},
		{stmt: "POST a,b/_search\n{}", kind: R, tables: []string{"a", "b"}, complete: true},
		{stmt: "POST _all/_count", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "GET a/_doc/1", kind: R, tables: []string{"a"}, complete: true},
		{stmt: "HEAD a", kind: R, tables: []string{"a"}, complete: true},
		{stmt: "GET _cat/indices?v", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "GET _cat/indices/logs-*", kind: R, tables: []string{"logs-*"}, complete: true},
		{stmt: "GET _cat/nodes", kind: R, tables: []string{}, complete: true},
		{stmt: "GET _cluster/health", kind: R, tables: []string{}, complete: true},
		{stmt: "GET _cluster/health?level=indices", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "GET _cluster/state", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "GET _nodes/stats", kind: R, tables: []string{}, complete: true},
		{stmt: "POST _mget\n{\"docs\": [{\"_index\": \"a\", \"_id\": \"1\"}]}", kind: R, tables: []string{"a"}, complete: true},
		{stmt: "POST _msearch\n{\"index\": \"a\"}\n{}\n{\"index\": \"b\"}\n{}", kind: R, tables: []string{"a", "b"}, complete: true},
		{stmt: "POST a/_pit?keep_alive=1m", kind: R, tables: []string{"a"}, complete: true},
		{stmt: "DELETE _pit\n{\"id\": \"x\"}", kind: R, complete: true},
		{stmt: "POST _search/scroll\n{\"scroll_id\": \"x\"}", kind: R, complete: true},
		{stmt: "DELETE _search/scroll\n{\"scroll_id\": \"x\"}", kind: R, complete: true},
		{stmt: "POST _sql\n{\"query\": \"SELECT a FROM \\\"logs-*\\\" WHERE b > 1\"}", kind: R, tables: []string{"logs-*"}, complete: true},
		{stmt: "POST _sql?format=txt\n{\"query\": \"SHOW TABLES\"}", kind: R, tables: []string{"*"}, complete: true},
		{stmt: "POST _sql\n{\"query\": \"SELECT * FROM (SELECT 1)\"}", kind: R, complete: false},
		{stmt: "POST _query\n{\"query\": \"FROM logs-*, metrics | LIMIT 10\"}", kind: R, tables: []string{"logs-*", "metrics"}, complete: true},
		{stmt: "POST _query\n{\"query\": \"ROW a = 1\"}", kind: R, tables: []string{}, complete: true},
		{stmt: "POST _plugins/_sql\n{\"query\": \"select * from books\"}", kind: R, tables: []string{"books"}, complete: true},
		{stmt: "POST _plugins/_sql\n{\"query\": \"DELETE FROM books\"}", kind: D, tables: []string{"books"}, complete: true},
		{stmt: "POST _opendistro/_sql\n{\"query\": \"select 1 from a\"}", kind: R, tables: []string{"a"}, complete: true},
		{stmt: "POST _security/user/_has_privileges\n{}", kind: R, complete: true},
		{stmt: "GET _security/user", kind: R, complete: true},
		{stmt: "PUT a/_doc/1\n{\"x\": 1}", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "POST a/_doc\n{\"x\": 1}", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "POST a/_update/1\n{\"doc\": {}}", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "DELETE a/_doc/1", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "PUT a/mytype/1\n{}", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "POST _bulk\n{\"index\": {\"_index\": \"a\"}}\n{}\n{\"delete\": {\"_index\": \"b\", \"_id\": \"1\"}}", kind: D, tables: []string{"a", "b"}, complete: true},
		{stmt: "POST _bulk\n{\"index\": {}}\n{}", kind: D, complete: false},
		{stmt: "POST c/_bulk\n{\"index\": {}}\n{}", kind: D, tables: []string{"c"}, complete: true},
		{stmt: "POST a/_update_by_query\n{\"query\": {\"term\": {\"x\": 1}}}", kind: D, tables: []string{"a"}, complete: true},
		{stmt: "POST a/_update_by_query", kind: D, danger: true, complete: true},
		{stmt: "POST a/_delete_by_query\n{\"query\": {\"term\": {\"x\": 1}}}", kind: D, danger: true, complete: true},
		{stmt: "POST a/_delete_by_query\n{\"query\": {\"match_all\": {}}}", kind: D, danger: true, confirm: true, complete: true},
		{stmt: "POST _reindex\n{\"source\": {\"index\": \"a\"}, \"dest\": {\"index\": \"b\"}}", kind: D, tables: []string{"a", "b"}, complete: true},
		{stmt: "POST _reindex\n{\"source\": {\"remote\": {\"host\": \"http://x:9200\"}, \"index\": \"a\"}, \"dest\": {\"index\": \"b\"}}", kind: D, forbidden: true},
		{stmt: "PUT a\n{\"settings\": {}}", kind: M, tables: []string{"a"}, complete: true},
		{stmt: "DELETE a", kind: M, tables: []string{"a"}, danger: true, confirm: true, complete: true},
		{stmt: "DELETE a*", kind: M, tables: []string{"a*"}, danger: true, confirm: true, complete: true},
		{stmt: "PUT a/_mapping\n{\"properties\": {}}", kind: M, tables: []string{"a"}, complete: true},
		{stmt: "PUT _settings\n{\"index.number_of_replicas\": 0}", kind: M, tables: []string{"*"}, danger: true, complete: true},
		{stmt: "POST _aliases\n{\"actions\": [{\"add\": {\"index\": \"a\", \"alias\": \"b\"}}]}", kind: M, tables: []string{"a", "b"}, complete: true},
		{stmt: "POST _aliases\n{\"actions\": [{\"remove_index\": {\"index\": \"a\"}}]}", kind: M, confirm: true, danger: true, complete: true},
		{stmt: "POST a/_close", kind: M, danger: true, complete: true},
		{stmt: "PUT _index_template/t\n{}", kind: M, complete: true},
		{stmt: "DELETE _data_stream/logs-x", kind: M, tables: []string{"logs-x"}, confirm: true, danger: true, complete: true},
		{stmt: "POST a/_refresh", kind: A, tables: []string{"a"}, complete: true},
		{stmt: "POST _tasks/n:1/_cancel", kind: A, complete: true},
		{stmt: "PUT _cluster/settings\n{\"persistent\": {}}", kind: A, confirm: true, danger: true, complete: true},
		{stmt: "POST _cluster/reroute\n{}", kind: A, confirm: true, complete: true},
		{stmt: "PUT _security/user/x\n{\"password\": \"y\"}", kind: A, confirm: true, danger: true, complete: true},
		{stmt: "POST _security/api_key\n{\"name\": \"k\"}", kind: A, confirm: true, complete: true},
		{stmt: "PUT _plugins/_security/api/internalusers/x\n{}", kind: A, confirm: true, complete: true},
		{stmt: "PATCH _plugins/_security/api/internalusers\n[]", kind: A, confirm: true, complete: true},
		{stmt: "PUT _xpack/security/user/x\n{}", kind: A, confirm: true, complete: true},
		{stmt: "POST _nodes/_shutdown", kind: A, forbidden: true},
		{stmt: "PUT _nodes/abc/shutdown\n{}", kind: A, forbidden: true},
		{stmt: "POST _cluster/nodes/_shutdown", kind: A, forbidden: true},
		{stmt: "PUT _snapshot/repo\n{\"type\": \"fs\", \"settings\": {\"location\": \"/\"}}", kind: A, forbidden: true},
		{stmt: "POST _snapshot/repo\n{}", kind: A, forbidden: true},
		{stmt: "PUT _snapshot/repo/snap1", kind: A, confirm: true, danger: true},
		{stmt: "POST _snapshot/repo/_verify", kind: A, danger: true},
		{stmt: "DELETE _snapshot/repo", kind: A, confirm: true, danger: true},
		{stmt: "DELETE a/_alias/b", kind: M, tables: []string{"a", "b"}, danger: true, complete: true},
		{stmt: "DELETE _index_template/t", kind: M, danger: true, complete: true},
		{stmt: "POST _security/_query/api_key\n{}", kind: R, complete: true},
		{stmt: "POST _security/_query/user\n{}", kind: R, complete: true},
		{stmt: "PUT _security/user/alice\n{\"password\": \"x\"}", kind: A, confirm: true, danger: true, complete: true},
		{stmt: "POST _snapshot/repo/snap1/_restore", kind: A, confirm: true, danger: true},
		{stmt: "DELETE _snapshot/repo/snap1", kind: A, confirm: true, danger: true},
		{stmt: "GET _snapshot/repo/_all", kind: R, complete: true},
		{stmt: "PUT _watcher/watch/w\n{}", kind: A, confirm: true, danger: true},
		{stmt: "POST _license\n{}", kind: A, confirm: true},
		{stmt: "PUT _ingest/pipeline/p\n{}", kind: M, complete: true},
		{stmt: "POST _ingest/pipeline/_simulate\n{}", kind: R, complete: true},
		{stmt: "POST _scripts/painless/_execute\n{}", kind: R, complete: true},
		{stmt: "PUT _search", kind: O, complete: false},
		{stmt: "POST _unknown_api/x", kind: O, complete: false},
		{stmt: "GET _unknown_api", kind: R, complete: false},
		{stmt: "GET %3Clogs-%7Bnow%2Fd%7D%3E/_search", kind: R, complete: false},
		{stmt: "not a request", kind: O, complete: false},
	}
	for _, c := range cases {
		got := Classify(c.stmt)
		name := strings.SplitN(c.stmt, "\n", 2)[0]
		if got.Kind != c.kind {
			t.Errorf("%s：类别 %s，应为 %s", name, got.Kind, c.kind)
		}
		if (got.Forbidden != "") != c.forbidden {
			t.Errorf("%s：禁止 %q", name, got.Forbidden)
		}
		if c.forbidden {
			continue
		}
		if (got.Confirm != "") != c.confirm {
			t.Errorf("%s：确认 %q", name, got.Confirm)
		}
		if c.danger && got.Dangerous == "" {
			t.Errorf("%s：应有危险提示", name)
		}
		if got.TablesComplete != c.complete {
			t.Errorf("%s：TablesComplete=%v", name, got.TablesComplete)
		}
		if c.tables != nil {
			var tabs []string
			for _, x := range got.Tables {
				tabs = append(tabs, x.Table)
			}
			if tabs == nil {
				tabs = []string{}
			}
			if !reflect.DeepEqual(tabs, c.tables) {
				t.Errorf("%s：表引用 %v，应为 %v", name, tabs, c.tables)
			}
		}
		if got.Kind == R && !got.ReturnsRows {
			t.Errorf("%s：只读请求应 ReturnsRows", name)
		}
	}
	// 经 sqlclass 的语言分派；关键字
	if k := sqlclass.ClassifyLang(Language, "GET _cat/indices").Keyword; k != "GET _CAT/INDICES" {
		t.Fatalf("关键字不对：%s", k)
	}
	if k := Classify("DELETE books").Keyword; k != "DELETE INDEX" {
		t.Fatalf("关键字不对：%s", k)
	}
	if k := Classify("POST _snapshot/r/s/_restore").Keyword; k != "POST _SNAPSHOT/_RESTORE" {
		t.Fatalf("关键字不对：%s", k)
	}
}
