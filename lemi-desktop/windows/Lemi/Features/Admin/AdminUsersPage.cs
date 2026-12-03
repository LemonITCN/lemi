using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 用户（网页版 settings/AdminUsersPage）：实例里的全部用户；新建用户（临时口令只显示一次）、生成邀请链接、
/// 重置口令、重置两步验证、设为 / 取消实例管理员、停用 / 启用、删除。敏感操作按服务端要求先验证身份（re-auth），
/// 停用、改角色、重置、删除先确认。自己与本机所有者（desktop.md §5.1，服务端不允许改动）不能操作。
/// </summary>
internal sealed class AdminUsersPage : AdminPage
{
    private List<JObj> users = new();

    public AdminUsersPage(SettingsWindow w) : base(w) { }

    protected override async Task Load() => users = (await Core.Get(S.Id, "/admin/users")).ArrOrEmpty("users").Objs().ToList();

    protected override UIElement Build()
    {
        var me = S.BootUser.Str("id", S.User.Str("id"));
        var table = new AdminTable(
            (L.T("common.user"), AdminTable.Star(2)),
            (L.T("common.role"), AdminTable.Auto),
            (L.T("auth.mfaTitle"), AdminTable.Auto),
            (L.T("settings.lastLogin"), AdminTable.Star(1.4)),
            ("", AdminTable.Auto));
        foreach (var u in users)
        {
            var localOwner = u.Bool("local_owner");
            var active = u.Str("status", "active") == "active";
            var role = K.Row(6,
                u.Str("role") == "admin" ? K.Badge(L.T("settings.instanceAdmin"), TK.Accent, TK.AccentSoft) : K.Badge(L.T("settings.instanceUser")),
                localOwner ? K.Badge(L.T("client.admin.local_owner")) : null,
                localOwner ? K.Info(L.T("client.admin.local_owner_help")) : null,
                active ? null : K.Badge(L.T("common.disabled"), TK.Danger, TK.DangerSoft));
            var at = u.Num("last_login_at");
            var ip = u.Str("last_login_ip");
            UIElement last = at > 0
                ? K.Tip(K.Text(Fmt.Relative(at) + (ip.Length > 0 ? " · " + ip : ""), 12, TK.Text2), AdminUi.Stamp(at))
                : K.Faint("—", 12);
            Btn? more = null;
            more = K.IconButton("more", L.T("common.actions"), () => K.ShowMenuBelow(more!, Menu(u)), 16, 24);
            // 自己、本机所有者：服务端不允许这些操作
            more.IsEnabled = u.Str("id") != me && !localOwner;
            table.Add(new UIElement?[]
            {
                AdminUi.TwoTone(AdminUi.NameOf(u), "@" + u.Str("username")),
                role,
                u.Bool("totp_enabled") ? K.Text(L.T("common.enabled"), 12, TK.Text2) : K.Faint("—", 12),
                last,
                more,
            }, dim: !active);
        }
        if (users.Count == 0) table.Empty(L.T("common.empty"));
        return K.Col(12,
            K.Row(8, K.Primary(L.T("settings.newUser"), () => Ui.Run(Create), "plus"), K.Button(L.T("settings.invite"), () => Ui.Run(Invite), "link")),
            table);
    }

    private IEnumerable<MenuSpec?> Menu(JObj u)
    {
        var admin = u.Str("role") == "admin";
        var active = u.Str("status", "active") == "active";
        return new MenuSpec?[]
        {
            new(L.T("settings.resetPassword"), () => Ui.Run(() => ResetPassword(u)), "key"),
            new(L.T("settings.resetTotp"), () => Ui.Run(() => ResetTotp(u)), "shield"),
            new(admin ? L.T("settings.makeUser") : L.T("settings.makeAdmin"), () => Ui.Run(() => SetRole(u, admin ? "user" : "admin")), "users"),
            new(active ? L.T("settings.disable") : L.T("settings.enable"), () => Ui.Run(() => SetStatus(u, active ? "disabled" : "active")), active ? "lock" : "unlock"),
            MenuSpec.Sep,
            new(L.T("common.delete"), () => Ui.Run(() => Delete(u)), "trash", Danger: true),
        };
    }

    private string Path(JObj u, string tail = "") => "/admin/users/" + u.Str("id") + tail;

    private async Task ResetPassword(JObj u)
    {
        if (!Dialogs.Confirm(L.T("settings.resetPassword"), L.T("win.admin.resetPasswordConfirm", "name", u.Str("username")), L.T("settings.resetPassword"), true)) return;
        Notice.Clear();
        try
        {
            var r = await Dialogs.WithReauth(S.Id, () => Core.Post(S.Id, Path(u, "/reset-password")));
            AdminUi.ShowSecret(L.T("settings.tempPassword"), L.T("settings.shownOnce"), r.Str("temp_password"));
        }
        catch (Exception e) { Notice.Error(e); }
    }

    private async Task ResetTotp(JObj u)
    {
        if (!Dialogs.Confirm(L.T("settings.resetTotp"), L.T("settings.resetTotpHint"), L.T("settings.resetTotp"), true)) return;
        Notice.Clear();
        try
        {
            await Dialogs.WithReauth(S.Id, () => Core.Post(S.Id, Path(u, "/reset-totp")));
            Notice.Success(L.T("common.done"));
        }
        catch (Exception e) { Notice.Error(e); }
    }

    private async Task SetRole(JObj u, string role)
    {
        var msg = role == "admin" ? L.T("win.admin.makeAdminConfirm", "name", u.Str("username")) : L.T("win.admin.makeUserConfirm", "name", u.Str("username"));
        if (!Dialogs.Confirm(role == "admin" ? L.T("settings.makeAdmin") : L.T("settings.makeUser"), msg)) return;
        Notice.Clear();
        try
        {
            await Dialogs.WithReauth(S.Id, () => Core.Patch(S.Id, Path(u), Json.O("role", role)));
            await Reload();
        }
        catch (Exception e) { Notice.Error(e); }
    }

    private async Task SetStatus(JObj u, string status)
    {
        if (status == "disabled" && !Dialogs.Confirm(L.T("settings.disable"), L.T("win.admin.disableConfirm", "name", u.Str("username")), L.T("settings.disable"), true)) return;
        Notice.Clear();
        try
        {
            await Dialogs.WithReauth(S.Id, () => Core.Patch(S.Id, Path(u), Json.O("status", status)));
            await Reload();
        }
        catch (Exception e) { Notice.Error(e); }
    }

    private async Task Delete(JObj u)
    {
        if (!Dialogs.Confirm(L.T("common.delete"), L.T("settings.deleteUser", "name", u.Str("username")), L.T("common.delete"), true)) return;
        Notice.Clear();
        try
        {
            await Dialogs.WithReauth(S.Id, () => Core.Delete(S.Id, Path(u)));
            await Reload();
        }
        catch (Exception e) { Notice.Error(e); }
    }

    /// <summary>新建用户：服务端生成临时口令（首次登录必须修改，并按策略绑定两步验证），只显示这一次</summary>
    private async Task Create()
    {
        var d = new Dialog(L.T("settings.newUser"), 480);
        var user = new Field();
        var display = new Field();
        var email = new Field();
        var role = K.Combo(new[] { ("user", L.T("settings.instanceUser")), ("admin", L.T("settings.instanceAdmin")) }, "user", null, 220);
        var spaces = new List<(string, string)> { ("", L.T("common.none")) };
        spaces.AddRange(S.Workspaces.Select(x => (x.Id, x.Name)));
        var ws = K.Combo(spaces, "", null, 220);
        JObj? created = null;
        Btn? ok = null;
        user.Changed += v => { if (ok != null) ok.IsEnabled = v.Trim().Length > 0; };
        d.SetBody(K.Col(0,
            K.FormRow(L.T("auth.username"), user, L.T("settings.tempPasswordHint")),
            K.FormRow(L.T("auth.displayName"), display),
            K.FormRow(L.T("auth.email"), email),
            K.FormRow(L.T("settings.instanceRole"), K.Left(role)),
            K.FormRow(L.T("settings.joinWorkspace"), K.Left(ws))));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        ok = d.AddButton(L.T("common.create"), () => Ui.Run(async () =>
        {
            if (user.Text.Trim().Length == 0) return;
            d.ClearError();
            try
            {
                created = await Core.Post(S.Id, "/admin/users", Json.O(
                    "username", user.Text.Trim(), "display_name", display.Text.Trim(), "email", email.Text.Trim(),
                    "role", K.ComboValue(role), "workspace_id", K.ComboValue(ws), "workspace_role", "member"));
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
        }), BtnKind.Primary);
        ok.IsEnabled = false;
        user.Submitted += () => { if (ok is { IsEnabled: true }) ok.PerformClick(); };
        d.Loaded += (_, _) => user.FocusInput();
        d.ShowModal();
        if (created == null) return;
        Notice.Clear();
        await Reload();
        if (created.Str("temp_password") is { Length: > 0 } pw)
            AdminUi.ShowSecret(L.T("settings.tempPassword"), L.T("settings.shownOnce"), pw);
    }

    /// <summary>邀请链接（24 小时内有效、只能用一次，加入当前空间为成员）：地址是这台服务器的访问地址；本机要先打开对外服务</summary>
    private async Task Invite()
    {
        Notice.Clear();
        string? origin;
        if (S.IsLocal)
        {
            origin = AdminUi.LocalServiceUrl();
            if (origin == null)
            {
                Notice.Warn(L.T("win.admin.serviceOff"), L.T("service.title"), () => Win.Go("service"));
                return;
            }
        }
        else origin = S.Url.TrimEnd('/');
        try
        {
            var r = await Core.Post(S.Id, "/admin/invites", Json.O("role", "user", "workspace_id", Win.CurrentWs?.Id ?? "", "workspace_role", "member"));
            AdminUi.ShowSecret(L.T("settings.inviteLink"), L.T("settings.shownOnce"), origin + r.Str("path"));
        }
        catch (Exception e) { Notice.Error(e); }
    }
}
