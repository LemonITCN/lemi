import AppKit

/// 可直接编辑的小表格（表结构设计器的列、索引、外键，导入的列映射等）：每列是文本框 / 下拉组合框 / 勾选框 / 弹出菜单。
final class EditTable: NSView, NSTableViewDataSource, NSTableViewDelegate, NSTextFieldDelegate, NSComboBoxDelegate {
    enum Kind { case text, mono, combo, check, popup, label }
    struct Col {
        var id: String
        var title: String
        var width: CGFloat
        var kind: Kind
        var options: () -> [(String, String)] = { [] }   // (值, 显示)
        var enabled: (Int) -> Bool = { _ in true }
    }

    var cols: [Col] = [] { didSet { rebuildColumns() } }
    var count: () -> Int = { 0 }
    var get: (Int, String) -> JSON = { _, _ in .null }
    var set: (Int, String, JSON) -> Void = { _, _, _ in }
    var onSelect: ((Int) -> Void)?
    let table = NSTableView()
    private let scroll = NSScrollView()

    override init(frame: NSRect) {
        super.init(frame: frame)
        table.dataSource = self
        table.delegate = self
        table.rowHeight = Theme.s(24)
        table.intercellSpacing = NSSize(width: 6, height: 2)
        table.usesAlternatingRowBackgroundColors = true
        table.allowsColumnReordering = false
        table.columnAutoresizingStyle = .lastColumnOnlyAutoresizingStyle
        table.style = .plain
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    private func rebuildColumns() {
        for c in table.tableColumns { table.removeTableColumn(c) }
        for c in cols {
            let tc = NSTableColumn(identifier: .init(c.id))
            tc.title = c.title
            tc.width = Theme.s(c.width)
            tc.minWidth = 30
            table.addTableColumn(tc)
        }
        reload()
    }

    func reload() {
        let sel = table.selectedRow
        table.reloadData()
        if sel >= 0 && sel < count() { table.selectRowIndexes([sel], byExtendingSelection: false) }
    }

    var selectedRow: Int { table.selectedRow }

    func numberOfRows(in tableView: NSTableView) -> Int { count() }

    func tableViewSelectionDidChange(_ notification: Notification) { onSelect?(table.selectedRow) }

    func tableView(_ tableView: NSTableView, viewFor tc: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tc?.identifier.rawValue, let c = cols.first(where: { $0.id == id }) else { return nil }
        let v = get(row, id)
        let ctl: NSView
        switch c.kind {
        case .check:
            let b = NSButton(checkboxWithTitle: "", target: self, action: #selector(checkChanged(_:)))
            b.state = v.boolValue ? .on : .off
            b.isEnabled = c.enabled(row)
            b.tag = row
            b.identifier = .init(id)
            ctl = b
        case .popup:
            let p = NSPopUpButton()
            p.controlSize = .small
            p.font = Theme.smallFont
            p.isBordered = false
            for (val, label) in c.options() { p.addItem(withTitle: label); p.lastItem?.representedObject = val }
            if let i = c.options().firstIndex(where: { $0.0 == v.str }) {
                p.selectItem(at: i)
            } else if !c.enabled(row) {
                // 不可用且没有对应的值（例如非自增列的 identity 方式）：显示为空，不冒充第一项
                p.addItem(withTitle: "")
                p.lastItem?.representedObject = v.str
                p.select(p.lastItem)
            }
            p.isEnabled = c.enabled(row)
            p.tag = row
            p.identifier = .init(id)
            p.target = self
            p.action = #selector(popupChanged(_:))
            ctl = p
        case .combo:
            let cb = NSComboBox()
            cb.isBordered = false
            cb.drawsBackground = false
            cb.font = Theme.mono(11.5)
            cb.addItems(withObjectValues: c.options().map { $0.0 })
            cb.stringValue = v.str
            cb.completes = true
            cb.numberOfVisibleItems = 14
            cb.isEnabled = c.enabled(row)
            cb.tag = row
            cb.identifier = .init(id)
            cb.delegate = self
            cb.target = self
            cb.action = #selector(comboChanged(_:))
            ctl = cb
        case .label:
            ctl = NSTextField.label(v.str, font: Theme.smallFont, color: .secondaryLabelColor)
        default:
            let tf = NSTextField()
            tf.isBordered = false
            tf.drawsBackground = false
            tf.font = c.kind == .mono ? Theme.mono(11.5) : Theme.font
            tf.stringValue = v.str
            tf.isEditable = c.enabled(row)
            tf.cell?.isScrollable = true
            tf.tag = row
            tf.identifier = .init(id)
            tf.delegate = self
            tf.focusRingType = .none
            ctl = tf
        }
        let cell = NSTableCellView()
        ctl.translatesAutoresizingMaskIntoConstraints = false
        cell.addSubview(ctl)
        NSLayoutConstraint.activate([
            ctl.leadingAnchor.constraint(equalTo: cell.leadingAnchor),
            ctl.trailingAnchor.constraint(equalTo: cell.trailingAnchor),
            ctl.centerYAnchor.constraint(equalTo: cell.centerYAnchor),
        ])
        return cell
    }

    @objc private func checkChanged(_ b: NSButton) { if let id = b.identifier?.rawValue { set(b.tag, id, JSON(b.state == .on)) } }
    @objc private func popupChanged(_ p: NSPopUpButton) { if let id = p.identifier?.rawValue { set(p.tag, id, JSON((p.selectedItem?.representedObject as? String) ?? "")) } }
    @objc private func comboChanged(_ c: NSComboBox) { if let id = c.identifier?.rawValue { set(c.tag, id, JSON(c.stringValue)) } }

    func controlTextDidEndEditing(_ obj: Notification) {
        guard let tf = obj.object as? NSTextField, let id = tf.identifier?.rawValue else { return }
        set(tf.tag, id, JSON(tf.stringValue))
    }
}
