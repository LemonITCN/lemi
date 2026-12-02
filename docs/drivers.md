# Lemi 多数据库驱动契约

本文扩展 `docs/spec.md` §6（驱动插件架构），把 Lemi 从「只有关系库（MySQL、SQLite）」推广到四类数据库，并规定新增的 PostgreSQL、MongoDB、Redis、Elasticsearch 四个驱动要做到的程度。网页版（lemi-console）与原生客户端（docs/desktop.md）都按这里实现。每个驱动的细节写在 `docs/drivers/<id>.md`（由实现该驱动的人在动手前写好）。

## 1. 总原则

- 四种新库**全部对标 MySQL**：连接（直连 / SSH 隧道 / HTTP、SOCKS5 代理 / TLS）、对象树、自己的查询控制台、表格浏览与编辑、结构与索引管理、导入导出、服务器监控、账号权限、备份还原与还原校验、健康检查、AI 智能体与 MCP 工具，网页版与客户端都有。
- 主干按「数据模型 + 能力」通用实现，驱动只实现接口；以后再加数据库仍然不改主干。
- 安全口径不降：网络策略、SSH 指纹、密钥只写不读、审计每条语句/命令、只读强制、AI 档位与白名单（spec §5、§16.4）对所有驱动生效。
- 纯 Go、关闭 CGO 的约束不变：PostgreSQL 用 `github.com/jackc/pgx/v5`，MongoDB 用 `go.mongodb.org/mongo-driver/v2`，Redis 用 `github.com/redis/go-redis/v9`，Elasticsearch 直接用 `net/http` 调 REST（同时兼容 OpenSearch 2.x）。

## 2. 数据模型与层级

| 驱动 | model | query_language | 层级（catalog → db → 对象） | 「表」对应 |
|---|---|---|---|---|
| mysql | relational | `sql:mysql` | — → 库 → 表/视图/例程/触发器/事件 | 表 |
| sqlite | relational | `sql:sqlite` | — → main → 表/视图/触发器 | 表 |
| postgres | relational | `sql:postgres` | 数据库 → 模式（schema）→ 表/视图/物化视图/函数/过程/序列/类型/触发器/扩展 | 表 |
| mongodb | document | `mongo` | — → 数据库 → 集合/视图/GridFS 桶 | 集合 |
| redis | keyvalue | `redis` | — → 逻辑库（0–15，集群只有 0）→ 键（按 `:` 分组的虚拟文件夹） | 键 |
| elasticsearch | search | `es` | — → `_`（固定一个）→ 索引/数据流/别名/索引模板 | 索引 |

- 接口里的 `db` 一律指第二级（MySQL 库、PG 模式、Mongo 数据库、Redis 逻辑库号、ES 固定为 `_`），`table` 指对象名。
- **catalog**（新增，可选参数）：只有 PostgreSQL 用，指数据库名；不传时用连接设置里的默认数据库。PG 不能跨数据库查询，所以每个 catalog 是一组独立的连接池（池的键 = 连接 × catalog × 会话类型）。凡是带 `db` 的接口（结构、表格、控制台会话、导出、设计器、补全、`/nav`）都接受 `catalog`（查询参数或请求体字段）。
- AI 白名单的模式写法：PG 为 `数据库.模式.表`（也接受 `模式.表` = 默认数据库），Mongo `数据库.集合`，Redis `库号.键模式`（如 `0.session:*`），ES `_.索引模式`（也接受直接写 `索引模式`）。
- `Info` 新增字段：

```jsonc
{
  "model": "relational" | "document" | "keyvalue" | "search",
  "levels": {"catalog": "数据库", "db": "模式", "table": "表"},   // 各层在界面上的叫法（中文；英文另有 levels_en）
  "levels_en": {"catalog": "Database", "db": "Schema", "table": "Table"},
  "console": {"language": "sql:postgres", "split": true, "explain": true, "transactions": true, "example": "SELECT 1;"},
  "edit_key_hint": "主键 / 唯一键",                                 // 可编辑条件的说明（界面在不可编辑时给出）
  "methods": ["pg_dump", "lemi"]                                    // 备份方式（与 /backups/methods 一致）
}
```

## 3. 通用对象树 `/nav`

所有驱动都实现 `navigate` 能力，网页版与客户端的对象树统一改用这个接口（原 `/databases`、`/objects` 保留兼容）。

`GET /api/v1/connections/{cid}/nav?path=<JSON 数组>&catalog=&cursor=&filter=&limit=`

```jsonc
{
  "nodes": [
    {
      "key": "app/tables/users",          // 在本连接内唯一，界面用来记住展开状态
      "path": ["app", "tables", "users"],  // 再请求下一层时原样传回
      "kind": "table",                     // 见下表
      "name": "users",
      "icon": "table",                     // 图标名（图标集里的）
      "expandable": true,
      "detail": "1.2 万行 · 3.4 MB",       // 灰色附注（可空）
      "badge": "",                         // 右侧小标（例如 Redis 键类型 hash、PG 分区数）
      "comment": "用户表",
      "open": "data",                      // 双击的默认动作
      "actions": ["data", "console", "design", "ddl", "erd", "export", "import", "truncate", "drop", "rename", "copy_name", "refresh"],
      "ref": {"catalog": "", "db": "app", "table": "users", "type": "table"}   // 打开标签、调用其他接口时用的定位
    }
  ],
  "next_cursor": ""                        // Redis 键、超大库的分页；空表示没有更多
}
```

- `kind` 取值：`catalog`、`database`（第二级，含 PG 模式）、`folder`（分组：表、视图、函数…，Redis 键前缀文件夹）、`table`、`view`、`matview`、`partition`、`procedure`、`function`、`trigger`、`event`、`sequence`、`type`、`extension`、`collection`、`gridfs`、`index`（ES 索引）、`datastream`、`alias`、`template`、`key`、`column`、`user`、`role`。
- `actions` 词表（界面按词表显示右键菜单与双击动作，未知词忽略）：`data`、`console`、`design`、`ddl`、`erd`、`export`、`import`、`dump`、`run_sql_file`、`backup`、`monitor`、`users`、`truncate`、`drop`、`rename`、`copy_name`、`refresh`、`new_table`、`new_collection`、`new_key`、`new_index`、`indexes`、`mapping`、`settings`、`ttl`、`delete_keys`、`flush`、`stats`、`create_database`、`drop_database`。危险动作（drop/truncate/flush/delete_keys）由界面二次确认（输入对象名），并由服务端按权限与只读校验。
- 根层（`path=[]`）：关系库返回库（PG 返回模式；若连接设置了「显示全部数据库」，PG 根层返回 catalog 节点）；Mongo 返回数据库；Redis 返回有键的逻辑库（`db0 · 1,204 键`）；ES 返回索引分组文件夹（索引 / 数据流 / 别名 / 模板）。
- `filter`：名称过滤（Redis 为键模式 `user:*`，走 SCAN MATCH）。`limit` 默认 500；Redis 每层默认 SCAN 1000 个键再按 `:` 聚合成文件夹，超过时给 `next_cursor`。
- MySQL/SQLite 用适配器从现有 `Databases`/`Objects` 生成，输出与旧树一致。

## 4. 查询会话（控制台）

- 现有会话接口（`POST /connections/{cid}/sessions`、`/sessions/{sid}/execute`、`fetch`、`cancel`、`use`、`explain`、`state`）对所有驱动通用。请求体 `sql` 字段改名为 `text`（`sql` 继续接受），内容是该驱动的查询语言。会话开在 `catalog`/`db` 上。
- 驱动的会话接口（Go）从 `*driver.Session`（database/sql 专用）提升为接口 `driver.QuerySession`；关系库沿用现有通用 SQL 会话引擎实现它，非关系库各自实现。语句切分、分类按语言分派（§6）。
- 结果（spec §8.5 的扩展）：

```jsonc
{"statement": "db.users.find({age: {$gt: 18}})", "kind": "rows" | "exec" | "error" | "doc" | "text",
 "model": "document",            // 行来自文档时出现：界面可切换「表格 / JSON / 树」视图
 "columns": [...], "rows": [...], "has_more": true,
 "doc": { /* kind=doc：命令返回的 JSON（Mongo 命令结果、ES 响应、Redis 复杂回复转成的 JSON） */ },
 "text": "OK",                    // kind=text：Redis 简单回复等
 "affected": 3, "duration_ms": 12, "class": {...}, "editable": {...}}
```

- 单元格扩展编码（在 spec §8.5 的字符串数字、`null`、`$bin`、`$trunc` 之外）：
  - `{"$json": <任意 JSON>}`：嵌套对象/数组（Mongo 子文档、ES `_source` 里的对象、PG 的 json/jsonb 不用它——PG 的 json 仍按字符串传，kind=json）。
  - `{"$ext": "ObjectId" | "Date" | "Decimal128" | "Int64" | "Int32" | "Double" | "Timestamp" | "Binary" | "UUID" | "Regex" | "MinKey" | "MaxKey" | "Code", "v": "<文本表示>"}`：BSON 特殊类型，`v` 用 MongoDB Extended JSON v2 relaxed 的文本形式。编辑提交时原样带回 `$ext` 表示类型不变。
  - `{"$none": true}`：该文档没有这个字段（与 null 区分）。
  - PG 的数组、范围、几何、网络地址、interval、hstore 都按服务器的文本表示传（kind 为 `array`、`range`、`geometry`、`inet`、`interval`、`other`），编辑时以同样的文本写回并由数据库解析。
- 文档结果的列：本批文档顶层字段的并集，`_id` 在最前，其余按首次出现顺序；值面板与 JSON 视图显示整篇文档（`GET /sessions/{sid}/document?row=` 或结果里的 `$json` 拼回）。

## 5. 表格浏览与编辑

`POST /connections/{cid}/data/query`、`/data/count`、`/data/apply`、`/data/cell` 对所有驱动通用，按 model 解释：

| model | `where` | `order_by` | 键 | 变更语义 |
|---|---|---|---|---|
| relational | SQL 片段（PG 同 MySQL） | SQL 片段 | 主键 → 非空唯一键 → （PG 不用 ctid）→ 不可编辑 | spec §9.2（PG：`IS NOT DISTINCT FROM` 做乐观并发） |
| document（Mongo） | 过滤器 JSON（`{"age": {"$gt": 18}}`，Extended JSON） | 排序 JSON（`{"age": -1}`）；另有 `projection` | `_id` | update = `updateOne({_id, <old 字段等值>}, {$set, $unset})`，`$none` 表示删字段；insert = `insertOne`；delete = `deleteOne({_id})`；乐观并发：`matchedCount != 1` 时整体回滚（有事务时用事务，独立实例逐条执行并报告已执行的部分） |
| search（ES） | Query DSL JSON 或 query string（以 `{` 开头视为 DSL） | 排序 JSON 或 `字段:asc` | `_id`（另带 `_index`、`_routing`） | update = `_update` 部分文档（用 `if_seq_no`/`if_primary_term` 乐观并发）；insert = `_doc`（可指定 `_id`）；delete = `_doc` 删除；`refresh=wait_for` |
| keyvalue（Redis） | 见 §5.1 | — | 按键类型 | 见 §5.1 |

- 分页：关系库与 Mongo 用 offset/limit（Mongo `skip`），ES 默认 `from/size`（≤ 1 万），更深的翻页用 `search_after`（结果带 `cursor`，下一页传回）。
- 不能保证事务的批量修改（Mongo 无副本集、ES、Redis 无 MULTI 的跨槽键）在提交前的 SQL 预览里明确标出「不在同一事务里」，失败时报告已执行到第几条。
- 列的值编辑器按 kind 选：文档字段 `$json` 用 JSON 编辑器，`$ext` 按类型（ObjectId 文本、Date 日期时间选择器）。

### 5.1 Redis 键视图

- 打开一个键（`table` = 键名，`db` = 逻辑库号）显示键视图：上方是键信息（类型、TTL 可改、编码、内存占用 `MEMORY USAGE`、长度），下方按类型显示：
  - string：值编辑器（文本 / JSON / 十六进制 / 图片），大值按需加载。
  - hash：表格（field, value），可增删改；大 hash 用 HSCAN 分页。
  - list：表格（index, value），可编辑、插入首尾、删除（LSET/LPUSH/RPUSH/LREM 用占位标记删除）；LRANGE 分页。
  - set：表格（member）；SSCAN 分页。
  - zset：表格（member, score）；ZRANGE 分页，可按分数排序。
  - stream：表格（id, fields 为 `$json`）；XRANGE 分页，消费组信息侧栏。
  - ReJSON（`ReJSON-RL`）：JSON 树编辑。
- 这些仍走 `/data/query` 与 `/data/apply`：`/data/query` 返回 `{key_info: {type, ttl, encoding, memory, length}, columns, rows, has_more, cursor}`；`/data/apply` 的变更 `op` 扩展为 Redis 语义（`set`、`hset`、`hdel`、`lset`、`lpush`、`rpush`、`lrem`、`sadd`、`srem`、`zadd`、`zrem`、`xadd`、`xdel`、`expire`、`persist`、`rename`、`json_set`），dry_run 返回将执行的命令文本。
- 新建键、按模式批量删除（SCAN + UNLINK，先预览数量）、复制键名、改名、改 TTL 都在对象树右键菜单里。

## 6. 语句切分与分类（每种语言一套）

| 语言 | 切分 | 只读（`ReadOnlyOK`） | 写 / DDL / 管理 / 危险 |
|---|---|---|---|
| `sql:postgres` | spec §8.4 的规则 + `$tag$…$tag$` 美元引号、`E'…'` 转义字符串、`::` 不是注释、嵌套块注释 | SELECT、WITH（不含写 CTE）、TABLE、VALUES、SHOW、EXPLAIN（不含 ANALYZE 写语句）、SET（会话级）、`\d` 类元命令不支持 | INSERT/UPDATE/DELETE/MERGE/COPY FROM → 写；CREATE/ALTER/DROP/TRUNCATE/COMMENT/GRANT/REVOKE → DDL；VACUUM/ANALYZE/REINDEX/CLUSTER/CHECKPOINT/LISTEN/NOTIFY/`pg_terminate_backend` → 管理；`COPY … TO/FROM PROGRAM`、`lo_import/lo_export`、`pg_read_file`、`dblink`、`CREATE EXTENSION`、`ALTER SYSTEM` 一律禁止 |
| `mongo` | 按 shell 语句：顶层的 `;` 或换行分隔的完整表达式（括号、字符串、正则、模板字符串配平） | `db.c.find/findOne/aggregate`（不含 `$out`/`$merge`）、`countDocuments`、`estimatedDocumentCount`、`distinct`、`getIndexes`、`stats`、`db.getCollectionNames()`、`show dbs/collections`、`db.runCommand` 里的只读命令白名单（`ping`、`buildInfo`、`serverStatus`、`listCollections`、`dbStats`、`collStats`、`explain` 等） | insert*/update*/replace*/delete*/findOneAndX/bulkWrite → 写；createCollection/createIndex/dropIndex/drop/renameCollection/collMod → DDL；createUser/grantRoles…/killOp/compact → 管理；`db.dropDatabase()`、`$where`、`mapReduce` 的 JS、`eval` → 危险或禁止 |
| `redis` | 按行（一行一条命令，支持引号与转义，`\` 续行） | 命令表里 `readonly` 标志的命令（GET、HGETALL、SCAN、TYPE、TTL、INFO、XRANGE…） | 其余为写；`FLUSHALL`/`FLUSHDB`/`KEYS`（大库）/`DEBUG`/`SHUTDOWN`/`CONFIG SET`/`MODULE`/`SCRIPT`/`EVAL`/`FUNCTION`/`MONITOR`/`SUBSCRIBE`/`CLIENT KILL`/`MIGRATE`/`REPLICAOF` 标危险或禁止（见驱动文档） |
| `es` | Kibana Dev Tools 格式：`方法 路径` 一行 + 可选 JSON 体（直到下一个以方法开头的行），`#` 与 `//` 注释 | GET、`POST _search`/`_count`/`_msearch`/`_mget`/`_field_caps`/`_sql`（只读 SQL）/`_validate`/`_explain`、`_cat/*`、`_cluster/health|stats|state`、`_nodes/*` | PUT/POST 文档与 `_bulk`/`_update_by_query`/`_delete_by_query` → 写；创建/删除索引、映射、设置、别名、模板 → DDL；`_cluster/settings` PUT、`_snapshot`、`_security/*` 写操作、`_shutdown`、`_reindex` 远程源 → 管理或禁止 |

- 分类结果统一用 `sqlclass.Info`（种类、关键字、是否返回行、危险标记、引用的对象），AI 档位、只读会话、审计都按它判断。语言分派放在新的分类入口里（`sqlclass.ClassifyLang(lang, text)` 或等价接口）。
- **只读强制**：关系库在数据库层强制（PG：`SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY` + `default_transaction_read_only` + `statement_timeout`）。Mongo、Redis、ES 没有会话级只读，按「命令白名单 + 只读凭据」双重保证：连接表单可填一组只读账号（Mongo 用户、Redis ACL 用户、ES API Key），只读会话优先用它；没有只读凭据时只按白名单执行并在连接设置里提示风险。
- 表引用解析（AI 白名单、审计）：Mongo 取 `db.<集合>`、`$lookup.from`、`$unionWith`；Redis 取命令的键参数（按命令表的 key spec）；ES 取路径里的索引表达式。解析不完整时拒绝（同 spec §24.2）。

## 7. 结构与管理

- `GET /connections/{cid}/databases/{db}/tables/{table}`：关系库返回 `TableInfo`（PG 增加：模式、表空间、分区信息、继承、RLS、`identity` 列、序列默认值、排除约束、检查约束、`INCLUDE` 列与部分/表达式索引、存储参数）。非关系库返回 `CollectionInfo`：

```jsonc
{"kind": "collection" | "index" | "key",
 "name": "users", "db": "app",
 "fields": [{"name": "address.city", "types": {"string": 0.97, "null": 0.03}, "count": 970, "sample": "上海"}],  // 抽样推断（Mongo 抽样 1000 篇，ES 取映射）
 "indexes": [{"name": "age_1", "keys": {"age": 1}, "unique": false, "sparse": false, "ttl": null, "partial": null, "options": {...}}],
 "validator": {...},     // Mongo $jsonSchema
 "mapping": {...},       // ES mappings
 "settings": {...},      // ES settings / Mongo 集合选项（capped、timeseries、collation）
 "aliases": [...],
 "stats": {"count": 1000, "size": 123456, "storage_size": ..., "index_size": ...}}
```

- 设计器（`POST /connections/{cid}/designer`）按 model：关系库沿用 `TableDesign`（PG 的 ALTER 生成要处理类型转换 `USING`、默认值、identity、注释、约束、索引并发创建可选）；Mongo 为「索引 + 校验规则 + 集合选项」；ES 为「新建索引（映射 + 设置 + 别名）/ 追加映射字段 / 改动态设置 / 别名」；Redis 无设计器。全部先返回预览（SQL 或命令文本），确认后执行。
- 监控（`GET /connections/{cid}/monitor/{what}`，what = processes / status / variables / sizes / slow）按驱动实现，返回通用表格 `{columns, rows}` 或指标：PG（`pg_stat_activity`、`pg_cancel_backend`/`pg_terminate_backend`、`pg_stat_database` 指标、`pg_settings`、表与索引大小、`pg_stat_statements` 可用时的慢查询）；Mongo（`currentOp`/`killOp`、`serverStatus` 指标、`getParameter`、集合大小、profiler 慢查询）；Redis（`CLIENT LIST`/`CLIENT KILL`、`INFO` 指标、`CONFIG GET`、大键扫描（SCAN + MEMORY USAGE，后台、可取消）、`SLOWLOG`）；ES（`_tasks` 与取消、`_cluster/health`+`_nodes/stats` 指标、集群设置、`_cat/indices` 大小排行、搜索慢日志设置提示）。状态曲线的指标名在驱动文档里列出，界面按返回的元数据通用绘制。
- 账号（`users` 能力）：PG 角色（登录、超级用户、继承、成员关系、库/模式/表/列/序列/函数权限、默认权限、一键只读角色）；Mongo 用户与角色（内置角色 + 自定义角色、按库授权、一键只读用户）；Redis ACL（用户、规则、键模式、频道、命令类别、一键只读用户 `+@read ~*`）；ES（启用了安全功能时）用户、角色、API Key（一键只读角色：`read`、`view_index_metadata`）。全部先生成预览语句/请求再执行。

## 8. 导入导出与备份

| 驱动 | 导出/导入（界面） | 备份方式（`methods`） | 还原校验 |
|---|---|---|---|
| postgres | 结果与表：CSV/TSV/JSON/Excel/SQL INSERT/Markdown；导入 CSV/TSV/Excel（`COPY FROM STDIN` 批量）；整库：自研 SQL 导出导入（Navicat PG 格式：模式、扩展、类型、序列、表、数据、约束、索引、视图、函数、触发器按依赖顺序） | `pg_dump`（官方客户端，按服务器主版本选 `pg_dump`/`psql`/`pg_restore`，plain 或 custom 格式）、`lemi`（自研） | 还原到校验连接上的临时库 `lemi_verify_<随机>`，逐表比对行数与内容哈希 |
| mongodb | 集合：JSON（Extended JSON 数组 / 每行一篇）、CSV（选字段）、导入同格式；整库：自研导出（每集合一份 NDJSON + 索引与选项清单，打成 `.lemimongo` 包，tar） | `mongodump`（官方 Database Tools，`--archive --gzip`）、`lemi`（自研） | 还原到临时库，逐集合比对文档数与 `_id` 排序后的内容哈希 |
| redis | 键：按模式导出为 Lemi 键包（每键 `DUMP` 序列化值 + TTL + 类型，NDJSON）、导出为命令文本（可读，`SET`/`HSET`…）、导入同格式（`RESTORE … REPLACE` 可选） | `lemi`（自研 DUMP/RESTORE，逐库 SCAN，带 TTL） | 还原到校验连接的空逻辑库（需在空间备份设置里指定 Redis 校验连接），比对键数与每键 `DUMP` 摘要 |
| elasticsearch | 索引：NDJSON（`_source` + `_id`）、CSV（选字段）、导入（`_bulk`，批大小可调）；整体：自研导出（映射、设置、别名、模板 + 每索引 NDJSON，用 PIT + `search_after` 一致读取） | `lemi`（自研） | 还原到校验连接上的 `lemi_verify_<随机>_<索引>`，比对文档数与 `_id` 排序后的 `_source` 哈希 |

- 官方工具分发沿用 spec §13 的做法并推广为「工具族」：`tools-mysql-*`（已有）、`tools-postgres-<主版本>`（从官方包提取 `pg_dump`、`pg_restore`、`psql` 与依赖库：Linux 取 PGDG 的 deb，macOS/Windows 取 EDB 二进制包）、`tools-mongo-<版本>`（官方 MongoDB Database Tools 归档，本身是静态 Go 程序）。清单 `internal/dumptools/manifest.json` 按工具族分节，下载校验 SHA-256，Docker 镜像预装。服务器主版本 → 客户端版本：PG 用不低于服务器主版本的 `pg_dump`（13–18 各一份，旧服务器用最老的可用版本）；Mongo Tools 一份通用。
- 自研导出器放在 `internal/sqldump`（PG，SQL 格式）与新的 `internal/datadump`（Mongo、Redis、ES 的包格式），与 MySQL 自研导出器一样要求逐字节/逐值往返一致，并有真实服务器测试（Docker：PostgreSQL 13–18、MongoDB 6/7/8、Redis 6/7/8 与 Valkey 8、Elasticsearch 7.17/8.x/9.x、OpenSearch 2.x）。
- 备份文件命名、压缩、加密、存储目标、保留、通知与 spec §12 相同；扩展名：PG plain `.sql`、custom `.pgdump`，Mongo `mongodump` 归档 `.archive`、自研 `.lemimongo`，Redis `.lemiredis`，ES `.lemies`。

## 9. AI 与 MCP

- 工具对所有驱动可用，名称不变，说明按连接的语言给出：`run_query`（只读，参数 `sql` 改名 `query`，`sql` 兼容）、`execute_sql`（写入，按档位确认，文本是该连接的语言）、`describe_tables`（非关系库返回 CollectionInfo 摘要与抽样字段）、`list_tables`（集合/键模式/索引）、`search_schema`、`explain_query`（PG `EXPLAIN (FORMAT JSON)`；Mongo `explain("executionStats")`；ES `_search?explain` 与 `profile`；Redis 不支持）、`create_chart`（任何能返回行的查询都可作图）。
- 系统提示里的环境块按连接列出语言与示例写法，避免模型对 Mongo 写 SQL。
- 审批卡片显示语言与命令原文；Redis 的危险命令、Mongo 的 `dropDatabase`、ES 的删除索引即使在「完全放开」档也一律确认。

## 10. 连接表单

- 每个驱动的 `Info.form` 给出全部字段（界面通用渲染）。网络类驱动都有 SSH 隧道与代理（spec §7.2）。
- PostgreSQL：主机、端口（5432）、用户名、密码、默认数据库（postgres）、显示全部数据库、SSL 模式（disable / allow / prefer / require / verify-ca / verify-full）+ CA/客户端证书/私钥、`application_name`（默认 Lemi）、搜索路径、会话时区、连接超时；兼容 PostgreSQL 12+ 及 CockroachDB/Greenplum/openGauss/KingbaseES 中 PG 协议兼容的部分（不保证全部功能，驱动文档说明）。
- MongoDB：连接方式（主机端口 / 连接串 `mongodb://`、`mongodb+srv://`）、副本集名、认证库、认证机制（SCRAM-SHA-1/256、X.509、无）、用户名、密码、TLS 与证书、读偏好、只读凭据（可选）、直连（directConnection）。SRV 解析与每个成员地址都经网络策略检查；经 SSH 隧道时只支持直连单节点或显式列出成员。
- Redis：模式（单机 / 哨兵 / 集群）、主机端口或节点列表、哨兵主节点名、用户名（ACL）、密码、逻辑库、TLS 与证书、只读凭据（可选）、键分隔符（默认 `:`）、扫描数量。兼容 Valkey、KeyDB、Dragonfly 的协议兼容部分。
- Elasticsearch：地址（一个或多个 `http(s)://主机:端口`）、认证（无 / 用户名密码 / API Key / Bearer）、TLS 与 CA 指纹/证书、只读凭据（可选）、兼容模式（Elasticsearch / OpenSearch，自动探测）、请求超时。经 SSH 隧道与代理时用 Lemi 的拨号器。

## 11. 网页版

- 对象树改用 `/nav`；控制台编辑器按 `query_language` 选 CodeMirror 语言（PG 方言、JavaScript 风格的 Mongo shell、Redis 命令、ES Dev Tools 格式），补全来自对应接口；结果区支持「表格 / JSON / 树」切换；表格支持 `$json`/`$ext`/`$none`；新增标签：Redis 键视图、集合/索引结构页（索引、校验规则、映射）；监控与账号页按驱动返回的元数据通用渲染，驱动特有面板放在 `src/drivers/<id>/`。
