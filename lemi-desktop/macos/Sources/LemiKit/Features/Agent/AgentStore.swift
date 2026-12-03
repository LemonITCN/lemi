import Foundation

/// 正在流式生成的一步。
final class DraftTool {
    let callID: String
    var name: String, title: String
    var argsText = ""
    var args: JSON = .null
    var status = "input"
    var text = ""
    var data: JSON = .null
    var duration: Int?
    init(callID: String, name: String, title: String, status: String) { self.callID = callID; self.name = name; self.title = title; self.status = status }
}

final class AgentDraft {
    let id: String
    var text = "", reasoning = ""
    var tools: [DraftTool] = []
    init(id: String) { self.id = id }
}

/// 渲染用的一项（网页版 types.ts 的 Item）。
enum AgentItem {
    case user(key: String, text: String, steer: Bool)
    case text(key: String, text: String)
    case reasoning(key: String, text: String, live: Bool)
    case tool(key: String, call: JSON, result: JSON?)
    case error(key: String, text: String)

    var key: String {
        switch self {
        case .user(let k, _, _), .text(let k, _), .reasoning(let k, _, _), .tool(let k, _, _), .error(let k, _): return k
        }
    }
}

/// 一个工作空间的智能体状态：会话列表、当前会话、消息、流式草稿、待处理的审批与提问、计划清单、用量（网页版 modules/agent/store.ts）。
/// 运行事件经核心转发的 server.event（run_event）到达；核心在 WebSocket 重连后按 agent.watch 登记的序号补发漏掉的事件。
final class AgentStore {
    let server: String, ws: String
    var conversations: [JSON] = []
    var listLoaded = false
    var convID = ""
    var conv: JSON = .null
    var messages: [JSON] = []
    var todos: [JSON] = []
    var usage: JSON = .null
    var summary = ""
    var runID = "", runState = "", runError = ""
    var draft: AgentDraft?
    var pending: [JSON] = []
    var subagents: [JSON] = []
    var notice: String?
    var retrying: JSON?
    var compacting = false
    var queuedTexts: [String] = []
    var models: [JSON] = []
    var defaultModel = ""
    var configured = true
    var modelErrors: [String] = []
    var modelsLoading = false
    var loading = false
    /// 新会话还没创建时，设置先放在本地
    var localSettings: JSON = ["model": "", "effort": "", "mode": "normal"]
    private var lastSeq = 0
    let changed = Signal<Void>()
    private let reload = Debouncer(ms: 60)

    init(server: String, ws: String) { self.server = server; self.ws = ws }

    var running: Bool { !runID.isEmpty && !["done", "error", "stopped"].contains(runState) }
    var settings: JSON { conv.isNull ? localSettings : conv["settings"] }

    private func emit() { changed.emit() }

    // MARK: 模型与会话

    func loadModels() async {
        guard !modelsLoading else { return }
        modelsLoading = true
        defer { modelsLoading = false; emit() }
        do {
            let r = try await API.get(server, "/workspaces/\(ws)/ai/models")
            models = r["models"].arrayValue
            defaultModel = r["default"].str
            configured = r["configured"].boolValue
            modelErrors = r["errors"].stringArray
        } catch { modelErrors = [errorText(error)] }
    }

    func loadList() async {
        guard let r = try? await API.get(server, "/workspaces/\(ws)/agent/conversations", ["limit": "200"]) else { return }
        conversations = r["conversations"].arrayValue
        listLoaded = true
        emit()
    }

    private func resetView() {
        messages = []; todos = []; usage = .null; summary = ""; runID = ""; runState = ""; runError = ""
        draft = nil; pending = []; subagents = []; notice = nil; retrying = nil; compacting = false; queuedTexts = []; lastSeq = 0
    }

    /// 打开会话；有正在执行的一轮时从当前这一步开头续传。
    func open(_ id: String) async {
        resetView()
        convID = id
        conv = .null
        emit()
        guard !id.isEmpty else { return }
        loading = true
        defer { loading = false; emit() }
        do {
            let r = try await API.get(server, "/agent/conversations/\(id)")
            guard convID == id else { return }
            conv = r["conversation"]
            messages = r["messages"].arrayValue
            todos = r["todos"].arrayValue
            summary = r["summary"].str
            if !r["context"].isNull { usage = ["context": r["context"], "limit": 0, "window": 0, "total": conv["usage"]] }
            let ar = r["active_run"]
            if ar.isObject {
                pending = ar["pending"].arrayValue
                await subscribe(ar["id"].str, after: ar["resume_from"].intValue)
            }
            var last = ClientSettings.shared.ui("agent_last")
            if !last.isObject { last = [:] }
            last["\(server)/\(ws)"] = JSON(id)
            ClientSettings.shared.setUI("agent_last", last)
        } catch {
            runError = errorText(error)
        }
    }

    func restore() async {
        guard convID.isEmpty else { return }
        let id = ClientSettings.shared.ui("agent_last")["\(server)/\(ws)"].str
        if !id.isEmpty { await open(id) }
    }

    private func reloadMessages(clearDraft: Bool) {
        let d = draft
        reload.call { [weak self] in
            guard let self else { return }
            let id = self.convID
            Task { @MainActor in
                if let r = try? await API.get(self.server, "/agent/conversations/\(id)"), self.convID == id {
                    self.conv = r["conversation"]
                    self.messages = r["messages"].arrayValue
                    self.todos = r["todos"].arrayValue
                    self.summary = r["summary"].str
                }
                if clearDraft && self.draft === d { self.draft = nil }
                self.emit()
            }
        }
    }

    func newChat() {
        resetView()
        convID = ""
        conv = .null
        emit()
    }

    func create(_ s: JSON) async throws -> JSON {
        let r = try await API.post(server, "/workspaces/\(ws)/agent/conversations", ["settings": s])
        let c = r["conversation"]
        conversations.insert(c, at: 0)
        return c
    }

    func patch(_ id: String, _ body: JSON) async throws {
        let r = try await API.patch(server, "/agent/conversations/\(id)", body)
        let c = r["conversation"]
        if let i = conversations.firstIndex(where: { $0["id"].str == id }) {
            if !c["archived_at"].isNull && c["archived_at"].intValue > 0 { conversations.remove(at: i) } else { conversations[i] = c }
        }
        if convID == id { conv = c }
        emit()
    }

    func remove(_ id: String) async throws {
        _ = try await API.del(server, "/agent/conversations/\(id)")
        conversations.removeAll { $0["id"].str == id }
        if convID == id { newChat() }
        emit()
    }

    /// 设置（模型、思考档位、计划模式）：新会话还没创建时只改本地。
    func setSetting(_ patch: JSON) async {
        if conv.isNull {
            for (k, v) in patch.object?.pairs ?? [] { localSettings[k] = v }
            emit()
            return
        }
        var s = conv["settings"]
        for (k, v) in patch.object?.pairs ?? [] { s[k] = v }
        do { try await self.patch(convID, ["settings": s]) } catch { Toast.error(error) }
    }

    // MARK: 发送与运行

    private func clientContext() -> JSON {
        let tm = TabManager.shared
        let tabs: [JSON] = tm.tabs.filter { $0.server == server }.prefix(20).map { t in
            ["id": JSON(t.id), "kind": JSON(t.kind), "connection_id": JSON(t.connectionId), "db": JSON(t.params["database"].str),
             "table": JSON(t.params["table"].str), "title": JSON(t.title)]
        }
        return ["open_tabs": .array(tabs), "active_tab": JSON(tm.active?.server == server ? tm.activeID ?? "" : "")]
    }

    func send(_ text: String, delivery: String = "steer") async throws {
        var id = convID
        let s = settings
        if id.isEmpty {
            let c = try await create(["model": s["model"], "effort": s["effort"], "mode": JSON(s["mode"].string ?? "normal")])
            id = c["id"].str
            convID = id
            conv = c
        }
        var body: JSON = ["text": JSON(text), "delivery": JSON(delivery), "mode": JSON(s["mode"].string ?? "normal"), "context": clientContext()]
        if !s["model"].str.isEmpty { body["model"] = s["model"] }
        if !s["effort"].str.isEmpty { body["effort"] = s["effort"] }
        let r = try await API.post(server, "/agent/conversations/\(id)/messages", body)
        if r["message"].isObject, !messages.contains(where: { $0["id"].str == r["message"]["id"].str }) { messages.append(r["message"]) }
        if r["steered"].boolValue || r["queued"].boolValue {
            queuedTexts.append(text)
            emit()
            return
        }
        if let rid = r["run_id"].string, rid != runID { await subscribe(rid, after: 0) }
        if let i = conversations.firstIndex(where: { $0["id"].str == id }), i > 0 { conversations.insert(conversations.remove(at: i), at: 0) }
        emit()
    }

    func stop() async {
        guard !runID.isEmpty else { return }
        do { _ = try await API.post(server, "/agent/runs/\(runID)/stop") } catch { Toast.error(error) }
    }

    func respond(_ id: String, reply: String, message: String = "", answers: JSON? = nil) async throws {
        guard !runID.isEmpty else { return }
        var body: JSON = ["id": JSON(id), "reply": JSON(reply), "message": JSON(message)]
        if let a = answers { body["answers"] = a }
        _ = try await API.post(server, "/agent/runs/\(runID)/respond", body)
        pending.removeAll { $0["id"].str == id }
        emit()
    }

    /// 登记关注这一轮：核心在 WebSocket 重连后按序号补发漏掉的事件（docs/desktop.md §4.6 agent.watch）。
    private func subscribe(_ id: String, after: Int) async {
        runID = id
        runState = "running"
        runError = ""
        lastSeq = after
        emit()
        _ = try? await Core.shared.call("agent.watch", ["server": JSON(server), "run_id": JSON(id), "after": JSON(after)])
    }

    private func tool(_ callID: String) -> DraftTool? { draft?.tools.first { $0.callID == callID } }
    private func ensureDraft(_ id: String = "") -> AgentDraft {
        if let d = draft { return d }
        let d = AgentDraft(id: id.isEmpty ? "d\(Int(Date().timeIntervalSince1970 * 1000))" : id)
        draft = d
        return d
    }

    /// 处理 server.event 里的 run_event：{run_id, conversation_id, seq, type, data}
    func handleRunEvent(_ e: JSON) {
        let rid = e["run_id"].str
        if e["conversation_id"].str != convID { return }
        if e["type"].str == "run_start", rid != runID, !rid.isEmpty, !running {
            Task { await subscribe(rid, after: 0) }
        }
        guard rid == runID else {
            if e["type"].str == "title", conv.isObject { conv["title"] = e["data"]["title"]; emit() }
            return
        }
        let seq = e["seq"].intValue
        if seq > 0 && seq <= lastSeq { return }
        if seq > 0 { lastSeq = seq }
        let d = e["data"]
        switch e["type"].str {
        case "run_start": runState = "running"
        case "user_message":
            if d["id"].isString, !messages.contains(where: { $0["id"].str == d["id"].str }) {
                messages.append(d)
                let txt = d["parts"].arrayValue.map { $0["text"].str }.joined()
                queuedTexts.removeAll { $0 == txt }
            }
        case "step_start":
            retrying = nil
            draft = AgentDraft(id: "d\(seq)")
        case "assistant_start": _ = ensureDraft(d["id"].str)
        case "text": ensureDraft().text += d["text"].str; retrying = nil
        case "reasoning": ensureDraft().reasoning += d["text"].str
        case "tool_input_start":
            ensureDraft().tools.append(DraftTool(callID: d["call_id"].str, name: d["name"].str, title: d["title"].str, status: "input"))
        case "tool_input_delta": tool(d["call_id"].str)?.argsText += d["text"].str
        case "tool_call":
            let t = tool(d["call_id"].str) ?? { let x = DraftTool(callID: d["call_id"].str, name: d["name"].str, title: d["title"].str, status: "pending"); ensureDraft().tools.append(x); return x }()
            t.name = d["name"].str; t.title = d["title"].str; t.args = d["args"]; t.status = "pending"
        case "tool_running": tool(d["call_id"].str)?.status = "running"
        case "tool_result":
            if let t = tool(d["call_id"].str) { t.status = d["status"].str; t.text = d["text"].str; t.data = d["data"]; t.duration = d["duration"].int }
        case "step_reset": draft = AgentDraft(id: "d\(seq)")
        case "retry": retrying = d
        case "message_saved":
            if d["role"].str == "tool" || (d["role"].str == "assistant" && (draft?.tools.isEmpty ?? true)) { reloadMessages(clearDraft: true) } else if d["role"].str == "user" { reloadMessages(clearDraft: false) }
        case "usage":
            usage = d
            if conv.isObject, !d["total"].isNull { conv["usage"] = d["total"] }
        case "approval", "question", "doom_loop":
            if !pending.contains(where: { $0["id"].str == d["id"].str }) { pending.append(d) }
        case "interaction_done": pending.removeAll { $0["id"].str == d["id"].str }
        case "todos": todos = d["todos"].arrayValue
        case "compaction_start": compacting = true
        case "compaction_done": compacting = false; if d["ok"].boolValue { notice = tr("agent.compacted") }
        case "subagent_start":
            subagents.append(["task_id": d["task_id"], "description": d["description"], "type": d["type"], "done": false, "steps": []])
        case "subagent_event":
            if let i = subagents.firstIndex(where: { $0["task_id"].str == d["task_id"].str }), d["type"].str == "tool_call" {
                var steps = subagents[i]["steps"].arrayValue
                steps.append(["name": d["data"]["name"], "title": d["data"]["title"]])
                subagents[i]["steps"] = .array(steps)
            }
        case "subagent_done":
            if let i = subagents.firstIndex(where: { $0["task_id"].str == d["task_id"].str }) { subagents[i]["done"] = true; subagents[i]["ok"] = d["ok"] }
        case "notice": notice = d["text"].str
        case "title":
            if conv.isObject { conv["title"] = d["title"] }
            if let i = conversations.firstIndex(where: { $0["id"].str == convID }) { conversations[i]["title"] = d["title"] }
        case "next_run":
            if let r = d["run_id"].string { Task { await subscribe(r, after: 0) } }
        case "run_done":
            runState = d["status"].str
            runError = d["status"].str == "error" ? d["error"].str : ""
            retrying = nil
            compacting = false
            pending = []
            reloadMessages(clearDraft: true)
            Task { await loadList() }
        default: break
        }
        emit()
    }

    // MARK: 渲染项

    /// 存储的消息转成渲染项：工具调用与其结果配对；再接上流式草稿。
    var items: [AgentItem] {
        var out = Self.items(messages: messages)
        if let d = draft {
            if !d.reasoning.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { out.append(.reasoning(key: d.id + ":r", text: d.reasoning, live: true)) }
            if !d.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { out.append(.text(key: d.id + ":t", text: d.text)) }
            for t in d.tools {
                let done = ["done", "error", "denied", "interrupted", "skipped", "lost"].contains(t.status)
                let call: JSON = ["call_id": JSON(t.callID), "name": JSON(t.name), "title": JSON(t.title), "args": t.args, "args_text": JSON(t.argsText)]
                let res: JSON = done ? ["status": JSON(t.status), "text": JSON(t.text), "data": t.data, "duration": t.duration.map { JSON($0) } ?? .null] : ["status": JSON(t.status)]
                out.append(.tool(key: t.callID, call: call, result: res))
            }
        }
        return out
    }

    /// 存储的消息转成渲染项（定时任务的运行记录也用它显示完整对话）
    static func items(messages: [JSON]) -> [AgentItem] {
        var results: [String: JSON] = [:]
        for m in messages where m["role"].str == "tool" {
            for p in m["parts"].arrayValue where p["type"].str == "tool_result" { results[p["call_id"].str] = p }
        }
        var out: [AgentItem] = []
        for m in messages {
            let role = m["role"].str
            if role == "user" {
                let text = m["parts"].arrayValue.filter { $0["type"].str == "text" }.map { $0["text"].str }.joined(separator: "\n")
                if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { out.append(.user(key: m["id"].str, text: text, steer: m["meta"]["steer"].boolValue)) }
                continue
            }
            guard role == "assistant" else { continue }
            for (i, p) in m["parts"].arrayValue.enumerated() {
                let key = m["id"].str + ":" + String(i)
                switch p["type"].str {
                case "text":
                    if p["status"].str == "error" { out.append(.error(key: key, text: p["data"]["error"].str)) } else if !p["text"].str.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { out.append(.text(key: key, text: p["text"].str)) }
                case "reasoning":
                    if !p["text"].str.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { out.append(.reasoning(key: key, text: p["text"].str, live: false)) }
                case "tool_call":
                    let cid = p["call_id"].str
                    guard !cid.isEmpty else { continue }
                    let call: JSON = ["call_id": JSON(cid), "name": p["name"], "title": p["title"], "args": p["args"]]
                    var res: JSON?
                    if let r = results[cid] {
                        res = ["status": JSON(r["status"].string ?? (r["is_error"].boolValue ? "error" : "done")), "text": r["text"], "data": r["data"], "duration": r["duration"], "is_error": r["is_error"]]
                    }
                    out.append(.tool(key: cid, call: call, result: res))
                default: break
                }
            }
        }
        return out
    }
}

/// 把核心转发的服务器事件分给各工作空间的智能体状态，并执行浏览器端工具调用。
final class AgentHub {
    static let shared = AgentHub()
    private var stores: [String: AgentStore] = [:]

    private init() {
        Store.shared.serverEvent.on(self) { [weak self] (server, t, d) in
            switch t {
            case "run_event":
                for s in self?.stores.values.filter({ $0.server == server }) ?? [] { s.handleRunEvent(d) }
            case "client_call":
                WorkspaceTools.handle(server: server, call: d)
            case "notice":
                if let text = d["text"].string ?? d["message"].string { Toast.show(text, kind: d["level"].str == "error" ? "error" : "info") }
            default: break
            }
        }
    }

    func store(server: String, ws: String) -> AgentStore {
        let k = server + "/" + ws
        if let s = stores[k] { return s }
        let s = AgentStore(server: server, ws: ws)
        stores[k] = s
        return s
    }

    var runningCount: Int { stores.values.filter { $0.running }.count }
}
