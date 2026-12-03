using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 表大小排行（网页版 TableSizesPane）：MySQL 来自 information_schema.TABLES（库、表、引擎、行数估计、数据、索引、碎片、合计），
/// SQLite 来自 dbstat（表与索引分别统计）。前 50 / 200 / 1000 个，按合计降序，点表头可按其他列排序；
/// 网页版每行的占比条在这里是「占比」列（占所列对象合计的百分比），状态栏是对象数与合计。
/// </summary>
internal sealed class MonitorTableSizesPane : MonitorPane
{
    private readonly bool sqlite;
    private readonly MonitorTable table;
    private readonly Border body = new();
    private readonly Spinner spin = K.Spin(13);
    private Field search = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!;
    private int limit = 50;
    private double sum, at;
    private string error = "";
    private bool loading, loaded;

    public MonitorTableSizesPane(MonitorTab tab) : base(tab)
    {
        sqlite = tab.Sqlite;
        var cols = new List<MonitorCol>();
        if (!sqlite) cols.Add(new MonitorCol("db", L.T("monitor.db"), r => MonitorCol.Text(r, "db")));
        cols.Add(new MonitorCol("name", L.T(sqlite ? "monitor.object" : "monitor.table"), r => MonitorCol.Text(r, "name")));
        if (!sqlite)
        {
            cols.Add(new MonitorCol("engine", L.T("monitor.engine"), r => MonitorCol.Text(r, "engine")));
            cols.Add(new MonitorCol("rows_est", L.T("monitor.rowsEst"), r => MonitorCol.Int(r, "rows_est"), numeric: true));
            cols.Add(Bytes("data_bytes", "monitor.data"));
            cols.Add(Bytes("index_bytes", "monitor.index"));
            cols.Add(Bytes("free_bytes", "monitor.free"));
        }
        cols.Add(Bytes("total_bytes", sqlite ? "monitor.size" : "monitor.total"));
        cols.Add(new MonitorCol("share", L.T("win.monitor.share"), Share, numeric: true, sortNum: r => MonitorFmt.Num(r["total_bytes"])));
        table = new MonitorTable(cols, tab.Connection?.Language ?? "");
        table.RowKey = r => Json.AsString(r["db"]) + "." + Json.AsString(r["name"]);
        table.Filter = r =>
        {
            var q = search.Text.Trim();
            return q.Length == 0 || MonitorTable.Has(Json.AsString(r["db"]) + "." + Json.AsString(r["name"]), q);
        };
        table.DefaultOrder = q => q.OrderByDescending(r => MonitorFmt.Num(r["total_bytes"]));
        table.EmptyText = () => table.All.Count > 0 ? L.T("monitor.noMatch") : L.T("monitor.noTables");
    }

    private static MonitorCol Bytes(string key, string label) =>
        new(key, L.T(label), r => MonitorFmt.Bytes(MonitorFmt.Num(r[key])), numeric: true);

    private object Share(JObj r) => sum > 0 ? MonitorFmt.Fixed(MonitorFmt.Num(r["total_bytes"]) / sum * 100, 1) + "%" : MonitorFmt.None;

    protected override FrameworkElement Build()
    {
        search = MonitorUi.Search(L.T("monitor.filterTables"), () => table.Render(true));
        var top = MonitorUi.LimitPicker(new[] { 50, 200, 1000 }, limit, n =>
        {
            limit = n;
            Refresh();
        });
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(search, top, K.Spacer(), spin, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(() => MonitorUi.StatusBar(
            loaded ? K.Text(L.T("monitor.sizeSum", "n", table.All.Count, "size", MonitorFmt.Bytes(sum)), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));
        body.Child = MonitorUi.Loading();
        return MonitorUi.Frame(toolbar, errorStrip, body, status);
    }

    private async Task Load()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch("tables", Json.O("limit", limit));
            if (!Alive) return;
            var rows = r.ArrOrEmpty("data").Objs().ToList();
            sum = rows.Sum(x => MonitorFmt.Num(x["total_bytes"]));
            at = r.Num("at");
            error = "";
            loaded = true;
            table.SetRows(rows);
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
}
