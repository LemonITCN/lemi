import AppKit

// Redis 专属界面共用的小控件：胶囊按钮（TTL）、带文字的无边框按钮、图片预览、空状态、错误框、小对话框、键值对编辑行。
// 一律在 draw 里自己画（离屏自测用 cacheDisplay 取图，层属性的背景取不到）。

/// 胶囊形的可点按钮：图标 + 等宽文字（键信息条上的 TTL）。不可用时只显示，不响应。
final class RedisPill: NSControl {
    var handler: (() -> Void)?
    var text: String { didSet { invalidateIntrinsicContentSize(); needsDisplay = true; setAccessibilityLabel(text) } }
    private let icon: String
    private var hovering = false

    init(icon: String, text: String) {
        self.icon = icon
        self.text = text
        super.init(frame: .zero)
        setContentHuggingPriority(.required, for: .horizontal)
        setContentCompressionResistancePriority(.defaultHigh, for: .horizontal)
        setAccessibilityRole(.button)
        setAccessibilityLabel(text)
    }
    required init?(coder: NSCoder) { fatalError() }

    override var isFlipped: Bool { true }
    private var textFont: NSFont { .monospacedDigitSystemFont(ofSize: Theme.s(11.5), weight: .regular) }
    private var attrs: [NSAttributedString.Key: Any] {
        [.font: textFont, .foregroundColor: isEnabled && hovering ? NSColor.labelColor : NSColor.secondaryLabelColor]
    }
    override var intrinsicContentSize: NSSize {
        let w = (text as NSString).size(withAttributes: attrs).width
        return NSSize(width: ceil(w) + Theme.s(31), height: Theme.s(22))
    }
    override var isEnabled: Bool { didSet { needsDisplay = true } }

    override func draw(_ dirtyRect: NSRect) {
        guard let ctx = NSGraphicsContext.current?.cgContext else { return }
        let r = bounds.insetBy(dx: 0.5, dy: 0.5)
        let p = NSBezierPath(roundedRect: r, xRadius: r.height / 2, yRadius: r.height / 2)
        (hovering && isEnabled ? NSColor.labelColor.withAlphaComponent(0.06) : NSColor.textBackgroundColor).setFill()
        p.fill()
        (hovering && isEnabled ? Palette.color("accent") : NSColor.separatorColor).setStroke()
        p.lineWidth = 1
        p.stroke()
        let s = Theme.s(13)
        Icons.draw(icon, in: NSRect(x: Theme.s(9), y: (bounds.height - s) / 2, width: s, height: s), color: .secondaryLabelColor, ctx: ctx)
        let a = attrs
        let sz = (text as NSString).size(withAttributes: a)
        (text as NSString).draw(at: NSPoint(x: Theme.s(26), y: (bounds.height - sz.height) / 2), withAttributes: a)
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }
    override func mouseEntered(with event: NSEvent) { hovering = true; needsDisplay = true }
    override func mouseExited(with event: NSEvent) { hovering = false; needsDisplay = true }
    override func mouseDown(with event: NSEvent) {
        guard isEnabled else { return }
        handler?()
    }
    override func resetCursorRects() { if isEnabled { addCursorRect(bounds, cursor: .pointingHand) } }
}

/// 无边框的「图标 + 文字」按钮（工具栏里的次要动作：插入到头部、添加条目…），悬停时浅色底
final class RedisGhostButton: NSButton {
    var handler: (() -> Void)?
    private var hovering = false
    private let tint: NSColor?

    init(_ title: String, icon: String, tint: NSColor? = nil, handler: (() -> Void)? = nil) {
        self.tint = tint
        self.handler = handler
        super.init(frame: .zero)
        isBordered = false
        bezelStyle = .regularSquare
        image = Icons.image(icon, size: Theme.s(14), color: tint ?? .secondaryLabelColor)
        imagePosition = .imageLeading
        imageHugsTitle = true
        attributedTitle = NSAttributedString(string: title, attributes: [.font: Theme.font(12), .foregroundColor: tint ?? NSColor.labelColor])
        target = self
        action = #selector(fire)
        setContentHuggingPriority(.required, for: .horizontal)
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: Theme.s(24)).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    @objc private func fire() { handler?() }
    override var intrinsicContentSize: NSSize {
        let s = super.intrinsicContentSize
        return NSSize(width: s.width + Theme.s(12), height: Theme.s(24))
    }
    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }
    override func mouseEntered(with event: NSEvent) { hovering = true; needsDisplay = true }
    override func mouseExited(with event: NSEvent) { hovering = false; needsDisplay = true }
    override func draw(_ dirtyRect: NSRect) {
        if (hovering && isEnabled) || isHighlighted {
            NSColor.labelColor.withAlphaComponent(isHighlighted ? 0.14 : 0.08).setFill()
            NSBezierPath(roundedRect: bounds.insetBy(dx: 1, dy: 1), xRadius: 5, yRadius: 5).fill()
        }
        super.draw(dirtyRect)
    }
}

/// 图片预览：按比例缩小放进可用区域（不放大），透明部分下面画棋盘格
final class RedisImagePreview: ColorView {
    var image: NSImage? { didSet { needsDisplay = true } }
    var placeholder = "" { didSet { needsDisplay = true } }

    init() {
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.025)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func draw(_ dirtyRect: NSRect) {
        super.draw(dirtyRect)
        let area = bounds.insetBy(dx: 16, dy: 16)
        guard let im = image, im.size.width > 0, im.size.height > 0, area.width > 0, area.height > 0 else {
            let a: [NSAttributedString.Key: Any] = [.font: Theme.font, .foregroundColor: NSColor.tertiaryLabelColor]
            let s = (placeholder as NSString).size(withAttributes: a)
            (placeholder as NSString).draw(at: NSPoint(x: (bounds.width - s.width) / 2, y: (bounds.height - s.height) / 2), withAttributes: a)
            return
        }
        let k = min(1, min(area.width / im.size.width, area.height / im.size.height))
        let w = floor(im.size.width * k), h = floor(im.size.height * k)
        let r = NSRect(x: area.minX + (area.width - w) / 2, y: area.minY, width: w, height: h)
        // 棋盘格
        NSGraphicsContext.saveGraphicsState()
        NSBezierPath(roundedRect: r, xRadius: 4, yRadius: 4).addClip()
        NSColor.textBackgroundColor.setFill()
        r.fill()
        NSColor.labelColor.withAlphaComponent(0.07).setFill()
        let cell: CGFloat = 8
        var y = r.minY, row = 0
        while y < r.maxY {
            var x = r.minX + (row % 2 == 0 ? 0 : cell)
            while x < r.maxX {
                NSRect(x: x, y: y, width: cell, height: cell).intersection(r).fill()
                x += cell * 2
            }
            y += cell
            row += 1
        }
        im.draw(in: r, from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: true, hints: [.interpolation: NSNumber(value: NSImageInterpolation.high.rawValue)])
        NSGraphicsContext.restoreGraphicsState()
        NSColor.separatorColor.setStroke()
        let b = NSBezierPath(roundedRect: r.insetBy(dx: -0.5, dy: -0.5), xRadius: 4, yRadius: 4)
        b.lineWidth = 1
        b.stroke()
    }
}

enum RedisViews {
    /// 居中的空状态：图标、说明、可选按钮
    static func state(icon: String, text: String, button: NSView? = nil) -> NSView {
        let box = NSView()
        let im = NSImageView(image: Icons.image(icon, size: Theme.s(28), color: .tertiaryLabelColor))
        let l = NSTextField.wrapping(text, font: Theme.font, color: .secondaryLabelColor, width: 420)
        l.alignment = .center
        l.isSelectable = false
        var views: [NSView] = [im, l]
        if let button { views.append(button) }
        let s = vstack(views, spacing: 10, align: .centerX)
        s.translatesAutoresizingMaskIntoConstraints = false
        box.addSubview(s)
        NSLayoutConstraint.activate([s.centerXAnchor.constraint(equalTo: box.centerXAnchor), s.centerYAnchor.constraint(equalTo: box.centerYAnchor, constant: -20),
                                     s.leadingAnchor.constraint(greaterThanOrEqualTo: box.leadingAnchor, constant: 24)])
        return box
    }

    /// 红底的错误框（只钉住上、左、右）
    static func errorBox(_ text: String) -> NSView {
        let box = NSView()
        let card = ColorView(color: Palette.color("danger").withAlphaComponent(0.08))
        card.cornerRadius = 6
        let icon = NSImageView(image: Icons.image("error", size: Theme.s(16), color: Palette.color("danger")))
        let l = NSTextField.wrapping(text, font: Theme.mono(12), color: Palette.color("danger"), width: 640)
        card.pin(hstack([icon, l], spacing: 8, align: .top), insets: NSEdgeInsets(top: 12, left: 14, bottom: 12, right: 14))
        card.translatesAutoresizingMaskIntoConstraints = false
        box.addSubview(card)
        NSLayoutConstraint.activate([card.topAnchor.constraint(equalTo: box.topAnchor, constant: 16), card.leadingAnchor.constraint(equalTo: box.leadingAnchor, constant: 16),
                                     card.trailingAnchor.constraint(lessThanOrEqualTo: box.trailingAnchor, constant: -16)])
        return box
    }

    /// 只读的命令预览（redis 着色，不显示行号，细边框）；height 为空时按行数定高（最多 maxHeight）
    static func commands(_ statements: [String], maxHeight: CGFloat = 260, height: CGFloat? = nil) -> NSView {
        let ed = CodeEditor(lineNumbers: false, editable: false)
        ed.language = "redis"
        ed.string = statements.joined(separator: "\n")
        let box = ColorView(color: .textBackgroundColor)
        box.borderColor = .separatorColor
        box.pin(ed, insets: NSEdgeInsets(top: 1, left: 1, bottom: 1, right: 1))
        box.translatesAutoresizingMaskIntoConstraints = false
        if let height {
            box.heightAnchor.constraint(greaterThanOrEqualToConstant: height).isActive = true
        } else {
            box.heightAnchor.constraint(equalToConstant: min(maxHeight, CGFloat(max(1, statements.count)) * Theme.s(18) + 18)).isActive = true
        }
        return box
    }

    /// 等宽字体的输入框
    static func monoField(_ value: String = "", placeholder: String = "", width: CGFloat? = nil) -> NSTextField {
        let f = NSTextField.input(value, placeholder: placeholder, width: width)
        f.font = Theme.mono(12)
        return f
    }

    /// 带边框与滚动条的多行等宽输入框
    static func textArea(_ value: String = "", placeholder: String = "", height: CGFloat = 110) -> (NSScrollView, PlaceholderTextView) {
        let tv = PlaceholderTextView()
        tv.isRichText = false
        tv.font = Theme.mono(12)
        tv.string = value
        tv.placeholder = placeholder
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.isAutomaticDashSubstitutionEnabled = false
        tv.isAutomaticTextReplacementEnabled = false
        tv.isAutomaticSpellingCorrectionEnabled = false
        tv.isContinuousSpellCheckingEnabled = false
        tv.allowsUndo = true
        tv.textContainerInset = NSSize(width: 4, height: 5)
        tv.isVerticallyResizable = true
        tv.autoresizingMask = [.width]
        tv.textContainer?.widthTracksTextView = true
        let s = NSScrollView()
        s.documentView = tv
        s.hasVerticalScroller = true
        s.autohidesScrollers = true
        s.borderType = .bezelBorder
        s.translatesAutoresizingMaskIntoConstraints = false
        s.heightAnchor.constraint(equalToConstant: height).isActive = true
        return (s, tv)
    }

    /// 一行警告 / 说明：图标 + 文字
    static func noteLine(_ text: String, icon: String = "warning", color: NSColor = Palette.color("warning"), bold: Bool = false, width: CGFloat = 520) -> NSView {
        let im = NSImageView(image: Icons.image(icon, size: Theme.s(14), color: color))
        let l = NSTextField.wrapping(text, font: bold ? Theme.boldFont : Theme.font, color: color, width: width)
        return hstack([im, l], spacing: 6, align: .top)
    }
}

/// 小对话框：标题、内容、底部左侧的次要按钮与右侧按钮（TTL、改名、插入元素、添加条目、新建消费组、将执行的命令）
final class RedisSheet: SheetController {
    let msg = MessageBar()
    private let titleText: String
    private let content: NSView
    private var left: [NSView] = []
    private var right: [NSView] = []
    /// 打开后获得焦点的控件
    var focus: NSView?

    init(title: String, content: NSView) {
        titleText = title
        self.content = content
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 按钮：左侧放次要动作，右侧依次是取消与主按钮
    func buttons(left: [NSView] = [], right: [NSView]) {
        self.left = left
        self.right = right
    }

    override func loadView() {
        let t = NSTextField.label(titleText, font: .systemFont(ofSize: Theme.s(14), weight: .semibold))
        let bottom = hstack(left + [msg, spacer()] + right, spacing: 8)
        let v = vstack([t, content, bottom], spacing: 14)
        v.edgeInsets = NSEdgeInsets(top: 18, left: 20, bottom: 16, right: 20)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -40).isActive = true }
        content.setContentHuggingPriority(.init(1), for: .vertical)
        view = v
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        if let f = focus { view.window?.makeFirstResponder(f) }
    }

    /// 取消按钮（Esc）
    func cancelButton(_ title: String = tr("common.cancel")) -> Button {
        let b = Button(title: title) { [weak self] in self?.dismiss() }
        b.keyEquivalent = "\u{1b}"
        return b
    }
}

/// 一组「字段 / 值」输入行（新建 hash、stream、zset 键与 Stream 添加条目），末尾「添加一行」
final class RedisPairsEditor: NSStackView {
    private let rowsBox = NSStackView()
    private var placeholders: (String, String)
    private var fields: [(NSTextField, NSTextField)] = []
    private let addTitle: String

    init(placeholders: (String, String), addTitle: String, rows: [(String, String)] = [("", "")]) {
        self.placeholders = placeholders
        self.addTitle = addTitle
        super.init(frame: .zero)
        orientation = .vertical
        alignment = .leading
        spacing = 6
        rowsBox.orientation = .vertical
        rowsBox.alignment = .leading
        rowsBox.spacing = 6
        addArrangedSubview(rowsBox)
        rowsBox.translatesAutoresizingMaskIntoConstraints = false
        rowsBox.widthAnchor.constraint(equalTo: widthAnchor).isActive = true
        let add = RedisGhostButton(addTitle, icon: "plus") { [weak self] in self?.addRow("", "", focus: true) }
        addArrangedSubview(add)
        for r in rows { addRow(r.0, r.1, focus: false) }
    }
    required init(coder: NSCoder) { fatalError() }

    var pairs: [(String, String)] { fields.map { ($0.0.stringValue, $0.1.stringValue) } }

    /// 换占位提示（zset 为成员 / 分数，其余为字段 / 值）
    func setPlaceholders(_ p: (String, String)) {
        placeholders = p
        for (a, b) in fields {
            a.placeholderString = p.0
            b.placeholderString = p.1
        }
    }

    /// 清空全部行（之后再 addRow）
    func removeAll() {
        fields = []
        rowsBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
    }

    func addRow(_ a: String, _ b: String, focus: Bool) {
        let fa = RedisViews.monoField(a, placeholder: placeholders.0)
        let fb = RedisViews.monoField(b, placeholder: placeholders.1)
        let del = IconButton(icon: "close", tooltip: tr("common.delete"), size: 13)
        let row = hstack([fa, fb, del], spacing: 6)
        fa.widthAnchor.constraint(equalTo: fb.widthAnchor, multiplier: 0.72).isActive = true
        fb.setContentHuggingPriority(.init(1), for: .horizontal)
        del.handler = { [weak self, weak row, weak fa] in
            guard let self, let row, let fa, self.fields.count > 1 else { return }
            self.fields.removeAll { $0.0 === fa }
            row.removeFromSuperview()
            self.updateDeletes()
        }
        fields.append((fa, fb))
        rowsBox.addArrangedSubview(row)
        row.translatesAutoresizingMaskIntoConstraints = false
        row.widthAnchor.constraint(equalTo: rowsBox.widthAnchor).isActive = true
        updateDeletes()
        if focus { window?.makeFirstResponder(fa) }
    }

    private func updateDeletes() {
        for v in rowsBox.arrangedSubviews {
            (v as? NSStackView)?.arrangedSubviews.compactMap { $0 as? IconButton }.forEach { $0.isEnabled = fields.count > 1 }
        }
    }
}
