namespace Lemi;

/// <summary>
/// 通知（网页版 modules/notify，spec §15、§23.4）：工作空间设置「通知渠道」（渠道、事件订阅、测试、发送记录；查看者可看，管理员可改）、
/// 实例管理「系统邮件服务器」（实例管理员）。别的模块选通知渠道用 NotifyChannelPicker（渠道清单缓存在 NotifyChannels）。
/// </summary>
internal static class NotifyModule
{
    public static void Register()
    {
        SettingsWindow.AddPage(new SettingsWindow.Page("notify-channels", "notify.channels", "bell", "workspace", true, NotifyChannelsPage.Create, Order: 40, MinRole: "viewer"));
        SettingsWindow.AddPage(new SettingsWindow.Page("smtp", "notify.smtp", "mail", "admin", true, NotifySmtpPage.Create, Order: 30));
    }
}
