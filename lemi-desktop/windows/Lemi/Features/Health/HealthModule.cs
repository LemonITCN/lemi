namespace Lemi;

/// <summary>
/// 健康检查（网页版 modules/health）：活动栏「健康检查」（order 41）打开当前服务器 + 工作空间的健康标签；
/// 对象树连接右键「健康状态」打开连接所在空间的健康标签并选中它。对象树上的状态点由 AppState 维护（首次加载 + 实时消息）。
/// </summary>
internal static class HealthModule
{
    public static void Register()
    {
        Workbench.Factories["health"] = () => new HealthTab();
        Modules.AddRail(new Modules.RailItem("health", "pulse", "health.title", 41, Open: w => Open(w)));
        Modules.ConnectionMenus.Add(c => new MenuSpec?[] { new(L.T("health.tree"), () => Open(c), "pulse") });
    }

    /// <summary>打开健康标签（每个服务器 + 工作空间一个）：给了连接时打开连接所在的空间并选中它，否则用当前上下文的空间</summary>
    public static void Open(MainWindow w, string? connectionId = null)
    {
        var (s, ws) = Modules.Context(w);
        if (!string.IsNullOrEmpty(connectionId))
        {
            var c = (s != null ? AppState.Conn(s.Id, connectionId!) : null)
                    ?? AppState.Servers.Select(x => AppState.Conn(x.Id, connectionId!)).FirstOrDefault(x => x != null);
            if (c != null && AppState.Workspace(c.Server.Id, c.WorkspaceId) is { } cws)
            {
                s = c.Server;
                ws = cws;
            }
        }
        if (s == null || ws == null)
        {
            Toast.Info(L.T("win.shell.noWorkspace"));
            return;
        }
        OpenFor(w, s, ws, connectionId);
    }

    /// <summary>对象树「健康状态」：打开这个连接所在空间的健康标签并选中它</summary>
    public static void Open(ConnInfo c)
    {
        if (MainWindow.Instance is not { } w) return;
        var ws = AppState.Workspace(c.Server.Id, c.WorkspaceId);
        if (ws == null) Open(w, c.Id);
        else OpenFor(w, c.Server, ws, c.Id);
    }

    private static void OpenFor(MainWindow w, ServerInfo s, WorkspaceInfo ws, string? connectionId)
    {
        var t = new HealthTab
        {
            ServerId = s.Id, WorkspaceId = ws.Id, Key = $"health:{s.Id}:{ws.Id}",
            Title = L.T("health.title") + " · " + ws.Name, Selected = connectionId ?? "",
        };
        var opened = w.Workbench.Open(t);
        if (opened != t && !string.IsNullOrEmpty(connectionId)) opened.Select(connectionId!);
    }
}
