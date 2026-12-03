using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// ER 图（spec §10、docs/desktop.md §8.6）：勾选库里的表，核心 render.erd 排版、原生绘制；拖动表格（拖动中 render.erd_edges 只重算连线）、
/// 滚轮缩放、拖空白处平移、适应窗口；布局按服务器 + 连接 + 库保存；导出 PNG（界面画到位图）/ SVG（render.erd_svg）。
/// </summary>
internal sealed class ErdTab : TabPage
{
    public override string Kind => "erd";
    public override string Icon => "erd";
    private const int DefaultLimit = 40;
    private ConnInfo? conn;
    private List<string> allTables = new();
    private readonly HashSet<string> selected = new();
    private readonly Dictionary<string, JObj> infos = new();
    private bool showTypes = true, compact;
    private readonly SceneView view = new();
    private readonly Canvas canvas = new() { ClipToBounds = true };
    private readonly ScaleTransform scale = new(1, 1);
    private readonly TranslateTransform pan = new();
    private JObj nodes = new();
    private JArr fkList = new();
    /// <summary>render.erd 返回的外键（补齐了 from_y、to_y、nullable、label），拖动时原样交给 render.erd_edges（§8.6）</summary>
    private JArr edgeFks = new();
    private Region side = null!;
    private readonly TextBlock statusText = K.Faint("");
    private string filter = "";
    private int renderSeq;

    private string LayoutKey => $"{ServerId}/{ConnectionId}/{Catalog}/{Db}";

    protected override FrameworkElement Build()
    {
        var tg = new TransformGroup();
        tg.Children.Add(scale);
        tg.Children.Add(pan);
        view.RenderTransform = tg;
        canvas.Children.Add(view);
        canvas.SetResourceReference(Canvas.BackgroundProperty, TK.Bg);
        canvas.MouseWheel += OnWheel;
        canvas.MouseLeftButtonDown += OnPanStart;
        canvas.MouseMove += OnPanMove;
        canvas.MouseLeftButtonUp += (_, _) => { panning = false; canvas.ReleaseMouseCapture(); };
        view.IdPressed = StartNodeDrag;
        view.MouseMove += OnNodeMove;
        view.MouseLeftButtonUp += OnNodeUp;
        side = new Region(BuildSide);
        side.Width = 240;
        side.BorderThickness = new Thickness(0, 0, 1, 0);
        side.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        side.SetResourceReference(Border.BackgroundProperty, TK.BgAlt);
        var bar = K.Row(4,
            K.Icon("erd", 15, TK.Text2), K.Semi(Db.Length > 0 ? Db : Title, 12.5), statusText, K.Spacer(),
            K.IconButton("zoom-out", L.T("erd.zoomOut"), () => Zoom(1 / 1.2, null)),
            K.IconButton("zoom-in", L.T("erd.zoomIn"), () => Zoom(1.2, null)),
            K.IconButton("fit", L.T("erd.fit"), Fit),
            K.IconButton("expand", L.T("erd.resetZoom"), () => { scale.ScaleX = scale.ScaleY = 1; pan.X = pan.Y = 16; }),
            K.IconButton("refresh", L.T("win.erd.relayout"), () => { UiState.SetLayout(LayoutKey, Json.O("tables", Json.A(selected))); Ui.Run(Render); }),
            K.ToolButton(L.T("erd.exportPng"), "image", ExportPng),
            K.ToolButton(L.T("erd.exportSvg"), "download", () => Ui.Run(ExportSvg)));
        bar.Margin = new Thickness(10, 4, 8, 4);
        var main = new Grid();
        main.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        main.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        main.Children.Add(side);
        Grid.SetColumn(canvas, 1);
        main.Children.Add(canvas);
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(K.Box(bar, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1)));
        Grid.SetRow(main, 1);
        root.Children.Add(main);
        pan.X = pan.Y = 16;
        Ui.Run(Init);
        return root;
    }

    private async Task Init()
    {
        conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            statusText.Text = L.T("erd.connMissing");
            return;
        }
        try
        {
            var r = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases/{Uri.EscapeDataString(Db)}/objects", Catalog.Length > 0 ? Json.O("catalog", Catalog) : null);
            allTables = r.ArrOrEmpty("tables").Objs().Select(o => o.Str("name")).ToList();
        }
        catch (Exception e)
        {
            statusText.Text = Errors.Text(e);
            return;
        }
        var saved = UiState.Layout(LayoutKey).Strs("tables");
        foreach (var t in saved.Count > 0 ? saved.Where(allTables.Contains) : allTables.Take(DefaultLimit)) selected.Add(t);
        side.Refresh();
        await Render();
    }

    private async Task Render()
    {
        if (conn == null) return;
        var seq = ++renderSeq;
        var want = allTables.Where(selected.Contains).ToList();
        var missing = want.Where(t => !infos.ContainsKey(t)).ToList();
        var done = 0;
        var failed = 0;
        // 并发 4 个取表结构
        var queue = new Queue<string>(missing);
        async Task Worker()
        {
            while (queue.Count > 0)
            {
                var t = queue.Dequeue();
                try { infos[t] = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases/{Uri.EscapeDataString(Db)}/tables/{Uri.EscapeDataString(t)}", Catalog.Length > 0 ? Json.O("catalog", Catalog) : null); }
                catch { failed++; }
                done++;
                if (seq == renderSeq) statusText.Text = L.T("erd.fetching", "done", done, "total", missing.Count);
            }
        }
        await Task.WhenAll(Enumerable.Range(0, Math.Min(4, Math.Max(1, missing.Count))).Select(_ => Worker()));
        if (seq != renderSeq) return;
        if (want.Count == 0)
        {
            view.Scene = null;
            statusText.Text = allTables.Count == 0 ? L.T("erd.noTables") : L.T("erd.noneSelected");
            return;
        }
        statusText.Text = L.T("erd.rendering");
        var tables = new JArr();
        fkList = new JArr();
        var set = new HashSet<string>(want);
        foreach (var t in want)
        {
            if (!infos.TryGetValue(t, out var info)) continue;
            var fkCols = new HashSet<string>(info.ArrOrEmpty("foreign_keys").Objs().SelectMany(f => f.Strs("columns")));
            tables.Add(Json.O("key", t, "name", t, "columns", new JArr(info.ArrOrEmpty("columns").Objs().Select(c => (object?)Json.O(
                "name", c.Str("name"), "type", c.Str("type"), "pk", c.Bool("primary_key"), "fk", fkCols.Contains(c.Str("name")), "nullable", c.Bool("nullable"))))));
            foreach (var f in info.ArrOrEmpty("foreign_keys").Objs())
                if (set.Contains(f.Str("ref_table")))
                    fkList.Add(Json.O("from", t, "from_cols", f["columns"], "to", f.Str("ref_table"), "to_cols", f["ref_columns"], "name", f.Str("name")));
        }
        var p = Json.O("tables", tables, "fks", fkList, "theme", Theme.ThemeName, "options", Json.O("show_types", showTypes, "compact", compact));
        var layout = UiState.Layout(LayoutKey).Obj("positions");
        if (layout != null && layout.Count > 0) p["positions"] = layout;
        try
        {
            var r = await Core.Obj("render.erd", p);
            if (seq != renderSeq) return;
            nodes = r.ObjOrEmpty("nodes");
            edgeFks = r.Arr("fks") ?? fkList;
            view.Offsets.Clear();
            view.EdgesOverride = null;
            view.Scene = r.Obj("scene");
            statusText.Text = L.T("win.erd.count", "n", want.Count) + (failed > 0 ? " · " + L.T("erd.failed", "n", failed) : "");
            SaveLayout();
        }
        catch (Exception e) { statusText.Text = Errors.Text(e); }
    }

    private void SaveLayout()
    {
        var positions = new JObj();
        foreach (var kv in nodes)
            if (kv.Value is JArr a && a.Count >= 2) positions[kv.Key] = Json.A(a[0], a[1]);
        UiState.SetLayout(LayoutKey, Json.O("positions", positions, "tables", Json.A(selected)));
    }

    // ---------- 侧栏：选表、显示选项 ----------

    private UIElement BuildSide()
    {
        var search = new Field(filter, L.T("erd.filter"));
        search.Changed += v => { filter = v; side.Invalidate(); };
        var list = new StackPanel();
        var shown = allTables.Where(t => filter.Length == 0 || t.IndexOf(filter, StringComparison.OrdinalIgnoreCase) >= 0).ToList();
        foreach (var t in shown)
        {
            var name = t;
            var cb = K.Check(t, selected.Contains(t), v =>
            {
                if (v) selected.Add(name);
                else selected.Remove(name);
                Ui.Coalesce(this, () => Ui.Run(Render));
            });
            cb.Margin = new Thickness(10, 2, 8, 2);
            list.Children.Add(cb);
        }
        if (shown.Count == 0) list.Children.Add(K.Margin(K.Faint(allTables.Count == 0 ? L.T("erd.noTables") : L.T("erd.noMatch")), 10));
        var head = K.Row(6, K.Semi(L.T("erd.tables"), 12), K.Faint($"{selected.Count}/{allTables.Count}", 11), K.Spacer(),
            K.Link(L.T("erd.selectAll"), () => { foreach (var t in shown) selected.Add(t); side.Invalidate(); Ui.Run(Render); }),
            K.Link(L.T("erd.selectNone"), () => { selected.Clear(); side.Invalidate(); Ui.Run(Render); }));
        head.Margin = new Thickness(10, 8, 10, 6);
        search.Margin = new Thickness(10, 0, 10, 6);
        var opts = K.Col(4, K.Semi(L.T("erd.display"), 12),
            K.Check(L.T("win.erd.showTypes"), showTypes, v => { showTypes = v; Ui.Run(Render); }),
            K.Check(L.T("erd.keysOnly"), compact, v => { compact = v; Ui.Run(Render); }));
        opts.Margin = new Thickness(10, 8, 10, 10);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.Children.Add(head);
        Grid.SetRow(search, 1);
        g.Children.Add(search);
        var sv = K.Scroll(list);
        Grid.SetRow(sv, 2);
        g.Children.Add(sv);
        var bottom = K.Col(0, K.HLine(), opts);
        Grid.SetRow(bottom, 3);
        g.Children.Add(bottom);
        return g;
    }

    // ---------- 缩放与平移 ----------

    private void Zoom(double factor, Point? at)
    {
        var old = scale.ScaleX;
        var z = Math.Max(0.2, Math.Min(3, old * factor));
        var c = at ?? new Point(canvas.ActualWidth / 2, canvas.ActualHeight / 2);
        // 以 c 为中心缩放
        pan.X = c.X - (c.X - pan.X) * z / old;
        pan.Y = c.Y - (c.Y - pan.Y) * z / old;
        scale.ScaleX = scale.ScaleY = z;
    }

    private void Fit()
    {
        if (view.Scene == null || canvas.ActualWidth <= 0) return;
        var w = view.SceneWidth;
        var h = view.SceneHeight;
        if (w <= 0 || h <= 0) return;
        var z = Math.Max(0.2, Math.Min(1.5, Math.Min((canvas.ActualWidth - 32) / w, (canvas.ActualHeight - 32) / h)));
        scale.ScaleX = scale.ScaleY = z;
        pan.X = (canvas.ActualWidth - w * z) / 2;
        pan.Y = (canvas.ActualHeight - h * z) / 2;
    }

    private void OnWheel(object sender, MouseWheelEventArgs e)
    {
        Zoom(e.Delta > 0 ? 1.1 : 1 / 1.1, e.GetPosition(canvas));
        e.Handled = true;
    }

    private bool panning;
    private Point panStart, panOrigin;

    private void OnPanStart(object sender, MouseButtonEventArgs e)
    {
        if (e.Handled) return;
        panning = true;
        panStart = e.GetPosition(canvas);
        panOrigin = new Point(pan.X, pan.Y);
        canvas.CaptureMouse();
        canvas.Cursor = Cursors.SizeAll;
    }

    private void OnPanMove(object sender, MouseEventArgs e)
    {
        if (!panning || e.LeftButton != MouseButtonState.Pressed)
        {
            canvas.Cursor = Cursors.Arrow;
            return;
        }
        var p = e.GetPosition(canvas);
        pan.X = panOrigin.X + p.X - panStart.X;
        pan.Y = panOrigin.Y + p.Y - panStart.Y;
    }

    // ---------- 拖动表格 ----------

    private string? dragId;
    private Point dragStart;
    private DateTime lastEdges;

    private bool StartNodeDrag(string id, Point scenePoint)
    {
        if (!nodes.Has(id)) return false;
        dragId = id;
        dragStart = scenePoint;
        view.HighlightId = id;
        view.CaptureMouse();
        return true;
    }

    private void OnNodeMove(object sender, MouseEventArgs e)
    {
        if (dragId == null || e.LeftButton != MouseButtonState.Pressed) return;
        var p = e.GetPosition(view);
        var off = new Vector(p.X - dragStart.X, p.Y - dragStart.Y);
        view.Offsets[dragId] = off;
        view.InvalidateVisual();
        if ((DateTime.UtcNow - lastEdges).TotalMilliseconds > 40)
        {
            lastEdges = DateTime.UtcNow;
            Ui.Run(() => Edges(dragId, off));
        }
        e.Handled = true;
    }

    private JObj MovedNodes(string id, Vector off)
    {
        var moved = new JObj();
        foreach (var kv in nodes)
        {
            if (kv.Value is not JArr a || a.Count < 4) continue;
            moved[kv.Key] = kv.Key == id ? Json.A(Json.AsNumber(a[0]) + off.X, Json.AsNumber(a[1]) + off.Y, a[2], a[3]) : a;
        }
        return moved;
    }

    private async Task Edges(string id, Vector off)
    {
        try
        {
            var r = await Core.Obj("render.erd_edges", Json.O("nodes", MovedNodes(id, off), "fks", edgeFks, "theme", Theme.ThemeName));
            if (dragId == id) view.EdgesOverride = r.Obj("scene");
            view.InvalidateVisual();
        }
        catch { }
    }

    private void OnNodeUp(object sender, MouseButtonEventArgs e)
    {
        if (dragId == null) return;
        var id = dragId;
        dragId = null;
        view.ReleaseMouseCapture();
        view.HighlightId = null;
        if (view.Offsets.TryGetValue(id, out var off) && (Math.Abs(off.X) > 1 || Math.Abs(off.Y) > 1))
        {
            nodes = MovedNodes(id, off);
            SaveLayout();
            Ui.Run(Render);
        }
        else
        {
            view.Offsets.Remove(id);
            view.EdgesOverride = null;
            view.InvalidateVisual();
        }
        e.Handled = true;
    }

    // ---------- 导出 ----------

    private void ExportPng()
    {
        if (view.Scene is not { } scene) return;
        var dlg = new SaveFileDialog { FileName = ChartBlock.SafeName(Db + "-er") + ".png", Filter = "PNG|*.png" };
        if (dlg.ShowDialog() != true) return;
        try { SceneView.SavePng(scene, dlg.FileName); }
        catch (Exception e) { Toast.Error(e.Message); }
    }

    private async Task ExportSvg()
    {
        if (view.Scene == null) return;
        var dlg = new SaveFileDialog { FileName = ChartBlock.SafeName(Db + "-er") + ".svg", Filter = "SVG|*.svg" };
        if (dlg.ShowDialog() != true) return;
        try
        {
            string svg;
            try
            {
                var tables = new JArr(allTables.Where(selected.Contains).Where(infos.ContainsKey).Select(t => (object?)Json.O("key", t, "name", t,
                    "columns", new JArr(infos[t].ArrOrEmpty("columns").Objs().Select(c => (object?)Json.O("name", c.Str("name"), "type", c.Str("type"), "pk", c.Bool("primary_key"), "fk", false, "nullable", c.Bool("nullable")))))));
                svg = (await Core.Obj("render.erd_svg", Json.O("tables", tables, "fks", fkList, "positions", UiState.Layout(LayoutKey).Obj("positions"), "theme", Theme.ThemeName,
                    "options", Json.O("show_types", showTypes, "compact", compact)))).Str("svg");
            }
            catch (CoreError)
            {
                svg = (await Core.Obj("render.scene_svg", Json.O("scene", view.Scene))).Str("svg");
            }
            await Core.Call("file.write_text", Json.O("path", dlg.FileName, "text", svg));
            Toast.Success(L.T("common.saved"));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    public override JObj Persist() => base.Persist();
}
