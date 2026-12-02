import AppKit

/// 函数参数提示（核心 lang.signature，docs/desktop.md §8.8）：输入「(」「,」时在光标上方显示函数签名，当前参数加粗着色；
/// 光标离开参数列表、输入「)」、按 Esc 或失去焦点时收起。不在函数参数里时核心返回空 label。
final class SignatureHint: NSObject {
    weak var editor: CodeEditor?
    private var panel: NSPanel?
    private let label = NSTextField.label("", font: Theme.mono(12))
    private var seq = 0
    private let throttle = Throttler(ms: 120)

    init(editor: CodeEditor) {
        self.editor = editor
        super.init()
    }

    var isVisible: Bool { panel?.isVisible ?? false }

    /// 输入「(」「,」时：请求并显示。
    func trigger() { request(showIfHidden: true) }

    /// 光标移动时：已经显示着就刷新当前参数（或在离开参数列表时收起）。
    func caretMoved() {
        guard isVisible else { return }
        throttle.call { [weak self] in self?.request(showIfHidden: false) }
    }

    private func request(showIfHidden: Bool) {
        guard let ed = editor, !ed.language.isEmpty else { return }
        seq += 1
        let my = seq
        let text = ed.string, pos = ed.cursor
        Task { @MainActor [weak self] in
            guard let r = try? await Core.shared.call("lang.signature", ["language": JSON(ed.language), "text": JSON(text), "pos": JSON(pos)]),
                  let self, self.seq == my else { return }
            let sig = r["label"].str
            if sig.isEmpty { self.hide(); return }
            if !self.isVisible && !showIfHidden { return }
            self.show(label: sig, params: r["params"].arrayValue, active: r["active"].int ?? -1)
        }
    }

    /// params 是参数文字（或 {label}），在签名里按顺序找到当前参数加粗着色。
    private func show(label sig: String, params: [JSON], active: Int) {
        guard let ed = editor, let win = ed.window else { return }
        let font = Theme.mono(12)
        let a = NSMutableAttributedString(string: sig, attributes: [.font: font, .foregroundColor: NSColor.secondaryLabelColor])
        var from = sig.startIndex
        for (i, p) in params.enumerated() {
            let text = p.string ?? p["label"].str
            guard !text.isEmpty, let r = sig.range(of: text, range: from..<sig.endIndex) else { continue }
            if i == active {
                a.addAttributes([.foregroundColor: NSColor.labelColor, .font: NSFont.monospacedSystemFont(ofSize: font.pointSize, weight: .bold)],
                                range: NSRange(r, in: sig))
            }
            from = r.upperBound
        }
        label.attributedStringValue = a
        let p = ensurePanel()
        let size = label.intrinsicContentSize
        let w = min(Theme.s(560), ceil(size.width) + 20), h = ceil(size.height) + 12
        var caret = ed.textView.firstRect(forCharacterRange: NSRange(location: ed.cursor, length: 0), actualRange: nil)
        if caret == .zero { caret = win.convertToScreen(ed.convert(ed.bounds, to: nil)) }
        var frame = NSRect(x: caret.minX - 10, y: caret.maxY + 4, width: w, height: h)
        if let screen = win.screen?.visibleFrame, frame.maxY > screen.maxY { frame.origin.y = caret.minY - h - 4 }
        p.setFrame(frame, display: true)
        label.frame = NSRect(x: 10, y: 6, width: w - 20, height: h - 12)
        if p.parent == nil { win.addChildWindow(p, ordered: .above) }
        p.orderFront(nil)
    }

    private func ensurePanel() -> NSPanel {
        if let p = panel { return p }
        let p = NSPanel(contentRect: NSRect(x: 0, y: 0, width: 300, height: 28), styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        p.isFloatingPanel = true
        p.hasShadow = true
        p.backgroundColor = .clear
        let bg = ColorView(color: .windowBackgroundColor)
        bg.cornerRadius = 6
        bg.borderColor = .separatorColor
        bg.frame = p.contentView?.bounds ?? .zero
        bg.autoresizingMask = [.width, .height]
        p.contentView?.addSubview(bg)
        label.lineBreakMode = .byTruncatingTail
        bg.addSubview(label)
        panel = p
        return p
    }

    func hide() {
        seq += 1
        guard let p = panel, p.isVisible else { return }
        p.parent?.removeChildWindow(p)
        p.orderOut(nil)
    }
}
