package driver

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 单元格扩展编码（docs/drivers.md §4），在 spec §8.5 的字符串数字、null、$bin、$trunc 之外：
//
//	{"$json": <任意 JSON>}             嵌套对象 / 数组（Mongo 子文档、ES _source 里的对象）
//	{"$ext": "ObjectId", "v": "..."}   BSON 特殊类型，v 是 MongoDB Extended JSON v2 relaxed 的文本形式；编辑时原样带回表示类型不变
//	{"$none": true}                    文档没有这个字段（与 null 区分）
//
// 前端提交修改时还会出现 {"$default": true}（关系库的 DEFAULT）与 {"$hex": "..."}（十六进制写二进制）。

// BSON 等特殊类型名（ExtValue.Type）。
const (
	ExtObjectID   = "ObjectId"
	ExtDate       = "Date"
	ExtDecimal128 = "Decimal128"
	ExtInt64      = "Int64"
	ExtInt32      = "Int32"
	ExtDouble     = "Double"
	ExtTimestamp  = "Timestamp"
	ExtBinary     = "Binary"
	ExtUUID       = "UUID"
	ExtRegex      = "Regex"
	ExtMinKey     = "MinKey"
	ExtMaxKey     = "MaxKey"
	ExtCode       = "Code"
)

// JSONValue 是嵌套对象或数组：{"$json": V}。
type JSONValue struct {
	V any `json:"$json"`
}

// ExtValue 是特殊类型：{"$ext": Type, "v": V}。
type ExtValue struct {
	Type string `json:"$ext"`
	V    string `json:"v"`
}

// NoneValue 表示文档没有这个字段：{"$none": true}。用 None。
type NoneValue struct {
	None bool `json:"$none"`
}

// None 是「没有这个字段」。
var None = NoneValue{None: true}

// DefaultValue 是前端提交的「置为默认值」：{"$default": true}（只有关系库用）。
type DefaultValue struct{}

// EncodeJSON 把嵌套对象 / 数组编码为 $json；序列化后超过 limit（0 = 64 KB）时改为 $trunc（截断的 JSON 文本，值面板按需取完整值）。
// v 应是 encoding/json 能序列化的值（map[string]any、[]any、驱动自己的有序结构等）。
func EncodeJSON(v any, limit int) any {
	if limit <= 0 {
		limit = MaxCellBytes
	}
	b, err := json.Marshal(v)
	if err != nil {
		return encodeText(fmt.Sprint(v), limit)
	}
	if len(b) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(b[cut]) {
			cut--
		}
		return TruncValue{Text: string(b[:cut]), Len: len(b)}
	}
	return JSONValue{V: json.RawMessage(b)}
}

// EncodeExt 编码一个特殊类型的值。
func EncodeExt(typ, text string) ExtValue { return ExtValue{Type: typ, V: text} }

// DecodeWire 把前端传回的单元格值（JSON 解码后的 any）解析成类型明确的值，供驱动生成命令：
//
//	nil → nil；字符串 → string；数字 → 文本形式的 string；布尔 → bool；
//	{"$bin": base64} 与 {"$hex": 十六进制} → []byte；{"$json": v} → JSONValue（V 为 JSON 解码后的值）；
//	{"$ext": 类型, "v": 文本} → ExtValue；{"$none": true} → NoneValue；{"$default": true} → DefaultValue。
//
// 其他对象或数组按 JSONValue 处理（宽松接受前端直接传的嵌套值）。$trunc 不能写回（截断的值），返回错误。
func DecodeWire(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return x, nil
	case bool:
		return x, nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case json.Number:
		return x.String(), nil
	case []any:
		return JSONValue{V: x}, nil
	case map[string]any:
		if b, ok := x["$bin"].(string); ok {
			raw, err := base64.StdEncoding.DecodeString(b)
			if err != nil {
				return nil, errors.New("二进制值格式不正确")
			}
			return raw, nil
		}
		if h, ok := x["$hex"].(string); ok {
			raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(h, "0x"), "0X"))
			if err != nil {
				return nil, errors.New("十六进制值格式不正确")
			}
			return raw, nil
		}
		if jv, ok := x["$json"]; ok && len(x) == 1 {
			return JSONValue{V: jv}, nil
		}
		if t, ok := x["$ext"].(string); ok {
			s, _ := x["v"].(string)
			if f, isNum := x["v"].(float64); isNum {
				s = strconv.FormatFloat(f, 'f', -1, 64)
			}
			if n, isNum := x["v"].(json.Number); isNum {
				s = n.String()
			}
			return ExtValue{Type: t, V: s}, nil
		}
		if b, ok := x["$none"].(bool); ok && b {
			return None, nil
		}
		if b, ok := x["$default"].(bool); ok && b {
			return DefaultValue{}, nil
		}
		if _, ok := x["$trunc"]; ok {
			return nil, errors.New("被截断的值不能直接写回，请先在值面板里加载完整值")
		}
		return JSONValue{V: x}, nil
	}
	return nil, errors.New("不支持的单元格值")
}

// IsNone 单元格是否「没有这个字段」（含从 JSON 读回的 map 形式）。
func IsNone(v any) bool {
	switch x := v.(type) {
	case NoneValue:
		return x.None
	case map[string]any:
		b, ok := x["$none"].(bool)
		return ok && b
	}
	return false
}

// CellText 把编码后的单元格转成纯文本（给智能体看、导出 CSV 用）：NULL、0x 二进制说明、截断说明、
// $json 为紧凑 JSON、$ext 为 类型("文本")、$none 为空串。也接受从 JSON 读回来的 map 形式。
func CellText(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return x
	case BinValue:
		return "0x(" + strconv.Itoa(x.Len) + " 字节二进制)"
	case TruncValue:
		return x.Text + "…（共 " + strconv.Itoa(x.Len) + " 字节，已截断）"
	case JSONValue:
		b, _ := json.Marshal(x.V)
		return string(b)
	case ExtValue:
		return extText(x.Type, x.V)
	case NoneValue:
		return ""
	case map[string]any:
		if jv, ok := x["$json"]; ok {
			b, _ := json.Marshal(jv)
			return string(b)
		}
		if t, ok := x["$ext"].(string); ok {
			s, _ := x["v"].(string)
			return extText(t, s)
		}
		if IsNone(x) {
			return ""
		}
		if l, ok := x["len"].(float64); ok {
			if t, ok := x["$trunc"].(string); ok {
				return t + "…（共 " + strconv.Itoa(int(l)) + " 字节，已截断）"
			}
			if _, ok := x["$bin"]; ok {
				return "0x(" + strconv.Itoa(int(l)) + " 字节二进制)"
			}
		}
	}
	return ""
}

func extText(typ, v string) string {
	switch typ {
	case ExtMinKey, ExtMaxKey:
		return typ + "()"
	case ExtInt32, ExtInt64, ExtDouble, ExtDecimal128:
		return v
	}
	return typ + "(" + strconv.Quote(v) + ")"
}

// PlainJSON 把编码后的单元格还原成普通 JSON 值（导出 JSON / NDJSON 用）：$json 展开，$ext 按
// Extended JSON relaxed 写成 {"$oid": …}、{"$date": …} 等，$bin 写成 {"$binary": {"base64", "subType": "00"}}，
// 数值文本保持字符串（防精度丢失）；$none 返回 ok=false（导出时省略该字段）。
func PlainJSON(v any) (out any, ok bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case string:
		return x, true
	case BinValue:
		return map[string]any{"$binary": map[string]any{"base64": x.B64, "subType": "00"}}, true
	case TruncValue:
		return x.Text, true
	case JSONValue:
		return x.V, true
	case ExtValue:
		return ExtJSON(x.Type, x.V), true
	case NoneValue:
		return nil, false
	case map[string]any:
		if jv, has := x["$json"]; has {
			return jv, true
		}
		if t, has := x["$ext"].(string); has {
			s, _ := x["v"].(string)
			return ExtJSON(t, s), true
		}
		if IsNone(x) {
			return nil, false
		}
		if t, has := x["$trunc"].(string); has {
			return t, true
		}
		if b, has := x["$bin"].(string); has {
			return map[string]any{"$binary": map[string]any{"base64": b, "subType": "00"}}, true
		}
		return x, true
	}
	return v, true
}

// ExtJSON 把特殊类型写成 MongoDB Extended JSON v2（relaxed）的对象形式。
func ExtJSON(typ, v string) any {
	switch typ {
	case ExtObjectID:
		return map[string]any{"$oid": v}
	case ExtDate:
		return map[string]any{"$date": v}
	case ExtDecimal128:
		return map[string]any{"$numberDecimal": v}
	case ExtInt64:
		return map[string]any{"$numberLong": v}
	case ExtInt32:
		return map[string]any{"$numberInt": v}
	case ExtDouble:
		return map[string]any{"$numberDouble": v}
	case ExtMinKey:
		return map[string]any{"$minKey": 1}
	case ExtMaxKey:
		return map[string]any{"$maxKey": 1}
	case ExtCode:
		return map[string]any{"$code": v}
	case ExtUUID:
		return map[string]any{"$uuid": v}
	}
	// Timestamp、Binary、Regex 等的 v 本身就是 Extended JSON 文本
	var raw any
	if json.Unmarshal([]byte(v), &raw) == nil {
		return raw
	}
	return map[string]any{"$" + strings.ToLower(typ[:1]) + typ[1:]: v}
}
