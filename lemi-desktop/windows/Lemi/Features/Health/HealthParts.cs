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

    /// <summary>提示里的一行：可带色点（状态色或曲线色）、名称、值</summary>
    internal readonly record struct TipRow(Color? Color, string Label, string Value);

    /// <summary>悬停提示卡片（与图表的提示同一外观：标题，下面每行「色点 名称 …… 值」）</summary>
    public static Border TipCard(string title, IEnumerable<TipRow> rows)
    {
        var items = new List<UIElement?> { K.Semi(title, 12) };
        foreach (var r in rows)
            items.Add(K.Row(6, r.Color is { } c ? K.Dot(c, 8) : null, K.Text(r.Label, 12, TK.Text2), K.Spacer(),
                r.Value.Length > 0 ? K.Margin(K.Text(r.Value, 12, TK.Text, FontWeights.SemiBold), 14, 0, 0, 0) : null));
        var card = K.Box(K.Col(4, items), TK.Elevated, 6, TK.Border, new Thickness(10, 7, 10, 8));
        card.MinWidth = 150;
        card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 12, ShadowDepth = 2, Direction = 270, Opacity = 0.18, Color = Colors.Black };
        card.Margin = new Thickness(0, 0, 10, 10);
        return card;
    }

    /// <summary>延迟曲线的两色（颜色表 chart.monitor：平均、P95）</summary>
    public static Color Monitor(int i) => Theme.ChartMonitor.Length > i ? Theme.ChartMonitor[i] : Theme.ChartSeries.Length > i ? Theme.ChartSeries[i] : Theme.Accent;
}

/// <summary>
/// 色块时间线（DrawingContext 自绘）：每个时间段一块，颜色取核心颜色表 health.up / partial / down / none（切主题重画）；
/// 超过 24 块时间隙变窄；悬停时描边并显示该段的提示（时间、可用率、检查与失败次数、平均与 P95 延迟）。
/// </summary>
internal sealed class HealthTimelineBar : FrameworkElement
{
    private List<JObj> buckets = new();
    private readonly Popup tip = new() { AllowsTransparency = true, Placement = PlacementMode.Relative, IsHitTestVisible = false };
    private int hover = -1;
    /// <summary>悬停提示的标题与各行</summary>
    public Func<JObj, (string Title, List<HealthUi.TipRow> Rows)>? Describe;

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
                var (title, rows) = Describe(buckets[i]);
                tip.Child = HealthUi.TipCard(title, rows);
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
/// 时间轴的点是本机的墙上时间文字（§8.5：带日期的文字按字面显示），所以刻度与提示都是本机时间；纵轴与提示的数值按 lemi_format
/// duration_ms；两条线的颜色取颜色表 chart.monitor；按坐标轴提示，竖直指示线由 SceneView 按 axis_tips 画。
/// 宽度变化、切换主题时重新请求；点图例开关系列（acts 累积后作为 state 带回）。
/// </summary>
internal sealed class HealthLatencyChart : Border
{
    private const double ChartHeight = 180;
    private readonly SceneView view = new();
    private readonly TextBlock error = K.Error("");
    private readonly JArr state = new();
    private List<string> times = new();
    private List<double?> avg = new(), p95 = new();
    private bool hourly, hasData;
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

    /// <summary>
    /// 换数据：times 是各时间段起点的本机时间文字（yyyy-MM-dd HH:mm），avg / p95 为毫秒（没有成功的检查为空）；
    /// hourly 为按小时（今天），否则按天。
    /// </summary>
    public void SetData(List<string> times, List<double?> avgMs, List<double?> p95Ms, bool hourly)
    {
        this.times = times;
        avg = avgMs;
        p95 = p95Ms;
        this.hourly = hourly;
        hasData = true;
        Ui.Run(Render);
    }

    private JObj Option()
    {
        JArr Data(List<double?> v) => new(times.Select((t, i) => (object?)new JArr(new object?[] { t, i < v.Count ? v[i] : null })));
        return Json.O(
            "animation", false,
            "color", Json.A(Theme.Hex(HealthUi.Monitor(0)), Theme.Hex(HealthUi.Monitor(1))),
            "grid", Json.O("left", 4, "right", 12, "top", 28, "bottom", 4, "containLabel", true),
            "legend", Json.O("top", 0, "right", 0, "itemWidth", 12, "itemHeight", 2, "icon", "rect", "textStyle", Json.O("fontSize", 11.5)),
            "tooltip", Json.O("trigger", "axis", "axisPointer", Json.O("type", "line", "lineStyle", Json.O("width", 1))),
            // 刻度同网页版：按小时显示「时:分」，按天显示「月-日」（不在零点改显示日期）
            "xAxis", Json.O("type", "time", "axisTick", Json.O("show", false), "splitLine", Json.O("show", false),
                "axisLabel", Json.O("fontSize", 11, "formatter", hourly ? "{HH}:{mm}" : "{MM}-{dd}")),
            "yAxis", Json.O("type", "value", "min", 0, "splitNumber", 3, "lemi_format", "duration_ms", "axisLabel", Json.O("fontSize", 11)),
            "series", Json.A(
                Json.O("name", L.T("health.avgLatency"), "type", "line", "showSymbol", true, "symbol", "circle", "symbolSize", 4, "connectNulls", false,
                    "lineStyle", Json.O("width", 2), "data", Data(avg)),
                Json.O("name", L.T("health.p95"), "type", "line", "showSymbol", true, "symbol", "circle", "symbolSize", 3, "connectNulls", false,
                    "lineStyle", Json.O("width", 1.5, "type", "dashed"), "data", Data(p95))));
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
