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
/// 单行查询片段输入框（表格页的 WHERE / ORDER BY）：着色与补全照样走核心 lang.tokens / lang.complete，
/// 请求时在前面拼上「SELECT * FROM 表 WHERE」这样的前缀，让核心知道上下文（补全列名），返回的位置再减去前缀长度。
/// </summary>
internal sealed class SqlLine : Border
{
    public readonly TextEditor Editor = new();
    private readonly TextBlock placeholder;
    private readonly Colorizer colorizer = new();
    private readonly DispatcherTimer tokenTimer, completeTimer;
    private CompletionWindow? completion;
    private int version;
    public string QueryLanguage = "sql:mysql";
    public string Server = "local", ConnectionId = "", Db = "", Catalog = "";
    /// <summary>补全与着色用的前缀（例如 SELECT * FROM `t` WHERE ）</summary>
    public Func<string> Prefix = () => "";
    public event Action? Submitted;

    public SqlLine(string text, string placeholderText)
    {
        CornerRadius = new CornerRadius(0, 4, 4, 0);
        Editor.Text = text;
        Editor.HorizontalScrollBarVisibility = ScrollBarVisibility.Hidden;
        Editor.VerticalScrollBarVisibility = ScrollBarVisibility.Disabled;
        Editor.ShowLineNumbers = false;
        Editor.WordWrap = false;
        Editor.Options.HighlightCurrentLine = false;
        Editor.Options.EnableHyperlinks = false;
        Editor.Options.EnableEmailHyperlinks = false;
        Editor.Padding = new Thickness(6, 4, 6, 0);
        Editor.FontSize = 12;
        Editor.SetResourceReference(TextEditor.FontFamilyProperty, TK.MonoFont);
        Editor.TextArea.TextView.LineTransformers.Add(colorizer);
        Editor.TextArea.PreviewKeyDown += OnKey;
        Editor.TextArea.TextEntered += (_, e) =>
        {
            if (e.Text.Length > 0 && (char.IsLetterOrDigit(e.Text[0]) || e.Text[0] is '_' or '.' or '`' or '"'))
            {
                completeTimer!.Stop();
                completeTimer.Start();
            }
        };
        placeholder = K.Text(placeholderText, 12, TK.Text3);
        placeholder.IsHitTestVisible = false;
        placeholder.Margin = new Thickness(8, 0, 0, 0);
        var g = new Grid();
        g.Children.Add(Editor);
        g.Children.Add(placeholder);
        Child = g;
        tokenTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(30) };
        tokenTimer.Tick += (_, _) => { tokenTimer.Stop(); Ui.Run(Tokens); };
        completeTimer = new DispatcherTimer(DispatcherPriority.Background, Ui.Dispatcher) { Interval = TimeSpan.FromMilliseconds(140) };
        completeTimer.Tick += (_, _) => { completeTimer.Stop(); Ui.Run(() => Complete(false)); };
        Editor.Document.Changed += (_, _) =>
        {
            version++;
            // 单行：粘贴进来的换行改成空格
            if (Editor.Text.IndexOf('\n') >= 0 || Editor.Text.IndexOf('\r') >= 0)
                Ui.Post(() => { var t = Editor.Text.Replace("\r\n", " ").Replace('\n', ' ').Replace('\r', ' '); if (t != Editor.Text) Editor.Text = t; });
            placeholder.Visibility = Editor.Document.TextLength == 0 ? Visibility.Visible : Visibility.Collapsed;
            tokenTimer.Stop();
            tokenTimer.Start();
        };
        placeholder.Visibility = text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
        ApplyTheme();
        Theme.Changed.Watch(this, ApplyTheme);
        Loaded += (_, _) => Ui.Run(Tokens);
    }

    public string Text
    {
        get => Editor.Text;
        set => Editor.Document.Text = value;
    }

    private void ApplyTheme()
    {
        Editor.Background = Brushes.Transparent;
        Editor.Foreground = Theme.BrushOf(Theme.Text);
        Editor.TextArea.SelectionBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, 0.3));
        Editor.TextArea.SelectionForeground = null;
        Editor.TextArea.SelectionBorder = null;
        Editor.TextArea.Caret.CaretBrush = Theme.BrushOf(Theme.Text);
        Editor.TextArea.TextView.Redraw();
    }

    private void OnKey(object sender, KeyEventArgs e)
    {
        if (e.Key == Key.Enter)
        {
            if (completion != null) return;
            e.Handled = true;
            Submitted?.Invoke();
        }
        else if (e.Key == Key.Space && Keyboard.Modifiers.HasFlag(ModifierKeys.Control))
        {
            e.Handled = true;
            Ui.Run(() => Complete(true));
        }
    }

    private async Task Tokens()
    {
        if (Core.State != Core.Phase.Ready) return;
        var v = version;
        var prefix = Prefix();
        try
        {
            var r = await Core.Obj("lang.tokens", Json.O("language", QueryLanguage, "text", prefix + Editor.Text));
            if (v != version) return;
            colorizer.Set(r.ArrOrEmpty("tokens"), prefix.Length);
            Editor.TextArea.TextView.Redraw();
        }
        catch { }
    }

    private async Task Complete(bool explicitly)
    {
        if (ConnectionId.Length == 0 || Core.State != Core.Phase.Ready) return;
        var v = version;
        var prefix = Prefix();
        var caret = Editor.CaretOffset;
        try
        {
            var p = Json.O("server", Server, "connection_id", ConnectionId, "db", Db, "language", QueryLanguage, "text", prefix + Editor.Text, "pos", prefix.Length + caret, "explicit", explicitly);
            if (Catalog.Length > 0) p["catalog"] = Catalog;
            var r = await Core.Obj("lang.complete", p);
            if (v != version || caret != Editor.CaretOffset) return;
            var items = r.ArrOrEmpty("items").Objs().ToList();
            if (items.Count == 0) return;
            completion?.Close();
            var from = Math.Max(0, Math.Min(caret, r.Int("from", prefix.Length + caret) - prefix.Length));
            var w = new CompletionWindow(Editor.TextArea) { StartOffset = from, EndOffset = caret, CloseAutomatically = true };
            w.SetResourceReference(Window.BackgroundProperty, TK.Elevated);
            w.SetResourceReference(Window.BorderBrushProperty, TK.Border);
            w.BorderThickness = new Thickness(1);
            w.Width = 320;
            for (var i = 0; i < items.Count; i++) w.CompletionList.CompletionData.Add(new Item(items[i], items.Count - i));
            w.Closed += (_, _) => { if (completion == w) completion = null; };
            completion = w;
            w.Show();
        }
        catch { }
    }

    private sealed class Item : ICompletionData
    {
        private readonly JObj o;
        public Item(JObj o, double p) { this.o = o; Priority = p; }
        public ImageSource? Image => null;
        public string Text => o.Str("label");
        public object Content => K.Row(6, K.Text(Text, 12, TK.Text), K.Spacer(), K.Faint(o.Str("detail"), 11));
        public object Description => o.Str("detail");
        public double Priority { get; }
        public void Complete(TextArea textArea, ISegment segment, EventArgs e) => textArea.Document.Replace(segment, o.Has("insert") ? o.Str("insert") : Text);
    }

    private sealed class Colorizer : DocumentColorizingTransformer
    {
        private readonly List<(int S, int L, string T)> tokens = new();

        public void Set(JArr arr, int shift)
        {
            tokens.Clear();
            foreach (var t in arr)
            {
                if (t is not JArr a || a.Count < 3) continue;
                var s = (int)Json.AsNumber(a[0]) - shift;
                var l = (int)Json.AsNumber(a[1]);
                if (s + l <= 0) continue;
                if (s < 0) { l += s; s = 0; }
                tokens.Add((s, l, Json.AsString(a[2])));
            }
        }

        protected override void ColorizeLine(DocumentLine line)
        {
            foreach (var (s, l, t) in tokens)
            {
                var a = Math.Max(line.Offset, s);
                var e = Math.Min(line.EndOffset, s + l);
                if (e <= a || t is "ident" or "punct" or "operator") continue;
                var brush = Theme.BrushOf(Theme.Syntax(t));
                try { ChangeLinePart(a, e, el => el.TextRunProperties.SetForegroundBrush(brush)); }
                catch (ArgumentOutOfRangeException) { }
            }
        }
    }
}
