import AppKit

/// 智能体操作主工作区的四个浏览器端工具（spec §16.5.1、§24.6）：服务器发来的 client_call 经 server.event 交给界面执行，
/// 执行完调用核心 client_result 回传。语义与字段照搬网页版 modules/workspace-tools/tools.ts。
enum WorkspaceTools {
    static let sampleRows = 20
    static let maxRows = 100
    static let maxCellChars = 500

    struct ToolError: Error { let message: String }

    static func clip(_ s: String) -> String { s.count > maxCellChars ? String(s.prefix(maxCellChars)) + "…" : s }

    /// 选区（数据坐标）→ {rows:[显示序号，从 1 开始含翻页偏移], columns, cells:[[行号, 列名, 值]]}
    static func selection(_ snap: JSON, offset: Int, maxRows: Int) -> JSON {
        guard !snap["range"].isNull else { return ["rows": [], "columns": [], "cells": []] }
        let r0 = snap["range"]["r0"].intValue
        let cols = snap["columns"].stringArray
        let values = snap["rows"].arrayValue.prefix(maxRows)
        let rows = values.indices.map { offset + r0 + $0 + 1 }
        var cells: [JSON] = []
        for (i, row) in values.enumerated() {
            for (j, v) in row.arrayValue.enumerated() where j < cols.count { cells.append([JSON(rows[i]), JSON(cols[j]), JSON(clip(v.str))]) }
        }
        var out: JSON = ["rows": JSON(rows.map { JSON($0) }), "columns": JSON(cols), "cells": .array(cells)]
        if snap["rows"].arrayValue.count > maxRows { out["truncated"] = true }
        return out
    }

    /// 处理一条 client_call：{id, tool, args}。
    static func handle(server: String, call d: JSON) {
        let id = d["id"].str
        let tool = d["tool"].str
        let args = d["args"]
        Task { @MainActor in
            var p: JSON = ["server": JSON(server), "id": JSON(id)]
            do {
                let r: JSON
                switch tool {
                case "workspace_open_table": r = try await openTable(server, args)
                case "workspace_run_sql": r = try await runSQL(server, args)
                case "workspace_update_view": r = try await updateView(server, args)
                case "workspace_read_view": r = readView(server, args)
                default:
                    p["error"] = JSON(tr("mac.agent.toolUnsupported", ["tool": tool]))
                    _ = try? await Core.shared.call("client_result", p)
                    return
                }
                p["result"] = r
            } catch let e as ToolError {
                // 业务错误放在 result.error，不抛异常（spec §16.5.1）
                p["result"] = ["error": JSON(e.message)]
            } catch {
                p["result"] = ["error": JSON(errorText(error))]
            }
            _ = try? await Core.shared.call("client_result", p)
        }
    }

    private static func checkVisible(_ connId: String?, _ visible: JSON) throws {
        guard let list = visible.array else { return }
        guard let c = connId, list.contains(where: { $0.str == c }) else { throw ToolError(message: tr("wstools.notVisible")) }
    }

    private static func conn(_ server: String, _ id: String, _ visible: JSON) async throws -> (Conn, String) {
        try checkVisible(id, visible)
        guard let c = await Store.shared.findConn(server, id) else { throw ToolError(message: tr("wstools.noConn", ["id": id])) }
        return (c, c.workspaceId.isEmpty ? (Store.shared.context?.ws ?? "") : c.workspaceId)
    }

    private static func waitController<T: TabController>(_ tab: WorkspaceTab, _ type: T.Type) async throws -> T {
        let end = Date().addingTimeInterval(20)
        while true {
            if let c = tab.controller as? T {
                _ = c.view // 确保加载
                return c
            }
            if TabManager.shared.tab(tab.id) == nil { throw ToolError(message: tr("wstools.tabClosed")) }
            if Date() > end { throw ToolError(message: tr("wstools.timeout")) }
            try await Task.sleep(nanoseconds: 80_000_000)
        }
    }

    /// 等数据标签（表格或驱动的数据视图，例如 Redis 键视图）的控制器建好
    private static func waitDataTab(_ tab: WorkspaceTab) async throws -> DataTab {
        let end = Date().addingTimeInterval(20)
        while true {
            if let c = tab.controller as? DataTab {
                _ = c.view
                return c
            }
            if tab.controller != nil { throw ToolError(message: tr("wstools.notTable")) }
            if TabManager.shared.tab(tab.id) == nil { throw ToolError(message: tr("wstools.tabClosed")) }
            if Date() > end { throw ToolError(message: tr("wstools.timeout")) }
            try await Task.sleep(nanoseconds: 80_000_000)
        }
    }

    private static func pickColumns(_ s: JSON, _ want: [String]?) -> (JSON, JSON) {
        let cols = s["columns"].stringArray
        let sample = JSON(s["visible_rows_sample"]["rows"].arrayValue.prefix(sampleRows).map { $0 })
        guard let want, !want.isEmpty else { return (JSON(cols), sample) }
        let idx = want.compactMap { w in cols.firstIndex { $0.lowercased() == w.lowercased() } }
        guard !idx.isEmpty else { return (JSON(cols), sample) }
        return (JSON(idx.map { cols[$0] }), .array(sample.arrayValue.map { r in .array(idx.map { r[$0] }) }))
    }

    private static func tableSummary(_ t: DataTab, _ want: [String]?) -> JSON {
        let s = t.readState(maxRows: sampleRows)
        var out: JSON = ["tab_id": JSON(t.tab.id), "connection_id": JSON(t.tab.connectionId), "db": s["db"], "table": s["table"], "where": s["where"], "order_by": s["order_by"]]
        if !s["error"].isNull { out["rows_loaded"] = 0; out["error"] = s["error"]; return out }
        let (cols, sample) = pickColumns(s, want)
        out["offset"] = s["offset"]
        out["rows_loaded"] = s["total_loaded"]
        out["has_more"] = JSON(s["has_more"].boolValue)
        out["columns"] = cols
        out["sample"] = sample
        return out
    }

    static func openTable(_ server: String, _ a: JSON) async throws -> JSON {
        guard !a["connection_id"].str.isEmpty, !a["table"].str.isEmpty else { throw ToolError(message: tr("wstools.badArgs")) }
        let (c, ws) = try await conn(server, a["connection_id"].str, a["visible_connections"])
        let lang = Store.shared.server(server)?.language(of: c) ?? ""
        let db = a["db"].str.isEmpty ? (dialectOf(lang) == "sqlite" ? "main" : "") : a["db"].str
        let want = a["columns"].array.map { $0.map { $0.str } }
        var extra: JSON = [:]
        if !a["where"].isNull { extra["where"] = a["where"] }
        if !a["order_by"].isNull { extra["orderBy"] = a["order_by"] }
        let key = "table:\(server):\(c.id)::\(db):\(a["table"].str)"
        if let ex = TabManager.shared.tabs.first(where: { $0.key == key }), let t = ex.controller as? DataTab, t.isViewLoaded {
            // 已经打开：激活后改条件并等加载完成
            TabManager.shared.activate(ex.id)
            ex.fromAI = true
            let changing = (!a["where"].isNull && a["where"].str != t.currentWhere) || (!a["order_by"].isNull && a["order_by"].str != t.currentOrder)
            if changing {
                do { try await t.updateForAI(where: a["where"].string, orderBy: a["order_by"].string, scrollToRow: nil) } catch { throw ToolError(message: errorText(error)) }
            } else { await t.waitLoaded() }
            return tableSummary(t, want)
        }
        let tab = Open.table(server, ws, c, db: db, table: a["table"].str, extra: extra, fromAI: true)
        let t = try await waitDataTab(tab)
        await t.waitLoaded()
        return tableSummary(t, want)
    }

    static func runSQL(_ server: String, _ a: JSON) async throws -> JSON {
        let sql = a["sql"].str
        guard !a["connection_id"].str.isEmpty, !sql.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { throw ToolError(message: tr("wstools.badArgs")) }
        let (c, ws) = try await conn(server, a["connection_id"].str, a["visible_connections"])
        let lang = Store.shared.server(server)?.language(of: c) ?? "sql:mysql"
        // 按语言分类（核心 lang.classify，§8.8）：一律禁止的直接拒绝；非只读的请用户确认（真正的只读保证仍在服务端）
        let ns = sql as NSString
        var writes: [String] = []
        if let r = try? await Core.shared.call("lang.classify", ["language": JSON(lang), "text": JSON(sql)]) {
            for st in r["statements"].arrayValue {
                let s0 = st["start"].intValue, e0 = st["end"].intValue
                let text = s0 >= 0 && e0 <= ns.length && e0 > s0 ? ns.substring(with: NSRange(location: s0, length: e0 - s0)) : sql
                if st["forbidden"].boolValue { throw ToolError(message: st["reason"].string ?? tr("wstools.rejected")) }
                if !st["read_only"].boolValue { writes.append(text) }
            }
        } else if !isReadOnlySQL(sql) {
            writes = [sql]
        }
        // 写语句：服务端已按档位审批过的带 approved:true；否则在这里请用户确认
        if !writes.isEmpty && !(a["approved"].boolValue || a["confirmed"].boolValue) {
            let preview = writes.joined(separator: ";\n")
            let ok = await Dialogs.confirm(tr(c.isProd ? "wstools.confirmProdTitle" : "wstools.confirmTitle", ["name": c.name]),
                                           message: tr("wstools.confirmHint", n: writes.count) + "\n\n" + (preview.count > 800 ? String(preview.prefix(800)) + "…" : preview),
                                           ok: tr("wstools.run"), danger: true)
            if !ok { throw ToolError(message: tr("wstools.rejected")) }
        }
        let tab = Open.console(server, ws, c, db: a["db"].str, sql: sql, fromAI: true, title: a["title"].string)
        let ct = try await waitController(tab, ConsoleTab.self)
        guard let results = await ct.runForAI(sql) else { throw ToolError(message: tr("wstools.busy")) }
        let s = ct.readState(maxRows: sampleRows)
        _ = results
        return ["tab_id": JSON(tab.id), "title": JSON(tab.title), "connection_id": JSON(c.id), "db": s["db"], "in_tx": s["in_tx"],
                "results": .array(s["results"].arrayValue.map { r in
                    ["kind": r["kind"], "statement": r["statement"], "columns": r["columns"], "rows_loaded": r["rows_loaded"], "affected": JSON(r["affected"].intValue),
                     "error": r["error"].str.isEmpty ? .null : r["error"], "duration_ms": JSON(r["duration_ms"].intValue), "sample": r["sample"]]
                })]
    }

    static func updateView(_ server: String, _ a: JSON) async throws -> JSON {
        let tm = TabManager.shared
        guard let tab = a["tab_id"].string.flatMap({ tm.tab($0) }) ?? tm.active else { throw ToolError(message: tr("wstools.noTab")) }
        try checkVisible(tab.connectionId, a["visible_connections"])
        guard tab.kind == "table", let t = tab.controller as? DataTab else { throw ToolError(message: tr("wstools.notTable")) }
        _ = t.view
        await t.waitLoaded()
        let changing = (!a["where"].isNull && a["where"].str != t.currentWhere) || (!a["order_by"].isNull && a["order_by"].str != t.currentOrder)
        let row = a["goto_row"].int ?? a["scroll_to_row"].int
        tm.activate(tab.id)
        tab.fromAI = true
        if changing || row != nil {
            let s = t.readState(maxRows: 1)
            let r = row.map { max(0, $0 - 1 - s["offset"].intValue) }
            do { try await t.updateForAI(where: changing ? a["where"].string : nil, orderBy: changing ? a["order_by"].string : nil, scrollToRow: r) } catch { throw ToolError(message: errorText(error)) }
        }
        return tableSummary(t, a["columns"].array.map { $0.map { $0.str } })
    }

    static func readView(_ server: String, _ a: JSON) -> JSON {
        let tm = TabManager.shared
        guard let tab = a["tab_id"].string.flatMap({ tm.tab($0) }) ?? tm.active else { return ["tab_id": .null, "kind": .null, "error": JSON(tr("wstools.noTab"))] }
        if let list = a["visible_connections"].array, !tab.connectionId.isEmpty, !list.contains(where: { $0.str == tab.connectionId }) {
            return ["tab_id": JSON(tab.id), "kind": JSON(tab.kind), "error": JSON(tr("wstools.notVisible"))]
        }
        let max = Swift.max(1, Swift.min(maxRows, a["max_rows"].int ?? sampleRows))
        guard let c = tab.controller else { return ["tab_id": JSON(tab.id), "kind": JSON(tab.kind), "title": JSON(tab.title)] }
        var s = c.readState(maxRows: max)
        if tab.kind == "console" {
            s["table"] = .null; s["where"] = .null; s["order_by"] = .null
            s["results"] = .array(s["results"].arrayValue.map { r in
                ["kind": r["kind"], "statement": r["statement"], "columns": r["columns"], "rows_loaded": r["rows_loaded"], "affected": r["affected"], "error": r["error"]]
            })
        }
        return s
    }

    // MARK: 只读判断（只用于确认提示；真正的只读强制在数据库会话层）。宁可把只读误判成写入。

    private static let read: Set<String> = ["select", "show", "describe", "desc", "explain", "values", "table", "use", "help"]
    private static let readPragmas: Set<String> = ["table_info", "table_xinfo", "table_list", "index_list", "index_info", "index_xinfo", "foreign_key_list", "foreign_key_check",
                                                   "integrity_check", "quick_check", "compile_options", "database_list", "collation_list", "function_list", "module_list", "pragma_list",
                                                   "page_count", "page_size", "freelist_count", "encoding", "user_version", "schema_version", "journal_mode", "foreign_keys", "application_id", "data_version"]

    static func stripLeading(_ sql: String) -> String {
        var s = Substring(sql)
        while true {
            let t = s.drop { $0.isWhitespace }
            if t.hasPrefix("--") || t.hasPrefix("#") {
                if let i = t.firstIndex(of: "\n") { s = t[t.index(after: i)...] } else { return "" }
                continue
            }
            if t.hasPrefix("/*") && !t.hasPrefix("/*!") {
                if let r = t.range(of: "*/") { s = t[r.upperBound...] } else { return "" }
                continue
            }
            return String(t)
        }
    }

    static func isReadOnlySQL(_ sql: String) -> Bool {
        let s = stripLeading(sql)
        let kw = String(s.prefix { $0.isLetter }).lowercased()
        guard !kw.isEmpty else { return false }
        let risky = s.range(of: "\\binto\\s+(outfile|dumpfile|@)|\\bfor\\s+update\\b|\\block\\s+in\\s+share\\s+mode\\b", options: [.regularExpression, .caseInsensitive]) != nil
        if kw == "with" { return s.range(of: "\\b(insert|update|delete|replace|merge)\\b", options: [.regularExpression, .caseInsensitive]) == nil && !risky }
        if kw == "select" { return !risky }
        if kw == "pragma" {
            guard let m = s.range(of: "^pragma\\s+(\\w+\\.)?(\\w+)", options: [.regularExpression, .caseInsensitive]) else { return false }
            let name = String(s[m]).components(separatedBy: CharacterSet(charactersIn: " .")).last?.lowercased() ?? ""
            return readPragmas.contains(name) && !s.contains("=")
        }
        return read.contains(kw)
    }
}

/// 智能体工具能驱动的数据标签：表格标签与驱动的数据视图（例如 Redis 键视图）。
/// open_table / update_view 通过它等加载、改条件、读当前条件，不关心具体是哪种视图。
protocol DataTab: TabController {
    /// 等当前这次加载完成
    func waitLoaded() async
    /// 改条件（where / 排序）后重新加载，可选滚到某行
    func updateForAI(where w: String?, orderBy o: String?, scrollToRow: Int?) async throws
    var currentWhere: String { get }
    var currentOrder: String { get }
}

extension TableTab: DataTab {}
