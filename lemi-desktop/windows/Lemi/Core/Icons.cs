using System.Windows;
using System.Windows.Media;

namespace Lemi;

/// <summary>
/// 图标集（docs/desktop.md §8.2）：核心把网页版的 SVG 图标转成绝对坐标的路径命令（M L C Z），这里转成冻结的 StreamGeometry。
/// stroke：当前文字色描边，线宽 1.6（24 视窗）；fill：当前文字色填充；带 color 的部件用自己的颜色（数据库类型图标）。
/// </summary>
internal static class IconSet
{
    internal sealed class Part
    {
        public Geometry Geometry = Geometry.Empty;
        public bool Stroke;
        public bool Fill;
        public Color? Color;
        /// <summary>0~1，乘到颜色上</summary>
        public double Opacity = 1;
        /// <summary>虚线（24 视窗单位，随尺寸缩放）</summary>
        public double[]? Dash;
    }

    internal sealed class Icon
    {
        public double W = 24, H = 24;
        /// <summary>彩色图标的颜色（部件没写颜色时用）</summary>
        public Color? Color;
        public readonly List<Part> Parts = new();
    }

    private static Dictionary<string, Icon> icons = new(StringComparer.Ordinal);
    public static readonly HashSet<string> Missing = new(StringComparer.Ordinal);
    public static int Count => icons.Count;
    public static IEnumerable<string> Names => icons.Keys;

    public static void Load(JObj data)
    {
        var all = data.Obj("icons") ?? data;
        var m = new Dictionary<string, Icon>(StringComparer.Ordinal);
        foreach (var kv in all)
        {
            if (kv.Value is not JObj o) continue;
            try { m[kv.Key] = Parse(o); }
            catch (Exception e) { Log.Error($"图标 {kv.Key} 解析失败：{e.Message}"); }
        }
        icons = m;
    }

    public static Icon? Get(string name)
    {
        if (icons.TryGetValue(name, out var i)) return i;
        if (icons.Count > 0) lock (Missing) Missing.Add(name);
        return null;
    }

    public static bool Has(string name) => icons.ContainsKey(name);

    private static Icon Parse(JObj o)
    {
        var icon = new Icon { W = o.Num("w", 24), H = o.Num("h", 24) };
        if (o.Str("color").Length > 0) icon.Color = Colors2.Parse(o.Str("color"));
        foreach (var p in o.ArrOrEmpty("parts").Objs())
        {
            var part = new Part { Stroke = p.Bool("stroke"), Fill = p.Bool("fill"), Opacity = p.Has("opacity") ? Math.Max(0, Math.Min(1, p.Num("opacity", 1))) : 1 };
            if (!part.Stroke && !part.Fill) part.Stroke = true;
            var color = p.Str("color");
            if (color.Length > 0) part.Color = Colors2.Parse(color);
            if (p.Arr("dash") is { Count: > 0 } dash) part.Dash = dash.Select(x => Json.AsNumber(x)).ToArray();
            part.Geometry = PathCommands(p.ArrOrEmpty("d"), part.Fill);
            icon.Parts.Add(part);
        }
        return icon;
    }

    /// <summary>[["M",x,y],["L",x,y],["C",x1,y1,x2,y2,x,y],["Q",x1,y1,x,y],["Z"]] → 冻结的几何</summary>
    public static Geometry PathCommands(JArr cmds, bool filled)
    {
        var g = new StreamGeometry { FillRule = FillRule.Nonzero };
        using (var ctx = g.Open())
        {
            var open = false;
            Point start = default;
            foreach (var item in cmds)
            {
                if (item is not JArr c || c.Count == 0) continue;
                var op = Json.AsString(c[0]);
                double N(int i) => i < c.Count ? Json.AsNumber(c[i]) : 0;
                switch (op)
                {
                    case "M":
                        start = new Point(N(1), N(2));
                        ctx.BeginFigure(start, filled, false);
                        open = true;
                        break;
                    case "L":
                        if (!open) { ctx.BeginFigure(new Point(N(1), N(2)), filled, false); open = true; }
                        else ctx.LineTo(new Point(N(1), N(2)), true, true);
                        break;
                    case "C":
                        if (!open) { ctx.BeginFigure(new Point(N(5), N(6)), filled, false); open = true; }
                        else ctx.BezierTo(new Point(N(1), N(2)), new Point(N(3), N(4)), new Point(N(5), N(6)), true, true);
                        break;
                    case "Q":
                        if (!open) { ctx.BeginFigure(new Point(N(3), N(4)), filled, false); open = true; }
                        else ctx.QuadraticBezierTo(new Point(N(1), N(2)), new Point(N(3), N(4)), true, true);
                        break;
                    case "Z":
                        if (open) ctx.LineTo(start, true, true);
                        break;
                }
            }
        }
        g.Freeze();
        return g;
    }

    /// <summary>在 (x, y, size) 处画图标（自绘控件用）</summary>
    public static void Draw(DrawingContext dc, string name, Rect box, Brush brush, double strokeWidth = 1.6)
    {
        var icon = Get(name);
        if (icon == null) return;
        var s = Math.Min(box.Width / icon.W, box.Height / icon.H);
        var ox = box.X + (box.Width - icon.W * s) / 2;
        var oy = box.Y + (box.Height - icon.H * s) / 2;
        dc.PushTransform(new MatrixTransform(s, 0, 0, s, ox, oy));
        foreach (var p in icon.Parts)
        {
            // 颜色优先级：部件 color > 图标 color > 当前文字色（§8.2）
            var b = p.Color is { } c ? Theme.BrushOf(c) : icon.Color is { } ic ? Theme.BrushOf(ic) : brush;
            if (p.Opacity < 1) dc.PushOpacity(p.Opacity);
            if (p.Fill) dc.DrawGeometry(b, null, p.Geometry);
            if (p.Stroke)
            {
                var pen = Theme.IconPen(b, strokeWidth);
                if (p.Dash != null)
                {
                    pen = pen.Clone();
                    pen.DashStyle = new DashStyle(p.Dash.Select(d => d / Math.Max(0.1, strokeWidth)), 0);
                    pen.DashCap = PenLineCap.Flat;
                    pen.Freeze();
                }
                dc.DrawGeometry(null, pen, p.Geometry);
            }
            if (p.Opacity < 1) dc.Pop();
        }
        dc.Pop();
    }
}

/// <summary>颜色字符串解析：#rgb、#rrggbb、#rrggbbaa（CSS 顺序，透明度在最后）</summary>
internal static class Colors2
{
    public static Color Parse(string? s, Color? def = null)
    {
        if (string.IsNullOrEmpty(s)) return def ?? Colors.Transparent;
        var h = s!.Trim();
        if (h.StartsWith("#", StringComparison.Ordinal)) h = h.Substring(1);
        try
        {
            if (h.Length == 3) h = new string(new[] { h[0], h[0], h[1], h[1], h[2], h[2] });
            if (h.Length == 6)
            {
                var v = Convert.ToUInt32(h, 16);
                return Color.FromRgb((byte)(v >> 16), (byte)(v >> 8 & 0xff), (byte)(v & 0xff));
            }
            if (h.Length == 8)
            {
                var v = Convert.ToUInt32(h, 16);
                return Color.FromArgb((byte)(v & 0xff), (byte)(v >> 24), (byte)(v >> 16 & 0xff), (byte)(v >> 8 & 0xff));
            }
            if (s.StartsWith("rgb", StringComparison.OrdinalIgnoreCase))
            {
                var nums = s.Substring(s.IndexOf('(') + 1).TrimEnd(')').Split(',').Select(x => x.Trim()).ToArray();
                byte B(int i) => (byte)Math.Max(0, Math.Min(255, double.Parse(nums[i], System.Globalization.CultureInfo.InvariantCulture)));
                var a = nums.Length > 3 ? (byte)Math.Round(255 * double.Parse(nums[3], System.Globalization.CultureInfo.InvariantCulture)) : (byte)255;
                return Color.FromArgb(a, B(0), B(1), B(2));
            }
        }
        catch { }
        return def ?? Colors.Transparent;
    }

    public static Color WithAlpha(Color c, double a) => Color.FromArgb((byte)Math.Round(255 * Math.Max(0, Math.Min(1, a)) * c.A / 255.0), c.R, c.G, c.B);

    /// <summary>带透明度的颜色叠在不透明底色上的结果（颜色表里的边框、悬停等是半透明色）</summary>
    public static Color Over(Color c, Color under)
    {
        if (c.A == 255) return c;
        var a = c.A / 255.0;
        return Color.FromRgb((byte)Math.Round(c.R * a + under.R * (1 - a)), (byte)Math.Round(c.G * a + under.G * (1 - a)), (byte)Math.Round(c.B * a + under.B * (1 - a)));
    }

    public static Color Mix(Color a, Color b, double t) => Color.FromArgb(
        (byte)Math.Round(a.A + (b.A - a.A) * t), (byte)Math.Round(a.R + (b.R - a.R) * t), (byte)Math.Round(a.G + (b.G - a.G) * t), (byte)Math.Round(a.B + (b.B - a.B) * t));

    /// <summary>相对亮度（0 黑 – 1 白），决定强调色上的文字用深色还是白色</summary>
    public static double Luma(Color c) => (0.2126 * c.R + 0.7152 * c.G + 0.0722 * c.B) / 255.0;
}
