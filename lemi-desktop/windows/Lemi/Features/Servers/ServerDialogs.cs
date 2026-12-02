using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 服务器管理（docs/desktop.md §4.4、§6）：添加远程服务器（自签名证书确认指纹后固定）、登录（两步验证、首次绑定两步验证、
/// 必须改密码、恢复码）、编辑、注销、移除、重连、排序。登录流程全部由核心完成，界面只走 stage 状态机。
/// </summary>
internal static class ServerDialogs
{
    public static void Add() => AddOrEdit(null);
    public static void Edit(ServerInfo s) => AddOrEdit(s);

    private static void AddOrEdit(ServerInfo? existing)
    {
        var d = new Dialog(existing == null ? L.T("win.servers.add") : L.T("win.servers.edit"), 500);
        var name = new Field(existing?.Name ?? "", L.T("win.servers.namePh"));
        var url = new Field(existing?.Url ?? "", "https://lemi.example.com");
        var colors = new[] { "", "#d44c47", "#d9730d", "#cb912f", "#448361", "#337ea9", "#9065b0", "#c14c8a" };
        var color = existing?.Color ?? "";
        var swatches = new StackPanel { Orientation = Orientation.Horizontal };
        void RenderSwatches()
        {
            swatches.Children.Clear();
            foreach (var c in colors)
            {
                var cc = c;
                var b = new Btn { Width = 22, Height = 22, CornerRadius = new CornerRadius(11), Margin = new Thickness(0, 0, 8, 0), BorderThickness = new Thickness(2), NormalKey = null, HoverKey = null, PressedKey = null };
                if (c.Length > 0) b.Background = Theme.BrushOf(Colors2.Parse(c));
                else b.SetResourceReference(Border.BackgroundProperty, TK.Hover);
                b.SetResourceReference(Border.BorderBrushProperty, color == c ? TK.Text : TK.Border);
                b.Click += () => { color = cc; RenderSwatches(); };
                swatches.Children.Add(b);
            }
        }
        RenderSwatches();
        var trustBox = new Border();
        d.SetBody(K.Col(0,
            K.FormRow(L.T("common.name"), name, null, 90),
            K.FormRow(L.T("win.servers.url"), url, L.T("win.servers.urlHelp"), 90),
            existing != null ? K.FormRow(L.T("conn.color"), swatches, null, 90) : null,
            trustBox));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        Btn? ok = null;
        ok = d.AddButton(existing == null ? L.T("common.add") : L.T("common.save"), () => Ui.Run(async () =>
        {
            ok!.IsEnabled = false;
            d.ClearError();
            try
            {
                if (existing == null)
                {
                    var r = await Core.Obj("servers.add", Json.O("name", name.Text.Trim(), "url", url.Text.Trim()));
                    await AppState.RefreshServers();
                    d.Accept();
                    var s = AppState.Server(r.ObjOrEmpty("server").Str("id"));
                    if (s != null && s.State != "connected") Login(s);
                }
                else
                {
                    await Core.Call("servers.update", Json.O("id", existing.Id, "name", name.Text.Trim(), "url", url.Text.Trim(), "color", color));
                    await AppState.RefreshServers();
                    d.Accept();
                }
            }
            catch (CoreError e) when (e.Code == "tls_untrusted")
            {
                ShowTrust(trustBox, e.Extra ?? new JObj(), url.Text.Trim(), existing?.Id, () => ok!.PerformClick());
            }
            catch (CoreError e) when (e.Code.StartsWith("http_3", StringComparison.Ordinal) && e.Extra?.Str("location") is { Length: > 0 } loc)
            {
                // 服务器跳转（例如 http 跳到 https）：核心不跟随，界面给出跳转地址让用户改用
                d.ShowError(L.T("win.servers.redirect", "url", loc));
                if (Uri.TryCreate(loc, UriKind.Absolute, out var u)) url.Text = u.GetLeftPart(UriPartial.Authority);
            }
            catch (Exception e) { d.ShowError(e); }
            finally { ok!.IsEnabled = true; }
        }), BtnKind.Primary);
        d.Loaded += (_, _) => (existing == null ? url : name).FocusInput();
        d.ShowModal();
    }

    /// <summary>证书不受信任：显示指纹，用户核对后固定这张证书</summary>
    private static void ShowTrust(Border host, JObj extra, string url, string? id, Action retry)
    {
        var fp = extra.Str("fingerprint");
        var trust = K.Button(L.T("tls.trust"), () => Ui.Run(async () =>
        {
            try
            {
                var p = Json.O("url", url, "fingerprint", fp);
                if (id != null) p["id"] = id;
                await Core.Call("servers.trust", p);
                host.Child = null;
                retry();
            }
            catch (Exception e) { Toast.Error(e); }
        }), "shield", BtnKind.Danger);
        host.Child = TrustCard(extra, trust);
        host.Margin = new Thickness(0, 6, 0, 0);
    }

    /// <summary>证书信息卡片（不受信任 / 变了）</summary>
    private static FrameworkElement TrustCard(JObj extra, FrameworkElement action)
    {
        var changed = extra.Bool("changed");
        FrameworkElement Line(string k, string v) => K.Row(10, K.Width(K.Text(k, 12, TK.Text3), 100), K.Grow(K.Selectable(v, 12, TK.Text, mono: true)));
        return K.Box(K.Col(8,
                K.Row(8, K.Icon("warning", 16, changed ? TK.Danger : TK.Warning), K.Grow(K.Text(changed ? L.T("tls.changed_title") : L.T("tls.untrusted_title"), 12.5, TK.Text, FontWeights.SemiBold, wrap: true))),
                K.Text(changed ? L.T("tls.changed_desc") : L.T("tls.untrusted_desc"), 12, TK.Text2, wrap: true),
                Line(L.T("tls.fingerprint"), extra.Str("fingerprint")),
                changed && extra.Str("pinned").Length > 0 ? Line(L.T("tls.pinned"), extra.Str("pinned")) : null,
                Line(L.T("tls.subject"), extra.Str("subject")), Line(L.T("tls.issuer"), extra.Str("issuer")),
                Line(L.T("tls.not_after"), extra.Has("not_after") ? Fmt.Time(extra.Num("not_after")) : ""),
                K.Left(action)),
            changed ? TK.DangerSoft : TK.WarningSoft, 6, null, new Thickness(12));
    }

    /// <summary>已固定的证书变了（服务器状态 error + tls_untrusted + changed）：核对后确认新指纹，连接自动恢复</summary>
    public static void CertChanged(ServerInfo s)
    {
        if (Dialog.Suppress || !Open.Add(s.Id + "/tls")) return;
        try
        {
            var d = new Dialog(L.T("tls.changed_title"), 520);
            var extra = s.ErrorExtra;
            d.SetBody(TrustCard(extra, K.Button(L.T("tls.trust"), () => Ui.Run(async () =>
            {
                try
                {
                    await Core.Call("servers.trust", Json.O("id", s.Id, "url", s.Url, "fingerprint", extra.Str("fingerprint")));
                    d.Accept();
                    await AppState.RefreshServers();
                }
                catch (Exception e) { d.ShowError(e); }
            }), "shield", BtnKind.Danger)));
            d.AddButton(L.T("common.cancel"), d.Cancel);
            d.ShowModal();
        }
        finally { Open.Remove(s.Id + "/tls"); }
    }

    // ================= 登录状态机 =================

    private static readonly HashSet<string> Open = new();

    public static void Login(ServerInfo s)
    {
        if (Dialog.Suppress || !Open.Add(s.Id)) return;
        try { new LoginDialog(s).ShowModal(); }
        finally { Open.Remove(s.Id); }
    }

    internal sealed class LoginDialog : Dialog
    {
        private readonly ServerInfo s;
        private string stage = "login";
        private readonly Border host = new();
        private readonly Btn ok;
        private Func<Task>? submit;

        public LoginDialog(ServerInfo s) : base(L.T("server.login_title", "name", s.DisplayLabel), 440)
        {
            this.s = s;
            SetBody(host);
            AddButton(L.T("common.cancel"), Cancel);
            ok = AddButton(L.T("auth.login"), () => Ui.Run(Submit), BtnKind.Primary);
            // 登录做到一半关掉过登录框的，按服务器状态里的 stage 接着显示对应的一步（§3）
            stage = s.State == "auth_required" && s.Stage.Length > 0 ? s.Stage : "login";
            if (stage == "totp_setup") Loaded += (_, _) => Ui.Run(() => Next("totp_setup"));
            else Render();
        }

        private async Task Submit()
        {
            if (submit == null) return;
            ok.IsEnabled = false;
            ClearError();
            try { await submit(); }
            catch (Exception e) { ShowError(e); }
            finally { ok.IsEnabled = true; }
        }

        private async Task Next(string st)
        {
            stage = st;
            if (st == "done")
            {
                await AppState.RefreshServers();
                Accept();
                return;
            }
            if (st == "totp_setup")
            {
                var r = await Core.Obj("servers.totp_setup", Json.O("id", s.Id));
                RenderSetup(r);
                return;
            }
            Render();
        }

        private void Render()
        {
            switch (stage)
            {
                case "totp":
                {
                    var code = new Field("", L.T("auth.code"), mono: true, fontSize: 15);
                    code.Submitted += () => ok.PerformClick();
                    host.Child = K.Col(10, K.Text(L.T("auth.mfaHint"), 12.5, TK.Text2, wrap: true), code);
                    Heading = L.T("auth.mfaTitle");
                    SetOk(L.T("auth.verify"));
                    submit = async () =>
                    {
                        var r = await Core.Obj("servers.totp", Json.O("id", s.Id, "code", code.Text.Trim()));
                        await Next(r.Str("stage", "done"));
                    };
                    Loaded += (_, _) => code.FocusInput();
                    code.Loaded += (_, _) => code.FocusInput();
                    break;
                }
                case "must_change_password":
                {
                    var old = new PasswordField(L.T("auth.passwordCurrent"));
                    var pw = new PasswordField(L.T("auth.passwordNew"));
                    var pw2 = new PasswordField(L.T("auth.passwordConfirm"));
                    host.Child = K.Col(10, K.Text(L.T("auth.mustChange"), 12.5, TK.Text2, wrap: true), old, pw, pw2, K.Faint(L.T("auth.passwordHint"), 11.5, true));
                    Heading = L.T("auth.changePasswordTitle");
                    SetOk(L.T("common.save"));
                    submit = async () =>
                    {
                        if (pw.Password != pw2.Password) throw new InvalidOperationException(L.T("auth.passwordMismatch"));
                        var r = await Core.Obj("servers.change_password", Json.O("id", s.Id, "old", old.Password, "new", pw.Password));
                        await Next(r.Str("stage", "done"));
                    };
                    old.Loaded += (_, _) => old.FocusInput();
                    break;
                }
                default:
                {
                    var user = new Field(s.RecentUsername.Length > 0 ? s.RecentUsername : s.Username.Length > 0 && s.Username != "local" ? s.Username : "", L.T("auth.username"));
                    var pwd = new PasswordField(L.T("auth.password"));
                    pwd.Submitted += () => ok.PerformClick();
                    host.Child = K.Col(10,
                        K.Row(8, K.Icon("server", 15, TK.Text2), K.Grow(K.Text(s.Url, 12, TK.Text2))),
                        s.State == "auth_required" && s.Error.Length > 0 ? K.Text(s.Error, 12, TK.Warning, wrap: true) : null,
                        user, pwd);
                    SetOk(L.T("auth.login"));
                    submit = async () =>
                    {
                        var r = await Core.Obj("servers.login", Json.O("id", s.Id, "username", user.Text.Trim(), "password", pwd.Password));
                        await Next(r.Str("stage", "done"));
                    };
                    (user.Text.Length > 0 ? (FrameworkElement)pwd : user).Loaded += (_, _) => { if (user.Text.Length > 0) pwd.FocusInput(); else user.FocusInput(); };
                    break;
                }
            }
        }

        /// <summary>首次登录必须绑定两步验证：核心给二维码位图，扫码后输入动态码，显示恢复码</summary>
        private void RenderSetup(JObj r)
        {
            Heading = L.T("auth.totpTitle");
            var code = new Field("", L.T("auth.code"), mono: true, fontSize: 15);
            code.Submitted += () => ok.PerformClick();
            var secret = K.Selectable(r.Str("secret"), 12, TK.Text2, mono: true);
            var qr = r.Obj("qr") is { } q ? QrImage(q, 176) : null;
            host.Child = K.Col(12,
                K.Text(L.T("auth.totpRequired"), 12.5, TK.Text2, wrap: true),
                qr == null ? null : K.Center(K.Box(qr, null, 6, TK.Border, new Thickness(8))),
                K.Row(6, K.Faint(L.T("auth.totpManual"), 11.5), K.Grow(secret)),
                code);
            SetOk(L.T("auth.totpBind"));
            submit = async () =>
            {
                var res = await Core.Obj("servers.totp_confirm", Json.O("id", s.Id, "code", code.Text.Trim()));
                var codes = res.Strs("recovery_codes");
                if (codes.Count > 0) ShowRecovery(codes, res.Str("stage", "done"));
                else await Next(res.Str("stage", "done"));
            };
            code.Loaded += (_, _) => code.FocusInput();
        }

        private void ShowRecovery(List<string> codes, string nextStage)
        {
            Heading = L.T("auth.recoveryTitle");
            host.Child = RecoveryCodes(codes);
            SetOk(L.T("auth.recoverySaved"));
            submit = () => Next(nextStage);
        }

        private void SetOk(string text)
        {
            if (ok.Child is TextBlock t) t.Text = text;
        }
    }

    public static FrameworkElement RecoveryCodes(List<string> codes)
    {
        var text = string.Join("\n", codes);
        var grid = new UniformGrid2(2);
        foreach (var c in codes) grid.Children.Add(K.Margin(K.Text(c, 13, TK.Text, mono: true), 4, 3, 4, 3));
        return K.Col(10, K.Text(L.T("auth.recoveryHint"), 12.5, TK.Text2, wrap: true), K.Box(grid, TK.CodeBg, 6, null, new Thickness(12, 8, 12, 8)),
            K.Left(K.Button(L.T("common.copy"), () => { if (Clipboard2.SetText(text)) Toast.Success(L.T("common.copied")); }, "copy")));
    }

    /// <summary>二维码位图（核心给 {size, bits}：按行从左到右、从上到下每格一位，1 为黑）：四周留 4 格空白，最近邻放大</summary>
    public static Image QrImage(JObj qr, double px)
    {
        var n = qr.Int("size");
        var bits = Convert.FromBase64String(qr.Str("bits"));
        const int quiet = 4;
        var dim = n + quiet * 2;
        var stride = (dim + 7) / 8;
        var pixels = new byte[stride * dim];
        // Indexed1：0 黑 1 白；先全部置白
        for (var i = 0; i < pixels.Length; i++) pixels[i] = 0xFF;
        for (var y = 0; y < n; y++)
            for (var x = 0; x < n; x++)
            {
                var bit = y * n + x;
                var black = (bits[bit >> 3] >> (7 - (bit & 7)) & 1) == 1;
                if (!black) continue;
                var px2 = x + quiet;
                var py = y + quiet;
                pixels[py * stride + (px2 >> 3)] &= (byte)~(0x80 >> (px2 & 7));
            }
        var palette = new BitmapPalette(new List<Color> { Colors.Black, Colors.White });
        var bmp = BitmapSource.Create(dim, dim, 96, 96, PixelFormats.Indexed1, palette, pixels, stride);
        bmp.Freeze();
        var img = new Image { Source = bmp, Width = px, Height = px, Stretch = Stretch.Fill };
        RenderOptions.SetBitmapScalingMode(img, BitmapScalingMode.NearestNeighbor);
        return img;
    }

    // ================= 其他操作 =================

    public static async Task Logout(ServerInfo s)
    {
        if (!Dialogs.Confirm(L.T("auth.logout"), L.T("win.servers.logoutHint", "name", s.DisplayLabel), L.T("auth.logout"))) return;
        try
        {
            await Core.Call("servers.logout", Json.O("id", s.Id));
            await AppState.RefreshServers();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    public static async Task Remove(ServerInfo s)
    {
        if (!Dialogs.Confirm(L.T("win.servers.remove"), L.T("win.servers.removeHint", "name", s.DisplayLabel), L.T("common.remove"), true)) return;
        try
        {
            await Core.Call("servers.remove", Json.O("id", s.Id));
            foreach (var t in Workbench.Current!.Tabs.Where(t => t.ServerId == s.Id).ToList()) Workbench.Current.Close(t, true);
            await AppState.RefreshServers();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    public static async Task Reconnect(ServerInfo s)
    {
        try { await Core.Call("servers.reconnect", Json.O("id", s.Id)); }
        catch (Exception e) { Toast.Error(e); }
    }

    public static async Task Reorder(ServerInfo moving, ServerInfo before)
    {
        var ids = AppState.Servers.Select(x => x.Id).Where(x => x != moving.Id).ToList();
        var at = ids.IndexOf(before.Id);
        ids.Insert(Math.Max(0, at), moving.Id);
        // 本机永远第一个
        ids.Remove("local");
        ids.Insert(0, "local");
        try
        {
            await Core.Call("servers.reorder", Json.O("ids", Json.A(ids)));
            await AppState.RefreshServers();
        }
        catch (Exception e) { Toast.Error(e); }
    }
}
