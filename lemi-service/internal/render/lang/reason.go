package lang

import (
	"regexp"
	"strings"
)

// 语句分类的原因来自服务端的分类器（internal/sqlclass 与各驱动注册的语言分类器），按设计是中文。
// 界面语言是英文时用这张对照表翻译；拼接出来的原因按模板翻译。查不到的原样返回（中文）。
// reason_src_test.go 会按语法树收集分类器源码里的全部原因，服务端新加了原因而这里没有翻译时测试失败。

// Reason 把分类原因换成界面语言（lang 为 en 时翻成英文，其余原样）。
func Reason(zh, lang string) string {
	if zh == "" || !strings.HasPrefix(strings.ToLower(lang), "en") {
		return zh
	}
	if en, ok := reasonEN[zh]; ok {
		return en
	}
	for _, t := range reasonTemplates {
		m := t.re.FindStringSubmatch(zh)
		if m == nil {
			continue
		}
		args := make([]any, 0, len(m)-1)
		for i, g := range m[1:] {
			if t.nested[i] {
				g = Reason(g, lang)
			}
			args = append(args, g)
		}
		return sprintf(t.en, args...)
	}
	return zh
}

func sprintf(f string, args ...any) string {
	var b strings.Builder
	ai := 0
	for i := 0; i < len(f); i++ {
		if f[i] == '%' && i+1 < len(f) && f[i+1] == 's' && ai < len(args) {
			b.WriteString(args[ai].(string))
			ai++
			i++
			continue
		}
		b.WriteByte(f[i])
	}
	return b.String()
}

type reasonTemplate struct {
	zh     string // 中文模板（%s 为填空），测试据此认拼接的片段
	re     *regexp.Regexp
	en     string
	nested []bool // 对应的填空本身是原因，需要再翻译
}

func tpl(zh, en string, nested ...bool) reasonTemplate {
	pat := "^" + strings.ReplaceAll(regexp.QuoteMeta(zh), "%s", "(.+?)") + "$"
	n := make([]bool, strings.Count(zh, "%s"))
	copy(n, nested)
	return reasonTemplate{zh: zh, re: regexp.MustCompile(pat), en: en, nested: n}
}

var reasonTemplates = []reasonTemplate{
	tpl("一次删除 %s 个键", "Deletes %s keys at once"),
	tpl("可在服务器上读写任意文件（%s）", "Can read or write any file on the server (%s)"),
	tpl("不允许用 C 或不受信任的语言（%s）创建函数", "Creating functions in C or an untrusted language (%s) is not allowed"),
	tpl("不允许调用 %s：%s", "Calling %s is not allowed: %s", false, true),
	tpl("函数体或动态 SQL 里调用了禁止的函数：%s", "A function body or dynamic SQL calls a forbidden function: %s", true),
	tpl("批量操作里有没有过滤条件的 %s", "The bulk write contains a %s without a filter"),
}

// reasonTemplateKnown 拼接原因里的一个常量片段是否属于某个模板（测试用）。
func reasonTemplateKnown(frag string) bool {
	for _, t := range reasonTemplates {
		if strings.Contains(t.zh, frag) {
			return true
		}
	}
	return false
}

var reasonEN = map[string]string{
	// internal/sqlclass（MySQL、SQLite）
	"从文件导入":              "Imports data from a file",
	"写服务器文件":             "Writes a file on the server",
	"删除对象或清空数据":          "Drops an object or deletes all of its data",
	"加载扩展":               "Loads an extension",
	"没有 WHERE 条件，会影响整张表": "No WHERE clause; affects the whole table",
	"附加服务器上的其他数据库文件":     "Attaches another database file on the server",

	// internal/sqlclass（PostgreSQL）
	"COPY … PROGRAM 会在数据库服务器上执行系统命令":                     "COPY … PROGRAM runs a system command on the database server",
	"COPY 不能读写数据库服务器上的文件":                                "COPY may not read or write files on the database server",
	"CREATE EXTENSION 可能装入能读写服务器文件或执行代码的扩展，请由数据库管理员创建":   "CREATE EXTENSION can load extensions that read or write server files or run code; ask a database administrator to create it",
	"dblink 会连到其他数据库执行 SQL（可绕过只读事务）":                     "dblink runs SQL on another database (bypasses read-only transactions)",
	"pg_background 会在后台会话里执行 SQL（可绕过只读事务）":               "pg_background runs SQL in a background session (bypasses read-only transactions)",
	"不允许 ALTER SYSTEM（修改服务器配置文件）":                        "ALTER SYSTEM is not allowed (it changes the server configuration file)",
	"不允许 LOAD（在数据库服务器上加载动态库）":                            "LOAD is not allowed (it loads a shared library on the database server)",
	"不允许创建过程语言":                                          "Creating procedural languages is not allowed",
	"不允许外部表或外部服务器使用 filename / program 选项（会读服务器文件或执行命令）": "Foreign tables and servers may not use the filename / program options (they read server files or run commands)",
	"写数据库服务器上的文件":                                        "Writes a file on the database server",
	"列出数据库服务器上的目录":                                       "Lists a directory on the database server",
	"删除数据库服务器上的文件":                                       "Deletes a file on the database server",
	"把大对象写进数据库服务器上的文件":                                   "Writes a large object to a file on the database server",
	"把数据库服务器上的文件导入为大对象":                                  "Imports a file on the database server as a large object",
	"操作数据库服务器上的文件":                                       "Operates on a file on the database server",
	"改名数据库服务器上的文件":                                       "Renames a file on the database server",
	"读取数据库服务器上的文件":                                       "Reads a file on the database server",
	"读取数据库服务器上的文件信息":                                     "Reads file information on the database server",

	// MongoDB（internal/driver/mongodb/mshell）
	"$accumulator 执行服务器端 JavaScript": "$accumulator runs server-side JavaScript",
	"$function 执行服务器端 JavaScript":    "$function runs server-side JavaScript",
	"$where 执行服务器端 JavaScript":       "$where runs server-side JavaScript",
	"$out 会整个替换目标集合":                 "$out replaces the whole target collection",
	"修复库（已废弃）":                       "Repairs a database (deprecated)",
	"克隆库（已废弃）":                       "Clones a database (deprecated)",
	"克隆集合":                           "Clones a collection",
	"克隆集合（已废弃）":                      "Clones a collection (deprecated)",
	"复制库（已废弃）":                       "Copies a database (deprecated)",
	"关闭服务器":                          "Shuts down the server",
	"内部命令":                           "Internal command",
	"测试用命令":                          "Test-only command",
	"写入 system.js（服务器端 JavaScript）":  "Writes to system.js (server-side JavaScript)",
	"执行服务器端 JavaScript":              "Runs server-side JavaScript",
	"直接写入复制日志":                       "Writes directly to the oplog",
	"删除全部用户必须由用户确认":                  "Dropping all users must be confirmed by the user",
	"删除全部角色必须由用户确认":                  "Dropping all roles must be confirmed by the user",
	"删除库里的全部用户":                      "Drops all users of the database",
	"删除库里的全部角色":                      "Drops all roles of the database",
	"删除整个数据库":                        "Drops the whole database",
	"删除整个数据库必须由用户确认":                 "Dropping a whole database must be confirmed by the user",
	"删除用户":                           "Drops a user",
	"删除角色":                           "Drops a role",
	"删除索引":                           "Drops indexes",
	"删除集合":                           "Drops a collection",
	"改动副本集或分片":                       "Changes the replica set or sharding",
	"改动副本集或分片拓扑必须由用户确认":              "Changes to the replica set or sharding topology must be confirmed by the user",
	"没有过滤条件，会修改集合里的全部文档":             "No filter; updates every document in the collection",
	"没有过滤条件，会删除集合里的全部文档":             "No filter; deletes every document in the collection",
	"终止服务器上的操作":                      "Kills an operation on the server",
	"覆盖已有的同名集合":                      "Replaces the existing collection with the same name",
	"改集合名（可能覆盖目标集合）":                 "Renames a collection (may replace the target collection)",
	"用命令删除文档":                        "Deletes documents with a command",
	"强制刷盘":                           "Forces a flush to disk",
	"让主节点退位":                         "Steps down the primary",
	"让主节点退位必须由用户确认":                  "Stepping down the primary must be confirmed by the user",
	"重建全部索引，期间会阻塞读写":                 "Rebuilds all indexes, blocking reads and writes meanwhile",
	"锁住实例写入必须由用户确认":                  "Locking writes on the instance must be confirmed by the user",
	"锁住整个实例的写入":                      "Locks writes on the whole instance",
	"嵌套层数太多":                         "Nested too deeply",

	// Elasticsearch / OpenSearch（internal/driver/elasticsearch）
	"remove_index 会删除索引":     "remove_index deletes the index",
	"从快照还原会覆盖或新建索引":          "Restoring from a snapshot overwrites or creates indices",
	"从快照还原必须由用户确认":           "Restoring from a snapshot must be confirmed by the user",
	"修改全部索引的映射":              "Changes the mappings of all indices",
	"修改全部索引的设置":              "Changes the settings of all indices",
	"修改告警与通知必须由用户确认":         "Changes to alerting and notifications must be confirmed by the user",
	"修改安全插件的用户、角色或配置":        "Changes users, roles, or configuration of the security plugin",
	"修改监视器必须由用户确认":           "Changes to watches must be confirmed by the user",
	"修改账号、角色或 API Key":       "Changes users, roles, or API keys",
	"修改集群设置":                 "Changes cluster settings",
	"修改集群设置必须由用户确认":          "Changing cluster settings must be confirmed by the user",
	"关闭后索引不能读写":              "A closed index cannot be read or written",
	"关闭节点":                   "Shuts down nodes",
	"删除全部文档":                 "Deletes all documents",
	"删除匹配的全部索引（不可撤销）":        "Deletes all matching indices (cannot be undone)",
	"删除快照":                   "Deletes a snapshot",
	"删除快照仓库的注册必须由用户确认":       "Unregistering a snapshot repository must be confirmed by the user",
	"删除数据流会删除它的全部后备索引（不可撤销）": "Deleting a data stream deletes all of its backing indices (cannot be undone)",
	"删除数据流必须由用户确认":           "Deleting a data stream must be confirmed by the user",
	"删除索引必须由用户确认":            "Deleting an index must be confirmed by the user",
	"删除索引模板":                 "Deletes an index template",
	"删除索引（不可撤销）":             "Deletes the index (cannot be undone)",
	"删除别名":                   "Deletes an alias",
	"变更许可证":                  "Changes the license",
	"变更许可证必须由用户确认":           "Changing the license must be confirmed by the user",
	"告警与通知可以向外部地址发请求":        "Alerting and notifications can send requests to external addresses",
	"安全插件的变更必须由用户确认":         "Changes to the security plugin must be confirmed by the user",
	"快照的创建、克隆与删除必须由用户确认":     "Creating, cloning, and deleting snapshots must be confirmed by the user",
	"快照仓库或快照的写操作":            "Writes to a snapshot repository or snapshot",
	"按条件删除文档":                "Deletes documents by query",
	"没有查询条件，会修改全部文档":         "No query; updates all documents",
	"注册或修改快照仓库（仓库可以读写服务器上的任意目录，请在服务器上配置）": "Registers or changes a snapshot repository (a repository can read and write any directory on the server; configure it on the server)",
	"清空索引必须由用户确认":                       "Emptying an index must be confirmed by the user",
	"监视器的动作可以向外部地址发请求":                  "Watch actions can send requests to external addresses",
	"调整分片分配或主节点投票":                      "Changes shard allocation or master voting",
	"调整集群分片分配必须由用户确认":                   "Changing cluster shard allocation must be confirmed by the user",
	"账号、角色与 API Key 的变更必须由用户确认":         "Changes to users, roles, and API keys must be confirmed by the user",
	"远程 reindex（会让服务器访问任意地址，请只在本集群里重建）": "Remote reindex (makes the server access arbitrary addresses; reindex within this cluster only)",
	"重新加载安全设置必须由用户确认":                   "Reloading secure settings must be confirmed by the user",
	"重置系统功能会删除系统索引":                     "Resetting system features deletes system indices",
	"重置系统功能必须由用户确认":                     "Resetting system features must be confirmed by the user",

	// Redis（internal/driver/redis）
	"删除全文索引，并删除被它索引的全部键":                                        "Drops the full-text index and deletes all keys it indexes",
	"覆盖已存在的同名键":                                                 "Overwrites the existing key with the same name",
	"KEYS 会阻塞整个服务器，请改用 SCAN（例如 SCAN 0 MATCH user:* COUNT 1000）": "KEYS blocks the whole server; use SCAN instead (for example SCAN 0 MATCH user:* COUNT 1000)",
	"交换两个逻辑库的全部数据":                                              "Swaps all data between two logical databases",
	"从 ACL 文件重新加载用户，会丢弃内存里尚未保存的改动":                              "Reloads users from the ACL file, discarding unsaved changes in memory",
	"会改变会话的认证或协议状态；账号与口令请在连接设置里填写":                              "Changes the session's authentication or protocol state; set the user and password in the connection settings",
	"会改变复制关系，可能清空本机数据":                                          "Changes replication and may wipe this server's data",
	"会让服务器去连接任意地址":                                              "Makes the server connect to arbitrary addresses",
	"修改 ACL 用户的口令或权限":                                           "Changes an ACL user's password or permissions",
	"修改服务器配置":                                                   "Changes the server configuration",
	"关闭控制台标签即可，不需要 QUIT":                                        "Just close the console tab; QUIT is not needed",
	"删除 ACL 用户":                                                 "Deletes ACL users",
	"删除全文索引（带 DD 时同时删除被索引的键）":                                   "Drops the full-text index (with DD, also deletes the indexed keys)",
	"删除消费组及其全部待确认消息":                                            "Destroys the consumer group and all of its pending messages",
	"前台保存 RDB，期间阻塞整个服务器":                                        "Saves the RDB in the foreground, blocking the whole server meanwhile",
	"加载任意动态库":                                                   "Loads an arbitrary shared library",
	"卸载模块会让依赖它的键不可用":                                            "Unloading a module makes keys that depend on it unusable",
	"可让服务器崩溃、休眠或改写内部状态":                                         "Can crash the server, make it sleep, or rewrite its internal state",
	"复制与集群内部使用的命令":                                              "Command used internally by replication and clustering",
	"执行任意脚本，可绕过只读与库表白名单":                                        "Runs arbitrary scripts, which can bypass read-only mode and the table allowlist",
	"把运行中的配置写回服务器上的配置文件":                                        "Writes the running configuration back to the configuration file on the server",
	"断开其他客户端的连接":                                                "Disconnects other clients",
	"暂停全部客户端的命令":                                                "Pauses commands from all clients",
	"清空全部逻辑库的所有键":                                               "Deletes every key in all logical databases",
	"清空当前逻辑库的所有键":                                               "Deletes every key in the current logical database",
	"终止正在运行的函数":                                                 "Kills the running function",
	"终止正在运行的脚本":                                                 "Kills the running script",
	"进入订阅或监视模式后连接不再返回普通结果，控制台不执行；查看实时命令请用监控页": "After entering subscribe or monitor mode the connection no longer returns normal replies, so the console does not run it; use the monitor page to watch live commands",
	"集群拓扑变更请在服务器上用 redis-cli 操作":              "Change the cluster topology on the server with redis-cli",
}
