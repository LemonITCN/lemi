using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>个人 AI 设置（网页版 agent/settings/PersonalPage）：给智能体的个人指令，每次新对话开始时放进系统提示，最多 8000 字</summary>
internal sealed class AdminPersonalAiPage : AdminPage
{
    private const int MaxLength = 8000;
    private string text = "";
    private readonly AdminNotice saveNotice = new();

    public AdminPersonalAiPage(SettingsWindow w) : base(w) { }

    protected override async Task Load() => text = (await Core.Get(S.Id, "/me/ai")).Str("instructions");

    protected override UIElement Build()
    {
        var box = new Field(text, L.T("agent.me.placeholder"), multiline: true);
        box.Box.MaxLength = MaxLength;
        var count = K.Faint(Count(text), 12);
        box.Changed += v => count.Text = Count(v);
        Btn? save = null;
        save = K.Primary(L.T("common.save"), () => Ui.Run(() => AdminUi.Busy(save!, async () =>
        {
            saveNotice.Clear();
            try
            {
                var r = await Core.Put(S.Id, "/me/ai", Json.O("instructions", box.Text));
                text = r.Str("instructions", box.Text);
                saveNotice.Success(L.T("common.saved"));
            }
            catch (Exception e) { saveNotice.Error(e); }
        })));
        return AdminUi.Section(L.T("agent.me.instructions"), L.T("agent.me.instructionsDesc"),
            K.Height(box, 180),
            K.Row(10, count, K.Grow(saveNotice), save));
    }

    private static string Count(string s) => s.Length + " / " + MaxLength;
}

/// <summary>
/// 空间 AI 设置（网页版 agent/settings/WorkspacePage）：这个空间可用的模型（默认全部可用，勾选后只能用选中的）、空间默认模型、
/// 空间约定（放进这个空间每次对话的系统提示，最多 8000 字）。查看者及以上都能看，空间管理员才能改。
/// </summary>
internal sealed class AdminWorkspaceAiPage : AdminPage
{
    private const int MaxLength = 8000;
    private readonly WorkspaceInfo? ws;
    /// <summary>全部可用模型（不按空间的启用列表过滤）</summary>
    private List<JObj> all = new();
    private List<string> enabled = new();
    private bool restrict;
    private string def = "", instructions = "";
    private readonly Region modelsView;
    private readonly AdminNotice saveNotice = new();

    public AdminWorkspaceAiPage(SettingsWindow w) : base(w)
    {
        ws = w.CurrentWs;
        modelsView = new Region(ModelList, immediate: false);
    }

    private bool CanEdit => ws?.AtLeast("admin") ?? false;

    protected override async Task Load()
    {
        if (ws == null) return;
        var ts = Core.Get(S.Id, $"/workspaces/{ws.Id}/ai/settings");
        var tm = Core.Get(S.Id, $"/workspaces/{ws.Id}/ai/models", Json.O("all", "1"));
        await Task.WhenAll(ts, tm);
        Apply(ts.Result);
        all = tm.Result.ArrOrEmpty("models").Objs().ToList();
    }

    private void Apply(JObj s)
    {
        enabled = s.Strs("models");
        restrict = enabled.Count > 0;
        def = s.Str("default_model");
        instructions = s.Str("instructions");
    }

    protected override UIElement Build()
    {
        if (ws == null) return K.Faint(L.T("win.shell.noWorkspace"), 12);
        var edit = CanEdit;
        modelsView.Refresh();
        var restrictBox = K.Check(L.T("agent.ws.restrict"), restrict, v =>
        {
            restrict = v;
            modelsView.Refresh();
        });
        restrictBox.IsEnabled = edit;
        var defaults = new List<(string, string)> { ("", L.T("agent.ws.followInstance")) };
        defaults.AddRange(all.Select(m => (m.Str("ref"), m.Str("provider_name") + " · " + m.Str("name"))));
        var defBox = K.Combo(defaults, def, v => def = v, 420);
        defBox.IsEnabled = edit;
        var text = new Field(instructions, L.T("agent.ws.placeholder"), multiline: true);
        text.Box.MaxLength = MaxLength;
        text.Box.IsEnabled = edit;
        text.Changed += v => instructions = v;
        Btn? save = null;
        save = K.Primary(L.T("common.save"), () => Ui.Run(() => AdminUi.Busy(save!, Save)));
        return K.Col(0,
            AdminUi.Section(L.T("agent.ws.models"), L.T("agent.ws.modelsHint"), restrictBox, modelsView),
            AdminUi.Section(L.T("agent.ws.default"), null, K.Left(defBox)),
            AdminUi.Section(L.T("agent.ws.instructions"), L.T("agent.ws.instructionsDesc"), K.Height(text, 180)),
            edit ? K.Row(10, save, K.Grow(saveNotice)) : null);
    }

    /// <summary>勾选可用的模型（只在「只允许使用选中的模型」打开时显示）</summary>
    private UIElement? ModelList()
    {
        if (!restrict) return null;
        if (all.Count == 0) return K.Box(K.Margin(K.Faint(L.T("agent.noModels"), 12), 12, 14, 12, 14), TK.Bg, 6, TK.Border);
        var col = K.Col(0);
        foreach (var m in all)
        {
            var r = m.Str("ref");
            var cb = new CheckBox { Content = K.Text(m.Str("name"), 12.5), IsChecked = enabled.Contains(r), IsEnabled = CanEdit, VerticalAlignment = VerticalAlignment.Center };
            cb.Checked += (_, _) => { if (!enabled.Contains(r)) enabled.Add(r); };
            cb.Unchecked += (_, _) => enabled.Remove(r);
            col.Children.Add(K.Margin(K.Row(8, K.Grow(cb), K.Faint(m.Str("provider_name"), 11.5)), 10, 4, 12, 4));
        }
        return K.Box(AdminUi.InnerScroll(col, 320), TK.Bg, 6, TK.Border, new Thickness(0, 4, 0, 4));
    }

    private async Task Save()
    {
        if (ws == null) return;
        saveNotice.Clear();
        try
        {
            var r = await Core.Put(S.Id, $"/workspaces/{ws.Id}/ai/settings",
                Json.O("models", Json.A(restrict ? enabled : new List<string>()), "default_model", def, "instructions", instructions));
            Apply(r);
            saveNotice.Success(L.T("common.saved"));
        }
        catch (Exception e) { saveNotice.Error(e); }
    }
}
