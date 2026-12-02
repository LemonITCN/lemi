import Foundation

/// 工作空间（来自 /api/v1/bootstrap 的 workspaces）。
public struct Workspace: Equatable {
    public let id: String
    public let name: String
    public let description: String
    public let myRole: String
    init(_ j: JSON) {
        id = j["id"].str; name = j["name"].str; description = j["description"].str; myRole = j["my_role"].str
    }
    static let rank = ["viewer": 1, "member": 2, "admin": 3, "owner": 4]
    public func atLeast(_ role: String, isInstanceAdmin: Bool = false) -> Bool {
        let mine = myRole.isEmpty && isInstanceAdmin ? "admin" : myRole
        return (Workspace.rank[mine] ?? 0) >= (Workspace.rank[role] ?? 9)
    }
}

/// 连接（/workspaces/{ws}/connections 的一项）。
public struct Conn {
    public var raw: JSON
    public var id: String { raw["id"].str }
    public var workspaceId: String { raw["workspace_id"].str }
    public var name: String { raw["name"].str }
    public var driver: String { raw["driver"].str }
    public var color: String { raw["color"].str }
    public var folder: String { raw["folder"].str }
    /// prod / test / dev / 空
    public var env: String { raw["env"].str }
    public var isProd: Bool { env == "prod" }
    public var readOnly: Bool { raw["read_only"].boolValue }
    /// read / write / manage
    public var access: String { raw["access"].str }
    public var canWrite: Bool { !readOnly && access != "read" }
    public var canManage: Bool { access == "manage" }
    public var params: JSON { raw["params"] }
    public var network: JSON { raw["network"] }
    public var secretsSet: Set<String> { Set(raw["secrets_set"].stringArray) }
    public init(_ j: JSON) { raw = j }
}

/// 驱动的连接表单字段（spec §6.1 FormField；通知渠道、存储目标的字段描述也是同一种）。
public struct FormField {
    public let raw: JSON
    public var key: String { raw["key"].str }
    public var label: String {
        if L10n.lang == "en", let e = raw["label_en"].string, !e.isEmpty { return e }
        return raw["label"].string ?? key
    }
    public var type: String { raw["type"].string ?? "text" }
    public var group: String { raw["group"].string ?? "basic" }
    public var required: Bool { raw["required"].boolValue }
    public var secret: Bool { raw["secret"].boolValue }
    public var defaultValue: JSON { raw["default"] }
    public var placeholder: String { raw["placeholder"].str }
    public var help: String {
        if L10n.lang == "en", let e = raw["help_en"].string, !e.isEmpty { return e }
        return raw["help"].str
    }
    public var options: [(value: String, label: String)] {
        raw["options"].arrayValue.map { o in
            if let s = o.string { return (s, s) }
            let lab = L10n.lang == "en" ? (o["label_en"].string ?? o["label"].str) : o["label"].str
            return (o["value"].str, lab.isEmpty ? o["value"].str : lab)
        }
    }
    /// show_if: {字段: [取值…]}，全部满足才显示。
    public var showIf: [(String, [String])] {
        (raw["show_if"].object?.pairs ?? []).map { ($0.0, $0.1.arrayValue.map { $0.str }) }
    }
    public init(_ j: JSON) { raw = j }
}

/// 驱动描述（/api/v1/drivers）。
public struct DriverInfo {
    public let raw: JSON
    public var id: String { raw["id"].str }
    public var name: String { raw["name"].str }
    public var model: String { raw["model"].string ?? raw["category"].string ?? "relational" }
    public var queryLanguage: String { raw["query_language"].string ?? ("sql:" + id) }
    public var fileBased: Bool { raw["file_based"].boolValue }
    public var network: Bool { raw["network"].boolValue }
    public var form: [FormField] { raw["form"].arrayValue.map(FormField.init) }
    public var capabilities: [String] { raw["capabilities"].stringArray }
    public func has(_ cap: String) -> Bool { capabilities.contains(cap) }
    /// 各层在界面上的叫法（PG：数据库 / 模式 / 表）。
    public func levelName(_ level: String) -> String {
        let k = L10n.lang == "en" ? "levels_en" : "levels"
        return raw[k][level].str
    }
    public init(_ j: JSON) { raw = j }
}

/// 查询语言 → SQL 方言（mysql / sqlite / postgres）；非 SQL 语言原样返回（mongo / redis / es）。
public func dialectOf(_ language: String) -> String {
    language.hasPrefix("sql:") ? String(language.dropFirst(4)) : language
}

public func isSQLLanguage(_ language: String) -> Bool { language.hasPrefix("sql:") }

/// 标识符加引号（只用于界面拼出的模板语句，例如「在控制台查询」）。
public func quoteIdent(_ name: String, dialect: String) -> String {
    switch dialect {
    case "mysql": return "`" + name.replacingOccurrences(of: "`", with: "``") + "`"
    default: return "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\""
    }
}

/// 单行注释前缀（编辑器 ⌘/ 切换注释用）。
public func lineCommentPrefix(_ language: String) -> String {
    switch language {
    case "mongo", "es": return "// "
    case "redis": return "# "
    default: return "-- "
    }
}

/// 查询结果的一列（spec §8.5）。
public struct ResultColumn {
    public let raw: JSON
    public var name: String { raw["name"].str }
    public var type: String { raw["type"].str }
    public var kind: String { raw["kind"].string ?? "string" }
    public var nullable: Bool { raw["nullable"].bool ?? true }
    public var table: String { raw["table"].str }
    public var db: String { raw["db"].str }
    /// 表里的原始列名（别名时与 name 不同）
    public var origin: String { raw["origin"].string ?? "" }
    public var fieldName: String { origin.isEmpty ? name : origin }
    public var pk: Bool { raw["pk"].boolValue }
    public var isNumeric: Bool { ["int", "decimal", "float", "bit", "year", "bool"].contains(kind) }
    public var fromTable: Bool { !origin.isEmpty || !table.isEmpty }
    public init(_ j: JSON) { raw = j }
    public init(name: String, kind: String = "string") { raw = ["name": JSON(name), "type": JSON(kind), "kind": JSON(kind)] }
}

public enum Format {
    public static func bytes(_ n: Double?) -> String {
        guard var v = n, v.isFinite, v > 0 else { return "" }
        let u = ["B", "KB", "MB", "GB", "TB"]
        var i = 0
        while v >= 1024, i < u.count - 1 { v /= 1024; i += 1 }
        return (i == 0 ? String(Int(v)) : String(format: v < 10 ? "%.1f" : "%.0f", v)) + " " + u[i]
    }

    public static func ms(_ n: Int) -> String { n < 1000 ? "\(n) ms" : String(format: "%.1f s", Double(n) / 1000) }

    public static func count(_ n: Int) -> String {
        let f = NumberFormatter()
        f.numberStyle = .decimal
        return f.string(from: NSNumber(value: n)) ?? String(n)
    }

    /// Unix 毫秒 → 本地日期时间。
    public static func time(_ ms: Double?) -> String {
        guard let ms, ms > 0 else { return "" }
        let d = Date(timeIntervalSince1970: ms / 1000)
        let f = DateFormatter()
        f.dateFormat = "yyyy-MM-dd HH:mm:ss"
        return f.string(from: d)
    }

    /// 相对时间（刚刚、5 分钟前…），用系统格式化器跟随语言。
    public static func relative(_ ms: Double?) -> String {
        guard let ms, ms > 0 else { return "" }
        let f = RelativeDateTimeFormatter()
        f.locale = Locale(identifier: L10n.lang == "en" ? "en" : "zh-Hans")
        f.unitsStyle = .short
        f.dateTimeStyle = .named
        // 服务器时钟可能比本机略快：一分钟内（含未来）都算「刚刚」，不出现「0 秒后」
        let d = Date(timeIntervalSince1970: ms / 1000)
        let now = Date()
        if abs(d.timeIntervalSince(now)) < 60 { return f.localizedString(from: DateComponents(second: 0)) }
        return f.localizedString(for: min(d, now), relativeTo: now)
    }
}
