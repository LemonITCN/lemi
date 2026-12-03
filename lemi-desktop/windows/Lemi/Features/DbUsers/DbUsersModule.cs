namespace Lemi;

/// <summary>
/// 数据库账号（网页版 modules/dbusers）：对象树连接右键「账号与权限」打开账号标签（每个连接一个），
/// MySQL 为专门页面，其他有账号能力的驱动按 AccountAdmin 元数据通用渲染（docs/drivers.md §12.9）。
/// 只对有账号能力（users）且有管理权限的连接出现，同网页版 dbusers/index.ts。
/// </summary>
internal static class DbUsersModule
{
    public static void Register()
    {
        Workbench.Factories["dbusers"] = () => new DbUsersTab();
        Modules.ConnectionMenus.Add(c => c.DriverInfo?.Has("users") == true && c.CanManage
            ? new MenuSpec?[] { new(L.T("dbusers.title"), () => Open(c), "users") }
            : Array.Empty<MenuSpec?>());
    }

    /// <summary>打开某个连接的账号与权限标签（已经开着就切过去）</summary>
    public static void Open(ConnInfo c)
    {
        if (MainWindow.Instance is not { } w) return;
        w.Workbench.Open(new DbUsersTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id,
            Key = $"dbusers:{c.Server.Id}:{c.Id}", Title = $"{c.Name} · {L.T("dbusers.title")}",
        });
    }
}
