import AppKit

/// MongoDB 整篇文档编辑器（同网页版 drivers/mongodb/DocEditor.vue，docs/drivers/mongodb.md §7.3）：
/// - 编辑 / 查看：POST /data/cell（column 为空）取回整篇文档（Lemi 文档 JSON，字段顺序不变），保存时提交 replace，
///   args.old 为取回时的紧凑原文，服务端整篇比较做乐观并发，别人改过就报冲突；
/// - 复制为新文档：取回后去掉 _id，按新增保存；新增：空文档。新增提交 insert 的 args.doc；
/// - 提交的是编辑器里的原文（字段顺序、数字写法原样），只认标准 JSON（Extended JSON 的 $oid、$date、$numberLong 等包装照常写），
///   不合法时标出行列并把光标放过去。
final class MongoDocEditor: SheetController {
    enum Mode { case edit, view, copy, insert }

    static let size = NSSize(width: 760, height: 620)

    private let server: String
    private let conn: Conn
    private let db: String
    private let table: String
    private let catalog: String
    private let mode: Mode
    /// {"_id": 单元格}（新增时为 null）
    private let docKey: JSON
    /// 自测：直接给整篇文档（/data/cell 返回的 value），不取数
    private let preset: JSON?
    private let onSaved: () -> Void

    private let editor = CodeEditor(lineNumbers: true, editable: true)
    private let editorBox = ColorView(color: .textBackgroundColor)
    private let loadingLabel = NSTextField.label(tr("common.loading"), font: Theme.font, color: .secondaryLabelColor)
    private let previewEditor = CodeEditor(lineNumbers: false, editable: false)
    private let previewBox = ColorView(color: .textBackgroundColor)
    private var previewHeight: NSLayoutConstraint?
    private let msg = MessageBar()
    private lazy var msgRow = hstack([msg, spacer()], spacing: 0, align: .top)
    private let formatBtn = Button(title: tr("mongodb.doc.format"))
    private let cancelBtn = Button(title: tr("common.cancel"))
    private let previewBtn = Button(title: tr("table.previewCmd"))
    private let saveBtn = Button(title: tr("common.save"), primary: true)
    private var oldText = ""
    private var loading = false
    private var busy = false

    private var inserting: Bool { mode == .insert || mode == .copy }
    private var readOnly: Bool { mode == .view }

    init(server: String, conn: Conn, db: String, table: String, catalog: String = "", mode: Mode, docKey: JSON = .null,
         preset: JSON? = nil, onSaved: @escaping () -> Void) {
        self.server = server; self.conn = conn; self.db = db; self.table = table; self.catalog = catalog
        self.mode = mode; self.docKey = docKey; self.preset = preset; self.onSaved = onSaved
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 打开（以表单 sheet 显示在 window 上）
    static func open(server: String, conn: Conn, db: String, table: String, catalog: String, mode: Mode, docKey: JSON = .null,
                     window: NSWindow?, onSaved: @escaping () -> Void) {
        MongoDocEditor(server: server, conn: conn, db: db, table: table, catalog: catalog, mode: mode, docKey: docKey, onSaved: onSaved)
            .present(on: window, size: size)
    }

    private var titleText: String {
        if inserting { return tr("mongodb.doc.insertTitle") }
        return tr(readOnly ? "mongodb.doc.viewTitle" : "mongodb.doc.editTitle", ["id": MongoUI.cellText(docKey["_id"])])
    }

    override func loadView() {
        let title = NSTextField.label(titleText, font: .systemFont(ofSize: Theme.s(14), weight: .semibold))
        title.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        var head: [NSView] = [title, spacer()]
        if conn.isProd { head.append(Badge(tr("explorer.env.prod"), color: Palette.color("danger"))) }
        let place = NSTextField.label(db.isEmpty ? table : db + "." + table, font: Theme.smallFont, color: .tertiaryLabelColor)
        place.lineBreakMode = .byTruncatingMiddle
        place.setContentCompressionResistancePriority(.init(260), for: .horizontal)
        head.append(place)
        let headRow = hstack(head, spacing: 8)

        // 编辑器：带边框的框里，加载时显示「加载中」
        editor.language = "mongo"
        editor.isEditable = !readOnly
        editor.textView.setAccessibilityLabel(titleText)
        editor.onChange = { [weak self] in self?.hidePreview() }
        framed(editorBox, editor)
        editorBox.addSubview(loadingLabel)
        loadingLabel.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([loadingLabel.centerXAnchor.constraint(equalTo: editorBox.centerXAnchor),
                                     loadingLabel.centerYAnchor.constraint(equalTo: editorBox.centerYAnchor)])
        loadingLabel.isHidden = true
        editorBox.setContentHuggingPriority(.init(1), for: .vertical)
        editorBox.setContentCompressionResistancePriority(.init(1), for: .vertical)

        // 将执行的命令（预览后出现，改了文档就收起）：命令常常很长，按框宽折行
        previewEditor.language = "mongo"
        framed(previewBox, previewEditor)
        let tv = previewEditor.textView
        tv.isHorizontallyResizable = false
        tv.textContainer?.widthTracksTextView = true
        previewEditor.scrollView.hasHorizontalScroller = false
        previewBox.translatesAutoresizingMaskIntoConstraints = false
        previewHeight = previewBox.heightAnchor.constraint(equalToConstant: 60)
        previewHeight?.isActive = true
        previewBox.isHidden = true
        msgRow.isHidden = true

        // 按钮
        formatBtn.image = Icons.image("format", size: Theme.s(13))
        formatBtn.imagePosition = .imageLeading
        formatBtn.handler = { [weak self] in self?.format() }
        cancelBtn.title = readOnly ? tr("common.close") : tr("common.cancel")
        cancelBtn.keyEquivalent = "\u{1b}"
        cancelBtn.handler = { [weak self] in self?.dismiss() }
        previewBtn.image = Icons.image("code", size: Theme.s(13))
        previewBtn.imagePosition = .imageLeading
        previewBtn.handler = { [weak self] in self?.preview() }
        saveBtn.handler = { [weak self] in self?.save() }
        if conn.isProd {
            saveBtn.attributedTitle = NSAttributedString(string: saveBtn.title, attributes: [.foregroundColor: Palette.color("danger"), .font: saveBtn.font ?? Theme.font])
        }
        let bottom = readOnly ? hstack([spacer(), cancelBtn], spacing: 8) : hstack([formatBtn, spacer(), cancelBtn, previewBtn, saveBtn], spacing: 8)

        let v = vstack([headRow, editorBox, previewBox, msgRow, bottom], spacing: 10)
        v.edgeInsets = NSEdgeInsets(top: 18, left: 20, bottom: 16, right: 20)
        for x in v.arrangedSubviews {
            x.translatesAutoresizingMaskIntoConstraints = false
            x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -40).isActive = true
        }
        let root = ColorView(color: .windowBackgroundColor)
        root.pin(v)
        view = root

        switch mode {
        case .insert:
            editor.string = "{\n  \n}"
            focus(at: 4)
        default:
            if let preset { show(preset) } else { load() }
        }
    }

    /// 带 1 像素边框的编辑器底框
    private func framed(_ box: ColorView, _ ed: CodeEditor) {
        box.borderColor = .separatorColor
        box.cornerRadius = 5
        box.pin(ed, insets: NSEdgeInsets(top: 2, left: 2, bottom: 2, right: 2))
    }

    /// 编辑器下方的提示（错误、冲突）；空串收起
    private func setMessage(_ s: String) {
        msg.show(s)
        msgRow.isHidden = s.isEmpty
    }

    // MARK: 取数与显示

    private func base() -> JSON {
        var b: JSON = ["db": JSON(db), "table": JSON(table)]
        if !catalog.isEmpty { b["catalog"] = JSON(catalog) }
        return b
    }

    private func load() {
        setLoading(true)
        Task {
            var b = base()
            b["column"] = ""
            b["key"] = docKey
            do {
                let r = try await API.post(server, "/connections/\(conn.id)/data/cell", b)
                show(r["value"])
            } catch {
                setMessage(errorText(error))
            }
            setLoading(false)
        }
    }

    /// 显示取回的整篇文档（单元格编码 {"$json": 文档}，或直接是文档）
    func show(_ value: JSON) {
        let doc = value["$json"].isNull ? value : value["$json"]
        guard doc.isObject else {
            setMessage(tr("mongodb.doc.notObject"))
            return
        }
        var node = MongoJSONText.node(doc)
        if mode == .copy { node = MongoJSONText.without(node, "_id") }
        editor.string = MongoJSONText.print(node)
        oldText = MongoJSONText.print(node, indent: "")
        focus(at: 0)
    }

    private func setLoading(_ on: Bool) {
        loading = on
        loadingLabel.isHidden = !on
        editor.isHidden = on
        updateButtons()
    }

    private func setBusy(_ on: Bool) {
        busy = on
        updateButtons()
    }

    private func updateButtons() {
        for b in [formatBtn, previewBtn, saveBtn] { b.isEnabled = !loading && !busy }
    }

    /// 光标放到 pos（等表单窗口建好之后）
    private func focus(at pos: Int) {
        Task { @MainActor [weak self] in
            guard let self, !self.readOnly else { return }
            let n = (self.editor.string as NSString).length
            self.view.window?.makeFirstResponder(self.editor.textView)
            self.editor.textView.setSelectedRange(NSRange(location: min(pos, n), length: 0))
        }
    }

    // MARK: 校验与提交

    /// 编辑器里的文本
    var text: String {
        get { editor.string }
        set { editor.string = newValue }
    }

    /// 校验并生成变更；不合法时显示错误并定位，返回 nil
    func change() -> JSON? {
        setMessage("")
        let text = editor.string
        do {
            guard try MongoJSONText.parse(text).isObject else {
                setMessage(tr("mongodb.doc.notObject"))
                return nil
            }
        } catch let e as MongoJSONText.SyntaxError {
            showSyntax(e)
            return nil
        } catch {
            setMessage(errorText(error))
            return nil
        }
        if inserting { return ["op": "insert", "args": ["doc": JSON(text)]] }
        return ["op": "replace", "key": docKey, "args": ["doc": JSON(text), "old": JSON(oldText)]]
    }

    /// 提交一处变更（dryRun 时只生成命令文本）
    func apply(_ ch: JSON, dryRun: Bool) async throws -> JSON {
        var b = base()
        b["changes"] = [ch]
        if dryRun { b["dry_run"] = true }
        return try await API.post(server, "/connections/\(conn.id)/data/apply", b)
    }

    private func showSyntax(_ e: MongoJSONText.SyntaxError) {
        setMessage(tr("mongodb.doc.syntax", ["line": String(e.line), "col": String(e.col), "msg": e.message]))
        let n = (editor.string as NSString).length
        let r = NSRange(location: min(e.pos, n), length: 0)
        view.window?.makeFirstResponder(editor.textView)
        editor.textView.setSelectedRange(r)
        editor.textView.scrollRangeToVisible(r)
    }

    private func format() {
        do {
            let out = MongoJSONText.print(try MongoJSONText.parse(editor.string))
            if out != editor.string { editor.replace(NSRange(location: 0, length: (editor.string as NSString).length), with: out) }
            setMessage("")
        } catch let e as MongoJSONText.SyntaxError {
            showSyntax(e)
        } catch {
            setMessage(errorText(error))
        }
    }

    private func preview() {
        guard let ch = change() else { return }
        setBusy(true)
        Task {
            do {
                showPreview(try await apply(ch, dryRun: true)["statements"].stringArray)
            } catch {
                setMessage(errorText(error))
            }
            setBusy(false)
        }
    }

    /// 显示将执行的命令（文档一改就收起）：框高按折行后的内容定，最多 160
    func showPreview(_ statements: [String]) {
        previewEditor.string = statements.joined(separator: "\n")
        previewBox.isHidden = false
        view.layoutSubtreeIfNeeded()
        previewHeight?.constant = min(Theme.s(160), previewEditor.contentHeight(maxHeight: Theme.s(160)) + 4)
    }

    private func hidePreview() {
        if !previewBox.isHidden { previewBox.isHidden = true }
    }

    private func save() {
        guard !readOnly, let ch = change() else { return }
        Task {
            if conn.isProd {
                guard await Dialogs.confirm(tr("table.prodTitle"), message: tr("table.prodHint", ["n": "1", "name": conn.name]),
                                            ok: tr("table.submit"), danger: true, in: view.window) else { return }
            }
            setBusy(true)
            do {
                let r = try await apply(ch, dryRun: false)
                if let at = r["failed_at"].int, at >= 0 {
                    // 冲突（别人改过或删了这篇文档）等：留在编辑器里显示原因
                    setMessage(r["error"].str)
                    setBusy(false)
                    return
                }
                let parent = parentWindow
                dismiss()
                Toast.success(tr("common.saved"), in: parent)
                onSaved()
            } catch {
                setMessage(errorText(error))
                setBusy(false)
            }
        }
    }
}
