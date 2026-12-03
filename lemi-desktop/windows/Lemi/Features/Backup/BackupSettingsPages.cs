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
/// 设置 → mysqldump 工具（网页版 ToolsPage.vue，实例管理员）：清单里各版本的下载状态，下载 / 删除；
/// 也可以指定服务器上已安装的 mysqldump 与 mysql（会被执行，所以要求近期验证过身份）。
/// </summary>
internal sealed class BackupToolsPage : Border
{
    private readonly ServerInfo? server;
    private JObj? st;
    private string error = "", installing = "";
    private bool saving;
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
        view.Refresh();
    }

    private UIElement Build()
    {
        if (server == null || !server.Connected) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        if (st == null) return error.Length > 0 ? BackupUi.Note("danger", error) : K.Left(K.Spin(16));
        var col = K.Col(10);
        if (error.Length > 0) col.Children.Add(BackupUi.Note("danger", error));

        // 本机平台、下载地址
        col.Children.Add(K.Row(8, K.Faint(L.T("backup.tools.platform"), 12), K.Text(st.Str("platform").Length > 0 ? st.Str("platform") : "—", 12, TK.Text, FontWeights.SemiBold, mono: true),
            K.Gap(10), K.Faint(L.T("backup.tools.baseUrl"), 12), K.Grow(K.Selectable(st.Str("base_url"), 12, TK.Text2, mono: true, wrap: false)), K.Info(L.T("backup.tools.intro"))));
        if (st.Str("platform_error").Length > 0) col.Children.Add(BackupUi.Note("warning", st.Str("platform_error")));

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
        return col;
    }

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
