import AppKit

/// 新建 / 编辑连接（网页版 modules/explorer/ConnectionDialog.vue）：连接表单按驱动 Info.form 通用渲染（常规 / SSL / SSH 隧道 / 代理 / AI / 高级），
/// 测试连接、SSH 主机指纹确认、SQLite 文件上传（经核心 file.upload）。
final class ConnectionEditor: SheetController {
    private let server: String, workspace: String
    private let conn: Conn?
    private var driver: DriverInfo?
    private let presetFolder: String
    private let tabs = NSTabView()
    private let msg = MessageBar()
    private let testBtn = Button(title: tr("conn.test"))
    private let saveBtn = Button(title: tr("common.save"), primary: true)
    private let backBtn = Button(title: tr("common.back"))
    private let name = NSTextField.input()
    private let env = NSPopUpButton()
    private let folder = NSComboBox()
    private var color = ""
    private var colorButtons: [NSButton] = []
    private var groupForms: [String: FormView] = [:]
    private var sshForm: FormView?
    private var proxyForm: FormView?
    private var hostKey = ""
    private let hostKeyLabel = NSTextField.label("", font: Theme.mono(11), color: .secondaryLabelColor)
    private let hostKeyConfirm = NSStackView()
    private var aiLevel = "read"
    private var aiButtons: [NSButton] = []
    private let aiAllow = NSTextView()
    private let readOnly = NSButton(checkboxWithTitle: tr("conn.readOnly"), target: nil, action: nil)
    private let notes = NSTextView()
    private var pendingHostKey: String?

    static func present(server: String, workspace: String, conn: Conn?, folder: String = "", window: NSWindow?) {
        Task {
            _ = try? await Store.shared.loadDrivers(server)
            ConnectionEditor(server: server, workspace: workspace, conn: conn, folder: folder).present(on: window, size: NSSize(width: 700, height: 580))
        }
    }

    init(server: String, workspace: String, conn: Conn?, folder: String) {
        self.server = server; self.workspace = workspace; self.conn = conn; self.presetFolder = folder
        super.init(nibName: nil, bundle: nil)
        if let c = conn { driver = Store.shared.server(server)?.driver(c.driver) }
    }
    required init?(coder: NSCoder) { fatalError() }

    private var secrets: Set<String> { conn?.secretsSet ?? [] }

    override func loadView() {
        let root = NSView(frame: NSRect(x: 0, y: 0, width: 700, height: 580))
        view = root
        if driver == nil { showDriverPicker() } else { showForm() }
    }

    // MARK: 选择数据库类型

    private func showDriverPicker() {
        view.removeAllSubviews()
        let drivers = Store.shared.server(server)?.drivers ?? []
        var buttons: [NSView] = []
        for d in drivers {
            let b = Button(title: d.name) { [weak self] in self?.choose(d) }
            b.image = Icons.image(Icons.driverIcon(d.id, fileBased: d.fileBased), size: 22)
            b.imagePosition = .imageAbove
            b.bezelStyle = .regularSquare
            b.translatesAutoresizingMaskIntoConstraints = false
            b.widthAnchor.constraint(equalToConstant: 130).isActive = true
            b.heightAnchor.constraint(equalToConstant: 72).isActive = true
            buttons.append(b)
        }
        let rows = stride(from: 0, to: buttons.count, by: 4).map { hstack(Array(buttons[$0..<min($0 + 4, buttons.count)]), spacing: 10) }
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let content = vstack([NSTextField.secondary(tr("conn.chooseType"))] + rows, spacing: 12)
        view.pin(layout(title: tr("conn.newTitle"), content: content, buttons: [cancel], message: msg))
    }

    private func choose(_ d: DriverInfo) {
        driver = d
        if name.stringValue.isEmpty { name.stringValue = d.name.components(separatedBy: " ").first ?? d.name }
        showForm()
    }

    // MARK: 表单

    private func showForm() {
        guard let d = driver else { return }
        view.removeAllSubviews()
        tabs.tabViewItems.forEach { tabs.removeTabViewItem($0) }
        groupForms.removeAll()
        let params = conn?.params ?? [:]
        func formFor(_ group: String) -> FormView {
            let f = FormView(fields: d.form.filter { $0.group == group }, values: params, secretsSet: secrets)
            f.customControl = { [weak self] field in field.type == "sqlite_file" ? self?.sqliteControl(f, field) : nil }
            f.build()
            groupForms[group] = f
            return f
        }
        // 常规
        name.stringValue = conn?.name ?? name.stringValue
        env.removeAllItems()
        for (v, l) in [("", tr("common.none")), ("prod", tr("explorer.env.prod")), ("test", tr("explorer.env.test")), ("dev", tr("explorer.env.dev"))] {
            env.addItem(withTitle: l); env.lastItem?.representedObject = v
        }
        if let i = ["", "prod", "test", "dev"].firstIndex(of: conn?.env ?? "") { env.selectItem(at: i) }
        folder.removeAllItems()
        folder.addItems(withObjectValues: Store.shared.server(server)?.folders[workspace] ?? [])
        folder.stringValue = conn?.folder ?? presetFolder
        color = conn?.color ?? ""
        let swatches = ["", "#d44c47", "#d9730d", "#cb912f", "#448361", "#337ea9", "#9065b0", "#c14c8a"]
        colorButtons = swatches.map { c in
            let b = ColorSwatch(color: c) { [weak self] in self?.color = c; self?.updateSwatches() }
            return b
        }
        updateSwatches()
        let top = NSGridView(views: [
            labelRow(tr("common.name"), name),
        ])
        top.column(at: 0).width = 150
        top.column(at: 0).xPlacement = .trailing
        top.columnSpacing = 10
        let basic = formFor("basic")
        let extra = NSGridView(views: [labelRow(tr("conn.env"), hstack([env, InfoButton(tr("conn.envHelp"))], spacing: 4)),
                                       labelRow(tr("conn.folder"), folder),
                                       labelRow(tr("conn.color"), hstack(colorButtons, spacing: 6))])
        extra.column(at: 0).width = 150
        extra.column(at: 0).xPlacement = .trailing
        extra.rowSpacing = 8
        extra.columnSpacing = 10
        folder.widthAnchor.constraint(equalToConstant: 240).isActive = true
        addTab(tr("conn.tabGeneral"), vstack([top, basic, extra], spacing: 8))
        if d.form.contains(where: { $0.group == "tls" }) { addTab("SSL / TLS", formFor("tls")) }
        if d.network {
            addTab(tr("conn.tabSSH"), sshView())
            addTab(tr("conn.tabProxy"), proxyView())
        }
        addTab("AI", aiView())
        let adv = formFor("advanced")
        readOnly.state = (conn?.readOnly ?? false) ? .on : .off
        notes.string = conn?.raw["notes"].str ?? ""
        addTab(tr("common.advanced"), vstack([adv, hstack([readOnly, InfoButton(tr("conn.readOnlyHelp"))], spacing: 4),
                                              NSTextField.label(tr("conn.notes"), font: Theme.font), textArea(notes, height: 70)], spacing: 10))
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        testBtn.handler = { [weak self] in self?.test() }
        testBtn.image = Icons.image("plug", size: 13)
        testBtn.imagePosition = .imageLeading
        saveBtn.handler = { [weak self] in self?.save() }
        backBtn.handler = { [weak self] in self?.driver = nil; self?.showDriverPicker() }
        var buttons: [NSView] = []
        if conn == nil { buttons.append(backBtn) }
        buttons += [testBtn, cancel, saveBtn]
        view.pin(layout(title: conn == nil ? tr("conn.newTitle") + " · " + d.name : tr("conn.editTitle"), content: tabs, buttons: buttons, message: msg))
        tabs.translatesAutoresizingMaskIntoConstraints = false
        tabs.heightAnchor.constraint(greaterThanOrEqualToConstant: 400).isActive = true
    }

    private func labelRow(_ label: String, _ v: NSView) -> [NSView] {
        let l = NSTextField.label(label + "：", font: Theme.font)
        l.alignment = .right
        return [l, v]
    }

    private func addTab(_ title: String, _ content: NSView) {
        let item = NSTabViewItem(identifier: title)
        item.label = title
        let scroll = NSScrollView()
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        let doc = FlippedView()
        doc.addSubview(content)
        content.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            content.topAnchor.constraint(equalTo: doc.topAnchor, constant: 14),
            content.leadingAnchor.constraint(equalTo: doc.leadingAnchor, constant: 14),
            content.trailingAnchor.constraint(lessThanOrEqualTo: doc.trailingAnchor, constant: -14),
            content.bottomAnchor.constraint(equalTo: doc.bottomAnchor, constant: -14),
        ])
        doc.translatesAutoresizingMaskIntoConstraints = false
        scroll.documentView = doc
        doc.widthAnchor.constraint(equalTo: scroll.contentView.widthAnchor).isActive = true
        item.view = scroll
        tabs.addTabViewItem(item)
    }

    private func textArea(_ tv: NSTextView, height: CGFloat, mono: Bool = false) -> NSView {
        tv.isRichText = false
        tv.font = mono ? Theme.mono(11.5) : Theme.font
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.textContainerInset = NSSize(width: 4, height: 4)
        tv.isVerticallyResizable = true
        tv.autoresizingMask = [.width]
        let s = NSScrollView()
        s.documentView = tv
        s.hasVerticalScroller = true
        s.borderType = .bezelBorder
        s.translatesAutoresizingMaskIntoConstraints = false
        s.heightAnchor.constraint(equalToConstant: height).isActive = true
        s.widthAnchor.constraint(equalToConstant: 520).isActive = true
        return s
    }

    private func updateSwatches() {
        for b in colorButtons { (b as? ColorSwatch)?.selected = (b as? ColorSwatch)?.hex == color }
    }

    // MARK: SSH 与代理

    private func sshView() -> NSView {
        let ssh = conn?.network["ssh"] ?? [:]
        hostKey = ssh["host_key"].str
        let auth = [["value": "password", "label": JSON(tr("auth.password"))], ["value": "key", "label": JSON(tr("conn.sshKey"))]] as [JSON]
        let fields: [JSON] = [
            ["key": "enabled", "label": JSON(tr("conn.sshEnable")), "type": "bool", "help": JSON(tr("conn.sshHelp"))],
            ["key": "host", "label": JSON(tr("conn.sshHost")), "type": "text", "show_if": ["enabled": ["true"]]],
            ["key": "port", "label": JSON(tr("conn.port")), "type": "number", "default": 22, "show_if": ["enabled": ["true"]]],
            ["key": "user", "label": JSON(tr("auth.username")), "type": "text", "show_if": ["enabled": ["true"]]],
            ["key": "auth_type", "label": JSON(tr("conn.sshAuth")), "type": "select", "options": .array(auth), "default": "password", "show_if": ["enabled": ["true"]]],
            ["key": "password", "label": JSON(tr("auth.password")), "type": "password", "secret": true, "show_if": ["enabled": ["true"], "auth_type": ["password"]]],
            ["key": "private_key", "label": JSON(tr("conn.sshKey")), "type": "textarea", "secret": true, "show_if": ["enabled": ["true"], "auth_type": ["key"]]],
            ["key": "passphrase", "label": JSON(tr("conn.sshPassphrase")), "type": "password", "secret": true, "show_if": ["enabled": ["true"], "auth_type": ["key"]]],
        ]
        let sec = Set(secrets.filter { $0.hasPrefix("ssh.") }.map { String($0.dropFirst(4)) })
        let f = FormView(fields: fields.map(FormField.init), values: ssh, secretsSet: sec)
        f.build()
        sshForm = f
        hostKeyLabel.stringValue = hostKey.isEmpty ? tr("conn.sshHostKeyNone") : hostKey
        hostKeyLabel.isSelectable = true
        let clear = Button(title: tr("common.clear")) { [weak self] in
            self?.hostKey = ""
            self?.hostKeyLabel.stringValue = tr("conn.sshHostKeyNone")
        }
        clear.controlSize = .small
        hostKeyConfirm.orientation = .vertical
        hostKeyConfirm.alignment = .leading
        hostKeyConfirm.spacing = 6
        hostKeyConfirm.isHidden = true
        let hk = hstack([NSTextField.label(tr("conn.sshHostKey") + "：", font: Theme.font), hostKeyLabel, clear, InfoButton(tr("conn.sshHostKeyHelp"))], spacing: 6)
        return vstack([f, hk, hostKeyConfirm], spacing: 10)
    }

    private func showHostKeyConfirm(fingerprint: String, keyType: String, mismatch: Bool) {
        pendingHostKey = fingerprint
        hostKeyConfirm.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let text = NSTextField.wrapping(mismatch ? tr("conn.hostKeyMismatch") : tr("conn.hostKeyFirst"), font: Theme.font,
                                        color: mismatch ? Palette.color("danger") : .labelColor, width: 520)
        let fp = NSTextField.label("\(keyType) \(fingerprint)", font: Theme.mono(11.5))
        fp.isSelectable = true
        let trust = Button(title: tr("conn.trustHostKey")) { [weak self] in
            guard let self, let k = self.pendingHostKey else { return }
            self.hostKey = k
            self.hostKeyLabel.stringValue = k
            self.hostKeyConfirm.isHidden = true
            self.test()
        }
        hostKeyConfirm.addArrangedSubview(text)
        hostKeyConfirm.addArrangedSubview(fp)
        hostKeyConfirm.addArrangedSubview(trust)
        hostKeyConfirm.isHidden = false
        if let i = tabs.tabViewItems.firstIndex(where: { ($0.identifier as? String) == tr("conn.tabSSH") }) { tabs.selectTabViewItem(at: i) }
    }

    private func proxyView() -> NSView {
        let proxy = conn?.network["proxy"] ?? [:]
        let types = [["value": "", "label": JSON(tr("conn.proxyNone"))], ["value": "socks5", "label": "SOCKS5"], ["value": "http", "label": "HTTP CONNECT"]] as [JSON]
        let fields: [JSON] = [
            ["key": "type", "label": JSON(tr("conn.proxyType")), "type": "select", "options": .array(types), "help": JSON(tr("conn.proxyHelp"))],
            ["key": "host", "label": JSON(tr("conn.proxyHost")), "type": "text", "show_if": ["type": ["socks5", "http"]]],
            ["key": "port", "label": JSON(tr("conn.port")), "type": "number", "default": 1080, "show_if": ["type": ["socks5", "http"]]],
            ["key": "username", "label": JSON(tr("auth.username") + "（" + tr("common.optional") + "）"), "type": "text", "show_if": ["type": ["socks5", "http"]]],
            ["key": "password", "label": JSON(tr("auth.password")), "type": "password", "secret": true, "show_if": ["type": ["socks5", "http"]]],
        ]
        let sec = Set(secrets.filter { $0.hasPrefix("proxy.") }.map { String($0.dropFirst(6)) })
        let f = FormView(fields: fields.map(FormField.init), values: proxy, secretsSet: sec)
        f.build()
        proxyForm = f
        return f
    }

    // MARK: AI

    private func aiView() -> NSView {
        aiLevel = conn?.raw["ai_level"].string ?? "read"
        let allowFull = Store.shared.server(server)?.bootstrap["system"]["allow_ai_full_access"].boolValue ?? false
        let levels: [(String, String, String, Bool)] = [
            ("hidden", tr("conn.ai.hidden"), tr("conn.ai.hiddenDesc"), true), ("read", tr("conn.ai.read"), tr("conn.ai.readDesc"), true),
            ("write_confirm", tr("conn.ai.writeConfirm"), tr("conn.ai.writeConfirmDesc"), true), ("write_auto", tr("conn.ai.writeAuto"), tr("conn.ai.writeAutoDesc"), true),
            ("full", tr("conn.ai.full"), tr("conn.ai.fullDesc"), allowFull),
        ]
        aiButtons = levels.map { (v, label, desc, enabled) in
            let b = NSButton(radioButtonWithTitle: label, target: self, action: #selector(aiChanged(_:)))
            b.identifier = .init(v)
            b.state = v == aiLevel ? .on : .off
            b.isEnabled = enabled
            b.toolTip = desc
            return b
        }
        let rows: [NSView] = zip(aiButtons, levels).map { (b, l) in vstack([b, NSTextField.label(l.2, font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 1) }
        aiAllow.string = conn?.raw["ai_allow"].stringArray.joined(separator: "\n") ?? ""
        return vstack([NSTextField.wrapping(tr("conn.aiIntro"), font: Theme.smallFont, color: .secondaryLabelColor, width: 560)] + rows +
                      [hstack([NSTextField.label(tr("conn.aiAllow"), font: Theme.font), InfoButton(tr("conn.aiAllowHelp"))], spacing: 4), textArea(aiAllow, height: 70, mono: true)], spacing: 8)
    }

    @objc private func aiChanged(_ b: NSButton) {
        aiLevel = b.identifier?.rawValue ?? "read"
        for x in aiButtons { x.state = x === b ? .on : .off }
    }

    // MARK: SQLite 文件（上传的文件 / 服务器白名单目录）

    private func sqliteControl(_ form: FormView, _ field: FormField) -> NSView {
        SQLiteFilePicker(server: server, workspace: workspace, form: form, field: field) { [weak self] e in self?.msg.show(e) }
    }

    // MARK: 测试与保存

    private func payload() -> JSON {
        guard let d = driver else { return [:] }
        var params = JSONObject()
        for (_, f) in groupForms { for (k, v) in f.payload().object?.pairs ?? [] { params[k] = v } }
        var body: JSON = ["name": JSON(name.stringValue), "driver": JSON(d.id), "params": .object(params), "color": JSON(color),
                          "folder": JSON(folder.stringValue.trimmingCharacters(in: .whitespaces)),
                          "env": JSON((env.selectedItem?.representedObject as? String) ?? ""), "read_only": JSON(readOnly.state == .on),
                          "ai_level": JSON(aiLevel), "ai_allow": JSON(aiAllow.string.components(separatedBy: CharacterSet(charactersIn: "\n,")).map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }),
                          "notes": JSON(notes.string)]
        if d.network {
            var ssh = sshForm?.payload() ?? [:]
            ssh["enabled"] = JSON(sshForm?.value("enabled").boolValue ?? false)
            ssh["host_key"] = JSON(hostKey)
            if ssh["port"].isNull { ssh["port"] = 22 }
            var proxy = proxyForm?.payload() ?? [:]
            if proxy["type"].isNull { proxy["type"] = "" }
            body["network"] = ["ssh": ssh, "proxy": proxy]
        }
        return body
    }

    private func test() {
        testBtn.isEnabled = false
        msg.show(tr("common.loading"), kind: "info")
        hostKeyConfirm.isHidden = true
        var body = payload()
        body["id"] = JSON(conn?.id ?? "")
        Task {
            defer { testBtn.isEnabled = true }
            do {
                let r = try await API.post(server, "/workspaces/\(workspace)/connections/test", body)
                msg.show(tr("explorer.testOk", ["product": r["server"]["product"].str, "version": r["server"]["version"].str, "ms": String(r["latency_ms"].intValue)]), kind: "success")
            } catch let e as CoreError where e.code == "ssh_host_key_unknown" || e.code == "ssh_host_key_mismatch" {
                msg.clear()
                showHostKeyConfirm(fingerprint: e.extra["fingerprint"].str, keyType: e.extra["key_type"].str, mismatch: e.code == "ssh_host_key_mismatch")
            } catch {
                msg.show(errorText(error))
            }
        }
    }

    private func save() {
        guard !name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty else { msg.show(tr("common.required") + "：" + tr("common.name")); return }
        saveBtn.isEnabled = false
        let body = payload()
        Task {
            defer { saveBtn.isEnabled = true }
            do {
                if let c = conn { _ = try await API.put(server, "/connections/\(c.id)", body) } else { _ = try await API.post(server, "/workspaces/\(workspace)/connections", body) }
                _ = try await Store.shared.loadConns(server, workspace, force: true)
                if let c = conn { Sidebar.invalidate(server: server, connection: c.id) }
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}

/// 连接颜色色块。
final class ColorSwatch: NSButton {
    let hex: String
    var selected = false { didSet { needsDisplay = true } }
    private let fn: () -> Void
    init(color: String, _ fn: @escaping () -> Void) {
        hex = color
        self.fn = fn
        super.init(frame: NSRect(x: 0, y: 0, width: 20, height: 20))
        isBordered = false
        title = ""
        target = self
        action = #selector(fire)
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: 20).isActive = true
        heightAnchor.constraint(equalToConstant: 20).isActive = true
        setAccessibilityLabel(color.isEmpty ? tr("common.none") : color)
    }
    required init?(coder: NSCoder) { fatalError() }
    @objc private func fire() { fn() }
    override func draw(_ dirtyRect: NSRect) {
        let r = bounds.insetBy(dx: 3, dy: 3)
        (NSColor(hex: hex) ?? NSColor.quaternaryLabelColor).setFill()
        NSBezierPath(ovalIn: r).fill()
        if selected {
            NSColor.labelColor.setStroke()
            let p = NSBezierPath(ovalIn: bounds.insetBy(dx: 1, dy: 1))
            p.lineWidth = 1.5
            p.stroke()
        }
    }
}

/// SQLite 文件：上传的文件（经核心 file.upload 上传到 /workspaces/{ws}/sqlite-files）、实例管理员配置的服务器白名单目录，
/// 以及（只在本机服务器）这台电脑上任意位置的文件——就地读写，参数 file_mode = local_path + path（docs/desktop.md §5.3）。
final class SQLiteFilePicker: NSStackView {
    private let server: String, workspace: String
    private let form: FormView
    private let field: FormField
    private let onError: (String) -> Void
    private let seg: SegmentBar
    private let list = NSStackView()
    private var files: [JSON] = [], dirs: [JSON] = []
    private var radios: [NSButton] = []
    private var isLocal: Bool { Store.shared.server(server)?.isLocal == true }

    init(server: String, workspace: String, form: FormView, field: FormField, onError: @escaping (String) -> Void) {
        self.server = server; self.workspace = workspace; self.form = form; self.field = field; self.onError = onError
        let local = Store.shared.server(server)?.isLocal == true
        seg = SegmentBar(items: (local ? [tr("mac.sqlite.localFile")] : []) + [tr("conn.sqliteUploaded"), tr("conn.sqliteServer")])
        super.init(frame: .zero)
        orientation = .vertical
        alignment = .leading
        spacing = 6
        list.orientation = .vertical
        list.alignment = .leading
        list.spacing = 3
        let localMode = form.value("file_mode").str == "local_path"
        if localMode {
            // 已有的本机文件连接：保存时原样带上 file_mode / path
            form.setExtra("file_mode", "local_path")
            form.setExtra("path", form.value("path"))
        }
        let base = local ? 1 : 0
        seg.selected = localMode ? 0 : (current.isEmpty ? (local ? 0 : base) : (current.hasPrefix("upload:") ? base : base + 1))
        seg.onChange = { [weak self] _ in self?.modeChanged() }
        addArrangedSubview(seg)
        addArrangedSubview(list)
        reload()
    }
    required init?(coder: NSCoder) { fatalError() }

    private var current: String { form.value(field.key).str }
    /// 当前分段：local / upload / server
    private var mode: String {
        let i = seg.selected - (isLocal ? 1 : 0)
        return i < 0 ? "local" : (i == 0 ? "upload" : "server")
    }

    private func reload() {
        Task { @MainActor in
            files = (try? await API.get(server, "/workspaces/\(workspace)/sqlite-files"))?["files"].arrayValue ?? []
            dirs = (try? await API.get(server, "/workspaces/\(workspace)/sqlite-dirs"))?["dirs"].arrayValue ?? []
            render()
        }
    }

    private func modeChanged() {
        if mode != "local" {
            form.setExtra("file_mode", .null)
            form.setExtra("path", .null)
        }
        render()
    }

    private func radio(_ title: String, _ value: String, _ detail: String) -> NSView {
        let b = NSButton(radioButtonWithTitle: title, target: self, action: #selector(picked(_:)))
        b.identifier = .init(value)
        b.state = current == value ? .on : .off
        radios.append(b)
        return hstack([b, NSTextField.label(detail, font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 6)
    }

    @objc private func picked(_ b: NSButton) {
        form.setValue(field.key, JSON(b.identifier?.rawValue ?? ""))
        for r in radios { r.state = r === b ? .on : .off }
    }

    /// 本机文件模式：选中（或新建）一个文件。
    private func useLocal(_ path: String) {
        form.setExtra("file_mode", "local_path")
        form.setExtra("path", JSON(path))
        form.setValue(field.key, .null)
        render()
    }

    @objc private func render() {
        list.arrangedSubviews.forEach { $0.removeFromSuperview() }
        radios = []
        switch mode {
        case "local":
            let path = form.value("file_mode").str == "local_path" ? form.value("path").str : ""
            let label = NSTextField.label(path.isEmpty ? tr("common.empty") : path, font: Theme.mono(11), color: path.isEmpty ? .tertiaryLabelColor : .labelColor)
            label.lineBreakMode = .byTruncatingMiddle
            label.toolTip = path
            label.isSelectable = !path.isEmpty
            let choose = Button(title: tr("mac.form.chooseFile")) { [weak self] in
                FileOps.chooseFile(types: LocalSQLite.extensions, window: self?.window) { url in self?.useLocal(LocalSQLite.canonical(url.path)) }
            }
            let create = Button(title: tr("mac.sqlite.newDatabase")) { [weak self] in self?.newDatabase() }
            for b in [choose, create] { b.controlSize = .small }
            list.addArrangedSubview(label)
            list.addArrangedSubview(hstack([choose, create, InfoButton(tr("mac.sqlite.localHint"))], spacing: 6))
        case "upload":
            for f in files { list.addArrangedSubview(radio(f["name"].str, "upload:" + f["id"].str, Format.bytes(f["size"].double))) }
            if files.isEmpty { list.addArrangedSubview(NSTextField.secondary(tr("conn.sqliteNoUploads"))) }
            let upload = Button(title: tr("conn.sqliteUpload")) { [weak self] in self?.upload() }
            upload.controlSize = .small
            list.addArrangedSubview(upload)
        default:
            if dirs.isEmpty { list.addArrangedSubview(NSTextField.wrapping(tr("conn.sqliteNoDirs"), font: Theme.smallFont, color: .secondaryLabelColor, width: 440)) }
            for d in dirs {
                list.addArrangedSubview(NSTextField.label(d["path"].str, font: Theme.mono(11), color: .secondaryLabelColor))
                if let e = d["error"].string { list.addArrangedSubview(NSTextField.label(e, font: Theme.smallFont, color: Palette.color("danger"))) }
                for f in d["files"].arrayValue {
                    let rel = String(f["path"].str.dropFirst(d["path"].str.count + 1))
                    list.addArrangedSubview(radio(rel, f["path"].str, Format.bytes(f["size"].double)))
                }
            }
        }
    }

    /// 新建空数据库：只选位置，文件由内核第一次打开时创建（已存在的文件不会被清空，直接打开它）。
    private func newDatabase() {
        let p = NSSavePanel()
        p.nameFieldStringValue = "untitled.sqlite"
        p.allow(extensions: LocalSQLite.extensions)
        let done: (NSApplication.ModalResponse) -> Void = { [weak self] r in
            guard r == .OK, let url = p.url else { return }
            MainActor.assumeIsolated { self?.useLocal(LocalSQLite.canonical(url.path)) }
        }
        if let w = window { p.beginSheetModal(for: w, completionHandler: done) } else { done(p.runModal()) }
    }

    private func upload() {
        FileOps.chooseFile(types: ["db", "sqlite", "sqlite3", "db3"], window: window) { [weak self] url in
            guard let self else { return }
            let op = Activity.shared.begin(url.lastPathComponent)
            Task { @MainActor in
                defer { Activity.shared.end(op) }
                do {
                    let r = try await Core.shared.call("file.upload", ["server": JSON(self.server), "path": JSON("/api/v1/workspaces/\(self.workspace)/sqlite-files"),
                                                                       "file": JSON(url.path), "field": "file", "op": JSON(op)])
                    self.form.setValue(self.field.key, r["ref"])
                    self.reload()
                } catch { self.onError(errorText(error)) }
            }
        }
    }
}
