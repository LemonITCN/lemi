import AppKit

/// 健康检查（docs/desktop.md §9.3，网页版 modules/health）：活动栏「健康检查」列出当前空间每个连接的状态与延迟，
/// 选中后在标签里看色块时间线、延迟曲线（核心 render.chart 原生绘制）、可用率、检查设置与最近的检查；
/// 对象树连接的右键菜单也能打开。实时消息 health 到达时列表、记录随之更新。
enum Health {
    static func register() {
        TabRegistry.register("health", icon: "pulse") { HealthTab(tab: $0) }
        ActivityRegistry.register(ActivityItem(id: "health", icon: "pulse", label: "health.title", order: 41, panel: { HealthPanel() }))
        Sidebar.connMenuExtras.append { c, conn in
            [menuItem(tr("health.tree"), icon: "pulse") { Health.open(c.sid, c.ws, connId: conn.id, name: conn.name) }]
        }
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, connId: String, name: String) -> WorkspaceTab {
        TabManager.shared.open(kind: "health", server: server, workspace: ws, connectionId: connId, params: [:],
                               title: tr("health.title") + " · " + name, key: "health:\(server):\(ws):\(connId)")
    }

    static func statusOf(_ it: JSON) -> String { it["enabled"].boolValue ? (it["status"].string ?? "unknown") : "disabled" }

    static func color(_ status: String) -> NSColor {
        switch status {
        case "up": return Palette.color("health.up")
        case "down": return Palette.color("health.down")
        case "partial": return Palette.color("health.partial")
        default: return Palette.color("health.none")
        }
    }

    static func pct(_ v: Double?) -> String { v.map { String(format: "%.2f%%", floor($0 * 10000) / 100) } ?? "—" }
    static func ms(_ v: Double?) -> String { v.map { "\(Int($0)) ms" } ?? "—" }

    static func role(_ server: String, _ ws: String, _ r: String) -> Bool {
        guard let s = Store.shared.server(server), let w = s.workspace(ws) else { return false }
        return w.atLeast(r, isInstanceAdmin: s.user["is_admin"].boolValue)
    }
}

// MARK: - 侧栏：连接状态列表

final class HealthPanel: NSViewController, NSTableViewDataSource, NSTableViewDelegate {
    private let table = NSTableView()
    private let empty = NSTextField.secondary("")
    private let wsLabel = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private var items: [JSON] = []
    private var ctx: (server: String, ws: String)?

    override func loadView() {
        let root = NSView()
        let title = NSTextField.label(tr("health.title"), font: .systemFont(ofSize: Theme.s(11), weight: .semibold), color: .secondaryLabelColor)
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.load() }
        let head = hstack([title, wsLabel, InfoButton(tr("health.intro")), spacer(), refresh], spacing: 4)
        let col = NSTableColumn(identifier: .init("h"))
        col.resizingMask = .autoresizingMask
        table.addTableColumn(col)
        table.headerView = nil
        table.rowHeight = Theme.s(40)
        table.style = .sourceList
        table.rowSizeStyle = .custom
        table.dataSource = self
        table.delegate = self
        table.target = self
        table.action = #selector(clicked)
        table.setAccessibilityLabel(tr("health.title"))
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        scroll.autohidesScrollers = true
        let v = vstack([padded(head, NSEdgeInsets(top: 6, left: 10, bottom: 2, right: 6)), scroll], spacing: 4)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        root.addSubview(empty)
        empty.translatesAutoresizingMaskIntoConstraints = false
        empty.centerXAnchor.constraint(equalTo: root.centerXAnchor).isActive = true
        empty.centerYAnchor.constraint(equalTo: root.centerYAnchor).isActive = true
        view = root
        Store.shared.contextChanged.on(self) { [weak self] in
            let c = Reports.currentContext()
            if c?.server != self?.ctx?.server || c?.ws != self?.ctx?.ws { self?.load() }
        }
        Store.shared.serverEvent.on(self) { [weak self] (sid, t, d) in
            guard t == "health", let self, sid == self.ctx?.server, let i = self.items.firstIndex(where: { $0["connection_id"].str == d["connection_id"].str }) else { return }
            var it = self.items[i]
            it["status"] = d["status"]
            it["fails"] = d["fails"]
            it["last_check_at"] = d["at"]
            if d["ok"].boolValue { it["last_latency_ms"] = d["latency_ms"]; it["last_error"] = "" } else { it["last_error"] = d["error"] }
            self.items[i] = it
            self.table.reloadData(forRowIndexes: [i], columnIndexes: [0])
        }
        TabManager.shared.activeChanged.on(self) { [weak self] in self?.table.reloadData() }
        load()
    }

    override func viewDidLayout() {
        super.viewDidLayout()
        table.sizeLastColumnToFit()
    }

    func load() {
        ctx = Reports.currentContext()
        guard let c = ctx else { items = []; table.reloadData(); return }
        wsLabel.stringValue = Store.shared.server(c.server)?.workspace(c.ws)?.name ?? ""
        Task { @MainActor [weak self] in
            do {
                let r = try await API.get(c.server, "/workspaces/\(c.ws)/health")
                self?.items = r["connections"].arrayValue
            } catch {
                self?.items = []
                Toast.error(error, in: self?.view.window)
            }
            self?.table.reloadData()
            self?.empty.stringValue = tr("health.empty")
            self?.empty.isHidden = !(self?.items.isEmpty ?? true)
        }
    }

    @objc private func clicked() {
        let r = table.clickedRow
        guard r >= 0, r < items.count, let c = ctx else { return }
        Health.open(c.server, c.ws, connId: items[r]["connection_id"].str, name: items[r]["name"].str)
    }

    func numberOfRows(in tableView: NSTableView) -> Int { items.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let it = items[row]
        let cell = (tableView.makeView(withIdentifier: .init("HC"), owner: nil) as? HealthRow) ?? HealthRow()
        cell.identifier = .init("HC")
        let st = Health.statusOf(it)
        var sub = tr("health.status." + st)
        if it["enabled"].boolValue, let at = it["last_check_at"].double {
            if st == "up", let l = it["last_latency_ms"].double { sub += " · \(Int(l)) ms" }
            sub += " · " + Format.relative(at)
        }
        let active = TabManager.shared.active.map { $0.kind == "health" && $0.connectionId == it["connection_id"].str } ?? false
        cell.set(name: it["name"].str, sub: sub, color: Health.color(st), active: active)
        return cell
    }
}

private final class HealthRow: NSTableCellView {
    private let dot = Dot(color: .clear, size: 8)
    private let name = NSTextField.label("", font: Theme.font)
    private let sub = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)

    init() {
        super.init(frame: .zero)
        dot.translatesAutoresizingMaskIntoConstraints = true
        for v in [dot, name, sub] as [NSView] { addSubview(v) }
        textField = name
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(name n: String, sub s: String, color: NSColor, active: Bool) {
        dot.color = color
        name.stringValue = n
        name.font = active ? Theme.boldFont : Theme.font
        sub.stringValue = s
        toolTip = n
        needsLayout = true
    }

    override func layout() {
        super.layout()
        let h = bounds.height, w = bounds.width
        dot.frame = NSRect(x: 4, y: floor((h - 8) / 2), width: 8, height: 8)
        let ns = name.intrinsicContentSize, ss = sub.intrinsicContentSize
        let top = floor((h - ns.height - ss.height) / 2)
        // y 向上：名称在上
        name.frame = name.frame(forAlignmentRect: NSRect(x: 20, y: top + ss.height, width: max(0, w - 26), height: ns.height))
        sub.frame = sub.frame(forAlignmentRect: NSRect(x: 20, y: top, width: max(0, w - 26), height: ss.height))
    }
}

// MARK: - 标签：一个连接的详情

final class HealthTab: TabController {
    private let doc = FlippedView()
    private let scroll = NSScrollView()
    private let stack = NSStackView()
    private var item: JSON = .null
    private var timeline: JSON = .null
    private var checks: [JSON] = []
    private var cursor = 0
    private var config: JSON = .null
    private var custom = false
    private var range = "day"
    private var onlyFailed = false
    private let refreshTimeline = Debouncer(ms: 1500)
    private let latency = SceneView(fit: .natural)

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = Theme.s(18)
        stack.edgeInsets = NSEdgeInsets(top: 24, left: 32, bottom: 48, right: 32)
        doc.addSubview(stack)
        stack.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            stack.topAnchor.constraint(equalTo: doc.topAnchor), stack.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
            stack.widthAnchor.constraint(lessThanOrEqualToConstant: 980), stack.bottomAnchor.constraint(lessThanOrEqualTo: doc.bottomAnchor),
        ])
        let w = stack.trailingAnchor.constraint(equalTo: doc.trailingAnchor)
        w.priority = .init(700)
        w.isActive = true
        scroll.documentView = doc
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        doc.translatesAutoresizingMaskIntoConstraints = false
        root.pin(scroll)
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: scroll.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: scroll.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: scroll.contentView.topAnchor)])
        view = root
        Store.shared.serverEvent.on(self) { [weak self] (sid, t, d) in
            guard t == "health", let self, sid == self.tab.server, d["connection_id"].str == self.tab.connectionId else { return }
            self.item["status"] = d["status"]
            self.item["last_check_at"] = d["at"]
            if d["ok"].boolValue { self.item["last_latency_ms"] = d["latency_ms"]; self.item["last_error"] = "" } else { self.item["last_error"] = d["error"] }
            let c: JSON = ["id": d["at"], "at": d["at"], "ok": d["ok"], "latency_ms": d["latency_ms"], "error": d["error"], "status": d["status"], "manual": d["manual"]]
            self.checks = Array(([c] + self.checks).prefix(200))
            self.rebuild()
            self.refreshTimeline.call { [weak self] in Task { await self?.loadTimeline() } }
        }
        Theme.changed.on(self) { [weak self] in Task { await self?.renderLatency() } }
        Task { await loadAll() }
    }

    private var base: String { "/workspaces/\(tab.workspace)/health/\(tab.connectionId)" }

    private func loadAll() async {
        await loadItem()
        await loadTimeline()
        await loadChecks(reset: true)
        if let r = try? await API.get(tab.server, base + "/config") {
            config = r["config"]
            custom = r["custom"].boolValue
        }
        rebuild()
    }

    private func loadItem() async {
        if let r = try? await API.get(tab.server, "/workspaces/\(tab.workspace)/health") {
            item = r["connections"].arrayValue.first { $0["connection_id"].str == tab.connectionId } ?? .null
            if !item.isNull { tab.title = tr("health.title") + " · " + item["name"].str }
        }
    }

    private func loadTimeline() async {
        let tz = TimeZone.current.identifier
        do { timeline = try await API.get(tab.server, base + "/timeline", ["range": range, "tz": tz]) } catch { timeline = .null; Toast.error(error, in: view.window) }
        rebuild()
        await renderLatency()
    }

    private func loadChecks(reset: Bool) async {
        var q = ["limit": "30"]
        if onlyFailed { q["failed"] = "1" }
        if !reset && cursor > 0 { q["cursor"] = String(cursor) }
        if let r = try? await API.get(tab.server, base + "/checks", q) {
            checks = reset ? r["checks"].arrayValue : checks + r["checks"].arrayValue
            cursor = r["next_cursor"].intValue
        }
        rebuild()
    }

    /// 延迟曲线：两条线（平均、P95），横轴用本地时间的类目标签（核心的时间轴按 UTC 显示）
    private func renderLatency() async {
        let buckets = timeline["buckets"].arrayValue
        guard !buckets.isEmpty else { latency.scene = nil; return }
        let hourly = timeline["step"].str == "hour"
        let f = DateFormatter()
        f.dateFormat = hourly ? "HH:mm" : "MM-dd"
        let labels = buckets.map { JSON(f.string(from: Date(timeIntervalSince1970: ($0["start"].double ?? 0) / 1000))) }
        let dark = view.effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        let c1 = dark ? "#3987e5" : "#2a78d6", c2 = dark ? "#d95926" : "#eb6834"
        // 数据点很少时画出拐点，否则单个点看不见
        let few = buckets.filter { !$0["avg_latency_ms"].isNull }.count < 3
        func series(_ name: String, _ key: String, _ color: String) -> JSON {
            ["type": "line", "name": JSON(name), "showSymbol": JSON(few), "symbolSize": 6, "connectNulls": false, "smooth": true,
             "itemStyle": ["color": JSON(color)], "lineStyle": ["color": JSON(color), "width": 2],
             "data": .array(buckets.map { $0[key].isNull ? .null : $0[key] })]
        }
        let option: JSON = [
            "tooltip": ["trigger": "axis"], "legend": ["top": 0], "grid": ["left": 48, "right": 16, "top": 30, "bottom": 28],
            "xAxis": ["type": "category", "data": .array(labels), "boundaryGap": false],
            "yAxis": ["type": "value", "axisLabel": ["formatter": "{value} ms"]],
            "series": [series(tr("health.avgLatency"), "avg_latency_ms", c1), series(tr("health.p95"), "p95_latency_ms", c2)],
        ]
        let width = max(320, min(916, scroll.contentSize.width - 64))
        if let r = try? await Core.shared.call("render.chart", ["chart": ["kind": "echarts", "option": option], "width": JSON(Double(width)), "height": 220,
                                                                 "theme": JSON(dark ? "dark" : "light")]) {
            latency.scene = Scene(r["scene"])
            latency.frame = NSRect(x: 0, y: 0, width: width, height: 220)
            latency.invalidateIntrinsicContentSize()
        }
    }

    // MARK: 排版

    private func h3(_ s: String) -> NSTextField { NSTextField.label(s, font: .systemFont(ofSize: Theme.s(14), weight: .semibold)) }

    private func rebuild() {
        stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard !item.isNull else {
            stack.addArrangedSubview(NSTextField.secondary(tr("common.loading")))
            return
        }
        let st = Health.statusOf(item)
        // 标题行
        let dot = Dot(color: Health.color(st), size: 10)
        let name = NSTextField.label(item["name"].str, font: .systemFont(ofSize: Theme.s(18), weight: .semibold))
        let badge = Badge(tr("health.status." + st), color: st == "up" ? Palette.color("success") : (st == "down" ? Palette.color("danger") : .secondaryLabelColor))
        var head: [NSView] = [dot, name, badge, spacer()]
        if Health.role(tab.server, tab.workspace, "member") {
            let check = Button(title: tr("health.checkNow")) { [weak self] in self?.checkNow() }
            check.image = Icons.image("pulse", size: Theme.s(13))
            check.imagePosition = .imageLeading
            head.append(check)
        }
        let headRow = hstack(head, spacing: 8)
        stack.addArrangedSubview(headRow)
        headRow.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -64).isActive = true
        // 事实
        var facts: [NSView] = []
        if let at = item["last_check_at"].double {
            facts.append(NSTextField.secondary(tr("health.lastCheck", ["t": Format.relative(at)])))
            if st == "up" { facts.append(NSTextField.secondary(tr("health.latency") + " " + Health.ms(item["last_latency_ms"].double))) }
        } else {
            facts.append(NSTextField.secondary(tr("health.never")))
        }
        if !item["last_error"].str.isEmpty {
            let e = NSTextField.label(item["last_error"].str, font: Theme.smallFont, color: Palette.color("danger"))
            e.toolTip = item["last_error"].str
            facts.append(e)
        }
        stack.addArrangedSubview(hstack(facts, spacing: 16))
        // 时间线
        let seg = SegmentBar(items: ["day", "7d", "30d"].map { tr("health.range." + $0) }, selected: ["day", "7d", "30d"].firstIndex(of: range) ?? 0)
        seg.onChange = { [weak self] i in
            self?.range = ["day", "7d", "30d"][i]
            Task { await self?.loadTimeline() }
        }
        let tlHead = hstack([h3(tr("health.timeline")), spacer(), seg], spacing: 8)
        stack.addArrangedSubview(tlHead)
        tlHead.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -64).isActive = true
        if timeline.isObject {
            let sm = timeline["summary"]
            let cells: [(String, String, Bool)] = [
                (tr("health.uptime"), Health.pct(sm["uptime"].double), false), (tr("health.checks"), sm["checks"].str, false),
                (tr("health.failures"), sm["failures"].str, sm["failures"].intValue > 0), (tr("health.avgLatency"), Health.ms(sm["avg_latency_ms"].double), false),
                (tr("health.p95"), Health.ms(sm["p95_latency_ms"].double), false),
            ]
            stack.addArrangedSubview(hstack(cells.map { (k, v, bad) in
                vstack([NSTextField.label(k, font: Theme.smallFont, color: .secondaryLabelColor),
                        NSTextField.label(v, font: .monospacedDigitSystemFont(ofSize: Theme.s(16), weight: .semibold), color: bad ? Palette.color("danger") : .labelColor)],
                       spacing: 2, align: .leading)
            }, spacing: 32))
            let tv = HealthTimelineView(buckets: timeline["buckets"].arrayValue, hourly: timeline["step"].str == "hour")
            stack.addArrangedSubview(tv)
            tv.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -64).isActive = true
            let legend = hstack(["up", "partial", "down", "none"].map { k in
                hstack([Dot(color: Health.color(k), size: 9), NSTextField.label(tr("health.bucket." + k), font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 5)
            }, spacing: 16)
            stack.addArrangedSubview(legend)
            stack.addArrangedSubview(h3(tr("health.latencyChart")))
            stack.addArrangedSubview(latency)
        } else {
            stack.addArrangedSubview(NSTextField.secondary(tr("health.noData")))
        }
        // 设置
        if config.isObject { stack.addArrangedSubview(configBlock()) }
        // 最近的检查
        let only = NSButton(checkboxWithTitle: tr("health.onlyFailed"), target: self, action: #selector(toggleFailed(_:)))
        only.state = onlyFailed ? .on : .off
        let rh = hstack([h3(tr("health.recent")), spacer(), only], spacing: 8)
        stack.addArrangedSubview(rh)
        rh.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -64).isActive = true
        if checks.isEmpty {
            stack.addArrangedSubview(NSTextField.secondary(tr("health.noData")))
        } else {
            let list = vstack(checks.map { c in
                var parts: [NSView] = [Dot(color: Health.color(c["ok"].boolValue ? "up" : "down"), size: 8),
                                       NSTextField.label(Format.time(c["at"].double), font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .secondaryLabelColor),
                                       NSTextField.label(c["ok"].boolValue ? Health.ms(c["latency_ms"].double) : tr("health.fail"), font: Theme.smallFont)]
                if c["manual"].boolValue { parts.append(Badge(tr("health.manual"))) }
                if !c["error"].str.isEmpty {
                    let e = NSTextField.label(c["error"].str, font: Theme.smallFont, color: Palette.color("danger"))
                    e.toolTip = c["error"].str
                    parts.append(e)
                }
                return hstack(parts, spacing: 10)
            }, spacing: 6, align: .leading)
            stack.addArrangedSubview(list)
            if cursor > 0 {
                let more = Button(title: tr("health.loadMore")) { [weak self] in Task { await self?.loadChecks(reset: false) } }
                more.controlSize = .small
                stack.addArrangedSubview(more)
            }
        }
    }

    private func configBlock() -> NSView {
        let admin = Health.role(tab.server, tab.workspace, "admin")
        var c = config
        let enabled = NSButton(checkboxWithTitle: tr("health.enabled"), target: nil, action: nil)
        enabled.state = c["enabled"].boolValue ? .on : .off
        func num(_ k: String) -> NSTextField {
            let f = NSTextField.input(c[k].str)
            f.widthAnchor.constraint(equalToConstant: 100).isActive = true
            f.isEnabled = admin
            return f
        }
        let interval = num("interval_sec"), timeout = num("timeout_sec"), threshold = num("fail_threshold")
        let channels = ChannelPickerButton(server: tab.server, workspace: tab.workspace, selected: c["channels"].stringArray)
        channels.isEnabled = admin
        enabled.isEnabled = admin
        func label(_ s: String, _ help: String? = nil) -> NSView {
            var v: [NSView] = [NSTextField.label(s + "：", font: Theme.font)]
            if let help { v.append(InfoButton(help)) }
            return hstack(v, spacing: 2)
        }
        let g = NSGridView(views: [[NSView(), enabled], [label(tr("health.interval"), tr("health.intervalHelp")), interval],
                                   [label(tr("health.timeout"), tr("health.timeoutHelp")), timeout], [label(tr("health.threshold")), threshold],
                                   [label(tr("health.channels")), channels]])
        g.rowSpacing = 8
        g.column(at: 0).xPlacement = .trailing
        g.yPlacement = .center
        var rows: [NSView] = [h3(tr("health.config"))]
        if !custom { rows.append(NSTextField.wrapping(tr("health.defaultHint"), font: Theme.smallFont, color: .secondaryLabelColor, width: 600)) }
        rows.append(g)
        if admin {
            let save = Button(title: tr("common.save"), primary: false) { [weak self] in
                guard let self else { return }
                c["enabled"] = JSON(enabled.state == .on)
                c["interval_sec"] = JSON(Int(interval.stringValue) ?? 60)
                c["timeout_sec"] = JSON(Int(timeout.stringValue) ?? 10)
                c["fail_threshold"] = JSON(Int(threshold.stringValue) ?? 3)
                c["channels"] = JSON(channels.selected)
                self.saveConfig(c)
            }
            save.controlSize = .small
            rows.append(save)
        }
        return vstack(rows, spacing: 10, align: .leading)
    }

    @objc private func toggleFailed(_ b: NSButton) {
        onlyFailed = b.state == .on
        Task { await loadChecks(reset: true) }
    }

    private func checkNow() {
        Task {
            do {
                _ = try await API.post(tab.server, base + "/check")
                await loadItem()
                await loadChecks(reset: true)
                await loadTimeline()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func saveConfig(_ c: JSON) {
        Task {
            do {
                _ = try await API.put(tab.server, base + "/config", ["enabled": c["enabled"], "interval_sec": c["interval_sec"], "timeout_sec": c["timeout_sec"],
                                                                      "fail_threshold": c["fail_threshold"], "channels": c["channels"]])
                Toast.success(tr("common.saved"), in: view.window)
                config = c
                custom = true
                await loadItem()
                rebuild()
                await Store.shared.loadHealth(tab.server, tab.workspace)
            } catch { Toast.error(error, in: view.window) }
        }
    }
}

/// 色块时间线：每个时间段一块（全部成功 / 部分失败 / 全部失败 / 没有检查），悬停显示该段的可用率、次数、延迟。
final class HealthTimelineView: NSView, NSViewToolTipOwner {
    private let buckets: [JSON]
    private let hourly: Bool
    private var rects: [NSRect] = []

    init(buckets: [JSON], hourly: Bool) {
        self.buckets = buckets
        self.hourly = hourly
        super.init(frame: .zero)
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: Theme.s(52)).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    override var isFlipped: Bool { true }

    private func when(_ ms: Double?) -> String {
        let f = DateFormatter()
        f.dateFormat = hourly ? "MM-dd HH:mm" : "yyyy-MM-dd"
        return f.string(from: Date(timeIntervalSince1970: (ms ?? 0) / 1000))
    }

    override func layout() {
        super.layout()
        rects = []
        removeAllToolTips()
        guard !buckets.isEmpty else { return }
        let gap: CGFloat = buckets.count > 24 ? 2 : 3
        let w = (bounds.width - gap * CGFloat(buckets.count - 1)) / CGFloat(buckets.count)
        for (i, b) in buckets.enumerated() {
            let r = NSRect(x: CGFloat(i) * (w + gap), y: 0, width: max(1, w), height: Theme.s(30))
            rects.append(r)
            addToolTip(r, owner: self, userData: nil)
            _ = b
        }
    }

    func view(_ view: NSView, stringForToolTip tag: NSView.ToolTipTag, point: NSPoint, userData data: UnsafeMutableRawPointer?) -> String {
        guard let i = rects.firstIndex(where: { $0.contains(point) }) else { return "" }
        let b = buckets[i]
        let w = when(b["start"].double)
        if b["checks"].intValue == 0 { return w + " · " + tr("health.bucket.none") }
        return "\(w) · \(tr("health.uptime")) \(Health.pct(b["uptime"].double)) · \(b["checks"].intValue) / \(b["failures"].intValue) · \(Health.ms(b["avg_latency_ms"].double))"
    }

    override func draw(_ dirtyRect: NSRect) {
        for (i, r) in rects.enumerated() where i < buckets.count {
            Health.color(buckets[i]["status"].string ?? "none").setFill()
            NSBezierPath(roundedRect: r, xRadius: 2, yRadius: 2).fill()
        }
        guard let first = buckets.first, let last = buckets.last else { return }
        let attrs: [NSAttributedString.Key: Any] = [.font: Theme.smallFont, .foregroundColor: NSColor.tertiaryLabelColor]
        let l = hourly ? "00:00" : String(when(first["start"].double).dropFirst(5))
        let r = hourly ? "23:00" : String(when(last["start"].double).dropFirst(5))
        (l as NSString).draw(at: NSPoint(x: 0, y: Theme.s(34)), withAttributes: attrs)
        let rs = (r as NSString).size(withAttributes: attrs)
        (r as NSString).draw(at: NSPoint(x: bounds.width - rs.width, y: Theme.s(34)), withAttributes: attrs)
    }
}
