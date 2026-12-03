using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Shapes;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>健康检查页的格式化与小部件（同网页版 HealthView.vue 的 pct / ms / formatDate）</summary>
internal static class HealthUi
{
    /// <summary>可为空的数值（null 表示这段时间没有数据）</summary>
    public static double? N(JObj o, string k) => o[k] is double d ? d : null;

    /// <summary>可用率：截断到两位小数（99.999% 不显示成 100.00%）</summary>
    public static string Pct(double? v) => v is { } x ? (Math.Floor(x * 10000) / 100).ToString("0.00", CultureInfo.InvariantCulture) + "%" : "—";

    public static string Ms(double? v) => v is { } x ? Json.FormatNumber(x) + " ms" : "—";

    public static DateTime Local(double unixMs) => DateTimeOffset.FromUnixTimeMilliseconds((long)unixMs).ToLocalTime().DateTime;

    public static string Date(double unixMs, bool withTime = false) =>
        Local(unixMs).ToString(withTime ? "yyyy-MM-dd HH:mm" : "yyyy-MM-dd", CultureInfo.InvariantCulture);

    /// <summary>连接的状态：关掉了检查的为 disabled，其余取服务端的 unknown / up / down</summary>
    public static string StatusOf(JObj it) => it.Bool("enabled", true) ? it.Str("status", "unknown") : "disabled";

    /// <summary>状态圆点：在线绿、下线红、其余灰（颜色随主题）</summary>
    public static Ellipse Dot(string status, double size = 8)
    {
        var e = new Ellipse { Width = size, Height = size, VerticalAlignment = VerticalAlignment.Center };
        e.SetResourceReference(Shape.FillProperty, status switch { "up" => TK.Success, "down" => TK.Danger, _ => TK.BorderStrong });
        return e;
    }

    /// <summary>色块的状态（核心颜色表 health.up / down / partial / none）</summary>
    public static string BucketStatus(JObj b) => b.Str("status") is "up" or "down" or "partial" ? b.Str("status") : "none";

    /// <summary>悬停提示卡片（与图表的提示同一外观）</summary>
    public static Border TipCard(string title, string body)
    {
        var card = K.Box(K.Col(3, K.Semi(title, 12), body.Length > 0 ? K.Text(body, 12, TK.Text2) : null), TK.Elevated, 6, TK.Border, new Thickness(10, 7, 10, 8));
        card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 12, ShadowDepth = 2, Direction = 270, Opacity = 0.18, Color = Colors.Black };
        card.Margin = new Thickness(0, 0, 10, 10);
        return card;
    }
}

/// <summary>
/// 本机时区的 IANA 名称（时间线的 tz 参数，按它分「今天」与自然日）。.NET Framework 只有 Windows 时区 ID，这里按 CLDR windowsZones
///（001 地区）对照；对照表里没有时按当前 UTC 偏移取 Etc/GMT±N（只有整点偏移有），都不行返回 null（不传 tz，服务器按自己的时区分格）。
/// </summary>
internal static class HealthTz
{
    private const string Map =
        "Dateline Standard Time=Etc/GMT+12|UTC-11=Etc/GMT+11|Aleutian Standard Time=America/Adak|Hawaiian Standard Time=Pacific/Honolulu|" +
        "Marquesas Standard Time=Pacific/Marquesas|Alaskan Standard Time=America/Anchorage|UTC-09=Etc/GMT+9|Pacific Standard Time (Mexico)=America/Tijuana|" +
        "UTC-08=Etc/GMT+8|Pacific Standard Time=America/Los_Angeles|US Mountain Standard Time=America/Phoenix|Mountain Standard Time (Mexico)=America/Mazatlan|" +
        "Mountain Standard Time=America/Denver|Yukon Standard Time=America/Whitehorse|Central America Standard Time=America/Guatemala|" +
        "Central Standard Time=America/Chicago|Easter Island Standard Time=Pacific/Easter|Central Standard Time (Mexico)=America/Mexico_City|" +
        "Canada Central Standard Time=America/Regina|SA Pacific Standard Time=America/Bogota|Eastern Standard Time (Mexico)=America/Cancun|" +
        "Eastern Standard Time=America/New_York|Haiti Standard Time=America/Port-au-Prince|Cuba Standard Time=America/Havana|" +
        "US Eastern Standard Time=America/Indiana/Indianapolis|Turks And Caicos Standard Time=America/Grand_Turk|Paraguay Standard Time=America/Asuncion|" +
        "Atlantic Standard Time=America/Halifax|Venezuela Standard Time=America/Caracas|Central Brazilian Standard Time=America/Cuiaba|" +
        "SA Western Standard Time=America/La_Paz|Pacific SA Standard Time=America/Santiago|Newfoundland Standard Time=America/St_Johns|" +
        "Tocantins Standard Time=America/Araguaina|E. South America Standard Time=America/Sao_Paulo|SA Eastern Standard Time=America/Cayenne|" +
        "Argentina Standard Time=America/Argentina/Buenos_Aires|Greenland Standard Time=America/Godthab|Montevideo Standard Time=America/Montevideo|" +
        "Magallanes Standard Time=America/Punta_Arenas|Saint Pierre Standard Time=America/Miquelon|Bahia Standard Time=America/Bahia|UTC-02=Etc/GMT+2|" +
        "Mid-Atlantic Standard Time=Etc/GMT+2|Azores Standard Time=Atlantic/Azores|Cape Verde Standard Time=Atlantic/Cape_Verde|UTC=Etc/UTC|" +
        "GMT Standard Time=Europe/London|Greenwich Standard Time=Atlantic/Reykjavik|Sao Tome Standard Time=Africa/Sao_Tome|" +
        "Morocco Standard Time=Africa/Casablanca|W. Europe Standard Time=Europe/Berlin|Central Europe Standard Time=Europe/Budapest|" +
        "Romance Standard Time=Europe/Paris|Central European Standard Time=Europe/Warsaw|W. Central Africa Standard Time=Africa/Lagos|" +
        "Jordan Standard Time=Asia/Amman|GTB Standard Time=Europe/Bucharest|Middle East Standard Time=Asia/Beirut|Egypt Standard Time=Africa/Cairo|" +
        "E. Europe Standard Time=Europe/Chisinau|Syria Standard Time=Asia/Damascus|West Bank Standard Time=Asia/Hebron|" +
        "South Africa Standard Time=Africa/Johannesburg|FLE Standard Time=Europe/Kiev|Israel Standard Time=Asia/Jerusalem|" +
        "South Sudan Standard Time=Africa/Juba|Kaliningrad Standard Time=Europe/Kaliningrad|Sudan Standard Time=Africa/Khartoum|" +
        "Libya Standard Time=Africa/Tripoli|Namibia Standard Time=Africa/Windhoek|Arabic Standard Time=Asia/Baghdad|Turkey Standard Time=Europe/Istanbul|" +
        "Arab Standard Time=Asia/Riyadh|Belarus Standard Time=Europe/Minsk|Russian Standard Time=Europe/Moscow|E. Africa Standard Time=Africa/Nairobi|" +
        "Volgograd Standard Time=Europe/Volgograd|Iran Standard Time=Asia/Tehran|Arabian Standard Time=Asia/Dubai|Astrakhan Standard Time=Europe/Astrakhan|" +
        "Azerbaijan Standard Time=Asia/Baku|Russia Time Zone 3=Europe/Samara|Mauritius Standard Time=Indian/Mauritius|Saratov Standard Time=Europe/Saratov|" +
        "Georgian Standard Time=Asia/Tbilisi|Caucasus Standard Time=Asia/Yerevan|Afghanistan Standard Time=Asia/Kabul|West Asia Standard Time=Asia/Tashkent|" +
        "Qyzylorda Standard Time=Asia/Qyzylorda|Ekaterinburg Standard Time=Asia/Yekaterinburg|Pakistan Standard Time=Asia/Karachi|" +
        "India Standard Time=Asia/Kolkata|Sri Lanka Standard Time=Asia/Colombo|Nepal Standard Time=Asia/Kathmandu|Central Asia Standard Time=Asia/Almaty|" +
        "Bangladesh Standard Time=Asia/Dhaka|Omsk Standard Time=Asia/Omsk|Myanmar Standard Time=Asia/Yangon|SE Asia Standard Time=Asia/Bangkok|" +
        "Altai Standard Time=Asia/Barnaul|W. Mongolia Standard Time=Asia/Hovd|North Asia Standard Time=Asia/Krasnoyarsk|" +
        "N. Central Asia Standard Time=Asia/Novosibirsk|Tomsk Standard Time=Asia/Tomsk|China Standard Time=Asia/Shanghai|" +
        "North Asia East Standard Time=Asia/Irkutsk|Singapore Standard Time=Asia/Singapore|W. Australia Standard Time=Australia/Perth|" +
        "Taipei Standard Time=Asia/Taipei|Ulaanbaatar Standard Time=Asia/Ulaanbaatar|Aus Central W. Standard Time=Australia/Eucla|" +
        "Transbaikal Standard Time=Asia/Chita|Tokyo Standard Time=Asia/Tokyo|North Korea Standard Time=Asia/Pyongyang|Korea Standard Time=Asia/Seoul|" +
        "Yakutsk Standard Time=Asia/Yakutsk|Cen. Australia Standard Time=Australia/Adelaide|AUS Central Standard Time=Australia/Darwin|" +
        "E. Australia Standard Time=Australia/Brisbane|AUS Eastern Standard Time=Australia/Sydney|West Pacific Standard Time=Pacific/Port_Moresby|" +
        "Tasmania Standard Time=Australia/Hobart|Vladivostok Standard Time=Asia/Vladivostok|Lord Howe Standard Time=Australia/Lord_Howe|" +
        "Bougainville Standard Time=Pacific/Bougainville|Russia Time Zone 10=Asia/Srednekolymsk|Magadan Standard Time=Asia/Magadan|" +
        "Norfolk Standard Time=Pacific/Norfolk|Sakhalin Standard Time=Asia/Sakhalin|Central Pacific Standard Time=Pacific/Guadalcanal|" +
        "Russia Time Zone 11=Asia/Kamchatka|New Zealand Standard Time=Pacific/Auckland|UTC+12=Etc/GMT-12|Fiji Standard Time=Pacific/Fiji|" +
        "Kamchatka Standard Time=Asia/Kamchatka|Chatham Islands Standard Time=Pacific/Chatham|UTC+13=Etc/GMT-13|Tonga Standard Time=Pacific/Tongatapu|" +
        "Samoa Standard Time=Pacific/Apia|Line Islands Standard Time=Pacific/Kiritimati";

    private static Dictionary<string, string>? table;

    public static string? Iana()
    {
        try
        {
            var local = TimeZoneInfo.Local;
            // 非 Windows 环境（Mono 等）本来就是 IANA 名称
            if (local.Id.IndexOf('/') > 0) return local.Id;
            if (table == null)
            {
                var t = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
                foreach (var pair in Map.Split('|'))
                {
                    var i = pair.IndexOf('=');
                    if (i > 0) t[pair.Substring(0, i)] = pair.Substring(i + 1);
                }
                table = t;
            }
            if (table.TryGetValue(local.Id, out var iana)) return iana;
            var off = local.GetUtcOffset(DateTime.UtcNow);
            if (off.Minutes != 0 || off.Seconds != 0 || off.Hours < -12 || off.Hours > 14) return null;
            // Etc/GMT 的符号与习惯相反：UTC+8 写作 Etc/GMT-8
            return off.Hours == 0 ? "Etc/UTC" : "Etc/GMT" + (off.Hours > 0 ? "-" : "+") + Math.Abs(off.Hours).ToString(CultureInfo.InvariantCulture);
        }
        catch { return null; }
    }
}

/// <summary>
/// 色块时间线（DrawingContext 自绘）：每个时间段一块，颜色取核心颜色表 health.up / partial / down / none（切主题重画）；
/// 超过 24 块时间隙变窄；悬停显示该段的时间、可用率、检查与失败次数、平均延迟。
/// </summary>
internal sealed class HealthTimelineBar : FrameworkElement
{
    private List<JObj> buckets = new();
    private readonly Popup tip = new() { AllowsTransparency = true, Placement = PlacementMode.Relative, IsHitTestVisible = false };
    private int hover = -1;
    /// <summary>悬停提示的标题与正文</summary>
    public Func<JObj, (string Title, string Body)>? Describe;

    public HealthTimelineBar()
    {
        Height = 30;
        SnapsToDevicePixels = true;
        Theme.Changed.Watch(this, InvalidateVisual);
        MouseLeave += (_, _) => SetHover(-1, default);
        Unloaded += (_, _) => SetHover(-1, default);
    }

    public void SetBuckets(IEnumerable<JObj> list)
    {
        buckets = list.ToList();
        SetHover(-1, default);
        InvalidateVisual();
    }

    /// <summary>每块的宽度与间隙</summary>
    private (double Width, double Gap) Slots()
    {
        var n = buckets.Count;
        if (n == 0) return (0, 0);
        double gap = n > 24 ? 2 : 3;
        var w = (ActualWidth - gap * (n - 1)) / n;
        if (w < 2)
        {
            gap = 0;
            w = ActualWidth / n;
        }
        return (w, gap);
    }

    protected override void OnRender(DrawingContext dc)
    {
        // 透明底：间隙里也能接住鼠标
        dc.DrawRectangle(Brushes.Transparent, null, new Rect(0, 0, ActualWidth, ActualHeight));
        var (w, gap) = Slots();
        if (w <= 0) return;
        var outline = Theme.PenOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.55 : 0.45), 1);
        for (var i = 0; i < buckets.Count; i++)
        {
            var r = new Rect(i * (w + gap), 0, Math.Max(1, w), ActualHeight);
            var fill = Theme.BrushOf(Theme.Health(HealthUi.BucketStatus(buckets[i])));
            if (i == hover) dc.DrawRoundedRectangle(fill, outline, Rect.Inflate(r, -0.5, -0.5), 2, 2);
            else dc.DrawRoundedRectangle(fill, null, r, 2, 2);
        }
    }

    protected override void OnMouseMove(MouseEventArgs e)
    {
        base.OnMouseMove(e);
        var p = e.GetPosition(this);
        var (w, gap) = Slots();
        if (w <= 0)
        {
            SetHover(-1, default);
            return;
        }
        var i = (int)Math.Floor(p.X / (w + gap));
        SetHover(i >= 0 && i < buckets.Count ? i : -1, p);
    }

    private void SetHover(int i, Point at)
    {
        if (i != hover)
        {
            hover = i;
            InvalidateVisual();
            if (i >= 0 && Describe != null)
            {
                var (title, body) = Describe(buckets[i]);
                tip.Child = HealthUi.TipCard(title, body);
            }
        }
        if (i < 0 || Describe == null)
        {
            tip.IsOpen = false;
            return;
        }
        tip.PlacementTarget = this;
        tip.HorizontalOffset = at.X + 12;
        tip.VerticalOffset = ActualHeight + 6;
        tip.IsOpen = true;
    }
}

/// <summary>
/// 延迟曲线（网页版 LatencyChart.vue）：每个时间段的平均与 P95 延迟（只统计成功的检查），核心 render.chart 排版、SceneView 原生绘制。
/// 宽度变化、切换主题时重新请求；点图例开关系列（acts 累积后作为 state 带回）。
/// </summary>
internal sealed class HealthLatencyChart : Border
{
    private const double ChartHeight = 180;
    private readonly SceneView view = new();
    private readonly TextBlock error = K.Error("");
    private readonly JArr state = new();
    private List<string> labels = new();
    private List<double?> avg = new(), p95 = new();
    private bool hasData;
    private double lastWidth;
    private int seq;
    private readonly DispatcherTimer resizeTimer;

    public HealthLatencyChart()
    {
        Height = ChartHeight;
        error.Visibility = Visibility.Collapsed;
        error.VerticalAlignment = VerticalAlignment.Center;
        var g = new Grid();
        g.Children.Add(view);
        g.Children.Add(error);
        Child = g;
        view.ActInvoked += a =>
        {
            state.Add(a);
            Ui.Run(Render);
        };
        resizeTimer = new DispatcherTimer { Interval = TimeSpan.FromMilliseconds(200) };
        resizeTimer.Tick += (_, _) =>
        {
            resizeTimer.Stop();
            if (Math.Abs(ActualWidth - lastWidth) > 4) Ui.Run(Render);
        };
        SizeChanged += (_, _) =>
        {
            resizeTimer.Stop();
            resizeTimer.Start();
        };
        Theme.Changed.Watch(this, () => Ui.Run(Render));
    }

    public void SetData(List<string> x, List<double?> avgMs, List<double?> p95Ms)
    {
        labels = x;
        avg = avgMs;
        p95 = p95Ms;
        hasData = true;
        Ui.Run(Render);
    }

    private JObj Option()
    {
        // 两条线的颜色同网页版（--viz-1、--viz-2），坐标轴、网格、文字颜色由核心按主题给
        var s1 = Theme.Dark ? "#3987e5" : "#2a78d6";
        var s2 = Theme.Dark ? "#d95926" : "#eb6834";
        static JArr Data(List<double?> v) => new(v.Select(x => (object?)x));
        return Json.O(
            "animation", false,
            "grid", Json.O("left", 4, "right", 12, "top", 28, "bottom", 4, "containLabel", true),
            "legend", Json.O("top", 0, "right", 0, "itemWidth", 12, "itemHeight", 2, "icon", "rect", "textStyle", Json.O("fontSize", 11.5)),
            "tooltip", Json.O("trigger", "axis"),
            "xAxis", Json.O("type", "category", "boundaryGap", false, "data", labels, "axisTick", Json.O("show", false), "axisLabel", Json.O("fontSize", 11)),
            "yAxis", Json.O("type", "value", "min", 0, "splitNumber", 3, "axisLabel", Json.O("fontSize", 11, "formatter", "{value} ms")),
            "series", Json.A(
                Json.O("name", L.T("health.avgLatency"), "type", "line", "showSymbol", true, "symbol", "circle", "symbolSize", 4, "connectNulls", false,
                    "lineStyle", Json.O("width", 2, "color", s1), "itemStyle", Json.O("color", s1), "data", Data(avg)),
                Json.O("name", L.T("health.p95"), "type", "line", "showSymbol", true, "symbol", "circle", "symbolSize", 3, "connectNulls", false,
                    "lineStyle", Json.O("width", 1.5, "color", s2, "type", "dashed"), "itemStyle", Json.O("color", s2), "data", Data(p95))));
    }

    private async Task Render()
    {
        if (!hasData || ActualWidth < 60) return;
        var my = ++seq;
        lastWidth = ActualWidth;
        try
        {
            var p = Json.O("chart", Json.O("kind", "echarts", "option", Option()), "width", Math.Floor(lastWidth), "height", ChartHeight, "theme", Theme.ThemeName);
            if (state.Count > 0) p["state"] = state;
            var r = await Core.Obj("render.chart", p);
            if (my != seq) return;
            view.Scene = r.Obj("scene");
            error.Visibility = Visibility.Collapsed;
        }
        catch (Exception e)
        {
            if (my != seq) return;
            error.Text = Errors.Text(e);
            error.Visibility = Visibility.Visible;
        }
    }
}

/// <summary>
/// 选择通知渠道（网页版 notify/ChannelPicker.vue，多选）：显示已选渠道，点开列出本空间的渠道（停用的变灰、右侧是渠道类型）；
/// 还没有渠道时提示，管理员可以去「通知渠道」设置页。
/// </summary>
internal sealed class HealthChannelPicker : Btn
{
    private readonly string server, ws;
    private readonly bool admin;
    private readonly List<string> selected;
    private List<JObj> channels = new();
    private readonly Dictionary<string, string> kinds = new();
    public event Action? Changed;

    public HealthChannelPicker(string server, string ws, IEnumerable<string> selected, bool admin)
    {
        this.server = server;
        this.ws = ws;
        this.admin = admin;
        this.selected = selected.ToList();
        CornerRadius = new CornerRadius(4);
        BorderThickness = new Thickness(1);
        Padding = new Thickness(6, 3, 6, 3);
        MinHeight = 26;
        MaxWidth = 420;
        NormalKey = TK.Input;
        HoverKey = TK.Input;
        PressedKey = TK.Input;
        BorderKey = TK.BorderStrong;
        HoverBorderKey = TK.Text3;
        UpdateLook();
        Click += OpenMenu;
        AutomationProperties2.SetName(this, L.T("health.channels"));
        Render();
        Ui.Run(Load);
    }

    public List<string> Selected => selected.ToList();

    private async Task Load()
    {
        try
        {
            var tk = Core.Get(server, $"/workspaces/{ws}/notify/kinds");
            var tc = Core.Get(server, $"/workspaces/{ws}/notify/channels");
            await Task.WhenAll(tk, tc);
            kinds.Clear();
            foreach (var k in tk.Result.ArrOrEmpty("kinds").Objs())
                kinds[k.Str("id")] = !L.IsZh && k.Str("name_en").Length > 0 ? k.Str("name_en") : k.Str("name");
            channels = tc.Result.ArrOrEmpty("channels").Objs().ToList();
        }
        catch (Exception e) { Log.Error("取通知渠道失败：" + e.Message); }
        Render();
    }

    private void Render()
    {
        var chips = new WrapPanel { VerticalAlignment = VerticalAlignment.Center };
        var shown = selected.Select(id => channels.FirstOrDefault(c => c.Str("id") == id)).OfType<JObj>().ToList();
        if (shown.Count == 0) chips.Children.Add(K.Margin(K.Text(L.T("notify.none"), 12, TK.Text3), 2, 0, 0, 0));
        foreach (var c in shown)
        {
            var chip = K.Box(K.Row(4, K.Icon("bell", 12, TK.Text2), K.Text(c.Str("name"), 11.5, TK.Text)), TK.Hover, 10, null, new Thickness(7, 1, 9, 2));
            chip.Margin = new Thickness(0, 1, 4, 1);
            chips.Children.Add(chip);
        }
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.Children.Add(chips);
        var caret = K.Icon("chevron-down", 14, TK.Text3);
        caret.Margin = new Thickness(6, 0, 0, 0);
        Grid.SetColumn(caret, 1);
        g.Children.Add(caret);
        Child = g;
    }

    /// <summary>「通知渠道」设置页（通知模块登记的空间设置页）</summary>
    private static string? ManagePage() =>
        (SettingsWindow.Pages.FirstOrDefault(p => p.Id == "notify-channels")
         ?? SettingsWindow.Pages.FirstOrDefault(p => p.Group == "workspace" && p.Id.StartsWith("notify", StringComparison.Ordinal)))?.Id;

    private void OpenMenu()
    {
        var m = new ContextMenu { PlacementTarget = this, Placement = PlacementMode.Bottom, MinWidth = Math.Max(240, ActualWidth) };
        if (channels.Count == 0)
        {
            m.Items.Add(new MenuItem { Header = L.T("notify.noChannels"), IsEnabled = false });
            if (admin && ManagePage() is { } page)
            {
                var go = new MenuItem { Header = L.T("notify.manageChannels") + "…", Icon = K.Icon("settings", 14, TK.Text2) };
                go.Click += (_, _) => Ui.Post(() => SettingsWindow.Open(page, server, ws));
                m.Items.Add(go);
            }
        }
        foreach (var c in channels)
        {
            var id = c.Str("id");
            var on = c.Bool("enabled", true);
            var name = K.Text(c.Str("name"), 12, on ? TK.Text : TK.Text3);
            var kind = K.Text(kinds.TryGetValue(c.Str("kind"), out var kn) ? kn : c.Str("kind"), 11.5, TK.Text3);
            kind.Margin = new Thickness(16, 0, 0, 0);
            var header = new Grid { MinWidth = 200 };
            header.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            header.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            header.Children.Add(name);
            Grid.SetColumn(kind, 1);
            header.Children.Add(kind);
            var mi = new MenuItem { Header = header, IsCheckable = true, IsChecked = selected.Contains(id), StaysOpenOnClick = true };
            mi.Click += (_, _) =>
            {
                selected.Remove(id);
                if (mi.IsChecked) selected.Add(id);
                Render();
                Changed?.Invoke();
            };
            m.Items.Add(mi);
        }
        m.IsOpen = true;
    }
}
