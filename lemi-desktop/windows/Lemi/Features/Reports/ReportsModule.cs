using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 报告（网页版 modules/reports，spec §16.7、§24.9）：活动栏「报告」侧栏列表（order 20）、报告标签（原生阅读与编辑、引用块、公开链接、
/// 导出 HTML 用 render.report_html、PDF 用系统打印、Markdown 用 export.md）。
/// 接入：活动栏（Modules.AddRail）、标签类型（Workbench.Factories["report"]）；智能体写报告（report_write）的运行事件也会刷新列表与已打开的标签。
/// </summary>
internal static class ReportsModule
{
    /// <summary>报告有变化（保存、删除、公开链接、智能体写报告）：侧栏列表与打开的标签据此刷新。LastServer / LastId 是这次变化的报告（LastId 为空表示不针对某一份，同网页版 lemi:report-changed）</summary>
    public static readonly Observable Changed = new();
    public static string LastServer = "", LastId = "";
    private static IDisposable? sub;

    public static void Register()
    {
        Modules.AddRail(new Modules.RailItem("reports", "report", "reports.title", 20, Panel: w => new ReportsPanel(w)));
        Workbench.Factories["report"] = () => new ReportTab();
        sub ??= Core.On("server.event", OnServerEvent);
    }

    /// <summary>打开报告标签（同一台服务器上的同一份报告只开一个）；wsId 可以为空（加载后按报告所在的空间补上）</summary>
    public static void OpenReport(ServerInfo s, string wsId, string reportId, string title = "")
    {
        var wb = MainWindow.Instance?.Workbench ?? Workbench.Current;
        if (wb == null || reportId.Length == 0) return;
        var t = new ReportTab
        {
            ServerId = s.Id, WorkspaceId = wsId, ReportId = reportId, Key = ReportTab.KeyOf(s.Id, reportId),
            Title = title.Length > 0 ? title : L.T("agent.block.report"),
        };
        wb.Open(t);
    }

    public static void RaiseChanged(string server, string id)
    {
        LastServer = server;
        LastId = id;
        Changed.Notify();
    }

    /// <summary>智能体写了报告（run_event 里 report_write 的 tool_result，同网页版 agent/store.ts）</summary>
    private static void OnServerEvent(JObj p)
    {
        if (p.Str("t") != "run_event") return;
        var d = p.ObjOrEmpty("d");
        if (d.Str("type") != "tool_result") return;
        var data = d.ObjOrEmpty("data");
        if (data.Str("name") != "report_write") return;
        var id = data.ObjOrEmpty("data").Str("report_id");
        if (id.Length > 0) RaiseChanged(p.Str("server"), id);
    }

    /// <summary>当前用户能不能管理这份报告（公开链接、删除）：创建者或空间管理员（同网页版 canManage）</summary>
    public static bool CanManage(ServerInfo? s, WorkspaceInfo? ws, JObj report)
    {
        if (s == null) return false;
        if (ws != null && ws.AtLeast("admin")) return true;
        var me = s.BootUser.Str("id", s.User.Str("id"));
        return me.Length > 0 && report.Str("created_by") == me;
    }

    /// <summary>导出文件名（同网页版 safeName：去掉文件名里不能用的字符，最长 80 字）</summary>
    public static string SafeName(string title)
    {
        var bad = IOPath.GetInvalidFileNameChars();
        var s = new string((title ?? "").Select(c => bad.Contains(c) ? '_' : c).ToArray()).Trim();
        if (s.Length == 0) s = "report";
        return s.Length > 80 ? s.Substring(0, 80) : s;
    }

    /// <summary>网页版 formatDate：yyyy-MM-dd（withTime 时加 HH:mm），本机时区</summary>
    public static string Date(double unixMs, bool withTime = false)
    {
        if (unixMs <= 0) return "";
        var t = DateTimeOffset.FromUnixTimeMilliseconds((long)unixMs).ToLocalTime();
        return t.ToString(withTime ? "yyyy-MM-dd HH:mm" : "yyyy-MM-dd", System.Globalization.CultureInfo.InvariantCulture);
    }

    /// <summary>
    /// 单元格文字（同网页版 components/rich/markdown.ts 的 cellText）：NULL、截断加省略号、二进制显示长度、
    /// 非关系库的 $json / $ext / $none（docs/drivers.md §4）
    /// </summary>
    public static string CellText(object? v)
    {
        switch (v)
        {
            case null: return "NULL";
            case JObj o:
                if (o.Has("$trunc")) return Json.AsString(o["$trunc"]) + "…";
                if (o.Has("$bin")) return "0x(" + Json.FormatNumber(o.Num("len")) + " B)";
                if (o.Has("$json")) return Json.Stringify(o["$json"]);
                if (o["$ext"] is string t)
                {
                    if (t is "MinKey" or "MaxKey") return t + "()";
                    if (t is "Int32" or "Int64" or "Double" or "Decimal128") return o.Str("v");
                    return t + "(" + Json.Stringify(o.Str("v")) + ")";
                }
                if (o.Bool("$none")) return "";
                return Json.Stringify(o);
            case JArr a: return Json.Stringify(a);
            default: return Json.AsString(v);
        }
    }

    /// <summary>
    /// 公开链接的完整地址：服务端给了绝对地址（配置了对外地址）就用它；远程服务器拼服务器地址；
    /// 本机拼对外服务的对外地址或访问地址。本机没有打开对外服务时别人打不开，ok 为 false（界面提示去打开对外服务）
    /// </summary>
    public static (string Link, bool Ok) ShareLink(ServerInfo s, JObj r)
    {
        var url = r.Str("url");
        var absolute = url.StartsWith("http://", StringComparison.OrdinalIgnoreCase) || url.StartsWith("https://", StringComparison.OrdinalIgnoreCase);
        var path = r.Str("path", url);
        if (!s.IsLocal) return absolute ? (url, true) : (s.Url.TrimEnd('/') + path, s.Url.Length > 0);
        var svc = AppState.Service;
        var on = svc.Bool("enabled");
        if (absolute) return (url, on);
        var pub = svc.Str("public_url");
        if (pub.Length > 0) return (pub.TrimEnd('/') + path, on);
        var urls = svc.Strs("urls");
        if (on && urls.Count > 0) return (urls[0].TrimEnd('/') + path, true);
        return (path, false);
    }

    /// <summary>引用不到快照时的占位（同网页版 LemiBlock 的「内容缺失」）</summary>
    public static FrameworkElement MissingBlock(string kind, string caption)
    {
        var (icon, label) = kind switch
        {
            "table" => ("table", L.T("agent.block.table")),
            "chart" => ("chart", L.T("agent.block.chart")),
            _ => ("flowchart", L.T("agent.block.diagram")),
        };
        var head = K.Row(6, K.Icon(icon, 14, TK.Text2), K.Grow(K.Semi(caption.Length > 0 ? caption : label, 12.5)));
        head.Margin = new Thickness(10, 6, 10, 6);
        var body = K.Text(L.T("agent.block.missing"), 12, TK.Danger, wrap: true);
        body.Margin = new Thickness(10, 12, 10, 14);
        body.TextAlignment = TextAlignment.Center;
        var headBox = K.Box(head, TK.BgAlt);
        headBox.CornerRadius = new CornerRadius(6, 6, 0, 0);
        return K.Box(K.Col(0, headBox, K.HLine(), body), TK.Bg, 7, TK.Border);
    }

    /// <summary>引用块下方的说明（图表与图；同网页版 .cap）</summary>
    public static FrameworkElement WithCaption(FrameworkElement block, string caption)
    {
        if (caption.Trim().Length == 0) return block;
        var cap = K.Text(caption, 12, TK.Text2, wrap: true);
        cap.Margin = new Thickness(2, 4, 2, 0);
        return K.Col(0, block, cap);
    }

    /// <summary>带图标的小标签（「已公开」等）</summary>
    public static Border IconBadge(string icon, string text, string fg, string bg)
    {
        var b = K.Box(K.Row(3, K.Icon(icon, 11, fg), K.Text(text, 10.5, fg, FontWeights.SemiBold)), bg, 3, null, new Thickness(5, 0, 6, 1));
        b.VerticalAlignment = VerticalAlignment.Center;
        return b;
    }

    /// <summary>对话框的属主：从哪个窗口里打开就挂在哪个窗口上（设置窗口里打开的对话框不会被它挡住）</summary>
    public static void OwnTo(Window d, DependencyObject? anchor)
    {
        if (anchor == null) return;
        var w = Window.GetWindow(anchor);
        if (w != null && !ReferenceEquals(w, d) && w.IsLoaded) d.Owner = w;
    }

    /// <summary>只读的状态说明（居中，空列表、加载失败等）</summary>
    public static FrameworkElement Empty(string text, string? icon = null)
    {
        var col = K.Col(8, icon == null ? null : K.Center(K.Icon(icon, 26, TK.Text3)), K.Center(K.Text(text, 12, TK.Text3, wrap: true)));
        col.Margin = new Thickness(12, 18, 12, 18);
        return col;
    }

    /// <summary>侧栏、列表的一行可点的项</summary>
    public static Btn ListItem(UIElement child, bool active, Action click)
    {
        var b = new Btn { Padding = new Thickness(8, 6, 8, 6), Margin = new Thickness(4, 0, 4, 1), CornerRadius = new CornerRadius(5), Active = active, Child = child };
        b.UpdateLook();
        b.Click += click;
        return b;
    }

    /// <summary>
    /// 纵向滚动的区域。Markdown 正文、代码块、表格里各有一个不能纵向滚动的内层 ScrollViewer，它会吞掉鼠标滚轮；
    /// 这里在外层先接住滚轮：鼠标下面有真能纵向滚动的内层（多行输入框、结果表格、编辑器）时交给它，否则滚动外层。
    /// </summary>
    public static ScrollViewer Scroll(UIElement content)
    {
        var sv = K.Scroll(content);
        sv.HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled;
        sv.PreviewMouseWheel += (_, e) =>
        {
            if (e.Handled || sv.ScrollableHeight <= 0) return;
            for (var d = e.OriginalSource as DependencyObject; d != null && !ReferenceEquals(d, sv); d = ParentOf(d))
            {
                if (d is ScrollViewer inner && inner.VerticalScrollBarVisibility != ScrollBarVisibility.Disabled && inner.ScrollableHeight > 0) return;
                // 结果表格自己能纵向滚动（行没显示全）时交给它；行都显示出来了就滚动外层
                if (d is DataGridView dg && dg.Children.OfType<System.Windows.Controls.Primitives.ScrollBar>().Any(b => b.Orientation == Orientation.Vertical && b.Visibility == Visibility.Visible)) return;
            }
            var step = (SystemParameters.WheelScrollLines > 0 ? SystemParameters.WheelScrollLines : 3) * 16.0;
            sv.ScrollToVerticalOffset(sv.VerticalOffset - e.Delta / 120.0 * step);
            e.Handled = true;
        };
        return sv;
    }

    private static DependencyObject? ParentOf(DependencyObject d) =>
        d is System.Windows.Media.Visual or System.Windows.Media.Media3D.Visual3D ? System.Windows.Media.VisualTreeHelper.GetParent(d) ?? LogicalTreeHelper.GetParent(d) : LogicalTreeHelper.GetParent(d);
}
