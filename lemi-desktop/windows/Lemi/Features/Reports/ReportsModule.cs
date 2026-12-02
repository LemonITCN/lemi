namespace Lemi;

/// <summary>
/// 报告（网页版 modules/reports）：活动栏「报告」侧栏列表（order 20）、报告标签（原生阅读与编辑、引用块、公开链接、导出 HTML 用 render.report_html、PDF 用系统打印）。
/// 接入：Register 里登记活动栏（Modules.AddRail）、标签类型（Workbench.Factories）、设置页（SettingsWindow.AddPage）、
/// 对象树连接右键菜单（Modules.ConnectionMenus）。
/// </summary>
internal static class ReportsModule
{
    public static void Register()
    {
    }
}
