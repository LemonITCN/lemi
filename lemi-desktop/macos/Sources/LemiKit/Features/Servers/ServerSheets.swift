import AppKit

/// 远程服务器管理（docs/desktop.md §4.4、§6）：添加服务器（证书指纹信任）、登录 → 两步验证 / 绑定两步验证（核心给二维码位图）
/// / 必须改口令、恢复码、注销、编辑、删除。登录流程按服务端返回的 stage 一步步走，都在同一个表单窗口里。
enum ServerSheets {
    static func addServer(window: NSWindow?) {
        AddServerSheet().present(on: window, size: NSSize(width: 480, height: 260))
    }

    static func login(server: String, window: NSWindow?) {
        LoginSheet(server: server).present(on: window, size: NSSize(width: 460, height: 300))
    }

    static func edit(server: String, window: NSWindow?) {
        guard let s = Store.shared.server(server) else { return }
        EditServerSheet(server: s).present(on: window, size: NSSize(width: 460, height: 230))
    }

    /// 服务器证书不受信或变了（状态 error、error_code = tls_untrusted）：显示证书信息，核对后 servers.trust。
    static func trustCertificate(server: String, window: NSWindow?) {
        guard let s = Store.shared.server(server) else { return }
        let x = s.errorExtra
        let changed = x["changed"].boolValue
        var lines = [tr(changed ? "tls.changed_desc" : "tls.untrusted_desc"), ""]
        for (k, v) in [("tls.subject", x["subject"].str), ("tls.issuer", x["issuer"].str), ("tls.not_after", Format.time(x["not_after"].double)),
                       ("tls.fingerprint", x["fingerprint"].str), ("tls.pinned", x["pinned"].str)] where !v.isEmpty {
            lines.append(tr(k) + "：" + v)
        }
        Task {
            guard await Dialogs.confirm(tr(changed ? "tls.changed_title" : "tls.untrusted_title"), message: lines.joined(separator: "\n"), ok: tr("tls.trust"), danger: changed, in: window) else { return }
            do {
                _ = try await Core.shared.call("servers.trust", ["id": JSON(s.id), "url": JSON(s.url), "fingerprint": x["fingerprint"]])
                _ = try? await Core.shared.call("servers.reconnect", ["id": JSON(s.id)])
                await Store.shared.reloadServers()
            } catch { Toast.error(error, in: window) }
        }
    }

    static func remove(server: String, window: NSWindow?) {
        guard let s = Store.shared.server(server) else { return }
        Task {
            guard await Dialogs.confirm(tr("server.remove_confirm", ["name": s.name]), ok: tr("server.remove"), danger: true, in: window) else { return }
            do {
                _ = try await Core.shared.call("servers.remove", ["id": JSON(server)])
                for t in TabManager.shared.tabs where t.server == server { await TabManager.shared.close(t.id, force: true) }
                await Store.shared.reloadServers()
            } catch { Toast.error(error, in: window) }
        }
    }
}

private func grid(_ rows: [[NSView]]) -> NSGridView {
    let g = NSGridView(views: rows)
    g.rowSpacing = 10
    g.columnSpacing = 10
    g.column(at: 0).xPlacement = .trailing
    g.yPlacement = .center
    return g
}

private func row(_ label: String, _ v: NSView) -> [NSView] {
    let l = NSTextField.label(label + "：", font: Theme.font)
    l.alignment = .right
    v.translatesAutoresizingMaskIntoConstraints = false
    v.widthAnchor.constraint(greaterThanOrEqualToConstant: 280).isActive = true
    return [l, v]
}

// MARK: - 添加服务器

final class AddServerSheet: SheetController {
    private let name = NSTextField.input("", placeholder: tr("client.server.name_ph"))
    private let url = NSTextField.input("", placeholder: "https://lemi.example.com")
    private let msg = MessageBar()
    private let ok = Button(title: tr("common.add"), primary: true)
    private let certBox = NSStackView()
    private var pendingFingerprint: String?

    override func loadView() {
        certBox.orientation = .vertical
        certBox.alignment = .leading
        certBox.spacing = 6
        certBox.isHidden = true
        let content = vstack([grid([row(tr("common.name"), name), row(tr("server.url"), url)]), certBox], spacing: 12)
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        ok.handler = { [weak self] in self?.submit() }
        view = layout(title: tr("server.add"), content: content, buttons: [cancel, ok], message: msg)
    }

    private func submit() {
        var u = url.stringValue.trimmingCharacters(in: .whitespaces)
        guard !u.isEmpty else { msg.show(tr("client.server.url_required")); return }
        if !u.lowercased().hasPrefix("http://") && !u.lowercased().hasPrefix("https://") { u = "https://" + u }
        while u.hasSuffix("/") { u.removeLast() }
        let n = name.stringValue.trimmingCharacters(in: .whitespaces)
        ok.isEnabled = false
        msg.show(tr("common.loading"), kind: "info")
        Task {
            defer { ok.isEnabled = true }
            do {
                if let fp = pendingFingerprint {
                    _ = try await Core.shared.call("servers.trust", ["url": JSON(u), "fingerprint": JSON(fp)])
                }
                let r = try await Core.shared.call("servers.add", ["name": JSON(n), "url": JSON(u)])
                await Store.shared.reloadServers()
                let id = r["server"]["id"].str
                let w = parentWindow
                dismiss()
                if !id.isEmpty { ServerSheets.login(server: id, window: w) }
            } catch let e as CoreError where e.code == "tls_untrusted" {
                // 自签名证书：显示指纹，用户核对后信任（之后证书变化即拒绝）
                pendingFingerprint = e.extra["fingerprint"].str
                certBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
                certBox.addArrangedSubview(NSTextField.wrapping(tr("tls.untrusted_desc"), font: Theme.font, color: Palette.color("warning"), width: 420))
                for (k, v) in [("tls.subject", e.extra["subject"].str), ("tls.issuer", e.extra["issuer"].str),
                               ("tls.not_after", Format.time(e.extra["not_after"].double)), ("tls.fingerprint", e.extra["fingerprint"].str)] where !v.isEmpty {
                    let l = NSTextField.label(tr(k) + "：" + v, font: k.hasSuffix("fingerprint") ? Theme.mono(11) : Theme.smallFont, color: .secondaryLabelColor)
                    l.isSelectable = true
                    l.lineBreakMode = .byCharWrapping
                    certBox.addArrangedSubview(l)
                }
                certBox.isHidden = false
                ok.title = tr("tls.trust")
                msg.clear()
                view.window?.setContentSize(NSSize(width: 520, height: 400))
            } catch let e as CoreError where e.code.hasPrefix("http_3") && !e.extra["location"].str.isEmpty {
                // 服务器返回跳转（例如 http 跳到 https）：核心不跟随，把跳转地址填进来让用户确认
                if let u = URL(string: e.extra["location"].str), let scheme = u.scheme, let host = u.host {
                    url.stringValue = scheme + "://" + host + (u.port.map { ":\($0)" } ?? "")
                }
                msg.show(tr("client.server.redirected", ["url": e.extra["location"].str]), kind: "info")
            } catch {
                msg.show(errorText(error))
            }
        }
    }
}

// MARK: - 编辑服务器

final class EditServerSheet: SheetController {
    private let server: ServerInfo
    private let name = NSTextField.input()
    private let url = NSTextField.input()
    private let msg = MessageBar()

    init(server: ServerInfo) {
        self.server = server
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        name.stringValue = server.name
        url.stringValue = server.url
        let note = NSTextField.secondary(tr("client.server.url_change_hint"))
        let content = vstack([grid([row(tr("common.name"), name), row(tr("server.url"), url)]), note], spacing: 10)
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        let ok = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        view = layout(title: tr("server.edit"), content: content, buttons: [cancel, ok], message: msg)
    }

    private func save() {
        var p: JSON = ["id": JSON(server.id), "name": JSON(name.stringValue)]
        if url.stringValue != server.url { p["url"] = JSON(url.stringValue) }
        Task {
            do {
                _ = try await Core.shared.call("servers.update", p)
                await Store.shared.reloadServers()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}

// MARK: - 登录与两步验证

final class LoginSheet: SheetController {
    private let serverID: String
    private(set) var stage = "login"
    private let content = NSStackView()
    private let msg = MessageBar()
    private let ok = Button(title: tr("auth.login"), primary: true)
    private let cancel = Button(title: tr("common.cancel"))
    private let titleLabel = NSTextField.label("", font: .systemFont(ofSize: 14, weight: .semibold))
    let username = NSTextField.input()
    let password = NSTextField.input("", secure: true)
    let code = NSTextField.input("", placeholder: "000000")
    private let newPassword = NSTextField.input("", secure: true)
    private let newPassword2 = NSTextField.input("", secure: true)
    private(set) var recovery: [String] = []
    /// 绑定两步验证时核心给的密钥（界面分组显示，测试据此算验证码）
    private(set) var setupSecret = ""
    private var afterRecovery = ""

    init(server: String) {
        serverID = server
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 12
        cancel.handler = { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        ok.handler = { [weak self] in self?.submit() }
        let bottom = hstack([msg, spacer(), cancel, ok], spacing: 8)
        let v = vstack([titleLabel, content, bottom], spacing: 14)
        v.edgeInsets = NSEdgeInsets(top: 18, left: 20, bottom: 16, right: 20)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -40).isActive = true }
        view = v
        let s = Store.shared.server(serverID)
        username.stringValue = s?.lastUsername.isEmpty == false ? s!.lastUsername : (s?.user["username"].string ?? "")
        // 登录流程进行中关掉了登录框的，按服务器状态里的 stage 接着显示对应的一步（docs/desktop.md §3）
        let st = s?.state == "auth_required" ? (s?.stage ?? "") : ""
        show(["totp", "totp_setup", "must_change_password"].contains(st) ? st : "login")
    }

    private func show(_ st: String) {
        stage = st
        content.arrangedSubviews.forEach { $0.removeFromSuperview() }
        msg.clear()
        ok.isEnabled = true
        // 恢复码只显示这一次：这一步不给「取消」，免得没保存就关掉
        cancel.isHidden = st == "recovery"
        let server = Store.shared.server(serverID)
        switch st {
        case "login":
            titleLabel.stringValue = tr("server.login_title", ["name": server?.name ?? ""])
            content.addArrangedSubview(NSTextField.secondary(server?.url ?? ""))
            content.addArrangedSubview(grid([row(tr("auth.username"), username), row(tr("auth.password"), password)]))
            ok.title = tr("auth.login")
            view.window?.initialFirstResponder = username.stringValue.isEmpty ? username : password
            view.window?.makeFirstResponder(username.stringValue.isEmpty ? username : password)
        case "totp":
            titleLabel.stringValue = tr("auth.mfaTitle")
            content.addArrangedSubview(NSTextField.wrapping(tr("auth.mfaHint"), font: Theme.font, color: .secondaryLabelColor, width: 400))
            code.stringValue = ""
            content.addArrangedSubview(grid([row(tr("auth.code"), code)]))
            ok.title = tr("auth.verify")
            view.window?.makeFirstResponder(code)
        case "totp_setup":
            titleLabel.stringValue = tr("auth.totpTitle")
            content.addArrangedSubview(NSTextField.wrapping(tr("auth.totpRequired"), font: Theme.font, color: .secondaryLabelColor, width: 420))
            let qr = QRView()
            qr.translatesAutoresizingMaskIntoConstraints = false
            qr.widthAnchor.constraint(equalToConstant: 180).isActive = true
            qr.heightAnchor.constraint(equalToConstant: 180).isActive = true
            let secret = NSTextField.label("", font: Theme.mono(12))
            secret.isSelectable = true
            content.addArrangedSubview(hstack([qr, vstack([NSTextField.secondary(tr("auth.totpManual")), secret], spacing: 6)], spacing: 16, align: .centerY))
            code.stringValue = ""
            content.addArrangedSubview(grid([row(tr("auth.code"), code)]))
            ok.title = tr("auth.totpBind")
            ok.isEnabled = false
            Task {
                do {
                    let r = try await Core.shared.call("servers.totp_setup", ["id": JSON(serverID)])
                    qr.set(r["qr"])
                    setupSecret = r["secret"].str
                    secret.stringValue = r["secret"].str.enumerated().map { $0.offset > 0 && $0.offset % 4 == 0 ? " \($0.element)" : String($0.element) }.joined()
                    fitWindow()
                    ok.isEnabled = true
                    view.window?.makeFirstResponder(code)
                } catch { msg.show(errorText(error)) }
            }
        case "recovery":
            titleLabel.stringValue = tr("auth.recoveryTitle")
            content.addArrangedSubview(NSTextField.wrapping(tr("auth.recoveryHint"), font: Theme.font, color: .secondaryLabelColor, width: 420))
            // 两列排，复制时一行一个
            let half = (recovery.count + 1) / 2
            let columns = [Array(recovery.prefix(half)), Array(recovery.dropFirst(half))].map { part -> NSTextField in
                let l = NSTextField.label(part.joined(separator: "\n"), font: Theme.mono(13))
                l.isSelectable = true
                l.maximumNumberOfLines = 0
                return l
            }
            let copy = Button(title: tr("common.copy")) { [weak self] in
                Clipboard.copy(self?.recovery.joined(separator: "\n") ?? "")
                Toast.show(tr("common.copied"), in: self?.view.window)
            }
            content.addArrangedSubview(hstack(columns + [copy], spacing: 28, align: .top))
            ok.title = tr("auth.recoverySaved")
        case "must_change_password":
            titleLabel.stringValue = tr("auth.changePasswordTitle")
            content.addArrangedSubview(NSTextField.wrapping(tr("auth.mustChange") + "\n" + tr("auth.passwordHint"), font: Theme.font, color: .secondaryLabelColor, width: 420))
            var rows: [[NSView]] = []
            if password.stringValue.isEmpty { rows.append(row(tr("auth.passwordCurrent"), password)) }
            rows += [row(tr("auth.passwordNew"), newPassword), row(tr("auth.passwordConfirm"), newPassword2)]
            content.addArrangedSubview(grid(rows))
            ok.title = tr("common.save")
            view.window?.makeFirstResponder(newPassword)
        default:
            break
        }
        fitWindow()
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        fitWindow()
    }

    /// 每一步内容高度不同：窗口高度跟内容走，宽度不小于 460
    private func fitWindow() {
        guard let w = view.window else { return }
        view.layoutSubtreeIfNeeded()
        let fit = view.fittingSize
        w.setContentSize(NSSize(width: max(460, fit.width), height: max(160, fit.height)))
    }

    /// 设置页「重新绑定两步验证」：直接进入绑定步骤。
    func startTotpSetup() {
        _ = view
        show("totp_setup")
    }

    /// 根据核心返回的 stage 走下一步。
    private func next(_ r: JSON) async {
        let st = r["stage"].string ?? "done"
        if st == "done" {
            await Store.shared.reloadServers()
            dismiss()
            return
        }
        show(st)
    }

    func submit() {
        ok.isEnabled = false
        Task {
            defer { ok.isEnabled = true }
            do {
                switch stage {
                case "login":
                    let r = try await Core.shared.call("servers.login", ["id": JSON(serverID), "username": JSON(username.stringValue), "password": JSON(password.stringValue)])
                    await next(r)
                case "totp":
                    let r = try await Core.shared.call("servers.totp", ["id": JSON(serverID), "code": JSON(code.stringValue.replacingOccurrences(of: " ", with: ""))])
                    await next(r)
                case "totp_setup":
                    let r = try await Core.shared.call("servers.totp_confirm", ["id": JSON(serverID), "code": JSON(code.stringValue.replacingOccurrences(of: " ", with: ""))])
                    recovery = r["recovery_codes"].stringArray
                    afterRecovery = r["stage"].string ?? "done"
                    if recovery.isEmpty { await next(r) } else { show("recovery") }
                case "recovery":
                    await next(["stage": JSON(afterRecovery)])
                case "must_change_password":
                    guard newPassword.stringValue == newPassword2.stringValue else { msg.show(tr("auth.passwordMismatch")); return }
                    let r = try await Core.shared.call("servers.change_password", ["id": JSON(serverID), "old": JSON(password.stringValue), "new": JSON(newPassword.stringValue)])
                    await next(r)
                default: break
                }
            } catch {
                msg.show(errorText(error))
            }
        }
    }
}
