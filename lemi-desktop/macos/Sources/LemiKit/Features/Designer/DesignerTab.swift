import AppKit

/// 表结构设计器（网页版 modules/designer/DesignerTab.vue）：列 / 索引 / 外键 / 表选项分区编辑，
/// 服务端按差异生成 DDL（POST /connections/{cid}/designer），执行前预览。
final class DesignerTab: TabController {
    private var draft = TableDraft()
    private var snapshot = ""
    private var info: JSON = .null
    private var tables: [String] = []
    private var section = "columns"
    private let sections = SegmentBar()
    private let body = NSView()
    private let colsTable = EditTable()
    private let idxTable = EditTable()
    private let fkTable = EditTable()
    private let optionsView = NSView()
    private let problems = MessageBar()
    private let addBtn = Button(title: "")
    private let execBtn = Button(title: tr("designer.execute"))
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private var optFields: [String: NSTextField] = [:]

    /// 自测用：不连服务端，构造的连接与表结构（GET /tables/{t} 的返回）
    private var fixedConn: Conn?
    private var previewInfo: JSON?
    override var conn: Conn? { fixedConn ?? super.conn }

    static func preview(tab: WorkspaceTab, conn: Conn, info: JSON) -> DesignerTab {
        let t = DesignerTab(tab: tab)
        t.fixedConn = conn
        t.previewInfo = info
        return t
    }

    private var db: String { tab.params["database"].str }
    private var tableName: String { tab.params["table"].str }
    private var catalog: String { tab.params["catalog"].str }
    private var isNew: Bool { tableName.isEmpty }
    private var isMy: Bool { dialect == "mysql" }
    private var canExec: Bool { conn?.canWrite ?? false }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        let keys = ["columns", "indexes", "fks", "options"]
        sections.items = keys.map { tr("designer.sec." + $0) }
        sections.selected = keys.firstIndex(of: tab.params["section"].string ?? "columns") ?? 0
        section = keys[sections.selected]
        sections.onChange = { [weak self] _ in self?.sectionChanged() }
        addBtn.controlSize = .small
        addBtn.image = Icons.image("plus", size: 12)
        addBtn.imagePosition = .imageLeading
        addBtn.handler = { [weak self] in self?.addCurrent() }
        let remove = IconButton(icon: "minus", tooltip: tr("common.remove")) { [weak self] in self?.removeCurrent() }
        let up = IconButton(icon: "arrow-up", tooltip: tr("designer.moveUp")) { [weak self] in self?.moveColumn(-1) }
        let down = IconButton(icon: "arrow-down", tooltip: tr("designer.moveDown")) { [weak self] in self?.moveColumn(1) }
        let reload = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.reload() }
        let reset = IconButton(icon: "undo", tooltip: tr("designer.resetChanges")) { [weak self] in self?.reset() }
        let preview = Button(title: tr("designer.previewSql")) { [weak self] in self?.openPreview(forExec: false) }
        preview.controlSize = .small
        execBtn.controlSize = .small
        execBtn.keyEquivalent = ""
        execBtn.handler = { [weak self] in self?.openPreview(forExec: true) }
        let bar = ToolbarView()
        bar.add(sections)
        bar.separator()
        bar.add(addBtn, remove, up, down)
        bar.separator()
        bar.add(reload, reset, status)
        bar.flexible()
        bar.add(preview, execBtn)
        setupTables()
        let v = vstack([bar, padded(problems, NSEdgeInsets(top: 4, left: 10, bottom: 0, right: 10)), body], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        Task { await load() }
    }

    private func load() async {
        guard let c = await ensureConn() else { return }
        if let pi = previewInfo {
            info = pi
            draft = TableDraft.from(pi, dialect: dialect)
            snapshot = draft.snapshot
            execBtn.isEnabled = canExec
            refreshAll()
            return
        }
        status.stringValue = tr("common.loading")
        do {
            if isNew {
                info = .null
                draft = TableDraft.new(dialect: dialect)
            } else {
                info = try await API.get(tab.server, "/connections/\(c.id)/databases/\(API.seg(db))/tables/\(API.seg(tableName))", catalog.isEmpty ? [:] : ["catalog": catalog])
                draft = TableDraft.from(info, dialect: dialect)
            }
            snapshot = draft.snapshot
            status.stringValue = info["kind"].str == "view" ? tr("designer.isView") : ""
            execBtn.isEnabled = canExec && info["kind"].str != "view"
            if let r = try? await API.get(tab.server, "/connections/\(c.id)/databases/\(API.seg(db))/objects", catalog.isEmpty ? [:] : ["catalog": catalog]) {
                tables = r["tables"].arrayValue.map { $0["name"].str }
            }
        } catch {
            status.stringValue = errorText(error)
        }
        refreshAll()
    }

    private func refreshAll() {
        colsTable.reload(); idxTable.reload(); fkTable.reload()
        buildOptions()
        showSection()
        markDirty()
    }

    private func markDirty() { tab.dirty = draft.snapshot != snapshot }

    // MARK: 表格

    private func setupTables() {
        let types = { [weak self] in TableDraft.types(self?.dialect ?? "mysql").map { ($0, $0) } }
        var cols: [EditTable.Col] = [
            .init(id: "pk", title: tr("designer.col.pk"), width: 40, kind: .check),
            .init(id: "name", title: tr("designer.col.name"), width: 160, kind: .mono),
            .init(id: "type", title: tr("designer.col.type"), width: 150, kind: .combo, options: types),
            .init(id: "nullable", title: tr("designer.col.nullable"), width: 46, kind: .check, enabled: { [weak self] r in !(self?.draft.cols[r].pk ?? false) }),
            .init(id: "def_mode", title: tr("designer.col.default"), width: 76, kind: .popup, options: {
                [("none", tr("designer.def.none")), ("null", "NULL"), ("value", tr("designer.def.value")), ("expr", tr("designer.def.expr"))]
            }),
            .init(id: "def_value", title: "", width: 130, kind: .mono, enabled: { [weak self] r in ["value", "expr"].contains(self?.draft.cols[r].defMode ?? "") }),
            .init(id: "auto", title: tr("designer.col.autoInc"), width: 46, kind: .check),
            .init(id: "comment", title: tr("designer.col.comment"), width: 200, kind: .text),
        ]
        colsTable.cols = cols
        colsTable.count = { [weak self] in self?.draft.cols.count ?? 0 }
        colsTable.get = { [weak self] r, id in
            guard let c = self?.draft.cols[r] else { return .null }
            switch id {
            case "pk": return JSON(c.pk)
            case "name": return JSON(c.name)
            case "type": return JSON(c.type)
            case "nullable": return JSON(c.pk ? false : c.nullable)
            case "def_mode": return JSON(c.defMode)
            case "def_value": return JSON(c.defValue)
            case "auto": return JSON(c.autoInc)
            case "comment": return JSON(c.comment)
            case "charset": return JSON(c.charset)
            case "collation": return JSON(c.collation)
            case "on_update": return JSON(c.onUpdate)
            case "invisible": return JSON(c.invisible)
            case "identity": return JSON(c.autoInc ? (c.identity.isEmpty ? "by default" : c.identity) : "")
            case "using": return JSON(c.using)
            default: return .null
            }
        }
        colsTable.set = { [weak self] r, id, v in
            guard let self, r < self.draft.cols.count else { return }
            let c = self.draft.cols[r]
            switch id {
            case "pk": c.pk = v.boolValue; if c.pk { c.nullable = false }; self.colsTable.reload()
            case "name": let old = c.name; c.name = v.str; self.draft.renameRefs(from: old, to: c.name)
            case "type": c.type = v.str
            case "nullable": c.nullable = v.boolValue
            case "def_mode": c.defMode = v.str; self.colsTable.reload()
            case "def_value": c.defValue = v.str
            case "auto": c.autoInc = v.boolValue; self.colsTable.reload()
            case "comment": c.comment = v.str
            case "charset": c.charset = v.str
            case "collation": c.collation = v.str
            case "on_update": c.onUpdate = v.str
            case "invisible": c.invisible = v.boolValue
            case "identity": c.identity = v.str
            case "using": c.using = v.str
            default: break
            }
            self.markDirty()
        }
        idxTable.cols = [
            .init(id: "name", title: tr("designer.idxName"), width: 180, kind: .mono, enabled: { [weak self] r in self?.draft.idx[r].locked.isEmpty ?? true }),
            .init(id: "kind", title: tr("designer.idxType"), width: 90, kind: .popup, options: { [weak self] in
                let all = ["index", "unique"] + ((self?.dialect ?? "") == "mysql" ? ["fulltext", "spatial"] : [])
                return all.map { ($0, tr("designer.idxKind." + $0)) }
            }, enabled: { [weak self] r in self?.draft.idx[r].locked.isEmpty ?? true }),
            .init(id: "columns", title: tr("designer.sec.columns"), width: 260, kind: .mono, enabled: { [weak self] r in self?.draft.idx[r].locked.isEmpty ?? true }),
            .init(id: "comment", title: tr("designer.col.comment"), width: 200, kind: .text),
        ]
        idxTable.count = { [weak self] in self?.draft.idx.count ?? 0 }
        idxTable.get = { [weak self] r, id in
            guard let ix = self?.draft.idx[r] else { return .null }
            switch id {
            case "name": return JSON(ix.locked == "auto" ? ix.name + "（" + tr("designer.idxAuto") + "）" : ix.name)
            case "kind": return JSON(ix.kind)
            case "columns": return JSON(ix.columnsText)
            default: return JSON(ix.comment)
            }
        }
        idxTable.set = { [weak self] r, id, v in
            guard let self, r < self.draft.idx.count else { return }
            let ix = self.draft.idx[r]
            switch id {
            case "name": ix.name = v.str
            case "kind": ix.kind = v.str
            case "columns": ix.columnsText = v.str
            default: ix.comment = v.str
            }
            self.markDirty()
        }
        let actions = { [weak self] in [("", tr("designer.fkDefault"))] + TableDraft.fkActions(self?.dialect ?? "mysql").map { ($0, $0) } }
        fkTable.cols = [
            .init(id: "name", title: tr("designer.fkName"), width: 160, kind: .mono),
            .init(id: "columns", title: tr("designer.fkColumn"), width: 160, kind: .mono),
            .init(id: "ref_table", title: tr("designer.refTable"), width: 160, kind: .combo, options: { [weak self] in (self?.tables ?? []).map { ($0, $0) } }),
            .init(id: "ref_columns", title: tr("designer.refColumn"), width: 160, kind: .mono),
            .init(id: "on_delete", title: "ON DELETE", width: 110, kind: .popup, options: actions),
            .init(id: "on_update", title: "ON UPDATE", width: 110, kind: .popup, options: actions),
        ]
        fkTable.count = { [weak self] in self?.draft.fks.count ?? 0 }
        fkTable.get = { [weak self] r, id in
            guard let f = self?.draft.fks[r] else { return .null }
            switch id {
            case "name": return JSON(f.name)
            case "columns": return JSON(f.columnsText)
            case "ref_table": return JSON(f.refTable)
            case "ref_columns": return JSON(f.refText)
            case "on_delete": return JSON(f.onDelete)
            default: return JSON(f.onUpdate)
            }
        }
        fkTable.set = { [weak self] r, id, v in
            guard let self, r < self.draft.fks.count else { return }
            let f = self.draft.fks[r]
            switch id {
            case "name": f.name = v.str
            case "columns": f.columnsText = v.str
            case "ref_table": f.refTable = v.str
            case "ref_columns": f.refText = v.str
            case "on_delete": f.onDelete = v.str
            default: f.onUpdate = v.str
            }
            self.markDirty()
        }
        _ = cols
        Task {
            _ = await ensureConn()
            if isMy {
                cols.append(contentsOf: [
                    .init(id: "charset", title: tr("designer.col.charset"), width: 100, kind: .combo, options: { TableDraft.charsets.map { ($0, $0) } }),
                    .init(id: "collation", title: tr("designer.col.collation"), width: 150, kind: .combo, options: { TableDraft.collations.map { ($0, $0) } }),
                    .init(id: "on_update", title: "ON UPDATE", width: 150, kind: .mono),
                    .init(id: "invisible", title: tr("designer.col.invisible"), width: 60, kind: .check),
                ])
                colsTable.cols = cols
            } else if dialect == "postgres" {
                cols.append(contentsOf: pgColumns())
                colsTable.cols = cols
            }
        }
    }

    /// PostgreSQL 的列：identity 方式（只对自增列有效）、改类型时的 USING（只对已有列有效）、排序规则
    private func pgColumns() -> [EditTable.Col] {
        [
            .init(id: "identity", title: tr("postgres.designer.identity"), width: 110, kind: .popup,
                  options: { [("by default", "BY DEFAULT"), ("always", "ALWAYS")] },
                  enabled: { [weak self] r in self?.draft.cols[r].autoInc ?? false }),
            .init(id: "using", title: "USING", width: 160, kind: .mono, enabled: { [weak self] r in !(self?.draft.cols[r].origName.isEmpty ?? true) }),
            .init(id: "collation", title: tr("designer.col.collation"), width: 120, kind: .mono),
        ]
    }

    private func buildOptions() {
        optionsView.removeAllSubviews()
        optFields.removeAll()
        let grid = NSGridView()
        grid.rowSpacing = 8
        grid.columnSpacing = 10
        func row(_ key: String, _ label: String, _ value: String, combo: [String]? = nil, help: String? = nil) {
            let f: NSTextField
            if let items = combo {
                let cb = NSComboBox()
                cb.addItems(withObjectValues: items)
                cb.stringValue = value
                f = cb
            } else {
                f = NSTextField.input(value)
            }
            f.font = Theme.font
            f.widthAnchor.constraint(equalToConstant: 320).isActive = true
            f.delegate = optDelegate
            f.identifier = .init(key)
            optFields[key] = f
            let l = NSTextField.label(label + "：", font: Theme.font)
            l.alignment = .right
            var right: NSView = f
            if let h = help { right = hstack([f, InfoButton(h)], spacing: 4) }
            grid.addRow(with: [l, right])
        }
        row("name", tr("designer.opt.name"), draft.name)
        if isMy {
            row("comment", tr("designer.opt.comment"), draft.comment)
            row("engine", tr("designer.opt.engine"), draft.engine, combo: TableDraft.engines)
            row("charset", tr("designer.opt.charset"), draft.charset, combo: TableDraft.charsets, help: tr("designer.collationTip"))
            row("collation", tr("designer.opt.collation"), draft.collation, combo: TableDraft.collations.filter { draft.charset.isEmpty || $0.hasPrefix(draft.charset) || $0 == draft.collation })
            row("auto_increment", tr("designer.opt.autoInc"), draft.autoInc, help: tr("designer.autoIncTip"))
        } else if dialect == "postgres" {
            row("comment", tr("designer.opt.comment"), draft.comment)
            row("tablespace", tr("postgres.designer.tablespace"), draft.tablespace)
            row("auto_increment", tr("postgres.designer.restart"), draft.autoInc, help: tr("postgres.designer.restartTip"))
        }
        if grid.numberOfColumns > 0 { grid.column(at: 0).xPlacement = .trailing }
        let note = !isMy && dialect == "sqlite" ? NSTextField.secondary(tr("designer.sqliteOptions")) : NSView()
        let v = vstack(dialect == "postgres" ? [grid, checksEditor()] : [grid, note], spacing: 16)
        v.edgeInsets = NSEdgeInsets(top: 20, left: 20, bottom: 20, right: 20)
        optionsView.addSubview(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        v.topAnchor.constraint(equalTo: optionsView.topAnchor).isActive = true
        v.leadingAnchor.constraint(equalTo: optionsView.leadingAnchor).isActive = true
    }

    private lazy var optDelegate = OptionsDelegate { [weak self] key, value in
        guard let self else { return }
        switch key {
        case "name": self.draft.name = value
        case "comment": self.draft.comment = value
        case "engine": self.draft.engine = value
        case "charset": self.draft.charset = value
        case "collation": self.draft.collation = value
        case "auto_increment": self.draft.autoInc = value
        case "tablespace": self.draft.tablespace = value
        default: break
        }
        self.markDirty()
    }

    /// PostgreSQL 的检查约束：名称（可空）+ 表达式；继承来的只读显示，NOT VALID 的标出来
    private func checksEditor() -> NSView {
        let box = NSStackView()
        box.orientation = .vertical
        box.alignment = .leading
        box.spacing = 6
        let add = Button(title: tr("postgres.designer.addCheck")) { [weak self] in
            guard let self else { return }
            self.draft.checks.append(CheckDraft())
            self.markDirty()
            self.buildOptions()
        }
        add.controlSize = .small
        add.image = Icons.image("plus", size: Theme.s(11))
        add.imagePosition = .imageLeading
        box.addArrangedSubview(hstack([NSTextField.label(tr("postgres.designer.checks"), font: Theme.font(13, .semibold)), add], spacing: 10))
        if draft.checks.isEmpty { box.addArrangedSubview(NSTextField.label(tr("postgres.designer.noChecks"), font: Theme.font, color: .secondaryLabelColor)) }
        for (i, k) in draft.checks.enumerated() {
            let name = NSTextField.input(k.name, placeholder: tr("postgres.designer.checkName"))
            name.font = Theme.mono(12)
            name.widthAnchor.constraint(equalToConstant: 180).isActive = true
            let expr = NSTextField.input(k.expr, placeholder: "price > 0")
            expr.font = Theme.mono(12)
            expr.widthAnchor.constraint(equalToConstant: 320).isActive = true
            for f in [name, expr] { f.isEnabled = !k.inherited }
            let w1 = FieldWatcher(field: name) { [weak self] v in k.name = v; self?.markDirty() }
            objc_setAssociatedObject(name, &FieldWatcher.key, w1, .OBJC_ASSOCIATION_RETAIN)
            let w2 = FieldWatcher(field: expr) { [weak self] v in k.expr = v; self?.markDirty() }
            objc_setAssociatedObject(expr, &FieldWatcher.key, w2, .OBJC_ASSOCIATION_RETAIN)
            var views: [NSView] = [name, expr]
            if k.inherited { views.append(Badge(tr("postgres.designer.inherited"))) } else if k.notValid { views.append(Badge("NOT VALID", color: Palette.color("warning"))) }
            let del = IconButton(icon: "trash", tooltip: tr("common.delete")) { [weak self] in
                guard let self else { return }
                self.draft.checks.remove(at: i)
                self.markDirty()
                self.buildOptions()
            }
            del.isEnabled = !k.inherited
            views.append(del)
            box.addArrangedSubview(hstack(views, spacing: 6))
        }
        return box
    }

    // MARK: 分区与增删

    private func sectionChanged() {
        let keys = ["columns", "indexes", "fks", "options"]
        section = keys[sections.selected]
        setParam("section", JSON(section))
        showSection()
    }

    private func showSection() {
        body.removeAllSubviews()
        let v: NSView
        switch section {
        case "indexes": v = idxTable; addBtn.title = tr("designer.addIndex")
        case "fks": v = fkTable; addBtn.title = tr("designer.addFk")
        case "options": v = optionsView; addBtn.title = ""
        default: v = colsTable; addBtn.title = tr("designer.addColumn")
        }
        addBtn.isHidden = section == "options"
        body.pin(v)
    }

    private func addCurrent() {
        switch section {
        case "columns":
            let at = colsTable.selectedRow >= 0 ? colsTable.selectedRow + 1 : draft.cols.count
            draft.cols.insert(TableDraft.newColumn(dialect), at: at)
            colsTable.reload()
            colsTable.table.selectRowIndexes([at], byExtendingSelection: false)
            colsTable.table.editColumn(1, row: at, with: nil, select: true)
        case "indexes":
            draft.idx.append(IdxDraft())
            idxTable.reload()
        case "fks":
            draft.fks.append(FkDraft(db: db))
            fkTable.reload()
        default: break
        }
        markDirty()
    }

    private func removeCurrent() {
        switch section {
        case "columns":
            let r = colsTable.selectedRow
            guard r >= 0, r < draft.cols.count else { return }
            draft.dropRefs(draft.cols[r].name)
            draft.cols.remove(at: r)
            colsTable.reload()
        case "indexes":
            let r = idxTable.selectedRow
            guard r >= 0, r < draft.idx.count, draft.idx[r].locked != "auto" else { return }
            draft.idx.remove(at: r)
            idxTable.reload()
        case "fks":
            let r = fkTable.selectedRow
            guard r >= 0, r < draft.fks.count else { return }
            draft.fks.remove(at: r)
            fkTable.reload()
        default: break
        }
        markDirty()
    }

    private func moveColumn(_ d: Int) {
        guard section == "columns" else { return }
        let r = colsTable.selectedRow
        let t = r + d
        guard r >= 0, t >= 0, t < draft.cols.count else { return }
        draft.cols.swapAt(r, t)
        colsTable.reload()
        colsTable.table.selectRowIndexes([t], byExtendingSelection: false)
        markDirty()
    }

    private func reload() {
        Task {
            if tab.dirty {
                guard await Dialogs.confirm(tr("designer.discardTitle"), message: tr("designer.discardHint"), ok: tr("designer.discard"), danger: true, in: view.window) else { return }
            }
            await load()
        }
    }

    private func reset() {
        Task {
            guard await Dialogs.confirm(tr("designer.discardTitle"), message: tr("designer.discardHint"), ok: tr("designer.discard"), danger: true, in: view.window) else { return }
            await load()
        }
    }

    // MARK: 预览与执行

    private func payload(execute: Bool) -> JSON {
        var p: JSON = ["db": JSON(db), "table": JSON(tableName), "design": draft.design(dialect: dialect), "execute": JSON(execute)]
        if !catalog.isEmpty { p["catalog"] = JSON(catalog) }
        return p
    }

    private func openPreview(forExec: Bool) {
        view.window?.makeFirstResponder(nil) // 提交正在编辑的单元格
        guard let c = conn else { return }
        let probs = draft.validate(dialect: dialect)
        if let first = probs.first {
            problems.show(first.1 + (probs.count > 1 ? "  " + tr("designer.moreProblems", n: probs.count - 1) : ""))
            let keys = ["columns", "indexes", "fks", "options"]
            sections.selected = keys.firstIndex(of: first.0) ?? 0
            sectionChanged()
            return
        }
        problems.clear()
        Task {
            do {
                let r = try await API.post(tab.server, "/connections/\(c.id)/designer", payload(execute: false))
                let st = r["statements"].stringArray
                if forExec && st.isEmpty { Toast.show(tr("designer.noChanges"), in: view.window); return }
                presentPreview(st, forExec: forExec)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func presentPreview(_ statements: [String], forExec: Bool) {
        guard let w = view.window else { return }
        let sql = statements.map { $0.trimmingCharacters(in: .whitespacesAndNewlines).replacingOccurrences(of: ";$", with: "", options: .regularExpression) + ";" }.joined(separator: "\n\n")
        let vc = NSViewController()
        let ed = CodeEditor(lineNumbers: true, editable: false)
        ed.language = language
        ed.string = sql
        let msg = MessageBar()
        let sheet = NSWindow(contentViewController: vc)
        let close = Button(title: tr("common.close")) { [weak sheet] in if let s = sheet { s.sheetParent?.endSheet(s) } }
        close.keyEquivalent = "\u{1b}"
        let copy = Button(title: tr("common.copy")) { Clipboard.copy(sql); Toast.show(tr("common.copied")) }
        let toConsole = Button(title: tr("designer.toConsole")) { [weak self, weak sheet] in
            if let s = sheet { s.sheetParent?.endSheet(s) }
            guard let self, let c = self.conn else { return }
            Open.console(self.tab.server, self.tab.workspace, c, db: self.db, catalog: self.catalog, sql: sql)
        }
        let exec = Button(title: tr("designer.execute"), primary: true)
        exec.isEnabled = canExec
        exec.handler = { [weak self, weak sheet, weak exec] in
            guard let self, let sheet else { return }
            exec?.isEnabled = false
            Task {
                if await self.execute(msg: msg) { sheet.sheetParent?.endSheet(sheet) } else { exec?.isEnabled = true }
            }
        }
        let title = NSTextField.label(forExec ? tr("designer.confirmExec") : tr("designer.previewSql"), font: Theme.boldFont)
        var extra: [NSView] = []
        if dialect == "sqlite" && sql.contains("_lemi_old") { extra.append(NSTextField.secondary(tr("designer.rebuildHint"))) }
        let v = vstack([title] + extra + [ed, msg, hstack([copy, toConsole, spacer(), close, exec], spacing: 8)], spacing: 10)
        v.edgeInsets = NSEdgeInsets(top: 14, left: 16, bottom: 14, right: 16)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -32).isActive = true }
        ed.heightAnchor.constraint(greaterThanOrEqualToConstant: 300).isActive = true
        vc.view = v
        sheet.styleMask = [.titled, .resizable]
        sheet.setContentSize(NSSize(width: 780, height: 480))
        w.beginSheet(sheet)
    }

    private func execute(msg: MessageBar) async -> Bool {
        guard let c = conn, canExec else { return false }
        if c.isProd {
            guard await Dialogs.confirm(tr("designer.prodTitle"), message: tr("designer.prodHint", ["name": c.name]), ok: tr("designer.execute"), danger: true, in: view.window) else { return false }
        }
        let body = payload(execute: true)
        do {
            let r = try await API.post(tab.server, "/connections/\(c.id)/designer", body)
            let results = r["results"].arrayValue
            Sidebar.invalidate(server: tab.server, connection: c.id)
            _ = try? await Core.shared.call("lang.invalidate", ["server": JSON(tab.server), "connection_id": JSON(c.id)])
            if let bad = results.firstIndex(where: { $0["kind"].str == "error" }) {
                msg.show(tr("designer.execFailed", ["n": String(bad + 1), "error": results[bad]["error"].str]))
                return false
            }
            Toast.success(tr("designer.execOk"), in: view.window)
            let newName = body["design"]["name"].str
            if !newName.isEmpty && newName != tableName {
                tab.params["table"] = JSON(newName)
                tab.key = "designer:\(tab.server):\(c.id):\(catalog):\(db):\(newName)"
                tab.title = newName + " · " + tr("designer.design")
            }
            await load()
            return true
        } catch {
            msg.show(errorText(error))
            return false
        }
    }

    override func confirmClose() async -> Bool {
        if tab.dirty {
            return await Dialogs.confirm(tr("designer.discardTitle"), message: tr("designer.discardHint"), ok: tr("designer.discard"), danger: true, in: view.window)
        }
        return true
    }

    override var pendingWork: String? { tab.dirty ? tr("designer.unsaved") + "（\(tab.title)）" : nil }
}

final class OptionsDelegate: NSObject, NSTextFieldDelegate, NSComboBoxDelegate {
    let fn: (String, String) -> Void
    init(_ fn: @escaping (String, String) -> Void) { self.fn = fn }
    func controlTextDidChange(_ obj: Notification) {
        if let f = obj.object as? NSTextField, let k = f.identifier?.rawValue { fn(k, f.stringValue) }
    }
    func comboBoxSelectionDidChange(_ notification: Notification) {
        if let c = notification.object as? NSComboBox, let k = c.identifier?.rawValue, c.indexOfSelectedItem >= 0 {
            fn(k, (c.itemObjectValue(at: c.indexOfSelectedItem) as? String) ?? c.stringValue)
        }
    }
}
