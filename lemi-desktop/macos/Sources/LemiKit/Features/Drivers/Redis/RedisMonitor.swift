import AppKit

// 通用监控页里换成 Redis 专用面板的两个分区（DriverUI.monitorPanels，docs/drivers/redis.md §11）：大键分析、慢日志。
// 面板自己取数：放进窗口后取第一次；所在标签切走（视图被隐藏）时停止轮询，切回来时刷新。

/// 进度条（自己画，离屏取图也完整）
final class RedisProgressBar: NSView {
    var value: Double = 0 { didSet { needsDisplay = true } }
    var tint: NSColor = Palette.color("accent") { didSet { needsDisplay = true } }
    override init(frame: NSRect) {
        super.init(frame: frame)
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: 6).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }
    override func draw(_ dirtyRect: NSRect) {
        let r = bounds
        NSColor.labelColor.withAlphaComponent(0.1).setFill()
        NSBezierPath(roundedRect: r, xRadius: r.height / 2, yRadius: r.height / 2).fill()
        let w = r.width * CGFloat(min(1, max(0, value)))
        guard w > 0 else { return }
        tint.setFill()
        NSBezierPath(roundedRect: NSRect(x: 0, y: 0, width: max(w, r.height), height: r.height), xRadius: r.height / 2, yRadius: r.height / 2).fill()
    }
}

/// 面板的公共部分：可见性（在窗口里且没有被隐藏）与轮询
class RedisPanelBase: NSView {
    let ctx: MonitorPanelContext
    /// 自测：不取数
    var offline = false
    private var started = false

    init(ctx: MonitorPanelContext) {
        self.ctx = ctx
        super.init(frame: .zero)
    }
    required init?(coder: NSCoder) { fatalError() }

    var visible: Bool { window != nil && !isHiddenOrHasHiddenAncestor }
    var win: NSWindow? { window ?? ctx.window }

    /// 第一次显示
    func appeared() {}
    /// 被隐藏（标签切走、分区切走）
    func disappeared() {}
    /// 隐藏后又显示
    func reappeared() {}

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard !offline else { return }
        if window == nil { disappeared(); return }
        if !started {
            started = true
            appeared()
        }
    }
    override func viewDidHide() {
        super.viewDidHide()
        if !offline { disappeared() }
    }
    override func viewDidUnhide() {
        super.viewDidUnhide()
        if !offline, started, visible { reappeared() }
    }

    /// 竖排末尾的占位：别的伸缩部分（结果表、空状态）都不显示时由它吃掉多余的高度
    static func filler() -> NSView {
        let v = NSView()
        v.setContentHuggingPriority(.init(100), for: .vertical)
        v.setContentCompressionResistancePriority(.init(1), for: .vertical)
        return v
    }

    /// 带边框的圆角框
    static func card(_ content: NSView, inset: NSEdgeInsets = NSEdgeInsets(top: 1, left: 1, bottom: 1, right: 1)) -> ColorView {
        let c = ColorView(color: .textBackgroundColor)
        c.borderColor = .separatorColor
        c.cornerRadius = 8
        c.pin(content, insets: inset)
        return c
    }

    /// 标签 + 控件
    static func labeled(_ label: String, _ control: NSView, info: String? = nil) -> NSStackView {
        var v: [NSView] = [NSTextField.label(label, font: Theme.font(12), color: .secondaryLabelColor)]
        if let info { v.append(InfoButton(info)) }
        v.append(control)
        return hstack(v, spacing: 5)
    }
}

// MARK: - 大键分析

/// 大键分析（同网页版 BigKeysPanel.vue）：服务端后台 SCAN + MEMORY USAGE，可取消。选范围与参数、开始 / 取消，运行中每 1.5 秒取一次进度；
/// 结果按内存降序，点键名打开键视图；按类型汇总。
final class RedisBigKeysPanel: RedisPanelBase, NSTableViewDataSource, NSTableViewDelegate {
    /// 同一连接在这次运行里选过的参数（切换分区后面板重建时保留）
    private static var remembered: [String: JSON] = [:]

    private var data: JSON = .null
    private var loadError = ""
    private var busy = false
    private var dbs: [String] = []
    private var poll: Task<Void, Never>?
    private var rows: [JSON] = []
    private var hasNode = false

    private let dbPopup = NSPopUpButton()
    private let dbField = RedisViews.monoField("0", width: 56)
    private let typePopup = NSPopUpButton()
    private let patternField = RedisViews.monoField("", placeholder: "*")
    private let topField = RedisViews.monoField("100", width: 64)
    private let samplesField = RedisViews.monoField("5", width: 52)
    private let goBtn = Button(title: tr("redis.bigkeys.start"), primary: true)
    private let errorBox = NSStackView()
    private let stateLabel = NSTextField.label("", font: Theme.boldFont)
    private let progress = RedisProgressBar()
    private let scannedLabel = NSTextField.label("", font: .monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular), color: .secondaryLabelColor)
    private let metaLabel = NSTextField.label("", font: Theme.font(12), color: .tertiaryLabelColor)
    private let progressRow = NSStackView()
    private let typesBox = NSStackView()
    private let table = NSTableView()
    private let tableScroll = NSScrollView()
    private lazy var tableCard = RedisPanelBase.card(tableScroll)
    private let emptyBox = NSView()
    private let content = NSStackView()

    private static let types = ["", "string", "hash", "list", "set", "zset", "stream", "ReJSON-RL"]

    override init(ctx: MonitorPanelContext) {
        super.init(ctx: ctx)
        let mem = Self.remembered[ctx.conn.id] ?? [:]
        dbField.stringValue = mem["db"].string ?? "0"
        patternField.stringValue = mem["pattern"].str
        topField.stringValue = mem["top"].string ?? "100"
        samplesField.stringValue = mem["samples"].string ?? "5"
        for t in Self.types {
            typePopup.addItem(withTitle: t.isEmpty ? tr("redis.bigkeys.allTypes") : t)
            typePopup.lastItem?.representedObject = t
        }
        if let i = Self.types.firstIndex(of: mem["type"].str) { typePopup.selectItem(at: i) }
        for p in [dbPopup, typePopup] { p.controlSize = .regular; p.font = Theme.font }
        dbPopup.isHidden = true
        patternField.setContentHuggingPriority(.init(1), for: .horizontal)
        patternField.widthAnchor.constraint(greaterThanOrEqualToConstant: 120).isActive = true
        goBtn.handler = { [weak self] in
            guard let self else { return }
            Task { await self.call(self.running ? "cancel" : "start") }
        }
        for f in [patternField, topField, samplesField, dbField] {
            f.target = self
            f.action = #selector(startFromField)
        }
        let opts = hstack([RedisPanelBase.labeled(tr("redis.bigkeys.db"), hstack([dbPopup, dbField], spacing: 0)),
                           RedisPanelBase.labeled(tr("redis.bigkeys.type"), typePopup),
                           RedisPanelBase.labeled(tr("redis.bigkeys.pattern"), patternField),
                           RedisPanelBase.labeled(tr("redis.bigkeys.top"), topField),
                           RedisPanelBase.labeled(tr("redis.bigkeys.samples"), samplesField, info: tr("redis.bigkeys.samplesHelp")),
                           goBtn], spacing: 16)
        (opts.arrangedSubviews[2] as? NSStackView)?.setHuggingPriority(.init(1), for: .horizontal)

        // 进度：状态、进度条、已扫描、库与开始时间、刷新
        progress.widthAnchor.constraint(equalToConstant: 200).isActive = true
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh"), size: 15) { [weak self] in Task { await self?.call("") } }
        progressRow.orientation = .horizontal
        progressRow.spacing = 10
        for v in [stateLabel, progress, scannedLabel, metaLabel, spacer(), refresh] { progressRow.addArrangedSubview(v) }
        errorBox.orientation = .vertical
        errorBox.alignment = .leading
        errorBox.spacing = 6
        typesBox.orientation = .vertical
        typesBox.alignment = .leading

        // 结果表
        let cols: [(String, String, CGFloat, Bool)] = [("#", "#", 44, true), ("key", tr("redis.bigkeys.key"), 360, false), ("type", tr("redis.bigkeys.type"), 96, false),
                                                       ("bytes", tr("redis.bigkeys.bytes"), 100, true), ("length", tr("redis.bigkeys.length"), 100, true),
                                                       ("ttl", "TTL", 90, true), ("node", tr("redis.bigkeys.node"), 160, false)]
        for (id, title, w, right) in cols {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = Theme.s(w)
            c.minWidth = 36
            c.headerCell.alignment = right ? .right : .left
            // 多出来的宽度给键名列
            c.resizingMask = id == "key" ? [.autoresizingMask, .userResizingMask] : .userResizingMask
            table.addTableColumn(c)
        }
        table.style = .plain
        table.usesAlternatingRowBackgroundColors = true
        table.rowSizeStyle = .custom
        table.rowHeight = Theme.s(24)
        table.intercellSpacing = NSSize(width: 10, height: 0)
        table.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        table.allowsMultipleSelection = false
        table.dataSource = self
        table.delegate = self
        table.target = self
        table.action = #selector(clicked)
        table.doubleAction = #selector(doubleClicked)
        table.menu = NSMenu()
        table.menu?.delegate = self
        tableScroll.documentView = table
        tableScroll.hasVerticalScroller = true
        tableScroll.hasHorizontalScroller = true
        tableScroll.autohidesScrollers = true
        tableScroll.borderType = .noBorder
        tableScroll.drawsBackground = false

        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 12
        for v in [opts, errorBox, progressRow, typesBox, tableCard, emptyBox] { content.addArrangedSubview(v) }
        for v in [opts, errorBox, progressRow, typesBox, tableCard, emptyBox] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            v.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        }
        tableCard.setContentHuggingPriority(.init(1), for: .vertical)
        tableCard.heightAnchor.constraint(greaterThanOrEqualToConstant: 160).isActive = true
        emptyBox.setContentHuggingPriority(.init(1), for: .vertical)
        emptyBox.heightAnchor.constraint(greaterThanOrEqualToConstant: 120).isActive = true
        // 结果表与空状态都不显示时（扫描刚开始、出错）由它占住下面的空白，上面几行不被拉开
        for v in [opts, errorBox, progressRow, typesBox] as [NSView] { v.setContentHuggingPriority(.defaultHigh, for: .vertical) }
        content.addArrangedSubview(RedisPanelBase.filler())
        pin(content)
        render()
    }
    required init?(coder: NSCoder) { fatalError() }

    private var values: JSON { data["values"] }
    private var state: String { values["state"].string.flatMap { $0.isEmpty ? nil : $0 } ?? "idle" }
    private var running: Bool { state == "running" }
    private var currentDB: String {
        if !dbPopup.isHidden, let d = dbPopup.selectedItem?.representedObject as? String { return d }
        let t = dbField.stringValue.trimmingCharacters(in: .whitespaces)
        return t.isEmpty ? "0" : t
    }
    private var currentType: String { (typePopup.selectedItem?.representedObject as? String) ?? "" }

    // MARK: 生命周期

    override func appeared() {
        Task {
            await call("")
            await loadDBs()
        }
    }
    override func disappeared() { poll?.cancel() }
    override func reappeared() { Task { await call("") } }

    /// 库清单（对象树根层的库节点）；取不到时只能手填
    private func loadDBs() async {
        guard let r = try? await API.get(ctx.server, "/connections/\(ctx.conn.id)/nav", ["path": "[]", "limit": "500"]) else { return }
        let list = r["nodes"].arrayValue.filter { $0["kind"].str == "database" }.map { $0["ref"]["db"].string ?? $0["name"].str }
        setDBs(list)
    }

    private func setDBs(_ list: [String]) {
        dbs = list
        guard !list.isEmpty else { return }
        let want = dbField.stringValue
        dbPopup.removeAllItems()
        for d in list {
            dbPopup.addItem(withTitle: RedisKit.dbLabel(d))
            dbPopup.lastItem?.representedObject = d
        }
        dbPopup.selectItem(at: list.firstIndex(of: want) ?? 0)
        dbPopup.isHidden = false
        dbField.isHidden = true
    }

    // MARK: 取数

    @objc private func startFromField() {
        guard !running else { return }
        Task { await call("start") }
    }

    private func remember() {
        Self.remembered[ctx.conn.id] = ["db": JSON(currentDB), "type": JSON(currentType), "pattern": JSON(patternField.stringValue),
                                        "top": JSON(topField.stringValue), "samples": JSON(samplesField.stringValue)]
    }

    /// op：start 开始、cancel 取消、空串取当前状态与结果
    private func call(_ op: String) async {
        // 只取消还在等待的下一次轮询；正在取数的那次不取消（取消会让请求以「已取消」失败）
        poll?.cancel()
        poll = nil
        var q: [String: String] = [:]
        if !op.isEmpty { q["op"] = op }
        if op == "start" {
            remember()
            q["db"] = currentDB
            q["limit"] = String(min(1000, max(1, Int(topField.stringValue.trimmingCharacters(in: .whitespaces)) ?? 100)))
            q["samples"] = String(min(1000, max(0, Int(samplesField.stringValue.trimmingCharacters(in: .whitespaces)) ?? 5)))
            if !currentType.isEmpty { q["type"] = currentType }
            let p = patternField.stringValue.trimmingCharacters(in: .whitespaces)
            if !p.isEmpty { q["pattern"] = p }
        }
        busy = !op.isEmpty
        updateControls()
        do {
            let r = try await API.get(ctx.server, "/connections/\(ctx.conn.id)/monitor/bigkeys", q)
            data = r["data"]
            loadError = ""
        } catch let e as CoreError where e.isCanceled {
            // 被取消的那次不算出错，保留上一次的结果
        } catch is CancellationError {
        } catch {
            loadError = errorText(error)
        }
        busy = false
        render()
        schedule()
    }

    /// 扫描进行中且面板在前台时每 1.5 秒取一次进度
    private func schedule() {
        poll?.cancel()
        poll = nil
        guard visible, running, !offline else { return }
        poll = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 1_500_000_000)
            guard !Task.isCancelled, let self else { return }
            // 开始取数前把自己从 poll 里拿掉：call 开头取消的是下一次等待中的轮询，不是这一次
            self.poll = nil
            await self.call("")
        }
    }

    /// 显示一次结果（自测直接调用）
    func show(data d: JSON, dbs list: [String] = []) {
        if !list.isEmpty { setDBs(list) }
        data = d
        loadError = ""
        render()
    }

    // MARK: 排版

    private func updateControls() {
        let r = running
        goBtn.title = r ? tr("redis.bigkeys.cancel") : (state == "idle" ? tr("redis.bigkeys.start") : tr("redis.bigkeys.rescan"))
        goBtn.image = Icons.image(r ? "stop" : "play", size: Theme.s(12))
        goBtn.imagePosition = .imageLeading
        goBtn.keyEquivalent = r ? "" : "\r"
        goBtn.isEnabled = !busy
        for c in [dbPopup, typePopup] as [NSControl] { c.isEnabled = !r }
        for f in [dbField, patternField, topField, samplesField] { f.isEnabled = !r }
    }

    private func render() {
        updateControls()
        errorBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for e in [loadError, values["error"].str] where !e.isEmpty {
            errorBox.addArrangedSubview(RedisViews.noteLine(e, icon: "error", color: Palette.color("danger"), width: 720))
        }
        errorBox.isHidden = errorBox.arrangedSubviews.isEmpty
        // 进度
        progressRow.isHidden = data.isNull
        stateLabel.stringValue = tr("redis.bigkeys.state." + state)
        stateLabel.textColor = running ? Palette.color("accent") : (["error", "canceled"].contains(state) ? Palette.color("warning") : (state == "done" ? Palette.color("success") : .secondaryLabelColor))
        let scanned = values["scanned"].double ?? 0, total = values["total"].double ?? 0
        let busyScan = state != "idle"
        progress.isHidden = !busyScan
        progress.value = state == "done" ? 1 : (total > 0 ? scanned / total : 0)
        progress.tint = state == "done" ? Palette.color("success") : Palette.color("accent")
        scannedLabel.isHidden = !busyScan
        scannedLabel.stringValue = tr("redis.bigkeys.scanned", ["n": Format.count(Int(scanned)), "total": total > 0 ? Format.count(Int(total)) : "—"])
        var meta: [String] = []
        if busyScan, !values["db"].str.isEmpty { meta.append(RedisKit.dbLabel(values["db"].str)) }
        if busyScan, let at = values["started_at"].double, at > 0 { meta.append(Format.time(at)) }
        metaLabel.stringValue = meta.joined(separator: " · ")
        renderTypes()
        // 结果
        rows = data["rows"].arrayValue
        hasNode = rows.contains { !$0["node"].str.isEmpty }
        table.tableColumns.first { $0.identifier.rawValue == "node" }?.isHidden = !hasNode
        table.reloadData()
        tableCard.isHidden = rows.isEmpty
        emptyBox.removeAllSubviews()
        emptyBox.isHidden = !rows.isEmpty || data.isNull || running
        if !emptyBox.isHidden {
            emptyBox.pin(RedisViews.state(icon: "chart", text: state == "idle" ? "" : tr("redis.bigkeys.empty")))
        }
    }

    /// 按类型汇总：{类型: {count, bytes}} 或 [{type, count, bytes}]，按内存再按个数降序
    private func renderTypes() {
        typesBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        var list: [(String, Int, Double)] = []
        if let raw = try? JSON.parse(values["by_type"].str) {
            if let a = raw.array {
                list = a.map { ($0["type"].str, $0["count"].intValue, $0["bytes"].double ?? 0) }
            } else if let o = raw.object {
                list = o.pairs.map { ($0.0, $0.1["count"].intValue, $0.1["bytes"].double ?? 0) }
            }
        }
        list.sort { $0.2 != $1.2 ? $0.2 > $1.2 : $0.1 > $1.1 }
        typesBox.isHidden = list.isEmpty
        guard !list.isEmpty else { return }
        var cells: [NSView] = []
        for (t, n, b) in list {
            let badge = Badge(t)
            let cnt = NSTextField.label(tr("redis.bigkeys.keysN", ["n": Format.count(n)]), font: .monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular))
            let mem = NSTextField.label(b > 0 ? Format.bytes(b) : "", font: .monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular), color: .tertiaryLabelColor)
            cells.append(hstack([badge, cnt, mem], spacing: 8))
        }
        let perRow = 4
        var gridRows: [[NSView]] = []
        for i in stride(from: 0, to: cells.count, by: perRow) {
            var r = Array(cells[i..<min(i + perRow, cells.count)])
            while r.count < perRow { r.append(NSGridCell.emptyContentView) }
            gridRows.append(r)
        }
        let g = NSGridView(views: gridRows)
        g.rowSpacing = 6
        g.columnSpacing = 24
        for i in 0..<perRow { g.column(at: i).width = Theme.s(200) }
        let title = NSTextField.label(tr("redis.bigkeys.byType"), font: Theme.font(12), color: .secondaryLabelColor)
        let inner = vstack([title, g], spacing: 8)
        let card = RedisPanelBase.card(inner, inset: NSEdgeInsets(top: 9, left: 12, bottom: 10, right: 12))
        typesBox.addArrangedSubview(card)
        card.translatesAutoresizingMaskIntoConstraints = false
        card.widthAnchor.constraint(equalTo: typesBox.widthAnchor).isActive = true
    }

    // MARK: 表格

    func numberOfRows(in tableView: NSTableView) -> Int { rows.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tableColumn?.identifier.rawValue, rows.indices.contains(row) else { return nil }
        let r = rows[row]
        let cell = NSTableCellView()
        if id == "type" {
            let b = Badge(r["type"].str)
            cell.addSubview(b)
            b.translatesAutoresizingMaskIntoConstraints = false
            NSLayoutConstraint.activate([b.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), b.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
            return cell
        }
        let num = NSFont.monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular)
        let text: String
        var font = num
        var color = NSColor.labelColor
        var right = true
        switch id {
        case "#": text = String(row + 1); color = .tertiaryLabelColor
        case "key": text = r["key"].str; font = Theme.mono(12); color = Palette.color("accent"); right = false
        case "bytes": text = r["bytes"].isNull || r["bytes"].str.isEmpty ? "—" : Format.bytes(r["bytes"].double)
        case "length": text = Monitor.cell("int", r["length"])
        case "ttl": text = (r["ttl"].double ?? -1) < 0 ? "—" : Monitor.cell("int", r["ttl"])
        default: text = r["node"].str; font = Theme.mono(11.5); color = .secondaryLabelColor; right = false
        }
        let l = NSTextField.label(text, font: font, color: color)
        l.alignment = right ? .right : .left
        l.lineBreakMode = id == "key" ? .byTruncatingMiddle : .byTruncatingTail
        if id == "key" { l.toolTip = text }
        cell.textField = l
        cell.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), l.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -2),
                                     l.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    @objc private func clicked() {
        let r = table.clickedRow, c = table.clickedColumn
        guard r >= 0, c >= 0, table.tableColumns[c].identifier.rawValue == "key" else { return }
        openKey(r)
    }

    @objc private func doubleClicked() {
        if table.clickedRow >= 0 { openKey(table.clickedRow) }
    }

    fileprivate func openKey(_ i: Int) {
        guard rows.indices.contains(i) else { return }
        let r = rows[i]
        Open.table(ctx.server, ctx.ws, ctx.conn, db: r["db"].string ?? currentDB, table: r["key"].str)
    }

    fileprivate func menuItems(_ i: Int) -> [NSMenuItem] {
        guard rows.indices.contains(i) else { return [] }
        let key = rows[i]["key"].str
        return [menuItem(tr("explorer.act.data"), icon: "table") { [weak self] in self?.openKey(i) },
                menuItem(tr("explorer.copyName"), icon: "copy") { Clipboard.copy(key) }]
    }
}

extension RedisBigKeysPanel: NSMenuDelegate {
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        for i in menuItems(table.clickedRow) { menu.addItem(i) }
    }
}

// MARK: - 慢日志

/// 慢日志（同网页版 SlowLogPanel.vue）：SLOWLOG GET 的记录，点一条展开命令全文；连接管理者可以清空整个慢日志。
final class RedisSlowLogPanel: RedisPanelBase {
    private var rows: [JSON] = []
    private var updatedAt: Double = 0
    private var loadError = ""
    private var loading = false
    private var loaded = false
    private var open = Set<String>()
    private var lastWidth: CGFloat = 0

    private let search = NSSearchField()
    private let updated = NSTextField.label("", font: .monospacedDigitSystemFont(ofSize: Theme.s(11.5), weight: .regular), color: .tertiaryLabelColor)
    private let resetBtn = RedisGhostButton(tr("redis.slow.reset"), icon: "trash")
    private let refreshBtn = IconButton(icon: "refresh", tooltip: tr("common.refresh"))
    private let messages = NSStackView()
    private let list = NSStackView()
    private let listScroll = NSScrollView()
    private lazy var listCard = RedisPanelBase.card(listScroll)
    private let emptyBox = NSView()

    override init(ctx: MonitorPanelContext) {
        super.init(ctx: ctx)
        search.placeholderString = tr("common.search")
        search.controlSize = .regular
        search.sendsSearchStringImmediately = true
        search.target = self
        search.action = #selector(filterChanged)
        search.widthAnchor.constraint(equalToConstant: 280).isActive = true
        resetBtn.handler = { [weak self] in self?.reset() }
        refreshBtn.handler = { [weak self] in Task { await self?.load() } }
        let bar = hstack([search, spacer(), updated, resetBtn, refreshBtn], spacing: 10)
        messages.orientation = .vertical
        messages.alignment = .leading
        list.orientation = .vertical
        list.alignment = .leading
        list.spacing = 0
        let doc = FlippedView()
        doc.addSubview(list)
        list.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([list.topAnchor.constraint(equalTo: doc.topAnchor), list.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     list.trailingAnchor.constraint(equalTo: doc.trailingAnchor), list.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        listScroll.documentView = doc
        listScroll.drawsBackground = false
        listScroll.hasVerticalScroller = true
        listScroll.autohidesScrollers = true
        doc.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: listScroll.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: listScroll.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: listScroll.contentView.topAnchor)])
        let v = vstack([bar, messages, listCard, emptyBox], spacing: 10)
        for x in [bar, messages, listCard, emptyBox] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        listCard.setContentHuggingPriority(.init(1), for: .vertical)
        listCard.heightAnchor.constraint(greaterThanOrEqualToConstant: 160).isActive = true
        emptyBox.setContentHuggingPriority(.init(1), for: .vertical)
        emptyBox.heightAnchor.constraint(greaterThanOrEqualToConstant: 120).isActive = true
        for x in [bar, messages] as [NSView] { x.setContentHuggingPriority(.defaultHigh, for: .vertical) }
        v.addArrangedSubview(RedisPanelBase.filler())
        pin(v)
        render()
    }
    required init?(coder: NSCoder) { fatalError() }

    private var canReset: Bool { ctx.conn.canManage && ctx.section["actions"].arrayValue.contains { $0["id"].str == "reset" } }

    private var shown: [JSON] {
        let q = search.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        guard !q.isEmpty else { return rows }
        return rows.filter { r in ["command", "client", "client_name", "node"].contains { r[$0].str.lowercased().contains(q) } }
    }

    override func appeared() { Task { await load() } }
    override func reappeared() { Task { await load() } }

    private func load() async {
        guard !loading else { return }
        loading = true
        refreshBtn.isEnabled = false
        defer { loading = false; refreshBtn.isEnabled = true }
        do {
            let r = try await API.get(ctx.server, "/connections/\(ctx.conn.id)/monitor/slow")
            rows = r["data"]["rows"].arrayValue
            updatedAt = r["at"].double ?? Date().timeIntervalSince1970 * 1000
            loadError = ""
            loaded = true
        } catch {
            loadError = errorText(error)
        }
        render()
    }

    /// 显示一次结果（自测直接调用）；expand 为要展开的记录 ID
    func show(rows r: [JSON], at: Double, expand: [String] = []) {
        rows = r
        updatedAt = at
        loaded = true
        loadError = ""
        for id in expand { open.insert(id) }
        render()
    }

    @objc private func filterChanged() { render() }

    private func rid(_ r: JSON, _ i: Int) -> String { r["node"].str + "/" + (r["id"].string ?? String(i)) }

    private func render() {
        resetBtn.isHidden = !canReset
        resetBtn.isEnabled = !rows.isEmpty
        if updatedAt > 0 {
            let f = DateFormatter()
            f.dateFormat = "HH:mm:ss"
            updated.stringValue = f.string(from: Date(timeIntervalSince1970: updatedAt / 1000))
        }
        messages.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if !loadError.isEmpty { messages.addArrangedSubview(RedisViews.noteLine(loadError, icon: "error", color: Palette.color("danger"), width: 720)) }
        messages.isHidden = messages.arrangedSubviews.isEmpty
        let items = shown
        list.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let width = max(320, (listScroll.bounds.width > 0 ? listScroll.bounds.width : bounds.width) - 26)
        lastWidth = bounds.width
        let hasNode = rows.contains { !$0["node"].str.isEmpty }
        for (i, r) in items.enumerated() {
            let id = rid(r, i)
            let item = item(r, open: open.contains(id), hasNode: hasNode, width: width, last: i == items.count - 1) { [weak self] in
                guard let self else { return }
                if self.open.contains(id) { self.open.remove(id) } else { self.open.insert(id) }
                self.render()
            }
            list.addArrangedSubview(item)
            item.translatesAutoresizingMaskIntoConstraints = false
            item.widthAnchor.constraint(equalTo: list.widthAnchor).isActive = true
        }
        listCard.isHidden = items.isEmpty
        emptyBox.removeAllSubviews()
        // 还没取到（且没出错）显示加载中；取到了但没有记录（或都被过滤掉）显示空
        emptyBox.isHidden = !((!loaded && loadError.isEmpty) || (loaded && items.isEmpty))
        if !emptyBox.isHidden {
            let text = !loaded ? tr("common.loading") : (rows.isEmpty ? tr("redis.slow.empty") : tr("monitor.noMatch"))
            emptyBox.pin(RedisViews.state(icon: "clock", text: text))
        }
    }

    /// 一条记录：耗时、时间、客户端、名字、节点、ID；下面是命令（展开时显示全文）
    private func item(_ r: JSON, open: Bool, hasNode: Bool, width: CGFloat, last: Bool, toggle: @escaping () -> Void) -> NSView {
        let dur = NSTextField.label(Monitor.ms(r["duration"].double ?? 0), font: .monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .semibold), color: Palette.color("warning"))
        dur.widthAnchor.constraint(greaterThanOrEqualToConstant: Theme.s(64)).isActive = true
        var meta: [NSView] = [dur, NSTextField.label(Monitor.cell("datetime", r["time"]), font: Theme.font(12), color: .secondaryLabelColor)]
        if !r["client"].str.isEmpty { meta.append(NSTextField.label(r["client"].str, font: Theme.mono(11.5), color: .tertiaryLabelColor)) }
        if !r["client_name"].str.isEmpty { meta.append(Badge(r["client_name"].str)) }
        if hasNode, !r["node"].str.isEmpty { meta.append(NSTextField.label(r["node"].str, font: Theme.mono(11.5), color: .tertiaryLabelColor)) }
        meta.append(spacer())
        meta.append(NSTextField.label("#" + r["id"].str, font: .monospacedDigitSystemFont(ofSize: Theme.s(11), weight: .regular), color: .tertiaryLabelColor))
        let cmd: NSTextField
        if open {
            cmd = NSTextField.wrapping(r["command"].str, font: Theme.mono(12), width: width)
            cmd.lineBreakMode = .byCharWrapping
        } else {
            cmd = NSTextField.label(r["command"].str, font: Theme.mono(12))
            cmd.lineBreakMode = .byTruncatingTail
        }
        cmd.isSelectable = open
        cmd.setContentCompressionResistancePriority(.init(10), for: .horizontal)
        let metaRow = hstack(meta, spacing: 10)
        let body = vstack([metaRow, cmd], spacing: 4)
        for x in [metaRow, cmd] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: body.widthAnchor).isActive = true }
        let box = RedisSlowItem(toggle)
        box.color = open ? NSColor.labelColor.withAlphaComponent(0.03) : nil
        box.borderColor = last ? nil : .separatorColor
        box.borderEdges = .maxY
        box.pin(body, insets: NSEdgeInsets(top: 8, left: 12, bottom: 8, right: 12))
        return box
    }

    override func layout() {
        super.layout()
        // 宽度变了：展开的记录按新宽度重新折行
        if !open.isEmpty, abs(bounds.width - lastWidth) > 8 { render() }
    }

    private func reset() {
        Task {
            var lines = [tr("redis.slow.resetHint")]
            if ctx.conn.isProd { lines.append(tr("monitor.prodWarn", ["name": ctx.conn.name])) }
            guard await Dialogs.confirm(tr("redis.slow.resetTitle"), message: lines.joined(separator: "\n\n"), ok: tr("redis.slow.reset"), danger: true, in: win) else { return }
            do {
                _ = try await API.post(ctx.server, "/connections/\(ctx.conn.id)/monitor/action", ["section": "slow", "action": "reset", "id": "*"])
                Toast.success(tr("redis.slow.resetDone"), in: win)
                await load()
            } catch { Toast.error(error, in: win) }
        }
    }
}

/// 慢日志的一条（整条可点，展开 / 收起命令全文）
final class RedisSlowItem: ColorView {
    private let fn: () -> Void
    init(_ fn: @escaping () -> Void) {
        self.fn = fn
        super.init(frame: .zero)
    }
    required init?(coder: NSCoder) { fatalError() }
    override func mouseDown(with event: NSEvent) {}
    override func mouseUp(with event: NSEvent) {
        // 选中命令文字时不收起
        if event.clickCount == 1, bounds.contains(convert(event.locationInWindow, from: nil)) { fn() }
    }
}
