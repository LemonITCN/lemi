using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 设置窗口（docs/desktop.md §9.2、§9.6）：客户端自己的页（通用、编辑器、表格、对外服务、关于）＋ 按服务器的页
/// （个人资料、登录与安全、登录设备、工作空间与成员，与网页版设置一一对应）。第二轮再加实例管理、AI 与通知等页（登记在 Pages 里）。
/// </summary>
internal sealed class SettingsWindow : Dialog
{
    private static SettingsWindow? open;
    private string page;
    private string serverId;
    private string wsId;
    private readonly Region nav, body;

    /// <summary>
    /// 设置的一页（同网页版 SettingsPage）。Group：client（本机客户端）、account（当前服务器上的账号）、workspace（当前工作空间，
    /// MinRole 为需要的最低角色）、admin（实例管理员才有）、about。同组按 Order 排。功能模块用 AddPage 加页（Modules.RegisterAll）。
    /// </summary>
    internal sealed record Page(string Id, string Label, string Icon, string Group, bool PerServer, Func<SettingsWindow, FrameworkElement> Build,
        bool Available = true, int Order = 0, string? MinRole = null);

    public static readonly List<Page> Pages = new()
    {
        new("general", "client.settings.general", "settings", "client", false, w => w.GeneralPage(), Order: 10),
        new("editor", "client.settings.editor", "code", "client", false, w => w.EditorPage(), Order: 20),
        new("grid", "client.settings.grid", "table", "client", false, w => w.GridPage(), Order: 30),
        new("service", "service.title", "globe", "client", false, w => new ServicePage(), Order: 40),
        new("account", "settings.account", "user", "account", true, w => w.AccountPage(), Order: 10),
        new("security", "settings.security", "shield", "account", true, w => w.SecurityPage(), Order: 20),
        new("workspace", "settings.workspace", "folder", "workspace", true, w => w.WorkspacePage(), Order: 10, MinRole: "viewer"),
        new("members", "settings.members", "users", "workspace", true, w => w.MembersPage(), Order: 20, MinRole: "viewer"),
        new("about", "settings.about", "info", "about", false, w => w.AboutPage(), Order: 99),
    };

    /// <summary>功能模块加设置页（同一 Id 只保留后加的）</summary>
    public static void AddPage(Page p)
    {
        Pages.RemoveAll(x => x.Id == p.Id);
        Pages.Add(p);
    }

    /// <summary>页面里用：当前选中的服务器与工作空间</summary>
    public ServerInfo? CurrentServer => Server;
    public WorkspaceInfo? CurrentWs => Ws;

    /// <summary>这一页在当前服务器 / 空间 / 角色下能不能看</summary>
    private bool Visible(Page p)
    {
        if (!p.Available) return false;
        switch (p.Group)
        {
            case "account": return Server is { Connected: true } && !(p.Id == "security" && Server.IsLocal);
            case "workspace": return Server is { Connected: true } && Ws != null && (p.MinRole == null || Ws.AtLeast(p.MinRole));
            case "admin": return Server is { Connected: true, IsAdmin: true };
            default: return true;
        }
    }

    public static void Open(string page = "general", string? server = null, string? ws = null)
    {
        if (open != null)
        {
            open.Go(page, server, ws);
            open.Activate();
            return;
        }
        var w = new SettingsWindow(page, server, ws);
        open = w;
        w.Closed += (_, _) => open = null;
        w.ShowModal();
    }

    /// <summary>新建工作空间（对象树服务器右键）</summary>
    public static async Task CreateWorkspace(ServerInfo s)
    {
        var name = Dialogs.Prompt(L.T("settings.wsNew"), L.T("settings.wsNewHint"));
        if (name == null) return;
        try
        {
            await Core.Post(s.Id, "/workspaces", Json.O("name", name));
            await AppState.RefreshServers();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private SettingsWindow(string page, string? server, string? ws) : base(L.T("common.settings"), 960, 680, resizable: true)
    {
        this.page = page;
        serverId = server ?? MainWindow.Instance?.Workbench.Active?.ServerId ?? "local";
        wsId = ws ?? MainWindow.Instance?.Workbench.Active?.WorkspaceId ?? "";
        HideFooter();
        Body.Padding = new Thickness(0);
        nav = new Region(BuildNav);
        nav.Width = 220;
        nav.BorderThickness = new Thickness(0, 0, 1, 0);
        nav.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        nav.SetResourceReference(Border.BackgroundProperty, TK.BgAlt);
        body = new Region(BuildBody);
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(nav);
        Grid.SetColumn(body, 1);
        g.Children.Add(body);
        SetBody(K.Box(g, null, 0, TK.Border, null, new Thickness(0, 1, 0, 0)));
        AppState.ServersChanged.Watch(this, () => { nav.Invalidate(); });
    }

    /// <summary>自测：建好不显示，逐页离屏渲染</summary>
    internal static SettingsWindow ForSelfTest(string page) => new(page, null, null);

    public void Go(string p, string? server = null, string? ws = null)
    {
        page = p;
        if (server != null) serverId = server;
        if (ws != null) wsId = ws;
        nav.Refresh();
        body.Refresh();
    }

    private ServerInfo? Server => AppState.Server(serverId) ?? AppState.Local;
    private WorkspaceInfo? Ws => Server?.Workspaces.FirstOrDefault(w => w.Id == wsId) ?? Server?.Workspaces.FirstOrDefault();

    private UIElement BuildNav()
    {
        var col = K.Col(1);
        void Group(string title) => col.Children.Add(K.Margin(K.Text(title, 11, TK.Text3, FontWeights.SemiBold), 14, 12, 0, 4));
        Btn Item(Page p)
        {
            var b = new Btn { Padding = new Thickness(10, 6, 10, 6), Margin = new Thickness(6, 0, 6, 0), CornerRadius = new CornerRadius(5), Active = page == p.Id,
                Child = K.Row(8, K.Icon(p.Icon, 15, page == p.Id ? TK.Accent : TK.Text2), K.Text(L.T(p.Label), 12.5, TK.Text, page == p.Id ? FontWeights.SemiBold : FontWeights.Normal)) };
            b.UpdateLook();
            b.Click += () => Go(p.Id);
            return b;
        }
        IEnumerable<Page> Of(string group) => Pages.Where(p => p.Group == group && Visible(p)).OrderBy(p => p.Order);
        Group(L.T("win.settings.client"));
        foreach (var p in Of("client")) col.Children.Add(Item(p));
        Group(L.T("client.settings.servers"));
        var servers = AppState.Servers.Where(s => s.Connected).ToList();
        if (servers.Count > 1)
        {
            var cb = K.Combo(servers.Select(s => (s.Id, s.DisplayLabel)), Server?.Id ?? "local", v => Go(page, v, ""), 180);
            cb.Margin = new Thickness(12, 2, 12, 6);
            col.Children.Add(cb);
        }
        Group(L.T("settings.groupAccount"));
        foreach (var p in Of("account")) col.Children.Add(Item(p));
        var wsPages = Of("workspace").ToList();
        if (wsPages.Count > 0)
        {
            Group(L.T("settings.groupWorkspace"));
            var spaces = Server?.Workspaces ?? new List<WorkspaceInfo>();
            if (spaces.Count > 1)
            {
                var cb = K.Combo(spaces.Select(w => (w.Id, w.Name)), Ws?.Id ?? "", v => Go(page, null, v), 180);
                cb.Margin = new Thickness(12, 2, 12, 6);
                col.Children.Add(cb);
            }
            foreach (var p in wsPages) col.Children.Add(Item(p));
        }
        var adminPages = Of("admin").ToList();
        if (adminPages.Count > 0)
        {
            Group(L.T("settings.groupAdmin"));
            foreach (var p in adminPages) col.Children.Add(Item(p));
        }
        Group(L.T("settings.about"));
        foreach (var p in Of("about")) col.Children.Add(Item(p));
        return K.Scroll(col);
    }

    private UIElement BuildBody()
    {
        var p = Pages.FirstOrDefault(x => x.Id == page && Visible(x)) ?? Pages[0];
        FrameworkElement content;
        try { content = p.Build(this); }
        catch (Exception e) { content = K.Error(Errors.Text(e)); }
        var title = K.Title(L.T(p.Label), 16);
        title.Margin = new Thickness(0, 0, 0, 16);
        var col = K.Col(0, title, content);
        col.Margin = new Thickness(28, 20, 28, 28);
        col.MaxWidth = 760;
        col.HorizontalAlignment = HorizontalAlignment.Left;
        return K.Scroll(col);
    }

    // ================= 客户端页 =================

    private FrameworkElement GeneralPage()
    {
        var lang = new Segmented(new[] { ("zh-CN", "中文"), ("en", "English") }, L.IsZh ? "zh-CN" : "en");
        lang.Changed += v => AppHost.SetLanguage(v);
        var theme = new Segmented(new[] { ("system", L.T("shell.themeSystem")), ("light", L.T("shell.themeLight")), ("dark", L.T("shell.themeDark")) }, Settings.ThemeMode);
        theme.Changed += v => AppHost.SetTheme(v);
        var zoomLevels = new[] { 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2 };
        var zoom = K.Combo(zoomLevels.Select(z => (z.ToString(System.Globalization.CultureInfo.InvariantCulture), Math.Round(z * 100) + "%")),
            Settings.Zoom.ToString(System.Globalization.CultureInfo.InvariantCulture), v => MainWindow.Instance?.SetZoom(double.Parse(v, System.Globalization.CultureInfo.InvariantCulture)), 100);
        var close = K.Combo(new[] { ("", L.T("win.close.auto")), ("quit", L.T("settings.close.quit")), ("tray", L.T("settings.close.tray")) }, Settings.CloseAction,
            v => Ui.Run(() => Settings.Set(Json.O("close_action", v))), 220);
        return K.Col(0,
            K.Section(L.T("settings.appearance"),
                K.FormRow(L.T("settings.language"), K.Left(lang)),
                K.FormRow(L.T("shell.theme"), K.Left(theme)),
                K.FormRow(L.T("settings.zoom"), K.Left(zoom), L.T("win.settings.zoomHint"))),
            K.Section(L.T("win.settings.behavior"),
                K.FormRow(L.T("settings.close.title"), K.Left(close), L.T("win.close.help")),
                K.FormRow("", K.Check(L.T("client.settings.confirm_quit"), Settings.ConfirmQuit, v => Ui.Run(() => Settings.Set(Json.O("confirm_quit", v))))),
                K.FormRow("", K.Check(L.T("client.settings.restore_tabs"), Settings.RestoreTabs, v => Ui.Run(() => Settings.Set(Json.O("restore_tabs", v))))),
                K.FormRow("", K.Check(L.T("client.settings.check_update"), Settings.Data.Bool("check_update", true), v => Ui.Run(() => Settings.Set(Json.O("check_update", v)))))));
    }

    private FrameworkElement EditorPage()
    {
        var e = Settings.Editor;
        var font = new Field(e.Str("font"), "Cascadia Mono");
        font.Changed += v => Ui.Coalesce(font, () => Ui.Run(() => Settings.Set(Json.O("editor", Json.O("font", v.Trim())))));
        ComboBox Num(string key, IEnumerable<double> opts, double cur) => K.Combo(opts.Select(x => (x.ToString(), x.ToString())), cur.ToString(), v => Ui.Run(() => Settings.Set(Json.O("editor", Json.O(key, double.Parse(v))))), 80);
        return K.Col(0, K.Section(L.T("client.settings.editor"),
            K.FormRow(L.T("client.settings.editor.font"), K.Width(font, 240)),
            K.FormRow(L.T("client.settings.editor.font_size"), K.Left(Num("font_size", new double[] { 11, 12, 13, 14, 15, 16, 18, 20 }, Settings.EditorFontSize))),
            K.FormRow(L.T("client.settings.editor.tab_size"), K.Left(Num("tab_size", new double[] { 2, 4, 8 }, Settings.TabSize))),
            K.FormRow("", K.Check(L.T("client.settings.editor.word_wrap"), Settings.WordWrap, v => Ui.Run(() => Settings.Set(Json.O("editor", Json.O("word_wrap", v)))))),
            K.FormRow("", K.Check(L.T("client.settings.editor.line_numbers"), Settings.LineNumbers, v => Ui.Run(() => Settings.Set(Json.O("editor", Json.O("line_numbers", v))))))));
    }

    private FrameworkElement GridPage()
    {
        var g = Settings.Grid;
        ComboBox Num(string key, IEnumerable<double> opts, double cur) => K.Combo(opts.Select(x => (x.ToString(), x.ToString())), cur.ToString(), v => Ui.Run(() => Settings.Set(Json.O("grid", Json.O(key, double.Parse(v))))), 90);
        var nullText = new Field(Settings.NullText, "NULL");
        nullText.Changed += v => Ui.Coalesce(nullText, () => Ui.Run(() => Settings.Set(Json.O("grid", Json.O("null_text", v)))));
        var dateFmt = new Field(g.Str("date_format"), "yyyy-MM-dd HH:mm:ss");
        dateFmt.Changed += v => Ui.Coalesce(dateFmt, () => Ui.Run(() => Settings.Set(Json.O("grid", Json.O("date_format", v)))));
        return K.Col(0, K.Section(L.T("client.settings.grid"),
            K.FormRow(L.T("client.settings.grid.font_size"), K.Left(Num("font_size", new double[] { 11, 12, 13, 14 }, Settings.GridFontSize))),
            K.FormRow(L.T("client.settings.grid.row_height"), K.Left(Num("row_height", new double[] { 20, 22, 23, 24, 26, 28 }, Settings.RowHeight))),
            K.FormRow(L.T("client.settings.grid.page_size"), K.Left(Num("page_size", new double[] { 100, 500, 1000, 5000 }, Settings.PageSize))),
            K.FormRow(L.T("client.settings.grid.null_text"), K.Width(nullText, 160)),
            K.FormRow(L.T("client.settings.grid.date_format"), K.Width(dateFmt, 220))));
    }

    private FrameworkElement AboutPage()
    {
        FrameworkElement Line(string k, string v) => K.FormRow(k, K.Selectable(v, 12, TK.Text, mono: v.Contains('\\') || v.Contains('/')));
        return K.Col(0,
            K.Row(12, new System.Windows.Controls.Image { Source = AppIcon.Image, Width = 48, Height = 48 }, K.Col(2, K.Title("Lemi", 18), K.Muted(L.T("win.about.tagline")))),
            K.Gap(16),
            Line(L.T("client.about.version"), AppInfo.Version),
            Line(L.T("win.about.coreVersion"), Core.Version),
            Line(L.T("client.about.protocol"), Core.Hello.Num("protocol", 0) > 0 ? Json.FormatNumber(Core.Hello.Num("protocol", 0)) : "-"),
            Line(L.T("settings.platform"), AppInfo.OsVersion),
            K.FormRow(L.T("client.about.data_dir"), K.Row(6, K.Selectable(Core.DataDir, 12, TK.Text, mono: true),
                K.IconButton("folder", L.T("client.about.open_data_dir"), () => MainWindow.OpenUrl(Core.DataDir), 13, 22))),
            K.Gap(8),
            K.Row(8, K.Button(L.T("client.about.diagnostics"), Diagnostics.Show, "pulse"), K.Button(L.T("win.menu.website"), () => MainWindow.OpenUrl("https://github.com/LemonITCN/lemi"), "external-link")),
            K.Gap(20),
            UpdateSection());
    }

    /// <summary>
    /// 在线升级（§11.4）：打开时按设置自动检查一次；「检查更新」联网查询；有新版本显示版本、时间、更新内容与发布页；
    /// 能安装时「下载并安装」（进度可取消、验签失败醒目提示），下载好后「安装并重启」（先做退出确认，再交给核心）。
    /// </summary>
    private FrameworkElement UpdateSection()
    {
        if (Settings.Data.Bool("check_update", true) && !Updates.Checking) Ui.Run(() => Updates.Check(false));
        var region = new Region(() =>
        {
            var last = Updates.Last;
            var col = K.Col(8);
            var check = K.Button(L.T("menu.check_update").TrimEnd('…', '.'), () => Ui.Run(() => Updates.Check(true)), "refresh");
            check.IsEnabled = !Updates.Checking && !Updates.Downloading;
            var head = K.Row(8, K.Semi(L.T("client.update.current", "version", AppInfo.Version), 12.5), K.Spacer(), Updates.Checking ? K.Row(6, K.Spin(12), K.Muted(L.T("client.update.checking"))) : null, check);
            col.Children.Add(head);
            if (Updates.CheckError.Length > 0) col.Children.Add(K.Error(L.T("client.update.failed", "error", Updates.CheckError)));
            if (last == null) return col;
            if (!last.Bool("newer"))
            {
                if (last.Str("latest").Length > 0) col.Children.Add(K.Row(6, K.Icon("check", 14, TK.Success), K.Text(L.T("client.update.latest"), 12.5, TK.Text2)));
                if (last.Num("checked_at") > 0) col.Children.Add(K.Faint(L.T("client.update.last_checked", "time", Fmt.Time(last.Num("checked_at"))), 11.5));
                if (last.Str("error").Length > 0 && Updates.CheckError.Length == 0) col.Children.Add(K.Faint(L.T("client.update.failed", "error", last.Str("error")), 11.5, true));
                return col;
            }
            // 有新版本
            var title = K.Row(8, K.Icon("download", 15, TK.Accent), K.Semi(L.T("client.update.available", "version", last.Str("latest")), 13),
                last.Num("published_at") > 0 ? K.Faint(Fmt.Time(last.Num("published_at")), 11.5) : null, K.Spacer(),
                last.Str("url").Length > 0 ? K.Link(L.T("client.update.view_release"), () => MainWindow.OpenUrl(last.Str("url"))) : null);
            col.Children.Add(title);
            if (last.Str("notes").Length > 0)
            {
                var md = new MarkdownView { BaseSize = 12.5 };
                md.SetMarkdown(last.Str("notes"));
                var notes = K.Box(K.Scroll(K.Pad(md, 10)), TK.BgAlt, 6, TK.Border);
                notes.MaxHeight = 260;
                col.Children.Add(K.Col(4, K.Faint(L.T("client.update.notes"), 11.5), notes));
            }
            if (!last.Bool("can_install"))
            {
                col.Children.Add(K.Text(L.T("client.update.cannot_install", "reason", last.Str("reason")), 12, TK.Warning, wrap: true));
                return col;
            }
            if (Updates.BadSignature)
                col.Children.Add(K.Box(K.Row(8, K.Icon("warning", 16, TK.Danger), K.Grow(K.Text(L.T("client.update.verify_failed"), 12.5, TK.Danger, FontWeights.SemiBold, wrap: true))),
                    TK.DangerSoft, 6, null, new Thickness(12, 8, 12, 8)));
            if (Updates.DownloadError.Length > 0) col.Children.Add(K.Error(L.T("client.update.download_failed", "error", Updates.DownloadError)));
            if (Updates.ManualCommand.Length > 0)
            {
                col.Children.Add(K.Text(L.T("client.update.manual_title"), 12.5, TK.Text, FontWeights.SemiBold));
                col.Children.Add(K.Text(L.T("client.update.manual_hint"), 12, TK.Text2, wrap: true));
                col.Children.Add(K.Row(6, K.Grow(K.Selectable(Updates.ManualCommand, 12, TK.Text, mono: true)),
                    K.Button(L.T("client.update.copy_command"), () => { if (Clipboard2.SetText(Updates.ManualCommand)) Toast.Success(L.T("common.copied")); }, "copy")));
                return col;
            }
            if (Updates.Downloading)
            {
                var pct = Updates.Total > 0 ? Math.Floor(Updates.Done * 100 / Updates.Total) : 0;
                var bar = new ProgressBar { Height = 4, Maximum = 100, Value = pct, IsIndeterminate = Updates.Total <= 0, Width = 280 };
                col.Children.Add(K.Row(10, K.Text(L.T("client.update.downloading", "percent", pct), 12, TK.Text2), bar,
                    K.Button(L.T("client.update.cancel"), Updates.Cancel, kind: BtnKind.Ghost)));
                return col;
            }
            if (Updates.DownloadedPath.Length > 0)
            {
                if (last.Str("action") == "manual")
                    col.Children.Add(K.Left(K.Primary(L.T("client.update.download"), () => Ui.Run(Updates.Apply), "download")));
                else
                    col.Children.Add(K.Row(8, K.Primary(L.T("client.update.install_restart"), () => Ui.Run(Updates.Apply), "refresh"), K.Info(L.T("client.update.quit_notice"))));
                return col;
            }
            col.Children.Add(K.Left(K.Primary(L.T("client.update.download"), () => Ui.Run(Updates.Download), "download")));
            return col;
        }).On(Updates.Changed);
        return K.Section(L.T("win.update.title"), region);
    }

    // ================= 服务器页（与网页版设置相同的接口） =================

    private FrameworkElement NeedServer() => K.Faint(L.T("win.settings.serverOffline"));

    private FrameworkElement AccountPage()
    {
        var s = Server;
        if (s == null || !s.Connected) return NeedServer();
        var u = s.BootUser;
        var display = new Field(u.Str("display_name"));
        var email = new Field(u.Str("email"));
        var save = K.Primary(L.T("common.save"), () => Ui.Run(async () =>
        {
            try
            {
                await Core.Patch(s.Id, "/me", Json.O("display_name", display.Text.Trim(), "email", email.Text.Trim(), "locale", L.IsZh ? "zh-CN" : "en"));
                await AppState.RefreshServers();
                Toast.Success(L.T("common.saved"));
            }
            catch (Exception e) { Toast.Error(e); }
        }));
        return K.Col(0, K.Section(L.T("settings.profile"),
            K.FormRow(L.T("auth.username"), K.Text(u.Str("username"), 12.5, TK.Text, mono: true)),
            K.FormRow(L.T("auth.displayName"), K.Width(display, 300)),
            K.FormRow(L.T("auth.email"), K.Width(email, 300)),
            K.Left(save)));
    }

    private FrameworkElement SecurityPage()
    {
        var s = Server;
        if (s == null || !s.Connected) return NeedServer();
        var cur = new PasswordField(L.T("auth.passwordCurrent"));
        var pw = new PasswordField(L.T("auth.passwordNew"));
        var pw2 = new PasswordField(L.T("auth.passwordConfirm"));
        var change = K.Primary(L.T("common.save"), () => Ui.Run(async () =>
        {
            if (pw.Password != pw2.Password) { Toast.Error(L.T("auth.passwordMismatch")); return; }
            try
            {
                await Core.Post(s.Id, "/me/password", Json.O("current", cur.Password, "new", pw.Password));
                cur.Password = pw.Password = pw2.Password = "";
                Toast.Success(L.T("settings.passwordChanged"));
                body.Refresh();
            }
            catch (Exception e) { Toast.Error(e); }
        }));
        var sessions = new StackPanel();
        async Task LoadSessions()
        {
            try
            {
                var r = await Core.Get(s.Id, "/me/sessions");
                sessions.Children.Clear();
                foreach (var x in r.ArrOrEmpty("sessions").Objs())
                {
                    var key = x.Str("key");
                    // Lemi 客户端登录的会话带 client: {kind, name, platform, version}（desktop.md §6），显示成「Lemi 客户端 · 主机名」
                    var client = x.Obj("client");
                    var desktop = client?.Str("kind") == "desktop";
                    var name = desktop ? L.T("settings.desktopClient", "name", client!.Str("name").Length > 0 ? client.Str("name") : "-") : Device(x.Str("ua"));
                    var row = K.Row(10, K.Icon(desktop ? "monitor" : "globe", 14, TK.Text2),
                        K.Grow(K.Col(1, K.Row(6, K.Text(name, 12.5, TK.Text), x.Bool("current") ? K.Badge(L.T("settings.thisDevice"), TK.Accent, TK.AccentSoft) : null),
                            K.Faint(x.Str("ip") + " · " + Fmt.Relative(x.Num("last_seen_at")), 11))),
                        x.Bool("current") ? null : K.Button(L.T("settings.signOut"), () => Ui.Run(async () =>
                        {
                            try { await Core.Delete(s.Id, "/me/sessions/" + key); await LoadSessions(); }
                            catch (Exception e) { Toast.Error(e); }
                        }), kind: BtnKind.Ghost));
                    row.Margin = new Thickness(0, 4, 0, 4);
                    sessions.Children.Add(row);
                }
            }
            catch (Exception e) { sessions.Children.Add(K.Error(Errors.Text(e))); }
        }
        Ui.Run(LoadSessions);
        var totpOn = s.TotpEnabled;
        return K.Col(0,
            K.Section(L.T("settings.changePassword"), K.Row(4, K.Faint(L.T("auth.passwordHint"), 11.5)), K.Width(cur, 300), K.Width(pw, 300), K.Width(pw2, 300), K.Left(change)),
            K.Section(L.T("auth.mfaTitle"),
                K.Text(totpOn ? L.T("settings.totpOn", "n", s.BootUser.Num("recovery_left")) : L.T("settings.totpOff"), 12.5, TK.Text2, wrap: true),
                K.Row(8,
                    K.Button(totpOn ? L.T("settings.rebind") : L.T("auth.totpBind"), () => Ui.Run(() => Rebind(s))),
                    totpOn ? K.Button(L.T("settings.regenRecovery"), () => Ui.Run(async () =>
                    {
                        try
                        {
                            var r = await Dialogs.WithReauth(s.Id, () => Core.Post(s.Id, "/me/totp/recovery"));
                            var d = new Dialog(L.T("auth.recoveryTitle"), 440);
                            d.SetBody(ServerDialogs.RecoveryCodes(r.Strs("recovery_codes")));
                            d.AddButton(L.T("common.ok"), d.Accept, BtnKind.Primary);
                            d.ShowModal();
                            await AppState.RefreshServers();
                        }
                        catch (Exception e) { Toast.Error(e); }
                    })) : null)),
            K.Section(L.T("settings.sessions"), K.Faint(L.T("settings.sessionsHint"), 11.5), sessions,
                K.Left(K.Button(L.T("settings.signOutOthers"), () => Ui.Run(async () =>
                {
                    try { await Core.Post(s.Id, "/me/sessions/revoke-others"); await LoadSessions(); }
                    catch (Exception e) { Toast.Error(e); }
                })))));
    }

    private static string Device(string ua)
    {
        var os = ua.Contains("Windows") ? "Windows" : ua.Contains("iPhone") || ua.Contains("iPad") ? "iOS" : ua.Contains("Mac OS") ? "macOS" : ua.Contains("Android") ? "Android" : ua.Contains("Linux") ? "Linux" : "";
        var br = ua.Contains("Lemi-Desktop") ? "Lemi" : ua.Contains("Edg/") ? "Edge" : ua.Contains("Chrome/") ? "Chrome" : ua.Contains("Firefox/") ? "Firefox" : ua.Contains("Safari/") ? "Safari" : "";
        var s = string.Join(" · ", new[] { br, os }.Where(x => x.Length > 0));
        return s.Length > 0 ? s : ua.Length > 40 ? ua.Substring(0, 40) : ua;
    }

    /// <summary>重新绑定两步验证：先验证身份，再用核心的 servers.totp_setup 出二维码</summary>
    private async Task Rebind(ServerInfo s)
    {
        if (!Dialogs.Confirm(L.T("settings.rebindTitle"), L.T("settings.rebindHint"))) return;
        try
        {
            var r = await Dialogs.WithReauth(s.Id, () => Core.Obj("servers.totp_setup", Json.O("id", s.Id)));
            var d = new Dialog(L.T("auth.totpTitle"), 440);
            var code = new Field("", L.T("auth.code"), mono: true, fontSize: 15);
            d.SetBody(K.Col(12, r.Obj("qr") is { } q ? K.Center(K.Box(ServerDialogs.QrImage(q, 176), null, 6, TK.Border, new Thickness(8))) : null,
                K.Row(6, K.Faint(L.T("auth.totpManual"), 11.5), K.Grow(K.Selectable(r.Str("secret"), 12, TK.Text2, mono: true))), code));
            d.AddButton(L.T("common.cancel"), d.Cancel);
            d.AddButton(L.T("auth.totpBind"), () => Ui.Run(async () =>
            {
                try
                {
                    var res = await Core.Obj("servers.totp_confirm", Json.O("id", s.Id, "code", code.Text.Trim()));
                    d.SetBody(ServerDialogs.RecoveryCodes(res.Strs("recovery_codes")));
                    d.Footer.Children.Clear();
                    d.AddButton(L.T("auth.recoverySaved"), d.Accept, BtnKind.Primary);
                    await AppState.RefreshServers();
                }
                catch (Exception e) { d.ShowError(e); }
            }), BtnKind.Primary);
            d.ShowModal();
            body.Refresh();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private FrameworkElement WorkspacePage()
    {
        var s = Server;
        if (s == null || !s.Connected) return NeedServer();
        var w = Ws;
        var col = K.Col(0);
        if (s.Workspaces.Count > 1)
            col.Children.Add(K.FormRow(L.T("shell.workspaces"), K.Left(K.Combo(s.Workspaces.Select(x => (x.Id, x.Name)), w?.Id ?? "", v => Go(page, s.Id, v), 220))));
        if (w != null)
        {
            var admin = w.AtLeast("admin");
            var name = new Field(w.Name);
            var desc = new Field(w.Description);
            name.Box.IsEnabled = desc.Box.IsEnabled = admin;
            col.Children.Add(K.Section(L.T("settings.wsBasic"),
                K.FormRow(L.T("common.name"), K.Width(name, 300)),
                K.FormRow(L.T("common.description"), K.Width(desc, 420)),
                K.FormRow(L.T("settings.myRole"), K.Text(L.T("settings.roles." + (w.MyRole.Length > 0 ? w.MyRole : "none")), 12.5)),
                admin ? K.Left(K.Primary(L.T("common.save"), () => Ui.Run(async () =>
                {
                    try
                    {
                        await Core.Patch(s.Id, $"/workspaces/{w.Id}", Json.O("name", name.Text.Trim(), "description", desc.Text.Trim()));
                        await AppState.RefreshServers();
                        Toast.Success(L.T("common.saved"));
                    }
                    catch (Exception e) { Toast.Error(e); }
                }))) : null));
        }
        col.Children.Add(K.Section(L.T("settings.wsNew"), K.Text(L.T("settings.wsNewHint"), 12, TK.Text2, wrap: true),
            K.Left(K.Button(L.T("settings.wsNew"), () => Ui.Run(async () => { await CreateWorkspace(s); nav.Refresh(); body.Refresh(); }), "plus"))));
        // 删除空间：空间所有者或实例管理员（同网页版）
        if (w != null && (w.MyRole == "owner" || s.IsAdmin))
            col.Children.Add(K.Section(L.T("settings.wsDelete"), K.Text(L.T("settings.wsDeleteHint"), 12, TK.Text2, wrap: true),
                K.Left(K.Button(L.T("settings.wsDelete"), () => Ui.Run(async () =>
                {
                    if (!Dialogs.TypeToConfirm(L.T("settings.wsDelete"), L.T("settings.wsDeleteHint"), w.Name, L.T("common.delete"))) return;
                    try
                    {
                        await Dialogs.WithReauth(s.Id, () => Core.Delete(s.Id, $"/workspaces/{w.Id}", Json.O("confirm_name", w.Name)));
                        await AppState.RefreshServers();
                        Go(page, s.Id, "");
                    }
                    catch (Exception e) { Toast.Error(e); }
                }), "trash", BtnKind.Danger))));
        return col;
    }

    private FrameworkElement MembersPage()
    {
        var s = Server;
        var w = Ws;
        if (s == null || !s.Connected || w == null) return NeedServer();
        var admin = w.AtLeast("admin");
        var list = new StackPanel();
        var roles = new[] { "viewer", "member", "admin", "owner" };
        async Task Load()
        {
            try
            {
                var r = await Core.Get(s.Id, $"/workspaces/{w.Id}/members");
                Render(r.ArrOrEmpty("members").Objs().ToList());
            }
            catch (Exception e) { list.Children.Add(K.Error(Errors.Text(e))); }
        }
        void Render(List<JObj> members)
        {
            list.Children.Clear();
            foreach (var m in members)
            {
                var uid = m.Str("user_id");
                var self = uid == s.BootUser.Str("id");
                // 「所有者」只有空间所有者或实例管理员能给（同网页版）
                var canOwner = w.MyRole == "owner" || s.IsAdmin;
                var role = K.Combo(roles.Where(x => x != "owner" || canOwner || m.Str("role") == "owner").Select(x => (x, L.T("settings.roles." + x))), m.Str("role"), v => Ui.Run(async () =>
                {
                    try { Render((await Core.Put(s.Id, $"/workspaces/{w.Id}/members/{uid}", Json.O("role", v))).ArrOrEmpty("members").Objs().ToList()); }
                    catch (Exception e) { Toast.Error(e); await Load(); }
                }), 110);
                role.IsEnabled = admin && !self;
                var row = K.Row(10,
                    K.Grow(K.Col(1, K.Row(6, K.Text(m.Str("display_name").Length > 0 ? m.Str("display_name") : m.Str("username"), 12.5, TK.Text), K.Faint("@" + m.Str("username"), 11)),
                        K.Faint(m.Str("email"), 11))),
                    role,
                    admin || self ? K.Button(self ? L.T("settings.leave") : L.T("common.remove"), () => Ui.Run(async () =>
                    {
                        if (!Dialogs.Confirm(self ? L.T("settings.leaveTitle") : L.T("settings.removeMember", "name", m.Str("display_name", m.Str("username"))), "", null, true)) return;
                        try
                        {
                            await Core.Delete(s.Id, $"/workspaces/{w.Id}/members/{uid}");
                            if (self) await AppState.RefreshServers();
                            await Load();
                        }
                        catch (Exception e) { Toast.Error(e); }
                    }), kind: BtnKind.Ghost) : null);
                row.Margin = new Thickness(0, 4, 0, 4);
                list.Children.Add(row);
                list.Children.Add(K.HLine());
            }
        }
        Ui.Run(Load);
        var add = admin ? K.Button(L.T("settings.addMember"), () => Ui.Run(async () => { await AddMember(s, w); await Load(); }), "plus") : null;
        // 角色说明（同网页版）
        var desc = K.Col(4, roles.Select(r => (UIElement)K.Row(6, K.Text(L.T("settings.roles." + r), 12, TK.Text, FontWeights.SemiBold), K.Grow(K.Text(L.T("settings.roleDesc." + r), 12, TK.Text2, wrap: true)))).ToArray());
        return K.Col(10, K.Text(L.T("settings.membersHint"), 12, TK.Text2, wrap: true), add == null ? null : K.Left(add), list,
            K.Section(L.T("settings.rolesTitle"), desc));
    }

    private static async Task AddMember(ServerInfo s, WorkspaceInfo w)
    {
        var d = new Dialog(L.T("settings.addMember"), 460);
        var q = new Field("", L.T("settings.searchUser"));
        var role = K.Combo(new[] { "viewer", "member", "admin" }.Select(x => (x, L.T("settings.roles." + x))), "member", null, 120);
        var results = new StackPanel();
        q.Changed += v => Ui.Coalesce(q, () => Ui.Run(async () =>
        {
            results.Children.Clear();
            if (v.Trim().Length < 2) return;
            try
            {
                var r = await Core.Get(s.Id, $"/workspaces/{w.Id}/user-search", Json.O("q", v.Trim()));
                foreach (var u in r.ArrOrEmpty("users").Objs())
                {
                    var id = u.Str("id");
                    var b = new Btn { Padding = new Thickness(8, 5, 8, 5), CornerRadius = new CornerRadius(4), Child = K.Row(6, K.Text(u.Str("display_name", u.Str("username")), 12.5), K.Faint("@" + u.Str("username"), 11)) };
                    b.Click += () => Ui.Run(async () =>
                    {
                        try
                        {
                            await Core.Put(s.Id, $"/workspaces/{w.Id}/members/{id}", Json.O("role", K.ComboValue(role)));
                            d.Accept();
                        }
                        catch (Exception e) { d.ShowError(e); }
                    });
                    results.Children.Add(b);
                }
                if (results.Children.Count == 0) results.Children.Add(K.Faint(L.T("settings.noUser"), 11.5, true));
            }
            catch (Exception e) { d.ShowError(e); }
        }));
        d.SetBody(K.Col(10, K.Row(8, K.Grow(q), role), results));
        d.AddButton(L.T("common.close"), d.Cancel);
        d.Loaded += (_, _) => q.FocusInput();
        d.ShowModal();
        await Task.Yield();
    }
}

/// <summary>
/// 对外服务（docs/desktop.md §5.2）：打开后本机内核在 listen 上提供完整 Web 服务（网页版 + API + MCP），等同 lemi serve；
/// 第一次打开前若还没有可经网络登录的实例管理员，先建一个（首次网页登录时强制绑定两步验证）。
/// </summary>
internal sealed class ServicePage : Border
{
    private readonly Region view;
    private JObj state = new();
    private bool loading = true;

    public ServicePage()
    {
        view = new Region(Build);
        Child = view;
        AppState.ServiceChanged.Watch(this, () => Ui.Run(Load));
        Ui.Run(Load);
    }

    private async Task Load()
    {
        try
        {
            state = await Core.Obj("service.get");
            AppState.Service = state;
        }
        catch (Exception e) { state = Json.O("error", Errors.Text(e)); }
        loading = false;
        view.Refresh();
    }

    private UIElement Build()
    {
        if (loading) return K.Spin(16);
        var enabled = state.Bool("enabled");
        var listen = new Field(state.Str("listen", "0.0.0.0:7700"), "0.0.0.0:7700");
        var publicUrl = new Field(state.Str("public_url"), "https://lemi.example.com");
        var tls = state.Str("tls_mode", "off");
        var cert = new Field(state.Str("tls_cert"), L.T("win.service.certPath"));
        var key = new Field(state.Str("tls_key"), L.T("win.service.keyPath"));
        var domains = new Field(string.Join(",", state.Strs("acme_domains")), "lemi.example.com");
        var email = new Field(state.Str("acme_email"), "admin@example.com");
        var certRow = K.FormRow(L.T("service.tls_cert"), K.Width(cert, 360));
        var keyRow = K.FormRow(L.T("service.tls_key"), K.Width(key, 360));
        var domainsRow = K.FormRow(L.T("service.acme_domains"), K.Width(domains, 320));
        var emailRow = K.FormRow(L.T("service.acme_email"), K.Width(email, 260));
        void SyncTls()
        {
            certRow.Visibility = keyRow.Visibility = tls == "manual" ? Visibility.Visible : Visibility.Collapsed;
            domainsRow.Visibility = emailRow.Visibility = tls == "acme" ? Visibility.Visible : Visibility.Collapsed;
        }
        var tlsBox = K.Combo(new[] { ("off", L.T("service.tls.off")), ("manual", L.T("service.tls.manual")), ("acme", L.T("service.tls.acme")) }, tls, v => { tls = v; SyncTls(); }, 240);
        SyncTls();
        var toggle = new ToggleSwitch(enabled);
        toggle.Changed += on =>
        {
            // 关闭会踢掉网络上已登录的浏览器与客户端，先确认
            if (!on && enabled && !Dialogs.Confirm(L.T("service.title"), L.T("service.stop_confirm"), L.T("common.confirm"), true))
            {
                toggle.IsOn = true;
                return;
            }
            Ui.Run(() => Apply(on, listen.Text.Trim(), publicUrl.Text.Trim(), tls, cert.Text.Trim(), key.Text.Trim(), domains.Text.Trim(), email.Text.Trim(), toggle));
        };
        var urls = K.Col(4);
        foreach (var u in state.Strs("urls"))
            urls.Children.Add(K.Row(8, K.Selectable(u, 12.5, TK.Accent, mono: true), K.IconButton("copy", L.T("common.copy"), () => { if (Clipboard2.SetText(u)) Toast.Success(L.T("common.copied")); }, 13, 22),
                K.IconButton("external-link", L.T("common.open"), () => MainWindow.OpenUrl(u), 13, 22)));
        var save = K.Button(L.T("common.apply"), () => Ui.Run(() => Apply(enabled, listen.Text.Trim(), publicUrl.Text.Trim(), tls, cert.Text.Trim(), key.Text.Trim(), domains.Text.Trim(), email.Text.Trim(), toggle)), "check");
        var warning = state.Str("warning");
        var notes = K.Col(4,
            state.Str("error").Length > 0 ? K.Error(L.T("service.error", "error", state.Str("error"))) : null,
            warning == "insecure_http" ? K.Text(L.T("service.insecure_warning"), 12, TK.Warning, wrap: true) : null,
            warning.StartsWith("acme_redirect_failed", StringComparison.Ordinal) ? K.Text(L.T("service.acme_redirect_failed"), 12, TK.Warning, wrap: true) : null,
            state.Bool("restart_required") ? K.Text(L.T("service.restart_required"), 12, TK.Text2, wrap: true) : null);
        return K.Col(0,
            K.Row(10, toggle, K.Text(enabled ? L.T("service.enabled") : L.T("service.disabled"), 13, TK.Text, FontWeights.SemiBold), K.Info(L.T("service.desc"))),
            K.Gap(8),
            notes,
            enabled && state.Strs("urls").Count > 0 ? K.Section(L.T("service.urls"), urls) : null,
            K.Section(L.T("win.service.config"),
                K.FormRow(L.T("service.listen"), K.Width(listen, 220), L.T("service.listen_hint")),
                K.FormRow(L.T("service.public_url"), K.Width(publicUrl, 320), L.T("win.service.publicUrlHelp")),
                K.FormRow(L.T("service.tls_mode"), K.Left(tlsBox)),
                certRow, keyRow, domainsRow, emailRow,
                K.Left(save)),
            K.Section(L.T("win.service.admin"), K.Text(state.Bool("admin_exists") ? L.T("win.service.adminExists") : L.T("win.service.adminMissing"), 12, TK.Text2, wrap: true),
                state.Bool("admin_exists") ? null : K.Left(K.Button(L.T("service.admin_title"), () => Ui.Run(async () => { await CreateAdmin(); await Load(); }), "user"))));
    }

    private async Task Apply(bool on, string listen, string publicUrl, string tls, string cert, string key, string domains, string email, ToggleSwitch toggle)
    {
        try
        {
            if (on && !state.Bool("admin_exists"))
            {
                if (!await CreateAdmin())
                {
                    toggle.IsOn = false;
                    return;
                }
            }
            var p = Json.O("enabled", on, "listen", listen.Length > 0 ? listen : "0.0.0.0:7700", "public_url", publicUrl, "tls_mode", tls);
            if (tls == "manual") { p["tls_cert"] = cert; p["tls_key"] = key; }
            if (tls == "acme")
            {
                p["acme_domains"] = Json.A(domains.Split(',').Select(x => x.Trim()).Where(x => x.Length > 0));
                p["acme_email"] = email;
            }
            state = await Core.Obj("service.set", p);
            AppState.Service = state;
            AppState.ServiceChanged.Notify();
            view.Refresh();
        }
        catch (Exception e)
        {
            Toast.Error(e);
            toggle.IsOn = state.Bool("enabled");
        }
    }

    /// <summary>建一个可经网络登录的实例管理员（本机所有者不能经网络登录，§5.1）</summary>
    public static async Task<bool> CreateAdmin()
    {
        var d = new Dialog(L.T("service.admin_title"), 440);
        var user = new Field("", L.T("auth.username"));
        var pw = new PasswordField(L.T("auth.password"));
        var pw2 = new PasswordField(L.T("auth.passwordConfirm"));
        var email = new Field("", L.T("auth.email") + " (" + L.T("common.optional") + ")");
        var ok = false;
        d.SetBody(K.Col(10, K.Text(L.T("service.admin_desc"), 12, TK.Text2, wrap: true), user, pw, pw2, K.Faint(L.T("auth.passwordHint"), 11.5, true), email));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(L.T("common.create"), () => Ui.Run(async () =>
        {
            if (pw.Password != pw2.Password) { d.ShowError(L.T("auth.passwordMismatch")); return; }
            try
            {
                await Core.Call("service.create_admin", Json.O("username", user.Text.Trim(), "password", pw.Password, "email", email.Text.Trim()));
                ok = true;
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
        }), BtnKind.Primary);
        d.Loaded += (_, _) => user.FocusInput();
        d.ShowModal();
        await Task.Yield();
        return ok;
    }
}
