import Foundation

/// 客户端设置（core.settings，docs/desktop.md §9.6），由核心保存在数据目录的 client.json。
/// 界面另外用到的几个字段（布局类，均可安全丢弃）：
///   erd_layouts {"<服务器>/<连接>/<库>": {表: [x, y]}}、tree_order {"<服务器>/<空间>": [连接 ID]}、
///   open_tabs {tabs: [...], active}、ai_width、sidebar_width。
public final class ClientSettings {
    public static let shared = ClientSettings()
    public private(set) var raw: JSON = [:]
    public let changed = Signal<Void>()

    private init() {}

    public func load(_ j: JSON) {
        raw = j.isObject ? j : [:]
        changed.emit()
    }

    /// 改部分字段：先本地生效，再交给核心保存（核心返回完整设置时以它为准）。
    public func update(_ patch: JSON) {
        var r = raw
        for (k, v) in patch.object?.pairs ?? [] { r[k] = v }
        raw = r
        changed.emit()
        Task { @MainActor in
            if let saved = try? await Core.shared.call("core.settings.set", patch), saved.isObject {
                var merged = self.raw
                for (k, v) in saved.object?.pairs ?? [] { merged[k] = v }
                self.raw = merged
            }
        }
    }

    /// 嵌套字段（editor.font_size 之类）只改其中一项。
    public func update(section: String, key: String, _ v: JSON) {
        var s = raw[section]
        if !s.isObject { s = [:] }
        s[key] = v
        update([section: s] as JSON)
    }

    // MARK: 字段
    public var lang: String { raw["lang"].str }
    public var theme: String { raw["theme"].string ?? "system" }
    public var zoom: Double {
        let z = raw["zoom"].double ?? 1
        return z > 3 ? z / 100 : (z > 0 ? z : 1)
    }
    public var editorFontName: String { raw["editor"]["font"].str }
    public var editorFontSize: Int { clamp(raw["editor"]["font_size"].int ?? 12, 9, 32) }
    public var tabSize: Int { clamp(raw["editor"]["tab_size"].int ?? 4, 1, 8) }
    public var wordWrap: Bool { raw["editor"]["word_wrap"].bool ?? false }
    public var lineNumbers: Bool { raw["editor"]["line_numbers"].bool ?? true }
    public var gridFontSize: Int { clamp(raw["grid"]["font_size"].int ?? 12, 9, 24) }
    public var gridRowHeight: Int { clamp(raw["grid"]["row_height"].int ?? 22, 18, 48) }
    public var pageSize: Int { clamp(raw["grid"]["page_size"].int ?? 500, 50, 100_000) }
    public var nullText: String { raw["grid"]["null_text"].string ?? "NULL" }
    public var dateFormat: String { raw["grid"]["date_format"].str }
    /// quit / dock / menubar；空表示还没选（开着对外服务首次关窗时询问）。
    public var closeAction: String { raw["close_action"].str }
    public var confirmQuit: Bool { raw["confirm_quit"].bool ?? true }
    public var restoreTabs: Bool { raw["restore_tabs"].bool ?? true }
    public var checkUpdate: Bool { raw["check_update"].bool ?? true }
    public var lastServer: String { raw["last_server"].str }
    public var recentFiles: [String] { raw["recent_files"].stringArray }

    public func addRecentFile(_ path: String) {
        var list = recentFiles.filter { $0 != path }
        list.insert(path, at: 0)
        update(["recent_files": JSON(Array(list.prefix(12)))])
    }

    private func clamp(_ v: Int, _ lo: Int, _ hi: Int) -> Int { min(hi, max(lo, v)) }
}
