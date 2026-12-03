import AppKit

/// 实例管理（网页版 settings 的 admin 组）：用户、系统设置（安全策略、网络策略、查询限制）、审计（全局与空间）。
enum AdminPages {
    static func register() {
        PrefsRegistry.register(PrefsPageInfo(id: "users", group: "admin", icon: "users", label: "settings.users", order: 10) { AdminUsersPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "system", group: "admin", icon: "server", label: "settings.system", order: 20) { AdminSystemPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "audit", group: "admin", icon: "history", label: "settings.auditAll", order: 80) { AuditPage(global: true) })
        PrefsRegistry.register(PrefsPageInfo(id: "ws-audit", group: "workspace", icon: "history", label: "settings.audit", order: 90, minRole: "admin") { AuditPage(global: false) })
    }

    /// 服务器的访问地址（拼邀请链接用）：远程服务器是登录时的地址，本机是对外服务的第一个地址
    static func baseURL(_ server: String) -> String {
        guard let s = Store.shared.server(server) else { return "" }
        if s.isLocal { return Store.shared.service["urls"].stringArray.first ?? "" }
        return s.url.hasSuffix("/") ? String(s.url.dropLast()) : s.url
    }
}

// MARK: - 用户

final class AdminUsersPage: PrefsPage {
    private var users: [JSON] = []
    private var loaded = false

    override func build() {
        let create = Button(title: tr("settings.newUser"), primary: true) { [weak self] in self?.openCreate() }
        create.image = Icons.image("plus", size: Theme.s(12))
        create.imagePosition = .imageLeading
        let invite = Button(title: tr("settings.invite")) { [weak self] in self?.invite() }
        invite.image = Icons.image("link", size: Theme.s(12))
        invite.imagePosition = .imageLeading
        add(hstack([create, invite], spacing: 8))
        let me = serverInfo?.user["id"].str ?? ""
        var rows: [NSView] = []
        for u in users {
            let active = u["status"].str == "active"
            var badges: [NSView] = [Badge(u["role"].str == "admin" ? tr("settings.instanceAdmin") : tr("settings.instanceUser"),
                                          color: u["role"].str == "admin" ? Palette.color("accent") : .secondaryLabelColor)]
            if !active { badges.append(Badge(tr("common.disabled"), color: Palette.color("danger"))) }
            if u["totp_enabled"].boolValue { badges.append(Badge(tr("auth.mfaTitle"), color: Palette.color("success"))) }
            let last = u["last_login_at"].double.flatMap { $0 > 0 ? $0 : nil }.map { Format.relative($0) + (u["last_login_ip"].str.isEmpty ? "" : " · " + u["last_login_ip"].str) } ?? "—"
            let more = IconButton(icon: "more", tooltip: tr("common.more"))
            more.isEnabled = u["id"].str != me
            more.handler = { [weak self, weak more] in
                guard let self, let more else { return }
                NSMenu(items: self.menu(u)).popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
            }
            let name = u["display_name"].str.isEmpty ? u["username"].str : u["display_name"].str
            rows.append(listRow(icon: "user", title: name + "  @" + u["username"].str, titleColor: active ? .labelColor : .tertiaryLabelColor,
                                sub: tr("settings.lastLogin") + "：" + last + (u["email"].str.isEmpty ? "" : " · " + u["email"].str), badges: badges, trailing: [more]))
        }
        addFull(card(rows, empty: loaded ? tr("common.empty") : tr("common.loading")))
        if !loaded { Task { await load() } }
    }

    private func load() async {
        do { users = try await API.get(server, "/admin/users")["users"].arrayValue } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }

    private func menu(_ u: JSON) -> [NSMenuItem] {
        let id = u["id"].str
        let admin = u["role"].str == "admin", active = u["status"].str == "active"
        return [
            menuItem(tr("settings.resetPassword"), icon: "key") { [weak self] in self?.act { s in
                let r = try await s.withReauth(s.server) { try await API.post(s.server, "/admin/users/\(id)/reset-password") }
                s.showSecret(title: tr("settings.tempPassword"), note: tr("settings.shownOnce"), value: r["temp_password"].str)
            } },
            menuItem(tr("settings.resetTotp"), icon: "shield") { [weak self] in self?.act { s in
                guard await Dialogs.confirm(tr("settings.resetTotp"), message: tr("settings.resetTotpHint"), in: s.view.window) else { return }
                _ = try await s.withReauth(s.server) { try await API.post(s.server, "/admin/users/\(id)/reset-totp") }
                Toast.success(tr("common.done"), in: s.view.window)
            } },
            menuItem(admin ? tr("settings.makeUser") : tr("settings.makeAdmin"), icon: "users") { [weak self] in self?.act { s in
                _ = try await s.withReauth(s.server) { try await API.patch(s.server, "/admin/users/\(id)", ["role": admin ? "user" : "admin"]) }
                await s.load()
            } },
            menuItem(active ? tr("settings.disable") : tr("settings.enable"), icon: "lock") { [weak self] in self?.act { s in
                _ = try await API.patch(s.server, "/admin/users/\(id)", ["status": active ? "disabled" : "active"])
                await s.load()
            } },
            .separator(),
            menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.act { s in
                guard await Dialogs.confirm(tr("settings.deleteUser", ["name": u["username"].str]), ok: tr("common.delete"), danger: true, in: s.view.window) else { return }
                _ = try await s.withReauth(s.server) { try await API.del(s.server, "/admin/users/\(id)") }
                await s.load()
            } },
        ]
    }

    private func act(_ fn: @escaping (AdminUsersPage) async throws -> Void) {
        Task { do { try await fn(self) } catch { Toast.error(error, in: view.window) } }
    }

    private func invite() {
        act { s in
            let r = try await API.post(s.server, "/admin/invites", ["role": "user", "workspace_id": JSON(s.ws), "workspace_role": "member"])
            s.showSecret(title: tr("settings.inviteLink"), note: tr("settings.shownOnce"), value: AdminPages.baseURL(s.server) + r["path"].str)
        }
    }

    private func openCreate() {
        guard let w = view.window else { return }
        NewUserSheet(server: server, workspaces: serverInfo?.workspaces ?? []) { [weak self] r in
            guard let self else { return }
            Task { await self.load() }
            if !r["temp_password"].str.isEmpty { self.showSecret(title: tr("settings.tempPassword"), note: tr("settings.shownOnce"), value: r["temp_password"].str) }
        }.present(on: w, size: NSSize(width: 500, height: 360))
    }
}

/// 新建用户：用户名、显示名、邮箱、实例角色、加入的空间；建好后显示一次临时口令
final class NewUserSheet: ScrollSheet {
    private let server: String
    private let workspaces: [Workspace]
    private let onDone: (JSON) -> Void
    private let username = NSTextField.input("")
    private let displayName = NSTextField.input("")
    private let email = NSTextField.input("")
    private let role = NSPopUpButton()
    private let wsPopup = NSPopUpButton()

    init(server: String, workspaces: [Workspace], onDone: @escaping (JSON) -> Void) {
        self.server = server; self.workspaces = workspaces; self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        labelWidth = 110
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("common.create"), primary: true) { [weak self] in self?.create() }
        build(title: tr("settings.newUser"), buttons: [cancel, ok])
        for f in [username, displayName, email] { f.widthAnchor.constraint(equalToConstant: 280).isActive = true }
        row(tr("auth.username"), username)
        row(tr("auth.displayName"), displayName)
        row(tr("auth.email"), email)
        role.addItem(withTitle: tr("settings.instanceUser")); role.lastItem?.representedObject = "user"
        role.addItem(withTitle: tr("settings.instanceAdmin")); role.lastItem?.representedObject = "admin"
        row(tr("settings.instanceRole"), role)
        wsPopup.addItem(withTitle: tr("common.none")); wsPopup.lastItem?.representedObject = ""
        for w in workspaces { wsPopup.addItem(withTitle: w.name); wsPopup.lastItem?.representedObject = w.id }
        row(tr("settings.joinWorkspace"), wsPopup)
        row("", NSTextField.wrapping(tr("settings.tempPasswordHint"), font: Theme.smallFont, color: .secondaryLabelColor, width: 300))
    }

    private func create() {
        let u = username.stringValue.trimmingCharacters(in: .whitespaces)
        guard !u.isEmpty else { msg.show(tr("common.required")); return }
        Task {
            do {
                let r = try await API.post(server, "/admin/users", ["username": JSON(u), "display_name": JSON(displayName.stringValue), "email": JSON(email.stringValue),
                                                                     "role": JSON((role.selectedItem?.representedObject as? String) ?? "user"),
                                                                     "workspace_id": JSON((wsPopup.selectedItem?.representedObject as? String) ?? ""), "workspace_role": "member"])
                dismiss()
                onDone(r)
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 系统设置

final class AdminSystemPage: PrefsPage {
    private var s: JSON = .null
    private var allow = "", deny = ""
    private static let toggles = ["require_member_totp", "users_can_create_workspace", "allow_public_share", "allow_ai_full_access", "allow_private_egress"]

    override func build() {
        guard s.isObject else {
            add(NSTextField.secondary(tr("common.loading")))
            Task {
                do {
                    s = try await API.get(server, "/admin/settings")
                    allow = s["conn_allow"].stringArray.joined(separator: "\n")
                    deny = s["conn_deny"].stringArray.joined(separator: "\n")
                    rebuild()
                } catch { Toast.error(error, in: view.window) }
            }
            return
        }
        section(tr("settings.securityPolicy"))
        for k in Self.toggles {
            add(hstack([check(tr("settings.sys." + k), s[k].boolValue) { [weak self] v in self?.s[k] = JSON(v) }, InfoButton(tr("settings.sysHelp." + k))], spacing: 4))
        }
        add(grid(["session_idle_hours", "session_max_days", "audit_retention_days"].map { k in
            (tr("settings.sys." + k), numberField(s[k]) { [weak self] v in self?.s[k] = JSON(v) } as NSView)
        }))
        section(tr("settings.networkPolicy"))
        desc(tr("settings.networkPolicyHint"))
        // 标签较长：标签在上、多行输入在下
        for (label, value, ph, isAllow) in [(tr("settings.connAllow"), allow, "10.0.0.0/8", true), (tr("settings.connDeny"), deny, "127.0.0.0/8", false)] {
            let area = textArea(value, height: 80, mono: true, placeholder: ph) { [weak self] v in if isAllow { self?.allow = v } else { self?.deny = v } }
            area.widthAnchor.constraint(equalToConstant: 460).isActive = true
            add(vstack([NSTextField.label(label, font: Theme.font), area], spacing: 5))
        }
        section(tr("settings.queryLimits"))
        add(grid(["query_timeout_sec", "max_result_rows", "agent_timeout_sec", "agent_max_steps", "agent_preview_rows"].map { k in
            (tr("settings.sys." + k), numberField(s[k]) { [weak self] v in self?.s[k] = JSON(v) } as NSView)
        }))
        let msg = MessageBar()
        add(hstack([Button(title: tr("common.save"), primary: true) { [weak self] in self?.save(msg) }, msg], spacing: 10))
    }

    private func save(_ msg: MessageBar) {
        var body = s
        let split = { (t: String) in JSON(t.components(separatedBy: .whitespacesAndNewlines).filter { !$0.isEmpty }.map { JSON($0) }) }
        body["conn_allow"] = split(allow)
        body["conn_deny"] = split(deny)
        for k in ["session_idle_hours", "session_max_days", "audit_retention_days", "query_timeout_sec", "agent_timeout_sec", "max_result_rows", "agent_max_steps", "agent_preview_rows"] {
            body[k] = JSON(body[k].intValue)
        }
        Task {
            do {
                s = try await withReauth(server) { try await API.put(self.server, "/admin/settings", body) }
                await Store.shared.refreshBootstrap(server)
                msg.show(tr("common.saved"), kind: "success")
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 审计

/// 审计日志：按关键字、来源、操作筛选，往前翻页；导出 CSV（同样的筛选条件，经核心写到本机文件）。
final class AuditPage: PrefsPage {
    private let global: Bool
    private var entries: [JSON] = []
    private var done = false
    private var loading = false
    private var q = "", source = "", action = ""
    private let listBox = NSStackView()
    private let debounce = Debouncer(ms: 300)

    init(global: Bool) { self.global = global; super.init(nibName: nil, bundle: nil) }
    required init?(coder: NSCoder) { fatalError() }

    private var base: String { global ? "/admin/audit" : "/workspaces/\(ws)/audit" }

    override func build() {
        let search = field(q, width: 220, placeholder: tr("common.search")) { [weak self] v in
            self?.q = v
            self?.debounce.call { Task { await self?.load(more: false) } }
        }
        let sources = [("", tr("settings.allSources"))] + ["ui", "grid", "agent", "mcp", "task", "system", "cli"].map { ($0, tr("settings.sources." + $0)) }
        let src = popup(sources, selected: source) { [weak self] v in self?.source = v; Task { await self?.load(more: false) } }
        let acts = [("", tr("settings.allActions")), ("sql.", "SQL"), ("auth.", tr("settings.actAuth")), ("connection.", tr("settings.actConn")),
                    ("backup.", tr("settings.actBackup")), ("user.", tr("settings.actUser")), ("workspace.", tr("settings.actWs"))]
        let act = popup(acts, selected: action) { [weak self] v in self?.action = v; Task { await self?.load(more: false) } }
        for p in [src, act] { p.controlSize = .small }
        let export = Button(title: tr("mac.audit.exportCSV")) { [weak self] in self?.exportCSV() }
        export.image = Icons.image("download", size: Theme.s(12))
        export.imagePosition = .imageLeading
        addFull(hstack([search, src, act, spacer(), export], spacing: 8))
        listBox.orientation = .vertical
        listBox.alignment = .leading
        listBox.spacing = 10
        addFull(listBox)
        Task { await load(more: false) }
    }

    private func query(more: Bool) -> [String: String] {
        var p = ["limit": "100"]
        if !q.isEmpty { p["q"] = q }
        if !source.isEmpty { p["source"] = source }
        if !action.isEmpty { p["action"] = action }
        if more, let last = entries.last { p["before"] = last["id"].str }
        return p
    }

    private func load(more: Bool) async {
        guard !loading else { return }
        loading = true
        do {
            let r = try await API.get(server, base, query(more: more))["entries"].arrayValue
            entries = more ? entries + r : r
            done = r.count < 100
        } catch { Toast.error(error, in: view.window) }
        loading = false
        renderList()
    }

    private func detail(_ e: JSON) -> String {
        guard let d = try? JSON.parse(e["detail"].str), d.isObject else { return "" }
        if let sql = d["sql"].string, !sql.isEmpty { return sql }
        return (d.object?.pairs.isEmpty ?? true) ? "" : d.encoded()
    }

    private func renderList() {
        listBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        var rows: [NSView] = []
        for e in entries {
            let ok = e["ok"].bool ?? true
            var top: [NSView] = [NSTextField.label(Format.time(e["at"].double), font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .tertiaryLabelColor),
                                 Badge(L10n.has("settings.sources." + e["source"].str) ? tr("settings.sources." + e["source"].str) : e["source"].str, color: .secondaryLabelColor),
                                 NSTextField.label(e["action"].str, font: Theme.boldFont, color: ok ? .labelColor : Palette.color("danger"))]
            if !e["target"].str.isEmpty {
                let t = NSTextField.label(e["target"].str, font: Theme.font, color: .secondaryLabelColor)
                t.lineBreakMode = .byTruncatingTail
                t.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
                top.append(t)
            }
            top += [spacer(), NSTextField.label(e["username"].str.isEmpty ? "—" : e["username"].str, font: Theme.smallFont, color: .secondaryLabelColor),
                    NSTextField.label(e["ip"].str, font: Theme.mono(11), color: .tertiaryLabelColor)]
            var lines: [NSView] = [hstack(top, spacing: 8)]
            let d = detail(e)
            if !d.isEmpty {
                let code = NSTextField.label(d, font: Theme.mono(11), color: .secondaryLabelColor)
                code.isSelectable = true
                code.lineBreakMode = .byTruncatingTail
                code.maximumNumberOfLines = 3
                code.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
                lines.append(code)
            }
            if !e["error"].str.isEmpty { lines.append(NSTextField.label(e["error"].str, font: Theme.smallFont, color: Palette.color("danger"))) }
            let v = vstack(lines, spacing: 3)
            for x in lines { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
            rows.append(v)
        }
        let c = card(rows, empty: loading ? tr("common.loading") : tr("common.empty"))
        listBox.addArrangedSubview(c)
        c.translatesAutoresizingMaskIntoConstraints = false
        c.widthAnchor.constraint(equalTo: listBox.widthAnchor).isActive = true
        if !done && !entries.isEmpty {
            let more = Button(title: tr("common.more")) { [weak self] in Task { await self?.load(more: true) } }
            more.controlSize = .small
            listBox.addArrangedSubview(more)
        }
    }

    /// 导出 CSV：同样的筛选条件（不分页），核心调接口写到选好的文件
    private func exportCSV() {
        let p = NSSavePanel()
        p.nameFieldStringValue = "lemi-audit-\(Format.time(Date().timeIntervalSince1970 * 1000).prefix(10)).csv"
        p.allow(extensions: ["csv"])
        let path = base + "/export.csv"
        var query = self.query(more: false)
        query["limit"] = nil
        let server = self.server
        let win = view.window
        let run: (URL) -> Void = { dest in
            Task {
                do {
                    _ = try await Core.shared.call("file.api_to_file", ["server": JSON(server), "method": "GET", "path": JSON(path),
                                                                         "query": JSON(query.mapValues { JSON($0) }), "dest": JSON(dest.path)])
                    Toast.success(tr("dataio.exportStarted", ["file": dest.lastPathComponent]), in: win)
                } catch { Toast.error(error, in: win) }
            }
        }
        if let w = win {
            p.beginSheetModal(for: w) { r in if r == .OK, let u = p.url { MainActor.assumeIsolated { run(u) } } }
        } else if p.runModal() == .OK, let u = p.url { run(u) }
    }
}
