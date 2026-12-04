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
        // 底部错误与按钮同一行：按钮一般不超过 200 宽，错误文字占其余部分（太窄会挤成很多行）
        ErrorText.MaxWidth = Math.Max(200, width - 200);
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

/// <summary>应用图标：优先用程序目录里的 Resources\Lemi.ico，没有时运行时绘制同一个图形</summary>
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

    /// <summary>应用图标（炭墨圆角底上一只柠檬黄水桶）；绘制代码与 Resources\Lemi.ico 都由 scripts/brand/gen-brand.py 按主图标 scripts/brand/icon.svg 生成</summary>
    public static System.Windows.Media.Imaging.BitmapSource Render(int px)
    {
        var dv = new DrawingVisual();
        using (var dc = dv.RenderOpen())
        {
            var s = px / 64.0;
            dc.PushTransform(new ScaleTransform(s, s));
            // brand:begin（scripts/brand/gen-brand.py 按主图标生成，不要手改）
            dc.DrawRoundedRectangle(new SolidColorBrush(Colors2.Parse("#1F2328")), null, new Rect(0, 0, 64, 64), 14.38, 14.38);
            dc.DrawGeometry(null, new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 2.902) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round, LineJoin = PenLineJoin.Round }, Geometry.Parse("M16.56 21.94 L17.06 20.65 L17.73 19.40 L18.56 18.22 L19.55 17.12 L20.68 16.10 L21.93 15.19 L23.31 14.39 L24.78 13.71 L26.33 13.16 L27.95 12.75 L29.61 12.47 L31.31 12.34 L33.01 12.35 L34.69 12.51 L36.35 12.81 L37.96 13.25"));
            dc.DrawGeometry(null, new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 2.902) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round, LineJoin = PenLineJoin.Round }, Geometry.Parse("M41.35 14.75 L42.39 15.40 L43.40 16.16 L44.36 17.03 L45.19 17.92 L45.92 18.86 L46.53 19.85 L47.02 20.83 L47.44 21.94"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#1F2328")), null, Geometry.Parse("M47.91 21.25 L48.50 21.30 L49.07 21.43 L49.62 21.66 L50.12 21.97 L50.57 22.35 L50.95 22.80 L51.26 23.30 L51.49 23.85 L51.63 24.42 L51.67 25.01 L51.63 26.14 L51.49 26.71 L51.26 27.26 L50.95 27.76 L50.57 28.21 L50.12 28.59 L49.62 28.90 L49.07 29.13 L48.50 29.27 L47.91 29.31 L16.09 29.31 L15.50 29.27 L14.93 29.13 L14.38 28.90 L13.88 28.59 L13.43 28.21 L13.05 27.76 L12.74 27.26 L12.51 26.71 L12.37 26.14 L12.33 25.55 L12.37 24.42 L12.51 23.85 L12.74 23.30 L13.05 22.80 L13.43 22.35 L13.88 21.97 L14.38 21.66 L14.93 21.43 L15.50 21.30 L16.09 21.25 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), null, Geometry.Parse("M47.91 23.40 L48.41 23.48 L48.64 23.58 L49.05 23.87 L49.35 24.28 L49.44 24.51 L49.52 25.01 L49.50 25.80 L49.44 26.05 L49.21 26.50 L49.05 26.69 L48.64 26.99 L48.41 27.08 L47.91 27.16 L16.09 27.16 L15.59 27.08 L15.36 26.99 L14.95 26.69 L14.65 26.28 L14.56 26.05 L14.48 25.55 L14.50 24.76 L14.56 24.51 L14.79 24.06 L14.95 23.87 L15.36 23.58 L15.59 23.48 L16.09 23.40 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.075) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M16.41 29.31 L47.59 29.31 L44.30 49.36 L44.08 50.02 L43.76 50.55 L43.56 50.76 L43.07 51.09 L42.48 51.28 L41.78 51.35 L22.22 51.35 L21.52 51.28 L21.21 51.20 L20.67 50.94 L20.44 50.76 L20.07 50.30 L19.70 49.36 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#1F2328")), null, Geometry.Parse("M41.89 39.63 L41.87 40.28 L41.70 41.56 L41.55 42.19 L41.14 43.42 L40.87 44.01 L40.22 45.13 L39.85 45.65 L38.99 46.63 L38.52 47.07 L37.49 47.86 L36.94 48.20 L35.78 48.77 L35.18 49.00 L33.93 49.33 L33.29 49.44 L32.00 49.52 L31.35 49.50 L30.07 49.33 L29.44 49.19 L28.22 48.77 L27.63 48.50 L26.51 47.86 L25.48 47.07 L25.01 46.63 L24.15 45.65 L23.78 45.13 L23.44 44.58 L22.86 43.42 L22.63 42.81 L22.30 41.56 L22.19 40.92 L22.11 39.63 L22.13 38.99 L22.30 37.70 L22.45 37.07 L22.86 35.85 L23.13 35.26 L23.78 34.14 L24.15 33.61 L25.01 32.64 L25.48 32.20 L26.51 31.41 L27.05 31.07 L28.22 30.50 L28.82 30.27 L30.07 29.93 L30.71 29.83 L32.00 29.74 L32.65 29.76 L33.93 29.93 L34.56 30.08 L35.78 30.50 L36.37 30.76 L37.49 31.41 L38.02 31.79 L38.99 32.64 L39.44 33.11 L40.22 34.14 L40.56 34.69 L41.14 35.85 L41.37 36.45 L41.70 37.70 L41.81 38.34 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M33.31 37.36 L33.31 32.33 L34.51 32.65 L35.78 33.25 L36.73 33.92 L37.67 34.85 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#5AD94C")), new Pen(new SolidColorBrush(Colors2.Parse("#5AD94C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M39.42 39.63 L39.29 41.02 L38.98 42.15 L34.62 39.63 L38.98 37.12 L39.29 38.24 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M37.67 44.42 L36.73 45.35 L35.78 46.02 L34.51 46.61 L33.31 46.93 L33.31 41.90 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M30.69 46.93 L29.49 46.61 L28.22 46.02 L27.27 45.35 L26.33 44.42 L30.69 41.90 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M25.02 42.15 L24.71 41.02 L24.58 39.63 L24.71 38.24 L25.02 37.12 L29.38 39.63 Z"));
            dc.DrawGeometry(new SolidColorBrush(Colors2.Parse("#FFE73C")), new Pen(new SolidColorBrush(Colors2.Parse("#FFE73C")), 1.290) { StartLineCap = PenLineCap.Flat, EndLineCap = PenLineCap.Flat, LineJoin = PenLineJoin.Round }, Geometry.Parse("M30.69 37.36 L26.33 34.85 L27.27 33.92 L28.22 33.25 L29.49 32.65 L30.69 32.33 Z"));
            // brand:end
            dc.Pop();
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

    /// <summary>
    /// 危险操作：输入对象名确认（drop / truncate / flush 等，drivers.md §3）。prompt 是输入框上方的提示，
    /// 不给时是「输入表名…」（键、集合、索引、库等用 explorer.actTypeName）
    /// </summary>
    public static bool TypeToConfirm(string title, string message, string name, string ok, string? prompt = null)
    {
        if (Dialog.Suppress) return false;
        var d = new Dialog(title, 460);
        var field = new Field("", name, mono: true);
        var result = false;
        Btn? go = null;
        void Update() { if (go != null) go.IsEnabled = field.Text == name; }
        field.Changed += _ => Update();
        field.Submitted += () => { if (field.Text == name) { result = true; d.Accept(); } };
        d.SetBody(K.Col(10, K.Text(message, 12.5, TK.Text2, wrap: true), K.Text(prompt ?? L.T("dataio.typeToConfirm", "name", name), 12, TK.Text), field));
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
