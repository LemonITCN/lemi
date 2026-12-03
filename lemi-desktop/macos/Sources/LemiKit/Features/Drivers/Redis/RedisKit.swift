import AppKit

/// Redis 专属界面的纯逻辑（同网页版 drivers/redis/keyview.ts、jsonedit.ts、syntax.ts 的引号部分）：
/// 类型归类、查看命令、键名写成命令参数、字节与十六进制、图片识别、提交前补全变更、新建键的参数、JSON 树按路径读写。
enum RedisKit {
    /// TYPE 的结果归类（ReJSON-RL 为 json，模块类型等为 other）
    static func kind(_ type: String) -> String {
        switch type {
        case "string", "hash", "list", "set", "zset", "stream": return type
        case "ReJSON-RL": return "json"
        default: return "other"
        }
    }

    /// 有表格（多行）的类型
    static let collections: Set<String> = ["hash", "list", "set", "zset", "stream"]

    /// 新建键可选的类型（与 /actions new_key 的 type 一致）
    static let newKeyTypes = ["string", "hash", "list", "set", "zset", "stream", "ReJSON-RL"]

    /// 类型的显示名（哈希、有序集合…；模块类型原样显示）
    static func typeLabel(_ type: String) -> String { tr("redis.kind." + kind(type), ["type": type]) }

    /// 库节点的显示名：库号 0 → db0
    static func dbLabel(_ db: String) -> String { "db" + db }

    /// 在控制台里查看这个键的命令
    static func readCommand(_ kind: String, _ key: String) -> String {
        let k = keyArg(key)
        switch kind {
        case "string": return "GET \(k)"
        case "hash": return "HSCAN \(k) 0 COUNT 100"
        case "list": return "LRANGE \(k) 0 99"
        case "set": return "SSCAN \(k) 0 COUNT 100"
        case "zset": return "ZRANGE \(k) 0 99 WITHSCORES"
        case "stream": return "XRANGE \(k) - + COUNT 100"
        case "json": return "JSON.GET \(k) $"
        default: return "TYPE \(k)"
        }
    }

    // MARK: 引号（docs/drivers/redis.md §5、§6.2）

    /// 接口里的键名写成控制台参数：本身就是完整的双引号转义形式时原样使用，其他按需要加引号
    static func keyArg(_ encoded: String) -> String {
        if encoded.count >= 2, encoded.hasPrefix("\""), encoded.hasSuffix("\""), isQuotedToken(encoded) { return encoded }
        return quoteArg(encoded)
    }

    /// 整段是不是一个合法的双引号参数（sdssplitargs 规则：\xHH 与反斜杠转义，闭合引号就是最后一个字符）
    private static func isQuotedToken(_ s: String) -> Bool {
        let a = Array(s.utf16)
        guard a.count >= 2, a[0] == 0x22 else { return false }
        func hex(_ i: Int) -> Bool {
            guard i < a.count else { return false }
            let c = a[i]
            return (c >= 0x30 && c <= 0x39) || (c >= 0x41 && c <= 0x46) || (c >= 0x61 && c <= 0x66)
        }
        var i = 1
        while i < a.count {
            let c = a[i]
            if c == 0x5C {
                if i + 1 < a.count, a[i + 1] == 0x78, hex(i + 2), hex(i + 3) { i += 4; continue }
                if i + 1 < a.count { i += 2; continue }
                return false
            }
            if c == 0x22 { return i == a.count - 1 }
            i += 1
        }
        return false
    }

    static func needsQuote(_ s: String) -> Bool {
        if s.isEmpty { return true }
        return s.utf16.contains { $0 <= 0x20 || $0 == 0x7F || $0 == 0x22 || $0 == 0x27 || $0 == 0x5C }
    }

    /// redis-cli 的双引号写法（只转义必要的字符，中文等原样保留）
    static func quoteRedis(_ s: String) -> String {
        var out = "\""
        for u in s.unicodeScalars {
            switch u {
            case "\\": out += "\\\\"
            case "\"": out += "\\\""
            case "\n": out += "\\n"
            case "\r": out += "\\r"
            case "\t": out += "\\t"
            case "\u{07}": out += "\\a"
            case "\u{08}": out += "\\b"
            default:
                if u.value < 0x20 || u.value == 0x7F { out += String(format: "\\x%02x", u.value) } else { out.unicodeScalars.append(u) }
            }
        }
        return out + "\""
    }

    static func quoteArg(_ s: String) -> String { needsQuote(s) ? quoteRedis(s) : s }

    // MARK: 时长

    /// 秒数写成 1d 2h、3m 4s 这样的短格式
    static func shortDuration(_ sec: Int) -> String {
        if sec < 0 { return "" }
        if sec < 60 { return "\(sec)s" }
        let d = sec / 86_400, h = (sec % 86_400) / 3600, m = (sec % 3600) / 60, s = sec % 60
        var parts: [String] = []
        if d > 0 { parts.append("\(d)d") }
        if h > 0 { parts.append("\(h)h") }
        if m > 0 && d == 0 { parts.append("\(m)m") }
        if s > 0 && d == 0 && h == 0 { parts.append("\(s)s") }
        return parts.joined(separator: " ")
    }

    /// 键信息条上的 TTL：永不过期，或「3,600 s (1h)」
    static func ttlText(_ ttl: Int) -> String {
        if ttl < 0 { return tr("redis.key.noExpire") }
        return Format.count(ttl) + " s" + (ttl >= 60 ? " (\(shortDuration(ttl)))" : "")
    }

    // MARK: 单元格与字节

    /// 单元格的字节（字符串按 UTF-8，$bin 解 base64，$trunc 为已有部分）；NULL 等返回 nil
    static func cellBytes(_ v: JSON) -> Data? {
        switch v {
        case .string(let s): return Data(s.utf8)
        case .object(let o):
            if let b = o["$bin"] { return Data(base64Encoded: b.str) ?? Data() }
            if let t = o["$trunc"] { return Data(t.str.utf8) }
            return nil
        default: return nil
        }
    }

    /// 值是否只加载了一部分（被截断的文本，或 $bin 的 len 大于已有字节数）
    static func isPartial(_ v: JSON) -> Bool {
        guard case .object(let o) = v else { return false }
        if o["$trunc"] != nil { return true }
        if let b = o["$bin"] { return (Data(base64Encoded: b.str)?.count ?? 0) < (o["len"]?.int ?? 0) }
        return false
    }

    /// 值的完整字节数（截断时为服务端给的 len）
    static func fullLength(_ v: JSON) -> Int {
        if case .object(let o) = v, o["$trunc"] != nil || o["$bin"] != nil { return o["len"]?.int ?? 0 }
        if case .string(let s) = v { return s.utf8.count }
        return 0
    }

    /// 严格按 UTF-8 解码，不是合法 UTF-8 时返回 nil
    static func utf8(_ d: Data) -> String? { String(data: d, encoding: .utf8) }

    /// 字节写成单元格：合法 UTF-8 为字符串，否则 $bin
    static func bytesToCell(_ d: Data) -> JSON {
        if let s = utf8(d) { return .string(s) }
        return ["$bin": JSON(d.base64EncodedString()), "len": JSON(d.count)]
    }

    /// 十六进制编辑框的内容 → 字节（空白分隔，可带 0x 前缀；不是成对的十六进制返回 nil）
    static func parseHex(_ text: String) -> Data? {
        var h = Array(text.unicodeScalars.filter { !CharacterSet.whitespacesAndNewlines.contains($0) })
        if h.count >= 2, h[0] == "0", h[1] == "x" || h[1] == "X" { h.removeFirst(2) }
        guard h.count % 2 == 0 else { return nil }
        func nib(_ u: Unicode.Scalar) -> UInt8? {
            switch u.value {
            case 0x30...0x39: return UInt8(u.value - 0x30)
            case 0x41...0x46: return UInt8(u.value - 0x41 + 10)
            case 0x61...0x66: return UInt8(u.value - 0x61 + 10)
            default: return nil
            }
        }
        var out = Data(capacity: h.count / 2)
        var i = 0
        while i < h.count {
            guard let a = nib(h[i]), let b = nib(h[i + 1]) else { return nil }
            out.append(a << 4 | b)
            i += 2
        }
        return out
    }

    /// 字节写成十六进制编辑框的内容：每 16 字节一行，字节之间空格
    static func hexText(_ d: Data) -> String {
        let digits = Array("0123456789ABCDEF".utf8)
        var out: [UInt8] = []
        out.reserveCapacity(d.count * 3)
        for (i, b) in d.enumerated() {
            if i > 0 { out.append(i % 16 == 0 ? 0x0A : 0x20) }
            out.append(digits[Int(b >> 4)])
            out.append(digits[Int(b & 0xF)])
        }
        return String(decoding: out, as: UTF8.self)
    }

    /// 按文件头识别图片（PNG、JPEG、GIF、WebP），不是图片返回空串
    static func imageMime(_ d: Data) -> String {
        let b = [UInt8](d.prefix(12))
        func at(_ i: Int, _ xs: [UInt8]) -> Bool { i + xs.count <= b.count && Array(b[i..<i + xs.count]) == xs }
        if at(0, [0x89, 0x50, 0x4E, 0x47]) { return "image/png" }
        if at(0, [0xFF, 0xD8, 0xFF]) { return "image/jpeg" }
        if at(0, [0x47, 0x49, 0x46, 0x38]) { return "image/gif" }
        if at(0, [0x52, 0x49, 0x46, 0x46]) && at(8, [0x57, 0x45, 0x42, 0x50]) { return "image/webp" }
        return ""
    }

    /// 文本是不是 JSON 对象或数组（字符串值默认是否切到 JSON）
    static func looksLikeJSON(_ s: String) -> Bool {
        let t = s.trimmingCharacters(in: .whitespacesAndNewlines)
        guard (t.hasPrefix("{") && t.hasSuffix("}")) || (t.hasPrefix("[") && t.hasSuffix("]")) else { return false }
        return (try? JSON.parse(t)) != nil
    }

    /// JSON 解析错误的说明（给 redis.*.badJson 的 {err}）
    static func jsonError(_ text: String) -> String? {
        do { _ = try JSON.parse(text); return nil } catch let e as JSONError { return e.description } catch { return errorText(error) }
    }

    // MARK: 提交

    /// 表格编辑生成的变更在提交前按类型补全：列表的删除按位置进行，带上这一行原来的值让服务端核对（位置上的元素变了就报冲突，不会删错）
    static func prepareChanges(_ kind: String, _ changes: [JSON], columns: [ResultColumn], rows: [[JSON]]) -> [JSON] {
        guard kind == "list", let ci = columns.firstIndex(where: { $0.fieldName == "index" }),
              let vi = columns.firstIndex(where: { $0.fieldName == "value" }) else { return changes }
        var byIndex: [String: JSON] = [:]
        for r in rows where ci < r.count && vi < r.count { byIndex[r[ci].str] = r[vi] }
        return changes.map { ch in
            guard ch["op"].str == "delete", ch["key"].isObject, let old = byIndex[ch["key"]["index"].str], !isPartial(old) else { return ch }
            var c = ch
            c["old"] = ["value": old]
            return c
        }
    }

    // MARK: 新建键

    /// 输入不合法：key 为说明文字的词条键
    struct InputError: Error { let key: String }

    /// 新建键对话框的值 → /actions new_key 的 value（docs/drivers/redis.md §10）：string 原文；hash、stream 为 JSON 对象；
    /// list、set 为 JSON 数组；zset 为 {成员: 分数}；ReJSON 为 JSON 文本
    static func newKeyValue(_ type: String, text: String, pairs: [(String, String)], lines: String) throws -> String {
        switch type {
        case "string": return text
        case "ReJSON-RL":
            guard (try? JSON.parse(text)) != nil else { throw InputError(key: "redis.newKey.badJson") }
            return text.trimmingCharacters(in: .whitespacesAndNewlines)
        case "hash", "stream":
            let rows = pairs.filter { !$0.0.isEmpty || !$0.1.isEmpty }
            guard !rows.isEmpty else { throw InputError(key: "redis.newKey.needValue") }
            var o = JSONObject()
            for p in rows {
                guard !p.0.isEmpty else { throw InputError(key: "redis.newKey.needField") }
                o[p.0] = JSON(p.1)
            }
            return JSON.object(o).encoded()
        case "zset":
            let rows = pairs.filter { !$0.0.isEmpty || !$0.1.isEmpty }
            guard !rows.isEmpty else { throw InputError(key: "redis.newKey.needValue") }
            var o = JSONObject()
            for p in rows {
                let t = p.1.trimmingCharacters(in: .whitespaces)
                guard !t.isEmpty, let n = Double(t), n.isFinite else { throw InputError(key: "redis.newKey.badScore") }
                o[p.0] = JSON(n)
            }
            return JSON.object(o).encoded()
        case "list", "set":
            let items = lines.components(separatedBy: "\n").map { $0.hasSuffix("\r") ? String($0.dropLast()) : $0 }.filter { !$0.isEmpty }
            guard !items.isEmpty else { throw InputError(key: "redis.newKey.needValue") }
            return JSON(items).encoded()
        default: return text
        }
    }
}

// MARK: - JSON 树的按路径读写（ReJSON 编辑，同网页版 jsonedit.ts）

enum JSeg: Hashable {
    case key(String)
    case index(Int)
}

enum JEdit {
    static let kinds = ["object", "array", "string", "number", "boolean", "null"]

    static func kind(_ v: JSON) -> String {
        switch v {
        case .null: return "null"
        case .array: return "array"
        case .object: return "object"
        case .number: return "number"
        case .bool: return "boolean"
        case .string: return "string"
        }
    }

    static func pathID(_ p: [JSeg]) -> String {
        p.map { s -> String in
            switch s {
            case .key(let k): return "k" + String(k.utf16.count) + ":" + k
            case .index(let i): return "i" + String(i)
            }
        }.joined(separator: "/")
    }

    static func get(_ doc: JSON, _ path: [JSeg]) -> JSON? {
        var cur = doc
        for s in path {
            switch (cur, s) {
            case (.object(let o), .key(let k)):
                guard let v = o[k] else { return nil }
                cur = v
            case (.array(let a), .index(let i)) where i >= 0 && i < a.count: cur = a[i]
            default: return nil
            }
        }
        return cur
    }

    /// 按路径设置值，返回新文档（根路径直接替换）
    static func set(_ doc: JSON, _ path: [JSeg], _ value: JSON) -> JSON { set(doc, path[...], value) }

    private static func set(_ doc: JSON, _ path: ArraySlice<JSeg>, _ value: JSON) -> JSON {
        guard let first = path.first else { return value }
        switch (doc, first) {
        case (.object(var o), .key(let k)):
            if path.count > 1, o[k] == nil { return doc }
            o[k] = set(o[k] ?? .null, path.dropFirst(), value)
            return .object(o)
        case (.array(var a), .index(let i)) where i >= 0 && i < a.count:
            a[i] = set(a[i], path.dropFirst(), value)
            return .array(a)
        default: return doc
        }
    }

    /// 删除对象的字段或数组的元素
    static func remove(_ doc: JSON, _ path: [JSeg]) -> JSON { remove(doc, path[...]) }

    private static func remove(_ doc: JSON, _ path: ArraySlice<JSeg>) -> JSON {
        guard let first = path.first else { return .null }
        switch (doc, first) {
        case (.object(var o), .key(let k)):
            if path.count == 1 { o[k] = .none } else if let c = o[k] { o[k] = remove(c, path.dropFirst()) }
            return .object(o)
        case (.array(var a), .index(let i)) where i >= 0 && i < a.count:
            if path.count == 1 { a.remove(at: i) } else { a[i] = remove(a[i], path.dropFirst()) }
            return .array(a)
        default: return doc
        }
    }

    /// 改对象字段的名字（保持字段顺序）；新名字已存在时返回 nil
    static func rename(_ doc: JSON, _ path: [JSeg], to name: String) -> JSON? {
        guard case .key(let old)? = path.last, case .object(let parent)? = get(doc, Array(path.dropLast())) else { return nil }
        if name == old { return doc }
        if parent[name] != nil { return nil }
        let next = JSONObject(parent.pairs.map { ($0.0 == old ? name : $0.0, $0.1) })
        return set(doc, Array(path.dropLast()), .object(next))
    }

    /// 往对象里加字段（名字避开已有的）或往数组末尾加元素，返回新文档与新节点的路径
    static func append(_ doc: JSON, _ path: [JSeg], base: String = "field") -> (JSON, [JSeg]) {
        switch get(doc, path) {
        case .array(let a)?:
            return (set(doc, path, .array(a + [.null])), path + [.index(a.count)])
        case .object(var o)?:
            var name = base
            var i = 2
            while o[name] != nil { name = base + String(i); i += 1 }
            o[name] = .null
            return (set(doc, path, .object(o)), path + [.key(name)])
        default:
            return (doc, path)
        }
    }

    /// 换类型时的默认值（能保留的尽量保留：数字 ↔ 字符串）
    static func convert(_ v: JSON, to kind: String) -> JSON {
        switch kind {
        case "object": return v.isObject ? v : .object(JSONObject())
        case "array": return v.isArray ? v : .array([])
        case "string":
            switch v {
            case .null, .object, .array: return ""
            default: return JSON(v.str)
            }
        case "number":
            switch v {
            case .number: return v
            case .bool(let b): return JSON(b ? 1 : 0)
            case .string(let s): return JSON(Double(s.trimmingCharacters(in: .whitespaces)).flatMap { $0.isFinite ? $0 : nil } ?? 0)
            default: return 0
            }
        case "boolean":
            if case .bool = v { return v }
            return JSON(v.string == "true")
        default: return .null
        }
    }

    /// 标量的编辑文本
    static func scalarText(_ v: JSON) -> String {
        switch v {
        case .null: return "null"
        case .string(let s): return s
        default: return v.str
        }
    }

    /// 编辑框文本 → 值（按原来的类型）；数字不合法返回 nil
    static func parseScalar(_ kind: String, _ text: String) -> JSON? {
        switch kind {
        case "number":
            let t = text.trimmingCharacters(in: .whitespaces)
            guard !t.isEmpty, let n = Double(t), n.isFinite else { return nil }
            return JSON(n)
        case "boolean": return JSON(text == "true")
        case "null": return .null
        default: return JSON(text)
        }
    }
}
