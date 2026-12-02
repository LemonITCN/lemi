// Package grid 是表格工具（docs/desktop.md §8.9）：复制为多种格式、解析粘贴、单元格编码与文本互转、组装变更集。
// 规则与网页版 lemi-console/src/modules/grid/model.ts、ValueEditor.vue、src/lib/sql.ts 逐条对齐，三端界面不重复实现。
//
// 单元格编码（spec §8.5 与 docs/drivers.md §4）：数字与字符串都是 JSON 字符串、NULL 为 null、
// {"$bin": base64, "len": n}、{"$trunc": 前缀, "len": n}、{"$json": 任意}、{"$ext": 类型, "v": 文本}、{"$none": true}，
// 界面编辑时另有 {"$default": true}（插入时不写该列）与 {"$hex": "ABCD"}。
package grid

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// NumericKinds 是按数值处理的列类型（与网页版 NUMERIC_KINDS 一致）。
var NumericKinds = map[string]bool{"int": true, "decimal": true, "float": true, "bit": true, "year": true, "bool": true}

func obj(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func isBin(v any) (b64 string, n int, ok bool) {
	m, isObj := obj(v)
	if !isObj {
		return "", 0, false
	}
	raw, has := m["$bin"]
	if !has {
		return "", 0, false
	}
	b64, _ = raw.(string)
	return b64, toInt(m["len"]), true
}

func isTrunc(v any) (string, bool) {
	m, isObj := obj(v)
	if !isObj {
		return "", false
	}
	raw, has := m["$trunc"]
	if !has {
		return "", false
	}
	s, _ := raw.(string)
	return s, true
}

// IsDefault 判断是否是 {"$default": true}。
func IsDefault(v any) bool {
	m, ok := obj(v)
	if !ok {
		return false
	}
	_, has := m["$default"]
	return has
}

func isHex(v any) (string, bool) {
	m, isObj := obj(v)
	if !isObj {
		return "", false
	}
	raw, has := m["$hex"]
	if !has {
		return "", false
	}
	s, _ := raw.(string)
	return s, true
}

func isJSONCell(v any) (any, bool) {
	m, ok := obj(v)
	if !ok {
		return nil, false
	}
	j, has := m["$json"]
	return j, has
}

func isExt(v any) (typ, val string, ok bool) {
	m, isObj := obj(v)
	if !isObj {
		return "", "", false
	}
	raw, has := m["$ext"]
	if !has {
		return "", "", false
	}
	typ, _ = raw.(string)
	val = scalarText(m["v"])
	return typ, val, true
}

func isNone(v any) bool {
	m, ok := obj(v)
	if !ok {
		return false
	}
	_, has := m["$none"]
	return has
}

func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

// jsNumber 按 JavaScript String(number) 的规则格式化数值（小于 1e21 的整数不用科学计数法）。
func jsNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	a := math.Abs(f)
	if a >= 1e21 || a < 1e-6 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		// Go 输出 1e+21 / 1.5e-07，JavaScript 输出 1e+21 / 1.5e-7
		if i := strings.IndexByte(s, 'e'); i >= 0 {
			mant, exp := s[:i], s[i+1:]
			sign := exp[0]
			digits := strings.TrimLeft(exp[1:], "0")
			if digits == "" {
				digits = "0"
			}
			s = mant + "e" + string(sign) + digits
		}
		return s
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// scalarText 把非对象的 JSON 值转成文本（字符串原样、数值按 JavaScript 格式、布尔 true/false）。
func scalarText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return jsNumber(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return compactJSON(v)
}

// compactJSON 输出与 JavaScript JSON.stringify(v) 相同的紧凑 JSON（不转义 < > &）。
func compactJSON(v any) string {
	var b strings.Builder
	writeJSON(&b, v, "", "")
	return b.String()
}

// prettyJSON 输出与 JSON.stringify(v, null, 2) 相同的缩进 JSON。
func prettyJSON(v any) string {
	var b strings.Builder
	writeJSON(&b, v, "  ", "")
	return b.String()
}

// writeJSON 按 JSON.stringify 的格式输出；对象的键按 Go map 无序，这里按字典序输出保证确定。
func writeJSON(b *strings.Builder, v any, indent, cur string) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case string:
		writeJSString(b, x)
	case json.Number:
		b.WriteString(x.String())
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			b.WriteString("null")
		} else {
			b.WriteString(jsNumber(x))
		}
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		inner := cur + indent
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if indent != "" {
				b.WriteByte('\n')
				b.WriteString(inner)
			}
			writeJSON(b, e, indent, inner)
		}
		if indent != "" {
			b.WriteByte('\n')
			b.WriteString(cur)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := sortedKeys(x)
		writeObject(b, keys, func(k string) any { return x[k] }, indent, cur)
	case orderedObject:
		writeObject(b, x.keys, func(k string) any { return x.vals[k] }, indent, cur)
	default:
		raw, err := json.Marshal(x)
		if err != nil {
			b.WriteString("null")
			return
		}
		var back any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&back) != nil {
			b.WriteString("null")
			return
		}
		writeJSON(b, back, indent, cur)
	}
}

func writeObject(b *strings.Builder, keys []string, get func(string) any, indent, cur string) {
	if len(keys) == 0 {
		b.WriteString("{}")
		return
	}
	inner := cur + indent
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if indent != "" {
			b.WriteByte('\n')
			b.WriteString(inner)
		}
		writeJSString(b, k)
		b.WriteByte(':')
		if indent != "" {
			b.WriteByte(' ')
		}
		writeJSON(b, get(k), indent, inner)
	}
	if indent != "" {
		b.WriteByte('\n')
		b.WriteString(cur)
	}
	b.WriteByte('}')
}

// orderedObject 是按给定顺序输出键的 JSON 对象（复制为 JSON 时按列顺序）。
type orderedObject struct {
	keys []string
	vals map[string]any
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// 简单插入排序足够（对象一般很小），避免引入 sort 只为一处
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// writeJSString 按 JSON.stringify 转义字符串：只转义引号、反斜杠与控制字符。
func writeJSString(b *strings.Builder, s string) {
	const hexd = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if c < 0x20 {
					b.WriteString(`\u00`)
					b.WriteByte(hexd[c>>4])
					b.WriteByte(hexd[c&0xF])
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	b.WriteByte('"')
}

func b64Bytes(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		// 容错：去掉补齐后按无补齐的编码再试
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			return nil
		}
	}
	return b
}

func trimHexPrefix(h string) string {
	if len(h) >= 2 && h[0] == '0' && (h[1] == 'x' || h[1] == 'X') {
		return h[2:]
	}
	return h
}

// PlainText 是复制用的纯文本（网页版 plainText）：NULL 为 nullText，二进制为 0x 大写十六进制，截断的长文本取已有部分。
func PlainText(v any, nullText string) string {
	if v == nil {
		return nullText
	}
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		if b64, _, ok := isBin(x); ok {
			return "0x" + strings.ToUpper(hex.EncodeToString(b64Bytes(b64)))
		}
		if s, ok := isTrunc(x); ok {
			return s
		}
		if IsDefault(x) {
			return ""
		}
		if h, ok := isHex(x); ok {
			return "0x" + strings.ToUpper(trimHexPrefix(h))
		}
		if j, ok := isJSONCell(x); ok {
			return compactJSON(j)
		}
		if _, val, ok := isExt(x); ok {
			return val
		}
		if isNone(x) {
			return ""
		}
		return compactJSON(x)
	}
	return scalarText(v)
}

// sliceUTF16 取前 n 个 UTF-16 码元（与 JavaScript 的 slice 一致，但不切开代理对）。
func sliceUTF16(s string, n int) (string, bool) {
	units := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if units+w > n {
			return s[:i], true
		}
		units += w
	}
	return s, false
}

// replaceNewlines 把 \r\n 与 \n 换成 " ↵ "（单独的 \r 保留，与网页版正则 /\r?\n/g 一致）。
func replaceNewlines(s string) string {
	if !strings.Contains(s, "\n") {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", " ↵ ")
}

// DisplayText 是表格里显示的单行文本（网页版 displayText）。
func DisplayText(v any) string {
	if v == nil {
		return "NULL"
	}
	switch x := v.(type) {
	case string:
		s, _ := sliceUTF16(x, 300)
		return strings.ReplaceAll(replaceNewlines(s), "\t", " ")
	case map[string]any:
		if b64, n, ok := isBin(x); ok {
			b := b64Bytes(b64)
			if len(b) > 16 {
				b = b[:16]
			}
			out := "0x" + strings.ToUpper(hex.EncodeToString(b))
			if n > 16 {
				out += "… (" + strconv.Itoa(n) + " B)"
			}
			return out
		}
		if s, ok := isTrunc(x); ok {
			s, _ = sliceUTF16(s, 300)
			return replaceNewlines(s) + "…"
		}
		if IsDefault(x) {
			return "DEFAULT"
		}
		if h, ok := isHex(x); ok {
			return "0x" + strings.ToUpper(trimHexPrefix(h))
		}
		if j, ok := isJSONCell(x); ok {
			s, cut := sliceUTF16(compactJSON(j), 300)
			if cut {
				s += "…"
			}
			return s
		}
		if typ, val, ok := isExt(x); ok {
			return extDisplay(typ, val)
		}
		if isNone(x) {
			return ""
		}
		s, cut := sliceUTF16(compactJSON(x), 300)
		if cut {
			s += "…"
		}
		return s
	}
	return scalarText(v)
}

// extDisplay 是 BSON 特殊类型的显示（接近 mongosh 的写法）。
func extDisplay(typ, v string) string {
	switch typ {
	case "ObjectId":
		return "ObjectId('" + v + "')"
	case "UUID":
		return "UUID('" + v + "')"
	case "Timestamp":
		return "Timestamp(" + v + ")"
	case "Binary":
		return "Binary(" + v + ")"
	case "Code":
		return "Code(" + v + ")"
	case "MinKey", "MaxKey":
		return typ
	}
	// Date、Int32、Int64、Double、Decimal128、Regex 与不认识的类型直接显示文本
	return v
}

// CellText 是单元格的编辑文本、显示文本与显示样式（grid.cell_text）。
type CellText struct {
	Text    string `json:"text"`
	Display string `json:"display"`
	// Style：null（NULL，灰色斜体）、special（二进制、DEFAULT、截断、$json、$ext 等非普通文本）、
	// none（$none：文档里没有这个字段，显示为空）、空串（普通文本）
	Style string `json:"style"`
}

// Cell 把编码后的单元格转成编辑文本与显示文本。$json 的编辑文本为两空格缩进的 JSON。
// kind 目前不影响结果（留给以后按类型调整显示）。
func Cell(v any, kind string) CellText {
	_ = kind
	if v == nil {
		return CellText{Text: "", Display: "NULL", Style: "null"}
	}
	if m, ok := obj(v); ok {
		if isNone(m) {
			return CellText{Style: "none"}
		}
		text := PlainText(v, "")
		if j, ok := isJSONCell(m); ok {
			text = prettyJSON(j)
		}
		return CellText{Text: text, Display: DisplayText(v), Style: "special"}
	}
	if _, ok := v.([]any); ok {
		return CellText{Text: prettyJSON(v), Display: DisplayText(v), Style: "special"}
	}
	return CellText{Text: PlainText(v, ""), Display: DisplayText(v)}
}

// SameCell 判断两个单元格的值是否相同（网页版 sameCell：按 JSON 比较）。
func SameCell(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return compactJSON(a) == compactJSON(b)
}

// TextWidth 粗略估算显示宽度（字符数，中日韩按 2 计；网页版 textWidth，界面估列宽用）。
func TextWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 0x2e80 {
			w += 2
		} else {
			w++
		}
	}
	return w
}
