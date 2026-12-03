using System.Diagnostics;
using System.IO;
using System.Windows;
using System.Windows.Controls;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 程序生命周期：单实例 → 启动核心（隐藏窗口、握手；失败时启动页显示原因与「重新启动」）→ 主窗口 → 事件接线 →
/// 跟随系统深浅色 → 关闭窗口按设置退出或最小化到托盘（§9.5）→ 退出前确认未完成的工作 → core.shutdown。
/// </summary>
internal static class AppHost
{
    public static Application App = null!;
    private static TrayIcon? tray;
    private static SingleInstance? single;
    /// <summary>界面运行期间一直持有（会话内的名字，不带 Global\）：卸载程序据此提示先退出 Lemi（installer/Lemi.iss）</summary>
    private static Mutex? runningMutex;
    private static readonly List<string> PendingArgs = new();
    private static BootWindow? boot;

    public static int Run(string[] args)
    {
        single = SingleInstance.Acquire(args);
        if (single == null) return 0;
        runningMutex = new Mutex(false, "LemiDesktopApp");
        Ui.Init();
        App = new Application { ShutdownMode = ShutdownMode.OnExplicitShutdown };
        App.DispatcherUnhandledException += (_, e) =>
        {
            Log.Error("界面线程未处理的异常：" + e.Exception);
            Toast.Error(e.Exception.Message);
            e.Handled = true;
        };
        AppDomain.CurrentDomain.UnhandledException += (_, e) => Log.Error("未处理的异常：" + e.ExceptionObject);
        Core.DataOverride = Arg(args, "--data");
        try
        {
            var logDir = IOPath.Combine(Core.DataOverride ?? AppInfo.DefaultDataDir, "logs");
            Directory.CreateDirectory(logDir);
            Log.FilePath = IOPath.Combine(logDir, "ui-windows.log");
        }
        catch { }
        Log.Info($"Lemi {AppInfo.Version} 启动（{AppInfo.OsVersion}）");
        Theme.Mode = "system";
        Theme.Apply(null, Theme.SystemIsDark());
        Styles.Install(App);
        WireEvents();
        PendingArgs.AddRange(args.Where(a => !a.StartsWith("--", StringComparison.Ordinal) && File.Exists(a)));
        single.Received += a => Ui.Post(() => OnSecondInstance(a));
        boot = new BootWindow();
        boot.Show();
        Ui.Run(Start);
        App.Run();
        tray?.Dispose();
        single.Dispose();
        runningMutex.Dispose();
        return 0;
    }

    private static string? Arg(string[] args, string name)
    {
        var i = Array.IndexOf(args, name);
        return i >= 0 && i + 1 < args.Length ? args[i + 1] : null;
    }

    /// <summary>核心事件 → 全局状态（先接线再启动：事件可能早于 core.hello 的响应到达）</summary>
    internal static void WireEvents()
    {
        Core.On("server.state", AppState.OnServerState);
        Core.On("server.event", AppState.OnServerEvent);
        Core.On("service.state", p =>
        {
            AppState.Service = p;
            if (AppState.Local is { } l) l.Service = p;
            AppState.ServiceChanged.Notify();
            tray?.Update();
        });
        Core.On("core.fatal", p =>
        {
            var msg = p.Str("code") == "locked" ? L.T("win.boot.locked") : p.Str("message");
            Log.Error("核心无法继续运行：" + p.Str("code") + " " + p.Str("message"));
            Core.Problem = msg;
            if (MainWindow.Instance == null) boot?.ShowError(msg);
            else Toast.Error(msg);
        });
        WorkspaceTools.Install();
    }

    /// <summary>启动页上的「重新启动」</summary>
    public static void Retry() => Ui.Run(Start);

    private static async Task Start()
    {
        boot?.ShowStarting();
        var dark = Theme.SystemIsDark();
        var ok = await Core.RestartAsync(L.DefaultLang(), dark);
        if (!ok)
        {
            boot?.ShowError(Core.Problem ?? "");
            return;
        }
        await AfterHello();
        if (MainWindow.Instance == null)
        {
            Modules.RegisterAll();
            var w = new MainWindow();
            App.MainWindow = w;
            if (Settings.RestoreTabs) w.Workbench.Restore();
            w.Show();
            boot?.Close();
            boot = null;
            w.Activated += (_, _) => Presence(true);
            w.Deactivated += (_, _) => Presence(false);
            w.Workbench.ActiveChanged.Watch(App, () => Presence(w.IsActive));
            foreach (var a in PendingArgs) OpenFile(a);
            PendingArgs.Clear();
            Updates.AfterStart();
        }
        SystemEvents.UserPreferenceChanged += (_, e) =>
        {
            if (e.Category == UserPreferenceCategory.General && Settings.ThemeMode == "system")
                Ui.Post(() => Ui.Run(() => ApplyTheme()));
        };
        tray = new TrayIcon();
        tray.Update();
    }

    /// <summary>握手之后：设置、语言、主题、服务器清单、对外服务状态</summary>
    internal static async Task AfterHello()
    {
        var hello = Core.Hello;
        Settings.Load(hello.Obj("settings"));
        Theme.Zoom = Settings.Zoom;
        var lang = hello.Str("lang", L.Lang);
        if (lang != L.Lang) await Core.LoadResources(lang, Theme.Dark);
        AppState.ResetSeq();
        AppState.SetServers(hello.ArrOrEmpty("servers"));
        AppState.Service = AppState.Local?.Service ?? new JObj();
        AppState.ServiceChanged.Notify();
        await ApplyTheme();
        try
        {
            AppState.Service = await Core.Obj("service.get");
            AppState.ServiceChanged.Notify();
        }
        catch { }
    }

    public static async Task ApplyTheme()
    {
        Theme.Mode = Settings.ThemeMode;
        var dark = Theme.EffectiveDark(Theme.Mode);
        if (dark != Theme.Dark || IconSet.Count == 0) await Core.ReloadPalette(dark);
    }

    public static void SetTheme(string mode) => Ui.Run(async () =>
    {
        await Settings.Set(Json.O("theme", mode));
        await ApplyTheme();
    });

    /// <summary>切换语言：保存设置、重新取文案；界面上已经建好的文字要重启后才全部换过来</summary>
    public static void SetLanguage(string lang) => Ui.Run(async () =>
    {
        if (lang == L.Lang) return;
        await Settings.Set(Json.O("lang", lang));
        await Core.LoadResources(lang, Theme.Dark);
        if (Dialogs.Confirm(L.T("settings.language"), L.T("win.settings.langRestart"), L.T("client.core.restart"))) Restart();
    });

    public static async Task RestartCore()
    {
        var ok = await Core.RestartAsync(L.Lang, Theme.Dark);
        if (!ok)
        {
            Toast.Error(Core.Problem ?? L.T("client.core.exited"));
            return;
        }
        await AfterHello();
        AppState.InvalidateServer("local");
        foreach (var s in AppState.Servers) AppState.InvalidateServer(s.Id);
        Toast.Success(L.T("win.boot.restarted"));
    }

    /// <summary>重新启动整个程序（新进程等本进程退出后再拿单实例锁）</summary>
    public static void Restart()
    {
        try
        {
            var exe = Process.GetCurrentProcess().MainModule!.FileName!;
            var args = "--after " + Process.GetCurrentProcess().Id + (Core.DataOverride != null ? " --data \"" + Core.DataOverride + "\"" : "");
            Process.Start(new ProcessStartInfo(exe, args) { UseShellExecute = false });
        }
        catch (Exception e)
        {
            Toast.Error(e.Message);
            return;
        }
        MainWindow.Instance?.Quit();
    }

    /// <summary>窗口在前台 / 当前工作空间（智能体的工作区工具优先发给前台的客户端）</summary>
    private static void Presence(bool visible)
    {
        var active = MainWindow.Instance?.Workbench.Active;
        foreach (var s in AppState.Servers.Where(x => x.Connected))
        {
            var ws = active?.ServerId == s.Id ? active.WorkspaceId : s.Workspaces.FirstOrDefault()?.Id ?? "";
            _ = Core.Call("servers.presence", Json.O("id", s.Id, "visible", visible, "workspace", ws)).ContinueWith(_ => { }, TaskScheduler.Default);
        }
    }

    // ================= 第二个实例、打开文件 =================

    private static void OnSecondInstance(string[] args)
    {
        var w = MainWindow.Instance;
        if (w == null)
        {
            PendingArgs.AddRange(args.Where(File.Exists));
            return;
        }
        w.ShowFromTray();
        foreach (var a in args.Where(a => !a.StartsWith("--", StringComparison.Ordinal) && File.Exists(a))) OpenFile(a);
    }

    public static bool IsSqliteFile(string path) => IOPath.GetExtension(path).ToLowerInvariant() is ".sqlite" or ".sqlite3" or ".db" or ".db3";

    /// <summary>
    /// 打开文件（双击关联的文件、拖进窗口、菜单「打开 SQLite 文件」）：.sqlite / .db 就地打开成本机连接（desktop.md §5.3，
    /// 同一路径已有连接时复用）并在对象树里展开；.sql 文件在控制台打开
    /// </summary>
    public static void OpenFile(string path)
    {
        var ext = IOPath.GetExtension(path).ToLowerInvariant();
        var local = AppState.Local;
        var ws = local?.Workspaces.FirstOrDefault();
        if (local == null || ws == null) return;
        Ui.Run(async () =>
        {
            if (IsSqliteFile(path)) await OpenSqlite(path);
            else if (ext is ".sql" or ".txt")
            {
                var conn = (await AppState.Connections(local.Id, ws.Id)).List.FirstOrDefault();
                if (conn == null) return;
                var r = await Core.Obj("file.read_text", Json.O("path", path));
                MainWindow.OpenConsole(conn, conn.DefaultDb, "", r.Str("text"), title: IOPath.GetFileName(path), filePath: path, fileBom: r.Bool("bom"));
            }
        });
    }

    /// <summary>
    /// 就地打开 SQLite 文件（desktop.md §5.3）：建本机文件连接；同一空间里已有打开同一个文件的连接时核心直接返回它（reused），
    /// 然后在对象树里展开。路径检查（不是 SQLite、文件不见了、在数据目录里……）由核心做，错误按 errors.&lt;code&gt; 提示。
    /// </summary>
    public static async Task OpenSqlite(string path)
    {
        var local = AppState.Local;
        var ws = local?.Workspaces.FirstOrDefault();
        if (local == null || ws == null) return;
        var full = IOPath.GetFullPath(path);
        JObj conn;
        try
        {
            conn = await Core.Post(local.Id, $"/workspaces/{ws.Id}/connections", Json.O(
                "name", IOPath.GetFileNameWithoutExtension(full), "driver", "sqlite", "params", Json.O("file_mode", "local_path", "path", full)));
        }
        catch (Exception e)
        {
            Toast.Error(Errors.Text(e));
            return;
        }
        var id = conn.Str("id");
        AppState.InvalidateConns(local.Id, ws.Id);
        Toast.Success(conn.Bool("reused") ? L.T("client.sqlite_reused") : L.T("client.sqlite_opened", "name", IOPath.GetFileName(full)));
        var w = MainWindow.Instance;
        if (w != null && id.Length > 0)
        {
            w.ShowExplorer();
            await w.Explorer.RevealConnection(local.Id, ws.Id, id);
        }
    }

    /// <summary>新建空的 SQLite 库：先写一个空文件（0 字节当作新库），再按本机文件建连接（§5.3）</summary>
    public static async Task NewSqlite(string path)
    {
        try { await Core.Call("file.write_text", Json.O("path", path, "text", "")); }
        catch (Exception e)
        {
            Toast.Error(Errors.Text(e));
            return;
        }
        await OpenSqlite(path);
    }

    // ================= 关闭窗口（§9.5） =================

    /// <summary>关窗时是否只隐藏到托盘：设置了就按设置；没设置时开着对外服务首次询问（可记住），否则退出</summary>
    public static bool ShouldMinimizeToTray()
    {
        var action = Settings.CloseAction;
        if (action == "tray") return true;
        if (action == "quit") return false;
        if (!AppState.Service.Bool("enabled")) return false;
        var d = new Dialog(L.T("settings.close.ask_title"), 460);
        var remember = K.Check(L.T("settings.close.remember"), false);
        string? choice = null;
        d.SetBody(K.Col(12, K.Text(L.T("settings.close.ask_message"), 12.5, TK.Text2, wrap: true), remember));
        d.AddButton(L.T("settings.close.quit"), () => { choice = "quit"; d.Accept(); });
        d.AddButton(L.T("settings.close.tray"), () => { choice = "tray"; d.Accept(); }, BtnKind.Primary);
        d.ShowModal();
        if (choice == null) return true;
        if (remember.IsChecked == true) Ui.Run(() => Settings.Set(Json.O("close_action", choice)));
        return choice == "tray";
    }

    /// <summary>退出前列出未提交的表格改动、未提交的事务、正在运行的智能体与对外服务，确认后再退</summary>
    public static bool ConfirmQuit()
    {
        var w = MainWindow.Instance;
        var lines = new List<string>();
        if (w != null)
        {
            var tabs = w.Workbench.Tabs;
            var edits = tabs.Count(t => t is TableTab && t.Pending != null || t is ConsoleTab ct && ct.Pending != null && ct.Pending != L.T("client.console.pending_tx_short"));
            var tx = tabs.Count(t => t is ConsoleTab && t.Pending == L.T("client.console.pending_tx_short"));
            var designs = tabs.Count(t => t is DesignerTab && t.Pending != null);
            if (edits + designs > 0) lines.Add(L.T("client.quit.pending_edits", "n", edits + designs));
            if (tx > 0) lines.Add(L.T("client.quit.open_tx", "n", tx));
            // 运行中的任务：智能体对话，以及本机内核上的备份与还原（退出会中断它们；远程服务器上的不受影响）
            var running = (w.Agent.IsRunning ? 1 : 0) + BackupLive.RunningLocal;
            if (running > 0) lines.Add(L.T("client.quit.running_tasks", "n", running));
        }
        if (AppState.Service.Bool("enabled")) lines.Add(L.T("client.quit.service_running"));
        if (lines.Count == 0 || !Settings.ConfirmQuit && lines.All(l => l == L.T("client.quit.service_running"))) return true;
        return Dialogs.Confirm(L.T("client.quit.confirm_title"), string.Join("\n", lines.Select(l => "· " + l)), L.T("client.quit.quit"), true);
    }

    public static void ShowTray() => tray?.Show(true);

    /// <summary>在线升级的「安装并重启」已经确认过：直接退出，不再弹退出确认、不隐藏到托盘</summary>
    public static bool SkipQuitConfirm;

    public static void QuitNow()
    {
        SkipQuitConfirm = true;
        if (MainWindow.Instance is { } w) w.Quit();
        else
        {
            Shutdown();
        }
    }

    /// <summary>真正退出：保存、关核心、结束消息循环</summary>
    public static void Shutdown()
    {
        try { UiState.Flush(); }
        catch { }
        tray?.Dispose();
        tray = null;
        Core.ShutdownBlocking();
        App.Shutdown();
    }
}

/// <summary>启动页：核心启动中显示「正在启动…」；失败时显示原因、详细信息、重新启动与退出</summary>
internal sealed class BootWindow : Window
{
    private readonly Border body = new();

    public BootWindow()
    {
        Width = 440;
        SizeToContent = SizeToContent.Height;
        WindowStyle = WindowStyle.None;
        ResizeMode = ResizeMode.NoResize;
        WindowStartupLocation = WindowStartupLocation.CenterScreen;
        Title = "Lemi";
        if (AppIcon.Image is { } icon) Icon = icon;
        SetResourceReference(BackgroundProperty, TK.Bg);
        BorderThickness = new Thickness(1);
        SetResourceReference(BorderBrushProperty, TK.BorderStrong);
        body.Padding = new Thickness(24);
        Content = body;
        ShowStarting();
        MouseLeftButtonDown += (_, _) => { try { DragMove(); } catch { } };
        SourceInitialized += (_, _) => Theme.ApplyWindowFrame(this);
    }

    public void ShowError(string reason)
    {
        var details = reason + (Core.ProcessOutput.Length > 0 ? "\n\n" + Core.ProcessOutput : "");
        var text = K.Selectable(details, 11.5, TK.Text2, mono: true);
        var box = K.Box(K.Scroll(text), TK.CodeBg, 6, null, new Thickness(10));
        box.MaxHeight = 220;
        body.Child = K.Col(14,
            K.Row(10, K.Icon("error", 20, TK.Danger), K.Title(L.T("client.core.start_failed"), 15)),
            box,
            K.Row(8, K.Button(L.T("win.boot.copy"), () => Clipboard2.SetText(details)), K.Spacer(),
                K.Button(L.T("win.boot.quit"), () => AppHost.App.Shutdown()),
                K.Primary(L.T("client.core.restart"), AppHost.Retry)));
        Activate();
    }

    public void ShowStarting()
    {
        body.Child = K.Col(14, K.Row(12, new Image { Source = AppIcon.Image, Width = 40, Height = 40 }, K.Col(2, K.Title("Lemi", 17), K.Muted(L.T("client.core.starting")))));
    }
}
