# PostgreSQL 驱动

本文是 `docs/drivers.md` 的 PostgreSQL 细节（驱动 ID `postgres`，查询语言 `sql:postgres`）。代码在
`lemi-service/internal/driver/postgres`、`internal/sqlsplit/postgres.go`、`internal/sqlclass/postgres.go`、
`internal/sqldump/pg_*.go`、`internal/dumptools/postgres.go`，前端专属代码在 `lemi-console/src/drivers/postgres/`。
契约没写清、这里按「最安全、最易回退」自行决定的地方都标了「决定」。

## 1. 支持范围

- 服务器：PostgreSQL 12–18（CI 跑 13–18 全部主版本）。
- PG 协议兼容的数据库（CockroachDB、Greenplum、openGauss、KingbaseES、Amazon Aurora/RDS、Supabase、Neon 等）可以连接、
  浏览、查询、编辑；它们的系统目录与 PostgreSQL 有差异，结构设计器、监控、账号、自研导出与 pg_dump 备份不保证可用，
  遇到不支持的系统视图或函数时给出原始错误，不做猜测性的兼容分支。服务器信息里 `product` 按 `version()` 识别
  （`PostgreSQL` / `CockroachDB` / `Greenplum` / `openGauss` / `KingbaseES`），界面可据此提示。
- 驱动：`github.com/jackc/pgx/v5`。不用 `pgx/stdlib`，而是在 pgx 之上实现了一个很薄的 `database/sql` 驱动
  （`pgsql.go`），这样通用 SQL 会话引擎（`driver.Session`）、表格、导入导出都能原样复用，同时把下面几件事握在自己手里：
  - **一次只执行一条语句**：没有参数的语句也走扩展查询协议（`Parse/Bind/Execute`），服务器本身拒绝一次塞进多条语句，
    `SET x; DELETE ...` 这类拼接在协议层就失败（与 MySQL 驱动关闭 multiStatements 等价，不靠猜 SQL）。
    pgx 默认在没有参数时改用简单查询协议（允许多条语句），这里绕开了它。
  - **结果一律取文本格式**：每个值都是服务器的原始文本表示（见 §4），只有 bytea 解成字节。
  - **`?` 占位符**：主干（`conns`）生成的语句用 `?`，驱动在有参数且语句里没有 `$n` 时，按 PG 词法（跳过字符串、
    美元引号、注释、引号标识符）把 `?` 依次改写成 `$1…$n`；数量对不上就原样交给服务器报错。
    `列 IS NOT DISTINCT FROM ?` 按参数改写成 `列 = $n`（非空）或 `列 IS NULL`（空），语义相同但能用上索引
    （PG 的 `IS NOT DISTINCT FROM` 用不了索引，按主键改一行会全表扫描）。
  - **参数超过 65535 个**（协议上限，CSV 导入的宽表可能碰到）：改为把参数按类型安全地内联成字面量再执行
    （字符串单引号并双写、`standard_conforming_strings=on` 已在连接参数里固定、二进制写 `'\x..'`）。
  - **禁止项**（§8）在驱动这一层拦截，所有路径（控制台、表格、导入、智能体）都经过它。被拒绝的语句返回
    `*postgres.GuardError`（只影响这一条语句，连接继续可用；导入器据此区分「被拒绝」与服务器报错）。
  - **连接归还前清理**：执行过改变会话状态的语句（SET、SET ROLE、PREPARE、临时表、咨询锁、DO/CALL 等）的连接，
    下次从池里取出前先回滚未结束的事务并 `DISCARD ALL`，避免一个用户的 `SET ROLE` 被池带给下一个请求。

## 2. 连接表单（`Info.form`）

| key | 标签 | 类型 | 默认 | 说明 |
|---|---|---|---|---|
| host | 主机 | text | | 必填 |
| port | 端口 | number | 5432 | |
| user | 用户名 | text | | 必填 |
| password | 口令 | password（加密） | | |
| database | 默认数据库 | text | postgres | 连接设置里的默认库（catalog）；`ConnConfig.Catalog` 为空时连它 |
| show_all_databases | 显示全部数据库 | bool | false | 对象树根层显示全部数据库（catalog 节点），否则只显示默认库的模式 |
| tls_mode | 加密方式（sslmode） | select | prefer | disable / allow / prefer / require / verify-ca / verify-full，语义同 libpq |
| tls_ca | CA 证书（PEM） | textarea | | verify-ca / verify-full；没填用系统根证书。require 模式填了 CA 时按 verify-ca 校验（同 libpq） |
| tls_cert / tls_key | 客户端证书 / 私钥（PEM） | textarea / 加密 | | 证书认证；不支持带口令的私钥 |
| application_name | 应用名 | text | Lemi | 出现在 `pg_stat_activity` |
| search_path | 搜索路径 | text | | 空 = 服务器默认；例如 `app, public` |
| timezone | 会话时区 | text | | 空 = 服务器默认；例如 `Asia/Shanghai`、`+08:00`；timestamptz 按它显示与写入 |
| connect_timeout | 连接超时（秒） | number | 15 | 1–120 |

字段名与 MySQL 一致的沿用同名（`tls_*`、`timezone`、`connect_timeout`），证书走同一套 PEM 文本字段。

连接参数的安全处理（决定）：
- pgx 解析配置时会读 Lemi 进程的 `PG*` 环境变量、`~/.pgpass`、`pg_service.conf`、`~/.postgresql/*`。驱动只用一个空的
  配置串解析（`sslmode=disable`，不读证书文件），随后**整体覆盖**主机、端口、用户、口令、库、TLS、回退地址、运行参数、
  校验函数、Kerberos 等全部字段，环境与本机文件不会影响连接目标、口令或 TLS。唯一例外：环境里的 `PGSERVICE`
  指向不存在的服务时解析会报错（错误信息会说明）。
- 主机名不在本机解析（`LookupFunc` 原样返回），交给 Lemi 的拨号器：经 SSH 隧道时由跳板机解析，直连时由网络策略
  解析并按实际 IP 校验（防 DNS 重绑定）。
- 启动参数（`StartupMessage`，`DISCARD ALL` 之后仍是会话默认值）：`application_name`、`DateStyle=ISO, YMD`、
  `IntervalStyle=postgres`、`extra_float_digits=3`、`bytea_output=hex`、`standard_conforming_strings=on`、
  `client_encoding=UTF8`，以及表单里的 `search_path`、`TimeZone`；连接设为只读时另加 `default_transaction_read_only=on`。
  `search_path` 与时区先做字符白名单检查再放进启动参数。

## 3. 层级映射与对象树

| Lemi | PostgreSQL |
|---|---|
| catalog | 数据库（`pg_database`）。不同数据库不能跨库查询，每个 catalog 一组独立连接池（主干按 `PoolKey{连接, catalog, 只读池}`） |
| db | 模式（schema） |
| table | 表 / 分区表 / 外部表 / 视图 / 物化视图 等对象名 |

- 驱动描述：`levels = {catalog: 数据库, db: 模式, table: 表}`（英文 Database / Schema / Table）；`Driver.DefaultCatalog(params)`
  实现 `driver.CatalogDriver`，返回连接设置里的默认数据库（没填为 `postgres`），主干据此把「空 catalog」与「默认库的名字」
  归为同一组连接池。驱动 `Open` 读 `ConnConfig.Catalog`，空时连默认库。
- `Databases()`：当前 catalog 里的模式，排除 `pg_toast*`、`pg_temp_*`；`pg_catalog`、`information_schema` 标为系统。
  带表数量与总大小。`Catalogs()`：服务器上 `datallowconn` 且非模板的数据库（编码、`datcollate`、有 CONNECT 权限时的大小）。
- `Objects(db)`：`tables`（普通表、分区表的父表、外部表；分区子表不平铺，父表 `detail` 写「分区表 · N 个分区」）、
  `views`、`matviews`、`functions`（含聚合与窗口函数，`detail` 为参数列表）、`procedures`、`sequences`、`types`
  （枚举、组合、域、范围）、`extensions`（对象装在这个模式里的扩展）、`triggers`（不含内部触发器与分区继承来的触发器）；
  `events` 恒为空。新增的分组字段加在 `driver.ObjectList` 上（`omitempty`）。
- 函数重名（重载）：`DDL(kind=function, name)` 的 name 可以是 `函数名`（返回全部重载）或 `函数名(参数类型列表)`
  （`oidvectortypes`，只返回这一个）。触发器按 `表名.触发器名` 或只写触发器名。

对象树（`(*postgres.Conn).Navigate`，实现 `driver.Navigator`）：

| 请求 | 返回 |
|---|---|
| 根层（path 为空、不带 catalog） | 连接设置了「显示全部数据库」时是 catalog 节点（`kind=catalog`，`path` 为空、`ref.catalog` 为库名，展开时带着这个 catalog 再请求根层）；否则是默认库里的模式 |
| 根层（带 catalog） | 那个数据库里的模式（`kind=database`，图标 `schema`），节点的 `ref.catalog` 与键都带上库名 |
| `[模式]` | 分组文件夹：表、视图、物化视图、函数、过程、序列、类型、触发器、扩展（`group` 为 tables / views / matviews / functions / procedures / sequences / types / triggers / extensions），只列有对象的分组，带 `children` 与 `count`，一次取完一个模式 |
| `[模式, 分组]` | 这个分组里的对象；分组不存在返回 404，模式不存在也返回 404 |
| `[模式, "tables", 表]` | 分区表的子分区（`kind=partition`，`detail` 为分区边界，子分区本身也是分区表时可展开）；更深一级用 `[子分区的模式, "partitions", 子分区]` |

- 节点键：带 catalog 时以库名开头（`库/模式/分组/对象`），否则为 `模式/分组/对象`，同一棵树里不会重复。函数与过程的键与
  `ref.table` 是 `名字(参数类型)`（DDL 接口按它取单个重载），触发器的键是 `表.触发器`，触发器名在模式里重名时 `ref.table`
  也写成 `表.触发器`。
- 双击（`open`）：表、视图、物化视图、分区打开数据；其余打开定义（`ddl`）。动作（`actions`）：catalog 为 console、refresh；
  模式为 console、refresh、erd、dump、run_sql_file、new_table；表为 data、console、design、ddl、export、dump、import、
  copy_name、truncate、drop；视图为 data、console、ddl、export、dump、copy_name；物化视图与分区为 data、console、ddl、export、
  copy_name；函数、过程、序列、类型、触发器、扩展为 ddl、copy_name。没有实现 `ObjectAdmin`（决定：物化视图、序列等的删除与
  改名在控制台里做，对象树不给 `/actions` 的管理动作，免得为每种对象拼 DROP 语句）。
- 网页版：关系库原有的节点（库、分组、表、视图、例程、触发器）沿用各模块登记的菜单，PostgreSQL 另有的节点（catalog、物化视图、
  分区、序列、类型、扩展）按动作词表出菜单，`ddl` 动作打开定义标签。各模块的菜单把节点的 catalog 带进标签参数。

## 4. 类型 → kind 与单元格编码

结果一律按服务器文本表示传（会话固定 `DateStyle=ISO`、`IntervalStyle=postgres`、`extra_float_digits=3`、
`bytea_output=hex`），写回时把同样的文本作为参数交给服务器按列类型解析。

| PostgreSQL 类型 | kind | 单元格 |
|---|---|---|
| smallint/integer/bigint、oid、xid、cid | int | 十进制文本 |
| numeric | decimal | 原文（含 `NaN`、`Infinity`） |
| real、double precision | float | 最短往返表示（`NaN`、`Infinity`、`-Infinity`、`-0`） |
| money | other | 服务器按 `lc_monetary` 格式化的文本 |
| boolean | bool | `true` / `false`（PG 原文是 t/f，转成可直接写回、也能当字面量的写法） |
| char(n)/varchar/name/"char"/uuid/citext | string | 原文 |
| text | text | 原文 |
| bytea | binary | `$bin`（解码 `\x..` 十六进制） |
| date | date | `2026-12-02`、`infinity`、`0044-03-15 BC` |
| timestamp / timestamptz | datetime | `2026-12-02 10:00:00.123456`；timestamptz 带偏移（`+08`），按会话时区 |
| time / timetz | time | `10:00:00`、`10:00:00+08` |
| interval | interval | `1 day 02:03:04` |
| json / jsonb | json | 原文字符串（不用 `$json`，见 drivers.md §4） |
| xml | other | 原文 |
| 数组（任意 `_` 类型） | array | 服务器文本 `{1,2,NULL}` |
| range / multirange | range | `[1,10)`、`{[1,2),[5,6)}` |
| point/line/lseg/box/path/polygon/circle | geometry | 文本 `(1,2)`（不是 `$bin`） |
| inet/cidr/macaddr/macaddr8 | inet | 原文 |
| bit / varbit | bit | `0101` |
| tsvector/tsquery/jsonpath/pg_lsn/txid_snapshot/regclass 等 | other | 原文 |
| 枚举 | enum | 标签原文；`TableInfo` 的列带 `enum_values` |
| 域 | 基类型的 kind | |
| 组合类型、扩展类型（hstore、PostGIS geometry …） | other | 原文（PostGIS 是十六进制 EWKB 文本） |

- 结果列的类型名（`columns[].type`）用 `pg_type.typname` 的大写，数组写成 `INT4[]`；不认识的 OID（枚举、域、扩展类型）
  在另一条池连接上查一次 `pg_type` 并缓存（3 秒超时，失败显示 `OID 12345`）。
- 表格页的列 `type` 用 `format_type()`（`character varying(255)`、`timestamp(6) with time zone`、`text[]`）。

## 5. 表格浏览与可编辑

- 键：主键 → 第一个非空唯一约束或唯一索引（无谓词、无表达式、全部列 NOT NULL）→ 不可编辑（不用 ctid：
  VACUUM FULL/更新后会变，不能当行身份）。视图、物化视图（`kind` 都是 `view`，`options.relkind` 区分）、外部表没有键时不可编辑。
- 分区表在父表上编辑，跨分区的 UPDATE 由服务器移动行（PG 11+）。
- 生成列只读（`generated` = `stored`，PG 18 的虚拟生成列为 `virtual`）；identity ALWAYS 列插入时不写值，修改会由服务器报错。
- 乐观并发：`UPDATE … WHERE 键 AND 旧值列 IS NOT DISTINCT FROM 旧值`（见 §1 的索引改写）；float、json、geometry
  不比较（主干规则）。没有相等运算符的类型（xml 等）驱动在改写时比较两边的文本（`列::text = $n::text`）。
- 新增行没有任何值时生成 `INSERT … DEFAULT VALUES`（驱动把 `() VALUES ()` 改写成它）。

## 6. 查询会话

- 初始化（`Hooks.Init`）：只读会话 `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY`；超时 `SET statement_timeout`；
  指定了库（模式）时 `Use`。
- `Use(模式)`：`SET search_path = "模式", <连接设置里的搜索路径或服务器默认>`（去重）；`Current` = `current_schema()`。
- 只读（`readonly` 能力，数据库层强制）：会话默认只读 + 每条语句包在 `BEGIN READ ONLY` … `COMMIT` 里（`WrapReadOnly`），
  语句里的 `SET transaction_read_only = off`、`SET default_transaction_read_only = off`、`RESET ALL` 都改变不了外层显式的
  只读事务；加上一次只能执行一条语句（§1），绕不过去。分类器另外拦下 `SET ROLE`、`SET SESSION AUTHORIZATION`、管理函数
  （`pg_terminate_backend` 等）。只读会话里允许会话级 `SET`（drivers.md §6）。
- 取消：`SessionID` = `pg_backend_pid()`，`Cancel` 在另一条池连接上执行 `SELECT pg_cancel_backend($1)`；同时取消 context，
  pgx 再发一次协议层的 CancelRequest。
- 关闭还没读完的大结果集：如果语句开始前连接不在事务里，先发 CancelRequest 再丢弃剩余数据（不用把几千万行读完）；
  在事务里则照常读完（取消会让用户的事务失败）。
- EXPLAIN：`EXPLAIN (FORMAT JSON) <语句>`，格式 `json`；前端识别 `[{"Plan": …}]` 画成树（`src/drivers/postgres/explain.ts`）。
- 事务：DDL 在 PG 里是事务性的，`BEGIN` 后的 DDL 不会隐式提交；语句出错后事务进入失败状态，需要回滚。
- 错误：`pgconn.PgError` 原样给出（`ERROR: … (SQLSTATE xxxxx)`），带位置时不改写。

## 7. 语句切分与分类（`sql:postgres`）

切分（`internal/sqlsplit/postgres.go`，前端 `src/lib/sqlsplit.ts` 同一套用例）：

- 单引号字符串（双写 `''`，`standard_conforming_strings=on`，反斜杠是普通字符）；`E'…'`/`e'…'` 转义字符串（`\'`、`\\`）；
  `U&'…'`、`B'…'`、`X'…'` 按普通字符串。
- 双引号标识符（双写 `""`）；美元引号 `$tag$ … $tag$`（tag 为空或标识符，不能以数字开头；`$1` 是参数；前面紧挨标识符字符时
  `$` 属于标识符，例如 `a$b$`）。
- `--` 到行尾（不要求后跟空白）；`/* */` 可以嵌套；`::` 不是注释。
- psql 元命令：语句开头（只有空白与注释在前）的 `\` 到行尾是一条元命令，作为单独一条语句输出（文本以 `\` 开头），
  控制台执行时报「不支持 psql 元命令」，导入器识别 `\restrict`、`\unrestrict`、`\connect`、`\.`、`\set ON_ERROR_STOP` 等。
- `COPY … FROM stdin;` 之后的数据（到单独一行 `\.`）由导入器用 `Splitter.ReadCopyData` 原样读出，不当作 SQL。

分类（`internal/sqlclass/postgres.go`，结果仍是 `sqlclass.Info`）：

| 类别 | 语句 |
|---|---|
| read | SELECT、WITH（主语句 SELECT 且没有写 CTE）、TABLE、VALUES、SHOW、EXPLAIN（ANALYZE 时看被分析的语句）、FETCH、COPY … TO（控制台不支持） |
| session（只读会话允许） | SET（会话级）、RESET、`SET search_path` 等；`SET ROLE`、`SET SESSION AUTHORIZATION` 归为 admin |
| tx | BEGIN、START TRANSACTION、COMMIT、END、ROLLBACK、ABORT、SAVEPOINT、RELEASE、PREPARE TRANSACTION、COMMIT/ROLLBACK PREPARED |
| dml | INSERT、UPDATE、DELETE、MERGE、COPY … FROM、带写 CTE 的 WITH、REFRESH MATERIALIZED VIEW 归 ddl |
| ddl | CREATE、ALTER、DROP、TRUNCATE、COMMENT、GRANT、REVOKE、SECURITY LABEL、IMPORT FOREIGN SCHEMA、REFRESH MATERIALIZED VIEW、REASSIGN OWNED、DROP OWNED |
| admin | VACUUM、ANALYZE、REINDEX、CLUSTER、CHECKPOINT、LISTEN、NOTIFY、UNLISTEN、LOCK、DISCARD、CREATE/ALTER/DROP ROLE·USER·GROUP、SELECT 里调用的管理函数（`pg_terminate_backend`、`pg_cancel_backend`、`pg_reload_conf`、`pg_switch_wal`、`pg_promote`、`pg_notify`、`set_config('role'…)` 不在此列） |
| call | CALL、DO、EXECUTE、PREPARE、DEALLOCATE、DECLARE、CLOSE、MOVE |

- 危险标记：DROP、TRUNCATE、没有 WHERE 的 UPDATE/DELETE、DROP DATABASE/SCHEMA … CASCADE。
- 表引用：支持 `模式.表`（`TableRef.Database` = 模式）与 `库.模式.表`（库名放在 `TableRef.Database` 之前，形式 `库.模式`
  不出现；三段名在 PG 里只能是当前库，解析时取后两段）；`ONLY t`、`t *`、`LATERAL`、`ROWS FROM` 处理；
  解析不完整时 `TablesComplete=false`。
- `ParseSimpleSelect`、`CTENames` 用 PG 词法（双引号标识符）。

## 8. 禁止项

驱动层与导入器一律拒绝（`sqlclass.Info.Forbidden` 给出原因；只读与否都拒绝）：

- `COPY … TO/FROM PROGRAM`；`COPY … TO/FROM '文件'`（读写数据库服务器上的文件）；控制台的 `COPY … FROM STDIN`/`TO STDOUT`
  （协议上需要数据流，提示改用导入/导出）。
- 读写服务器文件与目录的函数：`pg_read_file`、`pg_read_binary_file`、`pg_ls_dir` 及 `pg_ls_*dir`、`pg_stat_file`、
  `lo_import`、`lo_export`、adminpack 的 `pg_file_write`/`pg_file_rename`/`pg_file_unlink`/`pg_logdir_ls`。
- 连到别处执行 SQL（会绕过只读事务）：`dblink*`、`pg_background_*`。
- `CREATE EXTENSION`、`CREATE LANGUAGE`/`CREATE TRUSTED LANGUAGE`、`ALTER SYSTEM`、`LOAD`、用 C 或不受信任语言
  （`c`、`internal`、`plpython[2|3]u`、`plperlu`、`pltclu`、`plsh` 等）建函数/过程、`CREATE/ALTER FOREIGN TABLE|SERVER`
  里带 `program` 或 `filename` 选项（file_fdw 读文件或执行程序）。
- `DO` 块、`CREATE FUNCTION/PROCEDURE` 的函数体、以及接受 SQL 文本的函数（`query_to_xml` 等）的字符串参数里
  出现上面这些函数名时同样拒绝；普通 INSERT/UPDATE 的字符串数据不检查（避免误伤数据）。
- 这是第二道关：用 `EXECUTE` 拼字符串的动态 SQL 仍能绕开名字检查，真正的边界是数据库权限。**建议给 Lemi 用非超级用户
  账号**（上面的文件函数、COPY PROGRAM、不受信任语言默认都要求超级用户或 `pg_read_server_files` 等角色）。
- 导入 SQL 文件遇到 `CREATE EXTENSION`：目标库里已经有这个扩展时跳过（记入 `skipped`），没有时按语句错误处理
  （提示请数据库管理员先创建）；`COMMENT ON EXTENSION` 一律跳过。用官方 psql 还原 pg_dump 备份不经过这道检查
  （与 mysql 客户端还原 mysqldump 一致），还原需要成员 + 写权限。

## 9. 结构（`TableInfo` 的 PG 字段）

在 `driver.TableInfo` / `ColumnInfo` / `IndexInfo` / `ForeignKeyInfo` / `TableDesign` / `ColumnDesign` 上新增
（全部 `omitempty`，其他驱动不受影响）：

- 表：`tablespace`、`partition`（`strategy`、`key`、`parent`、`bound`、`children`）、`inherits`、
  `rls`、`force_rls`、`policies`（名称、命令、许可/限制、角色、USING、WITH CHECK）、`checks`（名称、表达式、NOT VALID、
  NO INHERIT、继承来的）、`excludes`（排除约束：名称、定义）；`options` 里放存储参数（`fillfactor` 等）、`relkind`、
  `persistence`（unlogged）、`access_method`。模式就是已有的 `database` 字段（Lemi 的 db 层），不另加同义的 `schema` 字段
  （决定：少一个可能两边不一致的字段）。
- 列：`identity`（`always` / `by default`）、`sequence`（serial 列拥有的序列）；`auto_increment` 对 identity 与 serial 都为真；
  默认值是简单常量（`'abc'::text`、`42`、`true`）时 `default` 为去掉类型转换后的值、`default_is_expr=false`，否则为表达式原文。
- 索引：`type` 为访问方法大写（BTREE/HASH/GIN/GIST/BRIN/SPGIST）、`where`（部分索引谓词）、`include`（INCLUDE 列）、
  `definition`（`pg_get_indexdef`）、`constraint`（`p`/`u`/`x`：由约束建出的索引，删除要用 DROP CONSTRAINT）；
  表达式元素在 `columns` 里写 `(表达式)`（与 MySQL 一致，设计器锁定这类索引）。
- 外键：`database` 为外键所在表的模式（`referenced_by` 跨模式时有用）、`deferrable`、`match`。

DDL（`DDL(db, kind, name)`，kind：table、view、matview、function、procedure、trigger、sequence、type、extension、index）
由系统目录拼出完整脚本（PG 没有 SHOW CREATE TABLE）：

- 表：`CREATE [UNLOGGED] TABLE 模式.表 (列 …, 约束 …) [PARTITION BY …] [INHERITS …] [USING am] [WITH (…)] [TABLESPACE …]`，
  分区子表写 `CREATE TABLE … PARTITION OF 父表 FOR VALUES …`；列带类型、`COLLATE`、`GENERATED … AS IDENTITY (序列选项)`、
  `GENERATED ALWAYS AS (…) STORED|VIRTUAL`、`DEFAULT`、`NOT NULL`；约束用 `pg_get_constraintdef`（主键、唯一、检查、排除、外键）；
  之后是索引（`pg_get_indexdef`）、注释（表、列、约束、索引）、RLS（`ENABLE/FORCE ROW LEVEL SECURITY`、`CREATE POLICY`）、
  触发器（`pg_get_triggerdef`）、identity/serial 序列的 `OWNED BY`。
- 视图 `CREATE OR REPLACE VIEW … AS pg_get_viewdef`（带 `WITH (security_barrier …)`、`CHECK OPTION`）；物化视图 `CREATE MATERIALIZED
  VIEW … AS … WITH [NO] DATA` + 索引；函数/过程 `pg_get_functiondef`；聚合拼 `CREATE AGGREGATE`；触发器 `pg_get_triggerdef`；
  序列 `CREATE SEQUENCE … AS 类型 INCREMENT … MINVALUE … MAXVALUE … START … CACHE … [CYCLE]`；类型（枚举、组合、域、范围）；
  扩展 `CREATE EXTENSION IF NOT EXISTS … WITH SCHEMA … VERSION …`（只作展示）。
- 名字一律用双引号引用规则 `QuoteIdent`（只在需要时加引号的形式只用于展示，执行用的语句总是加引号）。

## 10. 表结构设计器（`AlterSQL`）

- 新建表：`CREATE TABLE "模式"."表" (…, PRIMARY KEY (…)) [TABLESPACE …]`，自增列生成 `GENERATED BY DEFAULT AS IDENTITY`，
  检查约束、外键随后 `ALTER TABLE … ADD CONSTRAINT`，索引 `CREATE INDEX`，注释 `COMMENT ON`。
- 修改：全部语句包在 `BEGIN;` … `COMMIT;` 里（PG 的 DDL 是事务性的，任何一条失败整体回滚；控制台执行到出错即停，
  会话关闭时回滚）；需要 `CONCURRENTLY` 的索引语句放在 `COMMIT` 之后单独执行。顺序：
  1. 删除外键、检查约束、索引（被删除或要重建的）；
  2. 列：删除 → 改名（`RENAME COLUMN`）→ 改类型（`ALTER COLUMN … TYPE 新类型 [COLLATE …] USING "列"::新类型`，设计器可给出
     `using` 表达式覆盖）→ 默认值（`SET DEFAULT` / `DROP DEFAULT`，先于类型变化删除旧默认值、之后再设新的，避免旧默认值无法转换）
     → 可空（`SET NOT NULL` / `DROP NOT NULL`）→ identity（`ADD GENERATED BY DEFAULT AS IDENTITY` / `DROP IDENTITY IF EXISTS` /
     `SET GENERATED ALWAYS|BY DEFAULT`）→ 新增列（`ADD COLUMN`，PG 不支持指定位置，新列总在最后；拖动列顺序被忽略）；
  3. 主键变化：`DROP CONSTRAINT 原主键名` + `ADD PRIMARY KEY (…)`；
  4. 新增或重建的索引（`CREATE [UNIQUE] INDEX [CONCURRENTLY] … USING 方法 (…) [INCLUDE (…)] [WHERE …]`），唯一约束建出的索引用
     `DROP CONSTRAINT`；锁定的索引（表达式、部分、INCLUDE、非 btree）原样保留，只能删除；
  5. 新增或重建的检查约束与外键（`ADD CONSTRAINT … CHECK (…)` / `FOREIGN KEY … REFERENCES … ON DELETE … ON UPDATE …`），
     只差校验的检查约束用 `VALIDATE CONSTRAINT`；
  6. 注释（表、列）有变化才写 `COMMENT ON … IS …`（空串写 `IS NULL`）；
  7. 表空间：设计器给了且不同时 `SET TABLESPACE`；自增起点 `ALTER COLUMN … RESTART WITH n`（serial 列用 `setval`）；
  8. 改表名放在最后（`ALTER TABLE … RENAME TO`），前面的语句都用原名。
- 没有引擎、字符集；排序规则按列（`COLLATE`），只对字符串类型有效。`next.Checks == nil` 表示设计器没有改检查约束（不删除）。
- 检查约束的写法：只写表达式（`price > 0`），或写完整子句（`CHECK (price > 0) [NO INHERIT] [NOT VALID]`，PG 18 还有
  `NOT ENFORCED`）。读回来的约束是 `pg_get_constraintdef` 的原文，属性已经写在括号后面，`not_valid` / `no_inherit` 标记也是 true。
  - 属性取原文与标记的并集，生成时每个只写一次；`NOT ENFORCED` 时不再写 `NOT VALID`；`CREATE TABLE` 里不写 `NOT VALID`
    （新表没有数据，PG 也会忽略）。括号后面有属性以外的内容时整段原样使用，由数据库报错。
  - 与现有约束按名称比较，表达式规范化后比较（引号外的大小写、空白、注释不算区别；字符串、引号标识符里的算），属性按并集比较：
    没变不生成语句；只差「NOT VALID → 已校验」（原文与标记都去掉 `NOT VALID`）生成 `ALTER TABLE … VALIDATE CONSTRAINT`；
    已校验的约束标成 `NOT VALID` 没有意义（它只影响添加时要不要检查已有数据），不生成语句；其他变化先删后加。
- 索引方法：唯一索引与主键只能用 B-tree（PostgreSQL 只有 B-tree 支持唯一），选了 HASH、GIN、GiST、BRIN、SP-GiST 等在生成预览时
  就拒绝并说明原因，不等执行时由数据库报错；不认识的方法名只能是标识符，原样写进 `USING`。
- 外键动作：NO ACTION / RESTRICT / CASCADE / SET NULL / SET DEFAULT。

## 11. 服务器监控（通用 `MonitorProvider`）

不实现 MySQL 专用的 `driver.Monitor`（`GET /monitor` 因此返回 `generic: true`），界面按分区元数据通用渲染（GenericMonitor）。

| 分区 ID | 类型 | 内容 |
|---|---|---|
| processes（会话，只给连接管理者） | table，5 秒刷新，行键 `id` | `pg_stat_activity`：`id`=pid、`user`、`host`（`地址:端口`，本地套接字为 `local`）、`db`、`command`（客户端为 `state`，后台进程为 `backend_type`）、`time`（活动中从 `query_start` 起、否则从 `state_change` 起的秒数）、`state`（`wait_event_type:wait_event`）、`info`（语句前 2000 字）、`application_name`、`backend_type`、`blocked_by`（`pg_blocking_pids`）、`xact_start`。行动作：`cancel`（`pg_cancel_backend`）、`terminate`（`pg_terminate_backend`，危险），返回 false 时报「没有权限或进程已结束」 |
| status（状态） | metrics，5 秒取样 | 曲线：提交/秒与回滚/秒（`xact_commit`、`xact_rollback`，计数器）、读取行/秒（`tup_read` = returned + fetched）与写入行/秒（`tup_written` = inserted + updated + deleted）、连接数与活动连接、缓存命中率（`cache_hit_pct`，统计重置以来的 blks_hit / (hit + read)）、临时文件写入（`temp_bytes`，每秒字节）、死锁/秒、WAL 写入（`wal_bytes`，只在主库有）。「全部值」里另有 `uptime`、`max_connections`、`idle_in_transaction`、`waiting`（等锁）、`db_size`（当前库）、`in_recovery`、`server_version_num` 等 |
| variables（设置） | kv | `pg_settings`：名称 → `setting` + 单位（例如 `128MB`） |
| sizes（表大小） | table | 当前库按 `pg_total_relation_size` 排行：`db`（模式）、`name`、`engine`（访问方法）、`rows_est`、`data_bytes`、`index_bytes`、`total_bytes`、`dead_rows`、`last_vacuum`、`last_analyze` |
| slow（慢查询，只给连接管理者） | table | `pg_stat_statements`（当前库装了该扩展时；12 用 `total_time`，13+ 用 `total_exec_time`）：`db`、`query`、`calls`、`total_ms`、`avg_ms`、`max_ms`、`rows_sent`、`rows_examined`（读取块数）；没装时报「需要在 shared_preload_libraries 里加载并在当前库 CREATE EXTENSION pg_stat_statements」 |

## 12. 账号与权限（通用 `AccountAdmin`）

不实现 MySQL 专用的 `driver.UserAdmin`（`/users` 接口对 PG 返回「不支持」），界面按 `GET /accounts` 的元数据通用渲染（GenericAccounts）。

- `AccountsInfo`：标题「角色」；列为角色、可以登录、超级用户、建库、建角色、复制、绕过行级安全、连接数上限、口令有效期至、所属角色；
  键为 `user`（`pg_roles` 里不以 `pg_` 开头的角色）。
- `AccountDetail`：`language=sql:postgres` 的只读文本：一行角色属性、一行所属角色，以及在当前数据库里的授权（可执行的 GRANT 语句：
  成员关系、库、模式、表/视图/序列、列级、函数、默认权限）。
- 操作（`PlanAccount`，先预览后执行，预览与审计里 `PASSWORD '…'` 一律打码为 `'******'`）：

| op | 范围 | 表单字段 | 语句 |
|---|---|---|---|
| create | 列表 | 角色名、口令、可以登录（默认是）、超级用户、建库、建角色、复制、绕过行级安全、继承（默认是）、连接数上限、口令有效期至 | `CREATE ROLE "x" WITH LOGIN … PASSWORD 'SCRAM-SHA-256$4096:…'` |
| readonly | 列表 | 角色名、口令（至少 12 位）、模式（空或 `*` 为全部，需要 14+ 的 `pg_read_all_data`） | `CREATE ROLE … LOGIN PASSWORD …`、`GRANT CONNECT ON DATABASE 当前库`、`GRANT USAGE ON SCHEMA`、`GRANT SELECT ON ALL TABLES / SEQUENCES IN SCHEMA`、`ALTER DEFAULT PRIVILEGES … GRANT SELECT` |
| grant / revoke | 行 | 权限（逗号分隔，白名单）、对象（当前数据库 / 模式 / 一张表 / 模式里的全部表 / 序列 / 函数 …）、模式、对象名、允许转授 | `GRANT SELECT, INSERT ON TABLE "s"."t" TO "x" [WITH GRANT OPTION]` 等 |
| member / unmember | 行 | 角色、允许管理成员 | `GRANT "r" TO "x" [WITH ADMIN OPTION]` / `REVOKE "r" FROM "x"` |
| attrs | 行 | 每个属性一个「不变 / 是 / 否」三态下拉（决定：通用表单不能预填当前值，两态开关会把没动的属性改掉）、连接数上限、口令有效期至 | `ALTER ROLE "x" WITH CREATEDB NOSUPERUSER …` |
| password | 行 | 新口令 | `ALTER ROLE "x" WITH PASSWORD 'SCRAM-SHA-256$…'` |
| lock / unlock | 行 | — | `ALTER ROLE "x" NOLOGIN` / `LOGIN` |
| drop | 行（危险） | — | `DROP ROLE "x"`（预览提醒先 REASSIGN / DROP OWNED） |

- 口令（决定）：在 Lemi 里算好 SCRAM-SHA-256 校验值（随机 16 字节盐、4096 次迭代，与 psql `\password` 相同）再写进语句，
  明文口令不进 SQL 文本、预览、审计与服务器日志（`log_statement`）。只接受 ASCII 口令，至少 8 位，只读账号至少 12 位。
- 权限名白名单：SELECT、INSERT、UPDATE、DELETE、TRUNCATE、REFERENCES、TRIGGER、USAGE、CREATE、CONNECT、TEMPORARY、EXECUTE、
  MAINTAIN（17+）、ALL PRIVILEGES。主干的 `maskPassword`（MySQL 账号页用）也会遮住 `PASSWORD '…'`。

## 13. 自研导出导入（`internal/sqldump`，Navicat PG 转储风格）

文件格式：

```sql
/*
 Lemi Dump SQL

 Source Server         : <连接名>
 Source Server Type    : PostgreSQL
 Source Server Version : 160004 (16.4)
 Source Host           : host:port
 Source Catalog        : appdb
 Source Schema         : public

 Target Server Type    : PostgreSQL
 Target Server Version : 160004 (16.4)
 File Encoding         : 65001

 Date: 02/12/2026 10:00:00 UTC
*/

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SET check_function_bodies = false;
SET client_min_messages = warning;
SET row_security = off;
SET TimeZone = 'UTC';
SET DateStyle = 'ISO, YMD';
SET IntervalStyle = 'postgres';
SET extra_float_digits = 3;

-- ----------------------------
-- Schema structure for app
-- ----------------------------
CREATE SCHEMA IF NOT EXISTS "app";
SET search_path = "app", pg_catalog;

-- ----------------------------
-- Type structure for mood
-- ----------------------------
DROP TYPE IF EXISTS "mood" CASCADE;
CREATE TYPE "mood" AS ENUM ('sad', 'ok');

-- ----------------------------
-- Sequence structure for users_id_seq
-- ----------------------------
...
-- ----------------------------
-- Table structure for users
-- ----------------------------
DROP TABLE IF EXISTS "users" CASCADE;
CREATE TABLE "users" ( ... );

-- ----------------------------
-- Records of users
-- ----------------------------
BEGIN;
INSERT INTO "users" ("id", "name") VALUES (1, 'alice');
COMMIT;
（或 COPY 方式：COPY "users" ("id", "name") FROM stdin; … \. ）

-- ----------------------------
-- Primary Key structure for table users
-- ----------------------------
ALTER TABLE "users" ADD CONSTRAINT "users_pkey" PRIMARY KEY ("id");
...
-- Lemi dump completed: 2026-12-02 10:00:05 UTC
```

规则：

- 每个模式一节，节首 `CREATE SCHEMA IF NOT EXISTS` + `SET search_path = "模式", pg_catalog`，对象名不带模式前缀；导出会话
  把 `search_path` 设成同样的值，所以 `pg_get_viewdef`、`pg_get_expr`、`pg_get_constraintdef` 输出的同模式引用不带前缀、
  其他模式的引用带前缀。导入时的「库名映射」只改写 `CREATE SCHEMA`、`SET search_path`、`DROP SCHEMA`、`ALTER SCHEMA` 里的
  模式名（与 MySQL 只改 `CREATE DATABASE`/`USE` 一致），语句正文里写死的 `模式.对象` 不改写。
- 顺序（决定，按依赖）：
  1. 结构（pre-data）：扩展（`CREATE EXTENSION IF NOT EXISTS`，导入时见 §8）→ 模式 → 类型、函数与过程、序列、表、视图、物化视图
     （`WITH NO DATA`），这一组按 `pg_depend` 拓扑排序，同层按「类型 → 函数 → 序列 → 表 → 视图 → 物化视图」与名称排序；
     函数体不在建函数时校验（`check_function_bodies = false`），所以函数可以先于它引用的表创建，而返回表行类型的函数会排到表之后。
     分区子表排在父表之后，继承子表排在父表之后。
  2. 数据：每张表 `BEGIN; INSERT…; COMMIT;`（每约 64 MiB 插一次 `COMMIT;`/`BEGIN;`）或 `COPY … FROM stdin;`；分区表只导叶子分区
     （父表没有自己的行），继承父表只导自己的行（`COPY` 表形式本身就是 ONLY 语义）；生成列不导；identity ALWAYS 列在 INSERT 里写
     `OVERRIDING SYSTEM VALUE`；序列值 `SELECT setval('"序列"', n, is_called);`。
  3. 结构（post-data）：主键、唯一、排除约束 → 普通索引 → 外键（`NOT VALID` 的原样保留）→ `NOT VALID` 的检查约束 → 触发器 →
     物化视图 `REFRESH`（原来是已填充状态的）→ RLS 与策略 → 序列 `OWNED BY` → 注释。
  这与 drivers.md §8 列出的「扩展、类型、序列、表、数据、约束、索引、视图、物化视图、函数、触发器」相比，把视图与函数挪到数据之前：
  视图可能调用函数、表的默认值与检查约束可能调用函数，放在后面会建表失败；约束与索引仍在数据之后，导入更快。
- 一致性：在 `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` 里读取全部结构与数据（同一个快照）。
- 值（INSERT 方式）：数值类型不加引号（`NaN`、`Infinity` 加引号）；布尔 `true`/`false`；bytea `'\x..'`；其余一律单引号字符串
  （双写单引号，由列类型解析，数组、范围、几何、json、时间都按服务器文本往返）；NULL 写 `NULL`。COPY 方式直接写服务器的
  COPY 文本行。会话固定 `TimeZone=UTC`、`DateStyle=ISO`、`IntervalStyle=postgres`、`extra_float_digits=3`、`bytea_output=hex`，
  逐值往返一致（money 依赖 `lc_monetary`，跨服务器时两边设置要相同）。
- 选项：`ExtendedInsert`（多行 VALUES，单条 ≤ 1 MiB）、`PGCopy`（COPY 格式，备份默认）、只结构 / 只数据 / 选表 / 不写 DROP；
  `DROP … IF EXISTS … CASCADE` 默认写。不导出：所有者（`OWNER TO`）、权限（GRANT）、表空间（写成注释）、发布与订阅、事件触发器、
  外部数据包装器与服务器（外部表的结构照导、导入时需要先有服务器）、大对象（写进 `Manifest.Warnings`）。
- 内容哈希：每张表用 `COPY 表 (非生成列) TO STDOUT` 在同样的会话设置下读出，每行解析成字段（NULL 与文本），按 `sqldump.rowHasher`
  的规则（每值 标记字节 + 长度 + 内容）编码取 SHA-256 前 8 字节求和，与 `TableChecksum(…, Postgres, 模式, 表)` 完全一致，
  与行顺序无关。
- 导入器：能导入 Lemi 自己的、Navicat 的、`pg_dump` plain 格式（含 `COPY … FROM stdin` 段、`\restrict`/`\unrestrict`、
  `SELECT pg_catalog.set_config('search_path', '', false)`）。
  - 文件有自己的 `BEGIN`/`COMMIT` 时尊重文件；否则每 1000 条语句或 16 MiB 提交一次。出错即停（默认）时，出错批次里此前成功的
    语句重新执行并提交（结果与逐条自动提交一致，与 MySQL 导入器的语义相同），报告停在第几条（语句序号与行号）；
    「跳过并记录」时每条语句包在 `SAVEPOINT` 里，出错只回滚这一条。
  - 不能在事务里执行的语句（`CREATE DATABASE`、`VACUUM`、`CREATE INDEX CONCURRENTLY`、`ALTER TYPE … ADD VALUE`（PG 12 以下）等）
    先提交当前批次再单独执行。
  - `COPY … FROM stdin` 只接受 STDIN 形式，数据按原样流给服务器（`CopyFrom`），内存与表大小无关。
  - `\connect` 报错（多库文件请分库导入）；其他元命令（`\set`、`\restrict` 等）跳过并计入 `skipped`。
  - Lemi 文件检查结束标记（截断报 `ErrIncomplete`）；pg_dump 文件检查 `-- PostgreSQL database dump complete`。
  - `ImportOptions.TargetDatabase` 对 PG 表示目标模式：文件里没有 `SET search_path`/`CREATE SCHEMA` 时，在导入会话里先
    `SET search_path` 到它。
  - `ImportOptions.CreateExtensions`（只给备份的还原校验用）：目标库没有文件里的扩展时，按名字与 `WITH SCHEMA` 重新拼出
    `CREATE EXTENSION IF NOT EXISTS` 在原始连接上执行（绕过驱动的禁止项）；界面上的导入与真正的还原不开。
- `sqldump.PGDumpObserver`：边写边读 plain 转储（pg_dump 的输出或 Lemi 的 COPY 格式文件），统计每张表 COPY 段的行数与内容哈希，
  算法与 `TableChecksum` 相同；COPY 目标没写模式时取最近的 `SET search_path`。pg_dump 备份用它写清单。
- 整库导出接口（`POST /connections/{cid}/dump/export`）对 PG 默认 COPY 格式，`pg_copy: false` 时写 INSERT；数据库外的大对象写进警告。

## 14. pg_dump / psql / pg_restore（`internal/dumptools/postgres.go`）

### 14.1 版本与清单

- 工具族 `postgres`：13、14、15、16、17、18 各一份客户端（`pg_dump`、`pg_restore`、`psql` 与依赖库），Release 标签
  `tools-postgres-<主版本>`（每个主版本一个 Release，小版本更新时往里加文件），文件 `postgres-client-<完整版本>-<平台>.tar.gz|zip`。
  清单在 `internal/dumptools/manifest.json` 的 `families.postgres.versions`（每项 version、series、tag、files{平台: {name, sha256}}），
  下载、校验、安全解压、预装目录用 `family.go` 的通用实现。**当前 `families.postgres` 是空的：需要先手动运行
  `.github/workflows/postgres-tools.yml`，再用工作流摘要里的 manifest.json 替换**（只改 families.postgres）；清单为空时
  pg_dump 方式不可用并给出原因，自研导出器是默认方式。
- 版本选择（`PickPG`，在 `dumptools` 的 init 里用 `RegisterFamily` 换掉内置的 `PickMinAtLeastMajor`）：`pg_dump` 不能导出比自己新的服务器，所以用「不低于服务器主版本的最老主版本」，同一主版本里取最新的小版本：
  12 及以下用 13（低于 12 另给警告）；清单里缺某个主版本时用更高的下一个主版本（警告）；服务器比清单里最新的客户端还新时报错
  「请改用 Lemi 自研导出器」，不硬导。`psql`、`pg_restore` 用同一套。实例管理员在工具页（`/admin/dumptools`，「设置 → 数据库工具」的 PostgreSQL 分区）
  可以下载、删除各版本，也可以指定服务器上已安装的 pg_dump、pg_restore、psql（三个都要指定；指定了就不按清单选版本，客户端比服务器旧时 pg_dump 自己报错）。
- 安装（`Manager.InstallFamily("postgres", …)`）：下载 → 校验 SHA-256 → 安全解压（与 mysql 工具包同一套：拒绝绝对路径、`..`、
  符号链接与设备文件，限制文件数与大小）→ **在本机运行一次 `pg_dump --version` 自检（`Family.Verify` 钩子），版本与清单一致才标记安装完成**（决定：Linux 包对 glibc 有最低
  要求，系统太旧、数据目录挂载为 noexec 等情况在安装时就给出带程序原始输出的错误，而不是等到备份时）。预装目录（Docker 镜像）布局
  `$LEMI_TOOLS_PREINSTALLED/postgres-<版本>/<平台>/bin/…`，不需要完成标记。运行用 `dumptools.PGToolFrom(FamilyTool)` 得到 `PGTool`。

### 14.2 调用

- 口令经临时 `PGPASSFILE`（`*:*:*:*:口令`，按 pgpass 规则转义 `:` 与 `\`，0600，用完删除）；连接参数全部在 `--dbname` 连接串里
  （`host`、`port`、`dbname`、`user`、`sslmode`、`sslrootcert`、`sslcert`、`sslkey`、`application_name`、`connect_timeout=30`，值按
  libpq 规则加引号转义）；证书写进同一临时目录（0600）。不校验证书时 `sslrootcert`、`sslcert`、`sslkey` 指向临时目录里不存在的文件，
  免得 libpq 去读 `~/.postgresql/`。子进程环境去掉全部 `PG*` 变量，再设 `PGPASSFILE`、`PGSYSCONFDIR`、`PGSERVICEFILE`
  （都指向临时目录，避免读系统的 `pg_service.conf`），工作目录也是临时目录。
- `verify-ca`/`verify-full` 没填 CA 时：16 及以上的客户端用 `sslrootcert=system`（系统根证书），13–15 报错要求填写 CA。
- 经本机转发：`PGConn.Forwarded`（备份引擎 `Env.Forward` 开好的 127.0.0.1 端口）或 `PGConn.Dial`（自己开转发）。这时连接串里
  `hostaddr` 是转发地址、`host` 仍是真实主机名（决定：libpq 按 host 校验证书，`verify-full` 不再降级）。备份方式一律经
  `Env.Forward`（SSH 隧道、代理、网络策略都在转发的拨号里）。
- pg_dump：`--dbname=<连接串> --no-password --no-owner --no-privileges --encoding=UTF8`，plain 加 `--format=plain`，custom 加
  `--format=custom --compress=0`（压缩由备份流水线做）；选模式时每个模式一个 `--schema="模式"`（双引号精确匹配，不当作通配）；
  `Clean` 加 `--clean --if-exists`；`FixedSession` 时子进程环境另设 `PGTZ=UTC`、`PGOPTIONS=-c bytea_output=hex`，COPY 数据的文本
  与 `TableChecksum` 的会话一致（pg_dump 自己设 DateStyle=ISO、IntervalStyle=postgres、extra_float_digits=3）。
  没有加 `--serializable-deferrable`（决定：在繁忙主库上可能长时间等待；pg_dump 本身已在一个 REPEATABLE READ 快照里导出）。
- 还原：plain 用 `psql --no-psqlrc --no-password --quiet --set=ON_ERROR_STOP=1 --single-transaction --dbname=… --file=-`（整个文件
  一个事务，出错即停并整体回滚）；custom 用 `pg_restore --no-password --no-owner --no-privileges --exit-on-error --single-transaction --dbname=…`。
  用官方客户端还原不经过 §8 的禁止项检查（与 mysql 客户端还原 mysqldump 一致），还原需要成员 + 写权限。
  还原到比备份来源更旧的主版本不保证可行（PostgreSQL 本身不支持，例如 17 及以上的 pg_dump/pg_restore 会写 `SET transaction_timeout`，
  16 及以下的服务器不认识），界面应提示；按目标服务器主版本选客户端时，客户端与服务器总是同一主版本。
- stderr 最多留 64 KiB；失败时错误里带上客户端的输出，成功时前 20 行作为警告返回。

### 14.3 工具包与提取

- 包内布局与 mysql 工具包相同，无顶层目录、没有符号链接：`bin/pg_dump`、`bin/pg_restore`、`bin/psql`（Windows 为 .exe，所需 DLL
  也在 `bin/`），`lib/<依赖库>`（Linux、macOS），`LICENSE`（PostgreSQL License），`licenses/`（打包进来的其他库的许可证），
  `README-lemi.txt`（来源、校验方式、对应源码地址、提取了哪些文件、做了哪些改动、系统需要提供什么）。
- `scripts/extract-postgres-tools.sh <官方包> <平台> <版本> <输出目录>`，自检通过才输出包与清单片段
  `manifest-<版本>-<平台>.json`（工作流汇总进 manifest.json 的 families.postgres）；退出码 3 表示官方包里没有该平台的程序（工作流记为缺失，不算失败）。
  - Linux（amd64/arm64）：PGDG 的 `postgresql-client-<主版本>` 与 `libpq5` 两个 deb（apt 按 PGDG 仓库签名校验）。`ldd` 给出的
    传递依赖里除 glibc 基础库外全部打包（libpq 用 deb 里那份，OpenSSL、Kerberos、OpenLDAP、SASL、GnuTLS、readline、zstd、lz4、zlib
    等取自提取所在的发行版），程序 RUNPATH 改为 `$ORIGIN/../lib`、库改为 `$ORIGIN`，去掉调试符号。每个库所属软件包的 copyright
    文件放进 `licenses/<软件包>.copyright`，README 列出软件包与版本及对应的发行版源码包地址（Ubuntu 为 Launchpad，Debian 为
    snapshot.debian.org）。README 写明实际要求的最低 glibc（取自全部文件引用的 `GLIBC_x.y` 符号版本）。
  - 工作流默认在 `ubuntu:22.04` 里提取（决定：PGDG 已停止更新 Debian 11 与 Ubuntu 20.04，小版本不再跟进；22.04 是仍在更新的最老
    发行版，包大致要求 glibc 2.34–2.35 以上，实际值写在 README 里：Debian 12+、Ubuntu 22.04+、RHEL/Rocky/Alma 10 可用；
    RHEL 8、Debian 11、Ubuntu 20.04 等更旧的系统安装时自检失败，RHEL 9 与 Amazon Linux 2023（glibc 2.34）视实际要求而定；
    用不了时改用自研导出器或指定服务器上已安装的客户端；Docker 镜像不受影响）。
    工作流的 `linux_image` 输入可以改。
  - macOS：EDB 的 `postgresql-<版本>-<n>-osx-binaries.zip`。`otool -L` 递归收集非系统库，通用二进制用 `lipo` 只留目标架构
    （包里没有该架构时以退出码 3 结束），引用改为 `@rpath`/`@loader_path`、rpath 只留 `@loader_path/../lib`，重新 ad-hoc 签名。
  - Windows：EDB 的 `postgresql-<版本>-<n>-windows-x64-binaries.zip`。读 PE 导入表（含延迟导入），官方 `bin/` 里能找到的 DLL 递归
    放进 `bin/`；VCRUNTIME*/MSVCP* 属于 Visual C++ 运行库，不打包，README 写明需要系统已安装。
  - macOS / Windows 的 `LICENSE` 取官方包里的 `COPYRIGHT`，没有时用工作流从对应版本源码（`REL_<主>_<小>` 标签）取来的那份；
    官方包里能找到的第三方许可证文件放进 `licenses/`。EDB 不提供签名，README 与 Release 说明里记录官方包的地址与 SHA-256。
- `.github/workflows/postgres-tools.yml`（手动触发，输入：主版本列表，默认 13–18；Linux 提取容器；是否覆盖已发布文件）：
  `plan` 在提取容器里查 PGDG 每个主版本的最新小版本（三个平台用同一个小版本）→ `build` 按「版本 × 5 个平台」在对应 runner 上提取
  （Linux 在容器里、arm64 用 arm runner；macOS 用 arm64 与 Intel 两种 runner；Windows 用 Git Bash）→ `publish` 发布到
  `tools-postgres-<主版本>` Release（`--latest=false`，不干扰 Lemi 在线升级判断最新正式版），说明里列出每个文件的 SHA-256、
  官方包与校验方式、许可证与源码地址 `https://ftp.postgresql.org/pub/source/v<版本>/postgresql-<版本>.tar.bz2`，并在工作流摘要里
  输出以仓库里现有 manifest.json 为底、只改 `families.postgres` 的清单（同一主版本只留最新小版本，并检查 mysql 族没被改动）。已发布的同名文件默认沿用、不覆盖（旧版 Lemi 的清单钉住了
  SHA-256）。任何一个平台失败时不发布（与 mysql-tools 相同），在 Actions 页面重跑失败的任务即可。
- 本机验证（2026-12-02）：
  - Linux：在 `ubuntu:24.04`（arm64）容器里从 PGDG 装 `postgresql-client-13/17/18`（13.23、17.12、18.7）跑提取脚本，`env -i` 换目录
    运行打包后的三个程序正常；把包交给 Go 端走 `TestPGInstallRealPackage`（下载、校验、解压、自检）与 `TestPGToolRealRun`（psql 还原、
    pg_dump plain/custom、经本机转发、pg_restore 往返、错误口令失败），客户端 13 对服务器 13、客户端 18 对服务器 18 全部通过。
  - macOS：用本机编译的通用二进制（x86_64 + arm64，依赖一个按 EDB 习惯写绝对安装名的 dylib，包里没有 COPYRIGHT）冒充 EDB 包，
    验证了只留 arm64、改 `@rpath`/`@loader_path`、ad-hoc 签名、许可证回退与第三方许可证收集、缺架构时退出码 3，Go 端安装自检通过。
    没有用真实的 EDB 包跑过。
  - Windows 的提取路径与工作流本身没有跑过（需要在 GitHub 上手动运行一次）。

## 15. 健康检查与 AI

- 健康检查：通用流程（建立连接 + `SELECT 1`），经 SSH/代理。
- AI：工具名不变；`explain_query` 用 `EXPLAIN (FORMAT JSON)`；白名单写法 `库.模式.表` 或 `模式.表`（drivers.md §2），表引用解析见 §7；
  补全快照由 `(*postgres.Conn).Completion(ctx, catalog, 模式)`（`driver.Completer`，catalog 由连接池决定）给出（表、视图、物化视图 → 列）。

## 16. 备份（`internal/driver/postgres/pgbackup`）

`backup.RegisterKit` 放在驱动包外的 `pgbackup` 包（决定：`driver/postgres` → `backup` → `sqldump` → `driver/postgres` 会循环引用），
装配在 `internal/app/mod_backup.go`。一份备份是连接默认数据库（catalog）里的若干模式（决定：其他数据库请另建连接）。

| 项 | 内容 |
|---|---|
| 方式 | `pg_dump`（Ext `.sql`，默认；清单里没有本平台或这个服务器版本的客户端时不可用，PG 协议兼容的其他数据库不作为默认）与 `lemi`（自研导出器 COPY 格式，pg_dump 不作为默认时它是默认） |
| 范围 | 能选模式；没选时为全部用户模式；选了不存在的模式时备份报错 |
| pg_dump 备份 | plain、`--clean --if-exists`（还原时覆盖同名对象）。计划包含全部用户模式时整库导出（含扩展，public 不会被删除重建）；只选部分模式时按 `--schema` 导出（不含扩展，并去掉 `DROP SCHEMA IF EXISTS public;` 与 `CREATE SCHEMA public;` 两行：public 里有扩展时会删除失败，而且任何库都自带 public）。边写边用 `PGDumpObserver` 从 COPY 段算每表行数与内容哈希写进清单（`hash_algorithm = lemi-sqldump v1`） |
| lemi 备份 | `sqldump.Export`（PGCopy、CreateDatabase：每个模式写 `CREATE SCHEMA IF NOT EXISTS`），一个 REPEATABLE READ 快照，每表带内容哈希 |
| 映射 | 模式名映射（目标不能重复、不能以 `pg_` 开头）。只有自研导入器能改名；psql 还原 pg_dump 的备份时有改名就拒绝 |
| 预检 | 目标模式是否存在、里面有多少对象（扩展自带的对象不算），有对象时要输入模式名确认覆盖 |
| 还原 | pg_dump 的备份：psql（单事务、出错即停）优先，没有客户端时用自研导入器；lemi 的备份：自研导入器。还原 pg_dump 备份时把 `ALTER TABLE IF EXISTS ONLY 表 DROP CONSTRAINT IF EXISTS 约束` 改成只在约束不是继承来的时候才删（分区子表挂在父表上的主键单独删会报 cannot drop inherited constraint，整个还原失败；父表的约束删掉时子表的会一起删） |
| 还原校验 | 空间备份设置的 `verify_connections.postgres`（同空间、非只读的 PostgreSQL 连接，角色要有 CREATEDB）。在它上面 `CREATE DATABASE lemi_verify_<随机> TEMPLATE template0 ENCODING 'UTF8'`，pg_dump 的备份用 psql（或自研导入器）、lemi 的备份用自研导入器（`CreateExtensions`）还原进去，按清单逐表 `TableChecksum` 比对行数与哈希，清单外多出的表也算不一致；结束时一定 `DROP DATABASE … WITH (FORCE)`（12 先断开会话再删），结果写进 `temp_db_dropped` |

- 校验库里需要的扩展：psql 还原整库导出的 pg_dump 备份时由 psql 建；自研导入器在校验时自己建；只选部分模式的 pg_dump 备份不含扩展，
  依赖扩展的对象在校验时会失败（建议备份整个数据库）。真正的还原不建扩展，目标库要由管理员事先建好。
- money 的文本依赖 `lc_monetary`，校验服务器与源服务器设置不同时含 money 列的表会报不一致。

## 17. 主干接线状态（第二轮）

- 已接：`Info` 新字段（model、levels、console、edit_key_hint、methods、backup 能力）；`CatalogDriver.DefaultCatalog`；对象树
  `Navigator`；通用监控 `MonitorProvider` 与通用账号 `AccountAdmin`；补全走驱动的 `Completer`（`conns.Completion` 先看驱动有没有实现）；
  `maskPassword` 遮 `PASSWORD '…'`；变更预览与导出 SQL 的二进制写 `'\x..'`；整库导出默认 COPY；备份方式注册（pg_dump、lemi、
  还原、还原校验、校验连接）；工具清单并入 `families.postgres`；前端：控制台语言、对象树的 PG 节点与 ddl 动作、按 catalog 打开
  设计器 / DDL / ER / 导入导出 / 运行 SQL 文件 / 表操作、控制台切换数据库、备份计划与还原的 PG 方式与校验连接。
- 留给主控：合并后运行 `go run ./internal/desktop/strings/gen`（网页版新增了 PG 相关文案，`internal/desktop` 不在本驱动的改动范围）；
  Docker 镜像预装 PG 客户端（清单有内容之后）；运行一次 postgres-tools 工作流填 `families.postgres`。
  （实例管理员的工具页已由主干改为按族管理，含 postgres 族。）
- 留给公共渲染引擎（`internal/render`，不在本驱动的改动范围）：`render/lang` 的 `TestSplitSharedCases` 读共享用例
  `sqlsplit/testdata/cases.json`，除 sqlite 外一律按 MySQL 切，共享用例加了 51 条 postgres 之后会失败，应改为 postgres 用
  `LangPostgres`。按 postgres 跑时引擎的 PG 切分有 4 条与服务端不同，应向服务端（与 psql 的词法一致）看齐：反斜杠元命令
  （`\restrict`、`\connect`、`\set` 等）占一整行、自成一条（2025 年 8 月的小版本 13.22、14.19、15.14、16.10、17.6 与 18 起，
  pg_dump 的输出都带 `\restrict`）；括号里的分号不断句（`CREATE RULE … DO ALSO (…; …)`）。

## 18. 决定一览

契约没写清、按「最安全、最易回退」自行决定的地方：

1. 驱动在 pgx 之上自己实现 `database/sql` 驱动，无参数语句也走扩展协议，一次只能执行一条语句（§1）。
2. 连接配置用空串解析后整体覆盖，`PG*` 环境变量、`~/.pgpass`、服务文件不影响连接；主机名交给 Lemi 拨号器解析（§2）。
3. 可编辑键不用 ctid；没有主键或可用唯一键的表只读（§5）。
4. 只读会话：会话默认只读 + 每条语句包在 `BEGIN READ ONLY` 里，驱动拒绝改回读写；改过会话状态的连接回池前 `DISCARD ALL`（§1、§6）。
5. 禁止项在驱动层拦截，函数体与 DO 块里出现的禁止函数名也拦；导入时已有的扩展跳过、没有的报错（§8）。
6. TableInfo 不另加 `schema` 字段，模式就是 `database`（§9）。
7. 设计器修改整体包在一个事务里，`CONCURRENTLY` 的索引放在事务之后（§10）。
8. 账号口令在 Lemi 里算成 SCRAM-SHA-256 校验值再写进语句，只接受 ASCII 口令（§12）。
9. 自研导出把视图与函数放在数据之前、约束与索引放在数据之后；零列表用 `DEFAULT VALUES` 保住行数；大对象不导出并给警告（§13）。
10. 导入出错即停时保留出错前已执行的语句（与逐条自动提交一致）（§13）。
11. pg_dump 不加 `--serializable-deferrable`；安装后先自检再标记完成（§14）。
12. Linux 工具包在 `ubuntu:22.04` 提取（glibc 要求见 README），依赖库全部打包并附各自的许可证（§14.3）。
13. 对象树不实现 `ObjectAdmin`：PG 另有的对象只给查看与复制，删除改名在控制台做（§3）。
14. 监控与账号走通用接口，不实现 MySQL 专用的 `Monitor` / `UserAdmin`；改角色属性用「不变 / 是 / 否」三态（§11、§12）。
15. 客户端工具经本机转发时用 `hostaddr`，`verify-full` 不降级（§14.2）。
16. 备份是默认数据库里的模式；`pgbackup` 放在驱动包外；pg_dump 用 `--clean --if-exists`，全部模式时整库导出、部分模式时按模式导出并去掉
    public 的删除重建；还原 pg_dump 备份时跳过继承来的约束；校验时自研导入器可以建扩展（§16）。
17. 控制台切换数据库要换会话：有未提交事务先确认；只有连接设置了「显示全部数据库」时出现数据库下拉。
18. 检查约束的 `NOT VALID` 等属性取原文与标记的并集：哪一边写了都算，生成时只写一次；要校验一条 `NOT VALID` 的约束，原文与标记都去掉
    `NOT VALID`，生成 `VALIDATE CONSTRAINT` 而不是先删后加（§10）。
19. 唯一索引、主键配 B-tree 以外的方法在生成预览时拒绝（§10）。
