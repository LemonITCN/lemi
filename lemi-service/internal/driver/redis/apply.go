package redis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 表格编辑（docs/drivers/redis.md §8.2）：WATCH 键 → 核对类型与旧值 → MULTI … EXEC 一次执行（atomic=true）。

var (
	errConflict = errors.New("该行已被别人修改或删除，请刷新后重试")
	errNoNull   = errors.New("Redis 没有 NULL，请输入空字符串")
)

// previewLimit 预览与审计里一个值最多显示的字节数。
const previewLimit = 512

// reader 是核对旧值时用的读命令（WATCH 之后的 Tx，或者预览时的普通客户端）。
type reader interface {
	goredis.Cmdable
	Do(ctx context.Context, args ...any) *goredis.Cmd
}

// applyCmd 是一条要执行的命令。
type applyCmd struct {
	args []any
	text string
}

// compiled 是一处修改编译出的命令；check 在 WATCH 之后、MULTI 之前核对旧值，返回要追加的命令。
// deferred 为真时 cmds 只用于预览，真正执行的命令由 check 返回（改字段名、改成员名要先取原值）。
type compiled struct {
	cmds     []applyCmd
	deferred bool
	creates  string // 键不存在时这处修改会创建的类型（空 = 要求键已存在）
	check    func(ctx context.Context, r reader) ([]applyCmd, error)
	rename   []byte // 改名的目标键（只能是最后一处修改）
}

func newCmd(parts ...any) applyCmd {
	texts := make([]string, len(parts))
	args := make([]any, len(parts))
	for i, p := range parts {
		switch x := p.(type) {
		case string:
			args[i], texts[i] = x, rsyntax.ArgPreview([]byte(x), previewLimit)
		case []byte:
			args[i], texts[i] = x, rsyntax.ArgPreview(x, previewLimit)
		case int64:
			s := strconv.FormatInt(x, 10)
			args[i], texts[i] = s, s
		case int:
			s := strconv.Itoa(x)
			args[i], texts[i] = s, s
		case float64:
			s := formatScore(x)
			args[i], texts[i] = s, s
		default:
			s := fmt.Sprint(x)
			args[i], texts[i] = s, rsyntax.ArgString(s)
		}
	}
	return applyCmd{args: args, text: strings.Join(texts, " ")}
}

// formatScore 分数的文本：最短往返表示，无穷大写 +inf / -inf。
func formatScore(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// wireBytes 把前端传回的单元格解析成值。
func wireBytes(v any) ([]byte, error) {
	w, err := driver.DecodeWire(v)
	if err != nil {
		return nil, err
	}
	switch x := w.(type) {
	case nil:
		return nil, errNoNull
	case string:
		return []byte(x), nil
	case []byte:
		return x, nil
	case bool:
		return []byte(strconv.FormatBool(x)), nil
	case driver.JSONValue:
		if raw, ok := x.V.(json.RawMessage); ok {
			return []byte(raw), nil // orderedChange 换上的原文：字段顺序与提交时一致
		}
		b, err := json.Marshal(x.V)
		if err != nil {
			return nil, err
		}
		return b, nil
	case driver.ExtValue:
		return []byte(x.V), nil
	case driver.NoneValue, driver.DefaultValue:
		return nil, errNoNull
	}
	return nil, errors.New("不支持的值")
}

// argBytes 取 args / key / values 里的一个值（必须有）。
func argBytes(m map[string]any, name string) ([]byte, error) {
	v, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("缺少 %s", name)
	}
	return wireBytes(v)
}

// jsonArg 取一个要写成 JSON 文本的值（JSON 文档）：$json 值或 JSON 文本字符串，去掉多余空白，字段顺序不变。
func jsonArg(m map[string]any, name string) ([]byte, error) {
	v, err := argBytes(m, name)
	if err != nil {
		return nil, err
	}
	return compactJSON(v)
}

// valueColumns Stream 通用新增时作为消息字段的列：values 里除 id 以外的列，按提交时的顺序（没有原文时按列名排序）。
func valueColumns(ch driver.DataChange) []string {
	var names []string
	if len(ch.Raw) > 0 {
		var top map[string]json.RawMessage
		if json.Unmarshal(ch.Raw, &top) == nil {
			for _, k := range orderedKeys(top["values"]) {
				if _, ok := ch.Values[k]; ok && k != "id" && !slices.Contains(names, k) {
					names = append(names, k)
				}
			}
		}
	}
	if len(names) == 0 {
		for k := range ch.Values {
			if k != "id" {
				names = append(names, k)
			}
		}
		sort.Strings(names)
	}
	return names
}

func argString(m map[string]any, name string) (string, bool) {
	v, ok := m[name]
	if !ok || v == nil {
		return "", false
	}
	b, err := wireBytes(v)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func argInt(m map[string]any, name string) (int64, error) {
	s, ok := argString(m, name)
	if !ok {
		return 0, fmt.Errorf("缺少 %s", name)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s 必须是整数", name)
	}
	return n, nil
}

func argScore(m map[string]any, name string) (float64, error) {
	s, ok := argString(m, name)
	if !ok {
		return 0, fmt.Errorf("缺少 %s", name)
	}
	return parseScore(s)
}

func parseScore(s string) (float64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "inf", "+inf":
		return math.Inf(1), nil
	case "-inf":
		return math.Inf(-1), nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) {
		return 0, fmt.Errorf("分数必须是数字：%s", s)
	}
	return f, nil
}

// oldBytes 旧值（没有、或被截断时 ok=false：不做比对）。
func oldBytes(m map[string]any, name string) ([]byte, bool) {
	v, has := m[name]
	if !has {
		return nil, false
	}
	if mm, isMap := v.(map[string]any); isMap {
		if _, trunc := mm["$trunc"]; trunc {
			return nil, false
		}
		if l, ok := mm["len"].(float64); ok {
			if b64, ok := mm["$bin"].(string); ok && float64(len(b64))*3/4 < l-3 {
				return nil, false // 被截断的二进制
			}
		}
	}
	b, err := wireBytes(v)
	if err != nil {
		return nil, false
	}
	return b, true
}

// fieldsOf Stream 消息的字段，按提交时的顺序：JSON 对象（$json 包装或直接写）、[[字段, 值], …]（同一字段可以出现多次），
// 或者这两种写法的 JSON 文本。值为原文时（orderedChange）保序；已经解码成 map 的（导入等没有原文的调用）按字段名排序。
func fieldsOf(v any) ([][2]string, error) {
	w, err := driver.DecodeWire(v)
	if err != nil {
		return nil, err
	}
	var text []byte
	switch x := w.(type) {
	case driver.JSONValue:
		switch y := x.V.(type) {
		case json.RawMessage:
			text = y
		case string:
			text = []byte(y)
		default:
			text, _ = json.Marshal(y) // encoding/json 写 map 时按键排序
		}
	case string:
		text = []byte(x)
	}
	pairs, err := streamPairs(text)
	if err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return nil, errors.New("消息至少要有一个字段")
	}
	out := make([][2]string, 0, len(pairs))
	for _, p := range pairs {
		s, err := fieldText(p.v)
		if err != nil {
			return nil, err
		}
		out = append(out, [2]string{p.k, s})
	}
	return out, nil
}

func xaddCmd(key string, id string, fields [][2]string) applyCmd {
	parts := []any{"XADD", key, id}
	for _, f := range fields {
		parts = append(parts, f[0], f[1])
	}
	return newCmd(parts...)
}

// randomMarker 列表占位删除用的唯一值。
func randomMarker() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "__lemi_deleted_" + hex.EncodeToString(b)
}

// sameJSON 两段 JSON 是否等价。
func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	return reflect.DeepEqual(x, y)
}

// compileChange 把一处修改编译成命令。t 是键现在的类型（none = 不存在）；marker 是本次提交列表占位删除共用的值。
func (c *Conn) compileChange(ch driver.DataChange, key string, t string, marker string, meta *serverMeta) (*compiled, error) {
	ch = orderedChange(ch)
	op := strings.ToLower(strings.TrimSpace(ch.Op))
	a := ch.Args
	if a == nil {
		a = map[string]any{}
	}
	switch op {
	case "update", "insert", "delete":
		return c.compileGeneric(op, ch, key, t, marker, meta)
	case "set":
		v, err := argBytes(a, "value")
		if err != nil {
			return nil, err
		}
		cp := &compiled{creates: "string"}
		keep := true
		if ttl, has := argString(a, "ttl"); has && ttl != "" && ttl != "-1" {
			n, err := strconv.ParseInt(ttl, 10, 64)
			if err != nil || n <= 0 {
				return nil, errors.New("ttl 必须是正整数（秒）")
			}
			cp.cmds, keep = []applyCmd{newCmd("SET", key, v, "EX", n)}, false
		} else {
			cp.cmds = []applyCmd{setKeepTTL(key, v, meta)}
		}
		if old, ok := oldBytes(ch.Old, "value"); ok {
			cp.check = func(ctx context.Context, r reader) ([]applyCmd, error) {
				cur, err := r.Get(ctx, key).Result()
				if err != nil || cur != string(old) {
					return nil, errConflict
				}
				return nil, nil
			}
		}
		if keep && !meta.atLeast(6, 0) {
			cp.check = keepTTLCheck(key, cp.check)
		}
		return cp, nil
	case "hset":
		f, err := argBytes(a, "field")
		if err != nil {
			return nil, err
		}
		v, err := argBytes(a, "value")
		if err != nil {
			return nil, err
		}
		return &compiled{creates: "hash", cmds: []applyCmd{newCmd("HSET", key, f, v)}}, nil
	case "hdel":
		f, err := argBytes(a, "field")
		if err != nil {
			if f, err = argBytes(ch.Key, "field"); err != nil {
				return nil, err
			}
		}
		return &compiled{cmds: []applyCmd{newCmd("HDEL", key, f)}}, nil
	case "lset":
		i, err := argInt(a, "index")
		if err != nil {
			return nil, err
		}
		v, err := argBytes(a, "value")
		if err != nil {
			return nil, err
		}
		cp := &compiled{cmds: []applyCmd{newCmd("LSET", key, i, v)}}
		cp.check = listCheck(key, i, ch.Old)
		return cp, nil
	case "lpush", "rpush":
		var vals [][]byte
		if list, ok := a["values"].([]any); ok {
			for _, x := range list {
				b, err := wireBytes(x)
				if err != nil {
					return nil, err
				}
				vals = append(vals, b)
			}
		} else {
			v, err := argBytes(a, "value")
			if err != nil {
				return nil, err
			}
			vals = [][]byte{v}
		}
		if len(vals) == 0 {
			return nil, errors.New("没有要插入的元素")
		}
		parts := []any{strings.ToUpper(op), key}
		for _, v := range vals {
			parts = append(parts, v)
		}
		return &compiled{creates: "list", cmds: []applyCmd{newCmd(parts...)}}, nil
	case "lrem":
		if _, has := a["index"]; has {
			i, err := argInt(a, "index")
			if err != nil {
				return nil, err
			}
			return &compiled{cmds: []applyCmd{newCmd("LSET", key, i, marker), newCmd("LREM", key, 0, marker)}, check: listCheck(key, i, ch.Old)}, nil
		}
		v, err := argBytes(a, "value")
		if err != nil {
			return nil, err
		}
		n := int64(0)
		if _, has := a["count"]; has {
			if n, err = argInt(a, "count"); err != nil {
				return nil, err
			}
		}
		return &compiled{cmds: []applyCmd{newCmd("LREM", key, n, v)}}, nil
	case "sadd", "srem":
		m, err := argBytes(a, "member")
		if err != nil {
			return nil, err
		}
		cp := &compiled{cmds: []applyCmd{newCmd(strings.ToUpper(op), key, m)}}
		if op == "sadd" {
			cp.creates = "set"
		}
		return cp, nil
	case "zadd":
		m, err := argBytes(a, "member")
		if err != nil {
			return nil, err
		}
		s, err := argScore(a, "score")
		if err != nil {
			return nil, err
		}
		return &compiled{creates: "zset", cmds: []applyCmd{newCmd("ZADD", key, s, m)}}, nil
	case "zrem":
		m, err := argBytes(a, "member")
		if err != nil {
			return nil, err
		}
		return &compiled{cmds: []applyCmd{newCmd("ZREM", key, m)}}, nil
	case "xadd":
		id := "*"
		if s, ok := argString(a, "id"); ok && strings.TrimSpace(s) != "" {
			id = strings.TrimSpace(s)
		}
		fields, err := fieldsOf(a["fields"])
		if err != nil {
			return nil, err
		}
		return &compiled{creates: "stream", cmds: []applyCmd{xaddCmd(key, id, fields)}}, nil
	case "xdel":
		id, ok := argString(a, "id")
		if !ok {
			if id, ok = argString(ch.Key, "id"); !ok {
				return nil, errors.New("缺少 id")
			}
		}
		return &compiled{cmds: []applyCmd{newCmd("XDEL", key, id)}, check: streamExists(key, id)}, nil
	case "expire":
		n, err := argInt(a, "ttl")
		if err != nil {
			return nil, err
		}
		if n == -1 {
			return &compiled{cmds: []applyCmd{newCmd("PERSIST", key)}}, nil
		}
		if n <= 0 {
			return nil, errors.New("TTL 必须大于 0；永不过期填 -1")
		}
		return &compiled{cmds: []applyCmd{newCmd("EXPIRE", key, n)}}, nil
	case "persist":
		return &compiled{cmds: []applyCmd{newCmd("PERSIST", key)}}, nil
	case "rename":
		to, err := argBytes(a, "new_name")
		if err != nil {
			return nil, err
		}
		dst := rsyntax.DecodeKey(string(to))
		if len(dst) == 0 && string(to) != `""` {
			return nil, errors.New("请填写新名称")
		}
		cmd := "RENAMENX"
		if s, _ := argString(a, "replace"); s == "true" || s == "1" {
			cmd = "RENAME"
		}
		return &compiled{cmds: []applyCmd{newCmd(cmd, key, dst)}, rename: dst}, nil
	case "json_set":
		path := "$"
		if p, ok := argString(a, "path"); ok && strings.TrimSpace(p) != "" {
			path = strings.TrimSpace(p)
		}
		v, err := jsonArg(a, "value")
		if err != nil {
			return nil, err
		}
		cp := &compiled{cmds: []applyCmd{newCmd("JSON.SET", key, path, v)}}
		if path == "$" || path == "." {
			cp.creates = "ReJSON-RL"
		}
		return cp, nil
	case "json_del":
		p, ok := argString(a, "path")
		if !ok || strings.TrimSpace(p) == "" {
			return nil, errors.New("缺少 path")
		}
		return &compiled{cmds: []applyCmd{newCmd("JSON.DEL", key, strings.TrimSpace(p))}}, nil
	case "xgroup_create":
		g, err := argBytes(a, "group")
		if err != nil {
			return nil, err
		}
		id := "$"
		if s, ok := argString(a, "id"); ok && strings.TrimSpace(s) != "" {
			id = strings.TrimSpace(s)
		}
		return &compiled{creates: "stream", cmds: []applyCmd{newCmd("XGROUP", "CREATE", key, g, id, "MKSTREAM")}}, nil
	case "xgroup_destroy":
		g, err := argBytes(a, "group")
		if err != nil {
			return nil, err
		}
		return &compiled{cmds: []applyCmd{newCmd("XGROUP", "DESTROY", key, g)}}, nil
	case "xgroup_setid":
		g, err := argBytes(a, "group")
		if err != nil {
			return nil, err
		}
		id, ok := argString(a, "id")
		if !ok {
			return nil, errors.New("缺少 id")
		}
		return &compiled{cmds: []applyCmd{newCmd("XGROUP", "SETID", key, g, strings.TrimSpace(id))}}, nil
	case "xgroup_delconsumer":
		g, err := argBytes(a, "group")
		if err != nil {
			return nil, err
		}
		cn, err := argBytes(a, "consumer")
		if err != nil {
			return nil, err
		}
		return &compiled{cmds: []applyCmd{newCmd("XGROUP", "DELCONSUMER", key, g, cn)}}, nil
	}
	return nil, fmt.Errorf("不支持的修改类型 %q", ch.Op)
}

// setKeepTTL 改字符串的值并保留过期时间（Redis 6.0 以下没有 KEEPTTL，由 keepTTLCheck 补上）。
func setKeepTTL(key string, v []byte, meta *serverMeta) applyCmd {
	if meta.atLeast(6, 0) {
		return newCmd("SET", key, v, "KEEPTTL")
	}
	return newCmd("SET", key, v)
}

// keepTTLCheck 老服务器：先取剩余毫秒数，改值后再设回去。
func keepTTLCheck(key string, prev func(ctx context.Context, r reader) ([]applyCmd, error)) func(ctx context.Context, r reader) ([]applyCmd, error) {
	return func(ctx context.Context, r reader) ([]applyCmd, error) {
		var extra []applyCmd
		if prev != nil {
			e, err := prev(ctx, r)
			if err != nil {
				return nil, err
			}
			extra = e
		}
		if d, err := r.PTTL(ctx, key).Result(); err == nil && d > 0 {
			extra = append(extra, newCmd("PEXPIRE", key, int64(d/time.Millisecond)))
		}
		return extra, nil
	}
}

// listCheck 列表某个位置的旧值核对（没有旧值时只核对下标在范围内）。
func listCheck(key string, i int64, old map[string]any) func(ctx context.Context, r reader) ([]applyCmd, error) {
	return func(ctx context.Context, r reader) ([]applyCmd, error) {
		cur, err := r.LIndex(ctx, key, i).Result()
		if err != nil {
			return nil, errConflict
		}
		if ov, ok := oldBytes(old, "value"); ok && cur != string(ov) {
			return nil, errConflict
		}
		return nil, nil
	}
}

func streamExists(key, id string) func(ctx context.Context, r reader) ([]applyCmd, error) {
	return func(ctx context.Context, r reader) ([]applyCmd, error) {
		msgs, err := r.XRangeN(ctx, key, id, id, 1).Result()
		if err != nil || len(msgs) == 0 {
			return nil, errConflict
		}
		return nil, nil
	}
}

// compileGeneric 表格的通用修改（update / insert / delete），按键的类型解释。
func (c *Conn) compileGeneric(op string, ch driver.DataChange, key, t, marker string, meta *serverMeta) (*compiled, error) {
	switch t {
	case "string":
		if op != "update" {
			return nil, errors.New("字符串只有一个值：请直接修改；删除整个键请用对象树的删除")
		}
		v, err := argBytes(ch.Set, "value")
		if err != nil {
			return nil, err
		}
		cp := &compiled{cmds: []applyCmd{setKeepTTL(key, v, meta)}}
		old, hasOld := oldBytes(ch.Old, "value")
		cp.check = func(ctx context.Context, r reader) ([]applyCmd, error) {
			cur, err := r.Get(ctx, key).Result()
			if err != nil || (hasOld && cur != string(old)) {
				return nil, errConflict
			}
			return nil, nil
		}
		if !meta.atLeast(6, 0) {
			cp.check = keepTTLCheck(key, cp.check)
		}
		return cp, nil
	case "hash":
		switch op {
		case "insert":
			f, err := argBytes(ch.Values, "field")
			if err != nil {
				return nil, err
			}
			v, err := argBytes(ch.Values, "value")
			if err != nil {
				return nil, err
			}
			return &compiled{creates: "hash", cmds: []applyCmd{newCmd("HSET", key, f, v)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
				if ok, _ := r.HExists(ctx, key, string(f)).Result(); ok {
					return nil, fmt.Errorf("字段 %s 已存在", rsyntax.ArgPreview(f, 64))
				}
				return nil, nil
			}}, nil
		case "delete":
			f, err := argBytes(ch.Key, "field")
			if err != nil {
				return nil, err
			}
			return &compiled{cmds: []applyCmd{newCmd("HDEL", key, f)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
				if ok, _ := r.HExists(ctx, key, string(f)).Result(); !ok {
					return nil, errConflict
				}
				return nil, nil
			}}, nil
		}
		f, err := argBytes(ch.Key, "field")
		if err != nil {
			return nil, err
		}
		newF := f
		if _, has := ch.Set["field"]; has {
			if newF, err = argBytes(ch.Set, "field"); err != nil {
				return nil, err
			}
		}
		var val []byte
		_, hasVal := ch.Set["value"]
		if hasVal {
			if val, err = argBytes(ch.Set, "value"); err != nil {
				return nil, err
			}
		}
		old, hasOld := oldBytes(ch.Old, "value")
		renamed := string(newF) != string(f)
		cp := &compiled{}
		if !renamed {
			cp.cmds = []applyCmd{newCmd("HSET", key, f, val)}
		}
		cp.check = func(ctx context.Context, r reader) ([]applyCmd, error) {
			cur, err := r.HGet(ctx, key, string(f)).Result()
			if err != nil || (hasOld && cur != string(old)) {
				return nil, errConflict
			}
			if !renamed {
				return nil, nil
			}
			if ok, _ := r.HExists(ctx, key, string(newF)).Result(); ok {
				return nil, fmt.Errorf("字段 %s 已存在", rsyntax.ArgPreview(newF, 64))
			}
			v := []byte(cur)
			if hasVal {
				v = val
			}
			return []applyCmd{newCmd("HDEL", key, f), newCmd("HSET", key, newF, v)}, nil
		}
		if renamed {
			// 预览：原值在执行时才取
			shown := val
			if !hasVal {
				shown = []byte("<原值>")
			}
			cp.cmds, cp.deferred = []applyCmd{newCmd("HDEL", key, f), newCmd("HSET", key, newF, shown)}, true
		}
		return cp, nil
	case "list":
		switch op {
		case "insert":
			v, err := argBytes(ch.Values, "value")
			if err != nil {
				return nil, err
			}
			return &compiled{creates: "list", cmds: []applyCmd{newCmd("RPUSH", key, v)}}, nil
		case "delete":
			i, err := argInt(ch.Key, "index")
			if err != nil {
				return nil, err
			}
			return &compiled{cmds: []applyCmd{newCmd("LSET", key, i, marker), newCmd("LREM", key, 0, marker)}, check: listCheck(key, i, ch.Old)}, nil
		}
		i, err := argInt(ch.Key, "index")
		if err != nil {
			return nil, err
		}
		v, err := argBytes(ch.Set, "value")
		if err != nil {
			return nil, err
		}
		return &compiled{cmds: []applyCmd{newCmd("LSET", key, i, v)}, check: listCheck(key, i, ch.Old)}, nil
	case "set":
		switch op {
		case "insert":
			m, err := argBytes(ch.Values, "member")
			if err != nil {
				return nil, err
			}
			return &compiled{creates: "set", cmds: []applyCmd{newCmd("SADD", key, m)}}, nil
		case "delete":
			m, err := argBytes(ch.Key, "member")
			if err != nil {
				return nil, err
			}
			return &compiled{cmds: []applyCmd{newCmd("SREM", key, m)}, check: setHas(key, m, true)}, nil
		}
		m, err := argBytes(ch.Key, "member")
		if err != nil {
			return nil, err
		}
		nm, err := argBytes(ch.Set, "member")
		if err != nil {
			return nil, err
		}
		if string(nm) == string(m) {
			return &compiled{}, nil
		}
		return &compiled{cmds: []applyCmd{newCmd("SREM", key, m), newCmd("SADD", key, nm)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
			if _, err := setHas(key, m, true)(ctx, r); err != nil {
				return nil, err
			}
			if ok, _ := r.SIsMember(ctx, key, string(nm)).Result(); ok {
				return nil, fmt.Errorf("成员 %s 已存在", rsyntax.ArgPreview(nm, 64))
			}
			return nil, nil
		}}, nil
	case "zset":
		switch op {
		case "insert":
			m, err := argBytes(ch.Values, "member")
			if err != nil {
				return nil, err
			}
			s, err := argScore(ch.Values, "score")
			if err != nil {
				return nil, err
			}
			return &compiled{creates: "zset", cmds: []applyCmd{newCmd("ZADD", key, s, m)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
				if _, err := r.ZScore(ctx, key, string(m)).Result(); err == nil {
					return nil, fmt.Errorf("成员 %s 已存在", rsyntax.ArgPreview(m, 64))
				}
				return nil, nil
			}}, nil
		case "delete":
			m, err := argBytes(ch.Key, "member")
			if err != nil {
				return nil, err
			}
			return &compiled{cmds: []applyCmd{newCmd("ZREM", key, m)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
				if _, err := r.ZScore(ctx, key, string(m)).Result(); err != nil {
					return nil, errConflict
				}
				return nil, nil
			}}, nil
		}
		m, err := argBytes(ch.Key, "member")
		if err != nil {
			return nil, err
		}
		nm := m
		if _, has := ch.Set["member"]; has {
			if nm, err = argBytes(ch.Set, "member"); err != nil {
				return nil, err
			}
		}
		var score float64
		_, hasScore := ch.Set["score"]
		if hasScore {
			if score, err = argScore(ch.Set, "score"); err != nil {
				return nil, err
			}
		}
		oldScore, hasOld := argString(ch.Old, "score")
		check := func(ctx context.Context, r reader) (float64, error) {
			cur, err := r.ZScore(ctx, key, string(m)).Result()
			if err != nil {
				return 0, errConflict
			}
			if hasOld {
				if want, err := parseScore(oldScore); err == nil && want != cur {
					return 0, errConflict
				}
			}
			return cur, nil
		}
		if string(nm) == string(m) {
			if !hasScore {
				return &compiled{}, nil
			}
			return &compiled{cmds: []applyCmd{newCmd("ZADD", key, "XX", score, m)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
				_, err := check(ctx, r)
				return nil, err
			}}, nil
		}
		shown := "<原分数>"
		if hasScore {
			shown = formatScore(score)
		}
		cp := &compiled{cmds: []applyCmd{newCmd("ZREM", key, m), newCmd("ZADD", key, shown, nm)}, deferred: true}
		cp.check = func(ctx context.Context, r reader) ([]applyCmd, error) {
			cur, err := check(ctx, r)
			if err != nil {
				return nil, err
			}
			if _, err := r.ZScore(ctx, key, string(nm)).Result(); err == nil {
				return nil, fmt.Errorf("成员 %s 已存在", rsyntax.ArgPreview(nm, 64))
			}
			s := cur
			if hasScore {
				s = score
			}
			return []applyCmd{newCmd("ZREM", key, m), newCmd("ZADD", key, s, nm)}, nil
		}
		return cp, nil
	case "stream":
		switch op {
		case "insert":
			id := "*"
			if s, ok := argString(ch.Values, "id"); ok && strings.TrimSpace(s) != "" {
				id = strings.TrimSpace(s)
			}
			var fields [][2]string
			if fv, has := ch.Values["fields"]; has {
				f, err := fieldsOf(fv)
				if err != nil {
					return nil, err
				}
				fields = f
			} else {
				for _, k := range valueColumns(ch) {
					v, err := wireBytes(ch.Values[k])
					if err != nil {
						return nil, err
					}
					fields = append(fields, [2]string{k, string(v)})
				}
			}
			if len(fields) == 0 {
				return nil, errors.New("消息至少要有一个字段")
			}
			return &compiled{creates: "stream", cmds: []applyCmd{xaddCmd(key, id, fields)}}, nil
		case "delete":
			id, ok := argString(ch.Key, "id")
			if !ok {
				return nil, errors.New("缺少 id")
			}
			return &compiled{cmds: []applyCmd{newCmd("XDEL", key, id)}, check: streamExists(key, id)}, nil
		}
		return nil, errors.New("Stream 的消息不能修改，只能新增或删除")
	case "ReJSON-RL":
		if op != "update" {
			return nil, errors.New("JSON 文档请直接修改；删除整个键请用对象树的删除")
		}
		v, err := jsonArg(ch.Set, "json")
		if err != nil {
			return nil, err
		}
		old, hasOld := oldBytes(ch.Old, "json")
		return &compiled{cmds: []applyCmd{newCmd("JSON.SET", key, "$", v)}, check: func(ctx context.Context, r reader) ([]applyCmd, error) {
			if !hasOld {
				return nil, nil
			}
			cur, err := r.Do(ctx, "JSON.GET", key).Text()
			if err != nil || !sameJSON([]byte(cur), old) {
				return nil, errConflict
			}
			return nil, nil
		}}, nil
	case "none":
		return nil, errors.New("键不存在")
	}
	return nil, fmt.Errorf("键的类型是 %s，不能在表格里修改", t)
}

func setHas(key string, m []byte, want bool) func(ctx context.Context, r reader) ([]applyCmd, error) {
	return func(ctx context.Context, r reader) ([]applyCmd, error) {
		ok, err := r.SIsMember(ctx, key, string(m)).Result()
		if err != nil || ok != want {
			return nil, errConflict
		}
		return nil, nil
	}
}

// ApplyData 实现 driver.DataEditor。
func (c *Conn) ApplyData(ctx context.Context, req driver.DataApply) (*driver.DataApplyResult, error) {
	if !req.DryRun {
		if err := c.writable(); err != nil {
			return nil, err
		}
	}
	db, err := c.parseDB(req.Database)
	if err != nil {
		return nil, err
	}
	cl, err := c.client(db)
	if err != nil {
		return nil, err
	}
	meta, err := c.serverInfo(ctx)
	if err != nil {
		return nil, err
	}
	key := rsyntax.DecodeKeyString(req.Table)
	res := &driver.DataApplyResult{FailedAt: -1, Atomic: true, Statements: []string{}}
	fail := func(i int, err error) (*driver.DataApplyResult, error) {
		res.FailedAt, res.Error, res.Applied = i, err.Error(), 0
		return res, nil
	}
	t, err := cl.Type(ctx, key).Result()
	if err != nil {
		return nil, friendly(err)
	}
	marker := randomMarker()
	list := make([]*compiled, len(req.Changes))
	for i, ch := range req.Changes {
		cp, err := c.compileChange(ch, key, t, marker, meta)
		if err != nil {
			// 预览也要把能编译的命令列出来，失败的这一处标出来
			return fail(i, fmt.Errorf("第 %d 处修改：%w", i+1, err))
		}
		if cp.rename != nil && i != len(req.Changes)-1 {
			return fail(i, errors.New("改名必须是最后一处修改"))
		}
		list[i] = cp
	}
	// 列表的占位删除：同一次提交共用一个占位值，LREM 只做一次、放在全部命令之后（之前的下标都还是原来的位置）
	isRem := func(cmd applyCmd) bool { return len(cmd.args) == 4 && cmd.args[0] == "LREM" && cmd.args[3] == marker }
	var rem *applyCmd
	for _, cp := range list {
		kept := cp.cmds[:0]
		for _, cmd := range cp.cmds {
			if isRem(cmd) {
				c := cmd
				rem = &c
				continue
			}
			kept = append(kept, cmd)
		}
		cp.cmds = kept
	}
	if rem != nil {
		last := list[len(list)-1]
		last.cmds = append(last.cmds, *rem)
		if last.deferred {
			// 推迟的命令由 check 返回：把 LREM 接在它后面
			prev := last.check
			last.check = func(ctx context.Context, r reader) ([]applyCmd, error) {
				extra, err := prev(ctx, r)
				return append(extra, *rem), err
			}
		}
	}
	for _, cp := range list {
		texts := make([]string, len(cp.cmds))
		for j, cmd := range cp.cmds {
			texts[j] = cmd.text
		}
		res.Statements = append(res.Statements, strings.Join(texts, "\n"))
	}
	if req.DryRun {
		return res, nil
	}
	// 键类型：第一处修改决定键不存在时创建成什么
	want := t
	if t == "none" {
		for _, cp := range list {
			if cp.creates != "" {
				want = cp.creates
				break
			}
		}
		if want == "none" {
			return fail(0, errors.New("键不存在"))
		}
	}
	for i, cp := range list {
		if cp.creates != "" && cp.creates != want {
			return fail(i, fmt.Errorf("键的类型是 %s，不能执行这处修改", want))
		}
	}
	// 集群里改名到另一个槽：DUMP + RESTORE + DEL（不在同一事务里）
	if last := list[len(list)-1]; last.rename != nil && c.cluster != nil {
		s1, _ := cl.ClusterKeySlot(ctx, key).Result()
		s2, _ := cl.ClusterKeySlot(ctx, string(last.rename)).Result()
		if s1 != s2 {
			if len(list) > 1 {
				return fail(len(list)-1, errors.New("集群里跨槽改名要单独提交"))
			}
			return c.crossSlotRename(ctx, cl, key, string(last.rename), res)
		}
	}
	keys := []string{key}
	if last := list[len(list)-1]; last.rename != nil {
		keys = append(keys, string(last.rename))
	}
	var replies []goredis.Cmder
	var owner []int // 每条命令属于第几处修改
	failedAt := -1
	err = cl.Watch(ctx, func(tx *goredis.Tx) error {
		cur, err := tx.Type(ctx, key).Result()
		if err != nil {
			return err
		}
		if cur != t {
			failedAt = 0
			return errConflict
		}
		var all []applyCmd
		owner = owner[:0]
		for i, cp := range list {
			cmds := cp.cmds
			if cp.deferred {
				cmds = nil
			}
			if cp.check != nil {
				extra, err := cp.check(ctx, tx)
				if err != nil {
					failedAt = i
					return err
				}
				cmds = append(append([]applyCmd{}, cmds...), extra...)
			}
			if cp.rename != nil && len(cmds) > 0 && cmds[0].args[0] == "RENAMENX" {
				if n, _ := tx.Exists(ctx, string(cp.rename)).Result(); n > 0 {
					failedAt = i
					return errors.New("目标键已存在")
				}
			}
			for _, cmd := range cmds {
				all = append(all, cmd)
				owner = append(owner, i)
			}
		}
		replies, err = tx.TxPipelined(ctx, func(p goredis.Pipeliner) error {
			for _, cmd := range all {
				p.Do(ctx, cmd.args...)
			}
			return nil
		})
		return err
	}, keys...)
	if err == goredis.TxFailedErr {
		return fail(0, errors.New("提交前该键被别人修改了，所有修改都没有生效，请刷新后重试"))
	}
	if failedAt >= 0 {
		return fail(failedAt, fmt.Errorf("第 %d 处修改没有生效：%w", failedAt+1, err))
	}
	if err != nil {
		// EXEC 里个别命令执行期出错（例如内存不足）：Redis 不回滚已执行的命令，如实报告
		for i, r := range replies {
			if r.Err() != nil && r.Err() != goredis.Nil && i < len(owner) {
				res.Atomic = false
				res.FailedAt, res.Error, res.Applied = owner[i], r.Err().Error(), owner[i]
				return res, nil
			}
		}
		return nil, friendly(err)
	}
	for _, r := range replies {
		if cmd, ok := r.(*goredis.Cmd); ok && len(cmd.Args()) > 0 && fmt.Sprint(cmd.Args()[0]) == "XADD" {
			if id, err := cmd.Text(); err == nil {
				res.InsertedKeys = append(res.InsertedKeys, id)
			}
		}
	}
	res.Applied = len(req.Changes)
	return res, nil
}

// crossSlotRename 集群里改名到另一个槽：DUMP + RESTORE（目标存在时失败）+ DEL，三步，不在同一事务里。
func (c *Conn) crossSlotRename(ctx context.Context, cl goredis.UniversalClient, from, to string, res *driver.DataApplyResult) (*driver.DataApplyResult, error) {
	res.Atomic = false
	payload, err := cl.Dump(ctx, from).Result()
	if err == goredis.Nil {
		res.FailedAt, res.Error = 0, "键不存在"
		return res, nil
	}
	if err != nil {
		return nil, friendly(err)
	}
	ttl, err := cl.PTTL(ctx, from).Result()
	if err != nil {
		return nil, friendly(err)
	}
	ms := int64(0)
	if ttl > 0 {
		ms = int64(ttl / time.Millisecond)
	}
	if err := cl.Restore(ctx, to, time.Duration(ms)*time.Millisecond, payload).Err(); err != nil {
		res.FailedAt, res.Error = 0, "复制到新名字失败："+err.Error()
		return res, nil
	}
	if err := cl.Unlink(ctx, from).Err(); err != nil {
		res.FailedAt, res.Error = 0, "已复制到新名字，但删除原来的键失败："+err.Error()
		return res, nil
	}
	res.Applied = 1
	return res, nil
}

var _ driver.DataEditor = (*Conn)(nil)
