using System.Globalization;
using System.IO;
using System.Runtime.CompilerServices;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 绘制指令渲染（docs/desktop.md §8.4）：图表、Mermaid、ER 图等由核心排好版，这里用 DrawingContext 照着画。
/// rect / line / path（M L C Q Z）/ circle / text / group（裁剪、透明度、平移），线性渐变填充；坐标是逻辑像素，高分屏自动清晰。
/// 悬停显示 tips，点击执行 acts（原样交给所在页面带回下一次渲染请求），有 camera 的 3D 图拖动时以不超过 30 次/秒的频率请求新视角。
/// </summary>
internal sealed class SceneView : FrameworkElement
{
    private JObj? scene;
    private readonly List<(Rect Box, Geometry? Shape, int Tip, int Act, string Id)> hits = new();
    private readonly Popup tipPopup = new() { AllowsTransparency = true, Placement = PlacementMode.Relative, IsHitTestVisible = false };
    private int hoverTip = -1;
    /// <summary>按坐标轴提示（§8.4 axis_tips）里鼠标所在的分段；-1 为不在任何分段</summary>
    private int axisSeg = -1;

    /// <summary>宽度放不下时整体等比缩小（Mermaid 返回自然大小，§8.6）；不放大</summary>
    public bool FitWidth;
    /// <summary>按 id 平移的条目（ER 图拖动表格时）</summary>
    public readonly Dictionary<string, Vector> Offsets = new();
    /// <summary>替换掉没有 id 的顶层条目（ER 图拖动中用 render.erd_edges 的连线代替原连线）</summary>
    public JObj? EdgesOverride;
    public string? HighlightId;

    public event Action<JObj>? ActInvoked;
    public event Action<JObj>? CameraChanged;
    /// <summary>在有 id 的条目上按下鼠标（ER 图开始拖动表格）</summary>
    public Func<string, Point, bool>? IdPressed;

    public SceneView()
    {
        SnapsToDevicePixels = false;
        UseLayoutRounding = false;
        TextOptions.SetTextFormattingMode(this, TextFormattingMode.Ideal);
        Theme.Changed.Watch(this, InvalidateVisual);
        MouseLeave += (_, _) =>
        {
            HideTip();
            if (axisSeg >= 0)
            {
                axisSeg = -1;
                InvalidateVisual();
            }
        };
    }

    public JObj? Scene
    {
        get => scene;
        set
        {
            scene = value;
            BuildHits();
            InvalidateMeasure();
            InvalidateVisual();
        }
    }

    public double SceneWidth => scene?.Num("w") ?? 0;
    public double SceneHeight => scene?.Num("h") ?? 0;
    public JObj? Camera => scene?.Obj("camera");

    protected override Size MeasureOverride(Size available)
    {
        if (scene == null) return new Size(0, 0);
        var s = FitWidth && !double.IsInfinity(available.Width) && SceneWidth > available.Width && SceneWidth > 0 ? available.Width / SceneWidth : 1;
        return new Size(SceneWidth * s, SceneHeight * s);
    }

    /// <summary>当前缩放（FitWidth 时按实际宽度算）</summary>
    private double Scale => FitWidth && SceneWidth > 0 && ActualWidth > 0 && ActualWidth < SceneWidth ? ActualWidth / SceneWidth : 1;

    protected override void OnRender(DrawingContext dc)
    {
        if (scene == null) return;
        var s = Scale;
        if (s < 1) dc.PushTransform(new ScaleTransform(s, s));
        Paint(dc, scene, Offsets, EdgesOverride, HighlightId, VisualTreeHelper.GetDpi(this).PixelsPerDip);
        DrawAxisPointer(dc);
        if (s < 1) dc.Pop();
    }

    /// <summary>把整个场景画到 DrawingContext（导出 PNG 也用它）</summary>
    public static void Paint(DrawingContext dc, JObj scene, Dictionary<string, Vector>? offsets = null, JObj? edges = null, string? highlight = null, double ppd = 1)
    {
        var w = scene.Num("w");
        var h = scene.Num("h");
        var bg = scene.Str("bg");
        if (bg.Length > 0) dc.DrawRectangle(Theme.BrushOf(Colors2.Parse(bg)), null, new Rect(0, 0, w, h));
        DrawItems(dc, scene.ArrOrEmpty("items"), ppd, offsets, edges, highlight);
    }

    /// <summary>顶层条目；ER 图拖动中 id 为 __edges 的连线组换成 render.erd_edges 的结果（§8.6）</summary>
    private static void DrawItems(DrawingContext dc, JArr items, double ppd, Dictionary<string, Vector>? offsets, JObj? edges, string? highlight = null)
    {
        foreach (var it in items)
        {
            if (it is not JObj o) continue;
            var id = o.Str("id");
            if (edges != null && id == "__edges")
            {
                foreach (var e in edges.ArrOrEmpty("items"))
                    if (e is JObj eo) DrawItem(dc, eo, ppd);
                continue;
            }
            Vector off = default;
            var moved = id.Length > 0 && offsets != null && offsets.TryGetValue(id, out off);
            if (moved) dc.PushTransform(new TranslateTransform(off.X, off.Y));
            DrawItem(dc, o, ppd);
            if (highlight != null && id == highlight && Bounds(o) is { } hb)
                dc.DrawRoundedRectangle(null, new Pen(Theme.BrushOf(Theme.Accent), 2), Rect.Inflate(hb, 2, 2), 4, 4);
            if (moved) dc.Pop();
        }
    }

    private static void DrawItem(DrawingContext dc, JObj o, double ppd)
    {
        switch (o.Str("t"))
        {
            case "rect":
            {
                var r = new Rect(o.Num("x"), o.Num("y"), Math.Max(0, o.Num("w")), Math.Max(0, o.Num("h")));
                var rad = o.Num("r");
                dc.DrawRoundedRectangle(FillOf(o), PenOf(o), r, rad, rad);
                break;
            }
            case "line":
            {
                var pen = PenOf(o) ?? new Pen(Theme.BrushOf(Theme.Text), 1);
                dc.DrawLine(pen, new Point(o.Num("x1"), o.Num("y1")), new Point(o.Num("x2"), o.Num("y2")));
                break;
            }
            case "path":
            {
                var g = PathOf(o);
                dc.DrawGeometry(FillOf(o), PenOf(o), g);
                break;
            }
            case "circle":
                dc.DrawEllipse(FillOf(o), PenOf(o), new Point(o.Num("cx"), o.Num("cy")), o.Num("r"), o.Num("r"));
                break;
            case "text":
                DrawText(dc, o, ppd);
                break;
            case "group":
            {
                var pushed = 0;
                if (o.Arr("clip") is { Count: >= 4 } c)
                {
                    dc.PushClip(new RectangleGeometry(new Rect(Json.AsNumber(c[0]), Json.AsNumber(c[1]), Math.Max(0, Json.AsNumber(c[2])), Math.Max(0, Json.AsNumber(c[3])))));
                    pushed++;
                }
                // 缺省或 0 视为 1（§8.4）
                var opacity = o.Num("opacity", 1);
                if (opacity > 0 && opacity < 1)
                {
                    dc.PushOpacity(opacity);
                    pushed++;
                }
                if (o.Has("tx") || o.Has("ty"))
                {
                    dc.PushTransform(new TranslateTransform(o.Num("tx"), o.Num("ty")));
                    pushed++;
                }
                foreach (var child in o.ArrOrEmpty("items"))
                    if (child is JObj co) DrawItem(dc, co, ppd);
                for (var i = 0; i < pushed; i++) dc.Pop();
                break;
            }
        }
    }

    private static readonly ConditionalWeakTable<JObj, Geometry> PathCache = new();

    private static Geometry PathOf(JObj o)
    {
        if (PathCache.TryGetValue(o, out var g)) return g;
        g = IconSet.PathCommands(o.ArrOrEmpty("d"), true);
        PathCache.Add(o, g);
        return g;
    }

    private static Brush? FillOf(JObj o)
    {
        var f = o["fill"];
        switch (f)
        {
            case string s when s.Length > 0 && s != "none": return Theme.BrushOf(Colors2.Parse(s));
            case JObj g when g.Arr("lin") is { Count: >= 4 } lin:
            {
                var stops = new GradientStopCollection();
                foreach (var st in g.ArrOrEmpty("stops"))
                    if (st is JArr sa && sa.Count >= 2) stops.Add(new GradientStop(Colors2.Parse(Json.AsString(sa[1])), Json.AsNumber(sa[0])));
                var b = new LinearGradientBrush(stops, new Point(Json.AsNumber(lin[0]), Json.AsNumber(lin[1])), new Point(Json.AsNumber(lin[2]), Json.AsNumber(lin[3])))
                {
                    MappingMode = BrushMappingMode.Absolute,
                };
                b.Freeze();
                return b;
            }
        }
        return null;
    }

    private static Pen? PenOf(JObj o)
    {
        var s = o.Str("stroke");
        if (s.Length == 0 || s == "none") return null;
        var w = o.Has("sw") ? o.Num("sw") : 1;
        if (w <= 0) return null;
        var pen = new Pen(Theme.BrushOf(Colors2.Parse(s)), w);
        if (o.Arr("dash") is { Count: > 0 } dash)
            pen.DashStyle = new DashStyle(dash.Select(x => Math.Max(0.01, Json.AsNumber(x) / w)), 0);
        pen.StartLineCap = pen.EndLineCap = pen.DashCap = o.Str("cap") switch { "round" => PenLineCap.Round, "square" => PenLineCap.Square, _ => PenLineCap.Flat };
        pen.LineJoin = o.Str("join") switch { "round" => PenLineJoin.Round, "bevel" => PenLineJoin.Bevel, _ => PenLineJoin.Miter };
        pen.Freeze();
        return pen;
    }

    /// <summary>
    /// 文字排版（§8.4 补充约定）：多行按 \n 分行，行高 = 字体行距 × 字号；base 对整块生效（alphabetic 为第一行基线），
    /// 每行字身在行高里居中；anchor 逐行对齐；max_w 按行截断并加「…」。返回每行的 FormattedText 与左上角。
    /// </summary>
    private static List<(FormattedText Ft, Point Origin)> LayoutText(JObj o, double ppd)
    {
        var result = new List<(FormattedText, Point)>();
        var text = o.Str("s");
        if (text.Length == 0) return result;
        var size = Math.Max(1, o.Num("size", 12));
        var family = o.Str("font") == "mono" ? Theme.MonoFont : Theme.UiFont;
        var weight = FontWeight.FromOpenTypeWeight((int)Math.Max(1, Math.Min(999, o.Num("weight", 400))));
        var italic = o.Str("style") == "italic" ? FontStyles.Italic : FontStyles.Normal;
        var color = o.Str("color");
        var brush = Theme.BrushOf(color.Length > 0 ? Colors2.Parse(color) : Theme.Text);
        var typeface = new Typeface(family, italic, weight, FontStretches.Normal);
        var maxW = o.Num("max_w");
        var lines = text.Replace("\r\n", "\n").Split('\n');
        var fts = new List<FormattedText>(lines.Length);
        foreach (var line in lines)
        {
            var ft = new FormattedText(line, CultureInfo.CurrentUICulture, FlowDirection.LeftToRight, typeface, size, brush, ppd);
            if (maxW > 0)
            {
                ft.MaxTextWidth = maxW;
                ft.MaxLineCount = 1;
                ft.Trimming = TextTrimming.CharacterEllipsis;
            }
            fts.Add(ft);
        }
        var lineH = family.LineSpacing * size;
        var blockH = lineH * lines.Length;
        var x = o.Num("x");
        var y = o.Num("y");
        var top = o.Str("base", "alphabetic") switch
        {
            "top" => y,
            "middle" => y - blockH / 2,
            "bottom" => y - blockH,
            _ => y - ((lineH - fts[0].Height) / 2 + fts[0].Baseline),
        };
        var anchor = o.Str("anchor");
        for (var i = 0; i < fts.Count; i++)
        {
            var ft = fts[i];
            var w = maxW > 0 ? Math.Min(ft.WidthIncludingTrailingWhitespace, maxW) : ft.WidthIncludingTrailingWhitespace;
            var lx = x - anchor switch { "middle" => w / 2, "end" => w, _ => 0 };
            result.Add((ft, new Point(lx, top + i * lineH + (lineH - ft.Height) / 2)));
        }
        return result;
    }

    private static void DrawText(DrawingContext dc, JObj o, double ppd)
    {
        var lines = LayoutText(o, ppd);
        if (lines.Count == 0) return;
        var rot = o.Num("rot");
        if (Math.Abs(rot) > 0.01) dc.PushTransform(new RotateTransform(rot, o.Num("x"), o.Num("y")));
        foreach (var (ft, origin) in lines) dc.DrawText(ft, origin);
        if (Math.Abs(rot) > 0.01) dc.Pop();
    }

    /// <summary>条目的包围框（命中测试、高亮）</summary>
    private static Rect? Bounds(JObj o)
    {
        switch (o.Str("t"))
        {
            case "rect": return new Rect(o.Num("x"), o.Num("y"), Math.Max(0, o.Num("w")), Math.Max(0, o.Num("h")));
            case "circle": return new Rect(o.Num("cx") - o.Num("r"), o.Num("cy") - o.Num("r"), o.Num("r") * 2, o.Num("r") * 2);
            case "line":
            {
                var r = new Rect(new Point(o.Num("x1"), o.Num("y1")), new Point(o.Num("x2"), o.Num("y2")));
                r.Inflate(o.Num("sw", 1) + 3, o.Num("sw", 1) + 3);
                return r;
            }
            case "path":
            {
                var b = PathOf(o).Bounds;
                if (b.IsEmpty) return null;
                b.Inflate(2, 2);
                return b;
            }
            case "text":
            {
                Rect? acc = null;
                foreach (var (ft, origin) in LayoutText(o, 1))
                {
                    var r = new Rect(origin.X, origin.Y, Math.Max(4, ft.Width), Math.Max(4, ft.Height));
                    acc = acc == null ? r : Rect.Union(acc.Value, r);
                }
                return acc;
            }
            case "group":
            {
                Rect? acc = null;
                foreach (var c in o.ArrOrEmpty("items"))
                {
                    if (c is not JObj co || Bounds(co) is not { } cb) continue;
                    cb.Offset(o.Num("tx"), o.Num("ty"));
                    acc = acc == null ? cb : Rect.Union(acc.Value, cb);
                }
                return acc;
            }
        }
        return null;
    }

    // ---------- 命中测试、提示、点击 ----------

    private void BuildHits()
    {
        hits.Clear();
        if (scene == null) return;
        void Walk(JArr items, Vector off)
        {
            foreach (var it in items)
            {
                if (it is not JObj o) continue;
                var tip = o.Has("tip") ? o.Int("tip", -1) : -1;
                var act = o.Has("act") ? o.Int("act", -1) : -1;
                var id = o.Str("id");
                if ((tip >= 0 || act >= 0 || id.Length > 0) && Bounds(o) is { } b)
                {
                    b.Offset(off);
                    Geometry? shape = null;
                    if (o.Str("t") == "path" && o.Str("fill").Length > 0)
                    {
                        shape = PathOf(o).Clone();
                        shape.Transform = new TranslateTransform(off.X, off.Y);
                        shape.Freeze();
                    }
                    hits.Add((b, shape, tip, act, id));
                }
                if (o.Str("t") == "group") Walk(o.ArrOrEmpty("items"), off + new Vector(o.Num("tx"), o.Num("ty")));
            }
        }
        Walk(scene.ArrOrEmpty("items"), default);
    }

    private (int Tip, int Act, string Id)? HitAt(Point p, bool needTipOrAct)
    {
        for (var i = hits.Count - 1; i >= 0; i--)
        {
            var h = hits[i];
            if (needTipOrAct && h.Tip < 0 && h.Act < 0) continue;
            var box = h.Box;
            if (h.Id.Length > 0 && Offsets.TryGetValue(h.Id, out var off)) box.Offset(off);
            if (!box.Contains(p)) continue;
            if (h.Shape != null && !h.Shape.FillContains(p) && !Offsets.ContainsKey(h.Id)) continue;
            return (h.Tip, h.Act, h.Id);
        }
        return null;
    }

    private Point ScenePoint(MouseEventArgs e)
    {
        var p = e.GetPosition(this);
        var s = Scale;
        return s < 1 ? new Point(p.X / s, p.Y / s) : p;
    }

    private Point? dragStart;
    private JObj? dragCamera;
    private DateTime lastCameraSent;

    protected override void OnMouseMove(MouseEventArgs e)
    {
        base.OnMouseMove(e);
        var p = ScenePoint(e);
        if (dragStart is { } ds && e.LeftButton == MouseButtonState.Pressed && dragCamera != null)
        {
            // 3D：水平拖动转方位角，竖直拖动转仰角
            var cam = dragCamera.Clone();
            cam["alpha"] = Math.Max(-90, Math.Min(90, dragCamera.Num("alpha") + (p.Y - ds.Y) * 0.4));
            cam["beta"] = dragCamera.Num("beta") + (p.X - ds.X) * 0.4;
            if ((DateTime.UtcNow - lastCameraSent).TotalMilliseconds >= 33)
            {
                lastCameraSent = DateTime.UtcNow;
                CameraChanged?.Invoke(cam);
            }
            HideTip();
            return;
        }
        var hit = HitAt(p, true);
        Cursor = hit is { Act: >= 0 } ? Cursors.Hand : Camera != null ? Cursors.SizeAll : IdPressed != null && HitAt(p, false) is { Id.Length: > 0 } ? Cursors.SizeAll : Cursors.Arrow;
        // 按坐标轴的提示先查 axis_tips：落在某段里就画指示器并显示该段的 tip（§8.4）；不在任何分段时照旧按 items 命中
        var seg = AxisSegmentAt(p);
        if (seg != axisSeg)
        {
            axisSeg = seg;
            InvalidateVisual();
        }
        if (seg >= 0 && scene!.ArrOrEmpty("axis_tips")[seg] is JObj at && at.Int("tip", -1) >= 0) ShowTip(at.Int("tip"), e.GetPosition(this));
        else if (hit is { Tip: >= 0 } h) ShowTip(h.Tip, e.GetPosition(this));
        else HideTip();
    }

    protected override void OnMouseLeftButtonDown(MouseButtonEventArgs e)
    {
        base.OnMouseLeftButtonDown(e);
        var p = ScenePoint(e);
        if (IdPressed != null && HitAt(p, false) is { Id.Length: > 0 } idHit && IdPressed(idHit.Id, p))
        {
            e.Handled = true;
            return;
        }
        if (HitAt(p, true) is { Act: >= 0 } h && scene?.ArrOrEmpty("acts") is { } acts && h.Act < acts.Count && acts[h.Act] is JObj act)
        {
            ActInvoked?.Invoke(act);
            e.Handled = true;
            return;
        }
        if (Camera is { } cam)
        {
            dragStart = p;
            dragCamera = cam.Clone();
            CaptureMouse();
            e.Handled = true;
        }
    }

    protected override void OnMouseLeftButtonUp(MouseButtonEventArgs e)
    {
        base.OnMouseLeftButtonUp(e);
        if (dragStart == null) return;
        var p = ScenePoint(e);
        if (dragCamera != null && dragStart is { } ds)
        {
            var cam = dragCamera.Clone();
            cam["alpha"] = Math.Max(-90, Math.Min(90, dragCamera.Num("alpha") + (p.Y - ds.Y) * 0.4));
            cam["beta"] = dragCamera.Num("beta") + (p.X - ds.X) * 0.4;
            CameraChanged?.Invoke(cam);
        }
        dragStart = null;
        dragCamera = null;
        ReleaseMouseCapture();
    }

    private void ShowTip(int index, Point at)
    {
        if (scene?.ArrOrEmpty("tips") is not { } tips || index >= tips.Count || tips[index] is not JObj tip) return;
        if (hoverTip != index)
        {
            hoverTip = index;
            var rows = new List<UIElement?> { tip.Str("title").Length > 0 ? K.Semi(tip.Str("title"), 12) : null };
            foreach (var r in tip.ArrOrEmpty("rows").Objs())
            {
                var color = r.Str("color");
                rows.Add(K.Row(6, color.Length > 0 ? K.Dot(Colors2.Parse(color), 8) : null, K.Text(r.Str("label"), 12, TK.Text2), K.Spacer(),
                    K.Margin(K.Text(r.Str("value"), 12, TK.Text, FontWeights.SemiBold), 14, 0, 0, 0)));
            }
            var card = K.Box(K.Col(4, rows), TK.Elevated, 6, TK.Border, new Thickness(10, 7, 10, 8));
            card.MinWidth = 120;
            card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 12, ShadowDepth = 2, Direction = 270, Opacity = 0.18, Color = Colors.Black };
            card.Margin = new Thickness(0, 0, 10, 10);
            tipPopup.Child = card;
        }
        tipPopup.PlacementTarget = this;
        tipPopup.HorizontalOffset = at.X + 14;
        tipPopup.VerticalOffset = at.Y + 14;
        tipPopup.IsOpen = true;
    }

    /// <summary>鼠标所在的 axis_tips 分段（分段按坐标排好、首尾相接，只覆盖绘图区）</summary>
    private int AxisSegmentAt(Point p)
    {
        if (scene?.Arr("axis_tips") is not { Count: > 0 } segs) return -1;
        for (var i = 0; i < segs.Count; i++)
        {
            if (segs[i] is not JObj g) continue;
            if (p.X >= g.Num("x0") && p.X <= g.Num("x1") && p.Y >= g.Num("y0") && p.Y <= g.Num("y1")) return i;
        }
        return -1;
    }

    /// <summary>指示器：line 按 color / sw / dash 画竖线（line_x）或横线（line_y）；shadow 填满该分段；none 不画</summary>
    private void DrawAxisPointer(DrawingContext dc)
    {
        if (axisSeg < 0 || scene?.Arr("axis_tips") is not { } segs || axisSeg >= segs.Count || segs[axisSeg] is not JObj g) return;
        var ap = scene.ObjOrEmpty("axis_pointer");
        var type = ap.Str("type", "line");
        if (type == "none") return;
        if (type == "shadow")
        {
            var fill = ap.Str("color").Length > 0 ? Colors2.Parse(ap.Str("color")) : Theme.Named("chart.pointer_shadow", Colors2.WithAlpha(Theme.Text, 0.08));
            dc.DrawRectangle(Theme.BrushOf(fill), null, new Rect(new Point(g.Num("x0"), g.Num("y0")), new Point(g.Num("x1"), g.Num("y1"))));
            return;
        }
        var color = ap.Str("color").Length > 0 ? Colors2.Parse(ap.Str("color")) : Theme.Named("chart.pointer", Theme.Text3);
        var pen = new Pen(Theme.BrushOf(color), ap.Has("sw") ? Math.Max(0.5, ap.Num("sw")) : 1);
        if (ap.Arr("dash") is { Count: > 0 } dash) pen.DashStyle = new DashStyle(dash.Select(x => Math.Max(0.01, Json.AsNumber(x) / pen.Thickness)), 0);
        pen.Freeze();
        if (g.Has("line_y")) dc.DrawLine(pen, new Point(g.Num("x0"), g.Num("line_y")), new Point(g.Num("x1"), g.Num("line_y")));
        else dc.DrawLine(pen, new Point(g.Num("line_x"), g.Num("y0")), new Point(g.Num("line_x"), g.Num("y1")));
    }

    private void HideTip()
    {
        hoverTip = -1;
        tipPopup.IsOpen = false;
    }

    // ---------- 导出 ----------

    /// <summary>把场景画到位图（PNG 导出：核心不做栅格化，§8.5）</summary>
    public static BitmapSource RenderBitmap(JObj scene, double scale = 2, Dictionary<string, Vector>? offsets = null)
    {
        var w = Math.Max(1, scene.Num("w"));
        var h = Math.Max(1, scene.Num("h"));
        var dv = new DrawingVisual();
        TextOptions.SetTextFormattingMode(dv, TextFormattingMode.Ideal);
        using (var dc = dv.RenderOpen())
        {
            if (scene.Str("bg").Length == 0) dc.DrawRectangle(Theme.BrushOf(Theme.Bg), null, new Rect(0, 0, w, h));
            Paint(dc, scene, offsets, null, null, scale);
        }
        var bmp = new RenderTargetBitmap((int)Math.Ceiling(w * scale), (int)Math.Ceiling(h * scale), 96 * scale, 96 * scale, PixelFormats.Pbgra32);
        bmp.Render(dv);
        bmp.Freeze();
        return bmp;
    }

    public static void SavePng(JObj scene, string path, double scale = 2, Dictionary<string, Vector>? offsets = null)
    {
        var enc = new PngBitmapEncoder();
        enc.Frames.Add(BitmapFrame.Create(RenderBitmap(scene, scale, offsets)));
        var tmp = path + ".tmp";
        using (var fs = File.Create(tmp)) enc.Save(fs);
        if (File.Exists(path)) File.Delete(path);
        File.Move(tmp, path);
    }
}
