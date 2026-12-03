package lang

import "testing"

// 网页版 lemi-console/src/drivers/elasticsearch/devtools.test.ts「格式化」的用例逐条搬过来。
func TestFormatESLikeWeb(t *testing.T) {
	req := func(in, want string) {
		t.Helper()
		if got := esFormatRequest(in, "  "); got != want {
			t.Errorf("formatRequest(%q)\n得到 %q\n期望 %q", in, got, want)
		}
	}
	// JSON 体缩进 2 格，请求行原样，数字保留原文
	req("GET logs/_search # 全部\n{\"query\":{\"match_all\":{}},\"size\":10,\"n\":9007199254740993,\"f\":1.50}",
		"GET logs/_search # 全部\n{\n  \"query\": {\n    \"match_all\": {}\n  },\n  \"size\": 10,\n  \"n\": 9007199254740993,\n  \"f\": 1.50\n}")
	req("POST x/_doc\n{\"tags\": [\"a\", \"b\"], \"e\": [], \"s\": \"a\\\"b\"}",
		"POST x/_doc\n{\n  \"tags\": [\n    \"a\",\n    \"b\"\n  ],\n  \"e\": [],\n  \"s\": \"a\\\"b\"\n}")
	// NDJSON 接口每个 JSON 一行
	req("POST _bulk\n{ \"index\" : { \"_index\" : \"a\" } }\n{\n  \"x\": 1\n}", "POST _bulk\n{\"index\":{\"_index\":\"a\"}}\n{\"x\":1}")
	req("GET _msearch\n{}\n{\"query\": {\"match_all\": {}}}", "GET _msearch\n{}\n{\"query\":{\"match_all\":{}}}")
	// 有注释、三引号、不合法 JSON 或多个值时原样
	for _, s := range []string{"GET a/_search\n{\n  // 注释\n  \"size\": 1\n}", "GET a/_search\n{\"size\": 1 # x\n}", "POST _sql\n{\"query\": \"\"\"SELECT 1\"\"\"}",
		"GET a/_search\n{\"size\": }", "GET a/_search\n{} {}", "GET a/_search\n{\"a\": 01}", "GET _search"} {
		req(s, s)
	}
	// 整段：只替换请求，注释与空行不动；方法名不改大小写；请求之间不插空行
	whole := func(in, want string) {
		t.Helper()
		if got, err := Format("es", in, FormatOptions{}); err != nil || got != want {
			t.Errorf("formatES(%q)\n得到 %q\n期望 %q", in, got, want)
		}
	}
	whole("# 头\nGET a/_search\n{\"size\":1}\n\n# 中间\nPOST b/_doc\n{\"x\":1}\n", "# 头\nGET a/_search\n{\n  \"size\": 1\n}\n\n# 中间\nPOST b/_doc\n{\n  \"x\": 1\n}\n")
	whole("GET a\r\n{\"x\":1}", "GET a\r\n{\r\n  \"x\": 1\r\n}")
	whole("get a/_search\n{\"size\":1}\nPOST b/_doc\n{\"x\":1}", "get a/_search\n{\n  \"size\": 1\n}\nPOST b/_doc\n{\n  \"x\": 1\n}")
	// CRLF 的 NDJSON：每行之间是一个 CRLF（网页版这里会多出一个 \r，引擎按正确的写）
	whole("POST _bulk\r\n{ \"index\": {} }\r\n{ \"x\": 1 }", "POST _bulk\r\n{\"index\":{}}\r\n{\"x\":1}")
	// 注释检测不受字符串影响
	if esHasComment(`{"url": "http://x#y"}`) || !esHasComment(`{"a": 1} // x`) || !esHasComment(`{"a": /* x */ 1}`) {
		t.Fatal("注释检测")
	}
}
