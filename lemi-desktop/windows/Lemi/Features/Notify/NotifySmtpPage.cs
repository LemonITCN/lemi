using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 设置 → 系统邮件服务器（实例管理员，网页版 notify/SmtpPage.vue，spec §23.4）：主机、端口、加密方式、发件人、用户名、口令（只写不读）；
/// 保存要二次验证（re-auth）；清空设置；发测试邮件（表单填了主机时用表单内容测试，口令留空沿用已保存的）。
/// </summary>
internal sealed class NotifySmtpPage : Border
{
    private readonly ServerInfo server;
    private readonly Region view;
    private bool loaded, configured, passSet, busy, testing;
    private string loadError = "";
    private readonly Field host = new("", "smtp.example.com");
    private readonly Field port = new("", "465") { Width = 110 };
    private readonly Field from = new("", "Lemi <noreply@example.com>");
    private readonly Field user = new("", "");
    private readonly PasswordField pass = new("");
    private readonly Field to = new("", L.T("notify.smtpTestToPh"));
    private string tls = "ssl";
    private Btn? saveBtn, testBtn;

    public static FrameworkElement Create(SettingsWindow w)
    {
        var s = w.CurrentServer;
        if (s == null || !s.Connected) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        return new NotifySmtpPage(s);
    }

    private NotifySmtpPage(ServerInfo server)
    {
        this.server = server;
        view = new Region(Build);
        Child = view;
        // 只更新按钮可用状态（重建整页会让正在输入的框失去焦点）
        host.Changed += _ => UpdateButtons();
        to.Submitted += () => Ui.Run(Test);
        Ui.Run(Load);
    }

    private void Fill(JObj v)
    {
        configured = v.Bool("configured");
        passSet = v.Strs("secrets_set").Contains("password");
        host.Text = v.Str("host");
        port.Text = v.Num("port") > 0 ? Json.FormatNumber(v.Num("port")) : "";
        tls = v.Str("tls").Length > 0 ? v.Str("tls") : "ssl";
        user.Text = v.Str("username");
        pass.Password = "";
        from.Text = v.Str("from");
    }

    private async Task Load()
    {
        try
        {
            Fill(await Core.Get(server.Id, "/admin/smtp"));
            loadError = "";
        }
        catch (Exception e) { loadError = Errors.Text(e); }
        loaded = true;
        view.Refresh();
    }

    private UIElement Build()
    {
        if (!loaded) return K.Left(K.Spin(16));
        if (loadError.Length > 0) return K.Col(6, K.Error(loadError), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(Load))));
        pass.Placeholder = passSet ? L.T("notify.secretKept") : "";
        var tlsBox = K.Combo(new[] { ("ssl", L.T("notify.tls.ssl")), ("starttls", L.T("notify.tls.starttls")), ("none", L.T("notify.tls.none")) }, tls, v => tls = v, 300);
        var status = K.Row(6,
            configured ? K.Badge(L.T("common.enabled"), TK.Success, TK.Hover) : K.Badge(L.T("notify.smtpNotSet")),
            K.Info(L.T("notify.smtpIntro")));
        var save = K.Primary(L.T("common.save"), () => Ui.Run(Save));
        saveBtn = save;
        var actions = K.Row(8, save, configured ? K.Button(L.T("notify.smtpClear"), () => Ui.Run(ClearAll), kind: BtnKind.Ghost) : null);
        actions.HorizontalAlignment = HorizontalAlignment.Left;
        actions.Margin = new Thickness(0, 6, 0, 0);
        var settings = K.Col(0,
            K.Margin(status, 0, 0, 0, 14),
            K.FormRow(L.T("notify.smtpHost"), K.Left(K.Width(host, 320)), labelWidth: 110),
            K.FormRow(L.T("notify.smtpPort"), K.Left(port), labelWidth: 110),
            K.FormRow(L.T("notify.smtpTls"), K.Left(tlsBox), labelWidth: 110),
            K.FormRow(L.T("notify.smtpFrom"), K.Left(K.Width(from, 320)), labelWidth: 110),
            K.FormRow(L.T("notify.smtpUser"), K.Left(K.Width(user, 320)), labelWidth: 110),
            K.FormRow(L.T("notify.smtpPass"), K.Left(K.Width(pass, 320)), labelWidth: 110),
            actions);
        settings.Margin = new Thickness(0, 0, 0, 26);
        var test = K.Button(L.T("notify.smtpTest"), () => Ui.Run(Test), "send");
        testBtn = test;
        UpdateButtons();
        var testRow = K.Row(8, K.Width(to, 340), test);
        testRow.HorizontalAlignment = HorizontalAlignment.Left;
        var testSection = K.Col(10,
            K.Row(4, K.Semi(L.T("notify.smtpTest"), 13), K.Info(L.T("notify.personal"))),
            K.FormRow(L.T("notify.smtpTestTo"), testRow, labelWidth: 110));
        return K.Col(0, settings, testSection);
    }

    /// <summary>按钮的可用状态与进行中的转圈（只改按钮，不重排整页：正在输入的框不会失去焦点）</summary>
    private void UpdateButtons()
    {
        var hasHost = host.Text.Trim().Length > 0;
        if (saveBtn != null)
        {
            saveBtn.IsEnabled = hasHost && !busy;
            saveBtn.Child = busy ? K.Row(6, K.Spin(12), K.Label(L.T("common.save"), 12, FontWeights.SemiBold)) : K.Label(L.T("common.save"), 12, FontWeights.SemiBold);
        }
        if (testBtn != null)
        {
            testBtn.IsEnabled = (configured || hasHost) && !testing;
            testBtn.Child = K.Row(6, testing ? K.Spin(12) : K.Icon("send", 14), K.Label(L.T("notify.smtpTest")));
        }
    }

    private JObj Body() => Json.O("host", host.Text.Trim(), "port", int.TryParse(port.Text.Trim(), out var p) ? p : 0, "tls", tls,
        "username", user.Text.Trim(), "password", pass.Password, "from", from.Text.Trim());

    private async Task Save()
    {
        if (busy || host.Text.Trim().Length == 0) return;
        busy = true;
        UpdateButtons();
        var ok = false;
        try
        {
            await Dialogs.WithReauth(server.Id, () => Core.Put(server.Id, "/admin/smtp", Body()));
            Fill(await Core.Get(server.Id, "/admin/smtp"));
            Toast.Success(L.T("common.saved"));
            ok = true;
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            busy = false;
            // 保存成功后状态（已启用、口令已设置）变了才重排；失败只恢复按钮
            if (ok) view.Refresh();
            else UpdateButtons();
        }
    }

    private async Task ClearAll()
    {
        if (!Dialogs.Confirm(L.T("notify.smtpClear"), L.T("notify.smtpClearConfirm"), L.T("notify.smtpClear"), true)) return;
        try
        {
            await Dialogs.WithReauth(server.Id, () => Core.Put(server.Id, "/admin/smtp", Json.O("host", "")));
            Fill(await Core.Get(server.Id, "/admin/smtp"));
        }
        catch (Exception e) { Toast.Error(e); }
        view.Refresh();
    }

    private async Task Test()
    {
        if (testing || !configured && host.Text.Trim().Length == 0) return;
        testing = true;
        UpdateButtons();
        try
        {
            // 表单填了主机时用表单内容测试（口令留空沿用已保存的）
            var body = Json.O("to", to.Text.Trim());
            if (host.Text.Trim().Length > 0) body["config"] = Body();
            await Core.Post(server.Id, "/admin/smtp/test", body);
            Toast.Success(L.T("notify.smtpSent"));
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            testing = false;
            UpdateButtons();
        }
    }
}
