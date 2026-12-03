import AppKit

/// 没有内容时显示占位文字的多行输入框（Redis 的值输入、管理动作对话框的 JSON 字段等）
final class PlaceholderTextView: NSTextView {
    var placeholder = "" { didSet { needsDisplay = true } }
    override func draw(_ dirtyRect: NSRect) {
        super.draw(dirtyRect)
        guard string.isEmpty, !placeholder.isEmpty else { return }
        let a: [NSAttributedString.Key: Any] = [.font: font ?? Theme.mono(12), .foregroundColor: NSColor.placeholderTextColor]
        (placeholder as NSString).draw(at: NSPoint(x: textContainerInset.width + (textContainer?.lineFragmentPadding ?? 5), y: textContainerInset.height), withAttributes: a)
    }
    override func didChangeText() {
        super.didChangeText()
        needsDisplay = true
    }
}
