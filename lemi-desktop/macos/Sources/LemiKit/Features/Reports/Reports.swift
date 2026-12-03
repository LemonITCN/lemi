import AppKit

/// 报告（docs/desktop.md §9.3，网页版 modules/reports）：Markdown 正文 + 图表 / 查询结果 / 图的引用块（保存时存数据快照），
/// 阅读、编辑（左写右预览）、公开链接、导出单文件 HTML（核心 render.report_html）/ PDF（系统打印）/ Markdown。
enum Reports {
    /// 报告改了（保存、删除、分享）：列表与打开着的标签刷新。参数是报告 ID，空表示不确定是哪份
    static let changed = Signal<String>()

    static func register() {
        TabRegistry.register("report", icon: "report") { ReportTab(tab: $0) }
        ActivityRegistry.register(ActivityItem(id: "reports", icon: "report", label: "reports.title", order: 20, panel: { ReportsPanel() }))
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, id: String, title: String) -> WorkspaceTab {
        TabManager.shared.open(kind: "report", server: server, workspace: ws, connectionId: "", params: ["report_id": JSON(id)],
                               title: title.isEmpty ? id : title, key: "report:\(server):\(id)")
    }

    /// 侧栏面板与新建用的服务器与工作空间：对象树里当前选中的，没有就用本机的第一个空间。
    static func currentContext() -> (server: String, ws: String)? {
        if let c = Store.shared.context, Store.shared.server(c.server)?.isConnected == true { return c }
        if let l = Store.shared.local, let ws = l.workspaces.first { return (l.id, ws.id) }
        return nil
    }

    static func canWrite(_ server: String, _ ws: String) -> Bool {
        guard let s = Store.shared.server(server), let w = s.workspace(ws) else { return false }
        return w.atLeast("member", isInstanceAdmin: s.user["is_admin"].boolValue)
    }
}

// MARK: - 侧栏：报告列表

final class ReportsPanel: NSViewController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private let table = NSTableView()
    private let search = NSSearchField()
    private let wsLabel = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let empty = NSTextField.secondary("")
    private let addBtn = IconButton(icon: "plus", tooltip: tr("reports.new"))
    private var all: [JSON] = []
    private var shown: [JSON] = []
    private var ctx: (server: String, ws: String)?
    private var loadSeq = 0

    override func loadView() {
        let root = NSView()
        let title = NSTextField.label(tr("reports.title"), font: .systemFont(ofSize: Theme.s(11), weight: .semibold), color: .secondaryLabelColor)
        addBtn.handler = { [weak self] in self?.create() }
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.load() }
        let head = hstack([title, wsLabel, spacer(), addBtn, refresh], spacing: 4)
        search.placeholderString = tr("reports.filter")
        search.controlSize = .small
        search.font = Theme.smallFont
        search.delegate = self
        let col = NSTableColumn(identifier: .init("r"))
        col.resizingMask = .autoresizingMask
        table.addTableColumn(col)
        table.headerView = nil
        table.rowHeight = Theme.s(30)
        table.style = .sourceList
        table.rowSizeStyle = .custom
        table.dataSource = self
        table.delegate = self
        table.target = self
        table.action = #selector(clicked)
        table.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        table.setAccessibilityLabel(tr("reports.title"))
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        scroll.autohidesScrollers = true
        let v = vstack([padded(head, NSEdgeInsets(top: 6, left: 10, bottom: 0, right: 6)), padded(search, NSEdgeInsets(top: 2, left: 8, bottom: 4, right: 8)), scroll], spacing: 4)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        root.addSubview(empty)
        empty.translatesAutoresizingMaskIntoConstraints = false
        empty.centerXAnchor.constraint(equalTo: root.centerXAnchor).isActive = true
        empty.centerYAnchor.constraint(equalTo: root.centerYAnchor).isActive = true
        view = root
        Store.shared.contextChanged.on(self) { [weak self] in self?.contextMaybeChanged() }
        Store.shared.serversChanged.on(self) { [weak self] in self?.contextMaybeChanged() }
        Reports.changed.on(self) { [weak self] _ in self?.load() }
        TabManager.shared.activeChanged.on(self) { [weak self] in self?.table.reloadData() }
        load()
    }

    override func viewDidLayout() {
        super.viewDidLayout()
        table.sizeLastColumnToFit()
    }

    private func contextMaybeChanged() {
        let c = Reports.currentContext()
        if c?.server != ctx?.server || c?.ws != ctx?.ws { load() }
    }

    func load() {
        ctx = Reports.currentContext()
        loadSeq += 1
        let my = loadSeq
        guard let c = ctx else { all = []; filter(); return }
        let s = Store.shared.server(c.server)
        wsLabel.stringValue = [s?.isLocal == true ? "" : s?.name, s?.workspace(c.ws)?.name].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        addBtn.isHidden = !Reports.canWrite(c.server, c.ws)
        Task { @MainActor [weak self] in
            do {
                let r = try await API.get(c.server, "/workspaces/\(c.ws)/reports")
                guard let self, self.loadSeq == my else { return }
                self.all = r["reports"].arrayValue
            } catch {
                guard let self, self.loadSeq == my else { return }
                self.all = []
                Toast.error(error, in: self.view.window)
            }
            self?.filter()
        }
    }

    private func filter() {
        let q = search.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        shown = all.filter { q.isEmpty || $0["title"].str.lowercased().contains(q) }
        table.reloadData()
        empty.stringValue = tr("reports.empty")
        empty.isHidden = !shown.isEmpty
    }

    func controlTextDidChange(_ obj: Notification) { filter() }

    private func create() {
        guard let c = ctx else { return }
        Task {
            guard let title = await Dialogs.prompt(tr("reports.new"), placeholder: tr("reports.titleLabel"), ok: tr("common.create"), in: view.window),
                  !title.trimmingCharacters(in: .whitespaces).isEmpty else { return }
            do {
                let r = try await API.post(c.server, "/workspaces/\(c.ws)/reports", ["title": JSON(title), "body": ""])
                load()
                let tab = Reports.open(c.server, c.ws, id: r["report"]["id"].str, title: r["report"]["title"].str)
                // 新报告直接进入编辑
                (tab.controller as? ReportTab)?.editWhenLoaded = true
            } catch { Toast.error(error, in: view.window) }
        }
    }

    @objc private func clicked() {
        let r = table.clickedRow
        guard r >= 0, r < shown.count, let c = ctx else { return }
        Reports.open(c.server, c.ws, id: shown[r]["id"].str, title: shown[r]["title"].str)
    }

    func numberOfRows(in tableView: NSTableView) -> Int { shown.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let r = shown[row]
        let cell = (tableView.makeView(withIdentifier: .init("RC"), owner: nil) as? ReportRow) ?? ReportRow()
        cell.identifier = .init("RC")
        let active = TabManager.shared.active.map { $0.kind == "report" && $0.params["report_id"].str == r["id"].str } ?? false
        cell.set(title: r["title"].str, shared: r["shared"].boolValue || r["share"].isObject, time: Format.relative(r["updated_at"].double), active: active)
        return cell
    }
}

/// 报告列表的一行：图标、标题、公开标记、更新时间（手动排版，标题优先）。
private final class ReportRow: NSTableCellView {
    private let icon = NSImageView()
    private let name = NSTextField.label("", font: Theme.font)
    private let link = NSImageView()
    private let time = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)

    init() {
        super.init(frame: .zero)
        for v in [icon, name, link, time] as [NSView] { addSubview(v) }
        textField = name
        imageView = icon
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(title: String, shared: Bool, time t: String, active: Bool) {
        icon.image = Icons.image("report", size: Theme.s(15))
        icon.contentTintColor = active ? Palette.color("accent") : .secondaryLabelColor
        name.stringValue = title
        name.font = active ? Theme.boldFont : Theme.font
        link.image = shared ? Icons.image("link", size: Theme.s(12)) : nil
        link.contentTintColor = .tertiaryLabelColor
        link.isHidden = !shared
        time.stringValue = t
        toolTip = title
        needsLayout = true
    }

    override func layout() {
        super.layout()
        let h = bounds.height, s = Theme.s(15)
        icon.frame = NSRect(x: 2, y: floor((h - s) / 2), width: s, height: s)
        let ts = time.intrinsicContentSize
        var right = bounds.width - 6
        time.frame = time.frame(forAlignmentRect: NSRect(x: right - ceil(ts.width), y: floor((h - ts.height) / 2), width: ceil(ts.width), height: ts.height))
        right -= ceil(ts.width) + 6
        if !link.isHidden {
            let ls = Theme.s(12)
            right -= ls
            link.frame = NSRect(x: right, y: floor((h - ls) / 2), width: ls, height: ls)
            right -= 4
        }
        let ns = name.intrinsicContentSize
        let x = s + 9
        name.frame = name.frame(forAlignmentRect: NSRect(x: x, y: floor((h - ns.height) / 2), width: max(0, min(ceil(ns.width), right - x)), height: ns.height))
    }
}

// MARK: - 报告标签

final class ReportTab: TabController, NSSplitViewDelegate {
    private var report: JSON = .null
    private var editing = false
    var editWhenLoaded = false
    private let toolbar = ToolbarView(height: 34)
    private let body = NSView()
    private let titleLabel = NSTextField.label("", font: Theme.boldFont)
    private let sharedBadge = Badge(tr("reports.shared"), color: Palette.color("accent"))
    private let missingBadge = Badge("", color: Palette.color("warning"))
    private let titleField = NSTextField.input("", placeholder: tr("reports.titleLabel"))
    private let editor = CodeEditor(lineNumbers: false)
    private let readView = ReportDocView(showTitle: true)
    private let previewView = ReportDocView(showTitle: false)
    private let readScroll = NSScrollView()
    private let previewScroll = NSScrollView()
    private let split = NSSplitView()
    private let message = NSTextField.secondary("")
    private let previewDebounce = Debouncer(ms: 300)
    private var reportID: String { tab.params["report_id"].str }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        toolbar.color = .windowBackgroundColor
        for s in [readScroll, previewScroll] {
            s.hasVerticalScroller = true
            s.drawsBackground = false
            s.autohidesScrollers = true
        }
        readScroll.documentView = readView
        previewScroll.documentView = previewView
        readView.onHeightChange = { [weak self] in self?.fitDocs() }
        previewView.onHeightChange = { [weak self] in self?.fitDocs() }
        editor.language = ""
        editor.onChange = { [weak self] in self?.draftChanged() }
        split.isVertical = true
        split.dividerStyle = .thin
        split.delegate = self
        split.addArrangedSubview(editor)
        let pv = ColorView(color: .underPageBackgroundColor)
        pv.pin(previewScroll)
        split.addArrangedSubview(pv)
        titleField.font = Theme.boldFont
        titleField.target = self
        titleField.action = #selector(titleChanged)
        let v = vstack([toolbar, body], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        message.alignment = .center
        Reports.changed.on(self) { [weak self] id in
            guard let self, !self.editing, id.isEmpty || id == self.reportID else { return }
            self.load()
        }
        buildToolbar()
        showBody()
        load()
    }

    override func viewDidLayout() {
        super.viewDidLayout()
        fitDocs()
    }

    private func fitDocs() {
        for (s, d) in [(readScroll, readView), (previewScroll, previewView)] {
            let w = s.contentSize.width
            guard w > 0 else { continue }
            let h = max(s.contentSize.height, d.measure(width: w))
            if abs(d.frame.width - w) > 0.5 || abs(d.frame.height - h) > 0.5 { d.frame = NSRect(x: 0, y: 0, width: w, height: h) }
        }
    }

    private var context: MarkdownContext { MarkdownContext(server: tab.server, workspace: tab.workspace, snapshot: report["snapshot"].isObject ? report["snapshot"] : [:]) }
    private var canEdit: Bool { Reports.canWrite(tab.server, tab.workspace) }
    private var canManage: Bool {
        guard let s = serverInfo else { return false }
        let me = s.user["id"].str
        return (!me.isEmpty && report["created_by"].str == me) || (s.workspace(tab.workspace)?.atLeast("admin", isInstanceAdmin: s.user["is_admin"].boolValue) ?? false)
    }
    private var dirty: Bool { editing && (titleField.stringValue != report["title"].str || editor.string != report["body"].str) }

    // MARK: 工具栏

    private func buildToolbar() {
        toolbar.stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if editing {
            titleField.translatesAutoresizingMaskIntoConstraints = false
            titleField.widthAnchor.constraint(lessThanOrEqualToConstant: 520).isActive = true
            let w = titleField.widthAnchor.constraint(equalToConstant: 520)
            w.priority = .init(200)
            w.isActive = true
            let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.cancelEdit() }
            let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
            for b in [cancel, save] { b.controlSize = .small }
            toolbar.add(titleField)
            toolbar.flexible()
            toolbar.add(InfoButton(tr("reports.syntaxHint")), cancel, save)
            return
        }
        let icon = NSImageView(image: Icons.image("report", size: Theme.s(15)))
        icon.contentTintColor = .secondaryLabelColor
        titleLabel.stringValue = report["title"].str
        titleLabel.lineBreakMode = .byTruncatingTail
        titleLabel.setContentCompressionResistancePriority(.init(200), for: .horizontal)
        sharedBadge.isHidden = !report["share"].isObject
        let missing = report["snapshot"]["missing"].arrayValue.count
        missingBadge.text = tr("reports.missingN", n: missing)
        missingBadge.isHidden = missing == 0
        toolbar.add(icon, titleLabel, sharedBadge, missingBadge)
        toolbar.flexible()
        if canEdit && !report.isNull {
            let edit = Button(title: tr("common.edit")) { [weak self] in self?.startEdit() }
            edit.image = Icons.image("edit", size: Theme.s(13))
            edit.imagePosition = .imageLeading
            edit.controlSize = .small
            toolbar.add(edit)
        }
        if canManage {
            let share = Button(title: tr("reports.share")) { [weak self] in self?.share() }
            share.image = Icons.image("share", size: Theme.s(13))
            share.imagePosition = .imageLeading
            share.controlSize = .small
            toolbar.add(share)
        }
        if !report.isNull {
            let export = MenuButton(title: tr("reports.export"), icon: "download") { [weak self] in
                NSMenu(items: [
                    menuItem(tr("reports.exportHTML"), icon: "download") { self?.exportHTML() },
                    menuItem(tr("reports.exportPDF"), icon: "page") { self?.exportPDF() },
                    menuItem(tr("reports.exportMD"), icon: "markdown") { self?.exportMarkdown() },
                ])
            }
            export.controlSize = .small
            toolbar.add(export)
        }
        let more = IconButton(icon: "more", tooltip: tr("common.more"))
        more.handler = { [weak self, weak more] in
            guard let self, let more else { return }
            var items = [menuItem(tr("common.refresh"), icon: "refresh") { [weak self] in self?.load() }]
            if self.canManage {
                items.append(.separator())
                items.append(menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.remove() })
            }
            NSMenu(items: items).popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
        }
        toolbar.add(more)
    }

    private func showBody() {
        body.subviews.forEach { $0.removeFromSuperview() }
        if report.isNull {
            body.addSubview(message)
            message.translatesAutoresizingMaskIntoConstraints = false
            message.centerXAnchor.constraint(equalTo: body.centerXAnchor).isActive = true
            message.centerYAnchor.constraint(equalTo: body.centerYAnchor).isActive = true
            return
        }
        if editing {
            body.pin(split)
            DispatchQueue.main.async { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, self.split.bounds.width > 0 else { return }
                    self.split.setPosition(self.split.bounds.width / 2, ofDividerAt: 0)
                }
            }
        } else {
            body.pin(readScroll)
        }
        fitDocs()
    }

    // MARK: 加载、编辑、保存

    func load() {
        if report.isNull { message.stringValue = tr("common.loading") }
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let r = try await API.get(self.tab.server, "/reports/\(self.reportID)")
                self.report = r["report"]
                self.tab.title = self.report["title"].str
                self.render()
                if self.editWhenLoaded { self.editWhenLoaded = false; self.startEdit() }
            } catch {
                if self.report.isNull {
                    self.message.stringValue = errorText(error)
                    self.message.textColor = Palette.color("danger")
                    self.showBody()
                } else { Toast.error(error, in: self.view.window) }
            }
        }
    }

    private func render() {
        readView.set(title: report["title"].str, meta: tr("reports.updatedAt", ["t": Format.time(report["updated_at"].double)]),
                     body: report["body"].str, context: context)
        buildToolbar()
        showBody()
    }

    private func startEdit() {
        guard !report.isNull else { return }
        titleField.stringValue = report["title"].str
        editor.string = report["body"].str
        editing = true
        previewView.set(title: "", meta: "", body: editor.string, context: context)
        buildToolbar()
        showBody()
        view.window?.makeFirstResponder(editor.textView)
    }

    private func draftChanged() {
        tab.dirty = dirty
        previewDebounce.call { [weak self] in
            guard let self else { return }
            self.previewView.set(title: "", meta: "", body: self.editor.string, context: self.context)
        }
    }

    @objc private func titleChanged() { tab.dirty = dirty }

    private func cancelEdit() {
        Task {
            if dirty, !(await Dialogs.confirm(tr("reports.discardTitle"), message: tr("reports.discardConfirm"), ok: tr("reports.discard"), danger: true, in: view.window)) { return }
            editing = false
            tab.dirty = false
            buildToolbar()
            showBody()
        }
    }

    private func save() {
        Task {
            do {
                let r = try await API.put(tab.server, "/reports/\(reportID)", ["title": JSON(titleField.stringValue), "body": JSON(editor.string)])
                report = r["report"]
                tab.title = report["title"].str
                editing = false
                tab.dirty = false
                render()
                let warnings = r["warnings"].stringArray
                if warnings.isEmpty { Toast.success(tr("common.saved"), in: view.window) } else { Toast.show(warnings.joined(separator: "；"), in: view.window) }
                Reports.changed.emit("")
            } catch { Toast.error(error, in: view.window) }
        }
    }

    /// 文件 → 保存（⌘S）：编辑中就保存报告
    @objc func lemiSave(_ sender: Any?) { if editing { save() } }

    override func confirmClose() async -> Bool {
        guard dirty else { return true }
        return await Dialogs.confirm(tr("reports.discardTitle"), message: tr("reports.discardConfirm"), ok: tr("reports.discard"), danger: true, in: view.window)
    }

    override var pendingWork: String? { dirty ? tab.title : nil }

    override func readState(maxRows: Int) -> JSON {
        var s = super.readState(maxRows: maxRows)
        s["report_id"] = JSON(reportID)
        s["editing"] = JSON(editing)
        return s
    }

    // MARK: 分享、删除、导出

    private func share() {
        guard let w = view.window else { return }
        ReportShareSheet(server: tab.server, report: report) { [weak self] in self?.load(); Reports.changed.emit("") }
            .present(on: w, size: NSSize(width: 500, height: 300))
    }

    private func remove() {
        Task {
            guard await Dialogs.confirm(tr("reports.deleteTitle"), message: tr("reports.deleteConfirm", ["name": report["title"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do {
                _ = try await API.del(tab.server, "/reports/\(reportID)")
                Reports.changed.emit("")
                await TabManager.shared.close(tab.id, force: true)
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private var safeName: String {
        let bad = CharacterSet(charactersIn: "/\\:*?\"<>|")
        let n = report["title"].str.components(separatedBy: bad).joined(separator: "_").trimmingCharacters(in: .whitespaces)
        return n.isEmpty ? "report" : n
    }

    private func saveText(_ text: String, ext: String) {
        guard let w = view.window else { return }
        let p = NSSavePanel()
        p.nameFieldStringValue = safeName + "." + ext
        p.allow(extensions: [ext])
        p.beginSheetModal(for: w) { r in
            guard r == .OK, let url = p.url else { return }
            MainActor.assumeIsolated {
                _ = Task {
                    do { _ = try await Core.shared.call("file.write_text", ["path": JSON(url.path), "text": JSON(text)]) } catch { Toast.error(error, in: w) }
                }
            }
        }
    }

    /// 单文件 HTML：核心按快照把图表与图画成内嵌 SVG、结果表转成 HTML 表格（与网页版导出一致）
    private func exportHTML() {
        Task {
            do {
                let dark = view.effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
                let r = try await Core.shared.call("render.report_html", ["report": report, "theme": JSON(dark ? "dark" : "light"), "lang": JSON(L10n.lang)])
                saveText(r["html"].str, ext: "html")
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func exportMarkdown() {
        Task {
            do {
                let b = try await API.get(tab.server, "/reports/\(reportID)/export.md")
                saveText(b["$text"].string ?? b.str, ext: "md")
            } catch { Toast.error(error, in: view.window) }
        }
    }

    /// PDF：系统打印（打印面板里「存储为 PDF」），打印的是原生的阅读视图
    private func exportPDF() {
        guard let w = view.window else { return }
        let doc = ReportDocView(showTitle: true)
        doc.appearance = NSAppearance(named: .aqua)
        doc.set(title: report["title"].str, meta: tr("reports.updatedAt", ["t": Format.time(report["updated_at"].double)]),
                body: report["body"].str, context: context)
        let info = NSPrintInfo.shared.copy() as? NSPrintInfo ?? NSPrintInfo()
        info.horizontalPagination = .fit
        info.verticalPagination = .automatic
        info.isHorizontallyCentered = true
        info.isVerticallyCentered = false
        info.jobDisposition = .spool
        let width = info.paperSize.width - info.leftMargin - info.rightMargin
        // 引用块与图是异步出图的：先排一遍，等图画好再打印
        doc.frame = NSRect(x: 0, y: 0, width: width, height: doc.measure(width: width))
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: 900_000_000)
            doc.frame = NSRect(x: 0, y: 0, width: width, height: doc.measure(width: width))
            doc.layoutSubtreeIfNeeded()
            let op = NSPrintOperation(view: doc, printInfo: info)
            op.jobTitle = safeName
            op.showsPrintPanel = true
            op.runModal(for: w, delegate: nil, didRun: nil, contextInfo: nil)
        }
    }

    func splitView(_ splitView: NSSplitView, constrainMinCoordinate p: CGFloat, ofSubviewAt i: Int) -> CGFloat { 240 }
    func splitView(_ splitView: NSSplitView, constrainMaxCoordinate p: CGFloat, ofSubviewAt i: Int) -> CGFloat { splitView.bounds.width - 240 }
    func splitViewDidResizeSubviews(_ notification: Notification) { fitDocs() }
}

/// 报告正文视图：居中的文档（最宽 860），标题、更新时间、Markdown 正文（引用块用快照）。阅读、预览、打印共用。
final class ReportDocView: FlippedView {
    private let showTitle: Bool
    private let title = NSTextField.label("", font: .systemFont(ofSize: 26, weight: .bold))
    private let meta = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let empty = NSTextField.secondary(tr("reports.emptyBody"))
    private var md = MarkdownView()
    var onHeightChange: (() -> Void)?

    init(showTitle: Bool) {
        self.showTitle = showTitle
        super.init(frame: .zero)
        title.maximumNumberOfLines = 0
        title.lineBreakMode = .byWordWrapping
        for v in [title, meta, empty, md] as [NSView] { addSubview(v) }
        title.isHidden = !showTitle
        meta.isHidden = !showTitle
        md.onHeightChange = { [weak self] in self?.needsLayout = true; self?.onHeightChange?() }
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(title t: String, meta m: String, body: String, context: MarkdownContext) {
        title.stringValue = t
        meta.stringValue = m
        if md.context?.snapshot != context.snapshot {
            // 快照变了（重新保存过）：换一个视图，引用块按新快照重画
            md.removeFromSuperview()
            md = MarkdownView(context: context)
            md.onHeightChange = { [weak self] in self?.needsLayout = true; self?.onHeightChange?() }
            addSubview(md)
        } else {
            md.context = context
        }
        let trimmed = body.trimmingCharacters(in: .whitespacesAndNewlines)
        empty.isHidden = !trimmed.isEmpty || !showTitle
        md.isHidden = trimmed.isEmpty
        md.setMarkdown(body)
        needsLayout = true
        onHeightChange?()
    }

    private var pad: (x: CGFloat, y: CGFloat) { showTitle ? (40, 32) : (24, 20) }

    private func contentRect(width: CGFloat) -> (x: CGFloat, w: CGFloat) {
        let w = min(860 - pad.x * 2, max(200, width - pad.x * 2))
        return (max(pad.x, (width - w) / 2), w)
    }

    func measure(width: CGFloat) -> CGFloat {
        let c = contentRect(width: width)
        var h = pad.y
        if showTitle {
            h += title.cell?.cellSize(forBounds: NSRect(x: 0, y: 0, width: c.w, height: 1000)).height ?? 34
            h += 4 + 18 + 24
        }
        if !empty.isHidden { h += 24 }
        if !md.isHidden { h += md.measure(width: c.w) }
        return h + 64
    }

    override func layout() {
        super.layout()
        let c = contentRect(width: bounds.width)
        var y = pad.y
        if showTitle {
            let th = title.cell?.cellSize(forBounds: NSRect(x: 0, y: 0, width: c.w, height: 1000)).height ?? 34
            title.frame = NSRect(x: c.x, y: y, width: c.w, height: th)
            y += th + 4
            meta.frame = NSRect(x: c.x, y: y, width: c.w, height: 18)
            y += 18 + 24
        }
        if !empty.isHidden { empty.frame = NSRect(x: c.x, y: y, width: c.w, height: 20); y += 24 }
        if !md.isHidden { md.frame = NSRect(x: c.x, y: y, width: c.w, height: md.measure(width: c.w)) }
    }
}

// MARK: - 公开链接

/// 公开链接：访问密码（可选）、有效期；生成后显示一次可复制，可撤销。重新生成会让旧链接失效（同网页版 ShareDialog）。
final class ReportShareSheet: SheetController {
    private let server: String
    private let report: JSON
    private let onChanged: () -> Void
    private let password = NSTextField.input("", secure: true)
    private let days = NSPopUpButton()
    private let linkBox = NSStackView()
    private let msg = MessageBar()

    init(server: String, report: JSON, onChanged: @escaping () -> Void) {
        self.server = server; self.report = report; self.onChanged = onChanged
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var allowed: Bool { Store.shared.server(server)?.bootstrap["system"]["allow_public_share"].bool != false }

    override func loadView() {
        var rows: [NSView] = []
        let close = Button(title: tr("common.close")) { [weak self] in self?.dismiss() }
        close.keyEquivalent = "\u{1b}"
        var buttons: [NSView] = []
        if !allowed {
            rows.append(NSTextField.wrapping(tr("reports.shareDisabled"), font: Theme.font, color: .secondaryLabelColor, width: 440))
            buttons = [close]
        } else {
            if report["share"].isObject {
                let sh = report["share"]
                var badges: [NSView] = [NSTextField.label(tr("reports.shareActive"), font: Theme.font)]
                if sh["has_password"].boolValue { badges.append(Badge(tr("reports.hasPassword"))) }
                badges.append(Badge(sh["expires_at"].double.map { tr("reports.expiresAt", ["t": Format.time($0)]) } ?? tr("reports.noExpiry")))
                rows.append(hstack(badges, spacing: 6))
            }
            linkBox.orientation = .vertical
            linkBox.alignment = .leading
            linkBox.spacing = 4
            linkBox.isHidden = true
            rows.append(linkBox)
            password.placeholderString = tr("reports.passwordPh")
            for (n, v) in [(tr("agent.mcp.days", n: 1), 1), (tr("agent.mcp.days", n: 7), 7), (tr("agent.mcp.days", n: 30), 30), (tr("reports.noExpiry"), 0)] {
                days.addItem(withTitle: n)
                days.lastItem?.tag = v
            }
            days.selectItem(withTag: 30)
            let g = NSGridView(views: [[NSTextField.label(tr("reports.password") + "：", font: Theme.font), password],
                                       [NSTextField.label(tr("reports.validity") + "：", font: Theme.font), days]])
            g.rowSpacing = 10
            g.column(at: 0).xPlacement = .trailing
            g.yPlacement = .center
            password.widthAnchor.constraint(equalToConstant: 300).isActive = true
            rows.append(g)
            let create = Button(title: report["share"].isObject ? tr("reports.regenerate") : tr("reports.createLink"), primary: true) { [weak self] in self?.create() }
            if report["share"].isObject {
                let revoke = Button(title: tr("reports.revoke")) { [weak self] in self?.revoke() }
                buttons = [revoke, close, create]
            } else {
                buttons = [close, create]
            }
        }
        view = layout(title: tr("reports.shareTitle"), content: vstack(rows, spacing: 12, align: .leading), buttons: buttons, message: msg)
    }

    /// 链接：核心给了完整地址就用；本机给相对路径时拼上对外服务的地址（没开对外服务时别人打不开，照样显示路径）
    private func absolute(_ r: JSON) -> String {
        let u = r["url"].str
        if u.hasPrefix("http") { return u }
        let path = r["path"].str
        guard let s = Store.shared.server(server) else { return path }
        if s.isLocal {
            let svc = Store.shared.service
            let base = svc["public_url"].str.isEmpty ? (svc["urls"].stringArray.first ?? "") : svc["public_url"].str
            return base.isEmpty ? path : base.trimmingCharacters(in: CharacterSet(charactersIn: "/")) + path
        }
        return s.url + path
    }

    private func create() {
        Task {
            do {
                let r = try await API.post(server, "/reports/\(report["id"].str)/share", ["password": JSON(password.stringValue), "expires_days": JSON(days.selectedTag())])
                let link = absolute(r)
                password.stringValue = ""
                linkBox.arrangedSubviews.forEach { $0.removeFromSuperview() }
                let l = NSTextField.label(link, font: Theme.mono(12))
                l.isSelectable = true
                l.lineBreakMode = .byCharWrapping
                l.maximumNumberOfLines = 3
                let win = view.window
                let copy = IconButton(icon: "copy", tooltip: tr("common.copy")) { [weak win] in
                    Clipboard.copy(link)
                    Toast.show(tr("common.copied"), in: win)
                }
                linkBox.addArrangedSubview(hstack([l, copy], spacing: 6, align: .top))
                linkBox.addArrangedSubview(NSTextField.wrapping(tr("reports.linkOnce"), font: Theme.smallFont, color: .secondaryLabelColor, width: 440))
                linkBox.isHidden = false
                onChanged()
            } catch { msg.show(errorText(error)) }
        }
    }

    private func revoke() {
        Task {
            do {
                _ = try await API.del(server, "/reports/\(report["id"].str)/share")
                Toast.success(tr("reports.revoked"), in: parentWindow)
                onChanged()
                dismiss()
            } catch { msg.show(errorText(error)) }
        }
    }
}
