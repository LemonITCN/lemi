import AppKit

/// 通知（网页版 modules/notify）：空间的通知渠道与发送记录、实例的系统邮件服务器。
enum NotifyPages {
    static func register() {
        PrefsRegistry.register(PrefsPageInfo(id: "notify-channels", group: "workspace", icon: "bell", label: "notify.channels", order: 45) { ChannelsPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "smtp", group: "admin", icon: "mail", label: "notify.smtp", order: 35) { SMTPPage() })
    }

    static func icon(_ kind: String) -> String { kind == "email" ? "mail" : (kind == "webhook" ? "link" : "bell") }
}

// MARK: - 通知渠道

/// 渠道列表（启停、测试、编辑、删除）与发送记录。查看要空间成员，修改要空间管理员。
final class ChannelsPage: PrefsPage {
    private var logs: [JSON] = []
    private var logCursor = ""
    private var loaded = false

    override func build() {
        let store = NotifyChannels.shared
        let canEdit = atLeast("admin")
        var head: [NSView] = [NSTextField.label(tr("notify.channels"), font: Theme.font(13, .semibold)), InfoButton(tr("notify.channelsIntro") + "\n\n" + tr("notify.personal")), spacer()]
        if canEdit {
            let b = Button(title: tr("notify.new"), primary: true) { [weak self] in self?.openEditor(nil) }
            b.image = Icons.image("plus", size: Theme.s(12))
            b.imagePosition = .imageLeading
            head.append(b)
        }
        addFull(hstack(head, spacing: 10))
        guard loaded else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        addFull(card(store.list.map { c in
            var sub = NotifyChannels.name(store.kind(c["kind"].str))
            if !c["url_host"].str.isEmpty { sub += " · " + c["url_host"].str }
            sub += " · " + eventsText(c)
            var trailing: [NSView] = []
            if canEdit {
                let on = NSButton(checkboxWithTitle: tr("common.enabled"), target: nil, action: nil)
                on.state = c["enabled"].boolValue ? .on : .off
                let t = ClosureTarget { [weak self, weak on] in self?.toggle(c, on?.state == .on) }
                objc_setAssociatedObject(on, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
                on.target = t
                on.action = #selector(ClosureTarget.fire(_:))
                let test = Button(title: tr("notify.test")) { [weak self] in self?.test(c) }
                test.controlSize = .small
                trailing = [on, test, IconButton(icon: "edit", tooltip: tr("common.edit")) { [weak self] in self?.openEditor(c) },
                            IconButton(icon: "trash", tooltip: tr("common.delete")) { [weak self] in self?.remove(c) }]
            }
            return listRow(icon: NotifyPages.icon(c["kind"].str), title: c["name"].str, titleColor: c["enabled"].boolValue ? .labelColor : .tertiaryLabelColor, sub: sub, trailing: trailing)
        }, empty: tr("notify.empty")))
        // 发送记录
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in Task { await self?.loadLogs(reset: true) } }
        addFull(hstack([NSTextField.label(tr("notify.logs"), font: Theme.font(13, .semibold)), spacer(), refresh], spacing: 6))
        addFull(card(logs.map { l in
            let st = l["status"].str
            let color = st == "ok" ? Palette.color("success") : (st == "failed" ? Palette.color("danger") : Palette.color("accent"))
            var sub = l["channel_name"].str + " · " + Format.time(l["created_at"].double)
            if l["attempts"].intValue > 1 { sub += " · " + tr("notify.attempts", ["n": String(l["attempts"].intValue)]) }
            let row = listRow(title: l["title"].str, sub: sub, badges: [])
            var lines: [NSView] = [hstack([Badge(tr("notify.logStatus." + st), color: color), row], spacing: 8)]
            if !l["error"].str.isEmpty { lines.append(NSTextField.label(l["error"].str, font: Theme.smallFont, color: Palette.color("danger"))) }
            return vstack(lines, spacing: 3)
        }, empty: tr("notify.logsEmpty")))
        if !logCursor.isEmpty {
            let more = Button(title: tr("backup.runs.loadMore")) { [weak self] in Task { await self?.loadLogs(reset: false) } }
            more.controlSize = .small
            add(more)
        }
    }

    private func load() async {
        do { try await NotifyChannels.shared.load(server, ws, force: true) } catch { Toast.error(error, in: view.window) }
        await loadLogs(reset: true)
    }

    private func loadLogs(reset: Bool) async {
        var q = ["limit": "30"]
        if !reset && !logCursor.isEmpty { q["cursor"] = logCursor }
        if let r = try? await API.get(server, "/workspaces/\(ws)/notify/logs", q) {
            logs = reset ? r["logs"].arrayValue : logs + r["logs"].arrayValue
            logCursor = r["next_cursor"].str
        }
        loaded = true
        rebuild()
    }

    private func eventsText(_ c: JSON) -> String {
        let ev = c["events"].stringArray
        guard !ev.isEmpty else { return tr("notify.eventsAll") }
        return ev.map { id in NotifyChannels.shared.events.first { $0["id"].str == id }.map { NotifyChannels.name($0) } ?? id }.joined(separator: L10n.lang == "en" ? ", " : "、")
    }

    private func toggle(_ c: JSON, _ on: Bool) {
        Task {
            do {
                _ = try await API.put(server, "/workspaces/\(ws)/notify/channels/\(c["id"].str)", ["name": c["name"], "kind": c["kind"], "enabled": JSON(on), "config": c["config"].isObject ? c["config"] : [:]])
                await load()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func test(_ c: JSON) {
        Task {
            do {
                let r = try await API.post(server, "/workspaces/\(ws)/notify/channels/\(c["id"].str)/test")
                Toast.success(tr("notify.testOk", ["ms": r["latency_ms"].str.isEmpty ? "0" : r["latency_ms"].str]), in: view.window)
            } catch { Toast.show(tr("notify.testFailed", ["e": errorText(error)]), kind: "error", in: view.window) }
            await loadLogs(reset: true)
        }
    }

    private func remove(_ c: JSON) {
        Task {
            guard await Dialogs.confirm(tr("common.delete"), message: tr("notify.deleteConfirm", ["name": c["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(server, "/workspaces/\(ws)/notify/channels/\(c["id"].str)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func openEditor(_ c: JSON?) {
        guard let w = view.window else { return }
        ChannelEditorSheet(server: server, workspace: ws, channel: c) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 660, height: 580))
    }
}

/// 新建 / 编辑通知渠道：类型、名称、启用、按类型渲染的配置（密钥只写不读）、订阅的事件；可以先测试再保存
final class ChannelEditorSheet: ScrollSheet {
    private let server: String, ws: String
    private let channel: JSON?
    private let onSaved: () -> Void
    private let kindPopup = NSPopUpButton()
    private let name = NSTextField.input("")
    private let enabled = NSButton(checkboxWithTitle: tr("common.enabled"), target: nil, action: nil)
    private let formBox = NSStackView()
    private var formView: FormView?
    private var events: [String]
    private let testMsg = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private var autoName = ""

    init(server: String, workspace: String, channel: JSON?, onSaved: @escaping () -> Void) {
        self.server = server; self.ws = workspace; self.channel = channel; self.onSaved = onSaved
        events = channel?["events"].stringArray ?? []
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var kind: String { (kindPopup.selectedItem?.representedObject as? String) ?? "" }

    override func loadView() {
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let test = Button(title: tr("notify.test")) { [weak self] in self?.test() }
        let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        build(title: channel == nil ? tr("notify.new") : tr("notify.edit"), buttons: [test, cancel, save])
        let store = NotifyChannels.shared
        for k in store.kinds {
            kindPopup.addItem(withTitle: NotifyChannels.name(k))
            kindPopup.lastItem?.representedObject = k["id"].str
            kindPopup.lastItem?.image = Icons.image(NotifyPages.icon(k["id"].str), size: 14)
        }
        if let c = channel, let i = kindPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == c["kind"].str }) { kindPopup.selectItem(at: i) }
        kindPopup.isEnabled = channel == nil
        kindPopup.target = self
        kindPopup.action = #selector(kindChanged)
        let info = store.kind(kind)
        var kindRow: [NSView] = [kindPopup]
        if !info["help"].str.isEmpty { kindRow.append(InfoButton(info["help"].str)) }
        row(tr("notify.kind"), hstack(kindRow, spacing: 4))
        name.stringValue = channel?["name"].str ?? NotifyChannels.name(info)
        autoName = channel == nil ? name.stringValue : ""
        name.widthAnchor.constraint(equalToConstant: 320).isActive = true
        enabled.state = channel == nil || channel?["enabled"].boolValue == true ? .on : .off
        row(tr("common.name"), hstack([name, enabled], spacing: 12))
        formBox.orientation = .vertical
        formBox.alignment = .leading
        form.addArrangedSubview(formBox)
        let evs = store.events.filter { $0["id"].str != "test" }
        let list = CheckList(items: evs.map { ($0["id"].str, NotifyChannels.name($0), "") }, selected: events, columns: 2)
        list.onChange = { [weak self, weak list] in self?.events = list?.selected ?? [] }
        row(tr("notify.events"), vstack([list, NSTextField.label(tr("notify.eventsAll"), font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 6),
            help: tr("notify.eventsHelp"), top: 1)
        form.addArrangedSubview(testMsg)
        buildForm()
    }

    @objc private func kindChanged() {
        let def = NotifyChannels.name(NotifyChannels.shared.kind(kind))
        if name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty || name.stringValue == autoName { name.stringValue = def }
        autoName = def
        buildForm()
    }

    private func buildForm() {
        formBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let f = FormView(fields: NotifyChannels.shared.kind(kind)["fields"].arrayValue.map(FormField.init), values: channel?["config"] ?? [:],
                         secretsSet: Set(channel?["secrets_set"].stringArray ?? []))
        f.keptText = tr("notify.secretKept")
        f.clearText = tr("notify.clearSecret")
        f.labelWidth = labelWidth
        formView = f
        formBox.addArrangedSubview(f)
        testMsg.stringValue = ""
    }

    private func body() -> JSON {
        ["name": JSON(name.stringValue.trimmingCharacters(in: .whitespaces)), "kind": JSON(kind), "enabled": JSON(enabled.state == .on),
         "config": formView?.payload() ?? [:], "clear": JSON(formView?.cleared ?? []), "events": JSON(events)]
    }

    private func test() {
        testMsg.stringValue = tr("common.loading")
        testMsg.textColor = .secondaryLabelColor
        Task {
            do {
                var b = body()
                b["id"] = JSON(channel?["id"].str ?? "")
                let r = try await API.post(server, "/workspaces/\(ws)/notify/channels/test", b)
                testMsg.stringValue = tr("notify.testOk", ["ms": r["latency_ms"].str.isEmpty ? "0" : r["latency_ms"].str])
                testMsg.textColor = Palette.color("success")
            } catch {
                testMsg.stringValue = tr("notify.testFailed", ["e": errorText(error)])
                testMsg.textColor = Palette.color("danger")
            }
        }
    }

    private func save() {
        guard !kind.isEmpty, !name.stringValue.trimmingCharacters(in: .whitespaces).isEmpty else { msg.show(tr("common.required")); return }
        if let miss = formView?.missingRequired() { msg.show(tr("common.required") + "：" + miss); return }
        Task {
            do {
                if let c = channel { _ = try await API.put(server, "/workspaces/\(ws)/notify/channels/\(c["id"].str)", body()) } else { _ = try await API.post(server, "/workspaces/\(ws)/notify/channels", body()) }
                NotifyChannels.shared.invalidate()
                Toast.success(tr("common.saved"), in: parentWindow)
                onSaved()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 系统邮件

/// 系统邮件服务器（实例管理员）：保存要二次验证；口令只写不读；可发测试邮件。
final class SMTPPage: PrefsPage {
    private var v: JSON = .null
    private var f: JSON = [:]
    private var to = ""

    override func build() {
        guard v.isObject else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        let configured = v["configured"].boolValue
        let passSet = v["secrets_set"].stringArray.contains("password")
        addFull(hstack([NSTextField.label(tr("notify.smtp"), font: Theme.font(13, .semibold)), InfoButton(tr("notify.smtpIntro")),
                        Badge(configured ? tr("common.enabled") : tr("notify.smtpNotSet"), color: configured ? Palette.color("success") : .secondaryLabelColor), spacer()], spacing: 6))
        let tls = popup([("ssl", tr("notify.tls.ssl")), ("starttls", tr("notify.tls.starttls")), ("none", tr("notify.tls.none"))], selected: f["tls"].string ?? "ssl") { [weak self] x in self?.f["tls"] = JSON(x) }
        add(grid([
            (tr("notify.smtpHost"), field(f["host"].str, placeholder: "smtp.example.com") { [weak self] x in self?.f["host"] = JSON(x) }),
            (tr("notify.smtpPort"), field(f["port"].str, width: 90, placeholder: "465") { [weak self] x in self?.f["port"] = JSON(Int(x) ?? 0) }),
            (tr("notify.smtpTls"), tls),
            (tr("notify.smtpFrom"), field(f["from"].str, placeholder: "Lemi <noreply@example.com>") { [weak self] x in self?.f["from"] = JSON(x) }),
            (tr("notify.smtpUser"), field(f["username"].str) { [weak self] x in self?.f["username"] = JSON(x) }),
            (tr("notify.smtpPass"), field("", secure: true, placeholder: passSet ? tr("notify.secretKept") : "") { [weak self] x in self?.f["password"] = JSON(x) }),
        ]))
        let msg = MessageBar()
        var acts: [NSView] = [Button(title: tr("common.save"), primary: true) { [weak self] in self?.save(msg) }]
        if configured { acts.append(Button(title: tr("notify.smtpClear")) { [weak self] in self?.clearAll(msg) }) }
        acts.append(msg)
        add(hstack(acts, spacing: 8))
        section(tr("notify.smtpTest"))
        let testBtn = Button(title: tr("notify.smtpTest")) { [weak self] in self?.test(msg) }
        add(hstack([field(to, width: 280, placeholder: tr("notify.smtpTestToPh")) { [weak self] x in self?.to = x }, testBtn], spacing: 8))
    }

    private func load() async {
        do {
            v = try await API.get(server, "/admin/smtp")
            f = ["host": JSON(v["host"].str), "port": v["port"].intValue > 0 ? v["port"] : "", "tls": JSON(v["tls"].string ?? "ssl"),
                 "username": JSON(v["username"].str), "password": "", "from": JSON(v["from"].str)]
        } catch { Toast.error(error, in: view.window) }
        rebuild()
    }

    private func body() -> JSON {
        var b = f
        b["port"] = JSON(f["port"].intValue)
        return b
    }

    private func save(_ msg: MessageBar) {
        guard !f["host"].str.trimmingCharacters(in: .whitespaces).isEmpty else { msg.show(tr("common.required")); return }
        Task {
            do {
                _ = try await withReauth(server) { try await API.put(self.server, "/admin/smtp", self.body()) }
                Toast.success(tr("common.saved"), in: view.window)
                v = .null
                await load()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func clearAll(_ msg: MessageBar) {
        Task {
            guard await Dialogs.confirm(tr("notify.smtpClear"), message: tr("notify.smtpClearConfirm"), ok: tr("notify.smtpClear"), danger: true, in: view.window) else { return }
            do {
                _ = try await withReauth(server) { try await API.put(self.server, "/admin/smtp", ["host": ""]) }
                v = .null
                await load()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func test(_ msg: MessageBar) {
        Task {
            do {
                var b: JSON = ["to": JSON(to.trimmingCharacters(in: .whitespaces))]
                if !f["host"].str.isEmpty { b["config"] = body() }
                _ = try await API.post(server, "/admin/smtp/test", b)
                msg.show(tr("notify.smtpSent"), kind: "success")
            } catch { msg.show(errorText(error)) }
        }
    }
}
