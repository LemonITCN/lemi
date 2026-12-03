import Foundation

/// 表格的数据与本地改动：原始行、改过的单元格、新行、待删除行、撤销栈。
/// 三端的编辑状态只记录这些改动，提交时交给核心 grid.changeset 组装成 spec §9.2 的变更集。
public final class GridModel {
    public enum RowState { case clean, modified, inserted, deleted }

    public private(set) var columns: [ResultColumn] = []
    public private(set) var rows: [[JSON]] = []
    public private(set) var edits: [Int: [Int: JSON]] = [:]
    public private(set) var added: [[JSON]] = []
    public private(set) var deleted = Set<Int>()
    private var undoStack: [(r: Int, c: Int, prev: JSON?, addedRow: Bool)] = []

    public static let defaultValue: JSON = ["$default": true]
    /// 文档里没有这个字段（文档类结果的空格子、「删除字段」）
    public static let noneValue: JSON = ["$none": true]

    public init() {}

    public var n0: Int { rows.count }
    public var total: Int { rows.count + added.count }
    public var columnCount: Int { columns.count }

    public func setData(columns: [ResultColumn], rows: [[JSON]]) {
        self.columns = columns
        self.rows = rows
        revertAll()
    }

    public func appendRows(_ more: [[JSON]]) { rows.append(contentsOf: more) }

    public func value(_ r: Int, _ c: Int) -> JSON {
        if r < n0 {
            if let m = edits[r], let v = m[c] { return v }
            let row = rows[r]
            return c < row.count ? row[c] : .null
        }
        let a = r - n0
        guard a < added.count, c < added[a].count else { return .null }
        return added[a][c]
    }

    public func original(_ r: Int, _ c: Int) -> JSON {
        guard r < n0 else { return value(r, c) }
        let row = rows[r]
        return c < row.count ? row[c] : .null
    }

    public func isEdited(_ r: Int, _ c: Int) -> Bool { r < n0 && edits[r]?[c] != nil }

    public func rowState(_ r: Int) -> RowState {
        if r >= n0 { return .inserted }
        if deleted.contains(r) { return .deleted }
        if let m = edits[r], !m.isEmpty { return .modified }
        return .clean
    }

    public var changeCount: Int {
        var n = added.count + deleted.count
        for (r, m) in edits where !m.isEmpty && !deleted.contains(r) { n += 1 }
        return n
    }

    public var hasChanges: Bool { changeCount > 0 }

    public func set(_ r: Int, _ c: Int, _ v: JSON, record: Bool = true) {
        guard r < total, c < columns.count, !deleted.contains(r) else { return }
        if r < n0 {
            var m = edits[r] ?? [:]
            if record { undoStack.append((r, c, m[c], false)) }
            if original(r, c) == v { m[c] = nil } else { m[c] = v }
            edits[r] = m.isEmpty ? nil : m
        } else {
            let a = r - n0
            if record { undoStack.append((r, c, added[a][c], true)) }
            added[a][c] = v
        }
    }

    /// 撤销最近一次单元格修改，返回被撤销的位置。
    @discardableResult
    public func undo() -> (Int, Int)? {
        guard let u = undoStack.popLast() else { return nil }
        if u.addedRow {
            let a = u.r - n0
            if a >= 0, a < added.count { added[a][u.c] = u.prev ?? GridModel.defaultValue }
        } else {
            set(u.r, u.c, u.prev ?? original(u.r, u.c), record: false)
        }
        return (u.r, u.c)
    }

    /// 新增一行（可复制某行的非键列），返回新行号。
    @discardableResult
    /// blank 是新行里没填的格子：关系库为 {"$default": true}（插入时不写该列），文档类结果为 {"$none": true}（没有这个字段）。
    public func addRow(copyFrom: Int? = nil, keyCols: [String] = [], blank: JSON = GridModel.defaultValue) -> Int {
        let row: [JSON] = columns.enumerated().map { (c, col) in
            if let src = copyFrom, !keyCols.contains(col.fieldName) { return value(src, c) }
            return blank
        }
        added.append(row)
        return total - 1
    }

    /// 切换删除标记；新行直接移除。
    public func toggleDelete(_ list: [Int]) {
        var removeAdded: [Int] = []
        for r in list {
            if r >= n0 { removeAdded.append(r - n0) } else if deleted.contains(r) { deleted.remove(r) } else { deleted.insert(r) }
        }
        if !removeAdded.isEmpty {
            let drop = Set(removeAdded)
            added = added.enumerated().filter { !drop.contains($0.offset) }.map { $0.element }
            undoStack.removeAll { $0.addedRow }
        }
    }

    public func revertAll() {
        edits = [:]
        added = []
        deleted = []
        undoStack = []
    }

    public func revertCell(_ r: Int, _ c: Int) {
        if r < n0 { set(r, c, original(r, c)) }
    }

    /// 交给 grid.changeset 的改动描述：
    /// {updates: [{row: <原始整行>, set: {"<列序号>": 新值}}], inserts: [<整行，$default 表示用默认值>], deletes: [<原始整行>]}
    /// grid.changeset 的 edits（docs/desktop.md §8.9 的第一种写法，三端一致；三端只记录改动，变更集由核心统一生成），顺序同网页版：
    ///   {"op": "update", "row": [原始行], "set": {"<列序号>": 新值}}
    ///   {"op": "insert", "values": {"<列序号>": 值}}（没写的列用默认值，不出现在 values 里）
    ///   {"op": "delete", "row": [原始行]}
    public func editsPayload() -> JSON {
        var out: [JSON] = []
        for r in edits.keys.sorted() where !deleted.contains(r) {
            guard let m = edits[r], !m.isEmpty else { continue }
            var set = JSONObject()
            for c in m.keys.sorted() { set[String(c)] = m[c] ?? .null }
            out.append(["op": "update", "row": .array(rows[r]), "set": .object(set)])
        }
        for a in added {
            var values = JSONObject()
            for (c, v) in a.enumerated() where v != GridModel.defaultValue { values[String(c)] = v }
            out.append(["op": "insert", "values": .object(values)])
        }
        for r in deleted.sorted() { out.append(["op": "delete", "row": .array(rows[r])]) }
        return .array(out)
    }
}

/// 单元格的本地显示（核心的 grid.cell_text 是权威；对象类单元格先用这里的简写，拿到核心结果后替换）。
public enum CellText {
    public enum Style { case normal, null, special, none, json }

    public static func display(_ v: JSON, nullText: String) -> (String, Style) {
        switch v {
        case .null: return (nullText, .null)
        case .string(let s): return (oneLine(s), .normal)
        case .number, .bool: return (v.str, .normal)
        case .array: return (clip(v.encoded()), .json)
        case .object(let o):
            if o["$default"] != nil { return ("DEFAULT", .special) }
            if let b = o["$bin"] {
                let bytes = Data(base64Encoded: b.str) ?? Data()
                let len = o["len"]?.int ?? bytes.count
                let hex = bytes.prefix(16).map { String(format: "%02X", $0) }.joined()
                return ("0x" + hex + (len > 16 ? "… (\(Format.bytes(Double(len))))" : ""), .special)
            }
            if let t = o["$trunc"] { return (oneLine(t.str) + "…", .normal) }
            if let j = o["$json"] { return (clip(j.encoded()), .json) }
            if let e = o["$ext"] {
                let t = e.str, val = o["v"]?.str ?? ""
                return (t == "ObjectId" ? "ObjectId(\(val))" : val, .special)
            }
            if o["$none"] != nil { return ("", .none) }
            if let h = o["$hex"] { return ("0x" + h.str.uppercased(), .special) }
            return (clip(v.encoded()), .json)
        }
    }

    /// 复制、发给智能体用的纯文本：NULL 写 nullText，二进制写 0x 十六进制。
    public static func plain(_ v: JSON, nullText: String = "") -> String {
        switch v {
        case .null: return nullText
        case .string(let s): return s
        case .number, .bool: return v.str
        case .array: return v.encoded()
        case .object(let o):
            if o["$default"] != nil { return "" }
            if let b = o["$bin"] { return "0x" + (Data(base64Encoded: b.str) ?? Data()).map { String(format: "%02X", $0) }.joined() }
            if let t = o["$trunc"] { return t.str }
            if let j = o["$json"] { return j.encoded() }
            if o["$ext"] != nil { return o["v"]?.str ?? "" }
            if o["$none"] != nil { return "" }
            if let h = o["$hex"] { return "0x" + h.str.uppercased() }
            return v.encoded()
        }
    }

    public static func isSpecial(_ v: JSON) -> Bool { v.isObject || v.isArray }

    static func oneLine(_ s: String) -> String {
        var t = s.count > 300 ? String(s.prefix(300)) : s
        if t.contains("\n") || t.contains("\r") || t.contains("\t") {
            t = t.replacingOccurrences(of: "\r\n", with: " ↵ ").replacingOccurrences(of: "\n", with: " ↵ ")
                .replacingOccurrences(of: "\r", with: " ↵ ").replacingOccurrences(of: "\t", with: " ")
        }
        return t
    }

    static func clip(_ s: String) -> String { s.count > 300 ? String(s.prefix(300)) + "…" : s }

    /// 需要在值面板里编辑的值（多行、截断、二进制、JSON、长文本）。
    public static func needsPanel(_ v: JSON, kind: String) -> Bool {
        if case .string(let s) = v { return s.contains("\n") || (kind == "text" && s.count > 200) }
        if case .object(let o) = v { return o["$trunc"] != nil || o["$bin"] != nil || o["$json"] != nil }
        if v.isArray { return true }
        return kind == "json" || kind == "binary"
    }

    /// 解析从 Excel 复制来的 TSV（核心 grid.parse_paste 不可用时的兜底）。
    public static func parseTSV(_ text: String) -> [[String]] {
        var rows: [[String]] = [], row: [String] = [], field = ""
        var quoted = false, atStart = true
        let chars = Array(text.replacingOccurrences(of: "\r\n", with: "\n").replacingOccurrences(of: "\r", with: "\n"))
        var i = 0
        while i < chars.count {
            let ch = chars[i]
            if quoted {
                if ch == "\"" {
                    if i + 1 < chars.count, chars[i + 1] == "\"" { field.append("\""); i += 2; continue }
                    quoted = false; i += 1; continue
                }
                field.append(ch); i += 1; continue
            }
            if ch == "\"" && atStart { quoted = true; atStart = false; i += 1; continue }
            if ch == "\t" { row.append(field); field = ""; atStart = true; i += 1; continue }
            if ch == "\n" { row.append(field); rows.append(row); row = []; field = ""; atStart = true; i += 1; continue }
            field.append(ch); atStart = false; i += 1
        }
        if !field.isEmpty || !row.isEmpty { row.append(field); rows.append(row) }
        while rows.count > 1, rows.last == [""] { rows.removeLast() }
        return rows
    }

    /// 生成 TSV（核心 grid.copy 不可用时的兜底）。
    public static func toTSV(_ rows: [[String]]) -> String {
        rows.map { r in r.map { f in
            (f.contains("\t") || f.contains("\n") || f.contains("\"") || f.contains("\r")) ? "\"" + f.replacingOccurrences(of: "\"", with: "\"\"") + "\"" : f
        }.joined(separator: "\t") }.joined(separator: "\n")
    }
}
