import AppKit

/// 备份（docs/desktop.md §9.3，网页版 modules/backup）：计划、运行记录（实时进度、下载、校验、还原）、存储目标、还原记录。
/// 活动栏「备份」打开当前空间的备份标签；对象树连接右键「备份计划」「立即备份」。
/// 进度来自实时消息 backup_progress（经核心转发的 server.event）。
enum Backup {
    /// 任务 ID → 最新进度（备份、还原、校验）；done 后保留几秒再移除
    static var live: [String: JSON] = [:]
    static let progress = Signal<JSON>()
    private static var watching = false

    static func register() {
        TabRegistry.register("backups", icon: "archive") { BackupTab(tab: $0) }
        ActivityRegistry.register(ActivityItem(id: "backups", icon: "archive", label: "backup.title", order: 40, open: {
            guard let c = Reports.currentContext() else { return }
            open(c.server, c.ws)
        }))
        Sidebar.connMenuExtras.append { c, conn in
            guard let drv = Store.shared.server(c.sid)?.driver(conn.driver), !drv.raw["methods"].arrayValue.isEmpty else { return [] }
            var items = [menuItem(tr("backup.tree.plans"), icon: "archive") { open(c.sid, c.ws, section: "plans", connection: conn.id) }]
            if Health.role(c.sid, c.ws, "member"), conn.canWrite {
                items.append(menuItem(tr("backup.tree.runNow"), icon: "play") { backupNow(c.sid, c.ws, conn: conn) })
            }
            return items
        }
        watch()
    }

    static func watch() {
        guard !watching else { return }
        watching = true
        Store.shared.serverEvent.on(Store.shared) { (_, t, d) in
            guard t == "backup_progress", !d["id"].str.isEmpty else { return }
            live[d["id"].str] = d
            progress.emit(d)
            if d["done"].boolValue {
                let id = d["id"].str
                DispatchQueue.main.asyncAfter(deadline: .now() + 4) { MainActor.assumeIsolated { if live[id]?["done"].boolValue == true { live[id] = nil } } }
            }
        }
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, section: String = "plans", connection: String = "", plan: String = "") -> WorkspaceTab {
        let t = TabManager.shared.open(kind: "backups", server: server, workspace: ws, connectionId: "",
                                       params: ["section": JSON(section), "connection": JSON(connection), "plan": JSON(plan)],
                                       title: tr("backup.title"), key: "backups:\(server):\(ws)")
        (t.controller as? BackupTab)?.applyParams()
        return t
    }

    /// 立即备份某连接：只有一个计划时直接运行，多个时打开该连接的计划，没有计划时（管理员）新建。
    static func backupNow(_ server: String, _ ws: String, conn: Conn) {
        Task {
            do {
                let r = try await API.get(server, "/workspaces/\(ws)/backups/plans", ["connection": conn.id])
                let plans = r["plans"].arrayValue
                if plans.count == 1 {
                    _ = try await API.post(server, "/workspaces/\(ws)/backups/plans/\(plans[0]["id"].str)/run")
                    Toast.success(tr("backup.started"))
                    open(server, ws, section: "runs", connection: conn.id)
                } else if plans.count > 1 {
                    open(server, ws, section: "plans", connection: conn.id)
                } else if Health.role(server, ws, "admin") {
                    let t = open(server, ws, section: "plans", connection: conn.id)
                    (t.controller as? BackupTab)?.newPlanWhenLoaded = conn.id
                } else {
                    Toast.show(tr("backup.noPlanForConn"))
                }
            } catch { Toast.error(error) }
        }
    }

    static func percent(_ p: JSON) -> Double? {
        if p["tables_total"].intValue > 0 { return min(1, Double(p["tables_done"].intValue) / Double(p["tables_total"].intValue)) }
        let total = p["total"].double ?? 0
        if total > 0 { return min(1, (p["kind"].str == "backup" ? p["bytes"].double ?? 0 : p["written"].double ?? 0) / total) }
        return nil
    }

    static func duration(_ ms: Double) -> String {
        guard ms > 0 else { return "—" }
        let s = Int((ms / 1000).rounded())
        if s < 60 { return "\(max(s, 1))s" }
        let m = s / 60
        if m < 60 { return "\(m)m \(s % 60)s" }
        return "\(m / 60)h \(m % 60)m"
    }

    static func bytes(_ n: Double?) -> String { (n ?? 0) > 0 ? Format.bytes(n) : "0 B" }

    static func statusColor(_ s: String) -> NSColor {
        switch s {
        case "success", "ok": return Palette.color("success")
        case "failed": return Palette.color("danger")
        case "canceled": return Palette.color("warning")
        case "running": return Palette.color("accent")
        default: return .secondaryLabelColor
        }
    }

    /// 备份方式的名字；没有文案的新方式直接显示 ID
    static func methodName(_ id: String) -> String { L10n.has("backup.method." + id) ? tr("backup.method." + id) : id }

    static func methodLabel(_ m: String) -> String {
        switch m {
        case "mysql": return tr("backup.restore.methodMysql")
        case "psql": return tr("backup.restore.methodPsql")
        case "mongorestore": return tr("backup.restore.methodMongorestore")
        case "lemi": return tr("backup.restore.methodLemi")
        case "sqlite_file": return tr("backup.restore.methodFile")
        case "commands": return tr("backup.restore.methodCommands")
        default: return m
        }
    }

    /// 备份方式说明：有驱动专用的词条（methodHelp.<方式>_<驱动>）时用它
    static func methodHelp(_ id: String, driver: String) -> String? {
        let k = "backup.methodHelp.\(id)_\(driver)"
        if L10n.has(k) { return tr(k) }
        return L10n.has("backup.methodHelp." + id) ? tr("backup.methodHelp." + id) : nil
    }

    /// 库的显示名：驱动登记了 label 时用它（例如 Redis 的库 0 显示为 db0）
    static func dbLabel(_ driver: String, _ db: String) -> String {
        DriverUIRegistry.label(driver, ["key": JSON(db), "path": [JSON(db)], "kind": "database", "name": JSON(db), "ref": ["db": JSON(db), "type": "database"]]) ?? db
    }

    static func kindName(_ k: JSON) -> String { NotifyChannels.name(k) }
    static func targetIcon(_ id: String) -> String { ["local": "folder", "sftp": "terminal", "webdav": "globe", "ftp": "upload", "smb": "server", "baidu": "cloud"][id] ?? "cloud-up" }
}

/// 运行中的任务进度：阶段、百分比（算得出时）、已处理字节、行数、当前表、速度。
final class BackupProgressView: NSView {
    private let bar = NSProgressIndicator()
    private let text = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    init() {
        super.init(frame: .zero)
        bar.style = .bar
        bar.controlSize = .small
        bar.minValue = 0
        bar.maxValue = 1
        let v = vstack([bar, text], spacing: 2, align: .leading)
        bar.translatesAutoresizingMaskIntoConstraints = false
        bar.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        pin(v)
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(_ p: JSON) {
        let pct = Backup.percent(p)
        bar.isIndeterminate = pct == nil
        if let pct { bar.doubleValue = pct } else { bar.startAnimation(nil) }
        var phase = p["phase"].str
        if phase == "running" && p["kind"].str != "backup" { phase = "running_" + p["kind"].str }
        var parts = [L10n.has("backup.phase." + phase) ? tr("backup.phase." + phase) : p["phase"].str]
        if let pct { parts[0] += " \(Int(pct * 100))%" }
        let b = p["kind"].str == "backup" ? p["bytes"].double : (p["written"].double ?? p["bytes"].double)
        if let b, b > 0 { parts.append(Format.bytes(b)) }
        if p["rows"].intValue > 0 { parts.append(tr("backup.run.rowsN", ["n": Format.count(p["rows"].intValue)])) }
        if p["statements"].intValue > 0 { parts.append(tr("backup.restore.statements", ["n": Format.count(p["statements"].intValue)])) }
        if let sp = p["speed"].double, sp > 0 { parts.append(tr("backup.run.speed", ["v": Format.bytes(sp)])) }
        if !p["table"].str.isEmpty { parts.append(p["database"].str.isEmpty ? p["table"].str : p["database"].str + "." + p["table"].str) }
        text.stringValue = parts.joined(separator: " · ")
    }
}

// MARK: - 备份标签

final class BackupTab: TabController {
    private var section = "plans"
    private var connFilter = ""
    private var planFilter = ""
    private var statusFilter = ""
    var newPlanWhenLoaded: String?

    private var plans: [JSON] = []
    private var targets: [JSON] = []
    private var kinds: [JSON] = []
    private var recent: [JSON] = []
    private var runs: [JSON] = []
    private var runsCursor = ""
    private var restores: [JSON] = []
    private var restoresCursor = ""
    private var loaded = false

    private let header = NSStackView()
    private let stats = NSStackView()
    private let sectionBar = SegmentBar(items: ["plans", "runs", "targets", "restores"].map { tr("backup.sections." + $0) })
    private let filterBar = NSStackView()
    private let content = NSStackView()
    private let scroll = NSScrollView()
    private let doc = FlippedView()
    private let reloadDebounce = Debouncer(ms: 400)

    private var ws: String { tab.workspace }
    private var base: String { "/workspaces/\(tab.workspace)/backups" }
    private var isAdmin: Bool { Health.role(tab.server, tab.workspace, "admin") }
    private var isMember: Bool { Health.role(tab.server, tab.workspace, "member") }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        for s in [header, stats, filterBar] { s.orientation = .horizontal; s.alignment = .centerY; s.spacing = 8 }
        stats.spacing = 28
        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 14
        sectionBar.onChange = { [weak self] i in
            guard let self else { return }
            self.section = ["plans", "runs", "targets", "restores"][i]
            self.tab.params["section"] = JSON(self.section)
            Task { await self.loadSection() }
        }
        let top = vstack([header, stats, hstack([sectionBar, filterBar, spacer()], spacing: 12)], spacing: 14, align: .leading)
        let v = vstack([top, content], spacing: 16, align: .leading)
        v.edgeInsets = NSEdgeInsets(top: 20, left: 28, bottom: 40, right: 28)
        for x in [top, content] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -56).isActive = true }
        for x in [header, stats] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: top.widthAnchor).isActive = true }
        doc.addSubview(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([v.topAnchor.constraint(equalTo: doc.topAnchor), v.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     v.trailingAnchor.constraint(equalTo: doc.trailingAnchor), v.bottomAnchor.constraint(lessThanOrEqualTo: doc.bottomAnchor)])
        scroll.documentView = doc
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        doc.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: scroll.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: scroll.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: scroll.contentView.topAnchor)])
        root.pin(scroll)
        view = root
        Backup.progress.on(self) { [weak self] p in self?.onProgress(p) }
        applyParams()
    }

    /// 从标签参数取分区与筛选（对象树菜单打开时带上）
    func applyParams() {
        guard isViewLoaded else { return }
        section = tab.params["section"].string ?? "plans"
        connFilter = tab.params["connection"].str
        planFilter = tab.params["plan"].str
        sectionBar.selected = ["plans", "runs", "targets", "restores"].firstIndex(of: section) ?? 0
        Task { await load() }
    }

    private func onProgress(_ p: JSON) {
        if p["done"].boolValue, ["backup", "verify", "restore"].contains(p["kind"].str) {
            reloadDebounce.call { [weak self] in Task { await self?.load() } }
        } else {
            render()
        }
    }

    func load() async {
        do {
            async let p = API.get(tab.server, base + "/plans")
            async let tg = API.get(tab.server, base + "/targets")
            async let r = API.get(tab.server, base + "/runs", ["limit": "200"])
            if kinds.isEmpty { kinds = (try? await API.get(tab.server, base + "/kinds"))?["kinds"].arrayValue ?? [] }
            let (pr, tr0, rr) = try await (p, tg, r)
            plans = pr["plans"].arrayValue
            targets = tr0["targets"].arrayValue
            recent = rr["runs"].arrayValue
            _ = try? await Store.shared.loadConns(tab.server, ws)
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        await loadSection()
        if let c = newPlanWhenLoaded {
            newPlanWhenLoaded = nil
            openPlan(nil, connection: c)
        }
    }

    private func loadSection() async {
        switch section {
        case "runs": await loadRuns(reset: true)
        case "restores": await loadRestores(reset: true)
        default: render()
        }
    }

    private func loadRuns(reset: Bool) async {
        var q = ["limit": "50"]
        if !connFilter.isEmpty { q["connection"] = connFilter }
        if !planFilter.isEmpty { q["plan"] = planFilter }
        if !statusFilter.isEmpty { q["status"] = statusFilter }
        if !reset && !runsCursor.isEmpty { q["cursor"] = runsCursor }
        if let r = try? await API.get(tab.server, base + "/runs", q) {
            runs = reset ? r["runs"].arrayValue : runs + r["runs"].arrayValue
            runsCursor = r["next_cursor"].str
        }
        render()
    }

    private func loadRestores(reset: Bool) async {
        var q = ["limit": "50"]
        if !reset && !restoresCursor.isEmpty { q["cursor"] = restoresCursor }
        if let r = try? await API.get(tab.server, base + "/restores", q) {
            restores = reset ? r["restores"].arrayValue : restores + r["restores"].arrayValue
            restoresCursor = r["next_cursor"].str
        }
        render()
    }

    private var backupConns: [Conn] {
        guard let s = Store.shared.server(tab.server) else { return [] }
        return (s.conns[ws] ?? []).filter { !(s.driver($0.driver)?.raw["methods"].arrayValue.isEmpty ?? true) }
    }

    // MARK: 排版

    private func render() {
        guard isViewLoaded else { return }
        // 标题行
        header.arrangedSubviews.forEach { $0.removeFromSuperview() }
        header.addArrangedSubview(NSTextField.label(tr("backup.title"), font: .systemFont(ofSize: Theme.s(18), weight: .semibold)))
        header.addArrangedSubview(InfoButton(tr("backup.intro")))
        header.addArrangedSubview(spacer())
        if isAdmin && (section == "plans" || section == "targets") {
            let b = Button(title: section == "targets" ? tr("backup.targets.new") : tr("backup.newPlan"), primary: false) { [weak self] in
                guard let self else { return }
                if self.section == "targets" { self.openTarget(nil) } else { self.openPlan(nil, connection: self.connFilter) }
            }
            b.image = Icons.image("plus", size: Theme.s(12))
            b.imagePosition = .imageLeading
            b.controlSize = .small
            header.addArrangedSubview(b)
        }
        header.addArrangedSubview(IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in Task { await self?.load() } })
        // 汇总
        let day = Date().timeIntervalSince1970 * 1000 - 86_400_000
        let last = recent.filter { ($0["started_at"].double ?? 0) >= day }
        let running = Backup.live.values.filter { $0["kind"].str == "backup" && !$0["done"].boolValue }.count
        let bytes = targets.reduce(0.0) { $0 + ($1["usage"]["bytes"].double ?? 0) }
        let files = targets.reduce(0) { $0 + $1["usage"]["files"].intValue }
        stats.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let cells: [(String, String, NSColor, String?)] = [
            (tr("backup.summary.plans"), String(plans.count), .labelColor, nil),
            (tr("backup.summary.running"), String(running), running > 0 ? Palette.color("accent") : .labelColor, nil),
            (tr("backup.summary.ok24"), String(last.filter { $0["status"].str == "success" }.count), Palette.color("success"), nil),
            (tr("backup.summary.fail24"), String(last.filter { $0["status"].str == "failed" }.count), last.contains { $0["status"].str == "failed" } ? Palette.color("danger") : .labelColor, nil),
            (tr("backup.summary.storage"), Backup.bytes(bytes), .labelColor, tr("backup.summary.files", n: files)),
        ]
        for (k, v, c, sub) in cells {
            var rows: [NSView] = [NSTextField.label(k, font: Theme.smallFont, color: .secondaryLabelColor),
                                  NSTextField.label(v, font: .monospacedDigitSystemFont(ofSize: Theme.s(17), weight: .semibold), color: c)]
            if let sub { rows.append(NSTextField.label(sub, font: Theme.smallFont, color: .tertiaryLabelColor)) }
            stats.addArrangedSubview(vstack(rows, spacing: 2, align: .leading))
        }
        // 筛选
        filterBar.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if section == "plans" || section == "runs" {
            let cp = NSPopUpButton()
            cp.controlSize = .small
            cp.addItem(withTitle: tr("backup.allConns")); cp.lastItem?.representedObject = ""
            for c in backupConns { cp.addItem(withTitle: c.name); cp.lastItem?.representedObject = c.id }
            if let i = cp.itemArray.firstIndex(where: { ($0.representedObject as? String) == connFilter }) { cp.selectItem(at: i) }
            cp.target = self
            cp.action = #selector(connFilterChanged(_:))
            filterBar.addArrangedSubview(cp)
        }
        if section == "runs" {
            let pp = NSPopUpButton()
            pp.controlSize = .small
            pp.addItem(withTitle: tr("common.all") + " · " + tr("backup.sections.plans")); pp.lastItem?.representedObject = ""
            for p in plans where connFilter.isEmpty || p["connection_id"].str == connFilter { pp.addItem(withTitle: p["name"].str); pp.lastItem?.representedObject = p["id"].str }
            if let i = pp.itemArray.firstIndex(where: { ($0.representedObject as? String) == planFilter }) { pp.selectItem(at: i) }
            pp.target = self
            pp.action = #selector(planFilterChanged(_:))
            let sp = NSPopUpButton()
            sp.controlSize = .small
            sp.addItem(withTitle: tr("common.all") + " · " + tr("common.status")); sp.lastItem?.representedObject = ""
            for s in ["running", "success", "failed", "canceled"] { sp.addItem(withTitle: tr("backup.status." + s)); sp.lastItem?.representedObject = s }
            if let i = sp.itemArray.firstIndex(where: { ($0.representedObject as? String) == statusFilter }) { sp.selectItem(at: i) }
            sp.target = self
            sp.action = #selector(statusFilterChanged(_:))
            filterBar.addArrangedSubview(pp)
            filterBar.addArrangedSubview(sp)
        }
        // 内容
        content.arrangedSubviews.forEach { $0.removeFromSuperview() }
        switch section {
        case "runs": renderRuns()
        case "targets": renderTargets()
        case "restores": renderRestores()
        default: renderPlans()
        }
    }

    private func add(_ v: NSView, full: Bool = true) {
        content.addArrangedSubview(v)
        if full { v.translatesAutoresizingMaskIntoConstraints = false; v.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true }
    }

    private func emptyState(_ title: String, _ hint: String? = nil) {
        var rows: [NSView] = [NSTextField.label(title, font: Theme.font, color: .secondaryLabelColor)]
        if let hint { rows.append(NSTextField.wrapping(hint, font: Theme.smallFont, color: .tertiaryLabelColor, width: 520)) }
        add(card(vstack(rows, spacing: 6, align: .leading)))
    }

    /// 浅底圆角卡片
    private func card(_ inner: NSView) -> NSView {
        let c = ColorView(color: NSColor.labelColor.withAlphaComponent(0.03))
        c.cornerRadius = 8
        c.borderColor = .separatorColor
        c.pin(inner, insets: NSEdgeInsets(top: 10, left: 12, bottom: 10, right: 12))
        return c
    }

    private func badge(_ text: String, _ color: NSColor) -> Badge { Badge(text, color: color) }

    // MARK: 计划

    private func renderPlans() {
        var ids: [String] = []
        for p in plans where !ids.contains(p["connection_id"].str) { ids.append(p["connection_id"].str) }
        if isAdmin { for c in backupConns where !ids.contains(c.id) { ids.append(c.id) } }
        if !connFilter.isEmpty { ids = ids.filter { $0 == connFilter } }
        let s = Store.shared.server(tab.server)
        let groups = ids.map { id in (id, s?.conn(id), plans.filter { $0["connection_id"].str == id }) }
            .filter { $0.1 != nil || !$0.2.isEmpty }
            .sorted { ($0.1?.name ?? "") < ($1.1?.name ?? "") }
        if loaded && groups.isEmpty { emptyState(tr("backup.noPlans"), tr("backup.noPlansHint")); return }
        let lastRuns = recent.reduce(into: [String: JSON]()) { acc, r in if !r["plan_id"].str.isEmpty, acc[r["plan_id"].str] == nil { acc[r["plan_id"].str] = r } }
        for (id, conn, ps) in groups {
            var head: [NSView] = [NSImageView(image: Icons.image(Icons.driverIcon(conn?.driver ?? "", fileBased: conn?.driver == "sqlite"), size: Theme.s(15))),
                                  NSTextField.label(conn?.name ?? id, font: Theme.boldFont)]
            if conn?.isProd == true { head.append(badge("PROD", Palette.color("danger"))) }
            head.append(spacer())
            if isAdmin, conn != nil { head.append(IconButton(icon: "plus", tooltip: tr("backup.newPlan")) { [weak self] in self?.openPlan(nil, connection: id) }) }
            var rows: [NSView] = [hstack(head, spacing: 6)]
            if ps.isEmpty {
                let link = Button(title: tr("backup.addPlanForConn")) { [weak self] in self?.openPlan(nil, connection: id) }
                link.isBordered = false
                link.contentTintColor = Palette.color("accent")
                rows.append(hstack([NSTextField.secondary(tr("backup.noPlanForConn")), isAdmin ? link : NSView()], spacing: 6))
            }
            for p in ps { rows.append(planRow(p, last: lastRuns[p["id"].str])) }
            let g = card(vstack(rows, spacing: 8, align: .leading))
            add(g)
            for r in rows { r.translatesAutoresizingMaskIntoConstraints = false; r.widthAnchor.constraint(equalTo: g.widthAnchor, constant: -24).isActive = true }
        }
    }

    private func planRow(_ p: JSON, last: JSON?) -> NSView {
        var t1: [NSView] = [NSTextField.label(p["name"].str, font: Theme.font, color: p["enabled"].boolValue ? .labelColor : .tertiaryLabelColor),
                            badge(Backup.methodName(p["method"].str), .secondaryLabelColor)]
        if p["encrypt"].boolValue {
            let l = NSImageView(image: Icons.image("lock", size: Theme.s(11)))
            l.contentTintColor = .tertiaryLabelColor
            t1.append(l)
        }
        if !p["enabled"].boolValue { t1.append(badge(tr("backup.disabled"), .secondaryLabelColor)) }
        var sched = p["schedule"]["kind"].str == "manual" ? tr("backup.manualOnly") : Schedule.describe(p["schedule"])
        if p["enabled"].boolValue, let n = p["next_run_at"].double, n > 0 { sched += " · " + tr("backup.nextRun", ["t": Format.time(n)]) }
        var t2: [NSView] = [NSTextField.label(sched, font: Theme.smallFont, color: .secondaryLabelColor)]
        if let r = last {
            let st = r["status"].str
            t2.append(NSTextField.label("·", font: Theme.smallFont, color: .tertiaryLabelColor))
            t2.append(badge(tr("backup.status." + st), Backup.statusColor(st)))
            t2.append(NSTextField.label(Format.relative(r["started_at"].double) + (r["size"].double.map { " · " + Backup.bytes($0) } ?? ""), font: Theme.smallFont, color: .tertiaryLabelColor))
        } else {
            t2.append(NSTextField.label("· " + tr("backup.neverRun"), font: Theme.smallFont, color: .tertiaryLabelColor))
        }
        var main: [NSView] = [hstack(t1, spacing: 6), hstack(t2, spacing: 5)]
        if let live = Backup.live.values.first(where: { $0["kind"].str == "backup" && $0["plan_id"].str == p["id"].str && !$0["done"].boolValue }) {
            let pv = BackupProgressView()
            pv.set(live)
            pv.widthAnchor.constraint(equalToConstant: 360).isActive = true
            main.append(pv)
        }
        var acts: [NSView] = [spacer()]
        if isMember {
            let run = Button(title: tr("backup.runNow")) { [weak self] in self?.runPlan(p) }
            run.image = Icons.image("play", size: Theme.s(12))
            run.imagePosition = .imageLeading
            run.controlSize = .small
            acts.append(run)
        }
        let more = IconButton(icon: "more", tooltip: tr("common.more"))
        more.handler = { [weak self, weak more] in
            guard let self, let more else { return }
            var items = [menuItem(tr("backup.viewRuns"), icon: "history") { [weak self] in self?.showRuns(p) }]
            if self.isAdmin {
                items.insert(menuItem(tr("common.edit"), icon: "edit") { [weak self] in self?.openPlan(p, connection: p["connection_id"].str) }, at: 0)
                items.append(.separator())
                items.append(menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.removePlan(p) })
            }
            NSMenu(items: items).popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
        }
        acts.append(more)
        return hstack([vstack(main, spacing: 3, align: .leading)] + acts, spacing: 6)
    }

    private func runPlan(_ p: JSON) {
        Task {
            do {
                let r = try await API.post(tab.server, base + "/plans/\(p["id"].str)/run")
                Toast.success(tr("backup.started"), in: view.window)
                recent.insert(r, at: 0)
                render()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func removePlan(_ p: JSON) {
        Task {
            guard await Dialogs.confirm(tr("backup.deletePlan"), message: tr("backup.deletePlanConfirm", ["name": p["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(tab.server, base + "/plans/\(p["id"].str)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func showRuns(_ p: JSON) {
        connFilter = p["connection_id"].str
        planFilter = p["id"].str
        section = "runs"
        sectionBar.selected = 1
        Task { await loadRuns(reset: true) }
    }

    private func openPlan(_ p: JSON?, connection: String) {
        guard let w = view.window else { return }
        PlanEditorSheet(server: tab.server, workspace: ws, plan: p, connection: connection, targets: targets) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 760, height: 640))
    }

    @objc private func connFilterChanged(_ p: NSPopUpButton) {
        connFilter = (p.selectedItem?.representedObject as? String) ?? ""
        planFilter = ""
        Task { await loadSection() }
    }
    @objc private func planFilterChanged(_ p: NSPopUpButton) {
        planFilter = (p.selectedItem?.representedObject as? String) ?? ""
        Task { await loadRuns(reset: true) }
    }
    @objc private func statusFilterChanged(_ p: NSPopUpButton) {
        statusFilter = (p.selectedItem?.representedObject as? String) ?? ""
        Task { await loadRuns(reset: true) }
    }

    // MARK: 运行记录

    private func renderRuns() {
        if runs.isEmpty { emptyState(tr("backup.runs.empty")); return }
        var rows: [NSView] = []
        for r in runs {
            let st = r["status"].str
            var t2 = Format.time(r["started_at"].double) + " · " + tr("backup.trigger." + r["trigger"].str) + " · " + Backup.methodName(r["method"].str)
            if r["encrypted"].boolValue { t2 += " · " + tr("backup.run.encrypted") }
            var main: [NSView] = [
                hstack([NSTextField.label(r["connection_name"].str, font: Theme.font),
                        NSTextField.label(r["plan_name"].str.isEmpty ? "" : "· " + r["plan_name"].str, font: Theme.font, color: .tertiaryLabelColor)], spacing: 4),
                NSTextField.label(t2, font: Theme.smallFont, color: .secondaryLabelColor),
            ]
            if let live = Backup.live[r["id"].str], !live["done"].boolValue {
                let pv = BackupProgressView()
                pv.set(live)
                pv.widthAnchor.constraint(equalToConstant: 360).isActive = true
                main.append(pv)
            } else if !r["error"].str.isEmpty {
                let e = NSTextField.label(r["error"].str, font: Theme.smallFont, color: Palette.color("danger"))
                e.toolTip = r["error"].str
                main.append(e)
            }
            var right: [NSView] = []
            if !r["verify_status"].str.isEmpty { right.append(badge(tr("backup.verify." + r["verify_status"].str), Backup.statusColor(r["verify_status"].str))) }
            right.append(NSTextField.label(Backup.bytes(r["size"].double), font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .secondaryLabelColor))
            if let f = r["finished_at"].double, let s = r["started_at"].double { right.append(NSTextField.label(Backup.duration(f - s), font: Theme.smallFont, color: .tertiaryLabelColor)) }
            let row = ClickRow(hstack([badge(tr("backup.status." + st), Backup.statusColor(st)), vstack(main, spacing: 2, align: .leading), spacer()] + right, spacing: 10)) { [weak self] in
                self?.openRun(r["id"].str)
            }
            rows.append(row)
        }
        let list = vstack(rows, spacing: 0, align: .leading)
        for r in rows { r.translatesAutoresizingMaskIntoConstraints = false; r.widthAnchor.constraint(equalTo: list.widthAnchor).isActive = true }
        add(card(list))
        if !runsCursor.isEmpty {
            let more = Button(title: tr("backup.runs.loadMore")) { [weak self] in Task { await self?.loadRuns(reset: false) } }
            more.controlSize = .small
            add(more, full: false)
        }
    }

    private func openRun(_ id: String) {
        guard let w = view.window else { return }
        RunDetailSheet(server: tab.server, workspace: ws, runID: id, targets: targets) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 780, height: 600))
    }

    // MARK: 存储目标

    private func renderTargets() {
        if loaded && targets.isEmpty { emptyState(tr("backup.targets.empty"), tr("backup.targets.emptyHint")); return }
        for tg in targets {
            let kind = kinds.first { $0["id"].str == tg["kind"].str } ?? .null
            let used = plans.filter { $0["targets"].stringArray.contains(tg["id"].str) }
            let icon = NSImageView(image: Icons.image(Backup.targetIcon(tg["kind"].str), size: Theme.s(16)))
            icon.contentTintColor = .secondaryLabelColor
            let sub = Backup.kindName(kind) + " · " + tr("backup.targets.usage") + " " + Backup.bytes(tg["usage"]["bytes"].double)
                + " · " + tr("backup.summary.files", n: tg["usage"]["files"].intValue)
            var acts: [NSView] = [spacer()]
            if isAdmin {
                let test = Button(title: tr("backup.targets.test")) { [weak self] in self?.testTarget(tg) }
                test.controlSize = .small
                acts.append(test)
            }
            let canManage = isAdmin && (tg["kind"].str != "local" || Store.shared.server(tab.server)?.user["is_admin"].boolValue == true)
            let more = IconButton(icon: "more", tooltip: tr("common.more"))
            more.handler = { [weak self, weak more] in
                guard let self, let more else { return }
                var items = [menuItem(tr("backup.targets.usageActual"), icon: "refresh") { [weak self] in self?.measure(tg) }]
                if canManage {
                    items.insert(menuItem(tr("common.edit"), icon: "edit") { [weak self] in self?.openTarget(tg) }, at: 0)
                    items.append(.separator())
                    // 正被计划使用的目标不能删（服务端同样拒绝），菜单里置灰并说明原因
                    let del = menuItem(used.isEmpty ? tr("common.delete") : tr("backup.targets.inUse"), icon: "trash", danger: used.isEmpty) { [weak self] in self?.removeTarget(tg, used: !used.isEmpty) }
                    del.isEnabled = used.isEmpty
                    items.append(del)
                }
                NSMenu(items: items).popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
            }
            acts.append(more)
            let row = hstack([icon, vstack([NSTextField.label(tg["name"].str, font: Theme.boldFont), NSTextField.label(sub, font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 2, align: .leading)] + acts, spacing: 10)
            add(card(row))
        }
    }

    private func testTarget(_ tg: JSON) {
        Task {
            do {
                let r = try await API.post(tab.server, base + "/targets/\(tg["id"].str)/test")
                Toast.success(tr("backup.targets.testOk", ["ms": r["latency_ms"].str]), in: view.window)
            } catch let e as CoreError where e.code.hasPrefix("sftp_host_key") {
                Toast.error(e, in: view.window)
                openTarget(tg)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func measure(_ tg: JSON) {
        Task {
            do {
                let r = try await API.get(tab.server, base + "/targets/\(tg["id"].str)/usage", ["actual": "1"])
                Toast.show(tr("backup.targets.usageActualResult", ["size": Backup.bytes(r["actual"]["bytes"].double), "files": String(r["actual"]["files"].intValue)]), in: view.window)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func removeTarget(_ tg: JSON, used: Bool) {
        Task {
            guard await Dialogs.confirm(tr("common.delete"), message: tr("backup.targets.deleteConfirm", ["name": tg["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(tab.server, base + "/targets/\(tg["id"].str)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func openTarget(_ tg: JSON?) {
        guard let w = view.window else { return }
        TargetEditorSheet(server: tab.server, workspace: ws, target: tg, kinds: kinds) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 640, height: 560))
    }

    // MARK: 还原记录

    private func renderRestores() {
        if restores.isEmpty { emptyState(tr("backup.restores.empty")); return }
        var rows: [NSView] = []
        for r in restores {
            let st = r["status"].str
            let map = (r["database_map"].object?.pairs ?? []).map { $0.0 == $0.1.str ? $0.0 : "\($0.0) → \($0.1.str)" }.joined(separator: ", ")
            var t2 = Format.time(r["started_at"].double) + " · " + Backup.methodLabel(r["method"].str)
            if let f = r["finished_at"].double, let s = r["started_at"].double { t2 += " · " + Backup.duration(f - s) }
            var main: [NSView] = [NSTextField.label("→ " + r["connection_name"].str + (map.isEmpty ? "" : " · " + map), font: Theme.font),
                                  NSTextField.label(t2, font: Theme.smallFont, color: .secondaryLabelColor)]
            if let live = Backup.live[r["id"].str], !live["done"].boolValue {
                let pv = BackupProgressView()
                pv.set(live)
                pv.widthAnchor.constraint(equalToConstant: 360).isActive = true
                main.append(pv)
            }
            if !r["error"].str.isEmpty { main.append(NSTextField.label(r["error"].str, font: Theme.smallFont, color: Palette.color("danger"))) }
            var acts: [NSView] = [spacer()]
            if st == "running" {
                let c = Button(title: tr("backup.cancel")) { [weak self] in
                    guard let self else { return }
                    Task { _ = try? await API.post(self.tab.server, self.base + "/tasks/\(r["id"].str)/cancel") }
                }
                c.controlSize = .small
                acts.append(c)
            }
            if !r["run_id"].str.isEmpty {
                let b = Button(title: tr("backup.restores.from")) { [weak self] in self?.openRun(r["run_id"].str) }
                b.controlSize = .small
                acts.append(b)
            }
            rows.append(hstack([badge(tr("backup.status." + st), Backup.statusColor(st)), vstack(main, spacing: 2, align: .leading)] + acts, spacing: 10))
        }
        let list = vstack(rows, spacing: 10, align: .leading)
        for r in rows { r.translatesAutoresizingMaskIntoConstraints = false; r.widthAnchor.constraint(equalTo: list.widthAnchor).isActive = true }
        add(card(list))
        if !restoresCursor.isEmpty {
            let more = Button(title: tr("backup.runs.loadMore")) { [weak self] in Task { await self?.loadRestores(reset: false) } }
            more.controlSize = .small
            add(more, full: false)
        }
    }
}

/// 可点的一行（悬停高亮）
final class ClickRow: NSView {
    private let onClick: () -> Void
    private var hover = false { didSet { needsDisplay = true } }

    init(_ content: NSView, onClick: @escaping () -> Void) {
        self.onClick = onClick
        super.init(frame: .zero)
        pin(content, insets: NSEdgeInsets(top: 7, left: 6, bottom: 7, right: 6))
    }
    required init?(coder: NSCoder) { fatalError() }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }
    override func mouseEntered(with event: NSEvent) { hover = true }
    override func mouseExited(with event: NSEvent) { hover = false }
    override func mouseUp(with event: NSEvent) { if bounds.contains(convert(event.locationInWindow, from: nil)) { onClick() } }
    override func draw(_ dirtyRect: NSRect) {
        guard hover else { return }
        NSColor.labelColor.withAlphaComponent(0.05).setFill()
        NSBezierPath(roundedRect: bounds, xRadius: 6, yRadius: 6).fill()
    }
}
