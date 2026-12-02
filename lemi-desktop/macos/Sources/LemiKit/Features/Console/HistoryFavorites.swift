import AppKit

/// 查询历史（GET /connections/{cid}/history?q=&limit=，每人每连接，可搜索）。双击插入编辑器。
final class HistoryPopover: NSViewController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private let server: String, connId: String
    private let onPick: (String) -> Void
    private var items: [JSON] = []
    private let table = NSTableView()
    private let search = NSSearchField()
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let debounce = Debouncer(ms: 250)

    init(server: String, connId: String, onPick: @escaping (String) -> Void) {
        self.server = server; self.connId = connId; self.onPick = onPick
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        search.placeholderString = tr("common.search")
        search.delegate = self
        for (id, title, w) in [("sql", "SQL", 380.0), ("at", tr("common.time"), 130.0), ("ms", "ms", 60.0)] {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = CGFloat(w)
            table.addTableColumn(c)
        }
        table.rowHeight = Theme.s(22)
        table.dataSource = self
        table.delegate = self
        table.target = self
        table.doubleAction = #selector(pick)
        table.style = .plain
        table.usesAlternatingRowBackgroundColors = true
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        let v = vstack([hstack([NSTextField.label(tr("mac.console.history"), font: Theme.boldFont), spacer(), status], spacing: 8), search, scroll], spacing: 8)
        v.edgeInsets = NSEdgeInsets(top: 12, left: 12, bottom: 12, right: 12)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -24).isActive = true }
        v.frame = NSRect(x: 0, y: 0, width: 620, height: 420)
        view = v
        load()
    }

    private func load() {
        let q = search.stringValue
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let r = try await API.get(self.server, "/connections/\(self.connId)/history", q.isEmpty ? ["limit": "200"] : ["q": q, "limit": "200"])
                self.items = r["history"].arrayValue
                self.status.stringValue = self.items.isEmpty ? tr("common.empty") : ""
                self.table.reloadData()
            } catch { self.status.stringValue = errorText(error) }
        }
    }

    func controlTextDidChange(_ obj: Notification) { debounce.call { [weak self] in self?.load() } }

    @objc private func pick() {
        let r = table.clickedRow >= 0 ? table.clickedRow : table.selectedRow
        guard r >= 0, r < items.count else { return }
        onPick(items[r]["sql"].str)
        view.window?.close()
    }

    func numberOfRows(in tableView: NSTableView) -> Int { items.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let it = items[row]
        let text: String
        var color = NSColor.labelColor
        switch col?.identifier.rawValue {
        case "sql":
            text = it["sql"].str.replacingOccurrences(of: "\n", with: " ")
            if !it["ok"].boolValue { color = Palette.color("danger") }
        case "at": text = Format.time(it["at"].double); color = .secondaryLabelColor
        default: text = String(it["duration_ms"].intValue); color = .secondaryLabelColor
        }
        let l = NSTextField.label(text, font: col?.identifier.rawValue == "sql" ? Theme.mono(11.5) : Theme.smallFont, color: color)
        l.toolTip = it["error"].string
        let cell = NSTableCellView()
        cell.pin(l, insets: NSEdgeInsets(top: 2, left: 2, bottom: 2, right: 2))
        return cell
    }
}

/// 收藏的 SQL（/workspaces/{ws}/saved-queries，可放文件夹，空间内共享）。双击插入编辑器，右键删除。
final class FavoritesPopover: NSViewController, NSOutlineViewDataSource, NSOutlineViewDelegate {
    private let server: String, workspace: String, connId: String
    private let onPick: (String) -> Void
    private var folders: [(String, [JSON])] = []
    private let outline = NSOutlineView()
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    init(server: String, workspace: String, connId: String, onPick: @escaping (String) -> Void) {
        self.server = server; self.workspace = workspace; self.connId = connId; self.onPick = onPick
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let c = NSTableColumn(identifier: .init("n"))
        outline.addTableColumn(c)
        outline.outlineTableColumn = c
        outline.headerView = nil
        outline.rowHeight = Theme.s(22)
        outline.dataSource = self
        outline.delegate = self
        outline.target = self
        outline.doubleAction = #selector(pick)
        outline.menu = NSMenu(items: [menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.deleteClicked() }])
        let scroll = NSScrollView()
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        let v = vstack([hstack([NSTextField.label(tr("mac.console.favorites"), font: Theme.boldFont), spacer(), status], spacing: 8), scroll], spacing: 8)
        v.edgeInsets = NSEdgeInsets(top: 12, left: 12, bottom: 12, right: 12)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -24).isActive = true }
        v.frame = NSRect(x: 0, y: 0, width: 460, height: 400)
        view = v
        load()
    }

    private func load() {
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let r = try await API.get(self.server, "/workspaces/\(self.workspace)/saved-queries")
                var by: [String: [JSON]] = [:]
                for q in r["queries"].arrayValue { by[q["folder"].str, default: []].append(q) }
                self.folders = by.keys.sorted().map { ($0, by[$0]!) }
                self.rebuild()
                self.status.stringValue = by.isEmpty ? tr("common.empty") : ""
                self.outline.reloadData()
                self.outline.expandItem(nil, expandChildren: true)
            } catch { self.status.stringValue = errorText(error) }
        }
    }

    private final class Query { let j: JSON; init(_ j: JSON) { self.j = j } }
    private final class Folder { let name: String; let items: [Query]; init(_ n: String, _ i: [JSON]) { name = n; items = i.map(Query.init) } }
    /// 根层：有名字的文件夹在前，没放文件夹的收藏直接列出
    private var roots: [AnyObject] = []

    private func rebuild() {
        let fs = folders.map { Folder($0.0, $0.1) }
        roots = fs.filter { !$0.name.isEmpty } + (fs.first { $0.name.isEmpty }?.items ?? [])
    }

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int {
        if item == nil { return roots.count }
        return (item as? Folder)?.items.count ?? 0
    }

    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any {
        if item == nil { return roots[index] }
        return (item as! Folder).items[index]
    }

    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { item is Folder }

    func outlineView(_ o: NSOutlineView, viewFor col: NSTableColumn?, item: Any) -> NSView? {
        let cell = NSTableCellView()
        if let f = item as? Folder {
            cell.pin(hstack([NSImageView(image: Icons.image("folder", size: 14)), NSTextField.label(f.name, font: Theme.boldFont)], spacing: 6))
        } else if let q = item as? Query {
            let name = NSTextField.label(q.j["name"].str, font: Theme.font)
            let sql = NSTextField.label(q.j["sql"].str.replacingOccurrences(of: "\n", with: " "), font: Theme.mono(10.5), color: .tertiaryLabelColor)
            cell.pin(hstack([NSImageView(image: Icons.image("code", size: 13)), name, sql], spacing: 6))
            cell.toolTip = q.j["sql"].str
        }
        return cell
    }

    @objc private func pick() {
        guard let q = outline.item(atRow: outline.clickedRow) as? Query else { return }
        onPick(q.j["sql"].str)
        view.window?.close()
    }

    private func deleteClicked() {
        guard let q = outline.item(atRow: outline.clickedRow) as? Query else { return }
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                _ = try await API.del(self.server, "/workspaces/\(self.workspace)/saved-queries/\(q.j["id"].str)")
                self.load()
            } catch { self.status.stringValue = errorText(error) }
        }
    }
}
