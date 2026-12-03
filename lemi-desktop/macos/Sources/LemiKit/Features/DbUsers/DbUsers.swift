import AppKit

/// 数据库账号与权限（docs/drivers.md §12.9，网页版 modules/dbusers）：
/// - 驱动实现 AccountAdmin 时按 GET /accounts 的元数据通用渲染：左边账号列表，右边选中账号的授权与规则（/accounts/detail），
///   列表操作与行操作按 fields 生成表单，先 POST /accounts/plan 预览语句（口令已打码），确认后执行；
/// - MySQL 用旧接口（/users、/users?user=&host= 取授权、/users/sql 预览与执行），换成同样的形状：新建、只读账号向导、改口令、锁定 / 解锁、授权、回收、删除。
/// 只对连接管理者开放；只读连接只能预览不能执行；生产连接执行前再确认一次。
enum DbUsers {
    static func register() {
        TabRegistry.register("dbusers", icon: "users") { DbUsersTab(tab: $0) }
        Sidebar.connMenuExtras.append { c, conn in
            guard Store.shared.server(c.sid)?.driver(conn.driver)?.has("users") == true, conn.canManage else { return [] }
            return [menuItem(tr("dbusers.title"), icon: "users") { open(c.sid, c.ws, conn) }]
        }
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, _ conn: Conn) -> WorkspaceTab {
        TabManager.shared.open(kind: "dbusers", server: server, workspace: ws, connectionId: conn.id, params: [:],
                               title: conn.name + " · " + tr("dbusers.title"), key: "dbusers:\(conn.id)")
    }

    /// MySQL 权限分组（与服务端 privWhitelist 一致）
    static let privGroups: [(String, [String])] = [
        ("data", ["SELECT", "INSERT", "UPDATE", "DELETE"]),
        ("structure", ["CREATE", "DROP", "ALTER", "INDEX", "REFERENCES", "CREATE VIEW", "SHOW VIEW", "TRIGGER"]),
        ("routine", ["EXECUTE", "CREATE ROUTINE", "ALTER ROUTINE", "EVENT"]),
        ("other", ["LOCK TABLES", "CREATE TEMPORARY TABLES", "PROCESS", "RELOAD", "SHOW DATABASES", "REPLICATION CLIENT", "REPLICATION SLAVE"]),
    ]

    /// MySQL 旧接口的元数据（同通用 AccountsInfo 的形状）
    static func mysqlInfo() -> JSON {
        func f(_ key: String, _ label: String, _ type: String = "text", required: Bool = false, def: JSON = .null, help: String = "", secret: Bool = false) -> JSON {
            var j: JSON = ["key": JSON(key), "label": JSON(label), "type": JSON(type), "required": JSON(required), "secret": JSON(secret)]
            if !def.isNull { j["default"] = def }
            if !help.isEmpty { j["help"] = JSON(help) }
            return j
        }
        let user = f("user", tr("dbusers.user"), required: true), host = f("host", tr("dbusers.host"), def: "%", help: tr("dbusers.hostTip"))
        let target = [f("database", tr("dbusers.database"), def: "*"), f("table", tr("dbusers.table"))]
        let privs = f("privileges", tr("dbusers.grants"), "privileges", required: true)
        return [
            "title": JSON(tr("dbusers.title")),
            "columns": [["key": "user", "label": JSON(tr("dbusers.user"))], ["key": "host", "label": JSON(tr("dbusers.host"))],
                        ["key": "plugin", "label": "plugin"], ["key": "locked", "label": JSON(tr("dbusers.locked")), "kind": "bool"]],
            "key": ["user", "host"],
            "ops": [
                ["id": "create", "label": JSON(tr("dbusers.op.create")), "scope": "list", "fields": [user, host, f("password", tr("dbusers.password"), "password", required: true, secret: true)]],
                ["id": "readonly", "label": JSON(tr("dbusers.op.readonly")), "scope": "list", "help": JSON(tr("dbusers.readonlyNote")),
                 "fields": [user, host, f("password", tr("dbusers.password"), "password", required: true, secret: true), f("database", tr("dbusers.database"))]],
                ["id": "password", "label": JSON(tr("dbusers.op.password")), "scope": "row", "fields": [f("password", tr("dbusers.newPassword"), "password", required: true, secret: true)]],
                ["id": "grant", "label": JSON(tr("dbusers.op.grant")), "scope": "row",
                 "fields": .array([privs] + target + [f("with_grant", "WITH GRANT OPTION", "bool", help: tr("dbusers.withGrantTip"))])],
                ["id": "revoke", "label": JSON(tr("dbusers.op.revoke")), "scope": "row", "fields": .array([privs] + target)],
                ["id": "lock", "label": JSON(tr("dbusers.op.lock")), "scope": "row", "when": ["locked": false]],
                ["id": "unlock", "label": JSON(tr("dbusers.op.unlock")), "scope": "row", "when": ["locked": true]],
                ["id": "drop", "label": JSON(tr("dbusers.op.drop")), "scope": "row", "danger": true, "help": JSON(tr("dbusers.dropWarn"))],
            ],
        ]
    }
}

final class DbUsersTab: TabController, NSTableViewDataSource, NSTableViewDelegate {
    private var info: JSON = .null
    private var accounts: [JSON] = []
    private var shown: [JSON] = []
    private var selectedKey = ""
    private var legacy = false
    private let search = NSSearchField()
    private let list = NSTableView()
    private let listOps = NSStackView()
    private let count = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let detailBox = NSStackView()
    private var detailSeq = 0

    private var keyCols: [String] { info["key"].stringArray }
    private var canExec: Bool { (conn?.canManage ?? false) && !(conn?.readOnly ?? true) }

    private func keyOf(_ a: JSON) -> String {
        var o = JSONObject()
        for k in keyCols { o[k] = JSON(a[k].str) }
        return JSON.object(o).encoded()
    }
    private func nameOf(_ a: JSON) -> String {
        let n = keyCols.map { a[$0].str }.joined(separator: "@")
        return n.isEmpty || n == "@" ? tr("dbusers.anonymous") : n
    }
    private var selected: JSON? { accounts.first { keyOf($0) == selectedKey } }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        // 左：账号列表
        search.placeholderString = tr("dbusers.search")
        search.controlSize = .small
        search.sendsSearchStringImmediately = true
        search.target = self
        search.action = #selector(filter)
        let col = NSTableColumn(identifier: .init("a"))
        list.addTableColumn(col)
        list.headerView = nil
        list.style = .sourceList
        list.rowSizeStyle = .custom
        list.rowHeight = Theme.s(38)
        list.dataSource = self
        list.delegate = self
        let scroll = NSScrollView()
        scroll.documentView = list
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        listOps.orientation = .horizontal
        listOps.spacing = 6
        let left = vstack([search, count, scroll, listOps], spacing: 8)
        left.edgeInsets = NSEdgeInsets(top: 12, left: 12, bottom: 12, right: 12)
        for x in [search, count, scroll, listOps] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: left.widthAnchor, constant: -24).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        let leftBox = ColorView(color: NSColor.labelColor.withAlphaComponent(0.02))
        leftBox.pin(left)
        leftBox.translatesAutoresizingMaskIntoConstraints = false
        leftBox.widthAnchor.constraint(equalToConstant: 280).isActive = true
        // 右：详情
        detailBox.orientation = .vertical
        detailBox.alignment = .leading
        detailBox.spacing = 10
        detailBox.edgeInsets = NSEdgeInsets(top: 16, left: 20, bottom: 16, right: 20)
        let split = hstack([leftBox, vline(), detailBox], spacing: 0, align: .top)
        for x in [leftBox, detailBox] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.heightAnchor.constraint(equalTo: split.heightAnchor).isActive = true }
        root.pin(split)
        view = root
        Task { await load() }
    }

    // MARK: 取数

    private func load() async {
        guard let c = await ensureConn() else { return }
        guard c.canManage else { showMessage(tr("dbusers.needManage")); return }
        do {
            if c.driver == "mysql" {
                legacy = true
                info = DbUsers.mysqlInfo()
                accounts = try await API.get(tab.server, "/connections/\(c.id)/users")["users"].arrayValue
            } else {
                let r = try await API.get(tab.server, "/connections/\(c.id)/accounts")
                info = r["info"]
                accounts = r["accounts"].arrayValue
            }
        } catch {
            showMessage(errorText(error))
            return
        }
        if selectedKey.isEmpty, let s = tab.params["selected"].string { selectedKey = s }
        renderListOps()
        filter()
        if selected == nil { selectedKey = "" }
        renderDetail()
    }

    @objc private func filter() {
        let q = search.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        shown = q.isEmpty ? accounts : accounts.filter { $0.encoded().lowercased().contains(q) }
        count.stringValue = tr("dbusers.count", ["n": String(accounts.count)])
        list.reloadData()
        if let i = shown.firstIndex(where: { keyOf($0) == selectedKey }) { list.selectRowIndexes([i], byExtendingSelection: false) }
    }

    private func renderListOps() {
        listOps.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for op in info["ops"].arrayValue where op["scope"].str == "list" {
            let b = Button(title: Monitor.loc(op)) { [weak self] in self?.openOp(op) }
            b.controlSize = .small
            if op["id"].str == "create" { b.image = Icons.image("plus", size: Theme.s(11)); b.imagePosition = .imageLeading }
            listOps.addArrangedSubview(b)
        }
    }

    private func showMessage(_ s: String) {
        detailBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        detailBox.addArrangedSubview(NSTextField.wrapping(s, font: Theme.font, color: .secondaryLabelColor, width: 520))
    }

    // MARK: 详情

    private func renderDetail() {
        detailBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard let a = selected else {
            detailBox.addArrangedSubview(NSTextField.label(accounts.isEmpty ? tr("dbusers.noUsers") : tr("dbusers.pick"), font: Theme.font, color: .secondaryLabelColor))
            return
        }
        var head: [NSView] = [NSImageView(image: Icons.image("user", size: Theme.s(18), color: Palette.color("accent"))),
                              NSTextField.label(nameOf(a), font: .systemFont(ofSize: Theme.s(16), weight: .semibold))]
        if a["locked"].boolValue { head.append(Badge(tr("dbusers.locked"), color: Palette.color("warning"))) }
        detailBox.addArrangedSubview(hstack(head, spacing: 8))
        // 其他列的属性
        let others = info["columns"].arrayValue.filter { !keyCols.contains($0["key"].str) }
        let rows: [[NSView]] = others.compactMap { c in
            let v = a[c["key"].str]
            if v.isNull { return nil }
            let text: String
            if case .bool(let b) = v { text = tr(b ? "common.yes" : "common.no") } else { text = Monitor.cell(c["kind"].str, v) }
            return [NSTextField.label(Monitor.loc(c) + "：", font: Theme.font, color: .secondaryLabelColor), NSTextField.label(text, font: Theme.font)]
        }
        if !rows.isEmpty {
            let g = NSGridView(views: rows)
            g.rowSpacing = 4
            g.columnSpacing = 8
            detailBox.addArrangedSubview(g)
        }
        // 行操作
        var ops: [NSView] = []
        for op in info["ops"].arrayValue where op["scope"].str == "row" {
            if let w = op["when"].object, !w.pairs.allSatisfy({ a[$0.0].boolValue == $0.1.boolValue }) { continue }
            let b = Button(title: Monitor.loc(op)) { [weak self] in self?.openOp(op) }
            b.controlSize = .small
            if op["danger"].boolValue { b.attributedTitle = NSAttributedString(string: b.title, attributes: [.foregroundColor: Palette.color("danger"), .font: b.font ?? Theme.smallFont]) }
            ops.append(b)
        }
        if !ops.isEmpty { detailBox.addArrangedSubview(hstack(ops, spacing: 6)) }
        detailBox.addArrangedSubview(hline())
        let loading = NSTextField.label(tr("common.loading"), font: Theme.smallFont, color: .tertiaryLabelColor)
        detailBox.addArrangedSubview(loading)
        detailSeq += 1
        let seq = detailSeq
        Task {
            let (lines, language, err) = await fetchDetail(a)
            guard seq == detailSeq else { return }
            loading.removeFromSuperview()
            if let err { detailBox.addArrangedSubview(NSTextField.label(err, font: Theme.font, color: Palette.color("danger"))); return }
            let text = lines.joined(separator: "\n")
            let title = hstack([NSTextField.label(legacy ? tr("dbusers.grants") : tr("dbusers.detail"), font: Theme.font(13, .semibold)), spacer(),
                                IconButton(icon: "copy", tooltip: legacy ? tr("dbusers.copyGrants") : tr("dbusers.copyDetail")) { Clipboard.copy(text) }], spacing: 6)
            detailBox.addArrangedSubview(title)
            title.translatesAutoresizingMaskIntoConstraints = false
            title.widthAnchor.constraint(equalTo: detailBox.widthAnchor, constant: -40).isActive = true
            if lines.isEmpty {
                detailBox.addArrangedSubview(NSTextField.label(legacy ? tr("dbusers.noGrants") : tr("dbusers.noDetail"), font: Theme.font, color: .secondaryLabelColor))
                return
            }
            let ed = CodeEditor(lineNumbers: false, editable: false)
            ed.language = language
            ed.string = text
            ed.translatesAutoresizingMaskIntoConstraints = false
            detailBox.addArrangedSubview(ed)
            ed.widthAnchor.constraint(equalTo: detailBox.widthAnchor, constant: -40).isActive = true
            ed.heightAnchor.constraint(equalToConstant: min(420, CGFloat(lines.count) * 18 + 24)).isActive = true
        }
    }

    private func fetchDetail(_ a: JSON) async -> ([String], String, String?) {
        guard let c = conn else { return ([], "", nil) }
        do {
            if legacy {
                let r = try await API.get(tab.server, "/connections/\(c.id)/users", ["user": a["user"].str, "host": a["host"].str])
                return (r["grants"].stringArray.map { $0.hasSuffix(";") ? $0 : $0 + ";" }, "sql:mysql", nil)
            }
            let r = try await API.get(tab.server, "/connections/\(c.id)/accounts/detail", ["key": keyOf(a)])
            return (r["lines"].stringArray, r["language"].string ?? language, nil)
        } catch { return ([], "", errorText(error)) }
    }

    // MARK: 操作

    private func openOp(_ op: JSON) {
        guard let w = view.window, let c = conn else { return }
        var keyParams = JSONObject()
        if op["scope"].str == "row", let a = selected { for k in keyCols { keyParams[k] = a[k] } }
        AccountOpSheet(server: tab.server, conn: c, op: op, keyParams: .object(keyParams), legacy: legacy, canExec: canExec) { [weak self] result in
            guard let self else { return }
            Task { await self.load() }
            if let r = result, r.isObject, !(r.object?.pairs.isEmpty ?? true) {
                let a = NSAlert()
                a.messageText = tr("dbusers.resultTitle")
                a.informativeText = tr("dbusers.resultHint") + "\n\n" + (r.object?.pairs.map { "\($0.0): \($0.1.str)" }.joined(separator: "\n") ?? "")
                a.addButton(withTitle: tr("common.copy"))
                a.addButton(withTitle: tr("common.close"))
                a.beginSheetModal(for: w) { resp in if resp == .alertFirstButtonReturn { MainActor.assumeIsolated { Clipboard.copy(r.encoded()) } } }
            }
        }.present(on: w, size: NSSize(width: 600, height: 520))
    }

    // MARK: 列表

    func numberOfRows(in tableView: NSTableView) -> Int { shown.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let a = shown[row]
        let others = info["columns"].arrayValue.filter { !keyCols.contains($0["key"].str) }
        let sub = others.compactMap { c -> String? in
            let v = a[c["key"].str]
            if case .bool(let b) = v { return b ? Monitor.loc(c) : nil }
            return v.isNull || v.str.isEmpty ? nil : Monitor.cell(c["kind"].str, v)
        }.joined(separator: " · ")
        let t = NSTextField.label(nameOf(a), font: Theme.font)
        t.lineBreakMode = .byTruncatingTail
        let s = NSTextField.label(sub, font: Theme.smallFont, color: .secondaryLabelColor)
        s.lineBreakMode = .byTruncatingTail
        let cell = NSTableCellView()
        cell.textField = t
        let v = vstack(sub.isEmpty ? [t] : [t, s], spacing: 1)
        cell.addSubview(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([v.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 4), v.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -4),
                                     v.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        guard list.selectedRow >= 0, list.selectedRow < shown.count else { return }
        let k = keyOf(shown[list.selectedRow])
        guard k != selectedKey else { return }
        selectedKey = k
        tab.params["selected"] = JSON(k)
        renderDetail()
    }
}

/// 一个账号操作：表单（按 fields）→ 预览语句（口令已打码）→ 执行（生产连接再确认）
final class AccountOpSheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let op: JSON
    private let keyParams: JSON
    private let legacy: Bool
    private let canExec: Bool
    private let onDone: (JSON?) -> Void
    private var formView: FormView?
    private var privs: [String] = []
    private var step = "form"
    private var statements: [String] = []
    private var warnings: [String] = []
    private var atomic = true
    private let buttons = NSStackView()

    init(server: String, conn: Conn, op: JSON, keyParams: JSON, legacy: Bool, canExec: Bool, onDone: @escaping (JSON?) -> Void) {
        self.server = server; self.conn = conn; self.op = op; self.keyParams = keyParams; self.legacy = legacy; self.canExec = canExec; self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var fields: [FormField] { op["fields"].arrayValue.map(FormField.init) }

    override func loadView() {
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        buttons.orientation = .horizontal
        buttons.spacing = 6
        let name = keyParams.object?.pairs.map { $0.1.str }.joined(separator: "@") ?? ""
        build(title: Monitor.loc(op) + (name.isEmpty ? "" : " · " + name), buttons: [cancel, buttons])
        let f = FormView(fields: fields)
        f.labelWidth = 120
        f.customControl = { [weak self] field in
            guard field.type == "privileges" else { return nil }
            return self?.privilegesControl()
        }
        formView = f
        step = fields.isEmpty ? "preview" : "form"
        render()
        if fields.isEmpty { preview() }
    }

    /// MySQL 权限：按分组的勾选框
    private func privilegesControl() -> NSView {
        let v = NSStackView()
        v.orientation = .vertical
        v.alignment = .leading
        v.spacing = 6
        for (g, list) in DbUsers.privGroups {
            let items = CheckList(items: list.map { ($0, $0, "") }, selected: privs, columns: 4)
            items.onChange = { [weak self, weak items] in
                guard let self, let items else { return }
                let others = DbUsers.privGroups.filter { $0.0 != g }.flatMap { $0.1 }
                self.privs = self.privs.filter { others.contains($0) } + items.selected
                self.formView?.setExtra("privileges", JSON(self.privs.map { JSON($0) }))
            }
            v.addArrangedSubview(vstack([NSTextField.label(tr("dbusers.group." + g), font: Theme.smallFont, color: .secondaryLabelColor), items], spacing: 3))
        }
        return v
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if op["danger"].boolValue, !op["help"].str.isEmpty { note(op["help"].str, color: Palette.color("danger")) }
        if !op["danger"].boolValue, !op["help"].str.isEmpty { form.addArrangedSubview(hstack([NSTextField.label(Monitor.loc(op), font: Theme.font(13, .semibold)), InfoButton(op["help"].str)], spacing: 4)) }
        if step == "form", let f = formView {
            form.addArrangedSubview(f)
            buttons.addArrangedSubview(Button(title: tr("dbusers.previewSql"), primary: true) { [weak self] in self?.preview() })
            return
        }
        // 预览
        if !fields.isEmpty { buttons.addArrangedSubview(Button(title: tr("common.back")) { [weak self] in self?.step = "form"; self?.render() }) }
        let code = NSTextField.label(statements.joined(separator: "\n"), font: Theme.mono(12))
        code.isSelectable = true
        code.maximumNumberOfLines = 0
        code.lineBreakMode = .byCharWrapping
        code.preferredMaxLayoutWidth = 520
        let box = ColorView(color: NSColor.labelColor.withAlphaComponent(0.04))
        box.cornerRadius = 6
        box.pin(code, insets: NSEdgeInsets(top: 8, left: 10, bottom: 8, right: 10))
        form.addArrangedSubview(box)
        for w in warnings { note(w, color: Palette.color("warning")) }
        if !canExec { note(conn.readOnly ? tr("dbusers.readOnlyConn") : tr("dbusers.needManage"), color: Palette.color("warning")) }
        let exec = Button(title: tr("dbusers.execute"), primary: true) { [weak self] in self?.execute() }
        exec.isEnabled = canExec && !statements.isEmpty
        buttons.addArrangedSubview(exec)
    }

    private func params() -> JSON {
        var p = keyParams
        for (k, v) in formView?.payload().object?.pairs ?? [] { p[k] = v }
        if legacy, op["fields"].arrayValue.contains(where: { $0["key"].str == "privileges" }) { p["privileges"] = JSON(privs.map { JSON($0) }) }
        return p
    }

    private func check() -> String? {
        for f in fields where f.required {
            if f.type == "privileges" { if privs.isEmpty { return tr("dbusers.err.privs") }; continue }
            if (formView?.value(f.key).str ?? "").trimmingCharacters(in: .whitespaces).isEmpty { return tr("dbusers.err.field", ["field": f.label]) }
        }
        return nil
    }

    private var path: String { legacy ? "/connections/\(conn.id)/users/sql" : "/connections/\(conn.id)/accounts/plan" }

    private func preview() {
        if let e = check() { msg.show(e); return }
        msg.clear()
        Task {
            do {
                let r = try await API.post(server, path, ["op": op["id"], "params": params(), "execute": false])
                statements = r["statements"].stringArray
                warnings = r["warnings"].stringArray
                atomic = r["atomic"].bool ?? true
                step = "preview"
                render()
            } catch {
                msg.show(errorText(error))
                if fields.isEmpty { step = "preview"; render() }
            }
        }
    }

    private func execute() {
        Task {
            if conn.isProd {
                guard await Dialogs.confirm(tr("dbusers.prodTitle"), message: tr("dbusers.prodHint", ["name": conn.name]), ok: tr("dbusers.execute"), danger: true, in: view.window) else { return }
            }
            do {
                let r = try await API.post(server, path, ["op": op["id"], "params": params(), "execute": true])
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("dbusers.stepFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                Toast.success(L10n.has("dbusers.done." + op["id"].str) ? tr("dbusers.done." + op["id"].str) : tr("dbusers.opDone", ["op": Monitor.loc(op)]), in: parentWindow)
                dismiss()
                onDone(r["result"])
            } catch { msg.show(errorText(error)) }
        }
    }
}
