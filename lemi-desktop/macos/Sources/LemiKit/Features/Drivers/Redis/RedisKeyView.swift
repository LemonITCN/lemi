import AppKit

/// Redis 键视图（docs/drivers/redis.md §8，同网页版 KeyView.vue）：表格标签整个换成它（DriverUI.dataView）。
/// 上方键信息条（类型、TTL 可改、编码、内存、长度）与键操作（复制键名、刷新、改名、删除、导出导入、在控制台打开）；下方按类型：
/// string 值编辑器（文本 / JSON / 十六进制 / 图片）；hash / list / set / zset 表格编辑（字段 / 成员模式过滤、zset 按分数正倒序、
/// list 插入首尾）；stream 条目表格 + 消费组侧栏；ReJSON 树编辑；其他类型只读说明。修改一律走 /data/apply（WATCH + MULTI，带旧值核对）。
/// 取数（load）与显示（show）分开：自测用 show 显示构造的数据，不发请求。
final class RedisKeyTab: TabController {
    // MARK: 状态
    private var result: JSON = .null
    private var info: JSON = .null
    private var loading = false
    private var loadError = ""
    private var gone = false
    private var whereText: String
    private var sortDir: String
    private var limit: Int
    private var offset = 0
    private var cursor = ""
    private var cursorStack: [String] = []
    private var baseStack: [Int] = []
    private var rowBase = 0
    private var changes = 0
    private var editorDirty = false
    private var submitting = false
    private var showGroups = true
    private var loadSeq = 0
    private var loadedContinuations: [CheckedContinuation<Void, Never>] = []
    /// 自测：不取数，只显示 show 给的数据；用构造的连接（示例库里没有 Redis 连接）
    private var offline = false
    private var fixedConn: Conn?
    /// 集合类型的界面建好了（之后过滤框里的文字就是当前条件）
    private var builtCollection = false

    // MARK: 视图
    private let head = ToolbarView(height: 38)
    private let typeBadge = Badge("", color: Palette.color("accent"))
    private let keyLabel = NSTextField.label("", font: .monospacedSystemFont(ofSize: Theme.s(13), weight: .semibold))
    private let ttlPill = RedisPill(icon: "clock", text: "")
    private let facts = NSTextField.label("")
    private let infoGroup = NSStackView()
    private let spin = spinner()
    private let prodBadge = Badge(tr("explorer.env.prod"), color: Palette.color("danger"))
    private let readOnlyBadge = Badge(tr("table.readOnly"))
    private let writeTools = NSStackView()
    private let importBtn = IconButton(icon: "upload", tooltip: tr("table.import"))
    private let body = NSView()

    // 集合类型
    private let sub = ToolbarView(height: 34)
    private let editTools = NSStackView()
    private let revertBtn = IconButton(icon: "undo", tooltip: tr("table.revertAll"))
    private let previewBtn = IconButton(icon: "code", tooltip: tr("table.previewCmd"))
    private let submitBtn = Button(title: tr("table.submit"))
    private let listTools = NSStackView()
    private let streamTools = NSStackView()
    private let filterBox = ColorView(color: .textBackgroundColor)
    private let filterKw = NSTextField.label("", font: Theme.font(11.5), color: .secondaryLabelColor)
    private let filterField = NSTextField()
    private let filterSpacer = spacer()
    private let order = SegmentBar()
    private let groupsBtn = IconButton(icon: "panel-right", tooltip: tr("redis.groups.title"))
    let grid = DataGridView()
    let groupsView = RedisStreamGroups()
    private let status = ToolbarView(height: 26)
    private let rangeLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let durLabel = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let pendingLabel = NSTextField.label("", font: Theme.smallFont, color: Palette.color("warning"))
    private let pageSize = NSPopUpButton()
    private let prevBtn = IconButton(icon: "chevron-left", tooltip: tr("table.prev"), size: 14)
    private let nextBtn = IconButton(icon: "chevron-right", tooltip: tr("table.next"), size: 14)
    private lazy var collectionView: NSView = buildCollection()

    // 值编辑器
    let stringEditor = RedisStringEditor()
    let jsonEditor = RedisJSONDocEditor()

    override init(tab: WorkspaceTab) {
        whereText = tab.params["where"].str
        sortDir = tab.params["sortDir"].str == "desc" ? "desc" : "asc"
        limit = tab.params["limit"].int ?? 500
        super.init(tab: tab)
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 自测用：不取数的键视图（之后用 show 显示构造的数据）
    static func preview(tab: WorkspaceTab, conn: Conn) -> RedisKeyTab {
        let t = RedisKeyTab(tab: tab)
        t.offline = true
        t.fixedConn = conn
        return t
    }

    override var conn: Conn? { fixedConn ?? super.conn }

    private var db: String { tab.params["database"].str.isEmpty ? "0" : tab.params["database"].str }
    private var key: String { tab.params["table"].str }

    // MARK: 派生状态

    private var kind: String { RedisKit.kind(info["type"].str) }
    private var isCollection: Bool { RedisKit.collections.contains(kind) }
    private var editable: Bool { result["editable"]["ok"].boolValue && (conn?.canWrite ?? false) }
    private var supportsWhere: Bool { ["hash", "set", "zset"].contains(kind) }
    private var trimmedWhere: String { whereText.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var supportsOrder: Bool { kind == "stream" || (kind == "zset" && trimmedWhere.isEmpty) }
    private var gridEditable: Bool { editable && ["hash", "list", "set", "zset"].contains(kind) }
    private var keyCols: [String] { result["editable"]["key"].stringArray }
    private var cursorPaging: Bool { !cursor.isEmpty || !result["cursor"].str.isEmpty }
    private var rowOffset: Int { cursorPaging ? rowBase : offset }
    private var orderBy: String {
        if kind == "stream" { return "id:" + sortDir }
        if kind == "zset" && trimmedWhere.isEmpty { return "score:" + sortDir }
        return ""
    }

    // MARK: 界面

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        // 键信息条
        keyLabel.lineBreakMode = .byTruncatingMiddle
        keyLabel.isSelectable = true
        keyLabel.setContentCompressionResistancePriority(.init(200), for: .horizontal)
        let copy = IconButton(icon: "copy", tooltip: tr("explorer.copyName"), size: 14) { [weak self] in
            guard let self else { return }
            Clipboard.copy(self.key)
            Toast.show(tr("common.copied"), in: self.view.window)
        }
        ttlPill.handler = { [weak self] in self?.editTTL() }
        facts.setContentCompressionResistancePriority(.init(150), for: .horizontal)
        infoGroup.orientation = .horizontal
        infoGroup.spacing = 10
        for v in [Self.toolbarSeparator(), ttlPill, facts] { infoGroup.addArrangedSubview(v) }
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.load(keep: true) }
        let rename = IconButton(icon: "edit", tooltip: tr("redis.key.rename")) { [weak self] in self?.renameKey() }
        let delete = IconButton(icon: "trash", tooltip: tr("redis.key.delete")) { [weak self] in self?.deleteKey() }
        writeTools.orientation = .horizontal
        writeTools.spacing = 2
        for v in [rename, delete] { writeTools.addArrangedSubview(v) }
        let export = IconButton(icon: "download", tooltip: tr("table.export")) { [weak self] in self?.exportKey() }
        importBtn.handler = { [weak self] in self?.importKey() }
        let console = IconButton(icon: "terminal", tooltip: tr("table.openConsole")) { [weak self] in self?.openConsole() }
        head.stack.edgeInsets = NSEdgeInsets(top: 0, left: 12, bottom: 0, right: 8)
        head.stack.spacing = 6
        head.add(typeBadge, keyLabel, copy, infoGroup)
        head.flexible()
        head.add(spin, prodBadge, readOnlyBadge, refresh, writeTools)
        head.separator()
        head.add(export, importBtn, console)

        stringEditor.onSave = { [weak self] v, old in self?.saveString(v, old) }
        stringEditor.onDirty = { [weak self] d in self?.editorDirty = d; self?.updateUI() }
        stringEditor.loadFull = { [weak self] in try await self?.loadCell("value", [:]) ?? .null }
        jsonEditor.onSave = { [weak self] doc, old in self?.saveJSON(doc, old) }
        jsonEditor.onDirty = { [weak self] d in self?.editorDirty = d; self?.updateUI() }
        jsonEditor.loadFull = { [weak self] in try await self?.loadCell("json", [:]) ?? .null }

        let v = vstack([head, body], spacing: 0)
        for x in [head, body] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        body.setContentCompressionResistancePriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        updateHead()
        if offline { return }
        Task {
            guard await ensureConn() != nil else { return }
            prodBadge.isHidden = !(conn?.isProd ?? false)
            load(force: true)
        }
    }

    override var preferredFirstResponder: NSView? {
        switch kind {
        case "string": return stringEditor.editor.textView
        case "json": return jsonEditor.tree.outline
        default: return isCollection ? grid.canvas : nil
        }
    }

    /// 工具栏里的竖分隔线（同 ToolbarView.separator，可放进别的栈）
    private static func toolbarSeparator() -> NSView {
        let line = vline()
        line.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        let wrap = NSView()
        wrap.translatesAutoresizingMaskIntoConstraints = false
        wrap.widthAnchor.constraint(equalToConstant: 9).isActive = true
        wrap.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        wrap.addSubview(line)
        line.centerXAnchor.constraint(equalTo: wrap.centerXAnchor).isActive = true
        line.centerYAnchor.constraint(equalTo: wrap.centerYAnchor).isActive = true
        return wrap
    }

    /// 集合类型：子工具栏 + 表格（stream 右侧消费组）+ 状态栏
    private func buildCollection() -> NSView {
        builtCollection = true
        let addRow = IconButton(icon: "row-add", tooltip: tr("grid.addRow")) { [weak self] in self?.grid.addRow() }
        let delRows = IconButton(icon: "row-remove", tooltip: tr("grid.deleteRows")) { [weak self] in self?.grid.deleteSelectedRows() }
        revertBtn.handler = { [weak self] in self?.grid.revertAll() }
        previewBtn.handler = { [weak self] in self?.submitGrid(dry: true) }
        submitBtn.controlSize = .small
        submitBtn.image = Icons.image("check", size: 12)
        submitBtn.imagePosition = .imageLeading
        submitBtn.handler = { [weak self] in self?.submitGrid(dry: false) }
        editTools.orientation = .horizontal
        editTools.spacing = 2
        for v in [addRow, delRows, revertBtn, previewBtn, submitBtn] { editTools.addArrangedSubview(v) }
        listTools.orientation = .horizontal
        listTools.spacing = 2
        for v in [Self.toolbarSeparator(),
                  RedisGhostButton(tr("redis.table.pushHead"), icon: "arrow-up") { [weak self] in self?.push(head: true) },
                  RedisGhostButton(tr("redis.table.pushTail"), icon: "arrow-down") { [weak self] in self?.push(head: false) }] {
            listTools.addArrangedSubview(v)
        }
        streamTools.orientation = .horizontal
        streamTools.spacing = 2
        for v in [RedisGhostButton(tr("redis.table.addEntry"), icon: "plus") { [weak self] in self?.addEntry() },
                  RedisGhostButton(tr("redis.table.deleteEntries"), icon: "trash") { [weak self] in self?.deleteEntries() }] {
            streamTools.addArrangedSubview(v)
        }
        // 字段 / 成员模式：回车筛选
        filterField.isBordered = false
        filterField.drawsBackground = false
        filterField.focusRingType = .none
        filterField.font = Theme.mono(12)
        filterField.placeholderString = tr("redis.table.filterPh")
        filterField.cell?.isScrollable = true
        filterField.cell?.wraps = false
        filterField.target = self
        filterField.action = #selector(filterSubmitted)
        filterField.setContentHuggingPriority(.init(1), for: .horizontal)
        filterBox.borderColor = .separatorColor
        filterBox.cornerRadius = 5
        let sepLine = vline()
        sepLine.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        filterBox.pin(hstack([filterKw, sepLine, filterField, InfoButton(tr("redis.table.filterHelp"))], spacing: 6), insets: NSEdgeInsets(top: 0, left: 8, bottom: 0, right: 2))
        filterBox.translatesAutoresizingMaskIntoConstraints = false
        filterBox.heightAnchor.constraint(equalToConstant: Theme.s(24)).isActive = true
        filterBox.widthAnchor.constraint(greaterThanOrEqualToConstant: Theme.s(220)).isActive = true
        filterBox.setContentHuggingPriority(.init(1), for: .horizontal)
        order.onChange = { [weak self] i in self?.setOrder(i == 1 ? "desc" : "asc") }
        groupsBtn.handler = { [weak self] in
            guard let self else { return }
            self.showGroups.toggle()
            self.updateUI()
        }
        let gap = NSView()
        gap.widthAnchor.constraint(equalToConstant: 6).isActive = true
        sub.stack.edgeInsets = NSEdgeInsets(top: 0, left: 6, bottom: 0, right: 8)
        sub.stack.spacing = 4
        sub.add(editTools, listTools, streamTools, gap, filterBox, filterSpacer, order, groupsBtn)

        grid.onChanged = { [weak self] n in self?.changes = n; self?.updateUI() }
        grid.onSubmit = { [weak self] in self?.submitGrid(dry: false) }
        grid.loadFull = { [weak self] r, c in try await self?.loadFull(r, c) ?? .null }
        groupsView.onCreate = { [weak self] in self?.createGroup() }
        groupsView.onDestroy = { [weak self] name in self?.destroyGroup(name) }
        let gridWrap = hstack([grid, groupsView], spacing: 0, align: .top)
        for x in [grid, groupsView] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.heightAnchor.constraint(equalTo: gridWrap.heightAnchor).isActive = true }
        grid.setContentHuggingPriority(.init(1), for: .horizontal)

        for n in [100, 500, 1000, 5000] {
            pageSize.addItem(withTitle: String(n))
            pageSize.lastItem?.tag = n
        }
        pageSize.controlSize = .small
        pageSize.font = Theme.smallFont
        pageSize.toolTip = tr("redis.table.pageSize")
        pageSize.selectItem(withTag: limit)
        if pageSize.selectedItem == nil { pageSize.selectItem(withTag: 500) }
        pageSize.target = self
        pageSize.action = #selector(pageSizeChanged)
        prevBtn.handler = { [weak self] in self?.page(-1) }
        nextBtn.handler = { [weak self] in self?.page(1) }
        status.color = .windowBackgroundColor
        status.borderEdges = .minY
        status.stack.edgeInsets = NSEdgeInsets(top: 0, left: 12, bottom: 0, right: 6)
        status.stack.spacing = 6
        status.add(rangeLabel, durLabel, pendingLabel)
        status.flexible()
        status.add(pageSize, prevBtn, nextBtn)

        let v = vstack([sub, gridWrap, status], spacing: 0)
        for x in [sub, gridWrap, status] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        gridWrap.setContentHuggingPriority(.init(1), for: .vertical)
        gridWrap.setContentCompressionResistancePriority(.init(1), for: .vertical)
        return v
    }

    // MARK: 显示

    /// 显示一次取数的结果（/data/query 的 result 与 key_info）。自测直接调用它。
    func show(result r: JSON, info i: JSON) {
        _ = view
        result = r
        info = i
        gone = false
        loadError = ""
        editorDirty = false
        render()
    }

    private func render() {
        updateHead()
        body.removeAllSubviews()
        if !loadError.isEmpty {
            body.pin(RedisViews.errorBox(loadError))
            updateUI()
            return
        }
        if gone {
            let b = Button(title: tr("common.refresh")) { [weak self] in self?.load(force: true) }
            body.pin(RedisViews.state(icon: "key", text: tr("redis.key.gone"), button: b))
            updateUI()
            return
        }
        guard !result.isNull, !info.isNull else { return }
        switch kind {
        case "string":
            stringEditor.editable = editable
            stringEditor.set(result["rows"][0][0])
            body.pin(stringEditor)
        case "json":
            jsonEditor.editable = editable
            jsonEditor.set(result["rows"][0][0])
            body.pin(jsonEditor)
        case _ where isCollection:
            let v = collectionView
            grid.language = "redis"
            grid.tableName = key
            grid.dbName = db
            grid.editable = gridEditable
            grid.keyCols = keyCols
            grid.readonlyCols = kind == "list" ? ["index"] : []
            grid.rowOffset = rowOffset
            grid.setData(columns: result["columns"].arrayValue.map(ResultColumn.init), rows: result["rows"].arrayValue.map { $0.arrayValue })
            groupsView.set(info["extra"]["groups"].arrayValue, editable: editable)
            filterField.stringValue = whereText
            filterKw.stringValue = kind == "hash" ? tr("redis.table.filterField") : tr("redis.table.filterMember")
            order.items = kind == "stream" ? [tr("redis.table.idAsc"), tr("redis.table.idDesc")] : [tr("redis.table.scoreAsc"), tr("redis.table.scoreDesc")]
            order.selected = sortDir == "desc" ? 1 : 0
            body.pin(v)
        default:
            let b = Button(title: tr("table.openConsole")) { [weak self] in self?.openConsole() }
            b.image = Icons.image("terminal", size: 13)
            b.imagePosition = .imageLeading
            body.pin(RedisViews.state(icon: "key", text: tr("redis.key.otherType", ["type": info["type"].str]), button: b))
        }
        updateUI()
    }

    private func updateHead() {
        let hasInfo = !info.isNull
        typeBadge.isHidden = !hasInfo
        typeBadge.text = hasInfo ? RedisKit.typeLabel(info["type"].str) : ""
        keyLabel.stringValue = key
        keyLabel.toolTip = key
        infoGroup.isHidden = !hasInfo
        if hasInfo {
            ttlPill.text = RedisKit.ttlText(info["ttl"].int ?? -1)
            ttlPill.isEnabled = editable
            ttlPill.toolTip = editable ? tr("redis.key.setTtl") : nil
            let a = NSMutableAttributedString()
            func fact(_ label: String, _ value: String) {
                if a.length > 0 { a.append(NSAttributedString(string: "    ")) }
                a.append(NSAttributedString(string: label + " ", attributes: [.font: Theme.font(12), .foregroundColor: NSColor.tertiaryLabelColor]))
                a.append(NSAttributedString(string: value, attributes: [.font: NSFont.monospacedDigitSystemFont(ofSize: Theme.s(12), weight: .regular), .foregroundColor: NSColor.labelColor]))
            }
            if !info["encoding"].str.isEmpty { fact(tr("redis.key.encoding"), info["encoding"].str) }
            if let m = info["memory"].double, m > 0 { fact(tr("redis.key.memory"), Format.bytes(m)) }
            fact(tr("redis.key.length"), Format.count(info["length"].intValue))
            facts.attributedStringValue = a
        }
        prodBadge.isHidden = !(conn?.isProd ?? false)
        readOnlyBadge.isHidden = result.isNull || editable
        readOnlyBadge.toolTip = result["editable"]["reason"].string
        writeTools.isHidden = !editable
        importBtn.isHidden = !(editable && isCollection)
    }

    private func updateUI() {
        guard isViewLoaded else { return }
        updateHead()
        if isCollection {
            editTools.isHidden = !gridEditable
            revertBtn.isEnabled = changes > 0
            previewBtn.isEnabled = changes > 0
            submitBtn.title = changes > 0 ? tr("table.submit") + " \(changes)" : tr("table.submit")
            submitBtn.isEnabled = changes > 0 && !submitting
            submitBtn.keyEquivalent = changes > 0 ? "\r" : ""
            listTools.isHidden = !(kind == "list" && editable)
            streamTools.isHidden = !(kind == "stream" && editable)
            filterBox.isHidden = !supportsWhere
            filterSpacer.isHidden = supportsWhere
            order.isHidden = !supportsOrder
            groupsBtn.isHidden = kind != "stream"
            groupsBtn.isOn = showGroups
            groupsView.isHidden = !(kind == "stream" && showGroups)
            let n = result["rows"].arrayValue.count
            rangeLabel.stringValue = (n == 0 ? "0" : "\(rowOffset + 1)–\(rowOffset + n)") + (result["has_more"].boolValue ? "+" : "") + " " + tr("table.rows")
            durLabel.stringValue = result.isNull ? "" : "· " + Format.ms(result["duration_ms"].intValue)
            pendingLabel.stringValue = changes > 0 ? "· " + tr("table.pending", n: changes) : ""
            prevBtn.isEnabled = cursorPaging ? !cursorStack.isEmpty : offset > 0
            nextBtn.isEnabled = result["has_more"].boolValue
        }
        stringEditor.saving = submitting
        jsonEditor.saving = submitting
        tab.dirty = changes > 0 || editorDirty
    }

    private func setLoading(_ on: Bool) {
        loading = on
        if on { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
    }

    // MARK: 取数

    /// 重新加载；keep 保留当前页；有没提交的修改时先确认（force 跳过）
    func load(keep: Bool = false, force: Bool = false) {
        Task { await doLoad(keep: keep, force: force) }
    }

    private func confirmDiscard() async -> Bool {
        if changes <= 0 && !editorDirty { return true }
        return await Dialogs.confirm(tr("table.discardTitle"), message: tr("table.discardHint", n: max(changes, 1)), ok: tr("table.discard"), danger: true, in: view.window)
    }

    private func doLoad(keep: Bool, force: Bool) async {
        guard !offline, let c = conn, !key.isEmpty else { return }
        if !force, !(await confirmDiscard()) { return }
        if builtCollection && supportsWhere { whereText = filterField.stringValue }
        if !keep {
            offset = 0
            cursor = ""
            cursorStack = []
            baseStack = []
            rowBase = 0
        }
        loadSeq += 1
        let seq = loadSeq
        setLoading(true)
        setParam("where", JSON(whereText))
        setParam("sortDir", JSON(sortDir))
        setParam("limit", JSON(limit))
        var body: JSON = ["db": JSON(db), "table": JSON(key), "limit": JSON(limit), "offset": JSON(offset)]
        // 第一次加载还不知道类型：按类型才有的过滤与排序拿到类型后再带
        if !info.isNull {
            if supportsWhere && !trimmedWhere.isEmpty { body["where"] = JSON(trimmedWhere) }
            if !orderBy.isEmpty { body["order_by"] = JSON(orderBy) }
        }
        if !cursor.isEmpty { body["cursor"] = JSON(cursor) }
        do {
            let r = try await API.post(tab.server, "/connections/\(c.id)/data/query", body)
            guard seq == loadSeq else { return }
            let first = info.isNull
            changes = 0
            show(result: r["result"], info: r["key_info"])
            // 恢复的标签带着过滤或倒序：知道类型以后按它重新取
            if first, !info.isNull, (supportsWhere && !trimmedWhere.isEmpty) || orderBy.hasSuffix(":desc") {
                await doLoad(keep: false, force: true)
                return
            }
        } catch let e as CoreError where e.status == 404 || e.code == "not_found" {
            guard seq == loadSeq else { return }
            gone = true
            result = .null
            render()
        } catch {
            guard seq == loadSeq else { return }
            loadError = errorText(error)
            render()
        }
        guard seq == loadSeq else { return }
        setLoading(false)
        loadedContinuations.forEach { $0.resume() }
        loadedContinuations.removeAll()
    }

    /// 等当前这次加载完成（智能体工具用，同 TableTab.waitLoaded）
    func waitLoaded() async {
        if offline || (!loading && (!result.isNull || gone || !loadError.isEmpty)) { return }
        await withCheckedContinuation { c in loadedContinuations.append(c) }
    }

    private func page(_ dir: Int) {
        Task {
            guard await confirmDiscard() else { return }
            if dir > 0 {
                if !result["cursor"].str.isEmpty {
                    cursorStack.append(cursor)
                    baseStack.append(rowBase)
                    rowBase += result["rows"].arrayValue.count
                    cursor = result["cursor"].str
                } else {
                    offset += limit
                }
            } else if !cursorStack.isEmpty {
                cursor = cursorStack.removeLast()
                rowBase = baseStack.popLast() ?? 0
            } else {
                offset = max(0, offset - limit)
            }
            await doLoad(keep: true, force: true)
        }
    }

    @objc private func pageSizeChanged() {
        limit = pageSize.selectedTag()
        load()
    }

    @objc private func filterSubmitted() {
        whereText = filterField.stringValue
        load()
    }

    private func setOrder(_ dir: String) {
        Task {
            guard await confirmDiscard() else {
                order.selected = sortDir == "desc" ? 1 : 0
                return
            }
            sortDir = dir
            await doLoad(keep: false, force: true)
        }
    }

    private func loadCell(_ column: String, _ k: JSON) async throws -> JSON {
        guard let c = conn else { return .null }
        return try await API.post(tab.server, "/connections/\(c.id)/data/cell", ["db": JSON(db), "table": JSON(key), "column": JSON(column), "key": k])["value"]
    }

    private func loadFull(_ r: Int, _ c: Int) async throws -> JSON {
        var k = JSONObject()
        for kc in keyCols {
            if let i = grid.model.columns.firstIndex(where: { $0.fieldName == kc }) { k[kc] = grid.model.original(r, i) }
        }
        return try await loadCell(grid.model.columns[c].fieldName, .object(k))
    }

    // MARK: 提交

    /// 提交一组修改；dry 只取将执行的命令。成功返回 true（并重新加载当前页）
    @discardableResult
    private func apply(_ list: [JSON], dry: Bool = false, reload: Bool = true) async -> Bool {
        guard let c = conn, !list.isEmpty else { return false }
        submitting = true
        updateUI()
        defer {
            submitting = false
            updateUI()
        }
        do {
            let r = try await API.post(tab.server, "/connections/\(c.id)/data/apply", ["db": JSON(db), "table": JSON(key), "changes": .array(list), "dry_run": JSON(dry)])
            let atomic = r["atomic"].bool ?? true
            if dry {
                showPreview(r["statements"].stringArray, atomic: atomic)
                return true
            }
            if let f = r["failed_at"].int, f >= 0 {
                let applied = r["applied"].intValue
                if !atomic && applied > 0 {
                    Toast.show(tr("table.applyFailedPartial", ["n": String(f + 1), "applied": String(applied), "err": r["error"].str]), kind: "error", in: view.window)
                    await doLoad(keep: true, force: true)
                } else {
                    Toast.show(tr(atomic ? "table.applyFailed" : "table.applyFailedNone", ["n": String(f + 1), "err": r["error"].str]), kind: "error", in: view.window)
                }
                return false
            }
            Toast.success(tr("table.applied", n: r["applied"].intValue), in: view.window)
            if reload { await doLoad(keep: true, force: true) }
            return true
        } catch {
            Toast.error(error, in: view.window)
            return false
        }
    }

    private func prodOK(_ n: Int) async -> Bool {
        guard let c = conn, c.isProd else { return true }
        return await Dialogs.confirm(tr("table.prodTitle"), message: tr("table.prodHint", ["n": String(n), "name": c.name]), ok: tr("table.submit"), danger: true, in: view.window)
    }

    private func submitGrid(dry: Bool) {
        guard grid.changeCount > 0 else { return }
        Task {
            if !dry, !(await prodOK(grid.changeCount)) { return }
            do {
                let b = try await GridSubmit.changeset(grid: grid, db: db, table: key, key: keyCols)
                let list = RedisKit.prepareChanges(kind, b["changes"].arrayValue, columns: grid.model.columns, rows: grid.model.rows)
                await apply(list, dry: dry)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    /// 字符串保存：带上原值让服务端核对
    private func saveString(_ v: JSON, _ old: JSON?) {
        Task {
            guard await prodOK(1) else { return }
            var ch: JSON = ["op": "update", "key": .object(JSONObject()), "set": ["value": v]]
            if let old { ch["old"] = ["value": old] }
            await apply([ch])
        }
    }

    private func saveJSON(_ doc: JSON, _ old: JSON?) {
        Task {
            guard await prodOK(1) else { return }
            var ch: JSON = ["op": "update", "key": .object(JSONObject()), "set": ["json": ["$json": doc]]]
            if let old, old.object?["$json"] != nil { ch["old"] = ["json": old] }
            await apply([ch])
        }
    }

    @objc func lemiSave(_ sender: Any?) {
        switch kind {
        case "string": stringEditor.save()
        case "json": jsonEditor.save()
        default: submitGrid(dry: false)
        }
    }

    @objc func refreshTab(_ sender: Any?) { load(keep: true) }

    // MARK: 键操作

    private func editTTL() {
        guard editable else { return }
        let ttl = info["ttl"].int ?? -1
        let f = RedisViews.monoField(ttl > 0 ? String(ttl) : "", placeholder: "3600", width: 180)
        let content = hstack([NSTextField.label(tr("redis.key.ttlSeconds") + "：", font: Theme.font), f, spacer()], spacing: 8)
        let sheet = RedisSheet(title: tr("redis.key.setTtl"), content: content)
        let persist = RedisGhostButton(tr("redis.key.persist"), icon: "clock") { [weak self, weak sheet] in
            Task { if await self?.setTTL(-1, sheet) == true { sheet?.dismiss() } }
        }
        let ok = Button(title: tr("common.apply"), primary: true) { [weak self, weak sheet, weak f] in
            guard let self, let sheet, let f else { return }
            guard let v = Double(f.stringValue.trimmingCharacters(in: .whitespaces)) else { sheet.msg.show(tr("redis.key.badTtl")); return }
            Task { if await self.setTTL(v, sheet) { sheet.dismiss() } }
        }
        sheet.buttons(left: [persist], right: [sheet.cancelButton(), ok])
        sheet.focus = f
        sheet.present(on: view.window, size: NSSize(width: 440, height: 140))
    }

    private func setTTL(_ sec: Double, _ sheet: RedisSheet?) async -> Bool {
        guard sec.isFinite, sec != 0, sec > 0 || sec == -1 else {
            sheet?.msg.show(tr("redis.key.badTtl"))
            return false
        }
        return await apply([sec < 0 ? ["op": "persist"] : ["op": "expire", "args": ["ttl": JSON(Int(sec))]]])
    }

    private func renameKey() {
        let f = RedisViews.monoField(key)
        let content = hstack([NSTextField.label(tr("redis.key.newName") + "：", font: Theme.font), f], spacing: 8)
        f.setContentHuggingPriority(.init(1), for: .horizontal)
        let sheet = RedisSheet(title: tr("redis.key.renameTitle"), content: content)
        let ok = Button(title: tr("redis.key.rename"), primary: true) { [weak self, weak sheet, weak f] in
            guard let self, let sheet, let f else { return }
            let name = f.stringValue
            Task { if await self.doRename(name) { sheet.dismiss() } }
        }
        sheet.buttons(right: [sheet.cancelButton(), ok])
        sheet.focus = f
        sheet.present(on: view.window, size: NSSize(width: 520, height: 140))
    }

    private func doRename(_ name: String) async -> Bool {
        guard let c = conn else { return false }
        guard !name.isEmpty, name != key else { return true }
        guard await prodOK(1) else { return false }
        guard await apply([["op": "rename", "args": ["new_name": JSON(name)]]], reload: false) else { return false }
        // 标签跟着新键名：参数、标题、去重键
        setParam("table", JSON(name))
        tab.title = name
        tab.key = "table:\(tab.server):\(c.id)::\(db):\(name)"
        Sidebar.refresh(server: tab.server, connection: c.id, db: db)
        await doLoad(keep: false, force: true)
        return true
    }

    private func deleteKey() {
        guard let c = conn else { return }
        let name = key
        Task {
            guard let typed = await Dialogs.prompt(tr("redis.key.deleteTitle", ["name": name]), message: tr("redis.key.deleteHint") + "\n\n" + tr("redis.key.typeToConfirm"),
                                                   ok: tr("redis.key.delete"), expected: name, danger: true, in: view.window), typed == name else { return }
            if c.isProd {
                guard await Dialogs.confirm(tr("dataio.prodDangerTitle"), message: tr("explorer.actProdHint", ["conn": c.name]), ok: tr("common.confirm"), danger: true, in: view.window) else { return }
            }
            do {
                let r = try await API.post(tab.server, "/connections/\(c.id)/actions", ["action": "drop", "db": JSON(db), "table": JSON(name), "execute": true])
                if let f = r["failed_at"].int, f >= 0 {
                    Toast.show(r["error"].str.isEmpty ? tr("redis.key.deleteFailed") : r["error"].str, kind: "error", in: view.window)
                    return
                }
                Toast.success(tr("redis.key.deleted", ["name": name]), in: view.window)
                Sidebar.refresh(server: tab.server, connection: c.id, db: db)
                await TabManager.shared.close(tab.id, force: true)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func exportKey() {
        guard let c = conn else { return }
        ExportDialog.present(on: view.window, server: tab.server, conn: c, db: db, table: key, where_: nil, orderBy: nil, sql: nil)
    }

    private func importKey() {
        guard let c = conn else { return }
        ImportDialog.present(on: view.window, server: tab.server, conn: c, db: db, table: key) { [weak self] in self?.load(force: true) }
    }

    private func openConsole() {
        guard let c = conn else { return }
        Open.console(tab.server, tab.workspace, c, db: db, sql: RedisKit.readCommand(kind, key))
    }

    // MARK: 列表、Stream

    private func push(head: Bool) {
        let (scroll, tv) = RedisViews.textArea(height: 120)
        let content = vstack([NSTextField.label(tr("redis.table.element"), font: Theme.font), scroll], spacing: 6)
        scroll.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        let sheet = RedisSheet(title: head ? tr("redis.table.pushHead") : tr("redis.table.pushTail"), content: content)
        let ok = Button(title: tr("common.confirm"), primary: true) { [weak self, weak sheet, weak tv] in
            guard let self, let sheet, let tv else { return }
            let value = tv.string
            Task { if await self.apply([["op": JSON(head ? "lpush" : "rpush"), "args": ["value": JSON(value)]]]) { sheet.dismiss() } }
        }
        sheet.buttons(right: [sheet.cancelButton(), ok])
        sheet.focus = tv
        sheet.present(on: view.window, size: NSSize(width: 520, height: 250))
    }

    private func addEntry() {
        let idField = RedisViews.monoField("*", placeholder: tr("redis.table.entryIdPh"), width: 240)
        let pairs = RedisPairsEditor(placeholders: (tr("redis.table.field"), tr("redis.table.value")), addTitle: tr("redis.table.addField"))
        let idRow = hstack([NSTextField.label(tr("redis.table.entryId") + "：", font: Theme.font), idField], spacing: 8)
        let content = vstack([idRow, pairs], spacing: 12)
        pairs.translatesAutoresizingMaskIntoConstraints = false
        pairs.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        let sheet = RedisSheet(title: tr("redis.table.addEntry"), content: content)
        let ok = Button(title: tr("redis.table.addEntry"), primary: true) { [weak self, weak sheet, weak idField, weak pairs] in
            guard let self, let sheet, let idField, let pairs else { return }
            var fields = JSONObject()
            for (a, b) in pairs.pairs where !(a.isEmpty && b.isEmpty) {
                guard !a.isEmpty else { sheet.msg.show(tr("redis.newKey.needField")); return }
                fields[a] = JSON(b)
            }
            guard !fields.isEmpty else { sheet.msg.show(tr("redis.newKey.needValue")); return }
            let id = idField.stringValue.trimmingCharacters(in: .whitespaces)
            Task { if await self.apply([["op": "xadd", "args": ["id": JSON(id.isEmpty ? "*" : id), "fields": .object(fields)]]]) { sheet.dismiss() } }
        }
        sheet.buttons(right: [sheet.cancelButton(), ok])
        sheet.present(on: view.window, size: NSSize(width: 580, height: 330))
    }

    private func deleteEntries() {
        guard let idc = grid.model.columns.firstIndex(where: { $0.fieldName == "id" }) else { return }
        let ids = grid.selectedRowList().filter { $0 < grid.model.n0 }.compactMap { grid.model.value($0, idc).string }
        guard !ids.isEmpty else { return }
        Task {
            let preview = ids.prefix(5).joined(separator: "\n") + (ids.count > 5 ? "\n…" : "")
            guard await Dialogs.confirm(tr("redis.table.deleteEntriesTitle", n: ids.count), message: preview, ok: tr("common.delete"), danger: true, in: view.window) else { return }
            guard await prodOK(ids.count) else { return }
            await apply(ids.map { ["op": "xdel", "args": ["id": JSON($0)]] })
        }
    }

    private func createGroup() {
        let name = RedisViews.monoField("", width: 260)
        let start = RedisViews.monoField("$", width: 160)
        let form = NSGridView(views: [
            [NSTextField.label(tr("redis.groups.name") + "：", font: Theme.font), name],
            [hstack([NSTextField.label(tr("redis.groups.startId") + "：", font: Theme.font), InfoButton(tr("redis.groups.startIdHelp"))], spacing: 2), start],
        ])
        form.rowSpacing = 10
        form.columnSpacing = 8
        form.column(at: 0).xPlacement = .trailing
        form.yPlacement = .center
        let sheet = RedisSheet(title: tr("redis.groups.create"), content: hstack([form, spacer()]))
        let ok = Button(title: tr("redis.groups.create"), primary: true) { [weak self, weak sheet, weak name, weak start] in
            guard let self, let sheet, let name, let start else { return }
            let g = name.stringValue.trimmingCharacters(in: .whitespaces)
            guard !g.isEmpty else { sheet.view.window?.makeFirstResponder(name); return }
            let id = start.stringValue.trimmingCharacters(in: .whitespaces)
            Task { if await self.apply([["op": "xgroup_create", "args": ["group": JSON(g), "id": JSON(id.isEmpty ? "$" : id)]]]) { sheet.dismiss() } }
        }
        sheet.buttons(right: [sheet.cancelButton(), ok])
        sheet.focus = name
        sheet.present(on: view.window, size: NSSize(width: 460, height: 180))
    }

    private func destroyGroup(_ name: String) {
        Task {
            guard await Dialogs.confirm(tr("redis.groups.destroyTitle", ["name": name]), message: tr("redis.groups.destroyHint"), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            await apply([["op": "xgroup_destroy", "args": ["group": JSON(name)]]])
        }
    }

    /// 将执行的命令（表格的「查看将执行的命令」）
    private func showPreview(_ statements: [String], atomic: Bool) {
        var views: [NSView] = []
        if !atomic && statements.count > 1 { views.append(RedisViews.noteLine(tr("table.nonAtomic"), width: 640)) }
        let cmds = RedisViews.commands(statements, height: 280)
        cmds.setContentHuggingPriority(.init(1), for: .vertical)
        views.append(cmds)
        let content = vstack(views, spacing: 10)
        cmds.widthAnchor.constraint(equalTo: content.widthAnchor).isActive = true
        let sheet = RedisSheet(title: tr("table.previewCmd"), content: content)
        let submit = Button(title: tr("table.submit"), primary: true) { [weak self, weak sheet] in
            sheet?.dismiss()
            self?.submitGrid(dry: false)
        }
        sheet.buttons(right: [sheet.cancelButton(tr("common.close")), submit])
        sheet.present(on: view.window, size: NSSize(width: 720, height: 420))
    }

    // MARK: 关闭与智能体

    override func confirmClose() async -> Bool {
        if changes > 0 || editorDirty {
            return await Dialogs.confirm(tr("client.close.pending_title", ["name": tab.title]), message: tr("table.pending", n: max(changes, 1)), ok: tr("shell.closeTab"), danger: true, in: view.window)
        }
        return true
    }

    override var pendingWork: String? { changes > 0 || editorDirty ? tr("table.pending", n: max(changes, 1)) + "（\(tab.title)）" : nil }

    override func readState(maxRows: Int) -> JSON {
        var s = super.readState(maxRows: maxRows)
        let cols = result["columns"].arrayValue.map { $0["name"].str }
        s["db"] = JSON(db)
        s["table"] = JSON(key)
        s["where"] = JSON(whereText)
        s["order_by"] = JSON(orderBy)
        s["offset"] = JSON(rowOffset)
        s["total_loaded"] = JSON(result["rows"].arrayValue.count)
        s["has_more"] = JSON(result["has_more"].boolValue)
        s["pending_changes"] = JSON(changes)
        s["columns"] = JSON(cols)
        s["model"] = "keyvalue"
        s["key_type"] = info["type"]
        s["ttl"] = info["ttl"]
        if isCollection { s["selection"] = WorkspaceTools.selection(grid.selectionSnapshot(maxRows: maxRows), offset: rowOffset, maxRows: maxRows) }
        s["visible_rows_sample"] = ["columns": JSON(cols),
                                    "rows": .array(result["rows"].arrayValue.prefix(maxRows).map { r in .array(r.arrayValue.map { JSON(WorkspaceTools.clip(CellText.plain($0, nullText: "NULL"))) }) })]
        if !loadError.isEmpty { s["error"] = JSON(loadError) } else if gone { s["error"] = JSON(tr("redis.key.gone")) }
        return s
    }

    /// 智能体修改当前视图：where 为字段 / 成员模式，order_by 含 desc 时倒序（同 TableTab.updateForAI）
    func updateForAI(where w: String?, orderBy o: String?, scrollToRow: Int?) async throws {
        if changes > 0 { throw CoreError(code: "pending", message: tr("table.pendingBlocked", n: changes)) }
        if let w {
            whereText = w
            filterField.stringValue = w
        }
        if let o { sortDir = o.range(of: "desc", options: .caseInsensitive) != nil ? "desc" : "asc" }
        if w != nil || o != nil { await doLoad(keep: false, force: true) } else { await waitLoaded() }
        if let r = scrollToRow, isCollection { grid.scrollToRow(r) }
    }

    var currentWhere: String { whereText }
    var currentOrder: String { orderBy }
}

extension RedisKeyTab: DataTab {}
