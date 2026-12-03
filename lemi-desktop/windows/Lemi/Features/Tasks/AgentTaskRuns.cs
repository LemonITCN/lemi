using System.Windows;
using System.Windows.Controls;
using System.Windows.Media.Animation;
using System.Windows.Shapes;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 运行记录（网页版 TaskRuns.vue）：左边是运行列表（时间、触发方式、状态、耗时），右边是所选那次运行的状态、错误、结果摘要与完整对话。
/// 有运行中的记录时每 3 秒刷新（标签不在前台时暂停）；运行结束时通知外面重新取任务。运行中服务端还没有对话记录，结束后显示。
/// </summary>
internal sealed class AgentTaskRuns : Grid
{
    private readonly string server, ws;
    private JObj task;
    private List<JObj> runs = new();
    private bool loaded;
    private string selected = "";
    private List<JObj> messages = new();
    private string trError = "", trFor = "", trSig = "";
    private bool trLoading;
    private FrameworkElement? transcript, summary;
    private string summarySig = "";
    private DispatcherTimer? timer;
    private bool disposed, ticking;
    private readonly Region listView, detail;
    /// <summary>运行结束了（或状态变了）：外面重新取任务与任务列表</summary>
    public event Action? Changed;

    public AgentTaskRuns(string server, string ws, JObj task, string selectRun = "")
    {
        this.server = server;
        this.ws = ws;
        this.task = task;
        selected = selectRun;
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(250) });
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        listView = new Region(BuildList);
        var listBox = K.Box(ReportsModule.Scroll(listView), TK.Bg, 7, TK.Border, new Thickness(4));
        listBox.VerticalAlignment = VerticalAlignment.Stretch;
        listBox.Margin = new Thickness(0, 0, 16, 0);
        Children.Add(listBox);
        detail = new Region(BuildDetail);
        var sv = ReportsModule.Scroll(detail);
        Grid.SetColumn(sv, 1);
        Children.Add(sv);
        Ui.Run(Load);
    }

    private JObj? Run => runs.FirstOrDefault(r => r.Str("id") == Selected);
    private string Selected => selected.Length > 0 && runs.Any(r => r.Str("id") == selected) ? selected : runs.FirstOrDefault()?.Str("id") ?? selected;
    private bool AnyRunning => task.Bool("running") || runs.Any(r => r.Str("status") == "running");

    public void SetTask(JObj t)
    {
        task = t;
        UpdateTimer();
    }

    /// <summary>选中一次运行（立即运行后选中新的那次）</summary>
    public void Select(string runId)
    {
        selected = runId;
        listView.Refresh();
        detail.Refresh();
        Ui.Run(() => LoadTranscript());
    }

    public async Task Load()
    {
        try
        {
            var r = await Core.Get(server, $"/agent-tasks/{task.Str("id")}/runs", Json.O("limit", "100"));
            runs = r.ArrOrEmpty("runs").Objs().ToList();
        }
        catch { runs = new List<JObj>(); }
        loaded = true;
        if (disposed) return;
        listView.Refresh();
        detail.Refresh();
        UpdateTimer();
        await LoadTranscript();
    }

    /// <summary>
    /// 所选运行的完整对话（运行中、还没有对话 ID 时不取）。只在内容或状态真变了时才重排详情：
    /// 重排会把对话里的图表、结果表换到新的父元素上，它们会重新渲染、重新取数（滚动位置与选中也会丢）。
    /// </summary>
    private async Task LoadTranscript(bool force = false)
    {
        var id = Selected;
        var run = Run;
        if (id.Length == 0 || run == null || run.Str("conversation_id").Length == 0)
        {
            var had = transcript != null || messages.Count > 0 || trError.Length > 0 || trFor != id;
            messages = new List<JObj>();
            trFor = id;
            trError = "";
            trSig = "";
            transcript = null;
            if (had && !disposed) detail.Refresh();
            return;
        }
        if (!force && trFor == id && trSig.Length > 0 && trError.Length == 0) return;
        if (trFor != id)
        {
            messages = new List<JObj>();
            transcript = null;
            trSig = "";
        }
        trFor = id;
        var changed = trError.Length > 0;
        trError = "";
        // 还没有内容时显示转圈；已经有内容的重新取（运行刚结束）不动界面，取到不同的内容再换
        var spinner = messages.Count == 0;
        trLoading = true;
        if (spinner) detail.Refresh();
        try
        {
            var r = await Core.Get(server, $"/agent-tasks/{task.Str("id")}/runs/{id}/transcript");
            if (id != Selected) return;
            var list = r.ArrOrEmpty("messages").Objs().ToList();
            var sig = Json.Stringify(new JArr(list.Cast<object?>()));
            if (sig != trSig)
            {
                messages = list;
                trSig = sig;
                transcript = null;
                changed = true;
            }
        }
        catch (Exception e)
        {
            if (id == Selected)
            {
                trError = Errors.Text(e);
                changed = true;
            }
        }
        finally
        {
            trLoading = false;
            if (!disposed && (changed || spinner)) detail.Refresh();
        }
    }

    /// <summary>详情里会显示的运行字段（定时刷新时没变就不重排）</summary>
    private static string RunSig(JObj? r) => r == null ? "" : string.Join("|", r.Str("id"), r.Str("status"), r.Str("conversation_id"), r.Str("report_id"), r.Str("error"), r.Str("summary"));

    private static string RunsSig(List<JObj> list) => Json.Stringify(new JArr(list.Cast<object?>()));

    // ================= 定时刷新 =================

    private void UpdateTimer()
    {
        if (disposed) return;
        if (AnyRunning)
        {
            timer ??= Ui.Every(3000, () => Ui.Run(Tick));
        }
        else
        {
            timer?.Stop();
            timer = null;
        }
    }

    private async Task Tick()
    {
        // 上一次还没回来（网络慢）时跳过这一次
        if (disposed || ticking || !IsVisible) return;
        ticking = true;
        try
        {
            var was = Run?.Str("status");
            var wasAny = runs.Any(r => r.Str("status") == "running");
            var beforeList = RunsSig(runs);
            var beforeRun = RunSig(Run);
            try
            {
                var r = await Core.Get(server, $"/agent-tasks/{task.Str("id")}/runs", Json.O("limit", "100"));
                runs = r.ArrOrEmpty("runs").Objs().ToList();
            }
            catch { return; }
            if (disposed) return;
            // 没变的部分不重排（列表重排会吞掉正在进行的点击，详情重排会让图表、结果表重画重取）
            if (RunsSig(runs) != beforeList) listView.Refresh();
            if (RunSig(Run) != beforeRun) detail.Refresh();
            if (Run?.Str("status") == "running" || was == "running") await LoadTranscript(true);
            if (!runs.Any(x => x.Str("status") == "running") && (wasAny || task.Bool("running"))) Changed?.Invoke();
            UpdateTimer();
        }
        finally { ticking = false; }
    }

    /// <summary>标签关闭：停掉定时刷新</summary>
    public void Dispose()
    {
        disposed = true;
        timer?.Stop();
        timer = null;
    }

    // ================= 列表 =================

    private static string Duration(JObj r)
    {
        var f = r.Num("finished_at");
        if (f <= 0) return "";
        var s = (long)Math.Max(0, Math.Round((f - r.Num("started_at")) / 1000));
        return s < 60 ? s + "s" : s / 60 + "m " + s % 60 + "s";
    }

    public static string StatusText(string status) => L.Has("tasks.status." + status) ? L.T("tasks.status." + status) : status;

    private static string TriggerText(string trigger) => L.Has("tasks.trigger." + trigger) ? L.T("tasks.trigger." + trigger) : trigger;

    private UIElement BuildList()
    {
        if (!loaded) return K.Margin(K.Center(K.Spin(14)), 0, 16, 0, 16);
        if (runs.Count == 0) return ReportsModule.Empty(L.T("tasks.noRuns"));
        var col = K.Col(1);
        var sel = Selected;
        foreach (var r in runs)
        {
            var id = r.Str("id");
            var dur = Duration(r);
            var sub = TriggerText(r.Str("trigger")) + " · " + StatusText(r.Str("status")) + (dur.Length > 0 ? " · " + dur : "");
            var row = K.Row(10, AgentTasksUi.Dot(r.Str("status"), TK.Text3),
                K.Grow(K.Col(1, K.Text(ReportsModule.Date(r.Num("started_at"), true), 12.5, TK.Text), K.Faint(sub, 11))));
            var b = ReportsModule.ListItem(row, id == sel, () => Select(id));
            b.Margin = new Thickness(0, 0, 0, 1);
            AutomationProperties2.SetName(b, ReportsModule.Date(r.Num("started_at"), true) + " " + sub);
            col.Children.Add(b);
        }
        return col;
    }

    // ================= 详情 =================

    private UIElement BuildDetail()
    {
        var run = Run;
        if (run == null) return loaded && runs.Count > 0 ? ReportsModule.Empty(L.T("tasks.pickRun")) : new Border();
        var status = run.Str("status");
        var col = K.Col(10);
        var reportId = run.Str("report_id");
        col.Children.Add(K.Row(8,
            AgentTasksUi.StatusBadge(status),
            K.Faint(Fmt.Relative(run.Num("started_at")), 12),
            K.Spacer(),
            reportId.Length > 0 ? K.ToolButton(L.T("tasks.openReport"), "report", () =>
            {
                if (AppState.Server(server) is { } s) ReportsModule.OpenReport(s, ws, reportId);
            }) : null));
        if (run.Str("error").Length > 0)
        {
            var err = K.Selectable(run.Str("error"), 12.5, TK.Danger);
            col.Children.Add(K.Box(K.Row(6, K.Top(K.Icon("warning", 14, TK.Danger)), K.Grow(err)), TK.DangerSoft, 6, null, new Thickness(10, 8, 10, 8)));
        }
        if (run.Str("summary").Length > 0 && status != "running")
        {
            // 定时刷新时摘要不变就复用（不重新解析、不重取图表）
            var sig = run.Str("id") + "|" + run.Str("summary");
            if (summary == null || summarySig != sig)
            {
                var md = new MarkdownView { Server = server, LemiBlock = blk => AgentTaskTranscript.LemiBlock(server, blk) };
                md.SetMarkdown(run.Str("summary"));
                summary = K.Box(K.Col(6, Caption(L.T("tasks.summary")), md), TK.Bg, 8, TK.Border, new Thickness(14, 10, 14, 12));
                summarySig = sig;
            }
            Region.Detach(summary);
            col.Children.Add(summary);
        }
        col.Children.Add(K.Margin(Caption(L.T("tasks.transcript")), 0, 4, 0, 0));
        if (trError.Length > 0)
            col.Children.Add(K.Col(6, K.Error(trError), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(() => LoadTranscript(true))))));
        else if (run.Str("conversation_id").Length == 0)
            col.Children.Add(K.Faint(status == "running" ? L.T("tasks.runningHint") : L.T("tasks.noTranscript"), 12.5, true));
        else if (trLoading && messages.Count == 0) col.Children.Add(K.Left(K.Spin(16)));
        else
        {
            transcript ??= new AgentTaskTranscript(server, ws, messages);
            Region.Detach(transcript);
            col.Children.Add(K.Box(transcript, null, 0, TK.Border, new Thickness(0, 10, 0, 0), new Thickness(0, 1, 0, 0)));
        }
        col.Margin = new Thickness(0, 0, 4, 24);
        return col;
    }

    private static FrameworkElement Caption(string text) => K.Text(text.ToUpperInvariant(), 11, TK.Text3, FontWeights.SemiBold);
}

/// <summary>定时任务界面共用的小部件：状态圆点（运行中呼吸闪烁）、状态标签</summary>
internal static class AgentTasksUi
{
    public static FrameworkElement Dot(string status, string idle = TK.BorderStrong)
    {
        var e = new Ellipse { Width = 8, Height = 8, VerticalAlignment = VerticalAlignment.Center };
        e.SetResourceReference(Shape.FillProperty, status switch
        {
            "done" => TK.Success,
            "error" => TK.Danger,
            "stopped" => TK.Warning,
            "running" => TK.Accent,
            _ => idle,
        });
        if (status == "running")
        {
            e.Loaded += (_, _) => e.BeginAnimation(UIElement.OpacityProperty, new DoubleAnimation(1, 0.35, TimeSpan.FromMilliseconds(600)) { AutoReverse = true, RepeatBehavior = RepeatBehavior.Forever });
            e.Unloaded += (_, _) => e.BeginAnimation(UIElement.OpacityProperty, null);
        }
        return e;
    }

    public static FrameworkElement StatusBadge(string status)
    {
        var (fg, bg) = status switch
        {
            "done" => (TK.Success, TK.Hover),
            "error" => (TK.Danger, TK.DangerSoft),
            "stopped" => (TK.Warning, TK.WarningSoft),
            "running" => (TK.Accent, TK.AccentSoft),
            _ => (TK.Text2, TK.Hover),
        };
        return K.Badge(AgentTaskRuns.StatusText(status), fg, bg);
    }
}
