using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>一条曲线：名称、颜色槽（1 主色、2 次色）、各取样点的值（null 断开）、提示里的数值格式与卡片上显示的当前值</summary>
internal sealed class MonitorSeries
{
    public string Name = "";
    public int Slot = 1;
    public double?[] Data = Array.Empty<double?>();
    /// <summary>提示里这条曲线的数值格式（lemi_format，§8.5）；null 时用整张图的 Format</summary>
    public object? Format;
    public string Value = MonitorFmt.Dash;
}

/// <summary>一张监控曲线卡片的内容（同网页版 MetricChart 的 props + 卡片标题与当前值）</summary>
internal sealed class MonitorChartSpec
{
    public string Title = "";
    public string Tip = "";
    /// <summary>取样时刻（UTC 毫秒），与各曲线的 Data 一一对应；暂停后补的断点在这里也有一项（值为空，曲线在此断开）</summary>
    public List<double> Times = new();
    public List<MonitorSeries> Series = new();
    /// <summary>纵轴与提示的数值格式（lemi_format：bytes、bytes_rate、percent、duration_ms、ops、compact、number，或 {type, decimals, suffix}）</summary>
    public object Format = "compact";
    public double? Min = 0;
    public double? Max;
    /// <summary>只有整数（连接数）：刻度不出现小数</summary>
    public bool Integer;
}

/// <summary>
/// 监控曲线卡片：标题（可带 i 说明）、当前值（一条曲线显示大字，两条显示带颜色的图例），下面是折线图。
/// 折线图由核心 render.chart 按 ECharts option 排版（docs/desktop.md §8.5），SceneView 原生绘制：横轴是取样时刻（时间轴），
/// 纵轴刻度与提示里的值按 lemi_format 由核心格式化，曲线颜色取颜色表的 chart.monitor 两色（option.color），
/// 提示按坐标轴触发（tooltip.trigger = 'axis'），指示线由 SceneView 按 axis_tips 画。切主题、改宽度时重新排版。
/// </summary>
internal sealed class MonitorChartCard : Border
{
    public const double ChartHeight = 120;
    private readonly SceneView view = new() { HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top };
    private readonly Border chartHost;
    private readonly Border titleHost = new();
    private readonly Region values;
    private string shownTitle = "\0";
    private readonly DispatcherTimer resizeTimer;
    private readonly object renderKey = new();
    private MonitorChartSpec spec = new();
    private double renderedWidth = -1;
    private int seq;
    /// <summary>数据、主题或宽度变了还没重新排版（看不见时不排，显示出来再排）</summary>
    private bool dirty = true;

    public MonitorChartCard()
    {
        CornerRadius = new CornerRadius(6);
        BorderThickness = new Thickness(1);
        Padding = new Thickness(12, 10, 12, 6);
        SnapsToDevicePixels = true;
        SetResourceReference(BorderBrushProperty, TK.Border);
        SetResourceReference(BackgroundProperty, TK.Bg);
        values = new Region(BuildValues);
        chartHost = new Border { Height = ChartHeight, ClipToBounds = true, Margin = new Thickness(0, 6, 0, 0), Child = view };
        Child = K.Col(0, titleHost, K.Margin(values, 0, 2, 0, 0), chartHost);
        resizeTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(120) };
        resizeTimer.Tick += (_, _) =>
        {
            resizeTimer.Stop();
            if (Math.Abs(Math.Floor(chartHost.ActualWidth) - renderedWidth) < 1) return;
            dirty = true;
            Ui.Run(Render);
        };
        chartHost.SizeChanged += (_, _) =>
        {
            resizeTimer.Stop();
            resizeTimer.Start();
        };
        IsVisibleChanged += (_, _) =>
        {
            if (IsVisible && dirty) ScheduleRender();
        };
        Unloaded += (_, _) => resizeTimer.Stop();
        Theme.Changed.Watch(this, () =>
        {
            values.Invalidate();
            dirty = true;
            ScheduleRender();
        });
    }

    /// <summary>曲线颜色：第 1 条主色、第 2 条次色（颜色表 chart.monitor，同网页版 --viz-1 / --viz-2，色盲也能区分）</summary>
    public static Color SlotColor(int slot)
    {
        var m = Theme.ChartMonitor;
        if (m.Length == 0) return Theme.Accent;
        return m[Math.Max(0, Math.Min(m.Length - 1, slot - 1))];
    }

    /// <summary>取样时刻（UTC 毫秒）换成按本机钟点显示的值：核心把时间轴上的数值按 UTC 显示（§8.5），加上本机与 UTC 的时差</summary>
    public static double LocalMs(double utcMs)
    {
        try { return utcMs + TimeZoneInfo.Local.GetUtcOffset(DateTimeOffset.FromUnixTimeMilliseconds((long)utcMs).UtcDateTime).TotalMilliseconds; }
        catch (ArgumentOutOfRangeException) { return utcMs; }
    }

    public void Update(MonitorChartSpec s)
    {
        spec = s;
        // 标题与说明气泡只在变了时重建（每次取数都重建会把正在看的说明气泡关掉）
        if (s.Title + "\n" + s.Tip != shownTitle)
        {
            shownTitle = s.Title + "\n" + s.Tip;
            titleHost.Child = K.Row(4, K.Text(s.Title, 12, TK.Text2), s.Tip.Length > 0 ? K.Info(s.Tip) : null);
        }
        values.Invalidate();
        dirty = true;
        ScheduleRender();
    }

    private void ScheduleRender() => Ui.Coalesce(renderKey, () => Ui.Run(Render));

    /// <summary>当前值：一条曲线显示大字，两条显示带颜色的图例（颜色与曲线一致）</summary>
    private UIElement BuildValues()
    {
        FrameworkElement v;
        if (spec.Series.Count <= 1)
            v = K.Text(spec.Series.Count == 1 ? spec.Series[0].Value : MonitorFmt.Dash, 20, TK.Text, FontWeights.SemiBold);
        else
        {
            var wrap = new WrapPanel { Orientation = Orientation.Horizontal, VerticalAlignment = VerticalAlignment.Center };
            foreach (var s in spec.Series)
            {
                var key = new Border { Width = 12, Height = 2, CornerRadius = new CornerRadius(1), Background = Theme.BrushOf(SlotColor(s.Slot)), VerticalAlignment = VerticalAlignment.Center };
                var item = K.Row(6, key, K.Text(s.Value, 15, TK.Text, FontWeights.SemiBold), K.Text(s.Name, 12, TK.Text2));
                item.Margin = new Thickness(0, 0, 16, 0);
                wrap.Children.Add(item);
            }
            v = wrap;
        }
        v.MinHeight = 28;
        return v;
    }

    private async Task Render()
    {
        var w = Math.Floor(chartHost.ActualWidth);
        if (!IsVisible || w < 40 || spec.Series.Count == 0) return;
        var my = ++seq;
        renderedWidth = w;
        dirty = false;
        try
        {
            var p = Json.O("chart", Json.O("kind", "echarts", "option", Option(spec)), "width", w, "height", ChartHeight, "theme", Theme.ThemeName);
            var r = await Core.Obj("render.chart", p);
            if (my != seq || r.Obj("scene") is not { } scene) return;
            view.Scene = scene;
            if (!ReferenceEquals(chartHost.Child, view)) chartHost.Child = view;
        }
        catch (Exception e)
        {
            if (my != seq) return;
            var msg = K.Text(Errors.Text(e), 11.5, TK.Danger, wrap: true);
            msg.VerticalAlignment = VerticalAlignment.Center;
            msg.TextAlignment = TextAlignment.Center;
            chartHost.Child = msg;
        }
    }

    /// <summary>
    /// ECharts option（核心支持的子集，§8.5；同网页版 MetricChart）：时间轴 + 数值轴，折线不画拐点、空值断开，单条曲线加 10% 面积底色；
    /// 颜色放进 option.color（chart.monitor 两色，第 1 条主色、第 2 条次色），纵轴、提示的数值格式用 lemi_format（系列自己的优先），
    /// 提示按坐标轴触发，指示线为实线。
    /// </summary>
    public static JObj Option(MonitorChartSpec spec)
    {
        var label = Theme.Hex(Theme.Text3);
        var grid = Theme.Hex(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.07 : 0.08));
        var axis = Theme.Hex(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.2 : 0.22));
        var single = spec.Series.Count == 1;
        var series = new JArr();
        foreach (var s in spec.Series.OrderBy(x => x.Slot))
        {
            var data = new JArr();
            for (var i = 0; i < spec.Times.Count; i++)
            {
                var v = i < s.Data.Length ? s.Data[i] : null;
                data.Add(new JArr { LocalMs(spec.Times[i]), v is { } x && !double.IsNaN(x) && !double.IsInfinity(x) ? x : null });
            }
            var o = Json.O("type", "line", "name", s.Name, "data", data, "showSymbol", false, "connectNulls", false, "lineStyle", Json.O("width", 2));
            if (single) o["areaStyle"] = Json.O("opacity", 0.1);
            if (s.Format != null) o["lemi_format"] = Json.Clone(Json.Normalize(s.Format));
            series.Add(o);
        }
        var y = Json.O("type", "value", "splitNumber", 3, "lemi_format", Json.Clone(Json.Normalize(spec.Format)),
            "axisLine", Json.O("show", false), "axisTick", Json.O("show", false),
            "splitLine", Json.O("lineStyle", Json.O("color", grid, "width", 1)),
            "axisLabel", Json.O("color", label, "fontSize", 10.5));
        if (spec.Min is { } mn) y["min"] = mn;
        if (spec.Max is { } mx) y["max"] = mx;
        if (spec.Integer) y["minInterval"] = 1;
        // 百分比轴上限固定 100：按 3 段取整会出现挤在一起的 90% 与 100%，改成 0 / 50 / 100
        if (spec.Max is 100 && Json.AsString(spec.Format) == "percent") y["interval"] = 50;
        var xAxis = Json.O("type", "time", "boundaryGap", false, "splitNumber", 3,
            "axisTick", Json.O("show", false), "splitLine", Json.O("show", false), "axisLine", Json.O("lineStyle", Json.O("color", axis)),
            "axisLabel", Json.O("color", label, "fontSize", 10.5));
        // 刚开始取数时只有一个有值的取样点：时间轴的范围是一个点，核心会按整天展开（刻度成了 00:00、12:00），给它前后各 5 秒
        var valued = spec.Times.Where((t, i) => spec.Series.Any(s => i < s.Data.Length && s.Data[i] is { } v && !double.IsNaN(v) && !double.IsInfinity(v))).Distinct().ToList();
        if (valued.Count == 1)
        {
            xAxis["min"] = LocalMs(valued[0]) - 5000;
            xAxis["max"] = LocalMs(valued[0]) + 5000;
        }
        var colors = new JArr { Theme.Hex(SlotColor(1)), Theme.Hex(SlotColor(2)) };
        return Json.O(
            "animation", false,
            "color", colors,
            "grid", Json.O("left", 2, "right", 10, "top", 10, "bottom", 2, "containLabel", true),
            "tooltip", Json.O("trigger", "axis", "lemi_format", Json.Clone(Json.Normalize(spec.Format)),
                "axisPointer", Json.O("type", "line", "lineStyle", Json.O("color", axis, "width", 1, "type", "solid"))),
            "xAxis", xAxis,
            "yAxis", y,
            "series", series);
    }
}
