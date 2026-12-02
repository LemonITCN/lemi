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

// MARK: - 导出数据

/// 导出表数据（可带当前筛选条件）或一条查询的结果：CSV / TSV / Excel / JSON / SQL INSERT / Markdown（POST /connections/{cid}/export）。
final class ExportDialog: SheetController {
    let server: String, conn: Conn, db: String, table: String?, whereText: String?, orderBy: String?, sql: String?
    private let format = NSPopUpButton()
    private let scopeFiltered = NSButton(radioButtonWithTitle: tr("dataio.scopeFiltered"), target: nil, action: nil)
    private let scopeAll = NSButton(radioButtonWithTitle: tr("dataio.scopeAll"), target: nil, action: nil)
    private let header = NSButton(checkboxWithTitle: tr("dataio.header"), target: nil, action: nil)
    private let nullText = NSTextField.input("", placeholder: tr("dataio.nullTextPh"))
    private let sqlTable = NSTextField.input("")
    private let maxRows = NSTextField.input("", placeholder: tr("dataio.maxRowsPh"))
    private let filename = NSTextField.input("", placeholder: tr("dataio.filenamePh"))
    private let msg = MessageBar()
    private var sqlTableRow: NSGridRow?

    static func present(on w: NSWindow?, server: String, conn: Conn, db: String, table: String?, where_: String?, orderBy: String?, sql: String?) {
        ExportDialog(server: server, conn: conn, db: db, table: table, where_: where_, orderBy: orderBy, sql: sql).present(on: w, size: NSSize(width: 520, height: 380))
    }

    init(server: String, conn: Conn, db: String, table: String?, where_: String?, orderBy: String?, sql: String?) {
        self.server = server; self.conn = conn; self.db = db; self.table = table; self.whereText = where_; self.orderBy = orderBy; self.sql = sql
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private static let formats = ["csv", "tsv", "xlsx", "json", "sql", "markdown"]

    override func loadView() {
        for f in ExportDialog.formats { format.addItem(withTitle: tr("dataio.formats." + f)); format.lastItem?.representedObject = f }
        let remembered = ClientSettings.shared.ui("export_format").string ?? "csv"
        format.selectItem(at: ExportDialog.formats.firstIndex(of: remembered) ?? 0)
        format.target = self
        format.action = #selector(formatChanged)
        header.state = .on
        sqlTable.stringValue = table ?? "result"
        let hasFilter = sql == nil && table != nil && !((whereText ?? "").isEmpty && (orderBy ?? "").isEmpty)
        scopeFiltered.state = .on
        for b in [scopeFiltered, scopeAll] { b.target = self; b.action = #selector(scopeChanged(_:)) }
        var rows: [[NSView]] = [labeled(tr("dataio.format"), format)]
        if hasFilter { rows.append(labeled(tr("dataio.scope"), hstack([scopeFiltered, scopeAll], spacing: 12))) }
        rows.append([NSView(), header])
        rows.append(labeled(tr("dataio.nullText"), nullText))
        rows.append(labeled(tr("dataio.sqlTable"), sqlTable))
        rows.append(labeled(tr("dataio.maxRows"), maxRows))
        rows.append(labeled(tr("dataio.filename"), filename))
        let g = formGrid(rows)
        sqlTableRow = g.row(at: rows.count - 3)
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("table.export"), primary: true) { [weak self] in self?.run() }
        let title = table != nil && sql == nil ? tr("dataio.exportTitle", ["name": table!]) : tr("dataio.exportResultTitle")
        view = layout(title: title, content: g, buttons: [cancel, ok], message: msg)
        formatChanged()
    }

    @objc private func formatChanged() { sqlTableRow?.isHidden = (format.selectedItem?.representedObject as? String) != "sql" }
    @objc private func scopeChanged(_ b: NSButton) { scopeFiltered.state = b === scopeFiltered ? .on : .off; scopeAll.state = b === scopeAll ? .on : .off }

    private func run() {
        let f = (format.selectedItem?.representedObject as? String) ?? "csv"
        ClientSettings.shared.setUI("export_format", JSON(f))
        var body: JSON = ["db": JSON(db), "format": JSON(f), "header": JSON(header.state == .on), "null_text": JSON(nullText.stringValue)]
        if let s = sql { body["sql"] = JSON(s) } else {
            body["table"] = JSON(table ?? "")
            if scopeFiltered.state == .on { body["where"] = JSON(whereText ?? ""); body["order_by"] = JSON(orderBy ?? "") }
        }
        if f == "sql" { body["sql_table"] = JSON(sqlTable.stringValue.isEmpty ? (table ?? "result") : sqlTable.stringValue) }
        if let n = Int(maxRows.stringValue), n > 0 { body["max_rows"] = JSON(n) }
        if !filename.stringValue.trimmingCharacters(in: .whitespaces).isEmpty { body["filename"] = JSON(filename.stringValue.trimmingCharacters(in: .whitespaces)) }
        msg.show(tr("dataio.exporting"), kind: "info")
        Task {
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/export", body)
                let w = parentWindow
                dismiss()
                FileOps.saveDownload(server: server, url: r["url"].str, filename: r["filename"].string ?? "export.\(f)", window: w)
            } catch { msg.show(errorText(error)) }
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

// MARK: - 导入 CSV / TSV / Excel

final class ImportDialog: SheetController {
    let server: String, conn: Conn, db: String, table: String
    let onDone: () -> Void
    private var columns: [JSON] = []
    private var preview: JSON = .null
    private var fileURL: URL?
    private var mapping: [String: Int] = [:]
    private let fileLabel = NSTextField.label("", font: Theme.font, color: .secondaryLabelColor)
    private let sheetPopup = NSPopUpButton()
    private let header = NSButton(checkboxWithTitle: tr("dataio.hasHeader"), target: nil, action: nil)
    private let emptyNull = NSButton(checkboxWithTitle: tr("dataio.emptyAsNull"), target: nil, action: nil)
    private let nullMarker = NSTextField.input("", placeholder: tr("dataio.nullMarkerPh"))
    private let skipErrors = NSPopUpButton()
    private let mapTable = EditTable()
    private let msg = MessageBar()
    private let runBtn = Button(title: tr("dataio.doImport"), primary: true)

    static func present(on w: NSWindow?, server: String, conn: Conn, db: String, table: String, onDone: @escaping () -> Void) {
        ImportDialog(server: server, conn: conn, db: db, table: table, onDone: onDone).present(on: w, size: NSSize(width: 640, height: 560))
    }

    init(server: String, conn: Conn, db: String, table: String, onDone: @escaping () -> Void) {
        self.server = server; self.conn = conn; self.db = db; self.table = table; self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var fileColumns: [(Int, String)] {
        let s = preview["sample"].arrayValue.map { $0.arrayValue }
        let n = s.map { $0.count }.max() ?? 0
        return (0..<n).map { i in (i, header.state == .on && i < (s.first?.count ?? 0) && !(s.first?[i].str.isEmpty ?? true) ? s[0][i].str : tr("dataio.colN", n: i + 1)) }
    }

    override func loadView() {
        let choose = Button(title: tr("dataio.chooseFile")) { [weak self] in self?.pick() }
        header.state = .on
        emptyNull.state = .on
        header.target = self
        header.action = #selector(remap)
        sheetPopup.target = self
        sheetPopup.action = #selector(sheetChanged)
        sheetPopup.isHidden = true
        skipErrors.addItems(withTitles: [tr("dataio.rollbackAll"), tr("dataio.skipBadRows")])
        mapTable.cols = [
            .init(id: "col", title: tr("dataio.tableColumn"), width: 220, kind: .label),
            .init(id: "src", title: tr("dataio.fileColumn"), width: 260, kind: .popup, options: { [weak self] in
                [("-1", tr("dataio.skipColumn"))] + (self?.fileColumns ?? []).map { (String($0.0), $0.1) }
            }),
        ]
        mapTable.count = { [weak self] in self?.columns.count ?? 0 }
        mapTable.get = { [weak self] r, id in
            guard let self else { return .null }
            let name = self.columns[r]["name"].str
            return id == "col" ? JSON(name) : JSON(String(self.mapping[name] ?? -1))
        }
        mapTable.set = { [weak self] r, _, v in
            guard let self else { return }
            self.mapping[self.columns[r]["name"].str] = Int(v.str) ?? -1
        }
        mapTable.translatesAutoresizingMaskIntoConstraints = false
        mapTable.heightAnchor.constraint(equalToConstant: 220).isActive = true
        let opts = formGrid([
            labeled(tr("dataio.file"), hstack([choose, fileLabel, sheetPopup], spacing: 8)),
            [NSView(), header],
            [NSView(), emptyNull],
            labeled(tr("dataio.nullMarker"), nullMarker),
            labeled(tr("dataio.errorPolicy"), skipErrors),
        ])
        let content = vstack([opts, NSTextField.label(tr("dataio.mapping"), font: Theme.boldFont), mapTable], spacing: 10)
        for x in content.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true }
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        runBtn.handler = { [weak self] in self?.run() }
        runBtn.isEnabled = false
        view = layout(title: tr("dataio.importTitle", ["name": table]), content: content, buttons: [cancel, runBtn], message: msg)
        Task {
            do {
                let ti = try await API.get(server, "/connections/\(conn.id)/databases/\(API.seg(db))/tables/\(API.seg(table))")
                columns = ti["columns"].arrayValue.filter { $0["generated"].str.isEmpty }
                mapTable.reload()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func pick() {
        FileOps.chooseFile(types: ["csv", "tsv", "txt", "xlsx"], window: view.window) { [weak self] url in
            self?.fileURL = url
            self?.fileLabel.stringValue = url.lastPathComponent
            self?.upload(sheet: nil)
        }
    }

    @objc private func sheetChanged() { upload(sheet: sheetPopup.titleOfSelectedItem) }

    /// 上传到 /import/preview（multipart，经核心 file.upload），拿到预览与 import_id。
    private func upload(sheet: String?) {
        guard let url = fileURL else { return }
        msg.show(tr("common.loading"), kind: "info")
        runBtn.isEnabled = false
        let op = Activity.shared.begin(url.lastPathComponent)
        Task {
            defer { Activity.shared.end(op) }
            do {
                var p: JSON = ["server": JSON(server), "path": JSON("/api/v1/connections/\(conn.id)/import/preview"), "file": JSON(url.path), "field": "file", "op": JSON(op)]
                if let s = sheet { p["form"] = ["sheet": JSON(s)] }
                preview = try await Core.shared.call("file.upload", p)
                let sheets = preview["sheets"].stringArray
                sheetPopup.isHidden = sheets.isEmpty
                if sheet == nil {
                    sheetPopup.removeAllItems()
                    sheetPopup.addItems(withTitles: sheets)
                }
                msg.clear()
                remap()
                runBtn.isEnabled = true
            } catch { msg.show(errorText(error)) }
        }
    }

    /// 按名称自动对应（有表头时按列名，忽略大小写；没有表头时按位置）。
    @objc private func remap() {
        mapping = [:]
        let fc = fileColumns
        for (i, c) in columns.enumerated() {
            let name = c["name"].str
            if header.state == .on {
                if let m = fc.first(where: { $0.1.trimmingCharacters(in: .whitespaces).lowercased() == name.lowercased() }) { mapping[name] = m.0 }
            } else if i < fc.count { mapping[name] = i }
        }
        mapTable.reload()
    }

    private func run() {
        var m = JSONObject()
        for (k, v) in mapping where v >= 0 { m[k] = JSON(v) }
        guard !m.isEmpty else { msg.show(tr("dataio.noMapping")); return }
        runBtn.isEnabled = false
        msg.show(tr("dataio.importing"), kind: "info")
        let body: JSON = ["import_id": preview["import_id"], "db": JSON(db), "table": JSON(table), "sheet": JSON(sheetPopup.titleOfSelectedItem ?? ""),
                          "header": JSON(header.state == .on), "mapping": .object(m), "empty_as_null": JSON(emptyNull.state == .on),
                          "null_text": JSON(nullMarker.stringValue), "skip_errors": JSON(skipErrors.indexOfSelectedItem == 1)]
        Task { [weak self] in
            guard let self else { return }
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/import/run", body)
                let n = r["inserted"].intValue, f = r["failed"].intValue
                var text = f > 0 ? tr("dataio.importedWithFailed", ["n": String(n), "f": String(f)]) : tr("dataio.imported", n: n)
                let errs = r["errors"].stringArray
                if !errs.isEmpty { text += "\n" + errs.prefix(8).joined(separator: "\n") }
                msg.show(text, kind: f > 0 ? "error" : "success")
                onDone()
                runBtn.title = tr("common.done")
                runBtn.handler = { [weak self] in self?.dismiss() }
                runBtn.isEnabled = true
            } catch let e as CoreError where e.code == "import_expired" {
                msg.show(tr("dataio.expired"))
                runBtn.isEnabled = false
            } catch {
                msg.show(errorText(error))
                runBtn.isEnabled = true
            }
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
        var rows: [[NSView]] = [labeled(tr("dataio.file"), hstack([choose, fileLabel], spacing: 8))]
        if mysql { rows.append(labeled(tr("dataio.targetDb"), hstack([target, InfoButton(tr("dataio.targetDbHelp"))], spacing: 4))) }
        rows.append(labeled(tr("dataio.onError"), policy))
        let content = vstack([formGrid(rows), NSTextField.secondary(tr("dataio.fileTypes")), progress, progressLabel, result], spacing: 10)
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
