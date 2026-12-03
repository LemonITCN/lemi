import Foundation

/// 保序的 JSON 文本（同网页版 drivers/mongodb/ordered.ts）：解析成语法树，对象的字段顺序、字段名与数字的原文都不变，再按缩进打印。
/// 整篇文档编辑要用：提交的是编辑器里的原文，格式化也不能改动数字的写法（1.0 改成 1 会把 double 变成 int32）。
/// 只认标准 JSON（Extended JSON 的 $oid、$date 等包装照常是对象）；位置一律按 UTF-16 计，与编辑器的 NSRange 一致。
enum MongoJSONText {
    indirect enum Node {
        /// [(字段名原文（带引号）, 字段名, 值)]
        case object([(raw: String, key: String, value: Node)])
        case array([Node])
        /// 字符串（带引号的原文）、数字原文、true / false / null
        case scalar(String)

        var isObject: Bool { if case .object = self { return true }; return false }
        var isContainer: Bool {
            switch self {
            case .object, .array: return true
            case .scalar: return false
            }
        }
    }

    struct SyntaxError: Error {
        let message: String
        /// UTF-16 偏移
        let pos: Int
        /// 从 1 开始的行列
        let line: Int
        let col: Int
    }

    // MARK: 解析

    static func parse(_ text: String) throws -> Node {
        var p = Parser(text: text)
        let v = try p.value(0)
        p.ws()
        if p.i < p.u.count { throw p.fail("trailing") }
        return v
    }

    private struct Parser {
        let text: String
        let u: [UInt16]
        var i = 0

        init(text: String) {
            self.text = text
            u = Array(text.utf16)
        }

        func fail(_ kind: String) -> SyntaxError {
            var line = 1, lastNL = -1
            for k in 0..<min(i, u.count) where u[k] == 0x0A { line += 1; lastNL = k }
            return SyntaxError(message: MongoJSONText.message(kind), pos: i, line: line, col: i - lastNL)
        }

        mutating func ws() {
            while i < u.count, u[i] == 0x20 || u[i] == 0x09 || u[i] == 0x0A || u[i] == 0x0D { i += 1 }
        }

        func slice(_ a: Int, _ b: Int) -> String { String(decoding: u[a..<b], as: UTF16.self) }

        static func isHex(_ c: UInt16) -> Bool { (c >= 0x30 && c <= 0x39) || (c >= 0x41 && c <= 0x46) || (c >= 0x61 && c <= 0x66) }
        static func isDigit(_ c: UInt16) -> Bool { c >= 0x30 && c <= 0x39 }

        /// 带引号的字符串原文；不合法时报错的位置在开头的引号（同网页版的正则匹配失败）
        mutating func string() throws -> String {
            let start = i
            var k = i + 1
            while k < u.count {
                let c = u[k]
                if c == 0x22 {
                    i = k + 1
                    return slice(start, i)
                }
                if c < 0x20 { throw fail("string") }
                if c == 0x5C {
                    guard k + 1 < u.count else { throw fail("string") }
                    let e = u[k + 1]
                    if e == 0x75 { // \uXXXX
                        guard k + 5 < u.count, (2...5).allSatisfy({ Parser.isHex(u[k + $0]) }) else { throw fail("string") }
                        k += 6
                        continue
                    }
                    // " \ / b f n r t
                    guard [0x22, 0x5C, 0x2F, 0x62, 0x66, 0x6E, 0x72, 0x74].contains(e) else { throw fail("string") }
                    k += 2
                    continue
                }
                k += 1
            }
            throw fail("string")
        }

        /// -?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?；没有匹配时返回 nil
        mutating func number() -> String? {
            let start = i
            var k = i
            if k < u.count, u[k] == 0x2D { k += 1 }
            guard k < u.count, Parser.isDigit(u[k]) else { return nil }
            if u[k] == 0x30 { k += 1 } else { while k < u.count, Parser.isDigit(u[k]) { k += 1 } }
            if k + 1 < u.count, u[k] == 0x2E, Parser.isDigit(u[k + 1]) {
                k += 1
                while k < u.count, Parser.isDigit(u[k]) { k += 1 }
            }
            if k < u.count, u[k] == 0x65 || u[k] == 0x45 {
                var j = k + 1
                if j < u.count, u[j] == 0x2B || u[j] == 0x2D { j += 1 }
                if j < u.count, Parser.isDigit(u[j]) {
                    while j < u.count, Parser.isDigit(u[j]) { j += 1 }
                    k = j
                }
            }
            i = k
            return slice(start, k)
        }

        mutating func value(_ depth: Int) throws -> Node {
            if depth > 200 { throw fail("deep") }
            ws()
            guard i < u.count else { throw fail("incomplete") }
            switch u[i] {
            case 0x7B: // {
                i += 1
                var e: [(raw: String, key: String, value: Node)] = []
                ws()
                if i < u.count, u[i] == 0x7D { i += 1; return .object(e) }
                while true {
                    ws()
                    guard i < u.count, u[i] == 0x22 else { throw fail(i < u.count ? "key" : "incomplete") }
                    let raw = try string()
                    ws()
                    guard i < u.count, u[i] == 0x3A else { throw fail(i < u.count ? "colon" : "incomplete") }
                    i += 1
                    let key = (try? JSON.parse(raw))?.string ?? String(raw.dropFirst().dropLast())
                    e.append((raw, key, try value(depth + 1)))
                    ws()
                    guard i < u.count else { throw fail("incomplete") }
                    if u[i] == 0x2C { i += 1; continue }
                    if u[i] == 0x7D { i += 1; return .object(e) }
                    throw fail("object_sep")
                }
            case 0x5B: // [
                i += 1
                var v: [Node] = []
                ws()
                if i < u.count, u[i] == 0x5D { i += 1; return .array(v) }
                while true {
                    v.append(try value(depth + 1))
                    ws()
                    guard i < u.count else { throw fail("incomplete") }
                    if u[i] == 0x2C { i += 1; continue }
                    if u[i] == 0x5D { i += 1; return .array(v) }
                    throw fail("array_sep")
                }
            case 0x22:
                return .scalar(try string())
            default:
                for lit in ["true", "false", "null"] {
                    let l = Array(lit.utf16)
                    if i + l.count <= u.count, Array(u[i..<(i + l.count)]) == l {
                        i += l.count
                        return .scalar(lit)
                    }
                }
                if let n = number() { return .scalar(n) }
                throw fail("value")
            }
        }
    }

    /// 出错说明：词条 client.mongo.json_err.<种类>（三端通用）（还没有时用通用的「不是合法的 JSON」）
    static func message(_ kind: String) -> String {
        let key = "client.mongo.json_err." + kind
        return L10n.has(key) ? tr(key) : tr("client.value.json_invalid")
    }

    // MARK: 打印

    /// indent 为空串时紧凑（与 JSON.stringify 无空格的写法相同）；缩进时放得下 60 列的标量数组写在一行，
    /// Extended JSON 的包装（第一个字段以 $ 开头，例如 {"$oid": "…"}、{"$numberDecimal": "1.10"}）放得下时也写在一行。
    static func print(_ node: Node, indent: String = "  ", level: Int = 0) -> String {
        let pad: (Int) -> String = { k in indent.isEmpty ? "" : "\n" + String(repeating: indent, count: k) }
        let sep = indent.isEmpty ? ":" : ": "
        switch node {
        case .object(let e):
            if e.isEmpty { return "{}" }
            if !indent.isEmpty, e[0].key.hasPrefix("$") {
                let flat = spaced(node)
                if flat.utf16.count <= 60 { return flat }
            }
            return "{" + e.map { pad(level + 1) + $0.raw + sep + print($0.value, indent: indent, level: level + 1) }.joined(separator: ",") + pad(level) + "}"
        case .array(let v):
            if v.isEmpty { return "[]" }
            if !indent.isEmpty, v.allSatisfy({ !$0.isContainer }) {
                let flat = "[" + v.map { print($0, indent: "", level: 0) }.joined(separator: ", ") + "]"
                if flat.utf16.count <= 60 { return flat }
            }
            return "[" + v.map { pad(level + 1) + print($0, indent: indent, level: level + 1) }.joined(separator: ",") + pad(level) + "]"
        case .scalar(let raw):
            return raw
        }
    }

    /// 一行、带空格的写法：{"$oid": "…"}、[1, 2]
    private static func spaced(_ node: Node) -> String {
        switch node {
        case .object(let e): return e.isEmpty ? "{}" : "{" + e.map { $0.raw + ": " + spaced($0.value) }.joined(separator: ", ") + "}"
        case .array(let v): return "[" + v.map(spaced).joined(separator: ", ") + "]"
        case .scalar(let raw): return raw
        }
    }

    /// 一行写法（索引键、部分索引条件等放在表格单元格里）：{"a": 1, "b": -1}
    static func inline(_ j: JSON) -> String {
        switch j {
        case .object(let o):
            if o.isEmpty { return "{}" }
            return "{" + o.pairs.map { JSON($0.0).encoded() + ": " + inline($0.1) }.joined(separator: ", ") + "}"
        case .array(let a):
            return "[" + a.map(inline).joined(separator: ", ") + "]"
        default:
            return j.encoded()
        }
    }

    // MARK: 与 JSON 互转

    /// 服务端返回的 JSON 值转成语法树（字段顺序不变）。Lemi 文档 JSON 里裸写的数只有 int32 与带小数的 double，经过 Double 往返不变。
    static func node(_ j: JSON) -> Node {
        switch j {
        case .object(let o): return .object(o.pairs.map { (JSON($0.0).encoded(), $0.0, node($0.1)) })
        case .array(let a): return .array(a.map(node))
        default: return .scalar(j.encoded())
        }
    }

    /// 对象的顶层字段
    static func field(_ n: Node, _ name: String) -> Node? {
        guard case .object(let e) = n else { return nil }
        return e.first { $0.key == name }?.value
    }

    /// 去掉对象的某个顶层字段（复制为新文档时去掉 _id）
    static func without(_ n: Node, _ name: String) -> Node {
        guard case .object(let e) = n else { return n }
        return .object(e.filter { $0.key != name })
    }
}
