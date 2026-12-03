using System.Windows;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 还原记录（网页版 RestoresPane.vue）：还原到哪个连接、库名映射、方式、耗时与结果；运行中显示实时进度、可取消；
/// 「来源备份」打开被还原的那份备份的详情。倒序分页（每页 50，加载更多）。
/// </summary>
internal sealed class BackupRestoresPane : BackupPane
{
    private List<JObj> list = new();
    private string cursor = "", error = "";
    private bool loading, loaded;
    private int seq;
    private DispatcherTimer? timer;

    public BackupRestoresPane(BackupTab tab) : base(tab.Data, tab)
    {
        Render();
        Ui.Run(() => Load(true));
    }

    public override Task Reload() => Load(true);

    private async Task Load(bool reset)
    {
        var my = ++seq;
        loading = true;
        Render();
        try
        {
            var q = Json.O("limit", 50);
            if (!reset && cursor.Length > 0) q["cursor"] = cursor;
            var r = await Core.Get(Data.Server, Data.P("/restores"), q);
            if (my != seq) return;
            var page = r.ArrOrEmpty("restores").Objs().ToList();
            list = reset ? page : list.Concat(page).ToList();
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

    /// <summary>有还原结束或开始了新的还原时重新取</summary>
    public override void OnProgress(JObj p)
    {
        if (p.Str("kind") != "restore") return;
        var known = list.Any(r => r.Str("id") == p.Str("id"));
        if (!p.Bool("done") && known) return;
        timer?.Stop();
        timer = Ui.After(p.Bool("done") ? 300 : 1, () => Ui.Run(() => Load(true)));
    }

    public override void Render()
    {
        if (!loaded)
        {
            Child = Layout(null, Loading(), error);
            return;
        }
        if (list.Count == 0)
        {
            Child = Layout(null, K.Scroll(BackupUi.Empty("history", L.T("backup.restores.empty"))), error);
            return;
        }
        var table = new BackupTable(new BackupTable.Col[]
        {
            new(L.T("common.status"), new GridLength(96)),
            new(L.T("backup.runs.time"), new GridLength(128)),
            new(L.T("backup.restores.to"), new GridLength(1, GridUnitType.Star)),
            new(L.T("backup.restore.method"), new GridLength(140)),
            new(L.T("backup.runs.duration"), new GridLength(76), Right: true),
            new("", new GridLength(190)),
        }, scroll: true);
        foreach (var r in list) AddRestore(table, r);
        if (cursor.Length > 0)
        {
            var more = loading ? BackupUi.BusyButton(L.T("backup.runs.loadMore")) : K.Button(L.T("backup.runs.loadMore"), () => Ui.Run(() => Load(false)), kind: BtnKind.Ghost);
            table.AddFull(K.Center(more), line: false);
        }
        Child = Layout(null, table, error);
    }

    private void AddRestore(BackupTable table, JObj r)
    {
        var tab = Tab!;
        var id = r.Str("id");
        var st = r.Str("status");
        // 还原记录没有驱动字段：按还原到的连接取（连接已删除时显示原名）
        var map = MapText(Data.Conn(r.Str("connection_id"))?.Driver ?? "", r.Obj("database_map"));
        var main = K.Col(3, K.Row(5, K.Icon("arrow-right", 12, TK.Text3), K.Grow(TwoTone(r.Str("connection_name"), map.Length > 0 ? " · " + map : null))));
        if (st == "running") main.Children.Add(new BackupProgressView(Data.Server, id, true, r.Obj("progress")));
        if (r.Str("error").Length > 0) main.Children.Add(K.Text(r.Str("error"), 11.5, TK.Danger));
        var prev = r.ObjOrEmpty("result").Str("previous_file");
        if (prev.Length > 0) main.Children.Add(K.Faint(L.T("backup.restore.previous", "f", prev), 11.5));
        var dur = r.Num("finished_at") > 0 ? BackupFmt.Duration(r.Num("finished_at") - r.Num("started_at")) : "";
        var acts = K.Row(4,
            st == "running" && Data.AtLeast("member") ? BackupUi.Small(L.T("backup.cancel"), () => Ui.Run(() => Cancel(id)), "stop") : null,
            BackupUi.Small(L.T("backup.restores.from"), () => tab.OpenRun(r.Str("run_id")), null, BtnKind.Ghost));
        acts.HorizontalAlignment = HorizontalAlignment.Right;
        table.Add(new UIElement?[]
        {
            BackupUi.Status(st), K.Text(BackupFmt.Date(r.Num("started_at")), 12, TK.Text2), main, K.Text(BackupUi.RestoreMethod(r.Str("method")), 12, TK.Text2),
            K.Text(dur, 12, TK.Text3), acts,
        }, tip: r.Str("error").Length > 0 ? r.Str("error") : null);
    }

    /// <summary>库名映射：同名只写一次，改名写成「a → b」；显示名按驱动（Redis 的逻辑库显示为 db0）</summary>
    private static string MapText(string driver, JObj? m)
    {
        if (m == null) return "";
        string N(string db) => BackupDrivers.DbLabel(driver, db);
        return string.Join(", ", m.Select(kv => kv.Key == Json.AsString(kv.Value) ? N(kv.Key) : N(kv.Key) + " → " + N(Json.AsString(kv.Value))));
    }

    private async Task Cancel(string id)
    {
        try { await Core.Post(Data.Server, Data.P($"/tasks/{id}/cancel")); }
        catch (Exception e) { Toast.Error(e); }
    }
}
