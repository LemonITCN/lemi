package redis

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 保序的 JSON（docs/drivers/redis.md §8.2）：主干解出来的 map 已经没有字段顺序，驱动从修改的原始 JSON 里取原文。

// change 模拟主干：同一段 JSON 既解成 map（数字为 json.Number），又原样放进 Raw。
func change(t *testing.T, text string) driver.DataChange {
	t.Helper()
	var ch driver.DataChange
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&ch); err != nil {
		t.Fatal(err)
	}
	ch.Raw = json.RawMessage(text)
	return ch
}

func argsText(cmds []applyCmd) []string {
	var out []string
	for _, c := range cmds {
		out = append(out, c.text)
	}
	return out
}

func TestOrderedJSONDocument(t *testing.T) {
	c := &Conn{}
	meta := &serverMeta{Major: 8}
	doc := `{"zeta": 1, "alpha": {"y": 2, "x": [3, {"b": 1, "a": 2}]}, "mid": 1.50, "html": "<a&b>"}`
	want := `{"zeta":1,"alpha":{"y":2,"x":[3,{"b":1,"a":2}]},"mid":1.50,"html":"<a&b>"}`
	// 通用 update：set.json 为 $json
	ch := change(t, `{"op": "update", "key": {}, "set": {"json": {"$json": `+doc+`}}}`)
	before := ch.Set["json"]
	cp, err := c.compileChange(ch, "doc", "ReJSON-RL", "", meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(cp.cmds[0].args[3].([]byte)); got != want {
		t.Fatalf("JSON 文档应按提交时的字段顺序写入：%s", got)
	}
	if _, ok := before.(map[string]any)["$json"].(map[string]any); !ok || ch.Set["json"].(map[string]any)["$json"] == nil {
		t.Fatal("不应改动调用方的 map")
	}
	// 扩展操作 json_set（直接写的对象，不带 $json）
	ch = change(t, `{"op": "json_set", "args": {"path": "$", "value": `+doc+`}}`)
	cp, err = c.compileChange(ch, "doc", "ReJSON-RL", "", meta)
	if err != nil || string(cp.cmds[0].args[3].([]byte)) != want {
		t.Fatalf("json_set 应保序：%v %v", err, argsText(cp.cmds))
	}
	// JSON 文本字符串也按原文
	ch = change(t, `{"op": "update", "set": {"json": "{\"b\": 1,\n \"a\": 2}"}}`)
	cp, err = c.compileChange(ch, "doc", "ReJSON-RL", "", meta)
	if err != nil || string(cp.cmds[0].args[3].([]byte)) != `{"b":1,"a":2}` {
		t.Fatalf("JSON 文本应原样（只去掉空白）：%v %v", err, argsText(cp.cmds))
	}
	// 没有原文（导入等内部调用）：仍能写，只是字段按名称排序
	ch = change(t, `{"op": "update", "set": {"json": {"$json": {"b": 1, "a": 2}}}}`)
	ch.Raw = nil
	cp, err = c.compileChange(ch, "doc", "ReJSON-RL", "", meta)
	if err != nil || string(cp.cmds[0].args[3].([]byte)) != `{"a":2,"b":1}` {
		t.Fatalf("没有原文时按解码后的值写：%v %v", err, argsText(cp.cmds))
	}
	if _, err := c.compileChange(change(t, `{"op": "update", "set": {"json": "{bad"}}`), "doc", "ReJSON-RL", "", meta); err == nil {
		t.Fatal("不合法的 JSON 应报错")
	}
}

func TestOrderedStreamFields(t *testing.T) {
	c := &Conn{}
	meta := &serverMeta{Major: 7}
	cases := []struct{ name, text, want string }{
		{"xadd 对象", `{"op": "xadd", "args": {"id": "*", "fields": {"zeta": "1", "10": "x", "2": "y", "alpha": {"k": [1, 2]}, "n": 1.50}}}`,
			`XADD s * zeta 1 10 x 2 y alpha "{\"k\":[1,2]}" n 1.50`},
		{"xadd $json", `{"op": "xadd", "args": {"fields": {"$json": {"b": "1", "a": "2"}}}}`, `XADD s * b 1 a 2`},
		{"xadd 字段对（可重复）", `{"op": "xadd", "args": {"fields": [["b", "1"], ["a", "2"], ["b", "3"]]}}`, `XADD s * b 1 a 2 b 3`},
		{"xadd JSON 文本", `{"op": "xadd", "args": {"fields": "{\"b\": \"1\", \"a\": \"2\"}"}}`, `XADD s * b 1 a 2`},
		{"通用 insert 的 fields", `{"op": "insert", "values": {"id": "", "fields": {"$json": {"b": "1", "a": "2"}}}}`, `XADD s * b 1 a 2`},
		{"通用 insert 的其余列", `{"op": "insert", "values": {"z": "1", "id": "9-1", "a": "2"}}`, `XADD s 9-1 z 1 a 2`},
	}
	for _, tc := range cases {
		cp, err := c.compileChange(change(t, tc.text), "s", "stream", "", meta)
		if err != nil {
			t.Fatalf("%s：%v", tc.name, err)
		}
		if got := cp.cmds[0].text; got != tc.want {
			t.Fatalf("%s：%s，应为 %s", tc.name, got, tc.want)
		}
	}
	// 没有原文：按字段名排序（保持以前的行为，结果确定）
	ch := change(t, `{"op": "xadd", "args": {"fields": {"b": "1", "a": "2"}}}`)
	ch.Raw = nil
	if cp, err := c.compileChange(ch, "s", "stream", "", meta); err != nil || cp.cmds[0].text != `XADD s * a 2 b 1` {
		t.Fatalf("没有原文时按字段名排序：%v %v", err, argsText(cp.cmds))
	}
	for _, bad := range []string{
		`{"op": "xadd", "args": {"fields": {}}}`,
		`{"op": "xadd", "args": {"fields": {"a": null}}}`,
		`{"op": "xadd", "args": {"fields": [["a"]]}}`,
		`{"op": "xadd", "args": {"fields": "not json"}}`,
	} {
		if _, err := c.compileChange(change(t, bad), "s", "stream", "", meta); err == nil {
			t.Fatalf("应报错：%s", bad)
		}
	}
}

func TestOrderedNewKey(t *testing.T) {
	args, err := newKeyArgs("stream", []byte("s"), `{"zeta": "1", "10": "x", "alpha": 2}`)
	if err != nil || cmdText(args) != `XADD s * zeta 1 10 x alpha 2` {
		t.Fatalf("新建 Stream 的字段应按写的顺序：%v %s", err, cmdText(args))
	}
	args, err = newKeyArgs("hash", []byte("h"), `{"b": "1", "a": "2"}`)
	if err != nil || cmdText(args) != `HSET h b 1 a 2` {
		t.Fatalf("新建 hash 的字段应按写的顺序：%v %s", err, cmdText(args))
	}
	args, err = newKeyArgs("hash", []byte("h"), "b 1\na 2")
	if err != nil || cmdText(args) != `HSET h b 1 a 2` {
		t.Fatalf("每行「字段 值」：%v %s", err, cmdText(args))
	}
	args, err = newKeyArgs("ReJSON-RL", []byte("j"), `{"b": 1, "a": 2}`)
	if err != nil || cmdText(args) != `JSON.SET j $ "{\"b\": 1, \"a\": 2}" NX` {
		t.Fatalf("新建 JSON 文档应原样：%v %s", err, cmdText(args))
	}
}

func TestOrderedPairsParse(t *testing.T) {
	ps, err := orderedPairs([]byte(` {"b": 1, "a": {"y": 1, "x": 2}, "b": "dup"} `))
	if err != nil || len(ps) != 3 || ps[0].k != "b" || ps[1].k != "a" || string(ps[1].v) != `{"y": 1, "x": 2}` || ps[2].k != "b" {
		t.Fatalf("成员顺序与重名：%v %+v", err, ps)
	}
	for _, bad := range []string{`[1]`, `{"a": 1`, `{"a": 1} x`, `"s"`, ``} {
		if _, err := orderedPairs([]byte(bad)); err == nil {
			t.Fatalf("应报错：%q", bad)
		}
	}
	if p := jsonPayload(json.RawMessage(`{"$bin": "AA=="}`)); p != nil {
		t.Fatal("$bin 不是 JSON 值")
	}
	if p := jsonPayload(json.RawMessage(`{"$json": "s"}`)); string(p) != `"s"` {
		t.Fatalf("$json 的字符串：%s", p)
	}
	if p := jsonPayload(json.RawMessage(`"plain"`)); p != nil {
		t.Fatal("字符串单元格按原来的方式解析")
	}
}
