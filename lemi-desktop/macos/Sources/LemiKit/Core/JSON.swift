import Foundation

/// RPC 与服务端接口的动态 JSON 值。协议字段很多且随服务端演进，统一用这一种类型承载，
/// 读字段时用下标链式取值（取不到返回 .null），不认识的字段原样保留、忽略即可（docs/desktop.md §3）。
/// 解析与序列化都在后台线程做（读管道的线程），所以整个类型是 nonisolated + Sendable。
nonisolated public enum JSON: Sendable, Equatable {
    case null
    case bool(Bool)
    case number(Double)
    case string(String)
    case array([JSON])
    case object(JSONObject)
}

/// 保持键顺序的对象（Mongo 文档、JSON 值面板要按原顺序显示）。
nonisolated public struct JSONObject: Sendable, Equatable {
    public private(set) var keys: [String] = []
    public private(set) var dict: [String: JSON] = [:]

    public init() {}
    public init(_ pairs: [(String, JSON)]) {
        for (k, v) in pairs { self[k] = v }
    }

    public subscript(key: String) -> JSON? {
        get { dict[key] }
        set {
            if let v = newValue {
                if dict.updateValue(v, forKey: key) == nil { keys.append(key) }
            } else if dict.removeValue(forKey: key) != nil {
                keys.removeAll { $0 == key }
            }
        }
    }

    public var count: Int { keys.count }
    public var isEmpty: Bool { keys.isEmpty }
    public var pairs: [(String, JSON)] { keys.map { ($0, dict[$0] ?? .null) } }

    public static func == (a: JSONObject, b: JSONObject) -> Bool { a.dict == b.dict }
}

// MARK: - 取值

nonisolated public extension JSON {
    subscript(key: String) -> JSON {
        get { if case .object(let o) = self { return o[key] ?? .null }; return .null }
        set {
            var o: JSONObject
            if case .object(let x) = self { o = x } else { o = JSONObject() }
            o[key] = newValue
            self = .object(o)
        }
    }

    subscript(index: Int) -> JSON {
        if case .array(let a) = self, index >= 0, index < a.count { return a[index] }
        return .null
    }

    var isNull: Bool { if case .null = self { return true }; return false }
    var isObject: Bool { if case .object = self { return true }; return false }
    var isArray: Bool { if case .array = self { return true }; return false }
    var isString: Bool { if case .string = self { return true }; return false }

    var string: String? { if case .string(let s) = self { return s }; return nil }
    /// 字符串；数字与布尔转成文本；其余为空串。
    var str: String {
        switch self {
        case .string(let s): return s
        case .number(let d): return JSON.formatNumber(d)
        case .bool(let b): return b ? "true" : "false"
        default: return ""
        }
    }
    var double: Double? {
        switch self {
        case .number(let d): return d
        case .string(let s): return Double(s)
        case .bool(let b): return b ? 1 : 0
        default: return nil
        }
    }
    var int: Int? {
        guard let d = double, d.isFinite, abs(d) < 9.0e18 else { return nil }
        return Int(d)
    }
    var intValue: Int { int ?? 0 }
    var bool: Bool? {
        switch self {
        case .bool(let b): return b
        case .number(let d): return d != 0
        case .string(let s): return s == "true" ? true : (s == "false" ? false : nil)
        default: return nil
        }
    }
    var boolValue: Bool { bool ?? false }
    var array: [JSON]? { if case .array(let a) = self { return a }; return nil }
    var arrayValue: [JSON] { array ?? [] }
    var object: JSONObject? { if case .object(let o) = self { return o }; return nil }
    var keys: [String] { object?.keys ?? [] }
    var stringArray: [String] { arrayValue.compactMap { $0.string } }

    /// 第一个非空的字段（服务端有的结构体没写 json 标签，字段名首字母大写，这里两种都认）。
    func any(_ names: String...) -> JSON {
        for n in names { let v = self[n]; if !v.isNull { return v } }
        return .null
    }

    static func formatNumber(_ d: Double) -> String {
        if !d.isFinite { return "null" }
        if d == d.rounded(), abs(d) < 1e15 { return String(Int64(d)) }
        return String(d)
    }
}

// MARK: - 字面量

nonisolated extension JSON: ExpressibleByStringLiteral, ExpressibleByIntegerLiteral, ExpressibleByFloatLiteral,
    ExpressibleByBooleanLiteral, ExpressibleByNilLiteral, ExpressibleByArrayLiteral, ExpressibleByDictionaryLiteral
{
    public init(stringLiteral value: String) { self = .string(value) }
    public init(integerLiteral value: Int) { self = .number(Double(value)) }
    public init(floatLiteral value: Double) { self = .number(value) }
    public init(booleanLiteral value: Bool) { self = .bool(value) }
    public init(nilLiteral: ()) { self = .null }
    public init(arrayLiteral elements: JSON...) { self = .array(elements) }
    public init(dictionaryLiteral elements: (String, JSON)...) { self = .object(JSONObject(elements)) }
}

nonisolated public extension JSON {
    init(_ s: String) { self = .string(s) }
    init(_ s: String?) { self = s.map { .string($0) } ?? .null }
    init(_ i: Int) { self = .number(Double(i)) }
    init(_ d: Double) { self = .number(d) }
    init(_ b: Bool) { self = .bool(b) }
    init(_ a: [String]) { self = .array(a.map { .string($0) }) }
    init(_ a: [JSON]) { self = .array(a) }
    init(_ d: [String: JSON]) {
        var o = JSONObject()
        for k in d.keys.sorted() { o[k] = d[k] }
        self = .object(o)
    }
}

// MARK: - 解析

nonisolated public struct JSONError: Error, CustomStringConvertible, Sendable {
    public let offset: Int
    public let reason: String
    public var description: String { "JSON 解析失败（位置 \(offset)）：\(reason)" }
}

nonisolated public extension JSON {
    static func parse(_ data: Data) throws -> JSON {
        try data.withUnsafeBytes { raw in
            try parse(bytes: UnsafeBufferPointer(start: raw.bindMemory(to: UInt8.self).baseAddress, count: raw.count))
        }
    }

    static func parse(_ text: String) throws -> JSON {
        var s = text
        return try s.withUTF8 { try parse(bytes: $0) }
    }

    static func parse(bytes: UnsafeBufferPointer<UInt8>) throws -> JSON {
        var p = JSONParser(b: bytes)
        p.skipWS()
        let v = try p.value(depth: 0)
        p.skipWS()
        if p.i != bytes.count { throw JSONError(offset: p.i, reason: "多余的内容") }
        return v
    }
}

nonisolated private struct JSONParser {
    let b: UnsafeBufferPointer<UInt8>
    var i = 0

    init(b: UnsafeBufferPointer<UInt8>) { self.b = b }

    mutating func skipWS() {
        while i < b.count {
            let c = b[i]
            if c == 0x20 || c == 0x0A || c == 0x0D || c == 0x09 { i += 1 } else { break }
        }
    }

    func fail(_ r: String) -> JSONError { JSONError(offset: i, reason: r) }

    mutating func value(depth: Int) throws -> JSON {
        guard depth < 512 else { throw fail("嵌套过深") }
        guard i < b.count else { throw fail("意外结束") }
        switch b[i] {
        case UInt8(ascii: "{"):
            i += 1
            var o = JSONObject()
            skipWS()
            if i < b.count, b[i] == UInt8(ascii: "}") { i += 1; return .object(o) }
            while true {
                skipWS()
                guard i < b.count, b[i] == UInt8(ascii: "\"") else { throw fail("应为字符串键") }
                let k = try string()
                skipWS()
                guard i < b.count, b[i] == UInt8(ascii: ":") else { throw fail("应为冒号") }
                i += 1
                skipWS()
                o[k] = try value(depth: depth + 1)
                skipWS()
                guard i < b.count else { throw fail("意外结束") }
                if b[i] == UInt8(ascii: ",") { i += 1; continue }
                if b[i] == UInt8(ascii: "}") { i += 1; return .object(o) }
                throw fail("应为逗号或右花括号")
            }
        case UInt8(ascii: "["):
            i += 1
            var a: [JSON] = []
            skipWS()
            if i < b.count, b[i] == UInt8(ascii: "]") { i += 1; return .array(a) }
            while true {
                skipWS()
                a.append(try value(depth: depth + 1))
                skipWS()
                guard i < b.count else { throw fail("意外结束") }
                if b[i] == UInt8(ascii: ",") { i += 1; continue }
                if b[i] == UInt8(ascii: "]") { i += 1; return .array(a) }
                throw fail("应为逗号或右方括号")
            }
        case UInt8(ascii: "\""):
            return .string(try string())
        case UInt8(ascii: "t"):
            try literal("true"); return .bool(true)
        case UInt8(ascii: "f"):
            try literal("false"); return .bool(false)
        case UInt8(ascii: "n"):
            try literal("null"); return .null
        default:
            return .number(try number())
        }
    }

    mutating func literal(_ s: StaticString) throws {
        let n = s.utf8CodeUnitCount
        guard i + n <= b.count else { throw fail("意外结束") }
        let p = s.utf8Start
        for k in 0..<n where b[i + k] != p[k] { throw fail("无效的字面量") }
        i += n
    }

    mutating func number() throws -> Double {
        let start = i
        while i < b.count {
            let c = b[i]
            if (c >= 0x30 && c <= 0x39) || c == 0x2D || c == 0x2B || c == 0x2E || c == 0x65 || c == 0x45 { i += 1 } else { break }
        }
        guard i > start else { throw fail("无效的值") }
        let s = String(decoding: UnsafeBufferPointer(rebasing: b[start..<i]), as: UTF8.self)
        guard let d = Double(s) else { throw fail("无效的数字") }
        return d
    }

    mutating func hex4() throws -> UInt32 {
        guard i + 4 <= b.count else { throw fail("转义不完整") }
        var v: UInt32 = 0
        for _ in 0..<4 {
            let c = b[i]
            v <<= 4
            switch c {
            case 0x30...0x39: v |= UInt32(c - 0x30)
            case 0x41...0x46: v |= UInt32(c - 0x41 + 10)
            case 0x61...0x66: v |= UInt32(c - 0x61 + 10)
            default: throw fail("无效的 \\u 转义")
            }
            i += 1
        }
        return v
    }

    mutating func string() throws -> String {
        i += 1 // 开头的引号
        let start = i
        // 快速路径：没有转义
        while i < b.count {
            let c = b[i]
            if c == UInt8(ascii: "\"") {
                let s = String(decoding: UnsafeBufferPointer(rebasing: b[start..<i]), as: UTF8.self)
                i += 1
                return s
            }
            if c == UInt8(ascii: "\\") { break }
            i += 1
        }
        var out = [UInt8](UnsafeBufferPointer(rebasing: b[start..<i]))
        while i < b.count {
            let c = b[i]
            if c == UInt8(ascii: "\"") { i += 1; return String(decoding: out, as: UTF8.self) }
            if c != UInt8(ascii: "\\") { out.append(c); i += 1; continue }
            i += 1
            guard i < b.count else { break }
            let e = b[i]
            i += 1
            switch e {
            case UInt8(ascii: "n"): out.append(0x0A)
            case UInt8(ascii: "t"): out.append(0x09)
            case UInt8(ascii: "r"): out.append(0x0D)
            case UInt8(ascii: "b"): out.append(0x08)
            case UInt8(ascii: "f"): out.append(0x0C)
            case UInt8(ascii: "u"):
                var cp = try hex4()
                if cp >= 0xD800 && cp < 0xDC00, i + 6 <= b.count, b[i] == UInt8(ascii: "\\"), b[i + 1] == UInt8(ascii: "u") {
                    i += 2
                    let lo = try hex4()
                    if lo >= 0xDC00 && lo < 0xE000 { cp = 0x10000 + ((cp - 0xD800) << 10) + (lo - 0xDC00) } else { cp = 0xFFFD }
                } else if cp >= 0xD800 && cp < 0xE000 {
                    cp = 0xFFFD
                }
                appendUTF8(&out, cp)
            default: out.append(e) // \" \\ \/
            }
        }
        throw fail("字符串没有结束")
    }

    func appendUTF8(_ out: inout [UInt8], _ cp: UInt32) {
        switch cp {
        case 0..<0x80: out.append(UInt8(cp))
        case 0x80..<0x800:
            out.append(UInt8(0xC0 | (cp >> 6))); out.append(UInt8(0x80 | (cp & 0x3F)))
        case 0x800..<0x10000:
            out.append(UInt8(0xE0 | (cp >> 12))); out.append(UInt8(0x80 | ((cp >> 6) & 0x3F))); out.append(UInt8(0x80 | (cp & 0x3F)))
        default:
            out.append(UInt8(0xF0 | (cp >> 18))); out.append(UInt8(0x80 | ((cp >> 12) & 0x3F)))
            out.append(UInt8(0x80 | ((cp >> 6) & 0x3F))); out.append(UInt8(0x80 | (cp & 0x3F)))
        }
    }
}

// MARK: - 序列化

nonisolated public extension JSON {
    /// 紧凑编码（不含原始换行，NDJSON 一行一条）。
    func encoded() -> String {
        var out: [UInt8] = []
        out.reserveCapacity(256)
        JSON.write(self, into: &out, indent: nil, level: 0)
        return String(decoding: out, as: UTF8.self)
    }

    func encodedData() -> Data {
        var out: [UInt8] = []
        out.reserveCapacity(256)
        JSON.write(self, into: &out, indent: nil, level: 0)
        return Data(out)
    }

    /// 两个空格缩进（值面板、工具参数显示用）。
    func pretty() -> String {
        var out: [UInt8] = []
        JSON.write(self, into: &out, indent: 2, level: 0)
        return String(decoding: out, as: UTF8.self)
    }

    private static func write(_ v: JSON, into out: inout [UInt8], indent: Int?, level: Int) {
        switch v {
        case .null: out.append(contentsOf: Array("null".utf8))
        case .bool(let b): out.append(contentsOf: Array((b ? "true" : "false").utf8))
        case .number(let d): out.append(contentsOf: Array(formatNumber(d).utf8))
        case .string(let s): writeString(s, into: &out)
        case .array(let a):
            out.append(UInt8(ascii: "["))
            for (k, x) in a.enumerated() {
                if k > 0 { out.append(UInt8(ascii: ",")) }
                newline(&out, indent, level + 1)
                write(x, into: &out, indent: indent, level: level + 1)
            }
            if !a.isEmpty { newline(&out, indent, level) }
            out.append(UInt8(ascii: "]"))
        case .object(let o):
            out.append(UInt8(ascii: "{"))
            for (k, key) in o.keys.enumerated() {
                if k > 0 { out.append(UInt8(ascii: ",")) }
                newline(&out, indent, level + 1)
                writeString(key, into: &out)
                out.append(UInt8(ascii: ":"))
                if indent != nil { out.append(0x20) }
                write(o.dict[key] ?? .null, into: &out, indent: indent, level: level + 1)
            }
            if !o.isEmpty { newline(&out, indent, level) }
            out.append(UInt8(ascii: "}"))
        }
    }

    private static func newline(_ out: inout [UInt8], _ indent: Int?, _ level: Int) {
        guard let n = indent else { return }
        out.append(0x0A)
        out.append(contentsOf: [UInt8](repeating: 0x20, count: n * level))
    }

    private static let hexDigits: [UInt8] = Array("0123456789abcdef".utf8)

    private static func writeString(_ s: String, into out: inout [UInt8]) {
        out.append(UInt8(ascii: "\""))
        for c in s.utf8 {
            switch c {
            case UInt8(ascii: "\""): out.append(UInt8(ascii: "\\")); out.append(c)
            case UInt8(ascii: "\\"): out.append(UInt8(ascii: "\\")); out.append(c)
            case 0x0A: out.append(UInt8(ascii: "\\")); out.append(UInt8(ascii: "n"))
            case 0x0D: out.append(UInt8(ascii: "\\")); out.append(UInt8(ascii: "r"))
            case 0x09: out.append(UInt8(ascii: "\\")); out.append(UInt8(ascii: "t"))
            case 0..<0x20:
                out.append(contentsOf: Array("\\u00".utf8))
                out.append(hexDigits[Int(c >> 4)]); out.append(hexDigits[Int(c & 0xF)])
            default: out.append(c)
            }
        }
        out.append(UInt8(ascii: "\""))
    }
}
