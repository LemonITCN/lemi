package esapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
)

// Field 是 JSON 对象里的一个成员（保持原来的顺序）。
type Field struct {
	Key   string
	Value json.RawMessage
}

// Object 按原顺序解析一个 JSON 对象的顶层成员（值保留原文）。不是对象时返回错误；重复的键保留最后一个的位置与值。
func Object(raw []byte) ([]Field, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, errors.New("不是 JSON 对象")
	}
	var out []Field
	idx := map[string]int{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if i, ok := idx[k]; ok {
			out[i].Value = v
			continue
		}
		idx[k] = len(out)
		out = append(out, Field{Key: k, Value: v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

// Kind 是 JSON 值的类型：object | array | string | number | bool | null（空或不合法时为空串）。
func Kind(raw []byte) string {
	for _, c := range raw {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return "object"
		case '[':
			return "array"
		case '"':
			return "string"
		case 't', 'f':
			return "bool"
		case 'n':
			return "null"
		default:
			if c == '-' || (c >= '0' && c <= '9') {
				return "number"
			}
			return ""
		}
	}
	return ""
}

// Canonical 把 JSON 规范化：对象的键按字节序排序、紧凑、字符串重新编码（不转义 HTML 字符），数字保留原文。
// 用于内容哈希：同一份文档不管空白、键的顺序、转义写法如何，结果都相同。
func Canonical(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := writeCanonical(&b, v, false); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// CanonicalLoose 与 Canonical 相同，只是数字按 float64 的最短表示写出（1.0 与 1、超过 2^53 的整数在 float64 精度内视为相同）。
// 用于比较界面传回的旧值与服务器上的当前值（浏览器解析 JSON 会丢掉大整数的精度）。
func CanonicalLoose(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := writeCanonical(&b, v, true); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeCanonical(b *bytes.Buffer, v any, loose bool) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		if loose {
			if f, err := strconv.ParseFloat(string(x), 64); err == nil && !math.IsInf(f, 0) {
				b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
				return nil
			}
		}
		b.WriteString(string(x))
	case string:
		writeString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, e, loose); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k)
			b.WriteByte(':')
			if err := writeCanonical(b, x[k], loose); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return errors.New("不支持的 JSON 值")
	}
	return nil
}

func writeString(b *bytes.Buffer, s string) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
}

// templateManaged 是 ES 9 在读模板时附带、写回时不接受的系统属性。
var templateManaged = map[string]bool{"created_date": true, "created_date_millis": true, "modified_date": true, "modified_date_millis": true}

// CleanTemplate 去掉模板定义顶层的系统属性（ES 9 读出来带 created_date_millis 等，原样 PUT 回去会被拒绝）。不是对象时原样返回。
func CleanTemplate(raw json.RawMessage) json.RawMessage {
	fs, err := Object(raw)
	if err != nil {
		return raw
	}
	drop := false
	for _, f := range fs {
		drop = drop || templateManaged[f.Key]
	}
	if !drop {
		return raw
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, f := range fs {
		if templateManaged[f.Key] {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		k, _ := Marshal(f.Key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.Value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// Marshal 序列化（不转义 HTML 字符 < > &，与 ES 保存的原文一致）。
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// MustMarshal 序列化，失败时返回 null（只用于驱动自己构造的值）。
func MustMarshal(v any) []byte {
	b, err := Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

// Compact 去掉 JSON 里的空白（保留数字与字符串原文）。
func Compact(raw []byte) ([]byte, error) {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Str 从解码后的值取字符串（数字、布尔转成文本）。
func Str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := Marshal(v)
	return string(b)
}

// Int 从解码后的值取整数（字符串、json.Number 都接受）。
func Int(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return int64(f)
		}
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

// Float 从解码后的值取浮点数。
func Float(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return 0
}

// M 取嵌套对象：M(v, "a", "b") = v["a"]["b"]（不是对象时返回 nil）。
func M(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// Obj 取对象（不是对象时返回空对象）。
func Obj(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// Arr 取数组（不是数组时返回空）。
func Arr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}
