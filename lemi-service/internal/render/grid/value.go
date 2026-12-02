package grid

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
)

// ParseValue 把编辑完成的文本转成提交用的单元格值（grid.parse_value）。规则依次为：
//   - orig 是 {"$ext": 类型}：按类型校验并包回 {"$ext": 类型, "v": 规范化文本}（类型不变）；
//   - orig 是 {"$json": …} 或 kind 为 document / object：空文本为空串，否则按 JSON 解析成 {"$json": 值}；
//   - kind 为 binary 或 orig 是二进制：十六进制（可带 0x 与空白）→ {"$bin": base64, "len": 字节数}；
//   - kind 为 json：空文本为空串，否则校验 JSON 并输出紧凑 JSON 文本；
//   - 数值类（int / decimal / float / bit / year / bool）：空文本在可为空时为 null、否则报错；非数字报错；
//     bool 另接受 true / false；
//   - 其余原样返回文本（空文本就是空串，与 NULL 区分；置 NULL 由界面的「置为 NULL」完成）。
func ParseValue(text, kind string, nullable bool, orig any) (any, error) {
	if typ, _, ok := isExt(orig); ok {
		v, err := parseExt(typ, text)
		if err != nil {
			return nil, err
		}
		return map[string]any{"$ext": typ, "v": v}, nil
	}
	if _, ok := isJSONCell(orig); ok || kind == "document" || kind == "object" {
		if strings.TrimSpace(text) == "" {
			return text, nil
		}
		v, err := decodeJSON(text)
		if err != nil {
			return nil, err
		}
		return map[string]any{"$json": v}, nil
	}
	_, _, origBin := isBin(orig)
	_, origHex := isHex(orig)
	if kind == "binary" || origBin || origHex {
		h := strings.Join(strings.Fields(text), "")
		h = trimHexPrefix(h)
		if len(h)%2 != 0 {
			return nil, apperr.Bad("十六进制格式不对：字符数应为偶数")
		}
		b, err := hex.DecodeString(h)
		if err != nil {
			return nil, apperr.Bad("十六进制格式不对：只能包含 0-9、A-F")
		}
		return map[string]any{"$bin": base64.StdEncoding.EncodeToString(b), "len": len(b)}, nil
	}
	if kind == "json" {
		if strings.TrimSpace(text) == "" {
			return text, nil
		}
		if _, err := decodeJSON(text); err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(text)); err != nil {
			return nil, apperr.Bad("JSON 格式不对：%s", err.Error())
		}
		return buf.String(), nil
	}
	if NumericKinds[kind] {
		t := strings.TrimSpace(text)
		if t == "" {
			if nullable {
				return nil, nil
			}
			return nil, apperr.Bad("需要数字")
		}
		if kind == "bool" {
			switch strings.ToLower(t) {
			case "true":
				return "1", nil
			case "false":
				return "0", nil
			}
		}
		if !IsNumericText(t) {
			return nil, apperr.Bad("需要数字：%s", t)
		}
		return t, nil
	}
	return text, nil
}

// decodeJSON 解析 JSON（数值保留原文，不丢精度）。
func decodeJSON(text string) (any, error) {
	if !json.Valid([]byte(text)) {
		var probe any
		err := json.Unmarshal([]byte(text), &probe)
		if err == nil {
			err = errInvalidJSON
		}
		return nil, apperr.Bad("JSON 格式不对：%s", jsonErrText(text, err))
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, apperr.Bad("JSON 格式不对：%s", jsonErrText(text, err))
	}
	return v, nil
}

var errInvalidJSON = apperr.Bad("不是合法的 JSON")

// jsonErrText 把 JSON 错误换成带行列号的说明。
func jsonErrText(text string, err error) string {
	var se *json.SyntaxError
	if e, ok := err.(*json.SyntaxError); ok {
		se = e
	}
	if se == nil {
		return err.Error()
	}
	off := int(se.Offset)
	if off > len(text) {
		off = len(text)
	}
	line := 1 + strings.Count(text[:off], "\n")
	col := off - strings.LastIndex(text[:off], "\n")
	return "第 " + strconv.Itoa(line) + " 行第 " + strconv.Itoa(col) + " 列：" + se.Error()
}

var (
	objectIDRe = regexp.MustCompile(`^[0-9a-fA-F]{24}$`)
	uuidRe     = regexp.MustCompile(`^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$`)
)

var dateLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05Z0700",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
}

// parseExt 按 BSON 类型校验文本并给出规范化的 Extended JSON relaxed 文本。
func parseExt(typ, text string) (string, error) {
	t := strings.TrimSpace(text)
	switch typ {
	case "ObjectId":
		if !objectIDRe.MatchString(t) {
			return "", apperr.Bad("ObjectId 应为 24 位十六进制")
		}
		return strings.ToLower(t), nil
	case "Date":
		for _, layout := range dateLayouts {
			if tm, err := time.Parse(layout, t); err == nil {
				// 没写时区的按 UTC（MongoDB 的日期都是 UTC）
				return tm.UTC().Format("2006-01-02T15:04:05.000Z"), nil
			}
		}
		if ms, err := strconv.ParseInt(t, 10, 64); err == nil {
			return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z"), nil
		}
		return "", apperr.Bad("日期格式不对，例如 2026-12-01T08:30:00Z")
	case "Int32", "Int64":
		bits := 32
		if typ == "Int64" {
			bits = 64
		}
		n, err := strconv.ParseInt(strings.TrimPrefix(t, "+"), 10, bits)
		if err != nil {
			if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
				return "", apperr.Bad("%s 超出范围", typ)
			}
			return "", apperr.Bad("%s 需要整数", typ)
		}
		return strconv.FormatInt(n, 10), nil
	case "Double":
		switch strings.ToLower(t) {
		case "infinity", "+infinity", "inf":
			return "Infinity", nil
		case "-infinity", "-inf":
			return "-Infinity", nil
		case "nan":
			return "NaN", nil
		}
		f, err := strconv.ParseFloat(t, 64)
		if err != nil || !IsNumericText(t) {
			return "", apperr.Bad("Double 需要数字")
		}
		if math.IsInf(f, 0) {
			return "", apperr.Bad("Double 超出范围")
		}
		return t, nil
	case "Decimal128":
		switch strings.ToLower(t) {
		case "infinity", "-infinity", "nan":
			return t, nil
		}
		if !IsNumericText(t) {
			return "", apperr.Bad("Decimal128 需要数字")
		}
		if _, ok := new(big.Float).SetString(t); !ok {
			return "", apperr.Bad("Decimal128 需要数字")
		}
		return t, nil
	case "UUID":
		if !uuidRe.MatchString(t) {
			return "", apperr.Bad("UUID 格式不对，例如 123e4567-e89b-12d3-a456-426614174000")
		}
		h := strings.ToLower(strings.ReplaceAll(t, "-", ""))
		return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
	}
	// Timestamp、Binary、Regex、MinKey、MaxKey、Code 与不认识的类型原样带回，由驱动解析
	return text, nil
}
