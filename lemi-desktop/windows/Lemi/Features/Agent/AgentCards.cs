using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 工具调用卡片（网页版 ToolCard）：一行摘要（状态、工具名、参数要点、耗时），展开看 SQL、结果表、图表、Mermaid、报告、子任务结论；
/// 有 SQL 的可在工作区打开。图表、图、报告类工具完成后默认展开。
/// </summary>
internal sealed class ToolCard : Border
{
    private static readonly Dictionary<string, string> Icons = new()
    {
        ["list_connections"] = "server", ["list_databases"] = "database", ["list_tables"] = "table", ["describe_tables"] = "columns", ["search_schema"] = "search",
        ["run_query"] = "play", ["read_result"] = "table", ["explain_query"] = "explain", ["execute_sql"] = "edit", ["create_chart"] = "chart",
        ["create_diagram"] = "flowchart", ["er_diagram"] = "erd", ["report_write"] = "report", ["report_read"] = "report", ["workspace_open_table"] = "table",
        ["workspace_run_sql"] = "terminal", ["workspace_update_view"] = "filter", ["workspace_read_view"] = "eye", ["list_backups"] = "archive",
        ["backup_status"] = "archive", ["health_status"] = "pulse", ["task"] = "robot", ["ask_user"] = "question", ["todo_write"] = "list-check",
    };

    private readonly AgentStore st;
    private JObj call;
    private JObj? result;
    private bool open;
    private bool userToggled;
    private readonly Region view;

    public ToolCard(AgentStore st, JObj call, JObj? result)
    {
        this.st = st;
        this.call = call;
        this.result = result;
        Margin = new Thickness(0, 0, 0, 6);
        CornerRadius = new CornerRadius(6);
        BorderThickness = new Thickness(1);
        SetResourceReference(BorderBrushProperty, TK.Border);
        view = new Region(Build);
        Child = view;
    }

    public void Set(JObj c, JObj? r)
    {
        call = c;
        result = r;
        view.Refresh();
    }

    private string ToolName => call.Str("name");
    private string Status => result?.Str("status", "pending") ?? "pending";
    private bool Busy => Status is "input" or "pending" or "running";
    private bool Rich => ToolName is "create_chart" or "create_diagram" or "er_diagram" or "report_write";

    private JObj Args
    {
        get
        {
            if (call["args"] is JObj a) return a;
            var text = call.Str("args_text");
            return text.Length > 0 && Json.TryParse(text, out var v) && v is JObj o ? o : new JObj();
        }
    }

    private string Brief()
    {
        var a = Args;
        string Clip(string s) => s.Replace('\n', ' ').Replace('\r', ' ').Trim() is var t && t.Length > 120 ? t.Substring(0, 120) : s.Replace('\n', ' ').Trim();
        return ToolName switch
        {
            "run_query" or "execute_sql" or "explain_query" or "workspace_run_sql" => Clip(a.Str("title", a.Str("sql", a.Str("query", call.Str("args_text"))))),
            "describe_tables" => string.Join(" · ", new[] { a.Str("db"), string.Join(", ", a.Strs("tables")) }.Where(x => x.Length > 0)),
            "list_tables" => string.Join(" · ", new[] { a.Str("db"), a.Str("pattern") }.Where(x => x.Length > 0)),
            "search_schema" => a.Str("query"),
            "create_chart" or "create_diagram" or "report_write" => a.Str("title"),
            "er_diagram" => a.Str("db"),
            "task" => a.Str("description"),
            "workspace_open_table" => string.Join(".", new[] { a.Str("db"), a.Str("table") }.Where(x => x.Length > 0)),
            "read_result" => a.Str("result_id"),
            _ => "",
        };
    }

    private string StatusText() => Status switch
    {
        "input" => L.T("agent.tool.writing"),
        "pending" or "running" => L.T("agent.tool.running"),
        "denied" => L.T("agent.tool.denied"),
        "interrupted" => L.T("agent.tool.interrupted"),
        "skipped" => L.T("agent.tool.skipped"),
        "lost" => L.T("agent.tool.lost"),
        "error" => L.T("agent.tool.failed"),
        _ => result?.Has("duration") == true && result["duration"] != null ? Fmt.Ms(result.Num("duration")) : "",
    };

    private UIElement Build()
    {
        var expanded = userToggled ? open : Rich && Status == "done";
        UIElement statusIcon = Busy ? K.Spin(11) : Status switch
        {
            "done" => K.Icon("check", 12, TK.Success),
            "denied" or "skipped" => K.Icon("minus", 12, TK.Text3),
            _ => K.Icon("close", 12, TK.Danger),
        };
        var title = K.Text(call.Str("title", ToolName), 12, TK.Text, FontWeights.SemiBold);
        var brief = K.Text(Brief(), 12, TK.Text3);
        var head = new Btn
        {
            Padding = new Thickness(8, 5, 8, 5), CornerRadius = new CornerRadius(5),
            Child = K.Row(6, statusIcon, K.Icon(Icons.TryGetValue(ToolName, out var ic) ? ic : "plug", 13, TK.Text2), title, K.Grow(brief), K.Faint(StatusText(), 11),
                K.Icon(expanded ? "chevron-up" : "chevron-down", 11, TK.Text3)),
        };
        head.Click += () => { open = !expanded; userToggled = true; view.Refresh(); };
        if (!expanded) return head;
        return K.Col(0, head, K.HLine(), K.Margin(Body(), 10, 8, 10, 10));
    }

    private FrameworkElement Body()
    {
        var a = Args;
        var data = result?.Obj("data") ?? new JObj();
        var col = K.Col(8);
        var sql = a.Str("sql", a.Str("query"));
        if (sql.Length > 0)
        {
            var conn = AppState.Conn(st.Server, a.Str("connection_id", data.Str("connection_id")));
            col.Children.Add(SqlBlock(sql, conn?.Language ?? "sql:mysql"));
            if (conn != null && ToolName is "run_query" or "execute_sql" or "explain_query")
                col.Children.Add(K.Left(K.Link(L.T("agent.openInWorkspace"), () => MainWindow.OpenConsole(conn, a.Str("db", data.Str("db")), "", sql, fromAI: true))));
        }
        if (ToolName == "execute_sql" && a.Str("reason").Length > 0) col.Children.Add(K.Text(a.Str("reason"), 12, TK.Text2, wrap: true));
        if (Busy) return col;
        switch (ToolName)
        {
            case "run_query" or "read_result" when data.Arr("columns") is { Count: > 0 }:
            {
                var g = new DataGridView();
                var cols = data.ArrOrEmpty("columns").Select(c => c is JObj o ? GridColumn.From(o) : new GridColumn { Name = Json.AsString(c), Kind = "string" }).ToList();
                var rows = data.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()).ToList();
                g.SetData(cols, rows, false);
                g.Height = Math.Min(8, Math.Max(1, rows.Count)) * Settings.RowHeight + Settings.RowHeight + 20;
                col.Children.Add(K.Box(g, null, 4, TK.Border));
                var total = data.Num("row_count", data.Num("total", rows.Count));
                col.Children.Add(K.Faint(total > rows.Count ? L.T("agent.moreRows", "n", total - rows.Count) : L.T("agent.rowsN", "n", total), 11));
                break;
            }
            case "create_chart" when data.Str("chart_id").Length > 0:
                col.Children.Add(new ChartBlock(st.Server, data.Str("chart_id")));
                break;
            case "create_diagram" or "er_diagram" when data.Str("diagram_id").Length > 0:
                col.Children.Add(new DiagramBlock(st.Server, data.Str("diagram_id"), ""));
                break;
            case "report_write" when data.Str("report_id").Length > 0:
            {
                var reportId = data.Str("report_id");
                var title = data.Str("title");
                col.Children.Add(K.Row(8, K.Icon("report", 16, TK.Accent),
                    K.Grow(K.Col(1, K.Text(title, 12.5, TK.Text, FontWeights.SemiBold), K.Faint(data.Bool("created") ? L.T("agent.reportCreated") : L.T("agent.reportUpdated"), 11.5))),
                    K.Button(L.T("common.open"), () => { if (AppState.Server(st.Server) is { } srv) ReportsModule.OpenReport(srv, st.Ws, reportId, title); }, kind: BtnKind.Ghost)));
                break;
            }
            case "execute_sql" when data.Arr("statements") is { } stmts:
                foreach (var s in stmts.Objs())
                    col.Children.Add(K.Row(6, K.Icon(s.Str("error").Length > 0 ? "error" : "check", 12, s.Str("error").Length > 0 ? TK.Danger : TK.Success),
                        K.Grow(K.Text(s.Str("error").Length > 0 ? s.Str("error") : L.T("console.affected", "n", s.Num("affected")), 12, s.Str("error").Length > 0 ? TK.Danger : TK.Text2, wrap: true))));
                break;
            case "task":
            {
                var t = result?.Str("text") ?? "";
                t = System.Text.RegularExpressions.Regex.Replace(t, @"^<task_result[^>]*>\s*|\s*</task_result>\s*$", "");
                var md = new MarkdownView { Server = st.Server, BaseSize = 12.5 };
                md.SetMarkdown(t);
                col.Children.Add(md);
                break;
            }
            default:
            {
                var t = result?.Str("text") ?? "";
                if (t.Length > 0)
                {
                    var tb = K.Selectable(t.Length > 4000 ? t.Substring(0, 4000) + "…" : t, 11.5, Status == "error" ? TK.Danger : TK.Text2, mono: true);
                    var box = K.Box(K.Scroll(tb), TK.CodeBg, 4, null, new Thickness(8, 6, 8, 6));
                    box.MaxHeight = 220;
                    col.Children.Add(box);
                }
                break;
            }
        }
        return col;
    }

    /// <summary>SQL 代码块：核心 lang.tokens 着色</summary>
    public static FrameworkElement SqlBlock(string sql, string language)
    {
        var host = new Border();
        host.Child = MarkdownView.CodeBlock(language, sql, new JArr(), 11.5);
        Ui.Run(async () =>
        {
            var r = await Core.Obj("lang.tokens", Json.O("language", language, "text", sql));
            host.Child = MarkdownView.CodeBlock(language, sql, r.ArrOrEmpty("tokens"), 11.5);
        });
        host.MaxHeight = 240;
        return host;
    }
}

/// <summary>
/// 待处理的交互（网页版 InteractionCard）：写入审批（完整 SQL、生产标记、语句类别、涉及的表与表结构、预计影响）、
/// 重复调用确认、向用户提问（单选 / 多选 / 填空）。
/// </summary>
internal sealed class InteractionCard : Border
{
    private readonly AgentStore st;
    private readonly JObj it;
    private bool rejecting, showDdl, busy;
    private readonly Region view;
    private readonly Dictionary<int, (HashSet<string> Picked, string Other)> answers = new();

    public InteractionCard(AgentStore st, JObj it)
    {
        this.st = st;
        this.it = it;
        Margin = new Thickness(10, 6, 10, 0);
        CornerRadius = new CornerRadius(8);
        BorderThickness = new Thickness(1, it.Bool("production") ? 2 : 1, 1, 1);
        SetResourceReference(BorderBrushProperty, it.Bool("production") ? TK.Danger : TK.BorderStrong);
        SetResourceReference(BackgroundProperty, TK.Elevated);
        Padding = new Thickness(12, 10, 12, 10);
        view = new Region(Build);
        Child = view;
    }

    private async Task Reply(string reply, string message = "", JArr? ans = null)
    {
        busy = true;
        view.Refresh();
        try { await st.Respond(it.Str("id"), reply, message, ans); }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            busy = false;
            view.Refresh();
        }
    }

    private UIElement Build() => it.Str("kind") switch
    {
        "approval" => Approval(),
        "doom_loop" => Doom(),
        _ => Question(),
    };

    private UIElement Approval()
    {
        var language = AppState.Conn(st.Server, it.Str("connection_id"))?.Language ?? (it.Str("driver") == "sqlite" ? "sql:sqlite" : "sql:" + it.Str("driver", "mysql"));
        var col = K.Col(8,
            K.Row(6, K.Icon("shield", 15, it.Bool("production") ? TK.Danger : TK.Accent), K.Grow(K.Semi(L.T("agent.approve.title"))),
                it.Bool("production") ? K.Badge(L.T("agent.approve.prod"), TK.Danger, TK.DangerSoft) : null,
                K.Badge(L.TOr("agent.approve.class." + it.Str("class"), "agent.approve.class.other")), it.Str("reason").Length > 0 ? K.Info(it.Str("reason")) : null),
            K.Row(6, K.Icon(it.Str("driver") == "sqlite" ? "file" : "server", 13, TK.Text3), K.Text(it.Str("connection_name") + (it.Str("db").Length > 0 ? " · " + it.Str("db") : ""), 12, TK.Text2)),
            it.Str("explanation").Length > 0 ? K.Text(it.Str("explanation"), 12, TK.Text, wrap: true) : null,
            ToolCard.SqlBlock(it.Str("sql"), language),
            it.Str("dangerous").Length > 0 ? K.Row(6, K.Icon("warning", 13, TK.Warning), K.Grow(K.Text(it.Str("dangerous"), 12, TK.Warning, wrap: true))) : null,
            it.Str("estimate").Length > 0 ? K.Faint(it.Str("estimate"), 11.5) : null);
        var tables = it.ArrOrEmpty("tables").Select(t => t is JObj o ? string.Join(".", new[] { o.Str("database"), o.Str("table") }.Where(x => x.Length > 0)) : Json.AsString(t)).ToList();
        var ddl = it.ObjOrEmpty("related_ddl");
        if (tables.Count > 0)
            col.Children.Add(K.Row(6, K.Text(L.T("agent.approve.tables") + "：", 12, TK.Text2), K.Text(string.Join(", ", tables), 12, TK.Text, mono: true),
                ddl.Count > 0 ? K.Link(showDdl ? L.T("agent.approve.hideDDL") : L.T("agent.approve.showDDL"), () => { showDdl = !showDdl; view.Refresh(); }) : null));
        if (showDdl)
            foreach (var kv in ddl)
                col.Children.Add(K.Col(2, K.Faint(kv.Key, 11), ToolCard.SqlBlock(Json.AsString(kv.Value), language)));
        var note = new Field("", L.T("agent.approve.rejectHint"), multiline: true);
        note.Height = 52;
        if (rejecting) col.Children.Add(note);
        var btns = rejecting
            ? K.Row(6, K.Button(L.T("agent.approve.rejectWithNote"), () => Ui.Run(() => Reply("reject", note.Text.Trim())), null, BtnKind.Danger, !busy),
                K.Button(L.T("common.cancel"), () => { rejecting = false; view.Refresh(); }, kind: BtnKind.Ghost))
            : K.Row(6, K.Button(L.T("agent.approve.once"), () => Ui.Run(() => Reply("once")), null, BtnKind.Primary, !busy),
                K.Button(L.T("agent.approve.always"), () => Ui.Run(() => Reply("always")), null, BtnKind.Secondary, !busy), K.Spacer(),
                K.Button(L.T("agent.approve.reject"), () => { rejecting = true; view.Refresh(); }, kind: BtnKind.Ghost));
        col.Children.Add(btns);
        return col;
    }

    private UIElement Doom()
    {
        var note = new Field("", L.T("agent.doom.rejectHint"));
        return K.Col(8,
            K.Row(6, K.Icon("warning", 15, TK.Warning), K.Semi(L.T("agent.doom.title"))),
            K.Text(L.T("agent.doom.desc", "tool", it.Str("tool")), 12, TK.Text2, wrap: true),
            it.Str("message").Length > 0 ? K.Text(it.Str("message"), 12, TK.Text3, wrap: true) : null,
            note,
            K.Row(6, K.Button(L.T("agent.doom.continue"), () => Ui.Run(() => Reply("once")), null, BtnKind.Primary, !busy), K.Spacer(),
                K.Button(L.T("agent.doom.stop"), () => Ui.Run(() => Reply("reject", note.Text.Trim())), null, BtnKind.Ghost, !busy)));
    }

    private UIElement Question()
    {
        var qs = it.ArrOrEmpty("questions").Objs().ToList();
        var col = K.Col(10, K.Row(6, K.Icon("question", 15, TK.Accent), K.Semi(L.T("agent.ask.title"))));
        for (var i = 0; i < qs.Count; i++)
        {
            var q = qs[i];
            var idx = i;
            if (!answers.ContainsKey(i)) answers[i] = (new HashSet<string>(), "");
            var multiple = q.Bool("multiple");
            var qc = K.Col(5);
            if (q.Str("header").Length > 0) qc.Children.Add(K.Faint(q.Str("header"), 11));
            qc.Children.Add(K.Text(q.Str("question"), 12.5, TK.Text, FontWeights.SemiBold, wrap: true));
            var group = "q" + it.Str("id") + i;
            foreach (var o in q.ArrOrEmpty("options").Objs())
            {
                var label = o.Str("label");
                var content = K.Col(1, K.Text(label, 12, TK.Text), o.Str("description").Length > 0 ? K.Text(o.Str("description"), 11.5, TK.Text3, wrap: true) : null);
                if (multiple)
                {
                    var cb = new CheckBox { Content = content, IsChecked = answers[idx].Picked.Contains(label) };
                    cb.Checked += (_, _) => answers[idx].Picked.Add(label);
                    cb.Unchecked += (_, _) => answers[idx].Picked.Remove(label);
                    qc.Children.Add(cb);
                }
                else
                {
                    var rb = new RadioButton { Content = content, GroupName = group, IsChecked = answers[idx].Picked.Contains(label) };
                    rb.Checked += (_, _) => { answers[idx].Picked.Clear(); answers[idx].Picked.Add(label); };
                    qc.Children.Add(rb);
                }
            }
            var other = new Field(answers[idx].Other, q.ArrOrEmpty("options").Count > 0 ? L.T("agent.ask.other") : L.T("agent.ask.input"));
            other.Changed += v => answers[idx] = (answers[idx].Picked, v);
            qc.Children.Add(other);
            col.Children.Add(qc);
        }
        col.Children.Add(K.Left(K.Button(L.T("agent.ask.submit"), () =>
        {
            var arr = new JArr();
            for (var i = 0; i < qs.Count; i++)
            {
                var (picked, other) = answers[i];
                var vals = picked.ToList();
                if (other.Trim().Length > 0) vals.Add(other.Trim());
                if (vals.Count == 0)
                {
                    Toast.Info(L.T("agent.ask.title"));
                    return;
                }
                arr.Add(qs[i].Bool("multiple") ? Json.A(vals) : string.Join("；", vals));
            }
            Ui.Run(() => Reply("once", "", arr));
        }, null, BtnKind.Primary, !busy)));
        return col;
    }
}
