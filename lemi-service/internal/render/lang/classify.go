package lang

import (
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// Class 是一条语句的分类（lang.classify，docs/desktop.md §8.8）：界面在 workspace_run_sql 执行前、
// 生产库危险语句确认时用。真正的只读保证仍在服务端（数据库会话层与服务端分类器），这里是界面提示用的第一道判断。
type Class struct {
	Start       int                 `json:"start"` // UTF-16
	End         int                 `json:"end"`
	ReadOnly    bool                `json:"read_only"`           // 只读会话里允许执行
	Kind        string              `json:"kind"`                // read / dml / ddl / admin / tx / session / call / other
	Keyword     string              `json:"keyword"`             // 主关键字（SQL 大写；Mongo 方法名；Redis 命令名；ES「方法 端点」）
	Dangerous   bool                `json:"dangerous"`           // 需要二次确认（DROP、TRUNCATE、无 WHERE 的 UPDATE/DELETE、FLUSHALL、删除索引…）
	Forbidden   bool                `json:"forbidden,omitempty"` // docs/drivers.md §6 里一律禁止的（服务端也会拒绝）
	Reason      string              `json:"reason,omitempty"`    // 危险或禁止的原因（中文）
	ReturnsRows bool                `json:"returns_rows"`        // 会返回结果集
	Tables      []sqlclass.TableRef `json:"tables,omitempty"`    // 引用的表 / 集合 / 键 / 索引（尽力解析）
	Complete    bool                `json:"tables_complete"`     // Tables 是否解析完整
}

// Classify 切分并逐条分类。未知语言返回空。
func Classify(language, text string) []Class {
	l := normLang(language)
	sp, ok := spansOf(l, text)
	out := make([]Class, 0, len(sp))
	if !ok {
		return out
	}
	cv := newU16(text)
	for _, s := range sp {
		src := text[s.s:s.e]
		var c Class
		switch l {
		case LangMySQL:
			c = sqlClass(sqlclass.Classify(src, "mysql"))
		case LangSQLite:
			c = sqlClass(sqlclass.Classify(src, "sqlite"))
		case LangPostgres:
			c = pgClassify(src)
		case LangMongo:
			c = mongoClassify(src)
		case LangRedis:
			c = redisClassify(src)
		case LangES:
			c = esClassify(src)
		default:
			c = Class{Kind: string(sqlclass.Read), ReadOnly: true, Complete: true}
		}
		c.Start, c.End = cv.at(s.s), cv.at(s.e)
		out = append(out, c)
	}
	return out
}

func sqlClass(i sqlclass.Info) Class {
	return Class{ReadOnly: i.ReadOnlyOK(), Kind: string(i.Kind), Keyword: i.Keyword, Dangerous: i.Dangerous != "", Reason: i.Dangerous,
		ReturnsRows: i.ReturnsRows, Tables: i.Tables, Complete: i.TablesComplete}
}

func (c *Class) setKind(k sqlclass.Kind) {
	c.Kind = string(k)
	c.ReadOnly = sqlclass.Info{Kind: k, Keyword: c.Keyword}.ReadOnlyOK()
}

func (c *Class) danger(reason string) {
	c.Dangerous = true
	if c.Reason == "" {
		c.Reason = reason
	}
}

func (c *Class) forbid(reason string) {
	c.Forbidden = true
	c.Dangerous = true
	c.Reason = reason
	c.Kind = string(sqlclass.Admin)
	c.ReadOnly = false
}

// ---------- PostgreSQL ----------

// pgClassify：美元引号与 E” 字符串先换成普通空字符串（sqlclass 只认标准写法），按 SQLite（标准 SQL）规则分类，
// 再按 docs/drivers.md §6 的 PostgreSQL 规则修正。
func pgClassify(src string) Class {
	toks := lexSQL(src, dPostgres)
	var b strings.Builder
	var words []string // 大写的单词（不含字符串、注释、引号标识符）
	for _, t := range toks {
		s := src[t.s:t.e]
		switch t.k {
		case kString:
			b.WriteString("''")
		case kLineComment, kBlockComment:
			b.WriteByte(' ')
		case kWord:
			words = append(words, strings.ToUpper(s))
			b.WriteString(s)
		case kOp:
			if s == "::" {
				b.WriteString("::")
			} else {
				b.WriteString(s)
			}
		default:
			b.WriteString(s)
		}
	}
	c := sqlClass(sqlclass.Classify(b.String(), "sqlite"))
	has := func(w string) bool {
		for _, x := range words {
			if x == w {
				return true
			}
		}
		return false
	}
	hasSeq := func(a, bb string) bool {
		for i := 0; i+1 < len(words); i++ {
			if words[i] == a && words[i+1] == bb {
				return true
			}
		}
		return false
	}
	switch c.Keyword {
	case "WITH":
		// 写 CTE：WITH x AS (DELETE … RETURNING *) SELECT …
		for i, w := range words {
			if (w == "INSERT" || w == "UPDATE" || w == "DELETE" || w == "MERGE") && !(i > 0 && (words[i-1] == "FOR" || words[i-1] == "KEY" || words[i-1] == "ON")) {
				c.setKind(sqlclass.DML)
				c.ReturnsRows = has("SELECT") || has("RETURNING")
				break
			}
		}
	case "ANALYZE", "VACUUM", "REINDEX", "CLUSTER", "CHECKPOINT", "LISTEN", "NOTIFY", "UNLISTEN", "DISCARD", "LOAD", "REFRESH", "SECURITY":
		c.setKind(sqlclass.Admin)
		c.ReturnsRows = false
		if c.Keyword == "DISCARD" || c.Keyword == "LISTEN" || c.Keyword == "UNLISTEN" {
			c.setKind(sqlclass.Session)
		}
	case "GRANT", "REVOKE", "COMMENT":
		c.setKind(sqlclass.DDL)
	case "COPY":
		c.ReturnsRows = false
		switch {
		case has("PROGRAM"):
			c.forbid("COPY … PROGRAM 会在服务器上执行命令")
		case has("FROM"):
			c.setKind(sqlclass.DML)
			if !has("STDIN") {
				c.danger("从服务器文件导入")
			}
		case hasSeq("TO", "STDOUT"):
			c.setKind(sqlclass.Read)
			c.ReturnsRows = true
		default:
			c.setKind(sqlclass.Admin)
			c.danger("写服务器文件")
		}
	case "SHOW":
		c.setKind(sqlclass.Read)
	case "SET", "RESET":
		c.setKind(sqlclass.Session)
		if hasSeq("SESSION", "CHARACTERISTICS") && has("WRITE") {
			c.setKind(sqlclass.Admin)
		}
	case "EXPLAIN":
		// EXPLAIN ANALYZE 会真正执行：按被分析的语句判断
		if has("ANALYZE") {
			for _, w := range words {
				if w == "INSERT" || w == "UPDATE" || w == "DELETE" || w == "MERGE" {
					c.setKind(sqlclass.DML)
					break
				}
			}
		}
	case "DO":
		c.setKind(sqlclass.Call)
	case "ALTER":
		if hasSeq("ALTER", "SYSTEM") {
			c.forbid("ALTER SYSTEM 会改服务器配置文件")
		}
	case "CREATE":
		if hasSeq("CREATE", "EXTENSION") || hasSeq("NOT", "EXISTS") && has("EXTENSION") && len(words) > 1 && words[1] == "EXTENSION" {
			c.forbid("CREATE EXTENSION 可能加载服务器端代码")
		}
		if hasSeq("CREATE", "ROLE") || hasSeq("CREATE", "USER") {
			c.setKind(sqlclass.Admin)
		}
	case "DROP":
		if len(words) > 1 && (words[1] == "ROLE" || words[1] == "USER" || words[1] == "OWNED") {
			c.setKind(sqlclass.Admin)
		}
	}
	for _, f := range []string{"LO_IMPORT", "LO_EXPORT", "PG_READ_FILE", "PG_READ_BINARY_FILE", "PG_LS_DIR", "PG_STAT_FILE", "DBLINK", "DBLINK_EXEC"} {
		if has(f) {
			c.forbid(strings.ToLower(f) + " 会读写服务器文件或连接别的数据库")
		}
	}
	for _, f := range []string{"PG_TERMINATE_BACKEND", "PG_CANCEL_BACKEND", "PG_RELOAD_CONF", "PG_ROTATE_LOGFILE"} {
		if has(f) && !c.Forbidden {
			c.setKind(sqlclass.Admin)
			if f == "PG_TERMINATE_BACKEND" {
				c.danger("结束其他会话")
			}
		}
	}
	return c
}

// ---------- MongoDB ----------

var (
	mongoReadMethods = set("find", "findOne", "aggregate", "countDocuments", "estimatedDocumentCount", "count", "distinct", "getIndexes",
		"getIndexKeys", "getIndexSpecs", "indexes", "stats", "dataSize", "storageSize", "totalIndexSize", "totalSize", "explain", "watch",
		"latencyStats", "getShardDistribution", "getShardVersion", "isCapped", "getName", "getFullName", "getDB", "exists", "getSearchIndexes")
	mongoWriteMethods = set("insert", "insertOne", "insertMany", "update", "updateOne", "updateMany", "replaceOne", "deleteOne", "deleteMany",
		"remove", "findOneAndUpdate", "findOneAndReplace", "findOneAndDelete", "findAndModify", "bulkWrite", "save", "initializeOrderedBulkOp",
		"initializeUnorderedBulkOp")
	mongoDDLMethods = set("createIndex", "createIndexes", "ensureIndex", "dropIndex", "dropIndexes", "drop", "renameCollection",
		"hideIndex", "unhideIndex", "createSearchIndex", "createSearchIndexes", "dropSearchIndex", "updateSearchIndex", "reIndex")
	mongoDBRead = set("getCollectionNames", "getCollectionInfos", "stats", "version", "serverStatus", "hostInfo", "getName", "listCommands",
		"getUsers", "getRoles", "getUser", "getRole", "isMaster", "hello", "serverBuildInfo", "serverCmdLineOpts", "getProfilingStatus",
		"getLogComponents", "printCollectionStats", "getReplicationInfo", "printReplicationInfo", "getSiblingDB", "getMongo", "commandHelp",
		"currentOp", "getCollection", "aggregate", "watch")
	mongoDBDDL   = set("createCollection", "createView")
	mongoDBAdmin = set("createUser", "dropUser", "updateUser", "changeUserPassword", "grantRolesToUser", "revokeRolesFromUser", "createRole",
		"dropRole", "updateRole", "grantPrivilegesToRole", "revokePrivilegesFromRole", "grantRolesToRole", "revokeRolesFromRole",
		"dropAllUsers", "dropAllRoles", "killOp", "fsyncLock", "fsyncUnlock", "setProfilingLevel", "setLogLevel", "rotateCertificates",
		"shutdownServer", "repairDatabase", "cloneDatabase", "copyDatabase")
	// db.runCommand / adminCommand 里的只读命令（docs/drivers.md §6）
	mongoReadCommands = set("ping", "buildinfo", "buildInfo", "serverStatus", "listCollections", "listDatabases", "dbStats", "collStats",
		"explain", "hello", "isMaster", "ismaster", "listIndexes", "count", "distinct", "find", "aggregate", "connectionStatus", "hostInfo",
		"getLog", "getParameter", "top", "getCmdLineOpts", "replSetGetStatus", "connPoolStats", "dataSize", "listCommands", "whatsmyuri",
		"getMore", "killCursors", "usersInfo", "rolesInfo", "currentOp", "lockInfo", "validate", "features", "serverCmdLineOpts")
)

func set(ws ...string) map[string]bool {
	m := make(map[string]bool, len(ws))
	for _, w := range ws {
		m[w] = true
	}
	return m
}

// mongoClassify 识别 show / use / db.方法() / db.集合.方法()… 的形式。
func mongoClassify(src string) Class {
	all := lexJS(src)
	var toks []jtok
	for _, t := range all {
		if t.sig() {
			toks = append(toks, t)
		}
	}
	text := func(i int) string {
		if i < 0 || i >= len(toks) {
			return ""
		}
		return src[toks[i].s:toks[i].e]
	}
	c := Class{Kind: string(sqlclass.Other), Complete: true}
	if len(toks) == 0 {
		return c
	}
	// 整条里出现 $where / mapReduce / eval：服务器端 JavaScript
	for i := range toks {
		s := text(i)
		if toks[i].k == jString && len(s) >= 2 {
			s = s[1 : len(s)-1]
		}
		switch s {
		case "$where", "$function", "$accumulator":
			c.danger("服务器端 JavaScript（" + s + "）")
		case "mapReduce":
			c.danger("mapReduce 会在服务器上运行 JavaScript")
		}
	}
	first := text(0)
	switch first {
	case "show":
		c.Keyword = "show " + text(1)
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
		return c
	case "use":
		c.Keyword = "use"
		c.setKind(sqlclass.Session)
		return c
	case "db":
	default:
		c.Keyword = first
		return c
	}
	// db . 名字 …
	if text(1) != "." && text(1) != "[" {
		c.Keyword = "db"
		c.setKind(sqlclass.Read)
		return c
	}
	i := 2
	coll := ""
	switch {
	case text(1) == "[" && toks[2].k == jString:
		coll = strings.Trim(text(2), `'"`)
		i = 4 // db [ "x" ] .
		if text(3) != "]" {
			return c
		}
	case text(2) == "getCollection" && text(3) == "(" && i+2 < len(toks) && toks[4].k == jString:
		coll = strings.Trim(text(4), `'"`)
		i = 6 // db . getCollection ( "x" ) .
	default:
		name := text(2)
		if text(3) == "(" {
			// db.方法(…)
			return mongoDBMethod(c, name, src, toks, 3)
		}
		coll = name
		i = 3
	}
	if text(i) != "." {
		c.Keyword = "db." + coll
		c.setKind(sqlclass.Read)
		return c
	}
	method := text(i + 1)
	c.Keyword = method
	c.Tables = []sqlclass.TableRef{{Table: coll}}
	switch {
	case mongoReadMethods[method]:
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
		if method == "aggregate" && (containsTok(src, toks, i+2, "$out") || containsTok(src, toks, i+2, "$merge")) {
			c.setKind(sqlclass.DML)
		}
	case mongoWriteMethods[method]:
		c.setKind(sqlclass.DML)
		if strings.HasPrefix(method, "findOneAnd") || method == "findAndModify" {
			c.ReturnsRows = true
		}
		if (method == "deleteMany" || method == "remove" || method == "updateMany") && emptyFirstArg(src, toks, i+2) {
			c.danger("条件为空，会影响整个集合")
		}
	case mongoDDLMethods[method]:
		c.setKind(sqlclass.DDL)
		if method == "drop" {
			c.danger("删除集合")
		}
	case method == "mapReduce":
		c.setKind(sqlclass.DML)
	case method == "validate" || method == "compact":
		c.setKind(sqlclass.Admin)
	default:
		c.setKind(sqlclass.Other)
	}
	if c.Dangerous && c.Reason == "" {
		c.Reason = "危险操作"
	}
	return c
}

func mongoDBMethod(c Class, name, src string, toks []jtok, open int) Class {
	c.Keyword = name
	switch {
	case name == "runCommand" || name == "adminCommand" || name == "command":
		cmd := ""
		// 参数是 {命令名: …} 或 "命令名"
		if open+1 < len(toks) {
			t := toks[open+1]
			s := src[t.s:t.e]
			if t.k == jString {
				cmd = strings.Trim(s, `'"`)
			} else if s == "{" && open+2 < len(toks) {
				k := toks[open+2]
				cmd = strings.Trim(src[k.s:k.e], `'"`)
			}
		}
		c.Keyword = name + ":" + cmd
		switch {
		case mongoReadCommands[cmd]:
			c.setKind(sqlclass.Read)
			c.ReturnsRows = true
			if cmd == "aggregate" && (containsTok(src, toks, open, "$out") || containsTok(src, toks, open, "$merge")) {
				c.setKind(sqlclass.DML)
			}
		case cmd == "dropDatabase":
			c.setKind(sqlclass.DDL)
			c.danger("删除整个数据库")
		case cmd == "shutdown":
			c.setKind(sqlclass.Admin)
			c.danger("关闭数据库服务器")
		case cmd == "eval" || cmd == "$eval":
			c.forbid("eval 会在服务器上运行 JavaScript")
		case cmd == "insert" || cmd == "update" || cmd == "delete" || cmd == "findAndModify":
			c.setKind(sqlclass.DML)
		case cmd == "create" || cmd == "drop" || cmd == "createIndexes" || cmd == "dropIndexes" || cmd == "renameCollection" || cmd == "collMod":
			c.setKind(sqlclass.DDL)
			if cmd == "drop" {
				c.danger("删除集合")
			}
		default:
			c.setKind(sqlclass.Admin)
		}
	case name == "dropDatabase":
		c.setKind(sqlclass.DDL)
		c.danger("删除整个数据库")
	case name == "eval":
		c.forbid("eval 会在服务器上运行 JavaScript")
	case mongoDBRead[name]:
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
		if name == "aggregate" && (containsTok(src, toks, open, "$out") || containsTok(src, toks, open, "$merge")) {
			c.setKind(sqlclass.DML)
		}
	case mongoDBDDL[name]:
		c.setKind(sqlclass.DDL)
	case mongoDBAdmin[name]:
		c.setKind(sqlclass.Admin)
		if name == "shutdownServer" || name == "dropAllUsers" || name == "dropAllRoles" {
			c.danger("危险的管理操作")
		}
	default:
		c.setKind(sqlclass.Other)
	}
	return c
}

func containsTok(src string, toks []jtok, from int, want string) bool {
	for i := max(from, 0); i < len(toks); i++ {
		s := src[toks[i].s:toks[i].e]
		if toks[i].k == jString && len(s) >= 2 {
			s = s[1 : len(s)-1]
		}
		if s == want {
			return true
		}
	}
	return false
}

// emptyFirstArg 判断 方法( {} …) 或 方法() 的第一个参数为空。
func emptyFirstArg(src string, toks []jtok, open int) bool {
	if open >= len(toks) || src[toks[open].s:toks[open].e] != "(" {
		return false
	}
	if open+1 < len(toks) && src[toks[open+1].s:toks[open+1].e] == ")" {
		return true
	}
	return open+2 < len(toks) && src[toks[open+1].s:toks[open+1].e] == "{" && src[toks[open+2].s:toks[open+2].e] == "}"
}

// ---------- Redis ----------

var (
	redisReadCmds = set("GET", "MGET", "GETRANGE", "SUBSTR", "STRLEN", "EXISTS", "TTL", "PTTL", "EXPIRETIME", "PEXPIRETIME", "TYPE", "KEYS",
		"SCAN", "RANDOMKEY", "DUMP", "SORT_RO", "LCS", "HGET", "HMGET", "HGETALL", "HKEYS", "HVALS", "HLEN", "HEXISTS", "HSTRLEN", "HSCAN",
		"HRANDFIELD", "HTTL", "HPTTL", "LRANGE", "LINDEX", "LLEN", "LPOS", "SMEMBERS", "SISMEMBER", "SMISMEMBER", "SCARD", "SRANDMEMBER",
		"SSCAN", "SINTER", "SUNION", "SDIFF", "SINTERCARD", "ZRANGE", "ZRANGEBYSCORE", "ZREVRANGE", "ZREVRANGEBYSCORE", "ZRANGEBYLEX",
		"ZREVRANGEBYLEX", "ZSCORE", "ZMSCORE", "ZRANK", "ZREVRANK", "ZCARD", "ZCOUNT", "ZLEXCOUNT", "ZSCAN", "ZRANDMEMBER", "ZINTER",
		"ZUNION", "ZDIFF", "ZINTERCARD", "XRANGE", "XREVRANGE", "XLEN", "XPENDING", "GEOPOS", "GEODIST", "GEOHASH", "GEORADIUS_RO",
		"GEORADIUSBYMEMBER_RO", "GEOSEARCH", "PFCOUNT", "BITCOUNT", "BITPOS", "GETBIT", "BITFIELD_RO", "JSON.GET", "JSON.MGET", "JSON.TYPE",
		"JSON.STRLEN", "JSON.OBJKEYS", "JSON.OBJLEN", "JSON.ARRLEN", "JSON.ARRINDEX", "JSON.RESP", "JSON.DEBUG", "INFO", "DBSIZE", "PING",
		"ECHO", "TIME", "LASTSAVE", "ROLE", "LOLWUT", "OBJECT ENCODING", "OBJECT FREQ", "OBJECT IDLETIME", "OBJECT REFCOUNT", "OBJECT HELP",
		"MEMORY USAGE", "MEMORY STATS", "MEMORY DOCTOR", "MEMORY MALLOC-STATS", "XINFO STREAM", "XINFO GROUPS", "XINFO CONSUMERS",
		"CLIENT LIST", "CLIENT INFO", "CLIENT GETNAME", "CLIENT ID", "CONFIG GET", "SLOWLOG GET", "SLOWLOG LEN", "LATENCY LATEST",
		"LATENCY HISTORY", "LATENCY DOCTOR", "LATENCY GRAPH", "COMMAND COUNT", "COMMAND INFO", "COMMAND DOCS", "COMMAND LIST",
		"COMMAND GETKEYS", "ACL WHOAMI", "ACL CAT", "ACL USERS", "ACL LIST", "ACL GETUSER", "ACL LOG", "CLUSTER INFO", "CLUSTER NODES",
		"CLUSTER SLOTS", "CLUSTER SHARDS", "CLUSTER KEYSLOT", "CLUSTER COUNTKEYSINSLOT", "CLUSTER MYID", "PUBSUB CHANNELS",
		"PUBSUB NUMSUB", "PUBSUB NUMPAT", "PUBSUB SHARDCHANNELS", "SCRIPT EXISTS", "FUNCTION LIST", "FUNCTION STATS", "MODULE LIST",
		"XREAD", "GEOSEARCH")
	redisSessionCmds = set("SELECT", "AUTH", "HELLO", "CLIENT SETNAME", "CLIENT SETINFO", "CLIENT TRACKING", "CLIENT REPLY", "READONLY",
		"READWRITE", "RESET", "QUIT")
	redisTxCmds = set("MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH")
	// 危险：需要确认；forbidden：控制台一律不放行（docs/drivers.md §6「标危险或禁止（见驱动文档）」，这里只把最危险的几类标成禁止）
	redisDanger = map[string]string{
		"FLUSHALL": "清空所有逻辑库", "FLUSHDB": "清空当前逻辑库", "KEYS": "大库上会阻塞服务器", "SWAPDB": "交换两个逻辑库",
		"CONFIG SET": "修改服务器配置", "CONFIG REWRITE": "改写服务器配置文件", "CONFIG RESETSTAT": "重置统计信息",
		"CLIENT KILL": "断开其他客户端", "CLIENT PAUSE": "暂停所有客户端", "MIGRATE": "把键迁移到别的服务器", "SCRIPT FLUSH": "清空脚本缓存",
		"SCRIPT KILL": "终止正在运行的脚本", "FUNCTION FLUSH": "删除全部函数", "FUNCTION DELETE": "删除函数", "FUNCTION LOAD": "加载服务器端代码",
		"EVAL": "在服务器上运行 Lua 脚本", "EVALSHA": "在服务器上运行 Lua 脚本", "EVAL_RO": "在服务器上运行 Lua 脚本",
		"EVALSHA_RO": "在服务器上运行 Lua 脚本", "FCALL": "调用服务器端函数", "FCALL_RO": "调用服务器端函数", "SCRIPT LOAD": "加载 Lua 脚本",
		"SAVE": "同步落盘会阻塞服务器", "BGSAVE": "后台落盘", "BGREWRITEAOF": "重写 AOF", "ACL SETUSER": "修改访问控制",
		"ACL DELUSER": "删除用户", "ACL LOAD": "重新加载访问控制", "ACL SAVE": "改写访问控制文件", "CLUSTER RESET": "重置集群节点",
		"CLUSTER FAILOVER": "集群故障切换", "CLUSTER FORGET": "移除集群节点", "CLUSTER MEET": "加入集群节点", "FAILOVER": "主从切换",
	}
	redisForbidden = map[string]string{
		"DEBUG": "调试命令可能让服务器崩溃", "SHUTDOWN": "关闭服务器", "MODULE LOAD": "加载服务器端模块", "MODULE LOADEX": "加载服务器端模块",
		"MODULE UNLOAD": "卸载服务器端模块", "MONITOR": "持续阻塞的监听命令", "SUBSCRIBE": "持续阻塞的订阅命令", "PSUBSCRIBE": "持续阻塞的订阅命令",
		"SSUBSCRIBE": "持续阻塞的订阅命令", "REPLICAOF": "改变主从关系", "SLAVEOF": "改变主从关系", "SYNC": "复制协议命令", "PSYNC": "复制协议命令",
	}
)

// redisKeyArgs 返回语句里是键的参数下标（st.args 的下标）。
func redisKeyArgs(c *redisCmd, nargs int) []int {
	var out []int
	n := nargs - 1 // 命令名之后的参数个数
	for i := 1; i <= n; i++ {
		if c.isKeyArg(i, n) {
			out = append(out, i)
		}
	}
	return out
}

func redisClassify(src string) Class {
	c := Class{Kind: string(sqlclass.Other), Complete: true}
	p := parseRedis(src)
	if len(p.stmts) == 0 || len(p.stmts[0].args) == 0 {
		return c
	}
	st := p.stmts[0]
	word := func(i int) string {
		if i >= len(st.args) {
			return ""
		}
		a := st.args[i]
		s := src[a.s:a.e]
		if a.quote != 0 && len(s) >= 2 {
			s = s[1 : len(s)-1]
		}
		return strings.ToUpper(s)
	}
	cmd := word(0)
	name := cmd
	if redisContainers[cmd] && len(st.args) > 1 {
		name = cmd + " " + word(1)
	}
	c.Keyword = name
	switch {
	case redisForbidden[name] != "" || redisForbidden[cmd] != "":
		r := redisForbidden[name]
		if r == "" {
			r = redisForbidden[cmd]
		}
		c.forbid(r)
		return c
	case redisTxCmds[name]:
		c.setKind(sqlclass.Tx)
	case redisSessionCmds[name]:
		c.setKind(sqlclass.Session)
		c.ReadOnly = true
	case redisReadCmds[name]:
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
		if name == "XREAD" {
			for i := 1; i < len(st.args); i++ {
				if word(i) == "BLOCK" {
					c.danger("阻塞读取")
				}
			}
		}
	case redisContainers[cmd]:
		c.setKind(sqlclass.Admin)
	default:
		c.setKind(sqlclass.DML)
	}
	if r := redisDanger[name]; r != "" {
		c.danger(r)
		if strings.HasPrefix(name, "FLUSH") || name == "SWAPDB" || strings.HasPrefix(name, "CONFIG") || strings.HasPrefix(name, "ACL") ||
			strings.HasPrefix(name, "CLUSTER") || name == "FAILOVER" || strings.HasPrefix(name, "SCRIPT") || strings.HasPrefix(name, "FUNCTION") ||
			strings.HasPrefix(name, "BG") || name == "SAVE" || strings.HasPrefix(name, "CLIENT") {
			c.setKind(sqlclass.Admin)
		}
		if strings.HasPrefix(name, "EVAL") || strings.HasPrefix(name, "FCALL") {
			c.setKind(sqlclass.Call)
		}
	}
	// 键参数（按命令表的键位置）
	if rc, _ := redisCommandOf(src, st); rc != nil {
		for _, i := range redisKeyArgs(rc, len(st.args)) {
			a := st.args[i]
			k := src[a.s:a.e]
			if a.quote != 0 && len(k) >= 2 {
				k = k[1 : len(k)-1]
			}
			c.Tables = append(c.Tables, sqlclass.TableRef{Table: k})
		}
	}
	return c
}

// ---------- Elasticsearch ----------

var esReadEndpoints = set("_search", "_msearch", "_count", "_mget", "_field_caps", "_sql", "_validate", "_explain", "_termvectors",
	"_mtermvectors", "_rank_eval", "_render", "_pit", "_async_search", "_eql", "_knn_search", "_terms_enum", "_mapping", "_settings",
	"_alias", "_aliases", "_stats", "_segments", "_recovery", "_shard_stores", "_resolve", "_analyze", "_search_shards", "_query")

func esClassify(src string) Class {
	c := Class{Kind: string(sqlclass.Other), Complete: true}
	d := parseES(src)
	if len(d.reqs) == 0 {
		return c
	}
	r := d.reqs[0]
	if r.orphan || r.method == "" {
		c.Keyword = strings.TrimSpace(src)
		return c
	}
	method := strings.ToUpper(r.method)
	p := r.pathString
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p = strings.Trim(strings.TrimSpace(p), "/")
	segs := strings.Split(p, "/")
	if p == "" {
		segs = nil
	}
	// 第一个下划线开头的段是端点；之前的是索引表达式
	endpoint := ""
	index := ""
	for i, s := range segs {
		if strings.HasPrefix(s, "_") {
			endpoint = s
			if i > 0 {
				index = segs[0]
			}
			break
		}
		if i == 0 {
			index = s
		}
	}
	rest := ""
	if endpoint != "" {
		for i, s := range segs {
			if s == endpoint && i+1 < len(segs) {
				rest = segs[i+1]
				break
			}
		}
	}
	key := method
	if endpoint != "" {
		key += " " + endpoint
		if rest != "" && (endpoint == "_cluster" || endpoint == "_cat" || endpoint == "_nodes" || endpoint == "_security" || endpoint == "_snapshot" ||
			endpoint == "_ingest" || endpoint == "_ilm" || endpoint == "_tasks" || endpoint == "_search" || endpoint == "_sql") {
			key += "/" + rest
		}
	} else if index != "" {
		key += " " + "<index>"
	}
	c.Keyword = key
	if index != "" {
		c.Tables = []sqlclass.TableRef{{Table: index}}
	}
	body := ""
	if r.be > r.bs && r.bs >= 0 {
		body = src[r.bs:r.be]
	}
	wildcard := index == "*" || index == "_all" || strings.Contains(index, "*")
	switch {
	case method == "GET" || method == "HEAD":
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
	case esReadEndpoints[endpoint] && method == "POST" && endpoint != "_aliases" && endpoint != "_mapping" && endpoint != "_settings" && endpoint != "_alias":
		c.setKind(sqlclass.Read)
		c.ReturnsRows = true
	case method == "DELETE" && (endpoint == "_pit" || endpoint == "_search" && rest == "scroll" || endpoint == "_async_search"):
		c.setKind(sqlclass.Read)
	case endpoint == "_doc" || endpoint == "_create" || endpoint == "_update" || endpoint == "_bulk" || endpoint == "_update_by_query" ||
		endpoint == "_delete_by_query" || endpoint == "_reindex":
		c.setKind(sqlclass.DML)
		if endpoint == "_delete_by_query" && (wildcard || strings.Contains(body, "match_all")) {
			c.danger("删除全部匹配文档")
		}
		if endpoint == "_reindex" && strings.Contains(body, `"remote"`) {
			c.danger("从远程集群重建索引")
		}
	case endpoint == "_cluster" || endpoint == "_snapshot" || endpoint == "_security" || endpoint == "_shutdown" || endpoint == "_nodes" ||
		endpoint == "_ilm" || endpoint == "_slm" || endpoint == "_license" || endpoint == "_tasks" || endpoint == "_ml" || endpoint == "_watcher":
		c.setKind(sqlclass.Admin)
		if endpoint == "_shutdown" || endpoint == "_cluster" && rest == "settings" || endpoint == "_security" || endpoint == "_snapshot" && method == "DELETE" {
			c.danger("修改集群级设置或安全配置")
		}
	case method == "DELETE" && endpoint == "":
		c.setKind(sqlclass.DDL)
		c.danger("删除索引")
		if wildcard {
			c.Reason = "删除匹配的全部索引"
		}
	default:
		// PUT 索引、映射、设置、别名、模板、_close/_open/_refresh 等
		c.setKind(sqlclass.DDL)
		if endpoint == "_close" || endpoint == "_shrink" || endpoint == "_split" || endpoint == "_rollover" || endpoint == "_forcemerge" {
			c.setKind(sqlclass.Admin)
			if endpoint == "_close" {
				c.danger("关闭索引后不能读写")
			}
		}
		if endpoint == "_refresh" || endpoint == "_flush" || endpoint == "_cache" {
			c.setKind(sqlclass.Admin)
		}
	}
	return c
}
