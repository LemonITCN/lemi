using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建 / 编辑通知渠道（网页版 notify/ChannelEditor.vue）：先选类型（邮件、Webhook、钉钉、企业微信、飞书），再填名称、按类型渲染的配置、
/// 订阅的事件（不勾选 = 全部事件）；可以先用表单内容测试发送再保存（编辑时没填的密钥沿用已保存的）。
/// </summary>
internal sealed class NotifyChannelEditor : Dialog
{
    private readonly NotifyChannels store;
    private readonly JObj? channel;
    private string kind;
    private readonly Field name;
    private bool enabled;
    private JObj config;
    private readonly List<string> clear = new();
    private readonly List<string> events;
    private bool busy, testing, saved;
    private string testText = "";
    private bool testOk;
    private NotifyFieldsForm? form;
    private string formKind = "";
    private readonly Region body, eventsView, testView;

    private NotifyChannelEditor(NotifyChannels store, JObj? channel) : base(channel != null ? L.T("notify.edit") : L.T("notify.new"), 660)
    {
        this.store = store;
        this.channel = channel;
        kind = channel?.Str("kind") ?? "";
        name = new Field(channel?.Str("name") ?? "");
        name.Changed += _ => BuildFooter();
        enabled = channel?.Bool("enabled", true) ?? true;
        config = channel?.ObjOrEmpty("config").Clone() ?? new JObj();
        events = channel?.Strs("events") ?? new List<string>();
        eventsView = new Region(BuildEvents);
        testView = new Region(BuildTest);
        body = new Region(BuildBody);
        var sv = ReportsModule.Scroll(body);
        sv.MaxHeight = Math.Max(320, SystemParameters.WorkArea.Height * 0.68 / Math.Max(0.5, Theme.Zoom));
        SetBody(sv);
        BuildFooter();
    }

    /// <summary>打开编辑器（channel 为 null 时新建）；保存过返回 true</summary>
    public static bool Open(NotifyChannels store, JObj? channel, DependencyObject? anchor)
    {
        var d = new NotifyChannelEditor(store, channel);
        ReportsModule.OwnTo(d, anchor);
        d.ShowModal();
        return d.saved;
    }

    private JObj? Info => store.Kind(kind);

    private UIElement BuildBody()
    {
        if (store.Kinds.Count == 0)
        {
            // 渠道类型还没取到（设置页刚打开就点了新建）：取到后再排
            if (store.Error.Length > 0) return K.Col(6, K.Error(store.Error), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(ReloadKinds))));
            Ui.Run(ReloadKinds);
            return K.Left(K.Spin(16));
        }
        if (kind.Length == 0)
        {
            var wrap = new WrapPanel();
            foreach (var k in store.Kinds)
            {
                var id = k.Str("id");
                var tile = new Btn
                {
                    Width = 140, Height = 84, Margin = new Thickness(0, 0, 8, 8), CornerRadius = new CornerRadius(8), BorderThickness = new Thickness(1),
                    NormalKey = TK.Bg, HoverKey = TK.AccentSoft, BorderKey = TK.BorderStrong, HoverBorderKey = TK.Accent,
                    Child = K.Center(K.Col(8, K.Center(K.Icon(NotifyChannels.IconOf(id), 20, TK.Text2)), K.Center(K.Text(NotifyChannels.NameOf(k), 12.5, TK.Text)))),
                };
                tile.UpdateLook();
                tile.Click += () => ChooseKind(id);
                AutomationProperties2.SetName(tile, NotifyChannels.NameOf(k));
                wrap.Children.Add(tile);
            }
            return K.Col(10, K.Text(L.T("notify.chooseKind"), 12.5, TK.Text2), wrap);
        }
        var info = Info;
        var toggle = new ToggleSwitch(enabled);
        toggle.Changed += v => enabled = v;
        AutomationProperties2.SetName(toggle, L.T("common.enabled"));
        var head = K.Row(6,
            K.Badge(NotifyChannels.NameOf(info).Length > 0 ? NotifyChannels.NameOf(info) : kind, TK.Text, TK.Hover, 11.5),
            info?.Str("help") is { Length: > 0 } help ? K.Info(L.IsZh ? help : info.Str("help_en", help)) : null,
            K.Spacer(),
            K.Text(L.T("common.enabled"), 12, TK.Text2),
            toggle);
        if (form == null || formKind != kind)
        {
            form = new NotifyFieldsForm(info?.ArrOrEmpty("fields") ?? new JArr(), config, clear, channel?.Strs("secrets_set"));
            formKind = kind;
        }
        Region.Detach(form);
        return K.Col(12,
            head,
            K.FormRow(L.T("common.name"), name, null, form.LabelWidth),
            form,
            eventsView,
            testView);
    }

    private UIElement BuildEvents()
    {
        var wrap = new WrapPanel();
        foreach (var e in store.Events.Where(x => x.Str("id") != "test"))
        {
            var id = e.Str("id");
            var on = events.Contains(id);
            var chip = new Btn
            {
                Height = 26, Padding = new Thickness(10, 0, 10, 0), Margin = new Thickness(0, 0, 6, 6), CornerRadius = new CornerRadius(13), BorderThickness = new Thickness(1),
                NormalKey = on ? TK.AccentSoft : TK.Bg, HoverKey = on ? TK.AccentSoft : TK.Hover, BorderKey = on ? TK.Accent : TK.BorderStrong,
                Child = K.Row(5, K.Icon(on ? "check" : "plus", 11, on ? TK.Accent : TK.Text3), K.Text(NotifyChannels.NameOf(e), 12, on ? TK.Accent : TK.Text)),
            };
            chip.UpdateLook();
            chip.Click += () =>
            {
                if (!events.Remove(id)) events.Add(id);
                eventsView.Refresh();
            };
            AutomationProperties2.SetName(chip, NotifyChannels.NameOf(e));
            wrap.Children.Add(chip);
        }
        return K.Col(6,
            K.Row(4, K.Text(L.T("notify.events"), 12, TK.Text2), K.Info(L.T("notify.eventsHelp"))),
            wrap,
            events.Count == 0 ? K.Faint(L.T("notify.eventsAll"), 11.5) : null);
    }

    private UIElement BuildTest()
    {
        if (testText.Length == 0) return new Border();
        var row = K.Row(6, K.Top(K.Icon(testOk ? "success" : "error", 14, testOk ? TK.Success : TK.Danger)), K.Grow(K.Selectable(testText, 12, testOk ? TK.Success : TK.Danger)));
        return K.Box(row, testOk ? TK.Hover : TK.DangerSoft, 6, null, new Thickness(10, 7, 10, 7));
    }

    private void BuildFooter()
    {
        Footer.Children.Clear();
        if (kind.Length == 0)
        {
            AddButton(L.T("common.cancel"), Cancel);
            return;
        }
        if (channel == null) AddButton(L.T("common.back"), Back, BtnKind.Ghost);
        var test = AddButton(L.T("notify.test"), () => Ui.Run(Test), BtnKind.Secondary, "send");
        test.IsEnabled = !testing && !busy;
        if (testing) test.Child = K.Row(6, K.Spin(12), K.Label(L.T("notify.testing")));
        var save = AddButton(L.T("common.save"), () => Ui.Run(Save), BtnKind.Primary);
        save.IsEnabled = !busy && name.Text.Trim().Length > 0;
        if (busy) save.Child = K.Row(6, K.Spin(12), K.Label(L.T("common.save"), 12, FontWeights.SemiBold));
    }

    private async Task ReloadKinds()
    {
        await store.Load(store.Error.Length > 0);
        if (store.Kinds.Count > 0 || store.Error.Length > 0) body.Refresh();
    }

    private void ChooseKind(string id)
    {
        kind = id;
        if (name.Text.Trim().Length == 0) name.Text = NotifyChannels.NameOf(store.Kind(id));
        config = new JObj();
        clear.Clear();
        form = null;
        testText = "";
        body.Refresh();
        BuildFooter();
        name.FocusInput();
    }

    private void Back()
    {
        kind = "";
        testText = "";
        body.Refresh();
        BuildFooter();
    }

    private JObj Payload() => Json.O("name", name.Text.Trim(), "kind", kind, "enabled", enabled, "config", config, "clear", Json.A(clear), "events", Json.A(events));

    private async Task Test()
    {
        if (testing) return;
        testing = true;
        testText = "";
        testView.Refresh();
        BuildFooter();
        try
        {
            var b = Payload();
            if (channel != null) b["id"] = channel.Str("id");
            var r = await Core.Post(store.Server, $"/workspaces/{store.Ws}/notify/channels/test", b);
            testOk = true;
            testText = L.T("notify.testOk", "ms", r.Num("latency_ms"));
        }
        catch (Exception e)
        {
            testOk = false;
            testText = L.T("notify.testFailed", "e", Errors.Text(e));
        }
        finally
        {
            testing = false;
            testView.Refresh();
            BuildFooter();
        }
    }

    private async Task Save()
    {
        if (busy || name.Text.Trim().Length == 0) return;
        busy = true;
        ClearError();
        BuildFooter();
        try
        {
            if (channel != null) await Core.Put(store.Server, $"/workspaces/{store.Ws}/notify/channels/{channel.Str("id")}", Payload());
            else await Core.Post(store.Server, $"/workspaces/{store.Ws}/notify/channels", Payload());
            await store.Load(true);
            Toast.Success(L.T("common.saved"));
            saved = true;
            Accept();
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            busy = false;
            if (!saved) BuildFooter();
        }
    }
}
