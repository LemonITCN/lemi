import AppKit

/// 侧栏顶部活动栏的一项（docs/desktop.md §9.2，同网页版 RailItem）：在侧栏显示一个面板，或直接打开一个页面。
struct ActivityItem {
    let id: String
    let icon: String
    /// 文案键
    let label: String
    let order: Int
    /// 侧栏面板（与 open 二选一）
    var panel: (() -> NSViewController)?
    /// 不占侧栏，直接打开（例如打开一个标签页）
    var open: (() -> Void)?
}

/// 活动栏的注册表：功能模块调用 register 加入（「连接」由主窗口注册；报告、定时任务、备份、健康等第二轮模块同样接入）。
enum ActivityRegistry {
    private(set) static var items: [ActivityItem] = []
    static let changed = Signal<Void>()

    static func register(_ item: ActivityItem) {
        items.removeAll { $0.id == item.id }
        items.append(item)
        items.sort { $0.order < $1.order }
        changed.emit()
    }
}

/// 活动栏：一排图标按钮，选中的着强调色并带下划线。只有一项时不显示（侧栏直接就是那一个面板）。
final class ActivityBar: NSView {
    var onSelect: ((ActivityItem) -> Void)?
    var selected = "" { didSet { refresh() } }
    private var buttons: [(ActivityItem, IconButton)] = []
    private let stack = NSStackView()
    private let line = ColorView()

    override init(frame: NSRect) {
        super.init(frame: frame)
        stack.orientation = .horizontal
        stack.spacing = Theme.s(2)
        stack.edgeInsets = NSEdgeInsets(top: 0, left: Theme.s(8), bottom: 0, right: Theme.s(8))
        pin(stack)
        line.color = .separatorColor
        line.translatesAutoresizingMaskIntoConstraints = false
        addSubview(line)
        NSLayoutConstraint.activate([
            line.leadingAnchor.constraint(equalTo: leadingAnchor), line.trailingAnchor.constraint(equalTo: trailingAnchor),
            line.bottomAnchor.constraint(equalTo: bottomAnchor), line.heightAnchor.constraint(equalToConstant: 1),
            heightAnchor.constraint(equalToConstant: Theme.s(30)),
        ])
        setAccessibilityRole(.tabGroup)
    }
    required init?(coder: NSCoder) { fatalError() }

    func reload(_ items: [ActivityItem]) {
        stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons = items.map { it in
            let b = IconButton(icon: it.icon, tooltip: tr(it.label), size: 16) { [weak self] in self?.onSelect?(it) }
            return (it, b)
        }
        // order ≥ 1000 的（设置）靠右，其余靠左
        for (it, b) in buttons where it.order < 1000 { stack.addArrangedSubview(b) }
        stack.addArrangedSubview(spacer())
        for (it, b) in buttons where it.order >= 1000 { stack.addArrangedSubview(b) }
        refresh()
    }

    private func refresh() {
        for (it, b) in buttons {
            let on = it.id == selected
            b.tint = on ? Palette.color("accent") : nil
            b.isOn = on
            b.setAccessibilityValue(on ? "1" : "0")
        }
    }
}

/// 侧栏宿主：顶部活动栏 + 当前面板。面板第一次选中时才创建，之后保留状态（对象树的展开、滚动位置）。
final class SidebarHost: NSViewController {
    let explorer: Sidebar
    private let bar = ActivityBar()
    private let body = NSView()
    private var panels: [String: NSViewController] = [:]
    private(set) var current = ""

    init(explorer: Sidebar) {
        self.explorer = explorer
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let root = NSView()
        let v = vstack([bar, body], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        bar.onSelect = { [weak self] it in self?.select(it) }
        ActivityRegistry.changed.on(self) { [weak self] in self?.reload() }
        reload()
    }

    private func reload() {
        let items = ActivityRegistry.items
        bar.isHidden = items.filter { $0.panel != nil || $0.open != nil }.count < 2
        bar.reload(items)
        let saved = ClientSettings.shared.ui("activity").str
        let target = items.first { $0.id == (current.isEmpty ? saved : current) && $0.panel != nil } ?? items.first { $0.panel != nil }
        if let t = target, t.id != current { select(t) }
    }

    func select(_ it: ActivityItem) {
        if let open = it.open { open(); return }
        guard let make = it.panel else { return }
        let vc = panels[it.id] ?? { let p = make(); addChild(p); panels[it.id] = p; return p }()
        body.subviews.forEach { $0.removeFromSuperview() }
        body.pin(vc.view)
        current = it.id
        bar.selected = it.id
        if ClientSettings.shared.ui("activity").str != it.id, ActivityRegistry.items.count > 1 { ClientSettings.shared.setUI("activity", JSON(it.id)) }
    }
}
