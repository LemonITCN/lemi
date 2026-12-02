import AppKit

/// 字体、尺寸与外观。程序内缩放（67%–200%，同网页版）调整界面字体与表格行高，metrics 随之更新（docs/desktop.md §9.4）。
public enum Theme {
    public static private(set) var zoom: CGFloat = 1
    /// 缩放或外观变了：各视图重新取字体、重新布局。
    public static let changed = Signal<Void>()
    public static let zoomSteps: [Int] = [67, 75, 80, 90, 100, 110, 125, 150, 175, 200]

    public static func setZoom(_ z: CGFloat) {
        let v = min(2, max(0.67, z))
        guard abs(v - zoom) > 0.001 else { return }
        zoom = v
        changed.emit()
    }

    /// 当前是否深色（看应用外观；没设置时跟随系统）。
    public static var isDark: Bool {
        let ap = NSApp?.effectiveAppearance ?? NSAppearance.currentDrawing()
        return ap.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
    }

    /// 设置里的外观：system / light / dark。
    public static func applyAppearance(_ mode: String) {
        switch mode {
        case "light": NSApp.appearance = NSAppearance(named: .aqua)
        case "dark": NSApp.appearance = NSAppearance(named: .darkAqua)
        default: NSApp.appearance = nil
        }
    }

    public static func s(_ v: CGFloat) -> CGFloat { (v * zoom).rounded(.toNearestOrAwayFromZero) }

    // MARK: 字体
    public static var uiSize: CGFloat { 13 * zoom }
    public static var smallSize: CGFloat { 11 * zoom }
    public static var font: NSFont { .systemFont(ofSize: uiSize) }
    public static var smallFont: NSFont { .systemFont(ofSize: smallSize) }
    public static var boldFont: NSFont { .systemFont(ofSize: uiSize, weight: .semibold) }
    public static func font(_ size: CGFloat, _ weight: NSFont.Weight = .regular) -> NSFont { .systemFont(ofSize: size * zoom, weight: weight) }
    public static func mono(_ size: CGFloat) -> NSFont { .monospacedSystemFont(ofSize: size * zoom, weight: .regular) }

    /// 编辑器字体（设置 → 编辑器）。
    public static var editorFont: NSFont {
        let st = ClientSettings.shared
        let size = CGFloat(st.editorFontSize) * zoom
        if !st.editorFontName.isEmpty, let f = NSFont(name: st.editorFontName, size: size) { return f }
        return .monospacedSystemFont(ofSize: size, weight: .regular)
    }

    /// 表格字体与行高（设置 → 表格）。数字等宽，便于对齐。
    public static var gridFont: NSFont { .monospacedDigitSystemFont(ofSize: CGFloat(ClientSettings.shared.gridFontSize) * zoom, weight: .regular) }
    public static var gridHeaderFont: NSFont { .systemFont(ofSize: CGFloat(ClientSettings.shared.gridFontSize) * zoom, weight: .semibold) }
    public static var gridRowHeight: CGFloat { (CGFloat(ClientSettings.shared.gridRowHeight) * zoom).rounded() }
    /// 对象树、列表的紧凑行高（约 22–24）。
    public static var rowHeight: CGFloat { (22 * zoom).rounded() }
}

/// 界面字体的度量，交给核心排版用（docs/desktop.md §4.3 metrics）。
public enum Metrics {
    public static func current() -> JSON {
        let size = Theme.uiSize
        let font = NSFont.systemFont(ofSize: size)
        let attrs: [NSAttributedString.Key: Any] = [.font: font]
        var ascii: [JSON] = []
        for c in 32...126 {
            let s = String(UnicodeScalar(UInt8(c)))
            ascii.append(JSON(round2((s as NSString).size(withAttributes: attrs).width)))
        }
        let cjk = ("中" as NSString).size(withAttributes: attrs).width
        let avg = ("abcdefghijklmnopqrstuvwxyz" as NSString).size(withAttributes: attrs).width / 26
        let mono = Theme.editorFont
        let monoW = ("0" as NSString).size(withAttributes: [.font: mono]).width
        let lm = NSLayoutManager()
        return [
            "font": JSON(font.fontName),
            "size": JSON(round2(size)),
            "line_height": JSON(round2(lm.defaultLineHeight(for: font))),
            "ascent": JSON(round2(font.ascender)),
            "descent": JSON(round2(abs(font.descender))),
            "ascii": .array(ascii),
            "cjk": JSON(round2(cjk)),
            "default": JSON(round2(avg)),
            "mono": ["font": JSON(mono.fontName), "char": JSON(round2(monoW))],
        ]
    }

    private static func round2(_ v: CGFloat) -> Double { (Double(v) * 100).rounded() / 100 }
}
