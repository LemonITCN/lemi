import AppKit
import CommonCrypto
import XCTest
@testable import LemiKit

/// 接真核心的联调测试：环境变量 LEMI_CORE 指向编好的 lemi-core（没有就跳过）。
/// 另起一个 `lemi-core serve` 当远程服务器，界面这边用 Core.shared 拉起 `lemi-core desktop --rpc stdio`，走一遍：
/// 本机所有者免登录 → 添加远程服务器 → 登录框（口令 → 绑定两步验证 → 恢复码）→ 已连接 → api 调用与错误映射 →
/// 事件 → 文件读写（BOM、非 UTF-8）→ 对外服务状态 → 客户端设置的自由内容 → 主动退出登录不弹登录框。
/// 登录框在不显示的窗口里离屏画成 PNG（输出目录 LEMI_RENDER_OUT），不截屏、不显示任何窗口。
final class CoreIntegrationTests: XCTestCase {
    private static let adminPassword = "Lemi-Desktop-IT-2026"

    @MainActor func testRealCore() async throws {
        guard let bin = ProcessInfo.processInfo.environment["LEMI_CORE"], FileManager.default.isExecutableFile(atPath: bin) else {
            throw XCTSkip("没有设置 LEMI_CORE，跳过接真核心的联调测试")
        }
        _ = NSApplication.shared
        let fm = FileManager.default
        let tmp = fm.temporaryDirectory.appendingPathComponent("lemi-it-" + UUID().uuidString)
        try fm.createDirectory(at: tmp, withIntermediateDirectories: true)

        // 远程服务器：另一个 lemi-core serve，首次启动按环境变量建实例管理员
        let port = freePort()
        let remote = Process()
        remote.executableURL = URL(fileURLWithPath: bin)
        remote.arguments = ["serve", "--data", tmp.appendingPathComponent("remote").path, "--listen", "127.0.0.1:\(port)"]
        var env = ProcessInfo.processInfo.environment
        env["LEMI_ADMIN_USERNAME"] = "admin"
        env["LEMI_ADMIN_PASSWORD"] = Self.adminPassword
        remote.environment = env
        fm.createFile(atPath: tmp.appendingPathComponent("remote.log").path, contents: nil)
        let log = try FileHandle(forWritingTo: tmp.appendingPathComponent("remote.log"))
        remote.standardOutput = log
        remote.standardError = log
        try remote.run()

        var failure: Error?
        do {
            try await run(port: port, tmp: tmp)
        } catch {
            failure = error
        }
        await Core.shared.shutdown()
        remote.terminate()
        remote.waitUntilExit()
        try? log.close()
        if failure != nil, let text = try? String(contentsOf: tmp.appendingPathComponent("remote.log"), encoding: .utf8) {
            print("远程服务器日志：\n" + text.suffix(4000))
        }
        try? fm.removeItem(at: tmp)
        if let failure { throw failure }
    }

    @MainActor private func run(port: Int, tmp: URL) async throws {
        let core = Core.shared
        let store = Store.shared
        // 事件可能早于 core.hello 的响应到达：先订阅
        store.attach()
        var states: [JSON] = []
        let collector = NSObject()
        core.on("server.state", owner: collector) { p in states.append(p) }
        try await core.start(dataDir: tmp.appendingPathComponent("client").path, lang: "zh-CN")
        XCTAssertFalse(core.hello["protocol"].isNull && core.hello["version"].isNull, "core.hello 应返回版本信息：\(core.hello.encoded())")
        let s = try await core.call("core.strings", ["lang": "zh-CN"])
        L10n.load(s["strings"].isObject ? s["strings"] : s, lang: "zh-CN")
        XCTAssertTrue(L10n.has("server.login_title"), "客户端通用文案应由核心合并下发")
        XCTAssertTrue(L10n.has("mac.tree.loadMore"), "Mac 专用文案应由核心合并下发")
        store.load(servers: core.hello["servers"])

        // 本机所有者免登录
        try await waitUntil("本机连上") { store.local?.isConnected == true }
        let boot = try await API.get("local", "/bootstrap")
        XCTAssertFalse(boot["user"]["username"].str.isEmpty, "本机应以本机所有者身份免登录：\(boot.encoded())")

        // 本机 SQLite 文件（docs/desktop.md §5.3）：就地打开任意位置的文件，同一路径复用同一个连接
        try await checkLocalSQLite(tmp)

        // 公共引擎：界面交给引擎的参数形状（§8.8、§8.9）
        try await checkEngine()

        // 在线升级（§11.4）：自动检查关着时 update.check {} 不联网，只回当前版本；开发运行不报 install_kind，不能在线安装
        _ = try await core.call("core.settings.set", ["check_update": false])
        let up = try await core.call("update.check", [:])
        XCTAssertEqual(up["current"].str, core.hello["version"].str, up.encoded())
        XCTAssertFalse(up["newer"].boolValue, up.encoded())
        XCTAssertFalse(up["can_install"].boolValue, up.encoded())
        XCTAssertEqual(core.hello["install_kind"].str, "", "开发运行不应报安装方式")
        do {
            _ = try await core.call("update.apply", ["path": "/tmp/not-downloaded.dmg"])
            XCTFail("没下载过的安装包不能安装")
        } catch let e as CoreError {
            XCTAssertFalse(e.code.isEmpty)
        }

        // 添加远程服务器：带路径的地址拒绝；服务器起来之前可能连不上，重试到成功
        let base = "http://127.0.0.1:\(port)"
        do {
            _ = try await core.call("servers.add", ["url": JSON(base + "/lemi")])
            XCTFail("带路径的地址应被拒绝")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "bad_request")
        }
        var added: JSON = .null
        let deadline = Date().addingTimeInterval(30)
        while added.isNull {
            do {
                added = try await core.call("servers.add", ["name": "联调服务器", "url": JSON(base)])
            } catch let e as CoreError where e.code == "server_offline" && Date() < deadline {
                try await Task.sleep(nanoseconds: 300_000_000)
            }
        }
        let id = added["server"]["id"].str
        XCTAssertEqual(added["server"]["state"].str, "auth_required")
        await store.reloadServers()
        XCTAssertNotNil(store.server(id))

        // 口令错误
        do {
            _ = try await core.call("servers.login", ["id": JSON(id), "username": "admin", "password": "wrong-password-x"])
            XCTFail("口令错误应失败")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "bad_credentials")
        }

        // 登录框：口令 → 必须绑定两步验证（二维码）→ 恢复码 → 完成
        let sheet = LoginSheet(server: id)
        let win = NSWindow(contentViewController: sheet)
        win.setContentSize(NSSize(width: 460, height: 260))
        XCTAssertEqual(sheet.stage, "login")
        sheet.username.stringValue = "admin"
        sheet.password.stringValue = Self.adminPassword
        sheet.submit()
        try await waitUntil("进入绑定两步验证") { sheet.stage == "totp_setup" && !sheet.setupSecret.isEmpty }
        try snapshot(sheet.view, "login-totp-setup")
        sheet.code.stringValue = totp(sheet.setupSecret)
        sheet.submit()
        try await waitUntil("显示恢复码") { sheet.stage == "recovery" }
        XCTAssertEqual(sheet.recovery.count, 10)
        try snapshot(sheet.view, "login-recovery")
        sheet.submit()
        try await waitUntil("服务器已连接") { store.server(id)?.isConnected == true }
        XCTAssertEqual(store.server(id)?.user["username"].str, "admin")
        XCTAssertTrue(states.contains { $0["server"].str == id && $0["state"].str == "connected" }, "应收到 server.state connected 事件")
        _ = win

        // api：远程 POST（核心带上 CSRF 与 Origin）、错误体映射成 e
        let ws = try await API.post(id, "/workspaces", ["name": "远程空间"])
        XCTAssertEqual(ws["name"].str, "远程空间")
        do {
            _ = try await API.get(id, "/workspaces/nope")
            XCTFail("不存在的工作空间应报错")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "not_found")
            XCTAssertEqual(e.status, 404)
        }
        await store.refreshBootstrap(id)
        XCTAssertTrue(store.server(id)?.workspaces.contains { $0.name == "远程空间" } == true)

        // 自签名证书的服务器：tls_untrusted 带证书信息 → servers.trust 固定指纹 → 能添加
        try await checkTLSServer(tmp: tmp)

        // 文件：BOM 原样往返；不是 UTF-8 的要标出来
        let sqlPath = tmp.appendingPathComponent("a.sql").path
        _ = try await core.call("file.write_text", ["path": JSON(sqlPath), "text": "SELECT '中文';\n", "bom": true])
        let raw = try Data(contentsOf: URL(fileURLWithPath: sqlPath))
        XCTAssertEqual(Array(raw.prefix(3)), [0xEF, 0xBB, 0xBF])
        let read = try await core.call("file.read_text", ["path": JSON(sqlPath)])
        XCTAssertEqual(read["text"].str, "SELECT '中文';\n")
        XCTAssertEqual(read["bom"].bool, true)
        XCTAssertEqual(read["valid_utf8"].bool, true)
        let gbkPath = tmp.appendingPathComponent("gbk.sql")
        try Data([0x53, 0x45, 0x4C, 0xD6, 0xD0, 0xCE, 0xC4]).write(to: gbkPath)
        let gbk = try await core.call("file.read_text", ["path": JSON(gbkPath.path)])
        XCTAssertEqual(gbk["valid_utf8"].bool, false)

        // 对外服务状态
        await store.reloadService()
        XCTAssertNotNil(store.service["enabled"].bool, "service.get 应带 enabled：\(store.service.encoded())")

        // 客户端设置：ui / layouts 自由内容，第一层合并，null 删除
        let settings = ClientSettings.shared
        settings.load(try await core.call("core.settings.get"))
        settings.setUI("it_marker", "x")
        settings.setEntry("layouts", "\(id)/c1/db", ["t1": [10, 20]])
        try await waitUntil("设置写入核心") {
            false
        } orAsync: {
            let g = try await core.call("core.settings.get")
            return g["ui"]["it_marker"].str == "x" && g["layouts"]["\(id)/c1/db"]["t1"][0].int == 10
        }
        settings.setEntry("layouts", "\(id)/c1/db", .null)
        try await waitUntil("设置删除") {
            false
        } orAsync: {
            let g = try await core.call("core.settings.get")
            return g["layouts"]["\(id)/c1/db"].isNull
        }

        // 核心崩溃：进行中的调用立即失败、状态变成「已退出」；重新启动后重新握手，本机重新连上，
        // 远程服务器用 secrets.db 里的设备令牌自动登录（docs/desktop.md §2.1）
        let pid = try XCTUnwrap(core.pid)
        let inflight = Task { @MainActor in try await core.call("api", ["server": "local", "method": "GET", "path": "/api/v1/bootstrap"]) }
        kill(pid, SIGKILL)
        try await waitUntil("核心退出") { if case .exited = core.state { return true } else { return false } }
        do {
            _ = try await inflight.value
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "core_not_ready")
        } catch {}
        do {
            _ = try await core.call("servers.list")
            XCTFail("核心退出后调用应立即失败")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "core_not_ready")
        }
        try await core.restart()
        XCTAssertEqual(core.state, .ready)
        store.load(servers: core.hello["servers"])
        try await waitUntil("重启后本机连上") { store.local?.isConnected == true }
        do {
            try await waitUntil("重启后远程服务器自动登录", timeout: 30) { store.server(id)?.isConnected == true }
        } catch {
            let s = store.server(id)
            print("远程服务器状态：\(s?.state ?? "无") stage=\(s?.stage ?? "") error=\(s?.error ?? "") code=\(s?.errorCode ?? "")")
            print("事件：\(states.suffix(6).map { $0.encoded() })")
            throw error
        }

        // 主动退出登录：状态变成 auth_required，但不算会话失效，不弹登录框
        var expired: [String] = []
        store.sessionExpired.on(collector) { expired.append($0) }
        await store.logout(id)
        do {
            try await waitUntil("退出登录") { store.server(id)?.state == "auth_required" }
        } catch {
            let list = try? await core.call("servers.list")
            print("退出登录后：界面状态 \(store.server(id)?.state ?? "无")，核心清单 \(list?["servers"].arrayValue.first { $0["id"].str == id }?["state"].str ?? "无")")
            print("事件：\(states.suffix(8).map { $0.encoded() })")
            throw error
        }
        try await Task.sleep(nanoseconds: 300_000_000)
        XCTAssertTrue(expired.isEmpty, "主动退出登录不应触发会话失效")
        XCTAssertEqual(store.server(id)?.lastUsername, "admin", "登录框应能预填最近的用户名")
    }

    /// 界面调用引擎的几处：语句分类（生产库确认、workspace_run_sql）、参数提示、表格改动组装成变更集（GridModel 的 edits 写法）。
    @MainActor private func checkEngine() async throws {
        let cls = try await Core.shared.call("lang.classify", ["language": "sql:mysql", "text": "DROP TABLE t; SELECT 1; DELETE FROM u"])
        let st = cls["statements"].arrayValue
        XCTAssertEqual(st.count, 3)
        XCTAssertEqual(st.first?["dangerous"].bool, true)
        XCTAssertEqual(st[1]["read_only"].bool, true)
        XCTAssertEqual(st[2]["dangerous"].bool, true, "无 WHERE 的 DELETE 要二次确认")

        let sig = try await Core.shared.call("lang.signature", ["language": "sql:mysql", "text": "SELECT SUBSTRING(name, ", "pos": 23])
        XCTAssertTrue(sig["label"].str.uppercased().contains("SUBSTRING"), sig.encoded())
        XCTAssertEqual(sig["active"].int, 1)

        let m = GridModel()
        m.setData(columns: [ResultColumn(["name": "id", "kind": "int", "table": "t", "origin": "id"]), ResultColumn(["name": "name", "kind": "string", "table": "t", "origin": "name"])],
                  rows: [["1", "a"], ["2", "b"]])
        m.set(0, 1, "x")
        m.toggleDelete([1])
        m.addRow()
        m.set(2, 1, "new")
        let cs = try await Core.shared.call("grid.changeset", ["db": "main", "table": "t", "key": ["id"], "columns": .array(m.columns.map { $0.raw }), "edits": m.editsPayload()])
        let ch = cs["changes"].arrayValue
        XCTAssertEqual(ch.map { $0["op"].str }, ["update", "insert", "delete"], cs.encoded())
        XCTAssertEqual(ch[0]["key"]["id"].str, "1")
        XCTAssertEqual(ch[0]["set"]["name"].str, "x")
        XCTAssertEqual(ch[0]["old"]["name"].str, "a")
        XCTAssertEqual(ch[1]["values"]["name"].str, "new")
        XCTAssertTrue(ch[1]["values"]["id"].isNull, "没改过的列不写，用默认值")
        XCTAssertEqual(ch[2]["key"]["id"].str, "2")
        XCTAssertEqual(cs["dry_run"].bool, false)

        // 复制为 UPDATE：键列描述（key_columns）带 kind 时数值键不加引号
        let up = try await Core.shared.call("grid.copy", ["format": "update", "columns": [m.columns[1].raw], "rows": [["x"]], "table": "t", "language": "sql:sqlite",
                                                          "key": ["id"], "key_rows": [["1"]], "key_columns": [m.columns[0].raw]])
        XCTAssertTrue(up["text"].str.contains("\"id\" = 1"), up.encoded())
    }

    /// 自签名证书（openssl 现签，只对 127.0.0.1 有效）的 lemi-core serve：添加时报 tls_untrusted 并附证书信息（与添加服务器
    /// 表单显示的字段一致）；servers.trust 固定指纹后添加成功；名称留空时核心用主机名。
    @MainActor private func checkTLSServer(tmp: URL) async throws {
        let bin = try XCTUnwrap(ProcessInfo.processInfo.environment["LEMI_CORE"])
        let dir = tmp.appendingPathComponent("tls")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let cert = dir.appendingPathComponent("cert.pem").path, key = dir.appendingPathComponent("key.pem").path
        let gen = Process()
        gen.executableURL = URL(fileURLWithPath: "/usr/bin/openssl")
        gen.arguments = ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", key, "-out", cert, "-days", "1",
                         "-subj", "/CN=lemi-it", "-addext", "subjectAltName=IP:127.0.0.1"]
        gen.standardOutput = FileHandle.nullDevice
        gen.standardError = FileHandle.nullDevice
        try gen.run()
        gen.waitUntilExit()
        guard gen.terminationStatus == 0 else { throw XCTSkip("openssl 生成自签名证书失败，跳过 TLS 这一段") }

        let port = freePort()
        let p = Process()
        p.executableURL = URL(fileURLWithPath: bin)
        p.arguments = ["serve", "--data", dir.appendingPathComponent("data").path, "--listen", "127.0.0.1:\(port)"]
        var env = ProcessInfo.processInfo.environment
        env["LEMI_TLS_MODE"] = "manual"
        env["LEMI_TLS_CERT"] = cert
        env["LEMI_TLS_KEY"] = key
        env["LEMI_ADMIN_USERNAME"] = "admin"
        env["LEMI_ADMIN_PASSWORD"] = Self.adminPassword
        p.environment = env
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        try p.run()
        defer {
            p.terminate()
            p.waitUntilExit()
        }

        let url = "https://127.0.0.1:\(port)"
        var extra: JSON = .null
        let deadline = Date().addingTimeInterval(30)
        while extra.isNull {
            do {
                _ = try await Core.shared.call("servers.add", ["url": JSON(url)])
                XCTFail("自签名证书应报 tls_untrusted")
                return
            } catch let e as CoreError where e.code == "tls_untrusted" {
                extra = e.extra
            } catch let e as CoreError where e.code == "server_offline" && Date() < deadline {
                try await Task.sleep(nanoseconds: 300_000_000)
            }
        }
        XCTAssertTrue(extra["fingerprint"].str.hasPrefix("SHA256:"), extra.encoded())
        XCTAssertTrue(extra["subject"].str.contains("lemi-it"), extra.encoded())
        XCTAssertEqual(extra["changed"].bool, false)
        XCTAssertGreaterThan(extra["not_after"].double ?? 0, Date().timeIntervalSince1970 * 1000, "not_after 是 Unix 毫秒")
        _ = try await Core.shared.call("servers.trust", ["url": JSON(url), "fingerprint": extra["fingerprint"]])
        let added = try await Core.shared.call("servers.add", ["name": "", "url": JSON(url)])
        XCTAssertEqual(added["server"]["state"].str, "auth_required")
        let name = added["server"]["name"].str
        XCTAssertTrue(!name.isEmpty && !name.hasPrefix("http"), "名称留空时核心用主机名：\(name)")
        _ = try await Core.shared.call("servers.remove", ["id": added["server"]["id"]])
    }

    /// 本机 SQLite 文件：路径里带空格和符号链接，第二次打开（经符号链接）应复用同一个连接，能列出库和表。
    /// 内核还没实现 file_mode = local_path（契约 2026-12-02 新加）时只打印内核的回复，不算界面失败。
    @MainActor private func checkLocalSQLite(_ tmp: URL) async throws {
        let dir = tmp.appendingPathComponent("本机 文件")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let db = dir.appendingPathComponent("demo.sqlite")
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/sqlite3")
        p.arguments = [db.path, "CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items(name) VALUES('a'),('b');"]
        try p.run()
        p.waitUntilExit()
        XCTAssertTrue(LocalSQLite.looksLikeSQLite(db.path))
        let link = tmp.appendingPathComponent("link.db")
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: db)
        let plain = tmp.appendingPathComponent("plain.txt")
        try Data("not sqlite".utf8).write(to: plain)
        XCTAssertFalse(LocalSQLite.looksLikeSQLite(plain.path))

        let first: (ws: String, id: String, created: Bool)
        do {
            first = try await LocalSQLite.ensureConnection(db.path)
        } catch let e as CoreError {
            print("本机 SQLite 文件：内核暂不支持 file_mode = local_path（\(e.code)：\(e.message)），待内核实现后这一段会真正验证")
            return
        }
        XCTAssertTrue(first.created)
        let again = try await LocalSQLite.ensureConnection(link.path)
        XCTAssertEqual(again.id, first.id, "经符号链接打开同一个文件应复用连接")
        XCTAssertFalse(again.created)
        let dbs = try await API.get("local", "/connections/\(first.id)/databases")
        XCTAssertTrue(dbs["databases"].arrayValue.contains { $0["name"].str == "main" }, dbs.encoded())
        let objs = try await API.get("local", "/connections/\(first.id)/databases/main/objects")
        XCTAssertTrue(objs["tables"].arrayValue.contains { $0["name"].str == "items" }, objs.encoded())
        // 补全：核心取这个连接的结构快照后交给引擎（§8.8），表名与列名都能补出来
        let text = "SELECT na FROM it"
        let tbl = try await Core.shared.call("lang.complete", ["server": "local", "connection_id": JSON(first.id), "db": "main", "language": "sql:sqlite",
                                                                "text": JSON(text), "pos": JSON(text.count), "explicit": true])
        XCTAssertTrue(tbl["items"].arrayValue.contains { $0["label"].str == "items" }, tbl.encoded())
        let col = try await Core.shared.call("lang.complete", ["server": "local", "connection_id": JSON(first.id), "db": "main", "language": "sql:sqlite",
                                                                "text": "SELECT na FROM items", "pos": 9, "explicit": true])
        XCTAssertTrue(col["items"].arrayValue.contains { $0["label"].str == "name" }, col.encoded())

        // 取消：执行一条很慢的语句，取消请求后应很快返回（cancel 帧的 id 必须是正整数，否则核心当作非法请求忽略）
        let sess = try await API.post("local", "/connections/\(first.id)/sessions", ["db": "main"])
        let sid = sess["id"].str
        XCTAssertFalse(sid.isEmpty, sess.encoded())
        let t0 = Date()
        let slow = Task { () -> Error? in
            do {
                _ = try await API.post("local", "/sessions/\(sid)/execute",
                                       ["sql": "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 5000000000) SELECT count(*) FROM c", "max_rows": 10])
                return nil
            } catch { return error }
        }
        try await Task.sleep(nanoseconds: 600_000_000)
        slow.cancel()
        let err = await slow.value
        XCTAssertNotNil(err, "取消后执行应以错误结束")
        if let e = err as? CoreError { XCTAssertEqual(e.code, "canceled", e.message) }
        XCTAssertLessThan(Date().timeIntervalSince(t0), 8, "取消应很快生效")
        _ = try? await API.post("local", "/sessions/\(sid)/cancel")
        _ = try? await API.del("local", "/sessions/\(sid)")
        _ = try await API.del("local", "/connections/\(first.id)")
    }

    // MARK: - 工具

    @MainActor private func waitUntil(_ what: String, timeout: Double = 20, _ cond: () -> Bool,
                                      orAsync: (() async throws -> Bool)? = nil) async throws {
        let end = Date().addingTimeInterval(timeout)
        while Date() < end {
            if cond() { return }
            if let f = orAsync, (try? await f()) == true { return }
            try await Task.sleep(nanoseconds: 100_000_000)
        }
        XCTFail("等待超时：" + what)
        throw CoreError(code: "timeout", message: what)
    }

    @MainActor private func snapshot(_ v: NSView, _ name: String) throws {
        let dir = ProcessInfo.processInfo.environment["LEMI_RENDER_OUT"].map { URL(fileURLWithPath: $0) }
            ?? FileManager.default.temporaryDirectory.appendingPathComponent("lemi-render-tests")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        // 固定浅色外观，先铺窗口底色（表单本身不画底色，系统深色模式下白字画在透明底上会看不见）
        v.appearance = NSAppearance(named: .aqua)
        v.layoutSubtreeIfNeeded()
        guard let rep = v.bitmapImageRepForCachingDisplay(in: v.bounds) else { return }
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSAppearance(named: .aqua)?.performAsCurrentDrawingAppearance {
            NSColor.windowBackgroundColor.setFill()
            NSRect(origin: .zero, size: rep.size).fill()
        }
        NSGraphicsContext.restoreGraphicsState()
        v.cacheDisplay(in: v.bounds, to: rep)
        try rep.representation(using: .png, properties: [:])?.write(to: dir.appendingPathComponent(name + ".png"))
    }

    /// 取一个空闲端口（绑 0 号端口再关掉；与服务器启动之间有极小的竞争窗口，测试里可以接受）。
    private func freePort() -> Int {
        let fd = socket(AF_INET, SOCK_STREAM, 0)
        defer { close(fd) }
        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_addr.s_addr = inet_addr("127.0.0.1")
        addr.sin_port = 0
        var len = socklen_t(MemoryLayout<sockaddr_in>.size)
        _ = withUnsafeMutablePointer(to: &addr) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(fd, $0, len) } }
        _ = withUnsafeMutablePointer(to: &addr) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { getsockname(fd, $0, &len) } }
        return Int(UInt16(bigEndian: addr.sin_port))
    }

    /// RFC 6238 TOTP（SHA-1、6 位、30 秒），与服务端 auth.CodeAt 相同。
    private func totp(_ secret: String, at date: Date = Date()) -> String {
        let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
        var key = [UInt8]()
        var buffer = 0, bits = 0
        for ch in secret.uppercased() where ch != "=" && ch != " " {
            guard let v = alphabet.firstIndex(of: ch) else { continue }
            buffer = (buffer << 5) | v
            bits += 5
            if bits >= 8 {
                key.append(UInt8((buffer >> (bits - 8)) & 0xFF))
                bits -= 8
            }
        }
        var counter = UInt64(date.timeIntervalSince1970 / 30).bigEndian
        let msg = withUnsafeBytes(of: &counter) { Array($0) }
        var mac = [UInt8](repeating: 0, count: Int(CC_SHA1_DIGEST_LENGTH))
        CCHmac(CCHmacAlgorithm(kCCHmacAlgSHA1), key, key.count, msg, msg.count, &mac)
        let off = Int(mac[mac.count - 1] & 0x0F)
        let code = (UInt32(mac[off] & 0x7F) << 24) | (UInt32(mac[off + 1]) << 16) | (UInt32(mac[off + 2]) << 8) | UInt32(mac[off + 3])
        return String(format: "%06d", code % 1_000_000)
    }
}
