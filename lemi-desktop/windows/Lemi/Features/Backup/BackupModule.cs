namespace Lemi;

/// <summary>
/// 备份（网页版 modules/backup）：活动栏「备份」（order 40）、对象树「备份计划 / 立即备份」、空间设置「存储目标」与「还原校验」（各驱动的校验连接）、
/// 实例设置「数据库工具」（mysql、postgres、mongo 三个工具族）。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class BackupModule
{
    public static void Register()
    {
        BackupLive.Start();
        Workbench.Factories["backup"] = () => new BackupTab();
        Modules.AddRail(new Modules.RailItem("backups", "archive", "backup.title", 40, Open: w => Open(w)));
        Modules.ConnectionMenus.Add(ConnectionMenu);
        SettingsWindow.AddPage(new SettingsWindow.Page("backup-targets", "backup.form.targets", "cloud-up", "workspace", true,
            w => new BackupTargetsSettingsPage(w.CurrentServer, w.CurrentWs), Order: 50, MinRole: "viewer"));
        SettingsWindow.AddPage(new SettingsWindow.Page("backup-verify", "backup.form.verify", "check", "workspace", true,
            w => new BackupVerifySettingsPage(w.CurrentServer, w.CurrentWs), Order: 51, MinRole: "viewer"));
        SettingsWindow.AddPage(new SettingsWindow.Page("dumptools", "backup.tools.title", "download", "admin", true,
            w => new BackupToolsPage(w.CurrentServer), Order: 40));
    }

    /// <summary>
    /// 打开备份页：在 Modules.Context(w) 给出的服务器 + 工作空间里打开或激活备份标签（每个服务器 + 空间一个）。
    /// section 为 plans / runs / targets / restores；connectionId 按该连接筛选（给了连接时优先用连接所在的服务器与空间）。
    /// </summary>
    public static void Open(MainWindow w, string? section = null, string? connectionId = null)
    {
        ServerInfo? s = null;
        WorkspaceInfo? ws = null;
        if (!string.IsNullOrEmpty(connectionId))
        {
            var c = AppState.Servers.Select(x => AppState.Conn(x.Id, connectionId!)).FirstOrDefault(x => x != null);
            if (c != null)
            {
                s = c.Server;
                ws = AppState.Workspace(c.Server.Id, c.WorkspaceId);
            }
        }
        if (ws == null) (s, ws) = Modules.Context(w);
        if (s == null || ws == null)
        {
            Toast.Info(L.T("win.shell.noWorkspace"));
            return;
        }
        OpenIn(w, ws, section, connectionId);
    }

    /// <summary>在指定的服务器 + 工作空间里打开（对象树的连接右键用连接所在的空间，不看当前标签）</summary>
    public static BackupTab OpenIn(MainWindow w, WorkspaceInfo ws, string? section, string? connectionId, bool newPlan = false)
    {
        var tab = new BackupTab
        {
            ServerId = ws.Server.Id, WorkspaceId = ws.Id, Key = BackupTab.KeyOf(ws.Server.Id, ws.Id),
            Title = L.T("backup.title") + " · " + ws.Name,
            Section = section != null && BackupTab.SectionIds.Contains(section) ? section : "plans",
            ConnFilter = connectionId ?? "",
            PendingNewPlan = newPlan,
        };
        var opened = w.Workbench.Open(tab);
        if (opened != tab) opened.Go(section, connectionId, newPlan);
        return opened;
    }

    /// <summary>对象树连接右键（同网页版 index.ts）：驱动有备份方式的连接才有；「立即备份」要空间成员 + 对连接有写权限且连接不是只读</summary>
    private static IEnumerable<MenuSpec?> ConnectionMenu(ConnInfo c)
    {
        if (!BackupData.Backupable(c)) yield break;
        var ws = AppState.Workspace(c.Server.Id, c.WorkspaceId);
        if (ws == null) yield break;
        yield return new MenuSpec(L.T("backup.tree.plans"), () => { if (MainWindow.Instance is { } w) OpenIn(w, ws, "plans", c.Id); }, "archive");
        if (ws.AtLeast("member") && c.Access is "write" or "manage" && !c.ReadOnly)
            yield return new MenuSpec(L.T("backup.tree.runNow"), () => Ui.Run(() => BackupNow(c, ws)), "play");
    }

    /// <summary>立即备份某连接：只有一个计划时直接运行并转到运行记录；多个时打开该连接的计划；没有计划时管理员打开新建，其他人提示</summary>
    private static async Task BackupNow(ConnInfo c, WorkspaceInfo ws)
    {
        var w = MainWindow.Instance;
        if (w == null) return;
        try
        {
            var r = await Core.Get(c.Server.Id, $"/workspaces/{ws.Id}/backups/plans", Json.O("connection", c.Id));
            var plans = r.ArrOrEmpty("plans").Objs().ToList();
            if (plans.Count == 1)
            {
                await Core.Post(c.Server.Id, $"/workspaces/{ws.Id}/backups/plans/{plans[0].Str("id")}/run");
                Toast.Success(L.T("backup.started"));
                OpenIn(w, ws, "runs", c.Id);
            }
            else if (plans.Count > 1) OpenIn(w, ws, "plans", c.Id);
            else if (ws.AtLeast("admin")) OpenIn(w, ws, "plans", c.Id, newPlan: true);
            else Toast.Info(L.T("backup.noPlanForConn"));
        }
        catch (Exception e) { Toast.Error(e); }
    }
}
