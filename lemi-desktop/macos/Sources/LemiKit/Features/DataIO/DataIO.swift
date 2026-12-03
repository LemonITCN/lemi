import AppKit

/// 正在进行的后台任务（下载、上传、运行 SQL 文件），状态栏显示数量与进度（docs/desktop.md §9.2）。
public final class Activity {
    public static let shared = Activity()
    public struct Item { public let id: String; public var title: String; public var done: Double; public var total: Double }
    public private(set) var items: [Item] = []
    public let changed = Signal<Void>()
    private init() {
        Store.shared.fileProgress.on(self) { [weak self] p in
            guard let self, let i = self.items.firstIndex(where: { $0.id == p["op"].str }) else { return }
            self.items[i].done = p["done"].double ?? 0
            self.items[i].total = p["total"].double ?? 0
            self.changed.emit()
        }
    }
    public func begin(_ title: String) -> String {
        let id = "op" + String(Int(Date().timeIntervalSince1970 * 1000), radix: 36) + String(items.count)
        items.append(Item(id: id, title: title, done: 0, total: 0))
        changed.emit()
        return id
    }
    public func end(_ id: String) { items.removeAll { $0.id == id }; changed.emit() }
}

/// 本机文件操作（核心在本机磁盘上读写，界面只给路径，docs/desktop.md §7）。
enum FileOps {
    /// 服务端给的一次性下载链接 → 保存对话框 → file.download。
    static func saveDownload(server: String, url: String, filename: String, window: NSWindow?) {
        let p = NSSavePanel()
        p.nameFieldStringValue = filename
        let run: (URL) -> Void = { dest in
            let op = Activity.shared.begin(filename)
            Task { @MainActor in
                defer { Activity.shared.end(op) }
                do {
                    _ = try await Core.shared.call("file.download", ["server": JSON(server), "url": JSON(url), "dest": JSON(dest.path), "op": JSON(op)])
                    Toast.success(tr("dataio.exportStarted", ["file": dest.lastPathComponent]), in: window)
                } catch { Toast.error(error, in: window) }
            }
        }
        if let w = window {
            p.beginSheetModal(for: w) { r in if r == .OK, let u = p.url { MainActor.assumeIsolated { run(u) } } }
        } else if p.runModal() == .OK, let u = p.url { run(u) }
    }

    static func chooseFile(types: [String]?, window: NSWindow?, _ done: @escaping (URL) -> Void) {
        let p = NSOpenPanel()
        p.allowsMultipleSelection = false
        p.canChooseDirectories = false
        if let t = types { p.allow(extensions: t) }
        if let w = window {
            p.beginSheetModal(for: w) { r in if r == .OK, let u = p.url { MainActor.assumeIsolated { done(u) } } }
        } else if p.runModal() == .OK, let u = p.url { done(u) }
    }
}

/// 弹出的表单窗口（以表单 sheet 显示在主窗口上）。
class SheetController: NSViewController {
    weak var parentWindow: NSWindow?
    func present(on window: NSWindow?, size: NSSize) {
        let w = NSWindow(contentViewController: self)
        w.styleMask = [.titled]
        w.setContentSize(size)
        if let p = window ?? NSApp.mainWindow {
            parentWindow = p
            p.beginSheet(w)
        } else {
            w.center()
            w.makeKeyAndOrderFront(nil)
        }
    }
    func dismiss() {
        guard let w = view.window else { return }
        if let p = w.sheetParent { p.endSheet(w) } else { w.close() }
    }
    /// 标题 + 内容 + 底部按钮的标准排法。
    func layout(title: String, content: NSView, buttons: [NSView], message: MessageBar? = nil) -> NSView {
        let t = NSTextField.label(title, font: .systemFont(ofSize: Theme.s(14), weight: .semibold))
        let bottom = hstack([message ?? NSView(), spacer()] + buttons, spacing: 8)
        let v = vstack([t, content, bottom], spacing: 14)
        v.edgeInsets = NSEdgeInsets(top: 18, left: 20, bottom: 16, right: 20)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -40).isActive = true }
        return v
    }
}

private func labeled(_ label: String, _ control: NSView) -> [NSView] {
    let l = NSTextField.label(label + "：", font: Theme.font)
    l.alignment = .right
    return [l, control]
}

private func formGrid(_ rows: [[NSView]]) -> NSGridView {
    let g = NSGridView(views: rows)
    g.rowSpacing = 10
    g.columnSpacing = 10
    g.column(at: 0).xPlacement = .trailing
    g.yPlacement = .center
    return g
}

// MARK: - 导出数据 / 导入数据共用的排版

/// 表单：左列标签右对齐、按最宽的标签定宽（含暂时隐藏的行，切换选项时控件不左右跳），说明放在标签后的 i 气泡里；
/// 右列控件；隐藏的行不占位置。
private final class IOForm {
    let stack = vstack([], spacing: 10)
    private var labelColumns: [NSStackView] = []

    init() { stack.detachesHiddenViews = true }

    /// 一行：标签（可空）+ 说明气泡 + 控件；fill 时控件伸到右边
    @discardableResult
    func row(_ label: String, _ control: NSView, help: String? = nil, fill: Bool = false) -> NSStackView {
        var parts: [NSView] = [spacer()]
        if !label.isEmpty { parts.append(NSTextField.label(label + "：", font: Theme.font)) }
        if let help { parts.append(InfoButton(help)) }
        let lv = hstack(parts, spacing: 2)
        labelColumns.append(lv)
        if fill { control.setContentHuggingPriority(.init(1), for: .horizontal) }
        let r = hstack(fill ? [lv, control] : [lv, control, spacer()], spacing: 8)
        stack.addArrangedSubview(r)
        r.translatesAutoresizingMaskIntoConstraints = false
        r.widthAnchor.constraint(equalTo: stack.widthAnchor).isActive = true
        return r
    }

    /// 加完所有行后定标签列宽
    func finish() {
        let w = ceil(labelColumns.map { $0.fittingSize.width }.max() ?? 0)
        for lv in labelColumns {
            lv.translatesAutoresizingMaskIntoConstraints = false
            lv.widthAnchor.constraint(equalToConstant: w).isActive = true
        }
    }
}

/// 一页内容：自上而下、宽度撑满；flexible 吸收多出来的高度（没有时下方留白），窗口高度固定时各行不会被拉开
private func ioPage(_ views: [NSView], spacing: CGFloat = 12, flexible: NSView? = nil) -> NSStackView {
    let filler = NSView()
    let all = flexible == nil ? views + [filler] : views
    let v = vstack(all, spacing: spacing)
    v.detachesHiddenViews = true
    for x in all {
        x.translatesAutoresizingMaskIntoConstraints = false
        x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
    }
    // 没有可伸缩的内容时，最后一行与底部按钮之间不再多留一份行距
    if flexible == nil, let last = views.last { v.setCustomSpacing(6, after: last) }
    let flex = flexible ?? filler
    flex.setContentHuggingPriority(.init(1), for: .vertical)
    flex.setContentCompressionResistancePriority(.init(1), for: .vertical)
    v.setHuggingPriority(.init(1), for: .vertical)
    return v
}

/// 加一圈细边框（表格、错误列表），可带底色
private func ioBordered(_ v: NSView, fill: NSColor? = nil) -> NSView {
    let box = ColorView(color: fill)
    box.borderColor = .separatorColor
    box.pin(v, insets: NSEdgeInsets(top: 1, left: 1, bottom: 1, right: 1))
    return box
}

/// 对话框底色（窗口本来就有；离屏取图没有窗口底色，深色外观下要靠它）
private func ioBackground(_ v: NSView) -> NSView {
    let bg = ColorView(color: .windowBackgroundColor)
    bg.pin(v)
    return bg
}

private func ioFixedWidth(_ v: NSView, _ w: CGFloat) {
    v.translatesAutoresizingMaskIntoConstraints = false
    v.widthAnchor.constraint(equalToConstant: Theme.s(w)).isActive = true
}

// MARK: - 导出数据

/// 导出表数据（可带当前筛选条件）或一条查询的结果，由服务端流式生成一次性下载链接（POST /connections/{cid}/export），同网页版 ExportDialog：
/// 关系库 CSV / TSV / Excel / JSON / SQL INSERT / Markdown；非关系库没有 SQL INSERT，另有 NDJSON（每行一篇文档），
/// JSON 里嵌套对象原样、特殊类型写成 Extended JSON。各格式只显示用得上的选项，窗口高度跟着选项增减。
final class ExportDialog: SheetController {
    let server: String, conn: Conn, db: String, table: String?, whereText: String?, orderBy: String?, sql: String?
    /// 有 catalog 层的驱动（PostgreSQL 显示全部数据库时）用；projection 是文档库的投影 JSON
    let catalog: String, projection: String
    /// 驱动的数据模型：relational / document / search / keyvalue
    let model: String
    private var relational: Bool { model == "relational" }
    private let formats: [String]
    private let format = SegmentBar()
    private let scopeFiltered = NSButton(radioButtonWithTitle: tr("dataio.scopeFiltered"), target: nil, action: nil)
    private let scopeAll = NSButton(radioButtonWithTitle: tr("dataio.scopeAll"), target: nil, action: nil)
    /// 「当前筛选条件」下面显示的条件（关系库前面带 WHERE）
    private let condition = NSTextField.label("", font: Theme.mono(11.5), color: .secondaryLabelColor)
    private let header = NSButton(checkboxWithTitle: tr("dataio.header"), target: nil, action: nil)
    private let nullText = NSTextField.input("", placeholder: tr("dataio.nullTextPh"))
    private let sqlTable = NSTextField.input("")
    private let maxRows = NSTextField.input("", placeholder: tr("dataio.maxRowsPh"))
    private let filename = NSTextField.input("", placeholder: tr("dataio.filenamePh"))
    private let msg = MessageBar()
    private var scopeRow: NSView?, conditionRow: NSView?, headerRow: NSView?, nullRow: NSView?, sqlRow: NSView?
    private var formStack: NSStackView?
    private weak var okBtn: NSButton?

    static let width: CGFloat = 560

    static func present(on w: NSWindow?, server: String, conn: Conn, db: String, table: String?, where_: String?, orderBy: String?, sql: String?,
                        catalog: String = "", projection: String = "") {
        let d = ExportDialog(server: server, conn: conn, db: db, table: table, where_: where_, orderBy: orderBy, sql: sql, catalog: catalog, projection: projection)
        d.present(on: w, size: d.idealSize)
    }

    /// model 不给时按连接的驱动取（自测直接给，不看驱动表）
    init(server: String, conn: Conn, db: String, table: String?, where_: String?, orderBy: String?, sql: String?, catalog: String = "", projection: String = "",
         model: String? = nil) {
        self.server = server; self.conn = conn; self.db = db; self.table = table; self.whereText = where_; self.orderBy = orderBy; self.sql = sql
        self.catalog = catalog; self.projection = projection
        let m = model ?? Store.shared.server(server)?.driver(conn.driver)?.model ?? "relational"
        self.model = m
        formats = m == "relational" ? ["csv", "tsv", "xlsx", "json", "sql", "markdown"] : ["csv", "tsv", "xlsx", "json", "ndjson", "markdown"]
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private static func trimmed(_ s: String?) -> String { (s ?? "").trimmingCharacters(in: .whitespacesAndNewlines) }

    /// 表数据带了筛选（条件、排序、投影任一项）时才给「范围」
    private var hasFilter: Bool {
        sql == nil && table != nil && !(Self.trimmed(whereText).isEmpty && Self.trimmed(orderBy).isEmpty && Self.trimmed(projection).isEmpty)
    }

    private var selectedFormat: String { formats.indices.contains(format.selected) ? formats[format.selected] : formats[0] }

    override func loadView() {
        format.items = formats.map { tr("dataio.formats." + $0) }
        // 记住的格式不在这个连接的清单里时：关系库默认 CSV，非关系库默认 JSON
        let remembered = ClientSettings.shared.ui("export_format").string ?? ""
        format.selected = formats.firstIndex(of: remembered) ?? formats.firstIndex(of: relational ? "csv" : "json") ?? 0
        format.onChange = { [weak self] _ in self?.update() }
        header.state = .on
        sqlTable.stringValue = table ?? "result"
        for f in [nullText, sqlTable] { f.font = Theme.mono(12) }
        ioFixedWidth(nullText, 200)
        ioFixedWidth(sqlTable, 240)
        ioFixedWidth(maxRows, 120)
        scopeFiltered.state = .on
        for b in [scopeFiltered, scopeAll] { b.target = self; b.action = #selector(scopeChanged(_:)) }
        let w = Self.trimmed(whereText).replacingOccurrences(of: "\n", with: " ")
        condition.stringValue = w.isEmpty ? "" : (relational ? "WHERE " : "") + w
        condition.toolTip = condition.stringValue
        condition.setContentCompressionResistancePriority(.init(1), for: .horizontal)

        let form = IOForm()
        form.row(tr("dataio.format"), format, help: tr("dataio.exportHint"))
        if hasFilter {
            scopeRow = form.row(tr("dataio.scope"), hstack([scopeFiltered, scopeAll], spacing: 14))
            conditionRow = form.row("", condition, fill: true)
        }
        headerRow = form.row("", header)
        nullRow = form.row(tr("dataio.nullText"), nullText)
        if formats.contains("sql") { sqlRow = form.row(tr("dataio.sqlTable"), sqlTable) }
        form.row(tr("dataio.maxRows"), maxRows)
        form.row(tr("dataio.filename"), filename, fill: true)
        form.finish()
        formStack = form.stack

        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("table.export"), primary: true) { [weak self] in self?.run() }
        okBtn = ok
        let title = table != nil && sql == nil ? tr("dataio.exportTitle", ["name": table!]) : tr("dataio.exportResultTitle")
        view = ioBackground(layout(title: title, content: ioPage([form.stack]), buttons: [cancel, ok], message: msg))
        update()
    }

    /// 各格式用得上的选项（同网页版）：表头只有 CSV / TSV / Excel；NULL 写成 JSON、NDJSON、SQL 用不上；INSERT 的表名只有 SQL。
    /// 条件只在「当前筛选条件」且有条件时显示。
    private func update() {
        let f = selectedFormat
        headerRow?.isHidden = !["csv", "tsv", "xlsx"].contains(f)
        nullRow?.isHidden = ["json", "sql", "ndjson"].contains(f)
        sqlRow?.isHidden = f != "sql"
        let showCond = scopeFiltered.state == .on && !condition.stringValue.isEmpty
        conditionRow?.isHidden = !showCond
        // 条件紧跟在范围下面
        if let r = scopeRow { formStack?.setCustomSpacing(showCond ? 4 : 10, after: r) }
        fitWindow()
    }

    @objc private func scopeChanged(_ b: NSButton) {
        scopeFiltered.state = b === scopeFiltered ? .on : .off
        scopeAll.state = b === scopeAll ? .on : .off
        update()
    }

    /// 内容需要的大小（宽度固定）
    var idealSize: NSSize {
        view.layoutSubtreeIfNeeded()
        return NSSize(width: Self.width, height: ceil(view.fittingSize.height))
    }

    /// 窗口高度跟内容走（切换格式时选项行增减；系统的导出面板也是这样）
    private func fitWindow() {
        guard let w = view.window else { return }
        let h = idealSize.height
        let cur = w.contentRect(forFrameRect: w.frame)
        guard abs(cur.height - h) > 0.5 else { return }
        let target = w.frameRect(forContentRect: NSRect(x: 0, y: 0, width: cur.width, height: h))
        var f = w.frame
        f.origin.y += f.height - target.height
        f.size.height = target.height
        w.setFrame(f, display: true, animate: w.isVisible)
    }

    private func show(_ text: String, kind: String = "error") {
        msg.show(text, kind: kind)
        fitWindow()
    }

    /// 只供自测：选一种格式
    func selfTestSelect(format f: String) {
        _ = view
        if let i = formats.firstIndex(of: f) { format.selected = i; update() }
    }

    /// POST /export 的请求体（同网页版：筛选只在「当前筛选条件」时带；SQL 格式带 INSERT 的表名）
    func requestBody() -> JSON {
        _ = view
        let f = selectedFormat
        var body: JSON = ["db": JSON(db), "format": JSON(f), "header": JSON(header.state == .on), "null_text": JSON(nullText.stringValue)]
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        if let s = sql { body["sql"] = JSON(s) } else {
            body["table"] = JSON(table ?? "")
            if hasFilter && scopeFiltered.state == .on {
                body["where"] = JSON(whereText ?? ""); body["order_by"] = JSON(orderBy ?? "")
                if !Self.trimmed(projection).isEmpty { body["projection"] = JSON(projection) }
            }
        }
        if f == "sql" { body["sql_table"] = JSON(Self.trimmed(sqlTable.stringValue).isEmpty ? (table ?? "result") : Self.trimmed(sqlTable.stringValue)) }
        if let n = Int(maxRows.stringValue.trimmingCharacters(in: .whitespaces)), n > 0 { body["max_rows"] = JSON(n) }
        if !filename.stringValue.trimmingCharacters(in: .whitespaces).isEmpty { body["filename"] = JSON(filename.stringValue.trimmingCharacters(in: .whitespaces)) }
        return body
    }

    /// 只供自测：切到「整张表」
    func selfTestScopeAll() {
        _ = view
        scopeChanged(scopeAll)
    }

    private func run() {
        let f = selectedFormat
        ClientSettings.shared.setUI("export_format", JSON(f))
        let body = requestBody()
        okBtn?.isEnabled = false
        show(tr("dataio.exporting"), kind: "info")
        Task {
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/export", body)
                let w = parentWindow
                dismiss()
                FileOps.saveDownload(server: server, url: r["url"].str, filename: r["filename"].string ?? "export.\(f)", window: w)
            } catch {
                okBtn?.isEnabled = true
                show(errorText(error))
            }
        }
    }
}

// MARK: - 导出 SQL 文件（整库 / 部分表）

final class DumpExportDialog: SheetController, NSTableViewDataSource, NSTableViewDelegate {
    let server: String, conn: Conn, db: String, preset: [String]?
    private var objects: [(name: String, view: Bool)] = []
    private var picked = Set<String>()
    private let list = NSTableView()
    private let countLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let both = NSButton(radioButtonWithTitle: tr("dataio.both"), target: nil, action: nil)
    private let structure = NSButton(radioButtonWithTitle: tr("dataio.structureOnly"), target: nil, action: nil)
    private let dataOnly = NSButton(radioButtonWithTitle: tr("dataio.dataOnly"), target: nil, action: nil)
    private let extended = NSButton(checkboxWithTitle: tr("dataio.extendedInsert"), target: nil, action: nil)
    private let drop = NSButton(checkboxWithTitle: tr("dataio.includeDrop"), target: nil, action: nil)
    private let createDB = NSButton(checkboxWithTitle: tr("dataio.createDatabase"), target: nil, action: nil)
    private let definer = NSButton(checkboxWithTitle: tr("dataio.keepDefiner"), target: nil, action: nil)
    private let gzip = NSButton(checkboxWithTitle: tr("dataio.gzip"), target: nil, action: nil)
    private let msg = MessageBar()
    private var mysql: Bool { (Store.shared.server(server).map { dialectOf($0.language(of: conn)) } ?? "mysql") == "mysql" }

    static func present(on w: NSWindow?, server: String, conn: Conn, db: String, tables: [String]? = nil) {
        DumpExportDialog(server: server, conn: conn, db: db, preset: tables).present(on: w, size: NSSize(width: 560, height: 560))
    }

    init(server: String, conn: Conn, db: String, preset: [String]?) {
        self.server = server; self.conn = conn; self.db = db; self.preset = preset
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let col = NSTableColumn(identifier: .init("o"))
        list.addTableColumn(col)
        list.headerView = nil
        list.rowHeight = Theme.s(22)
        list.dataSource = self
        list.delegate = self
        list.style = .plain
        let scroll = NSScrollView()
        scroll.documentView = list
        scroll.hasVerticalScroller = true
        scroll.borderType = .bezelBorder
        scroll.translatesAutoresizingMaskIntoConstraints = false
        scroll.heightAnchor.constraint(equalToConstant: 200).isActive = true
        let allBtn = Button(title: tr("dataio.selectAll")) { [weak self] in self?.pickAll(true) }
        let noneBtn = Button(title: tr("dataio.selectNone")) { [weak self] in self?.pickAll(false) }
        for b in [allBtn, noneBtn] { b.controlSize = .small }
        both.state = .on
        for b in [both, structure, dataOnly] { b.target = self; b.action = #selector(contentChanged(_:)) }
        extended.state = .on; drop.state = .on
        let opts = vstack([extended, drop] + (mysql ? [createDB, definer] : []) + [gzip], spacing: 6)
        extended.toolTip = tr("dataio.extendedInsertHelp")
        drop.toolTip = tr("dataio.includeDropHelp")
        definer.toolTip = tr("dataio.keepDefinerHelp")
        let content = vstack([
            hstack([NSTextField.label(tr("dataio.content") + "：", font: Theme.font), both, structure, dataOnly], spacing: 10),
            hstack([NSTextField.label(tr("dataio.objects"), font: Theme.boldFont), spacer(), countLabel, allBtn, noneBtn], spacing: 6),
            scroll, opts,
        ], spacing: 10)
        for x in content.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true }
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("table.export"), primary: true) { [weak self] in self?.run() }
        view = layout(title: tr("dataio.dumpTitle", ["db": db]), content: content, buttons: [cancel, ok], message: msg)
        Task {
            do {
                let r = try await API.get(server, "/connections/\(conn.id)/databases/\(API.seg(db))/objects")
                objects = r["tables"].arrayValue.map { ($0["name"].str, false) } + r["views"].arrayValue.map { ($0["name"].str, true) }
                let pre = preset ?? objects.map { $0.name }
                picked = Set(pre.filter { n in objects.contains { $0.name == n } })
                list.reloadData()
                updateCount()
                if objects.isEmpty { msg.show(tr("dataio.noObjects"), kind: "info") }
            } catch { msg.show(errorText(error)) }
        }
    }

    @objc private func contentChanged(_ b: NSButton) { for x in [both, structure, dataOnly] { x.state = x === b ? .on : .off } }

    private func pickAll(_ on: Bool) { picked = on ? Set(objects.map { $0.name }) : []; list.reloadData(); updateCount() }
    private func updateCount() { countLabel.stringValue = tr("dataio.selectedN", ["n": String(picked.count), "total": String(objects.count)]) }

    func numberOfRows(in tableView: NSTableView) -> Int { objects.count }
    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let o = objects[row]
        let b = NSButton(checkboxWithTitle: o.name, target: self, action: #selector(toggle(_:)))
        b.state = picked.contains(o.name) ? .on : .off
        b.identifier = .init(o.name)
        b.image = Icons.image(o.view ? "view" : "table", size: 13)
        b.imagePosition = .imageLeading
        let cell = NSTableCellView()
        cell.pin(b, insets: NSEdgeInsets(top: 1, left: 4, bottom: 1, right: 4))
        return cell
    }
    @objc private func toggle(_ b: NSButton) {
        guard let n = b.identifier?.rawValue else { return }
        if b.state == .on { picked.insert(n) } else { picked.remove(n) }
        updateCount()
    }

    private func run() {
        guard !picked.isEmpty else { msg.show(tr("dataio.mustSelect")); return }
        var body: JSON = ["databases": JSON([mysql ? db : "main"]), "no_data": JSON(structure.state == .on), "no_structure": JSON(dataOnly.state == .on),
                          "no_drop": JSON(drop.state != .on), "extended_insert": JSON(extended.state == .on), "gzip": JSON(gzip.state == .on)]
        if mysql { body["create_database"] = JSON(createDB.state == .on); body["keep_definer"] = JSON(definer.state == .on) }
        if picked.count != objects.count { body["tables"] = JSON(objects.map { $0.name }.filter { picked.contains($0) }) }
        msg.show(tr("dataio.exporting"), kind: "info")
        Task {
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/dump/export", body)
                let w = parentWindow
                dismiss()
                FileOps.saveDownload(server: server, url: r["url"].str, filename: r["filename"].string ?? "\(db).sql", window: w)
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 导入数据

/// 导入数据，同网页版 ImportDialog 的三步：选择文件（上传到 /import/preview，拿到预览与 import_id）→ 列映射 / 选项 → 完成（POST /import/run）。
/// 关系库：CSV / TSV / Excel 按列映射写入表，分批事务，出错时全部撤销或跳过出错的行。
/// 非关系库另外接受 JSON（文档数组）与 NDJSON（每行一篇）：文档原样写入、不需要映射，第二步只有选项；表格文件按字段映射，
/// 映射目标是集合里已有的顶层字段加上文件表头里的新字段。文档库一般不能整体撤销：出错时停止（已导入的保留）或跳过出错的文档。
final class ImportDialog: SheetController {
    /// 导入目标的一列（关系库的列 / 文档的字段）
    struct Target { var name: String; var type: String; var generated = false }

    static let size = NSSize(width: 720, height: 580)

    let server: String, conn: Conn, db: String, table: String
    /// 有 catalog 层的驱动（PostgreSQL 显示全部数据库时）用
    let catalog: String
    let onDone: () -> Void
    /// 驱动的数据模型：relational / document / search / keyvalue
    let model: String
    private var relational: Bool { model == "relational" }
    /// 自测直接给的结构（关系库 TableInfo / 非关系库 CollectionInfo），有它就不取
    private let structure: JSON?

    private var step = 1
    private var columns: [Target] = []
    /// 映射目标：关系库为表的列；文档库为已有字段加上文件表头里的新字段
    private var targets: [Target] = []
    private var mapping: [String: Int] = [:]
    private var preview: JSON = .null
    private var fileURL: URL?
    private var fileName = ""
    private var fileSize = 0
    private var sheet = ""
    private var uploading = false
    private var busy = false
    private var result: JSON = .null

    // 跨步骤保留状态的控件
    private let steps = NSStackView()
    private let page = NSView()
    private let buttons = NSStackView()
    private let msg = MessageBar()
    private let header = NSButton(checkboxWithTitle: tr("dataio.hasHeader"), target: nil, action: nil)
    private let sheetPopup = NSPopUpButton()
    private let emptyNull = NSButton(checkboxWithTitle: tr("dataio.emptyAsNull"), target: nil, action: nil)
    private let nullMarker = NSTextField.input("", placeholder: tr("dataio.nullMarkerPh"))
    private let stopOnError: NSButton
    private let skipErrors: NSButton
    private let previewTable = PreviewTable()
    private let mapTable = EditTable()
    private lazy var previewBox = ioBordered(previewTable)
    private lazy var mapBox = ioBordered(mapTable)
    private let spin = spinner()
    private weak var nextBtn: NSButton?
    private weak var runBtn: NSButton?
    private var cancelBtn: NSButton?

    static func present(on w: NSWindow?, server: String, conn: Conn, db: String, table: String, catalog: String = "", onDone: @escaping () -> Void) {
        ImportDialog(server: server, conn: conn, db: db, table: table, catalog: catalog, onDone: onDone).present(on: w, size: size)
    }

    /// model、structure 只供自测（不看驱动表、不取结构）；正式使用时不给
    init(server: String, conn: Conn, db: String, table: String, catalog: String = "", model: String? = nil, structure: JSON? = nil,
         onDone: @escaping () -> Void) {
        self.server = server; self.conn = conn; self.db = db; self.table = table; self.catalog = catalog; self.onDone = onDone
        let m = model ?? Store.shared.server(server)?.driver(conn.driver)?.model ?? "relational"
        self.model = m
        self.structure = structure
        // 出错时：关系库是事务（全部撤销 / 跳过出错的行），文档库不能整体撤销（停止 / 跳过出错的文档）
        stopOnError = NSButton(radioButtonWithTitle: tr(m == "relational" ? "dataio.rollbackAll" : "dataio.stopOnErrorDocs"), target: nil, action: nil)
        skipErrors = NSButton(radioButtonWithTitle: tr(m == "relational" ? "dataio.skipBadRows" : "dataio.skipBadDocs"), target: nil, action: nil)
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 上传的是 JSON / NDJSON 文档（原样写入，不需要映射）
    private var isDocFile: Bool { ["json", "ndjson"].contains(preview["format"].str) }
    private var hasPreview: Bool { !preview["import_id"].str.isEmpty }
    private var mappedCount: Int { targets.filter { !$0.generated && (mapping[$0.name] ?? -1) >= 0 }.count }

    /// 文件的列：表格文件按表头（没有表头或表头为空时「第 n 列」）；JSON 文档为字段并集
    private var fileCols: [String] {
        if isDocFile { return preview["fields"].stringArray }
        let s = preview["sample"].arrayValue.map { $0.arrayValue.map { $0.str } }
        let n = s.map { $0.count }.max() ?? 0
        let first = s.first ?? []
        return (0..<n).map { i in header.state == .on && i < first.count && !first[i].isEmpty ? first[i] : tr("dataio.colN", n: i + 1) }
    }

    /// 预览的前 8 行：表格文件去掉表头；JSON 文档按字段取值（字符串原样，其余写成紧凑 JSON，文档没有的字段为空）
    private var sampleRows: [[String]] {
        if isDocFile {
            let fields = preview["fields"].stringArray
            return preview["docs"].arrayValue.prefix(8).map { d in
                fields.map { f -> String in
                    guard let v = d.object?[f] else { return "" }
                    if case .string(let s) = v { return s }
                    let s = v.encoded()
                    return s.count > 200 ? String(s.prefix(200)) + "…" : s
                }
            }
        }
        let start = header.state == .on ? 1 : 0
        return Array(preview["sample"].arrayValue.dropFirst(start).prefix(8).map { $0.arrayValue.map { $0.str } })
    }

    override func loadView() {
        steps.orientation = .horizontal
        steps.spacing = 8
        buttons.orientation = .horizontal
        buttons.spacing = 8
        header.state = .on
        header.target = self
        header.action = #selector(headerChanged)
        emptyNull.state = .on
        sheetPopup.target = self
        sheetPopup.action = #selector(sheetChanged)
        nullMarker.font = Theme.mono(12)
        ioFixedWidth(nullMarker, 200)
        stopOnError.state = .on
        for b in [stopOnError, skipErrors] { b.target = self; b.action = #selector(policyChanged(_:)) }
        mapTable.cols = [
            .init(id: "col", title: relational ? tr("dataio.tableColumn") : tr("structure.field"), width: 230, kind: .mono, enabled: { _ in false }),
            .init(id: "type", title: tr("designer.col.type"), width: 170, kind: .label),
            .init(id: "src", title: tr("dataio.fileColumn"), width: 240, kind: .popup, options: { [weak self] in
                [("-1", tr("dataio.skipColumn"))] + (self?.fileCols ?? []).enumerated().map { (String($0.offset), $0.element) }
            }, enabled: { [weak self] r in !(self?.target(r)?.generated ?? true) }),
        ]
        mapTable.count = { [weak self] in self?.targets.count ?? 0 }
        mapTable.get = { [weak self] r, id in
            guard let self, let t = target(r) else { return .null }
            switch id {
            case "col": return JSON(t.name)
            case "type":
                guard t.generated else { return JSON(t.type) }
                return JSON(t.type.isEmpty ? tr("dataio.generated") : t.type + " · " + tr("dataio.generated"))
            default: return JSON(String(mapping[t.name] ?? -1))
            }
        }
        mapTable.set = { [weak self] r, _, v in
            guard let self, let t = target(r) else { return }
            mapping[t.name] = Int(v.str) ?? -1
            updateButtons()
        }
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        cancelBtn = cancel

        let content = vstack([steps, page], spacing: 18)
        page.translatesAutoresizingMaskIntoConstraints = false
        page.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        page.setContentHuggingPriority(.init(1), for: .vertical)
        content.setHuggingPriority(.init(1), for: .vertical)
        view = ioBackground(layout(title: tr("dataio.importTitle", ["name": table]), content: content, buttons: [buttons], message: msg))
        render()
        if let s = structure { setStructure(s) } else { Task { await loadStructure() } }
    }

    private func target(_ r: Int) -> Target? { targets.indices.contains(r) ? targets[r] : nil }

    /// 取表的列 / 集合的字段
    private func loadStructure() async {
        var q: [String: String] = [:]
        if !catalog.isEmpty { q["catalog"] = catalog }
        do {
            let s = try await API.get(server, "/connections/\(conn.id)/databases/\(API.seg(db))/tables/\(API.seg(table))", q)
            setStructure(s)
        } catch {
            // 文档库：新集合或取不到结构时没有已有字段，按文件表头新建字段（同网页版，不报错）
            if relational { msg.show(errorText(error)) }
        }
    }

    private func setStructure(_ s: JSON) {
        if relational {
            columns = s["columns"].arrayValue.map { Target(name: $0["name"].str, type: $0["type"].str, generated: !$0["generated"].str.isEmpty) }
        } else {
            // 集合里已有的顶层字段（嵌套字段 a.b 不单独映射）
            columns = s["fields"].arrayValue.filter { !$0["name"].str.contains(".") }
                .map { Target(name: $0["name"].str, type: ($0["types"].object?.keys ?? []).joined(separator: " | ")) }
        }
        remap()
        render()
    }

    /// 映射目标：关系库为表的列；文档库为已有字段加上文件表头里的新字段（有表头时）
    private func refreshTargets() {
        var out = columns
        if !relational && !isDocFile && header.state == .on {
            for h in preview["sample"][0].arrayValue.map({ $0.str.trimmingCharacters(in: .whitespaces) }) where !h.isEmpty && !out.contains(where: { $0.name == h }) {
                out.append(Target(name: h, type: ""))
            }
        }
        targets = out
    }

    /// 按名称自动对应（同网页版 autoMapping）：有表头时先忽略大小写精确匹配，再去掉空白、下划线、连字符、点后匹配，
    /// 同一个文件列只对应一次；没有表头时按位置。JSON 文档不需要映射。
    private func remap() {
        refreshTargets()
        mapping = [:]
        guard hasPreview, !isDocFile else { return }
        let names = targets.filter { !$0.generated }.map { $0.name }
        let hasHeader = header.state == .on
        let head = hasHeader ? preview["sample"][0].arrayValue.map { $0.str } : []
        let count = fileCols.count
        for c in names { mapping[c] = -1 }
        guard hasHeader else {
            for (i, c) in names.enumerated() where i < count { mapping[c] = i }
            return
        }
        var used = Set<Int>()
        func pass(_ key: (String) -> String) {
            // 文件表头先算好归一后的键，下面的闭包只捕获数组（不捕获 key 函数，较新的编译器会判成跨隔离域传递）
            let headKeys = head.map(key)
            for c in names where (mapping[c] ?? -1) < 0 {
                let k = key(c)
                if let i = head.indices.first(where: { !used.contains($0) && headKeys[$0] == k }) {
                    mapping[c] = i
                    used.insert(i)
                }
            }
        }
        pass { $0.trimmingCharacters(in: .whitespaces).lowercased() }
        pass { $0.trimmingCharacters(in: .whitespaces).lowercased().replacingOccurrences(of: "[\\s_\\-.]+", with: "", options: .regularExpression) }
    }

    // MARK: 各步

    private func render() {
        renderSteps()
        page.subviews.forEach { $0.removeFromSuperview() }
        let p: NSView
        switch step {
        case 1: p = filePage()
        case 2: p = isDocFile ? optionsPage() : mappingPage()
        default: p = resultPage()
        }
        page.pin(p)
        renderButtons()
    }

    /// 步骤条：当前步实心、已完成的打勾（同还原向导的样子）
    private func renderSteps() {
        steps.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let names = ["stepFile", isDocFile ? "stepOptions" : "stepMap", "stepDone"]
        let accent = Palette.color("accent")
        for (i, k) in names.enumerated() {
            let n = i + 1
            if n > 1 { steps.addArrangedSubview(NSImageView(image: Icons.image("chevron-right", size: Theme.s(11), color: .tertiaryLabelColor))) }
            let on = n == step, done = n < step
            let dot = ColorView(color: on ? accent : (done ? accent.withAlphaComponent(0.16) : NSColor.labelColor.withAlphaComponent(0.08)))
            dot.cornerRadius = 9
            dot.translatesAutoresizingMaskIntoConstraints = false
            dot.widthAnchor.constraint(equalToConstant: 18).isActive = true
            dot.heightAnchor.constraint(equalToConstant: 18).isActive = true
            if done {
                let im = NSImageView(image: Icons.image("check", size: 11, color: accent))
                im.translatesAutoresizingMaskIntoConstraints = false
                dot.addSubview(im)
                im.centerXAnchor.constraint(equalTo: dot.centerXAnchor).isActive = true
                im.centerYAnchor.constraint(equalTo: dot.centerYAnchor).isActive = true
            } else {
                let badge = NSTextField.label("\(n)", font: .monospacedDigitSystemFont(ofSize: 11, weight: .semibold), color: on ? .white : .secondaryLabelColor)
                badge.alignment = .center
                dot.pin(badge, insets: NSEdgeInsets(top: 1, left: 0, bottom: 1, right: 0))
            }
            let label = NSTextField.label(tr("dataio." + k), font: on ? Theme.boldFont : Theme.font, color: on ? .labelColor : .secondaryLabelColor)
            steps.addArrangedSubview(hstack([dot, label], spacing: 6))
        }
    }

    /// 文件名与大小
    private func fileInfo() -> [NSView] {
        guard !fileName.isEmpty else { return [] }
        let name = NSTextField.label(fileName, font: Theme.font)
        name.lineBreakMode = .byTruncatingMiddle
        name.toolTip = fileName
        name.setContentCompressionResistancePriority(.init(10), for: .horizontal)
        var out: [NSView] = [name]
        if fileSize > 0 { out.append(NSTextField.label(Format.bytes(Double(fileSize)), font: Theme.smallFont, color: .secondaryLabelColor)) }
        return out
    }

    /// 可选的文件类型（非关系库另外接受 JSON / NDJSON）
    private var fileTypes: [String] { relational ? ["csv", "tsv", "txt", "xlsx"] : ["json", "ndjson", "jsonl", "csv", "tsv", "txt", "xlsx"] }

    /// 第一步：还没有预览时整页是拖放区（图标、选择文件、说明气泡，上传中显示文件名与转圈）；
    /// 上传后是文件、表格文件的选项（有没有表头、工作表）与预览
    private func filePage() -> NSView {
        let choose = Button(title: tr("dataio.chooseFile") + "…") { [weak self] in self?.pick() }
        choose.isEnabled = !uploading
        if uploading { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
        let help = relational ? tr("dataio.importFileTypes") : tr("dataio.importFileTypesDocs")
        guard hasPreview else {
            var lines: [NSView] = [NSImageView(image: Icons.image("upload", size: Theme.s(30), color: .tertiaryLabelColor)),
                                   hstack([choose, InfoButton(help)], spacing: 4)]
            if !fileName.isEmpty { lines.append(hstack(fileInfo() + (uploading ? [spin] : []), spacing: 8)) }
            let inner = vstack(lines, spacing: 12, align: .centerX)
            let zone = DropZone(content: inner, types: fileTypes) { [weak self] url in self?.use(url) }
            zone.isEnabled = !uploading
            return ioPage([zone], flexible: zone)
        }
        let form = IOForm()
        form.row(tr("dataio.file"), hstack([choose] + fileInfo() + (uploading ? [spin] : []), spacing: 8), help: help)
        header.isEnabled = !uploading
        sheetPopup.isEnabled = !uploading
        if !isDocFile {
            form.row("", header)
            let sheets = preview["sheets"].stringArray
            if !sheets.isEmpty {
                sheetPopup.removeAllItems()
                sheetPopup.addItems(withTitles: sheets)
                sheetPopup.selectItem(withTitle: sheet)
                form.row(tr("dataio.sheet"), sheetPopup)
            }
        }
        form.finish()
        return withPreview(form.stack)
    }

    /// 表单下面接文件预览（JSON 文档为字段并集与前几篇的值）
    private func withPreview(_ top: NSView) -> NSView {
        let rows = sampleRows
        previewTable.set(columns: fileCols, rows: rows)
        let head = NSTextField.label(tr("dataio.preview", n: rows.count), font: Theme.boldFont)
        let p = ioPage([top, head, previewBox], flexible: previewBox)
        p.setCustomSpacing(18, after: top)
        p.setCustomSpacing(6, after: head)
        return p
    }

    /// 第二步（表格文件）：列映射与选项
    private func mappingPage() -> NSView {
        let auto = Button(title: tr("dataio.autoMap")) { [weak self] in
            self?.remap()
            self?.mapTable.reload()
            self?.updateButtons()
        }
        auto.controlSize = .small
        auto.font = Theme.smallFont
        let head = hstack([NSTextField.label(tr("dataio.mapping"), font: Theme.boldFont), spacer(), auto], spacing: 8)
        mapTable.reload()
        let form = IOForm()
        form.row("", emptyNull)
        form.row(tr("dataio.nullMarker"), nullMarker)
        form.row(tr("dataio.errorPolicy"), hstack([stopOnError, skipErrors], spacing: 14))
        form.finish()
        let p = ioPage([head, mapBox, form.stack], flexible: mapBox)
        p.setCustomSpacing(6, after: head)
        p.setCustomSpacing(16, after: mapBox)
        return p
    }

    /// 第二步（JSON / NDJSON）：文档原样写入，只有出错时怎么办；下面是将原样写入的文档预览
    private func optionsPage() -> NSView {
        let form = IOForm()
        form.row(tr("dataio.file"), hstack(fileInfo(), spacing: 8), help: tr("dataio.docsAsIs"))
        form.row(tr("dataio.errorPolicy"), hstack([stopOnError, skipErrors], spacing: 14))
        form.finish()
        return withPreview(form.stack)
    }

    /// 第三步：结果（文档库按「篇」）、耗时、出错的行
    private func resultPage() -> NSView {
        let n = String(result["inserted"].intValue), f = result["failed"].intValue
        let text = relational
            ? (f > 0 ? tr("dataio.importedWithFailed", ["n": n, "f": String(f)]) : tr("dataio.imported", ["n": n]))
            : (f > 0 ? tr("dataio.importedDocsWithFailed", ["n": n, "f": String(f)]) : tr("dataio.importedDocs", ["n": n]))
        let color = Palette.color(f > 0 ? "warning" : "success")
        let icon = NSImageView(image: Icons.image(f > 0 ? "warning" : "success", size: Theme.s(22), color: color))
        let big = NSTextField.label(text, font: .systemFont(ofSize: Theme.s(15), weight: .semibold))
        let dur = NSTextField.label(tr("dataio.duration", ["ms": String(result["duration_ms"].intValue)]), font: Theme.smallFont, color: .secondaryLabelColor)
        let top = hstack([icon, vstack([big, dur], spacing: 3), spacer()], spacing: 12)
        let errs = result["errors"].stringArray
        guard !errs.isEmpty else { return ioPage([top]) }
        let sv = NSTextView.scrollableTextView()
        sv.drawsBackground = false
        sv.borderType = .noBorder
        if let tv = sv.documentView as? NSTextView {
            tv.isEditable = false
            tv.drawsBackground = false
            tv.textContainerInset = NSSize(width: 6, height: 6)
            // 每条错误一段，段间留一点距离（长错误折行后也分得清）
            let ps = NSMutableParagraphStyle()
            ps.paragraphSpacing = 6
            tv.textStorage?.setAttributedString(NSAttributedString(string: errs.joined(separator: "\n"), attributes: [
                .font: Theme.mono(11.5), .foregroundColor: Palette.color("danger"), .paragraphStyle: ps]))
        }
        let box = ioBordered(sv, fill: .textBackgroundColor)
        let p = ioPage([top, NSTextField.label(tr("dataio.importErrors"), font: Theme.boldFont), box], flexible: box)
        p.setCustomSpacing(20, after: top)
        p.setCustomSpacing(6, after: p.arrangedSubviews[1])
        return p
    }

    private func renderButtons() {
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        switch step {
        case 1:
            let next = Button(title: tr("common.next"), primary: true) { [weak self] in self?.go(2) }
            nextBtn = next
            if let c = cancelBtn { buttons.addArrangedSubview(c) }
            buttons.addArrangedSubview(next)
        case 2:
            let back = Button(title: tr("common.back")) { [weak self] in self?.go(1) }
            let run = Button(title: tr("dataio.doImport"), primary: true) { [weak self] in self?.run() }
            runBtn = run
            if let c = cancelBtn { buttons.addArrangedSubview(c) }
            buttons.addArrangedSubview(back)
            buttons.addArrangedSubview(run)
        default:
            let done = Button(title: tr("common.done"), primary: true) { [weak self] in self?.dismiss() }
            buttons.addArrangedSubview(done)
        }
        updateButtons()
    }

    private func updateButtons() {
        nextBtn?.isEnabled = hasPreview && !uploading
        runBtn?.isEnabled = !busy && hasPreview && (isDocFile || mappedCount > 0)
        cancelBtn?.isEnabled = !busy
        for b in buttons.arrangedSubviews { if let b = b as? NSButton, b !== runBtn, b !== nextBtn, b !== cancelBtn { b.isEnabled = !busy } }
    }

    private func go(_ n: Int) {
        guard !busy else { return }
        msg.clear()
        step = n
        render()
    }

    // MARK: 文件

    private func pick() {
        FileOps.chooseFile(types: fileTypes, window: view.window) { [weak self] url in self?.use(url) }
    }

    /// 换一个文件：清掉旧预览，上传新的
    private func use(_ url: URL) {
        guard !uploading, !busy else { return }
        fileURL = url
        fileName = url.lastPathComponent
        fileSize = (try? FileManager.default.attributesOfItem(atPath: url.path)[.size] as? Int) ?? 0
        sheet = ""
        preview = .null
        upload()
    }

    @objc private func sheetChanged() {
        guard let s = sheetPopup.titleOfSelectedItem, s != sheet else { return }
        sheet = s
        upload()
    }

    @objc private func headerChanged() {
        remap()
        render()
    }

    @objc private func policyChanged(_ b: NSButton) {
        stopOnError.state = b === stopOnError ? .on : .off
        skipErrors.state = b === skipErrors ? .on : .off
    }

    /// 上传到 /import/preview（multipart，经核心 file.upload），拿到预览与 import_id
    private func upload() {
        guard let url = fileURL else { return }
        uploading = true
        msg.clear()
        render()
        let op = Activity.shared.begin(url.lastPathComponent)
        Task { [weak self] in
            defer { Activity.shared.end(op) }
            guard let self else { return }
            do {
                var p: JSON = ["server": JSON(server), "path": JSON("/api/v1/connections/\(conn.id)/import/preview"), "file": JSON(url.path), "field": "file", "op": JSON(op)]
                if !sheet.isEmpty { p["form"] = ["sheet": JSON(sheet)] }
                let r = try await Core.shared.call("file.upload", p)
                loaded(r)
            } catch {
                uploading = false
                preview = .null
                msg.show(errorText(error))
                render()
            }
        }
    }

    /// 拿到预览：第一次带工作表时选第一个，按名称自动对应
    private func loaded(_ r: JSON) {
        preview = r
        uploading = false
        if sheet.isEmpty, let first = r["sheets"].stringArray.first { sheet = first }
        remap()
        render()
    }

    /// 只供自测：当作文件已上传（preview 同 /import/preview 的返回），停在第 step 步；result 给了就停在完成页
    func selfTestLoaded(file: String, size: Int, preview r: JSON, step n: Int, result res: JSON = .null) {
        _ = view
        fileName = file
        fileSize = size
        loaded(r)
        result = res
        step = res.isNull ? n : 3
        render()
    }

    // MARK: 执行

    /// POST /import/run 的请求体（同网页版）：只带对应上的列；JSON 文档没有映射
    func requestBody() -> JSON {
        var m = JSONObject()
        if !isDocFile { for t in targets where !t.generated { if let i = mapping[t.name], i >= 0 { m[t.name] = JSON(i) } } }
        var body: JSON = ["import_id": preview["import_id"], "db": JSON(db), "table": JSON(table), "sheet": JSON(sheet),
                          "header": JSON(header.state == .on), "mapping": .object(m), "empty_as_null": JSON(emptyNull.state == .on),
                          "null_text": JSON(nullMarker.stringValue), "skip_errors": JSON(skipErrors.state == .on)]
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        return body
    }

    /// 只供自测：映射目标（字段名、类型）与当前映射
    var selfTestTargets: [Target] { targets }
    var selfTestMapping: [String: Int] { mapping }

    private func run() {
        guard hasPreview, !busy else { return }
        if !isDocFile && mappedCount == 0 { msg.show(tr("dataio.noMapping")); return }
        let body = requestBody()
        busy = true
        updateButtons()
        msg.show(tr("dataio.importing"), kind: "info")
        Task { [weak self] in
            guard let self else { return }
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/import/run", body)
                busy = false
                result = r
                msg.clear()
                step = 3
                render()
                onDone()
            } catch let e as CoreError where e.code == "import_expired" {
                // 服务端的临时文件过期了：回到第一步重新选文件
                busy = false
                preview = .null
                fileURL = nil
                fileName = ""
                fileSize = 0
                sheet = ""
                step = 1
                render()
                msg.show(tr("dataio.expired"))
            } catch {
                busy = false
                msg.show(errorText(error))
                updateButtons()
            }
        }
    }

    /// 第一步的拖放区：虚线圆角框，中间放图标与按钮；把文件（可选的类型）拖进来等于选了它
    private final class DropZone: NSView {
        private let types: [String]
        private let onFile: (URL) -> Void
        var isEnabled = true
        private var hovering = false { didSet { needsDisplay = true } }

        init(content: NSView, types: [String], onFile: @escaping (URL) -> Void) {
            self.types = types
            self.onFile = onFile
            super.init(frame: .zero)
            content.translatesAutoresizingMaskIntoConstraints = false
            addSubview(content)
            NSLayoutConstraint.activate([
                content.centerXAnchor.constraint(equalTo: centerXAnchor),
                content.centerYAnchor.constraint(equalTo: centerYAnchor, constant: -8),
                content.leadingAnchor.constraint(greaterThanOrEqualTo: leadingAnchor, constant: 16),
                content.topAnchor.constraint(greaterThanOrEqualTo: topAnchor, constant: 16),
            ])
            registerForDraggedTypes([.fileURL])
        }
        required init?(coder: NSCoder) { fatalError() }

        override func draw(_ dirtyRect: NSRect) {
            let p = NSBezierPath(roundedRect: bounds.insetBy(dx: 1, dy: 1), xRadius: 8, yRadius: 8)
            let accent = Palette.color("accent")
            if hovering {
                accent.withAlphaComponent(0.08).setFill()
                p.fill()
            }
            (hovering ? accent : NSColor.tertiaryLabelColor).setStroke()
            p.lineWidth = 1.2
            p.setLineDash([5, 4], count: 2, phase: 0)
            p.stroke()
        }

        private func file(_ info: NSDraggingInfo) -> URL? {
            guard isEnabled, let urls = info.draggingPasteboard.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL],
                  urls.count == 1, let u = urls.first, types.contains(u.pathExtension.lowercased()) else { return nil }
            return u
        }

        override func draggingEntered(_ sender: NSDraggingInfo) -> NSDragOperation {
            hovering = file(sender) != nil
            return hovering ? .copy : []
        }
        override func draggingExited(_ sender: NSDraggingInfo?) { hovering = false }
        override func prepareForDragOperation(_ sender: NSDraggingInfo) -> Bool { file(sender) != nil }
        override func performDragOperation(_ sender: NSDraggingInfo) -> Bool {
            hovering = false
            guard let u = file(sender) else { return false }
            onFile(u)
            return true
        }
    }

    /// 导入预览的只读小表格：表头 + 若干行文本，等宽字体，单行截断，悬停看全文；列宽按内容估算
    private final class PreviewTable: NSView, NSTableViewDataSource, NSTableViewDelegate {
        private let table = NSTableView()
        private let scroll = NSScrollView()
        private var rows: [[String]] = []

        override init(frame: NSRect) {
            super.init(frame: frame)
            table.style = .plain
            table.rowSizeStyle = .custom
            table.rowHeight = Theme.s(22)
            table.usesAlternatingRowBackgroundColors = true
            table.columnAutoresizingStyle = .noColumnAutoresizing
            table.allowsColumnReordering = false
            table.allowsColumnSelection = false
            table.selectionHighlightStyle = .none
            table.gridStyleMask = [.solidVerticalGridLineMask]
            table.intercellSpacing = NSSize(width: 0, height: 0)
            table.dataSource = self
            table.delegate = self
            scroll.documentView = table
            scroll.hasVerticalScroller = true
            scroll.hasHorizontalScroller = true
            scroll.autohidesScrollers = true
            scroll.borderType = .noBorder
            pin(scroll)
        }
        required init?(coder: NSCoder) { fatalError() }

        private var cellFont: NSFont { Theme.mono(11.5) }

        func set(columns: [String], rows: [[String]]) {
            self.rows = rows
            for c in table.tableColumns { table.removeTableColumn(c) }
            let hf = NSFont.systemFont(ofSize: Theme.smallSize, weight: .semibold)
            for (i, name) in columns.enumerated() {
                // 列宽：表头与前几行里最宽的，限制在 64～180（多看到几列，长值截断、悬停看全文）
                var w = (name as NSString).size(withAttributes: [.font: hf]).width
                for r in rows where i < r.count { w = max(w, (r[i] as NSString).size(withAttributes: [.font: cellFont]).width) }
                let c = NSTableColumn(identifier: .init(String(i)))
                c.title = name
                c.headerToolTip = name
                c.width = min(180, max(64, ceil(w) + 18))
                c.minWidth = 40
                table.addTableColumn(c)
            }
            table.reloadData()
        }

        func numberOfRows(in tableView: NSTableView) -> Int { rows.count }

        func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
            guard let id = tableColumn?.identifier.rawValue, let i = Int(id), rows.indices.contains(row) else { return nil }
            let text = i < rows[row].count ? rows[row][i] : ""
            let l = NSTextField.label(text.replacingOccurrences(of: "\n", with: " "), font: cellFont)
            l.toolTip = text.count > 24 ? text : nil
            let cell = NSTableCellView()
            l.translatesAutoresizingMaskIntoConstraints = false
            cell.addSubview(l)
            cell.textField = l
            NSLayoutConstraint.activate([
                l.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 8),
                l.trailingAnchor.constraint(lessThanOrEqualTo: cell.trailingAnchor, constant: -8),
                l.centerYAnchor.constraint(equalTo: cell.centerYAnchor),
            ])
            return cell
        }
    }
}

// MARK: - 运行 SQL 文件

final class RunSQLFileDialog: SheetController {
    let server: String, workspace: String, conn: Conn, db: String
    private var fileURL: URL?
    private let fileLabel = NSTextField.label("", font: Theme.font, color: .secondaryLabelColor)
    private let target = NSPopUpButton()
    private let policy = NSPopUpButton()
    private let progress = NSProgressIndicator()
    private let progressLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let result = CodeEditor(lineNumbers: false, editable: false)
    private let msg = MessageBar()
    private let runBtn = Button(title: tr("dataio.run"), primary: true)
    private let cancelBtn = Button(title: tr("common.cancel"))
    private var running = false
    private var runTask: Task<Void, Never>?
    private var mysql: Bool { (Store.shared.server(server).map { dialectOf($0.language(of: conn)) } ?? "mysql") == "mysql" }

    static func present(on w: NSWindow?, server: String, workspace: String, conn: Conn, db: String) {
        RunSQLFileDialog(server: server, workspace: workspace, conn: conn, db: db).present(on: w, size: NSSize(width: 600, height: 470))
    }

    init(server: String, workspace: String, conn: Conn, db: String) {
        self.server = server; self.workspace = workspace; self.conn = conn; self.db = db
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let choose = Button(title: tr("dataio.chooseFile")) { [weak self] in
            FileOps.chooseFile(types: ["sql", "gz"], window: self?.view.window) { url in
                self?.fileURL = url
                self?.fileLabel.stringValue = url.lastPathComponent
                self?.runBtn.isEnabled = true
            }
        }
        policy.addItems(withTitles: [tr("dataio.stopOnError"), tr("dataio.continueOnError")])
        progress.isIndeterminate = false
        progress.minValue = 0
        progress.maxValue = 100
        progress.isHidden = true
        result.isHidden = true
        result.translatesAutoresizingMaskIntoConstraints = false
        result.heightAnchor.constraint(equalToConstant: 150).isActive = true
        // 支持的文件类型放进 i 气泡（界面不铺解释性小字）
        var rows: [[NSView]] = [labeled(tr("dataio.file"), hstack([choose, InfoButton(tr("dataio.fileTypes")), fileLabel], spacing: 8))]
        if mysql { rows.append(labeled(tr("dataio.targetDb"), hstack([target, InfoButton(tr("dataio.targetDbHelp"))], spacing: 4))) }
        rows.append(labeled(tr("dataio.onError"), policy))
        // 固定高度的对话框里多出的高度给末尾的占位，表单的行不被拉开
        let filler = NSView()
        filler.setContentHuggingPriority(.init(1), for: .vertical)
        filler.setContentCompressionResistancePriority(.init(1), for: .vertical)
        let content = vstack([formGrid(rows), progress, progressLabel, result, filler], spacing: 10)
        for x in content.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true }
        cancelBtn.keyEquivalent = "\u{1b}"
        cancelBtn.handler = { [weak self] in
            guard let self else { return }
            if self.running { self.runTask?.cancel() } else { self.dismiss() }
        }
        runBtn.isEnabled = false
        runBtn.handler = { [weak self] in self?.run() }
        view = layout(title: tr("dataio.runTitle"), content: content, buttons: [cancelBtn, runBtn], message: msg)
        if mysql {
            Task {
                if let r = try? await API.get(server, "/connections/\(conn.id)/databases") {
                    for d in r["databases"].arrayValue where !d["system"].boolValue { target.addItem(withTitle: d["name"].str) }
                    target.selectItem(withTitle: db)
                }
            }
        }
        Store.shared.serverEvent.on(self) { [weak self] (sid, t, d) in
            guard let self, sid == self.server, t == "dump_import_progress", d["connection_id"].str == self.conn.id else { return }
            let total = d["total"].double ?? 0, bytes = d["bytes"].double ?? 0
            if total > 0 { self.progress.doubleValue = min(100, bytes / total * 100) }
            var s = tr("dataio.statements", n: d["statements"].intValue)
            if d["errors"].intValue > 0 { s += " · " + tr("dataio.errorsN", n: d["errors"].intValue) }
            if !d["table"].str.isEmpty { s += " · " + tr("dataio.currentTable", ["t": d["table"].str]) }
            self.progressLabel.stringValue = s
        }
    }

    private func run() {
        guard let url = fileURL else { return }
        runTask = Task {
            if conn.isProd {
                guard await Dialogs.confirm(tr("dataio.prodRunTitle"), message: tr("dataio.prodRunHint", ["name": conn.name]), ok: tr("dataio.run"), danger: true, in: view.window) else { return }
            }
            running = true
            runBtn.isEnabled = false
            cancelBtn.title = tr("dataio.cancelRun")
            progress.isHidden = false
            progress.doubleValue = 0
            msg.show(tr("dataio.running"), kind: "info")
            let size = (try? FileManager.default.attributesOfItem(atPath: url.path)[.size] as? Int) ?? 0
            let op = Activity.shared.begin(url.lastPathComponent)
            defer { Activity.shared.end(op) }
            do {
                // 表单字段在文件前面：服务端边读边执行
                let r = try await Core.shared.call("file.upload", [
                    "server": JSON(server), "path": JSON("/api/v1/connections/\(conn.id)/dump/import"), "file": JSON(url.path), "field": "file", "op": JSON(op),
                    "form": ["db": JSON(mysql ? (target.titleOfSelectedItem ?? db) : ""), "continue_on_error": JSON(policy.indexOfSelectedItem == 1 ? "true" : "false"), "size": JSON(String(size))],
                ])
                show(r)
            } catch let e as CoreError {
                msg.show(e.isCanceled ? tr("dataio.aborted") : errorText(e))
                if !e.extra.isNull { show(e.extra) }
            } catch is CancellationError {
                msg.show(tr("dataio.aborted"))
            } catch { msg.show(errorText(error)) }
            running = false
            cancelBtn.title = tr("common.close")
            Sidebar.invalidate(server: server, connection: conn.id)
        }
    }

    private func show(_ r: JSON) {
        let n = r.any("statements", "Statements").intValue, e = r.any("errors", "Errors").intValue
        if r.any("complete", "Complete").bool == false { msg.show(tr("dataio.incomplete")) } else {
            msg.show(e > 0 ? tr("dataio.doneWithErrors", ["n": String(n), "e": String(e)]) : tr("dataio.doneOk", n: n), kind: e > 0 ? "error" : "success")
        }
        let list = r.any("error_list", "ErrorList").arrayValue
        if !list.isEmpty {
            result.isHidden = false
            result.string = list.prefix(200).map { x in
                "#\(x.any("index", "Index").intValue)  " + tr("dataio.errLine") + " \(x.any("line", "Line").intValue)  \(x.any("error", "Error").str)\n    \(x.any("snippet", "Snippet").str)"
            }.joined(separator: "\n")
        }
        progress.doubleValue = 100
    }
}

// MARK: - 表操作：清空 / 删除、复制语句模板

enum TableOps {
    private static let reserved: Set<String> = Set(("add all alter and as asc between by case check column constraint create cross database default delete desc distinct drop else end exists false for foreign from full group having in index inner insert interval into is join key left like limit match natural not null on or order outer primary references right rowid select set table then to true union unique update using values when where with " +
        "abort action after analyze attach autoincrement before begin cascade cast collate commit conflict deferrable deferred detach each escape except exclusive explain fail glob if ignore immediate indexed initially instead intersect isnull notnull of offset plan pragma query raise recursive regexp reindex release rename replace restrict rollback row savepoint temp temporary transaction trigger vacuum view virtual " +
        "change condition div dual fulltext keys kill lock long modify mod option outfile range read rlike schema separator show spatial sql ssl status usage use write xor year zerofill").split(separator: " ").map(String.init))

    /// 只在需要时加引号（普通标识符原样输出）。
    static func maybeQuote(_ name: String, _ d: String) -> String {
        if name.range(of: "^[A-Za-z_][A-Za-z0-9_]*$", options: .regularExpression) != nil, !reserved.contains(name.lowercased()) { return name }
        return quoteIdent(name, dialect: d)
    }

    static func copyTemplate(server: String, conn: Conn, db: String, table: String, insert: Bool, window: NSWindow?) {
        Task {
            do {
                let ti = try await API.get(server, "/connections/\(conn.id)/databases/\(API.seg(db))/tables/\(API.seg(table))")
                let d = Store.shared.server(server).map { dialectOf($0.language(of: conn)) } ?? "mysql"
                let cols = ti["columns"].arrayValue
                let text: String
                if insert {
                    let use = cols.filter { !$0["auto_increment"].boolValue && $0["generated"].str.isEmpty }
                    text = "INSERT INTO \(maybeQuote(table, d)) (\(use.map { maybeQuote($0["name"].str, d) }.joined(separator: ", ")))\nVALUES (\(use.map { _ in "?" }.joined(separator: ", ")));"
                } else {
                    let list = cols.isEmpty ? "*" : cols.map { maybeQuote($0["name"].str, d) }.joined(separator: ", ")
                    text = "SELECT \(list)\nFROM \(maybeQuote(table, d));"
                }
                Clipboard.copy(text)
                Toast.show(tr("dataio.copiedTemplate"), in: window)
            } catch { Toast.error(error, in: window) }
        }
    }

    /// 清空或删除表：输入表名确认，生产库再确认一次，经临时会话执行。
    static func danger(_ op: String, server: String, workspace: String, conn: Conn, db: String, table: String, window: NSWindow?) {
        Task {
            let d = Store.shared.server(server).map { dialectOf($0.language(of: conn)) } ?? "mysql"
            let name = d == "mysql" && !db.isEmpty ? quoteIdent(db, dialect: d) + "." + quoteIdent(table, dialect: d) : quoteIdent(table, dialect: d)
            let sql = op == "drop" ? "DROP TABLE \(name)" : (d == "sqlite" ? "DELETE FROM \(name)" : "TRUNCATE TABLE \(name)")
            let isDrop = op == "drop"
            guard let typed = await Dialogs.prompt(tr(isDrop ? "dataio.dropTitle" : "dataio.truncateTitle", ["name": table]),
                                                   message: tr(isDrop ? "dataio.dropHint" : "dataio.truncateHint") + "\n\n" + sql + "\n\n" + tr("dataio.typeToConfirm", ["name": table]),
                                                   ok: tr(isDrop ? "dataio.drop" : "dataio.truncate").replacingOccurrences(of: "…", with: ""),
                                                   expected: table, danger: true, in: window), typed == table else { return }
            if conn.isProd {
                guard await Dialogs.confirm(tr("dataio.prodDangerTitle"), message: tr("dataio.prodDangerHint", ["conn": conn.name, "sql": sql]), ok: tr("common.confirm"), danger: true, in: window) else { return }
            }
            var sid = ""
            do {
                sid = try await API.post(server, "/connections/\(conn.id)/sessions", ["db": JSON(db)])["id"].str
                let r = try await API.post(server, "/sessions/\(sid)/execute", ["sql": JSON(sql), "text": JSON(sql)])
                if let bad = r["results"].arrayValue.first(where: { $0["kind"].str == "error" }) { throw CoreError(code: "sql_error", message: bad["error"].str) }
                Toast.success(tr(isDrop ? "dataio.dropped" : "dataio.truncated", ["name": table]), in: window)
            } catch { Toast.error(error, in: window) }
            if !sid.isEmpty { _ = try? await API.del(server, "/sessions/\(sid)") }
            Sidebar.invalidate(server: server, connection: conn.id)
            if isDrop {
                for t in TabManager.shared.tabs where t.server == server && t.connectionId == conn.id && t.params["database"].str == db && t.params["table"].str == table && (t.kind == "table" || t.kind == "designer") {
                    await TabManager.shared.close(t.id, force: true)
                }
            }
        }
    }
}
