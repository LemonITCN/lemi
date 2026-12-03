import Foundation

/// 「按此值筛选」与表格页筛选条件的合并（非关系库，同网页版 modules/grid/model.ts 的 docFilterFor / searchFilterFor / mergeFilter）。
/// 关系库的 WHERE 片段由核心 grid.copy（format=where）生成。
enum GridFilter {
    /// 文档库：按此值筛选的过滤器 JSON；没有这个字段时为 {"字段": {"$exists": false}}
    static func document(_ field: String, _ v: JSON) -> String {
        var o = JSONObject()
        if let p = Cells.plain(v) { o[field] = p } else { o[field] = ["$exists": false] }
        return JSON.object(o).encoded()
    }

    /// query string 里有特殊含义的字符（字段名里要转义）
    private static let esSpecial = Set("+-=&|><!(){}[]^\"~*?:\\/ \t\n\r")

    /// 搜索库：按此值筛选的 query string（字段:"值"）；空值与没有的字段为 !_exists_:字段
    static func search(_ field: String, _ v: JSON) -> String {
        let n = field.map { esSpecial.contains($0) ? "\\" + String($0) : String($0) }.joined()
        if v == .null || Cells.plain(v) == nil { return "!_exists_:" + n }
        let text = CellText.plain(v).map { $0 == "\"" || $0 == "\\" ? "\\" + String($0) : String($0) }.joined()
        return n + ":\"" + text + "\""
    }

    private static func hasOperator(_ o: JSONObject) -> Bool { o.keys.contains { $0.hasPrefix("$") } }

    /// 把「按此值筛选」得到的条件并进现有的筛选条件：关系库与搜索库的 query string 用 AND 连接；
    /// 文档库的过滤器字段不冲突时合并成一个对象，否则用 $and；搜索库现有条件是 Query DSL 时放进 bool.filter；现有条件不合法时用新条件代替
    static func merge(model: String, where w0: String, cond: String) -> String {
        let w = w0.trimmingCharacters(in: .whitespacesAndNewlines)
        if w.isEmpty { return cond }
        if model == "document" {
            if case .object(let a)? = try? JSON.parse(w), case .object(let b)? = try? JSON.parse(cond) {
                if !hasOperator(a) && !hasOperator(b) && !b.keys.contains(where: { a[$0] != nil }) {
                    var m = a
                    for (k, v) in b.pairs { m[k] = v }
                    return JSON.object(m).encoded()
                }
                return JSON(["$and": [JSON.object(a), JSON.object(b)]]).encoded()
            }
            return cond
        }
        if model == "search" && w.hasPrefix("{") {
            guard let a = try? JSON.parse(w) else { return cond }
            let qs: JSON = ["query_string": ["query": JSON(cond)]]
            if case .object(let o) = a, o.keys.count == 1, let q = o["query"], case .object = q {
                return JSON(["query": ["bool": ["filter": [q, qs]]]]).encoded()
            }
            return JSON(["bool": ["filter": [a, qs]]]).encoded()
        }
        return "(\(w)) AND \(cond)"
    }
}
