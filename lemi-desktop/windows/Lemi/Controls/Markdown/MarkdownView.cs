using System.Diagnostics;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// Markdown 原生渲染（docs/desktop.md §8.7）：核心 md.parse 给出块与行内元素，这里排成 FlowDocument（可选中复制）。
/// 段落、标题、列表（含任务列表）、引用、代码块（核心给的词法着色）、表格、分隔线；mermaid 块用 render.mermaid 画，
/// lemi 引用块（图表 / 结果表 / 图）由所在页面提供的工厂嵌入。流式输出时约 100 ms 节流重排，半截的 lemi 引用块先不画。
/// </summary>
internal sealed class MarkdownView : Border
{
    private readonly RichTextBox box;
    private JArr? blocks;
    private string pending = "";
    private string? rendered;
    private bool busy;
    public double BaseSize = 13;
    public string Server = "local";
    /// <summary>lemi 引用块的界面（kind：chart / table / diagram）</summary>
    public Func<JObj, FrameworkElement?>? LemiBlock;

    public MarkdownView()
    {
        box = new RichTextBox
        {
            IsReadOnly = true, IsDocumentEnabled = true, BorderThickness = new Thickness(0), Background = Brushes.Transparent, Padding = new Thickness(0),
            IsReadOnlyCaretVisible = false, FocusVisualStyle = null, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled, MinHeight = 0,
        };
        box.Template = PlainTemplate();
        box.SetResourceReference(RichTextBox.ForegroundProperty, TK.Text);
        box.SetResourceReference(RichTextBox.SelectionBrushProperty, TK.Accent);
        Child = box;
        Theme.Changed.Watch(this, () => { if (blocks != null) Build(blocks); });
    }

    private static ControlTemplate? plainTemplate;

    private static ControlTemplate PlainTemplate()
    {
        if (plainTemplate != null) return plainTemplate;
        var t = new ControlTemplate(typeof(RichTextBox));
        var sv = new FrameworkElementFactory(typeof(ScrollViewer), "PART_ContentHost");
        sv.SetValue(ScrollViewer.FocusableProperty, false);
        sv.SetValue(ScrollViewer.HorizontalScrollBarVisibilityProperty, ScrollBarVisibility.Disabled);
        sv.SetValue(ScrollViewer.VerticalScrollBarVisibilityProperty, ScrollBarVisibility.Disabled);
        t.VisualTree = sv;
        t.Seal();
        plainTemplate = t;
        return t;
    }

    /// <summary>设置正文（节流：上一次解析还没回来时只记下最新文本）</summary>
    public void SetMarkdown(string text)
    {
        pending = StripPartialLemi(text);
        if (busy || pending == rendered) return;
        Ui.Run(Pump);
    }

    private async Task Pump()
    {
        busy = true;
        try
        {
            while (pending != rendered)
            {
                var text = pending;
                try
                {
                    var r = await Core.Obj("md.parse", Json.O("text", text, "lang_tokens", true));
                    rendered = text;
                    blocks = r.ArrOrEmpty("blocks");
                    Build(blocks);
                }
                catch (Exception e)
                {
                    rendered = text;
                    Log.Error("md.parse 失败：" + e.Message);
                    ShowPlain(text);
                }
                await Task.Delay(100);
            }
        }
        finally { busy = false; }
    }

    /// <summary>流式输出时末尾还没写完的 ```lemi-… 引用块先不渲染（同网页版）</summary>
    private static string StripPartialLemi(string text)
    {
        var idx = text.LastIndexOf("```lemi-", StringComparison.Ordinal);
        if (idx < 0) return text;
        var after = text.Substring(idx + 3);
        var lineEnd = after.IndexOf('\n');
        if (lineEnd < 0) return text.Substring(0, idx);
        var rest = after.Substring(lineEnd + 1);
        // 单行引用块 ```lemi-chart <id>``` 已闭合；多行的要等到结束的 ```
        if (after.Substring(0, lineEnd).TrimEnd().EndsWith("```", StringComparison.Ordinal)) return text;
        return rest.Contains("```") ? text : text.Substring(0, idx);
    }

    private void ShowPlain(string text)
    {
        var doc = NewDoc();
        doc.Blocks.Add(new Paragraph(new Run(text)));
        box.Document = doc;
    }

    private FlowDocument NewDoc()
    {
        var doc = new FlowDocument { PagePadding = new Thickness(0), FontSize = BaseSize, TextAlignment = TextAlignment.Left, LineHeight = double.NaN };
        doc.SetResourceReference(FlowDocument.FontFamilyProperty, TK.UiFont);
        doc.SetResourceReference(FlowDocument.ForegroundProperty, TK.Text);
        return doc;
    }

    public void SetBlocks(JArr b)
    {
        blocks = b;
        Build(b);
    }

    private void Build(JArr list)
    {
        var doc = NewDoc();
        foreach (var b in list.Objs())
        {
            var block = BlockOf(b, 0);
            if (block != null) doc.Blocks.Add(block);
        }
        // 最后一块不要下边距
        if (doc.Blocks.LastBlock is { } last) last.Margin = new Thickness(last.Margin.Left, last.Margin.Top, last.Margin.Right, 0);
        box.Document = doc;
    }

    private Block? BlockOf(JObj b, int depth)
    {
        switch (b.Str("t"))
        {
            case "h":
            {
                var level = Math.Max(1, Math.Min(6, b.Int("level", 1)));
                var size = level switch { 1 => BaseSize + 6, 2 => BaseSize + 4, 3 => BaseSize + 2, 4 => BaseSize + 1, _ => BaseSize };
                var p = new Paragraph { FontSize = size, FontWeight = FontWeights.SemiBold, Margin = new Thickness(0, level <= 2 ? 10 : 6, 0, 6) };
                AddInlines(p.Inlines, b.ArrOrEmpty("inl"));
                return p;
            }
            case "p":
            {
                var p = new Paragraph { Margin = new Thickness(0, 0, 0, 8) };
                AddInlines(p.Inlines, b.ArrOrEmpty("inl"));
                return p;
            }
            case "code":
                return new BlockUIContainer(CodeBlock(b.Str("lang"), b.Str("text"), b.ArrOrEmpty("tokens"))) { Margin = new Thickness(0, 2, 0, 10) };
            case "mermaid":
                return new BlockUIContainer(new DiagramBlock(Server, null, b.Str("code"))) { Margin = new Thickness(0, 2, 0, 10) };
            case "lemi":
            {
                var el = LemiBlock?.Invoke(b);
                return el == null ? null : new BlockUIContainer(el) { Margin = new Thickness(0, 2, 0, 10) };
            }
            case "ul":
            case "ol":
            {
                var list = new List
                {
                    MarkerStyle = b.Str("t") == "ol" ? TextMarkerStyle.Decimal : depth % 2 == 0 ? TextMarkerStyle.Disc : TextMarkerStyle.Circle,
                    Margin = new Thickness(0, 0, 0, 8), Padding = new Thickness(22, 0, 0, 0), MarkerOffset = 6,
                };
                if (b.Str("t") == "ol") list.StartIndex = Math.Max(1, b.Int("start", 1));
                foreach (var item in b.ArrOrEmpty("items").Objs())
                {
                    var li = new ListItem();
                    var first = true;
                    foreach (var child in item.ArrOrEmpty("blocks").Objs())
                    {
                        var cb = BlockOf(child, depth + 1);
                        if (cb == null) continue;
                        cb.Margin = new Thickness(0, 0, 0, 2);
                        if (first && item["checked"] is bool done && cb is Paragraph para)
                        {
                            var mark = new CheckBox { IsChecked = done, IsEnabled = false, Margin = new Thickness(0, 0, 5, -2) };
                            para.Inlines.InsertBefore(para.Inlines.FirstInline, new InlineUIContainer(mark) { BaselineAlignment = BaselineAlignment.Center });
                            list.MarkerStyle = TextMarkerStyle.None;
                        }
                        li.Blocks.Add(cb);
                        first = false;
                    }
                    list.ListItems.Add(li);
                }
                return list;
            }
            case "quote":
            {
                var s = new Section { Margin = new Thickness(0, 0, 0, 8), Padding = new Thickness(12, 2, 0, 2), BorderThickness = new Thickness(3, 0, 0, 0) };
                s.SetResourceReference(Section.BorderBrushProperty, TK.BorderStrong);
                s.SetResourceReference(Section.ForegroundProperty, TK.Text2);
                foreach (var child in b.ArrOrEmpty("blocks").Objs())
                {
                    var cb = BlockOf(child, depth + 1);
                    if (cb != null) s.Blocks.Add(cb);
                }
                if (s.Blocks.LastBlock is { } lb) lb.Margin = new Thickness(0);
                return s;
            }
            case "table":
                return new BlockUIContainer(TableBlock(b)) { Margin = new Thickness(0, 2, 0, 10) };
            case "hr":
            {
                var line = K.HLine(TK.Border);
                line.Margin = new Thickness(0, 6, 0, 6);
                return new BlockUIContainer(line);
            }
        }
        return null;
    }

    private void AddInlines(InlineCollection target, JArr inls)
    {
        foreach (var i in inls.Objs())
        {
            var inline = InlineOf(i);
            if (inline != null) target.Add(inline);
        }
    }

    private Inline? InlineOf(JObj i)
    {
        switch (i.Str("t"))
        {
            case "text": return new Run(i.Str("s"));
            case "b":
            {
                var s = new Bold();
                AddInlines(s.Inlines, i.ArrOrEmpty("inl"));
                return s;
            }
            case "i":
            {
                var s = new Italic();
                AddInlines(s.Inlines, i.ArrOrEmpty("inl"));
                return s;
            }
            case "del":
            {
                var s = new Span { TextDecorations = TextDecorations.Strikethrough };
                AddInlines(s.Inlines, i.ArrOrEmpty("inl"));
                return s;
            }
            case "code":
            {
                var r = new Run(i.Str("s")) { FontSize = BaseSize - 0.5 };
                r.SetResourceReference(Run.FontFamilyProperty, TK.MonoFont);
                r.SetResourceReference(Run.BackgroundProperty, TK.CodeBg);
                return r;
            }
            case "a":
            {
                var href = i.Str("href");
                var link = new Hyperlink { Cursor = System.Windows.Input.Cursors.Hand };
                link.SetResourceReference(Hyperlink.ForegroundProperty, TK.Accent);
                AddInlines(link.Inlines, i.ArrOrEmpty("inl"));
                if (Uri.TryCreate(href, UriKind.Absolute, out var uri) && (uri.Scheme is "http" or "https" or "mailto"))
                {
                    link.NavigateUri = uri;
                    link.ToolTip = href;
                    link.RequestNavigate += (_, e) =>
                    {
                        try { Process.Start(new ProcessStartInfo(e.Uri.AbsoluteUri) { UseShellExecute = true }); }
                        catch (Exception ex) { Toast.Error(ex.Message); }
                        e.Handled = true;
                    };
                }
                return link;
            }
            case "br": return new LineBreak();
        }
        return null;
    }

    /// <summary>代码块：语言标签、复制按钮、核心给的词法着色、横向滚动</summary>
    public static FrameworkElement CodeBlock(string lang, string text, JArr tokens, double fontSize = 12)
    {
        var tb = new TextBlock { FontSize = fontSize, TextWrapping = TextWrapping.NoWrap, Margin = new Thickness(12, 4, 12, 10) };
        tb.SetResourceReference(TextBlock.FontFamilyProperty, TK.MonoFont);
        tb.SetResourceReference(TextBlock.ForegroundProperty, TK.Text);
        var pos = 0;
        foreach (var t in tokens)
        {
            if (t is not JArr a || a.Count < 3) continue;
            var s = (int)Json.AsNumber(a[0]);
            var l = (int)Json.AsNumber(a[1]);
            if (s < pos || s >= text.Length) continue;
            if (s > pos) tb.Inlines.Add(new Run(text.Substring(pos, s - pos)));
            l = Math.Min(l, text.Length - s);
            var type = Json.AsString(a[2]);
            var run = new Run(text.Substring(s, l));
            if (type is not ("ident" or "punct" or "operator")) run.Foreground = Theme.BrushOf(Theme.Syntax(type));
            if (type == "comment") run.FontStyle = FontStyles.Italic;
            tb.Inlines.Add(run);
            pos = s + l;
        }
        if (pos < text.Length) tb.Inlines.Add(new Run(text.Substring(pos)));
        var copy = K.IconButton("copy", L.T("common.copy"), () =>
        {
            if (Clipboard2.SetText(text)) Toast.Success(L.T("common.copied"));
        }, 13, 22);
        var head = K.Row(6, K.Faint(lang.Length > 0 ? lang : "text", 11), K.Spacer(), copy);
        head.Margin = new Thickness(12, 4, 6, 0);
        var sv = new ScrollViewer { Content = tb, HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled, Focusable = false };
        return K.Box(K.Col(0, head, sv), TK.CodeBg, 6);
    }

    private FrameworkElement TableBlock(JObj b)
    {
        var align = b.Strs("align");
        var g = new Grid();
        var head = b.ArrOrEmpty("head");
        var rows = b.ArrOrEmpty("rows").Select(x => x as JArr ?? new JArr()).ToList();
        var cols = Math.Max(head.Count, rows.Count == 0 ? 0 : rows.Max(r => r.Count));
        for (var c = 0; c < cols; c++) g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        void Cell(JArr? inl, int r, int c, bool header)
        {
            var tb = new TextBlock { Margin = new Thickness(10, 5, 10, 5), TextWrapping = TextWrapping.NoWrap, FontWeight = header ? FontWeights.SemiBold : FontWeights.Normal };
            if (inl != null) foreach (var x in inl.Objs()) if (InlineOf(x) is { } il) tb.Inlines.Add(il);
            tb.TextAlignment = c < align.Count ? align[c] switch { "c" => TextAlignment.Center, "r" => TextAlignment.Right, _ => TextAlignment.Left } : TextAlignment.Left;
            var cell = K.Box(tb, header ? TK.BgAlt : null, 0, TK.Border, null, new Thickness(c == 0 ? 1 : 0, r == 0 ? 1 : 0, 1, 1));
            Grid.SetRow(cell, r);
            Grid.SetColumn(cell, c);
            g.Children.Add(cell);
        }
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        for (var c = 0; c < cols; c++) Cell(c < head.Count ? head[c] as JArr : null, 0, c, true);
        for (var r = 0; r < rows.Count; r++)
        {
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            for (var c = 0; c < cols; c++) Cell(c < rows[r].Count ? rows[r][c] as JArr : null, r + 1, c, false);
        }
        var sv = new ScrollViewer { Content = g, HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled, Focusable = false };
        return sv;
    }
}
