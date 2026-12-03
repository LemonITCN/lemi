package esapi

import (
	"crypto/sha256"
	"encoding/json"
	"math/rand/v2"
	"testing"
)

func TestCanonical(t *testing.T) {
	a := `{"b": [1, {"y": "é", "x": null}], "a": "<&>", "n": 1.10, "big": 12345678901234567890}`
	b := `{"n":1.10,"big":12345678901234567890,"a":"<&>","b":[1,{"x":null,"y":"é"}]}`
	ca, err := Canonical([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	cb, _ := Canonical([]byte(b))
	if string(ca) != string(cb) || string(ca) != `{"a":"<&>","b":[1,{"x":null,"y":"é"}],"big":12345678901234567890,"n":1.10}` {
		t.Fatalf("规范化不对：\n%s\n%s", ca, cb)
	}
	// 宽松比较：数字按 float64，浏览器丢了精度的大整数也算相同
	la, _ := CanonicalLoose([]byte(`{"n": 1.0, "big": 9007199254740993}`))
	lb, _ := CanonicalLoose([]byte(`{"big": 9007199254740992, "n": 1}`))
	if string(la) != string(lb) {
		t.Fatalf("宽松比较应相同：%s %s", la, lb)
	}
	if _, err := Canonical([]byte(`{bad`)); err == nil {
		t.Fatal("不合法的 JSON 应报错")
	}
}

func TestSumHashOrderIndependent(t *testing.T) {
	var docs [][32]byte
	for i := 0; i < 200; i++ {
		d, err := DocDigest(string(rune('a'+i%26))+string(rune(i)), "", []byte(`{"i":`+json.Number(string(rune('0'+i%10))).String()+`}`))
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, d)
	}
	var h1, h2 SumHash
	for _, d := range docs {
		h1.Add(d)
	}
	perm := rand.Perm(len(docs))
	for _, i := range perm {
		h2.Add(docs[i])
	}
	if h1.Hex() != h2.Hex() || h1.Count() != 200 || len(h1.Hex()) != 64 {
		t.Fatalf("顺序不同哈希应相同：%s %s", h1.Hex(), h2.Hex())
	}
	// 进位：全 ff 的两个摘要相加
	var ff [32]byte
	for i := range ff {
		ff[i] = 0xff
	}
	var h3 SumHash
	h3.Add(ff)
	h3.Add(ff)
	if h3.Hex() != "fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe" {
		t.Fatalf("进位不对：%s", h3.Hex())
	}
	// 摘要对 _id、路由、内容都敏感；空白与键顺序不敏感
	d1, _ := DocDigest("1", "", []byte(`{"a":1,"b":2}`))
	d2, _ := DocDigest("1", "", []byte(`{ "b": 2, "a": 1 }`))
	d3, _ := DocDigest("1", "r", []byte(`{"a":1,"b":2}`))
	d4, _ := DocDigest("2", "", []byte(`{"a":1,"b":2}`))
	if d1 != d2 || d1 == d3 || d1 == d4 {
		t.Fatal("摘要的敏感项不对")
	}
	if d, _ := DocDigest("x", "", nil); d == sha256.Sum256(nil) {
		t.Fatal("没有 _source 时也要算 _id")
	}
}

func TestParseVersionAndError(t *testing.T) {
	f := ParseVersion("", "8.17.4")
	if f.Distribution != Elasticsearch || f.Major != 8 || f.Minor != 17 || !f.HasPIT() || !f.HasShardDoc() || f.Product() != "Elasticsearch" {
		t.Fatalf("版本解析不对：%+v", f)
	}
	if f := ParseVersion(Elasticsearch, "7.11.2"); !f.HasPIT() || f.HasShardDoc() {
		t.Fatalf("7.11 有 PIT 没有 _shard_doc：%+v", f)
	}
	if f := ParseVersion(OpenSearch, "2.3.0"); f.HasPIT() || !f.OpenSearch() {
		t.Fatalf("OpenSearch 2.3 没有 PIT：%+v", f)
	}
	if f := ParseVersion(OpenSearch, "2.11.0-SNAPSHOT"); !f.HasPIT() || f.Minor != 11 || f.HasShardDoc() || len(f.Tiebreak()) != 2 || f.DataStreamQuery("all") != nil {
		t.Fatalf("OpenSearch 2.11：有 PIT，没有 _shard_doc（平局字段用 _index + _id），_data_stream 不带 expand_wildcards：%+v", f)
	}
	if f := ParseVersion(Elasticsearch, "8.0.0"); len(f.Tiebreak()) != 1 || f.DataStreamQuery("all")["expand_wildcards"] != "all" {
		t.Fatal("ES 8 用 _shard_doc，_data_stream 带 expand_wildcards")
	}
	e := ParseError(404, []byte(`{"error":{"root_cause":[{"type":"index_not_found_exception","reason":"no such index [x]"}],"type":"index_not_found_exception","reason":"no such index [x]"},"status":404}`))
	if e.Error() != "[404] index_not_found_exception: no such index [x]" || !IsType(e, "index_not_found_exception") || !IsStatus(e, 404) {
		t.Fatalf("错误解析不对：%s", e.Error())
	}
	e = ParseError(400, []byte(`{"error":{"type":"search_phase_execution_exception","reason":"all shards failed","root_cause":[{"type":"query_shard_exception","reason":"bad query"}]}}`))
	if e.Error() != "[400] search_phase_execution_exception: all shards failed（query_shard_exception: bad query）" {
		t.Fatalf("根因没有带上：%s", e.Error())
	}
	if e := ParseError(403, []byte(`{"status":"FORBIDDEN","message":"no permissions"}`)); e.Reason != "no permissions" {
		t.Fatalf("OpenSearch 安全插件的错误：%+v", e)
	}
	if e := ParseError(502, []byte("Bad Gateway")); e.Error() != "[502] Bad Gateway" {
		t.Fatalf("非 JSON 的错误：%s", e.Error())
	}
}

func TestObjectOrder(t *testing.T) {
	fs, err := Object([]byte(`{"z": 1, "a": {"x": [1,2]}, "m": "s", "z": 2}`))
	if err != nil || len(fs) != 3 || fs[0].Key != "z" || string(fs[0].Value) != "2" || fs[1].Key != "a" || fs[2].Key != "m" {
		t.Fatalf("有序解析不对：%+v %v", fs, err)
	}
	if _, err := Object([]byte(`[1]`)); err == nil {
		t.Fatal("数组不是对象")
	}
	for raw, k := range map[string]string{`{}`: "object", `[]`: "array", ` "s"`: "string", `-1`: "number", `true`: "bool", `null`: "null", ``: ""} {
		if Kind([]byte(raw)) != k {
			t.Fatalf("Kind(%q) 应为 %s", raw, k)
		}
	}
}
