import AppKit

// 结构页里的两张表：字段类型分布（只读）与索引（单元格直接编辑）。

/// 单击就进入单元格编辑（文本框、勾选框不必先选中行）
final class MongoEditTableView: NSTableView {
    override func validateProposedFirstResponder(_ responder: NSResponder, for event: NSEvent?) -> Bool { true }
}

private func cellView(_ v: NSView, leading: CGFloat = 4, trailing: CGFloat = 4, center: Bool = false) -> NSTableCellView {
    let cell = NSTableCellView()
    v.translatesAutoresizingMaskIntoConstraints = false
    cell.addSubview(v)
    var cs = [v.centerYAnchor.constraint(equalTo: cell.centerYAnchor)]
    if center {
        cs.append(v.centerXAnchor.constraint(equalTo: cell.centerXAnchor))
    } else {
        cs.append(v.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: leading))
        cs.append(v.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -trailing))
    }
    NSLayoutConstraint.activate(cs)
    if let t = v as? NSTextField { cell.textField = t }
    return cell
}

// MARK: - 字段

/// 字段类型分布：字段（键加钥匙、嵌套字段淡色）、类型与占比、出现比例、示例值（同网页版结构页的「字段」）
final class MongoFieldsTable: NSView, NSTableViewDataSource, NSTableViewDelegate {
    private(set) var fields: [JSON] = []
    private var sampled = 0
    private var keyFields: Set<String> = []
    private let table = NSTableView()
    private let scroll = NSScrollView()

    override init(frame: NSRect) {
        super.init(frame: frame)
        for (id, title, w, right) in [("f", tr("structure.field"), 240.0, false), ("t", tr("structure.types"), 250.0, false),
                                      ("p", tr("structure.present"), 80.0, true), ("s", tr("structure.sample"), 360.0, false)] {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = Theme.s(CGFloat(w))
            c.minWidth = 50
            if right { c.headerCell.alignment = .right }
            table.addTableColumn(c)
        }
        table.dataSource = self
        table.delegate = self
        table.style = .plain
        table.rowSizeStyle = .custom
        table.rowHeight = Theme.s(24)
        table.usesAlternatingRowBackgroundColors = true
        table.allowsColumnReordering = false
        table.columnAutoresizingStyle = .lastColumnOnlyAutoresizingStyle
        table.intercellSpacing = NSSize(width: 8, height: 0)
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.borderType = .noBorder
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(fields: [JSON], sampled: Int, key: [String]) {
        self.fields = fields
        self.sampled = sampled
        keyFields = Set(key)
        table.reloadData()
    }

    /// 占比：接近 100% 或 0 时取整，其余保留一位小数
    static func pct(_ x: Double) -> String {
        let v = x >= 0.995 || x == 0 ? (x * 100).rounded() : (x * 1000).rounded() / 10
        return JSON.formatNumber(v) + "%"
    }

    func numberOfRows(in tableView: NSTableView) -> Int { fields.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tableColumn?.identifier.rawValue, fields.indices.contains(row) else { return nil }
        let f = fields[row]
        let name = f["name"].str
        switch id {
        case "f":
            let isKey = keyFields.contains(name)
            let l = NSTextField.label(name, font: isKey ? .monospacedSystemFont(ofSize: Theme.s(12), weight: .semibold) : Theme.mono(12),
                                      color: name.contains(".") ? .secondaryLabelColor : .labelColor)
            l.toolTip = name
            guard isKey else { return cellView(l) }
            let icon = NSImageView(image: Icons.image("key", size: Theme.s(11), color: Palette.color("warning")))
            return cellView(hstack([icon, l, spacer()], spacing: 4))
        case "t":
            let types = (f["types"].object?.pairs ?? []).map { ($0.0, $0.1.double ?? 0) }.sorted { $0.1 > $1.1 }
            let s = NSMutableAttributedString()
            for (i, (t, share)) in types.enumerated() {
                if i > 0 { s.append(NSAttributedString(string: "    ")) }
                s.append(NSAttributedString(string: t, attributes: [.font: Theme.mono(12), .foregroundColor: NSColor.labelColor]))
                if types.count > 1 {
                    s.append(NSAttributedString(string: " " + MongoFieldsTable.pct(share), attributes: [.font: Theme.mono(11), .foregroundColor: NSColor.tertiaryLabelColor]))
                }
            }
            let l = NSTextField(labelWithAttributedString: s)
            l.lineBreakMode = .byTruncatingTail
            return cellView(l)
        case "p":
            let n = f["count"].double ?? 0
            let text = sampled > 0 ? MongoFieldsTable.pct(n / Double(sampled)) : Format.count(Int(n))
            let l = NSTextField.label(text, font: .monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular), color: .secondaryLabelColor)
            l.alignment = .right
            return cellView(l)
        default:
            let v = f["sample"]
            let text = f.object?["sample"] == nil ? "" : MongoUI.cellText(v)
            let l = NSTextField.label(text, font: Theme.mono(12), color: .secondaryLabelColor)
            l.toolTip = text.count > 40 ? text : nil
            return cellView(l)
        }
    }
}

// MARK: - 索引

/// 索引表：名称、键（JSON）、唯一 / 稀疏 / 隐藏、TTL、部分索引条件、其他选项（JSON）；单击即可编辑，新加的行浅色底；
/// _id_ 整行只读，已有的索引不能改名（同网页版结构页的「索引」）。
final class MongoIndexTable: NSView, NSTableViewDataSource, NSTableViewDelegate, NSTextFieldDelegate {
    struct Row {
        var id: Int
        var name = ""
        var keys = ""
        var unique = false
        var sparse = false
        var hidden = false
        var ttl = ""
        var partial = ""
        var options = ""
        var existing = false
        var isID: Bool { name == "_id_" }
    }

    private struct Col { let id: String; let title: String; let width: CGFloat; let check: Bool; let placeholder: String }

    var rows: [Row] = []
    var canEdit = false
    var onChange: (() -> Void)?
    var onSelect: (() -> Void)?
    private let table = MongoEditTableView()
    private let scroll = NSScrollView()
    private let cols: [Col] = [
        Col(id: "name", title: tr("structure.indexName"), width: 190, check: false, placeholder: tr("mongodb.st.autoName")),
        Col(id: "keys", title: tr("structure.keys"), width: 220, check: false, placeholder: "{\"age\": 1}"),
        Col(id: "unique", title: tr("mongodb.st.unique"), width: 48, check: true, placeholder: ""),
        Col(id: "sparse", title: tr("mongodb.st.sparse"), width: 48, check: true, placeholder: ""),
        Col(id: "hidden", title: tr("mongodb.st.hidden"), width: 48, check: true, placeholder: ""),
        Col(id: "ttl", title: tr("mongodb.st.ttl"), width: 78, check: false, placeholder: ""),
        Col(id: "partial", title: tr("mongodb.st.partial"), width: 200, check: false, placeholder: "{\"status\": \"active\"}"),
        Col(id: "options", title: tr("mongodb.st.more"), width: 240, check: false, placeholder: "{\"collation\": {\"locale\": \"zh\"}}"),
    ]

    override init(frame: NSRect) {
        super.init(frame: frame)
        for c in cols {
            let tc = NSTableColumn(identifier: .init(c.id))
            tc.title = c.title
            tc.width = Theme.s(c.width)
            tc.minWidth = c.check ? 36 : 60
            if c.check { tc.headerCell.alignment = .center }
            table.addTableColumn(tc)
        }
        table.dataSource = self
        table.delegate = self
        table.style = .plain
        table.rowSizeStyle = .custom
        table.rowHeight = Theme.s(26)
        table.usesAlternatingRowBackgroundColors = true
        table.allowsColumnReordering = false
        table.allowsEmptySelection = true
        table.columnAutoresizingStyle = .lastColumnOnlyAutoresizingStyle
        table.intercellSpacing = NSSize(width: 6, height: 0)
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.borderType = .noBorder
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    func reload() { table.reloadData() }

    var selectedRow: Int { table.selectedRow }

    /// 加一行并开始编辑它的键
    func add(id: Int) {
        rows.append(Row(id: id))
        table.reloadData()
        let r = rows.count - 1
        table.selectRowIndexes([r], byExtendingSelection: false)
        table.scrollRowToVisible(r)
        if let k = cols.firstIndex(where: { $0.id == "keys" }), let cell = table.view(atColumn: k, row: r, makeIfNecessary: true) as? NSTableCellView,
           let tf = cell.textField {
            window?.makeFirstResponder(tf)
        }
        onChange?()
    }

    /// 删掉选中的行（_id_ 不能删）
    func removeSelected() {
        let r = table.selectedRow
        guard rows.indices.contains(r), !rows[r].isID else { return }
        window?.makeFirstResponder(nil)
        rows.remove(at: r)
        table.reloadData()
        if !rows.isEmpty { table.selectRowIndexes([min(r, rows.count - 1)], byExtendingSelection: false) }
        onChange?()
    }

    var canRemoveSelected: Bool { rows.indices.contains(table.selectedRow) && !rows[table.selectedRow].isID }

    private func text(_ r: Row, _ id: String) -> String {
        switch id {
        case "name": return r.name
        case "keys": return r.keys
        case "ttl": return r.ttl
        case "partial": return r.partial
        case "options": return r.options
        default: return ""
        }
    }

    private func flag(_ r: Row, _ id: String) -> Bool {
        switch id {
        case "unique": return r.unique
        case "sparse": return r.sparse
        case "hidden": return r.hidden
        default: return false
        }
    }

    func numberOfRows(in tableView: NSTableView) -> Int { rows.count }

    func tableView(_ tableView: NSTableView, rowViewForRow row: Int) -> NSTableRowView? {
        let v = IndexRowView()
        v.fresh = rows.indices.contains(row) && !rows[row].existing
        return v
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tableColumn?.identifier.rawValue, let c = cols.first(where: { $0.id == id }), rows.indices.contains(row) else { return nil }
        let r = rows[row]
        if c.check {
            let b = NSButton(checkboxWithTitle: "", target: self, action: #selector(toggled(_:)))
            b.state = flag(r, id) ? .on : .off
            b.isEnabled = canEdit && !r.isID
            b.tag = row
            b.identifier = .init(id)
            b.setAccessibilityLabel(c.title)
            return cellView(b, center: true)
        }
        let editable = canEdit && !r.isID && !(id == "name" && r.existing)
        let value = text(r, id)
        let tf = NSTextField()
        tf.isBordered = false
        tf.drawsBackground = false
        tf.font = Theme.mono(11.5)
        tf.stringValue = value
        // 占位只给新加的行（已有索引的空单元格不铺示例，免得满表灰字）
        tf.placeholderString = editable && !r.existing ? c.placeholder : nil
        tf.isEditable = editable
        tf.isSelectable = true
        tf.textColor = r.isID ? .secondaryLabelColor : .labelColor
        tf.usesSingleLineMode = true
        tf.lineBreakMode = .byTruncatingTail
        tf.cell?.wraps = false
        tf.focusRingType = .none
        tf.tag = row
        tf.identifier = .init(id)
        tf.delegate = self
        tf.toolTip = value.count > 24 ? value : nil
        tf.setAccessibilityLabel(c.title)
        if id == "ttl" { tf.alignment = .right }
        return cellView(tf)
    }

    func tableViewSelectionDidChange(_ notification: Notification) { onSelect?() }

    @objc private func toggled(_ b: NSButton) {
        guard let id = b.identifier?.rawValue, rows.indices.contains(b.tag) else { return }
        let on = b.state == .on
        switch id {
        case "unique": rows[b.tag].unique = on
        case "sparse": rows[b.tag].sparse = on
        case "hidden": rows[b.tag].hidden = on
        default: return
        }
        onChange?()
    }

    func controlTextDidChange(_ obj: Notification) {
        guard let tf = obj.object as? NSTextField, let id = tf.identifier?.rawValue, rows.indices.contains(tf.tag) else { return }
        let v = tf.stringValue
        switch id {
        case "name": rows[tf.tag].name = v
        case "keys": rows[tf.tag].keys = v
        case "ttl": rows[tf.tag].ttl = v
        case "partial": rows[tf.tag].partial = v
        case "options": rows[tf.tag].options = v
        default: return
        }
        onChange?()
    }
}

/// 新加的索引行：浅色强调底
private final class IndexRowView: NSTableRowView {
    var fresh = false
    override func drawBackground(in dirtyRect: NSRect) {
        super.drawBackground(in: dirtyRect)
        guard fresh else { return }
        Palette.color("accent").withAlphaComponent(0.08).setFill()
        bounds.fill()
    }
}
