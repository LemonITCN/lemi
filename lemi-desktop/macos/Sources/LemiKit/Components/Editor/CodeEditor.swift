import AppKit

/// 代码编辑器（SQL 与其他查询语言）：NSTextView（TextKit 1）+ 行号 + 当前行 + 括号匹配 +
/// 核心 lang.tokens 节流着色 + lang.complete 补全弹窗 + lang.format 格式化 + 缩进与注释快捷键 + 系统查找替换栏。
public final class CodeEditor: NSView, NSTextViewDelegate {
    public let textView: CodeTextView
    public let scrollView = NSScrollView()
    private var ruler: LineNumberRuler?
    private let layoutManager = NSLayoutManager()
    private let storage = NSTextStorage()
    private let container: NSTextContainer

    /// 驱动的查询语言（sql:mysql / sql:sqlite / sql:postgres / mongo / redis / es）
    public var language: String = "sql:mysql" { didSet { if oldValue != language { scheduleHighlight(0) } } }
    /// 补全上下文：{server, connection_id, catalog?, db}；没有连接时返回 nil（不补全）
    public var completionContext: (() -> JSON?)?
    public var onChange: (() -> Void)?
    public var onSelectionChange: (() -> Void)?
    /// 单行输入（表格的 WHERE / ORDER BY 框）：回车时调用它而不是换行
    public var onSubmitLine: (() -> Void)?
    /// 补全时拼在文本前面的语句（例如 "SELECT * FROM t WHERE "），让核心按完整语句补全列名
    public var completionPrefix = ""
    /// 没有内容时显示的占位文字
    public var placeholder: String {
        get { textView.placeholder }
        set { textView.placeholder = newValue }
    }
    /// 只读查看（DDL、工具卡片里的 SQL）
    public var isEditable: Bool { get { textView.isEditable } set { textView.isEditable = newValue } }

    private var version = 0
    private var lineStarts: [Int] = [0]
    private let highlightDebounce = Debouncer(ms: 30)
    private var bracketRanges: [NSRange] = []
    lazy var completion = CompletionController(editor: self)
    lazy var signature = SignatureHint(editor: self)
    private let showLineNumbers: Bool

    public init(lineNumbers: Bool = true, editable: Bool = true) {
        container = NSTextContainer(size: NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude))
        storage.addLayoutManager(layoutManager)
        layoutManager.addTextContainer(container)
        textView = CodeTextView(frame: .zero, textContainer: container)
        showLineNumbers = lineNumbers
        super.init(frame: .zero)
        textView.editor = self
        textView.isEditable = editable
        textView.isSelectable = true
        textView.isRichText = false
        textView.importsGraphics = false
        textView.allowsUndo = true
        textView.usesFindBar = true
        textView.isIncrementalSearchingEnabled = true
        textView.isAutomaticQuoteSubstitutionEnabled = false
        textView.isAutomaticDashSubstitutionEnabled = false
        textView.isAutomaticTextReplacementEnabled = false
        textView.isAutomaticSpellingCorrectionEnabled = false
        textView.isContinuousSpellCheckingEnabled = false
        textView.isGrammarCheckingEnabled = false
        textView.smartInsertDeleteEnabled = false
        textView.drawsBackground = true
        textView.backgroundColor = .textBackgroundColor
        textView.textContainerInset = NSSize(width: 4, height: 6)
        textView.delegate = self
        textView.minSize = NSSize(width: 0, height: 0)
        textView.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        textView.isVerticallyResizable = true
        textView.autoresizingMask = [.width]
        textView.setAccessibilityLabel("SQL")
        scrollView.documentView = textView
        scrollView.hasVerticalScroller = true
        scrollView.borderType = .noBorder
        scrollView.drawsBackground = false
        scrollView.autohidesScrollers = true
        pin(scrollView)
        applySettings()
        Theme.changed.on(self) { [weak self] in self?.applySettings() }
        ClientSettings.shared.changed.on(self) { [weak self] in self?.applySettings() }
        Palette.changed.on(self) { [weak self] in self?.scheduleHighlight(0) }
        scrollView.contentView.postsBoundsChangedNotifications = true
        NotificationCenter.default.addObserver(forName: NSView.boundsDidChangeNotification, object: scrollView.contentView, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self else { return }
                self.ruler?.needsDisplay = true
                if (self.storage.length) > 200_000 { self.scheduleHighlight(60) }
            }
        }
    }

    public required init?(coder: NSCoder) { fatalError() }

    private func applySettings() {
        let st = ClientSettings.shared
        textView.font = Theme.editorFont
        textView.typingAttributes = [.font: Theme.editorFont, .foregroundColor: NSColor.labelColor]
        storage.beginEditing()
        storage.addAttributes([.font: Theme.editorFont], range: NSRange(location: 0, length: storage.length))
        storage.endEditing()
        let wrap = st.wordWrap
        container.widthTracksTextView = wrap
        textView.isHorizontallyResizable = !wrap
        scrollView.hasHorizontalScroller = !wrap
        if wrap {
            container.containerSize = NSSize(width: scrollView.contentSize.width, height: CGFloat.greatestFiniteMagnitude)
        } else {
            container.containerSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        }
        let p = NSMutableParagraphStyle()
        let spaceW = (" " as NSString).size(withAttributes: [.font: Theme.editorFont]).width
        p.defaultTabInterval = spaceW * CGFloat(st.tabSize)
        p.tabStops = []
        textView.defaultParagraphStyle = p
        if showLineNumbers && st.lineNumbers {
            if ruler == nil {
                let r = LineNumberRuler(editor: self)
                scrollView.verticalRulerView = r
                ruler = r
            }
            scrollView.hasVerticalRuler = true
            scrollView.rulersVisible = true
            ruler?.updateThickness()
        } else {
            scrollView.rulersVisible = false
        }
        scheduleHighlight(0)
    }

    // MARK: 文本

    public var string: String {
        get { textView.string }
        set {
            textView.string = newValue
            textChanged()
            scheduleHighlight(0)
        }
    }

    public var selectedRange: NSRange { textView.selectedRange() }
    public var selectedText: String { (textView.string as NSString).substring(with: textView.selectedRange()) }
    public var cursor: Int { textView.selectedRange().location }

    /// 可撤销地替换一段文字。
    public func replace(_ range: NSRange, with text: String, select: Bool = false) {
        guard textView.shouldChangeText(in: range, replacementString: text) else { return }
        storage.replaceCharacters(in: range, with: text)
        textView.didChangeText()
        if select { textView.setSelectedRange(NSRange(location: range.location, length: (text as NSString).length)) }
    }

    public func focus() { window?.makeFirstResponder(textView) }

    public func textDidChange(_ notification: Notification) {
        textChanged()
        scheduleHighlight(30)
        onChange?()
    }

    private func textChanged() {
        version += 1
        recomputeLines()
        ruler?.updateThickness()
        ruler?.needsDisplay = true
    }

    private func recomputeLines() {
        let ns = storage.string as NSString
        let n = ns.length
        var starts = [0]
        if n > 0 {
            var buf = [unichar](repeating: 0, count: n)
            ns.getCharacters(&buf, range: NSRange(location: 0, length: n))
            for i in 0..<n where buf[i] == 0x0A { starts.append(i + 1) }
        }
        lineStarts = starts
    }

    var lineCount: Int { lineStarts.count }

    /// 字符位置所在的行（从 0 开始）。
    func line(of index: Int) -> Int {
        var lo = 0, hi = lineStarts.count - 1
        while lo < hi {
            let mid = (lo + hi + 1) / 2
            if lineStarts[mid] <= index { lo = mid } else { hi = mid - 1 }
        }
        return lo
    }

    func lineStart(_ line: Int) -> Int { lineStarts[min(max(0, line), lineStarts.count - 1)] }

    // MARK: 着色（lang.tokens）

    public func scheduleHighlight(_ ms: Int) {
        if ms == 0 { highlight(); return }
        highlightDebounce.call { [weak self] in self?.highlight() }
    }

    private func highlight() {
        let v = version
        let text = storage.string
        var p: JSON = ["language": JSON(language), "text": JSON(text)]
        var range = NSRange(location: 0, length: storage.length)
        if storage.length > 200_000 {
            // 大文档只请求可见区域上下各 200 行
            let vis = layoutManager.glyphRange(forBoundingRect: scrollView.contentView.bounds, in: container)
            let cr = layoutManager.characterRange(forGlyphRange: vis, actualGlyphRange: nil)
            let l0 = max(0, line(of: cr.location) - 200), l1 = min(lineCount - 1, line(of: NSMaxRange(cr)) + 200)
            let from = lineStart(l0), to = l1 + 1 < lineCount ? lineStart(l1 + 1) : storage.length
            range = NSRange(location: from, length: to - from)
            p["from"] = JSON(from)
            p["to"] = JSON(to)
        }
        Task { @MainActor [weak self] in
            guard let r = try? await Core.shared.call("lang.tokens", p), let self, self.version == v else { return }
            self.apply(tokens: r["tokens"].arrayValue, in: range)
        }
    }

    private func apply(tokens: [JSON], in range: NSRange) {
        let n = storage.length
        let r = NSIntersectionRange(range, NSRange(location: 0, length: n))
        layoutManager.removeTemporaryAttribute(.foregroundColor, forCharacterRange: r)
        var colors: [String: NSColor] = [:]
        for t in tokens {
            let a = t.arrayValue
            guard a.count >= 3, let s = a[0].int, let l = a[1].int, l > 0, s >= 0, s + l <= n else { continue }
            let type = a[2].str
            if type == "ident" || type == "punct" { continue }
            let c = colors[type] ?? Palette.syntax(type)
            colors[type] = c
            layoutManager.addTemporaryAttribute(.foregroundColor, value: c, forCharacterRange: NSRange(location: s, length: l))
        }
        highlightBracket()
    }

    // MARK: 括号匹配

    public func textViewDidChangeSelection(_ notification: Notification) {
        highlightBracket()
        textView.needsDisplay = true
        signature.caretMoved()
        onSelectionChange?()
    }

    /// 括号配对的底色只在编辑框有焦点时显示（没在编辑的筛选框、只读的 SQL 不标）
    func highlightBracket() {
        for r in bracketRanges where NSMaxRange(r) <= storage.length {
            layoutManager.removeTemporaryAttribute(.backgroundColor, forCharacterRange: r)
        }
        bracketRanges = []
        guard textView.window?.firstResponder === textView else { return }
        let sel = textView.selectedRange()
        guard sel.length == 0 else { return }
        let ns = storage.string as NSString
        let pairs: [unichar: (unichar, Int)] = [40: (41, 1), 91: (93, 1), 123: (125, 1), 41: (40, -1), 93: (91, -1), 125: (123, -1)]
        var pos = -1
        if sel.location > 0, pairs[ns.character(at: sel.location - 1)] != nil { pos = sel.location - 1 } else if sel.location < ns.length, pairs[ns.character(at: sel.location)] != nil { pos = sel.location }
        guard pos >= 0, let (match, dir) = pairs[ns.character(at: pos)] else { return }
        let open = ns.character(at: pos)
        var depth = 0, i = pos, steps = 0
        while i >= 0 && i < ns.length && steps < 20000 {
            let c = ns.character(at: i)
            if c == open { depth += 1 } else if c == match { depth -= 1; if depth == 0 { break } }
            i += dir; steps += 1
        }
        guard i >= 0, i < ns.length, depth == 0 else { return }
        let color = Palette.color("accent").withAlphaComponent(0.25)
        for r in [NSRange(location: pos, length: 1), NSRange(location: i, length: 1)] {
            layoutManager.addTemporaryAttribute(.backgroundColor, value: color, forCharacterRange: r)
            bracketRanges.append(r)
        }
    }

    // MARK: 语句、格式化

    /// 光标所在语句（核心 lang.statement_at）。
    public func statementAtCursor() async -> NSRange? {
        let text = string
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        guard let r = try? await Core.shared.call("lang.statement_at", ["language": JSON(language), "text": JSON(text), "pos": JSON(cursor)]),
              r["found"].bool != false,
              let s = r["start"].int, let e = r["end"].int, e > s, e <= (text as NSString).length else { return nil }
        return NSRange(location: s, length: e - s)
    }

    /// 格式化选中部分（没有选中时整篇）。
    public func format() async throws {
        let sel = textView.selectedRange()
        let range = sel.length > 0 ? sel : NSRange(location: 0, length: storage.length)
        let src = (string as NSString).substring(with: range)
        // 缩进按编辑器设置（核心接受 1~8），关键字大写（同网页版）
        let indent = min(8, max(1, ClientSettings.shared.tabSize))
        let r = try await Core.shared.call("lang.format", ["language": JSON(language), "text": JSON(src), "keyword_case": "upper", "indent": JSON(indent)])
        if let out = r["text"].string, out != src { replace(range, with: out, select: sel.length > 0) }
    }

    // MARK: 缩进与注释

    private func selectedLineRange() -> NSRange {
        let ns = string as NSString
        return ns.lineRange(for: textView.selectedRange())
    }

    public func indent() {
        let unit = String(repeating: " ", count: ClientSettings.shared.tabSize)
        transformLines { unit + $0 }
    }

    public func outdent() {
        let n = ClientSettings.shared.tabSize
        transformLines { line in
            var k = 0
            for ch in line { if ch == " " && k < n { k += 1 } else if ch == "\t" && k == 0 { k = 1; break } else { break } }
            return String(line.dropFirst(k))
        }
    }

    public func toggleComment() {
        let prefix = lineCommentPrefix(language)
        let bare = prefix.trimmingCharacters(in: .whitespaces)
        let ns = string as NSString
        let lines = ns.substring(with: selectedLineRange()).components(separatedBy: "\n")
        let nonEmpty = lines.filter { !$0.trimmingCharacters(in: .whitespaces).isEmpty }
        let allCommented = !nonEmpty.isEmpty && nonEmpty.allSatisfy { $0.trimmingCharacters(in: .whitespaces).hasPrefix(bare) }
        transformLines { line in
            if line.trimmingCharacters(in: .whitespaces).isEmpty { return line }
            let indentPart = String(line.prefix { $0 == " " || $0 == "\t" })
            let rest = String(line.dropFirst(indentPart.count))
            if allCommented {
                if rest.hasPrefix(prefix) { return indentPart + String(rest.dropFirst(prefix.count)) }
                if rest.hasPrefix(bare) { return indentPart + String(rest.dropFirst(bare.count)) }
                return line
            }
            return indentPart + prefix + rest
        }
    }

    private func transformLines(_ f: (String) -> String) {
        let range = selectedLineRange()
        let ns = string as NSString
        var text = ns.substring(with: range)
        let trailingNewline = text.hasSuffix("\n")
        if trailingNewline { text.removeLast() }
        let out = text.components(separatedBy: "\n").map(f).joined(separator: "\n") + (trailingNewline ? "\n" : "")
        replace(range, with: out)
        textView.setSelectedRange(NSRange(location: range.location, length: (out as NSString).length - (trailingNewline ? 1 : 0)))
    }

    /// 回车时保留上一行的缩进。
    func insertNewlineWithIndent() {
        let ns = string as NSString
        let sel = textView.selectedRange()
        let lr = ns.lineRange(for: NSRange(location: sel.location, length: 0))
        let line = ns.substring(with: NSRange(location: lr.location, length: sel.location - lr.location))
        let indent = String(line.prefix { $0 == " " || $0 == "\t" })
        textView.insertText("\n" + indent, replacementRange: sel)
    }

    // MARK: 尺寸（嵌在卡片里时按内容定高）

    public func contentHeight(maxHeight: CGFloat) -> CGFloat {
        layoutManager.ensureLayout(for: container)
        let h = layoutManager.usedRect(for: container).height + textView.textContainerInset.height * 2 + 4
        return min(maxHeight, max(Theme.s(24), ceil(h)))
    }

    public func scrollToTop() { textView.scroll(.zero) }
}

/// 编辑器的 NSTextView：当前行底色、补全弹窗的按键、Tab 缩进、回车保留缩进。
public final class CodeTextView: NSTextView {
    weak var editor: CodeEditor?
    /// 没有内容时显示的占位文字（表格页的筛选框等）
    public var placeholder = "" { didSet { needsDisplay = true } }

    public override func didChangeText() {
        super.didChangeText()
        if !placeholder.isEmpty { needsDisplay = true }
    }

    public override func drawBackground(in rect: NSRect) {
        super.drawBackground(in: rect)
        if string.isEmpty, !placeholder.isEmpty {
            let a: [NSAttributedString.Key: Any] = [.font: font ?? Theme.editorFont, .foregroundColor: NSColor.placeholderTextColor]
            let x = textContainerInset.width + (textContainer?.lineFragmentPadding ?? 5)
            (placeholder as NSString).draw(at: NSPoint(x: x, y: textContainerInset.height), withAttributes: a)
        }
        guard isEditable, let lm = layoutManager, let tc = textContainer, selectedRange().length == 0, window?.firstResponder === self else { return }
        let idx = min(selectedRange().location, (string as NSString).length)
        var lineRect: NSRect
        if idx >= (string as NSString).length, lm.extraLineFragmentTextContainer != nil {
            lineRect = lm.extraLineFragmentRect
        } else if (string as NSString).length == 0 {
            lineRect = NSRect(x: 0, y: 0, width: bounds.width, height: lm.defaultLineHeight(for: font ?? Theme.editorFont))
        } else {
            let g = lm.glyphIndexForCharacter(at: min(idx, (string as NSString).length - 1))
            lineRect = lm.lineFragmentRect(forGlyphAt: g, effectiveRange: nil)
        }
        _ = tc
        lineRect.origin.x = 0
        lineRect.size.width = bounds.width
        lineRect.origin.y += textContainerInset.height
        NSColor.labelColor.withAlphaComponent(0.045).setFill()
        lineRect.intersection(rect).fill()
    }

    public override func keyDown(with event: NSEvent) {
        if let c = editor?.completion, c.isVisible, c.handleKey(event) { return }
        let mods = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if event.keyCode == 49, mods == .control { editor?.completion.trigger(explicit: true); return } // ⌃空格
        super.keyDown(with: event)
    }

    public override func insertText(_ string: Any, replacementRange: NSRange) {
        super.insertText(string, replacementRange: replacementRange)
        guard let s = string as? String, let ed = editor, isEditable else { return }
        if let ch = s.unicodeScalars.last, s.count == 1, CharacterSet.alphanumerics.contains(ch) || ch == "_" || ch == "." || ch == "$" {
            ed.completion.trigger(explicit: false)
        } else if ed.completion.isVisible {
            ed.completion.hide()
        }
        // 参数提示：「(」「,」时显示，「)」后刷新（离开参数列表即收起）
        if s == "(" || s == "," { ed.signature.trigger() } else if s == ")" { ed.signature.caretMoved() }
    }

    public override func insertNewline(_ sender: Any?) {
        if let c = editor?.completion, c.isVisible { c.accept(); return }
        if let f = editor?.onSubmitLine { f(); return }
        editor?.insertNewlineWithIndent()
    }

    public override func insertTab(_ sender: Any?) {
        if let c = editor?.completion, c.isVisible { c.accept(); return }
        let sel = selectedRange()
        if sel.length > 0, (string as NSString).substring(with: sel).contains("\n") { editor?.indent(); return }
        insertText(String(repeating: " ", count: ClientSettings.shared.tabSize), replacementRange: sel)
    }

    public override func insertBacktab(_ sender: Any?) { editor?.outdent() }

    public override func complete(_ sender: Any?) { editor?.completion.trigger(explicit: true) }

    public override func cancelOperation(_ sender: Any?) {
        if let c = editor?.completion, c.isVisible { c.hide(); return }
        if let sg = editor?.signature, sg.isVisible { sg.hide(); return }
        editor?.completion.trigger(explicit: true)
    }

    public override func deleteBackward(_ sender: Any?) {
        super.deleteBackward(sender)
        if let c = editor?.completion, c.isVisible { c.trigger(explicit: false) }
    }

    public override func resignFirstResponder() -> Bool {
        editor?.completion.hide()
        editor?.signature.hide()
        needsDisplay = true
        let ok = super.resignFirstResponder()
        // 焦点走了：去掉括号配对的底色（这时 firstResponder 还没换，延后一拍）
        if ok { Task { @MainActor [weak self] in self?.editor?.highlightBracket() } }
        return ok
    }

    public override func becomeFirstResponder() -> Bool {
        needsDisplay = true
        let ok = super.becomeFirstResponder()
        if ok { Task { @MainActor [weak self] in self?.editor?.highlightBracket() } }
        return ok
    }

    @objc func indentSelection(_ sender: Any?) { editor?.indent() }
    @objc func outdentSelection(_ sender: Any?) { editor?.outdent() }
    @objc func toggleLineComment(_ sender: Any?) { editor?.toggleComment() }
    @objc func showCompletions(_ sender: Any?) { editor?.completion.trigger(explicit: true) }
}

/// 行号栏。
final class LineNumberRuler: NSRulerView {
    weak var editor: CodeEditor?

    init(editor: CodeEditor) {
        self.editor = editor
        super.init(scrollView: editor.scrollView, orientation: .verticalRuler)
        clientView = editor.textView
        updateThickness()
    }
    required init(coder: NSCoder) { fatalError() }

    override var isFlipped: Bool { true }

    private var font: NSFont { .monospacedDigitSystemFont(ofSize: max(9, Theme.editorFont.pointSize - 1.5), weight: .regular) }

    func updateThickness() {
        let digits = max(3, String(editor?.lineCount ?? 1).count)
        let w = CGFloat(digits) * ("0" as NSString).size(withAttributes: [.font: font]).width + 18
        if abs(ruleThickness - w) > 0.5 { ruleThickness = ceil(w) }
    }

    override func drawHashMarksAndLabels(in rect: NSRect) {
        guard let ed = editor, let lm = ed.textView.layoutManager, let tc = ed.textView.textContainer else { return }
        NSColor.textBackgroundColor.setFill()
        bounds.fill()
        NSColor.separatorColor.withAlphaComponent(0.5).setFill()
        NSRect(x: bounds.width - 1, y: rect.minY, width: 1, height: rect.height).fill()
        let tv = ed.textView
        let visible = tv.visibleRect
        let glyphs = lm.glyphRange(forBoundingRect: visible, in: tc)
        let chars = lm.characterRange(forGlyphRange: glyphs, actualGlyphRange: nil)
        let ns = tv.string as NSString
        let curLine = ed.line(of: tv.selectedRange().location)
        let yOffset = convert(NSPoint.zero, from: tv).y + tv.textContainerInset.height
        var line = ed.line(of: chars.location)
        var idx = ed.lineStart(line)
        let f = font
        while idx <= NSMaxRange(chars) && line < ed.lineCount {
            let r: NSRect
            if idx >= ns.length {
                if lm.extraLineFragmentTextContainer != nil && idx == ns.length && (ns.length == 0 || ns.character(at: ns.length - 1) == 0x0A) {
                    r = lm.extraLineFragmentRect
                } else { break }
            } else {
                let g = lm.glyphIndexForCharacter(at: idx)
                r = lm.lineFragmentRect(forGlyphAt: g, effectiveRange: nil)
            }
            let label = String(line + 1) as NSString
            let attrs: [NSAttributedString.Key: Any] = [.font: f, .foregroundColor: line == curLine ? NSColor.secondaryLabelColor : NSColor.tertiaryLabelColor]
            let size = label.size(withAttributes: attrs)
            let y = r.minY + yOffset + (r.height - size.height) / 2
            label.draw(at: NSPoint(x: bounds.width - size.width - 8, y: y), withAttributes: attrs)
            line += 1
            if line >= ed.lineCount { break }
            idx = ed.lineStart(line)
        }
    }
}
