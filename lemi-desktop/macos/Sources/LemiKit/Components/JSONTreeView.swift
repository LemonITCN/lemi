import AppKit

/// 单元格编码还原成普通 JSON（同网页版 lib/cells.ts）：$json 展开、$ext 写成 Extended JSON、$bin 写成 {"$binary": …}、
/// 截断的值取已有部分；$none 表示文档里没有这个字段（返回 nil）。
enum Cells {
    static func extJSON(_ type: String, _ v: String) -> JSON {
        switch type {
        case "ObjectId": return ["$oid": JSON(v)]
        case "Date": return ["$date": JSON(v)]
        case "Decimal128": return ["$numberDecimal": JSON(v)]
        case "Int64": return ["$numberLong": JSON(v)]
        case "Int32": return ["$numberInt": JSON(v)]
        case "Double": return ["$numberDouble": JSON(v)]
        case "MinKey": return ["$minKey": 1]
        case "MaxKey": return ["$maxKey": 1]
        case "Code": return ["$code": JSON(v)]
        case "UUID": return ["$uuid": JSON(v)]
        default:
            if let j = try? JSON.parse(v) { return j }
            return .object({ var o = JSONObject(); o["$" + type.prefix(1).lowercased() + type.dropFirst()] = JSON(v); return o }())
        }
    }

    static func plain(_ v: JSON) -> JSON? {
        guard case .object(let o) = v else { return v }
        if o["$none"] != nil { return nil }
        if let j = o["$json"] { return j }
        if let t = o["$ext"]?.string { return extJSON(t, o["v"]?.str ?? "") }
        if let t = o["$trunc"]?.string { return JSON(t) }
        if let b = o["$bin"]?.string { return ["$binary": ["base64": JSON(b), "subType": "00"]] }
        return v
    }

    /// 按列名把结果行还原成文档数组（控制台的 JSON / 树视图）
    static func rowsToDocs(columns: [JSON], rows: [JSON]) -> JSON {
        .array(rows.map { r in
            var d = JSONObject()
            for (i, c) in columns.enumerated() {
                if let p = plain(r[i]) { d[c["name"].str] = p }
            }
            return .object(d)
        })
    }

    /// 整篇文档（GET /sessions/{sid}/document 的返回：顶层值按单元格编码）还原成普通 JSON
    static func docToPlain(_ doc: JSON) -> JSON {
        guard case .object(let o) = doc, o["$json"] == nil, o["$ext"] == nil else { return plain(doc) ?? .null }
        var out = JSONObject()
        for (k, v) in o.pairs { if let p = plain(v) { out[k] = p } }
        return .object(out)
    }
}

/// JSON 树：键、值、类型三列，对象与数组可展开（控制台文档结果的树视图、ReJSON、映射等共用，只读）。
final class JSONTreeView: NSView, NSOutlineViewDataSource, NSOutlineViewDelegate {
    final class Node: NSObject {
        let key: String
        let value: JSON
        weak var parent: Node?
        lazy var children: [Node] = {
            switch value {
            case .object(let o): return o.pairs.map { let n = Node(key: $0.0, value: $0.1); n.parent = self; return n }
            case .array(let a): return a.enumerated().map { let n = Node(key: "[\($0.offset)]", value: $0.element); n.parent = self; return n }
            default: return []
            }
        }()
        init(key: String, value: JSON) { self.key = key; self.value = value }
        var isContainer: Bool { value.isObject || value.isArray }
        /// 从根到这里的路径（对象键与数组下标）
        var path: [JSON] {
            var out: [JSON] = []
            var n: Node? = self
            while let x = n, let p = x.parent {
                if p.value.isArray, let i = p.children.firstIndex(of: x) { out.insert(JSON(i), at: 0) } else { out.insert(JSON(x.key), at: 0) }
                n = p
            }
            return out
        }
    }

    let outline = NSOutlineView()
    private let scroll = NSScrollView()
    private var roots: [Node] = []
    /// 右键菜单（选中的节点）
    var menuProvider: ((Node) -> [NSMenuItem])?
    var onSelect: ((Node?) -> Void)?

    override init(frame: NSRect) {
        super.init(frame: frame)
        for (id, title, w) in [("k", tr("common.name"), 260.0), ("v", tr("client.monitor.value"), 420.0), ("t", tr("explorer.actField.type"), 90.0)] {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = CGFloat(w)
            outline.addTableColumn(c)
            if id == "k" { outline.outlineTableColumn = c }
        }
        outline.dataSource = self
        outline.delegate = self
        outline.rowSizeStyle = .custom
        outline.rowHeight = Theme.s(21)
        outline.usesAlternatingRowBackgroundColors = true
        outline.style = .plain
        outline.menu = NSMenu()
        outline.menu?.delegate = self
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 显示一个值：数组的元素各是一棵树（文档数组），对象的字段各是一棵树；展开 depth 层
    func set(_ value: JSON, expandDepth: Int = 1) {
        switch value {
        case .array(let a): roots = a.enumerated().map { Node(key: "[\($0.offset)]", value: $0.element) }
        case .object(let o): roots = o.pairs.map { Node(key: $0.0, value: $0.1) }
        default: roots = [Node(key: "", value: value)]
        }
        outline.reloadData()
        func expand(_ n: Node, _ d: Int) {
            guard d > 0, n.isContainer else { return }
            outline.expandItem(n)
            for c in n.children { expand(c, d - 1) }
        }
        for r in roots { expand(r, expandDepth) }
    }

    static func typeName(_ v: JSON) -> String {
        switch v {
        case .null: return "null"
        case .bool: return "bool"
        case .number: return "number"
        case .string: return "string"
        case .array(let a): return "array[\(a.count)]"
        case .object(let o):
            // Extended JSON 的特殊类型按类型名显示
            if o.pairs.count == 1, let k = o.pairs.first?.0, k.hasPrefix("$") { return String(k.dropFirst()) }
            return "object{\(o.pairs.count)}"
        }
    }

    static func preview(_ v: JSON) -> String {
        switch v {
        case .string(let s): return "\"" + s.replacingOccurrences(of: "\n", with: "↵") + "\""
        case .array, .object:
            if case .object(let o) = v, o.pairs.count == 1, let k = o.pairs.first?.0, k.hasPrefix("$") { return o.pairs.first?.1.str ?? "" }
            let s = v.encoded()
            return s.count > 160 ? String(s.prefix(160)) + "…" : s
        default: return v.encoded()
        }
    }

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { (item as? Node)?.children.count ?? roots.count }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { (item as? Node)?.children[index] ?? roots[index] }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { (item as? Node)?.isContainer ?? false }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? Node, let id = tableColumn?.identifier.rawValue else { return nil }
        let text: String
        var color: NSColor = .labelColor
        var font = Theme.mono(11.5)
        switch id {
        case "k":
            text = n.key
            color = n.key.hasPrefix("[") ? .secondaryLabelColor : .labelColor
        case "v":
            text = n.isContainer && !JSONTreeView.typeName(n.value).hasPrefix("$") && !(n.value.object.map { $0.pairs.count == 1 && $0.pairs[0].0.hasPrefix("$") } ?? false)
                ? (o.isItemExpanded(n) ? "" : JSONTreeView.preview(n.value)) : JSONTreeView.preview(n.value)
            switch n.value {
            case .string: color = Palette.color("success")
            case .number, .bool: color = Palette.color("accent")
            case .null: color = .tertiaryLabelColor
            default: color = .secondaryLabelColor
            }
        default:
            text = JSONTreeView.typeName(n.value)
            color = .tertiaryLabelColor
            font = Theme.smallFont
        }
        let l = NSTextField.label(text, font: font, color: color)
        l.lineBreakMode = .byTruncatingTail
        l.toolTip = id == "v" && text.count > 60 ? n.value.encoded() : nil
        let cell = NSTableCellView()
        cell.textField = l
        cell.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), l.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -2),
                                     l.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func outlineViewItemDidExpand(_ notification: Notification) { reloadValue(notification) }
    func outlineViewItemDidCollapse(_ notification: Notification) { reloadValue(notification) }
    private func reloadValue(_ n: Notification) {
        guard let item = n.userInfo?["NSObject"] else { return }
        let row = outline.row(forItem: item)
        if row >= 0 { outline.reloadData(forRowIndexes: [row], columnIndexes: [1]) }
    }

    func outlineViewSelectionDidChange(_ notification: Notification) { onSelect?(outline.item(atRow: outline.selectedRow) as? Node) }
}

extension JSONTreeView: NSMenuDelegate {
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        guard let n = outline.item(atRow: outline.clickedRow) as? Node else { return }
        menu.addItem(menuItem(tr("grid.copy"), icon: "copy") { Clipboard.copy(n.value.isString ? n.value.str : n.value.pretty()) })
        menu.addItem(menuItem(tr("explorer.copyName"), icon: "copy") { Clipboard.copy(n.key) })
        for i in menuProvider?(n) ?? [] { menu.addItem(i) }
    }
}
