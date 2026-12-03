import AppKit

/// 表单 sheet 的公共排法：可滚动的内容区 + 底部按钮行；表单行左列标签右对齐、右列控件（Mac 偏好设置的排法）。
class ScrollSheet: SheetController {
    let form = NSStackView()
    let msg = MessageBar()
    var labelWidth: CGFloat = 140

    func build(title: String, buttons: [NSView]) {
        form.orientation = .vertical
        form.alignment = .leading
        form.spacing = 12
        form.edgeInsets = NSEdgeInsets(top: 4, left: 2, bottom: 8, right: 2)
        let doc = FlippedView()
        doc.addSubview(form)
        form.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([form.topAnchor.constraint(equalTo: doc.topAnchor), form.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     form.trailingAnchor.constraint(equalTo: doc.trailingAnchor), form.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        let scroll = NSScrollView()
        scroll.documentView = doc
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        doc.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: scroll.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: scroll.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: scroll.contentView.topAnchor)])
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        scroll.heightAnchor.constraint(greaterThanOrEqualToConstant: 200).isActive = true
        view = layout(title: title, content: scroll, buttons: buttons, message: msg)
    }

    func section(_ title: String, help: String? = nil) {
        var v: [NSView] = [NSTextField.label(title, font: .systemFont(ofSize: Theme.s(13), weight: .semibold))]
        if let help { v.append(InfoButton(help)) }
        form.addArrangedSubview(hstack(v, spacing: 4))
    }

    /// 一行表单。控件有多行时传 top：整行顶端对齐，标签下移 top 与控件第一行对齐。返回整行（可隐藏）。
    @discardableResult
    func row(_ label: String, _ control: NSView, help: String? = nil, top: CGFloat? = nil) -> NSView {
        var l: [NSView] = [spacer()]
        if !label.isEmpty {
            let t = NSTextField.label(label + "：", font: Theme.font)
            t.lineBreakMode = .byTruncatingHead
            t.toolTip = label
            l.append(t)
        }
        if let help { l.append(InfoButton(help)) }
        let lv = hstack(l, spacing: 2, align: top == nil ? .centerY : .top)
        lv.translatesAutoresizingMaskIntoConstraints = false
        lv.widthAnchor.constraint(equalToConstant: labelWidth).isActive = true
        if let top {
            // 标签列只占自己的高度（不被控件撑高后居中），顶上留 top 与控件第一行对齐
            lv.edgeInsets = NSEdgeInsets(top: top, left: 0, bottom: 0, right: 0)
            lv.setHuggingPriority(.required, for: .vertical)
        }
        let r = hstack([lv, control], spacing: 8, align: top == nil ? .centerY : .top)
        form.addArrangedSubview(r)
        return r
    }

    /// 分组之间的细线
    func separator() {
        let l = hline()
        form.addArrangedSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        l.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
    }

    func note(_ s: String, color: NSColor = .secondaryLabelColor) {
        form.addArrangedSubview(NSTextField.wrapping(s, font: Theme.smallFont, color: color, width: 640))
    }

    /// 输入框内容变化时回调
    func watch(_ f: NSTextField, _ fn: @escaping (String) -> Void) {
        let w = FieldWatcher(field: f, fn: fn)
        objc_setAssociatedObject(f, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
    }
}

/// 多选清单（目标、库）：一列勾选框，项多时按 columns 排成几列。
final class CheckList: NSStackView {
    private(set) var selected: [String]
    var onChange: (() -> Void)?

    init(items: [(id: String, title: String, detail: String)], selected: [String], columns: Int = 1) {
        self.selected = selected
        super.init(frame: .zero)
        orientation = .vertical
        alignment = .leading
        spacing = 5
        var views: [NSView] = []
        for it in items {
            let b = NSButton(checkboxWithTitle: it.title, target: self, action: #selector(toggle(_:)))
            b.identifier = .init(it.id)
            b.state = selected.contains(it.id) ? .on : .off
            views.append(it.detail.isEmpty ? b : hstack([b, NSTextField.label(it.detail, font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 6))
        }
        if columns <= 1 {
            views.forEach(addArrangedSubview)
        } else {
            var rows: [[NSView]] = []
            for i in stride(from: 0, to: views.count, by: columns) {
                var r = Array(views[i..<min(i + columns, views.count)])
                while r.count < columns { r.append(NSGridCell.emptyContentView) }
                rows.append(r)
            }
            let g = NSGridView(views: rows)
            g.rowSpacing = 5
            g.columnSpacing = 18
            addArrangedSubview(g)
        }
    }
    required init?(coder: NSCoder) { fatalError() }

    @objc private func toggle(_ b: NSButton) {
        let id = b.identifier?.rawValue ?? ""
        if b.state == .on { if !selected.contains(id) { selected.append(id) } } else { selected.removeAll { $0 == id } }
        onChange?()
    }
}

// MARK: - 备份计划

/// 新建 / 编辑备份计划：连接、方式（显示不可用原因与提醒）、范围、压缩、加密（备份密码只写不读）、存储目标（管理员可就地新建）、
/// 执行时间、保留、还原校验（空间的校验连接）、成功 / 失败通知（同网页版 PlanEditor）。
final class PlanEditorSheet: ScrollSheet {
    private let server: String, ws: String
    private let plan: JSON?
    private var connID: String
    private var targets: [JSON]
    private let onSaved: () -> Void
    private let name = NSTextField.input("", placeholder: tr("backup.form.namePh"))
    private let enabled = NSButton(checkboxWithTitle: tr("backup.form.enabled"), target: nil, action: nil)
    private let connPopup = NSPopUpButton()
    private let methodPopup = NSPopUpButton()
    private let methodNote = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    /// 方式说明的 i 气泡（换方式时换掉）
    private let methodHelpBox = NSStackView()
    private let scopeBox = NSStackView()
    private let compression = NSPopUpButton()
    private let level = NSSlider()
    private let levelValue = NSTextField.label("", font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .secondaryLabelColor)
    private var levelBox = NSStackView()
    private let encrypt = NSButton(checkboxWithTitle: tr("backup.form.encrypt"), target: nil, action: nil)
    private let pass1 = NSTextField.input("", secure: true)
    private let pass2 = NSTextField.input("", secure: true)
    private let passErr = NSTextField.label("", font: Theme.smallFont, color: Palette.color("danger"))
    private var passRows: [NSView] = []
    private var passErrRow: NSView?
    private let targetBox = NSStackView()
    private var targetSel: [String]
    private var schedule: ScheduleEditor!
    private let retMode = NSPopUpButton()
    private let retFields = NSStackView()
    private var retention: JSON
    private let afterBackup = NSButton(checkboxWithTitle: tr("backup.form.afterBackup"), target: nil, action: nil)
    private var verifySchedule: ScheduleEditor!
    private let verifyConn = NSPopUpButton()
    private let verifyConnBox = NSStackView()
    private var notifyOK: ChannelPickerButton!
    private var notifyFail: ChannelPickerButton!
    private var methods: [JSON] = []
    private var selectDbs = false
    private var needVerifyConn = false
    private var allDbs = true
    private var dbs: [String]
    private var dbChoices: [String] = []
    private var dbsLoading = false
    private var verifyConns = JSONObject()
    private var verifyConnMySQL = ""
    private var verifyConnOrig = ""

    init(server: String, workspace: String, plan: JSON?, connection: String, targets: [JSON], onSaved: @escaping () -> Void) {
        self.server = server; self.ws = workspace; self.plan = plan; self.targets = targets; self.onSaved = onSaved
        connID = plan?["connection_id"].str ?? connection
        dbs = plan?["databases"].stringArray ?? []
        allDbs = dbs.isEmpty
        targetSel = plan?["targets"].stringArray ?? (targets.count == 1 ? [targets[0]["id"].str] : [])
        retention = ["mode": "count", "count": 7, "days": 30, "hourly": 0, "daily": 7, "weekly": 4, "monthly": 6, "yearly": 1]
        for (k, v) in plan?["retention"].object?.pairs ?? [] { retention[k] = v }
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 驱动带备份方式的连接才能建计划
    private var conns: [Conn] {
        guard let s = Store.shared.server(server) else { return [] }
        return (s.conns[ws] ?? []).filter { !(s.driver($0.driver)?.raw["methods"].arrayValue.isEmpty ?? true) }
    }
    private var conn: Conn? { Store.shared.server(server)?.conn(connID) }
    private var isAdmin: Bool { Health.role(server, ws, "admin") }
    /// 「库」在这个驱动里的叫法（PostgreSQL 为模式）
    private var dbWord: String {
        guard let c = conn, let d = Store.shared.server(server)?.driver(c.driver) else { return "" }
        return L10n.lang == "en" ? d.raw["levels_en"]["db"].str : d.raw["levels"]["db"].str
    }

    override func loadView() {
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        build(title: plan == nil ? tr("backup.newPlan") : tr("backup.editPlan"), buttons: [cancel, save])
        let p = plan ?? .null
        // 名称、连接
        name.stringValue = p["name"].str
        name.widthAnchor.constraint(equalToConstant: 360).isActive = true
        row(tr("backup.form.name"), name)
        enabled.state = plan == nil || p["enabled"].boolValue ? .on : .off
        row("", enabled)
        connPopup.addItem(withTitle: tr("backup.form.pickConn")); connPopup.lastItem?.representedObject = ""
        for c in conns { connPopup.addItem(withTitle: c.name); connPopup.lastItem?.representedObject = c.id }
        if connID.isEmpty, conns.count == 1 { connID = conns[0].id }
        if let i = connPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == connID }) { connPopup.selectItem(at: i) }
        connPopup.isEnabled = plan == nil
        connPopup.target = self
        connPopup.action = #selector(connChanged)
        row(tr("backup.form.connection"), connPopup)
        separator()
        // 方式与范围
        methodPopup.target = self
        methodPopup.action = #selector(methodChanged)
        methodNote.maximumNumberOfLines = 0
        methodNote.preferredMaxLayoutWidth = 500
        row(tr("backup.form.method"), vstack([hstack([methodPopup, methodHelpBox], spacing: 4), methodNote], spacing: 5), top: 3)
        scopeBox.orientation = .vertical
        scopeBox.alignment = .leading
        scopeBox.spacing = 8
        row(tr("backup.form.scope"), scopeBox, top: 1)
        // 压缩与加密
        for (id, title) in [("zstd", tr("backup.form.zstd")), ("gzip", tr("backup.form.gzip")), ("none", tr("backup.form.none"))] {
            compression.addItem(withTitle: title); compression.lastItem?.representedObject = id
        }
        let comp = p["compression"].string ?? "zstd"
        if let i = compression.itemArray.firstIndex(where: { ($0.representedObject as? String) == comp }) { compression.selectItem(at: i) }
        compression.target = self
        compression.action = #selector(compressionChanged)
        level.minValue = 1
        level.isContinuous = true
        level.controlSize = .small
        level.target = self
        level.action = #selector(levelChanged)
        level.widthAnchor.constraint(equalToConstant: 150).isActive = true
        levelBox = hstack([NSTextField.label(tr("backup.form.level"), font: Theme.font, color: .secondaryLabelColor), level, levelValue], spacing: 6)
        row(tr("backup.form.compression"), hstack([compression, levelBox], spacing: 16))
        applyCompression(level: p["compression_level"].int.flatMap { $0 > 0 ? $0 : nil })
        encrypt.state = p["encrypt"].boolValue ? .on : .off
        encrypt.target = self
        encrypt.action = #selector(encryptChanged)
        row("", hstack([encrypt, InfoButton(tr("backup.form.passphraseHelp"))], spacing: 4))
        pass1.placeholderString = p["passphrase_set"].boolValue && p["encrypt"].boolValue ? tr("backup.form.passphraseKept") : ""
        for f in [pass1, pass2] {
            f.widthAnchor.constraint(equalToConstant: 260).isActive = true
            watch(f) { [weak self] _ in self?.updatePassError() }
        }
        passRows = [row(tr("backup.form.passphrase"), pass1), row(tr("backup.form.passphraseRepeat"), pass2)]
        passErrRow = row("", passErr)
        separator()
        // 存储目标、执行时间、保留
        targetBox.orientation = .vertical
        targetBox.alignment = .leading
        targetBox.spacing = 8
        row(tr("backup.form.targets"), targetBox, top: 1)
        renderTargets()
        schedule = ScheduleEditor(spec: p["schedule"].isObject ? p["schedule"] : Schedule.defaultSpec(time: "03:00"))
        row(tr("backup.form.schedule"), schedule, top: 3)
        for m in ["", "count", "days", "gfs"] { retMode.addItem(withTitle: tr("backup.form.retMode." + m)); retMode.lastItem?.representedObject = m }
        if let i = retMode.itemArray.firstIndex(where: { ($0.representedObject as? String) == retention["mode"].str }) { retMode.selectItem(at: i) }
        retMode.target = self
        retMode.action = #selector(retChanged)
        retFields.orientation = .horizontal
        retFields.spacing = 14
        row(tr("backup.form.retention"), vstack([retMode, retFields], spacing: 8), help: tr("backup.form.retHelp"), top: 3)
        separator()
        // 还原校验
        afterBackup.state = p["verify"]["after_backup"].boolValue ? .on : .off
        var vs = Schedule.defaultSpec(time: "04:00")
        vs["kind"] = "manual"
        vs["weekdays"] = [0]
        for (k, v) in p["verify"]["schedule"].object?.pairs ?? [] { vs[k] = v }
        verifySchedule = ScheduleEditor(spec: vs, kinds: ["manual", "daily", "weekly", "monthly"], manualLabel: tr("backup.verifySched.none"))
        verifyConnBox.orientation = .vertical
        verifyConnBox.alignment = .leading
        row(tr("backup.form.verify"), vstack([afterBackup, NSTextField.label(tr("backup.form.verifySchedule"), font: Theme.smallFont, color: .secondaryLabelColor),
                                              verifySchedule, verifyConnBox], spacing: 8), top: 0)
        separator()
        // 通知
        notifyOK = ChannelPickerButton(server: server, workspace: ws, selected: p["notify_success"].stringArray)
        notifyFail = ChannelPickerButton(server: server, workspace: ws, selected: p["notify_failure"].stringArray)
        row(tr("backup.form.notifySuccess"), notifyOK)
        row(tr("backup.form.notifyFailure"), notifyFail)
        renderRetention()
        encryptChanged()
        Task { await loadSettings(); await loadConnInfo(changed: false) }
    }

    private func loadSettings() async {
        if let s = try? await API.get(server, "/workspaces/\(ws)/backups/settings") {
            verifyConns = s["verify_connections"].object ?? JSONObject()
            verifyConnMySQL = s["verify_connection_id"].str
        }
    }

    private func loadConnInfo(changed: Bool) async {
        methods = []
        methodPopup.removeAllItems()
        selectDbs = false
        needVerifyConn = false
        guard !connID.isEmpty else { methodChanged(); renderScope(); renderVerifyConn(); return }
        if changed { dbs = []; allDbs = true }
        do {
            let r = try await API.get(server, "/workspaces/\(ws)/backups/methods", ["connection": connID])
            methods = r["methods"].arrayValue
            selectDbs = r["select_databases"].boolValue
            needVerifyConn = r["verify_connection"].boolValue
        } catch { msg.show(errorText(error)) }
        let current = changed ? "" : (plan?["method"].str ?? "")
        for m in methods {
            let id = m["id"].str
            methodPopup.addItem(withTitle: Backup.methodName(id) + (m["available"].boolValue ? "" : "（" + tr("backup.unavailable") + "）"))
            methodPopup.lastItem?.representedObject = id
        }
        let pick = current.isEmpty ? (methods.first { $0["default"].boolValue && $0["available"].boolValue } ?? methods.first { $0["available"].boolValue })?["id"].str ?? "" : current
        if let i = methodPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == pick }) { methodPopup.selectItem(at: i) }
        methodChanged()
        renderVerifyConn()
        if selectDbs {
            dbsLoading = true
            renderScope()
            let relational = (Store.shared.server(server)?.driver(conn?.driver ?? "")?.model ?? "relational") == "relational"
            if relational {
                if let r = try? await API.get(server, "/connections/\(connID)/databases") {
                    dbChoices = r["databases"].arrayValue.filter { !$0["system"].boolValue }.map { $0["name"].str }
                }
            } else if let r = try? await API.get(server, "/connections/\(connID)/nav", ["path": "[]"]) {
                // 非关系库没有 /databases：按对象树根层的库
                dbChoices = r["nodes"].arrayValue.filter { $0["kind"].str == "database" && !$0["system"].boolValue }.map { $0["ref"]["db"].string ?? $0["name"].str }
            }
            dbsLoading = false
        }
        renderScope()
    }

    private func renderScope() {
        scopeBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard let c = conn else { return }
        guard selectDbs else {
            scopeBox.addArrangedSubview(NSTextField.label(c.driver == "sqlite" ? tr("backup.form.sqliteScope") : tr("backup.form.allDbs"), font: Theme.font, color: .secondaryLabelColor))
            return
        }
        let word = c.driver == "mysql" ? "" : dbWord
        let all = NSButton(radioButtonWithTitle: word.isEmpty ? tr("backup.form.allDbs") : tr("backup.form.allOf", ["what": word]), target: self, action: #selector(scopeAll))
        let some = NSButton(radioButtonWithTitle: word.isEmpty ? tr("backup.form.someDbs") : tr("backup.form.someOf", ["what": word]), target: self, action: #selector(scopeSome))
        all.state = allDbs ? .on : .off
        some.state = allDbs ? .off : .on
        scopeBox.addArrangedSubview(hstack([all, some], spacing: 16))
        guard !allDbs else { return }
        if dbsLoading {
            scopeBox.addArrangedSubview(NSTextField.secondary(tr("backup.form.loadingDbs")))
        } else if dbChoices.isEmpty {
            scopeBox.addArrangedSubview(NSTextField.secondary(tr("backup.form.noDbs")))
        } else {
            let list = CheckList(items: dbChoices.map { ($0, Backup.dbLabel(c.driver, $0), "") }, selected: dbs, columns: dbChoices.count > 6 ? 3 : 1)
            list.onChange = { [weak self, weak list] in self?.dbs = list?.selected ?? [] }
            scopeBox.addArrangedSubview(list)
        }
    }

    private func renderTargets() {
        targetBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if targets.isEmpty {
            targetBox.addArrangedSubview(NSTextField.label(tr("backup.form.noTargets"), font: Theme.font, color: .secondaryLabelColor))
        } else {
            let list = CheckList(items: targets.map { ($0["id"].str, $0["name"].str, "") }, selected: targetSel, columns: targets.count > 6 ? 2 : 1)
            list.onChange = { [weak self, weak list] in self?.targetSel = list?.selected ?? [] }
            targetBox.addArrangedSubview(list)
        }
        if isAdmin {
            let add = Button(title: tr("backup.form.addTarget")) { [weak self] in self?.addTarget() }
            add.image = Icons.image("plus", size: Theme.s(11))
            add.imagePosition = .imageLeading
            add.controlSize = .small
            targetBox.addArrangedSubview(add)
        }
    }

    /// 就地新建存储目标（叠在本对话框上），保存后刷新清单并勾上新目标
    private func addTarget() {
        guard let w = view.window else { return }
        Task { [weak self] in
            guard let self else { return }
            let kinds = (try? await API.get(self.server, "/workspaces/\(self.ws)/backups/kinds"))?["kinds"].arrayValue ?? []
            let before = Set(self.targets.map { $0["id"].str })
            TargetEditorSheet(server: self.server, workspace: self.ws, target: nil, kinds: kinds) { [weak self] in
                guard let self else { return }
                Task {
                    guard let r = try? await API.get(self.server, "/workspaces/\(self.ws)/backups/targets") else { return }
                    self.targets = r["targets"].arrayValue
                    for t in self.targets where !before.contains(t["id"].str) && !self.targetSel.contains(t["id"].str) { self.targetSel.append(t["id"].str) }
                    self.renderTargets()
                }
            }.present(on: w, size: NSSize(width: 640, height: 560))
        }
    }

    /// 校验连接（空间共用；MySQL 一个，其他驱动按驱动各一个），SQLite 等不需要校验连接的给说明
    private func renderVerifyConn() {
        verifyConnBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard let c = conn else { return }
        guard needVerifyConn else {
            verifyConnBox.addArrangedSubview(hstack([NSTextField.label(tr("backup.form.verifyConn") + "：" + tr("common.none"), font: Theme.smallFont, color: .secondaryLabelColor),
                                                     InfoButton(tr("backup.form.sqliteVerify"))], spacing: 4))
            return
        }
        let isMySQL = c.driver == "mysql"
        verifyConnOrig = isMySQL ? verifyConnMySQL : (verifyConns[c.driver]?.str ?? "")
        verifyConn.removeAllItems()
        verifyConn.addItem(withTitle: tr("backup.form.verifyConnNone")); verifyConn.lastItem?.representedObject = ""
        for x in (Store.shared.server(server)?.conns[ws] ?? []) where x.driver == c.driver && !x.readOnly {
            verifyConn.addItem(withTitle: x.name); verifyConn.lastItem?.representedObject = x.id
        }
        if let i = verifyConn.itemArray.firstIndex(where: { ($0.representedObject as? String) == verifyConnOrig }) { verifyConn.selectItem(at: i) }
        verifyConn.isEnabled = isAdmin
        verifyConn.toolTip = isAdmin ? nil : tr("backup.form.verifyConnAdminOnly")
        let help: String
        switch c.driver {
        case "mysql": help = "backup.form.verifyConnHelp"
        case "mongodb": help = "backup.form.verifyConnHelpMongo"
        case "redis": help = "backup.form.verifyConnHelpRedis"
        default: help = "backup.form.verifyConnHelpPg"
        }
        verifyConnBox.addArrangedSubview(hstack([NSTextField.label(tr("backup.form.verifyConn") + "：", font: Theme.font), verifyConn,
                                                 InfoButton(L10n.has(help) ? tr(help) : tr("backup.form.verifyConnHelpPg"))], spacing: 6))
    }

    private func renderRetention() {
        retFields.arrangedSubviews.forEach { $0.removeFromSuperview() }
        func num(_ k: String, _ label: String) {
            let f = NSTextField.input(retention[k].str)
            f.alignment = .right
            f.widthAnchor.constraint(equalToConstant: 52).isActive = true
            watch(f) { [weak self] v in self?.retention[k] = JSON(max(0, Int(v) ?? 0)) }
            retFields.addArrangedSubview(hstack([NSTextField.label(label, font: Theme.font, color: .secondaryLabelColor), f], spacing: 5))
        }
        switch retention["mode"].str {
        case "count": num("count", tr("backup.form.retCount"))
        case "days": num("days", tr("backup.form.retDays"))
        case "gfs": for k in ["hourly", "daily", "weekly", "monthly", "yearly"] { num(k, tr("backup.form.gfs." + k)) }
        default: break
        }
        retFields.isHidden = retFields.arrangedSubviews.isEmpty
    }

    @objc private func connChanged() {
        connID = (connPopup.selectedItem?.representedObject as? String) ?? ""
        Task { await loadConnInfo(changed: true) }
    }
    @objc private func methodChanged() {
        let id = (methodPopup.selectedItem?.representedObject as? String) ?? ""
        let m = methods.first { $0["id"].str == id } ?? .null
        var parts: [String] = []
        if !m.isNull && !m["available"].boolValue && !m["reason"].str.isEmpty { parts.append(m["reason"].str) }
        parts += m["warnings"].stringArray
        methodHelpBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if let h = Backup.methodHelp(id, driver: conn?.driver ?? "") { methodHelpBox.addArrangedSubview(InfoButton(h)) }
        methodNote.stringValue = parts.joined(separator: "\n")
        if !m.isNull && !m["available"].boolValue {
            methodNote.textColor = Palette.color("danger")
        } else {
            methodNote.textColor = m["warnings"].arrayValue.isEmpty ? .secondaryLabelColor : Palette.color("warning")
        }
        methodNote.isHidden = parts.isEmpty
    }
    @objc private func scopeAll() { allDbs = true; renderScope() }
    @objc private func scopeSome() { allDbs = false; renderScope() }
    @objc private func compressionChanged() { applyCompression(level: nil) }
    /// 压缩级别：zstd 1–19（默认 5）、gzip 1–9（默认 6），不压缩时隐藏
    private func applyCompression(level lv: Int?) {
        let v = (compression.selectedItem?.representedObject as? String) ?? "zstd"
        level.maxValue = v == "gzip" ? 9 : 19
        level.integerValue = min(Int(level.maxValue), lv ?? (v == "gzip" ? 6 : 5))
        levelBox.isHidden = v == "none"
        levelChanged()
    }
    @objc private func levelChanged() { levelValue.stringValue = String(level.integerValue) }
    @objc private func encryptChanged() {
        passRows.forEach { $0.isHidden = encrypt.state != .on }
        updatePassError()
    }
    @objc private func retChanged() { retention["mode"] = JSON((retMode.selectedItem?.representedObject as? String) ?? ""); renderRetention() }

    private var passError: String? {
        guard encrypt.state == .on else { return nil }
        let need = !(plan?["passphrase_set"].boolValue ?? false) || plan?["encrypt"].bool == false
        if pass1.stringValue.isEmpty && !need { return nil }
        if pass1.stringValue.count < 12 { return tr("backup.form.passphraseShort") }
        if pass1.stringValue != pass2.stringValue { return tr("backup.form.passphraseMismatch") }
        return nil
    }

    /// 输入过密码才提示错误（刚勾上加密时不先报一行红字）
    private func updatePassError() {
        let e = pass1.stringValue.isEmpty && pass2.stringValue.isEmpty ? nil : passError
        passErr.stringValue = e ?? ""
        passErrRow?.isHidden = e == nil
    }

    private func cleanRetention() -> JSON {
        let n = { (k: String) in JSON(max(0, self.retention[k].intValue)) }
        switch retention["mode"].str {
        case "count": return ["mode": "count", "count": n("count")]
        case "days": return ["mode": "days", "days": n("days")]
        case "gfs": return ["mode": "gfs", "hourly": n("hourly"), "daily": n("daily"), "weekly": n("weekly"), "monthly": n("monthly"), "yearly": n("yearly")]
        default: return ["mode": ""]
        }
    }

    private func save() {
        let method = (methodPopup.selectedItem?.representedObject as? String) ?? ""
        let m = methods.first { $0["id"].str == method }
        if name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty || connID.isEmpty || method.isEmpty || m?["available"].bool == false || targetSel.isEmpty
            || (!allDbs && selectDbs && dbs.isEmpty) {
            msg.show(tr("common.required"))
            return
        }
        if let e = passError { msg.show(e); return }
        Task {
            do {
                if needVerifyConn, isAdmin, let c = conn {
                    let v = (verifyConn.selectedItem?.representedObject as? String) ?? ""
                    if v != verifyConnOrig {
                        // PUT 是部分更新（spec §23.1）：只发这个驱动的校验连接，空串表示清除；其他驱动与 MySQL 保持原值
                        var one = JSONObject()
                        one[c.driver] = JSON(v)
                        let body: JSON = c.driver == "mysql" ? ["verify_connection_id": JSON(v)] : ["verify_connections": .object(one)]
                        let saved = try await API.put(server, "/workspaces/\(ws)/backups/settings", body)
                        verifyConns = saved["verify_connections"].object ?? verifyConns
                        verifyConnMySQL = saved["verify_connection_id"].string ?? (c.driver == "mysql" ? v : verifyConnMySQL)
                        verifyConnOrig = v
                    }
                }
                let comp = (compression.selectedItem?.representedObject as? String) ?? "zstd"
                let vs = Schedule.clean(verifySchedule.spec)
                var body: JSON = [
                    "connection_id": JSON(connID), "name": JSON(name.stringValue.trimmingCharacters(in: .whitespaces)), "enabled": JSON(enabled.state == .on),
                    "method": JSON(method), "databases": JSON(selectDbs && !allDbs ? dbs : []), "compression": JSON(comp),
                    "compression_level": JSON(comp == "none" ? 0 : level.integerValue), "encrypt": JSON(encrypt.state == .on),
                    "targets": JSON(targetSel), "schedule": Schedule.clean(schedule.spec), "retention": cleanRetention(),
                    "verify": ["after_backup": JSON(afterBackup.state == .on), "schedule": vs["kind"].str == "manual" ? .null : vs],
                    "notify_success": JSON(notifyOK.selected), "notify_failure": JSON(notifyFail.selected),
                ]
                if encrypt.state == .on && !pass1.stringValue.isEmpty { body["passphrase"] = JSON(pass1.stringValue) }
                if let p = plan { _ = try await API.put(server, "/workspaces/\(ws)/backups/plans/\(p["id"].str)", body) } else { _ = try await API.post(server, "/workspaces/\(ws)/backups/plans", body) }
                Toast.success(tr("common.saved"), in: parentWindow)
                onSaved()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 一次备份的详情

/// 概况、实时进度（可取消）、各存储目标上的文件、还原校验结果、警告与错误、备份清单；下载原文件 / 下载为 .sql、立即校验、还原、删除。
final class RunDetailSheet: ScrollSheet {
    private let server: String, ws: String, runID: String
    private let targets: [JSON]
    private let onChanged: () -> Void
    private var run: JSON = .null
    private let buttons = NSStackView()
    private let dlTarget = NSPopUpButton()
    private var verifyTask = ""
    /// 这种备份方式产出文件的扩展名（GET /backups/methods 的 ext，例如 .sql、.archive、.lemiredis），取不到时为空
    private var methodExt = ""

    init(server: String, workspace: String, runID: String, targets: [JSON], onChanged: @escaping () -> Void) {
        self.server = server; self.ws = workspace; self.runID = runID; self.targets = targets; self.onChanged = onChanged
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var base: String { "/workspaces/\(ws)/backups/runs/\(runID)" }

    override func loadView() {
        let close = Button(title: tr("common.close")) { [weak self] in self?.dismiss() }
        close.keyEquivalent = "\u{1b}"
        buttons.orientation = .horizontal
        buttons.spacing = 6
        build(title: tr("backup.run.title"), buttons: [buttons, close])
        form.addArrangedSubview(NSTextField.secondary(tr("common.loading")))
        Backup.progress.on(self) { [weak self] p in
            guard let self else { return }
            if p["id"].str == self.runID || p["id"].str == self.verifyTask {
                if p["done"].boolValue { if p["id"].str == self.verifyTask { self.verifyTask = "" }; Task { await self.load() }; self.onChanged() } else { self.render() }
            }
        }
        Task { await load() }
    }

    private func load() async {
        do { run = try await API.get(server, base) } catch { msg.show(errorText(error)) }
        if methodExt.isEmpty, !run["connection_id"].str.isEmpty,
           let r = try? await API.get(server, "/workspaces/\(ws)/backups/methods", ["connection": run["connection_id"].str]) {
            methodExt = r["methods"].arrayValue.first { $0["id"].str == run["method"].str }?["ext"].str ?? ""
        }
        render()
    }

    private func targetName(_ id: String) -> String { targets.first { $0["id"].str == id }?["name"].str ?? id }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard run.isObject else { return }
        let r = run
        var head: [NSView] = [Badge(tr("backup.status." + r["status"].str), color: Backup.statusColor(r["status"].str))]
        if !r["verify_status"].str.isEmpty { head.append(Badge(tr("backup.verify." + r["verify_status"].str), color: Backup.statusColor(r["verify_status"].str))) }
        head.append(NSTextField.label(r["connection_name"].str + (r["plan_name"].str.isEmpty ? "" : " · " + r["plan_name"].str), font: Theme.boldFont))
        form.addArrangedSubview(hstack(head, spacing: 8))
        if let live = Backup.live[runID], !live["done"].boolValue {
            let pv = BackupProgressView()
            pv.set(live)
            pv.widthAnchor.constraint(equalToConstant: 480).isActive = true
            let cancel = Button(title: tr("backup.cancel")) { [weak self] in
                guard let self else { return }
                Task { _ = try? await API.post(self.server, self.base + "/cancel"); Toast.show(tr("backup.canceling"), in: self.view.window) }
            }
            cancel.controlSize = .small
            form.addArrangedSubview(hstack([pv, cancel], spacing: 10))
        }
        var facts: [(String, String)] = [
            (tr("backup.run.started"), Format.time(r["started_at"].double)),
            (tr("backup.run.duration"), r["finished_at"].double.map { Backup.duration($0 - (r["started_at"].double ?? 0)) } ?? "—"),
            (tr("backup.run.method"), Backup.methodName(r["method"].str) + (r["tool"].str.isEmpty ? "" : " · " + r["tool"].str)),
            (tr("backup.run.server"), r["server_version"].str),
            (tr("backup.run.databases"), r["databases"].stringArray.joined(separator: ", ")),
            (tr("backup.run.size"), Backup.bytes(r["size"].double) + (r["raw_size"].double.map { " / " + tr("backup.run.rawSize") + " " + Backup.bytes($0) } ?? "")),
            (tr("backup.run.compression"), r["compression"].str + (r["encrypted"].boolValue ? " · " + tr("backup.run.encrypted") : "")),
            (tr("backup.run.file"), r["file_name"].str),
            (tr("backup.run.trigger"), tr("backup.trigger." + r["trigger"].str) + (r["attempt"].intValue > 0 ? " #\(r["attempt"].intValue)" : "")),
        ]
        if !r["sha256"].str.isEmpty { facts.append(("SHA-256", r["sha256"].str)) }
        let g = NSGridView(views: facts.filter { !$0.1.isEmpty }.map { [NSTextField.label($0.0, font: Theme.smallFont, color: .secondaryLabelColor), selectable($0.1)] })
        g.rowSpacing = 6
        g.columnSpacing = 14
        g.column(at: 0).width = 96
        g.column(at: 1).xPlacement = .leading
        form.addArrangedSubview(g)
        if !r["error"].str.isEmpty { note(r["error"].str, color: Palette.color("danger")) }
        let warnings = r["warnings"].stringArray
        if !warnings.isEmpty { note(warnings.map { "· " + $0 }.joined(separator: "\n"), color: Palette.color("warning")) }
        let files = r["files"].arrayValue
        if !files.isEmpty {
            section(tr("backup.run.files"))
            for f in files {
                var v: [NSView] = [Badge(tr("backup.run.fileStatus." + f["status"].str), color: Backup.statusColor(f["status"].str)),
                                   NSTextField.label(targetName(f["target_id"].str), font: Theme.font), selectable(f["path"].str, mono: true)]
                if !f["error"].str.isEmpty { v.append(NSTextField.label(f["error"].str, font: Theme.smallFont, color: Palette.color("danger"))) }
                form.addArrangedSubview(hstack(v, spacing: 8))
            }
        }
        let v = r["verify"]
        if v.isObject {
            section(tr("backup.run.verifyResult"))
            var lines = [tr("backup.run.tablesChecked", ["n": v["tables_checked"].str.isEmpty ? "0" : v["tables_checked"].str, "r": Format.count(v["rows_checked"].intValue)])
                         + " · " + (v["hash_checked"].boolValue ? tr("backup.run.hashChecked") : tr("backup.run.countOnly"))]
            if !v["integrity"].str.isEmpty { lines.append(tr("backup.run.integrity") + "：" + v["integrity"].str) }
            if !v["temp_databases"].arrayValue.isEmpty {
                lines.append(tr("backup.run.tempDb") + "：" + v["temp_databases"].stringArray.joined(separator: ", ") + " · "
                             + (v["temp_db_dropped"].boolValue ? tr("backup.run.tempDropped") : tr("backup.run.tempLeft", ["e": v["temp_drop_errors"].stringArray.joined(separator: "；")])))
            }
            if !v["error"].str.isEmpty { lines.append(v["error"].str) }
            for m in v["mismatches"].arrayValue {
                lines.append("\(m["database"].str).\(m["table"].str)：\(tr("backup.run.expected")) \(m["expected_rows"].str) / \(tr("backup.run.got")) \(m["got_rows"].str) \(m["error"].str)")
            }
            note(lines.joined(separator: "\n"), color: v["ok"].boolValue ? Palette.color("success") : Palette.color("danger"))
        }
        let tables = r["manifest"]["databases"].arrayValue.flatMap { d in d["Tables"].arrayValue.map { (d["Name"].str, $0) } }
        if !tables.isEmpty {
            section(tr("backup.run.manifest") + " · \(tables.count)")
            let text = tables.prefix(500).map { "\($0.0).\($0.1["Name"].str)  \(Format.count($0.1["Rows"].intValue))  \($0.1["Hash"].str)" }.joined(separator: "\n")
            let tv = NSTextField.label(text, font: Theme.mono(11), color: .secondaryLabelColor)
            tv.isSelectable = true
            tv.maximumNumberOfLines = 0
            form.addArrangedSubview(tv)
        }
        // 底部操作
        let member = Health.role(server, ws, "member"), admin = Health.role(server, ws, "admin")
        if r["status"].str == "success" {
            let ok = files.filter { $0["status"].str == "ok" }
            dlTarget.removeAllItems()
            for f in ok { dlTarget.addItem(withTitle: targetName(f["target_id"].str)); dlTarget.lastItem?.representedObject = f["target_id"].str }
            if ok.count > 1 { buttons.addArrangedSubview(dlTarget) }
            let raw = Button(title: tr("backup.run.downloadRaw")) { [weak self] in self?.download("raw") }
            let sql = Button(title: downloadLabel(r)) { [weak self] in self?.download("sql") }
            buttons.addArrangedSubview(raw)
            buttons.addArrangedSubview(sql)
            if member {
                let verify = Button(title: tr("backup.run.verifyNow")) { [weak self] in self?.verify() }
                verify.isEnabled = r["verify_status"].str != "running"
                let restore = Button(title: tr("backup.run.restore")) { [weak self] in self?.restore() }
                buttons.addArrangedSubview(verify)
                buttons.addArrangedSubview(restore)
            }
        }
        // 删除放最左边、红字，与其余操作隔开
        if admin && r["status"].str != "running" {
            let del = Button(title: tr("common.delete")) { [weak self] in self?.remove() }
            del.attributedTitle = NSAttributedString(string: del.title, attributes: [.foregroundColor: Palette.color("danger"), .font: del.font ?? Theme.font])
            buttons.insertArrangedSubview(del, at: 0)
            if buttons.arrangedSubviews.count > 1 { buttons.setCustomSpacing(18, after: del) }
        }
    }

    private func selectable(_ s: String, mono: Bool = false) -> NSTextField {
        let l = NSTextField.label(s, font: mono ? Theme.mono(11) : Theme.font)
        l.isSelectable = true
        l.lineBreakMode = .byCharWrapping
        l.maximumNumberOfLines = 2
        l.preferredMaxLayoutWidth = 520
        return l
    }

    /// 「下载为原始格式」的按钮文字：SQLite 文件快照为 .db；其他按备份方式的 ext（/backups/methods），
    /// 取不到时按备份文件名去掉加密与压缩后缀的扩展名；.sql 用「下载为 .sql」
    private func downloadLabel(_ r: JSON) -> String {
        if r["method"].str == "sqlite_file" { return tr("backup.run.downloadDb") }
        var ext = methodExt
        if ext.isEmpty {
            var name = r["file_name"].str
            if name.hasSuffix(".lemienc") { name = String(name.dropLast(".lemienc".count)) }
            for suf in [".zst", ".gz"] where name.hasSuffix(suf) { name = String(name.dropLast(suf.count)) }
            if let dot = name.lastIndex(of: "."), name[name.index(after: dot)...].allSatisfy({ $0.isLetter || $0.isNumber }), name.index(after: dot) < name.endIndex {
                ext = String(name[dot...])
            }
        }
        if ext.isEmpty || ext.lowercased() == ".sql" { return tr("backup.run.downloadSql") }
        return tr("backup.run.downloadPlain", ["ext": ext])
    }

    private func download(_ format: String) {
        Task {
            do {
                let r = try await API.post(server, base + "/download", ["format": JSON(format), "target_id": JSON((dlTarget.selectedItem?.representedObject as? String) ?? "")])
                let name = r["filename"].str.isEmpty ? (run["file_name"].str.isEmpty ? "backup" : run["file_name"].str) : r["filename"].str
                FileOps.saveDownload(server: server, url: r["url"].str, filename: name, window: view.window)
            } catch { msg.show(errorText(error)) }
        }
    }

    private func verify() {
        Task {
            do {
                let r = try await API.post(server, base + "/verify")
                verifyTask = r["task_id"].str
                run["verify_status"] = "running"
                render()
                Toast.show(tr("backup.run.verifyStarted"), in: view.window)
            } catch { msg.show(errorText(error)) }
        }
    }

    private func restore() {
        guard let w = view.window else { return }
        RestoreWizardSheet(server: server, workspace: ws, run: run, targets: targets) { [weak self] in self?.onChanged() }
            .present(on: w, size: NSSize(width: 640, height: 520))
    }

    private func remove() {
        Task {
            guard await Dialogs.confirm(tr("backup.run.deleteRun"), message: tr("backup.run.deleteConfirm"), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do {
                _ = try await API.del(server, base)
                Toast.success(tr("backup.run.deleted"), in: parentWindow)
                onChanged()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 还原向导

/// 三步（同网页版 RestoreWizard）：① 选目标连接、读取的存储目标、还原方式、库名映射 → ② 预检（目标非空要输入名称确认覆盖）
/// → ③ 执行（实时进度、可取消）与结果。
final class RestoreWizardSheet: ScrollSheet {
    private let server: String, ws: String
    private let run: JSON
    private let targets: [JSON]
    private let onDone: () -> Void
    private var step = 1
    private let steps = NSStackView()
    private let connPopup = NSPopUpButton()
    private let sourcePopup = NSPopUpButton()
    private let methodPopup = NSPopUpButton()
    private var mapping: [String: String] = [:]
    private var items: [JSON] = []
    private var confirm: [String: String] = [:]
    private var rec: JSON = .null
    private let buttons = NSStackView()
    private var startButton: NSButton?

    init(server: String, workspace: String, run: JSON, targets: [JSON], onDone: @escaping () -> Void) {
        self.server = server; self.ws = workspace; self.run = run; self.targets = targets; self.onDone = onDone
        if run["driver"].str == "elasticsearch" {
            // ES：映射按索引、数据流与别名逐个填写（取自备份清单），模板按原名还原
            esObjects = ESRestore.objects(run["manifest"], kinds: ESRestore.mappableKinds)
            esTemplates = ESRestore.objects(run["manifest"], kinds: ESRestore.templateKinds)
            for o in esObjects { mapping[o.name] = o.name }
        } else {
            for d in run["databases"].stringArray { mapping[d] = d }
        }
        super.init(nibName: nil, bundle: nil)
    }

    private var isES: Bool { driver == "elasticsearch" }
    /// ES：备份里能改名的对象（索引、数据流、别名）与模板（只列名称）
    private var esObjects: [ESRestore.Object] = []
    private var esTemplates: [ESRestore.Object] = []
    private var esKinds: [String: String] { Dictionary((esObjects + esTemplates).map { ($0.name, $0.kind) }, uniquingKeysWith: { a, _ in a }) }
    /// ES：已有同名对象时统一输入一次连接名
    private var esConfirm = ""
    /// ES 预检里要确认的条目
    private var esPending: [JSON] { items.filter { $0["need_confirm"].boolValue } }
    required init?(coder: NSCoder) { fatalError() }

    private var driver: String { run["driver"].str }
    /// 这种备份的还原方式：取自目标连接的 GET /backups/methods 里与备份方式同名的一项的 restore_methods
    /// （{id,name,name_en,available,reason?,rename}，按优先顺序）；取不到时为 nil，按内置规则
    private var serverRestores: [JSON]?
    /// 取还原方式的序号（换了目标连接时作废旧的请求）
    private var restoreSeq = 0
    private func restoreInfo(_ id: String) -> JSON? { serverRestores?.first { $0["id"].str == id } }
    /// 内置规则（旧服务端没有 restore_methods 时）
    private var fallbackOptions: [String] {
        switch run["method"].str {
        case "mysqldump": return ["mysql", "lemi"]
        case "pg_dump": return ["psql", "lemi"]
        case "mongodump": return ["mongorestore", "lemi"]
        case "sqlite_file": return ["sqlite_file"]
        case "commands": return ["commands"]
        default: return ["lemi"]
        }
    }
    private var methodOptions: [String] { serverRestores.map { $0.map { $0["id"].str } } ?? fallbackOptions }
    private var method: String { (methodPopup.selectedItem?.representedObject as? String) ?? methodOptions.first ?? "lemi" }
    /// 能否按 database_map 改名：服务端按各驱动的还原方式给出 rename；没有时按内置规则
    private var canMap: Bool {
        if let s = restoreInfo(method) { return s["rename"].boolValue }
        return ["mysql", "mongodb", "redis", "elasticsearch"].contains(driver) || (driver == "postgres" && method == "lemi")
    }
    private func restoreLabel(_ id: String) -> String {
        if let s = restoreInfo(id) {
            let n = L10n.lang == "en" ? (s["name_en"].string ?? s["name"].str) : s["name"].str
            if !n.isEmpty { return n }
        }
        return Backup.methodLabel(id)
    }
    private var connID: String { (connPopup.selectedItem?.representedObject as? String) ?? "" }
    private var okFiles: [JSON] { run["files"].arrayValue.filter { $0["status"].str == "ok" } }

    override func loadView() {
        let close = Button(title: tr("common.close")) { [weak self] in self?.dismiss() }
        close.keyEquivalent = "\u{1b}"
        buttons.orientation = .horizontal
        buttons.spacing = 6
        build(title: tr("backup.restore.title"), buttons: [close, buttons])
        steps.orientation = .horizontal
        steps.spacing = 8
        // 同空间、同类型、有写权限的连接
        let choices = (Store.shared.server(server)?.conns[ws] ?? []).filter { $0.driver == driver && !$0.readOnly && $0.canWrite }
        for c in choices { connPopup.addItem(withTitle: c.name + (c.isProd ? " · PROD" : "")); connPopup.lastItem?.representedObject = c.id }
        if let i = connPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == run["connection_id"].str }) { connPopup.selectItem(at: i) }
        sourcePopup.addItem(withTitle: tr("backup.restore.auto")); sourcePopup.lastItem?.representedObject = ""
        for f in okFiles {
            sourcePopup.addItem(withTitle: targets.first { $0["id"].str == f["target_id"].str }?["name"].str ?? f["target_id"].str)
            sourcePopup.lastItem?.representedObject = f["target_id"].str
        }
        methodPopup.autoenablesItems = false
        fillMethods(keep: "")
        methodPopup.target = self
        methodPopup.action = #selector(methodChanged)
        connPopup.target = self
        connPopup.action = #selector(targetConnChanged)
        loadRestoreMethods()
        Backup.progress.on(self) { [weak self] p in
            guard let self, !self.rec["id"].str.isEmpty, p["id"].str == self.rec["id"].str else { return }
            if p["done"].boolValue {
                Task {
                    if let r = try? await API.get(self.server, "/workspaces/\(self.ws)/backups/restores/\(self.rec["id"].str)") { self.rec = r }
                    self.render()
                    self.onDone()
                }
            } else { self.render() }
        }
        render()
    }

    @objc private func methodChanged() { render() }
    @objc private func targetConnChanged() { loadRestoreMethods(); render() }

    /// 还原方式下拉：本平台不能用的灰掉（悬停显示原因）；keep 仍可用时保留，否则选第一个可用的
    private func fillMethods(keep: String) {
        methodPopup.removeAllItems()
        for m in methodOptions {
            methodPopup.addItem(withTitle: restoreLabel(m))
            let it = methodPopup.lastItem
            it?.representedObject = m
            if let s = restoreInfo(m), !s["available"].boolValue {
                it?.isEnabled = false
                it?.toolTip = s["reason"].string
            }
        }
        let usable = methodPopup.itemArray.filter { $0.isEnabled }.compactMap { $0.representedObject as? String }
        let pick = usable.contains(keep) ? keep : (usable.first ?? methodOptions.first ?? "")
        if let i = methodPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == pick }) { methodPopup.selectItem(at: i) }
        methodPopup.isEnabled = methodOptions.count > 1
    }

    /// 按目标连接取还原方式（GET /backups/methods?connection=）；取不到时按内置规则
    private func loadRestoreMethods() {
        restoreSeq += 1
        let seq = restoreSeq
        let conn = connID
        let keep = method
        serverRestores = nil
        fillMethods(keep: keep)
        guard !conn.isEmpty else { return }
        Task { [weak self] in
            guard let self else { return }
            let r = try? await API.get(self.server, "/workspaces/\(self.ws)/backups/methods", ["connection": conn])
            guard seq == self.restoreSeq else { return }
            let m = r?["methods"].arrayValue.first { $0["id"].str == self.run["method"].str }
            if let list = m?["restore_methods"].array, !list.isEmpty { self.serverRestores = list }
            self.fillMethods(keep: keep)
            if self.step == 1 { self.render() }
        }
    }

    private func body() -> JSON {
        // ES：所有要确认的目标名都用同一个输入（连接名）
        var c = JSONObject()
        if isES {
            for it in esPending { c[it["target"].str] = JSON(esConfirm.trimmingCharacters(in: .whitespaces)) }
        } else {
            for (k, v) in confirm { c[k] = JSON(v) }
        }
        return ["connection_id": JSON(connID), "database_map": canMap ? JSON(mapping.mapValues { JSON($0) }) : [:],
                "method": JSON(method), "target_id": JSON((sourcePopup.selectedItem?.representedObject as? String) ?? ""), "confirm": .object(c)]
    }

    /// 自测用：给一个目标连接（示例库里没有这种驱动的连接）、改几项映射
    func selfTestSetup(conn: Conn, mapping m: [String: String]) {
        connPopup.removeAllItems()
        connPopup.addItem(withTitle: conn.name + (conn.isProd ? " · PROD" : ""))
        connPopup.lastItem?.representedObject = conn.id
        for (k, v) in m { mapping[k] = v }
        render()
    }

    /// 自测用：直接显示预检结果（不发请求）
    func selfTestPrecheck(_ list: [JSON], confirmText: String = "") {
        items = list
        esConfirm = confirmText
        step = 2
        render()
    }

    /// 步骤条：当前步加粗、已完成的变灰
    private func renderSteps() {
        steps.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for n in 1...3 {
            if n > 1 { steps.addArrangedSubview(NSImageView(image: Icons.image("chevron-right", size: Theme.s(11), color: .tertiaryLabelColor))) }
            let on = n == step
            let badge = NSTextField.label("\(n)", font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .semibold), color: on ? .white : .secondaryLabelColor)
            badge.alignment = .center
            let dot = ColorView(color: on ? Palette.color("accent") : NSColor.labelColor.withAlphaComponent(0.08))
            dot.cornerRadius = 9
            dot.pin(badge, insets: NSEdgeInsets(top: 1, left: 0, bottom: 1, right: 0))
            dot.widthAnchor.constraint(equalToConstant: 18).isActive = true
            dot.heightAnchor.constraint(equalToConstant: 18).isActive = true
            let label = NSTextField.label(tr("backup.restore.step.\(n)"), font: on ? Theme.boldFont : Theme.font, color: n < step ? .tertiaryLabelColor : (on ? .labelColor : .secondaryLabelColor))
            steps.addArrangedSubview(hstack([dot, label], spacing: 6))
        }
        form.addArrangedSubview(steps)
        form.setCustomSpacing(18, after: steps)
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        startButton = nil
        renderSteps()
        switch step {
        case 1: renderTarget()
        case 2: renderPrecheck()
        default: renderResult()
        }
    }

    private func renderTarget() {
        // 这份备份是什么
        let size = Backup.bytes(run["size"].double)
        note(run["connection_name"].str + " · " + Format.time(run["started_at"].double) + " · " + Backup.methodName(run["method"].str) + " · " + size)
        row(tr("backup.restore.target"), connPopup, help: tr("backup.restore.targetHelp"))
        if connPopup.numberOfItems == 0 { row("", NSTextField.label(tr("backup.restore.noTarget"), font: Theme.smallFont, color: Palette.color("danger"))) }
        if okFiles.count > 1 { row(tr("backup.restore.source"), sourcePopup) }
        row(tr("backup.restore.method"), methodPopup)
        if isES {
            if canMap && !(esObjects.isEmpty && esTemplates.isEmpty) { renderESMapping() }
        } else if canMap && !mapping.isEmpty {
            let pg = driver == "postgres"
            let rows = vstack([], spacing: 6)
            for d in mapping.keys.sorted() {
                let src = NSTextField.label(Backup.dbLabel(driver, d), font: Theme.mono(12))
                src.lineBreakMode = .byTruncatingMiddle
                src.toolTip = d
                src.widthAnchor.constraint(equalToConstant: 180).isActive = true
                let f = NSTextField.input(mapping[d] ?? d)
                f.font = Theme.mono(12)
                f.widthAnchor.constraint(equalToConstant: 220).isActive = true
                watch(f) { [weak self] v in self?.mapping[d] = v.trimmingCharacters(in: .whitespaces) }
                let arrow = NSImageView(image: Icons.image("arrow-right", size: Theme.s(13), color: .tertiaryLabelColor))
                rows.addArrangedSubview(hstack([src, arrow, f], spacing: 8))
            }
            row(tr(pg ? "backup.restore.mappingPg" : "backup.restore.mapping"), rows, help: tr(pg ? "backup.restore.mappingHelpPg" : "backup.restore.mappingHelp"), top: 4)
        }
        if method == "sqlite_file" || !canMap {
            // 替换整个文件 / 按原名还原（不能改名）的说明放进 i 气泡
            if let r = form.arrangedSubviews.last(where: { ($0 as? NSStackView)?.arrangedSubviews.contains(methodPopup) ?? false }) as? NSStackView {
                r.addArrangedSubview(InfoButton(tr(method == "sqlite_file" ? "backup.restore.sqliteReplace" : "backup.restore.noRename")))
            }
        }
        let next = Button(title: tr("backup.restore.precheck"), primary: true) { [weak self] in self?.precheck() }
        next.isEnabled = !connID.isEmpty
        buttons.addArrangedSubview(next)
    }

    /// ES 的名称映射：索引、数据流、别名可改名（带类型标签），模板只列名称（按原名还原）；行多时在限定高度里滚动
    private func renderESMapping() {
        let rows = NSStackView()
        rows.orientation = .vertical
        rows.alignment = .leading
        rows.spacing = 6
        func nameLabel(_ n: String) -> NSTextField {
            let l = NSTextField.label(n, font: Theme.mono(12))
            l.lineBreakMode = .byTruncatingMiddle
            l.toolTip = n
            l.widthAnchor.constraint(equalToConstant: 150).isActive = true
            return l
        }
        func arrow() -> NSView { NSImageView(image: Icons.image("arrow-right", size: Theme.s(13), color: .tertiaryLabelColor)) }
        for o in esObjects {
            let f = NSTextField.input(mapping[o.name] ?? o.name)
            f.font = Theme.mono(12)
            f.widthAnchor.constraint(equalToConstant: 196).isActive = true
            watch(f) { [weak self] v in self?.mapping[o.name] = v.trimmingCharacters(in: .whitespaces) }
            rows.addArrangedSubview(hstack([ESRestore.kindTag(o.kind), nameLabel(o.name), arrow(), f], spacing: 8))
        }
        for t in esTemplates {
            // 模板不能改名：右边是不可编辑的原名
            let f = NSTextField.input(t.name)
            f.font = Theme.mono(12)
            f.isEnabled = false
            f.widthAnchor.constraint(equalToConstant: 196).isActive = true
            rows.addArrangedSubview(hstack([ESRestore.kindTag(t.kind), nameLabel(t.name), arrow(), f], spacing: 8))
        }
        row(tr("backup.restore.mappingEs"), ESRestore.bounded(rows, width: 448, maxHeight: 300), help: tr("backup.restore.mappingHelpEs"), top: 4)
    }

    /// ES 的预检：按对象列出（目标名、是否已有、文档数），要确认的排在前面；统一一个确认输入框（连接名）
    private func renderESPrecheck() {
        let kinds = esKinds
        let sorted = items.enumerated().sorted { a, b in
            let x = a.element["need_confirm"].boolValue, y = b.element["need_confirm"].boolValue
            return x != y ? x : a.offset < b.offset
        }.map { $0.element }
        let list = NSStackView()
        list.orientation = .vertical
        list.alignment = .leading
        list.spacing = 0
        let width: CGFloat = 588
        for (i, it) in sorted.enumerated() {
            let warn = it["need_confirm"].boolValue
            let src = it["source"].str, target = it["target"].str
            let obj = ESRestore.item(src, kinds: kinds)
            let tname = ESRestore.item(target, kinds: kinds).name
            let icon = NSImageView(image: Icons.image(warn ? "warning" : "success", size: 14, color: warn ? Palette.color("warning") : Palette.color("success")))
            let name = NSMutableAttributedString(string: tname, attributes: [.font: Theme.mono(12), .foregroundColor: NSColor.labelColor])
            if src != target {
                name.append(NSAttributedString(string: "  ← " + ESRestore.item(src, kinds: kinds).name, attributes: [.font: Theme.mono(12), .foregroundColor: NSColor.tertiaryLabelColor]))
            }
            let nameLabel = NSTextField(labelWithAttributedString: name)
            nameLabel.lineBreakMode = .byTruncatingMiddle
            // 名称占满中间的宽度（图标、类型、状态按自身宽度），各行左对齐
            nameLabel.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            nameLabel.setContentHuggingPriority(.init(1), for: .horizontal)
            icon.setContentHuggingPriority(.required, for: .horizontal)
            let state = !it["exists"].boolValue ? tr("backup.restore.notExists")
                : (it["tables"].intValue > 0 ? tr("backup.restore.docs", ["n": Format.count(it["tables"].intValue)]) : tr("backup.restore.exists"))
            let stateLabel = NSTextField.label(state, font: Theme.smallFont, color: .secondaryLabelColor)
            stateLabel.setContentCompressionResistancePriority(.required, for: .horizontal)
            stateLabel.setContentHuggingPriority(.required, for: .horizontal)
            let line = hstack([icon, ESRestore.kindTag(obj.kind), nameLabel, stateLabel], spacing: 8)
            line.edgeInsets = NSEdgeInsets(top: 6, left: 10, bottom: 6, right: 10)
            let cell = ColorView(color: warn ? Palette.color("warning_soft") : nil)
            cell.pin(line)
            cell.translatesAutoresizingMaskIntoConstraints = false
            cell.widthAnchor.constraint(equalToConstant: width - 2).isActive = true
            if i > 0 { list.addArrangedSubview(hline()) }
            list.addArrangedSubview(cell)
        }
        let box = ColorView(color: nil)
        box.borderColor = .separatorColor
        box.cornerRadius = 6
        // 限高让确认输入框在对话框里不用滚动就能看到
        let scroll = ESRestore.bounded(list, width: width - 2, maxHeight: 250)
        box.pin(scroll, insets: NSEdgeInsets(top: 1, left: 1, bottom: 1, right: 1))
        form.addArrangedSubview(box)
        let pending = esPending
        if let first = pending.first {
            let name = first["confirm_text"].str
            form.addArrangedSubview(NSTextField.wrapping(tr("backup.restore.esConfirm", ["n": String(pending.count), "name": name]),
                                                         font: Theme.font, color: Palette.color("danger"), width: width))
            let f = NSTextField.input(esConfirm, placeholder: tr("backup.restore.confirmPh", ["name": name]))
            f.font = Theme.mono(12)
            f.widthAnchor.constraint(equalToConstant: 300).isActive = true
            watch(f) { [weak self] v in self?.esConfirm = v; self?.updateStart() }
            form.addArrangedSubview(f)
        }
        let back = Button(title: tr("backup.restore.back")) { [weak self] in self?.step = 1; self?.render() }
        let start = Button(title: tr("backup.restore.start"), primary: true) { [weak self] in self?.start() }
        startButton = start
        buttons.addArrangedSubview(back)
        buttons.addArrangedSubview(start)
        updateStart()
    }

    private func renderPrecheck() {
        if isES { renderESPrecheck(); return }
        let byName = ["mysql", "postgres", "mongodb", "redis"].contains(driver)
        let connName = Store.shared.server(server)?.conn(connID)?.name ?? ""
        for it in items {
            let warn = it["need_confirm"].boolValue
            let icon = NSImageView(image: Icons.image(warn ? "warning" : "success", size: 15, color: warn ? Palette.color("warning") : Palette.color("success")))
            let state = !it["exists"].boolValue ? tr("backup.restore.notExists")
                : (it["tables"].intValue > 0 ? tr("backup.restore.tables", n: it["tables"].intValue) : tr("backup.restore.empty"))
            var lines: [NSView] = [hstack([icon, NSTextField.label(byName ? Backup.dbLabel(driver, it["target"].str) : connName, font: Theme.mono(12)),
                                           NSTextField.label(state, font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 8)]
            if warn {
                let target = it["target"].str
                let name = it["confirm_text"].str
                lines.append(NSTextField.wrapping(byName ? tr("backup.restore.needConfirm", ["name": name]) : tr("backup.restore.sqliteConfirm", ["name": name]),
                                                  font: Theme.smallFont, color: Palette.color("danger"), width: 520))
                let f = NSTextField.input(confirm[target] ?? "", placeholder: tr("backup.restore.confirmPh", ["name": name]))
                f.font = Theme.mono(12)
                f.widthAnchor.constraint(equalToConstant: 300).isActive = true
                watch(f) { [weak self] v in self?.confirm[target] = v; self?.updateStart() }
                lines.append(f)
            }
            form.addArrangedSubview(vstack(lines, spacing: 6))
        }
        let back = Button(title: tr("backup.restore.back")) { [weak self] in self?.step = 1; self?.render() }
        let start = Button(title: tr("backup.restore.start"), primary: true) { [weak self] in self?.start() }
        startButton = start
        buttons.addArrangedSubview(back)
        buttons.addArrangedSubview(start)
        updateStart()
    }

    private func renderResult() {
        let st = rec["status"].str
        let finished = !st.isEmpty && st != "running" && st != "queued"
        if !finished {
            if let live = Backup.live[rec["id"].str], !live["done"].boolValue {
                let pv = BackupProgressView()
                pv.set(live)
                pv.widthAnchor.constraint(equalToConstant: 480).isActive = true
                form.addArrangedSubview(pv)
            } else {
                form.addArrangedSubview(hstack([spinner(), NSTextField.label(tr("backup.restore.running"), font: Theme.font, color: .secondaryLabelColor)], spacing: 8))
            }
            let cancel = Button(title: tr("backup.cancel")) { [weak self] in
                guard let self else { return }
                Task { _ = try? await API.post(self.server, "/workspaces/\(self.ws)/backups/tasks/\(self.rec["id"].str)/cancel") }
            }
            buttons.addArrangedSubview(cancel)
            return
        }
        let ok = st == "success"
        var lines: [NSView] = [NSTextField.label(ok ? tr("backup.restore.done") : tr("backup.restore.failed"), font: Theme.boldFont, color: ok ? Palette.color("success") : Palette.color("danger"))]
        if !rec["error"].str.isEmpty { lines.append(NSTextField.wrapping(rec["error"].str, font: Theme.smallFont, color: Palette.color("danger"), width: 500)) }
        let imp = rec["result"]["import"]
        if imp.isObject {
            let n = imp["Statements"].int ?? imp["statements"].intValue
            let e = imp["Errors"].int ?? imp["errors"].intValue
            lines.append(NSTextField.label(tr("backup.restore.statements", ["n": Format.count(n)]) + (e > 0 ? " · " + tr("backup.restore.errors", n: e) : ""), font: Theme.smallFont, color: .secondaryLabelColor))
        }
        if !rec["result"]["previous_file"].str.isEmpty {
            lines.append(NSTextField.wrapping(tr("backup.restore.previous", ["f": rec["result"]["previous_file"].str]), font: Theme.smallFont, color: .secondaryLabelColor, width: 500))
        }
        let icon = NSImageView(image: Icons.image(ok ? "success" : "error", size: 18, color: ok ? Palette.color("success") : Palette.color("danger")))
        form.addArrangedSubview(hstack([icon, vstack(lines, spacing: 4)], spacing: 10, align: .top))
    }

    private func updateStart() {
        let ok: Bool
        if isES {
            let typed = esConfirm.trimmingCharacters(in: .whitespaces)
            ok = esPending.allSatisfy { typed == $0["confirm_text"].str }
        } else {
            ok = items.allSatisfy { !$0["need_confirm"].boolValue || (confirm[$0["target"].str] ?? "").trimmingCharacters(in: .whitespaces) == $0["confirm_text"].str }
        }
        startButton?.isEnabled = ok
    }

    private func precheck() {
        msg.clear()
        Task {
            do {
                let r = try await API.post(server, "/workspaces/\(ws)/backups/runs/\(run["id"].str)/restore/precheck", body())
                items = r["items"].arrayValue
                if !r["method_error"].str.isEmpty { msg.show(r["method_error"].str) }
                step = 2
                render()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func start() {
        msg.clear()
        Task {
            do {
                rec = try await API.post(server, "/workspaces/\(ws)/backups/runs/\(run["id"].str)/restore", body())
                step = 3
                render()
            } catch let e as CoreError where e.code == "restore_confirm_required" {
                if e.extra["items"].isArray { items = e.extra["items"].arrayValue } else if e.extra.isArray { items = e.extra.arrayValue }
                msg.show(errorText(e))
                render()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 存储目标

/// 新建 / 编辑存储目标：类型（本地目录只对实例管理员开放）、按类型渲染的配置、测试连接（SFTP 首次连接确认主机指纹）、
/// 百度网盘扫码授权（设备码 + 二维码，二维码位图由核心 qr.encode 给出）。密钥字段只写不读。
final class TargetEditorSheet: ScrollSheet {
    private let server: String, ws: String
    private var target: JSON?
    private let kinds: [JSON]
    private let onSaved: () -> Void
    private let kindPopup = NSPopUpButton()
    private let name = NSTextField.input("")
    private var formView: FormView?
    private let formBox = NSStackView()
    private let testMsg = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let baiduBox = NSStackView()
    private var baiduTimer: Timer?
    private var baiduDevice: JSON = .null
    private var baiduInterval = 5.0
    private var baiduDeadline = Date()

    init(server: String, workspace: String, target: JSON?, kinds: [JSON], onSaved: @escaping () -> Void) {
        self.server = server; self.ws = workspace; self.target = target; self.kinds = kinds; self.onSaved = onSaved
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var isInstanceAdmin: Bool { Store.shared.server(server)?.user["is_admin"].boolValue == true }
    private var kind: String { (kindPopup.selectedItem?.representedObject as? String) ?? "" }
    private var kindInfo: JSON { kinds.first { $0["id"].str == kind } ?? .null }

    override func loadView() {
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let test = Button(title: tr("backup.targets.test")) { [weak self] in self?.test() }
        let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        build(title: target == nil ? tr("backup.targets.new") : tr("backup.targets.edit"), buttons: [test, cancel, save])
        for k in kinds where !k["admin_only"].boolValue || isInstanceAdmin {
            kindPopup.addItem(withTitle: Backup.kindName(k))
            kindPopup.lastItem?.representedObject = k["id"].str
            kindPopup.lastItem?.image = Icons.image(Backup.targetIcon(k["id"].str), size: 14)
        }
        if let t = target, let i = kindPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == t["kind"].str }) { kindPopup.selectItem(at: i) }
        kindPopup.isEnabled = target == nil
        kindPopup.target = self
        kindPopup.action = #selector(kindChanged)
        name.stringValue = target?["name"].str ?? Backup.kindName(kindInfo)
        name.widthAnchor.constraint(equalToConstant: 320).isActive = true
        row(tr("backup.targets.kind"), kindPopup)
        row(tr("common.name"), name)
        formBox.orientation = .vertical
        formBox.alignment = .leading
        form.addArrangedSubview(formBox)
        form.addArrangedSubview(testMsg)
        baiduBox.orientation = .vertical
        baiduBox.alignment = .leading
        baiduBox.spacing = 8
        form.addArrangedSubview(baiduBox)
        buildForm()
    }

    private var autoName = ""
    @objc private func kindChanged() {
        let def = Backup.kindName(kindInfo)
        if name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty || name.stringValue == autoName { name.stringValue = def }
        autoName = def
        buildForm()
    }

    private func buildForm() {
        formBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let fields = kindInfo["fields"].arrayValue.map(FormField.init)
        let f = FormView(fields: fields, values: target?["config"] ?? [:], secretsSet: Set(target?["secrets_set"].stringArray ?? []))
        f.keptText = tr("backup.targets.secretKept")
        f.clearText = tr("backup.targets.clearSecret")
        f.labelWidth = labelWidth
        formView = f
        formBox.addArrangedSubview(f)
        testMsg.stringValue = ""
        renderBaidu()
    }

    private func body() -> JSON {
        ["name": JSON(name.stringValue.trimmingCharacters(in: .whitespaces)), "kind": JSON(kind), "config": formView?.payload() ?? [:], "clear": JSON(formView?.cleared ?? [])]
    }

    private func test() {
        testMsg.stringValue = tr("backup.targets.testing")
        testMsg.textColor = .secondaryLabelColor
        Task {
            do {
                var b = body()
                b["id"] = JSON(target?["id"].str ?? "")
                let r = try await API.post(server, "/workspaces/\(ws)/backups/targets/test", b)
                testMsg.stringValue = tr("backup.targets.testOk", ["ms": r["latency_ms"].str.isEmpty ? "0" : r["latency_ms"].str])
                testMsg.textColor = Palette.color("success")
            } catch let e as CoreError where e.code == "sftp_host_key_unknown" || e.code == "sftp_host_key_mismatch" {
                // SFTP 主机指纹：核对后写进配置再测一次
                let fp = e.extra["fingerprint"].str
                let mismatch = e.code == "sftp_host_key_mismatch"
                let text = (mismatch ? tr("backup.targets.hostKeyMismatch") : tr("backup.targets.hostKeyUnknown")) + "\n\n" + e.extra["key_type"].str + "  " + fp
                testMsg.stringValue = ""
                if await Dialogs.confirm(tr("backup.targets.hostKeyTitle"), message: text, ok: tr("backup.targets.hostKeyAccept"), danger: mismatch, in: view.window) {
                    formView?.setExtra("host_key_sha256", JSON(fp))
                    test()
                }
            } catch {
                testMsg.stringValue = errorText(error)
                testMsg.textColor = Palette.color("danger")
            }
        }
    }

    private func save() {
        guard !kind.isEmpty, !name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty else { msg.show(tr("common.required")); return }
        if let miss = formView?.missingRequired() { msg.show(tr("common.required") + "：" + miss); return }
        Task {
            do {
                let r: JSON
                if let t = target { r = try await API.put(server, "/workspaces/\(ws)/backups/targets/\(t["id"].str)", body()) } else { r = try await API.post(server, "/workspaces/\(ws)/backups/targets", body()) }
                Toast.success(tr("common.saved"), in: parentWindow)
                onSaved()
                // 百度网盘：保存后才能授权，留在这里继续
                if kind == "baidu" && target == nil {
                    target = r["target"].isObject ? r["target"] : r
                    kindPopup.isEnabled = false
                    renderBaidu()
                } else {
                    dismiss()
                }
            } catch { msg.show(errorText(error)) }
        }
    }

    // MARK: 百度网盘

    private func renderBaidu() {
        baiduBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        guard kind == "baidu" else { return }
        baiduBox.addArrangedSubview(NSTextField.label(tr("backup.targets.baidu"), font: .systemFont(ofSize: Theme.s(13), weight: .semibold)))
        guard let t = target, !t["id"].str.isEmpty else {
            baiduBox.addArrangedSubview(NSTextField.wrapping(tr("backup.targets.saveFirst"), font: Theme.smallFont, color: .secondaryLabelColor, width: 560))
            return
        }
        // 授权成功后服务端把令牌加密存进目标的密钥（secrets_set 里有 access_token）
        let authorized = t["secrets_set"].stringArray.contains("access_token")
        if baiduDevice.isObject {
            let url = baiduDevice["verification_url"].str
            // 二维码位图由核心 qr.encode 给出（三端一致，不用本机的二维码库）
            let qr = QRView()
            qr.translatesAutoresizingMaskIntoConstraints = false
            qr.widthAnchor.constraint(equalToConstant: 168).isActive = true
            qr.heightAnchor.constraint(equalToConstant: 168).isActive = true
            Task { if let q = try? await Core.shared.call("qr.encode", ["text": JSON(url)]) { qr.set(q) } }
            let link = NSTextField.label("", font: Theme.mono(11))
            link.attributedStringValue = NSAttributedString(string: url, attributes: [.link: URL(string: url) as Any, .font: Theme.mono(11)])
            link.isSelectable = true
            link.allowsEditingTextAttributes = true
            link.lineBreakMode = .byCharWrapping
            link.maximumNumberOfLines = 2
            link.preferredMaxLayoutWidth = 320
            let code = NSTextField.label(baiduDevice["user_code"].str, font: Theme.mono(18))
            code.isSelectable = true
            let wait = hstack([spinner(), NSTextField.label(tr("backup.targets.baiduWaiting"), font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 6)
            baiduBox.addArrangedSubview(hstack([qr, vstack([NSTextField.wrapping(tr("backup.targets.baiduScan"), font: Theme.font, color: .secondaryLabelColor, width: 320), link,
                                                            hstack([NSTextField.label(tr("backup.targets.baiduCode"), font: Theme.smallFont, color: .secondaryLabelColor), code], spacing: 8),
                                                            wait], spacing: 8, align: .leading)], spacing: 16, align: .top))
        } else {
            if authorized { baiduBox.addArrangedSubview(NSTextField.label(tr("backup.targets.baiduAuthorized"), font: Theme.font, color: Palette.color("success"))) }
            let b = Button(title: authorized ? tr("backup.targets.baiduReauthorize") : tr("backup.targets.baiduAuthorize")) { [weak self] in self?.baiduBegin() }
            baiduBox.addArrangedSubview(b)
        }
    }

    private func baiduBegin() {
        guard let id = target?["id"].str else { return }
        Task {
            do {
                baiduDevice = try await API.post(server, "/workspaces/\(ws)/backups/targets/\(id)/baidu/device")
                baiduInterval = max(5, baiduDevice["interval"].double ?? 5)
                baiduDeadline = Date().addingTimeInterval(baiduDevice["expires_in"].double ?? 300)
                renderBaidu()
                scheduleBaiduPoll()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func scheduleBaiduPoll() {
        baiduTimer?.invalidate()
        baiduTimer = Timer.scheduledTimer(withTimeInterval: baiduInterval, repeats: false) { [weak self] _ in
            MainActor.assumeIsolated { self?.baiduPoll() }
        }
    }

    private func baiduPoll() {
        guard baiduDevice.isObject, let id = target?["id"].str else { return }
        if Date() > baiduDeadline {
            baiduDevice = .null
            renderBaidu()
            msg.show(tr("backup.targets.baiduExpired"))
            return
        }
        Task {
            do {
                let r = try await API.post(server, "/workspaces/\(ws)/backups/targets/\(id)/baidu/poll", ["device_code": baiduDevice["device_code"]])
                if r["authorized"].boolValue {
                    baiduDevice = .null
                    let set = Array(Set((target?["secrets_set"].stringArray ?? []) + ["access_token"])).sorted()
                    target?["secrets_set"] = JSON(set)
                    renderBaidu()
                    msg.show(tr("backup.targets.baiduDone"), kind: "success")
                    onSaved()
                    return
                }
                if r["slow_down"].boolValue { baiduInterval += 5 }
                scheduleBaiduPoll()
            } catch {
                baiduDevice = .null
                renderBaidu()
                msg.show(errorText(error))
            }
        }
    }

    override func viewWillDisappear() {
        super.viewWillDisappear()
        baiduTimer?.invalidate()
    }
}
