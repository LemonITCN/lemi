using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 实例管理与 AI 设置（网页版 modules/settings、modules/agent/settings）：用户、系统设置与网络策略、审计检索与导出 CSV、
/// 模型供应商、MCP 与访问令牌、个人与空间 AI 设置。全部是设置窗口里按服务器的页，组、顺序、图标同网页版两个模块的 index.ts。
/// </summary>
internal static class AdminModule
{
    public static void Register()
    {
        // 我的账号
        Add("ai-me", "agent.settings.me", "assistant", "account", 40, null, w => new AdminPersonalAiPage(w));
        Add("mcp", "agent.settings.mcp", "plug", "account", 50, null, w => new AdminMcpPage(w));
        // 当前空间
        Add("ai-workspace", "agent.settings.workspace", "assistant", "workspace", 40, "viewer", w => new AdminWorkspaceAiPage(w));
        Add("ws-audit", "settings.audit", "history", "workspace", 90, "admin", w => new AdminAuditPage(w, instance: false));
        // 实例管理（只有实例管理员看得到这一组）
        Add("users", "settings.users", "users", "admin", 10, null, w => new AdminUsersPage(w));
        Add("system", "settings.system", "server", "admin", 20, null, w => new AdminSystemPage(w));
        Add("ai-providers", "agent.settings.providers", "sparkle", "admin", 30, null, w => new AdminProvidersPage(w));
        Add("audit", "settings.auditAll", "history", "admin", 80, null, w => new AdminAuditPage(w, instance: true));
    }

    private static void Add(string id, string label, string icon, string group, int order, string? minRole, Func<SettingsWindow, AdminPage> make)
        => SettingsWindow.AddPage(new SettingsWindow.Page(id, label, icon, group, PerServer: true, Build: w => make(w).Start(), Order: order, MinRole: minRole));
}

/// <summary>
/// 按服务器的设置页骨架：Start() 先转圈并取数，取到后按数据建界面；首次取数失败就地显示原因与「重试」，
/// 之后（操作完重新取数时）的失败显示在页顶的提示里。页面横向占满设置窗口的内容区（表格、长输入框按整行排）。
/// </summary>
internal abstract class AdminPage : Border
{
    protected readonly SettingsWindow Win;
    protected readonly ServerInfo S;
    /// <summary>页顶的就地提示（列表操作的失败与完成）</summary>
    protected readonly AdminNotice Notice = new();
    private readonly Region view;
    private bool ready;
    private string? failure;

    protected AdminPage(SettingsWindow w)
    {
        Win = w;
        S = w.CurrentServer ?? new ServerInfo();
        view = new Region(Render, immediate: false);
        Child = view;
    }

    public FrameworkElement Start()
    {
        view.Refresh();
        Ui.Run(Reload);
        return this;
    }

    /// <summary>取数（首次、重试、操作之后）</summary>
    protected abstract Task Load();

    /// <summary>按当前数据建界面</summary>
    protected abstract UIElement Build();

    /// <summary>重新取数并重建</summary>
    protected async Task Reload()
    {
        try
        {
            await Load();
            ready = true;
            failure = null;
        }
        catch (Exception e)
        {
            if (ready) Notice.Error(e);
            else failure = Errors.Text(e);
        }
        view.Refresh();
    }

    /// <summary>按现有数据重建（不取数）</summary>
    protected void Rebuild() => view.Refresh();

    private UIElement Render()
    {
        if (failure != null)
            return K.Col(10, K.Error(failure), K.Left(K.Button(L.T("common.retry"), () =>
            {
                failure = null;
                view.Refresh();
                Ui.Run(Reload);
            }, "refresh")));
        if (!ready) return K.Left(K.Spin(16));
        return K.Col(12, Notice, Build());
    }

    protected override Size MeasureOverride(Size constraint)
    {
        var s = base.MeasureOverride(constraint);
        return double.IsInfinity(constraint.Width) ? s : new Size(Math.Max(s.Width, constraint.Width), s.Height);
    }
}

/// <summary>就地提示：失败（红）、提醒（黄）一直显示到下一次操作；完成（绿）4 秒后消失。可以带一个动作链接。</summary>
internal sealed class AdminNotice : Border
{
    private DispatcherTimer? timer;

    public AdminNotice()
    {
        Visibility = Visibility.Collapsed;
    }

    public void Error(Exception e) => Show(Errors.Text(e), "error");
    public void Error(string text) => Show(text, "error");
    public void Success(string text) => Show(text, "success");
    public void Warn(string text, string? action = null, Action? run = null) => Show(text, "warning", action, run);

    public void Clear()
    {
        timer?.Stop();
        timer = null;
        Child = null;
        Visibility = Visibility.Collapsed;
    }

    private void Show(string text, string kind, string? action = null, Action? run = null)
    {
        timer?.Stop();
        timer = null;
        var fg = kind switch { "error" => TK.Danger, "warning" => TK.Warning, _ => TK.Success };
        Child = K.Row(6,
            K.Top(K.Margin(K.Icon(kind, 14, fg), 0, 1, 0, 0)),
            K.Grow(K.Text(text, 12, fg, wrap: true)),
            action == null || run == null ? null : K.Top(K.Link(action, run)));
        Visibility = Visibility.Visible;
        if (kind == "success") timer = Ui.After(4000, Clear);
    }
}

/// <summary>
/// 设置页里的只读表格：整张表是一个 Grid（各行列宽对齐，星号列里的文字超长时省略）；表头浅底，行间细线；
/// 停用的行变淡，失败的行淡红底。
/// </summary>
internal sealed class AdminTable : Border
{
    private readonly Grid grid = new();
    private readonly int cols;

    public static GridLength Star(double v = 1) => new(v, GridUnitType.Star);
    public static GridLength Auto => GridLength.Auto;

    public AdminTable(params (string Header, GridLength Width)[] columns)
    {
        cols = Math.Max(1, columns.Length);
        CornerRadius = new CornerRadius(6);
        BorderThickness = new Thickness(1);
        SnapsToDevicePixels = true;
        SetResourceReference(BorderBrushProperty, TK.Border);
        SetResourceReference(BackgroundProperty, TK.Bg);
        foreach (var c in columns) grid.ColumnDefinitions.Add(new ColumnDefinition { Width = c.Width });
        grid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        var head = new Border { CornerRadius = new CornerRadius(5, 5, 0, 0), BorderThickness = new Thickness(0, 0, 0, 1) };
        head.SetResourceReference(BackgroundProperty, TK.BgAlt);
        head.SetResourceReference(BorderBrushProperty, TK.Border);
        Grid.SetColumnSpan(head, cols);
        grid.Children.Add(head);
        for (var i = 0; i < columns.Length; i++)
        {
            var t = K.Text(columns[i].Header, 11.5, TK.Text2, FontWeights.SemiBold);
            t.Margin = new Thickness(10, 6, 10, 6);
            Grid.SetColumn(t, i);
            grid.Children.Add(t);
        }
        Child = grid;
    }

    /// <summary>加一行；tint 为整行底色的资源键（例如失败行 TK.DangerSoft）</summary>
    public void Add(IReadOnlyList<UIElement?> cells, bool dim = false, string? tint = null)
    {
        var r = NewRow(tint);
        for (var i = 0; i < cols && i < cells.Count; i++)
        {
            if (cells[i] is not { } c) continue;
            Region.Detach(c);
            var cell = new Border { Padding = new Thickness(10, 7, 10, 7), Child = c, VerticalAlignment = VerticalAlignment.Center };
            if (dim) cell.Opacity = 0.55;
            Grid.SetRow(cell, r);
            Grid.SetColumn(cell, i);
            grid.Children.Add(cell);
        }
    }

    /// <summary>没有数据时的一行说明</summary>
    public void Empty(string text)
    {
        var r = NewRow(null);
        var t = K.Faint(text, 12);
        t.HorizontalAlignment = HorizontalAlignment.Center;
        t.Margin = new Thickness(10, 14, 10, 14);
        Grid.SetRow(t, r);
        Grid.SetColumnSpan(t, cols);
        grid.Children.Add(t);
    }

    private int NewRow(string? tint)
    {
        grid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        var r = grid.RowDefinitions.Count - 1;
        var bg = new Border { BorderThickness = new Thickness(0, r > 1 ? 1 : 0, 0, 0) };
        bg.SetResourceReference(BorderBrushProperty, TK.Border);
        if (tint != null) bg.SetResourceReference(BackgroundProperty, tint);
        Grid.SetRow(bg, r);
        Grid.SetColumnSpan(bg, cols);
        grid.Children.Add(bg);
        return r;
    }
}

/// <summary>这几页共用的小部件与格式化</summary>
internal static class AdminUi
{
    /// <summary>设置页的一块：标题（可带说明气泡）+ 内容</summary>
    public static FrameworkElement Section(string title, string? info, params UIElement?[] content)
    {
        var head = K.Row(4, K.Semi(title, 13), info == null ? null : K.Info(info));
        var col = K.Col(8, new UIElement?[] { head }.Concat(content).ToArray());
        col.Margin = new Thickness(0, 0, 0, 22);
        return col;
    }

    /// <summary>标签在上、控件在下（标签较长的输入框用）</summary>
    public static FrameworkElement Stacked(string label, UIElement control, string? info = null)
        => K.Col(4, K.Row(4, K.Text(label, 12, TK.Text2), info == null ? null : K.Info(info)), control);

    /// <summary>
    /// 页面里的小滚动区（限高）：滚轮先滚它自己，滚到头后交还给外层（设置页整页滚动）。
    /// 在 Preview 阶段就处理，里面的输入框、下拉框不会把滚轮吃掉。
    /// </summary>
    public static ScrollViewer InnerScroll(UIElement content, double maxHeight)
    {
        var sv = K.Scroll(content);
        sv.MaxHeight = maxHeight;
        sv.PreviewMouseWheel += (_, e) =>
        {
            e.Handled = true;
            var canScroll = sv.ScrollableHeight > 0 && (e.Delta > 0 ? sv.VerticalOffset > 0 : sv.VerticalOffset < sv.ScrollableHeight);
            if (canScroll) sv.ScrollToVerticalOffset(sv.VerticalOffset - e.Delta * 0.4);
            else PassWheel(sv, e);
        };
        return sv;
    }

    /// <summary>可选中复制的文字（K.Selectable）：它自己不滚动，滚轮交给外层（只读输入框默认会把滚轮吃掉）</summary>
    public static TextBox Selectable(string s, double size = 12, string fg = TK.Text, bool mono = false)
    {
        var t = K.Selectable(s, size, fg, mono);
        t.PreviewMouseWheel += (_, e) =>
        {
            if (e.Handled) return;
            e.Handled = true;
            PassWheel(t, e);
        };
        return t;
    }

    /// <summary>把滚轮事件从元素的父级重新发起（冒泡到外层的滚动区）</summary>
    private static void PassWheel(UIElement from, MouseWheelEventArgs e)
    {
        if (VisualTreeHelper.GetParent(from) is UIElement parent)
            parent.RaiseEvent(new MouseWheelEventArgs(e.MouseDevice, e.Timestamp, e.Delta) { RoutedEvent = UIElement.MouseWheelEvent, Source = from });
    }

    /// <summary>复制按钮：复制成功后图标短暂变成对勾</summary>
    public static Btn CopyButton(Func<string> text, double size = 13, double box = 22)
    {
        Btn? b = null;
        b = K.IconButton("copy", L.T("common.copy"), () =>
        {
            if (!Clipboard2.SetText(text()) || b!.Child is not IconView icon) return;
            icon.IconName = "check";
            icon.SetResourceReference(IconView.ForegroundProperty, TK.Success);
            Ui.After(1500, () =>
            {
                icon.IconName = "copy";
                icon.ClearValue(IconView.ForegroundProperty);
            });
        }, size, box);
        return b;
    }

    /// <summary>主文字 + 淡色附注（同一行，整体超长时省略）</summary>
    public static TextBlock TwoTone(string main, string faint, double size = 12.5)
    {
        var t = K.Text("", size);
        t.Inlines.Add(new Run(main));
        if (faint.Length > 0)
        {
            var r = new Run("  " + faint) { FontSize = size - 1 };
            r.SetResourceReference(TextElement.ForegroundProperty, TK.Text3);
            t.Inlines.Add(r);
        }
        return K.Tip(t, faint.Length > 0 ? main + "  " + faint : main);
    }

    /// <summary>只显示一次的口令、令牌、链接：说明 + 等宽文字（可选中）+ 复制。关闭后无法再看（同网页版）</summary>
    public static void ShowSecret(string title, string hint, string value)
    {
        var d = new Dialog(title, 500);
        var box = K.Box(K.Selectable(value, 13, TK.Text, mono: true), TK.CodeBg, 6, TK.Border, new Thickness(12, 10, 12, 10));
        d.SetBody(K.Col(10, K.Text(hint, 12.5, TK.Text2, wrap: true), box));
        Btn? copy = null;
        copy = d.AddButton(L.T("common.copy"), () =>
        {
            if (!Clipboard2.SetText(value)) return;
            SetButton(copy!, L.T("common.copied"), "check");
            Ui.After(1500, () => SetButton(copy!, L.T("common.copy"), "copy"));
        }, BtnKind.Secondary, "copy");
        d.AddButton(L.T("common.done"), d.Accept, BtnKind.Primary);
        d.ShowModal();
    }

    /// <summary>改按钮的文字与图标（K.Button 建的按钮）</summary>
    public static void SetButton(Btn b, string text, string? icon = null)
    {
        if (b.Child is TextBlock only)
        {
            only.Text = text;
            return;
        }
        if (b.Child is not Panel p) return;
        foreach (var c in p.Children)
        {
            if (c is TextBlock t) t.Text = text;
            else if (c is IconView iv && icon != null) iv.IconName = icon;
        }
    }

    /// <summary>按钮上的异步动作：进行中按钮不可点</summary>
    public static async Task Busy(Btn b, Func<Task> f)
    {
        if (!b.IsEnabled) return;
        b.IsEnabled = false;
        try { await f(); }
        finally { b.IsEnabled = true; }
    }

    /// <summary>
    /// 本机对外服务给别人用的访问地址：对外地址或局域网地址优先，只有本机回环地址时才用它；
    /// 对外服务没在运行时为 null（别人连不进来，邀请链接、MCP 地址都用不了）。
    /// </summary>
    public static string? LocalServiceUrl()
    {
        var svc = AppState.Service;
        var running = svc.Has("running") ? svc.Bool("running") : svc.Bool("enabled");
        var urls = svc.Strs("urls").Where(x => x.Length > 0).ToList();
        var url = urls.FirstOrDefault(x => !Loopback(x)) ?? urls.FirstOrDefault();
        return running && url != null ? url.TrimEnd('/') : null;
    }

    private static bool Loopback(string url)
        => Uri.TryCreate(url, UriKind.Absolute, out var u) && (u.IsLoopback || u.Host.Equals("localhost", StringComparison.OrdinalIgnoreCase));

    /// <summary>本机对外服务没开时的提醒（带「对外服务」设置页的链接）</summary>
    public static FrameworkElement ServiceOffHint(SettingsWindow w)
        => K.Row(6, K.Top(K.Margin(K.Icon("warning", 14, TK.Warning), 0, 1, 0, 0)), K.Grow(K.Text(L.T("win.admin.serviceOff"), 12, TK.Warning, wrap: true)),
            K.Top(K.Link(L.T("service.title"), () => w.Go("service"))));

    /// <summary>非负整数（系统设置的数值项）；不合法返回 null</summary>
    public static long? Whole(string s)
        => long.TryParse(s.Trim(), NumberStyles.None, CultureInfo.InvariantCulture, out var n) ? n : null;

    public static string Num(double v) => Json.FormatNumber(v);

    public static string Date(double ms) => ms <= 0 ? "" : Local(ms).ToString("yyyy-MM-dd", CultureInfo.InvariantCulture);

    public static string Stamp(double ms) => ms <= 0 ? "" : Local(ms).ToString("yyyy-MM-dd HH:mm:ss", CultureInfo.InvariantCulture);

    private static DateTimeOffset Local(double ms) => DateTimeOffset.FromUnixTimeMilliseconds((long)ms).ToLocalTime();

    /// <summary>相对时间（悬停显示完整时间）；没有时为淡色「—」</summary>
    public static TextBlock When(double ms, double size = 12)
        => ms > 0 ? K.Tip(K.Text(Fmt.Relative(ms), size, TK.Text2), Stamp(ms)) : K.Faint("—", size);

    /// <summary>用户显示名（没有时用用户名）</summary>
    public static string NameOf(JObj u) => u.Str("display_name") is { Length: > 0 } d ? d : u.Str("username");
}
