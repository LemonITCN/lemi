import AppKit
import XCTest
@testable import LemiKit

/// 把组件离屏画成 PNG（不显示窗口、不截屏）。输出目录：环境变量 LEMI_RENDER_OUT，默认临时目录。
/// 这些测试只验证组件能画出来、不崩溃；数据是测试里手写的固定值。
final class RenderTests: XCTestCase {
    @MainActor var outDir: URL {
        let d = ProcessInfo.processInfo.environment["LEMI_RENDER_OUT"].map { URL(fileURLWithPath: $0) }
            ?? FileManager.default.temporaryDirectory.appendingPathComponent("lemi-render-tests")
        try? FileManager.default.createDirectory(at: d, withIntermediateDirectories: true)
        return d
    }

    @MainActor func snapshot(_ v: NSView, _ name: String, dark: Bool = false) throws {
        v.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        v.layoutSubtreeIfNeeded()
        guard let rep = v.bitmapImageRepForCachingDisplay(in: v.bounds) else { XCTFail("no rep"); return }
        v.cacheDisplay(in: v.bounds, to: rep)
        let data = rep.representation(using: .png, properties: [:])!
        try data.write(to: outDir.appendingPathComponent(name + ".png"))
    }

    @MainActor func testGridRenders() throws {
        _ = NSApplication.shared
        let g = DataGridView(frame: NSRect(x: 0, y: 0, width: 900, height: 360))
        let cols: [ResultColumn] = [
            ResultColumn(["name": "id", "type": "BIGINT", "kind": "int", "pk": true, "table": "users"]),
            ResultColumn(["name": "name", "type": "VARCHAR(64)", "kind": "string", "table": "users"]),
            ResultColumn(["name": "email", "type": "VARCHAR(255)", "kind": "string", "table": "users"]),
            ResultColumn(["name": "avatar", "type": "BLOB", "kind": "binary", "table": "users"]),
            ResultColumn(["name": "profile", "type": "JSON", "kind": "json", "table": "users"]),
            ResultColumn(["name": "created_at", "type": "DATETIME", "kind": "datetime", "table": "users"]),
        ]
        var rows: [[JSON]] = []
        for i in 1...200 {
            rows.append([JSON(String(i)), JSON("用户 \(i)"), i % 7 == 0 ? .null : JSON("user\(i)@example.com"),
                         ["$bin": "iVBORw0KGgo=", "len": 2048], JSON("{\"lang\":\"zh\",\"n\":\(i)}"), "2026-12-01 10:00:00"])
        }
        g.editable = true
        g.setData(columns: cols, rows: rows)
        g.model.set(1, 1, "改过的名字")
        g.model.toggleDelete([3])
        g.addRow()
        try snapshot(g, "grid-light")
        try snapshot(g, "grid-dark", dark: true)
        g.toggleTranspose()
        try snapshot(g, "grid-transposed")
    }
}
