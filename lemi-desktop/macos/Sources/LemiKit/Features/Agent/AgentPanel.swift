import AppKit

/// 右侧智能体面板（网页版 modules/agent/AgentPanel.vue）：会话列表、流式消息（Markdown 原生渲染）、思考、工具卡片、
/// 图表/Mermaid/结果表引用块、审批与提问卡片、待办、插话、停止、用量圆环、模型与思考档位、计划模式。
/// 跟随当前上下文（选中的树节点或当前标签所在的服务器与工作空间）。
final class AgentPanel: NSViewController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private(set) var store: AgentStore?
    private let titleLabel = NSTextField.label("", font: Theme.boldFont)
    private let planBadge = Badge(tr("agent.planMode"), color: Palette.color("accent"))
    private let contextPopup = NSPopUpButton()
    private let body = NSView()
    private let chat = NSView()
    private let list = NSView()
    private let blocked = NSStackView()
    private let convTable = NSTableView()
    private let search = NSSearchField()
    private let todos = TodosView()
    private let messages = ChatListView()
    private let interactions = NSStackView()
    let composer = ComposerView()
    private var showingList = false
    private let renderThrottle = Throttler(ms: 90)
    private var historyBtn: IconButton!

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        historyBtn = IconButton(icon: "list", tooltip: tr("agent.history")) { [weak self] in self?.toggleList() }
        let more = IconButton(icon: "more", tooltip: tr("common.more"))
        more.handler = { [weak self, weak more] in
            guard let self, let more, let st = self.store, !st.conv.isNull else { return }
            let id = st.convID
            NSMenu(items: [
                menuItem(tr("common.rename"), icon: "edit") { [weak self] in self?.rename() },
                menuItem(tr("agent.archive"), icon: "archive") { Task { try? await st.patch(id, ["archived": true]); st.newChat() } },
                .separator(),
                menuItem(tr("common.delete"), icon: "trash", danger: true) { [weak self] in self?.deleteConv() },
            ]).popUp(positioning: nil, at: NSPoint(x: 0, y: more.bounds.height + 2), in: more)
        }
        let newBtn = IconButton(icon: "plus", tooltip: tr("agent.newChat")) { [weak self] in self?.newChat() }
        let close = IconButton(icon: "close", tooltip: tr("common.close")) { [weak self] in
            (self?.view.window?.windowController as? MainWindowController)?.toggleAIPanel(nil)
        }
        contextPopup.controlSize = .small
        contextPopup.font = Theme.smallFont
        contextPopup.isBordered = false
        contextPopup.target = self
        contextPopup.action = #selector(contextChanged)
        titleLabel.lineBreakMode = .byTruncatingTail
        let head = hstack([historyBtn, titleLabel, planBadge, spacer(), more, newBtn, close], spacing: 2)
        let headBox = ToolbarView(height: 34)
        headBox.add(head)
        head.setContentHuggingPriority(.init(1), for: .horizontal)

        // 会话列表
        search.placeholderString = tr("agent.searchChats")
        search.delegate = self
        let col = NSTableColumn(identifier: .init("c"))
        convTable.addTableColumn(col)
        convTable.headerView = nil
        convTable.rowHeight = Theme.s(40)
        convTable.dataSource = self
        convTable.delegate = self
        convTable.target = self
        convTable.action = #selector(pickConversation)
        convTable.style = .plain
        let ls = NSScrollView()
        ls.documentView = convTable
        ls.hasVerticalScroller = true
        ls.drawsBackground = false
        let lv = vstack([padded(search, NSEdgeInsets(top: 8, left: 8, bottom: 4, right: 8)), ls], spacing: 0)
        for x in lv.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: lv.widthAnchor).isActive = true }
        list.pin(lv)

        // 对话
        interactions.orientation = .vertical
        interactions.spacing = 6
        interactions.alignment = .leading
        let iv = padded(interactions, NSEdgeInsets(top: 0, left: 10, bottom: 4, right: 10))
        let cv = vstack([todos, messages, iv, composer], spacing: 0)
        for x in cv.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: cv.widthAnchor).isActive = true }
        messages.setContentHuggingPriority(.init(1), for: .vertical)
        chat.pin(cv)
        composer.onSend = { [weak self] text, delivery in self?.send(text, delivery) }
        composer.onStop = { [weak self] in Task { await self?.store?.stop() } }
        composer.onSetting = { [weak self] patch in Task { await self?.store?.setSetting(patch) } }

        blocked.orientation = .vertical
        blocked.alignment = .centerX
        blocked.spacing = 10
        let v = vstack([headBox, padded(contextPopup, NSEdgeInsets(top: 0, left: 8, bottom: 0, right: 8)), body], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        root.pin(v)
        view = root
        Store.shared.contextChanged.on(self) { [weak self] in self?.bind() }
        Store.shared.serversChanged.on(self) { [weak self] in self?.refreshContextPopup(); self?.bind() }
        refreshContextPopup()
        bind()
    }

    // MARK: 上下文

    private func refreshContextPopup() {
        contextPopup.removeAllItems()
        var pairs: [(String, String, String)] = []
        for s in Store.shared.servers where s.isConnected {
            for w in s.workspaces { pairs.append((s.id, w.id, s.name + " · " + w.name)) }
        }
        for p in pairs { contextPopup.addItem(withTitle: p.2); contextPopup.lastItem?.representedObject = p.0 + "\n" + p.1 }
        contextPopup.isHidden = pairs.count <= 1
        if let c = Store.shared.context, let i = pairs.firstIndex(where: { $0.0 == c.server && $0.1 == c.ws }) { contextPopup.selectItem(at: i) }
    }

    @objc private func contextChanged() {
        guard let s = contextPopup.selectedItem?.representedObject as? String else { return }
        let p = s.components(separatedBy: "\n")
        Store.shared.setContext(server: p[0], ws: p[1])
    }

    private func bind() {
        let ctx = Store.shared.context ?? Store.shared.local.flatMap { l in l.workspaces.first.map { (l.id, $0.id) } }
        guard let (server, ws) = ctx, Store.shared.server(server)?.isConnected == true else { show(blocked: tr("mac.agent.noContext")); return }
        let st = AgentHub.shared.store(server: server, ws: ws)
        if st !== store {
            store?.changed.off(self)
            store = st
            st.changed.on(self) { [weak self] in self?.renderThrottle.call { self?.render() } }
            messages.context = MarkdownContext(server: server, workspace: ws)
            messages.reset()
            Task {
                if !st.listLoaded { await st.loadList() }
                if st.models.isEmpty { await st.loadModels() }
                await st.restore()
                render()
            }
        }
        if let i = contextPopup.itemArray.firstIndex(where: { ($0.representedObject as? String) == server + "\n" + ws }) { contextPopup.selectItem(at: i) }
        render()
    }

    private func show(blocked text: String, action: (String, () -> Void)? = nil) {
        body.removeAllSubviews()
        blocked.arrangedSubviews.forEach { $0.removeFromSuperview() }
        let icon = NSImageView(image: Icons.image("assistant", size: 30))
        icon.contentTintColor = .tertiaryLabelColor
        blocked.addArrangedSubview(icon)
        blocked.addArrangedSubview(NSTextField.wrapping(text, font: Theme.font, color: .secondaryLabelColor, width: 240))
        if let a = action { blocked.addArrangedSubview(Button(title: a.0, handler: a.1)) }
        blocked.translatesAutoresizingMaskIntoConstraints = false
        body.addSubview(blocked)
        blocked.centerXAnchor.constraint(equalTo: body.centerXAnchor).isActive = true
        blocked.centerYAnchor.constraint(equalTo: body.centerYAnchor).isActive = true
    }

    private func showBody(_ v: NSView) {
        guard v.superview !== body else { return }
        body.removeAllSubviews()
        body.pin(v)
    }

    // MARK: 渲染

    func render() {
        guard let st = store else { return }
        let server = Store.shared.server(st.server)
        let wsInfo = server?.workspace(st.ws)
        titleLabel.stringValue = showingList ? tr("agent.history") : (st.conv["title"].string.flatMap { $0.isEmpty ? nil : $0 } ?? tr("agent.newChat"))
        planBadge.isHidden = showingList || st.settings["mode"].str != "plan"
        historyBtn.isOn = showingList
        if let w = wsInfo, !w.atLeast("member", isInstanceAdmin: server?.isAdmin ?? false) {
            show(blocked: tr("agent.needMember"))
            return
        }
        // 没有配置模型供应商：新对话没法开始，但已有的对话照样能看（输入框处显示提示）
        if !st.configured && st.conv.isNull && !st.loading {
            show(blocked: tr("agent.notConfigured"), action: server?.isAdmin == true ? (tr("agent.goConfigure"), { PreferencesWindowController.show(page: "ai-providers", server: st.server) }) : nil)
            return
        }
        if showingList {
            showBody(list)
            convTable.reloadData()
            return
        }
        showBody(chat)
        todos.set(st.todos)
        var extras: [NSView] = []
        if st.loading { extras.append(NSTextField.label(tr("common.loading"), font: Theme.smallFont, color: .secondaryLabelColor)) }
        if !st.summary.isEmpty && !st.messages.isEmpty { extras.insert(NSTextField.label(tr("agent.checkpoint"), font: Theme.smallFont, color: .tertiaryLabelColor), at: 0) }
        for s in st.subagents where !s["done"].boolValue {
            let last = s["steps"].arrayValue.last
            extras.append(hstack([spinnerRunning(), NSTextField.label(s["description"].str, font: Theme.smallFont), Badge(s["type"].str),
                                  NSTextField.label(last?["title"].string ?? last?["name"].str ?? "", font: Theme.smallFont, color: .tertiaryLabelColor)], spacing: 6))
        }
        if st.running && st.pending.isEmpty {
            let text = st.compacting ? tr("agent.compacting") : (st.retrying.map { tr("agent.retrying", ["n": $0["attempt"].str, "s": String(($0["wait_ms"].intValue + 500) / 1000), "why": $0["label"].str]) } ?? tr("agent.working"))
            extras.append(hstack([spinnerRunning(), NSTextField.label(text, font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 6))
        }
        if let n = st.notice { extras.append(NSTextField.wrapping(n, font: Theme.smallFont, color: .secondaryLabelColor, width: 300)) }
        if st.runState == "stopped" { extras.append(NSTextField.label(tr("agent.stopped"), font: Theme.smallFont, color: .secondaryLabelColor)) }
        if !st.runError.isEmpty { extras.append(NSTextField.wrapping(st.runError, font: Theme.font, color: Palette.color("danger"), width: 300)) }
        for q in st.queuedTexts { extras.append(hstack([NSImageView(image: Icons.image("clock", size: 12)), NSTextField.label(q, font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 4)) }
        let items = st.items
        if items.isEmpty && !st.running && !st.loading {
            messages.setEmpty(title: tr("agent.emptyTitle"), desc: tr("agent.emptyDesc"))
        } else {
            messages.set(items: items, extras: extras)
        }
        interactions.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for p in st.pending {
            let c = InteractionCard(p, store: st)
            interactions.addArrangedSubview(c)
            c.translatesAutoresizingMaskIntoConstraints = false
            c.widthAnchor.constraint(equalTo: interactions.widthAnchor).isActive = true
        }
        composer.update(store: st)
        composer.isHidden = !st.configured
    }

    private func spinnerRunning() -> NSView {
        let s = spinner()
        s.startAnimation(nil)
        return s
    }

    // MARK: 会话

    private func toggleList() {
        showingList.toggle()
        if showingList { Task { await store?.loadList() } }
        render()
    }

    private func newChat() {
        showingList = false
        store?.newChat()
        if let st = store { var last = ClientSettings.shared.ui("agent_last"); last["\(st.server)/\(st.ws)"] = ""; ClientSettings.shared.setUI("agent_last", last) }
        messages.reset()
        render()
        composer.focus()
    }

    private var filteredConversations: [JSON] {
        let q = search.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        return (store?.conversations ?? []).filter { q.isEmpty || $0["title"].str.lowercased().contains(q) }
    }

    func controlTextDidChange(_ obj: Notification) { convTable.reloadData() }
    func numberOfRows(in tableView: NSTableView) -> Int { filteredConversations.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let c = filteredConversations[row]
        let title = NSTextField.label(c["title"].str.isEmpty ? tr("agent.untitled") : c["title"].str, font: Theme.font)
        let time = NSTextField.label(Format.relative(c["updated_at"].double), font: Theme.smallFont, color: .tertiaryLabelColor)
        var views: [NSView] = [title, spacer()]
        if c["running"].boolValue { views.append(Dot(color: Palette.color("accent"))) }
        views.append(time)
        let cell = NSTableCellView()
        cell.pin(hstack(views, spacing: 6), insets: NSEdgeInsets(top: 0, left: 10, bottom: 0, right: 10))
        return cell
    }

    @objc private func pickConversation() {
        let list = filteredConversations
        guard convTable.clickedRow >= 0, convTable.clickedRow < list.count, let st = store else { return }
        showingList = false
        messages.reset()
        Task { await st.open(list[convTable.clickedRow]["id"].str); render(); messages.scrollToBottom(force: true) }
    }

    private func rename() {
        guard let st = store, !st.conv.isNull else { return }
        Task {
            guard let t = await Dialogs.prompt(tr("common.rename"), value: st.conv["title"].str, in: view.window) else { return }
            do { try await st.patch(st.convID, ["title": JSON(t)]) } catch { Toast.error(error, in: view.window) }
        }
    }

    private func deleteConv() {
        guard let st = store, !st.conv.isNull else { return }
        Task {
            guard await Dialogs.confirm(tr("agent.deleteTitle"), message: tr("agent.deleteConfirm", ["name": st.conv["title"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do { try await st.remove(st.convID) } catch { Toast.error(error, in: view.window) }
        }
    }

    private func send(_ text: String, _ delivery: String) {
        guard let st = store else { return }
        Task {
            do {
                try await st.send(text, delivery: delivery)
                composer.clear()
                messages.scrollToBottom(force: true)
            } catch { Toast.error(error, in: view.window) }
        }
    }
}

// MARK: - 消息流

/// 消息列表：按 key 复用每一项的视图（流式输出时只更新变化的那项），用户停在底部附近时跟随新内容。
final class ChatListView: NSView {
    var context = MarkdownContext(server: "local", workspace: "")
    private let scroll = NSScrollView()
    private let doc = FlippedView()
    private var views: [String: NSView & ChatItemView] = [:]
    private var order: [String] = []
    private var extras: [NSView] = []
    private var emptyView: NSView?
    private var stick = true
    private let jump = IconButton(icon: "arrow-down", tooltip: tr("agent.jumpLatest"))

    override init(frame: NSRect) {
        super.init(frame: frame)
        scroll.documentView = doc
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        scroll.autohidesScrollers = true
        pin(scroll)
        jump.handler = { [weak self] in self?.scrollToBottom(force: true) }
        jump.isHidden = true
        addSubview(jump)
        scroll.contentView.postsBoundsChangedNotifications = true
        NotificationCenter.default.addObserver(forName: NSView.boundsDidChangeNotification, object: scroll.contentView, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { self?.didScroll() }
        }
    }
    required init?(coder: NSCoder) { fatalError() }

    private func didScroll() {
        let vis = scroll.contentView.bounds
        let atBottom = doc.frame.height - vis.maxY < 80
        if NSApp.currentEvent?.type == .scrollWheel { stick = atBottom }
        jump.isHidden = stick || atBottom
    }

    func reset() {
        views.values.forEach { $0.removeFromSuperview() }
        views.removeAll()
        order = []
        stick = true
    }

    func setEmpty(title: String, desc: String) {
        reset()
        extras.forEach { $0.removeFromSuperview() }
        extras = []
        if emptyView == nil {
            let icon = NSImageView(image: Icons.image("assistant", size: 30))
            icon.contentTintColor = .tertiaryLabelColor
            let s = vstack([icon, NSTextField.label(title, font: Theme.boldFont), NSTextField.wrapping(desc, font: Theme.smallFont, color: .secondaryLabelColor, width: 240)], spacing: 8, align: .centerX)
            emptyView = s
        }
        if let e = emptyView, e.superview == nil {
            addSubview(e)
            e.translatesAutoresizingMaskIntoConstraints = false
            e.centerXAnchor.constraint(equalTo: centerXAnchor).isActive = true
            e.centerYAnchor.constraint(equalTo: centerYAnchor, constant: -30).isActive = true
        }
        relayout()
    }

    func set(items: [AgentItem], extras newExtras: [NSView]) {
        emptyView?.removeFromSuperview()
        var keep = Set<String>()
        order = items.map { $0.key }
        for it in items {
            keep.insert(it.key)
            let v = views[it.key] ?? makeView(it)
            views[it.key] = v
            if v.superview !== doc { doc.addSubview(v) }
            v.update(it)
        }
        for (k, v) in views where !keep.contains(k) { v.removeFromSuperview(); views[k] = nil }
        extras.forEach { $0.removeFromSuperview() }
        extras = newExtras
        extras.forEach { doc.addSubview($0) }
        relayout()
    }

    private func makeView(_ it: AgentItem) -> NSView & ChatItemView {
        let v: NSView & ChatItemView
        switch it {
        case .user: v = UserBubbleView()
        case .text: v = AssistantTextView(context: context)
        case .reasoning: v = ReasoningView()
        case .tool: v = ToolCardView(context: context)
        case .error: v = ErrorItemView()
        }
        v.onHeightChange = { [weak self] in self?.relayout() }
        return v
    }

    private let relayoutDebounce = Debouncer(ms: 16)

    func relayout() {
        let w = max(100, scroll.contentView.bounds.width - Theme.s(24))
        var y: CGFloat = Theme.s(10)
        let x = Theme.s(12)
        for k in order {
            guard let v = views[k] else { continue }
            let h = v.measure(width: w)
            v.frame = NSRect(x: x, y: y, width: w, height: h)
            v.needsLayout = true
            y += h + Theme.s(8)
        }
        for e in extras {
            let h = max(Theme.s(18), e.fittingSize.height)
            e.frame = NSRect(x: x, y: y, width: w, height: h)
            y += h + Theme.s(6)
        }
        doc.frame = NSRect(x: 0, y: 0, width: scroll.contentView.bounds.width, height: max(y + Theme.s(8), scroll.contentView.bounds.height))
        jump.frame = NSRect(x: bounds.width - 40, y: 10, width: 26, height: 24)
        if stick { scrollToBottom() }
    }

    override func layout() {
        super.layout()
        relayout()
    }

    func scrollToBottom(force: Bool = false) {
        if force { stick = true }
        guard stick else { return }
        let y = max(0, doc.frame.height - scroll.contentView.bounds.height)
        scroll.contentView.scroll(to: NSPoint(x: 0, y: y))
        scroll.reflectScrolledClipView(scroll.contentView)
    }
}

// MARK: - 计划清单

final class TodosView: ColorView {
    private let header = NSButton()
    private let listStack = NSStackView()
    private var open = true
    private var items: [JSON] = []

    init() {
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.025)
        borderColor = .separatorColor
        borderEdges = .maxY
        header.isBordered = false
        header.target = self
        header.action = #selector(toggle)
        header.imagePosition = .imageLeading
        header.alignment = .left
        listStack.orientation = .vertical
        listStack.alignment = .leading
        listStack.spacing = 3
        let v = vstack([header, listStack], spacing: 4)
        pin(v, insets: NSEdgeInsets(top: 6, left: 10, bottom: 6, right: 10))
        isHidden = true
    }
    required init?(coder: NSCoder) { fatalError() }

    @objc private func toggle() { open.toggle(); listStack.isHidden = !open }

    func set(_ todos: [JSON]) {
        let done = todos.filter { $0["status"].str == "completed" }.count
        if todos.count != items.count || (done == todos.count && !todos.isEmpty && items.contains { $0["status"].str != "completed" }) {
            open = !(done == todos.count && !todos.isEmpty)
        }
        items = todos
        isHidden = todos.isEmpty
        header.attributedTitle = NSAttributedString(string: tr("agent.plan") + "  \(done)/\(todos.count)", attributes: [.font: Theme.font(12, .semibold), .foregroundColor: NSColor.labelColor])
        header.image = Icons.image("list-check", size: 13)
        listStack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        for t in todos {
            let st = t["status"].str
            let icon: NSView
            switch st {
            case "completed": icon = NSImageView(image: Icons.image("check", size: 12, color: Palette.color("success")))
            case "in_progress": let s = spinner(); s.startAnimation(nil); icon = s
            case "cancelled": icon = NSImageView(image: Icons.image("minus", size: 12))
            default: icon = NSImageView(image: Icons.image("checkbox", size: 12))
            }
            let attrs: [NSAttributedString.Key: Any] = [.font: Theme.smallFont, .foregroundColor: st == "completed" || st == "cancelled" ? NSColor.tertiaryLabelColor : NSColor.labelColor,
                                                        .strikethroughStyle: st == "cancelled" ? NSUnderlineStyle.single.rawValue : 0]
            let l = NSTextField(labelWithAttributedString: NSAttributedString(string: t["content"].str, attributes: attrs))
            l.lineBreakMode = .byTruncatingTail
            listStack.addArrangedSubview(hstack([icon, l], spacing: 6))
        }
        listStack.isHidden = !open
    }
}

// MARK: - 输入框

/// 输入框：模型与思考档位、计划模式、上下文占用；运行中可以继续发（插话），也可以排队到本轮结束后（⌥↩）；停止。
final class ComposerView: ColorView, NSTextViewDelegate {
    var onSend: ((String, String) -> Void)?
    var onStop: (() -> Void)?
    var onSetting: ((JSON) -> Void)?
    private let text = ComposerTextView()
    private let scroll = NSScrollView()
    private let placeholder = NSTextField.label("", font: Theme.font, color: .tertiaryLabelColor)
    private let modelBtn = NSPopUpButton(frame: .zero, pullsDown: true)
    private let effortBtn = NSPopUpButton(frame: .zero, pullsDown: true)
    private let planBox = NSButton(checkboxWithTitle: tr("agent.planMode"), target: nil, action: nil)
    private let ring = UsageRing()
    private let sendBtn = IconButton(icon: "send", tooltip: tr("agent.send"))
    private var heightC: NSLayoutConstraint!
    private weak var store: AgentStore?

    init() {
        super.init(frame: .zero)
        color = .clear
        borderColor = .separatorColor
        borderEdges = .minY
        text.isRichText = false
        text.font = Theme.font
        text.textContainerInset = NSSize(width: 4, height: 6)
        text.delegate = self
        text.isAutomaticQuoteSubstitutionEnabled = false
        text.allowsUndo = true
        text.isVerticallyResizable = true
        text.autoresizingMask = [.width]
        text.onEnter = { [weak self] alt in self?.submit(alt ? "queue" : "steer") }
        scroll.documentView = text
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        let box = ColorView(color: .textBackgroundColor)
        box.borderColor = .separatorColor
        box.cornerRadius = 8
        box.pin(scroll, insets: NSEdgeInsets(top: 2, left: 4, bottom: 2, right: 4))
        placeholder.translatesAutoresizingMaskIntoConstraints = false
        box.addSubview(placeholder)
        placeholder.leadingAnchor.constraint(equalTo: box.leadingAnchor, constant: 13).isActive = true
        placeholder.topAnchor.constraint(equalTo: box.topAnchor, constant: 8).isActive = true
        for p in [modelBtn, effortBtn] { p.controlSize = .small; p.font = Theme.smallFont; p.isBordered = false }
        planBox.controlSize = .small
        planBox.font = Theme.smallFont
        planBox.toolTip = tr("agent.planModeHint")
        planBox.target = self
        planBox.action = #selector(planChanged)
        sendBtn.handler = { [weak self] in
            guard let self else { return }
            if self.store?.running == true && self.text.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { self.onStop?() } else { self.submit("steer") }
        }
        let bottom = hstack([modelBtn, effortBtn, planBox, spacer(), ring, sendBtn], spacing: 4)
        let v = vstack([box, bottom], spacing: 4)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        pin(v, insets: NSEdgeInsets(top: 8, left: 10, bottom: 8, right: 10))
        heightC = box.heightAnchor.constraint(equalToConstant: Theme.s(56))
        heightC.isActive = true
    }
    required init?(coder: NSCoder) { fatalError() }

    func focus() { window?.makeFirstResponder(text) }
    func clear() { text.string = ""; textDidChange(Notification(name: NSText.didChangeNotification)) }

    func textDidChange(_ notification: Notification) {
        placeholder.isHidden = !text.string.isEmpty
        let lm = text.layoutManager!, tc = text.textContainer!
        lm.ensureLayout(for: tc)
        let h = lm.usedRect(for: tc).height + 16
        heightC.constant = min(Theme.s(200), max(Theme.s(56), ceil(h)))
    }

    private func submit(_ delivery: String) {
        let v = text.string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !v.isEmpty else { return }
        onSend?(v, delivery)
    }

    @objc private func planChanged() { onSetting?(["mode": JSON(planBox.state == .on ? "plan" : "normal")]) }

    func update(store st: AgentStore) {
        store = st
        let s = st.settings
        placeholder.stringValue = st.running ? tr("agent.placeholderRunning") : tr("agent.placeholder")
        placeholder.isHidden = !text.string.isEmpty
        planBox.state = s["mode"].str == "plan" ? .on : .off
        let model = st.models.first { $0["ref"].str == (s["model"].str.isEmpty ? st.defaultModel : s["model"].str) } ?? st.models.first { $0["ref"].str == st.defaultModel }
        // 模型菜单（按供应商分组）
        let mm = NSMenu()
        mm.addItem(withTitle: model?["name"].string ?? tr("agent.model"), action: nil, keyEquivalent: "")
        var prov = ""
        for m in st.models {
            if m["provider_name"].str != prov { prov = m["provider_name"].str; mm.heading(prov) }
            let ctx = m["context"].intValue > 0 ? "  \(m["context"].intValue / 1000)K" : ""
            mm.addItem(menuItem(m["name"].str + ctx, checked: m["ref"].str == model?["ref"].str) { [weak self] in self?.onSetting?(["model": m["ref"], "effort": ""]) })
        }
        if st.models.isEmpty {
            mm.addItem(menuItem(st.modelsLoading ? tr("agent.loadingModels") : tr("agent.noModels"), enabled: false))
            for e in st.modelErrors { mm.addItem(menuItem(e, enabled: false)) }
            mm.addItem(menuItem(tr("agent.reloadModels"), icon: "refresh") { Task { await st.loadModels() } })
        }
        modelBtn.menu = mm
        let efforts = (model?["efforts"].stringArray ?? []).filter { $0 != "default" }
        let em = NSMenu()
        em.addItem(withTitle: s["effort"].str.isEmpty ? tr("agent.effort.default") : (L10n.has("agent.effort." + s["effort"].str) ? tr("agent.effort." + s["effort"].str) : s["effort"].str), action: nil, keyEquivalent: "")
        em.addItem(menuItem(tr("agent.effort.default"), checked: s["effort"].str.isEmpty) { [weak self] in self?.onSetting?(["effort": ""]) })
        for e in efforts {
            em.addItem(menuItem(L10n.has("agent.effort." + e) ? tr("agent.effort." + e) : e, checked: s["effort"].str == e) { [weak self] in self?.onSetting?(["effort": JSON(e)]) })
        }
        effortBtn.menu = em
        effortBtn.isHidden = efforts.isEmpty
        // 上下文占用
        let win = Double(model?["context"].int ?? st.usage["window"].intValue)
        let used = st.usage["context"].double ?? 0
        if win > 0 && used > 0 {
            let limit = st.usage["limit"].double.flatMap { $0 > 0 ? $0 : nil } ?? max(win - max(win * 0.15, 16000), win * 0.75)
            ring.pct = min(100, (used / limit * 100).rounded())
        } else { ring.pct = 0 }
        let tot = st.conv["usage"]
        ring.toolTip = tr("agent.usage.context", ["pct": String(Int(ring.pct)), "n": String(Int(used))]) + "\n" +
            tr("agent.usage.total", ["i": String(tot["input"].intValue), "o": String(tot["output"].intValue), "c": String(tot["cache_read"].intValue), "r": String(tot["requests"].intValue)]) + "\n" + tr("agent.usage.hint")
        let showStop = st.running && text.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        sendBtn.iconName = showStop ? "stop" : "send"
        sendBtn.toolTip = showStop ? tr("agent.stop") : (st.running ? tr("agent.steer") : tr("agent.send"))
    }
}

final class ComposerTextView: NSTextView {
    var onEnter: ((Bool) -> Void)?
    override func keyDown(with e: NSEvent) {
        let isReturn = e.keyCode == 36 || e.keyCode == 76
        if isReturn && !hasMarkedText() && !e.modifierFlags.contains(.shift) {
            onEnter?(e.modifierFlags.contains(.option))
            return
        }
        super.keyDown(with: e)
    }
}
