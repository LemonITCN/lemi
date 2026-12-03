namespace Lemi;

/// <summary>
/// 监控（网页版 modules/monitor）：对象树连接右键「服务器监控」（SQLite 为「数据库状态」）打开监控标签，每个连接一个；
/// MySQL / SQLite 用专门页面，其他驱动按 GET /monitor 的分区元数据通用渲染（docs/drivers.md §12.9）。
/// 接入：标签类型（Workbench.Factories，重启后恢复）、对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class MonitorModule
{
    public static void Register()
    {
        Workbench.Factories["monitor"] = () => new MonitorTab();
        // 同网页版 registerTreeAction(['connection'])：驱动有 monitor 能力才出现
        Modules.ConnectionMenus.Add(c => c.DriverInfo?.Has("monitor") == true
            ? new MenuSpec?[] { new(L.T(IsSqlite(c) ? "monitor.titleSqlite" : "monitor.title"), () => Open(c), "pulse") }
            : Array.Empty<MenuSpec?>());
    }

    /// <summary>打开（或切到）这个连接的监控标签</summary>
    public static void Open(ConnInfo c) => OpenTab(c, null);

    /// <summary>打开监控标签，可指定分区（processes / status / variables / tables / slow，或通用监控的分区 ID）</summary>
    public static MonitorTab OpenTab(ConnInfo c, string? section)
    {
        var t = new MonitorTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Title = TitleFor(c), Key = $"monitor:{c.Server.Id}:{c.Id}",
        };
        if (section is { Length: > 0 }) t.Params["section"] = section;
        var opened = MainWindow.Instance!.Workbench.Open(t);
        if (!ReferenceEquals(opened, t) && section is { Length: > 0 }) opened.ShowSection(section);
        return opened;
    }

    /// <summary>SQLite 方言（同网页版 dialectOf：驱动的查询语言是 sql:sqlite 或驱动就是 sqlite）</summary>
    public static bool IsSqlite(ConnInfo c) => c.DriverInfo?.QueryLanguage == "sql:sqlite" || c.Driver == "sqlite";

    /// <summary>标签标题：连接名 · 服务器监控（SQLite 为「数据库状态」）</summary>
    public static string TitleFor(ConnInfo c) => $"{c.Name} · {L.T(IsSqlite(c) ? "monitor.titleSqlite" : "monitor.title")}";
}
