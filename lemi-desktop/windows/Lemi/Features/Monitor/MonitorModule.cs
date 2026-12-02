namespace Lemi;

/// <summary>
/// 监控（网页版 modules/monitor）：对象树「监控」打开监控标签，按驱动元数据通用渲染（GET /monitor、/monitor/action），MySQL / SQLite 旧页。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class MonitorModule
{
    public static void Register()
    {
    }
}
