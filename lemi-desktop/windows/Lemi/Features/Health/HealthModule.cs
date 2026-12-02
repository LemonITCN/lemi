namespace Lemi;

/// <summary>
/// 健康检查（网页版 modules/health）：活动栏「健康」（order 41）、对象树「健康状态」，原生色块时间线与延迟曲线、可用率、设置。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class HealthModule
{
    public static void Register()
    {
    }
}
