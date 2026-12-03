import AppKit

/// 定时任务（网页版 modules/agent-tasks）：按计划无人值守地运行智能体。活动栏「定时任务」打开当前空间的任务标签：
/// 左边任务列表，右边所选任务的运行记录（含完整对话，渲染与智能体面板一致）与设置（计划、提示词、模型与思考档位、连接档位、通知）。
/// 修改要空间管理员；有运行中的记录时每 3 秒刷新。
enum AgentTasks {
    static func register() {
        TabRegistry.register("agent-tasks", icon: "task") { TasksTab(tab: $0) }
        ActivityRegistry.register(ActivityItem(id: "agent-tasks", icon: "task", label: "tasks.title", order: 30, open: {
            guard let c = Reports.currentContext() else { return }
            open(c.server, c.ws)
        }))
    }

    @discardableResult
    static func open(_ server: String, _ ws: String, task: String = "") -> WorkspaceTab {
        let t = TabManager.shared.open(kind: "agent-tasks", server: server, workspace: ws, connectionId: "", params: ["task": JSON(task)],
                                       title: tr("tasks.title"), key: "agent-tasks:\(server):\(ws)")
        if !task.isEmpty { (t.controller as? TasksTab)?.select(task) }
        return t
    }

    static func statusColor(_ s: String) -> NSColor {
        switch s {
        case "done": return Palette.color("success")
        case "error": return Palette.color("danger")
        case "stopped": return Palette.color("warning")
        case "running", "waiting": return Palette.color("accent")
        default: return .tertiaryLabelColor
        }
    }
}

final class TasksTab: TabController, NSTableViewDataSource, NSTableViewDelegate {
    private var tasks: [JSON] = []
    private var task: JSON = .null
    private var selectedID = ""
    private var view2 = "runs"
    private var runs: [JSON] = []
    private var selectedRun = ""
    private var timer: Timer?
    private let list = NSTableView()
    private let detail = NSStackView()
    private let chat = ChatListView()
    private var runList: NSStackView?

    private var canEdit: Bool { Health.role(tab.server, tab.workspace, "admin") }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        let head = hstack([NSTextField.label(tr("tasks.title"), font: Theme.boldFont), InfoButton(tr("tasks.intro")), spacer()], spacing: 4)
        if canEdit { head.addArrangedSubview(IconButton(icon: "plus", tooltip: tr("tasks.new")) { [weak self] in self?.select("new") }) }
        head.addArrangedSubview(IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in Task { await self?.loadList() } })
        let col = NSTableColumn(identifier: .init("t"))
        list.addTableColumn(col)
        list.headerView = nil
        list.style = .sourceList
        list.rowSizeStyle = .custom
        list.rowHeight = Theme.s(40)
        list.dataSource = self
        list.delegate = self
        let scroll = NSScrollView()
        scroll.documentView = list
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        let left = vstack([head, scroll], spacing: 8)
        left.edgeInsets = NSEdgeInsets(top: 12, left: 12, bottom: 12, right: 8)
        for x in [head, scroll] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: left.widthAnchor, constant: -20).isActive = true }
        scroll.setContentHuggingPriority(.init(1), for: .vertical)
        let leftBox = ColorView(color: NSColor.labelColor.withAlphaComponent(0.02))
        leftBox.pin(left)
        leftBox.translatesAutoresizingMaskIntoConstraints = false
        leftBox.widthAnchor.constraint(equalToConstant: 260).isActive = true
        detail.orientation = .vertical
        detail.alignment = .leading
        detail.spacing = 10
        detail.distribution = .fill
        detail.edgeInsets = NSEdgeInsets(top: 14, left: 20, bottom: 14, right: 20)
        let split = hstack([leftBox, vline(), detail], spacing: 0, align: .top)
        for x in [leftBox, detail] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.heightAnchor.constraint(equalTo: split.heightAnchor).isActive = true }
        root.pin(split)
        view = root
        chat.context = MarkdownContext(server: tab.server, workspace: tab.workspace)
        selectedID = tab.params["task"].str
        Task {
            await loadList()
            if selectedID.isEmpty, let first = tasks.first { selectedID = first["id"].str }
            await loadTask()
        }
    }

    override func viewWillDisappear() {
        super.viewWillDisappear()
        timer?.invalidate()
    }

    /// 切到运行记录或设置（自测用）
    func show(view v: String) {
        view2 = v
        render()
    }

    func select(_ id: String) {
        selectedID = id
        tab.params["task"] = JSON(id)
        view2 = id == "new" ? "settings" : "runs"
        selectedRun = ""
        Task { await loadTask() }
        list.reloadData()
    }

    // MARK: 取数

    private func loadList() async {
        do { tasks = try await API.get(tab.server, "/workspaces/\(tab.workspace)/agent-tasks")["tasks"].arrayValue } catch { Toast.error(error, in: view.window) }
        list.reloadData()
        if let i = tasks.firstIndex(where: { $0["id"].str == selectedID }) { list.selectRowIndexes([i], byExtendingSelection: false) }
    }

    private func loadTask() async {
        task = .null
        runs = []
        if !selectedID.isEmpty && selectedID != "new" {
            do { task = try await API.get(tab.server, "/agent-tasks/\(selectedID)")["task"] } catch { Toast.error(error, in: view.window) }
            await loadRuns()
        }
        render()
    }

    private func loadRuns() async {
        guard task.isObject else { return }
        runs = (try? await API.get(tab.server, "/agent-tasks/\(task["id"].str)/runs", ["limit": "100"]))?["runs"].arrayValue ?? []
        if selectedRun.isEmpty || !runs.contains(where: { $0["id"].str == selectedRun }) { selectedRun = runs.first?["id"].str ?? "" }
        scheduleRefresh()
    }

    /// 有运行中的记录时每 3 秒刷新列表与对话
    private func scheduleRefresh() {
        timer?.invalidate()
        guard task["running"].boolValue || runs.contains(where: { $0["status"].str == "running" }) else { return }
        timer = Timer.scheduledTimer(withTimeInterval: 3, repeats: false) { [weak self] _ in
            Task { @MainActor in
                guard let self else { return }
                await self.loadRuns()
                if self.view2 == "runs" { self.renderRuns() }
                if !self.runs.contains(where: { $0["status"].str == "running" }) {
                    if let t = try? await API.get(self.tab.server, "/agent-tasks/\(self.selectedID)") { self.task = t["task"] }
                    await self.loadList()
                    self.render()
                }
            }
        }
    }

    // MARK: 排版

    private func render() {
        detail.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if selectedID == "new" {
            detail.addArrangedSubview(NSTextField.label(tr("tasks.new"), font: .systemFont(ofSize: Theme.s(16), weight: .semibold)))
            addEditor()
            return
        }
        guard task.isObject else {
            detail.addArrangedSubview(NSTextField.label(tasks.isEmpty ? (canEdit ? tr("tasks.emptyAdmin") : tr("tasks.empty")) : tr("tasks.pick"), font: Theme.font, color: .secondaryLabelColor))
            return
        }
        // 标题行：名称、状态、下次运行、操作
        var head: [NSView] = [NSTextField.label(task["name"].str, font: .systemFont(ofSize: Theme.s(16), weight: .semibold))]
        if !task["enabled"].boolValue { head.append(Badge(tr("tasks.paused"), color: .secondaryLabelColor)) }
        if task["running"].boolValue { head.append(Badge(tr("tasks.status.running"), color: Palette.color("accent"))) }
        head.append(spacer())
        if canEdit {
            if task["running"].boolValue {
                head.append(Button(title: tr("tasks.stop")) { [weak self] in self?.stop() })
            } else {
                let run = Button(title: tr("tasks.runNow"), primary: true) { [weak self] in self?.runNow() }
                run.image = Icons.image("play", size: Theme.s(12))
                run.imagePosition = .imageLeading
                head.append(run)
            }
            head.append(Button(title: task["enabled"].boolValue ? tr("tasks.pause") : tr("tasks.resume")) { [weak self] in self?.toggleEnabled() })
            head.append(IconButton(icon: "trash", tooltip: tr("common.delete")) { [weak self] in self?.remove() })
        }
        let headRow = hstack(head, spacing: 8)
        detail.addArrangedSubview(headRow)
        var meta = [Schedule.describe(task["schedule"])]
        if task["enabled"].boolValue, let n = task["next_run_at"].double, n > 0 { meta.append(tr("tasks.nextRun", ["t": Format.time(n)])) }
        if let l = task["last_run_at"].double, l > 0 { meta.append(tr("tasks.lastRun", ["t": Format.relative(l)])) }
        detail.addArrangedSubview(NSTextField.label(meta.joined(separator: " · "), font: Theme.smallFont, color: .secondaryLabelColor))
        let seg = SegmentBar(items: [tr("tasks.runs"), tr("tasks.settings")], selected: view2 == "runs" ? 0 : 1)
        seg.onChange = { [weak self] i in self?.view2 = i == 0 ? "runs" : "settings"; self?.render() }
        detail.addArrangedSubview(seg)
        for v in detail.arrangedSubviews { v.setContentHuggingPriority(.defaultHigh, for: .vertical) }
        for x in [headRow] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: detail.widthAnchor, constant: -40).isActive = true }
        if view2 == "settings" { addEditor() } else { renderRuns() }
    }

    private func addEditor() {
        let ed = TaskEditorView(server: tab.server, workspace: tab.workspace, task: task.isObject ? task : nil, canEdit: canEdit) { [weak self] saved in
            guard let self else { return }
            Task {
                await self.loadList()
                self.selectedID = saved["id"].str
                self.tab.params["task"] = JSON(self.selectedID)
                self.view2 = "runs"
                await self.loadTask()
            }
        }
        // 设置比较长：放进滚动区，占满剩下的高度
        let doc = FlippedView()
        doc.addSubview(ed)
        ed.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([ed.topAnchor.constraint(equalTo: doc.topAnchor), ed.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     ed.trailingAnchor.constraint(equalTo: doc.trailingAnchor), ed.bottomAnchor.constraint(equalTo: doc.bottomAnchor, constant: -12)])
        let sc = NSScrollView()
        sc.documentView = doc
        sc.drawsBackground = false
        sc.hasVerticalScroller = true
        sc.autohidesScrollers = true
        doc.translatesAutoresizingMaskIntoConstraints = false
        doc.widthAnchor.constraint(equalTo: sc.contentView.widthAnchor).isActive = true
        detail.addArrangedSubview(sc)
        sc.translatesAutoresizingMaskIntoConstraints = false
        sc.widthAnchor.constraint(equalTo: detail.widthAnchor, constant: -40).isActive = true
        sc.setContentHuggingPriority(.init(1), for: .vertical)
        sc.setContentCompressionResistancePriority(.init(1), for: .vertical)
    }

    /// 运行记录：左边列表，右边所选运行的结果与完整对话
    private func renderRuns() {
        runList?.removeFromSuperview()
        let rows = runs.map { r -> NSView in
            let st = r["status"].str
            let dot = NSView()
            dot.wantsLayer = true
            dot.layer?.backgroundColor = AgentTasks.statusColor(st).cgColor
            dot.layer?.cornerRadius = 4
            dot.widthAnchor.constraint(equalToConstant: 8).isActive = true
            dot.heightAnchor.constraint(equalToConstant: 8).isActive = true
            var sub = tr("tasks.trigger." + r["trigger"].str) + " · " + tr("tasks.status." + st)
            if let f = r["finished_at"].double, let s = r["started_at"].double { sub += " · " + Backup.duration(f - s) }
            let v = hstack([dot, vstack([NSTextField.label(Format.time(r["started_at"].double), font: Theme.font),
                                         NSTextField.label(sub, font: Theme.smallFont, color: .secondaryLabelColor)], spacing: 1)], spacing: 8)
            let row = ClickRow(v) { [weak self] in
                self?.selectedRun = r["id"].str
                self?.renderRuns()
            }
            if r["id"].str == selectedRun {
                row.wantsLayer = true
                row.layer?.backgroundColor = Palette.color("accent").withAlphaComponent(0.12).cgColor
                row.layer?.cornerRadius = 6
            }
            return row
        }
        let listCol = vstack(rows.isEmpty ? [NSTextField.label(tr("tasks.noRuns"), font: Theme.font, color: .secondaryLabelColor)] : rows, spacing: 2)
        for r in rows { r.translatesAutoresizingMaskIntoConstraints = false; r.widthAnchor.constraint(equalTo: listCol.widthAnchor).isActive = true }
        let listScroll = NSScrollView()
        let doc = FlippedView()
        doc.addSubview(listCol)
        listCol.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([listCol.topAnchor.constraint(equalTo: doc.topAnchor), listCol.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     listCol.trailingAnchor.constraint(equalTo: doc.trailingAnchor), listCol.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        listScroll.documentView = doc
        listScroll.drawsBackground = false
        listScroll.hasVerticalScroller = true
        doc.translatesAutoresizingMaskIntoConstraints = false
        doc.widthAnchor.constraint(equalTo: listScroll.contentView.widthAnchor).isActive = true
        listScroll.translatesAutoresizingMaskIntoConstraints = false
        listScroll.widthAnchor.constraint(equalToConstant: 210).isActive = true
        // 右：结果与对话
        let right = NSStackView()
        right.orientation = .vertical
        right.alignment = .leading
        right.spacing = 8
        if let r = runs.first(where: { $0["id"].str == selectedRun }) {
            var head: [NSView] = [Badge(tr("tasks.status." + r["status"].str), color: AgentTasks.statusColor(r["status"].str))]
            if !r["report_id"].str.isEmpty {
                head.append(Button(title: tr("tasks.openReport")) { [weak self] in
                    guard let self else { return }
                    Reports.open(self.tab.server, self.tab.workspace, id: r["report_id"].str, title: "")
                })
            }
            right.addArrangedSubview(hstack(head, spacing: 8))
            if !r["summary"].str.isEmpty { right.addArrangedSubview(NSTextField.wrapping(r["summary"].str, font: Theme.font, width: 560)) }
            if !r["error"].str.isEmpty { right.addArrangedSubview(NSTextField.wrapping(r["error"].str, font: Theme.font, color: Palette.color("danger"), width: 560)) }
            right.addArrangedSubview(NSTextField.label(tr("tasks.transcript"), font: Theme.font(12, .semibold), color: .secondaryLabelColor))
            right.addArrangedSubview(chat)
            chat.translatesAutoresizingMaskIntoConstraints = false
            chat.widthAnchor.constraint(equalTo: right.widthAnchor).isActive = true
            chat.setContentHuggingPriority(.init(1), for: .vertical)
            loadTranscript(r)
        } else if !runs.isEmpty {
            right.addArrangedSubview(NSTextField.label(tr("tasks.pickRun"), font: Theme.font, color: .secondaryLabelColor))
        }
        let box = hstack([listScroll, vline(), right], spacing: 12, align: .top)
        for x in [listScroll, right] as [NSView] { x.translatesAutoresizingMaskIntoConstraints = false; x.heightAnchor.constraint(equalTo: box.heightAnchor).isActive = true }
        detail.addArrangedSubview(box)
        box.translatesAutoresizingMaskIntoConstraints = false
        box.widthAnchor.constraint(equalTo: detail.widthAnchor, constant: -40).isActive = true
        box.setContentHuggingPriority(.init(1), for: .vertical)
        box.setContentCompressionResistancePriority(.init(1), for: .vertical)
        // 重画运行记录时整块换掉
        runList = box
    }

    private func loadTranscript(_ r: JSON) {
        guard !r["conversation_id"].str.isEmpty else {
            chat.set(items: [], extras: [NSTextField.label(r["status"].str == "running" ? tr("tasks.runningHint") : tr("tasks.noTranscript"), font: Theme.font, color: .secondaryLabelColor)])
            return
        }
        let id = r["id"].str
        Task {
            do {
                let t = try await API.get(tab.server, "/agent-tasks/\(task["id"].str)/runs/\(id)/transcript")
                guard id == selectedRun else { return }
                chat.set(items: AgentStore.items(messages: t["messages"].arrayValue), extras: [])
            } catch {
                chat.set(items: [], extras: [NSTextField.label(errorText(error), font: Theme.font, color: Palette.color("danger"))])
            }
        }
    }

    // MARK: 操作

    private func runNow() {
        Task {
            do {
                let r = try await API.post(tab.server, "/agent-tasks/\(task["id"].str)/run")
                task["running"] = true
                selectedRun = r["run_id"].str
                view2 = "runs"
                await loadRuns()
                render()
                await loadList()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func stop() {
        Task {
            do { _ = try await API.post(tab.server, "/agent-tasks/\(task["id"].str)/stop"); Toast.show(tr("tasks.stopping"), in: view.window) } catch { Toast.error(error, in: view.window) }
        }
    }

    private func toggleEnabled() {
        let t = task
        Task {
            do {
                let r = try await API.put(tab.server, "/agent-tasks/\(t["id"].str)", ["name": t["name"], "prompt": t["prompt"], "schedule": t["schedule"], "model": t["model"], "effort": t["effort"],
                                                                                     "connections": t["connections"], "channels": t["channels"], "notify_on": t["notify_on"],
                                                                                     "enabled": JSON(!t["enabled"].boolValue), "owner_id": t["owner_id"]])
                for (k, v) in r["task"].object?.pairs ?? [] { task[k] = v }
                render()
                await loadList()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    private func remove() {
        Task {
            guard await Dialogs.confirm(tr("tasks.deleteTitle"), message: tr("tasks.deleteConfirm", ["name": task["name"].str]), ok: tr("common.delete"), danger: true, in: view.window) else { return }
            do {
                _ = try await API.del(tab.server, "/agent-tasks/\(task["id"].str)")
                selectedID = ""
                await loadList()
                if let f = tasks.first { selectedID = f["id"].str }
                await loadTask()
            } catch { Toast.error(error, in: view.window) }
        }
    }

    // MARK: 任务列表

    func numberOfRows(in tableView: NSTableView) -> Int { tasks.count }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        let t = tasks[row]
        let dot = NSView()
        dot.wantsLayer = true
        dot.layer?.backgroundColor = AgentTasks.statusColor(t["running"].boolValue ? "running" : t["last_status"].str).cgColor
        dot.layer?.cornerRadius = 4
        dot.widthAnchor.constraint(equalToConstant: 8).isActive = true
        dot.heightAnchor.constraint(equalToConstant: 8).isActive = true
        let name = NSTextField.label(t["name"].str, font: Theme.font, color: t["enabled"].boolValue ? .labelColor : .tertiaryLabelColor)
        name.lineBreakMode = .byTruncatingTail
        let sub = NSTextField.label(Schedule.describe(t["schedule"]) + (t["enabled"].boolValue ? "" : " · " + tr("tasks.paused")), font: Theme.smallFont, color: .secondaryLabelColor)
        sub.lineBreakMode = .byTruncatingTail
        let cell = NSTableCellView()
        cell.textField = name
        let h = hstack([dot, vstack([name, sub], spacing: 1)], spacing: 8)
        cell.addSubview(h)
        h.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([h.leadingAnchor.constraint(equalTo: cell.leadingAnchor, constant: 4), h.trailingAnchor.constraint(lessThanOrEqualTo: cell.trailingAnchor, constant: -4),
                                     h.centerYAnchor.constraint(equalTo: cell.centerYAnchor)])
        return cell
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        guard list.selectedRow >= 0, list.selectedRow < tasks.count else { return }
        let id = tasks[list.selectedRow]["id"].str
        if id != selectedID { select(id) }
    }
}

/// 任务设置：名称、提示词、计划、模型与思考档位、连接档位（只能收紧）、通知、按计划运行
final class TaskEditorView: NSStackView {
    private let server: String, ws: String
    private let task: JSON?
    private let canEdit: Bool
    private let onSaved: (JSON) -> Void
    private let name = NSTextField.input("", placeholder: tr("tasks.namePh"))
    private var prompt = ""
    private var schedule: ScheduleEditor!
    private let model = NSPopUpButton()
    private let effort = NSPopUpButton()
    private let levels = GrantLevelsView()
    private var channels: ChannelPickerButton!
    private let notifyOn = NSPopUpButton()
    private let enabled = NSButton(checkboxWithTitle: tr("tasks.enabled"), target: nil, action: nil)
    private var models: [JSON] = []
    private var defaultModel = ""
    private let msg = MessageBar()

    init(server: String, workspace: String, task: JSON?, canEdit: Bool, onSaved: @escaping (JSON) -> Void) {
        self.server = server; self.ws = workspace; self.task = task; self.canEdit = canEdit; self.onSaved = onSaved
        super.init(frame: .zero)
        orientation = .vertical
        alignment = .leading
        spacing = 12
        build()
    }
    required init?(coder: NSCoder) { fatalError() }

    private func row(_ label: String, _ v: NSView, help: String? = nil, top: Bool = false) -> NSView {
        var l: [NSView] = [spacer()]
        if !label.isEmpty { l.append(NSTextField.label(label + "：", font: Theme.font)) }
        if let help { l.append(InfoButton(help)) }
        let lv = hstack(l, spacing: 2, align: top ? .top : .centerY)
        lv.translatesAutoresizingMaskIntoConstraints = false
        lv.widthAnchor.constraint(equalToConstant: 120).isActive = true
        if top { lv.edgeInsets = NSEdgeInsets(top: 3, left: 0, bottom: 0, right: 0); lv.setHuggingPriority(.required, for: .vertical) }
        return hstack([lv, v], spacing: 8, align: top ? .top : .centerY)
    }

    private func build() {
        let t = task ?? .null
        name.stringValue = t["name"].str
        name.widthAnchor.constraint(equalToConstant: 360).isActive = true
        addArrangedSubview(row(tr("tasks.name"), name))
        prompt = t["prompt"].str
        let tv = NSTextView()
        tv.isRichText = false
        tv.font = Theme.font
        tv.string = prompt
        tv.isEditable = canEdit
        tv.textContainerInset = NSSize(width: 4, height: 5)
        tv.isVerticallyResizable = true
        tv.autoresizingMask = [.width]
        tv.setAccessibilityPlaceholderValue(tr("tasks.promptPh"))
        let w = TextViewWatcher { [weak self] v in self?.prompt = v }
        tv.delegate = w
        objc_setAssociatedObject(tv, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
        let ps = NSScrollView()
        ps.documentView = tv
        ps.hasVerticalScroller = true
        ps.borderType = .bezelBorder
        ps.translatesAutoresizingMaskIntoConstraints = false
        ps.widthAnchor.constraint(equalToConstant: 520).isActive = true
        ps.heightAnchor.constraint(equalToConstant: 110).isActive = true
        addArrangedSubview(row(tr("tasks.prompt"), ps, help: tr("tasks.promptHint"), top: true))
        var spec = Schedule.defaultSpec()
        for (k, v) in t["schedule"].object?.pairs ?? [] { spec[k] = v }
        schedule = ScheduleEditor(spec: spec)
        addArrangedSubview(row(tr("tasks.schedule"), schedule, top: true))
        model.target = self
        model.action = #selector(modelChanged)
        addArrangedSubview(row(tr("agent.model"), hstack([model, NSTextField.label(tr("agent.effort.label"), font: Theme.font, color: .secondaryLabelColor), effort], spacing: 8)))
        addArrangedSubview(row(tr("tasks.connections"), levels, help: tr("tasks.connectionsHint"), top: true))
        channels = ChannelPickerButton(server: server, workspace: ws, selected: t["channels"].stringArray)
        for (v, k) in [("always", "tasks.notifyAlways"), ("failure", "tasks.notifyFailure"), ("never", "tasks.notifyNever")] {
            notifyOn.addItem(withTitle: tr(k)); notifyOn.lastItem?.representedObject = v
        }
        if let i = notifyOn.itemArray.firstIndex(where: { ($0.representedObject as? String) == (t["notify_on"].string ?? "always") }) { notifyOn.selectItem(at: i) }
        addArrangedSubview(row(tr("notify.channels"), hstack([channels, NSTextField.label(tr("tasks.notifyOn"), font: Theme.font, color: .secondaryLabelColor), notifyOn], spacing: 8)))
        enabled.state = task == nil || t["enabled"].boolValue ? .on : .off
        addArrangedSubview(row("", enabled))
        if canEdit {
            let save = Button(title: task == nil ? tr("tasks.create") : tr("common.save"), primary: true) { [weak self] in self?.save() }
            addArrangedSubview(row("", hstack([save, msg], spacing: 10)))
        } else {
            for v in [name, model, effort, notifyOn, enabled] as [NSControl] { v.isEnabled = false }
            channels.isEnabled = false
        }
        Task { await loadChoices() }
    }

    private func loadChoices() async {
        do {
            async let c = API.get(server, "/me/mcp/choices", ["workspace": ws])
            async let m = API.get(server, "/workspaces/\(ws)/ai/models")
            let (cr, mr) = try await (c, m)
            let choices = cr["connections"].arrayValue
            models = mr["models"].arrayValue
            defaultModel = mr["default"].str
            let cur = task?["connections"]
            levels.set(choices: choices, levels: Dictionary(uniqueKeysWithValues: choices.map { ch in
                (ch["id"].str, task == nil ? (ch["max_level"].str == "hidden" ? "hidden" : "read") : (cur?[ch["id"].str].string ?? "hidden"))
            }))
        } catch { msg.show(errorText(error)) }
        // 模型按供应商分组
        model.removeAllItems()
        model.addItem(withTitle: tr("tasks.wsDefault")); model.lastItem?.representedObject = ""
        var last = ""
        for m in models {
            if m["provider_name"].str != last {
                last = m["provider_name"].str
                model.menu?.addItem(.separator())
                let h = NSMenuItem(title: last, action: nil, keyEquivalent: "")
                h.isEnabled = false
                model.menu?.addItem(h)
            }
            model.addItem(withTitle: m["name"].str)
            model.lastItem?.representedObject = m["ref"].str
            model.lastItem?.indentationLevel = 1
        }
        if let i = model.itemArray.firstIndex(where: { ($0.representedObject as? String) == (task?["model"].str ?? "") }) { model.selectItem(at: i) }
        modelChanged()
        if let e = task?["effort"].str, let i = effort.itemArray.firstIndex(where: { ($0.representedObject as? String) == e }) { effort.selectItem(at: i) }
    }

    /// 思考档位跟着模型变（模型不支持时只剩默认）
    @objc private func modelChanged() {
        let ref = (model.selectedItem?.representedObject as? String) ?? ""
        let efforts = models.first { $0["ref"].str == (ref.isEmpty ? defaultModel : ref) }?["efforts"].stringArray ?? []
        let cur = (effort.selectedItem?.representedObject as? String) ?? ""
        effort.removeAllItems()
        effort.addItem(withTitle: tr("agent.effort.default")); effort.lastItem?.representedObject = ""
        for e in efforts { effort.addItem(withTitle: L10n.has("agent.effort." + e) ? tr("agent.effort." + e) : e); effort.lastItem?.representedObject = e }
        if let i = effort.itemArray.firstIndex(where: { ($0.representedObject as? String) == cur }) { effort.selectItem(at: i) }
        effort.isEnabled = canEdit && !efforts.isEmpty
    }

    private func save() {
        let n = name.stringValue.trimmingCharacters(in: .whitespaces)
        guard !n.isEmpty, !prompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { msg.show(tr("common.required")); return }
        let conns = levels.levels.filter { $0.value != "hidden" }
        guard !conns.isEmpty else { msg.show(tr("tasks.needConn")); return }
        let body: JSON = ["name": JSON(n), "prompt": JSON(prompt), "schedule": Schedule.clean(schedule.spec), "model": JSON((model.selectedItem?.representedObject as? String) ?? ""),
                          "effort": JSON((effort.selectedItem?.representedObject as? String) ?? ""), "connections": JSON(conns.mapValues { JSON($0) }),
                          "channels": JSON(channels.selected), "notify_on": JSON((notifyOn.selectedItem?.representedObject as? String) ?? "always"), "enabled": JSON(enabled.state == .on)]
        Task {
            do {
                let r: JSON
                if let t = task { r = try await API.put(server, "/agent-tasks/\(t["id"].str)", body) } else { r = try await API.post(server, "/workspaces/\(ws)/agent-tasks", body) }
                Toast.success(tr("common.saved"), in: window)
                onSaved(r["task"])
            } catch { msg.show(errorText(error)) }
        }
    }
}
