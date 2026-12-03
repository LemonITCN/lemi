import AppKit

/// 备份相关的设置页（网页版 backup 模块的 settings）：空间的存储目标、实例的 mysqldump 工具。
enum BackupSettingsPages {
    static func register() {
        PrefsRegistry.register(PrefsPageInfo(id: "backup-targets", group: "workspace", icon: "cloud-up", label: "backup.form.targets", order: 50) { TargetsSettingsPage() })
        PrefsRegistry.register(PrefsPageInfo(id: "dumptools", group: "admin", icon: "download", label: "backup.tools.title", order: 40) { DumpToolsPage() })
    }
}

// MARK: - 存储目标

/// 空间里的存储目标（与备份标签的「存储目标」是同一份）：测试、编辑、删除、新建。
final class TargetsSettingsPage: PrefsPage {
    private var targets: [JSON] = []
    private var kinds: [JSON] = []
    private var plans: [JSON] = []
    private var loaded = false

    private var base: String { "/workspaces/\(ws)/backups" }

    override func build() {
        let isAdmin = atLeast("admin")
        var head: [NSView] = [NSTextField.label(tr("backup.form.targets"), font: Theme.font(13, .semibold)), InfoButton(tr("backup.targets.settingsIntro") + (isAdmin || (serverInfo?.isAdmin ?? false) ? "" : "\n\n" + tr("backup.targets.adminOnly"))), spacer()]
        if isAdmin {
            let b = Button(title: tr("backup.targets.new"), primary: true) { [weak self] in self?.open(nil) }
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
        let instanceAdmin = serverInfo?.isAdmin ?? false
        addFull(card(targets.map { tg in
            let kind = kinds.first { $0["id"].str == tg["kind"].str } ?? .null
            let used = plans.filter { $0["targets"].stringArray.contains(tg["id"].str) }.count
            let sub = Backup.kindName(kind) + " · " + tr("backup.targets.usage") + " " + Backup.bytes(tg["usage"]["bytes"].double) + " · " + tr("backup.summary.files", n: tg["usage"]["files"].intValue)
            var trailing: [NSView] = []
            if isAdmin {
                let test = Button(title: tr("backup.targets.test")) { [weak self] in self?.test(tg) }
                test.controlSize = .small
                trailing.append(test)
            }
            if isAdmin && (tg["kind"].str != "local" || instanceAdmin) {
                trailing.append(IconButton(icon: "edit", tooltip: tr("common.edit")) { [weak self] in self?.open(tg) })
                let del = IconButton(icon: "trash", tooltip: used > 0 ? tr("backup.targets.inUse") : tr("common.delete")) { [weak self] in self?.remove(tg) }
                del.isEnabled = used == 0
                trailing.append(del)
            }
            return listRow(icon: Backup.targetIcon(tg["kind"].str), title: tg["name"].str, sub: sub, trailing: trailing)
        }, empty: tr("backup.targets.empty")))
    }

    private func load() async {
        do {
            async let t = API.get(server, base + "/targets")
            async let k = API.get(server, base + "/kinds")
            async let p = API.get(server, base + "/plans")
            let (tr0, kr, pr) = try await (t, k, p)
            targets = tr0["targets"].arrayValue
            kinds = kr["kinds"].arrayValue
            plans = pr["plans"].arrayValue
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }

    private func test(_ tg: JSON) {
        Task {
            do {
                let r = try await API.post(server, base + "/targets/\(tg["id"].str)/test")
                Toast.success(tr("backup.targets.testOk", ["ms": r["latency_ms"].str.isEmpty ? "0" : r["latency_ms"].str]), in: view.window)
            } catch let e as CoreError where e.code.hasPrefix("sftp_host_key") {
                Toast.error(e, in: view.window)
                open(tg)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func remove(_ tg: JSON) {
        Task {
            guard await Dialogs.confirm(tr("common.delete"), message: tr("backup.targets.deleteConfirm", ["name": tg["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(server, base + "/targets/\(tg["id"].str)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func open(_ tg: JSON?) {
        guard let w = view.window else { return }
        TargetEditorSheet(server: server, workspace: ws, target: tg, kinds: kinds) { [weak self] in Task { await self?.load() } }
            .present(on: w, size: NSSize(width: 640, height: 560))
    }
}

// MARK: - mysqldump 工具

/// 实例管理员：清单里的 mysqldump 版本与下载状态、下载 / 删除、指定服务器上已安装的客户端。
final class DumpToolsPage: PrefsPage {
    private var st: JSON = .null
    private var dump = "", mysql = ""
    private var installing = ""

    override func build() {
        desc(tr("backup.tools.intro"))
        guard st.isObject else {
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load() }
            return
        }
        add(grid([(tr("backup.tools.platform"), mono(st["platform"].str.isEmpty ? "—" : st["platform"].str)),
                  (tr("backup.tools.baseUrl"), mono(st["base_url"].str))]))
        if !st["platform_error"].str.isEmpty { add(warn(st["platform_error"].str)) }
        addFull(card(st["versions"].arrayValue.map { v in
            let version = v["version"].str
            var badges: [NSView] = []
            if v["installed"].boolValue {
                badges.append(Badge(v["source"].str == "preinstalled" ? tr("backup.tools.preinstalled") : tr("backup.tools.installed"), color: Palette.color("success")))
            } else if v["available"].boolValue {
                badges.append(Badge(tr("backup.tools.available"), color: .secondaryLabelColor))
            } else {
                badges.append(NSTextField.label(tr("backup.tools.unavailable"), font: Theme.smallFont, color: .tertiaryLabelColor))
            }
            var trailing: [NSView] = []
            if v["available"].boolValue && !v["installed"].boolValue {
                let b = Button(title: installing == version ? tr("backup.tools.installing") : tr("backup.tools.install")) { [weak self] in self?.install(version) }
                b.controlSize = .small
                b.isEnabled = installing.isEmpty
                trailing.append(b)
            }
            if v["installed"].boolValue && v["source"].str != "preinstalled" {
                let b = Button(title: tr("backup.tools.remove")) { [weak self] in self?.remove(version) }
                b.controlSize = .small
                trailing.append(b)
            }
            let sub = v["series"].str + (v["installed"].boolValue ? " · " + Backup.bytes(v["size_bytes"].double) : "")
            return listRow(icon: "terminal", title: "mysqldump " + version, sub: sub, badges: badges, trailing: trailing)
        }, empty: tr("backup.tools.none")))
        section(tr("backup.tools.custom"))
        desc(tr("backup.tools.customHelp"))
        let d = field(dump, width: 360, placeholder: "/usr/bin/mysqldump") { [weak self] x in self?.dump = x }
        let m = field(mysql, width: 360, placeholder: "/usr/bin/mysql") { [weak self] x in self?.mysql = x }
        for f in [d, m] { f.font = Theme.mono(12) }
        add(grid([(tr("backup.tools.mysqldump"), d), (tr("backup.tools.mysql"), m)]))
        if !st["custom_version"].str.isEmpty {
            add(hstack([NSImageView(image: Icons.image("success", size: 14, color: Palette.color("success"))),
                        NSTextField.label(tr("backup.tools.customVersion", ["v": st["custom_version"].str]), font: Theme.font)], spacing: 6))
        }
        if !st["custom_error"].str.isEmpty { add(warn(tr("backup.tools.customError", ["e": st["custom_error"].str]))) }
        let msg = MessageBar()
        add(hstack([Button(title: tr("common.save"), primary: true) { [weak self] in self?.saveCustom(msg) }, msg], spacing: 10))
    }

    private func mono(_ s: String) -> NSTextField {
        let l = NSTextField.label(s, font: Theme.mono(12))
        l.isSelectable = true
        l.lineBreakMode = .byTruncatingMiddle
        return l
    }

    private func warn(_ s: String) -> NSView {
        hstack([NSImageView(image: Icons.image("warning", size: 14, color: Palette.color("warning"))),
                NSTextField.wrapping(s, font: Theme.font, color: Palette.color("warning"), width: 560)], spacing: 6, align: .top)
    }

    private func load() async {
        do {
            st = try await API.get(server, "/admin/dumptools")
            dump = st["custom"]["mysqldump_path"].str
            mysql = st["custom"]["mysql_path"].str
        } catch { Toast.error(error, in: view.window) }
        rebuild()
    }

    private func install(_ v: String) {
        installing = v
        rebuild()
        Task {
            do { _ = try await API.post(server, "/admin/dumptools/\(v.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? v)/install") } catch { Toast.error(error, in: view.window) }
            installing = ""
            await load()
        }
    }

    private func remove(_ v: String) {
        Task {
            guard await Dialogs.confirm(tr("backup.tools.remove"), message: tr("backup.tools.removeConfirm", ["v": v]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(server, "/admin/dumptools/\(v.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? v)"); await load() } catch { Toast.error(error, in: view.window) }
        }
    }

    private func saveCustom(_ msg: MessageBar) {
        Task {
            do {
                _ = try await withReauth(server) { try await API.put(self.server, "/admin/dumptools/custom", ["mysqldump_path": JSON(self.dump.trimmingCharacters(in: .whitespaces)),
                                                                                                        "mysql_path": JSON(self.mysql.trimmingCharacters(in: .whitespaces))]) }
                msg.show(tr("common.saved"), kind: "success")
                await load()
            } catch { msg.show(errorText(error)) }
        }
    }
}
