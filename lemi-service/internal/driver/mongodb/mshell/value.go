package mshell

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// 解析得到的值（还没有转成 BSON）：
//
//	num            JavaScript 数（float64），转 BSON 时整数值且在 int32 范围内为 int32，否则为 double（与 mongosh 一致）
//	string、bool、nil（null）、undefinedVal
//	*Object        有序对象
//	*Array         数组
//	explicitDouble Double(…) 构造的 double（整数值也保持 double）
//	int32、int64、bson.ObjectID、bson.DateTime、bson.Decimal128、bson.Timestamp、bson.Binary、bson.Regex、bson.MinKey、
//	bson.MaxKey、bson.JavaScript、bson.CodeWithScope、bson.Symbol、bson.Undefined、bson.DBPointer
type (
	num            float64
	explicitDouble float64
	undefinedVal   struct{}
)

// Object 是有序对象字面量。
type Object struct {
	Keys []string
	Vals []any
}

// Get 取键的值。
func (o *Object) Get(k string) (any, bool) {
	for i, key := range o.Keys {
		if key == k {
			return o.Vals[i], true
		}
	}
	return nil, false
}

// Array 是数组字面量。
type Array struct {
	Elems []any
}

// maxDepth 嵌套层数上限（防止恶意输入撑爆栈）。
const maxDepth = 200

// ToBSON 把解析得到的值转成 BSON 值（bson.D、bson.A 与基本类型）。Extended JSON v2 的包装对象（{"$oid": …}、
// {"$date": …}、{"$numberLong": …} 等）还原成对应类型——它们都不是合法的查询或更新操作符，转换不会改变语义。
func ToBSON(v any) (any, error) { return toBSON(v, 0) }

func toBSON(v any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("嵌套层数太多")
	}
	switch x := v.(type) {
	case num:
		return numToBSON(float64(x)), nil
	case explicitDouble:
		return float64(x), nil
	case undefinedVal:
		return nil, nil
	case *Object:
		if w, ok, err := wrapper(x, depth); ok || err != nil {
			return w, err
		}
		d := make(bson.D, 0, len(x.Keys))
		for i, k := range x.Keys {
			bv, err := toBSON(x.Vals[i], depth+1)
			if err != nil {
				return nil, err
			}
			d = append(d, bson.E{Key: k, Value: bv})
		}
		return d, nil
	case *Array:
		a := make(bson.A, 0, len(x.Elems))
		for _, e := range x.Elems {
			bv, err := toBSON(e, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, bv)
		}
		return a, nil
	}
	return v, nil
}

// numToBSON JavaScript 数 → int32（整数值且在 int32 范围内）或 double。
func numToBSON(f float64) any {
	if f == math.Trunc(f) && f >= math.MinInt32 && f <= math.MaxInt32 && !math.IsInf(f, 0) {
		return int32(f)
	}
	return f
}

// wrapper 识别 Extended JSON v2 的包装对象。不是包装对象时 ok=false。
func wrapper(o *Object, depth int) (any, bool, error) {
	if len(o.Keys) == 0 || len(o.Keys) > 2 || !strings.HasPrefix(o.Keys[0], "$") {
		return nil, false, nil
	}
	str := func(v any) (string, bool) { s, ok := v.(string); return s, ok }
	one := len(o.Keys) == 1
	v := o.Vals[0]
	bad := func(what string) (any, bool, error) {
		return nil, true, fmt.Errorf("Extended JSON 的 %s 写法不正确", what)
	}
	switch o.Keys[0] {
	case "$oid":
		s, ok := str(v)
		if !one || !ok {
			return bad("$oid")
		}
		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			return nil, true, fmt.Errorf("ObjectId 必须是 24 位十六进制：%q", s)
		}
		return id, true, nil
	case "$date":
		if !one {
			return bad("$date")
		}
		switch d := v.(type) {
		case string:
			t, err := ParseDate(d)
			if err != nil {
				return nil, true, err
			}
			return t, true, nil
		case num:
			return bson.DateTime(int64(d)), true, nil
		case *Object:
			if len(d.Keys) == 1 && d.Keys[0] == "$numberLong" {
				s, ok := str(d.Vals[0])
				n, err := strconv.ParseInt(s, 10, 64)
				if !ok || err != nil {
					return bad("$date")
				}
				return bson.DateTime(n), true, nil
			}
		}
		return bad("$date")
	case "$numberLong":
		s, ok := str(v)
		if !one || !ok {
			return bad("$numberLong")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return nil, true, fmt.Errorf("NumberLong 的值不正确：%q", s)
		}
		return n, true, nil
	case "$numberInt":
		s, ok := str(v)
		if !one || !ok {
			return bad("$numberInt")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32)
		if err != nil {
			return nil, true, fmt.Errorf("NumberInt 的值不正确：%q", s)
		}
		return int32(n), true, nil
	case "$numberDouble":
		s, ok := str(v)
		if !one || !ok {
			return bad("$numberDouble")
		}
		f, err := ParseDouble(s)
		if err != nil {
			return nil, true, err
		}
		return f, true, nil
	case "$numberDecimal":
		s, ok := str(v)
		if !one || !ok {
			return bad("$numberDecimal")
		}
		d, err := bson.ParseDecimal128(strings.TrimSpace(s))
		if err != nil {
			return nil, true, fmt.Errorf("Decimal128 的值不正确：%q", s)
		}
		return d, true, nil
	case "$binary":
		if one {
			b, ok := v.(*Object)
			if !ok {
				return bad("$binary")
			}
			b64v, _ := b.Get("base64")
			stv, _ := b.Get("subType")
			b64, ok1 := str(b64v)
			st, ok2 := str(stv)
			if !ok1 || !ok2 || len(b.Keys) != 2 {
				return bad("$binary")
			}
			return binary(b64, st)
		}
		// Extended JSON v1：{"$binary": base64, "$type": "00"}
		if o.Keys[1] != "$type" {
			return nil, false, nil
		}
		b64, ok1 := str(v)
		st, ok2 := str(o.Vals[1])
		if !ok1 || !ok2 {
			return bad("$binary")
		}
		return binary(b64, st)
	case "$uuid":
		s, ok := str(v)
		if !one || !ok {
			return bad("$uuid")
		}
		b, err := ParseUUID(s)
		if err != nil {
			return nil, true, err
		}
		return b, true, nil
	case "$timestamp":
		t, ok := v.(*Object)
		if !one || !ok || len(t.Keys) != 2 {
			return bad("$timestamp")
		}
		tv, _ := t.Get("t")
		iv, _ := t.Get("i")
		tn, ok1 := tv.(num)
		in, ok2 := iv.(num)
		if !ok1 || !ok2 || tn < 0 || in < 0 || tn > math.MaxUint32 || in > math.MaxUint32 || tn != num(math.Trunc(float64(tn))) || in != num(math.Trunc(float64(in))) {
			return bad("$timestamp")
		}
		return bson.Timestamp{T: uint32(tn), I: uint32(in)}, true, nil
	case "$regularExpression":
		r, ok := v.(*Object)
		if !one || !ok || len(r.Keys) != 2 {
			return bad("$regularExpression")
		}
		pv, _ := r.Get("pattern")
		ov, _ := r.Get("options")
		p, ok1 := str(pv)
		opts, ok2 := str(ov)
		if !ok1 || !ok2 {
			return bad("$regularExpression")
		}
		return bson.Regex{Pattern: p, Options: opts}, true, nil
	case "$minKey":
		if !one || v != num(1) {
			return bad("$minKey")
		}
		return bson.MinKey{}, true, nil
	case "$maxKey":
		if !one || v != num(1) {
			return bad("$maxKey")
		}
		return bson.MaxKey{}, true, nil
	case "$code":
		s, ok := str(v)
		if !ok {
			return bad("$code")
		}
		if one {
			return bson.JavaScript(s), true, nil
		}
		if o.Keys[1] != "$scope" {
			return nil, false, nil
		}
		scope, err := toBSON(o.Vals[1], depth+1)
		if err != nil {
			return nil, true, err
		}
		sd, ok := scope.(bson.D)
		if !ok {
			return bad("$scope")
		}
		return bson.CodeWithScope{Code: bson.JavaScript(s), Scope: sd}, true, nil
	case "$symbol":
		s, ok := str(v)
		if !one || !ok {
			return bad("$symbol")
		}
		return bson.Symbol(s), true, nil
	case "$undefined":
		if !one || v != true {
			return bad("$undefined")
		}
		return bson.Undefined{}, true, nil
	case "$dbPointer":
		p, ok := v.(*Object)
		if !one || !ok {
			return bad("$dbPointer")
		}
		refv, _ := p.Get("$ref")
		idv, _ := p.Get("$id")
		ref, ok1 := str(refv)
		idb, err := toBSON(idv, depth+1)
		id, ok2 := idb.(bson.ObjectID)
		if !ok1 || err != nil || !ok2 {
			return bad("$dbPointer")
		}
		return bson.DBPointer{DB: ref, Pointer: id}, true, nil
	}
	return nil, false, nil
}

func binary(b64, subType string) (any, bool, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, true, errors.New("二进制的 base64 不正确")
	}
	st, err := strconv.ParseUint(subType, 16, 8)
	if err != nil {
		return nil, true, errors.New("二进制的子类型不正确")
	}
	return bson.Binary{Subtype: byte(st), Data: raw}, true, nil
}

// ParseUUID 解析 UUID 文本（可带或不带连字符）为子类型 4 的二进制。
func ParseUUID(s string) (bson.Binary, error) {
	h := strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 16 {
		return bson.Binary{}, fmt.Errorf("UUID 的值不正确：%q", s)
	}
	return bson.Binary{Subtype: bson.TypeBinaryUUID, Data: b}, nil
}

// FormatUUID 把 16 字节写成带连字符的 UUID 文本。
func FormatUUID(b []byte) string {
	h := hex.EncodeToString(b)
	if len(h) != 32 {
		return h
	}
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// NewUUID 随机 UUID（版本 4）。
func NewUUID() bson.Binary {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return bson.Binary{Subtype: bson.TypeBinaryUUID, Data: b}
}

// ParseDouble 解析 double 的文本（含 NaN、Infinity、-Infinity、-0）。
func ParseDouble(s string) (float64, error) {
	t := strings.TrimSpace(s)
	switch t {
	case "NaN":
		return math.NaN(), nil
	case "Infinity", "+Infinity", "inf", "+inf":
		return math.Inf(1), nil
	case "-Infinity", "-inf":
		return math.Inf(-1), nil
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return 0, fmt.Errorf("Double 的值不正确：%q", s)
	}
	return f, nil
}

var dateLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006-01",
	"2006",
}

// ParseDate 解析日期文本（ISO 8601 的常见写法；没有时区的按 UTC，与 mongosh 的 ISODate 一致）。毫秒以下截断。
func ParseDate(s string) (bson.DateTime, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, errors.New("日期为空")
	}
	if strings.HasSuffix(t, "z") {
		t = t[:len(t)-1] + "Z"
	}
	for _, l := range dateLayouts {
		if tm, err := time.ParseInLocation(l, t, time.UTC); err == nil {
			return bson.NewDateTimeFromTime(tm), nil
		}
	}
	if ms, err := strconv.ParseInt(t, 10, 64); err == nil {
		return bson.DateTime(ms), nil
	}
	return 0, fmt.Errorf("日期格式不正确：%q（例如 2026-12-02T08:00:00Z）", s)
}

// FormatDate 日期的文本：1970–9999 年为 ISO 8601（UTC、毫秒），超出范围为毫秒数（与 Extended JSON relaxed 一致）。
func FormatDate(d bson.DateTime) string {
	ms := int64(d)
	if ms >= 0 && ms <= 253402300799999 {
		return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return strconv.FormatInt(ms, 10)
}
