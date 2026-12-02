import Foundation

/// 调用服务端接口（docs/desktop.md §4.5）：本机与远程在界面代码里没有区别，都是「对某台服务器发请求」。
public enum API {
    /// path 不以 /api/ 开头时补上 /api/v1。返回响应体（JSON；非 JSON 为 {"$text": …}）。
    public static func call(_ server: String, _ method: String, _ path: String, query: [String: String] = [:],
                            body: JSON? = nil, timeoutMs: Int? = nil) async throws -> JSON {
        var p: JSON = ["server": JSON(server), "method": JSON(method), "path": JSON(fullPath(path))]
        if !query.isEmpty { p["query"] = JSON(query.mapValues { JSON($0) }) }
        if let body { p["body"] = body }
        if let timeoutMs { p["timeout_ms"] = JSON(timeoutMs) }
        let r = try await Core.shared.call("api", p)
        return r["body"]
    }

    public static func fullPath(_ path: String) -> String {
        path.hasPrefix("/api/") ? path : "/api/v1" + (path.hasPrefix("/") ? path : "/" + path)
    }

    public static func get(_ s: String, _ path: String, _ query: [String: String] = [:]) async throws -> JSON {
        try await call(s, "GET", path, query: query)
    }
    public static func post(_ s: String, _ path: String, _ body: JSON = [:]) async throws -> JSON {
        try await call(s, "POST", path, body: body)
    }
    public static func put(_ s: String, _ path: String, _ body: JSON = [:]) async throws -> JSON {
        try await call(s, "PUT", path, body: body)
    }
    public static func patch(_ s: String, _ path: String, _ body: JSON = [:]) async throws -> JSON {
        try await call(s, "PATCH", path, body: body)
    }
    public static func del(_ s: String, _ path: String, _ body: JSON? = nil) async throws -> JSON {
        try await call(s, "DELETE", path, body: body)
    }

    /// 路径段转义（库名、表名可能含特殊字符）。
    public static func seg(_ s: String) -> String {
        s.addingPercentEncoding(withAllowedCharacters: .alphanumerics.union(CharacterSet(charactersIn: "-._~"))) ?? s
    }
}

/// 一台服务器（本机或远程 Lemi 服务器，docs/desktop.md §3、§4.4）。
public final class ServerInfo {
    public let id: String
    public private(set) var raw: JSON
    public var drivers: [DriverInfo] = []
    public var conns: [String: [Conn]] = [:]
    public var folders: [String: [String]] = [:]
    /// 工作空间 → 连接 → 健康状态 {status, latency_ms, error}
    public var health: [String: [String: JSON]] = [:]

    init(_ j: JSON) { id = j["id"].str; raw = j }

    func apply(_ j: JSON) {
        var r = raw
        for (k, v) in j.object?.pairs ?? [] { r[k] = v }
        raw = r
    }

    public var kind: String { raw["kind"].str }
    public var isLocal: Bool { id == "local" || kind == "local" }
    public var name: String { raw["name"].str.isEmpty ? (isLocal ? tr("server.local") : raw["url"].str) : raw["name"].str }
    public var url: String { raw["url"].str }
    public var color: String { raw["color"].str }
    /// connecting / connected / auth_required / offline / error
    public var state: String { raw["state"].str }
    public var isConnected: Bool { state == "connected" }
    public var error: String { raw["error"].str }
    /// auth_required 时登录进行到哪一步：""、totp、totp_setup、must_change_password
    public var stage: String { raw["stage"].str }
    /// error / offline 时的错误码（tls_untrusted、version_unsupported、bad_request、server_offline）与附加信息（证书）
    public var errorCode: String { raw["error_code"].str }
    public var errorExtra: JSON { raw["error_extra"] }
    /// 最近登录用的用户名（登录框预填）
    public var lastUsername: String { raw["username"].str }
    /// 明文 http 且不是本机 / 内网地址
    public var insecure: Bool { raw["insecure"].boolValue }
    public var version: String { raw["version"].str }
    public var user: JSON { raw["user"].isNull ? raw["bootstrap"]["user"] : raw["user"] }
    public var bootstrap: JSON { raw["bootstrap"] }
    public var service: JSON { raw["service"] }
    public var isAdmin: Bool { user["is_admin"].bool ?? (user["role"].str == "admin") }
    public var workspaces: [Workspace] { bootstrap["workspaces"].arrayValue.map(Workspace.init) }
    public func workspace(_ id: String) -> Workspace? { workspaces.first { $0.id == id } }
    public func driver(_ id: String) -> DriverInfo? { drivers.first { $0.id == id } }
    public func conn(_ id: String) -> Conn? {
        for (_, list) in conns { if let c = list.first(where: { $0.id == id }) { return c } }
        return nil
    }
    public func language(of c: Conn) -> String { driver(c.driver)?.queryLanguage ?? ("sql:" + c.driver) }
}

/// 全局状态：服务器、工作空间、连接、驱动、健康状态，以及核心推来的实时事件。
public final class Store {
    public static let shared = Store()

    public private(set) var servers: [ServerInfo] = []
    public let serversChanged = Signal<Void>()
    /// (服务器, 工作空间) 的连接列表变了
    public let connsChanged = Signal<(String, String)>()
    public let healthChanged = Signal<(String, String)>()
    /// server.event：服务器 WebSocket 上的每条消息 (服务器, t, d)
    public let serverEvent = Signal<(String, String, JSON)>()
    public let serviceChanged = Signal<JSON>()
    public let fileProgress = Signal<JSON>()
    /// 当前上下文（AI 面板、新建控制台跟随它）：选中的树节点或当前标签所在的服务器与空间
    public private(set) var context: (server: String, ws: String)?
    public let contextChanged = Signal<Void>()
    /// 本机对外服务状态（service.get / service.state）
    public private(set) var service: JSON = [:]

    private init() {}

    public func server(_ id: String) -> ServerInfo? { servers.first { $0.id == id } }
    public var local: ServerInfo? { servers.first { $0.isLocal } }

    private var attached = false
    /// 每台服务器最近套用的状态序号（docs/desktop.md §4.4「事件与快照按 seq 取新」）：server.state 事件与服务器快照
    /// （hello、servers.list 等）到达先后不确定，seq 小于它的丢掉状态字段，等于或大于的套用。核心重启时清空。
    private var appliedSeq: [String: Int] = [:]
    /// 早于清单到达、还不认识的服务器的状态事件：等清单里出现这台服务器时按 seq 套用
    private var pendingState: [String: JSON] = [:]
    /// 状态字段：只有它们按 seq 取舍，name、version、bootstrap 等照常更新
    private static let stateKeys = ["seq", "state", "stage", "error", "error_code", "error_extra", "user"]
    /// 服务器从已连接变成需要登录（会话失效）：界面弹登录框（docs/desktop.md §6）
    public let sessionExpired = Signal<String>()

    /// 订阅核心事件：在 core.hello 之前调用（server.state 可能早于 hello 的响应到达，docs/desktop.md §4.3）。
    public func attach() {
        guard !attached else { return }
        attached = true
        let core = Core.shared
        core.stateChanged.on(self) { [weak self] st in
            if st == .starting { self?.appliedSeq.removeAll(); self?.pendingState.removeAll() }
        }
        core.on("server.state", owner: self) { [weak self] p in self?.onServerState(p) }
        core.on("server.event", owner: self) { [weak self] p in self?.onServerEvent(p) }
        core.on("service.state", owner: self) { [weak self] p in
            guard let self else { return }
            var s = self.service
            for (k, v) in p.object?.pairs ?? [] { s[k] = v }
            self.service = s
            self.serviceChanged.emit(s)
        }
        core.on("file.progress", owner: self) { [weak self] p in self?.fileProgress.emit(p) }
    }

    /// 用清单（快照）重建服务器：快照的 seq 比已套用的小时只更新与状态无关的字段。
    public func load(servers list: JSON) {
        let old = Dictionary(uniqueKeysWithValues: servers.map { ($0.id, $0) })
        servers = list.arrayValue.map { j in
            let id = j["id"].str
            guard let s = old[id] else {
                let n = ServerInfo(j)
                if let q = j["seq"].int { appliedSeq[id] = max(q, appliedSeq[id] ?? q) }
                if let p = pendingState.removeValue(forKey: id), (p["seq"].int ?? 0) >= (j["seq"].int ?? 0) { n.apply(p) }
                return n
            }
            s.apply(snapshotPatch(id, j))
            return s
        }
        serversChanged.emit()
    }

    /// 快照里要套用的部分：seq 不小于已套用的就整份套用，否则去掉状态字段。
    private func snapshotPatch(_ id: String, _ j: JSON) -> JSON {
        guard let q = j["seq"].int else { return j }
        if let cur = appliedSeq[id], q < cur {
            var o = j.object ?? JSONObject()
            for k in Store.stateKeys { o[k] = nil }
            return .object(o)
        }
        appliedSeq[id] = q
        return j
    }

    public func reloadServers() async {
        if let r = try? await Core.shared.call("servers.list") { load(servers: r["servers"]) }
    }

    /// 用户主动退出登录：这次变成 auth_required 不算会话失效，不自动弹登录框。
    private var loggingOut: Set<String> = []
    public func logout(_ id: String) async {
        loggingOut.insert(id)
        do { _ = try await Core.shared.call("servers.logout", ["id": JSON(id)]) } catch { loggingOut.remove(id) }
        await reloadServers()
    }

    public func reloadService() async {
        if let r = try? await Core.shared.call("service.get") {
            service = r
            serviceChanged.emit(r)
        }
    }

    private func onServerState(_ p: JSON) {
        let id = p["server"].str
        // 比已套用的旧：丢掉（§4.4）
        if let q = p["seq"].int {
            if let cur = appliedSeq[id], q < cur { return }
            appliedSeq[id] = q
        }
        var patch: JSON = ["state": p["state"], "stage": p["stage"], "error": p["error"], "error_code": p["error_code"], "error_extra": p["error_extra"]]
        if !p["seq"].isNull { patch["seq"] = p["seq"] }
        if !p["user"].isNull { patch["user"] = p["user"] }
        guard let s = server(id) else {
            pendingState[id] = patch
            Task { await reloadServers() }
            return
        }
        let wasConnected = s.isConnected
        s.apply(patch)
        serversChanged.emit()
        if s.isConnected && !wasConnected {
            // 刚连上（重连或登录完成）：重新取服务器信息（bootstrap 里的工作空间）
            Task { await reloadServers() }
        } else if s.state == "auth_required" && loggingOut.remove(s.id) != nil {
            // 主动退出登录
        } else if wasConnected && s.state == "auth_required" && !s.isLocal {
            sessionExpired.emit(s.id)
        }
    }

    private func onServerEvent(_ p: JSON) {
        let sid = p["server"].str
        let t = p["t"].str
        let d = p["d"]
        if t == "health", let s = server(sid) {
            let ws = d["workspace_id"].str, cid = d["connection_id"].str
            if !ws.isEmpty, !cid.isEmpty {
                s.health[ws, default: [:]][cid] = ["status": d["status"], "latency_ms": d["latency_ms"], "error": d["error"]]
                healthChanged.emit((sid, ws))
            }
        }
        serverEvent.emit((sid, t, d))
    }

    public func setContext(server: String, ws: String) {
        if context?.server == server && context?.ws == ws { return }
        context = (server, ws)
        contextChanged.emit()
    }

    // MARK: 数据加载

    @discardableResult
    public func loadDrivers(_ server: String, force: Bool = false) async throws -> [DriverInfo] {
        guard let s = self.server(server) else { return [] }
        if !s.drivers.isEmpty && !force { return s.drivers }
        let r = try await API.get(server, "/drivers")
        s.drivers = r["drivers"].arrayValue.map(DriverInfo.init)
        return s.drivers
    }

    @discardableResult
    public func loadConns(_ server: String, _ ws: String, force: Bool = false) async throws -> [Conn] {
        guard let s = self.server(server) else { return [] }
        if let c = s.conns[ws], !force { return c }
        _ = try? await loadDrivers(server)
        let r = try await API.get(server, "/workspaces/\(ws)/connections")
        let list = r["connections"].arrayValue.map(Conn.init)
        s.conns[ws] = list
        s.folders[ws] = r["folders"].stringArray
        connsChanged.emit((server, ws))
        return list
    }

    /// 找连接：先查缓存，没有就加载该空间（或该服务器全部空间）的连接。
    public func findConn(_ server: String, _ id: String) async -> Conn? {
        guard let s = self.server(server) else { return nil }
        if let c = s.conn(id) { return c }
        for w in s.workspaces where s.conns[w.id] == nil {
            _ = try? await loadConns(server, w.id)
            if let c = s.conn(id) { return c }
        }
        return nil
    }

    public func loadHealth(_ server: String, _ ws: String) async {
        guard let s = self.server(server) else { return }
        guard let r = try? await API.get(server, "/workspaces/\(ws)/health") else { return }
        var out: [String: JSON] = [:]
        for it in r["connections"].arrayValue where it["enabled"].boolValue {
            out[it["connection_id"].str] = ["status": it["status"], "latency_ms": it["last_latency_ms"], "error": it["last_error"]]
        }
        s.health[ws] = out
        healthChanged.emit((server, ws))
    }

    /// 重新取服务器的 bootstrap（建、删工作空间之后）。
    public func refreshBootstrap(_ server: String) async {
        guard let s = self.server(server), let b = try? await API.get(server, "/bootstrap") else { return }
        s.apply(["bootstrap": b])
        serversChanged.emit()
    }
}
