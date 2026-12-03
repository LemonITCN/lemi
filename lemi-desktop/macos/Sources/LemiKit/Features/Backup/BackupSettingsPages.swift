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

// MARK: - 数据库工具

/// 实例管理员：按工具族（MySQL、PostgreSQL、MongoDB）分区，列出清单里的版本与下载状态、下载 / 删除，
/// 以及指定服务器上已安装的客户端（GET /admin/dumptools 的 families，docs/spec.md §23.2）。
final class DumpToolsPage: PrefsPage {
    private var families: [JSON] = []
    private var baseURL = ""
    private var loaded = false
    /// 当前分区的工具族 ID
    private var current = "mysql"
    /// 正在下载的「族/版本」
    private var installing = ""
    /// 自定义路径表单：程序名 → 路径（换族或保存后按已保存的重填）
    private var paths: [String: String] = [:]

    private var fam: JSON? { families.first { $0["id"].str == current } ?? families.first }

    /// 工具族的显示名：有词条 backup.tools.family.<id> 时用它，否则用服务端的名称
    static func familyLabel(_ f: JSON) -> String {
        let k = "backup.tools.family." + f["id"].str
        return L10n.has(k) ? tr(k) : (f["name"].string ?? f["id"].str)
    }

    override func build() {
        guard loaded else {
            desc(tr("backup.tools.introAll"))
            add(NSTextField.secondary(tr("common.loading")))
            Task { await load(resetPaths: true) }
            return
        }
        guard let f = fam else {
            desc(tr("backup.tools.introAll"))
            add(NSTextField.secondary(tr("backup.tools.none")))
            return
        }
        // 族切换 + 说明
        let seg = SegmentBar(items: families.map { DumpToolsPage.familyLabel($0) }, selected: families.firstIndex { $0["id"].str == f["id"].str } ?? 0)
        seg.onChange = { [weak self] i in
            guard let self, self.families.indices.contains(i) else { return }
            self.current = self.families[i]["id"].str
            self.fillPaths()
            self.rebuild()
        }
        add(hstack([seg, InfoButton(tr("backup.tools.introAll"))], spacing: 6))
        add(grid([(tr("backup.tools.platform"), mono(f["platform"].str.isEmpty ? "—" : f["platform"].str)),
                  (tr("backup.tools.baseUrl"), mono(baseURL))]))

        // 官方客户端
        section(tr("backup.tools.downloads"))
        let helpKey = "backup.tools.familyHelp." + f["id"].str
        if L10n.has(helpKey) { desc(tr(helpKey)) }
        if !f["platform_error"].str.isEmpty { add(warn(f["platform_error"].str)) }
        let fid = f["id"].str
        let program = f["programs"].stringArray.first ?? DumpToolsPage.familyLabel(f)
        addFull(card(f["versions"].arrayValue.map { v in
            let version = v["version"].str
            let busyKey = fid + "/" + version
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
                let b = Button(title: installing == busyKey ? tr("backup.tools.installing") : tr("backup.tools.install")) { [weak self] in self?.install(fid, version) }
                b.controlSize = .small
                b.isEnabled = installing.isEmpty
                trailing.append(b)
            }
            if v["installed"].boolValue && v["source"].str != "preinstalled" {
                let b = Button(title: tr("backup.tools.remove")) { [weak self] in self?.remove(f, version) }
                b.controlSize = .small
                trailing.append(b)
            }
            let sub = v["series"].str + (v["installed"].boolValue ? " · " + Backup.bytes(v["size_bytes"].double) : "")
            return listRow(icon: "terminal", title: program + " " + version, sub: sub, badges: badges, trailing: trailing)
        }, empty: tr("backup.tools.none")))

        // 指定服务器上的客户端：这一族的程序逐个填绝对路径
        section(tr("backup.tools.custom"))
        let programs = f["programs"].stringArray
        desc(tr("backup.tools.customHelpFamily", ["programs": programs.joined(separator: " / ")]))
        var rows: [(String, NSView)] = []
        for prog in programs {
            let t = field(paths[prog] ?? "", width: 360, placeholder: "/usr/bin/" + prog) { [weak self] x in self?.paths[prog] = x }
            t.font = Theme.mono(12)
            rows.append((tr("backup.tools.path", ["p": prog]), t))
        }
        if !rows.isEmpty { add(grid(rows)) }
        if !f["custom_version"].str.isEmpty {
            add(hstack([NSImageView(image: Icons.image("success", size: 14, color: Palette.color("success"))),
                        NSTextField.label(tr("backup.tools.customVersion", ["v": f["custom_version"].str]), font: Theme.font)], spacing: 6))
        }
        if !f["custom_error"].str.isEmpty { add(warn(tr("backup.tools.customError", ["e": f["custom_error"].str]))) }
        let msg = MessageBar()
        add(hstack([Button(title: tr("common.save"), primary: true) { [weak self] in self?.saveCustom(f, msg) }, msg], spacing: 10))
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

    private func fillPaths() {
        var out: [String: String] = [:]
        if let f = fam { for p in f["programs"].stringArray { out[p] = f["custom"][p].str } }
        paths = out
    }

    /// resetPaths：用已保存的路径重填表单（下载、删除后不重填，免得丢掉正在填的路径）
    private func load(resetPaths: Bool) async {
        do {
            let st = try await API.get(server, "/admin/dumptools")
            families = st["families"].arrayValue
            baseURL = st["base_url"].str
            if !families.contains(where: { $0["id"].str == current }), let first = families.first { current = first["id"].str }
            if resetPaths { fillPaths() }
        } catch { Toast.error(error, in: view.window) }
        loaded = true
        rebuild()
    }

    private func versionPath(_ family: String, _ v: String) -> String {
        let enc = { (x: String) in x.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? x }
        return "/admin/dumptools/\(enc(family))/\(enc(v))"
    }

    private func install(_ family: String, _ v: String) {
        installing = family + "/" + v
        rebuild()
        Task {
            do { _ = try await API.post(server, versionPath(family, v) + "/install") } catch { Toast.error(error, in: view.window) }
            installing = ""
            await load(resetPaths: false)
        }
    }

    private func remove(_ f: JSON, _ v: String) {
        let family = f["id"].str
        Task {
            guard await Dialogs.confirm(tr("backup.tools.remove"), message: tr("backup.tools.removeConfirmFamily", ["name": DumpToolsPage.familyLabel(f), "v": v]),
                                        ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { _ = try await API.del(server, versionPath(family, v)); await load(resetPaths: false) } catch { Toast.error(error, in: view.window) }
        }
    }

    private func saveCustom(_ f: JSON, _ msg: MessageBar) {
        let family = f["id"].str
        var body = JSONObject()
        for p in f["programs"].stringArray { body[p] = JSON((paths[p] ?? "").trimmingCharacters(in: .whitespaces)) }
        let enc = family.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? family
        Task {
            do {
                _ = try await withReauth(server) { try await API.put(self.server, "/admin/dumptools/\(enc)/custom", .object(body)) }
                msg.show(tr("common.saved"), kind: "success")
                await load(resetPaths: true)
            } catch { msg.show(errorText(error)) }
        }
    }
}
