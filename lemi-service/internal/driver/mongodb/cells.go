package mongodb

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 单元格编码（docs/drivers/mongodb.md §4）：顶层字段按类型编码，子文档与数组用 Lemi 文档 JSON（类型精确）放在 $json 里。

// jsonMode 是 JSON 的写法。
type jsonMode int

const (
	// modeExact Lemi 文档 JSON：int64 一律包装，整数值与非有限的 double 包装，经过浏览器往返类型不变。
	modeExact jsonMode = iota
	// modeDisplay 展示用：int64 在 ±2^53 以内写成数字，double 写成数字（非有限值包装）。
	modeDisplay
)

// rawJSON 把 BSON 值写成 JSON。
func rawJSON(v bson.RawValue, mode jsonMode) []byte {
	var b bytes.Buffer
	writeJSON(&b, v, mode, 0)
	return b.Bytes()
}

// docJSON 整篇文档写成 JSON。
func docJSON(d bson.Raw, mode jsonMode) []byte {
	return rawJSON(bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: d}, mode)
}

func writeString(b *bytes.Buffer, s string) {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	enc, _ := json.Marshal(s)
	b.Write(enc)
}

func writeJSON(b *bytes.Buffer, v bson.RawValue, mode jsonMode, depth int) {
	if depth > 200 {
		b.WriteString("null")
		return
	}
	switch v.Type {
	case bson.TypeString:
		writeString(b, v.StringValue())
	case bson.TypeInt32:
		b.WriteString(strconv.FormatInt(int64(v.Int32()), 10))
	case bson.TypeInt64:
		n := v.Int64()
		if mode == modeDisplay && n >= -(1<<53) && n <= 1<<53 {
			b.WriteString(strconv.FormatInt(n, 10))
			return
		}
		b.WriteString(`{"$numberLong":"` + strconv.FormatInt(n, 10) + `"}`)
	case bson.TypeDouble:
		f := v.Double()
		if math.IsNaN(f) || math.IsInf(f, 0) || (mode == modeExact && (f == math.Trunc(f))) {
			b.WriteString(`{"$numberDouble":"` + doubleText(f, true) + `"}`)
			return
		}
		b.WriteString(mshell.JSNumberString(f))
	case bson.TypeDecimal128:
		b.WriteString(`{"$numberDecimal":"` + v.Decimal128().String() + `"}`)
	case bson.TypeBoolean:
		if v.Boolean() {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case bson.TypeNull:
		b.WriteString("null")
	case bson.TypeUndefined:
		b.WriteString(`{"$undefined":true}`)
	case bson.TypeObjectID:
		b.WriteString(`{"$oid":"` + v.ObjectID().Hex() + `"}`)
	case bson.TypeDateTime:
		ms := v.DateTime()
		if ms >= 0 && ms <= 253402300799999 {
			b.WriteString(`{"$date":"` + mshell.FormatDate(bson.DateTime(ms)) + `"}`)
		} else {
			b.WriteString(`{"$date":{"$numberLong":"` + strconv.FormatInt(ms, 10) + `"}}`)
		}
	case bson.TypeBinary:
		st, data := v.Binary()
		if mode == modeDisplay && st == bson.TypeBinaryUUID && len(data) == 16 {
			b.WriteString(`{"$uuid":"` + mshell.FormatUUID(data) + `"}`)
			return
		}
		b.WriteString(`{"$binary":{"base64":"` + base64.StdEncoding.EncodeToString(data) + `","subType":"` + fmt.Sprintf("%02x", st) + `"}}`)
	case bson.TypeRegex:
		p, o := v.Regex()
		b.WriteString(`{"$regularExpression":{"pattern":`)
		writeString(b, p)
		b.WriteString(`,"options":`)
		writeString(b, o)
		b.WriteString("}}")
	case bson.TypeTimestamp:
		t, i := v.Timestamp()
		b.WriteString(`{"$timestamp":{"t":` + strconv.FormatUint(uint64(t), 10) + `,"i":` + strconv.FormatUint(uint64(i), 10) + `}}`)
	case bson.TypeMinKey:
		b.WriteString(`{"$minKey":1}`)
	case bson.TypeMaxKey:
		b.WriteString(`{"$maxKey":1}`)
	case bson.TypeJavaScript:
		b.WriteString(`{"$code":`)
		writeString(b, v.JavaScript())
		b.WriteString("}")
	case bson.TypeCodeWithScope:
		code, scope := v.CodeWithScope()
		b.WriteString(`{"$code":`)
		writeString(b, code)
		b.WriteString(`,"$scope":`)
		writeJSON(b, bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: scope}, mode, depth+1)
		b.WriteString("}")
	case bson.TypeSymbol:
		b.WriteString(`{"$symbol":`)
		writeString(b, v.Symbol())
		b.WriteString("}")
	case bson.TypeDBPointer:
		ns, oid := v.DBPointer()
		b.WriteString(`{"$dbPointer":{"$ref":`)
		writeString(b, ns)
		b.WriteString(`,"$id":{"$oid":"` + oid.Hex() + `"}}}`)
	case bson.TypeEmbeddedDocument:
		b.WriteByte('{')
		elems, _ := bson.Raw(v.Value).Elements()
		for i, e := range elems {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, e.Key())
			b.WriteByte(':')
			writeJSON(b, e.Value(), mode, depth+1)
		}
		b.WriteByte('}')
	case bson.TypeArray:
		b.WriteByte('[')
		vals, _ := bson.Raw(v.Value).Values()
		for i, e := range vals {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, e, mode, depth+1)
		}
		b.WriteByte(']')
	default:
		b.WriteString("null")
	}
}

// doubleText double 的文本（往返精确的最短十进制；NaN、Infinity、-Infinity；forceDot 时整数值带 .0）。
func doubleText(f float64, forceDot bool) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	if f == 0 {
		if math.Signbit(f) {
			if forceDot {
				return "-0.0"
			}
			return "-0"
		}
		if forceDot {
			return "0.0"
		}
		return "0"
	}
	s := mshell.JSNumberString(f)
	if forceDot && !strings.ContainsAny(s, ".eEn") {
		s += ".0"
	}
	return s
}

// encodeCell 顶层字段值 → 单元格（limit 为截断上限，0 = 64 KB）。
func encodeCell(v bson.RawValue, limit int) any {
	if limit <= 0 {
		limit = driver.MaxCellBytes
	}
	switch v.Type {
	case bson.TypeString:
		return driver.EncodeCell(v.StringValue(), "string", limit)
	case bson.TypeNull:
		return nil
	case bson.TypeBoolean:
		return driver.JSONValue{V: json.RawMessage(rawJSON(v, modeExact))}
	case bson.TypeInt32:
		return driver.EncodeExt(driver.ExtInt32, strconv.FormatInt(int64(v.Int32()), 10))
	case bson.TypeInt64:
		return driver.EncodeExt(driver.ExtInt64, strconv.FormatInt(v.Int64(), 10))
	case bson.TypeDouble:
		return driver.EncodeExt(driver.ExtDouble, doubleText(v.Double(), false))
	case bson.TypeDecimal128:
		return driver.EncodeExt(driver.ExtDecimal128, v.Decimal128().String())
	case bson.TypeObjectID:
		return driver.EncodeExt(driver.ExtObjectID, v.ObjectID().Hex())
	case bson.TypeDateTime:
		return driver.EncodeExt(driver.ExtDate, mshell.FormatDate(bson.DateTime(v.DateTime())))
	case bson.TypeBinary:
		st, data := v.Binary()
		switch {
		case st == bson.TypeBinaryGeneric:
			n := len(data)
			if n > limit {
				data = data[:limit]
			}
			return driver.BinValue{B64: base64.StdEncoding.EncodeToString(data), Len: n}
		case st == bson.TypeBinaryUUID && len(data) == 16:
			return driver.EncodeExt(driver.ExtUUID, mshell.FormatUUID(data))
		}
		return extOrTrunc(driver.ExtBinary, string(rawJSON(v, modeExact)), limit)
	case bson.TypeRegex:
		return extOrTrunc(driver.ExtRegex, string(rawJSON(v, modeExact)), limit)
	case bson.TypeTimestamp:
		return driver.EncodeExt(driver.ExtTimestamp, string(rawJSON(v, modeExact)))
	case bson.TypeMinKey:
		return driver.EncodeExt(driver.ExtMinKey, "")
	case bson.TypeMaxKey:
		return driver.EncodeExt(driver.ExtMaxKey, "")
	case bson.TypeJavaScript:
		return extOrTrunc(driver.ExtCode, v.JavaScript(), limit)
	}
	// 子文档、数组、code with scope、symbol、undefined、dbPointer
	b := rawJSON(v, modeExact)
	if len(b) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(b[cut]) {
			cut--
		}
		return driver.TruncValue{Text: string(b[:cut]), Len: len(b)}
	}
	return driver.JSONValue{V: json.RawMessage(b)}
}

func extOrTrunc(typ, text string, limit int) any {
	if len(text) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		return driver.TruncValue{Text: text[:cut], Len: len(text)}
	}
	return driver.EncodeExt(typ, text)
}

// typeName BSON 类型在 $type 里的别名（结构页与列类型用）。
func typeName(t bson.Type) string {
	switch t {
	case bson.TypeDouble:
		return "double"
	case bson.TypeString:
		return "string"
	case bson.TypeEmbeddedDocument:
		return "object"
	case bson.TypeArray:
		return "array"
	case bson.TypeBinary:
		return "binData"
	case bson.TypeUndefined:
		return "undefined"
	case bson.TypeObjectID:
		return "objectId"
	case bson.TypeBoolean:
		return "bool"
	case bson.TypeDateTime:
		return "date"
	case bson.TypeNull:
		return "null"
	case bson.TypeRegex:
		return "regex"
	case bson.TypeDBPointer:
		return "dbPointer"
	case bson.TypeJavaScript:
		return "javascript"
	case bson.TypeSymbol:
		return "symbol"
	case bson.TypeCodeWithScope:
		return "javascriptWithScope"
	case bson.TypeInt32:
		return "int"
	case bson.TypeTimestamp:
		return "timestamp"
	case bson.TypeInt64:
		return "long"
	case bson.TypeDecimal128:
		return "decimal"
	case bson.TypeMinKey:
		return "minKey"
	case bson.TypeMaxKey:
		return "maxKey"
	}
	return "unknown"
}

// kindOf 列的显示类别（前端据此对齐与选编辑器）。
func kindOf(typeName string) string {
	switch typeName {
	case "int", "long":
		return "int"
	case "double":
		return "float"
	case "decimal":
		return "decimal"
	case "bool":
		return "bool"
	case "string":
		return "string"
	case "date":
		return "datetime"
	case "binData":
		return "binary"
	case "object", "array":
		return "json"
	}
	return "other"
}

// orderedCells 是保持字段顺序的「字段 → 单元格」对象（整篇文档用）。
type orderedCells struct {
	keys []string
	vals []any
}

// MarshalJSON 按顺序写出。
func (o orderedCells) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		writeString(&b, k)
		b.WriteByte(':')
		v, err := json.Marshal(o.vals[i])
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// documentCells 整篇文档：顶层值按单元格编码、保持字段顺序。
func documentCells(d bson.Raw, limit int) orderedCells {
	out := orderedCells{}
	elems, _ := d.Elements()
	for _, e := range elems {
		out.keys = append(out.keys, e.Key())
		out.vals = append(out.vals, encodeCell(e.Value(), limit))
	}
	return out
}

// ---------------- 前端传回的值 → BSON ----------------

// errTruncated 被截断的旧值（不能用来比较）。
var errTruncated = errors.New("被截断的值")

// wireToBSON 前端的单元格编码 → BSON 值；unset=true 表示删掉这个字段（$none）。
func wireToBSON(v any) (val any, unset bool, err error) {
	if m, ok := v.(map[string]any); ok {
		if _, isTrunc := m["$trunc"]; isTrunc {
			return nil, false, errTruncated
		}
		if b64, ok := m["$bin"].(string); ok {
			if l, ok := m["len"].(float64); ok {
				raw, err := base64.StdEncoding.DecodeString(b64)
				if err == nil && float64(len(raw)) < l {
					return nil, false, errTruncated
				}
			}
		}
	}
	w, err := driver.DecodeWire(v)
	if err != nil {
		return nil, false, err
	}
	switch x := w.(type) {
	case nil:
		return nil, false, nil
	case string:
		return x, false, nil
	case bool:
		return x, false, nil
	case []byte:
		return bson.Binary{Subtype: bson.TypeBinaryGeneric, Data: x}, false, nil
	case driver.JSONValue:
		val, err := jsonToBSON(x.V)
		return val, false, err
	case driver.ExtValue:
		val, err := extToBSON(x.Type, x.V)
		return val, false, err
	case driver.NoneValue:
		return nil, true, nil
	case driver.DefaultValue:
		return nil, false, errors.New("文档没有默认值")
	}
	return nil, false, errors.New("不支持的单元格值")
}

// jsonToBSON 按 Extended JSON relaxed 解释 JSON 值（JSON 整数在 int32 范围内为 int32、否则 int64，带小数或指数的为 double，
// 包装对象还原成对应类型）。
func jsonToBSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("JSON 值不正确：%w", err)
	}
	return extJSONValue(b)
}

// extJSONValue 解析一段 Extended JSON 文本（任意值）。
func extJSONValue(text []byte) (any, error) {
	wrapped := make([]byte, 0, len(text)+6)
	wrapped = append(wrapped, `{"v":`...)
	wrapped = append(wrapped, text...)
	wrapped = append(wrapped, '}')
	var d bson.D
	if err := bson.UnmarshalExtJSON(wrapped, false, &d); err != nil {
		return nil, fmt.Errorf("Extended JSON 不正确：%w", err)
	}
	if len(d) != 1 {
		return nil, errors.New("Extended JSON 不正确")
	}
	if why := mshell.ForbiddenIn(d[0].Value); why != "" {
		return nil, errors.New("不允许：" + why)
	}
	return d[0].Value, nil
}

// extDoc 解析一篇 Extended JSON 文档（字段顺序保留）。
func extDoc(text string) (bson.D, error) {
	var d bson.D
	if err := bson.UnmarshalExtJSON([]byte(text), false, &d); err != nil {
		return nil, fmt.Errorf("文档不是合法的 Extended JSON：%w", err)
	}
	return d, nil
}

// extToBSON $ext 的文本 → BSON 值（类型不变）。
func extToBSON(typ, v string) (any, error) {
	s := strings.TrimSpace(v)
	switch typ {
	case driver.ExtObjectID:
		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			return nil, fmt.Errorf("ObjectId 必须是 24 位十六进制：%q", v)
		}
		return id, nil
	case driver.ExtDate:
		d, err := mshell.ParseDate(s)
		if err != nil {
			return nil, err
		}
		return d, nil
	case driver.ExtDecimal128:
		d, err := bson.ParseDecimal128(s)
		if err != nil {
			return nil, fmt.Errorf("Decimal128 的值不正确：%q", v)
		}
		return d, nil
	case driver.ExtInt64:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Int64 的值不正确：%q", v)
		}
		return n, nil
	case driver.ExtInt32:
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("Int32 的值不正确（-2147483648 到 2147483647 的整数）：%q", v)
		}
		return int32(n), nil
	case driver.ExtDouble:
		return mshell.ParseDouble(s)
	case driver.ExtUUID:
		return mshell.ParseUUID(s)
	case driver.ExtMinKey:
		return bson.MinKey{}, nil
	case driver.ExtMaxKey:
		return bson.MaxKey{}, nil
	case driver.ExtCode:
		return bson.JavaScript(v), nil
	case driver.ExtTimestamp, driver.ExtBinary, driver.ExtRegex:
		return extJSONValue([]byte(s))
	}
	return nil, fmt.Errorf("不认识的类型 %s", typ)
}

// toRawValue 把 BSON 值转成 RawValue（比较、编码用）。
func toRawValue(v any) (bson.RawValue, error) {
	if v == nil {
		return bson.RawValue{Type: bson.TypeNull}, nil
	}
	t, data, err := bson.MarshalValue(v)
	if err != nil {
		return bson.RawValue{}, err
	}
	return bson.RawValue{Type: t, Value: data}, nil
}
