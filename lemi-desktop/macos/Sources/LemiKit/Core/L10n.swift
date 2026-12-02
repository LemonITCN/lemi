import Foundation

/// 界面文案：全部来自核心 core.strings（docs/desktop.md §8.1），界面不写死中英文。
/// 查找顺序：带 .macos 后缀的键 → 原键。占位符 {name} 由这里替换。
/// 核心起不来时（找不到程序、启动失败）还没有文案，先用随应用打包的文案文件兜底。
public enum L10n {
    public static private(set) var lang = "zh-CN"
    private static var table: [String: String] = [:]
    private static var fallback: [String: String] = [:]
    /// 自测时记录界面用到但核心没有的键（写进 report.json）。
    public static private(set) var missing = Set<String>()

    /// 系统语言：中文用 zh-CN，其余用 en。
    public static var systemLang: String {
        let pref = Locale.preferredLanguages.first?.lowercased() ?? "en"
        return pref.hasPrefix("zh") ? "zh-CN" : "en"
    }

    public static func setLang(_ l: String) { lang = l == "en" ? "en" : "zh-CN" }

    public static func load(_ strings: JSON, lang l: String) {
        setLang(l)
        var t: [String: String] = [:]
        flatten(strings, prefix: "", into: &t)
        table = t
    }

    /// 兜底文案（核心起不来时用）：应用包 Resources/strings 下的 web / desktop / macos.<语言>.json，
    /// 按核心同样的顺序合并（后面的覆盖前面的）；开发时可用 LEMI_STRINGS_DIR 指向 lemi-service/internal/desktop/strings。
    public static func loadFallback(lang l: String) {
        setLang(l)
        var dirs: [URL] = []
        if let d = ProcessInfo.processInfo.environment["LEMI_STRINGS_DIR"] { dirs.append(URL(fileURLWithPath: d)) }
        if let r = Bundle.main.resourceURL { dirs.append(r.appendingPathComponent("strings")) }
        for d in dirs {
            var t: [String: String] = [:]
            var found = false
            for f in ["web", "desktop", "macos"] {
                let url = d.appendingPathComponent("\(f).\(lang).json")
                if let data = try? Data(contentsOf: url), let j = try? JSON.parse(data) {
                    flatten(j, prefix: "", into: &t)
                    found = true
                }
            }
            if found {
                fallback = t
                return
            }
        }
    }

    private static func flatten(_ j: JSON, prefix: String, into t: inout [String: String]) {
        switch j {
        case .object(let o):
            for (k, v) in o.pairs { flatten(v, prefix: prefix.isEmpty ? k : prefix + "." + k, into: &t) }
        case .string(let s): t[prefix] = s
        case .number, .bool: t[prefix] = j.str
        default: break
        }
    }

    public static func has(_ key: String) -> Bool { table[key + ".macos"] != nil || table[key] != nil || fallback[key] != nil }

    public static func raw(_ key: String) -> String? {
        table[key + ".macos"] ?? table[key] ?? fallback[key + ".macos"] ?? fallback[key]
    }

    public static func t(_ key: String, _ args: [String: String] = [:]) -> String {
        guard var s = raw(key) else {
            missing.insert(key)
            return key
        }
        for (k, v) in args { s = s.replacingOccurrences(of: "{" + k + "}", with: v) }
        return s
    }
}

/// 取文案的简写：tr("grid.commit")、tr("table.total", ["n": "12"])。
public func tr(_ key: String, _ args: [String: String] = [:]) -> String { L10n.t(key, args) }
public func tr(_ key: String, n: Int) -> String { L10n.t(key, ["n": String(n)]) }
