package elasticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 监控（docs/drivers/elasticsearch.md §9）。

// MonitorSections 实现 driver.MonitorProvider。
func (c *Conn) MonitorSections(ctx context.Context) ([]driver.MonitorSection, error) {
	return []driver.MonitorSection{
		{ID: "status", Label: "状态", LabelEN: "Status", Kind: driver.MonitorMetrics, RefreshSec: 5, Metrics: []driver.MetricDef{
			{Key: "search_query_total", Label: "查询", LabelEN: "Queries", Unit: "ops", Rate: true, Chart: "ops"},
			{Key: "indexing_index_total", Label: "写入", LabelEN: "Indexing", Unit: "ops", Rate: true, Chart: "ops"},
			{Key: "search_query_time_ms", Label: "查询耗时", LabelEN: "Query time", Unit: "ms", Rate: true, Chart: "latency"},
			{Key: "indexing_index_time_ms", Label: "写入耗时", LabelEN: "Indexing time", Unit: "ms", Rate: true, Chart: "latency"},
			{Key: "jvm_heap_used_bytes", Label: "堆内存已用", LabelEN: "Heap used", Unit: "bytes", Chart: "heap"},
			{Key: "jvm_heap_max_bytes", Label: "堆内存上限", LabelEN: "Heap max", Unit: "bytes", Chart: "heap"},
			{Key: "jvm_heap_percent", Label: "堆内存占用（最高的节点）", LabelEN: "Heap used (max node)", Unit: "percent", Chart: "heap_pct"},
			{Key: "cpu_percent", Label: "CPU（节点平均）", LabelEN: "CPU (node average)", Unit: "percent", Chart: "cpu"},
			{Key: "docs_count", Label: "文档数", LabelEN: "Documents", Unit: "count", Chart: "docs"},
			{Key: "store_bytes", Label: "存储", LabelEN: "Store size", Unit: "bytes", Chart: "store"},
			{Key: "fs_free_bytes", Label: "磁盘可用", LabelEN: "Disk free", Unit: "bytes", Chart: "disk"},
			{Key: "fs_total_bytes", Label: "磁盘总量", LabelEN: "Disk total", Unit: "bytes", Chart: "disk"},
			{Key: "active_shards", Label: "活动分片", LabelEN: "Active shards", Unit: "count", Chart: "shards"},
			{Key: "unassigned_shards", Label: "未分配分片", LabelEN: "Unassigned shards", Unit: "count", Chart: "shards"},
			{Key: "nodes", Label: "节点", LabelEN: "Nodes", Unit: "count", Chart: "nodes"},
			{Key: "data_nodes", Label: "数据节点", LabelEN: "Data nodes", Unit: "count", Chart: "nodes"},
			{Key: "http_open", Label: "HTTP 连接", LabelEN: "HTTP connections", Unit: "count", Chart: "http"},
			{Key: "search_rejected", Label: "查询线程池拒绝", LabelEN: "Search rejections", Unit: "ops", Rate: true, Chart: "rejected"},
			{Key: "write_rejected", Label: "写入线程池拒绝", LabelEN: "Write rejections", Unit: "ops", Rate: true, Chart: "rejected"},
			{Key: "gc_old_count", Label: "老年代 GC", LabelEN: "Old GC", Unit: "ops", Rate: true, Chart: "gc"},
			{Key: "gc_young_count", Label: "年轻代 GC", LabelEN: "Young GC", Unit: "ops", Rate: true, Chart: "gc"},
		}},
		{ID: "health", Label: "集群健康", LabelEN: "Cluster health", Kind: driver.MonitorKV, RefreshSec: 10},
		{ID: "processes", Label: "任务", LabelEN: "Tasks", Kind: driver.MonitorTable, RefreshSec: 5, Manage: true, RowKey: "id",
			Actions: []driver.MonitorAction{{ID: "cancel", Label: "取消", LabelEN: "Cancel", Danger: true}},
			Help:    "服务器上正在执行的顶层任务（GET _tasks）。opaque_id 以 lemi- 开头的是 Lemi 会话发出的请求。", HelpEN: "Top-level tasks running on the cluster (GET _tasks)."},
		{ID: "nodes", Label: "节点", LabelEN: "Nodes", Kind: driver.MonitorTable, RefreshSec: 10, RowKey: "name"},
		{ID: "sizes", Label: "索引大小", LabelEN: "Index sizes", Kind: driver.MonitorTable, RowKey: "index"},
		{ID: "variables", Label: "集群设置", LabelEN: "Cluster settings", Kind: driver.MonitorKV,
			Help: "生效值：临时设置（transient）优先于持久设置（persistent），都没有时为默认值。", HelpEN: "Effective values: transient > persistent > default."},
		{ID: "slowlog", Label: "搜索慢日志", LabelEN: "Search slow log", Kind: driver.MonitorTable, RowKey: "index",
			Help:   "慢日志写在各节点的日志文件里（<集群名>_index_search_slowlog.json），这里只列各索引的阈值设置；用 PUT <索引>/_settings 设置 index.search.slowlog.threshold.query.warn 等打开。",
			HelpEN: "Slow logs are written to node log files; this lists each index's thresholds. Enable with PUT <index>/_settings."},
	}, nil
}

// MonitorData 实现 driver.MonitorProvider。
func (c *Conn) MonitorData(ctx context.Context, section string, q map[string]string) (*driver.MonitorData, error) {
	switch section {
	case "status":
		return c.monitorStatus(ctx)
	case "health":
		var h map[string]any
		if err := c.call(ctx, http.MethodGet, "_cluster/health", nil, nil, &h); err != nil {
			return nil, err
		}
		vals := map[string]string{}
		for k, v := range h {
			vals[k] = esapi.Str(v)
		}
		return &driver.MonitorData{Values: vals}, nil
	case "processes":
		return c.monitorTasks(ctx)
	case "nodes":
		return c.monitorNodes(ctx)
	case "sizes":
		limit, _ := strconv.Atoi(q["limit"])
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		return c.monitorSizes(ctx, limit)
	case "variables":
		return c.monitorSettings(ctx)
	case "slowlog":
		return c.monitorSlowlog(ctx)
	}
	return nil, driver.ErrUnsupported
}

// MonitorAction 实现 driver.MonitorProvider：取消任务。
func (c *Conn) MonitorAction(ctx context.Context, section, action, id string) error {
	if section != "processes" || action != "cancel" {
		return driver.ErrUnsupported
	}
	if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "/?#") {
		return errors.New("任务 ID 不正确")
	}
	var out struct {
		NodeFailures []struct {
			Reason string          `json:"reason"`
			Caused json.RawMessage `json:"caused_by"`
		} `json:"node_failures"`
		TaskFailures []struct {
			Reason json.RawMessage `json:"reason"`
		} `json:"task_failures"`
	}
	if err := c.callPath(ctx, http.MethodPost, []string{"_tasks", id, "_cancel"}, nil, nil, &out); err != nil {
		return err
	}
	if len(out.NodeFailures) > 0 || len(out.TaskFailures) > 0 {
		return errors.New("取消失败：任务不存在、已经结束或不能取消")
	}
	return nil
}

func (c *Conn) monitorStatus(ctx context.Context) (*driver.MonitorData, error) {
	var h map[string]any
	if err := c.call(ctx, http.MethodGet, "_cluster/health", nil, nil, &h); err != nil {
		return nil, err
	}
	vals := map[string]string{
		"active_shards": esapi.Str(h["active_shards"]), "unassigned_shards": esapi.Str(h["unassigned_shards"]),
		"nodes": esapi.Str(h["number_of_nodes"]), "data_nodes": esapi.Str(h["number_of_data_nodes"]),
	}
	var ns struct {
		Nodes map[string]map[string]any `json:"nodes"`
	}
	if err := c.call(ctx, http.MethodGet, "_nodes/stats/indices,jvm,os,process,fs,http,thread_pool", nil, nil, &ns); err != nil {
		return &driver.MonitorData{Values: vals}, nil // 没有 monitor 权限时只给集群健康
	}
	var sums = map[string]int64{}
	var heapPct, cpuSum, cpuN int64
	for _, n := range ns.Nodes {
		add := func(key string, path ...string) { sums[key] += esapi.Int(esapi.M(n, path...)) }
		add("docs_count", "indices", "docs", "count")
		add("store_bytes", "indices", "store", "size_in_bytes")
		add("search_query_total", "indices", "search", "query_total")
		add("search_query_time_ms", "indices", "search", "query_time_in_millis")
		add("indexing_index_total", "indices", "indexing", "index_total")
		add("indexing_index_time_ms", "indices", "indexing", "index_time_in_millis")
		add("jvm_heap_used_bytes", "jvm", "mem", "heap_used_in_bytes")
		add("jvm_heap_max_bytes", "jvm", "mem", "heap_max_in_bytes")
		add("fs_free_bytes", "fs", "total", "available_in_bytes")
		add("fs_total_bytes", "fs", "total", "total_in_bytes")
		add("http_open", "http", "current_open")
		add("search_rejected", "thread_pool", "search", "rejected")
		add("write_rejected", "thread_pool", "write", "rejected")
		add("gc_old_count", "jvm", "gc", "collectors", "old", "collection_count")
		add("gc_young_count", "jvm", "gc", "collectors", "young", "collection_count")
		if p := esapi.Int(esapi.M(n, "jvm", "mem", "heap_used_percent")); p > heapPct {
			heapPct = p
		}
		if cpu := esapi.M(n, "os", "cpu", "percent"); cpu != nil {
			cpuSum += esapi.Int(cpu)
			cpuN++
		}
	}
	for k, v := range sums {
		vals[k] = strconv.FormatInt(v, 10)
	}
	vals["jvm_heap_percent"] = strconv.FormatInt(heapPct, 10)
	if cpuN > 0 {
		vals["cpu_percent"] = strconv.FormatInt(cpuSum/cpuN, 10)
	}
	return &driver.MonitorData{Values: vals}, nil
}

func (c *Conn) monitorTasks(ctx context.Context) (*driver.MonitorData, error) {
	var out struct {
		Nodes map[string]struct {
			Name  string `json:"name"`
			Tasks map[string]struct {
				Action       string            `json:"action"`
				Description  string            `json:"description"`
				StartTime    json.Number       `json:"start_time_in_millis"`
				RunningNanos json.Number       `json:"running_time_in_nanos"`
				Cancellable  bool              `json:"cancellable"`
				Cancelled    bool              `json:"cancelled"`
				ParentTaskID string            `json:"parent_task_id"`
				Headers      map[string]string `json:"headers"`
				Type         string            `json:"type"`
			} `json:"tasks"`
		} `json:"nodes"`
	}
	if err := c.call(ctx, http.MethodGet, "_tasks", map[string]string{"detailed": "true"}, nil, &out); err != nil {
		return nil, err
	}
	data := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "id", Label: "任务", LabelEN: "Task"}, {Key: "action", Label: "动作", LabelEN: "Action"},
		{Key: "description", Label: "说明", LabelEN: "Description", Kind: "text"}, {Key: "running_ms", Label: "已运行", LabelEN: "Running", Kind: "ms"},
		{Key: "node", Label: "节点", LabelEN: "Node"}, {Key: "cancellable", Label: "可取消", LabelEN: "Cancellable"},
		{Key: "opaque_id", Label: "来源", LabelEN: "Opaque ID"},
	}, Rows: []map[string]any{}}
	for _, n := range out.Nodes {
		for id, t := range n.Tasks {
			if t.ParentTaskID != "" {
				continue
			}
			if strings.HasPrefix(t.Action, "cluster:monitor/tasks/lists") {
				continue // 列任务这个请求本身
			}
			nanos, _ := t.RunningNanos.Int64()
			data.Rows = append(data.Rows, map[string]any{"id": id, "action": t.Action, "description": t.Description, "running_ms": nanos / 1e6,
				"node": n.Name, "cancellable": t.Cancellable, "opaque_id": t.Headers["X-Opaque-Id"]})
		}
	}
	sort.Slice(data.Rows, func(i, j int) bool {
		return esapi.Int(data.Rows[i]["running_ms"]) > esapi.Int(data.Rows[j]["running_ms"])
	})
	return data, nil
}

func (c *Conn) monitorNodes(ctx context.Context) (*driver.MonitorData, error) {
	var rows []map[string]any
	master := "master"
	if c.flavor.OpenSearch() {
		master = "cluster_manager" // OpenSearch 2 把 master 改名为 cluster_manager
	}
	if err := c.call(ctx, http.MethodGet, "_cat/nodes", map[string]string{"format": "json", "h": "name,ip,node.role," + master + ",version,heap.percent,ram.percent,cpu,load_1m,disk.used_percent"}, nil, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		if v, ok := r["cluster_manager"]; ok {
			r["master"] = v
		}
	}
	data := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "name", Label: "名称", LabelEN: "Name"}, {Key: "ip", Label: "地址", LabelEN: "IP"}, {Key: "roles", Label: "角色", LabelEN: "Roles"},
		{Key: "master", Label: "主节点", LabelEN: "Master"}, {Key: "version", Label: "版本", LabelEN: "Version"},
		{Key: "heap_percent", Label: "堆内存 %", LabelEN: "Heap %", Kind: "int"}, {Key: "ram_percent", Label: "内存 %", LabelEN: "RAM %", Kind: "int"},
		{Key: "cpu", Label: "CPU %", LabelEN: "CPU %", Kind: "int"}, {Key: "load_1m", Label: "负载", LabelEN: "Load 1m"},
		{Key: "disk_used_percent", Label: "磁盘 %", LabelEN: "Disk %"},
	}, Rows: []map[string]any{}}
	for _, r := range rows {
		data.Rows = append(data.Rows, map[string]any{"name": r["name"], "ip": r["ip"], "roles": r["node.role"], "master": r["master"] == "*", "version": r["version"],
			"heap_percent": esapi.Int(r["heap.percent"]), "ram_percent": esapi.Int(r["ram.percent"]), "cpu": esapi.Int(r["cpu"]), "load_1m": r["load_1m"],
			"disk_used_percent": r["disk.used_percent"]})
	}
	sort.Slice(data.Rows, func(i, j int) bool { return esapi.Str(data.Rows[i]["name"]) < esapi.Str(data.Rows[j]["name"]) })
	return data, nil
}

func (c *Conn) monitorSizes(ctx context.Context, limit int) (*driver.MonitorData, error) {
	rows, err := c.catIndices(ctx, "", c.expandWildcards())
	if err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return num(rows[i].StoreSize) > num(rows[j].StoreSize) })
	data := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "index", Label: "索引", LabelEN: "Index"}, {Key: "health", Label: "健康", LabelEN: "Health"}, {Key: "status", Label: "状态", LabelEN: "Status"},
		{Key: "pri", Label: "主分片", LabelEN: "Primaries", Kind: "int"}, {Key: "rep", Label: "副本", LabelEN: "Replicas", Kind: "int"},
		{Key: "docs_count", Label: "文档数", LabelEN: "Docs", Kind: "int"}, {Key: "docs_deleted", Label: "已删除", LabelEN: "Deleted", Kind: "int"},
		{Key: "store_bytes", Label: "总大小", LabelEN: "Store", Kind: "bytes"}, {Key: "pri_store_bytes", Label: "主分片大小", LabelEN: "Primary store", Kind: "bytes"},
	}, Rows: []map[string]any{}}
	for i, r := range rows {
		if i >= limit {
			break
		}
		data.Rows = append(data.Rows, map[string]any{"index": r.Index, "health": r.Health, "status": r.Status, "pri": num(r.Pri), "rep": num(r.Rep),
			"docs_count": num(r.DocsCount), "docs_deleted": num(r.DocsDeleted), "store_bytes": num(r.StoreSize), "pri_store_bytes": num(r.PriStoreSize)})
	}
	return data, nil
}

func (c *Conn) monitorSettings(ctx context.Context) (*driver.MonitorData, error) {
	var out struct {
		Persistent map[string]any `json:"persistent"`
		Transient  map[string]any `json:"transient"`
		Defaults   map[string]any `json:"defaults"`
	}
	if err := c.call(ctx, http.MethodGet, "_cluster/settings", map[string]string{"include_defaults": "true", "flat_settings": "true"}, nil, &out); err != nil {
		return nil, err
	}
	vals := map[string]string{}
	for _, m := range []map[string]any{out.Defaults, out.Persistent, out.Transient} {
		for k, v := range m {
			vals[k] = esapi.Str(v)
		}
	}
	return &driver.MonitorData{Values: vals}, nil
}

func (c *Conn) monitorSlowlog(ctx context.Context) (*driver.MonitorData, error) {
	var out map[string]struct {
		Settings map[string]any `json:"settings"`
	}
	if err := c.call(ctx, http.MethodGet, "_all/_settings/index.search.slowlog.*,index.indexing.slowlog.*",
		map[string]string{"flat_settings": "true", "expand_wildcards": c.expandWildcards()}, nil, &out); err != nil {
		return nil, err
	}
	data := &driver.MonitorData{Columns: []driver.MonitorColumn{
		{Key: "index", Label: "索引", LabelEN: "Index"}, {Key: "query_warn", Label: "查询 warn", LabelEN: "Query warn"},
		{Key: "query_info", Label: "查询 info", LabelEN: "Query info"}, {Key: "fetch_warn", Label: "取回 warn", LabelEN: "Fetch warn"},
		{Key: "indexing_warn", Label: "写入 warn", LabelEN: "Indexing warn"}, {Key: "other", Label: "其他设置", LabelEN: "Other", Kind: "text"},
	}, Rows: []map[string]any{}}
	names := make([]string, 0, len(out))
	for k := range out {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, idx := range names {
		s := out[idx].Settings
		row := map[string]any{"index": idx,
			"query_warn":    esapi.Str(s["index.search.slowlog.threshold.query.warn"]),
			"query_info":    esapi.Str(s["index.search.slowlog.threshold.query.info"]),
			"fetch_warn":    esapi.Str(s["index.search.slowlog.threshold.fetch.warn"]),
			"indexing_warn": esapi.Str(s["index.indexing.slowlog.threshold.index.warn"])}
		var other []string
		for k, v := range s {
			switch k {
			case "index.search.slowlog.threshold.query.warn", "index.search.slowlog.threshold.query.info", "index.search.slowlog.threshold.fetch.warn",
				"index.indexing.slowlog.threshold.index.warn":
				continue
			}
			other = append(other, strings.TrimPrefix(k, "index.")+"="+esapi.Str(v))
		}
		sort.Strings(other)
		row["other"] = strings.Join(other, "; ")
		data.Rows = append(data.Rows, row)
	}
	return data, nil
}

var _ driver.MonitorProvider = (*Conn)(nil)
