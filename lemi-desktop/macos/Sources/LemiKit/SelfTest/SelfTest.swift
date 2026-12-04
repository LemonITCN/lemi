import AppKit

/// --selftest <输出目录>（docs/desktop.md §10）：用临时数据目录启动真实核心，建示例 SQLite 库（selftest.seed），
/// 依次打开各主要页面，离屏渲染成 PNG（窗口绝不上屏：激活策略 .prohibited、窗口不 orderFront，
/// 用 bitmapImageRepForCachingDisplay 取图），输出 report.json（每页是否成功、报错）。
enum SelfTest {
    struct Page { var name: String; var file: String; var ok: Bool; var error: String; var ms: Int; var title = "" }
    nonisolated(unsafe) static var pages: [Page] = []
    static var out = URL(fileURLWithPath: ".")

    static func run(outDir: String) async {
        out = URL(fileURLWithPath: outDir)
        try? FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
        let data = FileManager.default.temporaryDirectory.appendingPathComponent("lemi-selftest-" + UUID().uuidString)
        try? FileManager.default.createDirectory(at: data, withIntermediateDirectories: true)
        var fatal = ""
        // 界面语言：默认中文；环境变量 LEMI_SELFTEST_LANG=en 出英文界面（官网截图用），示例数据的文案随之变
        let lang = ProcessInfo.processInfo.environment["LEMI_SELFTEST_LANG"] == "en" ? "en" : "zh-CN"
        do {
            try await Core.shared.start(dataDir: data.path, lang: lang)
            _ = try? await Core.shared.call("core.settings.set", ["lang": JSON(lang)])
        } catch {
            fatal = tr("client.core.start_failed") + "：" + errorText(error)
        }
        if fatal.isEmpty {
            await LemiApp.delegate?.loadCoreResources()
            if forceDark { Theme.applyAppearance("dark") }
            // 握手时的设置快照里还没有上面设的语言：按指定语言重新取一次界面文案
            if let st = try? await Core.shared.call("core.strings", ["lang": JSON(lang)]) { L10n.load(st["strings"].isObject ? st["strings"] : st, lang: lang) }
            TabRegistry.registerDefaults()
            TabManager.shared.persistEnabled = false
            await runPages()
            await Core.shared.shutdown()
        }
        writeReport(fatal: fatal)
        try? FileManager.default.removeItem(at: data)
        exit(fatal.isEmpty && pages.allSatisfy { $0.ok } ? 0 : 1)
    }

    // MARK: 取图

    /// 环境变量 LEMI_SELFTEST_DARK=1：所有页面都按深色外观取图（官网截图用）
    static let forceDark = ProcessInfo.processInfo.environment["LEMI_SELFTEST_DARK"] == "1"

    static func snapshot(_ view: NSView, _ name: String, dark: Bool = false, title: String = "") -> Bool {
        let dark = dark || forceDark
        let t0 = Date()
        view.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        view.layoutSubtreeIfNeeded()
        view.displayIfNeeded()
        guard view.bounds.width > 0, view.bounds.height > 0, let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else {
            record(name, ok: false, error: "empty view", t0: t0, title: title)
            return false
        }
        view.cacheDisplay(in: view.bounds, to: rep)
        guard let png = rep.representation(using: .png, properties: [:]) else { record(name, ok: false, error: "png", t0: t0, title: title); return false }
        do {
            try png.write(to: out.appendingPathComponent(name + ".png"))
            record(name, ok: true, error: "", t0: t0, title: title)
            return true
        } catch {
            record(name, ok: false, error: error.localizedDescription, t0: t0, title: title)
            return false
        }
    }

    static func record(_ name: String, ok: Bool, error: String, t0: Date = Date(), title: String = "") {
        pages.append(Page(name: name, file: ok ? name + ".png" : "", ok: ok, error: error, ms: Int(Date().timeIntervalSince(t0) * 1000), title: title))
    }

    /// 等条件成立（最多 timeout 秒），期间让主线程处理事件与异步任务。
    static func wait(_ timeout: Double = 15, _ cond: () -> Bool) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while Date() < end {
            if cond() { return true }
            try? await Task.sleep(nanoseconds: 80_000_000)
        }
        return cond()
    }

    static func settle(_ ms: UInt64 = 400) async { try? await Task.sleep(nanoseconds: ms * 1_000_000) }

    // MARK: 页面

    static func runPages() async {
        let seed: JSON
        do { seed = try await Core.shared.call("selftest.seed") } catch {
            record("seed", ok: false, error: errorText(error))
            return
        }
        await Store.shared.reloadServers()
        guard let local = Store.shared.local else { record("servers", ok: false, error: "no local server"); return }
        let ws = seed["workspace_id"].string ?? local.workspaces.first?.id ?? ""
        _ = try? await Store.shared.loadConns(local.id, ws, force: true)
        let conn = local.conns[ws]?.first { $0.id == seed["connection_id"].str } ?? local.conns[ws]?.first
        guard let c = conn else { record("connection", ok: false, error: "selftest.seed 没有建出连接"); return }
        Store.shared.setContext(server: local.id, ws: ws)
        let db = seed["db"].string ?? "main"
        let table = seed["tables"].stringArray.first ?? seed["table"].string ?? ""

        let w = MainWindowController(offscreen: true)
        guard let win = w.window, let content = win.contentView else { return }
        win.setContentSize(NSSize(width: 1440, height: 900))
        // 对象树：展开本机 → 空间 → 连接 → 库
        w.sidebar.outline.expandItem(nil, expandChildren: false)
        if let s = w.sidebar.outline.item(atRow: 0) { w.sidebar.outline.expandItem(s) }
        _ = await wait { w.sidebar.outline.numberOfRows > 2 }
        for _ in 0..<4 {
            for r in 0..<w.sidebar.outline.numberOfRows {
                if let n = w.sidebar.outline.item(atRow: r) as? TreeNode, n.expandable, !(n is NavNode && (n as! NavNode).kind != "database" && (n as! NavNode).kind != "folder") {
                    w.sidebar.outline.expandItem(n)
                }
            }
            await settle(300)
        }
        _ = snapshot(content, "01-tree")

        // 控制台带结果
        let sql = table.isEmpty ? "SELECT 1 AS a, 'x' AS b;" : "SELECT * FROM \(quoteIdent(table, dialect: "sqlite")) LIMIT 60;"
        let ct = Open.console(local.id, ws, c, db: db, sql: sql, autorun: true)
        let console = ct.controller as? ConsoleTab
        _ = console?.view
        _ = await wait { !(console?.results.isEmpty ?? true) }
        await settle()
        _ = snapshot(content, "02-console")

        // 执行计划（explain.parse 统一成树）：示例库里带连接、条件与排序的查询
        if let cs = console {
            cs.editor.string = "SELECT o.id, c.name, o.total FROM orders o JOIN customers c ON c.id = o.customer_id\nWHERE o.total > 100 ORDER BY o.ordered_at DESC;"
            cs.explainQuery(nil)
            await settle(1500)
            _ = snapshot(content, "02b-explain")
        }

        // 表格带改动
        if !table.isEmpty {
            let tt = Open.table(local.id, ws, c, db: db, table: table)
            let tv = tt.controller as? TableTab
            _ = tv?.view
            _ = await wait { (tv?.grid.model.n0 ?? 0) > 0 }
            if let g = tv?.grid, g.model.n0 > 2, g.model.columnCount > 1 {
                g.model.set(0, 1, "selftest 改过的值")
                g.model.toggleDelete([2])
                g.addRow()
                g.onChanged?(g.model.changeCount)
                g.canvas.needsDisplay = true
            }
            await settle()
            _ = snapshot(content, "03-table")
            tv?.grid.toggleTranspose()
            await settle(200)
            _ = snapshot(content, "03b-table-transposed")
            tv?.grid.toggleTranspose()

            let dt = Open.designer(local.id, ws, c, db: db, table: table)
            _ = dt.controller?.view
            await settle(1200)
            _ = snapshot(content, "04-designer")

            let ddl = Open.ddl(local.id, ws, c, db: db, kind: "table", name: table)
            _ = ddl.controller?.view
            await settle(800)
            _ = snapshot(content, "05-ddl")
        }
        let erd = Open.erd(local.id, ws, c, db: db)
        _ = erd.controller?.view
        await settle(2500)
        _ = snapshot(content, "06-erd")

        // 智能体面板：selftest.seed 写进会话存储的一段可回放的对话（不调用模型）
        w.setAIOpen(true)
        if let st = w.agent.store {
            st.configured = true
            if let conv = seed["conversation_id"].string, !conv.isEmpty {
                await st.open(conv)
            } else {
                st.messages = replayMessages(connID: c.id)
                st.conv = ["id": "selftest", "title": "示例", "settings": ["model": "", "effort": "", "mode": "normal"], "usage": [:]]
            }
            st.changed.emit()
        }
        await settle(2500)
        _ = snapshot(content, "07-agent")

        // 报告：阅读视图（引用块用保存时的快照），侧栏切到报告列表
        if let rid = seed["report_id"].string, !rid.isEmpty {
            let rt = Reports.open(local.id, ws, id: rid, title: "")
            _ = rt.controller?.view
            if let item = ActivityRegistry.items.first(where: { $0.id == "reports" }) { w.sidebarHost.select(item) }
            await settle(3000)
            _ = snapshot(content, "09-report")
            if let item = ActivityRegistry.items.first(where: { $0.id == "explorer" }) { w.sidebarHost.select(item) }
        } else {
            record("09-report", ok: false, error: "selftest.seed 没有返回 report_id")
        }

        // 健康检查：先手动检查一次，再打开这个连接的详情，侧栏切到健康列表
        _ = try? await API.post(local.id, "/workspaces/\(ws)/health/\(c.id)/check")
        let ht = Health.open(local.id, ws, connId: c.id, name: c.name)
        _ = ht.controller?.view
        if let item = ActivityRegistry.items.first(where: { $0.id == "health" }) { w.sidebarHost.select(item) }
        await settle(2500)
        _ = snapshot(content, "10-health")
        if let item = ActivityRegistry.items.first(where: { $0.id == "explorer" }) { w.sidebarHost.select(item) }

        await backupPages(content, server: local.id, ws: ws, conn: c)

        // 监控：SQLite 的文件状态与表大小（旧接口换成通用分区渲染）
        let mt = Monitor.open(local.id, ws, c)
        _ = mt.controller?.view
        await settle(1500)
        _ = snapshot(content, "12-monitor")
        (mt.controller as? MonitorTab)?.show(section: "tables")
        await settle(1200)
        _ = snapshot(content, "12b-monitor-sizes")

        // 定时任务：建一个按计划的任务（不运行），看列表与设置
        let choices = (try? await API.get(local.id, "/me/mcp/choices", ["workspace": JSON(ws).str]))?["connections"].arrayValue ?? []
        var levels = JSONObject()
        levels[choices.first?["id"].str ?? c.id] = "read"
        _ = try? await API.post(local.id, "/workspaces/\(ws)/agent-tasks", [
            "name": "每日销售日报", "prompt": "统计昨天各状态的订单数与金额，和上周同一天比较，画一张柱状图，写成报告。",
            "schedule": Schedule.clean(Schedule.defaultSpec(time: "08:30")), "model": "", "effort": "", "connections": .object(levels),
            "channels": [], "notify_on": "always", "enabled": true])
        let tt = AgentTasks.open(local.id, ws)
        _ = tt.controller?.view
        await settle(1500)
        _ = snapshot(content, "14-tasks")
        (tt.controller as? TasksTab)?.show(view: "settings")
        await settle(1200)
        _ = snapshot(content, "14b-tasks-settings")

        // 四种新库的专属界面：示例库是 SQLite，用构造的数据离屏出图
        await PostgresUI.selfTest(content, server: local.id, ws: ws)
        await MongoUI.selfTest(content, server: local.id, ws: ws)
        await RedisUI.selfTest(content, server: local.id, ws: ws)
        await ESUI.selfTest(content, server: local.id, ws: ws)
        // 非关系库的导入导出对话框（构造的数据）
        await DataIOSelfTest.run(content, server: local.id, ws: ws)
        // 表格页的文档模型（MongoDB 集合、Elasticsearch 索引）：构造的查询结果，不连服务端
        await TableTab.selfTestDocModels(server: local.id, ws: ws)

        // 账号与权限：MySQL 授权表单（示例库是 SQLite，没有账号能力，只画对话框，不预览不执行）
        let my = Conn(["id": "selftest-mysql", "name": "MySQL", "driver": "mysql", "access": "manage"])
        if let grant = DbUsers.mysqlInfo()["ops"].arrayValue.first(where: { $0["id"].str == "grant" }) {
            await sheetSnapshot(AccountOpSheet(server: local.id, conn: my, op: grant, keyParams: ["user": "report", "host": "%"], legacy: true, canExec: true) { _ in },
                                size: NSSize(width: 600, height: 560), name: "13-dbusers-grant", wait: 400)
        }
        // 运行 SQL 文件（示例 SQLite 连接，没有目标库下拉）
        await sheetSnapshot(RunSQLFileDialog(server: local.id, workspace: ws, conn: c, db: "main"), size: NSSize(width: 600, height: 470), name: "15-run-sql-file", wait: 400)

        // 深色模式：先切外观再让运行循环转几圈（控件在外观变化后的下一轮才重画），再取图
        content.appearance = NSAppearance(named: .darkAqua)
        await settle(600)
        _ = snapshot(content, "08-dark", dark: true)
        await renderSamples()
        await renderPreferences()
    }

    /// 备份：本机目录存储目标（默认目录在临时数据目录里）+ 这个连接的计划，跑一次等完成（含备份后校验），
    /// 再看运行记录、计划、存储目标三个分区，以及运行详情、计划编辑、还原向导、存储目标编辑四个对话框。
    static func backupPages(_ content: NSView, server: String, ws: String, conn c: Conn) async {
        let base = "/workspaces/\(ws)/backups"
        var runID = ""
        var targets: [JSON] = []
        var plan: JSON = .null
        do {
            let tg = try await API.post(server, base + "/targets", ["name": "本机目录", "kind": "local", "config": [:]])
            let m = try await API.get(server, base + "/methods", ["connection": c.id])
            let ms = m["methods"].arrayValue
            let method = (ms.first { $0["default"].boolValue && $0["available"].boolValue } ?? ms.first { $0["available"].boolValue })?["id"].str ?? ""
            plan = try await API.post(server, base + "/plans", [
                "connection_id": JSON(c.id), "name": "每日备份", "enabled": true, "method": JSON(method), "databases": [], "compression": "zstd",
                "compression_level": 5, "encrypt": false, "targets": [tg["id"]], "schedule": Schedule.clean(Schedule.defaultSpec(time: "03:00")),
                "retention": ["mode": "count", "count": 7], "verify": ["after_backup": true, "schedule": .null], "notify_success": [], "notify_failure": []])
            let run = try await API.post(server, base + "/plans/\(plan["id"].str)/run")
            runID = run["id"].str
            // 等备份与备份后的校验都结束（最多 40 秒）
            let end = Date().addingTimeInterval(40)
            while Date() < end {
                let r = try await API.get(server, base + "/runs/\(runID)")
                if !["queued", "running"].contains(r["status"].str) && r["verify_status"].str != "running" { break }
                await settle(300)
            }
            targets = try await API.get(server, base + "/targets")["targets"].arrayValue
        } catch {
            record("11-backup", ok: false, error: errorText(error))
            return
        }
        for (sec, name) in [("runs", "11-backup-runs"), ("plans", "11b-backup-plans"), ("targets", "11c-backup-targets")] {
            let t = Backup.open(server, ws, section: sec)
            _ = t.controller?.view
            await settle(1200)
            _ = snapshot(content, name)
        }
        await sheetSnapshot(RunDetailSheet(server: server, workspace: ws, runID: runID, targets: targets) {}, size: NSSize(width: 780, height: 720), name: "11d-backup-run")
        await sheetSnapshot(PlanEditorSheet(server: server, workspace: ws, plan: plan, connection: c.id, targets: targets) {}, size: NSSize(width: 760, height: 1000), name: "11e-backup-plan")
        if let run = try? await API.get(server, base + "/runs/\(runID)") {
            await sheetSnapshot(RestoreWizardSheet(server: server, workspace: ws, run: run, targets: targets) {}, size: NSSize(width: 640, height: 420), name: "11f-backup-restore")
            // Elasticsearch：按对象的名称映射（索引、数据流、别名可改名，模板只列名称）与按对象的预检（构造的备份记录，不连服务端）
            let esConn = Conn(["id": "selftest-es", "workspace_id": JSON(ws), "name": "日志集群", "driver": "elasticsearch", "access": "manage", "env": "prod"])
            var esRun = run
            esRun["driver"] = "elasticsearch"
            esRun["method"] = "lemi"
            esRun["connection_id"] = JSON(esConn.id)
            esRun["connection_name"] = JSON(esConn.name)
            esRun["databases"] = ["_", "_data_stream", "_alias", "_index_template", "_component_template"]
            esRun["manifest"] = ["databases": [
                ["Name": "_", "Tables": [["Name": "orders-2026.11", "Rows": 182340], ["Name": "orders-2026.12", "Rows": 20411], ["Name": "customers", "Rows": 9812],
                                         ["Name": "products", "Rows": 1260], ["Name": "inventory-snapshots", "Rows": 48211]]],
                ["Name": "_data_stream", "Tables": [["Name": "logs-app-default", "Rows": 1204331], ["Name": "metrics-api-default", "Rows": 380112]]],
                ["Name": "_alias", "Tables": [["Name": "orders", "Rows": 0], ["Name": "orders-write", "Rows": 0]]],
                ["Name": "_index_template", "Tables": [["Name": "orders-tpl", "Rows": 0], ["Name": "logs-app", "Rows": 0]]],
                ["Name": "_component_template", "Tables": [["Name": "orders-mappings", "Rows": 0]]],
            ]]
            let esWiz = RestoreWizardSheet(server: server, workspace: ws, run: esRun, targets: targets) {}
            await sheetSnapshot(esWiz, size: NSSize(width: 640, height: 520), name: "11i-backup-restore-es") {
                esWiz.selfTestSetup(conn: esConn, mapping: ["orders-2026.11": "orders-2026.11-restored", "logs-app-default": "logs-app-restored"])
            }
            func item(_ src: String, _ target: String, exists: Bool, docs: Int = 0) -> JSON {
                ["source": JSON(src), "target": JSON(target), "exists": JSON(exists), "tables": JSON(docs), "need_confirm": JSON(exists), "confirm_text": exists ? JSON(esConn.name) : ""]
            }
            let esPre = RestoreWizardSheet(server: server, workspace: ws, run: esRun, targets: targets) {}
            await sheetSnapshot(esPre, size: NSSize(width: 640, height: 520), name: "11j-backup-restore-es-precheck") {
                esPre.selfTestSetup(conn: esConn, mapping: ["orders-2026.11": "orders-2026.11-restored", "logs-app-default": "logs-app-restored"])
                esPre.selfTestPrecheck([
                    item("orders-2026.11", "orders-2026.11-restored", exists: false), item("orders-2026.12", "orders-2026.12", exists: true, docs: 20411),
                    item("customers", "customers", exists: true, docs: 9790), item("products", "products", exists: false),
                    item("inventory-snapshots", "inventory-snapshots", exists: false), item("logs-app-default", "logs-app-restored", exists: false),
                    item("metrics-api-default", "metrics-api-default", exists: false), item("orders", "orders", exists: true),
                    item("orders-write", "orders-write", exists: false), item("_component_template/orders-mappings", "_component_template/orders-mappings", exists: false),
                    item("_index_template/orders-tpl", "_index_template/orders-tpl", exists: true), item("_index_template/logs-app", "_index_template/logs-app", exists: false),
                ])
            }
        }
        // 编辑一个 SFTP 目标的样子（密码已设置：占位提示保持不变 + 清除）
        let kinds = (try? await API.get(server, base + "/kinds"))?["kinds"].arrayValue ?? []
        let sftp: JSON = ["id": "selftest", "kind": "sftp", "name": "NAS（SFTP）", "secrets_set": ["password"],
                          "config": ["host": "nas.example.com", "port": 22, "username": "backup", "path": "/volume1/lemi"]]
        await sheetSnapshot(TargetEditorSheet(server: server, workspace: ws, target: sftp, kinds: kinds) {}, size: NSSize(width: 640, height: 600), name: "11g-backup-target")
        // 百度网盘授权二维码：核心 qr.encode 给位图，界面按格画
        if let q = try? await Core.shared.call("qr.encode", ["text": "https://openapi.baidu.com/device?code=selftest"]) {
            let v = QRView(frame: NSRect(x: 0, y: 0, width: 200, height: 200))
            v.set(q)
            _ = snapshot(v, "11h-backup-qr")
        } else {
            record("11h-backup-qr", ok: false, error: "qr.encode 不可用")
        }
    }

    /// 对话框离屏取图：放进一个从不上屏的窗口，等异步加载，再取内容视图
    /// setup 在内容加载后、取图前调用（例如加一行、改条件）；dark 时用深色外观
    static func sheetSnapshot(_ vc: NSViewController, size: NSSize, name: String, wait ms: UInt64 = 1500, dark: Bool = false,
                              setup: (() -> Void)? = nil) async {
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        if dark || forceDark { win.appearance = NSAppearance(named: .darkAqua) }
        win.contentViewController = vc
        win.setContentSize(size)
        await settle(ms)
        if let setup {
            setup()
            await settle(600)
        }
        if let v = win.contentView { _ = snapshot(v, name, dark: dark) }
        win.contentViewController = nil
    }

    /// 智能体回放消息：用户问题、思考、工具调用（带结果表）、Markdown 回答（代码块、表格、mermaid）。
    static func replayMessages(connID: String) -> [JSON] {
        let md = """
        ## 结论

        最近 7 天订单数**稳定增长**，周末略有回落。

        | 日期 | 订单数 | 金额 |
        | --- | ---: | ---: |
        | 2026-11-30 | 1,204 | 85,300.00 |
        | 2026-12-01 | 1,356 | 92,118.50 |

        ```sql
        SELECT date(created_at) AS d, count(*) FROM orders GROUP BY d ORDER BY d;
        ```

        ```mermaid
        flowchart LR
          A[orders] --> B[order_items]
          A --> C[customers]
        ```

        - [x] 检查数据完整性
        - [ ] 按地区拆分
        """
        return [
            ["id": "m1", "role": "user", "parts": [["type": "text", "text": "看一下最近 7 天的订单趋势"]]],
            ["id": "m2", "role": "assistant", "parts": [
                ["type": "reasoning", "text": "先看 orders 表的结构，再按天聚合。"],
                ["type": "tool_call", "call_id": "c1", "name": "run_query", "title": "执行查询",
                 "args": ["connection_id": JSON(connID), "db": "main", "sql": "SELECT date(created_at) AS d, count(*) AS n FROM orders GROUP BY d ORDER BY d DESC LIMIT 7;"]],
            ]],
            ["id": "m3", "role": "tool", "parts": [["type": "tool_result", "call_id": "c1", "status": "done", "duration": 42, "text": "7 行",
                "data": ["result_id": "r-selftest", "columns": [["name": "d", "kind": "date"], ["name": "n", "kind": "int"]],
                         "rows": [["2026-12-01", "1356"], ["2026-11-30", "1204"], ["2026-11-29", "1188"]], "row_count": 7]]]],
            ["id": "m4", "role": "assistant", "parts": [["type": "text", "text": JSON(md)]]],
        ]
    }

    /// 透明背景的绘制视图（图表、Mermaid）放到文字底色上再取图，同界面里的样子。
    static func boxed(_ v: NSView) -> NSView {
        let box = ColorView(color: .textBackgroundColor)
        box.frame = v.frame
        v.frame.origin = .zero
        box.addSubview(v)
        return box
    }

    // MARK: 公共样例（selftest.samples，docs/desktop.md §8.12）：图表、Mermaid、Markdown、ER 图

    /// 文件名用序号，标题写进 report.json 的页名（「chart-01 柱状图」）。
    static func renderSamples() async {
        let samples: JSON
        do { samples = try await Core.shared.call("selftest.samples") } catch {
            record("samples", ok: false, error: errorText(error))
            return
        }
        // 图表：640×360，背景透明，画在窗口底色上；前两张另出深色
        for (i, c) in samples["charts"].arrayValue.enumerated() {
            let name = String(format: "chart-%02d", i + 1)
            for dark in (i < 2 ? [false, true] : [false]) {
                let t0 = Date()
                let file = name + (dark ? "-dark" : "")
                do {
                    let r = try await Core.shared.call("render.chart", ["chart": c["chart"], "width": 640, "height": 360, "theme": JSON(dark ? "dark" : "light")])
                    let v = SceneView(scene: Scene(r["scene"]), fit: .natural)
                    v.frame = NSRect(x: 0, y: 0, width: 640, height: 360)
                    _ = snapshot(boxed(v), file, dark: dark, title: c["title"].str)
                } catch { record(file, ok: false, error: errorText(error), t0: t0, title: c["title"].str) }
            }
        }
        // Mermaid：自然大小（超过 2400 宽时整体缩小；界面里放不下时同样整体缩放）
        for (i, m) in samples["mermaid"].arrayValue.enumerated() {
            let name = String(format: "mermaid-%02d", i + 1)
            for dark in (i == 0 ? [false, true] : [false]) {
                let t0 = Date()
                let file = name + (dark ? "-dark" : "")
                do {
                    let r = try await Core.shared.call("render.mermaid", ["code": m["code"], "theme": JSON(dark ? "dark" : "light"), "max_width": 900])
                    let sc = Scene(r["scene"])
                    let w = CGFloat(r["w"].double ?? Double(sc.width)), h = CGFloat(r["h"].double ?? Double(sc.height))
                    let k = min(1, 2400 / max(w, 1))
                    let v = SceneView(scene: sc, fit: .fitWidth)
                    v.frame = NSRect(x: 0, y: 0, width: max(10, w * k), height: max(10, h * k))
                    _ = snapshot(boxed(v), file, dark: dark, title: m["title"].str + (r["error"].isNull ? "" : "（语法错误：\(r["error"]["message"].str)）"))
                } catch { record(file, ok: false, error: errorText(error), t0: t0, title: m["title"].str) }
            }
        }
        // Markdown：760 宽，全部块与行内元素（代码块着色、mermaid、lemi 引用块）
        for dark in [false, true] {
            let file = "markdown" + (dark ? "-dark" : "")
            let md = MarkdownView(context: nil)
            let box = ColorView(color: .textBackgroundColor)
            box.frame = NSRect(x: 0, y: 0, width: 800, height: 400)
            md.frame = NSRect(x: 20, y: 0, width: 760, height: 400)
            box.addSubview(md)
            box.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            md.setMarkdown(samples["markdown"].str)
            await settle(1200)
            // 引用块、图在量高之后才异步加载完，高度会变：反复量到稳定再取图
            var h: CGFloat = 0
            for _ in 0..<6 {
                let nh = md.measure(width: 760)
                md.frame = NSRect(x: 20, y: 20, width: 760, height: nh)
                box.frame = NSRect(x: 0, y: 0, width: 800, height: nh + 40)
                md.layoutSubtreeIfNeeded()
                await settle(400)
                if abs(nh - h) < 1 { break }
                h = nh
            }
            _ = snapshot(box, file, dark: dark, title: "Markdown")
        }
        // ER 图：样例请求原样交给 render.erd
        for (i, e) in samples["erd"].arrayValue.enumerated() {
            let file = String(format: "erd-%02d", i + 1)
            let t0 = Date()
            do {
                var req = e["request"]
                req["theme"] = "light"
                let r = try await Core.shared.call("render.erd", req)
                let sc = Scene(r["scene"])
                let v = SceneView(scene: sc, fit: .natural)
                v.frame = NSRect(x: 0, y: 0, width: max(10, sc.width), height: max(10, sc.height))
                _ = snapshot(boxed(v), file, title: e["title"].str)
            } catch { record(file, ok: false, error: errorText(error), t0: t0, title: e["title"].str) }
        }
    }

    static func renderPreferences() async {
        // 自测不联网：关掉自动检查更新（关于页打开时不会去 GitHub 查）
        ClientSettings.shared.update(["check_update": false])
        let p = PreferencesWindowController(offscreen: true)
        PreferencesWindowController.shared = p
        if let c = Store.shared.context { p.server = c.server; p.ws = c.ws }
        p.reload()
        for id in p.pageIDs() {
            p.select(id)
            await settle(900)
            if let v = p.window?.contentView { _ = snapshot(v, "prefs-" + id) }
        }
        // 关于页「有新版本」的样子：套一份检查结果（发布说明经 md.parse 渲染）
        p.select("about")
        Updater.shared.preview([
            "current": JSON(Core.shared.hello["version"].str), "latest": "0.2.0", "newer": true, "url": "https://github.com/LemonITCN/lemi/releases",
            "published_at": JSON(Date().timeIntervalSince1970 * 1000 - 86_400_000), "can_install": true, "reason": "", "action": "restart",
            "asset": ["name": "Lemi-0.2.0-macos-universal.dmg", "size": 48_000_000], "checked_at": JSON(Date().timeIntervalSince1970 * 1000 - 120_000),
            "notes": "## 新功能\n\n- 备份：计划、运行记录、存储目标与还原向导\n- 健康检查的时间线与延迟曲线\n\n## 修复\n\n- 取消请求现在会真正停止核心里的操作",
            "downloaded": "", "error": "",
        ])
        await settle(1200)
        if let v = p.window?.contentView { _ = snapshot(v, "prefs-about-update") }
        Updater.shared.preview(.null)
    }

    // MARK: 报告

    static func writeReport(fatal: String) {
        var r: JSON = [
            "ok": JSON(fatal.isEmpty && pages.allSatisfy { $0.ok }),
            "ui_version": JSON(AppInfo.version),
            "core_version": Core.shared.hello["version"],
            "pages": .array(pages.map { ["name": JSON($0.name), "title": JSON($0.title), "file": JSON($0.file), "ok": JSON($0.ok), "error": JSON($0.error), "ms": JSON($0.ms)] }),
            "missing_strings": JSON(L10n.missing.sorted()),
        ]
        if !fatal.isEmpty { r["error"] = JSON(fatal) }
        try? r.pretty().write(to: out.appendingPathComponent("report.json"), atomically: true, encoding: .utf8)
    }
}
