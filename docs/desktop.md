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
  logs/                核心日志
  desktop.lock         单实例锁
```

单实例：同一用户只允许一个界面实例；第二次启动时把参数（例如打开的 .sqlite 文件）交给已运行的实例并激活它的窗口（macOS 由系统保证；Windows 用命名互斥量 + 命名管道；Linux 用 GApplication 的 D-Bus 单实例）。

## 3. 服务器模型

- 「服务器」是对象树的最上一级。固定的第一个是 **本机**（id `local`），其余是用户添加的远程 Lemi 服务器（id 为核心生成的 ULID）。
- 每台服务器下面按 spec 的模型展开：工作空间 → 连接（可按文件夹分组）→ 库/模式 → 对象。本机内核默认只有一个工作空间「本机」，用户仍可新建多个空间（例如开了对外服务后给同事用）。
- 界面打开的每个标签都带 `server` 字段；同时可以开着本机和多台服务器的标签。所有 REST 调用都写成「对某台服务器发请求」（§4.5 `api`），本机与远程在界面代码里没有区别。
- 服务器状态：`connecting`、`connected`、`auth_required`（需要登录 / 会话过期）、`offline`（网络断开，自动重连中）、`error`（证书不受信、版本不兼容等，附原因）。本机永远是 `connected`（核心起不来时整个客户端不可用）。
- 版本兼容：远程服务器的版本取自 `/api/v1/bootstrap`。核心声明自己能对接的最低服务器版本（`MinServerVersion`）；更低时状态为 `error`，提示升级服务器。服务器比客户端新时照常连接，界面遇到不认识的字段忽略即可。

## 4. RPC 协议

### 4.1 帧

- 标准输入/输出上，一行一条 UTF-8 JSON（紧凑编码，不含原始换行），即 NDJSON。单条消息不设上限（结果集按页传，单条一般几十 KB 到几 MB）。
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
- 错误码沿用服务端（spec §18），核心自己的错误码：`core_not_ready`、`server_unknown`、`server_offline`、`auth_required`、`tls_untrusted`、`version_unsupported`、`bad_request`、`canceled`、`io_error`。

### 4.2 线程约定

- 核心对每个请求起 goroutine 处理，响应与事件写出时加锁，保证一行完整。
- 界面在后台线程读核心输出，解析后切回主线程派发；请求接口一律异步（Swift async/await、C# Task、Rust 回调 + glib MainContext）。

### 4.3 握手与基础方法

| 方法 | 参数 | 返回 |
|---|---|---|
| `core.hello` | `{ui: "macos"\|"windows"\|"linux", ui_version, os_version, lang, theme: "light"\|"dark", metrics}` | `{version, protocol: 1, data_dir, servers, settings, strings_hash}` |
| `core.strings` | `{lang}` | `{lang, strings: {键: 文本}}`（§8.1） |
| `core.icons` | `{}` | `{icons: {名: Icon}}`（§8.2） |
| `core.palette` | `{theme}` | 颜色表（§8.3） |
| `core.settings.get` / `core.settings.set` | `{}` / 部分字段 | 客户端设置（§9.6） |
| `core.set_theme` | `{theme, metrics?}` | `{}`（系统切换深浅色、字体大小变了时调用；之后的绘制指令按新主题出） |
| `core.shutdown` | `{}` | `{}`，随后核心退出 |
| `core.logs` | `{tail}` | 最近日志（「关于 → 诊断」用） |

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
| `servers.reconnect` | `{id}` | 立即重连 |

`Server`：

```json
{"id": "local", "kind": "local", "name": "本机", "url": "", "color": "",
 "state": "connected", "error": "", "version": "0.2.0",
 "user": {"id": "...", "username": "local", "display_name": "本机", "is_admin": true},
 "bootstrap": { /* 该服务器 /api/v1/bootstrap 的完整内容 */ },
 "service": {"enabled": false, "listen": "", "urls": []}}
```

`QR`：`{"size": 33, "bits": "<base64，按行从左到右、从上到下每格一位，1 为黑>"}`，三端照位图画，不需要二维码库。

### 4.5 调用服务端接口

| 方法 | 参数 | 返回 |
|---|---|---|
| `api` | `{server, method, path, query?, body?, headers?, timeout_ms?}` | `{status, body, headers?}` |

- `path` 是 `/api/v1/...` 的完整路径（也可以是 `/api/public/...`）。`body` 是 JSON 值，核心编码后发送。响应体是 JSON 时 `body` 为解析后的值，否则为 `{"$text": "..."}`。
- HTTP 状态 ≥ 400 时以 `e` 返回：`code` / `message` 取服务端错误体，`status` 为 HTTP 状态，`extra` 为错误体里的附加字段（例如 `restore_confirm_required` 的预检结果）。
- 本机：核心直接调用内核的 HTTP 处理器，身份是本机所有者（§5.1），不经网络、不走 Cookie 与 CSRF。
- 远程：核心带会话 Cookie、`X-Lemi-CSRF`、`Origin: <服务器地址>`、`User-Agent: Lemi-Desktop/<版本> (<系统>)` 请求；收到 401 时把服务器状态改为 `auth_required` 并发事件。
- 界面里每一个功能都直接照网页版（lemi-console）对同一个接口的用法调用 `api`：页面怎么调接口、字段含义，以 lemi-console 源码与 spec 为准。

### 4.6 实时事件

| 事件 | 内容 |
|---|---|
| `server.state` | `{server, state, error?, user?}` |
| `server.event` | `{server, t, d}`：服务器 WebSocket 上的每条消息原样转发（`health`、`backup_progress`、`run_event`、`client_call`、`notice` 等，spec §18） |
| `file.progress` | `{op, done, total}`（§7） |
| `service.state` | `{enabled, listen, urls, error?}`（§5.2） |
| `core.log` | `{level, text}`（只在界面打开诊断面板时发，见 `core.logs`） |

- 核心对每台已登录的服务器保持一条 WebSocket（本机是进程内订阅），断开后 1、2、4…最长 30 秒退避重连，重连成功发 `server.state`。
- 浏览器端工具：服务器发来的 `client_call`（spec §16.5、§24.6）经 `server.event` 交给界面执行，界面执行完调用 `client_result {server, id, result? , error?}` 回传。界面实现与网页版相同的四个 `workspace_*` 工具（打开表格、在控制台执行、改视图、读视图），语义与字段完全照 spec §16.5.1。
- 智能体运行事件断线续传：核心发现 WebSocket 重连后，对界面登记关注的运行（`agent.watch {server, run_id, after}`）用 `GET /agent/runs/{id}/events?after=` 补发漏掉的事件，再回到实时推送；界面只看到连续的 `run_event`。

### 4.7 方法总表

除 §4.3–§4.6 外：§5（本机内核与对外服务）、§7（文件）、§8（公共引擎）。所有方法名用小写与点号；参数与返回字段用 snake_case。

## 5. 本机内核与对外服务

### 5.1 本机所有者（免登录）

- 本机内核首次启动时自动创建实例管理员 **本机所有者**（用户名 `local`，显示名「本机」/「This computer」），标记 `local_owner`：随机密码、不能经网络登录（登录接口对它一律回「用户名或密码错误」）、不要求两步验证、不出现在可删除用户里。同时创建工作空间「本机」，所有者为它。
- 界面经进程内通道调用时，内核把请求身份设为本机所有者（会话阶段 = 已完成，免 CSRF）。审计照常记录，来源 IP 记为 `local`。
- 本机内核不打印初始化令牌、不出初始化页。

### 5.2 对外服务

| 方法 | 参数 | 返回 |
|---|---|---|
| `service.get` | `{}` | `{enabled, listen, public_url, tls_mode, urls, admin_exists, error?}` |
| `service.set` | `{enabled, listen?, public_url?, tls_mode?, tls_cert?, tls_key?, acme_domains?, acme_email?}` | 同上；打开时立即在 `listen`（默认 `0.0.0.0:7700`）上启动完整的 Web 服务（网页版界面 + API + MCP），关闭时停止监听（已建立的会话失效） |
| `service.create_admin` | `{username, password, email?}` | 打开对外服务前，若除本机所有者外还没有任何可经网络登录的实例管理员，界面先要求建一个（首次网页登录时按 spec §5.1 强制绑定两步验证） |

- 对外服务与 `lemi serve` 完全一致：同一套安全策略（spec §5）、同一个数据目录（`kernel/`）。本机界面与外部访问看到的是同一份数据。
- 设置持久化在本机内核的系统设置里；客户端下次启动时按设置自动打开。
- 打开对外服务时，关闭窗口的行为按 §9.5 处理。

## 6. 远程服务器登录

- 登录走服务端现有流程（`/api/v1/auth/login` → 两步验证 → 必要时绑定两步验证 / 改密码），核心模拟浏览器：保存 `lemi_session` Cookie 与 CSRF 令牌（bootstrap 里给出），请求带 `Origin` 为服务器地址。
- 客户端登录时请求体加 `client: {kind: "desktop", name: "<主机名>", platform: "macos|windows|linux", version}`。服务端据此建「客户端会话」：空闲 14 天失效、最长 30 天；在「设置 → 登录设备」里显示为「Lemi 客户端 · <主机名>」，可以踢掉（服务端改动，§11.2）。
- 会话令牌加密存进 `secrets.db`。客户端重启后用它恢复登录；失效时状态变为 `auth_required`，界面弹登录框（用户名预填）。
- 远程的「对外服务」「本机所有者」概念不适用；远程服务器上的权限完全由服务端决定（工作空间角色、连接收紧、AI 档位）。

## 7. 文件操作

客户端与本机内核在同一台机器上，但远程服务器不是；文件一律由核心在本机磁盘上读写，界面只给路径（用系统的打开/保存对话框选）。

| 方法 | 参数 | 返回 |
|---|---|---|
| `file.download` | `{server, url, dest, op?}` | 下载服务端给出的一次性链接（`/api/v1/downloads/<令牌>`）到本机文件；`{path, size}` |
| `file.api_to_file` | `{server, method, path, body?, dest, op?}` | 调用一个返回文件流的接口（例如导出、报告导出）并写到 `dest`；`{path, size, filename}`（服务端给的建议文件名） |
| `file.upload` | `{server, path, file, field?, form?, op?}` | 以 multipart 上传本机文件到某个接口（SQLite 上传、导入、运行 SQL 文件、CA 证书等），返回接口的 JSON |
| `file.read_text` / `file.write_text` | `{path}` / `{path, text}` | 打开/保存 .sql 脚本 |

- 带 `op`（界面生成的字符串）的操作在进行中发 `file.progress`；`cancel` 用请求 id 取消。
- 写文件先写同目录临时文件再改名，失败不留半截文件。

## 8. 公共引擎

实现在 `lemi-service/internal/render`（§8.2–§8.12，文案 §8.1 除外），客户端核心这样接线：

- `render.Methods() map[string]func(ctx, params json.RawMessage) (any, error)`：键就是 RPC 方法名（core.icons、core.palette、render.*、md.parse、lang.*（lang.complete 除外）、grid.*、explain.parse、selftest.samples），返回值按 JSON 编码作为 `r`。
- `render.Complete(language, text string, pos int, schema map[string]any) (any, error)`：lang.complete 的纯函数部分，核心拉取并缓存补全快照后调用（§8.8）。
- `render.SetEnv(theme string, metrics json.RawMessage)`：core.hello、core.set_theme 时调用；`theme` 为空不改主题，`metrics` 为空或不合法时保留原来的度量（core.set_theme 可以只换主题）。各方法参数里显式给了 `theme`（light / dark）时以参数为准，没给时用 SetEnv 记下的。
- 错误：参数不对返回 `bad_request`；渲染代码出现意外不会让核心崩溃，返回 `render_failed`（`extra.stack` 带前 4 KB 调用栈，诊断用）；请求已取消返回 `canceled`。所有方法都是纯计算，可以并发调用。

### 8.1 文案

- 三端界面的全部文案（菜单、按钮、提示、错误）都来自核心：`lemi-service/internal/desktop/strings/zh-CN.json`、`en.json`，用 `core.strings` 下发。键名按模块分组，例如 `grid.commit`、`backup.plan.retention.gfs`。
- 占位符 `{name}`，界面自己替换。复数不做特殊处理。
- 新增文案只改这两个文件；三端不得写死中文或英文。语言跟随系统（中文系统用 zh-CN，其余 en），可在设置里改。
- 与平台相关的说法（§9.5 关闭窗口、菜单名「偏好设置」/「设置」等）用后缀区分：`*.macos`、`*.windows`、`*.linux`，界面优先取带自己平台后缀的键。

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
- 另有：`text_tertiary`（更淡的文字）、`border_strong`、`bg_hover`、`chart.axis`、`chart.grid`、`chart.label`、`chart.tooltip_bg`、`chart.tooltip_text`（界面画图表提示框时用）。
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
  "camera": {"alpha": 30, "beta": 40, "distance": 200}   // 只有 3D 图有；界面拖动后带新角度重新请求
}
```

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
- 提示：`tooltip.trigger = 'axis'` 时每个类目一条透明矩形（放在最上层）带该类目全部系列的 tip，没有类目轴（时间轴、数值轴）时退回逐项提示；数据点超过 4000 个时不挂逐项提示（大数据折线按像素列抽稀）。
- 时间：带日期的文字一律按字面时间显示（带时区也不换算），数值按 UTC 毫秒，结果与运行机器的时区无关。
- 不认识的系列类型：「不支持的图表类型：<类型>」画在图中央；图里还有别的系列时在底部让出一行再画。`chart.kind` 为 `mermaid` 的对象（图）也可以传给 `render.chart` / `render.chart_svg`，按 §8.6 画。
- 与 ECharts 默认行为的差别（为了不重叠、不被裁掉）：图例会盖住标题时挪到标题下面；grid 上下边距按标题、图例自动加大，画布低于 300 时默认边距按比例缩小；饼、雷达、仪表盘、旭日没写 center 且会压住标题或图例时挪到剩余区域并缩小；`axisLine.onZero` 只移动轴线、标签留在边上；类目不超过 12 个且放不下时标签旋转 45°，否则隔行显示；数值轴太挤时减少分段（写了 splitNumber 就照办）；时间轴默认不画分隔线。
- 不支持（忽略）：极坐标、日历、地理坐标、graph/tree/parallel/themeRiver/lines/custom 系列（按「不支持的图表类型」画）；dataZoom 拖条、brush、toolbox、timeline、graphic、axisPointer、emphasis/选中态、动画、富文本样式（只保留文字）、多个 grid（只画第一个）、legend 翻页（改为换行）与 legend.formatter、visualMap 拖动手柄、minorTick、折线按 visualMap 分段着色（只给拐点着色）、饼图扇区圆角与阴影、treemap 面包屑与下钻、sankey 边标签、3D 的光照后期与 autoRotate、equation 曲面、bar3D 堆叠。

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

- `render.mermaid`：`scene.bg` 为空（透明）；`w`/`h` 是自然大小，界面放不下时自己整体缩放。`max_width` 只决定甘特图宽度（缺省 800）与长文字折行宽度（min(200, 0.45 × max_width)）。语法错误时返回 `{scene（画出错误信息）, w, h, error: {line, message}}`，`line` 按传入的 `code` 从 1 数；不支持的图类型（mindmap、timeline、gitGraph、journey、C4、xychart、block 等）也按错误返回「不支持的图类型：xxx」，行号为声明所在行。饼图扇区、甘特图任务条带 tip。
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
| `lang.classify` | `{language, text}` | `{statements: [{start, end, read_only, kind, keyword, dangerous, forbidden?, reason?, returns_rows, tables?, tables_complete}]}` |

- `language` 取驱动 `Info.query_language`：`sql:mysql`、`sql:sqlite`、`sql:postgres`、`mongo`、`redis`、`es`（docs/drivers.md）。
- 词法类型：`keyword`、`function`、`type`、`ident`、`quoted_ident`、`string`、`number`、`comment`、`operator`、`punct`、`variable`、`field`、`command`（Redis 命令名、Mongo 方法名）、`error`。颜色取 `core.palette` 的 `syntax.<类型>`。
- 补全：核心按连接缓存结构快照（`GET /connections/{cid}/databases/{db}/completion` 及非关系库的对应接口），5 分钟过期，DDL 执行成功后界面调用 `lang.invalidate {server, connection_id}`。补全项按别名、表、列、关键字、函数排序，规则与网页版一致。
- 输入时界面对整个文档做增量节流着色：文本变化后 30 ms 内请求一次 `lang.tokens`（大于 200 KB 的文档只请求可见区域上下各 200 行）；响应回来时若文档已经又变了，丢弃该结果。

补充约定：

- 语言名也接受别名：mysql / mariadb / sql → `sql:mysql`，sqlite → `sql:sqlite`，postgres / postgresql / pg → `sql:postgres`，mongodb → `mongo`，elasticsearch / opensearch → `es`；另有 `json`（只给着色、切分与美化）。未知语言：tokens、split、classify 返回空，statement_at 返回未找到，format 报 `bad_request`。所有返回的数组都不是 null。
- `lang.tokens`：`text` 总是整个文档，`from`/`to`（UTF-16）只过滤返回的记号（与区间有交集的才返回，小于 0 或缺省表示不限）；词法总是从文本开头算，保证跨区域的块注释与字符串正确（1 MB SQL 约 20 ms）。SQL 里函数名只在紧跟 `(` 时标 `function`；Mongo 的对象键标 `field`、`$` 开头的键标 `keyword`、方法名标 `command`、`db` 标 `variable`；Redis 命令名（两词命令的第二个词也算）标 `command`，以 `#` 开头的行是注释（Lemi 控制台约定，执行时跳过）；ES 的方法标 `keyword`、`_` 开头的端点标 `function`、JSON 键标 `field`。
- `lang.split` / `lang.statement_at`：注释与空白不算语句。MySQL/SQLite 与服务端 internal/sqlsplit 同一套规则；PostgreSQL 另认美元引号、`E''`、`::`、嵌套块注释与 `BEGIN ATOMIC … END`；Mongo 按顶层 `;` 或换行（下一行以 `.`、`?` 等开头时续行）；Redis 一行一条、行尾单独的 `\` 续行；ES 是「方法 路径」行到下一个方法行之前（第一条方法行之前的内容单独成一条，执行时报错）。`lang.statement_at` 返回 `{start, end, found}`：光标在语句内或其后的分隔符与空白里都算这一条；光标在两条语句之间、与上一条隔了换行、后面到下一条只有空白时取下一条（同网页版 sqlsplit.ts）；没有语句时 `found` 为 false、`start = end = pos`。
- `lang.format`：`keyword_case` 为 upper（缺省）/ lower / preserve，`indent` 缺省 2（1~8），行宽 80。只改空白与关键字大小写（表名、列名、函数名一律不改大小写），去掉空语句，语句之间空一行，同一行的注释可能挪到行尾；结果幂等；排完重新做词法比对，对不上就退回只改大小写。SQL 完整排版 SELECT / WITH / INSERT / REPLACE / UPDATE / DELETE / VALUES / EXPLAIN / CREATE TABLE / CREATE VIEW / ALTER TABLE，其余语句（过程、触发器、GRANT、SET 等）只改关键字大小写；DELIMITER 指令保留。Mongo 对象与数组放不下才展开；ES 方法行规范成「方法 路径」，请求体是合法 JSON 时美化（NDJSON 与带注释的保持原样）；Redis 每条一行，只改命令名大小写；json 美化。
- `lang.signature`：不在函数参数里时返回 `{label: "", params: [], active: -1}`。SQL 按方言内置函数表（MySQL 约 230、PostgreSQL 约 200、SQLite 约 100 个），Mongo 按集合 / 游标 / db 方法与构造函数，Redis 按命令参数语法；ES 不提供。
- 补全（`render.Complete`）：核心传入的 `schema` 格式——关系库为补全快照原样 `{"tables": {"表": ["列", …]}}`；Mongo `{"tables" 或 "collections": {"集合": ["字段", "a.b", …]}}`；ES `{"tables" 或 "indices": {"索引": ["字段", …]}, "aliases": ["别名", …]}`；Redis `{"keys": ["样例键", …], "prefixes": ["user:", …]}`。字段缺失或类型不对一律当空。返回项已过滤（先前缀匹配、再子串匹配，大小写不敏感，最多 200 项）并排好序（匹配程度 → 上下文类别 → 大小写也吻合的优先 → 原顺序；`sort` 为 0..n-1，界面继续输入时按它保持顺序）；关键字一律大写；需要引号的名字在 `insert` 里已加好（MySQL 反引号，PostgreSQL / SQLite 双引号，保留字也加），在引号里补全时替换范围从开引号算起；字符串与注释里不补全。`kind` 取值：alias、table、column、keyword、function、type、collection、field、operator、method、command、key、path、index、value。`explicit=false` 时光标不在词上不给结果；`render.Complete` 总是按 explicit=true 给（界面只在输入标识符字符、点号或手动触发时请求）。
- `lang.classify`：界面在 workspace_run_sql 执行前、生产库危险语句确认时用（真正的只读保证仍在服务端）。`kind` 为 read / dml / ddl / admin / tx / session / call / other；`read_only` 为只读会话里允许执行；`dangerous` 为需要二次确认（DROP、TRUNCATE、无 WHERE 的 UPDATE/DELETE、FLUSHALL、删除集合或索引、条件为空的 deleteMany 等），`reason` 是原因；`forbidden` 为 docs/drivers.md §6 里一律禁止的（PostgreSQL 的 COPY … PROGRAM、lo_import/lo_export、pg_read_file、dblink、CREATE EXTENSION、ALTER SYSTEM；Mongo 的 eval；Redis 的 DEBUG、SHUTDOWN、MODULE LOAD、MONITOR、SUBSCRIBE、REPLICAOF 等）；`tables` 为引用的表 / 集合 / 键 / 索引（尽力解析）。SQL 复用服务端 internal/sqlclass（PostgreSQL 先去掉美元引号与 E'' 字符串，再按 §6 修正：写 CTE、VACUUM/ANALYZE 等管理语句、COPY 的方向、SET/SHOW、DO）；Mongo 按方法与 runCommand 的只读命令白名单，Redis 按命令的只读表，ES 按方法与端点。

### 8.9 表格工具

| 方法 | 参数 | 返回 |
|---|---|---|
| `grid.copy` | `{format, columns, rows, table?, db?, language?, dialect?, key?, key_rows?}` | `{text}`。`format`：tsv / csv / json / insert / update / markdown / where（spec §9.1） |
| `grid.parse_paste` | `{text}` | `{rows: [[...]]}`：识别 Excel/表格软件复制出的 TSV（含引号包裹的多行单元格）、CSV |
| `grid.cell_text` | `{value, kind}` | `{text, display, style}`：把编码后的单元格（spec §8.5 与 docs/drivers.md 的扩展类型）转成编辑文本与显示文本 |
| `grid.parse_value` | `{text, kind, nullable, orig?}` | `{value}` 或 `e`：编辑完成时把文本转成提交用的值（十六进制 → 二进制、空串与 NULL 区分、JSON 校验） |
| `grid.changeset` | `{db, table, key, columns, edits}` | `{db, table, key, dry_run: false, changes: [...]}`：spec §9.2 的请求体（三端的编辑状态只记录 `edits`，提交格式由核心统一生成） |

补充约定（规则与网页版 lemi-console/src/modules/grid/model.ts、ValueEditor.vue、src/lib/sql.ts 逐字一致）：

- 单元格值一律是服务端的编码（spec §8.5、docs/drivers.md §4）：数字字符串、null、`$bin`、`$trunc`、`$json`、`$ext`、`$none`，另有编辑中的 `{"$default": true}`（写默认值）与 `{"$hex": "…"}`。参数里的 JSON 数值保留原文，不丢精度。
- `grid.copy`：`columns` 是结果列对象（name、type、kind、origin、table…，列名用 origin 优先）；`rows` 每行只含这些列的值。`language` 为连接的查询语言，给了就以它为准决定 insert / update / where 的标识符引号与字面量（`sql:mysql` 反引号、字符串转义反斜杠；`sql:sqlite` / `sql:postgres` 双引号、只双写单引号；二进制 MySQL `0x…`、SQLite `X'…'`、PostgreSQL `'\x…'::bytea`）；非 SQL 语言（mongo / redis / es）不能复制为这三种格式（`bad_request`）。没给 `language` 时看 `dialect`（mysql 缺省 / sqlite / postgres，也接受 `sql:*`）。数值类列且是数字文本时不加引号。`db` 不参与生成（与网页版一致，只写表名；没给 `table` 时写 `table_name`）。UPDATE / WHERE 的条件：`key` 为键列名，`key_rows` 为每行的原始键值（与 rows 一一对应）；没给 `key_rows` 时若键列在 columns 里就从 rows 取；都没有时写 `/* 条件 */`。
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

- 三端 `--selftest`（§10）用同一套样例出图：`charts` 覆盖 §8.5 的 19 种类型（另有环形、玫瑰、双轴、dataset + encode），`chart` 结构同 `GET /charts/{id}` 的 chart 对象，直接传给 `render.chart`；`mermaid` 覆盖七种图；`markdown` 覆盖全部块与行内元素（含代码块、mermaid、lemi 引用块）；`erd` 是一份 `render.erd` 的请求。样例就是核心金样测试的输入（`internal/render/*/testdata`），改样例即改金样。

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
- 自测绝不弹窗、不截取真实屏幕、不操控用户桌面；开发时不要把程序装进 /Applications、不要 `open` 启动给用户看。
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

### 11.3 发布

- 推送 `v*` 标签时与服务器版一起发布：
  - `Lemi-<版本>-macos-universal.dmg`（Lemi 专用自签名证书签名，同服务器版 macOS 包）；
  - `Lemi-<版本>-windows-x64-setup.exe`、`Lemi-<版本>-windows-arm64-setup.exe`（Inno Setup，按用户安装、不需要管理员）与同名 `.zip` 免安装版；
  - `lemi_<版本>_amd64.deb`、`lemi_<版本>_arm64.deb`、`lemi-<版本>.x86_64.rpm`、`lemi-<版本>.aarch64.rpm`、`Lemi-<版本>-linux-x64.tar.gz`、`Lemi-<版本>-linux-arm64.tar.gz`。
- 这些文件都进 `SHA256SUMS` 并由 `SHA256SUMS.sig` 签名。客户端在线升级（设置 → 关于）：检查 GitHub 最新正式版，下载本平台安装包，校验签名与 SHA-256 后安装（macOS 替换 .app 后重启；Windows 运行安装程序静默升级；Linux 提示用包管理器或自动替换解压版）。

## 12. 分期

- 第一轮：核心 `desktop` 与 RPC、本机通道、远程登录；公共引擎全部；三端主框架（服务器/对象树、标签、控制台、表格编辑、设计器、DDL、ER 图、导入导出、设置、AI 面板、图表与 Mermaid 原生绘制）。
- 第二轮：备份、健康、通知、监控、账号、报告、定时任务、托盘/菜单栏、在线升级、自测全覆盖；四种新数据库的专属视图（Redis 键视图、文档 JSON 视图、ES 映射、PG 模式层级）。
- 第三轮：打包发布流水线、三端联调与细节打磨。
