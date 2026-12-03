using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 备份页（网页版 modules/backup/BackupView.vue）：每个「服务器 + 工作空间」一个标签。
/// 顶栏是标题、分区（计划 / 运行记录 / 存储目标 / 还原记录）、新建与刷新；下面一行汇总（计划数、运行中、24 小时成功与失败、存储占用）；
/// 再下面是当前分区的表格。实时进度（backup_progress）到达时进度条自己刷新，备份或校验结束后重新取数据。
/// 分区与筛选（连接、计划）随标签保存，重启后恢复。
/// </summary>
internal sealed class BackupTab : TabPage
{
    public static readonly string[] SectionIds = { "plans", "runs", "targets", "restores" };

    public override string Kind => "backup";
    public override string Icon => "archive";
    public string Section = "plans";
    public string ConnFilter = "", PlanFilter = "";
    /// <summary>加载完后打开新建计划（对象树「立即备份」时这个连接还没有计划，同网页版 new=1）</summary>
    public bool PendingNewPlan;

    public BackupData Data { get; private set; } = null!;
    private Region header = null!, stats = null!;
    private readonly Border body = new();
    private BackupPane? pane;
    private IDisposable? progressSub;
    private DispatcherTimer? reloadTimer;
    private bool wasConnected;

    public static string KeyOf(string server, string ws) => $"backup:{server}/{ws}";

    protected override FrameworkElement Build()
    {
        Data = new BackupData(ServerId, WorkspaceId);
        header = new Region(BuildHeader).On(Data.Changed);
        stats = new Region(BuildStats).On(Data.Changed, BackupLive.Changed);
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(header);
        Grid.SetRow(stats, 1);
        root.Children.Add(stats);
        Grid.SetRow(body, 2);
        root.Children.Add(body);
        root.SetResourceReference(Panel.BackgroundProperty, TK.Bg);
        progressSub = BackupLive.Subscribe(OnProgress);
        AppState.ServersChanged.Watch(this, OnServers);
        AppState.ConnsChanged.Watch(this, () => pane?.Render());
        AppState.HealthChanged.Watch(this, () => { if (pane is BackupPlansPane) pane.Render(); });
        wasConnected = Data.Connected;
        SetSection(SectionIds.Contains(Section) ? Section : "plans");
        if (wasConnected) Ui.Run(LoadData);
        return root;
    }

    /// <summary>服务器连上（或重新连上）后加载；断开时显示提示</summary>
    private void OnServers()
    {
        var now = Data.Connected;
        if (now == wasConnected) return;
        wasConnected = now;
        // 重建分区（分区自己会取它的列表），再取公共数据
        SetSection(Section);
        if (now) Ui.Run(LoadData);
    }

    // ================= 外部入口 =================

    /// <summary>切到某个分区，可同时指定连接筛选（对象树、活动栏、自测用）</summary>
    public void Go(string? section, string? connectionId, bool newPlan = false)
    {
        if (connectionId != null)
        {
            ConnFilter = connectionId;
            PlanFilter = "";
        }
        if (newPlan) PendingNewPlan = true;
        var s = section != null && SectionIds.Contains(section) ? section : Section;
        if (HasView)
        {
            SetSection(s);
            TryPendingNewPlan();
        }
        else Section = s;
        Workbench.Current?.Persist();
    }

    public void SetSection(string s)
    {
        Section = s;
        if (pane != null)
        {
            Data.Changed.Unwatch(pane);
            BackupLive.Changed.Unwatch(pane);
        }
        if (!Data.Connected)
        {
            pane = null;
            body.Child = BackupUi.Empty("archive", L.T("win.backup.offline"));
        }
        else
        {
            pane = s switch
            {
                "runs" => new BackupRunsPane(this),
                "targets" => new BackupTargetsPane(Data, this, scroll: true),
                "restores" => new BackupRestoresPane(this),
                _ => new BackupPlansPane(this),
            };
            body.Child = pane;
        }
        header.Refresh();
        Workbench.Current?.Persist();
    }

    /// <summary>筛选（同网页版 setFilter）：计划分区只用连接，运行记录分区连接 + 计划</summary>
    public void SetFilter(string conn, string plan)
    {
        ConnFilter = conn;
        PlanFilter = plan;
        pane?.FiltersChanged();
        Workbench.Current?.Persist();
    }

    // ================= 数据 =================

    /// <summary>刷新（按钮、F5、详情里有改动）：公共数据 + 当前分区自己的列表</summary>
    public async Task Reload()
    {
        if (!Data.Connected) return;
        var t = pane?.Reload() ?? Task.CompletedTask;
        await LoadData();
        await t;
    }

    private async Task LoadData()
    {
        if (!Data.Connected) return;
        await Data.Load();
        TryPendingNewPlan();
    }

    private void TryPendingNewPlan()
    {
        if (!PendingNewPlan || !Data.Loaded || !HasView) return;
        PendingNewPlan = false;
        if (!Data.AtLeast("admin")) return;
        Ui.Post(() => OpenPlan(null, ConnFilter));
    }

    /// <summary>实时进度：交给当前分区；备份或校验结束时稍等一下重新取数据（同网页版 400 ms）</summary>
    private void OnProgress(string server, JObj p)
    {
        if (server != ServerId || p.Str("workspace_id") is { Length: > 0 } ws && ws != WorkspaceId) return;
        pane?.OnProgress(p);
        if (p.Bool("done") && p.Str("kind") is "backup" or "verify")
        {
            reloadTimer?.Stop();
            reloadTimer = Ui.After(400, () => Ui.Run(() => Data.Load()));
        }
    }

    // ================= 动作（各分区共用） =================

    public void OpenPlan(JObj? plan, string connId)
    {
        BackupPlanEditor.Open(Data, plan, connId, View, () => Ui.Run(() => Data.Load()));
    }

    public void OpenRun(string runId)
    {
        if (runId.Length == 0) return;
        BackupRunDetail.Open(Data, runId, View, () => Ui.Run(Reload));
    }

    public void ShowRuns(JObj plan)
    {
        ConnFilter = plan.Str("connection_id");
        PlanFilter = plan.Str("id");
        Ui.Post(() => SetSection("runs"));
    }

    public async Task RunPlan(JObj plan)
    {
        try
        {
            var r = await Core.Post(ServerId, Data.P($"/plans/{plan.Str("id")}/run"));
            Toast.Success(L.T("backup.started"));
            plan["busy"] = r.Str("id");
            Data.Recent.Insert(0, r);
            Data.Changed.Notify();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    public async Task RemovePlan(JObj plan)
    {
        if (!Dialogs.Confirm(L.T("backup.deletePlan"), L.T("backup.deletePlanConfirm", "name", plan.Str("name")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(ServerId, Data.P($"/plans/{plan.Str("id")}"));
            await Data.Load();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 界面 =================

    private UIElement BuildHeader()
    {
        var seg = new Segmented(SectionIds.Select(s => (s, L.T("backup.sections." + s))), Section);
        seg.Changed += s =>
        {
            // 切分区时只保留连接筛选（同网页版 go()）；等这次点击处理完再换内容
            PlanFilter = "";
            Ui.Post(() => SetSection(s));
        };
        var items = new List<UIElement?>
        {
            K.Icon("archive", 16, TK.Text2),
            K.Text(L.T("backup.title"), 14, TK.Text, FontWeights.SemiBold),
            K.Info(L.T("backup.intro")),
            K.Gap(10),
            seg,
            K.Spacer(),
        };
        if (Data.Connected && Data.AtLeast("admin"))
        {
            if (Section == "targets") items.Add(K.Button(L.T("backup.targets.new"), () => BackupTargetEditor.Open(Data, null, View, _ => Ui.Run(() => Data.Load())), "plus", BtnKind.Primary));
            else if (Section == "plans") items.Add(K.Button(L.T("backup.newPlan"), () => OpenPlan(null, ConnFilter), "plus", BtnKind.Primary));
        }
        if (Data.Loading) items.Add(K.Spin(14));
        items.Add(K.IconButton("refresh", L.T("common.refresh") + " (F5)", () => Ui.Run(Reload)));
        var row = K.Row(8, items);
        row.Margin = new Thickness(12, 6, 10, 6);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    /// <summary>汇总（同网页版 summary）：计划数、运行中（实时）、24 小时内成功与失败、各目标记录的占用</summary>
    private UIElement BuildStats()
    {
        if (!Data.Connected) return new Border();
        var day = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds() - 86400000.0;
        var last = Data.Recent.Where(r => r.Num("started_at") >= day).ToList();
        var ok = last.Count(r => r.Str("status") == "success");
        var fail = last.Count(r => r.Str("status") == "failed");
        var running = BackupLive.Running(ServerId, WorkspaceId, "backup").Count();
        var bytes = Data.Targets.Sum(t => t.Obj("usage")?.Num("bytes") ?? 0);
        var files = Data.Targets.Sum(t => t.Obj("usage")?.Num("files") ?? 0);
        FrameworkElement Tile(string label, string value, string fg = TK.Text, string? sub = null)
        {
            var v = K.Row(6, K.Text(value, 15, fg, FontWeights.SemiBold), sub == null ? null : K.Faint(sub, 11.5));
            var c = K.Col(1, K.Faint(label, 11), v);
            c.Margin = new Thickness(14, 6, 18, 6);
            c.MinWidth = 96;
            return c;
        }
        var row = K.Row(0,
            Tile(L.T("backup.summary.plans"), Data.Plans.Count.ToString()),
            K.VLine(),
            Tile(L.T("backup.summary.running"), running.ToString(), running > 0 ? TK.Accent : TK.Text),
            K.VLine(),
            Tile(L.T("backup.summary.ok24"), ok.ToString(), TK.Success),
            K.VLine(),
            Tile(L.T("backup.summary.fail24"), fail.ToString(), fail > 0 ? TK.Danger : TK.Text),
            K.VLine(),
            Tile(L.T("backup.summary.storage"), BackupFmt.Bytes(bytes), TK.Text, L.T("backup.summary.files", "n", files)));
        return K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    // ================= 生命周期 =================

    public override JObj Persist()
    {
        var o = base.Persist();
        o["section"] = Section;
        o["filter_conn"] = ConnFilter;
        o["filter_plan"] = PlanFilter;
        return o;
    }

    public override void Restore(JObj o)
    {
        Section = SectionIds.Contains(o.Str("section")) ? o.Str("section") : "plans";
        ConnFilter = o.Str("filter_conn");
        PlanFilter = o.Str("filter_plan");
    }

    public override void OnKey(KeyEventArgs e)
    {
        if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None)
        {
            e.Handled = true;
            Ui.Run(Reload);
        }
    }

    public override void OnClosed()
    {
        progressSub?.Dispose();
        progressSub = null;
        reloadTimer?.Stop();
        if (HasView)
        {
            AppState.ServersChanged.Unwatch(this);
            AppState.ConnsChanged.Unwatch(this);
            AppState.HealthChanged.Unwatch(this);
        }
    }

    /// <summary>
    /// 本机内核上正在运行的备份、还原算未完成的工作（退出前列出，desktop.md §9.5）：退出会停掉本机内核、打断它们；
    /// 远程服务器上的任务不受客户端退出影响，不列。
    /// </summary>
    public override string? Pending
    {
        get
        {
            if (AppState.Server(ServerId)?.IsLocal != true) return null;
            var n = BackupLive.Running(ServerId, WorkspaceId, "backup").Count() + BackupLive.Running(ServerId, WorkspaceId, "restore").Count();
            return n > 0 ? L.T("backup.summary.running") + " " + n : null;
        }
    }
}

/// <summary>备份页的一个分区（计划、运行记录、存储目标、还原记录）：数据变了重画，筛选变了重新取</summary>
internal abstract class BackupPane : Border
{
    protected readonly BackupData Data;
    protected readonly BackupTab? Tab;

    protected BackupPane(BackupData data, BackupTab? tab)
    {
        Data = data;
        Tab = tab;
        Data.Changed.Watch(this, Render);
    }

    public abstract void Render();
    public virtual Task Reload() => Task.CompletedTask;
    public virtual void FiltersChanged() => Ui.Post(Render);
    public virtual void OnProgress(JObj p) { }

    /// <summary>分区的版式：可选的工具栏（筛选）+ 取数出错的提示 + 内容</summary>
    protected FrameworkElement Layout(UIElement? toolbar, UIElement content, string error = "")
    {
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        if (toolbar != null)
        {
            var bar = K.Box(toolbar, TK.Bg, 0, TK.Border, new Thickness(12, 5, 12, 5), new Thickness(0, 0, 0, 1));
            g.Children.Add(bar);
        }
        var err = error.Length > 0 ? error : Data.Error;
        if (err.Length > 0)
        {
            var note = K.Margin(BackupUi.Note("danger", err), 12, 8, 12, 0);
            Grid.SetRow(note, 1);
            g.Children.Add(note);
        }
        Region.Detach(content);
        Grid.SetRow(content, 2);
        g.Children.Add(content);
        return g;
    }

    protected static FrameworkElement Loading() => K.Margin(K.Center(K.Spin(18)), 0, 40, 0, 40);

    /// <summary>两段文字（主文字 + 浅色的补充），一个 TextBlock，放不下时省略</summary>
    protected static TextBlock TwoTone(string main, string? faint, double size = 12.5, bool semi = false)
    {
        var t = K.Text("", size, TK.Text, semi ? FontWeights.SemiBold : FontWeights.Normal);
        t.Inlines.Clear();
        t.Inlines.Add(new System.Windows.Documents.Run(main));
        if (!string.IsNullOrEmpty(faint))
        {
            var r = new System.Windows.Documents.Run(faint) { FontWeight = FontWeights.Normal };
            r.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text3);
            t.Inlines.Add(r);
        }
        return t;
    }
}
