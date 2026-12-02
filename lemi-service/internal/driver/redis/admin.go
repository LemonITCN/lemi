package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 对象树上的管理动作（docs/drivers/redis.md §10）：先预览命令，确认后执行。

func jsonValid(s string) bool { return json.Valid([]byte(s)) }

// actionParam 取动作参数的文本（数字按十进制）。
func actionParam(p map[string]any, k string) string {
	switch v := p[k].(type) {
	case string:
		return v
	case float64:
		if v == math.Trunc(v) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case nil:
		return ""
	}
	b, _ := json.Marshal(p[k])
	return string(b)
}

// lines 按行切分并去掉空行。
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// jsonText 把 JSON 值写成 Redis 里存的文本：字符串原样，其他写成 JSON。
func jsonText(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case nil:
		return "", errNoNull
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// newKeyArgs 新建键的命令参数（不含 TTL）：value 的写法见 docs/drivers/redis.md §10。
func newKeyArgs(t string, key []byte, value string) ([]any, error) {
	v := strings.TrimSpace(value)
	switch t {
	case "string":
		return []any{"SET", key, value, "NX"}, nil
	case "ReJSON-RL":
		if !jsonValid(v) {
			return nil, errors.New("值必须是合法的 JSON")
		}
		return []any{"JSON.SET", key, "$", v, "NX"}, nil
	case "hash", "stream":
		var obj map[string]any
		var pairs [][2]string
		if err := json.Unmarshal([]byte(v), &obj); err == nil {
			names := make([]string, 0, len(obj))
			for k := range obj {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				s, err := jsonText(obj[k])
				if err != nil {
					return nil, err
				}
				pairs = append(pairs, [2]string{k, s})
			}
		} else {
			for _, l := range lines(value) {
				f, val, ok := strings.Cut(strings.TrimSpace(l), " ")
				if !ok {
					f, val, ok = strings.Cut(strings.TrimSpace(l), "\t")
				}
				if !ok {
					return nil, errors.New("请写成 JSON 对象 {\"字段\": \"值\"}，或者每行「字段 值」")
				}
				pairs = append(pairs, [2]string{f, strings.TrimSpace(val)})
			}
		}
		if len(pairs) == 0 {
			return nil, errors.New("至少要有一个字段")
		}
		out := []any{"HSET", key}
		if t == "stream" {
			out = []any{"XADD", key, "*"}
		}
		for _, p := range pairs {
			out = append(out, p[0], p[1])
		}
		return out, nil
	case "list", "set":
		var arr []any
		var items []string
		if err := json.Unmarshal([]byte(v), &arr); err == nil && strings.HasPrefix(v, "[") {
			for _, e := range arr {
				s, err := jsonText(e)
				if err != nil {
					return nil, err
				}
				items = append(items, s)
			}
		} else {
			items = lines(value)
		}
		if len(items) == 0 {
			return nil, errors.New("至少要有一个元素")
		}
		out := []any{"RPUSH", key}
		if t == "set" {
			out = []any{"SADD", key}
		}
		for _, s := range items {
			out = append(out, s)
		}
		return out, nil
	case "zset":
		var obj map[string]any
		type zm struct {
			m string
			s float64
		}
		var members []zm
		if err := json.Unmarshal([]byte(v), &obj); err == nil {
			for m, sv := range obj {
				f, err := parseScore(fmt.Sprint(sv))
				if err != nil {
					return nil, err
				}
				members = append(members, zm{m, f})
			}
			sort.Slice(members, func(i, j int) bool { return members[i].m < members[j].m })
		} else {
			for _, l := range lines(value) {
				sv, m, ok := strings.Cut(strings.TrimSpace(l), " ")
				if !ok {
					return nil, errors.New("请写成 JSON 对象 {\"成员\": 分数}，或者每行「分数 成员」")
				}
				f, err := parseScore(sv)
				if err != nil {
					return nil, err
				}
				members = append(members, zm{strings.TrimSpace(m), f})
			}
		}
		if len(members) == 0 {
			return nil, errors.New("至少要有一个成员")
		}
		out := []any{"ZADD", key}
		for _, z := range members {
			out = append(out, formatScore(z.s), z.m)
		}
		return out, nil
	}
	return nil, fmt.Errorf("不支持的类型 %q", t)
}

// cmdText 命令参数的预览文本。
func cmdText(args []any) string { return newCmd(args...).text }

// PlanAction 实现 driver.ObjectAdmin。
func (c *Conn) PlanAction(ctx context.Context, req driver.ActionRequest) (*driver.Plan, error) {
	db, err := c.parseDB(req.Database)
	if err != nil {
		return nil, err
	}
	cl, err := c.client(db)
	if err != nil {
		return nil, err
	}
	key := rsyntax.DecodeKey(req.Table)
	switch req.Action {
	case driver.ActNewKey:
		return c.planNewKey(ctx, cl, req)
	case driver.ActRename:
		return c.planRename(ctx, cl, key, actionParam(req.Params, "new_name"))
	case driver.ActTTL:
		ttl, err := strconv.ParseInt(strings.TrimSpace(actionParam(req.Params, "ttl")), 10, 64)
		if err != nil {
			return nil, errors.New("TTL 必须是整数（秒），永不过期填 -1")
		}
		if n, _ := cl.Exists(ctx, string(key)).Result(); n == 0 {
			return nil, driver.ErrNotFound
		}
		args := []any{"PERSIST", key}
		switch {
		case ttl == -1:
		case ttl > 0:
			args = []any{"EXPIRE", key, ttl}
		default:
			return nil, errors.New("TTL 必须大于 0；永不过期填 -1")
		}
		return &driver.Plan{Atomic: true, Steps: []driver.PlanStep{{Text: cmdText(args), Run: c.runner(cl, args, nil)}}}, nil
	case driver.ActDrop:
		if n, _ := cl.Exists(ctx, string(key)).Result(); n == 0 {
			return nil, driver.ErrNotFound
		}
		one := int64(1)
		args := []any{"UNLINK", key}
		return &driver.Plan{Atomic: true, Count: &one, Warnings: []string{"删除后不能撤销"}, Steps: []driver.PlanStep{{Text: cmdText(args),
			Run: c.runner(cl, args, func(r any) error {
				if n, _ := r.(int64); n == 0 {
					return errors.New("键已经不存在")
				}
				return nil
			})}}}, nil
	case driver.ActDeleteKeys:
		pattern := strings.TrimSpace(actionParam(req.Params, "pattern"))
		if pattern == "" {
			pattern = req.Table
		}
		if pattern == "" {
			return nil, errors.New("请填写键模式（删除逻辑库里的全部键请用「清空库」）")
		}
		return c.planDeleteKeys(ctx, db, rsyntax.DecodeKey(pattern))
	case driver.ActFlush:
		return c.planFlush(ctx, db)
	}
	return nil, driver.ErrUnsupported
}

// runner 执行一条命令（执行前再检查一次只读）；check 可以检查回复。
func (c *Conn) runner(cl goredis.UniversalClient, args []any, check func(reply any) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := c.writable(); err != nil {
			return err
		}
		r, err := cl.Do(ctx, args...).Result()
		if err != nil && err != goredis.Nil {
			return friendly(err)
		}
		if check != nil {
			return check(r)
		}
		return nil
	}
}

func (c *Conn) planNewKey(ctx context.Context, cl goredis.UniversalClient, req driver.ActionRequest) (*driver.Plan, error) {
	name := actionParam(req.Params, "name")
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("请填写键名")
	}
	key := rsyntax.DecodeKey(name)
	t := strings.TrimSpace(actionParam(req.Params, "type"))
	if t == "" {
		t = "string"
	}
	if t == "json" {
		t = "ReJSON-RL"
	}
	args, err := newKeyArgs(t, key, actionParam(req.Params, "value"))
	if err != nil {
		return nil, err
	}
	if n, _ := cl.Exists(ctx, string(key)).Result(); n > 0 {
		return nil, fmt.Errorf("键 %s 已存在", rsyntax.EncodeKey(key))
	}
	plan := &driver.Plan{Atomic: false}
	plan.Steps = append(plan.Steps, driver.PlanStep{Text: cmdText(args), Run: func(ctx context.Context) error {
		if err := c.writable(); err != nil {
			return err
		}
		// SET / JSON.SET 带 NX；其他类型 WATCH 后确认键不存在再建
		if t == "string" || t == "ReJSON-RL" {
			r, err := cl.Do(ctx, args...).Result()
			if err == goredis.Nil || r == nil {
				return errors.New("键已存在")
			}
			return friendly(err)
		}
		err := cl.Watch(ctx, func(tx *goredis.Tx) error {
			if n, _ := tx.Exists(ctx, string(key)).Result(); n > 0 {
				return errors.New("键已存在")
			}
			_, err := tx.TxPipelined(ctx, func(p goredis.Pipeliner) error {
				p.Do(ctx, args...)
				return nil
			})
			return err
		}, string(key))
		if err == goredis.TxFailedErr {
			return errors.New("键已存在")
		}
		return friendly(err)
	}})
	ttlText := strings.TrimSpace(actionParam(req.Params, "ttl"))
	if ttlText != "" && ttlText != "-1" && ttlText != "0" {
		ttl, err := strconv.ParseInt(ttlText, 10, 64)
		if err != nil || ttl <= 0 {
			return nil, errors.New("TTL 必须是正整数（秒），不过期请留空")
		}
		ex := []any{"EXPIRE", key, ttl}
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: cmdText(ex), Run: c.runner(cl, ex, nil)})
	}
	if len(plan.Steps) == 1 {
		plan.Atomic = true
	}
	return plan, nil
}

func (c *Conn) planRename(ctx context.Context, cl goredis.UniversalClient, key []byte, to string) (*driver.Plan, error) {
	if strings.TrimSpace(to) == "" {
		return nil, errors.New("请填写新名称")
	}
	dst := rsyntax.DecodeKey(to)
	if string(dst) == string(key) {
		return &driver.Plan{}, nil
	}
	if n, _ := cl.Exists(ctx, string(key)).Result(); n == 0 {
		return nil, driver.ErrNotFound
	}
	if n, _ := cl.Exists(ctx, string(dst)).Result(); n > 0 {
		return nil, fmt.Errorf("键 %s 已存在", rsyntax.EncodeKey(dst))
	}
	if c.cluster != nil {
		s1, _ := cl.ClusterKeySlot(ctx, string(key)).Result()
		s2, _ := cl.ClusterKeySlot(ctx, string(dst)).Result()
		if s1 != s2 {
			res := &driver.DataApplyResult{FailedAt: -1}
			return &driver.Plan{Atomic: false, Warnings: []string{"新旧名字在集群的不同槽里：先复制再删除原来的键，不在同一事务里"},
				Steps: []driver.PlanStep{{Text: cmdText([]any{"DUMP", key}) + "\n" + cmdText([]any{"RESTORE", dst, "<剩余毫秒>", "<DUMP 的结果>"}) + "\n" + cmdText([]any{"UNLINK", key}),
					Run: func(ctx context.Context) error {
						if err := c.writable(); err != nil {
							return err
						}
						r, err := c.crossSlotRename(ctx, cl, string(key), string(dst), res)
						if err != nil {
							return err
						}
						if r.FailedAt >= 0 {
							return errors.New(r.Error)
						}
						return nil
					}}}}, nil
		}
	}
	args := []any{"RENAMENX", key, dst}
	return &driver.Plan{Atomic: true, Steps: []driver.PlanStep{{Text: cmdText(args), Run: c.runner(cl, args, func(r any) error {
		if n, _ := r.(int64); n == 0 {
			return errors.New("目标键已存在")
		}
		return nil
	})}}}, nil
}

// countCache 按模式删除的预览计数（执行时主干会再生成一次计划，60 秒内复用预览的结果，避免再扫一遍）。
type countEntry struct {
	n       int64
	partial bool
	sample  []string
	at      time.Time
}

// countCache 是每个 Conn 的预览计数缓存。
type countCache struct {
	mu sync.Mutex
	m  map[string]countEntry
}

func (cc *countCache) get(k string) (countEntry, bool) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	e, ok := cc.m[k]
	return e, ok && time.Since(e.at) < time.Minute
}

func (cc *countCache) put(k string, e countEntry) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.m == nil {
		cc.m = map[string]countEntry{}
	}
	for old, x := range cc.m {
		if time.Since(x.at) > time.Minute {
			delete(cc.m, old)
		}
	}
	cc.m[k] = e
}

func (cc *countCache) drop(k string) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	delete(cc.m, k)
}

// countMatches 完整扫描一遍，数出匹配的键（最多扫描 30 秒，超时数量为下限）。
func (c *Conn) countMatches(ctx context.Context, db int, pattern []byte) (countEntry, error) {
	ck := strconv.Itoa(db) + "\x00" + string(pattern)
	if e, ok := c.counts.get(ck); ok {
		return e, nil
	}
	ns, err := c.nodes(ctx, db)
	if err != nil {
		return countEntry{}, err
	}
	deadline := time.Now().Add(30 * time.Second)
	e := countEntry{at: time.Now()}
	seen := map[string]bool{}
outer:
	for _, n := range ns {
		cur := uint64(0)
		for {
			keys, next, err := n.c.Scan(ctx, cur, string(pattern), 1000).Result()
			if err != nil {
				return countEntry{}, friendly(err)
			}
			for _, k := range keys {
				if !seen[k] {
					seen[k] = true
					e.n++
					if len(e.sample) < 10 {
						e.sample = append(e.sample, rsyntax.EncodeKey([]byte(k)))
					}
				}
			}
			if next == 0 {
				break
			}
			cur = next
			if time.Now().After(deadline) {
				e.partial = true
				break outer
			}
		}
	}
	c.counts.put(ck, e)
	return e, nil
}

func (c *Conn) planDeleteKeys(ctx context.Context, db int, pattern []byte) (*driver.Plan, error) {
	e, err := c.countMatches(ctx, db, pattern)
	if err != nil {
		return nil, err
	}
	n := e.n
	plan := &driver.Plan{Atomic: false, Count: &n, Warnings: []string{"删除后不能撤销"}}
	if e.partial {
		plan.Warnings = append(plan.Warnings, "扫描超过 30 秒，匹配数量至少是 "+formatCount(n))
	}
	if len(e.sample) > 0 {
		plan.Warnings = append(plan.Warnings, "例如："+strings.Join(e.sample, "、"))
	}
	if n == 0 && !e.partial {
		return plan, nil
	}
	text := "SCAN 0 MATCH " + rsyntax.Arg(pattern) + " COUNT 1000 → UNLINK（逐批）"
	plan.Steps = []driver.PlanStep{{Text: text, Run: func(ctx context.Context) error {
		if err := c.writable(); err != nil {
			return err
		}
		c.counts.drop(strconv.Itoa(db) + "\x00" + string(pattern))
		_, err := c.deleteMatching(ctx, db, pattern)
		return err
	}}}
	return plan, nil
}

// deleteMatching 扫描并逐批 UNLINK 匹配的键（集群按主节点逐个扫描，一次一个键，避免跨槽）。
func (c *Conn) deleteMatching(ctx context.Context, db int, pattern []byte) (int64, error) {
	ns, err := c.nodes(ctx, db)
	if err != nil {
		return 0, err
	}
	var deleted int64
	for _, n := range ns {
		cur := uint64(0)
		for {
			keys, next, err := n.c.Scan(ctx, cur, string(pattern), 1000).Result()
			if err != nil {
				return deleted, friendly(err)
			}
			if len(keys) > 0 {
				cmds, err := n.c.Pipelined(ctx, func(p goredis.Pipeliner) error {
					if c.cluster != nil {
						for _, k := range keys {
							p.Unlink(ctx, k)
						}
					} else {
						p.Unlink(ctx, keys...)
					}
					return nil
				})
				if err != nil {
					return deleted, friendly(err)
				}
				for _, cmd := range cmds {
					if ic, ok := cmd.(*goredis.IntCmd); ok {
						deleted += ic.Val()
					}
				}
			}
			if next == 0 {
				break
			}
			cur = next
		}
	}
	return deleted, nil
}

func (c *Conn) planFlush(ctx context.Context, db int) (*driver.Plan, error) {
	ns, err := c.nodes(ctx, db)
	if err != nil {
		return nil, err
	}
	meta, err := c.serverInfo(ctx)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, n := range ns {
		v, err := n.c.DBSize(ctx).Result()
		if err != nil {
			return nil, friendly(err)
		}
		total += v
	}
	args := []any{"FLUSHDB"}
	if meta.atLeast(4, 0) {
		args = append(args, "ASYNC")
	}
	plan := &driver.Plan{Atomic: len(ns) == 1, Count: &total, Warnings: []string{"清空后不能撤销"}}
	for _, n := range ns {
		n := n
		text := cmdText(args)
		if c.cluster != nil {
			text += "（主节点 " + n.addr + "）"
		}
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: text, Run: c.runner(n.c, args, nil)})
	}
	return plan, nil
}

var _ driver.ObjectAdmin = (*Conn)(nil)
