import AppKit

/// 服务器监控（docs/drivers.md §7、§12.9，网页版 modules/monitor）：
/// - 驱动实现 MonitorProvider 时 GET /connections/{cid}/monitor 给出分区元数据（表格 / 键值 / 指标），按元数据通用渲染，行动作走 /monitor/action；
/// - MySQL / SQLite（generic = false）用旧接口 /monitor/{processes|status|variables|tables|slow}，换成同样的分区形状渲染
///   （MySQL 状态页的曲线由状态计数器算出，杀查询 / 杀连接走 /monitor/kill）。
/// 进程列表、慢查询含其他会话的语句原文，只给连接管理者。自动刷新的分区在标签不在前台时暂停。
enum Monitor {
    static func register() {
        TabRegistry.register("monitor", icon: "pulse") { MonitorTab(tab: $0) }
        Sidebar.connMenuExtras.append { c, conn in
            guard Store.shared.server(c.sid)?.driver(conn.driver)?.has("monitor") == true else { return [] }
            return [menuItem(conn.driver == "sqlite" ? tr("monitor.titleSqlite") : tr("monitor.title"), icon: "pulse") { open(c.sid, c.ws, conn) }]
        }
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, _ conn: Conn, section: String = "") -> WorkspaceTab {
        let title = conn.name + " · " + (conn.driver == "sqlite" ? tr("monitor.titleSqlite") : tr("monitor.title"))
        return TabManager.shared.open(kind: "monitor", server: server, workspace: ws, connectionId: conn.id, params: ["section": JSON(section)], title: title, key: "monitor:\(conn.id)")
    }

    /// 按界面语言取名称（英文缺省时用中文）
    static func loc(_ j: JSON) -> String { L10n.lang == "en" && !j["label_en"].str.isEmpty ? j["label_en"].str : j["label"].str }

    // MARK: 数值格式（同网页版 monitor/format.ts）

    static func compact(_ v: Double) -> String {
        let a = abs(v)
        if a < 1000 { return a < 10 && v.truncatingRemainder(dividingBy: 1) != 0 ? String(format: "%.1f", v) : trimNum(v) }
        var x = v, i = -1
        let units = ["K", "M", "B", "T"]
        while abs(x) >= 1000 && i < units.count - 1 { x /= 1000; i += 1 }
        return (abs(x) < 10 ? String(format: "%.1f", x) : String(Int(x.rounded()))) + units[i]
    }
    static func trimNum(_ v: Double) -> String { let r = (v * 10).rounded() / 10; return r == r.rounded() ? String(Int(r)) : String(r) }
    static func rate(_ bps: Double) -> String {
        let u = ["B/s", "KB/s", "MB/s", "GB/s"]
        var v = bps, i = 0
        while abs(v) >= 1024 && i < u.count - 1 { v /= 1024; i += 1 }
        return (i == 0 ? String(Int(v.rounded())) : String(format: v < 10 ? "%.1f" : "%.0f", v)) + " " + u[i]
    }
    static func ms(_ v: Double) -> String {
        if v < 1 { return v == 0 ? "0 ms" : String(format: "%.2f ms", v) }
        if v < 1000 { return (v < 10 ? String(format: "%.1f", v) : String(Int(v.rounded()))) + " ms" }
        let s = v / 1000
        if s < 60 { return String(format: s < 10 ? "%.2f s" : "%.1f s", s) }
        if s < 3600 { return String(format: "%.1f min", s / 60) }
        return String(format: "%.1f h", s / 3600)
    }
    static func metric(_ d: JSON, _ v: Double?) -> String {
        guard let v, v.isFinite else { return "—" }
        let isRate = d["rate"].boolValue
        switch d["unit"].str {
        case "bytes": return isRate ? rate(v) : Format.bytes(v)
        case "bytes_rate": return rate(v)
        case "percent": return (abs(v) < 10 && v.truncatingRemainder(dividingBy: 1) != 0 ? String(format: "%.1f", v) : trimNum(v)) + "%"
        case "ms": return ms(v)
        case "ops": return compact(v) + "/s"
        default: return isRate ? compact(v) + "/s" : compact(v)
        }
    }
    static func cell(_ kind: String, _ v: JSON) -> String {
        if case .number = v {} else if v.isNull || v.str.isEmpty { return "—" }
        switch kind {
        case "int": return Double(v.str).map { Format.count(Int($0)) } ?? v.str
        case "bytes": return Double(v.str).map { Format.bytes($0) } ?? v.str
        case "ms": return Double(v.str).map { ms($0) } ?? v.str
        case "datetime":
            if case .number(let d) = v { return Format.time(d > 1e12 ? d : d * 1000) }
            return v.str
        default: return v.isObject || v.isArray ? v.encoded() : v.str
        }
    }
    static func numeric(_ kind: String) -> Bool { ["int", "bytes", "ms"].contains(kind) }

    /// 指标单位对应引擎的数值格式（docs/desktop.md §8.5 lemi_format）
    static func lemiFormat(_ d: JSON) -> String {
        let rate = d["rate"].boolValue
        switch d["unit"].str {
        case "bytes": return rate ? "bytes_rate" : "bytes"
        case "bytes_rate": return "bytes_rate"
        case "percent": return "percent"
        case "ms": return "duration_ms"
        case "ops": return "ops"
        default: return rate ? "ops" : "compact"
        }
    }
}

/// 一个监控分区（通用元数据或旧接口换算出来的）
struct MonSection {
    var id: String
    var label: String
    var kind: String
    var refresh: Double = 0
    var rowKey = ""
    var actions: [JSON] = []
    var metrics: [JSON] = []
    var help = ""
    /// 旧接口（MySQL / SQLite）：processes / status / variables / tables / slow
    var legacy: String?
    /// 旧接口表格的列（key, 名称, kind）
    var columns: [JSON] = []
    var search = ""
    /// 指标分区下面同时列出全部原始值
    var showValues = false
    /// 通用元数据原文（驱动面板用）
    var raw: JSON = .null

    init(generic j: JSON) {
        id = j["id"].str
        label = Monitor.loc(j)
        kind = j["kind"].str
        refresh = j["refresh_sec"].double ?? (j["kind"].str == "metrics" ? 5 : 0)
        rowKey = j["row_key"].str
        actions = j["actions"].arrayValue
        metrics = j["metrics"].arrayValue
        help = L10n.lang == "en" && !j["help_en"].str.isEmpty ? j["help_en"].str : j["help"].str
        showValues = kind == "metrics"
        raw = j
    }

    init(legacy what: String, label: String, kind: String) {
        id = what
        self.label = label
        self.kind = kind
        legacy = what
    }
}

// MARK: - 标签

final class MonitorTab: TabController, NSTableViewDataSource, NSTableViewDelegate {
    private var sections: [MonSection] = []
    private var current = 0
    private var metaError = ""
    private let header = NSStackView()
    private let sectionBar = SegmentBar()
    private let updated = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let filterField = NSSearchField()
    private let body = NSStackView()
    private let table = NSTableView()
    private let tableScroll = NSScrollView()
    private let charts = NSStackView()
    /// 分区说明：放在分区条旁边的 i 气泡里（界面不铺解释性小字）
    private let helpBox = NSStackView()
    private var timer: Timer?
    private var loading = false

    // 当前分区的数据
    private var columns: [JSON] = []
    private var rows: [JSON] = []
    private var shown: [JSON] = []
    private var values: [(String, String)] = []
    private var samples: [(at: Double, values: [String: Double?])] = []
    private var prevRaw: (at: Double, values: JSON)?
    private var lastAt: Double = 0

    private var canManage: Bool { conn?.canManage ?? false }
    private var section: MonSection? { sections.indices.contains(current) ? sections[current] : nil }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        let icon = NSImageView(image: Icons.image("pulse", size: Theme.s(16), color: Palette.color("accent")))
        let name = NSTextField.label(conn?.name ?? "", font: Theme.boldFont)
        var head: [NSView] = [icon, name]
        if conn?.isProd == true { head.append(Badge(tr("explorer.env.prod"), color: Palette.color("danger"))) }
        head.append(NSTextField.label(conn?.driver == "sqlite" ? tr("monitor.titleSqlite") : tr("monitor.title"), font: Theme.smallFont, color: .tertiaryLabelColor))
        head.append(spacer())
        head.append(updated)
        head.append(IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in Task { await self?.refresh() } })
        header.setViews(head, in: .leading)
        header.orientation = .horizontal
        header.spacing = 8
        sectionBar.onChange = { [weak self] i in self?.switchTo(i) }
        filterField.controlSize = .small
        filterField.sendsSearchStringImmediately = true
        filterField.target = self
        filterField.action = #selector(filterChanged)
        filterField.widthAnchor.constraint(equalToConstant: 240).isActive = true
        // 表格（进程、表大小、慢查询、键值）
        table.style = .inset
        table.usesAlternatingRowBackgroundColors = true
        table.rowSizeStyle = .custom
        table.rowHeight = Theme.s(22)
        table.allowsColumnReordering = true
        table.allowsMultipleSelection = false
        table.dataSource = self
        table.delegate = self
        table.menu = NSMenu()
        table.menu?.delegate = self
        tableScroll.documentView = table
        tableScroll.hasVerticalScroller = true
        tableScroll.hasHorizontalScroller = true
        tableScroll.autohidesScrollers = true
        tableScroll.borderType = .noBorder
        charts.orientation = .vertical
        charts.alignment = .leading
        charts.spacing = 12
        body.orientation = .vertical
        body.alignment = .leading
        body.spacing = 10
        let bar = hstack([sectionBar, helpBox, spacer(), filterField], spacing: 10)
        let v = vstack([header, bar, body], spacing: 10)
        v.edgeInsets = NSEdgeInsets(top: 12, left: 18, bottom: 12, right: 18)
        for x in [header, bar, body] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -36).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        Task { await loadMeta() }
    }

    /// 切回这个标签：自动刷新的分区马上取一次并恢复定时（不在前台时定时器不再续）
    override func activated() {
        if section?.refresh ?? 0 > 0 { Task { await refresh() } }
    }

    override func viewWillDisappear() {
        super.viewWillDisappear()
        timer?.invalidate()
    }

    // MARK: 分区

    private func loadMeta() async {
        guard let c = conn else { return }
        do {
            let r = try await API.get(tab.server, "/connections/\(c.id)/monitor")
            if r["generic"].boolValue {
                sections = r["sections"].arrayValue.map(MonSection.init(generic:)).filter { !$0.id.isEmpty }
                if !canManage { sections.removeAll { ["processes", "slow"].contains($0.id) } }
            } else {
                sections = legacySections(c)
            }
        } catch {
            // 旧核心或接口不通：MySQL / SQLite 仍可用专门页面
            if c.driver == "mysql" || c.driver == "sqlite" { sections = legacySections(c) } else { metaError = errorText(error) }
        }
        sectionBar.items = sections.map { $0.label }
        sectionBar.isHidden = sections.count < 2
        let want = tab.params["section"].str
        current = sections.firstIndex { $0.id == want } ?? 0
        sectionBar.selected = current
        if sections.isEmpty {
            showState(metaError.isEmpty ? tr("monitor.noSections") : metaError, error: !metaError.isEmpty)
            return
        }
        switchTo(current)
    }

    /// MySQL / SQLite 的专门页面换成分区
    private func legacySections(_ c: Conn) -> [MonSection] {
        func col(_ key: String, _ label: String, _ kind: String = "") -> JSON { ["key": JSON(key), "label": JSON(label), "kind": JSON(kind)] }
        if c.driver == "sqlite" {
            var file = MonSection(legacy: "status", label: tr("monitor.sec.file"), kind: "kv")
            file.help = tr("monitor.freelistTip")
            var compile = MonSection(legacy: "variables", label: tr("monitor.sec.compile"), kind: "kv")
            compile.search = tr("monitor.searchCompile")
            var sizes = MonSection(legacy: "tables", label: tr("monitor.sec.tables"), kind: "table")
            sizes.columns = [col("name", tr("monitor.object")), col("total_bytes", tr("monitor.size"), "bytes")]
            sizes.search = tr("monitor.filterTables")
            return [file, compile, sizes]
        }
        var out: [MonSection] = []
        if canManage {
            var p = MonSection(legacy: "processes", label: tr("monitor.sec.processes"), kind: "table")
            p.refresh = 3
            p.rowKey = "ID"
            p.columns = [col("ID", "ID", "int"), col("USER", tr("monitor.user")), col("HOST", tr("monitor.host")), col("DB", tr("monitor.db")),
                         col("COMMAND", tr("monitor.command")), col("TIME", tr("monitor.timeSec"), "int"), col("STATE", tr("monitor.state")), col("INFO", tr("monitor.statement"))]
            p.actions = [["id": "kill_query", "label": JSON(tr("monitor.killQuery"))], ["id": "kill_connection", "label": JSON(tr("monitor.killConn")), "danger": true]]
            p.search = tr("monitor.filterProc")
            out.append(p)
        }
        var st = MonSection(legacy: "status", label: tr("monitor.sec.status"), kind: "metrics")
        st.refresh = 5
        st.showValues = true
        st.search = tr("monitor.searchStatus")
        st.metrics = [
            ["key": "Questions", "label": JSON(tr("monitor.qps")), "unit": "ops", "rate": true, "chart": "qps"],
            ["key": "__tps", "label": JSON(tr("monitor.tps")), "unit": "ops", "rate": true, "chart": "qps"],
            ["key": "Threads_connected", "label": JSON(tr("monitor.connected")), "unit": "count", "chart": "threads"],
            ["key": "Threads_running", "label": JSON(tr("monitor.running")), "unit": "count", "chart": "threads"],
            ["key": "Bytes_received", "label": JSON(tr("monitor.received")), "unit": "bytes", "rate": true, "chart": "net"],
            ["key": "Bytes_sent", "label": JSON(tr("monitor.sent")), "unit": "bytes", "rate": true, "chart": "net"],
            ["key": "__hit", "label": JSON(tr("monitor.hitRatio")), "unit": "percent", "chart": "hit"],
        ]
        st.help = tr("monitor.qpsTip") + "\n" + tr("monitor.tpsTip") + "\n" + tr("monitor.hitTip")
        out.append(st)
        var vars = MonSection(legacy: "variables", label: tr("monitor.sec.variables"), kind: "kv")
        vars.search = tr("monitor.searchVars")
        out.append(vars)
        var sizes = MonSection(legacy: "tables", label: tr("monitor.sec.tables"), kind: "table")
        sizes.columns = [col("db", tr("monitor.db")), col("name", tr("monitor.table")), col("engine", tr("monitor.engine")), col("rows_est", tr("monitor.rowsEst"), "int"),
                         col("data_bytes", tr("monitor.data"), "bytes"), col("index_bytes", tr("monitor.index"), "bytes"), col("free_bytes", tr("monitor.free"), "bytes"),
                         col("total_bytes", tr("monitor.size"), "bytes")]
        sizes.search = tr("monitor.filterTables")
        out.append(sizes)
        if canManage {
            var slow = MonSection(legacy: "slow", label: tr("monitor.sec.slow"), kind: "table")
            slow.columns = [col("db", tr("monitor.db")), col("query", tr("monitor.statement")), col("calls", tr("monitor.calls"), "int"), col("total_ms", tr("monitor.totalTime"), "ms"),
                            col("avg_ms", tr("monitor.avgTime"), "ms"), col("max_ms", tr("monitor.maxTime"), "ms"), col("rows_examined", tr("monitor.rowsExamined"), "int"),
                            col("rows_sent", tr("monitor.rowsSent"), "int"), col("last_seen", tr("monitor.lastSeen"), "datetime")]
            slow.help = tr("monitor.slowTip")
            slow.search = tr("monitor.filterSlow")
            out.append(slow)
        }
        return out
    }

    /// 切到某个分区（自测、对象树菜单带分区打开时用）
    func show(section id: String) {
        guard let i = sections.firstIndex(where: { $0.id == id }) else { return }
        sectionBar.selected = i
        switchTo(i)
    }

    private func setHelp(_ text: String) {
        helpBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if !text.isEmpty { helpBox.addArrangedSubview(InfoButton(text)) }
    }

    /// 当前分区换成了驱动的面板（例如 Redis 的大键分析、慢日志）：面板自己取数
    private var panelActive = false

    private func switchTo(_ i: Int) {
        current = i
        tab.params["section"] = JSON(section?.id ?? "")
        timer?.invalidate()
        if let s = section, let c = conn, let make = DriverUIRegistry.ui(c.driver)?.monitorPanels[s.id] {
            panelActive = true
            filterField.isHidden = true
            setHelp("")
            updated.stringValue = ""
            body.arrangedSubviews.forEach { $0.removeFromSuperview() }
            let p = make(MonitorPanelContext(server: tab.server, ws: tab.workspace, conn: c, section: s.raw, window: view.window))
            body.addArrangedSubview(p)
            p.translatesAutoresizingMaskIntoConstraints = false
            p.widthAnchor.constraint(equalTo: body.widthAnchor).isActive = true
            p.setContentHuggingPriority(.init(1), for: .vertical)
            return
        }
        panelActive = false
        filterField.isHidden = false
        columns = []; rows = []; shown = []; values = []; samples = []; prevRaw = nil
        filterField.stringValue = ""
        filterField.placeholderString = section?.search.isEmpty == false ? section!.search : tr("common.search")
        setHelp(section?.help ?? "")
        Task { await refresh() }
    }

    // MARK: 取数

    private func refresh() async {
        guard !panelActive, let s = section, let c = conn, !loading else { return }
        loading = true
        defer { loading = false; schedule() }
        do {
            let path = "/connections/\(c.id)/monitor/" + (s.legacy ?? (s.id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? s.id))
            let r = try await API.get(tab.server, path, s.legacy == "tables" || s.legacy == "slow" ? ["limit": "200"] : [:])
            guard section?.id == s.id else { return }
            lastAt = r["at"].double ?? Date().timeIntervalSince1970 * 1000
            updated.stringValue = tr("monitor.updated", ["time": String(Format.time(lastAt).suffix(8))]) + (s.refresh > 0 ? " · " + tr("monitor.everyN", ["n": Monitor.trimNum(s.refresh)]) : "")
            ingest(s, r["data"])
            render()
        } catch {
            showState(errorText(error), error: true)
        }
    }

    private func schedule() {
        timer?.invalidate()
        guard let s = section, s.refresh > 0, TabManager.shared.active?.id == tab.id else { return }
        timer = Timer.scheduledTimer(withTimeInterval: s.refresh, repeats: false) { [weak self] _ in
            Task { @MainActor in await self?.refresh() }
        }
    }

    /// 把一次取数换成当前分区的形状
    private func ingest(_ s: MonSection, _ d: JSON) {
        switch s.kind {
        case "table":
            if s.legacy != nil {
                rows = d.arrayValue
                columns = s.columns.isEmpty ? legacyColumns(rows) : s.columns
                // SHOW FULL PROCESSLIST 的列名是 Id / User…（information_schema 是大写），按大小写不敏感取值
                if s.legacy == "processes" { rows = rows.map { r in var o = JSONObject(); for (k, v) in r.object?.pairs ?? [] { o[k.uppercased()] = v }; return .object(o) } }
            } else {
                columns = d["columns"].arrayValue
                rows = d["rows"].arrayValue
            }
        case "kv":
            let src = s.legacy != nil ? d : d["values"]
            values = (src.object?.pairs ?? []).map { ($0.0, $0.1.str) }.sorted { $0.0.localizedStandardCompare($1.0) == .orderedAscending }
            if s.legacy == "status" && conn?.driver == "sqlite" {
                // 文件状态：常用的几项换成可读的名称与大小
                let bytes = Set(["file_size", "page_size"])
                let names = ["file_size": tr("monitor.fileSize"), "page_count": tr("monitor.pages"), "freelist_count": tr("monitor.freePages")]
                values = values.map { (k, v) in (names[k].map { "\($0)（\(k)）" } ?? k, bytes.contains(k) ? (Double(v).map { Format.bytes($0) } ?? v) : v) }
            }
        default:
            let raw = s.legacy != nil ? d : d["values"]
            values = (raw.object?.pairs ?? []).map { ($0.0, $0.1.str) }.sorted { $0.0.localizedStandardCompare($1.0) == .orderedAscending }
            var v = raw
            if s.legacy == "status" {
                // 合成指标：TPS = 提交 + 回滚；缓冲池命中率按相邻两次的增量算
                v["__tps"] = JSON(String((Int(raw["Com_commit"].str) ?? 0) + (Int(raw["Com_rollback"].str) ?? 0)))
            }
            point(s, at: lastAt, raw: v)
        }
        applyFilter()
    }

    private func legacyColumns(_ rows: [JSON]) -> [JSON] {
        guard let first = rows.first?.object else { return [] }
        return first.pairs.map { ["key": JSON($0.0), "label": JSON($0.0), "kind": ""] }
    }

    /// 指标取样：普通指标取当前值，rate 指标按差值 ÷ 间隔得每秒速率；暂停过久中间插空点让曲线断开；最多 60 个点
    private func point(_ s: MonSection, at: Double, raw: JSON) {
        let num = { (j: JSON, k: String) -> Double? in Double(j[k].str) }
        var out: [String: Double?] = [:]
        let prev = prevRaw
        if let p = prev, at - p.at > max(s.refresh, 1) * 3000 {
            samples.append((at: p.at + 1, values: Dictionary(uniqueKeysWithValues: s.metrics.map { ($0["key"].str, nil) })))
        }
        for d in s.metrics {
            let k = d["key"].str
            if k == "__hit" {
                // 1 − Δ磁盘读取 ÷ Δ逻辑读请求
                guard let p = prev, let r1 = num(raw, "Innodb_buffer_pool_reads"), let q1 = num(raw, "Innodb_buffer_pool_read_requests"),
                      let r0 = num(p.values, "Innodb_buffer_pool_reads"), let q0 = num(p.values, "Innodb_buffer_pool_read_requests"), q1 > q0, r1 >= r0 else {
                    out[k] = prev == nil ? nil : (samples.last?.values[k] ?? nil)
                    continue
                }
                out[k] = (1 - (r1 - r0) / (q1 - q0)) * 100
                continue
            }
            let v = num(raw, k)
            if !d["rate"].boolValue { out[k] = v; continue }
            guard let p = prev, let pv = num(p.values, k), let cv = v else { out[k] = nil; continue }
            let dt = (at - p.at) / 1000
            out[k] = dt <= 0 || cv < pv ? nil : (cv - pv) / dt
        }
        samples.append((at: at, values: out))
        if samples.count > 60 { samples.removeFirst(samples.count - 60) }
        prevRaw = (at: at, values: raw)
    }

    @objc private func filterChanged() {
        applyFilter()
        table.reloadData()
    }

    private func applyFilter() {
        let q = filterField.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        if section?.kind == "table" {
            shown = q.isEmpty ? rows : rows.filter { r in columns.contains { r[$0["key"].str].str.lowercased().contains(q) } }
        }
    }

    private var shownValues: [(String, String)] {
        let q = filterField.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        return q.isEmpty ? values : values.filter { $0.0.lowercased().contains(q) || $0.1.lowercased().contains(q) }
    }

    // MARK: 排版

    private func showState(_ text: String, error: Bool) {
        body.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let icon = NSImageView(image: Icons.image(error ? "error" : "info", size: 22, color: error ? Palette.color("danger") : .tertiaryLabelColor))
        let l = NSTextField.wrapping(text, font: Theme.font, color: .secondaryLabelColor, width: 520)
        let retry = Button(title: tr("common.retry")) { [weak self] in Task { await self?.refresh() } }
        body.addArrangedSubview(vstack(error ? [icon, l, retry] : [icon, l], spacing: 8, align: .centerX))
    }

    private func render() {
        guard let s = section else { return }
        body.arrangedSubviews.forEach { $0.removeFromSuperview() }
        switch s.kind {
        case "metrics":
            renderCharts(s)
            body.addArrangedSubview(charts)
            if s.showValues { buildTable(kv: true); addTable(height: nil) }
        case "kv":
            buildTable(kv: true)
            addTable(height: nil)
        default:
            buildTable(kv: false)
            let count = NSTextField.label(rows.isEmpty ? "" : tr("monitor.rowCount", ["n": String(shown.count), "total": String(rows.count)]),
                                          font: Theme.smallFont, color: .tertiaryLabelColor)
            body.addArrangedSubview(count)
            addTable(height: nil)
        }
    }

    private func addTable(height: CGFloat?) {
        body.addArrangedSubview(tableScroll)
        tableScroll.translatesAutoresizingMaskIntoConstraints = false
        tableScroll.widthAnchor.constraint(equalTo: body.widthAnchor).isActive = true
        tableScroll.setContentHuggingPriority(.init(1), for: .vertical)
        if tableScroll.constraints.first(where: { $0.identifier == "minH" }) == nil {
            let c = tableScroll.heightAnchor.constraint(greaterThanOrEqualToConstant: 160)
            c.identifier = "minH"
            c.isActive = true
        }
    }

    /// 表格的列：键值分区两列（名称、值），表格分区按列描述；数值列右对齐、等宽数字
    private func buildTable(kv: Bool) {
        let cols: [JSON] = kv ? [["key": "__k", "label": JSON(tr("common.name")), "kind": ""], ["key": "__v", "label": JSON(tr("client.monitor.value")), "kind": ""]] : columns
        let ids = cols.map { $0["key"].str }
        if table.tableColumns.map({ $0.identifier.rawValue }) != ids {
            for c in table.tableColumns { table.removeTableColumn(c) }
            for c in cols {
                let tc = NSTableColumn(identifier: .init(c["key"].str))
                tc.title = Monitor.loc(c).isEmpty ? c["key"].str : Monitor.loc(c)
                let key = c["key"].str.lowercased()
                tc.width = kv ? (c["key"].str == "__k" ? 320 : 420)
                    : (["info", "query", "statement", "sql"].contains(key) ? 420 : (Monitor.numeric(c["kind"].str) ? 100 : (key == "name" ? 260 : 140)))
                tc.minWidth = 50
                tc.headerCell.alignment = Monitor.numeric(c["kind"].str) ? .right : .left
                tc.sortDescriptorPrototype = NSSortDescriptor(key: c["key"].str, ascending: !Monitor.numeric(c["kind"].str))
                table.addTableColumn(tc)
            }
        }
        table.reloadData()
    }

    private func renderCharts(_ s: MonSection) {
        charts.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if samples.count < 2 && s.metrics.contains(where: { $0["rate"].boolValue }) {
            charts.addArrangedSubview(NSTextField.label(tr("common.loading"), font: Theme.smallFont, color: .tertiaryLabelColor))
        }
        // 同一 chart 名的曲线画在一张图里（每张最多两条）
        var groups: [[JSON]] = []
        var byName: [String: Int] = [:]
        for d in s.metrics {
            let name = d["chart"].str
            if !name.isEmpty, let gi = byName[name], groups[gi].count < 2 { groups[gi].append(d); continue }
            groups.append([d])
            if !name.isEmpty { byName[name] = groups.count - 1 }
        }
        let width = max(260, (view.bounds.width - 36 - 12) / 2)
        var row: [NSView] = []
        for g in groups {
            let card = MetricCard(width: width)
            card.set(group: g, samples: samples)
            row.append(card)
            if row.count == 2 { charts.addArrangedSubview(hstack(row, spacing: 12, align: .top)); row = [] }
        }
        if !row.isEmpty { charts.addArrangedSubview(hstack(row, spacing: 12, align: .top)) }
    }

    // MARK: NSTableView

    func numberOfRows(in tableView: NSTableView) -> Int { section?.kind == "table" ? shown.count : shownValues.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        guard let id = tableColumn?.identifier.rawValue else { return nil }
        let text: String
        var kind = ""
        if section?.kind == "table" {
            let col = columns.first { $0["key"].str == id } ?? .null
            kind = col["kind"].str
            text = Monitor.cell(kind, shown[row][id])
        } else {
            let kv = shownValues[row]
            text = id == "__k" ? kv.0 : kv.1
        }
        let l = NSTextField.label(text.replacingOccurrences(of: "\n", with: " "), font: Monitor.numeric(kind) ? .monospacedDigitSystemFont(ofSize: Theme.smallSize + 1, weight: .regular) : Theme.font)
        l.lineBreakMode = .byTruncatingTail
        l.alignment = Monitor.numeric(kind) ? .right : .left
        l.toolTip = text.count > 40 ? text : nil
        let cell = NSTableCellView()
        cell.textField = l
        cell.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), l.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -2),
                                     l.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func tableView(_ tableView: NSTableView, sortDescriptorsDidChange oldDescriptors: [NSSortDescriptor]) {
        guard let d = tableView.sortDescriptors.first, let key = d.key else { return }
        if section?.kind == "table" {
            let kind = columns.first { $0["key"].str == key }?["kind"].str ?? ""
            rows.sort { a, b in
                let x = a[key], y = b[key]
                let less = Monitor.numeric(kind) ? (Double(x.str) ?? 0) < (Double(y.str) ?? 0) : x.str.localizedStandardCompare(y.str) == .orderedAscending
                return d.ascending ? less : !less
            }
        } else {
            values.sort { a, b in
                let less = (key == "__k" ? a.0 : a.1).localizedStandardCompare(key == "__k" ? b.0 : b.1) == .orderedAscending
                return d.ascending ? less : !less
            }
        }
        applyFilter()
        tableView.reloadData()
    }

    // MARK: 行动作

    fileprivate func menuItems(row: Int) -> [NSMenuItem] {
        guard let s = section, s.kind == "table", shown.indices.contains(row) else { return [] }
        let r = shown[row]
        var items: [NSMenuItem] = []
        let stmt = ["INFO", "query", "statement", "sql", "command"].compactMap { k in r[k].string.flatMap { $0.isEmpty ? nil : $0 } }.first
        if let stmt {
            items.append(menuItem(tr("monitor.copySql"), icon: "copy") { Clipboard.copy(stmt) })
            if let c = conn {
                items.append(menuItem(tr("monitor.openConsole"), icon: "terminal") { [weak self] in
                    guard let self else { return }
                    Open.console(self.tab.server, self.tab.workspace, c, db: r["DB"].string ?? r["db"].str, sql: stmt)
                })
            }
        }
        if canManage, !s.rowKey.isEmpty, !r[s.rowKey].str.isEmpty {
            if !items.isEmpty { items.append(.separator()) }
            for a in s.actions {
                items.append(menuItem(Monitor.loc(a), icon: a["danger"].boolValue ? "close" : "stop", danger: a["danger"].boolValue) { [weak self] in self?.runAction(a, row: r) })
            }
        }
        return items
    }

    private func runAction(_ a: JSON, row r: JSON) {
        guard let s = section, let c = conn else { return }
        let id = r[s.rowKey].str
        let name = Monitor.loc(a)
        Task {
            var title = tr("monitor.actionTitle", ["action": name, "id": id])
            var message = tr("monitor.actionHint", ["action": name, "id": id])
            if s.legacy == "processes" {
                let who = [r["USER"].str, r["HOST"].str].filter { !$0.isEmpty }.joined(separator: "@")
                let query = a["id"].str == "kill_query"
                title = tr(query ? "monitor.killQueryTitle" : "monitor.killConnTitle", ["id": id])
                message = tr(query ? "monitor.killQueryHint" : "monitor.killConnHint", ["who": who.isEmpty ? id : who])
            }
            if c.isProd { message += "\n\n" + tr("monitor.prodWarn", ["name": c.name]) }
            guard await Dialogs.confirm(title, message: message, ok: name, danger: a["danger"].boolValue || c.isProd, in: view.window) else { return }
            do {
                if s.legacy == "processes" {
                    _ = try await API.post(tab.server, "/connections/\(c.id)/monitor/kill", ["id": JSON(id), "query_only": JSON(a["id"].str == "kill_query")])
                    Toast.success(tr("monitor.killed", ["id": id]), in: view.window)
                } else {
                    _ = try await API.post(tab.server, "/connections/\(c.id)/monitor/action", ["section": JSON(s.id), "action": a["id"], "id": JSON(id)])
                    Toast.success(tr("monitor.actionDone", ["action": name, "id": id]), in: view.window)
                }
                await refresh()
            } catch { Toast.error(error, in: view.window) }
        }
    }
}

extension MonitorTab: NSMenuDelegate {
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        for i in menuItems(row: table.clickedRow) { menu.addItem(i) }
    }
}

/// 一张指标卡：标题、当前值（一两条）、曲线（核心 render.chart 画，背景透明）
final class MetricCard: ColorView {
    private let width: CGFloat
    private let title = NSTextField.label("", font: Theme.font(12, .semibold), color: .secondaryLabelColor)
    private let vals = NSStackView()
    private let chart = SceneView(fit: .natural)
    private var seq = 0

    init(width: CGFloat) {
        self.width = width
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.025)
        borderColor = .separatorColor
        cornerRadius = 8
        vals.orientation = .horizontal
        vals.spacing = 14
        let v = vstack([title, vals, chart], spacing: 6)
        pin(v, insets: NSEdgeInsets(top: 10, left: 12, bottom: 8, right: 12))
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: width).isActive = true
        chart.translatesAutoresizingMaskIntoConstraints = false
        chart.heightAnchor.constraint(equalToConstant: 130).isActive = true
        chart.widthAnchor.constraint(equalToConstant: width - 24).isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(group: [JSON], samples: [(at: Double, values: [String: Double?])]) {
        title.stringValue = group.map { Monitor.loc($0) }.joined(separator: " / ")
        vals.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let dark = effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
        let colors = Palette.monitorColors(dark: dark)
        for (i, d) in group.enumerated() {
            let last = samples.reversed().compactMap { $0.values[d["key"].str] ?? nil }.first
            let dot = NSView()
            dot.wantsLayer = true
            dot.layer?.backgroundColor = NSColor(hex: colors[i])?.cgColor
            dot.layer?.cornerRadius = 3
            dot.widthAnchor.constraint(equalToConstant: 6).isActive = true
            dot.heightAnchor.constraint(equalToConstant: 6).isActive = true
            vals.addArrangedSubview(hstack([dot, NSTextField.label(Monitor.metric(d, last), font: .monospacedDigitSystemFont(ofSize: Theme.s(17), weight: .semibold)),
                                            NSTextField.label(group.count > 1 ? Monitor.loc(d) : "", font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 5))
        }
        let f = DateFormatter()
        f.dateFormat = "HH:mm:ss"
        let labels = samples.map { JSON(f.string(from: Date(timeIntervalSince1970: $0.at / 1000))) }
        let first = group[0]
        let series: [JSON] = group.map { d in
            ["type": "line", "name": JSON(Monitor.loc(d)), "showSymbol": false, "smooth": true, "connectNulls": false, "areaStyle": ["opacity": 0.08],
             "lineStyle": ["width": 1.6], "lemi_format": JSON(Monitor.lemiFormat(d)),
             "data": .array(samples.map { s in (s.values[d["key"].str] ?? nil).map { JSON($0) } ?? .null })]
        }
        // 数值格式交给引擎（lemi_format：字节、速率、百分比、毫秒、紧凑数），颜色取 chart.monitor
        var yAxis: JSON = ["type": "value", "min": 0, "splitNumber": 3, "lemi_format": JSON(Monitor.lemiFormat(first))]
        if first["unit"].str == "percent" { yAxis["max"] = 100 }
        let option: JSON = ["color": JSON(colors.map { JSON($0) }), "grid": ["left": 52, "right": 8, "top": 8, "bottom": 20], "tooltip": ["trigger": "axis"],
                            "xAxis": ["type": "category", "data": .array(labels), "boundaryGap": false, "axisLabel": ["interval": "auto"]],
                            "yAxis": yAxis, "series": .array(series)]
        seq += 1
        let s = seq
        Task { [weak self] in
            guard let self else { return }
            let r = try? await Core.shared.call("render.chart", ["chart": ["kind": "echarts", "option": option], "width": JSON(Double(self.width - 24)), "height": 130,
                                                                 "theme": JSON(dark ? "dark" : "light")])
            guard s == self.seq, let r else { return }
            self.chart.scene = Scene(r["scene"])
        }
    }
}
