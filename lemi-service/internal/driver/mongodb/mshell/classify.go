package mshell

import (
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// 分类（docs/drivers/mongodb.md §6）：只读、写数据、改结构、管理、事务；危险、一律禁止、必须确认；引用的集合。

// mInfo 是一个方法的分类。
type mInfo struct {
	kind      sqlclass.Kind
	danger    string
	confirm   string
	forbidden string
	// meta 会暴露别的对象（列出库或集合、当前操作、日志、账号），有白名单时要拒绝
	meta bool
}

var (
	readM  = mInfo{kind: sqlclass.Read}
	metaM  = mInfo{kind: sqlclass.Read, meta: true}
	dmlM   = mInfo{kind: sqlclass.DML}
	ddlM   = mInfo{kind: sqlclass.DDL}
	adminM = mInfo{kind: sqlclass.Admin, meta: true}
)

const jsForbidden = "执行服务器端 JavaScript"

// collMethods 集合方法。
var collMethods = map[string]mInfo{
	"find": readM, "findOne": readM, "aggregate": readM, "countDocuments": readM, "estimatedDocumentCount": readM, "count": readM,
	"distinct": readM, "getIndexes": readM, "getIndexSpecs": readM, "getIndices": readM, "getIndexKeys": readM, "stats": readM,
	"dataSize": readM, "storageSize": readM, "totalIndexSize": readM, "totalSize": readM, "isCapped": readM, "latencyStats": readM,
	"explain": readM, "getName": readM, "getFullName": readM,
	"insertOne": dmlM, "insertMany": dmlM, "insert": dmlM, "updateOne": dmlM, "updateMany": dmlM, "update": dmlM, "replaceOne": dmlM,
	"deleteOne": dmlM, "deleteMany": dmlM, "remove": dmlM, "findOneAndUpdate": dmlM, "findOneAndReplace": dmlM, "findOneAndDelete": dmlM,
	"findAndModify": dmlM, "bulkWrite": dmlM,
	"createIndex": ddlM, "createIndexes": ddlM, "ensureIndex": ddlM, "hideIndex": ddlM, "unhideIndex": ddlM,
	"dropIndex": {kind: sqlclass.DDL, danger: "删除索引"}, "dropIndexes": {kind: sqlclass.DDL, danger: "删除索引"},
	"drop": {kind: sqlclass.DDL, danger: "删除集合"}, "renameCollection": ddlM,
	"validate": {kind: sqlclass.Admin}, "reIndex": {kind: sqlclass.Admin, danger: "重建全部索引，期间会阻塞读写"},
	"mapReduce": {kind: sqlclass.Other, forbidden: jsForbidden}, "group": {kind: sqlclass.Other, forbidden: jsForbidden},
}

// dbMethods 库方法。
var dbMethods = map[string]mInfo{
	"getCollectionNames": metaM, "getCollectionInfos": metaM, "stats": metaM, "getName": readM, "version": readM,
	"serverStatus": readM, "hostInfo": readM, "serverBuildInfo": readM, "serverCmdLineOpts": metaM, "hello": readM, "isMaster": readM,
	"currentOp": metaM, "getProfilingStatus": readM, "getLogComponents": readM, "aggregate": metaM,
	"getUsers": metaM, "getUser": metaM, "getRoles": metaM, "getRole": metaM,
	"createCollection": ddlM, "createView": ddlM,
	"dropDatabase": {kind: sqlclass.DDL, danger: "删除整个数据库", confirm: "删除整个数据库必须由用户确认", meta: true},
	"createUser":   adminM, "updateUser": adminM, "changeUserPassword": adminM, "grantRolesToUser": adminM, "revokeRolesFromUser": adminM,
	"dropUser":     {kind: sqlclass.Admin, danger: "删除用户", meta: true},
	"dropAllUsers": {kind: sqlclass.Admin, danger: "删除库里的全部用户", confirm: "删除全部用户必须由用户确认", meta: true},
	"createRole":   adminM, "updateRole": adminM, "grantPrivilegesToRole": adminM, "revokePrivilegesFromRole": adminM,
	"grantRolesToRole": adminM, "revokeRolesFromRole": adminM,
	"dropRole":          {kind: sqlclass.Admin, danger: "删除角色", meta: true},
	"dropAllRoles":      {kind: sqlclass.Admin, danger: "删除库里的全部角色", confirm: "删除全部角色必须由用户确认", meta: true},
	"killOp":            {kind: sqlclass.Admin, danger: "终止服务器上的操作", meta: true},
	"setProfilingLevel": adminM,
	"fsyncLock":         {kind: sqlclass.Admin, danger: "锁住整个实例的写入", confirm: "锁住实例写入必须由用户确认", meta: true},
	"fsyncUnlock":       adminM,
	"runCommand":        {}, "adminCommand": {}, // 按命令分类
	"eval": {kind: sqlclass.Other, forbidden: jsForbidden}, "loadServerScripts": {kind: sqlclass.Other, forbidden: jsForbidden},
	"shutdownServer": {kind: sqlclass.Admin, forbidden: "关闭服务器"}, "copyDatabase": {kind: sqlclass.Admin, forbidden: "复制库（已废弃）"},
	"cloneDatabase": {kind: sqlclass.Admin, forbidden: "克隆库（已废弃）"}, "repairDatabase": {kind: sqlclass.Admin, forbidden: "修复库（已废弃）"},
}

// rsMethods / shMethods 副本集与分片的方法。
var rsMethods = map[string]mInfo{
	"status": metaM, "conf": metaM, "config": metaM, "hello": readM, "isMaster": readM,
	"stepDown": {kind: sqlclass.Admin, danger: "让主节点退位", confirm: "让主节点退位必须由用户确认", meta: true},
}

var shMethods = map[string]mInfo{"status": metaM}

// cursorMethods 游标修饰（find 之后）；aggCursor 是 aggregate 之后允许的。
var cursorMethods = map[string]bool{"sort": true, "limit": true, "skip": true, "projection": true, "project": true, "hint": true,
	"collation": true, "comment": true, "maxTimeMS": true, "batchSize": true, "allowDiskUse": true, "min": true, "max": true,
	"returnKey": true, "showRecordId": true, "readPref": true, "noCursorTimeout": true, "toArray": true, "pretty": true,
	"explain": true, "count": true, "size": true, "itcount": true, "readConcern": true}

var aggCursor = map[string]bool{"toArray": true, "pretty": true, "batchSize": true, "maxTimeMS": true, "comment": true}

// explainable explain() 之后可以接的方法。
var explainable = map[string]bool{"find": true, "findOne": true, "aggregate": true, "count": true, "countDocuments": true, "distinct": true,
	"deleteOne": true, "deleteMany": true, "remove": true, "updateOne": true, "updateMany": true, "update": true, "replaceOne": true,
	"findOneAndUpdate": true, "findOneAndReplace": true, "findOneAndDelete": true, "findAndModify": true}

// CollMethod / DBMethod / CursorMethod 方法是否在支持清单里（执行器用）。
func CollMethod(name string) bool   { _, ok := collMethods[name]; return ok }
func DBMethod(name string) bool     { _, ok := dbMethods[name]; return ok }
func CursorMethod(name string) bool { return cursorMethods[name] }
func AggCursorMethod(name string) bool {
	return aggCursor[name]
}
func Explainable(name string) bool { return explainable[name] }

// cmdInfo 是 runCommand / adminCommand 里一个命令的分类（键为小写命令名）。coll 表示命令的值是集合名。
type cmdInfo struct {
	mInfo
	coll bool
}

var commands = map[string]cmdInfo{}

func init() {
	add := func(m mInfo, coll bool, names ...string) {
		for _, n := range names {
			commands[strings.ToLower(n)] = cmdInfo{mInfo: m, coll: coll}
		}
	}
	add(readM, false, "ping", "buildInfo", "hello", "isMaster", "serverStatus", "hostInfo", "connectionStatus", "getDefaultRWConcern",
		"listCommands", "whatsmyuri", "features", "getParameter", "dbHash", "lockInfo", "connPoolStats", "getShardMap", "balancerStatus",
		"profile", "getFreeMonitoringStatus", "buildinfo", "logApplicationMessage")
	add(metaM, false, "listCollections", "listDatabases", "dbStats", "getCmdLineOpts", "getLog", "top", "usersInfo", "rolesInfo",
		"replSetGetStatus", "replSetGetConfig", "listShards", "currentOp", "shardConnPoolStats", "getShardVersion", "dataSize")
	add(readM, true, "find", "count", "distinct", "listIndexes", "collStats", "aggregate")
	add(dmlM, true, "insert", "update", "delete", "findAndModify")
	add(ddlM, true, "create", "createIndexes", "collMod")
	add(mInfo{kind: sqlclass.DDL, danger: "删除索引"}, true, "dropIndexes", "deleteIndexes")
	add(mInfo{kind: sqlclass.DDL, danger: "删除集合"}, true, "drop")
	add(mInfo{kind: sqlclass.DDL, danger: "改集合名（可能覆盖目标集合）"}, false, "renameCollection")
	add(mInfo{kind: sqlclass.DDL, danger: "删除整个数据库", confirm: "删除整个数据库必须由用户确认", meta: true}, false, "dropDatabase")
	add(mInfo{kind: sqlclass.Admin}, true, "validate", "compact", "reIndex", "cleanupOrphaned")
	add(mInfo{kind: sqlclass.Admin, danger: "终止服务器上的操作", meta: true}, false, "killOp")
	add(mInfo{kind: sqlclass.Admin, danger: "删除用户", meta: true}, false, "dropUser")
	add(mInfo{kind: sqlclass.Admin, danger: "删除角色", meta: true}, false, "dropRole")
	add(mInfo{kind: sqlclass.Admin, danger: "删除库里的全部用户", confirm: "删除全部用户必须由用户确认", meta: true}, false, "dropAllUsersFromDatabase")
	add(mInfo{kind: sqlclass.Admin, danger: "删除库里的全部角色", confirm: "删除全部角色必须由用户确认", meta: true}, false, "dropAllRolesFromDatabase")
	add(adminM, false, "killCursors", "killSessions", "setParameter", "logRotate", "createUser", "updateUser",
		"grantRolesToUser", "revokeRolesFromUser", "createRole", "updateRole", "grantPrivilegesToRole", "revokePrivilegesFromRole",
		"grantRolesToRole", "revokeRolesFromRole", "replSetFreeze", "replSetMaintenance", "replSetSyncFrom", "replSetInitiate",
		"enableSharding", "shardCollection", "addShard", "moveChunk", "splitChunk", "split", "mergeChunks", "balancerStart", "balancerStop",
		"refineCollectionShardKey", "reshardCollection", "setDefaultRWConcern", "fsync", "fsyncUnlock", "setProfilingLevel", "flushRouterConfig",
		"endSessions", "refreshSessions", "startSession", "commitTransaction", "abortTransaction", "planCacheClear", "planCacheClearFilters",
		"planCacheSetFilter", "setIndexCommitQuorum", "abortReshardCollection", "clearLog", "rotateCertificates")
	add(mInfo{kind: sqlclass.Admin, danger: "改动副本集或分片", confirm: "改动副本集或分片拓扑必须由用户确认", meta: true}, false,
		"replSetStepDown", "replSetReconfig", "replSetResizeOplog", "setFeatureCompatibilityVersion", "removeShard", "killAllSessions",
		"killAllSessionsByPattern")
	for _, n := range []string{"eval", "$eval", "mapReduce", "group", "geoNear"} {
		commands[strings.ToLower(n)] = cmdInfo{mInfo: mInfo{kind: sqlclass.Other, forbidden: jsForbidden}}
	}
	for n, why := range map[string]string{"applyOps": "直接写入复制日志", "doTxn": "直接写入复制日志", "shutdown": "关闭服务器",
		"configureFailPoint": "测试用命令", "sleep": "测试用命令", "copydb": "复制库（已废弃）", "clone": "克隆库（已废弃）",
		"cloneCollection": "克隆集合（已废弃）", "cloneCollectionAsCapped": "克隆集合", "emptycapped": "测试用命令", "godinsert": "测试用命令",
		"_configsvrCommitChunkMigration": "内部命令", "replSetTest": "测试用命令"} {
		commands[strings.ToLower(n)] = cmdInfo{mInfo: mInfo{kind: sqlclass.Admin, forbidden: why}}
	}
}

// forbiddenKeys 任何位置出现都一律拒绝的键（服务器端 JavaScript）。
var forbiddenKeys = map[string]string{"$where": "$where 执行服务器端 JavaScript", "$function": "$function 执行服务器端 JavaScript",
	"$accumulator": "$accumulator 执行服务器端 JavaScript"}

// ForbiddenIn 在解析得到的值（或 BSON 值）里找一律禁止的键，返回原因（没有返回空）。
func ForbiddenIn(v any) string {
	return forbiddenIn(v, 0)
}

func forbiddenIn(v any, depth int) string {
	if depth > maxDepth*2 {
		return "嵌套层数太多"
	}
	switch x := v.(type) {
	case *Object:
		for i, k := range x.Keys {
			if why, ok := forbiddenKeys[k]; ok {
				return why
			}
			if why := forbiddenIn(x.Vals[i], depth+1); why != "" {
				return why
			}
		}
	case *Array:
		for _, e := range x.Elems {
			if why := forbiddenIn(e, depth+1); why != "" {
				return why
			}
		}
	}
	return bsonForbidden(v, depth)
}

// Classify 对一条 mongo shell 语句分类（sqlclass.Language）。解析失败时为 Other（按写处理）、表引用不完整。
func Classify(stmt string) sqlclass.Info {
	st, err := Parse(stmt)
	if err != nil {
		w, _ := firstWord(strings.TrimSpace(stmt))
		return sqlclass.Info{Kind: sqlclass.Other, Keyword: strings.ToUpper(w), TablesComplete: false}
	}
	return ClassifyStmt(st)
}

// ClassifyStmt 对解析好的语句分类。
func ClassifyStmt(st *Stmt) sqlclass.Info {
	switch st.Kind {
	case StmtUse:
		return sqlclass.Info{Kind: sqlclass.Session, Keyword: "USE", TablesComplete: true}
	case StmtShow:
		return sqlclass.Info{Kind: sqlclass.Read, Keyword: "SHOW", ReturnsRows: true, TablesComplete: false}
	case StmtTx:
		return sqlclass.Info{Kind: sqlclass.Tx, Keyword: st.Arg, TablesComplete: true}
	case StmtCurrentDB:
		return sqlclass.Info{Kind: sqlclass.Read, Keyword: "DB", ReturnsRows: true, TablesComplete: true}
	}
	info := sqlclass.Info{TablesComplete: true}
	refs := &refCollector{db: st.DB}
	var m mInfo
	known := false
	method := st.Method()
	info.Keyword = strings.ToUpper(method)
	switch {
	case st.Root == "session":
		switch method {
		case "startTransaction":
			return sqlclass.Info{Kind: sqlclass.Tx, Keyword: "BEGIN", TablesComplete: true}
		case "commitTransaction":
			return sqlclass.Info{Kind: sqlclass.Tx, Keyword: "COMMIT", TablesComplete: true}
		case "abortTransaction":
			return sqlclass.Info{Kind: sqlclass.Tx, Keyword: "ROLLBACK", TablesComplete: true}
		}
	case st.Root == "rs":
		m, known = rsMethods[method]
		if !known {
			m, known = mInfo{kind: sqlclass.Admin, meta: true}, true // 其他 rs.* 都是副本集管理
		}
	case st.Root == "sh":
		m, known = shMethods[method]
		if !known {
			m, known = mInfo{kind: sqlclass.Admin, meta: true}, true
		}
	case st.HasColl:
		m, known = collMethods[method]
		refs.add(st.Coll)
		if strings.EqualFold(st.Coll, "system.js") && m.kind != sqlclass.Read {
			m.forbidden = "写入 system.js（服务器端 JavaScript）"
		}
		args := st.Calls[0].Args
		switch method {
		case "explain":
			// db.c.explain(…).find(…)：按后面的方法收集引用，但一律是只读
			info.Keyword = "EXPLAIN"
			if len(st.Calls) > 1 {
				next := st.Calls[1]
				if next.Name == "aggregate" && len(next.Args) > 0 {
					refs.pipeline(next.Args[0])
				}
			}
		case "aggregate":
			if len(args) > 0 {
				if w := refs.pipeline(args[0]); w != "" {
					m.kind = sqlclass.DML
					if w == "$out" {
						m.danger = "$out 会整个替换目标集合"
					}
				}
			}
		case "deleteMany", "remove":
			if len(args) == 0 || emptyFilter(args[0]) {
				m.danger = "没有过滤条件，会删除集合里的全部文档"
			}
		case "updateMany":
			if len(args) == 0 || emptyFilter(args[0]) {
				m.danger = "没有过滤条件，会修改集合里的全部文档"
			}
		case "update":
			if len(args) >= 3 && emptyFilter(args[0]) {
				if o, ok := args[2].(*Object); ok {
					if v, _ := o.Get("multi"); v == true {
						m.danger = "没有过滤条件，会修改集合里的全部文档"
					}
				}
			}
		case "renameCollection":
			if len(args) > 0 {
				if s, ok := args[0].(string); ok {
					refs.add(s)
				} else {
					refs.incomplete = true
				}
			}
			if len(args) > 1 && args[1] == true {
				m.danger = "覆盖已有的同名集合"
			}
		case "bulkWrite":
			if len(args) > 0 {
				if a, ok := args[0].(*Array); ok {
					for _, e := range a.Elems {
						if o, ok := e.(*Object); ok && len(o.Keys) == 1 {
							inner, _ := o.Vals[0].(*Object)
							if (o.Keys[0] == "deleteMany" || o.Keys[0] == "updateMany") && inner != nil {
								if f, ok := inner.Get("filter"); !ok || emptyFilter(f) {
									m.danger = "批量操作里有没有过滤条件的 " + o.Keys[0]
								}
							}
						}
					}
				}
			}
		}
		// find(…).….explain()：只读（只有 find 后面可以接 explain，其他写法执行器会拒绝，这里按第一个方法分类）
		if method == "find" {
			for _, c := range st.Calls[1:] {
				if c.Name == "explain" {
					info.Keyword = "EXPLAIN"
				}
			}
		}
		if method == "explain" {
			m = readM
		}
	default:
		m, known = dbMethods[method]
		switch method {
		case "runCommand", "adminCommand":
			db := st.DB
			if method == "adminCommand" {
				db = "admin"
			}
			var args []any
			if len(st.Calls) > 0 {
				args = st.Calls[0].Args
			}
			return classifyCommand(args, db, st)
		case "createCollection", "createView":
			args := st.Calls[0].Args
			if len(args) > 0 {
				if s, ok := args[0].(string); ok {
					refs.add(s)
				} else {
					refs.incomplete = true
				}
			}
			if method == "createView" && len(args) > 1 {
				if s, ok := args[1].(string); ok {
					refs.add(s)
				} else {
					refs.incomplete = true
				}
				if len(args) > 2 {
					refs.pipeline(args[2])
				}
			}
		case "aggregate":
			args := st.Calls[0].Args
			if len(args) > 0 {
				if w := refs.pipeline(args[0]); w != "" {
					m = mInfo{kind: sqlclass.DML, meta: true}
				}
			}
		}
	}
	if !known {
		info.Kind = sqlclass.Other
		info.TablesComplete = false
	} else {
		info.Kind = m.kind
		info.Dangerous, info.Confirm, info.Forbidden = m.danger, m.confirm, m.forbidden
		if m.meta {
			info.TablesComplete = false
		}
	}
	for _, c := range st.Calls {
		for _, a := range c.Args {
			if why := ForbiddenIn(a); why != "" && info.Forbidden == "" {
				info.Forbidden = why
			}
		}
	}
	info.ReturnsRows = info.Kind == sqlclass.Read
	if refs.incomplete {
		info.TablesComplete = false
	}
	info.Tables = refs.list
	return info
}

// classifyCommand runCommand / adminCommand 的分类。
func classifyCommand(args []any, db string, st *Stmt) sqlclass.Info {
	info := sqlclass.Info{TablesComplete: true}
	refs := &refCollector{db: db}
	if st.HasDB && db == st.DB {
		refs.db = db
	}
	var cmd *Object
	switch x := firstArg(args).(type) {
	case string:
		cmd = &Object{Keys: []string{x}, Vals: []any{num(1)}}
	case *Object:
		cmd = x
	}
	if cmd == nil || len(cmd.Keys) == 0 {
		return sqlclass.Info{Kind: sqlclass.Other, Keyword: "RUNCOMMAND", TablesComplete: false}
	}
	m, why := classifyCmdObject(cmd, refs, 0)
	info.Keyword = strings.ToUpper(cmd.Keys[0])
	info.Kind, info.Dangerous, info.Confirm, info.Forbidden = m.kind, m.danger, m.confirm, m.forbidden
	if why != "" && info.Forbidden == "" {
		info.Forbidden = why
	}
	if m.meta || refs.incomplete {
		info.TablesComplete = false
	}
	info.ReturnsRows = info.Kind == sqlclass.Read
	info.Tables = refs.list
	return info
}

// classifyCmdObject 一个命令文档的分类（explain 递归到被解释的命令），返回分类与一律禁止的原因。
func classifyCmdObject(cmd *Object, refs *refCollector, depth int) (mInfo, string) {
	if depth > 4 || len(cmd.Keys) == 0 {
		return mInfo{kind: sqlclass.Other, meta: true}, ""
	}
	name := strings.ToLower(cmd.Keys[0])
	val := cmd.Vals[0]
	why := ForbiddenIn(cmd)
	if name == "explain" {
		inner, ok := val.(*Object)
		if !ok {
			return mInfo{kind: sqlclass.Other, meta: true}, why
		}
		m, w2 := classifyCmdObject(inner, refs, depth+1)
		if w2 != "" {
			why = w2
		}
		if m.forbidden != "" {
			return m, why
		}
		return mInfo{kind: sqlclass.Read, meta: m.meta}, why
	}
	ci, ok := commands[name]
	if !ok {
		return mInfo{kind: sqlclass.Other, meta: true}, why
	}
	m := ci.mInfo
	if ci.coll {
		if s, ok := val.(string); ok {
			refs.add(s)
		} else if name != "aggregate" || val != num(1) {
			refs.incomplete = true
		} else {
			// aggregate: 1 是库级聚合（$currentOp 等）
			m.meta = true
		}
	}
	switch name {
	case "aggregate":
		if p, ok := cmd.Get("pipeline"); ok {
			if w := refs.pipeline(p); w != "" {
				m.kind = sqlclass.DML
				if w == "$out" {
					m.danger = "$out 会整个替换目标集合"
				}
			}
		}
	case "find", "count", "distinct":
		// 只读
	case "delete":
		m.danger = "用命令删除文档"
		if ds, ok := cmd.Get("deletes"); ok {
			if a, ok := ds.(*Array); ok {
				for _, e := range a.Elems {
					if o, ok := e.(*Object); ok {
						q, _ := o.Get("q")
						limit, _ := o.Get("limit")
						if emptyFilter(q) && limit == num(0) {
							m.danger = "没有过滤条件，会删除集合里的全部文档"
						}
					}
				}
			}
		}
	case "renamecollection":
		for _, k := range []string{cmd.Keys[0], "to"} {
			v, _ := cmd.Get(k)
			s, ok := v.(string)
			if !ok {
				refs.incomplete = true
				continue
			}
			dbn, coll, ok := strings.Cut(s, ".")
			if !ok {
				refs.incomplete = true
				continue
			}
			refs.list = append(refs.list, sqlclass.TableRef{Database: dbn, Table: coll})
		}
		if v, _ := cmd.Get("dropTarget"); v == true {
			m.danger = "覆盖已有的同名集合"
		}
	case "fsync":
		if v, _ := cmd.Get("lock"); v == true {
			m = mInfo{kind: sqlclass.Admin, danger: "锁住整个实例的写入", confirm: "锁住实例写入必须由用户确认", meta: true}
		} else {
			m = mInfo{kind: sqlclass.Admin, danger: "强制刷盘", meta: true}
		}
	case "profile":
		if val != num(-1) {
			m = adminM
		}
	case "getparameter", "logapplicationmessage":
		if name == "logapplicationmessage" {
			m = adminM
		}
	}
	return m, why
}

func firstArg(args []any) any {
	if len(args) == 0 {
		return nil
	}
	return args[0]
}

// emptyFilter 过滤条件为空（没有参数、{}）。
func emptyFilter(v any) bool {
	switch x := v.(type) {
	case nil, undefinedVal:
		return true
	case *Object:
		return len(x.Keys) == 0
	}
	return false
}

// refCollector 收集语句引用的集合（AI 白名单与审计用）。
type refCollector struct {
	db         string
	list       []sqlclass.TableRef
	incomplete bool
}

func (r *refCollector) add(coll string) {
	for _, t := range r.list {
		if t.Database == r.db && t.Table == coll {
			return
		}
	}
	r.list = append(r.list, sqlclass.TableRef{Database: r.db, Table: coll})
}

func (r *refCollector) addIn(db, coll string) {
	if db == "" {
		r.add(coll)
		return
	}
	for _, t := range r.list {
		if t.Database == db && t.Table == coll {
			return
		}
	}
	r.list = append(r.list, sqlclass.TableRef{Database: db, Table: coll})
}

// pipeline 收集聚合管道引用的集合（$lookup.from、$graphLookup.from、$unionWith、$out、$merge.into，含嵌套管道与 $facet），
// 返回写阶段（$out / $merge，没有为空）。写法不认识时标记为不完整。
func (r *refCollector) pipeline(v any) string {
	return r.walkPipeline(v, 0)
}

func (r *refCollector) walkPipeline(v any, depth int) string {
	if depth > 16 {
		r.incomplete = true
		return ""
	}
	a, ok := v.(*Array)
	if !ok {
		if v != nil {
			r.incomplete = true
		}
		return ""
	}
	write := ""
	for _, st := range a.Elems {
		o, ok := st.(*Object)
		if !ok || len(o.Keys) != 1 {
			r.incomplete = true
			continue
		}
		stage, body := o.Keys[0], o.Vals[0]
		switch stage {
		case "$lookup", "$graphLookup":
			b, ok := body.(*Object)
			if !ok {
				r.incomplete = true
				continue
			}
			if from, ok := b.Get("from"); ok {
				r.nsRef(from, "coll")
			}
			if p, ok := b.Get("pipeline"); ok {
				if w := r.walkPipeline(p, depth+1); w != "" {
					write = w
				}
			}
		case "$unionWith":
			switch b := body.(type) {
			case string:
				r.add(b)
			case *Object:
				if c, ok := b.Get("coll"); ok {
					r.nsRef(c, "coll")
				}
				if p, ok := b.Get("pipeline"); ok {
					r.walkPipeline(p, depth+1)
				}
			default:
				r.incomplete = true
			}
		case "$facet":
			b, ok := body.(*Object)
			if !ok {
				r.incomplete = true
				continue
			}
			for _, sub := range b.Vals {
				if w := r.walkPipeline(sub, depth+1); w != "" {
					write = w
				}
			}
		case "$out":
			write = "$out"
			switch b := body.(type) {
			case string:
				r.add(b)
			case *Object:
				dbv, _ := b.Get("db")
				cv, _ := b.Get("coll")
				dbs, ok1 := dbv.(string)
				cs, ok2 := cv.(string)
				if !ok1 || !ok2 {
					r.incomplete = true
				} else {
					r.addIn(dbs, cs)
				}
			default:
				r.incomplete = true
			}
		case "$merge":
			write = "$merge"
			switch b := body.(type) {
			case string:
				r.add(b)
			case *Object:
				into, ok := b.Get("into")
				if !ok {
					r.incomplete = true
				} else {
					r.nsRef(into, "coll")
				}
			default:
				r.incomplete = true
			}
		case "$currentOp", "$listLocalSessions", "$listSessions", "$collStats", "$indexStats", "$planCacheStats", "$listSearchIndexes",
			"$listCatalog", "$shardedDataDistribution", "$documents", "$changeStream", "$listSampledQueries", "$querySettings":
			// 库级或统计阶段：$currentOp 等会暴露别的对象
			if stage == "$currentOp" || stage == "$listLocalSessions" || stage == "$listSessions" || stage == "$listCatalog" || stage == "$shardedDataDistribution" || stage == "$querySettings" || stage == "$listSampledQueries" {
				r.incomplete = true
			}
		}
	}
	return write
}

// nsRef 处理 "集合" 或 {db, coll} 两种写法。
func (r *refCollector) nsRef(v any, collKey string) {
	switch x := v.(type) {
	case string:
		r.add(x)
	case *Object:
		dbv, _ := x.Get("db")
		cv, _ := x.Get(collKey)
		dbs, ok1 := dbv.(string)
		cs, ok2 := cv.(string)
		if !ok1 || !ok2 {
			r.incomplete = true
			return
		}
		r.addIn(dbs, cs)
	default:
		r.incomplete = true
	}
}
