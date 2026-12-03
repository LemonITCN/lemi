namespace Lemi;

/// <summary>
/// 定时智能体任务（网页版 modules/agent-tasks，spec §16.8、§24.10）：活动栏「定时任务」（order 30）打开定时任务标签
/// （每个「服务器 + 工作空间」一个，当前上下文取 Modules.Context）；计划编辑、立即运行 / 停止 / 暂停、运行记录与每次运行的完整对话。
/// </summary>
internal static class TasksModule
{
    public static void Register()
    {
        Modules.AddRail(new Modules.RailItem("agent-tasks", "task", "tasks.title", 30, Open: w => Open(w)));
        Workbench.Factories["agent-tasks"] = () => new AgentTasksTab();
    }

    /// <summary>打开当前上下文（当前标签 → 对象树选择 → 本机第一个空间）的定时任务标签</summary>
    public static void Open(MainWindow w)
    {
        var (s, ws) = Modules.Context(w);
        if (s == null || ws == null)
        {
            Toast.Info(L.T("win.shell.noWorkspace"));
            return;
        }
        OpenFor(s, ws);
    }

    /// <summary>打开某个空间的定时任务标签；给了任务 ID 时选中它（再给运行 ID 时选中那次运行，同网页版通知里的链接）</summary>
    public static AgentTasksTab? OpenFor(ServerInfo s, WorkspaceInfo ws, string taskId = "", string runId = "")
    {
        var wb = MainWindow.Instance?.Workbench ?? Workbench.Current;
        if (wb == null) return null;
        var t = new AgentTasksTab
        {
            ServerId = s.Id, WorkspaceId = ws.Id, Key = AgentTasksTab.KeyOf(s.Id, ws.Id),
            Title = L.T("tasks.title") + " · " + (s.IsLocal ? ws.Name : s.DisplayLabel + " / " + ws.Name),
        };
        var opened = wb.Open(t);
        if (taskId.Length > 0) opened.Show(taskId, runId);
        return opened;
    }
}
