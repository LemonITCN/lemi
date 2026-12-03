using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 定时任务编辑（网页版 TaskEditor.vue，spec §16.8、§24.10）：名称、提示词、计划（每天 / 每周 / 每月 / 每小时 / Cron / 仅手动，时区）、
/// 模型与思考档位、连接档位（只能选不高于运行身份上限的档位，至少一个连接只读或更高）、通知时机与通知渠道、是否按计划运行。
/// 修改要空间管理员；其他人只读。有没保存的改动时 IsDirty 为 true（标签据此显示圆点、关闭前确认）。
/// </summary>
internal sealed class AgentTaskEditor : Border
{
    private static readonly string[] LevelOrder = { "hidden", "read", "write_auto", "full" };

    private readonly string server, ws;
    private readonly JObj? task;
    private readonly bool canEdit;
    public event Action<JObj>? Saved;
    public event Action? DirtyChanged;

    private readonly Field name, minute, time, cron;
    private readonly TasksTextArea prompt;
    private AgentTaskSpec spec;
    private string model = "", effort = "", notifyOn = "always";
    private readonly Dictionary<string, string> levels = new();
    private List<string> channels;
    private bool enabled = true;
    private List<JObj> choices = new(), models = new();
    private string defaultModel = "", loadError = "";
    private bool loaded, busy, dirty;
    private string initial = "";
    private readonly Region scheduleFields, modelRow, conns, foot;
    private readonly TextBlock preview = K.Text("", 12, TK.Text2, wrap: true);
    private readonly NotifyChannelPicker picker;

    public bool IsDirty => dirty;
    public string TaskId => task?.Str("id") ?? "";
    /// <summary>编辑器建立时任务的更新时间（任务在别处改过时外面据此重建编辑器）</summary>
    public double TaskUpdatedAt { get; private set; }

    public AgentTaskEditor(string server, string ws, JObj? task, bool canEdit)
    {
        this.server = server;
        this.ws = ws;
        this.task = task;
        this.canEdit = canEdit;
        TaskUpdatedAt = task?.Num("updated_at") ?? 0;
        spec = task == null ? AgentTaskSpec.Default() : AgentTaskSpec.From(task.Obj("schedule"));
        name = new Field(task?.Str("name") ?? "", L.T("tasks.namePh"));
        prompt = new TasksTextArea(task?.Str("prompt") ?? "", L.T("tasks.promptPh")) { Height = 160 };
        minute = new Field(spec.Minute.ToString(), "0") { Width = 80 };
        time = new Field(spec.Time, "09:00", mono: true) { Width = 90 };
        cron = new Field(spec.Cron, "0 9 * * 1-5", mono: true) { Width = 220 };
        model = task?.Str("model") ?? "";
        effort = task?.Str("effort") ?? "";
        notifyOn = task?.Str("notify_on", "always") ?? "always";
        enabled = task?.Bool("enabled", true) ?? true;
        channels = task?.Strs("channels") ?? new List<string>();
        picker = new NotifyChannelPicker(NotifyChannels.For(server, ws), channels);
        picker.Changed += () =>
        {
            channels = picker.Value;
            Touch();
        };
        name.Changed += _ => Touch();
        prompt.Changed += _ => Touch();
        minute.Changed += v =>
        {
            spec.Minute = int.TryParse(v.Trim(), out var n) ? Math.Max(0, Math.Min(59, n)) : 0;
            Touch();
        };
        time.Changed += v =>
        {
            spec.Time = v;
            Touch();
        };
        cron.Changed += v =>
        {
            spec.Cron = v;
            Touch();
        };
        scheduleFields = new Region(BuildScheduleFields);
        modelRow = new Region(BuildModel);
        conns = new Region(BuildConns);
        foot = new Region(BuildFoot);

        var kinds = new Segmented(AgentTaskSpec.Kinds.Select(k => (k, L.T("tasks.kind." + k))), spec.Kind);
        kinds.Changed += v =>
        {
            spec.Kind = v;
            scheduleFields.Refresh();
            Touch();
        };
        var notifyBox = K.Combo(new[] { ("always", L.T("tasks.notifyAlways")), ("failure", L.T("tasks.notifyFailure")), ("never", L.T("tasks.notifyNever")) }, notifyOn, v =>
        {
            notifyOn = v;
            Touch();
        }, 180);
        var basics = K.Col(6,
            K.Text(L.T("tasks.name"), 12, TK.Text2), K.Left(K.Width(name, 460)), K.Gap(4),
            K.Row(4, K.Text(L.T("tasks.prompt"), 12, TK.Text2), K.Info(L.T("tasks.promptHint"))), prompt);
        basics.Margin = new Thickness(0, 0, 0, 22);
        var form = K.Col(0,
            basics,
            K.Section(L.T("tasks.schedule"), K.Left(kinds), scheduleFields, K.Left(K.Box(preview, TK.BgAlt, 5, null, new Thickness(10, 5, 10, 5)))),
            K.Section(L.T("tasks.model"), modelRow),
            SectionWithInfo(L.T("tasks.connections"), L.T("tasks.connectionsHint"), conns),
            K.Section(L.T("tasks.notify"),
                K.FormRow(L.T("tasks.notifyOn"), K.Left(notifyBox), labelWidth: 120),
                K.FormRow(L.T("notify.channels"), K.Left(K.Width(picker, 420)), L.T("win.tasks.channelsHelp"), 120)));
        form.IsEnabled = canEdit;
        var root = K.Col(0, form, K.HLine(), foot);
        Child = root;
        UpdatePreview();
        Ui.Run(LoadChoices);
    }

    private static FrameworkElement SectionWithInfo(string title, string info, UIElement content)
    {
        var col = K.Col(8, K.Row(4, K.Semi(title, 13), K.Info(info)), content);
        col.Margin = new Thickness(0, 0, 0, 22);
        return col;
    }

    /// <summary>可选连接与上限（/me/mcp/choices）、空间可用模型（/ai/models）</summary>
    private async Task LoadChoices()
    {
        try
        {
            var tc = Core.Get(server, "/me/mcp/choices", Json.O("workspace", ws));
            var tm = Core.Get(server, $"/workspaces/{ws}/ai/models");
            await Task.WhenAll(tc, tm);
            choices = tc.Result.ArrOrEmpty("connections").Objs().ToList();
            models = tm.Result.ArrOrEmpty("models").Objs().ToList();
            defaultModel = tm.Result.Str("default");
            loadError = "";
        }
        catch (Exception e) { loadError = Errors.Text(e); }
        levels.Clear();
        foreach (var c in choices)
        {
            var id = c.Str("id");
            levels[id] = task == null ? (c.Str("max_level") == "hidden" ? "hidden" : "read") : task.ObjOrEmpty("connections").Str(id, "hidden");
        }
        loaded = true;
        modelRow.Refresh();
        conns.Refresh();
        initial = Sig();
        Touch();
    }

    // ================= 计划 =================

    private UIElement BuildScheduleFields()
    {
        var col = K.Col(0);
        switch (spec.Kind)
        {
            case "hourly":
                col.Children.Add(K.FormRow(L.T("tasks.minute"), K.Left(minute), labelWidth: 120));
                break;
            case "monthly":
            {
                var days = K.Combo(Enumerable.Range(1, 31).Select(d => (d.ToString(), L.T("tasks.dayN", "n", d))), spec.Day.ToString(), v =>
                {
                    spec.Day = int.TryParse(v, out var n) ? n : 1;
                    Touch();
                }, 100);
                col.Children.Add(K.FormRow(L.T("tasks.day"), K.Left(days), L.T("tasks.dayHint"), 120));
                break;
            }
            case "weekly":
            {
                var row = K.Row(4);
                foreach (var d in new[] { 1, 2, 3, 4, 5, 6, 0 })
                {
                    var day = d;
                    var on = spec.Weekdays.Contains(day);
                    var b = new Btn
                    {
                        MinWidth = 44, Height = 26, CornerRadius = new CornerRadius(5), BorderThickness = new Thickness(1), Padding = new Thickness(8, 0, 8, 0),
                        NormalKey = on ? TK.AccentSoft : TK.Input, HoverKey = on ? TK.AccentSoft : TK.Hover, BorderKey = on ? TK.Accent : TK.BorderStrong,
                        Child = K.Center(K.Text(AgentTaskSpec.Weekday(day), 12, on ? TK.Accent : TK.Text2, on ? FontWeights.SemiBold : FontWeights.Normal)),
                    };
                    b.UpdateLook();
                    b.Click += () =>
                    {
                        if (!spec.Weekdays.Remove(day)) spec.Weekdays.Add(day);
                        scheduleFields.Refresh();
                        Touch();
                    };
                    row.Children.Add(b);
                }
                col.Children.Add(K.FormRow(L.T("tasks.weekdays"), K.Left(row), labelWidth: 120));
                break;
            }
            case "cron":
                col.Children.Add(K.FormRow(L.T("tasks.cron"), K.Left(cron), L.T("tasks.cronHint"), 120));
                break;
        }
        if (spec.Kind is "daily" or "weekly" or "monthly") col.Children.Add(K.FormRow(L.T("tasks.time"), K.Left(time), L.T("win.tasks.timeHelp"), 120));
        if (spec.Kind != "manual")
        {
            var zones = new List<(string, string)> { ("", L.T("tasks.serverTz")) };
            zones.AddRange(AgentTaskZones.Common.Select(z => (z, z)));
            var tz = K.Combo(zones, spec.Timezone, v =>
            {
                spec.Timezone = v;
                Touch();
            }, 240);
            col.Children.Add(K.FormRow(L.T("tasks.timezone"), K.Left(tz), labelWidth: 120));
        }
        return col;
    }

    private void UpdatePreview() => preview.Text = AgentTaskSpec.Describe(spec.Clean());

    // ================= 模型 =================

    private List<string> Efforts => (models.FirstOrDefault(m => m.Str("ref") == (model.Length > 0 ? model : defaultModel))?.Strs("efforts") ?? new List<string>())
        .Where(e => e.Length > 0 && e != "default").ToList();

    private static string EffortName(string e) => L.Has("agent.effort." + e) ? L.T("agent.effort." + e) : e;

    private UIElement BuildModel()
    {
        var box = new ComboBox { MinWidth = 260 };
        void Item(string value, string label, bool header = false)
        {
            var it = new ComboBoxItem { Content = label, Tag = header ? null : value, IsEnabled = !header };
            if (header)
            {
                it.FontWeight = FontWeights.SemiBold;
                it.FontSize = 11;
            }
            box.Items.Add(it);
            if (!header && value == model) box.SelectedItem = it;
        }
        Item("", L.T("tasks.wsDefault"));
        foreach (var g in models.GroupBy(m => m.Str("provider_name")))
        {
            Item("", g.Key, true);
            foreach (var m in g) Item(m.Str("ref"), "    " + m.Str("name", m.Str("id")));
        }
        if (box.SelectedItem == null && model.Length > 0) Item(model, model);
        box.SelectionChanged += (_, _) =>
        {
            if ((box.SelectedItem as ComboBoxItem)?.Tag is not string v) return;
            model = v;
            if (effort.Length > 0 && !Efforts.Contains(effort)) effort = "";
            Ui.Post(modelRow.Refresh);
            Touch();
        };
        var list = Efforts;
        var effortBox = K.Combo(new[] { ("", L.T("agent.effort.default")) }.Concat(list.Select(e => (e, EffortName(e)))), effort, v =>
        {
            effort = v;
            Touch();
        }, 180);
        effortBox.IsEnabled = list.Count > 0;
        return K.Col(0,
            K.FormRow(L.T("agent.model"), K.Left(box), labelWidth: 120),
            K.FormRow(L.T("agent.effort.label"), K.Left(effortBox), labelWidth: 120),
            loadError.Length > 0 ? K.Error(loadError) : null);
    }

    // ================= 连接档位 =================

    private static IEnumerable<string> LevelsUpTo(string max)
    {
        var i = Array.IndexOf(LevelOrder, max);
        return LevelOrder.Take(i + 1);
    }

    private int Granted => levels.Values.Count(l => l.Length > 0 && l != "hidden");

    private UIElement BuildConns()
    {
        if (!loaded) return K.Left(K.Spin(14));
        var list = K.Col(0);
        foreach (var c in choices)
        {
            var id = c.Str("id");
            var opts = LevelsUpTo(c.Str("max_level")).Select(v => (v, L.T("agent.level." + v))).ToList();
            var cur = levels.TryGetValue(id, out var l) ? l : "hidden";
            var box = K.Combo(opts, cur, v =>
            {
                levels[id] = v;
                foot.Refresh();
                conns.Invalidate();
                Touch();
            }, 170);
            var row = K.Row(8,
                K.Icon(c.Str("driver"), 14),
                K.Text(c.Str("name"), 12.5, TK.Text),
                c.Str("env") == "prod" ? K.Badge(L.T("agent.prodTag"), TK.Danger, TK.DangerSoft) : null,
                K.Spacer(),
                box);
            row.Margin = new Thickness(10, 5, 8, 5);
            if (list.Children.Count > 0) list.Children.Add(K.HLine());
            list.Children.Add(row);
        }
        if (choices.Count == 0) list.Children.Add(K.Margin(K.Faint(L.T("agent.noVisibleConns"), 12), 12, 10, 12, 10));
        var sv = K.Scroll(list);
        sv.MaxHeight = 260;
        var frame = K.Box(sv, TK.Bg, 6, TK.Border);
        return K.Col(6, frame, Granted == 0 ? K.Text(L.T("tasks.needConn"), 12, TK.Warning, wrap: true) : null);
    }

    // ================= 底部：按计划运行、保存 =================

    private UIElement BuildFoot()
    {
        var toggle = new ToggleSwitch(enabled);
        toggle.Changed += v =>
        {
            enabled = v;
            Touch();
        };
        toggle.IsEnabled = canEdit;
        var valid = name.Text.Trim().Length > 0 && prompt.Text.Trim().Length > 0 && Granted > 0 && loaded;
        Btn? save = null;
        if (canEdit)
        {
            var label = task != null ? L.T("common.save") : L.T("tasks.create");
            save = K.Primary(label, () => Ui.Run(Save), null, valid && !busy);
            if (busy) save.Child = K.Row(6, K.Spin(12), K.Label(label, 12, FontWeights.SemiBold));
        }
        var row = K.Row(8, toggle, K.Text(L.T("tasks.enabled"), 12.5, TK.Text), K.Spacer(), save);
        row.Margin = new Thickness(0, 14, 0, 4);
        return row;
    }

    // ================= 保存 =================

    private JObj Body() => Json.O(
        "name", name.Text, "prompt", prompt.Text, "schedule", spec.Clean(), "model", model, "effort", effort,
        "connections", Json.O(levels.Where(kv => kv.Value.Length > 0 && kv.Value != "hidden").SelectMany(kv => new object?[] { kv.Key, kv.Value }).ToArray()),
        "channels", Json.A(channels), "notify_on", notifyOn, "enabled", enabled);

    private string Sig() => Json.Stringify(Body());

    /// <summary>表单有变化：更新计划描述、保存按钮与「有改动」状态</summary>
    private void Touch()
    {
        UpdatePreview();
        Ui.Coalesce(foot, foot.Refresh);
        if (!loaded) return;
        var d = canEdit && Sig() != initial;
        if (d == dirty) return;
        dirty = d;
        DirtyChanged?.Invoke();
    }

    private async Task Save()
    {
        if (busy || !canEdit) return;
        busy = true;
        foot.Refresh();
        try
        {
            var body = Body();
            var r = task != null ? await Core.Put(server, "/agent-tasks/" + task.Str("id"), body) : await Core.Post(server, $"/workspaces/{ws}/agent-tasks", body);
            initial = Json.Stringify(body);
            dirty = false;
            DirtyChanged?.Invoke();
            Toast.Success(L.T("common.saved"));
            Saved?.Invoke(r.Obj("task") ?? r);
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            busy = false;
            foot.Refresh();
        }
    }

    public void FocusName() => Ui.Post(name.FocusInput, System.Windows.Threading.DispatcherPriority.Input);

    /// <summary>刚保存过：记下任务新的更新时间</summary>
    public void Rebase(double updatedAt) => TaskUpdatedAt = updatedAt;

    /// <summary>
    /// 标题栏暂停 / 恢复以后同步「按计划运行」（编辑器有没保存的改动时用）：比较基准里的 enabled 一起改，
    /// 之后保存带上的是新的状态，「有改动」也只看用户自己的修改
    /// </summary>
    public void SyncEnabled(bool v)
    {
        enabled = v;
        if (initial.Length > 0 && Json.TryParse(initial, out var o) && o is JObj j)
        {
            j["enabled"] = v;
            initial = Json.Stringify(j);
        }
        foot.Refresh();
        Touch();
    }
}

/// <summary>多行输入框（自动换行、纵向滚动），没有内容时显示可换行的占位说明</summary>
internal sealed class TasksTextArea : Grid
{
    public readonly TextBox Box;
    private readonly TextBlock placeholder;
    public event Action<string>? Changed;

    public TasksTextArea(string text, string placeholderText)
    {
        Box = new TextBox
        {
            Text = text, AcceptsReturn = true, AcceptsTab = false, TextWrapping = TextWrapping.Wrap, FontSize = 12.5,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalContentAlignment = VerticalAlignment.Top, Padding = new Thickness(6, 5, 6, 5),
        };
        placeholder = K.Text(placeholderText, 12.5, TK.Text3, wrap: true);
        placeholder.IsHitTestVisible = false;
        placeholder.VerticalAlignment = VerticalAlignment.Top;
        placeholder.Margin = new Thickness(10, 6, 10, 0);
        Box.TextChanged += (_, _) =>
        {
            placeholder.Visibility = Box.Text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
            Changed?.Invoke(Box.Text);
        };
        placeholder.Visibility = text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
        Children.Add(Box);
        Children.Add(placeholder);
    }

    public string Text
    {
        get => Box.Text;
        set => Box.Text = value;
    }
}
