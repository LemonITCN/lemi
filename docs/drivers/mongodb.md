# MongoDB 驱动

本文是 `docs/drivers.md` 在 MongoDB 上的落地细则（驱动 ID `mongodb`，查询语言 `mongo`，数据模型 `document`）。功能全部对标 MySQL：连接、对象树、控制台、集合浏览与编辑、结构与设计器、导入导出、监控、账号、备份还原与校验、健康检查、AI 与 MCP。契约没写清的地方一律按「最安全、最易回退」处理，并在本文写明。

代码位置：

| 部分 | 位置 |
|---|---|
| 驱动（连接、对象树、会话、表格、结构、设计器、监控、账号） | `lemi-service/internal/driver/mongodb` |
| shell 语法解析、切分、分类（纯函数，不连库） | `lemi-service/internal/driver/mongodb/mshell` |
| 自研导出导入（`.lemimongo` 包、mongoexport JSON）与 mongodump 归档解析 | `lemi-service/internal/datadump/mongodb` |
| 备份方式（`mongodump`、`lemi`） | `lemi-service/internal/driver/mongodb/backup.go`（`backup.RegisterKit`） |
| 官方工具提取与发布 | `scripts/extract-mongo-tools.sh`、`.github/workflows/mongo-tools.yml`、`internal/dumptools/manifest.json` 的 `families.mongo` |
| 网页版 | `lemi-console/src/drivers/mongodb` |

依赖：`go.mongodb.org/mongo-driver/v2`（纯 Go，CGO 关闭）。

## 1. 兼容范围

- MongoDB 5.0–8.x 全部功能；CI 实测 6、7、8 的单机与单节点副本集。4.4 能连、能查、能改，事务与部分监控项不保证。
- 拓扑：单机、副本集、分片集群（经 mongos）。事务要副本集或分片集群。
- Amazon DocumentDB（主机名以 `.docdb.amazonaws.com`、`.docdb-elastic.amazonaws.com` 结尾时识别）与 Azure Cosmos DB for MongoDB（`.mongo.cosmos.azure.com`、`.cosmos.azure.com`）按协议兼容的部分支持，已知限制：
  - 不支持 `$expr` 整篇比较时，整篇替换的乐观并发退回为逐字段比较（§7.3）；
  - `currentOp`、`getParameter`、`getLog`、profiler、`$collStats` 可能不可用，对应监控分区显示服务器返回的错误；
  - `mongodump` 只在 DocumentDB 上可用，Cosmos 请用 `lemi` 方式备份；
  - 账号管理以服务器支持的命令为准（Cosmos 不支持 `createRole`）；
  - 事务、索引选项（隐藏索引、通配索引、聚簇集合、时序集合）按服务器实际能力。

## 2. 连接表单（`Info.form`，docs/drivers.md §10）

| key | 类型 | 分组 | 说明 |
|---|---|---|---|
| `mode` | select | basic | `host` 主机端口（默认）/ `uri` 连接串 |
| `host` | text | basic | 主机（`mode=host`） |
| `port` | number | basic | 端口，默认 27017 |
| `members` | textarea | basic | 副本集其他成员，每行一个 `host:port`（可空） |
| `replica_set` | text | basic | 副本集名（可空） |
| `uri` | textarea，**密钥** | basic | `mongodb://…` 或 `mongodb+srv://…`（`mode=uri`）。整串加密保存、只写不读，因为连接串里常带口令 |
| `user` / `password` | text / password（密钥） | basic | 用户名、口令；连接串模式下填了就覆盖连接串里的账号 |
| `auth_source` | text | basic | 认证库，空 = 连接串里的 `authSource`，再空按驱动默认（`admin`，X.509 为 `$external`） |
| `auth_mechanism` | select | basic | 自动 / `SCRAM-SHA-256` / `SCRAM-SHA-1` / `MONGODB-X509` / 不认证 |
| `database` | text | basic | 默认库：控制台默认使用它；账号无权列出全部库时对象树至少显示它 |
| `direct` | select | basic | 直连（directConnection）：自动（只有一个主机且没填副本集名时直连）/ 是 / 否 |
| `tls_mode` | select | tls | 自动（按连接串，`mongodb+srv` 默认加密并校验）/ 不加密 / 加密不校验证书 / 校验 CA / 校验 CA 与主机名 |
| `tls_ca` | textarea | tls | CA 证书（PEM） |
| `tls_cert` | textarea | tls | 客户端证书（PEM，X.509 认证用） |
| `tls_key` | textarea，密钥 | tls | 客户端私钥（PEM） |
| `tls_server_name` | text | tls | 证书主机名（可选，覆盖校验用的主机名） |
| `read_preference` | select | advanced | primary（默认）/ primaryPreferred / secondary / secondaryPreferred / nearest |
| `ro_user` / `ro_password` / `ro_auth_source` | text / password（密钥）/ text | advanced | 只读凭据（可选）。填了以后只读会话与表格浏览单独建池、用它登录（`ReadOnlyPooler`） |
| `connect_timeout` | number | advanced | 连接超时（秒），默认 15，上限 120 |

连接串规则（安全）：

- 只接受 `mongodb://` 与 `mongodb+srv://`。连接串里的选项只接受白名单：`replicaSet`、`authSource`、`authMechanism`（只允许 `SCRAM-SHA-256`、`SCRAM-SHA-1`、`MONGODB-X509`）、`tls`/`ssl`、`tlsInsecure`、`tlsAllowInvalidCertificates`、`tlsAllowInvalidHostnames`、`directConnection`、`readPreference`、`readPreferenceTags`、`maxStalenessSeconds`、`retryWrites`、`retryReads`、`w`、`wtimeoutMS`、`journal`、`readConcernLevel`、`appName`、`compressors`、`zlibCompressionLevel`、`connectTimeoutMS`、`socketTimeoutMS`、`serverSelectionTimeoutMS`、`heartbeatFrequencyMS`、`localThresholdMS`、`maxPoolSize`、`minPoolSize`、`maxIdleTimeMS`、`maxConnecting`、`loadBalanced`、`srvMaxHosts`、`srvServiceName`、`timeoutMS`。其他选项一律报错拒绝，特别是会读 Lemi 主机文件的 `tlsCAFile`、`tlsCertificateKeyFile`，会绕过 Lemi 拨号器的 `proxyHost` 等，以及 `authMechanismProperties`（`MONGODB-AWS`、`MONGODB-OIDC` 会去访问云元数据地址）。证书一律用表单里的 PEM 字段。
- 所有出站连接经 `cfg.Dialer`（网络策略、代理、SSH 隧道）。`mongodb+srv` 的 SRV/TXT 记录由驱动在 Lemi 主机上解析，解析出的每个成员与副本集发现到的成员都经拨号器连接，直连时逐个按网络策略检查解析出的 IP。
- 经 SSH 隧道或代理时只支持直连单节点或显式列出成员（docs/drivers.md §10）：此时 `mongodb+srv` 报错，请改用主机端口模式或在连接串里列出成员。
- 驱动自带的 HTTP 客户端（OCSP 吊销检查、AWS 认证用）被替换成一律拒绝请求的客户端，并关闭 OCSP 端点检查（服务器装订的 OCSP 响应仍会校验）：驱动不会绕过网络策略访问任何地址。
- `appName` 固定为 `Lemi`（连接串里的 `appName` 被忽略）。
- 错误信息里不出现连接串与口令（驱动的原始错误经过清洗，连接串里的口令部分替换为 `***`）。

`HostPort`（地址变了旧密钥作废）：主机端口模式取 `host`、`port`；连接串模式取连接串里第一个主机（SRV 为 SRV 域名）。因为连接串本身是密钥，改连接串时其他密钥（口令、只读口令、客户端私钥）也要重新填写。

## 3. 层级与对象树（`/nav`）

`— → 数据库 → 集合 / 视图 / 时序集合 / GridFS 桶`。接口里的 `db` 是数据库名，`table` 是集合名（集合名可以含点，例如 `system.profile`）。

- 根层：`listDatabases {authorizedDatabases: true}` 的库，用户库按名称排序在前，`admin`、`config`、`local` 标记为系统库排在后面；附注为磁盘占用。账号无权列出库时，根层显示「默认库」与认证库；默认库不在列表里时补上。库节点动作：`console`、`new_collection`、`create_database`、`drop_database`、`refresh`、`copy_name`。
- 库下是分组文件夹（一次 `listCollections`，带 `children` 与 `count`）：`collections`（集合与时序集合，时序集合带角标）、`views`（视图）、`gridfs`（GridFS 桶：同时有 `<桶>.files` 与 `<桶>.chunks` 时合成一个节点，这两个集合不再单列）、`system`（`system.*`）。一组超过 `limit`（默认 500）时文件夹不带 `children`，展开时按 `path=[库, 分组]` 分页（游标是偏移量）。
- 集合节点：双击打开数据；动作 `data`、`console`、`design`、`indexes`、`stats`、`export`、`import`、`new_index`、`rename`、`copy_name`、`truncate`、`drop`。附注为文档数与大小（一个库 200 个集合以内时并发取 `$collStats`，总共最多等 3 秒，取不到就不显示）。
- 视图：`data`、`console`、`design`、`export`、`copy_name`、`drop`。GridFS 桶：`data`（打开 `<桶>.files`）、`copy_name`、`drop`（同时删 files 与 chunks）。
- `filter` 按名称包含匹配（不区分大小写）。路径不存在返回 404。

## 4. 单元格编码（BSON → 表格）

顶层字段按下表编码；值超过单元格上限（默认 64 KB）时截断为 `$trunc`（截断的是下表右列的文本），值面板用 `/data/cell` 取完整值。

| BSON 类型 | 单元格 | 说明 |
|---|---|---|
| string | 字符串 | |
| null | `null` | |
| 字段不存在 | `{"$none": true}` | |
| bool | `{"$json": true}` | |
| int32 | `{"$ext": "Int32", "v": "42"}` | 数值类型一律 `$ext`，编辑时类型不变 |
| int64 | `{"$ext": "Int64", "v": "9007199254740993"}` | 文本，没有精度损失 |
| double | `{"$ext": "Double", "v": "3.14"}` | 往返精确的最短十进制；`NaN`、`Infinity`、`-Infinity`、`-0` |
| decimal128 | `{"$ext": "Decimal128", "v": "1.10"}` | 保留原有的指数与末尾 0 |
| ObjectId | `{"$ext": "ObjectId", "v": "<24 位十六进制>"}` | |
| date | `{"$ext": "Date", "v": "2026-12-02T08:00:00.123Z"}` | 1970–9999 年用 ISO 8601（UTC、毫秒）；超出范围用毫秒数文本 |
| binary 子类型 0 | `{"$bin": base64, "len": n}` | 与关系库一样可以十六进制、图片预览 |
| binary 子类型 4（16 字节） | `{"$ext": "UUID", "v": "xxxxxxxx-xxxx-…"}` | |
| 其他 binary 子类型 | `{"$ext": "Binary", "v": "{\"$binary\":{\"base64\":…,\"subType\":\"05\"}}"}` | |
| timestamp | `{"$ext": "Timestamp", "v": "{\"$timestamp\":{\"t\":…,\"i\":…}}"}` | |
| regex | `{"$ext": "Regex", "v": "{\"$regularExpression\":{\"pattern\":…,\"options\":…}}"}` | |
| minKey / maxKey | `{"$ext": "MinKey", "v": ""}` / `MaxKey` | |
| javascript | `{"$ext": "Code", "v": "<代码文本>"}` | 只作为数据显示，Lemi 不执行 |
| 子文档、数组、code with scope、symbol、undefined、dbPointer | `{"$json": <Lemi 文档 JSON>}` | 见下 |

**Lemi 文档 JSON**（`$json` 的内容、整篇文档编辑器、`/data/cell` 取整篇文档）是 MongoDB Extended JSON v2 relaxed 的一个子集写法，保证经过浏览器（JavaScript 只有双精度数）往返后类型不变：

- int32 写成 JSON 整数；int64 **一律**写成 `{"$numberLong": "…"}`；double 是有限且带小数部分时写成 JSON 数（`3.14`），整数值的 double 与 `NaN`、`±Infinity`、`-0` 写成 `{"$numberDouble": "…"}`；decimal128 写成 `{"$numberDecimal": "…"}`；
- 日期 `{"$date": "ISO 8601"}`（超出 1970–9999 年为 `{"$date": {"$numberLong": "…"}}`）；ObjectId、binary、regex、timestamp、minKey、maxKey、code、symbol、undefined、dbPointer 按 Extended JSON 的包装对象；
- 字段顺序与库里一致。

写回（`/data/apply`、整篇文档编辑）时，`$json` 的内容按 Extended JSON relaxed 解析：JSON 整数在 int32 范围内为 int32、超出为 int64，带小数或指数的为 double，`{"$oid"}`、`{"$date"}`、`{"$numberLong"}` 等包装对象还原成对应类型。`$ext` 按类型解析文本（校验失败返回给用户看的错误），`$bin` / `$hex` 为子类型 0 的 binary。

**展示用 JSON**（控制台 `kind=doc` 的命令结果、执行计划、结构页的统计）是 relaxed 写法：int64 在 ±2^53 以内写成 JSON 数，超出写 `{"$numberLong"}`，double 写 JSON 数（非有限值写 `{"$numberDouble"}`）。

**整篇文档**（`GET /sessions/{sid}/document`）：保持字段顺序的对象，顶层值按上表编码（不截断，上限 16 MB）。

字段顺序：表格提交的变更经过主干的 JSON 解码，字段顺序会丢失。驱动这样补救——修改已有文档时先读出库里的当前文档，`$json` 子文档按库里原值的字段顺序重排（新字段排在后面、按名称排序）；新增文档的顶层字段 `_id` 在前、其余按名称排序。需要精确控制字段顺序时用文档编辑器（整篇提交 Extended JSON 文本，顺序原样保留）。

## 5. 控制台：shell 语法子集

### 5.1 原则

控制台**不执行 JavaScript**。`mshell` 是自写的解析器：把一条 shell 语句解析成「目标（库 / 集合）+ 方法链 + 字面量参数」，再翻译成驱动命令执行。表达式只支持：

- 字面量：数字（十进制、十六进制、指数、`NaN`、`Infinity`）、字符串（单引号、双引号、不含 `${}` 的模板字符串，支持 JS 转义）、`true` / `false` / `null` / `undefined`（`undefined` 按 `null` 处理）、对象（键可以是标识符、字符串、数字，允许末尾逗号）、数组、正则字面量 `/…/flags`（`i`、`m`、`s`、`u`、`x`）。
- 一元 `+` / `-`，数字之间的 `+ - * / %` 与字符串之间的 `+`（常量折叠），括号。
- 构造器（可带 `new`）：`ObjectId(hex?)`、`ISODate(text?)`、`Date(…)` / `new Date(…)`（参数为空、ISO 文本或毫秒数；不带 `new` 的 `Date()` 与 JavaScript 一样是字符串）、`Date.now()`、`NumberInt`、`Int32`、`NumberLong`、`Long`、`NumberDecimal`、`Decimal128`、`Double`、`Timestamp(t, i)` / `Timestamp({t, i})`、`BinData(子类型, base64)`、`Binary`、`HexData(子类型, hex)`、`MD5(hex)`、`UUID(text?)`、`MinKey()`、`MaxKey()`、`RegExp(pattern, flags)`、`Code(text)`、`DBRef(coll, id, db?)`。
- 数字的类型与 mongosh 一致：整数值且在 int32 范围内为 int32，否则为 double；int64 要写 `NumberLong("…")`。
- 不支持（报解析错误）：变量与赋值、函数与箭头函数、`${}` 模板替换、除上面以外的标识符与全局对象、对象的计算键与简写、`.forEach` / `.map` 等需要回调的游标方法。

### 5.2 语句

| 写法 | 说明 |
|---|---|
| `use <库>` | 切换当前库 |
| `show dbs` / `show databases`、`show collections` / `show tables`、`show users`、`show roles`、`show profile` | 结果为行 |
| `db` | 当前库名 |
| `BEGIN` / `START TRANSACTION`、`COMMIT`、`ROLLBACK` / `ABORT`；`session.startTransaction()`、`session.commitTransaction()`、`session.abortTransaction()` | 手动事务（副本集、分片集群；单机报错） |
| `db.<集合>…`、`db["集合"]…`、`db.getCollection("集合")…` | 集合；`db.a.b.find()` 的集合是 `a.b`（标识符后面紧跟 `(` 的才是方法） |
| `db.getSiblingDB("库")…`、`db.getSiblingDB("库").<集合>…` | 指定库 |
| `rs.status()`、`rs.conf()` / `rs.config()`、`rs.hello()` / `rs.isMaster()`、`rs.stepDown(秒?)` | 副本集 |
| `sh.status()` | 分片概况（`listShards` 与均衡器状态） |

集合方法：

- 读：`find(filter?, projection?, options?)`、`findOne(…)`、`aggregate(pipeline, options?)`（不含 `$out` / `$merge` 时为读）、`countDocuments(filter?, options?)`、`estimatedDocumentCount(options?)`、`count(filter?, options?)`、`distinct(field, filter?, options?)`、`getIndexes()` / `getIndexSpecs()` / `getIndices()`、`getIndexKeys()`、`stats(options?)`、`dataSize()`、`storageSize()`、`totalIndexSize()`、`totalSize()`、`isCapped()`、`latencyStats()`、`explain(verbosity?)`（后接 `find`、`findOne`、`aggregate`、`count`、`countDocuments`、`distinct`、`deleteOne`、`deleteMany`、`updateOne`、`updateMany`、`replaceOne`、`remove`、`update`、`findOneAndUpdate`、`findOneAndReplace`、`findOneAndDelete`、`findAndModify`）。
- 游标修饰（`find` 之后）：`sort`、`limit`、`skip`、`projection` / `project`、`hint`、`collation`、`comment`、`maxTimeMS`、`batchSize`、`allowDiskUse`、`min`、`max`、`returnKey`、`showRecordId`、`readPref`、`noCursorTimeout`、`toArray`、`pretty`、`explain(verbosity?)`、`count()`、`size()`、`itcount()`。`aggregate` 之后可接 `toArray`、`pretty`。
- 写：`insertOne`、`insertMany`、`insert`、`updateOne`、`updateMany`、`update`、`replaceOne`、`deleteOne`、`deleteMany`、`remove`、`findOneAndUpdate`、`findOneAndReplace`、`findOneAndDelete`、`findAndModify`、`bulkWrite`。
- 结构：`createIndex`、`createIndexes`、`ensureIndex`、`dropIndex`、`dropIndexes`、`hideIndex`、`unhideIndex`、`drop`、`renameCollection(新名, dropTarget?)`。
- 管理：`validate(options?)`、`reIndex()`。

库方法：`getCollectionNames()`、`getCollectionInfos(filter?, options?)`、`createCollection(名, options?)`、`createView(名, 源, pipeline, options?)`、`dropDatabase()`、`stats(scale?)`、`getName()`、`version()`、`serverStatus(options?)`、`hostInfo()`、`serverBuildInfo()`、`serverCmdLineOpts()`、`hello()` / `isMaster()`、`currentOp(filter?)`、`killOp(opid)`、`getProfilingStatus()`、`setProfilingLevel(level, options?)`、`getLogComponents()`、`aggregate(pipeline, options?)`（库级聚合，如 `$currentOp`、`$listLocalSessions`）、`runCommand(cmd, options?)`、`adminCommand(cmd)`、`getUsers(options?)`、`getUser(名)`、`createUser(doc)`、`updateUser(名, doc)`、`dropUser(名)`、`dropAllUsers()`、`changeUserPassword(名, 口令)`、`grantRolesToUser`、`revokeRolesFromUser`、`getRoles(options?)`、`getRole(名, options?)`、`createRole`、`updateRole`、`dropRole`、`dropAllRoles()`、`grantPrivilegesToRole`、`revokePrivilegesFromRole`、`grantRolesToRole`、`revokeRolesFromRole`、`fsyncLock()`、`fsyncUnlock()`。

### 5.3 切分（服务端 `mshell.Split` 与前端 `src/drivers/mongodb/split.ts` 同一规则，共用用例 `internal/driver/mongodb/mshell/testdata/split_cases.json`）

- 顶层（不在括号、字符串、模板字符串、正则、注释里）的 `;` 结束一条语句。
- 顶层换行结束一条语句，除非：这一行最后一个有效字符是续行符号（`. , ( [ { + - * / % = : ? & | ! < > ~ ^`），或下一个非空、非注释行以 `.` 开头（方法链换行）。
- `//` 行注释与 `/* */` 块注释不单独成句；语句文本不含首尾的注释与空白，`原文[start:end] == text`。
- 正则字面量：`/` 前一个有效记号是标识符、数字、字符串、`)`、`]`、`}` 时是除号，否则是正则开始。

### 5.4 结果

| 语句 | 结果 |
|---|---|
| `find`、`findOne`、`aggregate`、`getIndexes`、`show dbs/collections/users/roles/profile`、`getCollectionInfos` | `rows`，`model=document`；列 = 首批文档顶层字段的并集，`_id` 在前；续取按首批的列对齐，后来才出现的字段在整篇文档里看得到。`find` / `findOne` 对普通集合给出 `editable{key:["_id"]}`（只读会话、视图、投影里有表达式或排除了 `_id` 时不可编辑） |
| `countDocuments`、`estimatedDocumentCount`、`count`、`itcount`、`size`、`dataSize`… | `text`（数字） |
| `distinct`、`getCollectionNames`、`getIndexKeys`、`stats`、`runCommand`、`explain` 及其他命令 | `doc`（展示用 JSON） |
| 写入 | `doc`（与 mongosh 相同的回执：`acknowledged`、`insertedId(s)`、`matchedCount`、`modifiedCount`、`upsertedId`、`deletedCount`），同时填 `affected` |
| `use`、`BEGIN` 等 | `exec` |

- 执行计划（`/sessions/{sid}/explain`）：把语句包成 `{explain: <命令>, verbosity: "executionStats"}`（写命令的 explain 不会写数据），返回 `format=json`。
- 超时：会话的 `Timeout` 同时作为客户端超时与读命令的 `maxTimeMS`。
- 取消：取消客户端等待，并对本会话的服务器会话执行 `killSessions`（结束该会话在服务器上的全部操作与游标），随后换一个新的服务器会话。手动事务里取消会让事务回滚。
- 每个控制台会话持有一个服务器会话（因果一致性与事务）；`Close` 时中止未提交的事务、关闭游标、结束会话。
- 整篇文档：会话最多保留最近结果集里的前 64 MB 文档，超出后 `document?row=` 对更后面的行报错。

### 5.5 手动事务

`BEGIN` 后同一会话里的命令都在事务里执行（读偏好强制 primary），`COMMIT` 提交、`ROLLBACK` 回滚；事务里不能执行 `use`、建删集合以外的 DDL 以服务器规则为准。单机报「单机 MongoDB 不支持事务（需要副本集或分片集群）」。

## 6. 分类、只读与安全

分类（`sqlclass.Info`，语言 `mongo`）：

| Kind | 语句 |
|---|---|
| Read（`ReturnsRows=true`） | 读方法与读游标修饰、`explain`、`show …`、`db`、`getCollectionNames`、`stats` 类、`serverStatus`、`hostInfo`、`version`、`currentOp`、`getProfilingStatus`、`getUsers` / `getRoles`、`rs.status/conf/hello`、`sh.status`，以及 `runCommand` / `adminCommand` 里的只读命令白名单（`ping`、`buildInfo`、`hello`、`isMaster`、`serverStatus`、`hostInfo`、`listCollections`、`listIndexes`、`listDatabases`、`dbStats`、`collStats`、`dataSize`、`count`、`distinct`、`find`、不含 `$out`/`$merge` 的 `aggregate`、`explain`、`connectionStatus`、`getCmdLineOpts`、`getParameter`、`getLog`、`top`、`usersInfo`、`rolesInfo`、`replSetGetStatus`、`replSetGetConfig`、`listShards`、`balancerStatus`、`getDefaultRWConcern`、`listCommands`、`whatsmyuri`、`lockInfo`、`connPoolStats`、`dbHash`、`currentOp`、`profile: -1`、`getShardMap`、`features`、`buildinfo`、`hostinfo` 等） |
| DML | `insert*`、`update*`、`replace*`、`delete*`、`remove`、`findOneAnd*`、`findAndModify`、`bulkWrite`、带 `$out` / `$merge` 的 `aggregate`，命令 `insert`、`update`、`delete`、`findAndModify` |
| DDL | `createCollection`、`createView`、`createIndex(es)`、`dropIndex(es)`、`hideIndex`、`unhideIndex`、`drop`、`renameCollection`、`dropDatabase`，命令 `create`、`createIndexes`、`dropIndexes`、`drop`、`collMod`、`renameCollection`、`dropDatabase` |
| Admin | 账号与角色、`killOp`、`setProfilingLevel`、`fsyncLock/Unlock`、`validate`、`reIndex`、`rs.stepDown`，命令 `killOp`、`killCursors`、`killSessions`、`setParameter`、`compact`、`fsync`、`logRotate`、复制与分片管理命令 |
| Tx / Session | `BEGIN` 等为 Tx；`use` 为 Session（`Keyword=USE`） |
| Other | 解析失败、不认识的命令（按写处理，只读会话拒绝） |

- **Forbidden（任何人、任何档位都不执行）**：任何位置出现的 `$where`、`$function`、`$accumulator`；`mapReduce`、`db.eval`、`load`、`runProgram` 等执行 JavaScript 或读写服务器文件的方法；命令 `eval`、`$eval`、`mapReduce`、`group`、`applyOps`、`doTxn`、`shutdown`、`configureFailPoint`、`sleep`、`copydb`、`clone`、`cloneCollection`、`emptycapped`、`godinsert`；写 `system.js`。
- **Confirm（任何档位逐条确认，MCP 与定时任务一律拒绝）**：`dropDatabase`（含命令形式）、`dropAllUsers` / `dropAllRoles`（含 `dropAllUsersFromDatabase`、`dropAllRolesFromDatabase`）、`rs.stepDown` / `replSetStepDown`、`replSetReconfig`、`replSetResizeOplog`、带 `lock` 的 `fsync` / `fsyncLock`、`setFeatureCompatibilityVersion`、`removeShard`、`killAllSessions`。
- **Dangerous**：没有过滤条件的 `deleteMany` / `remove` / `updateMany` / `update(multi)`、`drop`、`dropIndex(es)`、`$out`（整个替换目标集合）、`renameCollection` 的 `dropTarget`、删账号与角色、`killOp`。
- 引用的对象（AI 白名单 `库.集合`）：集合方法的集合（`getSiblingDB` 指定的库）、`$lookup.from`、`$graphLookup.from`、`$unionWith`、`$out`、`$merge.into`（含嵌套 pipeline 与 `$facet`）、命令里的集合名。列出库或集合、`currentOp`、`getLog`、`usersInfo` 等会暴露别的对象的命令，以及写法无法完整解析的，`TablesComplete=false`（有白名单时拒绝）。

只读（docs/drivers.md §6「命令白名单 + 只读凭据」）：

- 只读会话（查看者、连接设为只读、智能体的只读工具）里，驱动按自己的分类再检查一遍，不是 Read 的一律返回 `ErrReadOnly`；`runCommand` 只放行上面的只读命令白名单。
- 填了只读凭据时只读会话与表格浏览用它登录（单独的连接池），服务器侧再挡一层；建议用「一键只读用户」生成（`read` 或 `readAnyDatabase` 角色）。
- 没有只读凭据时只靠白名单，连接设置里给出风险提示。

## 7. 表格浏览与编辑

### 7.1 浏览

- `where` 过滤器、`order_by` 排序、`projection` 投影都按 shell 字面量解析（因此严格 JSON、Extended JSON 包装对象、`ObjectId("…")`、`ISODate("…")`、`/正则/` 都可以写），再把 Extended JSON 包装对象还原成 BSON 类型。过滤器里的 `$where`、`$function`、`$accumulator` 拒绝。
- 分页 `skip` / `limit`；没有 `order_by` 时按自然顺序（与 mongosh 一致）。`count` 用 `countDocuments`。
- 列与单元格见 §4。普通集合可编辑（键 `_id`）；视图、只读会话不可编辑。

### 7.2 变更（`/data/apply`）

| op | 命令 |
|---|---|
| `update` | `updateOne({_id: <键>, <old 里每个字段等值>}, {$set: …, $unset: …})`；`$none` 表示删字段；`old` 里 `null` 按 `{$type: "null"}`、`$none` 按 `{$exists: false}` 匹配；截断的旧值跳过比较 |
| `insert` | `insertOne`（`values`，没有 `_id` 时生成 ObjectId）；`args.doc` 为 Extended JSON 文本时按文本插入（字段顺序保留） |
| `replace` | 整篇替换（文档编辑器）：`args.doc` 新文档、`args.old` 旧文档（都是 Extended JSON 文本）；`replaceOne({_id, $expr: {$eq: ["$$ROOT", {$literal: <旧文档>}]}}, <新文档>)` |
| `delete` | `deleteOne({_id: <键>})` |

- 乐观并发：`matchedCount != 1` 报「第 N 处修改没有生效：该行已被别人修改或删除，请刷新后重试」。
- 副本集与分片集群：整批在一个事务里执行（`atomic=true`），失败整体回滚、`applied=0`。单机（或服务器拒绝事务时）逐条执行，`atomic=false`，报告已执行的条数与失败的那一条。
- 字段名含 `.` 或以 `$` 开头时改用聚合管道更新（`$setField` / `$unsetField`，需要 MongoDB 5.0+），旧值比较用 `$getField`。
- `_id` 是子文档时，先按各子字段找到文档、再用库里原样的 `_id` 精确定位。
- 预览（`dry_run`）只生成命令文本，不连库。
- `/data/cell` 的 `column` 为空时返回整篇文档（`$json`，Lemi 文档 JSON，字段顺序不变），文档编辑器用它。

### 7.3 网页版（`lemi-console/src/drivers/mongodb`）

驱动特有的界面按 `src/drivers/registry.ts` 的 `registerDriverUI`（与 Elasticsearch 同一套接口）登记在 `ui.ts`：

- 整篇文档（`DocEditor.vue`，表格页与控制台结果的行菜单 `rowMenu`：可编辑时「编辑整篇文档」「复制为新文档」，只读时「查看整篇文档」；集合节点菜单 `menu`：「用 JSON 新增文档」）：取整篇文档的原文（不经过 `JSON.parse`，用保序的 JSON 解析 `ordered.ts`，字段顺序与数字原文都不变），改完后提交 `replace`（`args.old` 为取回时的紧凑原文，整篇比较做乐观并发，别人改过就报冲突）；新增与复制提交 `insert` 的 `args.doc`（复制时去掉 `_id`）。编辑器里只认标准 JSON（Extended JSON 的 `$oid`、`$date`、`$numberLong` 等包装照常写），不合法时标出行列。逐个字段的修改仍在表格里做。
- 结构页（`StructurePage.vue`，`structure`，替换通用的只读结构标签）：字段类型分布；索引表（键、唯一、稀疏、隐藏、TTL、部分索引条件、其他选项，`_id_` 只读）；校验规则编辑器与级别、动作；集合选项（JSON）。只把改了的部分放进 `spec`，先预览命令（含警告）再执行；视图、GridFS 桶与只读连接只能查看。
- 控制台：高亮与补全（`lang.ts`：`db.` 后补集合与库方法，名字不是标识符的集合补成 `getCollection("…")`；集合后补集合方法；调用后补游标方法；对象里补当前集合的字段名与操作符；`"$` 后补字段引用；禁止的方法不出现在补全里）、切分（`split.ts`）、格式化（`format.ts`：只改空白，放得下 80 列的对象写成一行，放不下的逐项换行，很长的方法链在点号前换行；有注释、`use` / `show`、括号不配对的语句原样保留）、文档结果默认 JSON 视图（`LanguageSpec.docView`）。
- 执行前确认（`LanguageSpec.danger`，`danger.ts`，任何环境都确认）：删库、删集合、删索引、无条件的 `deleteMany` / `remove` / `updateMany`、删用户与角色、`killOp`、`rs.stepDown`、`fsyncLock`、改名覆盖目标集合，以及 `runCommand` / `adminCommand` 里的同类命令。只看记号，字符串与注释里的字样不算；服务端的分类照样检查。
- 通用管理动作的参数（`actionFields`，在 `DriverUI` 上新增的可选项，通用的动作对话框先问驱动）：新建库要同时填第一个集合；新建集合可填选项 JSON；新建索引的键按 JSON 原文传（`ActionField.raw`，复合索引的键顺序不丢）。

## 8. 结构与设计器

`GET /databases/{db}/tables/{集合}` 返回 `CollectionInfo`：

- `kind`：`collection` / `view` / `timeseries` / `gridfs`；`key`：普通集合为 `["_id"]`。
- `fields`：`$sample` 抽样 1000 篇（视图用 `find().limit(1000)`），按点号路径统计（深入子文档与数组里的子文档，最多 4 层），类型名用 `$type` 的别名（`string`、`int`、`long`、`double`、`decimal`、`bool`、`objectId`、`date`、`null`、`object`、`array`、`binData`、`regex`、`timestamp`、`minKey`、`maxKey`、`javascript` …），占比 = 该类型出现的文档数 / 抽样数；`sample` 是第一个非空值（单元格编码，截断到 200 字节）。
- `indexes`：`listIndexes`；`ttl` = `expireAfterSeconds`，`partial` = `partialFilterExpression`，`options` 为其余选项（`collation`、`hidden`、`weights`、`default_language`、`2dsphereIndexVersion`、`wildcardProjection` 等）。
- `validator`：校验规则（Lemi 文档 JSON）；`settings`：集合选项（`capped`、`size`、`max`、`collation`、`timeseries`、`expireAfterSeconds`、`clusteredIndex`、`changeStreamPreAndPostImages`、`validationLevel`、`validationAction`、视图的 `viewOn` 与 `pipeline`）。
- `stats`：`$collStats.storageStats`（取不到时退回 `collStats` 命令）的 `count`、`size`、`storageSize`、`totalIndexSize`。
- `extra`：`type`、`uuid`、`read_only` 等。

设计器（`POST /designer`）的 `spec`（`table` 为空表示新建集合，名称在 `spec.name`）：

```jsonc
{
  "name": "orders",                       // 只在新建时用
  "indexes": [                            // 期望的全部索引（不含 _id_）；不在这里的现有索引会被删除
    {"name": "user_1_created_-1", "keys": {"user": 1, "created": -1}, "unique": false, "sparse": false,
     "ttl": null, "partial": null, "hidden": false, "options": {"collation": {"locale": "zh"}}}
  ],
  "validator": {"$jsonSchema": {…}},      // null = 去掉校验规则；不传 = 不改
  "validation_level": "strict",           // strict | moderate | off
  "validation_action": "error",           // error | warn
  "options": {"capped": true, "size": 1048576, "max": 1000, "timeseries": {…}, "collation": {…},
              "expireAfterSeconds": 86400, "changeStreamPreAndPostImages": {"enabled": true}, "clusteredIndex": {…}}
}
```

- 现有集合：索引按名称比较——新名称 `createIndexes`，没有的 `dropIndexes`，定义变了先删后建（预览里提示重建期间没有这个索引），只改 `hidden` 或 `ttl` 用 `collMod`；校验规则、校验级别与动作、`expireAfterSeconds`、`changeStreamPreAndPostImages`、固定集合的 `size` / `max`（6.0+）用 `collMod`；建集合时才能定的选项（`capped`、`timeseries`、`collation`、`clusteredIndex`）变了报错。
- 新建：`createCollection(名, 选项与校验规则)` 后逐个 `createIndex`。
- 步骤文本是 mongo shell 语句；不在同一事务里（`atomic=false`）。
- 比较索引时，期望里写了的选项与现有的一致即可（子文档只比较写了的字段，服务器补全的 `collation` 等不算变化）；服务器自己加的字段（`v`、`textIndexVersion`、`2dsphereIndexVersion`、`weights`、`default_language`、`language_override` 等）期望里没写不算变化。网页版结构页把 `CollectionInfo` 里的索引原样回填，不改动时提交不产生任何命令（测试覆盖文本、TTL、部分、排序规则、隐藏、复合、通配、唯一稀疏索引）。已知限制：浏览器的 `JSON.parse` 会把像整数的字段名（例如 `"2023"`）挪到对象最前面，这样的复合索引键在结构页里会被当成「定义变了」，预览里会提示先删后建，可以取消后改在控制台里操作。

对象管理动作（`POST /actions`）：`new_collection`（`name`，可带 `options`：集合选项的 JSON 文本，例如 `{"capped": true, "size": 1048576}`，字段顺序原样保留；不能带 `viewOn` / `pipeline`，`$where` 等照样拒绝）、`create_database`（`name`，可带 `collection`；也接受 `库名.集合名`；MongoDB 的库在第一个集合创建时才存在）、`drop_database`、`drop`（视图、GridFS 桶同时删 files 与 chunks）、`truncate`（`deleteMany({})`，`count` 为估算文档数）、`rename`（`new_name`，同一个库内）、`new_index`（`name` + `body`：索引键对象，或 `{"keys": {…}, "unique": true, …}`）。

## 9. 监控（`MonitorProvider`）

| 分区 | Kind | 来源 |
|---|---|---|
| `status` 状态 | metrics，5 秒 | `serverStatus` |
| `processes` 当前操作 | table，5 秒，管理者 | `$currentOp {allUsers: true}`；动作 `kill` = `killOp`（行键 `opid`，分片集群为 `分片:编号`） |
| `repl` 副本集 | table，10 秒 | `replSetGetStatus` 的成员（状态、健康、延迟、心跳）；不是副本集时不出现 |
| `variables` 参数 | kv | `getParameter: "*"` 与 `getCmdLineOpts` 的 `parsed`（前缀 `cmdline.`），嵌套键用点号展开 |
| `sizes` 集合大小 | table | 遍历库与集合的 `$collStats.storageStats`（最多 2000 个集合，按大小取前 `limit` 个，默认 100） |
| `slow` 慢查询 | table，管理者 | 打开了 profiler 的库的 `system.profile`（`millis` 降序），加上 `getLog: "global"` 里的 `Slow query` 日志 |

`status` 的指标（`values` 的键）：

| 键 | 含义 | 单位 | 曲线 |
|---|---|---|---|
| `op_query`、`op_getmore` | opcounters.query / getmore | ops，速率 | 读 |
| `op_insert`、`op_update` | opcounters.insert / update | ops，速率 | 写 |
| `op_delete`、`op_command` | opcounters.delete / command | ops，速率 | 删除与命令 |
| `conn_current`、`conn_active` | connections.current / active | count | 连接 |
| `net_in`、`net_out` | network.bytesIn / bytesOut | bytes_rate | 网络 |
| `mem_resident`、`mem_virtual` | mem.resident / virtual（MB 换成字节） | bytes | 内存 |
| `cache_used`、`cache_dirty` | wiredTiger.cache 的 bytes currently in the cache / tracked dirty bytes in the cache | bytes | 缓存 |
| `queue_readers`、`queue_writers` | globalLock.currentQueue.readers / writers | count | 排队 |
| `doc_returned`、`doc_inserted` | metrics.document.returned / inserted | ops，速率 | 文档 |

## 10. 账号（`AccountAdmin`）

- 列表：用户与自定义角色在一张表里，列 `kind`（用户 / 角色）、`name`、`db`、`roles`、`mechanisms`（用户）、`privileges`（角色的权限数）；键 `kind`、`name`、`db`。数据来自 `usersInfo: {forAllDBs: true}` 与各库的 `rolesInfo: {showPrivileges: true}`（只列自定义角色）；没有全局权限时退回当前认证库。
- 详情：重建该账号的 shell 语句（口令打码）与授权清单。
- 操作（步骤文本为 shell 语句，口令打码为 `******`）：

| op | 范围 | 字段 | 命令 |
|---|---|---|---|
| `create_user` | 列表 | `name`、`db`（默认 admin）、`password`、`roles`、`mechanism` | `createUser` |
| `readonly_user` | 列表 | `name`、`password`、`scope_db`（空 = 全部库） | `createUser`，角色 `readAnyDatabase@admin` 或 `read@<库>` |
| `create_role` | 列表 | `name`、`db`、`privileges`（JSON 数组）、`roles` | `createRole` |
| `password` | 行（用户） | `password` | `updateUser {pwd}` |
| `grant` / `revoke` | 行 | `roles` | `grantRolesToUser` / `revokeRolesFromUser`（角色为 `…ToRole`） |
| `grant_privileges` / `revoke_privileges` | 行（角色） | `privileges` | `grantPrivilegesToRole` / `revokePrivilegesFromRole` |
| `drop` | 行（危险） | — | `dropUser` / `dropRole` |

`roles` 的写法：`read@app, readWrite@reporting, clusterMonitor@admin`（`角色@库`，省略库 = 账号所在库），或 JSON 数组 `[{"role": "read", "db": "app"}]`。口令至少 8 位。

## 11. 导入导出与备份

### 11.1 界面导入导出（主干通用实现）

- 集合 / 查询结果导出 JSON（Extended JSON 数组）、NDJSON、CSV、TSV、Excel、Markdown；不能导出 SQL。
- 导入 JSON 数组、NDJSON（mongoexport 的输出可以直接导入，relaxed 与 canonical 都认）、CSV / TSV / Excel（按映射，值为文本）。每 500 篇一批调用 `ApplyData`；副本集上每批是一个事务。主干解析时字段顺序丢失：顶层 `_id` 在前、其余按名称排序。

### 11.2 自研包 `.lemimongo`（备份方式 `lemi`）

tar 包，按顺序：

```
<库>/<集合>/meta.json       集合元数据：{"format": "lemimongo/1", "db", "name", "type", "options", "indexes"}，canonical Extended JSON
<库>/<集合>/000001.ndjson   每行一篇文档，Extended JSON v2 canonical，按 _id 升序；每段不超过 16 MB，依次编号
…（每个集合先 meta 再各段数据，视图只有 meta）
lemimongo.json              包清单（最后一项）：格式、工具、服务器版本、时间、每个库每个集合的类型、文档数、索引数与内容哈希
```

- 路径里的库名、集合名用 URL 路径转义（`url.PathEscape`），读包时只把路径当作标识，真正的名字取 meta 里的 `db`、`name`。
- 往返要求逐值一致：canonical Extended JSON 精确表达全部 BSON 类型（int32 / int64 / double 区分、`-0`、`NaN`、`±Infinity`、decimal128 的指数、日期毫秒、binary 子类型、正则选项），导入后每篇文档的 BSON 字节与原文档相同（测试逐篇比对）。已知例外：带非标准载荷的 NaN 会规范成标准 NaN。
- 内容哈希（`hash_algorithm = sha256-bson-sum`）：每篇文档原始 BSON 字节的 SHA-256 视为 256 位无符号整数，全部相加取模 2^256，十六进制。与文档顺序无关，所以同样能用于 mongodump 归档（归档里是自然顺序）。文档数一并比对。
- 时序集合按普通查询导出测量值（不是内部的桶），导入时按原选项建时序集合再插入；服务器返回测量值时会调整字段顺序，所以时序集合只记文档数、不算内容哈希，校验时只比对文档数。
- 导出按 `_id` 升序读（`hint: {_id: 1}`），视图只导定义，GridFS 的 files / chunks 按普通集合导出，`system.*` 集合不导出（`system.views`、`system.users` 等由定义重建或不属于库数据）。导出不是单一时间点的快照：导出期间被修改的文档可能处于修改前或修改后（与 mongodump 不带 `--oplog` 相同）。
- 导入：先建集合（带选项与校验规则；时序、固定、聚簇集合按原选项），再按批插入（每批最多 1000 篇或 16 MB），最后建索引；目标集合已存在时先删除（还原前的预检要求输入库名确认）。视图在该库全部集合之后创建。
- datadump 另提供 mongoexport JSON 的导入函数（NDJSON 或 `--jsonArray`，relaxed 与 canonical 都认，字段顺序保留），供以后的整库导入界面使用。

### 11.3 官方工具（备份方式 `mongodump`）

- 工具族 `mongo`：MongoDB Database Tools（`mongodump`、`mongorestore`），一个版本通用于全部服务器版本（取清单里最新的）。当前 100.20.1，五个平台：linux-amd64（官方 rhel70 构建，glibc 2.17 起）、linux-arm64（官方 amazon2 构建，glibc 2.26 起）、darwin-amd64、darwin-arm64、windows-amd64。
- 官方的 Linux 程序**不是**完全静态的：除 glibc 外还动态链接 Kerberos 库（`libgssapi_krb5.so.2`、`libkrb5.so.3`）。服务器上要有它们（Debian / Ubuntu：`apt install libgssapi-krb5-2`；RHEL / Rocky / Alma：`dnf install krb5-libs`）；缺少时 mongodump 启动失败，错误信息里给出这条提示，界面上照样可以改用 `lemi` 方式。Lemi 的 Docker 运行镜像需要在 `apt-get install` 里加上 `libgssapi-krb5-2`（属于 docker/Dockerfile，留给镜像负责人）。
- 发布：`.github/workflows/mongo-tools.yml` 手动触发 → 从官方 `https://downloads.mongodb.org/tools/db/release.json` 取下载地址与官方 SHA-256 → 下载并校验 → `scripts/extract-mongo-tools.sh` 只取 `bin/mongodump`、`bin/mongorestore` 与 `LICENSE.md`、`THIRD-PARTY-NOTICES`，可复现地打包成 `mongo-tools-<版本>-<平台>.tar.gz`（固定时间戳与属主、`gzip -n`，同样的输入在 ubuntu-24.04 上总是得到同样的字节）→ 与仓库清单里已有的 SHA-256 比对（不一致就失败，不发布）→ 发布到 `tools-mongo-<版本>` Release，并汇总出 `families.mongo` 清单片段。仓库里的清单条目是在同样的环境（`ubuntu:24.04` 容器）里用同一个脚本生成的。
- 备份：`mongodump --config=<临时文件> --archive --gzip --readPreference=primaryPreferred [--db=<库>]`。mongodump 一次只能导出一个库（`--db`）或全部库（`--nsInclude` 只有 mongorestore 有）：计划只选了一个库时带 `--db`；选了多个库或不选时导出全部库（不含 `local`），备份记录里写一条警告，还原时用 `--nsInclude` 只还原选中的库。时序集合在归档里是内部的桶格式，清单里不列（不比对文档数与哈希），备份时写一条警告；mongorestore 能原样还原它们，Lemi 自研的归档还原跳过它们并给出警告。配置文件（0600，用完删除）只写 `uri`（含口令）；CA、客户端证书私钥写成同目录的临时文件。连接经 `env.Forward` 开 127.0.0.1 随机端口转发到当前主节点（读偏好是 secondary 类时转发到一个从节点），连接串带 `directConnection=true`。经转发时 TLS 只校验 CA、不校验主机名（`--tlsAllowInvalidHostnames`），可用性里给出这条提示。
- 写出归档的同时在后台解析归档流（gzip → mongodump 归档格式），得到每个集合的文档数与内容哈希写进清单；解析失败只记警告、不影响备份本身。
- 还原：优先 `mongorestore --config=<临时文件> --archive --gzip --drop --stopOnError --bypassDocumentValidation --nsInclude=<库>.* [--nsFrom/--nsTo 库名映射]`（跳过文档校验：备份里的文档在源库里本来就存在，校验规则可能是后来加的）；本平台没有工具时用 Lemi 自研的归档还原（按归档里的元数据建集合与索引、插入文档）；还原对话框也可以直接选 Lemi 自研的归档还原。
- 校验（两种方式相同）：还原到校验连接上的 `lemi_verify_<随机>_<序号>` 临时库（校验连接不能设为只读），逐集合比对文档数与内容哈希（清单里没有哈希的只比文档数），还原后缺少的集合与多出来的集合都算不一致（mongodump 方式下多出来的时序集合除外，见上），结束时一定删除临时库（即使已取消或失败），删除失败写进校验结果。

### 11.4 备份范围、映射与预检

- 计划可选库；不选 = 全部用户库（不含 `admin`、`config`、`local`）。
- 库名映射：目标库名按 MongoDB 规则校验（不含 `/\. "$*<>:|?`，不超过 63 字节），不能两个库还原到同一个目标。
- 预检：目标库已有集合时要求输入库名确认（还原会先删除同名集合）。
- 网页版：建计划时库清单取对象树根层的库（非关系库没有 `/databases`）；还原向导里 mongodump 的备份可选 mongorestore 或 Lemi 自研的归档还原，两种都能改库名；备份方式与校验连接的说明按驱动显示（`backup.methodHelp.lemi_mongodb`、`backup.form.verifyConnHelpMongo`）。MongoDB Database Tools 在第一次用 mongodump 备份时按清单自动下载；实例管理员也可以在「设置 → 数据库工具」的 MongoDB 分区下载、删除，或指定服务器上已安装的 mongodump、mongorestore（两个都要指定）。

## 12. AI 与 MCP

- 语言 `mongo`，示例 `db.users.find({ age: { $gt: 18 } }).limit(20)`；环境块按这个写法提示模型。
- `run_query` 只接受一条 Read 语句；`explain_query` 走 §5.4 的执行计划；`describe_tables` 给出抽样字段、索引、校验规则；`list_tables` 列出集合、视图、GridFS 桶。
- 白名单写法 `库.集合`（集合名可以带点，按第一个点分开），通配同 docs/drivers.md §2。

## 13. 测试

- `mshell`：切分（与前端共用用例文件）、解析、字面量与构造器、分类、恶意输入（`$where`、函数、模板替换、原型链与全局对象、深层嵌套、超长输入）全部不执行任何 JavaScript。
- 集成测试连真实服务器（Docker：`docker.1panel.live/library/mongo:6`、`:7`、`:8`，单机与单节点副本集，容器名 `lemi-mongo-*`），环境变量指定，没有设置时跳过：`LEMI_TEST_MONGO`（单机，带认证的连接串，测试用户要有 root 权限）、`LEMI_TEST_MONGO_RS`（单节点副本集的连接串，事务、副本集监控与 BSON 往返的副本集一遍）、`LEMI_TEST_MONGO_TOOLS`（官方 Database Tools 解压后的目录，里面有 `bin/mongodump`；设置了才跑 mongodump 备份还原与归档交叉测试）。覆盖全部 BSON 类型往返、控制台、只读拒绝、编辑的乐观并发与事务、设计器、对象动作、监控、账号、经 HTTP 的端到端（`integration_http_test.go`）、智能体工具与 MCP 的确认（`integration_ai_test.go`）、网页版面板用到的接口约定（`integration_ui_test.go`：整篇文档原文往返、结构页原样回填索引不产生命令等）、`.lemimongo` 导出导入往返（随机文档 + 10 万篇大集合）、mongodump / mongorestore 交叉与归档解析、备份还原与校验。
- 网页版（vitest，`src/drivers/mongodb/mongodb.test.ts`）：与服务端共用的切分用例、格式化只改空白、补全、保序 JSON、执行前确认、驱动界面登记。
- CI：`.github/workflows/build.yml` 的 `mongo-test` 任务用 `mongo:6`、`:7`、`:8` 服务容器各跑一遍（副本集另起容器并 `rs.initiate`，官方 Database Tools 按清单版本下载并核对官方 SHA-256）。
