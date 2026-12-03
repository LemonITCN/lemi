import AppKit

/// AI 相关设置（网页版 modules/agent/settings）：个人指令、MCP 接入与访问令牌、空间的 AI 设置、模型供应商（实例管理员）。
enum AISettingsPages {
    static func register() {
        PrefsRegistry.register(PrefsPageInfo(id: "ai-me", group: "account", icon: "assistant", label: "agent.settings.me", order: 40) { AIPersonalPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "mcp", group: "account", icon: "plug", label: "agent.settings.mcp", order: 50) { MCPPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "ai-workspace", group: "workspace", icon: "assistant", label: "agent.settings.workspace", order: 40) { AIWorkspacePage() })
        PrefsRegistry.register(PrefsPageInfo(id: "ai-providers", group: "admin", icon: "sparkle", label: "agent.settings.providers", order: 30) { ProvidersPage() })
    }

    /// 授权档位（MCP 授权、访问令牌、定时任务共用）：从低到高
    static let levels = ["hidden", "read", "write_auto", "full"]
}

// MARK: - 个人指令

final class AIPersonalPage: PrefsPage {
    private var text: String?

    override func build() {
        section(tr("agent.me.instructions"))
        desc(tr("agent.me.instructionsDesc"))
        guard let t = text else {
            Task {
                do { text = try await API.get(server, "/me/ai")["instructions"].str } catch { text = ""; Toast.error(error, in: view.window) }
                rebuild()
            }
            return
        }
        let count = NSTextField.label("\(t.count) / 8000", font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .regular), color: .tertiaryLabelColor)
        let area = textArea(t, height: 180, placeholder: tr("agent.me.placeholder")) { [weak self] v in
            self?.text = String(v.prefix(8000))
            count.stringValue = "\(min(v.count, 8000)) / 8000"
        }
        addFull(area)
        let msg = MessageBar()
        add(hstack([Button(title: tr("common.save"), primary: true) { [weak self] in
            guard let self else { return }
            Task {
                do { _ = try await API.put(self.server, "/me/ai", ["instructions": JSON(self.text ?? "")]); msg.show(tr("common.saved"), kind: "success") } catch { msg.show(errorText(error)) }
            }
        }, count, msg], spacing: 10))
    }
}

// MARK: - MCP 与访问令牌

/// MCP 接入（各客户端的配置片段）、个人访问令牌、已授权的应用。
final class MCPPage: PrefsPage {
    private var cfg: JSON = .null
    private var tokens: [JSON] = []
    private var grants: [JSON] = []
    private var loaded = false
    private var client = ""
    private var auth = "oauth"

    override func build() {
        guard loaded else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        section(tr("agent.mcp.connect"))
        desc(tr("agent.mcp.connectDesc"))
        if cfg.isObject {
            let url = NSTextField.label(cfg["url"].str, font: Theme.mono(12))
            url.isSelectable = true
            let copyURL = IconButton(icon: "copy", tooltip: tr("common.copy")) { [cfg] in Clipboard.copy(cfg["url"].str) }
            let clients = cfg["clients"].arrayValue
            if client.isEmpty || !clients.contains(where: { $0["id"].str == client }) { client = clients.first?["id"].str ?? "" }
            let cBar = SegmentBar(items: clients.map { $0["name"].str }, selected: clients.firstIndex { $0["id"].str == client } ?? 0)
            cBar.onChange = { [weak self] i in self?.client = clients[i]["id"].str; self?.rebuild() }
            let aBar = SegmentBar(items: [tr("agent.mcp.byOAuth"), tr("agent.mcp.byToken")], selected: auth == "oauth" ? 0 : 1)
            aBar.onChange = { [weak self] i in self?.auth = i == 0 ? "oauth" : "token"; self?.rebuild() }
            var rows: [NSView] = [hstack([url, copyURL, spacer()], spacing: 6), hstack([cBar, spacer(), aBar], spacing: 8)]
            if let snip = clients.first(where: { $0["id"].str == client }) {
                if !snip["file"].str.isEmpty { rows.append(NSTextField.label(snip["file"].str, font: Theme.mono(11), color: .secondaryLabelColor)) }
                let code = NSTextField.label(snip[auth].str, font: Theme.mono(11.5))
                code.isSelectable = true
                code.maximumNumberOfLines = 0
                code.lineBreakMode = .byCharWrapping
                code.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
                let text = snip[auth].str
                let copy = IconButton(icon: "copy", tooltip: tr("common.copy")) { Clipboard.copy(text) }
                rows.append(hstack([code, copy], spacing: 6, align: .top))
            }
            addFull(card(rows))
        }
        // 访问令牌
        section(tr("agent.mcp.tokens"))
        desc(tr("agent.mcp.tokensDesc"))
        addFull(card(tokens.map { g in
            listRow(icon: "key", title: g["name"].str, titleColor: g["expired"].boolValue ? Palette.color("danger") : .labelColor, sub: [g["token_hint"].str, g["workspace_name"].str, levelsText(g["levels"]),
                                                             tr("agent.mcp.expires") + "：" + (g["expires_at"].double.map { String(Format.time($0).prefix(10)) } ?? tr("agent.mcp.never")),
                                                             tr("agent.mcp.lastUsed") + "：" + (g["last_used_at"].double.map { Format.relative($0) } ?? "—")].filter { !$0.isEmpty }.joined(separator: " · "),
                    trailing: [revokeButton("tokens", g)])
        }, empty: tr("agent.mcp.noTokens")))
        let newToken = Button(title: tr("agent.mcp.newToken")) { [weak self] in self?.openCreate() }
        newToken.image = Icons.image("plus", size: Theme.s(12))
        newToken.imagePosition = .imageLeading
        add(newToken)
        // 已授权的应用
        section(tr("agent.mcp.grants"))
        addFull(card(grants.map { g in
            listRow(icon: "plug", title: g["name"].str, sub: [g["workspace_name"].str, levelsText(g["levels"]),
                                                              tr("agent.mcp.authorizedAt") + "：" + String(Format.time(g["created_at"].double).prefix(10)),
                                                              tr("agent.mcp.lastUsed") + "：" + (g["last_used_at"].double.map { Format.relative($0) } ?? "—")].joined(separator: " · "),
                    trailing: [revokeButton("grants", g)])
        }, empty: tr("agent.mcp.noGrants")))
    }

    private func load() async {
        do {
            async let c = API.get(server, "/me/mcp/config")
            async let t = API.get(server, "/me/mcp/tokens")
            async let g = API.get(server, "/me/mcp/grants")
            let (cr, tk, gr) = try await (c, t, g)
            cfg = cr
            tokens = tk["tokens"].arrayValue
            grants = gr["grants"].arrayValue
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }

    private func levelsText(_ levels: JSON) -> String {
        tr("agent.mcp.connsN", ["n": String((levels.object?.pairs ?? []).filter { $0.1.str != "hidden" }.count)])
    }

    private func revokeButton(_ kind: String, _ g: JSON) -> NSView {
        let b = Button(title: tr("agent.mcp.revoke")) { [weak self] in
            guard let self else { return }
            Task {
                let title = kind == "tokens" ? tr("agent.mcp.revokeToken") : tr("agent.mcp.revokeGrant")
                guard await Dialogs.confirm(title, message: tr("agent.mcp.revokeConfirm", ["name": g["name"].str]), ok: tr("agent.mcp.revoke"), danger: true, in: self.view.window) else { return }
                do { _ = try await API.del(self.server, "/me/mcp/\(kind)/\(g["id"].str)"); await self.load() } catch { Toast.error(error, in: self.view.window) }
            }
        }
        b.controlSize = .small
        return b
    }

    private func openCreate() {
        guard let w = view.window else { return }
        NewTokenSheet(server: server, workspaces: serverInfo?.workspaces ?? [], ws: ws) { [weak self] token in
            guard let self else { return }
            Task { await self.load() }
            self.showSecret(title: tr("agent.mcp.tokenCreated"), note: tr("agent.mcp.tokenOnce"), value: token)
        }.present(on: w, size: NSSize(width: 560, height: 520))
    }
}

/// 每个连接的授权档位：只能选不高于上限的档位（访问令牌、定时任务共用）
final class GrantLevelsView: NSStackView {
    private(set) var levels: [String: String] = [:]

    func set(choices: [JSON], levels: [String: String]) {
        self.levels = levels
        arrangedSubviews.forEach { $0.removeFromSuperview() }
        orientation = .vertical
        alignment = .leading
        spacing = 6
        if choices.isEmpty { addArrangedSubview(NSTextField.secondary(tr("agent.noVisibleConns"))) }
        for c in choices {
            let id = c["id"].str
            let maxI = AISettingsPages.levels.firstIndex(of: c["max_level"].str) ?? 0
            let p = NSPopUpButton()
            p.controlSize = .small
            for l in AISettingsPages.levels.prefix(maxI + 1) { p.addItem(withTitle: tr("agent.level." + l)); p.lastItem?.representedObject = l }
            if let i = p.itemArray.firstIndex(where: { ($0.representedObject as? String) == (levels[id] ?? "hidden") }) { p.selectItem(at: i) }
            let t = ClosureTarget { [weak self, weak p] in self?.levels[id] = (p?.selectedItem?.representedObject as? String) ?? "hidden" }
            objc_setAssociatedObject(p, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
            p.target = t
            p.action = #selector(ClosureTarget.fire(_:))
            var v: [NSView] = [NSTextField.label(c["name"].str, font: Theme.font)]
            if c["env"].str == "prod" { v.append(Badge(tr("agent.prodTag"), color: Palette.color("danger"))) }
            let name = hstack(v, spacing: 6)
            name.translatesAutoresizingMaskIntoConstraints = false
            name.widthAnchor.constraint(equalToConstant: 240).isActive = true
            addArrangedSubview(hstack([name, p], spacing: 8))
        }
    }
}

/// 新建访问令牌：名称、有效期、空间、每个连接的档位；建好后显示一次令牌
final class NewTokenSheet: ScrollSheet {
    private let server: String
    private let workspaces: [Workspace]
    private var ws: String
    private let onDone: (String) -> Void
    private let name = NSTextField.input("", placeholder: tr("agent.mcp.namePh"))
    private let expires = NSPopUpButton()
    private let wsPopup = NSPopUpButton()
    private let levels = GrantLevelsView()

    init(server: String, workspaces: [Workspace], ws: String, onDone: @escaping (String) -> Void) {
        self.server = server; self.workspaces = workspaces; self.ws = ws.isEmpty ? (workspaces.first?.id ?? "") : ws; self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        labelWidth = 110
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("common.create"), primary: true) { [weak self] in self?.create() }
        build(title: tr("agent.mcp.newToken"), buttons: [cancel, ok])
        name.widthAnchor.constraint(equalToConstant: 300).isActive = true
        row(tr("common.name"), name)
        for d in [7, 30, 90, 365, 0] {
            expires.addItem(withTitle: d == 0 ? tr("agent.mcp.never") : tr("agent.mcp.days", n: d))
            expires.lastItem?.tag = d
        }
        expires.selectItem(withTag: 90)
        row(tr("agent.mcp.expires"), expires)
        for w in workspaces { wsPopup.addItem(withTitle: w.name); wsPopup.lastItem?.representedObject = w.id }
        if let i = wsPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == ws }) { wsPopup.selectItem(at: i) }
        wsPopup.target = self
        wsPopup.action = #selector(wsChanged)
        row(tr("agent.mcp.workspace"), wsPopup)
        row(tr("agent.mcp.levels"), levels, help: tr("agent.mcp.levelsHint"), top: 2)
        Task { await loadChoices() }
    }

    @objc private func wsChanged() {
        ws = (wsPopup.selectedItem?.representedObject as? String) ?? ""
        Task { await loadChoices() }
    }

    private func loadChoices() async {
        guard !ws.isEmpty else { return }
        do {
            let r = try await API.get(server, "/me/mcp/choices", ["workspace": ws])
            let choices = r["connections"].arrayValue
            levels.set(choices: choices, levels: Dictionary(uniqueKeysWithValues: choices.map { ($0["id"].str, $0["max_level"].str == "hidden" ? "hidden" : "read") }))
        } catch { msg.show(errorText(error)) }
    }

    private func create() {
        let n = name.stringValue.trimmingCharacters(in: .whitespaces)
        guard !n.isEmpty, !ws.isEmpty else { msg.show(tr("common.required")); return }
        Task {
            do {
                let body: JSON = ["name": JSON(n), "workspace_id": JSON(ws), "levels": JSON(levels.levels.mapValues { JSON($0) }), "expires_days": JSON(expires.selectedTag())]
                let r = try await reauth { try await API.post(self.server, "/me/mcp/tokens", body) }
                dismiss()
                onDone(r["token"].str)
            } catch { msg.show(errorText(error)) }
        }
    }

    /// 敏感操作的二次验证（同偏好设置页的 withReauth）
    private func reauth<T>(_ fn: () async throws -> T) async throws -> T {
        do { return try await fn() } catch let e as CoreError where e.code == "reauth_required" {
            guard let pw = await Dialogs.prompt(tr("auth.reauthTitle"), message: tr("auth.reauthHint"), in: view.window) else { throw e }
            let isCode = pw.count <= 8 && pw.allSatisfy { $0.isNumber }
            _ = try await API.post(server, "/me/reauth", isCode ? ["code": JSON(pw)] : ["password": JSON(pw)])
            return try await fn()
        }
    }
}

// MARK: - 空间的 AI 设置

/// 启用哪些模型（不勾表示全部可用）、空间默认模型、空间约定（放进每个会话的系统提示）。查看所有人可见，修改要空间管理员。
final class AIWorkspacePage: PrefsPage {
    private var all: [JSON] = []
    private var enabled: [String] = []
    private var restrict = false
    private var def = ""
    private var instructions = ""
    private var loaded = false

    override func build() {
        guard loaded else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        let canEdit = atLeast("admin")
        section(tr("agent.ws.models"))
        desc(tr("agent.ws.modelsHint"))
        let r = check(tr("agent.ws.restrict"), restrict) { [weak self] v in self?.restrict = v; self?.rebuild() }
        r.isEnabled = canEdit
        add(r)
        if restrict {
            let list = CheckList(items: all.map { ($0["ref"].str, $0["name"].str, $0["provider_name"].str) }, selected: enabled, columns: all.count > 8 ? 2 : 1)
            list.onChange = { [weak self, weak list] in self?.enabled = list?.selected ?? [] }
            for case let b as NSButton in list.arrangedSubviews { b.isEnabled = canEdit }
            addFull(card([list], empty: tr("agent.noModels")))
        }
        section(tr("agent.ws.default"))
        let p = popup([("", tr("agent.ws.followInstance"))] + all.map { ($0["ref"].str, $0["provider_name"].str + " · " + $0["name"].str) }, selected: def) { [weak self] v in self?.def = v }
        p.isEnabled = canEdit
        add(p)
        section(tr("agent.ws.instructions"))
        desc(tr("agent.ws.instructionsDesc"))
        addFull(textArea(instructions, height: 160, placeholder: tr("agent.ws.placeholder"), editable: canEdit) { [weak self] v in self?.instructions = String(v.prefix(8000)) })
        if canEdit {
            let msg = MessageBar()
            add(hstack([Button(title: tr("common.save"), primary: true) { [weak self] in
                guard let self else { return }
                Task {
                    do {
                        _ = try await API.put(self.server, "/workspaces/\(self.ws)/ai/settings",
                                              ["models": JSON(self.restrict ? self.enabled : []), "default_model": JSON(self.def), "instructions": JSON(self.instructions)])
                        msg.show(tr("common.saved"), kind: "success")
                    } catch { msg.show(errorText(error)) }
                }
            }, msg], spacing: 10))
        }
    }

    private func load() async {
        do {
            async let s = API.get(server, "/workspaces/\(ws)/ai/settings")
            async let m = API.get(server, "/workspaces/\(ws)/ai/models", ["all": "1"])
            let (sr, mr) = try await (s, m)
            enabled = sr["models"].stringArray
            restrict = !enabled.isEmpty
            def = sr["default_model"].str
            instructions = sr["instructions"].str
            all = mr["models"].arrayValue
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }
}

// MARK: - 模型供应商

/// 实例管理员：模型供应商（OpenCode Go 与自定义）与实例默认模型。密钥只写不读。
final class ProvidersPage: PrefsPage {
    private var providers: [JSON] = []
    private var protocols = ["chat-completions", "messages", "responses"]
    private var defaultModel = ""
    private var allModels: [(String, String)] = []
    private var loaded = false

    override func build() {
        section(tr("agent.prov.title"))
        desc(tr("agent.prov.desc"))
        guard loaded else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        addFull(card(providers.map { p in
            let custom = p["kind"].str == "custom"
            let sub = custom ? p["base_url"].str + " · " + (p["auto_models"].boolValue ? tr("agent.prov.autoModels") : tr("agent.prov.modelsN", ["n": String(p["models"].arrayValue.count)]))
                : (p["api_key"]["set"].boolValue ? tr("agent.prov.keySet") : tr("agent.prov.keyMissing"))
            let on = NSButton(checkboxWithTitle: tr("common.enabled"), target: nil, action: nil)
            on.state = p["enabled"].boolValue ? .on : .off
            let t = ClosureTarget { [weak self] in self?.toggle(p) }
            objc_setAssociatedObject(on, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
            on.target = t
            on.action = #selector(ClosureTarget.fire(_:))
            let edit = IconButton(icon: "edit", tooltip: tr("common.edit")) { [weak self] in self?.openEdit(p, kind: p["kind"].str) }
            let del = IconButton(icon: "trash", tooltip: tr("common.delete")) { [weak self] in self?.remove(p) }
            return listRow(icon: custom ? "server" : "cloud", title: p["name"].str, titleColor: p["enabled"].boolValue ? .labelColor : .tertiaryLabelColor, sub: sub,
                           badges: [Badge(custom ? p["protocol"].str : "OpenCode Go", color: .secondaryLabelColor)], trailing: [on, edit, del])
        }, empty: tr("agent.prov.none")))
        var adds: [NSView] = []
        if !providers.contains(where: { $0["kind"].str == "opencode-go" }) {
            adds.append(Button(title: tr("agent.prov.addOpenCode")) { [weak self] in self?.openEdit(nil, kind: "opencode-go") })
        }
        adds.append(Button(title: tr("agent.prov.addCustom")) { [weak self] in self?.openEdit(nil, kind: "custom") })
        add(hstack(adds, spacing: 8))
        section(tr("agent.prov.default"))
        desc(tr("agent.prov.defaultHint"))
        let msg = MessageBar()
        let p = popup([("", tr("agent.prov.autoPick"))] + allModels, selected: defaultModel) { [weak self] v in self?.defaultModel = v }
        add(hstack([p, Button(title: tr("common.save"), primary: true) { [weak self] in
            guard let self else { return }
            Task {
                do { _ = try await API.put(self.server, "/admin/ai/settings", ["default_model": JSON(self.defaultModel)]); msg.show(tr("common.saved"), kind: "success") } catch { msg.show(errorText(error)) }
            }
        }, msg], spacing: 8))
    }

    private func load() async {
        do {
            let r = try await API.get(server, "/admin/ai")
            providers = r["providers"].arrayValue
            if !r["protocols"].arrayValue.isEmpty { protocols = r["protocols"].stringArray }
            defaultModel = r["default_model"].str
            var models: [(String, String)] = []
            for p in providers where p["enabled"].boolValue {
                guard let m = try? await API.get(server, "/admin/ai/providers/\(p["id"].str)/models") else { continue }
                for x in m["models"].arrayValue where x["type"].str != "embedding" {
                    models.append((p["id"].str + "/" + x["id"].str, p["name"].str + " · " + (x["name"].str.isEmpty ? x["id"].str : x["name"].str)))
                }
            }
            allModels = models
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }

    private func toggle(_ p: JSON) {
        var b = p
        b["api_key"] = ""
        b["enabled"] = JSON(!p["enabled"].boolValue)
        Task {
            do { _ = try await API.put(server, "/admin/ai/providers/\(p["id"].str)", b); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func remove(_ p: JSON) {
        Task {
            guard await Dialogs.confirm(tr("agent.prov.deleteTitle"), message: tr("agent.prov.deleteConfirm", ["name": p["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(server, "/admin/ai/providers/\(p["id"].str)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func openEdit(_ p: JSON?, kind: String) {
        guard let w = view.window else { return }
        ProviderSheet(server: server, provider: p, kind: kind, protocols: protocols) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 680, height: 600))
    }
}

/// 新建 / 编辑模型供应商：名称、密钥（只写不读）、自定义供应商的地址、协议、自动获取模型或手填模型表；可先测试
final class ProviderSheet: ScrollSheet {
    private let server: String
    private let provider: JSON?
    private let kind: String
    private let protocols: [String]
    private let onSaved: () -> Void
    private let name = NSTextField.input("")
    private let key = NSTextField.input("", secure: true)
    private let baseURL = NSTextField.input("")
    private let proto = NSPopUpButton()
    private let auto = NSButton(checkboxWithTitle: tr("agent.prov.autoModels"), target: nil, action: nil)
    private var models: [JSON] = []
    private let modelsBox = NSStackView()
    private let testModel = NSTextField.input("", placeholder: tr("agent.prov.testModel"))
    private let testResult = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    init(server: String, provider: JSON?, kind: String, protocols: [String], onSaved: @escaping () -> Void) {
        self.server = server; self.provider = provider; self.kind = provider?["kind"].string ?? kind; self.protocols = protocols; self.onSaved = onSaved
        models = provider?["models"].arrayValue ?? []
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var custom: Bool { kind == "custom" }

    override func loadView() {
        labelWidth = 120
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        let title = provider != nil ? tr("agent.prov.edit") : (custom ? tr("agent.prov.addCustom") : tr("agent.prov.addOpenCode"))
        build(title: title, buttons: [cancel, save])
        let p = provider ?? .null
        name.stringValue = p["name"].string ?? (custom ? "" : "OpenCode Go")
        key.placeholderString = p["api_key"]["set"].boolValue ? tr("agent.prov.keyKeep") : ""
        baseURL.stringValue = p["base_url"].str
        baseURL.font = Theme.mono(12)
        for f in [name, key, baseURL] { f.widthAnchor.constraint(equalToConstant: 380).isActive = true }
        row(tr("common.name"), name)
        row(tr("agent.prov.key"), key, help: tr("agent.prov.keyHint"))
        if custom {
            baseURL.placeholderString = "https://api.example.com/v1"
            row(tr("agent.prov.baseUrl"), baseURL)
            for x in protocols { proto.addItem(withTitle: tr("agent.prov.proto." + x.replacingOccurrences(of: "-", with: "_"))); proto.lastItem?.representedObject = x }
            if let i = proto.itemArray.firstIndex(where: { ($0.representedObject as? String) == (p["protocol"].string ?? "chat-completions") }) { proto.selectItem(at: i) }
            row(tr("agent.prov.protocol"), proto)
            auto.state = p["auto_models"].boolValue ? .on : .off
            row("", hstack([auto, InfoButton(tr("agent.prov.autoModelsHint"))], spacing: 4))
            modelsBox.orientation = .vertical
            modelsBox.alignment = .leading
            modelsBox.spacing = 5
            let addBtn = Button(title: tr("common.add")) { [weak self] in
                self?.models.append(["id": "", "name": "", "context": 128000, "max_output": 16000, "vision": false])
                self?.renderModels()
            }
            addBtn.controlSize = .small
            row(tr("agent.prov.models"), vstack([modelsBox, addBtn], spacing: 6), top: 4)
            renderModels()
        } else {
            baseURL.placeholderString = "https://opencode.ai/zen/go/v1/models"
            row(tr("agent.prov.modelsUrl"), baseURL)
        }
        testModel.widthAnchor.constraint(equalToConstant: 220).isActive = true
        testResult.maximumNumberOfLines = 3
        testResult.preferredMaxLayoutWidth = 300
        let test = Button(title: tr("common.test")) { [weak self] in self?.test() }
        row("", hstack([testModel, test, testResult], spacing: 8))
    }

    /// 自定义供应商的模型表：ID、名称、上下文长度、是否看图
    private func renderModels() {
        modelsBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if !models.isEmpty {
            modelsBox.addArrangedSubview(hstack([head(tr("agent.prov.modelId"), 170), head(tr("common.name"), 150), head(tr("agent.prov.ctx"), 80), head(tr("agent.prov.vision"), 40)], spacing: 6))
        }
        for (i, m) in models.enumerated() {
            let id = cell(m["id"].str, 170, mono: true) { [weak self] v in self?.models[i]["id"] = JSON(v) }
            let nm = cell(m["name"].str, 150) { [weak self] v in self?.models[i]["name"] = JSON(v) }
            let ctx = cell(m["context"].str, 80) { [weak self] v in self?.models[i]["context"] = JSON(Int(v) ?? 0) }
            let vis = NSButton(checkboxWithTitle: "", target: nil, action: nil)
            vis.state = m["vision"].boolValue ? .on : .off
            let t = ClosureTarget { [weak self, weak vis] in self?.models[i]["vision"] = JSON(vis?.state == .on) }
            objc_setAssociatedObject(vis, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
            vis.target = t
            vis.action = #selector(ClosureTarget.fire(_:))
            vis.widthAnchor.constraint(equalToConstant: 40).isActive = true
            let rm = IconButton(icon: "close", tooltip: tr("common.remove")) { [weak self] in self?.models.remove(at: i); self?.renderModels() }
            modelsBox.addArrangedSubview(hstack([id, nm, ctx, vis, rm], spacing: 6))
        }
    }

    private func head(_ s: String, _ w: CGFloat) -> NSView {
        let l = NSTextField.label(s, font: Theme.smallFont, color: .secondaryLabelColor)
        l.widthAnchor.constraint(equalToConstant: w).isActive = true
        return l
    }

    private func cell(_ v: String, _ w: CGFloat, mono: Bool = false, _ fn: @escaping (String) -> Void) -> NSTextField {
        let f = NSTextField.input(v)
        f.controlSize = .small
        f.font = mono ? Theme.mono(11) : Theme.smallFont
        f.widthAnchor.constraint(equalToConstant: w).isActive = true
        watch(f, fn)
        return f
    }

    private func payload() -> JSON {
        let p = provider ?? .null
        return ["kind": JSON(kind), "name": JSON(name.stringValue), "base_url": JSON(baseURL.stringValue), "api_key": JSON(key.stringValue),
                "protocol": JSON((proto.selectedItem?.representedObject as? String) ?? (p["protocol"].string ?? "chat-completions")),
                "auto_models": JSON(custom && auto.state == .on), "enabled": JSON(p["enabled"].bool ?? true),
                "models": JSON(models.filter { !$0["id"].str.trimmingCharacters(in: .whitespaces).isEmpty }.map { m -> JSON in
                    var x = m
                    x["context"] = JSON(m["context"].intValue)
                    x["max_output"] = JSON(m["max_output"].intValue)
                    return x
                })]
    }

    private func test() {
        testResult.stringValue = tr("common.loading")
        testResult.textColor = .secondaryLabelColor
        Task {
            do {
                var b = payload()
                b["provider_id"] = JSON(provider?["id"].str ?? "")
                b["model"] = JSON(testModel.stringValue)
                let r = try await API.post(server, "/admin/ai/providers/test", b)
                if !r["ok"].boolValue {
                    testResult.stringValue = r["error"].str
                    testResult.textColor = Palette.color("danger")
                    return
                }
                let n = r["models"].arrayValue.count
                testResult.stringValue = r["reply"].str.isEmpty ? tr("agent.prov.testModels", ["n": String(n)]) : tr("agent.prov.testReply", ["n": String(n), "reply": r["reply"].str])
                testResult.textColor = Palette.color("success")
                // 自定义供应商还没填模型时，用测出来的清单预填
                if custom, models.isEmpty, n > 0, auto.state != .on {
                    models = r["models"].arrayValue.prefix(50).map { m in
                        ["id": m["id"], "name": JSON(m["name"].str.isEmpty ? m["id"].str : m["name"].str), "context": JSON(m["context"].int ?? 128000),
                         "max_output": JSON(m["max_output"].int ?? 16000), "vision": JSON(m["vision"].boolValue)]
                    }
                    renderModels()
                }
            } catch {
                testResult.stringValue = errorText(error)
                testResult.textColor = Palette.color("danger")
            }
        }
    }

    private func save() {
        Task {
            do {
                if let p = provider { _ = try await API.put(server, "/admin/ai/providers/\(p["id"].str)", payload()) } else { _ = try await API.post(server, "/admin/ai/providers", payload()) }
                Toast.success(tr("common.saved"), in: parentWindow)
                onSaved()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}
