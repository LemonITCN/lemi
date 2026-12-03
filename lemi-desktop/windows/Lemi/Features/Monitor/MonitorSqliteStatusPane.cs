using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>SQLite 文件状态（网页版 SqliteStatusPane）：文件大小、页数与页大小、空闲页（freelist，带占比条），以及日志模式等 PRAGMA</summary>
internal sealed class MonitorSqliteStatusPane : MonitorPane
{
    private static readonly Dictionary<string, string> VacuumMode = new() { ["0"] = "NONE", ["1"] = "FULL", ["2"] = "INCREMENTAL" };
    private readonly Border body = new();
    private readonly Spinner spin = K.Spin(13);
    private readonly MonitorCardGrid tiles = new() { MinItemWidth = 200 };
    private readonly MonitorKeyValueGrid kv = new() { MaxColumns = 1 };
    private FrameworkElement page = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!;
    private double at;
    private string error = "";
    private bool loading, loaded;

    public MonitorSqliteStatusPane(MonitorTab tab) : base(tab) { }

    protected override FrameworkElement Build()
    {
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(K.Spacer(), spin, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(() => MonitorUi.StatusBar(null, K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));
        page = MonitorUi.Page(K.Col(16, tiles, kv), 960);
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
            var r = await Tab.Fetch("status");
            if (!Alive) return;
            at = r.Num("at");
            error = "";
            loaded = true;
            Show(r.ObjOrEmpty("data"));
            if (!ReferenceEquals(body.Child, page)) body.Child = page;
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

    private void Show(JObj s)
    {
        var pageSize = MonitorFmt.Num(s["page_size"]);
        var pages = MonitorFmt.Num(s["page_count"]);
        var free = MonitorFmt.Num(s["freelist_count"]);
        var freePct = pages > 0 ? free / pages * 100 : 0;
        tiles.Children.Clear();
        tiles.Children.Add(Tile(L.T("monitor.fileSize"), s.Has("file_size") ? MonitorFmt.Bytes(MonitorFmt.Num(s["file_size"])) : MonitorFmt.Dash));
        tiles.Children.Add(Tile(L.T("monitor.pages"), MonitorFmt.Int(pages), L.T("monitor.pageSizeOf", "size", MonitorFmt.Bytes(pageSize))));
        tiles.Children.Add(Tile(L.T("monitor.freePages"), MonitorFmt.Int(free),
            MonitorFmt.Bytes(free * pageSize) + " · " + MonitorFmt.Fixed(freePct, freePct < 10 ? 1 : 0) + "%", L.T("monitor.freelistTip"), freePct));
        var rows = new List<(string, string)>();
        void Add(string k, Func<string, string> f)
        {
            if (s.Has(k)) rows.Add((k, f(Json.AsString(s[k]))));
        }
        Add("journal_mode", v => v.ToUpperInvariant());
        Add("auto_vacuum", v => VacuumMode.TryGetValue(v, out var m) ? m : v);
        Add("encoding", v => v);
        Add("page_size", v => MonitorFmt.Int(v));
        Add("page_count", v => MonitorFmt.Int(v));
        Add("freelist_count", v => MonitorFmt.Int(v));
        Add("user_version", v => v);
        Add("schema_version", v => v);
        kv.SetItems(rows);
        kv.Visibility = rows.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>一块指标：标题（可带 i 说明）、大字、补充说明、占比条</summary>
    private static Border Tile(string label, string value, string? sub = null, string? info = null, double? meter = null)
    {
        var col = K.Col(2,
            K.Row(4, K.Text(label, 12, TK.Text2), info == null ? null : K.Info(info)),
            K.Text(value, 20, TK.Text, FontWeights.SemiBold),
            sub == null ? null : K.Text(sub, 11.5, TK.Text3),
            meter is { } m ? K.Margin(new MonitorMeter { Percent = Math.Min(100, m) }, 0, 6, 0, 0) : null);
        return K.Box(col, TK.Bg, 6, TK.Border, new Thickness(14, 12, 14, 12));
    }
}
