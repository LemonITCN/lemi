namespace Lemi;

/// <summary>
/// 驱动专属界面的宿主与通用入口（第三轮通用部分实现）：结构标签、数据视图标签、/actions 管理动作对话框、
/// Plan 执行结果（只显示一次）。驱动的代码可以直接调用这里的入口。
/// </summary>
internal static class DriverHosts
{
    /// <summary>登记宿主标签的类型（Workbench.Factories），启动时在各驱动登记之前调用</summary>
    public static void Register()
    {
    }

    /// <summary>打开结构标签：驱动登记了 Structure 时用它，否则用通用的只读结构页。section 为 fields / indexes / mapping / settings / stats</summary>
    public static void OpenStructure(ConnInfo c, string catalog, string db, string table, string section = "")
    {
    }

    /// <summary>打开数据：驱动登记了 DataView 时用它（例如 Redis 键视图），否则用表格标签</summary>
    public static void OpenData(ConnInfo c, string catalog, string db, string table)
    {
    }

    /// <summary>通用管理动作对话框（POST /connections/{cid}/actions：先预览再执行），字段按 DriverUi.ActionFields，没有时用 ActionField.Generic</summary>
    public static void RunAction(NodeContext ctx, string action)
    {
    }

    /// <summary>Plan 执行后的结果（新建 API Key 的密钥、reindex 任务 ID 等）：只显示这一次，可复制</summary>
    public static void ShowPlanResult(object? result)
    {
    }
}
