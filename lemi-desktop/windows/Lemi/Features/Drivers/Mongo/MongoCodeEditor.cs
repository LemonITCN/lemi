using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Threading;
using ICSharpCode.AvalonEdit;
using ICSharpCode.AvalonEdit.Document;
using ICSharpCode.AvalonEdit.Rendering;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// Mongo 面板里的代码框（整篇文档、校验规则、集合选项、命令预览；网页版 drivers/mongodb/CodeEditor.vue）：AvalonEdit，
/// 词法着色来自核心 lang.tokens（json / mongo，输入后节流请求，期间按改动平移旧着色），括号匹配、出错位置标红、只读模式。
/// Ctrl+S 与 Ctrl+Shift+F（Ctrl+Alt+L）只发事件，由使用方决定保存与格式化。
/// </summary>
internal sealed class MongoCodeEditor : Grid
{
    public readonly TextEditor Editor = new();
    private readonly string language;
    private readonly MongoTokenColorizer colorizer = new();
    private readonly MongoEditorMarks marks;
    private readonly TextBlock placeholder;
    private readonly DispatcherTimer tokenTimer;
    private int version;
    private bool silent;

    /// <summary>用户改了内容（程序设置内容时不触发）</summary>
    public event Action? Changed;
    public event Action? SaveRequested;
    public event Action? FormatRequested;

    public MongoCodeEditor(string language, string text = "", string placeholderText = "", bool readOnly = false, bool lineNumbers = true)
    {
        this.language = language;
        Children.Add(Editor);
        placeholder = K.Text(placeholderText, 12.5, TK.Text3, mono: true);
        placeholder.IsHitTestVisible = false;
        placeholder.VerticalAlignment = VerticalAlignment.Top;
        Children.Add(placeholder);

        Editor.Text = text;
        Editor.Options.EnableHyperlinks = false;
        Editor.Options.EnableEmailHyperlinks = false;
        Editor.Options.AllowScrollBelowDocument = false;
        Editor.Options.ConvertTabsToSpaces = true;
        Editor.Options.IndentationSize = 2;
        Editor.Options.CutCopyWholeLine = true;
        Editor.WordWrap = true;
        Editor.ShowLineNumbers = lineNumbers;
        Editor.HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled;
        Editor.VerticalScrollBarVisibility = ScrollBarVisibility.Auto;
        Editor.Padding = new Thickness(4, 3, 0, 3);
        Editor.TextArea.TextView.LineTransformers.Add(colorizer);
        marks = new MongoEditorMarks(this);
        Editor.TextArea.TextView.BackgroundRenderers.Add(marks);
        Editor.TextArea.Caret.PositionChanged += (_, _) => Editor.TextArea.TextView.InvalidateLayer(KnownLayer.Selection);
        ReadOnly = readOnly;
        AutomationProperties2.SetName(Editor, "editor");

        tokenTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(40) };
        tokenTimer.Tick += (_, _) =>
        {
            tokenTimer.Stop();
            Ui.Run(RequestTokens);
        };
        Editor.Document.Changed += (_, e) =>
        {
            version++;
            colorizer.Shift(e.Offset, e.RemovalLength, e.InsertionLength);
            marks.ClearError();
            tokenTimer.Stop();
            // 大文档少请求几次（每次都要把全文发给核心）
            tokenTimer.Interval = TimeSpan.FromMilliseconds(Editor.Document.TextLength > 200_000 ? 400 : 40);
            tokenTimer.Start();
            UpdatePlaceholder();
            if (!silent) Changed?.Invoke();
        };
        Editor.TextArea.PreviewKeyDown += OnKey;
        ApplySettings();
        ApplyTheme();
        Theme.Changed.Watch(this, () =>
        {
            ApplyTheme();
            Editor.TextArea.TextView.Redraw();
        });
        Settings.Changed.Watch(this, ApplySettings);
        UpdatePlaceholder();
        Loaded += (_, _) => Ui.Run(RequestTokens);
    }

    public string Text
    {
        get => Editor.Text;
        set => SetText(value);
    }

    /// <summary>设置全文（不算用户修改、清空撤销记录）</summary>
    public void SetText(string text)
    {
        silent = true;
        try
        {
            Editor.Document.Text = text;
            Editor.Document.UndoStack.ClearAll();
        }
        finally { silent = false; }
    }

    /// <summary>替换全文（格式化用：算用户修改，可以撤销）</summary>
    public void ReplaceAll(string text)
    {
        if (text == Editor.Text) return;
        var caret = Editor.CaretOffset;
        Editor.Document.Replace(0, Editor.Document.TextLength, text);
        Editor.CaretOffset = Math.Min(caret, Editor.Document.TextLength);
    }

    public bool ReadOnly
    {
        get => Editor.IsReadOnly;
        set
        {
            Editor.IsReadOnly = value;
            Editor.Options.HighlightCurrentLine = !value;
            Editor.TextArea.Caret.CaretBrush = value ? Brushes.Transparent : Theme.BrushOf(Theme.Text);
        }
    }

    public void FocusEditor()
    {
        Editor.Focus();
        Keyboard.Focus(Editor.TextArea);
    }

    /// <summary>把光标放到第 line 行第 col 列（从 1 开始）</summary>
    public void Goto(int line, int col)
    {
        var doc = Editor.Document;
        var l = doc.GetLineByNumber(Math.Max(1, Math.Min(line, doc.LineCount)));
        Editor.CaretOffset = Math.Min(l.Offset + Math.Max(0, col - 1), l.EndOffset);
        Editor.ScrollTo(l.LineNumber, Math.Max(1, col));
        FocusEditor();
    }

    /// <summary>标出出错的位置（标红所在行，光标移过去；下次修改时清除）</summary>
    public void MarkError(int offset)
    {
        var doc = Editor.Document;
        offset = Math.Max(0, Math.Min(offset, doc.TextLength));
        var loc = doc.GetLocation(offset);
        marks.SetError(doc.GetLineByOffset(offset).LineNumber);
        Goto(loc.Line, loc.Column);
    }

    private void UpdatePlaceholder()
    {
        placeholder.Visibility = Editor.Document.TextLength == 0 && placeholder.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        placeholder.Margin = new Thickness(Editor.ShowLineNumbers ? 46 : 8, 4, 8, 0);
    }

    private void ApplySettings()
    {
        var font = Settings.EditorFont;
        if (font.Length > 0) Editor.FontFamily = new FontFamily(font + ", Cascadia Mono, Consolas, Microsoft YaHei UI");
        else Editor.SetResourceReference(TextEditor.FontFamilyProperty, TK.MonoFont);
        Editor.FontSize = Math.Max(9, Math.Min(24, Settings.EditorFontSize));
        placeholder.FontSize = Editor.FontSize;
    }

    private void ApplyTheme()
    {
        Editor.Background = Theme.BrushOf(Theme.Bg);
        Editor.Foreground = Theme.BrushOf(Theme.Text);
        Editor.LineNumbersForeground = Theme.BrushOf(Theme.Text3);
        Editor.TextArea.SelectionBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, Theme.Dark ? 0.35 : 0.28));
        Editor.TextArea.SelectionForeground = null;
        Editor.TextArea.SelectionBorder = null;
        Editor.TextArea.SelectionCornerRadius = 2;
        Editor.TextArea.Caret.CaretBrush = Editor.IsReadOnly ? Brushes.Transparent : Theme.BrushOf(Theme.Text);
        Editor.TextArea.TextView.CurrentLineBackground = Theme.BrushOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.045 : 0.035));
        Editor.TextArea.TextView.CurrentLineBorder = new Pen(Brushes.Transparent, 0);
        colorizer.ResetBrushes();
    }

    private void OnKey(object sender, KeyEventArgs e)
    {
        var ctrl = Keyboard.Modifiers.HasFlag(ModifierKeys.Control);
        var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
        var alt = Keyboard.Modifiers.HasFlag(ModifierKeys.Alt);
        var key = e.Key == Key.System ? e.SystemKey : e.Key;
        if (ctrl && !shift && key == Key.S && SaveRequested != null)
        {
            e.Handled = true;
            SaveRequested();
        }
        else if (ctrl && (shift && key == Key.F || alt && key == Key.L) && FormatRequested != null && !Editor.IsReadOnly)
        {
            e.Handled = true;
            FormatRequested();
        }
    }

    // ================= 着色 =================

    private async Task RequestTokens()
    {
        if (Core.State != Core.Phase.Ready) return;
        var v = version;
        var text = Editor.Document.Text;
        // 很大的文档不着色（每次都要把全文发给核心）
        if (text.Length == 0 || text.Length > 4_000_000)
        {
            colorizer.Set(new JArr(), 0, int.MaxValue);
            Editor.TextArea.TextView.Redraw();
            return;
        }
        var p = Json.O("language", language, "text", text);
        if (text.Length > 200_000 && Editor.TextArea.TextView.VisualLines.Count > 0)
        {
            // 大文档只要可见区域上下各 200 行的记号
            var view = Editor.TextArea.TextView;
            var first = view.VisualLines[0].FirstDocumentLine.LineNumber;
            var last = view.VisualLines[view.VisualLines.Count - 1].LastDocumentLine.LineNumber;
            p["from"] = Editor.Document.GetLineByNumber(Math.Max(1, first - 200)).Offset;
            p["to"] = Editor.Document.GetLineByNumber(Math.Min(Editor.Document.LineCount, last + 200)).EndOffset;
        }
        try
        {
            var r = await Core.Obj("lang.tokens", p);
            if (v != version) return;
            colorizer.Set(r.ArrOrEmpty("tokens"), p.Has("from") ? p.Int("from") : 0, p.Has("to") ? p.Int("to") : int.MaxValue);
            Editor.TextArea.TextView.Redraw();
        }
        catch (Exception e) { Log.Error("lang.tokens 失败：" + e.Message); }
    }

    /// <summary>某个位置的词法类型（括号匹配跳过字符串）</summary>
    public string TokenTypeAt(int offset) => colorizer.TypeAt(offset);

    /// <summary>lang.tokens 的记号着色（同 SqlEditor）</summary>
    private sealed class MongoTokenColorizer : DocumentColorizingTransformer
    {
        private int[] starts = Array.Empty<int>();
        private int[] lens = Array.Empty<int>();
        private string[] types = Array.Empty<string>();
        private readonly Dictionary<string, Brush> brushes = new(StringComparer.Ordinal);

        public void ResetBrushes() => brushes.Clear();

        private Brush BrushOf(string type)
        {
            if (!brushes.TryGetValue(type, out var b))
            {
                b = Theme.BrushOf(Theme.Syntax(type));
                brushes[type] = b;
            }
            return b;
        }

        public void Set(JArr tokens, int from, int to)
        {
            var s = new List<int>(tokens.Count);
            var l = new List<int>(tokens.Count);
            var t = new List<string>(tokens.Count);
            var partial = from > 0 || to < int.MaxValue;
            if (partial)
                for (var i = 0; i < starts.Length; i++)
                    if (starts[i] + lens[i] <= from) { s.Add(starts[i]); l.Add(lens[i]); t.Add(types[i]); }
            foreach (var item in tokens)
            {
                if (item is not JArr a || a.Count < 3) continue;
                s.Add((int)Json.AsNumber(a[0]));
                l.Add((int)Json.AsNumber(a[1]));
                t.Add(Json.AsString(a[2]));
            }
            if (partial)
                for (var i = 0; i < starts.Length; i++)
                    if (starts[i] >= to) { s.Add(starts[i]); l.Add(lens[i]); t.Add(types[i]); }
            var order = Enumerable.Range(0, s.Count).OrderBy(i => s[i]).ToArray();
            starts = order.Select(i => s[i]).ToArray();
            lens = order.Select(i => l[i]).ToArray();
            types = order.Select(i => t[i]).ToArray();
        }

        /// <summary>文档改动后平移旧着色（新结果到来之前不至于错位）</summary>
        public void Shift(int offset, int removed, int inserted)
        {
            if (starts.Length == 0) return;
            var delta = inserted - removed;
            var s = new List<int>(starts.Length);
            var l = new List<int>(starts.Length);
            var t = new List<string>(starts.Length);
            for (var i = 0; i < starts.Length; i++)
            {
                var a = starts[i];
                if (a + lens[i] <= offset) { s.Add(a); l.Add(lens[i]); t.Add(types[i]); }
                else if (a >= offset + removed) { s.Add(a + delta); l.Add(lens[i]); t.Add(types[i]); }
            }
            starts = s.ToArray();
            lens = l.ToArray();
            types = t.ToArray();
        }

        private int FirstEndingAfter(int offset)
        {
            int lo = 0, hi = starts.Length - 1, ans = starts.Length;
            while (lo <= hi)
            {
                var mid = (lo + hi) / 2;
                if (starts[mid] + lens[mid] > offset) { ans = mid; hi = mid - 1; }
                else lo = mid + 1;
            }
            return Math.Max(0, ans - 2);
        }

        public string TypeAt(int offset)
        {
            for (var i = FirstEndingAfter(offset); i < starts.Length && starts[i] <= offset; i++)
                if (offset >= starts[i] && offset < starts[i] + lens[i]) return types[i];
            return "";
        }

        protected override void ColorizeLine(DocumentLine line)
        {
            if (starts.Length == 0) return;
            var ls = line.Offset;
            var le = line.EndOffset;
            for (var i = FirstEndingAfter(ls); i < starts.Length && starts[i] < le; i++)
            {
                var a = Math.Max(ls, starts[i]);
                var e = Math.Min(le, starts[i] + lens[i]);
                if (e <= a) continue;
                var type = types[i];
                if (type is "ident" or "punct" or "operator") continue;
                var brush = BrushOf(type);
                try { ChangeLinePart(a, e, el => el.TextRunProperties.SetForegroundBrush(brush)); }
                catch (ArgumentOutOfRangeException) { }
            }
        }
    }

    /// <summary>括号匹配与出错行的底色</summary>
    private sealed class MongoEditorMarks : IBackgroundRenderer
    {
        private readonly MongoCodeEditor ed;
        private int errorLine;

        public MongoEditorMarks(MongoCodeEditor ed) { this.ed = ed; }

        public KnownLayer Layer => KnownLayer.Selection;

        public void SetError(int line)
        {
            errorLine = line;
            ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
        }

        public void ClearError()
        {
            if (errorLine == 0) return;
            errorLine = 0;
            ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
        }

        public void Draw(TextView textView, DrawingContext dc)
        {
            var doc = ed.Editor.Document;
            if (errorLine > 0 && errorLine <= doc.LineCount)
            {
                var line = doc.GetLineByNumber(errorLine);
                var b = new BackgroundGeometryBuilder { AlignToWholePixels = true };
                b.AddSegment(textView, new TextSegment { StartOffset = line.Offset, Length = Math.Max(1, line.Length) });
                if (b.CreateGeometry() is { } g) dc.DrawGeometry(Theme.BrushOf(Colors2.WithAlpha(Theme.Danger, 0.14)), null, g);
            }
            if (ed.Editor.IsReadOnly) return;
            var caret = ed.Editor.CaretOffset;
            foreach (var at in new[] { caret - 1, caret })
            {
                if (at < 0 || at >= doc.TextLength) continue;
                var ch = doc.GetCharAt(at);
                if ("()[]{}".IndexOf(ch) < 0 || ed.TokenTypeAt(at) is "string" or "field" or "comment") continue;
                var m = Match(doc, at, ch);
                if (m < 0) continue;
                var brush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.28));
                var pen = new Pen(Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.7)), 1);
                foreach (var off in new[] { at, m })
                {
                    var bb = new BackgroundGeometryBuilder { CornerRadius = 1 };
                    bb.AddSegment(textView, new TextSegment { StartOffset = off, Length = 1 });
                    if (bb.CreateGeometry() is { } g) dc.DrawGeometry(brush, pen, g);
                }
                return;
            }
        }

        private int Match(TextDocument doc, int at, char ch)
        {
            const string open = "([{", close = ")]}";
            var dir = open.IndexOf(ch) >= 0 ? 1 : -1;
            var other = dir == 1 ? close[open.IndexOf(ch)] : open[close.IndexOf(ch)];
            var depth = 0;
            var limit = 200_000;
            for (var i = at; i >= 0 && i < doc.TextLength && limit-- > 0; i += dir)
            {
                var c = doc.GetCharAt(i);
                if (c != ch && c != other) continue;
                if (ed.TokenTypeAt(i) is "string" or "field" or "comment") continue;
                if (c == ch) depth++;
                else if (--depth == 0) return i;
            }
            return -1;
        }
    }
}
