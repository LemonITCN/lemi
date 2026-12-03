import AppKit

/// 应用入口：解析参数（--selftest <输出目录>），拉起核心、加载文案图标颜色表、建主窗口。
public enum LemiApp {
    nonisolated(unsafe) static var strongDelegate: AnyObject?
    static weak var delegate: AppDelegate?

    public static func run(arguments: [String]) {
        signal(SIGPIPE, SIG_IGN) // 核心退出后写管道不能把界面带走
        let app = NSApplication.shared
        var selftest: String?
        var files: [String] = []
        var i = 1
        while i < arguments.count {
            let a = arguments[i]
            if a == "--selftest", i + 1 < arguments.count { selftest = arguments[i + 1]; i += 2; continue }
            if !a.hasPrefix("-") && FileManager.default.fileExists(atPath: a) { files.append(a) }
            i += 1
        }
        let d = AppDelegate(selftest: selftest, files: files)
        strongDelegate = d
        delegate = d
        app.delegate = d
        // 自测：窗口绝不上屏（激活策略 .prohibited，窗口不 orderFront）
        app.setActivationPolicy(selftest != nil ? .prohibited : .regular)
        app.run()
    }
}

public final class AppDelegate: NSObject, NSApplicationDelegate {
    let selftestDir: String?
    private var pendingFiles: [String]
    var main: MainWindowController?
    private var statusItem: StatusItemController?
    private var terminating = false

    init(selftest: String?, files: [String]) {
        selftestDir = selftest
        pendingFiles = files
        super.init()
    }

    public func applicationDidFinishLaunching(_ notification: Notification) {
        L10n.loadFallback(lang: L10n.systemLang)
        if let dir = selftestDir {
            Task { await SelfTest.run(outDir: dir) }
            return
        }
        NSApp.mainMenu = MainMenu.build()
        Task { await boot() }
    }

    /// 拉起核心 → 文案、图标、颜色表、设置、服务器 → 主窗口。
    func boot(dataDir: String? = nil) async {
        let lang = L10n.systemLang
        do {
            Store.shared.attach()
            Core.shared.on("core.fatal", owner: self) { p in
                // 同一个数据目录已有核心在运行（另一个 Lemi 正在使用数据目录）
                let a = NSAlert()
                a.messageText = tr("client.core.start_failed")
                a.informativeText = p["message"].str
                a.runModal()
                NSApp.terminate(nil)
            }
            try await Core.shared.start(dataDir: dataDir, lang: lang)
        } catch {
            await showFatal(errorText(error))
            return
        }
        await loadCoreResources()
        NSApp.mainMenu = MainMenu.build()
        let w = MainWindowController()
        w.onCloseRequest = { [weak self] in Task { await self?.handleClose() } }
        main = w
        TabRegistry.registerDefaults()
        TabManager.shared.restore()
        w.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)
        // 会话失效：弹登录框（用户名预填，docs/desktop.md §6）
        Store.shared.sessionExpired.on(self) { [weak self] id in ServerSheets.login(server: id, window: self?.main?.window) }
        // presence：窗口是否在前台、当前工作空间（智能体的工作区工具优先发给前台的客户端）
        for n in [NSApplication.didBecomeActiveNotification, NSApplication.didResignActiveNotification] {
            NotificationCenter.default.addObserver(forName: n, object: nil, queue: .main) { [weak self] _ in MainActor.assumeIsolated { self?.sendPresence() } }
        }
        Store.shared.contextChanged.on(self) { [weak self] in self?.sendPresence() }
        statusItem = StatusItemController(delegate: self)
        statusItem?.refresh()
        openDocuments(pendingFiles)
        pendingFiles = []
        // 在线升级：上次更新的结果，以及启动后的自动检查（设置开着才查）
        Updater.shared.helloNotice(in: w.window)
        Updater.shared.autoCheck()
    }

    /// 核心握手后加载公共资源与数据（核心重启后也走这里）。
    func loadCoreResources() async {
        let core = Core.shared
        let st = ClientSettings.shared
        var settings = core.hello["settings"]
        if settings.isNull { settings = (try? await core.call("core.settings.get")) ?? [:] }
        st.load(settings)
        let lang = st.lang.isEmpty ? L10n.systemLang : st.lang
        if let s = try? await core.call("core.strings", ["lang": JSON(lang)]) { L10n.load(s["strings"].isObject ? s["strings"] : s, lang: lang) }
        if let i = try? await core.call("core.icons") { Icons.load(i) }
        async let light = try? core.call("core.palette", ["theme": "light"])
        async let dark = try? core.call("core.palette", ["theme": "dark"])
        Palette.load(light: await light ?? [:], dark: await dark ?? [:])
        Theme.applyAppearance(st.theme)
        Theme.setZoom(CGFloat(st.zoom))
        Store.shared.attach()
        _ = AgentHub.shared
        if core.hello["servers"].isArray { Store.shared.load(servers: core.hello["servers"]) } else { await Store.shared.reloadServers() }
        await Store.shared.reloadService()
        // 外观、缩放变了告诉核心（之后的绘制指令按新主题出）
        Theme.changed.on(self) { Task { _ = try? await Core.shared.call("core.set_theme", ["theme": JSON(Theme.isDark ? "dark" : "light"), "metrics": Metrics.current()]) } }
        DistributedNotificationCenter.default().addObserver(forName: Notification.Name("AppleInterfaceThemeChangedNotification"), object: nil, queue: .main) { _ in
            MainActor.assumeIsolated { Theme.changed.emit() }
        }
    }

    private func sendPresence() {
        let visible = NSApp.isActive && (main?.window?.isVisible ?? false)
        let ctx = Store.shared.context
        for s in Store.shared.servers where s.isConnected {
            let ws = ctx?.server == s.id ? ctx!.ws : (s.workspaces.first?.id ?? "")
            Task { _ = try? await Core.shared.call("servers.presence", ["id": JSON(s.id), "visible": JSON(visible), "workspace": JSON(ws)]) }
        }
    }

    func restartCore() async {
        do {
            try await Core.shared.restart()
            await loadCoreResources()
            main?.sidebar.refreshAll()
        } catch {
            Toast.error(error, in: main?.window)
        }
    }

    private func showFatal(_ message: String) async {
        let a = NSAlert()
        a.messageText = tr("client.core.start_failed")
        a.informativeText = message + (Core.shared.stderrTail.isEmpty ? "" : "\n\n" + Core.shared.stderrTail)
        a.addButton(withTitle: tr("common.retry"))
        a.addButton(withTitle: tr("menu.quit"))
        if a.runModal() == .alertFirstButtonReturn { await boot() } else { NSApp.terminate(nil) }
    }

    // MARK: 关闭窗口（docs/desktop.md §9.5）

    /// 关窗：按设置退出 / 保留在程序坞 / 隐藏到菜单栏；开着对外服务且还没选过时先询问（可记住）。
    func handleClose() async {
        guard let w = main?.window else { return }
        let st = ClientSettings.shared
        var action = st.closeAction
        let serviceOn = Store.shared.service["enabled"].boolValue
        if action.isEmpty {
            if serviceOn {
                let (i, remember) = await Dialogs.choose(tr("settings.close.ask_title"), message: tr("settings.close.ask_message"),
                                                         buttons: [tr("settings.close.dock"), tr("settings.close.menubar"), tr("settings.close.quit")],
                                                         checkbox: tr("settings.close.remember"), in: w)
                action = ["dock", "menubar", "quit"][max(0, min(2, i))]
                if remember { st.update(["close_action": JSON(action)]) }
            } else {
                action = "dock"
            }
        }
        switch action {
        case "quit": NSApp.terminate(nil)
        case "menubar":
            w.orderOut(nil)
            statusItem?.setVisible(true)
            NSApp.setActivationPolicy(.accessory)
        default:
            w.orderOut(nil)
        }
    }

    @objc func showMainWindow(_ sender: Any?) {
        if NSApp.activationPolicy() != .regular { NSApp.setActivationPolicy(.regular) }
        main?.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)
        statusItem?.refresh()
    }

    public func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if !flag { showMainWindow(nil) }
        return true
    }

    public func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    /// 程序坞图标拖放、系统「打开方式」、命令行参数里的文件。
    public func application(_ sender: NSApplication, openFiles filenames: [String]) {
        if main != nil { openDocuments(filenames) } else { pendingFiles += filenames }
        sender.reply(toOpenOrPrint: .success)
    }

    /// 按类型打开文件：SQLite 数据库建（或复用）本机连接，其余当 SQL 脚本在控制台打开。
    func openDocuments(_ paths: [String]) {
        guard let m = main else { pendingFiles += paths; return }
        let sqlite = paths.filter { LocalSQLite.looksLikeSQLite($0) }
        for f in paths where !sqlite.contains(f) { m.openFileInConsole(f) }
        if !sqlite.isEmpty { Task { for f in sqlite { await LocalSQLite.open(f, window: m.window) } } }
    }

    /// 退出前要提醒的事：未提交的表格改动、未提交事务、正在运行的任务与智能体。
    private func pendingWork() -> [String] {
        var pending: [String] = []
        let tabs = TabManager.shared.tabs.compactMap { $0.controller }
        let edits = tabs.filter { ($0 is TableTab || $0 is DesignerTab) && $0.tab.dirty }.count + tabs.compactMap { $0 as? ConsoleTab }.filter { $0.grid.changeCount > 0 }.count
        let tx = tabs.compactMap { $0 as? ConsoleTab }.filter { $0.inTx }.count
        let running = Activity.shared.items.count + AgentHub.shared.runningCount
        if edits > 0 { pending.append(tr("client.quit.pending_edits", n: edits)) }
        if tx > 0 { pending.append(tr("client.quit.open_tx", n: tx)) }
        if running > 0 { pending.append(tr("client.quit.running_tasks", n: running)) }
        return pending
    }

    /// 在线升级「安装并重启」前的确认：说明会退出并安装，有没提交的改动等一并列出（之后收到 quit 不再确认）。
    func confirmQuitForUpdate(in window: NSWindow?) async -> Bool {
        let pending = pendingWork()
        let msg = ([tr("client.update.quit_notice")] + pending).joined(separator: "\n")
        return await Dialogs.confirm(tr("client.update.install_restart"), message: msg, ok: tr("client.update.install_restart"), danger: !pending.isEmpty,
                                     in: window ?? (main?.window?.isVisible == true ? main?.window : nil))
    }

    /// update.apply 回 quit：替换程序已由核心启动，立即退出（核心随之正常关闭）。
    func quitForUpdate() async {
        terminating = true
        await Core.shared.shutdown()
        NSApp.terminate(nil)
    }

    /// 菜单「检查更新…」：打开偏好设置的「关于」并联网检查。
    @objc func checkForUpdates(_ sender: Any?) {
        PreferencesWindowController.show(page: "about", server: Store.shared.context?.server ?? "local")
        Task { await Updater.shared.check(refresh: true) }
    }

    /// 退出：有未提交的表格改动、未提交事务、正在运行的智能体时先列出并确认；然后通知核心正常关闭。
    public func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if selftestDir != nil || terminating { return .terminateNow }
        Task {
            let pending = pendingWork()
            var ok = true
            if !pending.isEmpty {
                ok = await Dialogs.confirm(tr("client.quit.confirm_title"), message: pending.joined(separator: "\n"), ok: tr("client.quit.quit"), danger: true, in: main?.window?.isVisible == true ? main?.window : nil)
            } else if ClientSettings.shared.confirmQuit && Store.shared.service["enabled"].boolValue {
                ok = await Dialogs.confirm(tr("client.quit.confirm_title"), message: tr("client.quit.service_running"), ok: tr("client.quit.quit"), in: main?.window?.isVisible == true ? main?.window : nil)
            }
            if ok {
                terminating = true
                await Core.shared.shutdown()
            }
            sender.reply(toApplicationShouldTerminate: ok)
        }
        return .terminateLater
    }

    // MARK: 帮助

    @objc func openHelp(_ sender: Any?) {
        if let u = URL(string: "https://github.com/LemonITCN/lemi") { NSWorkspace.shared.open(u) }
    }

    /// 关于 → 诊断：核心最近的日志（core.logs）。
    @objc func showDiagnostics(_ sender: Any?) {
        Task {
            let r = try? await Core.shared.call("core.logs", ["tail": 400])
            let lines = r?["lines"].arrayValue.map { l in l.isString ? l.str : "\(Format.time(l["at"].double))  \(l["level"].str.uppercased())  \(l["text"].str)" } ?? []
            let text = lines.isEmpty ? Core.shared.stderrTail : lines.joined(separator: "\n")
            let vc = NSViewController()
            let ed = CodeEditor(lineNumbers: false, editable: false)
            ed.language = "text"
            ed.string = "Lemi \(AppInfo.version) (\(AppInfo.build))\ncore: \(Core.shared.hello["version"].str)  \(Core.shared.binaryPath ?? "")\ndata: \(Core.shared.dataDir ?? "")\n\n" + text
            vc.view = ed
            let w = NSWindow(contentViewController: vc)
            w.title = tr("mac.menu.diagnostics")
            w.setContentSize(NSSize(width: 820, height: 520))
            w.center()
            w.makeKeyAndOrderFront(nil)
        }
    }
}

// MARK: - 菜单栏图标

/// 菜单栏图标（NSStatusItem）：显示主窗口、对外服务（开/关、复制访问地址）、正在运行的任务数、退出（docs/desktop.md §9.5）。
/// 关窗行为是「隐藏到菜单栏」或开着对外服务时显示。
final class StatusItemController: NSObject, NSMenuDelegate {
    private var item: NSStatusItem?
    private weak var delegate: AppDelegate?
    private var forced = false

    init(delegate: AppDelegate) {
        self.delegate = delegate
        super.init()
        Store.shared.serviceChanged.on(self) { [weak self] _ in self?.refresh() }
        ClientSettings.shared.changed.on(self) { [weak self] in self?.refresh() }
    }

    func setVisible(_ v: Bool) { forced = v; refresh() }

    func refresh() {
        let want = forced || ClientSettings.shared.closeAction == "menubar" || Store.shared.service["enabled"].boolValue
        if want && item == nil {
            let it = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
            let im = NSImage(size: NSSize(width: 18, height: 18), flipped: true) { r in
                guard let ctx = NSGraphicsContext.current?.cgContext else { return false }
                // 与应用图标同一个圆柱造型（模板图，跟随菜单栏深浅色）
                ctx.setStrokeColor(NSColor.black.cgColor)
                ctx.setLineWidth(1.5)
                let x0 = r.minX + 4, x1 = r.maxX - 4, top = r.minY + 4.5, bottom = r.maxY - 3
                ctx.strokeEllipse(in: CGRect(x: x0, y: top - 2, width: x1 - x0, height: 4))
                ctx.move(to: CGPoint(x: x0, y: top)); ctx.addLine(to: CGPoint(x: x0, y: bottom - 2))
                ctx.addCurve(to: CGPoint(x: x1, y: bottom - 2), control1: CGPoint(x: x0, y: bottom + 0.5), control2: CGPoint(x: x1, y: bottom + 0.5))
                ctx.addLine(to: CGPoint(x: x1, y: top))
                ctx.move(to: CGPoint(x: x0, y: (top + bottom) / 2 - 1))
                ctx.addCurve(to: CGPoint(x: x1, y: (top + bottom) / 2 - 1), control1: CGPoint(x: x0, y: (top + bottom) / 2 + 1.5), control2: CGPoint(x: x1, y: (top + bottom) / 2 + 1.5))
                ctx.strokePath()
                return true
            }
            im.isTemplate = true
            it.button?.image = im
            it.button?.setAccessibilityLabel("Lemi")
            let menu = NSMenu()
            menu.delegate = self
            it.menu = menu
            item = it
        } else if !want, let it = item {
            NSStatusBar.system.removeStatusItem(it)
            item = nil
        }
    }

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        menu.addItem(menuItem(tr("client.tray.show")) { [weak self] in self?.delegate?.showMainWindow(nil) })
        menu.addItem(.separator())
        let svc = Store.shared.service
        let on = svc["enabled"].boolValue
        menu.addItem(menuItem(tr("service.title"), checked: on) {
            Task {
                do {
                    if !on && !(Store.shared.service["admin_exists"].boolValue) { PreferencesWindowController.show(page: "service", server: "local"); return }
                    _ = try await Core.shared.call("service.set", ["enabled": JSON(!on)])
                    await Store.shared.reloadService()
                } catch { Toast.error(error) }
            }
        })
        for u in svc["urls"].stringArray {
            menu.addItem(menuItem(tr("client.tray.copy_url") + "  " + u, icon: "copy") { Clipboard.copy(u) })
        }
        let n = Activity.shared.items.count + AgentHub.shared.runningCount
        if n > 0 { menu.addItem(menuItem(tr("client.tray.tasks", n: n), enabled: false)) }
        menu.addItem(.separator())
        menu.addItem(menuItem(tr("menu.quit"), key: "q") { NSApp.terminate(nil) })
    }
}

extension TabRegistry {
    /// 第一轮的标签类型。
    static func registerDefaults() {
        register("console", icon: "terminal") { ConsoleTab(tab: $0) }
        // 驱动登记了 dataView（例如 Redis 的键视图）时表格标签整个换成它
        register("table", icon: "table") { t in DriverUIRegistry.ui(t.conn?.driver)?.dataView?(t) ?? TableTab(tab: t) }
        register("structure", icon: "schema") { t in DriverUIRegistry.ui(t.conn?.driver)?.structure?(t) ?? UnsupportedTab(tab: t) }
        register("designer", icon: "columns") { DesignerTab(tab: $0) }
        register("ddl", icon: "code") { DDLTab(tab: $0) }
        register("erd", icon: "erd") { ERDTab(tab: $0) }
        // 第二轮模块：各自登记标签类型与活动栏
        Reports.register()
        Health.register()
        Backup.register()
        Monitor.register()
        DbUsers.register()
        AgentTasks.register()
        // 驱动专属界面（docs/drivers.md §11.1）
        PostgresUI.register()
        MongoUI.register()
        RedisUI.register()
        ESUI.register()
        // 活动栏最右边的「设置」：打开偏好设置（同菜单 ⌘,）
        ActivityRegistry.register(ActivityItem(id: "settings", icon: "settings", label: "common.settings", order: 1000, open: {
            PreferencesWindowController.show(page: "general", server: Store.shared.context?.server ?? "local")
        }))
    }
}
