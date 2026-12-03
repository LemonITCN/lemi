import AppKit

/// 语义颜色：核心 core.palette 下发（docs/desktop.md §8.3），浅色与深色各取一份，
/// 生成随外观切换的动态 NSColor。状态色一律取这里，保证三端一致；还没加载时退回系统颜色。
public enum Palette {
    private static var light: [String: JSON] = [:]
    private static var dark: [String: JSON] = [:]
    private static var cache: [String: NSColor] = [:]
    public static let changed = Signal<Void>()

    public static func load(light l: JSON, dark d: JSON) {
        var a: [String: JSON] = [:], b: [String: JSON] = [:]
        flatten(l["colors"].isObject ? l["colors"] : l, "", &a)
        flatten(d["colors"].isObject ? d["colors"] : d, "", &b)
        light = a
        dark = b
        cache.removeAll()
        changed.emit()
    }

    private static func flatten(_ j: JSON, _ prefix: String, _ out: inout [String: JSON]) {
        if case .object(let o) = j {
            for (k, v) in o.pairs {
                let key = prefix.isEmpty ? k : prefix + "." + k
                if v.isObject { flatten(v, key, &out) } else { out[key] = v }
            }
        }
    }

    public static var isLoaded: Bool { !light.isEmpty }

    /// 动态颜色：随视图外观在浅色/深色之间切换。
    public static func color(_ key: String) -> NSColor {
        if let c = cache[key] { return c }
        let lc = light[key]?.string.flatMap { NSColor(hex: $0) }
        let dc = dark[key]?.string.flatMap { NSColor(hex: $0) }
        let fb = fallback(key)
        let c: NSColor
        if lc == nil && dc == nil {
            c = fb
        } else {
            c = dynamicColor(light: lc ?? dc!, dark: dc ?? lc!, name: "lemi." + key)
        }
        cache[key] = c
        return c
    }

    /// 浅色/深色两个值组成的动态颜色。提供方闭包可能在绘制线程调用，所以不带主线程隔离。
    public static func dynamicColor(light: NSColor, dark: NSColor, name: String? = nil) -> NSColor {
        let box = ColorPair(light: light, dark: dark)
        return NSColor(name: name.map { NSColor.Name($0) }, dynamicProvider: box.provider)
    }

    /// 颜色数组（chart.series）。
    public static func colors(_ key: String, dark isDark: Bool) -> [NSColor] {
        let src = isDark ? (dark[key] ?? light[key]) : (light[key] ?? dark[key])
        let list = src?.arrayValue.compactMap { $0.string.flatMap { NSColor(hex: $0) } } ?? []
        if !list.isEmpty { return list }
        return [.systemBlue, .systemGreen, .systemOrange, .systemRed, .systemPurple, .systemTeal, .systemPink, .systemYellow]
    }

    public static func syntax(_ type: String) -> NSColor { color("syntax." + type) }

    nonisolated final class ColorPair: @unchecked Sendable {
        let light: NSColor, dark: NSColor
        init(light: NSColor, dark: NSColor) { self.light = light; self.dark = dark }
        var provider: @Sendable (NSAppearance) -> NSColor {
            { [self] ap in
                let m = ap.bestMatch(from: [.aqua, .darkAqua, .vibrantLight, .vibrantDark])
                return (m == .darkAqua || m == .vibrantDark) ? self.dark : self.light
            }
        }
    }

    private static func fallback(_ key: String) -> NSColor {
        switch key {
        case "accent": return .controlAccentColor
        case "danger", "prod_border", "health.down": return .systemRed
        case "warning", "health.partial": return .systemOrange
        case "success", "health.up": return .systemGreen
        case "info": return .systemBlue
        case "text": return .labelColor
        case "text_secondary": return .secondaryLabelColor
        case "border": return .separatorColor
        case "bg": return .textBackgroundColor
        case "bg_alt": return .controlBackgroundColor
        case "selection": return NSColor.selectedContentBackgroundColor.withAlphaComponent(0.28)
        case "grid_modified": return NSColor.systemYellow.withAlphaComponent(0.28)
        case "grid_inserted": return NSColor.systemGreen.withAlphaComponent(0.2)
        case "grid_deleted": return NSColor.systemRed.withAlphaComponent(0.16)
        case "grid_null", "health.none": return .tertiaryLabelColor
        case "env_test": return .systemOrange
        case "env_dev": return .systemGreen
        case "syntax.keyword": return .systemPink
        case "syntax.function": return .systemTeal
        case "syntax.type": return .systemPurple
        case "syntax.string": return .systemRed
        case "syntax.number": return .systemBlue
        case "syntax.comment": return .secondaryLabelColor
        case "syntax.quoted_ident", "syntax.field": return .systemBrown
        case "syntax.variable": return .systemOrange
        case "syntax.command": return .systemPink
        case "syntax.error": return .systemRed
        case "syntax.operator", "syntax.punct", "syntax.ident": return .labelColor
        default: return .labelColor
        }
    }
}
