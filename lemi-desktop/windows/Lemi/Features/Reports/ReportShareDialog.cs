using System.Windows;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 公开链接（网页版 ShareDialog.vue）：访问密码（可选）、有效期；生成后的链接只显示这一次，可复制、在浏览器打开；可撤销。
/// 重新生成会让旧链接失效。实例管理员关闭了公开分享（bootstrap.system.allow_public_share = false）时只显示说明。
/// 本机内核没有打开对外服务时，链接只有路径，提示去打开对外服务。
/// </summary>
internal sealed class ReportShareDialog : Dialog
{
    private readonly ServerInfo server;
    private readonly JObj report;
    private JObj? share;
    private string link = "";
    private bool linkOk = true, busy;
    public bool ChangedAny;
    private readonly PasswordField password = new(L.T("reports.passwordPh"));
    private readonly System.Windows.Controls.ComboBox days;
    private readonly Region body;

    private bool Allowed => server.System.Bool("allow_public_share", true);

    private ReportShareDialog(ServerInfo s, JObj report) : base(L.T("reports.shareTitle"), 520)
    {
        server = s;
        this.report = report;
        share = report.Obj("share");
        days = K.Combo(new[]
        {
            ("1", L.T("agent.mcp.days", "n", 1)), ("7", L.T("agent.mcp.days", "n", 7)), ("30", L.T("agent.mcp.days", "n", 30)), ("0", L.T("reports.noExpiry")),
        }, "30", null, 160);
        password.Submitted += () => Ui.Run(Create);
        body = new Region(BuildBody);
        SetBody(body);
        BuildFooter();
    }

    /// <summary>打开对话框；返回公开链接是否有变化（生成或撤销过）</summary>
    public static bool Open(ServerInfo s, JObj report, DependencyObject? anchor)
    {
        var d = new ReportShareDialog(s, report);
        ReportsModule.OwnTo(d, anchor);
        d.Loaded += (_, _) => { if (d.Allowed) d.password.FocusInput(); };
        d.ShowModal();
        return d.ChangedAny;
    }

    private UIElement BuildBody()
    {
        if (!Allowed) return K.Text(L.T("reports.shareDisabled"), 12.5, TK.Text2, wrap: true);
        var col = K.Col(12);
        if (share != null)
        {
            var exp = share.Num("expires_at");
            col.Children.Add(K.Row(6,
                K.Text(L.T("reports.shareActive"), 12.5, TK.Text),
                share.Bool("has_password") ? K.Badge(L.T("reports.hasPassword")) : null,
                K.Badge(exp > 0 ? L.T("reports.expiresAt", "t", ReportsModule.Date(exp)) : L.T("reports.noExpiry"))));
        }
        if (link.Length > 0)
        {
            var text = K.Selectable(link, 12, TK.Text, mono: true);
            var row = K.Row(4,
                K.Grow(text),
                K.IconButton("copy", L.T("common.copy"), () => { if (Clipboard2.SetText(link)) Toast.Success(L.T("common.copied")); }, 14, 24),
                linkOk ? K.IconButton("external-link", L.T("common.open"), () => MainWindow.OpenUrl(link), 14, 24) : null);
            col.Children.Add(K.Box(row, TK.BgAlt, 6, TK.Border, new Thickness(10, 6, 6, 6)));
            col.Children.Add(K.Faint(L.T("reports.linkOnce"), 11.5, true));
            if (!linkOk)
                col.Children.Add(K.Row(6, K.Top(K.Icon("warning", 13, TK.Warning)), K.Grow(K.Text(L.T("win.reports.serviceOff"), 12, TK.Warning, wrap: true)),
                    K.Link(L.T("service.title"), () => SettingsWindow.Open("service"))));
        }
        col.Children.Add(K.FormRow(L.T("reports.password"), password, labelWidth: 96));
        col.Children.Add(K.FormRow(L.T("reports.validity"), K.Left(days), labelWidth: 96));
        return col;
    }

    private void BuildFooter()
    {
        Footer.Children.Clear();
        if (Allowed && share != null) AddButton(L.T("reports.revoke"), () => Ui.Run(Revoke), BtnKind.DangerGhost).IsEnabled = !busy;
        AddButton(L.T("common.close"), Cancel);
        if (!Allowed) return;
        var main = AddButton(share != null ? L.T("reports.regenerate") : L.T("reports.createLink"), () => Ui.Run(Create), BtnKind.Primary);
        main.IsEnabled = !busy;
        if (busy) main.Child = K.Row(6, K.Spin(12), K.Label(share != null ? L.T("reports.regenerate") : L.T("reports.createLink"), 12, FontWeights.SemiBold));
    }

    /// <summary>请求进行中不能关（生成的链接只显示这一次，关掉就看不到了）</summary>
    protected override bool CanCancel() => !busy;

    // 进行中只换底部按钮的状态；成功后才重排内容（失败时密码框保持原样、焦点不丢）

    private async Task Create()
    {
        if (busy || !Allowed) return;
        busy = true;
        ClearError();
        BuildFooter();
        var ok = false;
        try
        {
            var r = await Core.Post(server.Id, $"/reports/{report.Str("id")}/share",
                Json.O("password", password.Password, "expires_days", int.TryParse(K.ComboValue(days), out var n) ? n : 30));
            (link, linkOk) = ReportsModule.ShareLink(server, r);
            share = Json.O("enabled", true, "has_password", r.Bool("has_password"), "expires_at", r.Num("expires_at"));
            password.Password = "";
            ChangedAny = true;
            ok = true;
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            busy = false;
            if (ok) body.Refresh();
            BuildFooter();
            if (!ok) password.FocusInput();
        }
    }

    private async Task Revoke()
    {
        if (busy) return;
        busy = true;
        ClearError();
        BuildFooter();
        var ok = false;
        try
        {
            await Core.Delete(server.Id, $"/reports/{report.Str("id")}/share");
            share = null;
            link = "";
            ChangedAny = true;
            ok = true;
            Toast.Success(L.T("reports.revoked"));
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            busy = false;
            if (ok) body.Refresh();
            BuildFooter();
        }
    }
}
