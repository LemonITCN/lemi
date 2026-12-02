import AppKit

/// 中间的多标签工作区：标签栏 + 当前标签内容；当前标签是生产连接时整个工作区红色边框。
final class WorkspaceViewController: NSViewController {
    private let tabBar = TabBarView()
    private let container = FlippedView()
    private let prodFrame = ProdFrameView()
    private let empty = NSStackView()
    private var shown: TabController?

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        tabBar.translatesAutoresizingMaskIntoConstraints = false
        container.translatesAutoresizingMaskIntoConstraints = false
        prodFrame.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(tabBar)
        root.addSubview(container)
        root.addSubview(prodFrame)
        NSLayoutConstraint.activate([
            tabBar.topAnchor.constraint(equalTo: root.topAnchor),
            tabBar.leadingAnchor.constraint(equalTo: root.leadingAnchor),
            tabBar.trailingAnchor.constraint(equalTo: root.trailingAnchor),
            tabBar.heightAnchor.constraint(equalToConstant: Theme.s(32)),
            container.topAnchor.constraint(equalTo: tabBar.bottomAnchor),
            container.leadingAnchor.constraint(equalTo: root.leadingAnchor),
            container.trailingAnchor.constraint(equalTo: root.trailingAnchor),
            container.bottomAnchor.constraint(equalTo: root.bottomAnchor),
            prodFrame.topAnchor.constraint(equalTo: container.topAnchor),
            prodFrame.leadingAnchor.constraint(equalTo: container.leadingAnchor),
            prodFrame.trailingAnchor.constraint(equalTo: container.trailingAnchor),
            prodFrame.bottomAnchor.constraint(equalTo: container.bottomAnchor),
        ])
        let icon = NSImageView(image: Icons.image("database", size: 40))
        icon.contentTintColor = .tertiaryLabelColor
        let text = NSTextField.label(tr("shell.noTabs"), font: Theme.font, color: .tertiaryLabelColor)
        empty.orientation = .vertical
        empty.spacing = 10
        empty.addArrangedSubview(icon)
        empty.addArrangedSubview(text)
        empty.translatesAutoresizingMaskIntoConstraints = false
        container.addSubview(empty)
        empty.centerXAnchor.constraint(equalTo: container.centerXAnchor).isActive = true
        empty.centerYAnchor.constraint(equalTo: container.centerYAnchor).isActive = true
        view = root

        let tm = TabManager.shared
        tabBar.onSelect = { tm.activate($0) }
        tabBar.onClose = { id in Task { await tm.close(id) } }
        tabBar.onMove = { tm.move(from: $0, to: $1) }
        tabBar.menuFor = { id in
            NSMenu(items: [
                menuItem(tr("shell.closeTab")) { Task { await tm.close(id) } },
                menuItem(tr("shell.closeOthers")) { Task { await tm.closeOthers(id) } },
                menuItem(tr("shell.closeAll")) { Task { await tm.closeAll() } },
            ])
        }
        tm.changed.on(self) { [weak self] in self?.refresh() }
        Store.shared.connsChanged.on(self) { [weak self] _ in self?.refresh() }
        refresh()
    }

    func refresh() {
        let tm = TabManager.shared
        tabBar.items = tm.tabs.map { t in
            TabBarView.Item(id: t.id, title: t.title, icon: TabRegistry.icon(t.kind), dirty: t.dirty, fromAI: t.fromAI, prod: t.isProd,
                            tooltip: [Store.shared.server(t.server)?.name, t.conn?.name, t.params["database"].string, t.fromAI ? tr("shell.fromAI") : nil]
                                .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "))
        }
        tabBar.activeID = tm.activeID
        empty.isHidden = !tm.tabs.isEmpty
        let cur = tm.active?.controller
        if cur !== shown {
            shown?.view.isHidden = true
            if let c = cur {
                if c.view.superview !== container {
                    addChild(c)
                    container.pin(c.view)
                }
                c.view.isHidden = false
                if let r = c.view.window, let fr = c.preferredFirstResponder { r.makeFirstResponder(fr) }
            }
            shown = cur
        }
        prodFrame.isHidden = !(tm.active?.isProd ?? false)
        view.window?.windowController.flatMap { $0 as? MainWindowController }?.updateTitle()
    }
}

extension NSViewController {
    /// 标签切换后要获得焦点的视图（编辑器、表格）。
    @objc var preferredFirstResponder: NSView? { nil }
}

/// 生产连接的红色边框（不接收鼠标）。
final class ProdFrameView: NSView {
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
    override func draw(_ dirtyRect: NSRect) {
        Palette.color("prod_border").setStroke()
        let p = NSBezierPath(rect: bounds.insetBy(dx: 1, dy: 1))
        p.lineWidth = 2
        p.stroke()
    }
}
