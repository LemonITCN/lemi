using System.IO;
using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using ICSharpCode.AvalonEdit;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 字符串值编辑器（网页版 StringEditor.vue）：文本 / JSON / 十六进制 / 图片。值超过单元格上限时先只有前 64 KB，
/// 「加载完整值」取完整值（上限 16 MB）后才能保存。合法 UTF-8 的值按文本编辑，二进制值按十六进制编辑；
/// 保存时文本写成字符串，十六进制写成 $bin。JSON 模式可格式化、压缩、树形查看。
/// </summary>
internal sealed class RedisStringEditor : Border
{
    /// <summary>保存：新值（字符串或 $bin）与原值（只加载了一部分时为 null，不做核对）</summary>
    public event Action<object, object?>? SaveRequested;
    public event Action<bool>? DirtyChanged;
    /// <summary>取完整值（POST /data/cell）；没有时不显示「加载完整值」</summary>
    public Func<Task<object?>>? LoadFull;

    private object? baseValue;
    private bool editable, saving, loadingFull, dirty, wrap = true, showTree, suppress;
    private string mode = "text", original = "", jsonError = "";
    private readonly TextEditor editor = RedisKit.TextArea();
    private readonly RedisJsonTree tree = new(false);
    private readonly Region bar, partialStrip, foot;
    private readonly Border area = new();
    private readonly TextBlock jsonErr;
    private readonly Border jsonErrBox;

    public RedisStringEditor()
    {
        bar = new Region(BuildBar);
        partialStrip = new Region(BuildPartial);
        foot = new Region(BuildFoot);
        jsonErr = K.Text("", 12, TK.Danger, mono: true);
        jsonErrBox = K.Box(jsonErr, TK.Bg, 0, TK.Border, new Thickness(12, 4, 12, 4), new Thickness(0, 1, 0, 0));
        jsonErrBox.Visibility = Visibility.Collapsed;
        editor.TextChanged += (_, _) =>
        {
            if (!suppress) Ui.Coalesce(this, OnTextChanged, System.Windows.Threading.DispatcherPriority.Input);
        };
        var g = new Grid();
        for (var i = 0; i < 5; i++) g.RowDefinitions.Add(new RowDefinition { Height = i == 2 ? new GridLength(1, GridUnitType.Star) : GridLength.Auto });
        void Add(UIElement e, int row)
        {
            Grid.SetRow(e, row);
            g.Children.Add(e);
        }
        Add(bar, 0);
        Add(partialStrip, 1);
        Add(area, 2);
        Add(jsonErrBox, 3);
        Add(foot, 4);
        Child = g;
        // 图片预览的棋盘格底色跟主题走
        Theme.Changed.Watch(this, () => { if (mode == "image") Render(); });
    }

    // ================= 状态 =================

    private byte[] Bytes => RedisModel.CellBytes(baseValue) ?? Array.Empty<byte>();
    private bool Binary => RedisModel.IsBinary(baseValue);
    private bool Partial => RedisModel.IsPartial(baseValue);
    private string Mime => RedisModel.ImageMime(Bytes);
    public bool Dirty => dirty;

    /// <summary>换成新加载的值（重新加载、保存后）：模式按内容重新判断</summary>
    public void SetValue(object? value, bool canEdit)
    {
        baseValue = value;
        editable = canEdit;
        Reset(false);
    }

    public bool Saving
    {
        set
        {
            if (saving == value) return;
            saving = value;
            foot.Invalidate();
        }
    }

    /// <summary>编辑区的原始内容（按模式）</summary>
    private string TextFor(string m)
    {
        if (m == "hex") return RedisModel.HexText(Bytes);
        if (Binary) return "";
        return RedisModel.DecodeUtf8(Bytes) ?? "";
    }

    private void Reset(bool keepMode)
    {
        if (!keepMode) mode = Mime.Length > 0 ? "image" : Binary ? "hex" : RedisModel.LooksLikeJson(TextFor("text")) ? "json" : "text";
        if (Binary && mode is "text" or "json") mode = "hex";
        if (mode == "image" && Mime.Length == 0) mode = Binary ? "hex" : "text";
        showTree = false;
        SetOriginal(TextFor(mode));
        Render();
    }

    /// <summary>编辑区换成没有改动的内容（original 与编辑区一致）</summary>
    private void SetOriginal(string text)
    {
        original = text;
        SetText(text);
    }

    private void SetText(string text)
    {
        suppress = true;
        try { editor.Document.Text = text; }
        finally { suppress = false; }
        OnTextChanged();
    }

    private void OnTextChanged()
    {
        var d = mode != "image" && editor.Text != original;
        jsonError = mode == "json" ? JsonError(editor.Text) : "";
        jsonErr.Text = jsonError;
        jsonErrBox.Visibility = jsonError.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (d != dirty)
        {
            dirty = d;
            DirtyChanged?.Invoke(d);
            foot.Invalidate();
        }
        else if (mode == "json") foot.Invalidate();
        if (mode == "json") bar.Invalidate();
    }

    /// <summary>JSON 不合法时的说明（带出错位置）；空文本不算错</summary>
    public static string JsonError(string text)
    {
        if (text.Trim().Length == 0) return "";
        try
        {
            Json.Parse(text.Trim());
            return "";
        }
        catch (FormatException e)
        {
            var m = Regex.Match(e.Message, @"(\d+)");
            return m.Success ? L.T("win.redis.badJsonAt", "pos", m.Groups[1].Value) : L.T("client.value.json_invalid");
        }
    }

    // ================= 操作 =================

    private void SwitchMode(string m)
    {
        // 模式之间的内容互相换算：文本 ↔ 十六进制按 UTF-8；有改动时先换算改动后的内容
        if (m == mode) return;
        if (dirty)
        {
            var cur = DraftBytes();
            if (cur == null)
            {
                Toast.Error(L.T("redis.string.badHex"));
                bar.Invalidate();
                return;
            }
            string? converted = null;
            if (m is "text" or "json")
            {
                converted = RedisModel.DecodeUtf8(cur);
                if (converted == null)
                {
                    Toast.Error(L.T("redis.string.notText"));
                    bar.Invalidate();
                    return;
                }
            }
            else if (m == "hex") converted = RedisModel.HexText(cur);
            mode = m;
            showTree = false;
            original = TextFor(m);
            if (converted != null) SetText(converted);
            else OnTextChanged();
            Render();
            return;
        }
        mode = m;
        showTree = false;
        SetOriginal(TextFor(m));
        Render();
    }

    /// <summary>编辑区内容对应的字节（十六进制不合法时返回 null）</summary>
    private byte[]? DraftBytes() => mode == "hex" ? RedisModel.ParseHex(editor.Text) : RedisModel.Utf8(editor.Text);

    private void Format(bool pretty)
    {
        if (!Json.TryParse(editor.Text.Trim(), out var v))
        {
            Toast.Error(L.T("redis.string.badJson", "err", JsonError(editor.Text)));
            return;
        }
        editor.Document.Text = pretty ? Json.Pretty(v) : Json.Stringify(v);
    }

    private async Task LoadAll()
    {
        if (LoadFull == null || loadingFull) return;
        loadingFull = true;
        partialStrip.Invalidate();
        try
        {
            baseValue = await LoadFull();
            Reset(true);
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            loadingFull = false;
            partialStrip.Invalidate();
        }
    }

    public void Revert()
    {
        SetOriginal(TextFor(mode));
        Render();
    }

    /// <summary>保存（Ctrl+S）：只加载了一部分、没有改动、JSON 不合法、十六进制不合法时不保存</summary>
    public void Save()
    {
        if (!editable || Partial || !dirty || saving) return;
        if (mode == "json" && jsonError.Length > 0)
        {
            Toast.Error(L.T("redis.string.badJson", "err", jsonError));
            return;
        }
        var b = DraftBytes();
        if (b == null)
        {
            Toast.Error(L.T("redis.string.badHex"));
            return;
        }
        // 文本模式写字符串；十六进制写 $bin（服务端按字节写入）
        object v = mode == "hex" ? Json.O("$bin", Convert.ToBase64String(b), "len", b.Length) : editor.Text;
        SaveRequested?.Invoke(v, Partial ? null : baseValue);
    }

    private void Copy()
    {
        if (Clipboard2.SetText(mode == "image" ? TextFor("hex") : editor.Text)) Toast.Success(L.T("common.copied"));
    }

    // ================= 界面 =================

    private void Render()
    {
        RedisKit.SetReadOnly(editor, !editable || Partial);
        editor.WordWrap = wrap && mode != "hex";
        bar.Invalidate();
        partialStrip.Invalidate();
        foot.Invalidate();
        jsonErrBox.Visibility = mode == "json" && jsonError.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (mode == "image")
        {
            area.Child = ImageView();
            return;
        }
        if (mode == "json" && showTree && Json.TryParse(editor.Text.Trim(), out var doc))
        {
            tree.Doc = doc;
            area.Child = tree;
            return;
        }
        area.Child = editor;
    }

    private UIElement BuildBar()
    {
        var opts = new List<(string, string)>();
        if (!Binary)
        {
            opts.Add(("text", L.T("redis.string.text")));
            opts.Add(("json", "JSON"));
        }
        opts.Add(("hex", L.T("redis.string.hex")));
        if (Mime.Length > 0) opts.Add(("image", L.T("redis.string.image")));
        var seg = new Segmented(opts, mode);
        seg.Changed += SwitchMode;
        var items = new List<UIElement?> { seg };
        if (mode == "json")
        {
            var ok = jsonError.Length == 0 && editor.Text.Trim().Length > 0;
            var fmt = K.IconButton("format", L.T("redis.string.format"), () => Format(true), 15);
            fmt.IsEnabled = ok && editable && !Partial;
            var min = K.IconButton("collapse", L.T("redis.string.minify"), () => Format(false), 15);
            min.IsEnabled = ok && editable && !Partial;
            items.Add(fmt);
            items.Add(min);
            items.Add(RedisToggle.Make("list", L.T("redis.string.tree"), showTree, on =>
            {
                showTree = on;
                Render();
            }, ok));
        }
        if (mode is "text" or "json" && !(mode == "json" && showTree))
            items.Add(RedisToggle.Make("wrap", L.T("redis.string.wrap"), wrap, on =>
            {
                wrap = on;
                editor.WordWrap = on;
            }));
        items.Add(K.Spacer());
        var meta = L.T("redis.string.bytes", "n", RedisModel.Int(RedisModel.FullLength(baseValue)));
        if (Binary) meta += " · " + L.T("redis.string.binary");
        items.Add(K.Margin(K.Faint(meta, 12), 0, 0, 4, 0));
        items.Add(K.IconButton("copy", L.T("common.copy"), Copy, 15));
        var row = K.Row(4, items);
        return K.Box(row, TK.Bg, 0, TK.Border, new Thickness(12, 5, 8, 5), new Thickness(0, 0, 0, 1));
    }

    private UIElement? BuildPartial()
    {
        if (!Partial) return null;
        var text = L.T("redis.string.partial", "n", MonitorFmt.Bytes(Bytes.Length), "total", MonitorFmt.Bytes(RedisModel.FullLength(baseValue)));
        var items = new List<UIElement?> { K.Icon("warning", 14, TK.Warning), K.Text(text, 12.5, TK.Warning) };
        if (LoadFull != null)
        {
            var b = K.Button(L.T("redis.string.loadFull"), () => Ui.Run(LoadAll), loadingFull ? null : "download", height: 24);
            b.IsEnabled = !loadingFull;
            items.Add(b);
            if (loadingFull) items.Add(K.Spin(13));
        }
        return K.Box(K.Row(8, items), TK.WarningSoft, 0, TK.Border, new Thickness(12, 5, 12, 5), new Thickness(0, 0, 0, 1));
    }

    private UIElement? BuildFoot()
    {
        if (!editable) return null;
        var revert = K.Button(L.T("redis.string.revert"), Revert, "undo", BtnKind.Ghost);
        revert.IsEnabled = dirty && !saving;
        var save = K.Button(L.T("redis.string.save"), Save, "check", BtnKind.Primary);
        save.IsEnabled = dirty && !Partial && !saving && !(mode == "json" && jsonError.Length > 0);
        K.Tip(save, L.T("redis.string.save") + " (Ctrl+S)");
        var row = K.Row(8, revert, K.Spacer(), saving ? K.Spin(14) : null, save);
        return K.Box(row, TK.BgAlt, 0, TK.Border, new Thickness(10, 5, 10, 5), new Thickness(0, 1, 0, 0));
    }

    private UIElement ImageView()
    {
        if (Partial) return K.Center(K.Faint(L.T("redis.string.loadToPreview"), 12.5));
        BitmapSource? img = null;
        try
        {
            var bmp = new BitmapImage();
            bmp.BeginInit();
            bmp.CacheOption = BitmapCacheOption.OnLoad;
            bmp.StreamSource = new MemoryStream(Bytes);
            bmp.EndInit();
            bmp.Freeze();
            img = bmp;
        }
        catch { }
        if (img == null) return K.Center(K.Faint(L.T("client.value.no_image"), 12.5));
        var pic = new Image { Source = img, Stretch = Stretch.Uniform, StretchDirection = StretchDirection.DownOnly, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Top };
        var frame = new Border { Child = pic, CornerRadius = new CornerRadius(6), Background = RedisKit.Checker(), HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Top };
        var size = K.Faint($"{img.PixelWidth} × {img.PixelHeight} · {Mime}", 11.5);
        size.HorizontalAlignment = HorizontalAlignment.Center;
        var col = K.Col(8, frame, size);
        var host = K.Box(K.Pad(col, 16), TK.BgAlt);
        // 只纵向滚动：宽度受限，大图按宽度缩小（同网页版 max-width: 100%）
        return K.Scroll(host);
    }
}
