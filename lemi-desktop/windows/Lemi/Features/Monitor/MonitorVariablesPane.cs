using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>全局变量（MySQL SHOW GLOBAL VARIABLES）/ 编译选项（SQLite PRAGMA compile_options）：可搜索的键值表，手动刷新（网页版 VariablesPane）</summary>
internal sealed class MonitorVariablesPane : MonitorPane
{
    private readonly MonitorKvTable kv;
    private readonly Border body = new();
    private readonly Spinner spin = K.Spin(13);
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!;
    private double at;
    private string error = "";
    private bool loading, loaded, built;

    public MonitorVariablesPane(MonitorTab tab) : base(tab)
    {
        var sqlite = tab.Sqlite;
        kv = new MonitorKvTable(L.T(sqlite ? "monitor.sec.compile" : "monitor.sec.variables"), L.T(sqlite ? "monitor.searchCompile" : "monitor.searchVars"));
        kv.Table.Changed += () =>
        {
            if (built) status.Invalidate();
        };
    }

    protected override FrameworkElement Build()
    {
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(kv.Search, K.Spacer(), spin, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(() => MonitorUi.StatusBar(
            loaded ? K.Text(L.T("monitor.rowCount", "n", kv.Shown, "total", kv.Total), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));
        body.Child = MonitorUi.Loading();
        built = true;
        return MonitorUi.Frame(toolbar, errorStrip, body, status);
    }

    private async Task Load()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch("variables");
            if (!Alive) return;
            at = r.Num("at");
            error = "";
            loaded = true;
            kv.SetValues(r.Obj("data"));
            if (!ReferenceEquals(body.Child, kv.Table.Host)) body.Child = kv.Table.Host;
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

    public override void FocusSearch() => kv.Search.FocusInput();
}
