import AppKit

// 对象树上 Redis 专用的三个对话框（DriverUI.actions 覆盖通用的 /actions 对话框，docs/drivers/redis.md §10）：
// 新建键、按模式删除、清空库。都是先 POST /connections/{cid}/actions 预览（execute=false），确认后执行；生产库执行前再确认一次。

/// 危险按钮：红色文字（同通用动作对话框的执行按钮）
private func dangerStyle(_ b: NSButton, icon: String? = nil) {
    if let icon {
        b.image = Icons.image(icon, size: Theme.s(13), color: Palette.color("danger"))
        b.imagePosition = .imageLeading
    }
    b.attributedTitle = NSAttributedString(string: b.title, attributes: [.foregroundColor: Palette.color("danger"), .font: b.font ?? Theme.font])
}

/// 生产库执行前再确认一次
private func prodConfirm(_ conn: Conn, _ window: NSWindow?) async -> Bool {
    guard conn.isProd else { return true }
    return await Dialogs.confirm(tr("dataio.prodDangerTitle"), message: tr("explorer.actProdHint", ["conn": conn.name]), ok: tr("common.confirm"), danger: true, in: window)
}

/// 动作请求体（db 为库号，table 为文件夹的键模式或空）
private func actionBody(_ action: String, db: String, node: JSON, params: JSON?, execute: Bool) -> JSON {
    var b: JSON = ["action": JSON(action), "db": JSON(db), "table": JSON(action == "flush" ? "" : node["ref"]["table"].str), "execute": JSON(execute)]
    if let params { b["params"] = params }
    return b
}

/// 库号：节点的 ref.db，没有时用名称
private func dbOf(_ node: JSON) -> String { node["ref"]["db"].string ?? node["name"].str }

// MARK: - 新建键

/// 新建键（同网页版 NewKeyDialog.vue）：键名（文件夹预填它的前缀）、类型、按类型的值、TTL；预览将执行的命令，确认后执行，完成后打开新键。
final class RedisNewKeySheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let node: JSON
    private let onDone: (String, String) -> Void
    private let db: String
    private var step = "form"
    private var plan: JSON = .null
    private var params: JSON = [:]
    private var busy = false

    private let name = RedisViews.monoField()
    private let type = NSPopUpButton()
    private let text = RedisViews.textArea(height: 140)
    private let lines = RedisViews.textArea(placeholder: tr("redis.newKey.linesPh"), height: 140)
    private let pairs = RedisPairsEditor(placeholders: (tr("redis.newKey.fieldPh"), tr("redis.newKey.valuePh")), addTitle: tr("redis.newKey.addRow"))
    private let ttl = RedisViews.monoField("", placeholder: tr("redis.newKey.ttlPh"), width: 220)
    private let buttons = NSStackView()

    /// onDone(库号, 新键名)
    init(server: String, conn: Conn, node: JSON, onDone: @escaping (String, String) -> Void) {
        self.server = server
        self.conn = conn
        self.node = node
        self.onDone = onDone
        db = dbOf(node)
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var typeValue: String { (type.selectedItem?.representedObject as? String) ?? "string" }

    override func loadView() {
        labelWidth = 120
        if node["kind"].str == "folder" { name.stringValue = node["path"][1].str }
        for t in RedisKit.newKeyTypes {
            type.addItem(withTitle: RedisKit.typeLabel(t) + (t == "ReJSON-RL" ? "（ReJSON）" : ""))
            type.lastItem?.representedObject = t
        }
        type.target = self
        type.action = #selector(typeChanged)
        for v in [text.0, lines.0] { v.widthAnchor.constraint(equalToConstant: 420).isActive = true }
        pairs.translatesAutoresizingMaskIntoConstraints = false
        pairs.widthAnchor.constraint(equalToConstant: 420).isActive = true
        name.widthAnchor.constraint(equalToConstant: 420).isActive = true
        buttons.orientation = .horizontal
        buttons.spacing = 8
        build(title: tr("redis.newKey.title", ["db": RedisKit.dbLabel(db)]), buttons: [buttons])
        render()
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        view.window?.makeFirstResponder(name)
    }

    /// 自测：填好表单
    func fill(name n: String, type t: String, pairs p: [(String, String)] = [], text s: String = "", ttl x: String = "") {
        _ = view
        name.stringValue = n
        if let i = type.itemArray.firstIndex(where: { ($0.representedObject as? String) == t }) { type.selectItem(at: i) }
        if !p.isEmpty {
            pairs.removeAll()
            for (a, b) in p { pairs.addRow(a, b, focus: false) }
        }
        text.1.string = s
        ttl.stringValue = x
        typeChanged()
    }

    /// 自测：直接显示预览
    func showPlan(_ p: JSON) {
        _ = view
        plan = p
        step = "preview"
        render()
    }

    @objc private func typeChanged() {
        let zset = typeValue == "zset"
        pairs.setPlaceholders(zset ? (tr("redis.newKey.memberPh"), tr("redis.newKey.scorePh")) : (tr("redis.newKey.fieldPh"), tr("redis.newKey.valuePh")))
        text.1.placeholder = typeValue == "ReJSON-RL" ? "{\"name\": \"alice\"}" : ""
        render()
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        if step == "form" {
            row(tr("redis.newKey.name"), name)
            row(tr("redis.newKey.type"), type)
            switch typeValue {
            case "string", "ReJSON-RL": row(tr("redis.newKey.value"), text.0, top: 3)
            case "list", "set": row(tr("redis.newKey.value"), lines.0, top: 3)
            default: row(tr("redis.newKey.value"), pairs, top: 4)
            }
            row(tr("redis.newKey.ttl"), ttl)
            let preview = Button(title: tr("explorer.actPreview"), primary: true) { [weak self] in self?.preview() }
            for b in [cancel, preview] { buttons.addArrangedSubview(b) }
            return
        }
        // 预览
        for w in plan["warnings"].stringArray { form.addArrangedSubview(RedisViews.noteLine(w, width: 520)) }
        let stmts = plan["statements"].stringArray
        if !plan["atomic"].boolValue && stmts.count > 1 && plan.isObject { form.addArrangedSubview(RedisViews.noteLine(tr("table.nonAtomic"), width: 520)) }
        if !stmts.isEmpty {
            let cmds = RedisViews.commands(stmts, maxHeight: 300)
            form.addArrangedSubview(cmds)
            cmds.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
        }
        let back = Button(title: tr("common.back")) { [weak self] in
            self?.step = "form"
            self?.msg.clear()
            self?.render()
        }
        back.image = Icons.image("chevron-left", size: Theme.s(12))
        back.imagePosition = .imageLeading
        let create = Button(title: tr("redis.newKey.create"), primary: true) { [weak self] in self?.run() }
        create.image = Icons.image("play", size: Theme.s(12))
        create.imagePosition = .imageLeading
        if conn.isProd { dangerStyle(create) }
        create.isEnabled = !stmts.isEmpty
        for b in [back, cancel, create] { buttons.addArrangedSubview(b) }
    }

    /// 表单 → params；不合法时提示并返回 nil
    private func build() -> JSON? {
        let n = name.stringValue
        if n.isEmpty { msg.show(tr("redis.newKey.needName")); return nil }
        let value: String
        do {
            value = try RedisKit.newKeyValue(typeValue, text: text.1.string, pairs: pairs.pairs, lines: lines.1.string)
        } catch let e as RedisKit.InputError {
            msg.show(tr(e.key))
            return nil
        } catch { return nil }
        var p: JSON = ["name": JSON(n), "type": JSON(typeValue), "value": JSON(value)]
        let s = ttl.stringValue.trimmingCharacters(in: .whitespaces)
        if !s.isEmpty {
            guard let x = Int(s), x > 0 || x == -1 else { msg.show(tr("redis.key.badTtl")); return nil }
            if x > 0 { p["ttl"] = JSON(x) }
        }
        return p
    }

    private func preview() {
        msg.clear()
        guard !busy, let p = build() else { return }
        params = p
        busy = true
        Task {
            defer { busy = false }
            do {
                plan = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("new_key", db: db, node: node, params: params, execute: false))
                step = "preview"
                render()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func run() {
        guard !busy else { return }
        Task {
            guard await prodConfirm(conn, view.window) else { return }
            busy = true
            defer { busy = false }
            msg.clear()
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("new_key", db: db, node: node, params: params, execute: true))
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("explorer.actFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                let n = params["name"].str
                Toast.success(tr("redis.newKey.created", ["name": n]), in: parentWindow)
                dismiss()
                onDone(db, n)
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 按模式删除

/// 按模式删除键（同网页版 DeleteKeysDialog.vue）：先预览统计匹配数量与示例键，输入匹配数量确认后执行（SCAN + UNLINK 逐批，不在同一事务里）。
/// 改了模式要重新统计。
final class RedisDeleteKeysSheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let node: JSON
    private let onDone: () -> Void
    private let db: String
    private var plan: JSON = .null
    private var counted = ""
    private var busy = false
    private let pattern = RedisViews.monoField("", placeholder: tr("redis.deleteKeys.patternPh"))
    private let typed = RedisViews.monoField("", width: 200)
    private let scanBtn = Button(title: tr("redis.deleteKeys.scan"))
    private let run = Button(title: tr("redis.deleteKeys.run"))

    init(server: String, conn: Conn, node: JSON, onDone: @escaping () -> Void) {
        self.server = server
        self.conn = conn
        self.node = node
        self.onDone = onDone
        db = dbOf(node)
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var count: Int { plan["count"].intValue }
    private var canRun: Bool {
        plan.isObject && count > 0 && counted == pattern.stringValue && typed.stringValue.trimmingCharacters(in: .whitespaces) == String(count)
    }

    override func loadView() {
        labelWidth = 90
        if node["kind"].str == "folder" { pattern.stringValue = node["ref"]["table"].str }
        pattern.widthAnchor.constraint(equalToConstant: 300).isActive = true
        scanBtn.image = Icons.image("search", size: Theme.s(12))
        scanBtn.imagePosition = .imageLeading
        scanBtn.handler = { [weak self] in self?.scan() }
        pattern.target = self
        pattern.action = #selector(patternSubmitted)
        run.handler = { [weak self] in self?.execute() }
        dangerStyle(run, icon: "trash")
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        build(title: tr("redis.deleteKeys.title", ["db": RedisKit.dbLabel(db)]), buttons: [cancel, run])
        watch(pattern) { [weak self] _ in
            // 改了模式：之前的统计作废
            guard let self, self.plan.isObject else { return }
            self.plan = .null
            self.typed.stringValue = ""
            self.render()
        }
        watch(typed) { [weak self] _ in self?.update() }
        render()
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        view.window?.makeFirstResponder(pattern)
    }

    /// 自测：直接显示统计结果
    func showPlan(_ p: JSON, typed t: String = "") {
        _ = view
        plan = p
        counted = pattern.stringValue
        typed.stringValue = t
        render()
    }

    /// 自测：填模式
    func setPattern(_ p: String) {
        _ = view
        pattern.stringValue = p
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        row(tr("redis.deleteKeys.pattern"), hstack([pattern, scanBtn], spacing: 8))
        if plan.isObject {
            separator()
            if count > 0 {
                form.addArrangedSubview(RedisViews.noteLine(tr("redis.deleteKeys.count", ["n": Format.count(count)]), bold: true, width: 520))
            } else {
                form.addArrangedSubview(RedisViews.noteLine(tr("redis.deleteKeys.none"), icon: "info", color: .secondaryLabelColor, width: 520))
            }
            for w in plan["warnings"].stringArray { note(w) }
            let stmts = plan["statements"].stringArray
            if count > 0 && !stmts.isEmpty {
                let cmds = RedisViews.commands(stmts, maxHeight: 160)
                form.addArrangedSubview(cmds)
                cmds.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
            }
            if count > 0 {
                form.addArrangedSubview(vstack([NSTextField.label(tr("redis.deleteKeys.confirm", ["n": String(count)]), font: Theme.font), typed], spacing: 6))
            }
        }
        update()
    }

    private func update() {
        run.isEnabled = canRun && !busy
        scanBtn.isEnabled = !busy
    }

    @objc private func patternSubmitted() { scan() }

    private func scan() {
        msg.clear()
        let p = pattern.stringValue
        guard !p.trimmingCharacters(in: .whitespaces).isEmpty else { msg.show(tr("redis.deleteKeys.needPattern")); return }
        guard !busy else { return }
        busy = true
        update()
        Task {
            defer { busy = false; update() }
            do {
                plan = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("delete_keys", db: db, node: node, params: ["pattern": JSON(p)], execute: false))
                counted = p
                typed.stringValue = ""
                render()
                if count > 0 { view.window?.makeFirstResponder(typed) }
            } catch { msg.show(errorText(error)) }
        }
    }

    private func execute() {
        guard canRun, !busy else { return }
        Task {
            guard await prodConfirm(conn, view.window) else { return }
            busy = true
            update()
            defer { busy = false; update() }
            msg.clear()
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("delete_keys", db: db, node: node, params: ["pattern": JSON(counted)], execute: true))
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("explorer.actFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                Toast.success(tr("redis.deleteKeys.done"), in: parentWindow)
                dismiss()
                onDone()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 清空库

/// 清空逻辑库（同网页版 FlushDialog.vue）：打开时预览得到键数与将执行的 FLUSHDB，输入 db<库号> 确认后执行。
final class RedisFlushSheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let node: JSON
    private let onDone: () -> Void
    private let db: String
    private var plan: JSON = .null
    private var busy = false
    private var preset: JSON?
    private let typed = RedisViews.monoField("", width: 220)
    private let run = Button(title: tr("redis.flush.run"))

    /// plan 不为空时不再预览（自测）
    init(server: String, conn: Conn, node: JSON, plan: JSON? = nil, onDone: @escaping () -> Void) {
        self.server = server
        self.conn = conn
        self.node = node
        self.onDone = onDone
        db = dbOf(node)
        preset = plan
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var label: String { RedisKit.dbLabel(db) }
    private var canRun: Bool { !plan["statements"].arrayValue.isEmpty && typed.stringValue.trimmingCharacters(in: .whitespaces) == label && !busy }

    override func loadView() {
        run.handler = { [weak self] in self?.execute() }
        dangerStyle(run, icon: "trash")
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        build(title: tr("redis.flush.title", ["db": label]), buttons: [cancel, run])
        watch(typed) { [weak self] _ in self?.update() }
        if let p = preset {
            plan = p
            render()
            return
        }
        form.addArrangedSubview(NSTextField.label(tr("common.loading"), font: Theme.smallFont, color: .secondaryLabelColor))
        update()
        busy = true
        Task {
            do { plan = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("flush", db: db, node: node, params: nil, execute: false)) } catch { msg.show(errorText(error)) }
            busy = false
            render()
            view.window?.makeFirstResponder(typed)
        }
    }

    /// 自测：填确认文字
    func setTyped(_ s: String) {
        _ = view
        typed.stringValue = s
        update()
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if plan.isObject {
            form.addArrangedSubview(RedisViews.noteLine(tr("redis.flush.keys", ["db": label, "n": Format.count(plan["count"].intValue)]), color: Palette.color("danger"), bold: true, width: 480))
            for w in plan["warnings"].stringArray { note(w) }
            let stmts = plan["statements"].stringArray
            if !stmts.isEmpty {
                let cmds = RedisViews.commands(stmts, maxHeight: 120)
                form.addArrangedSubview(cmds)
                cmds.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
            }
            form.addArrangedSubview(vstack([NSTextField.label(tr("redis.flush.confirm", ["db": label]), font: Theme.font), typed], spacing: 6))
        }
        update()
    }

    private func update() { run.isEnabled = canRun }

    private func execute() {
        guard canRun else { return }
        Task {
            guard await prodConfirm(conn, view.window) else { return }
            busy = true
            update()
            defer { busy = false; update() }
            msg.clear()
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/actions", actionBody("flush", db: db, node: node, params: nil, execute: true))
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("explorer.actFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                Toast.success(tr("redis.flush.done", ["db": label]), in: parentWindow)
                dismiss()
                onDone()
            } catch { msg.show(errorText(error)) }
        }
    }
}
