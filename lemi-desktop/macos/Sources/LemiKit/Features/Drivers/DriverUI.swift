import AppKit

// 驱动专属界面（docs/drivers.md §11.1，同网页版 src/drivers/registry.ts 的 registerDriverUI）：主界面按连接的驱动取用，没有登记的走通用实现。
// 各驱动在 Features/Drivers/<驱动>/ 里调用 DriverUIRegistry.register 登记，入口在 TabRegistry.registerDefaults。

/// 对象树节点的上下文（菜单、动作覆盖）
struct NodeContext {
    let server: String
    let ws: String
    let conn: Conn
    /// /nav 节点原文（key、path、kind、name、ref、group、badge…）
    let node: JSON
    let window: NSWindow?
    /// 刷新节点所在的层（新建、删除、改名之后）
    let refresh: () -> Void
    var canWrite: Bool { conn.canWrite }
    var db: String { node["ref"]["db"].string ?? node["path"][0].str }
    var catalog: String { node["ref"]["catalog"].str }
    var objectName: String { node["ref"]["table"].string ?? node["name"].str }
}

/// 表格与控制台结果的一行（行菜单）
struct RowContext {
    let server: String
    let ws: String
    let conn: Conn
    let db: String
    /// 来自哪个表 / 集合 / 索引（控制台结果没有来源时为空）
    let table: String
    let catalog: String
    /// 列名 → 单元格（服务端编码）
    let row: [String: JSON]
    let keyCols: [String]
    let editable: Bool
    let window: NSWindow?
    /// 改完后重新取数
    let reload: () -> Void
}

/// 通用监控页里换成驱动面板的分区
struct MonitorPanelContext {
    let server: String
    /// 监控标签所在的工作空间（面板里打开别的标签用）
    let ws: String
    let conn: Conn
    /// 分区元数据（id、label、kind、actions…）
    let section: JSON
    let window: NSWindow?
}

struct DriverUI {
    /// 结构标签（非关系库的索引、校验规则、映射页）；section 在 tab.params["section"]
    var structure: ((WorkspaceTab) -> TabController)?
    /// 对象树节点追加的菜单项（插在危险操作之前）
    var menu: ((NodeContext) -> [NSMenuItem])?
    /// 覆盖动作词表里某个动作（例如 Redis 的 new_key 打开专用对话框）
    var actions: [String: (NodeContext) -> Void] = [:]
    /// 表格行右键追加项（例如「编辑整篇文档」）
    var rowMenu: ((RowContext) -> [NSMenuItem])?
    /// /actions 对话框的字段（返回 nil 用通用字段）：[{key, type: text|number|select|json|textarea, required?, options?, value?, placeholder?, raw?, label?}]
    var actionFields: ((String, JSON) -> [JSON]?)?
    /// 对象树节点的显示名（例如 Redis 的库 0 显示为 db0）；控制台库下拉、备份选库也按它显示
    var label: ((JSON) -> String?)?
    /// 表格标签整个换成驱动的视图（例如 Redis 的键视图）
    var dataView: ((WorkspaceTab) -> TabController)?
    /// 通用监控页里按分区 ID 换成驱动的面板（例如 Redis 的大键分析、慢日志）
    var monitorPanels: [String: (MonitorPanelContext) -> NSView] = [:]
    /// 表格页「在控制台打开」生成的查询 (表 / 集合, 当前筛选条件) → 语句（例如 db.<集合>.find(<过滤器>)）；没有时打开空白控制台
    var browseTemplate: ((String, String) -> String)?
}

extension DriverUIRegistry {
    /// 表格某一行的驱动行菜单（没有登记 rowMenu 时为空）
    static func rowMenu(grid: DataGridView, row r: Int, server: String, ws: String, conn: Conn, db: String, table: String, catalog: String,
                        window: NSWindow?, reload: @escaping () -> Void) -> [NSMenuItem] {
        guard let fn = ui(conn.driver)?.rowMenu, r >= 0, r < grid.model.n0 else { return [] }
        var row: [String: JSON] = [:]
        for (i, c) in grid.model.columns.enumerated() { row[c.fieldName] = grid.model.value(r, i) }
        return fn(RowContext(server: server, ws: ws, conn: conn, db: db, table: table, catalog: catalog, row: row, keyCols: grid.keyCols,
                             editable: grid.editable, window: window, reload: reload))
    }
}

enum DriverUIRegistry {
    private(set) static var drivers: [String: DriverUI] = [:]
    static func register(_ driver: String, _ ui: DriverUI) { drivers[driver] = ui }
    static func ui(_ driver: String?) -> DriverUI? { driver.flatMap { drivers[$0] } }

    /// 节点显示名：驱动登记了 label 时用它
    static func label(_ driver: String, _ node: JSON) -> String? { drivers[driver]?.label?(node) }

    /// 结果区默认视图（docs/drivers.md §11.1 的 docView）：mongo、es 默认 JSON，其余表格
    static func docView(_ language: String) -> String { ["mongo", "es"].contains(language) ? "json" : "table" }
}

// MARK: - 动作词表（同网页版 lib/nav.ts）

enum NavActions {
    /// 右键菜单的分组与顺序（组间加分隔线）
    static let groups: [[String]] = [
        ["data", "console", "ddl"],
        ["design", "indexes", "mapping", "settings", "stats"],
        ["export", "import"],
        ["new_table", "new_collection", "new_key", "new_index", "create_database"],
        ["rename", "ttl"],
        ["monitor", "users", "backup"],
        ["copy_name", "refresh"],
        ["truncate", "delete_keys", "flush", "drop", "drop_database"],
    ]
    /// 要输入对象名二次确认的危险动作
    static let danger: Set<String> = ["drop", "truncate", "flush", "delete_keys", "drop_database"]
    /// 走 POST /connections/{cid}/actions（先预览后执行）的管理动作
    static let admin: Set<String> = ["new_table", "new_collection", "new_key", "new_index", "create_database", "rename", "ttl", "truncate", "delete_keys", "flush", "drop", "drop_database"]
    /// 查看结构的动作 → 结构标签的分区
    static let structure: [String: String] = ["design": "fields", "indexes": "indexes", "mapping": "mapping", "settings": "settings", "stats": "stats"]
    static let icons: [String: String] = [
        "data": "table", "console": "terminal", "ddl": "code", "design": "columns", "indexes": "index", "mapping": "schema", "settings": "settings", "stats": "chart",
        "export": "download", "import": "upload", "new_table": "plus", "new_collection": "plus", "new_key": "plus", "new_index": "plus", "create_database": "plus",
        "rename": "edit", "ttl": "clock", "monitor": "pulse", "users": "users", "backup": "archive", "copy_name": "copy", "refresh": "refresh",
        "truncate": "filter-x", "delete_keys": "trash", "flush": "trash", "drop": "trash", "drop_database": "trash",
    ]
    static func needsWrite(_ a: String) -> Bool { admin.contains(a) || a == "import" }

    /// 通用的管理动作参数（rename → new_name；new_table / new_collection / create_database → name；new_index → name + body；
    /// new_key → name + type + value + ttl；ttl → ttl；delete_keys → pattern）
    static func fields(_ action: String, _ node: JSON) -> [JSON] {
        func f(_ key: String, _ type: String = "text", required: Bool = false, value: String = "", placeholder: String = "", options: [String] = []) -> JSON {
            var j: JSON = ["key": JSON(key), "type": JSON(type), "required": JSON(required)]
            if !value.isEmpty { j["value"] = JSON(value) }
            if !placeholder.isEmpty { j["placeholder"] = JSON(placeholder) }
            if !options.isEmpty { j["options"] = JSON(options.map { JSON($0) }) }
            return j
        }
        switch action {
        case "rename": return [f("new_name", required: true, value: node["ref"]["table"].string ?? node["name"].str)]
        case "new_table", "new_collection", "create_database": return [f("name", required: true)]
        case "new_index": return [f("name", required: true), f("body", "json", placeholder: "{\"age\": 1}")]
        case "new_key": return [f("name", required: true), f("type", "select", value: "string", options: ["string", "hash", "list", "set", "zset", "stream"]), f("value", "textarea"), f("ttl", "number", placeholder: "-1")]
        case "ttl": return [f("ttl", "number", required: true, placeholder: "-1")]
        case "delete_keys": return [f("pattern", placeholder: "user:*")]
        default: return []
        }
    }
}

// MARK: - 管理动作对话框

/// 对象树上的管理动作（非关系库：删除、清空、改名、新建集合 / 键 / 索引、TTL、按模式删键、清空库…）：
/// 填参数 → POST /connections/{cid}/actions 预览将执行的命令 → 确认后执行。危险动作要输入对象名，生产库再确认一次。
/// 执行结果里的 result（例如新建的密钥）只显示这一次。
final class NavActionSheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let node: JSON
    private let action: String
    private let fields: [JSON]
    private let onDone: () -> Void
    private var controls: [String: NSView] = [:]
    private var plan: JSON = .null
    private var params: JSON = [:]
    private var step = "form"
    private let typed = NSTextField.input("")
    private let buttons = NSStackView()

    init(server: String, conn: Conn, node: JSON, action: String, onDone: @escaping () -> Void) {
        self.server = server; self.conn = conn; self.node = node; self.action = action; self.onDone = onDone
        fields = DriverUIRegistry.ui(conn.driver)?.actionFields?(action, node) ?? NavActions.fields(action, node)
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var isDanger: Bool { NavActions.danger.contains(action) }
    private var confirmName: String { node["name"].str }
    private var language: String { Store.shared.server(server)?.language(of: conn) ?? "" }

    private func label(_ f: JSON) -> String {
        let k = f["label"].string ?? ("explorer.actField." + f["key"].str)
        return L10n.has(k) ? tr(k) : f["key"].str
    }

    override func loadView() {
        // 标签列按最长的标签定宽（130～220），长标签不被截断
        let widest = fields.map { ((label($0) + ($0["required"].boolValue ? " *" : "") + "：") as NSString).size(withAttributes: [.font: Theme.font]).width }.max() ?? 0
        labelWidth = min(220, max(130, ceil(widest) + 6))
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        buttons.orientation = .horizontal
        buttons.spacing = 6
        let tk = "explorer.actTitle." + action
        build(title: L10n.has(tk) ? tr(tk, ["name": node["name"].str]) : tr("explorer.act." + action), buttons: [cancel, buttons])
        step = fields.isEmpty ? "preview" : "form"
        render()
        if fields.isEmpty { preview() }
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        buttons.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if step == "form" {
            for f in fields {
                let key = f["key"].str
                let v: NSView
                switch f["type"].str {
                case "select":
                    let p = (controls[key] as? NSPopUpButton) ?? {
                        let p = NSPopUpButton()
                        for o in f["options"].stringArray { p.addItem(withTitle: o); p.lastItem?.representedObject = o }
                        if let i = p.itemArray.firstIndex(where: { ($0.representedObject as? String) == f["value"].str }) { p.selectItem(at: i) }
                        return p
                    }()
                    v = p
                case "json", "textarea":
                    let s = (controls[key] as? NSScrollView) ?? codeArea(f["value"].str, placeholder: f["placeholder"].str)
                    v = s
                default:
                    let t = (controls[key] as? NSTextField) ?? {
                        let t = NSTextField.input(f["value"].str, placeholder: f["placeholder"].str)
                        t.font = Theme.mono(12)
                        t.widthAnchor.constraint(equalToConstant: 320).isActive = true
                        return t
                    }()
                    v = t
                }
                controls[key] = v
                row(label(f) + (f["required"].boolValue ? " *" : ""), v, top: ["json", "textarea"].contains(f["type"].str) ? 3 : nil)
            }
            buttons.addArrangedSubview(Button(title: tr("explorer.actPreview"), primary: true) { [weak self] in self?.preview() })
            return
        }
        // 预览
        if !fields.isEmpty { buttons.addArrangedSubview(Button(title: tr("common.back")) { [weak self] in self?.step = "form"; self?.render() }) }
        for w in plan["warnings"].stringArray { note(w, color: Palette.color("warning")) }
        if let n = plan["count"].int { note(tr("explorer.actCount", ["n": String(n)])) }
        let stmts = plan["statements"].stringArray
        if !plan["atomic"].boolValue && stmts.count > 1 && plan.isObject { note(tr("table.nonAtomic"), color: Palette.color("warning")) }
        if stmts.isEmpty {
            if plan.isObject { note(tr("explorer.actNothing")) }
        } else {
            let ed = CodeEditor(lineNumbers: false, editable: false)
            ed.language = language
            ed.string = stmts.joined(separator: "\n")
            ed.translatesAutoresizingMaskIntoConstraints = false
            ed.heightAnchor.constraint(equalToConstant: min(260, CGFloat(stmts.count) * 18 + 30)).isActive = true
            form.addArrangedSubview(ed)
            ed.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
            if isDanger {
                typed.font = Theme.mono(12)
                typed.widthAnchor.constraint(equalToConstant: 300).isActive = true
                watch(typed) { [weak self] _ in self?.updateRun() }
                form.addArrangedSubview(vstack([NSTextField.label(tr("explorer.actTypeName", ["name": confirmName]), font: Theme.font), typed], spacing: 5))
            }
        }
        let run = Button(title: tr("explorer.actRun"), primary: !isDanger) { [weak self] in self?.execute() }
        if isDanger || conn.isProd { run.attributedTitle = NSAttributedString(string: run.title, attributes: [.foregroundColor: Palette.color("danger"), .font: run.font ?? Theme.font]) }
        run.identifier = .init("run")
        buttons.addArrangedSubview(run)
        updateRun()
    }

    private func codeArea(_ value: String, placeholder: String) -> NSScrollView {
        let tv = PlaceholderTextView()
        tv.placeholder = placeholder
        tv.isRichText = false
        tv.font = Theme.mono(12)
        tv.string = value
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.isAutomaticDashSubstitutionEnabled = false
        tv.textContainerInset = NSSize(width: 4, height: 5)
        tv.isVerticallyResizable = true
        tv.autoresizingMask = [.width]
        tv.setAccessibilityPlaceholderValue(placeholder)
        let s = NSScrollView()
        s.documentView = tv
        s.hasVerticalScroller = true
        s.borderType = .bezelBorder
        s.translatesAutoresizingMaskIntoConstraints = false
        s.widthAnchor.constraint(equalToConstant: 380).isActive = true
        s.heightAnchor.constraint(equalToConstant: 90).isActive = true
        return s
    }

    private func value(_ key: String) -> String {
        switch controls[key] {
        case let p as NSPopUpButton: return (p.selectedItem?.representedObject as? String) ?? ""
        case let s as NSScrollView: return (s.documentView as? NSTextView)?.string ?? ""
        case let t as NSTextField: return t.stringValue
        default: return ""
        }
    }

    /// 表单值转成 params：数字字段转数字，JSON 字段解析（raw 时校验后按原文传），空的可选字段不传；返回出错的字段
    private func collect() -> (JSON, JSON?) {
        var out = JSONObject()
        for f in fields {
            let key = f["key"].str
            let rawText = value(key)
            let raw = rawText.trimmingCharacters(in: .whitespacesAndNewlines)
            if raw.isEmpty {
                if f["required"].boolValue { return (.null, f) }
                continue
            }
            switch f["type"].str {
            case "number":
                guard let d = Double(raw) else { return (.null, f) }
                out[key] = JSON(d)
            case "json":
                guard let v = try? JSON.parse(raw) else { return (.null, f) }
                out[key] = f["raw"].boolValue ? JSON(raw) : v
            case "textarea": out[key] = JSON(rawText)
            default: out[key] = JSON(raw)
            }
        }
        return (.object(out), nil)
    }

    private func body(_ execute: Bool) -> JSON {
        var b: JSON = ["action": JSON(action), "db": JSON(node["ref"]["db"].str), "table": JSON(node["ref"]["table"].str), "params": params, "execute": JSON(execute)]
        if !node["ref"]["catalog"].str.isEmpty { b["catalog"] = node["ref"]["catalog"] }
        return b
    }

    private func updateRun() {
        let ok = plan.isObject && !plan["statements"].arrayValue.isEmpty && (!isDanger || typed.stringValue.trimmingCharacters(in: .whitespaces) == confirmName)
        (buttons.arrangedSubviews.first { $0.identifier?.rawValue == "run" } as? NSButton)?.isEnabled = ok
    }

    private func preview() {
        let (p, bad) = collect()
        if let bad { msg.show(tr("explorer.actFieldBad", ["field": label(bad)])); return }
        params = p
        msg.clear()
        Task {
            do {
                plan = try await API.post(server, "/connections/\(conn.id)/actions", body(false))
                step = "preview"
            } catch {
                msg.show(errorText(error))
                if !fields.isEmpty { return }
                step = "preview"
            }
            render()
        }
    }

    private func execute() {
        Task {
            if isDanger && conn.isProd {
                guard await Dialogs.confirm(tr("dataio.prodDangerTitle"), message: tr("explorer.actProdHint", ["conn": conn.name]), ok: tr("common.confirm"), danger: true, in: view.window) else { return }
            }
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/actions", body(true))
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("explorer.actFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                Toast.success(tr("explorer.actDone", ["name": node["name"].str]), in: parentWindow)
                let parent = parentWindow
                dismiss()
                onDone()
                PlanResult.show(r["result"], in: parent)
            } catch { msg.show(errorText(error)) }
        }
    }
}

/// 执行结果里只显示一次的内容（新建 API Key 的密钥等）
enum PlanResult {
    static func show(_ r: JSON, in window: NSWindow?) {
        guard r.isObject, !(r.object?.pairs.isEmpty ?? true), NSApp.activationPolicy() != .prohibited else { return }
        // 只有后台任务号（例如 ES 的 reindex）：不是只显示一次的密钥，普通提示即可
        if let pairs = r.object?.pairs, pairs.count == 1, pairs[0].0 == "task" {
            Toast.show(L10n.has("es.plan.task") ? tr("es.plan.task", ["task": pairs[0].1.str]) : pairs[0].1.str, in: window)
            return
        }
        let a = NSAlert()
        a.messageText = tr("dbusers.resultTitle")
        a.informativeText = tr("dbusers.resultHint")
        let text = (r.object?.pairs ?? []).map { "\($0.0): \($0.1.isString ? $0.1.str : $0.1.encoded())" }.joined(separator: "\n")
        let f = NSTextField.label(text, font: Theme.mono(12))
        f.isSelectable = true
        f.maximumNumberOfLines = 0
        f.lineBreakMode = .byCharWrapping
        f.preferredMaxLayoutWidth = 380
        f.frame = NSRect(x: 0, y: 0, width: 380, height: min(200, CGFloat(text.split(separator: "\n").count) * 18 + 10))
        a.accessoryView = f
        a.addButton(withTitle: tr("common.copy"))
        a.addButton(withTitle: tr("common.close"))
        let done: (NSApplication.ModalResponse) -> Void = { resp in if resp == .alertFirstButtonReturn { Clipboard.copy(text) } }
        if let w = window { a.beginSheetModal(for: w) { resp in MainActor.assumeIsolated { done(resp) } } } else { done(a.runModal()) }
    }
}

// MARK: - 通用的预览 / 执行对话框

/// 预览并执行一个先预览后执行的请求（/designer、/actions 等，body 里 execute 由这里填）：显示将执行的命令，确认后执行。
/// 驱动的结构页、新建索引 / 模板等都用它；onDone 收到执行响应（失败或取消不调用）。
final class PlanSheet: ScrollSheet {
    private let server: String
    private let conn: Conn
    private let titleText: String
    private let path: String
    private let body: JSON
    private let danger: Bool
    private let confirmName: String
    private let onDone: (JSON) -> Void
    private var plan: JSON = .null
    private let typed = NSTextField.input("")
    private let run = Button(title: tr("explorer.actRun"), primary: true)

    init(server: String, conn: Conn, title: String, path: String, body: JSON, danger: Bool = false, confirmName: String = "", onDone: @escaping (JSON) -> Void) {
        self.server = server; self.conn = conn; self.titleText = title; self.path = path; self.body = body; self.danger = danger; self.confirmName = confirmName; self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        run.handler = { [weak self] in self?.execute() }
        run.isEnabled = false
        build(title: titleText, buttons: [cancel, run])
        form.addArrangedSubview(NSTextField.label(tr("common.loading"), font: Theme.smallFont, color: .secondaryLabelColor))
        Task {
            var b = body
            b["execute"] = false
            do { plan = try await API.post(server, "/connections/\(conn.id)" + path, b) } catch { msg.show(errorText(error)) }
            render()
        }
    }

    private func render() {
        form.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for w in plan["warnings"].stringArray { note(w, color: Palette.color("warning")) }
        let stmts = plan["statements"].stringArray
        if !stmts.isEmpty {
            let ed = CodeEditor(lineNumbers: false, editable: false)
            ed.language = Store.shared.server(server)?.language(of: conn) ?? ""
            ed.string = stmts.joined(separator: "\n")
            ed.translatesAutoresizingMaskIntoConstraints = false
            ed.heightAnchor.constraint(equalToConstant: min(320, CGFloat(stmts.count) * 18 + 30)).isActive = true
            form.addArrangedSubview(ed)
            ed.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
        } else if plan.isObject {
            note(tr("explorer.actNothing"))
        }
        if danger && !confirmName.isEmpty && !stmts.isEmpty {
            typed.font = Theme.mono(12)
            typed.widthAnchor.constraint(equalToConstant: 300).isActive = true
            watch(typed) { [weak self] _ in self?.update() }
            form.addArrangedSubview(vstack([NSTextField.label(tr("explorer.actTypeName", ["name": confirmName]), font: Theme.font), typed], spacing: 5))
        }
        if danger || conn.isProd { run.attributedTitle = NSAttributedString(string: run.title, attributes: [.foregroundColor: Palette.color("danger"), .font: run.font ?? Theme.font]) }
        update()
    }

    private func update() {
        run.isEnabled = !plan["statements"].arrayValue.isEmpty && (!danger || confirmName.isEmpty || typed.stringValue.trimmingCharacters(in: .whitespaces) == confirmName)
    }

    private func execute() {
        Task {
            if conn.isProd {
                guard await Dialogs.confirm(tr("dataio.prodDangerTitle"), message: tr("explorer.actProdHint", ["conn": conn.name]), ok: tr("common.confirm"), danger: true, in: view.window) else { return }
            }
            var b = body
            b["execute"] = true
            do {
                let r = try await API.post(server, "/connections/\(conn.id)" + path, b)
                if let at = r["failed_at"].int, at >= 0 {
                    msg.show(tr("explorer.actFailed", ["n": String(at + 1), "applied": String(r["applied"].intValue), "err": r["error"].str]))
                    return
                }
                let parent = parentWindow
                dismiss()
                onDone(r)
                PlanResult.show(r["result"], in: parent)
            } catch { msg.show(errorText(error)) }
        }
    }
}

/// 驱动没有登记某种专属标签时的占位（例如旧服务器的结构标签）
final class UnsupportedTab: TabController {
    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        let l = NSTextField.label(tr("dbusers.unsupported"), font: Theme.font, color: .secondaryLabelColor)
        root.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.centerXAnchor.constraint(equalTo: root.centerXAnchor), l.centerYAnchor.constraint(equalTo: root.centerYAnchor)])
        view = root
    }
}
