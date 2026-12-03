import AppKit

/// 左侧对象树（docs/desktop.md §9.2）：服务器 → 工作空间 → 连接 → /nav 对象树。懒加载、搜索过滤、按 actions 词表的右键菜单、
/// 拖动排序与改文件夹、健康状态点。本机与远程服务器的库在同一棵树里混着管理。
final class Sidebar: NSViewController, NSOutlineViewDataSource, NSOutlineViewDelegate, NSSearchFieldDelegate, NSMenuDelegate {
    static weak var shared: Sidebar?

    let outline = NSOutlineView()
    private let search = NSSearchField()
    private var roots: [ServerNode] = []
    private var expandedKeys = Set<String>()
    private var objectsCache: [String: JSON] = [:]
    private var filter: String { search.stringValue.trimmingCharacters(in: .whitespaces).lowercased() }
    private static let dragType = NSPasteboard.PasteboardType("cn.lemonit.lemi.tree")

    override func loadView() {
        Sidebar.shared = self
        let root = NSView()
        let title = NSTextField.label(tr("explorer.title"), font: Theme.font(11, .semibold), color: .secondaryLabelColor)
        let add = IconButton(icon: "plus", tooltip: tr("explorer.newConnection"), size: 14)
        add.handler = { [weak self, weak add] in
            guard let self, let add else { return }
            let m = NSMenu(items: [
                menuItem(tr("explorer.newConnection"), icon: "database") { [weak self] in self?.newConnection(nil) },
                menuItem(tr("server.add"), icon: "server") { ServerSheets.addServer(window: self.view.window) },
            ])
            m.popUp(positioning: nil, at: NSPoint(x: 0, y: add.bounds.height + 2), in: add)
        }
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh"), size: 14) { [weak self] in self?.refreshAll() }
        let head = hstack([title, spacer(), add, refresh], spacing: 2)
        search.placeholderString = tr("explorer.filter")
        search.delegate = self
        search.controlSize = .small
        search.font = Theme.smallFont
        let col = NSTableColumn(identifier: .init("tree"))
        col.resizingMask = .autoresizingMask
        outline.addTableColumn(col)
        outline.outlineTableColumn = col
        outline.headerView = nil
        outline.rowHeight = Theme.rowHeight
        outline.indentationPerLevel = Theme.s(13)
        outline.style = .sourceList
        // 行高与字体跟随界面缩放，不用系统「侧栏图标大小」
        outline.rowSizeStyle = .custom
        outline.dataSource = self
        outline.delegate = self
        outline.target = self
        outline.doubleAction = #selector(doubleClick)
        outline.menu = NSMenu()
        outline.menu?.delegate = self
        outline.registerForDraggedTypes([Sidebar.dragType])
        outline.setDraggingSourceOperationMask(.move, forLocal: true)
        outline.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        // 列宽始终等于侧栏宽度（默认会按展开层级自动改列宽，名称被截断）
        outline.autoresizesOutlineColumn = false
        col.width = 1000
        outline.floatsGroupRows = false
        outline.setAccessibilityLabel(tr("explorer.title"))
        let scroll = NSScrollView()
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        scroll.autohidesScrollers = true
        let v = vstack([padded(head, NSEdgeInsets(top: 6, left: 10, bottom: 0, right: 6)), padded(search, NSEdgeInsets(top: 2, left: 8, bottom: 4, right: 8)), scroll], spacing: 4)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root

        let st = Store.shared
        st.serversChanged.on(self) { [weak self] in self?.serversChanged() }
        st.connsChanged.on(self) { [weak self] (s, w) in self?.connsChanged(s, w) }
        st.healthChanged.on(self) { [weak self] _ in self?.redrawVisible() }
        st.serviceChanged.on(self) { [weak self] _ in self?.redrawVisible() }
        serversChanged()
    }

    override func viewDidLayout() {
        super.viewDidLayout()
        outline.sizeLastColumnToFit()
    }

    // MARK: 数据

    private func serversChanged() {
        let old = Dictionary(uniqueKeysWithValues: roots.map { ($0.id, $0) })
        roots = Store.shared.servers.map { s in
            if let n = old[s.id] {
                // 状态变了：重建子节点（连上后显示工作空间，掉线时显示提示）
                if n.children != nil && (n.children?.first is InfoNode) != !s.isConnected { n.children = nil }
                if s.isConnected, let kids = n.children as? [WorkspaceNode], Set(kids.map { $0.ws }) != Set(s.workspaces.map { $0.id }) { n.children = nil }
                return n
            }
            return ServerNode(s.id)
        }
        outline.reloadData()
        for r in roots where expandedKeys.contains(r.key) || (expandedKeys.isEmpty && r.info?.isLocal == true) { outline.expandItem(r) }
    }

    private func connsChanged(_ server: String, _ ws: String) {
        guard let s = roots.first(where: { $0.id == server }), let wsNode = (s.children as? [WorkspaceNode])?.first(where: { $0.ws == ws }) else { return }
        let oldConns = collectConnNodes(wsNode)
        wsNode.children = buildWorkspaceChildren(wsNode, reuse: oldConns)
        outline.reloadItem(wsNode, reloadChildren: true)
        reexpand(wsNode)
    }

    private func collectConnNodes(_ n: TreeNode) -> [String: ConnNode] {
        var out: [String: ConnNode] = [:]
        for c in n.children ?? [] {
            if let cn = c as? ConnNode { out[cn.connId] = cn }
            if c is FolderNode { out.merge(collectConnNodes(c)) { a, _ in a } }
        }
        return out
    }

    private func buildWorkspaceChildren(_ w: WorkspaceNode, reuse: [String: ConnNode]) -> [TreeNode] {
        guard let s = Store.shared.server(w.sid), let list = s.conns[w.ws] else { return [] }
        let order = ClientSettings.shared.ui("tree_order")["\(w.sid)/\(w.ws)"].stringArray
        let sorted = list.sorted { a, b in
            let ia = order.firstIndex(of: a.id) ?? Int.max, ib = order.firstIndex(of: b.id) ?? Int.max
            return ia != ib ? ia < ib : false
        }
        var folders: [String: FolderNode] = [:]
        var loose: [TreeNode] = []
        for c in sorted {
            let node = reuse[c.id] ?? ConnNode(w.sid, w.ws, c.id)
            if c.folder.isEmpty {
                node.parent = w
                loose.append(node)
            } else {
                let f = folders[c.folder] ?? { let f = FolderNode(w.sid, w.ws, c.folder); f.parent = w; f.children = []; folders[c.folder] = f; return f }()
                node.parent = f
                f.children?.append(node)
            }
        }
        if list.isEmpty { return [InfoNode(tr("explorer.empty"), action: { [weak self] in self?.newConnection(w) })] }
        return folders.keys.sorted().map { folders[$0]! } + loose
    }

    private func load(_ n: TreeNode) {
        guard n.children == nil, !n.loading else { return }
        switch n {
        case let s as ServerNode:
            guard let info = s.info else { return }
            if !info.isConnected {
                s.children = [stateInfoNode(info)]
                outline.reloadItem(s, reloadChildren: true)
                return
            }
            s.children = info.workspaces.map { let w = WorkspaceNode(s.id, $0.id); w.parent = s; return w }
            if s.children?.isEmpty == true { s.children = [InfoNode(tr("mac.tree.noWorkspace"))] }
            outline.reloadItem(s, reloadChildren: true)
            reexpand(s)
            if info.workspaces.count == 1, let w = s.children?.first { outline.expandItem(w) }
        case let w as WorkspaceNode:
            w.loading = true
            refreshRow(w)
            Task {
                do {
                    _ = try await Store.shared.loadConns(w.sid, w.ws)
                    w.children = buildWorkspaceChildren(w, reuse: [:])
                    w.error = nil
                } catch {
                    w.children = [InfoNode(errorText(error), error: true)]
                }
                w.loading = false
                outline.reloadItem(w, reloadChildren: true)
                reexpand(w)
                Task { await Store.shared.loadHealth(w.sid, w.ws) }
            }
        case let c as ConnNode:
            loadNav(c, path: [], cursor: "")
        case let v as NavNode:
            loadNav(v, path: v.path.arrayValue, cursor: "")
        default: break
        }
    }

    private func stateInfoNode(_ info: ServerInfo) -> InfoNode {
        switch info.state {
        case "auth_required": return InfoNode(tr("server.state.auth_required"), action: { [weak self] in ServerSheets.login(server: info.id, window: self?.view.window) })
        case "offline": return InfoNode(tr("server.state.offline"), error: true, action: { Task { _ = try? await Core.shared.call("servers.reconnect", ["id": JSON(info.id)]) } })
        case "connecting": return InfoNode(tr("server.state.connecting"))
        default:
            switch info.errorCode {
            case "tls_untrusted":
                // 证书不受信或变了：点开核对指纹后信任
                let changed = info.errorExtra["changed"].boolValue
                return InfoNode(tr(changed ? "tls.changed_title" : "tls.untrusted_title"), error: true, action: { [weak self] in ServerSheets.trustCertificate(server: info.id, window: self?.view.window) })
            case "version_unsupported":
                return InfoNode(tr("server.version_unsupported", ["version": info.version, "min": Core.shared.hello["min_server_version"].str]), error: true)
            default:
                return InfoNode(info.error.isEmpty ? tr("server.state.error") : info.error, error: true, action: { Task { _ = try? await Core.shared.call("servers.reconnect", ["id": JSON(info.id)]) } })
            }
        }
    }

    /// 读 /nav 的一层；旧版服务器没有 /nav 时用 /databases、/objects 生成同样的节点。
    private func loadNav(_ n: TreeNode, path: [JSON], cursor: String) {
        let (sid, ws, connId): (String, String, String) = {
            if let c = n as? ConnNode { return (c.sid, c.ws, c.connId) }
            let v = n as! NavNode
            return (v.sid, v.ws, v.connId)
        }()
        let catalog = (n as? NavNode)?.catalog ?? ""
        // 非关系库的非根层：过滤框的内容交给服务端按名称过滤（Redis 键模式走 SCAN MATCH，docs/drivers.md §3）
        let serverFilter = serverFilterFor(n, path: path)
        if let nv = n as? NavNode { nv.navFilter = serverFilter }
        n.loading = true
        refreshRow(n)
        Task {
            var query = ["path": JSON(path).encoded(), "limit": "500"]
            if !catalog.isEmpty { query["catalog"] = catalog }
            if !cursor.isEmpty { query["cursor"] = cursor }
            if !serverFilter.isEmpty { query["filter"] = serverFilter }
            var nodes: [JSON] = []
            var next = ""
            do {
                let r = try await API.get(sid, "/connections/\(connId)/nav", query)
                nodes = r["nodes"].arrayValue
                next = r["next_cursor"].str
                n.error = nil
            } catch let e as CoreError where e.status == 404 || e.code == "not_found" || e.code == "http_404" || e.code == "not_supported" {
                do { nodes = try await legacyNav(sid, connId, path) } catch { n.error = errorText(error) }
            } catch {
                n.error = errorText(error)
            }
            var kids: [TreeNode] = cursor.isEmpty ? [] : (n.children ?? []).filter { !($0 is MoreNode) }
            kids += navNodes(nodes, parent: n, sid: sid, ws: ws, connId: connId)
            if let nv = n as? NavNode { nv.nextCursor = next }
            if !next.isEmpty { let m = MoreNode(); m.parent = n; kids.append(m) }
            if let e = n.error, cursor.isEmpty { kids = [InfoNode(e, error: true)]; handleConnError(n, e) }
            n.children = kids
            n.loading = false
            outline.reloadItem(n, reloadChildren: true)
            reexpand(n)
        }
    }

    /// 把 /nav 的节点变成树节点；节点带 children（服务端已经取到的下一层，例如库下的分组文件夹）时一起建好，展开时不再请求。
    private func navNodes(_ list: [JSON], parent: TreeNode, sid: String, ws: String, connId: String) -> [TreeNode] {
        list.map { j in
            let x = NavNode(sid, ws, connId, j)
            x.parent = parent
            if let kids = j["children"].array { x.children = navNodes(kids, parent: x, sid: sid, ws: ws, connId: connId) }
            return x
        }
    }

    private func handleConnError(_ n: TreeNode, _ e: String) {
        // SSH 主机指纹未确认 / 变了：打开连接编辑确认指纹（与网页版一致）
        guard let c = n as? ConnNode, let conn = c.conn, conn.canManage, e.lowercased().contains("ssh") else { return }
        _ = c
    }

    /// 旧接口适配：根层是库；库下按表/视图/存储过程/函数/触发器/事件分组；组下是对象。
    private func legacyNav(_ sid: String, _ connId: String, _ path: [JSON]) async throws -> [JSON] {
        if path.isEmpty {
            let r = try await API.get(sid, "/connections/\(connId)/databases")
            return r["databases"].arrayValue.map { d in
                ["key": d["name"], "path": [d["name"]], "kind": "database", "name": d["name"], "icon": "database", "expandable": true,
                 "detail": JSON(Format.bytes(d["size_bytes"].double)), "actions": JSON(["console", "new_table", "erd", "dump", "run_sql_file", "refresh"]),
                 "ref": ["db": d["name"]]]
            }
        }
        let db = path[0].str
        let ck = "\(sid)/\(connId)/\(db)"
        if path.count == 1 {
            let r = try await API.get(sid, "/connections/\(connId)/databases/\(API.seg(db))/objects")
            objectsCache[ck] = r
            let groups: [(String, String)] = [("tables", "explorer.tables"), ("views", "explorer.views"), ("procedures", "explorer.procedures"),
                                              ("functions", "explorer.functions"), ("triggers", "explorer.triggers"), ("events", "explorer.events")]
            return groups.compactMap { (g, label) in
                let n = r[g].arrayValue.count
                guard n > 0 else { return nil }
                return ["key": JSON("\(db)/\(g)"), "path": [JSON(db), JSON(g)], "kind": "folder", "name": JSON(tr(label)), "icon": "folder",
                        "expandable": true, "detail": JSON(String(n)), "actions": ["refresh"], "ref": ["db": JSON(db)]]
            }
        }
        let g = path[1].str
        let r: JSON
        if let c = objectsCache[ck] { r = c } else { r = try await API.get(sid, "/connections/\(connId)/databases/\(API.seg(db))/objects"); objectsCache[ck] = r }
        let kind = ["tables": "table", "views": "view", "procedures": "procedure", "functions": "function", "triggers": "trigger", "events": "event"][g] ?? "table"
        let actions: [String]
        switch kind {
        case "table": actions = ["data", "console", "design", "ddl", "export", "import", "dump", "truncate", "drop", "copy_name"]
        case "view": actions = ["data", "console", "ddl", "export", "dump", "copy_name"]
        default: actions = ["ddl", "copy_name"]
        }
        return r[g].arrayValue.map { o in
            var detail = ""
            if let rows = o["rows"].int, kind == "table" { detail = Format.count(rows) }
            return ["key": JSON("\(db)/\(g)/\(o["name"].str)"), "path": [JSON(db), JSON(g), o["name"]], "kind": JSON(kind), "name": o["name"], "icon": JSON(kind),
                    "expandable": false, "detail": JSON(detail), "comment": o["comment"], "open": JSON(kind == "table" || kind == "view" ? "data" : "ddl"),
                    "actions": JSON(actions), "ref": ["db": JSON(db), "table": o["name"], "type": JSON(kind)]]
        }
    }

    private func reexpand(_ n: TreeNode) {
        for c in n.children ?? [] where expandedKeys.contains(c.key) && c.expandable { outline.expandItem(c) }
    }

    private func refreshRow(_ n: TreeNode) {
        let r = outline.row(forItem: n)
        if r >= 0, let cell = outline.view(atColumn: 0, row: r, makeIfNecessary: false) as? TreeCell { cell.configure(n) }
    }

    private func redrawVisible() {
        let rows = outline.rows(in: outline.visibleRect)
        for r in rows.location..<NSMaxRange(rows) {
            if let n = outline.item(atRow: r) as? TreeNode, let cell = outline.view(atColumn: 0, row: r, makeIfNecessary: false) as? TreeCell { cell.configure(n) }
        }
    }

    /// DDL、导入、删表之后刷新某个连接的对象树（保留展开状态）。
    static func invalidate(server: String, connection: String) {
        guard let s = shared else { return }
        s.objectsCache = s.objectsCache.filter { !$0.key.hasPrefix("\(server)/\(connection)/") }
        for r in s.roots where r.id == server {
            for c in s.allConnNodes(r) where c.connId == connection && c.children != nil {
                c.children = nil
                s.outline.reloadItem(c, reloadChildren: true)
                if s.outline.isItemExpanded(c) { s.load(c) }
            }
        }
    }

    /// 只刷新某个库下面的层（例如 Redis 改名、删键后），不收起整条连接；找不到这个库的节点时按整条连接处理
    static func refresh(server: String, connection: String, db: String) {
        guard let s = shared else { return }
        var found = false
        for r in s.roots where r.id == server {
            for c in s.allConnNodes(r) where c.connId == connection {
                for case let n as NavNode in c.children ?? [] where n.kind == "database" && n.db == db {
                    found = true
                    guard n.children != nil else { continue }
                    n.children = nil
                    s.outline.reloadItem(n, reloadChildren: true)
                    if s.outline.isItemExpanded(n) { s.load(n) }
                }
            }
        }
        if !found { invalidate(server: server, connection: connection) }
    }

    private func allConnNodes(_ n: TreeNode) -> [ConnNode] {
        var out: [ConnNode] = []
        for c in n.children ?? [] {
            if let cn = c as? ConnNode { out.append(cn) } else if !(c is NavNode) { out += allConnNodes(c) }
        }
        return out
    }

    func refreshAll() {
        objectsCache.removeAll()
        Task {
            await Store.shared.reloadServers()
            for r in roots {
                r.children = nil
                for w in Store.shared.server(r.id)?.workspaces ?? [] { _ = try? await Store.shared.loadConns(r.id, w.id, force: true) }
            }
            outline.reloadData()
            for r in roots where expandedKeys.contains(r.key) { outline.expandItem(r) }
        }
    }

    // MARK: 过滤

    func controlTextDidChange(_ obj: Notification) {
        outline.reloadData()
        if !filter.isEmpty { for r in roots { expandMatches(r) } } else { for r in roots where expandedKeys.contains(r.key) { outline.expandItem(r) } }
        // 停下 300 ms 后：非关系库展开着的层按新的过滤条件重新取
        filterDebounce.call { [weak self] in self?.refetchFiltered() }
    }

    private let filterDebounce = Debouncer(ms: 300)

    /// 过滤框原文（不转小写，交给服务端）
    private var rawFilter: String { search.stringValue.trimmingCharacters(in: .whitespaces) }

    /// 这一层要带给服务端的过滤条件：非关系库的非根层用过滤框的内容，其余不带（同网页版 serverFilter）
    private func serverFilterFor(_ n: TreeNode, path: [JSON]) -> String {
        guard let v = n as? NavNode, !path.isEmpty, let conn = v.conn, !isRelational(v.sid, conn) else { return "" }
        return rawFilter
    }

    /// 按别的过滤条件取过的层：展开着的重新取，没展开的清掉（下次展开再取）
    private func refetchFiltered() {
        func walk(_ n: TreeNode) {
            for c in n.children ?? [] {
                if let v = c as? NavNode, v.children != nil, v.expandable, v.navFilter != serverFilterFor(v, path: v.path.arrayValue) {
                    v.children = nil
                    v.nextCursor = ""
                    outline.reloadItem(v, reloadChildren: true)
                    if outline.isItemExpanded(v) { load(v) }
                    continue
                }
                walk(c)
            }
        }
        for r in roots { walk(r) }
    }

    private func matches(_ n: TreeNode) -> Bool {
        if filter.isEmpty { return true }
        if n.title.lowercased().contains(filter) { return true }
        return (n.children ?? []).contains { matches($0) }
    }

    private func visibleChildren(_ n: TreeNode?) -> [TreeNode] {
        guard let n else { return roots }
        let kids = n.children ?? []
        if filter.isEmpty || n is NavNode { return kids }
        // 过滤：连接名或已加载的对象名匹配（父节点名匹配时显示全部子节点）
        if n.title.lowercased().contains(filter) && !(n is ServerNode) && !(n is WorkspaceNode) { return kids }
        return kids.filter { matches($0) }
    }

    private func expandMatches(_ n: TreeNode) {
        guard n.children != nil else { return }
        outline.expandItem(n)
        for c in visibleChildren(n) where c.children != nil && !(c is NavNode && c.title.lowercased().contains(filter)) { expandMatches(c) }
    }

    // MARK: 数据源

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { visibleChildren(item as? TreeNode).count }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { visibleChildren(item as? TreeNode)[index] }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { (item as? TreeNode)?.expandable ?? false }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? TreeNode else { return nil }
        let cell = (o.makeView(withIdentifier: .init("TreeCell"), owner: nil) as? TreeCell) ?? TreeCell()
        cell.identifier = .init("TreeCell")
        cell.configure(n)
        return cell
    }

    func outlineView(_ o: NSOutlineView, heightOfRowByItem item: Any) -> CGFloat { Theme.rowHeight }

    func outlineViewItemWillExpand(_ notification: Notification) {
        guard let n = notification.userInfo?["NSObject"] as? TreeNode else { return }
        expandedKeys.insert(n.key)
        if n.children == nil { load(n) }
    }

    func outlineViewItemDidCollapse(_ notification: Notification) {
        if let n = notification.userInfo?["NSObject"] as? TreeNode { expandedKeys.remove(n.key) }
    }

    func outlineViewSelectionDidChange(_ notification: Notification) {
        guard let n = outline.item(atRow: outline.selectedRow) as? TreeNode else { return }
        if let ws = workspaceOf(n) { Store.shared.setContext(server: n.server, ws: ws) }
        (view.window?.windowController as? MainWindowController)?.updateTitle()
    }

    private func workspaceOf(_ n: TreeNode) -> String? {
        switch n {
        case let w as WorkspaceNode: return w.ws
        case let f as FolderNode: return f.ws
        case let c as ConnNode: return c.ws
        case let v as NavNode: return v.ws
        case let s as ServerNode: return s.info?.workspaces.first?.id
        default: return n.parent.flatMap { workspaceOf($0) }
        }
    }

    var selectedNode: TreeNode? { outline.item(atRow: outline.selectedRow) as? TreeNode }

    /// 在对象树里找到并选中一个连接：依次展开服务器、工作空间、文件夹（工作空间的连接是异步加载的，等它加载完），
    /// expand 为 true 时再展开连接本身（打开本机 SQLite 文件后直接看到库与表）。
    func reveal(server: String, ws: String, connId: String, expand: Bool) async {
        guard isViewLoaded, let s = roots.first(where: { $0.id == server }) else { return }
        if !outline.isItemExpanded(s) { outline.expandItem(s) }
        guard let w = s.children?.compactMap({ $0 as? WorkspaceNode }).first(where: { $0.ws == ws }) else { return }
        if !outline.isItemExpanded(w) { outline.expandItem(w) }
        for _ in 0..<100 where w.children == nil || w.loading { try? await Task.sleep(nanoseconds: 50_000_000) }
        if collectConnNodes(w)[connId] == nil {
            // 刚建的连接：重新取连接清单（connsChanged 会重建工作空间的子节点）
            _ = try? await Store.shared.loadConns(server, ws, force: true)
        }
        guard let c = collectConnNodes(w)[connId] else { return }
        if let f = c.parent as? FolderNode, !outline.isItemExpanded(f) { outline.expandItem(f) }
        let row = outline.row(forItem: c)
        guard row >= 0 else { return }
        outline.selectRowIndexes([row], byExtendingSelection: false)
        outline.scrollRowToVisible(row)
        if expand { outline.expandItem(c) }
        view.window?.makeFirstResponder(outline)
    }

    // MARK: 双击与菜单

    @objc private func doubleClick() {
        guard let n = outline.item(atRow: outline.clickedRow) as? TreeNode else { return }
        switch n {
        case let v as NavNode:
            if let open = v.node["open"].string, !open.isEmpty { perform(open, v) } else if v.expandable { toggle(v) }
        case is MoreNode:
            if let p = n.parent as? NavNode { loadNav(p, path: p.path.arrayValue, cursor: p.nextCursor) }
        case let i as InfoNode: i.action?()
        default: toggle(n)
        }
    }

    private func toggle(_ n: TreeNode) {
        if outline.isItemExpanded(n) { outline.collapseItem(n) } else { outline.expandItem(n) }
    }

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        guard let n = outline.item(atRow: outline.clickedRow) as? TreeNode else { return }
        for i in items(for: n) { menu.addItem(i) }
    }

    private func items(for n: TreeNode) -> [NSMenuItem] {
        switch n {
        case let s as ServerNode: return serverMenu(s)
        case let w as WorkspaceNode:
            return [menuItem(tr("explorer.newConnection"), icon: "plus") { [weak self] in self?.newConnection(w) },
                    menuItem(tr("common.refresh"), icon: "refresh") { Task { _ = try? await Store.shared.loadConns(w.sid, w.ws, force: true) } },
                    .separator(),
                    menuItem(tr("shell.workspaceSettings"), icon: "settings") { PreferencesWindowController.show(page: "workspace", server: w.sid) }]
        case let f as FolderNode:
            return [menuItem(tr("explorer.newConnection"), icon: "plus") { [weak self] in self?.newConnection(WorkspaceNode(f.sid, f.ws), folder: f.name) }]
        case let c as ConnNode: return connMenu(c)
        case let v as NavNode: return navMenu(v)
        default: return []
        }
    }

    private func serverMenu(_ s: ServerNode) -> [NSMenuItem] {
        guard let info = s.info else { return [] }
        var out: [NSMenuItem] = []
        if info.isConnected, let ws = info.workspaces.first {
            out.append(menuItem(tr("explorer.newConnection"), icon: "plus") { [weak self] in self?.newConnection(WorkspaceNode(s.id, ws.id)) })
        }
        if !info.isLocal {
            if info.state == "auth_required" || info.user.isNull {
                out.append(menuItem(tr("auth.login"), icon: "user") { [weak self] in ServerSheets.login(server: s.id, window: self?.view.window) })
            } else {
                out.append(menuItem(tr("auth.logout"), icon: "logout") { Task { await Store.shared.logout(s.id) } })
            }
            out.append(menuItem(tr("server.reconnect"), icon: "refresh") { Task { _ = try? await Core.shared.call("servers.reconnect", ["id": JSON(s.id)]) } })
            out.append(.separator())
            out.append(menuItem(tr("server.edit"), icon: "edit") { [weak self] in ServerSheets.edit(server: s.id, window: self?.view.window) })
            out.append(menuItem(tr("server.remove"), icon: "trash", danger: true) { [weak self] in ServerSheets.remove(server: s.id, window: self?.view.window) })
        } else {
            out.append(menuItem(tr("service.title"), icon: "globe") { PreferencesWindowController.show(page: "service", server: "local") })
        }
        out.append(.separator())
        out.append(menuItem(tr("common.refresh"), icon: "refresh") { [weak self] in self?.refreshAll() })
        return out
    }

    /// 连接右键菜单里由其他模块加的项（同网页版 registerTreeAction）
    static var connMenuExtras: [(ConnNode, Conn) -> [NSMenuItem]] = []

    private func connMenu(_ c: ConnNode) -> [NSMenuItem] {
        guard let conn = c.conn else { return [] }
        var out: [NSMenuItem] = [
            menuItem(tr("explorer.newConsole"), icon: "terminal") { Open.console(c.sid, c.ws, conn) },
            menuItem(tr("common.refresh"), icon: "refresh") { Sidebar.invalidate(server: c.sid, connection: c.connId) },
            menuItem(tr("explorer.test"), icon: "plug") { [weak self] in self?.testConnection(c) },
        ]
        // 其他模块加的项（健康状态、备份……）
        let extras = Sidebar.connMenuExtras.flatMap { $0(c, conn) }
        if !extras.isEmpty { out.append(.separator()); out += extras }
        if conn.canManage {
            out.append(.separator())
            out.append(menuItem(tr("common.edit"), icon: "edit") { [weak self] in ConnectionEditor.present(server: c.sid, workspace: c.ws, conn: conn, window: self?.view.window) })
            out.append(menuItem(tr("mac.tree.moveToFolder"), icon: "folder") { [weak self] in self?.moveToFolder(c) })
            out.append(menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.deleteConnection(c) })
        }
        return out
    }

    private func navMenu(_ v: NavNode) -> [NSMenuItem] {
        guard let conn = v.conn else { return [] }
        if !isRelational(v.sid, conn) { return vocabMenu(v, conn) }
        var out: [NSMenuItem] = []
        let acts = v.actions
        func add(_ a: String, _ title: String, _ icon: String, danger: Bool = false) {
            guard acts.contains(a) else { return }
            if a == "import" || a == "truncate" || a == "drop" || a == "run_sql_file" || a == "new_table" || a == "design" { if !conn.canWrite && a != "design" { return } }
            out.append(menuItem(title, icon: icon, danger: danger) { [weak self] in self?.perform(a, v) })
        }
        let isObj = ["table", "view", "matview", "collection", "index"].contains(v.kind)
        add("data", tr("explorer.openData"), "table")
        if acts.contains("console") { out.append(menuItem(isObj ? tr("console.selectInConsole") : tr("explorer.newConsole"), icon: "terminal") { [weak self] in self?.perform("console", v) }) }
        add("design", tr("designer.design"), "columns")
        add("new_table", tr("designer.newTable"), "plus")
        add("ddl", tr("ddl.view"), "code")
        add("erd", tr("erd.open"), "erd")
        let ioStart = out.count
        add("export", tr("dataio.exportData"), "download")
        add("import", tr("dataio.importData"), "upload")
        add("dump", tr("dataio.exportSqlFile"), "file")
        add("run_sql_file", tr("dataio.runSqlFile"), "play")
        if out.count > ioStart { out.insert(.separator(), at: ioStart) }
        if v.kind == "table" || v.kind == "view", isSQLLanguage(Store.shared.server(v.sid)?.language(of: conn) ?? "") {
            out.append(.separator())
            out.append(menuItem(tr("dataio.copySelect"), icon: "copy") { [weak self] in TableOps.copyTemplate(server: v.sid, conn: conn, db: v.db, table: v.objectName, insert: false, window: self?.view.window) })
            if v.kind == "table" { out.append(menuItem(tr("dataio.copyInsert"), icon: "copy") { [weak self] in TableOps.copyTemplate(server: v.sid, conn: conn, db: v.db, table: v.objectName, insert: true, window: self?.view.window) }) }
        }
        add("copy_name", tr("explorer.copyName"), "copy")
        if acts.contains("truncate") || acts.contains("drop") { out.append(.separator()) }
        add("truncate", tr("dataio.truncate"), "filter-x", danger: true)
        add("drop", tr("dataio.drop"), "trash", danger: true)
        if acts.contains("refresh") || v.expandable {
            out.append(.separator())
            out.append(menuItem(tr("common.refresh"), icon: "refresh") { [weak self] in
                v.children = nil
                self?.objectsCache.removeAll()
                self?.outline.reloadItem(v, reloadChildren: true)
                if self?.outline.isItemExpanded(v) == true { self?.load(v) }
            })
        }
        return out
    }

    /// 连接是不是关系库（驱动描述的 model）
    func isRelational(_ sid: String, _ conn: Conn) -> Bool {
        (Store.shared.server(sid)?.driver(conn.driver)?.model ?? "relational") == "relational"
    }

    /// 节点的上下文（驱动的菜单与动作用）
    func nodeContext(_ v: NavNode, _ conn: Conn) -> NodeContext {
        NodeContext(server: v.sid, ws: v.ws, conn: conn, node: v.node, window: view.window) { [weak self, weak v] in
            guard let self, let v else { return }
            self.refreshLevel(of: v)
        }
    }

    /// 刷新节点所在的层（父节点重新取子节点）；节点自己展开着时也重新取
    func refreshLevel(of v: NavNode) {
        if let p = v.parent {
            p.children = nil
            outline.reloadItem(p, reloadChildren: true)
            if outline.isItemExpanded(p) { load(p) }
        }
    }

    /// 非关系库节点的右键菜单（同网页版 navMenu）：按动作词表分组，没有写权限时不显示写操作；驱动追加的菜单项插在危险操作之前
    private func vocabMenu(_ v: NavNode, _ conn: Conn) -> [NSMenuItem] {
        let have = Set(v.actions)
        var groups = NavActions.groups.map { g in g.filter { have.contains($0) && (conn.canWrite || !NavActions.needsWrite($0)) && (conn.canManage || $0 != "users") } }.filter { !$0.isEmpty }
        let extra = DriverUIRegistry.ui(conn.driver)?.menu?(nodeContext(v, conn)) ?? []
        let dangerLast = groups.last.map { $0.allSatisfy { NavActions.danger.contains($0) } } ?? false
        if !extra.isEmpty { groups.insert([], at: dangerLast ? groups.count - 1 : groups.count) }
        var out: [NSMenuItem] = []
        for (i, g) in groups.enumerated() {
            if i > 0 { out.append(.separator()) }
            if g.isEmpty { out += extra }
            for a in g {
                out.append(menuItem(tr("explorer.act." + a), icon: NavActions.icons[a], danger: NavActions.danger.contains(a)) { [weak self] in self?.perform(a, v) })
            }
        }
        return out
    }

    /// 执行 actions 词表里的一个动作（docs/drivers.md §3）。
    func perform(_ a: String, _ v: NavNode) {
        guard let conn = v.conn else { return }
        let s = v.sid, w = v.ws, win = view.window
        if let custom = DriverUIRegistry.ui(conn.driver)?.actions[a] { custom(nodeContext(v, conn)); return }
        if !isRelational(s, conn) {
            switch a {
            case "data": Open.table(s, w, conn, db: v.db, table: v.objectName, catalog: v.catalog); return
            case "console": Open.console(s, w, conn, db: v.db, catalog: v.catalog); return
            case "monitor": Monitor.open(s, w, conn); return
            case "users": DbUsers.open(s, w, conn); return
            case "backup": Backup.open(s, w, section: "plans", connection: conn.id); return
            case "refresh":
                if v.expandable {
                    v.children = nil
                    outline.reloadItem(v, reloadChildren: true)
                    if outline.isItemExpanded(v) { load(v) }
                } else { refreshLevel(of: v) }
                return
            default: break
            }
            if let sec = NavActions.structure[a] { Open.structure(s, w, conn, db: v.db, name: v.objectName, catalog: v.catalog, section: sec); return }
            if NavActions.admin.contains(a), let win {
                NavActionSheet(server: s, conn: conn, node: v.node, action: a) { [weak self, weak v] in
                    guard let self, let v else { return }
                    self.refreshLevel(of: v)
                    if v.expandable, v.children != nil { v.children = nil; if self.outline.isItemExpanded(v) { self.load(v) } }
                    // 删除、改名后关掉这个对象的标签
                    if ["drop", "rename", "drop_database"].contains(a) {
                        TabManager.shared.closeWhere { t in
                            t.connectionId == conn.id && (t.params["database"].str == v.db) && (a == "drop_database" || t.params["table"].str == v.objectName || t.params["name"].str == v.objectName)
                                && ["table", "structure"].contains(t.kind)
                        }
                    }
                }.present(on: win, size: NSSize(width: 580, height: 440))
                return
            }
        }
        switch a {
        case "data": Open.table(s, w, conn, db: v.db, table: v.objectName, catalog: v.catalog)
        case "console":
            let lang = Store.shared.server(s)?.language(of: conn) ?? ""
            if ["table", "view", "matview"].contains(v.kind), isSQLLanguage(lang) {
                Open.console(s, w, conn, db: v.db, catalog: v.catalog, sql: "SELECT * FROM \(quoteIdent(v.objectName, dialect: dialectOf(lang))) LIMIT 100;", autorun: true)
            } else {
                Open.console(s, w, conn, db: v.db, catalog: v.catalog)
            }
        case "design": Open.designer(s, w, conn, db: v.db, table: v.objectName, catalog: v.catalog)
        case "new_table": Open.designer(s, w, conn, db: v.db, catalog: v.catalog)
        case "ddl": Open.ddl(s, w, conn, db: v.db, kind: v.objectType, name: v.objectName, catalog: v.catalog)
        case "erd": Open.erd(s, w, conn, db: v.db, catalog: v.catalog)
        case "export": ExportDialog.present(on: win, server: s, conn: conn, db: v.db, table: v.objectName, where_: nil, orderBy: nil, sql: nil, catalog: v.catalog)
        case "import": ImportDialog.present(on: win, server: s, conn: conn, db: v.db, table: v.objectName, catalog: v.catalog) {}
        case "dump": DumpExportDialog.present(on: win, server: s, conn: conn, db: v.db, tables: v.kind == "database" ? nil : [v.objectName])
        case "run_sql_file": RunSQLFileDialog.present(on: win, server: s, workspace: w, conn: conn, db: v.db)
        case "truncate", "drop": TableOps.danger(a, server: s, workspace: w, conn: conn, db: v.db, table: v.objectName, window: win)
        case "copy_name": Clipboard.copy(v.objectName); Toast.show(tr("common.copied"), in: win)
        default: break
        }
    }

    // MARK: 连接操作

    private func newConnection(_ w: WorkspaceNode?, folder: String = "") {
        let target: (String, String)? = w.map { ($0.sid, $0.ws) } ?? {
            if let n = selectedNode, let ws = workspaceOf(n) { return (n.server, ws) }
            if let c = Store.shared.context { return (c.server, c.ws) }
            if let l = Store.shared.local, let ws = l.workspaces.first { return (l.id, ws.id) }
            return nil
        }()
        guard let (s, ws) = target else { return }
        ConnectionEditor.present(server: s, workspace: ws, conn: nil, folder: folder, window: view.window)
    }

    @objc func newConnectionAction(_ sender: Any?) { newConnection(nil) }

    private func testConnection(_ c: ConnNode) {
        Task {
            do {
                let r = try await API.post(c.sid, "/connections/\(c.connId)/test")
                Toast.success(tr("explorer.testOk", ["product": r["server"]["product"].str, "version": r["server"]["version"].str, "ms": String(r["latency_ms"].intValue)]), in: view.window)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func deleteConnection(_ c: ConnNode) {
        guard let conn = c.conn else { return }
        Task {
            guard await Dialogs.confirm(tr("explorer.deleteTitle", ["name": conn.name]), message: tr("explorer.deleteHint"), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do {
                _ = try await API.del(c.sid, "/connections/\(c.connId)")
                TabManager.shared.closeFor(server: c.sid, connection: c.connId)
                _ = try await Store.shared.loadConns(c.sid, c.ws, force: true)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func moveToFolder(_ c: ConnNode) {
        guard let conn = c.conn else { return }
        Task {
            guard let name = await Dialogs.prompt(tr("mac.tree.moveToFolder"), message: tr("conn.folder"), value: conn.folder, in: view.window) else { return }
            await setFolder(c.sid, c.ws, conn, name.trimmingCharacters(in: .whitespaces))
        }
    }

    /// 改文件夹：PUT 连接（密钥字段不传表示保持原值）。
    private func setFolder(_ sid: String, _ ws: String, _ conn: Conn, _ folder: String) async {
        guard conn.folder != folder else { return }
        var body: JSON = ["name": JSON(conn.name), "driver": JSON(conn.driver), "params": conn.params.isNull ? [:] : conn.params,
                          "network": conn.network.isNull ? [:] : conn.network, "color": JSON(conn.color), "folder": JSON(folder), "env": JSON(conn.env),
                          "read_only": JSON(conn.readOnly), "ai_level": conn.raw["ai_level"], "ai_allow": conn.raw["ai_allow"], "notes": conn.raw["notes"]]
        if body["ai_allow"].isNull { body["ai_allow"] = [] }
        do {
            _ = try await API.put(sid, "/connections/\(conn.id)", body)
            _ = try await Store.shared.loadConns(sid, ws, force: true)
        } catch { Toast.error(error, in: view.window) }
    }

    // MARK: 拖动：服务器排序、连接排序与改文件夹

    func outlineView(_ o: NSOutlineView, pasteboardWriterForItem item: Any) -> NSPasteboardWriting? {
        let p = NSPasteboardItem()
        switch item {
        case let s as ServerNode: p.setString("s|" + s.id, forType: Sidebar.dragType)
        case let c as ConnNode where c.conn?.canManage ?? false: p.setString("c|\(c.sid)|\(c.ws)|\(c.connId)", forType: Sidebar.dragType)
        default: return nil
        }
        return p
    }

    private func dragged(_ info: NSDraggingInfo) -> [String]? {
        info.draggingPasteboard.pasteboardItems?.first?.string(forType: Sidebar.dragType)?.components(separatedBy: "|")
    }

    func outlineView(_ o: NSOutlineView, validateDrop info: NSDraggingInfo, proposedItem item: Any?, proposedChildIndex index: Int) -> NSDragOperation {
        guard let d = dragged(info), !filter.isEmpty == false else { return [] }
        if d[0] == "s" { return item == nil && index >= 0 ? .move : [] }
        guard d.count == 4 else { return [] }
        switch item {
        case let f as FolderNode where f.sid == d[1] && f.ws == d[2]: return .move
        case let w as WorkspaceNode where w.sid == d[1] && w.ws == d[2]: return .move
        default: return []
        }
    }

    func outlineView(_ o: NSOutlineView, acceptDrop info: NSDraggingInfo, item: Any?, childIndex index: Int) -> Bool {
        guard let d = dragged(info) else { return false }
        if d[0] == "s" {
            var ids = roots.map { $0.id }
            guard let from = ids.firstIndex(of: d[1]) else { return false }
            let id = ids.remove(at: from)
            ids.insert(id, at: min(ids.count, index > from ? index - 1 : index))
            Task { _ = try? await Core.shared.call("servers.reorder", ["ids": JSON(ids)]); await Store.shared.reloadServers() }
            return true
        }
        guard d.count == 4, let s = Store.shared.server(d[1]), let conn = s.conn(d[3]) else { return false }
        let folder = (item as? FolderNode)?.name ?? ""
        let wsNode = (item as? WorkspaceNode) ?? ((item as? FolderNode)?.parent as? WorkspaceNode)
        // 同一位置内排序：记在客户端设置里（服务端没有连接排序字段）
        if let w = wsNode, index >= 0, conn.folder == folder {
            let kids = visibleChildren(item as? TreeNode)
            var order = kids.compactMap { ($0 as? ConnNode)?.connId }.filter { $0 != conn.id }
            let before = kids.prefix(index).compactMap { ($0 as? ConnNode)?.connId }.filter { $0 != conn.id }.count
            order.insert(conn.id, at: min(order.count, before))
            var all = ClientSettings.shared.ui("tree_order")
            if !all.isObject { all = [:] }
            let others = (s.conns[w.ws] ?? []).map { $0.id }.filter { !order.contains($0) }
            all["\(w.sid)/\(w.ws)"] = JSON(order + others)
            ClientSettings.shared.setUI("tree_order", all)
            Store.shared.connsChanged.emit((w.sid, w.ws))
            return true
        }
        Task { await setFolder(d[1], d[2], conn, folder) }
        return true
    }

    // MARK: 工具

    static func stateColor(_ state: String) -> NSColor {
        switch state {
        case "connected": return Palette.color("success")
        case "connecting", "offline": return Palette.color("warning")
        case "auth_required": return Palette.color("info")
        default: return Palette.color("danger")
        }
    }

    static func stateText(_ s: ServerInfo?) -> String {
        guard let s else { return "" }
        let t = tr("server.state." + (s.state.isEmpty ? "error" : s.state))
        return s.error.isEmpty ? t : t + "：" + s.error
    }
}

extension NavNode {
    var conn: Conn? { Store.shared.server(sid)?.conn(connId) }
}
