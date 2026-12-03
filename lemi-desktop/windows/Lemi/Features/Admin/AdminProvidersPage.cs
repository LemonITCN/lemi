using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 模型供应商（网页版 agent/settings/ProvidersPage，spec §24.11，实例管理员）：OpenCode Go 与自定义供应商的列表、启用开关、
/// 新建 / 编辑（不保存先测试，自定义供应商可手填模型）、删除，以及实例默认模型。
/// 密钥只写不读：已设置时输入框留空表示不修改。默认模型的候选要逐个供应商取模型列表（OpenCode Go 要联网），单独加载、不挡住列表。
/// </summary>
internal sealed class AdminProvidersPage : AdminPage
{
    private List<JObj> providers = new();
    private List<string> protocols = new() { "chat-completions", "messages", "responses" };
    private string defaultModel = "";
    private List<(string Ref, string Label)> models = new();
    private bool modelsLoading;
    private int modelsGen;
    private readonly Region defaultView;
    private readonly AdminNotice defaultNotice = new();

    public AdminProvidersPage(SettingsWindow w) : base(w)
    {
        defaultView = new Region(DefaultSection, immediate: false);
    }

    protected override async Task Load()
    {
        var r = await Core.Get(S.Id, "/admin/ai");
        providers = r.ArrOrEmpty("providers").Objs().ToList();
        if (r.Strs("protocols") is { Count: > 0 } ps) protocols = ps;
        defaultModel = r.Str("default_model");
        Ui.Run(LoadModels);
    }

    /// <summary>默认模型的候选：各个启用的供应商的模型（不含向量模型）</summary>
    private async Task LoadModels()
    {
        var gen = ++modelsGen;
        modelsLoading = true;
        defaultView.Refresh();
        var lists = await Task.WhenAll(providers.Where(p => p.Bool("enabled")).Select(async p =>
        {
            try
            {
                var m = await Core.Get(S.Id, $"/admin/ai/providers/{p.Str("id")}/models");
                return m.ArrOrEmpty("models").Objs().Where(x => x.Str("type") != "embedding")
                    .Select(x => (p.Str("id") + "/" + x.Str("id"), p.Str("name") + " · " + (x.Str("name") is { Length: > 0 } n ? n : x.Str("id")))).ToList();
            }
            catch { return new List<(string, string)>(); }
        }));
        if (gen != modelsGen) return;
        models = lists.SelectMany(x => x).ToList();
        modelsLoading = false;
        defaultView.Refresh();
    }

    protected override UIElement Build()
    {
        defaultView.Refresh();
        var list = K.Col(8);
        if (providers.Count == 0) list.Children.Add(K.Box(K.Margin(K.Center(K.Faint(L.T("agent.prov.none"), 12)), 12, 16, 12, 16), TK.Bg, 6, TK.Border));
        foreach (var p in providers) list.Children.Add(Card(p));
        var hasOpenCode = providers.Any(p => p.Str("kind") == "opencode-go");
        return K.Col(0,
            AdminUi.Section(L.T("agent.prov.title"), L.T("agent.prov.desc"), list,
                K.Margin(K.Row(8,
                    hasOpenCode ? null : K.Button(L.T("agent.prov.addOpenCode"), () => Ui.Run(() => Edit(null, "opencode-go")), "plus"),
                    K.Button(L.T("agent.prov.addCustom"), () => Ui.Run(() => Edit(null, "custom")), "plus")), 0, 4, 0, 0)),
            defaultView);
    }

    private static string ProtoLabel(string proto)
    {
        var k = "agent.prov.proto." + proto.Replace("-", "_");
        return L.Has(k) ? L.T(k) : proto;
    }

    /// <summary>一个供应商：图标、名称与种类、地址与模型数（OpenCode Go 显示密钥是否设置）、启用开关、编辑、删除</summary>
    private UIElement Card(JObj p)
    {
        var openCode = p.Str("kind") == "opencode-go";
        var enabled = p.Bool("enabled");
        var sub = openCode
            ? (p.ObjOrEmpty("api_key").Bool("set") ? L.T("agent.prov.keySet") : L.T("agent.prov.keyMissing"))
            : p.Str("base_url") + " · " + (p.Bool("auto_models") ? L.T("agent.prov.autoModels") : L.T("agent.prov.modelsN", "n", p.ArrOrEmpty("models").Count));
        var icon = K.Icon(openCode ? "cloud" : "server", 18, TK.Text2);
        var info = K.Col(2,
            K.Row(6, K.Semi(p.Str("name"), 12.5), K.Badge(openCode ? "OpenCode Go" : ProtoLabel(p.Str("protocol")))),
            K.Tip(K.Faint(sub, 11.5), sub));
        if (!enabled) icon.Opacity = info.Opacity = 0.55;
        var toggle = new ToggleSwitch(enabled);
        K.Tip(toggle, enabled ? L.T("common.enabled") : L.T("common.disabled"));
        AutomationProperties2.SetName(toggle, p.Str("name"));
        toggle.Changed += on => Ui.Run(() => Toggle(p, on, toggle));
        var row = K.Row(10, icon, K.Grow(info), toggle,
            K.IconButton("edit", L.T("common.edit"), () => Ui.Run(() => Edit(p, p.Str("kind"))), 15, 26),
            K.IconButton("trash", L.T("common.delete"), () => Ui.Run(() => Remove(p)), 15, 26));
        return K.Box(row, TK.Bg, 6, TK.Border, new Thickness(12, 9, 8, 9));
    }

    private async Task Toggle(JObj p, bool on, ToggleSwitch toggle)
    {
        Notice.Clear();
        try
        {
            // 同网页版：整份描述带回去，密钥留空表示不改
            var body = p.Clone();
            body["api_key"] = "";
            body["enabled"] = on;
            await Core.Put(S.Id, $"/admin/ai/providers/{p.Str("id")}", body);
            ProvidersChanged();
            await Reload();
        }
        catch (Exception e)
        {
            toggle.IsOn = !on;
            Notice.Error(e);
        }
    }

    private async Task Remove(JObj p)
    {
        if (!Dialogs.Confirm(L.T("agent.prov.deleteTitle"), L.T("agent.prov.deleteConfirm", "name", p.Str("name")), L.T("common.delete"), true)) return;
        Notice.Clear();
        try
        {
            await Core.Delete(S.Id, $"/admin/ai/providers/{p.Str("id")}");
            ProvidersChanged();
            await Reload();
        }
        catch (Exception e) { Notice.Error(e); }
    }

    /// <summary>供应商变了：bootstrap 里的「AI 是否已配置」随之变化（AI 面板据此提示）</summary>
    private static void ProvidersChanged() => Ui.Run(async () =>
    {
        try { await AppState.RefreshServers(); }
        catch { }
    });

    // ---------- 实例默认模型 ----------

    private UIElement DefaultSection()
    {
        var items = new List<(string, string)> { ("", L.T("agent.prov.autoPick")) };
        items.AddRange(models.Select(m => (m.Ref, m.Label)));
        var box = K.Combo(items, defaultModel, v => defaultModel = v, 360);
        Btn? save = null;
        save = K.Primary(L.T("common.save"), () => Ui.Run(() => AdminUi.Busy(save!, SaveDefault)));
        return AdminUi.Section(L.T("agent.prov.default"), L.T("agent.prov.defaultHint"),
            K.Row(8, box, modelsLoading ? K.Spin(14) : null, save, K.Grow(defaultNotice)));
    }

    private async Task SaveDefault()
    {
        defaultNotice.Clear();
        try
        {
            await Core.Put(S.Id, "/admin/ai/settings", Json.O("default_model", defaultModel));
            defaultNotice.Success(L.T("common.saved"));
        }
        catch (Exception e) { defaultNotice.Error(e); }
    }

    // ---------- 新建 / 编辑 ----------

    /// <summary>手填的一个模型（保留服务端给的其余字段，例如思考档位）</summary>
    private sealed class ModelRow
    {
        public JObj Raw = new();
        public string Id = "", Name = "", Context = "128000";
        public bool Vision;

        public static ModelRow From(JObj m) => new()
        {
            Raw = m.Clone(), Id = m.Str("id"), Name = m.Str("name"),
            Context = m.Has("context") ? AdminUi.Num(m.Num("context")) : "128000", Vision = m.Bool("vision"),
        };

        public JObj ToJson()
        {
            var o = Raw.Clone();
            o["id"] = Id.Trim();
            o["name"] = Name;
            o["context"] = double.TryParse(Context.Trim(), NumberStyles.Float, CultureInfo.InvariantCulture, out var c) && c > 0 ? Math.Floor(c) : 0;
            o["max_output"] = Raw.Has("max_output") ? Math.Max(0, Math.Floor(Raw.Num("max_output"))) : 16000;
            o["vision"] = Vision;
            return o;
        }
    }

    /// <summary>新建（p 为 null）或编辑一个供应商（同网页版的编辑框）</summary>
    private async Task Edit(JObj? p, string kind)
    {
        var custom = kind != "opencode-go";
        var title = p != null ? L.T("agent.prov.edit") : custom ? L.T("agent.prov.addCustom") : L.T("agent.prov.addOpenCode");
        var d = new Dialog(title, 660);
        var name = new Field(p?.Str("name") ?? (custom ? "" : "OpenCode Go"));
        var key = new PasswordField(p?.ObjOrEmpty("api_key").Bool("set") == true ? L.T("agent.prov.keyKeep") : "");
        var baseUrl = new Field(p?.Str("base_url") ?? "", custom ? "https://api.example.com/v1" : "https://opencode.ai/zen/go/v1/models", mono: true);
        var proto = K.Combo(protocols.Select(x => (x, ProtoLabel(x))), p?.Str("protocol") is { Length: > 0 } pr ? pr : "chat-completions", null, 280);
        var auto = new ToggleSwitch(p?.Bool("auto_models") ?? false);
        AutomationProperties2.SetName(auto, L.T("agent.prov.autoModels"));
        var enabled = p?.Bool("enabled", true) ?? true;
        var rows = (p?.ArrOrEmpty("models").Objs() ?? Enumerable.Empty<JObj>()).Select(ModelRow.From).ToList();
        Region modelsView = null!;
        modelsView = new Region(() => ModelsTable(rows, () => modelsView.Refresh()));
        var testModel = new Field("", L.T("agent.prov.testModel"), mono: true);
        var testResult = K.Text("", 12, TK.Success, wrap: true);
        testResult.Visibility = Visibility.Collapsed;
        var saved = false;

        JObj Payload() => Json.O(
            "kind", kind, "name", name.Text.Trim(), "base_url", baseUrl.Text.Trim(), "api_key", key.Password, "protocol", K.ComboValue(proto),
            "auto_models", auto.IsOn, "enabled", enabled,
            "models", Json.A(rows.Where(r => r.Id.Trim().Length > 0).Select(r => r.ToJson())));

        void ShowResult(bool ok, string text)
        {
            testResult.Text = text;
            testResult.SetResourceReference(TextBlock.ForegroundProperty, ok ? TK.Success : TK.Danger);
            testResult.Visibility = Visibility.Visible;
        }

        async Task Test()
        {
            testResult.Visibility = Visibility.Collapsed;
            var body = Payload();
            body["provider_id"] = p?.Str("id") ?? "";
            body["model"] = testModel.Text.Trim();
            try
            {
                var r = await Core.Post(S.Id, "/admin/ai/providers/test", body);
                if (!r.Bool("ok"))
                {
                    ShowResult(false, r.Str("error"));
                    return;
                }
                var got = r.ArrOrEmpty("models").Objs().ToList();
                ShowResult(true, r.Str("reply").Length > 0 ? L.T("agent.prov.testReply", "n", got.Count, "reply", r.Str("reply")) : L.T("agent.prov.testModels", "n", got.Count));
                // 同网页版：自定义供应商还没有手填模型、也没开自动拉取时，把拉到的模型（最多 50 个）填进去
                if (custom && rows.Count == 0 && got.Count > 0 && !auto.IsOn)
                {
                    rows.AddRange(got.Take(50).Select(m => ModelRow.From(Json.O(
                        "id", m.Str("id"), "name", m.Str("name") is { Length: > 0 } n ? n : m.Str("id"),
                        "context", m.Num("context") > 0 ? m.Num("context") : 128000, "max_output", m.Num("max_output") > 0 ? m.Num("max_output") : 16000,
                        "vision", m.Bool("vision")))));
                    modelsView.Refresh();
                }
            }
            catch (Exception e) { ShowResult(false, Errors.Text(e)); }
        }

        Btn? testBtn = null;
        testBtn = K.Button(L.T("common.test"), () => Ui.Run(() => AdminUi.Busy(testBtn!, Test)), "play");
        var autoLabel = K.Text(L.T("agent.prov.autoModels"), 12.5);
        autoLabel.Cursor = System.Windows.Input.Cursors.Hand;
        autoLabel.MouseLeftButtonUp += (_, _) => auto.IsOn = !auto.IsOn;
        const double lw = 150;
        UIElement? modelsBlock = null;
        if (custom)
            modelsBlock = K.Col(6,
                K.Row(8, K.Text(L.T("agent.prov.models"), 12, TK.Text2), K.Spacer(),
                    K.Button(L.T("common.add"), () =>
                    {
                        rows.Add(new ModelRow { Raw = Json.O("max_output", 16000) });
                        modelsView.Refresh();
                    }, "plus", BtnKind.Ghost, height: 24)),
                modelsView);
        d.SetBody(K.Col(12,
            K.Col(0,
                K.FormRow(L.T("common.name"), name, null, lw),
                K.FormRow(L.T("agent.prov.key"), key, L.T("agent.prov.keyHint"), lw),
                K.FormRow(custom ? L.T("agent.prov.baseUrl") : L.T("agent.prov.modelsUrl"), baseUrl, null, lw),
                custom ? K.FormRow(L.T("agent.prov.protocol"), K.Left(proto), null, lw) : null,
                custom ? K.FormRow("", K.Row(8, auto, autoLabel, K.Info(L.T("agent.prov.autoModelsHint"))), null, lw) : null),
            modelsBlock,
            K.Row(8, K.Width(testModel, 240), testBtn, K.Grow(testResult))));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        Btn? save = null;
        save = d.AddButton(L.T("common.save"), () => Ui.Run(() => AdminUi.Busy(save!, async () =>
        {
            d.ClearError();
            try
            {
                if (p != null) await Core.Put(S.Id, $"/admin/ai/providers/{p.Str("id")}", Payload());
                else await Core.Post(S.Id, "/admin/ai/providers", Payload());
                saved = true;
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
        })), BtnKind.Primary);
        d.Loaded += (_, _) => name.FocusInput();
        d.ShowModal();
        if (!saved) return;
        Notice.Success(L.T("common.saved"));
        ProvidersChanged();
        await Reload();
    }

    /// <summary>手填的模型：ID、名称、上下文长度、是否看图；最大输出与其余字段原样保留</summary>
    private static UIElement? ModelsTable(List<ModelRow> rows, Action changed)
    {
        if (rows.Count == 0) return null;
        var g = new Grid();
        foreach (var w in new[] { new GridLength(1.3, GridUnitType.Star), new GridLength(1, GridUnitType.Star), new GridLength(104), GridLength.Auto, GridLength.Auto })
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = w });
        void Put(UIElement e, int row, int col)
        {
            if (e is FrameworkElement fe) fe.Margin = new Thickness(0, 0, col < 4 ? 8 : 0, 6);
            Grid.SetRow(e, row);
            Grid.SetColumn(e, col);
            g.Children.Add(e);
        }
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        var heads = new[] { L.T("agent.prov.modelId"), L.T("common.name"), L.T("agent.prov.ctx"), L.T("agent.prov.vision") };
        for (var i = 0; i < heads.Length; i++) Put(K.Text(heads[i], 11.5, TK.Text2, FontWeights.SemiBold), 0, i);
        for (var i = 0; i < rows.Count; i++)
        {
            var r = rows[i];
            var line = i + 1;
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            var id = new Field(r.Id, "", mono: true);
            id.Changed += v => r.Id = v;
            var nm = new Field(r.Name);
            nm.Changed += v => r.Name = v;
            var ctx = new Field(r.Context, "", mono: true);
            ctx.Changed += v => r.Context = v;
            var vision = K.Check("", r.Vision, v => r.Vision = v);
            vision.HorizontalAlignment = HorizontalAlignment.Center;
            Put(id, line, 0);
            Put(nm, line, 1);
            Put(ctx, line, 2);
            Put(vision, line, 3);
            Put(K.IconButton("close", L.T("common.remove"), () =>
            {
                rows.Remove(r);
                changed();
            }, 13, 24), line, 4);
        }
        return AdminUi.InnerScroll(g, 232);
    }
}
