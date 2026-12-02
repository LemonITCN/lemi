import AppKit

/// 消息流里的一项：按宽度量高、按新数据更新（流式输出时复用同一个视图）。
@MainActor protocol ChatItemView: NSView {
    func update(_ item: AgentItem)
    func measure(width: CGFloat) -> CGFloat
    var onHeightChange: (() -> Void)? { get set }
}

// MARK: - 用户消息

final class UserBubbleView: FlippedView, ChatItemView {
    private let text = MDText()
    private let box = ColorView()
    var onHeightChange: (() -> Void)?
    private var steer = false

    init() {
        super.init(frame: .zero)
        box.color = Palette.color("accent").withAlphaComponent(0.12)
        box.cornerRadius = 9
        addSubview(box)
        addSubview(text)
    }
    required init?(coder: NSCoder) { fatalError() }

    func update(_ item: AgentItem) {
        guard case .user(_, let t, let s) = item else { return }
        steer = s
        text.setAttributed(NSAttributedString(string: t, attributes: [.font: Theme.font, .foregroundColor: NSColor.labelColor]))
    }

    private var pad: CGFloat { Theme.s(10) }
    private func maxW(_ w: CGFloat) -> CGFloat { w * 0.86 - pad * 2 }

    func measure(width: CGFloat) -> CGFloat { text.measure(width: maxW(width)) + pad * 1.4 }

    override func layout() {
        super.layout()
        let h = text.measure(width: maxW(bounds.width))
        let tw = min(maxW(bounds.width), ceil(text.attributedString().size().width) + 2)
        let bw = tw + pad * 2
        box.frame = NSRect(x: bounds.width - bw, y: 0, width: bw, height: h + pad * 1.4)
        text.frame = NSRect(x: bounds.width - bw + pad, y: pad * 0.7, width: tw, height: h)
    }
}

// MARK: - 助手文字（Markdown）

final class AssistantTextView: FlippedView, ChatItemView {
    let md: MarkdownView
    var onHeightChange: (() -> Void)? { didSet { md.onHeightChange = onHeightChange } }

    init(context: MarkdownContext) {
        md = MarkdownView(context: context)
        super.init(frame: .zero)
        addSubview(md)
    }
    required init?(coder: NSCoder) { fatalError() }

    func update(_ item: AgentItem) {
        guard case .text(_, let t) = item else { return }
        md.setMarkdown(t)
    }
    func measure(width: CGFloat) -> CGFloat { md.measure(width: width) }
    override func layout() { super.layout(); md.frame = bounds }
}

// MARK: - 思考过程

final class ReasoningView: FlippedView, ChatItemView {
    private let header = NSButton()
    private let body = MDText()
    private let spin = spinner()
    private var expanded = false
    private var userToggled = false
    private var live = false
    var onHeightChange: (() -> Void)?

    init() {
        super.init(frame: .zero)
        header.isBordered = false
        header.imagePosition = .imageLeading
        header.alignment = .left
        header.target = self
        header.action = #selector(toggle)
        addSubview(header)
        addSubview(body)
        addSubview(spin)
    }
    required init?(coder: NSCoder) { fatalError() }

    func update(_ item: AgentItem) {
        guard case .reasoning(_, let t, let l) = item else { return }
        live = l
        if !userToggled { expanded = l }
        body.setAttributed(NSAttributedString(string: t, attributes: [.font: Theme.smallFont, .foregroundColor: NSColor.secondaryLabelColor]))
        refresh()
    }

    private func refresh() {
        header.attributedTitle = NSAttributedString(string: live ? tr("agent.thinking") : tr("agent.thought"),
                                                    attributes: [.font: Theme.smallFont, .foregroundColor: NSColor.secondaryLabelColor])
        header.image = Icons.image(expanded ? "chevron-down" : "chevron-right", size: 11)
        body.isHidden = !expanded
        if live { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
        needsLayout = true
    }

    @objc private func toggle() { expanded.toggle(); userToggled = true; refresh(); onHeightChange?() }

    private var headH: CGFloat { Theme.s(20) }
    func measure(width: CGFloat) -> CGFloat { headH + (expanded ? body.measure(width: width - 14) + 4 : 0) }

    override func layout() {
        super.layout()
        header.frame = NSRect(x: 0, y: 0, width: 160, height: headH)
        spin.frame = NSRect(x: 150, y: 3, width: 14, height: 14)
        if expanded {
            let h = body.measure(width: bounds.width - 14)
            body.frame = NSRect(x: 14, y: headH + 2, width: bounds.width - 14, height: h)
        }
    }
}

final class ErrorItemView: FlippedView, ChatItemView {
    private let label = MDText()
    var onHeightChange: (() -> Void)?
    func update(_ item: AgentItem) {
        guard case .error(_, let t) = item else { return }
        label.setAttributed(NSAttributedString(string: t, attributes: [.font: Theme.font, .foregroundColor: Palette.color("danger")]))
        if label.superview == nil { addSubview(label) }
    }
    func measure(width: CGFloat) -> CGFloat { label.measure(width: width) }
    override func layout() { super.layout(); label.frame = bounds }
}

// MARK: - 工具卡片

/// 工具调用卡片：一行摘要（状态、工具名、参数要点、耗时），展开后看 SQL、结果表格、图表、报告等（网页版 ToolCard.vue）。
final class ToolCardView: ColorView, ChatItemView {
    private static let icons: [String: String] = [
        "list_connections": "server", "list_databases": "database", "list_tables": "table", "describe_tables": "columns", "search_schema": "search",
        "run_query": "play", "read_result": "table", "explain_query": "explain", "execute_sql": "edit", "create_chart": "chart", "create_diagram": "flowchart",
        "er_diagram": "erd", "report_write": "report", "report_read": "report", "workspace_open_table": "table", "workspace_run_sql": "terminal",
        "workspace_update_view": "filter", "workspace_read_view": "eye", "list_backups": "archive", "backup_status": "archive", "health_status": "pulse",
        "task": "robot", "ask_user": "question", "todo_write": "list-check",
    ]
    private let context: MarkdownContext
    private let row = NSButton()
    private let status = NSImageView()
    private let spin = spinner()
    private let icon = NSImageView()
    private let titleLabel = NSTextField.label("", font: Theme.font(12, .medium))
    private let brief = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let meta = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private let chevron = NSImageView()
    private var body: [NSView & MDBlockLike] = []
    private var call: JSON = .null
    private var result: JSON?
    private var userOpen: Bool?
    private var lastSignature = ""
    var onHeightChange: (() -> Void)?

    init(context: MarkdownContext) {
        self.context = context
        super.init(frame: .zero)
        color = NSColor.textBackgroundColor
        borderColor = NSColor.separatorColor
        cornerRadius = 7
        row.isBordered = false
        row.title = ""
        row.target = self
        row.action = #selector(toggle)
        for v in [status, spin, icon, titleLabel, brief, meta, chevron] as [NSView] { addSubview(v) }
        addSubview(row)
        brief.lineBreakMode = .byTruncatingTail
    }
    required init?(coder: NSCoder) { fatalError() }

    private var name: String { call["name"].str }
    private var args: JSON {
        if call["args"].isObject { return call["args"] }
        return (try? JSON.parse(call["args_text"].str)) ?? [:]
    }
    private var state: String { result?["status"].string ?? "pending" }
    private var busy: Bool { ["input", "pending", "running"].contains(state) }
    private var rich: Bool { ["create_chart", "create_diagram", "er_diagram", "report_write"].contains(name) }
    private var expanded: Bool { userOpen ?? (rich && state == "done") }

    func update(_ item: AgentItem) {
        guard case .tool(_, let c, let r) = item else { return }
        call = c
        result = r
        refresh()
    }

    @objc private func toggle() {
        userOpen = !expanded
        refresh(force: true)
        onHeightChange?()
    }

    private func briefText() -> String {
        let a = args
        let sql = a["sql"].string ?? ""
        switch name {
        case "run_query", "execute_sql", "explain_query", "workspace_run_sql":
            return (a["title"].string ?? (sql.isEmpty ? call["args_text"].str : sql)).replacingOccurrences(of: "\n", with: " ")
        case "describe_tables": return [a["db"].str, a["tables"].stringArray.joined(separator: ", ")].filter { !$0.isEmpty }.joined(separator: " · ")
        case "list_tables": return [a["db"].str, a["pattern"].str].filter { !$0.isEmpty }.joined(separator: " · ")
        case "search_schema": return a["query"].str
        case "create_chart", "create_diagram", "report_write": return a["title"].str
        case "er_diagram": return a["db"].str
        case "task": return a["description"].str
        case "workspace_open_table": return [a["db"].str, a["table"].str].filter { !$0.isEmpty }.joined(separator: ".")
        case "read_result": return a["result_id"].str
        default: return ""
        }
    }

    private func statusText() -> String {
        switch state {
        case "input": return tr("agent.tool.writing")
        case "pending", "running": return tr("agent.tool.running")
        case "denied": return tr("agent.tool.denied")
        case "interrupted": return tr("agent.tool.interrupted")
        case "skipped": return tr("agent.tool.skipped")
        case "lost": return tr("agent.tool.lost")
        case "error": return tr("agent.tool.failed")
        default: return result?["duration"].int.map { Format.ms($0) } ?? ""
        }
    }

    private func refresh(force: Bool = false) {
        titleLabel.stringValue = call["title"].string.flatMap { $0.isEmpty ? nil : $0 } ?? name
        brief.stringValue = String(briefText().prefix(160))
        meta.stringValue = statusText()
        icon.image = Icons.image(ToolCardView.icons[name] ?? "plug", size: 14)
        icon.contentTintColor = .secondaryLabelColor
        chevron.image = Icons.image(expanded ? "chevron-up" : "chevron-down", size: 12)
        chevron.contentTintColor = .tertiaryLabelColor
        if busy {
            status.isHidden = true
            spin.startAnimation(nil)
        } else {
            spin.stopAnimation(nil)
            status.isHidden = false
            let (n, c): (String, NSColor) = state == "done" ? ("check", Palette.color("success")) : ((state == "denied" || state == "skipped") ? ("minus", .secondaryLabelColor) : ("close", Palette.color("danger")))
            status.image = Icons.image(n, size: 13, color: c)
        }
        // 展开内容：签名没变就不重建（避免流式更新时图表反复重画）
        let sig = "\(expanded)|\(state)|\(args.encoded().count)|\(result?["data"].encoded().count ?? 0)|\(result?["text"].str.count ?? 0)"
        guard force || sig != lastSignature else { return }
        lastSignature = sig
        body.forEach { $0.removeFromSuperview() }
        body = []
        guard expanded else { needsLayout = true; return }
        let a = args
        let data = result?["data"] ?? .null
        let sql = a["sql"].string ?? ""
        let conn = Store.shared.server(context.server)?.conn(a["connection_id"].string ?? data["connection_id"].str)
        let lang = conn.map { Store.shared.server(context.server)?.language(of: $0) ?? "sql:mysql" } ?? "sql:mysql"
        if !sql.isEmpty { body.append(CodeBlockView(code: sql, language: lang, maxHeight: 220)) }
        if name == "execute_sql", let r = a["reason"].string, !r.isEmpty { body.append(TextBlockView(r, color: .secondaryLabelColor)) }
        if let res = result, !busy {
            switch name {
            case "run_query" where data["columns"].isArray:
                body.append(ResultGridView(columns: data["columns"], rows: data["rows"]))
                let info = tr("agent.rowsN", n: data["row_count"].intValue) + (data["truncated"].boolValue ? "+" : "") + "  " + data["result_id"].str
                body.append(ActionRowView(info: info, action: tr("agent.openInWorkspace")) { [weak self] in self?.openSQL() })
            case "create_chart" where !data["chart_id"].str.isEmpty:
                body.append(MDBlockAdapter(MDScene(kind: "chart", id: data["chart_id"].str, code: "", caption: "", context: context) { [weak self] in self?.childChanged() }))
            case "create_diagram", "er_diagram":
                if !data["diagram_id"].str.isEmpty {
                    body.append(MDBlockAdapter(MDScene(kind: "diagram", id: data["diagram_id"].str, code: "", caption: "", context: context) { [weak self] in self?.childChanged() }))
                }
            case "report_write" where !data["report_id"].str.isEmpty:
                body.append(ActionRowView(info: data["title"].str + " · " + (data["created"].boolValue ? tr("agent.reportCreated") : tr("agent.reportUpdated")), action: nil, action: nil))
            case "task":
                let md = MarkdownView(context: context)
                md.compact = true
                md.onHeightChange = { [weak self] in self?.childChanged() }
                var t = res["text"].str
                if let r = t.range(of: "^<task_result[^>]*>\\s*", options: .regularExpression) { t.removeSubrange(r) }
                t = t.replacingOccurrences(of: "</task_result>", with: "")
                md.setMarkdown(t)
                body.append(MDBlockAdapter(md))
            default:
                if name == "describe_tables", !a["tables"].stringArray.isEmpty {
                    body.append(ChipsView(a["tables"].stringArray) { [weak self] t in self?.openTable(t) })
                }
                let out = res["text"].str
                if !out.isEmpty { body.append(CodeBlockView(code: out, language: "text", maxHeight: 200, error: res["is_error"].boolValue || state == "error")) }
                if (name == "execute_sql" || name == "explain_query") && !sql.isEmpty {
                    body.append(ActionRowView(info: "", action: tr("agent.openInWorkspace")) { [weak self] in self?.openSQL() })
                }
            }
        } else if !call["args_text"].str.isEmpty && sql.isEmpty {
            body.append(CodeBlockView(code: call["args_text"].str, language: "text", maxHeight: 160))
        }
        body.forEach { addSubview($0) }
        needsLayout = true
    }

    private func childChanged() { needsLayout = true; onHeightChange?() }

    private func openSQL() {
        let a = args, data = result?["data"] ?? .null
        Task {
            guard let c = await Store.shared.findConn(context.server, a["connection_id"].string ?? data["connection_id"].str) else { Toast.show(tr("agent.connGone"), kind: "error"); return }
            Open.console(context.server, c.workspaceId.isEmpty ? context.workspace : c.workspaceId, c, db: a["db"].string ?? data["db"].str, sql: a["sql"].string ?? data["sql"].str, fromAI: true)
        }
    }

    private func openTable(_ t: String) {
        let a = args
        Task {
            guard let c = await Store.shared.findConn(context.server, a["connection_id"].str) else { return }
            Open.table(context.server, c.workspaceId.isEmpty ? context.workspace : c.workspaceId, c, db: a["db"].string ?? "main", table: t, fromAI: true)
        }
    }

    private var rowH: CGFloat { Theme.s(30) }
    private let pad: CGFloat = 8

    func measure(width: CGFloat) -> CGFloat {
        var h = rowH
        if expanded { for b in body { h += b.measure(width: width - pad * 2) + 6 }; h += body.isEmpty ? 0 : 4 }
        return h
    }

    override func layout() {
        super.layout()
        let w = bounds.width
        row.frame = NSRect(x: 0, y: 0, width: w, height: rowH)
        let cy = rowH / 2
        status.frame = NSRect(x: pad, y: cy - 7, width: 14, height: 14)
        spin.frame = status.frame
        icon.frame = NSRect(x: pad + 20, y: cy - 7, width: 14, height: 14)
        // 文本框固有尺寸按对齐矩形算，frame 要换算回去，否则正好放得下的文字也会被截断
        let tw = min(ceil(titleLabel.intrinsicContentSize.width), w * 0.4)
        titleLabel.frame = titleLabel.frame(forAlignmentRect: NSRect(x: pad + 40, y: cy - 8, width: tw, height: 16))
        let mw = ceil(meta.intrinsicContentSize.width)
        chevron.frame = NSRect(x: w - pad - 12, y: cy - 6, width: 12, height: 12)
        meta.frame = meta.frame(forAlignmentRect: NSRect(x: w - pad - 18 - mw, y: cy - 8, width: mw, height: 16))
        brief.frame = brief.frame(forAlignmentRect: NSRect(x: pad + 40 + tw + 8, y: cy - 8, width: max(0, w - pad - 18 - mw - (pad + 40 + tw) - 14), height: 16))
        var y = rowH
        if expanded {
            for b in body {
                let h = b.measure(width: w - pad * 2)
                b.frame = NSRect(x: pad, y: y, width: w - pad * 2, height: h)
                y += h + 6
            }
        }
    }
}

/// 卡片里各块的统一接口。
@MainActor protocol MDBlockLike: NSView { func measure(width: CGFloat) -> CGFloat }

final class MDBlockAdapter: FlippedView, MDBlockLike {
    private let inner: NSView & MDBlock
    init(_ v: NSView & MDBlock) { inner = v; super.init(frame: .zero); addSubview(v) }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { inner.measure(width: width) }
    override func layout() { super.layout(); inner.frame = bounds }
}

final class CodeBlockView: ColorView, MDBlockLike {
    private let editor = CodeEditor(lineNumbers: false, editable: false)
    private let maxH: CGFloat
    init(code: String, language: String, maxHeight: CGFloat, error: Bool = false) {
        maxH = maxHeight
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.03)
        cornerRadius = 5
        editor.language = language
        editor.string = code
        editor.textView.backgroundColor = .clear
        editor.textView.drawsBackground = false
        if error { editor.textView.textColor = Palette.color("danger") }
        addSubview(editor)
    }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat {
        editor.frame.size.width = width
        return editor.contentHeight(maxHeight: Theme.s(maxH))
    }
    override func layout() { super.layout(); editor.frame = bounds }
}

final class TextBlockView: FlippedView, MDBlockLike {
    private let t = MDText()
    init(_ s: String, color: NSColor = .labelColor) {
        super.init(frame: .zero)
        t.setAttributed(NSAttributedString(string: s, attributes: [.font: Theme.smallFont, .foregroundColor: color]))
        addSubview(t)
    }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { t.measure(width: width) }
    override func layout() { super.layout(); t.frame = bounds }
}

final class ResultGridView: FlippedView, MDBlockLike {
    private let grid = DataGridView()
    private let n: Int
    init(columns: JSON, rows: JSON) {
        let cols = columns.arrayValue.map { c -> ResultColumn in c.isString ? ResultColumn(name: c.str) : ResultColumn(c) }
        let rs = rows.arrayValue.map { $0.arrayValue }
        n = rs.count
        super.init(frame: .zero)
        grid.setData(columns: cols, rows: rs)
        addSubview(grid)
    }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { min(Theme.s(260), Theme.gridRowHeight * CGFloat(min(n, 10) + 1) + Theme.s(10)) }
    override func layout() { super.layout(); grid.frame = bounds }
}

final class ActionRowView: FlippedView, MDBlockLike {
    init(info: String, action: String?, action fn: (() -> Void)?) {
        super.init(frame: .zero)
        var views: [NSView] = [NSTextField.label(info, font: Theme.smallFont, color: .secondaryLabelColor), spacer()]
        if let a = action, let fn {
            let b = Button(title: a, handler: fn)
            b.bezelStyle = .inline
            b.controlSize = .small
            b.image = Icons.image("terminal", size: 12)
            b.imagePosition = .imageLeading
            views.append(b)
        }
        pin(hstack(views, spacing: 6))
    }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { Theme.s(22) }
}

final class ChipsView: FlippedView, MDBlockLike {
    private var buttons: [NSButton] = []
    init(_ items: [String], _ fn: @escaping (String) -> Void) {
        super.init(frame: .zero)
        for it in items {
            let b = Button(title: it) { fn(it) }
            b.bezelStyle = .recessed
            b.controlSize = .small
            b.image = Icons.image("table", size: 11)
            b.imagePosition = .imageLeading
            buttons.append(b)
            addSubview(b)
        }
    }
    required init?(coder: NSCoder) { fatalError() }
    private func flow(_ width: CGFloat, apply: Bool) -> CGFloat {
        var x: CGFloat = 0, y: CGFloat = 0
        let h = Theme.s(20)
        for b in buttons {
            let w = b.intrinsicContentSize.width
            if x > 0 && x + w > width { x = 0; y += h + 4 }
            if apply { b.frame = NSRect(x: x, y: y, width: w, height: h) }
            x += w + 6
        }
        return y + h
    }
    func measure(width: CGFloat) -> CGFloat { flow(width, apply: false) }
    override func layout() { super.layout(); _ = flow(bounds.width, apply: true) }
}

// MARK: - 待处理的交互：审批、提问、重复调用

/// 写入审批（完整 SQL、预计影响、涉及的表与表结构、生产标记）、重复调用确认、向用户提问（网页版 InteractionCard.vue）。
final class InteractionCard: ColorView {
    private let it: JSON
    private let store: AgentStore
    private let note = NSTextField.input("", placeholder: "")
    private var answers: [Int: Set<String>] = [:]
    private var others: [Int: NSTextField] = [:]
    private var rejecting = false
    private let stack = NSStackView()

    init(_ it: JSON, store: AgentStore) {
        self.it = it
        self.store = store
        super.init(frame: .zero)
        color = NSColor.textBackgroundColor
        borderColor = it["production"].boolValue ? Palette.color("prod_border") : Palette.color("accent").withAlphaComponent(0.5)
        cornerRadius = 8
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 6
        pin(stack, insets: NSEdgeInsets(top: 10, left: 10, bottom: 10, right: 10))
        build()
    }
    required init?(coder: NSCoder) { fatalError() }

    private func put(_ v: NSView) {
        stack.addArrangedSubview(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        v.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
    }

    private func build() {
        stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        switch it["kind"].str {
        case "approval": buildApproval()
        case "doom_loop": buildDoom()
        default: buildQuestion()
        }
    }

    private func header(_ icon: String, _ title: String, badges: [NSView] = [], info: String? = nil) -> NSView {
        var v: [NSView] = [NSImageView(image: Icons.image(icon, size: 15)), NSTextField.label(title, font: Theme.boldFont)] + badges + [spacer()]
        if let i = info, !i.isEmpty { v.append(InfoButton(i)) }
        return hstack(v, spacing: 6)
    }

    private func buildApproval() {
        var badges: [NSView] = []
        if it["production"].boolValue { badges.append(Badge(tr("agent.approve.prod"), color: Palette.color("danger"))) }
        if !it["class"].str.isEmpty { badges.append(Badge(tr("agent.approve.class." + it["class"].str))) }
        put(header("shield", tr("agent.approve.title"), badges: badges, info: it["reason"].string))
        put(NSTextField.label(it["connection_name"].str + (it["db"].str.isEmpty ? "" : " · " + it["db"].str), font: Theme.smallFont, color: .secondaryLabelColor))
        if let e = it["explanation"].string, !e.isEmpty { put(NSTextField.wrapping(e, font: Theme.font, width: 320)) }
        let lang = it["driver"].str == "sqlite" ? "sql:sqlite" : (it["driver"].str == "postgres" ? "sql:postgres" : "sql:mysql")
        let code = CodeBlockView(code: it["sql"].str, language: lang, maxHeight: 240)
        code.translatesAutoresizingMaskIntoConstraints = false
        code.heightAnchor.constraint(equalToConstant: code.measure(width: 320)).isActive = true
        put(code)
        if let d = it["dangerous"].string, !d.isEmpty { put(hstack([NSImageView(image: Icons.image("warning", size: 13, color: Palette.color("warning"))), NSTextField.wrapping(d, font: Theme.smallFont, color: Palette.color("warning"), width: 300)], spacing: 4)) }
        if let e = it["estimate"].string, !e.isEmpty { put(NSTextField.wrapping(e, font: Theme.smallFont, color: .secondaryLabelColor, width: 320)) }
        let tables = it["tables"].arrayValue.map { t -> String in t.isString ? t.str : [t["database"].str, t["table"].str].filter { !$0.isEmpty }.joined(separator: ".") }
        if !tables.isEmpty { put(NSTextField.wrapping(tr("agent.approve.tables") + "：" + tables.joined(separator: ", "), font: Theme.smallFont, color: .secondaryLabelColor, width: 320)) }
        if rejecting {
            note.placeholderString = tr("agent.approve.rejectHint")
            put(note)
            let rej = Button(title: note.stringValue.isEmpty ? tr("agent.approve.rejectStop") : tr("agent.approve.rejectWithNote")) { [weak self] in self?.reply("reject") }
            let cancel = Button(title: tr("common.cancel")) { [weak self] in self?.rejecting = false; self?.build() }
            put(hstack([rej, cancel, spacer()], spacing: 6))
        } else {
            let once = Button(title: tr("agent.approve.once"), primary: false) { [weak self] in self?.reply("once") }
            once.bezelColor = Palette.color("accent")
            let always = Button(title: tr("agent.approve.always")) { [weak self] in self?.reply("always") }
            let reject = Button(title: tr("agent.approve.reject")) { [weak self] in self?.rejecting = true; self?.build() }
            for b in [once, always, reject] { b.controlSize = .small }
            put(hstack([once, always, spacer(), reject], spacing: 6))
        }
    }

    private func buildDoom() {
        put(header("refresh", tr("agent.doom.title")))
        put(NSTextField.wrapping(tr("agent.doom.desc", ["tool": it["tool"].str]), font: Theme.smallFont, color: .secondaryLabelColor, width: 320))
        let code = CodeBlockView(code: it["args"].pretty(), language: "es", maxHeight: 140)
        code.translatesAutoresizingMaskIntoConstraints = false
        code.heightAnchor.constraint(equalToConstant: code.measure(width: 320)).isActive = true
        put(code)
        if rejecting {
            note.placeholderString = tr("agent.doom.rejectHint")
            put(note)
        }
        let cont = Button(title: tr("agent.doom.continue")) { [weak self] in self?.reply("once") }
        let stop = Button(title: tr("agent.doom.stop")) { [weak self] in
            guard let self else { return }
            if self.rejecting { self.reply("reject") } else { self.rejecting = true; self.build() }
        }
        for b in [cont, stop] { b.controlSize = .small }
        put(hstack([cont, spacer(), stop], spacing: 6))
    }

    private func buildQuestion() {
        put(header("question", tr("agent.ask.title")))
        for (i, q) in it["questions"].arrayValue.enumerated() {
            let head = q["header"].string.map { $0 + "：" } ?? ""
            put(NSTextField.wrapping(head + q["question"].str, font: Theme.font, width: 320))
            let multiple = q["multiple"].boolValue
            for o in q["options"].arrayValue {
                let label = o["label"].str
                let b = multiple ? NSButton(checkboxWithTitle: label, target: nil, action: nil) : NSButton(radioButtonWithTitle: label, target: nil, action: nil)
                b.toolTip = o["description"].string
                let t = ClosureTarget { [weak self, weak b] in
                    guard let self, let b else { return }
                    var set = self.answers[i] ?? []
                    if multiple { if b.state == .on { set.insert(label) } else { set.remove(label) } } else { set = b.state == .on ? [label] : [] }
                    self.answers[i] = set
                }
                objc_setAssociatedObject(b, &FieldWatcher.key, t, .OBJC_ASSOCIATION_RETAIN)
                b.target = t
                b.action = #selector(ClosureTarget.fire(_:))
                put(b)
                if let d = o["description"].string, !d.isEmpty { put(NSTextField.label("    " + d, font: Theme.smallFont, color: .tertiaryLabelColor)) }
            }
            let other = NSTextField.input("", placeholder: q["options"].arrayValue.isEmpty ? tr("agent.ask.input") : tr("agent.ask.other"))
            others[i] = other
            put(other)
        }
        let submit = Button(title: tr("agent.ask.submit"), primary: false) { [weak self] in self?.answer() }
        submit.controlSize = .small
        put(hstack([spacer(), submit], spacing: 6))
    }

    private func reply(_ r: String) {
        Task {
            do { try await store.respond(it["id"].str, reply: r, message: r == "reject" ? note.stringValue.trimmingCharacters(in: .whitespaces) : "") } catch { Toast.error(error, in: window) }
        }
    }

    private func answer() {
        let qs = it["questions"].arrayValue
        var list: [JSON] = []
        for (i, q) in qs.enumerated() {
            var vals = Array(answers[i] ?? [])
            let o = others[i]?.stringValue.trimmingCharacters(in: .whitespaces) ?? ""
            if !o.isEmpty { vals.append(o) }
            if vals.isEmpty { Toast.show(tr("agent.ask.input"), kind: "error", in: window); return }
            list.append(q["multiple"].boolValue ? JSON(vals) : JSON(vals.joined(separator: "；")))
        }
        Task {
            do { try await store.respond(it["id"].str, reply: "once", answers: .array(list)) } catch { Toast.error(error, in: window) }
        }
    }
}

// MARK: - 上下文用量圆环

final class UsageRing: NSView {
    var pct: Double = 0 { didSet { needsDisplay = true } }
    override var intrinsicContentSize: NSSize { NSSize(width: 16, height: 16) }
    override func draw(_ dirtyRect: NSRect) {
        let r = bounds.insetBy(dx: 2, dy: 2)
        let c = NSPoint(x: r.midX, y: r.midY)
        let rad = r.width / 2
        NSColor.quaternaryLabelColor.setStroke()
        let bg = NSBezierPath(ovalIn: r)
        bg.lineWidth = 2.2
        bg.stroke()
        guard pct > 0 else { return }
        let col = pct > 85 ? Palette.color("danger") : (pct > 65 ? Palette.color("warning") : Palette.color("accent"))
        col.setStroke()
        let p = NSBezierPath()
        p.appendArc(withCenter: c, radius: rad, startAngle: 90, endAngle: 90 - CGFloat(min(100, pct)) * 3.6, clockwise: true)
        p.lineWidth = 2.2
        p.lineCapStyle = .round
        p.stroke()
    }
}
