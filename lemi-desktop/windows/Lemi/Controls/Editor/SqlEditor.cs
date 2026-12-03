using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Threading;
using ICSharpCode.AvalonEdit;
using ICSharpCode.AvalonEdit.CodeCompletion;
using ICSharpCode.AvalonEdit.Document;
using ICSharpCode.AvalonEdit.Editing;
using ICSharpCode.AvalonEdit.Rendering;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 查询编辑器（AvalonEdit）：词法着色来自核心 lang.tokens（输入后 30 ms 节流，文档又变了就丢弃旧结果，期间按改动平移旧着色）；
/// 补全来自 lang.complete；Ctrl+Enter 执行当前语句（lang.statement_at）或选中内容，Ctrl+Shift+Enter 执行全部；
/// 格式化 lang.format；查找替换、括号匹配、Ctrl+/ 注释。语言按驱动 query_language（sql:mysql、mongo、redis、es …）。
/// </summary>
internal sealed class SqlEditor : Grid
{
    public readonly TextEditor Editor = new();
    private readonly TokenColorizer colorizer = new();
    private readonly BracketRenderer brackets;
    private readonly MarkRenderer marks;
    private readonly FindBar find;
    private readonly TextBlock placeholder;
    private readonly DispatcherTimer tokenTimer;
    private readonly DispatcherTimer completeTimer;
    private int version;
    private CompletionWindow? completion;

    public string QueryLanguage = "sql:mysql";
    public string Server = "local";
    public string ConnectionId = "";
    public string Db = "";
    public string Catalog = "";

    /// <summary>执行请求：true 为全部</summary>
    public event Action<bool>? RunRequested;
    public event Action? TextChangedDebounced;
    public event Action? SaveRequested;

    public SqlEditor(string text = "", string placeholderText = "")
    {
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        find = new FindBar(this);
        Children.Add(find);
        var host = new Grid();
        Grid.SetRow(host, 1);
        Children.Add(host);
        host.Children.Add(Editor);
        placeholder = K.Text(placeholderText, 12.5, TK.Text3);
        placeholder.IsHitTestVisible = false;
        placeholder.VerticalAlignment = VerticalAlignment.Top;
        placeholder.Margin = new Thickness(Settings.LineNumbers ? 52 : 8, 4, 0, 0);
        host.Children.Add(placeholder);

        Editor.Text = text;
        Editor.Options.EnableHyperlinks = false;
        Editor.Options.EnableEmailHyperlinks = false;
        Editor.Options.HighlightCurrentLine = true;
        Editor.Options.AllowScrollBelowDocument = false;
        Editor.Options.CutCopyWholeLine = true;
        Editor.Options.EnableRectangularSelection = true;
        Editor.Options.EnableTextDragDrop = true;
        Editor.HorizontalScrollBarVisibility = ScrollBarVisibility.Auto;
        Editor.VerticalScrollBarVisibility = ScrollBarVisibility.Auto;
        Editor.Padding = new Thickness(4, 2, 0, 0);
        Editor.TextArea.TextView.LineTransformers.Add(colorizer);
        brackets = new BracketRenderer(this);
        marks = new MarkRenderer(this);
        Editor.TextArea.TextView.BackgroundRenderers.Add(marks);
        Editor.TextArea.TextView.BackgroundRenderers.Add(brackets);
        Editor.TextArea.Caret.PositionChanged += (_, _) => Editor.TextArea.TextView.InvalidateLayer(KnownLayer.Selection);
        AutomationProperties2.SetName(Editor, "editor");

        tokenTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(30) };
        tokenTimer.Tick += (_, _) => { tokenTimer.Stop(); Ui.Run(RequestTokens); };
        completeTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(140) };
        completeTimer.Tick += (_, _) => { completeTimer.Stop(); Ui.Run(() => Complete(false)); };

        Editor.Document.Changed += (_, e) =>
        {
            version++;
            colorizer.Shift(e.Offset, e.RemovalLength, e.InsertionLength);
            marks.Clear();
            tokenTimer.Stop();
            tokenTimer.Start();
            placeholder.Visibility = Editor.Document.TextLength == 0 ? Visibility.Visible : Visibility.Collapsed;
            changedTimer?.Stop();
            changedTimer = Ui.After(400, () => TextChangedDebounced?.Invoke());
        };
        Editor.TextArea.TextEntered += OnTextEntered;
        Editor.TextArea.PreviewKeyDown += OnKey;
        ApplySettings();
        ApplyTheme();
        Theme.Changed.Watch(this, () => { ApplyTheme(); Editor.TextArea.TextView.Redraw(); });
        Settings.Changed.Watch(this, ApplySettings);
        placeholder.Visibility = text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
        Loaded += (_, _) => Ui.Run(RequestTokens);
    }

    private DispatcherTimer? changedTimer;

    public string Text
    {
        get => Editor.Text;
        set => Editor.Document.Text = value;
    }

    public void FocusEditor()
    {
        Editor.Focus();
        Keyboard.Focus(Editor.TextArea);
    }

    private void ApplySettings()
    {
        var font = Settings.EditorFont;
        if (font.Length > 0) Editor.FontFamily = new FontFamily(font + ", Cascadia Mono, Consolas, Microsoft YaHei UI");
        else Editor.SetResourceReference(TextEditor.FontFamilyProperty, TK.MonoFont);
        Editor.FontSize = Settings.EditorFontSize;
        Editor.Options.IndentationSize = Math.Max(1, Settings.TabSize);
        Editor.Options.ConvertTabsToSpaces = true;
        Editor.WordWrap = Settings.WordWrap;
        Editor.ShowLineNumbers = Settings.LineNumbers;
        placeholder.Margin = new Thickness(Settings.LineNumbers ? 52 : 8, 4, 0, 0);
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
        Editor.TextArea.Caret.CaretBrush = Theme.BrushOf(Theme.Text);
        Editor.TextArea.TextView.CurrentLineBackground = Theme.BrushOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.045 : 0.035));
        Editor.TextArea.TextView.CurrentLineBorder = new Pen(Brushes.Transparent, 0);
        Editor.TextArea.TextView.LinkTextForegroundBrush = Theme.BrushOf(Theme.Accent);
        colorizer.ResetBrushes();
    }

    // ================= 着色 =================

    private async Task RequestTokens()
    {
        if (Core.State != Core.Phase.Ready) return;
        var v = version;
        var text = Editor.Document.Text;
        var p = Json.O("language", QueryLanguage, "text", text);
        if (text.Length > 200_000)
        {
            // 大文档只请求可见区域上下各 200 行
            var view = Editor.TextArea.TextView;
            var first = view.VisualLines.Count > 0 ? view.VisualLines[0].FirstDocumentLine.LineNumber : 1;
            var last = view.VisualLines.Count > 0 ? view.VisualLines[view.VisualLines.Count - 1].LastDocumentLine.LineNumber : 1;
            var fromLine = Editor.Document.GetLineByNumber(Math.Max(1, first - 200));
            var toLine = Editor.Document.GetLineByNumber(Math.Min(Editor.Document.LineCount, last + 200));
            p["from"] = fromLine.Offset;
            p["to"] = toLine.EndOffset;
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

    /// <summary>某个位置的词法类型（括号匹配跳过字符串、注释）</summary>
    public string TokenTypeAt(int offset) => colorizer.TypeAt(offset);

    // ================= 执行范围 =================

    /// <summary>要执行的文本：有选中内容用选中的；否则 all=true 时全部，false 时光标所在语句（lang.statement_at）</summary>
    public async Task<(string Text, int Start, int End)> RunTarget(bool all)
    {
        var doc = Editor.Document;
        if (!all && Editor.SelectionLength > 0) return (Editor.SelectedText, Editor.SelectionStart, Editor.SelectionStart + Editor.SelectionLength);
        if (all) return (doc.Text, 0, doc.TextLength);
        try
        {
            var r = await Core.Obj("lang.statement_at", Json.O("language", QueryLanguage, "text", doc.Text, "pos", Editor.CaretOffset));
            // 光标附近没有语句（只有空白与注释）：什么也不执行（§8.8）
            if (r.Has("found") && !r.Bool("found")) return ("", 0, 0);
            var s = Math.Max(0, Math.Min(doc.TextLength, r.Int("start")));
            var e = Math.Max(s, Math.Min(doc.TextLength, r.Int("end", doc.TextLength)));
            return (doc.GetText(s, e - s), s, e);
        }
        catch (Exception ex)
        {
            // 认不出当前语句时不执行（绝不退回成执行整个文档）
            Log.Error("lang.statement_at 失败：" + ex.Message);
            Toast.Error(L.T("win.console.noStatement") + " · " + Errors.Text(ex));
            return ("", 0, 0);
        }
    }

    /// <summary>短暂标出刚执行的范围</summary>
    public void Flash(int start, int end)
    {
        marks.Flash(start, end);
    }

    /// <summary>标出出错的范围（下次修改时清除）</summary>
    public void MarkError(int start, int end) => marks.Error(start, end);

    // ================= 格式化、注释 =================

    public async Task Format()
    {
        var doc = Editor.Document;
        var hasSel = Editor.SelectionLength > 0;
        var start = hasSel ? Editor.SelectionStart : 0;
        var len = hasSel ? Editor.SelectionLength : doc.TextLength;
        var src = doc.GetText(start, len);
        if (src.Trim().Length == 0) return;
        var v = version;
        var r = await Core.Obj("lang.format", Json.O("language", QueryLanguage, "text", src));
        if (v != version) return;
        var outText = r.Str("text", src);
        if (outText == src) return;
        doc.Replace(start, len, outText);
        if (hasSel) Editor.Select(start, outText.Length);
    }

    private string CommentPrefix => QueryLanguage.StartsWith("sql", StringComparison.Ordinal) ? "-- " : QueryLanguage is "redis" or "es" ? "# " : "// ";

    public void ToggleComment()
    {
        var doc = Editor.Document;
        var startLine = doc.GetLineByOffset(Editor.SelectionStart);
        var endLine = doc.GetLineByOffset(Editor.SelectionStart + Editor.SelectionLength);
        if (Editor.SelectionLength > 0 && endLine.Offset == Editor.SelectionStart + Editor.SelectionLength && endLine.LineNumber > startLine.LineNumber)
            endLine = endLine.PreviousLine;
        var prefix = CommentPrefix;
        var trimmed = prefix.TrimEnd();
        var lines = new List<DocumentLine>();
        for (var l = startLine; l != null && l.LineNumber <= endLine.LineNumber; l = l.NextLine) lines.Add(l);
        var nonEmpty = lines.Where(l => doc.GetText(l).Trim().Length > 0).ToList();
        if (nonEmpty.Count == 0) return;
        var allCommented = nonEmpty.All(l => doc.GetText(l).TrimStart().StartsWith(trimmed, StringComparison.Ordinal));
        var indent = nonEmpty.Min(l => doc.GetText(l).Length - doc.GetText(l).TrimStart().Length);
        doc.BeginUpdate();
        try
        {
            foreach (var l in Enumerable.Reverse(nonEmpty))
            {
                var t = doc.GetText(l);
                if (allCommented)
                {
                    var i = t.IndexOf(trimmed, StringComparison.Ordinal);
                    var n = t.Length > i + trimmed.Length && t[i + trimmed.Length] == ' ' ? trimmed.Length + 1 : trimmed.Length;
                    doc.Remove(l.Offset + i, n);
                }
                else doc.Insert(l.Offset + indent, prefix);
            }
        }
        finally { doc.EndUpdate(); }
    }

    public void ShowFind(bool replace) => find.Open(replace, Editor.SelectedText);

    // ================= 补全 =================

    private void OnTextEntered(object sender, TextCompositionEventArgs e)
    {
        if (e.Text.Length == 0 || completion != null) return;
        var ch = e.Text[0];
        if (char.IsLetterOrDigit(ch) || ch is '_' or '.' or '$' or '`' or '"')
        {
            completeTimer.Stop();
            completeTimer.Start();
        }
    }

    public async Task Complete(bool explicitly)
    {
        if (ConnectionId.Length == 0 || Core.State != Core.Phase.Ready) return;
        var v = version;
        var caret = Editor.CaretOffset;
        JObj r;
        try
        {
            var p = Json.O("server", Server, "connection_id", ConnectionId, "db", Db, "language", QueryLanguage, "text", Editor.Document.Text, "pos", caret, "explicit", explicitly);
            if (Catalog.Length > 0) p["catalog"] = Catalog;
            r = await Core.Obj("lang.complete", p);
        }
        catch (Exception e)
        {
            Log.Error("lang.complete 失败：" + e.Message);
            return;
        }
        if (v != version || caret != Editor.CaretOffset) return;
        var items = r.ArrOrEmpty("items").Objs().ToList();
        if (items.Count == 0) return;
        completion?.Close();
        var from = Math.Max(0, Math.Min(caret, r.Int("from", caret)));
        var w = new CompletionWindow(Editor.TextArea) { StartOffset = from, EndOffset = caret, CloseWhenCaretAtBeginning = true, CloseAutomatically = true };
        StyleCompletion(w);
        var data = w.CompletionList.CompletionData;
        for (var i = 0; i < items.Count; i++) data.Add(new CompletionItem(items[i], items.Count - i));
        w.Closed += (_, _) => { if (completion == w) completion = null; };
        completion = w;
        w.Show();
        if (!explicitly && from == caret) w.CompletionList.SelectedItem = null;
    }

    private static void StyleCompletion(CompletionWindow w)
    {
        w.SetResourceReference(Window.BackgroundProperty, TK.Elevated);
        w.SetResourceReference(Window.BorderBrushProperty, TK.Border);
        w.SetResourceReference(Window.ForegroundProperty, TK.Text);
        w.BorderThickness = new Thickness(1);
        w.Width = 380;
        w.MaxHeight = 320;
        w.CompletionList.ListBox.SetResourceReference(ListBox.ForegroundProperty, TK.Text);
        w.CompletionList.ListBox.Padding = new Thickness(0, 3, 0, 3);
        w.CompletionList.ListBox.BorderThickness = new Thickness(0);
    }

    // ================= 快捷键 =================

    private void OnKey(object sender, KeyEventArgs e)
    {
        var ctrl = Keyboard.Modifiers.HasFlag(ModifierKeys.Control);
        var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
        var alt = Keyboard.Modifiers.HasFlag(ModifierKeys.Alt);
        var key = e.Key == Key.System ? e.SystemKey : e.Key;
        if (ctrl && key == Key.Enter)
        {
            e.Handled = true;
            completion?.Close();
            RunRequested?.Invoke(shift);
        }
        else if (ctrl && key == Key.Space)
        {
            e.Handled = true;
            Ui.Run(() => Complete(true));
        }
        else if (ctrl && shift && key == Key.F)
        {
            e.Handled = true;
            Ui.Run(Format);
        }
        else if (ctrl && alt && key == Key.L)
        {
            e.Handled = true;
            Ui.Run(Format);
        }
        else if (ctrl && !shift && key == Key.F)
        {
            e.Handled = true;
            ShowFind(false);
        }
        else if (ctrl && key == Key.H)
        {
            e.Handled = true;
            ShowFind(true);
        }
        else if (ctrl && key is Key.OemQuestion or Key.Divide)
        {
            e.Handled = true;
            ToggleComment();
        }
        else if (ctrl && key == Key.S)
        {
            e.Handled = true;
            SaveRequested?.Invoke();
        }
        else if (key == Key.F3)
        {
            e.Handled = true;
            find.Next(!shift);
        }
        else if (key == Key.Escape && find.IsOpen)
        {
            e.Handled = true;
            find.Close();
        }
    }

    // ================= 词法着色 =================

    private sealed class TokenColorizer : DocumentColorizingTransformer
    {
        private int[] starts = Array.Empty<int>();
        private int[] lens = Array.Empty<int>();
        private string[] types = Array.Empty<string>();
        private readonly Dictionary<string, Brush> brushes = new();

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
            // 只请求了一段时，段外的旧着色保留
            if (from > 0 || to < int.MaxValue)
                for (var i = 0; i < starts.Length; i++)
                    if (starts[i] + lens[i] <= from) { s.Add(starts[i]); l.Add(lens[i]); t.Add(types[i]); }
            foreach (var item in tokens)
            {
                if (item is not JArr a || a.Count < 3) continue;
                s.Add((int)Json.AsNumber(a[0]));
                l.Add((int)Json.AsNumber(a[1]));
                t.Add(Json.AsString(a[2]));
            }
            if (from > 0 || to < int.MaxValue)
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
                var e = a + lens[i];
                if (e <= offset) { s.Add(a); l.Add(lens[i]); t.Add(types[i]); }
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
            // 起点有序但终点不一定有序（极少见的重叠）：往前多看几个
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
                var italic = type == "comment";
                var bold = type is "keyword" or "command";
                try
                {
                    ChangeLinePart(a, e, el =>
                    {
                        el.TextRunProperties.SetForegroundBrush(brush);
                        if (italic) el.TextRunProperties.SetTypeface(new Typeface(el.TextRunProperties.Typeface.FontFamily, FontStyles.Italic, FontWeights.Normal, FontStretches.Normal));
                        else if (bold && Theme.Dark == false) el.TextRunProperties.SetTypeface(new Typeface(el.TextRunProperties.Typeface.FontFamily, FontStyles.Normal, FontWeights.SemiBold, FontStretches.Normal));
                    });
                }
                catch (ArgumentOutOfRangeException) { }
            }
        }
    }

    // ================= 括号匹配 =================

    private sealed class BracketRenderer : IBackgroundRenderer
    {
        private readonly SqlEditor ed;
        public BracketRenderer(SqlEditor ed) { this.ed = ed; }
        public KnownLayer Layer => KnownLayer.Selection;

        public void Draw(TextView textView, DrawingContext dc)
        {
            var doc = ed.Editor.Document;
            var caret = ed.Editor.CaretOffset;
            (int A, int B)? pair = null;
            foreach (var at in new[] { caret - 1, caret })
            {
                if (at < 0 || at >= doc.TextLength) continue;
                var ch = doc.GetCharAt(at);
                if ("()[]{}".IndexOf(ch) < 0) continue;
                var type = ed.TokenTypeAt(at);
                if (type is "string" or "comment" or "quoted_ident") continue;
                var m = Match(doc, at, ch);
                if (m >= 0) { pair = (at, m); break; }
            }
            if (pair == null) return;
            var brush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.28));
            var pen = new Pen(Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.7)), 1);
            foreach (var off in new[] { pair.Value.A, pair.Value.B })
            {
                var b = new BackgroundGeometryBuilder { CornerRadius = 1 };
                b.AddSegment(textView, new TextSegment { StartOffset = off, Length = 1 });
                if (b.CreateGeometry() is { } g) dc.DrawGeometry(brush, pen, g);
            }
        }

        private int Match(TextDocument doc, int at, char ch)
        {
            const string open = "([{", close = ")]}";
            var dir = open.IndexOf(ch) >= 0 ? 1 : -1;
            var mine = ch;
            var other = dir == 1 ? close[open.IndexOf(ch)] : open[close.IndexOf(ch)];
            var depth = 0;
            var limit = 200_000;
            for (var i = at; i >= 0 && i < doc.TextLength && limit-- > 0; i += dir)
            {
                var c = doc.GetCharAt(i);
                if (c != mine && c != other) continue;
                var type = ed.TokenTypeAt(i);
                if (type is "string" or "comment" or "quoted_ident") continue;
                if (c == mine) depth++;
                else if (--depth == 0) return i;
            }
            return -1;
        }
    }

    // ================= 标记（刚执行的语句、出错位置、查找结果） =================

    private sealed class MarkRenderer : IBackgroundRenderer
    {
        private readonly SqlEditor ed;
        private (int S, int E)? flash;
        private (int S, int E)? error;
        public List<(int S, int L)> Found = new();
        public (int S, int L)? Current;
        public MarkRenderer(SqlEditor ed) { this.ed = ed; }
        public KnownLayer Layer => KnownLayer.Background;

        public void Flash(int s, int e)
        {
            flash = (s, e);
            ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
            Ui.After(700, () =>
            {
                flash = null;
                ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
            });
        }

        public void Error(int s, int e)
        {
            error = (s, e);
            ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
        }

        public void Clear()
        {
            if (error == null) return;
            error = null;
            ed.Editor.TextArea.TextView.InvalidateLayer(Layer);
        }

        public void Invalidate() => ed.Editor.TextArea.TextView.InvalidateLayer(Layer);

        public void Draw(TextView textView, DrawingContext dc)
        {
            var len = ed.Editor.Document.TextLength;
            void Seg(int s, int l, Brush b, Pen? pen = null)
            {
                if (s < 0 || l <= 0 || s + l > len) return;
                var builder = new BackgroundGeometryBuilder { CornerRadius = 2, AlignToWholePixels = true };
                builder.AddSegment(textView, new TextSegment { StartOffset = s, Length = l });
                if (builder.CreateGeometry() is { } g) dc.DrawGeometry(b, pen, g);
            }
            if (flash is { } f) Seg(f.S, f.E - f.S, Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.16)));
            if (error is { } er) Seg(er.S, er.E - er.S, Theme.BrushOf(Colors2.WithAlpha(Theme.Danger, 0.12)));
            var vis = textView.VisualLines;
            if (vis.Count == 0) return;
            var first = vis[0].FirstDocumentLine.Offset;
            var last = vis[vis.Count - 1].LastDocumentLine.EndOffset;
            var hit = Theme.BrushOf(Colors2.WithAlpha(Theme.Warning, 0.3));
            foreach (var (s, l) in Found)
            {
                if (s + l < first || s > last) continue;
                Seg(s, l, hit);
            }
            if (Current is { } c) Seg(c.S, c.L, Theme.BrushOf(Colors2.WithAlpha(Theme.Warning, 0.55)), Theme.PenOf(Theme.Warning, 1));
        }
    }

    // ================= 补全项 =================

    private sealed class CompletionItem : ICompletionData
    {
        private readonly JObj o;

        public CompletionItem(JObj o, double priority)
        {
            this.o = o;
            Priority = priority;
        }

        public ImageSource? Image => null;
        public string Text => o.Str("label");
        public double Priority { get; }
        public object Description => o.Str("detail");

        public object Content
        {
            get
            {
                var kind = o.Str("kind");
                var icon = kind switch
                {
                    "table" => "table", "view" => "view", "column" => "column", "keyword" => "hash", "function" => "function",
                    "database" or "schema" => "database", "alias" => "at", "collection" => "table", "field" => "column",
                    "command" => "terminal", "index" => "index", _ => "dot",
                };
                var detail = K.Faint(o.Str("detail"), 11);
                detail.MaxWidth = 170;
                var row = K.Row(6, K.Icon(icon, 13, TK.Text3), K.Grow(K.Text(Text, 12, TK.Text)), detail);
                row.Height = 22;
                return row;
            }
        }

        public void Complete(TextArea textArea, ISegment completionSegment, EventArgs insertionRequestEventArgs)
        {
            var insert = o.Has("insert") ? o.Str("insert") : Text;
            textArea.Document.Replace(completionSegment, insert);
        }
    }

    // ================= 查找替换 =================

    private sealed class FindBar : Border
    {
        private readonly SqlEditor ed;
        private readonly Field findBox = new("", "");
        private readonly Field replaceBox = new("", "");
        private readonly CheckBox matchCase, regex, word;
        private readonly FrameworkElement replaceRow;
        private readonly TextBlock count;
        public bool IsOpen => Visibility == Visibility.Visible;

        public FindBar(SqlEditor ed)
        {
            this.ed = ed;
            Visibility = Visibility.Collapsed;
            Padding = new Thickness(8, 6, 8, 6);
            BorderThickness = new Thickness(0, 0, 0, 1);
            SetResourceReference(BackgroundProperty, TK.BgAlt);
            SetResourceReference(BorderBrushProperty, TK.Border);
            findBox.Placeholder = L.T("win.find.find");
            replaceBox.Placeholder = L.T("win.find.replace");
            matchCase = K.Check("Aa", false, _ => Search());
            regex = K.Check(".*", false, _ => Search());
            word = K.Check(L.T("win.find.word"), false, _ => Search());
            K.Tip(matchCase, L.T("win.find.matchCase"));
            K.Tip(regex, L.T("win.find.regex"));
            count = K.Faint("");
            findBox.Changed += _ => Search();
            findBox.Box.PreviewKeyDown += (_, e) =>
            {
                if (e.Key == Key.Enter) { e.Handled = true; Next(!Keyboard.Modifiers.HasFlag(ModifierKeys.Shift)); }
                else if (e.Key == Key.Escape) { e.Handled = true; Close(); }
            };
            replaceBox.Box.PreviewKeyDown += (_, e) =>
            {
                if (e.Key == Key.Enter) { e.Handled = true; ReplaceOne(); }
                else if (e.Key == Key.Escape) { e.Handled = true; Close(); }
            };
            var row1 = K.Row(6, K.Width(findBox, 240), K.IconButton("arrow-up", L.T("win.find.prev"), () => Next(false), 14),
                K.IconButton("arrow-down", L.T("win.find.next"), () => Next(true), 14), matchCase, word, regex, count, K.Spacer(),
                K.IconButton("close", L.T("common.close"), Close, 13));
            replaceRow = K.Row(6, K.Width(replaceBox, 240), K.Button(L.T("win.find.replaceOne"), ReplaceOne, kind: BtnKind.Ghost),
                K.Button(L.T("win.find.replaceAll"), ReplaceAll, kind: BtnKind.Ghost));
            Child = K.Col(6, row1, replaceRow);
        }

        public void Open(bool replace, string initial)
        {
            Visibility = Visibility.Visible;
            replaceRow.Visibility = replace ? Visibility.Visible : Visibility.Collapsed;
            if (initial.Length > 0 && initial.IndexOf('\n') < 0) findBox.Text = initial;
            findBox.FocusInput();
            Search();
        }

        public void Close()
        {
            Visibility = Visibility.Collapsed;
            ed.marks.Found.Clear();
            ed.marks.Current = null;
            ed.marks.Invalidate();
            ed.FocusEditor();
        }

        private Regex? Pattern()
        {
            var q = findBox.Text;
            if (q.Length == 0) return null;
            var p = regex.IsChecked == true ? q : Regex.Escape(q);
            if (word.IsChecked == true) p = @"\b" + p + @"\b";
            try { return new Regex(p, (matchCase.IsChecked == true ? RegexOptions.None : RegexOptions.IgnoreCase) | RegexOptions.Multiline, TimeSpan.FromSeconds(1)); }
            catch { return null; }
        }

        private void Search()
        {
            var found = ed.marks.Found;
            found.Clear();
            ed.marks.Current = null;
            var re = Pattern();
            if (re != null)
            {
                try
                {
                    foreach (Match m in re.Matches(ed.Editor.Document.Text))
                    {
                        if (m.Length == 0) continue;
                        found.Add((m.Index, m.Length));
                        if (found.Count >= 5000) break;
                    }
                }
                catch (RegexMatchTimeoutException) { }
            }
            count.Text = findBox.Text.Length == 0 ? "" : L.T("win.find.count", "n", found.Count);
            ed.marks.Invalidate();
        }

        public void Next(bool forward)
        {
            if (!IsOpen) { Open(false, ed.Editor.SelectedText); return; }
            Search();
            var found = ed.marks.Found;
            if (found.Count == 0) return;
            var caret = ed.Editor.CaretOffset;
            (int S, int L) pick;
            if (forward) pick = found.FirstOrDefault(f => f.S >= caret) is var a && a.L > 0 ? a : found[0];
            else
            {
                var start = ed.Editor.SelectionLength > 0 ? ed.Editor.SelectionStart : caret;
                pick = found.LastOrDefault(f => f.S + f.L < start + (ed.Editor.SelectionLength > 0 ? 0 : 1) && f.S < start) is var b && b.L > 0 ? b : found[found.Count - 1];
            }
            ed.marks.Current = pick;
            ed.Editor.Select(pick.S, pick.L);
            ed.Editor.CaretOffset = forward ? pick.S + pick.L : pick.S;
            ed.Editor.ScrollTo(ed.Editor.Document.GetLineByOffset(pick.S).LineNumber, 0);
            ed.marks.Invalidate();
        }

        private void ReplaceOne()
        {
            var re = Pattern();
            if (re == null) return;
            var sel = ed.Editor.SelectedText;
            if (sel.Length > 0 && re.Match(sel) is { Success: true } m && m.Index == 0 && m.Length == sel.Length)
                ed.Editor.Document.Replace(ed.Editor.SelectionStart, ed.Editor.SelectionLength, regex.IsChecked == true ? m.Result(replaceBox.Text) : replaceBox.Text);
            Next(true);
        }

        private void ReplaceAll()
        {
            var re = Pattern();
            if (re == null) return;
            var text = ed.Editor.Document.Text;
            var outText = regex.IsChecked == true ? re.Replace(text, replaceBox.Text) : re.Replace(text, _ => replaceBox.Text);
            if (outText != text) ed.Editor.Document.Replace(0, text.Length, outText);
            Search();
        }
    }
}
