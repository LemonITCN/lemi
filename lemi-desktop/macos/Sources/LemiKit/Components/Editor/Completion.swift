import AppKit

/// 补全弹窗：输入标识符字符后自动请求核心 lang.complete（⌃空格 / Esc 显式请求），上下键选择、回车或 Tab 接受。
final class CompletionController: NSObject, NSTableViewDataSource, NSTableViewDelegate {
    weak var editor: CodeEditor?
    private var panel: NSPanel?
    private let table = NSTableView()
    private let scroll = NSScrollView()
    private var items: [JSON] = []
    private var from = 0, to = 0
    private var seq = 0
    private let debounce = Debouncer(ms: 90)

    init(editor: CodeEditor) {
        self.editor = editor
        super.init()
    }

    var isVisible: Bool { panel?.isVisible == true }

    func trigger(explicit: Bool) {
        guard let ed = editor, ed.isEditable, let ctx = ed.completionContext?() else { return }
        let run: () -> Void = { [weak self] in self?.request(ctx: ctx, explicit: explicit) }
        if explicit { run() } else { debounce.call(run) }
    }

    private func request(ctx: JSON, explicit: Bool) {
        guard let ed = editor else { return }
        seq += 1
        let my = seq
        var p = ctx
        let prefix = ed.completionPrefix
        let shift = (prefix as NSString).length
        p["language"] = JSON(ed.language)
        p["text"] = JSON(prefix + ed.string)
        p["pos"] = JSON(shift + ed.cursor)
        p["explicit"] = JSON(explicit)
        Task { @MainActor [weak self] in
            guard let r = try? await Core.shared.call("lang.complete", p), let self, self.seq == my else { return }
            var list = r["items"].arrayValue
            if list.contains(where: { $0["sort"].double != nil }) {
                list.sort { ($0["sort"].double ?? 0) < ($1["sort"].double ?? 0) }
            }
            self.items = list
            self.from = max(0, (r["from"].int ?? (shift + ed.cursor)) - shift)
            self.to = max(0, (r["to"].int ?? (shift + ed.cursor)) - shift)
            if list.isEmpty { self.hide() } else { self.show() }
        }
    }

    private func ensurePanel() -> NSPanel {
        if let p = panel { return p }
        let p = NSPanel(contentRect: NSRect(x: 0, y: 0, width: 380, height: 200), styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        p.hasShadow = true
        p.isOpaque = false
        p.backgroundColor = .clear
        let bg = NSVisualEffectView()
        bg.material = .menu
        bg.state = .active
        bg.wantsLayer = true
        bg.layer?.cornerRadius = 6
        bg.layer?.masksToBounds = true
        let col = NSTableColumn(identifier: .init("c"))
        table.addTableColumn(col)
        table.headerView = nil
        table.rowHeight = Theme.s(20)
        table.intercellSpacing = NSSize(width: 0, height: 0)
        table.backgroundColor = .clear
        table.dataSource = self
        table.delegate = self
        table.target = self
        table.doubleAction = #selector(accept)
        table.style = .plain
        scroll.documentView = table
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        bg.pin(scroll, insets: NSEdgeInsets(top: 4, left: 0, bottom: 4, right: 0))
        p.contentView = bg
        panel = p
        return p
    }

    private func show() {
        guard let ed = editor, let win = ed.window else { return }
        let p = ensurePanel()
        table.reloadData()
        table.selectRowIndexes([0], byExtendingSelection: false)
        table.scrollRowToVisible(0)
        let rows = min(10, items.count)
        let h = CGFloat(rows) * table.rowHeight + 8
        var caret = ed.textView.firstRect(forCharacterRange: NSRange(location: from, length: 0), actualRange: nil)
        if caret == .zero { caret = win.convertToScreen(ed.convert(ed.bounds, to: nil)) }
        var frame = NSRect(x: caret.minX - 22, y: caret.minY - h - 2, width: Theme.s(400), height: h)
        if let screen = win.screen?.visibleFrame, frame.minY < screen.minY { frame.origin.y = caret.maxY + 2 }
        p.setFrame(frame, display: true)
        if p.parent == nil { win.addChildWindow(p, ordered: .above) }
        p.orderFront(nil)
    }

    func hide() {
        guard let p = panel, p.isVisible else { return }
        p.parent?.removeChildWindow(p)
        p.orderOut(nil)
    }

    func handleKey(_ e: NSEvent) -> Bool {
        guard isVisible else { return false }
        switch e.keyCode {
        case 125: move(1); return true            // ↓
        case 126: move(-1); return true           // ↑
        case 121: move(8); return true            // PageDown
        case 116: move(-8); return true           // PageUp
        case 36, 76, 48: accept(); return true    // 回车、Tab
        case 53: hide(); return true              // Esc
        default: return false
        }
    }

    private func move(_ d: Int) {
        let r = max(0, min(items.count - 1, table.selectedRow + d))
        table.selectRowIndexes([r], byExtendingSelection: false)
        table.scrollRowToVisible(r)
    }

    @objc func accept() {
        guard let ed = editor, table.selectedRow >= 0, table.selectedRow < items.count else { hide(); return }
        let it = items[table.selectedRow]
        let insert = it["insert"].string ?? it["label"].str
        let len = (ed.string as NSString).length
        let f = min(from, len), t = max(f, min(max(to, ed.cursor), len))
        hide()
        ed.textView.insertText(insert, replacementRange: NSRange(location: f, length: t - f))
    }

    // MARK: 表格

    func numberOfRows(in tableView: NSTableView) -> Int { items.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let it = items[row]
        let v = (tableView.makeView(withIdentifier: .init("cell"), owner: nil) as? CompletionCell) ?? CompletionCell()
        v.identifier = .init("cell")
        v.set(label: it["label"].str, detail: it["detail"].str, kind: it["kind"].str)
        return v
    }

    static func icon(for kind: String) -> String {
        switch kind {
        case "table": return "table"
        case "view": return "view"
        case "column", "field": return "column"
        case "function": return "function"
        case "procedure": return "procedure"
        case "keyword": return "hash"
        case "alias": return "at"
        case "database", "schema", "catalog": return "database"
        case "command": return "terminal"
        case "index": return "index"
        default: return "dot"
        }
    }
}

final class CompletionCell: NSTableCellView {
    private let icon = NSImageView()
    private let label = NSTextField.label("", font: Theme.mono(12))
    private let detail = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    init() {
        super.init(frame: .zero)
        detail.alignment = .right
        let s = hstack([icon, label, spacer(), detail], spacing: 6)
        pin(s, insets: NSEdgeInsets(top: 0, left: 8, bottom: 0, right: 10))
        icon.widthAnchor.constraint(equalToConstant: 14).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(label l: String, detail d: String, kind: String) {
        label.stringValue = l
        detail.stringValue = d
        icon.image = Icons.image(CompletionController.icon(for: kind), size: 13)
        icon.contentTintColor = .secondaryLabelColor
    }
}
