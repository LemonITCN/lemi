package elasticsearch

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// 语句分类（docs/drivers/elasticsearch.md §5.4）：按方法与接口路径判断只读、写数据、改结构、管理、一律禁止与必须确认，
// 并从路径与请求体里取出引用的索引表达式（AI 白名单用）。

// Classify 对一条 Dev Tools 请求分类（sqlclass.Language）。
func Classify(stmt string) sqlclass.Info {
	r, err := ParseRequest(stmt)
	if err != nil {
		kw := strings.ToUpper(strings.TrimSpace(firstField(stmt)))
		if len(kw) > 16 {
			kw = kw[:16]
		}
		return sqlclass.Info{Kind: sqlclass.Other, Keyword: kw, TablesComplete: false}
	}
	return classifyRequest(r)
}

func firstField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// apiParts 把路径分成索引表达式与接口部分；旧路径 _xpack/<x> 与 OpenSearch 的 _opendistro 按新路径处理。
func apiParts(path []string) (idx string, hasIdx bool, api []string) {
	segs := append([]string(nil), path...)
	if len(segs) > 0 && !strings.HasPrefix(segs[0], "_") {
		idx, hasIdx, segs = segs[0], true, segs[1:]
	} else if len(segs) > 0 && segs[0] == "_all" {
		idx, hasIdx, segs = "_all", true, segs[1:]
	}
	if len(segs) >= 2 && segs[0] == "_xpack" {
		switch segs[1] {
		case "security", "sql", "watcher", "license", "ml", "rollup", "graph", "migration", "monitoring":
			segs = append([]string{"_" + segs[1]}, segs[2:]...)
		}
	}
	if len(segs) > 0 && segs[0] == "_opendistro" {
		segs = append([]string{"_plugins"}, segs[1:]...)
	}
	return idx, hasIdx, segs
}

// splitExpr 把索引表达式拆成名字；_all 与空表示全部（*）。
func splitExpr(expr string) []string {
	if expr == "" || expr == "_all" {
		return []string{"*"}
	}
	var out []string
	for _, p := range strings.Split(expr, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == "_all" {
			p = "*"
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return []string{"*"}
	}
	return out
}

type classifier struct {
	r      *Request
	idx    string
	hasIdx bool
	api    []string
	info   sqlclass.Info
	refs   []string
	// incomplete 表引用解析不完整
	incomplete bool
}

func (c *classifier) ref(names ...string) {
	for _, n := range names {
		if n == "" {
			continue
		}
		if strings.ContainsAny(n, "<>{}") {
			c.incomplete = true // 日期数学
		}
		c.refs = append(c.refs, n)
	}
}

// refIdx 引用路径里的索引；没有索引时引用全部（*）。
func (c *classifier) refIdx() {
	if c.hasIdx {
		c.ref(splitExpr(c.idx)...)
	} else {
		c.ref("*")
	}
}

// refIdxOnly 只在路径里有索引时引用。
func (c *classifier) refIdxOnly() {
	if c.hasIdx {
		c.ref(splitExpr(c.idx)...)
	}
}

func (c *classifier) read() {
	c.info.Kind, c.info.ReturnsRows = sqlclass.Read, true
}

func (c *classifier) set(k sqlclass.Kind) { c.info.Kind = k }

func (c *classifier) apiAt(i int) string {
	if i < len(c.api) {
		return c.api[i]
	}
	return ""
}

func (c *classifier) body(i int) json.RawMessage {
	if i < len(c.r.Bodies) {
		return c.r.Bodies[i]
	}
	return nil
}

// keyword 生成 Keyword：方法 + 接口（大写）；只有索引时为 INDEX。
func (c *classifier) keyword() string {
	name := "INDEX"
	if len(c.api) > 0 {
		name = c.api[0]
		if !strings.HasPrefix(name, "_") {
			name = "DOC" // 7.x 旧索引的类型路径
		}
		switch name {
		case "_cat", "_cluster", "_security", "_ingest", "_ilm", "_slm", "_snapshot", "_data_stream", "_search", "_msearch", "_nodes", "_tasks",
			"_index_template", "_component_template", "_template", "_plugins", "_cache", "_validate", "_sql", "_query", "_render":
			if len(c.api) > 1 {
				next := c.api[1]
				if name == "_snapshot" || name == "_data_stream" || name == "_index_template" || name == "_component_template" || name == "_template" || name == "_tasks" || name == "_nodes" {
					// 第二段是用户起的名字时不写进关键字，只写后面固定的接口名（例如 _restore、_cancel）
					next = ""
					for _, s := range c.api[1:] {
						if strings.HasPrefix(s, "_") {
							next = s
						}
					}
				}
				if next != "" {
					name += "/" + next
				}
			}
		}
	}
	return strings.ToUpper(c.r.Method + " " + name)
}

func classifyRequest(r *Request) sqlclass.Info {
	idx, hasIdx, api := apiParts(r.Path)
	c := &classifier{r: r, idx: idx, hasIdx: hasIdx, api: api}
	c.info.TablesComplete = true
	c.classify()
	c.info.Keyword = c.keyword()
	if c.info.Kind == "" {
		c.info.Kind = sqlclass.Other
	}
	if c.info.Kind == sqlclass.Other {
		c.incomplete = true
	}
	seen := map[string]bool{}
	for _, n := range c.refs {
		if seen[n] {
			continue
		}
		seen[n] = true
		c.info.Tables = append(c.info.Tables, sqlclass.TableRef{Table: n})
	}
	c.info.TablesComplete = !c.incomplete
	return c.info
}

func (c *classifier) classify() {
	m := c.r.Method
	get := m == "GET" || m == "HEAD"
	for _, s := range c.api {
		if s == "_shutdown" {
			c.set(sqlclass.Admin)
			c.info.Forbidden = "关闭节点"
			return
		}
	}
	if len(c.api) == 0 {
		// 只有索引：建、删、查索引
		c.refIdx()
		switch m {
		case "GET", "HEAD":
			c.read()
		case "PUT":
			c.set(sqlclass.DDL)
		case "DELETE":
			c.set(sqlclass.DDL)
			c.info.Dangerous = "删除索引（不可撤销）"
			if !c.hasIdx || strings.ContainsAny(c.idx, "*,") || c.idx == "_all" {
				c.info.Dangerous = "删除匹配的全部索引（不可撤销）"
			}
			c.info.Confirm = "删除索引必须由用户确认"
		}
		return
	}
	name := c.api[0]
	if !strings.HasPrefix(name, "_") {
		// 7.x 旧索引的类型路径 <索引>/<类型>/<id>
		c.refIdxOnly()
		if get {
			c.read()
		} else if m == "PUT" || m == "POST" || m == "DELETE" {
			c.set(sqlclass.DML)
		}
		return
	}
	switch name {
	case "_search":
		switch c.apiAt(1) {
		case "scroll":
			c.read()
			return
		case "point_in_time":
			c.read()
			if m == "POST" {
				c.refIdx()
			}
			return
		}
		if get || m == "POST" {
			c.read()
			c.refIdx()
		}
	case "_msearch":
		if get || m == "POST" {
			c.read()
			c.refIdxOnly()
			c.msearchRefs()
		}
	case "_mget":
		if get || m == "POST" {
			c.read()
			c.refIdxOnly()
			c.mgetRefs()
		}
	case "_count", "_field_caps", "_validate", "_explain", "_termvectors", "_mtermvectors", "_terms_enum", "_knn_search", "_search_shards",
		"_rank_eval", "_eql", "_disk_usage", "_field_usage_stats", "_graph", "_async_search", "_resolve":
		if get || m == "POST" || (m == "DELETE" && name == "_async_search") {
			c.read()
			if name == "_resolve" {
				if len(c.api) >= 3 {
					c.ref(splitExpr(c.api[2])...)
				}
			} else if !(name == "_async_search" && len(c.api) > 1) {
				c.refIdx()
			}
		}
	case "_analyze", "_render":
		if get || m == "POST" {
			c.read()
			c.refIdxOnly()
		}
	case "_pit":
		if m == "POST" || m == "DELETE" || get {
			c.read()
			if m == "POST" {
				c.refIdx()
			}
		}
	case "_sql":
		c.read()
		c.sqlRefs(false)
	case "_query":
		c.read()
		c.esqlRefs()
	case "_doc", "_create", "_update", "_source":
		c.refIdxOnly()
		if !c.hasIdx {
			c.incomplete = true
		}
		if get {
			c.read()
		} else if name != "_source" && (m == "PUT" || m == "POST" || m == "DELETE") {
			c.set(sqlclass.DML)
		}
	case "_bulk":
		if m == "POST" || m == "PUT" {
			c.set(sqlclass.DML)
			c.refIdxOnly()
			c.bulkRefs()
		}
	case "_update_by_query":
		if m == "POST" {
			c.set(sqlclass.DML)
			c.refIdx()
			if !hasQuery(c.body(0)) {
				c.info.Dangerous = "没有查询条件，会修改全部文档"
			}
		}
	case "_delete_by_query":
		if m == "POST" {
			c.set(sqlclass.DML)
			c.refIdx()
			c.info.Dangerous = "按条件删除文档"
			if !hasQuery(c.body(0)) {
				c.info.Dangerous = "删除全部文档"
				c.info.Confirm = "清空索引必须由用户确认"
			}
		}
	case "_reindex":
		if len(c.api) > 1 {
			if m == "POST" {
				c.set(sqlclass.Admin) // _rethrottle
			}
			return
		}
		if m == "POST" {
			c.set(sqlclass.DML)
			c.reindexRefs()
		}
	case "_mapping", "_mappings":
		c.refIdx()
		if get {
			c.read()
		} else if m == "PUT" || m == "POST" {
			c.set(sqlclass.DDL)
			if !c.hasIdx {
				c.info.Dangerous = "修改全部索引的映射"
			}
		}
	case "_settings":
		c.refIdx()
		if get {
			c.read()
		} else if m == "PUT" {
			c.set(sqlclass.DDL)
			if !c.hasIdx {
				c.info.Dangerous = "修改全部索引的设置"
			}
		}
	case "_alias", "_aliases":
		if get {
			c.read()
			c.refIdx()
			return
		}
		if m == "PUT" || m == "POST" || m == "DELETE" {
			c.set(sqlclass.DDL)
			if m == "DELETE" {
				c.info.Dangerous = "删除别名"
			}
			if c.hasIdx {
				c.refIdxOnly()
				if len(c.api) > 1 {
					c.ref(splitExpr(c.api[1])...)
				}
			} else {
				c.aliasesRefs()
			}
		}
	case "_open", "_close", "_freeze", "_unfreeze", "_block":
		if m == "POST" || m == "PUT" {
			c.set(sqlclass.DDL)
			c.refIdx()
			if name == "_close" {
				c.info.Dangerous = "关闭后索引不能读写"
			}
		}
	case "_clone", "_shrink", "_split", "_rollover":
		if m == "POST" || m == "PUT" {
			c.set(sqlclass.DDL)
			c.refIdxOnly()
			if len(c.api) > 1 {
				c.ref(c.api[1])
			}
			if !c.hasIdx {
				c.incomplete = true
			}
		}
	case "_refresh", "_flush", "_forcemerge", "_cache", "_synced":
		if get && name == "_refresh" {
			c.read()
		} else if m == "POST" || m == "GET" {
			c.set(sqlclass.Admin)
		}
		c.refIdx()
	case "_stats", "_segments", "_recovery", "_shard_stores", "_upgrade":
		if get {
			c.read()
		} else {
			c.set(sqlclass.Admin)
		}
		c.refIdx()
	case "_cat":
		if get {
			c.read()
			c.catRefs()
		}
	case "_cluster":
		c.clusterRules()
	case "_nodes":
		switch {
		case get:
			c.read()
		case c.apiAt(len(c.api)-1) == "shutdown" && m == "PUT":
			c.set(sqlclass.Admin)
			c.info.Forbidden = "关闭节点"
		case c.apiAt(1) == "reload_secure_settings" || c.apiAt(2) == "reload_secure_settings":
			c.set(sqlclass.Admin)
			c.info.Confirm = "重新加载安全设置必须由用户确认"
		default:
			c.set(sqlclass.Admin)
		}
	case "_tasks":
		if get {
			c.read()
		} else if m == "POST" {
			c.set(sqlclass.Admin)
		}
	case "_index_template", "_component_template", "_template":
		switch {
		case get:
			c.read()
		case m == "POST" && (c.apiAt(1) == "_simulate" || c.apiAt(1) == "_simulate_index" || c.apiAt(2) == "_simulate"):
			c.read()
		case m == "PUT" || m == "POST" || m == "DELETE":
			c.set(sqlclass.DDL)
			if m == "DELETE" {
				c.info.Dangerous = "删除索引模板"
			}
		}
	case "_data_stream":
		switch {
		case get:
			c.read()
			if len(c.api) > 1 && !strings.HasPrefix(c.api[1], "_") {
				c.ref(splitExpr(c.api[1])...)
			} else {
				c.ref("*")
			}
		case m == "PUT" || m == "POST" || m == "DELETE":
			c.set(sqlclass.DDL)
			if len(c.api) > 1 {
				last := c.api[len(c.api)-1]
				if !strings.HasPrefix(last, "_") {
					c.ref(splitExpr(last)...)
				} else if last == "_modify" {
					c.incomplete = true
				}
			} else {
				c.incomplete = true
			}
			if m == "DELETE" {
				c.info.Dangerous = "删除数据流会删除它的全部后备索引（不可撤销）"
				c.info.Confirm = "删除数据流必须由用户确认"
			}
		}
	case "_ingest":
		switch {
		case get:
			c.read()
		case c.apiAt(len(c.api)-1) == "_simulate":
			c.read()
		case m == "PUT" || m == "DELETE" || m == "POST":
			c.set(sqlclass.DDL)
		}
	case "_scripts":
		switch {
		case get:
			c.read()
		case c.apiAt(1) == "painless" && c.apiAt(2) == "_execute":
			c.read()
		case m == "PUT" || m == "POST" || m == "DELETE":
			c.set(sqlclass.DDL)
		}
	case "_ilm":
		switch {
		case get:
			c.read()
			c.refIdxOnly()
		case c.apiAt(1) == "policy" && (m == "PUT" || m == "DELETE"):
			c.set(sqlclass.DDL)
		default:
			c.set(sqlclass.Admin)
			c.refIdxOnly()
		}
	case "_enrich":
		switch {
		case get:
			c.read()
		case c.apiAt(len(c.api)-1) == "_execute":
			c.set(sqlclass.Admin)
		default:
			c.set(sqlclass.DDL)
		}
	case "_slm", "_transform", "_ml", "_rollup", "_ccr", "_autoscaling", "_migration", "_searchable_snapshots", "_text_structure", "_monitoring":
		switch {
		case get:
			c.read()
		case name == "_transform" && c.apiAt(1) == "_preview":
			c.read()
		default:
			c.set(sqlclass.Admin)
		}
		c.refIdxOnly()
	case "_watcher":
		if get {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "监视器的动作可以向外部地址发请求"
		c.info.Confirm = "修改监视器必须由用户确认"
		c.incomplete = true
	case "_license":
		if get {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "变更许可证"
		c.info.Confirm = "变更许可证必须由用户确认"
		c.incomplete = true
	case "_features":
		if get {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "重置系统功能会删除系统索引"
		c.info.Confirm = "重置系统功能必须由用户确认"
		c.incomplete = true
	case "_security":
		c.securityRules()
	case "_snapshot":
		c.snapshotRules()
	case "_plugins":
		c.pluginRules()
	case "_remote", "_info", "_health_report", "_xpack", "_internal", "_fleet", "_connector", "_application", "_inference", "_synonyms", "_query_rules":
		if get {
			c.read()
		}
		if name != "_remote" && name != "_info" && name != "_health_report" && name != "_xpack" {
			c.incomplete = true
		}
	default:
		if get {
			c.read()
			c.refIdxOnly()
		}
		c.incomplete = true
	}
}

func (c *classifier) clusterRules() {
	m := c.r.Method
	get := m == "GET" || m == "HEAD"
	switch c.apiAt(1) {
	case "health":
		if get {
			c.read()
			if len(c.api) > 2 {
				c.ref(splitExpr(c.api[2])...)
			} else if lv, _ := c.r.Param("level"); lv == "indices" || lv == "shards" {
				c.ref("*")
			}
		}
	case "state":
		if get {
			c.read()
			if len(c.api) > 3 {
				c.ref(splitExpr(c.api[3])...)
			} else {
				c.ref("*")
			}
		}
	case "settings":
		if get {
			c.read()
		} else if m == "PUT" {
			c.set(sqlclass.Admin)
			c.info.Dangerous = "修改集群设置"
			c.info.Confirm = "修改集群设置必须由用户确认"
		}
	case "reroute", "voting_config_exclusions":
		if get {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "调整分片分配或主节点投票"
		c.info.Confirm = "调整集群分片分配必须由用户确认"
	case "allocation":
		if get || m == "POST" {
			c.read()
		}
	default:
		if get {
			c.read()
		} else {
			c.set(sqlclass.Admin)
		}
	}
}

func (c *classifier) securityRules() {
	m := c.r.Method
	if m == "GET" || m == "HEAD" {
		c.read()
		return
	}
	last := c.apiAt(len(c.api) - 1)
	if c.apiAt(1) == "_query" || last == "_has_privileges" || (c.apiAt(1) == "_authenticate") {
		c.read()
		return
	}
	c.set(sqlclass.Admin)
	c.info.Dangerous = "修改账号、角色或 API Key"
	c.info.Confirm = "账号、角色与 API Key 的变更必须由用户确认"
}

func (c *classifier) snapshotRules() {
	m := c.r.Method
	if m == "GET" || m == "HEAD" {
		c.read()
		return
	}
	n := len(c.api)
	last := c.apiAt(n - 1)
	c.incomplete = true // 快照的写操作涉及哪些索引看不出来：有 AI 白名单时一律拒绝
	switch {
	case n <= 2 && (m == "PUT" || m == "POST"):
		c.set(sqlclass.Admin)
		c.info.Forbidden = "注册或修改快照仓库（仓库可以读写服务器上的任意目录，请在服务器上配置）"
	case last == "_verify" || last == "_cleanup" || last == "_analyze":
		c.set(sqlclass.Admin)
		c.info.Dangerous = "快照仓库或快照的写操作"
	case n <= 2 && m == "DELETE":
		c.set(sqlclass.Admin)
		c.info.Dangerous = "快照仓库或快照的写操作"
		c.info.Confirm = "删除快照仓库的注册必须由用户确认"
	case last == "_restore" || last == "_mount":
		c.set(sqlclass.Admin)
		c.info.Dangerous = "从快照还原会覆盖或新建索引"
		c.info.Confirm = "从快照还原必须由用户确认"
		c.incomplete = true
	default:
		c.set(sqlclass.Admin)
		c.info.Confirm = "快照的创建、克隆与删除必须由用户确认"
		c.info.Dangerous = "快照仓库或快照的写操作"
		if m == "DELETE" {
			c.info.Dangerous = "删除快照"
		}
	}
}

func (c *classifier) pluginRules() {
	m := c.r.Method
	get := m == "GET" || m == "HEAD"
	switch c.apiAt(1) {
	case "_security":
		if get || (c.apiAt(2) == "authinfo") {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "修改安全插件的用户、角色或配置"
		c.info.Confirm = "安全插件的变更必须由用户确认"
	case "_sql", "_ppl":
		last := c.apiAt(len(c.api) - 1)
		if get || last == "close" || last == "_explain" || last == "stats" {
			c.read()
			return
		}
		q := sqlText(c.body(0))
		if q == "" || sqlIsRead(q, c.apiAt(1) == "_ppl") {
			c.read()
			c.sqlRefs(c.apiAt(1) == "_ppl")
			return
		}
		c.set(sqlclass.DML)
		c.sqlRefs(c.apiAt(1) == "_ppl")
	case "_ism":
		if get {
			c.read()
		} else {
			c.set(sqlclass.DDL)
		}
	case "_alerting", "_notifications":
		if get {
			c.read()
			return
		}
		c.set(sqlclass.Admin)
		c.info.Dangerous = "告警与通知可以向外部地址发请求"
		c.info.Confirm = "修改告警与通知必须由用户确认"
	default:
		if get {
			c.read()
		}
		c.incomplete = true
	}
}

// ---------------- 请求体里的表引用 ----------------

func (c *classifier) catRefs() {
	switch c.apiAt(1) {
	case "indices", "count", "shards", "segments", "recovery", "aliases":
		if len(c.api) > 2 {
			c.ref(splitExpr(c.api[2])...)
		} else {
			c.ref("*")
		}
	case "", "health", "nodes", "master", "allocation", "thread_pool", "plugins", "pending_tasks", "tasks", "nodeattrs", "repositories", "snapshots",
		"templates", "component_templates", "fielddata", "ml", "transforms", "help":
	default:
		c.incomplete = true
	}
}

func (c *classifier) msearchRefs() {
	for i := 0; i < len(c.r.Bodies); i += 2 {
		var h map[string]any
		if json.Unmarshal(c.r.Bodies[i], &h) != nil {
			c.incomplete = true
			return
		}
		switch v := h["index"].(type) {
		case string:
			c.ref(splitExpr(v)...)
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					c.ref(s)
				}
			}
		case nil:
			if !c.hasIdx {
				c.ref("*")
			}
		}
	}
}

func (c *classifier) mgetRefs() {
	var b struct {
		Docs []struct {
			Index string `json:"_index"`
		} `json:"docs"`
	}
	if raw := c.body(0); raw != nil && json.Unmarshal(raw, &b) == nil {
		for _, d := range b.Docs {
			if d.Index != "" {
				c.ref(d.Index)
			} else if !c.hasIdx {
				c.incomplete = true
			}
		}
	}
	if !c.hasIdx && c.body(0) == nil {
		c.incomplete = true
	}
}

func (c *classifier) bulkRefs() {
	bodies := c.r.Bodies
	for i := 0; i < len(bodies); i++ {
		var action map[string]json.RawMessage
		if json.Unmarshal(bodies[i], &action) != nil || len(action) != 1 {
			c.incomplete = true
			return
		}
		for op, meta := range action {
			var md struct {
				Index string `json:"_index"`
			}
			_ = json.Unmarshal(meta, &md)
			if md.Index != "" {
				c.ref(md.Index)
			} else if !c.hasIdx {
				c.incomplete = true
			}
			if op != "delete" {
				i++ // 跳过文档行
			}
		}
	}
}

func (c *classifier) reindexRefs() {
	var b struct {
		Source struct {
			Index  any             `json:"index"`
			Remote json.RawMessage `json:"remote"`
		} `json:"source"`
		Dest struct {
			Index string `json:"index"`
		} `json:"dest"`
	}
	raw := c.body(0)
	if raw == nil || json.Unmarshal(raw, &b) != nil {
		c.incomplete = true
		return
	}
	if len(b.Source.Remote) > 0 && string(b.Source.Remote) != "null" {
		c.info.Forbidden = "远程 reindex（会让服务器访问任意地址，请只在本集群里重建）"
		return
	}
	switch v := b.Source.Index.(type) {
	case string:
		c.ref(splitExpr(v)...)
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				c.ref(s)
			}
		}
	default:
		c.incomplete = true
	}
	if b.Dest.Index == "" {
		c.incomplete = true
	} else {
		c.ref(b.Dest.Index)
	}
}

func (c *classifier) aliasesRefs() {
	var b struct {
		Actions []map[string]map[string]any `json:"actions"`
	}
	raw := c.body(0)
	if raw == nil || json.Unmarshal(raw, &b) != nil {
		c.incomplete = true
		return
	}
	for _, a := range b.Actions {
		for op, args := range a {
			for _, k := range []string{"index", "alias"} {
				if s, ok := args[k].(string); ok {
					c.ref(splitExpr(s)...)
				}
			}
			for _, k := range []string{"indices", "aliases"} {
				for _, x := range esapi.Arr(args[k]) {
					if s, ok := x.(string); ok {
						c.ref(s)
					}
				}
			}
			if op == "remove_index" {
				c.info.Dangerous = "remove_index 会删除索引"
				c.info.Confirm = "删除索引必须由用户确认"
			}
		}
	}
}

// hasQuery 请求体里有没有实际的查询条件（没有 query 或 match_all 视为全部）。
func hasQuery(raw json.RawMessage) bool {
	if raw == nil {
		return false
	}
	var b struct {
		Query map[string]json.RawMessage `json:"query"`
	}
	if json.Unmarshal(raw, &b) != nil || len(b.Query) == 0 {
		return false
	}
	if _, ok := b.Query["match_all"]; ok && len(b.Query) == 1 {
		return false
	}
	return true
}

// sqlText 取 _sql 请求体里的 query。
func sqlText(raw json.RawMessage) string {
	if raw == nil {
		return ""
	}
	var b struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(raw, &b)
	return strings.TrimSpace(b.Query)
}

var sqlReadRe = regexp.MustCompile(`(?is)^\s*(select|with|show|describe|desc|explain|source)\b`)

func sqlIsRead(q string, ppl bool) bool {
	if ppl {
		return !regexp.MustCompile(`(?i)^\s*(delete|update|insert)\b`).MatchString(q)
	}
	return sqlReadRe.MatchString(q)
}

var (
	sqlFromRe  = regexp.MustCompile(`(?is)\bfrom\s+("(?:[^"]|"")+"|` + "`[^`]+`" + `|[\w.\-*:,]+)`)
	sqlShowRe  = regexp.MustCompile(`(?is)^\s*(show|describe|desc)\b\s*(?:tables|columns)?\s*(?:from|in)?\s*("(?:[^"]|"")+"|[\w.\-*]+)?`)
	esqlFromRe = regexp.MustCompile(`(?is)^\s*from\s+([^|\s,]+(?:\s*,\s*[^|\s,]+)*)`)
)

// sqlRefs 从 SQL（ES 的 _sql、OpenSearch 的 _plugins/_sql）里取 FROM 后的索引名；PPL 取 source=。解析不了时标记不完整。
func (c *classifier) sqlRefs(ppl bool) {
	raw := c.body(0)
	q := sqlText(raw)
	if q == "" {
		if raw != nil && bytes.Contains(raw, []byte(`"cursor"`)) {
			return // 续取游标：引用在第一次查询时已检查
		}
		c.incomplete = true
		return
	}
	if ppl {
		m := regexp.MustCompile(`(?is)\bsource\s*=\s*([\w.\-*,]+)`).FindStringSubmatch(q)
		if m == nil {
			c.incomplete = true
			return
		}
		c.ref(splitExpr(m[1])...)
		return
	}
	if m := sqlShowRe.FindStringSubmatch(q); m != nil {
		if m[2] == "" {
			c.ref("*")
		} else {
			c.ref(unquoteSQL(m[2]))
		}
		return
	}
	ms := sqlFromRe.FindAllStringSubmatch(q, -1)
	if len(ms) == 0 {
		c.incomplete = true
		return
	}
	if len(ms) > 1 || regexp.MustCompile(`(?i)\(\s*select\b`).MatchString(q) {
		c.incomplete = true
	}
	for _, m := range ms {
		for _, n := range strings.Split(unquoteSQL(m[1]), ",") {
			if n = strings.TrimSpace(n); n != "" {
				c.ref(n)
			}
		}
	}
}

func unquoteSQL(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"') {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' {
		return s[1 : len(s)-1]
	}
	return s
}

// esqlRefs 从 ES|QL 的 FROM 取索引列表（ROW、SHOW 没有引用）。
func (c *classifier) esqlRefs() {
	q := sqlText(c.body(0))
	if q == "" {
		if len(c.api) > 1 {
			return // _query/async/<id> 等
		}
		c.incomplete = true
		return
	}
	if regexp.MustCompile(`(?i)^\s*(row|show|meta)\b`).MatchString(q) {
		return
	}
	m := esqlFromRe.FindStringSubmatch(q)
	if m == nil {
		c.incomplete = true
		return
	}
	for _, n := range strings.Split(m[1], ",") {
		if n = strings.TrimSpace(n); n != "" {
			c.ref(n)
		}
	}
	if regexp.MustCompile(`(?i)\|\s*(enrich|lookup)\b`).MatchString(q) {
		c.incomplete = true
	}
}
