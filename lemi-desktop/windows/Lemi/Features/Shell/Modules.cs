using System.Windows;

namespace Lemi;

/// <summary>
/// 功能模块的接入点（同网页版 modules/registry.ts）：每个模块在自己的 Register 里登记活动栏项、标签类型
/// （Workbench.Factories，标签恢复用）、设置页（SettingsWindow.AddPage）、对象树连接右键菜单的追加项。
/// 增加功能只新增模块目录并在 RegisterAll 里调一次 Register，不需要改动外壳。
/// </summary>
internal static class Modules
{
    /// <summary>
    /// 左侧活动栏的一项（网页版 RailItem）：Panel 在侧栏显示面板（例如报告列表）；Open 直接打开页面（例如备份、健康检查、
    /// 定时任务，按服务器 + 工作空间各开一个标签）。Order 同网页版：报告 20、定时任务 30、备份 40、健康 41。
    /// </summary>
    internal sealed record RailItem(string Id, string Icon, string Label, int Order, Func<MainWindow, FrameworkElement>? Panel = null, Action<MainWindow>? Open = null);

    public static readonly List<RailItem> Rail = new();

    /// <summary>对象树里连接的右键菜单追加项（备份计划、立即备份、健康状态、监控、数据库账号……），按登记顺序放在「测试连接」之后</summary>
    public static readonly List<Func<ConnInfo, IEnumerable<MenuSpec?>>> ConnectionMenus = new();

    private static bool registered;

    /// <summary>主窗口建好之前调用一次（正常启动与自测都调）</summary>
    public static void RegisterAll()
    {
        if (registered) return;
        registered = true;
        // 驱动专属界面（四种新库的结构页、键视图、行菜单、动作字段…）先登记，功能模块取用时已就绪
        DriverUi.RegisterAll();
        foreach (var register in new Action[]
                 {
                     // 连接右键菜单按登记顺序追加，与网页版的顺序值一致：监控 50、数据库账号 55、备份 60、健康 61
                     ReportsModule.Register, TasksModule.Register, MonitorModule.Register, DbUsersModule.Register,
                     BackupModule.Register, HealthModule.Register, NotifyModule.Register, AdminModule.Register,
                 })
        {
            try { register(); }
            catch (Exception e) { Log.Error("功能模块登记失败：" + e); }
        }
    }

    public static void AddRail(RailItem item)
    {
        Rail.RemoveAll(x => x.Id == item.Id);
        Rail.Add(item);
        Rail.Sort((a, b) => a.Order.CompareTo(b.Order));
    }

    /// <summary>当前上下文的服务器与工作空间：当前标签 → 对象树选择 → 本机第一个空间（活动栏页面打开在这里）</summary>
    public static (ServerInfo? Server, WorkspaceInfo? Ws) Context(MainWindow w)
    {
        if (w.Workbench.Active is { } t && AppState.Workspace(t.ServerId, t.WorkspaceId) is { } ws1) return (ws1.Server, ws1);
        var (s, ws) = w.Explorer.ContextWorkspace();
        if (ws != null) return (s, ws);
        var local = AppState.Local;
        return (local, local?.Workspaces.FirstOrDefault());
    }
}
