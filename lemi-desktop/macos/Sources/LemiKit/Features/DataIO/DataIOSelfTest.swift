import AppKit

/// 导入导出对话框的自测（页名 23-dataio-…）：示例库只有 SQLite，非关系库用构造的连接（driver 为 mongodb / elasticsearch）
/// 与构造的结构、上传预览、导入结果离屏出图，不发与它们有关的请求（对话框的 model / structure / selfTest… 注入入口）；
/// 关系库用示例库的真连接对照（只取表结构，不上传、不导入、不导出）。
enum DataIOSelfTest {
    static func run(_ content: NSView, server: String, ws: String) async {
        let mongo = Conn(["id": "selftest-mongo", "workspace_id": JSON(ws), "name": "订单库", "driver": "mongodb", "access": "manage", "env": "dev"])
        let es = Conn(["id": "selftest-es", "workspace_id": JSON(ws), "name": "ES 8.17", "driver": "elasticsearch", "access": "manage", "env": "dev"])
        let sqlite = Store.shared.server(server)?.conns[ws]?.first { $0.driver == "sqlite" }
        guard let info = parse(Fixtures.collection, "collection"), let jsonPreview = parse(Fixtures.jsonPreview, "json-preview"),
              let csvPreview = parse(Fixtures.csvPreview, "csv-preview"), let sqlitePreview = parse(Fixtures.sqlitePreview, "sqlite-preview"),
              let xlsxPreview = parse(Fixtures.xlsxPreview, "xlsx-preview"),
              let result = parse(Fixtures.result, "result") else { return }
        checks(server: server, mongo: mongo, info: info, jsonPreview: jsonPreview, csvPreview: csvPreview)

        // 导出：Mongo 带筛选、排序与投影（默认 JSON；条件前面不带 WHERE）；换成 CSV 多出表头与「NULL 写成」
        func mongoExport() -> ExportDialog {
            ExportDialog(server: server, conn: mongo, db: "shop", table: "orders", where_: #"{"status": "paid", "total": {"$gte": 100}}"#,
                         orderBy: #"{"created_at": -1}"#, sql: nil, projection: #"{"order_no": 1, "customer.name": 1, "total": 1}"#, model: "document")
        }
        await export(mongoExport(), name: "23-dataio-mongo-export")
        let csv = mongoExport()
        csv.selfTestSelect(format: "csv")
        await export(csv, name: "23-dataio-mongo-export-csv")
        // Elasticsearch：格式没有 SQL INSERT、有 NDJSON；控制台查询结果的导出没有「范围」
        let esd = ExportDialog(server: server, conn: es, db: "_", table: "logs-2026.12", where_: #"{"match": {"level": "error"}}"#, orderBy: nil, sql: nil, model: "search")
        esd.selfTestSelect(format: "ndjson")
        await export(esd, name: "23-dataio-es-export")
        await export(ExportDialog(server: server, conn: es, db: "_", table: nil, where_: nil, orderBy: nil,
                                  sql: "GET logs-*/_search\n{\"query\": {\"term\": {\"level\": \"error\"}}}", model: "search"), name: "23-dataio-es-export-result")
        // 关系库对照：条件前面带 WHERE，SQL INSERT 有表名
        if let c = sqlite {
            let d = ExportDialog(server: server, conn: c, db: "main", table: "orders", where_: "status = 'paid' AND total > 100", orderBy: "ordered_at DESC", sql: nil)
            d.selfTestSelect(format: "sql")
            await export(d, name: "23-dataio-sqlite-export-sql")
        }
        await export(mongoExport(), name: "23-dataio-mongo-export-dark", dark: true)

        // 导入 Mongo：选文件前；JSON 文件的预览（字段并集）与第二步「选项」；CSV 的预览与字段映射（已有字段 + 表头里的新字段）；完成页
        func mongoImport() -> ImportDialog {
            ImportDialog(server: server, conn: mongo, db: "shop", table: "orders", model: "document", structure: info) {}
        }
        await shot(mongoImport(), name: "23-dataio-mongo-import-file")
        let jp = mongoImport()
        jp.selfTestLoaded(file: "orders-2026-11.json", size: 48_213, preview: jsonPreview, step: 1)
        await shot(jp, name: "23-dataio-mongo-import-json-preview")
        let jo = mongoImport()
        jo.selfTestLoaded(file: "orders-2026-11.json", size: 48_213, preview: jsonPreview, step: 2)
        await shot(jo, name: "23-dataio-mongo-import-json-options")
        let cp = mongoImport()
        cp.selfTestLoaded(file: "orders-export.csv", size: 2_604, preview: csvPreview, step: 1)
        await shot(cp, name: "23-dataio-mongo-import-csv-preview")
        let cm = mongoImport()
        cm.selfTestLoaded(file: "orders-export.csv", size: 2_604, preview: csvPreview, step: 2)
        await shot(cm, name: "23-dataio-mongo-import-csv-map")
        let cd = mongoImport()
        cd.selfTestLoaded(file: "orders-export.csv", size: 2_604, preview: csvPreview, step: 2)
        await shot(cd, name: "23-dataio-mongo-import-csv-map-dark", dark: true)
        let done = mongoImport()
        done.selfTestLoaded(file: "orders-2026-11.json", size: 48_213, preview: jsonPreview, step: 2, result: result)
        await shot(done, name: "23-dataio-mongo-import-done")
        // Elasticsearch：取不到结构（新索引）时只有表头里的字段；Excel 文件有工作表可选
        let ei = ImportDialog(server: server, conn: es, db: "_", table: "orders-import", model: "search", structure: ["fields": []]) {}
        ei.selfTestLoaded(file: "orders-export.csv", size: 2_604, preview: csvPreview, step: 2)
        await shot(ei, name: "23-dataio-es-import-csv-map")
        let ex = ImportDialog(server: server, conn: es, db: "_", table: "orders-import", model: "search", structure: ["fields": []]) {}
        ex.selfTestLoaded(file: "2026 年 11 月订单.xlsx", size: 18_944, preview: xlsxPreview, step: 1)
        await shot(ex, name: "23-dataio-es-import-xlsx-preview")

        // 关系库对照：示例库 orders 表的真结构 + 构造的 CSV 预览，第二步列映射
        if let c = sqlite {
            let d = ImportDialog(server: server, conn: c, db: "main", table: "orders") {}
            d.selfTestLoaded(file: "orders.csv", size: 1_288, preview: sqlitePreview, step: 2)
            await shot(d, name: "23-dataio-sqlite-import-map", wait: 1500)
        }
    }

    /// 导出对话框：按当前选项算出窗口高度再取图
    private static func export(_ d: ExportDialog, name: String, dark: Bool = false) async {
        let size = d.idealSize
        if dark { await darkShot(d, size: size, name: name) } else { await SelfTest.sheetSnapshot(d, size: size, name: name, wait: 500) }
    }

    private static func shot(_ d: ImportDialog, name: String, dark: Bool = false, wait ms: UInt64 = 700) async {
        if dark { await darkShot(d, size: ImportDialog.size, name: name) } else { await SelfTest.sheetSnapshot(d, size: ImportDialog.size, name: name, wait: ms) }
    }

    /// 深色外观的离屏取图：先给窗口设外观，转几圈运行循环（控件在外观变化后的下一轮才重画），再取图
    private static func darkShot(_ vc: NSViewController, size: NSSize, name: String) async {
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.appearance = NSAppearance(named: .darkAqua)
        win.contentViewController = vc
        win.setContentSize(size)
        await SelfTest.settle(900)
        if let v = win.contentView { _ = SelfTest.snapshot(v, name, dark: true) }
        win.contentViewController = nil
    }

    private static func parse(_ text: String, _ what: String) -> JSON? {
        do { return try JSON.parse(Data(text.utf8)) } catch {
            SelfTest.record("23-dataio-fixture-" + what, ok: false, error: errorText(error))
            return nil
        }
    }

    /// 纯逻辑的核对（格式清单、默认格式、请求体、映射目标与自动对应）：只在不对时记一页失败
    private static func checks(server: String, mongo: Conn, info: JSON, jsonPreview: JSON, csvPreview: JSON) {
        var errs: [String] = []
        func expect(_ ok: Bool, _ what: String) { if !ok { errs.append(what) } }

        // 正式入口按驱动表取数据模型：本机核心带 mongodb 驱动时应为 document
        if Store.shared.server(server)?.driver("mongodb") != nil {
            let d = ExportDialog(server: server, conn: mongo, db: "shop", table: "orders", where_: nil, orderBy: nil, sql: nil)
            expect(d.model == "document", "mongodb 连接的数据模型应为 document，实际 \(d.model)")
        }
        // 导出：非关系库默认 JSON、没有 SQL；筛选（不带 WHERE）、排序、投影都带上；切到整张表时都不带
        let ex = ExportDialog(server: server, conn: mongo, db: "shop", table: "orders", where_: #"{"status": "paid"}"#, orderBy: "", sql: nil,
                              catalog: "", projection: #"{"total": 1}"#, model: "document")
        var b = ex.requestBody()
        expect(b["format"].str == "json", "非关系库默认格式应为 json，实际 \(b["format"].str)")
        expect(b["where"].str == #"{"status": "paid"}"# && b["projection"].str == #"{"total": 1}"# && b["sql_table"].isNull, "导出请求体的筛选或投影不对：\(b.encoded())")
        ex.selfTestSelect(format: "sql")
        expect(ex.requestBody()["format"].str == "json", "非关系库不应能选 SQL INSERT")
        ex.selfTestSelect(format: "ndjson")
        ex.selfTestScopeAll()
        b = ex.requestBody()
        expect(b["format"].str == "ndjson" && b["where"].isNull && b["projection"].isNull, "整张集合时不应带筛选：\(b.encoded())")
        // 切换格式时窗口高度跟着选项行增减（JSON → CSV 多出表头与「NULL 写成」两行）
        let fit = ExportDialog(server: server, conn: mongo, db: "shop", table: "orders", where_: #"{"a": 1}"#, orderBy: nil, sql: nil, model: "document")
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: fit.idealSize), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.contentViewController = fit
        win.setContentSize(fit.idealSize)
        let h0 = win.contentRect(forFrameRect: win.frame).height
        fit.selfTestSelect(format: "csv")
        let h1 = win.contentRect(forFrameRect: win.frame).height
        expect(h1 > h0 + 40 && abs(h1 - fit.idealSize.height) < 1, "切换格式后窗口高度没跟着变：\(h0) → \(h1)")
        win.contentViewController = nil
        let rel = ExportDialog(server: server, conn: mongo, db: "main", table: "t", where_: nil, orderBy: nil, sql: nil, model: "relational")
        rel.selfTestSelect(format: "ndjson")
        expect(rel.requestBody()["format"].str == "csv", "关系库不应能选 NDJSON、默认应为 csv")

        // 导入 JSON：不需要映射，mapping 为空
        let jd = ImportDialog(server: server, conn: mongo, db: "shop", table: "orders", catalog: "c1", model: "document", structure: info) {}
        jd.selfTestLoaded(file: "a.json", size: 10, preview: jsonPreview, step: 2)
        b = jd.requestBody()
        expect(b["mapping"].object?.isEmpty ?? false, "JSON 文件不应带映射：\(b["mapping"].encoded())")
        expect(b["catalog"].str == "c1" && b["import_id"].str == "selftest-json", "导入请求体缺 catalog 或 import_id")
        // 导入 CSV：目标 = 已有的顶层字段（不含 customer.name 这类嵌套字段）+ 表头里的新字段；按名称自动对应
        let cd = ImportDialog(server: server, conn: mongo, db: "shop", table: "orders", model: "document", structure: info) {}
        cd.selfTestLoaded(file: "a.csv", size: 10, preview: csvPreview, step: 2)
        let names = cd.selfTestTargets.map { $0.name }
        expect(names == ["_id", "order_no", "customer", "status", "total", "items", "created_at", "note", "customer_name", "paid_at", "Coupon Code"],
               "映射目标不对：\(names)")
        let m = cd.selfTestMapping
        expect(m["order_no"] == 0 && m["customer_name"] == 1 && m["status"] == 2 && m["total"] == 3 && m["note"] == 6 && m["_id"] == -1 && m["customer"] == -1,
               "自动对应不对：\(m.sorted { $0.key < $1.key })")
        b = cd.requestBody()
        expect(b["mapping"].object?.count == 7 && b["mapping"]["Coupon Code"].intValue == 5, "CSV 请求体的映射不对：\(b["mapping"].encoded())")

        if !errs.isEmpty { SelfTest.record("23-dataio-checks", ok: false, error: errs.joined(separator: "；")) }
    }
}

/// 自测用的构造数据（形状同 GET /tables/{name}、POST /import/preview、POST /import/run 的返回）
private enum Fixtures {
    static let collection = #"""
    {"kind": "collection", "name": "orders", "db": "shop", "key": ["_id"], "sampled": 1000,
     "fields": [
      {"name": "_id", "types": {"objectId": 1}, "count": 1000},
      {"name": "order_no", "types": {"string": 1}, "count": 1000},
      {"name": "customer", "types": {"object": 1}, "count": 1000},
      {"name": "customer.name", "types": {"string": 1}, "count": 1000},
      {"name": "status", "types": {"string": 1}, "count": 1000},
      {"name": "total", "types": {"decimal": 0.97, "double": 0.03}, "count": 1000},
      {"name": "items", "types": {"array": 1}, "count": 1000},
      {"name": "items.sku", "types": {"string": 1}, "count": 1000},
      {"name": "created_at", "types": {"date": 1}, "count": 1000},
      {"name": "note", "types": {"null": 0.4, "string": 0.6}, "count": 312}
     ],
     "indexes": []}
    """#

    static let jsonPreview = #"""
    {"import_id": "selftest-json", "format": "json", "sample": [],
     "fields": ["_id", "created_at", "customer", "items", "note", "order_no", "status", "total"],
     "docs": [
      {"_id": {"$oid": "6650f1c2a9b4e83d2c1f0a11"}, "created_at": {"$date": "2026-11-30T08:12:45.120Z"}, "customer": {"name": "林晓", "tier": "gold"},
       "items": [{"sku": "A-102", "qty": 2}, {"sku": "B-007", "qty": 1}], "order_no": "SO-20261130-0042", "status": "paid", "total": {"$numberDecimal": "259.90"}},
      {"_id": {"$oid": "6650f1c2a9b4e83d2c1f0a12"}, "created_at": {"$date": "2026-11-30T09:01:02.000Z"}, "customer": {"name": "周宁", "tier": "silver"},
       "items": [{"sku": "C-310", "qty": 1}], "note": "工作日送达", "order_no": "SO-20261130-0043", "status": "pending", "total": 128},
      {"_id": {"$oid": "6650f1c2a9b4e83d2c1f0a13"}, "created_at": {"$date": "2026-11-30T10:20:00.000Z"}, "customer": {"name": "Emma Clarke", "tier": "gold"},
       "items": [], "note": null, "order_no": "SO-20261130-0044", "status": "cancelled", "total": 0}
     ]}
    """#

    static let csvPreview = #"""
    {"import_id": "selftest-csv", "format": "csv",
     "sample": [
      ["order_no", "customer_name", "status", "total", "paid_at", "Coupon Code", "note"],
      ["SO-20261201-0001", "林晓", "paid", "259.90", "2026-12-01 08:12:45", "WINTER-15", ""],
      ["SO-20261201-0002", "周宁", "pending", "128.00", "", "", "工作日送达"],
      ["SO-20261201-0003", "Emma Clarke", "paid", "1999.00", "2026-12-01 10:20:00", "", "gift wrap, leave at the front desk"],
      ["SO-20261201-0004", "陈思远", "shipped", "56.50", "2026-12-01 11:02:13", "NEW-5", ""]
     ]}
    """#

    static let xlsxPreview = #"""
    {"import_id": "selftest-xlsx", "format": "xlsx", "sheets": ["订单", "退款", "汇总"],
     "sample": [
      ["订单号", "客户", "状态", "金额"],
      ["SO-20261101-0001", "林晓", "paid", "259.9"],
      ["SO-20261101-0002", "周宁", "refunded", "128"]
     ]}
    """#

    static let sqlitePreview = #"""
    {"import_id": "selftest-sqlite", "format": "csv",
     "sample": [
      ["ID", "Customer ID", "status", "ordered_at", "total", "remark"],
      ["1001", "3", "paid", "2026-12-01 08:12:45", "259.90", ""],
      ["1002", "7", "pending", "2026-12-01 09:01:02", "128.00", "加急"]
     ]}
    """#

    static let result = #"""
    {"inserted": 1198, "failed": 2, "duration_ms": 842,
     "errors": ["E11000 duplicate key error collection: shop.orders index: _id_ dup key: { _id: ObjectId('6650f1c2a9b4e83d2c1f0a11') }",
                "Document failed validation: status must be one of pending, paid, shipped, cancelled (order_no SO-20261130-0518)"]}
    """#
}
