package mongodb

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// 监控（docs/drivers/mongodb.md §9）：serverStatus 指标、当前操作（killOp）、副本集成员、参数、集合大小、慢查询。

// MonitorSections 实现 driver.MonitorProvider。
func (c *Conn) MonitorSections(ctx context.Context) ([]driver.MonitorSection, error) {
	m := func(key, label, en, unit string, rate bool, chart string) driver.MetricDef {
		return driver.MetricDef{Key: key, Label: label, LabelEN: en, Unit: unit, Rate: rate, Chart: chart}
	}
	secs := []driver.MonitorSection{
		{ID: "status", Label: "状态", LabelEN: "Status", Kind: driver.MonitorMetrics, RefreshSec: 5, Metrics: []driver.MetricDef{
			m("op_query", "查询", "Queries", "ops", true, "reads"), m("op_getmore", "getMore", "getMore", "ops", true, "reads"),
			m("op_insert", "插入", "Inserts", "ops", true, "writes"), m("op_update", "更新", "Updates", "ops", true, "writes"),
			m("op_delete", "删除", "Deletes", "ops", true, "deletes"), m("op_command", "命令", "Commands", "ops", true, "deletes"),
			m("conn_current", "当前连接", "Current connections", "count", false, "conns"), m("conn_active", "活动连接", "Active connections", "count", false, "conns"),
			m("net_in", "流入", "Bytes in", "bytes_rate", true, "net"), m("net_out", "流出", "Bytes out", "bytes_rate", true, "net"),
			m("mem_resident", "常驻内存", "Resident memory", "bytes", false, "mem"), m("mem_virtual", "虚拟内存", "Virtual memory", "bytes", false, "mem"),
			m("cache_used", "缓存占用", "Cache used", "bytes", false, "cache"), m("cache_dirty", "脏数据", "Dirty bytes", "bytes", false, "cache"),
			m("queue_readers", "排队的读", "Queued readers", "count", false, "queue"), m("queue_writers", "排队的写", "Queued writers", "count", false, "queue"),
			m("doc_returned", "返回文档", "Documents returned", "ops", true, "docs"), m("doc_inserted", "插入文档", "Documents inserted", "ops", true, "docs"),
		}},
		{ID: "processes", Label: "当前操作", LabelEN: "Current operations", Kind: driver.MonitorTable, RefreshSec: 5, Manage: true, RowKey: "opid",
			Actions: []driver.MonitorAction{{ID: "kill", Label: "终止", LabelEN: "Kill", Danger: true}},
			Help:    "来自 $currentOp（不含空闲连接）", HelpEN: "From $currentOp (idle connections excluded)"},
	}
	if topo, _ := c.topology(ctx); topo == topoReplicaSet {
		secs = append(secs, driver.MonitorSection{ID: "repl", Label: "副本集", LabelEN: "Replica set", Kind: driver.MonitorTable, RefreshSec: 10})
	}
	secs = append(secs,
		driver.MonitorSection{ID: "variables", Label: "参数", LabelEN: "Parameters", Kind: driver.MonitorKV,
			Help: "getParameter 与启动参数（前缀 cmdline.）", HelpEN: "getParameter and startup options (prefix cmdline.)"},
		driver.MonitorSection{ID: "sizes", Label: "集合大小", LabelEN: "Collection sizes", Kind: driver.MonitorTable,
			Help: "按数据大小排序，最多统计 2000 个集合", HelpEN: "Sorted by data size, up to 2000 collections"},
		driver.MonitorSection{ID: "slow", Label: "慢查询", LabelEN: "Slow queries", Kind: driver.MonitorTable, Manage: true,
			Help:   "来自打开了 profiler 的库的 system.profile 与服务器日志里的 Slow query；用 db.setProfilingLevel(1, {slowms: 100}) 打开 profiler",
			HelpEN: "From system.profile of databases with the profiler on, and \"Slow query\" log lines"},
	)
	return secs, nil
}

// MonitorData 实现 driver.MonitorProvider。
func (c *Conn) MonitorData(ctx context.Context, section string, q map[string]string) (*driver.MonitorData, error) {
	switch section {
	case "status":
		return c.monStatus(ctx)
	case "processes":
		return c.monOps(ctx)
	case "repl":
		return c.monRepl(ctx)
	case "variables":
		return c.monParams(ctx)
	case "sizes":
		limit, _ := strconv.Atoi(q["limit"])
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		return c.monSizes(ctx, limit)
	case "slow":
		limit, _ := strconv.Atoi(q["limit"])
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		return c.monSlow(ctx, limit)
	}
	return nil, driver.ErrUnsupported
}

// MonitorAction 实现 driver.MonitorProvider：processes / kill = killOp。
func (c *Conn) MonitorAction(ctx context.Context, section, action, id string) error {
	if section != "processes" || action != "kill" {
		return driver.ErrUnsupported
	}
	if c.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	var op any = id
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		if n >= -(1<<31) && n < 1<<31 {
			op = int32(n)
		} else {
			op = n
		}
	}
	_, err := c.runPrimary(ctx, "admin", bson.D{{Key: "killOp", Value: 1}, {Key: "op", Value: op}})
	return err
}

func lookupNum(d bson.Raw, path ...string) (string, bool) {
	v, err := d.LookupErr(path...)
	if err != nil {
		return "", false
	}
	switch v.Type {
	case bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128:
		return numText(v), true
	}
	return "", false
}

func (c *Conn) monStatus(ctx context.Context) (*driver.MonitorData, error) {
	raw, err := c.runCmd(ctx, "admin", bson.D{{Key: "serverStatus", Value: 1}, {Key: "repl", Value: 0}, {Key: "metrics", Value: 1}, {Key: "locks", Value: 0}})
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	put := func(key string, path ...string) {
		if v, ok := lookupNum(raw, path...); ok {
			vals[key] = v
		}
	}
	put("op_query", "opcounters", "query")
	put("op_getmore", "opcounters", "getmore")
	put("op_insert", "opcounters", "insert")
	put("op_update", "opcounters", "update")
	put("op_delete", "opcounters", "delete")
	put("op_command", "opcounters", "command")
	put("conn_current", "connections", "current")
	put("conn_active", "connections", "active")
	put("net_in", "network", "bytesIn")
	put("net_out", "network", "bytesOut")
	for _, k := range []string{"resident", "virtual"} {
		if v, err := raw.LookupErr("mem", k); err == nil {
			if n, ok := v.AsInt64OK(); ok {
				vals["mem_"+k] = strconv.FormatInt(n<<20, 10)
			}
		}
	}
	put("cache_used", "wiredTiger", "cache", "bytes currently in the cache")
	put("cache_dirty", "wiredTiger", "cache", "tracked dirty bytes in the cache")
	put("queue_readers", "globalLock", "currentQueue", "readers")
	put("queue_writers", "globalLock", "currentQueue", "writers")
	put("doc_returned", "metrics", "document", "returned")
	put("doc_inserted", "metrics", "document", "inserted")
	put("uptime", "uptime")
	return &driver.MonitorData{Values: vals}, nil
}

func (c *Conn) monOps(ctx context.Context) (*driver.MonitorData, error) {
	cur, err := c.db("admin").Aggregate(ctx, bson.A{bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: true}, {Key: "idleConnections", Value: false}}}}})
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "opid", Label: "操作", LabelEN: "Op ID", Kind: "string"}, {Key: "type", Label: "类型", LabelEN: "Type"},
		{Key: "op", Label: "操作类型", LabelEN: "Op"}, {Key: "ns", Label: "命名空间", LabelEN: "Namespace"},
		{Key: "secs_running", Label: "已运行", LabelEN: "Running", Kind: "int"}, {Key: "client", Label: "客户端", LabelEN: "Client"},
		{Key: "user", Label: "用户", LabelEN: "User"}, {Key: "app", Label: "应用", LabelEN: "App"}, {Key: "plan", Label: "计划", LabelEN: "Plan"},
		{Key: "waiting", Label: "等锁", LabelEN: "Waiting for lock"}, {Key: "command", Label: "命令", LabelEN: "Command", Kind: "text"},
	}, Rows: []map[string]any{}}
	for cur.Next(ctx) {
		d := cur.Current
		row := map[string]any{}
		if v, err := d.LookupErr("opid"); err == nil {
			row["opid"] = plainText(v)
		} else {
			continue
		}
		for _, k := range []string{"type", "op", "ns", "client", "appName", "planSummary", "desc"} {
			if v, err := d.LookupErr(k); err == nil {
				key := k
				switch k {
				case "appName":
					key = "app"
				case "planSummary":
					key = "plan"
				}
				row[key] = plainText(v)
			}
		}
		if row["client"] == nil {
			if v, err := d.LookupErr("client_s"); err == nil {
				row["client"] = plainText(v)
			}
		}
		if v, err := d.LookupErr("secs_running"); err == nil {
			n, _ := v.AsInt64OK()
			row["secs_running"] = n
		}
		if v, err := d.LookupErr("waitingForLock"); err == nil {
			row["waiting"] = plainText(v)
		}
		if v, err := d.LookupErr("effectiveUsers"); err == nil {
			vals, _ := bson.Raw(v.Value).Values()
			var users []string
			for _, u := range vals {
				if ud, ok := u.DocumentOK(); ok {
					n, _ := ud.Lookup("user").StringValueOK()
					dbn, _ := ud.Lookup("db").StringValueOK()
					users = append(users, n+"@"+dbn)
				}
			}
			row["user"] = strings.Join(users, ", ")
		}
		if v, err := d.LookupErr("command"); err == nil {
			s := string(rawJSON(v, modeDisplay))
			if len(s) > 4000 {
				s = s[:4000] + "…"
			}
			row["command"] = s
		}
		out.Rows = append(out.Rows, row)
	}
	sort.SliceStable(out.Rows, func(i, j int) bool {
		a, _ := out.Rows[i]["secs_running"].(int64)
		b, _ := out.Rows[j]["secs_running"].(int64)
		return a > b
	})
	return out, c.clean(cur.Err())
}

// plainText 值的纯文本（字符串原样，其他写成展示用 JSON）。
func plainText(v bson.RawValue) string {
	switch v.Type {
	case bson.TypeString:
		return v.StringValue()
	case bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128:
		return numText(v)
	case bson.TypeBoolean:
		return strconv.FormatBool(v.Boolean())
	case bson.TypeDateTime:
		return time.UnixMilli(v.DateTime()).UTC().Format(time.RFC3339)
	}
	return string(rawJSON(v, modeDisplay))
}

func (c *Conn) monRepl(ctx context.Context) (*driver.MonitorData, error) {
	raw, err := c.runCmd(ctx, "admin", bson.D{{Key: "replSetGetStatus", Value: 1}})
	if err != nil {
		return nil, err
	}
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "name", Label: "成员", LabelEN: "Member"}, {Key: "state", Label: "状态", LabelEN: "State"},
		{Key: "health", Label: "健康", LabelEN: "Health"}, {Key: "uptime", Label: "运行", LabelEN: "Uptime", Kind: "int"},
		{Key: "optime", Label: "最后操作", LabelEN: "Last op", Kind: "datetime"}, {Key: "lag_s", Label: "延迟（秒）", LabelEN: "Lag (s)", Kind: "int"},
		{Key: "ping_ms", Label: "心跳（毫秒）", LabelEN: "Ping (ms)", Kind: "ms"}, {Key: "sync_source", Label: "同步源", LabelEN: "Sync source"},
	}, Rows: []map[string]any{}}
	var primaryOp int64
	members := arrayDocs(raw, "members")
	for _, m := range members {
		if s, _ := m.Lookup("stateStr").StringValueOK(); s == "PRIMARY" {
			primaryOp, _ = m.Lookup("optimeDate").DateTimeOK()
		}
	}
	for _, m := range members {
		row := map[string]any{}
		row["name"], _ = m.Lookup("name").StringValueOK()
		row["state"], _ = m.Lookup("stateStr").StringValueOK()
		if h, ok := m.Lookup("health").AsFloat64OK(); ok {
			if h >= 1 {
				row["health"] = "正常"
			} else {
				row["health"] = "不可达"
			}
		}
		if u, ok := m.Lookup("uptime").AsInt64OK(); ok {
			row["uptime"] = u
		}
		if t, ok := m.Lookup("optimeDate").DateTimeOK(); ok {
			row["optime"] = time.UnixMilli(t).UTC().Format(time.RFC3339)
			if primaryOp > 0 {
				row["lag_s"] = (primaryOp - t) / 1000
			}
		}
		if p, ok := m.Lookup("pingMs").AsInt64OK(); ok {
			row["ping_ms"] = p
		}
		row["sync_source"], _ = m.Lookup("syncSourceHost").StringValueOK()
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// flatten 把嵌套文档展开成「点号路径 → 文本」。
func flatten(prefix string, d bson.Raw, out map[string]string, depth int) {
	elems, _ := d.Elements()
	for _, e := range elems {
		k := e.Key()
		if prefix != "" {
			k = prefix + "." + k
		}
		v := e.Value()
		if v.Type == bson.TypeEmbeddedDocument && depth < 6 {
			flatten(k, bson.Raw(v.Value), out, depth+1)
			continue
		}
		s := plainText(v)
		if len(s) > 2000 {
			s = s[:2000] + "…"
		}
		out[k] = s
	}
}

func (c *Conn) monParams(ctx context.Context) (*driver.MonitorData, error) {
	vals := map[string]string{}
	raw, err := c.runCmd(ctx, "admin", bson.D{{Key: "getParameter", Value: "*"}})
	if err != nil {
		return nil, err
	}
	flatten("", raw, vals, 0)
	delete(vals, "ok")
	for k := range vals {
		if strings.HasPrefix(k, "$") || strings.HasPrefix(k, "operationTime") {
			delete(vals, k)
		}
	}
	if opts, err := c.runCmd(ctx, "admin", bson.D{{Key: "getCmdLineOpts", Value: 1}}); err == nil {
		if p, err := opts.LookupErr("parsed"); err == nil {
			flatten("cmdline", bson.Raw(p.Value), vals, 0)
		}
	}
	return &driver.MonitorData{Values: vals}, nil
}

func (c *Conn) monSizes(ctx context.Context, limit int) (*driver.MonitorData, error) {
	dbs, err := c.databases(ctx)
	if err != nil {
		return nil, err
	}
	type row struct {
		db, coll                    string
		count, size, storage, index int64
	}
	var rows []row
	scanned := 0
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for _, d := range dbs {
		db, _ := d.Lookup("name").StringValueOK()
		if db == "local" || db == "config" || scanned >= 2000 || sctx.Err() != nil {
			continue
		}
		list, err := c.listColls(sctx, db, bson.D{{Key: "type", Value: bson.D{{Key: "$ne", Value: "view"}}}})
		if err != nil {
			continue
		}
		for _, e := range list {
			if scanned >= 2000 || sctx.Err() != nil {
				break
			}
			scanned++
			st := c.statsOf(sctx, db, e.name)
			if st == nil {
				continue
			}
			rows = append(rows, row{db, e.name, st.Count, st.Size, st.StorageSize, st.IndexSize})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].size+rows[i].index > rows[j].size+rows[j].index })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "db", Label: "库", LabelEN: "Database"}, {Key: "collection", Label: "集合", LabelEN: "Collection"},
		{Key: "count", Label: "文档数", LabelEN: "Documents", Kind: "int"}, {Key: "size", Label: "数据", LabelEN: "Data", Kind: "bytes"},
		{Key: "storage", Label: "存储", LabelEN: "Storage", Kind: "bytes"}, {Key: "index", Label: "索引", LabelEN: "Indexes", Kind: "bytes"},
	}, Rows: []map[string]any{}}
	for _, r := range rows {
		out.Rows = append(out.Rows, map[string]any{"db": r.db, "collection": r.coll, "count": r.count, "size": r.size, "storage": r.storage, "index": r.index})
	}
	return out, nil
}

func (c *Conn) monSlow(ctx context.Context, limit int) (*driver.MonitorData, error) {
	out := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "time", Label: "时间", LabelEN: "Time", Kind: "datetime"}, {Key: "source", Label: "来源", LabelEN: "Source"},
		{Key: "ns", Label: "命名空间", LabelEN: "Namespace"}, {Key: "op", Label: "操作", LabelEN: "Op"},
		{Key: "millis", Label: "耗时", LabelEN: "Duration", Kind: "ms"}, {Key: "docs_examined", Label: "扫描文档", LabelEN: "Docs examined", Kind: "int"},
		{Key: "plan", Label: "计划", LabelEN: "Plan"}, {Key: "command", Label: "命令", LabelEN: "Command", Kind: "text"},
	}, Rows: []map[string]any{}}
	type item struct {
		at  int64
		row map[string]any
	}
	var items []item
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// profiler
	if dbs, err := c.databases(sctx); err == nil {
		for _, d := range dbs {
			db, _ := d.Lookup("name").StringValueOK()
			if db == "local" || db == "config" || sctx.Err() != nil {
				continue
			}
			st, err := c.runCmd(sctx, db, bson.D{{Key: "profile", Value: -1}})
			if err != nil {
				continue
			}
			if lv, _ := st.Lookup("was").AsInt64OK(); lv == 0 {
				continue
			}
			cur, err := c.db(db).Collection("system.profile").Find(sctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "millis", Value: -1}}).SetLimit(int64(limit)))
			if err != nil {
				continue
			}
			for cur.Next(sctx) {
				p := cur.Current
				row := map[string]any{"source": "profiler"}
				ts, _ := p.Lookup("ts").DateTimeOK()
				row["time"] = time.UnixMilli(ts).UTC().Format(time.RFC3339)
				row["ns"], _ = p.Lookup("ns").StringValueOK()
				row["op"], _ = p.Lookup("op").StringValueOK()
				if ms, ok := p.Lookup("millis").AsInt64OK(); ok {
					row["millis"] = ms
				}
				if n, ok := p.Lookup("docsExamined").AsInt64OK(); ok {
					row["docs_examined"] = n
				}
				row["plan"], _ = p.Lookup("planSummary").StringValueOK()
				if cmd, err := p.LookupErr("command"); err == nil {
					s := string(rawJSON(cmd, modeDisplay))
					if len(s) > 4000 {
						s = s[:4000] + "…"
					}
					row["command"] = s
				}
				items = append(items, item{ts, row})
			}
			_ = cur.Close(sctx)
		}
	}
	// 服务器日志里的 Slow query（4.4 起是结构化 JSON 日志）
	if raw, err := c.runPrimary(sctx, "admin", bson.D{{Key: "getLog", Value: "global"}}); err == nil {
		if v, err := raw.LookupErr("log"); err == nil {
			lines, _ := bson.Raw(v.Value).Values()
			for _, l := range lines {
				s, ok := l.StringValueOK()
				if !ok || !strings.Contains(s, `"Slow query"`) {
					continue
				}
				var entry struct {
					T struct {
						Date string `json:"$date"`
					} `json:"t"`
					Attr map[string]any `json:"attr"`
				}
				if json.Unmarshal([]byte(s), &entry) != nil {
					continue
				}
				row := map[string]any{"source": "log"}
				at := int64(0)
				if t, err := time.Parse(time.RFC3339Nano, entry.T.Date); err == nil {
					row["time"] = t.UTC().Format(time.RFC3339)
					at = t.UnixMilli()
				}
				row["ns"], _ = entry.Attr["ns"].(string)
				row["op"], _ = entry.Attr["type"].(string)
				if ms, ok := entry.Attr["durationMillis"].(float64); ok {
					row["millis"] = int64(ms)
				}
				if n, ok := entry.Attr["docsExamined"].(float64); ok {
					row["docs_examined"] = int64(n)
				}
				row["plan"], _ = entry.Attr["planSummary"].(string)
				if cmd, ok := entry.Attr["command"]; ok {
					b, _ := json.Marshal(cmd)
					s := string(b)
					if len(s) > 4000 {
						s = s[:4000] + "…"
					}
					row["command"] = s
				}
				items = append(items, item{at, row})
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].at > items[j].at })
	for i, it := range items {
		if i >= limit {
			break
		}
		out.Rows = append(out.Rows, it.row)
	}
	return out, nil
}

var _ driver.MonitorProvider = (*Conn)(nil)
