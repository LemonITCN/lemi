using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 慢查询（网页版 SlowPane）：performance_schema 的语句摘要，按总耗时降序（也可点表头排序），前 50 / 200 / 500 条，筛选库或语句；
/// 选中一行在下方详情区看完整语句与各项统计，可复制或在控制台打开（行右键同样）。
/// </summary>
internal sealed class MonitorSlowPane : MonitorPane
{
    private readonly MonitorTable table;
    private readonly Border body = new();
    private readonly Border detailBody = new();
    private readonly Spinner spin = K.Spin(13);
    private Field search = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!, detailHead = null!;
    private MonitorSplit split = null!;
    private SqlEditor? sqlView;
    private string shownSql = "\0";
    private int limit = 50;
    private double at;
    private string error = "";
    private bool loading, loaded, built;

    public MonitorSlowPane(MonitorTab tab) : base(tab)
    {
        table = new MonitorTable(new List<MonitorCol>
        {
            new("db", L.T("monitor.db"), r => MonitorCol.Text(r, "db")),
            new("query", L.T("monitor.statement"), r => MonitorCol.Text(r, "query")),
            new("calls", L.T("monitor.calls"), r => MonitorCol.Int(r, "calls"), numeric: true),
            new("total_ms", L.T("monitor.totalTime"), r => MonitorCol.Ms(r, "total_ms"), numeric: true),
            new("avg_ms", L.T("monitor.avgTime"), r => MonitorCol.Ms(r, "avg_ms"), numeric: true),
            new("max_ms", L.T("monitor.maxTime"), r => MonitorCol.Ms(r, "max_ms"), numeric: true),
            new("rows_examined", L.T("monitor.rowsExamined"), r => MonitorCol.Int(r, "rows_examined"), numeric: true),
            new("rows_sent", L.T("monitor.rowsSent"), r => MonitorCol.Int(r, "rows_sent"), numeric: true),
            new("last_seen", L.T("monitor.lastSeen"), r => MonitorFmt.Blank(r["last_seen"]) ? MonitorFmt.None : MonitorFmt.LastSeen(r["last_seen"])),
        }, tab.Connection?.Language ?? "");
        table.RowKey = r => Json.AsString(r["db"]) + "\n" + Json.AsString(r["query"]);
        table.Filter = r =>
        {
            var q = search.Text.Trim();
            return q.Length == 0 || MonitorTable.Has(Json.AsString(r["db"]) + " " + Json.AsString(r["query"]), q);
        };
        table.Menu = RowMenu;
        table.EmptyText = () => table.All.Count > 0 ? L.T("monitor.noMatch") : L.T("monitor.noSlow");
        table.Changed += OnRowChanged;
    }

    protected override FrameworkElement Build()
    {
        search = MonitorUi.Search(L.T("monitor.filterSlow"), () => table.Render(true));
        var top = MonitorUi.LimitPicker(new[] { 50, 200, 500 }, limit, n =>
        {
            limit = n;
            Refresh();
        });
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(search, top, K.Info(L.T("monitor.slowTip")), K.Spacer(), spin,
            MonitorUi.DetailToggle(Tab, () => split), K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(() => MonitorUi.StatusBar(
            loaded ? K.Text(L.T("monitor.rowCount", "n", table.Rows.Count, "total", table.All.Count), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));
        detailHead = new Region(BuildDetailHead);
        body.Child = MonitorUi.Loading();
        split = new MonitorSplit(body, MonitorUi.DetailPanel(detailHead, detailBody), Tab.Params.Bool("detail", true));
        built = true;
        return MonitorUi.Frame(toolbar, errorStrip, split, status);
    }

    private async Task Load()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch("slow", Json.O("limit", limit));
            if (!Alive) return;
            at = r.Num("at");
            error = "";
            loaded = true;
            table.SetRows(r.ArrOrEmpty("data").Objs().ToList());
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

    protected override void OnStart() => Ui.Run(Load);

    public override void Refresh() => Ui.Run(Load);

    public override void FocusSearch() => search.FocusInput();

    // ================= 行操作与详情 =================

    private IEnumerable<MenuSpec?> RowMenu(JObj r)
    {
        var sql = Json.AsString(r["query"]);
        yield return new MenuSpec(L.T("common.copy"), () => MonitorUi.Copy(sql), "copy");
        yield return new MenuSpec(L.T("monitor.openConsole"), () => OpenConsole(r), "terminal");
    }

    private void OpenConsole(JObj r)
    {
        if (Tab.Connection is { } c) MainWindow.OpenConsole(c, Json.AsString(r["db"]), "", Json.AsString(r["query"]));
    }

    private void OnRowChanged()
    {
        if (!built) return;
        var r = table.Selected;
        split.Available = r != null;
        detailHead.Invalidate();
        status.Invalidate();
        var sql = r == null ? "" : Json.AsString(r["query"]);
        if (sql == shownSql) return;
        shownSql = sql;
        if (sql.Length == 0)
        {
            detailBody.Child = K.Center(K.Faint(MonitorFmt.Dash, 12));
            return;
        }
        sqlView ??= MonitorUi.SqlViewer(Tab);
        MonitorUi.SetSql(sqlView, sql);
        if (!ReferenceEquals(detailBody.Child, sqlView)) detailBody.Child = sqlView;
    }

    /// <summary>详情区标题：库、总耗时，次数 · 平均 · 最长 · 扫描行 · 返回行 · 最近一次；右边是复制与在控制台打开</summary>
    private UIElement? BuildDetailHead()
    {
        var r = table.Selected;
        if (r == null) return null;
        var db = Json.AsString(r["db"]);
        var meta = string.Join(" · ",
            L.T("monitor.calls") + " " + MonitorFmt.Int(r["calls"]),
            L.T("monitor.avgTime") + " " + MonitorFmt.Ms(r["avg_ms"]),
            L.T("monitor.maxTime") + " " + MonitorFmt.Ms(r["max_ms"]),
            L.T("monitor.rowsExamined") + " " + MonitorFmt.Int(r["rows_examined"]),
            L.T("monitor.rowsSent") + " " + MonitorFmt.Int(r["rows_sent"]),
            MonitorFmt.LastSeen(r["last_seen"]));
        var metaText = K.Text(meta, 12, TK.Text3);
        K.Tip(metaText, meta);
        return K.Row(8,
            K.Semi(db.Length > 0 ? db : MonitorFmt.Dash, 12),
            K.Badge(L.T("monitor.totalTime") + " " + MonitorFmt.Ms(r["total_ms"])),
            K.Grow(metaText),
            K.ToolButton(L.T("common.copy"), "copy", () => MonitorUi.Copy(Json.AsString(r["query"]))),
            K.ToolButton(L.T("monitor.openConsole"), "terminal", () => OpenConsole(r)));
    }
}
