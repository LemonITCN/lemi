using System.Globalization;
using System.Security.Cryptography;
using System.Text;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>账号页共用的小部件与格式化：整页状态、账号列表行、工具栏、格式化单元格（同网页版 monitor/generic.ts 的 formatCell）</summary>
internal static class DbUsersUi
{
    /// <summary>整页或半页的状态占位（加载中、连接不存在、不支持、没有管理权限、没选账号）</summary>
    public static FrameworkElement State(string? icon, string text)
    {
        FrameworkElement mark;
        if (icon == null) mark = K.Spin(18);
        else
        {
            var i = K.Icon(icon, 28, TK.Text3);
            i.Stroke = 1.3;
            mark = i;
        }
        var t = K.Text(text, 12.5, TK.Text3, wrap: true);
        t.TextAlignment = TextAlignment.Center;
        t.MaxWidth = 420;
        t.HorizontalAlignment = HorizontalAlignment.Center;
        mark.HorizontalAlignment = HorizontalAlignment.Center;
        var col = K.Col(10, mark, t);
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.VerticalAlignment = VerticalAlignment.Center;
        col.Margin = new Thickness(24);
        return col;
    }

    /// <summary>页面顶部工具栏：图标、连接名、生产标记、页面类型，右侧为页面自己的按钮</summary>
    public static Border Toolbar(ConnInfo? conn, string kind, IEnumerable<UIElement?> actions)
    {
        var name = K.Semi(conn?.Name ?? "", 12.5);
        name.MaxWidth = 360;
        var items = new List<UIElement?>
        {
            K.Margin(K.Icon("users", 16, TK.Text2), 2, 0, 0, 0), name,
            conn?.IsProd == true ? K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft) : null,
            K.Faint(kind, 12), K.Spacer(),
        };
        items.AddRange(actions);
        var row = K.Row(6, items);
        row.Margin = new Thickness(8, 4, 8, 4);
        row.MinHeight = 28;
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    /// <summary>账号列表的一行：名字（可带第二行摘要），选中高亮，右键先选中再弹菜单</summary>
    public static Btn Row(UIElement content, bool on, Action select, Func<IEnumerable<MenuSpec?>>? menu)
    {
        var b = new Btn
        {
            Child = content, Padding = new Thickness(8, 4, 8, 4), Margin = new Thickness(6, 0, 6, 1), MinHeight = 30, CornerRadius = new CornerRadius(5),
            ActiveKey = TK.Selection, Active = on,
        };
        b.UpdateLook();
        b.Click += select;
        if (menu != null)
        {
            b.ContextMenu = new ContextMenu();
            b.ContextMenuOpening += (_, _) =>
            {
                select();
                b.ContextMenu.Items.Clear();
                K.Fill(b.ContextMenu.Items, menu());
            };
        }
        return b;
    }

    /// <summary>一块的小标题（「授权」「授权与规则」）：右侧刷新</summary>
    public static FrameworkElement BlockHead(string title, Action refresh, bool busy)
    {
        var r = K.IconButton("refresh", L.T("common.refresh"), refresh, 14, 22);
        r.IsEnabled = !busy;
        return K.Row(6, K.Semi(title, 12.5, TK.Text2), K.Spacer(), busy ? K.Spin(12) : null, r);
    }

    /// <summary>就地显示的错误块</summary>
    public static Border ErrorBox(string text)
    {
        var t = K.Selectable(text, 12.5, TK.Danger);
        var b = K.Box(t, TK.DangerSoft, 5, null, new Thickness(10, 7, 10, 7));
        return b;
    }

    /// <summary>说明行（图标 + 文字）：执行不了的原因、警告</summary>
    public static FrameworkElement Note(string icon, string text, string fg = TK.Text2)
    {
        var t = K.Text(text, 12.5, fg, wrap: true);
        return K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, fg), 0, 1, 0, 0)), K.Grow(t));
    }

    /// <summary>按界面语言取名称（英文缺省时用中文）</summary>
    public static string Loc(JObj o, string key = "label") => !L.IsZh && o.Str(key + "_en").Length > 0 ? o.Str(key + "_en") : o.Str(key);

    /// <summary>单元格显示文本（按列的 kind：int / bytes / ms / datetime，其余原样）</summary>
    public static string Cell(string kind, object? v)
    {
        if (v == null || v is string { Length: 0 }) return "—";
        switch (kind)
        {
            case "int":
                return TryNum(v, out var d) ? Math.Round(d).ToString("#,0", CultureInfo.InvariantCulture) : Json.AsString(v);
            case "bytes":
                return TryNum(v, out var b) ? Bytes(b) : Json.AsString(v);
            case "ms":
                return Ms(Json.AsNumber(v));
            case "datetime":
                if (v is double t)
                {
                    var ms = t > 1e12 ? t : t * 1000;
                    return DateTimeOffset.FromUnixTimeMilliseconds((long)ms).ToLocalTime().ToString("yyyy-MM-dd HH:mm:ss", CultureInfo.InvariantCulture);
                }
                return Json.AsString(v);
        }
        return v is JObj or JArr ? Json.Stringify(v) : Json.AsString(v);
    }

    /// <summary>属性值：布尔为是 / 否</summary>
    public static string Prop(string kind, object? v) => v is bool b ? L.T(b ? "common.yes" : "common.no") : Cell(kind, v);

    private static bool TryNum(object? v, out double d)
    {
        if (v is double x)
        {
            d = x;
            return true;
        }
        return double.TryParse(Json.AsString(v), NumberStyles.Float, CultureInfo.InvariantCulture, out d) && !double.IsNaN(d) && !double.IsInfinity(d);
    }

    private static string Bytes(double n)
    {
        string[] u = { "B", "KB", "MB", "GB", "TB" };
        var i = 0;
        while (Math.Abs(n) >= 1024 && i < u.Length - 1) { n /= 1024; i++; }
        return (i == 0 ? Json.FormatNumber(n) : n.ToString(n < 10 ? "0.0" : "0", CultureInfo.InvariantCulture)) + " " + u[i];
    }

    private static string Ms(double ms)
    {
        if (ms < 1) return ms != 0 ? ms.ToString("0.00", CultureInfo.InvariantCulture) + " ms" : "0 ms";
        if (ms < 1000) return (ms < 10 ? ms.ToString("0.0", CultureInfo.InvariantCulture) : Math.Round(ms).ToString(CultureInfo.InvariantCulture)) + " ms";
        var s = ms / 1000;
        if (s < 60) return s.ToString(s < 10 ? "0.00" : "0.0", CultureInfo.InvariantCulture) + " s";
        if (s < 3600) return (s / 60).ToString("0.0", CultureInfo.InvariantCulture) + " min";
        return (s / 3600).ToString("0.0", CultureInfo.InvariantCulture) + " h";
    }

    /// <summary>语句列表 → 每条以分号结尾、一行一条（同网页版）</summary>
    public static string Statements(IEnumerable<string> list) => string.Join("\n", list.Select(s => s.Trim().TrimEnd(';').TrimEnd() + ";"));

    /// <summary>复制并提示</summary>
    public static void Copy(string text)
    {
        if (text.Length > 0 && Clipboard2.SetText(text)) Toast.Success(L.T("common.copied"));
    }
}

/// <summary>
/// 口令输入（网页版 dbusers/PasswordField.vue）：默认隐藏，可切换显示；「生成」用系统密码学随机数生成 20 位口令
/// （大小写字母、数字、符号各至少一个，拒绝采样避免取模偏差），生成后自动显示；可复制。
/// </summary>
internal sealed class DbUsersPassword : Grid
{
    private const string Upper = "ABCDEFGHJKLMNPQRSTUVWXYZ";
    private const string Lower = "abcdefghijkmnopqrstuvwxyz";
    private const string Digit = "23456789";
    private const string Symbol = "-_.+=@#%";

    private readonly PasswordField hidden = new();
    private readonly Field shown = new("", "", mono: true);
    private readonly Btn eye, copy;
    private readonly int length;
    private bool visible, syncing;
    public event Action? Changed;
    public event Action? Submitted;

    public DbUsersPassword(int length = 20)
    {
        this.length = length;
        shown.Visibility = Visibility.Collapsed;
        hidden.Box.PasswordChanged += (_, _) =>
        {
            if (syncing) return;
            syncing = true;
            shown.Text = hidden.Password;
            syncing = false;
            Update();
        };
        shown.Changed += v =>
        {
            if (syncing) return;
            syncing = true;
            hidden.Password = v;
            syncing = false;
            Update();
        };
        hidden.Submitted += () => Submitted?.Invoke();
        shown.Submitted += () => Submitted?.Invoke();
        eye = K.IconButton("eye", L.T("dbusers.show"), Toggle, 15, 26);
        var gen = K.IconButton("key", L.T("dbusers.generate"), Generate, 15, 26);
        copy = K.IconButton("copy", L.T("common.copy"), () => DbUsersUi.Copy(Password), 15, 26);
        copy.IsEnabled = false;
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        var input = new Grid();
        input.Children.Add(hidden);
        input.Children.Add(shown);
        Children.Add(input);
        var buttons = K.Row(2, eye, gen, copy);
        buttons.Margin = new Thickness(4, 0, 0, 0);
        SetColumn(buttons, 1);
        Children.Add(buttons);
        AutomationProperties2.SetName(hidden.Box, L.T("dbusers.password"));
    }

    public string Password
    {
        get => hidden.Password;
        set
        {
            syncing = true;
            hidden.Password = value;
            shown.Text = value;
            syncing = false;
            Update();
        }
    }

    public void FocusInput()
    {
        if (visible) shown.FocusInput();
        else hidden.FocusInput();
    }

    private void Update()
    {
        copy.IsEnabled = Password.Length > 0;
        Changed?.Invoke();
    }

    private void Toggle()
    {
        visible = !visible;
        shown.Visibility = visible ? Visibility.Visible : Visibility.Collapsed;
        hidden.Visibility = visible ? Visibility.Collapsed : Visibility.Visible;
        if (eye.Child is IconView iv) iv.IconName = visible ? "eye-off" : "eye";
        K.Tip(eye, L.T(visible ? "dbusers.hide" : "dbusers.show"));
    }

    private void Generate()
    {
        Password = Make(length);
        if (!visible) Toggle();
    }

    /// <summary>生成口令：四类字符各至少一个（满足 validate_password 的常见策略）</summary>
    public static string Make(int n)
    {
        const string all = Upper + Lower + Digit + Symbol;
        using var rng = RandomNumberGenerator.Create();
        for (var i = 0; i < 50; i++)
        {
            var p = Pick(rng, all, n);
            if (new[] { Upper, Lower, Digit, Symbol }.All(set => p.Any(c => set.IndexOf(c) >= 0))) return p;
        }
        return Pick(rng, all, n);
    }

    /// <summary>均匀随机取字符（拒绝采样）</summary>
    private static string Pick(RandomNumberGenerator rng, string chars, int n)
    {
        var sb = new StringBuilder(n);
        var limit = 0x100000000UL / (ulong)chars.Length * (ulong)chars.Length;
        var buf = new byte[4 * (n * 2 + 8)];
        while (sb.Length < n)
        {
            rng.GetBytes(buf);
            for (var i = 0; i + 4 <= buf.Length && sb.Length < n; i += 4)
            {
                ulong x = BitConverter.ToUInt32(buf, i);
                if (x < limit) sb.Append(chars[(int)(x % (ulong)chars.Length)]);
            }
        }
        return sb.ToString();
    }
}

/// <summary>
/// 只读的语句 / 授权文本（网页版 SqlView）：核心 lang.tokens 着色、自动换行、可选中复制；内容超过 MaxHeight 时自己滚动，
/// 滚到头后把滚轮交给外层（外层页面能接着滚）。切换主题时重新着色。
/// </summary>
internal sealed class DbUsersCode : Border
{
    private readonly RichTextBox box;
    private string text = "", language = "";
    private JArr tokens = new();
    private int seq;

    public DbUsersCode()
    {
        box = new RichTextBox
        {
            IsReadOnly = true, IsReadOnlyCaretVisible = false, BorderThickness = new Thickness(0), Background = Brushes.Transparent, Padding = new Thickness(0),
            FontSize = 12.5, MinHeight = 0, FocusVisualStyle = null, AcceptsTab = false,
        };
        box.Template = PlainTemplate();
        box.SetResourceReference(Control.FontFamilyProperty, TK.MonoFont);
        box.SetResourceReference(Control.ForegroundProperty, TK.Text);
        box.SetResourceReference(TextBoxBase.SelectionBrushProperty, TK.Accent);
        box.Document.PagePadding = new Thickness(0);
        box.PreviewMouseWheel += PassWheel;
        Child = box;
        Padding = new Thickness(10, 8, 10, 8);
        CornerRadius = new CornerRadius(6);
        SetResourceReference(BackgroundProperty, TK.CodeBg);
        Theme.Changed.Watch(this, Render);
    }

    public string Text => text;

    public void Set(string value, string lang)
    {
        if (value == text && lang == language) return;
        text = value;
        language = lang;
        tokens = new JArr();
        Render();
        if (text.Length > 0) Ui.Run(LoadTokens);
    }

    private async Task LoadTokens()
    {
        var my = ++seq;
        try
        {
            var r = await Core.Obj("lang.tokens", Json.O("language", language, "text", text));
            if (my != seq) return;
            tokens = r.ArrOrEmpty("tokens");
            Render();
        }
        catch (Exception e) { Log.Error("lang.tokens 失败：" + e.Message); }
    }

    private void Render()
    {
        var p = new Paragraph { Margin = new Thickness(0), LineHeight = 19 };
        var pos = 0;
        foreach (var t in tokens)
        {
            if (t is not JArr a || a.Count < 3) continue;
            var s = (int)Json.AsNumber(a[0]);
            var l = (int)Json.AsNumber(a[1]);
            if (s < pos || s >= text.Length || l <= 0) continue;
            if (s > pos) p.Inlines.Add(new Run(text.Substring(pos, s - pos)));
            l = Math.Min(l, text.Length - s);
            var type = Json.AsString(a[2]);
            var run = new Run(text.Substring(s, l));
            if (type is not ("ident" or "punct" or "operator")) run.Foreground = Theme.BrushOf(Theme.Syntax(type));
            if (type == "comment") run.FontStyle = FontStyles.Italic;
            p.Inlines.Add(run);
            pos = s + l;
        }
        if (pos < text.Length) p.Inlines.Add(new Run(text.Substring(pos)));
        box.Document.Blocks.Clear();
        box.Document.Blocks.Add(p);
    }

    /// <summary>自己滚不动时把滚轮交给外层</summary>
    private void PassWheel(object sender, MouseWheelEventArgs e)
    {
        if (e.Handled) return;
        if (FindScroll(box) is { ScrollableHeight: > 0 } sv && (e.Delta < 0 ? sv.VerticalOffset < sv.ScrollableHeight - 0.5 : sv.VerticalOffset > 0.5)) return;
        e.Handled = true;
        RaiseEvent(new MouseWheelEventArgs(e.MouseDevice, e.Timestamp, e.Delta) { RoutedEvent = MouseWheelEvent, Source = this });
    }

    private static ScrollViewer? FindScroll(DependencyObject d)
    {
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(d); i++)
        {
            var c = VisualTreeHelper.GetChild(d, i);
            if (c is ScrollViewer sv) return sv;
            if (FindScroll(c) is { } found) return found;
        }
        return null;
    }

    private static ControlTemplate? plainTemplate;

    private static ControlTemplate PlainTemplate()
    {
        if (plainTemplate != null) return plainTemplate;
        var t = new ControlTemplate(typeof(RichTextBox));
        var sv = new FrameworkElementFactory(typeof(ScrollViewer), "PART_ContentHost");
        sv.SetValue(ScrollViewer.FocusableProperty, false);
        sv.SetValue(ScrollViewer.HorizontalScrollBarVisibilityProperty, ScrollBarVisibility.Disabled);
        sv.SetValue(ScrollViewer.VerticalScrollBarVisibilityProperty, ScrollBarVisibility.Auto);
        t.VisualTree = sv;
        t.Seal();
        plainTemplate = t;
        return t;
    }
}
