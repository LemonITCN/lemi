using System.Windows;
using System.Windows.Media;

namespace Lemi;

/// <summary>
/// 表格等自绘控件用的单行文字排版：直接生成 GlyphRun（比每格 FormattedText 快一个数量级），
/// 主字体缺字时按顺序在后备字体里找（中文、日文、符号），超宽时截断加省略号。按字符串缓存排版结果。
/// </summary>
internal sealed class GlyphText
{
    internal sealed class Run
    {
        public GlyphTypeface Face = null!;
        public ushort[] Glyphs = Array.Empty<ushort>();
        public double[] Advances = Array.Empty<double>();
        public double Width;
    }

    internal sealed class Layout
    {
        public Run[] Runs = Array.Empty<Run>();
        public double Width;
    }

    private static readonly string[] FallbackFamilies =
    {
        "Microsoft YaHei UI", "Microsoft YaHei", "Microsoft JhengHei UI", "Yu Gothic UI", "Malgun Gothic", "SimSun",
        "Segoe UI Symbol", "Segoe UI Emoji", "Nirmala UI", "Ebrima", "Leelawadee UI", "Gadugi", "Javanese Text", "Segoe UI Historic",
    };

    private readonly GlyphTypeface primary;
    private readonly List<GlyphTypeface> fallbacks = new();
    private readonly Dictionary<string, Layout> cache = new(StringComparer.Ordinal);
    private readonly Dictionary<int, GlyphTypeface> faceOf = new();
    public readonly double Size;
    public readonly double Ascent;
    public readonly double LineHeight;
    private readonly Layout ellipsis;

    private static readonly Dictionary<(string, double, bool, bool), GlyphText> Shared = new();

    /// <summary>共享实例（同字体、字号、粗细、斜体只建一个）</summary>
    public static GlyphText Get(FontFamily family, double size, bool bold = false, bool italic = false)
    {
        var key = (family.Source, size, bold, italic);
        if (!Shared.TryGetValue(key, out var g))
        {
            g = new GlyphText(family, size, bold, italic);
            Shared[key] = g;
        }
        return g;
    }

    private GlyphText(FontFamily family, double size, bool bold, bool italic)
    {
        Size = size;
        var weight = bold ? FontWeights.SemiBold : FontWeights.Normal;
        var style = italic ? FontStyles.Italic : FontStyles.Normal;
        GlyphTypeface? p = null;
        foreach (var name in family.Source.Split(','))
        {
            var tf = new Typeface(new FontFamily(name.Trim()), style, weight, FontStretches.Normal);
            if (tf.TryGetGlyphTypeface(out var gt)) { p = gt; break; }
        }
        if (p == null && !new Typeface(new FontFamily("Segoe UI"), style, weight, FontStretches.Normal).TryGetGlyphTypeface(out p))
            new Typeface(new FontFamily("Arial"), style, weight, FontStretches.Normal).TryGetGlyphTypeface(out p);
        primary = p!;
        foreach (var name in FallbackFamilies)
        {
            var tf = new Typeface(new FontFamily(name), style, weight, FontStretches.Normal);
            if (tf.TryGetGlyphTypeface(out var gt) && gt != primary) fallbacks.Add(gt);
        }
        Ascent = primary.Baseline * size;
        LineHeight = primary.Height * size;
        ellipsis = Build("…");
    }

    public Layout Measure(string s)
    {
        if (cache.TryGetValue(s, out var l)) return l;
        l = Build(s);
        if (cache.Count > 30000) cache.Clear();
        cache[s] = l;
        return l;
    }

    public double Width(string s) => Measure(s).Width;

    private GlyphTypeface FaceFor(int cp)
    {
        if (primary.CharacterToGlyphMap.ContainsKey(cp)) return primary;
        if (faceOf.TryGetValue(cp, out var f)) return f;
        f = primary;
        foreach (var fb in fallbacks)
        {
            if (fb.CharacterToGlyphMap.ContainsKey(cp)) { f = fb; break; }
        }
        faceOf[cp] = f;
        return f;
    }

    private Layout Build(string s)
    {
        var runs = new List<Run>();
        GlyphTypeface? cur = null;
        var glyphs = new List<ushort>();
        var adv = new List<double>();
        double total = 0;
        void Flush()
        {
            if (cur == null || glyphs.Count == 0) return;
            var w = adv.Sum();
            runs.Add(new Run { Face = cur, Glyphs = glyphs.ToArray(), Advances = adv.ToArray(), Width = w });
            total += w;
            glyphs.Clear();
            adv.Clear();
        }
        for (var i = 0; i < s.Length; i++)
        {
            int cp = s[i];
            if (char.IsHighSurrogate(s[i]) && i + 1 < s.Length && char.IsLowSurrogate(s[i + 1]))
            {
                cp = char.ConvertToUtf32(s[i], s[i + 1]);
                i++;
            }
            if (cp == '\t') cp = ' ';
            else if (cp < 32) cp = 0xB7; // 控制字符显示成中点
            var face = FaceFor(cp);
            if (face != cur)
            {
                Flush();
                cur = face;
            }
            face.CharacterToGlyphMap.TryGetValue(cp, out var g);
            glyphs.Add(g);
            adv.Add(face.AdvanceWidths[g] * Size);
        }
        Flush();
        return new Layout { Runs = runs.ToArray(), Width = total };
    }

    /// <summary>画一行文字：x 为左边，baseline 为基线；超过 maxWidth 截断并画省略号</summary>
    public void Draw(DrawingContext dc, Layout l, double x, double baseline, double maxWidth, Brush brush, double pixelsPerDip)
    {
        if (l.Runs.Length == 0 || maxWidth <= 0) return;
        var fits = l.Width <= maxWidth + 0.01;
        var limit = fits ? double.MaxValue : maxWidth - ellipsis.Width;
        var pos = x;
        foreach (var r in l.Runs)
        {
            var n = r.Glyphs.Length;
            if (!fits)
            {
                // 这一段里还能放下几个字形
                double w = 0;
                var k = 0;
                while (k < n && pos - x + w + r.Advances[k] <= limit)
                {
                    w += r.Advances[k];
                    k++;
                }
                if (k < n)
                {
                    if (k > 0) DrawRun(dc, r, 0, k, pos, baseline, brush, pixelsPerDip);
                    pos += w;
                    if (pos - x + ellipsis.Width <= maxWidth + 0.5) DrawRun(dc, ellipsis.Runs[0], 0, ellipsis.Runs[0].Glyphs.Length, pos, baseline, brush, pixelsPerDip);
                    return;
                }
            }
            DrawRun(dc, r, 0, n, pos, baseline, brush, pixelsPerDip);
            pos += r.Width;
        }
    }

    private void DrawRun(DrawingContext dc, Run r, int start, int count, double x, double baseline, Brush brush, double ppd)
    {
        if (count <= 0) return;
        IList<ushort> g = start == 0 && count == r.Glyphs.Length ? r.Glyphs : new ArraySegment<ushort>(r.Glyphs, start, count);
        IList<double> a = start == 0 && count == r.Advances.Length ? r.Advances : new ArraySegment<double>(r.Advances, start, count);
        try
        {
            var run = new GlyphRun(r.Face, 0, false, Size, (float)ppd, g, new Point(x, baseline), a, null, null, null, null, null, null);
            dc.DrawGlyphRun(brush, run);
        }
        catch (Exception e) { Log.Error("绘制文字失败：" + e.Message); }
    }
}
