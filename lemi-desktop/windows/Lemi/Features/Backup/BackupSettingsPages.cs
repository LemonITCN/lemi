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
/// 设置 → 数据库工具（网页版 ToolsPage.vue，实例管理员；spec §23.2、docs/drivers.md §8 的工具族）：按族（MySQL、PostgreSQL、MongoDB）
/// 分区，列出清单里各版本的下载状态，下载 / 删除，也可以指定服务器上已安装的这一族客户端（会被执行，所以要求近期验证过身份）。
/// 旧版服务器的 GET /admin/dumptools 没有 families，只有 mysql 族的旧字段：当作只有 mysql 一族，并走旧路由。
/// </summary>
internal sealed class BackupToolsPage : Border
{
    /// <summary>一个工具族（GET /admin/dumptools 的 families 一项）</summary>
    private sealed class Family
    {
        public string Id = "", Name = "", Platform = "", PlatformError = "", CustomVersion = "", CustomError = "";
        public List<string> Programs = new();
        public List<JObj> Versions = new();
        public JObj Custom = new();
    }

    private readonly ServerInfo? server;
    private List<Family>? families;
    private string baseUrl = "", error = "", current = "mysql";
    /// <summary>正在下载的「族/版本」</summary>
    private string installing = "";
    private bool saving, legacy;
    /// <summary>自定义路径表单：程序名 → 输入框（切换族或保存后按已保存的路径重填）</summary>
    private readonly Dictionary<string, Field> paths = new(StringComparer.Ordinal);
    private readonly Region view;

    public BackupToolsPage(ServerInfo? s)
    {
        server = s;
        view = new Region(Build);
        Child = view;
        if (s is { Connected: true }) Ui.Run(() => Load(true));
    }

    private Family? Current => families?.FirstOrDefault(f => f.Id == current) ?? families?.FirstOrDefault();

    /// <summary>resetPaths：用已保存的路径重填表单（下载、删除后不重填，免得丢掉正在填的路径）</summary>
    private async Task Load(bool resetPaths)
    {
        if (server == null) return;
        try
        {
            var st = await Core.Get(server.Id, "/admin/dumptools");
            baseUrl = st.Str("base_url");
            legacy = !st.Has("families");
            families = legacy ? new List<Family> { LegacyFamily(st) } : st.ArrOrEmpty("families").Objs().Select(ParseFamily).ToList();
            if (families.Count > 0 && families.All(f => f.Id != current)) current = families[0].Id;
            error = "";
            if (resetPaths) FillPaths();
        }
        catch (Exception e) { error = Errors.Text(e); }
        view.Refresh();
    }

    private static Family ParseFamily(JObj o) => new()
    {
        Id = o.Str("id"), Name = o.Str("name"), Platform = o.Str("platform"), PlatformError = o.Str("platform_error"),
        Programs = o.Strs("programs"), Versions = o.ArrOrEmpty("versions").Objs().ToList(), Custom = o.ObjOrEmpty("custom"),
        CustomVersion = o.Str("custom_version"), CustomError = o.Str("custom_error"),
    };

    /// <summary>旧版服务器：mysql 族的旧字段（custom 为 {mysqldump_path, mysql_path}）</summary>
    private static Family LegacyFamily(JObj st)
    {
        var c = st.ObjOrEmpty("custom");
        var custom = new JObj();
        if (c.Str("mysqldump_path").Length > 0) custom["mysqldump"] = c.Str("mysqldump_path");
        if (c.Str("mysql_path").Length > 0) custom["mysql"] = c.Str("mysql_path");
        return new Family
        {
            Id = "mysql", Name = "MySQL", Platform = st.Str("platform"), PlatformError = st.Str("platform_error"), Programs = new() { "mysqldump", "mysql" },
            Versions = st.ArrOrEmpty("versions").Objs().ToList(), Custom = custom, CustomVersion = st.Str("custom_version"), CustomError = st.Str("custom_error"),
        };
    }

    /// <summary>族的显示名：有 backup.tools.family.&lt;id&gt; 文案时用它，否则用服务端的名称</summary>
    private static string Label(Family f) => L.Has("backup.tools.family." + f.Id) ? L.T("backup.tools.family." + f.Id) : f.Name.Length > 0 ? f.Name : f.Id;

    private void FillPaths()
    {
        paths.Clear();
        if (Current is not { } f) return;
        foreach (var p in f.Programs) paths[p] = new Field(f.Custom.Str(p), "/usr/bin/" + p, mono: true);
    }

    private UIElement Build()
    {
        if (server == null || !server.Connected) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        if (families == null) return error.Length > 0 ? BackupUi.Note("danger", error) : K.Left(K.Spin(16));
        var col = K.Col(10);
        if (error.Length > 0) col.Children.Add(BackupUi.Note("danger", error));
        if (Current is not { } f) return col;

        // 族的切换、本机平台与下载地址
        var seg = new Segmented(families.Select(x => (x.Id, Label(x))), f.Id);
        seg.Changed += v =>
        {
            current = v;
            FillPaths();
            view.Refresh();
        };
        col.Children.Add(K.Row(6, seg, K.Info(L.T("backup.tools.introAll"))));
        col.Children.Add(K.Row(8, K.Faint(L.T("backup.tools.platform"), 12), K.Text(f.Platform.Length > 0 ? f.Platform : "—", 12, TK.Text, FontWeights.SemiBold, mono: true),
            K.Gap(10), K.Faint(L.T("backup.tools.baseUrl"), 12), K.Grow(K.Selectable(baseUrl, 12, TK.Text2, mono: true, wrap: false))));

        // 官方客户端：清单里的版本（下载 / 删除）
        var help = L.Has("backup.tools.familyHelp." + f.Id) ? L.T("backup.tools.familyHelp." + f.Id) : null;
        col.Children.Add(BackupUi.Head(L.T("backup.tools.downloads"), help));
        if (f.PlatformError.Length > 0) col.Children.Add(BackupUi.Note("warning", f.PlatformError));
        if (f.Versions.Count == 0) col.Children.Add(K.Box(K.Faint(L.T("backup.tools.none"), 12, true), null, 6, TK.Border, new Thickness(12)));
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
            foreach (var v in f.Versions) AddVersion(table, f, v);
            col.Children.Add(K.Box(table, null, 6, TK.Border));
        }

        // 指定服务器上已安装的客户端（这一族的程序全部指定，全部留空表示取消）
        col.Children.Add(BackupUi.Head(L.T("backup.tools.custom"), L.T("backup.tools.customHelpFamily", "programs", string.Join(" / ", f.Programs))));
        foreach (var p in f.Programs)
            if (paths.TryGetValue(p, out var field)) col.Children.Add(K.FormRow(L.T("backup.tools.path", "p", p), K.Width(field, 380), null, 150));
        if (f.CustomVersion.Length > 0)
            col.Children.Add(K.Margin(K.Row(6, K.Icon("success", 14, TK.Success), K.Text(L.T("backup.tools.customVersion", "v", f.CustomVersion), 12, TK.Success)), 150, 0, 0, 0));
        if (f.CustomError.Length > 0)
            col.Children.Add(K.Margin(K.Row(6, K.Top(K.Icon("warning", 14, TK.Warning)), K.Grow(K.Text(L.T("backup.tools.customError", "e", f.CustomError), 12, TK.Warning, wrap: true))), 150, 0, 0, 0));
        col.Children.Add(K.Margin(K.Left(saving ? BackupUi.BusyButton(L.T("common.save")) : K.Primary(L.T("common.save"), () => Ui.Run(SaveCustom))), 150, 4, 0, 0));
        return col;
    }

    private void AddVersion(BackupTable table, Family f, JObj v)
    {
        var ver = v.Str("version");
        var installed = v.Bool("installed");
        var pre = v.Str("source") == "preinstalled";
        var key = f.Id + "/" + ver;
        UIElement state = installed ? K.Badge(pre ? L.T("backup.tools.preinstalled") : L.T("backup.tools.installed"), TK.Success, TK.SuccessSoft, 11)
            : v.Bool("available") ? K.Badge(L.T("backup.tools.available"), TK.Text2, TK.Hover, 11)
            : K.Faint(L.T("backup.tools.unavailable"), 12);
        var acts = K.Row(4);
        if (v.Bool("available") && !installed)
            acts.Children.Add(installing == key ? BackupUi.BusyButton(L.T("backup.tools.installing"), 24)
                : BackupUi.Small(L.T("backup.tools.install"), () => Ui.Run(() => Install(f, ver)), "download", enabled: installing.Length == 0));
        if (installed && !pre) acts.Children.Add(BackupUi.Small(L.T("backup.tools.remove"), () => Ui.Run(() => Remove(f, ver)), null, BtnKind.DangerGhost));
        acts.HorizontalAlignment = HorizontalAlignment.Right;
        table.Add(new UIElement?[]
        {
            K.Text(ver, 12.5, TK.Text, mono: true), K.Text(v.Str("series"), 12, TK.Text2), state,
            K.Text(installed ? BackupFmt.Bytes(v.Num("size_bytes")) : "", 12, TK.Text2), acts,
        }, tip: v.Str("file").Length > 0 ? v.Str("file") : null);
    }

    /// <summary>某个版本的接口路径（旧版服务器没有族这一级，等同 mysql 族）</summary>
    private string VersionPath(Family f, string ver) =>
        legacy ? $"/admin/dumptools/{Uri.EscapeDataString(ver)}" : $"/admin/dumptools/{Uri.EscapeDataString(f.Id)}/{Uri.EscapeDataString(ver)}";

    private async Task Install(Family f, string ver)
    {
        if (server == null) return;
        installing = f.Id + "/" + ver;
        view.Refresh();
        try { await Core.Api(server.Id, "POST", VersionPath(f, ver) + "/install", new JObj(), timeoutMs: 600000); }
        catch (Exception e) { Toast.Error(e); }
        finally { installing = ""; }
        await Load(false);
    }

    private async Task Remove(Family f, string ver)
    {
        if (server == null) return;
        if (!Dialogs.Confirm(L.T("backup.tools.remove"), L.T("backup.tools.removeConfirmFamily", "name", Label(f), "v", ver), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(server.Id, VersionPath(f, ver));
            await Load(false);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>指定的程序会在服务器上执行，接口要求近期验证过身份：遇到 reauth_required 时先验证再重试</summary>
    private async Task SaveCustom()
    {
        if (server == null || Current is not { } f) return;
        saving = true;
        view.Refresh();
        try
        {
            var id = server.Id;
            var body = new JObj();
            foreach (var p in f.Programs) body[p] = paths.TryGetValue(p, out var field) ? field.Text.Trim() : "";
            // 旧版服务器：PUT /admin/dumptools/custom {mysqldump_path, mysql_path}
            var path = legacy ? "/admin/dumptools/custom" : $"/admin/dumptools/{Uri.EscapeDataString(f.Id)}/custom";
            if (legacy) body = Json.O("mysqldump_path", body.Str("mysqldump"), "mysql_path", body.Str("mysql"));
            await Dialogs.WithReauth(id, () => Core.Put(id, path, body));
            Toast.Success(L.T("common.saved"));
            await Load(true);
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            saving = false;
            view.Refresh();
        }
    }
}
