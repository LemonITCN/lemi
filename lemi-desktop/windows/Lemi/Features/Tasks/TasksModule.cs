namespace Lemi;

/// <summary>
/// 定时任务（网页版 modules/agent-tasks）：活动栏「定时任务」（order 30）、计划编辑、运行记录与完整对话。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class TasksModule
{
    public static void Register()
    {
    }
}
