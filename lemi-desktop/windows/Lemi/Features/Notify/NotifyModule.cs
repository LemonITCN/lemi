namespace Lemi;

/// <summary>
/// 通知（网页版 modules/notify）：空间设置「通知渠道」（事件订阅、测试、发送记录）、实例设置「系统邮件」。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class NotifyModule
{
    public static void Register()
    {
    }
}
