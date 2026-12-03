using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.Text;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Interop;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// --selftest &lt;输出目录&gt; [--lang zh-CN|en] [--scale 1.5] [--only 名称片段]（docs/desktop.md §10）
/// 用临时数据目录启动真实核心，selftest.seed 建示例库、图表、报告与一段已结束的智能体对话，依次打开各主要页面，
/// 离屏渲染成 PNG，并写 report.json（每页 ok / degraded / failed / skipped 与报错）。
/// 窗口从不显示：页面挂在不可见的 HwndSource 上（这样 Loaded、IsVisible 照常），用 RenderTargetBitmap 取图；对话框不弹出，改由钩子离屏渲染。
/// 不读写用户的数据目录与剪贴板，不截取屏幕。退出码：0 没有失败页；1 有失败或核心起不来。
/// </summary>
internal static class SelfTest
{
    private static readonly Size MainSize = new(1280, 800);
    private static string dir = "";
    private static double scale = 1;
    private static string? only;
    private static int shots;
    private static readonly JArr Pages = new();
    private static readonly List<string> Problems = new();
    private static readonly HashSet<string> Missing = new(StringComparer.Ordinal);
    private static OffscreenHost? mainHost, blockHost, dialogHost;
    private static string? expectDialog;
    private static bool dialogShot;

    public static int Run(string outputDir, string[] args)
    {
        string? Arg(string name)
        {
            var i = Array.IndexOf(args, name);
            return i >= 0 && i + 1 < args.Length ? args[i + 1] : null;
        }
        var total = Stopwatch.StartNew();
        dir = IOPath.GetFullPath(outputDir);
        Directory.CreateDirectory(dir);
        scale = double.TryParse(Arg("--scale"), NumberStyles.Float, CultureInfo.InvariantCulture, out var sc) && sc is > 0 and <= 4 ? sc : 1;
        only = Arg("--only");
        var lang = Arg("--lang") == "en" ? "en" : "zh-CN";
        Log.FilePath = IOPath.Combine(dir, "ui.log");
        try { File.Delete(Log.FilePath); }
        catch { }
        var data = IOPath.Combine(IOPath.GetTempPath(), "lemi-selftest-" + Guid.NewGuid().ToString("N").Substring(0, 10));
        Directory.CreateDirectory(data);
        Core.DataOverride = data;
        Log.Info($"自测开始：Lemi {AppInfo.Version}（{AppInfo.OsVersion}），输出 {dir}，临时数据目录 {data}");
        try { RunAll(lang); }
        catch (Exception e) { Problems.Add("自测出错：" + e); }
        finally
        {
            SaveCoreLog();
            try { Core.ShutdownBlocking(); }
            catch { }
            mainHost?.Dispose();
            blockHost?.Dispose();
            dialogHost?.Dispose();
            for (var i = 0; i < 5; i++)
            {
                try
                {
                    Directory.Delete(data, true);
                    break;
                }
                catch { Thread.Sleep(300); }
            }
        }
        lock (L.Missing)
            if (L.Missing.Count > 0) Problems.Add("缺少文案键：" + string.Join(", ", L.Missing.OrderBy(k => k, StringComparer.Ordinal)));
        var failed = Pages.Objs().Count(p => p.Str("status") == "failed");
        var ok = failed == 0 && Problems.Count == 0 && shots > 0;
        WriteReport(lang, ok, total.Elapsed);
        Console.WriteLine($"selftest: {shots} 张图，{Pages.Count} 页，失败 {failed}，问题 {Problems.Count}，输出 {dir}");
        foreach (var p in Problems) Console.WriteLine("问题：" + p);
        return ok ? 0 : 1;
    }

    // ================= 流程 =================

    private static void RunAll(string lang)
    {
        Ui.Init();
        var app = new Application { ShutdownMode = ShutdownMode.OnExplicitShutdown };
        AppHost.App = app;
        app.DispatcherUnhandledException += (_, e) =>
        {
            Log.Error("界面线程未处理的异常：" + e.Exception);
            e.Handled = true;
        };
        Dialog.Suppress = true;
        Dialog.Suppressed = OnDialog;
        Theme.Mode = "light";
        Theme.Apply(null, false);
        Styles.Install(app);
        AppHost.WireEvents();

        if (!Ui.Wait(Core.StartAsync(lang, false), 120000))
        {
            Problems.Add("核心启动失败：" + Core.Problem);
            return;
        }
        Ui.Wait(AppHost.AfterHello(), 60000);
        // 固定浅色、100%、不联网检查更新：输出与运行机器的设置和网络无关（设置写在临时数据目录里）
        Ui.Wait(Settings.Set(Json.O("theme", "light", "zoom", 1, "restore_tabs", false, "check_update", false)), 30000);
        Theme.Mode = "light";
        Ui.Wait(Core.ReloadPalette(false), 30000);
        ProbeCore();

        var seed = Ui.Wait(Core.Obj("selftest.seed", new JObj()), 300000);
        var ws = seed.Str("workspace_id");
        var cid = seed.Str("connection_id");
        Ui.Wait(AppState.RefreshServers(), 30000);
        AppState.InvalidateConns("local", ws);
        var conn = Ui.Wait(AppState.FindConn("local", cid), 30000) ?? throw new InvalidOperationException("seed 建的连接找不到：" + cid);
        ProbeNav(cid);

        Modules.RegisterAll();
        var w = new MainWindow();
        var root = w.RootElement;
        w.Content = null;
        mainHost = new OffscreenHost();
        blockHost = new OffscreenHost();
        dialogHost = new OffscreenHost();
        mainHost.Set(root, MainSize);
        WaitIdle(mainHost.Frame, MainSize);

        // ---------- 主窗口各页 ----------
        Page("01-explorer", () =>
        {
            var node = Ui.Wait(w.Explorer.RevealConnection("local", ws, cid), 30000);
            var db = node?.Children?.FirstOrDefault(c => c.Expandable);
            if (db != null) Ui.Wait(w.Explorer.ExpandNode(db), 30000);
            var group = db?.Children?.FirstOrDefault(c => c.Expandable);
            if (group != null) Ui.Wait(w.Explorer.ExpandNode(group), 30000);
            ShotMain("01-explorer");
        }, "nav", "core.icons");

        ConsoleTab? console = null;
        Page("02-console", () =>
        {
            const string sql = "SELECT id, customer_id, status, ordered_at, total, note\nFROM orders\nWHERE status IN ('paid', 'shipped')\nORDER BY ordered_at DESC\nLIMIT 200;\n\nSELECT status, COUNT(*) AS n, SUM(total) AS amount\nFROM orders\nGROUP BY status\nORDER BY n DESC;\n";
            console = MainWindow.OpenConsole(conn, "main", "", sql, autorun: true);
            WaitIdle(mainHost.Frame, MainSize);
            Ui.Wait(console.Ready, 60000);
            ShotMain("02-console");
        }, "lang.tokens", "lang.split");

        TableTab? table = null;
        Page("03-table-edits", () =>
        {
            table = MainWindow.OpenTable(conn, "main", "customers", "");
            WaitIdle(mainHost.Frame, MainSize);
            Ui.Wait(table.Loaded, 60000);
            var m = table.ResultGrid.Model;
            int Col(string name) => m.Columns.FindIndex(c => c.Name == name);
            if (m.RowCount < 6) throw new InvalidOperationException("customers 表的行数不够：" + m.RowCount);
            m.SetValue(0, Col("name"), L.IsZh ? "张三（已改）" : "Alice (edited)");
            m.SetValue(1, Col("city"), null);
            m.SetValue(2, Col("balance"), 1234.5);
            m.ToggleDelete(new[] { 4 });
            var added = m.AddRow();
            m.SetValue(added, Col("name"), L.IsZh ? "新客户" : "New customer");
            m.SetValue(added, Col("email"), "new@example.com");
            ShotMain("03-table-edits");
        }, "lang.tokens", "grid.changeset");

        Page("04-value-json", () =>
        {
            if (table == null) throw new InvalidOperationException("表格页没有打开");
            var m = table.ResultGrid.Model;
            ExpectDialog("04-value-json", () => table.ResultGrid.OpenValuePanel(0, m.Columns.FindIndex(c => c.Name == "profile")));
        }, "grid.cell_text");

        Page("05-designer", () =>
        {
            MainWindow.OpenDesigner(conn, "main", "orders", "");
            ShotMain("05-designer");
        });

        Page("06-ddl", () =>
        {
            MainWindow.OpenDdl(conn, "main", "table", "orders", "");
            ShotMain("06-ddl");
        }, "lang.tokens");

        Page("07-erd", () =>
        {
            MainWindow.OpenErd(conn, "main", "");
            ShotMain("07-erd");
        }, "render.erd");

        Page("08-agent", () =>
        {
            if (console != null) w.Workbench.Activate(console);
            w.ToggleAgent(true);
            WaitIdle(mainHost.Frame, MainSize);
            if (!Ui.WaitFor(() => w.Agent.Store != null, 10000)) throw new InvalidOperationException("AI 面板没有建好会话列表");
            Ui.Wait(w.Agent.Store!.Open(seed.Str("conversation_id")), 30000);
            ShotMain("08-agent", new Size(1440, 900));
        }, "md.parse", "render.chart", "render.mermaid", "lang.tokens");

        // ---------- 图表、Mermaid、Markdown、ER 图：三端共用核心的 selftest.samples（§8.12） ----------
        var samples = Ui.Wait(Core.Obj("selftest.samples", new JObj()), 30000);
        var charts = samples.ArrOrEmpty("charts").Objs().ToList();
        var mermaid = samples.ArrOrEmpty("mermaid").Objs().ToList();
        for (var i = 0; i < charts.Count; i++)
        {
            var chart = charts[i].ObjOrEmpty("chart");
            var file = $"10-chart-{i + 1:00}-{Slug(chart.ObjOrEmpty("option").ArrOrEmpty("series").Objs().FirstOrDefault()?.Str("type") ?? "chart")}";
            Page(file, () => ShotBlock(file, new ChartBlock("local", "", chart) { ChartHeight = 360 }, 760, 460), "render.chart");
        }
        for (var i = 0; i < mermaid.Count; i++)
        {
            var code = mermaid[i].Str("code");
            var file = $"11-mermaid-{i + 1:00}-{Slug(code.TrimStart().Split(new[] { ' ', '\n', '\r' }, 2)[0])}";
            Page(file, () => ShotBlock(file, new DiagramBlock("local", null, code), 760, 0), "render.mermaid");
        }
        Page("12-markdown", () =>
        {
            var md = new MarkdownView { Server = "local", LemiBlock = LemiBlock };
            md.SetMarkdown(samples.Str("markdown"));
            ShotBlock("12-markdown", K.Pad(md, 16), 760, 0);
        }, "md.parse", "render.chart", "render.mermaid");
        var erds = samples.ArrOrEmpty("erd").Objs().ToList();
        for (var i = 0; i < erds.Count; i++)
        {
            var request = erds[i].ObjOrEmpty("request");
            var file = $"13-erd-{i + 1:00}";
            Page(file, () =>
            {
                var r = Ui.Wait(Core.Obj("render.erd", request), 30000);
                var scene = r.ObjOrEmpty("scene");
                var view = new SceneView { Scene = scene, HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top };
                ShotBlock(file, view, Math.Min(1600, Math.Max(400, scene.Num("w") + 24)), Math.Min(1600, Math.Max(200, scene.Num("h") + 24)));
            }, "render.erd");
        }

        // ---------- 对话框 ----------
        var local = AppState.Local!;
        Page("20-dialog-connection-new", () => ExpectDialog("20-dialog-connection-new", () => ConnectionDialog.Open(local, ws, null)));
        Page("21-dialog-connection-edit", () => ExpectDialog("21-dialog-connection-edit", () => ConnectionDialog.Open(local, ws, conn)));
        Page("22-dialog-server-add", () => ExpectDialog("22-dialog-server-add", () => ServerDialogs.Add()));
        Page("23-dialog-export", () => ExpectDialog("23-dialog-export", () => ExportDialog.Open(conn, "main", "customers", "")));

        // ---------- 设置各页 ----------
        var sw = SettingsWindow.ForSelfTest("general");
        var settingsRoot = (FrameworkElement)sw.Content;
        sw.Content = null;
        var settingsSize = new Size(960, 680);
        foreach (var p in SettingsWindow.Pages.Where(p => p.Available))
        {
            var file = "30-settings-" + p.Id;
            Page(file, () =>
            {
                sw.Go(p.Id, "local", ws);
                dialogHost.Set(settingsRoot, settingsSize);
                WaitIdle(dialogHost.Frame, settingsSize);
                Shot(file, dialogHost, settingsSize);
            });
        }

        // ---------- 第二轮：监控、数据库账号、备份、健康检查、报告、定时任务（通知与实例管理在设置各页里） ----------
        w.ToggleAgent(false);
        Page("40-monitor", () =>
        {
            MonitorModule.Open(conn);
            ShotMain("40-monitor");
        }, "render.chart");
        Page("41-dbusers", () =>
        {
            // 示例库是 SQLite，没有账号管理能力：截到的是「不支持」的状态页
            DbUsersModule.Open(conn);
            ShotMain("41-dbusers");
        });
        Page("42-backup-plans", () =>
        {
            BackupModule.Open(w, "plans");
            ShotMain("42-backup-plans");
        });
        Page("43-backup-targets", () =>
        {
            BackupModule.Open(w, "targets");
            ShotMain("43-backup-targets");
        });
        Page("44-health", () =>
        {
            HealthModule.Open(w, cid);
            ShotMain("44-health");
        }, "render.chart");
        Page("45-reports", () =>
        {
            w.ShowRail("reports");
            ReportsModule.OpenReport(AppState.Local!, ws, seed.Str("report_id"));
            ShotMain("45-reports", new Size(1440, 900));
        }, "md.parse", "render.chart", "render.mermaid");
        Page("46-agent-tasks", () =>
        {
            w.ShowExplorer();
            TasksModule.Open(w);
            ShotMain("46-agent-tasks");
        });

        // ---------- 第三轮：四种新库的专属视图 ----------
        // selftest.seed 只有 SQLite 示例库：PG 设计器、Mongo 结构页与文档编辑、Redis 键视图与监控面板、ES 索引结构与文档编辑
        // 用各驱动自带的样例数据构造（不访问网络），离屏渲染出图
        foreach (var (prefix, pages) in new (string, Func<IEnumerable<(string Name, double Width, double Height, Func<FrameworkElement> Build)>>)[]
                 {
                     ("60-pg", PostgresUi.SelfTestPages), ("61-mongo", MongoUi.SelfTestPages), ("62-redis", RedisUi.SelfTestPages), ("63-es", ElasticUi.SelfTestPages),
                     ("64-backup", BackupRestoreWizard.SelfTestPages),
                 })
        {
            List<(string Name, double Width, double Height, Func<FrameworkElement> Build)> list;
            try { list = pages().ToList(); }
            catch (Exception e)
            {
                Pages.Add(Json.O("name", prefix, "status", "failed", "error", e.Message));
                continue;
            }
            foreach (var item in list)
            {
                var file = prefix + "-" + Slug(item.Name);
                Page(file, () => ShotRaw(file, item.Build(), item.Width, item.Height));
            }
        }

        // ---------- 深色 ----------
        // 先回收已经取下来的图表块，免得它们收到换主题通知后还去请求重绘
        GC.Collect();
        GC.WaitForPendingFinalizers();
        GC.Collect();
        Theme.Mode = "dark";
        Ui.Wait(Core.ReloadPalette(true), 30000);
        Page("50-dark-console", () =>
        {
            w.ToggleAgent(false);
            if (console != null) w.Workbench.Activate(console);
            ShotMain("50-dark-console");
        }, "lang.tokens");
        Page("51-dark-table", () =>
        {
            if (table != null) w.Workbench.Activate(table);
            ShotMain("51-dark-table");
        });
        Page("52-dark-agent", () =>
        {
            w.ToggleAgent(true);
            ShotMain("52-dark-agent", new Size(1440, 900));
        }, "md.parse", "render.chart", "render.mermaid");
        if (charts.Count > 0)
            Page("53-dark-chart", () => ShotBlock("53-dark-chart", new ChartBlock("local", "", charts[0].ObjOrEmpty("chart")) { ChartHeight = 360 }, 760, 460), "render.chart");
        if (mermaid.Count > 0)
            Page("54-dark-mermaid", () => ShotBlock("54-dark-mermaid", new DiagramBlock("local", null, mermaid[0].Str("code")), 760, 0), "render.mermaid");
        Page("55-dark-dialog-connection", () => ExpectDialog("55-dark-dialog-connection", () => ConnectionDialog.Open(local, ws, conn)));
        Page("56-dark-settings-general", () =>
        {
            sw.Go("general");
            dialogHost.Set(settingsRoot, settingsSize);
            WaitIdle(dialogHost.Frame, settingsSize);
            Shot("56-dark-settings-general", dialogHost, settingsSize);
        });

        UiState.Flush();
    }

    // ================= 页面与取图 =================

    /// <summary>
    /// 跑一页并记录结果：期间界面日志没有新错误为 ok；新错误全是核心还没实现的方法（not_implemented）为 degraded；否则 failed。
    /// needs 是这一页依赖的核心方法，开头探测到没实现时也记为 degraded。
    /// </summary>
    private static void Page(string name, Action act, params string[] needs)
    {
        if (only != null && name.IndexOf(only, StringComparison.OrdinalIgnoreCase) < 0) return;
        var errors0 = Log.ErrorCount;
        var nim0 = Core.NotImplementedHits;
        var sw = Stopwatch.StartNew();
        var status = "ok";
        var detail = new List<string>();
        try { act(); }
        catch (Exception e)
        {
            status = "failed";
            detail.Add(e.GetType().Name + "：" + e.Message);
            Log.Error($"自测页面 {name} 出错：{e}");
        }
        var errors = Log.ErrorsSince(errors0).Where(x => !x.StartsWith("自测页面 ", StringComparison.Ordinal)).ToList();
        var missingHere = needs.Where(Missing.Contains).ToList();
        if (status == "ok" && errors.Count > 0)
        {
            var allNim = (Core.NotImplementedHits > nim0 || missingHere.Count > 0) && errors.All(IsNotImplemented);
            status = allNim ? "degraded" : "failed";
            detail.AddRange(errors.Take(6));
        }
        else if (status == "ok" && missingHere.Count > 0) status = "degraded";
        var entry = Json.O("name", name, "status", status, "ms", sw.ElapsedMilliseconds);
        if (File.Exists(IOPath.Combine(dir, name + ".png"))) entry["file"] = name + ".png";
        if (missingHere.Count > 0) entry["core_missing"] = Json.A(missingHere);
        if (detail.Count > 0) entry["error"] = string.Join("\n", detail);
        Pages.Add(entry);
        Log.Info($"自测页面 {name}：{status}（{sw.ElapsedMilliseconds} ms）");
    }

    private static bool IsNotImplemented(string line) =>
        line.Contains("not_implemented") || line.Contains("没有接上") || line.Contains(L.T("errors.not_implemented"))
        || Missing.Any(m => line.Contains(m));

    private static void ShotMain(string name, Size? size = null)
    {
        var s = size ?? MainSize;
        mainHost!.Set(mainHost.Frame.Child as FrameworkElement ?? throw new InvalidOperationException("主窗口内容丢了"), s);
        WaitIdle(mainHost.Frame, s);
        Shot(name, mainHost, s);
        if (size != null) mainHost.Set((FrameworkElement)mainHost.Frame.Child!, MainSize);
    }

    /// <summary>单个组件（图表、Mermaid、Markdown）：宽度固定；height 为 0 时按内容高度（最高 1600）</summary>
    private static void ShotBlock(string name, FrameworkElement block, double width, double height)
    {
        var host = blockHost!;
        var size = new Size(width, height > 0 ? height : 400);
        host.Set(K.Pad(block, 12), size);
        WaitIdle(host.Frame, size);
        if (height <= 0) size = host.Fit(width, 1600);
        Shot(name, host, size);
        host.Clear();
    }

    /// <summary>整页视图（驱动的样例页）：按给定大小原样取图，不加边距；height 为 0 时按内容高度（最高 1600）</summary>
    private static void ShotRaw(string name, FrameworkElement view, double width, double height)
    {
        var host = blockHost!;
        var size = new Size(width, height > 0 ? height : 400);
        host.Set(view, size);
        WaitIdle(host.Frame, size);
        if (height <= 0) size = host.Fit(width, 1600);
        Shot(name, host, size);
        host.Clear();
    }

    private static void ExpectDialog(string name, Action open)
    {
        expectDialog = name;
        dialogShot = false;
        try { open(); }
        finally { expectDialog = null; }
        if (!dialogShot) throw new InvalidOperationException("没有弹出对话框");
    }

    /// <summary>Dialog.ShowModal 的自测钩子：把对话框内容取下来离屏渲染（窗口本身从不显示）</summary>
    private static void OnDialog(Dialog d)
    {
        var name = expectDialog;
        if (name == null || dialogShot || d.Content is not FrameworkElement content) return;
        d.Content = null;
        var host = dialogHost!;
        var height = double.IsNaN(d.Height) ? 0 : d.Height;
        var size = new Size(d.Width, height > 0 ? height : 400);
        host.Set(content, size);
        // 窗口本身从不显示，它的 Loaded 不会来；不少对话框在 Loaded 里取数据（驱动清单、完整的值……），这里补发一次
        Ui.DoEvents();
        d.RaiseEvent(new RoutedEventArgs(FrameworkElement.LoadedEvent, d));
        WaitIdle(host.Frame, size);
        if (height <= 0) size = host.Fit(d.Width, 1000);
        Shot(name, host, size);
        host.Clear();
        dialogShot = true;
    }

    private static FrameworkElement? LemiBlock(JObj blk)
    {
        var id = blk.Str("id");
        if (id.Length == 0) return null;
        return blk.Str("kind") switch
        {
            "chart" => new ChartBlock("local", id),
            "diagram" => new DiagramBlock("local", id, ""),
            "table" => new ResultTableBlock("local", id, blk.Str("caption")),
            _ => null,
        };
    }

    /// <summary>等页面安静下来：没有转圈的加载指示（连续几次检查），最多等 timeoutMs</summary>
    private static void WaitIdle(FrameworkElement root, Size size, int timeoutMs = 20000)
    {
        var end = DateTime.UtcNow.AddMilliseconds(timeoutMs);
        var quiet = 0;
        while (DateTime.UtcNow < end)
        {
            Settle(root, size);
            if (HasSpinner(root)) quiet = 0;
            else if (++quiet >= 3) break;
            Thread.Sleep(60);
        }
        Ui.Pump(150);
        Settle(root, size);
    }

    private static bool HasSpinner(DependencyObject d)
    {
        if (d is Spinner { IsVisible: true }) return true;
        var n = VisualTreeHelper.GetChildrenCount(d);
        for (var i = 0; i < n; i++)
            if (HasSpinner(VisualTreeHelper.GetChild(d, i))) return true;
        return false;
    }

    private static void Settle(FrameworkElement root, Size size)
    {
        for (var i = 0; i < 3; i++)
        {
            Ui.DoEvents();
            root.Measure(size);
            root.Arrange(new Rect(size));
            root.UpdateLayout();
        }
    }

    private static void Shot(string name, OffscreenHost host, Size size)
    {
        var frame = host.Frame;
        host.Resize(size);
        Settle(frame, size);
        var rtb = new RenderTargetBitmap((int)Math.Ceiling(size.Width * scale), (int)Math.Ceiling(size.Height * scale), 96 * scale, 96 * scale, PixelFormats.Pbgra32);
        var bg = new DrawingVisual();
        using (var dc = bg.RenderOpen()) dc.DrawRectangle(Theme.BrushOf(Theme.Bg), null, new Rect(size));
        rtb.Render(bg);
        rtb.Render(frame);
        var enc = new PngBitmapEncoder();
        enc.Frames.Add(BitmapFrame.Create(rtb));
        using (var fs = File.Create(IOPath.Combine(dir, name + ".png"))) enc.Save(fs);
        shots++;
    }

    // ================= 核心能力探测 =================

    /// <summary>逐个调一次可能还没实现的方法：回 not_implemented 的记下来（报告里列出，依赖它们的页面记为 degraded）</summary>
    private static void ProbeCore()
    {
        var probes = new (string Method, JObj Params)[]
        {
            ("core.icons", new JObj()),
            ("core.palette", Json.O("theme", "light")),
            ("lang.tokens", Json.O("language", "sql:sqlite", "text", "select 1")),
            ("lang.split", Json.O("language", "sql:sqlite", "text", "select 1; select 2")),
            ("lang.statement_at", Json.O("language", "sql:sqlite", "text", "select 1", "pos", 3)),
            ("lang.format", Json.O("language", "sql:sqlite", "text", "select 1")),
            ("grid.copy", Json.O("format", "tsv", "columns", new JArr(), "rows", new JArr())),
            ("grid.cell_text", Json.O("value", "x", "type", "text")),
            ("grid.changeset", Json.O("db", "main", "table", "t", "key", new JArr(), "columns", new JArr(), "edits", new JArr())),
            ("md.parse", Json.O("text", "# a")),
            ("render.chart", Json.O("chart", Json.O("kind", "echarts", "option", new JObj()), "width", 100, "height", 100, "theme", "light")),
            ("render.mermaid", Json.O("code", "graph TD; A-->B", "theme", "light")),
            ("render.erd", Json.O("tables", new JArr(), "fks", new JArr(), "theme", "light", "options", new JObj())),
        };
        foreach (var (m, p) in probes)
        {
            try { Ui.Wait(Core.Call(m, p), 15000); }
            catch (CoreError e) when (e.Code == "not_implemented") { Missing.Add(m); }
            catch (Exception) { }
        }
        lock (Core.NotImplemented) Missing.UnionWith(Core.NotImplemented);
    }

    /// <summary>文件名里用的短名：只留字母数字与连字符</summary>
    private static string Slug(string s)
    {
        var sb = new StringBuilder();
        foreach (var c in s.ToLowerInvariant())
            if (c is >= 'a' and <= 'z' or >= '0' and <= '9') sb.Append(c);
            else if (sb.Length > 0 && sb[sb.Length - 1] != '-') sb.Append('-');
        var r = sb.ToString().Trim('-');
        return r.Length == 0 ? "x" : r.Length > 24 ? r.Substring(0, 24) : r;
    }

    private static void ProbeNav(string cid)
    {
        try { Ui.Wait(Core.Get("local", $"/connections/{cid}/nav", Json.O("path", "[]")), 15000); }
        catch (CoreError e) when (e.Status == 404 || e.Code is "not_found" or "not_implemented") { Missing.Add("nav"); }
        catch (Exception) { }
    }

    // ================= 报告 =================

    private static void WriteReport(string lang, bool ok, TimeSpan elapsed)
    {
        var counts = new JObj();
        foreach (var g in Pages.Objs().GroupBy(p => p.Str("status"))) counts[g.Key] = g.Count();
        var report = Json.O(
            "ok", ok,
            "ui", "windows",
            "version", AppInfo.Version,
            "core_version", Core.Version,
            "os", AppInfo.OsVersion,
            "lang", lang,
            "scale", scale,
            "seconds", Math.Round(elapsed.TotalSeconds, 1),
            "images", shots,
            "counts", counts,
            "core_missing", Json.A(Missing.OrderBy(x => x, StringComparer.Ordinal)),
            "problems", Json.A(Problems),
            "ui_errors", Log.ErrorCount,
            "pages", Pages);
        try { File.WriteAllText(IOPath.Combine(dir, "report.json"), Json.Pretty(report), new UTF8Encoding(false)); }
        catch (Exception e) { Console.WriteLine("写 report.json 失败：" + e.Message); }
    }

    private static void SaveCoreLog()
    {
        try
        {
            if (Core.State != Core.Phase.Ready) return;
            var r = Ui.Wait(Core.Obj("core.logs", Json.O("tail", 2000)), 5000);
            var sb = new StringBuilder();
            foreach (var l in r.ArrOrEmpty("lines").Objs()) sb.Append(l.Str("level")).Append(' ').AppendLine(l.Str("text"));
            File.WriteAllText(IOPath.Combine(dir, "core.log"), sb.ToString(), new UTF8Encoding(false));
        }
        catch { }
    }
}

/// <summary>
/// 离屏宿主：一个从不显示的 HwndSource（WS_POPUP 不带 WS_VISIBLE，不进任务栏、不抢焦点），让挂上去的元素有 PresentationSource，
/// Loaded 事件与 IsVisible 和真窗口里一样；取图用 RenderTargetBitmap，与屏幕无关。
/// </summary>
internal sealed class OffscreenHost : IDisposable
{
    private readonly HwndSource source;
    public readonly Border Frame = new();

    public OffscreenHost()
    {
        var p = new HwndSourceParameters("LemiSelfTest")
        {
            WindowStyle = unchecked((int)0x80000000),               // WS_POPUP
            ExtendedWindowStyle = 0x08000000 | 0x00000080,           // WS_EX_NOACTIVATE | WS_EX_TOOLWINDOW
            PositionX = -32000,
            PositionY = -32000,
            Width = 1,
            Height = 1,
        };
        source = new HwndSource(p) { SizeToContent = SizeToContent.WidthAndHeight };
        Frame.SetResourceReference(Border.BackgroundProperty, TK.Bg);
        Frame.SetResourceReference(TextElement.ForegroundProperty, TK.Text);
        Frame.SetResourceReference(TextElement.FontFamilyProperty, TK.UiFont);
        TextElement.SetFontSize(Frame, Theme.UiSize);
        TextOptions.SetTextFormattingMode(Frame, TextFormattingMode.Display);
        Frame.UseLayoutRounding = true;
        Frame.SnapsToDevicePixels = true;
        source.RootVisual = Frame;
    }

    public void Set(FrameworkElement content, Size size)
    {
        if (!ReferenceEquals(Frame.Child, content))
        {
            Frame.Child = null;
            Region.Detach(content);
            Frame.Child = content;
        }
        Resize(size);
    }

    public void Resize(Size size)
    {
        Frame.Width = size.Width;
        Frame.Height = size.Height;
    }

    /// <summary>宽度固定、高度按内容（不超过 maxHeight）</summary>
    public Size Fit(double width, double maxHeight)
    {
        Frame.Height = double.NaN;
        Frame.Width = width;
        Frame.Measure(new Size(width, double.PositiveInfinity));
        var h = Math.Min(maxHeight, Math.Max(80, Math.Ceiling(Frame.DesiredSize.Height)));
        var size = new Size(width, h);
        Resize(size);
        return size;
    }

    public void Clear() => Frame.Child = null;

    public void Dispose()
    {
        try
        {
            Frame.Child = null;
            source.RootVisual = null;
            source.Dispose();
        }
        catch { }
    }
}
