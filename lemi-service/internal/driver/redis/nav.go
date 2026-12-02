package redis

import (
	"bytes"
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 对象树（docs/drivers/redis.md §4）：根层是逻辑库；库与文件夹下按分隔符把 SCAN 到的键聚合成文件夹与键。

// formatCount 千分位：1204 → 1,204。
func formatCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// keyspaceCounts 各逻辑库的键数与有过期时间的键数（INFO keyspace）。
func keyspaceCounts(info string) map[int][2]int64 {
	out := map[int][2]int64{}
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		name, rest, ok := strings.Cut(line, ":")
		if !ok || !strings.HasPrefix(name, "db") {
			continue
		}
		db, err := strconv.Atoi(name[2:])
		if err != nil {
			continue
		}
		var keys, expires int64
		for _, kv := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(kv, "=")
			n, _ := strconv.ParseInt(v, 10, 64)
			switch k {
			case "keys":
				keys = n
			case "expires":
				expires = n
			}
		}
		out[db] = [2]int64{keys, expires}
	}
	return out
}

// dbKeyCounts 各逻辑库的键数：INFO keyspace；被 ACL 拒绝时退回对 0–15 逐个 DBSIZE。集群为各主节点 DBSIZE 之和。
func (c *Conn) dbKeyCounts(ctx context.Context) (map[int]int64, error) {
	out := map[int]int64{}
	if c.cluster != nil {
		ns, err := c.nodes(ctx, 0)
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
		out[0] = total
		return out, nil
	}
	cl, err := c.client(c.o.db)
	if err != nil {
		return nil, err
	}
	info, err := cl.Info(ctx, "keyspace").Result()
	if err == nil {
		for db, v := range keyspaceCounts(info) {
			out[db] = v[0]
		}
		return out, nil
	}
	if !isPermErr(err) {
		return nil, friendly(err)
	}
	for db := 0; db < 16; db++ {
		cl, e := c.client(db)
		if e != nil {
			continue
		}
		if n, e := cl.DBSize(ctx).Result(); e == nil {
			out[db] = n
		}
	}
	return out, nil
}

func isPermErr(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "NOPERM") || strings.Contains(err.Error(), "unknown command") || strings.Contains(err.Error(), "ERR unknown"))
}

var dbActions = []string{driver.ActConsole, driver.ActRefresh, driver.ActNewKey, driver.ActDeleteKeys, driver.ActFlush, driver.ActMonitor, driver.ActUsers, driver.ActBackup}

// navRoot 根层：有键的逻辑库 + 0 + 连接设置的默认库。
func (c *Conn) navRoot(ctx context.Context) (*driver.NavResult, error) {
	counts, err := c.dbKeyCounts(ctx)
	if err != nil {
		return nil, err
	}
	show := map[int]bool{0: true}
	if c.cluster == nil {
		show[c.o.db] = true
	}
	for db, n := range counts {
		if n > 0 {
			show[db] = true
		}
	}
	dbs := make([]int, 0, len(show))
	for db := range show {
		dbs = append(dbs, db)
	}
	sort.Ints(dbs)
	out := &driver.NavResult{Nodes: []driver.NavNode{}}
	for _, db := range dbs {
		name := strconv.Itoa(db)
		n := counts[db]
		out.Nodes = append(out.Nodes, driver.NavNode{Key: driver.NavKey(name), Path: []string{name}, Kind: driver.NavDatabase, Name: name, Icon: "database",
			Expandable: true, Detail: formatCount(n), Count: int(n), Actions: dbActions, Ref: driver.NavRef{DB: name, Type: driver.NavDatabase}})
	}
	return out, nil
}

// typeBadge 键类型的右侧小标。
func typeBadge(t string) string {
	if t == "ReJSON-RL" {
		return "json"
	}
	return t
}

// keyActions 键节点的动作。
func keyActions(t string) []string {
	a := []string{driver.ActData, driver.ActConsole, driver.ActExport}
	switch t {
	case "hash", "list", "set", "zset", "stream":
		a = append(a, driver.ActImport)
	}
	return append(a, driver.ActRename, driver.ActTTL, driver.ActCopyName, driver.ActRefresh, driver.ActDrop)
}

// scanCursor 是对象树分页的游标：集群为「主节点序号:游标」。
type scanCursor struct {
	node int
	cur  uint64
}

func parseScanCursor(s string, cluster bool) (scanCursor, error) {
	if s == "" {
		return scanCursor{}, nil
	}
	if cluster {
		a, b, ok := strings.Cut(s, ":")
		if !ok {
			return scanCursor{}, driver.ErrNotFound
		}
		n, err1 := strconv.Atoi(a)
		cur, err2 := strconv.ParseUint(b, 10, 64)
		if err1 != nil || err2 != nil || n < 0 {
			return scanCursor{}, driver.ErrNotFound
		}
		return scanCursor{node: n, cur: cur}, nil
	}
	cur, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return scanCursor{}, driver.ErrNotFound
	}
	return scanCursor{cur: cur}, nil
}

func (s scanCursor) String(cluster bool) string {
	if cluster {
		return strconv.Itoa(s.node) + ":" + strconv.FormatUint(s.cur, 10)
	}
	return strconv.FormatUint(s.cur, 10)
}

// matchFor 由前缀与过滤条件得到 SCAN 的 MATCH 与（需要时）驱动里再做的 glob 过滤（docs/drivers/redis.md §4.3）。
func matchFor(prefix []byte, filter string) (match string, post *rsyntax.Matcher) {
	filter = strings.TrimSpace(filter)
	esc := rsyntax.GlobEscape(prefix)
	switch {
	case filter == "":
		if len(prefix) == 0 {
			return "", nil
		}
		return string(esc) + "*", nil
	case !rsyntax.HasGlob(filter):
		return string(esc) + string(rsyntax.CaseInsensitiveContains(filter)), nil
	case len(prefix) == 0:
		return filter, nil
	}
	return string(esc) + "*", rsyntax.NewMatcher([]byte(filter))
}

// scanPage 从游标开始扫描，直到收集到 want 个键、扫完或用完时间预算。返回键与下一页的游标（空 = 扫完）。
func (c *Conn) scanPage(ctx context.Context, db int, cursor string, match string, post *rsyntax.Matcher, want int, budget time.Duration) ([][]byte, string, error) {
	ns, err := c.nodes(ctx, db)
	if err != nil {
		return nil, "", err
	}
	cluster := c.cluster != nil
	cur, err := parseScanCursor(cursor, cluster)
	if err != nil {
		return nil, "", err
	}
	deadline := time.Now().Add(budget)
	seen := map[string]bool{}
	var out [][]byte
	// COUNT 不超过这一页要的键数：一次 SCAN 返回的键不能截断（游标已经越过它们）
	count := int64(min(c.o.scanCount, max(want, 1)))
	for cur.node < len(ns) {
		for {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			keys, next, err := ns[cur.node].c.Scan(ctx, cur.cur, match, count).Result()
			if err != nil {
				return nil, "", friendly(err)
			}
			for _, k := range keys {
				if seen[k] {
					continue
				}
				if post != nil && !post.Match([]byte(k)) {
					continue
				}
				seen[k] = true
				out = append(out, []byte(k))
			}
			cur.cur = next
			if next == 0 {
				break
			}
			if len(out) >= want || time.Now().After(deadline) {
				return out, cur.String(cluster), nil
			}
		}
		cur.node++
		cur.cur = 0
		if cur.node < len(ns) && (len(out) >= want || time.Now().After(deadline)) {
			return out, cur.String(cluster), nil
		}
	}
	return out, "", nil
}

// keyTypes 用一次流水线取一批键的类型（不存在的键为 none）。
func keyTypes(ctx context.Context, cl goredis.UniversalClient, keys [][]byte) ([]string, error) {
	out := make([]string, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	cmds := make([]*goredis.StatusCmd, len(keys))
	_, err := cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, k := range keys {
			cmds[i] = p.Type(ctx, string(k))
		}
		return nil
	})
	if err != nil && err != goredis.Nil {
		// 个别命令失败时逐个看结果
		failed := 0
		for _, cmd := range cmds {
			if cmd.Err() != nil {
				failed++
			}
		}
		if failed == len(cmds) {
			return nil, friendly(err)
		}
	}
	for i, cmd := range cmds {
		out[i] = cmd.Val()
		if out[i] == "" {
			out[i] = "none"
		}
	}
	return out, nil
}

// navKeys 库或文件夹下的一页：文件夹在前、键在后。
func (c *Conn) navKeys(ctx context.Context, db int, prefix []byte, req driver.NavRequest) (*driver.NavResult, error) {
	want := req.Limit
	if want <= 0 {
		want = c.o.scanCount
	}
	want = min(want, 10000)
	match, post := matchFor(prefix, req.Filter)
	keys, next, err := c.scanPage(ctx, db, req.Cursor, match, post, want, 5*time.Second)
	if err != nil {
		return nil, err
	}
	cl, err := c.client(db)
	if err != nil {
		return nil, err
	}
	dbName := strconv.Itoa(db)
	sep := []byte(c.o.sep)
	type folder struct {
		prefix []byte
		name   []byte
		count  int
	}
	folders := map[string]*folder{}
	var leaves [][]byte
	for _, k := range keys {
		if !bytes.HasPrefix(k, prefix) {
			continue
		}
		rest := k[len(prefix):]
		if len(sep) > 0 {
			if i := bytes.Index(rest, sep); i >= 0 {
				fp := append(append([]byte{}, prefix...), rest[:i+len(sep)]...)
				f := folders[string(fp)]
				if f == nil {
					f = &folder{prefix: fp, name: rest[:i]}
					folders[string(fp)] = f
				}
				f.count++
				continue
			}
		}
		leaves = append(leaves, k)
	}
	types, err := keyTypes(ctx, cl, leaves)
	if err != nil {
		return nil, err
	}
	encPrefix := rsyntax.EncodeKey(prefix)
	if len(prefix) == 0 {
		encPrefix = ""
	}
	var fnodes, knodes []driver.NavNode
	for _, f := range folders {
		enc := rsyntax.EncodeKey(f.prefix)
		n := driver.NavNode{Key: driver.NavKey(dbName, enc), Path: []string{dbName, enc}, Kind: driver.NavFolder, Name: rsyntax.EncodeKey(f.name),
			Icon: "folder", Expandable: true, Actions: []string{driver.ActRefresh, driver.ActNewKey, driver.ActDeleteKeys, driver.ActCopyName},
			Ref: driver.NavRef{DB: dbName, Table: rsyntax.EncodeKey(append(rsyntax.GlobEscape(f.prefix), '*')), Type: driver.NavFolder}}
		if next == "" {
			n.Count = f.count
		} else {
			n.Detail = strconv.Itoa(f.count) + "+"
		}
		fnodes = append(fnodes, n)
	}
	for i, k := range leaves {
		t := types[i]
		if t == "none" {
			continue
		}
		enc := rsyntax.EncodeKey(k)
		knodes = append(knodes, driver.NavNode{Key: driver.NavKey(dbName, encPrefix, enc), Path: []string{dbName, encPrefix, enc}, Kind: driver.NavKeyNode,
			Name: enc, Icon: "key", Badge: typeBadge(t), Open: driver.ActData, Actions: keyActions(t), Ref: driver.NavRef{DB: dbName, Table: enc, Type: t}})
	}
	driver.SortNodes(fnodes)
	driver.SortNodes(knodes)
	return &driver.NavResult{Nodes: append(append([]driver.NavNode{}, fnodes...), knodes...), NextCursor: next}, nil
}

// Navigate 实现 driver.Navigator。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	switch len(req.Path) {
	case 0:
		return c.navRoot(ctx)
	case 1, 2:
		db, err := c.parseDB(req.Path[0])
		if err != nil || req.Path[0] == "" {
			return nil, driver.ErrNotFound
		}
		var prefix []byte
		if len(req.Path) == 2 {
			prefix = rsyntax.DecodeKey(req.Path[1])
			if req.Path[1] == "" {
				prefix = nil
			}
		}
		return c.navKeys(ctx, db, prefix, req)
	}
	// 键没有下一层
	return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
}

var _ driver.Navigator = (*Conn)(nil)
