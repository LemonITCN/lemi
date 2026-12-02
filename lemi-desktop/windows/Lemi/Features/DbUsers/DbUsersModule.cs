namespace Lemi;

/// <summary>
/// 数据库账号（网页版 modules/dbusers）：对象树「数据库账号」打开账号标签，AccountAdmin 通用 + MySQL 旧页。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class DbUsersModule
{
    public static void Register()
    {
    }
}
