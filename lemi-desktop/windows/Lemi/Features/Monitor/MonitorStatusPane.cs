using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MySQL 全局状态（网页版 StatusPane）：每 5 秒取一次 SHOW GLOBAL STATUS，按相邻两次的差值算每秒速率，保留最近 60 个点；
/// 曲线卡片（QPS、TPS、连接、缓冲池命中率、网络流量）或取样数据表，下面是关键状态值与可搜索的全部状态值。标签在后台时暂停取数。
/// </summary>
internal sealed class MonitorStatusPane : MonitorPane
{
    private const int Interval = 5000;
    private const int Keep = 60;

    private sealed class Sample
    {
        public double At;
        /// <summary>暂停后再取数时补的断点：曲线在这里断开而不是连成斜线</summary>
        public bool Gap;
        public double? Qps, Tps, Conn, Running, Hit, Rx, Tx;
    }

    private static readonly string[] IntKeys =
    {
        "Threads_connected", "Threads_running", "Max_used_connections", "Connections", "Aborted_connects", "Aborted_clients", "Questions", "Slow_queries",
        "Com_select", "Com_insert", "Com_update", "Com_delete", "Innodb_row_lock_waits", "Created_tmp_disk_tables", "Select_full_join", "Open_tables",
        "Opened_tables", "Table_locks_waited",
    };

    private readonly List<Sample> samples = new();
    private readonly MonitorPoller poller = new();
    private readonly Dictionary<string, MonitorChartCard> cards = new();
    private readonly MonitorCardGrid cardGrid = new();
    private readonly Border body = new();
    private readonly Border viewHost = new();
    private readonly Border allHost = new();
    private readonly MonitorKeyValueGrid keyGrid = new();
    private readonly Spinner spin = K.Spin(13);
    private MonitorTable? sampleTable;
    private Border? tableBox;
    private MonitorKvTable? all;
    private FrameworkElement? allView;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!, allToggle = null!;
    private FrameworkElement page = null!;
    private (double At, JObj S)? prev;
    private JObj? latest;
    private double at;
    private string error = "";
    private bool loading, showAll;
    private string view = "chart";

    public MonitorStatusPane(MonitorTab tab) : base(tab) { }

    protected override FrameworkElement Build()
    {
        var seg = new Segmented(new[] { ("chart", L.T("monitor.viewChart")), ("table", L.T("monitor.viewTable")) }, view);
        seg.Changed += v =>
        {
            view = v;
            ShowView();
        };
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(seg, K.Spacer(), spin, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        foreach (var k in new[] { "qps", "tps", "conn", "hit", "net" })
        {
            var c = new MonitorChartCard();
            cards[k] = c;
            cardGrid.Children.Add(c);
        }
        allToggle = new Region(() => K.Left(K.Button(L.T("monitor.allStatus"), ToggleAll, showAll ? "chevron-down" : "chevron-right", BtnKind.Ghost)));
        page = MonitorUi.Page(K.Col(12,
            viewHost,
            K.Margin(K.Semi(L.T("monitor.keyStatus"), 13), 0, 8, 0, 0),
            keyGrid,
            K.Margin(allToggle, 0, 6, 0, 0),
            allHost));
        status = new Region(() => MonitorUi.StatusBar(null, K.Text(at > 0 ? L.T("monitor.updated", "time", MonitorFmt.Clock(at)) + " · " + L.T("monitor.every5s") : "", 12, TK.Text3)));
        body.Child = MonitorUi.Loading();
        ShowView();
        return MonitorUi.Frame(toolbar, errorStrip, body, status);
    }

    // ================= 取数 =================

    private async Task Poll()
    {
        // 上一次请求还没回来时不重复发
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch("status");
            if (!Alive) return;
            latest = r.ObjOrEmpty("data");
            at = r.Num("at");
            error = "";
            Ingest(at, latest);
            Render();
            if (!ReferenceEquals(body.Child, page)) body.Child = page;
        }
        catch (Exception e)
        {
            if (!Alive) return;
            error = Errors.Text(e);
            if (samples.Count == 0) body.Child = MonitorUi.ErrorBox(error, Refresh);
        }
        finally
        {
            loading = false;
            spin.Visibility = Visibility.Collapsed;
            errorStrip.Show(samples.Count > 0 && error.Length > 0 ? error : "", Refresh);
            status.Invalidate();
        }
    }

    /// <summary>算一个取样点（同网页版 ingest）：服务器重启（Uptime 变小）时计数器归零，丢弃上一次的基准</summary>
    private void Ingest(double now, JObj s)
    {
        var next = new Sample { At = now, Conn = MonitorFmt.Num(s["Threads_connected"]), Running = MonitorFmt.Num(s["Threads_running"]) };
        if (prev is { } p && now > p.At && MonitorFmt.Num(s["Uptime"]) >= MonitorFmt.Num(p.S["Uptime"]))
        {
            var dt = (now - p.At) / 1000;
            double D(string k) => Math.Max(0, MonitorFmt.Num(s[k]) - MonitorFmt.Num(p.S[k]));
            next.Qps = D("Questions") / dt;
            next.Tps = (D("Com_commit") + D("Com_rollback")) / dt;
            var req = D("Innodb_buffer_pool_read_requests");
            var rd = D("Innodb_buffer_pool_reads");
            var last = samples.Count > 0 ? samples[samples.Count - 1].Hit : null;
            next.Hit = req > 0 ? Math.Min(100, Math.Max(0, (1 - rd / req) * 100)) : last;
            next.Rx = D("Bytes_received") / dt;
            next.Tx = D("Bytes_sent") / dt;
            // 暂停后再取数：中间插一个空点，曲线断开而不是连成斜线
            if (dt * 1000 > Interval * 3) samples.Add(new Sample { At = p.At + 1, Gap = true });
        }
        if (next.Hit == null)
        {
            var req = MonitorFmt.Num(s["Innodb_buffer_pool_read_requests"]);
            if (req > 0) next.Hit = Math.Min(100, Math.Max(0, (1 - MonitorFmt.Num(s["Innodb_buffer_pool_reads"]) / req) * 100));
        }
        samples.Add(next);
        if (samples.Count > Keep) samples.RemoveRange(0, samples.Count - Keep);
        prev = (now, s);
    }

    private void Schedule()
    {
        poller.Stop();
        if (Alive && Active) poller.Start(Interval, () => Ui.Run(Poll));
    }

    protected override void OnStart()
    {
        Ui.Run(Poll);
        Schedule();
    }

    protected override void OnActiveChanged(bool active)
    {
        if (!active)
        {
            poller.Stop();
            return;
        }
        Ui.Run(Poll);
        Schedule();
    }

    public override void Refresh() => Ui.Run(Poll);

    public override void FocusSearch()
    {
        if (!showAll) ToggleAll();
        all?.Search.FocusInput();
    }

    public override void Dispose()
    {
        base.Dispose();
        poller.Stop();
    }

    // ================= 显示 =================

    private void Render()
    {
        UpdateCards();
        if (view == "table") UpdateTable();
        UpdateKeys();
        if (showAll) all?.SetValues(latest);
    }

    private double? Last(Func<Sample, double?> f)
    {
        for (var i = samples.Count - 1; i >= 0; i--)
            if (f(samples[i]) is { } v) return v;
        return null;
    }

    private static string Show(double? v, Func<double, string> f) => v is { } x ? f(x) : MonitorFmt.Dash;

    /// <summary>
    /// 曲线卡片（同网页版 StatusPane 的 cards）：横轴是取样时刻，纵轴与提示的数值格式交给核心（lemi_format）——
    /// QPS / TPS 为 compact，连接数纵轴 compact、提示千分位整数，命中率纵轴百分比、提示两位小数，网络流量为每秒字节。
    /// 卡片上的当前值仍按网页版的写法本地格式化。
    /// </summary>
    private void UpdateCards()
    {
        var times = samples.Select(s => s.At).ToList();
        double?[] Data(Func<Sample, double?> f) => samples.Select(f).ToArray();
        Func<double, string> rate = v => MonitorFmt.Compact(v);
        Func<double, string> count = v => MonitorFmt.Compact(v, 0);
        MonitorSeries S(string name, int slot, Func<Sample, double?> f, Func<double, string> fmt, object? format = null) =>
            new() { Name = name, Slot = slot, Data = Data(f), Value = Show(Last(f), fmt), Format = format };

        cards["qps"].Update(new MonitorChartSpec
        {
            Title = L.T("monitor.qps"), Tip = L.T("monitor.qpsTip"), Times = times, Series = { S("QPS", 1, x => x.Qps, rate) }, Format = "compact",
        });
        cards["tps"].Update(new MonitorChartSpec
        {
            Title = L.T("monitor.tps"), Tip = L.T("monitor.tpsTip"), Times = times, Series = { S("TPS", 1, x => x.Tps, rate) }, Format = "compact",
        });
        cards["conn"].Update(new MonitorChartSpec
        {
            Title = L.T("monitor.connections"), Times = times,
            Series = { S(L.T("monitor.connected"), 1, x => x.Conn, count, "number"), S(L.T("monitor.running"), 2, x => x.Running, count, "number") },
            Format = "compact", Integer = true,
        });
        cards["hit"].Update(new MonitorChartSpec
        {
            Title = L.T("monitor.hitRatio"), Tip = L.T("monitor.hitTip"), Times = times,
            Series = { S(L.T("monitor.hitRatio"), 1, x => x.Hit, MonitorFmt.Pct, Json.O("type", "percent", "decimals", 2)) },
            Format = "percent", Min = null, Max = 100,
        });
        cards["net"].Update(new MonitorChartSpec
        {
            Title = L.T("monitor.network"), Times = times,
            Series = { S(L.T("monitor.received"), 1, x => x.Rx, MonitorFmt.Rate), S(L.T("monitor.sent"), 2, x => x.Tx, MonitorFmt.Rate) },
            Format = "bytes_rate",
        });
    }

    /// <summary>图表 / 数据表（取样点倒序，不含断点）</summary>
    private void ShowView()
    {
        if (view != "table")
        {
            viewHost.Child = cardGrid;
            return;
        }
        if (sampleTable == null)
        {
            sampleTable = SampleTable();
            tableBox = K.Box(sampleTable.Host, TK.Bg, 6, TK.Border);
            tableBox.ClipToBounds = true;
        }
        UpdateTable();
        viewHost.Child = tableBox;
    }

    private MonitorTable SampleTable()
    {
        object N(JObj r, string k, Func<double, string> f) => MonitorFmt.NumOrNull(r[k]) is { } v ? f(v) : MonitorFmt.None;
        return new MonitorTable(new List<MonitorCol>
        {
            new("at", L.T("monitor.time"), r => MonitorFmt.Clock(r.Num("at")), sortNum: r => r.Num("at")),
            new("qps", "QPS", r => N(r, "qps", v => MonitorFmt.Compact(v)), numeric: true),
            new("tps", "TPS", r => N(r, "tps", v => MonitorFmt.Compact(v)), numeric: true),
            new("conn", L.T("monitor.connected"), r => N(r, "conn", MonitorFmt.Plain), numeric: true),
            new("running", L.T("monitor.running"), r => N(r, "running", MonitorFmt.Plain), numeric: true),
            new("hit", L.T("monitor.hitRatio"), r => N(r, "hit", MonitorFmt.Pct), numeric: true),
            new("rx", L.T("monitor.received"), r => N(r, "rx", MonitorFmt.Rate), numeric: true),
            new("tx", L.T("monitor.sent"), r => N(r, "tx", MonitorFmt.Rate), numeric: true),
        }) { RowKey = r => Json.FormatNumber(r.Num("at")) };
    }

    private void UpdateTable()
    {
        if (sampleTable == null) return;
        var rows = samples.Where(s => !s.Gap).Reverse()
            .Select(s => Json.O("at", s.At, "qps", s.Qps, "tps", s.Tps, "conn", s.Conn, "running", s.Running, "hit", s.Hit, "rx", s.Rx, "tx", s.Tx)).ToList();
        sampleTable.Host.Height = Math.Min(360, (Math.Max(4, rows.Count) + 1) * Settings.RowHeight + 22);
        sampleTable.SetRows(rows);
    }

    /// <summary>关键状态值（同网页版 keyRows：Uptime 总是显示，其余服务器有才显示）</summary>
    private void UpdateKeys()
    {
        var s = latest;
        if (s == null) return;
        var rows = new List<(string, string)> { ("Uptime", s.Has("Uptime") ? MonitorFmt.Uptime(s["Uptime"]) : MonitorFmt.Dash) };
        foreach (var k in IntKeys)
            if (s.Has(k)) rows.Add((k, MonitorFmt.Int(s[k])));
        foreach (var k in new[] { "Bytes_received", "Bytes_sent" })
            if (s.Has(k)) rows.Add((k, MonitorFmt.Bytes(MonitorFmt.Num(s[k]))));
        keyGrid.SetItems(rows);
    }

    private void ToggleAll()
    {
        showAll = !showAll;
        allToggle.Invalidate();
        if (!showAll)
        {
            allHost.Child = null;
            return;
        }
        all ??= new MonitorKvTable(L.T("monitor.sec.status"), L.T("monitor.searchStatus"));
        allView ??= all.Embedded(360);
        allHost.Child = allView;
        all.SetValues(latest);
    }
}
