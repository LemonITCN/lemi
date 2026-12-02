// 生成 macOS 应用图标 AppIcon.icns（build-macos.sh 调用）：图形与网页版 Logo.vue / favicon.svg 相同——
// 深色圆角底 #1b1f24 上一个柠檬绿 #c6e04a 线框数据库圆柱。按 macOS 图标网格：1024 画布里图形占 824，四周留白放阴影。
//
// 用法：swift make-macos-icon.swift <输出 .icns 路径>
// 依赖系统自带的 iconutil；不打开任何窗口。
import AppKit

let args = CommandLine.arguments
guard args.count == 2 else {
    FileHandle.standardError.write("用法：swift make-macos-icon.swift <输出 .icns 路径>\n".data(using: .utf8)!)
    exit(2)
}
let output = URL(fileURLWithPath: args[1])

func color(_ hex: UInt32, _ alpha: CGFloat = 1) -> CGColor {
    CGColor(srgbRed: CGFloat((hex >> 16) & 0xFF) / 255, green: CGFloat((hex >> 8) & 0xFF) / 255, blue: CGFloat(hex & 0xFF) / 255, alpha: alpha)
}

/// 画一张 px×px 的图标（坐标按 1024 设计，y 向下，与 SVG 一致）。
func render(_ px: Int) -> Data {
    let cs = CGColorSpace(name: CGColorSpace.sRGB)!
    let ctx = CGContext(data: nil, width: px, height: px, bitsPerComponent: 8, bytesPerRow: 0, space: cs,
                        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    let k = CGFloat(px) / 1024
    ctx.scaleBy(x: k, y: k)
    ctx.translateBy(x: 0, y: 1024)
    ctx.scaleBy(x: 1, y: -1)
    ctx.setShouldAntialias(true)
    ctx.interpolationQuality = .high

    // 底板：824×824，圆角 185（macOS 图标网格），带一层柔和的投影
    let body = CGRect(x: 100, y: 100, width: 824, height: 824)
    let shape = CGPath(roundedRect: body, cornerWidth: 185, cornerHeight: 185, transform: nil)
    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0, height: 10), blur: 28, color: color(0x000000, 0.35))
    ctx.addPath(shape)
    ctx.setFillColor(color(0x1b1f24))
    ctx.fillPath()
    ctx.restoreGState()
    // 底板上浅下深的渐变与一圈细高光，小尺寸下也能和深色程序坞区分开
    ctx.saveGState()
    ctx.addPath(shape)
    ctx.clip()
    let grad = CGGradient(colorsSpace: cs, colors: [color(0x2a3038), color(0x1b1f24), color(0x15181c)] as CFArray, locations: [0, 0.55, 1])!
    ctx.drawLinearGradient(grad, start: CGPoint(x: 512, y: 100), end: CGPoint(x: 512, y: 924), options: [])
    ctx.restoreGState()
    ctx.saveGState()
    ctx.addPath(CGPath(roundedRect: body.insetBy(dx: 2, dy: 2), cornerWidth: 183, cornerHeight: 183, transform: nil))
    ctx.setStrokeColor(color(0xffffff, 0.10))
    ctx.setLineWidth(4)
    ctx.strokePath()
    ctx.restoreGState()

    // 圆柱：沿用 64×64 的 SVG 坐标，等比放进底板
    let s = body.width / 64
    ctx.saveGState()
    ctx.translateBy(x: body.minX, y: body.minY)
    ctx.scaleBy(x: s, y: s)
    ctx.setStrokeColor(color(0xc6e04a))
    ctx.setLineWidth(4)
    ctx.setLineCap(.butt)
    ctx.setLineJoin(.round)
    // <ellipse cx="32" cy="18" rx="16" ry="6"/>
    ctx.strokeEllipse(in: CGRect(x: 16, y: 12, width: 32, height: 12))
    // <path d="M16 18v28c0 3.3 7.2 6 16 6s16-2.7 16-6V18"/>
    let p1 = CGMutablePath()
    p1.move(to: CGPoint(x: 16, y: 18))
    p1.addLine(to: CGPoint(x: 16, y: 46))
    p1.addCurve(to: CGPoint(x: 32, y: 52), control1: CGPoint(x: 16, y: 49.3), control2: CGPoint(x: 23.2, y: 52))
    p1.addCurve(to: CGPoint(x: 48, y: 46), control1: CGPoint(x: 40.8, y: 52), control2: CGPoint(x: 48, y: 49.3))
    p1.addLine(to: CGPoint(x: 48, y: 18))
    ctx.addPath(p1)
    ctx.strokePath()
    // <path d="M16 32c0 3.3 7.2 6 16 6s16-2.7 16-6"/>
    let p2 = CGMutablePath()
    p2.move(to: CGPoint(x: 16, y: 32))
    p2.addCurve(to: CGPoint(x: 32, y: 38), control1: CGPoint(x: 16, y: 35.3), control2: CGPoint(x: 23.2, y: 38))
    p2.addCurve(to: CGPoint(x: 48, y: 32), control1: CGPoint(x: 40.8, y: 38), control2: CGPoint(x: 48, y: 35.3))
    ctx.addPath(p2)
    ctx.strokePath()
    ctx.restoreGState()

    let rep = NSBitmapImageRep(cgImage: ctx.makeImage()!)
    return rep.representation(using: .png, properties: [:])!
}

let fm = FileManager.default
let iconset = fm.temporaryDirectory.appendingPathComponent("lemi-\(UUID().uuidString).iconset")
try fm.createDirectory(at: iconset, withIntermediateDirectories: true)
defer { try? fm.removeItem(at: iconset) }
for base in [16, 32, 128, 256, 512] {
    try render(base).write(to: iconset.appendingPathComponent("icon_\(base)x\(base).png"))
    try render(base * 2).write(to: iconset.appendingPathComponent("icon_\(base)x\(base)@2x.png"))
}
try fm.createDirectory(at: output.deletingLastPathComponent(), withIntermediateDirectories: true)
let p = Process()
p.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
p.arguments = ["-c", "icns", "-o", output.path, iconset.path]
try p.run()
p.waitUntilExit()
guard p.terminationStatus == 0 else {
    FileHandle.standardError.write("iconutil 失败（退出码 \(p.terminationStatus)）\n".data(using: .utf8)!)
    exit(1)
}
// 另存一张 1024 的 PNG 预览（与 .icns 同目录，打包时不用）
if ProcessInfo.processInfo.environment["LEMI_ICON_PREVIEW"] != nil {
    try render(1024).write(to: output.deletingPathExtension().appendingPathExtension("png"))
}
