namespace Lemi;

/// <summary>流式生成中的一次工具调用</summary>
internal sealed class DraftTool
{
    public string CallId = "", Name = "", Title = "", ArgsText = "", Status = "input", Text = "";
    public object? Args;
    public JObj? Data;
    public double? Duration;
}

/// <summary>正在流式生成的一步</summary>
internal sealed class Draft
{
    public string Id = "";
    public string Text = "";
    public string Reasoning = "";
    public readonly List<DraftTool> Tools = new();
}

internal sealed class SubAgent
{
    public string TaskId = "", Description = "", Type = "", Error = "";
    public bool Done, Ok;
    public readonly List<(string Name, string Title, string Status)> Steps = new();
}

/// <summary>渲染用的一项（与网页版 toItems / draftItems 相同的配对规则）</summary>
internal sealed record AgentItem(string Kind, string Key, string Text, JObj? Call = null, JObj? Result = null, bool Live = false, bool Steer = false, double At = 0);

/// <summary>
/// 智能体会话状态（spec §24.3–24.4、网页版 modules/agent/store）：会话列表、当前会话、消息、流式草稿、待处理的审批与提问、计划清单、用量。
/// 运行事件来自核心的 server.event（服务器 WebSocket 上的 run_event 原样转发）；断线续传用 agent.watch 登记关注的运行，
/// 核心补发漏掉的事件，这里按序号去重。
/// </summary>
internal sealed class AgentStore
{
    public readonly string Server;
    public readonly string Ws;
    public readonly Observable Changed = new();

    public List<JObj> Conversations = new();
    public bool ListLoaded;
    public string ConvId = "";
    public JObj? Conv;
    public List<JObj> Messages = new();
    public List<JObj> Todos = new();
    public JObj? Usage;
    public string Summary = "";
    public string RunId = "", RunState = "", RunError = "";
    public Draft? Draft;
    public List<JObj> Pending = new();
    public List<SubAgent> Subagents = new();
    public JObj? Notice;
    public JObj? Retrying;
    public bool Compacting;
    public List<string> QueuedTexts = new();
    public List<JObj> Models = new();
    public string DefaultModel = "";
    public bool Configured = true;
    public List<string> ModelErrors = new();
    public bool ModelsLoading;
    public bool Loading;
    public JObj LocalSettings = Json.O("model", "", "effort", "", "mode", "normal");
    private int lastSeq;
    /// <summary>还没订阅上就到了的运行事件（发送后 run_id 回来之前），按运行缓存</summary>
    private readonly Dictionary<string, List<JObj>> early = new();

    public bool Running => RunId.Length > 0 && RunState is not ("done" or "error" or "stopped");
    public JObj Settings => Conv?.ObjOrEmpty("settings") ?? LocalSettings;

    public AgentStore(string server, string ws)
    {
        Server = server;
        Ws = ws;
    }

    private void Notify() => Ui.Coalesce(Changed, Changed.Notify, System.Windows.Threading.DispatcherPriority.Render);

    // ---------- 模型与会话 ----------

    public async Task LoadModels()
    {
        if (ModelsLoading) return;
        ModelsLoading = true;
        Notify();
        try
        {
            var r = await Core.Get(Server, $"/workspaces/{Ws}/ai/models");
            Models = r.ArrOrEmpty("models").Objs().ToList();
            DefaultModel = r.Str("default");
            Configured = r.Bool("configured", true);
            ModelErrors = r.Strs("errors");
        }
        catch (Exception e) { ModelErrors = new List<string> { Errors.Text(e) }; }
        finally
        {
            ModelsLoading = false;
            Notify();
        }
    }

    public async Task LoadList()
    {
        var r = await Core.Get(Server, $"/workspaces/{Ws}/agent/conversations", Json.O("limit", "200"));
        Conversations = r.ArrOrEmpty("conversations").Objs().ToList();
        ListLoaded = true;
        Notify();
    }

    private void ResetView()
    {
        // 换会话时不再关注之前那一轮（还在运行的话核心照常转发，只是不再保证连续）
        if (RunId.Length > 0 && Running) _ = Core.Call("agent.unwatch", Json.O("server", Server, "run_id", RunId)).ContinueWith(_ => { }, TaskScheduler.Default);
        Messages = new List<JObj>();
        Todos = new List<JObj>();
        Usage = null;
        Summary = "";
        RunId = "";
        RunState = "";
        RunError = "";
        Draft = null;
        Pending = new List<JObj>();
        Subagents = new List<SubAgent>();
        Notice = null;
        Retrying = null;
        Compacting = false;
        QueuedTexts = new List<string>();
        lastSeq = 0;
    }

    public async Task Open(string id)
    {
        ResetView();
        ConvId = id;
        Conv = null;
        Notify();
        if (id.Length == 0) return;
        Loading = true;
        Notify();
        try
        {
            var r = await Core.Get(Server, $"/agent/conversations/{id}");
            if (ConvId != id) return;
            Conv = r.Obj("conversation");
            Messages = r.ArrOrEmpty("messages").Objs().ToList();
            Todos = r.ArrOrEmpty("todos").Objs().ToList();
            Summary = r.Str("summary");
            if (r.Has("context")) Usage = Json.O("context", r["context"], "limit", 0, "window", 0, "total", Conv?.Obj("usage"));
            if (r.Obj("active_run") is { } ar)
            {
                Pending = ar.ArrOrEmpty("pending").Objs().ToList();
                await Subscribe(ar.Str("id"), ar.Int("resume_from"));
            }
            UiState.Section("agent")[Server + "/" + Ws] = id;
            UiState.Changed();
        }
        finally
        {
            Loading = false;
            Notify();
        }
    }

    public async Task ReloadMessages()
    {
        var id = ConvId;
        if (id.Length == 0) return;
        var r = await Core.Get(Server, $"/agent/conversations/{id}");
        if (ConvId != id) return;
        Conv = r.Obj("conversation");
        Messages = r.ArrOrEmpty("messages").Objs().ToList();
        Todos = r.ArrOrEmpty("todos").Objs().ToList();
        Summary = r.Str("summary");
        Notify();
    }

    private void ScheduleReload(bool clearDraft)
    {
        var d = Draft;
        Ui.After(60, () => Ui.Run(async () =>
        {
            try { await ReloadMessages(); }
            catch { }
            if (clearDraft && Draft == d) Draft = null;
            Notify();
        }));
    }

    public void NewChat(bool forget = false)
    {
        ResetView();
        ConvId = "";
        Conv = null;
        if (forget)
        {
            UiState.Section("agent").Remove(Server + "/" + Ws);
            UiState.Changed();
        }
        Notify();
    }

    /// <summary>恢复这个空间上次打开的会话</summary>
    public async Task Restore()
    {
        if (ConvId.Length > 0) return;
        var id = UiState.Section("agent").Str(Server + "/" + Ws);
        if (id.Length == 0) return;
        try { await Open(id); }
        catch { NewChat(true); }
    }

    public async Task<JObj> Patch(string id, JObj body)
    {
        var r = await Core.Patch(Server, $"/agent/conversations/{id}", body);
        var c = r.Obj("conversation") ?? r;
        var i = Conversations.FindIndex(x => x.Str("id") == id);
        if (c.Num("archived_at") > 0) { if (i >= 0) Conversations.RemoveAt(i); }
        else if (i >= 0) Conversations[i] = c;
        if (Conv?.Str("id") == id) Conv = c;
        Notify();
        return c;
    }

    public async Task Remove(string id)
    {
        await Core.Delete(Server, $"/agent/conversations/{id}");
        Conversations.RemoveAll(c => c.Str("id") == id);
        if (ConvId == id) NewChat(true);
        Notify();
    }

    /// <summary>设置（模型、思考档位、计划模式）：还没有会话时先放本地</summary>
    public async Task SetSetting(string key, object? value)
    {
        if (Conv == null)
        {
            LocalSettings[key] = value;
            if (key == "model") LocalSettings["effort"] = "";
            Notify();
            return;
        }
        var s = Conv.ObjOrEmpty("settings").Clone();
        s[key] = value;
        if (key == "model") s["effort"] = "";
        await Patch(Conv.Str("id"), Json.O("settings", s));
    }

    // ---------- 发送与运行 ----------

    private static JObj ClientContext()
    {
        var wb = Workbench.Current;
        var tabs = new JArr((wb?.Tabs ?? new List<TabPage>()).Take(20).Select(t => (object?)t.ContextJson()));
        return Json.O("open_tabs", tabs, "active_tab", wb?.Active?.Id ?? "");
    }

    public async Task Send(string text, string delivery = "steer")
    {
        var s = Settings;
        var id = ConvId;
        if (id.Length == 0)
        {
            var r0 = await Core.Post(Server, $"/workspaces/{Ws}/agent/conversations", Json.O("settings", Json.O("model", s.Str("model"), "effort", s.Str("effort"), "mode", s.Str("mode", "normal"))));
            Conv = r0.Obj("conversation");
            ConvId = id = Conv?.Str("id") ?? "";
            if (Conv != null) Conversations.Insert(0, Conv);
            UiState.Section("agent")[Server + "/" + Ws] = id;
            UiState.Changed();
        }
        var body = Json.O("text", text, "delivery", delivery, "mode", s.Str("mode", "normal"), "context", ClientContext());
        if (s.Str("model").Length > 0) body["model"] = s.Str("model");
        if (s.Str("effort").Length > 0) body["effort"] = s.Str("effort");
        var r = await Core.Post(Server, $"/agent/conversations/{id}/messages", body);
        if (r.Obj("message") is { } m && Messages.All(x => x.Str("id") != m.Str("id"))) Messages.Add(m);
        if (r.Bool("steered") || r.Bool("queued"))
        {
            QueuedTexts.Add(text);
            Notify();
            return;
        }
        var runId = r.Str("run_id");
        if (runId.Length > 0 && runId != RunId) await Subscribe(runId, 0);
        var i = Conversations.FindIndex(c => c.Str("id") == id);
        if (i > 0)
        {
            var c = Conversations[i];
            Conversations.RemoveAt(i);
            Conversations.Insert(0, c);
        }
        Notify();
    }

    public async Task Stop()
    {
        if (RunId.Length > 0) await Core.Post(Server, $"/agent/runs/{RunId}/stop");
    }

    public async Task Respond(string id, string reply, string message = "", JArr? answers = null)
    {
        if (RunId.Length == 0) return;
        var body = Json.O("id", id, "reply", reply, "message", message);
        if (answers != null) body["answers"] = answers;
        await Core.Post(Server, $"/agent/runs/{RunId}/respond", body);
        Pending.RemoveAll(p => p.Str("id") == id);
        Notify();
    }

    /// <summary>关注一个运行：登记 agent.watch（核心断线重连后补发漏掉的事件），并回放已经先到的事件</summary>
    public async Task Subscribe(string runId, int after)
    {
        RunId = runId;
        RunState = "running";
        RunError = "";
        lastSeq = after;
        if (early.TryGetValue(runId, out var buffered))
        {
            early.Remove(runId);
            foreach (var ev in buffered.OrderBy(e => e.Int("seq"))) Handle(ev);
        }
        try { await Core.Call("agent.watch", Json.O("server", Server, "run_id", runId, "after", after, "conversation_id", ConvId)); }
        catch (Exception e) { Log.Info("agent.watch 不可用：" + e.Message); }
        Notify();
    }

    /// <summary>server.event 里的 run_event</summary>
    public void OnRunEvent(JObj d)
    {
        var runId = d.Str("run_id");
        var conv = d.Str("conversation_id");
        if (conv.Length > 0 && conv != ConvId) return;
        if (d.Str("type") == "title" && runId.Length == 0)
        {
            SetTitle(d.ObjOrEmpty("data").Str("title"));
            return;
        }
        if (runId != RunId)
        {
            // 别处发起的新一轮（另一台设备、排队的消息）
            if (d.Str("type") == "run_start" && !Running && conv == ConvId && ConvId.Length > 0) Ui.Run(() => Subscribe(runId, 0));
            else
            {
                if (!early.TryGetValue(runId, out var list)) early[runId] = list = new List<JObj>();
                if (list.Count < 2000) list.Add(d);
                while (early.Count > 4) early.Remove(early.Keys.First());
            }
            return;
        }
        Handle(d);
    }

    private void SetTitle(string title)
    {
        if (Conv != null) Conv["title"] = title;
        var c = Conversations.FirstOrDefault(x => x.Str("id") == ConvId);
        if (c != null) c["title"] = title;
        Notify();
    }

    private DraftTool? Tool(string callId) => Draft?.Tools.FirstOrDefault(t => t.CallId == callId);

    private Draft EnsureDraft(string id = "")
    {
        Draft ??= new Draft { Id = id.Length > 0 ? id : "d" + DateTime.UtcNow.Ticks };
        return Draft;
    }

    private void Handle(JObj ev)
    {
        var seq = ev.Int("seq");
        if (seq <= lastSeq) return;
        lastSeq = seq;
        var d = ev.ObjOrEmpty("data");
        switch (ev.Str("type"))
        {
            case "run_start":
                RunState = "running";
                break;
            case "user_message":
                if (d.Str("id").Length > 0 && Messages.All(m => m.Str("id") != d.Str("id")))
                {
                    Messages.Add(d);
                    var txt = string.Concat(d.ArrOrEmpty("parts").Objs().Select(p => p.Str("text")));
                    QueuedTexts.RemoveAll(q => q == txt);
                }
                break;
            case "step_start":
                Retrying = null;
                Draft = new Draft { Id = "d" + seq };
                break;
            case "assistant_start":
                EnsureDraft(d.Str("id"));
                break;
            case "text":
                EnsureDraft().Text += d.Str("text");
                Retrying = null;
                break;
            case "reasoning":
                EnsureDraft().Reasoning += d.Str("text");
                break;
            case "tool_input_start":
                EnsureDraft().Tools.Add(new DraftTool { CallId = d.Str("call_id"), Name = d.Str("name"), Title = d.Str("title"), Status = "input" });
                break;
            case "tool_input_delta":
                if (Tool(d.Str("call_id")) is { } ti) ti.ArgsText += d.Str("text");
                break;
            case "tool_call":
            {
                var t = Tool(d.Str("call_id"));
                if (t == null)
                {
                    t = new DraftTool { CallId = d.Str("call_id") };
                    EnsureDraft().Tools.Add(t);
                }
                t.Name = d.Str("name");
                t.Title = d.Str("title");
                t.Args = d["args"];
                t.Status = "pending";
                break;
            }
            case "tool_running":
                if (Tool(d.Str("call_id")) is { } tr) tr.Status = "running";
                break;
            case "tool_result":
                if (Tool(d.Str("call_id")) is { } tres)
                {
                    tres.Status = d.Str("status", "done");
                    tres.Text = d.Str("text");
                    tres.Data = d.Obj("data");
                    tres.Duration = d.Has("duration") ? d.Num("duration") : null;
                }
                break;
            case "step_reset":
                Draft = new Draft { Id = "d" + seq };
                break;
            case "retry":
                Retrying = d;
                break;
            case "message_saved":
                if (d.Str("role") == "tool" || d.Str("role") == "assistant" && (Draft?.Tools.Count ?? 0) == 0) ScheduleReload(true);
                else if (d.Str("role") == "user") ScheduleReload(false);
                break;
            case "usage":
                Usage = d;
                if (Conv != null && d.Obj("total") is { } total) Conv["usage"] = total;
                break;
            case "approval":
            case "question":
            case "doom_loop":
                if (Pending.All(p => p.Str("id") != d.Str("id"))) Pending.Add(d);
                break;
            case "interaction_done":
                Pending.RemoveAll(p => p.Str("id") == d.Str("id"));
                break;
            case "todos":
                Todos = d.ArrOrEmpty("todos").Objs().ToList();
                break;
            case "compaction_start":
                Compacting = true;
                break;
            case "compaction_done":
                Compacting = false;
                if (d.Bool("ok")) Notice = Json.O("level", "info", "text", "compacted");
                break;
            case "subagent_start":
                Subagents.Add(new SubAgent { TaskId = d.Str("task_id"), Description = d.Str("description"), Type = d.Str("type") });
                break;
            case "subagent_event":
            {
                var s = Subagents.FirstOrDefault(x => x.TaskId == d.Str("task_id"));
                var dd = d.ObjOrEmpty("data");
                if (s != null && d.Str("type") == "tool_call") s.Steps.Add((dd.Str("name"), dd.Str("title"), ""));
                else if (s != null && d.Str("type") == "tool_result")
                {
                    var i = s.Steps.FindLastIndex(x => x.Name == dd.Str("name") && x.Status.Length == 0);
                    if (i >= 0) s.Steps[i] = (s.Steps[i].Name, s.Steps[i].Title, dd.Str("status", "done"));
                }
                break;
            }
            case "subagent_done":
                if (Subagents.FirstOrDefault(x => x.TaskId == d.Str("task_id")) is { } sd)
                {
                    sd.Done = true;
                    sd.Ok = d.Bool("ok");
                    sd.Error = d.Str("error");
                }
                break;
            case "notice":
                Notice = d;
                break;
            case "title":
                SetTitle(d.Str("title"));
                break;
            case "next_run":
                if (d.Str("run_id").Length > 0) Ui.Post(() => Ui.Run(() => Subscribe(d.Str("run_id"), 0)));
                break;
            case "run_done":
                RunState = d.Str("status", "done");
                RunError = RunState == "error" ? d.Str("error") : "";
                Retrying = null;
                Compacting = false;
                Pending.Clear();
                ScheduleReload(true);
                Ui.Run(LoadList);
                break;
        }
        Notify();
    }

    // ---------- 渲染项 ----------

    public List<AgentItem> Items()
    {
        var results = new Dictionary<string, JObj>();
        foreach (var m in Messages.Where(m => m.Str("role") == "tool"))
            foreach (var p in m.ArrOrEmpty("parts").Objs().Where(p => p.Str("type") == "tool_result" && p.Str("call_id").Length > 0)) results[p.Str("call_id")] = p;
        var outList = new List<AgentItem>();
        foreach (var m in Messages)
        {
            var role = m.Str("role");
            var parts = m.ArrOrEmpty("parts").Objs().ToList();
            if (role == "user")
            {
                var text = string.Join("\n", parts.Where(p => p.Str("type") == "text").Select(p => p.Str("text")));
                if (text.Trim().Length > 0) outList.Add(new AgentItem("user", m.Str("id"), text, Steer: m.ObjOrEmpty("meta").Bool("steer"), At: m.Num("created_at")));
                continue;
            }
            if (role != "assistant") continue;
            for (var i = 0; i < parts.Count; i++)
            {
                var p = parts[i];
                var key = m.Str("id") + ":" + i;
                switch (p.Str("type"))
                {
                    case "text" when p.Str("status") == "error":
                        outList.Add(new AgentItem("error", key, p.ObjOrEmpty("data").Str("error", p.Str("text"))));
                        break;
                    case "text" when p.Str("text").Trim().Length > 0:
                        outList.Add(new AgentItem("text", key, p.Str("text")));
                        break;
                    case "reasoning" when p.Str("text").Trim().Length > 0:
                        outList.Add(new AgentItem("reasoning", key, p.Str("text")));
                        break;
                    // 计划清单（todo_write）显示在面板顶部的待办里，不单独出卡片（同网页版 MessageList 的 HIDDEN_TOOLS）
                    case "tool_call" when p.Str("call_id").Length > 0 && p.Str("name") != "todo_write":
                    {
                        results.TryGetValue(p.Str("call_id"), out var r);
                        var call = Json.O("call_id", p.Str("call_id"), "name", p.Str("name"), "title", p.Str("title"), "args", p["args"]);
                        var res = r == null ? null : Json.O("status", r.Str("status", r.Bool("is_error") ? "error" : "done"), "text", r.Str("text"), "data", r["data"], "duration", r["duration"]);
                        outList.Add(new AgentItem("tool", p.Str("call_id"), "", call, res));
                        break;
                    }
                }
            }
        }
        if (Draft is { } d)
        {
            if (d.Reasoning.Trim().Length > 0) outList.Add(new AgentItem("reasoning", d.Id + ":r", d.Reasoning, Live: true));
            if (d.Text.Trim().Length > 0) outList.Add(new AgentItem("text", d.Id + ":t", d.Text, Live: true));
            foreach (var t in d.Tools.Where(t => t.Name != "todo_write"))
            {
                var done = t.Status is "done" or "error" or "denied" or "interrupted" or "skipped" or "lost";
                var call = Json.O("call_id", t.CallId, "name", t.Name, "title", t.Title, "args", t.Args, "args_text", t.ArgsText);
                var res = done ? Json.O("status", t.Status, "text", t.Text, "data", t.Data, "duration", t.Duration) : Json.O("status", t.Status);
                outList.Add(new AgentItem("tool", t.CallId, "", call, res, Live: !done));
            }
        }
        return outList;
    }
}
