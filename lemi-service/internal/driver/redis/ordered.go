package redis

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 保序的 JSON（docs/drivers/redis.md §8.2）：主干把请求解成 map，嵌套对象的字段顺序已经丢了；JSON 文档与 Stream 消息的
// 字段要按提交时的顺序写入，所以从这处修改的原始 JSON（driver.DataChange.Raw）里取原文。

var errNotObject = errors.New("消息字段必须是 JSON 对象，或者 [[字段, 值], …]")

// orderedChange 用修改的原始 JSON 把各个单元格里的 JSON 值（{"$json": X}、直接写的对象与数组）换成原文
// （json.RawMessage，去掉多余空白，字段顺序与数字写法和提交时一致），其余单元格不变。没有原始 JSON 时原样返回。
// 不改调用方的 map（主干之后还要记审计）。
func orderedChange(ch driver.DataChange) driver.DataChange {
	if len(ch.Raw) == 0 {
		return ch
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(ch.Raw, &top) != nil {
		return ch
	}
	fix := func(m map[string]any, section string) map[string]any {
		if len(m) == 0 || len(top[section]) == 0 {
			return m
		}
		var cells map[string]json.RawMessage
		if json.Unmarshal(top[section], &cells) != nil {
			return m
		}
		var out map[string]any
		for name, cell := range cells {
			if _, ok := m[name]; !ok {
				continue
			}
			payload := jsonPayload(cell)
			if payload == nil {
				continue
			}
			text, err := compactJSON(payload)
			if err != nil {
				continue
			}
			if out == nil {
				out = make(map[string]any, len(m))
				for k, v := range m {
					out[k] = v
				}
			}
			out[name] = map[string]any{"$json": json.RawMessage(text)}
		}
		if out == nil {
			return m
		}
		return out
	}
	ch.Key = fix(ch.Key, "key")
	ch.Set = fix(ch.Set, "set")
	ch.Old = fix(ch.Old, "old")
	ch.Values = fix(ch.Values, "values")
	ch.Args = fix(ch.Args, "args")
	return ch
}

// jsonPayload 一个单元格按 JSON 值写入时的原文：{"$json": X} 取 X；没有 $ 开头成员的对象、数组取原文（与 driver.DecodeWire
// 的宽松规则一致）；字符串、数字、$bin、$ext、$none 等其他写法返回 nil。
func jsonPayload(cell json.RawMessage) json.RawMessage {
	v := bytes.TrimSpace(cell)
	if len(v) == 0 {
		return nil
	}
	switch v[0] {
	case '[':
		return v
	case '{':
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			return nil
		}
		if x, ok := m["$json"]; ok && len(m) == 1 {
			return bytes.TrimSpace(x)
		}
		for k := range m {
			if strings.HasPrefix(k, "$") {
				return nil
			}
		}
		return v
	}
	return nil
}

// compactJSON 去掉 JSON 原文里多余的空白（字段顺序、数字写法、字符串内容都不变）。
func compactJSON(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return nil, errors.New("值必须是合法的 JSON")
	}
	return buf.Bytes(), nil
}

// rawPair 是 JSON 对象的一个成员（值为原文）。
type rawPair struct {
	k string
	v json.RawMessage
}

// orderedPairs 按原文顺序列出 JSON 对象的成员（同名的成员都保留，按出现顺序）。
func orderedPairs(obj []byte) ([]rawPair, error) {
	dec := json.NewDecoder(bytes.NewReader(obj))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errNotObject
	}
	var out []rawPair
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, errNotObject
		}
		k, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, errNotObject
		}
		out = append(out, rawPair{k, v})
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, errNotObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errNotObject
	}
	return out, nil
}

// orderedKeys JSON 对象成员名的原文顺序（不是对象时返回 nil）。
func orderedKeys(obj []byte) []string {
	pairs, err := orderedPairs(obj)
	if err != nil {
		return nil
	}
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.k
	}
	return out
}

// streamPairs Stream 消息字段的原文：JSON 对象（按成员顺序），或者 [[字段, 值], …]（同一字段可以出现多次）。
func streamPairs(text []byte) ([]rawPair, error) {
	text = bytes.TrimSpace(text)
	if len(text) > 0 && text[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(text, &items); err != nil {
			return nil, errNotObject
		}
		out := make([]rawPair, 0, len(items))
		for _, it := range items {
			var kv []json.RawMessage
			if err := json.Unmarshal(it, &kv); err != nil || len(kv) != 2 {
				return nil, errNotObject
			}
			k, err := fieldText(kv[0])
			if err != nil {
				return nil, errNotObject
			}
			out = append(out, rawPair{k, kv[1]})
		}
		return out, nil
	}
	return orderedPairs(text)
}

// fieldText 写进 Redis 的文本：JSON 字符串取内容，其他值写成紧凑的 JSON 原文；null 不允许。
func fieldText(v json.RawMessage) (string, error) {
	v = bytes.TrimSpace(v)
	switch {
	case len(v) == 0:
		return "", errNotObject
	case v[0] == '"':
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", err
		}
		return s, nil
	case string(v) == "null":
		return "", errNoNull
	}
	b, err := compactJSON(v)
	return string(b), err
}
