package redis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 回复 → 结果编码（docs/drivers/redis.md §6.5）。

func (s *session) limit() int {
	if s.cellLimit > 0 {
		return s.cellLimit
	}
	return driver.MaxCellBytes
}

// encodeValue 把回复里的一个标量编码成单元格：合法 UTF-8 为字符串（超长 $trunc），否则 $bin；数字为文本。
func encodeValue(v any, limit int) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return driver.EncodeCell([]byte(x), "", limit)
	case []byte:
		return driver.EncodeCell(x, "", limit)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return driver.FormatFloat(x)
	case bool:
		return strconv.FormatBool(x)
	case *big.Int:
		return x.String()
	case error:
		return "(error) " + x.Error()
	case []any, map[any]any:
		return driver.EncodeJSON(toDoc(x), limit)
	}
	return fmt.Sprint(v)
}

func (s *session) cell(v any) any { return encodeValue(v, s.limit()) }

// docString 文档里的字符串：合法 UTF-8 原样，否则写成 §5 的引号形式。
func docString(b string) string {
	if utf8.ValidString(b) {
		return b
	}
	return rsyntax.Quote([]byte(b))
}

// toDoc 把回复转成可以 JSON 序列化的值（数组为数组，映射为对象，二进制字符串写成引号形式）。
func toDoc(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return docString(x)
	case int64:
		return x
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return driver.FormatFloat(x)
		}
		return x
	case bool:
		return x
	case *big.Int:
		return json.Number(x.String())
	case error:
		return map[string]any{"error": x.Error()}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toDoc(e)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[docString(fmt.Sprint(k))] = toDoc(e)
		}
		return out
	}
	return fmt.Sprint(v)
}

func scalar(v any) bool {
	switch v.(type) {
	case []any, map[any]any:
		return false
	}
	return true
}

func allScalar(list []any) bool {
	for _, v := range list {
		if !scalar(v) {
			return false
		}
	}
	return true
}

// pairsOf 把回复看成「名-值」对：嵌套的二元数组，或长度为偶数的平铺数组。不是这种形状时 ok=false。
func pairsOf(list []any) (pairs [][2]any, ok bool) {
	nested := len(list) > 0
	for _, v := range list {
		a, isArr := v.([]any)
		if !isArr || len(a) != 2 || !scalar(a[0]) || !scalar(a[1]) {
			nested = false
			break
		}
	}
	if nested {
		for _, v := range list {
			a := v.([]any)
			pairs = append(pairs, [2]any{a[0], a[1]})
		}
		return pairs, true
	}
	if len(list)%2 != 0 || !allScalar(list) {
		return nil, false
	}
	for i := 0; i < len(list); i += 2 {
		pairs = append(pairs, [2]any{list[i], list[i+1]})
	}
	return pairs, true
}

func hasArg(argv [][]byte, from int, word string) bool {
	for i := from; i < len(argv); i++ {
		if upper(argv[i]) == word {
			return true
		}
	}
	return false
}

// replyShape 已知形状的命令：field（字段-值）、score（成员-分数）、stream（消息）。
func replyShape(cm *Command, argv [][]byte) string {
	if cm == nil {
		return ""
	}
	switch cm.Name {
	case "HGETALL", "CONFIG GET", "PUBSUB NUMSUB", "PUBSUB SHARDNUMSUB":
		return "field"
	case "HRANDFIELD":
		if hasArg(argv, 2, "WITHVALUES") {
			return "field"
		}
	case "ZRANGE", "ZRANGEBYSCORE", "ZREVRANGE", "ZREVRANGEBYSCORE", "ZRANDMEMBER", "ZUNION", "ZINTER", "ZDIFF":
		if hasArg(argv, 2, "WITHSCORES") {
			return "score"
		}
	case "ZPOPMIN", "ZPOPMAX":
		return "score"
	case "XRANGE", "XREVRANGE":
		return "stream"
	}
	return ""
}

// orderedObject 保持字段顺序的 JSON 对象（Stream 消息的字段）。
type orderedObject [][2]string

// MarshalJSON 按顺序写成对象。
func (o orderedObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(docString(kv[0]))
		v, _ := json.Marshal(docString(kv[1]))
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// streamFields Stream 消息的字段（平铺的 字段 值 …）。
func streamFields(v any) orderedObject {
	list, _ := v.([]any)
	out := orderedObject{}
	for i := 0; i+1 < len(list); i += 2 {
		out = append(out, [2]string{fmt.Sprint(list[i]), fmt.Sprint(list[i+1])})
	}
	if m, ok := v.(map[any]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, fmt.Sprint(k))
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, [2]string{k, fmt.Sprint(m[k])})
		}
	}
	return out
}

// rowsResult 结果集：先给 firstBatch 行，其余留在会话里供续取。
func (s *session) rowsResult(cols []driver.Column, rows [][]any, firstBatch int) *driver.Result {
	if firstBatch <= 0 {
		firstBatch = 500
	}
	res := &driver.Result{Kind: driver.KindRows, Columns: cols, Rows: rows}
	if len(rows) > firstBatch {
		res.Rows, s.pending, res.HasMore = rows[:firstBatch], rows[firstBatch:], true
	}
	if res.Rows == nil {
		res.Rows = [][]any{}
	}
	return res
}

// encode 按回复类型与命令编码结果。
func (s *session) encode(cm *Command, argv [][]byte, reply any, firstBatch int) *driver.Result {
	switch x := reply.(type) {
	case nil:
		return textResult("(nil)")
	case string:
		if utf8.ValidString(x) && len(x) <= s.limit() {
			return textResult(x)
		}
		return s.rowsResult([]driver.Column{{Name: "value", Kind: "text"}}, [][]any{{s.cell(x)}}, firstBatch)
	case int64:
		return textResult("(integer) " + strconv.FormatInt(x, 10))
	case float64:
		return textResult("(double) " + driver.FormatFloat(x))
	case bool:
		if x {
			return textResult("(true)")
		}
		return textResult("(false)")
	case *big.Int:
		return textResult("(big number) " + x.String())
	case map[any]any:
		keys := make([]string, 0, len(x))
		vals := map[string]any{}
		simple := true
		for k, v := range x {
			ks := fmt.Sprint(k)
			keys = append(keys, ks)
			vals[ks] = v
			simple = simple && scalar(v)
		}
		if !simple {
			return &driver.Result{Kind: driver.KindDoc, Doc: toDoc(x)}
		}
		sort.Strings(keys)
		rows := make([][]any, len(keys))
		for i, k := range keys {
			rows[i] = []any{s.cell(k), s.cell(vals[k])}
		}
		return s.rowsResult([]driver.Column{{Name: "field", Kind: "text"}, {Name: "value", Kind: "text"}}, rows, firstBatch)
	case []any:
		switch replyShape(cm, argv) {
		case "field":
			if pairs, ok := pairsOf(x); ok {
				rows := make([][]any, len(pairs))
				for i, p := range pairs {
					rows[i] = []any{s.cell(p[0]), s.cell(p[1])}
				}
				return s.rowsResult([]driver.Column{{Name: "field", Kind: "text"}, {Name: "value", Kind: "text"}}, rows, firstBatch)
			}
		case "score":
			if pairs, ok := pairsOf(x); ok {
				rows := make([][]any, len(pairs))
				for i, p := range pairs {
					rows[i] = []any{s.cell(p[0]), s.cell(p[1])}
				}
				return s.rowsResult([]driver.Column{{Name: "member", Kind: "text"}, {Name: "score", Kind: "float"}}, rows, firstBatch)
			}
		case "stream":
			rows := make([][]any, 0, len(x))
			for _, e := range x {
				entry, ok := e.([]any)
				if !ok || len(entry) != 2 {
					return &driver.Result{Kind: driver.KindDoc, Doc: toDoc(x)}
				}
				rows = append(rows, []any{s.cell(entry[0]), driver.EncodeJSON(streamFields(entry[1]), s.limit())})
			}
			return s.rowsResult([]driver.Column{{Name: "id", Kind: "string"}, {Name: "fields", Kind: "json"}}, rows, firstBatch)
		}
		if allScalar(x) {
			rows := make([][]any, len(x))
			for i, v := range x {
				rows[i] = []any{strconv.Itoa(i + 1), s.cell(v)}
			}
			return s.rowsResult([]driver.Column{{Name: "#", Kind: "int"}, {Name: "value", Kind: "text"}}, rows, firstBatch)
		}
		return &driver.Result{Kind: driver.KindDoc, Doc: toDoc(x)}
	}
	return textResult(fmt.Sprint(reply))
}

// sortClients 按地址排序（集群主节点的顺序在游标里用到，要稳定）。
func sortClients(list []*goredis.Client) {
	sort.Slice(list, func(i, j int) bool { return list[i].Options().Addr < list[j].Options().Addr })
}
