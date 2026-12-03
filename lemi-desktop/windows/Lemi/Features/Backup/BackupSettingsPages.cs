using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 设置 → 存储目标（网页版 TargetsSettingsPage.vue）：与备份页「存储目标」是同一份数据（空间级，所有计划都可以选用）。
/// 查看要空间成员，修改要空间管理员；本地目录只有实例管理员能配。
/// </summary>
internal sealed class BackupTargetsSettingsPage : Border
{
    public BackupTargetsSettingsPage(ServerInfo? s, WorkspaceInfo? ws)
    {
        if (s == null || !s.Connected || ws == null)
        {
            Child = K.Faint(L.T("win.settings.serverOffline"), 12, true);
            return;
        }
        var data = new BackupData(s.Id, ws.Id);
        var head = new Region(() =>
        {
            var bytes = data.Targets.Sum(t => t.Obj("usage")?.Num("bytes") ?? 0);
            var files = data.Targets.Sum(t => t.Obj("usage")?.Num("files") ?? 0);
            var add = data.AtLeast("admin") && data.Targets.Count > 0
                ? K.Button(L.T("backup.targets.new"), () => BackupTargetEditor.Open(data, null, this, _ => Ui.Run(() => data.Load(withRuns: false))), "plus", BtnKind.Primary)
                : null;
            return K.Row(8, K.Text(L.T("backup.summary.storage"), 12, TK.Text2), K.Text(BackupFmt.Bytes(bytes), 12.5, TK.Text, FontWeights.SemiBold),
                K.Faint(L.T("backup.summary.files", "n", files), 11.5), K.Info(L.T("backup.targets.settingsIntro")), K.Spacer(), data.Loading ? K.Spin(13) : null, add);
        }).On(data.Changed);
        Child = K.Col(12, head, new BackupTargetsPane(data, null, scroll: false));
        Ui.Run(() => data.Load(withRuns: false));
    }
}

/// <summary>
/// 设置 → 还原校验（空间备份设置里的校验连接，docs/drivers.md §8、spec §23.1）：同一种数据库在空间里共用一个校验连接，
/// 还原校验把备份还原到它上面的临时库（Redis 为空的逻辑库、Elasticsearch 为临时索引），比对后删除。
/// 网页版只能在计划编辑里改当前驱动的那一项；这里把本空间里有连接、能备份、需要校验连接的驱动集中列出
/// （文件型数据库在 Lemi 数据目录里校验，不列）。查看要空间成员，修改要空间管理员，选了立即保存。
/// </summary>
internal sealed class BackupVerifySettingsPage : Border
{
    private readonly ServerInfo? server;
    private readonly WorkspaceInfo? ws;
    private BackupVerifyConns? settings;
    private List<ConnInfo> conns = new();
    private string error = "", saving = "";
    private readonly Dictionary<string, string> rowErrors = new(StringComparer.Ordinal);
    private readonly Region view;

    public BackupVerifySettingsPage(ServerInfo? s, WorkspaceInfo? w)
    {
        server = s;
        ws = w;
        view = new Region(Build);
        Child = view;
        if (s is not { Connected: true } || w == null) return;
        // 连接增删、改成只读后候选跟着变
        AppState.ConnsChanged.Watch(this, () =>
        {
            if (AppState.CachedConns(s.Id, w.Id) is { } c) conns = c.List;
            view.Invalidate();
        });
        Ui.Run(Load);
    }

    private async Task Load()
    {
        if (server == null || ws == null) return;
        try
        {
            var c = AppState.Connections(server.Id, ws.Id);
            var st = BackupVerifyConns.Load(server.Id, ws.Id);
            conns = (await c).List;
            settings = await st;
            error = "";
        }
        catch (Exception e) { error = Errors.Text(e); }
        view.Refresh();
    }

    /// <summary>要列出的驱动：本空间里有连接、驱动有备份方式、不是文件型（SQLite 不需要校验连接）；按驱动名排序</summary>
    private List<string> Drivers(string serverId) => conns.Where(BackupDrivers.Backupable).Where(c => !(c.DriverInfo?.FileBased ?? c.Driver == "sqlite"))
        .Select(c => c.Driver).Distinct(StringComparer.Ordinal)
        .OrderBy(d => BackupDrivers.DriverName(serverId, d), StringComparer.CurrentCultureIgnoreCase).ToList();

    private UIElement Build()
    {
        if (server is not { Connected: true } || ws == null) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        if (settings == null) return error.Length > 0 ? BackupUi.Note("danger", error) : K.Left(K.Spin(16));
        var col = K.Col(10, K.Row(4, K.Text(L.T("backup.form.verifyConn"), 12, TK.Text2), K.Info(L.T("win.backup.verifyIntro"))));
        if (error.Length > 0) col.Children.Add(BackupUi.Note("danger", error));
        var drivers = Drivers(server.Id);
        if (drivers.Count == 0)
        {
            col.Children.Add(K.Box(K.Faint(L.T("win.backup.verifyNone"), 12, true), null, 6, TK.Border, new Thickness(12)));
            return col;
        }
        var admin = ws.AtLeast("admin");
        var rows = K.Col(0);
        foreach (var d in drivers) rows.Children.Add(Row(server.Id, d, admin));
        col.Children.Add(K.Box(rows, null, 6, TK.Border, new Thickness(12, 10, 12, 0)));
        return col;
    }

    /// <summary>一个驱动一行：驱动图标与名称（说明气泡按驱动）、校验连接下拉、保存中 / 保存失败</summary>
    private FrameworkElement Row(string serverId, string driver, bool admin)
    {
        var cur = settings!.For(driver);
        var cb = K.Combo(BackupVerifyConns.Choices(conns, driver, cur), cur, v =>
        {
            // 下拉关掉之后再保存（保存时整页重画）
            if (v != cur) Ui.Post(() => Ui.Run(() => Change(driver, v)));
        }, 280);
        cb.IsEnabled = admin && saving.Length == 0;
        if (!admin)
        {
            K.Tip(cb, L.T("backup.form.verifyConnAdminOnly"));
            ToolTipService.SetShowOnDisabled(cb, true);
        }
        var label = K.Row(6, K.Icon(BackupDrivers.DriverIcon(serverId, driver), 14, TK.Text2), K.Text(BackupDrivers.DriverName(serverId, driver), 12, TK.Text),
            K.Info(BackupDrivers.VerifyConnHelp(driver)));
        var control = K.Col(4, K.Row(8, cb, saving == driver ? K.Spin(13) : null), rowErrors.TryGetValue(driver, out var err) ? K.Error(err) : null);
        var g = new Grid { Margin = new Thickness(0, 0, 0, 10) };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(190) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        label.VerticalAlignment = VerticalAlignment.Top;
        label.Margin = new Thickness(0, 5, 0, 0);
        g.Children.Add(label);
        Grid.SetColumn(control, 1);
        g.Children.Add(control);
        return g;
    }

    private async Task Change(string driver, string connId)
    {
        if (server == null || ws == null || saving.Length > 0) return;
        saving = driver;
        rowErrors.Remove(driver);
        view.Refresh();
        try
        {
            settings = await BackupVerifyConns.Save(server.Id, ws.Id, driver, connId);
            Toast.Success(L.T("common.saved"));
        }
        catch (Exception e) { rowErrors[driver] = Errors.Text(e); }
        finally
        {
            saving = "";
            view.Refresh();
        }
    }
}

/// <summary>
/// 设置 → 备份客户端工具（网页版 ToolsPage.vue，实例管理员；docs/drivers.md §8 的工具族）：
/// MySQL 客户端为清单里各版本的下载状态，下载 / 删除，也可以指定服务器上已安装的 mysqldump 与 mysql（会被执行，所以要求近期验证过身份）；
/// PostgreSQL 客户端（pg_dump、pg_restore、psql）与 MongoDB Database Tools（mongodump、mongorestore）服务端还没有管理接口
/// （/admin/dumptools 只管 mysql 族），这里列出程序、版本规则与发布标签，备份或还原第一次用到时按清单自动下载。
/// </summary>
internal sealed class BackupToolsPage : Border
{
    private readonly ServerInfo? server;
    private JObj? st;
    private string error = "", installing = "";
    private bool saving;
    /// <summary>这台服务器的驱动描述（只用来判断有没有 pg_dump、mongodump 方式；取不到时各族都列出）</summary>
    private List<DriverInfo>? drivers;
    private readonly Field dump = new("", "/usr/bin/mysqldump", mono: true);
    private readonly Field mysql = new("", "/usr/bin/mysql", mono: true);
    private readonly Region view;

    public BackupToolsPage(ServerInfo? s)
    {
        server = s;
        view = new Region(Build);
        Child = view;
        if (s is { Connected: true }) Ui.Run(Load);
    }

    private async Task Load()
    {
        if (server == null) return;
        try
        {
            st = await Core.Get(server.Id, "/admin/dumptools");
            dump.Text = st.ObjOrEmpty("custom").Str("mysqldump_path");
            mysql.Text = st.ObjOrEmpty("custom").Str("mysql_path");
            error = "";
        }
        catch (Exception e) { error = Errors.Text(e); }
        try { drivers ??= await AppState.Drivers(server.Id); }
        catch (Exception e) { Log.Error("取驱动描述失败：" + e.Message); }
        view.Refresh();
    }

    /// <summary>服务器上有这种驱动、而且它有这种备份方式（旧版服务器没有 PostgreSQL、MongoDB 时不列它们的工具族）</summary>
    private bool HasMethod(string driver, string method) =>
        drivers == null || drivers.Any(d => d.Id == driver && (!d.Raw.Has("methods") || BackupDrivers.Methods(d).Contains(method)));

    private UIElement Build()
    {
        if (server == null || !server.Connected) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        if (st == null) return error.Length > 0 ? BackupUi.Note("danger", error) : K.Left(K.Spin(16));
        var col = K.Col(10);
        if (error.Length > 0) col.Children.Add(BackupUi.Note("danger", error));

        // 本机平台、下载地址（各工具族共用）
        col.Children.Add(K.Row(8, K.Faint(L.T("backup.tools.platform"), 12), K.Text(st.Str("platform").Length > 0 ? st.Str("platform") : "—", 12, TK.Text, FontWeights.SemiBold, mono: true),
            K.Gap(10), K.Faint(L.T("backup.tools.baseUrl"), 12), K.Grow(K.Selectable(st.Str("base_url"), 12, TK.Text2, mono: true, wrap: false))));
        if (st.Str("platform_error").Length > 0) col.Children.Add(BackupUi.Note("warning", st.Str("platform_error")));

        // MySQL 客户端：清单里的版本（下载 / 删除）与指定服务器上已安装的客户端
        col.Children.Add(FamilyHead("mysql", L.T("win.backup.tools.family.mysql"), L.T("backup.tools.intro"), first: true));
        col.Children.Add(K.FormRow(L.T("win.backup.tools.programs"), K.Text("mysqldump · mysql", 12, TK.Text, mono: true), null, 150));
        var versions = st.ArrOrEmpty("versions").Objs().ToList();
        if (versions.Count == 0) col.Children.Add(K.Box(K.Faint(L.T("backup.tools.none"), 12, true), null, 6, TK.Border, new Thickness(12)));
        else
        {
            var table = new BackupTable(new BackupTable.Col[]
            {
                new(L.T("backup.tools.version"), new GridLength(1, GridUnitType.Star)),
                new(L.T("backup.tools.series"), new GridLength(80)),
                new(L.T("backup.tools.state"), new GridLength(120)),
                new(L.T("backup.tools.size"), new GridLength(90), Right: true),
                new("", new GridLength(170)),
            }, scroll: false);
            foreach (var v in versions) AddVersion(table, v);
            col.Children.Add(K.Box(table, null, 6, TK.Border));
        }

        // 指定服务器上已安装的客户端
        col.Children.Add(BackupUi.Head(L.T("backup.tools.custom"), L.T("backup.tools.customHelp")));
        col.Children.Add(K.FormRow(L.T("backup.tools.mysqldump"), K.Width(dump, 380), null, 150));
        col.Children.Add(K.FormRow(L.T("backup.tools.mysql"), K.Width(mysql, 380), null, 150));
        if (st.Str("custom_version").Length > 0)
            col.Children.Add(K.Margin(K.Row(6, K.Icon("success", 14, TK.Success), K.Text(L.T("backup.tools.customVersion", "v", st.Str("custom_version")), 12, TK.Success)), 150, 0, 0, 0));
        if (st.Str("custom_error").Length > 0)
            col.Children.Add(K.Margin(K.Row(6, K.Top(K.Icon("warning", 14, TK.Warning)), K.Grow(K.Text(L.T("backup.tools.customError", "e", st.Str("custom_error")), 12, TK.Warning, wrap: true))), 150, 0, 0, 0));
        col.Children.Add(K.Margin(K.Left(saving ? BackupUi.BusyButton(L.T("common.save")) : K.Primary(L.T("common.save"), () => Ui.Run(SaveCustom))), 150, 4, 0, 0));

        // PostgreSQL 客户端、MongoDB Database Tools：服务端还没有管理接口，需要时按清单自动下载
        if (HasMethod("postgres", "pg_dump"))
        {
            col.Children.Add(FamilyHead("postgres", L.T("win.backup.tools.family.postgres"), L.T("win.backup.tools.pgHelp")));
            col.Children.Add(AutoFamily("pg_dump · pg_restore · psql", L.T("win.backup.tools.pgVersions"), "tools-postgres-*"));
        }
        if (HasMethod("mongodb", "mongodump"))
        {
            col.Children.Add(FamilyHead("mongodb", L.T("win.backup.tools.family.mongo"), L.T("win.backup.tools.mongoHelp")));
            col.Children.Add(AutoFamily("mongodump · mongorestore", L.T("win.backup.tools.mongoVersions"), "tools-mongo-*"));
        }
        return col;
    }

    /// <summary>工具族的标题：图标、名称、说明气泡；不是第一个时上面加一条分隔线</summary>
    private static FrameworkElement FamilyHead(string icon, string title, string info, bool first = false)
    {
        var row = K.Row(6, K.Icon(IconSet.Has(icon) ? icon : "download", 15, TK.Text2), K.Text(title, 13, TK.Text, FontWeights.SemiBold), K.Info(info));
        if (first) return K.Margin(row, 0, 8, 0, 2);
        return K.Col(14, K.Margin(K.HLine(), 0, 12, 0, 0), K.Margin(row, 0, 0, 0, 2));
    }

    /// <summary>服务端还不能管理的工具族：程序、版本规则、发布标签、按需自动下载</summary>
    private static FrameworkElement AutoFamily(string programs, string versions, string tag) => K.Col(0,
        K.FormRow(L.T("win.backup.tools.programs"), K.Text(programs, 12, TK.Text, mono: true), null, 150),
        K.FormRow(L.T("backup.tools.version"), K.Text(versions, 12, TK.Text, wrap: true), null, 150),
        K.FormRow(L.T("win.backup.tools.release"), K.Selectable(tag, 12, TK.Text2, mono: true, wrap: false), null, 150),
        K.FormRow(L.T("backup.tools.state"), K.Row(4, K.Badge(L.T("win.backup.tools.auto"), TK.Text2, TK.Hover, 11), K.Info(L.T("win.backup.tools.autoHelp"))), null, 150));

    private void AddVersion(BackupTable table, JObj v)
    {
        var ver = v.Str("version");
        var installed = v.Bool("installed");
        var pre = v.Str("source") == "preinstalled";
        UIElement state = installed ? K.Badge(pre ? L.T("backup.tools.preinstalled") : L.T("backup.tools.installed"), TK.Success, TK.Hover, 11)
            : v.Bool("available") ? K.Badge(L.T("backup.tools.available"), TK.Text2, TK.Hover, 11)
            : K.Faint(L.T("backup.tools.unavailable"), 12);
        var acts = K.Row(4);
        if (v.Bool("available") && !installed)
            acts.Children.Add(installing == ver ? BackupUi.BusyButton(L.T("backup.tools.installing"), 24) : BackupUi.Small(L.T("backup.tools.install"), () => Ui.Run(() => Install(ver)), "download"));
        if (installed && !pre) acts.Children.Add(BackupUi.Small(L.T("backup.tools.remove"), () => Ui.Run(() => Remove(ver)), null, BtnKind.DangerGhost));
        acts.HorizontalAlignment = HorizontalAlignment.Right;
        table.Add(new UIElement?[]
        {
            K.Text(ver, 12.5, TK.Text, mono: true), K.Text(v.Str("series"), 12, TK.Text2), state,
            K.Text(installed ? BackupFmt.Bytes(v.Num("size_bytes")) : "", 12, TK.Text2), acts,
        }, tip: v.Str("file").Length > 0 ? v.Str("file") : null);
    }

    private async Task Install(string ver)
    {
        if (server == null) return;
        installing = ver;
        view.Refresh();
        try
        {
            await Core.Api(server.Id, "POST", $"/admin/dumptools/{Uri.EscapeDataString(ver)}/install", new JObj(), timeoutMs: 600000);
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            installing = "";
        }
        await Load();
    }

    private async Task Remove(string ver)
    {
        if (server == null) return;
        if (!Dialogs.Confirm(L.T("backup.tools.remove"), L.T("backup.tools.removeConfirm", "v", ver), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(server.Id, $"/admin/dumptools/{Uri.EscapeDataString(ver)}");
            await Load();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>指定的程序会在服务器上执行，接口要求近期验证过身份：遇到 reauth_required 时先验证再重试</summary>
    private async Task SaveCustom()
    {
        if (server == null) return;
        saving = true;
        view.Refresh();
        try
        {
            var id = server.Id;
            var body = Json.O("mysqldump_path", dump.Text.Trim(), "mysql_path", mysql.Text.Trim());
            await Dialogs.WithReauth(id, () => Core.Put(id, "/admin/dumptools/custom", body));
            Toast.Success(L.T("common.saved"));
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            saving = false;
        }
        await Load();
    }
}
