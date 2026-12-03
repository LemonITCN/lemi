import AppKit

/// 主工作区的一个标签（docs/desktop.md §9.2）。每个标签都带 server 字段，本机与多台服务器的标签可以同时开着。
public final class WorkspaceTab {
    public let id: String
    public let kind: String
    public var title: String { didSet { TabManager.shared.changed.emit() } }
    public let server: String
    public var workspace: String
    public var connectionId: String
    /// 去重键：同一个键只开一个标签（例如同一张表）
    public var key: String?
    public var params: JSON
    public var dirty = false { didSet { if dirty != oldValue { TabManager.shared.changed.emit() } } }
    public var fromAI = false { didSet { if fromAI != oldValue { TabManager.shared.changed.emit() } } }
    public internal(set) var controller: TabController?

    init(id: String, kind: String, title: String, server: String, workspace: String, connectionId: String, key: String?, params: JSON) {
        self.id = id; self.kind = kind; self.title = title; self.server = server; self.workspace = workspace
        self.connectionId = connectionId; self.key = key; self.params = params
    }

    public var conn: Conn? { Store.shared.server(server)?.conn(connectionId) }
    public var isProd: Bool { conn?.isProd ?? false }
}

/// 标签页内容的基类（NSViewController，在响应链里接菜单命令）。
open class TabController: NSViewController {
    public let tab: WorkspaceTab

    public init(tab: WorkspaceTab) {
        self.tab = tab
        super.init(nibName: nil, bundle: nil)
    }
    public required init?(coder: NSCoder) { fatalError() }

    public var serverInfo: ServerInfo? { Store.shared.server(tab.server) }
    public var conn: Conn? { tab.conn }
    public var language: String {
        guard let s = serverInfo, let c = conn else { return "sql:mysql" }
        return s.language(of: c)
    }
    public var dialect: String { dialectOf(language) }
    public var driverInfo: DriverInfo? { conn.flatMap { serverInfo?.driver($0.driver) } }

    /// 连接列表可能还没加载（启动时恢复的标签）：等它就绪。
    public func ensureConn() async -> Conn? {
        if let c = conn { return c }
        _ = try? await Store.shared.loadConns(tab.server, tab.workspace)
        return await Store.shared.findConn(tab.server, tab.connectionId)
    }

    open func activated() {}
    /// workspace_read_view 读到的状态（spec §16.5.1）
    open func readState(maxRows: Int) -> JSON {
        ["tab_id": JSON(tab.id), "kind": JSON(tab.kind), "title": JSON(tab.title), "connection_id": JSON(tab.connectionId),
         "db": tab.params["database"], "table": tab.params["table"].isNull ? tab.params["name"] : tab.params["table"],
         "where": .null, "order_by": .null, "sql": .null,
         "selection": ["rows": [], "columns": [], "cells": []], "visible_rows_sample": ["columns": [], "rows": []], "total_loaded": 0]
    }
    /// 关闭前确认（有未提交的改动、未提交的事务）
    open func confirmClose() async -> Bool { true }
    /// 关闭时清理（关会话）
    open func closed() {}
    /// 保存起来、下次启动恢复用的参数
    open func persistParams() -> JSON { tab.params }
    /// 退出前要列出的未完成事项
    open var pendingWork: String? { nil }

    public func setParam(_ k: String, _ v: JSON) {
        tab.params[k] = v
        TabManager.shared.schedulePersist()
    }
}

/// 标签类型注册：第一轮有 console / table / designer / ddl / erd；第二轮（监控、账号、报告、Redis 键…）在这里加。
public enum TabRegistry {
    struct Entry { let icon: String; let make: (WorkspaceTab) -> TabController }
    static var entries: [String: Entry] = [:]
    public static func register(_ kind: String, icon: String, _ make: @escaping (WorkspaceTab) -> TabController) {
        entries[kind] = Entry(icon: icon, make: make)
    }
    static func icon(_ kind: String) -> String { entries[kind]?.icon ?? "page" }
}

public final class TabManager {
    public static let shared = TabManager()
    public private(set) var tabs: [WorkspaceTab] = []
    public private(set) var activeID: String?
    public let changed = Signal<Void>()
    public let activeChanged = Signal<Void>()
    private let persistDebounce = Debouncer(ms: 600)
    private var seq = 0
    /// 自测时不写设置
    public var persistEnabled = true

    private init() {}

    public var active: WorkspaceTab? { tabs.first { $0.id == activeID } }
    public func tab(_ id: String) -> WorkspaceTab? { tabs.first { $0.id == id } }

    private func newID() -> String {
        seq += 1
        return "t" + String(Int(Date().timeIntervalSince1970 * 1000), radix: 36) + String(seq, radix: 36)
    }

    @discardableResult
    public func open(kind: String, server: String, workspace: String, connectionId: String, params: JSON, title: String,
                     key: String? = nil, fromAI: Bool = false, activate: Bool = true, mergeParams: Bool = true) -> WorkspaceTab {
        if let k = key, let ex = tabs.first(where: { $0.key == k }) {
            if mergeParams { for (pk, pv) in params.object?.pairs ?? [] { ex.params[pk] = pv } }
            if !title.isEmpty { ex.title = title }
            if fromAI { ex.fromAI = true }
            if activate { self.activate(ex.id) }
            return ex
        }
        let t = WorkspaceTab(id: newID(), kind: kind, title: title, server: server, workspace: workspace, connectionId: connectionId, key: key, params: params)
        t.fromAI = fromAI
        let idx = tabs.firstIndex { $0.id == activeID }.map { $0 + 1 } ?? tabs.count
        tabs.insert(t, at: idx)
        if let e = TabRegistry.entries[kind] { t.controller = e.make(t) }
        changed.emit()
        if activate { self.activate(t.id) }
        schedulePersist()
        return t
    }

    public func activate(_ id: String) {
        guard tabs.contains(where: { $0.id == id }) else { return }
        activeID = id
        if let t = active { Store.shared.setContext(server: t.server, ws: t.workspace) }
        activeChanged.emit()
        changed.emit()
        active?.controller?.activated()
        schedulePersist()
    }

    /// 关闭标签：有未提交的改动时先确认。
    @discardableResult
    public func close(_ id: String, force: Bool = false) async -> Bool {
        guard let t = tab(id) else { return true }
        if !force, let c = t.controller, !(await c.confirmClose()) { return false }
        remove(t)
        return true
    }

    private func remove(_ t: WorkspaceTab) {
        guard let i = tabs.firstIndex(where: { $0 === t }) else { return }
        t.controller?.closed()
        t.controller?.view.removeFromSuperview()
        tabs.remove(at: i)
        if activeID == t.id {
            activeID = tabs.isEmpty ? nil : tabs[min(i, tabs.count - 1)].id
            activeChanged.emit()
            active?.controller?.activated()
        }
        changed.emit()
        schedulePersist()
    }

    public func closeOthers(_ id: String) async {
        for t in tabs where t.id != id { if !(await close(t.id)) { break } }
        activate(id)
    }

    public func closeAll() async {
        for t in tabs { if !(await close(t.id)) { break } }
    }

    /// 连接被删除时关闭它的标签。
    public func closeFor(server: String, connection: String) {
        for t in tabs where t.server == server && t.connectionId == connection { remove(t) }
    }

    /// 对象被删除、改名后关闭打开着它的标签（不询问未保存的改动：对象已经不在了）
    public func closeWhere(_ match: (WorkspaceTab) -> Bool) {
        for t in tabs where match(t) { remove(t) }
    }

    public func move(from: Int, to: Int) {
        guard from != to, tabs.indices.contains(from), tabs.indices.contains(to) else { return }
        let t = tabs.remove(at: from)
        tabs.insert(t, at: to)
        changed.emit()
        schedulePersist()
    }

    public func next(_ d: Int) {
        guard let i = tabs.firstIndex(where: { $0.id == activeID }), !tabs.isEmpty else { return }
        activate(tabs[(i + d + tabs.count) % tabs.count].id)
    }

    // MARK: 恢复

    public func schedulePersist() {
        guard persistEnabled else { return }
        persistDebounce.call { [weak self] in self?.persist() }
    }

    /// 按「服务器/工作空间」把打开的标签存进客户端设置的 tabs（docs/desktop.md §9.6）；没有标签的组删掉。
    private func persist() {
        guard persistEnabled, ClientSettings.shared.restoreTabs else { return }
        var groups: [String: [JSON]] = [:]
        var order: [String] = []
        for (i, t) in tabs.enumerated() {
            let g = t.server + "/" + t.workspace
            if groups[g] == nil { order.append(g) }
            groups[g, default: []].append(["kind": JSON(t.kind), "title": JSON(t.title), "connection_id": JSON(t.connectionId), "key": JSON(t.key),
                                           "params": t.controller?.persistParams() ?? t.params, "order": JSON(i), "active": JSON(t.id == activeID)])
        }
        var patch = JSONObject()
        for k in ClientSettings.shared.raw["tabs"].keys where groups[k] == nil { patch[k] = .null }
        for g in order { patch[g] = ["list": .array(groups[g]!)] }
        guard !patch.isEmpty else { return }
        for (k, v) in patch.pairs { ClientSettings.shared.setEntry("tabs", k, v) }
    }

    /// 启动时恢复上次的标签（restore_tabs）。
    public func restore() {
        guard ClientSettings.shared.restoreTabs, tabs.isEmpty else { return }
        var all: [(Int, String, String, JSON)] = []
        for (g, v) in ClientSettings.shared.raw["tabs"].object?.pairs ?? [] {
            let parts = g.split(separator: "/", maxSplits: 1).map(String.init)
            guard parts.count == 2, Store.shared.server(parts[0]) != nil else { continue }
            for t in v["list"].arrayValue { all.append((t["order"].intValue, parts[0], parts[1], t)) }
        }
        var last: WorkspaceTab?
        for (_, server, ws, t) in all.sorted(by: { $0.0 < $1.0 }) {
            guard TabRegistry.entries[t["kind"].str] != nil else { continue }
            var params = t["params"]
            params["autorun"] = false
            let tab = open(kind: t["kind"].str, server: server, workspace: ws, connectionId: t["connection_id"].str,
                           params: params, title: t["title"].str, key: t["key"].string, activate: false)
            if t["active"].boolValue { last = tab }
        }
        if let t = last ?? tabs.first { activate(t.id) }
    }

    /// 退出前要确认的事项（未提交的表格改动、控制台未提交事务）。
    public var pendingWork: [String] { tabs.compactMap { $0.controller?.pendingWork } }
}

/// 打开各类标签（对象树、智能体、标签之间互相跳转共用）。
public enum Open {
    @discardableResult
    public static func console(_ server: String, _ ws: String, _ c: Conn, db: String = "", catalog: String = "", sql: String = "",
                               autorun: Bool = false, fromAI: Bool = false, title: String? = nil) -> WorkspaceTab {
        var p: JSON = ["database": JSON(db), "sql": JSON(sql), "autorun": JSON(autorun)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        return TabManager.shared.open(kind: "console", server: server, workspace: ws, connectionId: c.id, params: p,
                                      title: title ?? (c.name + (db.isEmpty ? "" : " · " + db)), fromAI: fromAI)
    }

    @discardableResult
    public static func table(_ server: String, _ ws: String, _ c: Conn, db: String, table: String, catalog: String = "",
                             extra: JSON = [:], fromAI: Bool = false) -> WorkspaceTab {
        var p: JSON = ["database": JSON(db), "table": JSON(table)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        for (k, v) in extra.object?.pairs ?? [] { p[k] = v }
        return TabManager.shared.open(kind: "table", server: server, workspace: ws, connectionId: c.id, params: p, title: table,
                                      key: "table:\(server):\(c.id):\(catalog):\(db):\(table)", fromAI: fromAI)
    }

    @discardableResult
    public static func designer(_ server: String, _ ws: String, _ c: Conn, db: String, table: String? = nil, catalog: String = "") -> WorkspaceTab {
        var p: JSON = ["database": JSON(db)]
        if let t = table { p["table"] = JSON(t) }
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        if let t = table {
            return TabManager.shared.open(kind: "designer", server: server, workspace: ws, connectionId: c.id, params: p,
                                          title: t + " · " + tr("designer.design"), key: "designer:\(server):\(c.id):\(catalog):\(db):\(t)")
        }
        return TabManager.shared.open(kind: "designer", server: server, workspace: ws, connectionId: c.id, params: p, title: tr("designer.newTable"))
    }

    @discardableResult
    public static func ddl(_ server: String, _ ws: String, _ c: Conn, db: String, kind: String, name: String, catalog: String = "") -> WorkspaceTab {
        var p: JSON = ["database": JSON(db), "kind": JSON(kind), "name": JSON(name)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        return TabManager.shared.open(kind: "ddl", server: server, workspace: ws, connectionId: c.id, params: p, title: name + " · DDL",
                                      key: "ddl:\(server):\(c.id):\(catalog):\(db):\(kind):\(name)")
    }

    /// 非关系库的结构标签（索引、校验规则、映射、设置…），section 定位到分区
    @discardableResult
    public static func structure(_ server: String, _ ws: String, _ c: Conn, db: String, name: String, catalog: String = "", section: String = "") -> WorkspaceTab {
        var p: JSON = ["database": JSON(db), "name": JSON(name), "table": JSON(name), "section": JSON(section)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        let t = TabManager.shared.open(kind: "structure", server: server, workspace: ws, connectionId: c.id, params: p, title: name + " · " + tr("explorer.act.design"),
                                       key: "structure:\(server):\(c.id):\(catalog):\(db):\(name)")
        if !section.isEmpty, t.params["section"].str != section { t.params["section"] = JSON(section); t.controller?.activated() }
        return t
    }

    @discardableResult
    public static func erd(_ server: String, _ ws: String, _ c: Conn, db: String, catalog: String = "", tables: [String]? = nil) -> WorkspaceTab {
        var p: JSON = ["database": JSON(db)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        if let t = tables { p["tables"] = JSON(t) }
        return TabManager.shared.open(kind: "erd", server: server, workspace: ws, connectionId: c.id, params: p, title: db + " · ER",
                                      key: "erd:\(server):\(c.id):\(catalog):\(db)")
    }
}
