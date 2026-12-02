import AppKit

/// Markdown 原生渲染：核心 md.parse 的 blocks（docs/desktop.md §8.7）→ 原生视图。
/// 段落/标题/列表/引用/代码块（核心给的词法着色）/表格/分隔线；mermaid 与 lemi 引用块嵌入绘制视图或结果表。
public struct MarkdownContext {
    public var server: String
    public var workspace: String
    /// 报告的数据快照 {charts, tables, diagrams}（按引用 ID）：有它时引用块只从快照取，不再现取（同网页版 LemiBlock）
    public var snapshot: JSON?
    public init(server: String, workspace: String, snapshot: JSON? = nil) { self.server = server; self.workspace = workspace; self.snapshot = snapshot }
}

/// 可按宽度量高的块视图。
@MainActor protocol MDBlock: NSView {
    func measure(width: CGFloat) -> CGFloat
}

public final class MarkdownView: FlippedView, MDBlock {
    public var context: MarkdownContext?
    /// 异步内容（图表、图、结果表）加载完、高度变了
    public var onHeightChange: (() -> Void)?
    private var blockViews: [NSView & MDBlock] = []
    private var cache: [String: NSView & MDBlock] = [:]
    private var parseSeq = 0
    private var lastText = ""
    private var lastWidth: CGFloat = 0
    var compact = false

    public init(context: MarkdownContext? = nil) {
        self.context = context
        super.init(frame: .zero)
    }
    public required init?(coder: NSCoder) { fatalError() }

    /// 解析并显示 Markdown 文本（流式输出时由调用方按约 100 ms 节流调用）。
    public func setMarkdown(_ text: String) {
        guard text != lastText else { return }
        lastText = text
        parseSeq += 1
        let seq = parseSeq
        Task { @MainActor [weak self] in
            do {
                let r = try await Core.shared.call("md.parse", ["text": JSON(text), "lang_tokens": true])
                guard let self, self.parseSeq == seq else { return }
                self.setBlocks(r["blocks"].arrayValue)
            } catch {
                guard let self, self.parseSeq == seq else { return }
                // 核心不可用时按纯文本段落显示，不丢内容
                self.setBlocks([["t": "p", "inl": [["t": "text", "s": JSON(text)]]]])
            }
        }
    }

    public func setBlocks(_ blocks: [JSON]) {
        var used = Set<String>()
        var views: [NSView & MDBlock] = []
        for (i, b) in blocks.enumerated() {
            if let v = makeBlock(b, index: i, used: &used) { views.append(v) }
        }
        for v in blockViews where !views.contains(where: { $0 === v }) { v.removeFromSuperview() }
        for (k, v) in cache where !used.contains(k) { v.removeFromSuperview(); cache[k] = nil }
        blockViews = views
        for v in views where v.superview !== self { addSubview(v) }
        needsLayout = true
        onHeightChange?()
    }

    private func makeBlock(_ b: JSON, index: Int, used: inout Set<String>) -> (NSView & MDBlock)? {
        switch b["t"].str {
        case "h", "p":
            let v = MDText()
            v.setInlines(b["inl"].arrayValue, heading: b["t"].str == "h" ? (b["level"].int ?? 1) : 0, compact: compact)
            return v
        case "code":
            let key = "code:\(index):" + b["text"].str
            if let v = cache[key] { used.insert(key); return v }
            let v = MDCode(lang: b["lang"].str, text: b["text"].str, tokens: b["tokens"].arrayValue)
            cache[key] = v; used.insert(key)
            return v
        case "mermaid":
            let key = "mermaid:" + b["code"].str
            if let v = cache[key] { used.insert(key); return v }
            let v = MDScene(kind: "mermaid", id: "", code: b["code"].str, caption: "", context: context) { [weak self] in self?.childChanged() }
            cache[key] = v; used.insert(key)
            return v
        case "lemi":
            let id = b["id"].str
            guard !id.isEmpty else { return nil } // 还没写完 ID 的半截引用块不渲染（同网页版）
            let kind = b["kind"].str
            let key = "lemi:\(kind):\(id)"
            if let v = cache[key] { used.insert(key); return v }
            let v: NSView & MDBlock
            if kind == "table" {
                v = MDResultTable(resultID: id, caption: b["caption"].str, context: context) { [weak self] in self?.childChanged() }
            } else {
                v = MDScene(kind: kind, id: id, code: "", caption: b["caption"].str, context: context) { [weak self] in self?.childChanged() }
            }
            cache[key] = v; used.insert(key)
            return v
        case "ul", "ol":
            let v = MDList(ordered: b["t"].str == "ol", start: b["start"].int ?? 1, items: b["items"].arrayValue, context: context) { [weak self] in self?.childChanged() }
            return v
        case "quote":
            return MDQuote(blocks: b["blocks"].arrayValue, context: context) { [weak self] in self?.childChanged() }
        case "table":
            return MDTable(b)
        case "hr":
            return MDRule()
        default:
            return nil
        }
    }

    private func childChanged() {
        needsLayout = true
        onHeightChange?()
    }

    private var gap: CGFloat { Theme.s(compact ? 6 : 9) }

    func measure(width: CGFloat) -> CGFloat {
        var h: CGFloat = 0
        for (i, v) in blockViews.enumerated() {
            if i > 0 { h += gap }
            h += v.measure(width: width)
        }
        return ceil(h)
    }

    public func height(forWidth w: CGFloat) -> CGFloat { measure(width: w) }

    public override func layout() {
        super.layout()
        var y: CGFloat = 0
        let w = bounds.width
        for (i, v) in blockViews.enumerated() {
            if i > 0 { y += gap }
            let h = v.measure(width: w)
            v.frame = NSRect(x: 0, y: y, width: w, height: h)
            y += h
        }
    }
}

// MARK: - 行内 → 富文本

enum MDInline {
    static func attributed(_ inl: [JSON], font: NSFont, color: NSColor = .labelColor) -> NSAttributedString {
        let out = NSMutableAttributedString()
        append(inl, into: out, font: font, color: color, strike: false, link: nil)
        return out
    }

    private static func append(_ inl: [JSON], into out: NSMutableAttributedString, font: NSFont, color: NSColor, strike: Bool, link: URL?, italic: Bool = false) {
        let fm = NSFontManager.shared
        for n in inl {
            switch n["t"].str {
            case "text":
                var a: [NSAttributedString.Key: Any] = [.font: font, .foregroundColor: link != nil ? Palette.color("accent") : color]
                if strike { a[.strikethroughStyle] = NSUnderlineStyle.single.rawValue }
                // 斜体用倾斜：中文字体没有斜体字形，系统斜体对中文无效（网页版是浏览器合成的倾斜）
                if italic { a[.obliqueness] = 0.18 }
                if let l = link { a[.link] = l }
                out.append(NSAttributedString(string: n["s"].str, attributes: a))
            case "b": append(n["inl"].arrayValue, into: out, font: fm.convert(font, toHaveTrait: .boldFontMask), color: color, strike: strike, link: link, italic: italic)
            case "i": append(n["inl"].arrayValue, into: out, font: font, color: color, strike: strike, link: link, italic: true)
            case "del": append(n["inl"].arrayValue, into: out, font: font, color: color, strike: true, link: link, italic: italic)
            case "code":
                out.append(NSAttributedString(string: n["s"].str, attributes: [
                    .font: NSFont.monospacedSystemFont(ofSize: font.pointSize * 0.92, weight: .regular),
                    .foregroundColor: Palette.color("syntax.string"),
                    .backgroundColor: NSColor.labelColor.withAlphaComponent(0.06),
                ]))
            case "a":
                let href = n["href"].str
                let ok = ["http://", "https://", "mailto:"].contains { href.lowercased().hasPrefix($0) }
                append(n["inl"].arrayValue, into: out, font: font, color: color, strike: strike, link: ok ? URL(string: href) : nil, italic: italic)
            case "br":
                out.append(NSAttributedString(string: "\n", attributes: [.font: font]))
            default:
                if let s = n["s"].string { out.append(NSAttributedString(string: s, attributes: [.font: font, .foregroundColor: color])) }
            }
        }
    }
}

// MARK: - 段落与标题

final class MDText: NSTextView, MDBlock, NSTextViewDelegate {
    init() {
        let storage = NSTextStorage()
        let lm = NSLayoutManager()
        storage.addLayoutManager(lm)
        let tc = NSTextContainer(size: NSSize(width: 100, height: CGFloat.greatestFiniteMagnitude))
        tc.lineFragmentPadding = 0
        lm.addTextContainer(tc)
        super.init(frame: .zero, textContainer: tc)
        isEditable = false
        isSelectable = true
        drawsBackground = false
        textContainerInset = .zero
        isVerticallyResizable = false
        isHorizontallyResizable = false
        delegate = self
        linkTextAttributes = [.foregroundColor: Palette.color("accent"), .underlineStyle: NSUnderlineStyle.single.rawValue, .cursor: NSCursor.pointingHand]
    }
    override init(frame: NSRect, textContainer: NSTextContainer?) { super.init(frame: frame, textContainer: textContainer) }
    required init?(coder: NSCoder) { fatalError() }

    func setInlines(_ inl: [JSON], heading level: Int, compact: Bool) {
        let base = Theme.uiSize
        let font: NSFont
        switch level {
        case 1: font = .systemFont(ofSize: base * (compact ? 1.3 : 1.5), weight: .bold)
        case 2: font = .systemFont(ofSize: base * (compact ? 1.18 : 1.3), weight: .bold)
        case 3: font = .systemFont(ofSize: base * 1.12, weight: .semibold)
        case 4, 5, 6: font = .systemFont(ofSize: base, weight: .semibold)
        default: font = .systemFont(ofSize: base)
        }
        let a = NSMutableAttributedString(attributedString: MDInline.attributed(inl, font: font))
        let p = NSMutableParagraphStyle()
        p.lineSpacing = Theme.s(2.5)
        a.addAttribute(.paragraphStyle, value: p, range: NSRange(location: 0, length: a.length))
        textStorage?.setAttributedString(a)
    }

    func setAttributed(_ a: NSAttributedString) { textStorage?.setAttributedString(a) }

    func measure(width: CGFloat) -> CGFloat {
        guard let lm = layoutManager, let tc = textContainer else { return 0 }
        tc.containerSize = NSSize(width: max(10, width), height: CGFloat.greatestFiniteMagnitude)
        lm.ensureLayout(for: tc)
        return ceil(lm.usedRect(for: tc).height)
    }

    func textView(_ textView: NSTextView, clickedOnLink link: Any, at charIndex: Int) -> Bool {
        if let u = link as? URL, ["http", "https", "mailto"].contains(u.scheme?.lowercased() ?? "") { NSWorkspace.shared.open(u) }
        return true
    }
}

// MARK: - 代码块

final class MDCode: ColorView, MDBlock {
    private let text = MDText()
    private let header: NSStackView
    private let lang: String

    init(lang: String, text src: String, tokens: [JSON]) {
        self.lang = lang
        let langLabel = NSTextField.label(lang.isEmpty ? "" : lang, font: Theme.font(10.5, .medium), color: .tertiaryLabelColor)
        let copy = IconButton(icon: "copy", tooltip: tr("common.copy"), size: 13) {
            Clipboard.copy(src)
            Toast.show(tr("common.copied"))
        }
        header = hstack([langLabel, spacer(), copy], spacing: 4)
        super.init(frame: .zero)
        color = NSColor.labelColor.withAlphaComponent(0.035)
        borderColor = NSColor.separatorColor
        cornerRadius = 6
        let font = Theme.mono(11.5)
        let a = NSMutableAttributedString(string: src, attributes: [.font: font, .foregroundColor: NSColor.labelColor])
        let n = (src as NSString).length
        for t in tokens {
            let x = t.arrayValue
            guard x.count >= 3, let s = x[0].int, let l = x[1].int, s >= 0, l > 0, s + l <= n else { continue }
            let type = x[2].str
            if type == "ident" || type == "punct" { continue }
            a.addAttribute(.foregroundColor, value: Palette.syntax(type), range: NSRange(location: s, length: l))
        }
        text.setAttributed(a)
        addSubview(header)
        addSubview(text)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var pad: CGFloat { Theme.s(10) }
    private var headerH: CGFloat { Theme.s(20) }

    func measure(width: CGFloat) -> CGFloat {
        text.measure(width: width - pad * 2) + headerH + pad
    }

    override func layout() {
        super.layout()
        header.frame = NSRect(x: pad, y: 2, width: bounds.width - pad * 2 + 4, height: headerH)
        let h = text.measure(width: bounds.width - pad * 2)
        text.frame = NSRect(x: pad, y: headerH, width: bounds.width - pad * 2, height: h)
    }
}

// MARK: - 列表、引用、分隔线

final class MDList: FlippedView, MDBlock {
    private var rows: [(marker: NSView, body: MarkdownView)] = []
    private let markerW: CGFloat

    init(ordered: Bool, start: Int, items: [JSON], context: MarkdownContext?, onChange: @escaping () -> Void) {
        markerW = Theme.s(ordered ? 24 : 16)
        super.init(frame: .zero)
        for (i, it) in items.enumerated() {
            let marker: NSView
            if let checked = it["checked"].bool {
                let b = NSButton(checkboxWithTitle: "", target: nil, action: nil)
                b.state = checked ? .on : .off
                b.isEnabled = false
                marker = b
            } else {
                marker = NSTextField.label(ordered ? "\(start + i)." : "•", font: Theme.font, color: .secondaryLabelColor)
            }
            let body = MarkdownView(context: context)
            body.compact = true
            body.onHeightChange = onChange
            body.setBlocks(it["blocks"].arrayValue)
            addSubview(marker)
            addSubview(body)
            rows.append((marker, body))
        }
    }
    required init?(coder: NSCoder) { fatalError() }

    func measure(width: CGFloat) -> CGFloat {
        var h: CGFloat = 0
        for (i, r) in rows.enumerated() { if i > 0 { h += Theme.s(3) }; h += max(Theme.s(16), r.body.measure(width: width - markerW)) }
        return h
    }

    override func layout() {
        super.layout()
        var y: CGFloat = 0
        for (i, r) in rows.enumerated() {
            if i > 0 { y += Theme.s(3) }
            let h = max(Theme.s(16), r.body.measure(width: bounds.width - markerW))
            r.marker.frame = NSRect(x: 0, y: y, width: markerW, height: Theme.s(17))
            r.body.frame = NSRect(x: markerW, y: y, width: bounds.width - markerW, height: h)
            y += h
        }
    }
}

final class MDQuote: FlippedView, MDBlock {
    private let body: MarkdownView
    private let bar = ColorView(color: .tertiaryLabelColor)
    init(blocks: [JSON], context: MarkdownContext?, onChange: @escaping () -> Void) {
        body = MarkdownView(context: context)
        super.init(frame: .zero)
        body.compact = true
        body.onHeightChange = onChange
        body.setBlocks(blocks)
        addSubview(bar)
        addSubview(body)
    }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { body.measure(width: width - 14) }
    override func layout() {
        super.layout()
        bar.frame = NSRect(x: 0, y: 0, width: 3, height: bounds.height)
        body.frame = NSRect(x: 14, y: 0, width: bounds.width - 14, height: bounds.height)
    }
}

final class MDRule: ColorView, MDBlock {
    init() { super.init(frame: .zero); color = .separatorColor }
    required init?(coder: NSCoder) { fatalError() }
    func measure(width: CGFloat) -> CGFloat { 1 }
}

// MARK: - 表格（GFM）

final class MDTable: FlippedView, MDBlock {
    private let head: [NSAttributedString]
    private let rows: [[NSAttributedString]]
    private let align: [String]
    private var colW: [CGFloat] = []
    private var rowH: [CGFloat] = []

    init(_ b: JSON) {
        let f = Theme.font, bf = Theme.boldFont
        head = b["head"].arrayValue.map { MDInline.attributed($0.arrayValue, font: bf) }
        rows = b["rows"].arrayValue.map { $0.arrayValue.map { MDInline.attributed($0.arrayValue, font: f) } }
        align = b["align"].stringArray
        super.init(frame: .zero)
    }
    required init?(coder: NSCoder) { fatalError() }

    private let pad: CGFloat = 8

    func measure(width: CGFloat) -> CGFloat {
        let n = max(head.count, rows.map { $0.count }.max() ?? 0)
        guard n > 0 else { return 0 }
        var natural = [CGFloat](repeating: 30, count: n)
        for r in [head] + rows { for (i, c) in r.enumerated() where i < n { natural[i] = max(natural[i], min(320, c.size().width + pad * 2)) } }
        let total = natural.reduce(0, +)
        colW = total > width ? natural.map { max(40, $0 * width / total) } : natural
        rowH = ([head] + rows).map { r in
            var h: CGFloat = Theme.s(16)
            for (i, c) in r.enumerated() where i < n {
                h = max(h, c.boundingRect(with: NSSize(width: colW[i] - pad * 2, height: 10000), options: [.usesLineFragmentOrigin, .usesFontLeading]).height)
            }
            return ceil(h) + 8
        }
        return rowH.reduce(0, +) + 1
    }

    override func draw(_ dirtyRect: NSRect) {
        if colW.isEmpty { _ = measure(width: bounds.width) }
        let all = [head] + rows
        var y: CGFloat = 0
        let line = NSColor.separatorColor
        for (ri, r) in all.enumerated() {
            let h = ri < rowH.count ? rowH[ri] : 20
            if ri == 0 { NSColor.labelColor.withAlphaComponent(0.04).setFill(); NSRect(x: 0, y: 0, width: colW.reduce(0, +), height: h).fill() }
            var x: CGFloat = 0
            for (ci, w) in colW.enumerated() {
                if ci < r.count {
                    let c = r[ci]
                    let tw = c.boundingRect(with: NSSize(width: w - pad * 2, height: 10000), options: [.usesLineFragmentOrigin]).width
                    var tx = x + pad
                    let a = ci < align.count ? align[ci] : "l"
                    if a == "c" { tx = x + (w - tw) / 2 } else if a == "r" { tx = x + w - pad - tw }
                    c.draw(with: NSRect(x: tx, y: y + 4, width: w - pad * 2, height: h - 8), options: [.usesLineFragmentOrigin, .usesFontLeading])
                }
                x += w
            }
            line.setFill()
            NSRect(x: 0, y: y + h - 0.5, width: x, height: 1).fill()
            y += h
        }
        let tw = colW.reduce(0, +)
        line.setStroke()
        let border = NSBezierPath(rect: NSRect(x: 0.5, y: 0.5, width: tw - 1, height: y - 0.5))
        border.lineWidth = 1
        border.stroke()
        var x: CGFloat = 0
        for w in colW.dropLast() { x += w; line.setFill(); NSRect(x: x, y: 0, width: 1, height: y).fill() }
    }

    override func layout() { super.layout(); _ = measure(width: bounds.width); needsDisplay = true }
}

// MARK: - 图表、Mermaid、lemi 图引用块

final class MDScene: FlippedView, MDBlock {
    private let sceneView = SceneView(fit: .fitWidth)
    private let caption: NSTextField
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let kind: String, id: String, code: String
    private let context: MarkdownContext?
    private let onChange: () -> Void
    private var chart: JSON = .null
    private var state: JSON = .null
    private var lastWidth: CGFloat = 0
    private var loaded = false

    init(kind: String, id: String, code: String, caption: String, context: MarkdownContext?, onChange: @escaping () -> Void) {
        self.kind = kind; self.id = id; self.code = code; self.context = context; self.onChange = onChange
        self.caption = NSTextField.label(caption, font: Theme.smallFont, color: .secondaryLabelColor)
        super.init(frame: .zero)
        addSubview(sceneView)
        addSubview(self.caption)
        addSubview(status)
        status.stringValue = tr("common.loading")
        sceneView.onAct = { [weak self] act in self?.act(act) }
        sceneView.onCamera = { [weak self] cam in self?.renderChart(camera: cam) }
        sceneView.menu = NSMenu(items: [menuItem(tr("mac.scene.exportPNG"), icon: "image") { [weak self] in self?.exportPNG() }])
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 按自己所在的外观出图（离屏自测时窗口外观与系统外观可能不同）。
    private var theme: String { effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? "dark" : "light" }
    private var renderedTheme = ""

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        // 深浅色变了：图表与图按新主题重画
        guard loaded, !renderedTheme.isEmpty, renderedTheme != theme else { return }
        if kind == "mermaid" || chart["kind"].str == "mermaid" || kind == "diagram" {
            let c = kind == "mermaid" ? code : (chart["code"].string ?? chart["diagram"]["code"].str)
            Task { @MainActor [weak self] in try? await self?.renderMermaid(c, width: self?.lastWidth ?? 480) }
        } else if !chart.isNull {
            renderChart(camera: nil)
        }
    }

    private func load(width: CGFloat) {
        loaded = true
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                switch self.kind {
                case "mermaid":
                    try await self.renderMermaid(self.code, width: width)
                default:
                    guard let ctx = self.context else {
                        // 没有服务器上下文（例如离线查看）：引用的内容取不到，同网页版显示「内容缺失」
                        self.status.stringValue = tr("agent.block.missing")
                        self.onChange()
                        return
                    }
                    if let snap = ctx.snapshot {
                        // 报告：只用保存时的快照
                        let c = snap[self.kind == "diagram" ? "diagrams" : "charts"][self.id]
                        guard c.isObject else {
                            self.status.stringValue = tr("agent.block.missing")
                            self.onChange()
                            return
                        }
                        self.chart = c
                    } else {
                        let r = try await API.get(ctx.server, "/charts/\(self.id)")
                        self.chart = r["chart"]
                    }
                    if self.chart["kind"].str == "mermaid" || self.kind == "diagram" {
                        try await self.renderMermaid(self.chart["code"].string ?? self.chart["diagram"]["code"].str, width: width)
                    } else {
                        if self.caption.stringValue.isEmpty { self.caption.stringValue = self.chart["title"].str }
                        self.renderChart(camera: nil)
                    }
                }
            } catch {
                self.status.stringValue = errorText(error)
                self.status.textColor = Palette.color("danger")
                self.onChange()
            }
        }
    }

    private func renderMermaid(_ code: String, width: CGFloat) async throws {
        let t = theme
        let r = try await Core.shared.call("render.mermaid", ["code": JSON(code), "theme": JSON(t), "max_width": JSON(Double(max(200, width)))])
        renderedTheme = t
        sceneView.scene = Scene(r["scene"])
        status.stringValue = r["error"].isNull ? "" : r["error"]["message"].str
        onChange()
    }

    private func renderChart(camera: JSON?) {
        let w = max(240, lastWidth > 0 ? lastWidth : 480)
        let t = theme
        var p: JSON = ["chart": chart, "width": JSON(Double(w)), "height": JSON(Double(min(380, max(220, w * 0.56)))), "theme": JSON(t)]
        if !state.arrayValue.isEmpty { p["state"] = state }
        if let c = camera { p["camera"] = c }
        Task { @MainActor [weak self] in
            do {
                let r = try await Core.shared.call("render.chart", p)
                guard let self else { return }
                self.renderedTheme = t
                self.sceneView.scene = Scene(r["scene"])
                self.status.stringValue = ""
                self.onChange()
            } catch { self?.status.stringValue = errorText(error); self?.onChange() }
        }
    }

    /// 图例开关等：按点击顺序累积动作，原样作为下一次渲染请求的 state（核心依次重放，同一项点两次即恢复；§8.5）。
    private func act(_ a: JSON) {
        state = .array(state.arrayValue + [a])
        if kind != "mermaid" && kind != "diagram" { renderChart(camera: nil) }
    }

    private func exportPNG() {
        guard let s = sceneView.scene, let data = s.png(), let w = window else { return }
        let panel = NSSavePanel()
        panel.nameFieldStringValue = (caption.stringValue.isEmpty ? (id.isEmpty ? "diagram" : id) : caption.stringValue) + ".png"
        panel.beginSheetModal(for: w) { r in
            // PNG 由界面画到位图后自己保存（docs/desktop.md §8.5）
            guard r == .OK, let url = panel.url else { return }
            try? data.write(to: url, options: .atomic)
        }
    }

    func measure(width: CGFloat) -> CGFloat {
        if !loaded || (kind != "mermaid" && kind != "diagram" && abs(width - lastWidth) > 40 && !chart.isNull) {
            lastWidth = width
            if !loaded { load(width: width) } else { renderChart(camera: nil) }
        }
        lastWidth = width
        // 还在加载时先占一块位置；取不到（缺失、出错）只留提示文字那一行
        let loading = status.stringValue == tr("common.loading")
        var h = sceneView.scene == nil ? (loading ? Theme.s(60) : 0) : sceneView.height(forWidth: width)
        if !status.stringValue.isEmpty { h += Theme.s(18) }
        if !caption.stringValue.isEmpty { h += Theme.s(18) }
        return ceil(h)
    }

    override func layout() {
        super.layout()
        let w = bounds.width
        let sh = sceneView.scene == nil ? 0 : sceneView.height(forWidth: w)
        sceneView.frame = NSRect(x: 0, y: 0, width: w, height: sh)
        var y = sh
        if !status.stringValue.isEmpty { status.frame = NSRect(x: 0, y: y + 2, width: w, height: Theme.s(16)); y += Theme.s(18) } else { status.frame = .zero }
        caption.frame = caption.stringValue.isEmpty ? .zero : NSRect(x: 0, y: y + 2, width: w, height: Theme.s(16))
        caption.alignment = .center
    }
}

/// lemi-table 引用块：取智能体结果集显示成只读小表格。
final class MDResultTable: FlippedView, MDBlock {
    private let grid = DataGridView()
    private let caption: NSTextField
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private var rows = 0
    private var loaded = false
    private let resultID: String
    private let context: MarkdownContext?
    private let onChange: () -> Void

    init(resultID: String, caption: String, context: MarkdownContext?, onChange: @escaping () -> Void) {
        self.resultID = resultID; self.context = context; self.onChange = onChange
        self.caption = NSTextField.label(caption, font: Theme.smallFont, color: .secondaryLabelColor)
        super.init(frame: .zero)
        addSubview(grid); addSubview(self.caption); addSubview(status)
        grid.hidesSelectionWhenInactive = true
        status.stringValue = tr("common.loading")
    }
    required init?(coder: NSCoder) { fatalError() }

    private func load() {
        loaded = true
        guard let ctx = context else {
            status.stringValue = tr("agent.block.missing")
            onChange()
            return
        }
        if let snap = ctx.snapshot {
            // 报告：表格数据来自保存时的快照 {title, columns, rows, total, truncated}
            let t = snap["tables"][resultID]
            if t.isObject {
                let cols = t["columns"].arrayValue.map { c -> ResultColumn in c.isString ? ResultColumn(name: c.str) : ResultColumn(c) }
                let rows = t["rows"].arrayValue.map { $0.arrayValue }
                self.rows = rows.count
                grid.setData(columns: cols, rows: rows)
                let total = t["total"].int ?? rows.count
                status.stringValue = total > rows.count ? tr("reports.firstRows", n: rows.count) : ""
                if caption.stringValue.isEmpty { caption.stringValue = t["title"].str }
            } else {
                status.stringValue = tr("reports.missingTable")
            }
            onChange()
            return
        }
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let r = try await API.get(ctx.server, "/agent/results/\(self.resultID)", ["offset": "0", "limit": "200"])
                let cols = r["columns"].arrayValue.map { c -> ResultColumn in c.isString ? ResultColumn(name: c.str) : ResultColumn(c) }
                let rows = r["rows"].arrayValue.map { $0.arrayValue }
                self.rows = rows.count
                self.grid.setData(columns: cols, rows: rows)
                let total = r["total"].int ?? rows.count
                self.status.stringValue = total > rows.count ? tr("mac.agent.rowsOf", ["n": String(rows.count), "total": String(total)]) : ""
            } catch {
                self.status.stringValue = errorText(error)
            }
            self.onChange()
        }
    }

    private var gridH: CGFloat { rows == 0 ? 0 : min(Theme.s(260), Theme.gridRowHeight * CGFloat(min(rows, 10) + 1) + Theme.s(8)) }

    func measure(width: CGFloat) -> CGFloat {
        if !loaded { load() }
        var h = gridH
        if !status.stringValue.isEmpty { h += Theme.s(18) }
        if !caption.stringValue.isEmpty { h += Theme.s(18) }
        return max(h, Theme.s(20))
    }

    override func layout() {
        super.layout()
        let w = bounds.width
        grid.frame = NSRect(x: 0, y: 0, width: w, height: gridH)
        var y = gridH
        if !status.stringValue.isEmpty { status.frame = NSRect(x: 0, y: y + 2, width: w, height: Theme.s(16)); y += Theme.s(18) } else { status.frame = .zero }
        caption.frame = caption.stringValue.isEmpty ? .zero : NSRect(x: 0, y: y + 2, width: w, height: Theme.s(16))
    }
}
