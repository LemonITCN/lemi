using System.Windows;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 运行记录（网页版 RunsPane.vue）：按连接、计划、状态筛选，倒序分页（每页 50，加载更多）；
/// 运行中的行内显示实时进度，有新的备份开始或结束时自动重新取。点一行打开备份详情。
/// </summary>
internal sealed class BackupRunsPane : BackupPane
{
    private List<JObj> runs = new();
    private string cursor = "", status = "", error = "";
    private bool loading, loaded;
    private int seq;
    private DispatcherTimer? timer;

    public BackupRunsPane(BackupTab tab) : base(tab.Data, tab)
    {
        Render();
        Ui.Run(() => Load(true));
    }

    public override Task Reload() => Load(true);

    public override void FiltersChanged() => Ui.Post(() => Ui.Run(() => Load(true)));

    private async Task Load(bool reset)
    {
        var tab = Tab!;
        var my = ++seq;
        loading = true;
        Render();
        try
        {
            var q = Json.O("limit", 50);
            if (tab.ConnFilter.Length > 0) q["connection"] = tab.ConnFilter;
            if (tab.PlanFilter.Length > 0) q["plan"] = tab.PlanFilter;
            if (status.Length > 0) q["status"] = status;
            if (!reset && cursor.Length > 0) q["cursor"] = cursor;
            var r = await Core.Get(Data.Server, Data.P("/runs"), q);
            if (my != seq) return;
            var list = r.ArrOrEmpty("runs").Objs().ToList();
            runs = reset ? list : runs.Concat(list).ToList();
            cursor = r.Str("next_cursor");
            error = "";
        }
        catch (Exception e)
        {
            if (my == seq) error = Errors.Text(e);
        }
        finally
        {
            if (my == seq)
            {
                loading = false;
                loaded = true;
                Render();
            }
        }
    }

    /// <summary>有备份结束、或出现列表里还没有的运行时重新取（同网页版：结束后 300 ms）</summary>
    public override void OnProgress(JObj p)
    {
        if (p.Str("kind") != "backup") return;
        var known = runs.Any(r => r.Str("id") == p.Str("id"));
        if (!p.Bool("done") && known) return;
        timer?.Stop();
        timer = Ui.After(p.Bool("done") ? 300 : 1, () => Ui.Run(() => Load(true)));
    }

    public override void Render()
    {
        var tab = Tab!;
        // 筛选：连接、计划（只列所选连接的）、状态
        var connItems = new List<(string, string)> { ("", L.T("backup.allConns")) };
        connItems.AddRange(Data.BackupConns.Select(c => (c.Id, c.Name)));
        var planItems = new List<(string, string)> { ("", L.T("common.all") + " · " + L.T("backup.sections.plans")) };
        planItems.AddRange(Data.Plans.Where(p => tab.ConnFilter.Length == 0 || p.Str("connection_id") == tab.ConnFilter).Select(p => (p.Str("id"), p.Str("name"))));
        var statusItems = new List<(string, string)> { ("", L.T("common.all") + " · " + L.T("common.status")) };
        statusItems.AddRange(new[] { "running", "success", "failed", "canceled" }.Select(s => (s, BackupUi.Tr("backup.status.", s))));
        var toolbar = K.Row(8,
            K.Combo(connItems, tab.ConnFilter, v => tab.SetFilter(v, ""), 180),
            K.Combo(planItems, tab.PlanFilter, v => tab.SetFilter(tab.ConnFilter, v), 180),
            K.Combo(statusItems, status, v => { status = v; Ui.Post(() => Ui.Run(() => Load(true))); }, 140),
            loading ? K.Spin(14) : null);

        if (!loaded)
        {
            Child = Layout(toolbar, Loading(), error);
            return;
        }
        var table = new BackupTable(new BackupTable.Col[]
        {
            new(L.T("backup.runs.status"), new GridLength(96)),
            new(L.T("backup.runs.time"), new GridLength(128)),
            new(L.T("backup.runs.conn"), new GridLength(1, GridUnitType.Star)),
            new(L.T("backup.run.trigger"), new GridLength(70)),
            new(L.T("backup.run.method"), new GridLength(140)),
            new(L.T("backup.runs.size"), new GridLength(84), Right: true),
            new(L.T("backup.runs.duration"), new GridLength(76), Right: true),
            new(L.T("backup.form.verify"), new GridLength(96)),
        }, scroll: true);
        foreach (var r in runs) AddRun(table, r);
        if (runs.Count == 0) table.AddFull(K.Margin(K.Center(K.Faint(L.T("backup.runs.empty"), 12)), 0, 24, 0, 24), line: false);
        if (cursor.Length > 0)
        {
            var more = loading ? BackupUi.BusyButton(L.T("backup.runs.loadMore")) : K.Button(L.T("backup.runs.loadMore"), () => Ui.Run(() => Load(false)), kind: BtnKind.Ghost);
            table.AddFull(K.Center(more), line: false);
        }
        Child = Layout(toolbar, table, error);
    }

    private void AddRun(BackupTable table, JObj r)
    {
        var tab = Tab!;
        var id = r.Str("id");
        var st = r.Str("status");
        var main = K.Col(3, TwoTone(r.Str("connection_name"), r.Str("plan_name").Length > 0 ? " · " + r.Str("plan_name") : null));
        if (st == "running") main.Children.Add(new BackupProgressView(Data.Server, id, true, r.Obj("progress")));
        else if (r.Str("error").Length > 0) main.Children.Add(K.Text(r.Str("error"), 11.5, TK.Danger));
        var trigger = BackupUi.Tr("backup.trigger.", r.Str("trigger")) + (r.Int("attempt") > 0 ? " #" + r.Int("attempt") : "");
        var method = K.Row(5, K.Text(BackupUi.Method(r.Str("method")), 12, TK.Text2), r.Bool("encrypted") ? BackupUi.IconTip("lock", 11, TK.Text3, L.T("backup.passphraseSet")) : null);
        var size = st == "success" ? BackupFmt.Bytes(r.Num("size")) : "";
        var dur = r.Num("finished_at") > 0 ? BackupFmt.Duration(r.Num("finished_at") - r.Num("started_at")) : "";
        var v = r.Str("verify_status");
        table.Add(new UIElement?[]
        {
            BackupUi.Status(st), K.Text(BackupFmt.Date(r.Num("started_at")), 12, TK.Text2), main, K.Text(trigger, 12, TK.Text2), method,
            K.Text(size, 12, TK.Text), K.Text(dur, 12, TK.Text3), v.Length > 0 ? BackupUi.VerifyBadge(v) : null,
        }, click: () => tab.OpenRun(id), menu: Menu(r), tip: r.Str("error").Length > 0 ? r.Str("error") : null);
    }

    private IEnumerable<MenuSpec?> Menu(JObj r)
    {
        var tab = Tab!;
        var id = r.Str("id");
        var ok = r.Str("status") == "success";
        return new MenuSpec?[]
        {
            new(L.T("backup.run.title"), () => tab.OpenRun(id), "info"),
            ok ? MenuSpec.Sep : null,
            ok ? new MenuSpec(L.T("backup.run.downloadRaw") + "…", () => Ui.Run(() => BackupRunDetail.Download(Data, id, "raw", "", null)), "download") : null,
            ok ? new MenuSpec((r.Str("method") == "sqlite_file" ? L.T("backup.run.downloadDb") : L.T("backup.run.downloadSql")) + "…",
                () => Ui.Run(() => BackupRunDetail.Download(Data, id, "sql", "", null)), "download") : null,
            r.Str("file_name").Length > 0 ? new MenuSpec(L.T("common.copy") + " · " + L.T("backup.run.file"), () => Clipboard2.SetText(r.Str("file_name")), "copy") : null,
        };
    }
}
