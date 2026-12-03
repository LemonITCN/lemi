import AppKit

/// Redis 的专属界面（同网页版 drivers/redis/index.ts，docs/drivers/redis.md §15）：
/// 表格标签换成键视图；对象树的库节点显示为 db0，新建键、按模式删除、清空库用专用对话框；监控的大键分析与慢日志用专用面板。
enum RedisUI {
    static func register() {
        DriverUIRegistry.register("redis", DriverUI(
            actions: [
                // 新建键后直接打开它的键视图
                "new_key": { ctx in
                    RedisNewKeySheet(server: ctx.server, conn: ctx.conn, node: ctx.node) { db, key in
                        ctx.refresh()
                        Open.table(ctx.server, ctx.ws, ctx.conn, db: db, table: key)
                    }.present(on: ctx.window, size: NSSize(width: 640, height: 500))
                },
                "delete_keys": { ctx in
                    RedisDeleteKeysSheet(server: ctx.server, conn: ctx.conn, node: ctx.node) { ctx.refresh() }
                        .present(on: ctx.window, size: NSSize(width: 620, height: 440))
                },
                "flush": { ctx in
                    RedisFlushSheet(server: ctx.server, conn: ctx.conn, node: ctx.node) { ctx.refresh() }
                        .present(on: ctx.window, size: NSSize(width: 560, height: 340))
                },
            ],
            label: { n in n["kind"].str == "database" ? RedisKit.dbLabel(n["name"].str) : nil },
            dataView: { RedisKeyTab(tab: $0) },
            monitorPanels: [
                "bigkeys": { RedisBigKeysPanel(ctx: $0) },
                "slow": { RedisSlowLogPanel(ctx: $0) },
            ]
        ))
    }

    // MARK: - 自测

    /// 自测：用构造的数据离屏画出专属界面（示例库是 SQLite，没有真的 Redis 连接，不发请求）
    static func selfTest(_ content: NSView, server: String, ws: String) async {
        // 纯逻辑的核对：全部通过时不出页，有不符时记一页失败（写进 report.json）
        let bad = logicChecks()
        if !bad.isEmpty { SelfTest.record("20-redis-logic", ok: false, error: bad.joined(separator: "；")) }

        let conn = Conn(["id": "selftest-redis", "name": "Redis 7", "driver": "redis", "access": "manage", "workspace_id": JSON(ws), "env": "dev"])
        let keySize = NSSize(width: 1180, height: 680)
        func keyTab(_ key: String, _ params: JSON = [:]) -> RedisKeyTab {
            var p: JSON = ["database": "0", "table": JSON(key)]
            for (k, v) in params.object?.pairs ?? [] { p[k] = v }
            let t = WorkspaceTab(id: "selftest-redis-" + key, kind: "table", title: key, server: server, workspace: ws, connectionId: conn.id, key: nil, params: p)
            return RedisKeyTab.preview(tab: t, conn: conn)
        }
        func cols(_ list: [(String, String)], _ key: String) -> JSON {
            .array(list.map { ["name": JSON($0.0), "type": "", "kind": JSON($0.1), "origin": JSON($0.0), "table": JSON(key), "db": "0"] })
        }
        func result(_ key: String, _ c: [(String, String)], _ rows: [[JSON]], keyCols: [String], hasMore: Bool = false, ms: Int = 1) -> JSON {
            ["kind": "rows", "columns": cols(c, key), "rows": .array(rows.map { .array($0) }), "has_more": JSON(hasMore), "duration_ms": JSON(ms),
             "editable": ["ok": true, "db": "0", "table": JSON(key), "key": JSON(keyCols)]]
        }

        // 字符串：JSON 文本（按 JSON 着色）
        let cfg = """
        {
          "service": "checkout",
          "version": "2.14.0",
          "features": {
            "newPricing": true,
            "giftCards": false,
            "maxCartItems": 200
          },
          "regions": ["cn-east-1", "cn-north-2", "ap-southeast-1"],
          "rateLimit": { "perMinute": 1200, "burst": 300 },
          "updatedAt": "2026-12-02T08:30:00Z",
          "owner": "platform-team"
        }
        """
        let s1 = keyTab("config:checkout")
        s1.show(result: result("config:checkout", [("value", "text")], [[JSON(cfg)]], keyCols: []),
                info: ["type": "string", "ttl": 86_400, "encoding": "raw", "memory": 456, "length": JSON(cfg.utf8.count)])
        await SelfTest.sheetSnapshot(s1, size: keySize, name: "20-redis-key-string", wait: 900)

        // 字符串：PNG 图片（二进制值按图片预览）
        let png = samplePNG()
        let s2 = keyTab("avatar:1001")
        s2.show(result: result("avatar:1001", [("value", "text")], [[["$bin": JSON(png.base64EncodedString()), "len": JSON(png.count)]]], keyCols: []),
                info: ["type": "string", "ttl": -1, "encoding": "raw", "memory": JSON(png.count + 56), "length": JSON(png.count)])
        await SelfTest.sheetSnapshot(s2, size: keySize, name: "20-redis-key-string-image", wait: 700)

        // 哈希：改了一个值、加了一行
        let bin = Data([0x9F, 0x3C, 0xE1, 0x00, 0x7A, 0xFF, 0x10, 0x42, 0xC8, 0x5D, 0x01, 0xEE, 0x77, 0x2B, 0x90, 0x03, 0xAB, 0x44])
        let hashRows: [[JSON]] = [
            ["name", "张伟"], ["email", "zhang.wei@example.com"], ["age", "34"], ["city", "上海"], ["plan", "pro"],
            ["tags", "[\"vip\",\"beta\",\"early-adopter\"]"], ["bio", "全栈工程师，关注数据库与开发者工具。\n业余时间写技术博客。"],
            ["last_login", "2026-12-02T21:14:09+08:00"], ["avatar_hash", ["$bin": JSON(bin.base64EncodedString()), "len": JSON(bin.count)]],
            ["login_count", "1287"], ["locale", "zh-CN"], ["referral_code", "LEMI-7Q2X"],
        ]
        let h = keyTab("user:1001")
        h.show(result: result("user:1001", [("field", "text"), ("value", "text")], hashRows.map { $0 }, keyCols: ["field"], ms: 2),
               info: ["type": "hash", "ttl": -1, "encoding": "listpack", "memory": 744, "length": JSON(hashRows.count)])
        let g = h.grid
        g.model.set(4, 1, "enterprise")
        let nr = g.addRow()
        if nr >= 0 {
            g.model.set(nr, 0, "referrer")
            g.model.set(nr, 1, "newsletter-2026-11")
        }
        g.onChanged?(g.model.changeCount)
        g.canvas.needsDisplay = true
        await SelfTest.sheetSnapshot(h, size: keySize, name: "20-redis-key-hash", wait: 700)

        // 有序集合：按分数从高到低、还有下一页
        var zrows: [[JSON]] = []
        let names = ["neon_fox", "kai.w", "luna_42", "orbit", "mira", "zed", "pixel_cat", "atlas", "nova", "rook", "juniper", "sable", "echo", "vega", "quill",
                     "bramble", "cinder", "dune", "ember", "fable", "glint", "haze"]
        for (i, n) in names.enumerated() { zrows.append([JSON("player:" + n), JSON(JSON.formatNumber(98_760 - Double(i * i) * 37.5 - Double(i) * 113))]) }
        let z = keyTab("leaderboard:2026-12", ["sortDir": "desc"])
        z.show(result: result("leaderboard:2026-12", [("member", "text"), ("score", "float")], zrows, keyCols: ["member"], hasMore: true, ms: 3),
               info: ["type": "zset", "ttl": 604_800, "encoding": "skiplist", "memory": 6_420_112, "length": 52_310])
        await SelfTest.sheetSnapshot(z, size: keySize, name: "20-redis-key-zset", wait: 700)

        // Stream：条目 + 消费组侧栏（展开 billing）
        var srows: [[JSON]] = []
        let events = ["created", "paid", "packed", "shipped", "delivered"]
        for i in 0..<16 {
            let id = "17646600\(String(format: "%05d", i * 731))-\(i % 3)"
            var f = JSONObject()
            f["order_id"] = JSON("A-\(10_021 + i / 2)")
            f["event"] = JSON(events[i % events.count])
            f["amount"] = JSON(String(format: "%.2f", 129.0 + Double(i) * 17.5))
            f["currency"] = "CNY"
            if i % 4 == 1 { f["channel"] = "app" }
            srows.append([JSON(id), ["$json": .object(f)]])
        }
        let groups: JSON = [
            ["name": "billing", "consumers": 2, "pending": 3, "last_delivered_id": "1764660010965-0", "entries_read": 20_478, "lag": 3,
             "consumer_list": [["name": "billing-worker-1", "pending": 2, "idle_ms": 1200, "inactive_ms": 1200], ["name": "billing-worker-2", "pending": 1, "idle_ms": 64_000, "inactive_ms": 64_000]]],
            ["name": "analytics", "consumers": 1, "pending": 0, "last_delivered_id": "1764660010965-0", "entries_read": 20_481, "lag": 0,
             "consumer_list": [["name": "etl", "pending": 0, "idle_ms": 380, "inactive_ms": 380]]],
            ["name": "notifications", "consumers": 0, "pending": 0, "last_delivered_id": "0-0", "entries_read": .null, "lag": .null, "consumer_list": []],
        ]
        let st = keyTab("orders:events")
        st.show(result: result("orders:events", [("id", "string"), ("fields", "json")], srows, keyCols: ["id"], hasMore: true, ms: 2),
                info: ["type": "stream", "ttl": -1, "encoding": "stream", "memory": 1_804_211, "length": 20_481,
                       "extra": ["first_id": "1764660000000-0", "last_id": "1764660010965-0", "groups": groups]])
        st.groupsView.expand("billing")
        await SelfTest.sheetSnapshot(st, size: keySize, name: "20-redis-key-stream", wait: 700)

        // 列表：插入首尾
        let lrows: [[JSON]] = (0..<14).map { i in [JSON(String(i)), JSON("{\"to\":\"user\(2000 + i)@example.com\",\"template\":\"\(["welcome", "reset-password", "invoice"][i % 3])\"}")] }
        let l = keyTab("queue:emails")
        l.show(result: result("queue:emails", [("index", "int"), ("value", "text")], lrows, keyCols: ["index"], hasMore: false, ms: 1),
               info: ["type": "list", "ttl": -1, "encoding": "quicklist", "memory": 2_312, "length": 14])
        await SelfTest.sheetSnapshot(l, size: keySize, name: "20-redis-key-list", wait: 600)

        // ReJSON：树编辑
        let doc: JSON = [
            "id": 42, "name": "Lemi Pro 年度订阅", "price": 299.0, "currency": "CNY", "active": true, "tags": ["database", "ai", "desktop"],
            "stock": ["warehouse": "SH-01", "available": 1200, "reserved": 35],
            "variants": [["sku": "LP-Y-1", "seats": 1], ["sku": "LP-Y-5", "seats": 5]],
            "discontinued": .null,
        ]
        let j = keyTab("doc:product:42")
        j.show(result: result("doc:product:42", [("json", "json")], [[["$json": doc]]], keyCols: []),
               info: ["type": "ReJSON-RL", "ttl": -1, "encoding": "", "memory": 1_820, "length": JSON(doc.encoded().utf8.count), "extra": ["json_type": "object"]])
        await SelfTest.sheetSnapshot(j, size: keySize, name: "20-redis-key-json", wait: 700)

        // 深色：哈希
        let hd = keyTab("user:1001")
        hd.show(result: result("user:1001", [("field", "text"), ("value", "text")], hashRows, keyCols: ["field"], ms: 2),
                info: ["type": "hash", "ttl": 3_600, "encoding": "listpack", "memory": 744, "length": JSON(hashRows.count)])
        await snapshot(hd, size: keySize, name: "20-redis-key-hash-dark", wait: 800, dark: true)

        // 新建键：表单与预览
        let dbNode: JSON = ["key": "0", "path": ["0"], "kind": "database", "name": "0", "ref": ["db": "0", "type": "database"]]
        let nk = RedisNewKeySheet(server: server, conn: conn, node: dbNode) { _, _ in }
        nk.fill(name: "user:1002", type: "hash", pairs: [("name", "李娜"), ("email", "li.na@example.com"), ("plan", "pro")], ttl: "86400")
        await SelfTest.sheetSnapshot(nk, size: NSSize(width: 640, height: 500), name: "20-redis-new-key", wait: 500)
        let nk2 = RedisNewKeySheet(server: server, conn: conn, node: dbNode) { _, _ in }
        nk2.fill(name: "user:1002", type: "hash", pairs: [("name", "李娜")])
        nk2.showPlan(["statements": ["HSET user:1002 name 李娜 email li.na@example.com plan pro", "EXPIRE user:1002 86400"], "atomic": true, "warnings": []])
        await SelfTest.sheetSnapshot(nk2, size: NSSize(width: 640, height: 360), name: "20-redis-new-key-preview", wait: 600)

        // 按模式删除：统计后输入数量
        let folder: JSON = ["key": "0/session:", "path": ["0", "session:"], "kind": "folder", "name": "session", "ref": ["db": "0", "table": "session:*", "type": "folder"]]
        let dk = RedisDeleteKeysSheet(server: server, conn: conn, node: folder) {}
        dk.showPlan(["statements": ["SCAN 0 MATCH session:* COUNT 1000 → UNLINK（逐批）"], "atomic": false, "count": 1204,
                     "warnings": ["删除后不能撤销", "例如：session:8f2a91c4、session:1c77be02、session:a90f3e11、session:5d0e7b93"]], typed: "1204")
        await SelfTest.sheetSnapshot(dk, size: NSSize(width: 620, height: 440), name: "20-redis-delete-keys", wait: 600)

        // 清空库
        let fl = RedisFlushSheet(server: server, conn: conn, node: dbNode, plan: ["statements": ["FLUSHDB ASYNC"], "atomic": true, "count": 18_342, "warnings": ["清空后不能撤销"]]) {}
        fl.setTyped("db0")
        await SelfTest.sheetSnapshot(fl, size: NSSize(width: 560, height: 340), name: "20-redis-flush", wait: 600)

        // 监控：大键分析（进行中、已完成）
        let bkSection: JSON = ["id": "bigkeys", "label": "大键分析", "kind": "table"]
        let bkRows: [JSON] = [
            ["key": "cache:feed:home", "db": "0", "type": "string", "bytes": 8_912_448, "length": 8_900_120, "ttl": 3600],
            ["key": "leaderboard:2026-12", "db": "0", "type": "zset", "bytes": 6_420_112, "length": 52_310, "ttl": 604_800],
            ["key": "orders:events", "db": "0", "type": "stream", "bytes": 1_804_211, "length": 20_481, "ttl": -1],
            ["key": "user:1001:timeline", "db": "0", "type": "list", "bytes": 1_210_880, "length": 18_002, "ttl": -1],
            ["key": "tags:all", "db": "0", "type": "set", "bytes": 904_216, "length": 31_877, "ttl": -1],
            ["key": "session:8f2a91c4", "db": "0", "type": "hash", "bytes": 412_640, "length": 2_880, "ttl": 1_740],
            ["key": "doc:catalog:2026", "db": "0", "type": "ReJSON-RL", "bytes": 388_210, "length": 1, "ttl": -1],
            ["key": "rate:api:10.0.3.17", "db": "0", "type": "zset", "bytes": 120_512, "length": 3_311, "ttl": 60],
            ["key": "config:checkout", "db": "0", "type": "string", "bytes": 456, "length": 412, "ttl": 86_400],
        ]
        let byType = "{\"string\":{\"count\":12840,\"bytes\":48102934},\"hash\":{\"count\":4210,\"bytes\":9120443},\"zset\":{\"count\":612,\"bytes\":7310884},"
            + "\"list\":{\"count\":402,\"bytes\":2210071},\"set\":{\"count\":233,\"bytes\":1402213},\"stream\":{\"count\":31,\"bytes\":1912004},\"ReJSON-RL\":{\"count\":14,\"bytes\":512230}}"
        let now = Date().timeIntervalSince1970 * 1000
        let running = RedisBigKeysPanel(ctx: MonitorPanelContext(server: server, ws: ws, conn: conn, section: bkSection, window: nil))
        running.offline = true
        running.show(data: ["rows": .array(Array(bkRows.prefix(5))),
                            "values": ["state": "running", "scanned": "11520", "total": "18342", "db": "0", "error": "", "started_at": JSON(String(Int(now - 14_000))),
                                       "by_type": "{\"string\":{\"count\":8012,\"bytes\":30120934},\"hash\":{\"count\":2611,\"bytes\":5520443},\"zset\":{\"count\":402,\"bytes\":6810884}}"]],
                     dbs: ["0", "1", "5"])
        await SelfTest.sheetSnapshot(panelHost(running), size: NSSize(width: 1180, height: 560), name: "20-redis-bigkeys-running", wait: 500)
        // 刚开始扫描、还没有结果：进度行紧跟在参数下面
        let started = RedisBigKeysPanel(ctx: MonitorPanelContext(server: server, ws: ws, conn: conn, section: bkSection, window: nil))
        started.offline = true
        started.show(data: ["rows": [], "values": ["state": "running", "scanned": "0", "total": "18342", "db": "0", "error": "", "started_at": JSON(String(Int(now - 1_000))), "by_type": "{}"]],
                     dbs: ["0", "1", "5"])
        await SelfTest.sheetSnapshot(panelHost(started), size: NSSize(width: 1180, height: 360), name: "20-redis-bigkeys-started", wait: 400)
        let done = RedisBigKeysPanel(ctx: MonitorPanelContext(server: server, ws: ws, conn: conn, section: bkSection, window: nil))
        done.offline = true
        done.show(data: ["rows": .array(bkRows),
                         "values": ["state": "done", "scanned": "18342", "total": "18342", "db": "0", "error": "", "started_at": JSON(String(Int(now - 31_000))),
                                    "finished_at": JSON(String(Int(now - 2_000))), "by_type": JSON(byType)]],
                  dbs: ["0", "1", "5"])
        await SelfTest.sheetSnapshot(panelHost(done), size: NSSize(width: 1180, height: 640), name: "20-redis-bigkeys", wait: 600)

        // 监控：慢日志（展开一条长命令）
        let slowSection: JSON = ["id": "slow", "label": "慢日志", "kind": "table", "manage": true, "row_key": "id",
                                 "actions": [["id": "reset", "label": "清空慢日志", "danger": true]]]
        let t0 = Date().timeIntervalSince1970
        let slowRows: [JSON] = [
            ["id": "1284", "time": JSON(Int(t0 - 42)), "duration": 312.5, "command": "KEYS session:*", "client": "10.0.3.17:52144", "client_name": "api-worker"],
            ["id": "1283", "time": JSON(Int(t0 - 180)), "duration": 48.2, "command": "HGETALL user:1001", "client": "10.0.3.21:40112", "client_name": ""],
            ["id": "1282", "time": JSON(Int(t0 - 655)), "duration": 26.9, "command": "ZRANGEBYSCORE leaderboard:2026-12 -inf +inf WITHSCORES LIMIT 0 5000", "client": "10.0.3.21:40188", "client_name": "rank-svc"],
            ["id": "1281", "time": JSON(Int(t0 - 1_320)), "duration": 18.4,
             "command": "EVALSHA 3f1c0a9e5b7d2c4f8a61e0b9d3c7f2a1e4b6c8d0 3 lock:order:9921 lock:stock:771 lock:coupon:WINTER26 30000 req-7f2a91c4-1c77-4be0-a90f-3e115d0e7b93 \"{\\\"items\\\":[{\\\"sku\\\":\\\"LP-Y-1\\\",\\\"qty\\\":2},{\\\"sku\\\":\\\"LP-Y-5\\\",\\\"qty\\\":1}],\\\"coupon\\\":\\\"WINTER26\\\"}\" …",
             "client": "10.0.4.9:61002", "client_name": "order-svc"],
            ["id": "1280", "time": JSON(Int(t0 - 2_900)), "duration": 12.1, "command": "SMEMBERS tags:all", "client": "10.0.3.17:52190", "client_name": "api-worker"],
            ["id": "1279", "time": JSON(Int(t0 - 5_400)), "duration": 10.6, "command": "XRANGE orders:events - + COUNT 5000", "client": "10.0.5.2:33410", "client_name": "etl"],
        ]
        let slow = RedisSlowLogPanel(ctx: MonitorPanelContext(server: server, ws: ws, conn: conn, section: slowSection, window: nil))
        slow.offline = true
        slow.show(rows: slowRows, at: t0 * 1000, expand: ["/1281"])
        await SelfTest.sheetSnapshot(panelHost(slow), size: NSSize(width: 1180, height: 560), name: "20-redis-slowlog", wait: 600)
    }

    /// 纯逻辑核对（同网页版 keyview.test.ts、jsonedit.test.ts 的要点），返回不符的项
    static func logicChecks() -> [String] {
        var bad: [String] = []
        func check(_ name: String, _ ok: Bool) { if !ok { bad.append(name) } }
        // 键名写成命令参数
        check("keyArg plain", RedisKit.keyArg("user:1") == "user:1")
        check("keyArg space", RedisKit.keyArg("a b") == "\"a b\"")
        check("keyArg empty", RedisKit.keyArg("") == "\"\"")
        check("keyArg quote", RedisKit.keyArg("say \"hi\"") == "\"say \\\"hi\\\"\"")
        check("keyArg encoded", RedisKit.keyArg("\"\\xff\\x00ab\"") == "\"\\xff\\x00ab\"")
        check("keyArg half", RedisKit.keyArg("\"a\"b\"") == "\"\\\"a\\\"b\\\"\"")
        check("readCommand", RedisKit.readCommand("zset", "rank") == "ZRANGE rank 0 99 WITHSCORES")
        // 十六进制、图片、JSON
        check("parseHex", RedisKit.parseHex("0x48 65 6c\n6C 6f") == Data("Hello".utf8))
        check("parseHex odd", RedisKit.parseHex("abc") == nil)
        check("parseHex bad", RedisKit.parseHex("zz") == nil)
        check("hexText", RedisKit.hexText(Data("Hello".utf8)) == "48 65 6C 6C 6F")
        check("hexText lines", RedisKit.hexText(Data(repeating: 1, count: 17)).split(separator: "\n").count == 2)
        check("imageMime png", RedisKit.imageMime(Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A])) == "image/png")
        check("imageMime none", RedisKit.imageMime(Data("hello".utf8)).isEmpty)
        check("looksLikeJSON", RedisKit.looksLikeJSON(" {\"a\": [1, 2]} ") && !RedisKit.looksLikeJSON("[1,") && !RedisKit.looksLikeJSON("123"))
        check("bytesToCell bin", RedisKit.bytesToCell(Data([0xFF, 0x00]))["$bin"].str == "/wA=")
        check("isPartial", RedisKit.isPartial(["$trunc": "ab", "len": 10]) && RedisKit.isPartial(["$bin": "/wA=", "len": 5]) && !RedisKit.isPartial("ab"))
        check("fullLength", RedisKit.fullLength(["$trunc": "ab", "len": 10]) == 10 && RedisKit.fullLength("中") == 3)
        // 时长
        check("shortDuration", RedisKit.shortDuration(59) == "59s" && RedisKit.shortDuration(61) == "1m 1s" && RedisKit.shortDuration(3600) == "1h"
              && RedisKit.shortDuration(3661) == "1h 1m" && RedisKit.shortDuration(90061) == "1d 1h")
        // 新建键的值
        check("newKey zset", (try? RedisKit.newKeyValue("zset", text: "", pairs: [("a", "1.5"), ("b", " 2 ")], lines: "")) == "{\"a\":1.5,\"b\":2}")
        check("newKey hash", (try? RedisKit.newKeyValue("hash", text: "", pairs: [("f", "v"), ("", "")], lines: "")) == "{\"f\":\"v\"}")
        check("newKey list", (try? RedisKit.newKeyValue("list", text: "", pairs: [], lines: "a\r\nb\n\n")) == "[\"a\",\"b\"]")
        do { _ = try RedisKit.newKeyValue("hash", text: "", pairs: [("", "x")], lines: ""); bad.append("newKey needField") } catch let e as RedisKit.InputError {
            check("newKey needField", e.key == "redis.newKey.needField")
        } catch { bad.append("newKey needField") }
        do { _ = try RedisKit.newKeyValue("zset", text: "", pairs: [("m", "x")], lines: ""); bad.append("newKey badScore") } catch let e as RedisKit.InputError {
            check("newKey badScore", e.key == "redis.newKey.badScore")
        } catch { bad.append("newKey badScore") }
        // 列表删除带旧值
        let lcols = [ResultColumn(name: "index", kind: "int"), ResultColumn(name: "value")]
        let prepared = RedisKit.prepareChanges("list", [["op": "delete", "key": ["index": "1"]], ["op": "update", "key": ["index": "0"], "set": ["value": "z"]]],
                                               columns: lcols, rows: [["0", "x"], ["1", "y"]])
        check("prepareChanges", prepared[0]["old"]["value"].str == "y" && prepared[1]["old"].isNull)
        // JSON 树
        let doc: JSON = ["a": 1, "b": ["x": true], "c": [1, 2]]
        check("JEdit.set", JEdit.set(doc, [.key("b"), .key("x")], false)["b"]["x"] == .bool(false))
        check("JEdit.remove", JEdit.remove(doc, [.key("c"), .index(0)])["c"] == [2])
        check("JEdit.rename", JEdit.rename(doc, [.key("a")], to: "z")?.keys == ["z", "b", "c"] && JEdit.rename(doc, [.key("a")], to: "b") == nil)
        let (appended, p) = JEdit.append(["field": 1], [])
        check("JEdit.append", p == [.key("field2")] && appended["field2"] == .null)
        check("JEdit.convert", JEdit.convert("12", to: "number") == 12 && JEdit.convert(3, to: "string") == "3" && JEdit.convert("x", to: "boolean") == false)
        check("JEdit.parseScalar", JEdit.parseScalar("number", "1e3") == 1000 && JEdit.parseScalar("number", "abc") == nil)
        return bad
    }

    /// 监控面板放进同监控页一样的边距里取图
    private static func panelHost(_ panel: NSView) -> NSViewController {
        let vc = NSViewController()
        let root = ColorView(color: .textBackgroundColor)
        root.pin(panel, insets: NSEdgeInsets(top: 14, left: 18, bottom: 14, right: 18))
        vc.view = root
        return vc
    }

    /// 同 SelfTest.sheetSnapshot，可取深色
    private static func snapshot(_ vc: NSViewController, size: NSSize, name: String, wait ms: UInt64, dark: Bool) async {
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.contentViewController = vc
        win.setContentSize(size)
        win.contentView?.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        await SelfTest.settle(ms)
        if let v = win.contentView { _ = SelfTest.snapshot(v, name, dark: dark) }
        win.contentViewController = nil
    }

    /// 自测用的 PNG：圆角渐变底上写字（四角透明，预览里能看到棋盘格）
    private static func samplePNG() -> Data {
        guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 360, pixelsHigh: 200, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true,
                                         isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { return Data() }
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        let r = NSRect(x: 0, y: 0, width: 360, height: 200)
        let path = NSBezierPath(roundedRect: r.insetBy(dx: 8, dy: 8), xRadius: 28, yRadius: 28)
        NSGradient(starting: NSColor(srgbRed: 0.16, green: 0.47, blue: 0.84, alpha: 1), ending: NSColor(srgbRed: 0.49, green: 0.23, blue: 0.93, alpha: 1))?.draw(in: path, angle: 35)
        let a: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: 54, weight: .bold), .foregroundColor: NSColor.white]
        let s = ("Lemi" as NSString).size(withAttributes: a)
        ("Lemi" as NSString).draw(at: NSPoint(x: (r.width - s.width) / 2, y: (r.height - s.height) / 2 + 8), withAttributes: a)
        let b: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: 15, weight: .medium), .foregroundColor: NSColor.white.withAlphaComponent(0.8)]
        let t = ("avatar:1001 · PNG" as NSString)
        let ts = t.size(withAttributes: b)
        t.draw(at: NSPoint(x: (r.width - ts.width) / 2, y: 40), withAttributes: b)
        NSGraphicsContext.restoreGraphicsState()
        return rep.representation(using: .png, properties: [:]) ?? Data()
    }
}
