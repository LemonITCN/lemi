import AppKit

/// 显示绘制指令的视图：高分屏清晰（矢量直接画）、悬停提示 tips、点击 acts、3D 图拖动换角度重新请求、
/// ER 图模式下缩放平移与拖动表（按 id 平移）。
public final class SceneView: NSView {
    public enum Fit { case natural, fitWidth, zoomPan }

    public var scene: Scene? { didSet { invalidateIntrinsicContentSize(); needsDisplay = true } }
    /// 只重算的连线层（ER 图拖动表时用 render.erd_edges 替换原场景里的连线）
    public var edges: Scene? { didSet { needsDisplay = true } }
    public var fit: Fit = .natural { didSet { invalidateIntrinsicContentSize(); needsDisplay = true } }
    public var onAct: ((JSON) -> Void)?
    /// 3D 图拖动后的新视角（节流到每秒 30 次以内）
    public var onCamera: ((JSON) -> Void)?
    /// 拖动带 id 的元素（ER 图的表）：(id, 累计平移, 是否结束)
    public var onDragID: ((String, CGPoint, Bool) -> Void)?
    public var onZoom: ((CGFloat) -> Void)?
    public var offsets: [String: CGPoint] = [:] { didSet { needsDisplay = true } }
    public var zoom: CGFloat = 1 { didSet { needsDisplay = true; onZoom?(zoom) } }
    public var pan: CGPoint = .zero { didSet { needsDisplay = true } }
    public var drawsBackground = true

    private var tipView: SceneTipView?
    private var dragKind = 0 // 0 无 1 平移 2 拖动 id 3 转动 3D
    private var dragID: String?
    private var lastPoint = CGPoint.zero
    private var camera: (alpha: Double, beta: Double, distance: Double) = (30, 40, 200)
    private let cameraThrottle = Throttler(ms: 34)

    public override var isFlipped: Bool { true }

    public init(scene: Scene? = nil, fit: Fit = .natural) {
        self.scene = scene
        self.fit = fit
        super.init(frame: .zero)
    }
    public required init?(coder: NSCoder) { fatalError() }

    public override var intrinsicContentSize: NSSize {
        guard let s = scene, fit == .natural else { return NSSize(width: NSView.noIntrinsicMetric, height: NSView.noIntrinsicMetric) }
        return NSSize(width: s.width, height: s.height)
    }

    /// 按宽度缩放时的高度。
    public func height(forWidth w: CGFloat) -> CGFloat {
        guard let s = scene, s.width > 0 else { return 0 }
        return s.height * min(1, w / s.width)
    }

    private var scale: CGFloat {
        guard let s = scene else { return 1 }
        switch fit {
        case .natural: return 1
        case .fitWidth: return s.width > 0 ? min(1, bounds.width / s.width) : 1
        case .zoomPan: return zoom
        }
    }

    private var origin: CGPoint {
        guard let s = scene else { return .zero }
        switch fit {
        case .zoomPan: return pan
        case .fitWidth: return CGPoint(x: max(0, (bounds.width - s.width * scale) / 2), y: 0)
        case .natural: return .zero
        }
    }

    func toScene(_ p: CGPoint) -> CGPoint {
        CGPoint(x: (p.x - origin.x) / scale, y: (p.y - origin.y) / scale)
    }

    /// 当前悬停的坐标轴提示分段（画指示器）
    private var activeAxis: Int? { didSet { if activeAxis != oldValue { needsDisplay = true } } }

    public override func draw(_ dirtyRect: NSRect) {
        guard let s = scene, let ctx = NSGraphicsContext.current?.cgContext else { return }
        defer {
            if let i = activeAxis {
                ctx.saveGState()
                ctx.translateBy(x: origin.x, y: origin.y)
                ctx.scaleBy(x: scale, y: scale)
                s.drawAxisPointer(i, in: ctx)
                ctx.restoreGState()
            }
        }
        if fit == .zoomPan, drawsBackground {
            (s.background.flatMap { NSColor(cgColor: $0) } ?? NSColor.textBackgroundColor).setFill()
            dirtyRect.fill()
        }
        ctx.saveGState()
        ctx.translateBy(x: origin.x, y: origin.y)
        ctx.scaleBy(x: scale, y: scale)
        if let e = edges {
            if let bg = s.background, drawsBackground { ctx.setFillColor(bg); ctx.fill(CGRect(x: 0, y: 0, width: s.width, height: s.height)) }
            // ER 图拖动中：render.erd_edges 的连线替换场景里 id 为 __edges 的连线组（画在最下面），表格按 offsets 平移
            e.drawNodes(e.nodes, in: ctx, offsets: [:])
            s.drawNodes(s.nodes.filter { $0.id != Scene.edgesID }, in: ctx, offsets: offsets)
        } else {
            if !drawsBackground {
                s.drawNodes(s.nodes, in: ctx, offsets: offsets)
            } else {
                s.draw(in: ctx, offsets: offsets)
            }
        }
        ctx.restoreGState()
    }

    // MARK: 鼠标

    public override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseMoved, .mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect], owner: self))
    }

    private func hitAt(_ e: NSEvent) -> Scene.Hit? {
        guard let s = scene else { return nil }
        var p = toScene(convert(e.locationInWindow, from: nil))
        // 拖动过的表：命中测试按平移前的位置
        for (id, o) in offsets {
            if let b = s.idBounds[id], b.offsetBy(dx: o.x, dy: o.y).contains(p) { p = CGPoint(x: p.x - o.x, y: p.y - o.y); break }
        }
        return s.hit(p)
    }

    public override func mouseMoved(with e: NSEvent) {
        // 按坐标轴的提示优先：分段里画指示器并显示该段汇总的提示
        if let s = scene, !s.axisTips.isEmpty, let i = s.axisTip(at: toScene(convert(e.locationInWindow, from: nil))) {
            activeAxis = i
            let t = s.axisTips[i].tip
            if t < s.tips.count { showTip(s.tips[t], at: e) } else { hideTip() }
            NSCursor.arrow.set()
            return
        }
        activeAxis = nil
        let h = hitAt(e)
        if let t = h?.tip, let s = scene, t < s.tips.count { showTip(s.tips[t], at: e) } else { hideTip() }
        if h?.act != nil { NSCursor.pointingHand.set() } else if fit == .zoomPan && onDragID != nil && h?.id != nil && h?.id != Scene.edgesID { NSCursor.openHand.set() } else { NSCursor.arrow.set() }
    }

    public override func mouseExited(with event: NSEvent) { activeAxis = nil; hideTip(); NSCursor.arrow.set() }

    public override func mouseDown(with e: NSEvent) {
        hideTip()
        lastPoint = convert(e.locationInWindow, from: nil)
        dragKind = 0
        let h = hitAt(e)
        if let a = h?.act, let s = scene, a < s.acts.count { onAct?(s.acts[a]); return }
        if let s = scene, s.is3D, onCamera != nil {
            camera = (s.camera["alpha"].double ?? 30, s.camera["beta"].double ?? 40, s.camera["distance"].double ?? 200)
            dragKind = 3
            return
        }
        if fit == .zoomPan {
            if let id = h?.id, id != Scene.edgesID, onDragID != nil { dragKind = 2; dragID = id; NSCursor.closedHand.set() } else { dragKind = 1 }
        }
    }

    public override func mouseDragged(with e: NSEvent) {
        let p = convert(e.locationInWindow, from: nil)
        let d = CGPoint(x: p.x - lastPoint.x, y: p.y - lastPoint.y)
        lastPoint = p
        switch dragKind {
        case 1: pan = CGPoint(x: pan.x + d.x, y: pan.y + d.y)
        case 2:
            guard let id = dragID else { return }
            let o = offsets[id] ?? .zero
            let n = CGPoint(x: o.x + d.x / scale, y: o.y + d.y / scale)
            offsets[id] = n
            onDragID?(id, n, false)
        case 3:
            camera.alpha = max(-90, min(90, camera.alpha + Double(d.y) * 0.5))
            camera.beta = (camera.beta + Double(d.x) * 0.5).truncatingRemainder(dividingBy: 360)
            let c: JSON = ["alpha": JSON(camera.alpha), "beta": JSON(camera.beta), "distance": JSON(camera.distance)]
            cameraThrottle.call { [weak self] in self?.onCamera?(c) }
        default: break
        }
    }

    public override func mouseUp(with e: NSEvent) {
        if dragKind == 2, let id = dragID { onDragID?(id, offsets[id] ?? .zero, true) }
        dragKind = 0
        dragID = nil
        NSCursor.arrow.set()
    }

    public override func scrollWheel(with e: NSEvent) {
        guard fit == .zoomPan else { super.scrollWheel(with: e); return }
        if e.modifierFlags.contains(.command) {
            zoomBy(1 + e.scrollingDeltaY * (e.hasPreciseScrollingDeltas ? 0.01 : 0.08), at: convert(e.locationInWindow, from: nil))
        } else {
            pan = CGPoint(x: pan.x + e.scrollingDeltaX, y: pan.y + e.scrollingDeltaY)
        }
    }

    public override func magnify(with e: NSEvent) {
        guard fit == .zoomPan else { return }
        zoomBy(1 + e.magnification, at: convert(e.locationInWindow, from: nil))
    }

    public func zoomBy(_ f: CGFloat, at p: CGPoint? = nil) {
        let c = p ?? CGPoint(x: bounds.midX, y: bounds.midY)
        let nz = max(0.15, min(4, zoom * f))
        let k = nz / zoom
        pan = CGPoint(x: c.x - (c.x - pan.x) * k, y: c.y - (c.y - pan.y) * k)
        zoom = nz
    }

    /// 适应窗口：整张图放进视图并居中。
    public func zoomToFit() {
        guard let s = scene, s.width > 0, s.height > 0, bounds.width > 0 else { return }
        let z = max(0.15, min(1.5, min((bounds.width - 40) / s.width, (bounds.height - 40) / s.height)))
        zoom = z
        pan = CGPoint(x: (bounds.width - s.width * z) / 2, y: (bounds.height - s.height * z) / 2)
    }

    // MARK: 提示

    private func showTip(_ tip: JSON, at e: NSEvent) {
        guard let content = window?.contentView else { return }
        let v = tipView ?? SceneTipView()
        if tipView == nil { tipView = v; content.addSubview(v, positioned: .above, relativeTo: nil) }
        v.set(tip)
        let size = v.fittingSize
        var p = content.convert(e.locationInWindow, from: nil)
        p.x += 14
        p.y = content.isFlipped ? p.y + 14 : p.y - 14 - size.height
        if p.x + size.width > content.bounds.width - 4 { p.x = content.bounds.width - size.width - 4 }
        if p.y < 4 { p.y = 4 }
        v.frame = NSRect(origin: p, size: size)
    }

    private func hideTip() {
        tipView?.removeFromSuperview()
        tipView = nil
    }

    public override func viewWillMove(toWindow newWindow: NSWindow?) {
        if newWindow == nil { hideTip() }
        super.viewWillMove(toWindow: newWindow)
    }
}

/// 悬停提示：标题 + 若干行（颜色点、名称、数值）。
final class SceneTipView: ColorView {
    private let stack = NSStackView()

    init() {
        super.init(frame: .zero)
        color = NSColor.windowBackgroundColor
        borderColor = NSColor.separatorColor
        cornerRadius = 6
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 3
        pin(stack, insets: NSEdgeInsets(top: 7, left: 10, bottom: 7, right: 10))
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(_ tip: JSON) {
        stack.arrangedSubviews.forEach { $0.removeFromSuperview() }
        if let t = tip["title"].string, !t.isEmpty { stack.addArrangedSubview(NSTextField.label(t, font: Theme.boldFont)) }
        for r in tip["rows"].arrayValue {
            var views: [NSView] = []
            if let c = r["color"].string.flatMap({ NSColor(hex: $0) }) { views.append(Dot(color: c, size: 8)) }
            views.append(NSTextField.label(r["label"].str, font: Theme.smallFont, color: .secondaryLabelColor))
            views.append(spacer())
            views.append(NSTextField.label(r["value"].str, font: .monospacedDigitSystemFont(ofSize: Theme.smallSize, weight: .medium)))
            let h = hstack(views, spacing: 6)
            stack.addArrangedSubview(h)
            h.widthAnchor.constraint(greaterThanOrEqualToConstant: 140).isActive = true
        }
    }
}
