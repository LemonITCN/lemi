using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 监控标签里的一个分区（进程、状态、变量……）。同网页版：只在显示时挂载，切走即释放；
/// 第一次显示时取数，自动刷新的分区在标签切到后台时暂停、回到前台时立即取一次再接着刷新。
/// </summary>
internal abstract class MonitorPane
{
    protected readonly MonitorTab Tab;
    private FrameworkElement? view;
    private bool started;

    protected MonitorPane(MonitorTab tab) { Tab = tab; }

    protected bool Alive { get; private set; } = true;
    protected bool Active { get; private set; }

    public FrameworkElement View => view ??= Build();

    protected abstract FrameworkElement Build();

    /// <summary>标签在前台 / 后台（所在标签激活状态变化、分区挂载时调用）</summary>
    public void SetActive(bool active)
    {
        if (!Alive) return;
        var was = Active;
        Active = active;
        if (active && !started)
        {
            started = true;
            _ = View;
            OnStart();
            return;
        }
        if (started && was != active) OnActiveChanged(active);
    }

    /// <summary>第一次显示：取数</summary>
    protected virtual void OnStart() { }

    /// <summary>标签切到前台 / 后台</summary>
    protected virtual void OnActiveChanged(bool active) { }

    /// <summary>F5</summary>
    public virtual void Refresh() { }

    /// <summary>Ctrl+F：聚焦筛选框</summary>
    public virtual void FocusSearch() { }

    /// <summary>切走分区或关闭标签：停掉定时器</summary>
    public virtual void Dispose() => Alive = false;
}

/// <summary>定时刷新（Ui.Every）：换间隔时重开，标签切到后台或关闭时停掉</summary>
internal sealed class MonitorPoller
{
    private DispatcherTimer? timer;

    public void Start(int ms, Action tick)
    {
        Stop();
        if (ms > 0) timer = Ui.Every(ms, tick);
    }

    public void Stop()
    {
        timer?.Stop();
        timer = null;
    }
}

/// <summary>监控页通用的界面部件：工具栏、状态栏、加载 / 出错 / 空状态、筛选框、自动刷新间隔、详情区</summary>
internal static class MonitorUi
{
    /// <summary>分区的骨架：工具栏、出错提示条、内容、状态栏</summary>
    public static Grid Frame(UIElement toolbar, UIElement? strip, UIElement content, UIElement? status)
    {
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        void Add(UIElement? e, int row)
        {
            if (e == null) return;
            Region.Detach(e);
            Grid.SetRow(e, row);
            g.Children.Add(e);
        }
        Add(toolbar, 0);
        Add(strip, 1);
        Add(content, 2);
        Add(status, 3);
        return g;
    }

    public static Border Toolbar(params UIElement?[] items)
    {
        var row = K.Row(8, items);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, new Thickness(10, 5, 8, 5), new Thickness(0, 0, 0, 1));
        b.MinHeight = 37;
        return b;
    }

    public static Border StatusBar(UIElement? left, UIElement? right)
    {
        var row = K.Row(8, left, K.Spacer(), right);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, new Thickness(12, 0, 10, 0), new Thickness(0, 1, 0, 0));
        b.Height = 26;
        return b;
    }

    /// <summary>状态栏右侧：更新于 10:20:30 · 每 5 秒</summary>
    public static string Updated(double at, int everySec) =>
        at <= 0 ? "" : L.T("monitor.updated", "time", MonitorFmt.Clock(at)) + (everySec > 0 ? " · " + L.T("monitor.everyN", "n", everySec) : "");

    public static FrameworkElement Loading()
    {
        var row = K.Row(8, K.Spin(16), K.Text(L.T("common.loading"), 12.5, TK.Text3));
        row.HorizontalAlignment = HorizontalAlignment.Center;
        row.VerticalAlignment = VerticalAlignment.Center;
        return row;
    }

    /// <summary>居中的提示（空状态、连接不存在）；可带图标与一个按钮</summary>
    public static FrameworkElement Message(string text, string? icon = null, string? button = null, Action? click = null)
    {
        var t = K.Text(text, 12.5, TK.Text3, wrap: true);
        t.TextAlignment = TextAlignment.Center;
        t.MaxWidth = 460;
        var col = K.Col(10,
            icon == null ? null : K.Center(K.Icon(icon, 26, TK.Text3)),
            K.Center(t),
            button != null && click != null ? K.Center(K.Button(button, click, "refresh")) : null);
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.VerticalAlignment = VerticalAlignment.Center;
        col.Margin = new Thickness(24);
        return col;
    }

    /// <summary>还没有数据时取数失败：错误原文（可选中复制）+ 重试</summary>
    public static FrameworkElement ErrorBox(string message, Action retry)
    {
        var text = K.Selectable(message, 12.5, TK.Danger);
        var col = K.Col(10,
            K.Row(8, K.Top(K.Icon("error", 15, TK.Danger)), K.Grow(text)),
            K.Left(K.Button(L.T("common.retry"), retry, "refresh")));
        var box = K.Box(col, TK.DangerSoft, 6, null, new Thickness(12, 10, 12, 10));
        box.Margin = new Thickness(16, 14, 16, 14);
        box.VerticalAlignment = VerticalAlignment.Top;
        box.MaxWidth = 900;
        box.HorizontalAlignment = HorizontalAlignment.Left;
        return box;
    }

    /// <summary>已经有数据、这次刷新失败：内容上方的一条提示（数据保留）</summary>
    public static FrameworkElement ErrorStrip(string message, Action retry)
    {
        var text = K.Text(message, 12, TK.Danger);
        K.Tip(text, message);
        var row = K.Row(8, K.Icon("error", 14, TK.Danger), K.Grow(text), K.Link(L.T("common.retry"), retry));
        return K.Box(row, TK.DangerSoft, 0, TK.Border, new Thickness(12, 5, 12, 5), new Thickness(0, 0, 0, 1));
    }

    /// <summary>工具栏上的筛选框（输入后合并到下一次消息处理时筛选，Esc 清空）</summary>
    public static Field Search(string placeholder, Action changed, double width = 240)
    {
        var f = new Field("", placeholder) { Width = width };
        var key = new object();
        f.Changed += _ => Ui.Coalesce(key, changed, DispatcherPriority.Input);
        f.Escaped += () => f.Text = "";
        AutomationProperties2.SetName(f.Box, placeholder);
        return f;
    }

    /// <summary>自动刷新间隔（时钟图标 + 下拉）</summary>
    public static FrameworkElement IntervalPicker(IEnumerable<(string Value, string Label)> options, string value, Action<string> changed)
    {
        var combo = K.Combo(options, value, changed, 78);
        AutomationProperties2.SetName(combo, L.T("monitor.autoRefresh"));
        var row = K.Row(4, K.Icon("clock", 14, TK.Text3), combo);
        K.Tip(row, L.T("monitor.autoRefresh"));
        return row;
    }

    /// <summary>不刷新 / 2s / 5s / 10s（另加分区自己的默认间隔）</summary>
    public static List<(string Value, string Label)> Intervals(int extra = 0)
    {
        var list = new List<int> { 0, 2, 5, 10 };
        if (extra > 0 && !list.Contains(extra)) list.Add(extra);
        list.Sort();
        return list.Select(v => (v.ToString(), v == 0 ? L.T("monitor.off") : v + "s")).ToList();
    }

    /// <summary>「前 N」条数下拉</summary>
    public static FrameworkElement LimitPicker(int[] options, int value, Action<int> changed)
    {
        var combo = K.Combo(options.Select(v => (v.ToString(), v.ToString())), value.ToString(), v => { if (int.TryParse(v, out var n)) changed(n); }, 70);
        AutomationProperties2.SetName(combo, L.T("monitor.top"));
        return K.Row(6, K.Text(L.T("monitor.top"), 12, TK.Text2), combo);
    }

    /// <summary>开关 + 文字（点文字也能切换）</summary>
    public static FrameworkElement Switch(string label, bool on, Action<bool> changed)
    {
        var sw = new ToggleSwitch(on);
        sw.Changed += changed;
        AutomationProperties2.SetName(sw, label);
        var text = K.Text(label, 12, TK.Text2);
        text.Background = Brushes.Transparent;
        text.Cursor = Cursors.Hand;
        text.MouseLeftButtonUp += (_, e) =>
        {
            sw.IsOn = !sw.IsOn;
            changed(sw.IsOn);
            e.Handled = true;
        };
        return K.Row(6, sw, text);
    }

    /// <summary>工具栏的「详情」开关（记在标签参数 detail 里）</summary>
    public static Btn DetailToggle(MonitorTab tab, Func<MonitorSplit?> split)
    {
        Btn? b = null;
        b = K.IconButton("panel-bottom", L.T("win.monitor.details"), () =>
        {
            var on = !tab.Params.Bool("detail", true);
            tab.SetParam("detail", on);
            if (split() is { } s) s.Enabled = on;
            b!.Active = on;
        }, 16, 26, tab.Params.Bool("detail", true));
        return b;
    }

    /// <summary>详情区：标题行（所选行的摘要与操作）+ 内容</summary>
    public static Border DetailPanel(UIElement head, UIElement body)
    {
        var headBox = K.Box(head, TK.BgAlt, 0, TK.Border, new Thickness(10, 4, 8, 4), new Thickness(0, 0, 0, 1));
        headBox.MinHeight = 35;
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(headBox);
        Region.Detach(body);
        Grid.SetRow(body, 1);
        g.Children.Add(body);
        return K.Box(g, TK.Bg);
    }

    /// <summary>只读的语句查看器（按连接的语言着色）</summary>
    public static SqlEditor SqlViewer(MonitorTab tab)
    {
        var ed = new SqlEditor("") { QueryLanguage = tab.Connection?.Language ?? "sql:mysql", Server = tab.ServerId, ConnectionId = tab.ConnectionId };
        ed.Editor.IsReadOnly = true;
        return ed;
    }

    public static void SetSql(SqlEditor ed, string text)
    {
        ed.Editor.IsReadOnly = false;
        ed.Text = text;
        ed.Editor.IsReadOnly = true;
        ed.Editor.ScrollToHome();
    }

    public static void Copy(string text)
    {
        if (Clipboard2.SetText(text)) Toast.Success(L.T("common.copied"));
    }

    /// <summary>卡片网格外面的滚动区（内容左右留白，最宽 maxWidth）</summary>
    public static ScrollViewer Page(UIElement content, double maxWidth = double.PositiveInfinity)
    {
        var pad = K.Pad(content, 16, 12, 16, 28);
        pad.MaxWidth = maxWidth;
        pad.HorizontalAlignment = double.IsInfinity(maxWidth) ? HorizontalAlignment.Stretch : HorizontalAlignment.Left;
        return K.Scroll(pad);
    }
}

/// <summary>内容上方的出错提示条：消息变了才重建（定时刷新一直失败时，「重试」链接不会在点击中途被换掉）</summary>
internal sealed class MonitorErrorStrip : Border
{
    private string shown = "";

    public void Show(string message, Action retry)
    {
        if (message == shown) return;
        shown = message;
        Child = message.Length == 0 ? null : MonitorUi.ErrorStrip(message, retry);
    }
}

/// <summary>表格 + 下方可拖动高度的详情区；详情区可以关掉（工具栏开关），没有选中行时收起</summary>
internal sealed class MonitorSplit : Grid
{
    private readonly RowDefinition detailRow;
    private readonly GridSplitter splitter;
    private readonly FrameworkElement detail;
    private double height = 150;
    private bool enabled, available;

    public MonitorSplit(UIElement top, FrameworkElement detail, bool enabled)
    {
        this.detail = detail;
        this.enabled = enabled;
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star), MinHeight = 60 });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        detailRow = new RowDefinition { Height = new GridLength(0) };
        RowDefinitions.Add(detailRow);
        Region.Detach(top);
        Children.Add(top);
        splitter = new GridSplitter
        {
            Height = 5, HorizontalAlignment = HorizontalAlignment.Stretch, ResizeDirection = GridResizeDirection.Rows, ResizeBehavior = GridResizeBehavior.PreviousAndNext,
        };
        splitter.SetResourceReference(BackgroundProperty, TK.Border);
        splitter.DragCompleted += (_, _) =>
        {
            if (detailRow.ActualHeight > 0) height = detailRow.ActualHeight;
        };
        SetRow(splitter, 1);
        Children.Add(splitter);
        SetRow(detail, 2);
        Children.Add(detail);
        Apply();
    }

    /// <summary>用户打开了详情区</summary>
    public bool Enabled
    {
        get => enabled;
        set
        {
            enabled = value;
            Apply();
        }
    }

    /// <summary>有选中的行</summary>
    public bool Available
    {
        get => available;
        set
        {
            if (available == value) return;
            available = value;
            Apply();
        }
    }

    private void Apply()
    {
        var show = enabled && available;
        if (!show && detailRow.ActualHeight > 0) height = detailRow.ActualHeight;
        splitter.Visibility = show ? Visibility.Visible : Visibility.Collapsed;
        detail.Visibility = show ? Visibility.Visible : Visibility.Collapsed;
        detailRow.MinHeight = show ? 60 : 0;
        detailRow.Height = show ? new GridLength(height) : new GridLength(0);
    }
}

/// <summary>卡片网格（同网页版 grid-template-columns: repeat(auto-fill, minmax(最小宽, 1fr))）：按可用宽度分列，同一行的卡片等高</summary>
internal sealed class MonitorCardGrid : Panel
{
    public double MinItemWidth = 280;
    public double Gap = 12;

    private List<UIElement> Kids => InternalChildren.Cast<UIElement>().Where(c => c.Visibility != Visibility.Collapsed).ToList();

    private int Columns(double w, int n) =>
        double.IsInfinity(w) || w <= 0 ? Math.Max(1, n) : Math.Max(1, (int)Math.Floor((w + Gap) / (MinItemWidth + Gap)));

    private double ItemWidth(double w, int cols) => double.IsInfinity(w) || w <= 0 ? MinItemWidth : Math.Max(0, (w - Gap * (cols - 1)) / cols);

    protected override Size MeasureOverride(Size available)
    {
        var kids = Kids;
        if (kids.Count == 0) return new Size(0, 0);
        var cols = Columns(available.Width, kids.Count);
        var itemW = ItemWidth(available.Width, cols);
        double total = 0;
        for (var i = 0; i < kids.Count; i += cols)
        {
            double rowH = 0;
            for (var j = i; j < Math.Min(kids.Count, i + cols); j++)
            {
                kids[j].Measure(new Size(itemW, double.PositiveInfinity));
                rowH = Math.Max(rowH, kids[j].DesiredSize.Height);
            }
            total += rowH + (i > 0 ? Gap : 0);
        }
        var w = double.IsInfinity(available.Width) ? itemW * cols + Gap * (cols - 1) : available.Width;
        return new Size(w, total);
    }

    protected override Size ArrangeOverride(Size final)
    {
        var kids = Kids;
        var cols = Columns(final.Width, kids.Count);
        var itemW = ItemWidth(final.Width, cols);
        double y = 0;
        for (var i = 0; i < kids.Count; i += cols)
        {
            double rowH = 0;
            for (var j = i; j < Math.Min(kids.Count, i + cols); j++) rowH = Math.Max(rowH, kids[j].DesiredSize.Height);
            for (var j = i; j < Math.Min(kids.Count, i + cols); j++) kids[j].Arrange(new Rect((j - i) * (itemW + Gap), y, itemW, rowH));
            y += rowH + Gap;
        }
        return final;
    }
}

/// <summary>键值清单（关键状态值、SQLite 文件属性）：圆角外框，按宽度分几列，行间细线；键等宽字体，值右对齐</summary>
internal sealed class MonitorKeyValueGrid : Border
{
    private List<(string Key, string Value)> items = new();
    private readonly List<TextBlock> valueTexts = new();
    private int cols = -1;
    public double MinColumnWidth = 260;
    public int MaxColumns = 12;

    public MonitorKeyValueGrid()
    {
        CornerRadius = new CornerRadius(6);
        BorderThickness = new Thickness(1);
        SnapsToDevicePixels = true;
        SetResourceReference(BorderBrushProperty, TK.Border);
        SizeChanged += (_, e) =>
        {
            if (Math.Abs(e.NewSize.Width - e.PreviousSize.Width) > 0.5 && ColumnsFor(e.NewSize.Width) != cols) Rebuild();
        };
    }

    /// <summary>换数据：键没变时只改值的文字（定时刷新不重建，悬停的提示不会被关掉）</summary>
    public void SetItems(List<(string Key, string Value)> list)
    {
        var sameKeys = cols > 0 && list.Count == items.Count && valueTexts.Count == list.Count && list.Select(x => x.Key).SequenceEqual(items.Select(x => x.Key));
        items = list;
        if (!sameKeys)
        {
            Rebuild();
            return;
        }
        for (var i = 0; i < list.Count; i++)
            if (valueTexts[i].Text != list[i].Value) valueTexts[i].Text = list[i].Value;
    }

    private int ColumnsFor(double w) => w <= 0 ? 1 : Math.Max(1, Math.Min(MaxColumns, (int)Math.Floor(w / MinColumnWidth)));

    private void Rebuild()
    {
        cols = ColumnsFor(ActualWidth);
        var n = items.Count;
        var rows = (n + cols - 1) / cols;
        valueTexts.Clear();
        var g = new Grid();
        for (var c = 0; c < cols; c++) g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        for (var r = 0; r < rows; r++) g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        for (var i = 0; i < n; i++)
        {
            var (k, v) = items[i];
            var row = i / cols;
            var key = K.Text(k, 12, TK.Text2, mono: true);
            K.Tip(key, k);
            var val = K.Text(v, 12.5, TK.Text);
            valueTexts.Add(val);
            var cell = new Grid();
            cell.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            cell.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            cell.Children.Add(key);
            val.Margin = new Thickness(12, 0, 0, 0);
            val.HorizontalAlignment = HorizontalAlignment.Right;
            Grid.SetColumn(val, 1);
            cell.Children.Add(val);
            var b = new Border { Child = cell, Padding = new Thickness(12, 6, 12, 6), BorderThickness = new Thickness(0, 0, 0, row < rows - 1 ? 1 : 0), SnapsToDevicePixels = true };
            b.SetResourceReference(Border.BorderBrushProperty, TK.Border);
            Grid.SetRow(b, row);
            Grid.SetColumn(b, i % cols);
            g.Children.Add(b);
        }
        Child = g;
    }
}

/// <summary>占比条（SQLite 空闲页、Redis 大键扫描进度）：轨道 + 填充，颜色取监控曲线的主色（颜色表 chart.monitor，深浅主题各自的）</summary>
internal sealed class MonitorMeter : FrameworkElement
{
    private double pct;

    public MonitorMeter()
    {
        Height = 6;
        SnapsToDevicePixels = true;
        Theme.Changed.Watch(this, InvalidateVisual);
    }

    public double Percent
    {
        get => pct;
        set
        {
            pct = value;
            InvalidateVisual();
        }
    }

    protected override void OnRender(DrawingContext dc)
    {
        var w = ActualWidth;
        var h = ActualHeight;
        if (w <= 0 || h <= 0) return;
        var c = MonitorChartCard.SlotColor(1);
        dc.DrawRoundedRectangle(Theme.BrushOf(Colors2.WithAlpha(c, Theme.Dark ? 0.2 : 0.16)), null, new Rect(0, 0, w, h), h / 2, h / 2);
        var fw = w * Math.Max(0, Math.Min(100, pct)) / 100;
        if (fw > 0) dc.DrawRoundedRectangle(Theme.BrushOf(c), null, new Rect(0, 0, Math.Max(fw, h), h), h / 2, h / 2);
    }
}
