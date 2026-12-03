import AppKit

/// 主窗口（docs/desktop.md §9.2）：左侧对象树、中间多标签工作区、右侧智能体面板（可收起、拖宽，挤压主区）、底部状态栏。
/// 窗口标题显示当前服务器 / 连接 / 库；生产连接红框在工作区里画。
public final class MainWindowController: NSWindowController, NSWindowDelegate, NSToolbarDelegate, NSSplitViewDelegate {
    let split = NSSplitViewController()
    let sidebar = Sidebar()
    /// 侧栏宿主：活动栏 + 当前面板（对象树、报告列表……）
    lazy var sidebarHost = SidebarHost(explorer: sidebar)
    let workspaceVC = WorkspaceViewController()
    let agent = AgentPanel()
    let statusBar = StatusBarView()
    private var sidebarItem: NSSplitViewItem!
    private var aiItem: NSSplitViewItem!
    private let coreBanner = CoreBannerView()
    var onCloseRequest: (() -> Void)?

    public init(offscreen: Bool = false) {
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1360, height: 860),
                         styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView], backing: .buffered, defer: offscreen)
        w.title = "Lemi"
        w.minSize = NSSize(width: 900, height: 560)
        w.isReleasedWhenClosed = false
        w.tabbingMode = .disallowed
        super.init(window: w)
        w.delegate = self
        // 侧栏：顶部活动栏 + 面板；「连接」（对象树）是第一项，第二轮的报告、定时任务、备份、健康等模块同样注册进来
        ActivityRegistry.register(ActivityItem(id: "explorer", icon: "database", label: "explorer.title", order: 10, panel: { [sidebar] in sidebar }))
        sidebarItem = NSSplitViewItem(sidebarWithViewController: sidebarHost)
        sidebarItem.minimumThickness = 200
        sidebarItem.maximumThickness = 560
        sidebarItem.canCollapse = true
        let mainItem = NSSplitViewItem(viewController: workspaceVC)
        mainItem.minimumThickness = 360
        aiItem = NSSplitViewItem(viewController: agent)
        aiItem.minimumThickness = 300
        aiItem.maximumThickness = 900
        aiItem.canCollapse = true
        aiItem.holdingPriority = .init(260)
        split.splitViewItems = [sidebarItem, mainItem, aiItem]
        split.splitView.dividerStyle = .thin
        split.splitView.autosaveName = offscreen ? nil : "LemiMainSplit"
        let st = ClientSettings.shared
        aiItem.isCollapsed = !(st.ui("ai_open").bool ?? false)

        let container = NSViewController()
        // 把 .sql 或 SQLite 数据库文件拖进窗口：同「文件 → 打开…」
        let root = FileDropView()
        root.onDrop = { LemiApp.delegate?.openDocuments($0) }
        let v = vstack([coreBanner, split.view, statusBar], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        split.view.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        root.addOverlay()
        container.view = root
        container.addChild(split)
        w.contentViewController = container
        w.setContentSize(NSSize(width: 1360, height: 860))
        // 第一次打开（没有记住的分栏位置）时侧栏给 250pt，最小宽度 200 放不下几层缩进后的表名
        if offscreen || UserDefaults.standard.object(forKey: "NSSplitView Subview Frames LemiMainSplit") == nil {
            root.layoutSubtreeIfNeeded()
            split.splitView.setPosition(Theme.s(250), ofDividerAt: 0)
        }
        if !offscreen {
            w.setFrameAutosaveName("LemiMainWindow")
            if !w.setFrameUsingName("LemiMainWindow") { w.center() }
        }
        if #available(macOS 11.0, *) { w.toolbarStyle = .unified }
        let tb = NSToolbar(identifier: "LemiMain")
        tb.delegate = self
        tb.displayMode = .iconOnly
        tb.allowsUserCustomization = false
        w.toolbar = tb
        coreBanner.isHidden = true
        coreBanner.onRestart = { [weak self] in self?.restartCore() }
        Core.shared.stateChanged.on(self) { [weak self] s in self?.coreStateChanged(s) }
        TabManager.shared.activeChanged.on(self) { [weak self] in self?.updateTitle() }
        updateTitle()
    }

    required init?(coder: NSCoder) { fatalError() }

    // MARK: 标题

    func updateTitle() {
        guard let w = window else { return }
        var parts: [String] = []
        if let t = TabManager.shared.active {
            parts.append(Store.shared.server(t.server)?.name ?? "")
            if let c = t.conn { parts.append(c.name) }
            if let db = t.params["database"].string, !db.isEmpty { parts.append(db) }
        } else if let n = sidebar.isViewLoaded ? sidebar.selectedNode : nil {
            parts.append(Store.shared.server(n.server)?.name ?? "")
        }
        w.title = "Lemi"
        if #available(macOS 11.0, *) { w.subtitle = parts.filter { !$0.isEmpty }.joined(separator: " / ") }
    }

    // MARK: 工具栏

    private static let newConsoleID = NSToolbarItem.Identifier("lemi.newConsole")
    private static let aiID = NSToolbarItem.Identifier("lemi.ai")
    private static let newConnID = NSToolbarItem.Identifier("lemi.newConnection")

    public func toolbarDefaultItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        var ids: [NSToolbarItem.Identifier] = [.toggleSidebar]
        if #available(macOS 11.0, *) { ids.append(.sidebarTrackingSeparator) }
        ids += [MainWindowController.newConnID, .flexibleSpace, MainWindowController.newConsoleID, MainWindowController.aiID]
        return ids
    }
    public func toolbarAllowedItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] { toolbarDefaultItemIdentifiers(toolbar) }

    public func toolbar(_ toolbar: NSToolbar, itemForItemIdentifier id: NSToolbarItem.Identifier, willBeInsertedIntoToolbar flag: Bool) -> NSToolbarItem? {
        let item = NSToolbarItem(itemIdentifier: id)
        switch id {
        case MainWindowController.newConsoleID:
            item.label = tr("explorer.newConsole")
            item.toolTip = tr("explorer.newConsole") + " (⌘T)"
            item.image = Icons.image("terminal", size: 17)
            item.action = #selector(newConsole(_:))
        case MainWindowController.aiID:
            item.label = tr("agent.title")
            item.toolTip = tr("agent.title") + " (⌘J)"
            item.image = Icons.image("assistant", size: 17)
            item.action = #selector(toggleAIPanel(_:))
        case MainWindowController.newConnID:
            item.label = tr("explorer.newConnection")
            item.toolTip = tr("explorer.newConnection")
            item.image = Icons.image("plus", size: 16)
            item.action = #selector(newConnection(_:))
        default: return nil
        }
        item.target = self
        if #available(macOS 11.0, *) { item.isBordered = true }
        return item
    }

    // MARK: 命令

    @objc func toggleAIPanel(_ sender: Any?) {
        aiItem.animator().isCollapsed.toggle()
        ClientSettings.shared.setUI("ai_open", JSON(!aiItem.isCollapsed))
        if !aiItem.isCollapsed { agent.composer.focus() }
    }

    var aiOpen: Bool { !aiItem.isCollapsed }

    func setAIOpen(_ open: Bool) { aiItem.isCollapsed = !open }

    @objc func toggleSidebarPanel(_ sender: Any?) { split.toggleSidebar(sender) }

    /// 新建控制台：当前选中的连接或当前标签的连接。
    @objc func newConsole(_ sender: Any?) {
        if let v = sidebar.selectedNode as? NavNode, let c = v.conn { Open.console(v.sid, v.ws, c, db: v.db, catalog: v.catalog); return }
        if let c = sidebar.selectedNode as? ConnNode, let conn = c.conn { Open.console(c.sid, c.ws, conn); return }
        if let t = TabManager.shared.active, let c = t.conn { Open.console(t.server, t.workspace, c, db: t.params["database"].str, catalog: t.params["catalog"].str); return }
        Toast.show(tr("mac.console.pickConnection"), in: window)
    }

    @objc func newConnection(_ sender: Any?) { sidebar.newConnectionAction(sender) }
    @objc func addServer(_ sender: Any?) { ServerSheets.addServer(window: window) }
    @objc func refreshTree(_ sender: Any?) { sidebar.refreshAll() }

    @objc func closeTab(_ sender: Any?) {
        if let id = TabManager.shared.activeID { Task { await TabManager.shared.close(id) } } else { window?.performClose(sender) }
    }
    @objc func nextTab(_ sender: Any?) { TabManager.shared.next(1) }
    @objc func previousTab(_ sender: Any?) { TabManager.shared.next(-1) }

    /// 文件 → 打开…：SQL 脚本与 SQLite 数据库都可以选，按类型分流。
    @objc func openDocument(_ sender: Any?) {
        guard let w = window else { return }
        let p = NSOpenPanel()
        p.allowsMultipleSelection = true
        p.allow(extensions: ["sql", "txt"] + LocalSQLite.extensions)
        p.beginSheetModal(for: w) { r in
            guard r == .OK else { return }
            let paths = p.urls.map { $0.path }
            MainActor.assumeIsolated { LemiApp.delegate?.openDocuments(paths) }
        }
    }

    @objc func openSQLiteFile(_ sender: Any?) { LocalSQLite.choose(window: window) }
    @objc func newSQLiteFile(_ sender: Any?) { LocalSQLite.createNew(window: window) }

    /// 在控制台打开 .sql 文件：用当前上下文的连接。
    func openFileInConsole(_ path: String) {
        var target: (String, String, Conn)?
        if let t = TabManager.shared.active, let c = t.conn { target = (t.server, t.workspace, c) }
        if target == nil, let c = sidebar.selectedNode as? ConnNode, let conn = c.conn { target = (c.sid, c.ws, conn) }
        if target == nil, let l = Store.shared.local {
            for (ws, list) in l.conns { if let c = list.first { target = (l.id, ws, c); break } }
        }
        guard let (s, ws, c) = target else { Toast.show(tr("mac.console.pickConnection"), in: window); return }
        let tab = Open.console(s, ws, c, title: (path as NSString).lastPathComponent)
        (tab.controller as? ConsoleTab)?.loadFile(path)
        ClientSettings.shared.addRecentFile(path)
    }

    @objc func zoomInApp(_ sender: Any?) { stepZoom(1) }
    @objc func zoomOutApp(_ sender: Any?) { stepZoom(-1) }
    @objc func zoomResetApp(_ sender: Any?) { ClientSettings.shared.update(["zoom": 1]); Theme.setZoom(1) }

    private func stepZoom(_ d: Int) {
        let steps = Theme.zoomSteps.map { Double($0) / 100 }
        let cur = steps.enumerated().min { abs($0.element - Double(Theme.zoom)) < abs($1.element - Double(Theme.zoom)) }?.offset ?? 4
        let z = steps[max(0, min(steps.count - 1, cur + d))]
        ClientSettings.shared.update(["zoom": JSON(z)])
        Theme.setZoom(CGFloat(z))
    }

    @objc func setAppearanceSystem(_ sender: Any?) { setAppearance("system") }
    @objc func setAppearanceLight(_ sender: Any?) { setAppearance("light") }
    @objc func setAppearanceDark(_ sender: Any?) { setAppearance("dark") }
    private func setAppearance(_ m: String) {
        ClientSettings.shared.update(["theme": JSON(m)])
        Theme.applyAppearance(m)
    }

    @objc func showPreferences(_ sender: Any?) { PreferencesWindowController.show(page: "general", server: Store.shared.context?.server ?? "local") }

    public func validateMenuItem(_ item: NSMenuItem) -> Bool {
        switch item.action {
        case #selector(toggleAIPanel(_:)): item.state = aiItem.isCollapsed ? .off : .on; return true
        case #selector(setAppearanceSystem(_:)): item.state = ClientSettings.shared.theme == "system" ? .on : .off
        case #selector(setAppearanceLight(_:)): item.state = ClientSettings.shared.theme == "light" ? .on : .off
        case #selector(setAppearanceDark(_:)): item.state = ClientSettings.shared.theme == "dark" ? .on : .off
        case #selector(nextTab(_:)), #selector(previousTab(_:)): return TabManager.shared.tabs.count > 1
        default: break
        }
        return true
    }

    // MARK: 关闭窗口与核心状态

    public func windowShouldClose(_ sender: NSWindow) -> Bool {
        onCloseRequest?()
        return false
    }

    public func windowDidResize(_ notification: Notification) { statusBar.needsLayout = true }

    private func coreStateChanged(_ s: Core.State) {
        switch s {
        case .exited(let msg):
            coreBanner.show(msg + (Core.shared.stderrTail.isEmpty ? "" : "\n" + Core.shared.stderrTail.components(separatedBy: "\n").suffix(3).joined(separator: "\n")))
        case .ready, .starting: coreBanner.isHidden = true
        default: break
        }
        statusBar.refresh()
    }

    private func restartCore() {
        coreBanner.isHidden = true
        Task { await LemiApp.delegate?.restartCore() }
    }
}

/// 核心意外退出时窗口顶部的提示条（「核心已退出」+「重新启动」）。
final class CoreBannerView: ColorView {
    var onRestart: (() -> Void)?
    private let label = NSTextField.wrapping("", font: Theme.font, color: .white, width: 800)
    init() {
        super.init(frame: .zero)
        color = Palette.color("danger")
        let btn = Button(title: tr("client.core.restart")) { [weak self] in self?.onRestart?() }
        btn.controlSize = .small
        pin(hstack([NSImageView(image: Icons.image("warning", size: 15, color: .white)), label, spacer(), btn], spacing: 8),
            insets: NSEdgeInsets(top: 6, left: 12, bottom: 6, right: 12))
    }
    required init?(coder: NSCoder) { fatalError() }
    func show(_ text: String) { label.stringValue = text; isHidden = false }
}

/// 状态栏：各服务器状态、对外服务状态、正在运行的任务（docs/desktop.md §9.2）。
final class StatusBarView: ColorView {
    private let servers = NSStackView()
    private let service = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let tasks = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let taskSpin = spinner()
    private let zoom = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)

    init() {
        super.init(frame: .zero)
        color = .windowBackgroundColor
        borderColor = .separatorColor
        borderEdges = .minY
        servers.orientation = .horizontal
        servers.spacing = 12
        let row = hstack([servers, spacer(), taskSpin, tasks, service, zoom], spacing: 12)
        pin(row, insets: NSEdgeInsets(top: 0, left: 10, bottom: 0, right: 10))
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: Theme.s(22)).isActive = true
        Store.shared.serversChanged.on(self) { [weak self] in self?.refresh() }
        Store.shared.serviceChanged.on(self) { [weak self] _ in self?.refresh() }
        Activity.shared.changed.on(self) { [weak self] in self?.refresh() }
        Theme.changed.on(self) { [weak self] in self?.refresh() }
        refresh()
    }
    required init?(coder: NSCoder) { fatalError() }

    func refresh() {
        servers.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if case .exited = Core.shared.state {
            servers.addArrangedSubview(hstack([Dot(color: Palette.color("danger")), NSTextField.label(tr("client.core.exited"), font: Theme.smallFont, color: Palette.color("danger"))], spacing: 4))
        }
        for s in Store.shared.servers {
            let d = Dot(color: Sidebar.stateColor(s.state))
            let l = NSTextField.label(s.name, font: Theme.smallFont, color: .secondaryLabelColor)
            let h = hstack([d, l], spacing: 4)
            h.toolTip = Sidebar.stateText(s)
            servers.addArrangedSubview(h)
        }
        let svc = Store.shared.service
        if svc["enabled"].boolValue {
            let urls = svc["urls"].stringArray
            service.stringValue = tr("client.service.status_on", ["addr": urls.first ?? svc["listen"].str])
            service.textColor = Palette.color("success")
        } else if !svc["error"].str.isEmpty {
            service.stringValue = tr("client.service.status_error")
            service.toolTip = svc["error"].str
            service.textColor = Palette.color("danger")
        } else {
            service.stringValue = ""
        }
        let acts = Activity.shared.items
        let ai = AgentHub.shared.runningCount
        var parts: [String] = []
        if !acts.isEmpty {
            let a = acts[0]
            let pct = a.total > 0 ? " \(Int(a.done / a.total * 100))%" : ""
            parts.append(acts.count == 1 ? a.title + pct : tr("client.tray.tasks", n: acts.count))
        }
        if ai > 0 { parts.append(tr("client.status.ai_running", n: ai)) }
        tasks.stringValue = parts.joined(separator: " · ")
        if parts.isEmpty { taskSpin.stopAnimation(nil) } else { taskSpin.startAnimation(nil) }
        zoom.stringValue = abs(Theme.zoom - 1) > 0.01 ? "\(Int((Theme.zoom * 100).rounded()))%" : ""
    }
}

/// 主窗口的根视图：接收文件拖放。拖进来的是 SQL 脚本或 SQLite 数据库时窗口描一圈强调色边框，松手后交给 onDrop。
/// 编辑器等自己接收拖放的子视图优先（在编辑器上松手是插入路径文字）。
final class FileDropView: NSView {
    var onDrop: (([String]) -> Void)?
    private let overlay = DropHighlight()

    override init(frame: NSRect) {
        super.init(frame: frame)
        registerForDraggedTypes([.fileURL])
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 边框画在最上层（加完其他子视图之后调用）。
    func addOverlay() {
        overlay.isHidden = true
        pin(overlay)
    }

    private func paths(_ info: NSDraggingInfo) -> [String] {
        let urls = info.draggingPasteboard.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL] ?? []
        return urls.map { $0.path }.filter { LocalSQLite.looksLikeSQLite($0) || ["sql", "txt"].contains(($0 as NSString).pathExtension.lowercased()) }
    }

    override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
        let p = paths(sender)
        overlay.text = !p.isEmpty && p.allSatisfy({ LocalSQLite.looksLikeSQLite($0) }) ? tr("client.drop_release") : ""
        overlay.isHidden = p.isEmpty
        overlay.needsDisplay = true
        return p.isEmpty ? [] : .copy
    }
    override func draggingUpdated(_ sender: NSDraggingInfo) -> NSDragOperation { overlay.isHidden ? [] : .copy }
    override func draggingExited(_ sender: NSDraggingInfo?) { overlay.isHidden = true }
    override func draggingEnded(_ sender: NSDraggingInfo) { overlay.isHidden = true }

    override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
        overlay.isHidden = true
        let p = paths(sender)
        guard !p.isEmpty else { return false }
        onDrop?(p)
        return true
    }
}

/// 拖放时的强调色边框（拖的是 SQLite 文件时中间再提示「松开鼠标打开」）：不接收鼠标。
private final class DropHighlight: NSView {
    var text = ""
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
    override func draw(_ dirtyRect: NSRect) {
        let accent = Palette.color("accent")
        let p = NSBezierPath(roundedRect: bounds.insetBy(dx: 2, dy: 2), xRadius: 6, yRadius: 6)
        p.lineWidth = 3
        accent.setStroke()
        p.stroke()
        guard !text.isEmpty else { return }
        let attrs: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: Theme.s(14), weight: .semibold), .foregroundColor: NSColor.white]
        let s = (text as NSString).size(withAttributes: attrs)
        let box = NSRect(x: bounds.midX - s.width / 2 - 16, y: bounds.midY - s.height / 2 - 9, width: s.width + 32, height: s.height + 18)
        accent.setFill()
        NSBezierPath(roundedRect: box, xRadius: 8, yRadius: 8).fill()
        (text as NSString).draw(at: NSPoint(x: box.minX + 16, y: box.minY + 9), withAttributes: attrs)
    }
}
