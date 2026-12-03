using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// ES 界面用的对话框：属主取当前活动的窗口（在新建索引对话框里再弹预览时叠在它上面）；可以拦住关闭
/// （执行中不让关、有没提交的修改时先确认）。
/// </summary>
internal sealed class EsDialog : Dialog
{
    /// <summary>返回 false 时不关（Esc、右上角关闭、取消按钮）</summary>
    public Func<bool>? CloseGuard;

    public EsDialog(string title, double width, double? height = null, bool resizable = false) : base(title, width, height, resizable)
    {
        var active = Application.Current?.Windows.OfType<Window>().FirstOrDefault(w => w.IsActive && !ReferenceEquals(w, this));
        if (active is { IsLoaded: true, IsVisible: true }) Owner = active;
    }

    protected override bool CanCancel() => CloseGuard?.Invoke() ?? true;

    /// <summary>内容变高时上下各长一半，保持在原来的中间（先显示「加载中」、取到内容后才变高的对话框）</summary>
    public void GrowFromCenter()
    {
        SizeChanged += (_, e) =>
        {
            if (!e.HeightChanged || !IsLoaded || e.PreviousSize.Height <= 0) return;
            Top = Math.Max(SystemParameters.VirtualScreenTop, Top - (e.NewSize.Height - e.PreviousSize.Height) / 2);
        };
    }

    /// <summary>有没提交的修改时的确认（放弃后关闭）</summary>
    public static bool ConfirmDiscard() =>
        Dialogs.Confirm(L.T("designer.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true);
}

/// <summary>
/// 结构页的表格：表头 + 虚拟化的行（行多时只建看得见的行，映射最多 5000 行）。单元格在行出现时才建；
/// 行有右键菜单（复制名称、复制值），可以整行标色（改过的设置）。列宽为负数时按比例分剩余宽度。
/// </summary>
internal sealed class EsTable : Grid
{
    internal sealed class Row
    {
        /// <summary>这一行的单元格（与列一一对应，可以为 null）</summary>
        public Func<UIElement?[]> Cells = () => Array.Empty<UIElement?>();
        public Func<IEnumerable<MenuSpec?>>? Menu;
        /// <summary>整行底色的资源键（null 为默认）</summary>
        public Func<string?>? Tint;
        internal double[] Widths = Array.Empty<double>();
        internal double Height = 28;
    }

    private readonly double[] widths;
    private readonly double rowHeight;
    private readonly ItemsControl list = new() { Focusable = false };
    private readonly TextBlock empty;
    private readonly Border headBox;
    private ScrollViewer? scroller;

    public EsTable(IReadOnlyList<(string Header, double Width)> cols, double rowHeight = 28, string emptyText = "")
    {
        widths = cols.Select(c => c.Width).ToArray();
        this.rowHeight = rowHeight;
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        var head = RowGrid(widths);
        for (var i = 0; i < cols.Count; i++)
        {
            var t = K.Text(cols[i].Header, 11.5, TK.Text3, FontWeights.SemiBold);
            t.Margin = new Thickness(0, 0, 8, 0);
            SetColumn(t, i);
            head.Children.Add(t);
        }
        head.Height = 28;
        headBox = K.Box(head, TK.BgAlt, 0, TK.Border, new Thickness(10, 0, 10, 0), new Thickness(0, 0, 0, 1));
        Children.Add(headBox);
        // 出现竖向滚动条时表头右边让出同样的宽度，列与行对齐
        list.Loaded += (_, _) =>
        {
            if (scroller != null || Scroller() is not { } sv) return;
            scroller = sv;
            sv.ScrollChanged += (_, _) => AlignHeader();
            AlignHeader();
        };

        list.ItemTemplate = new DataTemplate { VisualTree = new FrameworkElementFactory(typeof(RowView)) };
        list.ItemsPanel = new ItemsPanelTemplate(new FrameworkElementFactory(typeof(VirtualizingStackPanel)));
        var tpl = new ControlTemplate(typeof(ItemsControl));
        var sv = new FrameworkElementFactory(typeof(ScrollViewer));
        sv.SetValue(ScrollViewer.CanContentScrollProperty, true);
        sv.SetValue(ScrollViewer.HorizontalScrollBarVisibilityProperty, ScrollBarVisibility.Disabled);
        sv.SetValue(ScrollViewer.VerticalScrollBarVisibilityProperty, ScrollBarVisibility.Auto);
        sv.SetValue(FocusableProperty, false);
        sv.AppendChild(new FrameworkElementFactory(typeof(ItemsPresenter)));
        tpl.VisualTree = sv;
        list.Template = tpl;
        VirtualizingPanel.SetIsVirtualizing(list, true);
        VirtualizingPanel.SetVirtualizationMode(list, VirtualizationMode.Recycling);
        VirtualizingPanel.SetScrollUnit(list, ScrollUnit.Pixel);
        SetRow(list, 1);
        Children.Add(list);

        empty = K.Faint(emptyText, 12);
        empty.HorizontalAlignment = HorizontalAlignment.Center;
        empty.VerticalAlignment = VerticalAlignment.Top;
        empty.Margin = new Thickness(0, 18, 0, 18);
        SetRow(empty, 1);
        Children.Add(empty);
    }

    public int Count { get; private set; }

    /// <summary>表头上方两个角的圆角（放进圆角边框里时与边框吻合）</summary>
    public double HeaderRadius
    {
        set => headBox.CornerRadius = new CornerRadius(value, value, 0, 0);
    }

    /// <summary>换一批行；keepScroll 时保持滚动位置（展开收起树节点、增删一行）</summary>
    public void SetRows(IEnumerable<Row> rows, bool keepScroll = false)
    {
        var items = rows.ToList();
        foreach (var r in items)
        {
            r.Widths = widths;
            r.Height = rowHeight;
        }
        var sv = keepScroll ? scroller ?? Scroller() : null;
        var offset = sv?.VerticalOffset ?? 0;
        Count = items.Count;
        list.ItemsSource = items;
        empty.Visibility = items.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        if (sv != null && offset > 0) Ui.Post(() => sv.ScrollToVerticalOffset(offset), System.Windows.Threading.DispatcherPriority.Loaded);
    }

    private ScrollViewer? Scroller() => VisualTreeHelper.GetChildrenCount(list) > 0 ? VisualTreeHelper.GetChild(list, 0) as ScrollViewer : null;

    private void AlignHeader()
    {
        if (scroller is not { } sv) return;
        var bar = sv.ComputedVerticalScrollBarVisibility == Visibility.Visible ? Math.Max(0, sv.ActualWidth - sv.ViewportWidth) : 0;
        var want = new Thickness(10, 0, 10 + bar, 0);
        if (headBox.Padding != want) headBox.Padding = want;
    }

    internal static Grid RowGrid(double[] widths)
    {
        var g = new Grid();
        foreach (var w in widths)
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = w < 0 ? new GridLength(-w, GridUnitType.Star) : new GridLength(w) });
        return g;
    }

    /// <summary>一行（虚拟化列表回收复用：DataContext 变了就重建单元格）</summary>
    internal sealed class RowView : Border
    {
        private bool hover;

        public RowView()
        {
            BorderThickness = new Thickness(0, 0, 0, 1);
            SetResourceReference(BorderBrushProperty, TK.Border);
            Padding = new Thickness(10, 0, 10, 0);
            SnapsToDevicePixels = true;
            DataContextChanged += (_, _) => Render();
            MouseEnter += (_, _) => { hover = true; Paint(); };
            MouseLeave += (_, _) => { hover = false; Paint(); };
            MouseRightButtonUp += (_, e) =>
            {
                if (DataContext is not Row { Menu: { } menu } || InTextBox(e.OriginalSource as DependencyObject)) return;
                var m = K.Menu(menu());
                if (m.Items.Count == 0) return;
                m.PlacementTarget = this;
                m.IsOpen = true;
                e.Handled = true;
            };
        }

        private static bool InTextBox(DependencyObject? d)
        {
            for (; d != null; d = d is Visual or System.Windows.Media.Media3D.Visual3D ? VisualTreeHelper.GetParent(d) : LogicalTreeHelper.GetParent(d))
                if (d is TextBoxBase or ComboBox) return true;
            return false;
        }

        /// <summary>整行底色：悬停 &gt; 标色 &gt; 透明</summary>
        public void Paint()
        {
            var tint = (DataContext as Row)?.Tint?.Invoke();
            if (hover && tint == null) SetResourceReference(BackgroundProperty, TK.Hover);
            else if (tint != null) SetResourceReference(BackgroundProperty, tint);
            else Background = Brushes.Transparent;
        }

        private void Render()
        {
            if (DataContext is not Row r)
            {
                Child = null;
                return;
            }
            Height = r.Height;
            var g = RowGrid(r.Widths);
            UIElement?[] cells;
            try { cells = r.Cells(); }
            catch (Exception e)
            {
                Log.Error("结构页表格行出错：" + e);
                cells = new UIElement?[] { K.Error(e.Message) };
            }
            for (var i = 0; i < cells.Length && i < r.Widths.Length; i++)
            {
                if (cells[i] is not { } c) continue;
                Region.Detach(c);
                if (c is FrameworkElement fe && fe.Margin == default) fe.Margin = new Thickness(0, 0, 8, 0);
                SetColumn(c, i);
                g.Children.Add(c);
            }
            Child = g;
            Paint();
        }
    }
}

/// <summary>ES 界面的小部件：JSON 编辑器、请求预览、带标题的表单项、可输入的下拉框</summary>
internal static class EsKit
{
    /// <summary>JSON 编辑器（AvalonEdit，核心 lang.tokens 按 json 着色；Ctrl+Shift+F 格式化）</summary>
    public static SqlEditor JsonEditor(string text, string placeholder = "", bool readOnly = false)
    {
        var ed = new SqlEditor(text, placeholder) { QueryLanguage = "json" };
        ed.Editor.IsReadOnly = readOnly;
        return ed;
    }

    /// <summary>只读的请求预览（es 着色、自动换行、不显示行号）</summary>
    public static SqlEditor CodeView(string text)
    {
        var ed = new SqlEditor(text) { QueryLanguage = "es" };
        ed.Editor.IsReadOnly = true;
        ed.Editor.WordWrap = true;
        ed.Editor.ShowLineNumbers = false;
        ed.Editor.Options.HighlightCurrentLine = false;
        return ed;
    }

    /// <summary>给编辑器加边框与固定高度</summary>
    public static Border Framed(UIElement editor, double height)
    {
        var b = K.Box(editor, TK.Bg, 4, TK.BorderStrong);
        b.Height = height;
        b.ClipToBounds = true;
        return b;
    }

    /// <summary>标题在上、控件在下的表单项（必填时标题后加 *）</summary>
    public static FrameworkElement Labeled(string label, UIElement control, bool required = false, string? info = null, UIElement? trailing = null)
    {
        var head = K.Row(4, K.Text(label + (required ? " *" : ""), 12, TK.Text2), info == null ? null : K.Info(info), trailing == null ? null : K.Spacer(), trailing);
        return K.Col(5, head, control);
    }

    /// <summary>可输入的下拉框（列出候选，也可以手填）</summary>
    public static ComboBox EditableCombo(IEnumerable<string> options, string text, Action<string> changed, double width = double.NaN, bool mono = true)
    {
        var c = new ComboBox { IsEditable = true, Width = width, MinHeight = 26, IsTextSearchEnabled = false };
        if (mono) c.SetResourceReference(Control.FontFamilyProperty, TK.MonoFont);
        foreach (var o in options) c.Items.Add(o);
        c.Text = text;
        c.AddHandler(TextBoxBase.TextChangedEvent, new TextChangedEventHandler((_, _) => changed(c.Text)));
        c.SelectionChanged += (_, _) => { if (c.SelectedItem is string s) changed(s); };
        return c;
    }

    /// <summary>单行等宽输入框（结构页的表格里用）</summary>
    public static TextBox Input(string text, Action<string> changed, string placeholder = "", bool mono = true, double height = 24)
    {
        var t = new TextBox { Text = text, MinHeight = height, Height = height, Padding = new Thickness(5, 0, 5, 0) };
        if (mono) t.SetResourceReference(Control.FontFamilyProperty, TK.MonoFont);
        if (placeholder.Length > 0) K.Tip(t, placeholder);
        t.TextChanged += (_, _) => changed(t.Text);
        return t;
    }

    /// <summary>可点击的等宽链接文字（别名指向的索引、数据流的后备索引）</summary>
    public static Btn LinkText(string text, Action click)
    {
        var t = K.Text(text, 12, TK.Accent, mono: true);
        var b = new Btn { Child = t, NormalKey = null, HoverKey = null, PressedKey = null, Padding = new Thickness(0), HorizontalAlignment = HorizontalAlignment.Left };
        b.MouseEnter += (_, _) => t.TextDecorations = TextDecorations.Underline;
        b.MouseLeave += (_, _) => t.TextDecorations = null;
        b.Click += click;
        AutomationProperties2.SetName(b, text);
        return b;
    }

    /// <summary>健康状态的小标（green / yellow / red），浅底色取颜色表的 success_soft / warning_soft / danger_soft</summary>
    public static Border? Health(string health)
    {
        switch (health)
        {
            case "":
                return null;
            case "green":
                return K.Badge(health, TK.Success, TK.SuccessSoft);
            case "yellow":
                return K.Badge(health, TK.Warning, TK.WarningSoft);
            case "red":
                return K.Badge(health, TK.Danger, TK.DangerSoft);
            default:
                return K.Badge(health);
        }
    }

    /// <summary>提示一行（图标 + 文字，可换行）</summary>
    public static FrameworkElement Note(string icon, string text, string fg = TK.Text2)
    {
        var t = K.Text(text, 12, fg, wrap: true);
        return K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, fg == TK.Text2 ? TK.Text3 : fg), 0, 1, 0, 0)), K.Grow(t));
    }

    /// <summary>就地显示的错误块</summary>
    public static FrameworkElement ErrorBox(string text)
    {
        var t = K.Selectable(text, 12, TK.Danger);
        return K.Box(K.Row(8, K.Top(K.Margin(K.Icon("error", 15, TK.Danger), 0, 1, 0, 0)), K.Grow(t)), TK.DangerSoft, 5, null, new Thickness(12, 9, 12, 9));
    }

    /// <summary>复制并提示</summary>
    public static void Copy(string text)
    {
        if (Clipboard2.SetText(text)) Toast.Success(L.T("common.copied"));
    }

    /// <summary>键盘焦点在不在某个元素里面（结构页重建区域前判断要不要保留输入框）</summary>
    public static bool HasFocusWithin(DependencyObject root) => Keyboard.FocusedElement is DependencyObject f && IsAncestor(root, f);

    private static bool IsAncestor(DependencyObject root, DependencyObject d)
    {
        for (var x = d; x != null; x = x is Visual or System.Windows.Media.Media3D.Visual3D ? VisualTreeHelper.GetParent(x) : LogicalTreeHelper.GetParent(x))
            if (ReferenceEquals(x, root)) return true;
        return false;
    }
}
