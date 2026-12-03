import AppKit

/// 偏好设置的一页（同网页版 settings 的注册项）：分组 client（本机客户端）/ account（我的账号）/ workspace（当前空间）/ admin（实例管理）。
/// 各模块自己登记（备份、通知、AI…），窗口按当前服务器的身份与空间角色决定显示哪些。
struct PrefsPageInfo {
    let id: String
    let group: String
    let icon: String
    let label: String
    let order: Int
    /// 空间页需要的最低空间角色（viewer / member / admin / owner）
    var minRole: String = "viewer"
    let make: () -> PrefsPage
}

enum PrefsRegistry {
    static var pages: [PrefsPageInfo] = []
    static let groups = ["client", "account", "workspace", "admin"]

    static func register(_ p: PrefsPageInfo) {
        pages.removeAll { $0.id == p.id }
        pages.append(p)
    }

    /// 内置页（客户端、账号、空间）
    static func registerDefaults() {
        guard pages.isEmpty else { return }
        register(PrefsPageInfo(id: "general", group: "client", icon: "settings", label: "client.settings.general", order: 10) { GeneralPrefsPage() })
        register(PrefsPageInfo(id: "editor", group: "client", icon: "code", label: "client.settings.editor", order: 20) { EditorPrefsPage() })
        register(PrefsPageInfo(id: "servers", group: "client", icon: "server", label: "client.settings.servers", order: 30) { ServersPrefsPage() })
        register(PrefsPageInfo(id: "service", group: "client", icon: "globe", label: "service.title", order: 40) { ServicePrefsPage() })
        register(PrefsPageInfo(id: "about", group: "client", icon: "info", label: "settings.about", order: 99) { AboutPrefsPage() })
        register(PrefsPageInfo(id: "account", group: "account", icon: "user", label: "settings.account", order: 10) { AccountPrefsPage() })
        register(PrefsPageInfo(id: "security", group: "account", icon: "shield", label: "settings.security", order: 20) { SecurityPrefsPage() })
        register(PrefsPageInfo(id: "workspace", group: "workspace", icon: "settings", label: "settings.workspace", order: 10) { WorkspacePrefsPage() })
        AdminPages.register()
        AISettingsPages.register()
        NotifyPages.register()
        BackupSettingsPages.register()
    }

    static func groupTitle(_ g: String) -> String {
        switch g {
        case "client": return tr("mac.prefs.groupClient")
        case "account": return tr("settings.groupAccount")
        case "workspace": return tr("settings.groupWorkspace")
        default: return tr("settings.groupAdmin")
        }
    }
}

/// 偏好设置窗口（docs/desktop.md §9.2、§9.6）：左边按组列出页，右边是页。账号、空间与实例管理的页属于某台服务器（侧栏顶部选服务器），
/// 空间的页属于某个空间（再选空间）；实例管理只对实例管理员显示，空间页按空间角色显示。
final class PreferencesWindowController: NSWindowController, NSOutlineViewDataSource, NSOutlineViewDelegate {
    static var shared: PreferencesWindowController?
    private(set) var page = "general"
    var server = "local"
    var ws = ""
    private let split = NSSplitViewController()
    private let outline = NSOutlineView()
    private let serverPopup = NSPopUpButton()
    private let wsPopup = NSPopUpButton()
    private var nodes: [Node] = []

    final class Node: NSObject {
        let group: String
        let info: PrefsPageInfo?
        var children: [Node] = []
        init(group: String, info: PrefsPageInfo?) { self.group = group; self.info = info }
    }

    static func show(page: String, server: String, ws: String? = nil) {
        let c = shared ?? PreferencesWindowController()
        shared = c
        c.server = server
        if let ws { c.ws = ws } else if Store.shared.context?.server == server, let w = Store.shared.context?.ws { c.ws = w }
        c.reload()
        c.select(page)
        if NSApp.activationPolicy() != .prohibited { c.showWindow(nil); c.window?.makeKeyAndOrderFront(nil) }
    }

    init(offscreen: Bool = false) {
        PrefsRegistry.registerDefaults()
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 920, height: 620), styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                         backing: .buffered, defer: offscreen)
        w.isReleasedWhenClosed = false
        w.minSize = NSSize(width: 760, height: 480)
        w.titlebarAppearsTransparent = true
        super.init(window: w)
        // 侧栏：服务器、空间、页的清单
        let side = NSViewController()
        for p in [serverPopup, wsPopup] {
            p.controlSize = .small
            p.font = Theme.smallFont
            p.target = self
        }
        serverPopup.action = #selector(serverChanged)
        wsPopup.action = #selector(wsChanged)
        let col = NSTableColumn(identifier: .init("page"))
        outline.addTableColumn(col)
        outline.outlineTableColumn = col
        outline.headerView = nil
        outline.style = .sourceList
        outline.floatsGroupRows = false
        outline.rowSizeStyle = .medium
        outline.dataSource = self
        outline.delegate = self
        let scroll = NSScrollView()
        scroll.documentView = outline
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        let pickers = vstack([serverPopup, wsPopup], spacing: 6)
        pickers.edgeInsets = NSEdgeInsets(top: 40, left: 12, bottom: 4, right: 12)
        for p in [serverPopup, wsPopup] {
            p.translatesAutoresizingMaskIntoConstraints = false
            p.widthAnchor.constraint(equalTo: pickers.widthAnchor, constant: -24).isActive = true
        }
        let sv = vstack([pickers, scroll], spacing: 4)
        for x in sv.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: sv.widthAnchor).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        side.view = sv
        let sideItem = NSSplitViewItem(sidebarWithViewController: side)
        sideItem.minimumThickness = 200
        sideItem.maximumThickness = 280
        sideItem.canCollapse = false
        split.addSplitViewItem(sideItem)
        let placeholder = NSViewController()
        placeholder.view = NSView()
        split.addSplitViewItem(NSSplitViewItem(viewController: placeholder))
        w.contentViewController = split
        w.setContentSize(NSSize(width: 920, height: 620))
        split.splitView.setPosition(220, ofDividerAt: 0)
        w.center()
        Store.shared.serversChanged.on(self) { [weak self] in self?.reload() }
    }
    required init?(coder: NSCoder) { fatalError() }

    private var serverInfo: ServerInfo? { Store.shared.server(server) }

    /// 按当前服务器、空间重建侧栏（服务器的身份、空间角色变了也走这里）
    func reload() {
        let servers = Store.shared.servers.filter { $0.isConnected }
        if !servers.contains(where: { $0.id == server }) { server = servers.first?.id ?? "local" }
        serverPopup.removeAllItems()
        for s in servers {
            serverPopup.addItem(withTitle: s.name)
            serverPopup.lastItem?.representedObject = s.id
            serverPopup.lastItem?.image = Icons.image(s.isLocal ? "monitor" : "server", size: 13)
        }
        if let i = serverPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == server }) { serverPopup.selectItem(at: i) }
        let wss = serverInfo?.workspaces ?? []
        if !wss.contains(where: { $0.id == ws }) { ws = wss.first?.id ?? "" }
        wsPopup.removeAllItems()
        for w in wss { wsPopup.addItem(withTitle: w.name); wsPopup.lastItem?.representedObject = w.id }
        if let i = wsPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == ws }) { wsPopup.selectItem(at: i) }
        wsPopup.isHidden = wss.isEmpty
        nodes = PrefsRegistry.groups.compactMap { g in
            let pages = PrefsRegistry.pages.filter { $0.group == g && visible($0) }.sorted { $0.order < $1.order }
            guard !pages.isEmpty else { return nil }
            let n = Node(group: g, info: nil)
            n.children = pages.map { Node(group: g, info: $0) }
            return n
        }
        outline.reloadData()
        for n in nodes { outline.expandItem(n) }
        syncSelection()
    }

    private func visible(_ p: PrefsPageInfo) -> Bool {
        guard let s = serverInfo else { return p.group == "client" }
        switch p.group {
        case "client": return true
        case "account": return true
        case "workspace":
            guard let w = s.workspace(ws) else { return false }
            return w.atLeast(p.minRole, isInstanceAdmin: s.isAdmin)
        default: return s.isAdmin
        }
    }

    /// 当前作用域下能看到的页（自测逐页出图用）
    func pageIDs() -> [String] { nodes.flatMap { $0.children.compactMap { $0.info?.id } } }

    func select(_ id: String) {
        let all = pageIDs()
        page = all.contains(id) ? id : (all.first ?? "general")
        guard let info = PrefsRegistry.pages.first(where: { $0.id == page }) else { return }
        let vc = info.make()
        vc.server = server
        vc.ws = ws
        let item = NSSplitViewItem(viewController: vc)
        split.removeSplitViewItem(split.splitViewItems[1])
        split.addSplitViewItem(item)
        window?.title = tr(info.label)
        syncSelection()
    }

    private func syncSelection() {
        for r in 0..<outline.numberOfRows {
            if let n = outline.item(atRow: r) as? Node, n.info?.id == page {
                outline.selectRowIndexes([r], byExtendingSelection: false)
                return
            }
        }
    }

    @objc private func serverChanged() {
        server = (serverPopup.selectedItem?.representedObject as? String) ?? "local"
        ws = Store.shared.context?.server == server ? (Store.shared.context?.ws ?? "") : ""
        reload()
        select(page)
    }

    @objc private func wsChanged() {
        ws = (wsPopup.selectedItem?.representedObject as? String) ?? ""
        reload()
        select(page)
    }

    // MARK: 侧栏

    func outlineView(_ outlineView: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { (item as? Node)?.children.count ?? nodes.count }
    func outlineView(_ outlineView: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { (item as? Node)?.children[index] ?? nodes[index] }
    func outlineView(_ outlineView: NSOutlineView, isItemExpandable item: Any) -> Bool { (item as? Node)?.info == nil }
    func outlineView(_ outlineView: NSOutlineView, isGroupItem item: Any) -> Bool { (item as? Node)?.info == nil }
    func outlineView(_ outlineView: NSOutlineView, shouldSelectItem item: Any) -> Bool { (item as? Node)?.info != nil }
    func outlineView(_ outlineView: NSOutlineView, shouldShowOutlineCellForItem item: Any) -> Bool { false }

    func outlineView(_ outlineView: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? Node else { return nil }
        let cell = NSTableCellView()
        let t = NSTextField.label(n.info.map { tr($0.label) } ?? PrefsRegistry.groupTitle(n.group), font: n.info == nil ? Theme.font(11, .semibold) : Theme.font)
        t.textColor = n.info == nil ? .secondaryLabelColor : .labelColor
        t.lineBreakMode = .byTruncatingTail
        cell.textField = t
        var views: [NSView] = []
        if let info = n.info {
            let iv = NSImageView(image: Icons.image(info.icon, size: 15))
            iv.contentTintColor = Palette.color("accent")
            cell.imageView = iv
            views.append(iv)
        }
        views.append(t)
        let h = hstack(views, spacing: 7)
        cell.addSubview(h)
        h.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([h.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), h.trailingAnchor.constraint(lessThanOrEqualTo: cell.trailingAnchor),
                                     h.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func outlineViewSelectionDidChange(_ notification: Notification) {
        guard let n = outline.item(atRow: outline.selectedRow) as? Node, let id = n.info?.id, id != page else { return }
        select(id)
    }
}

// MARK: - 页的公共部分

class PrefsPage: NSViewController {
    let stack = NSStackView()
    /// 页所属的服务器与空间（客户端的页不用）
    var server = "local"
    var ws = ""

    override func loadView() {
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 14
        stack.edgeInsets = NSEdgeInsets(top: 44, left: 28, bottom: 24, right: 28)
        let scroll = NSScrollView()
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        let doc = FlippedView()
        doc.addSubview(stack)
        stack.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([stack.topAnchor.constraint(equalTo: doc.topAnchor), stack.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     stack.trailingAnchor.constraint(equalTo: doc.trailingAnchor), stack.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        doc.translatesAutoresizingMaskIntoConstraints = false
        scroll.documentView = doc
        doc.widthAnchor.constraint(equalTo: scroll.contentView.widthAnchor).isActive = true
        let root = NSView(frame: NSRect(x: 0, y: 0, width: 700, height: 620))
        root.pin(scroll)
        view = root
        build()
    }

    func build() {}

    /// 清空重画（数据变了）
    func rebuild() {
        stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        build()
    }

    var serverInfo: ServerInfo? { Store.shared.server(server) }
    var workspace: Workspace? { serverInfo?.workspace(ws) }
    /// 当前空间里至少是某个角色（实例管理员视同空间管理员）
    func atLeast(_ role: String) -> Bool { workspace?.atLeast(role, isInstanceAdmin: serverInfo?.isAdmin ?? false) ?? false }


    func section(_ title: String) {
        stack.addArrangedSubview(NSTextField.label(title, font: Theme.font(13, .semibold)))
    }

    func add(_ v: NSView) { stack.addArrangedSubview(v) }

    func grid(_ rows: [(String, NSView)]) -> NSGridView {
        let g = NSGridView(views: rows.map { r -> [NSView] in
            let l = NSTextField.label(r.0.isEmpty ? "" : r.0 + "：", font: Theme.font)
            l.alignment = .right
            return [l, r.1]
        })
        g.rowSpacing = 9
        g.columnSpacing = 10
        g.column(at: 0).width = 170
        g.column(at: 0).xPlacement = .trailing
        g.yPlacement = .center
        return g
    }

    func popup(_ items: [(String, String)], selected: String, _ fn: @escaping (String) -> Void) -> NSPopUpButton {
        let p = NSPopUpButton()
        for (v, l) in items { p.addItem(withTitle: l); p.lastItem?.representedObject = v }
        if let i = items.firstIndex(where: { $0.0 == selected }) { p.selectItem(at: i) }
        let t = ClosureTarget { fn((p.selectedItem?.representedObject as? String) ?? "") }
        objc_setAssociatedObject(p, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
        p.target = t
        p.action = #selector(ClosureTarget.fire(_:))
        return p
    }

    func check(_ title: String, _ on: Bool, _ fn: @escaping (Bool) -> Void) -> NSButton {
        let b = NSButton(checkboxWithTitle: title, target: nil, action: nil)
        b.state = on ? .on : .off
        let t = ClosureTarget { fn(b.state == .on) }
        objc_setAssociatedObject(b, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
        b.target = t
        b.action = #selector(ClosureTarget.fire(_:))
        return b
    }

    func field(_ value: String, width: CGFloat = 260, secure: Bool = false, placeholder: String = "", _ fn: @escaping (String) -> Void) -> NSTextField {
        let f = NSTextField.input(value, placeholder: placeholder, secure: secure, width: width)
        let w = FieldWatcher(field: f, fn: fn)
        objc_setAssociatedObject(f, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
        return f
    }

    /// 服务器切换（个人资料、安全、工作空间页）。
    func serverPicker(_ current: String, _ fn: @escaping (String) -> Void) -> NSView {
        let items = Store.shared.servers.filter { $0.isConnected }.map { ($0.id, $0.name) }
        return hstack([NSTextField.label(tr("mac.prefs.server") + "：", font: Theme.font), popup(items, selected: current, fn)], spacing: 6)
    }

    /// 敏感操作的二次验证：接口返回 reauth_required 时输入口令（或验证码）验证后重试一次。
    func withReauth<T>(_ server: String, _ fn: () async throws -> T) async throws -> T {
        do { return try await fn() } catch let e as CoreError where e.code == "reauth_required" {
            guard let pw = await Dialogs.prompt(tr("auth.reauthTitle"), message: tr("auth.reauthHint"), in: view.window) else { throw e }
            let isCode = pw.count <= 8 && pw.allSatisfy { $0.isNumber }
            _ = try await API.post(server, "/me/reauth", isCode ? ["code": JSON(pw)] : ["password": JSON(pw)])
            return try await fn()
        }
    }
}

// MARK: - 通用

final class GeneralPrefsPage: PrefsPage {
    override func build() {
        let st = ClientSettings.shared
        let lang = popup([("", tr("client.settings.lang.system")), ("zh-CN", "中文"), ("en", "English")], selected: st.lang) { v in
            st.update(["lang": JSON(v)])
            Toast.show(tr("mac.prefs.restartForLang"))
        }
        let theme = popup([("system", tr("shell.themeSystem")), ("light", tr("shell.themeLight")), ("dark", tr("shell.themeDark"))], selected: st.theme) { v in
            st.update(["theme": JSON(v)])
            Theme.applyAppearance(v)
        }
        let zooms = Theme.zoomSteps.map { (String(Double($0) / 100), "\($0)%") }
        let cur = Theme.zoomSteps.min { abs(Double($0) / 100 - st.zoom) < abs(Double($1) / 100 - st.zoom) } ?? 100
        let zoom = popup(zooms, selected: String(Double(cur) / 100)) { v in
            let z = Double(v) ?? 1
            st.update(["zoom": JSON(z)])
            Theme.setZoom(CGFloat(z))
        }
        let close = popup([("", tr("mac.prefs.closeDefault")), ("quit", tr("settings.close.quit")), ("dock", tr("settings.close.dock")), ("menubar", tr("settings.close.menubar"))],
                          selected: st.closeAction) { v in st.update(["close_action": JSON(v)]) }
        section(tr("client.settings.general"))
        add(grid([
            (tr("settings.language"), lang),
            (tr("settings.appearance"), theme),
            (tr("settings.zoom"), hstack([zoom, InfoButton(tr("settings.zoomHint"))], spacing: 4)),
            (tr("settings.close.title"), hstack([close, InfoButton([tr("settings.close.quit") + "：" + tr("settings.close.quit_desc"), tr("settings.close.dock") + "：" + tr("settings.close.dock_desc"), tr("settings.close.menubar") + "：" + tr("settings.close.menubar_desc")].joined(separator: "\n"))], spacing: 4)),
            ("", check(tr("client.settings.confirm_quit"), st.confirmQuit) { st.update(["confirm_quit": JSON($0)]) }),
            ("", check(tr("client.settings.restore_tabs"), st.restoreTabs) { st.update(["restore_tabs": JSON($0)]) }),
        ]))
    }
}

// MARK: - 关于

/// 关于：版本、在线升级（docs/desktop.md §11.4）、诊断（数据目录、核心日志）。
final class AboutPrefsPage: PrefsPage {
    private let updateBox = NSStackView()
    private var notes: ReleaseNotesView?
    private var notesText = ""

    override func build() {
        let st = ClientSettings.shared
        let hello = Core.shared.hello
        // 程序图标只在 Lemi.app 里有（开发运行时系统给的是通用图标，不显示）
        let icon = NSImageView(image: NSApp.applicationIconImage ?? NSImage())
        icon.imageScaling = .scaleProportionallyUpOrDown
        icon.widthAnchor.constraint(equalToConstant: 64).isActive = true
        icon.heightAnchor.constraint(equalToConstant: 64).isActive = true
        icon.isHidden = Bundle.main.bundleURL.pathExtension != "app"
        let name = NSTextField.label("Lemi", font: .systemFont(ofSize: Theme.s(22), weight: .semibold))
        let ver = NSTextField.label(tr("client.update.current", ["version": AppInfo.version]) + " (\(AppInfo.build))", font: Theme.font, color: .secondaryLabelColor)
        ver.isSelectable = true
        let core = NSTextField.label("core \(hello["version"].str) · \(tr("client.about.protocol")) \(hello["protocol"].str)", font: Theme.smallFont, color: .tertiaryLabelColor)
        core.isSelectable = true
        add(hstack([icon, vstack([name, ver, core], spacing: 3)], spacing: 16))

        updateBox.orientation = .vertical
        updateBox.alignment = .leading
        updateBox.spacing = 8
        add(updateBox)
        add(check(tr("client.settings.check_update"), st.checkUpdate) { st.update(["check_update": JSON($0)]) })

        section(tr("client.about.diagnostics"))
        let dir = NSTextField.label(Core.shared.dataDir ?? "", font: Theme.mono(11), color: .secondaryLabelColor)
        dir.lineBreakMode = .byTruncatingMiddle
        dir.isSelectable = true
        dir.toolTip = Core.shared.dataDir
        dir.widthAnchor.constraint(lessThanOrEqualToConstant: 380).isActive = true
        let open = Button(title: tr("client.about.open_data_dir")) {
            if let d = Core.shared.dataDir { NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: d)]) }
        }
        open.controlSize = .small
        let logs = Button(title: tr("client.about.logs")) { LemiApp.delegate?.showDiagnostics(nil) }
        logs.controlSize = .small
        let copy = Button(title: tr("client.about.copy_logs")) { [weak self] in self?.copyLogs() }
        copy.controlSize = .small
        add(grid([
            (tr("client.about.data_dir"), hstack([dir, open], spacing: 8)),
            (tr("client.about.logs"), hstack([logs, copy], spacing: 8)),
        ]))

        Updater.shared.changed.on(self) { [weak self] in self?.renderUpdate() }
        renderUpdate()
        Updater.shared.autoCheck()
    }

    private func copyLogs() {
        Task {
            let r = try? await Core.shared.call("core.logs", ["tail": 400])
            let lines = r?["lines"].arrayValue.map { l in l.isString ? l.str : "\(Format.time(l["at"].double))  \(l["level"].str.uppercased())  \(l["text"].str)" } ?? []
            let head = "Lemi \(AppInfo.version) (\(AppInfo.build))\ncore: \(Core.shared.hello["version"].str)\n\n"
            Clipboard.copy(head + (lines.isEmpty ? Core.shared.stderrTail : lines.joined(separator: "\n")))
            Toast.success(tr("common.copied"), in: view.window)
        }
    }

    /// 更新区：状态行 +「检查更新」，有新版本时版本、时间、更新内容、下载 / 安装
    private func renderUpdate() {
        let u = Updater.shared
        let info = u.info
        updateBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let status: NSView?
        if u.checking {
            status = hstack([spinner(), NSTextField.label(tr("client.update.checking"), font: Theme.font, color: .secondaryLabelColor)], spacing: 6)
        } else if !u.checkError.isEmpty {
            status = NSTextField.wrapping(tr("client.update.failed", ["error": u.checkError]), font: Theme.font, color: Palette.color("danger"), width: 440)
        } else if u.newer {
            var v: [NSView] = [NSTextField.label(tr("client.update.available", ["version": info["latest"].str]), font: Theme.boldFont)]
            if let p = info["published_at"].double, p > 0 {
                v.append(NSTextField.label(String(Format.time(p).prefix(10)), font: Theme.smallFont, color: .secondaryLabelColor))
            }
            status = hstack(v, spacing: 8)
        } else if !info["latest"].str.isEmpty {
            status = hstack([NSImageView(image: Icons.image("success", size: 14, color: Palette.color("success"))),
                             NSTextField.label(tr("client.update.latest"), font: Theme.font)], spacing: 6)
        } else {
            status = nil
        }
        let checkBtn = Button(title: Updater.checkTitle) { Task { await Updater.shared.check(refresh: true) } }
        checkBtn.isEnabled = !u.checking && !u.downloading && !u.applying
        updateBox.addArrangedSubview(status.map { hstack([$0, checkBtn], spacing: 14) } ?? checkBtn)
        var meta: [String] = []
        if let at = info["checked_at"].double, at > 0 { meta.append(tr("client.update.last_checked", ["time": Format.relative(at)])) }
        if u.checkError.isEmpty, !info["error"].str.isEmpty { meta.append(tr("client.update.failed", ["error": info["error"].str])) }
        if !meta.isEmpty { updateBox.addArrangedSubview(NSTextField.wrapping(meta.joined(separator: " · "), font: Theme.smallFont, color: .tertiaryLabelColor, width: 560)) }
        guard u.newer else { notes = nil; notesText = ""; return }

        // 新版本：更新内容
        let text = info["notes"].str.trimmingCharacters(in: .whitespacesAndNewlines)
        if !text.isEmpty {
            updateBox.addArrangedSubview(NSTextField.label(tr("client.update.notes"), font: Theme.font(12, .semibold), color: .secondaryLabelColor))
            if notes == nil || notesText != text {
                let n = ReleaseNotesView(width: 600)
                n.set(text)
                notes = n
                notesText = text
            }
            if let n = notes { updateBox.addArrangedSubview(n) }
        }
        // 操作
        var acts: [NSView] = []
        if let url = URL(string: info["url"].str), !info["url"].str.isEmpty {
            acts.append(Button(title: tr("client.update.view_release")) { NSWorkspace.shared.open(url) })
        }
        if !info["can_install"].boolValue {
            updateBox.addArrangedSubview(NSTextField.wrapping(tr("client.update.cannot_install", ["reason": info["reason"].str]), font: Theme.font, color: Palette.color("warning"), width: 560))
        } else if u.downloading {
            let bar = NSProgressIndicator()
            bar.style = .bar
            bar.controlSize = .small
            bar.minValue = 0
            bar.maxValue = 100
            if let pct = u.percent {
                bar.isIndeterminate = false
                bar.doubleValue = Double(pct)
            } else {
                bar.isIndeterminate = true
                bar.startAnimation(nil)
            }
            bar.widthAnchor.constraint(equalToConstant: 300).isActive = true
            let label = NSTextField.label(tr("client.update.downloading", ["percent": u.percent.map(String.init) ?? "…"]),
                                          font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .secondaryLabelColor)
            let cancel = Button(title: tr("client.update.cancel")) { Updater.shared.cancelDownload() }
            cancel.controlSize = .small
            updateBox.addArrangedSubview(hstack([bar, label, cancel], spacing: 10))
        } else if u.manual.isObject {
            // deb / rpm：给出包管理器命令
            let cmd = u.manual["command"].str
            let field = NSTextField.label(cmd, font: Theme.mono(12))
            field.isSelectable = true
            field.lineBreakMode = .byCharWrapping
            field.maximumNumberOfLines = 3
            field.preferredMaxLayoutWidth = 560
            let copy = Button(title: tr("client.update.copy_command")) { Clipboard.copy(cmd) }
            updateBox.addArrangedSubview(NSTextField.label(tr("client.update.manual_title"), font: Theme.boldFont))
            updateBox.addArrangedSubview(NSTextField.wrapping(u.manual["message"].str.isEmpty ? tr("client.update.manual_hint") : u.manual["message"].str,
                                                              font: Theme.smallFont, color: .secondaryLabelColor, width: 560))
            updateBox.addArrangedSubview(hstack([field, copy], spacing: 10))
        } else if !u.downloaded.isEmpty {
            let manual = info["action"].str == "manual"
            let install = Button(title: manual ? tr("client.update.manual_title") : tr("client.update.install_restart"), primary: true) { [weak self] in
                Updater.shared.install(in: self?.view.window)
            }
            install.isEnabled = !u.applying
            acts.append(install)
            if !manual {
                updateBox.addArrangedSubview(NSTextField.wrapping(tr("client.update.quit_notice"), font: Theme.smallFont, color: .secondaryLabelColor, width: 560))
            }
        } else {
            acts.append(Button(title: tr("client.update.download"), primary: true) { Updater.shared.download() })
        }
        if u.badSignature {
            let box = ColorView(color: Palette.color("danger").withAlphaComponent(0.1))
            box.cornerRadius = 6
            box.borderColor = Palette.color("danger").withAlphaComponent(0.5)
            box.pin(hstack([NSImageView(image: Icons.image("error", size: 15, color: Palette.color("danger"))),
                            NSTextField.label(tr("client.update.verify_failed"), font: Theme.boldFont, color: Palette.color("danger"))], spacing: 8),
                    insets: NSEdgeInsets(top: 8, left: 10, bottom: 8, right: 12))
            updateBox.addArrangedSubview(box)
        }
        if !u.downloadError.isEmpty {
            updateBox.addArrangedSubview(NSTextField.wrapping(tr("client.update.download_failed", ["error": u.downloadError]), font: Theme.font, color: Palette.color("danger"), width: 560))
        }
        if !acts.isEmpty { updateBox.addArrangedSubview(hstack(acts, spacing: 8)) }
    }
}

// MARK: - 编辑器与表格

final class EditorPrefsPage: PrefsPage {
    override func build() {
        let st = ClientSettings.shared
        let monoFonts = ["", "SF Mono", "Menlo", "Monaco", "JetBrains Mono", "Fira Code", "Source Code Pro"].filter { $0.isEmpty || NSFont(name: $0, size: 12) != nil }
        let font = popup(monoFonts.map { ($0, $0.isEmpty ? tr("mac.prefs.systemMono") : $0) }, selected: st.editorFontName) { st.update(section: "editor", key: "font", JSON($0)) }
        let sizes = (9...24).map { (String($0), "\($0)") }
        section(tr("client.settings.editor"))
        add(grid([
            (tr("client.settings.editor.font"), font),
            (tr("client.settings.editor.font_size"), popup(sizes, selected: String(st.editorFontSize)) { st.update(section: "editor", key: "font_size", JSON(Int($0) ?? 12)) }),
            (tr("client.settings.editor.tab_size"), popup([("2", "2"), ("4", "4"), ("8", "8")], selected: String(st.tabSize)) { st.update(section: "editor", key: "tab_size", JSON(Int($0) ?? 4)) }),
            ("", check(tr("client.settings.editor.word_wrap"), st.wordWrap) { st.update(section: "editor", key: "word_wrap", JSON($0)) }),
            ("", check(tr("client.settings.editor.line_numbers"), st.lineNumbers) { st.update(section: "editor", key: "line_numbers", JSON($0)) }),
        ]))
        section(tr("client.settings.grid"))
        add(grid([
            (tr("client.settings.grid.font_size"), popup(sizes, selected: String(st.gridFontSize)) { st.update(section: "grid", key: "font_size", JSON(Int($0) ?? 12)) }),
            (tr("client.settings.grid.row_height"), popup([18, 20, 22, 24, 26, 28, 32].map { (String($0), "\($0)") }, selected: String(st.gridRowHeight)) { st.update(section: "grid", key: "row_height", JSON(Int($0) ?? 22)) }),
            (tr("client.settings.grid.page_size"), popup([100, 500, 1000, 5000].map { (String($0), "\($0)") }, selected: String(st.pageSize)) { st.update(section: "grid", key: "page_size", JSON(Int($0) ?? 500)) }),
            (tr("client.settings.grid.null_text"), field(st.nullText, width: 120) { st.update(section: "grid", key: "null_text", JSON($0)) }),
            (tr("client.settings.grid.date_format"), field(st.dateFormat, width: 200, placeholder: "yyyy-MM-dd HH:mm:ss") { st.update(section: "grid", key: "date_format", JSON($0)) }),
        ]))
    }
}

// MARK: - 服务器

final class ServersPrefsPage: PrefsPage, NSTableViewDataSource, NSTableViewDelegate {
    private let table = NSTableView()

    override func build() {
        section(tr("client.settings.servers"))
        for (id, title, w) in [("name", tr("common.name"), 160.0), ("url", tr("server.url"), 240.0), ("state", tr("common.status"), 120.0), ("user", tr("common.user"), 110.0)] {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = CGFloat(w)
            table.addTableColumn(c)
        }
        table.dataSource = self
        table.delegate = self
        table.rowHeight = Theme.s(24)
        table.usesAlternatingRowBackgroundColors = true
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.borderType = .bezelBorder
        scroll.translatesAutoresizingMaskIntoConstraints = false
        scroll.widthAnchor.constraint(equalToConstant: 680).isActive = true
        scroll.heightAnchor.constraint(equalToConstant: 260).isActive = true
        add(scroll)
        let selected: () -> ServerInfo? = { [weak self] in
            guard let r = self?.table.selectedRow, r >= 0, r < Store.shared.servers.count else { return nil }
            return Store.shared.servers[r]
        }
        let addBtn = Button(title: tr("server.add") + "…") { [weak self] in ServerSheets.addServer(window: self?.view.window) }
        let login = Button(title: tr("auth.login")) { [weak self] in if let s = selected(), !s.isLocal { ServerSheets.login(server: s.id, window: self?.view.window) } }
        let logout = Button(title: tr("auth.logout")) { if let s = selected(), !s.isLocal { Task { await Store.shared.logout(s.id) } } }
        let reconnect = Button(title: tr("server.reconnect")) { if let s = selected() { Task { _ = try? await Core.shared.call("servers.reconnect", ["id": JSON(s.id)]) } } }
        let edit = Button(title: tr("common.edit")) { [weak self] in if let s = selected(), !s.isLocal { ServerSheets.edit(server: s.id, window: self?.view.window) } }
        let remove = Button(title: tr("common.delete")) { [weak self] in if let s = selected(), !s.isLocal { ServerSheets.remove(server: s.id, window: self?.view.window) } }
        add(hstack([addBtn, login, logout, reconnect, edit, remove], spacing: 6))
        Store.shared.serversChanged.on(self) { [weak self] in self?.table.reloadData() }
    }

    func numberOfRows(in tableView: NSTableView) -> Int { Store.shared.servers.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let s = Store.shared.servers[row]
        let v: NSView
        switch col?.identifier.rawValue {
        case "name": v = hstack([NSImageView(image: Icons.image(s.isLocal ? "monitor" : "server", size: 14)), NSTextField.label(s.name, font: Theme.font)], spacing: 6)
        case "url": v = NSTextField.label(s.isLocal ? tr("mac.server.localDesc") : s.url, font: Theme.smallFont, color: .secondaryLabelColor)
        case "state": v = hstack([Dot(color: Sidebar.stateColor(s.state)), NSTextField.label(tr("server.state." + (s.state.isEmpty ? "error" : s.state)), font: Theme.smallFont)], spacing: 5)
        default: v = NSTextField.label(s.user["display_name"].string ?? s.user["username"].str, font: Theme.smallFont, color: .secondaryLabelColor)
        }
        v.toolTip = s.error.isEmpty ? nil : s.error
        let cell = NSTableCellView()
        cell.pin(v, insets: NSEdgeInsets(top: 2, left: 4, bottom: 2, right: 4))
        return cell
    }
}

// MARK: - 个人资料

final class AccountPrefsPage: PrefsPage {
    override func build() {
        guard let s = Store.shared.server(server) else { return }
        let u = s.user
        var name = u["display_name"].str, email = u["email"].str, locale = u["locale"].str
        section(tr("settings.profile"))
        let msg = MessageBar()
        add(grid([
            (tr("auth.username"), NSTextField.label(u["username"].str, font: Theme.font)),
            (tr("auth.displayName"), field(name) { name = $0 }),
            (tr("auth.email"), field(email) { email = $0 }),
            (tr("settings.language"), popup([("", tr("client.settings.lang.system")), ("zh-CN", "中文"), ("en", "English")], selected: locale) { locale = $0 }),
        ]))
        if s.isLocal { add(NSTextField.secondary(tr("mac.prefs.localOwner"))) }
        add(hstack([Button(title: tr("common.save")) { [weak self] in
            guard let self else { return }
            Task {
                do {
                    _ = try await API.patch(self.server, "/me", ["display_name": JSON(name), "email": JSON(email), "locale": JSON(locale)])
                    await Store.shared.refreshBootstrap(self.server)
                    msg.show(tr("common.saved"), kind: "success")
                } catch { msg.show(errorText(error)) }
            }
        }, msg], spacing: 10))
    }
}

// MARK: - 登录与安全

final class SecurityPrefsPage: PrefsPage, NSTableViewDataSource, NSTableViewDelegate {
    private var sessions: [JSON] = []
    private let table = NSTableView()

    override func build() {
        guard let s = Store.shared.server(server) else { return }
        if s.isLocal {
            add(NSTextField.wrapping(tr("mac.prefs.localOwner"), font: Theme.font, color: .secondaryLabelColor, width: 640))
            return
        }
        // 改口令
        section(tr("settings.changePassword"))
        add(NSTextField.secondary(tr("auth.passwordHint")))
        var cur = "", pw = "", pw2 = ""
        let msg = MessageBar()
        add(grid([(tr("auth.passwordCurrent"), field("", secure: true) { cur = $0 }), (tr("auth.passwordNew"), field("", secure: true) { pw = $0 }), (tr("auth.passwordConfirm"), field("", secure: true) { pw2 = $0 })]))
        add(hstack([Button(title: tr("common.save")) { [weak self] in
            guard let self else { return }
            guard pw == pw2 else { msg.show(tr("auth.passwordMismatch")); return }
            Task {
                do {
                    _ = try await API.post(self.server, "/me/password", ["current": JSON(cur), "new": JSON(pw)])
                    msg.show(tr("settings.passwordChanged"), kind: "success")
                    self.loadSessions()
                } catch { msg.show(errorText(error)) }
            }
        }, msg], spacing: 10))
        // 两步验证
        section(tr("auth.mfaTitle"))
        let u = s.user
        add(NSTextField.wrapping(u["totp_enabled"].boolValue ? tr("settings.totpOn", ["n": String(u["recovery_left"].intValue)]) : tr("settings.totpOff"), font: Theme.font, color: .secondaryLabelColor, width: 640))
        let regen = Button(title: tr("settings.regenRecovery")) { [weak self] in
            guard let self else { return }
            Task {
                do {
                    let r = try await self.withReauth(self.server) { try await API.post(self.server, "/me/totp/recovery") }
                    let codes = r["recovery_codes"].stringArray.joined(separator: "\n")
                    Clipboard.copy(codes)
                    await Dialogs.info(tr("auth.recoveryTitle"), message: tr("auth.recoveryHint") + "\n\n" + codes, in: self.view.window)
                    await Store.shared.refreshBootstrap(self.server)
                } catch { Toast.error(error, in: self.view.window) }
            }
        }
        let rebind = Button(title: tr("settings.rebind")) { [weak self] in
            guard let self else { return }
            Task {
                guard await Dialogs.confirm(tr("settings.rebindTitle"), message: tr("settings.rebindHint"), in: self.view.window) else { return }
                do {
                    _ = try await self.withReauth(self.server) { try await API.post(self.server, "/auth/totp/begin") }
                    let sheet = LoginSheet(server: self.server)
                    sheet.present(on: self.view.window, size: NSSize(width: 520, height: 470))
                    sheet.startTotpSetup()
                } catch { Toast.error(error, in: self.view.window) }
            }
        }
        add(hstack([regen, rebind], spacing: 8))
        // 登录设备
        section(tr("settings.sessions"))
        add(NSTextField.secondary(tr("settings.sessionsHint")))
        for (id, title, w) in [("device", tr("mac.prefs.device"), 240.0), ("ip", "IP", 120.0), ("last", tr("settings.lastLogin"), 150.0), ("act", "", 90.0)] {
            let c = NSTableColumn(identifier: .init(id)); c.title = title; c.width = CGFloat(w); table.addTableColumn(c)
        }
        table.dataSource = self
        table.delegate = self
        table.rowHeight = Theme.s(26)
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.borderType = .bezelBorder
        scroll.translatesAutoresizingMaskIntoConstraints = false
        scroll.widthAnchor.constraint(equalToConstant: 640).isActive = true
        scroll.heightAnchor.constraint(equalToConstant: 180).isActive = true
        add(scroll)
        add(Button(title: tr("settings.signOutOthers")) { [weak self] in
            guard let self else { return }
            Task { _ = try? await API.post(self.server, "/me/sessions/revoke-others"); self.loadSessions() }
        })
        loadSessions()
    }

    private func loadSessions() {
        Task {
            sessions = (try? await API.get(server, "/me/sessions"))?["sessions"].arrayValue ?? []
            table.reloadData()
        }
    }

    func numberOfRows(in tableView: NSTableView) -> Int { sessions.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let s = sessions[row]
        let v: NSView
        switch col?.identifier.rawValue {
        case "device":
            let name = s["client"]["name"].string.map { tr("mac.prefs.clientSession", ["name": $0]) } ?? device(s["ua"].str)
            var views: [NSView] = [NSTextField.label(name, font: Theme.smallFont)]
            if s["current"].boolValue { views.append(Badge(tr("settings.thisDevice"), color: Palette.color("success"))) }
            v = hstack(views, spacing: 6)
        case "ip": v = NSTextField.label(s["ip"].str, font: Theme.smallFont, color: .secondaryLabelColor)
        case "last": v = NSTextField.label(Format.time(s["last_seen_at"].double ?? s["created_at"].double), font: Theme.smallFont, color: .secondaryLabelColor)
        default:
            if s["current"].boolValue { v = NSView() } else {
                let b = Button(title: tr("settings.signOut")) { [weak self] in
                    guard let self else { return }
                    Task { _ = try? await API.del(self.server, "/me/sessions/" + s["key"].str); self.loadSessions() }
                }
                b.controlSize = .small
                v = b
            }
        }
        let cell = NSTableCellView()
        cell.pin(v, insets: NSEdgeInsets(top: 2, left: 4, bottom: 2, right: 4))
        return cell
    }

    private func device(_ ua: String) -> String {
        let os = ua.contains("Windows") ? "Windows" : (ua.contains("iPhone") || ua.contains("iPad") ? "iOS" : (ua.contains("Mac OS") ? "macOS" : (ua.contains("Android") ? "Android" : (ua.contains("Linux") ? "Linux" : ""))))
        let br = ua.contains("Edg/") ? "Edge" : (ua.contains("Chrome/") ? "Chrome" : (ua.contains("Firefox/") ? "Firefox" : (ua.contains("Safari/") ? "Safari" : "")))
        let s = [br, os].filter { !$0.isEmpty }.joined(separator: " · ")
        return s.isEmpty ? String(ua.prefix(40)) : s
    }
}

// MARK: - 工作空间与成员

final class WorkspacePrefsPage: PrefsPage, NSTableViewDataSource, NSTableViewDelegate {
    private var members: [JSON] = []
    private let table = NSTableView()

    override func build() {
        guard let s = Store.shared.server(server), let w = s.workspace(ws) else { return }
        section(tr("settings.wsBasic"))
        var name = w.name, desc = w.description
        let msg = MessageBar()
        let isAdmin = w.atLeast("admin", isInstanceAdmin: s.isAdmin)
        add(grid([(tr("common.name"), field(name) { name = $0 }), (tr("common.description"), field(desc, width: 400) { desc = $0 }),
                  (tr("settings.myRole"), NSTextField.label(tr("settings.roles." + (w.myRole.isEmpty ? "none" : w.myRole)), font: Theme.font))]))
        var row: [NSView] = []
        if isAdmin {
            row.append(Button(title: tr("common.save")) { [weak self] in
                guard let self else { return }
                Task {
                    do { _ = try await API.patch(self.server, "/workspaces/\(self.ws)", ["name": JSON(name), "description": JSON(desc)]); await Store.shared.refreshBootstrap(self.server); msg.show(tr("common.saved"), kind: "success") } catch { msg.show(errorText(error)) }
                }
            })
        }
        row.append(Button(title: tr("settings.wsNew") + "…") { [weak self] in
            guard let self else { return }
            Task {
                guard let n = await Dialogs.prompt(tr("settings.wsNew"), message: tr("settings.wsNewHint"), in: self.view.window), !n.isEmpty else { return }
                do { _ = try await API.post(self.server, "/workspaces", ["name": JSON(n)]); await Store.shared.refreshBootstrap(self.server) } catch { msg.show(errorText(error)) }
            }
        })
        if w.atLeast("owner", isInstanceAdmin: false) {
            row.append(Button(title: tr("settings.wsDelete") + "…") { [weak self] in
                guard let self else { return }
                Task {
                    guard let typed = await Dialogs.prompt(tr("settings.wsDelete"), message: tr("settings.wsDeleteHint") + "\n\n" + tr("settings.wsDeleteConfirm", ["name": w.name]),
                                                           expected: w.name, danger: true, in: self.view.window) else { return }
                    do {
                        _ = try await self.withReauth(self.server) { try await API.del(self.server, "/workspaces/\(self.ws)", ["confirm_name": JSON(typed)]) }
                        await Store.shared.refreshBootstrap(self.server)
                        PreferencesWindowController.shared?.select("workspace")
                    } catch { msg.show(errorText(error)) }
                }
            })
        }
        row.append(msg)
        add(hstack(row, spacing: 8))
        // 成员
        section(tr("settings.members"))
        add(NSTextField.secondary(tr("settings.membersHint")))
        for (id, title, wd) in [("name", tr("common.user"), 260.0), ("role", tr("common.role"), 160.0), ("act", "", 100.0)] {
            let c = NSTableColumn(identifier: .init(id)); c.title = title; c.width = CGFloat(wd); table.addTableColumn(c)
        }
        table.dataSource = self
        table.delegate = self
        table.rowHeight = Theme.s(26)
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.borderType = .bezelBorder
        scroll.translatesAutoresizingMaskIntoConstraints = false
        scroll.widthAnchor.constraint(equalToConstant: 560).isActive = true
        scroll.heightAnchor.constraint(equalToConstant: 200).isActive = true
        add(scroll)
        if isAdmin {
            add(Button(title: tr("settings.addMember") + "…") { [weak self] in self?.addMember() })
        }
        loadMembers()
    }

    private var canManage: Bool { Store.shared.server(server)?.workspace(ws)?.atLeast("admin", isInstanceAdmin: Store.shared.server(server)?.isAdmin ?? false) ?? false }

    private func loadMembers() {
        Task {
            members = (try? await API.get(server, "/workspaces/\(ws)/members"))?["members"].arrayValue ?? []
            table.reloadData()
        }
    }

    private func setRole(_ uid: String, _ role: String) {
        Task {
            do { members = try await API.put(server, "/workspaces/\(ws)/members/\(uid)", ["role": JSON(role)])["members"].arrayValue; table.reloadData() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func addMember() {
        Task {
            guard let q = await Dialogs.prompt(tr("settings.addMember"), message: tr("settings.searchUser"), in: view.window), !q.isEmpty else { return }
            do {
                let users = try await API.get(server, "/workspaces/\(ws)/user-search", ["q": q])["users"].arrayValue
                guard let u = users.first else { Toast.show(tr("settings.noUser"), kind: "error", in: view.window); return }
                setRole(u["id"].str, "member")
            } catch { Toast.error(error, in: view.window) }
        }
    }

    func numberOfRows(in tableView: NSTableView) -> Int { members.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let m = members[row]
        let v: NSView
        switch col?.identifier.rawValue {
        case "name": v = NSTextField.label((m["display_name"].string ?? m["username"].str) + "  @" + m["username"].str, font: Theme.smallFont)
        case "role":
            if canManage && m["role"].str != "owner" {
                v = popup(["viewer", "member", "admin"].map { ($0, tr("settings.roles." + $0)) }, selected: m["role"].str) { [weak self] r in self?.setRole(m["user_id"].str, r) }
            } else { v = NSTextField.label(tr("settings.roles." + m["role"].str), font: Theme.smallFont) }
        default:
            if canManage && m["role"].str != "owner" {
                let b = Button(title: tr("common.remove")) { [weak self] in
                    guard let self else { return }
                    Task {
                        guard await Dialogs.confirm(tr("settings.removeMember", ["name": m["username"].str]), danger: true, in: self.view.window) else { return }
                        _ = try? await API.del(self.server, "/workspaces/\(self.ws)/members/\(m["user_id"].str)")
                        self.loadMembers()
                    }
                }
                b.controlSize = .small
                v = b
            } else { v = NSView() }
        }
        let cell = NSTableCellView()
        cell.pin(v, insets: NSEdgeInsets(top: 2, left: 4, bottom: 2, right: 4))
        return cell
    }
}

// MARK: - 对外服务

/// 本机内核的对外服务（docs/desktop.md §5.2）：打开后浏览器（网页版）和别的 Lemi 客户端可以连进来，等同 lemi serve。
/// 打开前若还没有可经网络登录的实例管理员，先建一个（首次网页登录时强制绑定两步验证）。
final class ServicePrefsPage: PrefsPage {
    override func build() {
        let s = Store.shared.service
        var enabled = s["enabled"].boolValue
        var listen = s["listen"].string ?? "0.0.0.0:7700"
        var publicURL = s["public_url"].str
        var tlsMode = s["tls_mode"].string ?? "off"
        var cert = s["tls_cert"].str, key = s["tls_key"].str, email = s["acme_email"].str
        var domains = s["acme_domains"].stringArray.joined(separator: ", ")
        let msg = MessageBar()
        section(tr("service.title"))
        add(NSTextField.wrapping(tr("service.desc"), font: Theme.font, color: .secondaryLabelColor, width: 640))
        if !s["admin_exists"].boolValue {
            section(tr("service.admin_title"))
            add(NSTextField.wrapping(tr("service.admin_desc"), font: Theme.smallFont, color: .secondaryLabelColor, width: 640))
            var u = "", p = "", p2 = "", e = ""
            add(grid([(tr("auth.username"), field("") { u = $0 }), (tr("auth.password"), field("", secure: true) { p = $0 }),
                      (tr("auth.passwordConfirm"), field("", secure: true) { p2 = $0 }), (tr("auth.email"), field("") { e = $0 })]))
            add(hstack([Button(title: tr("auth.createAdmin")) {
                guard p == p2 else { msg.show(tr("auth.passwordMismatch")); return }
                Task {
                    do {
                        _ = try await Core.shared.call("service.create_admin", ["username": JSON(u), "password": JSON(p), "email": JSON(e)])
                        await Store.shared.reloadService()
                        PreferencesWindowController.shared?.select("service")
                    } catch { msg.show(errorText(error)) }
                }
            }, msg], spacing: 10))
            return
        }
        let tls = popup([("off", tr("service.tls.off")), ("manual", tr("service.tls.manual")), ("acme", "ACME / Let's Encrypt")], selected: tlsMode) { tlsMode = $0 }
        add(grid([
            ("", check(tr("service.enable"), enabled) { enabled = $0 }),
            (tr("settings.listen"), field(listen, width: 200) { listen = $0 }),
            (tr("service.public_url"), field(publicURL, width: 320, placeholder: "https://lemi.example.com") { publicURL = $0 }),
            (tr("service.tls_mode"), tls),
            (tr("service.tls_cert"), field(cert, width: 320, placeholder: "/path/to/cert.pem") { cert = $0 }),
            (tr("service.tls_key"), field(key, width: 320, placeholder: "/path/to/key.pem") { key = $0 }),
            (tr("service.acme_domains"), field(domains, width: 320, placeholder: "lemi.example.com") { domains = $0 }),
            (tr("service.acme_email"), field(email, width: 320) { email = $0 }),
        ]))
        if let e = s["error"].string, !e.isEmpty { add(NSTextField.wrapping(e, font: Theme.font, color: Palette.color("danger"), width: 640)) }
        for u in s["urls"].stringArray {
            add(hstack([NSTextField.label(u, font: Theme.mono(12)), Button(title: tr("common.copy")) { Clipboard.copy(u); Toast.show(tr("common.copied")) }], spacing: 8))
        }
        add(hstack([Button(title: tr("common.apply")) {
            var p: JSON = ["enabled": JSON(enabled), "listen": JSON(listen), "public_url": JSON(publicURL), "tls_mode": JSON(tlsMode)]
            if tlsMode == "manual" { p["tls_cert"] = JSON(cert); p["tls_key"] = JSON(key) }
            if tlsMode == "acme" {
                // 核心要的是数组：逗号、空格、换行分隔都认
                let list = domains.components(separatedBy: CharacterSet(charactersIn: ", \n")).filter { !$0.isEmpty }
                p["acme_domains"] = JSON(list)
                p["acme_email"] = JSON(email)
            }
            Task {
                do {
                    _ = try await Core.shared.call("service.set", p)
                    await Store.shared.reloadService()
                    PreferencesWindowController.shared?.select("service")
                } catch { msg.show(errorText(error)) }
            }
        }, msg], spacing: 10))
    }
}
