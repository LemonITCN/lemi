import Foundation

/// Elasticsearch 结构页与对话框用的纯函数（同网页版 drivers/elasticsearch/forms.ts、docdiff.ts 与 ui.ts 的 rowKey）：
/// 索引名校验、JSON 对象解析、设置展开与可改判断、追加字段的映射、映射树、模板引用、整篇文档的修改计算。
/// 不碰界面，只依赖 JSON。
nonisolated enum ESForms {
    // MARK: 名称

    /// 索引名（ES 规则的常见部分）：小写；不含 \ / * ? " < > | 空白 , # :；不以 - _ + 开头；不是 . 或 ..；不超过 255 字节
    static func indexNameOK(_ n: String) -> Bool {
        if n.isEmpty || n == "." || n == ".." { return false }
        if let c = n.first, "-_+".contains(c) { return false }
        if n != n.lowercased() { return false }
        if n.contains(where: { $0.isWhitespace || "\\/*?\"<>|,#:".contains($0) }) { return false }
        return n.utf8.count <= 255
    }

    /// 逗号或空白分隔的名称
    static func splitNames(_ s: String) -> [String] {
        s.split(whereSeparator: { $0 == "," || $0.isWhitespace }).map(String.init).filter { !$0.isEmpty }
    }

    // MARK: JSON

    enum Parsed: Equatable {
        /// 空文本
        case empty
        /// JSON 对象
        case object(JSON)
        /// 不是对象或不合法
        case invalid
    }

    /// 解析 JSON 对象
    static func parseObject(_ text: String) -> Parsed {
        let s = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if s.isEmpty { return .empty }
        guard let v = try? JSON.parse(s), v.isObject else { return .invalid }
        return .object(v)
    }

    /// 解析出的对象（空文本或不合法时为 nil）
    static func object(_ text: String) -> JSON? {
        if case .object(let o) = parseObject(text) { return o }
        return nil
    }

    /// JS 的真值（网页版 `o.properties ? …` 这类判断）
    static func truthy(_ v: JSON) -> Bool {
        switch v {
        case .null: return false
        case .bool(let b): return b
        case .number(let d): return d != 0
        case .string(let s): return !s.isEmpty
        default: return true
        }
    }

    /// 紧凑 JSON，超过 max 个字符截断加「…」（同网页版 compactJSON）
    static func compact(_ v: JSON, _ max: Int = .max) -> String {
        let s = v.encoded()
        return s.count > max ? String(s.prefix(max)) + "…" : s
    }

    // MARK: 设置

    /// 设置展开成「点号路径 → 文本」（嵌套与扁平两种写法都接受；字符串原样，其余写成 JSON）
    static func flattenSettings(_ v: JSON) -> [String: String] {
        var out: [String: String] = [:]
        func walk(_ v: JSON, _ prefix: String) {
            guard case .object(let o) = v else {
                if !prefix.isEmpty { out[prefix] = v.string ?? v.encoded() }
                return
            }
            for (k, x) in o.pairs {
                let p = prefix.isEmpty ? k : prefix + "." + k
                if x.isObject { walk(x, p) } else { out[p] = x.string ?? x.encoded() }
            }
        }
        walk(v, "")
        return out
    }

    /// 设置能不能在线修改：名单里的名称精确匹配，或以 * 结尾的前缀匹配
    static func isDynamic(_ key: String, _ list: [String]) -> Bool {
        list.contains { $0.hasSuffix("*") ? key.hasPrefix(String($0.dropLast())) : $0 == key }
    }

    /// 设置的新值：原值是数组（JSON）时按 JSON 解析，其余按文本
    static func settingValue(_ text: String, orig: String?) -> JSON {
        if let o = orig, o.hasPrefix("["), let j = try? JSON.parse(text) { return j }
        return JSON(text)
    }

    // MARK: 追加字段

    /// 追加字段的一行：字段路径（点号表示对象里的字段）、类型、其他参数（JSON 对象）
    struct FieldRow: Equatable {
        var path = ""
        var type = "keyword"
        var params = ""
    }

    enum Built: Equatable {
        /// {properties: …}
        case ok(JSON)
        /// 出错的行（从 1 起）与原因：field（路径或类型没填）/ params（参数不是 JSON 对象）
        case bad(row: Int, reason: String)
    }

    /// 追加字段的表格行转成 {properties: …}（点号路径展开成对象的 properties）
    static func buildProperties(_ rows: [FieldRow]) -> Built {
        var props = JSONObject()
        for (i, r) in rows.enumerated() {
            let n = i + 1
            let path = r.path.trimmingCharacters(in: .whitespacesAndNewlines)
            let type = r.type.trimmingCharacters(in: .whitespacesAndNewlines)
            let ptext = r.params.trimmingCharacters(in: .whitespacesAndNewlines)
            if path.isEmpty && type.isEmpty && ptext.isEmpty { continue }
            let parts = path.components(separatedBy: ".")
            if path.isEmpty || type.isEmpty || parts.contains(where: { $0.isEmpty }) { return .bad(row: n, reason: "field") }
            var leaf = JSONObject()
            leaf["type"] = JSON(type)
            if !ptext.isEmpty {
                guard let p = object(ptext)?.object else { return .bad(row: n, reason: "params") }
                for (k, v) in p.pairs { leaf[k] = v }
            }
            put(&props, parts[...], .object(leaf))
        }
        return .ok(["properties": .object(props)])
    }

    /// 按路径放进嵌套的 properties（中间层没有就建 {properties: {}}，已有就补上 properties）
    private static func put(_ obj: inout JSONObject, _ parts: ArraySlice<String>, _ leaf: JSON) {
        guard let k = parts.first else { return }
        if parts.count == 1 { obj[k] = leaf; return }
        var node = obj[k] ?? ["properties": [:]]
        var sub = node["properties"].object ?? JSONObject()
        put(&sub, parts.dropFirst(), leaf)
        node["properties"] = .object(sub)
        obj[k] = node
    }

    /// 追加字段时可选的类型
    static let fieldTypes = ["keyword", "text", "match_only_text", "long", "integer", "short", "byte", "double", "float", "half_float", "scaled_float",
                             "unsigned_long", "boolean", "date", "date_nanos", "ip", "geo_point", "geo_shape", "object", "nested", "flattened", "binary",
                             "wildcard", "version", "constant_keyword", "search_as_you_type", "dense_vector", "alias"]

    // MARK: 映射树

    /// 映射树的一个字段：对象 / nested 的 properties 为子节点，多字段（fields）也作为子节点（multi）
    struct MapField: Equatable {
        var name: String
        var path: String
        var type: String
        var params: JSONObject
        var children: [MapField]
        var multi: Bool
    }

    /// 映射本体（包在 mappings 里时取出来）
    static func unwrap(_ mapping: JSON) -> JSON { mapping["mappings"].isObject ? mapping["mappings"] : mapping }

    /// 映射（{properties: …}，或包在 mappings 里）转成树；同层按名称排序
    static func mappingTree(_ mapping: JSON) -> [MapField] {
        guard let props = unwrap(mapping)["properties"].object else { return [] }
        return walk(props, "")
    }

    private static func walk(_ props: JSONObject, _ prefix: String) -> [MapField] {
        props.keys.sorted().map { name in
            let def = props[name] ?? .null
            let path = prefix.isEmpty ? name : prefix + "." + name
            var params = JSONObject()
            for (k, v) in def.object?.pairs ?? [] where k != "type" && k != "properties" && k != "fields" { params[k] = v }
            let sub = def["properties"]
            let children = sub.object.map { walk($0, path) } ?? []
            let fields = def["fields"].object
            let multi: [MapField] = (fields?.keys.sorted() ?? []).map { f in
                let fd = fields?[f] ?? .null
                var fp = JSONObject()
                for (k, v) in fd.object?.pairs ?? [] where k != "type" { fp[k] = v }
                return MapField(name: f, path: path + "." + f, type: fd["type"].str, params: fp, children: [], multi: true)
            }
            let type = def["type"].str.isEmpty ? (truthy(sub) ? "object" : "") : def["type"].str
            return MapField(name: name, path: path, type: type, params: params, children: children + multi, multi: false)
        }
    }

    /// 树里的字段总数
    static func countFields(_ nodes: [MapField]) -> Int {
        nodes.reduce(0) { $0 + 1 + countFields($1.children) }
    }

    /// 映射里除 properties 以外的顶层参数（dynamic、_source、_routing…）
    static func mappingMeta(_ mapping: JSON) -> JSONObject {
        var o = unwrap(mapping).object ?? JSONObject()
        o["properties"] = nil
        return o
    }

    // MARK: 模板

    /// 模板名的前缀 → 模板类型
    static let templatePrefix = ["_index_template": "index_template", "_component_template": "component_template", "_template": "legacy_template"]

    /// 结构页的对象名是不是模板（_index_template/<名> 等），是时返回类型与名称
    static func templateRef(_ table: String) -> (kind: String, name: String)? {
        guard let i = table.firstIndex(of: "/"), i > table.startIndex, let kind = templatePrefix[String(table[..<i])] else { return nil }
        return (kind, String(table[table.index(after: i)...]))
    }

    /// 新建模板时各类型的骨架
    static func templateSkeleton(_ kind: String) -> JSON {
        switch kind {
        case "index_template":
            return ["index_patterns": ["logs-*"], "priority": 100,
                    "template": ["settings": ["index.number_of_shards": 1], "mappings": ["properties": [:]], "aliases": [:]]]
        case "component_template":
            return ["template": ["settings": [:], "mappings": ["properties": [:]]]]
        default:
            return [:]
        }
    }

    // MARK: 整篇文档

    /// 普通 JSON 值 → 单元格编码：字符串原样，null 为 null，其余（数字、布尔、对象、数组）为 {"$json": 值}
    static func cellOf(_ v: JSON) -> JSON {
        switch v {
        case .null: return .null
        case .string: return v
        default: return ["$json": v]
        }
    }

    /// 原文与编辑后的文档按顶层字段比较（对象不看键的顺序）：改动的字段进 set，原值进 old（服务端按 old 比较当前值做乐观并发）；
    /// 删掉的字段在 set 里为 {"$none": true}，新加的字段在 old 里为 {"$none": true}。没有变化返回 nil
    static func docChanges(_ orig: JSONObject, _ next: JSONObject) -> (set: JSON, old: JSON)? {
        var set = JSONObject(), old = JSONObject()
        for (k, v) in next.pairs {
            if let o = orig[k], o == v { continue }
            set[k] = cellOf(v)
            old[k] = orig[k].map(cellOf) ?? ["$none": true]
        }
        for (k, v) in orig.pairs where next[k] == nil {
            set[k] = ["$none": true]
            old[k] = cellOf(v)
        }
        return set.isEmpty ? nil : (.object(set), .object(old))
    }

    /// 行的键：_id、_index、_routing（单元格是文本时才带上）；没有 _id 时为 nil
    static func rowKey(_ row: [String: JSON], keyCols: [String]) -> JSONObject? {
        var key = JSONObject()
        for k in keyCols.isEmpty ? ["_id", "_index"] : keyCols {
            if case .string(let s)? = row[k] { key[k] = .string(s) }
        }
        guard let id = key["_id"]?.string, !id.isEmpty else { return nil }
        return key
    }
}
