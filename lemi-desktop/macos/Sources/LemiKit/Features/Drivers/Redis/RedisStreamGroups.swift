import AppKit

/// Stream 的消费组侧栏（同网页版 StreamGroups.vue）：每个组的待确认数、消费者数、积压、已读、最后投递的 ID，
/// 点开看消费者（key_info.extra.groups，docs/drivers/redis.md §8.1）。可写时可以新建与删除消费组。
final class RedisStreamGroups: ColorView {
    var onCreate: (() -> Void)?
    var onDestroy: ((String) -> Void)?
    private var groups: [JSON] = []
    private var editable = false
    private var open = Set<String>()
    private let count = NSTextField.label("", font: Theme.font(11.5), color: .tertiaryLabelColor)
    private let addBtn = IconButton(icon: "plus", tooltip: tr("redis.groups.create"), size: 14)
    private let list = NSStackView()

    init() {
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.025)
        borderColor = .separatorColor
        borderEdges = .minX
        addBtn.handler = { [weak self] in self?.onCreate?() }
        let title = NSTextField.label(tr("redis.groups.title"), font: Theme.boldFont)
        let head = ColorView(color: nil)
        head.borderColor = .separatorColor
        head.borderEdges = .maxY
        head.pin(hstack([title, count, spacer(), addBtn], spacing: 6), insets: NSEdgeInsets(top: 0, left: 12, bottom: 0, right: 6))
        head.translatesAutoresizingMaskIntoConstraints = false
        head.heightAnchor.constraint(equalToConstant: Theme.s(34)).isActive = true
        list.orientation = .vertical
        list.alignment = .leading
        list.spacing = 0
        let doc = FlippedView()
        doc.addSubview(list)
        list.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([list.topAnchor.constraint(equalTo: doc.topAnchor), list.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     list.trailingAnchor.constraint(equalTo: doc.trailingAnchor), list.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        let scroll = NSScrollView()
        scroll.documentView = doc
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        doc.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: scroll.contentView.leadingAnchor), doc.trailingAnchor.constraint(equalTo: scroll.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: scroll.contentView.topAnchor)])
        let v = vstack([head, scroll], spacing: 0)
        for x in [head, scroll] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        pin(v, insets: NSEdgeInsets(top: 0, left: 1, bottom: 0, right: 0))
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: Theme.s(260)).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(_ groups: [JSON], editable: Bool) {
        self.groups = groups
        self.editable = editable
        render()
    }

    /// 自测：展开某个组
    func expand(_ name: String) {
        open.insert(name)
        render()
    }

    private static func num(_ v: JSON) -> String {
        if v.isNull || v.str.isEmpty { return "—" }
        return Double(v.str).map { Format.count(Int($0)) } ?? v.str
    }

    private static func idle(_ v: JSON) -> String {
        guard let ms = v.double, ms >= 0 else { return "—" }
        let s = RedisKit.shortDuration(Int(ms / 1000))
        return s.isEmpty ? "0s" : s
    }

    private func render() {
        count.stringValue = String(groups.count)
        addBtn.isHidden = !editable
        list.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if groups.isEmpty {
            let l = NSTextField.label(tr("redis.groups.empty"), font: Theme.font(12), color: .tertiaryLabelColor)
            list.addArrangedSubview(padded(l, NSEdgeInsets(top: 12, left: 12, bottom: 12, right: 12)))
            return
        }
        for g in groups { add(group: g) }
    }

    private func add(group g: JSON) {
        let name = g["name"].str
        let isOpen = open.contains(name)
        // 组头：展开箭头、组名、删除
        let chevron = NSImageView(image: Icons.image(isOpen ? "chevron-down" : "chevron-right", size: Theme.s(12), color: .tertiaryLabelColor))
        let title = NSTextField.label(name, font: .monospacedSystemFont(ofSize: Theme.s(12.5), weight: .medium))
        title.toolTip = name
        title.setContentCompressionResistancePriority(.init(10), for: .horizontal)
        var headViews: [NSView] = [chevron, title, spacer()]
        if editable {
            headViews.append(IconButton(icon: "trash", tooltip: tr("redis.groups.destroy"), size: 13) { [weak self] in self?.onDestroy?(name) })
        }
        let head = RedisClickRow(hstack(headViews, spacing: 4)) { [weak self] in
            guard let self else { return }
            if self.open.contains(name) { self.open.remove(name) } else { self.open.insert(name) }
            self.render()
        }
        head.heightAnchor.constraint(equalToConstant: Theme.s(26)).isActive = true

        // 数字：两列，最后投递的 ID 占一整行
        func fact(_ label: String, _ value: String, mono: Bool = false) -> NSView {
            let l = NSTextField.label(label, font: Theme.font(11), color: .tertiaryLabelColor)
            let v = NSTextField.label(value, font: mono ? Theme.mono(12) : .monospacedDigitSystemFont(ofSize: Theme.s(12.5), weight: .regular))
            v.lineBreakMode = .byCharWrapping
            v.maximumNumberOfLines = 2
            return vstack([l, v], spacing: 1)
        }
        let grid = NSGridView(views: [
            [fact(tr("redis.groups.pending"), Self.num(g["pending"])), fact(tr("redis.groups.consumers"), Self.num(g["consumers"]))],
            [fact(tr("redis.groups.lag"), Self.num(g["lag"])), fact(tr("redis.groups.entriesRead"), Self.num(g["entries_read"]))],
        ])
        grid.rowSpacing = 6
        grid.columnSpacing = 12
        grid.column(at: 0).width = Theme.s(104)
        let last = fact(tr("redis.groups.lastId"), g["last_delivered_id"].str.isEmpty ? "—" : g["last_delivered_id"].str, mono: true)
        var body: [NSView] = [grid, last]
        if isOpen {
            let cons = g["consumer_list"].arrayValue
            if cons.isEmpty {
                body.append(NSTextField.label(tr("redis.groups.noConsumers"), font: Theme.font(12), color: .tertiaryLabelColor))
            } else {
                // 每个消费者两行：名字一行，待确认与空闲一行（侧栏窄，放一行会把名字截得太短）
                var rows: [NSView] = []
                for c in cons {
                    let n = NSTextField.label(c["name"].str, font: Theme.mono(12))
                    n.toolTip = c["name"].str
                    n.lineBreakMode = .byTruncatingMiddle
                    n.setContentCompressionResistancePriority(.init(10), for: .horizontal)
                    let stats = tr("redis.groups.pending") + " " + Self.num(c["pending"]) + "  ·  " + tr("redis.groups.idle") + " " + Self.idle(c["idle_ms"])
                    let s = NSTextField.label(stats, font: .monospacedDigitSystemFont(ofSize: Theme.s(11), weight: .regular), color: .secondaryLabelColor)
                    let r = vstack([n, s], spacing: 1)
                    n.translatesAutoresizingMaskIntoConstraints = false
                    n.widthAnchor.constraint(lessThanOrEqualTo: r.widthAnchor).isActive = true
                    rows.append(r)
                }
                let consBox = ColorView(color: NSColor.labelColor.withAlphaComponent(0.035))
                consBox.cornerRadius = 5
                let s = vstack(rows, spacing: 5)
                for r in rows { r.translatesAutoresizingMaskIntoConstraints = false; r.widthAnchor.constraint(equalTo: s.widthAnchor).isActive = true }
                consBox.pin(s, insets: NSEdgeInsets(top: 6, left: 8, bottom: 6, right: 8))
                body.append(consBox)
            }
        }
        let bodyStack = vstack(body, spacing: 8)
        let content = vstack([head, padded(bodyStack, NSEdgeInsets(top: 2, left: 18, bottom: 0, right: 4))], spacing: 2)
        for x in content.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true }
        for x in body where x !== grid { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: bodyStack.widthAnchor).isActive = true }
        let box = ColorView(color: nil)
        box.borderColor = .separatorColor
        box.borderEdges = .maxY
        box.pin(content, insets: NSEdgeInsets(top: 6, left: 8, bottom: 10, right: 6))
        list.addArrangedSubview(box)
        box.translatesAutoresizingMaskIntoConstraints = false
        box.widthAnchor.constraint(equalTo: list.widthAnchor).isActive = true
    }
}

/// 整行可点的视图（消费组的组头）
final class RedisClickRow: NSView {
    private let fn: () -> Void
    init(_ content: NSView, _ fn: @escaping () -> Void) {
        self.fn = fn
        super.init(frame: .zero)
        pin(content)
        translatesAutoresizingMaskIntoConstraints = false
    }
    required init?(coder: NSCoder) { fatalError() }
    override func mouseDown(with event: NSEvent) {}
    override func mouseUp(with event: NSEvent) {
        if bounds.contains(convert(event.locationInWindow, from: nil)) { fn() }
    }
    override func resetCursorRects() { addCursorRect(bounds, cursor: .pointingHand) }
}
