import AppKit

/// --selftest <输出目录>（docs/desktop.md §10）：用临时数据目录启动真实核心，建示例 SQLite 库（selftest.seed），
/// 依次打开各主要页面，离屏渲染成 PNG（窗口绝不上屏：激活策略 .prohibited、窗口不 orderFront，
/// 用 bitmapImageRepForCachingDisplay 取图），输出 report.json（每页是否成功、报错）。
enum SelfTest {
    struct Page { var name: String; var file: String; var ok: Bool; var error: String; var ms: Int }
    nonisolated(unsafe) static var pages: [Page] = []
    static var out = URL(fileURLWithPath: ".")

    static func run(outDir: String) async {
        out = URL(fileURLWithPath: outDir)
        try? FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
        let data = FileManager.default.temporaryDirectory.appendingPathComponent("lemi-selftest-" + UUID().uuidString)
        try? FileManager.default.createDirectory(at: data, withIntermediateDirectories: true)
        var fatal = ""
        do {
            try await Core.shared.start(dataDir: data.path, lang: "zh-CN")
        } catch {
            fatal = tr("client.core.start_failed") + "：" + errorText(error)
        }
        if fatal.isEmpty {
            await LemiApp.delegate?.loadCoreResources()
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

    static func snapshot(_ view: NSView, _ name: String, dark: Bool = false) -> Bool {
        let t0 = Date()
        view.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        view.layoutSubtreeIfNeeded()
        view.displayIfNeeded()
        guard view.bounds.width > 0, view.bounds.height > 0, let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else {
            record(name, ok: false, error: "empty view", t0: t0)
            return false
        }
        view.cacheDisplay(in: view.bounds, to: rep)
        guard let png = rep.representation(using: .png, properties: [:]) else { record(name, ok: false, error: "png", t0: t0); return false }
        do {
            try png.write(to: out.appendingPathComponent(name + ".png"))
            record(name, ok: true, error: "", t0: t0)
            return true
        } catch {
            record(name, ok: false, error: error.localizedDescription, t0: t0)
            return false
        }
    }

    static func record(_ name: String, ok: Bool, error: String, t0: Date = Date()) {
        pages.append(Page(name: name, file: ok ? name + ".png" : "", ok: ok, error: error, ms: Int(Date().timeIntervalSince(t0) * 1000)))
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

        // 深色模式：先切外观再让运行循环转几圈（控件在外观变化后的下一轮才重画），再取图
        content.appearance = NSAppearance(named: .darkAqua)
        await settle(600)
        _ = snapshot(content, "08-dark", dark: true)
        await renderCharts()
        await renderMermaid()
        await renderPreferences()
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

    // MARK: 图表 19 种、Mermaid 7 种

    static func chartOptions() -> [(String, JSON)] {
        let days: JSON = ["周一", "周二", "周三", "周四", "周五", "周六", "周日"]
        let v1: JSON = [120, 200, 150, 80, 70, 110, 130], v2: JSON = [60, 90, 120, 100, 140, 160, 90]
        func axis(_ type: String) -> JSON { ["xAxis": ["type": "category", "data": days], "yAxis": ["type": "value"], "tooltip": [:], "legend": [:]] }
        var bar = axis("bar"); bar["series"] = [["type": "bar", "name": "A", "data": v1], ["type": "bar", "name": "B", "data": v2]]
        var hbar: JSON = ["yAxis": ["type": "category", "data": days], "xAxis": ["type": "value"], "legend": [:]]
        hbar["series"] = [["type": "bar", "stack": "s", "name": "A", "data": v1], ["type": "bar", "stack": "s", "name": "B", "data": v2]]
        var line = axis("line"); line["series"] = [["type": "line", "name": "A", "data": v1], ["type": "line", "name": "B", "data": v2, "smooth": true]]
        var area = axis("area"); area["series"] = [["type": "line", "name": "A", "areaStyle": [:], "stack": "t", "data": v1], ["type": "line", "name": "B", "areaStyle": [:], "stack": "t", "data": v2]]
        let pieData: JSON = [["name": "华东", "value": 335], ["name": "华南", "value": 310], ["name": "华北", "value": 234], ["name": "西南", "value": 135]]
        let pie: JSON = ["tooltip": [:], "legend": [:], "series": [["type": "pie", "radius": ["40%", "70%"], "data": pieData]]]
        let scatter: JSON = ["xAxis": [:], "yAxis": [:], "series": [["type": "scatter", "data": [[10, 8.04], [8, 6.95], [13, 7.58], [9, 8.81], [11, 8.33], [14, 9.96], [6, 7.24]]]]]
        let bubble: JSON = ["xAxis": [:], "yAxis": [:], "series": [["type": "scatter", "symbolSize": 20, "data": [[10, 8, 30], [8, 6, 12], [13, 7, 45], [9, 8, 22]]]]]
        let heat: JSON = ["xAxis": ["type": "category", "data": ["0", "1", "2", "3"]], "yAxis": ["type": "category", "data": ["a", "b", "c"]],
                          "visualMap": ["min": 0, "max": 10, "calculable": true], "series": [["type": "heatmap", "data": [[0, 0, 5], [1, 0, 1], [2, 1, 7], [3, 2, 3], [0, 2, 9], [1, 1, 4]]]]]
        let funnel: JSON = ["series": [["type": "funnel", "data": [["name": "访问", "value": 100], ["name": "加购", "value": 60], ["name": "下单", "value": 30], ["name": "支付", "value": 20]]]]]
        let radar: JSON = ["radar": ["indicator": [["name": "销售", "max": 100], ["name": "管理", "max": 100], ["name": "技术", "max": 100], ["name": "客服", "max": 100], ["name": "研发", "max": 100]]],
                           "series": [["type": "radar", "data": [["value": [60, 73, 85, 40, 90], "name": "A"], ["value": [80, 50, 60, 70, 55], "name": "B"]]]]]
        let sankey: JSON = ["series": [["type": "sankey", "data": [["name": "a"], ["name": "b"], ["name": "c"], ["name": "d"]], "links": [["source": "a", "target": "b", "value": 5], ["source": "a", "target": "c", "value": 3], ["source": "b", "target": "d", "value": 4]]]]]
        let tree: JSON = ["series": [["type": "treemap", "data": [["name": "A", "value": 10, "children": [["name": "A1", "value": 6], ["name": "A2", "value": 4]]], ["name": "B", "value": 20]]]]]
        let sun: JSON = ["series": [["type": "sunburst", "data": [["name": "A", "children": [["name": "A1", "value": 3], ["name": "A2", "value": 5]]], ["name": "B", "value": 6]]]]]
        let box: JSON = ["xAxis": ["type": "category", "data": ["x", "y"]], "yAxis": [:], "series": [["type": "boxplot", "data": [[655, 850, 940, 980, 1175], [760, 800, 845, 885, 960]]]]]
        let kline: JSON = ["xAxis": ["type": "category", "data": ["1", "2", "3", "4"]], "yAxis": [:], "series": [["type": "candlestick", "data": [[20, 34, 10, 38], [40, 35, 30, 50], [31, 38, 33, 44], [38, 15, 5, 42]]]]]
        let gauge: JSON = ["series": [["type": "gauge", "data": [["value": 72, "name": "完成率"]]]]]
        let bar3d: JSON = ["xAxis3D": ["type": "category", "data": ["a", "b", "c"]], "yAxis3D": ["type": "category", "data": ["x", "y"]], "zAxis3D": ["type": "value"],
                           "grid3D": [:], "series": [["type": "bar3D", "data": [[0, 0, 5], [1, 0, 8], [2, 1, 3], [0, 1, 6]]]]]
        let sc3d: JSON = ["xAxis3D": [:], "yAxis3D": [:], "zAxis3D": [:], "grid3D": [:], "series": [["type": "scatter3D", "data": [[1, 2, 3], [4, 5, 6], [2, 8, 1], [7, 3, 5]]]]]
        var surf: [JSON] = []
        for x in stride(from: -3.0, through: 3.0, by: 1.0) { for y in stride(from: -3.0, through: 3.0, by: 1.0) { surf.append([JSON(x), JSON(y), JSON(sin(x) * cos(y))]) } }
        let surface: JSON = ["xAxis3D": [:], "yAxis3D": [:], "zAxis3D": [:], "grid3D": [:], "series": [["type": "surface", "data": .array(surf)]]]
        return [("bar", bar), ("bar-horizontal-stack", hbar), ("line", line), ("area-stack", area), ("pie", pie), ("scatter", scatter), ("bubble", bubble),
                ("heatmap", heat), ("funnel", funnel), ("radar", radar), ("sankey", sankey), ("treemap", tree), ("sunburst", sun), ("boxplot", box),
                ("candlestick", kline), ("gauge", gauge), ("bar3d", bar3d), ("scatter3d", sc3d), ("surface", surface)]
    }

    static func renderCharts() async {
        for (name, option) in chartOptions() {
            let t0 = Date()
            do {
                let r = try await Core.shared.call("render.chart", ["chart": ["kind": "echarts", "title": JSON(name), "option": option], "width": 640, "height": 360, "theme": "light"])
                let v = SceneView(scene: Scene(r["scene"]), fit: .natural)
                v.frame = NSRect(x: 0, y: 0, width: 640, height: 360)
                _ = snapshot(v, "chart-" + name)
            } catch { record("chart-" + name, ok: false, error: errorText(error), t0: t0) }
        }
    }

    static func renderMermaid() async {
        let samples: [(String, String)] = [
            ("flowchart", "flowchart TD\n  A[开始] --> B{判断}\n  B -->|是| C[处理]\n  B -->|否| D((结束))\n  subgraph 子流程\n    C --> E[[记录]]\n  end"),
            ("sequence", "sequenceDiagram\n  participant 用户\n  participant Lemi\n  用户->>Lemi: 查询\n  activate Lemi\n  Lemi-->>用户: 结果\n  deactivate Lemi\n  Note over 用户,Lemi: 只读会话"),
            ("er", "erDiagram\n  CUSTOMER ||--o{ ORDER : places\n  ORDER ||--|{ ITEM : contains\n  CUSTOMER {\n    int id PK\n    string name\n  }"),
            ("class", "classDiagram\n  class Animal {\n    +String name\n    +move()\n  }\n  Animal <|-- Dog"),
            ("state", "stateDiagram-v2\n  [*] --> 草稿\n  草稿 --> 已提交\n  已提交 --> 已完成\n  已完成 --> [*]"),
            ("pie", "pie title 来源\n  \"搜索\" : 42\n  \"直接\" : 30\n  \"推荐\" : 28"),
            ("gantt", "gantt\n  dateFormat YYYY-MM-DD\n  section 第一轮\n  核心 :a1, 2026-12-01, 5d\n  界面 :after a1, 7d"),
        ]
        for (name, code) in samples {
            let t0 = Date()
            do {
                let r = try await Core.shared.call("render.mermaid", ["code": JSON(code), "theme": "light", "max_width": 900])
                let s = Scene(r["scene"])
                let v = SceneView(scene: s, fit: .natural)
                v.frame = NSRect(x: 0, y: 0, width: max(10, s.width), height: max(10, s.height))
                _ = snapshot(v, "mermaid-" + name)
            } catch { record("mermaid-" + name, ok: false, error: errorText(error), t0: t0) }
        }
    }

    static func renderPreferences() async {
        let p = PreferencesWindowController(offscreen: true)
        PreferencesWindowController.shared = p
        for id in p.pageIDs() {
            p.select(id)
            await settle(500)
            if let v = p.window?.contentView { _ = snapshot(v, "prefs-" + id) }
        }
    }

    // MARK: 报告

    static func writeReport(fatal: String) {
        var r: JSON = [
            "ok": JSON(fatal.isEmpty && pages.allSatisfy { $0.ok }),
            "ui_version": JSON(AppInfo.version),
            "core_version": Core.shared.hello["version"],
            "pages": .array(pages.map { ["name": JSON($0.name), "file": JSON($0.file), "ok": JSON($0.ok), "error": JSON($0.error), "ms": JSON($0.ms)] }),
            "missing_strings": JSON(L10n.missing.sorted()),
        ]
        if !fatal.isEmpty { r["error"] = JSON(fatal) }
        try? r.pretty().write(to: out.appendingPathComponent("report.json"), atomically: true, encoding: .utf8)
    }
}
