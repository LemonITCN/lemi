using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Media;

namespace Lemi;

/// <summary>
/// 报告打印（导出 PDF 走系统打印，用户可选 Microsoft Print to PDF；docs/desktop.md §8.10）：按快照原生排版成 FlowDocument 分页打印。
/// 纸面固定用浅色（同网页版导出的打印样式，深色主题下打印出来也是白底深字）：正文 Markdown（md.parse）、图表（render.chart）与图（render.mermaid）
/// 按浅色主题出绘制指令、画成矢量图，结果表是可以跨页的表格（截断时注明只列出前 N 行），引用不到的显示「图表缺失 / 表格缺失 / 图缺失」。
/// </summary>
internal static class ReportPrinter
{
    private const double PageMargin = 56;
    private static readonly Brush Ink = Br("#2b2b2a"), Muted = Br("#64635f"), FaintInk = Br("#9a9994"), Rule = Br("#dcdbd6"),
        CodeBg = Br("#f5f4f2"), CodeInk = Br("#c4554d"), HeadBg = Br("#f6f6f4"), MissingInk = Br("#d44c47");

    private static Brush Br(string hex)
    {
        var b = new SolidColorBrush(Colors2.Parse(hex));
        b.Freeze();
        return b;
    }

    private sealed class Ctx
    {
        public JObj Snap = new();
        public double Width, MaxHeight;
    }

    /// <summary>选打印机（或 Microsoft Print to PDF）后排版并打印</summary>
    public static async Task Print(JObj report)
    {
        var dlg = new PrintDialog { UserPageRangeEnabled = false };
        if (dlg.ShowDialog() != true) return;
        var pageW = dlg.PrintableAreaWidth > 100 ? dlg.PrintableAreaWidth : 816;
        var pageH = dlg.PrintableAreaHeight > 100 ? dlg.PrintableAreaHeight : 1056;
        var doc = await Build(report, Math.Max(240, pageW - PageMargin * 2), Math.Max(240, pageH - PageMargin * 2 - 48));
        doc.PageWidth = pageW;
        doc.PageHeight = pageH;
        doc.PagePadding = new Thickness(PageMargin);
        doc.ColumnWidth = double.PositiveInfinity;
        doc.ColumnGap = 0;
        var title = report.Str("title");
        dlg.PrintDocument(((IDocumentPaginatorSource)doc).DocumentPaginator, title.Length > 0 ? title : "Lemi");
    }

    /// <summary>报告 → 打印用的 FlowDocument（width 为版心宽度，maxHeight 为图的最大高度，免得一张图超过一页）</summary>
    public static async Task<FlowDocument> Build(JObj report, double width, double maxHeight)
    {
        var doc = new FlowDocument
        {
            FontFamily = Theme.UiFont, FontSize = 13.5, Foreground = Ink, Background = Brushes.White, TextAlignment = TextAlignment.Left, PagePadding = new Thickness(0),
        };
        doc.Blocks.Add(new Paragraph(new Run(report.Str("title"))) { FontSize = 24, FontWeight = FontWeights.SemiBold, Margin = new Thickness(0, 0, 0, 4) });
        var updated = report.Num("updated_at");
        if (updated > 0)
        {
            var t = DateTimeOffset.FromUnixTimeMilliseconds((long)updated).ToLocalTime().ToString("yyyy-MM-dd HH:mm:ss", System.Globalization.CultureInfo.InvariantCulture);
            doc.Blocks.Add(new Paragraph(new Run(t)) { FontSize = 11.5, Foreground = FaintInk, Margin = new Thickness(0, 0, 0, 20) });
        }
        var body = report.Str("body");
        if (body.Trim().Length == 0) return doc;
        var parsed = await Core.Obj("md.parse", Json.O("text", body, "lang_tokens", true));
        var ctx = new Ctx { Snap = report.ObjOrEmpty("snapshot"), Width = width, MaxHeight = maxHeight };
        foreach (var b in parsed.ArrOrEmpty("blocks").Objs())
        {
            var block = await BlockOf(b, ctx, 0);
            if (block != null) doc.Blocks.Add(block);
        }
        return doc;
    }

    private static async Task<Block?> BlockOf(JObj b, Ctx ctx, int depth)
    {
        switch (b.Str("t"))
        {
            case "h":
            {
                var level = Math.Max(1, Math.Min(6, b.Int("level", 1)));
                var size = level switch { 1 => 20, 2 => 17.5, 3 => 15.5, _ => 14 };
                var p = new Paragraph { FontSize = size, FontWeight = FontWeights.SemiBold, Margin = new Thickness(0, level <= 2 ? 16 : 12, 0, 6), KeepWithNext = true };
                AddInlines(p.Inlines, b.ArrOrEmpty("inl"));
                return p;
            }
            case "p":
            {
                var p = new Paragraph { Margin = new Thickness(0, 0, 0, 9) };
                AddInlines(p.Inlines, b.ArrOrEmpty("inl"));
                return p;
            }
            case "code":
                return Code(b.Str("lang"), b.Str("text"), b.ArrOrEmpty("tokens"));
            case "mermaid":
                return await Mermaid(b.Str("code"), "", ctx);
            case "lemi":
                return await Lemi(b, ctx);
            case "ul":
            case "ol":
            {
                var ordered = b.Str("t") == "ol";
                var list = new List
                {
                    MarkerStyle = ordered ? TextMarkerStyle.Decimal : depth % 2 == 0 ? TextMarkerStyle.Disc : TextMarkerStyle.Circle,
                    Margin = new Thickness(0, 0, 0, 9), Padding = new Thickness(24, 0, 0, 0), MarkerOffset = 6,
                };
                if (ordered) list.StartIndex = Math.Max(1, b.Int("start", 1));
                foreach (var item in b.ArrOrEmpty("items").Objs())
                {
                    var li = new ListItem();
                    var first = true;
                    foreach (var child in item.ArrOrEmpty("blocks").Objs())
                    {
                        var cb = await BlockOf(child, ctx, depth + 1);
                        if (cb == null) continue;
                        cb.Margin = new Thickness(0, 0, 0, 2);
                        if (first && item["checked"] is bool done && cb is Paragraph para)
                        {
                            // 任务列表：画一个小勾选框（不用符号字符，免得被字体替换成彩色图形）
                            var box = new Border
                            {
                                Width = 11, Height = 11, BorderBrush = Ink, BorderThickness = new Thickness(1), CornerRadius = new CornerRadius(2), Margin = new Thickness(0, 0, 6, 0),
                                Child = done ? new IconView("check", 9) { Foreground = Ink, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center } : null,
                            };
                            var mark = new InlineUIContainer(box) { BaselineAlignment = BaselineAlignment.Center };
                            if (para.Inlines.FirstInline is { } fi) para.Inlines.InsertBefore(fi, mark);
                            else para.Inlines.Add(mark);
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
                var s = new Section
                {
                    Margin = new Thickness(0, 0, 0, 9), Padding = new Thickness(12, 2, 0, 2), BorderBrush = Rule, BorderThickness = new Thickness(3, 0, 0, 0), Foreground = Muted,
                };
                foreach (var child in b.ArrOrEmpty("blocks").Objs())
                {
                    var cb = await BlockOf(child, ctx, depth + 1);
                    if (cb != null) s.Blocks.Add(cb);
                }
                if (s.Blocks.LastBlock is { } last) last.Margin = new Thickness(0);
                return s;
            }
            case "table":
                return MarkdownTable(b);
            case "hr":
                return new BlockUIContainer(new Border { Height = 1, Background = Rule }) { Margin = new Thickness(0, 8, 0, 8) };
        }
        return null;
    }

    private static void AddInlines(InlineCollection target, JArr inls)
    {
        foreach (var i in inls.Objs())
            if (InlineOf(i) is { } inline) target.Add(inline);
    }

    private static Inline? InlineOf(JObj i)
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
                return new Run(i.Str("s")) { FontFamily = Theme.MonoFont, FontSize = 12, Background = CodeBg, Foreground = CodeInk };
            case "a":
            {
                // 打印时链接与正文同色（同网页版打印样式）
                var s = new Span();
                AddInlines(s.Inlines, i.ArrOrEmpty("inl"));
                return s;
            }
            case "br": return new LineBreak();
        }
        return null;
    }

    /// <summary>代码块：等宽、浅灰底，按核心给的词法记号用浅色主题的语法色</summary>
    private static Block Code(string lang, string text, JArr tokens)
    {
        text = text.Replace("\r", "");
        var p = new Paragraph
        {
            FontFamily = Theme.MonoFont, FontSize = 11.5, Background = CodeBg, Foreground = Ink, Padding = new Thickness(10, 8, 10, 8),
            Margin = new Thickness(0, 2, 0, 10), BorderBrush = Rule, BorderThickness = new Thickness(1),
        };
        void Add(string s, Brush? fg, bool italic)
        {
            var lines = s.Split('\n');
            for (var k = 0; k < lines.Length; k++)
            {
                if (k > 0) p.Inlines.Add(new LineBreak());
                if (lines[k].Length == 0) continue;
                var r = new Run(lines[k]);
                if (fg != null) r.Foreground = fg;
                if (italic) r.FontStyle = FontStyles.Italic;
                p.Inlines.Add(r);
            }
        }
        var pos = 0;
        foreach (var t in tokens)
        {
            if (t is not JArr a || a.Count < 3) continue;
            var s = (int)Json.AsNumber(a[0]);
            var l = (int)Json.AsNumber(a[1]);
            if (s < pos || s >= text.Length) continue;
            if (s > pos) Add(text.Substring(pos, s - pos), null, false);
            l = Math.Min(l, text.Length - s);
            var type = Json.AsString(a[2]);
            Add(text.Substring(s, l), Syntax(type), type == "comment");
            pos = s + l;
        }
        if (pos < text.Length) Add(text.Substring(pos), null, false);
        return p;
    }

    private static readonly Dictionary<string, Brush> SyntaxBrushes = new()
    {
        ["keyword"] = Br("#a626a4"), ["command"] = Br("#a626a4"), ["function"] = Br("#795e26"), ["type"] = Br("#267f99"), ["string"] = Br("#a31515"),
        ["number"] = Br("#098658"), ["comment"] = Br("#8a8a85"), ["quoted_ident"] = Br("#001080"), ["field"] = Br("#001080"), ["variable"] = Br("#0070c1"),
        ["error"] = Br("#d44c47"),
    };

    private static Brush? Syntax(string type) => SyntaxBrushes.TryGetValue(type, out var b) ? b : null;

    // ---------- 表格 ----------

    private static Table NewTable(int cols, double fontSize)
    {
        var t = new Table { CellSpacing = 0, BorderBrush = Rule, BorderThickness = new Thickness(1, 1, 0, 0), Margin = new Thickness(0, 2, 0, 10), FontSize = fontSize };
        for (var c = 0; c < Math.Max(1, cols); c++) t.Columns.Add(new TableColumn());
        return t;
    }

    private static TableCell Cell(Paragraph content, bool header, TextAlignment align)
    {
        content.Margin = new Thickness(0);
        var c = new TableCell(content) { BorderBrush = Rule, BorderThickness = new Thickness(0, 0, 1, 1), Padding = new Thickness(6, 3, 6, 3), TextAlignment = align };
        if (header)
        {
            c.FontWeight = FontWeights.SemiBold;
            c.Background = HeadBg;
        }
        return c;
    }

    private static Block MarkdownTable(JObj b)
    {
        var align = b.Strs("align");
        var head = b.ArrOrEmpty("head");
        var rows = b.ArrOrEmpty("rows").Select(x => x as JArr ?? new JArr()).ToList();
        var cols = Math.Max(head.Count, rows.Count == 0 ? 0 : rows.Max(r => r.Count));
        var t = NewTable(cols, 12);
        TextAlignment Align(int c) => c < align.Count ? align[c] switch { "c" => TextAlignment.Center, "r" => TextAlignment.Right, _ => TextAlignment.Left } : TextAlignment.Left;
        Paragraph Para(JArr? inl)
        {
            var p = new Paragraph();
            if (inl != null) AddInlines(p.Inlines, inl);
            return p;
        }
        var hg = new TableRowGroup();
        var hr = new TableRow();
        for (var c = 0; c < cols; c++) hr.Cells.Add(Cell(Para(c < head.Count ? head[c] as JArr : null), true, Align(c)));
        hg.Rows.Add(hr);
        t.RowGroups.Add(hg);
        var bg = new TableRowGroup();
        foreach (var r in rows)
        {
            var tr = new TableRow();
            for (var c = 0; c < cols; c++) tr.Cells.Add(Cell(Para(c < r.Count ? r[c] as JArr : null), false, Align(c)));
            bg.Rows.Add(tr);
        }
        t.RowGroups.Add(bg);
        return t;
    }

    /// <summary>结果表（lemi-table 的快照）：说明、表格（单元格文字同网页版 cellText），截断时注明只列出前 N 行</summary>
    private static Block ResultTable(JObj v, string caption)
    {
        var s = new Section { Margin = new Thickness(0, 4, 0, 10) };
        if (caption.Trim().Length > 0) s.Blocks.Add(new Paragraph(new Run(caption)) { Foreground = Muted, FontSize = 12.5, Margin = new Thickness(0, 0, 0, 4), KeepWithNext = true });
        var columns = v.ArrOrEmpty("columns").Select(c => c as JObj ?? Json.O("name", Json.AsString(c))).ToList();
        var rows = v.ArrOrEmpty("rows").Select(x => x as JArr ?? new JArr()).ToList();
        var t = NewTable(columns.Count, 10.5);
        t.Margin = new Thickness(0);
        var numeric = columns.Select(c => c.Str("kind") is "int" or "decimal" or "float" or "year").ToList();
        var hg = new TableRowGroup();
        var hr = new TableRow();
        foreach (var c in columns) hr.Cells.Add(Cell(new Paragraph(new Run(c.Str("name"))), true, TextAlignment.Left));
        hg.Rows.Add(hr);
        t.RowGroups.Add(hg);
        var bg = new TableRowGroup();
        foreach (var r in rows)
        {
            var tr = new TableRow();
            for (var c = 0; c < columns.Count; c++)
            {
                var value = c < r.Count ? r[c] : null;
                var para = new Paragraph(new Run(ReportsModule.CellText(value)));
                if (value == null) para.Foreground = FaintInk;
                tr.Cells.Add(Cell(para, false, numeric[c] ? TextAlignment.Right : TextAlignment.Left));
            }
            bg.Rows.Add(tr);
        }
        t.RowGroups.Add(bg);
        s.Blocks.Add(t);
        if (v.Bool("truncated")) s.Blocks.Add(new Paragraph(new Run(L.T("reports.firstRows", "n", rows.Count))) { FontSize = 11, Foreground = FaintInk, Margin = new Thickness(0, 4, 0, 0) });
        return s;
    }

    // ---------- 图表与图 ----------

    private static async Task<Block?> Lemi(JObj b, Ctx ctx)
    {
        var id = b.Str("id");
        var caption = b.Str("caption");
        switch (b.Str("kind"))
        {
            case "chart":
            {
                var v = ctx.Snap.ObjOrEmpty("charts").Obj(id);
                if (v == null) return Missing(L.T("reports.missingChart"));
                return await Chart(v, caption.Length > 0 ? caption : v.Str("title"), ctx);
            }
            case "diagram":
            {
                var v = ctx.Snap.ObjOrEmpty("diagrams").Obj(id);
                if (v == null) return Missing(L.T("reports.missingDiagram"));
                return await Mermaid(v.Str("code"), caption.Length > 0 ? caption : v.Str("title"), ctx);
            }
            case "table":
            {
                var v = ctx.Snap.ObjOrEmpty("tables").Obj(id);
                if (v == null) return Missing(L.T("reports.missingTable"));
                return ResultTable(v, caption);
            }
        }
        return null;
    }

    private static Block Missing(string text) => new Paragraph(new Run(text))
    {
        Foreground = MissingInk, FontSize = 12.5, BorderBrush = MissingInk, BorderThickness = new Thickness(1), Padding = new Thickness(10, 6, 10, 6), Margin = new Thickness(0, 4, 0, 10),
    };

    /// <summary>图表：与网页版导出一样按 760×380 出图（版心更窄时按版心等比缩小）</summary>
    private static async Task<Block> Chart(JObj v, string caption, Ctx ctx)
    {
        var w = Math.Min(760, ctx.Width);
        try
        {
            JObj r;
            if (v.Str("kind") == "mermaid") r = await Core.Obj("render.mermaid", Json.O("code", v.Str("code"), "theme", "light", "max_width", w));
            else r = await Core.Obj("render.chart", Json.O("chart", v, "width", w, "height", Math.Round(w / 2), "theme", "light"));
            if (r.Obj("scene") is { } scene) return Figure(scene, caption, ctx);
        }
        catch (Exception e) { Log.Error("打印报告：画图表失败：" + e.Message); }
        return Missing(L.T("reports.missingChart"));
    }

    /// <summary>Mermaid 图；语法错误或画不出来时打印源码（同网页版导出）</summary>
    private static async Task<Block> Mermaid(string code, string caption, Ctx ctx)
    {
        try
        {
            var r = await Core.Obj("render.mermaid", Json.O("code", code, "theme", "light", "max_width", ctx.Width));
            if (r.Obj("error") == null && r.Obj("scene") is { } scene) return Figure(scene, caption, ctx);
        }
        catch (Exception e) { Log.Error("打印报告：画 Mermaid 图失败：" + e.Message); }
        return Code("mermaid", code, new JArr());
    }

    /// <summary>绘制指令 → 矢量图（白底；放不下时等比缩小到版心宽度、最大高度）＋说明</summary>
    private static Block Figure(JObj scene, string caption, Ctx ctx)
    {
        var w = Math.Max(1, scene.Num("w"));
        var h = Math.Max(1, scene.Num("h"));
        var group = new DrawingGroup();
        using (var dc = group.Open())
        {
            var rect = new Rect(0, 0, w, h);
            dc.PushClip(new RectangleGeometry(rect));
            dc.DrawRectangle(Brushes.White, null, rect);
            SceneView.Paint(dc, scene);
            dc.Pop();
        }
        group.Freeze();
        var s = Math.Min(1, Math.Min(ctx.Width / w, ctx.MaxHeight / h));
        var panel = new StackPanel();
        panel.Children.Add(new Image { Source = new DrawingImage(group), Width = w * s, Height = h * s, Stretch = Stretch.Fill, HorizontalAlignment = HorizontalAlignment.Center });
        if (caption.Trim().Length > 0)
            panel.Children.Add(new TextBlock { Text = caption, Foreground = Muted, FontSize = 12, TextAlignment = TextAlignment.Center, TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 4, 0, 0) });
        return new BlockUIContainer(panel) { Margin = new Thickness(0, 6, 0, 12) };
    }
}
