import AppKit

/// 分段选择（自绘）：结果标签、设计器分区、值面板模式等。外观接近系统分段控件，离屏取图（自测）也能完整画出来。
public final class SegmentBar: NSView {
    public var items: [String] = [] { didSet { invalidateIntrinsicContentSize(); needsDisplay = true } }
    /// 每段前面的小图标名（核心图标集）与颜色（可空）
    public var icons: [(String, NSColor?)?] = [] { didSet { invalidateIntrinsicContentSize(); needsDisplay = true } }
    public var selected = 0 { didSet { needsDisplay = true; setAccessibilityValue(items.indices.contains(selected) ? items[selected] : "") } }
    public var onChange: ((Int) -> Void)?
    private var frames: [NSRect] = []

    public init(items: [String] = [], selected: Int = 0) {
        self.items = items
        self.selected = selected
        super.init(frame: .zero)
        setAccessibilityRole(.radioGroup)
        setContentHuggingPriority(.required, for: .horizontal)
        setContentHuggingPriority(.required, for: .vertical)
    }
    public required init?(coder: NSCoder) { fatalError() }

    public override var isFlipped: Bool { true }

    private var font: NSFont { Theme.font(12) }
    private var pad: CGFloat { Theme.s(10) }
    private var iconW: CGFloat { Theme.s(16) }

    private func width(_ i: Int) -> CGFloat {
        let w = (items[i] as NSString).size(withAttributes: [.font: NSFont.systemFont(ofSize: font.pointSize, weight: .semibold)]).width
        let hasIcon = i < icons.count && icons[i] != nil && Icons.isLoaded
        return ceil(w) + pad * 2 + (hasIcon ? iconW : 0)
    }

    public override var intrinsicContentSize: NSSize {
        NSSize(width: items.indices.reduce(4) { $0 + width($1) }, height: Theme.s(24))
    }

    public override func draw(_ dirtyRect: NSRect) {
        guard let ctx = NSGraphicsContext.current?.cgContext, !items.isEmpty else { return }
        let r = bounds.insetBy(dx: 0.5, dy: 0.5)
        NSColor.labelColor.withAlphaComponent(0.06).setFill()
        NSBezierPath(roundedRect: r, xRadius: 6, yRadius: 6).fill()
        var x: CGFloat = 2
        frames = []
        for i in items.indices {
            let w = width(i)
            let f = NSRect(x: x, y: 2, width: w, height: bounds.height - 4)
            frames.append(f)
            let on = i == selected
            if on {
                NSColor.controlBackgroundColor.setFill()
                let p = NSBezierPath(roundedRect: f, xRadius: 5, yRadius: 5)
                p.fill()
                NSColor.separatorColor.setStroke()
                p.lineWidth = 0.5
                p.stroke()
            } else if i > 0 && i - 1 != selected {
                NSColor.separatorColor.setFill()
                NSRect(x: f.minX - 0.5, y: f.minY + 5, width: 1, height: f.height - 10).fill()
            }
            var tx = f.minX + pad
            if i < icons.count, let ic = icons[i], Icons.isLoaded {
                let s = Theme.s(12)
                Icons.draw(ic.0, in: NSRect(x: tx, y: f.midY - s / 2, width: s, height: s), color: ic.1 ?? (on ? .labelColor : .secondaryLabelColor), ctx: ctx)
                tx += iconW
            }
            let attrs: [NSAttributedString.Key: Any] = [.font: on ? NSFont.systemFont(ofSize: font.pointSize, weight: .semibold) : font,
                                                        .foregroundColor: on ? NSColor.labelColor : NSColor.secondaryLabelColor]
            let s = items[i] as NSString
            let sz = s.size(withAttributes: attrs)
            s.draw(at: NSPoint(x: tx, y: f.midY - sz.height / 2), withAttributes: attrs)
            x += w
        }
    }

    public override func mouseDown(with e: NSEvent) {
        let p = convert(e.locationInWindow, from: nil)
        guard let i = frames.firstIndex(where: { $0.contains(p) }), i != selected else { return }
        selected = i
        onChange?(i)
    }

    public override func accessibilityChildren() -> [Any]? { nil }
}
