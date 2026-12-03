import AppKit

/// MongoDB 的专属界面（docs/drivers/mongodb.md §7.3，同网页版 drivers/mongodb/ui.ts）：
/// - 结构页（MongoStructureTab）：字段类型分布、索引、校验规则与级别、集合选项，改完预览命令再执行；
/// - 表格与控制台结果的行菜单：编辑（只读时查看）整篇文档、复制为新文档（MongoDocEditor）；
/// - 集合节点的菜单：用 JSON 新增文档；
/// - 通用管理动作的参数：新建库要同时给第一个集合、新建集合可带选项、新建索引的键按 JSON 原文传（复合索引的键顺序有意义）。
enum MongoUI {
    static func register() {
        DriverUIRegistry.register("mongodb", DriverUI(
            structure: { MongoStructureTab(tab: $0) },
            menu: nodeMenu,
            rowMenu: rowMenu,
            actionFields: actionFields,
            browseTemplate: { table, filter in
                let f = filter.trimmingCharacters(in: .whitespacesAndNewlines)
                return collRef(table) + ".find(" + (f.isEmpty ? "{}" : f) + ")"
            }
        ))
    }

    /// shell 里库方法的名字（集合与它们重名时不能写成 db.<集合>，同网页版 drivers/mongodb/lang.ts 的 DB_METHODS）
    static let dbMethods: Set<String> = [
        "getCollection", "getSiblingDB", "getCollectionNames", "getCollectionInfos", "stats", "getName", "version",
        "serverStatus", "hostInfo", "serverBuildInfo", "serverCmdLineOpts", "hello", "currentOp", "getProfilingStatus", "getLogComponents",
        "aggregate", "getUsers", "getUser", "getRoles", "getRole", "createCollection", "createView", "dropDatabase", "createUser", "updateUser",
        "changeUserPassword", "grantRolesToUser", "revokeRolesFromUser", "dropUser", "createRole", "updateRole", "grantPrivilegesToRole",
        "revokePrivilegesFromRole", "grantRolesToRole", "revokeRolesFromRole", "dropRole", "killOp", "setProfilingLevel", "fsyncLock",
        "fsyncUnlock", "runCommand", "adminCommand",
    ]

    /// 集合在 shell 里的写法：合法标识符且不与库方法重名时用 db.<集合>，否则 db.getCollection("…")
    static func collRef(_ name: String) -> String {
        let ident = name.range(of: "^[A-Za-z_$][A-Za-z0-9_$]*$", options: .regularExpression) != nil
        return ident && !dbMethods.contains(name) ? "db." + name : "db.getCollection(" + JSON(name).encoded() + ")"
    }

    /// 表格与控制台结果的行菜单：文档结果（有 _id 列、来自某个集合）才有
    static func rowMenu(_ ctx: RowContext) -> [NSMenuItem] {
        guard !ctx.table.isEmpty, let id = ctx.row["_id"], !id["$none"].boolValue else { return [] }
        let key: JSON = ["_id": id]
        let open: (MongoDocEditor.Mode) -> Void = { mode in
            MongoDocEditor.open(server: ctx.server, conn: ctx.conn, db: ctx.db, table: ctx.table, catalog: ctx.catalog, mode: mode, docKey: key,
                                window: ctx.window) { ctx.reload() }
        }
        var items = [menuItem(tr(ctx.editable ? "mongodb.doc.edit" : "mongodb.doc.view"), icon: "code") { open(ctx.editable ? .edit : .view) }]
        if ctx.editable { items.append(menuItem(tr("mongodb.doc.copy"), icon: "duplicate") { open(.copy) }) }
        return items
    }

    /// 集合节点的菜单：用 JSON 新增文档（可写连接上的普通集合）
    static func nodeMenu(_ ctx: NodeContext) -> [NSMenuItem] {
        let n = ctx.node
        guard ctx.canWrite, n["kind"].str == "collection", !n["system"].boolValue, !n["ref"]["table"].str.isEmpty else { return [] }
        return [menuItem(tr("mongodb.doc.insert"), icon: "new-page") {
            MongoDocEditor.open(server: ctx.server, conn: ctx.conn, db: ctx.db, table: n["ref"]["table"].str, catalog: ctx.catalog, mode: .insert,
                                window: ctx.window) { ctx.refresh() }
        }]
    }

    /// 通用管理动作对话框的参数（与服务端 PlanAction 的约定一致，docs/drivers/mongodb.md §8）
    static func actionFields(_ action: String, _ node: JSON) -> [JSON]? {
        switch action {
        case "create_database":
            return [["key": "name", "type": "text", "required": true],
                    ["key": "collection", "type": "text", "required": true, "label": "mongodb.act.collection"]]
        case "new_collection":
            return [["key": "name", "type": "text", "required": true],
                    ["key": "options", "type": "json", "raw": true, "label": "mongodb.act.options", "placeholder": "{\"capped\": true, \"size\": 1048576}"]]
        case "new_index":
            return [["key": "body", "type": "json", "raw": true, "required": true, "label": "mongodb.act.indexKeys", "placeholder": "{\"age\": 1}"],
                    ["key": "name", "type": "text", "label": "mongodb.act.indexName"]]
        default:
            return nil
        }
    }

    /// 单元格的显示文本（同网页版 displayText：ObjectId("…")、Date("…")，数值只写数字，MinKey()）
    static func cellText(_ v: JSON) -> String {
        if case .object(let o) = v, let t = o["$ext"]?.string {
            let s = o["v"]?.str ?? ""
            if t == "MinKey" || t == "MaxKey" { return t + "()" }
            if ["Int32", "Int64", "Double", "Decimal128"].contains(t) { return s }
            return t + "(" + JSON(s).encoded() + ")"
        }
        return CellText.display(v, nullText: "NULL").0
    }

    // MARK: - 自测

    /// 自测：用构造的数据离屏画出专属界面（示例库是 SQLite，没有真的 mongodb 连接，不发与 mongodb 有关的请求）
    static func selfTest(_ content: NSView, server: String, ws: String) async {
        let conn = Conn(["id": "selftest-mongo", "workspace_id": JSON(ws), "name": "订单库", "driver": "mongodb", "access": "manage", "env": "dev"])
        let readConn = Conn(["id": "selftest-mongo-ro", "workspace_id": JSON(ws), "name": "订单库（只读）", "driver": "mongodb", "access": "read", "env": "prod"])
        checks(server: server, ws: ws, conn: conn)

        // 整篇文档：编辑、新增（带语法错误）、复制为新文档（带将执行的命令）、查看（深色）
        let key: JSON = ["_id": ["$ext": "ObjectId", "v": "6650f1c2a9b4e83d2c1f0a11"]]
        let doc = sampleDoc()
        let size = MongoDocEditor.size
        await SelfTest.sheetSnapshot(MongoDocEditor(server: server, conn: conn, db: "shop", table: "orders", mode: .edit, docKey: key, preset: doc) {},
                                     size: size, name: "21-mongo-doc-edit", wait: 1200)
        let ins = MongoDocEditor(server: server, conn: conn, db: "shop", table: "orders", mode: .insert) {}
        await shot(ins, size: size, name: "21-mongo-doc-insert") {
            ins.text = ("{\n  \"order_no\": \"SO-20261201-0007\",\n  \"customer\": {\"name\": \"周宁\", \"tier\": \"silver\"},\n  \"status\": \"pending\"\n"
                        + "  \"total\": {\"$numberDecimal\": \"128.00\"},\n  \"items\": []\n}")
            _ = ins.change()
        }
        let cp = MongoDocEditor(server: server, conn: conn, db: "shop", table: "orders", mode: .copy, docKey: key, preset: doc) {}
        await shot(cp, size: size, name: "21-mongo-doc-copy") {
            cp.showPreview(["db.getCollection(\"orders\").insertOne({\"order_no\": \"SO-20261130-0042\", \"customer\": {\"name\": \"林晓\", \"tier\": \"gold\"}, "
                            + "\"status\": \"paid\", \"total\": NumberDecimal(\"259.90\"), \"items\": [ … ], \"created_at\": ISODate(\"2026-11-30T08:12:45.120Z\")})"])
        }
        await shot(MongoDocEditor(server: server, conn: readConn, db: "shop", table: "orders", mode: .view, docKey: key, preset: doc) {},
                   size: size, name: "21-mongo-doc-view-dark", dark: true)

        // 结构页：字段、索引（加一行未执行的新索引）、校验规则、集合选项；只读连接的集合选项（深色）
        let info = sampleInfo()
        func tab(_ c: Conn, _ section: String) -> MongoStructureTab {
            let t = WorkspaceTab(id: "selftest-mongo-" + section, kind: "structure", title: "orders · " + tr("explorer.act.design"), server: server, workspace: ws,
                                 connectionId: c.id, key: nil, params: ["database": "shop", "name": "orders", "table": "orders", "section": JSON(section)])
            return MongoStructureTab(tab: t, conn: c, info: info)
        }
        let stSize = NSSize(width: 1180, height: 620)
        await SelfTest.sheetSnapshot(tab(conn, "design"), size: stSize, name: "21-mongo-st-fields", wait: 800)
        let ix = tab(conn, "indexes")
        await shot(ix, size: stSize, name: "21-mongo-st-indexes") { ix.selfTestAddIndex("{\"status\": 1, \"created_at\": -1}") }
        await SelfTest.sheetSnapshot(tab(conn, "validator"), size: stSize, name: "21-mongo-st-validator", wait: 1200)
        await SelfTest.sheetSnapshot(tab(conn, "settings"), size: stSize, name: "21-mongo-st-options", wait: 1200)
        let bad = tab(conn, "validator")
        await shot(bad, size: stSize, name: "21-mongo-st-validator-error") {
            bad.setValidator("{\n  \"$jsonSchema\": {\"bsonType\": \"object\",, \"required\": [\"customer\"]}\n}")
            bad.selfTestPreview()
        }
        await shot(tab(readConn, "indexes"), size: stSize, name: "21-mongo-st-readonly-dark", dark: true)
        await shot(tab(readConn, "settings"), size: stSize, name: "21-mongo-st-options-readonly")

        // 对象树动作的参数：新建集合（可带选项）、新建库（带第一个集合）、新建索引（键按 JSON 原文）
        let dbNode: JSON = ["key": "shop", "path": ["shop"], "kind": "database", "name": "shop", "ref": ["db": "shop"]]
        let collNode: JSON = ["key": "shop/collections/orders", "path": ["shop", "collections", "orders"], "kind": "collection", "name": "orders",
                              "ref": ["db": "shop", "table": "orders"]]
        let actSize = NSSize(width: 580, height: 440)
        await SelfTest.sheetSnapshot(NavActionSheet(server: server, conn: conn, node: dbNode, action: "new_collection") {}, size: actSize, name: "21-mongo-act-new-collection", wait: 500)
        await SelfTest.sheetSnapshot(NavActionSheet(server: server, conn: conn, node: dbNode, action: "create_database") {}, size: actSize, name: "21-mongo-act-create-database", wait: 500)
        await SelfTest.sheetSnapshot(NavActionSheet(server: server, conn: conn, node: collNode, action: "new_index") {}, size: actSize, name: "21-mongo-act-new-index", wait: 500)
    }

    /// 放进从不上屏的窗口取图（同 SelfTest.sheetSnapshot），可在放进窗口之后先改状态，可取深色
    private static func shot(_ vc: NSViewController, size: NSSize, name: String, dark: Bool = false, wait ms: UInt64 = 1200,
                             setup: (() -> Void)? = nil) async {
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        win.contentViewController = vc
        win.setContentSize(size)
        await SelfTest.settle(300)
        setup?()
        await SelfTest.settle(ms)
        if let v = win.contentView { _ = SelfTest.snapshot(v, name, dark: dark) }
        win.contentViewController = nil
    }

    /// 纯逻辑的检查（保序 JSON、菜单、动作参数）：只在不对时记一页失败
    private static func checks(server: String, ws: String, conn: Conn) {
        var errs: [String] = []
        func expect(_ ok: Bool, _ what: String) { if !ok { errs.append(what) } }

        // 保序 JSON：像整数的字段名不挪位置、数字原文不变、紧凑打印与原文一致
        let compact = "{\"b\":1,\"2023\":{\"n\":{\"$numberLong\":\"9007199254740993\"}},\"a\":1.5,\"f\":1.0,\"e\":1E+2,\"s\":\"x\\\"y\\u00e9\",\"t\":[1,2,3],\"o\":{}}"
        if let n = try? MongoJSONText.parse(compact) {
            expect(MongoJSONText.print(n, indent: "") == compact, "紧凑打印与原文不一致")
            expect(MongoJSONText.print(n).contains("\"t\": [1, 2, 3]"), "短的标量数组应写在一行")
            if case .object(let e) = n { expect(e.map { $0.key } == ["b", "2023", "a", "f", "e", "s", "t", "o"], "字段顺序变了") }
        } else { errs.append("合法的 JSON 解析失败") }
        do {
            _ = try MongoJSONText.parse("{\n  \"a\": 1\n  \"b\": 2\n}")
            errs.append("缺逗号没有报错")
        } catch let e as MongoJSONText.SyntaxError {
            expect(e.line == 3 && e.col == 3, "缺逗号的位置应为第 3 行第 3 列，实际 \(e.line):\(e.col)")
        } catch { errs.append("报错类型不对") }
        for bad in ["{\"a\": 01}", "{\"a\": 1.}", "{\"a\": .5}", "{'a': 1}", "{\"a\": 1,}", "[1 2]", "{\"a\": \"\u{1}\"}", "{\"a\": tru}", "{} x", ""] {
            expect((try? MongoJSONText.parse(bad)) == nil, "不合法的 JSON 被接受：\(bad)")
        }
        if let j = try? JSON.parse("{\"_id\":{\"$oid\":\"6650f1c2a9b4e83d2c1f0a11\"},\"n\":-12,\"d\":0.1,\"z\":{\"$numberDouble\":\"2.0\"}}") {
            expect(MongoJSONText.print(MongoJSONText.node(j), indent: "") == j.encoded(), "服务端文档转回文本不一致")
        }

        // 行菜单：有 _id、来自集合才有；只读时只有「查看」
        func row(_ editable: Bool, table: String = "orders", id: JSON = ["$ext": "ObjectId", "v": "6650f1c2a9b4e83d2c1f0a11"]) -> RowContext {
            RowContext(server: server, ws: ws, conn: conn, db: "shop", table: table, catalog: "", row: ["_id": id, "status": "paid"], keyCols: ["_id"],
                       editable: editable, window: nil) {}
        }
        expect(rowMenu(row(true)).map(\.title) == [tr("mongodb.doc.edit"), tr("mongodb.doc.copy")], "可编辑行的菜单不对")
        expect(rowMenu(row(false)).map(\.title) == [tr("mongodb.doc.view")], "只读行的菜单不对")
        expect(rowMenu(row(true, table: "")).isEmpty, "没有来源集合时不应有行菜单")
        expect(rowMenu(row(true, id: ["$none": true])).isEmpty, "没有 _id 时不应有行菜单")

        // 集合节点菜单：可写连接上的普通集合才有
        func node(_ kind: String, system: Bool = false, c: Conn = conn) -> NodeContext {
            NodeContext(server: server, ws: ws, conn: c, node: ["kind": JSON(kind), "name": "orders", "system": JSON(system), "ref": ["db": "shop", "table": "orders"]],
                        window: nil) {}
        }
        expect(nodeMenu(node("collection")).count == 1, "集合节点应有「用 JSON 新增文档」")
        expect(nodeMenu(node("view")).isEmpty && nodeMenu(node("collection", system: true)).isEmpty, "视图与系统集合不应有新增文档")
        expect(nodeMenu(node("collection", c: Conn(["id": "r", "driver": "mongodb", "access": "read"]))).isEmpty, "只读连接不应有新增文档")

        // 结构页的 spec：没改时为空；原样回填的索引定义与 CollectionInfo 一致（键的顺序、TTL、部分索引、隐藏与其他选项）；
        // 只改一个索引时只有 indexes；改校验规则时带上级别与动作
        let info = sampleInfo()
        let t = WorkspaceTab(id: "selftest-mongo-check", kind: "structure", title: "orders", server: server, workspace: ws, connectionId: conn.id, key: nil,
                             params: ["database": "shop", "name": "orders", "table": "orders"])
        let st = MongoStructureTab(tab: t, conn: conn, info: info)
        _ = st.view
        expect((try? st.spec())?.object?.isEmpty == true, "没有改动时 spec 应为空")
        expect(st.indexRow(named: "customer_created")?.keys == "{\"customer.name\": 1, \"created_at\": -1}", "复合索引的键顺序变了")
        if let list = try? st.indexSpec() {
            let want = info["indexes"].arrayValue.filter { $0["name"].str != "_id_" }
            expect(list.count == want.count, "回填的索引数不对")
            for (a, b) in zip(list, want) {
                let name = b["name"].str
                var opts = b["options"].object ?? JSONObject()
                let hidden = opts["hidden"]?.boolValue ?? false
                opts["hidden"] = nil
                expect(a["name"].str == name && a["keys"].encoded() == b["keys"].encoded() && a["unique"] == b["unique"] && a["sparse"] == b["sparse"]
                       && a["ttl"].encoded() == b["ttl"].encoded() && a["partial"].encoded() == b["partial"].encoded() && a["hidden"].boolValue == hidden
                       && a["options"].encoded() == (opts.isEmpty ? JSON.null : JSON.object(opts)).encoded(), "索引 \(name) 回填后与原定义不一致")
            }
        } else { errs.append("原样回填的索引生成 spec 失败") }
        st.setIndexHidden("customer_created", true)
        let sp = (try? st.spec()) ?? .null
        expect(sp.keys == ["indexes"] && sp["indexes"].arrayValue.first { $0["name"].str == "customer_created" }?["hidden"].boolValue == true, "只改索引时 spec 只应有 indexes")
        st.setIndexHidden("customer_created", false)
        expect((try? st.spec())?.object?.isEmpty == true, "改回去之后 spec 应为空")
        st.setValidator("{\"$jsonSchema\": {\"bsonType\": \"object\", \"required\": [\"order_no\"]}}")
        expect(((try? st.spec()) ?? .null).keys == ["validator", "validation_level", "validation_action"], "改校验规则时应带上级别与动作")

        // 动作参数
        expect(actionFields("create_database", .null)?.map { $0["key"].str } == ["name", "collection"], "新建库的参数不对")
        expect(actionFields("new_index", .null)?.first?["raw"].boolValue == true, "索引键应按原文传")
        expect(actionFields("new_collection", .null)?.last?["raw"].boolValue == true, "集合选项应按原文传")
        expect(actionFields("rename", .null) == nil, "其他动作应走通用字段")

        if !errs.isEmpty { SelfTest.record("21-mongo-checks", ok: false, error: errs.joined(separator: "；")) }
    }

    /// 一篇订单文档（/data/cell 的返回值：{"$json": 文档}）
    private static func sampleDoc() -> JSON {
        (try? JSON.parse("""
        {"$json": {"_id": {"$oid": "6650f1c2a9b4e83d2c1f0a11"}, "order_no": "SO-20261130-0042",
          "customer": {"name": "林晓", "tier": "gold", "city": "杭州"}, "status": "paid", "total": {"$numberDecimal": "259.90"},
          "items": [{"sku": "A-102", "name": "手冲咖啡壶", "qty": 2, "price": {"$numberDecimal": "89.90"}},
                    {"sku": "B-7", "name": "滤纸 100 张", "qty": 1, "price": {"$numberDecimal": "80.10"}}],
          "tags": ["gift", "express"], "points": {"$numberLong": "12800"}, "rating": 4.5, "weight": {"$numberDouble": "2.0"},
          "created_at": {"$date": "2026-11-30T08:12:45.120Z"}, "paid": true, "note": null}}
        """)) ?? .null
    }

    /// 一个订单集合的结构（GET /databases/{db}/tables/{集合} 的 CollectionInfo）
    private static func sampleInfo() -> JSON {
        (try? JSON.parse("""
        {"kind": "collection", "name": "orders", "db": "shop", "key": ["_id"], "sampled": 1000,
         "fields": [
          {"name": "_id", "types": {"objectId": 1}, "count": 1000, "sample": {"$ext": "ObjectId", "v": "6650f1c2a9b4e83d2c1f0a11"}},
          {"name": "order_no", "types": {"string": 1}, "count": 1000, "sample": "SO-20261130-0042"},
          {"name": "customer", "types": {"object": 1}, "count": 1000, "sample": {"$json": {"name": "林晓", "tier": "gold", "city": "杭州"}}},
          {"name": "customer.name", "types": {"string": 1}, "count": 1000, "sample": "林晓"},
          {"name": "customer.tier", "types": {"string": 0.92, "null": 0.08}, "count": 1000, "sample": "gold"},
          {"name": "status", "types": {"string": 1}, "count": 1000, "sample": "paid"},
          {"name": "total", "types": {"decimal": 0.97, "double": 0.03}, "count": 1000, "sample": {"$ext": "Decimal128", "v": "259.90"}},
          {"name": "items", "types": {"array": 1}, "count": 1000, "sample": {"$json": [{"sku": "A-102", "qty": 2}]}},
          {"name": "items.sku", "types": {"string": 1}, "count": 1000, "sample": "A-102"},
          {"name": "items.qty", "types": {"int": 1}, "count": 1000, "sample": {"$ext": "Int32", "v": "2"}},
          {"name": "points", "types": {"long": 0.81, "int": 0.19}, "count": 1000, "sample": {"$ext": "Int64", "v": "12800"}},
          {"name": "created_at", "types": {"date": 1}, "count": 1000, "sample": {"$ext": "Date", "v": "2026-11-30T08:12:45.120Z"}},
          {"name": "paid", "types": {"bool": 1}, "count": 1000, "sample": {"$json": true}},
          {"name": "coupon", "types": {"string": 1}, "count": 184, "sample": "WINTER-15"},
          {"name": "note", "types": {"string": 0.6, "null": 0.4}, "count": 312, "sample": "工作日送达"}
         ],
         "indexes": [
          {"name": "_id_", "keys": {"_id": 1}, "unique": false, "sparse": false, "ttl": null, "partial": null},
          {"name": "customer_created", "keys": {"customer.name": 1, "created_at": -1}, "unique": false, "sparse": false, "ttl": null, "partial": null},
          {"name": "status_open", "keys": {"status": 1}, "unique": false, "sparse": false, "ttl": null, "partial": {"status": {"$in": ["pending", "paid"]}}},
          {"name": "created_ttl", "keys": {"created_at": 1}, "unique": false, "sparse": false, "ttl": 7776000, "partial": null},
          {"name": "coupon_u", "keys": {"coupon": 1}, "unique": true, "sparse": true, "ttl": null, "partial": null},
          {"name": "note_text", "keys": {"note": "text"}, "unique": false, "sparse": false, "ttl": null, "partial": null,
           "options": {"default_language": "none", "weights": {"note": 1}}},
          {"name": "items_sku_zh", "keys": {"items.sku": 1}, "unique": false, "sparse": false, "ttl": null, "partial": null,
           "options": {"collation": {"locale": "zh", "strength": 2}, "hidden": true}}
         ],
         "validator": {"$jsonSchema": {"bsonType": "object", "required": ["order_no", "customer", "status"],
           "properties": {"status": {"enum": ["pending", "paid", "shipped", "cancelled"]}, "total": {"bsonType": ["decimal", "double"], "minimum": 0}}}},
         "settings": {"validationLevel": "moderate", "validationAction": "error", "collation": {"locale": "zh", "strength": 2},
           "changeStreamPreAndPostImages": {"enabled": true}},
         "stats": {"count": 128406, "size": 58720256, "storage_size": 21233664, "index_size": 6291456}}
        """)) ?? .null
    }
}
