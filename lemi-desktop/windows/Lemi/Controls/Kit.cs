using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Media.Animation;
using System.Windows.Shapes;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>图标（核心图标集的路径，按前景色描边/填充，跟随父元素的文字色）</summary>
internal sealed class IconView : FrameworkElement
{
    public static readonly DependencyProperty ForegroundProperty = TextElement.ForegroundProperty.AddOwner(typeof(IconView),
        new FrameworkPropertyMetadata(Brushes.Gray, FrameworkPropertyMetadataOptions.Inherits | FrameworkPropertyMetadataOptions.AffectsRender));

    public static readonly DependencyProperty NameProperty2 = DependencyProperty.Register("IconName", typeof(string), typeof(IconView),
        new FrameworkPropertyMetadata("", FrameworkPropertyMetadataOptions.AffectsRender));

    public Brush Foreground
    {
        get => (Brush)GetValue(ForegroundProperty);
        set => SetValue(ForegroundProperty, value);
    }

    public string IconName
    {
        get => (string)GetValue(NameProperty2);
        set => SetValue(NameProperty2, value);
    }

    public double Size;
    public double Stroke = 1.6;

    public IconView(string name, double size)
    {
        IconName = name;
        Size = size;
        Width = size;
        Height = size;
        SnapsToDevicePixels = true;
        IsHitTestVisible = false;
    }

    protected override void OnRender(DrawingContext dc)
    {
        if (string.IsNullOrEmpty(IconName)) return;
        // 小尺寸时线宽不低于约 1.1 个逻辑像素，免得发虚
        var w = Math.Max(Stroke, 1.1 * 24 / Math.Max(1, Size));
        IconSet.Draw(dc, IconName, new Rect(0, 0, Size, Size), Foreground, w);
    }
}

internal enum BtnKind { Secondary, Primary, Ghost, Danger, DangerGhost, Link }

/// <summary>可点击的块：悬停、按下底色，Enter / 空格触发，禁用时半透明。界面里的按钮都基于它（扁平外观，不用系统按钮）。</summary>
internal class Btn : Border
{
    public event Action? Click;
    public event Action? DoubleClick;
    public string? NormalKey;
    public string? HoverKey = TK.Hover;
    public string? PressedKey = TK.Pressed;
    public string? BorderKey;
    public string? HoverBorderKey;
    public string? ActiveKey = TK.AccentSoft;
    private bool hover, down, active;

    public Btn()
    {
        Cursor = Cursors.Hand;
        Focusable = true;
        FocusVisualStyle = Styles.FocusVisual;
        Background = Brushes.Transparent;
        SnapsToDevicePixels = true;
        System.Windows.Shell.WindowChrome.SetIsHitTestVisibleInChrome(this, true);
        IsEnabledChanged += (_, _) =>
        {
            Opacity = IsEnabled ? 1 : 0.42;
            UpdateLook();
        };
    }

    public bool Active
    {
        get => active;
        set { active = value; UpdateLook(); }
    }

    public void UpdateLook()
    {
        var key = down && hover && IsEnabled ? PressedKey ?? HoverKey : hover && IsEnabled ? HoverKey : active ? ActiveKey : NormalKey;
        if (key == null) Background = Brushes.Transparent;
        else SetResourceReference(BackgroundProperty, key);
        var bk = hover && IsEnabled && HoverBorderKey != null ? HoverBorderKey : BorderKey;
        if (bk != null) SetResourceReference(BorderBrushProperty, bk);
    }

    public void PerformClick() => Click?.Invoke();

    protected override void OnMouseEnter(MouseEventArgs e) { hover = true; UpdateLook(); base.OnMouseEnter(e); }
    protected override void OnMouseLeave(MouseEventArgs e) { hover = false; UpdateLook(); base.OnMouseLeave(e); }

    protected override void OnMouseLeftButtonDown(MouseButtonEventArgs e)
    {
        base.OnMouseLeftButtonDown(e);
        if (e.ClickCount == 2 && DoubleClick != null)
        {
            e.Handled = true;
            DoubleClick();
            return;
        }
        down = true;
        CaptureMouse();
        UpdateLook();
        e.Handled = true;
    }

    protected override void OnMouseLeftButtonUp(MouseButtonEventArgs e)
    {
        base.OnMouseLeftButtonUp(e);
        if (!down) return;
        down = false;
        ReleaseMouseCapture();
        UpdateLook();
        var p = e.GetPosition(this);
        if (p.X >= 0 && p.Y >= 0 && p.X <= ActualWidth && p.Y <= ActualHeight && IsEnabled) Click?.Invoke();
        e.Handled = true;
    }

    protected override void OnLostMouseCapture(MouseEventArgs e)
    {
        base.OnLostMouseCapture(e);
        if (!down) return;
        down = false;
        UpdateLook();
    }

    protected override void OnKeyDown(KeyEventArgs e)
    {
        base.OnKeyDown(e);
        if (e.Key is Key.Enter or Key.Space && Click != null && IsEnabled)
        {
            Click();
            e.Handled = true;
        }
    }
}

/// <summary>开关（设置页用；强调色画）</summary>
internal sealed class ToggleSwitch : Btn
{
    private bool on;
    private readonly Border track;
    private readonly Ellipse thumb;
    public event Action<bool>? Changed;

    public ToggleSwitch(bool isOn)
    {
        on = isOn;
        Width = 34;
        Height = 18;
        CornerRadius = new CornerRadius(9);
        HoverKey = null;
        PressedKey = null;
        track = new Border { CornerRadius = new CornerRadius(9), BorderThickness = new Thickness(1) };
        thumb = new Ellipse { Width = 12, Height = 12, Margin = new Thickness(3, 0, 3, 0), VerticalAlignment = VerticalAlignment.Center };
        var g = new Grid();
        g.Children.Add(track);
        g.Children.Add(thumb);
        Child = g;
        Click += () => { IsOn = !on; Changed?.Invoke(on); };
        AutomationProperties2.SetName(this, "switch");
        Render();
    }

    public bool IsOn
    {
        get => on;
        set { on = value; Render(); }
    }

    private void Render()
    {
        track.SetResourceReference(Border.BackgroundProperty, on ? TK.Accent : TK.Input);
        track.SetResourceReference(Border.BorderBrushProperty, on ? TK.Accent : TK.Text3);
        thumb.SetResourceReference(Shape.FillProperty, on ? TK.AccentText : TK.Text2);
        thumb.HorizontalAlignment = on ? HorizontalAlignment.Right : HorizontalAlignment.Left;
    }
}

/// <summary>无障碍名称（屏幕阅读器读出的控件名）</summary>
internal static class AutomationProperties2
{
    public static void SetName(DependencyObject d, string name) => System.Windows.Automation.AutomationProperties.SetName(d, name);
}

/// <summary>带占位文字的输入框（单行 / 多行 / 等宽）</summary>
internal sealed class Field : Grid
{
    public readonly TextBox Box;
    private readonly TextBlock placeholder;
    public event Action<string>? Changed;
    public event Action? Submitted;
    public event Action? Escaped;

    public Field(string text = "", string placeholderText = "", bool mono = false, bool multiline = false, double fontSize = 12)
    {
        Box = new TextBox
        {
            Text = text, FontSize = fontSize, AcceptsReturn = multiline, AcceptsTab = false,
            TextWrapping = multiline ? TextWrapping.Wrap : TextWrapping.NoWrap,
        };
        if (mono) Box.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        if (multiline)
        {
            Box.VerticalContentAlignment = VerticalAlignment.Top;
            Box.Padding = new Thickness(5, 4, 5, 4);
            Box.VerticalScrollBarVisibility = ScrollBarVisibility.Auto;
        }
        placeholder = new TextBlock
        {
            Text = placeholderText, FontSize = fontSize, IsHitTestVisible = false, TextTrimming = TextTrimming.CharacterEllipsis,
            Margin = new Thickness(8, multiline ? 5 : 0, 8, 0), VerticalAlignment = multiline ? VerticalAlignment.Top : VerticalAlignment.Center,
        };
        placeholder.SetResourceReference(TextBlock.ForegroundProperty, TK.Text3);
        if (mono) placeholder.SetResourceReference(TextBlock.FontFamilyProperty, TK.MonoFont);
        Box.TextChanged += (_, _) =>
        {
            UpdatePlaceholder();
            Changed?.Invoke(Box.Text);
        };
        Box.PreviewKeyDown += (_, e) =>
        {
            if (e.Key == Key.Enter && !multiline && Submitted != null && Keyboard.Modifiers == ModifierKeys.None)
            {
                Submitted();
                e.Handled = true;
            }
            else if (e.Key == Key.Escape && Escaped != null)
            {
                Escaped();
                e.Handled = true;
            }
        };
        Children.Add(Box);
        Children.Add(placeholder);
        UpdatePlaceholder();
    }

    public string Text
    {
        get => Box.Text;
        set => Box.Text = value;
    }

    public string Placeholder
    {
        get => placeholder.Text;
        set => placeholder.Text = value;
    }

    public void FocusInput()
    {
        Box.Focus();
        Keyboard.Focus(Box);
        Box.SelectAll();
    }

    private void UpdatePlaceholder() => placeholder.Visibility = Box.Text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
}

/// <summary>口令输入框（带占位文字）</summary>
internal sealed class PasswordField : Grid
{
    public readonly PasswordBox Box = new();
    private readonly TextBlock placeholder;
    public event Action? Submitted;

    public PasswordField(string placeholderText = "")
    {
        placeholder = new TextBlock { Text = placeholderText, IsHitTestVisible = false, Margin = new Thickness(8, 0, 8, 0), VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis };
        placeholder.SetResourceReference(TextBlock.ForegroundProperty, TK.Text3);
        Box.PasswordChanged += (_, _) => placeholder.Visibility = Box.Password.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
        Box.PreviewKeyDown += (_, e) =>
        {
            if (e.Key == Key.Enter && Submitted != null)
            {
                Submitted();
                e.Handled = true;
            }
        };
        Children.Add(Box);
        Children.Add(placeholder);
    }

    public string Password
    {
        get => Box.Password;
        set => Box.Password = value;
    }

    public string Placeholder
    {
        get => placeholder.Text;
        set => placeholder.Text = value;
    }

    public void FocusInput()
    {
        Box.Focus();
        Keyboard.Focus(Box);
    }
}

/// <summary>分段选择（几个互斥选项）</summary>
internal sealed class Segmented : Border
{
    private readonly List<(string Value, Btn Btn)> items = new();
    private string value;
    public event Action<string>? Changed;

    public Segmented(IEnumerable<(string Value, string Label)> options, string selected)
    {
        value = selected;
        CornerRadius = new CornerRadius(5);
        Padding = new Thickness(2);
        SetResourceReference(BackgroundProperty, TK.Hover);
        var row = new StackPanel { Orientation = Orientation.Horizontal };
        foreach (var (v, label) in options)
        {
            var b = new Btn
            {
                CornerRadius = new CornerRadius(4), Padding = new Thickness(10, 3, 10, 3), HoverKey = TK.Hover, ActiveKey = TK.Elevated,
                Child = new TextBlock { Text = label, FontSize = 12, VerticalAlignment = VerticalAlignment.Center },
            };
            var captured = v;
            b.Click += () =>
            {
                if (value == captured) return;
                Value = captured;
                Changed?.Invoke(captured);
            };
            items.Add((v, b));
            row.Children.Add(b);
        }
        Child = row;
        Render();
    }

    public string Value
    {
        get => value;
        set { this.value = value; Render(); }
    }

    private void Render()
    {
        foreach (var (v, b) in items)
        {
            b.Active = v == value;
            b.SetResourceReference(TextElement.ForegroundProperty, v == value ? TK.Text : TK.Text2);
            if (b.Child is TextBlock t) t.FontWeight = v == value ? FontWeights.SemiBold : FontWeights.Normal;
        }
    }
}

/// <summary>转圈的加载指示</summary>
internal sealed class Spinner : FrameworkElement
{
    private readonly double size;
    private readonly RotateTransform rot = new();

    public Spinner(double size = 14)
    {
        this.size = size;
        Width = size;
        Height = size;
        RenderTransform = rot;
        RenderTransformOrigin = new Point(0.5, 0.5);
        IsHitTestVisible = false;
        Loaded += (_, _) => rot.BeginAnimation(RotateTransform.AngleProperty, new DoubleAnimation(0, 360, TimeSpan.FromMilliseconds(800)) { RepeatBehavior = RepeatBehavior.Forever });
        Unloaded += (_, _) => rot.BeginAnimation(RotateTransform.AngleProperty, null);
        Theme.Changed.Watch(this, InvalidateVisual);
    }

    protected override void OnRender(DrawingContext dc)
    {
        var r = size / 2 - 1.5;
        var c = new Point(size / 2, size / 2);
        dc.DrawEllipse(null, Theme.PenOf(Colors2.WithAlpha(Theme.Text, 0.15), 2), c, r, r);
        var g = new StreamGeometry();
        using (var ctx = g.Open())
        {
            ctx.BeginFigure(new Point(c.X, c.Y - r), false, false);
            ctx.ArcTo(new Point(c.X + r, c.Y), new Size(r, r), 0, false, SweepDirection.Clockwise, true, false);
        }
        g.Freeze();
        var pen = new Pen(Theme.BrushOf(Theme.Accent), 2) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round };
        dc.DrawGeometry(null, pen, g);
    }
}

/// <summary>菜单项描述（右键菜单、下拉菜单、菜单栏共用）</summary>
internal sealed record MenuSpec(string Text, Action? Run = null, string? Icon = null, string? Gesture = null, bool Enabled = true,
    bool Checked = false, bool Danger = false, List<MenuSpec>? Sub = null, bool Separator = false, bool Heading = false)
{
    public static MenuSpec Sep => new("", Separator: true);
    public static MenuSpec Head(string text) => new(text, Heading: true, Enabled: false);
}

/// <summary>界面小部件工厂</summary>
internal static class K
{
    public static T Fg<T>(T e, string key) where T : FrameworkElement
    {
        e.SetResourceReference(TextElement.ForegroundProperty, key);
        return e;
    }

    public static T Bg<T>(T e, string key) where T : FrameworkElement
    {
        switch (e)
        {
            case Border b: b.SetResourceReference(Border.BackgroundProperty, key); break;
            case Panel p: p.SetResourceReference(Panel.BackgroundProperty, key); break;
            case Control c: c.SetResourceReference(Control.BackgroundProperty, key); break;
        }
        return e;
    }

    public static TextBlock Text(string s, double size = 12, string? fg = TK.Text, FontWeight? weight = null, bool wrap = false, bool mono = false)
    {
        var t = new TextBlock
        {
            Text = s, FontSize = size, FontWeight = weight ?? FontWeights.Normal,
            TextWrapping = wrap ? TextWrapping.Wrap : TextWrapping.NoWrap,
            TextTrimming = wrap ? TextTrimming.None : TextTrimming.CharacterEllipsis,
            VerticalAlignment = VerticalAlignment.Center,
        };
        if (fg != null) t.SetResourceReference(TextBlock.ForegroundProperty, fg);
        if (mono) t.SetResourceReference(TextBlock.FontFamilyProperty, TK.MonoFont);
        return t;
    }

    /// <summary>继承父元素文字色的文字（按钮里用）</summary>
    public static TextBlock Label(string s, double size = 12, FontWeight? weight = null) => Text(s, size, null, weight);
    public static TextBlock Muted(string s, double size = 12, bool wrap = false) => Text(s, size, TK.Text2, wrap: wrap);
    public static TextBlock Faint(string s, double size = 11.5, bool wrap = false) => Text(s, size, TK.Text3, wrap: wrap);
    public static TextBlock Semi(string s, double size = 12.5, string? fg = TK.Text) => Text(s, size, fg, FontWeights.SemiBold);
    public static TextBlock Title(string s, double size = 15) => Text(s, size, TK.Text, FontWeights.SemiBold);
    public static TextBlock Error(string s, double size = 12) => Text(s, size, TK.Danger, wrap: true);

    /// <summary>可选中复制的文字（只读、无边框的输入框）</summary>
    public static TextBox Selectable(string s, double size = 12, string fg = TK.Text, bool mono = false, bool wrap = true)
    {
        var t = new TextBox
        {
            Text = s, IsReadOnly = true, BorderThickness = new Thickness(0), Background = Brushes.Transparent, Padding = new Thickness(0), MinHeight = 0,
            FontSize = size, TextWrapping = wrap ? TextWrapping.Wrap : TextWrapping.NoWrap, IsReadOnlyCaretVisible = false,
            VerticalContentAlignment = VerticalAlignment.Top,
        };
        t.SetResourceReference(TextBox.ForegroundProperty, fg);
        if (mono) t.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        // 只读文字不需要输入框的悬停、聚焦边框
        t.Template = SelectableTemplate();
        // 只读文本框会吃掉滚轮：自己滚不动时交给外层（否则鼠标停在文字上整页滚不动）
        t.PreviewMouseWheel += (_, e) =>
        {
            if (e.Handled) return;
            var inner = FindScroll(t);
            var canScroll = inner != null && (e.Delta < 0 ? inner.VerticalOffset < inner.ScrollableHeight : inner.VerticalOffset > 0);
            if (canScroll) return;
            e.Handled = true;
            var parent = System.Windows.Media.VisualTreeHelper.GetParent(t) as UIElement;
            parent?.RaiseEvent(new System.Windows.Input.MouseWheelEventArgs(e.MouseDevice, e.Timestamp, e.Delta) { RoutedEvent = UIElement.MouseWheelEvent, Source = t });
        };
        return t;
    }

    private static ScrollViewer? FindScroll(DependencyObject d)
    {
        if (d is ScrollViewer sv) return sv;
        var n = System.Windows.Media.VisualTreeHelper.GetChildrenCount(d);
        for (var i = 0; i < n; i++)
            if (FindScroll(System.Windows.Media.VisualTreeHelper.GetChild(d, i)) is { } found) return found;
        return null;
    }

    private static ControlTemplate? selectableTemplate;

    private static ControlTemplate SelectableTemplate()
    {
        if (selectableTemplate != null) return selectableTemplate;
        var t = new ControlTemplate(typeof(TextBox));
        var sv = new FrameworkElementFactory(typeof(ScrollViewer), "PART_ContentHost");
        sv.SetValue(ScrollViewer.FocusableProperty, false);
        sv.SetValue(ScrollViewer.HorizontalScrollBarVisibilityProperty, ScrollBarVisibility.Hidden);
        sv.SetValue(ScrollViewer.VerticalScrollBarVisibilityProperty, ScrollBarVisibility.Hidden);
        t.VisualTree = sv;
        t.Seal();
        selectableTemplate = t;
        return t;
    }

    public static IconView Icon(string name, double size = 14, string? fg = null)
    {
        var i = new IconView(name, size) { VerticalAlignment = VerticalAlignment.Center };
        if (fg != null) i.SetResourceReference(IconView.ForegroundProperty, fg);
        return i;
    }

    public static Flex Row(double spacing, params UIElement?[] children)
    {
        var f = new Flex { Horizontal = true, Spacing = spacing };
        foreach (var c in children) if (c != null) { Region.Detach(c); f.Children.Add(c); }
        return f;
    }

    public static Flex Col(double spacing, params UIElement?[] children)
    {
        var f = new Flex { Horizontal = false, Spacing = spacing };
        foreach (var c in children) if (c != null) { Region.Detach(c); f.Children.Add(c); }
        return f;
    }

    public static Flex Col(double spacing, IEnumerable<UIElement?> children) => Col(spacing, children.ToArray());
    public static Flex Row(double spacing, IEnumerable<UIElement?> children) => Row(spacing, children.ToArray());

    public static T Grow<T>(T e, double g = 1) where T : UIElement { Flex.SetGrow(e, g); return e; }
    public static FrameworkElement Spacer() => Grow(new Border());
    public static FrameworkElement Gap(double size) => new Border { Width = size, Height = size };

    public static T Margin<T>(T e, double l, double t, double r, double b) where T : FrameworkElement { e.Margin = new Thickness(l, t, r, b); return e; }
    public static T Margin<T>(T e, double all) where T : FrameworkElement { e.Margin = new Thickness(all); return e; }
    public static T Width<T>(T e, double w) where T : FrameworkElement { e.Width = w; return e; }
    public static T Height<T>(T e, double h) where T : FrameworkElement { e.Height = h; return e; }
    public static T Left<T>(T e) where T : FrameworkElement { e.HorizontalAlignment = HorizontalAlignment.Left; return e; }
    public static T Top<T>(T e) where T : FrameworkElement { e.VerticalAlignment = VerticalAlignment.Top; return e; }
    public static T Center<T>(T e) where T : FrameworkElement { e.HorizontalAlignment = HorizontalAlignment.Center; e.VerticalAlignment = VerticalAlignment.Center; return e; }

    /// <summary>悬停提示（文字自动换行）</summary>
    public static T Tip<T>(T e, string? tip) where T : FrameworkElement
    {
        if (string.IsNullOrEmpty(tip)) return e;
        e.ToolTip = new TextBlock { Text = tip, TextWrapping = TextWrapping.Wrap, MaxWidth = 420 };
        ToolTipService.SetInitialShowDelay(e, 450);
        if (e is Btn) AutomationProperties2.SetName(e, tip!);
        return e;
    }

    public static Border Pad(UIElement? child, double l, double t, double r, double b) => new() { Padding = new Thickness(l, t, r, b), Child = Detached(child) };
    public static Border Pad(UIElement? child, double all) => new() { Padding = new Thickness(all), Child = Detached(child) };

    public static Border Box(UIElement? child, string? bg = null, double radius = 0, string? border = null, Thickness? padding = null, Thickness? borderThickness = null)
    {
        var b = new Border
        {
            Child = Detached(child), CornerRadius = new CornerRadius(radius), Padding = padding ?? new Thickness(0), SnapsToDevicePixels = true,
            BorderThickness = border == null ? new Thickness(0) : borderThickness ?? new Thickness(1),
        };
        if (bg != null) b.SetResourceReference(Border.BackgroundProperty, bg);
        if (border != null) b.SetResourceReference(Border.BorderBrushProperty, border);
        return b;
    }

    private static UIElement? Detached(UIElement? e) { Region.Detach(e); return e; }

    public static Border HLine(string key = TK.Border)
    {
        var b = new Border { Height = 1, SnapsToDevicePixels = true };
        b.SetResourceReference(Border.BackgroundProperty, key);
        return b;
    }

    public static Border VLine(string key = TK.Border)
    {
        var b = new Border { Width = 1, SnapsToDevicePixels = true };
        b.SetResourceReference(Border.BackgroundProperty, key);
        Flex.SetStretch(b, true);
        return b;
    }

    public static ScrollViewer Scroll(UIElement content, bool horizontal = false)
    {
        var sv = new ScrollViewer
        {
            Content = Detached(content),
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = horizontal ? ScrollBarVisibility.Auto : ScrollBarVisibility.Disabled,
            Focusable = false,
            PanningMode = PanningMode.Both,
        };
        ForwardWheel(sv);
        return sv;
    }

    /// <summary>
    /// 滚轮交给真正能滚的那一层：Markdown 正文（RichTextBox）、代码块、只读文本框里都有一个不能纵向滚动的内层
    /// ScrollViewer，它会吞掉滚轮，鼠标停在上面时外层滚不动。外层先接住滚轮：鼠标下面有真能纵向滚动的内层
    /// （编辑器、多行输入框、行没显示全的表格）时交给它，否则滚动外层。
    /// </summary>
    public static void ForwardWheel(ScrollViewer sv)
    {
        sv.PreviewMouseWheel += (_, e) =>
        {
            if (e.Handled || sv.ScrollableHeight <= 0) return;
            for (var d = e.OriginalSource as DependencyObject; d != null && !ReferenceEquals(d, sv); d = WheelParent(d))
            {
                if (d is ScrollViewer inner && inner.VerticalScrollBarVisibility != ScrollBarVisibility.Disabled && inner.ScrollableHeight > 0) return;
                if (d is DataGridView dg && dg.Children.OfType<System.Windows.Controls.Primitives.ScrollBar>().Any(b => b.Orientation == Orientation.Vertical && b.Visibility == Visibility.Visible)) return;
            }
            var step = (SystemParameters.WheelScrollLines > 0 ? SystemParameters.WheelScrollLines : 3) * 16.0;
            sv.ScrollToVerticalOffset(sv.VerticalOffset - e.Delta / 120.0 * step);
            e.Handled = true;
        };
    }

    private static DependencyObject? WheelParent(DependencyObject d) =>
        d is System.Windows.Media.Visual or System.Windows.Media.Media3D.Visual3D
            ? System.Windows.Media.VisualTreeHelper.GetParent(d) ?? LogicalTreeHelper.GetParent(d)
            : LogicalTreeHelper.GetParent(d);

    // ---------- 按钮 ----------

    public static Btn Button(string text, Action click, string? icon = null, BtnKind kind = BtnKind.Secondary, bool enabled = true, double height = 26)
    {
        var b = new Btn { CornerRadius = new CornerRadius(5), Height = height, Padding = new Thickness(icon != null && text.Length == 0 ? 6 : 11, 0, 11, 0), MinWidth = text.Length > 0 ? 64 : 0 };
        string? fg;
        switch (kind)
        {
            case BtnKind.Primary:
                b.NormalKey = TK.Accent;
                b.HoverKey = TK.Accent;
                b.PressedKey = TK.Accent;
                fg = TK.AccentText;
                break;
            case BtnKind.Danger:
                b.NormalKey = TK.Danger;
                b.HoverKey = TK.Danger;
                b.PressedKey = TK.Danger;
                fg = null; // 红底白字
                break;
            case BtnKind.Ghost:
                b.NormalKey = null;
                fg = TK.Text;
                b.MinWidth = 0;
                break;
            case BtnKind.DangerGhost:
                b.NormalKey = null;
                b.HoverKey = TK.DangerSoft;
                fg = TK.Danger;
                b.MinWidth = 0;
                break;
            case BtnKind.Link:
                b.NormalKey = null;
                b.HoverKey = null;
                b.PressedKey = null;
                b.Padding = new Thickness(0);
                b.MinWidth = 0;
                fg = TK.Accent;
                break;
            default:
                b.NormalKey = TK.Elevated;
                b.HoverKey = TK.Hover;
                b.BorderKey = TK.BorderStrong;
                b.BorderThickness = new Thickness(1);
                fg = TK.Text;
                break;
        }
        if (kind is BtnKind.Primary or BtnKind.Danger)
        {
            // 强调色按钮悬停时整体略暗
            b.MouseEnter += (_, _) => b.Opacity = b.IsEnabled ? 0.9 : 0.42;
            b.MouseLeave += (_, _) => b.Opacity = b.IsEnabled ? 1 : 0.42;
        }
        if (fg == null) b.SetValue(TextElement.ForegroundProperty, Brushes.White);
        else b.SetResourceReference(TextElement.ForegroundProperty, fg);
        var label = Label(text, 12, kind is BtnKind.Primary or BtnKind.Danger ? FontWeights.SemiBold : FontWeights.Normal);
        b.Child = icon == null ? label : text.Length == 0 ? Icon(icon, 14) : Row(6, Icon(icon, 14), label);
        b.UpdateLook();
        b.Click += click;
        b.IsEnabled = enabled;
        AutomationProperties2.SetName(b, text);
        return b;
    }

    public static Btn Primary(string text, Action click, string? icon = null, bool enabled = true) => Button(text, click, icon, BtnKind.Primary, enabled);
    public static Btn Link(string text, Action click) => Button(text, click, null, BtnKind.Link, height: 18);

    /// <summary>工具栏图标按钮</summary>
    public static Btn IconButton(string icon, string tip, Action click, double size = 16, double box = 26, bool active = false, string fg = TK.Text2)
    {
        var b = new Btn { Width = box, Height = box, CornerRadius = new CornerRadius(5), Child = Icon(icon, size), NormalKey = null };
        b.SetResourceReference(TextElement.ForegroundProperty, fg);
        b.Active = active;
        b.Click += click;
        Tip(b, tip);
        b.UpdateLook();
        return b;
    }

    /// <summary>工具栏上带文字的扁平按钮</summary>
    public static Btn ToolButton(string text, string? icon, Action click, string? tip = null)
    {
        var b = new Btn { Height = 26, CornerRadius = new CornerRadius(5), Padding = new Thickness(7, 0, 8, 0), NormalKey = null };
        b.SetResourceReference(TextElement.ForegroundProperty, TK.Text);
        b.Child = icon == null ? Label(text) : Row(5, Fg(Icon(icon, 15), TK.Text2), Label(text));
        b.Click += click;
        Tip(b, tip);
        AutomationProperties2.SetName(b, text);
        b.UpdateLook();
        return b;
    }

    public static Border Badge(string text, string fg = TK.Text2, string bg = TK.Hover, double size = 10.5)
    {
        var t = Text(text, size, fg, FontWeights.SemiBold);
        var b = new Border { CornerRadius = new CornerRadius(3), Padding = new Thickness(5, 0, 5, 1), Child = t, VerticalAlignment = VerticalAlignment.Center };
        b.SetResourceReference(Border.BackgroundProperty, bg);
        return b;
    }

    /// <summary>圆点（状态）</summary>
    public static Ellipse Dot(Color c, double size = 7) => new()
    {
        Width = size, Height = size, Fill = Theme.BrushOf(c), VerticalAlignment = VerticalAlignment.Center,
    };

    /// <summary>「i」说明气泡：悬停显示说明（界面不铺解释性小字）</summary>
    public static FrameworkElement Info(string text)
    {
        var i = Icon("info", 13, TK.Text3);
        var host = new Border { Child = i, Background = Brushes.Transparent, Padding = new Thickness(2), Cursor = Cursors.Help, VerticalAlignment = VerticalAlignment.Center };
        host.ToolTip = new TextBlock { Text = text, TextWrapping = TextWrapping.Wrap, MaxWidth = 380 };
        ToolTipService.SetInitialShowDelay(host, 120);
        ToolTipService.SetShowDuration(host, 60000);
        AutomationProperties2.SetName(host, text);
        return host;
    }

    public static Spinner Spin(double size = 14) => new(size) { VerticalAlignment = VerticalAlignment.Center };

    // ---------- 表单 ----------

    public static ComboBox Combo(IEnumerable<(string Value, string Label)> items, string selected, Action<string>? changed = null, double minWidth = 120)
    {
        var c = new ComboBox { MinWidth = minWidth };
        foreach (var (v, l) in items)
        {
            var item = new ComboBoxItem { Content = l, Tag = v };
            c.Items.Add(item);
            if (v == selected) c.SelectedItem = item;
        }
        if (c.SelectedItem == null && c.Items.Count > 0 && selected.Length > 0)
        {
            // 当前值不在选项里（服务端更新了选项）：照样显示出来
            var extra = new ComboBoxItem { Content = selected, Tag = selected };
            c.Items.Insert(0, extra);
            c.SelectedItem = extra;
        }
        if (changed != null) c.SelectionChanged += (_, _) => changed(ComboValue(c));
        return c;
    }

    public static string ComboValue(ComboBox c) => (c.SelectedItem as ComboBoxItem)?.Tag as string ?? (c.IsEditable ? c.Text : "");

    public static CheckBox Check(string label, bool value, Action<bool>? changed = null)
    {
        var c = new CheckBox { Content = label.Length > 0 ? label : null, IsChecked = value, VerticalAlignment = VerticalAlignment.Center };
        if (changed != null)
        {
            c.Checked += (_, _) => changed(true);
            c.Unchecked += (_, _) => changed(false);
        }
        return c;
    }

    /// <summary>表单一行：左边标签（可带说明气泡），右边控件</summary>
    public static Grid FormRow(string label, UIElement control, string? info = null, double labelWidth = 128, bool top = false)
    {
        var g = new Grid { Margin = new Thickness(0, 0, 0, 10) };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(labelWidth) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var l = Row(4, Text(label, 12, TK.Text2), info == null ? null : Info(info));
        l.VerticalAlignment = top ? VerticalAlignment.Top : VerticalAlignment.Center;
        if (top) l.Margin = new Thickness(0, 5, 0, 0);
        g.Children.Add(l);
        Region.Detach(control);
        Grid.SetColumn(control, 1);
        g.Children.Add(control);
        return g;
    }

    /// <summary>设置页的一块：标题 + 内容</summary>
    public static FrameworkElement Section(string title, params UIElement?[] content)
    {
        var col = Col(8, new UIElement?[] { Semi(title, 13) }.Concat(content).ToArray());
        col.Margin = new Thickness(0, 0, 0, 22);
        return col;
    }

    // ---------- 菜单 ----------

    public static ContextMenu Menu(IEnumerable<MenuSpec?> items)
    {
        var m = new ContextMenu();
        Fill(m.Items, items);
        return m;
    }

    public static void Fill(ItemCollection target, IEnumerable<MenuSpec?> items)
    {
        var list = items.Where(x => x != null).Cast<MenuSpec>().ToList();
        // 去掉开头、结尾与连续的分隔线
        var cleaned = new List<MenuSpec>();
        foreach (var x in list)
        {
            if (x.Separator && (cleaned.Count == 0 || cleaned[cleaned.Count - 1].Separator)) continue;
            cleaned.Add(x);
        }
        while (cleaned.Count > 0 && cleaned[cleaned.Count - 1].Separator) cleaned.RemoveAt(cleaned.Count - 1);
        foreach (var x in cleaned) target.Add(MenuItemOf(x));
    }

    public static object MenuItemOf(MenuSpec x)
    {
        if (x.Separator) return new Separator();
        var mi = new MenuItem
        {
            Header = x.Text, IsEnabled = x.Enabled && !x.Heading, IsChecked = x.Checked, InputGestureText = x.Gesture ?? "",
        };
        if (x.Heading)
        {
            mi.Header = new TextBlock { Text = x.Text, FontSize = 11, FontWeight = FontWeights.SemiBold };
            mi.Opacity = 1;
            mi.IsHitTestVisible = false;
            mi.IsEnabled = true;
            mi.SetResourceReference(MenuItem.ForegroundProperty, TK.Text3);
        }
        if (x.Icon != null) mi.Icon = Icon(x.Icon, 14, x.Danger ? TK.Danger : TK.Text2);
        if (x.Danger) mi.SetResourceReference(MenuItem.ForegroundProperty, TK.Danger);
        if (x.Sub != null) Fill(mi.Items, x.Sub);
        else if (x.Run != null && !x.Heading)
        {
            var run = x.Run;
            mi.Click += (_, e) =>
            {
                e.Handled = true;
                // 菜单关闭后再执行（执行的动作可能弹对话框）
                Ui.Post(run);
            };
        }
        return mi;
    }

    /// <summary>在元素下方弹出菜单（下拉按钮用）</summary>
    public static void ShowMenuBelow(FrameworkElement anchor, IEnumerable<MenuSpec?> items)
    {
        var m = Menu(items);
        m.PlacementTarget = anchor;
        m.Placement = PlacementMode.Bottom;
        m.IsOpen = true;
    }
}
