using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>一条曲线：名称、颜色槽（1 蓝、2 橙）、各取样点的值（null 断开）与卡片上显示的当前值</summary>
internal sealed class MonitorSeries
{
    public string Name = "";
    public int Slot = 1;
    public double?[] Data = Array.Empty<double?>();
    public string Value = MonitorFmt.Dash;
}

/// <summary>一张监控曲线卡片的内容（同网页版 MetricChart 的 props + 卡片标题与当前值）</summary>
internal sealed class MonitorChartSpec
{
    public string Title = "";
    public string Tip = "";
    /// <summary>横轴（取样时刻；暂停后补的断点为空串）</summary>
    public List<string> Labels = new();
    public List<MonitorSeries> Series = new();
    /// <summary>提示框里的值</summary>
    public Func<double, string> TipFormat = v => MonitorFmt.Compact(v);
    /// <summary>纵轴刻度：compact（K / M）、bytes（KB / MB）、percent、ms</summary>
    public string Axis = "compact";
    /// <summary>纵轴单位后缀（例如 "/s"）</summary>
    public string AxisUnit = "";
    public double? Min = 0;
    public double? Max;
    /// <summary>只有整数（连接数）：刻度不出现小数</summary>
    public bool Integer;
}

/// <summary>
/// 监控曲线卡片：标题（可带 i 说明）、当前值（一条曲线显示大字，两条显示带颜色的图例），下面是折线图。
/// 折线图由核心 render.chart 按 ECharts option 排版（docs/desktop.md §8.5），SceneView 原生绘制：
/// 横轴是取样时刻（类目轴，提示框按时刻汇总各曲线的值），纵轴按数量级换算单位（K / MB / s）后交给核心出刻度；
/// 提示框里的值换成与卡片一致的格式。颜色取当前主题（图表系列色、文字色），切主题、改宽度时重新排版。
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

    /// <summary>第 1 条曲线蓝、第 2 条橙（同网页版监控图的配色：色盲也能区分）；取核心颜色表里当前主题的图表系列色，橙在 ECharts 默认色板的第 7 位</summary>
    public static Color SlotColor(int slot)
    {
        var s = Theme.ChartSeries;
        if (s.Length == 0) return Theme.Accent;
        if (slot <= 1) return s[0];
        return s.Length > 6 ? s[6] : s[Math.Min(1, s.Length - 1)];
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
        var (div, suffix) = AxisScale();
        try
        {
            var p = Json.O("chart", Json.O("kind", "echarts", "option", Option(div, suffix)), "width", w, "height", ChartHeight, "theme", Theme.ThemeName);
            var r = await Core.Obj("render.chart", p);
            if (my != seq || r.Obj("scene") is not { } scene) return;
            Polish(scene, suffix);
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

    /// <summary>纵轴按数据的数量级换算（核心只按字符串模板加单位）：返回除数与刻度后缀</summary>
    private (double Div, string Suffix) AxisScale()
    {
        double max = 0;
        foreach (var s in spec.Series)
            foreach (var v in s.Data)
                if (v is { } x && !double.IsNaN(x) && !double.IsInfinity(x))
                    max = Math.Max(max, Math.Abs(x));
        if (spec.Max is { } mx) max = Math.Max(max, Math.Abs(mx));
        switch (spec.Axis)
        {
            case "percent":
                return (1, "%");
            case "ms":
                if (max < 1000) return (1, " ms");
                if (max < 60000) return (1000, " s");
                if (max < 3600000) return (60000, " min");
                return (3600000, " h");
            case "bytes":
            {
                string[] u = { " B", " KB", " MB", " GB", " TB" };
                double div = 1;
                var i = 0;
                while (max / div >= 1024 && i < u.Length - 1)
                {
                    div *= 1024;
                    i++;
                }
                return (div, u[i] + spec.AxisUnit);
            }
            default:
            {
                string[] u = { "", "K", "M", "B", "T" };
                double div = 1;
                var i = 0;
                while (max / div >= 1000 && i < u.Length - 1)
                {
                    div *= 1000;
                    i++;
                }
                return (div, u[i] + spec.AxisUnit);
            }
        }
    }

    /// <summary>ECharts option（只用核心支持的子集，§8.5）：折线不画拐点、空值断开，单条曲线加 10% 面积底色</summary>
    private JObj Option(double div, string suffix)
    {
        var label = MonitorFmt.Hex(Theme.Text3);
        var grid = MonitorFmt.Hex(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.07 : 0.08));
        var axis = MonitorFmt.Hex(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.2 : 0.22));
        var single = spec.Series.Count == 1;
        var series = new JArr();
        foreach (var s in spec.Series)
        {
            var c = MonitorFmt.Hex(SlotColor(s.Slot));
            var data = new JArr(s.Data.Select(v => v is { } x && !double.IsNaN(x) && !double.IsInfinity(x) ? (object?)(x / div) : null));
            var o = Json.O("type", "line", "name", s.Name, "data", data, "showSymbol", false, "connectNulls", false,
                "lineStyle", Json.O("width", 2, "color", c), "itemStyle", Json.O("color", c));
            if (single) o["areaStyle"] = Json.O("color", c, "opacity", 0.1);
            series.Add(o);
        }
        var y = Json.O("type", "value", "splitNumber", 3, "axisLine", Json.O("show", false), "axisTick", Json.O("show", false),
            "splitLine", Json.O("lineStyle", Json.O("color", grid, "width", 1)),
            "axisLabel", Json.O("color", label, "fontSize", 10.5, "formatter", "{value}" + suffix));
        if (spec.Min is { } mn) y["min"] = mn / div;
        if (spec.Max is { } mx) y["max"] = mx / div;
        if (spec.Integer && div == 1) y["minInterval"] = 1;
        // 百分比轴上限固定 100：按 3 段取整会出现挤在一起的 90% 与 100%，改成 0 / 50 / 100
        if (spec.Axis == "percent" && spec.Max is 100) y["interval"] = 50;
        return Json.O(
            "animation", false,
            "grid", Json.O("left", 2, "right", 10, "top", 10, "bottom", 2, "containLabel", true),
            "tooltip", Json.O("trigger", "axis"),
            "xAxis", Json.O("type", "category", "boundaryGap", false, "data", new JArr(spec.Labels.Cast<object?>()),
                "axisTick", Json.O("show", false), "axisLine", Json.O("lineStyle", Json.O("color", axis)),
                "axisLabel", Json.O("color", label, "fontSize", 10.5)),
            "yAxis", y,
            "series", series);
    }

    /// <summary>
    /// 排版结果的收尾：提示框按类目各一条、与横轴同序（§8.5 axis 提示），把值换成卡片的格式（核心只会输出千分位数字）；
    /// 纵轴的 0 写成网页版的样子（0、0 B/s、0 ms，不出现 0K）。
    /// </summary>
    private void Polish(JObj scene, string suffix)
    {
        var tips = scene.ArrOrEmpty("tips");
        if (tips.Count == spec.Labels.Count)
            for (var i = 0; i < tips.Count; i++)
            {
                if (tips[i] is not JObj tip) continue;
                var rows = tip.ArrOrEmpty("rows");
                for (var k = 0; k < rows.Count && k < spec.Series.Count; k++)
                {
                    if (rows[k] is not JObj row) continue;
                    var data = spec.Series[k].Data;
                    row["value"] = i < data.Length && data[i] is { } v ? spec.TipFormat(v) : MonitorFmt.Dash;
                }
            }
        if (suffix.Length == 0) return;
        var zero = spec.Axis switch { "bytes" => "0 B" + spec.AxisUnit, "ms" => "0 ms", "percent" => "0%", _ => "0" };
        foreach (var it in scene.ArrOrEmpty("items"))
            if (it is JObj o && o.Str("t") == "text" && o.Str("anchor") == "end" && o.Str("s") == "0" + suffix)
                o["s"] = zero;
    }
}
