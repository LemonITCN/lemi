using System.Runtime.InteropServices;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Interop;
using System.Windows.Media;
using System.Windows.Shell;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 对话框：独立的模态窗口（属主为主窗口、不进任务栏），自绘标题栏与主题一致；标题、内容区、底部按钮区。
/// 内容在构造时就建好（Root），自测可以不显示窗口直接把 Root 离屏渲染。
/// </summary>
internal class Dialog : Window
{
    public static Window? DefaultOwner;
    /// <summary>自测时为 true：任何对话框都不显示（Confirm 返回 false）</summary>
    public static bool Suppress;

    public readonly Grid Root = new();
    public readonly Border Body = new();
    public readonly Flex Footer = new() { Horizontal = true, Spacing = 8 };
    public readonly TextBlock ErrorText;
    private readonly TextBlock titleText;
    private readonly Border footerHost;

    public Dialog(string title, double width, double? height = null, bool resizable = false)
    {
        Title = title;
        Width = width;
        if (height is { } h) Height = h;
        else SizeToContent = SizeToContent.Height;
        MinWidth = Math.Min(width, 320);
        MinHeight = 140;
        ShowInTaskbar = false;
        ResizeMode = resizable ? ResizeMode.CanResize : ResizeMode.NoResize;
        WindowStartupLocation = WindowStartupLocation.CenterOwner;
        UseLayoutRounding = true;
        SetResourceReference(BackgroundProperty, TK.Bg);
        SetResourceReference(ForegroundProperty, TK.Text);
        SetResourceReference(FontFamilyProperty, TK.UiFont);
        FontSize = 12;
        TextOptions.SetTextFormattingMode(this, TextFormattingMode.Display);
        if (DefaultOwner is { IsLoaded: true } o && o != this) Owner = o;
        if (AppIcon.Image is { } icon) Icon = icon;
        WindowChrome.SetWindowChrome(this, new WindowChrome
        {
            CaptionHeight = 38,
            ResizeBorderThickness = resizable ? new Thickness(6) : new Thickness(0),
            GlassFrameThickness = new Thickness(0, 0, 0, 1),
            CornerRadius = new CornerRadius(0),
            UseAeroCaptionButtons = false,
        });

        titleText = K.Text(title, 12.5, TK.Text, FontWeights.SemiBold);
        var close = K.IconButton("close", L.T("common.close"), () => Cancel(), 14, 30);
        var bar = K.Row(8, K.Grow(titleText), close);
        bar.Height = 38;
        bar.Margin = new Thickness(16, 0, 6, 0);

        Body.Padding = new Thickness(18, 4, 18, 16);
        ErrorText = K.Error("");
        ErrorText.Visibility = Visibility.Collapsed;
        ErrorText.MaxWidth = Math.Max(160, width - 320);
        footerHost = K.Box(K.Row(8, K.Grow(ErrorText), Footer), TK.BgAlt, 0, TK.Border, new Thickness(18, 10, 18, 10), new Thickness(0, 1, 0, 0));

        Root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        Root.RowDefinitions.Add(new RowDefinition { Height = height == null ? GridLength.Auto : new GridLength(1, GridUnitType.Star) });
        Root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        Root.Children.Add(bar);
        Grid.SetRow(Body, 1);
        Root.Children.Add(Body);
        Grid.SetRow(footerHost, 2);
        Root.Children.Add(footerHost);
        Root.SetResourceReference(Grid.BackgroundProperty, TK.Bg);
        Root.LayoutTransform = new ScaleTransform(Theme.Zoom, Theme.Zoom);
        Content = new Border { Child = Root, BorderThickness = new Thickness(1), SnapsToDevicePixels = true };
        ((Border)Content).SetResourceReference(Border.BorderBrushProperty, TK.BorderStrong);
        PreviewKeyDown += (_, e) =>
        {
            if (e.Key == Key.Escape && !e.Handled)
            {
                e.Handled = true;
                Cancel();
            }
        };
        SourceInitialized += (_, _) => Theme.ApplyWindowFrame(this);
    }

    public string Heading
    {
        get => titleText.Text;
        set { titleText.Text = value; Title = value; }
    }

    public void SetBody(UIElement content, bool scroll = false)
    {
        Region.Detach(content);
        Body.Child = scroll ? K.Scroll(content) : content;
    }

    public void HideFooter() => footerHost.Visibility = Visibility.Collapsed;

    public Btn AddButton(string text, Action click, BtnKind kind = BtnKind.Secondary, string? icon = null)
    {
        var b = K.Button(text, click, icon, kind);
        Footer.Children.Add(b);
        return b;
    }

    public void ClearError() => ShowError((string?)null);

    public void ShowError(string? message)
    {
        ErrorText.Text = message ?? "";
        ErrorText.Visibility = string.IsNullOrEmpty(message) ? Visibility.Collapsed : Visibility.Visible;
    }

    public void ShowError(Exception e) => ShowError(Errors.Text(e));

    /// <summary>关闭并返回 false（Esc、右上角关闭）</summary>
    public virtual void Cancel()
    {
        if (!CanCancel()) return;
        try { DialogResult = false; }
        catch (InvalidOperationException) { Close(); }
    }

    /// <summary>运行中的操作可以拒绝关闭</summary>
    protected virtual bool CanCancel() => true;

    public void Accept()
    {
        try { DialogResult = true; }
        catch (InvalidOperationException) { Close(); }
    }

    /// <summary>自测：对话框不显示，改交给这里离屏渲染</summary>
    public static Action<Dialog>? Suppressed;

    public bool ShowModal()
    {
        if (Suppress)
        {
            Suppressed?.Invoke(this);
            return false;
        }
        try { return ShowDialog() == true; }
        catch (Exception e)
        {
            Log.Error("对话框出错：" + e);
            return false;
        }
    }
}

/// <summary>运行时绘制的窗口图标（应用图标资源生成之前也有图标可用）</summary>
internal static class AppIcon
{
    private static ImageSource? image;

    public static ImageSource? Image
    {
        get
        {
            if (image != null) return image;
            try
            {
                var ico = IOPath.Combine(AppInfo.BaseDir, "Resources", "Lemi.ico");
                if (System.IO.File.Exists(ico))
                {
                    image = System.Windows.Media.Imaging.BitmapFrame.Create(new Uri(ico, UriKind.Absolute));
                    return image;
                }
                image = Render(64);
            }
            catch { }
            return image;
        }
    }

    /// <summary>柠檬黄绿圆角方块 + 数据库图标</summary>
    public static System.Windows.Media.Imaging.BitmapSource Render(int px)
    {
        var dv = new DrawingVisual();
        using (var dc = dv.RenderOpen())
        {
            var r = new Rect(0, 0, px, px);
            var g = new LinearGradientBrush(Colors2.Parse("#c6e04a"), Colors2.Parse("#86a91a"), 90);
            dc.DrawRoundedRectangle(g, null, r, px * 0.22, px * 0.22);
            var inner = new Rect(px * 0.2, px * 0.2, px * 0.6, px * 0.6);
            if (IconSet.Has("database")) IconSet.Draw(dc, "database", inner, Brushes.White, 2.2);
            else
            {
                var pen = new Pen(Brushes.White, px * 0.07) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round };
                dc.DrawEllipse(null, pen, new Point(px / 2.0, px * 0.34), px * 0.22, px * 0.08);
                dc.DrawLine(pen, new Point(px * 0.28, px * 0.34), new Point(px * 0.28, px * 0.68));
                dc.DrawLine(pen, new Point(px * 0.72, px * 0.34), new Point(px * 0.72, px * 0.68));
                dc.DrawEllipse(null, pen, new Point(px / 2.0, px * 0.68), px * 0.22, px * 0.08);
            }
        }
        var bmp = new System.Windows.Media.Imaging.RenderTargetBitmap(px, px, 96, 96, PixelFormats.Pbgra32);
        bmp.Render(dv);
        bmp.Freeze();
        return bmp;
    }

    /// <summary>托盘图标（System.Drawing.Icon）</summary>
    public static System.Drawing.Icon TrayIcon()
    {
        try
        {
            var ico = IOPath.Combine(AppInfo.BaseDir, "Resources", "Lemi.ico");
            if (System.IO.File.Exists(ico)) return new System.Drawing.Icon(ico, 16, 16);
            var src = Render(32);
            var enc = new System.Windows.Media.Imaging.PngBitmapEncoder();
            enc.Frames.Add(System.Windows.Media.Imaging.BitmapFrame.Create(src));
            using var ms = new System.IO.MemoryStream();
            enc.Save(ms);
            ms.Position = 0;
            using var bmp = new System.Drawing.Bitmap(ms);
            var h = bmp.GetHicon();
            var icon = (System.Drawing.Icon)System.Drawing.Icon.FromHandle(h).Clone();
            DestroyIcon(h);
            return icon;
        }
        catch { return System.Drawing.SystemIcons.Application; }
    }

    [DllImport("user32.dll")]
    private static extern bool DestroyIcon(IntPtr handle);
}

/// <summary>错误文本：核心错误码有对应文案时用文案（errors.&lt;code&gt;），否则用服务端给的说明</summary>
internal static class Errors
{
    public static string Text(Exception e)
    {
        if (e is AggregateException ae && ae.InnerException != null) e = ae.InnerException;
        if (e is CoreError ce)
        {
            var key = "errors." + ce.Code;
            if (!L.IsZh && L.Has(key)) return L.T(key);
            if (!string.IsNullOrEmpty(ce.Message) && ce.Message != ce.Code) return ce.Message;
            return L.Has(key) ? L.T(key) : ce.Code;
        }
        if (e is TimeoutException) return L.T("errors.timeout");
        return e.Message;
    }

    public static string Code(Exception e) => (e as CoreError)?.Code ?? (e.InnerException as CoreError)?.Code ?? "";
}

/// <summary>常用对话框</summary>
internal static class Dialogs
{
    public static bool Confirm(string title, string message, string? ok = null, bool danger = false, string? cancel = null)
    {
        if (Dialog.Suppress) return false;
        var d = new Dialog(title, 440);
        var result = false;
        d.SetBody(K.Text(message, 12.5, TK.Text2, wrap: true));
        d.AddButton(cancel ?? L.T("common.cancel"), d.Cancel);
        d.AddButton(ok ?? L.T("common.ok"), () => { result = true; d.Accept(); }, danger ? BtnKind.Danger : BtnKind.Primary);
        d.ShowModal();
        return result;
    }

    /// <summary>危险操作：输入对象名确认（drop / truncate / flush 等，drivers.md §3）</summary>
    public static bool TypeToConfirm(string title, string message, string name, string ok)
    {
        if (Dialog.Suppress) return false;
        var d = new Dialog(title, 460);
        var field = new Field("", name, mono: true);
        var result = false;
        Btn? go = null;
        void Update() { if (go != null) go.IsEnabled = field.Text == name; }
        field.Changed += _ => Update();
        field.Submitted += () => { if (field.Text == name) { result = true; d.Accept(); } };
        d.SetBody(K.Col(10, K.Text(message, 12.5, TK.Text2, wrap: true), K.Text(L.T("dataio.typeToConfirm", "name", name), 12, TK.Text), field));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        go = d.AddButton(ok, () => { result = true; d.Accept(); }, BtnKind.Danger);
        Update();
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
        return result;
    }

    public static string? Prompt(string title, string label, string initial = "", string? ok = null, string placeholder = "")
    {
        if (Dialog.Suppress) return null;
        var d = new Dialog(title, 420);
        var field = new Field(initial, placeholder);
        string? result = null;
        void Ok()
        {
            if (field.Text.Trim().Length == 0) return;
            result = field.Text.Trim();
            d.Accept();
        }
        field.Submitted += Ok;
        d.SetBody(K.Col(8, label.Length > 0 ? K.Text(label, 12, TK.Text2) : null, field));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(ok ?? L.T("common.ok"), Ok, BtnKind.Primary);
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
        return result;
    }

    public static void Error(string title, string message)
    {
        if (Dialog.Suppress) return;
        var d = new Dialog(title, 520);
        var text = K.Selectable(message, 12, TK.Text2, mono: message.Contains('\n'));
        text.MaxHeight = 360;
        d.SetBody(text);
        d.AddButton(L.T("common.copy"), () => Clipboard2.SetText(message));
        d.AddButton(L.T("common.ok"), d.Accept, BtnKind.Primary);
        d.ShowModal();
    }

    /// <summary>需要 10 分钟内验证过身份的操作（spec §5.1 re-auth）：遇到 reauth_required 时验证后重试一次</summary>
    public static async Task<T> WithReauth<T>(string server, Func<Task<T>> fn)
    {
        try { return await fn(); }
        catch (CoreError e) when (e.Code == "reauth_required")
        {
            if (!await Reauth(server)) throw;
            return await fn();
        }
    }

    public static async Task<bool> Reauth(string server)
    {
        if (Dialog.Suppress) return false;
        var d = new Dialog(L.T("auth.reauthTitle"), 400);
        var useCode = AppState.Server(server)?.TotpEnabled ?? false;
        var pwd = new PasswordField(L.T("auth.password"));
        var code = new Field("", L.T("auth.code"), mono: true);
        var ok = false;
        Btn? toggle = null;
        void Render()
        {
            pwd.Visibility = useCode ? Visibility.Collapsed : Visibility.Visible;
            code.Visibility = useCode ? Visibility.Visible : Visibility.Collapsed;
            if (toggle?.Child is TextBlock t) t.Text = useCode ? L.T("auth.usePassword") : L.T("auth.useCode");
        }
        async void Submit()
        {
            d.ClearError();
            try
            {
                await Core.Post(server, "/me/reauth", useCode ? Json.O("code", code.Text.Trim()) : Json.O("password", pwd.Password));
                ok = true;
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
        }
        pwd.Submitted += Submit;
        code.Submitted += Submit;
        toggle = K.Link(useCode ? L.T("auth.usePassword") : L.T("auth.useCode"), () => { useCode = !useCode; Render(); });
        d.SetBody(K.Col(10, K.Text(L.T("auth.reauthHint"), 12.5, TK.Text2, wrap: true), pwd, code, AppState.Server(server)?.TotpEnabled == true ? toggle : null));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(L.T("auth.verify"), Submit, BtnKind.Primary);
        Render();
        d.Loaded += (_, _) => { if (useCode) code.FocusInput(); else pwd.FocusInput(); };
        d.ShowModal();
        await Task.Yield();
        return ok;
    }
}

/// <summary>剪贴板（失败时重试几次：别的程序可能正占着剪贴板）</summary>
internal static class Clipboard2
{
    public static bool SetText(string text)
    {
        for (var i = 0; i < 5; i++)
        {
            try
            {
                Clipboard.SetDataObject(new DataObject(DataFormats.UnicodeText, text), true);
                return true;
            }
            catch (COMException) { Thread.Sleep(30); }
            catch (Exception e)
            {
                Log.Error("写剪贴板失败：" + e.Message);
                return false;
            }
        }
        return false;
    }

    public static string? GetText()
    {
        for (var i = 0; i < 5; i++)
        {
            try { return Clipboard.ContainsText() ? Clipboard.GetText() : null; }
            catch (COMException) { Thread.Sleep(30); }
            catch { return null; }
        }
        return null;
    }
}

/// <summary>窗口右下角的轻提示（网络错误等就地显示，不弹一连串对话框）</summary>
internal static class Toast
{
    public static Panel? Host;

    public static void Success(string text) => Show(text, "success");
    public static void Info(string text) => Show(text, "info");
    public static void Error(string text) => Show(text, "error");
    public static void Error(Exception e) => Show(Errors.Text(e), "error");

    public static void Show(string text, string kind)
    {
        if (kind == "error") Log.Error("提示：" + text);
        if (Host == null)
        {
            if (kind != "error") Log.Info("提示：" + text);
            return;
        }
        var color = kind switch { "error" => TK.Danger, "success" => TK.Success, _ => TK.Accent };
        var icon = kind switch { "error" => "error", "success" => "success", _ => "info" };
        Border? card = null;
        var close = K.IconButton("close", L.T("common.close"), () => Remove(card!), 12, 22);
        var msg = K.Text(text, 12, TK.Text, wrap: true);
        msg.MaxWidth = 380;
        card = K.Box(K.Row(8, K.Top(K.Margin(K.Icon(icon, 15, color), 0, 1, 0, 0)), K.Grow(msg), K.Top(close)), TK.Elevated, 7, TK.Border, new Thickness(12, 9, 6, 9));
        card.Margin = new Thickness(0, 6, 0, 0);
        card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 14, ShadowDepth = 3, Direction = 270, Opacity = 0.2, Color = Colors.Black };
        card.HorizontalAlignment = HorizontalAlignment.Right;
        Host.Children.Add(card);
        while (Host.Children.Count > 4) Host.Children.RemoveAt(0);
        Ui.After(kind == "error" ? 9000 : 4000, () => Remove(card));
    }

    private static void Remove(Border card)
    {
        if (Host != null && Host.Children.Contains(card)) Host.Children.Remove(card);
    }
}
