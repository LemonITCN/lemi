using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MCP 与访问令牌（网页版 agent/settings/McpPage，spec §17、§24.7）：接入地址与各客户端（Claude Code、Cursor、Codex、Claude Desktop）的配置片段，
/// 个人访问令牌（新建需要验证身份，令牌只显示一次；每个连接单独选档位，见 GrantLevels）、已授权的应用；吊销先确认。
/// 本机：对外服务打开后外部智能体才连得进来（desktop.md §5.1），没开时提示并给出设置入口。
/// </summary>
internal sealed class AdminMcpPage : AdminPage
{
    /// <summary>MCP 授权可选的档位（spec §16.4），按从低到高排</summary>
    private static readonly string[] LevelOrder = { "hidden", "read", "write_auto", "full" };

    private JObj cfg = new();
    private List<JObj> tokens = new(), grants = new();
    private string client = "claude-code", auth = "oauth";
    private readonly Region snippet;

    public AdminMcpPage(SettingsWindow w) : base(w)
    {
        snippet = new Region(Snippet, immediate: false);
    }

    protected override async Task Load()
    {
        var tc = Core.Get(S.Id, "/me/mcp/config");
        var tt = Core.Get(S.Id, "/me/mcp/tokens");
        var tg = Core.Get(S.Id, "/me/mcp/grants");
        await Task.WhenAll(tc, tt, tg);
        cfg = tc.Result;
        tokens = tt.Result.ArrOrEmpty("tokens").Objs().ToList();
        grants = tg.Result.ArrOrEmpty("grants").Objs().ToList();
    }

    protected override UIElement Build()
    {
        var clients = cfg.ArrOrEmpty("clients").Objs().ToList();
        if (clients.Count > 0 && clients.All(c => c.Str("id") != client)) client = clients[0].Str("id");
        var url = cfg.Str("url");
        var clientSeg = new Segmented(clients.Select(c => (c.Str("id"), c.Str("name"))), client);
        clientSeg.Changed += v =>
        {
            client = v;
            snippet.Refresh();
        };
        var authSeg = new Segmented(new[] { ("oauth", L.T("agent.mcp.byOAuth")), ("token", L.T("agent.mcp.byToken")) }, auth);
        authSeg.Changed += v =>
        {
            auth = v;
            snippet.Refresh();
        };
        snippet.Refresh();
        var connect = K.Box(K.Col(10,
                K.Row(6, K.Icon("link", 14, TK.Text3), AdminUi.Selectable(url, 12.5, TK.Text, mono: true), AdminUi.CopyButton(() => url)),
                S.IsLocal && AdminUi.LocalServiceUrl() == null ? AdminUi.ServiceOffHint(Win) : null,
                clients.Count > 0 ? K.Row(8, clientSeg, K.Spacer(), authSeg) : null,
                snippet),
            TK.Bg, 6, TK.Border, new Thickness(12, 10, 12, 12));

        var tokenTable = new AdminTable(
            (L.T("common.name"), AdminTable.Star(1.5)),
            (L.T("agent.mcp.workspace"), AdminTable.Star(1)),
            (L.T("agent.mcp.scope"), AdminTable.Auto),
            (L.T("agent.mcp.expires"), AdminTable.Auto),
            (L.T("agent.mcp.lastUsed"), AdminTable.Auto),
            ("", AdminTable.Auto));
        foreach (var g in tokens)
        {
            var expires = g.Num("expires_at");
            tokenTable.Add(new UIElement?[]
            {
                K.Col(1, K.Tip(K.Text(g.Str("name"), 12.5), g.Str("name")), K.Text(g.Str("token_hint"), 11, TK.Text3, mono: true)),
                K.Text(g.Str("workspace_name"), 12, TK.Text2),
                K.Text(LevelsText(g), 12, TK.Text2),
                K.Text(expires > 0 ? AdminUi.Date(expires) : L.T("agent.mcp.never"), 12, g.Bool("expired") ? TK.Danger : TK.Text2),
                AdminUi.When(g.Num("last_used_at")),
                RevokeButton("tokens", g),
            });
        }
        if (tokens.Count == 0) tokenTable.Empty(L.T("agent.mcp.noTokens"));

        var grantTable = new AdminTable(
            (L.T("agent.mcp.app"), AdminTable.Star(1.5)),
            (L.T("agent.mcp.workspace"), AdminTable.Star(1)),
            (L.T("agent.mcp.scope"), AdminTable.Auto),
            (L.T("agent.mcp.authorizedAt"), AdminTable.Auto),
            (L.T("agent.mcp.lastUsed"), AdminTable.Auto),
            ("", AdminTable.Auto));
        foreach (var g in grants)
        {
            grantTable.Add(new UIElement?[]
            {
                K.Tip(K.Text(g.Str("name"), 12.5), g.Str("name")),
                K.Text(g.Str("workspace_name"), 12, TK.Text2),
                K.Text(LevelsText(g), 12, TK.Text2),
                K.Text(AdminUi.Date(g.Num("created_at")), 12, TK.Text2),
                AdminUi.When(g.Num("last_used_at")),
                RevokeButton("grants", g),
            });
        }
        if (grants.Count == 0) grantTable.Empty(L.T("agent.mcp.noGrants"));

        return K.Col(0,
            AdminUi.Section(L.T("agent.mcp.connect"), L.T("agent.mcp.connectDesc") + "\n\n" + L.T("agent.mcp.connectHint"), connect),
            AdminUi.Section(L.T("agent.mcp.tokens"), L.T("agent.mcp.tokensDesc"), tokenTable,
                K.Margin(K.Left(K.Button(L.T("agent.mcp.newToken"), () => Ui.Run(NewToken), "plus")), 0, 2, 0, 0)),
            AdminUi.Section(L.T("agent.mcp.grants"), null, grantTable));
    }

    /// <summary>当前客户端、当前接入方式的配置片段（客户端要写进的文件 + 片段 + 复制）</summary>
    private UIElement? Snippet()
    {
        var c = cfg.ArrOrEmpty("clients").Objs().FirstOrDefault(x => x.Str("id") == client);
        if (c == null) return null;
        var text = c.Str(auth);
        return K.Box(K.Col(4,
                c.Str("file").Length > 0 ? K.Faint(c.Str("file"), 11.5) : null,
                K.Row(8, K.Grow(AdminUi.Selectable(text, 12, TK.Text, mono: true)), K.Top(AdminUi.CopyButton(() => text)))),
            TK.CodeBg, 6, TK.Border, new Thickness(10, 8, 6, 8));
    }

    /// <summary>授权范围：档位不是「不可见」的连接数</summary>
    private static string LevelsText(JObj g) => L.T("agent.mcp.connsN", "n", g.ObjOrEmpty("levels").Count(kv => Json.AsString(kv.Value) != "hidden"));

    private Btn RevokeButton(string kind, JObj g)
        => K.Button(L.T("agent.mcp.revoke"), () => Ui.Run(() => Revoke(kind, g)), null, BtnKind.DangerGhost, height: 24);

    private async Task Revoke(string kind, JObj g)
    {
        var title = kind == "tokens" ? L.T("agent.mcp.revokeToken") : L.T("agent.mcp.revokeGrant");
        if (!Dialogs.Confirm(title, L.T("agent.mcp.revokeConfirm", "name", g.Str("name")), L.T("agent.mcp.revoke"), true)) return;
        Notice.Clear();
        try
        {
            await Core.Delete(S.Id, $"/me/mcp/{kind}/{g.Str("id")}");
            await Reload();
        }
        catch (Exception e) { Notice.Error(e); }
    }

    /// <summary>新建访问令牌：名称、有效期、工作空间、每个连接的档位（不高于连接上的上限）；需要验证身份；令牌只显示这一次</summary>
    private async Task NewToken()
    {
        var d = new Dialog(L.T("agent.mcp.newToken"), 560);
        var name = new Field("", L.T("agent.mcp.namePh"));
        var expiry = new List<(string, string)>();
        foreach (var n in new[] { 7, 30, 90, 365 }) expiry.Add((n.ToString(CultureInfo.InvariantCulture), L.T("agent.mcp.days", "n", n)));
        expiry.Add(("0", L.T("agent.mcp.never")));
        var expires = K.Combo(expiry, "90", null, 160);
        var spaces = S.Workspaces;
        var current = Win.CurrentWs?.Id ?? "";
        var ws = K.Combo(spaces.Select(x => (x.Id, x.Name)), spaces.Any(x => x.Id == current) ? current : spaces.FirstOrDefault()?.Id ?? "", null, 260);
        var choices = new List<JObj>();
        var levels = new Dictionary<string, string>();
        var loading = true;
        string? loadError = null;
        string? token = null;

        UIElement LevelList()
        {
            if (loading) return K.Margin(K.Spin(14), 10);
            if (loadError != null) return K.Margin(K.Error(loadError), 10, 8, 10, 8);
            if (choices.Count == 0) return K.Margin(K.Faint(L.T("agent.noVisibleConns"), 12), 10, 8, 10, 8);
            var col = K.Col(0);
            for (var i = 0; i < choices.Count; i++)
            {
                var c = choices[i];
                var id = c.Str("id");
                var max = Array.IndexOf(LevelOrder, c.Str("max_level"));
                var options = LevelOrder.Take(max + 1).Select(v => (v, L.T("agent.level." + v)));
                var box = K.Combo(options, levels.TryGetValue(id, out var cur) ? cur : "hidden", v => levels[id] = v, 170);
                var row = K.Row(8, K.Grow(K.Tip(K.Text(c.Str("name"), 12.5), c.Str("name"))),
                    c.Str("env") == "prod" ? K.Badge(L.T("agent.prodTag"), TK.Danger, TK.DangerSoft) : null, box);
                col.Children.Add(K.Box(row, null, 0, i > 0 ? TK.Border : null, new Thickness(10, 5, 8, 5), new Thickness(0, 1, 0, 0)));
            }
            return AdminUi.InnerScroll(col, 260);
        }

        var levelView = new Region(LevelList);
        Btn? create = null;
        void Sync()
        {
            if (create != null) create.IsEnabled = name.Text.Trim().Length > 0 && K.ComboValue(ws).Length > 0;
        }

        // 同网页版：默认上限是「不可见」的保持不可见，其余先给只读
        async Task LoadChoices()
        {
            var target = K.ComboValue(ws);
            choices.Clear();
            levels.Clear();
            loadError = null;
            loading = target.Length > 0;
            levelView.Refresh();
            if (target.Length == 0) return;
            try
            {
                var r = await Core.Get(S.Id, "/me/mcp/choices", Json.O("workspace", target));
                if (target != K.ComboValue(ws)) return;
                choices.AddRange(r.ArrOrEmpty("connections").Objs());
                foreach (var c in choices) levels[c.Str("id")] = c.Str("max_level") == "hidden" ? "hidden" : "read";
            }
            catch (Exception e)
            {
                if (target != K.ComboValue(ws)) return;
                loadError = Errors.Text(e);
            }
            loading = false;
            levelView.Refresh();
        }

        name.Changed += _ => Sync();
        ws.SelectionChanged += (_, _) =>
        {
            Sync();
            Ui.Run(LoadChoices);
        };
        d.SetBody(K.Col(0,
            K.FormRow(L.T("common.name"), name),
            K.FormRow(L.T("agent.mcp.expires"), K.Left(expires)),
            K.FormRow(L.T("agent.mcp.workspace"), K.Left(ws)),
            AdminUi.Stacked(L.T("agent.mcp.levels"), K.Box(levelView, TK.Bg, 6, TK.Border), L.T("agent.mcp.levelsHint"))));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        create = d.AddButton(L.T("common.create"), () => Ui.Run(() => AdminUi.Busy(create!, async () =>
        {
            d.ClearError();
            try
            {
                var lv = new JObj();
                foreach (var kv in levels) lv[kv.Key] = kv.Value;
                var days = int.TryParse(K.ComboValue(expires), NumberStyles.None, CultureInfo.InvariantCulture, out var n) ? n : 90;
                var r = await Dialogs.WithReauth(S.Id, () => Core.Post(S.Id, "/me/mcp/tokens",
                    Json.O("name", name.Text.Trim(), "workspace_id", K.ComboValue(ws), "levels", lv, "expires_days", days)));
                token = r.Str("token");
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
        })), BtnKind.Primary);
        Sync();
        d.Loaded += (_, _) => name.FocusInput();
        Ui.Run(LoadChoices);
        d.ShowModal();
        if (token == null) return;
        Notice.Clear();
        await Reload();
        AdminUi.ShowSecret(L.T("agent.mcp.tokenCreated"), L.T("agent.mcp.tokenOnce"), token);
    }
}
