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
        Workbench.Factories["structure"] = () => new DriverStructureTab();
        Workbench.Factories["dataview"] = () => new DriverDataTab();
    }

    /// <summary>打开结构标签：驱动登记了 Structure 时用它，否则用通用的只读结构页。section 为 fields / indexes / mapping / settings / stats</summary>
    public static void OpenStructure(ConnInfo c, string catalog, string db, string table, string section = "")
    {
        if (MainWindow.Instance is not { } w) return;
        var t = new DriverStructureTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Catalog = catalog, Db = db, Table = table, Section = section,
            Key = DriverStructureTab.KeyOf(c, catalog, db, table), Title = table + " · " + L.T("structure.title"),
        };
        var opened = w.Workbench.Open(t);
        // 已经开着：切到要看的分区
        if (!ReferenceEquals(opened, t) && section.Length > 0) opened.ShowSection(section);
    }

    /// <summary>打开数据：驱动登记了 DataView 时用它（例如 Redis 键视图），否则用表格标签</summary>
    public static void OpenData(ConnInfo c, string catalog, string db, string table)
    {
        if (MainWindow.Instance is not { } w) return;
        if (DriverUi.For(c)?.DataView == null)
        {
            MainWindow.OpenTable(c, db, table, catalog);
            return;
        }
        w.Workbench.Open(new DriverDataTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Catalog = catalog, Db = db, Table = table,
            Key = DriverDataTab.KeyOf(c, catalog, db, table), Title = table,
        });
    }

    /// <summary>通用管理动作对话框（POST /connections/{cid}/actions：先预览再执行），字段按 DriverUi.ActionFields，没有时用 ActionField.Generic</summary>
    public static void RunAction(NodeContext ctx, string action)
    {
        if (ctx.Conn == null) return;
        List<ActionField>? fields = null;
        if (DriverUi.For(ctx.Conn)?.ActionFields is { } f)
        {
            try { fields = f(action, ctx.Node); }
            catch (Exception e) { Log.Error("动作字段出错：" + e.Message); }
        }
        fields ??= ActionField.Generic(action, ctx.Node);
        var d = new DriverActionDialog(ctx, action, fields);
        d.ShowModal();
        // 执行完成：关掉对话框后再显示只给这一次看的结果、刷新对象树
        if (!d.Done) return;
        if (d.PlanResult is { } r) ShowPlanResult(r);
        try { ctx.Refresh(); }
        catch (Exception e) { Log.Error("动作完成后刷新出错：" + e.Message); }
    }

    /// <summary>Plan 执行后的结果（新建 API Key 的密钥、reindex 任务 ID 等）：只显示这一次，可复制</summary>
    public static void ShowPlanResult(object? result)
    {
        if (result == null || result is JObj { Count: 0 } || result is JArr { Count: 0 } || result is string { Length: 0 }) return;
        new DriverPlanResultDialog(result).ShowModal();
    }
}
