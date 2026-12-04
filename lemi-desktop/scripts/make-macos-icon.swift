// 生成 macOS 应用图标 AppIcon.icns（build-macos.sh 调用）：把 Packaging/AppIcon-1024.png（scripts/brand/gen-brand.py
// 按主图标 scripts/brand/icon.svg 生成，已按 macOS 图标网格留白、带投影）缩放成 iconset 各尺寸，再用 iconutil 打包。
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
let source = URL(fileURLWithPath: #filePath).deletingLastPathComponent().appendingPathComponent("../macos/Packaging/AppIcon-1024.png").standardized
guard let src = NSImage(contentsOf: source), let cg = src.cgImage(forProposedRect: nil, context: nil, hints: nil) else {
    FileHandle.standardError.write("读不到 \(source.path)\n".data(using: .utf8)!)
    exit(1)
}

func render(_ px: Int) -> Data {
    let cs = CGColorSpace(name: CGColorSpace.sRGB)!
    let ctx = CGContext(data: nil, width: px, height: px, bitsPerComponent: 8, bytesPerRow: 0, space: cs,
                        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    ctx.interpolationQuality = .high
    ctx.draw(cg, in: CGRect(x: 0, y: 0, width: px, height: px))
    let rep = NSBitmapImageRep(cgImage: ctx.makeImage()!)
    return rep.representation(using: .png, properties: [:])!
}

let iconset = FileManager.default.temporaryDirectory.appendingPathComponent("Lemi-\(UUID().uuidString).iconset")
try! FileManager.default.createDirectory(at: iconset, withIntermediateDirectories: true)
for s in [16, 32, 128, 256, 512] {
    try! render(s).write(to: iconset.appendingPathComponent("icon_\(s)x\(s).png"))
    try! render(s * 2).write(to: iconset.appendingPathComponent("icon_\(s)x\(s)@2x.png"))
}
let p = Process()
p.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
p.arguments = ["-c", "icns", iconset.path, "-o", output.path]
try! p.run()
p.waitUntilExit()
try? FileManager.default.removeItem(at: iconset)
if p.terminationStatus != 0 {
    FileHandle.standardError.write("iconutil 失败（退出码 \(p.terminationStatus)）\n".data(using: .utf8)!)
    exit(1)
}
