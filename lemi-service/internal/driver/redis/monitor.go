package redis

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"

	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 通用监控（docs/drivers/redis.md §11）。

// MonitorSections 实现 driver.MonitorProvider。
func (c *Conn) MonitorSections(ctx context.Context) ([]driver.MonitorSection, error) {
	return []driver.MonitorSection{
		{ID: "status", Label: "状态", LabelEN: "Status", Kind: driver.MonitorMetrics, RefreshSec: 5, Metrics: []driver.MetricDef{
			{Key: "ops", Label: "每秒命令数", LabelEN: "Ops/sec", Unit: "ops", Chart: "ops"},
			{Key: "commands", Label: "命令", LabelEN: "Commands", Unit: "ops", Rate: true, Chart: "ops"},
			{Key: "connected_clients", Label: "客户端连接", LabelEN: "Clients", Unit: "count", Chart: "clients"},
			{Key: "blocked_clients", Label: "阻塞的客户端", LabelEN: "Blocked clients", Unit: "count", Chart: "clients"},
			{Key: "used_memory", Label: "已用内存", LabelEN: "Used memory", Unit: "bytes", Chart: "memory"},
			{Key: "used_memory_rss", Label: "常驻内存", LabelEN: "RSS", Unit: "bytes", Chart: "memory"},
			{Key: "hit_rate", Label: "命中率", LabelEN: "Hit rate", Unit: "percent", Chart: "hits"},
			{Key: "keyspace_hits", Label: "命中", LabelEN: "Hits", Unit: "ops", Rate: true, Chart: "hits2"},
			{Key: "keyspace_misses", Label: "未命中", LabelEN: "Misses", Unit: "ops", Rate: true, Chart: "hits2"},
			{Key: "net_input", Label: "网络入", LabelEN: "Network in", Unit: "bytes_rate", Rate: true, Chart: "net"},
			{Key: "net_output", Label: "网络出", LabelEN: "Network out", Unit: "bytes_rate", Rate: true, Chart: "net"},
			{Key: "expired_keys", Label: "过期的键", LabelEN: "Expired keys", Unit: "ops", Rate: true, Chart: "evict"},
			{Key: "evicted_keys", Label: "淘汰的键", LabelEN: "Evicted keys", Unit: "ops", Rate: true, Chart: "evict"},
			{Key: "keys", Label: "键总数", LabelEN: "Keys", Unit: "count", Chart: "keys"},
			{Key: "expires", Label: "有过期时间的键", LabelEN: "Keys with TTL", Unit: "count", Chart: "keys"},
			{Key: "mem_fragmentation_ratio", Label: "内存碎片率", LabelEN: "Fragmentation", Unit: "percent", Chart: "frag"},
		}, Help: "来自 INFO；集群为各主节点之和", HelpEN: "From INFO; summed over masters in a cluster"},
		{ID: "processes", Label: "客户端", LabelEN: "Clients", Kind: driver.MonitorTable, RefreshSec: 5, Manage: true, RowKey: "id",
			Actions: []driver.MonitorAction{{ID: "kill", Label: "断开", LabelEN: "Kill", Danger: true}}, Help: "CLIENT LIST", HelpEN: "CLIENT LIST"},
		{ID: "keyspace", Label: "逻辑库", LabelEN: "Keyspace", Kind: driver.MonitorTable, Help: "INFO keyspace", HelpEN: "INFO keyspace"},
		{ID: "bigkeys", Label: "大键分析", LabelEN: "Big keys", Kind: driver.MonitorTable,
			Help:   "后台扫描逻辑库，按 MEMORY USAGE 找出占用内存最多的键；扫描期间每批之间会暂停，避免占满服务器",
			HelpEN: "Scans the database in the background and ranks keys by MEMORY USAGE"},
		{ID: "slow", Label: "慢日志", LabelEN: "Slow log", Kind: driver.MonitorTable, Manage: true, RowKey: "id",
			Actions: []driver.MonitorAction{{ID: "reset", Label: "清空慢日志", LabelEN: "Reset slow log", Danger: true}},
			Help:    "SLOWLOG GET 128；清空会清掉整个慢日志", HelpEN: "SLOWLOG GET 128; reset clears the whole log"},
		{ID: "commandstats", Label: "命令统计", LabelEN: "Command stats", Kind: driver.MonitorTable, Help: "INFO commandstats", HelpEN: "INFO commandstats"},
		{ID: "info", Label: "全部指标", LabelEN: "INFO", Kind: driver.MonitorKV},
		{ID: "variables", Label: "配置", LabelEN: "Configuration", Kind: driver.MonitorKV, Help: "CONFIG GET *（集群取第一个主节点）",
			HelpEN: "CONFIG GET * (first master in a cluster)"},
	}, nil
}

// nodeInfo 每个节点的 INFO（已解析）。
func (c *Conn) nodeInfo(ctx context.Context, sections ...string) ([]node, []map[string]map[string]string, error) {
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return nil, nil, err
	}
	out := make([]map[string]map[string]string, len(ns))
	for i, n := range ns {
		text, err := infoSections(ctx, n.c, sections...)
		if err != nil {
			return nil, nil, friendly(err)
		}
		out[i] = parseInfo(text)
	}
	return ns, out, nil
}

func num(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

func fmtNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// MonitorData 实现 driver.MonitorProvider。
func (c *Conn) MonitorData(ctx context.Context, section string, q map[string]string) (*driver.MonitorData, error) {
	cluster := c.cluster != nil
	switch section {
	case "status":
		_, infos, err := c.nodeInfo(ctx, "server", "clients", "memory", "stats", "keyspace")
		if err != nil {
			return nil, err
		}
		sum := map[string]float64{}
		var frag float64
		for _, info := range infos {
			for k, f := range map[string]string{"ops": "instantaneous_ops_per_sec", "commands": "total_commands_processed",
				"keyspace_hits": "keyspace_hits", "keyspace_misses": "keyspace_misses", "net_input": "total_net_input_bytes",
				"net_output": "total_net_output_bytes", "expired_keys": "expired_keys", "evicted_keys": "evicted_keys"} {
				sum[k] += num(info["stats"][f])
			}
			for _, k := range []string{"connected_clients", "blocked_clients"} {
				sum[k] += num(info["clients"][k])
			}
			for _, k := range []string{"used_memory", "used_memory_rss"} {
				sum[k] += num(info["memory"][k])
			}
			frag += num(info["memory"]["mem_fragmentation_ratio"])
			for db, v := range keyspaceCounts(infoText(info["keyspace"])) {
				_ = db
				sum["keys"] += float64(v[0])
				sum["expires"] += float64(v[1])
			}
		}
		vals := map[string]string{}
		for k, v := range sum {
			vals[k] = fmtNum(v)
		}
		if t := sum["keyspace_hits"] + sum["keyspace_misses"]; t > 0 {
			vals["hit_rate"] = strconv.FormatFloat(sum["keyspace_hits"]/t*100, 'f', 2, 64)
		}
		if len(infos) > 0 {
			vals["mem_fragmentation_ratio"] = strconv.FormatFloat(frag/float64(len(infos))*100, 'f', 1, 64)
		}
		return &driver.MonitorData{Values: vals}, nil
	case "processes":
		return c.clientList(ctx)
	case "keyspace":
		ns, infos, err := c.nodeInfo(ctx, "keyspace")
		if err != nil {
			return nil, err
		}
		out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "db", Label: "逻辑库", LabelEN: "Database"}, {Key: "keys", Label: "键数", LabelEN: "Keys", Kind: "int"},
			{Key: "expires", Label: "有过期时间", LabelEN: "With TTL", Kind: "int"}, {Key: "avg_ttl", Label: "平均剩余（毫秒）", LabelEN: "Avg TTL (ms)", Kind: "int"}}, Rows: []map[string]any{}}
		if cluster {
			out.Columns = append([]driver.MonitorColumn{{Key: "node", Label: "节点", LabelEN: "Node"}}, out.Columns...)
		}
		for i, info := range infos {
			var dbs []string
			for k := range info["keyspace"] {
				dbs = append(dbs, k)
			}
			sort.Slice(dbs, func(a, b int) bool {
				return num(strings.TrimPrefix(dbs[a], "db")) < num(strings.TrimPrefix(dbs[b], "db"))
			})
			for _, db := range dbs {
				row := map[string]any{"db": strings.TrimPrefix(db, "db")}
				for _, kv := range strings.Split(info["keyspace"][db], ",") {
					k, v, _ := strings.Cut(kv, "=")
					if k == "keys" || k == "expires" || k == "avg_ttl" {
						row[k] = v
					}
				}
				if cluster {
					row["node"] = ns[i].addr
				}
				out.Rows = append(out.Rows, row)
			}
		}
		return out, nil
	case "bigkeys":
		return c.bigKeys(ctx, q)
	case "slow":
		return c.slowLog(ctx)
	case "commandstats":
		_, infos, err := c.nodeInfo(ctx, "commandstats")
		if err != nil {
			return nil, err
		}
		type stat struct{ calls, usec, rejected, failed float64 }
		agg := map[string]*stat{}
		for _, info := range infos {
			for k, v := range info["commandstats"] {
				name := strings.ReplaceAll(strings.TrimPrefix(k, "cmdstat_"), "|", " ")
				st := agg[name]
				if st == nil {
					st = &stat{}
					agg[name] = st
				}
				for _, kv := range strings.Split(v, ",") {
					f, val, _ := strings.Cut(kv, "=")
					switch f {
					case "calls":
						st.calls += num(val)
					case "usec":
						st.usec += num(val)
					case "rejected_calls":
						st.rejected += num(val)
					case "failed_calls":
						st.failed += num(val)
					}
				}
			}
		}
		out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "command", Label: "命令", LabelEN: "Command"}, {Key: "calls", Label: "调用次数", LabelEN: "Calls", Kind: "int"},
			{Key: "usec", Label: "总耗时（微秒）", LabelEN: "Total (µs)", Kind: "int"}, {Key: "usec_per_call", Label: "平均耗时（微秒）", LabelEN: "Avg (µs)"},
			{Key: "rejected_calls", Label: "被拒绝", LabelEN: "Rejected", Kind: "int"}, {Key: "failed_calls", Label: "失败", LabelEN: "Failed", Kind: "int"}}, Rows: []map[string]any{}}
		names := make([]string, 0, len(agg))
		for n := range agg {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool { return agg[names[i]].usec > agg[names[j]].usec })
		for _, n := range names {
			st := agg[n]
			per := 0.0
			if st.calls > 0 {
				per = st.usec / st.calls
			}
			out.Rows = append(out.Rows, map[string]any{"command": strings.ToUpper(n), "calls": fmtNum(st.calls), "usec": fmtNum(st.usec),
				"usec_per_call": strconv.FormatFloat(per, 'f', 2, 64), "rejected_calls": fmtNum(st.rejected), "failed_calls": fmtNum(st.failed)})
		}
		return out, nil
	case "info":
		ns, err := c.nodes(ctx, c.o.db)
		if err != nil {
			return nil, err
		}
		vals := map[string]string{}
		for _, n := range ns {
			text, err := n.c.Info(ctx, "everything").Result()
			if err != nil {
				if text, err = n.c.Info(ctx).Result(); err != nil {
					return nil, friendly(err)
				}
			}
			for sec, m := range parseInfo(text) {
				if sec == "commandstats" || sec == "latencystats" {
					continue
				}
				for k, v := range m {
					name := sec + "." + k
					if cluster {
						name = n.addr + " " + name
					}
					vals[name] = v
				}
			}
		}
		return &driver.MonitorData{Values: vals}, nil
	case "variables":
		ns, err := c.nodes(ctx, c.o.db)
		if err != nil {
			return nil, err
		}
		m, err := ns[0].c.ConfigGet(ctx, "*").Result()
		if err != nil {
			return nil, friendly(err)
		}
		for k := range m {
			if secretConfig(k) && m[k] != "" {
				m[k] = "******"
			}
		}
		return &driver.MonitorData{Values: m}, nil
	}
	return nil, driver.ErrUnsupported
}

// infoText 把解析后的一个分区还原成 INFO 文本（复用 keyspaceCounts）。
func infoText(m map[string]string) string {
	var b strings.Builder
	for k, v := range m {
		b.WriteString(k + ":" + v + "\n")
	}
	return b.String()
}

// secretConfig 口令类配置项（监控页打码）。
func secretConfig(k string) bool {
	switch k {
	case "requirepass", "masterauth", "tls-key-file-pass", "tls-client-key-file-pass", "masteruser-password", "cluster-announce-tls-key-pass":
		return true
	}
	return strings.Contains(k, "password") || strings.HasSuffix(k, "-pass") || strings.HasSuffix(k, "pass")
}

// parseClientLine 解析 CLIENT LIST 的一行。
func parseClientLine(line string) map[string]string {
	out := map[string]string{}
	for _, f := range strings.Fields(line) {
		if k, v, ok := strings.Cut(f, "="); ok {
			out[k] = v
		}
	}
	return out
}

func (c *Conn) clientList(ctx context.Context) (*driver.MonitorData, error) {
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return nil, err
	}
	cluster := c.cluster != nil
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "id", Label: "ID", LabelEN: "ID"}, {Key: "addr", Label: "地址", LabelEN: "Address"},
		{Key: "name", Label: "名字", LabelEN: "Name"}, {Key: "user", Label: "用户", LabelEN: "User"}, {Key: "db", Label: "逻辑库", LabelEN: "DB"},
		{Key: "cmd", Label: "最近的命令", LabelEN: "Last command"}, {Key: "age", Label: "连接秒数", LabelEN: "Age (s)", Kind: "int"},
		{Key: "idle", Label: "空闲秒数", LabelEN: "Idle (s)", Kind: "int"}, {Key: "flags", Label: "标志", LabelEN: "Flags"},
		{Key: "qbuf", Label: "查询缓冲", LabelEN: "Query buffer", Kind: "bytes"}, {Key: "omem", Label: "输出缓冲", LabelEN: "Output memory", Kind: "bytes"}},
		Rows: []map[string]any{}}
	if cluster {
		out.Columns = append([]driver.MonitorColumn{{Key: "node", Label: "节点", LabelEN: "Node"}}, out.Columns...)
	}
	for _, n := range ns {
		text, err := n.c.ClientList(ctx).Result()
		if err != nil {
			return nil, friendly(err)
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			f := parseClientLine(line)
			row := map[string]any{}
			for _, k := range []string{"addr", "name", "user", "db", "cmd", "age", "idle", "flags", "qbuf", "omem"} {
				row[k] = f[k]
			}
			row["id"] = f["id"]
			if cluster {
				row["node"] = n.addr
				row["id"] = n.addr + "/" + f["id"]
			}
			out.Rows = append(out.Rows, row)
		}
	}
	return out, nil
}

func (c *Conn) slowLog(ctx context.Context) (*driver.MonitorData, error) {
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return nil, err
	}
	cluster := c.cluster != nil
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "id", Label: "ID", LabelEN: "ID"}, {Key: "time", Label: "时间", LabelEN: "Time", Kind: "datetime"},
		{Key: "duration", Label: "耗时", LabelEN: "Duration", Kind: "ms"}, {Key: "command", Label: "命令", LabelEN: "Command", Kind: "text"},
		{Key: "client", Label: "客户端", LabelEN: "Client"}, {Key: "client_name", Label: "客户端名字", LabelEN: "Client name"}}, Rows: []map[string]any{}}
	if cluster {
		out.Columns = append([]driver.MonitorColumn{{Key: "node", Label: "节点", LabelEN: "Node"}}, out.Columns...)
	}
	for _, n := range ns {
		logs, err := n.c.SlowLogGet(ctx, 128).Result()
		if err != nil {
			return nil, friendly(err)
		}
		for _, l := range logs {
			parts := make([]string, 0, len(l.Args))
			total := 0
			for _, a := range l.Args {
				s := rsyntax.ArgPreview([]byte(a), 64)
				total += len(s) + 1
				if total > 512 {
					parts = append(parts, "…")
					break
				}
				parts = append(parts, s)
			}
			row := map[string]any{"id": strconv.FormatInt(l.ID, 10), "time": l.Time.Unix(), "duration": float64(l.Duration.Microseconds()) / 1000,
				"command": strings.Join(parts, " "), "client": l.ClientAddr, "client_name": l.ClientName}
			if cluster {
				row["node"] = n.addr
				row["id"] = n.addr + "/" + row["id"].(string)
			}
			out.Rows = append(out.Rows, row)
		}
	}
	sort.SliceStable(out.Rows, func(i, j int) bool { return out.Rows[i]["time"].(int64) > out.Rows[j]["time"].(int64) })
	return out, nil
}

// MonitorAction 实现 driver.MonitorProvider：断开客户端、清空慢日志。
func (c *Conn) MonitorAction(ctx context.Context, section, action, id string) error {
	if err := c.writable(); err != nil {
		return err
	}
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return err
	}
	switch {
	case section == "processes" && action == "kill":
		target, cid := ns[0], id
		if c.cluster != nil {
			addr, rest, ok := strings.Cut(id, "/")
			if !ok {
				return driver.ErrNotFound
			}
			found := false
			for _, n := range ns {
				if n.addr == addr {
					target, found = n, true
				}
			}
			if !found {
				return driver.ErrNotFound
			}
			cid = rest
		}
		n, err := strconv.ParseInt(cid, 10, 64)
		if err != nil {
			return driver.ErrNotFound
		}
		killed, err := target.c.ClientKillByFilter(ctx, "ID", strconv.FormatInt(n, 10)).Result()
		if err != nil {
			return friendly(err)
		}
		if killed == 0 {
			return driver.ErrNotFound
		}
		return nil
	case section == "slow" && action == "reset":
		for _, n := range ns {
			if err := n.c.SlowLogReset(ctx).Err(); err != nil {
				return friendly(err)
			}
		}
		return nil
	}
	return driver.ErrUnsupported
}

// ---------------- 大键分析（后台、可取消） ----------------

type bigKey struct {
	key    string // 编码后的键名
	db     int
	typ    string
	bytes  int64 // -1 = 服务器不支持 MEMORY USAGE
	length int64
	ttl    int64
	node   string
}

// bigHeap 按内存（不支持时按元素个数）的小顶堆，保留最大的 N 个。
type bigHeap []bigKey

func (h bigHeap) weight(i int) int64 {
	if h[i].bytes >= 0 {
		return h[i].bytes
	}
	return h[i].length
}
func (h bigHeap) Len() int           { return len(h) }
func (h bigHeap) Less(i, j int) bool { return h.weight(i) < h.weight(j) }
func (h bigHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *bigHeap) Push(x any)        { *h = append(*h, x.(bigKey)) }
func (h *bigHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

type typeStat struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

type bigScan struct {
	cancel   context.CancelFunc
	mu       sync.Mutex
	state    string
	scanned  int64
	total    int64
	started  time.Time
	finished time.Time
	err      string
	db       int
	limit    int
	top      bigHeap
	byType   map[string]*typeStat
}

func (b *bigScan) snapshot(cluster bool) *driver.MonitorData {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "key", Label: "键", LabelEN: "Key"}, {Key: "db", Label: "逻辑库", LabelEN: "DB"},
		{Key: "type", Label: "类型", LabelEN: "Type"}, {Key: "bytes", Label: "内存", LabelEN: "Memory", Kind: "bytes"},
		{Key: "length", Label: "元素个数", LabelEN: "Length", Kind: "int"}, {Key: "ttl", Label: "剩余秒数", LabelEN: "TTL (s)", Kind: "int"}}, Rows: []map[string]any{}}
	if cluster {
		out.Columns = append(out.Columns, driver.MonitorColumn{Key: "node", Label: "节点", LabelEN: "Node"})
	}
	list := append(bigHeap{}, b.top...)
	sort.Slice(list, func(i, j int) bool { return list.weight(i) > list.weight(j) })
	for _, k := range list {
		row := map[string]any{"key": k.key, "db": strconv.Itoa(k.db), "type": k.typ, "length": k.length, "ttl": k.ttl}
		if k.bytes >= 0 {
			row["bytes"] = k.bytes
		}
		if cluster {
			row["node"] = k.node
		}
		out.Rows = append(out.Rows, row)
	}
	bt, _ := json.Marshal(b.byType)
	out.Values = map[string]string{"state": b.state, "scanned": strconv.FormatInt(b.scanned, 10), "total": strconv.FormatInt(b.total, 10),
		"db": strconv.Itoa(b.db), "error": b.err, "by_type": string(bt)}
	if !b.started.IsZero() {
		out.Values["started_at"] = strconv.FormatInt(b.started.UnixMilli(), 10)
	}
	if !b.finished.IsZero() {
		out.Values["finished_at"] = strconv.FormatInt(b.finished.UnixMilli(), 10)
	}
	return out
}

// bigKeys 大键分析：op=start 开始、op=cancel 取消，不带 op 取当前状态与结果。
func (c *Conn) bigKeys(ctx context.Context, q map[string]string) (*driver.MonitorData, error) {
	cluster := c.cluster != nil
	c.mu.Lock()
	b := c.big
	c.mu.Unlock()
	switch q["op"] {
	case "cancel":
		if b != nil {
			b.cancel()
		}
	case "start":
		if b != nil {
			b.mu.Lock()
			running := b.state == "running"
			b.mu.Unlock()
			if running {
				return b.snapshot(cluster), nil
			}
		}
		db := c.o.db
		if s := strings.TrimSpace(q["db"]); s != "" {
			n, err := c.parseDB(s)
			if err != nil {
				return nil, errors.New("逻辑库不对")
			}
			db = n
		}
		limit := 100
		if n, err := strconv.Atoi(q["limit"]); err == nil && n > 0 {
			limit = min(n, 1000)
		}
		samples := 5
		if n, err := strconv.Atoi(q["samples"]); err == nil && n >= 0 {
			samples = min(n, 1000)
		}
		ns, err := c.nodes(ctx, db)
		if err != nil {
			return nil, err
		}
		var total int64
		for _, n := range ns {
			v, _ := n.c.DBSize(ctx).Result()
			total += v
		}
		sctx, cancel := context.WithCancel(context.Background())
		b = &bigScan{cancel: cancel, state: "running", total: total, started: time.Now(), db: db, limit: limit, byType: map[string]*typeStat{}}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			cancel()
			return nil, errClosed
		}
		if old := c.big; old != nil {
			old.cancel()
		}
		c.big = b
		c.mu.Unlock()
		go c.runBigScan(sctx, b, ns, strings.TrimSpace(q["pattern"]), strings.TrimSpace(q["type"]), samples)
	}
	if b == nil {
		return (&bigScan{state: "idle", byType: map[string]*typeStat{}, db: c.o.db}).snapshot(cluster), nil
	}
	return b.snapshot(cluster), nil
}

func (c *Conn) runBigScan(ctx context.Context, b *bigScan, ns []node, pattern, typ string, samples int) {
	finish := func(state, msg string) {
		b.mu.Lock()
		b.state, b.err, b.finished = state, msg, time.Now()
		b.mu.Unlock()
	}
	for _, n := range ns {
		cur := uint64(0)
		for {
			if ctx.Err() != nil {
				finish("canceled", "")
				return
			}
			var keys []string
			var next uint64
			var err error
			if typ != "" {
				keys, next, err = n.c.ScanType(ctx, cur, pattern, 1000, typ).Result()
			} else {
				keys, next, err = n.c.Scan(ctx, cur, pattern, 1000).Result()
			}
			if err != nil {
				if ctx.Err() != nil {
					finish("canceled", "")
				} else {
					finish("error", friendly(err).Error())
				}
				return
			}
			if len(keys) > 0 {
				if err := c.measure(ctx, b, n, keys, samples); err != nil {
					if ctx.Err() != nil {
						finish("canceled", "")
					} else {
						finish("error", friendly(err).Error())
					}
					return
				}
			}
			b.mu.Lock()
			b.scanned += int64(len(keys))
			b.mu.Unlock()
			if next == 0 {
				break
			}
			cur = next
			// 每批之间让出一点时间，避免占满服务器
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Millisecond):
			}
		}
	}
	finish("done", "")
}

// measure 一批键：类型、内存、剩余时间，再按类型取元素个数。
func (c *Conn) measure(ctx context.Context, b *bigScan, n node, keys []string, samples int) error {
	types := make([]*goredis.StatusCmd, len(keys))
	mems := make([]*goredis.IntCmd, len(keys))
	ttls := make([]*goredis.DurationCmd, len(keys))
	_, _ = n.c.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, k := range keys {
			types[i] = p.Type(ctx, k)
			mems[i] = p.MemoryUsage(ctx, k, samples)
			ttls[i] = p.TTL(ctx, k)
		}
		return nil
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	lens := make([]*goredis.IntCmd, len(keys))
	_, _ = n.c.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, k := range keys {
			switch types[i].Val() {
			case "string":
				lens[i] = p.StrLen(ctx, k)
			case "hash":
				lens[i] = p.HLen(ctx, k)
			case "list":
				lens[i] = p.LLen(ctx, k)
			case "set":
				lens[i] = p.SCard(ctx, k)
			case "zset":
				lens[i] = p.ZCard(ctx, k)
			case "stream":
				lens[i] = p.XLen(ctx, k)
			}
		}
		return nil
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, k := range keys {
		t := types[i].Val()
		if t == "" || t == "none" {
			continue
		}
		bk := bigKey{key: rsyntax.EncodeKey([]byte(k)), db: b.db, typ: t, bytes: -1, ttl: -1, node: n.addr}
		if m, err := mems[i].Result(); err == nil {
			bk.bytes = m
		}
		if lens[i] != nil {
			bk.length = lens[i].Val()
		}
		if d, err := ttls[i].Result(); err == nil && d >= 0 {
			bk.ttl = int64(d / time.Second)
		}
		st := b.byType[t]
		if st == nil {
			st = &typeStat{}
			b.byType[t] = st
		}
		st.Count++
		if bk.bytes > 0 {
			st.Bytes += bk.bytes
		}
		if b.top.Len() < b.limit {
			heap.Push(&b.top, bk)
		} else if w := bk.bytes; (w >= 0 && w > b.top.weight(0)) || (w < 0 && bk.length > b.top.weight(0)) {
			b.top[0] = bk
			heap.Fix(&b.top, 0)
		}
	}
	return nil
}

var _ driver.MonitorProvider = (*Conn)(nil)
