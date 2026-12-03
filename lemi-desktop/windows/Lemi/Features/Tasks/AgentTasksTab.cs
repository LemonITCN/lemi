using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 定时任务标签（网页版 TasksView.vue，spec §16.8、§24.10）：每个「服务器 + 工作空间」一个。
/// 左边任务列表（状态圆点、计划描述、已暂停）；右边所选任务的标题、立即运行 / 停止 / 暂停 / 恢复 / 删除（空间管理员）、计划与下次 / 上次运行时间，
/// 「运行记录」（含完整对话）与「设置」（编辑器）两个视图；新建任务。编辑器有没保存的改动时标签显示圆点、换任务或关闭前确认。
/// </summary>
internal sealed class AgentTasksTab : TabPage
{
    public override string Kind => "agent-tasks";
    public override string Icon => "task";

    private List<JObj> tasks = new();
    private bool listLoaded;
    private string listError = "";
    /// <summary>"" 没有选、"new" 新建、否则任务 ID</summary>
    private string selected = "";
    private JObj? task;
    private string taskError = "";
    private bool taskLoading;
    private string view = "runs";
    private string pendingRun = "";
    private bool closed;
    private Region nav = null!, body = null!, head = null!;
    private AgentTaskEditor? editor;
    private ScrollViewer? editorScroll;
    private AgentTaskRuns? runsView;

    public static string KeyOf(string server, string ws) => $"agent-tasks:{server}:{ws}";

    private ServerInfo? Srv => AppState.Server(ServerId);
    private WorkspaceInfo? Ws => AppState.Workspace(ServerId, WorkspaceId);
    private bool CanEdit => Ws?.AtLeast("admin") ?? false;

    protected override FrameworkElement Build()
    {
        nav = new Region(BuildNav);
        nav.Width = 270;
        nav.BorderThickness = new Thickness(0, 0, 1, 0);
        nav.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        nav.SetResourceReference(Border.BackgroundProperty, TK.BgAlt);
        head = new Region(BuildHead);
        body = new Region(BuildBody);
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(nav);
        Grid.SetColumn(body, 1);
        g.Children.Add(body);
        g.SetResourceReference(Panel.BackgroundProperty, TK.Bg);
        Ui.Run(LoadList);
        if (selected.Length > 0 && selected != "new") Ui.Run(LoadTask);
        return g;
    }

    /// <summary>打开某个任务（可选：选中某次运行）</summary>
    public void Show(string taskId, string runId = "")
    {
        if (taskId.Length == 0) return;
        if (taskId != selected)
        {
            if (!Select(taskId)) return;
        }
        view = "runs";
        pendingRun = runId;
        if (HasView)
        {
            if (runId.Length > 0 && runsView != null)
            {
                runsView.Select(runId);
                pendingRun = "";
            }
            RefreshTaskView();
        }
    }

    // ================= 数据 =================

    private async Task LoadList()
    {
        if (Srv?.Connected != true)
        {
            listError = L.T("win.settings.serverOffline");
            listLoaded = true;
            if (!closed) nav.Refresh();
            return;
        }
        try
        {
            var r = await Core.Get(ServerId, $"/workspaces/{WorkspaceId}/agent-tasks");
            tasks = r.ArrOrEmpty("tasks").Objs().ToList();
            listError = "";
        }
        catch (Exception e) { listError = Errors.Text(e); }
        listLoaded = true;
        if (!closed) nav.Refresh();
    }

    private async Task LoadTask()
    {
        var id = selected;
        if (closed || id.Length == 0 || id == "new") return;
        taskLoading = task == null;
        if (taskLoading) body.Refresh();
        try
        {
            var r = await Core.Get(ServerId, "/agent-tasks/" + id);
            if (id != selected) return;
            task = r.Obj("task");
            taskError = "";
        }
        catch (Exception e)
        {
            if (id != selected) return;
            if (task == null) taskError = Errors.Text(e);
            else Toast.Error(e);
        }
        taskLoading = false;
        if (closed) return;
        if (task != null) runsView?.SetTask(task);
        RefreshEditorIfStale();
        RefreshTaskView();
    }

    /// <summary>任务在别处改过（暂停 / 恢复、另一台设备）而编辑器没有改动：按最新的任务重建编辑器</summary>
    private void RefreshEditorIfStale()
    {
        if (task == null || editor == null || editor.IsDirty || editor.TaskId != task.Str("id")) return;
        if (Math.Abs(editor.TaskUpdatedAt - task.Num("updated_at")) < 0.5) return;
        editor = null;
        editorScroll = null;
    }

    /// <summary>换选中的任务；编辑器有没保存的改动时先确认。返回 false 表示没换</summary>
    private bool Select(string id)
    {
        if (id == selected) return true;
        if (!ConfirmDiscard()) return false;
        DropViews();
        selected = id;
        task = null;
        taskError = "";
        view = "runs";
        pendingRun = "";
        Workbench.Current?.Persist();
        if (!HasView) return true;
        nav.Refresh();
        body.Refresh();
        if (id.Length > 0 && id != "new") Ui.Run(LoadTask);
        return true;
    }

    private bool ConfirmDiscard()
    {
        if (editor?.IsDirty != true) return true;
        return Dialogs.Confirm(L.T("reports.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true);
    }

    private void DropViews()
    {
        runsView?.Dispose();
        runsView = null;
        editor = null;
        editorScroll = null;
        mainHost.Child = null;
        taskView = null;
        Dirty = false;
    }

    // ================= 左边：任务列表 =================

    private UIElement BuildNav()
    {
        var header = K.Row(2,
            K.Margin(K.Semi(L.T("tasks.title"), 12, TK.Text2), 4, 0, 0, 0), K.Info(L.T("tasks.intro")), K.Spacer(),
            CanEdit ? K.IconButton("plus", L.T("tasks.new"), () => Select("new"), 15) : null,
            K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(LoadList), 15));
        header.Height = 34;
        header.Margin = new Thickness(8, 0, 6, 0);
        UIElement content;
        if (!listLoaded) content = K.Margin(K.Center(K.Spin(16)), 0, 18, 0, 0);
        else if (listError.Length > 0)
        {
            var col = K.Col(8, K.Error(listError), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(LoadList))));
            col.Margin = new Thickness(12);
            content = col;
        }
        else if (tasks.Count == 0) content = ReportsModule.Empty(L.T("tasks.noTasks"));
        else
        {
            var col = K.Col(0);
            foreach (var t in tasks)
            {
                var id = t.Str("id");
                var on = id == selected;
                var sub = AgentTaskSpec.Describe(t.Obj("schedule")) + (t.Bool("enabled", true) ? "" : " · " + L.T("tasks.paused"));
                var row = K.Row(10,
                    AgentTasksUi.Dot(t.Bool("running") ? "running" : t.Str("last_status")),
                    K.Grow(K.Col(1,
                        K.Text(t.Str("name"), 12.5, t.Bool("enabled", true) ? TK.Text : TK.Text3, on ? FontWeights.SemiBold : FontWeights.Normal),
                        K.Faint(sub, 11))));
                var b = ReportsModule.ListItem(row, on, () => Select(id));
                K.Tip(b, t.Str("name"));
                col.Children.Add(b);
            }
            content = col;
        }
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(header);
        var sv = ReportsModule.Scroll(content);
        Grid.SetRow(sv, 1);
        g.Children.Add(sv);
        return g;
    }

    // ================= 右边 =================

    /// <summary>选中任务时的视图：上面标题区（每次重排），下面的运行记录 / 编辑器常驻在 mainHost 里（不换父元素，里面的图表、结果表不会重画重取）</summary>
    private Grid? taskView;
    private readonly Border mainHost = new();

    private UIElement BuildBody()
    {
        if (closed) return new Border();
        if (selected == "new")
        {
            if (editor == null) NewEditor(null);
            var title = K.Text(L.T("tasks.new"), 18, TK.Text, FontWeights.SemiBold);
            title.Margin = new Thickness(0, 0, 0, 18);
            return EditorScroll(title);
        }
        if (selected.Length > 0 && task != null)
        {
            if (taskView == null)
            {
                taskView = new Grid();
                taskView.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
                taskView.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
                Region.Detach(head);
                taskView.Children.Add(head);
                Region.Detach(mainHost);
                Grid.SetRow(mainHost, 1);
                taskView.Children.Add(mainHost);
            }
            head.Refresh();
            UpdateMain();
            return taskView;
        }
        if (selected.Length > 0 && taskLoading) return K.Center(K.Spin(18));
        if (selected.Length > 0 && taskError.Length > 0)
        {
            var col = K.Col(10, K.Center(K.Icon("task", 28, TK.Text3)), K.Center(K.Error(taskError)), K.Center(K.Button(L.T("common.retry"), () => Ui.Run(LoadTask), "refresh")));
            col.VerticalAlignment = VerticalAlignment.Center;
            return col;
        }
        // 没有选任务
        var empty = K.Col(12,
            K.Center(K.Icon("task", 30, TK.Text3)),
            K.Center(K.Text(tasks.Count > 0 ? L.T("tasks.pick") : CanEdit ? L.T("tasks.emptyAdmin") : L.T("tasks.empty"), 12.5, TK.Text2, wrap: true)),
            CanEdit ? K.Center(K.Button(L.T("tasks.new"), () => Select("new"), "plus")) : null);
        empty.VerticalAlignment = VerticalAlignment.Center;
        empty.MaxWidth = 420;
        return empty;
    }

    /// <summary>按当前视图放运行记录或编辑器（已经是它就不动）</summary>
    private void UpdateMain()
    {
        if (closed || task == null) return;
        FrameworkElement main;
        if (view == "settings")
        {
            if (editor == null) NewEditor(task);
            main = EditorScroll(null);
        }
        else
        {
            if (runsView == null)
            {
                runsView = new AgentTaskRuns(ServerId, WorkspaceId, task, pendingRun) { Margin = new Thickness(32, 0, 24, 16) };
                runsView.Changed += () => Ui.Run(async () =>
                {
                    await LoadTask();
                    await LoadList();
                });
                pendingRun = "";
            }
            main = runsView;
        }
        if (ReferenceEquals(mainHost.Child, main)) return;
        Region.Detach(main);
        mainHost.Child = main;
    }

    /// <summary>任务数据变了：任务视图已经在显示时只重排标题区、按需换下面的内容；否则整块重排</summary>
    private void RefreshTaskView()
    {
        if (closed) return;
        if (taskView != null && task != null && ReferenceEquals(body.Child, taskView))
        {
            head.Refresh();
            UpdateMain();
        }
        else body.Refresh();
    }

    private void NewEditor(JObj? t)
    {
        editor = new AgentTaskEditor(ServerId, WorkspaceId, t, CanEdit);
        editor.DirtyChanged += () => Dirty = editor?.IsDirty == true;
        editor.Saved += saved => Ui.Run(() => OnSaved(saved));
        editorScroll = null;
    }

    /// <summary>编辑器放在可滚动区域里（最宽 760；同一个编辑器只建一次，切换视图不丢改动）</summary>
    private ScrollViewer EditorScroll(FrameworkElement? title)
    {
        if (editorScroll != null) return editorScroll;
        Region.Detach(editor);
        var col = K.Col(0, title, editor);
        col.Margin = new Thickness(32, title != null ? 24 : 4, 32, 40);
        // 靠左、最宽 760（同网页版 .inner 的 max-width）：第一列有最大宽度，多出来的给几乎不占比例的第二列
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star), MaxWidth = 760 + 64 });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(0.001, GridUnitType.Star) });
        g.Children.Add(col);
        editorScroll = ReportsModule.Scroll(g);
        if (selected == "new") editor?.FocusName();
        return editorScroll;
    }

    private UIElement BuildHead()
    {
        var t = task;
        if (t == null) return new Border();
        var running = t.Bool("running");
        var enabled = t.Bool("enabled", true);
        var name = K.Text(t.Str("name"), 18, TK.Text, FontWeights.SemiBold);
        name.MaxWidth = 520;
        var titleRow = K.Row(8,
            name,
            running ? AgentTasksUi.StatusBadge("running") : !enabled ? K.Badge(L.T("tasks.paused")) : null,
            K.Spacer(),
            CanEdit ? (running
                ? K.Button(L.T("tasks.stop"), () => Ui.Run(Stop), "stop")
                : K.Primary(L.T("tasks.runNow"), () => Ui.Run(RunNow), "play")) : null,
            CanEdit ? K.Button(enabled ? L.T("tasks.pause") : L.T("tasks.resume"), () => Ui.Run(ToggleEnabled), kind: BtnKind.Ghost) : null,
            CanEdit ? K.IconButton("trash", L.T("common.delete"), () => Ui.Run(Remove)) : null);
        var facts = K.Row(16,
            K.Row(5, K.Icon("clock", 13, TK.Text2), K.Text(AgentTaskSpec.Describe(t.Obj("schedule")), 12, TK.Text2)),
            enabled && t.Num("next_run_at") > 0 ? K.Text(L.T("tasks.nextRun", "t", ReportsModule.Date(t.Num("next_run_at"), true)), 12, TK.Text2) : null,
            t.Num("last_run_at") > 0 ? K.Text(L.T("tasks.lastRun", "t", Fmt.Relative(t.Num("last_run_at"))), 12, TK.Text2) : null);
        facts.Margin = new Thickness(0, 6, 0, 14);
        facts.HorizontalAlignment = HorizontalAlignment.Left;
        var seg = new Segmented(new[] { ("runs", L.T("tasks.runs")), ("settings", L.T("tasks.settings")) }, view);
        seg.Changed += v =>
        {
            view = v;
            Workbench.Current?.Persist();
            UpdateMain();
        };
        var col = K.Col(0, titleRow, facts, K.Left(seg));
        col.Margin = new Thickness(32, 22, 24, 16);
        return col;
    }

    // ================= 操作 =================

    // 下面的异步操作在 await 之后都先确认标签还开着、选中的还是同一个任务（用户可能已经换了任务或关了标签）

    private async Task OnSaved(JObj saved)
    {
        var wasNew = selected == "new";
        var id = saved.Str("id");
        await LoadList();
        if (closed) return;
        if (wasNew)
        {
            if (selected != "new") return;
            DropViews();
            selected = id;
            task = saved;
            view = "runs";
            Workbench.Current?.Persist();
            nav.Refresh();
            body.Refresh();
            Ui.Run(LoadTask);
            return;
        }
        if (selected != id) return;
        task = MergeTask(task, saved);
        // 编辑器里就是刚保存的内容：记下新的更新时间，免得之后被当成「别处改过」而重建
        if (editor?.TaskId == id) editor.Rebase(task.Num("updated_at"));
        runsView?.SetTask(task);
        head.Refresh();
    }

    private static JObj MergeTask(JObj? old, JObj update)
    {
        var t = old?.Clone() ?? new JObj();
        foreach (var kv in update) t[kv.Key] = Json.Clone(kv.Value);
        return t;
    }

    private async Task RunNow()
    {
        var id = task?.Str("id") ?? "";
        if (id.Length == 0) return;
        try
        {
            var r = await Core.Post(ServerId, $"/agent-tasks/{id}/run");
            if (closed) return;
            Ui.Run(LoadList);
            if (selected != id || task == null) return;
            task["running"] = true;
            view = "runs";
            var runId = r.Str("run_id");
            if (runsView == null)
            {
                // 运行记录视图还没建：建的时候直接选中这次运行
                pendingRun = runId;
                RefreshTaskView();
                return;
            }
            var rv = runsView;
            rv.SetTask(task);
            RefreshTaskView();
            await rv.Load();
            if (closed || selected != id || !ReferenceEquals(rv, runsView)) return;
            if (runId.Length > 0) rv.Select(runId);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private async Task Stop()
    {
        var id = task?.Str("id") ?? "";
        if (id.Length == 0) return;
        try
        {
            await Core.Post(ServerId, $"/agent-tasks/{id}/stop");
            Toast.Info(L.T("tasks.stopping"));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>暂停 / 恢复：带着任务的全部字段改 enabled（同网页版 toggleEnabled）</summary>
    private async Task ToggleEnabled()
    {
        var t = task;
        if (t == null) return;
        var id = t.Str("id");
        try
        {
            var r = await Core.Put(ServerId, "/agent-tasks/" + id, Json.O(
                "name", t.Str("name"), "prompt", t.Str("prompt"), "schedule", t["schedule"], "model", t.Str("model"), "effort", t.Str("effort"),
                "connections", t["connections"], "channels", t["channels"], "notify_on", t.Str("notify_on"), "enabled", !t.Bool("enabled", true), "owner_id", t.Str("owner_id")));
            if (closed) return;
            Ui.Run(LoadList);
            if (selected != id) return;
            task = MergeTask(task ?? t, r.ObjOrEmpty("task"));
            // 编辑器有没保存的改动时只同步开关（连同它的比较基准），免得之后保存又把暂停 / 恢复改回去
            if (editor != null && editor.TaskId == id && editor.IsDirty) editor.SyncEnabled(task.Bool("enabled", true));
            RefreshEditorIfStale();
            runsView?.SetTask(task);
            RefreshTaskView();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private async Task Remove()
    {
        var t = task;
        if (t == null) return;
        var id = t.Str("id");
        if (!Dialogs.Confirm(L.T("tasks.deleteTitle"), L.T("tasks.deleteConfirm", "name", t.Str("name")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(ServerId, "/agent-tasks/" + id);
            if (closed) return;
            if (selected == id)
            {
                DropViews();
                selected = "";
                task = null;
                Workbench.Current?.Persist();
            }
            await LoadList();
            if (!closed && selected.Length == 0) body.Refresh();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 标签 =================

    public override void OnActivated()
    {
        if (!HasView) return;
        Ui.Run(LoadList);
        if (selected.Length > 0 && selected != "new" && editor?.IsDirty != true) Ui.Run(LoadTask);
    }

    public override bool ConfirmClose() => ConfirmDiscard();

    public override string? Pending => editor?.IsDirty == true ? L.T("win.tasks.unsaved") : null;

    public override void OnClosed()
    {
        closed = true;
        runsView?.Dispose();
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["task"] = selected == "new" ? "" : selected;
        o["view"] = view;
        return o;
    }

    public override void Restore(JObj o)
    {
        selected = o.Str("task");
        view = o.Str("view", "runs") == "settings" ? "settings" : "runs";
        if (Key.Length == 0) Key = KeyOf(ServerId, WorkspaceId);
    }
}
