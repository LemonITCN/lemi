using System.Runtime.InteropServices;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Interop;
using System.Windows.Media;
using System.Windows.Shell;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 主窗口（docs/desktop.md §9.2）：自绘标题栏（WindowChrome，保留系统按钮行为与 Windows 11 贴靠布局）+ 菜单；
/// 左侧活动栏与对象树；中间多标签工作区（生产连接红框）；右侧 AI 面板（可收起、拖宽，挤压主区）；底部状态栏。
/// </summary>
internal sealed class MainWindow : Window
{
    public static MainWindow? Instance;
    public readonly Workbench Workbench = new();
    public readonly Explorer Explorer;
    public readonly AgentPanel Agent;
    private readonly Grid root = new();
    private readonly Grid body = new();
    private readonly ColumnDefinition sideCol, agentCol;
    private readonly Border sideHost = new();
    private readonly Border agentHost = new();
    private readonly GridSplitter sideSplit, agentSplit;
    private readonly Border workArea = new();
    private readonly Border tabContent = new();
    private readonly Grid toastLayer = new();
    private readonly Border banner = new() { Visibility = Visibility.Collapsed };
    private readonly TextBlock titleText;
    private readonly Border maxButton;
    private readonly CaptionGlyph maxGlyph;
    private bool maxHover, maxPressed;
    private readonly Region status;
    private bool sideVisible = true, agentVisible;
    /// <summary>真正退出（菜单「退出」、托盘「退出」）；否则关窗按设置可能只是隐藏到托盘</summary>
    public bool Quitting;

    public MainWindow()
    {
        Instance = this;
        Dialog.DefaultOwner = this;
        Title = "Lemi";
        UseLayoutRounding = true;
        SnapsToDevicePixels = true;
        TextOptions.SetTextFormattingMode(this, TextFormattingMode.Display);
        SetResourceReference(BackgroundProperty, TK.Bg);
        SetResourceReference(ForegroundProperty, TK.Text);
        SetResourceReference(FontFamilyProperty, TK.UiFont);
        FontSize = 12;
        if (AppIcon.Image is { } icon) Icon = icon;
        MinWidth = 860;
        MinHeight = 520;
        RestorePlacement();
        WindowChrome.SetWindowChrome(this, new WindowChrome
        {
            CaptionHeight = 36,
            ResizeBorderThickness = new Thickness(6),
            GlassFrameThickness = new Thickness(0, 0, 0, 1),
            CornerRadius = new CornerRadius(0),
            UseAeroCaptionButtons = false,
        });

        // ---------- 标题栏 ----------
        var menu = BuildMenu();
        WindowChrome.SetIsHitTestVisibleInChrome(menu, true);
        titleText = K.Text("Lemi", 12, TK.Text2);
        titleText.HorizontalAlignment = HorizontalAlignment.Center;
        titleText.IsHitTestVisible = false;
        var aiToggle = K.IconButton("assistant", L.T("menu.ai_panel") + " (Ctrl+J)", () => ToggleAgent(), 16, 30);
        var logo = new Border { Width = 16, Height = 16, Margin = new Thickness(12, 0, 6, 0), Child = new System.Windows.Controls.Image { Source = AppIcon.Image, Width = 16, Height = 16 } };
        var min = CaptionButton(CaptionKind.Minimize, () => WindowState = WindowState.Minimized);
        maxGlyph = new CaptionGlyph(CaptionKind.Maximize);
        maxButton = new Border { Width = 46, Height = 36, Child = maxGlyph, Background = Brushes.Transparent };
        WindowChrome.SetIsHitTestVisibleInChrome(maxButton, true);
        maxButton.MouseLeftButtonUp += (_, _) => ToggleMaximize();
        var close = CaptionButton(CaptionKind.Close, Close, danger: true);
        var bar = new Grid { Height = 36 };
        bar.SetResourceReference(Grid.BackgroundProperty, TK.Chrome);
        bar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        bar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        bar.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        var left = K.Row(0, logo, menu);
        bar.Children.Add(left);
        Grid.SetColumn(titleText, 1);
        bar.Children.Add(titleText);
        var right = K.Row(0, aiToggle, K.Gap(8), min, maxButton, close);
        Grid.SetColumn(right, 2);
        bar.Children.Add(right);

        // ---------- 主体 ----------
        Explorer = new Explorer(this);
        Agent = new AgentPanel(this);
        var rail = BuildRail();
        sideHost.Child = Explorer;
        sideHost.BorderThickness = new Thickness(0, 0, 1, 0);
        sideHost.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        var ui = UiState.Section("layout");
        body.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        sideCol = new ColumnDefinition { Width = new GridLength(Math.Max(200, ui.Num("side", 280))), MinWidth = 160 };
        body.ColumnDefinitions.Add(sideCol);
        body.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star), MinWidth = 300 });
        agentCol = new ColumnDefinition { Width = new GridLength(0) };
        body.ColumnDefinitions.Add(agentCol);
        body.Children.Add(rail);
        Grid.SetColumn(sideHost, 1);
        body.Children.Add(sideHost);
        sideSplit = new GridSplitter { Width = 4, HorizontalAlignment = HorizontalAlignment.Right, ResizeBehavior = GridResizeBehavior.CurrentAndNext, Margin = new Thickness(0, 0, -2, 0) };
        Grid.SetColumn(sideSplit, 1);
        Panel.SetZIndex(sideSplit, 5);
        sideSplit.DragCompleted += (_, _) => { ui["side"] = sideCol.ActualWidth; UiState.Changed(); };
        body.Children.Add(sideSplit);

        var tabs = new TabStrip(Workbench);
        var wbGrid = new Grid();
        wbGrid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        wbGrid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        wbGrid.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        wbGrid.Children.Add(tabs);
        Grid.SetRow(banner, 1);
        wbGrid.Children.Add(banner);
        workArea.BorderThickness = new Thickness(0);
        workArea.Child = tabContent;
        Grid.SetRow(workArea, 2);
        wbGrid.Children.Add(workArea);
        Grid.SetColumn(wbGrid, 2);
        body.Children.Add(wbGrid);

        agentHost.Child = Agent;
        agentHost.BorderThickness = new Thickness(1, 0, 0, 0);
        agentHost.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        Grid.SetColumn(agentHost, 3);
        body.Children.Add(agentHost);
        agentSplit = new GridSplitter { Width = 4, HorizontalAlignment = HorizontalAlignment.Left, ResizeBehavior = GridResizeBehavior.PreviousAndCurrent, Margin = new Thickness(-2, 0, 0, 0), Visibility = Visibility.Collapsed };
        Grid.SetColumn(agentSplit, 3);
        Panel.SetZIndex(agentSplit, 5);
        agentSplit.DragCompleted += (_, _) => { ui["agent"] = agentCol.ActualWidth; UiState.Changed(); };
        body.Children.Add(agentSplit);

        status = new Region(BuildStatus).On(AppState.ServersChanged, AppState.ServiceChanged, Core.StateChanged, Workbench.ActiveChanged, Agent.RunningChanged, Updates.Changed);
        status.Height = 24;
        status.SetResourceReference(Border.BackgroundProperty, TK.Chrome);
        status.BorderThickness = new Thickness(0, 1, 0, 0);
        status.SetResourceReference(Border.BorderBrushProperty, TK.Border);

        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.Children.Add(bar);
        Grid.SetRow(body, 1);
        root.Children.Add(body);
        Grid.SetRow(status, 2);
        root.Children.Add(status);
        toastLayer.IsHitTestVisible = true;
        var toasts = new StackPanel { VerticalAlignment = VerticalAlignment.Bottom, HorizontalAlignment = HorizontalAlignment.Right, Margin = new Thickness(0, 0, 16, 34), MaxWidth = 440 };
        toastLayer.Children.Add(toasts);
        Grid.SetRowSpan(toastLayer, 3);
        toastLayer.Background = null;
        root.Children.Add(toastLayer);
        Toast.Host = toasts;
        Ui.ErrorSink = e => Toast.Error(e);

        ApplyZoom();
        Content = root;

        Workbench.ActiveChanged.Watch(this, ShowActive);
        Workbench.Changed.Watch(this, () => Ui.Coalesce(titleText, UpdateTitle));
        Explorer.SelectionChanged.Watch(this, () => Ui.Coalesce(titleText, UpdateTitle));
        Core.StateChanged.Watch(this, UpdateBanner);
        Settings.Changed.Watch(this, ApplyZoom);
        ShowActive();
        SetAgentVisible(ui.Bool("agentOpen"));

        StateChanged += (_, _) => { FixMaximizedMargin(); maxGlyph.Kind = WindowState == WindowState.Maximized ? CaptionKind.Restore : CaptionKind.Maximize; };
        PreviewKeyDown += OnKey;
        AllowDrop = true;
        PreviewDragOver += OnPreviewDragOver;
        PreviewDragEnter += OnPreviewDragOver;
        PreviewDrop += OnPreviewDrop;
        PreviewDragLeave += OnPreviewDragLeave;
        Closing += OnClosing;
        Closed += (_, _) => AppHost.Shutdown();
        SourceInitialized += (_, _) =>
        {
            FixMaximizedMargin();
            Theme.ApplyWindowFrame(this);
            if (PresentationSource.FromVisual(this) is HwndSource src) src.AddHook(WndProc);
        };
        Theme.Changed.Watch(this, () => Theme.ApplyWindowFrame(this));
        Activated += (_, _) => titleText.SetResourceReference(TextBlock.ForegroundProperty, TK.Text2);
        Deactivated += (_, _) => titleText.SetResourceReference(TextBlock.ForegroundProperty, TK.Text3);
    }

    /// <summary>自测用：窗口的全部内容（不显示窗口，离屏渲染）</summary>
    public FrameworkElement RootElement => root;

    // ================= 菜单 =================

    private Menu BuildMenu()
    {
        var m = new Menu { VerticalAlignment = VerticalAlignment.Stretch, Margin = new Thickness(2, 0, 0, 0) };
        MenuItem Top(string key, IEnumerable<MenuSpec?> items)
        {
            var mi = new MenuItem { Header = L.T(key) };
            mi.SubmenuOpened += (_, _) =>
            {
                // 每次打开时重建（勾选状态、可用性随当前标签变化）
                mi.Items.Clear();
                K.Fill(mi.Items, MenuItems(key));
            };
            K.Fill(mi.Items, items);
            return mi;
        }
        foreach (var k in new[] { "menu.file", "menu.edit", "menu.view", "server.servers", "menu.help" }) m.Items.Add(Top(k, MenuItems(k)));
        return m;
    }

    private IEnumerable<MenuSpec?> MenuItems(string key)
    {
        var active = Workbench.Active;
        var console = active as ConsoleTab;
        switch (key)
        {
            case "menu.file":
                return new MenuSpec?[]
                {
                    new(L.T("explorer.newConnection") + "…", NewConnection, "plus"),
                    new(L.T("server.add") + "…", () => ServerDialogs.Add(), "server"),
                    MenuSpec.Sep,
                    new(L.T("explorer.newConsole"), NewConsole, "terminal", "Ctrl+T"),
                    new(L.T("menu.open_file"), OpenSqlFile, "file", "Ctrl+O"),
                    new(L.T("client.open_sqlite"), OpenSqliteFile, "database", "Ctrl+Shift+O"),
                    new(L.T("client.new_sqlite"), NewSqliteFile),
                    new(L.T("menu.save_file"), () => console?.SaveFile(), "save", "Ctrl+S", console != null),
                    new(L.T("menu.save_as"), () => console?.SaveFile(true), null, "Ctrl+Shift+S", console != null),
                    new(L.T("shell.closeTab"), () => { if (active != null) Workbench.Close(active); }, "close", "Ctrl+W", active != null),
                    MenuSpec.Sep,
                    new(L.T("common.settings") + "…", () => SettingsWindow.Open(), "settings", "Ctrl+,"),
                    MenuSpec.Sep,
                    new(L.T("menu.quit"), Quit, "logout"),
                };
            case "menu.edit":
                return new MenuSpec?[]
                {
                    new(L.T("win.menu.undo"), () => ApplicationCommands.Undo.Execute(null, Keyboard.FocusedElement), "undo", "Ctrl+Z"),
                    new(L.T("win.menu.redo"), () => ApplicationCommands.Redo.Execute(null, Keyboard.FocusedElement), "redo", "Ctrl+Y"),
                    MenuSpec.Sep,
                    new(L.T("win.menu.cut"), () => ApplicationCommands.Cut.Execute(null, Keyboard.FocusedElement), null, "Ctrl+X"),
                    new(L.T("common.copy"), () => ApplicationCommands.Copy.Execute(null, Keyboard.FocusedElement), "copy", "Ctrl+C"),
                    new(L.T("grid.paste"), () => ApplicationCommands.Paste.Execute(null, Keyboard.FocusedElement), "paste", "Ctrl+V"),
                    MenuSpec.Sep,
                    new(L.T("win.find.find"), () => console?.Editor.ShowFind(false), "search", "Ctrl+F", console != null),
                    new(L.T("win.find.replace"), () => console?.Editor.ShowFind(true), null, "Ctrl+H", console != null),
                    new(L.T("console.format").Split('（')[0].Split('(')[0].Trim(), () => Ui.Run(() => console?.Editor.Format() ?? Task.CompletedTask), "format", "Ctrl+Shift+F", console != null),
                    new(L.T("win.menu.comment"), () => console?.Editor.ToggleComment(), "code", "Ctrl+/", console != null),
                };
            case "menu.view":
                return new MenuSpec?[]
                {
                    new(L.T("win.menu.sidebar"), ToggleSide, "sidebar", "Ctrl+B", Checked: sideVisible),
                    new(L.T("menu.ai_panel"), () => ToggleAgent(), "assistant", "Ctrl+J", Checked: agentVisible),
                    MenuSpec.Sep,
                    new(L.T("settings.zoomIn"), () => StepZoom(1), "zoom-in", "Ctrl+="),
                    new(L.T("settings.zoomOut"), () => StepZoom(-1), "zoom-out", "Ctrl+-"),
                    new(L.T("settings.zoomReset"), () => SetZoom(1), "fit", "Ctrl+0"),
                    MenuSpec.Sep,
                    new(L.T("shell.theme"), Icon: "palette", Sub: new List<MenuSpec>
                    {
                        new(L.T("shell.themeSystem"), () => AppHost.SetTheme("system"), Checked: Settings.ThemeMode == "system"),
                        new(L.T("shell.themeLight"), () => AppHost.SetTheme("light"), Checked: Settings.ThemeMode == "light"),
                        new(L.T("shell.themeDark"), () => AppHost.SetTheme("dark"), Checked: Settings.ThemeMode == "dark"),
                    }),
                    new(L.T("settings.language"), Icon: "language", Sub: new List<MenuSpec>
                    {
                        new("中文", () => AppHost.SetLanguage("zh-CN"), Checked: L.IsZh),
                        new("English", () => AppHost.SetLanguage("en"), Checked: !L.IsZh),
                    }),
                };
            case "server.servers":
            {
                var list = new List<MenuSpec?>
                {
                    new(L.T("server.add") + "…", () => ServerDialogs.Add(), "plus"),
                    new(L.T("service.title") + "…", () => SettingsWindow.Open("service"), "globe"),
                    MenuSpec.Sep,
                };
                foreach (var s in AppState.Servers)
                {
                    var sub = new List<MenuSpec>();
                    if (s.State == "auth_required") sub.Add(new MenuSpec(L.T("auth.login") + "…", () => ServerDialogs.Login(s), "key"));
                    if (!s.IsLocal) sub.Add(new MenuSpec(L.T("server.reconnect"), () => Ui.Run(() => ServerDialogs.Reconnect(s)), "refresh"));
                    sub.Add(new MenuSpec(L.T("common.settings") + "…", () => SettingsWindow.Open("account", s.Id), "settings", Enabled: s.Connected));
                    if (!s.IsLocal) sub.Add(new MenuSpec(L.T("server.edit") + "…", () => ServerDialogs.Edit(s), "edit"));
                    list.Add(new MenuSpec(s.DisplayLabel + " · " + L.T("server.state." + s.State), Icon: s.IsLocal ? "monitor" : "server", Sub: sub));
                }
                return list;
            }
            default:
                return new MenuSpec?[]
                {
                    new(L.T("client.about.diagnostics") + "…", Diagnostics.Show, "pulse"),
                    new(L.T("win.menu.website"), () => OpenUrl("https://github.com/LemonITCN/lemi"), "external-link"),
                    MenuSpec.Sep,
                    new(L.T("menu.about"), () => SettingsWindow.Open("about"), "info"),
                };
        }
    }

    public static void OpenUrl(string url)
    {
        try { System.Diagnostics.Process.Start(new System.Diagnostics.ProcessStartInfo(url) { UseShellExecute = true }); }
        catch (Exception e) { Toast.Error(e.Message); }
    }

    // ================= 活动栏 =================

    private FrameworkElement BuildRail()
    {
        var explorer = K.IconButton("database", L.T("explorer.title"), () => ShowSide(Explorer), 18, 34, true);
        var saved = K.IconButton("star", L.T("win.saved.title"), () => ShowSide(new SavedQueriesPanel(this)), 18, 34);
        var settings = K.IconButton("settings", L.T("common.settings") + " (Ctrl+,)", () => SettingsWindow.Open(), 18, 34);
        var top = K.Col(4, explorer, saved);
        var moduleButtons = new List<(Modules.RailItem Item, Btn Button)>();
        foreach (var r in Modules.Rail)
        {
            var item = r;
            Btn? b = null;
            b = K.IconButton(r.Icon, L.T(r.Label), () =>
            {
                if (item.Panel != null) ShowModulePanel(item);
                else item.Open?.Invoke(this);
            }, 18, 34);
            moduleButtons.Add((item, b));
            top.Children.Add(b);
        }
        var g = new Grid { Width = 44 };
        g.SetResourceReference(Grid.BackgroundProperty, TK.Chrome);
        top.Margin = new Thickness(5, 6, 5, 0);
        g.Children.Add(top);
        var bottom = K.Col(4, settings);
        bottom.VerticalAlignment = VerticalAlignment.Bottom;
        bottom.Margin = new Thickness(5, 0, 5, 8);
        g.Children.Add(bottom);
        var border = K.Box(g, null, 0, TK.Border, null, new Thickness(0, 0, 1, 0));
        void Sync()
        {
            explorer.Active = sideHost.Child is Explorer && sideVisible;
            saved.Active = sideHost.Child is SavedQueriesPanel && sideVisible;
            foreach (var (item, b) in moduleButtons) b.Active = item.Panel != null && sideVisible && Equals(sideHost.Tag, item.Id);
        }
        railSync = Sync;
        return border;
    }

    private Action? railSync;

    private void ShowSide(FrameworkElement panel)
    {
        var same = sideHost.Child?.GetType() == panel.GetType() && sideHost.Tag == null;
        if (same && sideVisible) { ToggleSide(); return; }
        if (!same)
        {
            sideHost.Tag = null;
            sideHost.Child = panel is Explorer ? Explorer : panel;
        }
        if (!sideVisible) ToggleSide();
        railSync?.Invoke();
    }

    /// <summary>按活动栏项 Id 打开（侧栏面板或页面）；自测与快捷入口用</summary>
    public void ShowRail(string id)
    {
        if (Modules.Rail.FirstOrDefault(r => r.Id == id) is not { } item) return;
        if (item.Panel == null)
        {
            item.Open?.Invoke(this);
            return;
        }
        if (!(Equals(sideHost.Tag, id) && sideVisible)) ShowModulePanel(item);
    }

    /// <summary>功能模块的侧栏面板（报告列表等）：再点一次收起；面板按需重建</summary>
    private void ShowModulePanel(Modules.RailItem item)
    {
        if (Equals(sideHost.Tag, item.Id) && sideVisible)
        {
            ToggleSide();
            return;
        }
        FrameworkElement panel;
        try { panel = item.Panel!(this); }
        catch (Exception e) { panel = K.Margin(K.Error(Errors.Text(e)), 12); }
        Region.Detach(panel);
        sideHost.Child = panel;
        sideHost.Tag = item.Id;
        if (!sideVisible) ToggleSide();
        railSync?.Invoke();
    }

    private void ToggleSide()
    {
        sideVisible = !sideVisible;
        sideHost.Visibility = sideVisible ? Visibility.Visible : Visibility.Collapsed;
        sideSplit.Visibility = sideHost.Visibility;
        sideCol.Width = sideVisible ? new GridLength(Math.Max(200, UiState.Section("layout").Num("side", 280))) : new GridLength(0);
        sideCol.MinWidth = sideVisible ? 160 : 0;
        railSync?.Invoke();
    }

    public void ToggleAgent(bool? open = null) => SetAgentVisible(open ?? !agentVisible);

    private void SetAgentVisible(bool v)
    {
        agentVisible = v;
        agentHost.Visibility = v ? Visibility.Visible : Visibility.Collapsed;
        agentSplit.Visibility = agentHost.Visibility;
        var ui = UiState.Section("layout");
        agentCol.Width = v ? new GridLength(Math.Max(320, ui.Num("agent", 400))) : new GridLength(0);
        agentCol.MinWidth = v ? 280 : 0;
        ui["agentOpen"] = v;
        UiState.Changed();
        if (v) Agent.OnShown();
    }

    // ================= 状态栏 =================

    private UIElement BuildStatus()
    {
        var items = new List<UIElement?>();
        var coreColor = Core.State switch { Core.Phase.Ready => Theme.Success, Core.Phase.Starting => Theme.Warning, _ => Theme.Danger };
        items.Add(K.Tip(K.Dot(coreColor, 7), L.T("win.status.core") + " " + Core.Version));
        foreach (var s in AppState.Servers.Take(6))
        {
            var c = s.State switch { "connected" => Theme.Success, "error" => Theme.Danger, _ => Theme.Warning };
            var b = new Btn { Padding = new Thickness(6, 0, 6, 0), Height = 22, CornerRadius = new CornerRadius(3), Child = K.Row(5, K.Dot(c, 6), K.Text(s.DisplayLabel, 11.5, TK.Text2)) };
            b.Click += () => { if (s.State == "auth_required") ServerDialogs.Login(s); };
            K.Tip(b, s.DisplayLabel + " · " + L.T("server.state." + s.State) + (s.Error.Length > 0 ? "\n" + s.Error : ""));
            items.Add(b);
        }
        if (AppState.Service.Bool("enabled"))
        {
            var urls = AppState.Service.Strs("urls");
            var b = new Btn { Padding = new Thickness(6, 0, 6, 0), Height = 22, CornerRadius = new CornerRadius(3), Child = K.Row(5, K.Icon("globe", 12, TK.Accent), K.Text(L.T("service.enabled") + (urls.Count > 0 ? " · " + urls[0] : ""), 11.5, TK.Text2)) };
            b.Click += () => SettingsWindow.Open("service");
            items.Add(b);
        }
        items.Add(K.Spacer());
        // 有新版本：状态栏一个不打扰的入口，点开「设置 → 关于」（§11.4）
        if (Updates.Newer)
        {
            var up = new Btn { Padding = new Thickness(6, 0, 6, 0), Height = 22, CornerRadius = new CornerRadius(3),
                Child = K.Row(5, K.Icon("download", 12, TK.Accent), K.Text(L.T("client.update.available", "version", Updates.Latest), 11.5, TK.Accent)) };
            up.Click += () => SettingsWindow.Open("about");
            items.Add(up);
        }
        if (Agent.IsRunning) items.Add(K.Row(5, K.Spin(10), K.Text(L.T("agent.working"), 11.5, TK.Text2)));
        if (Workbench.Active?.Conn is { } conn)
        {
            items.Add(K.Text(conn.Server.DisplayLabel + " · " + conn.Name + (Workbench.Active.Db.Length > 0 ? " · " + Workbench.Active.Db : ""), 11.5, TK.Text3));
            if (conn.IsProd) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        }
        var zoom = new Btn { Padding = new Thickness(6, 0, 6, 0), Height = 22, CornerRadius = new CornerRadius(3), Child = K.Text(Math.Round(Theme.Zoom * 100) + "%", 11.5, TK.Text3) };
        zoom.Click += () => SetZoom(1);
        K.Tip(zoom, L.T("settings.zoomReset") + " (Ctrl+0)");
        items.Add(zoom);
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 0, 6, 0);
        return row;
    }

    // ================= 工作区 =================

    private void ShowActive()
    {
        var t = Workbench.Active;
        if (t == null)
        {
            tabContent.Child = EmptyState();
            workArea.BorderThickness = new Thickness(0);
        }
        else
        {
            var v = t.View;
            Region.Detach(v);
            tabContent.Child = v;
            // 生产连接：工作区红色边框
            workArea.BorderThickness = t.IsProd ? new Thickness(2) : new Thickness(0);
            workArea.SetResourceReference(Border.BorderBrushProperty, TK.Prod);
        }
        UpdateTitle();
    }

    private FrameworkElement EmptyState()
    {
        var col = K.Col(14,
            K.Center(K.Icon("database", 44, TK.Text3)),
            K.Center(K.Text(L.T("shell.noTabs"), 13, TK.Text2)),
            K.Center(K.Row(8, K.Button(L.T("explorer.newConnection"), NewConnection, "plus"), K.Button(L.T("server.add"), () => ServerDialogs.Add(), "server"),
                K.Button(L.T("explorer.newConsole"), NewConsole, "terminal"))),
            K.Center(K.Faint(L.T("win.shell.shortcuts"), 11.5)));
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.VerticalAlignment = VerticalAlignment.Center;
        var b = new Border { Child = col };
        b.SetResourceReference(Border.BackgroundProperty, TK.Bg);
        return b;
    }

    private void UpdateTitle()
    {
        var parts = new List<string>();
        var t = Workbench.Active;
        if (t?.Conn is { } c)
        {
            parts.Add(c.Server.DisplayLabel);
            parts.Add(c.Name);
            if (t.Db.Length > 0) parts.Add(t.Db);
        }
        else if (Explorer.Context() is { Conn: { } ec } ctx)
        {
            parts.Add(ec.Server.DisplayLabel);
            parts.Add(ec.Name);
            if (ctx.Db.Length > 0) parts.Add(ctx.Db);
        }
        var text = parts.Count > 0 ? string.Join(" / ", parts) : "";
        titleText.Text = text.Length > 0 ? text : "Lemi";
        Title = text.Length > 0 ? text + " — Lemi" : "Lemi";
    }

    private void UpdateBanner()
    {
        if (Core.State is Core.Phase.Exited or Core.Phase.Failed)
        {
            var details = Core.Problem ?? "";
            var row = K.Row(10, K.Icon("error", 16, TK.Danger), K.Text(L.T("client.core.exited"), 12.5, TK.Danger, FontWeights.SemiBold),
                K.Grow(K.Text(L.T("client.core.exited_desc"), 12, TK.Text2)),
                K.Button(L.T("win.boot.details"), () => Dialogs.Error(L.T("client.core.exited"), details + "\n\n" + Core.ProcessOutput)),
                K.Primary(L.T("client.core.restart"), () => Ui.Run(AppHost.RestartCore), "refresh"));
            banner.Child = row;
            banner.Padding = new Thickness(12, 6, 12, 6);
            banner.SetResourceReference(Border.BackgroundProperty, TK.DangerSoft);
            banner.Visibility = Visibility.Visible;
        }
        else banner.Visibility = Visibility.Collapsed;
    }

    // ================= 打开标签 =================

    public static ConsoleTab OpenConsole(ConnInfo c, string db, string catalog, string? sql = null, bool autorun = false, string? title = null, bool fromAI = false, bool activate = true,
        string? filePath = null, bool fileBom = false)
    {
        var t = new ConsoleTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Catalog = catalog, FromAI = fromAI,
            Title = title ?? c.Name + (db.Length > 0 && !(c.Driver == "sqlite" && db == "main") ? " · " + db : ""),
            InitialSql = sql ?? "", Autorun = autorun, FilePath = filePath ?? "", FileBom = fileBom,
        };
        return Instance!.Workbench.Open(t, activate);
    }

    public static TableTab OpenTable(ConnInfo c, string db, string table, string catalog, string? where = null, string? orderBy = null, bool fromAI = false, IEnumerable<string>? columns = null)
    {
        var t = new TableTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Catalog = catalog, Table = table, Title = table, FromAI = fromAI,
            Key = $"table:{c.Server.Id}:{c.Id}:{catalog}:{db}:{table}", Where = where ?? "", OrderBy = orderBy ?? "",
        };
        if (columns != null) t.OnlyColumns = columns.ToList();
        var opened = Instance!.Workbench.Open(t);
        if (opened != t && (where != null || orderBy != null)) opened.ApplyFilter(where, orderBy);
        if (fromAI) opened.FromAI = true;
        return opened;
    }

    public static DesignerTab OpenDesigner(ConnInfo c, string db, string table, string catalog, string? section = null)
    {
        var t = new DesignerTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Catalog = catalog, Table = table,
            Title = table.Length > 0 ? table + " · " + L.T("designer.design") : L.T("designer.newTable"),
            Key = table.Length > 0 ? $"designer:{c.Server.Id}:{c.Id}:{catalog}:{db}:{table}" : "", Section = section ?? "columns",
        };
        return Instance!.Workbench.Open(t);
    }

    public static DdlTab OpenDdl(ConnInfo c, string db, string kind, string name, string catalog)
    {
        var t = new DdlTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Catalog = catalog, ObjectKind = kind, Name = name,
            Title = name + " · DDL", Key = $"ddl:{c.Server.Id}:{c.Id}:{catalog}:{db}:{kind}:{name}",
        };
        return Instance!.Workbench.Open(t);
    }

    public static ErdTab OpenErd(ConnInfo c, string db, string catalog)
    {
        var t = new ErdTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Catalog = catalog,
            Title = (db.Length > 0 ? db : c.Name) + " · ER", Key = $"erd:{c.Server.Id}:{c.Id}:{catalog}:{db}",
        };
        return Instance!.Workbench.Open(t);
    }

    /// <summary>Ctrl+T：在选中节点（或当前标签）的连接上开新控制台</summary>
    public void NewConsole()
    {
        var (conn, db, cat) = Explorer.Context();
        if (conn == null && Workbench.Active?.Conn is { } ac)
        {
            conn = ac;
            db = Workbench.Active.Db;
            cat = Workbench.Active.Catalog;
        }
        if (conn == null)
        {
            Toast.Info(L.T("win.shell.pickConnection"));
            return;
        }
        OpenConsole(conn, db.Length > 0 ? db : conn.DefaultDb, cat);
    }

    private void NewConnection()
    {
        var (s, ws) = Explorer.ContextWorkspace();
        s ??= AppState.Local;
        if (s == null) return;
        ws ??= s.Workspaces.FirstOrDefault(w => w.AtLeast("admin")) ?? s.Workspaces.FirstOrDefault();
        if (ws == null)
        {
            Toast.Info(L.T("win.shell.noWorkspace"));
            return;
        }
        ConnectionDialog.Open(s, ws.Id, null);
    }

    private void OpenSqlFile()
    {
        var dlg = new Microsoft.Win32.OpenFileDialog { Filter = "SQL|*.sql;*.txt|*.*|*.*" };
        if (dlg.ShowDialog(this) != true) return;
        var (conn, db, cat) = Explorer.Context();
        conn ??= Workbench.Active?.Conn;
        if (conn == null)
        {
            Toast.Info(L.T("win.shell.pickConnection"));
            return;
        }
        Ui.Run(async () =>
        {
            var r = await Core.Obj("file.read_text", Json.O("path", dlg.FileName));
            OpenConsole(conn, db.Length > 0 ? db : conn.DefaultDb, cat, r.Str("text"), title: IOPath.GetFileName(dlg.FileName), filePath: dlg.FileName, fileBom: r.Bool("bom"));
        });
    }

    private static string SqliteFilter => L.T("client.sqlite_filter") + "|*.sqlite;*.sqlite3;*.db;*.db3|" + L.T("client.all_files") + "|*.*";

    /// <summary>就地打开电脑上的 SQLite 文件（desktop.md §5.3：只给本机界面用的连接）</summary>
    private void OpenSqliteFile()
    {
        var dlg = new Microsoft.Win32.OpenFileDialog { Title = L.T("client.open_sqlite_title"), Filter = SqliteFilter };
        if (dlg.ShowDialog(this) != true) return;
        Ui.Run(() => AppHost.OpenSqlite(dlg.FileName));
    }

    /// <summary>新建空的 SQLite 库文件并打开</summary>
    private void NewSqliteFile()
    {
        var dlg = new Microsoft.Win32.SaveFileDialog { Title = L.T("client.new_sqlite_title"), Filter = SqliteFilter, DefaultExt = ".sqlite", FileName = "data.sqlite", OverwritePrompt = true };
        if (dlg.ShowDialog(this) != true) return;
        Ui.Run(() => AppHost.NewSqlite(dlg.FileName));
    }

    // ---------- 拖入打开（§5.3）：SQLite 文件建本机连接，.sql 在控制台打开；拖动中在工作区上显示提示 ----------

    private Border? dropHint;

    private static bool CanOpen(string f) => AppHost.IsSqliteFile(f) || IOPath.GetExtension(f).ToLowerInvariant() is ".sql" or ".txt";

    private void OnPreviewDragOver(object sender, DragEventArgs e)
    {
        if (e.Data.GetData(DataFormats.FileDrop) is not string[] files) return;
        var ok = files.Any(CanOpen);
        e.Effects = ok ? DragDropEffects.Copy : DragDropEffects.None;
        e.Handled = true;
        ShowDropHint(ok ? L.T("client.drop_release") : L.T("client.drop_unsupported"), ok);
    }

    private void OnPreviewDragLeave(object sender, DragEventArgs e)
    {
        // 拖到子元素之间也会触发 DragLeave：只在真正离开窗口时收起
        var p = e.GetPosition(this);
        if (p.X <= 0 || p.Y <= 0 || p.X >= ActualWidth || p.Y >= ActualHeight) HideDropHint();
    }

    private void OnPreviewDrop(object sender, DragEventArgs e)
    {
        HideDropHint();
        if (e.Data.GetData(DataFormats.FileDrop) is not string[] files) return;
        e.Handled = true;
        var open = files.Where(f => System.IO.File.Exists(f) && CanOpen(f)).ToList();
        if (open.Count == 0)
        {
            Toast.Info(L.T("client.drop_unsupported"));
            return;
        }
        foreach (var f in open) AppHost.OpenFile(f);
    }

    private void ShowDropHint(string text, bool ok)
    {
        if (dropHint == null)
        {
            dropHint = new Border { IsHitTestVisible = false, CornerRadius = new CornerRadius(10), BorderThickness = new Thickness(2), Margin = new Thickness(24) };
            dropHint.SetResourceReference(Border.BackgroundProperty, TK.Scrim);
            toastLayer.Children.Add(dropHint);
        }
        dropHint.SetResourceReference(Border.BorderBrushProperty, ok ? TK.Accent : TK.Danger);
        var label = K.Text(text, 15, TK.Text, FontWeights.SemiBold);
        var card = K.Box(K.Row(10, K.Icon(ok ? "database" : "warning", 20, ok ? TK.Accent : TK.Danger), label), TK.Elevated, 8, TK.Border, new Thickness(18, 12, 18, 12));
        card.HorizontalAlignment = HorizontalAlignment.Center;
        card.VerticalAlignment = VerticalAlignment.Center;
        dropHint.Child = card;
        dropHint.Visibility = Visibility.Visible;
    }

    private void HideDropHint()
    {
        if (dropHint != null) dropHint.Visibility = Visibility.Collapsed;
    }

    public void ShowExplorer()
    {
        if (!(sideHost.Child is Explorer && sideVisible)) ShowSide(Explorer);
    }

    // ================= 缩放 =================

    private static readonly double[] ZoomLevels = { 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2 };

    private void StepZoom(int dir)
    {
        var cur = Theme.Zoom;
        var next = dir > 0 ? ZoomLevels.FirstOrDefault(z => z > cur + 0.001) : ZoomLevels.LastOrDefault(z => z < cur - 0.001);
        if (next > 0) SetZoom(next);
    }

    public void SetZoom(double z)
    {
        Ui.Run(() => Settings.Set(Json.O("zoom", z)));
        ApplyZoom();
    }

    private void ApplyZoom()
    {
        var z = Settings.Zoom;
        if (Math.Abs(z - Theme.Zoom) < 0.001 && root.LayoutTransform is ScaleTransform st && Math.Abs(st.ScaleX - z) < 0.001) return;
        Theme.Zoom = z;
        root.LayoutTransform = Math.Abs(z - 1) < 0.001 ? Transform.Identity : new ScaleTransform(z, z);
        Theme.UpdateResources();
        status?.Invalidate();
    }

    // ================= 快捷键 =================

    private void OnKey(object sender, KeyEventArgs e)
    {
        var ctrl = Keyboard.Modifiers.HasFlag(ModifierKeys.Control);
        var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
        var key = e.Key == Key.System ? e.SystemKey : e.Key;
        if (!ctrl)
        {
            Workbench.Active?.OnKey(e);
            return;
        }
        switch (key)
        {
            case Key.T when !shift: e.Handled = true; NewConsole(); return;
            case Key.W: e.Handled = true; if (Workbench.Active != null) Workbench.Close(Workbench.Active); return;
            case Key.Tab: e.Handled = true; Workbench.Next(shift ? -1 : 1); return;
            case Key.J: e.Handled = true; ToggleAgent(); return;
            case Key.B when !shift: e.Handled = true; ToggleSide(); return;
            case Key.OemComma: e.Handled = true; SettingsWindow.Open(); return;
            case Key.OemPlus or Key.Add: e.Handled = true; StepZoom(1); return;
            case Key.OemMinus or Key.Subtract: e.Handled = true; StepZoom(-1); return;
            case Key.D0 or Key.NumPad0: e.Handled = true; SetZoom(1); return;
            case Key.O when shift: e.Handled = true; OpenSqliteFile(); return;
            case Key.O: e.Handled = true; OpenSqlFile(); return;
            case Key.N when shift: e.Handled = true; NewConnection(); return;
        }
        Workbench.Active?.OnKey(e);
    }

    // ================= 关闭（§9.5） =================

    public void Quit()
    {
        Quitting = true;
        Close();
    }

    private void OnClosing(object? sender, System.ComponentModel.CancelEventArgs e)
    {
        if (!Quitting && !AppHost.SkipQuitConfirm && AppHost.ShouldMinimizeToTray())
        {
            e.Cancel = true;
            Hide();
            AppHost.ShowTray();
            return;
        }
        if (!AppHost.SkipQuitConfirm && !AppHost.ConfirmQuit())
        {
            e.Cancel = true;
            Quitting = false;
            return;
        }
        SavePlacement();
        Workbench.Persist();
        UiState.Flush();
    }

    public void ShowFromTray()
    {
        Show();
        if (WindowState == WindowState.Minimized) WindowState = WindowState.Normal;
        Activate();
        Topmost = true;
        Topmost = false;
        Focus();
    }

    // ================= 窗口位置 =================

    private void RestorePlacement()
    {
        var w = UiState.Section("window");
        Width = Math.Max(MinWidth, w.Num("w", 1320));
        Height = Math.Max(MinHeight, w.Num("h", 820));
        WindowStartupLocation = WindowStartupLocation.CenterScreen;
        if (w.Has("x") && w.Has("y") && OnScreen(w.Num("x"), w.Num("y"), Width))
        {
            WindowStartupLocation = WindowStartupLocation.Manual;
            Left = w.Num("x");
            Top = w.Num("y");
        }
        if (w.Bool("max")) WindowState = WindowState.Maximized;
    }

    private void SavePlacement()
    {
        var w = UiState.Section("window");
        w["max"] = WindowState == WindowState.Maximized;
        var rb = WindowState == WindowState.Normal ? new Rect(Left, Top, ActualWidth, ActualHeight) : RestoreBounds;
        if (!rb.IsEmpty && !double.IsInfinity(rb.Left))
        {
            w["x"] = rb.Left;
            w["y"] = rb.Top;
            w["w"] = rb.Width;
            w["h"] = rb.Height;
        }
        UiState.Changed();
    }

    private static bool OnScreen(double left, double top, double width)
    {
        var vl = SystemParameters.VirtualScreenLeft;
        var vt = SystemParameters.VirtualScreenTop;
        return left + width - 80 > vl && left + 80 < vl + SystemParameters.VirtualScreenWidth && top >= vt - 8 && top + 40 < vt + SystemParameters.VirtualScreenHeight;
    }

    private void FixMaximizedMargin()
    {
        if (WindowState != WindowState.Maximized)
        {
            root.Margin = new Thickness(0);
            return;
        }
        double px = 8;
        try { px = GetSystemMetrics(32) + GetSystemMetrics(92); }
        catch { }
        var scale = 1.0;
        try { scale = VisualTreeHelper.GetDpi(this).DpiScaleX; }
        catch { }
        root.Margin = new Thickness(px / scale);
    }

    [DllImport("user32.dll")]
    private static extern int GetSystemMetrics(int index);

    // ================= 标题栏按钮与 Windows 11 贴靠布局 =================

    private void ToggleMaximize() => WindowState = WindowState == WindowState.Maximized ? WindowState.Normal : WindowState.Maximized;

    private static Btn CaptionButton(CaptionKind kind, Action click, bool danger = false)
    {
        var b = new Btn { Width = 46, Height = 36, CornerRadius = new CornerRadius(0), Child = new CaptionGlyph(kind), HoverKey = danger ? null : TK.Hover, PressedKey = danger ? null : TK.Pressed, Focusable = false };
        if (danger)
        {
            b.MouseEnter += (_, _) => { b.Background = Theme.BrushOf(Colors2.Parse("#c42b1c")); b.SetValue(System.Windows.Documents.TextElement.ForegroundProperty, Brushes.White); };
            b.MouseLeave += (_, _) => { b.Background = Brushes.Transparent; b.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text); };
        }
        b.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text);
        b.Click += click;
        b.Cursor = Cursors.Arrow;
        AutomationProperties2.SetName(b, kind.ToString());
        return b;
    }

    /// <summary>
    /// 最大化按钮在 WM_NCHITTEST 里报告为 HTMAXBUTTON：Windows 11 悬停时弹出贴靠布局；按下、松开在非客户区消息里处理。
    /// </summary>
    private IntPtr WndProc(IntPtr hwnd, int msg, IntPtr wParam, IntPtr lParam, ref bool handled)
    {
        const int WM_NCHITTEST = 0x0084, WM_NCLBUTTONDOWN = 0x00A1, WM_NCLBUTTONUP = 0x00A2, WM_NCMOUSELEAVE = 0x02A2, WM_NCMOUSEMOVE = 0x00A0, HTMAXBUTTON = 9;
        switch (msg)
        {
            case WM_NCHITTEST:
            {
                var lp = lParam.ToInt64();
                var pt = new Point((short)(lp & 0xFFFF), (short)((lp >> 16) & 0xFFFF));
                try
                {
                    if (!maxButton.IsVisible) break;
                    var local = maxButton.PointFromScreen(pt);
                    if (local.X >= 0 && local.Y >= 0 && local.X < maxButton.ActualWidth && local.Y < maxButton.ActualHeight)
                    {
                        SetMaxHover(true);
                        handled = true;
                        return new IntPtr(HTMAXBUTTON);
                    }
                }
                catch { }
                SetMaxHover(false);
                break;
            }
            case WM_NCLBUTTONDOWN when wParam.ToInt32() == HTMAXBUTTON:
                maxPressed = true;
                SetMaxHover(true);
                handled = true;
                return IntPtr.Zero;
            case WM_NCLBUTTONUP when wParam.ToInt32() == HTMAXBUTTON:
                if (maxPressed) ToggleMaximize();
                maxPressed = false;
                handled = true;
                return IntPtr.Zero;
            case WM_NCMOUSEMOVE when wParam.ToInt32() != HTMAXBUTTON:
            case WM_NCMOUSELEAVE:
                maxPressed = false;
                SetMaxHover(false);
                break;
        }
        return IntPtr.Zero;
    }

    private void SetMaxHover(bool hover)
    {
        if (maxHover == hover && !maxPressed) return;
        maxHover = hover;
        if (hover) maxButton.SetResourceReference(Border.BackgroundProperty, maxPressed ? TK.Pressed : TK.Hover);
        else maxButton.Background = Brushes.Transparent;
    }
}

internal enum CaptionKind { Minimize, Maximize, Restore, Close }

/// <summary>标题栏按钮的线条图标（最小化、最大化、还原、关闭），按设备像素对齐</summary>
internal sealed class CaptionGlyph : FrameworkElement
{
    private CaptionKind kind;

    public static readonly DependencyProperty ForegroundProperty = System.Windows.Documents.TextElement.ForegroundProperty.AddOwner(typeof(CaptionGlyph),
        new FrameworkPropertyMetadata(Brushes.Black, FrameworkPropertyMetadataOptions.Inherits | FrameworkPropertyMetadataOptions.AffectsRender));

    public CaptionGlyph(CaptionKind kind)
    {
        this.kind = kind;
        Width = 10;
        Height = 10;
        IsHitTestVisible = false;
        HorizontalAlignment = HorizontalAlignment.Center;
        VerticalAlignment = VerticalAlignment.Center;
    }

    public CaptionKind Kind
    {
        get => kind;
        set { kind = value; InvalidateVisual(); }
    }

    protected override void OnRender(DrawingContext dc)
    {
        var ppd = VisualTreeHelper.GetDpi(this).PixelsPerDip;
        var t = 1 / ppd;
        var pen = new Pen((Brush)GetValue(ForegroundProperty), t);
        double S(double v) => Math.Round(v * ppd) / ppd + t / 2;
        switch (kind)
        {
            case CaptionKind.Minimize:
                dc.DrawLine(pen, new Point(0, S(5)), new Point(10, S(5)));
                break;
            case CaptionKind.Maximize:
                dc.DrawRectangle(null, pen, new Rect(S(0), S(0), 9, 9));
                break;
            case CaptionKind.Restore:
                dc.DrawRectangle(null, pen, new Rect(S(0), S(2), 7, 7));
                dc.DrawLine(pen, new Point(S(2), S(2)), new Point(S(2), S(0)));
                dc.DrawLine(pen, new Point(S(2), S(0)), new Point(S(9), S(0)));
                dc.DrawLine(pen, new Point(S(9), S(0)), new Point(S(9), S(7)));
                dc.DrawLine(pen, new Point(S(9), S(7)), new Point(S(7), S(7)));
                break;
            case CaptionKind.Close:
                var p2 = new Pen(pen.Brush, t * 1.1) { StartLineCap = PenLineCap.Square, EndLineCap = PenLineCap.Square };
                dc.DrawLine(p2, new Point(0, 0), new Point(10, 10));
                dc.DrawLine(p2, new Point(10, 0), new Point(0, 10));
                break;
        }
    }
}

/// <summary>活动栏的功能入口（第二轮：备份、健康、定时任务、报告；登记了但 Available=false 时不显示）</summary>
