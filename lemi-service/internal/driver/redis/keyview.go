package redis

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 键视图（docs/drivers/redis.md §8.1、§8.3）：/data/query 打开一个键，按类型展开成行；/data/cell 取完整值。

func col(name, kind, table, db string, pk bool) driver.Column {
	return driver.Column{Name: name, Kind: kind, Origin: name, Table: table, Database: db, PK: pk}
}

// cellOf 编码一段可能被截断的值：b 是取回来的前若干字节，total 是完整长度。
func cellOf(b []byte, total, limit int) any {
	if limit <= 0 {
		limit = driver.MaxCellBytes
	}
	if total <= len(b) && total <= limit {
		return driver.EncodeCell(b, "", limit)
	}
	if len(b) > limit {
		b = b[:limit]
	}
	cut := len(b)
	for cut > 0 && cut > len(b)-utf8.UTFMax && !utf8.RuneStart(b[cut-1]) {
		cut--
	}
	if cut > 0 && !utf8.FullRune(b[cut-1:]) {
		cut--
	}
	if utf8.Valid(b[:cut]) {
		return driver.TruncValue{Text: string(b[:cut]), Len: total}
	}
	return driver.BinValue{B64: base64.StdEncoding.EncodeToString(b), Len: total}
}

// keyColumns 各类型键视图的列与编辑键。
func keyColumns(t, table, db string) ([]driver.Column, []string) {
	switch t {
	case "string":
		return []driver.Column{col("value", "text", table, db, false)}, []string{}
	case "hash":
		return []driver.Column{col("field", "text", table, db, true), col("value", "text", table, db, false)}, []string{"field"}
	case "list":
		return []driver.Column{col("index", "int", table, db, true), col("value", "text", table, db, false)}, []string{"index"}
	case "set":
		return []driver.Column{col("member", "text", table, db, true)}, []string{"member"}
	case "zset":
		return []driver.Column{col("member", "text", table, db, true), col("score", "float", table, db, false)}, []string{"member"}
	case "stream":
		return []driver.Column{col("id", "string", table, db, true), col("fields", "json", table, db, false)}, []string{"id"}
	case "ReJSON-RL":
		return []driver.Column{col("json", "json", table, db, false)}, []string{}
	}
	return []driver.Column{{Name: "info", Kind: "text"}}, nil
}

// keyInfo 键视图上方的键信息；键不存在返回 ErrNotFound。
func (c *Conn) keyInfo(ctx context.Context, cl goredis.UniversalClient, key string) (*driver.KeyInfo, error) {
	var typ *goredis.StatusCmd
	var ttl *goredis.DurationCmd
	var enc *goredis.StringCmd
	var mem *goredis.IntCmd
	_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		typ = p.Type(ctx, key)
		ttl = p.TTL(ctx, key)
		enc = p.ObjectEncoding(ctx, key)
		mem = p.MemoryUsage(ctx, key)
		return nil
	})
	if err := typ.Err(); err != nil {
		return nil, friendly(err)
	}
	ki := &driver.KeyInfo{Type: typ.Val(), TTL: -1}
	if ki.Type == "none" || ki.Type == "" {
		return nil, driver.ErrNotFound
	}
	if d, err := ttl.Result(); err == nil {
		switch {
		case d == -2:
			return nil, driver.ErrNotFound
		case d >= 0:
			ki.TTL = int64(d / time.Second)
		}
	}
	ki.Encoding, _ = enc.Result()
	ki.Memory, _ = mem.Result()
	var n int64
	var err error
	switch ki.Type {
	case "string":
		n, err = cl.StrLen(ctx, key).Result()
	case "hash":
		n, err = cl.HLen(ctx, key).Result()
	case "list":
		n, err = cl.LLen(ctx, key).Result()
	case "set":
		n, err = cl.SCard(ctx, key).Result()
	case "zset":
		n, err = cl.ZCard(ctx, key).Result()
	case "stream":
		n, err = cl.XLen(ctx, key).Result()
		ki.Extra = c.streamExtra(ctx, cl, key)
	case "ReJSON-RL":
		if t, e := cl.Do(ctx, "JSON.TYPE", key).Result(); e == nil {
			ki.Extra = map[string]any{"json_type": firstString(t)}
		}
	}
	if err != nil && err != goredis.Nil {
		return nil, friendly(err)
	}
	ki.Length = n
	if ki.Type == "hash" && strings.HasSuffix(ki.Encoding, "_ex") {
		ki.Extra = map[string]any{"field_ttl": true}
	}
	return ki, nil
}

func firstString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) > 0 {
			return firstString(x[0])
		}
	}
	return fmt.Sprint(v)
}

// streamExtra Stream 的消费组侧栏：XINFO STREAM、XINFO GROUPS 与各组的消费者（最多 50 个组、每组 50 个消费者）。
func (c *Conn) streamExtra(ctx context.Context, cl goredis.UniversalClient, key string) map[string]any {
	out := map[string]any{}
	if r, err := cl.Do(ctx, "XINFO", "STREAM", key).Result(); err == nil {
		m := toKV(r)
		for _, f := range []string{"first-entry", "last-entry"} {
			if e, ok := m[f].([]any); ok && len(e) > 0 {
				out[strings.TrimSuffix(f, "-entry")+"_id"] = fmt.Sprint(e[0])
			}
		}
		for f, k := range map[string]string{"last-generated-id": "last_generated_id", "max-deleted-entry-id": "max_deleted_entry_id",
			"entries-added": "entries_added", "radix-tree-keys": "radix_tree_keys", "recorded-first-entry-id": "recorded_first_entry_id"} {
			if v, ok := m[f]; ok {
				out[k] = toDoc(v)
			}
		}
	}
	groups := []any{}
	if r, err := cl.Do(ctx, "XINFO", "GROUPS", key).Result(); err == nil {
		list, _ := r.([]any)
		for i, g := range list {
			if i >= 50 {
				break
			}
			m := toKV(g)
			name := fmt.Sprint(m["name"])
			grp := map[string]any{"name": docString(name), "consumers": toDoc(m["consumers"]), "pending": toDoc(m["pending"]),
				"last_delivered_id": toDoc(m["last-delivered-id"]), "entries_read": toDoc(m["entries-read"]), "lag": toDoc(m["lag"])}
			cons := []any{}
			if cr, err := cl.Do(ctx, "XINFO", "CONSUMERS", key, name).Result(); err == nil {
				cl2, _ := cr.([]any)
				for j, co := range cl2 {
					if j >= 50 {
						break
					}
					cm := toKV(co)
					cons = append(cons, map[string]any{"name": docString(fmt.Sprint(cm["name"])), "pending": toDoc(cm["pending"]),
						"idle_ms": toDoc(cm["idle"]), "inactive_ms": toDoc(cm["inactive"])})
				}
			}
			grp["consumer_list"] = cons
			groups = append(groups, grp)
		}
	}
	out["groups"] = groups
	return out
}

// toKV 把 RESP3 映射或 RESP2 的平铺数组转成 名 → 值。
func toKV(v any) map[string]any {
	out := map[string]any{}
	switch x := v.(type) {
	case map[any]any:
		for k, e := range x {
			out[fmt.Sprint(k)] = e
		}
	case []any:
		for i := 0; i+1 < len(x); i += 2 {
			out[fmt.Sprint(x[i])] = x[i+1]
		}
	}
	return out
}

// memberMatch 字段 / 成员的过滤（与对象树的过滤同一规则）：没有通配符为「包含、不区分大小写」。
func memberMatch(where string) string {
	where = strings.TrimSpace(where)
	if where == "" {
		return ""
	}
	if rsyntax.HasGlob(where) {
		return where
	}
	return string(rsyntax.CaseInsensitiveContains(where))
}

// scanMembers HSCAN / SSCAN / ZSCAN 一页：凑够 limit 个或扫完（最多 3 秒）。返回平铺的元素与下一页的游标（"" = 扫完）。
func scanMembers(ctx context.Context, cl goredis.UniversalClient, cmd, key, cursor, match string, limit, width int) ([]string, string, error) {
	cur := uint64(0)
	if cursor != "" {
		n, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			return nil, "", errors.New("游标不对，请刷新后重试")
		}
		cur = n
	}
	deadline := time.Now().Add(3 * time.Second)
	seen := map[string]bool{}
	var out []string
	for {
		var items []string
		var next uint64
		var err error
		switch cmd {
		case "HSCAN":
			items, next, err = cl.HScan(ctx, key, cur, match, int64(limit)).Result()
		case "SSCAN":
			items, next, err = cl.SScan(ctx, key, cur, match, int64(limit)).Result()
		default:
			items, next, err = cl.ZScan(ctx, key, cur, match, int64(limit)).Result()
		}
		if err != nil {
			return nil, "", friendly(err)
		}
		for i := 0; i+width <= len(items); i += width {
			if seen[items[i]] {
				continue
			}
			seen[items[i]] = true
			out = append(out, items[i:i+width]...)
		}
		cur = next
		if next == 0 {
			return out, "", nil
		}
		if len(out)/width >= limit || time.Now().After(deadline) {
			return out, strconv.FormatUint(next, 10), nil
		}
	}
}

// BrowseData 实现 driver.DataBrowser：打开一个键。
func (c *Conn) BrowseData(ctx context.Context, q driver.DataRequest) (*driver.DataPage, error) {
	db, err := c.parseDB(q.Database)
	if err != nil {
		return nil, err
	}
	cl, err := c.client(db)
	if err != nil {
		return nil, err
	}
	key := rsyntax.DecodeKeyString(q.Table)
	ki, err := c.keyInfo(ctx, cl, key)
	if err != nil {
		return nil, err
	}
	dbName := strconv.Itoa(db)
	limit := q.Limit
	if limit <= 0 {
		limit = 500
	}
	cellLimit := q.CellLimit
	if cellLimit <= 0 {
		cellLimit = driver.MaxCellBytes
	}
	cols, keyCols := keyColumns(ki.Type, q.Table, dbName)
	res := &driver.Result{Kind: driver.KindRows, Columns: cols, Rows: [][]any{}}
	switch ki.Type {
	case "string":
		var b string
		if ki.Length <= int64(cellLimit) {
			b, err = cl.Get(ctx, key).Result()
		} else {
			b, err = cl.GetRange(ctx, key, 0, int64(cellLimit)-1).Result()
		}
		if err != nil && err != goredis.Nil {
			return nil, friendly(err)
		}
		res.Rows = append(res.Rows, []any{cellOf([]byte(b), int(ki.Length), cellLimit)})
	case "hash", "set":
		cmd, width := "HSCAN", 2
		if ki.Type == "set" {
			cmd, width = "SSCAN", 1
		}
		items, next, err := scanMembers(ctx, cl, cmd, key, q.Cursor, memberMatch(q.Where), limit, width)
		if err != nil {
			return nil, err
		}
		for i := 0; i+width <= len(items); i += width {
			row := make([]any, width)
			for j := range row {
				row[j] = encodeValue(items[i+j], cellLimit)
			}
			res.Rows = append(res.Rows, row)
		}
		res.Cursor, res.HasMore = next, next != ""
	case "list":
		if strings.TrimSpace(q.Where) != "" {
			return nil, errors.New("列表不支持按值筛选")
		}
		off := int64(max(q.Offset, 0))
		items, err := cl.LRange(ctx, key, off, off+int64(limit)-1).Result()
		if err != nil {
			return nil, friendly(err)
		}
		for i, v := range items {
			res.Rows = append(res.Rows, []any{strconv.FormatInt(off+int64(i), 10), encodeValue(v, cellLimit)})
		}
		res.HasMore = off+int64(len(items)) < ki.Length
	case "zset":
		if m := memberMatch(q.Where); m != "" {
			items, next, err := scanMembers(ctx, cl, "ZSCAN", key, q.Cursor, m, limit, 2)
			if err != nil {
				return nil, err
			}
			for i := 0; i+2 <= len(items); i += 2 {
				res.Rows = append(res.Rows, []any{encodeValue(items[i], cellLimit), items[i+1]})
			}
			res.Cursor, res.HasMore = next, next != ""
			break
		}
		off := int64(max(q.Offset, 0))
		desc := strings.EqualFold(strings.TrimSpace(q.OrderBy), "score:desc")
		var zs []goredis.Z
		if desc {
			zs, err = cl.ZRevRangeWithScores(ctx, key, off, off+int64(limit)-1).Result()
		} else {
			zs, err = cl.ZRangeWithScores(ctx, key, off, off+int64(limit)-1).Result()
		}
		if err != nil {
			return nil, friendly(err)
		}
		for _, z := range zs {
			res.Rows = append(res.Rows, []any{encodeValue(z.Member, cellLimit), driver.FormatFloat(z.Score)})
		}
		res.HasMore = off+int64(len(zs)) < ki.Length
	case "stream":
		desc := strings.EqualFold(strings.TrimSpace(q.OrderBy), "id:desc")
		var msgs []streamMsg
		if desc {
			end := "+"
			if q.Cursor != "" {
				end = q.Cursor
			}
			msgs, err = xrange(ctx, cl, "XREVRANGE", key, end, "-", int64(limit)+1)
		} else {
			start := "-"
			if q.Cursor != "" {
				start = q.Cursor
			}
			msgs, err = xrange(ctx, cl, "XRANGE", key, start, "+", int64(limit)+1)
		}
		if err != nil {
			return nil, friendly(err)
		}
		if len(msgs) > limit {
			res.Cursor, res.HasMore = msgs[limit].ID, true
			msgs = msgs[:limit]
		}
		for _, m := range msgs {
			res.Rows = append(res.Rows, []any{m.ID, driver.EncodeJSON(m.Fields, cellLimit)})
		}
	case "ReJSON-RL":
		text, err := cl.Do(ctx, "JSON.GET", key).Text()
		if err != nil {
			return nil, friendly(err)
		}
		ki.Length = int64(len(text))
		if json.Valid([]byte(text)) {
			res.Rows = append(res.Rows, []any{driver.EncodeJSON(json.RawMessage(text), cellLimit)})
		} else {
			res.Rows = append(res.Rows, []any{encodeValue(text, cellLimit)})
		}
	default:
		res.Rows = append(res.Rows, []any{"该类型（" + ki.Type + "）不能在表格里查看，请在控制台用它的命令"})
		res.Editable = &driver.Editable{OK: false, Reason: "该类型不能在表格里编辑"}
		return &driver.DataPage{Result: res, KeyInfo: ki}, nil
	}
	res.Editable = &driver.Editable{OK: !c.readOnly, Database: dbName, Table: q.Table, Key: keyCols}
	if c.readOnly {
		res.Editable.Reason = "只读连接"
	}
	return &driver.DataPage{Result: res, KeyInfo: ki}, nil
}

// streamMsg 是一条 Stream 消息（字段保持原来的顺序）。
type streamMsg struct {
	ID     string
	Fields orderedObject
}

// xrange 用原始回复读消息（go-redis 的 XMessage 把字段放进映射，会丢掉顺序）。cmd 为 XRANGE 或 XREVRANGE。
func xrange(ctx context.Context, cl goredis.UniversalClient, cmd, key, from, to string, count int64) ([]streamMsg, error) {
	r, err := cl.Do(ctx, cmd, key, from, to, "COUNT", count).Result()
	if err != nil {
		return nil, err
	}
	list, _ := r.([]any)
	out := make([]streamMsg, 0, len(list))
	for _, e := range list {
		entry, ok := e.([]any)
		if !ok || len(entry) != 2 {
			continue
		}
		out = append(out, streamMsg{ID: fmt.Sprint(entry[0]), Fields: streamFields(entry[1])})
	}
	return out, nil
}

// CountData 实现 driver.DataBrowser：键的元素个数（有 where 时按模式扫描计数）。
func (c *Conn) CountData(ctx context.Context, q driver.DataRequest) (int64, error) {
	db, err := c.parseDB(q.Database)
	if err != nil {
		return 0, err
	}
	cl, err := c.client(db)
	if err != nil {
		return 0, err
	}
	key := rsyntax.DecodeKeyString(q.Table)
	ki, err := c.keyInfo(ctx, cl, key)
	if err != nil {
		return 0, err
	}
	m := memberMatch(q.Where)
	if m == "" || (ki.Type != "hash" && ki.Type != "set" && ki.Type != "zset") {
		return ki.Length, nil
	}
	cmd, width := map[string]string{"hash": "HSCAN", "set": "SSCAN", "zset": "ZSCAN"}[ki.Type], 2
	if ki.Type == "set" {
		width = 1
	}
	var n int64
	cursor := ""
	for {
		items, next, err := scanMembers(ctx, cl, cmd, key, cursor, m, 1000, width)
		if err != nil {
			return 0, err
		}
		n += int64(len(items) / width)
		if next == "" {
			return n, nil
		}
		cursor = next
	}
}

// ReadCell 实现 driver.CellReader：取一个值的完整内容（上限 req.Limit）。
func (c *Conn) ReadCell(ctx context.Context, req driver.CellRequest) (any, driver.Column, error) {
	colInfo := driver.Column{Name: req.Column, Kind: "text", Origin: req.Column, Table: req.Table, Database: req.Database}
	db, err := c.parseDB(req.Database)
	if err != nil {
		return nil, colInfo, err
	}
	cl, err := c.client(db)
	if err != nil {
		return nil, colInfo, err
	}
	key := rsyntax.DecodeKeyString(req.Table)
	t, err := cl.Type(ctx, key).Result()
	if err != nil {
		return nil, colInfo, friendly(err)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 16 << 20
	}
	keyVal := func(name string) (string, error) {
		v, err := driver.DecodeWire(req.Key[name])
		if err != nil {
			return "", err
		}
		switch x := v.(type) {
		case string:
			return x, nil
		case []byte:
			return string(x), nil
		}
		return "", fmt.Errorf("缺少 %s", name)
	}
	switch {
	case t == "none":
		return nil, colInfo, driver.ErrNotFound
	case t == "string" && req.Column == "value":
		n, err := cl.StrLen(ctx, key).Result()
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		b, err := cl.GetRange(ctx, key, 0, int64(limit)-1).Result()
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		return cellOf([]byte(b), int(n), limit), colInfo, nil
	case t == "hash" && req.Column == "value":
		f, err := keyVal("field")
		if err != nil {
			return nil, colInfo, err
		}
		v, err := cl.HGet(ctx, key, f).Result()
		if err == goredis.Nil {
			return nil, colInfo, driver.ErrNotFound
		}
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		return encodeValue(v, limit), colInfo, nil
	case t == "list" && req.Column == "value":
		s, err := keyVal("index")
		if err != nil {
			return nil, colInfo, err
		}
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, colInfo, errors.New("下标不对")
		}
		v, err := cl.LIndex(ctx, key, i).Result()
		if err == goredis.Nil {
			return nil, colInfo, driver.ErrNotFound
		}
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		return encodeValue(v, limit), colInfo, nil
	case t == "stream" && req.Column == "fields":
		id, err := keyVal("id")
		if err != nil {
			return nil, colInfo, err
		}
		msgs, err := xrange(ctx, cl, "XRANGE", key, id, id, 1)
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		if len(msgs) == 0 {
			return nil, colInfo, driver.ErrNotFound
		}
		colInfo.Kind = "json"
		return driver.EncodeJSON(msgs[0].Fields, limit), colInfo, nil
	case t == "ReJSON-RL" && req.Column == "json":
		text, err := cl.Do(ctx, "JSON.GET", key).Text()
		if err != nil {
			return nil, colInfo, friendly(err)
		}
		colInfo.Kind = "json"
		return driver.EncodeJSON(json.RawMessage(text), limit), colInfo, nil
	case (t == "hash" && req.Column == "field") || ((t == "set" || t == "zset") && req.Column == "member"):
		v, err := keyVal(req.Column)
		if err != nil {
			return nil, colInfo, err
		}
		return encodeValue(v, limit), colInfo, nil
	}
	return nil, colInfo, fmt.Errorf("键的类型是 %s，没有列 %s", t, req.Column)
}

var (
	_ driver.DataBrowser = (*Conn)(nil)
	_ driver.CellReader  = (*Conn)(nil)
)
