package elasticsearch

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 单元格编码（docs/drivers/elasticsearch.md §5.6）：_source 里的字符串为文本，数字、布尔、对象、数组为 $json（保留原文，
// 防止大整数丢精度），null 为 null，文档没有的字段为 $none；SQL / _cat 结果的数字按文本。

// metaCols 搜索结果的元数据列；_source 顶层字段与它们重名时列名写成 _source.<名>。
var metaCols = map[string]bool{"_id": true, "_index": true, "_score": true, "_routing": true}

// docCell 编码 _source 里的一个值。
func docCell(raw json.RawMessage, limit int) any {
	switch esapi.Kind(raw) {
	case "string":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return driver.EncodeJSON(raw, limit)
		}
		return driver.EncodeCell(s, "string", limit)
	case "null", "":
		return nil
	}
	return driver.EncodeJSON(raw, limit)
}

// tableCell 编码表格类结果（SQL、ES|QL、_cat）的一个值：数字与布尔写成文本。
func tableCell(raw json.RawMessage, limit int) any {
	switch esapi.Kind(raw) {
	case "string":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return string(raw)
		}
		return driver.EncodeCell(s, "string", limit)
	case "number", "bool":
		return strings.TrimSpace(string(raw))
	case "null", "":
		return nil
	}
	return driver.EncodeJSON(raw, limit)
}

// sqlKind 把 ES / OpenSearch SQL 的列类型归成界面用的种类。
func sqlKind(t string) string {
	switch strings.ToLower(t) {
	case "long", "integer", "int", "short", "byte", "unsigned_long", "bigint", "smallint", "tinyint":
		return "int"
	case "double", "float", "half_float", "scaled_float", "real":
		return "float"
	case "boolean":
		return "bool"
	case "date", "datetime", "timestamp", "date_nanos", "time":
		return "datetime"
	case "keyword", "text", "ip", "version", "constant_keyword", "wildcard", "match_only_text", "string", "varchar", "unsupported":
		return "string"
	case "object", "nested", "struct", "array", "geo_point", "geo_shape", "shape", "point":
		return "json"
	}
	return "other"
}

// wireJSON 把界面传回的单元格值（driver.DecodeWire 的结果）转成要写进 _source 的 JSON；unset=true 表示删掉这个字段。
func wireJSON(v any) (raw json.RawMessage, unset bool, err error) {
	w, err := driver.DecodeWire(v)
	if err != nil {
		return nil, false, err
	}
	switch x := w.(type) {
	case nil:
		return json.RawMessage("null"), false, nil
	case string:
		b, _ := esapi.Marshal(x)
		return b, false, nil
	case bool:
		if x {
			return json.RawMessage("true"), false, nil
		}
		return json.RawMessage("false"), false, nil
	case []byte:
		b, _ := esapi.Marshal(base64.StdEncoding.EncodeToString(x))
		return b, false, nil
	case driver.JSONValue:
		b, err := esapi.Marshal(x.V)
		if err != nil {
			return nil, false, err
		}
		return b, false, nil
	case driver.ExtValue:
		switch x.Type {
		case driver.ExtInt32, driver.ExtInt64, driver.ExtDouble, driver.ExtDecimal128:
			if json.Valid([]byte(x.V)) && esapi.Kind([]byte(x.V)) == "number" {
				return json.RawMessage(x.V), false, nil
			}
		}
		b, _ := esapi.Marshal(x.V)
		return b, false, nil
	case driver.NoneValue:
		return nil, true, nil
	case driver.DefaultValue:
		return nil, false, errors.New("Elasticsearch 的文档字段没有默认值")
	}
	return nil, false, errors.New("不支持的单元格值")
}

// sameValue 比较界面传回的旧值与服务器上的当前值（has=false 表示当前没有这个字段）：数字按数值比较（浏览器会丢大整数的精度），
// 对象的键不分顺序。
func sameValue(cur json.RawMessage, has bool, old any) bool {
	w, err := driver.DecodeWire(old)
	if err != nil {
		return false
	}
	if _, isNone := w.(driver.NoneValue); isNone {
		return !has
	}
	if !has {
		return false
	}
	want, _, err := wireJSON(old)
	if err != nil {
		return false
	}
	a, err1 := esapi.CanonicalLoose(cur)
	b, err2 := esapi.CanonicalLoose(want)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(a) == string(b)
}

// keyString 取键里的字符串（_id、_index、_routing）；null 与 $none 为空。
func keyString(key map[string]any, k string) (string, error) {
	v, ok := key[k]
	if !ok {
		return "", nil
	}
	w, err := driver.DecodeWire(v)
	if err != nil {
		return "", err
	}
	switch x := w.(type) {
	case nil, driver.NoneValue:
		return "", nil
	case string:
		return x, nil
	case driver.JSONValue:
		if s, ok := x.V.(string); ok {
			return s, nil
		}
		return esapi.Str(x.V), nil
	case driver.ExtValue:
		return x.V, nil
	}
	return "", errors.New(k + " 的值不正确")
}
