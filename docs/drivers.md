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
      "ref": {"catalog": "", "db": "app", "table": "users", "type": "table"},  // 打开标签、调用其他接口时用的定位
      "group": "",                         // 分组文件夹的类别（tables、views、collections…），界面按它取本地化名称（驱动在 Info.NavGroups 里声明全部可能的分组）
      "system": false,                     // 系统库 / 系统对象（淡色显示）
      "size_bytes": 3565158,               // 大小（界面可按本地习惯重新格式化 detail）
      "count": 0,                          // 文件夹下的对象数
      "children": []                       // 可选：已经取到的下一层（有它时界面不再为这一层发请求）
    }
  ],
  "next_cursor": ""                        // Redis 键、超大库的分页；空表示没有更多
}
```

- `ref.table` 一律是对象名（表、视图、例程、触发器、集合、键、索引…）；库、文件夹节点为空。`ref.type` 与 kind 相同（Redis 键为键类型）。
- 展开一个节点时，界面把它的 `path` 与 `ref.catalog` 原样传回（`catalog` 决定用哪一组连接池）。
- 关系库的库节点下是分组文件夹（`group` 为 tables / views / procedures / functions / triggers / events，只列有对象的分组，带 `children` 与 `count`，一次取完一个库）；直接请求 `path=[库, 分组]` 返回该分组的对象。
- 分组文件夹的名称由界面按 `group` 取文案：tables、views、procedures、functions、triggers、events 在 `explorer.<分组>`，其余在 `explorer.group.<分组>`（网页版 `lib/nav.ts` 的 `groupKey`，客户端同一规则、同一份文案）；没有文案时显示服务端给的 `name`。每个驱动在 `Info.NavGroups`（`GET /drivers` 的 `nav_groups`）里声明对象树可能出现的全部分组，测试（`internal/app` 的 `TestNavGroupStrings`）检查它们在中英文文案里都有。目前：MySQL / SQLite 为关系库的六个；PostgreSQL 为 tables、views、matviews、functions、procedures、sequences、types、triggers、extensions；MongoDB 为 collections、views、gridfs、system（系统集合）；Elasticsearch 为 indexes、datastreams、aliases、templates；Redis 按键前缀分的文件夹没有 `group`。
- `kind` 取值：`catalog`、`database`（第二级，含 PG 模式）、`folder`（分组：表、视图、函数…，Redis 键前缀文件夹）、`table`、`view`、`matview`、`partition`、`procedure`、`function`、`trigger`、`event`、`sequence`、`type`、`extension`、`collection`、`gridfs`、`index`（ES 索引）、`datastream`、`alias`、`template`、`key`、`column`、`user`、`role`。
- `actions` 词表（界面按词表显示右键菜单与双击动作，未知词忽略）：`data`、`console`、`design`、`ddl`、`erd`、`export`、`import`、`dump`、`run_sql_file`、`backup`、`monitor`、`users`、`truncate`、`drop`、`rename`、`copy_name`、`refresh`、`new_table`、`new_collection`、`new_key`、`new_index`、`indexes`、`mapping`、`settings`、`ttl`、`delete_keys`、`flush`、`stats`、`create_database`、`drop_database`。危险动作（drop/truncate/flush/delete_keys）由界面二次确认（输入对象名），并由服务端按权限与只读校验。
- 根层（`path=[]`）：关系库返回库（PG 返回模式；若连接设置了「显示全部数据库」，PG 根层返回 catalog 节点）；Mongo 返回数据库；Redis 返回有键的逻辑库（`db0 · 1,204 键`）；ES 返回索引分组文件夹（索引 / 数据流 / 别名 / 模板）。
- `filter`：名称过滤（Redis 为键模式 `user:*`，走 SCAN MATCH）。`limit` 默认 500；Redis 每层默认 SCAN 1000 个键再按 `:` 聚合成文件夹，超过时给 `next_cursor`。
- MySQL/SQLite 用适配器从现有 `Databases`/`Objects` 生成，输出与旧树一致（连接设置了默认库时根层只显示它）。原 `/databases`、`/objects`、`/ddl` 只对关系库，非关系库返回 400。
- 对象树上的管理动作（非关系库）：`POST /connections/{cid}/actions {action, catalog?, db, table, params?, execute?}`，先 `execute=false` 返回预览 `{statements, atomic, warnings, count?}`，确认后 `execute=true` 执行，另返回 `{applied, failed_at, error?}`；执行要写权限（只读连接拒绝），每一步记审计（`object.<动作>`）。参数约定见 §12.8。

## 4. 查询会话（控制台）

- 现有会话接口（`POST /connections/{cid}/sessions`、`/sessions/{sid}/execute`、`fetch`、`cancel`、`use`、`explain`、`state`）对所有驱动通用。请求体 `sql` 字段改名为 `text`（`sql` 继续接受），内容是该驱动的查询语言。会话开在 `catalog`/`db` 上：`POST /sessions {db?, catalog?, read_only?}` 返回 `{id, read_only, dialect, language, model, catalog, database}`（`dialect` 只有关系库有，`catalog` 为空表示默认数据库）。
- 新增 `GET /sessions/{sid}/document?row=<从 0 起的行号>` → `{document}`：当前结果集第 row 行的整篇文档（会话实现 `driver.DocumentSession` 时可用）。
- 语句的分类结果有 `forbidden` 时一律不执行；非关系库的只读会话由主干按分类拒绝写命令，驱动自己也要拒绝（§12.5）。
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
- 这些仍走 `/data/query` 与 `/data/apply`：非关系库的 `/data/query` 返回 `{result: {columns, rows, has_more, cursor, editable, model}, key_info?: {type, ttl, encoding, memory, length, extra}}`（关系库仍是 `{result, table}`）；`/data/apply` 的变更 `op` 扩展为 Redis 语义（`set`、`hset`、`hdel`、`lset`、`lpush`、`rpush`、`lrem`、`sadd`、`srem`、`zadd`、`zrem`、`xadd`、`xdel`、`expire`、`persist`、`rename`、`json_set`），扩展参数放在变更的 `args` 里，dry_run 返回将执行的命令文本。非关系库的 `/data/apply` 返回 `{statements, applied, failed_at, error?, atomic, inserted_keys?}`，`atomic=false` 表示不在同一事务里。
- 新建键、按模式批量删除（SCAN + UNLINK，先预览数量）、复制键名、改名、改 TTL 都在对象树右键菜单里。

## 6. 语句切分与分类（每种语言一套）

| 语言 | 切分 | 只读（`ReadOnlyOK`） | 写 / DDL / 管理 / 危险 |
|---|---|---|---|
| `sql:postgres` | spec §8.4 的规则 + `$tag$…$tag$` 美元引号、`E'…'` 转义字符串、`::` 不是注释、嵌套块注释 | SELECT、WITH（不含写 CTE）、TABLE、VALUES、SHOW、EXPLAIN（不含 ANALYZE 写语句）、SET（会话级）、`\d` 类元命令不支持 | INSERT/UPDATE/DELETE/MERGE/COPY FROM → 写；CREATE/ALTER/DROP/TRUNCATE/COMMENT/GRANT/REVOKE → DDL；VACUUM/ANALYZE/REINDEX/CLUSTER/CHECKPOINT/LISTEN/NOTIFY/`pg_terminate_backend` → 管理；`COPY … TO/FROM PROGRAM`、`lo_import/lo_export`、`pg_read_file`、`dblink`、`CREATE EXTENSION`、`ALTER SYSTEM` 一律禁止 |
| `mongo` | 按 shell 语句：顶层的 `;` 或换行分隔的完整表达式（括号、字符串、正则、模板字符串配平） | `db.c.find/findOne/aggregate`（不含 `$out`/`$merge`）、`countDocuments`、`estimatedDocumentCount`、`distinct`、`getIndexes`、`stats`、`db.getCollectionNames()`、`show dbs/collections`、`db.runCommand` 里的只读命令白名单（`ping`、`buildInfo`、`serverStatus`、`listCollections`、`dbStats`、`collStats`、`explain` 等） | insert*/update*/replace*/delete*/findOneAndX/bulkWrite → 写；createCollection/createIndex/dropIndex/drop/renameCollection/collMod → DDL；createUser/grantRoles…/killOp/compact → 管理；`db.dropDatabase()`、`$where`、`mapReduce` 的 JS、`eval` → 危险或禁止 |
| `redis` | 按行（一行一条命令，支持引号与转义，`\` 续行） | 命令表里 `readonly` 标志的命令（GET、HGETALL、SCAN、TYPE、TTL、INFO、XRANGE…） | 其余为写；`FLUSHALL`/`FLUSHDB`/`KEYS`（大库）/`DEBUG`/`SHUTDOWN`/`CONFIG SET`/`MODULE`/`SCRIPT`/`EVAL`/`FUNCTION`/`MONITOR`/`SUBSCRIBE`/`CLIENT KILL`/`MIGRATE`/`REPLICAOF` 标危险或禁止（见驱动文档） |
| `es` | Kibana Dev Tools 格式：`方法 路径` 一行 + 可选 JSON 体（直到下一个以方法开头的行），`#` 与 `//` 注释 | GET、`POST _search`/`_count`/`_msearch`/`_mget`/`_field_caps`/`_sql`（只读 SQL）/`_validate`/`_explain`、`_cat/*`、`_cluster/health|stats|state`、`_nodes/*` | PUT/POST 文档与 `_bulk`/`_update_by_query`/`_delete_by_query` → 写；创建/删除索引、映射、设置、别名、模板 → DDL；`_cluster/settings` PUT、`_snapshot`、`_security/*` 写操作、`_shutdown`、`_reindex` 远程源 → 管理或禁止 |

- 分类结果统一用 `sqlclass.Info`（种类、关键字、是否返回行、危险标记、引用的对象、`forbidden` 一律禁止的原因、`confirm` 任何档位都要确认的原因），AI 档位、只读会话、审计都按它判断。语言分派入口是 `sqlclass.ClassifyLang(lang, text)` 与 `sqlsplit.SplitLang(lang, text)`，驱动用 `RegisterLanguage` 注册（§12.6）。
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

- 设计器（`POST /connections/{cid}/designer`）按 model：关系库沿用 `TableDesign`（PG 的 ALTER 生成要处理类型转换 `USING`、默认值、identity、注释、约束、索引并发创建可选）；Mongo 为「索引 + 校验规则 + 集合选项」；ES 为「新建索引（映射 + 设置 + 别名）/ 追加映射字段 / 改动态设置 / 别名」；Redis 无设计器。全部先返回预览（SQL 或命令文本），确认后执行。非关系库请求体为 `{catalog?, db, table（空 = 新建）, spec（驱动自己的 JSON，写在 docs/drivers/<驱动>.md）, execute}`，返回与 `/actions` 相同的预览 / 执行结构。
- 监控：`GET /connections/{cid}/monitor` 返回 `{generic, sections}`（MySQL / SQLite 为 `generic=false`，界面用专门页面；其他驱动返回分区元数据，§12.9），`GET /connections/{cid}/monitor/{what}` 取一个分区（what = processes / status / variables / sizes / slow 或驱动自定义），返回 `{data: {columns?, rows?, values?}, at, generic: true}`；对一行的动作（取消、断开）`POST /monitor/action {section, action, id}`，只限连接管理者。按驱动实现，返回通用表格 `{columns, rows}` 或指标：PG（`pg_stat_activity`、`pg_cancel_backend`/`pg_terminate_backend`、`pg_stat_database` 指标、`pg_settings`、表与索引大小、`pg_stat_statements` 可用时的慢查询）；Mongo（`currentOp`/`killOp`、`serverStatus` 指标、`getParameter`、集合大小、profiler 慢查询）；Redis（`CLIENT LIST`/`CLIENT KILL`、`INFO` 指标、`CONFIG GET`、大键扫描（SCAN + MEMORY USAGE，后台、可取消）、`SLOWLOG`）；ES（`_tasks` 与取消、`_cluster/health`+`_nodes/stats` 指标、集群设置、`_cat/indices` 大小排行、搜索慢日志设置提示）。状态曲线的指标名在驱动文档里列出，界面按返回的元数据通用绘制。
- 账号（`users` 能力）：MySQL 用专门页面（`/users`、`/users/sql`）；其他驱动用通用接口 `GET /connections/{cid}/accounts` → `{info: {title, columns, key, ops}, accounts}`、`GET /accounts/detail?key=<JSON>` → `{language, lines}`、`POST /accounts/plan {op, params, execute}`（先预览、口令打码，再执行），只限连接管理者，界面按 `info` 通用渲染（§12.9）。PG 角色（登录、超级用户、继承、成员关系、库/模式/表/列/序列/函数权限、默认权限、一键只读角色）；Mongo 用户与角色（内置角色 + 自定义角色、按库授权、一键只读用户）；Redis ACL（用户、规则、键模式、频道、命令类别、一键只读用户 `+@read ~*`）；ES（启用了安全功能时）用户、角色、API Key（一键只读角色：`read`、`view_index_metadata`）。全部先生成预览语句/请求再执行。

## 8. 导入导出与备份

| 驱动 | 导出/导入（界面） | 备份方式（`methods`） | 还原校验 |
|---|---|---|---|
| postgres | 结果与表：CSV/TSV/JSON/Excel/SQL INSERT/Markdown；导入 CSV/TSV/Excel（`COPY FROM STDIN` 批量）；整库：自研 SQL 导出导入（Navicat PG 格式：模式、扩展、类型、序列、表、数据、约束、索引、视图、函数、触发器按依赖顺序） | `pg_dump`（官方客户端，按服务器主版本选 `pg_dump`/`psql`/`pg_restore`，plain 或 custom 格式）、`lemi`（自研） | 还原到校验连接上的临时库 `lemi_verify_<随机>`，逐表比对行数与内容哈希 |
| mongodb | 集合：JSON（Extended JSON 数组 / 每行一篇）、CSV（选字段）、导入同格式；整库：自研导出（每集合一份 NDJSON + 索引与选项清单，打成 `.lemimongo` 包，tar） | `mongodump`（官方 Database Tools，`--archive --gzip`）、`lemi`（自研） | 还原到临时库，逐集合比对文档数与 `_id` 排序后的内容哈希 |
| redis | 键：按模式导出为 Lemi 键包（每键 `DUMP` 序列化值 + TTL + 类型，NDJSON）、导出为命令文本（可读，`SET`/`HSET`…）、导入同格式（`RESTORE … REPLACE` 可选） | `lemi`（自研 DUMP/RESTORE，逐库 SCAN，带 TTL） | 还原到校验连接的空逻辑库（需在空间备份设置里指定 Redis 校验连接），比对键数与每键 `DUMP` 摘要 |
| elasticsearch | 索引：NDJSON（`_source` + `_id`）、CSV（选字段）、导入（`_bulk`，批大小可调）；整体：自研导出（映射、设置、别名、模板 + 每索引 NDJSON，用 PIT + `search_after` 一致读取） | `lemi`（自研） | 还原到校验连接上的 `lemi_verify_<随机>_<索引>`，比对文档数与 `_id` 排序后的 `_source` 哈希 |

- 官方工具分发沿用 spec §13 的做法并推广为「工具族」（实例管理员在「设置 → 数据库工具」按族管理：下载、删除、指定服务器上已安装的程序，接口见 spec §23.2）：`tools-mysql-*`（已有）、`tools-postgres-<主版本>`（从官方包提取 `pg_dump`、`pg_restore`、`psql` 与依赖库：Linux 取 PGDG 的 deb，macOS/Windows 取 EDB 二进制包）、`tools-mongo-<版本>`（官方 MongoDB Database Tools 归档，本身是静态 Go 程序）。清单 `internal/dumptools/manifest.json` 按工具族分节，下载校验 SHA-256，Docker 镜像预装。服务器主版本 → 客户端版本：PG 用不低于服务器主版本的 `pg_dump`（13–18 各一份，旧服务器用最老的可用版本）；Mongo Tools 一份通用。
- 自研导出器放在 `internal/sqldump`（PG，SQL 格式）与新的 `internal/datadump`（Mongo、Redis、ES 的包格式），与 MySQL 自研导出器一样要求逐字节/逐值往返一致，并有真实服务器测试（Docker：PostgreSQL 13–18、MongoDB 6/7/8、Redis 6/7/8 与 Valkey 8、Elasticsearch 7.17/8.x/9.x、OpenSearch 2.x）。
- 备份文件命名、压缩、加密、存储目标、保留、通知与 spec §12 相同；扩展名：PG plain `.sql`、custom `.pgdump`，Mongo `mongodump` 归档 `.archive`、自研 `.lemimongo`，Redis `.lemiredis`，ES `.lemies`。扩展名、下载为原始格式的 Content-Type 由备份方式的 `MethodInfo` 声明（§12.10）。
- 还原校验连接：空间备份设置 `GET/PUT /workspaces/{ws}/backups/settings` 新增 `verify_connections: {驱动 ID: 连接 ID}`（MySQL 仍用 `verify_connection_id`）；必须是本空间同类型、非只读的连接，且该驱动的 Kit 声明需要校验连接。PUT 是部分更新（spec §23.1）：没给的字段保持原值，`verify_connections` 按驱动逐项合并，显式 null 或空串才清除；客户端改一个驱动时只发这一项，例如 `{verify_connections: {postgres: "<连接 ID>"}}`，清除发 `{verify_connections: {postgres: null}}`。`GET /backups/methods` 另返回 `select_databases`（计划能否选库）与 `verify_connection`（校验是否需要校验连接），每个方式另有 `ext`（产出文件扩展名）与 `restore_methods`（能用的还原方式 `{id, name, name_en, available, reason?, rename}`，按优先顺序；`rename` 表示还原时能否按映射改名，界面据此决定是否显示库名映射）。
- 导入导出接口（`POST /export`、`/import/preview`、`/import/run`）都接受 `catalog`；导出请求的查询文本字段为 `text`（`sql` 兼容）、文档库另有 `projection`；格式新增 `ndjson`（所有驱动）；非关系库不能导出 SQL INSERT。导入预览对非关系库另接受 `.json`（文档数组）、`.ndjson` / `.jsonl`，返回 `{import_id, format, docs, fields, sample: []}`，执行时 JSON 不需要列映射；文档库一般不能整体回滚，失败时报告已导入的数量。

## 9. AI 与 MCP

- 工具对所有驱动可用，名称不变，说明按连接的语言给出：`run_query`（只读，参数 `sql` 改名 `query`，`sql` 兼容；`execute_sql`、`explain_query`、`create_chart` 另接受 `query` 别名；都可以带 `catalog`）、`execute_sql`（写入，按档位确认，文本是该连接的语言）、`describe_tables`（非关系库返回 CollectionInfo 摘要与抽样字段）、`list_tables`（集合/键模式/索引）、`search_schema`、`explain_query`（PG `EXPLAIN (FORMAT JSON)`；Mongo `explain("executionStats")`；ES `_search?explain` 与 `profile`；Redis 不支持）、`create_chart`（任何能返回行的查询都可作图）。
- 系统提示里的环境块按连接列出语言与示例写法，避免模型对 Mongo 写 SQL。
- 审批卡片显示语言与命令原文（字段 `language`、`catalog`，命令原文仍在 `sql` 字段）；Redis 的危险命令、Mongo 的 `dropDatabase`、ES 的删除索引即使在「完全放开」档也一律确认：分类结果带 `confirm` 的命令每条都弹审批（没有「总是允许」的记忆键），MCP 与定时任务没有 Lemi 的审批界面，一律拒绝。
- `list_connections` 与系统提示的环境块列出每个连接的查询语言，非 SQL 语言附上驱动描述里的示例写法（`Info.console.example`）。

## 10. 连接表单

- 每个驱动的 `Info.form` 给出全部字段（界面通用渲染）。网络类驱动都有 SSH 隧道与代理（spec §7.2）。
- PostgreSQL：主机、端口（5432）、用户名、密码、默认数据库（postgres）、显示全部数据库、SSL 模式（disable / allow / prefer / require / verify-ca / verify-full）+ CA/客户端证书/私钥、`application_name`（默认 Lemi）、搜索路径、会话时区、连接超时；兼容 PostgreSQL 12+ 及 CockroachDB/Greenplum/openGauss/KingbaseES 中 PG 协议兼容的部分（不保证全部功能，驱动文档说明）。
- MongoDB：连接方式（主机端口 / 连接串 `mongodb://`、`mongodb+srv://`）、副本集名、认证库、认证机制（SCRAM-SHA-1/256、X.509、无）、用户名、密码、TLS 与证书、读偏好、只读凭据（可选）、直连（directConnection）。SRV 解析与每个成员地址都经网络策略检查；经 SSH 隧道时只支持直连单节点或显式列出成员。
- Redis：模式（单机 / 哨兵 / 集群）、主机端口或节点列表、哨兵主节点名、用户名（ACL）、密码、逻辑库、TLS 与证书、只读凭据（可选）、键分隔符（默认 `:`）、扫描数量。兼容 Valkey、KeyDB、Dragonfly 的协议兼容部分。
- Elasticsearch：地址（一个或多个 `http(s)://主机:端口`）、认证（无 / 用户名密码 / API Key / Bearer）、TLS 与 CA 指纹/证书、只读凭据（可选）、兼容模式（Elasticsearch / OpenSearch，自动探测）、请求超时。经 SSH 隧道与代理时用 Lemi 的拨号器。

## 11. 网页版

- 对象树改用 `/nav`；控制台编辑器按 `query_language` 选 CodeMirror 语言（PG 方言、JavaScript 风格的 Mongo shell、Redis 命令、ES Dev Tools 格式），补全来自对应接口；结果区支持「表格 / JSON / 树」切换；表格支持 `$json`/`$ext`/`$none`；新增标签：Redis 键视图、集合/索引结构页（索引、校验规则、映射）；监控与账号页按驱动返回的元数据通用渲染，驱动特有面板放在 `src/drivers/<id>/`。
- 查询语言在 `src/drivers/<驱动 id>/index.ts` 用 `registerLanguage(lang, spec)` 登记（`src/drivers/registry.ts`），spec：`extension(schema?)`（CodeMirror 语言扩展，schema 为补全接口的结构快照）、`split(text)` 与 `statementAt(text, cursor)`（偏移为 UTF-16 下标，规则与服务端同一语言的切分一致）、可选 `format`（可异步，没有时不显示格式化按钮）、`example`、`sql`（SQL 语言才做生产库危险语句确认）、可选 `browseTemplate(table, filter)`（表格页「在控制台打开」的查询）。没有登记的语言按纯文本、整段一条处理。mysql、sqlite、postgres 已登记完整实现，mongodb、redis、elasticsearch 只有注册点（简单切分、无高亮补全），由各驱动负责人补全。


### 11.1 前端驱动登记（`lemi-console/src/drivers/`）

每个驱动一个目录 `src/drivers/<id>/index.ts`，在入口里登记两样东西，主界面按连接的驱动取用，没有登记的走通用实现：

- `registerLanguage(query_language, LanguageSpec)`：控制台与表格条件框用。字段：`extension(schema)`（CodeMirror 语言扩展与补全，schema 为补全快照）、`split` / `statementAt`（与服务端同一套切分用例）、`format?`、`example?`、`sql?`（是否 SQL 系，决定引号写法与 SQL 专属功能）、`danger?(stmt)`（返回非空说明时执行前一律弹确认，任何环境都弹，例如 dropDatabase、删除索引）、`browseTemplate?(table, filter)`（「浏览表」生成的查询）、`docView?`（结果区默认视图：table / json / tree）。
- `registerDriverUI(driverId, DriverUI)`：驱动专属界面。字段：`structure?`（结构标签组件，非关系库的索引 / 校验规则 / 映射页）、`menu?(ctx)`（对象树节点追加的右键菜单项）、`actions?`（覆盖 /nav 动作词表里某个动作的处理，例如 Redis 的 new_key 打开专用对话框）、`rowMenu?(ctx)`（表格行右键追加项，例如「编辑整篇文档」）、`actionFields?(action, node)`（/actions 对话框的字段，可带自己的文案键与 raw 原文传值）、`label?(node)`（对象树节点的显示名，例如 Redis 的库节点 `0` 显示为 `db0`；控制台库下拉、备份选库也按它显示）、`dataView?`（表格标签整个换成驱动的视图，例如 Redis 的键视图）、`monitorPanels?`（通用监控页里按分区 ID 换成驱动的面板，例如 Redis 的大键分析、慢日志）。

原生客户端三端对应的专属视图按同样的划分实现（结构页、对象树菜单、行菜单、动作字段），行为以网页版为准。

## 12. Go 接口（驱动施工依据）

本节是 `lemi-service/internal/driver` 等包里已经落地的接口，Mongo / Redis / ES（以及 PostgreSQL 的通用部分）照这里实现。代码注释与这里一致；有出入时以代码为准并回来改这里。完整的参考实现是只在测试里注册的内存文档驱动 `internal/driver/drivertest/memdoc`（navigate / query / edit / introspect / ddl / monitor / users 全套），它经 HTTP 的端到端测试在 `internal/conns/generic_test.go`，备份在 `internal/backup/methods_test.go`，智能体工具在 `internal/tools/generic_test.go`。

### 12.1 包与注册

| 注册 | 位置 | 说明 |
|---|---|---|
| `driver.Register(&Driver{})` | 驱动包 `internal/driver/<id>` 的 `init` | 驱动本身。装配在 `internal/app/mod_conns.go` 用空导入引入驱动包（新驱动加一行 `_ ".../driver/<id>"`） |
| `sqlsplit.RegisterLanguage(lang, fn)` | 驱动包 `init` | 语句切分（§12.6）。sql:mysql、sql:sqlite 内置 |
| `sqlclass.RegisterLanguage(lang, sqlclass.Language{...})` | 驱动包 `init` | 语句分类（§12.6） |
| `backup.RegisterKit(&backup.Kit{...})` | 驱动包或 `internal/datadump/<id>` 的 `init` | 备份方式（§12.10）。`backup` 依赖 `conns`、`driver`，驱动包可以导入 `backup`，反过来不行 |
| `dumptools.RegisterFamily(&dumptools.Family{...})` | 可选 | 调整内置工具族（postgres、mongo）的程序清单与版本选择（§12.10） |
| 前端 `registerLanguage(lang, spec)` | `lemi-console/src/drivers/<id>/index.ts` | 控制台编辑器语言（§11） |

语言名就是 `Info.QueryLanguage`：`sql:mysql`、`sql:sqlite`、`sql:postgres`、`mongo`、`redis`、`es`。SQL 方言的切分与分类放在 `sqlsplit` / `sqlclass` 包里时不必注册：没有注册的 `sql:<方言>` 自动交给 `Split(text, Dialect(方言))` 与 `Classify(stmt, 方言)`。

### 12.2 Driver、Info 与连接

```go
type Driver interface {
    Info() Info
    Open(ctx context.Context, cfg *ConnConfig) (Conn, error)
}
type Conn interface {                                  // 一组连接池（一个 PoolKey 一个）
    Ping(ctx context.Context) error
    Server(ctx context.Context) (ServerInfo, error)    // {product, version, extra}
    Close() error
}
```

`Info` 字段（主干一律用 `driver.Describe(d)` 取补全了默认值的版本：Model 与 Category 互补，Console.Language 取 QueryLanguage，Levels 按模型给默认叫法，Methods、Capabilities 不为 null）：

| 字段 | 说明 |
|---|---|
| `ID`、`Name` | 驱动 ID 与显示名 |
| `Model` | `relational` / `document` / `keyvalue` / `search`（`ModelXxx` 常量），决定主干走 SQL 路径还是通用路径 |
| `Category` | 旧字段，与 Model 相同 |
| `QueryLanguage` | 见 §12.1 |
| `Levels`、`LevelsEN` | `{catalog, db, table}` 各层叫法；`Levels.Catalog` 非空表示有 catalog 层（`Info.HasCatalogs()`），只有 PostgreSQL |
| `Console` | `{language, split, explain, transactions, example}`：界面据此显示执行计划与事务按钮；`example` 用作编辑器占位与 AI 环境块里的写法示例 |
| `EditKeyHint` | 可编辑所需键的说明（「主键或非空唯一键」「_id」） |
| `Methods` | 备份方式 ID，必须与注册的 Kit 一致（有测试检查） |
| `NavGroups` | 对象树可能出现的分组文件夹类别（`NavNode.Group`，§3），按显示顺序；每个都要有中英文文案（`explorer.group.<分组>`，关系库旧有的六个在 `explorer.<分组>`，有测试检查）。没有分组文件夹的驱动不填 |
| `Form` | 连接表单字段（`FormField`：key、label、type、group、required、secret、default、options、show_if）。`secret` 字段加密保存、只写不读；只读凭据（Mongo 用户、Redis ACL 用户、ES API Key）也是表单字段 |
| `Capabilities` | `navigate`、`introspect`、`query`、`edit`、`ddl`、`dump`、`backup`、`monitor`、`users`、`readonly`：界面与智能体据此显示功能 |
| `DefaultPort`、`FileBased` | 默认端口；文件型驱动（SQLite） |

`ConnConfig`（密钥已解密）：

| 字段 | 说明 |
|---|---|
| `Params` | 表单参数（用 `Str` / `Int` / `Bool` 取值） |
| `Dialer` | 网络拨号器（经网络策略、代理、SSH 隧道）。驱动实现 `NetworkDriver.HostPort(params)` 才会有它，连接表单也才出现 SSH 隧道与代理设置。所有出站连接（含 SRV 解析出的成员、集群节点）都必须经它拨号 |
| `ReadOnly` | 连接设为只读（对所有人） |
| `Catalog` | 只有 PostgreSQL 用：要连的数据库，空 = 连接设置里的默认库 |
| `ReadOnlyPool` | 这组池只给只读会话用：驱动应改用只读凭据登录 |

可选的驱动接口：

```go
type NetworkDriver  interface { HostPort(params map[string]any) (string, int) }      // 网络类驱动；地址变了旧密钥作废
type CatalogDriver  interface { DefaultCatalog(params map[string]any) string }       // 有 catalog 层：默认 catalog 的名字
type ReadOnlyPooler interface { SeparateReadOnlyPool(params map[string]any) bool }   // 填了只读凭据时只读会话单独建池
```

连接池：主干（`conns`）按 `PoolKey{连接, catalog, 只读池}` 每个键 `Open` 一次并缓存。没有 catalog 层的驱动忽略请求里的 catalog；有 catalog 层时空与默认 catalog 的名字归一为同一个池；只有驱动实现 `ReadOnlyPooler` 且返回 true 时只读会话（含表格浏览）才单独建池（关系库在会话层强制只读，不需要）。空闲 10 分钟、连接配置变化、删除连接、`Invalidate` 时关闭该连接的全部池。`Conn` 必须能被多个 goroutine 同时使用，`Close` 要释放全部资源（客户端、后台协程）。

### 12.3 能力与接口对照

关系库（实现 `SQLConn`）走通用 SQL 会话引擎、`TableInfo`、SQL 变更集，不需要实现右列；非关系库按能力实现右列的接口，`Conn` 上没有的接口对应的 HTTP 接口返回 400「不支持」。

| 能力 | 关系库 | 非关系库 |
|---|---|---|
| navigate | `Navigator`（只实现 `SQLConn` 时主干用 `NavigateSQL` 适配） | `Navigator` |
| query | `SQLConn` + `SessionHooks`（通用 SQL 会话引擎 `*Session`） | `QueryConn` → `QuerySession`；可选 `Explainer`、`DocumentSession` |
| introspect | `SQLConn.Databases / Objects / Table / DDL`；补全由主干查 | `StructureReader`（CollectionInfo）、`Completer` |
| edit | 主干生成 SQL 变更集（spec §9） | `DataBrowser`、`DataEditor`、`CellReader` |
| ddl | `SQLConn.AlterSQL`（TableDesign） | `Designer`、`ObjectAdmin` |
| monitor | `Monitor`（MySQL / SQLite 专门页面）；PostgreSQL 用通用的 `MonitorProvider` | `MonitorProvider` |
| users | `UserAdmin`（MySQL 专门页面）；PostgreSQL 用通用的 `AccountAdmin` | `AccountAdmin` |
| backup | `backup.Kit`（§12.10） | 同左 |
| dump | `internal/sqldump` | `internal/datadump`（由各驱动负责人建） |

### 12.4 对象树（navigate）

```go
type Navigator interface {
    Navigate(ctx context.Context, req NavRequest) (*NavResult, error)
}
type NavRequest struct { Path []string; Catalog, Cursor, Filter string; Limit int }
type NavResult  struct { Nodes []NavNode; NextCursor string }
```

- `NavNode` 字段见 §3。`Key` 用 `driver.NavKey(path...)` 生成（各段转义 `/` 与 `%`）；`Path` 由驱动自己定义，主干与界面原样传回；`Ref` 是给其他接口用的定位（`DB` 第二级、`Table` 对象名、`Catalog`）。
- 根层（`Path` 为空）的约定见 §3。智能体的 `list_databases` 取根层 `kind=database` 的节点（ES 固定为 `_`），`list_tables` 请求 `Path=[库]` 并再展开一层文件夹，所以 ES 的 `Path=["_"]` 要返回与根层相同的分组文件夹。
- 有 `Children` 时界面直接显示、不再请求这一层；`Limit`（0 = 驱动默认 500）与 `Cursor` / `NextCursor` 做分页（游标格式由驱动定义，可以是 SCAN 游标或偏移）；`Filter` 是名称过滤（Redis 为键模式，走 SCAN MATCH）。
- 路径不存在返回 `driver.ErrNotFound`（主干转成 404）。
- `Actions` 与 `Open` 用 §3 的动作词表（常量 `driver.ActXxx`），只列这个节点真能做的动作；权限与只读由主干和界面按用户再过滤。`DangerousActions` 里的动作界面要求输入对象名确认。

### 12.5 查询会话（query）

```go
type QueryConn interface {
    Conn
    OpenSession(ctx context.Context, id string, o SessionOptions) (QuerySession, error)  // o：ReadOnly、Database、Timeout（秒）、Catalog
}
type QuerySession interface {
    Exec(ctx context.Context, stmt string, args []any, firstBatch int) (*Result, error)
    Fetch(ctx context.Context, n int) ([][]any, bool, error)
    Cancel(ctx context.Context) error
    Running() bool
    InTx() bool
    Database(ctx context.Context) string
    Use(ctx context.Context, db string) error
    Options() SessionOptions
    LastActivity() time.Time
    SetCellLimit(n int)
    Close()
}
type Explainer       interface { Explain(ctx context.Context, stmt string) (format string, res *Result, err error) }  // format：json | table
type DocumentSession interface { Document(ctx context.Context, row int) (any, error) }
```

- `Exec` 只执行一条语句：主干已经按语言切分、分类，拦下了 `Forbidden` 的语句，并在只读会话里按分类拒绝了写命令；驱动在只读会话里**也要**拒绝写命令（返回 `driver.ErrReadOnly`），优先用只读凭据，不能只靠主干的分类。忙时返回 `driver.ErrBusy`；超时用 `Options().Timeout`。
- 结果：`Kind` 为 `rows`（`Columns` + 首批 `firstBatch` 行，游标留在会话里供 `Fetch`，`HasMore` 表示可能还有）、`exec`（`Affected`）、`doc`（`Doc` 为任意 JSON）、`text`（`Text`）。文档结果设 `Model = "document"`，列 = 本批文档顶层字段的并集（`_id` 在前，其余按首次出现顺序），续取的行按首批的列对齐（之后才出现的字段在 `Document` 里看得到）；能回写时给 `Editable{OK, Database, Table, Key}`，`Key` 为键字段（`_id`）。`Statement`、`Class` 可以不填，主干会补。
- 单元格编码（`driver/cell.go`）：字符串、数值的文本形式（防精度丢失）、`nil`、`BinValue`、`TruncValue`，以及 `JSONValue{V}`（`EncodeJSON(v, limit)`，超过上限变 `$trunc`）、`ExtValue{Type, V}`（`EncodeExt`，类型常量 `ExtObjectID` 等）、`None`（文档没有这个字段）。建议：BSON 的数值类型用 `$ext`（Int32 / Int64 / Double / Decimal128，编辑时类型不变），布尔、子文档、数组用 `$json`。单元格超过 `SetCellLimit` 设的上限（0 = 64 KB）截断。
- `Cancel` 可以在另一个 goroutine 调用；`Close` 回滚未提交的事务、释放连接，可重复调用。会话空闲 30 分钟、浏览器断开、连接配置变化时主干调用 `Close`。
- 审计、查询历史、AI 档位与审批由主干做，驱动不写审计。

### 12.6 语句切分与分类（按语言）

```go
// sqlsplit
type LangSplitter func(text string) []Statement   // Statement{Text, StartLine, StartOffset, EndOffset, Terminated}
func RegisterLanguage(lang string, fn LangSplitter)
func SplitLang(lang, text string) []Statement
func Lines(text, comment string) []Statement        // 按行切分的现成实现：引号内换行不切、行尾反斜杠续行、注释行
func Whole(text string) []Statement                 // 整段一条
// sqlclass
type Language struct {
    Classify func(stmt string) Info
    CTENames func(stmt string) []string             // 可空：语句里定义的临时名字（SQL 的 WITH）
}
func RegisterLanguage(lang string, l Language)
func ClassifyLang(lang, stmt string) Info
```

- `Statement.Text` 不含分隔符与前后的注释空白，`原文[StartOffset:EndOffset] == Text`（字节偏移）；前端同一语言的切分规则要与这里一致。
- `Info` 的要求：只读 → `Read`（返回数据时 `ReturnsRows=true`，`run_query` 只接受这种），写数据 → `DML`，改结构 → `DDL`，管理 → `Admin`，事务控制 → `Tx`，切换库 → `Session` 且 `Keyword="USE"`（只读会话里放行，智能体按白名单检查目标库）；拿不准一律 `Other`（按写处理）。`Keyword` 为主命令大写。`Tables` 为引用的对象（`Database` 空 = 当前库；Mongo 取 `db.<集合>`、`$lookup.from`、`$unionWith`，Redis 取命令的键参数，ES 取路径里的索引表达式），解析不完整时 `TablesComplete=false`（有 AI 白名单时拒绝执行）。`Dangerous` 为醒目提示；`Forbidden` 非空表示 Lemi 一律不执行（读写服务器文件、执行任意脚本、`SHUTDOWN` 等）；`Confirm` 非空表示任何档位都要逐条确认（`FLUSHALL`、`dropDatabase`、删除索引）。
- 没有注册的非 SQL 语言按「无法判断」处理（整段一条、`Other`、`TablesComplete=false`），所以新驱动必须注册。
- AI 白名单的写法按 Model 解释（`conns.Allow`，见 §2）：关系库没有 catalog 层时沿用 `path.Match`；PG 三段式；Mongo 按第一个点拆；Redis 键模式区分大小写、`*` 可跨越 `/` 与 `.`；ES 为 `_.索引模式` 或直接写索引模式。驱动给出的 `TableRef` 就按这些规则比对。

### 12.7 表格浏览与编辑（edit）

```go
type DataBrowser interface {
    BrowseData(ctx context.Context, q DataRequest) (*DataPage, error)   // DataPage{Result *Result, KeyInfo *KeyInfo}
    CountData(ctx context.Context, q DataRequest) (int64, error)
}
type DataEditor interface { ApplyData(ctx context.Context, req DataApply) (*DataApplyResult, error) }
type CellReader interface { ReadCell(ctx context.Context, req CellRequest) (value any, col Column, err error) }
type Completer  interface { Completion(ctx context.Context, catalog, db string) (map[string][]string, error) }
```

- `DataRequest{Catalog, Database, Table, Where, OrderBy, Projection, Limit, Offset, Cursor, CellLimit}`，`Where` / `OrderBy` 的写法见 §5，条件写错返回给用户看的错误。`BrowseData` 只读（主干用只读池调用），按 `Limit` 返回一页，能续取时给 `Result.Cursor`（有 `Cursor` 时忽略 `Offset`）；`Result.Editable` 说明能否编辑（主干再按用户权限关掉）；Redis 打开一个键时另给 `KeyInfo`。
- `DataChange{Op, Key, Set, Old, Values, Args, Raw}`：值是前端的单元格编码，用 `driver.DecodeWire(v)` 解析成 `nil` / `string` / `bool` / `[]byte` / `JSONValue` / `ExtValue` / `NoneValue`（删字段）/ `DefaultValue`；导入时非字符串的值以 `{"$json": 值}` 传入，Mongo 按 Extended JSON relaxed 解释（`$oid`、`$date`…）。这些 map 是解码后的值，嵌套对象的字段顺序已经丢了；`Raw` 是前端提交的这处修改的原始 JSON（经 `/data/apply` 提交时才有，导入等内部调用为空），要按提交时的字段顺序写入的驱动从这里保序解析（Redis 的 JSON 文档与 Stream 消息字段）。
- `ApplyData`：`update` 必须做乐观并发（键 + `Old` 里的字段等值匹配，`matchedCount != 1` 报「该行已被别人修改或删除」；ES 用 `if_seq_no` / `if_primary_term`）。能用事务时整体在一个事务里执行并设 `Atomic=true`，失败整体回滚、`Applied=0`；不能时逐条执行，`Applied` 为已执行的条数、`FailedAt` 为失败的那一条。`DryRun` 只生成 `Statements`（每处修改一条命令文本，敏感值打码），不写任何东西。`InsertedKeys` 为新增文档的键（单元格编码）。权限、只读连接、审计（每条已执行的与失败的命令）由主干处理。
- `CellReader` 取被截断的值（主干传 16 MB 上限）；没有这个字段返回 `None`，行不存在返回 `ErrNotFound`。
- `Completer` 给编辑器补全：集合 / 索引 → 字段（Mongo 抽样，ES 取映射，Redis 可给常用键前缀）。

### 12.8 结构、设计器与对象管理动作（introspect / ddl）

```go
type StructureReader interface { Collection(ctx context.Context, catalog, db, name string) (*CollectionInfo, error) }
type Designer        interface { PlanDesign(ctx context.Context, req DesignRequest) (*Plan, error) }  // DesignRequest{Catalog, Database, Table, Spec json.RawMessage}
type ObjectAdmin     interface { PlanAction(ctx context.Context, req ActionRequest) (*Plan, error) }  // ActionRequest{Action, Catalog, Database, Table, Params}
type Plan     struct { Steps []PlanStep; Atomic bool; Count *int64; Warnings []string; Result any }  // Result：执行后只给执行者看一次的结果（新建 API Key 的密钥、reindex 任务 ID 等），不写审计
type PlanStep struct { Text string; Run func(ctx context.Context) error }
```

- `CollectionInfo` 字段见 §7；索引键用 `IndexKeys`（有序，JSON 为保持顺序的对象 `{"a": 1, "b": -1}`）；`Key` 为表格编辑用的键。对象不存在返回 `ErrNotFound`。
- 「先预览后执行」统一用 `Plan`：主干预览时只返回 `Steps[].Text`（敏感值打码），执行时按顺序调用 `Run`，每步记审计，遇错即停并报告执行到第几步。`Atomic=false` 时界面标出「不在同一事务里」；`Count` 是影响对象的数量（按模式删除键时匹配到的键数）；`Warnings` 在预览时展示。没有变化时返回空的 `Plan`。
- `/actions` 的参数（`Params`）约定，界面按它生成表单：`rename` → `new_name`；`new_table` / `new_collection` / `create_database` → `name`；`new_index` → `name` + `body`（JSON）；`new_key` → `name`、`type`、`value`、`ttl`；`ttl` → `ttl`（秒，-1 永不过期）；`delete_keys` → `pattern`（空 = 这个文件夹下的全部键）；`drop`、`truncate`、`flush`、`drop_database` 没有参数。不支持的动作返回 `driver.ErrUnsupported`。

### 12.9 通用监控与账号（monitor / users）

```go
type MonitorProvider interface {
    MonitorSections(ctx context.Context) ([]MonitorSection, error)
    MonitorData(ctx context.Context, section string, q map[string]string) (*MonitorData, error)
    MonitorAction(ctx context.Context, section, action, id string) error
}
type AccountAdmin interface {
    AccountsInfo(ctx context.Context) (*AccountsInfo, error)
    ListAccounts(ctx context.Context) ([]map[string]any, error)
    AccountDetail(ctx context.Context, key map[string]string) (*AccountDetail, error)
    PlanAccount(ctx context.Context, op string, params map[string]any) (*Plan, error)
}
```

- `MonitorSection{ID, Label, LabelEN, Kind, RefreshSec, Manage, RowKey, Actions, Metrics, Help, HelpEN}`：`Kind` 为 `table`（`MonitorData.Columns` + `Rows`，行动作用 `RowKey` 列的值作 id）、`kv`（`Values`）、`metrics`（`Values` 按 `Metrics` 取数，`Rate=true` 的计数器由界面按相邻两次取样算每秒速率，同一 `Chart` 的曲线画在一起，`Unit` 为 count / bytes / percent / ms / ops / bytes_rate）。含其他会话命令原文的分区设 `Manage=true`（只给连接管理者；`processes`、`slow` 两个 ID 主干也只给管理者）。主干只允许执行分区声明过的动作，并记审计。
- `AccountsInfo{Title, TitleEN, Columns, Key, Ops}`，`AccountOp{ID, Label, LabelEN, Scope: list|row, Danger, Fields}`（`Fields` 与连接表单同一种描述；row 操作由界面带上选中账号的键）。`PlanAccount` 的步骤文本里口令必须打码，执行时运行真实命令。只限连接管理者，执行时拒绝只读连接，每步记审计（`dbuser.<op>`）。

### 12.10 备份（backup）

```go
// internal/backup
type Kit struct {
    Driver           string
    Methods          []Method
    SelectDatabases  bool                                                                     // 计划能否选库
    Scope            func(ctx context.Context, env *Env, selected []string) ([]string, error) // nil = ["main"]
    Mapping          func(dbs []string, in map[string]string) (map[string]string, error)      // nil = 不支持改名
    Precheck         func(ctx context.Context, env *RestoreEnv) ([]PrecheckItem, error)
    VerifyConnection bool                                                                     // 校验需要同类型的校验连接
    MethodError      string
}
type Method interface {
    Info() MethodInfo                                        // {ID, Ext, PlainContentType}
    Available(ctx context.Context, env *Env) Availability    // {Available, Default, Reason, Warnings}
    Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error
    Restorers() []Restorer                                   // 按优先顺序：没指定时用第一个可用的
    Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error
}
type Restorer interface {
    ID() string
    Available(ctx context.Context, env *Env) (bool, string)
    Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error)
}
type RestorerNamer interface { Name() (zh, en string) }      // 可选：还原方式的显示名（/backups/methods 的 restore_methods）
type RestorerRenamer interface { CanRename() bool }           // 可选：还原时能否按映射改名（restore_methods 的 rename）
type PlanChecker interface { CheckPlan(env *Env) error }      // 可选：保存计划时检查（例如本平台根本没有客户端工具）
```

- `GET /backups/methods` 由 Kit 推出（spec §23.1）：每个方式的 `ext` 取 `MethodInfo.Ext`（没声明时 .sql），`restore_methods` 取 `Restorers()`（顺序、ID、在本平台是否可用与原因），名称取还原方式的 `Name()`；没实现 `RestorerNamer` 时 lemi 为「Lemi 自研导入器 / Lemi importer」，其他用 ID。`rename` 取 `backup.CanRename(kit, 还原方式)`：Kit 没有 `Mapping` 时一律为 false；否则看还原方式的 `CanRename()`，没实现时为 true。映射里有改名而还原方式不能改名时，预检给出 `method_error`、发起还原 400。新驱动的还原方式请实现 `Name()` 与 `CanRename()`（各驱动的声明由 `internal/app` 的 `TestRestoreRenameDeclarations` 对照契约检查）。

- 引擎负责计划与调度、同一连接同时只跑一个任务、压缩、加密、同时写多个存储目标、SHA-256、清单文件、保留策略、通知、审计、下载（`raw` 原样，`sql` 解密解压后按 `PlainContentType` 输出）、取消与超时。方式只负责产出与消费**原始数据流**：`Backup` 往 `w` 写，`Restore` / `Verify` 从 `src` 读（已解密解压）。
- 没有方式标记 `Default` 时，第一个可用的方式为默认。
- `Env`：`Conn`（连接配置）、`Server`（服务器信息）、`Databases`（备份范围或备份里的库）、`Progress`（`Phase`、`Table`、`Tables`、`Rows`、`AddRows`、`Statements`、`Total`）、`Warn(msg)`、`DataSource(ctx)` / `DataSourceAt(ctx, catalog)` / `SQL(ctx)`、`Params()`（解密后的参数，只能传给客户端工具的临时选项文件）、`Forward(ctx, host, port)`（给客户端工具开 127.0.0.1 随机端口转发，拨号经 SSH 隧道、代理与网络策略）、`Tools()`（`dumptools.Manager`）、`TmpDir(子目录)`。`RestoreEnv` 另有 `Run` 与 `Mapping`，`VerifyEnv` 另有 `Run`、`Manifest`、`Target`（校验连接）。
- `Produced{Tool, Databases []sqldump.DBManifest, HashAlgorithm, Warnings}`：`Databases` 是每个库的对象清单与每张表（集合、索引、逻辑库）的行数与内容哈希，还原校验按它比对。
- `Verify`：需要校验连接的驱动还原到 `env.Target` 上的临时对象（`lemi_verify_<随机>`，Redis 用空逻辑库），逐表比对行数与哈希，**结束时一定清理**（即使 ctx 已取消），清理结果写进 `res.TempDBDropped` / `TempDropErrors`，不一致写进 `res.Mismatches`。
- 文件名：`<连接名>-<库名|multi|all|main>-<UTC 时间><Ext>[.zst|.gz][.lemienc]`。
- 客户端工具族（`internal/dumptools`）：`ResolveFamily(ctx, family, product, serverVersion, autoInstall, progress)` 返回 `*FamilyTool{Family, Version, Dir, Programs}`（`Program(name)` 取路径）；另有 `AvailableFamily`、`InstallFamily`、`InstalledFamily`、`StatusFamily`、`RemoveFamily`。清单 `manifest.json` 的 `families.<族>.versions`（格式同顶层的 mysql 族），安装到 `<数据目录>/tools/<族>-<版本>/<平台>/`，Docker 预装在 `$LEMI_TOOLS_PREINSTALLED/<族>-<版本>/<平台>/`。postgres 族默认按「主版本不低于服务器的最老客户端」选（`PickMinAtLeastMajor`），mongo 族取最新。口令只经临时选项文件（0600，用完删除）传给工具，不进命令行与环境变量。实例管理员的工具管理接口（`/admin/dumptools`，spec §23.2）按族管理全部工具族：状态分节（`dumptools.Families()` 的顺序）、按族下载删除、按族指定服务器上已安装的程序。指定的程序经 `Manager.FamilyCustom`（mysql 族仍是 `Manager.Custom`）交给 `ResolveFamily` / `AvailableFamily` 优先使用，`FamilyTool.Source` 为 `custom`，`Manager.HasCustom(族)` 判断是否指定（指定了就别再按清单选版本）；`Family.Detect(ctx, 程序名, 路径)` 读取并确认指定程序的版本（postgres 要求输出里有 `(PostgreSQL)`，mongo 要求「<程序名> version: x.y.z」，没设时取 `--version` 输出里的第一个版本号）。

### 12.11 错误约定

- 返回给用户看的中文错误，不包含口令、连接串、令牌；数据库的原始错误可以原样带出（主干会再包一层）。
- `driver.ErrNotFound` → 404；`driver.ErrUnsupported` → 400「不支持」；`driver.ErrReadOnly` → 只读会话拒绝写；`driver.ErrBusy` → 会话正忙；`context.Canceled` / `DeadlineExceeded` → 已取消 / 超时。主干把其他错误包成 `meta_failed`、`query_failed`、`apply_failed`、`design_invalid`、`action_invalid`、`monitor_failed`、`users_failed` 等错误码。
- 不要 panic；收到 ctx 取消要尽快返回并释放服务器端的游标与查询（Mongo killCursors、ES 关闭 PIT 与 scroll）。

### 12.12 主干负责、驱动不用做的事

权限计算（空间角色、个人收紧、连接只读）、AI 档位与白名单、审批、审计与查询历史、结果上限（`MaxResultRows`、每单元格 64 KB）、只读会话的分类拦截、`Forbidden` 拦截、连接池生命周期、SSH 隧道与代理、网络策略、密钥加解密、导出格式（JSON / NDJSON / CSV / TSV / Markdown / Excel，按 `DataBrowser` 或会话结果分页读取）、导入批处理（每 500 篇一批调用 `ApplyData`）、备份的压缩加密与存储。驱动只实现本节的接口。

### 12.13 测试

- 每个驱动照 `internal/conns/generic_test.go` 写一份经 HTTP 的端到端测试，连真实服务器（Docker，镜像加 `docker.1panel.live/library/` 前缀；版本矩阵见 §8），覆盖对象树、控制台各种结果、表格浏览与编辑（含冲突、不在同一事务时的报告）、结构、补全、设计器与对象动作、监控与账号、只读凭据与只读会话、白名单写法；备份照 `internal/backup/methods_test.go` 跑备份、还原、校验并比对内容。
- 语言的切分与分类各有单元测试；前端同一语言的切分与服务端共用用例文件（同 `sqlsplit/testdata/cases.json` 的做法）。
