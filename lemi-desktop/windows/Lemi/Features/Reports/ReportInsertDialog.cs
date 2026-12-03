using System.Text.RegularExpressions;
using System.Windows;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 编辑报告时插入引用块（spec §24.9 的 ```lemi-chart / lemi-table / lemi-diagram <id>```，可带说明）：
/// 候选来自这份报告已有的快照，以及最近的智能体对话里生成的图表、图与查询结果（报告来自哪个对话时那个对话排在最前）；
/// 也可以直接填写 ID。查询结果只能引用自己的结果（服务端保留 7 天，保存报告时做成快照）。
/// </summary>
internal sealed class ReportInsertDialog : Dialog
{
    private sealed record Cand(string Kind, string Id, string Title, double At);

    private readonly string server, ws;
    private readonly JObj report;
    private string kind;
    private readonly List<Cand> fromReport = new();
    private List<Cand> fromChats = new();
    private bool loading = true;
    private readonly Field idField = new("", "", mono: true);
    private readonly Field captionField = new("", "");
    private readonly Region listView;
    private readonly Btn ok;
    private string? result;

    private static readonly Regex IdRe = new("^[A-Za-z0-9]+$", RegexOptions.Compiled);

    private ReportInsertDialog(string server, string ws, JObj report, string kind) : base(L.T("win.reports.insertRef"), 560)
    {
        this.server = server;
        this.ws = ws;
        this.report = report;
        this.kind = kind;
        var snap = report.ObjOrEmpty("snapshot");
        foreach (var kv in snap.ObjOrEmpty("charts")) if (kv.Value is JObj o) fromReport.Add(new Cand("chart", kv.Key, o.Str("title"), 0));
        foreach (var kv in snap.ObjOrEmpty("tables")) if (kv.Value is JObj o) fromReport.Add(new Cand("table", kv.Key, o.Str("title", o.Str("sql")), 0));
        foreach (var kv in snap.ObjOrEmpty("diagrams")) if (kv.Value is JObj o) fromReport.Add(new Cand("diagram", kv.Key, o.Str("title"), 0));

        var seg = new Segmented(new[] { ("chart", L.T("agent.block.chart")), ("table", L.T("agent.block.table")), ("diagram", L.T("agent.block.diagram")) }, kind);
        seg.Changed += v =>
        {
            this.kind = v;
            listView!.Refresh();
        };
        listView = new Region(BuildList);
        var box = K.Box(ReportsModule.Scroll(listView), TK.Bg, 6, TK.Border);
        box.Height = 236;
        idField.Changed += _ =>
        {
            Validate();
            listView.Invalidate();
        };
        idField.Submitted += Ok;
        captionField.Submitted += Ok;
        SetBody(K.Col(12,
            K.Left(seg),
            box,
            K.FormRow(L.T("win.reports.refId"), idField, labelWidth: 80),
            K.FormRow(L.T("common.description"), captionField, L.T("win.reports.captionHelp"), 80)));
        AddButton(L.T("common.cancel"), Cancel);
        ok = AddButton(L.T("win.reports.insert"), Ok, BtnKind.Primary);
        Validate();
        Loaded += (_, _) =>
        {
            idField.FocusInput();
            Ui.Run(LoadChats);
        };
    }

    /// <summary>选择或填写一个引用，返回要插入的 Markdown（取消时为 null）</summary>
    public static string? Ask(string server, string ws, JObj report, string kind, DependencyObject? anchor)
    {
        var d = new ReportInsertDialog(server, ws, report, kind);
        ReportsModule.OwnTo(d, anchor);
        d.ShowModal();
        return d.result;
    }

    private bool Valid => IdRe.IsMatch(idField.Text.Trim());

    private void Validate() => ok.IsEnabled = Valid;

    private void Ok()
    {
        if (!Valid) return;
        var id = idField.Text.Trim();
        var cap = captionField.Text.Trim();
        var lang = "lemi-" + kind;
        result = cap.Length == 0 ? $"```{lang} {id}```" : $"```{lang} {id}\n{cap}\n```";
        Accept();
    }

    private static string IconOf(string kind) => kind switch { "table" => "table", "chart" => "chart", _ => "flowchart" };

    private UIElement BuildList()
    {
        var col = K.Col(0);
        var mine = fromReport.Where(c => c.Kind == kind).ToList();
        var chats = fromChats.Where(c => c.Kind == kind).ToList();
        void Heading(string text) => col.Children.Add(K.Margin(K.Text(text, 11, TK.Text3, FontWeights.SemiBold), 10, 8, 10, 3));
        if (mine.Count > 0)
        {
            Heading(L.T("win.reports.inReport"));
            foreach (var c in mine) col.Children.Add(Row(c));
        }
        if (chats.Count > 0)
        {
            Heading(L.T("win.reports.inChats"));
            foreach (var c in chats) col.Children.Add(Row(c));
        }
        if (loading) col.Children.Add(K.Margin(K.Row(6, K.Spin(12), K.Faint(L.T("common.loading"), 11.5)), 12, 8, 12, 8));
        else if (mine.Count == 0 && chats.Count == 0) col.Children.Add(ReportsModule.Empty(L.T("win.reports.noCandidates"), IconOf(kind)));
        return col;
    }

    private FrameworkElement Row(Cand c)
    {
        var on = string.Equals(idField.Text.Trim(), c.Id, StringComparison.OrdinalIgnoreCase);
        var shortId = c.Id.Length > 10 ? "…" + c.Id.Substring(c.Id.Length - 8) : c.Id;
        var row = K.Row(8,
            K.Icon(IconOf(c.Kind), 14, on ? TK.Accent : TK.Text2),
            K.Grow(K.Text(c.Title.Length > 0 ? c.Title.Replace('\n', ' ') : c.Id, 12.5, TK.Text)),
            c.At > 0 ? K.Faint(Fmt.Relative(c.At), 11) : null,
            K.Text(shortId, 11, TK.Text3, mono: true));
        var b = ReportsModule.ListItem(row, on, () =>
        {
            idField.Text = c.Id;
            if (captionField.Text.Trim().Length == 0 && c.Kind == "table" && c.Title.Length > 0 && c.Title.Length <= 60 && !c.Title.Contains('\n')) captionField.Text = c.Title;
        });
        b.DoubleClick += () =>
        {
            idField.Text = c.Id;
            Ok();
        };
        K.Tip(b, (c.Title.Length > 0 ? c.Title + "\n" : "") + c.Id);
        return b;
    }

    /// <summary>最近的对话里生成过的图表、图与查询结果（只看自己的对话；没有权限或失败时跳过）</summary>
    private async Task LoadChats()
    {
        var ids = new List<string>();
        var rc = report.Str("conversation_id");
        if (rc.Length > 0) ids.Add(rc);
        try
        {
            var r = await Core.Get(server, $"/workspaces/{ws}/agent/conversations", Json.O("limit", "10"));
            ids.AddRange(r.ArrOrEmpty("conversations").Objs().Select(c => c.Str("id")));
        }
        catch { }
        ids = ids.Where(x => x.Length > 0).Distinct().Take(10).ToList();
        async Task<JObj?> Fetch(string cid)
        {
            try { return await Core.Get(server, "/agent/conversations/" + cid); }
            catch { return null; }
        }
        var convs = await Task.WhenAll(ids.Select(Fetch));
        var seen = new HashSet<string>(fromReport.Select(c => c.Kind + ":" + c.Id), StringComparer.OrdinalIgnoreCase);
        var found = new List<Cand>();
        foreach (var conv in convs)
        {
            if (conv == null) continue;
            foreach (var m in conv.ArrOrEmpty("messages").Objs())
            {
                if (m.Str("role") != "tool") continue;
                foreach (var p in m.ArrOrEmpty("parts").Objs())
                {
                    if (p.Str("type") != "tool_result" || p.Str("status", "done") != "done") continue;
                    var d = p.ObjOrEmpty("data");
                    var (k, id) = p.Str("name") switch
                    {
                        "create_chart" => ("chart", d.Str("chart_id")),
                        "create_diagram" or "er_diagram" => ("diagram", d.Str("diagram_id")),
                        "run_query" or "read_result" => ("table", d.Str("result_id")),
                        _ => ("", ""),
                    };
                    if (id.Length == 0 || !seen.Add(k + ":" + id)) continue;
                    var title = d.Str("title");
                    if (title.Length == 0 && k == "table") title = d.Str("sql");
                    found.Add(new Cand(k, id, title, m.Num("created_at")));
                }
            }
        }
        fromChats = found.OrderByDescending(c => c.At).Take(80).ToList();
        loading = false;
        listView.Refresh();
    }
}
