import AppKit

/// Elasticsearch 连接的结构标签（同网页版 IndexStructure.vue，docs/drivers/elasticsearch.md §7、§8、§12）：
/// 索引：概览、映射（字段树，追加字段）、设置（动态设置可以直接改）、别名（添加、去掉）；
/// 别名：指向的索引与合并的映射；数据流：后备索引、模板、时间字段与映射；模板：定义（可编辑）。
/// 修改一律走 POST /designer 或 /actions 先预览再执行（PlanSheet）。
/// 取数（load）与显示（apply / render）分开：自测直接给构造的结构，不发请求。
final class ESStructureTab: TabController {
    /// 对象树带来的分区（查看结构 / 映射 / 设置 / 统计）→ 这一页的分区
    static let sectionOf = ["fields": "overview", "stats": "overview", "indexes": "overview", "mapping": "mapping", "settings": "settings"]

    private struct SettingRow {
        let k: String
        let v: String
        let dyn: Bool
        let isNew: Bool
    }

    /// 自测用：构造的连接与结构（有它时不发请求）
    private let fixture: (conn: Conn, info: JSON)?
    private var info: JSON = .null
    private var loadError = ""
    private var loading = false
    private var loadSeq = 0
    private var section = "overview"

    // 映射
    private var mapView = "tree"
    private var collapsed = Set<String>()
    private var adding = false
    private var addRaw = false
    private var fieldRows: [ESForms.FieldRow] = [.init()]
    private var rawFields = "{\n  \"properties\": {\n  }\n}"
    private var addErr = ""

    // 设置
    private var settingsFlat: [String: String] = [:]
    private var setFilter = ""
    private var editKeys: [String] = []
    private var editVals: [String: String] = [:]
    private var settingRows: [SettingRow] = []
    private weak var settingsTable: ESTable?
    private let filterField = NSSearchField()
    private let editedLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private lazy var revertBtn = ESKit.button(tr("es.st.revert")) { [weak self] in self?.revertSettings() }
    private lazy var previewSetBtn = ESKit.button(tr("es.st.previewChange"), primary: true) { [weak self] in self?.previewSettings() }
    private let newKeyBox = NSComboBox()
    private let newValField = NSTextField.input("", placeholder: tr("es.st.settingValue"))
    private lazy var addSetBtn = ESKit.button(tr("es.st.addSetting"), icon: "plus") { [weak self] in self?.addSetting() }

    // 模板
    private var tplText = ""
    private var tplErr = ""

    // 页头
    private let icon = NSImageView()
    private let titleLabel = NSTextField.label("", font: Theme.font(15, .semibold))
    private let kindBadge = Badge("")
    private let healthBadge = Badge("")
    private let spin = spinner()
    private lazy var moreBtn = IconButton(icon: "more", tooltip: tr("es.menu.more")) { [weak self] in self?.showActionMenu() }
    private lazy var dataBtn = IconButton(icon: "table", tooltip: tr("explorer.openData")) { [weak self] in self?.openData() }
    private lazy var consoleBtn = IconButton(icon: "terminal", tooltip: tr("explorer.newConsole")) { [weak self] in self?.openConsole() }
    private lazy var refreshBtn = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.reload() }
    private let sectionBar = SegmentBar()
    private let aliasBox = NSStackView()
    private var subbar: NSView?
    private let body = NSView()

    init(tab: WorkspaceTab, fixture: (conn: Conn, info: JSON)? = nil) {
        self.fixture = fixture
        super.init(tab: tab)
    }
    required init?(coder: NSCoder) { fatalError() }

    // MARK: 属性

    private var esConn: Conn? { fixture?.conn ?? conn }
    private var db: String { tab.params["database"].str.isEmpty ? "_" : tab.params["database"].str }
    private var name: String { tab.params["name"].string ?? tab.params["table"].str }
    private var catalog: String { tab.params["catalog"].str }
    private var tpl: (kind: String, name: String)? { ESForms.templateRef(name) }
    private var extra: JSON { info["extra"] }
    private var kind: String { info["kind"].string ?? (tpl != nil ? "template" : "index") }
    private var titleText: String { tpl?.name ?? name }
    private var canWrite: Bool {
        guard let c = esConn, c.canWrite else { return false }
        return fixture != nil || (driverInfo?.has("ddl") ?? true)
    }
    private var canAddFields: Bool { canWrite && ["index", "alias", "datastream"].contains(kind) }
    private var canEditSettings: Bool { canWrite && kind == "index" }
    private var dynamicList: [String] { extra["dynamic_settings"].stringArray }

    private var sections: [String] {
        switch kind {
        case "template": return ["definition"]
        case "alias": return ["overview", "mapping"]
        case "datastream": return ["overview", "mapping", "settings"]
        case "index": return ["overview", "mapping", "settings", "aliases"]
        default: return ["mapping", "settings"]
        }
    }

    private var kindIcon: String {
        switch kind {
        case "template": return "template"
        case "alias": return "link"
        case "datastream": return "datastream"
        default: return "index"
        }
    }

    /// 别名指向的索引：[{index, is_write_index, filter, routing}]
    private var aliasIndices: [JSON] { extra["indices"].arrayValue.map { $0.isString ? ["index": $0] : $0 } }

    /// 数据流的后备索引（字符串或 {index_name}）
    private var backing: [String] {
        extra["backing_indices"].arrayValue.map { $0.string ?? $0["index_name"].string ?? $0["index"].str }.filter { !$0.isEmpty }
    }

    private var tplKind: String { extra["template_kind"].string ?? tpl?.kind ?? "index_template" }

    // MARK: 页面

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        titleLabel.lineBreakMode = .byTruncatingMiddle
        titleLabel.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        titleLabel.isSelectable = true
        let head = hstack([icon, titleLabel, kindBadge, healthBadge, spacer(), spin, moreBtn, dataBtn, consoleBtn, refreshBtn], spacing: 8)
        sectionBar.onChange = { [weak self] i in self?.selectSection(i) }
        aliasBox.orientation = .horizontal
        aliasBox.spacing = 4
        let sub = hstack([sectionBar, spacer(), aliasBox], spacing: 8)
        subbar = sub
        let v = vstack([head, sub, body], spacing: 12)
        v.edgeInsets = NSEdgeInsets(top: 12, left: 18, bottom: 14, right: 18)
        for x in [head, sub, body] as [NSView] {
            x.translatesAutoresizingMaskIntoConstraints = false
            x.widthAnchor.constraint(equalTo: v.widthAnchor, constant: -36).isActive = true
        }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        body.setContentCompressionResistancePriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        setupSettingsControls()
        section = startSection()
        if let f = fixture { apply(f.info) } else {
            render()
            Task { await load() }
        }
    }

    /// 对象树带着分区再打开这个标签（Open.structure 改了 section 参数）：切到那个分区
    override func activated() {
        let want = startSection()
        guard want != section, info.isNull || sections.contains(want) else { return }
        section = want
        if isViewLoaded { render() }
    }

    private func startSection() -> String {
        if tpl != nil { return "definition" }
        let p = tab.params["section"].str
        return ESStructureTab.sectionOf[p] ?? (p.isEmpty ? "overview" : p)
    }

    private func selectSection(_ i: Int) {
        guard sections.indices.contains(i) else { return }
        section = sections[i]
        setParam("section", JSON(section))
        renderBody()
    }

    // MARK: 取数

    private func reload() { Task { await load() } }

    private func load() async {
        guard fixture == nil, let c = await ensureConn() else { return }
        loadSeq += 1
        let seq = loadSeq
        loading = true
        renderHeader()
        do {
            let r = try await API.get(tab.server, "/connections/\(c.id)/databases/\(API.seg(db))/tables/\(API.seg(name))", catalog.isEmpty ? [:] : ["catalog": catalog])
            guard seq == loadSeq else { return }
            loading = false
            apply(r)
        } catch {
            guard seq == loadSeq else { return }
            loading = false
            loadError = errorText(error)
            render()
        }
    }

    /// 套用一份结构（GET …/tables/{name} 的返回）
    private func apply(_ j: JSON) {
        info = j
        loadError = ""
        settingsFlat = ESForms.flattenSettings(j["settings"])
        let t = j["extra"]["template"]
        tplText = t.isNull ? "" : t.pretty()
        tplErr = ""
        if !sections.contains(section) { section = sections.first ?? "overview" }
        render()
    }

    /// 改了别名等之后刷新对象树里这个连接（保留展开状态）
    private func refreshTree() {
        guard fixture == nil, let c = esConn else { return }
        Sidebar.invalidate(server: tab.server, connection: c.id)
    }

    // MARK: 显示

    private func render() {
        renderHeader()
        renderBody()
    }

    private func renderHeader() {
        icon.image = Icons.image(kindIcon, size: Theme.s(18), color: Palette.color("accent"))
        titleLabel.stringValue = titleText
        titleLabel.toolTip = name
        kindBadge.text = L10n.has("es.st.kind." + kind) ? tr("es.st.kind." + kind) : kind
        let h = extra["health"].str
        healthBadge.text = h
        healthBadge.color = ESKit.healthColor(h)
        healthBadge.isHidden = h.isEmpty
        if loading { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
        moreBtn.isHidden = actionMenuItems().isEmpty
        dataBtn.isHidden = kind == "template"
        consoleBtn.isHidden = kind == "template"
        refreshBtn.isEnabled = !loading
        sectionBar.items = sections.map { tr("es.st." + $0) }
        sectionBar.selected = sections.firstIndex(of: section) ?? 0
        // 只有一个分区（模板：别名就在定义里）时整行不显示
        sectionBar.isHidden = info.isNull || sections.count < 2
        subbar?.isHidden = sectionBar.isHidden
        aliasBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for a in info["aliases"].stringArray.prefix(8) { aliasBox.addArrangedSubview(Badge(a, color: Palette.color("accent"))) }
    }

    private func renderBody() {
        body.removeAllSubviews()
        settingsTable = nil
        let content: NSView
        if !loadError.isEmpty {
            content = errorState(loadError)
        } else if info.isNull {
            content = ESKit.empty(tr("common.loading"))
        } else {
            switch section {
            case "mapping": content = mappingPane()
            case "settings": content = settingsPane()
            case "aliases": content = aliasesPane()
            case "definition": content = definitionPane()
            default: content = overviewPane()
            }
        }
        body.pin(content)
    }

    private func errorState(_ text: String) -> NSView {
        let icon = NSImageView(image: Icons.image("error", size: 22, color: Palette.color("danger")))
        let l = NSTextField.wrapping(text, font: Theme.font, color: .secondaryLabelColor, width: 520)
        let retry = Button(title: tr("common.retry")) { [weak self] in self?.reload() }
        let s = vstack([icon, l, retry], spacing: 8, align: .centerX)
        let v = NSView()
        v.addSubview(s)
        s.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([s.centerXAnchor.constraint(equalTo: v.centerXAnchor), s.topAnchor.constraint(equalTo: v.topAnchor, constant: 40)])
        return v
    }

    /// 一个分区：竖排，宽度占满；fill 吃掉剩下的高度
    private func pane(_ parts: [NSView], fill: NSView? = nil) -> NSView {
        let v = vstack(parts, spacing: 10)
        for x in parts {
            x.translatesAutoresizingMaskIntoConstraints = false
            x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        }
        if let fill {
            fill.setContentHuggingPriority(.init(1), for: .vertical)
            fill.setContentCompressionResistancePriority(.init(1), for: .vertical)
        } else {
            v.addArrangedSubview(spacer())
        }
        return v
    }

    private func caption(_ s: String) -> NSTextField {
        NSTextField.label(s, font: Theme.font(12.5, .semibold), color: .secondaryLabelColor)
    }

    // MARK: 概览

    private func facts() -> [(String, String)] {
        var out: [(String, String)] = []
        let x = extra
        func add(_ k: String, _ v: JSON) {
            let text: String
            switch v {
            case .null: return
            case .string(let s): text = s
            case .number(let d): text = ESKit.int(d)
            default: text = ESForms.compact(v, 200)
            }
            if !text.isEmpty { out.append((tr("es.st." + k), text)) }
        }
        add("status", x["status"])
        let st = info["stats"]
        if st.isObject {
            add("docs", JSON(ESKit.int(st["count"].double ?? 0)))
            add("size", JSON(ESKit.bytes(st["size"].double ?? 0)))
            if let s = st["storage_size"].double, s != 0 { add("storage", JSON(ESKit.bytes(s))) }
        }
        add("shards", x["primaries"])
        add("replicas", x["replicas"])
        add("template", x["template"])
        add("timestampField", x["timestamp_field"])
        add("generation", x["generation"])
        add("uuid", x["uuid"])
        let cd = x["creation_date"]
        if !cd.isNull {
            if let ms = cd.double { add("created", JSON(Format.time(ms))) } else { add("created", cd) }
        }
        return out
    }

    private func overviewPane() -> NSView {
        var parts: [NSView] = []
        let f = facts()
        if !f.isEmpty { parts.append(ESFactsView(f)) }
        if kind == "alias" {
            parts.append(caption(tr("es.st.indices")))
            let rows = aliasIndices
            let t = ESTable(cols: [.init(id: "index", title: tr("es.st.kind.index"), width: 280), .init(id: "write", title: tr("es.st.writeIndex"), width: 90),
                                   .init(id: "routing", title: tr("es.st.routing"), width: 140), .init(id: "filter", title: tr("es.st.filter"), width: 360)])
            t.count = { rows.count }
            t.cell = { [weak self] r, id in
                let x = rows[r]
                switch id {
                case "index": return ESKit.link(x["index"].str, mono: true) { self?.openObject(x["index"].str) }
                case "write": return NSTextField.label(x["is_write_index"].boolValue ? tr("common.yes") : "", font: Theme.font)
                case "routing": return ESKit.mono(x["routing"].string ?? x["index_routing"].str)
                default: return ESKit.mono(x["filter"].isNull ? "" : ESForms.compact(x["filter"], 200), color: .secondaryLabelColor, size: 11.5)
                }
            }
            let box = ESKit.box(t)
            box.heightAnchor.constraint(equalToConstant: t.fullHeight + 2).isActive = true
            parts.append(box)
        }
        if kind == "datastream" && !backing.isEmpty {
            parts.append(caption(tr("es.st.backing")))
            parts.append(ESFlowView(backing.map { b in ESChip(b) { [weak self] in self?.openObject(b) } }))
        }
        let v = vstack(parts, spacing: 12)
        for x in parts {
            x.translatesAutoresizingMaskIntoConstraints = false
            x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        }
        if let i = parts.firstIndex(where: { $0 is NSTextField }), i > 0 { v.setCustomSpacing(20, after: parts[i - 1]) }
        return ESKit.scroll(v, insets: NSEdgeInsets(top: 0, left: 0, bottom: 16, right: 0))
    }

    private func openObject(_ n: String) {
        guard let c = esConn, !n.isEmpty, fixture == nil else { return }
        Open.structure(tab.server, tab.workspace, c, db: db, name: n, catalog: catalog)
    }

    private func openData() {
        guard let c = esConn, fixture == nil else { return }
        Open.table(tab.server, tab.workspace, c, db: db, table: name, catalog: catalog)
    }

    private func openConsole() {
        guard let c = esConn, fixture == nil else { return }
        Open.console(tab.server, tab.workspace, c, db: db, catalog: catalog)
    }

    // MARK: 映射

    private func mappingPane() -> NSView {
        let tree = ESForms.mappingTree(info["mapping"])
        let count = NSTextField.label(tr("es.st.fieldCount", ["n": String(ESForms.countFields(tree))]), font: Theme.font(12.5), color: .secondaryLabelColor)
        let viewBar = SegmentBar(items: [tr("es.st.tree"), tr("es.st.raw")], selected: mapView == "tree" ? 0 : 1)
        viewBar.onChange = { [weak self] i in
            self?.mapView = i == 0 ? "tree" : "json"
            self?.renderBody()
        }
        var cap: [NSView] = [count, spacer(), viewBar]
        if canAddFields && !adding { cap.append(ESKit.button(tr("es.st.addFields"), icon: "plus") { [weak self] in self?.startAdd() }) }
        var parts: [NSView] = [hstack(cap, spacing: 8)]
        if adding { parts.append(addBox()) }
        let meta = ESForms.mappingMeta(info["mapping"])
        if !meta.isEmpty && mapView == "tree" { parts.append(metaLine(meta)) }
        let content: NSView
        if mapView == "tree" {
            if tree.isEmpty {
                content = ESKit.empty(tr("es.st.noMapping"))
            } else {
                let o = ESMappingOutline()
                o.set(tree, collapsed: collapsed)
                o.onCollapse = { [weak self] path, c in if c { self?.collapsed.insert(path) } else { self?.collapsed.remove(path) } }
                content = ESKit.box(o)
            }
        } else {
            let j = JSONTreeView()
            j.set(info["mapping"].isNull ? [:] : info["mapping"], expandDepth: 3)
            content = ESKit.box(j)
        }
        parts.append(content)
        return pane(parts, fill: content)
    }

    /// 映射顶层参数（dynamic、_source…）：一行，名称淡色、值等宽
    private func metaLine(_ meta: JSONObject) -> NSView {
        let s = NSMutableAttributedString()
        for (i, (k, v)) in meta.pairs.enumerated() {
            if i > 0 { s.append(NSAttributedString(string: "     ")) }
            s.append(NSAttributedString(string: k + " ", attributes: [.font: Theme.mono(11.5), .foregroundColor: NSColor.tertiaryLabelColor]))
            s.append(NSAttributedString(string: v.string ?? ESForms.compact(v, 120), attributes: [.font: Theme.mono(11.5), .foregroundColor: NSColor.labelColor]))
        }
        let l = NSTextField(labelWithAttributedString: s)
        l.lineBreakMode = .byWordWrapping
        l.maximumNumberOfLines = 3
        l.isSelectable = true
        l.setContentCompressionResistancePriority(.init(1), for: .horizontal)
        return l
    }

    private func startAdd() {
        adding = true
        addErr = ""
        fieldRows = [.init()]
        renderBody()
    }

    /// 追加字段的编辑框：表格填写（字段路径、类型、其他参数）或直接写 JSON
    private func addBox() -> NSView {
        let mode = ESKit.link(addRaw ? tr("es.st.formMode") : tr("es.st.rawMode")) { [weak self] in
            self?.addRaw.toggle()
            self?.renderBody()
        }
        var inner: [NSView] = [hstack([NSTextField.label(tr("es.st.addFields"), font: Theme.font(13, .semibold)), InfoButton(tr("es.st.addFieldsHint")), spacer(), mode], spacing: 4)]
        if addRaw {
            let ed = ESCodeField(rawFields, height: 180, lineNumbers: true)
            ed.onChange = { [weak self] s in self?.rawFields = s }
            inner.append(ed)
        } else {
            for i in fieldRows.indices { inner.append(fieldRowView(i)) }
            inner.append(ESKit.link(tr("es.st.addRow"), icon: "plus") { [weak self] in
                self?.fieldRows.append(.init())
                self?.renderBody()
            })
        }
        if !addErr.isEmpty { inner.append(ESKit.error(addErr)) }
        let cancel = ESKit.button(tr("common.cancel")) { [weak self] in
            self?.adding = false
            self?.renderBody()
        }
        inner.append(hstack([spacer(), cancel, ESKit.button(tr("es.st.previewChange"), primary: true) { [weak self] in self?.previewFields() }], spacing: 8))
        let v = vstack(inner, spacing: 8)
        for x in inner where !(x is NSButton) {
            x.translatesAutoresizingMaskIntoConstraints = false
            x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true
        }
        let box = ColorView(color: NSColor.labelColor.withAlphaComponent(0.025))
        box.borderColor = .separatorColor
        box.cornerRadius = 8
        box.pin(v, insets: NSEdgeInsets(top: 10, left: 12, bottom: 10, right: 12))
        return box
    }

    private func fieldRowView(_ i: Int) -> NSView {
        let r = fieldRows[i]
        let path = NSTextField.input(r.path, placeholder: tr("es.st.fieldPath"))
        path.font = Theme.mono(12)
        ESWatcher.on(path) { [weak self] s in self?.fieldRows[safe: i]?.path = s }
        let type = NSComboBox()
        type.addItems(withObjectValues: ESForms.fieldTypes)
        type.stringValue = r.type
        type.font = Theme.mono(12)
        type.completes = true
        type.numberOfVisibleItems = 14
        type.placeholderString = tr("es.st.fieldType")
        ESWatcher.on(type) { [weak self] s in self?.fieldRows[safe: i]?.type = s }
        let params = NSTextField.input(r.params, placeholder: tr("es.st.fieldParams"))
        params.font = Theme.mono(12)
        ESWatcher.on(params) { [weak self] s in self?.fieldRows[safe: i]?.params = s }
        let minus = IconButton(icon: "minus", tooltip: tr("common.remove"), size: 14) { [weak self] in
            guard let self, self.fieldRows.count > 1 else { return }
            self.fieldRows.remove(at: i)
            self.renderBody()
        }
        minus.isEnabled = fieldRows.count > 1
        type.translatesAutoresizingMaskIntoConstraints = false
        type.widthAnchor.constraint(equalToConstant: Theme.s(170)).isActive = true
        // 两个输入框的比例约束要等它们进了同一个父视图再加（没有共同祖先时 AppKit 抛异常）
        let row = hstack([path, type, params, minus], spacing: 6)
        path.widthAnchor.constraint(equalTo: params.widthAnchor, multiplier: 0.75).isActive = true
        return row
    }

    private func previewFields() {
        view.window?.makeFirstResponder(nil)
        addErr = ""
        let addFields: JSON
        if addRaw {
            guard let o = ESForms.object(rawFields) else { return showAddErr(tr("es.create.jsonBad", ["field": tr("es.st.addFields")])) }
            addFields = ESForms.truthy(o["properties"]) ? o : ["properties": o]
        } else {
            switch ESForms.buildProperties(fieldRows) {
            case .bad(let n, let reason):
                return showAddErr(tr(reason == "field" ? "es.st.fieldBad" : "es.st.paramsBad", ["n": String(n)]))
            case .ok(let p):
                if p["properties"].object?.isEmpty ?? true { return showAddErr(tr("es.st.fieldBad", ["n": "1"])) }
                addFields = p
            }
        }
        renderBody()
        plan(tr("es.st.addFields") + " · " + titleText, ["add_fields": addFields]) { [weak self] in
            self?.adding = false
            self?.reload()
        }
    }

    private func showAddErr(_ s: String) {
        addErr = s
        renderBody()
    }

    // MARK: 设置

    private func setupSettingsControls() {
        filterField.placeholderString = tr("es.st.filterSettings")
        filterField.controlSize = .small
        filterField.sendsSearchStringImmediately = true
        filterField.target = self
        filterField.action = #selector(filterChanged)
        filterField.translatesAutoresizingMaskIntoConstraints = false
        filterField.widthAnchor.constraint(equalToConstant: Theme.s(260)).isActive = true
        newKeyBox.font = Theme.mono(12)
        newKeyBox.completes = true
        newKeyBox.numberOfVisibleItems = 12
        newKeyBox.placeholderString = tr("es.st.settingKey")
        ESWatcher.on(newKeyBox) { [weak self] s in self?.addSetBtn.isEnabled = !s.trimmingCharacters(in: .whitespaces).isEmpty }
        newValField.font = Theme.mono(12)
        newValField.target = self
        newValField.action = #selector(newValSubmitted)
    }

    @objc private func filterChanged() {
        setFilter = filterField.stringValue
        reloadSettings()
    }

    @objc private func newValSubmitted() { addSetting() }

    private func computeSettingRows() -> [SettingRow] {
        let q = setFilter.trimmingCharacters(in: .whitespaces).lowercased()
        let dyn = dynamicList
        var out = settingsFlat.keys.sorted()
            .filter { k in q.isEmpty || k.lowercased().contains(q) || (settingsFlat[k] ?? "").lowercased().contains(q) }
            .map { SettingRow(k: $0, v: settingsFlat[$0] ?? "", dyn: ESForms.isDynamic($0, dyn), isNew: false) }
        for k in editKeys where settingsFlat[k] == nil { out.append(SettingRow(k: k, v: editVals[k] ?? "", dyn: true, isNew: true)) }
        return out
    }

    private func reloadSettings() {
        settingRows = computeSettingRows()
        settingsTable?.reload()
    }

    private func settingsPane() -> NSView {
        filterField.stringValue = setFilter
        var cap: [NSView] = [filterField]
        if canEditSettings { cap.append(InfoButton(tr("es.st.settingsHint"))) }
        cap += [spacer(), editedLabel, revertBtn, previewSetBtn]
        updateSettingsHeader()
        var parts: [NSView] = [hstack(cap, spacing: 8)]
        settingRows = computeSettingRows()
        let content: NSView
        if settingsFlat.isEmpty && editKeys.isEmpty {
            content = ESKit.empty(tr("es.st.noSettings"))
        } else {
            let t = ESTable(cols: [.init(id: "k", title: tr("es.st.settingKey"), width: 380), .init(id: "v", title: tr("es.st.settingValue"), width: 380),
                                   .init(id: "b", title: "", width: 110, align: .right)], rowHeight: 28)
            t.count = { [weak self] in self?.settingRows.count ?? 0 }
            t.cell = { [weak self] r, id in self?.settingCell(r, id) ?? NSView() }
            t.tint = { [weak self] r in
                guard let self, self.settingRows.indices.contains(r), self.editVals[self.settingRows[r].k] != nil else { return nil }
                return Palette.color("warning").withAlphaComponent(0.12)
            }
            settingsTable = t
            content = ESKit.box(t)
        }
        parts.append(content)
        if canEditSettings {
            let addable = dynamicList.filter { !$0.hasSuffix("*") && settingsFlat[$0] == nil }
            newKeyBox.removeAllItems()
            newKeyBox.addItems(withObjectValues: addable)
            addSetBtn.isEnabled = !newKeyBox.stringValue.trimmingCharacters(in: .whitespaces).isEmpty
            newValField.translatesAutoresizingMaskIntoConstraints = false
            if newValField.constraints.first(where: { $0.identifier == "w" }) == nil {
                let c = newValField.widthAnchor.constraint(equalToConstant: Theme.s(240))
                c.identifier = "w"
                c.isActive = true
            }
            parts.append(hstack([newKeyBox, newValField, addSetBtn], spacing: 6))
        }
        return pane(parts, fill: content)
    }

    private func settingCell(_ r: Int, _ id: String) -> NSView {
        guard settingRows.indices.contains(r) else { return NSView() }
        let row = settingRows[r]
        switch id {
        case "k":
            return ESKit.mono(row.k)
        case "v":
            if !row.isNew && row.dyn && canEditSettings {
                let f = NSTextField.input(editVals[row.k] ?? row.v)
                f.font = Theme.mono(11.5)
                f.controlSize = .small
                ESWatcher.on(f) { [weak self] s in self?.editSetting(row.k, s, row: r) }
                return f
            }
            return ESKit.mono(row.v, color: row.isNew ? Palette.color("warning") : .labelColor)
        default:
            if row.isNew {
                return IconButton(icon: "minus", tooltip: tr("common.remove"), size: 14) { [weak self] in self?.removeEdit(row.k) }
            }
            return row.dyn ? Badge(tr("es.st.dynamic"), color: .secondaryLabelColor) : NSView()
        }
    }

    private func setEdit(_ k: String, _ v: String) {
        if editVals[k] == nil { editKeys.append(k) }
        editVals[k] = v
    }

    private func removeEdit(_ k: String) {
        editKeys.removeAll { $0 == k }
        editVals[k] = nil
        reloadSettings()
        updateSettingsHeader()
    }

    /// 改一项设置：改回原值等于没改
    private func editSetting(_ k: String, _ v: String, row: Int) {
        if v == settingsFlat[k] {
            editKeys.removeAll { $0 == k }
            editVals[k] = nil
        } else {
            setEdit(k, v)
        }
        updateSettingsHeader()
        settingsTable?.setTint(row: row)
    }

    private func addSetting() {
        let k = newKeyBox.stringValue.trimmingCharacters(in: .whitespaces)
        guard !k.isEmpty else { return }
        setEdit(k, newValField.stringValue)
        newKeyBox.stringValue = ""
        newValField.stringValue = ""
        addSetBtn.isEnabled = false
        reloadSettings()
        updateSettingsHeader()
    }

    private func revertSettings() {
        editKeys = []
        editVals = [:]
        reloadSettings()
        updateSettingsHeader()
    }

    private func updateSettingsHeader() {
        let n = editKeys.count
        editedLabel.stringValue = tr("es.st.edited", ["n": String(n)])
        for v in [editedLabel, revertBtn, previewSetBtn] as [NSView] { v.isHidden = n == 0 }
    }

    private func previewSettings() {
        view.window?.makeFirstResponder(nil)
        guard !editKeys.isEmpty else { return }
        var s = JSONObject()
        for k in editKeys { s[k] = ESForms.settingValue(editVals[k] ?? "", orig: settingsFlat[k]) }
        plan(tr("es.st.settings") + " · " + titleText, ["settings": .object(s)]) { [weak self] in
            self?.revertSettings()
            self?.reload()
        }
    }

    // MARK: 别名

    private func aliasesPane() -> NSView {
        var cap: [NSView] = [caption(tr("es.st.aliases")), spacer()]
        if canWrite { cap.append(ESKit.button(tr("es.st.addAlias"), icon: "plus") { [weak self] in self?.addAlias() }) }
        let list = info["aliases"].stringArray
        let defs = extra["alias_defs"]
        let content: NSView
        if list.isEmpty {
            content = ESKit.empty(tr("es.st.noAliases"))
        } else {
            let t = ESTable(cols: [.init(id: "name", title: tr("es.st.aliasName"), width: 280), .init(id: "write", title: tr("es.st.writeIndex"), width: 90),
                                   .init(id: "filter", title: tr("es.st.filter"), width: 420), .init(id: "act", title: "", width: 40, align: .right)], rowHeight: 28)
            let can = canWrite
            t.count = { list.count }
            t.cell = { [weak self] r, id in
                let a = list[r], d = defs[a]
                switch id {
                case "name": return ESKit.link(a, mono: true) { self?.openObject(a) }
                case "write": return NSTextField.label(d["is_write_index"].boolValue ? tr("common.yes") : "", font: Theme.font)
                case "filter": return ESKit.mono(d["filter"].isNull ? "" : ESForms.compact(d["filter"], 200), color: .secondaryLabelColor, size: 11.5)
                default:
                    return can ? IconButton(icon: "trash", tooltip: tr("es.st.removeAlias"), size: 14) { self?.removeAlias(a) } : NSView()
                }
            }
            content = ESKit.box(t)
        }
        return pane([hstack(cap, spacing: 8), content], fill: content)
    }

    private func addAlias() {
        guard let c = esConn else { return }
        ESUI.runAction(server: tab.server, conn: c, window: view.window, target: .init(db: db, table: name, name: titleText),
                       action: "es_add_alias", fields: ESUI.aliasFields()) { [weak self] in
            self?.reload()
            self?.refreshTree()
        }
    }

    private func removeAlias(_ a: String) {
        guard let c = esConn else { return }
        ESUI.openPlan(server: tab.server, conn: c, window: view.window, title: tr("es.act.es_remove_alias", ["name": titleText]) + " · " + a, path: "/actions",
                      body: ["action": "es_remove_alias", "db": JSON(db), "table": JSON(name), "params": ["name": JSON(a)]]) { [weak self] _ in
            self?.reload()
            self?.refreshTree()
        }
    }

    // MARK: 模板定义

    private func definitionPane() -> NSView {
        var cap: [NSView] = [Badge(tr("es.template." + tplKind), color: Palette.color("accent")), spacer()]
        if canWrite { cap.append(ESKit.button(tr("es.template.save"), primary: true) { [weak self] in self?.saveTemplate() }) }
        let ed = ESCodeField(tplText, editable: canWrite, lineNumbers: true)
        ed.onChange = { [weak self] s in self?.tplText = s }
        var parts: [NSView] = [hstack(cap, spacing: 8), ed]
        if !tplErr.isEmpty { parts.append(ESKit.error(tplErr)) }
        return pane(parts, fill: ed)
    }

    private func saveTemplate() {
        tplErr = ""
        guard let o = ESForms.object(tplText) else {
            tplErr = tr("es.template.bodyBad")
            renderBody()
            return
        }
        plan(tr("es.template.editTitle") + " · " + titleText, ["kind": JSON(tplKind), "name": JSON(tpl?.name ?? titleText), "template": o]) { [weak self] in self?.reload() }
    }

    // MARK: 共用

    /// 设计器的修改：POST /designer {db, table, spec} 先预览再执行
    private func plan(_ label: String, _ spec: JSON, onDone: @escaping () -> Void) {
        guard let c = esConn else { return }
        var b: JSON = ["db": JSON(db), "table": JSON(name), "spec": spec]
        if !catalog.isEmpty { b["catalog"] = JSON(catalog) }
        ESUI.openPlan(server: tab.server, conn: c, window: view.window, title: label, path: "/designer", body: b) { _ in onDone() }
    }

    /// 页头「索引操作」菜单：同对象树上这个节点的驱动菜单（打开 / 关闭、刷新、落盘、强制合并…）
    private func actionMenuItems() -> [NSMenuItem] {
        guard let c = esConn, !info.isNull, kind != "template" else { return [] }
        let closed = ["close", "closed"].contains(extra["status"].str)
        let badge = closed ? "closed" : (kind == "alias" && aliasIndices.contains { $0["is_write_index"].boolValue } ? "w" : "")
        let node: JSON = ["key": JSON(name), "path": ["_", JSON(name)], "kind": JSON(kind), "name": JSON(name), "ref": ["db": JSON(db), "table": JSON(name)], "badge": JSON(badge)]
        let ctx = NodeContext(server: tab.server, ws: tab.workspace, conn: c, node: node, window: view.window) { [weak self] in
            self?.reload()
            self?.refreshTree()
        }
        return ESUI.nodeMenu(ctx, canWrite: canWrite)
    }

    private func showActionMenu() {
        let items = actionMenuItems()
        guard !items.isEmpty else { return }
        NSMenu(items: items).popUp(positioning: nil, at: NSPoint(x: 0, y: moreBtn.bounds.height + 4), in: moreBtn)
    }

    // MARK: 自测

    /// 自测用：先放好编辑中的状态（设置改动、追加字段），再取图
    func preset(edits: [(String, String)] = [], addRows: [ESForms.FieldRow]? = nil) {
        for (k, v) in edits { setEdit(k, v) }
        if let rows = addRows {
            adding = true
            fieldRows = rows
        }
    }
}

private extension Array {
    subscript(safe i: Int) -> Element? {
        get { indices.contains(i) ? self[i] : nil }
        set { if let v = newValue, indices.contains(i) { self[i] = v } }
    }
}
