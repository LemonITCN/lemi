# Lemi 原生客户端契约

本文是 Lemi 原生客户端（macOS / Windows / Linux 三端界面）与 Go 公共核心之间的契约。三端界面、公共核心、内核改动都照这里实现；改协议、绘制指令格式、界面清单之前先改这里。服务端接口仍以 `docs/spec.md` 为准，多数据库驱动以 `docs/drivers.md` 为准。

## 1. 定位与原则

- 类 Navicat 的原生桌面客户端：拥有网页版（lemi-console）的全部功能，界面是各系统原生实现，**不是**把网页包一层，也不嵌 WebView。
- 一个客户端同时是三样东西：
  1. **本机客户端**：自带一份完整内核（本机内核），直接连数据库，免登录，像 Navicat 一样打开即用。
  2. **本机服务器**：本机内核可以打开「对外服务」，让浏览器（网页版）或别的 Lemi 客户端连进来，等同 `lemi serve`。
  3. **远程界面**：连接任意 Lemi 服务器（例如 Linux 上的 Docker 部署），用账号密码 + 两步验证登录，用那台服务器的算力与网络管理它上面的数据库。本机的库与各服务器的库在同一棵树里混着管理。
- 三端界面各写一套原生：macOS Swift + AppKit，Windows C# WPF（.NET Framework 4.8，纯代码界面），Linux Rust + GTK4。
- **公共部分只写一份，放在 Go 公共核心**（与内核同一个可执行文件）：网络与鉴权、数据库与解析引擎、图表/Mermaid/ER 的排版计算、Markdown 解析、SQL 等查询语言的词法/补全/切分/格式化、表格复制粘贴与值转换、文案与图标。三端界面只做原生控件与原生绘制（CoreGraphics / WPF DrawingContext / Cairo·GSK），不重复实现逻辑。
- 全部原生绘制：图表（含 3D）、Mermaid 图、报告、ER 图都由核心算好「绘制指令」（§8.4），三端照指令画；不跳浏览器。
- 体积小：界面层目标 macOS ≤ 8 MB、Windows ≤ 4 MB（不含 .NET Framework，系统自带）、Linux ≤ 8 MB；核心与服务器内核是同一个程序（约 30 MB，压缩后约 12 MB）。
- 界面专业克制：图标一律用核心下发的 SVG 图标集（与网页版同一套），不用 emoji；不铺解释性小字，说明放「i」按钮的弹出气泡；中英双语；浅色/深色跟随系统；生产连接红色边框。

## 2. 进程模型与目录

### 2.1 两个进程

```
┌─────────────────────────────┐   stdin/stdout（NDJSON，§4）   ┌──────────────────────────────────────────┐
│ 原生界面进程                 │ ─────────────────────────────▶ │ 公共核心进程 lemi-core desktop --rpc stdio │
│ Lemi（Swift / WPF / GTK4）   │ ◀───────────────────────────── │  ├ 本机内核（完整 lemi 服务，进程内调用）    │
└─────────────────────────────┘                                  │  ├ 远程服务器代理（HTTPS + WebSocket）      │
                                                                  │  ├ 公共引擎（排版、解析、语言服务）          │
                                                                  │  └ 可选：对外服务监听（等同 lemi serve）    │
                                                                  └──────────────────────────────────────────┘
```

- 核心进程就是服务器版同一个程序（`lemi-service/cmd/lemi`），子命令 `desktop`。客户端安装包里它叫 `lemi-core`（Windows `lemi-core.exe`），避免与界面程序 `Lemi` 在不区分大小写的文件系统上重名。
- 界面启动时拉起核心：`lemi-core desktop --rpc stdio [--data <目录>] [--lang zh-CN|en]`，用管道通信。核心的标准输出**只**用于协议，日志写 `<数据目录>/logs/` 与标准错误。
- 界面退出（或管道断开）时核心正常关闭：停止对外服务、关闭连接池、回滚未提交事务、写快照。核心发现标准输入读到 EOF 也立即退出，不留孤儿进程。
- 核心崩溃：界面显示「核心已退出」并提供「重新启动」，重启后重新握手（§4.3）、重新登录远程服务器（设备令牌仍有效时自动）。
- 实现约定（`lemi-service/internal/desktop`、`cmd/lemi/desktop.go`）：
  - 核心把真正的标准输出留给协议，并把进程里的 `os.Stdout` 换成标准错误，任何代码误写标准输出都不会弄坏协议；Unix 上接住 SIGPIPE，界面先退出时写操作返回错误、核心照常走正常关闭流程。收到 SIGINT / SIGTERM 同样正常关闭。
  - 退出顺序：不再接受新请求（之后的请求回 `core_not_ready`）→ 取消进行中的请求并最多等 5 秒 → 断开远程服务器 → 停止对外服务（会话保留，下次启动按设置重新打开）→ 停止后台任务 → 写元数据库快照 → 关闭全部服务（回滚未提交事务、关闭连接池）。
  - 同一个数据目录已有核心在运行（`desktop.lock` 被占用）时，核心写一条事件 `{"ev":"core.fatal","p":{"code":"locked","message":"…"}}` 后以非零状态退出。界面一般不会遇到（界面自己是单实例），遇到时提示「另一个 Lemi 正在使用数据目录」。
  - 核心启动后立刻开始读请求；本机内核在后台启动，`core.hello` 等它启动完再返回。内核启动失败时 `core.hello` 回 `core_not_ready`（message 是原因），核心不退出，界面可以用 `core.strings`、`core.logs` 显示原因后 `core.shutdown`。

### 2.2 程序位置

| 平台 | 界面程序 | 核心 |
|---|---|---|
| macOS | `Lemi.app/Contents/MacOS/Lemi` | `Lemi.app/Contents/Helpers/lemi-core` |
| Windows | `<安装目录>\Lemi.exe` | `<安装目录>\lemi-core.exe` |
| Linux | `/opt/lemi/Lemi`（deb/rpm）或解压目录 | 同目录 `lemi-core` |

开发时可用环境变量 `LEMI_CORE` 指定核心路径。

### 2.3 数据目录

客户端用独立的数据目录，不和同机的 `lemi service` 冲突：

| 平台 | 默认 |
|---|---|
| macOS | `~/Library/Application Support/LemiDesktop` |
| Windows | `%LOCALAPPDATA%\LemiDesktop` |
| Linux | `$XDG_DATA_HOME/lemi-desktop`（默认 `~/.local/share/lemi-desktop`） |

```
<数据目录>/
  kernel/              本机内核的数据目录（结构同 spec §3.1：lemi.db、master.key、snapshots/ …）
  client.json          客户端设置（§9.6）与远程服务器清单（不含任何密钥）
  secrets.db           远程服务器的设备会话令牌、受信证书指纹（用 kernel/master.key 派生的密钥 AES-256-GCM 加密，0600）
  logs/                核心日志 core.log（10 MB 轮转，保留 3 份；本机内核的日志也写在这里，不另写 kernel/logs）；在线升级的 update.log
  update/              客户端在线升级（§11.4）：下载并校验过的安装包与 verified.json、替换程序写下的 last.json、运行中的替换程序 helper-*/
  desktop.lock         单实例锁（同一个数据目录只允许一个核心）
```

- `client.json`：`{"version": 1, "settings": {…§9.6…}, "servers": [{"id", "name", "url", "color", "username"（最近登录用的用户名，登录框预填）, "added_at"}]}`，0600，写临时文件再改名。文件坏了时改名为 `client.json.broken` 并使用默认设置。
- `secrets.db` 不是 SQLite，是一个整体加密的文件：8 字节魔数 `LEMISEC1` + 12 字节随机数 + AES-256-GCM 密文（明文是 `{"v":1,"sessions":{服务器 ID: lemi_session 令牌},"pins":{"https://主机:端口": 指纹}}`），密钥 = HKDF-SHA256(kernel/master.key, "lemi/desktop/secrets/v1")。主密钥换了或文件坏了解不开时从空开始（远程服务器要重新登录、自签名证书要重新确认），不影响本机内核。里面的值只在核心内部使用，任何方法都不返回它们，也不写日志。
- 本机内核的配置同服务器版：`kernel/lemi.toml` 与 `LEMI_*` 环境变量照常生效（例如 `LEMI_SQLITE_DIRS` 指定允许打开的 SQLite 目录），但不出初始化令牌、不走服务器版的在线升级（客户端自己升级，§11.4）；对外服务的监听与证书只看 §5.2 的设置，不看 `LEMI_LISTEN`、`LEMI_TLS_*`。

单实例：同一用户只允许一个界面实例；第二次启动时把参数（例如打开的 .sqlite 文件）交给已运行的实例并激活它的窗口（macOS 由系统保证；Windows 用命名互斥量 + 命名管道；Linux 用 GApplication 的 D-Bus 单实例）。

## 3. 服务器模型

- 「服务器」是对象树的最上一级。固定的第一个是 **本机**（id `local`），其余是用户添加的远程 Lemi 服务器（id 为核心生成的 ULID）。
- 每台服务器下面按 spec 的模型展开：工作空间 → 连接（可按文件夹分组）→ 库/模式 → 对象。本机内核默认只有一个工作空间「本机」，用户仍可新建多个空间（例如开了对外服务后给同事用）。
- 界面打开的每个标签都带 `server` 字段；同时可以开着本机和多台服务器的标签。所有 REST 调用都写成「对某台服务器发请求」（§4.5 `api`），本机与远程在界面代码里没有区别。
- 服务器状态：`connecting`、`connected`、`auth_required`（需要登录 / 会话过期）、`offline`（网络断开，自动重连中）、`error`（证书不受信、版本不兼容等，附原因）。本机永远是 `connected`（核心起不来时整个客户端不可用）。
  - `auth_required` 时 Server 与 `server.state` 带 `stage`：`""`（没有会话，弹登录框）、`totp`（输入两步验证码或恢复码）、`totp_setup`（必须先绑定两步验证）、`must_change_password`（必须先改口令）。登录流程进行中关掉了登录框的，界面按 `stage` 接着显示对应的一步。
  - `error` 时带 `error_code`（`tls_untrusted`、`version_unsupported`、`bad_request` 即「这个地址不是 Lemi 服务器」）与 `error_extra`（`tls_untrusted` 的证书信息，§4.4）；`offline` 的 `error_code` 为 `server_offline`，`error` 是可读原因。
  - 连接循环：取 `/api/v1/bootstrap` → 已登录（阶段 done 且不必改口令）就建 WebSocket 并保持 → 断开后 1、2、4 … 30 秒退避重连（`servers.reconnect` 立即重试）；需要登录、证书不受信、版本太旧时停下来等用户操作（登录、`servers.trust`、`servers.reconnect`），不空转。
  - 只有意外断线（网络断开、服务端关闭、心跳超时）才进入 `offline`。核心主动断开实时通道（重新登录、退出登录、会话失效、证书不受信、必须改口令 / 绑定两步验证、重连、移除、改地址、核心退出）时，状态由断开的一方决定，不会先冒出一个 `offline`。`auth_required` 与 `error` 状态下没有实时通道。
  - 外部的决定优先于连接循环：登录流程（登录、两步验证、绑定、改口令、退出）的每一步进行中，连接循环不改状态、不动会话；它在这期间或被干预前取到的结果一律作废，重新看过再说。
- 版本兼容：远程服务器的版本取自 `/api/v1/bootstrap`。核心声明自己能对接的最低服务器版本（`MinServerVersion`）；更低时状态为 `error`，提示升级服务器。服务器比客户端新时照常连接，界面遇到不认识的字段忽略即可。当前 `MinServerVersion` 为 `0.1.0`（比较 x.y.z，忽略 `-dev` 一类后缀；解析不了的版本号按可以连接处理）。旧服务器不认识登录请求里的 `client` 字段时照常登录，只是得到普通的浏览器会话（12 小时空闲失效）。

## 4. RPC 协议

### 4.1 帧

- 标准输入/输出上，一行一条 UTF-8 JSON（紧凑编码，不含原始换行），即 NDJSON。单条消息上限 512 MB（结果集按页传，单条一般几十 KB 到几 MB）。
- 三种消息：

```jsonc
// 界面 → 核心：请求
{"id": 17, "m": "api", "p": {...}}
// 核心 → 界面：响应（成功 r / 失败 e，二选一）
{"id": 17, "r": {...}}
{"id": 17, "e": {"code": "not_found", "message": "连接不存在", "status": 404, "extra": {...}}}
// 核心 → 界面：事件（没有 id）
{"ev": "server.event", "p": {...}}
```

- `id` 由界面分配（正整数、单调递增），核心按完成先后回复，可乱序。
- 取消：`{"id": 18, "m": "cancel", "p": {"target": 17}}`。被取消的请求回 `e.code = "canceled"`。
- 错误码沿用服务端（spec §18），核心自己的错误码：`core_not_ready`、`server_unknown`、`server_offline`、`auth_required`、`tls_untrusted`、`version_unsupported`、`bad_request`、`canceled`、`io_error`，以及实现中补充的 `timeout`（超过 `timeout_ms`）、`not_implemented`（方法存在但这个构建没有接上，例如渲染引擎）、`internal`（核心内部错误，message 是原因），在线升级的 `update_failed`、`update_unavailable`、`update_bad_signature`（§11.4）。
- 帧的细节：
  - 每条消息以 `\n` 结尾；核心写出的 JSON 不转义 `<>&`，字符串里的换行一律是 `\n` 转义，内嵌的原始 JSON（接口响应体、服务器推送）也会被压缩成一行。界面发来的超过 512 MB 的一行整行丢弃。
  - 成功响应一定带 `r`（没有内容时是 `{}`）；`e` 的 `status` 是 HTTP 状态（核心自己的错误没有），`extra` 原样来自服务端错误体或核心附加的信息。
  - 说明文字的语言：核心自己产生的说明按当前生效的界面语言给出中文或英文（设置里的 `lang`；没设时用 `core.hello` 的 `lang`；再没有时用启动参数 `--lang`）。包括 `e.message`、`extra` 里的说明（例如 `tls_untrusted` 的 `extra.reason`），以及：
    - `update.check` 的 `reason` / `error`；
    - `servers.list` 与 `server.state` 里服务器的 `error`；
    - `service.get` / `service.state` 的 `error`；
    - deb / rpm 时 `update.apply` 的 `message`；
    - `core.hello` 的 `update_error.message`；
    - `core.fatal` 的 `message`。

    改了语言以后，后面的回复与快照都用新语言（已经保存的说明也按新语言重新给出）。服务端（本机内核、远程 Lemi）返回的错误原样转发，不翻译；核心转述服务端说明时，只有核心自己加的部分跟随界面语言，例如反向代理的错误页按「状态说明：原文」给出。界面按 `code` 判断，不解析 `message`。
  - 不是合法 JSON 的行、没有合法 `id`（必须是正整数，字符串不行）的请求直接忽略（记日志，不回复）；`p` 缺省按 `{}` 处理；未知方法回 `bad_request`；同一个 `id` 还在处理中时又来一个，后来的回 `bad_request`。
  - `cancel` 回 `{"canceled": true|false}`（目标不存在或已结束为 false）；被取消的请求回 `e.code = "canceled"`。
  - `core.shutdown` 先回 `{}`，随后核心退出（界面等标准输出结束即可）。
  - 注入的方法（渲染引擎）返回 `*desktop.Error` 或 `*apperr.Error` 时按其 code / message 回给界面；处理函数崩溃回 `internal`，核心不受影响。

### 4.2 线程约定

- 核心对每个请求起 goroutine 处理，响应与事件写出时加锁，保证一行完整。
- 界面在后台线程读核心输出，解析后切回主线程派发；请求接口一律异步（Swift async/await、C# Task、Rust 回调 + glib MainContext）。

### 4.3 握手与基础方法

| 方法 | 参数 | 返回 |
|---|---|---|
| `core.hello` | `{ui: "macos"\|"windows"\|"linux", ui_version, os_version, lang, theme: "light"\|"dark", metrics, install_kind?}` | `{version, protocol: 1, data_dir, servers, settings, strings_hash, lang（生效的界面语言）, ui, min_server_version, install_kind, timezone, timezone_guessed, updated?, update_error?}`；等本机内核启动完才返回 |
| `core.strings` | `{lang}` | `{lang, strings: {键: 文本}, hash}`（§8.1；hash 与 hello 的 strings_hash 相同时可以用缓存） |
| `core.icons` | `{}` | `{icons: {名: Icon}}`（§8.2） |
| `core.palette` | `{theme}` | 颜色表（§8.3） |
| `core.settings.get` / `core.settings.set` | `{}` / 部分字段 | 客户端设置（§9.6） |
| `core.set_theme` | `{theme, metrics?}` | `{}`（系统切换深浅色、字体大小变了时调用；之后的绘制指令按新主题出） |
| `core.shutdown` | `{}` | `{}`，随后核心退出 |
| `core.logs` | `{tail?, follow?}` | `{lines: [{at, level: debug\|info\|warn\|error, text}], data_dir, at}`：最近 `tail` 行（默认 200，内存里保留 2000 行）；`follow: true` 之后每行日志发一个 `core.log` 事件（内容同 lines 的一项），`follow: false` 停止（「关于 → 诊断」打开与关闭时调用） |
| `qr.encode` | `{text}` | `QR`（`{size, bits}`，格式同 `servers.totp_setup` 的 `qr`，见 §4.4）：把任意文本做成二维码（扫码授权等界面用，例如百度网盘）。`text` 为空或超过 2331 字节（纠错等级 M 的上限）回 `bad_request` |

- 生效的界面语言：客户端设置的 `lang`（zh-CN / en）> hello 里的 `lang`（中文系统 zh-CN，其余 en）> 启动参数 `--lang` > zh-CN。`theme` 只认 `dark`，其他按 `light`。
- `install_kind` 是界面知道的安装方式，在线升级据此选安装包与安装办法（§11.4）：`app_bundle`（macOS 的 Lemi.app）、`installer`（Windows 安装程序装的）、`portable`（Windows 免安装 zip）、`deb`、`rpm`、`tarball`（Linux 解压版）；开发运行时不传（不能在线升级）。其他值回 `bad_request`。
- `timezone`：本机的 IANA 时区名（例如 `Asia/Shanghai`），三端把它当作定时备份、健康检查等时区设置的默认值；`timezone_guessed` 为 true 表示取不到、给的是 `"UTC"`。每次 hello 现取。
  - macOS / Linux：`TZ` 环境变量（设了但为空即 UTC；POSIX 规则写法如 `CST-8` 不算）→ `/etc/localtime` 直接链接到的时区文件（取 `zoneinfo/` 之后的部分，去掉 `posix/`、`right/`）→ `/etc/timezone`（Debian 系）。只看 `/etc/localtime` 直接指向的名字：有的系统用链接表示「并到别处的时区」，追到底会报成别的城市。
  - Windows：注册表 `HKLM\SYSTEM\CurrentControlSet\Control\TimeZoneInformation` 的 `TimeZoneKeyName`，按 CLDR windowsZones 的默认映射（territory 001）换成 IANA 名；映射表在核心里（`internal/desktop/tz_windows_zones.go`，由 CLDR 数据生成），CLDR 仍用旧写法的改成 IANA 现行的名字（`Asia/Calcutta` → `Asia/Kolkata`、`Europe/Kiev` → `Europe/Kyiv` 等七个），被并到别处的时区保持原名（`Atlantic/Reykjavik`）。
  - UTC 的各种别名（`Etc/UTC` 等）一律给 `"UTC"`。核心内嵌了 IANA 时区库（`time/tzdata`），Windows 上本机内核同样认这些时区名。
- `updated: {from, to, at}` / `update_error: {version, message, at}`：上次「安装并重启」的结果（替换程序写下，核心启动时读走，这次运行内每次 hello 都带）。界面据此提示「已更新到 x」或「上次更新没有完成：原因」，没有就不提示。
- `core.hello` 可以重复调用（界面重新加载时），每次都会把 `theme`、`metrics` 交给渲染引擎。远程服务器的连接在本机内核启动后就开始，`server.state` 事件可能早于 hello 的响应到达，界面任何时候都要能处理事件。
- `os_version` 只用于远程请求的 User-Agent（`Lemi-Desktop/<版本> (<os_version>)`，只保留可见 ASCII，最长 64 字符）。

`metrics` 是界面字体的度量，核心排版（图表、Mermaid、ER、Markdown 表格宽度估算）用它测量文字：

```json
{"font": "系统界面字体名", "size": 12, "line_height": 16, "ascent": 12, "descent": 4,
 "ascii": [ 32~126 每个字符在 size 下的宽度，共 95 个数 ],
 "cjk": 12, "default": 7.2,
 "mono": {"font": "等宽字体名", "char": 7.2}}
```

### 4.4 服务器管理

| 方法 | 参数 | 返回 / 说明 |
|---|---|---|
| `servers.list` | `{}` | `{servers: [Server]}` |
| `servers.add` | `{name, url}` | 探测 `<url>/api/v1/bootstrap`；成功返回 `{server}`。证书不受信时 `e.code=tls_untrusted`，`extra: {fingerprint: "SHA256:…", subject, issuer, not_after}` |
| `servers.trust` | `{id?, url, fingerprint}` | 固定这张证书（自签名证书的服务器用）；之后证书变化即拒绝并报 `tls_untrusted` |
| `servers.update` | `{id, name?, url?, color?}` | 改地址会清除登录状态与受信指纹 |
| `servers.remove` | `{id}` | 先注销远程会话 |
| `servers.reorder` | `{ids}` | |
| `servers.login` | `{id, username, password}` | `{stage: "done"\|"totp"\|"totp_setup"\|"must_change_password"}`。失败按服务端错误返回 |
| `servers.totp` | `{id, code}` | `{stage}`（两步验证码或恢复码） |
| `servers.totp_setup` | `{id}` | `{secret, uri, qr: QR}`：首次登录必须绑定两步验证时用（管理员与空间 owner/admin） |
| `servers.totp_confirm` | `{id, code}` | `{recovery_codes: [...], stage}` |
| `servers.change_password` | `{id, old, new}` | `{stage}`（必须改密码时） |
| `servers.logout` | `{id}` | 吊销远程会话并清除本地令牌 |
| `servers.reconnect` | `{id}` | 立即重连（关闭空闲连接；不在 connected 状态时同时断开实时通道） |
| `servers.presence` | `{id, visible, workspace}` | 同网页版的 presence：窗口是否在前台、当前工作空间（智能体的工作区工具优先发给前台的连接）。可选 |

`Server`：

```json
{"id": "local", "kind": "local", "name": "本机", "url": "", "color": "",
 "seq": 2, "state": "connected", "error": "", "version": "0.2.0",
 "user": {"id": "...", "username": "local", "display_name": "本机", "is_admin": true},
 "bootstrap": { /* 该服务器 /api/v1/bootstrap 的完整内容 */ },
 "service": {"enabled": false, "listen": "", "urls": []}}
```

`QR`：`{"size": 33, "bits": "<base64，按行从左到右、从上到下每格一位，1 为黑>"}`，三端照位图画，不需要二维码库。精确布局：第 i 格（i = y × size + x）在第 ⌊i/8⌋ 个字节的第 7 − i mod 8 位（高位在前），行与行之间不补齐；`size` 不含四周的空白区，画的时候四周各留 4 格白边。纠错等级 M。

服务器管理的实现细节：

- `Server` 的字段：`id`、`kind`（`local` / `remote`）、`name`、`url`（远程为规范化后的 `https://主机[:端口]`，默认端口省略）、`color`、`seq`（状态序号，见下）、`state`、`stage`、`error`、`error_code?`、`error_extra?`、`version`、`user`（`{id, username, display_name, is_admin}` 或 null）、`bootstrap`（该服务器 bootstrap 的完整内容，去掉了 `csrf` 与 `recovery_codes`；远程是最近一次取到的，本机每次现取）、远程另有 `username`（最近登录用的用户名）与 `insecure`（明文 http 且不是本机 / 内网地址，界面显示警告），本机另有 `service`（§5.2 的状态）。本机的 `name` 按界面语言是「本机」/「This computer」（文案键 `server.local`）。
- 地址只接受 `http(s)://主机[:端口]`，不带路径、查询、用户信息（Lemi 不支持装在子路径下）；不写协议时按 https。`servers.add` 先探测 `/api/v1/bootstrap`，失败时不保存：连不上 `server_offline`，证书不受信 `tls_untrusted`，不是 Lemi 服务器 `bad_request`，版本太旧 `version_unsupported`，服务器返回跳转（例如 http 跳到 https）时回 `http_3xx` 且 `extra.location` 是跳转地址（核心不跟随跳转）。名称为空时用主机名；同一个地址可以添加多次（不同账号各用各的 Cookie 罐）。
- 证书：没有固定指纹时按系统信任链与主机名校验（公网 CA 签发的证书正常轮换不受影响，不固定）；系统不信任时回 `tls_untrusted`，`extra` 为 `{fingerprint, subject, issuer, not_after（Unix 毫秒）, reason, changed: false}`。指纹是证书 DER 的 SHA-256，写成 `SHA256:<base64 无填充>`（与 SSH 主机指纹同一写法）。`servers.trust {id?, url, fingerprint}` 先确认服务器此刻出示的证书就是这个指纹（不一致回 `tls_untrusted`，`extra` 是实际出示的证书），再按地址（`scheme://主机:端口`）固定，同一地址的服务器共用。固定后只认这一张证书（不再看系统信任链与主机名），证书一变就拒绝：请求回 `tls_untrusted`（`extra.changed = true`，`extra.pinned` 是之前确认的指纹），服务器状态进入 `error`；用户核对后用 `servers.trust` 确认新指纹，连接自动恢复（会话还在时不用重新登录）。不带 `id` 的 `servers.trust` 用于添加前确认，之后再调 `servers.add`。
- `servers.update` 改地址时：尽力注销旧地址上的会话，清除本地会话令牌，没有别的服务器使用旧地址时删除它的受信指纹，然后按新地址重新连接（不探测，结果看状态）。`color` 只接受 `#rgb` / `#rrggbb` 或空。
- `servers.reorder {ids}`：远程服务器的新顺序，必须恰好包含全部远程服务器（`local` 永远在第一个，写不写都行）。
- `servers.remove`、`servers.logout` 都会尽力注销远程会话（最多等 5 秒，失败不报错）并清除本地令牌。`servers.remove` 与改地址的 `servers.update` 先停掉旧连接：之后它不再改状态、不再发事件；改地址后新连接的初始状态（`connecting`）发一次 `server.state`。
- **事件与快照按 `seq` 取新**：`seq` 是服务器状态的序号，`state`、`stage`、`error`、`error_code`、`error_extra` 每变一次就变大（核心这次运行内单调递增；不保证连续，不同服务器之间不比较）。同一个 `seq` 永远对应同一个状态。`server.state` 事件（§4.6）与 `Server` 快照（`core.hello`、`servers.list`、`servers.add`、`servers.update`、`servers.trust` 的返回）都带 `seq`，两者到达界面的先后不确定（事件可能早于快照的响应，快照也可能晚于更新的事件），界面一律按 `seq` 合并：
  - 记下每台服务器最近套用的 `seq`；收到的事件或快照 `seq` 小于它就丢掉其中的状态字段，等于或大于就套用。快照里与状态无关的字段（`name`、`version`、`bootstrap` 等）照常更新。
  - 核心进程重启（重新 `core.hello`）后 `seq` 从头开始，界面先清空记下的 `seq`，再套用 hello 的清单。
  - 本机不发 `server.state`：内核启动完成前 `seq` 为 1（`connecting`），之后为 2（`connected` 或 `error`）。

### 4.5 调用服务端接口

| 方法 | 参数 | 返回 |
|---|---|---|
| `api` | `{server, method, path, query?, body?, headers?, timeout_ms?}` | `{status, body, headers?}` |

- `path` 是 `/api/v1/...` 的完整路径（也可以是 `/api/public/...`）。`body` 是 JSON 值，核心编码后发送。响应体是 JSON 时 `body` 为解析后的值，否则为 `{"$text": "..."}`。
- HTTP 状态 ≥ 400 时以 `e` 返回：`code` / `message` 取服务端错误体，`status` 为 HTTP 状态，`extra` 为错误体里的附加字段（例如 `restore_confirm_required` 的预检结果）。
- 本机：核心直接调用内核的 HTTP 处理器，身份是本机所有者（§5.1），不经网络、不走 Cookie 与 CSRF。
- 远程：核心带会话 Cookie、`X-Lemi-CSRF`、`Origin: <服务器地址>`、`User-Agent: Lemi-Desktop/<版本> (<系统>)` 请求；收到 401 时把服务器状态改为 `auth_required` 并发事件。
- 界面里每一个功能都直接照网页版（lemi-console）对同一个接口的用法调用 `api`：页面怎么调接口、字段含义，以 lemi-console 源码与 spec 为准。
- 实现细节：
  - `method` 缺省 GET，只接受 GET / POST / PUT / PATCH / DELETE / HEAD；与网页版一致，POST / PUT / PATCH 没有 `body` 时发 `{}`。
  - `path` 必须以 `/api/` 开头，不能有 `.`、`..` 段或 `//`；`query` 的值可以是字符串、数字、布尔或它们的数组（数组展开为同名的多个参数），与 path 里自带的查询参数合并。
  - `headers` 不能设置 Host、Cookie、Origin、Referer、Authorization、Content-Type、Content-Length、X-Lemi-CSRF、X-Lemi-Conn、X-Lemi-Upload、X-Forwarded-* 等由核心决定的头（回 `bad_request`）；可以用来传 `X-Lemi-Report-Password`、`Accept` 之类。
  - 核心自动带 `X-Lemi-Conn`（这台服务器实时通道的连接 ID），智能体的工作区工具（§4.6）因此发到这个客户端。
  - 返回 `{status, body, headers}`：`body` 是 JSON 时为解析后的值（数字精度原样保留），空响应为 `null`，文本为 `{"$text": "…"}`，非 UTF-8 的二进制为 `{"$base64": "…"}`（大文件请用 `file.api_to_file`）。`headers` 只有 `content-type`、`content-disposition`、`content-length`、`etag`、`last-modified`、`retry-after` 中存在的几个（小写键）。响应体上限 256 MB。
  - 状态 ≥ 400：`e = {code, message, status, extra}`，服务端错误体不是标准格式时 `code` 为 `http_<状态>`。远程服务器回 401 且错误码是 `unauthorized` / `session_invalid` / `mfa_required` 时，核心丢掉本地会话、服务器状态改为 `auth_required`、断开实时通道，并回 `code = "auth_required"`（`extra.server_code` 是原错误码）；其他 401（例如 `/me/reauth` 口令错误 `bad_credentials`、公开报告 `password_required`）原样返回，不影响登录状态。403 `must_change_password` / `totp_setup_required` 时服务器状态改为 `auth_required` 并带对应的 `stage`，同时断开实时通道（完成改口令 / 绑定后自动重建）。这两种处理只认当前会话：请求发出时带的会话令牌已经不是现在的（期间重新登录过）、或者登录流程正在进行时，错误照样返回，但不动新会话、不改状态。
  - 网络错误回 `server_offline`；`timeout_ms` 到了回 `timeout`；证书问题回 `tls_untrusted`（§4.4）。服务器返回 3xx 时回 `http_3xx`（`extra.location`），核心不跟随跳转（避免把 CSRF 头带到别的主机）。
  - 本机的进程内请求：Host 为对外服务的地址（开着时是 `localhost:<端口>`，ACME 模式为第一个域名），对外服务用 HTTPS 时请求按 HTTPS 处理，接口里按请求推断出来的链接（MCP 配置片段等）因此可用；没开对外服务时 Host 为 `localhost`。

### 4.6 实时事件

| 事件 | 内容 |
|---|---|
| `server.state` | `{server, seq, state, stage, error, error_code?, error_extra?, user?}`（见下） |
| `server.event` | `{server, t, d}`：服务器 WebSocket 上的每条消息原样转发（`health`、`backup_progress`、`run_event`、`client_call`、`notice` 等，spec §18）；核心自己处理的 `hello`（连接 ID）与 `pong` 不转发 |
| `file.progress` | `{op, done, total, finished?}`（§7） |
| `service.state` | 与 `service.get` 的返回相同（§5.2） |
| `core.log` | `{at, level, text}`（只在界面打开诊断面板时发，见 `core.logs`） |
| `core.fatal` | `{code, message}`：核心无法继续运行、即将退出（目前只有 `locked`，§2.1） |

`server.state`：`stage`、`error_code`、`error_extra` 的含义见 §3，`user` 只在 `connected` 时带（字段同 Server.user）。只在状态有变化时发。`seq` 同 Server.seq（§4.4）：核心把每台服务器的「改状态」与「发事件」串行在一起，同一台服务器的事件按 `seq` 严格递增的顺序发出，最后一个事件就是核心当前的状态；与快照之间按 `seq` 取新（§4.4「事件与快照按 seq 取新」）。主动断开实时通道（退出登录、重新登录等，§3）不会发 `offline`。

- 核心对每台已登录的服务器保持一条 WebSocket（本机是进程内订阅），断开后 1、2、4…最长 30 秒退避重连，重连成功发 `server.state`。
- 浏览器端工具：服务器发来的 `client_call`（spec §16.5、§24.6）经 `server.event` 交给界面执行，界面执行完调用 `client_result {server, id, result? , error?}` 回传。界面实现与网页版相同的四个 `workspace_*` 工具（打开表格、在控制台执行、改视图、读视图），语义与字段完全照 spec §16.5.1。
- 智能体运行事件断线续传：核心发现 WebSocket 重连后，对界面登记关注的运行（`agent.watch {server, run_id, after}`）用 `GET /agent/runs/{id}/events?after=` 补发漏掉的事件，再回到实时推送；界面只看到连续的 `run_event`。
- 实现细节：
  - `agent.watch {server, run_id, after, conversation_id?}` → `{}`：登记后**立即**从 `after` 补发一次（打开一个正在运行的会话时，用 `GET /agent/conversations/{id}` 的 `active_run.resume_from` 作为 `after`），之后每次实时通道重连再补发。本机也可以用（进程内 SSE）。
  - 关注中的运行，`run_event` 按 `seq` 严格连续地转发：重复的丢掉，跳号的先缓存，等补发补齐后按序发出；补发结束仍补不齐时（例如服务端已经不保留那段事件）把缓存按序发出并记日志，不会卡住。补发出来的事件与实时推送同形（核心补上 `run_id`、`conversation_id`）。
  - 收到 `run_done` 后自动取消关注；`agent.unwatch {server, run_id}` → `{}` 手动取消；运行已经不在服务端内存里（早就结束了）时自动取消。没关注的运行的 `run_event` 原样转发。
  - `client_result {server, id, result?, error?}` → `{}`：`result` 是任意 JSON，`error` 是字符串（工具不存在或执行出错）。远程服务器实时通道没连上时回 `server_offline`（服务端 2 分钟收不到结果会让工具失败）。

### 4.7 方法总表

除 §4.3–§4.6 外：§5（本机内核与对外服务）、§7（文件）、§8（公共引擎）、§11.4（在线升级 `update.*`）。所有方法名用小写与点号；参数与返回字段用 snake_case。

| 归属 | 方法 |
|---|---|
| 公共核心（internal/desktop） | `cancel`、`core.hello`、`core.strings`、`core.settings.get`、`core.settings.set`、`core.set_theme`、`core.shutdown`、`core.logs`、`servers.*`（list / add / trust / update / remove / reorder / login / totp / totp_setup / totp_confirm / change_password / logout / reconnect / presence）、`api`、`client_result`、`agent.watch`、`agent.unwatch`、`service.get` / `set` / `create_admin`、`file.*`、`lang.complete`、`lang.invalidate`、`selftest.seed` |
| 渲染引擎（internal/render，经 `desktop.Options.Methods` 接入） | `core.icons`、`core.palette`、`render.*`、`md.parse`、`lang.tokens` / `split` / `statement_at` / `format` / `signature`、`grid.*`；没有接上时回 `not_implemented` |

接线（`cmd/lemi/desktop.go`）：`desktop.Options` 的 `Methods map[string]desktop.Handler`（`Handler = func(ctx, params json.RawMessage) (any, error)`）、`Complete func(language, text string, pos int, schema map[string]any) (any, error)`（`lang.complete` 取到结构快照后调用）、`SetEnv func(theme string, metrics json.RawMessage)`（`core.hello` 与 `core.set_theme` 时调用，`metrics` 为空表示不变）。与内置方法重名时以内置为准。

Go 的参考客户端：`lemi-service/internal/desktop/rpctest`（发请求、等响应、取消、收事件；`rpctest.StartCore` 在进程内起一个核心），三端可以对照它的消息格式；`internal/desktop/*_e2e_test.go` 是完整的调用示例（登录全流程、文件、对外服务、证书固定）。

## 5. 本机内核与对外服务

### 5.1 本机所有者（免登录）

- 本机内核首次启动时自动创建实例管理员 **本机所有者**（用户名 `local`，显示名「本机」/「This computer」），标记 `local_owner`：随机密码、不能经网络登录（登录接口对它一律回「用户名或密码错误」）、不要求两步验证、不出现在可删除用户里。同时创建工作空间「本机」，所有者为它。
- 界面经进程内通道调用时，内核把请求身份设为本机所有者（会话阶段 = 已完成，免 CSRF）。审计照常记录，来源 IP 记为 `local`。
- 本机内核不打印初始化令牌、不出初始化页。
- 实现细节：
  - 用户表加 `local_owner` 列（迁移 `002_desktop.sql`，同一个库最多一个）。用户名一般是 `local`（数据目录里已有同名普通账号时用 `local-2` …），显示名与工作空间名按启动参数 `--lang` 取「本机」/「This computer」。口令是 48 位随机串、不保存在任何地方。
  - 「不能经网络登录」做在认证层：登录接口对它的回应与「用户不存在」完全一致（同样的限速与锁定）；不能给它建会话；万一库里有它的会话（人为改数据）也不认。管理接口不能删除、停用、改角色、重置口令或两步验证（回 400）；用户列表里带 `local_owner: true`，界面据此标注。
  - 进程内入口是 `web.Server.LocalHandler(本机所有者 ID)`：身份放在只有 web 包能设置的 context 键里，经网络到达的请求不可能带上它；对外监听与进程内共用同一套路由与中间件。进程内请求视为刚做过二次验证（re-auth），敏感操作不再要求输口令（本机所有者没有口令可输）；不能升级 WebSocket（实时消息走下面的虚拟连接）。
  - 实时消息：`realtime.Hub.Attach` 给本机所有者登记一个进程内的「虚拟浏览器连接」，与 WebSocket 连接一样接收推送、参与 `client_call` 分发；推送经 `server.event {server: "local"}` 转给界面。
  - 本机所有者可以像其他用户一样建 MCP 个人访问令牌（打开对外服务后，同机的 Claude Code 等可以用它经 `/mcp` 访问，档位按授权限制）。

### 5.2 对外服务

| 方法 | 参数 | 返回 |
|---|---|---|
| `service.get` | `{}` | `{enabled, running, listen, public_url, tls_mode, tls_cert, tls_key, acme_domains, acme_email, urls, admin_exists, restart_required, address?, scheme?, error?, warning?}` |
| `service.set` | `{enabled, listen?, public_url?, tls_mode?, tls_cert?, tls_key?, acme_domains?, acme_email?}` | 同上；打开时立即在 `listen`（默认 `0.0.0.0:7700`）上启动完整的 Web 服务（网页版界面 + API + MCP），关闭时停止监听（已建立的会话失效） |
| `service.create_admin` | `{username, password, email?}` | 打开对外服务前，若除本机所有者外还没有任何可经网络登录的实例管理员，界面先要求建一个（首次网页登录时按 spec §5.1 强制绑定两步验证） |

- 对外服务与 `lemi serve` 完全一致：同一套安全策略（spec §5）、同一个数据目录（`kernel/`）。本机界面与外部访问看到的是同一份数据。
- 设置持久化在本机内核的系统设置里；客户端下次启动时按设置自动打开。
- 打开对外服务时，关闭窗口的行为按 §9.5 处理。
- 实现细节：
  - 设置存在本机内核的系统设置里（键 `desktop.service`）。`enabled` 是用户的选择，`running` 是实际是否在监听；`address` 是实际监听地址（端口写 0 时为系统分配的端口），`scheme` 为 http / https；`urls` 是访问地址（设置了对外地址时排第一；监听 `0.0.0.0` 时列出本机各网卡的 IPv4 地址与 `localhost`；ACME 模式为各域名）。
  - `tls_mode`：`off`（默认）/ `manual`（`tls_cert`、`tls_key` 是证书与私钥文件的绝对路径）/ `acme`（`acme_domains` 至少一个，`acme_email` 可选；HTTP-01 验证与跳转固定用 80 端口）。证书文件在打开时加载，加载失败即打开失败。
  - `service.set` 只改传了的字段。打开失败（端口被占用、证书加载失败等）时恢复原来的监听，设置不变，回 `bad_request`（message 是原因）。成功后保存设置并发 `service.state`。修改监听地址、证书时会重启监听（已登录的会话保留）。
  - 关闭（`enabled: false`）时停止监听，断开网络上的全部 WebSocket，并删除全部网络会话（本机所有者没有网络会话，不受影响），审计 `service.stop`。核心退出时只停止监听、不删会话（与服务器重启一样）。
  - 对外地址（`public_url`）在装配本机内核时生效（OAuth 元数据、通知与分享链接），修改后 `restart_required` 为 true，下次启动核心才完全生效。
  - `warning`：`insecure_http`（以 HTTP 监听非本机地址，界面提示改用 HTTPS），`acme_redirect_failed: …`（80 端口不可用，自动证书可能申请失败）。`error`：监听意外停止或启动时自动打开失败的原因。
  - `service.create_admin {username, password, email?}` → `{user: {id, username, email, role}, state}`：口令按服务端策略校验（同 spec §5.1），首次网页登录必须绑定两步验证。已经有可以经网络登录的实例管理员时回 `conflict`（409），改到「设置 → 用户」里管理（本机所有者是实例管理员，可以直接用用户管理接口）。是否先建管理员由界面决定，核心不强制（没有管理员时打开对外服务只是没人能经网络登录）。

### 5.3 本机 SQLite 文件（仅本机连接）

用户拍板（2026-12-02）：客户端像 Navicat 一样可以直接打开电脑上任意位置的 .sqlite/.db 文件，就地读写、不复制；这类连接只给本机界面用。

- 连接参数 `file_mode: "local_path"` + `path`（绝对路径），只能由本机所有者经进程内通道创建或修改；网络请求（含对外服务里的实例管理员）提交这种参数一律拒绝。
- 这类连接标记 `local_only`：对外服务的网络会话、MCP、OAuth/访问令牌、定时智能体任务里都看不见、用不了（列表不返回、按 ID 访问回 404，与不存在的连接同样的错误）；本机界面里的智能体可以用（按连接的 AI 档位）。备份计划、健康检查照常可用（由本机内核执行）。
- 打开前检查：真实路径（解析符号链接后）必须是普通文件、文件头为 `SQLite format 3\0`（新建空库例外），不能是设备文件、目录、内核数据目录里的文件；`ATTACH`、`VACUUM INTO`、`load_extension` 照旧禁止。
- 界面：「打开 SQLite 文件」菜单、把文件拖进窗口或程序坞/任务栏图标、系统「打开方式」关联 .sqlite/.sqlite3/.db 都直接建（或复用同路径的）本机连接并打开对象树。
- 服务器版（`lemi serve`）与远程服务器不受影响，仍按 spec §7.4 的白名单目录与上传规则。
- 三端通用文案（`desktop.<lang>.json`）：菜单与对话框 `client.open_sqlite`、`client.open_sqlite_title`、`client.new_sqlite`、`client.new_sqlite_title`、`client.sqlite_filter`、`client.all_files`；连接表单里的文件来源 `client.local_file`、`client.local_file_desc`、`client.local_file_path`；拖入打开 `client.drop_to_open`、`client.drop_release`、`client.drop_unsupported`；结果提示 `client.sqlite_opened`（`{name}`）、`client.sqlite_reused`；对象树与连接设置里的标记「仅本机」`conn.local_only` 及其说明气泡 `conn.local_only_help`。
- 错误码（界面按 `errors.<code>` 取文案，文案在 `desktop.<lang>.json`）：`local_only_forbidden`（403：网络请求提交 `local_path` 参数，或服务器版遇到这种连接）、`not_sqlite_file`（400：文件头不是 SQLite）、`sqlite_path_invalid`（400：不是绝对路径、不是普通文件（目录、设备等）、无法读取）、`sqlite_path_forbidden`（400：在客户端数据目录（含 `kernel/`）里，包括经符号链接指过去的）、`sqlite_file_missing`（400：文件不存在或已被移动）。建连接、测试连接、打开连接（连接池重开、健康检查、备份）时都可能出现。
- 界面怎么调（全部走 `api`，`server` 为 `local`）：
  - 建连接：`POST /api/v1/workspaces/{ws}/connections`，请求体与普通连接相同，只是 `params` 换成 `{file_mode: "local_path", path: "<绝对路径>", readonly?: true}`：`{name, driver: "sqlite", params: {…}, folder?, color?, env?, ai_level?, read_only?, notes?}`。返回连接视图。同一个空间里已有打开同一个文件（真实路径相同，或经符号链接、硬链接是同一个文件）的连接时不新建，直接返回那个连接，视图带 `reused: true`（名称等设置不变）。「打开 SQLite 文件」菜单、拖入、系统「打开方式」都调这个接口，拿到的连接 ID 直接打开对象树。
  - 新建空库：先 `file.write_text {path, text: ""}` 写一个空文件，再按上面建连接（0 字节的文件当作新库）。
  - 测试：`POST /api/v1/workspaces/{ws}/connections/test` 接受同样的 `params`。
  - 修改：`PUT /api/v1/connections/{id}` 照常传完整的输入，`params` 仍写 `{file_mode: "local_path", path, readonly?}`；改成 `{file: "upload:…"}` 等普通参数就变回普通连接（`local_only` 随之取消）。
  - 视图：所有连接视图都带 `local_only`（true 时显示「仅本机」标记 `conn.local_only`，说明气泡 `conn.local_only_help`）；本机文件连接的 `params` 是 `{file_mode: "local_path", path: <解析符号链接后的真实路径>, readonly?}`，界面显示文件路径即可。
- 内核实现：
  - 连接表加 `local_only` 列（迁移 `120_conn_local_only.sql`），建连接或修改时按参数是不是 `local_path` 设置。只有请求来自进程内通道（`web.IsLocalContext`）才接受 `local_path` 参数，其他一律 403。
  - 可见性：`conns.Access` 对本机所有者以外的任何用户返回 none（按 ID 访问回 404 `not_found`，列表里不出现，连接列表返回的文件夹名也只取看得见的连接）；工具层对 MCP 与定时任务的调用另外过滤（即使授权里硬写了它也看不见）；MCP 可授权的连接（`/me/mcp/choices`、OAuth 确认页）与定时任务的连接设置里都没有它。
  - 审计：涉及本机文件连接的记录带 `local_only` 标记（审计表一列，迁移 `121_audit_local_only.sql`；记录时按连接 ID 判断，连接先删后记的由调用方直接标上，所以连接删除以后的历史记录也能判断）。网络会话（包括对外服务里的实例管理员）的审计检索（`/admin/audit`、`/workspaces/{ws}/audit`）与 CSV 导出（`/admin/audit/export.csv`、`/workspaces/{ws}/audit/export.csv`）一律不返回这些记录；经进程内通道的本机所有者照常看全部。
  - 驱动：`internal/driver/sqlite/local.go` 的 `ResolveLocalPath` 做路径检查；只有本机内核（`SQLiteEnv.LocalPaths`）放行，服务器版遇到这种连接一律拒绝。保存的 `path` 是真实路径，每次打开都重新检查。

## 6. 远程服务器登录

- 登录走服务端现有流程（`/api/v1/auth/login` → 两步验证 → 必要时绑定两步验证 / 改密码），核心模拟浏览器：保存 `lemi_session` Cookie 与 CSRF 令牌（bootstrap 里给出），请求带 `Origin` 为服务器地址。
- 客户端登录时请求体加 `client: {kind: "desktop", name: "<主机名>", platform: "macos|windows|linux", version}`。服务端据此建「客户端会话」：空闲 14 天失效、最长 30 天；在「设置 → 登录设备」里显示为「Lemi 客户端 · <主机名>」，可以踢掉（服务端改动，§11.2）。
- 会话令牌加密存进 `secrets.db`。客户端重启后用它恢复登录；失效时状态变为 `auth_required`，界面弹登录框（用户名预填）。
- 远程的「对外服务」「本机所有者」概念不适用；远程服务器上的权限完全由服务端决定（工作空间角色、连接收紧、AI 档位）。
- 实现细节：
  - 登录请求体：`{username, password, client: {kind: "desktop", name: <主机名，macOS 去掉 .local>, platform: <hello 的 ui>, version: <核心版本>}}`。每台服务器一个 Cookie 罐；请求带 `Origin: <服务器地址>`、`User-Agent: Lemi-Desktop/<版本> (<os_version>)`、`X-Requested-With: lemi`，改动类请求带 `X-Lemi-CSRF`（来自 bootstrap）。
  - 各步的返回 `stage`：`servers.login` → `totp` / `totp_setup` / `must_change_password` / `done`；`servers.totp` 与 `servers.totp_confirm`、`servers.change_password` 之后同样按服务端会话的阶段给出下一步。口令或验证码错误原样回服务端的错误码（`bad_credentials`、`bad_code`、`too_many_attempts` 带 `extra.retry_after` 秒），不会把状态改成会话失效。
  - 阶段到 `done`（或只差改口令）时才把会话令牌加密存进 `secrets.db`，然后建实时通道；登录做到一半（两步验证前）的会话不保存，客户端重启后重新登录。已登录时重新绑定两步验证（`servers.totp_setup` / `servers.totp_confirm`）不断开实时通道，状态保持 `connected`。
  - `servers.login` 一开始就丢掉旧会话；没登录成功（口令错误、连不上等）时状态改为 `auth_required`（stage 为空），证书、版本问题照旧是 `error`。
  - 客户端会话的服务端规则见 spec §5.1：空闲 14 天失效、最长 30 天；两步验证、限速、锁定、二次验证、改口令吊销其他会话等其余规则与浏览器会话相同。登录设备列表（`GET /me/sessions`）的每项多了 `client`（`{kind, name, platform, version}`，浏览器会话为 null）与 `expires_at`，网页版显示为「Lemi 客户端 · <名称>」。

## 7. 文件操作

客户端与本机内核在同一台机器上，但远程服务器不是；文件一律由核心在本机磁盘上读写，界面只给路径（用系统的打开/保存对话框选）。

| 方法 | 参数 | 返回 |
|---|---|---|
| `file.download` | `{server, url, dest, op?}` | 下载服务端给出的一次性链接（`/api/v1/downloads/<令牌>`）到本机文件；`{path, size, filename?}` |
| `file.api_to_file` | `{server, method, path, query?, body?, dest, op?}` | 调用一个返回文件流的接口（例如报告导出 `/reports/{id}/export.md`）并写到 `dest`；`{path, size, filename}`（服务端给的建议文件名，没有为空串） |
| `file.upload` | `{server, path, file, field?, form?, method?, op?}` | 以 multipart 上传本机文件到某个接口（SQLite 上传、导入、运行 SQL 文件、CA 证书等），`r` 就是接口返回的 JSON |
| `file.read_text` / `file.write_text` | `{path}` / `{path, text, bom?}` | 打开/保存 .sql 脚本：`{text, size, bom, valid_utf8}` / `{path, size}` |

- 带 `op`（界面生成的字符串）的操作在进行中发 `file.progress`；`cancel` 用请求 id 取消。
- 写文件先写同目录临时文件再改名，失败不留半截文件。
- 实现细节：
  - 路径一律是绝对路径（相对路径回 `bad_request`）；目标目录不存在、无法写入回 `io_error`。已有文件保留原来的权限，新文件 0644。
  - `file.progress {op, done, total, finished?}`：`total` 未知为 -1；最多每 100 毫秒一次，结束时再发一次带 `finished: true`。
  - `file.download` 的 `url` 可以是 `/api/...` 路径，也可以是这台服务器自己的绝对地址（别的地址回 `bad_request`）。导出类接口（例如 `POST /connections/{cid}/export`）先用 `api` 拿到 `{url, filename}`，再用 `file.download` 下载。一次性链接用过或过期回服务端的 `download_expired`。下载中途断开、被取消都不留文件。
  - `file.upload`：`field` 缺省 `file`；`form` 是其他表单字段（字符串原样，其他值 JSON 化）；`method` 只能 POST（缺省）或 PUT；请求带 `X-Lemi-Upload: 1`（服务端放宽请求体上限）。服务端校验失败以 `e` 返回。
  - `file.read_text` 读 UTF-8（去掉 BOM，`bom` 表示原来有没有，`valid_utf8` 为 false 时文本里的非法字节已替换），上限 64 MB；`file.write_text` 的 `bom: true` 时写入 UTF-8 BOM。

## 8. 公共引擎

实现在 `lemi-service/internal/render`（§8.2–§8.12，文案 §8.1 除外），客户端核心这样接线：

- `render.Methods() map[string]func(ctx, params json.RawMessage) (any, error)`：键就是 RPC 方法名（core.icons、core.palette、render.*、md.parse、lang.*（lang.complete 除外）、grid.*、explain.parse、selftest.samples），返回值按 JSON 编码作为 `r`。
- `render.Complete(language, text string, pos int, schema map[string]any) (any, error)`：lang.complete 的纯函数部分，核心拉取并缓存补全快照后调用（§8.8）。
- `render.SetEnv(theme string, metrics json.RawMessage)`：core.hello、core.set_theme 时调用；`theme` 为空不改主题，`metrics` 为空或不合法时保留原来的度量（core.set_theme 可以只换主题）。各方法参数里显式给了 `theme`（light / dark）时以参数为准，没给时用 SetEnv 记下的。
- `render.SetLang(lang string)`：界面语言（zh-CN / en），决定 `lang.classify` 的原因与 `render.report_html` 的少量文字的缺省语言（参数里给了 `lang` 时以参数为准）。客户端核心在启动、`core.hello` 与设置里改了语言后用当前生效的界面语言调用（未接线时缺省 zh-CN）。
- 错误：参数不对返回 `bad_request`；渲染代码出现意外不会让核心崩溃，返回 `render_failed`（`extra.stack` 带前 4 KB 调用栈，诊断用）；请求已取消返回 `canceled`。所有方法都是纯计算，可以并发调用。

### 8.1 文案

- 三端界面的全部文案（菜单、按钮、提示、错误）都来自核心，用 `core.strings` 下发。键名按模块分组，例如 `grid.commit`、`backup.plan.retention.gfs`。文件在 `lemi-service/internal/desktop/strings/`，按下面的顺序合并（后面的覆盖前面的）：
  - `web.<lang>.json`：网页版的全部词条（`lemi-console/src/i18n/<lang>/<模块>.ts` 的扁平键，例如 `common.ok`、`settings.roles.viewer`），由 `go run ./internal/desktop/strings/gen` 生成（在 lemi-service 目录运行，或 `go generate ./internal/desktop`），**不要手改**；改了网页版词条要重新生成，测试会检查生成结果是不是最新的。
  - `desktop.<lang>.json`：客户端通用文案（服务器管理 `server.*`、证书确认 `tls.*`、对外服务 `service.*`、关闭窗口 `settings.close.*`、菜单 `menu.*`、托盘、退出确认、本机 SQLite 文件（§5.3）等客户端界面 `client.*`、本机连接标记 `conn.local_only*`、核心与 §5.3 的错误码 `errors.<code>`），中英文的键必须一一对应，也不能与网页版词条重名（测试检查）。登录、两步验证、恢复码、改口令的文案直接用网页版的 `auth.*`。
  - `<ui>.<lang>.json`（`macos` / `windows` / `linux`）：三端各自维护，存在才合并（按 hello 的 `ui`）。只放各平台独有的文字；三端都要用的放进 `desktop.<lang>.json` 的 `client.*`（控制台 `client.console.*`、表格 `client.table.*` 与列菜单 `client.grid.*`、值面板 `client.value.*`、执行计划 `client.explain.*`、服务器管理 `client.server.*`、对外服务状态 `client.service.*`、偏好设置 `client.prefs.*`、更新 `client.update.*` 等）。通用文案的英文按句首大写（Windows、Linux 的习惯）；macOS 菜单要每个词首字母大写时，在 `macos.en.json` 里用同名键覆盖即可（后合并的覆盖前面的）。
  - 英文缺的键退回中文（与网页版的 fallbackLocale 一致）。
- 占位符 `{name}`，界面自己替换。复数不做特殊处理。
- 新增文案只改这两个文件；三端不得写死中文或英文。语言跟随系统（中文系统用 zh-CN，其余 en），可在设置里改。
- 与平台相关的说法（§9.5 关闭窗口、菜单名「偏好设置」/「设置」等）用后缀区分：`*.macos`、`*.windows`、`*.linux`，界面优先取带自己平台后缀的键。核心合并时已经把 hello 的 `ui` 对应的带后缀键写到不带后缀的键上（例如 Windows 上 `settings.close.tray_desc` 就是 `settings.close.tray_desc.windows` 的文字），界面直接取不带后缀的键即可；带后缀的原键也保留。这个替换在每种语言内部做，不会出现中英混用。
- 核心自己产生的说明（错误说明、不能升级的原因、断线原因等）不走 `core.strings`，规则见 §4.1。
  - 代码里照常写中文格式串（`Tf`、`Errf`、`badRequest`），英文写在 `internal/desktop/i18n_en.go` 的 `enMessages` 里，以中文格式串为键；键不给界面。
  - 发给界面时按生效的界面语言选格式串再填参数。
  - 日志与命令行输出仍是中文，供诊断用。
  - 测试检查三件事：代码里每个中文格式串都有英文，英文里没有中文与全角标点，不会有中文字面量绕过这套机制直接到界面。
  - 内核账号校验与 GitHub 检查失败的几种中文说明，核心按原文认出后换成可翻译的文字；认不出的原样给出。

### 8.1.1 平台文件里的通用文案迁移对照（2026-12-03）

三端原先各自放在平台文件里的同义文案已统一到 `desktop.<lang>.json` 的 `client.*` 键，三端改用新键并删掉平台文件里的旧键：

```
client.console.not_utf8 ← mac.console.notUTF8
client.console.pending_tx ← mac.console.pendingTx
client.console.pending_tx_short ← win.quit.tx
client.console.close_tx_title ← win.console.closeTxTitle
client.console.close_tx_hint ← win.console.closeTxHint
client.close.pending_title ← mac.close.pendingTitle
client.explain.actual_rows ← mac.explain.actual_rows / win.explain.actual_rows
client.explain.time_ms ← mac.explain.time_ms / win.explain.time_ms
client.audit.export_csv ← mac.audit.exportCSV / win.admin.exportCsv
client.monitor.value ← mac.monitor.value / win.monitor.value
client.prefs.group_client ← mac.prefs.groupClient / win.settings.client
client.prefs.local_owner ← mac.prefs.localOwner / linux.settings.localNoLogin
client.admin.local_owner ← win.admin.localOwner
client.admin.local_owner_help ← win.admin.localOwnerHelp
client.core.not_found ← mac.core.notFound / linux.core.not_found（核心起不来时从界面自带的 desktop.<lang>.json 读）
client.core.not_found_path ← win.boot.notFound
client.server.local_desc ← mac.server.localDesc
client.server.name_ph ← mac.server.namePh / win.servers.namePh（统一为「留空时用主机名」）
client.server.url_help ← win.servers.urlHelp
client.server.url_required ← mac.server.urlRequired
client.server.redirected ← mac.server.redirected / win.servers.redirect
client.server.url_change_hint ← mac.server.urlChangeHint
client.service.status_on ← mac.service.statusOn
client.service.status_error ← mac.service.statusError
client.status.ai_running ← mac.status.aiRunning
client.table.goto_ref ← mac.table.gotoRef / win.table.gotoRef / linux.grid.fkJump
client.table.referencing ← mac.table.referencing / win.table.referencedBy / linux.grid.fkReferencing
client.value.date ← mac/win/linux .value.date
client.value.format ← mac.value.format / win.value.format
client.value.image ← mac.value.image / win.value.image
client.value.json_invalid ← mac.value.jsonInvalid / win.value.badJson
client.value.load_full ← mac.value.loadFull
client.value.no_image ← win.value.noImage
client.value.hex ← win.value.hex
client.value.chars ← win.value.chars
client.value.now ← win.value.now
client.value.today ← win.value.today
client.grid.sort_asc / sort_desc / sort_none ← 各端 grid.sortAsc/sortDesc/sortNone
client.grid.copy_column_name ← mac.grid.copyColumnName / win.grid.copyName / linux.grid.copyName
client.grid.hide_column ← 各端 hideColumn
client.grid.show_all_columns ← mac.grid.showAllColumns / win.grid.showAll / linux.grid.showAll
client.grid.columns ← mac.grid.columns
client.grid.freeze_to（带 {name}）← mac.grid.freezeTo
client.grid.freeze_here ← win.grid.freezeTo / linux.grid.freezeHere
client.grid.unfreeze / transpose ← 各端同名
client.grid.auto_fit ← win.grid.autoFit / linux.grid.autofit
client.grid.record ← win.grid.record
client.update.check ←（新）关于页不带省略号的「检查更新」按钮；菜单仍用 menu.check_update
```

### 8.2 图标

- 与网页版同一套图标（`lemi-console/src/components/icons/icons.ts`，24×24、描边风格），核心把 SVG 转成绝对坐标的路径命令下发，三端不需要 SVG 解析器：

```json
{"database": {"w": 24, "h": 24, "parts": [
  {"d": [["M",3.5,4.5],["L",20.5,4.5],["C",x1,y1,x2,y2,x,y],["Z"]], "stroke": true, "fill": false}
]}}
```

- 命令只有 `M` `L` `C` `Z`（圆、圆角矩形、弧都转成三次贝塞尔）。`stroke: true` 用当前文字色描边，线宽 1.6（24 视窗下，按实际尺寸缩放），圆角端点与连接；`fill: true` 用当前文字色填充。
- 部件另可带 `opacity`（0~1，乘到颜色上）、`dash`（虚线，24 视窗单位，随尺寸缩放）、`color`（部件自己的颜色）；图标可带 `color`（彩色图标）。颜色优先级：部件 `color` > 图标 `color` > 当前文字色。数值保留两位小数。
- 数据库类型图标（mysql、postgres、mongodb、redis、elasticsearch、sqlite）也在这套里，彩色的另带 `color`：mysql `#00758f`、postgres `#336791`、mongodb `#47a248`、redis `#dc382d`、elasticsearch `#f0a30a`、sqlite `#0f80cc`。
- 网页版图标由生成器转换（`internal/render/icons/gen`，`go generate` 重新生成 `icons_gen.go`）；网页版 icons.ts 改了以后重新生成并提交。
- 应用图标（Dock / 任务栏 / 窗口）是另一套位图资源，放在各端工程里，由 `lemi-desktop/scripts/icons` 从同一份源图生成。

### 8.3 颜色表

`core.palette` 返回语义颜色（`#rrggbb` 或 `#rrggbbaa`），三端界面除系统控件自带颜色外，状态色一律取这里，保证三端一致：

`accent`、`danger`、`warning`、`success`、`info`、`text`、`text_secondary`、`border`、`bg`、`bg_alt`、`selection`、`grid_modified`（改过的单元格，黄）、`grid_inserted`（新行，绿）、`grid_deleted`（待删除行，红）、`grid_null`（NULL 文字色）、`prod_border`（生产连接边框，红）、`env_test`、`env_dev`、`syntax.<词法类型>`（§8.8）、`chart.series`（图表系列色数组）、`health.up/down/partial/none`。

- 返回的是扁平对象：键就是上面的名字（带点号的也是一个键，例如 `"syntax.keyword"`、`"health.up"`），值是颜色字符串，`chart.series` 是数组。
- 另有：`text_tertiary`（更淡的文字）、`border_strong`、`bg_hover`、`chart.axis`、`chart.grid`、`chart.label`、`chart.tooltip_bg`、`chart.tooltip_text`（界面画图表提示框时用）、`chart.pointer` / `chart.pointer_shadow`（提示指示线 / 阴影的缺省色，§8.5）。
- `success_soft`、`danger_soft`、`warning_soft`：状态的浅底色（徽标、提示条），浅色取网页版 `.lm-badge.success`、`--danger-bg`、`.lm-badge.warning`（`#2f8a5b1f`、`#d44c471a`、`#c27c0e21`），深色为 `#4fb37f24`、`#e66a6424`、`#e0a53a24`。
- `chart.monitor`：监控曲线与健康检查延迟曲线的主色、次色（两色数组，网页版 `--viz-1` / `--viz-2`）：浅色 `["#2a78d6", "#eb6834"]`，深色 `["#3987e5", "#d95926"]`。三端组装这两类图表时放进 option 的 `color`。
- 取值与网页版样式令牌一致（`lemi-console/src/styles/tokens.css`、表格与健康检查页的状态色）；`accent` 为品牌柠檬黄绿 `#b59a12`；图表系列色取 ECharts 默认主题（深色取 ECharts dark 主题）。

### 8.4 绘制指令（Scene）

图表、Mermaid、ER 图、健康时间线等由核心排好版，输出绘制指令，三端用自己的 2D 接口照着画：

```jsonc
{
  "w": 640, "h": 360,               // 逻辑像素（界面按屏幕缩放画）
  "bg": "#ffffff",                   // 可为空（透明）
  "items": [ Item, ... ],            // 按顺序画，后画的在上
  "tips": [ Tip, ... ],              // 悬停提示，Item.tip 是这里的下标
  "acts": [ Act, ... ],              // 可点的动作（图例开关、展开节点），Item.act 是下标
  "camera": {"alpha": 30, "beta": 40, "distance": 200},  // 只有 3D 图有；界面拖动后带新角度重新请求
  "axis_pointer": {"type": "line", "color": "#b9bec9", "dash": [4, 4]},     // 只有按坐标轴触发提示的图表有（§8.5）；sw 缺省 1
  "axis_tips": [{"x0": 64, "x1": 74.6, "y0": 40, "y1": 300, "line_x": 69.3, "tip": 3}, ...]
}
```

按坐标轴的提示（图表 `tooltip.trigger = 'axis'`，见 §8.5）：

- `axis_tips` 是沿基轴的分段，按坐标从小到大排列、首尾相接、互不重叠：鼠标落在 `[x0, x1] × [y0, y1]`（只覆盖绘图区）里时，界面画指示器并显示 `tips[tip]`；离开所有分段时收起。分段给 `line_x`（竖直指示线 x = line_x，从 y0 画到 y1，常见）或 `line_y`（水平指示线 y = line_y，从 x0 画到 x1，条形图按 y 分段），二者只给一个。
- `axis_pointer` 是指示器样式：`type` 为 `line`（按 `color`、`sw`、`dash` 画指示线）、`shadow`（用 `color` 填满该分段 `[x0, x1] × [y0, y1]`）或 `none`（不画指示，只显示提示）。
- 同一提示也挂在每段一个透明命中矩形上（items 最上层），只做 items 命中测试的界面照样能显示提示；实现了指示器的界面先查 `axis_tips`。

Item（`t` 为类型；颜色都可带透明度；所有坐标为逻辑像素）：

| t | 字段 |
|---|---|
| `rect` | `x, y, w, h, r?`（圆角）, `fill?`, `stroke?`, `sw?`（线宽）, `dash?`（数组） |
| `line` | `x1, y1, x2, y2, stroke, sw?, dash?, cap?`（butt / round / square） |
| `path` | `d`（同 §8.2 的命令，另可有 `Q`），`fill?`, `stroke?`, `sw?`, `dash?`, `cap?`, `join?`（miter / round / bevel） |
| `circle` | `cx, cy, r, fill?, stroke?, sw?` |
| `text` | `x, y, s`（文本，可含 `\n`），`size`, `color`, `weight?`（400 / 700）, `font?`（`sans` / `mono`）, `anchor?`（start / middle / end）, `base?`（top / middle / bottom / alphabetic）, `rot?`（度，绕 x,y）, `max_w?`（超出省略号） |
| `group` | `items`, `clip?`（`[x, y, w, h]`）, `opacity?`, `tx?`, `ty?` |

公共可选字段：`tip`（悬停时显示 `tips[i]`）、`act`（点击执行 `acts[i]`）、`id`（界面用来高亮、拖动，例如 ER 图的表名）。

填充可以是渐变：`{"lin": [x1, y1, x2, y2], "stops": [[0, "#5470c6ff"], [1, "#5470c600"]]}`（只用线性渐变，坐标为绝对逻辑像素）。

Tip：`{"title": "2026-12-01", "rows": [{"color": "#5470c6", "label": "订单数", "value": "1,204"}]}`。

Act：`{"kind": "toggle_series", "index": 2}`、`{"kind": "toggle_node", "id": "…"}` 等，界面把它原样带回下一次渲染请求的 `state`（核心不保存界面状态）。

命中测试：界面按 items 倒序找第一个包含鼠标点的有 `tip`/`act` 的元素（矩形、圆按几何判断，path 按包围盒或系统的点在路径内判断，text 按估算框）。

补充约定（三端照此画，`render.scene_svg` 与金样测试也照此输出）：

- 数值保留两位小数；省略的字段取默认：`sw` 为 1，`cap` 为 butt，`join` 为 miter，`weight` 为 400，`font` 为 sans，`anchor` 为 start，`base` 为 alphabetic。只有描边没有 `fill` 的矩形/圆/路径不填充。
- 文字：`size` 是字号（逻辑像素）；多行文字的行高 = metrics.line_height × size / metrics.size，`base` 对整块文字生效（top：第一行顶端在 y；middle：整块垂直居中于 y；bottom：最后一行底端在 y；alphabetic：第一行的基线在 y），每行字身（ascent + descent）在行高里居中。`rot` 绕 (x, y) 旋转，正值顺时针。`max_w` 按行截断并加「…」（SVG 导出由核心按度量截好）。
- group：先按 `clip`（父坐标系里的矩形）裁剪，再平移 `tx`/`ty`，`opacity` 作用于整组（缺省或 0 视为 1）。渐变的坐标与所在元素同一坐标系（含所在 group 的平移）。
- 命中测试也认带 `id` 的元素（ER 图拖动表格靠它）；group 本身带 tip/act/id 时，命中组内任何元素都算命中这个 group。
- 不认识的元素类型忽略（新版核心可能增加类型）；`render.scene_svg` 解码时元素总数上限 200 万、嵌套上限 64 层。

### 8.5 图表

| 方法 | 参数 | 返回 |
|---|---|---|
| `render.chart` | `{chart, width, height, theme, state?, camera?}` | `{scene}` |

- `chart` 是服务端 `GET /charts/{id}` 返回的 `chart` 对象原样（`kind: "echarts"`，`option` + 数据），或报告快照里的图表对象。核心实现 ECharts option 的常用子集，覆盖 spec §16.6 的全部类型：柱、条形（含堆叠、横向）、折线、面积（含堆叠、平滑）、饼/环/玫瑰、散点、气泡、热力（直角坐标与日历以外）、漏斗、雷达、桑基、树图（treemap）、旭日、箱线、K 线、仪表盘、3D 柱、3D 散点、3D 曲面。另支持 `title`、`legend`（可点开关）、`tooltip`（转为 tips）、`grid`、`xAxis/yAxis`（category / value / time / log）、`dataZoom`（只做初始范围，不做拖条）、`visualMap`（连续/分段的颜色映射）、`dataset` + `encode`、`series.label`、`markLine`/`markPoint` 的平均值与最值。
- 不支持的配置项忽略，不报错；遇到完全不认识的系列类型，在该系列位置画一行「不支持的图表类型：<类型>」。
- 3D：核心按 `camera` 做正交/透视投影，面片按深度排序后输出 2D path；界面拖动时以每秒不超过 30 次的频率带新 `camera` 重新请求（核心缓存数据，只重算投影）。
- 导出：`render.chart_svg {chart, width, height, theme}` → `{svg}`（报告导出 HTML 内嵌用）。导出 PNG 由界面把同一份绘制指令画到位图后保存（核心不带字体、不做栅格化）。

补充约定：

- `state`：界面按点击顺序累积的动作数组 `[Act, …]`（也接受 `{"acts": [Act, …]}`），核心依次重放，同一项点两次即恢复。动作：系列图例 `{"kind": "toggle_series", "index": <series 下标>}`（同名系列一起开关）；饼图、漏斗、雷达等按数据项的图例 `{"kind": "toggle_item", "name": "<数据名>"}`。option 里的 `legend.selected` 给出初始关闭的项。
- 背景：`render.chart` 的 `scene.bg` 为空（透明，界面画在自己的底色上）；`render.chart_svg` 用主题底色。`width`/`height` 缺省 640×360，范围 40~10000。
- 3D `camera`：`alpha` 为俯仰角（-90~90），`beta` 为方位角，`distance` 为 40~400（只当缩放用，200 为 1 倍）；缺省取 `grid3D.viewControl`（alpha 20、beta 40、distance 200），`projection` 取 `grid3D.viewControl.projection`。返回的 `scene.camera` 是规范化后的当前视角，界面拖动以它为基准。
- 提示：`tooltip.trigger = 'axis'` 时沿基轴分段输出 `axis_tips` 与 `axis_pointer`（§8.4），每段的 tip 汇总各系列在该处的值：类目轴每个类目一段（类目不超过 3000 个）；折线、柱的时间轴与数值轴（监控曲线、延迟曲线）按数据点分段，以相邻点的中点为界，数据点太密时按像素抽样（每段约 3 像素以上），每段列出各系列离该处最近、且落在本段内的数据（空值显示 `-`）。指示器样式取 `tooltip.axisPointer`：`type` 为 `line`（缺省，虚线，颜色缺省 `chart.pointer`，可用 `lineStyle.color/width/type` 改）、`shadow`（颜色缺省 `chart.pointer_shadow`，可用 `shadowStyle.color` 改）、`cross` 按 `line`、`none`。汇总进坐标轴提示的系列不再挂逐项提示；其余系列（例如时间轴上的散点）照常逐项提示。`trigger = 'item'` 时逐项提示；数据点超过 4000 个时不挂逐项提示（大数据折线按像素列抽稀）。
- 数值格式（Lemi 扩展 `lemi_format`，可写在 `xAxis`/`yAxis`、`series`、`tooltip` 上）：字符串 `bytes`、`bytes_rate`、`percent`、`duration_ms`、`number`、`compact`、`ops`，或对象 `{"type": "bytes", "decimals": 1, "suffix": "/s"}`（`decimals` 固定小数位，`suffix` 追加在最后）。单个值（提示、数据标签、标记线与标记点）的写法与网页版监控页一致：`bytes` 1024 进位（512 B、1.5 KB、10 KB、1.5 GB），`bytes_rate` 同上加 `/s`（B/s 取整），`percent` 值本身是百分数（12.3%、50%），`duration_ms` 值是毫秒（0.35 ms、120 ms、1.50 s、15.0 s、1.5 min、2.0 h），`compact` 千进位（999、1.3K、13K、4.2M），`ops` 为 `compact` 加 `/s`，`number` 为千分位、最多两位小数。坐标轴刻度整根轴用同一个单位（按轴上最大的绝对值选：0 GB、0.3 GB … 1.8 GB；0 s、1 s、2 s），刻度落在该单位的整齐数上，小数位按刻度间隔；0 刻度只写 0（不带 K/s、GB 这类单位，也不补小数），`percent` 轴为 0%、20% …。优先级：提示里系列的 > tooltip 的 > 值轴的；数据标签与标记里系列的 > 值轴的。
- 字符串模板：`axisLabel.formatter`（`{value} ms`、`{value}%`，有 `lemi_format` 时 `{value}` 是格式化后的文字）；`tooltip.valueFormatter` 与 `series[].tooltip.valueFormatter`（ECharts 里是函数，这里接受含 `{value}` 的字符串模板，套在提示里每个数值上，系列的优先，空值 `-` 不套）；`series.label.formatter`、`markLine.label.formatter` 等的 `{c}` 是按数值格式格式化后的文字。函数形式的 formatter 在 JSON 里写不出，忽略。
- 标记线末端（`position: 'end'`，缺省）的标签在绘图区外侧：布局时按标签宽度给 grid 右侧（横线）或上方（竖线）留出位置，不会被画布裁掉；标签放在标签层（压在标记点上面），碰到标记点的气球时挪到气球右侧，右侧放不下时改放到线的上方、气球左侧。
- 时间：带日期的文字一律按字面时间显示（带时区也不换算），数值按 UTC 毫秒，结果与运行机器的时区无关。时间轴（与数值轴）的范围包含值为空的数据点的时刻，所以监控曲线只有一个有效取样点时，轴仍按整段取样时间展开；真的只有一个时刻（又没有 `min`/`max`、`dataZoom` 给出范围）时，以它为中心按时刻的精度展开：到分钟（或整点）的前后各 30 分钟，到秒的前后各 1 分钟，带毫秒的前后各 1 秒，只有日期（零点）的前后各 12 小时（ECharts 一律展开成前后各一天）。
- 不认识的系列类型：「不支持的图表类型：<类型>」画在图中央；图里还有别的系列时在底部让出一行再画。`chart.kind` 为 `mermaid` 的对象（图）也可以传给 `render.chart` / `render.chart_svg`，按 §8.6 画。
- 与 ECharts 默认行为的差别（为了不重叠、不被裁掉）：图例会盖住标题时挪到标题下面；grid 上下边距按标题、图例自动加大，画布低于 300 时默认边距按比例缩小；饼、雷达、仪表盘、旭日没写 center 且会压住标题或图例时挪到剩余区域并缩小；`axisLine.onZero` 只移动轴线、标签留在边上；类目不超过 12 个且放不下时标签旋转 45°，否则隔行显示；数值轴太挤时减少分段（写了 splitNumber 就照办）；时间轴默认不画分隔线。
- 不支持（忽略）：极坐标、日历、地理坐标、graph/tree/parallel/themeRiver/lines/custom 系列（按「不支持的图表类型」画）；dataZoom 拖条、brush、toolbox、timeline、graphic、坐标轴上的 axisPointer 标签与吸附（只有 tooltip 的指示器，见上）、emphasis/选中态、动画、富文本样式（只保留文字）、多个 grid（只画第一个）、legend 翻页（改为换行）与 legend.formatter、visualMap 拖动手柄、minorTick、折线按 visualMap 分段着色（只给拐点着色）、饼图扇区圆角与阴影、treemap 面包屑与下钻、sankey 边标签、3D 的光照后期与 autoRotate、equation 曲面、bar3D 堆叠。

### 8.6 Mermaid 与 ER 图

| 方法 | 参数 | 返回 |
|---|---|---|
| `render.mermaid` | `{code, theme, max_width?}` | `{scene, w, h}`；语法错误时 `scene` 画出错误信息并另给 `{error: {line, message}}` |
| `render.erd` | `{tables: [{key, name, columns: [{name, type, pk, fk, nullable}]}], fks: [{from, from_cols, to, to_cols, name}], positions?: {key: [x, y]}, theme, options: {show_types, compact}}` | `{scene, nodes: {key: [x, y, w, h]}, w, h}` |
| `render.erd_edges` | `{nodes, fks, theme}` | `{scene}`：只重算连线（界面拖动表格时用，拖动中每帧可调） |

- Mermaid 支持：`flowchart`/`graph`（TB/TD/BT/LR/RL，节点形状：矩形、圆角、体育场、圆、菱形、六边形、平行四边形、子图 subgraph、连线样式与文字）、`sequenceDiagram`（参与者、消息、激活、注释、loop/alt/opt/par 块）、`erDiagram`、`classDiagram`、`stateDiagram-v2`、`pie`、`gantt`（按天）。分层布局（Sugiyama：去环、分层、交叉最小化、坐标分配），连线正交或折线。智能体的 `create_diagram`/`er_diagram`、报告里的 ```` ```mermaid ```` 都走这里。
- ER 图标签页（spec §10）是原生交互：拖动表格、缩放、平移、导出 SVG（`render.erd_svg`）/ PNG（界面画到位图），布局保存在客户端设置里（按服务器 + 连接 + 库）。
- `render.scene_svg {scene}` → `{svg}`：任意绘制指令转 SVG（导出、金样测试用）。

补充约定：

- `render.mermaid`：`scene.bg` 为空（透明）；`w`/`h` 是自然大小，界面放不下时自己整体缩放。为了缩放后字不至于太小，排版尽量紧凑：节点与连线的长标签按界面字体度量自动折行，单行上限约 20 个汉字宽（20 × 该字号下「中」的宽度；给了 `max_width` 时不超过它的 45%、至少 80）；流程图、状态图、类图、ER 图排出来宽高比超过 2.5（或低于 1/2.5）时，长边方向的间距（LR/RL 是层间距，TB/BT 是同层节点间距，太高时反过来）按 √(2.5/宽高比) 收紧（最多收到 45%、不小于 16）后重新布局。`max_width` 另决定甘特图宽度（缺省 800）。语法错误时返回 `{scene（画出错误信息）, w, h, error: {line, message}}`，`line` 按传入的 `code` 从 1 数；不支持的图类型（mindmap、timeline、gitGraph、journey、C4、xychart、block 等）也按错误返回「不支持的图类型：xxx」，行号为声明所在行。饼图扇区、甘特图任务条带 tip。
- Mermaid 不支持的语法（忽略）：flowchart 子图内单独的 `direction`（整张图一个方向）、`@{shape: …}`、连线 ID（`e1@-->`）、`click`、Markdown 粗斜体样式；sequence 的 `destroy`、`links` 菜单；classDiagram 的 `note`、`click`、`cssClass`、`style`（namespace 不画框）；stateDiagram 的 `--` 并发区（画成一个区）、内部 `direction`、`hide empty description`；gantt 不画今天线（结果确定），不支持 `weekday`、`topAxis`、紧凑模式。
- `render.erd`：`options` 缺省时 `show_types` 为 true；`compact` = 只显示主键与外键列（对应网页版「只显示键列」）。返回另有 `fks`：补齐了 `from_y`、`to_y`（外键列 / 被引用列所在行的中心，相对表的上边；0 = 连表头）、`nullable`（外键列可空，被引用一端画「零或一」）、`label`（提示里的列映射）的外键列表，界面拖动时原样传给 `render.erd_edges`。
- ER 场景结构：`items[0]` 是 id 为 `__edges` 的 group（所有连线，画在最下面）；之后每张表一个 group，`id` = 表的 `key`，`tx`/`ty` = 表左上角，组内从 (0, 0) 画起；表头与每行也带 `id`（= 表 key）与 tip。拖动时界面平移该表的 group，并用 `render.erd_edges` 返回的 `scene.items` 替换 `__edges` 的内容（tip 下标与 `render.erd` 场景的前 N 个 tip 一一对应，不用替换 tips）。
- ER 坐标：`nodes` 为 `{key: [x, y, w, h]}`，与 `positions`、group 的 tx/ty 同一坐标系。全部自动布局时从 (40, 40) 起；给了位置的表照用不动，没给位置的自动排在它们右侧 80 处；`scene.w`/`h` 为最右、最下边再加 40。自动布局：被引用的表在左，没有外键关系的表在下方排成网格。`render.erd_svg`（参数同 `render.erd`）→ `{svg}`：整体平移到 24 边距、背景用主题底色。
- ER 连线：从外键列所在行连到被引用列所在行，按两表相对位置选边，正交两到三段；表重叠时绕开代价小的一侧；自引用从右侧绕回；同一对表多条外键错开 10。引用端画「零或多」（鸟足 + 圆圈），被引用端画「恰好一」（可空外键为「零或一」）；每条连线带 tip（外键名与列映射）。

### 8.7 Markdown

| 方法 | 参数 | 返回 |
|---|---|---|
| `md.parse` | `{text, lang_tokens?: true}` | `{blocks: [Block]}` |

- CommonMark + GFM 表格、删除线、任务列表、自动链接；不支持 HTML（原样当文本），与网页版同一安全口径。
- Block：

```jsonc
{"t": "h", "level": 1, "inl": [Inline]}
{"t": "p", "inl": [Inline]}
{"t": "code", "lang": "sql", "text": "...", "tokens": [[开始, 长度, "keyword"], ...]}   // 代码块，带词法着色（§8.8）
{"t": "mermaid", "code": "..."}                                                      // 界面用 render.mermaid 画
{"t": "lemi", "kind": "chart" | "table" | "diagram", "id": "...", "caption": "..."}  // spec §16.7 引用块
{"t": "ul", "items": [{"blocks": [...], "checked": null | true | false}]}
{"t": "ol", "start": 1, "items": [...]}
{"t": "quote", "blocks": [...]}
{"t": "table", "align": ["l", "c", "r"], "head": [[Inline...], ...], "rows": [[[Inline...], ...], ...]}
{"t": "hr"}
```

- Inline：`{"t": "text", "s": "..."}`、`{"t": "b", "inl": [...]}`、`{"t": "i", "inl": [...]}`、`{"t": "del", "inl": [...]}`、`{"t": "code", "s": "..."}`、`{"t": "a", "href": "https://...", "inl": [...]}`（只允许 http/https/mailto，点击用系统浏览器打开）、`{"t": "br"}`。
- 智能体对话流式输出时，界面按约 100 ms 节流重新解析当前这条消息；半截的 `lemi` 引用块（还没写完 ID）不渲染（同网页版）。

补充约定：

- `lang_tokens` 缺省为 true。代码块按 fence 语言名着色：sql / mysql / mariadb → `sql:mysql`，sqlite → `sql:sqlite`，postgres / postgresql / pg / pgsql / psql / plpgsql → `sql:postgres`，mongo / mongodb / mongosh / js / javascript → `mongo`，redis → `redis`，es / elasticsearch / opensearch / kibana → `es`，json → `json`；其他语言不带 `tokens`（字段省略）。fence 语言名转小写后放在 `lang`。
- 引用块与 mermaid 代码块按网页版 splitBlocks 的规则先按行切出（只在顶层；列表、引用里的 ```mermaid 仍是代码块），`lemi` 的 id 转小写。
- 不支持 HTML（同 markdown-it `html: false`）：HTML 块与行内 HTML 原样当文字（`<div>**x**</div>` 里的 `**x**` 仍是粗体）。图片降级为替代文字；不允许的链接协议、相对路径与 `#` 锚点降级为链接文字（保留格式）。软换行转空格，硬换行转 `br`。裸网址与邮箱紧跟中文或全角标点时也识别为链接（同 linkify-it），网址到第一个中日韩或全角字符为止。
- 列表项的 `checked` 总是有（非任务项为 null）；松散与紧凑列表的项内文字都是 `p` 块（界面按紧凑列表摆）。`table.align` 补齐到每列一个，未指定为 `"l"`。链接的 title 丢弃。

### 8.8 语言服务

| 方法 | 参数 | 返回 |
|---|---|---|
| `lang.tokens` | `{language, text, from?, to?}` | `{tokens: [[开始, 长度, 类型], ...]}`，位置是 UTF-16 码元偏移（三端文本控件都按 UTF-16 计） |
| `lang.split` | `{language, text}` | `{statements: [{start, end, text}]}`（spec §8.4 同一套规则；非 SQL 语言见 docs/drivers.md） |
| `lang.statement_at` | `{language, text, pos}` | `{start, end}`：光标所在语句（「执行当前语句」用） |
| `lang.complete` | `{server, connection_id, catalog?, db, language, text, pos, explicit}` | `{from, to, items: [{label, kind, detail, insert, sort}]}` |
| `lang.format` | `{language, text, keyword_case?, indent?}` | `{text}` |
| `lang.signature` | `{language, text, pos}` | `{label, params, active}`（函数参数提示，可选） |
| `lang.classify` | `{language, text, lang?}` | `{statements: [{start, end, read_only, kind, keyword, dangerous, confirm?, forbidden?, reason?, returns_rows, tables?, tables_complete}]}` |

- `language` 取驱动 `Info.query_language`：`sql:mysql`、`sql:sqlite`、`sql:postgres`、`mongo`、`redis`、`es`（docs/drivers.md）。
- 词法类型：`keyword`、`function`、`type`、`ident`、`quoted_ident`、`string`、`number`、`comment`、`operator`、`punct`、`variable`、`field`、`command`（Redis 命令名、Mongo 方法名）、`error`。颜色取 `core.palette` 的 `syntax.<类型>`。
- 补全：核心按连接缓存结构快照（`GET /connections/{cid}/databases/{db}/completion` 及非关系库的对应接口），5 分钟过期，DDL 执行成功后界面调用 `lang.invalidate {server, connection_id}`。补全项按别名、表、列、关键字、函数排序，规则与网页版一致。
  - 实现细节：缓存键是 服务器 + 连接 + catalog + 库，同一个键同时只取一次；取快照失败时 30 秒内不再重试，补全照样给关键字与函数（`schema` 为 nil）。快照（接口响应体原样，例如 `{"tables": …}`）交给渲染引擎的 `Complete(language, text, pos, schema)`，它的返回值就是 `lang.complete` 的 `r`。`connection_id` 或 `db` 为空时不取快照。`lang.invalidate` 的 `connection_id` 省略时清掉这台服务器的全部缓存；退出登录、改地址、删除服务器时自动清掉。
- 输入时界面对整个文档做增量节流着色：文本变化后 30 ms 内请求一次 `lang.tokens`（大于 200 KB 的文档只请求可见区域上下各 200 行）；响应回来时若文档已经又变了，丢弃该结果。

补充约定：

- 语言名也接受别名：mysql / mariadb / sql → `sql:mysql`，sqlite → `sql:sqlite`，postgres / postgresql / pg → `sql:postgres`，mongodb → `mongo`，elasticsearch / opensearch → `es`；另有 `json`（只给着色、切分与美化）。未知语言：tokens、split、classify 返回空，statement_at 返回未找到，format 报 `bad_request`。所有返回的数组都不是 null。
- `lang.tokens`：`text` 总是整个文档，`from`/`to`（UTF-16）只过滤返回的记号（与区间有交集的才返回，小于 0 或缺省表示不限）；词法总是从文本开头算，保证跨区域的块注释与字符串正确（1 MB SQL 约 20 ms）。SQL 里函数名只在紧跟 `(` 时标 `function`；Mongo 的对象键标 `field`、`$` 开头的键标 `keyword`、方法名标 `command`、`db` 标 `variable`；Redis 命令名（两词命令的第二个词也算）标 `command`，命令开头的 `#` 到行尾是注释（Lemi 控制台约定，执行时跳过；续行之后、引号里的 `#` 不是注释），引号里带换行的值是一个跨行的 `string` 记号，续行的反斜杠标 `punct`；ES 的方法标 `keyword`、`_` 开头的端点标 `function`、请求行末尾的 `#` / `//` 注释标 `comment`、JSON 键标 `field`。
- `lang.split` / `lang.statement_at`：注释与空白不算语句；切出的语句与服务端执行时切出的逐条相同（「执行当前语句」不会多发或少发）。SQL 三种方言直接用 internal/sqlsplit（PostgreSQL 另认美元引号、`E''`、`::`、嵌套块注释与 `BEGIN ATOMIC … END`）；mongo、redis、es 直接调用驱动注册的切分器（`sqlsplit.SplitLang`，与 `lang.classify` 调用驱动注册的分类器同一做法），不带驱动的构建退回引擎里同规则的移植，着色、补全、参数提示与格式化也用这份移植；三门语言与服务端、网页版共用的切分用例（`internal/driver/elasticsearch/testdata/devtools_cases.json`、`internal/driver/mongodb/mshell/testdata/split_cases.json`、`internal/driver/redis/testdata/split_cases.json`）都接进了引擎测试，另有随机拼接文本与服务端逐条对拍。规则：Mongo 按顶层 `;` 或换行，行尾是运算符、逗号、点、开括号或正则时续行，下一个非空非注释字符是 `.`（不是 `.5`）或 `?.` 时续行（以 `?`、`:`、`&&` 开头的行是新语句），见 docs/drivers/mongodb.md §5.3；Redis 一行一条，命令开头的 `#` 到行尾是注释，引号里的换行不切断命令（没闭合的引号一直到文本末尾），引号外「反斜杠 + 换行」续行（反斜杠可以紧贴参数），见 docs/drivers/redis.md §6.1、§6.2；ES 按 docs/drivers/elasticsearch.md §5.2 逐行处理，只看三引号：请求体里的括号、普通字符串、块注释都不影响切分，请求体括号没配平时下一个方法行照样开始新请求（第一条方法行之前的内容单独成一条，执行时报错）。`lang.statement_at` 返回 `{start, end, found}`：光标在语句内或其后的分隔符与空白里都算这一条；光标在两条语句之间、与上一条隔了换行、后面到下一条只有空白时取下一条（同网页版 sqlsplit.ts）；没有语句时 `found` 为 false、`start = end = pos`。
- `lang.format`：`keyword_case` 为 upper（缺省）/ lower / preserve，`indent` 缺省 2（1~8），行宽 80。只改空白与关键字大小写（表名、列名、函数名一律不改大小写），去掉空语句，语句之间空一行，同一行的注释可能挪到行尾；结果幂等；排完重新做词法比对，对不上就退回只改大小写。SQL 完整排版 SELECT / WITH / INSERT / REPLACE / UPDATE / DELETE / VALUES / EXPLAIN / CREATE TABLE / CREATE VIEW / ALTER TABLE，其余语句（过程、触发器、GRANT、SET 等）只改关键字大小写；DELIMITER 指令保留。Mongo 对象与数组放不下才展开；ES 与网页版 formatES 逐条一致：只替换请求本身（请求之间的注释与空行不动、不插空行），请求行原样（方法名不改大小写、路径不动），请求体是单个合法 JSON 时按 2 格缩进美化（字符串与数字保留原文），NDJSON 接口（路径里有 `_bulk` 或 `_msearch`）每个 JSON 压成一行，请求体有注释、三引号、不是合法 JSON 或（非 NDJSON 时）不止一个值时原样，换行风格跟着原文；Redis 每条一行（续行合成一行，引号里的换行是值的一部分，原样），参数之间一个空格，只改命令名大小写，按 redis-cli 规则解析会出错的命令（引号没闭合、闭合引号后面不是空白）原样；json 美化。
- `lang.signature`：不在函数参数里时返回 `{label: "", params: [], active: -1}`。SQL 按方言内置函数表（MySQL 约 230、PostgreSQL 约 200、SQLite 约 100 个），Mongo 按集合 / 游标 / db 方法与构造函数，Redis 按命令参数语法；ES 不提供。
- 补全（`render.Complete`）：核心传入的 `schema` 格式——关系库为补全快照原样 `{"tables": {"表": ["列", …]}}`；Mongo `{"tables" 或 "collections": {"集合": ["字段", "a.b", …]}}`；ES `{"tables" 或 "indices": {"索引": ["字段", …]}, "aliases": ["别名", …]}`；Redis `{"keys": ["样例键", …], "prefixes": ["user:", …]}`。字段缺失或类型不对一律当空。返回项已过滤（先前缀匹配、再子串匹配，大小写不敏感，最多 200 项）并排好序（匹配程度 → 上下文类别 → 大小写也吻合的优先 → 原顺序；`sort` 为 0..n-1，界面继续输入时按它保持顺序）；关键字一律大写；需要引号的名字在 `insert` 里已加好（MySQL 反引号，PostgreSQL / SQLite 双引号，保留字也加），在引号里补全时替换范围从开引号算起；字符串与注释里不补全。`kind` 取值：alias、table、column、keyword、function、type、collection、field、operator、method、command、key、path、index、value。`explicit=false` 时光标不在词上不给结果；`render.Complete` 总是按 explicit=true 给（界面只在输入标识符字符、点号或手动触发时请求）。
- `lang.classify`：界面在 workspace_run_sql 执行前、生产库危险语句确认时用（真正的只读保证仍在服务端）。逐条语句直接调用服务端注册的语言分类器（`sqlclass.ClassifyLang`：MySQL、SQLite、PostgreSQL 在 internal/sqlclass，MongoDB、Redis、Elasticsearch 由各驱动注册），与服务端执行前的判断、网页版各驱动的 danger 规则是同一套，引擎不另维护规则。`kind` 为 read / dml / ddl / admin / tx / session / call / other（分类器没有注册的语言为 other，按写处理）；`keyword` 为主命令（大写，ES 为「方法 接口」如 `DELETE _DATA_STREAM`）；`read_only` 为只读会话里允许执行；`dangerous` 为需要二次确认（分类器给出危险、必须确认或一律禁止的都算），`confirm` 为任何 AI 档位都必须逐条确认（删库、删索引、FLUSHALL 等），`forbidden` 为 Lemi 一律不执行（服务端会拒绝）；`reason` 是原因（禁止 > 危险 > 必须确认），按 `lang` 参数（zh-CN / en，缺省取 `render.SetLang`）给出：分类器的原因是中文，英文由引擎的对照表翻译（测试会扫描分类器源码，服务端新加的原因没有英文时测试失败）；`tables` 为引用的表 / 集合 / 键 / 索引，`tables_complete` 为是否解析完整。

### 8.9 表格工具

| 方法 | 参数 | 返回 |
|---|---|---|
| `grid.copy` | `{format, columns, rows, table?, db?, language?, dialect?, key?, key_rows?, key_columns?}` | `{text}`。`format`：tsv / csv / json / insert / update / markdown / where（spec §9.1） |
| `grid.parse_paste` | `{text}` | `{rows: [[...]]}`：识别 Excel/表格软件复制出的 TSV（含引号包裹的多行单元格）、CSV |
| `grid.cell_text` | `{value, kind}` | `{text, display, style}`：把编码后的单元格（spec §8.5 与 docs/drivers.md 的扩展类型）转成编辑文本与显示文本 |
| `grid.parse_value` | `{text, kind, nullable, orig?}` | `{value}` 或 `e`：编辑完成时把文本转成提交用的值（十六进制 → 二进制、空串与 NULL 区分、JSON 校验） |
| `grid.changeset` | `{db, table, key, columns, edits}` | `{db, table, key, dry_run: false, changes: [...]}`：spec §9.2 的请求体（三端的编辑状态只记录 `edits`，提交格式由核心统一生成） |

补充约定（规则与网页版 lemi-console/src/modules/grid/model.ts、ValueEditor.vue、src/lib/sql.ts 逐字一致）：

- 单元格值一律是服务端的编码（spec §8.5、docs/drivers.md §4）：数字字符串、null、`$bin`、`$trunc`、`$json`、`$ext`、`$none`，另有编辑中的 `{"$default": true}`（写默认值）与 `{"$hex": "…"}`。参数里的 JSON 数值保留原文，不丢精度。
- `grid.copy`：`columns` 是结果列对象（name、type、kind、origin、table…，列名用 origin 优先）；`rows` 每行只含这些列的值。`language` 为连接的查询语言，给了就以它为准决定 insert / update / where 的标识符引号与字面量（`sql:mysql` 反引号、字符串转义反斜杠；`sql:sqlite` / `sql:postgres` 双引号、只双写单引号；二进制 MySQL `0x…`、SQLite `X'…'`、PostgreSQL `'\x…'::bytea`）；非 SQL 语言（mongo / redis / es）不能复制为这三种格式（`bad_request`）。没给 `language` 时看 `dialect`（mysql 缺省 / sqlite / postgres，也接受 `sql:*`）。数值类列且是数字文本时不加引号。`db` 不参与生成（与网页版一致，只写表名；没给 `table` 时写 `table_name`）。UPDATE / WHERE 的条件：`key` 为键列名，`key_rows` 为每行的原始键值（与 rows 一一对应）；没给 `key_rows` 时若键列在 columns 里就从 rows 取；都没有时写 `/* 条件 */`。UPDATE 条件里的键值按键列的种类写字面量（数值键不加引号）：`key_columns`（与 `key` 一一对应的列描述，至少带 kind）优先，其次 columns 里的同名列，都没有按字符串；网页版同一规则。
- `grid.parse_paste`：按网页版 parseTSV（引号包住的多行单元格、`""` 转义、去掉末尾多余空行）；引号外没有制表符、有逗号且多数行的逗号数一致时按 CSV（RFC 4180）解析。
- `grid.cell_text`：`text` 是编辑用文本（NULL 为空串、二进制为 0x 大写十六进制、`$trunc` 取已有部分、`$json` 为两空格缩进的 JSON、`$ext` 为 `v`）；`display` 是单行显示文本（换行变 ↵、二进制显示前 16 字节与长度、截断加 …、超过 300 字截断；`$ext` 按类型：`ObjectId('…')`、`UUID('…')`、`Timestamp(…)`、`Binary(…)`、`Code(…)`、MinKey/MaxKey，日期与数值直接显示 `v`）；`style`：`null`（NULL，灰色斜体）、`special`（二进制、DEFAULT、`$ext`、`$json` 等非普通文本，紫色）、`none`（`$none`，文档里没有这个字段，显示为空）、空串（普通）。
- `grid.parse_value`：binary 类列（或 `orig` 是 `$bin` / `$hex`）把十六进制（可带 0x 与空白）转成 `{"$bin", "len"}`，非法报错；json 类列校验并压缩（保留数值原文），空文本为空串；数值类列（int / decimal / float / bit / year / bool）空文本在 `nullable` 时为 null、否则报错，非数字文本报错，bool 另接受 true/false；`orig` 是 `$ext` 时按类型校验并包回 `{"$ext": 类型, "v": 规范化文本}`（ObjectId 24 位十六进制，Date 转 UTC 的 `…Z`，Int32/Int64 整数及范围，Double/Decimal128 数字，UUID 格式）；`orig` 是 `$json` 或 kind 为 document / object 时按 JSON 解析成 `{"$json": 值}`；其余原样返回文本（空文本就是空串，与 NULL 区分；置 NULL 由界面的「置为 NULL」直接给 null）。
- `grid.changeset` 的 `edits`（三端都用第一种写法，也接受第二种）：
  - `{"op": "update", "row": [原始行], "set": {"<列序号>": 新值, …}}`（或 `"orig"` + `"set": [[列序号, 新值], …]`）
  - `{"op": "insert", "values": {"<列序号>": 值, …}}`（没写的列不写，用默认值；或 `"values": [每列的值]`，`{"$default": true}` 表示不写该列）
  - `{"op": "delete", "row": [原始行]}`（或 `"orig"`）
  
  输出先全部 update（按给定顺序）、再 insert、再 delete（与网页版 buildChanges 一致，delete 不按行号重排）；update 的 `key` 取原始行里键列的值，`set` / `old` 只含改了的列；没有 origin 也没有 table 的列（表达式列）跳过（所有列都没有来源信息时——例如文档结果——按列名照常生成）；新值与原值相同的跳过；一行没有可改的列就不出这条；同一行既改又删时只删。键列不在 columns 里、有 update/delete 却没有键列时报 `bad_request`。

### 8.10 报告导出

| 方法 | 参数 | 返回 |
|---|---|---|
| `render.report_html` | `{report, theme, lang?}` | `{html}`：单文件 HTML（图表与图为内嵌 SVG、结果表为 HTML 表格），与网页版导出一致；界面用 `file.write_text` 保存 |

PDF 由界面调用系统打印（打印到 PDF）输出原生渲染的报告视图。

- `report` 是 `GET /reports/{id}` 返回的 `report` 对象（也接受带 `{"report": …}` 外层的整个响应，或公开链接接口的 report）：用 title、body、snapshot、updated_at。
- 与网页版 export.ts 一致：正文 Markdown（HTML 当文字）；` ```lemi-chart ``` ` 按快照画成 760×380 的内嵌 SVG（3D 图也是 SVG），下方说明为引用块的说明或图表标题；` ```lemi-diagram ``` ` 与 ` ```mermaid ``` ` 为内嵌 SVG；` ```lemi-table ``` ` 为 HTML 表格（单元格文字同网页版 cellText），截断时加「只列出前 N 行」；引用不到的显示「图表缺失 / 表格缺失 / 图缺失」。不带任何脚本；多张 SVG 的 id 加前缀互不冲突。
- `lang`（zh-CN 缺省 / en）决定这几句提示与 `<html lang>`；`theme` 为 dark 时页面与图都用深色。更新时间按本机时区显示为 `2006-01-02 15:04:05`。

### 8.11 执行计划

| 方法 | 参数 | 返回 |
|---|---|---|
| `explain.parse` | `{language, format, plan}` | `{nodes: [{id, parent, depth, kind, label, access?, detail?, cost?, rows?, actual_rows?, time_ms?, warning?, warnings?, stats?}], raw}` |

- 把 `POST /sessions/{sid}/explain` 的结果统一成计划树，规则对齐网页版 lemi-console/src/lib/explain.ts 与 components/code/ExplainTree.vue。`plan` 可以直接传该接口返回的 `result`（`{columns, rows}`），也可以传计划 JSON 文本、已解析的 JSON 或 SQLite 的行数组；`format` 为该接口返回的 json / table（缺省按内容判断）。
- 支持：MySQL / MariaDB `EXPLAIN FORMAT=JSON`（含 MySQL 8.3 起 `explain_json_format_version=2` 与 EXPLAIN ANALYZE、MariaDB ANALYZE FORMAT=JSON 的实际行数与耗时）、MySQL 传统表格 EXPLAIN、SQLite `EXPLAIN QUERY PLAN`（id、parent、notused、detail）、PostgreSQL `EXPLAIN (FORMAT JSON)`（含 ANALYZE）。
- 节点按深度优先先序排列，`id` 从 1 起，`parent` 为父节点 id（根为 0），`depth` 为层级。`label`：MySQL 为表名、「SELECT #n」或操作名（ORDER BY、GROUP BY、DISTINCT、NESTED LOOP、UNION …）；SQLite 为 detail 原文；PostgreSQL 同其文本格式（`Hash Left Join`、`Seq Scan on public.orders o`、`Index Scan on users u using users_pkey`）。`detail` 为附加条件（MySQL attached_condition；PostgreSQL 的 Index Cond、Filter、Hash Cond 等，多条换行）。`cost`、`rows`（估算）、`actual_rows`、`time_ms`（ANALYZE 时有；PostgreSQL 为每次循环的值乘以 loops）是数值，没有时省略。
- `warnings`：`full_scan`（全表扫描）、`full_index`（全索引扫描）、`temporary`（临时表）、`filesort`（文件排序 / 磁盘排序）、`misestimate`（估算与实际行数相差 10 倍以上），`warning` 为其中第一个；文案键 `explain.warn.<值>`。`stats` 为按显示顺序的 `[键, 值]`，文案键 `explain.stat.<键>`（没有该键时直接显示键名）：key、possible_keys、ref、rows、filtered、cost、using_index、message，PostgreSQL 另有 width、loops、removed、sort_key、group_key、sort_method、relationship、workers、planning_ms、execution_ms，MySQL 传统表格另有 select（id 与 select_type），MySQL json 第 2 版另有 table。
- `raw` 是原始内容（JSON 美化，或表格每行用两个空格连接，NULL 显示为 NULL），界面「原始」视图用。认不出的计划返回空 `nodes`，不报错。

### 8.12 自测样例

| 方法 | 参数 | 返回 |
|---|---|---|
| `selftest.samples` | `{}` | `{charts: [{title, chart}], mermaid: [{title, code}], markdown: "…", erd: [{title, request}]}` |

- 三端 `--selftest`（§10）用同一套样例出图：`charts` 覆盖 §8.5 的 19 种类型（另有环形、玫瑰、双轴、dataset + encode，以及监控曲线（字节）、健康检查延迟曲线（毫秒）、使用率（百分比）、数值格式（紧凑数与模板）四个带 `lemi_format` 与按坐标轴提示的样例），`chart` 结构同 `GET /charts/{id}` 的 chart 对象，直接传给 `render.chart`；`mermaid` 覆盖七种图；`markdown` 覆盖全部块与行内元素（含代码块、mermaid、lemi 引用块）；`erd` 是一份 `render.erd` 的请求。样例就是核心金样测试的输入（`internal/render/*/testdata`），改样例即改金样。

## 9. 三端界面

### 9.1 技术栈与最低系统

| | macOS | Windows | Linux |
|---|---|---|---|
| 语言 / 框架 | Swift 6 + AppKit（不用 SwiftUI 做主界面） | C# 12 + WPF，.NET Framework 4.8，界面全部用代码构建（不含需要编译的 XAML，macOS 上的 .NET SDK 也能编译检查） | Rust + gtk4-rs，SQL 编辑器用 GtkSourceView 5 |
| 工程 | `lemi-desktop/macos`（SwiftPM） | `lemi-desktop/windows`（`Lemi.csproj`） | `lemi-desktop/linux`（Cargo） |
| 最低系统 | macOS 12 | Windows 10 1809（x64、ARM64） | GTK 4.6 起（Ubuntu 22.04、Debian 12、Fedora 36 起） |
| 架构 | arm64 + x86_64 通用二进制 | AnyCPU（x64 与 ARM64 原生运行），核心分 x64 / arm64 | x86_64、aarch64 |
| 第三方库 | 无 | AvalonEdit（SQL 编辑器，MIT） | gtk4、sourceview5、zbus（托盘 StatusNotifierItem）、serde_json |
| 托盘 / 菜单栏 | NSStatusItem | WinForms NotifyIcon | StatusNotifierItem（D-Bus）；桌面不支持托盘时隐藏该选项 |

### 9.2 主窗口布局（与网页版电脑布局一致）

- 左侧：服务器 → 工作空间 → 连接 → 对象树（懒加载，搜索过滤，右键菜单，拖动排序与改文件夹，状态点显示健康检查结果）。顶部切换「连接」「备份」「健康」「定时任务」「报告」等活动栏（同网页版 RailItem）。
- 中间：多标签主工作区（可拖动排序，右键关闭/关闭其他/全部关闭，有改动的标签显示圆点，AI 打开的标签带 AI 标记，生产连接的标签与工作区红色边框）。标签类型：控制台、表格、表结构设计、DDL、ER 图、监控、数据库账号、报告、Redis 键、文档集合等（docs/drivers.md）。
- 右侧：AI 智能体面板（可收起、拖宽，挤压主区）。
- 底部：控制台的结果区（可拖高，多结果标签）。
- 窗口标题显示当前服务器 / 连接 / 库；状态栏显示服务器状态、对外服务状态、正在运行的任务。
- 设置是独立窗口（macOS 偏好设置窗口、Windows/Linux 设置对话框），页面与网页版设置一一对应，另加客户端自己的页（§9.6）。

### 9.3 功能清单（必须与网页版逐项一致）

以 lemi-console 的模块为准，三端都要实现（实现时打开对应 Vue 文件对照，接口与行为照搬，界面用原生控件重新设计）：

| 模块 | 网页版位置 | 要点 |
|---|---|---|
| 登录与账号 | `views/auth/*` | 远程服务器登录、两步验证、绑定两步验证（核心给二维码位图）、改密码、恢复码；本机免登录 |
| 对象树与连接 | `modules/explorer/*` | 连接表单按驱动 `Info.form` 通用渲染（含 SSH 隧道、代理、TLS、证书上传、SQLite 文件上传/白名单目录）、测试连接、主机指纹确认、文件夹、颜色、环境标签、只读、AI 档位与白名单、成员收紧 |
| 控制台 | `modules/console/*` | 语法着色、补全、格式化、执行全部/当前/选中、多结果标签、取消、手动事务（提交/回滚、未提交圆点）、EXPLAIN 树、历史与收藏、打开/保存 .sql 文件、运行 SQL 文件 |
| 表格 | `modules/table/*`、`modules/grid/*` | spec §9.1 全部交互：虚拟滚动（10 万行流畅）、单元格选择与框选、Ctrl/Cmd 多选、键盘移动、直接输入编辑、复制多种格式、从 Excel 粘贴、置 NULL/默认值、撤销、改动着色、提交前看 SQL、值面板（文本/JSON/十六进制/图片/日期）、外键跳转、排序、隐藏/冻结列、转置、WHERE/ORDER BY 输入框带补全、分页、精确计数、导出 |
| 表结构设计器 | `modules/designer/*` | 列、索引、外键、表选项、差异预览后执行 |
| DDL | `modules/ddl/*` | 查看与复制 |
| ER 图 | `modules/erd/*` | 原生交互（§8.6） |
| 导入导出 | `modules/dataio/*` | 结果/整表导出多种格式、CSV/TSV/Excel 导入向导、整库导出导入 SQL（自研导出器）、运行 SQL 文件 |
| 监控 | `modules/monitor/*` | 进程列表、状态曲线（原生绘制）、变量、表大小、慢查询 |
| 数据库账号 | `modules/dbusers/*` | 账号、授权、一键只读账号 |
| 备份 | `modules/backup/*` | 计划、运行记录（实时进度）、存储目标（按 kinds 通用表单、SFTP 指纹、百度网盘扫码）、下载（经 `file.download`）、还原向导、校验、mysqldump 等工具页 |
| 健康检查 | `modules/health/*` | 色块时间线、延迟曲线、可用率、设置 |
| 通知 | `modules/notify/*` | 渠道、事件订阅、测试、发送记录、系统邮件 |
| AI 智能体 | `modules/agent/*`、`workspace-tools/*` | 会话列表、流式消息（Markdown 原生渲染）、思考、工具卡片、图表/Mermaid/结果表引用块、审批与提问卡片、待办、插话、停止、用量圆环、模型与思考档位、计划模式、续传、四个浏览器端工具 |
| 报告 | `modules/reports/*` | 编辑（Markdown 文本 + 预览）、引用块、公开链接、导出 HTML（核心生成，图表为内嵌 SVG）/ PDF（系统打印到 PDF）/ Markdown |
| 定时任务 | `modules/agent-tasks/*` | 计划编辑、运行记录与完整对话 |
| 设置 | `modules/settings/*`、`modules/agent/settings/*` | 个人资料、安全（改密码、两步验证、登录设备）、工作空间与成员、实例管理（用户、系统设置、网络策略、审计检索与导出、模型供应商、在线升级）、MCP 与访问令牌、空间 AI 设置、存储目标 |
| 新数据库 | docs/drivers.md | PostgreSQL、MongoDB、Redis、Elasticsearch 各自的控制台语言、文档/键视图、结构管理 |

### 9.4 交互规范

- 快捷键遵循各平台习惯（macOS 用 ⌘，Windows/Linux 用 Ctrl），与网页版对应：执行 ⌘/Ctrl+Enter、执行全部 ⌘/Ctrl+Shift+Enter、格式化 ⌘/Ctrl+Shift+F（Linux Ctrl+Alt+L 可选）、提交表格改动 ⌘/Ctrl+S、新控制台 ⌘/Ctrl+T、关闭标签 ⌘/Ctrl+W、查找 ⌘/Ctrl+F、AI 面板 ⌘/Ctrl+J、设置 ⌘,（macOS）/ Ctrl+,。
- macOS 有完整的系统菜单栏（Lemi、文件、编辑、视图、连接、窗口、帮助）；Windows/Linux 窗口内有菜单栏或汉堡菜单（Linux 用 GTK 标题栏 + 主菜单按钮）。
- 所有耗时操作异步，界面不卡顿；网络错误就地显示，不弹一连串对话框。
- 无障碍：控件有可访问名称；表格支持键盘全操作。
- 高分屏：所有原生绘制按屏幕缩放因子画清晰。
- 程序内缩放（同网页版 67%–200%）：调整界面字体与表格行高，`metrics` 随之更新。

### 9.5 关闭窗口的行为

设置项 `close_action`（客户端设置），选项与文案按平台区分：

| 平台 | 选项（文案键 `settings.close.*`） | 默认 |
|---|---|---|
| macOS | 「退出 Lemi」`quit`；「保留在程序坞」`dock`（macOS 惯例：关窗不退出，点程序坞图标重新打开）；「隐藏到菜单栏」`menubar`（关窗后程序坞图标消失，菜单栏保留 Lemi 图标） | 没开对外服务：`dock`；开了对外服务：首次关窗时询问 |
| Windows | 「退出 Lemi」`quit`；「最小化到系统托盘」`tray`（任务栏右下角通知区域保留图标） | 没开对外服务：`quit`；开了：首次询问 |
| Linux | 「退出 Lemi」`quit`；「最小化到系统托盘」`tray`（桌面不支持托盘时此项不可选，并说明原因） | 同 Windows |

- 首次在开着对外服务的情况下关窗时弹出询问（带「记住我的选择」），之后按设置执行；设置页可随时修改。
- 托盘/菜单栏图标菜单：显示主窗口、对外服务（开/关、复制访问地址）、正在运行的任务数、退出。
- 退出时若有未提交的表格改动、控制台未提交事务、正在运行的备份/智能体，先列出并确认。

### 9.6 客户端设置（`core.settings`）

`{lang, theme: "system"|"light"|"dark", zoom, editor: {font, font_size, tab_size, word_wrap, line_numbers}, grid: {font_size, row_height, page_size, null_text, date_format}, close_action, confirm_quit, restore_tabs, check_update, last_server, recent_files}`。按服务器 + 工作空间记住打开的标签与布局（`restore_tabs` 时启动恢复）。

实现细节（`core.settings.set` 传部分字段，返回合并后的完整设置）：

- 默认值：`lang: ""`（跟随系统）、`theme: "system"`、`zoom: 1`、`editor: {font: "", font_size: 13, tab_size: 2, word_wrap: false, line_numbers: true}`、`grid: {font_size: 13, row_height: 24, page_size: 500, null_text: "NULL", date_format: ""}`、`close_action: ""`（按平台默认，开着对外服务时首次关窗询问）、`confirm_quit: true`、`restore_tabs: true`、`check_update: true`、`last_server: "local"`、`recent_files: []`、`tabs: {}`、`layouts: {}`、`ui: {}`。
- 合并：对象逐字段合并，数组整体替换，值为 `null` 恢复默认。`tabs`（按「服务器/工作空间」存标签）、`layouts`（按「服务器/连接/库」存 ER 图布局等）、`ui`（各端自己的东西，例如窗口位置）是自由内容，只合并第一层（某个键为 null 时删掉它）。不认识的顶层键原样保存。整份设置不超过 4 MB。
- 校验（不通过回 `bad_request`，设置不变）：`lang` 为 `""` / `zh-CN` / `en`；`zoom` 取最接近的档位（0.67、0.75、0.8、0.9、1、1.1、1.25、1.5、1.75、2，同网页版）；`close_action` 按 hello 的 `ui`：macOS 为 `""` / `quit` / `dock` / `menubar`，Windows 与 Linux 为 `""` / `quit` / `tray`；`editor.font_size`、`grid.font_size` 6–72，`editor.tab_size` 1–16，`grid.row_height` 12–80，`grid.page_size` 1–100000；`recent_files` 最多保留 50 项。

### 9.7 外观

- 遵循各平台的视觉规范与系统强调色；深浅色跟随系统，可强制。
- 主题色是柠檬黄绿（与网页版品牌一致），只用于少量强调，不大面积铺色。
- 表格、编辑器、树都用紧凑行高（约 22–24 逻辑像素），信息密度对标 DataGrip。
- 生产连接：该连接的标签、工作区边框、控制台背景标红色（`prod_border`）。

## 10. 自测与验证

- 每个界面程序都带 `--selftest <输出目录>` 模式：用临时数据目录启动真实核心，建好示例 SQLite 库（核心方法 `selftest.seed`，内含多种类型的表、外键、视图、触发器、一个示例图表与报告），依次打开各主要页面（对象树、控制台带结果、表格带改动、设计器、ER 图、监控、备份、健康、AI 面板带一段回放的对话、报告、图表 19 种、Mermaid 7 种、设置各页、深色模式；图表、Mermaid、Markdown、ER 图的样例取 `selftest.samples`，§8.12），**离屏**渲染成 PNG 写到输出目录，并输出 `report.json`（每页是否成功、报错）。
  - macOS：窗口不显示在屏幕上（激活策略 `.prohibited`，窗口不 orderFront），用 `bitmapImageRepForCachingDisplay` 取图。
  - Windows：`RenderTargetBitmap`（CI 的 windows 运行器上跑）。
  - Linux：Docker 里用 Xvfb（或 `GDK_BACKEND=broadway`），`gtk::WidgetPaintable` + `GskRenderer::render_texture` 取图。
- macOS 自测另有两个环境变量（官网截图用）：`LEMI_SELFTEST_LANG=en` 出英文界面与英文示例数据，`LEMI_SELFTEST_DARK=1` 所有页面按深色外观取图。
- 自测绝不弹窗、不截取真实屏幕、不操控用户桌面；开发时不要把程序装进 /Applications、不要 `open` 启动给用户看。
- `selftest.seed {}` → `{workspace_id, connection_id, sqlite_file_id, db: "main", tables, views, triggers, result_id, chart_id, diagram_id, report_id, conversation_id, rows, provider_id, model_ref}`：在本机所有者的工作空间「本机」里：
  - 示例 SQLite 库（固定种子生成，每次一样，约 1.5 万行）：`categories`（自引用外键）、`customers`（TEXT / BOOLEAN / DECIMAL / DATE / DATETIME / JSON / BLOB、唯一键、NULL）、`products`（CHECK 约束）、`orders`（外键 ON DELETE CASCADE、两个索引，2500 行）、`order_items`（复合主键、WITHOUT ROWID）、`stock_log`、`app_settings`（WITHOUT ROWID 键值表）、`events_raw`（没有主键，按 rowid 编辑）；视图 `order_summary`、`monthly_revenue`；触发器 `order_items_stock`、`orders_touch`。经上传接口存进本机内核，建好连接「示例库」（环境 dev、AI 档位「读写·逐条确认」）。
  - 查询结果（各状态订单，`lemi-table` 引用）、ECharts 图表（月度收入，柱 + 折线双轴，可刷新）、Mermaid ER 图、报告（引用三者并有 Markdown 表格，保存时已做快照）。
  - 一段已结束的智能体对话（不调用模型，直接写进会话存储）：用户提问 → 思考 + 计划清单 → `run_query`（结果表卡片）→ `create_chart` → `create_diagram` → 总结（含 `lemi-table`、`lemi-chart`、`lemi-diagram` 引用块）；会话的计划清单、用量也有值。
  - 自测模型供应商：自定义供应商「自测模型（不会调用）」，地址 `https://llm.invalid`（保留域名，永远解析不到），手填一个模型 `lemi-selftest`、不自动拉取列表，列模型不联网；AI 面板因此显示模型而不是「未配置」。`model_ref` = `<provider_id>/lemi-selftest`；实例还没有默认模型时设为默认，回放对话的模型也是它。真用它发消息只会得到连不上的错误。
  - 每调用一次建一套新的数据（自测模型供应商已有时复用）；文案按当前界面语言。
- 核心的公共引擎有 Go 单元测试与「金样」测试：图表/Mermaid/ER 的场景输出转 SVG（`render.*_svg`）存成金样文件，改动时人工核对 PNG。

## 11. 构建、发布与仓库布局

### 11.1 仓库布局

```
lemi/
  lemi-service/                 内核与公共核心（Go）
    cmd/lemi/                   新增子命令 desktop
    internal/desktop/           RPC 服务、服务器代理、本机通道、文件操作、客户端设置、文案（strings/*.json）
    internal/render/            绘制指令、图表、Mermaid、ER、Markdown、语言服务、表格工具、图标转换
    internal/driver/postgres|mongodb|redis|elasticsearch/
  lemi-console/                 网页版
  lemi-desktop/
    macos/                      Swift / AppKit
    windows/                    C# / WPF
    linux/                      Rust / GTK4
    scripts/                    打包脚本（build-macos.sh、build-windows.ps1|sh、build-linux.sh）、图标生成
  docs/spec.md  docs/desktop.md  docs/drivers.md  docs/drivers/<驱动>.md
```

### 11.2 服务端改动（为客户端）

- `lemi desktop` 子命令与 `internal/desktop`。
- `web.Server` 提供进程内调用入口（带本机所有者身份，不走 Cookie/CSRF）与实时消息的进程内订阅（作为一个「浏览器连接」参与 `client_call` 分发）。
- 本机所有者用户（`local_owner` 标记，§5.1）。
- 登录请求的 `client` 字段与「客户端会话」（§6）：空闲 14 天、最长 30 天，登录设备列表显示客户端名称；其余安全规则不变（仍需两步验证、限速、锁定）。
- 落地位置：迁移 `store/migrations/002_desktop.sql`（`users.local_owner`、`sessions.client_*`）；`auth`（`CreateClientSession`、`NormalizeClient`、本机所有者的登录与会话规则）；`web`（`LocalHandler`、登录的 `client` 字段、`/me/sessions` 的 `client`、管理接口保护本机所有者、用户视图的 `local_owner`）；`realtime`（`Hub.Attach` 虚拟连接、`Hub.CloseNetwork`）；`app`（`app.Open` 的 `Options{Desktop, Log, LocalName}`、`Start` 与 `StartListener` 拆开供对外服务复用、本机内核不走服务器版的在线升级，客户端自己升级见 §11.4）；网页版 `SecurityPage.vue` 的登录设备显示。
- `client` 字段的校验：`kind` 只接受 `desktop`（其他值回 400，不带或为空即普通浏览器登录）；`name` 去掉控制字符、最长 64 字符；`platform` 只接受 `macos` / `windows` / `linux` 或空；`version` 最长 32 字符。这些信息只用于有效期与显示，不参与任何授权判断。

### 11.3 发布

- 推送 `v*` 标签时与服务器版一起发布：
  - `Lemi-<版本>-macos-universal.dmg`（Lemi 专用自签名证书签名，同服务器版 macOS 包）；
  - `Lemi-<版本>-windows-x64-setup.exe`、`Lemi-<版本>-windows-arm64-setup.exe`（Inno Setup，按用户安装、不需要管理员）与免安装版 `Lemi-<版本>-windows-x64-portable.zip`、`Lemi-<版本>-windows-arm64-portable.zip`；
  - `lemi_<版本>_amd64.deb`、`lemi_<版本>_arm64.deb`、`lemi-<版本>.x86_64.rpm`、`lemi-<版本>.aarch64.rpm`、`Lemi-<版本>-linux-x64-portable.tar.gz`、`Lemi-<版本>-linux-arm64-portable.tar.gz`。
  - 解压版带 `-portable`：同一个 Release 里服务器版的 `lemi-<版本>-windows-arm64.zip`、`lemi-<版本>-linux-arm64.tar.gz` 与它们只差大小写，在不区分大小写的文件系统（macOS、Windows）上会互相覆盖；服务器版的名字不能改（已安装的服务器在线升级按它找包）。
  - 预发布版本（`0.3.0-beta.1`）的 deb / rpm：包里的版本写成 `0.3.0~beta.1`（排在正式版之前），GitHub 会改写文件名里的 `~`，所以发布的文件名用 `.`：`lemi_0.3.0.beta.1_amd64.deb`、`lemi-0.3.0.beta.1.x86_64.rpm`（发布任务改名；`build-linux.sh` 本机出的仍是 `~`）。
- 这些文件都进 `SHA256SUMS`（与服务器版的包同一份清单）并由 `SHA256SUMS.sig` 签名。CI（`.github/workflows/build.yml` 的 `client-macos`、`client-windows`、`client-linux` 任务）在推 main、PR 时同样构建三端并跑自测，自测截图与 `report.json` 上传为构建产物，`report.json` 有失败项即失败（`lemi-desktop/scripts/check-selftest.sh`）；安装包的文件名与布局由 `lemi-desktop/scripts/check-client-packages.sh` 核对。客户端在线升级（设置 → 关于）：同时检查官网镜像与 GitHub 最新正式版，下载本平台安装包，校验签名与 SHA-256 后安装（macOS 替换 .app 后重启；Windows 运行安装程序静默升级；Linux 提示用包管理器或自动替换解压版），协议与流程见 §11.4。
- 安装包的布局（在线升级依赖）：DMG 卷里是 `Lemi.app`（另有「应用程序」的链接）；`.zip` 与 `.tar.gz` 里是一层同名目录（也可以没有），其中有界面程序（`Lemi.exe` / `Lemi`）与核心（`lemi-core.exe` / `lemi-core`），只放普通文件与目录（不放链接）。

### 11.4 客户端在线升级

| 方法 | 参数 | 返回 |
|---|---|---|
| `update.check` | `{refresh?}` | `{current, latest, newer, notes, url, published_at, asset, can_install, reason, action, install_kind, checked_at, error, downloaded}` |
| `update.download` | `{op?}` | `{path, version, size, sha256}`；进行中发 `file.progress`，可用 `cancel` 取消 |
| `update.apply` | `{path, pid?}` | `{action: "quit", version, helper}` 或 `{action: "manual", version, path, command, message}` |

- 版本来源同服务器版的在线升级（`internal/selfupdate`）：GitHub 版本列表里 `v*` 标签中版本号最大的正式版（草稿、预发布、`tools-*` 不算），同时查官网发布镜像 `https://product.lemonit.cn/lemi/releases/current.json`（启动器从 GitHub 同步，最新版本的文件到齐后才写），取版本号大的；一样新时用官网，官网的文件下载失败改从 GitHub 取同一个文件（有的用户只能访问其中一边），发布签名用编进程序的 Ed25519 公钥验证。不接受降级与同版本。
- `update.check`：
  - 返回字段：`current` 当前版本；`latest` 最新正式版（还没查到为空）；`newer` 是否比当前新；`notes`（发布说明，Markdown，可用 `md.parse` 显示）、`url`（发布页）、`published_at`（Unix 毫秒）；`asset: {name, size}` 本机该用的安装包（没有时为 null）；`can_install` 能否在线安装、不能时 `reason` 是原因（已是最新、没有本平台的包、缺签名清单、开发版、没有写权限等）；`action` 为 `restart`（自动替换后重新打开）或 `manual`（deb / rpm：下载校验后给出命令）；`checked_at` 上次联网查询（Unix 毫秒，0 为没查过）；`error` 上次查询失败的原因；`downloaded` 已下载并校验过的安装包路径（可以直接 `update.apply`）。
  - 联网规则：`refresh: true`（用户点「检查更新」）联网查询，距上次查询不到 1 分钟时直接用上次的结果，查询失败回 `update_failed`。不带 `refresh`（界面启动时、打开「关于」时的自动检查）：设置 `check_update` 关着时不联网，只回上次的结果；开着时上次查询超过 6 小时才再查，失败不报错（结果的 `error` 带原因）。
- 安装包与安装方式（`install_kind` 由界面在 `core.hello` 里报告；平台、架构、安装位置由核心判断：安装方式必须与系统相符，安装位置按核心程序所在的位置推出，§2.2）：

| install_kind | 安装包 | 安装办法 |
|---|---|---|
| `app_bundle` | `Lemi-<版本>-macos-universal.dmg` | 替换 Lemi.app 后重新打开 |
| `installer` | `Lemi-<版本>-windows-<x64\|arm64>-setup.exe` | 静默运行安装程序后重新打开 |
| `portable` | `Lemi-<版本>-windows-<x64\|arm64>-portable.zip` | 整个程序目录换成新版本后重新打开 |
| `tarball` | `Lemi-<版本>-linux-<x64\|arm64>-portable.tar.gz` | 整个程序目录换成新版本后重新打开 |
| `deb` / `rpm` | `lemi_<版本>_<amd64\|arm64>.deb` / `lemi-<版本>.<x86_64\|aarch64>.rpm` | 下载校验后给出包管理器命令（`action: manual`） |

- `update.download`：先下载 `SHA256SUMS` 与 `SHA256SUMS.sig` 验签，清单里必须有这个安装包；再下载安装包到 `<数据目录>/update/`、边下边算 SHA-256，与清单一致才保留（写 `verified.json` 记下版本与哈希）。签名无效、清单里没有、哈希不一致都回 `update_bad_signature` 并删掉文件；取消、网络失败不留半截文件。同一个包已经下载并校验过时直接返回。只接受 HTTPS 下载地址。
- `update.apply`（只在用户点「安装并重启」时调用，核心从不自己调用）：
  - 只接受 `update.download` 下载的那个文件（`path` 必须一致），再算一遍 SHA-256，并再次检查版本更新、安装方式与安装包对得上。
  - deb / rpm：回 `{action: "manual", command, message}`，`command` 用这台电脑上有的包管理器安装刚下载的包（例如 `sudo apt install '<路径>'`、`sudo dnf install '<路径>'`），界面显示命令与「复制命令」按钮，不退出。
  - 其他：核心把自己拷到 `<数据目录>/update/helper-*/` 作为替换程序（Windows 上运行中的 `lemi-core.exe` 不能被覆盖），以独立进程启动 `lemi-core desktop-update --data … --kind … --package … --sha256 … --version … --target … --wait-pid <界面> --wait-pid <核心> --relaunch …`（Unix 新会话、Windows 脱离控制台与作业对象），回 `{action: "quit", helper: [命令行]}`。替换程序已由核心启动，`helper` 只用于诊断，界面不要再启动它（同一时间只会有一个替换程序运行，多启动的会直接退出）。界面收到后立即退出（不再弹「确认退出」，确认要在调用 `update.apply` 之前做），核心随之正常退出。`pid` 是界面进程号，不传时用核心的父进程。
- 替换程序（`lemi-core desktop-update`，日志 `<数据目录>/logs/update.log`）：等界面与核心进程退出（最多 10 分钟，超时则不安装也不重新打开）→ 再核对安装包的 SHA-256、拒绝降级与同版本 → 按安装方式安装 → 写结果到 `<数据目录>/update/last.json` → 重新打开 Lemi（成功是新版本，失败是原来的版本）→ 删掉自己。
  - macOS：`hdiutil attach -nobrowse -readonly` 挂到临时目录（不出现在 Finder 与桌面）→ `ditto` 拷出 `Lemi.app` 到当前 .app 同一卷上的临时目录 → `codesign --verify --deep --strict -R=<当前 .app 的签名要求>`：签名完整且与当前程序是同一签名身份（正式版是「标识符 + 证书」，所以必须由同一张证书签名；临时签名的开发版只有一模一样的程序才满足，等于不能升级），先验签名再运行里面的任何程序 → 运行新核心的 `version` 确认能运行、版本对得上 → `renamex_np(RENAME_SWAP)` 与当前 .app 原子交换（文件系统不支持时先移开再放入，失败改回）→ 卸载 DMG → `open` 重新打开。
  - Windows 安装程序：`setup.exe /VERYSILENT /SUPPRESSMSGBOXES /NORESTART /CLOSEAPPLICATIONS /SP- /LOG=<数据目录>\logs\update-setup.log`，退出码 0 才算成功，然后启动 `Lemi.exe`。
  - 解压版（`portable` / `tarball`）：解压到程序目录旁边的临时目录（只接受普通文件与目录，拒绝链接、绝对路径与 `..`），检查界面程序与核心都在、运行新核心的 `version`，然后整目录交换（Linux 用 `renameat2(RENAME_EXCHANGE)`，其他先移开再放入，失败改回）。
  - 任何一步失败都保留原来的程序；`last.json` 记下原因，核心下次启动时在 `core.hello` 里带回 `update_error`；成功带回 `updated`。失败时安装包留着，可以直接重试。
- 核心启动时清理 `update/`：读走 `last.json`，删掉用过的替换程序、没下完的文件、不比当前新的安装包。
- 界面要做的事（设置 → 关于，三端一致）：
  - 显示当前版本；`check_update` 开着时，启动后与打开「关于」时调 `update.check {}`；「检查更新」按钮调 `update.check {refresh: true}`（`update_failed` 显示「检查更新失败：原因」）。
  - 有新版本（`newer`）时显示版本号、发布时间、更新内容（`notes`）与「在浏览器中查看」（`url`）；`can_install` 为 false 时显示 `reason`，只给「在浏览器中查看」。
  - 「下载」：`update.download {op}`，用 `file.progress` 显示进度，可取消；`update_bad_signature` 显示醒目的校验失败提示。`downloaded` 不为空时跳过下载。
  - 下载好后：`action` 为 `restart` 时显示「安装并重启」，点了先做退出前的确认（未保存的脚本等），再调 `update.apply {path, pid}`，收到 `quit` 立即退出；为 `manual` 时调 `update.apply` 后显示命令、「复制命令」。
  - `core.hello` 带 `updated` 时提示「已更新到 x」，带 `update_error` 时提示「上次更新没有完成：原因」。
  - 文案用 `client.update.*`（desktop.<lang>.json）。
- 已知限制：macOS 13 起「隐私与安全性 → App 管理」可能拦下替换程序改动「应用程序」里的 Lemi.app（没有 Team ID 的自签名证书是否算同一开发者要真机确认），被拦时更新失败、原程序不动，`update_error` 带原因；签名证书换了以后签名要求不再满足，需要手动更新一次；从下载位置或 DMG 里直接运行时（macOS 隔离）不能在线升级，`reason` 提示先拖进「应用程序」。

## 12. 分期

- 第一轮：核心 `desktop` 与 RPC、本机通道、远程登录；公共引擎全部；三端主框架（服务器/对象树、标签、控制台、表格编辑、设计器、DDL、ER 图、导入导出、设置、AI 面板、图表与 Mermaid 原生绘制）。
- 第二轮：备份、健康、通知、监控、账号、报告、定时任务、托盘/菜单栏、在线升级、自测全覆盖；四种新数据库的专属视图（Redis 键视图、文档 JSON 视图、ES 映射、PG 模式层级）。
- 第三轮：打包发布流水线、三端联调与细节打磨。
