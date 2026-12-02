namespace Lemi;

/// <summary>
/// 备份（网页版 modules/backup）：活动栏「备份」（order 40）、对象树「备份计划 / 立即备份」、空间设置「存储目标」、实例设置「mysqldump 等工具」。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class BackupModule
{
    public static void Register()
    {
    }
}
