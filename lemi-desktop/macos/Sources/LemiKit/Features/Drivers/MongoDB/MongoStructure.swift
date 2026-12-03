import AppKit

/// MongoDB 集合的结构页（同网页版 drivers/mongodb/StructurePage.vue，替换通用的只读结构标签）：
/// 字段（抽样推断的类型分布）、索引、校验规则（级别与动作）、集合选项。
/// 改了索引、校验规则或选项后只把改了的部分放进 spec，先预览将执行的命令（POST /designer，服务端比对现状只生成需要的
/// createIndex / dropIndex / collMod），确认后执行。视图、GridFS 桶与只读连接只能查看。
final class MongoStructureTab: TabController {
    private struct Snap { var indexes = ""; var validator = ""; var level = "strict"; var action = "error"; var options = "" }
    /// spec 不合法：说明，以及出错的编辑器与位置（校验规则、集合选项里 JSON 写错时把光标放过去）
    private struct SpecError: Error { let text: String; var editor: CodeEditor? = nil; var pos = 0 }

    /// 对象树动作给的分区 → 本页的分区
    private static let sectionOf = ["settings": "options", "stats": "fields", "mapping": "fields", "design": "fields"]
    private static let levels = ["strict", "moderate", "off"]
    private static let actions = ["error", "warn", "errorAndLog"]

    /// 自测注入的连接与结构（不取数）
    private let fixedConn: Conn?
    private let preset: JSON?
    override var conn: Conn? { fixedConn ?? tab.conn }

    private var info: JSON = .null
    private var loadError = ""
    private var loading = false
    private var section = "fields"
    private var sectionKeys: [String] = []
    private var seq = 0
    private var validatorText = ""
    private var level = "strict"
    private var action = "error"
    private var optionsText = ""
    private var orig = Snap()

    // 工具栏与分区条
    private let toolbar = ToolbarView()
    private let kindIcon = NSImageView()
    private let titleLabel = NSTextField.label("", font: Theme.font(13, .semibold))
    private let kindBadge = Badge("")
    private let whereLabel = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let editTools = NSStackView()
    private let undoBtn = IconButton(icon: "undo", tooltip: tr("designer.resetChanges"))
    private let previewBtn = Button(title: tr("table.previewCmd"))
    private let sectionBar = SegmentBar()
    private let helpBox = NSStackView()
    private let statsLabel = NSTextField.label("", font: Theme.smallFont)
    private let subbar = NSStackView()
    private let msg = MessageBar()
    private let msgWrap = NSView()
    private let body = NSView()

    // 各分区
    private let statePane = NSView()
    private let stateLabel = NSTextField.wrapping("", font: Theme.font, color: .secondaryLabelColor, width: 520)
    private let fieldsTable = MongoFieldsTable()
    private let fieldsStatus = ToolbarView(height: 26)
    private let fieldsPane = NSView()
    private let indexTable = MongoIndexTable()
    private let indexStatus = ToolbarView(height: 26)
    private let removeIndexBtn = IconButton(icon: "minus", tooltip: tr("common.delete"), size: 14)
    private let indexPane = NSView()
    private let levelPopup = NSPopUpButton()
    private let actionPopup = NSPopUpButton()
    private let validatorEditor = CodeEditor(lineNumbers: true)
    private lazy var validatorHint = MongoEditorPlaceholder(validatorEditor, "{\"$jsonSchema\": {\"bsonType\": \"object\", \"required\": [\"name\"]}}")
    private let validatorPane = NSView()
    private let optionsEditor = CodeEditor(lineNumbers: true)
    private lazy var optionsHint = MongoEditorPlaceholder(optionsEditor, "{}")
    private let optionsTree = JSONTreeView()
    private let optionsPane = NSView()

    init(tab: WorkspaceTab, conn: Conn? = nil, info: JSON? = nil) {
        fixedConn = conn
        preset = info
        super.init(tab: tab)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var db: String { tab.params["database"].str }
    private var name: String { tab.params["name"].string ?? tab.params["table"].str }
    private var catalog: String { tab.params["catalog"].str }
    private var kind: String { info["kind"].str }
    /// 能不能改：可写连接上的普通集合与时序集合
    private var canEdit: Bool { (conn?.canWrite ?? false) && ["collection", "timeseries"].contains(kind) }

    // MARK: 界面

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)

        // 工具栏：集合名、类型、所在库 …… 撤销修改、查看将执行的命令 | 打开数据、控制台、刷新
        titleLabel.stringValue = name
        titleLabel.setContentCompressionResistancePriority(.init(300), for: .horizontal)
        whereLabel.stringValue = db
        whereLabel.setContentCompressionResistancePriority(.init(250), for: .horizontal)
        kindIcon.image = Icons.image("collection", size: Theme.s(16), color: .secondaryLabelColor)
        kindBadge.isHidden = true
        undoBtn.handler = { [weak self] in self?.revert() }
        previewBtn.controlSize = .small
        previewBtn.image = Icons.image("code", size: Theme.s(12))
        previewBtn.imagePosition = .imageLeading
        previewBtn.handler = { [weak self] in self?.preview() }
        editTools.orientation = .horizontal
        editTools.spacing = 4
        for v in [undoBtn, previewBtn, MongoStructureTab.toolbarSeparator()] as [NSView] { editTools.addArrangedSubview(v) }
        let dataBtn = IconButton(icon: "table", tooltip: tr("explorer.openData")) { [weak self] in self?.openData() }
        let consoleBtn = IconButton(icon: "terminal", tooltip: tr("explorer.newConsole")) { [weak self] in self?.openConsole() }
        let refreshBtn = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in Task { await self?.load(force: false) } }
        let titleGroup = hstack([kindIcon, titleLabel, kindBadge, whereLabel], spacing: 6)
        toolbar.add(padded(titleGroup, NSEdgeInsets(top: 0, left: 4, bottom: 0, right: 0)))
        toolbar.flexible()
        toolbar.add(editTools, dataBtn, consoleBtn, refreshBtn)

        // 分区条：分区 + 说明气泡 …… 统计
        sectionBar.onChange = { [weak self] i in
            guard let self, self.sectionKeys.indices.contains(i) else { return }
            self.select(section: self.sectionKeys[i])
        }
        helpBox.orientation = .horizontal
        statsLabel.lineBreakMode = .byTruncatingHead
        statsLabel.setContentCompressionResistancePriority(.init(200), for: .horizontal)
        for v in [sectionBar, helpBox, spacer(), statsLabel] as [NSView] { subbar.addArrangedSubview(v) }
        subbar.orientation = .horizontal
        subbar.alignment = .centerY
        subbar.spacing = 8
        subbar.edgeInsets = NSEdgeInsets(top: 0, left: 12, bottom: 0, right: 12)
        subbar.translatesAutoresizingMaskIntoConstraints = false
        subbar.heightAnchor.constraint(equalToConstant: Theme.s(36)).isActive = true
        subbar.isHidden = true
        msgWrap.pin(hstack([msg, spacer()], spacing: 0, align: .top), insets: NSEdgeInsets(top: 8, left: 14, bottom: 0, right: 14))
        msgWrap.isHidden = true

        buildPanes()
        let v = vstack([toolbar, subbar, hline(), msgWrap, body], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root

        section = MongoStructureTab.mapSection(tab.params["section"].str)
        if let preset {
            apply(preset)
        } else {
            showState(tr("common.loading"))
            Task { await load(force: true) }
        }
    }

    static func mapSection(_ s: String) -> String {
        if s.isEmpty { return "fields" }
        return sectionOf[s] ?? s
    }

    private static func toolbarSeparator() -> NSView {
        let v = vline()
        v.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        let wrap = NSView()
        wrap.translatesAutoresizingMaskIntoConstraints = false
        wrap.widthAnchor.constraint(equalToConstant: 9).isActive = true
        wrap.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        wrap.addSubview(v)
        v.centerXAnchor.constraint(equalTo: wrap.centerXAnchor).isActive = true
        v.centerYAnchor.constraint(equalTo: wrap.centerYAnchor).isActive = true
        return wrap
    }

    /// 一个分区：主体占满，底下可带一条状态栏
    private func stack(_ pane: NSView, _ views: [NSView], fill: NSView) {
        let s = vstack(views, spacing: 0)
        for x in views { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: s.widthAnchor).isActive = true }
        fill.setContentHuggingPriority(.init(1), for: .vertical)
        fill.setContentCompressionResistancePriority(.init(1), for: .vertical)
        pane.pin(s)
    }

    private func buildPanes() {
        // 加载中、出错
        stateLabel.alignment = .center
        statePane.addSubview(stateLabel)
        stateLabel.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([stateLabel.centerXAnchor.constraint(equalTo: statePane.centerXAnchor),
                                     stateLabel.topAnchor.constraint(equalTo: statePane.topAnchor, constant: 48)])

        // 字段
        fieldsStatus.color = .windowBackgroundColor
        fieldsStatus.borderEdges = .minY
        stack(fieldsPane, [fieldsTable, fieldsStatus], fill: fieldsTable)

        // 索引：表 + 新增 / 删除
        let addBtn = Button(title: tr("mongodb.st.addIndex")) { [weak self] in self?.addIndex() }
        addBtn.controlSize = .small
        addBtn.font = Theme.smallFont
        addBtn.image = Icons.image("plus", size: Theme.s(11))
        addBtn.imagePosition = .imageLeading
        removeIndexBtn.handler = { [weak self] in self?.indexTable.removeSelected() }
        indexStatus.color = .windowBackgroundColor
        indexStatus.borderEdges = .minY
        indexStatus.add(addBtn, removeIndexBtn)
        indexStatus.flexible()
        indexTable.onChange = { [weak self] in self?.refreshDirty() }
        indexTable.onSelect = { [weak self] in self?.updateIndexTools() }
        stack(indexPane, [indexTable, indexStatus], fill: indexTable)

        // 校验规则：级别与动作 + 规则编辑器
        for (p, values, prefix) in [(levelPopup, MongoStructureTab.levels, "mongodb.st.levelOf."), (actionPopup, MongoStructureTab.actions, "mongodb.st.actionOf.")] {
            p.font = Theme.font
            for v in values {
                p.addItem(withTitle: v + " · " + tr(prefix + v))
                p.lastItem?.representedObject = v
            }
            p.target = self
            p.action = #selector(validationChanged(_:))
        }
        let levelRow = hstack([NSTextField.label(tr("mongodb.st.level"), font: Theme.font, color: .secondaryLabelColor), levelPopup,
                               spacerOf(16),
                               NSTextField.label(tr("mongodb.st.action"), font: Theme.font, color: .secondaryLabelColor), actionPopup, spacer()], spacing: 8)
        validatorEditor.language = "mongo"
        validatorEditor.onChange = { [weak self] in
            guard let self else { return }
            self.validatorText = self.validatorEditor.string
            self.validatorHint.update()
            self.refreshDirty()
        }
        let levelWrap = padded(levelRow, NSEdgeInsets(top: 8, left: 14, bottom: 8, right: 14))
        let line = hline()
        stack(validatorPane, [levelWrap, line, validatorEditor], fill: validatorEditor)

        // 集合选项
        optionsEditor.language = "mongo"
        optionsEditor.onChange = { [weak self] in
            guard let self else { return }
            self.optionsText = self.optionsEditor.string
            self.optionsHint.update()
            self.refreshDirty()
        }
    }

    private func spacerOf(_ w: CGFloat) -> NSView {
        let v = NSView()
        v.translatesAutoresizingMaskIntoConstraints = false
        v.widthAnchor.constraint(equalToConstant: w).isActive = true
        return v
    }

    // MARK: 取数

    private func load(force: Bool) async {
        guard let c = await ensureConn(), !loading else { return }
        if isDirty && !force {
            guard await Dialogs.confirm(tr("table.discardTitle"), message: tr("mongodb.st.discardHint"), ok: tr("table.discard"), danger: true, in: view.window) else { return }
        }
        loading = true
        defer { loading = false }
        do {
            let r = try await API.get(tab.server, "/connections/\(c.id)/databases/\(API.seg(db))/tables/\(API.seg(name))", catalog.isEmpty ? [:] : ["catalog": catalog])
            loadError = ""
            apply(r)
        } catch {
            loadError = errorText(error)
            if info.isObject { setError(loadError) } else { showState(loadError, error: true) }
        }
    }

    /// 显示一份 CollectionInfo（取数与显示分开：自测直接给构造的数据）
    func apply(_ ci: JSON) {
        info = ci
        let k = kind
        kindBadge.text = k
        kindBadge.isHidden = k.isEmpty
        kindIcon.image = Icons.image(Icons.has(k) ? k : "collection", size: Theme.s(16), color: .secondaryLabelColor)
        renderStats()
        initEdit()
        // 分区：视图没有索引；校验规则只有普通集合（或已经有规则）才有
        var secs: [(String, String)] = [("fields", tr("structure.fields"))]
        if k != "view" { secs.append(("indexes", tr("structure.indexes"))) }
        if k == "collection" || !info["validator"].isNull { secs.append(("validator", tr("structure.validator"))) }
        secs.append(("options", tr("mongodb.st.options")))
        sectionKeys = secs.map { $0.0 }
        sectionBar.items = secs.map { $0.1 }
        if !sectionKeys.contains(section) { section = "fields" }
        sectionBar.selected = sectionKeys.firstIndex(of: section) ?? 0
        subbar.isHidden = false
        renderFields()
        renderIndexes()
        renderValidator()
        renderOptions()
        setError("")
        showPane()
    }

    private func renderStats() {
        let s = info["stats"]
        guard s.isObject else { statsLabel.stringValue = ""; return }
        func bytes(_ v: JSON) -> String { (v.double ?? 0) > 0 ? Format.bytes(v.double) : "0 B" }
        var pairs: [(String, String)] = [(tr("structure.count"), Format.count(s["count"].intValue)), (tr("structure.size"), bytes(s["size"]))]
        if (s["storage_size"].double ?? 0) > 0 { pairs.append((tr("structure.storage"), bytes(s["storage_size"]))) }
        if (s["index_size"].double ?? 0) > 0 { pairs.append((tr("structure.indexSize"), bytes(s["index_size"]))) }
        let out = NSMutableAttributedString()
        for (i, (k, v)) in pairs.enumerated() {
            if i > 0 { out.append(NSAttributedString(string: "     ")) }
            out.append(NSAttributedString(string: k + " ", attributes: [.font: Theme.smallFont, .foregroundColor: NSColor.tertiaryLabelColor]))
            out.append(NSAttributedString(string: v, attributes: [.font: NSFont.monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .medium), .foregroundColor: NSColor.labelColor]))
        }
        statsLabel.attributedStringValue = out
    }

    private func renderFields() {
        let fields = info["fields"].arrayValue
        fieldsTable.set(fields: fields, sampled: info["sampled"].intValue, key: info["key"].stringArray)
        fieldsStatus.stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let count = NSTextField.label(fields.isEmpty ? tr("structure.noFields") : tr("structure.fieldCount", ["n": String(fields.count)]),
                                      font: Theme.smallFont, color: .secondaryLabelColor)
        fieldsStatus.add(padded(count, NSEdgeInsets(top: 0, left: 6, bottom: 0, right: 0)))
        if info["sampled"].intValue > 0 { fieldsStatus.add(InfoButton(tr("structure.sampled", ["n": Format.count(info["sampled"].intValue)]))) }
        fieldsStatus.flexible()
    }

    private func renderIndexes() {
        indexTable.canEdit = canEdit
        indexTable.reload()
        indexStatus.isHidden = !canEdit
        updateIndexTools()
    }

    private func updateIndexTools() { removeIndexBtn.isEnabled = canEdit && indexTable.canRemoveSelected }

    private func renderValidator() {
        choose(levelPopup, level)
        choose(actionPopup, action)
        levelPopup.isEnabled = canEdit
        actionPopup.isEnabled = canEdit
        validatorEditor.isEditable = canEdit
        validatorEditor.string = validatorText
        validatorHint.update()
    }

    /// 选中取值；服务器返回了列表里没有的取值时原样加一项
    private func choose(_ p: NSPopUpButton, _ v: String) {
        if let i = p.itemArray.firstIndex(where: { ($0.representedObject as? String) == v }) { p.selectItem(at: i); return }
        p.addItem(withTitle: v)
        p.lastItem?.representedObject = v
        p.selectItem(at: p.numberOfItems - 1)
    }

    private func renderOptions() {
        optionsPane.removeAllSubviews()
        if canEdit {
            optionsEditor.string = optionsText
            optionsHint.update()
            optionsPane.pin(optionsEditor)
        } else if !info["settings"].isNull {
            optionsTree.set(info["settings"], expandDepth: 3)
            optionsPane.pin(optionsTree)
        } else {
            optionsPane.pin(MongoStructureTab.emptyPane(tr("mongodb.st.noOptions")))
        }
    }

    static func emptyPane(_ text: String) -> NSView {
        let v = NSView()
        let l = NSTextField.label(text, font: Theme.font, color: .secondaryLabelColor)
        v.addSubview(l)
        l.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([l.centerXAnchor.constraint(equalTo: v.centerXAnchor), l.topAnchor.constraint(equalTo: v.topAnchor, constant: 48)])
        return v
    }

    private func showState(_ text: String, error: Bool = false) {
        stateLabel.stringValue = text
        stateLabel.textColor = error ? Palette.color("danger") : .secondaryLabelColor
        body.removeAllSubviews()
        body.pin(statePane)
        editTools.isHidden = true
    }

    private func setError(_ s: String) {
        msg.show(s)
        msgWrap.isHidden = s.isEmpty
    }

    /// 显示 spec 的错误；JSON 写错时把光标放到出错的位置
    private func showSpecError(_ e: SpecError) {
        setError(e.text)
        guard let ed = e.editor else { return }
        let r = NSRange(location: min(e.pos, (ed.string as NSString).length), length: 0)
        view.window?.makeFirstResponder(ed.textView)
        ed.textView.setSelectedRange(r)
        ed.textView.scrollRangeToVisible(r)
    }

    // MARK: 分区

    func select(section s: String) {
        guard sectionKeys.contains(s) else { return }
        section = s
        sectionBar.selected = sectionKeys.firstIndex(of: s) ?? 0
        setParam("section", JSON(s))
        showPane()
    }

    private func showPane() {
        body.removeAllSubviews()
        let pane: NSView
        switch section {
        case "indexes": pane = indexPane
        case "validator": pane = validatorPane
        case "options": pane = optionsPane
        default: pane = info["fields"].arrayValue.isEmpty ? MongoStructureTab.emptyPane(tr("structure.noFields")) : fieldsPane
        }
        body.pin(pane)
        helpBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if section == "options" && canEdit { helpBox.addArrangedSubview(InfoButton(tr("mongodb.st.optionsHint"))) }
        updateEditTools()
    }

    /// 对象树里换了分区（Open.structure 带 section 打开已有标签）
    override func activated() {
        guard info.isObject else { return }
        let want = MongoStructureTab.mapSection(tab.params["section"].str)
        if want != section, sectionKeys.contains(want) { select(section: want) }
    }

    // MARK: 编辑状态

    private func text(_ j: JSON) -> String { j.isNull ? "" : MongoJSONText.inline(j) }
    private func pretty(_ j: JSON) -> String { j.isNull ? "" : MongoJSONText.print(MongoJSONText.node(j)) }

    /// 去掉几个字段；不是对象或去完为空时为 null
    private func omit(_ j: JSON, _ keys: [String]) -> JSON {
        guard case .object(let o) = j else { return .null }
        var out = JSONObject()
        for (k, v) in o.pairs where !keys.contains(k) { out[k] = v }
        return out.isEmpty ? .null : .object(out)
    }

    private func initEdit() {
        indexTable.rows = info["indexes"].arrayValue.map { ix in
            seq += 1
            let o = ix["options"]
            return MongoIndexTable.Row(id: seq, name: ix["name"].str, keys: text(ix["keys"]), unique: ix["unique"].boolValue, sparse: ix["sparse"].boolValue,
                                       hidden: o["hidden"].boolValue, ttl: ix["ttl"].isNull ? "" : ix["ttl"].str, partial: text(ix["partial"]),
                                       options: text(omit(o, ["hidden"])), existing: true)
        }
        let st = info["settings"]
        validatorText = pretty(info["validator"])
        level = st["validationLevel"].string ?? "strict"
        action = st["validationAction"].string ?? "error"
        optionsText = pretty(omit(st, ["validationLevel", "validationAction"]))
        orig = snap()
        tab.dirty = false
    }

    private func rowsKey(_ rows: [MongoIndexTable.Row]) -> String {
        JSON(rows.map { r in JSON([JSON(r.name), JSON(r.keys), JSON(r.unique), JSON(r.sparse), JSON(r.hidden), JSON(r.ttl), JSON(r.partial), JSON(r.options)]) }).encoded()
    }

    private func snap() -> Snap {
        Snap(indexes: rowsKey(indexTable.rows), validator: validatorText, level: level, action: action, options: optionsText)
    }

    private func trimmed(_ s: String) -> String { s.trimmingCharacters(in: .whitespacesAndNewlines) }

    private var changed: (indexes: Bool, validator: Bool, level: Bool, action: Bool, options: Bool) {
        let c = snap()
        return (c.indexes != orig.indexes, trimmed(c.validator) != trimmed(orig.validator), c.level != orig.level, c.action != orig.action,
                trimmed(c.options) != trimmed(orig.options))
    }

    private var isDirty: Bool {
        let c = changed
        return c.indexes || c.validator || c.level || c.action || c.options
    }

    private func refreshDirty() {
        tab.dirty = isDirty
        updateEditTools()
    }

    private func updateEditTools() {
        editTools.isHidden = !(canEdit && info.isObject && section != "fields")
        let d = isDirty
        undoBtn.isEnabled = d
        previewBtn.isEnabled = d
        previewBtn.bezelColor = d ? Palette.color("accent") : nil
        updateIndexTools()
    }

    @objc private func validationChanged(_ p: NSPopUpButton) {
        let v = (p.selectedItem?.representedObject as? String) ?? ""
        if p === levelPopup { level = v } else { action = v }
        refreshDirty()
    }

    func addIndex() {
        guard canEdit else { return }
        seq += 1
        indexTable.add(id: seq)
    }

    private func revert() {
        view.window?.makeFirstResponder(nil)
        initEdit()
        renderIndexes()
        renderValidator()
        renderOptions()
        setError("")
        showPane()
    }

    // MARK: 预览与执行

    /// JSON 对象（空串为 nil）；不合法时报出是哪一项
    private func obj(_ text: String, _ what: String, required: Bool = false, editor: CodeEditor? = nil) throws -> JSON? {
        let s = trimmed(text)
        if s.isEmpty {
            if required { throw SpecError(text: tr("mongodb.st.required", ["what": what])) }
            return nil
        }
        guard let v = try? JSON.parse(s), v.isObject else {
            var e = SpecError(text: tr("mongodb.st.badJSON", ["what": what]), editor: editor)
            do { _ = try MongoJSONText.parse(text) } catch let x as MongoJSONText.SyntaxError { e.pos = x.pos } catch {}
            throw e
        }
        return v
    }

    /// 只把改了的部分放进 spec（docs/drivers/mongodb.md §8）
    func spec() throws -> JSON {
        var out = JSONObject()
        let ch = changed
        if ch.indexes { out["indexes"] = .array(try indexSpec()) }
        if ch.validator { out["validator"] = try obj(validatorText, tr("structure.validator"), editor: validatorEditor) ?? .null }
        if ch.level || ch.validator { out["validation_level"] = JSON(level) }
        if ch.action || ch.validator { out["validation_action"] = JSON(action) }
        if ch.options { out["options"] = try obj(optionsText, tr("mongodb.st.options"), editor: optionsEditor) ?? [:] }
        return .object(out)
    }

    /// 期望的全部索引（不含 _id_）：不在这里的现有索引会被删除
    func indexSpec() throws -> [JSON] {
        var names = Set<String>()
        var list: [JSON] = []
        for (i, r) in indexTable.rows.filter({ !$0.isID }).enumerated() {
            let what = r.name.isEmpty ? tr("mongodb.st.indexN", ["n": String(i + 1)]) : r.name
            let keysWhat = tr("mongodb.st.keysOf", ["name": what])
            guard let keys = try obj(r.keys, keysWhat, required: true), !(keys.object?.isEmpty ?? true) else {
                throw SpecError(text: tr("mongodb.st.required", ["what": keysWhat]))
            }
            if !r.name.isEmpty {
                if names.contains(r.name) { throw SpecError(text: tr("mongodb.st.dupName", ["name": r.name])) }
                names.insert(r.name)
            }
            var ttl: JSON = .null
            let t = trimmed(r.ttl)
            if !t.isEmpty {
                guard let d = Double(t), d.isFinite, d >= 0, d == d.rounded() else { throw SpecError(text: tr("mongodb.st.badTTL", ["name": what])) }
                ttl = JSON(d)
            }
            let partial = try obj(r.partial, tr("mongodb.st.partialOf", ["name": what])) ?? .null
            let options = try obj(r.options, tr("mongodb.st.optionsOf", ["name": what])) ?? .null
            list.append(["name": JSON(trimmed(r.name)), "keys": keys, "unique": JSON(r.unique), "sparse": JSON(r.sparse), "hidden": JSON(r.hidden),
                         "ttl": ttl, "partial": partial, "options": options])
        }
        return list
    }

    private func preview() {
        view.window?.makeFirstResponder(nil)
        setError("")
        guard let c = conn, isDirty else { return }
        let s: JSON
        do { s = try spec() } catch let e as SpecError {
            showSpecError(e)
            return
        } catch {
            setError(errorText(error))
            return
        }
        var b: JSON = ["db": JSON(db), "table": JSON(name), "spec": s]
        if !catalog.isEmpty { b["catalog"] = JSON(catalog) }
        PlanSheet(server: tab.server, conn: c, title: tr("table.previewCmd"), path: "/designer", body: b) { [weak self] r in
            guard let self else { return }
            Toast.success(tr("mongodb.st.applied", ["n": String(r["applied"].intValue)]), in: self.view.window)
            Task { await self.load(force: true) }
        }.present(on: view.window, size: NSSize(width: 720, height: 440))
    }

    // MARK: 跳转

    private func openData() {
        guard let c = conn else { return }
        Open.table(tab.server, tab.workspace, c, db: db, table: name, catalog: catalog)
    }

    private func openConsole() {
        guard let c = conn else { return }
        Open.console(tab.server, tab.workspace, c, db: db, catalog: catalog, sql: "db.getCollection(\(JSON(name).encoded())).getIndexes()")
    }

    // MARK: 关闭

    override func confirmClose() async -> Bool {
        guard isDirty else { return true }
        return await Dialogs.confirm(tr("designer.discardTitle"), message: tr("mongodb.st.discardHint"), ok: tr("designer.discard"), danger: true, in: view.window)
    }

    override var pendingWork: String? { isDirty ? tr("designer.unsaved") + "（\(tab.title)）" : nil }

    // MARK: 自测

    /// 改一下编辑器里的内容（自测构造改过的样子）
    func setValidator(_ s: String) {
        validatorEditor.string = s
        validatorText = s
        validatorHint.update()
        refreshDirty()
    }

    /// 加一行填好键的新索引（自测）
    func selfTestAddIndex(_ keys: String) {
        addIndex()
        guard var r = indexTable.rows.last else { return }
        r.keys = keys
        indexTable.rows[indexTable.rows.count - 1] = r
        view.window?.makeFirstResponder(nil)
        indexTable.reload()
        refreshDirty()
    }

    /// 按名称找一个索引行（自测核对键的顺序）
    func indexRow(named name: String) -> MongoIndexTable.Row? { indexTable.rows.first { $0.name == name } }

    /// 改一个索引的「隐藏」（自测：只改这一个，预览应只有一条 collMod）
    func setIndexHidden(_ name: String, _ on: Bool) {
        guard let i = indexTable.rows.firstIndex(where: { $0.name == name }) else { return }
        indexTable.rows[i].hidden = on
        indexTable.reload()
        refreshDirty()
    }

    /// 只做「查看将执行的命令」前的校验（自测不发请求）
    func selfTestPreview() {
        do { _ = try spec(); setError("") } catch let e as SpecError { showSpecError(e) } catch { setError(errorText(error)) }
    }
}

/// 代码编辑器为空时的占位文字（CodeEditor 本身没有占位，画在文本区左上角，不接收点击）
final class MongoEditorPlaceholder {
    private let editor: CodeEditor
    private let label: PassThroughLabel

    init(_ editor: CodeEditor, _ text: String) {
        self.editor = editor
        label = PassThroughLabel(labelWithString: text)
        label.font = Theme.editorFont
        label.textColor = .placeholderTextColor
        label.lineBreakMode = .byTruncatingTail
        let tv = editor.textView
        label.sizeToFit()
        label.setFrameOrigin(NSPoint(x: tv.textContainerInset.width + (tv.textContainer?.lineFragmentPadding ?? 5), y: tv.textContainerInset.height))
        tv.addSubview(label)
    }

    func update() { label.isHidden = !editor.string.isEmpty }

    final class PassThroughLabel: NSTextField {
        override func hitTest(_ point: NSPoint) -> NSView? { nil }
    }
}
