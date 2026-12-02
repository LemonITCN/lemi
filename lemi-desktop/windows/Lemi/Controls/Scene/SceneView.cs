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

    /// <summary>按控件大小等比缩放（缩略图、预览）；默认按逻辑像素原样画</summary>
    public bool ScaleToFit;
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
        MouseLeave += (_, _) => HideTip();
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
        var w = SceneWidth;
        var h = SceneHeight;
        if (!ScaleToFit) return new Size(w, h);
        var s = Fit(available, w, h);
        return new Size(w * s, h * s);
    }

    private static double Fit(Size available, double w, double h)
    {
        if (w <= 0 || h <= 0) return 1;
        var sx = double.IsInfinity(available.Width) ? 1 : available.Width / w;
        var sy = double.IsInfinity(available.Height) ? 1 : available.Height / h;
        return Math.Max(0.05, Math.Min(sx, sy));
    }

    private double Scale => ScaleToFit && SceneWidth > 0 ? Math.Min(ActualWidth / SceneWidth, SceneHeight > 0 ? ActualHeight / SceneHeight : 1) : 1;

    protected override void OnRender(DrawingContext dc)
    {
        if (scene == null) return;
        var s = Scale;
        if (Math.Abs(s - 1) > 0.001) dc.PushTransform(new ScaleTransform(s, s));
        Paint(dc, scene, Offsets, EdgesOverride, HighlightId, VisualTreeHelper.GetDpi(this).PixelsPerDip);
        if (Math.Abs(s - 1) > 0.001) dc.Pop();
    }

    /// <summary>把整个场景画到 DrawingContext（导出 PNG 也用它）</summary>
    public static void Paint(DrawingContext dc, JObj scene, Dictionary<string, Vector>? offsets = null, JObj? edges = null, string? highlight = null, double ppd = 1)
    {
        var w = scene.Num("w");
        var h = scene.Num("h");
        var bg = scene.Str("bg");
        if (bg.Length > 0) dc.DrawRectangle(Theme.BrushOf(Colors2.Parse(bg)), null, new Rect(0, 0, w, h));
        if (edges != null) DrawItems(dc, edges.ArrOrEmpty("items"), ppd, null, null);
        DrawItems(dc, scene.ArrOrEmpty("items"), ppd, offsets, edges != null ? "skipNoId" : null, highlight);
    }

    private static void DrawItems(DrawingContext dc, JArr items, double ppd, Dictionary<string, Vector>? offsets, string? mode, string? highlight = null)
    {
        foreach (var it in items)
        {
            if (it is not JObj o) continue;
            var id = o.Str("id");
            if (mode == "skipNoId" && id.Length == 0) continue;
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
                if (o.Has("opacity"))
                {
                    dc.PushOpacity(Math.Max(0, Math.Min(1, o.Num("opacity", 1))));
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

    private static FormattedText Format(JObj o, double ppd)
    {
        var text = o.Str("s");
        var size = Math.Max(1, o.Num("size", 12));
        var family = o.Str("font") == "mono" ? Theme.MonoFont : Theme.UiFont;
        var weight = o.Num("weight", 400) >= 600 ? FontWeights.SemiBold : FontWeights.Normal;
        var color = o.Str("color");
        var ft = new FormattedText(text, CultureInfo.CurrentUICulture, FlowDirection.LeftToRight, new Typeface(family, FontStyles.Normal, weight, FontStretches.Normal),
            size, Theme.BrushOf(color.Length > 0 ? Colors2.Parse(color) : Theme.Text), ppd);
        var maxW = o.Num("max_w");
        if (maxW > 0)
        {
            ft.MaxTextWidth = maxW;
            ft.Trimming = TextTrimming.CharacterEllipsis;
            ft.MaxLineCount = Math.Max(1, text.Split('\n').Length);
        }
        return ft;
    }

    private static Point TextOrigin(JObj o, FormattedText ft)
    {
        var x = o.Num("x");
        var y = o.Num("y");
        var width = ft.MaxTextWidth > 0 && ft.MaxTextWidth < 1e6 ? Math.Min(ft.WidthIncludingTrailingWhitespace, ft.MaxTextWidth) : ft.WidthIncludingTrailingWhitespace;
        x -= o.Str("anchor") switch { "middle" => width / 2, "end" => width, _ => 0 };
        y -= o.Str("base", "alphabetic") switch { "top" => 0, "middle" => ft.Height / 2, "bottom" => ft.Height, _ => ft.Baseline };
        return new Point(x, y);
    }

    private static void DrawText(DrawingContext dc, JObj o, double ppd)
    {
        if (o.Str("s").Length == 0) return;
        var ft = Format(o, ppd);
        var rot = o.Num("rot");
        if (Math.Abs(rot) > 0.01) dc.PushTransform(new RotateTransform(rot, o.Num("x"), o.Num("y")));
        dc.DrawText(ft, TextOrigin(o, ft));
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
                var ft = Format(o, 1);
                var p = TextOrigin(o, ft);
                return new Rect(p.X, p.Y, Math.Max(4, ft.Width), Math.Max(4, ft.Height));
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
        return new Point(p.X / s, p.Y / s);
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
        if (hit is { Tip: >= 0 } h) ShowTip(h.Tip, e.GetPosition(this));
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
