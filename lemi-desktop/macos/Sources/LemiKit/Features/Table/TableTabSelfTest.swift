import AppKit

/// 表格页文档模型的自测：MongoDB 集合与 Elasticsearch 索引，用构造的 /data/query 结果离屏出图（示例库只有 SQLite，不连服务端），
/// 另外核对「按此值筛选」与筛选条件合并的纯逻辑（只在不对时记一页失败）。
extension TableTab {
    static func selfTestDocModels(server: String, ws: String) async {
        checkFilters()
        let size = NSSize(width: 1180, height: 520)

        // MongoDB：过滤器、投影，新增一行（没填的字段为空），删掉一个字段（待提交）
        let mongo = Conn(["id": "selftest-mongo", "workspace_id": JSON(ws), "name": "订单库", "driver": "mongodb", "access": "manage", "env": "dev"])
        func mcol(_ n: String, _ kind: String) -> JSON {
            ["name": JSON(n), "type": JSON(kind), "kind": JSON(kind), "origin": JSON(n), "table": "orders", "db": "shop", "pk": JSON(n == "_id")]
        }
        let mcols: [JSON] = [mcol("_id", "other"), mcol("order_no", "string"), mcol("customer", "document"), mcol("status", "string"),
                             mcol("total", "decimal"), mcol("created_at", "datetime"), mcol("note", "string")]
        func oid(_ s: String) -> JSON { ["$ext": "ObjectId", "v": JSON(s)] }
        func dec(_ s: String) -> JSON { ["$ext": "Decimal128", "v": JSON(s)] }
        func date(_ s: String) -> JSON { ["$ext": "Date", "v": JSON(s)] }
        let none: JSON = ["$none": true]
        let names = ["林晓", "周宁", "Emma Clarke", "陈一鸣", "Lukas Weber", "王珂", "佐藤 美咲", "赵乔"]
        let tiers = ["gold", "silver", "gold", "bronze", "silver", "gold", "silver", "bronze"]
        var mrows: [JSON] = []
        for i in 0..<names.count {
            let cust: JSON = ["$json": ["name": JSON(names[i]), "tier": JSON(tiers[i])]]
            let note: JSON = i % 3 == 0 ? JSON("工作日送达") : (i % 3 == 1 ? none : .null)
            mrows.append([oid(String(format: "6650f1c2a9b4e83d2c1f0a%02x", 0x11 + i)), JSON(String(format: "SO-20261130-%04d", 42 + i)), cust, "paid",
                          dec(String(format: "%.2f", 89.9 + Double(i) * 37.25)), date(String(format: "2026-11-30T%02d:12:45.120Z", 8 + i)), note])
        }
        let mresult: JSON = ["kind": "rows", "columns": .array(mcols), "rows": .array(mrows), "has_more": true, "cursor": "", "duration_ms": 6,
                             "editable": ["ok": true, "db": "shop", "table": "orders", "key": ["_id"]], "model": "document"]
        let mtab = WorkspaceTab(id: "selftest-mongo-table", kind: "table", title: "orders", server: server, workspace: ws, connectionId: mongo.id, key: nil,
                                params: ["database": "shop", "table": "orders", "where": #"{"status": "paid"}"#, "projection": #"{"items": 0}"#])
        let mt = TableTab.preview(tab: mtab, conn: mongo, result: mresult)
        await SelfTest.sheetSnapshot(mt, size: size, name: "24-table-mongo", wait: 1200) {
            mt.grid.addRow()
            mt.grid.selfTestSet(1, 6, GridModel.noneValue)
        }

        // Elasticsearch：query string 条件，排序框为空时显示示例（深色）
        let es = Conn(["id": "selftest-es", "workspace_id": JSON(ws), "name": "日志集群", "driver": "elasticsearch", "access": "write", "env": "prod"])
        func ecol(_ n: String, _ kind: String) -> JSON {
            ["name": JSON(n), "type": JSON(kind), "kind": JSON(kind), "origin": JSON(n), "table": "logs-2026.12", "db": "", "pk": JSON(n == "_id")]
        }
        let ecols: [JSON] = [ecol("_id", "string"), ecol("_index", "string"), ecol("_score", "float"), ecol("@timestamp", "datetime"),
                             ecol("level", "string"), ecol("service", "string"), ecol("message", "text"), ecol("latency_ms", "int")]
        let levels = ["error", "warn", "error", "info", "error", "warn"]
        let services = ["checkout", "gateway", "checkout", "search", "payment", "gateway"]
        let msgs = ["upstream timeout after 3000ms", "slow response from inventory", "card authorization failed: code 51",
                    "query took longer than expected", "duplicate idempotency key", "retrying request (attempt 2)"]
        let scores: [Double] = [9.21, 8.4, 7.63, 6.8, 5.97, 5.2]
        var erows: [JSON] = []
        for i in 0..<levels.count {
            erows.append([JSON(String(format: "Xk2%03dPq", 400 + i * 7)), "logs-2026.12", JSON(scores[i]),
                          JSON(String(format: "2026-12-02T09:%02d:31.004Z", 10 + i * 3)), JSON(levels[i]), JSON(services[i]), JSON(msgs[i]), JSON(120 + i * 415)])
        }
        let eresult: JSON = ["kind": "rows", "columns": .array(ecols), "rows": .array(erows), "has_more": true, "cursor": "WzE3MzMxMzA0MzEwMDQsIlhrMjQzNVBxIl0=",
                             "duration_ms": 14, "editable": ["ok": true, "db": "", "table": "logs-2026.12", "key": ["_id", "_index"]], "model": "search"]
        let etab = WorkspaceTab(id: "selftest-es-table", kind: "table", title: "logs-2026.12", server: server, workspace: ws, connectionId: es.id, key: nil,
                                params: ["database": "", "table": "logs-2026.12", "where": "level:error AND latency_ms:>100"])
        await SelfTest.sheetSnapshot(TableTab.preview(tab: etab, conn: es, result: eresult), size: size, name: "24-table-es-dark", wait: 1200, dark: true)
    }

    /// 「按此值筛选」与合并的纯逻辑（同网页版 modules/grid/model.ts 的用例）
    private static func checkFilters() {
        var errs: [String] = []
        func expect(_ got: String, _ want: String, _ what: String) { if got != want { errs.append("\(what)：得到 \(got)，应为 \(want)") } }
        expect(GridFilter.document("status", "paid"), #"{"status":"paid"}"#, "文档按值筛选")
        expect(GridFilter.document("note", ["$none": true]), #"{"note":{"$exists":false}}"#, "文档按缺失字段筛选")
        expect(GridFilter.document("_id", ["$ext": "ObjectId", "v": "6650f1c2a9b4e83d2c1f0a11"]), #"{"_id":{"$oid":"6650f1c2a9b4e83d2c1f0a11"}}"#, "文档按 ObjectId 筛选")
        expect(GridFilter.search("level", "error"), #"level:"error""#, "搜索按值筛选")
        expect(GridFilter.search("http.status code", "a\"b"), #"http.status\ code:"a\"b""#, "搜索字段名与值转义")
        expect(GridFilter.search("level", .null), "!_exists_:level", "搜索空值")
        expect(GridFilter.merge(model: "document", where: #"{"a": 1}"#, cond: #"{"b":2}"#), #"{"a":1,"b":2}"#, "文档合并不冲突")
        expect(GridFilter.merge(model: "document", where: #"{"a": 1}"#, cond: #"{"a":2}"#), #"{"$and":[{"a":1},{"a":2}]}"#, "文档合并冲突用 $and")
        expect(GridFilter.merge(model: "document", where: "not json", cond: #"{"b":2}"#), #"{"b":2}"#, "文档现有条件不合法")
        expect(GridFilter.merge(model: "search", where: "level:error", cond: #"service:"api""#), #"(level:error) AND service:"api""#, "搜索 query string 合并")
        expect(GridFilter.merge(model: "search", where: #"{"query": {"term": {"a": 1}}}"#, cond: "b:1"),
               #"{"query":{"bool":{"filter":[{"term":{"a":1}},{"query_string":{"query":"b:1"}}]}}}"#, "搜索 DSL 合并")
        expect(GridFilter.merge(model: "relational", where: "a = 1", cond: "b = 2"), "(a = 1) AND b = 2", "关系库合并")
        if !errs.isEmpty { SelfTest.record("24-table-checks", ok: false, error: errs.joined(separator: "；")) }
    }
}
