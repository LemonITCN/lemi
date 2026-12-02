import AppKit

/// 图标：核心 core.icons 下发的路径命令（与网页版同一套 24×24 描边图标，docs/desktop.md §8.2），
/// 用 CGPath 画成任意尺寸的 NSImage。不用 SF Symbols、不用 emoji。
public enum Icons {
    /// 一个部件：描边 / 填充，可带透明度、虚线（24 视窗下的长度）与自己的颜色（优先于图标颜色与当前文字色）
    nonisolated struct Part { let path: CGPath; let stroke: Bool; let fill: Bool; let opacity: CGFloat; let dash: [CGFloat]; let color: NSColor? }
    nonisolated struct Def { let w: CGFloat; let h: CGFloat; let parts: [Part]; let color: NSColor? }

    // 只在启动时（主线程）写一次，绘制时可能在任意线程读
    nonisolated(unsafe) private static var defs: [String: Def] = [:]
    private static var cache: [String: NSImage] = [:]

    public static func load(_ j: JSON) {
        let root = j["icons"].isObject ? j["icons"] : j
        var out: [String: Def] = [:]
        for (name, v) in root.object?.pairs ?? [] {
            var parts: [Part] = []
            for p in v["parts"].arrayValue {
                let op = CGFloat(p["opacity"].double ?? 1)
                parts.append(Part(path: path(from: p["d"]), stroke: p["stroke"].bool ?? true, fill: p["fill"].boolValue,
                                  opacity: op > 0 && op < 1 ? op : 1, dash: p["dash"].arrayValue.compactMap { $0.double.map { CGFloat($0) } },
                                  color: p["color"].string.flatMap { NSColor(hex: $0) }))
            }
            let c = v["color"].string.flatMap { NSColor(hex: $0) }
            out[name] = Def(w: CGFloat(v["w"].double ?? 24), h: CGFloat(v["h"].double ?? 24), parts: parts, color: c)
        }
        defs = out
        cache.removeAll()
    }

    public static var isLoaded: Bool { !defs.isEmpty }
    public static func has(_ name: String) -> Bool { defs[name] != nil }

    /// 绘制指令里的路径命令（M L C Q Z，绝对坐标）。
    nonisolated public static func path(from d: JSON) -> CGPath {
        let p = CGMutablePath()
        for cmd in d.arrayValue {
            let a = cmd.arrayValue
            guard let op = a.first?.string else { continue }
            let n = a.dropFirst().map { CGFloat($0.double ?? 0) }
            switch op {
            case "M" where n.count >= 2: p.move(to: CGPoint(x: n[0], y: n[1]))
            case "L" where n.count >= 2:
                if p.isEmpty { p.move(to: CGPoint(x: n[0], y: n[1])) } else { p.addLine(to: CGPoint(x: n[0], y: n[1])) }
            case "C" where n.count >= 6:
                if p.isEmpty { p.move(to: CGPoint(x: n[0], y: n[1])) }
                p.addCurve(to: CGPoint(x: n[4], y: n[5]), control1: CGPoint(x: n[0], y: n[1]), control2: CGPoint(x: n[2], y: n[3]))
            case "Q" where n.count >= 4:
                if p.isEmpty { p.move(to: CGPoint(x: n[0], y: n[1])) }
                p.addQuadCurve(to: CGPoint(x: n[2], y: n[3]), control: CGPoint(x: n[0], y: n[1]))
            case "Z": if !p.isEmpty { p.closeSubpath() }
            default: break
            }
        }
        return p
    }

    /// 在给定矩形里画图标（y 向下的坐标系，例如 isFlipped 的视图）。不认识的名字画 page-empty（同网页版 Icon.vue）。
    nonisolated public static func draw(_ name: String, in rect: CGRect, color: NSColor, ctx: CGContext, lineWidth: CGFloat = 1.6) {
        guard let d = defs[name] ?? defs["page-empty"] else { return }
        ctx.saveGState()
        let s = min(rect.width / d.w, rect.height / d.h)
        ctx.translateBy(x: rect.minX + (rect.width - d.w * s) / 2, y: rect.minY + (rect.height - d.h * s) / 2)
        ctx.scaleBy(x: s, y: s)
        ctx.setLineWidth(lineWidth * 24 / max(d.w, 1))
        ctx.setLineCap(.round)
        ctx.setLineJoin(.round)
        for p in d.parts {
            ctx.saveGState()
            let c = (p.color ?? d.color ?? color).cgColor
            ctx.setStrokeColor(c)
            ctx.setFillColor(c)
            if p.opacity < 1 { ctx.setAlpha(p.opacity) }
            if !p.dash.isEmpty { ctx.setLineDash(phase: 0, lengths: p.dash) }
            if p.fill { ctx.addPath(p.path); ctx.fillPath() }
            if p.stroke { ctx.addPath(p.path); ctx.strokePath() }
            ctx.restoreGState()
        }
        ctx.restoreGState()
    }

    /// 图标图片。color 为空时是模板图（跟随控件状态着色）；有自带颜色的图标（数据库类型）用自己的颜色。
    public static func image(_ name: String, size: CGFloat = 16, color: NSColor? = nil) -> NSImage {
        let key = "\(name)|\(size)|\(color.map { $0.description } ?? "t")"
        if let im = cache[key] { return im }
        let def = defs[name]
        // 有自己颜色的图标（数据库类型、部件带色）不能当模板图，否则会被控件统一着色
        let template = color == nil && def?.color == nil && !(def?.parts.contains { $0.color != nil } ?? false)
        let im = NSImage(size: NSSize(width: size, height: size), flipped: true) { rect in
            guard let ctx = NSGraphicsContext.current?.cgContext else { return false }
            Icons.draw(name, in: rect, color: color ?? .black, ctx: ctx)
            return true
        }
        im.isTemplate = template
        im.accessibilityDescription = name
        cache[key] = im
        return im
    }

    /// 数据库类型对应的图标名（驱动 id 即图标名；没有时退回通用图标）。
    public static func driverIcon(_ driver: String, fileBased: Bool = false) -> String {
        if has(driver) { return driver }
        if driver == "postgresql", has("postgres") { return "postgres" }
        return fileBased || driver == "sqlite" ? "file" : "server"
    }
}

public extension NSColor {
    /// #rgb、#rrggbb、#rrggbbaa。
    convenience init?(hex: String) {
        var s = hex.trimmingCharacters(in: .whitespaces)
        if s.hasPrefix("#") { s.removeFirst() }
        if s.count == 3 { s = s.map { "\($0)\($0)" }.joined() }
        guard s.count == 6 || s.count == 8, let v = UInt64(s, radix: 16) else { return nil }
        let r, g, b, a: CGFloat
        if s.count == 8 {
            r = CGFloat((v >> 24) & 0xFF) / 255; g = CGFloat((v >> 16) & 0xFF) / 255
            b = CGFloat((v >> 8) & 0xFF) / 255; a = CGFloat(v & 0xFF) / 255
        } else {
            r = CGFloat((v >> 16) & 0xFF) / 255; g = CGFloat((v >> 8) & 0xFF) / 255
            b = CGFloat(v & 0xFF) / 255; a = 1
        }
        self.init(srgbRed: r, green: g, blue: b, alpha: a)
    }
}
