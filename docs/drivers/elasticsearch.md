# Elasticsearch / OpenSearch 驱动

本文是 `docs/drivers.md` 的驱动细则（§2–§12 的 ES 部分）。驱动 ID `elasticsearch`，数据模型 `search`，查询语言 `es`，同一个驱动同时连 Elasticsearch 与 OpenSearch。功能全部对标 MySQL：连接、对象树、Dev Tools 控制台、文档浏览与编辑、映射 / 设置 / 别名 / 模板管理、导入导出、监控、账号（开启安全功能时）、备份还原与还原校验、健康检查、AI 智能体与 MCP 工具。

代码位置：

| 部分 | 位置 |
|---|---|
| 驱动（连接、会话、对象树、表格、结构、设计器、监控、账号） | `lemi-service/internal/driver/elasticsearch` |
| `es` 语言的切分与分类（`sqlsplit` / `sqlclass` 注册） | 同上（`devtools.go`、`classify.go`），切分用例与前端共用 `testdata/devtools_cases.json` |
| 自研导出导入、备份方式 `lemi`（`.lemies`）、还原、还原校验 | `lemi-service/internal/datadump/elasticsearch` |
| 网页版（控制台语言、索引结构页、新建索引、文档编辑器、模板编辑） | `lemi-console/src/drivers/elasticsearch` |

只用 `net/http`，不引官方客户端。所有出站连接经 `cfg.Dialer`（网络策略、代理、SSH 隧道）。

## 1. 兼容性

| 服务器 | 支持程度 |
|---|---|
| Elasticsearch 8.x、9.x | 全部功能（本机实测 8.17、9.5；CI 跑 8.19、9.5） |
| Elasticsearch 7.17 | 全部功能（7.12–7.16 同样可用，未单独测试） |
| Elasticsearch 7.10–7.11 | 可用；没有 `_shard_doc`，深分页与导出改用 scroll |
| Elasticsearch 7.9 及以下 | 拒绝连接（没有 PIT、`_resolve/index`、数据流） |
| OpenSearch 2.x | 全部功能（安全插件的用户与角色；没有 API Key；本机实测 2.19.8）；2.4 以下没有 PIT，表格深分页不可用、导出用 scroll |
| OpenSearch 1.x / 3.x | 尽力兼容，未测试 |

ES 6.x 的类型（type）路径不支持；7.x 里旧索引的 `<索引>/<类型>/<id>` 按文档写入分类。

## 2. 连接表单（drivers.md §10）

| 键 | 标签 | 类型 | 分组 | 说明 |
|---|---|---|---|---|
| `hosts` | 地址 | textarea，必填 | basic | 一行一个（也接受逗号分隔）`http(s)://主机:端口[/路径前缀]`；省略协议按 `http`，省略端口按 9200。多个地址轮询、故障切换（§3.3） |
| `auth` | 认证方式 | select | basic | `basic` 用户名口令（默认）/ `api_key` / `bearer` / `none` |
| `username` | 用户名 | text | basic | `auth=basic` |
| `password` | 口令 | password，密钥 | basic | `auth=basic` |
| `api_key` | API Key | password，密钥 | basic | `auth=api_key`；Base64 编码形式（`POST _security/api_key` 返回的 `encoded`），也接受 `id:api_key` |
| `bearer_token` | Bearer 令牌 | password，密钥 | basic | `auth=bearer` |
| `ro_api_key` | 只读 API Key（可选） | password，密钥 | advanced | 填了就由只读会话、表格浏览、导出、智能体只读查询单独建池使用（`SeparateReadOnlyPool`） |
| `tls_mode` | 证书校验 | select | tls | `verify` 系统 CA 校验（默认）/ `ca` 自定义 CA / `fingerprint` CA 指纹 / `insecure` 不校验（不安全）。只对 https 地址生效 |
| `tls_ca` | CA 证书（PEM） | textarea | tls | `tls_mode=ca` |
| `tls_fingerprint` | CA 证书 SHA-256 指纹 | text | tls | `tls_mode=fingerprint`；ES 8 首次启动打印的 HTTP CA 指纹，大小写、冒号都可以 |
| `tls_server_name` | 证书主机名（可选） | text | tls | `tls_mode=verify|ca`；经 SSH 隧道或用 IP 连接时用它校验证书 |
| `tls_cert` / `tls_key` | 客户端证书 / 私钥（PEM，可选） | textarea（私钥为密钥） | tls | 双向 TLS |
| `distribution` | 兼容模式 | select | advanced | `auto` 自动探测（默认）/ `elasticsearch` / `opensearch` |
| `timeout` | 请求超时（秒） | number | advanced | 默认 60；对象树、表格、结构、设计器等请求用它；控制台语句用会话超时 |
| `show_hidden` | 显示隐藏与系统索引 | bool | advanced | 默认关：对象树与备份只看非隐藏索引（`expand_wildcards=open,closed`） |

- `HostPort` 返回规范化后的全部地址（逗号连接）与 0：地址改了口令、API Key、令牌全部作废（spec §5.3）。
- SSH 隧道与代理由主干的拨号器处理：每个地址的 `主机:端口` 都经同一条隧道 / 代理拨号；证书的主机名校验仍按地址里的主机名（或 `tls_server_name`）。

## 3. 连接、版本探测与 API 差异

### 3.1 打开与探测

`Open` 时请求 `GET /`（用主凭据），读 `version.number`、`version.distribution`（`opensearch` 即 OpenSearch）、`cluster_name`、`cluster_uuid`、`tagline`。兼容模式选了 `elasticsearch` / `opensearch` 时以它为准（探测结果不同时 `Server().Extra.warning` 提示）。探测失败：401 报「认证失败」；403（凭据有效但没有 `monitor` 权限，常见于只读 Key）时不报错，按 ES 8 的行为继续；只读池用主凭据探测，探测完再换成只读 Key。

`Server()` 返回 `{product: "Elasticsearch" | "OpenSearch", version, extra: {cluster_name, cluster_uuid, distribution, lucene_version, build_flavor, addresses, security}}`。`Ping` 为 `GET /`（403 也算连通且认证有效）。

### 3.2 按版本选用的 API

| 能力 | Elasticsearch | OpenSearch |
|---|---|---|
| PIT | `POST <索引>/_pit?keep_alive=` → `id`；`DELETE _pit {"id"}`（7.10+） | `POST <索引>/_search/point_in_time?keep_alive=` → `pit_id`；`DELETE _search/point_in_time {"pit_id": [...]}`（2.4+） |
| PIT 平局字段 | `_shard_doc`（7.12+；7.10–7.11 用 `_index` + `_id`） | 没有 `_shard_doc`（实测 2.19 报 No mapping found），表格深分页用 `_index` + `_id`，导出与备份用 scroll |
| 没有 PIT 时 | scroll（`scroll=5m`，`sort: ["_doc"]`，用完 `DELETE _search/scroll`） | 同左 |
| SQL | `POST _sql?format=json`（游标 `cursor`、`_sql/close`） | `POST _plugins/_sql`（JDBC 格式 `schema` + `datarows`，`_plugins/_sql/close`） |
| ES|QL | `POST _query`（8.11+） | 无 |
| 安全 | `_security/*`（用户、角色、API Key） | 安全插件 `_plugins/_security/api/*`（内部用户、角色、角色映射；没有 API Key） |
| 模板 | 组合式 `_index_template`、组件 `_component_template`、旧版 `_template` | 同左 |
| 数据流 | `_data_stream` | 同左 |

`_xpack/...` 旧路径（7.x）在分类时按新路径处理（`_xpack/security/...` 即 `_security/...`，`_xpack/sql` 即 `_sql`）；OpenSearch 的 `_opendistro/...` 同 `_plugins/...`。

### 3.3 HTTP 客户端

- `http.Transport.DialContext` = `cfg.Dialer.DialContext`；每个连接池一个 Transport（空闲连接上限 10）。
- 多地址：轮询选下一个存活的地址；拨号失败（请求没发出去）对任何请求都换下一个地址重试；请求已发出后的网络错误与 502/503/504 只对只读请求（GET/HEAD 与分类为只读的请求）重试，写请求不重试（防止重复写）。失败的地址 30 秒内不再选（全部失败时仍按顺序尝试）。不做节点嗅探（会绕过 SSH 隧道与网络策略）。
- 请求头：认证头、`Content-Type: application/json`（`_bulk`、`_msearch` 等为 `application/x-ndjson`）、`User-Agent: Lemi/<版本>`、`X-Opaque-Id: lemi-<会话>-<序号>`（任务列表里能看出来自哪个 Lemi 会话，取消时按它找任务）。控制台透传的请求不加 `Accept`（`_cat` 按服务器默认返回文本）。
- 响应体上限 256 MB（超过报错，提示缩小 `size` 或用 `_source` 过滤）。
- ES 返回的错误统一成 `[状态码] 类型: 原因`，再附上 `root_cause` 的第一条（不同时）；连接错误不带口令与完整地址里的用户信息。

## 4. 层级与对象树 `/nav`

- `db` 固定为 `_`，`table` 为对象名：索引、数据流、别名直接用名称；模板用带前缀的名称 `_index_template/<名>`、`_component_template/<名>`、`_template/<名>`（ES 的索引名不能以 `_` 开头也不能含 `/`，所以不会混淆）。
- 根层与 `path=["_"]` 返回同样的四个分组文件夹（`kind=folder`，`group` 为 `indexes` / `datastreams` / `aliases` / `templates`，带 `count`），都可展开、不带 `children`。
- 展开文件夹（`path=["_", 分组]`）按名称排序，`filter` 为名称包含（不区分大小写），`limit` 默认 500，`cursor` 为偏移。

| 节点 | kind | 附注 detail / badge | open | actions |
|---|---|---|---|---|
| 索引 | `index` | `1.2 万篇 · 3.4 MB`；badge 健康（`green`/`yellow`/`red`）或 `closed` | data | data, console, design, mapping, settings, stats, export, import, copy_name, refresh, truncate, drop |
| 数据流 | `datastream` | `N 个后备索引`；badge 健康 | data | data, console, design, stats, export, import, copy_name, refresh, drop |
| 别名 | `alias` | `→ 索引1, 索引2`（超过 3 个写「N 个索引」）；badge `写`（有写索引） | data | data, console, design, export, copy_name, refresh, drop |
| 模板 | `template` | 匹配模式 `logs-*, metrics-*`；badge `组件` / `旧版`（组合式不标） | design | design, copy_name, refresh, drop |
| 文件夹 indexes | `folder` | | | new_index, refresh |
| 文件夹 templates | `folder` | | | refresh（新建模板在网页版的驱动菜单里） |

`system`：名称以 `.` 开头的索引与别名（淡色）。隐藏索引（数据流的 `.ds-*` 后备索引等）只在 `show_hidden` 时列出。

## 5. Dev Tools 控制台（语言 `es`）

### 5.1 写法

```text
# 注释（# 或 // 开头的整行）
GET logs-*/_search
{
  "query": {"match": {"message": "timeout"}},   // 体内的 // 与 /* */ 注释在发送前去掉
  "size": 20
}

POST _bulk
{"index": {"_index": "books", "_id": "1"}}
{"title": "a"}

POST _sql
{"query": """
  SELECT status, COUNT(*) AS n FROM "logs-*" GROUP BY status
"""}
```

- 一条请求 = 一行 `方法 路径` + 可选的请求体，直到下一个以方法开头的行。方法不区分大小写：`GET`、`POST`、`PUT`、`DELETE`、`HEAD`、`PATCH`（OpenSearch 安全插件用）。
- 请求行只能有方法与路径（后面可以跟 `#` 或 `//` 注释）；路径开头的 `/` 可写可不写。
- 请求体：一个 JSON 值；`_bulk`、`_msearch`、`_msearch/template` 等 NDJSON 接口可以写多个 JSON（每个可以跨行），发送前每个压成一行，末尾补换行。
- Kibana 的三引号字符串 `"""…"""`（多行脚本、SQL）发送前转成普通 JSON 字符串；三引号里的内容（包括 `#`、`//`、以方法开头的行）原样保留。
- 变量（`${名称}`）不支持。

### 5.2 切分规则（服务端 `sqlsplit` 与前端一致，用例 `testdata/devtools_cases.json`）

逐行处理（`\r\n` 与 `\n` 都认）：

1. 在三引号字符串里的行属于当前请求（不管它长什么样）。
2. 否则：空行跳过（不结束请求）；去掉行首空白后以 `#` 或 `//` 开头的行是注释，跳过；以方法（后跟空白或行尾）开头的行开始一条新请求；其他行属于当前请求，还没有请求时自己开始一条（报「第一行必须是 方法 路径」）。
3. 语句文本从请求行第一个非空白字符到最后一个属于它的非注释行的最后一个非空白字符；`Terminated` 恒为 true。偏移：服务端为字节，前端为 UTF-16 下标。
4. 三引号状态按属于请求的行里 `"""` 出现的次数切换。

### 5.3 路径安全

请求一律发到连接配置的地址（协议、主机、端口、路径前缀都由连接决定），路径只能是相对路径：

- 拒绝：含 `://` 或以 `//` 开头（绝对 URL / 协议相对 URL）、反斜杠、`#`、控制字符与空白、任何一段解码后是 `.` 或 `..`（含 `%2e%2e` 这类编码写法）。
- 路径按 `/` 分段，每段先解码再重新编码；查询串按 `&`、`=` 拆开后重新编码。最终 URL 由连接的基地址加这些段拼出，不能改写主机。
- 用户不能设置请求头。

### 5.4 分类（`sqlclass`，drivers.md §6）

路径分段：开头不以 `_` 开头的段是索引表达式（逗号分隔，`_all` 视为全部），第一个以 `_` 开头的段是接口名。`ReturnsRows` 对全部只读请求为 true（返回数据、文档或文本）。`Keyword` 为 `方法 接口`（大写），例如 `POST _SEARCH`、`DELETE INDEX`、`PUT _MAPPING`。

| 类别 | 请求 |
|---|---|
| 只读 Read | 全部 `GET`、`HEAD`；POST/PUT 的 `_search`、`_search/template`、`_msearch`、`_msearch/template`、`_count`、`_mget`、`_field_caps`、`_validate/query`、`_explain`、`_termvectors`、`_mtermvectors`、`_terms_enum`、`_knn_search`、`_search_shards`、`_rank_eval`、`_analyze`、`_render/template`、`_search/scroll`、`_async_search`、`_pit`、`_search/point_in_time`、`_eql/search`、`_sql`（含 `translate`、`close`）、`_query`（ES|QL）、`_ingest/pipeline/_simulate`、`_cluster/allocation/explain`、`_scripts/painless/_execute`、`_security/_query/*`、`_security/user/_has_privileges`；`DELETE _search/scroll`、`_pit`、`_search/point_in_time`、`_async_search/<id>`；OpenSearch `_plugins/_sql`、`_plugins/_ppl`（查询文本以 `SELECT`/`SHOW`/`DESCRIBE`/`DESC`/`EXPLAIN`/`WITH`/`source` 开头时） |
| 写数据 DML | `PUT/POST <索引>/_doc[/<id>]`、`_create/<id>`、`_update/<id>`、`DELETE <索引>/_doc/<id>`、`_bulk`、`_update_by_query`、`_delete_by_query`、`_reindex`（本地）；7.x 旧索引的 `<索引>/<类型>/<id>` |
| 改结构 DDL | `PUT <索引>`（建索引）、`DELETE <索引>`、`_mapping`、`PUT _settings`、别名（`_alias`、`_aliases`）、`_index_template`、`_component_template`、`_template`、`_open`、`_close`、`_clone`、`_shrink`、`_split`、`_rollover`、`_data_stream`、`_ingest/pipeline`、`_scripts`、`_ilm/policy`、`_enrich/policy`、`_plugins/_ism` |
| 管理 Admin | `_refresh`、`_flush`、`_forcemerge`、`_cache/clear`、`_tasks/_cancel`、`PUT _cluster/settings`、`_cluster/reroute`、`_cluster/voting_config_exclusions`、`_nodes/reload_secure_settings`、`_security/*` 写操作、`_plugins/_security/api/*` 写操作、`_license` 写操作、`_snapshot` 的快照创建 / 删除 / 还原 / 克隆、`_slm`、`_watcher`、`_plugins/_alerting`、`_transform`、`_ml` |
| 一律禁止 Forbidden | 任何路径里的 `_shutdown`（节点关闭）；注册快照仓库（`PUT/POST _snapshot/<仓库>`，`fs` 仓库能读写服务器上的任意目录，请在服务器上配置）；远程 `_reindex`（请求体有 `source.remote`，会让服务器访问任意地址） |
| 任何档位都要确认 Confirm | 删除索引（`DELETE <索引>`）、删除数据流、`_delete_by_query` 清空（没有 query 或 `match_all`）、修改集群设置、`_cluster/reroute`、安全 API 写操作、快照的删除与还原、许可证变更 |
| 醒目提示 Dangerous | 以上 Confirm 项；`_close`；通配删除；`_watcher` / `_plugins/_alerting` 写操作（可以向外部地址发请求） |
| 无法判断 Other | 其余写方法的请求（按写处理，只读会话拒绝；`TablesComplete=false`） |

表引用（AI 白名单，`Tables`，库为空即 `_`）：路径里的索引表达式；`_bulk`、`_mget`、`_msearch` 取请求体元数据行里的 `_index` / `index`；`_reindex` 取 `source.index` 与 `dest.index`；`_aliases` 取各动作的 `index` / `indices` / `alias`；`_sql` 取 `FROM` 后的名字，ES|QL 取 `FROM` 后的索引列表；`_cat/<接口>/<表达式>`、`_cluster/health/<表达式>` 取路径里的表达式。对全部索引生效的请求（没有索引的 `_search`、`_cat/indices`、`_mapping`、`_settings`、`_stats`、`_cluster/state`、`_alias` 等）引用 `*`（有白名单时只有 `*` 或 `_.*` 放行）。不涉及索引数据的集群接口（`_cluster/health`、`_nodes`、`_tasks`、`_cat/nodes`、`_cat/health`）没有表引用。解析不了（日期数学 `<logs-{now/d}>`、未知接口、请求体不是合法 JSON）时 `TablesComplete=false`。

### 5.5 只读

- 只读会话（查看者、只读连接、智能体 `run_query`、导出）里驱动自己再按分类检查：只放行 Read，其余返回 `driver.ErrReadOnly`。
- 连接填了只读 API Key 时，只读会话与表格浏览用它单独建池，由 ES 自己拒绝写操作（双重保证）。没有只读 Key 时只靠白名单，连接表单的说明里提示。
- 账号页的「一键只读角色」：索引权限 `read`、`view_index_metadata`（可限定索引模式），可选附加集群权限 `monitor`（看集群健康、`_cat`）；可以同时建一个只读用户或只读 API Key。

### 5.6 结果编码

| 请求 | 结果 |
|---|---|
| `_search`（含 `_search/template`）且响应里没有 `aggregations`、`suggest`、`profile` | `kind=rows`，`model=document`：列为 `_id`、`_index`、`_score`、（有路由时）`_routing`，然后是本批文档 `_source` 顶层字段的并集（按首次出现顺序）。字符串为文本，数字、布尔为 `$json`（保留原文），对象与数组为 `$json`，缺少的字段为 `$none`；超过单元格上限为 `$trunc`。`_source` 顶层字段与 `_score` 重名时列名写成 `_source._score` |
| 带聚合、建议、profile 的 `_search`，及其他返回 JSON 的请求 | `kind=doc`，`doc` 为响应 JSON（写操作的 `affected` 按响应里的数量：`_bulk` 条数、`_update_by_query` 的 `updated`、`_delete_by_query` 的 `deleted`、单文档写为 1） |
| `_sql`（ES 与 OpenSearch）、`_query`（ES|QL）、`_cat/*` | `kind=rows`（不是文档）：列来自响应的列定义（`_cat` 自动加 `format=json`，列为第一行的键），数值按文本（防精度丢失），对象为 `$json` |
| 用户指定了 `format=txt` / `yaml` 等非 JSON 格式、`HEAD` | `kind=text` |

- 续取：`_search` 首批之外的命中缓存在会话里；缓存取完后按 `from += 已取`、`size = n` 再查（只在原请求没有 `search_after`、`pit`、`scroll`、聚合时，且 `from + size ≤ index.max_result_window`）。`_sql` 按 `cursor` 续取（`_plugins/_sql` 同），会话关闭或下一条执行时关闭游标。
- 可编辑：`_search` 结果 `editable = {ok, db: "_", table: <路径里的索引表达式>, key: ["_id", "_index"(, "_routing")]}`；只读会话不可编辑。
- `Document(row)`：这一行的全部字段（`_id`、`_index`、`_score`、`_routing` 与完整 `_source` 顶层字段，单元格上限 16 MB）。
- 执行计划（`Explainer`）：`_search` 加 `"profile": true` 执行，返回 `{took, hits.total, profile}`；`_sql` 用 `_sql/translate` 返回翻译出的 DSL。格式 `json`。
- 取消：先断开当前 HTTP 请求，再按本会话的 `X-Opaque-Id` 找到服务器上还在跑的任务并 `POST _tasks/<id>/_cancel`（`_update_by_query` 等断开连接也不会停的任务也能停）。

## 6. 表格浏览与编辑（drivers.md §5）

- `where`：空 = `match_all`；以 `{` 开头为 Query DSL：有且只有一个键 `query` 时取它的值，否则整个对象就是查询子句；其他写法按 Lucene `query_string`（例：`status:paid AND amount:>100`）。条件写错返回 ES 的错误原文。
- `order_by`：以 `[` 或 `{` 开头为 ES 的 `sort` JSON；否则为逗号分隔的 `字段[:asc|desc]`（也接受 `字段 desc`）。
- 列：`_id`、`_index`、（有路由时）`_routing`，然后是 `_source` 顶层字段（编码同 §5.6；表格不显示 `_score`）。
- 分页（`DataRequest.Cursor`，格式由驱动定义，Base64 的 JSON）：
  - 没有 cursor：`from = offset`、`size = limit`，`from + size` 不能超过 1 万（`index.max_result_window` 的默认值）。命中总数不超过 1 万时，下一页给偏移游标 `{"o": 下一页偏移}`。
  - 命中总数超过 1 万且从第一页开始：改用 PIT + `search_after`（排序后追加平局字段：ES 7.12+ 为 `_shard_doc`，OpenSearch 与更老的 ES 为 `_index` + `_id`），这一页就从 PIT 读，游标为 `{"p": PIT, "a": search_after, "n": 已读条数}`，PIT 保活 5 分钟、每页续期；读到最后一页也不立即关闭（用户还可能往回翻），由服务器到期回收。导出整个索引（主干每页 5000 篇）因此是一致快照、不重不漏。
  - PIT 过期（超过 5 分钟没翻页）报「翻页标记已过期，请从第一页重新查询」。没有 PIT 的服务器（§3.2）超过 1 万篇时报错并提示用导出。
- `CountData`：`POST <表>/_count`。
- 编辑（`ApplyData`，`atomic=false`，逐条执行、如实报告 `applied` / `failed_at`；全部写操作带 `refresh=wait_for`，提交后马上能查到）：
  - `update`：键 `{_id, _index, _routing?}`。先实时读当前文档（`GET <_index>/_doc/<_id>`），`old` 里每个字段与当前值比较（数值按数值比较），不同 → 「该行已被别人修改或删除」；再按读到的 `_seq_no` / `_primary_term` 写入：新值都是标量或数组、也没有删字段时用 `POST <_index>/_update/<_id>?if_seq_no=&if_primary_term=` 的部分文档；新值里有对象（部分文档会递归合并对象，不是替换）或有 `$none`（删字段）时用 `PUT <_index>/_doc/<_id>?if_seq_no=&if_primary_term=` 写入合并后的整篇文档。版本冲突（409）同样报「已被别人修改」。不能改 `_id`、`_index`、`_routing`、`_score`。
  - `insert`：`values._id` 有值时 `PUT <目标>/_create/<_id>`（已存在报错，不覆盖），没有时自动生成；`values._index` 有值时写到那个索引，否则写到 `table`；`values._routing` 为路由；`_score` 忽略。连续的新增合并成一个 `_bulk`（`create` 动作，最多 1000 篇或 10 MB 一批）；其中某一篇失败时，排在它后面、已经成功的新增会被删掉，这样「前 `applied` 条成功、第 `failed_at` 条失败、后面的没有执行」与报告一致。`inserted_keys` 为新文档的 `_id`。
  - `delete`：`DELETE <_index>/_doc/<_id>`；文档已不存在报「该行已被别人修改或删除」。
  - 预览（`dry_run`）不访问服务器，命令文本里读取得到的版本号写作 `<读取时>`。
- `CellReader`：按键实时读文档取字段；列名为 `_source` 时返回整篇 `_source`（网页版文档编辑器用）。
- 整篇文档编辑器（网页版）：读 `_source` 整篇 → JSON 编辑 → 与原文按顶层字段比较，改动的字段放进 `set`（原值放进 `old`），删掉的字段为 `$none`，走上面的 `update`。

## 7. 结构与补全

- `Collection(db="_", name)`：先 `_resolve/index/<name>` 判断是索引、别名还是数据流（模板按前缀判断）。
  - 索引：`kind=index`；`mapping` 为 `mappings`，`settings` 为该索引的设置（嵌套形式，含 `index.*`），`aliases` 为别名名单，`fields` 为映射展开的字段（`address.city`、多字段 `title.keyword`，`types` 为 `{映射类型: 1}`），`stats` 为文档数、总大小（`size`）、主分片大小（`storage_size`）；`key=["_id"]`；`extra` 为 `{health, status（open / close）, uuid, primaries, replicas, creation_date（毫秒）, docs_deleted, hidden?, dynamic_settings: [可改的设置名，精确名或「前缀*」], alias_defs: {别名: 定义（filter、routing、is_write_index…）}}`。
  - 别名：`kind=alias`，映射与字段为各索引的并集，`extra.indices` 为 `[{index, is_write_index, filter?, index_routing?, search_routing?}]`。
  - 数据流：`kind=datastream`，映射取最新的后备索引，`extra` 为 `{template, timestamp_field, generation, backing_indices, status}`。
  - 模板：`kind=template`，`extra.template` 为模板定义（组合式为 `PUT _index_template` 的请求体；ES 9 读出来附带的 `created_date`、`created_date_millis`、`modified_date`、`modified_date_millis` 是系统维护的属性，写回会被拒绝，读写时一律去掉），`extra.template_kind` 为 `index_template` / `component_template` / `legacy_template`，`extra.name` 为不带前缀的模板名。路径参数里带 `%2F` 时主干拿到的是未解码的 `_index_template%2F<名>`，驱动对带模板前缀的名字解码一次。
- `Completion`：非隐藏的索引、别名、数据流 → 字段路径（取 `GET _mapping`，最多 1000 个对象、每个最多 2000 个字段）。网页版另外内置接口路径与查询 DSL 关键字。

## 8. 设计器与对象管理动作

### 8.1 设计器 `POST /designer {db: "_", table, spec, execute}`

```jsonc
// table 为空：新建索引
{"kind": "index", "name": "books",
 "mappings": {"properties": {"title": {"type": "text"}}},
 "settings": {"index.number_of_shards": 1, "index.number_of_replicas": 0},   // 扁平或嵌套都可以
 "aliases": {"books-read": {}, "books-write": {"is_write_index": true}}}
// → PUT books {"settings":…,"mappings":…,"aliases":…}

// table 为已有索引：三项都可以省略，省略的不变
{"add_fields": {"properties": {"isbn": {"type": "keyword"}}},   // → PUT books/_mapping（只能加字段与多字段、改可动态更新的参数）
 "settings": {"index.number_of_replicas": "1"},                  // → PUT books/_settings（只放与现值不同的项）
 "aliases": {"books-read": {}, "new-alias": {"filter": {…}}}}    // 目标别名全集 → POST _aliases（增删在一个请求里，原子）

// 模板（table 为空 = 新建，否则为 _index_template/<名> 等）
{"kind": "index_template" | "component_template" | "legacy_template", "name": "logs", "template": {/* 原样作为请求体 */}}
// → PUT _index_template/logs {...}
```

返回与 `/actions` 相同的预览 / 执行结构；没有变化时返回空计划。静态设置（例如 `index.number_of_shards`）不能在已有索引上改：预览时报错。

### 8.2 对象管理动作 `POST /actions`

| action | 对象 | params | 执行 |
|---|---|---|---|
| `new_index` | 索引文件夹 | `name`，可选 `body`（`{settings, mappings, aliases}`） | `PUT <name>` |
| `drop` | 索引 | — | `DELETE <索引>`（不可撤销） |
| `drop` | 数据流 | — | `DELETE _data_stream/<名>`（连同全部后备索引） |
| `drop` | 别名 | — | `POST _aliases`，从它指向的每个索引上去掉 |
| `drop` | 模板 | — | `DELETE _index_template/<名>`（或 `_component_template`、`_template`） |
| `truncate` | 索引、数据流 | — | `POST <名>/_delete_by_query?conflicts=proceed&refresh=true {"query":{"match_all":{}}}`，`count` 为当前文档数 |
| `es_open` / `es_close` | 索引 | — | `POST <索引>/_open`、`_close` |
| `es_refresh` / `es_flush` / `es_clear_cache` | 索引 | — | `_refresh`、`_flush`、`_cache/clear` |
| `es_forcemerge` | 索引 | 可选 `max_num_segments` | `POST <索引>/_forcemerge` |
| `es_reindex` | 索引、别名、数据流 | `dest`（必填），可选 `query`（JSON）、`op_type`（`index` / `create`） | `POST _reindex?wait_for_completion=false`（只允许本集群），任务 ID 放在执行结果的 `result.task` 里，进度在监控「任务」里看 |
| `es_add_alias` | 索引 | `name`，可选 `body`（`{filter, routing, is_write_index}`） | `POST _aliases` add |
| `es_remove_alias` | 索引 | `name` | `POST _aliases` remove |
| `es_rollover` | 数据流、有写索引的别名 | — | `POST <名>/_rollover` |

`drop`、`truncate` 在界面上要求输入对象名确认（主干的危险动作）；删除索引与数据流在任何档位都要确认（分类的 `Confirm`）。

### 8.3 执行结果 `result`（主干的小扩展）

`driver.Plan` 新增 `Result map[string]any`：步骤的 `Run` 可以往里写只给这一次执行的人看的结果（新建 API Key 的密钥、reindex 的任务 ID），主干在执行完成后原样放进响应的 `result` 字段，不进审计、不进预览。网页版通用账号页在执行成功后有 `result` 时弹出显示（「只显示这一次」）。

## 9. 监控（MonitorProvider）

| 分区 ID | 名称 | kind | 刷新 | 数据 |
|---|---|---|---|---|
| `status` | 状态 | metrics | 5 秒 | `_cluster/health` + `_nodes/stats`，指标见下 |
| `health` | 集群健康 | kv | 10 秒 | `_cluster/health` 全部字段 |
| `processes` | 任务 | table（只给管理者） | 5 秒 | `GET _tasks?detailed=true` 的顶层任务；列：id、action、description、running_ms、node、cancellable、opaque_id；行动作 `cancel` → `POST _tasks/<id>/_cancel` |
| `nodes` | 节点 | table | 10 秒 | `_cat/nodes`：name、ip、roles、master、version、heap_percent、ram_percent、cpu、load_1m、disk_used_percent |
| `sizes` | 索引大小 | table | 手动 | `_cat/indices` 按 `store.size` 降序前 `limit`（默认 100）个：index、health、status、pri、rep、docs_count、docs_deleted、store_bytes、pri_store_bytes |
| `variables` | 集群设置 | kv | 手动 | `_cluster/settings?include_defaults=true&flat_settings=true`，生效值（transient > persistent > 默认） |
| `slowlog` | 搜索慢日志 | table | 手动 | 各索引的 `index.search.slowlog.threshold.*` 与 `index.indexing.slowlog.threshold.*`；说明里写明慢日志在节点日志文件里、怎样用 `PUT <索引>/_settings` 打开 |

`status` 的指标名（`values` 的键）：

| 键 | 单位 | 速率 | 图 |
|---|---|---|---|
| `active_shards`、`unassigned_shards` | count | | shards |
| `nodes`、`data_nodes` | count | | nodes |
| `docs_count` | count | | docs |
| `store_bytes` | bytes | | store |
| `search_query_total`、`indexing_index_total` | ops | 是 | ops |
| `search_query_time_ms`、`indexing_index_time_ms` | ms | 是 | latency |
| `jvm_heap_used_bytes`、`jvm_heap_max_bytes` | bytes | | heap |
| `jvm_heap_percent`（各节点最大值） | percent | | heap_pct |
| `cpu_percent`（各节点平均） | percent | | cpu |
| `fs_free_bytes`、`fs_total_bytes` | bytes | | disk |
| `http_open` | count | | http |
| `search_rejected`、`write_rejected`（线程池拒绝） | ops | 是 | rejected |
| `gc_old_count`、`gc_young_count` | ops | 是 | gc |

## 10. 账号（AccountAdmin，开启安全功能时）

- 是否开启：ES 请求 `GET _security/_authenticate`，OpenSearch 请求 `GET _plugins/_security/authinfo`。没有开启时（ES 8 对这个接口回 405，ES 7 回 `Security must be explicitly enabled`，OpenSearch 没有安全插件时回 404 / `no handler found`）账号接口如实返回「这个集群没有开启安全功能，没有用户、角色与 API Key」（400，界面显示这句话）。
- 列表：一张表混排用户、角色、API Key，列 `type`（user / role / api_key）、`id`（用户名 / 角色名 / Key ID）、`name`、`roles`、`status`、`detail`，键为 `type` + `id`。内置用户与角色（`metadata._reserved`）标 `内置`，不能删。
- 操作（全部先预览，口令打码，执行时逐步记审计 `dbuser.<op>`）：

| op | 范围 | 参数 | ES | OpenSearch |
|---|---|---|---|---|
| `create_user` | 列表 | username、password、roles（逗号分隔）、full_name、email | `PUT _security/user/<名>` | `PUT _plugins/_security/api/internalusers/<名>`（角色写在 `opendistro_security_roles`，不改角色映射） |
| `readonly` | 列表 | role（默认 `lemi_readonly`）、indices（默认 `*`）、monitor（是否附加集群 monitor）、可选 username + password 同时建用户、可选 api_key_name 同时建只读 Key | `PUT _security/role/<名>` {indices: read、view_index_metadata} | `PUT _plugins/_security/api/roles/<名>`（read + 映射与别名的读取动作） |
| `create_role` | 列表 | name、body（角色定义 JSON） | `PUT _security/role/<名>` | `PUT _plugins/_security/api/roles/<名>` |
| `create_api_key` | 列表 | name、body（`role_descriptors` 等，可选）、expiration | `POST _security/api_key`，密钥在 `result` 里只显示一次 | 不支持 |
| `password` | 行（用户） | password | `POST _security/user/<名>/_password` | `PATCH internalusers/<名>`（JSON Patch 只改口令） |
| `set_roles` | 行（用户） | roles | `PUT _security/user/<名>`（保留全名、邮箱、元数据，不带口令即保持原口令） | `PATCH internalusers/<名>` 改 `opendistro_security_roles` |
| `enable` / `disable` | 行（用户） | — | `PUT _security/user/<名>/_enable|_disable` | 不支持 |
| `edit_role` | 行（角色） | body | `PUT _security/role/<名>` | `PUT roles/<名>` |
| `drop` | 行（用户、角色） | — | `DELETE _security/user|role/<名>` | `DELETE internalusers|roles/<名>` |
| `invalidate` | 行（API Key） | — | `DELETE _security/api_key {"ids": [id]}` | — |

- 详情：用户 / 角色 / Key 的定义 JSON（格式化，口令哈希不显示）。
- 行操作对不适用的类型（例如对角色改口令）报「这个操作只能用在用户上」；操作名带上适用的类型（「改口令（用户）」「作废（API Key）」）。

## 11. 导出导入与备份

### 11.1 界面导出导入

主干通用：索引 / 别名 / 数据流导出为 JSON、NDJSON（`_id` + `_source` 顶层字段，嵌套原样）、CSV 等（数据按 §6 的分页读取，超过 1 万篇自动用 PIT）；导入 JSON / NDJSON / CSV 由主干每 500 篇一批交给 `ApplyData`，驱动用 `_bulk` 写入（§6 insert）。`_id` 字段作为文档 ID，`_index`、`_score` 不写进文档。

### 11.2 备份方式 `lemi`（扩展名 `.lemies`，下载为原始格式 `application/x-tar`）

不需要选库（`db` 固定 `_`）。备份范围：全部非隐藏索引（`show_hidden` 时含隐藏索引；系统索引 `.security*` 等永远不备份）、全部数据流（作为整体，不单独备份 `.ds-*` 后备索引）、全部用户自建的模板（跳过 `_meta.managed=true` 与名称以 `.` 开头的内置模板）、别名（随索引）。

包格式（tar，引擎再压缩加密；条目按下面的顺序写入，导入时按顺序流式处理，内存只与单段大小有关）：

```text
lemies.json                          包头：{format: "lemies/1", tool: "lemi-esdump/1", source: {product, version, cluster_name, cluster_uuid},
                                     created_at, hash_algorithm: "lemies-sha256-sum/1", indices: [名称], data_streams: [名称],
                                     templates: {component: [...], index: [...], legacy: [...]},
                                     aliases: [索引上的别名], stream_templates: {数据流: 它所用的索引模板}}
templates/component/<名>.json         PUT _component_template 的请求体
templates/index/<名>.json             PUT _index_template 的请求体
templates/legacy/<名>.json            PUT _template 的请求体
indices/<名>/index.json              {settings（扁平，去掉不可移植项）, mappings, aliases, deferred（导入后再设的阻塞与管道）, closed?, no_source?}
indices/<名>/docs-000001.ndjson      每行 {"_id": "...", "_routing": "..."?, "_source": {...}}；每段不超过 32 MB（tar 条目要先知道大小，所以分段）
datastreams/<名>/stream.json         {name, template, timestamp_field, mappings, settings}（映射与设置取最新的后备索引，还原校验用）
datastreams/<名>/docs-000001.ndjson
summary.json                         {indices: [{name, docs, hash}], data_streams: [...], warnings}（最后写；导入时没有它说明包被截断，报错）
```

名称在路径里用 URL 编码；导入时校验（拒绝 `..`、`/`、反斜杠与空名），不认识的条目、文档出现在定义之前、模板出现在索引之后、包头不在开头都报错。

备份清单（`Produced.Databases`）：库 `_` 是索引、库 `_data_stream` 是数据流，每个一张「表」（文档数 + 内容哈希，哈希算法名 `lemies-sha256-sum/1`，还原校验按它比对）；库 `_alias`、`_component_template`、`_index_template`、`_template` 只列名称（文档数为 0、没有哈希），给还原预检与还原向导用。备份记录的 `databases` 仍是 `["_"]`（不需要选库）。

- 读取：每个索引 / 数据流各开一个 PIT，按 `_shard_doc` 用 `search_after` 每批 1000 篇读完再关闭（每个索引自身一致，跨索引不是同一时刻，与 mongodump 相同）；没有 PIT 或没有 `_shard_doc`（OpenSearch、ES 7.10–7.11）时用 scroll（同样是一致快照）。读的时候顺便算文档数与内容哈希。
- 内容哈希：每篇算 `SHA-256(_id ∥ 0 ∥ 路由 ∥ 0 ∥ 规范化的 _source)`（规范化 = 对象键排序、紧凑、字符串重新编码、数字保留原文），整个索引的哈希是全部单篇哈希按 256 位整数求和（模 2^256）。它与读取顺序无关，等价于「按 `_id` 排序后整体哈希」，但不需要把全部 `_id` 放进内存排序（ES 8 默认不允许按 `_id` 排序，大索引在客户端排序也放不下）。
- 去掉的设置：`index.uuid`、`index.creation_date`、`index.version.*`、`index.provided_name`、`index.history.uuid`、`index.resize.*`、`index.routing.allocation.initial_recovery.*`、`index.routing.allocation.{require,include,exclude}.*`（`_tier_preference` 保留）、`index.store.snapshot.*`、`index.frozen`、`index.search.throttled`、`index.verified_before_close`、`index.shrink.*`、`index.downsample.*`。`index.blocks.*`、`index.default_pipeline`、`index.final_pipeline` 单独记下，导入完数据后再设回去。
- 写不进去的情况会写进警告：关闭了 `_source` 的索引（只备份结构）、`_source` 有 includes / excludes（只能还原保存下来的部分）、关闭的索引（只备份结构，还原后仍是关闭的）。
- 列出之后、读取之前被删掉的索引或数据流（ILM 滚动删除、有人删除）跳过并记警告，不让整个备份失败。
- 模板定义去掉 ES 9 的系统属性（§7）；内置模板（`_meta.managed=true`、名称以 `.` 开头）不备份。

### 11.3 还原（restorer `lemi`）

能改名：Kit 有 `Mapping`，还原方式声明 `CanRename() = true`，`/backups/methods` 的 `rename` 为 true，向导显示名称映射。

**名称映射**（`database_map`）作用于索引的命名空间：键是备份里的索引、数据流或别名的名称，值是还原到的名称（三者在 ES 里共用一个命名空间，名称不会重复，所以不带类型）；没写、空值或与原名相同即按原名。模板不能改名，按原名还原（键写成 `_index_template/<名>` 之类并改名时报错）：模板靠 `index_patterns` 起作用，换个名字复制一份并不能让它不影响线上的索引，反而会与原模板重叠（同 priority 时 ES 直接拒绝）。

- `Kit.Mapping` 只留下真正改名的项（还原记录里也只记这些），逐个检查目标名的写法（不能以 `_`、`-`、`+` 开头，不能含 `\ / * ? " < > |`、空格、`, # :` 与控制字符，不超过 255 字节，不是 `.`、`..`）与是否重复。
- 预检与还原再对照备份清单检查：键必须是备份里的对象；索引与数据流的目标名必须小写、数据流不能以 `.ds-` 开头（别名可以有大写）；改名后连同没改名的对象，不能有两个对象落到同一个名称上。导入器开始写之前还会对照包头再查一遍。

**预检**：备份里的每个对象一项，顺序为索引、数据流、别名、组件模板、索引模板、旧版模板。`source` 是备份里的名称（模板写成 `_<类型>/<名>`，与对象树「复制名称」一致），`target` 是目标名；`exists` 为目标上是否已有这个名称的对象（索引、数据流、别名共用命名空间，类型不同也算）；`tables` 为目标上这个名称下现有的文档数（`_msearch` 每个名称一个 `size: 0` + `track_total_hits` 的查询，嵌套文档不计，关闭的索引为 0；模板为 0）；已有时 `need_confirm`，`confirm_text` 是目标连接名——所有要确认的对象输入同一个连接名（网页版只显示一个输入框）。批量查目标上的名称用 `_resolve/index/<一批名称>?ignore_unavailable=true`，不存在的名称不会让整批报 404。

**覆盖**（确认之后）：同名的索引、数据流删除后重建；同名的别名先从它原来指向的全部索引上去掉，再只指向还原的索引；目标名上是别的类型的对象时同样先删（别名去掉指向，索引与数据流删除）；同名模板被替换。

**顺序**：

1. 读包头与全部模板（包里模板排在所有索引之前，先留在内存里）；对照包头检查映射。
2. 改写模板：组合式模板与旧版模板 `index_patterns` 里不带通配符、且是备份里改了名的索引或数据流的项，换成新名称；带通配符的模式不改；组件模板没有 `index_patterns`，不动；模板里定义的别名名称不改（它们描述的是以后新建的索引，改了会影响线上新建的索引）。
3. 数据流改了名、而它所用的模板（包头 `stream_templates`，在包里时）改写后匹配不上新名称的，把新名称作为精确的一项追加到这个模板的 `index_patterns`，数据流才能建、以后才能滚动。然后按 ES 的规则（匹配的组合式模板里 priority 最高的那个）检查每个数据流的目标名，在「目标上已有的模板 + 包里改写后的模板（同名以包里为准）」里都有开启了 `data_stream` 的模板匹配；没有时报错（例如数据流用的是没有备份的内置模板、改的名字又匹配不上）。到这一步为止还没有写过任何东西。
4. 写模板（组件 → 索引 → 旧版），清掉别名目标名上的同名对象。
5. 每个索引：建索引（`index.default_pipeline`、`index.final_pipeline` 先设为 `_none`，不带写入阻塞；引用别名的设置 `index.lifecycle.rollover_alias`、`index.plugins.index_state_management.rollover_alias` 随别名映射改写）；建好后去掉目标上的模板自动加上的别名（还原的索引只要备份里的别名，免得副本混进线上的别名）；`_bulk` 用 `create` 带原 `_id` 与路由、`pipeline=_none`、`refresh=false` 写入；写完 `_refresh`，再按映射加别名（过滤条件、路由、写索引照旧），设回管道与写入阻塞，原来关闭的再关闭。
6. 每个数据流：`PUT _data_stream/<目标名>`（用第 3 步检查过的模板建），文档用 `create` 写进数据流。**后备索引**：原来的后备索引名称、代数与文档分布都不保留，全部文档落在新数据流的第一个后备索引（`.ds-<目标名>-<日期>-000001`）；后备索引的设置与映射来自匹配目标名的模板，不是备份时最新的后备索引（`stream.json` 里的映射与设置只在还原校验时用）。改名还原不影响原来的数据流。

其他：

- 批大小可调：导入器的 `ImportOptions.BatchDocs`（默认 1000 篇）与 `BatchBytes`（默认 10 MB），每批不超过两者。批里有失败的文档时逐条统计（成功数、失败数、前 50 条错误），整个还原报失败但不回滚已写入的部分；建索引、模板等结构错误立即中断。界面导入（主干每 500 篇一批调 `ApplyData`）不受这个设置影响。
- 还原结果：`{indices, data_streams, templates, documents, failed, errors?}`。
- 导入器的 `Rename` 只给还原校验用（数据流还原成普通索引，见 §11.4），与 `Mapping` 互不相干。

### 11.4 还原校验

需要空间备份设置里的 ES 校验连接（`verify_connections.elasticsearch`）。每个索引与数据流还原成校验连接上的普通索引 `lemi_verify_<8 位随机>_<原名>`（超过 255 字节时截断并加哈希后缀），只建映射与设置（副本数 0，去掉管道、阻塞、生命周期、分配规则），写入后 `_refresh`，比对文档数，并按备份时同样的方法重新读一遍算哈希与清单比较；模板与别名不在校验里建。结束时（含失败、取消）一定删除全部临时索引，结果写进 `temp_databases`、`temp_db_dropped`、`temp_drop_errors`。

## 12. 网页版

- 控制台语言 `es`（`src/drivers/elasticsearch`）：方法、路径、查询串、JSON 体（键、字符串、数字、布尔、三引号字符串）、注释高亮；补全（行首方法；请求行里的接口路径与索引 / 别名 / 数据流名；请求体里的查询 DSL 关键字与当前请求索引的字段名）；切分与服务端一致；格式化（每条请求的 JSON 体缩进 2 格，NDJSON 体每行一个；有注释或三引号的体保持原样）；`browseTemplate`；`danger(语句)` 返回需要确认的原因（删除索引 / 数据流 / 模板、清空、关闭索引、集群设置、安全与快照写操作），控制台在任何环境都先弹确认。
- 搜索结果默认表格视图，可切 JSON / 树（主干的文档结果视图）。
- 文档编辑器：表格与控制台结果的右键菜单「编辑文档（JSON）」，整篇 `_source` 编辑后按 §6 提交。
- 结构页：ES 连接的结构标签用驱动自己的页面，分区：概览（健康、状态、文档数、大小、分片）、映射（树形展示，追加字段 → 设计器 `add_fields`）、设置（全部设置，`dynamic_settings` 里的可以直接改 → 设计器 `settings`）、别名（逐个增删 → `/actions` 的 `es_add_alias` / `es_remove_alias`，不用设计器的别名全集，免得冲掉已有别名的 filter 与路由）；别名与数据流显示指向的索引；模板显示与编辑定义。所有修改都先预览请求再执行。
- 新建索引对话框（索引文件夹的「新建索引」，驱动接管动作 `new_index`）：名称、分片与副本、映射 JSON、别名 → 设计器新建索引。新建索引模板：模板文件夹的驱动菜单项。
- 索引节点的驱动菜单：打开 / 关闭（按节点 badge 是否 `closed`）、刷新、强制合并、清缓存、重建到另一个索引、添加别名；数据流与有写索引的别名（badge 非空）：滚动。执行结果带 `result.task` 时提示任务在后台执行。
- 监控与账号用通用元数据页面。
- 备份的还原向导（`src/modules/backup/RestoreWizard.vue` + `esrestore.ts`）：名称映射按索引、数据流、别名逐行填写（对象取自备份清单，带类型标签，行多时滚动），模板不在映射里；预检按对象列出目标名（改了名的附原名）、目标上现有的文档数与是否要确认，要确认的排在前面，统一输入一次连接名。

前端接入用到的主干小改动（都是给所有驱动用的通用钩子，`src/drivers/registry.ts`）：

```ts
interface LanguageSpec { /* …原有字段… */ danger?: (stmt: string) => string }   // 需要确认的原因，空串为不需要
interface DriverNodeContext { conn: Conn; node: NavNode; level?: LevelRef; canWrite: boolean; canManage: boolean; refresh: () => void }
interface DriverRowContext { conn: Conn; db: string; table: string; catalog?: string; row: Record<string, Cell>; keyCols: string[]; editable: boolean; reload: () => void }
interface DriverUI {
  structure?: () => Promise<{ default: Component }>            // 替换通用结构标签，props 同结构标签 { tab, active }
  menu?: (ctx: DriverNodeContext) => MenuItem[]                  // 非关系库节点右键菜单的追加项（插在危险操作之前）
  actions?: Record<string, (ctx: DriverNodeContext) => void>     // 接管动作词表里的动作
  rowMenu?: (ctx: DriverRowContext) => MenuItem[]                // 表格与控制台结果行菜单的追加项
}
registerDriverUI(driverId: string, ui: DriverUI); driverUI(driverId); driverStructure(driverId)
```

结构标签、对象树（菜单与动作）、表格页与控制台的行菜单、控制台执行前确认、通用账号页的执行结果（`result` 弹窗只显示一次）按这些钩子调用。

## 13. 测试

- 单元：Dev Tools 切分（与前端共用 `testdata/devtools_cases.json`）、解析与分类（大量用例，含路径注入：绝对 URL、`//host`、`..`、`%2e%2e`、反斜杠、`%5c`、`%0d%0a`、`#`、控制字符；最终 URL 的主机与前缀不变）、单元格编码、旧值比较、游标、条件与排序解析、设置展开、规范化哈希与集合哈希（顺序无关、进位）、错误解析、坏的备份包。
- 集成：`LEMI_TEST_ES` 列出要测的集群，分号分隔的「名称=地址」，地址里的用户名口令按 basic 认证，查询参数 `tls=insecure` 或 `tls=fingerprint:<指纹>`，例如 `es8=http://127.0.0.1:9200;es8sec=https://elastic:口令@127.0.0.1:9201?tls=fingerprint:01:ED:…`。没有设置时跳过。两个包串行跑（`go test -p 1 ./internal/driver/elasticsearch/... ./internal/datadump/elasticsearch/...`），同一集群上互不干扰。覆盖：连接与探测、对象树、控制台各种结果与续取、只读与禁止、文档编辑与乐观并发冲突、_bulk 中途失败的撤销、超过 1 万篇的 PIT 深分页、设计器与对象动作、数据流与模板、监控与取消、账号（只读角色 + 用户 + 只读 API Key，只读 Key 写入被服务器拒绝）、经 HTTP 的端到端（照 `internal/conns/generic_test.go`）、智能体工具（白名单、删除索引必须确认、远程 reindex 禁止）、自研导出导入往返（随机文档、映射设置别名、管道与写入阻塞、组件与索引模板、数据流、关闭的索引、10 万篇大索引）、改名还原（同一集群上还原成副本、原对象不变；别名改名并保留过滤条件与写索引、滚动别名设置随映射改写；模板里写明的索引名改写、改名的数据流加进它所用的模板；模板自动加的别名去掉；目标名冲突、数据流没有模板匹配时在写入前报错）、备份引擎的备份 / 下载 / 还原校验 / 按对象的预检 / 映射校验 / 改名还原 / 按原名还原。
- 本机实测通过：Elasticsearch 8.17.4（关闭安全；开启安全 + TLS 按 CA 指纹校验）、7.17.28、9.5.7；OpenSearch 2.19.8（关闭安全插件；开启安全插件 + 自签名证书，测账号）。
- CI：`.github/workflows/build.yml` 的 `es-test` 任务用容器起 Elasticsearch 8.19（开启安全，按 CA 指纹校验证书）、8.19、9.5、7.17 与 OpenSearch 2（关闭安全插件），跑上述测试；Docker 镜像与发布任务等它通过。

## 14. 已知限制

- 超过 2^53 的整数在网页表格里显示与编辑会丢精度（浏览器 JSON 解析的限制，Kibana 相同）；导出、备份、控制台原始 JSON 不受影响。
- Kibana 控制台变量 `${…}`、`GET _search?pretty` 之外的输出格式化选项不支持。
- 备份跨索引不是同一时刻的快照；数据流还原后后备索引的划分与原来不同；搜索慢日志只能看设置，日志本身在节点的日志文件里。
- 还原总是整包还原，不能只挑其中几个对象；不想覆盖的索引、数据流、别名可以改名还原成副本，模板只能按原名覆盖。数据流上的别名（ES 7.14 起）不备份。
- OpenSearch 没有 API Key；OpenSearch 的安全插件需要管理员证书或 `security_rest_api_access` 角色才能管理账号。
- 表格浏览的 PIT 游标保活 5 分钟：超过 5 分钟不翻页要从第一页重新查询；用户离开后 PIT 由服务器到期回收（最多多占 5 分钟）。
- 模板节点的「复制名称」复制的是带前缀的引用（`_index_template/<名>`）。
- OpenSearch 的表格深分页按 `_index` + `_id` 排序：要加载 `_id` 的 fielddata，超大索引可能触发熔断；同一索引里用不同路由写了相同 `_id` 的文档会在翻页时漏掉其中一篇（ES 用 `_shard_doc` 没有这个问题）。
