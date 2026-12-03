# Redis 驱动（redis）

本文是 `docs/drivers.md` 的 Redis 部分：驱动 ID `redis`，数据模型 `keyvalue`，查询语言 `redis`。全部能力对标 MySQL（drivers.md §1），网页版与原生客户端都按这里调用同一组接口。实现在 `lemi-service/internal/driver/redis`（驱动）与 `lemi-service/internal/datadump/redis`（备份、导出导入、DUMP 解码），网页版在 `lemi-console/src/drivers/redis`。

契约没写清、由本驱动自行决定的地方都在正文里标了「约定」，汇总见 §16。

## 1. 范围与兼容性

| 产品 | 版本 | 说明 |
|---|---|---|
| Redis | 6.0 及以上（测试 6、7、8） | 全部功能。ACL 需要 6.0+；`SET … KEEPTTL`、`GETDEL`、`COPY` 等按服务器版本可用 |
| Valkey | 7.2、8（测试 8） | 与 Redis 7.2 协议一致，全部功能 |
| KeyDB | 6.x | 协议兼容部分；多主复制、FLASH 等 KeyDB 独有功能不做专门界面 |
| Dragonfly | 1.x | 协议兼容部分：RESP3、SCAN、多逻辑库、DUMP/RESTORE 可用；`OBJECT ENCODING`、`MEMORY USAGE`、ACL、`CONFIG GET *`、`SLOWLOG` 等不支持时界面显示「服务器不支持」，不影响其他功能 |
| Redis 5 及更早 | — | 能连（RESP2、单口令），但 ACL、部分命令不可用，不保证 |

- 服务器产品按 `INFO server` 识别：有 `valkey_version` 或 `server_name:valkey` 为 Valkey，有 `dragonfly_version` 为 Dragonfly，`executable` 含 keydb 为 KeyDB，其余为 Redis。`/test` 与 `Server()` 返回的 `product` 用这个结果，`version` 取对应的版本字段。
- 客户端：`github.com/redis/go-redis/v9`，默认 RESP3（`HELLO 3`），服务器不支持 HELLO 时自动退回 RESP2。关闭 go-redis 的客户端缓存、维护通知、`CLIENT SETINFO`（`DisableIdentity`）、命令自动重试（`MaxRetries = -1`，防止非幂等命令被重复执行），连接名为 `lemi`（控制台会话为 `lemi-console`），便于在 `CLIENT LIST` 里认出来。

## 2. 连接表单（`Info.form`）

| 键 | 名称 | 类型 | 分组 | 默认 | 显示条件 / 说明 |
|---|---|---|---|---|---|
| `mode` | 连接方式 | select：`standalone` 单机 / `sentinel` 哨兵 / `cluster` 集群 | basic | standalone | |
| `host` | 主机 | text | basic | | mode=standalone（不标必填：表单的必填检查不看显示条件，由 `Open` 校验） |
| `port` | 端口 | number | basic | 6379 | mode=standalone |
| `sentinels` | 哨兵地址 | textarea | basic | | mode=sentinel；每行一个 `主机:端口`（端口缺省 26379） |
| `master_name` | 主节点名称 | text | basic | mymaster | mode=sentinel |
| `cluster_nodes` | 集群节点 | textarea | basic | | mode=cluster；每行一个 `主机:端口`（端口缺省 6379），写几个种子节点即可，其余自动发现 |
| `username` | 用户名 | text | basic | | ACL 用户；留空为 `default` |
| `password` | 口令 | password，secret | basic | | |
| `database` | 默认逻辑库 | number | basic | 0 | mode≠cluster；控制台、新开会话默认选中它，对象树根层总显示它 |
| `sentinel_username` / `sentinel_password` | 哨兵用户名 / 口令 | text / password（secret） | basic | | mode=sentinel；哨兵本身开了认证时填 |
| `tls_mode` | 加密方式 | select：`disable` 不加密 / `require` 加密（不校验证书）/ `verify-ca` 加密并校验 CA / `verify-full` 加密并校验 CA 与主机名 | tls | disable | |
| `tls_ca` | CA 证书（PEM） | textarea | tls | | tls_mode ∈ verify-ca、verify-full；空时用系统根证书 |
| `tls_cert` / `tls_key` | 客户端证书 / 私钥（PEM） | textarea / textarea（secret） | tls | | tls_mode ≠ disable（双向认证时填） |
| `tls_server_name` | 证书主机名 | text | tls | | tls_mode=verify-full；空时用每个节点自己的主机名 |
| `ro_username` / `ro_password` | 只读用户名 / 口令 | text / password（secret） | advanced | | 填了以后只读会话与表格浏览改用这组账号（§7） |
| `separator` | 键分隔符 | text | advanced | `:` | 对象树按它把键分组成文件夹；留空不分组 |
| `scan_count` | 每次扫描键数 | number | advanced | 1000 | 对象树每页扫描的键数，也是 SCAN 的 COUNT |
| `node_map` | 节点地址映射 | textarea | advanced | | mode ∈ sentinel、cluster；每行 `通告地址=实际地址`（§3.3） |
| `connect_timeout` | 连接超时（秒） | number | advanced | 10 | 建立一个连接（含 SSH、代理、TLS 握手、认证）的超时 |

- `HostPort`（地址变了旧密钥作废，spec §5.3）：单机为 `主机, 端口`；哨兵为 `sentinel|<主节点名>|<哨兵地址排序后逗号连接>|<节点映射>, 0`；集群为 `cluster|<节点排序后逗号连接>|<节点映射>, 0`。换连接方式、增删节点、改映射都要求重新输入口令。
- 所有地址都做格式校验（`主机:端口`，IPv6 写 `[::1]:6379`），一个连接最多 64 个种子 / 哨兵地址。

## 3. 连接、拨号与连接池

### 3.1 拨号

所有出站连接——单机、哨兵本身、哨兵报出的主节点、集群种子节点、`CLUSTER SLOTS` 发现的每个节点、控制台会话——都经 `cfg.Dialer.DialContext` 建立（drivers.md §12.2），所以每个地址都过网络策略（直连时按解析出的 IP 校验并固定，防 DNS 重绑定）、代理与 SSH 隧道。TLS 在拨号之后由驱动自己做（go-redis 用自定义拨号器时不会再套 TLS）：`ServerName` 取 `tls_server_name`，空时取这次拨号地址的主机名；`verify-ca` 只校验证书链不校验主机名。

### 3.2 三种连接方式

- 单机：`主机:端口`。每个逻辑库一个 go-redis 客户端（按需创建，池大小 4，空闲 5 分钟关闭连接），控制台会话另有独占连接（§6.6）。
- 哨兵：`NewFailoverClient`，按 `master_name` 向哨兵查询主节点地址，主从切换后自动重连新主节点。哨兵用 `sentinel_username/password` 认证，数据节点用 `username/password`。只连主节点（读写都走主节点，避免读到复制延迟的旧数据）。
- 集群：`NewClusterClient`，从种子节点发现全部节点，键命令按槽路由（MOVED / ASK 自动处理，最多 8 次）。只有逻辑库 0。无键的命令（INFO、DBSIZE、SCAN 等）由驱动按「每个主节点各执行一次」处理（§6.7）。

### 3.3 节点地址映射与 SSH 隧道（约定）

集群节点与哨兵报告的主节点地址是服务器自己通告的地址（`cluster-announce-ip`、`replica-announce-ip`），Lemi 那边不一定连得上：

- 经 SSH 隧道：通告地址由 SSH 跳板去连（`ssh -W` 语义），只要跳板能访问节点就能用，不需要映射。节点通告 `127.0.0.1:700x`（全部节点跑在跳板本机）时同样可用。go-redis 在种子地址不是回环地址、而节点通告回环地址时会把回环地址换成种子的主机（单机部署的常见情况），驱动不改这个行为。
- 直连或代理：通告的是容器内网、NAT 后的地址时，在「节点地址映射」里逐行写 `通告地址=实际地址`（例如 `172.18.0.5:6379=203.0.113.10:16379`）。拨号时先查映射再拨号；映射后的实际地址仍然经网络策略检查。没写映射的地址原样拨号。
- 映射只改拨号目标，不改节点身份（槽路由、`CLIENT LIST` 里的节点、监控页的节点列仍显示通告地址）。

### 3.4 连接池（drivers.md §12.2）

- 读写池：`username/password`；只读池（填了只读账号时，`ReadOnlyPooler` 返回 true）：`ro_username/ro_password`，并且整个 Conn 拒绝一切写操作（会话、表格提交、动作、账号）。
- `cfg.ReadOnly`（连接设为只读）时驱动同样拒绝写，不只依赖主干。
- 每个池里的控制台会话最多 32 个独占连接，超出时返回「该连接同时打开的控制台太多，请先关闭不用的控制台」。
- `Ping`：单机 / 哨兵 `PING`；集群对每个主节点 `PING` 并检查 `CLUSTER INFO` 的 `cluster_state:ok`（不是 ok 时报「集群状态异常：fail」）。健康检查用它。
- `Close` 关闭全部客户端、会话与后台的大键扫描。

## 4. 层级与对象树 `/nav`

### 4.1 层级

`catalog`：无；`db`：逻辑库号的十进制文本 `"0"`…`"15"`（与 AI 白名单 `0.session:*` 的写法一致，所以库节点的 `name` 就是 `"0"`，界面显示为 `db0`）；`table`：键名（按 §5 编码）。集群只有 `"0"`。

### 4.2 根层 `path=[]`

返回逻辑库节点：有键的逻辑库（`INFO keyspace`）+ 逻辑库 0 + 连接设置的默认逻辑库，按库号排序（约定：drivers.md 写「有键的逻辑库」，这里另加 0 与默认库，保证空实例也能在树上新建键）。`INFO` 被 ACL 拒绝时退回对 0–15 逐个 `SELECT` + `DBSIZE`（还是被拒就只显示 0 与默认库）。集群：一个节点 `"0"`，键数为各主节点 `DBSIZE` 之和。

```jsonc
{"key": "0", "path": ["0"], "kind": "database", "name": "0", "icon": "database", "expandable": true,
 "detail": "1,204",            // 键数（千分位）；空库为 "0"
 "count": 1204,
 "actions": ["console", "refresh", "new_key", "delete_keys", "flush", "monitor", "users", "backup"],
 "ref": {"db": "0", "type": "database"}}
```

### 4.3 库与文件夹 `path=[库]`、`path=[库, 前缀]`

- 一页：从 `cursor` 开始反复 `SCAN <游标> MATCH <模式> COUNT <scan_count>`，直到收集到 `limit` 个键（`limit` 缺省 = `scan_count` = 1000，最大 10000）、扫描结束，或本页耗时超过 5 秒；没扫完时给 `next_cursor`（单机 / 哨兵为 SCAN 游标的十进制文本；集群为 `<主节点序号>:<游标>`，主节点按地址排序）。同一页的键用一次流水线取 `TYPE`。
- 聚合：本层前缀为 `P`（库层为空串），键 `k` 去掉 `P` 后剩 `r`；`r` 里有分隔符时归入文件夹 `P + r[:分隔符之后]`，否则是本层的键。文件夹在前、键在后，各自按名称排序。分隔符为空时不分组。
- 文件夹节点：

```jsonc
{"key": "0/user:", "path": ["0", "user:"], "kind": "folder", "name": "user", "icon": "folder", "expandable": true,
 "count": 37,                 // 本层扫描完毕时为准确数；没扫完时不给 count，detail 为 "37+"
 "detail": "",
 "actions": ["refresh", "new_key", "delete_keys", "copy_name"],
 "ref": {"db": "0", "table": "user:*", "type": "folder"}}   // 约定：文件夹的 ref.table 是它的键模式（前缀转义 *?[]\ 后加 *）
```

- 键节点：

```jsonc
{"key": "0/user:/user:1", "path": ["0", "user:", "user:1"], "kind": "key", "name": "user:1", "icon": "key",
 "badge": "hash", "open": "data",
 "actions": ["data", "console", "export", "import", "rename", "ttl", "copy_name", "refresh", "drop"],
 "ref": {"db": "0", "table": "user:1", "type": "hash"}}
```

  `name` 与 `ref.table` 都是完整键名（智能体的 `list_tables` 用 `name` 当对象名）；`badge` 为键类型（`ReJSON-RL` 显示为 `json`，`ref.type` 仍是 `ReJSON-RL`）；`import` 只给 hash、list、set、zset、stream。键在 SCAN 与 TYPE 之间被删掉时不出现。
- `filter`（约定）：不含 `* ? [` 的文本按「名称包含，不区分大小写」处理，转成模式 `*[uU][sS][eE][rR]*`（与对象树前端的本地过滤一致）；含通配符时按 Redis 的 glob 语义（区分大小写）匹配完整键名。库层直接作为 SCAN 的 MATCH；文件夹层 MATCH 为「前缀 + 包含模式」，glob 过滤则 MATCH 前缀、在驱动里再按 glob 过滤。
- 路径不存在（库号不是整数、超出范围、集群里不是 0）返回 404。文件夹没有键时返回空列表（不是 404：键随时会被删光）。

## 5. 键名编码（约定）

Redis 键、哈希字段、集合成员都是二进制安全的字节串，接口里的 JSON 字符串不能原样表示非 UTF-8 字节。凡是接口里出现键名、键模式、路径段的地方（`/nav` 的 `path`、`name`、`ref.table`，`/data/*` 的 `table`，`/actions` 的 `table`、`new_name`、`pattern`、`name`，结构与补全）一律用这个编码：

- 原样：合法 UTF-8、不含控制字符（`\x00–\x1f`、`\x7f`）、首尾没有空格、不以 `"` 开头、非空。
- 否则写成 redis-cli 风格的双引号字符串：`"\xff\x00abc"`、`""`（空键）、`" a "`、`"\"quoted\""`。转义：`\\`、`\"`、`\n`、`\r`、`\t`、`\a`、`\b`，其他控制字节与非法 UTF-8 字节写 `\xHH`；合法的多字节字符（中文等）原样保留。
- 解码：以 `"` 开头、以 `"` 结尾且能按 §6.2 的双引号规则完整解析的，取解析结果；否则原样。两者互逆（一个本身就以 `"` 开头的键一定被编码成带转义的形式）。
- 同样的写法可以直接粘贴进控制台当命令参数。

单元格（哈希字段的值、列表元素等）仍按 spec §8.5 编码：合法 UTF-8 为字符串，否则 `{"$bin": base64, "len": n}`；超过上限 `{"$trunc": …, "len": n}`。写回时接受字符串、`$bin`、`$hex`、`$json`（序列化成 JSON 文本写入）。

## 6. 控制台

### 6.1 切分（`sqlsplit.RegisterLanguage("redis")`，前端 `src/drivers/redis` 同一规则，共用 `internal/driver/redis/testdata/split_cases.json`）

- 一行一条命令；空行跳过；语句开头（前面只有空白）的 `#` 起到行尾是注释。
- 引号内的换行不切断：双引号里 `\` 转义下一个字节（含换行）；单引号里只有 `\'` 是转义。
- 引号外行尾的 `\`（其后紧跟换行或 `\r\n`）是续行：把下一行接上来，作为参数之间的空白。要在参数末尾写反斜杠，请放进引号。
- `Statement.Text` 不含首尾空白；没闭合的引号让语句一直延续到文本末尾（执行时报引号错误）。

### 6.2 参数解析（与 redis-cli `sdssplitargs` 一致）

- 空白分隔参数。双引号内：`\xHH`（两位十六进制）、`\n`、`\r`、`\t`、`\b`、`\a`、`\\`、`\"`，其他 `\c` 得到 `c`；单引号内：只有 `\'`。闭合引号后面必须是空白或语句结束，否则报「引号后面必须跟空白」。参数中间出现引号时从该处开始引号段（`ab"c d"` 得到 `abc d`），同 redis-cli。
- 续行的 `\`+换行在引号外视为空白。
- 解析失败（引号不配对、`\x` 后不是两位十六进制）返回错误，不发给服务器。

### 6.3 命令表与分类（`sqlclass.RegisterLanguage("redis")`）

命令表在 `internal/driver/redis/commands.go`（Go）与 `lemi-console/src/drivers/redis/commands.ts`（前端，由 `LEMI_REDIS_GEN_TS=1 go test ./internal/driver/redis -run TestCommandsTS` 生成；不带环境变量时同一个测试检查生成文件是最新的），每条：命令名（带子命令的写成 `CONFIG GET`）、参数写法、分组、键位置（first/last/step 或特殊规则）、类别、危险 / 禁止 / 必须确认与原因、是否阻塞、中英文简介。覆盖 Redis 8 的核心命令、JSON.*（RedisJSON / Redis 8 内置）以及 Redis Stack / Redis 8 的只读查询命令（FT.SEARCH、FT.AGGREGATE、FT.INFO、FT._LIST、TS.GET、TS.RANGE、TS.MRANGE、TS.INFO、BF.EXISTS、CF.EXISTS 等）。命令名不区分大小写。

分类结果（`sqlclass.Info`）：

| 类别 | 命令 |
|---|---|
| `read`（`returns_rows=true`） | 命令表里只读的命令：GET、MGET、STRLEN、GETRANGE、HGET、HGETALL、HSCAN、LRANGE、LINDEX、SMEMBERS、SSCAN、ZRANGE、ZSCAN、XRANGE、XREAD（不含 GROUP）、XINFO、XPENDING、TYPE、TTL、PTTL、EXISTS、SCAN、DBSIZE、INFO、PING、TIME、OBJECT、MEMORY USAGE/STATS/DOCTOR、CONFIG GET、CLIENT LIST/INFO/GETNAME/ID、SLOWLOG GET/LEN、LATENCY 只读子命令、COMMAND*、ACL LIST/USERS/GETUSER/CAT/WHOAMI/LOG、CLUSTER 只读子命令、PUBSUB 只读子命令、SORT_RO、GEO*_RO、BITFIELD_RO、JSON 只读命令、`SORT`/`GEORADIUS*`/`BITFIELD` 不带写选项时 |
| `dml` | 写数据：SET、DEL、UNLINK、EXPIRE、RENAME、HSET、LPUSH、ZADD、XADD、XACK、XGROUP、XREADGROUP、PUBLISH、FLUSHDB、FLUSHALL、SWAPDB、MOVE、COPY、RESTORE、JSON 写命令… |
| `admin` | CONFIG SET/REWRITE/RESETSTAT、CLIENT KILL/PAUSE/UNPAUSE/UNBLOCK/NO-EVICT/NO-TOUCH、SLOWLOG RESET、LATENCY RESET、MEMORY PURGE、ACL SETUSER/DELUSER/LOAD/SAVE/DRYRUN、SAVE、BGSAVE、BGREWRITEAOF、SCRIPT KILL、FUNCTION KILL、CLUSTER 写子命令 |
| `tx` | MULTI、EXEC、DISCARD、WATCH、UNWATCH，以及界面事务按钮发的 BEGIN、COMMIT、ROLLBACK（会话里分别当作 MULTI、EXEC、DISCARD） |
| `session` | SELECT（`keyword=USE`，只读会话放行，智能体按白名单检查目标库）、CLIENT SETNAME |
| `other` | 命令表里没有的命令（按写处理：只读会话拒绝，白名单下拒绝） |

- `keyword`：主命令大写（有子命令时为 `CONFIG SET` 这种两段式；SELECT 为 `USE`）。
- `tables`：按键位置取出的键（`database` 为空 = 当前库；`MOVE k 3`、`COPY a b DB 3` 的目标写 `database: "3"`；`SELECT` 后的命令仍是当前会话的库）。`SCAN`、`KEYS`、`RANDOMKEY`、`FLUSHDB`、`FLUSHALL`、`SWAPDB`、`SORT … BY/GET <模式>`、`EVAL` 一类以及命令表里没有的命令 `tables_complete=false`（有 AI 白名单时拒绝）；不涉及键的命令（INFO、PING、CONFIG GET…）`tables_complete=true` 且没有引用。

### 6.4 危险、确认与禁止（约定）

| 处理 | 命令 | 原因（返回给用户的文字） |
|---|---|---|
| 一律禁止 `forbidden` | `SHUTDOWN` | 关闭服务器 |
| | `DEBUG` 全部子命令 | 可让服务器崩溃、休眠或改写内部状态 |
| | `MODULE LOAD/LOADEX/UNLOAD` | 加载任意动态库（`MODULE LIST` 放行） |
| | `EVAL`、`EVALSHA`、`EVAL_RO`、`EVALSHA_RO`、`FCALL`、`FCALL_RO`、`SCRIPT LOAD/FLUSH`、`FUNCTION LOAD/DELETE/FLUSH/RESTORE` | 执行任意脚本，绕过只读与白名单（`SCRIPT EXISTS`、`FUNCTION LIST/STATS/DUMP` 放行） |
| | `MONITOR`、`SUBSCRIBE`、`PSUBSCRIBE`、`SSUBSCRIBE`、`UNSUBSCRIBE` 系列、`SYNC`、`PSYNC`、`REPLCONF` | 进入订阅 / 复制模式后连接不再返回普通结果，控制台不执行；查看实时命令请用监控页 |
| | `MIGRATE` | 让服务器去连任意地址 |
| | `REPLICAOF`、`SLAVEOF`、`FAILOVER` | 改变复制关系，可能清空本机数据 |
| | `CLUSTER` 拓扑变更（MEET、FORGET、RESET、FAILOVER、ADDSLOTS、DELSLOTS、SETSLOT、REPLICATE、SAVECONFIG、BUMPEPOCH、FLUSHSLOTS、SET-CONFIG-EPOCH 等） | 请在服务器上用 redis-cli 操作 |
| | `KEYS` | 会阻塞整个服务器，请改用 `SCAN 0 MATCH <模式> COUNT 1000` |
| | `CONFIG SET` 改 `dir`、`dbfilename`、`logfile`、`appendfilename`、`appenddirname`、`unixsocket`、`pidfile` 等文件路径类参数 | 可在服务器上写任意文件 |
| | `AUTH`、`HELLO`、`RESET`、`QUIT`、`CLIENT REPLY`、`CLIENT TRACKING`、`CLIENT CACHING`、`READONLY`、`READWRITE` | 会改变会话的认证或协议状态；账号请在连接设置里填 |
| 必须逐条确认 `confirm`（AI 任何档位都弹审批，MCP 与定时任务拒绝）+ 危险提示 | `FLUSHALL`（清空全部逻辑库）、`FLUSHDB`（清空当前逻辑库）、`SWAPDB`、`CONFIG SET`（其余参数）、`CONFIG REWRITE`、`CLIENT KILL`、`CLIENT PAUSE`、`SAVE`（阻塞服务器）、`ACL DELUSER`、`ACL LOAD`、`SCRIPT KILL`、`FUNCTION KILL` | |
| 只有危险提示 `dangerous` | `DEL`/`UNLINK` 多个键、`RESTORE … REPLACE`、`XGROUP DESTROY`、`ACL SETUSER` | |

- 阻塞命令（BLPOP、BRPOP、BLMOVE、BZPOPMIN、XREAD BLOCK、XREADGROUP BLOCK、WAIT…）可以执行，受会话超时约束，「取消」按钮立即生效（§6.6）。
- 禁止项由主干在执行前拦截（drivers.md §12.5），会话里再检查一次；智能体、MCP、定时任务同样适用。
- 「必须确认」的命令：网页版控制台执行前弹确认框（任何环境，§15）；智能体任何档位都弹审批，MCP 与定时任务拒绝。

### 6.5 结果编码（约定）

按回复类型与命令：

| 回复 | 结果 |
|---|---|
| 状态（`+OK`） | `kind=text`，`text` 为状态文字 |
| 整数 | `kind=text`，`(integer) 5` |
| 浮点（RESP3） | `kind=text`，`(double) 3.14` |
| 布尔（RESP3） | `kind=text`，`(true)` / `(false)` |
| 空（nil） | `kind=text`，`(nil)` |
| 字符串 | 合法 UTF-8 且不超过单元格上限：`kind=text`，原文；否则 `kind=rows`，一列 `value`、一行（`$bin` / `$trunc`，值面板可查看十六进制、图片、取完整值） |
| 数组（元素全是标量） | `kind=rows`，两列 `#`（从 1 起）与 `value` |
| 映射（RESP3）或已知的「字段-值」平铺数组（HGETALL、CONFIG GET、HRANDFIELD … WITHVALUES 等） | `kind=rows`，两列 `field`、`value` |
| `ZRANGE … WITHSCORES` 一类 | `kind=rows`，两列 `member`、`score` |
| `XRANGE` / `XREVRANGE` | `kind=rows`，两列 `id`、`fields`（`$json` 对象） |
| `SCAN` / `SSCAN` / `HSCAN` / `ZSCAN` | `kind=rows`：SCAN 一列 `key`，SSCAN 一列 `member`，HSCAN `field`、`value`，ZSCAN `member`、`score`；`cursor` 为下一次的游标；返回游标不为 0 时 `has_more=true`，「继续取」用同样的 MATCH / COUNT / TYPE 从该游标接着扫描（约定） |
| `INFO`、`CLIENT LIST` 等大段文本 | `kind=text` |
| 其他嵌套结构 | `kind=doc`：数组为 JSON 数组，映射为对象，二进制字符串写成 §5 的引号形式 |
| 错误 | 返回错误（主干显示为 `kind=error`），原样带出服务器的错误文字 |

集群模式下无键命令在每个主节点各执行一次时，结果为 `kind=doc`：`{"<节点地址>": <该节点的结果>}`（DBSIZE 另给总数 `"total"`）。

### 6.6 会话（`QueryConn.OpenSession`）

- 每个会话一条独占连接（单机、哨兵；集群为每个节点一条），与表格浏览的连接池分开；`SELECT n` 在会话里切换逻辑库（不发给服务器原样执行，而是换到选中该库的新连接，这样断线重连后仍在同一个库）。
- 事务：`MULTI` / `BEGIN` 开始（之后的命令返回 `QUEUED`），`EXEC` / `COMMIT` 提交并返回每条命令的结果（`kind=doc` 数组），`DISCARD` / `ROLLBACK` 放弃；`WATCH` 状态也记在会话上。有未提交事务时 `InTx()=true`。事务中连接断开（超时、取消、网络）时，下一条命令报「连接已断开，未提交的事务已被服务器放弃」而不会在新连接上执行。事务中不能 `SELECT`。集群模式不支持控制台事务（`MULTI`、`WATCH` 报错）。
- 超时用会话选项的秒数（智能体默认 60 秒）；`Cancel` 关闭会话当前的连接（服务器上阻塞的命令随之结束），下一条命令自动重连。
- 只读会话（`Options().ReadOnly`）里按 §6.3 再分类一次，不是 `read` / `tx` / `SELECT` 的命令返回 `driver.ErrReadOnly`；配置了只读账号时这条连接本身就是只读账号登录的。
- `Explain` 不支持（`Info.console.explain=false`）。`DocumentSession` 不实现（键值结果没有「整篇文档」）。

### 6.7 集群下的控制台（约定）

- 有键的命令按槽路由（跨槽的多键命令由服务器报 CROSSSLOT）。
- 无键命令（INFO、DBSIZE、CONFIG GET、CLIENT LIST、SLOWLOG GET、MEMORY STATS、PING…）在每个主节点各执行一次，结果按节点列出（§6.5）；写类的无键命令（CONFIG SET、CLIENT KILL…）同样发往全部主节点。
- `SCAN` 依次扫描各主节点，游标写成 `<主节点序号>:<游标>`；`DBSIZE` 返回各节点与合计；`RANDOMKEY` 随机选一个主节点。
- `SELECT` 只接受 0。

## 7. 只读

- 双重保证（drivers.md §6）：命令白名单（§6.3 的 `read` 类）+ 可选的只读账号。没有只读账号时连接表单下方提示「只读会话只按命令白名单限制」。
- 一键只读账号（§12）生成的规则：`ACL SETUSER <用户> reset on ><口令> ~<键模式，默认 *> &* -@all +@read -keys +ping +echo +select +hello +info +command +client|setname +client|getname +client|id +cluster|info +cluster|slots +cluster|nodes +cluster|myid`，服务器 7.2+ 另加 `+client|setinfo`，7.0+ 另加 `+cluster|shards`：`@read` 读数据；不给整个 `@connection` 类（其中有 `CLIENT KILL`、`CLIENT PAUSE` 这类管理命令），只放行握手与连接池需要的几条；`+info` 供对象树统计键数；集群的几条只读子命令供客户端发现拓扑；`-keys` 防止阻塞服务器。
- 表格浏览（`/data/query`、`/data/count`、`/data/cell`）、结构、补全只用读命令；只读池里的 `ApplyData`、动作执行、账号操作一律返回 `ErrReadOnly`。

## 8. 键视图（`/data/query`、`/data/apply`、`/data/cell`）

请求里 `db` 为库号，`table` 为键名（§5）。

### 8.1 `/data/query`

```jsonc
// 请求
{"db": "0", "table": "user:1", "where": "", "order_by": "", "limit": 500, "offset": 0, "cursor": ""}
// 响应
{"result": {"kind": "rows", "columns": [...], "rows": [...], "has_more": false, "cursor": "", "duration_ms": 2,
            "editable": {"ok": true, "db": "0", "table": "user:1", "key": ["field"]}},
 "key_info": {"type": "hash", "ttl": -1, "encoding": "listpack", "memory": 120, "length": 3, "extra": {}}}
```

| 类型 | 列 | 分页 | `where` | `order_by` | 编辑键 |
|---|---|---|---|---|---|
| string | `value` | 一行；值超过单元格上限时 `$trunc` / `$bin`（只读取前 64 KB：`GETRANGE`，`len` 为 `STRLEN`），值面板按需取完整值 | — | — | 无（`key: []`） |
| hash | `field`, `value` | `HSCAN` 游标（`cursor`） | 字段模式（HSCAN MATCH，规则同 §4.3 的 filter） | — | `field` |
| list | `index`, `value` | `LRANGE` 按 `offset`/`limit` | 不支持（报错） | — | `index` |
| set | `member` | `SSCAN` 游标 | 成员模式（SSCAN MATCH） | — | `member` |
| zset | `member`, `score` | 无 where：`ZRANGE` 按名次 `offset`/`limit`；有 where：`ZSCAN` 游标 | 成员模式（ZSCAN MATCH） | `score:asc`（默认）/ `score:desc` | `member` |
| stream | `id`, `fields`（`$json` 对象，保持字段顺序） | `XRANGE` / `XREVRANGE`，`cursor` 为下一页的起始 ID | 不支持 | `id:asc`（默认）/ `id:desc` | `id` |
| ReJSON-RL | `json`（`$json`，整篇文档） | 一行 | — | — | 无 |
| 其他（模块类型等） | `info` | 一行说明 | — | — | 不可编辑，`reason` 说明用控制台 |

- 列带 `origin`（列名）与 `table`、`db`，`kind`：值列为 `text`（含二进制时单元格是 `$bin`），`index` 为 `int`，`score` 为 `float`，`id` 为 `string`，`fields`、`json` 为 `json`。
- `key_info`：`type`（TYPE）、`ttl`（秒，-1 永不过期）、`encoding`（OBJECT ENCODING，取不到为空）、`memory`（MEMORY USAGE，取不到为 0）、`length`（STRLEN / HLEN / LLEN / SCARD / ZCARD / XLEN / JSON 为文档字节数）、`extra`：
  - stream：`{"first_id", "last_id", "last_generated_id", "entries_added", "max_deleted_entry_id", "groups": [{"name", "consumers", "pending", "last_delivered_id", "entries_read", "lag", "consumer_list": [{"name", "pending", "idle_ms", "inactive_ms"}]}]}`（消费组侧栏用；最多 50 个组、每组 50 个消费者）
  - ReJSON-RL：`{"json_type": "object"}`
  - hash 有字段过期时间（Redis 7.4+）：`{"field_ttl": true}`
- 键不存在返回 404。`editable.ok` 在只读连接 / 只读池为 false（`reason`）。
- `/data/count` 返回键的元素个数（与 `key_info.length` 相同；有 `where` 时按模式扫描计数）。

### 8.2 `/data/apply`

请求同 drivers.md §5：`{db, table, changes: [{op, key?, set?, old?, values?, args?}], dry_run}`；返回 `{statements, applied, failed_at, error?, atomic, inserted_keys?}`。

通用操作（表格编辑）：

| 类型 | insert（`values`） | update（`key` + `set`，`old` 做乐观并发） | delete（`key`） |
|---|---|---|---|
| string | — | `set.value` → `SET k v KEEPTTL`（Redis 6.0 以下先取 PTTL 再写回） | — |
| hash | `{field, value}` → HSET（字段已存在报冲突） | 改值 → HSET；改字段名 → HDEL 旧 + HSET 新 | HDEL |
| list | `{value}` → RPUSH | `set.value` → LSET（`old.value` 与当前 LINDEX 比对） | 占位删除：LSET 为唯一占位值再 `LREM k 1 占位值`（同一次提交的多处删除共用一个占位值、一次 LREM） |
| set | `{member}` → SADD | 改成员 → SREM 旧 + SADD 新 | SREM |
| zset | `{member, score}` → ZADD | 改分数 → `ZADD k XX`；改成员 → ZREM 旧 + ZADD 新 | ZREM |
| stream | `{id?, fields}`（`fields` 的写法同下表 `xadd`；没有 `fields` 时其余列当字段）→ XADD（id 空为 `*`） | 不支持（Stream 条目不能修改） | XDEL |
| ReJSON-RL | — | `set.json` → `JSON.SET k $ <文档>` | — |

Redis 专用操作（`args` 为参数，值按 §5 的单元格写法）：

| op | 参数 | 命令 |
|---|---|---|
| `set` | `value`，`ttl?`（秒；不传保留原 TTL） | `SET k v KEEPTTL` / `SET k v EX ttl` |
| `hset` / `hdel` | `field`、`value` / `field` | HSET / HDEL |
| `lset` | `index`、`value`（`old.value` 可选） | LSET |
| `lpush` / `rpush` | `value` 或 `values`（数组） | LPUSH / RPUSH |
| `lrem` | `index`（占位删除这个位置，可带 `old.value` 校验）或 `value` + `count`（按值删除） | LSET + LREM / LREM |
| `sadd` / `srem` | `member` | SADD / SREM |
| `zadd` / `zrem` | `member`、`score` / `member` | ZADD / ZREM |
| `xadd` / `xdel` | `id?`、`fields`（JSON 对象、`[[字段, 值], …]`（同一字段可以出现多次）或这两种写法的 JSON 文本） / `id` | XADD / XDEL |
| `expire` / `persist` | `ttl`（秒，-1 = 永不过期） / — | EXPIRE / PERSIST |
| `rename` | `new_name`，`replace?`（默认 false 用 RENAMENX） | RENAMENX / RENAME |
| `json_set` | `path`（默认 `$`）、`value`（`$json`） | JSON.SET |
| `json_del`（扩展） | `path` | JSON.DEL |
| `xgroup_create`（扩展） | `group`、`id`（默认 `$`） | XGROUP CREATE … MKSTREAM |
| `xgroup_destroy`（扩展） | `group` | XGROUP DESTROY |
| `xgroup_setid`（扩展） | `group`、`id` | XGROUP SETID |
| `xgroup_delconsumer`（扩展） | `group`、`consumer` | XGROUP DELCONSUMER |

- 字段顺序（约定）：主干解出来的 `set`、`args`… 是 map，嵌套对象的字段顺序已经丢了；驱动从这处修改的原始 JSON（`DataChange.Raw`）里取 JSON 值的原文，JSON 文档（ReJSON 的 `update`、`json_set`、新建键）与 Stream 消息字段（`xadd`、`insert`、新建键）都按提交时的顺序写入，数字写法与字符串内容也原样（不做 `<` `>` `&` 转义）。没有原文时（导入等内部调用）JSON 文档按解码后的值写、Stream 字段按名称排序。
- 原子性：单机、哨兵与集群（一次提交只涉及一个键，在同一个槽）都在 `WATCH k` 之后先核对类型与全部 `old`，再 `MULTI … EXEC` 一次执行，`atomic=true`；核对不符返回 `failed_at` 为那一处、`applied=0`、「该行已被别人修改或删除，请刷新后重试」；EXEC 因 WATCH 失败返回同样的错误。只有集群里的跨槽改名（`rename` 到另一个槽）不在同一事务里（`DUMP` + `RESTORE` + `DEL`，`atomic=false`）。
- `dry_run` 只返回命令文本，不连服务器写任何东西。命令文本是能直接在控制台执行的写法（参数按需加引号），超过 512 字节的值截断显示为 `"前 512 字节…"(共 N 字节)`。
- 键不存在时：Redis 专用操作 `set` / `hset` / `lpush` / `rpush` / `sadd` / `zadd` / `xadd` / `json_set` / `xgroup_create` 按自己的类型创建键（一次提交里第一处这样的修改决定类型）；通用的 insert / update / delete（按键现有的类型解释）与其余操作报「键不存在」。类型不符报「键的类型是 X，不能执行这处修改」。

### 8.3 `/data/cell`

`{db, table, column, key}`：string 的 `value`（`GETRANGE`，上限 16 MB，超出给 `$trunc`/`$bin` 与真实 `len`）、hash 的 `value`（`key.field`）、list 的 `value`（`key.index`）、stream 的 `fields`（`key.id`）、ReJSON 的 `json`。

## 9. 结构与补全

- `GET /databases/{db}/tables/{table}`（StructureReader）：`{kind: "key", name, db, fields, indexes: [], key, stats: {count: 长度, size: 内存}, extra: {type, ttl, encoding}}`。hash 的 `fields` 为抽样的前 200 个字段（类型为 string / int / float / json，`sample` 为示例值），其他类型为对应的列（`value`、`member`、`score`…）。注意 URL 路径里的键名不能含 `/`，键视图不用这个接口。
- 补全（Completer）：`GET /databases/{db}/completion` 返回 `{tables: {"user:": [], "user:1": ["name", "age"], …}}`：扫描最多 2000 个键（1 秒内），给出前两层的键前缀（以分隔符结尾）与最多 300 个示例键，其中字段不超过 100 个的 hash 附上字段名。前端用它补全键名与 HGET 一类命令的字段。

## 10. 对象树动作（`/actions`，drivers.md §12.8）

| 动作 | 节点 | 参数 | 预览的命令 / 说明 |
|---|---|---|---|
| `new_key` | 库、文件夹 | `name`、`type`（string / hash / list / set / zset / stream / ReJSON-RL）、`value`、`ttl`（秒，空或 -1 = 不过期） | 按类型：`SET k v NX`；`HSET k f v …`；`RPUSH k …`；`SADD k …`；`ZADD k s m …`；`XADD k * f v …`；`JSON.SET k $ v NX`；有 ttl 再 `EXPIRE k ttl`。`value`：string 为原文；hash、stream 为 JSON 对象（或 `[[字段, 值], …]`）或每行 `字段 值`，字段按写的顺序；list、set 为 JSON 数组或每行一个；zset 为 JSON 对象 `{成员: 分数}` 或每行 `分数 成员`；ReJSON 为 JSON（原文写入）。键已存在报错 |
| `rename` | 键 | `new_name` | `RENAMENX`（集群跨槽：`DUMP` + `RESTORE` + `DEL`，三步、不在同一事务里） |
| `ttl` | 键 | `ttl`（秒，-1 = 永不过期） | `EXPIRE` / `PERSIST` |
| `drop` | 键 | — | `UNLINK k`（危险动作，输入键名确认） |
| `delete_keys` | 库、文件夹 | `pattern`（空 = 文件夹自己的模式 `ref.table`；库节点必须填） | 预览先完整扫描一遍给出 `count`（匹配数量）与最多 10 个示例键（在 `warnings` 里）；扫描超过 30 秒时数量为下限并提示。执行：`SCAN 0 MATCH <模式> COUNT 1000` 逐批 `UNLINK`（集群按主节点逐个扫描）。不在同一事务里 |
| `flush` | 库 | — | `FLUSHDB ASYNC`（Redis 4.0 以下为 `FLUSHDB`）；集群为每个主节点各一步；`count` 为键数 |

动作执行要写权限、连接不是只读（主干校验），驱动在只读池上再拒绝一次；每一步记审计（`object.<动作>`）。

## 11. 监控（MonitorProvider，`GET /monitor`）

| 分区 ID | 类型 | 刷新 | 只给管理者 | 内容 |
|---|---|---|---|---|
| `status` | metrics | 5 秒 | | 指标见下表（集群为各主节点之和，比率重新计算） |
| `processes` | table | 5 秒 | 是 | `CLIENT LIST`：`id`、`node`（集群）、`addr`、`name`、`user`、`db`、`cmd`、`age`（秒）、`idle`（秒）、`flags`、`qbuf`、`omem`；`row_key=id`（集群为 `<节点>/<id>`）；动作 `kill`（CLIENT KILL ID） |
| `keyspace` | table | 手动 | | `INFO keyspace`：`db`、`keys`、`expires`、`avg_ttl`（毫秒）；集群按节点 |
| `bigkeys` | table | 手动 | | 大键分析（§11.1） |
| `slow` | table | 手动 | 是 | `SLOWLOG GET 128`：`id`、`node`（集群）、`time`（datetime）、`duration`（ms，由微秒换算）、`command`（参数以空格连接，单个参数超过 64 字节截断，整条最多 512 字节）、`client`、`client_name`；动作 `reset`（SLOWLOG RESET，清空整个慢日志，`id` 被忽略） |
| `commandstats` | table | 手动 | | `INFO commandstats`：`command`、`calls`、`usec`、`usec_per_call`、`rejected_calls`、`failed_calls` |
| `info` | kv | 手动 | | `INFO everything` 的全部字段（`<分区>.<字段>`；集群为 `<节点> <分区>.<字段>`） |
| `variables` | kv | 手动 | | `CONFIG GET *`（集群取第一个主节点）；`requirepass`、`masterauth`、`tls-key-file-pass` 等口令类打码 |

`status` 指标（`MetricDef`）：

| key | 名称 | unit | rate | chart |
|---|---|---|---|---|
| `ops` | 每秒命令数（instantaneous_ops_per_sec） | ops | | ops |
| `commands` | 命令总数（total_commands_processed） | ops | 是 | ops |
| `connected_clients` | 客户端连接 | count | | clients |
| `blocked_clients` | 阻塞的客户端 | count | | clients |
| `used_memory` | 已用内存 | bytes | | memory |
| `used_memory_rss` | 常驻内存（RSS） | bytes | | memory |
| `hit_rate` | 命中率（keyspace_hits / (hits + misses)，按区间差值） | percent | | hits |
| `keyspace_hits` / `keyspace_misses` | 命中 / 未命中 | ops | 是 | hits2 |
| `net_input` / `net_output` | 网络入 / 出（total_net_input_bytes / total_net_output_bytes） | bytes_rate | 是 | net |
| `expired_keys` / `evicted_keys` | 过期 / 淘汰键 | ops | 是 | evict |
| `keys` / `expires` | 键总数 / 有过期时间的键 | count | | keys |
| `mem_fragmentation_ratio` | 内存碎片率（×100 的百分比） | percent | | frag |

`hit_rate`：驱动在每次取样时用 `keyspace_hits`、`keyspace_misses` 的累计值算总体命中率（百分比），界面直接画。

### 11.1 大键分析（`bigkeys`，后台、可取消）

- `GET /monitor/bigkeys?op=start&db=0&limit=100&type=&pattern=&samples=5`：开始扫描（同一连接同时只有一个扫描；已在运行时返回当前状态）。`op=cancel` 取消；不带 `op` 取当前状态与结果。
- 扫描：`SCAN … COUNT 1000`（`TYPE` 过滤与 `MATCH` 可选）逐批，每批用流水线取 `MEMORY USAGE k SAMPLES <samples>`、元素个数与 `TTL`，保留内存最大的 `limit` 个；每批之间让出 2 毫秒，避免占满服务器。集群依次扫描各主节点。
- 返回 `{columns, rows, values}`：`rows` 按内存降序，列 `key`、`db`、`type`、`bytes`（bytes）、`length`（int）、`ttl`（秒）、`node`（集群）；`values` 为进度：`state`（idle / running / done / canceled / error）、`scanned`（已扫描键数）、`total`（DBSIZE）、`started_at`、`finished_at`（毫秒时间戳）、`error`、`db`、`by_type`（各类型的键数与总内存，JSON 文本）。
- 不支持 `MEMORY USAGE` 的服务器（Dragonfly 等）按元素个数排序，`bytes` 为空。

### 11.2 动作

`POST /monitor/action {section, action, id}`：`processes` + `kill`（`CLIENT KILL ID <id>`，集群发到对应节点），`slow` + `reset`。只限连接管理者，记审计。

## 12. 账号（ACL，AccountAdmin）

- `AccountsInfo`：标题「ACL 用户」，列 `user`、`enabled`、`passwords`（口令数）、`keys`（键模式）、`channels`、`commands`（命令规则摘要）、`selectors`（数量）；键 `["user"]`。
- 操作：

| op | 范围 | 字段 | 生成的命令（预览里口令打码为 `>******`） |
|---|---|---|---|
| `create` | list | `user`*、`password`、`enabled`（默认开）、`keys`（默认 `~*`）、`channels`（默认 `&*`）、`commands`（默认 `+@all`） | `ACL SETUSER <user> reset on|off ><口令>|nopass <keys> <channels> <commands>`；用户已存在时报错 |
| `readonly` | list | `user`*、`password`*、`keys`（默认 `~*`） | §7 的只读规则 |
| `save` | list | — | `ACL SAVE`（服务器没有配置 aclfile 时由服务器报错） |
| `set_password` | row | `password`* | `ACL SETUSER <user> resetpass ><口令>` |
| `enable` / `disable` | row | — | `ACL SETUSER <user> on` / `off` |
| `set_rules` | row | `rules`*（例如 `~app:* +@read -@dangerous`，按 §6.2 拆成参数；规则里的 `>口令` 在预览里打码） | `ACL SETUSER <user> <rules…>` |
| `drop` | row（danger） | — | `ACL DELUSER <user>`；不能删除当前登录的用户（`ACL WHOAMI`） |

- `AccountDetail`：`language=redis`，行为 `ACL LIST` 里该用户的规则写成可重建的 `ACL SETUSER …`（口令哈希 `#…` 打码为 `#******`），以及 `ACL GETUSER` 的各项（flags、selectors）作为注释行。
- 集群：账号操作在每个节点（含从节点）各执行一次（ACL 不随集群复制），列表取第一个主节点。
- 服务器不支持 ACL（Redis 5、Dragonfly 的部分版本）时返回错误「该服务器不支持 ACL」。

## 13. 导入导出与备份

### 13.1 键视图的导入导出（界面通用）

- 导出：键视图工具栏的「导出」走通用 `/export`（`table` = 键名），按页调用 `BrowseData`，得到 CSV / TSV / JSON / NDJSON / Excel / Markdown（列与键视图相同）。
- 导入：通用 `/import`（`table` = 键名，JSON / NDJSON / CSV / TSV / Excel），每 500 行一批调用 `ApplyData` 的 `insert`：hash 需要 `field`、`value` 列，list 需要 `value`，set 需要 `member`，zset 需要 `member`、`score`，stream 为 `id`（可空）+ 其余列作为字段。通用的 insert 按键现有的类型解释，所以导入前要先在对象树里建好键（类型由已有的键决定），键不存在时报「键不存在」。

### 13.2 备份方式（`backup.Kit`，驱动 `redis`）

| 方式 | 扩展名 | 下载为原始格式 | 说明 |
|---|---|---|---|
| `lemi`（默认） | `.lemiredis` | `application/x-ndjson` | 逐库 SCAN，每键 `DUMP` + 剩余 TTL + 类型，NDJSON |
| `commands`（约定：drivers.md 只列了 lemi，这里增加可读的命令文本） | `.redis` | `text/plain` | 每键还原成 `DEL` + `SET`/`HSET`/`RPUSH`/`SADD`/`ZADD`/`XADD`/`JSON.SET` + `PEXPIRE`，redis-cli 也能直接执行（`redis-cli -n 0 < 文件`） |

- 计划可选逻辑库（`select_databases=true`），不选 = 全部有键的库。集群只有 0。
- 一致性：SCAN 不是快照，备份期间被修改的键以读到时为准（与 redis-cli `--rdb` 以外的所有逻辑导出一致）；SCAN 保证备份开始时就存在、全程没被删除的键一定被导出。
- 还原：`database_map` 可以把源库映射到别的库号（`{"0": "5"}`）；目标库非空时需要输入 `db<库号>` 确认，确认后同名键被覆盖（RESTORE … REPLACE / 先 DEL），其他键保留。TTL：按备份时剩余的毫秒数重新设置（备份里同时记了到期时刻；Go 接口 `RestoreOptions.AbsTTL` 可按原到期时刻还原并跳过已过期的键，备份还原界面固定按剩余毫秒数）。按批流水线执行（每批最多 100 个键或 32 MB）。
- 跨版本：`RESTORE` 报 DUMP 版本或校验和错误（目标服务器比源旧，例如 Redis 8 的备份还原到 Valkey 8 / Redis 7）时，驱动自己解码 DUMP（§13.4）按类型重建；模块类型（ReJSON）用备份里另存的 JSON 文本 `JSON.SET`，其他模块类型无法重建时记为失败并继续下一个键（还原结果里列出）。
- 还原校验：需要空间备份设置里的 Redis 校验连接（`verify_connections.redis`，必须是本空间非只读的 Redis 连接）。在校验连接上找一个空逻辑库（从最大的库号往下找 `DBSIZE=0` 的；集群要求整个集群为空），按源库逐个还原进去，比对键数与内容哈希（§13.5），比对完删除还原进去的键（还原时把每个键名记进临时文件，逐批 500 个 UNLINK；即使取消也执行），结果写 `temp_db_dropped`。
- 扫描去重：SCAN 可能把同一个键返回多次，导出时按键名的 MD5 去重（每千万个键约占 250 MB 内存）。

### 13.3 `.lemiredis` 格式（NDJSON，每行一个 JSON 对象，UTF-8）

```jsonc
{"t": "header", "format": "lemiredis/1", "created_at": 1764633600000, "source": {"product": "Redis", "version": "8.0.2", "mode": "standalone", "rdb_version": 12}, "databases": ["0", "3"]}
{"t": "db", "db": "0"}
{"t": "key", "key": "user:1", "type": "hash", "ttl": -1, "expire_at": 0, "dump": "<base64>", "size": 87}
{"t": "key", "key_b64": "/wBhYmM=", "type": "string", "ttl": 59000, "expire_at": 1764633659000, "dump": "<base64>", "size": 12}
{"t": "key", "key": "doc:1", "type": "ReJSON-RL", "ttl": -1, "expire_at": 0, "dump": "<base64>", "size": 64, "json": "{\"a\":1}"}
{"t": "end", "db": "0", "keys": 3, "hash": "<64 位十六进制>"}
{"t": "done", "keys": 3}
```

- `key`：合法 UTF-8 时写 `key`，否则写 `key_b64`（标准 base64）。`ttl` 为备份时的剩余毫秒（-1 = 不过期），`expire_at` 为到期时刻（毫秒时间戳，0 = 不过期）。`dump` 为 DUMP 的原始字节（base64，含服务器的 RDB 版本与 CRC64 尾部）。`size` 为 DUMP 字节数。
- `end` 的 `hash` 是该库的内容哈希（§13.5）；`done` 出现在最后，缺少它说明文件被截断（还原时报错）。
- 读取用流式 JSON 解码，不限单行长度（大键的 DUMP 可能有几百 MB，内存占用约为该键 DUMP 大小的 3 倍）。

### 13.4 DUMP 解码（`internal/datadump/redis/rdb.go`）

解码 DUMP 负载（`类型字节 + 对象 + RDB 版本(2 字节 LE) + CRC64(8 字节 LE)`），覆盖 Redis 6 到 8.x（RDB 版本 9–17）与 Valkey 的全部内置类型：string（整数编码、LZF 压缩）、list（linkedlist、ziplist、quicklist、quicklist 2 的 PLAIN / PACKED 节点）、set（hashtable、intset、listpack）、zset（ZSET、ZSET_2、ziplist、listpack）、hash（hashtable、ziplist、listpack、Redis 7.4+ 的字段过期 `HASH_METADATA` / `HASH_LISTPACK_EX` 及其 RC 版本）、stream（类型 15 / 19 / 21：条目、删除标记、首末 ID、`entries_added`、`max_deleted_entry_id`、消费组、PEL、消费者及 `active_time`；Redis 8.8+ 的类型 27 另有每个消费组的「放回列表」（XNACK）与流的幂等写入（IDMP）设置、跟踪中的生产者记录）；模块类型只取出模块名（`ReJSON-RL` 等）。

- 整个负载必须正好解析完，多出或缺少字节都报「不支持的格式」，更新的服务器格式不会被静默误读；不认识的类型（例如没有发布过的类型 26）同样报错。解码失败的键：还原时记为失败并继续，命令文本里原样写 `RESTORE`。
- listpack、ziplist 必须以 0xFF 结尾，intset、LZF 越界都报错。
- 用途：跨版本还原时按类型重建、命令文本导出、内容哈希。用 Redis 6、7、8（8.12）与 Valkey 8 的真实 DUMP 输出逐类型逐编码比对（与命令读出的值一致）。

### 13.5 内容哈希（约定）

每个键的逻辑摘要 = SHA-256(类型 ‖ 规范化的值 ‖ 是否有过期时间)，与编码、RDB 版本、条目顺序无关的部分做了规范化：string 为字节；list 按顺序；set 成员排序；hash 字段排序（不含字段过期时间）；zset 按成员排序（分数用最短往返文本）；stream 为条目（ID 与字段值，按 ID）+ 最后 ID（0-0 不计）+ 消费组（名字与 last-delivered-id；不含 PEL、放回列表、消费者与幂等写入记录，按类型重建时还原不了它们）；模块类型为 DUMP 去掉 10 字节尾部后的字节。库的内容哈希 = 全部键的 SHA-256(键名 ‖ 逻辑摘要) 按 256 位无符号整数求和（与扫描顺序无关），写进清单（`hash_algorithm = "lemi-redis-sum256/1"`）与 `.lemiredis` 的 `end` 行。校验时对还原进去的库同样计算并比对；键数不同、哈希不同都记入 `mismatches`。

### 13.6 命令文本（`.redis`）

```
# Lemi Redis 命令导出（lemiredis-commands/1）
# 来源：Redis 8.12.0 standalone，2026-12-02 03:00:00 UTC
SELECT 0
DEL user:1
HSET user:1 name alice age 30
PEXPIRE user:1 3600000
DEL "\xff\x00abc"
SET "\xff\x00abc" "\x01\x02"
DEL events
XADD events 1764633600000-0 type login uid 1
XSETID events 1764633600000-0 ENTRIESADDED 1 MAXDELETEDID 0-0
XGROUP CREATE events workers 0-0 ENTRIESREAD 0
# 流的消费组里待确认的消息（PEL）不能按类型重建，已跳过
DEL mod:1
RESTORE mod:1 0 "<模块类型的 DUMP，\x 转义>" REPLACE
# end db 0 keys=4 hash=<64 位十六进制>
# done 4
```

- 参数按 §6.2 的写法加引号（只在需要时）；每条命令最多 500 个元素，大集合拆成多条。浮点分数用最短往返文本，`inf` 写 `+inf` / `-inf`。不能完整重建的部分（PEL 等）写成注释，同一种提醒只写一次。
- 空的流：从没写过消息的（`XGROUP CREATE … MKSTREAM` 建的）借一个临时消费组 `__lemi_restore__` 建流再删掉，最后 ID 保持 0-0；消息删光了的写 `XADD k MAXLEN 0 <最后 ID> _ _` 再 `XSETID`。
- 按导出时的服务器版本写选项，还原时按目标服务器的版本调整：`XSETID` 的 `ENTRIESADDED` / `MAXDELETEDID` 与 `XGROUP CREATE` 的 `ENTRIESREAD` 在 7.0 以下去掉；`XGROUP CREATECONSUMER` 在 6.2 以下跳过；字段过期时间 `HPEXPIREAT k <毫秒时刻> FIELDS n f…` 在 7.4 以下（含 Valkey 8）跳过；幂等写入设置 `XCFGSET k IDMP-DURATION d IDMP-MAXSIZE m` 在 8.6 以下跳过（不是默认值时提醒）。跳过的部分记入还原结果的提醒。
- 还原只执行这些命令（白名单，防止被篡改的备份文件执行任意命令）：SELECT、DEL、UNLINK、SET、HSET、RPUSH、SADD、ZADD、XADD、XSETID、XGROUP CREATE、XGROUP CREATECONSUMER、XGROUP DESTROY（只许删 `__lemi_restore__`）、XCFGSET、JSON.SET、EXPIRE、PEXPIRE、PEXPIREAT、HPEXPIRE、HPEXPIREAT、RESTORE；参数个数不够的行直接拒绝。`SELECT` 按库号映射改写；按 100 条一批流水线执行；`RESTORE` 报版本不兼容时解码后按类型重建。最后一行 `# done N` 缺失说明文件被截断。

### 13.7 安全

- `.lemiredis` 与命令文本都可能来自存储目标上被篡改的文件：命令文本只执行白名单命令；`RESTORE` 负载由服务器校验 CRC64（`sanitize-dump-payload` 由服务器配置决定）。建议备份计划开启加密（AES-GCM 同时保证完整性）。
- 备份过程只用读命令（SCAN、TYPE、PTTL、DUMP、JSON.GET），可以用只读账号；还原、校验需要写权限。

## 14. AI 与 MCP

- 环境块里的示例写法：`HGETALL user:1`；`list_tables` 走对象树（库 → 文件夹 → 键，最多 1000 个键），`describe_tables` 返回键的结构（§9）；`run_query` 只接受 `read` 类命令；`explain_query` 不支持。
- 白名单写法 `库号.键模式`（`0.session:*`），按 §5 编码后的键名区分大小写匹配；SCAN、KEYS、FLUSHDB 等引用不完整的命令在有白名单时拒绝（§6.3）。
- §6.4 的「必须确认」命令在任何档位都弹审批，MCP 与定时任务拒绝；「一律禁止」的命令任何来源都不执行。

## 15. 网页版（`lemi-console/src/drivers/redis`）

界面部分都经 `registerLanguage('redis', …)` 与 `registerDriverUI('redis', …)` 登记（drivers.md §11.1）。

- 语言：CodeMirror 的 Redis 命令语言（命令名、引号字符串、数字、注释着色），命令名补全（带分组、只读 / 写 / 需确认 / 禁止标记与简介）、键名补全（补全接口的键与前缀）、hash 字段补全（`HGET k ` 之后），命令参数提示（光标所在命令的参数写法，当前参数高亮）；切分与服务端一致（共用 `split_cases.json`）；`danger` 对命令表里「必须确认」的命令（§6.4）返回「命令（简介）」，控制台执行前在任何环境都先确认；`browseTemplate` 为 `TYPE <键>`（键视图自己按类型生成查看命令）。命令表 `commands.ts` 由 Go 侧生成。
- 键视图（`DriverUI.dataView`，表格标签整个换掉）：上方键信息（类型、TTL 可改、编码、内存、长度、刷新、改名、删除、在控制台打开），下方按类型：string 值编辑器（文本 / JSON / 十六进制 / 图片，大值先加载完整值再编辑）；hash / list / set / zset / stream 表格（增删改、字段 / 成员模式过滤、zset 按分数正倒序、list 插入首尾、stream 消费组侧栏）；ReJSON 树编辑。string、ReJSON 的保存走通用 update（带旧值做乐观并发），list 删除走通用 delete（带旧值），stream 新增 / 删除与消费组用 §8.2 的扩展操作，TTL 用 `expire` / `persist`，改名用 `rename`，删除键走 `/actions` 的 `drop`。
- 对象树：库节点显示为 `db0`（`DriverUI.label`，控制台库下拉、备份选库与还原映射同样显示），文件夹与键按 §4；「新建键」「按模式删除」「清空库」接管为专用对话框（`DriverUI.actions`）：按模式删除先统计匹配数量、输入数量确认，请求里总带明确的 `params.pattern`；清空库输入 `db<n>` 确认。名称过滤传给 `/nav`（explorer 的通用改动：非关系库的非根层按过滤条件重新取，防抖 300 毫秒；「加载更多」合并分页里重复出现的文件夹并累加数量）。
- 监控：通用监控页，`bigkeys` 与 `slow` 两个分区换成 Redis 专用面板（`DriverUI.monitorPanels`：开始 / 取消扫描、1.5 秒取一次进度、按类型汇总；慢日志的参数展开与清空）。账号：通用账号页。
- 备份：沿用通用备份页（按 `/backups/methods` 选库与校验连接）；方式名称与说明、还原方式、校验连接说明在 `backup` 词条里（`method.commands`、`methodHelp.lemi_redis`、`methodHelp.commands`、`restore.methodCommands`、`form.verifyConnHelpRedis`）；还原向导对 Redis 按逻辑库号映射，命令文本备份用 `commands` 还原。

## 16. 约定汇总（契约没写清、由本驱动决定）

1. 库节点 `name` 为库号 `"0"`（与白名单一致），界面显示 `db0`；根层除有键的库外总显示 0 与默认库。
2. 文件夹节点的 `ref.table` 为该文件夹的键模式；`delete_keys` 的 `pattern` 为空时用它。
3. 键名、模式、路径段的二进制安全编码（§5）。
4. 对象树过滤：无通配符按「包含、不区分大小写」，有通配符按 Redis glob。
5. 控制台结果按回复类型编码（§6.5），SCAN 系列的「继续取」接着扫描。
6. BEGIN / COMMIT / ROLLBACK 映射为 MULTI / EXEC / DISCARD；集群不支持控制台事务。
7. 集群里无键命令发往全部主节点，结果按节点列出。
8. 危险 / 确认 / 禁止清单（§6.4）：脚本类与订阅类一律禁止，KEYS 禁止并提示 SCAN，CONFIG SET 文件路径类参数禁止、其余必须确认。
9. 表格提交在 WATCH + MULTI/EXEC 里执行（`atomic=true`），集群跨槽改名除外。
10. 新增备份方式 `commands`（可读的命令文本）；还原到非空库在确认后用 REPLACE 语义；内容哈希按 §13.5 规范化。
11. 校验连接上自动选一个空逻辑库，校验结束只删除还原进去的键。
12. 大键分析为后台任务，经 `GET /monitor/bigkeys?op=start|cancel` 控制；慢日志分区带 `reset` 动作（清空整个慢日志）。
13. 控制台事务中连接断开：在新连接建立时（go-redis 的 OnConnect）发现会话在事务或 WATCH 中，就放弃这条连接并报「连接已断开，未提交的事务已被服务器放弃」，不会把后面的命令发到不在事务里的新连接上。
14. 只读账号不给整个 `@connection` 类，只放行握手、连接池与集群拓扑需要的子命令（§7）。
15. 命令文本对目标服务器版本不支持的选项与命令按 §13.6 去掉或跳过，并记入还原提醒；空的流按 §13.6 重建，最后 ID 与原来一致。
16. DUMP 解码要求整个负载解析完（§13.4），解码不了的键按失败处理而不是猜测格式。
17. JSON 文档与 Stream 消息字段按提交时的字段顺序写入（§8.2）：驱动从 `DataChange.Raw` 保序解析；Stream 字段另接受 `[[字段, 值], …]`（网页版新增消息用它，JS 对象会把整数样的字段名排到前面）。

## 17. 测试

- 不连服务器的单元测试随 `go test ./...` 运行：切分与参数解析（与前端共用 `testdata/split_cases.json`）、命令表与分类、只读矩阵、键名编码、DUMP 解码的边界（LZF、listpack、ziplist、intset、模块名、截断与未知类型）、内容哈希的顺序无关性、备份方式与驱动描述一致。
- 集成测试连真实服务器，没有设置环境变量时跳过。本机用 `internal/driver/redis/testdata/docker-redis.sh up` 起容器（单机 Redis 6 / 7 / 8、Valkey 8 与加载了 RedisJSON 的 Redis 7.4（redis-stack-server）都带口令、一个容器里的 3 主集群、主节点 + 哨兵，容器名 `lemi-redis-*`），它最后打印 `LEMI_TEST_REDIS`、`LEMI_TEST_REDIS_PASSWORD`、`LEMI_TEST_REDIS_CLUSTER`、`LEMI_TEST_REDIS_SENTINEL`；测完 `docker-redis.sh down` 删除容器与匿名卷。CI 的 `redis-test` 任务同样用这个脚本。

```
go test -count=1 -p 1 ./internal/driver/redis/... ./internal/datadump/redis/...
```

| 测试 | 内容 |
|---|---|
| `internal/driver/redis` `TestStandalone` | 每台单机服务器：对象树（分组、分页、过滤）、控制台（编码、事务、SCAN 续取、取消、只读会话）、键视图各类型的浏览与编辑（乐观并发、整体原子、预览）、对象动作、结构与补全、监控、ACL 与只读账号 |
| `TestCluster` / `TestSentinel` | 集群的槽路由、无键命令分发、跨槽改名、SCAN 游标；哨兵发现主节点 |
| `TestRedisHTTP` | 完整 HTTP 栈：驱动描述、连接、对象树过滤与分页、控制台（KEYS / 脚本被拒、SELECT）、查看者只读、键视图编辑与取完整值、导出导入、对象动作、监控、ACL、备份 → 还原校验 → 还原（确认覆盖）、命令文本下载 |
| `TestRedisHTTPFieldOrder` | 每台服务器经 HTTP 提交：Stream 字段（对象含整数样的字段名、`$json`、字段对、通用 insert、新建键、预览）与 JSON 文档（有 JSON 模块时：update、`json_set`、新建键、读回）都按提交时的顺序 |
| `TestRedisAITools` / `TestRedisAIConfirm` | 智能体工具：白名单（库号.键模式）、只读查询、禁止与必须确认的命令、MCP 拒绝 |
| `internal/datadump/redis` | 真实 DUMP 逐类型逐编码解码比对（含字段过期、流的消费组与 8.8+ 的类型 27）、两种格式往返（TTL、大键、二进制键、覆盖还原、截断与篡改的文件）、Redis 8 的备份还原到 6 / 7 / Valkey 8（按类型重建）、还原校验与清理 |
