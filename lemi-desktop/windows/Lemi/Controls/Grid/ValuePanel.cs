using System.Globalization;
using System.IO;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 值面板（spec §9.1）：查看与编辑单个单元格的完整值。文本 / JSON（格式化与校验）/ 十六进制 / 图片预览（BLOB 是图片时）/ 日期选择；
/// 被截断的值自动加载完整值。编辑文本与提交值的转换交给核心（grid.cell_text / grid.parse_value）。
/// </summary>
internal sealed class ValuePanel : Dialog
{
    public (object? Value, bool Set)? Result;
    private readonly GridColumn col;
    private object? value;
    private readonly bool editable;
    private readonly Func<Task<object?>>? loadFull;
    private readonly TextBox text;
    private readonly CheckBox isNull;
    private readonly Border content = new();
    private readonly Segmented modes;
    private string mode;
    private readonly TextBlock info;

    public ValuePanel(GridColumn col, object? value, bool editable, Func<Task<object?>>? loadFull)
        : base(L.T("grid.viewValue") + " · " + col.Name, 720, 520, resizable: true)
    {
        this.col = col;
        this.value = value;
        this.editable = editable;
        this.loadFull = loadFull;
        var binary = col.Kind == "binary" || value is JObj b && b.Has("$bin");
        var options = new List<(string, string)> { ("text", L.T("grid.text")) };
        if (col.Kind == "json" || value is JObj j && j.Has("$json")) options.Add(("json", "JSON"));
        if (binary) options.Add(("hex", L.T("win.value.hex")));
        if (binary && ImageOf(value) != null) options.Add(("image", L.T("win.value.image")));
        if (col.Kind is "date" or "datetime" or "timestamp") options.Add(("date", L.T("win.value.date")));
        mode = binary ? "hex" : col.Kind == "json" ? "json" : "text";
        modes = new Segmented(options, mode);
        modes.Changed += m => { mode = m; Ui.Run(Render); };
        text = new TextBox
        {
            AcceptsReturn = true, AcceptsTab = true, TextWrapping = TextWrapping.Wrap, VerticalContentAlignment = VerticalAlignment.Top,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto, HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
            Padding = new Thickness(8, 6, 8, 6), IsReadOnly = !editable, FontSize = 12.5,
        };
        text.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        isNull = K.Check("NULL", value == null);
        isNull.IsEnabled = editable && col.Nullable;
        isNull.Checked += (_, _) => text.IsEnabled = false;
        isNull.Unchecked += (_, _) => text.IsEnabled = true;
        text.IsEnabled = value != null;
        info = K.Faint("");
        var copy = K.IconButton("copy", L.T("common.copy"), () => Clipboard2.SetText(text.Text), 15);
        var pretty = K.IconButton("format", L.T("win.value.format"), FormatJson, 15);
        var bar = K.Row(8, modes, K.Spacer(), info, pretty, copy, isNull);
        var grid = new Grid();
        grid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        grid.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        grid.Children.Add(bar);
        Grid.SetRow(content, 1);
        content.Margin = new Thickness(0, 10, 0, 0);
        grid.Children.Add(content);
        SetBody(grid);
        if (editable) AddButton(L.T("common.cancel"), Cancel);
        AddButton(editable ? L.T("common.save") : L.T("common.close"), editable ? Save : Accept, editable ? BtnKind.Primary : BtnKind.Secondary);
        Loaded += (_, _) => Ui.Run(LoadAndRender);
    }

    private bool Truncated => value is JObj o && (o.Has("$trunc") || o.Has("$bin") && GridModel.SafeB64(o.Str("$bin"), int.MaxValue).Length < o.Long("len"));

    private async Task LoadAndRender()
    {
        if (Truncated && loadFull != null)
        {
            info.Text = L.T("grid.truncated");
            try { value = await loadFull(); }
            catch (Exception e) { ShowError(e); }
            info.Text = "";
        }
        await Render();
        if (editable) text.Focus();
    }

    private async Task Render()
    {
        ClearError();
        switch (mode)
        {
            case "image":
                var img = ImageOf(value);
                content.Child = img == null ? K.Faint(L.T("win.value.noImage")) : K.Scroll(new Image { Source = img, Stretch = Stretch.None, HorizontalAlignment = HorizontalAlignment.Left }, true);
                info.Text = img == null ? "" : $"{img.PixelWidth} × {img.PixelHeight}";
                return;
            case "hex":
                text.Text = HexText(value);
                text.TextWrapping = TextWrapping.Wrap;
                content.Child = text;
                info.Text = value is JObj b ? $"{b.Long("len")} B" : "";
                return;
            case "date":
                text.Text = await EditText();
                content.Child = K.Col(10, MonthPicker(), K.Height(text, 32));
                text.TextWrapping = TextWrapping.NoWrap;
                return;
            default:
                var t = await EditText();
                if (mode == "json") t = PrettyJson(t);
                text.Text = t;
                text.TextWrapping = TextWrapping.Wrap;
                content.Child = text;
                info.Text = L.T("win.value.chars", "n", t.Length);
                return;
        }
    }

    /// <summary>编辑文本：字符串原样，其余（扩展编码的单元格）交给核心 grid.cell_text</summary>
    private async Task<string> EditText()
    {
        switch (value)
        {
            case null: return "";
            case string s: return s;
            case JObj o when o.Has("$default"): return "";
            case JObj o when o.Has("$trunc"): return o.Str("$trunc");
        }
        try
        {
            var r = await Core.Obj("grid.cell_text", Json.O("value", value, "kind", col.Kind));
            return r.Str("text");
        }
        catch
        {
            return GridModel.Plain(value);
        }
    }

    private static string PrettyJson(string t)
    {
        if (t.Trim().Length == 0) return t;
        return Json.TryParse(t, out var v) ? Json.Pretty(v) : t;
    }

    private void FormatJson()
    {
        if (Json.TryParse(text.Text, out var v)) text.Text = Json.Pretty(v);
        else ShowError(L.T("win.value.badJson"));
    }

    private static string HexText(object? v)
    {
        if (v is not JObj o || !o.Has("$bin")) return v is string s ? string.Join(" ", System.Text.Encoding.UTF8.GetBytes(s).Select(x => x.ToString("X2", CultureInfo.InvariantCulture))) : "";
        var bytes = GridModel.SafeB64(o.Str("$bin"), int.MaxValue);
        var sb = new System.Text.StringBuilder(bytes.Length * 3);
        for (var i = 0; i < bytes.Length; i++)
        {
            if (i > 0) sb.Append(i % 16 == 0 ? '\n' : ' ');
            sb.Append(bytes[i].ToString("X2", CultureInfo.InvariantCulture));
        }
        return sb.ToString();
    }

    private static BitmapSource? ImageOf(object? v)
    {
        if (v is not JObj o || !o.Has("$bin")) return null;
        var bytes = GridModel.SafeB64(o.Str("$bin"), int.MaxValue);
        if (bytes.Length < 8) return null;
        var sig = GridModel.Hex(bytes, 8);
        var known = sig.StartsWith("89504E47", StringComparison.Ordinal) || sig.StartsWith("FFD8FF", StringComparison.Ordinal) || sig.StartsWith("47494638", StringComparison.Ordinal)
                    || sig.StartsWith("424D", StringComparison.Ordinal) || sig.StartsWith("49492A00", StringComparison.Ordinal) || sig.StartsWith("4D4D002A", StringComparison.Ordinal);
        if (!known) return null;
        try
        {
            var bmp = new BitmapImage();
            bmp.BeginInit();
            bmp.CacheOption = BitmapCacheOption.OnLoad;
            bmp.StreamSource = new MemoryStream(bytes);
            bmp.EndInit();
            bmp.Freeze();
            return bmp;
        }
        catch { return null; }
    }

    /// <summary>月历：点日期替换文本里的日期部分（时间保留）</summary>
    private FrameworkElement MonthPicker()
    {
        var now = DateTime.TryParse(text.Text, CultureInfo.InvariantCulture, DateTimeStyles.None, out var d) ? d : DateTime.Now;
        var month = new DateTime(now.Year, now.Month, 1);
        var host = new Border();
        void Build()
        {
            var title = K.Semi(month.ToString(L.IsZh ? "yyyy 年 M 月" : "MMMM yyyy", L.IsZh ? CultureInfo.GetCultureInfo("zh-CN") : CultureInfo.InvariantCulture), 13);
            var head = K.Row(6, K.IconButton("chevron-left", "", () => { month = month.AddMonths(-1); Build(); }, 14),
                K.Grow(K.Center(title)), K.IconButton("chevron-right", "", () => { month = month.AddMonths(1); Build(); }, 14));
            var grid = new UniformGrid2(7);
            var names = L.IsZh ? new[] { "一", "二", "三", "四", "五", "六", "日" } : new[] { "Mo", "Tu", "We", "Th", "Fr", "Sa", "Su" };
            foreach (var n in names) grid.Children.Add(K.Center(K.Faint(n, 11)));
            var offset = ((int)month.DayOfWeek + 6) % 7;
            for (var i = 0; i < offset; i++) grid.Children.Add(new Border());
            for (var day = 1; day <= DateTime.DaysInMonth(month.Year, month.Month); day++)
            {
                var date = new DateTime(month.Year, month.Month, day);
                var b = new Btn { Height = 26, CornerRadius = new CornerRadius(4), Child = K.Center(K.Label(day.ToString(CultureInfo.InvariantCulture))) };
                if (date.Date == now.Date) b.Active = true;
                b.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text);
                b.Click += () =>
                {
                    var t = text.Text.Trim();
                    var timePart = t.Length > 10 ? t.Substring(10) : col.Kind == "date" ? "" : " 00:00:00";
                    text.Text = date.ToString("yyyy-MM-dd", CultureInfo.InvariantCulture) + timePart;
                    now = date;
                    Build();
                };
                b.UpdateLook();
                grid.Children.Add(b);
            }
            var nowBtn = K.Button(col.Kind == "date" ? L.T("win.value.today") : L.T("win.value.now"), () =>
            {
                text.Text = DateTime.Now.ToString(col.Kind == "date" ? "yyyy-MM-dd" : "yyyy-MM-dd HH:mm:ss", CultureInfo.InvariantCulture);
            }, kind: BtnKind.Ghost);
            host.Child = K.Col(8, head, grid, K.Left(nowBtn));
        }
        Build();
        return K.Width(host, 280);
    }

    private async void Save()
    {
        if (isNull.IsChecked == true)
        {
            Result = (null, true);
            Accept();
            return;
        }
        var t = text.Text;
        var kind = mode switch { "hex" => "binary", "json" => "json", _ => col.Kind };
        if (mode == "hex")
        {
            var clean = new string(t.Where(c => !char.IsWhiteSpace(c)).ToArray());
            t = clean.StartsWith("0x", StringComparison.OrdinalIgnoreCase) ? clean : "0x" + clean;
        }
        // 文字类的值原样提交（服务端按列类型转换）；二进制、JSON 与扩展类型由核心转换并校验
        if (kind is "binary" or "json" or "geometry" or "bit" || value is JObj o && !o.Has("$default") && !o.Has("$trunc"))
        {
            try
            {
                var r = await Core.Obj("grid.parse_value", Json.O("text", t, "kind", kind, "nullable", col.Nullable, "orig", value is JObj ? value : null));
                Result = (r["value"], true);
                Accept();
            }
            catch (Exception e) { ShowError(e); }
            return;
        }
        Result = (t, true);
        Accept();
    }
}

/// <summary>等宽格子排列（月历用）</summary>
internal sealed class UniformGrid2 : Panel
{
    private readonly int cols;
    public UniformGrid2(int cols) { this.cols = cols; }

    protected override Size MeasureOverride(Size available)
    {
        var w = double.IsInfinity(available.Width) ? 36 * cols : available.Width;
        var cw = w / cols;
        double rowH = 0;
        foreach (UIElement c in InternalChildren)
        {
            c.Measure(new Size(cw, double.PositiveInfinity));
            rowH = Math.Max(rowH, c.DesiredSize.Height);
        }
        var rows = (InternalChildren.Count + cols - 1) / cols;
        return new Size(w, rows * Math.Max(rowH, 24));
    }

    protected override Size ArrangeOverride(Size final)
    {
        var cw = final.Width / cols;
        var rows = Math.Max(1, (InternalChildren.Count + cols - 1) / cols);
        var rh = final.Height / rows;
        for (var i = 0; i < InternalChildren.Count; i++)
            InternalChildren[i].Arrange(new Rect(i % cols * cw, i / cols * rh, cw, rh));
        return final;
    }
}
