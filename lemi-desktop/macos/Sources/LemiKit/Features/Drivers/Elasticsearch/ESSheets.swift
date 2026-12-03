import AppKit

// Elasticsearch 的对话框（同网页版 CreateIndexDialog / TemplateDialog / ActionFormDialog / DocEditor）：
// 新建索引、新建与编辑模板、动作参数表单、整篇文档编辑器。前三个填完都交给 PlanSheet 先预览后执行。

/// 动作参数表单的一个字段（同网页版 FormSpec）
struct ESField {
    var key: String
    var label: String
    /// text / number / json / select
    var type: String
    var required = false
    var value = ""
    var placeholder = ""
    /// select 的选项：(值, 显示)
    var options: [(String, String)] = []
}

/// ES 对话框的公共排法：标签在上、控件在下（JSON 编辑框多、标签也长），控件占满宽度
class ESFormSheet: ScrollSheet {
    @discardableResult
    func field(_ label: String, _ control: NSView, required: Bool = false, trailing: [NSView] = [], full: Bool = true) -> NSView {
        let v = stackedField(label, control, required: required, trailing: trailing, full: full)
        form.addArrangedSubview(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        v.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
        return v
    }

    /// 标签 + 控件竖排（可以几个并排放进一行）
    func stackedField(_ label: String, _ control: NSView, required: Bool = false, trailing: [NSView] = [], full: Bool = true) -> NSStackView {
        let l = NSTextField.label(label + (required ? " *" : ""), font: Theme.font(12.5, .medium), color: .labelColor)
        let head: NSView = trailing.isEmpty ? l : hstack([l, spacer()] + trailing, spacing: 6)
        let v = vstack([head, control], spacing: 6)
        head.translatesAutoresizingMaskIntoConstraints = false
        head.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        if full {
            control.translatesAutoresizingMaskIntoConstraints = false
            control.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        }
        return v
    }

    func cancelButton() -> Button {
        let b = Button(title: tr("common.cancel")) { [weak self] in self?.dismiss() }
        b.keyEquivalent = "\u{1b}"
        return b
    }
}

// MARK: - 动作参数

/// 驱动动作（/actions 的 es_* 动作）的参数表单：填完交回 params（数字字段转数字、JSON 字段解析），由调用方预览执行
final class ESActionSheet: ESFormSheet {
    private let titleText: String
    private let fields: [ESField]
    private let onSubmit: (JSON, NSWindow?) -> Void
    private var controls: [String: NSView] = [:]

    init(title: String, fields: [ESField], onSubmit: @escaping (JSON, NSWindow?) -> Void) {
        titleText = title
        self.fields = fields
        self.onSubmit = onSubmit
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 按字段多少定对话框高度
    static func size(_ fields: [ESField]) -> NSSize {
        let h = fields.reduce(150) { $0 + ($1.type == "json" ? 200 : 64) }
        return NSSize(width: 560, height: CGFloat(min(640, max(320, h))))
    }

    override func loadView() {
        let ok = Button(title: tr("explorer.actPreview"), primary: true) { [weak self] in self?.submit() }
        build(title: titleText, buttons: [cancelButton(), ok])
        form.spacing = 16
        for f in fields {
            let c: NSView
            switch f.type {
            case "select":
                let p = NSPopUpButton()
                for (v, l) in f.options {
                    p.addItem(withTitle: l)
                    p.lastItem?.representedObject = v
                }
                if let i = f.options.firstIndex(where: { $0.0 == f.value }) { p.selectItem(at: i) }
                c = p
            case "json":
                c = ESCodeField(f.value, placeholder: f.placeholder, height: 140)
            default:
                let t = NSTextField.input(f.value, placeholder: f.placeholder)
                t.font = Theme.mono(12.5)
                c = t
            }
            controls[f.key] = c
            field(f.label, c, required: f.required, full: f.type != "select")
        }
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        if let first = fields.first(where: { $0.type == "text" || $0.type == "number" }), let t = controls[first.key] { view.window?.makeFirstResponder(t) }
    }

    private func value(_ f: ESField) -> String {
        switch controls[f.key] {
        case let p as NSPopUpButton: return (p.selectedItem?.representedObject as? String) ?? ""
        case let e as ESCodeField: return e.string
        case let t as NSTextField: return t.stringValue
        default: return ""
        }
    }

    /// 表单值转成 params：空的可选字段不传
    func params() -> JSON? {
        var out = JSONObject()
        for f in fields {
            let raw = value(f).trimmingCharacters(in: .whitespacesAndNewlines)
            if raw.isEmpty {
                if f.required { msg.show(tr("explorer.actFieldBad", ["field": f.label])); return nil }
                continue
            }
            switch f.type {
            case "number":
                guard let d = Double(raw), d.isFinite else { msg.show(tr("explorer.actFieldBad", ["field": f.label])); return nil }
                out[f.key] = JSON(d)
            case "json":
                guard let j = try? JSON.parse(raw) else { msg.show(tr("explorer.actFieldBad", ["field": f.label])); return nil }
                out[f.key] = j
            default:
                out[f.key] = JSON(raw)
            }
        }
        return .object(out)
    }

    private func submit() {
        view.window?.makeFirstResponder(nil)
        guard let p = params() else { return }
        let parent = parentWindow
        dismiss()
        onSubmit(p, parent)
    }
}

// MARK: - 新建索引

/// 新建索引（docs/drivers/elasticsearch.md §8.1）：名称、主分片与副本、映射（可从已有索引复制）、别名、其他设置 →
/// POST /designer {db: "_", table: "", spec: {kind: "index", name, mappings, settings, aliases}} 先预览再执行
final class ESCreateIndexSheet: ESFormSheet {
    static let size = NSSize(width: 680, height: 720)
    private let server: String
    private let conn: Conn
    private let onDone: () -> Void
    private var known: [String]?
    private let nameField = NSTextField.input("", placeholder: "logs-2026.12")
    private let shards = NSTextField.input("1")
    private let replicas = NSTextField.input("1")
    private let copyFrom = NSPopUpButton()
    private let mappings = ESCodeField("{\n  \"properties\": {\n  }\n}", height: 200, lineNumbers: true)
    private let aliases = NSTextField.input("", placeholder: "logs-read, logs-current")
    private let settings = ESCodeField("", placeholder: #"{"index.refresh_interval": "30s"}"#, height: 96)

    /// known：可以复制映射的已有对象（自测时直接给，不取补全快照）
    init(server: String, conn: Conn, known: [String]? = nil, onDone: @escaping () -> Void) {
        self.server = server
        self.conn = conn
        self.known = known
        self.onDone = onDone
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let ok = Button(title: tr("explorer.actPreview"), primary: true) { [weak self] in self?.submit() }
        build(title: tr("es.create.title"), buttons: [cancelButton(), ok])
        form.spacing = 16
        for f in [nameField, shards, replicas, aliases] { f.font = Theme.mono(12.5) }
        field(tr("es.create.name"), nameField, required: true)
        for f in [shards, replicas] {
            f.translatesAutoresizingMaskIntoConstraints = false
            f.widthAnchor.constraint(equalToConstant: Theme.s(150)).isActive = true
        }
        let pair = hstack([stackedField(tr("es.create.shards"), shards, full: false), stackedField(tr("es.create.replicas"), replicas, full: false), spacer()], spacing: 16, align: .top)
        form.addArrangedSubview(pair)
        pair.translatesAutoresizingMaskIntoConstraints = false
        pair.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
        copyFrom.controlSize = .small
        copyFrom.font = Theme.smallFont
        copyFrom.target = self
        copyFrom.action = #selector(copyMapping)
        fillKnown()
        field(tr("es.create.mappings"), mappings, trailing: [NSTextField.label(tr("es.create.copyFrom"), font: Theme.smallFont, color: .secondaryLabelColor), copyFrom])
        field(tr("es.create.aliases"), aliases)
        field(tr("es.create.settings"), settings)
        if known == nil {
            Task {
                // 没有也能建
                if let r = try? await API.get(server, "/connections/\(conn.id)/databases/_/completion") { known = r["tables"].keys.sorted() } else { known = [] }
                fillKnown()
            }
        }
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        view.window?.makeFirstResponder(nameField)
    }

    private func fillKnown() {
        copyFrom.removeAllItems()
        copyFrom.addItem(withTitle: tr("es.create.copyNone"))
        copyFrom.lastItem?.representedObject = ""
        for k in known ?? [] {
            copyFrom.addItem(withTitle: k)
            copyFrom.lastItem?.representedObject = k
        }
        copyFrom.isEnabled = !(known ?? []).isEmpty
    }

    @objc private func copyMapping() {
        guard let n = copyFrom.selectedItem?.representedObject as? String, !n.isEmpty else { return }
        msg.clear()
        Task {
            do {
                let r = try await API.get(server, "/connections/\(conn.id)/databases/_/tables/\(API.seg(n))")
                mappings.string = (r["mapping"].isNull ? ["properties": [:]] : r["mapping"]).pretty()
            } catch {
                msg.show(tr("es.create.loadMapping", ["err": errorText(error)]))
            }
        }
    }

    private func submit() {
        view.window?.makeFirstResponder(nil)
        msg.clear()
        let n = nameField.stringValue.trimmingCharacters(in: .whitespaces)
        guard ESForms.indexNameOK(n) else { msg.show(tr("es.create.nameBad")); return }
        let m = ESForms.parseObject(mappings.string)
        if m == .invalid { msg.show(tr("es.create.jsonBad", ["field": tr("es.create.mappings")])); return }
        let extra = ESForms.parseObject(settings.string)
        if extra == .invalid { msg.show(tr("es.create.jsonBad", ["field": tr("es.create.settings")])); return }
        var s = ESForms.object(settings.string)?.object ?? JSONObject()
        // 主分片要正整数、副本要非负整数，不合法的不传（同网页版）
        if let d = Double(shards.stringValue.trimmingCharacters(in: .whitespaces)), d == d.rounded(), d > 0 { s["index.number_of_shards"] = JSON(d) }
        if let d = Double(replicas.stringValue.trimmingCharacters(in: .whitespaces)), d == d.rounded(), d >= 0 { s["index.number_of_replicas"] = JSON(d) }
        var spec: JSON = ["kind": "index", "name": JSON(n), "mappings": ESForms.object(mappings.string) ?? [:], "settings": .object(s)]
        let al = ESForms.splitNames(aliases.stringValue)
        if !al.isEmpty {
            var o = JSONObject()
            for a in al { o[a] = [:] }
            spec["aliases"] = .object(o)
        }
        ESUI.openPlan(server: server, conn: conn, window: view.window, title: tr("es.create.title") + " · " + n, path: "/designer",
                      body: ["db": "_", "table": "", "spec": spec]) { [weak self] _ in
            self?.dismiss()
            self?.onDone()
        }
    }
}

// MARK: - 模板

/// 新建或编辑模板（docs/drivers/elasticsearch.md §8.1）：类型（索引模板 / 组件模板）、名称、定义 JSON →
/// POST /designer {db: "_", table: ""（新建）或 "_index_template/<名>" 等, spec: {kind, name, template}} 先预览再执行。
/// 编辑时类型与名称不能改
final class ESTemplateSheet: ESFormSheet {
    static let size = NSSize(width: 720, height: 700)
    private let server: String
    private let conn: Conn
    private let table: String
    private let editing: Bool
    private var kind: String
    private let onDone: () -> Void
    private let kindPopup = NSPopUpButton()
    private let nameField: NSTextField
    private let bodyField: ESCodeField

    init(server: String, conn: Conn, kind: String? = nil, name: String = "", table: String = "", template: JSON? = nil, onDone: @escaping () -> Void) {
        self.server = server
        self.conn = conn
        self.table = table
        self.onDone = onDone
        editing = !name.isEmpty
        let k = kind ?? "index_template"
        self.kind = k
        nameField = NSTextField.input(name, placeholder: "logs")
        bodyField = ESCodeField((template ?? ESForms.templateSkeleton(k)).pretty(), height: 450, lineNumbers: true)
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let ok = Button(title: tr("es.template.save"), primary: true) { [weak self] in self?.submit() }
        build(title: editing ? tr("es.template.editTitle") : tr("es.template.newTitle"), buttons: [cancelButton(), ok])
        form.spacing = 16
        var kinds = ["index_template", "component_template"]
        if editing && kind == "legacy_template" { kinds.append("legacy_template") }
        for k in kinds {
            kindPopup.addItem(withTitle: tr("es.template." + k))
            kindPopup.lastItem?.representedObject = k
        }
        kindPopup.selectItem(at: kinds.firstIndex(of: kind) ?? 0)
        kindPopup.isEnabled = !editing
        kindPopup.target = self
        kindPopup.action = #selector(kindChanged)
        nameField.font = Theme.mono(12.5)
        nameField.isEnabled = !editing
        let k = stackedField(tr("es.template.kind"), kindPopup)
        let n = stackedField(tr("es.template.name"), nameField, required: true)
        k.widthAnchor.constraint(equalToConstant: Theme.s(200)).isActive = true
        let pair = hstack([k, n], spacing: 12, align: .top)
        form.addArrangedSubview(pair)
        pair.translatesAutoresizingMaskIntoConstraints = false
        pair.widthAnchor.constraint(equalTo: form.widthAnchor, constant: -4).isActive = true
        field(tr("es.template.body"), bodyField)
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        if !editing { view.window?.makeFirstResponder(nameField) }
    }

    /// 换类型时换成那种模板的骨架（编辑时不能换）
    @objc private func kindChanged() {
        kind = (kindPopup.selectedItem?.representedObject as? String) ?? kind
        if !editing { bodyField.string = ESForms.templateSkeleton(kind).pretty() }
    }

    private func submit() {
        view.window?.makeFirstResponder(nil)
        msg.clear()
        let n = nameField.stringValue.trimmingCharacters(in: .whitespaces)
        guard !n.isEmpty else { msg.show(tr("es.template.nameBad")); return }
        guard let tpl = ESForms.object(bodyField.string) else { msg.show(tr("es.template.bodyBad")); return }
        let title = (editing ? tr("es.template.editTitle") : tr("es.template.newTitle")) + " · " + n
        ESUI.openPlan(server: server, conn: conn, window: view.window, title: title, path: "/designer",
                      body: ["db": "_", "table": JSON(table), "spec": ["kind": JSON(kind), "name": JSON(n), "template": tpl]]) { [weak self] _ in
            self?.dismiss()
            self?.onDone()
        }
    }
}

// MARK: - 整篇文档

/// 整篇文档编辑器（docs/drivers/elasticsearch.md §6）：POST /data/cell 取整篇 _source → JSON 编辑 → 与原文按顶层字段比较，
/// 改动的字段放进 set（原值放进 old，乐观并发：服务端按 old 比较当前值，被别人改过就报「已被别人修改」），删掉的字段为 {"$none": true}
/// → POST /data/apply 先预览（dry_run）再提交。不可编辑时只读查看
final class ESDocSheet: SheetController {
    static let size = NSSize(width: 800, height: 660)
    private let server: String
    private let conn: Conn
    private let db: String
    private let table: String
    private let catalog: String
    private let key: JSONObject
    private let editable: Bool
    private let preset: JSON?
    private let onSaved: () -> Void
    private var original: JSONObject?
    private let msg = MessageBar()
    private let content = NSStackView()
    private var editor: ESCodeField?
    private var statements: ESCodeField?
    private lazy var previewBtn: Button = {
        let b = Button(title: tr("es.doc.preview")) { [weak self] in self?.preview() }
        b.image = Icons.image("code", size: Theme.s(12))
        b.imagePosition = .imageLeading
        return b
    }()
    private lazy var submitBtn: Button = {
        let b = Button(title: tr("es.doc.submit"), primary: true) { [weak self] in self?.submit() }
        b.image = Icons.image("check", size: Theme.s(12))
        b.imagePosition = .imageLeading
        return b
    }()
    private var busy = false { didSet { previewBtn.isEnabled = !busy; submitBtn.isEnabled = !busy } }

    /// key：行的键（_id、_index、_routing）；preset：自测用的单元格值（{"$json": 文档}），有它时不发请求
    init(server: String, conn: Conn, db: String, table: String, catalog: String = "", key: JSONObject, editable: Bool, preset: JSON? = nil,
         onSaved: @escaping () -> Void) {
        self.server = server
        self.conn = conn
        self.db = db
        self.table = table
        self.catalog = catalog
        self.key = key
        self.editable = editable
        self.preset = preset
        self.onSaved = onSaved
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    override func loadView() {
        let cancel = Button(title: editable ? tr("common.cancel") : tr("common.close")) { [weak self] in self?.dismiss() }
        cancel.keyEquivalent = "\u{1b}"
        previewBtn.isHidden = true
        submitBtn.isHidden = true
        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 10
        content.setContentHuggingPriority(.init(1), for: .vertical)
        let id = key["_id"]?.str ?? ""
        view = layout(title: tr("es.doc.title", ["id": id]), content: content, buttons: editable ? [cancel, previewBtn, submitBtn] : [cancel], message: msg)
        showLoading()
        if let p = preset { apply(p) } else { Task { await fetch() } }
    }

    private func body(_ extra: JSON) -> JSON {
        var b: JSON = ["db": JSON(db), "table": JSON(table)]
        for (k, v) in extra.object?.pairs ?? [] { b[k] = v }
        if !catalog.isEmpty { b["catalog"] = JSON(catalog) }
        return b
    }

    /// 文档在哪：索引 · routing=…
    private var whereText: String {
        let idx = key["_index"]?.str ?? ""
        let routing = key["_routing"]?.str ?? ""
        return [idx.isEmpty ? table : idx, routing.isEmpty ? "" : "routing=" + routing].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private func setContent(_ views: [NSView], fill: NSView? = nil) {
        content.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for v in views {
            content.addArrangedSubview(v)
            v.translatesAutoresizingMaskIntoConstraints = false
            v.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        }
        if let fill {
            fill.setContentHuggingPriority(.init(1), for: .vertical)
            fill.setContentCompressionResistancePriority(.init(1), for: .vertical)
        } else {
            content.addArrangedSubview(spacer())
        }
    }

    private func whereLabel() -> NSTextField {
        let l = ESKit.mono(whereText, color: .secondaryLabelColor, size: 11.5)
        l.isSelectable = true
        return l
    }

    private func showLoading() {
        setContent([whereLabel(), NSTextField.label(tr("common.loading"), font: Theme.font, color: .secondaryLabelColor)])
    }

    private func fetch() async {
        do {
            let r = try await API.post(server, "/connections/\(conn.id)/data/cell", body(["column": "_source", "key": .object(key)]))
            apply(r["value"])
        } catch {
            setContent([whereLabel()])
            msg.show(errorText(error))
        }
    }

    /// 读到的 _source 单元格：{"$json": 对象} 才能编辑；截断的太大，其余不是对象
    private func apply(_ v: JSON) {
        if let o = v["$json"].object {
            original = o
            showEditor(JSON.object(o).pretty())
        } else {
            setContent([whereLabel()])
            msg.show(v.object?["$trunc"] != nil ? tr("es.doc.tooLarge") : tr("es.doc.notObject"))
        }
    }

    private func showEditor(_ text: String) {
        let ed = ESCodeField(text, editable: editable, lineNumbers: true)
        editor = ed
        var views: [NSView] = [whereLabel()]
        if !editable {
            let icon = NSImageView(image: Icons.image("lock", size: Theme.s(13), color: .secondaryLabelColor))
            views.append(hstack([icon, NSTextField.label(tr("es.doc.readOnly"), font: Theme.font(12.5), color: .secondaryLabelColor), spacer()], spacing: 6))
        }
        views.append(ed)
        if let s = statements { views.append(s) }
        setContent(views, fill: ed)
        previewBtn.isHidden = !editable
        submitBtn.isHidden = !editable
    }

    /// 解析编辑后的文本并算出修改；不合法时给出错误、返回 nil
    private func changes() -> (set: JSON, old: JSON)? {
        msg.clear()
        guard let text = editor?.string, let next = try? JSON.parse(text) else { msg.show(tr("es.doc.invalid")); return nil }
        guard let obj = next.object else { msg.show(tr("es.doc.notObject")); return nil }
        guard let ch = ESForms.docChanges(original ?? JSONObject(), obj) else { msg.show(tr("es.doc.noChange")); return nil }
        return ch
    }

    private func change(_ ch: (set: JSON, old: JSON)) -> JSON {
        [["op": "update", "key": .object(key), "set": ch.set, "old": ch.old]]
    }

    private func preview() {
        guard let ch = changes() else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/data/apply", body(["changes": change(ch), "dry_run": true]))
                showStatements(r["statements"].stringArray)
            } catch { msg.show(errorText(error)) }
        }
    }

    /// 预览出的请求显示在编辑框下面
    func showStatements(_ list: [String]) {
        statements?.removeFromSuperview()
        statements = nil
        guard !list.isEmpty, editor != nil else { return }
        let text = list.joined(separator: "\n\n")
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false).count
        let s = ESCodeField(text, language: "es", height: min(170, CGFloat(lines) * 18 + 22), editable: false)
        s.color = NSColor.labelColor.withAlphaComponent(0.03)
        s.editor.textView.backgroundColor = .clear
        statements = s
        content.addArrangedSubview(s)
        s.translatesAutoresizingMaskIntoConstraints = false
        s.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
    }

    private func submit() {
        guard let ch = changes() else { return }
        Task {
            if conn.isProd {
                guard await Dialogs.confirm(tr("table.prodTitle"), message: tr("table.prodHint", ["n": "1", "name": conn.name]), ok: tr("table.submit"),
                                            danger: true, in: view.window) else { return }
            }
            busy = true
            defer { busy = false }
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/data/apply", body(["changes": change(ch)]))
                if let at = r["failed_at"].int, at >= 0 {
                    // 被别人改过或删掉时服务端报「该行已被别人修改或删除」
                    msg.show(r["error"].string.flatMap { $0.isEmpty ? nil : $0 } ?? tr("table.applyFailedNone", ["n": "1", "err": ""]))
                    return
                }
                Toast.success(tr("es.doc.saved"), in: parentWindow)
                dismiss()
                onSaved()
            } catch { msg.show(errorText(error)) }
        }
    }
}
