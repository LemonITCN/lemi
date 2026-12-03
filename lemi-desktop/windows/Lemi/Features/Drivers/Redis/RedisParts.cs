using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;
using ICSharpCode.AvalonEdit;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>Redis 界面共用的小部件：空状态、就地错误、说明行、命令预览、等宽文本编辑区</summary>
internal static class RedisKit
{
    /// <summary>居中的状态（键不存在、类型不能编辑）：图标、文字、可选按钮</summary>
    public static FrameworkElement State(string icon, string text, string? button = null, string? buttonIcon = null, Action? click = null)
    {
        var t = K.Text(text, 12.5, TK.Text3, wrap: true);
        t.TextAlignment = TextAlignment.Center;
        t.MaxWidth = 440;
        var col = K.Col(10,
            K.Center(K.Icon(icon, 28, TK.Text3)),
            K.Center(t),
            button != null && click != null ? K.Center(K.Button(button, click, buttonIcon)) : null);
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.VerticalAlignment = VerticalAlignment.Center;
        col.Margin = new Thickness(24);
        return col;
    }

    /// <summary>就地显示的错误块（文字可选中复制）</summary>
    public static Border ErrorBox(string text, bool mono = false)
    {
        var row = K.Row(8, K.Top(K.Margin(K.Icon("error", 15, TK.Danger), 0, 1, 0, 0)), K.Grow(K.Selectable(text, 12.5, TK.Danger, mono: mono)));
        return K.Box(row, TK.DangerSoft, 6, null, new Thickness(10, 8, 10, 8));
    }

    /// <summary>说明行（图标 + 文字）：警告、提示</summary>
    public static FrameworkElement Note(string icon, string text, string fg = TK.Text2, double size = 12.5, bool bold = false)
    {
        var t = K.Text(text, size, fg, bold ? FontWeights.SemiBold : null, wrap: true);
        return K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, fg), 0, 1, 0, 0)), K.Grow(t));
    }

    /// <summary>表单字段：上方标签（可带说明气泡）+ 控件</summary>
    public static FrameworkElement Labeled(string label, UIElement control, string? info = null) =>
        K.Col(5, K.Row(4, K.Text(label, 12, TK.Text2), info == null ? null : K.Info(info)), control);

    /// <summary>只读的命令预览（按 redis 语言着色、折行、无行号）；高度按行数，最高 maxHeight</summary>
    public static Border Code(IEnumerable<string> statements, string language, double maxHeight = 220)
    {
        var list = statements.ToList();
        var text = string.Join("\n", list);
        var ed = new SqlEditor(text) { QueryLanguage = language.Length > 0 ? language : "redis" };
        ed.Editor.IsReadOnly = true;
        ed.Editor.ShowLineNumbers = false;
        ed.Editor.WordWrap = true;
        ed.Editor.Options.HighlightCurrentLine = false;
        var lines = list.Sum(s => 1 + s.Count(c => c == '\n') + s.Length / 90);
        ed.Height = Math.Min(maxHeight, Math.Max(34, lines * 19 + 14));
        var box = K.Box(ed, TK.Bg, 6, TK.Border, new Thickness(4, 4, 2, 4));
        box.ClipToBounds = true;
        return box;
    }

    /// <summary>等宽的多行文本编辑区（AvalonEdit：大文本也流畅），跟随主题配色</summary>
    public static TextEditor TextArea()
    {
        var ed = new TextEditor
        {
            ShowLineNumbers = false, WordWrap = true, Padding = new Thickness(8, 6, 4, 6), FontSize = 12.5,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
        };
        ed.Options.EnableHyperlinks = false;
        ed.Options.EnableEmailHyperlinks = false;
        ed.Options.AllowScrollBelowDocument = false;
        ed.Options.EnableTextDragDrop = true;
        ed.SetResourceReference(TextEditor.FontFamilyProperty, TK.MonoFont);
        void Apply()
        {
            ed.Background = Theme.BrushOf(Theme.Bg);
            ed.Foreground = Theme.BrushOf(ed.IsReadOnly ? Theme.Text2 : Theme.Text);
            ed.TextArea.SelectionBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, Theme.Dark ? 0.35 : 0.28));
            ed.TextArea.SelectionForeground = null;
            ed.TextArea.SelectionBorder = null;
            ed.TextArea.SelectionCornerRadius = 2;
            ed.TextArea.Caret.CaretBrush = Theme.BrushOf(Theme.Text);
        }
        Apply();
        Theme.Changed.Watch(ed, Apply);
        return ed;
    }

    /// <summary>只读的编辑区文字用次要色（同网页版 textarea[readonly]）</summary>
    public static void SetReadOnly(TextEditor ed, bool readOnly)
    {
        ed.IsReadOnly = readOnly;
        ed.Foreground = Theme.BrushOf(readOnly ? Theme.Text2 : Theme.Text);
    }

    /// <summary>棋盘格底（图片预览的透明区域）</summary>
    public static Brush Checker()
    {
        var a = Theme.BrushOf(Theme.Bg);
        var b = Theme.BrushOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.08 : 0.06));
        var g = new DrawingGroup();
        g.Children.Add(new GeometryDrawing(a, null, new RectangleGeometry(new Rect(0, 0, 16, 16))));
        g.Children.Add(new GeometryDrawing(b, null, new RectangleGeometry(new Rect(0, 0, 8, 8))));
        g.Children.Add(new GeometryDrawing(b, null, new RectangleGeometry(new Rect(8, 8, 8, 8))));
        var brush = new DrawingBrush(g) { TileMode = TileMode.Tile, Viewport = new Rect(0, 0, 16, 16), ViewportUnits = BrushMappingMode.Absolute };
        brush.Freeze();
        return brush;
    }

    /// <summary>生产连接执行前再确认一次（同网页版 explorer.actProdHint）</summary>
    public static bool ProdOk(ConnInfo c) =>
        !c.IsProd || Dialogs.Confirm(L.T("dataio.prodDangerTitle"), L.T("explorer.actProdHint", "conn", c.Name), L.T("common.confirm"), true);

    /// <summary>
    /// 危险操作：输入名字确认（删除键），提示语用 Redis 自己的文案（Dialogs.TypeToConfirm 写的是「表名」）。
    /// </summary>
    public static bool TypeToConfirm(string title, string message, string prompt, string expected, string ok)
    {
        if (Dialog.Suppress) return false;
        var d = new Dialog(title, 460);
        var field = new Field("", "", mono: true);
        var result = false;
        Btn? go = null;
        void Update() { if (go != null) go.IsEnabled = field.Text == expected; }
        field.Changed += _ => Update();
        field.Submitted += () =>
        {
            if (field.Text != expected) return;
            result = true;
            d.Accept();
        };
        var name = K.Selectable(expected, 12.5, TK.Text, mono: true);
        d.SetBody(K.Col(10, K.Text(message, 12.5, TK.Text2, wrap: true), K.Col(4, K.Text(prompt, 12, TK.Text2), name), field));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        go = d.AddButton(ok, () =>
        {
            result = true;
            d.Accept();
        }, BtnKind.Danger, "trash");
        Update();
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
        return result;
    }

    /// <summary>/actions 的计划结果：执行到一半失败时的说明；没有失败返回 null</summary>
    public static string? PlanFailure(JObj r) =>
        r.Int("failed_at", -1) >= 0 ? L.T("explorer.actFailed", "n", r.Int("failed_at") + 1, "applied", r.Int("applied"), "err", r.Str("error")) : null;
}

/// <summary>执行中不能关闭的对话框（预览、执行请求进行时 Esc 与右上角关闭无效）</summary>
internal sealed class RedisDialog : Dialog
{
    public bool Busy;
    /// <summary>表单对话框的提交（Enter 与主按钮共用）</summary>
    public Action Submit = () => { };
    /// <summary>输入变了：重新判断主按钮能不能点</summary>
    public Action Revalidate = () => { };

    public RedisDialog(string title, double width, double? height = null, bool resizable = false) : base(title, width, height, resizable) { }

    protected override bool CanCancel() => !Busy;
}

/// <summary>两列的输入行（哈希字段 / 值、有序集合成员 / 分数、Stream 字段 / 值）：可增删行</summary>
internal sealed class RedisPairsEditor : Border
{
    private readonly List<(Field A, Field B)> rows = new();
    private readonly StackPanel list = new();
    private string phA, phB;

    public RedisPairsEditor(string placeholderA, string placeholderB, string addLabel)
    {
        phA = placeholderA;
        phB = placeholderB;
        var add = K.Button(addLabel, () => AddRow(true), "plus", BtnKind.Ghost);
        add.HorizontalAlignment = HorizontalAlignment.Left;
        Child = K.Col(6, list, add);
        AddRow(false);
    }

    /// <summary>换占位文字（新建键对话框换类型时：字段 / 值 ↔ 成员 / 分数）</summary>
    public void SetPlaceholders(string a, string b)
    {
        phA = a;
        phB = b;
        foreach (var (fa, fb) in rows)
        {
            fa.Placeholder = a;
            fb.Placeholder = b;
        }
    }

    public List<(string A, string B)> Pairs => rows.Select(r => (r.A.Text, r.B.Text)).ToList();

    private void AddRow(bool focus)
    {
        var a = new Field("", phA, mono: true);
        var b = new Field("", phB, mono: true);
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(6) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1.4, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(30) });
        g.Children.Add(a);
        Grid.SetColumn(b, 2);
        g.Children.Add(b);
        var entry = (a, b);
        var remove = K.IconButton("close", L.T("common.delete"), () =>
        {
            if (rows.Count < 2) return;
            rows.Remove(entry);
            list.Children.Remove(g);
            Sync();
        }, 13, 24);
        remove.HorizontalAlignment = HorizontalAlignment.Right;
        Grid.SetColumn(remove, 3);
        g.Children.Add(remove);
        g.Margin = new Thickness(0, 0, 0, 6);
        g.Tag = remove;
        rows.Add(entry);
        list.Children.Add(g);
        Sync();
        if (focus) Ui.Post(() => a.FocusInput(), System.Windows.Threading.DispatcherPriority.Input);
    }

    /// <summary>只剩一行时不能删</summary>
    private void Sync()
    {
        foreach (var c in list.Children.OfType<Grid>())
            if (c.Tag is Btn b) b.IsEnabled = rows.Count > 1;
    }
}

/// <summary>分段按钮之外的一个小开关按钮（工具栏上的「自动换行」「树形查看」）</summary>
internal static class RedisToggle
{
    public static Btn Make(string icon, string tip, bool on, Action<bool> changed, bool enabled = true)
    {
        Btn? b = null;
        b = K.IconButton(icon, tip, () =>
        {
            b!.Active = !b.Active;
            changed(b.Active);
        }, 15, 26, on);
        b.IsEnabled = enabled;
        return b;
    }
}

/// <summary>文字前加一段灰色说明（「编码 listpack」这样的键信息）</summary>
internal static class RedisFact
{
    public static FrameworkElement Make(string label, string value)
    {
        var tb = new TextBlock { FontSize = 12, VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis };
        var l = new Run(label + " ");
        l.SetResourceReference(TextElement.ForegroundProperty, TK.Text3);
        var v = new Run(value);
        v.SetResourceReference(TextElement.ForegroundProperty, TK.Text);
        v.SetResourceReference(TextElement.FontFamilyProperty, TK.MonoFont);
        tb.Inlines.Add(l);
        tb.Inlines.Add(v);
        return tb;
    }
}

/// <summary>键盘：Ctrl+S、F5 之类的快捷键判断</summary>
internal static class RedisKeys
{
    public static bool Ctrl(KeyEventArgs e, Key k) => Keyboard.Modifiers == ModifierKeys.Control && (e.Key == Key.System ? e.SystemKey : e.Key) == k;
    public static bool Plain(KeyEventArgs e, Key k) => Keyboard.Modifiers == ModifierKeys.None && e.Key == k;
}
