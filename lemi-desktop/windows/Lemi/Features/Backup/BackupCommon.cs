using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Media.Animation;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>备份页的格式化（网页版 modules/backup/api.ts 的 formatBytes、formatDuration、percent 与 lib/time.ts 的 formatDate，口径逐字一致）</summary>
internal static class BackupFmt
{
    public static string Bytes(double n)
    {
        if (double.IsNaN(n) || n <= 0) return "0 B";
        string[] units = { "B", "KB", "MB", "GB", "TB", "PB" };
        var i = 0;
        var v = n;
        while (v >= 1024 && i < units.Length - 1)
        {
            v /= 1024;
            i++;
        }
        var s = v >= 100 || i == 0 ? Math.Round(v, MidpointRounding.AwayFromZero).ToString("0", CultureInfo.InvariantCulture) : v.ToString("0.0", CultureInfo.InvariantCulture);
        return s + " " + units[i];
    }

    public static string Duration(double ms)
    {
        if (double.IsNaN(ms) || ms <= 0) return "—";
        var s = (long)Math.Round(ms / 1000, MidpointRounding.AwayFromZero);
        if (s < 60) return Math.Max(s, 1) + "s";
        var m = s / 60;
        if (m < 60) return $"{m}m {s % 60}s";
        return $"{m / 60}h {m % 60}m";
    }

    /// <summary>yyyy-MM-dd HH:mm（本机时区）</summary>
    public static string Date(double unixMs) =>
        unixMs <= 0 ? "" : DateTimeOffset.FromUnixTimeMilliseconds((long)unixMs).ToLocalTime().ToString("yyyy-MM-dd HH:mm", CultureInfo.InvariantCulture);

    public static string Relative(double unixMs) => Fmt.Relative(unixMs);

    /// <summary>千分位（同网页版 toLocaleString）</summary>
    public static string Num(double n) => n.ToString("N0", CultureInfo.CurrentCulture);

    /// <summary>进度百分比：有表数按表算，否则按字节（备份看已处理字节，还原与校验看已读写字节）；算不出为 null（显示流动条）</summary>
    public static int? Percent(JObj? p)
    {
        if (p == null) return null;
        var tablesTotal = p.Num("tables_total");
        if (tablesTotal > 0) return (int)Math.Min(100, Math.Round(p.Num("tables_done") / tablesTotal * 100, MidpointRounding.AwayFromZero));
        var total = p.Num("total");
        if (total > 0) return (int)Math.Min(100, Math.Round((p.Str("kind") == "backup" ? p.Num("bytes") : p.Num("written")) / total * 100, MidpointRounding.AwayFromZero));
        return null;
    }
}

/// <summary>
/// 计划表达式（与服务端 sched.Spec 同构，网页版 agent-tasks/schedule.ts）：每小时 / 每天 / 每周 / 每月 / cron / 仅手动 + 时区。
/// Clean 只留当前类型需要的字段（免得服务端校验到无关字段）；Describe 按界面语言生成描述。
/// </summary>
internal static class BackupSchedule
{
    public static readonly string[] Kinds = { "daily", "weekly", "monthly", "hourly", "cron", "manual" };

    public static JObj Clean(JObj s)
    {
        var kind = s.Str("kind", "manual");
        var o = Json.O("kind", kind);
        if (kind != "manual" && s.Str("timezone").Length > 0) o["timezone"] = s.Str("timezone");
        if (kind == "hourly") o["minute"] = s.Int("minute");
        if (kind is "daily" or "weekly" or "monthly") o["time"] = s.Str("time").Length > 0 ? s.Str("time") : "09:00";
        if (kind == "weekly") o["weekdays"] = Json.A(Weekdays(s));
        if (kind == "monthly") o["day"] = s.Int("day") > 0 ? s.Int("day") : 1;
        if (kind == "cron") o["cron"] = s.Str("cron").Trim();
        return o;
    }

    public static List<int> Weekdays(JObj s) => s.ArrOrEmpty("weekdays").Select(x => (int)Json.AsNumber(x)).Distinct().OrderBy(x => x).ToList();

    public static string Describe(JObj? s)
    {
        if (s == null) return "";
        switch (s.Str("kind"))
        {
            case "manual": return L.T("tasks.desc.manual");
            case "hourly": return L.T("tasks.desc.hourly", "m", s.Int("minute").ToString("00", CultureInfo.InvariantCulture));
            case "daily": return L.T("tasks.desc.daily", "t", s.Str("time"));
            case "weekly":
                var days = Weekdays(s).Select(n => L.T("tasks.wd." + n));
                return L.T("tasks.desc.weekly", "d", string.Join(L.IsZh ? "、" : ", ", days), "t", s.Str("time"));
            case "monthly": return L.T("tasks.desc.monthly", "d", s.Int("day"), "t", s.Str("time"));
            case "cron": return L.T("tasks.desc.cron", "c", s.Str("cron"));
        }
        return "";
    }
}

/// <summary>
/// 实时进度（网页版 api.ts 的 live / onProgress）：服务器实时通道推来的 backup_progress（备份、还原、校验，spec §23.5）
/// 按「服务器 + 任务 ID」记下最新一条；done 后保留 4 秒再移除，界面据此刷新。整个程序只订阅一次核心事件。
/// </summary>
internal static class BackupLive
{
    private static readonly Dictionary<string, JObj> Live = new(StringComparer.Ordinal);
    private static readonly List<Action<string, JObj>> Listeners = new();
    private static IDisposable? subscription;

    /// <summary>任何任务的进度变化（合并到下一次消息处理时通知；进度条据此自己刷新）</summary>
    public static readonly Observable Changed = new();

    public static void Start()
    {
        if (subscription != null) return;
        subscription = Core.On("server.event", p =>
        {
            if (p.Str("t") != "backup_progress") return;
            var d = p.Obj("d");
            var id = d?.Str("id") ?? "";
            if (d == null || id.Length == 0) return;
            var server = p.Str("server");
            var key = server + "/" + id;
            Live[key] = d;
            foreach (var fn in Listeners.ToArray())
            {
                try { fn(server, d); }
                catch (Exception e) { Log.Error("备份进度处理出错：" + e.Message); }
            }
            Ui.Coalesce(Changed, Changed.Notify);
            if (d.Bool("done"))
                Ui.After(4000, () =>
                {
                    if (!Live.TryGetValue(key, out var cur) || !cur.Bool("done")) return;
                    Live.Remove(key);
                    Changed.Notify();
                });
        });
    }

    /// <summary>订阅每一条进度（返回值 Dispose 取消）；标签关闭、对话框关闭时取消</summary>
    public static IDisposable Subscribe(Action<string, JObj> fn)
    {
        Listeners.Add(fn);
        return new Unsub(() => Listeners.Remove(fn));
    }

    private sealed class Unsub : IDisposable
    {
        private Action? a;
        public Unsub(Action a) { this.a = a; }
        public void Dispose() { a?.Invoke(); a = null; }
    }

    public static JObj? Get(string server, string id) => id.Length > 0 && Live.TryGetValue(server + "/" + id, out var p) ? p : null;

    /// <summary>某台服务器某个空间里还在进行的任务</summary>
    public static IEnumerable<JObj> Running(string server, string ws, string kind) =>
        Live.Where(kv => kv.Key.StartsWith(server + "/", StringComparison.Ordinal)).Select(kv => kv.Value)
            .Where(p => !p.Bool("done") && p.Str("kind") == kind && p.Str("workspace_id") == ws);

    /// <summary>本机内核上还在进行的备份与还原（退出 Lemi 会中断它们，退出确认里列出）</summary>
    public static int RunningLocal => Live.Count(kv => kv.Key.StartsWith("local/", StringComparison.Ordinal) && !kv.Value.Bool("done"));

    /// <summary>某个计划正在运行的备份</summary>
    public static JObj? ForPlan(string server, string ws, string planId) => Running(server, ws, "backup").FirstOrDefault(p => p.Str("plan_id") == planId);
}

/// <summary>
/// 一个工作空间的备份数据（备份页与设置里的存储目标页共用）：计划、存储目标、目标类型（只取一次）、最近 200 条运行记录
/// （每个计划的上次结果与 24 小时统计）。接口照网页版 BackupView.vue 的 load()。
/// </summary>
internal sealed class BackupData
{
    public readonly string Server, Ws;
    public List<JObj> Plans = new(), Targets = new(), Kinds = new(), Recent = new();
    public bool Loaded, Loading;
    public string Error = "";
    private bool? instanceAdmin;
    private int seq;
    public readonly Observable Changed = new();

    public BackupData(string server, string ws)
    {
        Server = server;
        Ws = ws;
    }

    public ServerInfo? ServerInfo => AppState.Server(Server);
    public WorkspaceInfo? Workspace => AppState.Workspace(Server, Ws);
    public bool Connected => ServerInfo?.Connected == true && Workspace != null;
    public bool AtLeast(string role) => Workspace?.AtLeast(role) ?? false;
    /// <summary>实例管理员（本地目录类型的存储目标只对它开放）</summary>
    public bool InstanceAdmin => instanceAdmin ?? ServerInfo?.IsAdmin ?? false;
    public string P(string rest) => $"/workspaces/{Ws}/backups{rest}";
    public List<ConnInfo> Conns => AppState.CachedConns(Server, Ws)?.List ?? new List<ConnInfo>();
    public ConnInfo? Conn(string id) => Conns.FirstOrDefault(c => c.Id == id);
    /// <summary>能做备份的连接（同网页版：驱动描述里有备份方式的，见 BackupDrivers.Backupable）</summary>
    public List<ConnInfo> BackupConns => Conns.Where(Backupable).OrderBy(c => c.Name, StringComparer.CurrentCultureIgnoreCase).ToList();
    public static bool Backupable(ConnInfo c) => BackupDrivers.Backupable(c);

    public JObj? Kind(string id) => Kinds.FirstOrDefault(k => k.Str("id") == id);
    public string KindName(string id) => Kind(id) is { } k ? BackupUi.KindName(k) : id;
    public string TargetName(string id) => Targets.FirstOrDefault(t => t.Str("id") == id)?.Str("name") is { Length: > 0 } n ? n : id;

    /// <summary>重新取数据；withRuns=false 时不取运行记录（设置页只要目标与计划）</summary>
    public async Task Load(bool withRuns = true)
    {
        var my = ++seq;
        Loading = true;
        Changed.Notify();
        try
        {
            await AppState.Connections(Server, Ws);
            var plans = Core.Get(Server, P("/plans"));
            var targets = Core.Get(Server, P("/targets"));
            var kinds = Kinds.Count > 0 ? null : Core.Get(Server, P("/kinds"));
            var runs = withRuns ? Core.Get(Server, P("/runs"), Json.O("limit", 200)) : null;
            var rp = await plans;
            var rt = await targets;
            var rk = kinds == null ? null : await kinds;
            var rr = runs == null ? null : await runs;
            if (my != seq) return;
            Plans = rp.ArrOrEmpty("plans").Objs().ToList();
            Targets = rt.ArrOrEmpty("targets").Objs().ToList();
            if (rk != null)
            {
                Kinds = rk.ArrOrEmpty("kinds").Objs().ToList();
                if (rk.Has("is_instance_admin")) instanceAdmin = rk.Bool("is_instance_admin");
            }
            if (rr != null) Recent = rr.ArrOrEmpty("runs").Objs().ToList();
            Error = "";
        }
        catch (Exception e)
        {
            if (my == seq) Error = Errors.Text(e);
        }
        finally
        {
            if (my == seq)
            {
                Loaded = true;
                Loading = false;
                Changed.Notify();
            }
        }
    }

    /// <summary>每个计划最近一次运行（Recent 按时间倒序）</summary>
    public Dictionary<string, JObj> LastRuns()
    {
        var d = new Dictionary<string, JObj>();
        foreach (var r in Recent)
        {
            var pid = r.Str("plan_id");
            if (pid.Length > 0 && !d.ContainsKey(pid)) d[pid] = r;
        }
        return d;
    }

    /// <summary>使用某个存储目标的计划</summary>
    public List<JObj> PlansUsing(string targetId) => Plans.Where(p => p.Strs("targets").Contains(targetId)).ToList();
}

/// <summary>备份页的小部件：状态、类型图标与名称、方式名、标题行、信息框、所属窗口</summary>
internal static class BackupUi
{
    /// <summary>取「前缀 + 值」的文案，没有这个键时直接显示值（服务端新增的状态、方式等）</summary>
    public static string Tr(string prefix, string value) => L.Has(prefix + value) ? L.T(prefix + value) : value;

    public static string Method(string m) => Tr("backup.method.", m);

    /// <summary>还原方式的名称（还原向导、还原记录；网页版 methodLabel）</summary>
    public static string RestoreMethod(string m) => m switch
    {
        "mysql" => L.T("backup.restore.methodMysql"),
        "psql" => L.T("backup.restore.methodPsql"),
        "mongorestore" => L.T("backup.restore.methodMongorestore"),
        "lemi" => L.T("backup.restore.methodLemi"),
        "sqlite_file" => L.T("backup.restore.methodFile"),
        "commands" => L.T("backup.restore.methodCommands"),
        _ => m,
    };

    public static string KindName(JObj k) => L.IsZh ? k.Str("name") : k.Str("name_en", k.Str("name"));

    public static string KindIcon(string kind) => kind switch
    {
        "local" => "folder",
        "sftp" => "terminal",
        "webdav" => "globe",
        "ftp" => "upload",
        "smb" => "server",
        "baidu" => "cloud",
        _ => "cloud-up",
    };

    /// <summary>连接的图标：有驱动图标用驱动图标（彩色），否则文件 / 服务器</summary>
    public static string ConnIcon(ConnInfo? c) => c == null ? "server" : IconSet.Has(c.Driver) ? c.Driver : c.Driver == "sqlite" ? "file" : "server";

    private static (string Fg, string Bg, string Icon) StatusLook(string status) => status switch
    {
        "success" or "ok" => (TK.Success, TK.Hover, "success"),
        "failed" => (TK.Danger, TK.DangerSoft, "error"),
        "canceled" => (TK.Warning, TK.WarningSoft, "stop"),
        "running" => (TK.Accent, TK.AccentSoft, ""),
        _ => (TK.Text2, TK.Hover, "clock"),
    };

    /// <summary>表格里的状态：图标 + 文字（运行中为转圈）</summary>
    public static FrameworkElement Status(string status)
    {
        var (fg, _, icon) = StatusLook(status);
        UIElement ic = status == "running" ? K.Spin(12) : K.Icon(icon, 13, fg);
        return K.Row(5, ic, K.Text(Tr("backup.status.", status), 12, fg));
    }

    public static Border StatusBadge(string status)
    {
        var (fg, bg, _) = StatusLook(status);
        return K.Badge(Tr("backup.status.", status), fg, bg, 11);
    }

    /// <summary>还原校验状态（空串为未校验）</summary>
    public static Border VerifyBadge(string v)
    {
        var (fg, bg, _) = StatusLook(v == "" ? "none" : v);
        return K.Badge(Tr("backup.verify.", v), fg, bg, 11);
    }

    public static FrameworkElement VerifyIcon(string v)
    {
        var (fg, _, _) = StatusLook(v);
        return IconTip(v == "ok" ? "check" : v == "failed" ? "warning" : "clock", 12, fg, Tr("backup.verify.", v));
    }

    /// <summary>带悬停提示的小图标（图标本身不接收鼠标，套一层透明底才有提示）</summary>
    public static FrameworkElement IconTip(string icon, double size, string fg, string tip)
    {
        var b = new Border { Background = System.Windows.Media.Brushes.Transparent, Padding = new Thickness(1), Child = K.Icon(icon, size, fg), VerticalAlignment = VerticalAlignment.Center };
        return K.Tip(b, tip);
    }

    /// <summary>对话框、页面里的小节标题（可带说明气泡）</summary>
    public static FrameworkElement Head(string title, string? info = null, UIElement? extra = null)
    {
        var r = K.Row(4, K.Text(title, 12.5, TK.Text, FontWeights.SemiBold), info == null ? null : K.Info(info), extra == null ? null : K.Spacer(), extra);
        r.Margin = new Thickness(0, 14, 0, 8);
        return r;
    }

    /// <summary>带图标的信息框（错误、警告、成功）</summary>
    public static Border Note(string kind, UIElement content)
    {
        var (fg, bg, icon) = kind switch
        {
            "danger" => (TK.Danger, TK.DangerSoft, "error"),
            "warning" => (TK.Warning, TK.WarningSoft, "warning"),
            "success" => (TK.Success, TK.Hover, "success"),
            _ => (TK.Accent, TK.AccentSoft, "info"),
        };
        return K.Box(K.Row(8, K.Top(K.Margin(K.Icon(icon, 14, fg), 0, 1, 0, 0)), K.Grow(content)), bg, 6, null, new Thickness(10, 8, 10, 8));
    }

    public static Border Note(string kind, string text)
    {
        var fg = kind switch { "danger" => TK.Danger, "warning" => TK.Warning, _ => TK.Text };
        return Note(kind, K.Selectable(text, 12, fg));
    }

    /// <summary>空状态：图标 + 一句话 + 说明气泡 + 按钮</summary>
    public static FrameworkElement Empty(string icon, string text, string? info = null, FrameworkElement? action = null)
    {
        var col = K.Col(10, K.Center(K.Icon(icon, 30, TK.Text3)), K.Center(K.Row(4, K.Text(text, 13, TK.Text2), info == null ? null : K.Info(info))), action == null ? null : K.Center(action));
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.Margin = new Thickness(0, 48, 0, 48);
        return col;
    }

    /// <summary>对话框属于发起它的窗口（设置窗口、另一个对话框），不在主窗口后面</summary>
    public static void OwnTo(Window d, DependencyObject? anchor)
    {
        if (anchor == null) return;
        var w = anchor as Window ?? Window.GetWindow(anchor);
        if (w != null && w != d && w.IsLoaded) d.Owner = w;
    }

    /// <summary>加载中按钮：转圈 + 文字，不可点</summary>
    public static Btn BusyButton(string text, double height = 26)
    {
        var b = new Btn { CornerRadius = new CornerRadius(5), Height = height, Padding = new Thickness(10, 0, 11, 0), NormalKey = TK.Elevated, BorderKey = TK.BorderStrong, BorderThickness = new Thickness(1) };
        b.SetResourceReference(TextElement.ForegroundProperty, TK.Text);
        b.Child = K.Row(6, K.Spin(12), K.Label(text));
        b.UpdateLook();
        // 进行中：不能再点，但不像禁用那样整体变淡
        b.IsHitTestVisible = false;
        b.Focusable = false;
        b.Opacity = 0.85;
        return b;
    }

    /// <summary>小号按钮（表格行里用）</summary>
    public static Btn Small(string text, Action click, string? icon = null, BtnKind kind = BtnKind.Secondary, bool enabled = true)
    {
        var b = K.Button(text, click, icon, kind, enabled, 24);
        b.MinWidth = 0;
        b.Padding = new Thickness(icon != null && text.Length == 0 ? 5 : 9, 0, 9, 0);
        return b;
    }
}

/// <summary>
/// 紧凑表格（备份页的计划、运行记录、存储目标、还原记录共用）：表头 + 行；行可悬停高亮、点击、双击、右键菜单，单元格放任意控件。
/// scroll 为 true 时只有表体滚动，表头固定（右边留出滚动条的宽度保持对齐）；放在设置页这类本身会滚动的容器里时用 false。
/// </summary>
internal sealed class BackupTable : Border
{
    internal sealed record Col(string Header, GridLength Width, bool Right = false);

    private readonly List<Col> cols;
    private readonly Grid header;
    private readonly StackPanel rows = new();
    public int RowCount => rows.Children.Count;

    public BackupTable(IEnumerable<Col> columns, bool scroll)
    {
        cols = columns.ToList();
        header = NewGrid();
        for (var i = 0; i < cols.Count; i++)
        {
            var t = K.Text(cols[i].Header, 11.5, TK.Text2, FontWeights.SemiBold);
            if (cols[i].Right) t.HorizontalAlignment = HorizontalAlignment.Right;
            var cell = new Border { Padding = new Thickness(8, 0, 8, 0), Child = t };
            Grid.SetColumn(cell, i);
            header.Children.Add(cell);
        }
        var head = K.Box(header, TK.BgAlt, 0, TK.Border, new Thickness(0, 6, 0, 6), new Thickness(0, 0, 0, 1));
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = scroll ? new GridLength(1, GridUnitType.Star) : GridLength.Auto });
        g.Children.Add(head);
        UIElement bodyHost = rows;
        if (scroll)
        {
            var sv = K.Scroll(rows);
            // 出现竖向滚动条时表头右边让出同样的宽度，列才对得齐
            sv.ScrollChanged += (_, _) => header.Margin = new Thickness(0, 0, Math.Max(0, sv.ActualWidth - sv.ViewportWidth), 0);
            bodyHost = sv;
        }
        Grid.SetRow(bodyHost, 1);
        g.Children.Add(bodyHost);
        Child = g;
    }

    private Grid NewGrid()
    {
        var g = new Grid();
        foreach (var c in cols) g.ColumnDefinitions.Add(new ColumnDefinition { Width = c.Width });
        return g;
    }

    public void Clear() => rows.Children.Clear();

    /// <summary>加一行。cells 与列一一对应（null 表示空格）；click 单击（也是回车）、dbl 双击、menu 右键菜单</summary>
    public Btn Add(IList<UIElement?> cells, Action? click = null, Action? dbl = null, IEnumerable<MenuSpec?>? menu = null, string? tip = null)
    {
        var g = NewGrid();
        for (var i = 0; i < cols.Count && i < cells.Count; i++)
        {
            var c = cells[i];
            if (c == null) continue;
            Region.Detach(c);
            if (cols[i].Right && c is FrameworkElement fe) fe.HorizontalAlignment = HorizontalAlignment.Right;
            var host = new Border { Padding = new Thickness(8, 0, 8, 0), Child = c, VerticalAlignment = VerticalAlignment.Center };
            Grid.SetColumn(host, i);
            g.Children.Add(host);
        }
        var b = new Btn { Child = g, Padding = new Thickness(0, 5, 0, 5), MinHeight = 32, NormalKey = null, HoverKey = TK.Hover, PressedKey = TK.Pressed, BorderKey = TK.Border, BorderThickness = new Thickness(0, 0, 0, 1) };
        b.SetResourceReference(TextElement.ForegroundProperty, TK.Text);
        if (click != null) b.Click += click;
        else b.Cursor = Cursors.Arrow;
        if (dbl != null) b.DoubleClick += dbl;
        if (menu != null) b.ContextMenu = K.Menu(menu);
        if (tip != null) K.Tip(b, tip);
        b.UpdateLook();
        rows.Children.Add(b);
        return b;
    }

    /// <summary>占满整行的内容（分组标题、空状态、加载更多）</summary>
    public Border AddFull(UIElement content, string? bg = null, bool line = true)
    {
        Region.Detach(content);
        var b = K.Box(content, bg, 0, line ? TK.Border : null, new Thickness(8, 6, 8, 6), line ? new Thickness(0, 0, 0, 1) : new Thickness(0));
        rows.Children.Add(b);
        return b;
    }
}

/// <summary>进度条：能算出百分比时按比例，否则显示来回流动的一段（同网页版 ProgressBar.vue 的 indet）</summary>
internal sealed class BackupBar : Border
{
    private readonly Border fill = new() { CornerRadius = new CornerRadius(2), HorizontalAlignment = HorizontalAlignment.Left };
    private readonly TranslateTransform slide = new();
    private double? pct = -1;
    private bool animating;

    public BackupBar()
    {
        Height = 4;
        CornerRadius = new CornerRadius(2);
        ClipToBounds = true;
        SnapsToDevicePixels = true;
        SetResourceReference(BackgroundProperty, TK.Hover);
        fill.SetResourceReference(BackgroundProperty, TK.Accent);
        fill.RenderTransform = slide;
        Child = fill;
        SizeChanged += (_, _) => Layout(true);
        Unloaded += (_, _) => StopSlide();
        Loaded += (_, _) => Layout(true);
    }

    public double? Percent
    {
        get => pct;
        set
        {
            if (pct == value) return;
            var modeChanged = pct.HasValue != value.HasValue;
            pct = value;
            Layout(modeChanged);
        }
    }

    private void Layout(bool restart)
    {
        var w = ActualWidth;
        if (w <= 0) return;
        if (pct is { } p)
        {
            StopSlide();
            fill.Width = Math.Max(0, Math.Min(100, p)) / 100 * w;
            return;
        }
        fill.Width = Math.Max(24, w * 0.3);
        if (animating && !restart) return;
        var a = new DoubleAnimation(-fill.Width, w, TimeSpan.FromMilliseconds(1200)) { RepeatBehavior = RepeatBehavior.Forever, EasingFunction = new SineEase { EasingMode = EasingMode.EaseInOut } };
        slide.BeginAnimation(TranslateTransform.XProperty, a);
        animating = true;
    }

    private void StopSlide()
    {
        slide.BeginAnimation(TranslateTransform.XProperty, null);
        slide.X = 0;
        animating = false;
    }
}

/// <summary>
/// 运行中任务的进度（网页版 ProgressBar.vue）：阶段与百分比、已处理字节、行数、语句数、速度、当前表；
/// 自己订阅实时进度刷新，没有进度数据时收起。initial 是接口返回的 progress（实时消息到之前先显示它）。
/// </summary>
internal sealed class BackupProgressView : Border
{
    private readonly string server, id;
    private readonly bool compact;
    private readonly JObj? initial;
    private readonly BackupBar bar = new();
    private readonly TextBlock phase = K.Text("", 11.5, TK.Accent, FontWeights.SemiBold);
    private readonly TextBlock detail = K.Text("", 11.5, TK.Text3);
    private readonly TextBlock table = K.Text("", 11.5, TK.Text3);

    public BackupProgressView(string server, string id, bool compact, JObj? initial = null)
    {
        this.server = server;
        this.id = id;
        this.compact = compact;
        this.initial = initial;
        var line = compact ? K.Row(10, phase, K.Grow(detail)) : K.Row(10, phase, detail, K.Grow(table));
        Child = K.Col(4, bar, line);
        if (compact) MaxWidth = 460;
        BackupLive.Changed.Watch(this, Update);
        Update();
    }

    public JObj? Current => BackupLive.Get(server, id) ?? initial;

    private void Update()
    {
        var p = Current;
        Visibility = p == null ? Visibility.Collapsed : Visibility.Visible;
        if (p == null) return;
        var pct = BackupFmt.Percent(p);
        bar.Percent = pct;
        phase.Text = PhaseLabel(p) + (pct is { } x ? " " + x + "%" : "");
        detail.Text = Detail(p);
        var tb = p.Str("table");
        table.Text = !compact && tb.Length > 0 ? L.T("backup.run.tableAt", "t", (p.Str("database").Length > 0 ? p.Str("database") + "." : "") + tb) : "";
    }

    public static string PhaseLabel(JObj p)
    {
        var ph = p.Str("phase");
        var k = ph == "running" && p.Str("kind") != "backup" ? "running_" + p.Str("kind") : ph;
        return L.Has("backup.phase." + k) ? L.T("backup.phase." + k) : ph;
    }

    public static string Detail(JObj p)
    {
        var parts = new List<string>();
        var bytes = p.Str("kind") == "backup" ? p.Num("bytes") : p.Num("written") > 0 ? p.Num("written") : p.Num("bytes");
        if (bytes > 0) parts.Add(BackupFmt.Bytes(bytes));
        if (p.Num("rows") > 0) parts.Add(L.T("backup.run.rowsN", "n", BackupFmt.Num(p.Num("rows"))));
        if (p.Num("statements") > 0) parts.Add(L.T("backup.restore.statements", "n", BackupFmt.Num(p.Num("statements"))));
        if (p.Num("speed") > 0) parts.Add(L.T("backup.run.speed", "v", BackupFmt.Bytes(p.Num("speed"))));
        return string.Join(" · ", parts);
    }
}
