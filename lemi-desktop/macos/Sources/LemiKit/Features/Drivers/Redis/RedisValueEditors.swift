import AppKit

// 键视图下半部分的两种值编辑器（同网页版 StringEditor.vue、JsonDocEditor.vue）。
// 编辑器只管显示与编辑，保存时把新值与旧值交给键视图（onSave），由键视图走 /data/apply。

/// 编辑器上方的工具条、下方的提交条、截断提示条、JSON 错误条（四种条两个编辑器共用）
enum RedisEditorChrome {
    static func bar() -> ToolbarView {
        let b = ToolbarView(height: 34)
        b.stack.edgeInsets = NSEdgeInsets(top: 0, left: 10, bottom: 0, right: 6)
        b.stack.spacing = 4
        return b
    }

    static func foot() -> ToolbarView {
        let f = ToolbarView(height: 40)
        f.color = .windowBackgroundColor
        f.borderEdges = .minY
        f.stack.edgeInsets = NSEdgeInsets(top: 0, left: 8, bottom: 0, right: 12)
        f.stack.spacing = 8
        return f
    }

    /// 只加载了一部分的提示条：图标、说明、「加载完整值」
    static func partialBar(_ label: NSTextField, _ button: NSButton) -> ColorView {
        let bar = ColorView(color: Palette.color("warning").withAlphaComponent(0.07))
        bar.borderColor = .separatorColor
        bar.borderEdges = .maxY
        let icon = NSImageView(image: Icons.image("warning", size: Theme.s(14), color: Palette.color("warning")))
        label.textColor = Palette.color("warning")
        label.font = Theme.font(12.5)
        button.controlSize = .small
        bar.pin(hstack([icon, label, button, spacer()], spacing: 8), insets: NSEdgeInsets(top: 6, left: 12, bottom: 6, right: 12))
        return bar
    }

    /// JSON 不合法时编辑区下方的一行错误
    static func errorBar(_ label: NSTextField) -> ColorView {
        let bar = ColorView(color: Palette.color("danger").withAlphaComponent(0.06))
        bar.borderColor = .separatorColor
        bar.borderEdges = .minY
        label.font = Theme.mono(11.5)
        label.textColor = Palette.color("danger")
        bar.pin(label, insets: NSEdgeInsets(top: 4, left: 12, bottom: 4, right: 12))
        return bar
    }

    /// 自上而下排满宽度（中间的 flex 吸收多余高度）
    static func column(_ views: [NSView], flex: NSView) -> NSStackView {
        let v = vstack(views, spacing: 0)
        for x in views { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        flex.setContentHuggingPriority(.init(1), for: .vertical)
        flex.setContentCompressionResistancePriority(.init(1), for: .vertical)
        return v
    }

    /// 编辑器自动换行开关（编辑器本身跟随设置里的换行，这里按编辑器自己的开关覆盖）
    static func setWrap(_ ed: CodeEditor, _ on: Bool) {
        let tv = ed.textView
        tv.textContainer?.widthTracksTextView = on
        tv.isHorizontallyResizable = !on
        ed.scrollView.hasHorizontalScroller = !on
        if on {
            let w = ed.scrollView.contentSize.width
            tv.setFrameSize(NSSize(width: w, height: tv.frame.height))
            tv.textContainer?.containerSize = NSSize(width: w, height: CGFloat.greatestFiniteMagnitude)
        } else {
            tv.textContainer?.containerSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        }
        tv.needsLayout = true
        tv.needsDisplay = true
    }
}

// MARK: - 字符串

/// 字符串值编辑器：文本 / JSON / 十六进制 / 图片。值超过单元格上限时先只有前 64 KB，「加载完整值」取完整值（上限 16 MB）后才能保存。
/// 合法 UTF-8 的值按文本编辑，二进制值按十六进制编辑；保存时文本写成字符串，十六进制写成 $bin。
final class RedisStringEditor: NSView {
    var onSave: ((JSON, JSON?) -> Void)?
    var onDirty: ((Bool) -> Void)?
    var loadFull: (() async throws -> JSON)?
    var editable = false { didSet { render() } }
    var saving = false { didSet { updateFoot() } }

    private var base: JSON = .null
    private var bytes = Data()
    private var binary = false
    private var partial = false
    private var mime = ""
    private var originals: [String: String] = [:]
    private var mode = "text"
    private var modeKeys: [String] = []
    private var wrap = true
    private var showTree = false
    private var lastDirty = false
    private var loadingFull = false

    private let bar = RedisEditorChrome.bar()
    private let modes = SegmentBar()
    private let jsonTools = NSStackView()
    private let treeBtn = IconButton(icon: "list", tooltip: tr("redis.string.tree"), size: 15)
    private let wrapBtn = IconButton(icon: "wrap", tooltip: tr("redis.string.wrap"), size: 15)
    private let meta = NSTextField.label("", font: Theme.font(12), color: .tertiaryLabelColor)
    private let partialLabel = NSTextField.label("")
    private let loadBtn = Button(title: tr("redis.string.loadFull"))
    private lazy var partialBar = RedisEditorChrome.partialBar(partialLabel, loadBtn)
    private let area = NSView()
    let editor = CodeEditor(lineNumbers: false)
    private let tree = JSONTreeView()
    private let image = RedisImagePreview()
    private let errLabel = NSTextField.label("")
    private lazy var errBar = RedisEditorChrome.errorBar(errLabel)
    private let foot = RedisEditorChrome.foot()
    private let revertBtn = RedisGhostButton(tr("redis.string.revert"), icon: "undo")
    private let saveBtn = Button(title: tr("redis.string.save"))

    override init(frame: NSRect) {
        super.init(frame: frame)
        modes.onChange = { [weak self] i in
            guard let self, self.modeKeys.indices.contains(i) else { return }
            self.switchMode(self.modeKeys[i])
        }
        let format = IconButton(icon: "format", tooltip: tr("redis.string.format"), size: 15) { [weak self] in self?.format(pretty: true) }
        let minify = IconButton(icon: "collapse", tooltip: tr("redis.string.minify"), size: 15) { [weak self] in self?.format(pretty: false) }
        treeBtn.handler = { [weak self] in
            guard let self else { return }
            self.showTree.toggle()
            self.render()
        }
        jsonTools.orientation = .horizontal
        jsonTools.spacing = 2
        for v in [format, minify, treeBtn] { jsonTools.addArrangedSubview(v) }
        wrapBtn.isOn = true
        wrapBtn.handler = { [weak self] in
            guard let self else { return }
            self.wrap.toggle()
            self.applyWrap()
        }
        let copy = IconButton(icon: "copy", tooltip: tr("common.copy"), size: 15) { [weak self] in self?.copy() }
        let gap = NSView()
        gap.widthAnchor.constraint(equalToConstant: 4).isActive = true
        bar.add(modes, gap, jsonTools, wrapBtn)
        bar.flexible()
        bar.add(meta, copy)

        loadBtn.handler = { [weak self] in self?.loadAll() }
        editor.onChange = { [weak self] in self?.textChanged() }
        editor.textView.textContainerInset = NSSize(width: 8, height: 8)
        tree.translatesAutoresizingMaskIntoConstraints = false
        image.placeholder = tr("redis.string.loadToPreview")

        revertBtn.handler = { [weak self] in self?.reset(keepMode: true) }
        saveBtn.image = Icons.image("check", size: Theme.s(12))
        saveBtn.imagePosition = .imageLeading
        saveBtn.handler = { [weak self] in self?.save() }
        foot.add(revertBtn)
        foot.flexible()
        foot.add(saveBtn)

        pin(RedisEditorChrome.column([bar, partialBar, area, errBar, foot], flex: area))
        // 设置里的换行、缩放变了：编辑器按设置重排后再套用这里的开关
        ClientSettings.shared.changed.on(self) { [weak self] in self?.applyWrap() }
        Theme.changed.on(self) { [weak self] in self?.applyWrap() }
    }
    required init?(coder: NSCoder) { fatalError() }

    // MARK: 值

    /// 换一个值（加载或刷新后）：按内容选默认模式
    func set(_ value: JSON) {
        base = value
        bytes = RedisKit.cellBytes(value) ?? Data()
        binary = value["$bin"].string != nil && RedisKit.utf8(bytes) == nil
        partial = RedisKit.isPartial(value)
        mime = RedisKit.imageMime(bytes)
        originals = [:]
        reset(keepMode: false)
    }

    private func textFor(_ m: String) -> String {
        if let s = originals[m] { return s }
        let s: String
        if m == "hex" { s = RedisKit.hexText(bytes) } else if binary { s = "" } else { s = RedisKit.utf8(bytes) ?? "" }
        originals[m] = s
        return s
    }

    var isDirty: Bool { mode != "image" && editor.string != textFor(mode) }

    private func reset(keepMode: Bool) {
        if !keepMode || !hasMode(mode) {
            mode = !mime.isEmpty ? "image" : (binary ? "hex" : (RedisKit.looksLikeJSON(textFor("text")) ? "json" : "text"))
        }
        editor.string = mode == "image" ? "" : textFor(mode)
        editor.scrollToTop()
        render()
        textChanged()
    }

    private func hasMode(_ m: String) -> Bool { availableModes().contains(m) }

    private func availableModes() -> [String] {
        var list = binary ? [] : ["text", "json"]
        list.append("hex")
        if !mime.isEmpty { list.append("image") }
        return list
    }

    private func switchMode(_ m: String) {
        guard m != mode else { return }
        // 有改动时按改动后的字节换算：文本 ↔ 十六进制按 UTF-8
        if isDirty {
            guard let cur = draftBytes() else {
                Toast.show(tr("redis.string.badHex"), kind: "error", in: window)
                render()
                return
            }
            if m == "hex" {
                editor.string = RedisKit.hexText(cur)
            } else if m == "text" || m == "json" {
                guard let s = RedisKit.utf8(cur) else {
                    Toast.show(tr("redis.string.notText"), kind: "error", in: window)
                    render()
                    return
                }
                editor.string = s
            }
            mode = m
        } else {
            mode = m
            editor.string = m == "image" ? "" : textFor(m)
        }
        render()
        textChanged()
    }

    /// 编辑框内容对应的字节（十六进制不合法时返回 nil）
    private func draftBytes() -> Data? {
        mode == "hex" ? RedisKit.parseHex(editor.string) : Data(editor.string.utf8)
    }

    private var jsonError: String? {
        guard mode == "json", !editor.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        return RedisKit.jsonError(editor.string)
    }

    // MARK: 排版

    private func render() {
        modeKeys = availableModes()
        modes.items = modeKeys.map { k in
            switch k {
            case "text": return tr("redis.string.text")
            case "json": return "JSON"
            case "hex": return tr("redis.string.hex")
            default: return tr("redis.string.image")
            }
        }
        modes.selected = modeKeys.firstIndex(of: mode) ?? 0
        jsonTools.isHidden = mode != "json"
        wrapBtn.isHidden = !(mode == "text" || mode == "json")
        treeBtn.isOn = showTree
        meta.stringValue = tr("redis.string.bytes", ["n": Format.count(RedisKit.fullLength(base))]) + (binary ? " · " + tr("redis.string.binary") : "")
        partialBar.isHidden = !partial
        partialLabel.stringValue = tr("redis.string.partial", ["n": Format.bytes(Double(bytes.count)), "total": Format.bytes(Double(RedisKit.fullLength(base)))])
        editor.isEditable = editable && !partial
        editor.language = mode == "json" ? "json" : ""
        area.removeAllSubviews()
        if mode == "image" {
            image.image = partial ? nil : NSImage(data: bytes)
            area.pin(image)
        } else if mode == "json", showTree, let doc = try? JSON.parse(editor.string) {
            tree.set(doc, expandDepth: 2)
            area.pin(tree)
        } else {
            area.pin(editor)
        }
        applyWrap()
        updateFoot()
    }

    private func applyWrap() {
        wrapBtn.isOn = wrap
        RedisEditorChrome.setWrap(editor, (mode == "text" || mode == "json") && wrap)
    }

    private func textChanged() {
        let err = jsonError
        errBar.isHidden = err == nil
        errLabel.stringValue = err ?? ""
        let d = isDirty
        if d != lastDirty {
            lastDirty = d
            onDirty?(d)
        }
        updateFoot()
    }

    private func updateFoot() {
        foot.isHidden = !editable
        let d = isDirty
        revertBtn.isEnabled = d
        saveBtn.isEnabled = d && !partial && !saving && jsonError == nil
        saveBtn.keyEquivalent = saveBtn.isEnabled ? "\r" : ""
    }

    // MARK: 动作

    private func format(pretty: Bool) {
        do {
            let j = try JSON.parse(editor.string)
            editor.string = pretty ? j.pretty() : j.encoded()
            textChanged()
        } catch {
            Toast.show(tr("redis.string.badJson", ["err": RedisKit.jsonError(editor.string) ?? ""]), kind: "error", in: window)
        }
    }

    private func copy() {
        Clipboard.copy(mode == "image" ? textFor("hex") : editor.string)
        Toast.show(tr("common.copied"), in: window)
    }

    private func loadAll() {
        guard let f = loadFull, !loadingFull else { return }
        loadingFull = true
        loadBtn.isEnabled = false
        Task { @MainActor [weak self] in
            do {
                let v = try await f()
                guard let self else { return }
                self.base = v
                self.bytes = RedisKit.cellBytes(v) ?? Data()
                self.binary = v["$bin"].string != nil && RedisKit.utf8(self.bytes) == nil
                self.partial = RedisKit.isPartial(v)
                self.mime = RedisKit.imageMime(self.bytes)
                self.originals = [:]
                self.reset(keepMode: true)
            } catch { Toast.error(error, in: self?.window) }
            self?.loadingFull = false
            self?.loadBtn.isEnabled = true
        }
    }

    /// 保存（⌘S 也走这里）
    func save() {
        guard !partial, isDirty, editable else { return }
        if let e = jsonError {
            Toast.show(tr("redis.string.badJson", ["err": e]), kind: "error", in: window)
            return
        }
        guard let b = draftBytes() else {
            Toast.show(tr("redis.string.badHex"), kind: "error", in: window)
            return
        }
        let v: JSON = mode == "hex" ? ["$bin": JSON(b.base64EncodedString()), "len": JSON(b.count)] : .string(editor.string)
        onSave?(v, base)
    }

    /// 放弃改动（重新加载前确认过之后）
    func discard() { reset(keepMode: true) }
}

// MARK: - ReJSON

/// ReJSON 文档编辑：树（改值、改字段名、换类型、增删字段与元素）/ 文本（整篇 JSON）两种方式，保存时整篇写回（docs/drivers/redis.md §8.2）。
/// 文档超过单元格上限时先只有截断的文本，「加载完整值」取完整文档后才能编辑。
final class RedisJSONDocEditor: NSView {
    var onSave: ((JSON, JSON?) -> Void)?
    var onDirty: ((Bool) -> Void)?
    var loadFull: (() async throws -> JSON)?
    var editable = false { didSet { tree.editable = editable; text.isEditable = editable; updateFoot() } }
    var saving = false { didSet { updateFoot() } }

    private var base: JSON = .null
    private var doc: JSON = .null
    private var origText = ""
    private var mode = "tree"
    private var lastDirty = false
    private var loadingFull = false

    private let bar = RedisEditorChrome.bar()
    private let modes = SegmentBar(items: [tr("redis.json.tree"), tr("redis.json.text")])
    private let partialLabel = NSTextField.label(tr("redis.json.partial"))
    private let loadBtn = Button(title: tr("redis.string.loadFull"))
    private lazy var partialBar = RedisEditorChrome.partialBar(partialLabel, loadBtn)
    private let area = NSView()
    let tree = RedisJSONTree()
    private let text = CodeEditor(lineNumbers: true)
    private let raw = CodeEditor(lineNumbers: false, editable: false)
    private let errLabel = NSTextField.label("")
    private lazy var errBar = RedisEditorChrome.errorBar(errLabel)
    private let foot = RedisEditorChrome.foot()
    private let revertBtn = RedisGhostButton(tr("redis.string.revert"), icon: "undo")
    private let saveBtn = Button(title: tr("redis.string.save"))

    override init(frame: NSRect) {
        super.init(frame: frame)
        modes.onChange = { [weak self] i in self?.switchMode(i == 0 ? "tree" : "text") }
        let copy = IconButton(icon: "copy", tooltip: tr("common.copy"), size: 15) { [weak self] in
            guard let self else { return }
            Clipboard.copy(self.mode == "text" ? self.text.string : self.doc.pretty())
            Toast.show(tr("common.copied"), in: self.window)
        }
        bar.add(modes)
        bar.flexible()
        bar.add(copy)
        loadBtn.handler = { [weak self] in self?.loadAll() }
        text.language = "json"
        text.onChange = { [weak self] in self?.changed() }
        raw.language = "json"
        tree.onChange = { [weak self] d in
            self?.doc = d
            self?.changed()
        }
        revertBtn.handler = { [weak self] in self?.reset() }
        saveBtn.image = Icons.image("check", size: Theme.s(12))
        saveBtn.imagePosition = .imageLeading
        saveBtn.handler = { [weak self] in self?.save() }
        foot.add(revertBtn)
        foot.flexible()
        foot.add(saveBtn)
        pin(RedisEditorChrome.column([bar, partialBar, area, errBar, foot], flex: area))
    }
    required init?(coder: NSCoder) { fatalError() }

    private var partial: Bool { base["$trunc"].string != nil }

    func set(_ value: JSON) {
        base = value
        reset()
    }

    private func reset() {
        doc = base["$json"]
        origText = doc.encoded()
        text.string = doc.pretty()
        tree.set(doc, resetExpansion: true)
        render()
        changed()
    }

    private func normalized(_ s: String) -> String { (try? JSON.parse(s))?.encoded() ?? "\u{0}invalid" }

    var isDirty: Bool { mode == "text" ? normalized(text.string) != origText : doc.encoded() != origText }

    private var textError: String? { mode == "text" ? RedisKit.jsonError(text.string) : nil }

    private func switchMode(_ m: String) {
        guard m != mode else { return }
        if m == "tree" {
            if let e = textError {
                Toast.show(tr("redis.json.badJson", ["err": e]), kind: "error", in: window)
                modes.selected = 1
                return
            }
            doc = (try? JSON.parse(text.string)) ?? doc
            tree.set(doc, resetExpansion: false)
        } else {
            text.string = doc.pretty()
        }
        mode = m
        render()
        changed()
    }

    private func render() {
        modes.selected = mode == "tree" ? 0 : 1
        modes.isHidden = partial
        partialBar.isHidden = !partial
        area.removeAllSubviews()
        if partial {
            raw.string = base["$trunc"].str
            area.pin(raw)
        } else if mode == "text" {
            area.pin(text)
        } else {
            area.pin(tree)
        }
        updateFoot()
    }

    private func changed() {
        let err = textError
        errBar.isHidden = err == nil
        errLabel.stringValue = err ?? ""
        let d = isDirty
        if d != lastDirty {
            lastDirty = d
            onDirty?(d)
        }
        updateFoot()
    }

    private func updateFoot() {
        foot.isHidden = !editable || partial
        let d = isDirty
        revertBtn.isEnabled = d
        saveBtn.isEnabled = d && !saving && textError == nil
        saveBtn.keyEquivalent = saveBtn.isEnabled ? "\r" : ""
    }

    private func loadAll() {
        guard let f = loadFull, !loadingFull else { return }
        loadingFull = true
        loadBtn.isEnabled = false
        Task { @MainActor [weak self] in
            do {
                let v = try await f()
                self?.set(v)
            } catch { Toast.error(error, in: self?.window) }
            self?.loadingFull = false
            self?.loadBtn.isEnabled = true
        }
    }

    func save() {
        guard !partial, isDirty, editable else { return }
        var out = doc
        if mode == "text" {
            guard let j = try? JSON.parse(text.string) else {
                Toast.show(tr("redis.json.badJson", ["err": textError ?? ""]), kind: "error", in: window)
                return
            }
            out = j
        }
        onSave?(out, base)
    }

    func discard() { reset() }
}

// MARK: - 可编辑的 JSON 树

/// ReJSON 的树：名称 / 值 / 类型三列加操作列。双击（或选中后单击）名称、值就地修改；类型下拉换类型；+ 添加字段或元素，× 删除。
/// 每次修改生成新文档（onChange），展开状态按路径保留。
final class RedisJSONTree: NSView, NSOutlineViewDataSource, NSOutlineViewDelegate, NSTextFieldDelegate {
    final class Node: NSObject {
        let path: [JSeg]
        let value: JSON
        let id: String
        init(path: [JSeg], value: JSON) {
            self.path = path
            self.value = value
            id = JEdit.pathID(path)
        }
        lazy var children: [Node] = {
            switch value {
            case .object(let o): return o.pairs.map { Node(path: path + [.key($0.0)], value: $0.1) }
            case .array(let a): return a.enumerated().map { Node(path: path + [.index($0.offset)], value: $0.element) }
            default: return []
            }
        }()
        var isContainer: Bool { value.isObject || value.isArray }
        var kind: String { JEdit.kind(value) }
    }

    let outline = NSOutlineView()
    private let scroll = NSScrollView()
    private var root: Node?
    private(set) var doc: JSON = .null
    var editable = false { didSet { if oldValue != editable { reload() } } }
    var onChange: ((JSON) -> Void)?
    private var expanded = Set<String>()

    override init(frame: NSRect) {
        super.init(frame: frame)
        let cols: [(String, String, CGFloat)] = [("k", tr("common.name"), 240), ("v", tr("client.monitor.value"), 380), ("t", tr("redis.json.type"), 96), ("a", "", 52)]
        for (id, title, w) in cols {
            let c = NSTableColumn(identifier: .init(id))
            c.title = title
            c.width = Theme.s(w)
            c.minWidth = id == "a" ? Theme.s(52) : 60
            c.resizingMask = id == "v" ? [.autoresizingMask, .userResizingMask] : (id == "a" ? [] : .userResizingMask)
            outline.addTableColumn(c)
            if id == "k" { outline.outlineTableColumn = c }
        }
        outline.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        outline.dataSource = self
        outline.delegate = self
        outline.rowSizeStyle = .custom
        outline.rowHeight = Theme.s(23)
        outline.usesAlternatingRowBackgroundColors = true
        outline.style = .plain
        outline.indentationPerLevel = Theme.s(14)
        outline.target = self
        outline.doubleAction = #selector(doubleClicked)
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.borderType = .noBorder
        pin(scroll)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 换文档；resetExpansion 时按默认展开前两层
    func set(_ d: JSON, resetExpansion: Bool) {
        doc = d
        if resetExpansion {
            expanded = []
            func walk(_ v: JSON, _ path: [JSeg], _ depth: Int) {
                guard depth < 2 else { return }
                switch v {
                case .object(let o):
                    expanded.insert(JEdit.pathID(path))
                    for (k, x) in o.pairs { walk(x, path + [.key(k)], depth + 1) }
                case .array(let a):
                    expanded.insert(JEdit.pathID(path))
                    for (i, x) in a.enumerated() { walk(x, path + [.index(i)], depth + 1) }
                default: break
                }
            }
            walk(d, [], 0)
        }
        reload()
    }

    private func reload() {
        root = Node(path: [], value: doc)
        outline.reloadData()
        if let r = root { restore(r) }
    }

    private func restore(_ n: Node) {
        guard n.isContainer, expanded.contains(n.id) else { return }
        outline.expandItem(n)
        for c in n.children { restore(c) }
    }

    private func apply(_ d: JSON) {
        doc = d
        reload()
        onChange?(d)
    }

    private func node(at path: [JSeg]) -> Node? {
        var cur = root
        for s in path { cur = cur?.children.first { $0.path.last == s } }
        return cur
    }

    // MARK: 数据源

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int {
        guard let n = item as? Node else { return root == nil ? 0 : 1 }
        return n.children.count
    }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any {
        guard let n = item as? Node else { return root! }
        return n.children[index]
    }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { (item as? Node)?.isContainer ?? false }

    func outlineViewItemDidExpand(_ notification: Notification) {
        guard let n = notification.userInfo?["NSObject"] as? Node else { return }
        expanded.insert(n.id)
        for c in n.children where c.isContainer && expanded.contains(c.id) && !outline.isItemExpanded(c) { outline.expandItem(c) }
        reloadValue(n)
    }
    func outlineViewItemDidCollapse(_ notification: Notification) {
        guard let n = notification.userInfo?["NSObject"] as? Node else { return }
        expanded.remove(n.id)
        reloadValue(n)
    }
    private func reloadValue(_ n: Node) {
        let r = outline.row(forItem: n)
        if r >= 0 { outline.reloadData(forRowIndexes: [r], columnIndexes: [1]) }
    }

    // MARK: 单元格

    private func keyText(_ n: Node) -> (String, NSColor) {
        switch n.path.last {
        case nil: return ("$", .tertiaryLabelColor)
        case .key(let k)?: return (k, .labelColor)
        case .index(let i)?: return (String(i), .tertiaryLabelColor)
        }
    }

    /// 很长的字符串只显示开头（这时不能在树里改，切到文本方式改）
    private static let maxInline = 20_000

    private func valueText(_ n: Node) -> (String, NSColor) {
        switch n.value {
        case .object(let o): return (outline.isItemExpanded(n) ? "" : "{\(o.count)}", .tertiaryLabelColor)
        case .array(let a): return (outline.isItemExpanded(n) ? "" : "[\(a.count)]", .tertiaryLabelColor)
        case .string(let s): return (s.utf16.count > Self.maxInline ? String(s.prefix(2000)) + "…" : s, Palette.color("success"))
        case .number, .bool: return (n.value.str, Palette.color("accent"))
        case .null: return ("null", .tertiaryLabelColor)
        }
    }

    private func field(_ text: String, color: NSColor, mono: Bool = true, editable: Bool, id: String) -> NSTableCellView {
        let f = NSTextField(string: text)
        f.isBordered = false
        f.drawsBackground = false
        f.isEditable = editable
        f.isSelectable = true
        f.font = mono ? Theme.mono(12) : Theme.smallFont
        f.textColor = color
        f.lineBreakMode = .byTruncatingTail
        f.cell?.isScrollable = true
        f.cell?.wraps = false
        f.identifier = .init(id)
        f.delegate = self
        let cell = NSTableCellView()
        cell.textField = f
        cell.addSubview(f)
        f.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([f.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 2), f.trailingAnchor.constraint(equalTo: cell.trailingAnchor, constant: -2),
                                     f.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    private func popup(_ items: [(String, String)], selected: String, tag: String, node: Node) -> NSView {
        let p = NSPopUpButton()
        p.isBordered = false
        p.controlSize = .small
        p.font = Theme.smallFont
        for (v, t) in items { p.addItem(withTitle: t); p.lastItem?.representedObject = v }
        if let i = items.firstIndex(where: { $0.0 == selected }) { p.selectItem(at: i) }
        p.identifier = .init(tag)
        p.target = self
        p.action = #selector(popupChanged(_:))
        let cell = NSTableCellView()
        cell.addSubview(p)
        p.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([p.leadingAnchor.constraint(equalTo: cell.leadingAnchor), p.trailingAnchor.constraint(lessThanOrEqualTo: cell.trailingAnchor),
                                     p.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? Node, let id = tableColumn?.identifier.rawValue else { return nil }
        switch id {
        case "k":
            let (t, c) = keyText(n)
            var canEdit = false
            if case .key? = n.path.last { canEdit = editable }
            return field(t, color: c, editable: canEdit, id: "k")
        case "v":
            if case .bool(let b) = n.value, editable {
                return popup([("true", "true"), ("false", "false")], selected: b ? "true" : "false", tag: "bool", node: n)
            }
            let (t, c) = valueText(n)
            let canEdit = editable && (n.kind == "number" || (n.value.string.map { $0.utf16.count <= Self.maxInline } ?? false))
            return field(t, color: c, editable: canEdit, id: "v")
        case "t":
            if editable { return popup(JEdit.kinds.map { ($0, tr("redis.json.kinds." + $0)) }, selected: n.kind, tag: "kind", node: n) }
            return field(tr("redis.json.kinds." + n.kind), color: .tertiaryLabelColor, mono: false, editable: false, id: "t")
        default:
            guard editable else { return nil }
            // 固定两格：添加（只有对象、数组有）、删除（根没有），空着的格子占位，按钮上下对齐
            func slot(_ b: IconButton?) -> NSView {
                if let b { return b }
                let v = NSView()
                v.translatesAutoresizingMaskIntoConstraints = false
                v.widthAnchor.constraint(equalToConstant: Theme.s(22)).isActive = true
                return v
            }
            let add: IconButton? = n.isContainer ? IconButton(icon: "plus", tooltip: n.kind == "object" ? tr("redis.json.addField") : tr("redis.json.addItem"), size: 12) { [weak self, weak n] in
                if let n { self?.add(n) }
            } : nil
            let del: IconButton? = n.path.isEmpty ? nil : IconButton(icon: "close", tooltip: tr("redis.json.remove"), size: 12) { [weak self, weak n] in
                if let n { self?.apply(JEdit.remove(self?.doc ?? .null, n.path)) }
            }
            let views = [slot(add), slot(del)]
            let cell = NSTableCellView()
            let s = hstack(views, spacing: 0)
            cell.addSubview(s)
            s.translatesAutoresizingMaskIntoConstraints = false
            NSLayoutConstraint.activate([s.leadingAnchor.constraint(equalTo: cell.leadingAnchor), s.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
            return cell
        }
    }

    // MARK: 修改

    private func nodeFor(_ v: NSView) -> Node? {
        let r = outline.row(for: v)
        return r >= 0 ? outline.item(atRow: r) as? Node : nil
    }

    @objc private func popupChanged(_ p: NSPopUpButton) {
        guard let n = nodeFor(p), let v = p.selectedItem?.representedObject as? String else { return }
        if p.identifier?.rawValue == "bool" {
            apply(JEdit.set(doc, n.path, JSON(v == "true")))
        } else if v != n.kind {
            apply(JEdit.set(doc, n.path, JEdit.convert(n.value, to: v)))
        }
    }

    @objc private func doubleClicked() {
        let r = outline.clickedRow, c = outline.clickedColumn
        guard editable, r >= 0, c >= 0, c < 2 else { return }
        outline.editColumn(c, row: r, with: nil, select: true)
    }

    func controlTextDidEndEditing(_ obj: Notification) {
        guard let f = obj.object as? NSTextField, let n = nodeFor(f) else { return }
        let text = f.stringValue
        if f.identifier?.rawValue == "k" {
            guard case .key(let old)? = n.path.last, text != old else { return }
            guard let next = JEdit.rename(doc, n.path, to: text) else {
                Toast.show(tr("redis.json.dupKey", ["name": text]), kind: "error", in: window)
                f.stringValue = old
                return
            }
            // 改名后展开状态跟着新路径
            let oldID = n.id
            let newID = JEdit.pathID(Array(n.path.dropLast()) + [.key(text)])
            if expanded.remove(oldID) != nil { expanded.insert(newID) }
            DispatchQueue.main.async { [weak self] in self?.apply(next) }
            return
        }
        guard text != JEdit.scalarText(n.value) else { return }
        guard let v = JEdit.parseScalar(n.kind, text) else {
            Toast.show(tr("redis.json.badNumber"), kind: "error", in: window)
            f.stringValue = JEdit.scalarText(n.value)
            return
        }
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.apply(JEdit.set(self.doc, n.path, v))
        }
    }

    func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
        guard commandSelector == #selector(NSResponder.cancelOperation(_:)), let f = control as? NSTextField, let n = nodeFor(f) else { return false }
        f.stringValue = f.identifier?.rawValue == "k" ? keyText(n).0 : valueText(n).0
        window?.makeFirstResponder(outline)
        return true
    }

    /// 加字段（对象，随后编辑名称）或元素（数组，随后编辑值）
    private func add(_ n: Node) {
        let (next, path) = JEdit.append(doc, n.path)
        expanded.insert(n.id)
        apply(next)
        guard let nn = node(at: path) else { return }
        let r = outline.row(forItem: nn)
        guard r >= 0 else { return }
        outline.scrollRowToVisible(r)
        outline.selectRowIndexes([r], byExtendingSelection: false)
        // 新元素是 null：先换成字符串再编辑值；新字段直接编辑名称
        if n.kind == "array" {
            apply(JEdit.set(doc, path, ""))
            if let x = node(at: path) {
                let rr = outline.row(forItem: x)
                if rr >= 0 { outline.editColumn(1, row: rr, with: nil, select: true) }
            }
        } else {
            outline.editColumn(0, row: r, with: nil, select: true)
        }
    }
}
