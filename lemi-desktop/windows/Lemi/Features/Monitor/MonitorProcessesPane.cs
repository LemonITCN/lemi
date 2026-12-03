using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MySQL 进程列表（网页版 ProcessesPane）：按耗时降序（也可点表头排序），自动刷新（不刷新 / 2 / 5 / 10 秒，标签在后台时暂停）、
/// 隐藏 Sleep、文字筛选；选中一行在下方详情区看完整语句。行右键与详情区可以复制语句、杀查询、杀连接（危险操作先确认，生产连接另加提醒）。
/// </summary>
internal sealed class MonitorProcessesPane : MonitorPane
{
    private static readonly string[] SearchKeys = { "id", "user", "host", "db", "command", "state", "info" };
    private readonly MonitorTable table;
    private readonly MonitorPoller poller = new();
    private readonly Border body = new();
    private readonly Border detailBody = new();
    private readonly Spinner spin = K.Spin(13);
    private Field search = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!;
    // 详情区标题的各部分建一次、之后只改内容（每次自动刷新都重建的话，按钮可能在点击中途被换掉）
    private readonly TextBlock dId = K.Text("", 12, TK.Text2, mono: true);
    private readonly TextBlock dWho = K.Semi("", 12);
    private readonly Border dTime = K.Badge("");
    private readonly TextBlock dMeta = K.Text("", 12, TK.Text3);
    private Btn dCopy = null!, dKillQuery = null!, dKillConn = null!;
    private MonitorSplit split = null!;
    private SqlEditor? sqlView;
    private string shownSql = "\0";
    private double at;
    private string error = "";
    private bool loading, loaded, built;
    private string interval;
    private bool hideSleep;

    public MonitorProcessesPane(MonitorTab tab) : base(tab)
    {
        interval = tab.Params.Str("procInterval", "5");
        hideSleep = tab.Params.Bool("hideSleep", true);
        table = new MonitorTable(new List<MonitorCol>
        {
            new("id", "ID", r => MonitorCol.Text(r, "id"), sortNum: r => MonitorFmt.Num(r["id"])),
            new("user", L.T("monitor.user"), r => MonitorCol.Text(r, "user")),
            new("host", L.T("monitor.host"), r => MonitorCol.Text(r, "host")),
            new("db", L.T("monitor.db"), r => MonitorCol.Text(r, "db")),
            new("command", L.T("monitor.command"), r => MonitorCol.Text(r, "command")),
            new("time", L.T("monitor.timeSec"), r => MonitorCol.Int(r, "time"), numeric: true),
            new("state", L.T("monitor.state"), r => MonitorCol.Text(r, "state")),
            new("info", L.T("monitor.statement"), r => MonitorCol.Text(r, "info")),
        }, tab.Connection?.Language ?? "");
        table.RowKey = r => Json.AsString(r["id"]);
        table.Filter = Match;
        table.DefaultOrder = q => q.OrderByDescending(r => MonitorFmt.Num(r["time"]));
        table.Menu = RowMenu;
        table.EmptyText = () => table.All.Count > 0 ? L.T("monitor.noMatch") : L.T("monitor.noProcesses");
        table.Changed += OnRowChanged;
    }

    private int IntervalSec => int.TryParse(interval, out var n) ? n : 0;

    protected override FrameworkElement Build()
    {
        search = MonitorUi.Search(L.T("monitor.filterProc"), () => table.Render(true));
        var sleep = MonitorUi.Switch(L.T("monitor.hideSleep"), hideSleep, v =>
        {
            hideSleep = v;
            Tab.SetParam("hideSleep", v);
            table.Render(true);
        });
        var iv = MonitorUi.IntervalPicker(MonitorUi.Intervals(), interval, v =>
        {
            interval = v;
            Tab.SetParam("procInterval", v);
            Schedule();
            status.Invalidate();
        });
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(search, sleep, K.Spacer(), spin, iv,
            MonitorUi.DetailToggle(Tab, () => split), K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(BuildStatus);
        body.Child = MonitorUi.Loading();
        split = new MonitorSplit(body, MonitorUi.DetailPanel(BuildDetailHead(), detailBody), Tab.Params.Bool("detail", true));
        built = true;
        return MonitorUi.Frame(toolbar, errorStrip, split, status);
    }

    private bool Match(JObj p)
    {
        if (hideSleep && string.Equals(Json.AsString(p["command"]), "sleep", StringComparison.OrdinalIgnoreCase)) return false;
        var q = search.Text.Trim();
        return q.Length == 0 || SearchKeys.Any(k => MonitorTable.Has(Json.AsString(p[k]), q));
    }

    // ================= 取数 =================

    private async Task Load()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch("processes");
            if (!Alive) return;
            table.SetRows(r.ArrOrEmpty("data").Objs().ToList());
            at = r.Num("at");
            error = "";
            loaded = true;
            if (!ReferenceEquals(body.Child, table.Host)) body.Child = table.Host;
        }
        catch (Exception e)
        {
            if (!Alive) return;
            error = Errors.Text(e);
            if (!loaded) body.Child = MonitorUi.ErrorBox(error, Refresh);
        }
        finally
        {
            loading = false;
            spin.Visibility = Visibility.Collapsed;
            errorStrip.Show(loaded && error.Length > 0 ? error : "", Refresh);
            status.Invalidate();
        }
    }

    private void Schedule()
    {
        poller.Stop();
        if (Alive && Active && IntervalSec > 0) poller.Start(IntervalSec * 1000, () => Ui.Run(Load));
    }

    protected override void OnStart()
    {
        Ui.Run(Load);
        Schedule();
    }

    protected override void OnActiveChanged(bool active)
    {
        if (!active)
        {
            poller.Stop();
            return;
        }
        Ui.Run(Load);
        Schedule();
    }

    public override void Refresh() => Ui.Run(Load);

    public override void FocusSearch() => search.FocusInput();

    public override void Dispose()
    {
        base.Dispose();
        poller.Stop();
    }

    // ================= 行操作 =================

    private static string Who(JObj p) => $"{Or(p, "user")}@{Or(p, "host")}";

    private static string Or(JObj p, string key) => Json.AsString(p[key]) is { Length: > 0 } s ? s : "?";

    private IEnumerable<MenuSpec?> RowMenu(JObj p)
    {
        var info = Json.AsString(p["info"]);
        if (info.Length > 0) yield return new MenuSpec(L.T("monitor.copySql"), () => MonitorUi.Copy(info), "copy");
        if (!Tab.CanManage) yield break;
        yield return MenuSpec.Sep;
        yield return new MenuSpec(L.T("monitor.killQuery"), () => Ui.Run(() => Kill(p, true)), "stop", Enabled: info.Length > 0, Danger: true);
        yield return new MenuSpec(L.T("monitor.killConn"), () => Ui.Run(() => Kill(p, false)), "close", Danger: true);
    }

    /// <summary>杀查询（KILL QUERY）或杀连接（KILL CONNECTION）：先确认，生产连接另加提醒</summary>
    private async Task Kill(JObj p, bool queryOnly)
    {
        var id = Json.AsString(p["id"]);
        var stmt = Json.AsString(p["info"]);
        if (stmt.Length > 200) stmt = stmt.Substring(0, 200);
        var lines = new List<string> { L.T(queryOnly ? "monitor.killQueryHint" : "monitor.killConnHint", "who", Who(p)) };
        if (stmt.Length > 0) lines.Add(stmt);
        if (Tab.ProdConn) lines.Add(L.T("monitor.prodWarn", "name", Tab.Connection?.Name ?? ""));
        if (!Dialogs.Confirm(L.T(queryOnly ? "monitor.killQueryTitle" : "monitor.killConnTitle", "id", id), string.Join("\n\n", lines),
                L.T(queryOnly ? "monitor.killQuery" : "monitor.killConn"), true)) return;
        try
        {
            await Core.Post(Tab.ServerId, $"/connections/{Tab.ConnectionId}/monitor/kill", Json.O("id", id, "query_only", queryOnly));
            Toast.Success(L.T("monitor.killed", "id", id));
            await Load();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 状态栏与详情 =================

    private UIElement BuildStatus()
    {
        var left = loaded ? K.Text(L.T("monitor.procCount", "n", table.Rows.Count, "total", table.All.Count), 12, TK.Text2) : null;
        return MonitorUi.StatusBar(left, K.Text(MonitorUi.Updated(at, IntervalSec), 12, TK.Text3));
    }

    private void OnRowChanged()
    {
        if (!built) return;
        var p = table.Selected;
        split.Available = p != null;
        status.Invalidate();
        if (p != null) UpdateDetailHead(p);
        var info = p == null ? "" : Json.AsString(p["info"]);
        if (info == shownSql) return;
        shownSql = info;
        if (info.Length == 0)
        {
            detailBody.Child = K.Center(K.Faint(MonitorFmt.Dash, 12));
            return;
        }
        sqlView ??= MonitorUi.SqlViewer(Tab);
        MonitorUi.SetSql(sqlView, info);
        if (!ReferenceEquals(detailBody.Child, sqlView)) detailBody.Child = sqlView;
    }

    /// <summary>空闲连接与后台线程（事件调度器、复制线程）的「耗时」只是存活时长，不算慢：其余 ≥ 30 秒红、≥ 5 秒黄</summary>
    private static (string Fg, string Bg) TimeTone(JObj p)
    {
        var cmd = Json.AsString(p["command"]).ToLowerInvariant();
        if (cmd is "sleep" or "daemon" or "connect" || cmd.StartsWith("binlog dump", StringComparison.Ordinal)) return (TK.Text2, TK.Hover);
        var s = MonitorFmt.Num(p["time"]);
        return s >= 30 ? (TK.Danger, TK.DangerSoft) : s >= 5 ? (TK.Warning, TK.WarningSoft) : (TK.Text2, TK.Hover);
    }

    /// <summary>详情区标题：进程号、用户@主机、耗时、库 · 命令 · 状态；右边是复制语句、杀查询、杀连接（作用于当前选中的进程）</summary>
    private UIElement BuildDetailHead()
    {
        dCopy = K.ToolButton(L.T("monitor.copySql"), "copy", () =>
        {
            if (table.Selected is { } p) MonitorUi.Copy(Json.AsString(p["info"]));
        });
        dKillQuery = K.Button(L.T("monitor.killQuery"), () =>
        {
            if (table.Selected is { } p) Ui.Run(() => Kill(p, true));
        }, "stop", BtnKind.DangerGhost);
        dKillConn = K.Button(L.T("monitor.killConn"), () =>
        {
            if (table.Selected is { } p) Ui.Run(() => Kill(p, false));
        }, "close", BtnKind.DangerGhost);
        return K.Row(8, dId, dWho, dTime, K.Grow(dMeta), dCopy, dKillQuery, dKillConn);
    }

    private void UpdateDetailHead(JObj p)
    {
        var info = Json.AsString(p["info"]);
        dId.Text = "#" + Json.AsString(p["id"]);
        dWho.Text = Who(p);
        var (fg, bg) = TimeTone(p);
        if (dTime.Child is TextBlock t)
        {
            t.Text = MonitorFmt.Blank(p["time"]) ? MonitorFmt.Dash : MonitorFmt.Int(p["time"]) + "s";
            t.SetResourceReference(TextBlock.ForegroundProperty, fg);
        }
        dTime.SetResourceReference(Border.BackgroundProperty, bg);
        dMeta.Text = string.Join(" · ", new[] { "db", "command", "state" }.Select(k => Json.AsString(p[k])).Where(s => s.Length > 0));
        dCopy.IsEnabled = info.Length > 0;
        var manage = Tab.CanManage;
        dKillQuery.Visibility = manage ? Visibility.Visible : Visibility.Collapsed;
        dKillConn.Visibility = manage ? Visibility.Visible : Visibility.Collapsed;
        dKillQuery.IsEnabled = info.Length > 0;
    }
}
