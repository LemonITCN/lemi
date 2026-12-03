using System.Runtime.InteropServices;
using System.Windows;
using System.Windows.Interop;
using System.Windows.Media;
using Microsoft.Win32;

namespace Lemi;

/// <summary>
/// 配色（docs/desktop.md §8.3）：状态色一律取核心 core.palette；窗口外壳需要的几档底色、悬停色由 bg / text 混合得出。
/// 普通控件用 SetResourceReference 绑定资源键（换主题时只换资源里的画刷，界面不重建）；自绘控件读这里的颜色并订阅 Changed。
/// </summary>
internal static class Theme
{
    /// <summary>资源键（控件模板与代码共用）</summary>
    public static class K
    {
        public const string Bg = "lm.bg", BgAlt = "lm.bgAlt", Chrome = "lm.chrome", Elevated = "lm.elevated", Input = "lm.input",
            Text = "lm.text", Text2 = "lm.text2", Text3 = "lm.text3", Border = "lm.border", BorderStrong = "lm.borderStrong",
            Hover = "lm.hover", Pressed = "lm.pressed", Selection = "lm.selection", SelectionText = "lm.selectionText",
            Accent = "lm.accent", AccentText = "lm.accentText", AccentSoft = "lm.accentSoft", Focus = "lm.focus",
            Danger = "lm.danger", DangerSoft = "lm.dangerSoft", Warning = "lm.warning", WarningSoft = "lm.warningSoft", Success = "lm.success", SuccessSoft = "lm.successSoft", Info = "lm.info",
            Prod = "lm.prod", CodeBg = "lm.codeBg", Scrim = "lm.scrim", ScrollThumb = "lm.scrollThumb", ScrollThumbHover = "lm.scrollThumbHover",
            UiFont = "lm.uiFont", MonoFont = "lm.monoFont", ZoomTransform = "lm.zoom";
    }

    public static readonly Observable Changed = new();
    public static bool Dark;
    /// <summary>主题设置：system / light / dark</summary>
    public static string Mode = "system";

    public static Color Accent, AccentText, AccentSoft, Danger, DangerSoft, Warning, WarningSoft, Success, Info, Text, Text2, Text3, Border, BorderStrong,
        Bg, BgAlt, Chrome, Elevated, Input, Hover, Pressed, Selection, GridModified, GridInserted, GridDeleted, GridNull, GridLine, GridHeader,
        ProdBorder, EnvTest, EnvDev, CodeBg;

    public static Color[] ChartSeries = Array.Empty<Color>();
    /// <summary>监控曲线与健康检查延迟曲线的两色（§8.3 chart.monitor）</summary>
    public static Color[] ChartMonitor = Array.Empty<Color>();
    public static Color SuccessSoft;

    /// <summary>颜色写成 #rrggbb / #rrggbbaa（组装图表 option 的 color 时用）</summary>
    public static string Hex(Color c) => c.A == 255 ? $"#{c.R:x2}{c.G:x2}{c.B:x2}" : $"#{c.R:x2}{c.G:x2}{c.B:x2}{c.A:x2}";
    private static readonly Dictionary<string, Color> Raw = new(StringComparer.Ordinal);

    public static readonly FontFamily UiFont = new("Segoe UI, Microsoft YaHei UI, Microsoft YaHei, SimSun");
    public static readonly FontFamily MonoFont = new("Cascadia Mono, Consolas, Microsoft YaHei UI, Microsoft YaHei, SimSun");
    /// <summary>界面基准字号（逻辑像素，Windows 9pt）</summary>
    public const double UiSize = 12;
    public static double Zoom = 1;

    public static bool SystemIsDark()
    {
        try
        {
            using var k = Registry.CurrentUser.OpenSubKey(@"Software\Microsoft\Windows\CurrentVersion\Themes\Personalize");
            if (k?.GetValue("AppsUseLightTheme") is int v) return v == 0;
        }
        catch { }
        return false;
    }

    public static bool EffectiveDark(string mode) => mode switch { "dark" => true, "light" => false, _ => SystemIsDark() };

    public static string ThemeName => Dark ? "dark" : "light";

    /// <summary>核心颜色表 → 界面颜色</summary>
    public static void Apply(JObj? palette, bool dark)
    {
        Dark = dark;
        Raw.Clear();
        if (palette != null) Flatten(palette, "");
        Color P(string key, string light, string darkHex) => Raw.TryGetValue(key, out var c) ? c : Colors2.Parse(dark ? darkHex : light);

        Accent = P("accent", "#8fb31f", "#b7d433");
        Danger = P("danger", "#d44c47", "#e66a64");
        Warning = P("warning", "#c27c0e", "#e0a53a");
        Success = P("success", "#2f8a5b", "#4fb37f");
        Info = P("info", "#2f6fde", "#5e9bf0");
        Text = P("text", "#2b2b2a", "#e6e6e3");
        Text2 = P("text_secondary", "#64635f", "#a3a29e");
        Bg = P("bg", "#ffffff", "#1e1e1e");
        BgAlt = P("bg_alt", "#f6f6f4", "#252526");
        Border = P("border", "#e3e2de", "#3a3a3a");
        Selection = P("selection", "#d7e6b0", "#4a5a22");
        GridModified = P("grid_modified", "#fff3c4", "#5a4b16");
        GridInserted = P("grid_inserted", "#ddf3e2", "#1f4a2e");
        GridDeleted = P("grid_deleted", "#fbe0df", "#5a2524");
        GridNull = P("grid_null", "#a3a29e", "#6f6e6a");
        ProdBorder = P("prod_border", "#d44c47", "#e66a64");
        EnvTest = P("env_test", "#c27c0e", "#e0a53a");
        EnvDev = P("env_dev", "#2f8a5b", "#4fb37f");

        // 颜色表里的边框、悬停色是叠在底色上的半透明色；派生色先叠成不透明再算
        var border = Colors2.Over(Border, Bg);
        Text3 = Raw.TryGetValue("text_tertiary", out var t3) ? t3 : Colors2.Mix(Text2, Bg, 0.35);
        BorderStrong = Raw.TryGetValue("border_strong", out var bs) ? bs : Colors2.Mix(border, Text, 0.18);
        Chrome = dark ? Colors2.Mix(BgAlt, Colors.Black, 0.18) : Colors2.Mix(BgAlt, Text, 0.025);
        Elevated = dark ? Colors2.Mix(Bg, Text, 0.07) : Bg;
        Input = dark ? Colors2.Mix(Bg, Text, 0.045) : Bg;
        Hover = Raw.TryGetValue("bg_hover", out var hv) ? hv : Colors2.WithAlpha(Text, dark ? 0.07 : 0.055);
        Pressed = Colors2.WithAlpha(Text, dark ? 0.12 : 0.1);
        AccentText = Colors2.Luma(Accent) > 0.6 ? Color.FromRgb(0x1d, 0x22, 0x0a) : Colors.White;
        AccentSoft = Colors2.WithAlpha(Accent, dark ? 0.2 : 0.16);
        // 状态浅底色：颜色表给了就用（§8.3 success_soft / danger_soft / warning_soft），否则按状态色派生
        DangerSoft = Raw.TryGetValue("danger_soft", out var ds) ? ds : Colors2.WithAlpha(Danger, dark ? 0.16 : 0.1);
        WarningSoft = Raw.TryGetValue("warning_soft", out var ws) ? ws : Colors2.WithAlpha(Warning, dark ? 0.16 : 0.12);
        SuccessSoft = Raw.TryGetValue("success_soft", out var ss) ? ss : Colors2.WithAlpha(Success, dark ? 0.14 : 0.12);
        GridLine = Colors2.Mix(border, Bg, dark ? 0.25 : 0.35);
        GridHeader = BgAlt;
        CodeBg = Colors2.WithAlpha(Text2, dark ? 0.16 : 0.09);

        var series = new List<Color>();
        if (palette?["chart.series"] is JArr arr) series.AddRange(arr.Select(x => Colors2.Parse(Json.AsString(x))));
        else if (palette?.Obj("chart")?.Arr("series") is { } arr2) series.AddRange(arr2.Select(x => Colors2.Parse(Json.AsString(x))));
        if (series.Count == 0) series.AddRange(new[] { "#5470c6", "#91cc75", "#fac858", "#ee6666", "#73c0de", "#3ba272", "#fc8452", "#9a60b4", "#ea7ccc" }.Select(x => Colors2.Parse(x)));
        ChartSeries = series.ToArray();
        // 监控曲线与健康检查延迟曲线的主色、次色（chart.monitor，两色数组），组装这两类图表时放进 option 的 color
        var monitor = new List<Color>();
        if (palette?["chart.monitor"] is JArr mon) monitor.AddRange(mon.Select(x => Colors2.Parse(Json.AsString(x))));
        if (monitor.Count < 2) monitor = new List<Color> { Colors2.Parse(dark ? "#3987e5" : "#2a78d6"), Colors2.Parse(dark ? "#d95926" : "#eb6834") };
        ChartMonitor = monitor.ToArray();
        PenCache.Clear();
        UpdateResources();
        Changed.Notify();
    }

    private static void Flatten(JObj o, string prefix)
    {
        foreach (var kv in o)
        {
            var k = prefix + kv.Key;
            switch (kv.Value)
            {
                case string s: Raw[k] = Colors2.Parse(s); break;
                case JObj child: Flatten(child, k + "."); break;
            }
        }
    }

    /// <summary>语法着色（lang.tokens 的类型）</summary>
    public static Color Syntax(string type)
    {
        if (Raw.TryGetValue("syntax." + type, out var c)) return c;
        return type switch
        {
            "keyword" or "command" => Dark ? Colors2.Parse("#c586c0") : Colors2.Parse("#a626a4"),
            "function" => Dark ? Colors2.Parse("#dcdcaa") : Colors2.Parse("#795e26"),
            "type" => Dark ? Colors2.Parse("#4ec9b0") : Colors2.Parse("#267f99"),
            "string" => Dark ? Colors2.Parse("#ce9178") : Colors2.Parse("#a31515"),
            "number" => Dark ? Colors2.Parse("#b5cea8") : Colors2.Parse("#098658"),
            "comment" => Dark ? Colors2.Parse("#6a9955") : Colors2.Parse("#8a8a85"),
            "quoted_ident" or "field" => Dark ? Colors2.Parse("#9cdcfe") : Colors2.Parse("#001080"),
            "variable" => Dark ? Colors2.Parse("#4fc1ff") : Colors2.Parse("#0070c1"),
            "error" => Danger,
            _ => Text,
        };
    }

    public static Color Health(string status)
    {
        if (Raw.TryGetValue("health." + status, out var c)) return c;
        return status switch { "up" => Success, "down" => Danger, "partial" => Warning, _ => Text3 };
    }

    public static Color Named(string key, Color def) => Raw.TryGetValue(key, out var c) ? c : def;

    // ---------- 画刷缓存 ----------

    private static readonly Dictionary<Color, SolidColorBrush> BrushCache = new();
    private static readonly Dictionary<(Brush, double), Pen> PenCache = new();

    public static SolidColorBrush BrushOf(Color c)
    {
        if (BrushCache.TryGetValue(c, out var b)) return b;
        b = new SolidColorBrush(c);
        b.Freeze();
        if (BrushCache.Count > 4000) BrushCache.Clear();
        BrushCache[c] = b;
        return b;
    }

    public static Pen PenOf(Color c, double w)
    {
        var p = new Pen(BrushOf(c), w);
        p.Freeze();
        return p;
    }

    /// <summary>图标描边（圆头圆角）</summary>
    public static Pen IconPen(Brush b, double w)
    {
        if (PenCache.TryGetValue((b, w), out var p)) return p;
        p = new Pen(b, w) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round, LineJoin = PenLineJoin.Round };
        p.Freeze();
        if (PenCache.Count > 2000) PenCache.Clear();
        PenCache[(b, w)] = p;
        return p;
    }

    /// <summary>把颜色写进应用资源（DynamicResource / SetResourceReference 自动更新）</summary>
    public static void UpdateResources()
    {
        var app = Application.Current;
        if (app == null) return;
        var r = app.Resources;
        void S(string k, Color c) => r[k] = BrushOf(c);
        S(K.Bg, Bg);
        S(K.BgAlt, BgAlt);
        S(K.Chrome, Chrome);
        S(K.Elevated, Elevated);
        S(K.Input, Input);
        S(K.Text, Text);
        S(K.Text2, Text2);
        S(K.Text3, Text3);
        S(K.Border, Border);
        S(K.BorderStrong, BorderStrong);
        S(K.Hover, Hover);
        S(K.Pressed, Pressed);
        S(K.Selection, Colors2.WithAlpha(Accent, Dark ? 0.32 : 0.26));
        S(K.SelectionText, Text);
        S(K.Accent, Accent);
        S(K.AccentText, AccentText);
        S(K.AccentSoft, AccentSoft);
        S(K.Focus, Colors2.WithAlpha(Accent, 0.75));
        S(K.Danger, Danger);
        S(K.DangerSoft, DangerSoft);
        S(K.Warning, Warning);
        S(K.WarningSoft, WarningSoft);
        S(K.SuccessSoft, SuccessSoft);
        S(K.Success, Success);
        S(K.Info, Info);
        S(K.Prod, ProdBorder);
        S(K.CodeBg, CodeBg);
        S(K.Scrim, Colors2.WithAlpha(Colors.Black, Dark ? 0.5 : 0.28));
        S(K.ScrollThumb, Colors2.WithAlpha(Text, Dark ? 0.22 : 0.24));
        S(K.ScrollThumbHover, Colors2.WithAlpha(Text, Dark ? 0.36 : 0.4));
        r[K.UiFont] = UiFont;
        r[K.MonoFont] = MonoFont;
        var z = new ScaleTransform(Zoom, Zoom);
        z.Freeze();
        r[K.ZoomTransform] = z;
    }

    // ---------- 窗口外框：深色标题栏、Windows 11 圆角 ----------

    public static void ApplyWindowFrame(Window w)
    {
        try
        {
            var hwnd = new WindowInteropHelper(w).Handle;
            if (hwnd == IntPtr.Zero) return;
            var dark = Dark ? 1 : 0;
            // DWMWA_USE_IMMERSIVE_DARK_MODE：Windows 10 20H1 起是 20，更早的 1809/1903 是 19
            if (DwmSetWindowAttribute(hwnd, 20, ref dark, sizeof(int)) != 0) DwmSetWindowAttribute(hwnd, 19, ref dark, sizeof(int));
            var round = 2; // DWMWA_WINDOW_CORNER_PREFERENCE = DWMWCP_ROUND（Windows 11）
            DwmSetWindowAttribute(hwnd, 33, ref round, sizeof(int));
            // 边框颜色跟随主题（Windows 11）：COLORREF = 0x00BBGGRR
            var b = Border;
            var colorRef = b.R | (b.G << 8) | (b.B << 16);
            DwmSetWindowAttribute(hwnd, 34, ref colorRef, sizeof(int));
        }
        catch { }
    }

    [DllImport("dwmapi.dll", PreserveSig = true)]
    private static extern int DwmSetWindowAttribute(IntPtr hwnd, int attr, ref int value, int size);
}
