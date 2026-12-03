import AppKit

/// 表格页（网页版 modules/table/TableView.vue）：打开一张表的数据，WHERE / ORDER BY（带补全）筛选、分页、精确计数，
/// 像 Excel 一样编辑后一次提交（grid.changeset + /data/apply），提交前可看 SQL，外键跳转。
/// 非关系库按数据模型（docs/drivers.md §5）：文档库是过滤器 / 排序 JSON 加投影，搜索库是 query string 或 Query DSL；
/// 按 cursor 翻页，工具栏的设计与 DDL 换成结构页，「在控制台打开」用驱动的查询模板。
final class TableTab: TabController {
    let grid = DataGridView()
    private let toolbar = ToolbarView()
    private let filterBar = NSStackView()
    private let whereField = CodeEditor(lineNumbers: false)
    private let orderField = CodeEditor(lineNumbers: false)
    private let statusBar = ToolbarView(height: 26)
    private let rangeLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let countBtn = Button(title: tr("table.count"))
    private let infoLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let pendingLabel = NSTextField.label("", font: Theme.smallFont, color: Palette.color("warning"))
    private let pageSize = NSPopUpButton()
    private let prevBtn = IconButton(icon: "chevron-left", tooltip: tr("table.prev"), size: 14)
    private let nextBtn = IconButton(icon: "chevron-right", tooltip: tr("table.next"), size: 14)
    private let submitBtn = Button(title: tr("table.submit"))
    private let editTools = NSStackView()
    private let readOnlyBadge = Badge(tr("table.readOnly"))
    private let prodBadge = Badge(tr("explorer.env.prod"), color: Palette.color("danger"))
    private let errorView = NSTextField.wrapping("", font: Theme.font, color: Palette.color("danger"), width: 600)
    private let loadingSpin = spinner()
    /// 文档库的投影 JSON（只取哪些字段）
    private let projectionField = CodeEditor(lineNumbers: false)
    private let whereKW = TableTab.keyword("WHERE")
    private let orderKW = TableTab.keyword("ORDER BY")
    private let projectionKW = TableTab.keyword(tr("table.kw.projection"))
    private var projectionBox: NSView?
    private var designBtn: IconButton?
    private var ddlBtn: IconButton?
    private var structureBtn: IconButton?
    private var importButton: IconButton?
    private var previewButton: IconButton?

    private var result: JSON = .null
    private var info: JSON = .null
    private var offset = 0
    private var total: Int?
    private var sort: (col: String, dir: String)?
    private var changes = 0
    private var loadSeq = 0
    private var loadTask: Task<Void, Never>?
    private var loading = false
    private var filtersShown = true
    /// 非关系库按 cursor 翻页：当前页的 cursor 与之前各页的 cursor（上一页时弹出）
    private var cursor = ""
    private var cursorStack: [String] = []

    /// 数据模型：relational | document | search | keyvalue
    private var model: String { conn.flatMap { Store.shared.server(tab.server)?.driver($0.driver)?.model } ?? "relational" }
    private var relational: Bool { model == "relational" }

    private static func keyword(_ s: String) -> NSTextField {
        NSTextField.label(s, font: .monospacedSystemFont(ofSize: Theme.s(11), weight: .semibold), color: Palette.syntax("keyword"))
    }

    /// 自测用：不连服务端，构造的连接与查询结果（/data/query 的 result）
    private var fixedConn: Conn?
    private var previewResult: JSON?
    override var conn: Conn? { fixedConn ?? super.conn }

    static func preview(tab: WorkspaceTab, conn: Conn, result: JSON) -> TableTab {
        let t = TableTab(tab: tab)
        t.fixedConn = conn
        t.previewResult = result
        return t
    }

    private var db: String { tab.params["database"].str }
    private var table: String { tab.params["table"].str }
    private var catalog: String { tab.params["catalog"].str }
    private var limit: Int { tab.params["limit"].int ?? ClientSettings.shared.pageSize }
    private var editable: Bool { result["editable"]["ok"].boolValue }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        // 工具栏
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.load(keepOffset: true) }
        let addRow = IconButton(icon: "row-add", tooltip: tr("grid.addRow")) { [weak self] in self?.grid.addRow() }
        let delRows = IconButton(icon: "row-remove", tooltip: tr("grid.deleteRows")) { [weak self] in self?.grid.deleteSelectedRows() }
        let revert = IconButton(icon: "undo", tooltip: tr("table.revertAll")) { [weak self] in self?.grid.revertAll() }
        let preview = IconButton(icon: "code", tooltip: tr("table.previewSQL")) { [weak self] in self?.apply(dry: true) }
        submitBtn.controlSize = .small
        submitBtn.image = Icons.image("check", size: 12)
        submitBtn.imagePosition = .imageLeading
        submitBtn.handler = { [weak self] in self?.apply(dry: false) }
        editTools.orientation = .horizontal
        editTools.spacing = 2
        for v in [addRow, delRows, revert, preview, submitBtn] { editTools.addArrangedSubview(v) }
        let filterBtn = IconButton(icon: "filter", tooltip: tr("table.filters"))
        filterBtn.isOn = true
        filterBtn.handler = { [weak self, weak filterBtn] in
            guard let self else { return }
            self.filtersShown.toggle()
            self.filterBar.isHidden = !self.filtersShown
            filterBtn?.isOn = self.filtersShown
        }
        let export = IconButton(icon: "download", tooltip: tr("table.export")) { [weak self] in self?.export() }
        let importBtn = IconButton(icon: "upload", tooltip: tr("table.import")) { [weak self] in self?.importData() }
        let design = IconButton(icon: "columns", tooltip: tr("table.design")) { [weak self] in
            guard let self, let c = self.conn else { return }
            Open.designer(self.tab.server, self.tab.workspace, c, db: self.db, table: self.table, catalog: self.catalog)
        }
        let ddl = IconButton(icon: "code", tooltip: tr("table.ddl")) { [weak self] in
            guard let self, let c = self.conn else { return }
            Open.ddl(self.tab.server, self.tab.workspace, c, db: self.db, kind: self.info["kind"].str == "view" ? "view" : "table", name: self.table, catalog: self.catalog)
        }
        let console = IconButton(icon: "terminal", tooltip: tr("table.openConsole")) { [weak self] in self?.openConsole() }
        // 非关系库没有设计器与 DDL，换成结构页（索引、校验规则、映射）
        let structure = IconButton(icon: "columns", tooltip: tr("structure.title")) { [weak self] in
            guard let self, let c = self.conn else { return }
            Open.structure(self.tab.server, self.tab.workspace, c, db: self.db, name: self.table, catalog: self.catalog)
        }
        structure.isHidden = true
        designBtn = design; ddlBtn = ddl; structureBtn = structure; importButton = importBtn; previewButton = preview
        toolbar.add(refresh, editTools)
        toolbar.separator()
        toolbar.add(filterBtn, loadingSpin)
        toolbar.flexible()
        toolbar.add(prodBadge, readOnlyBadge, export, importBtn, design, ddl, structure, console)

        // 筛选栏（标签与占位按数据模型，见 applyModelUI）
        for (kw, field) in [(whereKW, whereField), (orderKW, orderField), (projectionKW, projectionField)] {
            field.onSubmitLine = { [weak self] in self?.load() }
            field.scrollView.hasVerticalScroller = false
            field.scrollView.hasHorizontalScroller = false
            field.textView.textContainerInset = NSSize(width: 2, height: 4)
            field.translatesAutoresizingMaskIntoConstraints = false
            field.heightAnchor.constraint(equalToConstant: Theme.s(24)).isActive = true
            let box = ColorView(color: .textBackgroundColor)
            box.borderColor = .separatorColor
            box.cornerRadius = 5
            let row = hstack([kw, field], spacing: 6)
            box.pin(row, insets: NSEdgeInsets(top: 1, left: 8, bottom: 1, right: 4))
            filterBar.addArrangedSubview(box)
        }
        projectionBox = filterBar.arrangedSubviews[2]
        projectionBox?.isHidden = true
        whereField.textView.setAccessibilityLabel("WHERE")
        orderField.textView.setAccessibilityLabel("ORDER BY")
        projectionField.textView.setAccessibilityLabel(tr("table.kw.projection"))
        filterBar.orientation = .horizontal
        filterBar.distribution = .fill
        filterBar.translatesAutoresizingMaskIntoConstraints = false
        filterBar.heightAnchor.constraint(equalToConstant: Theme.s(36)).isActive = true
        filterBar.spacing = 8
        filterBar.edgeInsets = NSEdgeInsets(top: 5, left: 8, bottom: 5, right: 8)
        filterBar.arrangedSubviews[0].widthAnchor.constraint(equalTo: filterBar.arrangedSubviews[1].widthAnchor, multiplier: 1.8).isActive = true
        filterBar.arrangedSubviews[2].widthAnchor.constraint(equalTo: filterBar.arrangedSubviews[1].widthAnchor).isActive = true
        whereField.string = tab.params["where"].str
        orderField.string = tab.params["orderBy"].str
        projectionField.string = tab.params["projection"].str

        // 状态栏
        countBtn.bezelStyle = .inline
        countBtn.controlSize = .small
        countBtn.handler = { [weak self] in self?.count() }
        for (n, label) in [(100, "100"), (500, "500"), (1000, "1000"), (5000, "5000"), (100_000, tr("common.all"))] {
            pageSize.addItem(withTitle: label)
            pageSize.lastItem?.tag = n
        }
        pageSize.controlSize = .small
        pageSize.font = Theme.smallFont
        pageSize.selectItem(withTag: limit)
        if pageSize.selectedItem == nil { pageSize.selectItem(withTag: 500) }
        pageSize.target = self
        pageSize.action = #selector(pageSizeChanged)
        prevBtn.handler = { [weak self] in self?.page(-1) }
        nextBtn.handler = { [weak self] in self?.page(1) }
        statusBar.color = .windowBackgroundColor
        statusBar.borderEdges = .minY
        statusBar.add(rangeLabel, countBtn, infoLabel, pendingLabel)
        statusBar.flexible()
        statusBar.add(pageSize, prevBtn, nextBtn)

        grid.onChanged = { [weak self] n in self?.changes = n; self?.updateUI() }
        grid.onSort = { [weak self] col, dir in self?.onSort(col, dir) }
        grid.onFilter = { [weak self] cond in self?.addFilter(cond) }
        grid.onSubmit = { [weak self] in self?.apply(dry: false) }
        grid.loadFull = { [weak self] r, c in try await self?.loadFull(r, c) ?? .null }
        grid.extraCellMenu = { [weak self] r, c in
            guard let self else { return [] }
            var items = self.fkMenu(r, c)
            // 驱动的行菜单（例如 MongoDB / ES 的「编辑整篇文档」）
            if let conn = self.conn {
                let extra = DriverUIRegistry.rowMenu(grid: self.grid, row: r, server: self.tab.server, ws: self.tab.workspace, conn: conn, db: self.db, table: self.table,
                                                     catalog: self.catalog, window: self.view.window) { [weak self] in self?.load(keepOffset: true, force: true) }
                if !extra.isEmpty { if !items.isEmpty { items.append(.separator()) }; items += extra }
            }
            return items
        }

        let body = NSView()
        body.pin(grid)
        // 错误提示只钉住上、左、右：多行标签钉住四边会把主体（以及整个窗口）的高度定死
        errorView.translatesAutoresizingMaskIntoConstraints = false
        body.addSubview(errorView)
        NSLayoutConstraint.activate([
            errorView.topAnchor.constraint(equalTo: body.topAnchor, constant: 16),
            errorView.leadingAnchor.constraint(equalTo: body.leadingAnchor, constant: 16),
            errorView.trailingAnchor.constraint(lessThanOrEqualTo: body.trailingAnchor, constant: -16),
        ])
        errorView.isHidden = true
        let v = vstack([toolbar, filterBar, body, statusBar], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        updateUI()
        Task {
            guard let c = await ensureConn() else { return }
            prodBadge.isHidden = !c.isProd
            applyModelUI()
            setupCompletion()
            load(force: true)
        }
    }

    override var preferredFirstResponder: NSView? { grid.canvas }

    /// 筛选框的标签、占位与语言，工具栏按钮：按数据模型（同网页版 TableView 的 filterUI）。示例里的花括号不能写进词条，作为参数传入
    private func applyModelUI() {
        let m = model
        switch m {
        case "document":
            whereKW.stringValue = tr("table.kw.filter")
            orderKW.stringValue = tr("table.kw.sort")
            whereField.placeholder = tr("table.examplePh", ["example": "{\"age\": {\"$gt\": 18}}"])
            orderField.placeholder = tr("table.exampleShort", ["example": "{\"age\": -1}"])
        case "search":
            whereKW.stringValue = tr("table.kw.query")
            orderKW.stringValue = tr("table.kw.sort")
            whereField.placeholder = tr("table.esWherePh", ["example": "status:paid AND amount:>100"])
            orderField.placeholder = tr("table.exampleShort", ["example": "created_at:desc"])
        default:
            whereKW.stringValue = "WHERE"
            orderKW.stringValue = "ORDER BY"
            whereField.placeholder = tr("table.wherePh")
            orderField.placeholder = ""
        }
        projectionField.placeholder = tr("table.exampleShort", ["example": "{\"name\": 1, \"age\": 1}"])
        projectionBox?.isHidden = m != "document"
        whereField.textView.setAccessibilityLabel(whereKW.stringValue)
        orderField.textView.setAccessibilityLabel(orderKW.stringValue)
        // 搜索库的条件可能是 query string，不按 Dev Tools 语法着色；文档库的过滤器、排序、投影按 Mongo 着色
        whereField.language = m == "search" ? "" : language
        orderField.language = m == "search" ? "" : language
        projectionField.language = language
        designBtn?.isHidden = m != "relational"
        ddlBtn?.isHidden = m != "relational"
        structureBtn?.isHidden = m == "relational"
        previewButton?.toolTip = m == "relational" ? tr("table.previewSQL") : tr("table.previewCmd")
        grid.dataModel = m
    }

    private func setupCompletion() {
        // 补全只给 SQL（非关系库的筛选框是 JSON 片段或 query string，同网页版用普通输入框）
        guard isSQLLanguage(language) else { return }
        let ctx: () -> JSON? = { [weak self] in
            guard let self, let c = self.conn else { return nil }
            var j: JSON = ["server": JSON(self.tab.server), "connection_id": JSON(c.id), "db": JSON(self.db)]
            if !self.catalog.isEmpty { j["catalog"] = JSON(self.catalog) }
            return j
        }
        whereField.completionContext = ctx
        orderField.completionContext = ctx
        if isSQLLanguage(language) {
            let t = quoteIdent(table, dialect: dialect)
            whereField.completionPrefix = "SELECT * FROM \(t) WHERE "
            orderField.completionPrefix = "SELECT * FROM \(t) ORDER BY "
        }
    }

    // MARK: 加载

    private var effectiveOrder: String {
        let o = orderField.string.trimmingCharacters(in: .whitespacesAndNewlines)
        if !o.isEmpty { return o }
        if let s = sort {
            // 表头点排序：关系库为 SQL，文档库为排序 JSON，搜索库为 字段:asc
            switch model {
            case "relational": return quoteIdent(s.col, dialect: dialect) + " " + s.dir.uppercased()
            case "document":
                var o = JSONObject()
                o[s.col] = JSON(s.dir == "desc" ? -1 : 1)
                return JSON.object(o).encoded()
            default: return s.col + ":" + s.dir
            }
        }
        return ""
    }

    /// 重新加载；有未提交的修改时先确认。
    func load(keepOffset: Bool = false, force: Bool = false) {
        loadTask = Task { await doLoad(keepOffset: keepOffset, force: force) }
    }

    private func doLoad(keepOffset: Bool, force: Bool) async {
        guard let c = conn else { return }
        if changes > 0 && !force {
            guard await Dialogs.confirm(tr("table.discardTitle"), message: tr("table.discardHint", n: changes), ok: tr("table.discard"), danger: true, in: view.window) else { return }
        }
        if !keepOffset {
            offset = 0
            cursor = ""
            cursorStack = []
        }
        loadSeq += 1
        let seq = loadSeq
        loading = true
        loadingSpin.startAnimation(nil)
        setParam("where", JSON(whereField.string))
        setParam("orderBy", JSON(orderField.string))
        let m = model
        if m == "document" { setParam("projection", JSON(projectionField.string)) }
        var body: JSON = ["db": JSON(db), "table": JSON(table), "where": JSON(whereField.string), "order_by": JSON(effectiveOrder),
                          "limit": JSON(limit), "offset": JSON(offset)]
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        if m != "relational" {
            if m == "document", !projectionField.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { body["projection"] = JSON(projectionField.string) }
            if !cursor.isEmpty { body["cursor"] = JSON(cursor) }
        }
        do {
            let r: JSON
            if let pr = previewResult { r = ["result": pr] } else { r = try await API.post(tab.server, "/connections/\(c.id)/data/query", body) }
            guard seq == loadSeq else { return }
            result = r["result"]
            info = r["table"]
            errorView.isHidden = true
            grid.isHidden = false
            applyResult()
        } catch {
            guard seq == loadSeq else { return }
            errorView.stringValue = errorText(error)
            errorView.isHidden = false
            grid.isHidden = true
        }
        if seq == loadSeq {
            loading = false
            loadingSpin.stopAnimation(nil)
            updateUI()
        }
    }

    private func applyResult() {
        let cols = result["columns"].arrayValue.map(ResultColumn.init)
        grid.language = language
        grid.dataModel = model
        grid.tableName = table
        grid.dbName = db
        grid.editable = editable
        grid.keyCols = result["editable"]["key"].stringArray.isEmpty ? info["key"].stringArray : result["editable"]["key"].stringArray
        var ro = Set<String>(), nullable: [String: Bool] = [:], enums: [String: [String]] = [:]
        for c in info["columns"].arrayValue {
            if !c["generated"].str.isEmpty { ro.insert(c["name"].str) }
            nullable[c["name"].str] = c["nullable"].boolValue
            if c["kind"].str == "enum", !c["enum_values"].arrayValue.isEmpty { enums[c["name"].str] = c["enum_values"].stringArray }
        }
        grid.readonlyCols = ro
        grid.nullable = nullable
        grid.enums = enums
        grid.rowOffset = offset
        grid.sort = sort
        grid.setData(columns: cols, rows: result["rows"].arrayValue.map { $0.arrayValue })
        loadedContinuations.forEach { $0.resume() }
        loadedContinuations.removeAll()
    }

    private var loadedContinuations: [CheckedContinuation<Void, Never>] = []

    /// 等当前这次加载完成（智能体工具用）。
    func waitLoaded() async {
        if !loading, !result.isNull { return }
        await withCheckedContinuation { c in loadedContinuations.append(c) }
    }

    private func count() {
        guard let c = conn else { return }
        countBtn.title = tr("common.loading")
        Task {
            var body: JSON = ["db": JSON(db), "table": JSON(table), "where": JSON(whereField.string)]
            if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
            do {
                total = try await API.post(tab.server, "/connections/\(c.id)/data/count", body)["count"].int
            } catch { Toast.error(error, in: view.window) }
            countBtn.title = tr("table.count")
            updateUI()
        }
    }

    private func page(_ d: Int) {
        if !relational {
            if d > 0, !result["cursor"].str.isEmpty {
                cursorStack.append(cursor)
                cursor = result["cursor"].str
            } else if d < 0 {
                cursor = cursorStack.popLast() ?? ""
            }
        }
        offset = max(0, offset + d * limit)
        load(keepOffset: true)
    }

    @objc private func pageSizeChanged() {
        setParam("limit", JSON(pageSize.selectedTag()))
        load()
    }

    private func onSort(_ col: String, _ dir: String?) {
        orderField.string = ""
        sort = dir.map { (col, $0) }
        load()
    }

    private func addFilter(_ cond: String) {
        whereField.string = GridFilter.merge(model: model, where: whereField.string, cond: cond)
        load()
    }

    private func loadFull(_ r: Int, _ c: Int) async throws -> JSON {
        guard let cn = conn else { return .null }
        let col = grid.model.columns[c]
        var key = JSONObject()
        for k in grid.keyCols {
            if let i = grid.model.columns.firstIndex(where: { $0.fieldName == k }) { key[k] = grid.model.original(r, i) }
        }
        var body: JSON = ["db": JSON(db), "table": JSON(table), "column": JSON(col.fieldName), "key": .object(key)]
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        return try await API.post(tab.server, "/connections/\(cn.id)/data/cell", body)["value"]
    }

    // MARK: 提交

    func apply(dry: Bool) {
        guard let c = conn, grid.changeCount > 0 else { return }
        Task {
            if !dry && c.isProd {
                guard await Dialogs.confirm(tr("table.prodTitle"), message: tr("table.prodHint", ["n": String(grid.changeCount), "name": c.name]), ok: tr("table.submit"), danger: true, in: view.window) else { return }
            }
            submitBtn.isEnabled = false
            defer { submitBtn.isEnabled = true }
            do {
                let body = try await GridSubmit.changeset(grid: grid, db: db, table: table, key: grid.keyCols, catalog: catalog, dryRun: dry)
                let r = try await API.post(tab.server, "/connections/\(c.id)/data/apply", body)
                // 关系库的变更集总在一个事务里；非关系库不能保证时 atomic = false
                let atomic = r["atomic"].bool ?? true
                if dry { showPreview(r["statements"].stringArray, atomic: atomic); return }
                if let f = r["failed_at"].int, f >= 0 {
                    if !atomic && r["applied"].intValue > 0 {
                        // 前面几处已经生效、不会撤销：重新加载显示真实数据
                        Toast.show(tr("table.applyFailedPartial", ["n": String(f + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]), kind: "error", in: view.window)
                        await doLoad(keepOffset: true, force: true)
                    } else {
                        Toast.show(tr(atomic ? "table.applyFailed" : "table.applyFailedNone", ["n": String(f + 1), "err": r["error"].str]), kind: "error", in: view.window)
                    }
                    return
                }
                Toast.success(tr("table.applied", n: r["applied"].intValue), in: view.window)
                await doLoad(keepOffset: true, force: true)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func showPreview(_ statements: [String], atomic: Bool = true) {
        guard let w = view.window else { return }
        let vc = NSViewController()
        let ed = CodeEditor(lineNumbers: true, editable: false)
        ed.language = language
        ed.string = statements.joined(separator: "\n")
        let title = NSTextField.label(relational ? tr("table.previewSQL") : tr("table.previewCmd"), font: Theme.boldFont)
        let sheet = NSWindow(contentViewController: vc)
        let close = Button(title: tr("common.close")) { [weak sheet] in if let s = sheet { s.sheetParent?.endSheet(s) } }
        close.keyEquivalent = "\u{1b}"
        let submit = Button(title: tr("table.submit"), primary: true) { [weak self, weak sheet] in
            if let s = sheet { s.sheetParent?.endSheet(s) }
            self?.apply(dry: false)
        }
        var parts: [NSView] = [title]
        if !atomic && statements.count > 1 {
            // 不在同一事务里：中途失败时已执行的部分不会撤销
            parts.append(hstack([NSImageView(image: Icons.image("warning", size: Theme.s(14), color: Palette.color("warning"))),
                                 NSTextField.wrapping(tr("table.nonAtomic"), font: Theme.font, color: Palette.color("warning"), width: 680)], spacing: 6, align: .top))
        }
        let v = vstack(parts + [ed, hstack([spacer(), close, submit], spacing: 8)], spacing: 10)
        v.edgeInsets = NSEdgeInsets(top: 14, left: 16, bottom: 14, right: 16)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -32).isActive = true }
        ed.heightAnchor.constraint(greaterThanOrEqualToConstant: 280).isActive = true
        vc.view = v
        sheet.styleMask = [.titled, .resizable]
        sheet.setContentSize(NSSize(width: 760, height: 420))
        w.beginSheet(sheet)
    }

    // MARK: 外键跳转

    /// 单元格右键：跳到外键引用的行、查看引用此行的行（按表结构 foreign_keys / referenced_by）。
    private func fkMenu(_ r: Int, _ c: Int) -> [NSMenuItem] {
        guard r < grid.model.n0, let cn = conn else { return [] }
        let colName = grid.model.columns[c].fieldName
        var items: [NSMenuItem] = []
        func vals(_ cols: [String]) -> [JSON]? {
            var out: [JSON] = []
            for k in cols {
                guard let i = grid.model.columns.firstIndex(where: { $0.fieldName == k }) else { return nil }
                out.append(grid.model.original(r, i))
            }
            return out
        }
        for fk in info["foreign_keys"].arrayValue where fk["columns"].stringArray.contains(colName) {
            guard let v = vals(fk["columns"].stringArray) else { continue }
            let refDB = fk["ref_database"].str.isEmpty ? db : fk["ref_database"].str
            let refTable = fk["ref_table"].str
            let refCols = fk["ref_columns"].stringArray
            items.append(menuItem(tr("client.table.goto_ref", ["table": refTable]), icon: "fk") { [weak self] in
                self?.openFiltered(cn, db: refDB, table: refTable, cols: refCols, values: v)
            })
        }
        let refs = info["referenced_by"].arrayValue
        if !refs.isEmpty {
            var sub: [NSMenuItem] = []
            for fk in refs {
                guard let v = vals(fk["ref_columns"].stringArray) else { continue }
                let t = fk["table"].str, d = fk["ref_database"].str.isEmpty ? db : (fk["database"].string ?? db)
                let cols = fk["columns"].stringArray
                sub.append(menuItem(t + " (" + cols.joined(separator: ", ") + ")", icon: "table") { [weak self] in
                    self?.openFiltered(cn, db: d, table: t, cols: cols, values: v)
                })
            }
            if !sub.isEmpty { items.append(submenuItem(tr("client.table.referencing"), icon: "relation", sub)) }
        }
        return items
    }

    /// 打开另一张表并按若干列的值筛选（WHERE 由核心 grid.copy 的 where 格式生成，按方言加引号）。
    private func openFiltered(_ c: Conn, db: String, table: String, cols: [String], values: [JSON]) {
        let columns: [JSON] = cols.map { ["name": JSON($0), "kind": "string"] }
        Task {
            do {
                let r = try await Core.shared.call("grid.copy", ["format": "where", "columns": .array(columns), "rows": [.array(values)], "dialect": JSON(dialect)])
                var w = r["text"].str
                if w.hasPrefix("("), w.hasSuffix(")") { w = String(w.dropFirst().dropLast()) }
                let t = Open.table(tab.server, tab.workspace, c, db: db, table: table, catalog: catalog, extra: ["where": JSON(w)])
                (t.controller as? TableTab)?.setWhere(w)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    func setWhere(_ w: String, order: String? = nil) {
        guard isViewLoaded else { tab.params["where"] = JSON(w); return }
        whereField.string = w
        if let o = order { orderField.string = o; sort = nil }
        load(force: true)
    }

    // MARK: 其他

    private func openConsole() {
        guard let c = conn else { return }
        let w = whereField.string.trimmingCharacters(in: .whitespacesAndNewlines)
        let sql: String
        if relational {
            sql = "SELECT * FROM \(quoteIdent(table, dialect: dialect))\(w.isEmpty ? "" : " WHERE " + w);"
        } else {
            // 非关系库：驱动登记了查询模板就带上，否则打开空白控制台
            sql = DriverUIRegistry.ui(c.driver)?.browseTemplate?(table, w) ?? ""
        }
        Open.console(tab.server, tab.workspace, c, db: db, catalog: catalog, sql: sql)
    }

    private func export() {
        guard let c = conn else { return }
        ExportDialog.present(on: view.window, server: tab.server, conn: c, db: db, table: table, where_: whereField.string, orderBy: effectiveOrder, sql: nil,
                             catalog: catalog, projection: model == "document" ? projectionField.string : "")
    }

    private func importData() {
        guard let c = conn else { return }
        ImportDialog.present(on: view.window, server: tab.server, conn: c, db: db, table: table, catalog: catalog) { [weak self] in self?.load(force: true) }
    }

    private func updateUI() {
        let n = result["rows"].arrayValue.count
        rangeLabel.stringValue = (n == 0 ? "0" : "\(offset + 1)–\(offset + n)") + (result["has_more"].boolValue ? "+" : "") + " " + tr("table.rows")
        if let t = total { countBtn.title = tr("table.total", n: t); countBtn.isEnabled = false } else { countBtn.isEnabled = true }
        var info: [String] = []
        if !result.isNull { info.append(Format.ms(result["duration_ms"].intValue)) }
        if !result.isNull, !editable, !result["editable"]["reason"].str.isEmpty { info.append(result["editable"]["reason"].str) }
        infoLabel.stringValue = info.isEmpty ? "" : "· " + info.joined(separator: " · ")
        pendingLabel.stringValue = changes > 0 ? "· " + tr("table.pending", n: changes) : ""
        prevBtn.isEnabled = offset > 0
        nextBtn.isEnabled = result["has_more"].boolValue
        editTools.isHidden = !editable
        // 导入：可写连接；关系库不能导入视图，键值库没有导入
        if let c = conn { importButton?.isHidden = !(c.canWrite && (relational ? self.info["kind"].str != "view" : model != "keyvalue")) }
        readOnlyBadge.isHidden = result.isNull || editable
        readOnlyBadge.toolTip = result["editable"]["reason"].string
        submitBtn.title = changes > 0 ? tr("table.submit") + " \(changes)" : tr("table.submit")
        submitBtn.isEnabled = changes > 0
        submitBtn.keyEquivalent = changes > 0 ? "\r" : ""
        tab.dirty = changes > 0
    }

    @objc func lemiSave(_ sender: Any?) { apply(dry: false) }
    @objc func refreshTab(_ sender: Any?) { load(keepOffset: true) }

    override func confirmClose() async -> Bool {
        if changes > 0 {
            return await Dialogs.confirm(tr("client.close.pending_title", ["name": tab.title]), message: tr("table.pending", n: changes), ok: tr("shell.closeTab"), danger: true, in: view.window)
        }
        return true
    }

    override var pendingWork: String? { changes > 0 ? tr("table.pending", n: changes) + "（\(tab.title)）" : nil }

    // MARK: 智能体

    override func readState(maxRows: Int) -> JSON {
        var s = super.readState(maxRows: maxRows)
        s["db"] = JSON(db)
        s["table"] = JSON(table)
        s["where"] = JSON(whereField.string)
        s["order_by"] = JSON(effectiveOrder)
        s["offset"] = JSON(offset)
        s["total_loaded"] = JSON(result["rows"].arrayValue.count)
        s["has_more"] = result["has_more"]
        s["pending_changes"] = JSON(changes)
        s["columns"] = JSON(result["columns"].arrayValue.map { $0["name"].str })
        s["selection"] = WorkspaceTools.selection(grid.selectionSnapshot(maxRows: maxRows), offset: offset, maxRows: maxRows)
        s["visible_rows_sample"] = ["columns": JSON(result["columns"].arrayValue.map { $0["name"].str }),
                                    "rows": .array(result["rows"].arrayValue.prefix(maxRows).map { row in .array(row.arrayValue.map { JSON(WorkspaceTools.clip(CellText.plain($0, nullText: "NULL"))) }) })]
        if !errorView.isHidden { s["error"] = JSON(errorView.stringValue) }
        if !relational {
            s["model"] = JSON(model)
            if !catalog.isEmpty { s["catalog"] = JSON(catalog) }
        }
        return s
    }

    /// 智能体修改当前视图：更新条件后重新加载并等加载完成。
    func updateForAI(where w: String?, orderBy: String?, scrollToRow: Int?) async throws {
        if changes > 0 { throw CoreError(code: "pending", message: tr("table.pendingBlocked", n: changes)) }
        if let w { whereField.string = w }
        if let o = orderBy { orderField.string = o; sort = nil }
        if w != nil || orderBy != nil { await doLoad(keepOffset: false, force: true) } else { await waitLoaded() }
        if let r = scrollToRow { grid.scrollToRow(r) }
    }

    var currentWhere: String { whereField.string }
    var currentOrder: String { effectiveOrder }
}
