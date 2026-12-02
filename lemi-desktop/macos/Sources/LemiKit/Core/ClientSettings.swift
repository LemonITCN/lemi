import Foundation

/// 客户端设置（core.settings，docs/desktop.md §9.6），由核心保存在数据目录的 client.json。
/// 自由内容（核心只合并第一层）：tabs（按「服务器/工作空间」存打开的标签）、layouts（按「服务器/连接/库」存 ER 图布局）、
/// ui（macOS 自己的东西：ai_open、active_tab、tree_order、export_format、agent_last）。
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

    /// ui 下的一项（各端自由内容）。
    public func ui(_ key: String) -> JSON { raw["ui"][key] }

    public func setUI(_ key: String, _ value: JSON) {
        var u = raw["ui"]
        if !u.isObject { u = [:] }
        u[key] = value
        update(["ui": u])
    }

    /// 第一层合并的自由内容（tabs / layouts）里的一项；值为 null 时删掉它。
    public func setEntry(_ section: String, _ key: String, _ value: JSON) {
        var sec = raw[section]
        if !sec.isObject { sec = [:] }
        sec[key] = value
        var local = raw
        var shown = sec
        if value.isNull { var o = shown.object ?? JSONObject(); o[key] = nil; shown = .object(o) }
        local[section] = shown
        raw = local
        changed.emit()
        var patch = JSONObject()
        var one = JSONObject()
        one[key] = value
        patch[section] = .object(one)
        Task { @MainActor in _ = try? await Core.shared.call("core.settings.set", .object(patch)) }
    }

    // MARK: 字段
    public var lang: String { raw["lang"].str }
    public var theme: String { raw["theme"].string ?? "system" }
    public var zoom: Double {
        let z = raw["zoom"].double ?? 1
        return z > 3 ? z / 100 : (z > 0 ? z : 1)
    }
    public var editorFontName: String { raw["editor"]["font"].str }
    public var editorFontSize: Int { clamp(raw["editor"]["font_size"].int ?? 13, 6, 72) }
    public var tabSize: Int { clamp(raw["editor"]["tab_size"].int ?? 2, 1, 16) }
    public var wordWrap: Bool { raw["editor"]["word_wrap"].bool ?? false }
    public var lineNumbers: Bool { raw["editor"]["line_numbers"].bool ?? true }
    public var gridFontSize: Int { clamp(raw["grid"]["font_size"].int ?? 13, 6, 72) }
    public var gridRowHeight: Int { clamp(raw["grid"]["row_height"].int ?? 24, 12, 80) }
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
