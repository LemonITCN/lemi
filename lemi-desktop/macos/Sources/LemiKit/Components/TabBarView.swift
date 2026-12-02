import AppKit

/// 主工作区的标签栏（自绘）：拖动排序、右键菜单、中键关闭、改动圆点、AI 标记、生产连接红色标记，标签多时横向滚动。
public final class TabBarView: NSView {
    public struct Item {
        public var id: String
        public var title: String
        public var icon: String
        public var dirty: Bool
        public var fromAI: Bool
        public var prod: Bool
        public var tooltip: String
    }

    public var items: [Item] = [] { didSet { layoutTabs(); needsDisplay = true } }
    public var activeID: String? { didSet { needsDisplay = true; scrollActiveIntoView() } }
    public var onSelect: ((String) -> Void)?
    public var onClose: ((String) -> Void)?
    public var onMove: ((Int, Int) -> Void)?
    public var menuFor: ((String) -> NSMenu)?

    private var frames: [NSRect] = []
    private var scrollX: CGFloat = 0
    private var hover: Int?
    private var hoverClose = false
    private var dragIndex: Int?
    private var dragStartX: CGFloat = 0
    private var dragOffset: CGFloat = 0

    public override var isFlipped: Bool { true }

    public override init(frame: NSRect) {
        super.init(frame: frame)
        setAccessibilityRole(.tabGroup)
        Theme.changed.on(self) { [weak self] in self?.layoutTabs(); self?.needsDisplay = true }
    }
    public required init?(coder: NSCoder) { fatalError() }

    public override var intrinsicContentSize: NSSize { NSSize(width: NSView.noIntrinsicMetric, height: Theme.s(32)) }

    private var tabFont: NSFont { Theme.font(12.5) }

    private func layoutTabs() {
        var x: CGFloat = 0
        frames = items.map { it in
            let tw = (it.title as NSString).size(withAttributes: [.font: tabFont]).width
            let extra: CGFloat = (it.fromAI ? Theme.s(22) : 0) + (it.dirty ? Theme.s(10) : 0)
            let w = min(Theme.s(240), max(Theme.s(110), ceil(tw) + Theme.s(62) + extra))
            defer { x += w }
            return NSRect(x: x, y: 0, width: w, height: bounds.height)
        }
        clampScroll()
    }

    public override func layout() {
        super.layout()
        layoutTabs()
    }

    private var contentWidth: CGFloat { frames.last?.maxX ?? 0 }

    private func clampScroll() {
        scrollX = max(0, min(scrollX, contentWidth - bounds.width))
    }

    private func scrollActiveIntoView() {
        guard let id = activeID, let i = items.firstIndex(where: { $0.id == id }), i < frames.count else { return }
        let f = frames[i]
        if f.minX - scrollX < 0 { scrollX = f.minX } else if f.maxX - scrollX > bounds.width { scrollX = f.maxX - bounds.width }
        clampScroll()
    }

    private func rect(_ i: Int) -> NSRect {
        var r = frames[i].offsetBy(dx: -scrollX, dy: 0)
        if i == dragIndex { r.origin.x += dragOffset }
        return r
    }

    private func closeRect(_ r: NSRect) -> NSRect {
        let s = Theme.s(16)
        return NSRect(x: r.maxX - s - Theme.s(7), y: r.midY - s / 2, width: s, height: s)
    }

    public override func draw(_ dirtyRect: NSRect) {
        guard let ctx = NSGraphicsContext.current?.cgContext else { return }
        NSColor.windowBackgroundColor.setFill()
        bounds.fill()
        let sep = NSColor.separatorColor
        let order = Array(items.indices).filter { $0 != dragIndex } + (dragIndex.map { [$0] } ?? [])
        for i in order where i < frames.count {
            let it = items[i]
            let r = rect(i)
            if r.maxX < 0 || r.minX > bounds.width { continue }
            let active = it.id == activeID
            if active {
                NSColor.textBackgroundColor.setFill()
                r.fill()
                (it.prod ? Palette.color("prod_border") : Palette.color("accent")).setFill()
                NSRect(x: r.minX, y: 0, width: r.width, height: 2).fill()
            } else if i == hover {
                NSColor.labelColor.withAlphaComponent(0.05).setFill()
                r.fill()
            }
            if it.prod && !active {
                Palette.color("prod_border").setFill()
                NSRect(x: r.minX, y: 0, width: r.width, height: 1.5).fill()
            }
            sep.setFill()
            NSRect(x: r.maxX - 1, y: 0, width: 1, height: r.height).fill()
            var x = r.minX + Theme.s(10)
            let iconS = Theme.s(14)
            Icons.draw(it.icon, in: NSRect(x: x, y: r.midY - iconS / 2, width: iconS, height: iconS), color: it.prod ? Palette.color("prod_border") : (active ? .labelColor : .secondaryLabelColor), ctx: ctx)
            x += iconS + Theme.s(6)
            let right = r.maxX - Theme.s(30)
            var badgesW: CGFloat = 0
            if it.fromAI { badgesW += Theme.s(22) }
            let attrs: [NSAttributedString.Key: Any] = [.font: tabFont, .foregroundColor: active ? NSColor.labelColor : NSColor.secondaryLabelColor]
            let titleRect = NSRect(x: x, y: r.minY, width: max(0, right - badgesW - x), height: r.height)
            let s = NSAttributedString(string: it.title, attributes: attrs)
            let sz = s.size()
            let p = NSMutableParagraphStyle()
            p.lineBreakMode = .byTruncatingTail
            let s2 = NSAttributedString(string: it.title, attributes: attrs.merging([.paragraphStyle: p]) { $1 })
            s2.draw(with: NSRect(x: titleRect.minX, y: r.midY - sz.height / 2, width: titleRect.width, height: sz.height), options: [.usesLineFragmentOrigin, .truncatesLastVisibleLine])
            var bx = min(titleRect.maxX, x + sz.width) + Theme.s(5)
            if it.fromAI {
                let ar = NSRect(x: bx, y: r.midY - Theme.s(7), width: Theme.s(18), height: Theme.s(14))
                let path = NSBezierPath(roundedRect: ar, xRadius: 3, yRadius: 3)
                Palette.color("accent").setStroke(); path.lineWidth = 1; path.stroke()
                let a: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: Theme.s(8.5), weight: .bold), .foregroundColor: Palette.color("accent")]
                let t = "AI" as NSString
                let ts = t.size(withAttributes: a)
                t.draw(at: NSPoint(x: ar.midX - ts.width / 2, y: ar.midY - ts.height / 2), withAttributes: a)
                bx = ar.maxX + Theme.s(4)
            }
            // 关闭按钮（悬停或当前标签显示）；有改动且未悬停时显示圆点
            let cr = closeRect(r)
            if (i == hover || active) && !(it.dirty && i != hover) {
                if i == hover && hoverClose { NSColor.labelColor.withAlphaComponent(0.12).setFill(); NSBezierPath(roundedRect: cr, xRadius: 4, yRadius: 4).fill() }
                Icons.draw("close", in: cr.insetBy(dx: Theme.s(3), dy: Theme.s(3)), color: .secondaryLabelColor, ctx: ctx)
            } else if it.dirty {
                Palette.color("warning").setFill()
                let d = Theme.s(7)
                NSBezierPath(ovalIn: NSRect(x: cr.midX - d / 2, y: cr.midY - d / 2, width: d, height: d)).fill()
            }
        }
        sep.setFill()
        NSRect(x: 0, y: bounds.height - 1, width: bounds.width, height: 1).fill()
        if let a = items.firstIndex(where: { $0.id == activeID }), a < frames.count {
            let r = rect(a)
            NSColor.textBackgroundColor.setFill()
            NSRect(x: r.minX, y: bounds.height - 1, width: r.width - 1, height: 1).fill()
        }
    }

    // MARK: 鼠标

    private func index(at p: NSPoint) -> Int? {
        for i in items.indices where i < frames.count && rect(i).contains(p) { return i }
        return nil
    }

    public override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseMoved, .mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }

    public override func mouseMoved(with e: NSEvent) {
        let p = convert(e.locationInWindow, from: nil)
        let h = index(at: p)
        let hc = h.map { closeRect(rect($0)).contains(p) } ?? false
        if h != hover || hc != hoverClose {
            hover = h; hoverClose = hc
            toolTip = h.map { items[$0].tooltip }
            needsDisplay = true
        }
    }

    public override func mouseExited(with event: NSEvent) { hover = nil; hoverClose = false; needsDisplay = true }

    public override func mouseDown(with e: NSEvent) {
        let p = convert(e.locationInWindow, from: nil)
        guard let i = index(at: p) else { return }
        if closeRect(rect(i)).contains(p) { onClose?(items[i].id); return }
        onSelect?(items[i].id)
        dragIndex = i
        dragStartX = p.x
        dragOffset = 0
    }

    public override func mouseDragged(with e: NSEvent) {
        guard let i = dragIndex else { return }
        let p = convert(e.locationInWindow, from: nil)
        dragOffset = p.x - dragStartX
        // 越过相邻标签的中线就交换
        let r = rect(i)
        if dragOffset > 0, i + 1 < frames.count, r.maxX > frames[i + 1].midX - scrollX {
            onMove?(i, i + 1)
            dragStartX += frames[i + 1].width
            dragIndex = i + 1
            dragOffset = p.x - dragStartX
        } else if dragOffset < 0, i > 0, r.minX < frames[i - 1].midX - scrollX {
            onMove?(i, i - 1)
            dragStartX -= frames[i - 1].width
            dragIndex = i - 1
            dragOffset = p.x - dragStartX
        }
        needsDisplay = true
    }

    public override func mouseUp(with e: NSEvent) {
        dragIndex = nil
        dragOffset = 0
        needsDisplay = true
    }

    public override func otherMouseUp(with e: NSEvent) {
        if e.buttonNumber == 2, let i = index(at: convert(e.locationInWindow, from: nil)) { onClose?(items[i].id) }
    }

    public override func menu(for e: NSEvent) -> NSMenu? {
        guard let i = index(at: convert(e.locationInWindow, from: nil)) else { return nil }
        return menuFor?(items[i].id)
    }

    public override func scrollWheel(with e: NSEvent) {
        let d = abs(e.scrollingDeltaX) > abs(e.scrollingDeltaY) ? e.scrollingDeltaX : e.scrollingDeltaY
        scrollX -= d * (e.hasPreciseScrollingDeltas ? 1 : 8)
        clampScroll()
        needsDisplay = true
    }
}
