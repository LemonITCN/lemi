import AppKit

/// 控制台（网页版 modules/console/ConsoleView.vue 的原生版）：服务端会话（手动事务、取消、续取）+ 编辑器 + 多结果标签，
/// 结果用数据表格显示（单表带主键时可直接改），EXPLAIN 树，历史与收藏，打开/保存 .sql 文件。
final class ConsoleTab: TabController, NSSplitViewDelegate {
    let editor = CodeEditor()
    private let split = NSSplitView()
    private let toolbar = ToolbarView()
    private let resultsBox = NSView()
    private let resultTabs = SegmentBar()
    private let resultBody = NSView()
    private let statusBar = ToolbarView(height: 26)
    private let statusLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let reasonLabel = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let fetchMoreBtn = Button(title: tr("console.fetchMore"))
    private let submitBtn = Button(title: tr("table.submit"))
    private let exportBtn = IconButton(icon: "download", tooltip: tr("table.export"))
    private let runBtn = Button(title: tr("console.run"))
    private let runAllBtn = IconButton(icon: "play-all", tooltip: tr("console.runAll"))
    private let cancelBtn = IconButton(icon: "stop", tooltip: tr("console.cancel"))
    private let explainBtn = IconButton(icon: "explain", tooltip: tr("console.explain"))
    private let dbPopup = NSPopUpButton()
    /// 数据库（catalog）下拉：PostgreSQL 连接设置了「显示全部数据库」时出现，换数据库要换一个会话
    private let catPopup = NSPopUpButton()
    private let txBox = NSStackView()
    private let readOnlyBadge = Badge(tr("table.readOnly"))
    private let prodBadge = Badge(tr("explorer.env.prod"), color: Palette.color("danger"))
    private let spin = spinner()
    let grid = DataGridView()
    private var explainView: ExplainView?

    private var sid = ""
    private var readOnly = false
    private(set) var inTx = false
    /// 打开的 .sql 文件原来带 UTF-8 BOM：保存时原样写回
    private var fileBOM = false
    private(set) var running = false
    private(set) var results: [JSON] = []
    private var activeResult = 0
    private var database: String { get { tab.params["database"].str } set { setParam("database", JSON(newValue)) } }
    private var catalog: String { tab.params["catalog"].str }
    private var changes = 0
    private let saveDebounce = Debouncer(ms: 400)

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        runBtn.image = Icons.image("play", size: 13)
        runBtn.imagePosition = .imageLeading
        runBtn.controlSize = .small
        runBtn.toolTip = tr("console.runHint")
        runBtn.handler = { [weak self] in self?.run(.current) }
        runAllBtn.handler = { [weak self] in self?.run(.all) }
        cancelBtn.handler = { [weak self] in self?.cancel() }
        cancelBtn.isEnabled = false
        explainBtn.handler = { [weak self] in self?.explain() }
        let formatBtn = IconButton(icon: "format", tooltip: tr("console.format")) { [weak self] in self?.formatSQL() }
        dbPopup.controlSize = .small
        dbPopup.font = Theme.smallFont
        dbPopup.target = self
        dbPopup.action = #selector(dbChanged)
        catPopup.controlSize = .small
        catPopup.font = Theme.smallFont
        catPopup.target = self
        catPopup.action = #selector(catalogChanged)
        catPopup.toolTip = tr("console.catalog")
        catPopup.isHidden = true
        txBox.orientation = .horizontal
        txBox.spacing = 4
        let historyBtn = IconButton(icon: "history", tooltip: tr("mac.console.history")) { [weak self] in self?.showHistory() }
        let favBtn = IconButton(icon: "star", tooltip: tr("mac.console.favorites")) { [weak self] in self?.showFavorites() }
        let openBtn = IconButton(icon: "file", tooltip: tr("mac.console.openFile")) { [weak self] in self?.openFile() }
        let saveBtn = IconButton(icon: "save", tooltip: tr("mac.console.saveFile")) { [weak self] in self?.saveFile(as: false) }
        let more = IconButton(icon: "more", tooltip: tr("common.more"))
        more.handler = { [weak self, weak more] in
            guard let self, let more else { return }
            let m = NSMenu(items: [
                menuItem(tr("dataio.runSqlFile"), icon: "play", enabled: self.conn?.canWrite ?? false) { [weak self] in self?.runSQLFile() },
                menuItem(tr("menu.save_as")) { [weak self] in self?.saveFile(as: true) },
                menuItem(tr("mac.console.addFavorite"), icon: "star") { [weak self] in self?.addFavorite() },
            ])
            m.popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
        }
        toolbar.add(runBtn, runAllBtn, cancelBtn, explainBtn, formatBtn)
        toolbar.separator()
        toolbar.add(catPopup, dbPopup, txBox, spin)
        toolbar.flexible()
        toolbar.add(readOnlyBadge, prodBadge, historyBtn, favBtn, openBtn, saveBtn, more)

        editor.onChange = { [weak self] in
            guard let self else { return }
            self.saveDebounce.call { [weak self] in
                guard let self else { return }
                self.setParam("sql", JSON(self.editor.string))
            }
        }
        editor.completionContext = { [weak self] in
            guard let self, let c = self.conn else { return nil }
            var j: JSON = ["server": JSON(self.tab.server), "connection_id": JSON(c.id), "db": JSON(self.database.isEmpty ? (self.dialect == "sqlite" ? "main" : "") : self.database)]
            if !self.catalog.isEmpty { j["catalog"] = JSON(self.catalog) }
            return j
        }

        // 结果区
        resultTabs.onChange = { [weak self] i in self?.activeResult = i; self?.showActive() }
        fetchMoreBtn.controlSize = .small
        fetchMoreBtn.bezelStyle = .inline
        fetchMoreBtn.handler = { [weak self] in self?.fetchMore() }
        submitBtn.controlSize = .small
        submitBtn.handler = { [weak self] in self?.submitResult() }
        exportBtn.handler = { [weak self] in self?.exportResult() }
        statusBar.color = .windowBackgroundColor
        statusBar.borderEdges = .minY
        statusBar.add(statusLabel, fetchMoreBtn, reasonLabel)
        statusBar.flexible()
        statusBar.add(exportBtn, submitBtn)
        let tabsRow = ToolbarView(height: 30)
        tabsRow.color = .windowBackgroundColor
        tabsRow.add(resultTabs)
        tabsRow.flexible()
        let rv = vstack([tabsRow, resultBody, statusBar], spacing: 0)
        for v in rv.arrangedSubviews { v.translatesAutoresizingMaskIntoConstraints = false; v.widthAnchor.constraint(equalTo: rv.widthAnchor).isActive = true }
        resultBody.setContentHuggingPriority(.init(1), for: .vertical)
        resultsBox.pin(rv)

        grid.onChanged = { [weak self] n in self?.changes = n; self?.updateStatus(); self?.updateDirty() }
        grid.onSubmit = { [weak self] in self?.submitResult() }

        split.isVertical = false
        split.dividerStyle = .thin
        split.delegate = self
        split.addArrangedSubview(editor)
        split.addArrangedSubview(resultsBox)
        let v = vstack([toolbar, split], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        root.pin(v)
        view = root
        editor.string = tab.params["sql"].str
        editor.language = language
        showEmptyResult()
        updateToolbar()
        Task { await start() }
    }

    override var preferredFirstResponder: NSView? { editor.textView }

    override func viewDidLayout() {
        super.viewDidLayout()
        if !splitPositioned, split.bounds.height > 100 {
            splitPositioned = true
            split.setPosition(split.bounds.height * CGFloat(tab.params["split"].double ?? 0.5), ofDividerAt: 0)
        }
    }
    private var splitPositioned = false

    func splitViewDidResizeSubviews(_ notification: Notification) {
        guard splitPositioned, split.bounds.height > 0 else { return }
        tab.params["split"] = JSON(Double(editor.frame.height / split.bounds.height))
    }

    func splitView(_ splitView: NSSplitView, constrainMinCoordinate p: CGFloat, ofSubviewAt i: Int) -> CGFloat { 60 }
    func splitView(_ splitView: NSSplitView, constrainMaxCoordinate p: CGFloat, ofSubviewAt i: Int) -> CGFloat { splitView.bounds.height - 80 }

    // MARK: 会话

    private func start() async {
        guard let c = await ensureConn() else { return }
        editor.language = language
        // 驱动的控制台能力（docs/drivers.md §4）：没有执行计划或手动事务的语言不显示对应按钮
        let console = Store.shared.server(tab.server)?.driver(c.driver)?.raw["console"] ?? .null
        explainBtn.isHidden = console["explain"].bool == false
        txBox.isHidden = console["transactions"].bool == false
        prodBadge.isHidden = !c.isProd
        view.needsDisplay = true
        (view as? ColorView)?.color = c.isProd ? Palette.color("prod_border").withAlphaComponent(0.04) : .textBackgroundColor
        await loadDatabases()
        if database.isEmpty && dialect == "sqlite" { database = "main" }
        do { try await openSession() } catch { Toast.error(error, in: view.window) }
        if tab.params["autorun"].boolValue {
            setParam("autorun", false)
            run(.all)
        }
    }

    /// 连接是不是关系库（驱动描述的 model）
    private var relational: Bool { (driverInfo?.model ?? "relational") == "relational" }

    /// 库下拉：关系库取 /databases（PostgreSQL 是当前 catalog 里的模式），其他按对象树根层的库（显示名按驱动，例如 Redis 的 db0）；
    /// 有 catalog 层且连接设置了「显示全部数据库」时另出数据库下拉
    private func loadDatabases() async {
        guard let c = conn else { return }
        dbPopup.removeAllItems()
        dbPopup.addItem(withTitle: tr("console.noDb"))
        dbPopup.lastItem?.representedObject = ""
        if relational {
            if let r = try? await API.get(tab.server, "/connections/\(c.id)/databases", catalog.isEmpty ? [:] : ["catalog": catalog]) {
                for d in r["databases"].arrayValue {
                    dbPopup.addItem(withTitle: d["name"].str)
                    dbPopup.lastItem?.representedObject = d["name"].str
                }
            }
            if !(driverInfo?.raw["levels"]["catalog"].str ?? "").isEmpty, c.params["show_all_databases"].boolValue,
               let root = try? await API.get(tab.server, "/connections/\(c.id)/nav", ["path": "[]"]) {
                let cats = root["nodes"].arrayValue.filter { $0["kind"].str == "catalog" }.map { $0["ref"]["catalog"].string ?? $0["name"].str }
                catPopup.removeAllItems()
                for x in cats { catPopup.addItem(withTitle: x); catPopup.lastItem?.representedObject = x }
                let cur = catalog.isEmpty ? c.params["database"].str : catalog
                if let i = catPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == cur }) { catPopup.selectItem(at: i) }
                catPopup.isHidden = cats.count < 2
            }
        } else if let r = try? await API.get(tab.server, "/connections/\(c.id)/nav", catalog.isEmpty ? ["path": "[]"] : ["path": "[]", "catalog": catalog]) {
            for n in r["nodes"].arrayValue where n["kind"].str == "database" {
                let name = n["ref"]["db"].string ?? n["name"].str
                dbPopup.addItem(withTitle: DriverUIRegistry.label(c.driver, n) ?? n["name"].str)
                dbPopup.lastItem?.representedObject = name
            }
        }
        if let i = dbPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == database }) { dbPopup.selectItem(at: i) }
        dbPopup.isHidden = dbPopup.numberOfItems <= 2 && dialect == "sqlite"
    }

    private func openSession() async throws {
        guard let c = conn else { return }
        var body: JSON = ["db": JSON(database)]
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        let r = try await API.post(tab.server, "/connections/\(c.id)/sessions", body)
        sid = r["id"].str
        readOnly = r["read_only"].boolValue
        inTx = false
        if database.isEmpty, let d = r["database"].string { database = d }
        updateToolbar()
    }

    private func withSession<T>(_ fn: () async throws -> T) async throws -> T {
        if sid.isEmpty { try await openSession() }
        do { return try await fn() } catch let e as CoreError where e.code == "session_gone" {
            if inTx { Toast.show(tr("console.txLost"), kind: "error", in: view.window) }
            try await openSession()
            return try await fn()
        }
    }

    override func closed() {
        if !sid.isEmpty {
            let s = sid, server = tab.server
            Task { _ = try? await API.del(server, "/sessions/\(s)") }
        }
        setParam("sql", JSON(editor.string))
    }

    override func confirmClose() async -> Bool {
        if changes > 0 || inTx {
            return await Dialogs.confirm(tr("client.close.pending_title", ["name": tab.title]), message: pendingWork ?? "", ok: tr("shell.closeTab"), danger: true, in: view.window)
        }
        return true
    }

    override var pendingWork: String? {
        var parts: [String] = []
        if inTx { parts.append(tr("client.console.pending_tx", ["name": tab.title])) }
        if changes > 0 { parts.append(tr("table.pending", n: changes) + "（\(tab.title)）") }
        return parts.isEmpty ? nil : parts.joined(separator: "\n")
    }

    override func persistParams() -> JSON {
        var p = tab.params
        p["sql"] = JSON(editor.string)
        p["autorun"] = false
        return p
    }

    // MARK: 执行

    enum Scope { case current, all, selection, text(String) }

    @objc func runStatement(_ sender: Any?) { run(.current) }
    @objc func runAll(_ sender: Any?) { run(.all) }
    @objc func cancelQuery(_ sender: Any?) { cancel() }
    @objc func explainQuery(_ sender: Any?) { explain() }
    @objc func formatCode(_ sender: Any?) { formatSQL() }
    @objc func txBegin(_ sender: Any?) { run(.text("BEGIN")) }
    @objc func txCommit(_ sender: Any?) { run(.text("COMMIT")) }
    @objc func txRollback(_ sender: Any?) { run(.text("ROLLBACK")) }
    @objc func lemiSave(_ sender: Any?) { if changes > 0 { submitResult() } else { saveFile(as: false) } }
    @objc func lemiSaveAs(_ sender: Any?) { saveFile(as: true) }

    @objc func validateMenuItem(_ item: NSMenuItem) -> Bool {
        switch item.action {
        case #selector(runStatement(_:)), #selector(runAll(_:)): return !running
        case #selector(explainQuery(_:)): return !running && !explainBtn.isHidden
        case #selector(cancelQuery(_:)): return running
        case #selector(txCommit(_:)), #selector(txRollback(_:)): return inTx && !running && !txBox.isHidden
        case #selector(txBegin(_:)): return !inTx && !readOnly && !running && !txBox.isHidden
        default: return true
        }
    }

    /// 取要执行的 SQL：选中的文字 > 光标所在语句（核心 lang.statement_at）> 全部。
    private func sqlFor(_ scope: Scope) async -> String {
        switch scope {
        case .text(let s): return s
        case .all: return editor.string
        case .selection: return editor.selectedText
        case .current:
            if editor.selectedRange.length > 0 { return editor.selectedText }
            if let r = await editor.statementAtCursor() { return (editor.string as NSString).substring(with: r) }
            return ""
        }
    }

    func run(_ scope: Scope) {
        Task { _ = await execute(scope) }
    }

    /// 执行并返回结果（智能体的 workspace_run_sql 也走这里）。
    @discardableResult
    func execute(_ scope: Scope) async -> [JSON]? {
        guard !running else { return nil }
        let sql = await sqlFor(scope)
        guard !sql.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, let c = await ensureConn() else { return nil }
        // SQL 只在生产库确认危险语句；Mongo / Redis / ES 的危险命令（删库、删索引、清空库…）任何环境都先确认（同网页版 registerLanguage 的 danger）
        if isSQLLanguage(language) {
            if c.isProd {
                let reasons = await dangerReasons(sql)
                if !reasons.isEmpty {
                    let msg = tr("console.prodDangerHint", ["name": c.name]) + "\n\n" + reasons.prefix(6).joined(separator: "\n")
                    guard await Dialogs.confirm(tr("console.prodDanger"), message: msg, ok: tr("console.runAnyway"), danger: true, in: view.window) else { return nil }
                }
            }
        } else {
            // 非 SQL：按服务端分类器（lang.classify 的 dangerous / confirm / forbidden 与 reason），任何环境都确认，原因去重
            var reasons: [String] = []
            for st in await classifyDanger(sql) {
                let r = st["reason"].string ?? st["keyword"].str
                if !r.isEmpty && !reasons.contains(r) { reasons.append(r) }
            }
            if !reasons.isEmpty {
                let msg = tr("console.dangerHint", ["name": c.name, "reasons": reasons.joined(separator: L10n.lang == "en" ? "; " : "；")])
                guard await Dialogs.confirm(tr("console.dangerTitle"), message: msg, ok: tr("console.runAnyway"), danger: true, in: view.window) else { return nil }
            }
        }
        running = true
        updateToolbar()
        explainView?.removeFromSuperview()
        explainView = nil
        do {
            let r = try await withSession { try await API.post(tab.server, "/sessions/\(sid)/execute", ["sql": JSON(sql), "text": JSON(sql), "max_rows": 500]) }
            results = r["results"].arrayValue
            inTx = r["in_tx"].boolValue
            if let d = r["database"].string, !d.isEmpty, d != database { database = d; selectDB(d) }
            activeResult = max(0, results.firstIndex { $0["kind"].str == "rows" || $0["kind"].str == "doc" || $0["kind"].str == "error" } ?? 0)
            if results.contains(where: { $0["class"]["kind"].str == "ddl" && $0["kind"].str != "error" }) {
                _ = try? await Core.shared.call("lang.invalidate", ["server": JSON(tab.server), "connection_id": JSON(c.id)])
                Sidebar.invalidate(server: tab.server, connection: c.id)
            }
        } catch {
            results = [["statement": JSON(sql), "kind": "error", "error": JSON(errorText(error)), "affected": 0, "duration_ms": 0]]
            activeResult = 0
        }
        running = false
        updateToolbar()
        showResults()
        return results
    }

    /// 生产库执行前的危险语句（核心 lang.classify 的 dangerous / reason：DROP、TRUNCATE、无 WHERE 的 UPDATE/DELETE 等），
    /// 每条一行「原因：语句开头」。
    private func dangerReasons(_ sql: String) async -> [String] {
        let ns = sql as NSString
        return await classifyDanger(sql).map { st in
            let s0 = st["start"].intValue, e0 = st["end"].intValue
            var head = s0 >= 0 && e0 <= ns.length && e0 > s0 ? ns.substring(with: NSRange(location: s0, length: e0 - s0)) : ""
            head = head.replacingOccurrences(of: "\n", with: " ").trimmingCharacters(in: .whitespaces)
            if head.count > 60 { head = String(head.prefix(60)) + "…" }
            let reason = st["reason"].string ?? st["keyword"].str
            return reason.isEmpty ? head : reason + "：" + head
        }
    }

    /// lang.classify 里要确认的语句：需要二次确认（dangerous）、任何档位都要确认（confirm）或一律禁止（forbidden）
    private func classifyDanger(_ sql: String) async -> [JSON] {
        guard let r = try? await Core.shared.call("lang.classify", ["language": JSON(language), "text": JSON(sql)]) else { return [] }
        return r["statements"].arrayValue.filter { $0["dangerous"].boolValue || $0["confirm"].boolValue || $0["forbidden"].boolValue }
    }

    private func cancel() {
        guard !sid.isEmpty else { return }
        Task {
            do { _ = try await API.post(tab.server, "/sessions/\(sid)/cancel") } catch { Toast.error(error, in: view.window) }
        }
    }

    private func explain() {
        Task {
            let sql = await sqlFor(.current)
            guard !sql.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
            do {
                let r = try await withSession { try await API.post(tab.server, "/sessions/\(sid)/explain", ["sql": JSON(sql), "text": JSON(sql)]) }
                showExplain(r)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func formatSQL() {
        Task {
            do { try await editor.format() } catch { Toast.show(tr("console.formatFailed") + errorText(error), kind: "error", in: view.window) }
        }
    }

    @objc private func dbChanged() {
        let db = (dbPopup.selectedItem?.representedObject as? String) ?? ""
        database = db
        if let c = conn { tab.title = c.name + (db.isEmpty ? "" : " · " + db) }
        guard !sid.isEmpty else { return }
        Task {
            do { _ = try await API.post(tab.server, "/sessions/\(sid)/use", ["db": JSON(db)]) } catch { Toast.error(error, in: view.window) }
        }
    }

    /// 换数据库（catalog）：结束当前会话（未提交的事务先确认），之后的语句在新数据库的会话里执行
    @objc private func catalogChanged() {
        let cat = (catPopup.selectedItem?.representedObject as? String) ?? ""
        guard cat != catalog, let c = conn else { return }
        Task {
            if inTx {
                guard await Dialogs.confirm(tr("console.switchCatalogTitle"), message: tr("console.switchCatalogHint"), ok: tr("common.confirm"), danger: true, in: view.window) else {
                    if let i = catPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == (catalog.isEmpty ? c.params["database"].str : catalog) }) { catPopup.selectItem(at: i) }
                    return
                }
            }
            if !sid.isEmpty { let s = sid; Task { _ = try? await API.del(tab.server, "/sessions/\(s)") } }
            sid = ""
            inTx = false
            database = ""
            setParam("catalog", JSON(cat))
            tab.title = c.name + (cat.isEmpty ? "" : " · " + cat)
            updateToolbar()
            await loadDatabases()
        }
    }

    private func selectDB(_ d: String) {
        if let i = dbPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == d }) { dbPopup.selectItem(at: i) }
    }

    private func fetchMore() {
        guard activeResult < results.count, results[activeResult]["has_more"].boolValue else { return }
        Task {
            do {
                let m = try await withSession { try await API.post(tab.server, "/sessions/\(sid)/fetch", ["n": 1000]) }
                var r = results[activeResult]
                r["rows"] = .array(r["rows"].arrayValue + m["rows"].arrayValue)
                r["has_more"] = m["has_more"]
                results[activeResult] = r
                grid.appendRows(m["rows"].arrayValue.map { $0.arrayValue })
                updateStatus()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    /// 结果是单表时直接改：核心 grid.changeset 组装变更集，/data/apply 在本会话里提交。
    private func submitResult() {
        guard activeResult < results.count, let c = conn else { return }
        let r = results[activeResult]
        let ed = r["editable"]
        guard ed["ok"].boolValue, grid.changeCount > 0 else { return }
        Task {
            do {
                let body = try await GridSubmit.changeset(grid: grid, db: ed["db"].str, table: ed["table"].str, key: ed["key"].stringArray, catalog: catalog)
                var b = body
                b["session"] = JSON(sid)
                let a = try await API.post(tab.server, "/connections/\(c.id)/data/apply", b)
                if let f = a["failed_at"].int, f >= 0 {
                    Toast.show(tr("table.applyFailed", ["n": String(f + 1), "err": a["error"].str]), kind: "error", in: view.window)
                    return
                }
                Toast.success(tr("table.applied", n: a["applied"].intValue), in: view.window)
                _ = await execute(.text(r["statement"].str))
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func exportResult() {
        guard let c = conn, activeResult < results.count else { return }
        ExportDialog.present(on: view.window, server: tab.server, conn: c, db: database, table: nil, where_: nil, orderBy: nil, sql: results[activeResult]["statement"].str, catalog: catalog)
    }

    private func runSQLFile() {
        guard let c = conn else { return }
        RunSQLFileDialog.present(on: view.window, server: tab.server, workspace: tab.workspace, conn: c, db: database)
    }

    // MARK: 结果显示

    private func showEmptyResult() {
        resultBody.removeAllSubviews()
        let hint = NSTextField.label(tr("console.emptyHint"), font: Theme.font, color: .tertiaryLabelColor)
        let keys = NSTextField.label("⌘↩ " + tr("console.run") + "    ⇧⌘↩ " + tr("console.runAll"), font: Theme.smallFont, color: .tertiaryLabelColor)
        let s = vstack([hint, keys], spacing: 6, align: .centerX)
        s.translatesAutoresizingMaskIntoConstraints = false
        resultBody.addSubview(s)
        s.centerXAnchor.constraint(equalTo: resultBody.centerXAnchor).isActive = true
        s.centerYAnchor.constraint(equalTo: resultBody.centerYAnchor).isActive = true
        resultTabs.items = []
        statusBar.isHidden = true
    }

    private func tabLabel(_ r: JSON, _ i: Int) -> String {
        switch r["kind"].str {
        case "rows", "doc", "text": return tr("console.result") + " \(i + 1)"
        case "error": return tr("console.error")
        default: return tr("console.exec") + " \(i + 1)"
        }
    }

    private func showResults() {
        guard !results.isEmpty else { showEmptyResult(); return }
        let n = min(results.count, 30)
        resultTabs.items = (0..<n).map { tabLabel(results[$0], $0) }
        resultTabs.icons = (0..<n).map { i in
            let k = results[i]["kind"].str
            return k == "error" ? ("error", Palette.color("danger")) : (k == "rows" ? ("table", nil) : ("check", Palette.color("success")))
        }
        resultTabs.selected = min(activeResult, n - 1)
        showActive()
    }


    private func showActive() {
        resultBody.removeAllSubviews()
        statusBar.isHidden = false
        guard activeResult < results.count else { return }
        let r = results[activeResult]
        switch r["kind"].str {
        case "rows":
            let ed = r["editable"]
            grid.editable = ed["ok"].boolValue
            grid.language = language
            grid.tableName = ed["table"].string
            grid.dbName = ed["db"].string
            grid.keyCols = ed["key"].stringArray
            grid.onFilter = nil
            grid.setData(columns: r["columns"].arrayValue.map(ResultColumn.init), rows: r["rows"].arrayValue.map { $0.arrayValue })
            // 驱动的行菜单（文档结果的「编辑整篇文档」等）：来源表由 editable 给出
            grid.extraCellMenu = { [weak self] row, _ in
                guard let self, let conn = self.conn else { return [] }
                return DriverUIRegistry.rowMenu(grid: self.grid, row: row, server: self.tab.server, ws: self.tab.workspace, conn: conn,
                                                db: ed["db"].string ?? self.database, table: ed["table"].str, catalog: self.catalog, window: self.view.window) { [weak self] in
                    // 改完文档后重跑这条结果的语句（同网页版）
                    self?.run(.text(r["statement"].str))
                }
            }
            if r["model"].str == "document" {
                // 文档结果：表格 / JSON / 树 切换，默认视图按语言（mongo、es 默认 JSON），选过的记在标签参数里
                let modes = ["table", "json", "tree"]
                let mode = tab.params["docView"].string ?? DriverUIRegistry.docView(language)
                let bar = SegmentBar(items: [tr("console.viewTable"), "JSON", tr("console.viewTree")], selected: modes.firstIndex(of: mode) ?? 0)
                bar.onChange = { [weak self] i in self?.setParam("docView", JSON(modes[i])); self?.showActive() }
                let content: NSView
                switch mode {
                case "json":
                    let v = CodeEditor(lineNumbers: true, editable: false)
                    v.language = "es"
                    v.string = Cells.rowsToDocs(columns: r["columns"].arrayValue, rows: r["rows"].arrayValue).pretty()
                    content = v
                case "tree":
                    let t = JSONTreeView()
                    t.set(Cells.rowsToDocs(columns: r["columns"].arrayValue, rows: r["rows"].arrayValue), expandDepth: 0)
                    content = t
                default: content = grid
                }
                let top = hstack([bar, spacer()], spacing: 0)
                let wrap = padded(top, NSEdgeInsets(top: 5, left: 8, bottom: 5, right: 8))
                let v = vstack([wrap, hline(), content], spacing: 0)
                for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
                content.setContentHuggingPriority(.init(1), for: .vertical)
                resultBody.pin(v)
            } else {
                resultBody.pin(grid)
            }
        case "doc":
            let v = CodeEditor(lineNumbers: true, editable: false)
            v.language = "es"
            v.string = r["doc"].pretty()
            resultBody.pin(v)
        default:
            let msg = r["kind"].str == "error" ? r["error"].str : (r["kind"].str == "text" ? r["text"].str : tr("console.affected", n: r["affected"].intValue) + (r["last_insert_id"].intValue > 0 ? " · LAST_INSERT_ID = \(r["last_insert_id"].intValue)" : ""))
            let stmt = r["statement"].str
            let code = NSTextField.label(stmt.count > 400 ? String(stmt.prefix(400)) + "…" : stmt, font: Theme.mono(11.5), color: .secondaryLabelColor)
            code.lineBreakMode = .byTruncatingTail
            let m = NSTextField.wrapping(msg, font: Theme.font, color: r["kind"].str == "error" ? Palette.color("danger") : .labelColor, width: 700)
            let s = vstack([code, m], spacing: 8)
            s.edgeInsets = NSEdgeInsets(top: 14, left: 16, bottom: 14, right: 16)
            let box = FlippedView()
            box.addSubview(s)
            s.translatesAutoresizingMaskIntoConstraints = false
            NSLayoutConstraint.activate([s.topAnchor.constraint(equalTo: box.topAnchor), s.leadingAnchor.constraint(equalTo: box.leadingAnchor),
                                         s.trailingAnchor.constraint(lessThanOrEqualTo: box.trailingAnchor)])
            resultBody.pin(box)
        }
        changes = 0
        updateStatus()
        updateDirty()
    }

    private func showExplain(_ r: JSON) {
        resultBody.removeAllSubviews()
        let v = ExplainView(format: r["format"].str, result: r["result"], language: language)
        explainView = v
        resultBody.pin(v)
        resultTabs.items = []
        statusBar.isHidden = true
    }

    private func updateStatus() {
        guard activeResult < results.count else { return }
        let r = results[activeResult]
        var parts: [String] = []
        if r["kind"].str == "rows" {
            parts.append("\(r["rows"].arrayValue.count)\(r["has_more"].boolValue ? "+" : "") " + tr("table.rows"))
        }
        parts.append(Format.ms(r["duration_ms"].intValue))
        statusLabel.stringValue = parts.joined(separator: " · ")
        fetchMoreBtn.isHidden = !(r["kind"].str == "rows" && r["has_more"].boolValue)
        let ed = r["editable"]
        reasonLabel.stringValue = r["kind"].str == "rows" && !ed["ok"].boolValue && !ed["reason"].str.isEmpty ? "· " + ed["reason"].str : ""
        exportBtn.isHidden = r["kind"].str != "rows"
        submitBtn.isHidden = changes == 0
        submitBtn.title = tr("table.submit") + " \(changes)"
    }

    private func updateToolbar() {
        runBtn.isEnabled = !running
        runAllBtn.isEnabled = !running
        cancelBtn.isEnabled = running
        if running { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
        readOnlyBadge.isHidden = !readOnly
        readOnlyBadge.toolTip = tr("console.readOnlyHint")
        txBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if !readOnly {
            if inTx {
                txBox.addArrangedSubview(Badge(tr("console.inTx"), color: Palette.color("warning")))
                let commit = Button(title: tr("console.commit")) { [weak self] in self?.run(.text("COMMIT")) }
                let rollback = Button(title: tr("console.rollback")) { [weak self] in self?.run(.text("ROLLBACK")) }
                for b in [commit, rollback] { b.controlSize = .small; b.bezelStyle = .recessed; txBox.addArrangedSubview(b) }
            } else {
                let begin = Button(title: tr("console.begin")) { [weak self] in self?.run(.text("BEGIN")) }
                begin.controlSize = .small
                begin.bezelStyle = .recessed
                begin.image = Icons.image("commit", size: 12)
                begin.imagePosition = .imageLeading
                txBox.addArrangedSubview(begin)
            }
        }
        updateDirty()
    }

    private func updateDirty() { tab.dirty = changes > 0 || inTx }

    // MARK: 智能体（workspace_read_view / workspace_run_sql）

    override func readState(maxRows: Int) -> JSON {
        var s = super.readState(maxRows: maxRows)
        s["db"] = JSON(database)
        s["sql"] = JSON(editor.string)
        s["in_tx"] = JSON(inTx)
        let rs: [JSON] = results.map { r in
            ["kind": r["kind"], "statement": r["statement"], "columns": JSON(r["columns"].arrayValue.map { $0["name"].str }),
             "rows_loaded": JSON(r["rows"].arrayValue.count), "affected": r["affected"], "error": r["error"], "duration_ms": r["duration_ms"],
             "sample": .array(r["rows"].arrayValue.prefix(20).map { row in .array(row.arrayValue.map { JSON(WorkspaceTools.clip(CellText.plain($0, nullText: "NULL"))) }) })]
        }
        s["results"] = .array(rs)
        if let shown = results.first(where: { $0["kind"].str == "rows" }) {
            s["visible_rows_sample"] = ["columns": JSON(shown["columns"].arrayValue.map { $0["name"].str }),
                                        "rows": .array(shown["rows"].arrayValue.prefix(maxRows).map { row in .array(row.arrayValue.map { JSON(WorkspaceTools.clip(CellText.plain($0, nullText: "NULL"))) }) })]
        }
        s["selection"] = WorkspaceTools.selection(grid.selectionSnapshot(maxRows: maxRows), offset: 0, maxRows: maxRows)
        s["total_loaded"] = JSON(results.reduce(0) { $0 + $1["rows"].arrayValue.count })
        return s
    }

    /// 智能体：写入 SQL 并执行全部。
    func runForAI(_ sql: String) async -> [JSON]? {
        editor.string = sql
        return await execute(.text(sql))
    }

    // MARK: 文件

    private func openFile() {
        guard let w = view.window else { return }
        let p = NSOpenPanel()
        p.allow(extensions: ["sql", "txt", "js", "json"])
        p.beginSheetModal(for: w) { [weak self] r in
            guard r == .OK, let url = p.url else { return }
            MainActor.assumeIsolated {
                self?.loadFile(url.path)
                ClientSettings.shared.addRecentFile(url.path)
            }
        }
    }

    /// 读 .sql 文件（file.read_text）：记住有没有 BOM，保存时原样带回；不是 UTF-8 的提示一下（无法识别的字符已被替换）。
    func loadFile(_ path: String) {
        Task {
            do {
                let t = try await Core.shared.call("file.read_text", ["path": JSON(path)])
                editor.string = t["text"].str
                fileBOM = t["bom"].boolValue
                setParam("file", JSON(path))
                tab.title = (path as NSString).lastPathComponent
                if t["valid_utf8"].bool == false { Toast.show(tr("client.console.not_utf8"), in: view.window) }
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func saveFile(as: Bool) {
        let existing = tab.params["file"].str
        if !`as`, !existing.isEmpty { write(to: existing); return }
        guard let w = view.window else { return }
        let p = NSSavePanel()
        p.allow(extensions: ["sql"])
        p.nameFieldStringValue = existing.isEmpty ? (tab.title.replacingOccurrences(of: " · ", with: "-")) + ".sql" : (existing as NSString).lastPathComponent
        p.beginSheetModal(for: w) { [weak self] r in
            guard r == .OK, let url = p.url else { return }
            MainActor.assumeIsolated { self?.write(to: url.path) }
        }
    }

    private func write(to path: String) {
        Task {
            do {
                _ = try await Core.shared.call("file.write_text", ["path": JSON(path), "text": JSON(editor.string), "bom": JSON(fileBOM)])
                setParam("file", JSON(path))
                tab.title = (path as NSString).lastPathComponent
                ClientSettings.shared.addRecentFile(path)
                Toast.success(tr("common.saved"), in: view.window)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    // MARK: 历史与收藏

    private func showHistory() {
        guard let c = conn else { return }
        let vc = HistoryPopover(server: tab.server, connId: c.id) { [weak self] sql in self?.insertSQL(sql) }
        presentPopover(vc, from: toolbar.stack.arrangedSubviews.first { ($0 as? IconButton)?.iconName == "history" })
    }

    private func showFavorites() {
        let vc = FavoritesPopover(server: tab.server, workspace: tab.workspace, connId: conn?.id ?? "") { [weak self] sql in self?.insertSQL(sql) }
        presentPopover(vc, from: toolbar.stack.arrangedSubviews.first { ($0 as? IconButton)?.iconName == "star" })
    }

    private func presentPopover(_ vc: NSViewController, from: NSView?) {
        let p = NSPopover()
        p.behavior = .transient
        p.contentViewController = vc
        p.show(relativeTo: (from ?? toolbar).bounds, of: from ?? toolbar, preferredEdge: .maxY)
    }

    private func insertSQL(_ sql: String) {
        let ed = editor
        let sel = ed.selectedRange
        ed.textView.insertText(sql, replacementRange: sel)
        ed.focus()
    }

    private func addFavorite() {
        Task {
            let sql = editor.selectedRange.length > 0 ? editor.selectedText : editor.string
            guard !sql.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                  let name = await Dialogs.prompt(tr("mac.console.addFavorite"), message: tr("mac.console.favoriteName"), in: view.window), !name.isEmpty else { return }
            do {
                _ = try await API.post(tab.server, "/workspaces/\(tab.workspace)/saved-queries", ["name": JSON(name), "sql": JSON(sql), "connection_id": JSON(conn?.id ?? ""), "shared": false, "folder": ""])
                Toast.success(tr("common.saved"), in: view.window)
            } catch { Toast.error(error, in: view.window) }
        }
    }
}

/// 提交表格改动：核心 grid.changeset 把界面记录的改动组装成 spec §9.2 的变更集。
enum GridSubmit {
    static func changeset(grid: DataGridView, db: String, table: String, key: [String], catalog: String = "", dryRun: Bool = false) async throws -> JSON {
        let r = try await Core.shared.call("grid.changeset", [
            "db": JSON(db), "table": JSON(table), "key": JSON(key),
            "columns": .array(grid.model.columns.map { $0.raw }), "edits": grid.editsPayload(),
        ])
        var body: JSON = r["changes"].isArray ? r : (r.isArray ? ["changes": r] : r)
        if body["db"].isNull { body["db"] = JSON(db) }
        if body["table"].isNull { body["table"] = JSON(table) }
        if body["key"].isNull { body["key"] = JSON(key) }
        if !catalog.isEmpty { body["catalog"] = JSON(catalog) }
        body["dry_run"] = JSON(dryRun)
        return body
    }
}
