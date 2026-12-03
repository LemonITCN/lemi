using System.IO;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Threading;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 图表块（spec §16.6、docs/desktop.md §8.5）：取图表对象（GET /charts/{id} 或报告快照），按可用宽度请求 render.chart，原生绘制。
/// 图例开关等 acts 累积后作为 state 带回；3D 图拖动换 camera；可刷新数据、导出 PNG（界面画到位图）/ SVG（render.chart_svg）。
/// </summary>
internal sealed class ChartBlock : Border
{
    private readonly string server;
    private readonly string chartId;
    private JObj? chart;
    private readonly SceneView view = new();
    private readonly TextBlock title = K.Semi("", 12.5);
    private readonly Border body = new() { MinHeight = 120 };
    private readonly JArr state = new();
    private JObj? camera;
    private double lastWidth;
    private int seq;
    public double ChartHeight = 300;
    private readonly DispatcherTimer resizeTimer;

    public ChartBlock(string server, string chartId, JObj? snapshot = null)
    {
        this.server = server;
        this.chartId = chartId;
        chart = snapshot;
        CornerRadius = new CornerRadius(7);
        BorderThickness = new Thickness(1);
        SetResourceReference(BorderBrushProperty, TK.Border);
        SetResourceReference(BackgroundProperty, TK.Bg);
        Padding = new Thickness(10, 8, 10, 8);
        var refresh = K.IconButton("refresh", L.T("agent.block.refresh"), () => Ui.Run(Refresh), 14, 24);
        var png = K.IconButton("image", L.T("erd.exportPng"), ExportPng, 14, 24);
        var svg = K.IconButton("download", L.T("erd.exportSvg"), () => Ui.Run(ExportSvg), 14, 24);
        var head = K.Row(4, K.Icon("chart", 14, TK.Text2), K.Grow(title), refresh, png, svg);
        refresh.Visibility = Visibility.Collapsed;
        view.ActInvoked += a =>
        {
            state.Add(a);
            Ui.Run(Render);
        };
        view.CameraChanged += c =>
        {
            camera = c;
            Ui.Run(Render);
        };
        body.Child = K.Center(K.Spin(18));
        Child = K.Col(6, head, body);
        resizeTimer = new DispatcherTimer { Interval = TimeSpan.FromMilliseconds(220) };
        resizeTimer.Tick += (_, _) =>
        {
            resizeTimer.Stop();
            if (Math.Abs(AvailableWidth - lastWidth) > 24) Ui.Run(Render);
        };
        SizeChanged += (_, _) => { resizeTimer.Stop(); resizeTimer.Start(); };
        Theme.Changed.Watch(this, () => Ui.Run(Render));
        // 只在第一次显示时取数据并排版：切标签、换父元素会再次 Loaded，不能每次都重取（滚动位置、图例状态都会丢）
        var started = false;
        var fromSnapshot = snapshot != null;
        Loaded += (_, _) =>
        {
            if (started) return;
            started = true;
            Ui.Run(async () =>
            {
                await Load();
                // 报告快照里的图表不提供刷新（同网页版）
                if (!fromSnapshot && chart?.Bool("refreshable") == true && chartId.Length > 0) refresh.Visibility = Visibility.Visible;
            });
        };
    }

    private double AvailableWidth => Math.Max(280, ActualWidth - 22);

    private async Task Load()
    {
        if (chart == null)
        {
            try
            {
                var r = await Core.Get(server, "/charts/" + chartId);
                chart = r.Obj("chart") ?? r;
            }
            catch (Exception e)
            {
                body.Child = K.Faint(L.T("agent.block.missing") + " · " + Errors.Text(e), 12, true);
                return;
            }
        }
        title.Text = chart.Str("title", L.T("agent.block.chart"));
        await Render();
    }

    private async Task Render()
    {
        if (chart == null) return;
        var my = ++seq;
        lastWidth = AvailableWidth;
        try
        {
            JObj r;
            if (chart.Str("kind") == "mermaid")
                r = await Core.Obj("render.mermaid", Json.O("code", chart.Str("code"), "theme", Theme.ThemeName, "max_width", lastWidth));
            else
            {
                var p = Json.O("chart", chart, "width", lastWidth, "height", ChartHeight, "theme", Theme.ThemeName);
                if (state.Count > 0) p["state"] = state;
                if (camera != null) p["camera"] = camera;
                r = await Core.Obj("render.chart", p);
            }
            if (my != seq) return;
            view.Scene = r.Obj("scene");
            if (!ReferenceEquals(body.Child, view)) body.Child = view;
        }
        catch (Exception e)
        {
            if (my == seq) body.Child = K.Error(Errors.Text(e));
        }
    }

    private async Task Refresh()
    {
        if (chartId.Length == 0) return;
        try
        {
            var r = await Core.Post(server, $"/charts/{chartId}/refresh");
            chart = r.Obj("chart") ?? chart;
            await Render();
            Toast.Success(L.T("agent.block.refreshed"));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private void ExportPng()
    {
        if (view.Scene is not { } scene) return;
        var dlg = new SaveFileDialog { FileName = SafeName(title.Text) + ".png", Filter = "PNG|*.png" };
        if (dlg.ShowDialog() != true) return;
        try { SceneView.SavePng(scene, dlg.FileName); }
        catch (Exception e) { Toast.Error(e.Message); }
    }

    private async Task ExportSvg()
    {
        if (chart == null) return;
        var dlg = new SaveFileDialog { FileName = SafeName(title.Text) + ".svg", Filter = "SVG|*.svg" };
        if (dlg.ShowDialog() != true) return;
        try
        {
            string svg;
            if (chart.Str("kind") == "mermaid")
            {
                var r = await Core.Obj("render.scene_svg", Json.O("scene", view.Scene));
                svg = r.Str("svg");
            }
            else svg = (await Core.Obj("render.chart_svg", Json.O("chart", chart, "width", lastWidth, "height", ChartHeight, "theme", Theme.ThemeName))).Str("svg");
            await Core.Call("file.write_text", Json.O("path", dlg.FileName, "text", svg));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    public static string SafeName(string s)
    {
        var bad = IOPath.GetInvalidFileNameChars();
        var r = new string(s.Select(c => bad.Contains(c) ? '_' : c).ToArray()).Trim();
        return r.Length == 0 ? "chart" : r.Length > 80 ? r.Substring(0, 80) : r;
    }
}

/// <summary>Mermaid 图（报告与智能体里的 ```mermaid 代码块，或 lemi-diagram 引用）：render.mermaid 原生绘制，语法错误时显示错误行</summary>
internal sealed class DiagramBlock : Border
{
    private readonly SceneView view = new();
    private readonly string server;
    private readonly string? diagramId;
    private string code;
    private double lastWidth;

    public DiagramBlock(string server, string? diagramId, string code)
    {
        this.server = server;
        this.diagramId = diagramId;
        this.code = code;
        CornerRadius = new CornerRadius(7);
        BorderThickness = new Thickness(1);
        Padding = new Thickness(10);
        SetResourceReference(BorderBrushProperty, TK.Border);
        SetResourceReference(BackgroundProperty, TK.Bg);
        var copy = K.IconButton("copy", L.T("erd.copySource"), () => Clipboard2.SetText(this.code), 13, 22);
        var png = K.IconButton("image", L.T("erd.exportPng"), ExportPng, 13, 22);
        var head = K.Row(4, K.Icon("flowchart", 14, TK.Text2), K.Grow(K.Faint("Mermaid", 11)), copy, png);
        Child = K.Col(6, head, K.Center(K.Spin(16)));
        var started = false;
        Loaded += (_, _) =>
        {
            if (started) return;
            started = true;
            Ui.Run(Load);
        };
        Theme.Changed.Watch(this, () => Ui.Run(Render));
        SizeChanged += (_, _) =>
        {
            if (lastWidth > 0 && Math.Abs(ActualWidth - lastWidth) > 60) Ui.Run(Render);
        };
    }

    private async Task Load()
    {
        if (diagramId != null && code.Length == 0)
        {
            try
            {
                var r = await Core.Get(server, "/charts/" + diagramId);
                var c = r.Obj("chart") ?? r;
                // 图对象的 code 是 Mermaid 源码；diagram 字段是图的类型（例如 er），不能当源码用
                code = c.Str("code");
            }
            catch (Exception e)
            {
                SetBody(K.Faint(L.T("agent.block.missing") + " · " + Errors.Text(e), 12, true));
                return;
            }
        }
        await Render();
    }

    private void SetBody(UIElement e)
    {
        if (Child is Flex f && f.Children.Count > 1)
        {
            f.Children.RemoveAt(1);
            Region.Detach(e);
            f.Children.Add(e);
        }
    }

    private async Task Render()
    {
        lastWidth = ActualWidth;
        try
        {
            // 返回自然大小（w/h），放不下时整体缩小（§8.6）；max_width 只影响甘特图宽度与长文字折行
            var r = await Core.Obj("render.mermaid", Json.O("code", code, "theme", Theme.ThemeName, "max_width", Math.Max(300, ActualWidth - 22)));
            view.Scene = r.Obj("scene");
            view.FitWidth = true;
            view.HorizontalAlignment = HorizontalAlignment.Left;
            Region.Detach(view);
            if (r.Obj("error") is { } err)
                SetBody(K.Col(6, view, K.Error(L.T("win.mermaid.error", "line", err.Int("line"), "message", err.Str("message")))));
            else SetBody(view);
        }
        catch (Exception e) { SetBody(K.Error(Errors.Text(e))); }
    }

    private void ExportPng()
    {
        if (view.Scene is not { } scene) return;
        var dlg = new SaveFileDialog { FileName = "diagram.png", Filter = "PNG|*.png" };
        if (dlg.ShowDialog() != true) return;
        try { SceneView.SavePng(scene, dlg.FileName); }
        catch (Exception e) { Toast.Error(e.Message); }
    }
}

/// <summary>结果表引用块（```lemi-table 结果ID```）：取前 100 行用只读表格显示；报告里用快照</summary>
internal sealed class ResultTableBlock : Border
{
    private readonly DataGridView grid = new();
    private readonly TextBlock foot = K.Faint("");

    public ResultTableBlock(string server, string resultId, string caption, JObj? snapshot = null)
    {
        CornerRadius = new CornerRadius(7);
        BorderThickness = new Thickness(1);
        SetResourceReference(BorderBrushProperty, TK.Border);
        ClipToBounds = true;
        var head = K.Row(6, K.Icon("table", 14, TK.Text2), K.Grow(K.Semi(caption.Length > 0 ? caption : L.T("agent.block.table"), 12.5)), foot);
        head.Margin = new Thickness(10, 6, 10, 6);
        grid.Height = 120;
        Child = K.Col(0, head, K.HLine(), grid);
        var started = false;
        Loaded += (_, _) =>
        {
            if (started) return;
            started = true;
            Ui.Run(LoadRows);
        };

        async Task LoadRows()
        {
            try
            {
                var r = snapshot ?? await Core.Get(server, $"/agent/results/{resultId}", Json.O("offset", "0", "limit", "100"));
                var cols = r.ArrOrEmpty("columns").Select(c => c is JObj o ? GridColumn.From(o) : new GridColumn { Name = Json.AsString(c), Kind = "string" }).ToList();
                var rows = r.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()).ToList();
                grid.SetData(cols, rows, false);
                grid.Height = Math.Min(10, Math.Max(1, rows.Count)) * Settings.RowHeight + Settings.RowHeight + 22;
                var total = r.Long("total", rows.Count);
                foot.Text = total > rows.Count ? L.T("reports.firstRows", "n", rows.Count) + " · " + L.T("table.total", "n", total) : L.T("agent.rowsN", "n", total);
            }
            catch (Exception e)
            {
                grid.Visibility = Visibility.Collapsed;
                foot.Text = L.T("agent.block.missing") + " · " + Errors.Text(e);
            }
        }
    }
}
