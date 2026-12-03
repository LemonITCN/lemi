using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 通用监控的取样（网页版 generic.ts）：rate 指标按相邻两次取样的差值 ÷ 间隔得到每秒速率，
/// 没有上一次、间隔不为正或计数器变小（服务器重启）时为空；同一 chart 名的曲线画在一张图里（每张最多两条）。
/// </summary>
internal static class MonitorSampling
{
    /// <summary>一次取样（各指标的原始值）</summary>
    public sealed class Raw
    {
        public double At;
        public JObj Values = new();
    }

    /// <summary>曲线上的一个点（计数器已换算成每秒速率）</summary>
    public sealed class Point
    {
        public double At;
        /// <summary>暂停后再取数时补的断点</summary>
        public bool Gap;
        public readonly Dictionary<string, double?> Values = new(StringComparer.Ordinal);

        public double? Get(string key) => Values.TryGetValue(key, out var v) ? v : null;
    }

    public static Point Make(Raw? prev, Raw cur, IReadOnlyList<JObj> defs)
    {
        var p = new Point { At = cur.At };
        foreach (var d in defs)
        {
            var key = d.Str("key");
            var v = MonitorFmt.NumOrNull(cur.Values[key]);
            if (!d.Bool("rate"))
            {
                p.Values[key] = v;
                continue;
            }
            var pv = prev == null ? null : MonitorFmt.NumOrNull(prev.Values[key]);
            var dt = prev == null ? 0 : (cur.At - prev.At) / 1000;
            p.Values[key] = v == null || pv == null || dt <= 0 || v < pv ? null : (v - pv) / dt;
        }
        return p;
    }

    public static List<List<JObj>> Group(IReadOnlyList<JObj> defs)
    {
        var result = new List<List<JObj>>();
        var byName = new Dictionary<string, List<List<JObj>>>(StringComparer.Ordinal);
        foreach (var d in defs)
        {
            var chart = d.Str("chart");
            if (chart.Length == 0)
            {
                result.Add(new List<JObj> { d });
                continue;
            }
            if (!byName.TryGetValue(chart, out var groups)) byName[chart] = groups = new List<List<JObj>>();
            var last = groups.Count > 0 ? groups[groups.Count - 1] : null;
            if (last != null && last.Count < 2) last.Add(d);
            else
            {
                var g = new List<JObj> { d };
                groups.Add(g);
                result.Add(g);
            }
        }
        return result;
    }

    /// <summary>
    /// 指标单位 → 图表的数值格式（lemi_format，§8.5，与网页版 formatMetric 同一写法）：bytes（rate 的计数器按每秒）、bytes_rate、
    /// percent、ms → duration_ms、ops；count 为 compact（rate 时为 ops，即 compact 加 /s）
    /// </summary>
    public static string LemiFormat(string unit, bool rate) => unit switch
    {
        "bytes" => rate ? "bytes_rate" : "bytes",
        "bytes_rate" => "bytes_rate",
        "percent" => "percent",
        "ms" => "duration_ms",
        "ops" => "ops",
        _ => rate ? "ops" : "compact",
    };
}

/// <summary>
/// 通用监控的表格分区（网页版 GenericTablePane：会话、大小排行、慢查询……）：按列的 kind 格式化与对齐，文字筛选，
/// 按 refresh_sec 自动刷新（可改，标签在后台时暂停）；有行动作（取消、断开）时连接管理者可以逐行执行，先确认。
/// 选中一行在下方详情区看整行（长文本完整显示）。
/// </summary>
internal sealed class MonitorGenericTablePane : MonitorPane
{
    private readonly JObj sec;
    private readonly string id, pkey;
    private readonly List<JObj> actions;
    private readonly MonitorTable table;
    private readonly MonitorPoller poller = new();
    private readonly Border body = new();
    private readonly Border detailBody = new();
    private readonly Spinner spin = K.Spin(13);
    private Field search = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!, detailHead = null!;
    private MonitorSplit split = null!;
    private List<JObj> colDefs = new();
    private string colSig = "\0", shownRecord = "\0", shownHead = "\0";
    private readonly List<TextBox> recordValues = new();
    private string interval;
    private double at;
    private string error = "";
    private bool loading, loaded, built;

    public MonitorGenericTablePane(MonitorTab tab, JObj section) : base(tab)
    {
        sec = section;
        id = sec.Str("id");
        pkey = "interval:" + id;
        interval = tab.Params.Has(pkey) ? tab.Params.Str(pkey) : sec.Int("refresh_sec").ToString();
        actions = tab.CanManage ? sec.ArrOrEmpty("actions").Objs().Where(a => a.Str("id").Length > 0).ToList() : new List<JObj>();
        table = new MonitorTable(new List<MonitorCol>(), tab.Connection?.Language ?? "");
        table.RowKey = RowId;
        table.Filter = r =>
        {
            var q = search.Text.Trim();
            return q.Length == 0 || colDefs.Any(c => MonitorTable.Has(Json.AsString(r[c.Str("key")]), q));
        };
        if (actions.Count > 0) table.Menu = RowMenu;
        table.EmptyText = () => table.All.Count > 0 ? L.T("monitor.noMatch") : L.T("common.empty");
        table.Changed += OnRowChanged;
    }

    private int IntervalSec => int.TryParse(interval, out var n) ? n : 0;

    private string RowId(JObj r) => Json.AsString(r[sec.Str("row_key")]);

    protected override FrameworkElement Build()
    {
        search = MonitorUi.Search(L.T("common.search"), () => table.Render(true));
        var iv = MonitorUi.IntervalPicker(MonitorUi.Intervals(sec.Int("refresh_sec")), interval, v =>
        {
            interval = v;
            Tab.SetParam(pkey, v);
            Schedule();
            status.Invalidate();
        });
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(search, K.Spacer(), spin, iv, MonitorUi.DetailToggle(Tab, () => split),
            K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        status = new Region(() => MonitorUi.StatusBar(
            loaded ? K.Text(L.T("monitor.rowCount", "n", table.Rows.Count, "total", table.All.Count), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, IntervalSec), 12, TK.Text3)));
        detailHead = new Region(BuildDetailHead);
        body.Child = MonitorUi.Loading();
        split = new MonitorSplit(body, MonitorUi.DetailPanel(detailHead, detailBody), Tab.Params.Bool("detail", true));
        built = true;
        return MonitorUi.Frame(toolbar, errorStrip, split, status);
    }

    // ================= 取数 =================

    private async Task Load()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch(id);
            if (!Alive) return;
            var data = r.ObjOrEmpty("data");
            var defs = data.ArrOrEmpty("columns").Objs().Where(c => c.Str("key").Length > 0).ToList();
            var sig = string.Join("\u0001", defs.Select(c => c.Str("key") + "\u0002" + c.Str("kind") + "\u0002" + MonitorFmt.Loc(c)));
            if (sig != colSig)
            {
                colSig = sig;
                colDefs = defs;
                table.SetColumns(defs.Select(Column).ToList());
            }
            at = r.Num("at");
            error = "";
            loaded = true;
            table.SetRows(data.ArrOrEmpty("rows").Objs().ToList());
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

    /// <summary>接口给的一列：按 kind 格式化（int / bytes / ms / datetime / text），数值列右对齐、按数值排序</summary>
    private static MonitorCol Column(JObj c)
    {
        var key = c.Str("key");
        var kind = c.Str("kind");
        Func<JObj, double>? sort = null;
        if (kind == "datetime")
            sort = r => MonitorFmt.NumOrNull(r[key]) ?? (DateTime.TryParse(Json.AsString(r[key]), out var t) ? t.Ticks / 10000.0 : double.NegativeInfinity);
        return new MonitorCol(key, MonitorFmt.Loc(c), r => MonitorFmt.Cell(kind, r[key]), MonitorFmt.NumericColumn(kind), sort);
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

    // ================= 行动作 =================

    private IEnumerable<MenuSpec?> RowMenu(JObj r) =>
        actions.Select(a => (MenuSpec?)new MenuSpec(MonitorFmt.Loc(a), () => Ui.Run(() => Act(r, a)), a.Bool("danger") ? "close" : "play", Danger: a.Bool("danger")));

    /// <summary>对一行执行动作：先确认（生产连接另加提醒），POST /monitor/action {section, action, id}</summary>
    private async Task Act(JObj r, JObj a)
    {
        var rowId = RowId(r);
        var name = MonitorFmt.Loc(a);
        var lines = new List<string> { L.T("monitor.actionHint", "action", name, "id", rowId) };
        if (Tab.ProdConn) lines.Add(L.T("monitor.prodWarn", "name", Tab.Connection?.Name ?? ""));
        if (!Dialogs.Confirm(L.T("monitor.actionTitle", "action", name, "id", rowId), string.Join("\n\n", lines), name, a.Bool("danger"))) return;
        try
        {
            await Core.Post(Tab.ServerId, $"/connections/{Tab.ConnectionId}/monitor/action", Json.O("section", id, "action", a.Str("id"), "id", rowId));
            Toast.Success(L.T("monitor.actionDone", "action", name, "id", rowId));
            await Load();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 详情 =================

    private void OnRowChanged()
    {
        if (!built) return;
        var r = table.Selected;
        split.Available = r != null && colDefs.Count > 0;
        status.Invalidate();
        // 标题（含动作按钮）只在换了行时重建：定时刷新不会把正要点的按钮换掉
        var head = r == null || colDefs.Count == 0 ? "" : colSig + "\u0003" + RowId(r) + "\u0003" + Json.AsString(r[colDefs[0].Str("key")]);
        if (head != shownHead)
        {
            shownHead = head;
            detailHead.Invalidate();
        }
        if (r == null)
        {
            detailBody.Child = null;
            shownRecord = "\0";
            return;
        }
        // 列没变时只改值的文字（定时刷新不重建，正在选中复制的文字与滚动位置都保留）
        if (shownRecord != colSig || recordValues.Count != colDefs.Count)
        {
            shownRecord = colSig;
            detailBody.Child = RecordView(r);
            return;
        }
        for (var i = 0; i < colDefs.Count; i++)
        {
            var text = CellText(colDefs[i], r);
            if (recordValues[i].Text != text) recordValues[i].Text = text;
        }
    }

    private static string CellText(JObj col, JObj r) => MonitorFmt.Cell(col.Str("kind"), r[col.Str("key")]) as string ?? MonitorFmt.Dash;

    /// <summary>详情区标题：第一列的值（会话 ID 之类）；右边是这一行可执行的动作</summary>
    private UIElement? BuildDetailHead()
    {
        var r = table.Selected;
        if (r == null || colDefs.Count == 0) return null;
        var first = MonitorFmt.Cell(colDefs[0].Str("kind"), r[colDefs[0].Str("key")]) as string ?? MonitorFmt.Dash;
        var items = new List<UIElement?> { K.Text(MonitorFmt.Loc(colDefs[0]), 12, TK.Text3), K.Grow(K.Semi(first, 12)) };
        foreach (var a in actions)
        {
            var danger = a.Bool("danger");
            items.Add(K.Button(MonitorFmt.Loc(a), () =>
            {
                if (table.Selected is { } row) Ui.Run(() => Act(row, a));
            }, danger ? "close" : "play", danger ? BtnKind.DangerGhost : BtnKind.Ghost));
        }
        return K.Row(8, items);
    }

    /// <summary>整行竖排：列名 + 值（可选中复制；长文本列等宽字体、完整显示）</summary>
    private UIElement RecordView(JObj r)
    {
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto, MinWidth = 96 });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        recordValues.Clear();
        for (var i = 0; i < colDefs.Count; i++)
        {
            var c = colDefs[i];
            var kind = c.Str("kind");
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            var label = K.Text(MonitorFmt.Loc(c), 12, TK.Text3);
            label.VerticalAlignment = VerticalAlignment.Top;
            label.Margin = new Thickness(0, 3, 16, 3);
            var value = K.Selectable(CellText(c, r), 12, TK.Text, mono: kind == "text");
            value.Margin = new Thickness(0, 3, 0, 3);
            recordValues.Add(value);
            Grid.SetRow(label, i);
            Grid.SetRow(value, i);
            Grid.SetColumn(value, 1);
            g.Children.Add(label);
            g.Children.Add(value);
        }
        return K.Scroll(K.Pad(g, 12, 6, 12, 8));
    }
}

/// <summary>
/// 驱动专属监控面板可选实现的接口（网页版 monitorPanels 组件收到的 active 与刷新）：标签切到前台 / 后台、F5、Ctrl+F、切走分区或关闭标签时释放。
/// </summary>
internal interface IMonitorDriverPanel
{
    void SetActive(bool active);
    void Refresh();
    void FocusSearch();
    void Dispose();
}

/// <summary>
/// 通用监控页里换成驱动面板的分区（DriverUi.Spec.MonitorPanels，网页版 driverMonitorPanel）：按分区 ID 找驱动登记的面板，
/// 上下文带分区元数据、是否连接管理者、是否生产连接与所在标签；面板实现了 IMonitorDriverPanel 时转交前后台、刷新、筛选与释放。
/// </summary>
internal sealed class MonitorDriverPane : MonitorPane
{
    private readonly JObj sec;
    private readonly Func<MonitorPanelContext, FrameworkElement> make;
    private IMonitorDriverPanel? panel;

    private MonitorDriverPane(MonitorTab tab, JObj section, Func<MonitorPanelContext, FrameworkElement> make) : base(tab)
    {
        sec = section;
        this.make = make;
    }

    /// <summary>驱动给这个分区登记了专属面板时返回它的分区，否则返回 null（按通用方式渲染）</summary>
    public static MonitorPane? TryCreate(MonitorTab tab, JObj section)
    {
        if (tab.Connection is not { } c || DriverUi.For(c) is not { } spec) return null;
        return spec.MonitorPanels.TryGetValue(section.Str("id"), out var make) ? new MonitorDriverPane(tab, section, make) : null;
    }

    protected override FrameworkElement Build()
    {
        try
        {
            var v = make(new MonitorPanelContext { Conn = Tab.Connection!, Section = sec, CanManage = Tab.CanManage, Prod = Tab.ProdConn, Tab = Tab });
            panel = v as IMonitorDriverPanel;
            return v;
        }
        catch (Exception e)
        {
            Log.Error("驱动监控面板构建失败：" + e);
            return MonitorUi.Message(Errors.Text(e), "error");
        }
    }

    protected override void OnStart() => panel?.SetActive(true);

    protected override void OnActiveChanged(bool active) => panel?.SetActive(active);

    public override void Refresh() => panel?.Refresh();

    public override void FocusSearch() => panel?.FocusSearch();

    public override void Dispose()
    {
        base.Dispose();
        panel?.Dispose();
    }
}

/// <summary>通用监控的键值分区（网页版 GenericKvPane：设置、全部状态值）：可搜索的键值表，手动刷新</summary>
internal sealed class MonitorGenericKvPane : MonitorPane
{
    private readonly JObj sec;
    private readonly MonitorKvTable kv;
    private readonly Border body = new();
    private readonly Spinner spin = K.Spin(13);
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!;
    private double at;
    private string error = "";
    private bool loading, loaded, built;

    public MonitorGenericKvPane(MonitorTab tab, JObj section) : base(tab)
    {
        sec = section;
        kv = new MonitorKvTable(MonitorFmt.Loc(sec), L.T("common.search"));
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
            var r = await Tab.Fetch(sec.Str("id"));
            if (!Alive) return;
            at = r.Num("at");
            error = "";
            loaded = true;
            kv.SetValues(r.ObjOrEmpty("data").ObjOrEmpty("values"));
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

/// <summary>
/// 通用监控的指标分区（网页版 GenericMetricsPane）：按 refresh_sec（默认 5 秒）取样，rate 指标换算成每秒速率，保留最近 60 个点；
/// 同一 chart 名的曲线画在一张卡片里，标签在后台时暂停取数。下面可以展开全部原始值。
/// </summary>
internal sealed class MonitorGenericMetricsPane : MonitorPane
{
    private const int Keep = 60;
    private readonly JObj sec;
    private readonly List<JObj> defs;
    private readonly List<List<JObj>> groups;
    private readonly int intervalMs;
    private readonly List<MonitorSampling.Point> points = new();
    private readonly List<MonitorChartCard> cards = new();
    private readonly MonitorCardGrid cardGrid = new();
    private readonly MonitorPoller poller = new();
    private readonly Border body = new();
    private readonly Border allHost = new();
    private readonly Spinner spin = K.Spin(13);
    private MonitorSampling.Raw? prev;
    private MonitorKvTable? all;
    private FrameworkElement? allView;
    private FrameworkElement page = null!;
    private readonly MonitorErrorStrip errorStrip = new();
    private Region status = null!, allToggle = null!;
    private JObj? latest;
    private double at;
    private string error = "";
    private bool loading, showAll;

    public MonitorGenericMetricsPane(MonitorTab tab, JObj section) : base(tab)
    {
        sec = section;
        defs = sec.ArrOrEmpty("metrics").Objs().Where(d => d.Str("key").Length > 0).ToList();
        groups = MonitorSampling.Group(defs);
        intervalMs = Math.Max(1, sec.Int("refresh_sec") is var n && n > 0 ? n : 5) * 1000;
    }

    protected override FrameworkElement Build()
    {
        spin.Visibility = Visibility.Collapsed;
        var toolbar = MonitorUi.Toolbar(K.Spacer(), spin, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        foreach (var _ in groups)
        {
            var c = new MonitorChartCard();
            cards.Add(c);
            cardGrid.Children.Add(c);
        }
        allToggle = new Region(() => K.Left(K.Button(L.T("monitor.allValues"), ToggleAll, showAll ? "chevron-down" : "chevron-right", BtnKind.Ghost)));
        page = MonitorUi.Page(K.Col(12, groups.Count > 0 ? cardGrid : null, K.Margin(allToggle, 0, 4, 0, 0), allHost));
        status = new Region(() => MonitorUi.StatusBar(null, K.Text(MonitorUi.Updated(at, intervalMs / 1000), 12, TK.Text3)));
        body.Child = MonitorUi.Loading();
        return MonitorUi.Frame(toolbar, errorStrip, body, status);
    }

    // ================= 取数 =================

    private async Task Poll()
    {
        if (!Alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Tab.Fetch(sec.Str("id"));
            if (!Alive) return;
            latest = r.ObjOrEmpty("data").ObjOrEmpty("values");
            at = r.Num("at");
            error = "";
            Ingest(new MonitorSampling.Raw { At = at, Values = latest });
            Render();
            if (!ReferenceEquals(body.Child, page)) body.Child = page;
        }
        catch (Exception e)
        {
            if (!Alive) return;
            error = Errors.Text(e);
            if (points.Count == 0) body.Child = MonitorUi.ErrorBox(error, Refresh);
        }
        finally
        {
            loading = false;
            spin.Visibility = Visibility.Collapsed;
            errorStrip.Show(points.Count > 0 && error.Length > 0 ? error : "", Refresh);
            status.Invalidate();
        }
    }

    private void Ingest(MonitorSampling.Raw s)
    {
        // 暂停后再取数：中间插一个空点，曲线断开而不是连成斜线
        if (prev != null && s.At - prev.At > intervalMs * 3)
        {
            var gap = new MonitorSampling.Point { At = prev.At + 1, Gap = true };
            foreach (var d in defs) gap.Values[d.Str("key")] = null;
            points.Add(gap);
        }
        points.Add(MonitorSampling.Make(prev, s, defs));
        if (points.Count > Keep) points.RemoveRange(0, points.Count - Keep);
        prev = s;
    }

    private void Schedule()
    {
        poller.Stop();
        if (Alive && Active) poller.Start(intervalMs, () => Ui.Run(Poll));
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

    private double? LastOf(string key)
    {
        for (var i = points.Count - 1; i >= 0; i--)
            if (points[i].Get(key) is { } v) return v;
        return null;
    }

    private void Render()
    {
        // 横轴是取样时刻（暂停后补的断点也在里面，值为空）；纵轴与提示的格式按指标单位交给核心（lemi_format）
        var times = points.Select(p => p.At).ToList();
        for (var gi = 0; gi < groups.Count && gi < cards.Count; gi++)
        {
            var group = groups[gi];
            var first = group[0];
            var unit = first.Str("unit");
            var spec = new MonitorChartSpec
            {
                Title = string.Join(" / ", group.Select(d => MonitorFmt.Loc(d))), Times = times,
                Format = MonitorSampling.LemiFormat(unit, first.Bool("rate")), Min = 0, Max = unit == "percent" ? 100 : null,
            };
            for (var i = 0; i < group.Count; i++)
            {
                var d = group[i];
                var key = d.Str("key");
                spec.Series.Add(new MonitorSeries
                {
                    Name = MonitorFmt.Loc(d), Slot = i == 0 ? 1 : 2, Data = points.Select(p => p.Get(key)).ToArray(),
                    Format = MonitorSampling.LemiFormat(d.Str("unit"), d.Bool("rate")),
                    Value = MonitorFmt.Metric(d.Str("unit"), d.Bool("rate"), LastOf(key)),
                });
            }
            cards[gi].Update(spec);
        }
        if (showAll) all?.SetValues(latest);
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
        all ??= new MonitorKvTable(MonitorFmt.Loc(sec), L.T("common.search"));
        allView ??= all.Embedded(360);
        allHost.Child = allView;
        all.SetValues(latest);
    }
}
