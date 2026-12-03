import AppKit

// Elasticsearch 专属界面共用的小部件：表格、映射字段树、概览的事实格、可换行的标签串、带边框的代码框、链接按钮等。

// MARK: - 按钮与标签

enum ESKit {
    /// 工具行里的小按钮（可带图标）；primary 时按强调色着色（标签页里不设回车键，免得在输入框里回车误触）
    static func button(_ title: String, icon: String? = nil, primary: Bool = false, _ fn: @escaping () -> Void) -> Button {
        let b = Button(title: title, handler: fn)
        b.controlSize = .small
        b.font = Theme.smallFont
        if let icon {
            b.image = Icons.image(icon, size: Theme.s(11))
            b.imagePosition = .imageLeading
        }
        if primary { b.bezelColor = .controlAccentColor }
        return b
    }

    /// 文字链接（强调色、无边框）
    static func link(_ title: String, icon: String? = nil, mono: Bool = false, _ fn: @escaping () -> Void) -> NSButton {
        let b = ESLinkButton(title: title, handler: fn)
        b.isBordered = false
        b.bezelStyle = .inline
        let font = mono ? Theme.mono(12) : Theme.font(12.5)
        b.attributedTitle = NSAttributedString(string: title, attributes: [.foregroundColor: Palette.color("accent"), .font: font])
        if let icon {
            b.image = Icons.image(icon, size: Theme.s(12), color: Palette.color("accent"))
            b.imagePosition = .imageLeading
        }
        b.setContentHuggingPriority(.required, for: .horizontal)
        return b
    }

    /// 等宽文字的标签（截断，太长时悬停看全文）
    static func mono(_ s: String, color: NSColor = .labelColor, size: CGFloat = 12) -> NSTextField {
        let l = NSTextField.label(s, font: Theme.mono(size), color: color)
        l.lineBreakMode = .byTruncatingTail
        l.toolTip = s.count > 48 ? s : nil
        return l
    }

    /// 分区里的空状态（居中的淡色文字）
    static func empty(_ s: String) -> NSView {
        let v = NSView()
        let l = NSTextField.label(s, font: Theme.font, color: .secondaryLabelColor)
        v.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.centerXAnchor.constraint(equalTo: v.centerXAnchor), l.topAnchor.constraint(equalTo: v.topAnchor, constant: Theme.s(40))])
        return v
    }

    /// 红色的错误文字（就地显示）
    static func error(_ s: String) -> NSTextField {
        NSTextField.wrapping(s, font: Theme.smallFont, color: Palette.color("danger"), width: 640)
    }

    /// 可竖向滚动的内容（宽度跟随滚动区）
    static func scroll(_ content: NSView, insets: NSEdgeInsets = NSEdgeInsets()) -> NSScrollView {
        let doc = FlippedView()
        doc.pin(content, insets: insets)
        let s = NSScrollView()
        s.documentView = doc
        s.hasVerticalScroller = true
        s.autohidesScrollers = true
        s.drawsBackground = false
        doc.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: s.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: s.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: s.contentView.topAnchor)])
        return s
    }

    /// 圆角细边框的容器（表格、字段树、代码框外面一层）
    static func box(_ content: NSView, radius: CGFloat = 7, inset: CGFloat = 1) -> ColorView {
        let b = ColorView(color: .textBackgroundColor)
        b.borderColor = .separatorColor
        b.cornerRadius = radius
        b.wantsLayer = true
        b.layer?.cornerRadius = radius
        b.layer?.masksToBounds = true
        b.pin(content, insets: NSEdgeInsets(top: inset, left: inset, bottom: inset, right: inset))
        return b
    }

    /// 健康状态的颜色
    static func healthColor(_ h: String) -> NSColor {
        switch h {
        case "green": return Palette.color("success")
        case "yellow": return Palette.color("warning")
        case "red": return Palette.color("danger")
        default: return .secondaryLabelColor
        }
    }

    /// 数字按界面语言加千分位
    static func int(_ d: Double) -> String {
        let f = NumberFormatter()
        f.numberStyle = .decimal
        f.locale = Locale(identifier: L10n.lang == "en" ? "en_US" : "zh_CN")
        return f.string(from: NSNumber(value: d.rounded())) ?? String(Int(d))
    }

    /// 字节数（0 也显示 0 B，同网页版 formatBytes）
    static func bytes(_ n: Double) -> String {
        var v = n, i = 0
        let u = ["B", "KB", "MB", "GB", "TB"]
        while abs(v) >= 1024 && i < u.count - 1 { v /= 1024; i += 1 }
        return (i == 0 ? String(Int(v)) : String(format: v < 10 ? "%.1f" : "%.0f", v)) + " " + u[i]
    }
}

/// 链接按钮：悬停时手形光标
final class ESLinkButton: Button {
    override func resetCursorRects() { addCursorRect(bounds, cursor: .pointingHand) }
}

/// 不接鼠标的标签（叠在编辑器上的占位文字）
final class ESPassLabel: NSTextField {
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
}

// MARK: - 输入监听

/// 输入框、组合框的内容变化与结束编辑（delegate 是弱引用，由控件的关联对象持有）
final class ESWatcher: NSObject, NSTextFieldDelegate, NSComboBoxDelegate, NSSearchFieldDelegate {
    nonisolated(unsafe) static var key = 0
    private let change: (String) -> Void
    private let end: ((String) -> Void)?

    private init(change: @escaping (String) -> Void, end: ((String) -> Void)?) {
        self.change = change
        self.end = end
    }

    static func on(_ f: NSTextField, end: ((String) -> Void)? = nil, change: @escaping (String) -> Void) {
        let w = ESWatcher(change: change, end: end)
        f.delegate = w
        objc_setAssociatedObject(f, &key, w, .OBJC_ASSOCIATION_RETAIN)
    }

    func controlTextDidChange(_ n: Notification) {
        if let f = n.object as? NSTextField { change(f.stringValue) }
    }

    func controlTextDidEndEditing(_ n: Notification) {
        if let f = n.object as? NSTextField { end?(f.stringValue) }
    }

    func comboBoxSelectionDidChange(_ n: Notification) {
        guard let c = n.object as? NSComboBox, c.indexOfSelectedItem >= 0, let v = c.itemObjectValue(at: c.indexOfSelectedItem) as? String else { return }
        change(v)
    }
}

// MARK: - 代码框

/// 带圆角边框的代码编辑框（JSON 等），编辑器空着时显示占位文字；长行自动换行（同网页版 ES 编辑器，不随编辑器的换行设置）
final class ESCodeField: ColorView {
    let editor: CodeEditor
    private let placeholder: ESPassLabel
    var onChange: ((String) -> Void)?

    init(_ text: String, language: String = "json", placeholder ph: String = "", height: CGFloat? = nil, editable: Bool = true, lineNumbers: Bool = false) {
        editor = CodeEditor(lineNumbers: lineNumbers, editable: editable)
        placeholder = ESPassLabel(labelWithString: ph)
        super.init(frame: .zero)
        color = .textBackgroundColor
        borderColor = .separatorColor
        cornerRadius = 6
        editor.language = language
        editor.string = text
        pin(editor, insets: NSEdgeInsets(top: 2, left: 2, bottom: 2, right: 2))
        placeholder.font = Theme.editorFont
        placeholder.textColor = .placeholderTextColor
        placeholder.lineBreakMode = .byTruncatingTail
        addSubview(placeholder)
        placeholder.translatesAutoresizingMaskIntoConstraints = false
        // 文字起点：边框 2 + 文本容器内边距 4 + 行片段留白 5
        NSLayoutConstraint.activate([placeholder.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 11),
                                     placeholder.trailingAnchor.constraint(lessThanOrEqualTo: trailingAnchor, constant: -8),
                                     placeholder.topAnchor.constraint(equalTo: topAnchor, constant: 8)])
        updatePlaceholder()
        editor.onChange = { [weak self] in
            guard let self else { return }
            self.updatePlaceholder()
            self.onChange?(self.editor.string)
        }
        // 编辑器在缩放、设置变化时按设置重排换行，之后再套一次自动换行（订阅按先后调用）
        applyWrap()
        Theme.changed.on(self) { [weak self] in self?.applyWrap() }
        ClientSettings.shared.changed.on(self) { [weak self] in self?.applyWrap() }
        translatesAutoresizingMaskIntoConstraints = false
        if let height { heightAnchor.constraint(equalToConstant: Theme.s(height)).isActive = true }
    }
    required init?(coder: NSCoder) { fatalError() }

    var string: String {
        get { editor.string }
        set { editor.string = newValue; updatePlaceholder() }
    }

    private func updatePlaceholder() {
        placeholder.isHidden = placeholder.stringValue.isEmpty || !editor.string.isEmpty
    }

    private func applyWrap() {
        let tv = editor.textView
        tv.isHorizontallyResizable = false
        tv.textContainer?.widthTracksTextView = true
        tv.textContainer?.containerSize = NSSize(width: max(1, editor.scrollView.contentSize.width), height: CGFloat.greatestFiniteMagnitude)
        editor.scrollView.hasHorizontalScroller = false
    }
}

// MARK: - 表格

/// 表格的一行：可以带底色（改过的设置）
final class ESRowView: NSTableRowView {
    var tint: NSColor? { didSet { needsDisplay = true } }
    override func drawBackground(in dirtyRect: NSRect) {
        super.drawBackground(in: dirtyRect)
        if let t = tint {
            t.setFill()
            bounds.fill()
        }
    }
}

/// 小表格（设置、别名、别名指向的索引）：每格是任意视图，行可以带底色；只做展示与格内控件，不选行
final class ESTable: NSView, NSTableViewDataSource, NSTableViewDelegate {
    struct Col {
        var id: String
        var title: String
        var width: CGFloat
        var align: NSTextAlignment = .left
    }

    let table = NSTableView()
    let scroll = NSScrollView()
    // 表格在设 dataSource 时就问过一次行数：换了取数的闭包要重新载入
    var count: () -> Int = { 0 } { didSet { table.reloadData() } }
    var cell: (Int, String) -> NSView = { _, _ in NSView() } { didSet { table.reloadData() } }
    var tint: (Int) -> NSColor? = { _ in nil } { didSet { table.reloadData() } }

    init(cols: [Col], rowHeight: CGFloat = 26) {
        super.init(frame: .zero)
        for c in cols {
            let tc = NSTableColumn(identifier: .init(c.id))
            tc.title = c.title
            tc.width = Theme.s(c.width)
            tc.minWidth = 36
            tc.headerCell.alignment = c.align
            table.addTableColumn(tc)
        }
        table.style = .plain
        table.usesAlternatingRowBackgroundColors = true
        table.rowSizeStyle = .custom
        table.rowHeight = Theme.s(rowHeight)
        table.intercellSpacing = NSSize(width: 8, height: 0)
        table.columnAutoresizingStyle = .lastColumnOnlyAutoresizingStyle
        table.allowsColumnReordering = false
        table.selectionHighlightStyle = .none
        table.gridStyleMask = []
        table.dataSource = self
        table.delegate = self
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    func reload() { table.reloadData() }

    /// 不滚动时的整表高度（嵌在概览里的小表格）
    var fullHeight: CGFloat {
        (table.headerView?.frame.height ?? Theme.s(24)) + CGFloat(count()) * table.rowHeight + 2
    }

    /// 改一行的底色（编辑中不重载这一行）
    func setTint(row: Int) {
        (table.rowView(atRow: row, makeIfNecessary: false) as? ESRowView)?.tint = tint(row)
    }

    func numberOfRows(in tableView: NSTableView) -> Int { count() }

    func tableView(_ tableView: NSTableView, rowViewForRow row: Int) -> NSTableRowView? {
        let v = ESRowView()
        v.tint = tint(row)
        return v
    }

    func tableView(_ tableView: NSTableView, viewFor tc: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tc?.identifier.rawValue else { return nil }
        let content = cell(row, id)
        let wrap = NSTableCellView()
        wrap.addSubview(content)
        content.translatesAutoresizingMaskIntoConstraints = false
        let align = (tableView.tableColumns.first { $0.identifier.rawValue == id }?.headerCell.alignment) ?? .left
        var cs = [content.centerYAnchor.constraint(equalTo: wrap.centerYAnchor)]
        if align == .right {
            cs.append(content.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -2))
            cs.append(content.leadingAnchor.constraint(greaterThanOrEqualTo: wrap.leadingAnchor, constant: 2))
        } else {
            cs.append(content.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 2))
            cs.append(content.trailingAnchor.constraint(lessThanOrEqualTo: wrap.trailingAnchor, constant: -2))
        }
        if let f = content as? NSTextField, f.isEditable {
            // 可编辑的值占满整格
            cs.append(content.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -2))
        }
        NSLayoutConstraint.activate(cs)
        return wrap
    }
}

// MARK: - 映射字段树

/// 映射字段树的节点（NSOutlineView 按对象认节点）
final class ESMapItem: NSObject {
    let f: ESForms.MapField
    let children: [ESMapItem]
    init(_ f: ESForms.MapField) {
        self.f = f
        children = f.children.map(ESMapItem.init)
    }
}

/// 映射的字段树：字段、类型、参数三列，对象 / nested 与多字段可折叠；默认全部展开，折叠过的路径记在 collapsed 里
final class ESMappingOutline: NSView, NSOutlineViewDataSource, NSOutlineViewDelegate {
    let outline = NSOutlineView()
    private let scroll = NSScrollView()
    private var roots: [ESMapItem] = []
    private var restoring = false
    var onCollapse: ((String, Bool) -> Void)?

    override init(frame: NSRect) {
        super.init(frame: frame)
        for (id, title, w) in [("name", tr("structure.field"), 300.0), ("type", tr("es.st.type"), 150.0), ("params", tr("es.st.params"), 420.0)] {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = Theme.s(CGFloat(w))
            c.minWidth = 60
            outline.addTableColumn(c)
            if id == "name" { outline.outlineTableColumn = c }
        }
        outline.style = .plain
        outline.dataSource = self
        outline.delegate = self
        outline.rowSizeStyle = .custom
        outline.rowHeight = Theme.s(24)
        outline.indentationPerLevel = Theme.s(16)
        outline.usesAlternatingRowBackgroundColors = true
        outline.columnAutoresizingStyle = .lastColumnOnlyAutoresizingStyle
        outline.allowsColumnReordering = false
        outline.menu = NSMenu()
        outline.menu?.delegate = self
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(_ fields: [ESForms.MapField], collapsed: Set<String>) {
        roots = fields.map(ESMapItem.init)
        outline.reloadData()
        restoring = true
        func expand(_ items: [ESMapItem]) {
            for it in items where !it.children.isEmpty && !collapsed.contains(it.f.path) {
                outline.expandItem(it)
                expand(it.children)
            }
        }
        expand(roots)
        restoring = false
    }

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { (item as? ESMapItem)?.children.count ?? roots.count }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { (item as? ESMapItem)?.children[index] ?? roots[index] }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { !((item as? ESMapItem)?.children.isEmpty ?? true) }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let it = item as? ESMapItem, let id = tableColumn?.identifier.rawValue else { return nil }
        let l: NSTextField
        switch id {
        case "name":
            l = ESKit.mono(it.f.name, color: it.f.multi ? .secondaryLabelColor : .labelColor)
            if it.f.multi { l.font = NSFontManager.shared.convert(Theme.mono(12), toHaveTrait: .italicFontMask) }
            l.toolTip = it.f.path
        case "type":
            l = ESKit.mono(it.f.type, color: Palette.syntax("type"))
        default:
            let p = JSON.object(it.f.params)
            let text = it.f.params.isEmpty ? "" : ESForms.compact(p, 300)
            l = ESKit.mono(text, color: .secondaryLabelColor, size: 11.5)
            l.toolTip = it.f.params.isEmpty ? nil : p.pretty()
        }
        let cell = NSTableCellView()
        cell.textField = l
        cell.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), l.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -2),
                                     l.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func outlineViewItemDidExpand(_ n: Notification) {
        if !restoring, let it = n.userInfo?["NSObject"] as? ESMapItem { onCollapse?(it.f.path, false) }
    }
    func outlineViewItemDidCollapse(_ n: Notification) {
        if let it = n.userInfo?["NSObject"] as? ESMapItem { onCollapse?(it.f.path, true) }
    }
}

extension ESMappingOutline: NSMenuDelegate {
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        guard let it = outline.item(atRow: outline.clickedRow) as? ESMapItem else { return }
        // 同 JSON 树的右键：复制（字段定义）、复制名称（点号路径）
        var def = JSONObject()
        if !it.f.type.isEmpty { def["type"] = JSON(it.f.type) }
        for (k, v) in it.f.params.pairs { def[k] = v }
        menu.addItem(menuItem(tr("grid.copy"), icon: "copy") { Clipboard.copy(JSON.object(def).pretty()) })
        menu.addItem(menuItem(tr("explorer.copyName"), icon: "copy") { Clipboard.copy(it.f.path) })
    }
}

// MARK: - 概览

/// 概览的事实格：每格「名称 …… 值」，底部一条细线；按宽度自动排成几列（每列至少 240）
final class ESFactsView: NSView {
    private var cells: [NSView] = []
    private var heightC: NSLayoutConstraint!
    override var isFlipped: Bool { true }

    init(_ facts: [(String, String)]) {
        super.init(frame: .zero)
        for (k, v) in facts {
            let c = ColorView(color: nil)
            c.borderColor = .separatorColor
            c.borderEdges = .maxY
            let key = NSTextField.label(k, font: Theme.font, color: .secondaryLabelColor)
            key.setContentCompressionResistancePriority(.required, for: .horizontal)
            let val = ESKit.mono(v, size: 12.5)
            val.isSelectable = true
            val.alignment = .right
            val.toolTip = v.count > 24 ? v : nil
            let row = hstack([key, spacer(), val], spacing: 12)
            c.pin(row, insets: NSEdgeInsets(top: 0, left: 0, bottom: 1, right: 0))
            addSubview(c)
            cells.append(c)
        }
        translatesAutoresizingMaskIntoConstraints = false
        heightC = heightAnchor.constraint(equalToConstant: Theme.s(34) * CGFloat(max(1, facts.count)))
        heightC.isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    override func layout() {
        super.layout()
        let gap = Theme.s(28), minW = Theme.s(240), rowH = Theme.s(34)
        let w = bounds.width
        guard w > 0 else { return }
        let cols = max(1, min(cells.count, Int((w + gap) / (minW + gap))))
        let cw = (w - gap * CGFloat(cols - 1)) / CGFloat(cols)
        for (i, c) in cells.enumerated() {
            c.frame = NSRect(x: CGFloat(i % cols) * (cw + gap), y: CGFloat(i / cols) * rowH, width: cw, height: rowH)
        }
        let h = CGFloat((cells.count + cols - 1) / cols) * rowH
        if abs(heightC.constant - h) > 0.5 { heightC.constant = h }
    }
}

/// 可换行的一串视图（数据流的后备索引）
final class ESFlowView: NSView {
    private var items: [NSView] = []
    private var heightC: NSLayoutConstraint!
    override var isFlipped: Bool { true }

    init(_ views: [NSView]) {
        super.init(frame: .zero)
        items = views
        for v in views { addSubview(v) }
        translatesAutoresizingMaskIntoConstraints = false
        heightC = heightAnchor.constraint(equalToConstant: Theme.s(26))
        heightC.isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    override func layout() {
        super.layout()
        let gap = Theme.s(6)
        var x: CGFloat = 0, y: CGFloat = 0, lineH: CGFloat = 0
        for v in items {
            let s = v.fittingSize
            if x > 0 && x + s.width > bounds.width { x = 0; y += lineH + gap; lineH = 0 }
            v.frame = NSRect(x: x, y: y, width: s.width, height: s.height)
            x += s.width + gap
            lineH = max(lineH, s.height)
        }
        let h = y + lineH
        if abs(heightC.constant - h) > 0.5 { heightC.constant = h }
    }
}

/// 圆角细边框的小标签按钮（后备索引，点了打开它的结构）
final class ESChip: NSButton {
    private var handler: () -> Void = {}
    private var hovering = false

    convenience init(_ title: String, _ fn: @escaping () -> Void) {
        self.init(frame: .zero)
        handler = fn
        self.title = title
        isBordered = false
        font = Theme.mono(11.5)
        target = self
        action = #selector(fire)
        toolTip = title
    }

    @objc private func fire() { handler() }

    override var intrinsicContentSize: NSSize {
        let s = (title as NSString).size(withAttributes: [.font: font ?? Theme.mono(11.5)])
        return NSSize(width: ceil(s.width) + Theme.s(20), height: Theme.s(22))
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }
    override func mouseEntered(with event: NSEvent) { hovering = true; needsDisplay = true }
    override func mouseExited(with event: NSEvent) { hovering = false; needsDisplay = true }
    override func resetCursorRects() { addCursorRect(bounds, cursor: .pointingHand) }

    override func draw(_ dirtyRect: NSRect) {
        let r = bounds.insetBy(dx: 0.5, dy: 0.5)
        let p = NSBezierPath(roundedRect: r, xRadius: r.height / 2, yRadius: r.height / 2)
        let accent = Palette.color("accent")
        (hovering ? accent.withAlphaComponent(0.10) : NSColor.labelColor.withAlphaComponent(0.03)).setFill()
        p.fill()
        (hovering ? accent : NSColor.separatorColor).setStroke()
        p.lineWidth = 1
        p.stroke()
        let attrs: [NSAttributedString.Key: Any] = [.font: font ?? Theme.mono(11.5), .foregroundColor: hovering ? accent : NSColor.labelColor]
        let s = (title as NSString).size(withAttributes: attrs)
        (title as NSString).draw(at: NSPoint(x: (bounds.width - s.width) / 2, y: (bounds.height - s.height) / 2), withAttributes: attrs)
    }
}
