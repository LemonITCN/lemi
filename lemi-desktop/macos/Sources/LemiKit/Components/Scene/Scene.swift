import AppKit
import CoreText

/// 绘制指令（docs/desktop.md §8.4）：图表、Mermaid、ER 图由核心排好版，界面照指令用 CoreGraphics 画。
/// 解析一次成为节点树，重画时不再解析 JSON；同时生成命中测试用的扁平列表（悬停 tips、点击 acts、拖动 id）。
public final class Scene {
    public enum Paint {
        case color(CGColor)
        case linear(CGPoint, CGPoint, CGGradient)
    }

    public struct TextSpec {
        var lines: [String]; var x, y, size: CGFloat; var color: CGColor
        var bold: Bool; var mono: Bool; var anchor: String; var base: String; var rot: CGFloat; var maxW: CGFloat?
    }

    public final class Node {
        enum Kind {
            case rect(CGRect, CGFloat)
            case line(CGPoint, CGPoint)
            case path(CGPath)
            case circle(CGPoint, CGFloat)
            case text(TextSpec)
            case group([Node], clip: CGRect?, opacity: CGFloat, tx: CGFloat, ty: CGFloat)
        }
        var kind: Kind
        var fill: Paint?
        var stroke: CGColor?
        var sw: CGFloat = 1
        var dash: [CGFloat] = []
        var cap: CGLineCap = .butt
        var join: CGLineJoin = .miter
        var tip: Int?
        var act: Int?
        var id: String?
        init(kind: Kind) { self.kind = kind }
    }

    public struct Hit {
        let path: CGPath
        let tip: Int?
        let act: Int?
        let id: String?
        let isText: Bool
    }

    /// ER 图场景里放全部连线的 group 的 id（docs/desktop.md §8.6）
    public static let edgesID = "__edges"

    public let width: CGFloat
    public let height: CGFloat
    public let background: CGColor?
    public private(set) var nodes: [Node] = []
    public let tips: [JSON]
    public let acts: [JSON]
    public let camera: JSON
    /// 按坐标轴的提示（§8.4）：沿基轴首尾相接的分段，鼠标落在分段里时画指示器并显示 tips[tip]
    public struct AxisTip {
        public let rect: CGRect
        public let lineX: CGFloat?
        public let lineY: CGFloat?
        public let tip: Int
    }
    public let axisTips: [AxisTip]
    /// 指示器样式：type = line（color、sw、dash）/ shadow（color 填满分段）/ none
    public let axisPointer: JSON
    public private(set) var hits: [Hit] = []
    /// 每个带 id 的节点（ER 图的表）在场景里的外框
    public private(set) var idBounds: [String: CGRect] = [:]

    public init(_ j: JSON) {
        width = CGFloat(j["w"].double ?? 0)
        height = CGFloat(j["h"].double ?? 0)
        background = j["bg"].string.flatMap { Scene.cg($0) }
        tips = j["tips"].arrayValue
        acts = j["acts"].arrayValue
        camera = j["camera"]
        axisPointer = j["axis_pointer"]
        axisTips = j["axis_tips"].arrayValue.map { a in
            let x0 = CGFloat(a["x0"].double ?? 0), x1 = CGFloat(a["x1"].double ?? 0), y0 = CGFloat(a["y0"].double ?? 0), y1 = CGFloat(a["y1"].double ?? 0)
            return AxisTip(rect: CGRect(x: min(x0, x1), y: min(y0, y1), width: abs(x1 - x0), height: abs(y1 - y0)),
                           lineX: a["line_x"].double.map { CGFloat($0) }, lineY: a["line_y"].double.map { CGFloat($0) }, tip: a["tip"].intValue)
        }
        nodes = j["items"].arrayValue.compactMap { Scene.parse($0) }
        collectHits(nodes, dx: 0, dy: 0, inherited: nil)
    }

    public var isEmpty: Bool { nodes.isEmpty }

    /// 落在哪个坐标轴提示分段里（分段按坐标排好、互不重叠）
    public func axisTip(at p: CGPoint) -> Int? { axisTips.firstIndex { $0.rect.contains(p) } }

    /// 画坐标轴提示的指示器（line：竖线或横线；shadow：填满分段；none：不画）
    public func drawAxisPointer(_ i: Int, in ctx: CGContext) {
        guard axisTips.indices.contains(i) else { return }
        let a = axisTips[i]
        let type = axisPointer["type"].string ?? "line"
        let color = axisPointer["color"].string.flatMap { Scene.cg($0) } ?? NSColor.tertiaryLabelColor.cgColor
        ctx.saveGState()
        defer { ctx.restoreGState() }
        switch type {
        case "none": return
        case "shadow":
            ctx.setFillColor(color)
            ctx.fill(a.rect)
        default:
            ctx.setStrokeColor(color)
            ctx.setLineWidth(CGFloat(axisPointer["sw"].double ?? 1))
            let dash = axisPointer["dash"].arrayValue.compactMap { $0.double }.map { CGFloat($0) }
            if !dash.isEmpty { ctx.setLineDash(phase: 0, lengths: dash) }
            if let x = a.lineX {
                ctx.move(to: CGPoint(x: x, y: a.rect.minY))
                ctx.addLine(to: CGPoint(x: x, y: a.rect.maxY))
            } else if let y = a.lineY {
                ctx.move(to: CGPoint(x: a.rect.minX, y: y))
                ctx.addLine(to: CGPoint(x: a.rect.maxX, y: y))
            }
            ctx.strokePath()
        }
    }
    public var is3D: Bool { camera.isObject }

    // MARK: 解析

    static func cg(_ hex: String) -> CGColor? { NSColor(hex: hex)?.cgColor }

    static func paint(_ v: JSON) -> Paint? {
        if let s = v.string { return cg(s).map { .color($0) } }
        if v.isObject {
            let l = v["lin"].arrayValue.map { CGFloat($0.double ?? 0) }
            let stops = v["stops"].arrayValue
            guard l.count == 4, !stops.isEmpty else { return nil }
            let colors = stops.map { cg($0[1].str) ?? CGColor(gray: 0, alpha: 0) } as CFArray
            var locs = stops.map { CGFloat($0[0].double ?? 0) }
            guard let g = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: colors, locations: &locs) else { return nil }
            return .linear(CGPoint(x: l[0], y: l[1]), CGPoint(x: l[2], y: l[3]), g)
        }
        return nil
    }

    static func num(_ j: JSON, _ k: String, _ d: CGFloat = 0) -> CGFloat { CGFloat(j[k].double ?? Double(d)) }

    static func parse(_ j: JSON) -> Node? {
        let t = j["t"].str
        let n: Node
        switch t {
        case "rect":
            n = Node(kind: .rect(CGRect(x: num(j, "x"), y: num(j, "y"), width: num(j, "w"), height: num(j, "h")), num(j, "r")))
        case "line":
            n = Node(kind: .line(CGPoint(x: num(j, "x1"), y: num(j, "y1")), CGPoint(x: num(j, "x2"), y: num(j, "y2"))))
        case "path":
            n = Node(kind: .path(Icons.path(from: j["d"])))
        case "circle":
            n = Node(kind: .circle(CGPoint(x: num(j, "cx"), y: num(j, "cy")), num(j, "r")))
        case "text":
            let spec = TextSpec(lines: j["s"].str.components(separatedBy: "\n"), x: num(j, "x"), y: num(j, "y"), size: num(j, "size", 12),
                                color: cg(j["color"].str) ?? NSColor.labelColor.cgColor, bold: (j["weight"].int ?? 400) >= 600,
                                mono: j["font"].str == "mono", anchor: j["anchor"].string ?? "start", base: j["base"].string ?? "alphabetic",
                                rot: num(j, "rot"), maxW: j["max_w"].double.map { CGFloat($0) })
            n = Node(kind: .text(spec))
        case "group":
            let c = j["clip"].arrayValue.map { CGFloat($0.double ?? 0) }
            let clip = c.count == 4 ? CGRect(x: c[0], y: c[1], width: c[2], height: c[3]) : nil
            let op = CGFloat(j["opacity"].double ?? 1)
            n = Node(kind: .group(j["items"].arrayValue.compactMap { parse($0) }, clip: clip, opacity: op > 0 && op < 1 ? op : 1,
                                  tx: num(j, "tx"), ty: num(j, "ty")))
        default:
            return nil
        }
        n.fill = paint(j["fill"])
        n.stroke = j["stroke"].string.flatMap { cg($0) }
        n.sw = CGFloat(j["sw"].double ?? 1)
        n.dash = j["dash"].arrayValue.map { CGFloat($0.double ?? 0) }
        switch j["cap"].str { case "round": n.cap = .round; case "square": n.cap = .square; default: n.cap = .butt }
        switch j["join"].str { case "round": n.join = .round; case "bevel": n.join = .bevel; default: n.join = .miter }
        n.tip = j["tip"].int
        n.act = j["act"].int
        n.id = j["id"].string
        return n
    }

    // MARK: 命中测试

    private func collectHits(_ list: [Node], dx: CGFloat, dy: CGFloat, inherited: (Int?, Int?, String?)?) {
        for n in list {
            let tip = n.tip ?? inherited?.0, act = n.act ?? inherited?.1, id = n.id ?? inherited?.2
            if case .group(let kids, _, _, let tx, let ty) = n.kind {
                let before = hits.count
                collectHits(kids, dx: dx + tx, dy: dy + ty, inherited: (tip, act, id))
                if let nid = n.id {
                    var r = CGRect.null
                    for h in hits[before...] { r = r.union(h.path.boundingBoxOfPath) }
                    if !r.isNull { idBounds[nid] = r }
                }
                continue
            }
            guard tip != nil || act != nil || id != nil else { continue }
            var tr = CGAffineTransform(translationX: dx, y: dy)
            let p: CGPath
            var isText = false
            switch n.kind {
            case .rect(let r, _): p = CGPath(rect: r, transform: &tr)
            case .circle(let c, let rad): p = CGPath(ellipseIn: CGRect(x: c.x - rad, y: c.y - rad, width: rad * 2, height: rad * 2), transform: &tr)
            case .line(let a, let b):
                let m = CGMutablePath(); m.move(to: a); m.addLine(to: b)
                p = m.copy(strokingWithWidth: max(6, n.sw), lineCap: .round, lineJoin: .round, miterLimit: 4, transform: tr)
            case .path(let path):
                if n.fill == nil { p = path.copy(strokingWithWidth: max(6, n.sw), lineCap: .round, lineJoin: .round, miterLimit: 4, transform: tr) } else {
                    p = path.copy(using: &tr) ?? path
                }
            case .text(let s):
                isText = true
                let r = Scene.textBounds(s)
                p = CGPath(rect: r, transform: &tr)
            case .group: continue
            }
            hits.append(Hit(path: p, tip: tip, act: act, id: id, isText: isText))
            if let nid = id, n.id != nil {
                idBounds[nid] = (idBounds[nid] ?? .null).union(p.boundingBoxOfPath)
            }
        }
    }

    /// 倒序找第一个包含该点的、带 tip / act / id 的元素。
    public func hit(_ p: CGPoint) -> Hit? {
        for h in hits.reversed() where h.path.contains(p) || (h.isText && h.path.boundingBoxOfPath.contains(p)) { return h }
        return nil
    }

    // MARK: 绘制

    static func font(_ s: TextSpec) -> NSFont {
        s.mono ? .monospacedSystemFont(ofSize: s.size, weight: s.bold ? .bold : .regular) : .systemFont(ofSize: s.size, weight: s.bold ? .bold : .regular)
    }

    /// 行高与字号之比：与 core.hello 交给核心的 metrics（line_height / size）一致，核心排版与界面绘制用同一个行高。
    static let lineRatio: CGFloat = {
        let f = NSFont.systemFont(ofSize: 13)
        return NSLayoutManager().defaultLineHeight(for: f) / 13
    }()

    /// 文字块的版式（docs/desktop.md §8.4 补充约定）：行高 = 字号 × lineRatio；base 对整块生效
    /// （top 第一行顶端、middle 整块居中、bottom 最后一行底端、alphabetic 第一行基线在 y）；每行字身（ascent + descent）在行高里居中。
    /// 返回 (整块上边, 行高, 第一行基线相对整块上边的偏移)。
    static func textLayout(_ s: TextSpec, _ f: NSFont) -> (top: CGFloat, lh: CGFloat, baseline: CGFloat) {
        let lh = s.size * lineRatio
        let body = f.ascender - f.descender
        let baseline = (lh - body) / 2 + f.ascender
        let n = CGFloat(s.lines.count)
        let top: CGFloat
        switch s.base {
        case "top": top = 0
        case "middle": top = -n * lh / 2
        case "bottom": top = -n * lh
        default: top = -baseline
        }
        return (top, lh, baseline)
    }

    static func textBounds(_ s: TextSpec) -> CGRect {
        let f = font(s)
        var w: CGFloat = 0
        for l in s.lines { w = max(w, (l as NSString).size(withAttributes: [.font: f]).width) }
        if let m = s.maxW { w = min(w, m) }
        let lay = textLayout(s, f)
        let h = lay.lh * CGFloat(s.lines.count)
        let x: CGFloat = s.anchor == "middle" ? s.x - w / 2 : (s.anchor == "end" ? s.x - w : s.x)
        let r = CGRect(x: x, y: s.y + lay.top, width: w, height: h)
        guard s.rot != 0 else { return r }
        // 旋转的文字：外框按绕 (x, y) 旋转后的包围盒
        var t = CGAffineTransform(translationX: s.x, y: s.y).rotated(by: s.rot * .pi / 180).translatedBy(x: -s.x, y: -s.y)
        return CGPath(rect: r, transform: &t).boundingBoxOfPath
    }

    /// 在 y 向下的上下文里画整个场景（ctx 已按需要缩放、平移）。offsets：按 id 额外平移（ER 图拖动中的表）。
    public func draw(in ctx: CGContext, offsets: [String: CGPoint] = [:], skipIDs: Bool = false, onlyIDs: Bool = false) {
        if let bg = background {
            ctx.setFillColor(bg)
            ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        }
        for n in nodes {
            if onlyIDs && n.id == nil { continue }
            if skipIDs && n.id != nil { continue }
            Scene.draw(n, ctx, offsets: offsets)
        }
    }

    public func drawNodes(_ list: [Node], in ctx: CGContext, offsets: [String: CGPoint]) {
        for n in list { Scene.draw(n, ctx, offsets: offsets) }
    }

    static func draw(_ n: Node, _ ctx: CGContext, offsets: [String: CGPoint]) {
        ctx.saveGState()
        defer { ctx.restoreGState() }
        if let id = n.id, let o = offsets[id] { ctx.translateBy(x: o.x, y: o.y) }
        switch n.kind {
        case .group(let kids, let clip, let opacity, let tx, let ty):
            // clip 是父坐标系里的矩形：先裁剪，再平移
            if let c = clip { ctx.clip(to: c) }
            ctx.translateBy(x: tx, y: ty)
            if opacity < 1 { ctx.setAlpha(opacity); ctx.beginTransparencyLayer(auxiliaryInfo: nil) }
            for k in kids { draw(k, ctx, offsets: offsets) }
            if opacity < 1 { ctx.endTransparencyLayer() }
        case .text(let s):
            drawText(s, ctx)
        default:
            let path = CGMutablePath()
            switch n.kind {
            case .rect(let r, let rad):
                if rad > 0 { path.addRoundedRect(in: r, cornerWidth: min(rad, r.width / 2), cornerHeight: min(rad, r.height / 2)) } else { path.addRect(r) }
            case .circle(let c, let rad): path.addEllipse(in: CGRect(x: c.x - rad, y: c.y - rad, width: rad * 2, height: rad * 2))
            case .line(let a, let b): path.move(to: a); path.addLine(to: b)
            case .path(let p): path.addPath(p)
            default: break
            }
            if let f = n.fill {
                switch f {
                case .color(let c):
                    ctx.addPath(path); ctx.setFillColor(c); ctx.fillPath()
                case .linear(let a, let b, let g):
                    ctx.saveGState(); ctx.addPath(path); ctx.clip()
                    ctx.drawLinearGradient(g, start: a, end: b, options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
                    ctx.restoreGState()
                }
            }
            if let s = n.stroke, n.sw > 0 {
                ctx.addPath(path)
                ctx.setStrokeColor(s)
                ctx.setLineWidth(n.sw)
                ctx.setLineCap(n.cap)
                ctx.setLineJoin(n.join)
                if !n.dash.isEmpty { ctx.setLineDash(phase: 0, lengths: n.dash) }
                ctx.strokePath()
            }
        }
    }

    static func drawText(_ s: TextSpec, _ ctx: CGContext) {
        let f = font(s)
        let lh = s.size * lineRatio
        let attrsKey = NSAttributedString.Key(kCTForegroundColorFromContextAttributeName as String)
        ctx.saveGState()
        ctx.translateBy(x: s.x, y: s.y)
        if s.rot != 0 { ctx.rotate(by: s.rot * .pi / 180) }
        ctx.setFillColor(s.color)
        ctx.textMatrix = CGAffineTransform(scaleX: 1, y: -1)
        let lay = textLayout(s, f)
        let firstBaseline = lay.top + lay.baseline
        for (i, text) in s.lines.enumerated() {
            var line = CTLineCreateWithAttributedString(NSAttributedString(string: text, attributes: [.font: f, attrsKey: true]))
            var w = CGFloat(CTLineGetTypographicBounds(line, nil, nil, nil))
            if let m = s.maxW, w > m {
                let ell = CTLineCreateWithAttributedString(NSAttributedString(string: "…", attributes: [.font: f, attrsKey: true]))
                if let t = CTLineCreateTruncatedLine(line, Double(m), .end, ell) { line = t; w = m }
            }
            let x: CGFloat = s.anchor == "middle" ? -w / 2 : (s.anchor == "end" ? -w : 0)
            ctx.textPosition = CGPoint(x: x, y: firstBaseline + CGFloat(i) * lh)
            CTLineDraw(line, ctx)
        }
        ctx.restoreGState()
    }

    /// 画到位图（导出 PNG；核心不做栅格化）。
    public func png(scale: CGFloat = 2, offsets: [String: CGPoint] = [:], background fallback: NSColor = .white) -> Data? {
        let w = Int(ceil(width * scale)), h = Int(ceil(height * scale))
        guard w > 0, h > 0, let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: w, pixelsHigh: h, bitsPerSample: 8, samplesPerPixel: 4,
                                                       hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0),
              let gc = NSGraphicsContext(bitmapImageRep: rep) else { return nil }
        let ctx = gc.cgContext
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = gc
        ctx.translateBy(x: 0, y: CGFloat(h))
        ctx.scaleBy(x: scale, y: -scale)
        if background == nil { ctx.setFillColor(fallback.cgColor); ctx.fill(CGRect(x: 0, y: 0, width: width, height: height)) }
        draw(in: ctx, offsets: offsets)
        NSGraphicsContext.restoreGraphicsState()
        return rep.representation(using: .png, properties: [:])
    }
}
