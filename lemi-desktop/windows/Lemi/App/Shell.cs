using System.IO;
using System.IO.Pipes;
using System.Security.AccessControl;
using System.Security.Principal;
using System.Text;
using System.Windows;
using System.Windows.Controls;
using WinForms = System.Windows.Forms;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 单实例（docs/desktop.md §2.3）：命名互斥量判断是否已有实例；已有时把参数经命名管道交给它（它激活窗口、打开文件）后退出。
/// 管道只允许当前用户访问。--after &lt;pid&gt;：重启程序时先等旧进程退出。
/// </summary>
internal sealed class SingleInstance : IDisposable
{
    private readonly Mutex mutex;
    private readonly string pipeName;
    private volatile bool disposed;
    public event Action<string[]>? Received;

    private static string UserTag => (WindowsIdentity.GetCurrent().User?.Value ?? Environment.UserName).Replace('\\', '_');

    private SingleInstance(Mutex m, string pipe)
    {
        mutex = m;
        pipeName = pipe;
        new Thread(Listen) { IsBackground = true, Name = "lemi-single-instance" }.Start();
    }

    /// <summary>拿到单实例锁返回实例；已有实例时把参数交给它并返回 null</summary>
    public static SingleInstance? Acquire(string[] args)
    {
        var after = Array.IndexOf(args, "--after");
        if (after >= 0 && after + 1 < args.Length && int.TryParse(args[after + 1], out var pid))
        {
            try { System.Diagnostics.Process.GetProcessById(pid).WaitForExit(15000); }
            catch { }
        }
        var tag = UserTag;
        var m = new Mutex(true, @"Local\LemiDesktop-" + tag, out var created);
        var pipe = "LemiDesktop-" + tag;
        if (!created)
        {
            // 旧实例可能正在退出：稍等一下再试一次
            try { created = m.WaitOne(after >= 0 ? 10000 : 0); }
            catch (AbandonedMutexException) { created = true; }
        }
        if (created) return new SingleInstance(m, pipe);
        try
        {
            using var c = new NamedPipeClientStream(".", pipe, PipeDirection.Out);
            c.Connect(3000);
            var data = Encoding.UTF8.GetBytes(Json.Stringify(new JArr(args.Cast<object?>())) + "\n");
            c.Write(data, 0, data.Length);
            c.Flush();
        }
        catch (Exception e) { Log.Error("交给已运行的实例失败：" + e.Message); }
        m.Dispose();
        return null;
    }

    private void Listen()
    {
        while (!disposed)
        {
            try
            {
                var sec = new PipeSecurity();
                var me = WindowsIdentity.GetCurrent().User;
                if (me != null) sec.AddAccessRule(new PipeAccessRule(me, PipeAccessRights.ReadWrite, AccessControlType.Allow));
                using var s = new NamedPipeServerStream(pipeName, PipeDirection.In, 1, PipeTransmissionMode.Byte, PipeOptions.None, 0, 0, sec);
                s.WaitForConnection();
                using var r = new StreamReader(s, Encoding.UTF8);
                var line = r.ReadLine();
                if (line != null && Json.TryParse(line, out var v) && v is JArr a) Received?.Invoke(a.Strs().ToArray());
            }
            catch (Exception e)
            {
                if (disposed) return;
                Log.Error("单实例管道出错：" + e.Message);
                Thread.Sleep(1000);
            }
        }
    }

    public void Dispose()
    {
        disposed = true;
        try { mutex.ReleaseMutex(); }
        catch { }
        mutex.Dispose();
        // 叫醒等连接的线程，让它退出
        try
        {
            using var c = new NamedPipeClientStream(".", pipeName, PipeDirection.Out);
            c.Connect(200);
        }
        catch { }
    }
}

/// <summary>系统托盘（§9.5）：显示主窗口、对外服务开关与复制访问地址、正在运行的任务数、退出</summary>
internal sealed class TrayIcon : IDisposable
{
    private readonly WinForms.NotifyIcon icon;
    private bool balloonShown;

    public TrayIcon()
    {
        icon = new WinForms.NotifyIcon { Text = "Lemi", Icon = AppIcon.TrayIcon(), Visible = false };
        icon.DoubleClick += (_, _) => Ui.Post(() => MainWindow.Instance?.ShowFromTray());
        icon.MouseClick += (_, e) =>
        {
            if (e.Button == WinForms.MouseButtons.Left) Ui.Post(() => MainWindow.Instance?.ShowFromTray());
        };
        var menu = new WinForms.ContextMenuStrip();
        menu.Opening += (_, _) => Build(menu);
        icon.ContextMenuStrip = menu;
    }

    private static void Build(WinForms.ContextMenuStrip menu)
    {
        menu.Items.Clear();
        menu.Items.Add(L.T("client.tray.show"), null, (_, _) => Ui.Post(() => MainWindow.Instance?.ShowFromTray()));
        menu.Items.Add(new WinForms.ToolStripSeparator());
        var svc = AppState.Service;
        var on = svc.Bool("enabled");
        menu.Items.Add(on ? L.T("client.tray.service_off") : L.T("client.tray.service_on"), null, (_, _) => Ui.Post(() => Ui.Run(async () =>
        {
            if (on && !Dialogs.Confirm(L.T("service.title"), L.T("service.stop_confirm"), L.T("client.tray.service_off"), true)) return;
            if (!on && !svc.Bool("admin_exists"))
            {
                SettingsWindow.Open("service");
                return;
            }
            try
            {
                AppState.Service = await Core.Obj("service.set", Json.O("enabled", !on));
                AppState.ServiceChanged.Notify();
            }
            catch (Exception e) { Toast.Error(e); }
        })));
        var urls = svc.Strs("urls");
        var copy = new WinForms.ToolStripMenuItem(L.T("client.tray.copy_url"), null, (_, _) => Ui.Post(() => Clipboard2.SetText(urls.FirstOrDefault() ?? ""))) { Enabled = on && urls.Count > 0 };
        menu.Items.Add(copy);
        var running = MainWindow.Instance?.Agent.IsRunning == true ? 1 : 0;
        if (running > 0) menu.Items.Add(new WinForms.ToolStripMenuItem(L.T("client.tray.tasks", "n", running)) { Enabled = false });
        menu.Items.Add(new WinForms.ToolStripSeparator());
        menu.Items.Add(L.T("client.tray.quit"), null, (_, _) => Ui.Post(() =>
        {
            var w = MainWindow.Instance;
            if (w == null) AppHost.Shutdown();
            else w.Quit();
        }));
    }

    /// <summary>托盘图标的提示文字（对外服务状态）</summary>
    public void Update()
    {
        var t = "Lemi" + (AppState.Service.Bool("enabled") ? " · " + L.T("service.enabled") : "");
        icon.Text = t.Length > 63 ? t.Substring(0, 63) : t;
        // 开着对外服务时常驻托盘（关窗后在这里找回）
        if (AppState.Service.Bool("enabled") || Settings.CloseAction == "tray") icon.Visible = true;
    }

    public void Show(bool fromClose)
    {
        icon.Visible = true;
        if (fromClose && !balloonShown)
        {
            balloonShown = true;
            try { icon.ShowBalloonTip(4000, "Lemi", L.T("settings.close.tray_desc"), WinForms.ToolTipIcon.Info); }
            catch { }
        }
    }

    public void Dispose()
    {
        icon.Visible = false;
        icon.Dispose();
    }
}

/// <summary>诊断（关于 → 诊断）：核心日志（core.logs，打开期间 follow 实时追加）、界面日志、核心标准错误输出</summary>
internal static class Diagnostics
{
    public static void Show()
    {
        var d = new Dialog(L.T("client.about.diagnostics"), 860, 600, resizable: true);
        var text = new TextBox
        {
            IsReadOnly = true, AcceptsReturn = true, TextWrapping = TextWrapping.NoWrap, VerticalContentAlignment = VerticalAlignment.Top,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalScrollBarVisibility = ScrollBarVisibility.Auto, FontSize = 11.5, Padding = new Thickness(8),
        };
        text.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        var sb = new StringBuilder();
        void Line(JObj l) => sb.Append(Fmt.Time(l.Num("at"))).Append(' ').Append(l.Str("level").ToUpperInvariant().PadRight(5)).Append(' ').AppendLine(l.Str("text"));
        IDisposable? sub = null;
        d.SetBody(text);
        d.AddButton(L.T("client.about.open_data_dir"), () => MainWindow.OpenUrl(Core.DataDir), BtnKind.Ghost);
        d.AddButton(L.T("client.about.copy_logs"), () => Clipboard2.SetText(text.Text));
        d.AddButton(L.T("common.close"), d.Cancel, BtnKind.Primary);
        d.Loaded += (_, _) => Ui.Run(async () =>
        {
            sb.AppendLine("# Lemi " + AppInfo.Version + " · core " + Core.Version + " · " + AppInfo.OsVersion);
            sb.AppendLine("# " + L.T("client.about.data_dir") + "：" + Core.DataDir);
            sb.AppendLine();
            try
            {
                var r = await Core.Obj("core.logs", Json.O("tail", 500, "follow", true));
                foreach (var l in r.ArrOrEmpty("lines").Objs()) Line(l);
            }
            catch (Exception e) { sb.AppendLine(Errors.Text(e)); }
            sb.AppendLine();
            sb.AppendLine("# ui-windows.log");
            sb.AppendLine(Log.RecentText());
            if (Core.ProcessOutput.Length > 0)
            {
                sb.AppendLine();
                sb.AppendLine("# stderr");
                sb.AppendLine(Core.ProcessOutput);
            }
            text.Text = sb.ToString();
            text.ScrollToEnd();
            sub = Core.On("core.log", l =>
            {
                Line(l);
                text.Text = sb.ToString();
                text.ScrollToEnd();
            });
        });
        d.Closed += (_, _) =>
        {
            sub?.Dispose();
            _ = Core.Call("core.logs", Json.O("tail", 0, "follow", false)).ContinueWith(_ => { }, TaskScheduler.Default);
        };
        d.ShowModal();
    }
}

/// <summary>活动栏「收藏的 SQL」：当前空间的收藏，双击在对应连接的控制台打开</summary>
internal sealed class SavedQueriesPanel : Border
{
    private readonly MainWindow main;
    private readonly StackPanel list = new();
    private readonly Field search = new("", "");
    private readonly TextBlock title = K.Semi("", 12, TK.Text2);

    public SavedQueriesPanel(MainWindow main)
    {
        this.main = main;
        SetResourceReference(BackgroundProperty, TK.Chrome);
        search.Placeholder = L.T("common.search");
        search.Changed += _ => Ui.Coalesce(this, () => Ui.Run(Load));
        var head = K.Row(4, K.Margin(title, 4, 0, 0, 0), K.Spacer(), K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(Load), 15));
        head.Height = 34;
        head.Margin = new Thickness(8, 0, 6, 0);
        search.Margin = new Thickness(8, 0, 8, 6);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(head);
        Grid.SetRow(search, 1);
        g.Children.Add(search);
        var sv = K.Scroll(list);
        Grid.SetRow(sv, 2);
        g.Children.Add(sv);
        Child = g;
        Loaded += (_, _) => Ui.Run(Load);
    }

    private async Task Load()
    {
        var (s, ws) = main.Explorer.ContextWorkspace();
        if (main.Workbench.Active is { } t && AppState.Workspace(t.ServerId, t.WorkspaceId) is { } w)
        {
            s = w.Server;
            ws = w;
        }
        s ??= AppState.Local;
        ws ??= s?.Workspaces.FirstOrDefault();
        title.Text = L.T("win.saved.title") + (ws != null ? " · " + ws.Name : "");
        list.Children.Clear();
        if (s == null || ws == null) return;
        try
        {
            var r = await Core.Get(s.Id, $"/workspaces/{ws.Id}/saved-queries");
            var conns = await AppState.Connections(s.Id, ws.Id);
            var q = search.Text.Trim();
            foreach (var item in r.ArrOrEmpty("queries").Objs().Where(x => q.Length == 0 || x.Str("name").IndexOf(q, StringComparison.OrdinalIgnoreCase) >= 0 || x.Str("sql").IndexOf(q, StringComparison.OrdinalIgnoreCase) >= 0))
            {
                var sql = item.Str("sql");
                var conn = conns.List.FirstOrDefault(c => c.Id == item.Str("connection_id")) ?? conns.List.FirstOrDefault();
                var b = new Btn
                {
                    Padding = new Thickness(10, 6, 10, 6), Margin = new Thickness(4, 0, 4, 0), CornerRadius = new CornerRadius(5),
                    Child = K.Col(2, K.Row(6, K.Icon(item.Bool("shared") ? "users" : "star", 12, TK.Text3), K.Text(item.Str("name"), 12, TK.Text, FontWeights.Medium)),
                        K.Text(sql.Replace('\n', ' '), 11.5, TK.Text3, mono: true), conn != null ? K.Faint(conn.Name, 11) : null),
                };
                K.Tip(b, sql.Length > 1200 ? sql.Substring(0, 1200) + "…" : sql);
                b.DoubleClick += () => { if (conn != null) MainWindow.OpenConsole(conn, conn.DefaultDb, "", sql, title: item.Str("name")); };
                b.Click += () => { };
                b.ContextMenu = K.Menu(new MenuSpec?[]
                {
                    new(L.T("common.open"), () => { if (conn != null) MainWindow.OpenConsole(conn, conn.DefaultDb, "", sql, title: item.Str("name")); }, "terminal", Enabled: conn != null),
                    new(L.T("common.copy"), () => Clipboard2.SetText(sql), "copy"),
                    MenuSpec.Sep,
                    new(L.T("common.delete"), () => Ui.Run(async () =>
                    {
                        try
                        {
                            await Core.Delete(s.Id, $"/workspaces/{ws.Id}/saved-queries/{item.Str("id")}");
                            await Load();
                        }
                        catch (Exception e) { Toast.Error(e); }
                    }), "trash", Danger: true),
                });
                list.Children.Add(b);
            }
            if (list.Children.Count == 0) list.Children.Add(K.Margin(K.Faint(L.T("common.empty")), 12));
        }
        catch (Exception e) { list.Children.Add(K.Margin(K.Error(Errors.Text(e)), 12)); }
    }
}
