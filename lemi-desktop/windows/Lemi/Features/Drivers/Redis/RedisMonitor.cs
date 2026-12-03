using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 大键分析（通用监控页的 bigkeys 分区，网页版 BigKeysPanel.vue，docs/drivers/redis.md §11.1）：服务端后台 SCAN + MEMORY USAGE，可取消；
/// 这里选范围与参数、开始 / 取消、运行中每 1.5 秒取一次进度（标签在后台时暂停），结果按内存降序，双击或右键打开键视图；按类型汇总。
/// 接口：GET /connections/{id}/monitor/bigkeys?op=start&amp;db=&amp;limit=&amp;type=&amp;pattern=&amp;samples=、op=cancel、不带 op 取状态与结果。
/// </summary>
internal sealed class RedisBigKeysPanel : Border, IMonitorDriverPanel
{
    private static readonly string[] Types = { "", "string", "hash", "list", "set", "zset", "stream", "ReJSON-RL" };

    private readonly MonitorPanelContext ctx;
    private readonly bool offline;
    private JObj? data;
    private double at;
    private string error = "";
    private bool busy, active, alive = true, everActive;
    private DispatcherTimer? timer;
    private List<string> dbs = new();

    private string db, type, pattern;
    private int top, samples;

    private readonly Border dbHost = new();
    private readonly ComboBox typeBox;
    private readonly Field patternBox, topBox, samplesBox;
    private readonly Region goButton, progress, status;
    private readonly WrapPanel byType = new();
    private readonly Border byTypeBox;
    private readonly MonitorTable table;
    private readonly Border tableHost = new();
    private readonly MonitorErrorStrip errorStrip = new();
    private string colSig = "";

    public RedisBigKeysPanel(MonitorPanelContext ctx) : this(ctx, false) { }

    private RedisBigKeysPanel(MonitorPanelContext ctx, bool offline)
    {
        this.ctx = ctx;
        this.offline = offline;
        var p = Params;
        db = p.Str("bkDb", "0");
        type = p.Str("bkType");
        pattern = p.Str("bkPattern");
        top = p.Int("bkTop", 100) is var t && t > 0 ? t : 100;
        samples = p.Int("bkSamples", 5) is var s && s >= 0 ? s : 5;

        typeBox = K.Combo(Types.Select(x => (x, x.Length == 0 ? L.T("redis.bigkeys.allTypes") : x)), type, v =>
        {
            type = v;
            Save();
        }, 120);
        AutomationProperties2.SetName(typeBox, L.T("redis.bigkeys.type"));
        patternBox = new Field(pattern, "*", mono: true) { Width = 180 };
        patternBox.Changed += v =>
        {
            pattern = v;
            Save();
        };
        patternBox.Submitted += Start;
        topBox = new Field(top.ToString(), "", mono: true) { Width = 64 };
        topBox.Changed += v =>
        {
            if (int.TryParse(v.Trim(), out var n) && n > 0) top = Math.Min(1000, n);
            Save();
        };
        samplesBox = new Field(samples.ToString(), "", mono: true) { Width = 56 };
        samplesBox.Changed += v =>
        {
            if (int.TryParse(v.Trim(), out var n) && n >= 0) samples = Math.Min(1000, n);
            Save();
        };
        dbHost.Child = DbField();
        goButton = new Region(BuildGo);
        progress = new Region(BuildProgress);
        status = new Region(() => MonitorUi.StatusBar(
            data != null ? K.Text(L.T("redis.bigkeys.scanned", "n", MonitorFmt.Int(V.Str("scanned")), "total", V.Str("total") is { Length: > 0 } tt && tt != "0" ? MonitorFmt.Int(tt) : "—"), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));

        table = new MonitorTable(new List<MonitorCol>(), ctx.Conn?.Language ?? "redis");
        table.RowKey = r => r.Str("node") + "/" + r.Str("db") + "/" + r.Str("key");
        table.Menu = r => new MenuSpec?[]
        {
            new(L.T("common.open"), () => OpenKey(r), "key"),
            new(L.T("explorer.copyName"), () => Clipboard2.SetText(r.Str("key")), "copy"),
        };
        table.EmptyText = () => L.T("redis.bigkeys.empty");
        // 双击一行打开键视图（表格只读，双击不会进入编辑）
        table.Grid.PreviewMouseLeftButtonDown += (_, e) =>
        {
            // 表头（行高 + 3）上的双击留给表格自己（自动列宽）
            if (e.ClickCount != 2 || e.GetPosition(table.Grid).Y <= Settings.RowHeight + 3) return;
            var r = table.Grid.FocusCell.R;
            if (r < 0 || r >= table.Rows.Count) return;
            e.Handled = true;
            OpenKey(table.Rows[r]);
        };
        byTypeBox = K.Box(K.Col(6, K.Text(L.T("redis.bigkeys.byType"), 12, TK.Text2), byType), TK.Bg, 6, TK.Border, new Thickness(10, 8, 10, 6));
        byTypeBox.Visibility = Visibility.Collapsed;

        // 参数一行放不下时换行（窄窗口里不裁掉按钮）；右边是刷新
        var wrap = new WrapPanel { Orientation = Orientation.Horizontal, VerticalAlignment = VerticalAlignment.Center };
        foreach (var o in new UIElement[]
                 {
                     Opt(L.T("redis.bigkeys.db"), dbHost),
                     Opt(L.T("redis.bigkeys.type"), typeBox),
                     Opt(L.T("redis.bigkeys.pattern"), patternBox),
                     Opt(L.T("redis.bigkeys.top"), topBox),
                     K.Row(4, K.Text(L.T("redis.bigkeys.samples"), 12, TK.Text2), K.Info(L.T("redis.bigkeys.samplesHelp")), samplesBox),
                     goButton,
                 })
        {
            if (o is FrameworkElement fe) fe.Margin = new Thickness(0, 2, 14, 2);
            wrap.Children.Add(o);
        }
        var toolbar = MonitorUi.Toolbar(K.Grow(wrap), K.Top(K.Margin(K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh), 0, 2, 0, 0)));

        var content = new Grid();
        content.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        content.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        content.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        progress.Margin = new Thickness(14, 10, 14, 0);
        content.Children.Add(progress);
        byTypeBox.Margin = new Thickness(14, 10, 14, 0);
        Grid.SetRow(byTypeBox, 1);
        content.Children.Add(byTypeBox);
        var frame = K.Box(tableHost, TK.Bg, 6, TK.Border);
        frame.ClipToBounds = true;
        frame.Margin = new Thickness(14, 10, 14, 14);
        Grid.SetRow(frame, 2);
        content.Children.Add(frame);
        tableHost.Child = RedisKit.State("chart", L.T("redis.bigkeys.state.idle"));

        Child = MonitorUi.Frame(toolbar, errorStrip, content, status);
        SetResourceReference(BackgroundProperty, TK.Bg);
        Loaded += (_, _) =>
        {
            if (!everActive) SetActive(true);
        };
        Unloaded += (_, _) => StopTimer();
        if (!offline) Ui.Run(LoadDbs);
    }

    /// <summary>自测：用已经取到的 /monitor/bigkeys 响应构造（不访问网络、不定时取数）</summary>
    public static RedisBigKeysPanel Sample(MonitorPanelContext ctx, JObj response, List<string> dbList)
    {
        var p = new RedisBigKeysPanel(ctx, true) { dbs = dbList };
        p.dbHost.Child = p.DbField();
        p.Apply(response);
        return p;
    }

    private JObj Params => (ctx.Tab as MonitorTab)?.Params ?? new JObj();
    private JObj V => data?.ObjOrEmpty("values") ?? new JObj();
    private string State => V.Str("state", "idle");
    private bool Running => State == "running";

    private static FrameworkElement Opt(string label, UIElement control) => K.Row(6, K.Text(label, 12, TK.Text2), control);

    /// <summary>参数记在监控标签里（同网页版 tab.params 的 bkDb、bkType…）</summary>
    private void Save()
    {
        if (ctx.Tab is not MonitorTab mt) return;
        mt.Params["bkDb"] = db;
        mt.Params["bkType"] = type;
        mt.Params["bkPattern"] = pattern;
        mt.Params["bkTop"] = top;
        mt.Params["bkSamples"] = samples;
        Workbench.Current?.Persist();
    }

    /// <summary>逻辑库：取到库清单时下拉选择（显示为 db0），取不到时手填库号</summary>
    private FrameworkElement DbField()
    {
        if (dbs.Count > 0)
        {
            var c = K.Combo(dbs.Select(x => (x, "db" + x)), db, v =>
            {
                db = v;
                Save();
            }, 80);
            AutomationProperties2.SetName(c, L.T("redis.bigkeys.db"));
            return c;
        }
        var f = new Field(db, "0", mono: true) { Width = 56 };
        f.Changed += v =>
        {
            db = v.Trim();
            Save();
        };
        return f;
    }

    private async Task LoadDbs()
    {
        try
        {
            var r = await Core.Get(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/nav", Json.O("path", "[]"));
            dbs = r.ArrOrEmpty("nodes").Objs().Where(n => n.Str("kind") == "database").Select(n => n.ObjOrEmpty("ref").Str("db", n.Str("name"))).ToList();
            if (dbs.Count > 0 && !dbs.Contains(db))
            {
                db = dbs[0];
                Save();
            }
            dbHost.Child = DbField();
            SyncEnabled();
        }
        catch { /* 取不到库清单时只能手填 */ }
    }

    private void SyncEnabled()
    {
        var on = !Running;
        dbHost.IsEnabled = on;
        typeBox.IsEnabled = on;
        patternBox.IsEnabled = on;
        topBox.IsEnabled = on;
        samplesBox.IsEnabled = on;
    }

    // ================= 取数 =================

    private async Task Call(string op)
    {
        StopTimer();
        if (offline || !alive) return;
        var q = new JObj();
        if (op.Length > 0) q["op"] = op;
        if (op == "start")
        {
            q["db"] = db;
            q["limit"] = top.ToString();
            q["samples"] = samples.ToString();
            if (type.Length > 0) q["type"] = type;
            if (pattern.Trim().Length > 0) q["pattern"] = pattern.Trim();
        }
        busy = op.Length > 0;
        goButton.Invalidate();
        try
        {
            var r = await Core.Get(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/monitor/{Uri.EscapeDataString(ctx.Section.Str("id", "bigkeys"))}", q);
            if (!alive) return;
            error = "";
            Apply(r);
        }
        catch (Exception e)
        {
            if (!alive) return;
            error = Errors.Text(e);
        }
        finally
        {
            busy = false;
            goButton.Invalidate();
            errorStrip.Show(error, Refresh);
        }
        Schedule();
    }

    /// <summary>扫描进行中且标签在前台时每 1.5 秒取一次进度</summary>
    private void Schedule()
    {
        StopTimer();
        if (alive && active && Running && !offline) timer = Ui.After(1500, () => Ui.Run(() => Call("")));
    }

    private void StopTimer()
    {
        timer?.Stop();
        timer = null;
    }

    private void Start()
    {
        if (busy || Running) return;
        Ui.Run(() => Call("start"));
    }

    /// <summary>一次响应 {data: {columns, rows, values}, at}</summary>
    private void Apply(JObj r)
    {
        data = r.ObjOrEmpty("data");
        at = r.Num("at");
        var rows = data.ArrOrEmpty("rows").Objs().ToList();
        for (var i = 0; i < rows.Count; i++) rows[i]["#"] = i + 1;
        var hasNode = rows.Any(x => x.Str("node").Length > 0);
        var sig = hasNode ? "node" : "";
        if (sig != colSig || table.Columns.Count == 0)
        {
            colSig = sig;
            table.SetColumns(Columns(hasNode));
        }
        table.SetRows(rows);
        if (rows.Count > 0) tableHost.Child = table.Host;
        else tableHost.Child = State is "running" or "idle"
            ? RedisKit.State("chart", L.T(State == "idle" ? "redis.bigkeys.state.idle" : "redis.bigkeys.state.running"))
            : RedisKit.State("search", L.T("redis.bigkeys.empty"));
        RenderByType();
        SyncEnabled();
        progress.Invalidate();
        goButton.Invalidate();
        status.Invalidate();
    }

    private static List<MonitorCol> Columns(bool node)
    {
        var list = new List<MonitorCol>
        {
            new("#", "#", r => r.Int("#").ToString(), true),
            new("key", L.T("redis.bigkeys.key"), r => r.Str("key")),
            new("type", L.T("redis.bigkeys.type"), r => r.Str("type")),
            new("bytes", L.T("redis.bigkeys.bytes"), r => MonitorFmt.NumOrNull(r["bytes"]) is { } b ? MonitorFmt.Bytes(b) : MonitorFmt.None, true),
            new("length", L.T("redis.bigkeys.length"), r => MonitorCol.Int(r, "length"), true),
            new("ttl", "TTL", r => r.Num("ttl", -1) < 0 ? MonitorFmt.None : MonitorFmt.Int(r["ttl"]), true),
        };
        if (node) list.Add(new MonitorCol("node", L.T("redis.bigkeys.node"), r => r.Str("node")));
        return list;
    }

    /// <summary>按类型汇总：兼容 {类型: {count, bytes}} 与 [{type, count, bytes}] 两种写法，按内存、键数降序</summary>
    private void RenderByType()
    {
        byType.Children.Clear();
        var list = new List<(string Type, double Count, double Bytes)>();
        if (V.Str("by_type") is { Length: > 0 } raw && Json.TryParse(raw, out var parsed))
        {
            if (parsed is JObj o)
                foreach (var kv in o)
                    if (kv.Value is JObj x) list.Add((kv.Key, x.Num("count"), x.Num("bytes")));
            if (parsed is JArr a)
                foreach (var x in a.Objs()) list.Add((x.Str("type"), x.Num("count"), x.Num("bytes")));
        }
        foreach (var (t, c, b) in list.OrderByDescending(x => x.Bytes).ThenByDescending(x => x.Count))
        {
            var chip = K.Row(8, K.Badge(t, TK.Text2, TK.Hover, 11), K.Text(L.T("redis.bigkeys.keysN", "n", RedisModel.Int(c)), 12.5, TK.Text),
                b > 0 ? K.Faint(MonitorFmt.Bytes(b), 12) : null);
            chip.Margin = new Thickness(0, 0, 22, 4);
            chip.MinWidth = 200;
            byType.Children.Add(chip);
        }
        byTypeBox.Visibility = list.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    private void OpenKey(JObj r)
    {
        if (offline || r.Str("key").Length == 0) return;
        DriverHosts.OpenData(ctx.Conn, "", r.Str("db", db), r.Str("key"));
    }

    // ================= 界面 =================

    private UIElement BuildGo()
    {
        if (Running)
        {
            var c = K.Button(L.T("redis.bigkeys.cancel"), () => Ui.Run(() => Call("cancel")), "stop");
            c.IsEnabled = !busy && !offline;
            return c;
        }
        var label = State == "idle" ? L.T("redis.bigkeys.start") : L.T("redis.bigkeys.rescan");
        var b = K.Button(label, Start, "play", BtnKind.Primary);
        b.IsEnabled = !busy;
        return b;
    }

    private UIElement? BuildProgress()
    {
        if (data == null) return null;
        var st = State;
        var label = K.Semi(L.T("redis.bigkeys.state." + st), 12.5, st switch { "running" => TK.Accent, "error" or "canceled" => TK.Warning, _ => TK.Text });
        var items = new List<UIElement?> { label };
        if (st != "idle")
        {
            var scanned = MonitorFmt.Num(V.Str("scanned"));
            var total = MonitorFmt.Num(V.Str("total"));
            var meter = new MonitorMeter { Width = 200, Percent = st == "done" ? 100 : total > 0 ? Math.Min(100, Math.Round(scanned / total * 100)) : 0, VerticalAlignment = VerticalAlignment.Center };
            items.Add(meter);
            items.Add(K.Text(L.T("redis.bigkeys.scanned", "n", MonitorFmt.Int(scanned), "total", total > 0 ? MonitorFmt.Int(total) : "—"), 12, TK.Text2));
            if (V.Str("db").Length > 0) items.Add(K.Text("db" + V.Str("db"), 12, TK.Text3));
            if (MonitorFmt.Num(V.Str("started_at")) > 0) items.Add(K.Text(MonitorFmt.Cell("datetime", MonitorFmt.Num(V.Str("started_at"))) as string ?? "", 12, TK.Text3));
            if (busy || st == "running") items.Add(K.Spin(13));
        }
        var row = K.Row(10, items);
        var col = K.Col(6, row, V.Str("error").Length > 0 ? RedisKit.ErrorBox(V.Str("error")) : null);
        return col;
    }

    // ================= 生命周期（IMonitorDriverPanel） =================

    public void SetActive(bool on)
    {
        if (!alive) return;
        var first = on && !everActive;
        if (on) everActive = true;
        if (active == on && !first) return;
        active = on;
        if (on) Ui.Run(() => Call(""));
        else StopTimer();
    }

    public void Refresh() => Ui.Run(() => Call(""));

    public void FocusSearch() => patternBox.FocusInput();

    public void Dispose()
    {
        alive = false;
        StopTimer();
    }
}

/// <summary>
/// 慢日志（通用监控页的 slow 分区，网页版 SlowLogPanel.vue，docs/drivers/redis.md §11）：SLOWLOG GET 的记录，按耗时、时间、客户端列出，
/// 点一条展开命令全文；可筛选；连接管理者可以清空整个慢日志（POST /monitor/action {section, action: reset}）。
/// </summary>
internal sealed class RedisSlowLogPanel : Border, IMonitorDriverPanel
{
    private readonly MonitorPanelContext ctx;
    private readonly bool offline;
    private List<JObj> rows = new();
    private double at;
    private string error = "";
    private bool loading, loaded, active, alive = true;
    private readonly HashSet<string> open = new(StringComparer.Ordinal);
    private readonly Field search;
    private readonly Region list, status, resetHost;
    private readonly Spinner spin = K.Spin(13);
    private readonly MonitorErrorStrip errorStrip = new();
    /// <summary>记录列表（常驻：展开一条时只重排条目，滚动位置不变）</summary>
    private readonly StackPanel items = new();
    private readonly ScrollViewer scroller;

    public RedisSlowLogPanel(MonitorPanelContext ctx) : this(ctx, false) { }

    private RedisSlowLogPanel(MonitorPanelContext ctx, bool offline)
    {
        this.ctx = ctx;
        this.offline = offline;
        search = MonitorUi.Search(L.T("common.search"), () => list!.Refresh());
        spin.Visibility = Visibility.Collapsed;
        var box = K.Box(items, TK.Bg, 6, TK.Border);
        box.ClipToBounds = true;
        scroller = MonitorUi.Page(box);
        list = new Region(BuildList, false);
        status = new Region(() => MonitorUi.StatusBar(
            loaded ? K.Text(Filtered().Count == rows.Count ? RedisModel.Int(rows.Count) + " " + L.T("table.rows") : L.T("monitor.rowCount", "n", Filtered().Count, "total", rows.Count), 12, TK.Text2) : null,
            K.Text(MonitorUi.Updated(at, 0), 12, TK.Text3)));
        resetHost = new Region(() =>
        {
            if (!CanReset) return null;
            var b = K.Button(L.T("redis.slow.reset"), () => Ui.Run(Reset), "trash", BtnKind.DangerGhost);
            b.IsEnabled = rows.Count > 0 && !offline;
            return b;
        });
        var toolbar = MonitorUi.Toolbar(search, K.Spacer(), spin, resetHost, K.IconButton("refresh", L.T("common.refresh") + " (F5)", Refresh));
        list.Refresh();
        Child = MonitorUi.Frame(toolbar, errorStrip, list, status);
        SetResourceReference(BackgroundProperty, TK.Bg);
        Loaded += (_, _) =>
        {
            if (!active && !loaded) SetActive(true);
        };
    }

    /// <summary>自测：用已经取到的 /monitor/slow 响应构造（不访问网络）</summary>
    public static RedisSlowLogPanel Sample(MonitorPanelContext ctx, JObj response)
    {
        var p = new RedisSlowLogPanel(ctx, true);
        p.Apply(response);
        if (p.rows.Count > 0) p.open.Add(Rid(p.rows[0], 0));
        p.list.Refresh();
        return p;
    }

    private bool CanReset => ctx.CanManage && ctx.Section.ArrOrEmpty("actions").Objs().Any(a => a.Str("id") == "reset");

    private static string Rid(JObj r, int i) => r.Str("node") + "/" + (r.Has("id") ? r.Str("id") : i.ToString());

    private List<JObj> Filtered()
    {
        var q = search.Text.Trim();
        if (q.Length == 0) return rows;
        return rows.Where(r => new[] { "command", "client", "client_name", "node" }.Any(k => MonitorTable.Has(r.Str(k), q))).ToList();
    }

    private async Task Load()
    {
        if (offline || !alive || loading) return;
        loading = true;
        spin.Visibility = Visibility.Visible;
        try
        {
            var r = await Core.Get(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/monitor/{Uri.EscapeDataString(ctx.Section.Str("id", "slow"))}");
            if (!alive) return;
            error = "";
            Apply(r);
        }
        catch (Exception e)
        {
            if (!alive) return;
            error = Errors.Text(e);
        }
        finally
        {
            loading = false;
            spin.Visibility = Visibility.Collapsed;
            errorStrip.Show(loaded && error.Length > 0 ? error : "", Refresh);
            list.Refresh();
            status.Invalidate();
        }
    }

    private void Apply(JObj r)
    {
        rows = r.ObjOrEmpty("data").ArrOrEmpty("rows").Objs().ToList();
        at = r.Num("at");
        loaded = true;
        list.Refresh();
        status.Invalidate();
        resetHost.Invalidate();
    }

    private async Task Reset()
    {
        if (offline) return;
        var lines = new List<string> { L.T("redis.slow.resetHint") };
        if (ctx.Prod) lines.Add(L.T("monitor.prodWarn", "name", ctx.Conn.Name));
        if (!Dialogs.Confirm(L.T("redis.slow.resetTitle"), string.Join("\n\n", lines), L.T("redis.slow.reset"), true)) return;
        try
        {
            await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/monitor/action", Json.O("section", ctx.Section.Str("id", "slow"), "action", "reset", "id", "*"));
            Toast.Success(L.T("redis.slow.resetDone"));
            await Load();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 界面 =================

    private UIElement BuildList()
    {
        if (!loaded) return error.Length > 0 ? MonitorUi.ErrorBox(error, Refresh) : MonitorUi.Loading();
        var shown = Filtered();
        if (shown.Count == 0) return MonitorUi.Message(rows.Count > 0 ? L.T("monitor.noMatch") : L.T("redis.slow.empty"), rows.Count > 0 ? "search" : "history");
        FillItems(shown);
        return scroller;
    }

    private void FillItems(List<JObj> shown)
    {
        var hasNode = rows.Any(r => r.Str("node").Length > 0);
        items.Children.Clear();
        for (var i = 0; i < shown.Count; i++) items.Children.Add(Item(shown[i], i, i == shown.Count - 1, hasNode));
    }

    private UIElement Item(JObj r, int i, bool last, bool hasNode)
    {
        var id = Rid(r, i);
        var isOpen = open.Contains(id);
        var dur = K.Text(MonitorFmt.Ms(r["duration"]), 12, TK.Warning, FontWeights.SemiBold);
        dur.MinWidth = 64;
        var meta = new List<UIElement?>
        {
            dur,
            K.Text(MonitorFmt.Cell("datetime", r["time"]) as string ?? "", 12, TK.Text3),
            r.Str("client").Length > 0 ? K.Text(r.Str("client"), 12, TK.Text3, mono: true) : null,
            r.Str("client_name").Length > 0 ? K.Badge(r.Str("client_name")) : null,
            hasNode && r.Str("node").Length > 0 ? K.Text(r.Str("node"), 12, TK.Text3, mono: true) : null,
            K.Spacer(),
            K.Faint("#" + r.Str("id"), 11.5),
        };
        var cmd = K.Text(r.Str("command"), 12, TK.Text, mono: true, wrap: isOpen);
        if (!isOpen)
        {
            cmd.TextTrimming = TextTrimming.CharacterEllipsis;
            cmd.TextWrapping = TextWrapping.NoWrap;
        }
        cmd.Margin = new Thickness(0, 4, 0, 0);
        var b = new Btn
        {
            Padding = new Thickness(12, 8, 12, 8), Cursor = Cursors.Hand, NormalKey = null, HoverKey = TK.Hover, PressedKey = TK.Hover,
            BorderThickness = new Thickness(0, 0, 0, last ? 0 : 1), BorderKey = TK.Border,
            Child = K.Col(0, K.Row(10, meta), cmd),
        };
        b.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text);
        b.Click += () =>
        {
            if (!open.Remove(id)) open.Add(id);
            FillItems(Filtered());
        };
        b.ContextMenu = K.Menu(new MenuSpec?[] { new(L.T("common.copy"), () => { if (Clipboard2.SetText(r.Str("command"))) Toast.Success(L.T("common.copied")); }, "copy") });
        b.UpdateLook();
        AutomationProperties2.SetName(b, r.Str("command"));
        return b;
    }

    // ================= 生命周期（IMonitorDriverPanel） =================

    public void SetActive(bool on)
    {
        if (!alive || active == on) return;
        active = on;
        if (on) Ui.Run(Load);
    }

    public void Refresh() => Ui.Run(Load);

    public void FocusSearch() => search.FocusInput();

    public void Dispose() => alive = false;
}
