using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 计划（网页版 PlansPane.vue）：按连接分组列出备份计划——名称、方式、执行时间与下次运行、上次结果（点开看详情）、立即备份与更多操作；
/// 运行中的计划行内显示实时进度。管理员看得到还没有计划的能备份的连接（驱动有备份方式的），可以直接建计划。点一行看它的运行记录。
/// </summary>
internal sealed class BackupPlansPane : BackupPane
{
    private string runningSig = "";

    public BackupPlansPane(BackupTab tab) : base(tab.Data, tab)
    {
        // 有计划开始或结束运行时重画（进度条本身自己刷新，这里只关心「哪些计划在跑」）
        BackupLive.Changed.Watch(this, () =>
        {
            var sig = RunningSignature();
            if (sig != runningSig) Render();
        });
        Render();
    }

    private string RunningSignature() =>
        string.Join(",", BackupLive.Running(Data.Server, Data.Ws, "backup").Select(p => p.Str("plan_id") + ":" + p.Str("id")).OrderBy(x => x, StringComparer.Ordinal));

    public override void Render()
    {
        var tab = Tab!;
        runningSig = RunningSignature();
        var admin = Data.AtLeast("admin");
        var conns = Data.BackupConns;
        var filterItems = new List<(string, string)> { ("", L.T("backup.allConns")) };
        filterItems.AddRange(conns.Select(c => (c.Id, c.Name)));
        var filter = K.Combo(filterItems, tab.ConnFilter, v => tab.SetFilter(v, ""), 220);
        var toolbar = K.Row(8, K.Text(L.T("backup.filterConn"), 12, TK.Text2), filter);
        if (!Data.Loaded)
        {
            Child = Layout(toolbar, Loading());
            return;
        }

        // 分组：计划所在的连接；管理员另加所有能备份的连接（可以直接建计划）
        var ids = new List<string>();
        foreach (var p in Data.Plans)
            if (!ids.Contains(p.Str("connection_id"))) ids.Add(p.Str("connection_id"));
        if (admin)
            foreach (var c in conns)
                if (!ids.Contains(c.Id)) ids.Add(c.Id);
        var groups = ids.Select(id => (Id: id, Conn: Data.Conn(id), Plans: Data.Plans.Where(p => p.Str("connection_id") == id).ToList()))
            .Where(g => tab.ConnFilter.Length == 0 || g.Id == tab.ConnFilter)
            .Where(g => g.Conn != null || g.Plans.Count > 0)
            .OrderBy(g => g.Conn?.Name ?? "", StringComparer.CurrentCultureIgnoreCase)
            .ToList();
        if (groups.Count == 0)
        {
            var add = admin ? K.Button(L.T("backup.newPlan"), () => tab.OpenPlan(null, ""), "plus") : null;
            Child = Layout(toolbar, K.Scroll(BackupUi.Empty("archive", L.T("backup.noPlans"), L.T("backup.noPlansHint"), add)));
            return;
        }

        var table = new BackupTable(new BackupTable.Col[]
        {
            new(L.T("backup.form.name"), new GridLength(2, GridUnitType.Star)),
            new(L.T("backup.form.method"), new GridLength(130)),
            new(L.T("backup.form.schedule"), new GridLength(1.5, GridUnitType.Star)),
            new(L.T("win.backup.lastRun"), new GridLength(220)),
            new("", new GridLength(178)),
        }, scroll: true);
        var last = Data.LastRuns();
        foreach (var g in groups)
        {
            table.AddFull(GroupHeader(g.Id, g.Conn, admin), TK.BgAlt);
            if (g.Plans.Count == 0)
            {
                table.AddFull(K.Margin(K.Row(8, K.Faint(L.T("backup.noPlanForConn"), 12), K.Link(L.T("backup.addPlanForConn"), () => tab.OpenPlan(null, g.Id))), 22, 2, 0, 2));
                continue;
            }
            foreach (var p in g.Plans) AddPlan(table, p, last.TryGetValue(p.Str("id"), out var r) ? r : null);
        }
        Child = Layout(toolbar, table);
    }

    private FrameworkElement GroupHeader(string id, ConnInfo? c, bool admin)
    {
        var tab = Tab!;
        var items = new List<UIElement?>
        {
            K.Icon(BackupUi.ConnIcon(c), 15, c == null ? TK.Text3 : TK.Text2),
            K.Text(c?.Name ?? id, 12.5, TK.Text, FontWeights.SemiBold),
        };
        if (c != null && AppState.Health.TryGetValue(c.Id, out var hs) && hs.Length > 0) items.Add(K.Dot(Theme.Health(hs), 7));
        if (c?.IsProd == true) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        items.Add(K.Spacer());
        if (admin && c != null) items.Add(K.IconButton("plus", L.T("backup.newPlan"), () => tab.OpenPlan(null, c.Id), 14, 22));
        var row = K.Row(8, items);
        row.MinHeight = 22;
        return row;
    }

    private void AddPlan(BackupTable table, JObj p, JObj? lastRun)
    {
        var tab = Tab!;
        var admin = Data.AtLeast("admin");
        var member = Data.AtLeast("member");
        var id = p.Str("id");
        var enabled = p.Bool("enabled", true);
        var live = BackupLive.ForPlan(Data.Server, Data.Ws, id);
        var busy = live != null || p.Str("busy").Length > 0;

        // 名称：加密、停用标记；选了库时列出库名；运行中显示进度
        var nameLine = K.Row(6, K.Grow(K.Text(p.Str("name"), 12.5, enabled ? TK.Text : TK.Text3, FontWeights.SemiBold)),
            p.Bool("encrypt") ? BackupUi.IconTip("lock", 12, TK.Text3, L.T("backup.passphraseSet")) : null,
            enabled ? null : K.Badge(L.T("backup.disabled")));
        var dbs = p.Strs("databases");
        var driver = Data.Conn(p.Str("connection_id"))?.Driver ?? "";
        var name = K.Col(3, nameLine, dbs.Count > 0 ? K.Faint(BackupDrivers.DbLabels(driver, dbs), 11.5) : null);
        var liveId = live?.Str("id") ?? p.Str("busy");
        if (busy) name.Children.Add(new BackupProgressView(Data.Server, liveId, true));

        // 执行时间：描述 + 下次运行；自动重试排着时标出来
        var sched = p.ObjOrEmpty("schedule");
        var schedText = sched.Str("kind") == "manual" ? L.T("backup.manualOnly") : BackupSchedule.Describe(sched);
        var when = K.Col(2, K.Row(5, K.Icon("clock", 12, TK.Text3), K.Grow(K.Text(schedText, 12, TK.Text))));
        if (enabled && p.Num("next_run_at") > 0) when.Children.Add(K.Faint(L.T("backup.nextRun", "t", BackupFmt.Date(p.Num("next_run_at"))), 11.5));
        if (p.Num("retry_at") > 0) when.Children.Add(K.Text(L.T("backup.retryAt", "n", p.Int("retry_attempt"), "t", BackupFmt.Date(p.Num("retry_at"))), 11.5, TK.Warning));

        // 操作：立即备份（运行中转圈）+ 更多
        Btn? more = null;
        more = K.IconButton("more", L.T("common.more"), () => K.ShowMenuBelow(more!, Menu(p, busy)), 15, 24);
        var run = !member ? null : busy ? BackupUi.BusyButton(L.T("backup.running"), 24) : BackupUi.Small(L.T("backup.runNow"), () => Ui.Run(() => tab.RunPlan(p)), "play");
        var acts = K.Row(4, run, more);
        acts.HorizontalAlignment = HorizontalAlignment.Right;

        table.Add(new UIElement?[] { K.Margin(name, 14, 0, 0, 0), K.Text(BackupUi.Method(p.Str("method")), 12, TK.Text2), when, LastRun(lastRun), acts },
            click: () => tab.ShowRuns(p), menu: Menu(p, busy));
    }

    /// <summary>上次结果：状态、多久以前、大小、校验结果；点开备份详情</summary>
    private FrameworkElement LastRun(JObj? r)
    {
        if (r == null) return K.Faint(L.T("backup.neverRun"), 12);
        var tab = Tab!;
        var when = BackupFmt.Relative(r.Num("started_at")) + (r.Num("size") > 0 ? " · " + BackupFmt.Bytes(r.Num("size")) : "");
        var v = r.Str("verify_status");
        var content = K.Row(6, BackupUi.Status(r.Str("status")), K.Text(when, 11.5, TK.Text2), v.Length > 0 ? BackupUi.VerifyIcon(v) : null);
        var b = new Btn { Child = content, Padding = new Thickness(5, 2, 5, 2), CornerRadius = new CornerRadius(4), NormalKey = null, HorizontalAlignment = HorizontalAlignment.Left };
        b.UpdateLook();
        b.Click += () => tab.OpenRun(r.Str("id"));
        return K.Tip(b, L.T("backup.run.title"));
    }

    private IEnumerable<MenuSpec?> Menu(JObj p, bool busy)
    {
        var tab = Tab!;
        var admin = Data.AtLeast("admin");
        return new MenuSpec?[]
        {
            Data.AtLeast("member") ? new MenuSpec(L.T("backup.runNow"), () => Ui.Run(() => tab.RunPlan(p)), "play", Enabled: !busy) : null,
            admin ? new MenuSpec(L.T("common.edit") + "…", () => tab.OpenPlan(p, ""), "edit") : null,
            new MenuSpec(L.T("backup.viewRuns"), () => tab.ShowRuns(p), "history"),
            MenuSpec.Sep,
            admin ? new MenuSpec(L.T("common.delete"), () => Ui.Run(() => tab.RemovePlan(p)), "trash", Danger: true) : null,
        };
    }
}
