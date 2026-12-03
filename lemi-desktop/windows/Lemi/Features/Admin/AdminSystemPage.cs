using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 系统设置（网页版 settings/AdminSystemPage）：安全策略、连接目标网络策略、查询与 AI 限制，保存需要验证身份（re-auth）；
/// 保存时把服务端给的整份设置原样带回（界面不认识的字段不丢）。
/// 另有「服务器信息」（网页版实例管理里「关于」页的内容，/admin/system）；远程服务器在这里检查与执行在线升级（/admin/update），
/// 本机不显示升级（desktop.md §11.2：原生客户端的内核随客户端一起升级）。
/// </summary>
internal sealed class AdminSystemPage : AdminPage
{
    private static readonly string[] Toggles = { "require_member_totp", "users_can_create_workspace", "allow_public_share", "allow_ai_full_access", "allow_private_egress" };
    private static readonly string[] SessionNums = { "session_idle_hours", "session_max_days", "audit_retention_days" };
    private static readonly string[] LimitNums = { "query_timeout_sec", "max_result_rows", "agent_timeout_sec", "agent_max_steps", "agent_preview_rows" };
    private const double LabelWidth = 200;

    /// <summary>服务端当前的系统设置</summary>
    private JObj sys = new();
    /// <summary>/admin/system（版本、平台、启动时间……）；取不到时为空</summary>
    private JObj info = new();
    /// <summary>/admin/update（只有远程服务器取）</summary>
    private JObj? update;
    private readonly Dictionary<string, ToggleSwitch> toggles = new();
    private readonly Dictionary<string, Field> nums = new();
    private Field? allow, deny;
    private readonly AdminNotice saveNotice = new();
    private readonly AdminNotice updateNotice = new();
    private readonly Region infoView;
    private DispatcherTimer? poll;
    private DateTime pollSince;
    private bool polling, checking;

    public AdminSystemPage(SettingsWindow w) : base(w)
    {
        infoView = new Region(InfoSection, immediate: false);
        Unloaded += (_, _) => StopPoll();
    }

    protected override async Task Load()
    {
        var tSys = Core.Get(S.Id, "/admin/settings");
        var tInfo = Quiet(Core.Get(S.Id, "/admin/system"));
        var tUpdate = S.IsLocal ? Task.FromResult<JObj?>(null) : Quiet(Core.Get(S.Id, "/admin/update"));
        sys = await tSys;
        info = await tInfo ?? new JObj();
        update = await tUpdate;
        SyncPoll();
    }

    private static async Task<JObj?> Quiet(Task<JObj> t)
    {
        try { return await t; }
        catch { return null; }
    }

    protected override UIElement Build()
    {
        toggles.Clear();
        nums.Clear();
        var switches = K.Col(10);
        foreach (var k in Toggles)
        {
            var t = new ToggleSwitch(sys.Bool(k));
            toggles[k] = t;
            AutomationProperties2.SetName(t, L.T("settings.sys." + k));
            var label = K.Text(L.T("settings.sys." + k), 12.5);
            label.Cursor = Cursors.Hand;
            label.MouseLeftButtonUp += (_, _) => t.IsOn = !t.IsOn;
            switches.Children.Add(K.Row(8, t, label, K.Info(L.T("settings.sysHelp." + k))));
        }
        allow = new Field(string.Join("\n", sys.Strs("conn_allow")), "10.0.0.0/8\n192.168.0.0/16", mono: true, multiline: true);
        deny = new Field(string.Join("\n", sys.Strs("conn_deny")), "127.0.0.0/8", mono: true, multiline: true);
        var nets = new Grid();
        nets.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        nets.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(16) });
        nets.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var allowBox = AdminUi.Stacked(L.T("settings.connAllow"), K.Height(allow, 92));
        var denyBox = AdminUi.Stacked(L.T("settings.connDeny"), K.Height(deny, 92));
        Grid.SetColumn(denyBox, 2);
        nets.Children.Add(allowBox);
        nets.Children.Add(denyBox);
        Btn? save = null;
        save = K.Primary(L.T("common.save"), () => Ui.Run(() => AdminUi.Busy(save!, Save)));
        infoView.Refresh();
        return K.Col(0,
            AdminUi.Section(L.T("settings.securityPolicy"), null, switches, K.Gap(4), K.Col(0, SessionNums.Select(NumRow))),
            AdminUi.Section(L.T("settings.networkPolicy"), L.T("settings.networkPolicyHint"), nets),
            AdminUi.Section(L.T("settings.queryLimits"), null, K.Col(0, LimitNums.Select(NumRow))),
            K.Margin(K.Row(10, save, K.Grow(saveNotice)), 0, 0, 0, 26),
            infoView);
    }

    private UIElement NumRow(string key)
    {
        var f = new Field(sys.Has(key) ? AdminUi.Num(sys.Num(key)) : "");
        nums[key] = f;
        return K.FormRow(L.T("settings.sys." + key), K.Left(K.Width(f, 120)), null, LabelWidth);
    }

    private async Task Save()
    {
        saveNotice.Clear();
        var body = sys.Clone();
        foreach (var kv in toggles) body[kv.Key] = kv.Value.IsOn;
        foreach (var kv in nums)
        {
            if (AdminUi.Whole(kv.Value.Text) is not { } n)
            {
                saveNotice.Error(L.T("win.admin.badNumber", "name", L.T("settings.sys." + kv.Key)));
                kv.Value.FocusInput();
                return;
            }
            body[kv.Key] = n;
        }
        body["conn_allow"] = Json.A(Cidrs(allow?.Text ?? ""));
        body["conn_deny"] = Json.A(Cidrs(deny?.Text ?? ""));
        try
        {
            sys = await Dialogs.WithReauth(S.Id, () => Core.Put(S.Id, "/admin/settings", body));
            // bootstrap 里的 system（报告公开链接、AI 完全放开等开关）随之变化
            try { await AppState.RefreshServers(); }
            catch { }
            Rebuild();
            saveNotice.Success(L.T("common.saved"));
        }
        catch (Exception e) { saveNotice.Error(e); }
    }

    /// <summary>网段列表：按空白（换行、空格）切开，同网页版</summary>
    private static IEnumerable<string> Cidrs(string text) => text.Split(new[] { ' ', '\t', '\r', '\n' }, StringSplitOptions.RemoveEmptyEntries);

    // ---------- 服务器信息与在线升级 ----------

    private UIElement? InfoSection()
    {
        if (info.Count == 0 && update == null) return null;
        FrameworkElement Line(string label, string value, bool mono = false) => K.FormRow(label, AdminUi.Selectable(value, 12, TK.Text, mono), null, LabelWidth);
        var rows = new List<UIElement?>();
        if (info.Count > 0)
        {
            rows.Add(Line(L.T("settings.version"), (info.Str("version") + " " + info.Str("commit")).Trim(), true));
            rows.Add(Line(L.T("settings.platform"), info.Str("os") + "/" + info.Str("arch") + " · " + info.Str("go") + (info.Bool("in_docker") ? " · Docker" : ""), true));
            rows.Add(Line(L.T("settings.started"), AdminUi.Stamp(info.Num("started_at"))));
            rows.Add(Line(L.T("settings.dataDir"), info.Str("data_dir"), true));
            // 本机内核的监听设置在「对外服务」里，这里的值没有意义
            if (!S.IsLocal) rows.Add(Line(L.T("settings.listen"), info.Str("listen") + " · TLS " + info.Str("tls"), true));
            rows.Add(Line(L.T("settings.memory"), AdminUi.Num(info.Num("heap_mb")) + " MB · " + AdminUi.Num(info.Num("goroutines")) + " goroutines"));
        }
        if (!S.IsLocal && update != null) rows.AddRange(UpdateRows(update));
        return AdminUi.Section(L.T("win.admin.serverInfo"), null, rows.ToArray());
    }

    private IEnumerable<UIElement?> UpdateRows(JObj u)
    {
        var latest = u.Obj("latest");
        var job = u.ObjOrEmpty("job");
        var state = job.Str("state", "idle");
        var busy = state is "running" or "restarting";
        var available = u.Bool("available") && latest != null;
        Btn? check = null;
        check = K.Button(L.T("win.admin.updateCheck"), () => Ui.Run(() => AdminUi.Busy(check!, Check)), "refresh");
        check.IsEnabled = !busy && !checking;
        UIElement status = latest == null
            ? K.Faint(L.T("win.admin.updateNotChecked"), 12)
            : K.Row(8, K.Text(latest.Str("version"), 12, TK.Text, mono: true),
                available ? K.Badge(L.T("win.admin.updateNew"), TK.Accent, TK.AccentSoft) : K.Faint(L.T("win.admin.updateNone"), 12),
                latest.Str("url").Length > 0 ? K.Link(L.T("win.admin.updateNotes"), () => MainWindow.OpenUrl(latest.Str("url"))) : null);
        yield return K.FormRow(L.T("win.admin.updateLatest"), K.Row(10, status, K.Spacer(), check), L.T("win.admin.updateHelp"), LabelWidth);
        var more = new List<UIElement?>();
        if (u.Str("check_error").Length > 0) more.Add(K.Error(L.T("win.admin.updateCheckFailed", "error", u.Str("check_error"))));
        if (available && !busy)
        {
            var version = latest!.Str("version");
            if (u.Bool("can_auto_update"))
            {
                Btn? go = null;
                go = K.Primary(L.T("win.admin.updateTo", "version", version), () => Ui.Run(() => AdminUi.Busy(go!, () => Upgrade(version))), "download");
                more.Add(K.Left(go));
            }
            else more.Add(K.Text(ManualReason(u), 12, TK.Text2, wrap: true));
        }
        if (state == "running") more.Add(K.Row(8, K.Spin(14), K.Text(L.T("win.admin.updateRunning", "version", job.Str("to")), 12, TK.Text2)));
        else if (state == "restarting") more.Add(K.Row(8, K.Spin(14), K.Text(L.T("win.admin.updateRestarting"), 12, TK.Text2)));
        else if (state == "failed") more.Add(K.Error(L.T("win.admin.updateFailed", "error", job.Str("error"))));
        more.Add(updateNotice);
        // K.Col 会先把常驻的 updateNotice 从上一次的父元素上摘下来
        yield return K.FormRow("", K.Col(8, more.ToArray()), null, LabelWidth);
    }

    /// <summary>不能在线升级的原因：已知原因用本地文案，其余用服务端给的说明</summary>
    private static string ManualReason(JObj u)
    {
        var key = "win.admin.updateManual." + u.Str("reason");
        return u.Str("reason").Length > 0 && L.Has(key) ? L.T(key, "error", u.Str("reason_text"), "platform", u.Str("platform")) : u.Str("reason_text");
    }

    private async Task Check()
    {
        updateNotice.Clear();
        checking = true;
        try { update = await Core.Get(S.Id, "/admin/update", Json.O("refresh", "1")); }
        catch (Exception e) { updateNotice.Error(e); }
        finally { checking = false; }
        infoView.Refresh();
        SyncPoll();
    }

    private async Task Upgrade(string version)
    {
        var title = L.T("win.admin.updateTo", "version", version);
        if (!Dialogs.Confirm(title, L.T("win.admin.updateConfirm", "version", version), title, true)) return;
        updateNotice.Clear();
        try
        {
            var r = await Dialogs.WithReauth(S.Id, () => Core.Post(S.Id, "/admin/update", Json.O("version", version)));
            if (update != null && r.Obj("job") is { } job) update["job"] = job;
        }
        catch (Exception e) { updateNotice.Error(e); }
        infoView.Refresh();
        SyncPoll();
    }

    /// <summary>升级进行中（下载安装、重启）每 3 秒看一次状态；服务器重启期间连不上就接着等，最多 10 分钟</summary>
    private void SyncPoll()
    {
        var state = update?.ObjOrEmpty("job").Str("state") ?? "";
        if (state is "running" or "restarting")
        {
            if (poll != null) return;
            pollSince = DateTime.UtcNow;
            poll = Ui.Every(3000, () => Ui.Run(Poll));
        }
        else StopPoll();
    }

    private void StopPoll()
    {
        poll?.Stop();
        poll = null;
    }

    private async Task Poll()
    {
        if (polling || poll == null) return;
        if ((DateTime.UtcNow - pollSince).TotalMinutes > 10)
        {
            StopPoll();
            return;
        }
        polling = true;
        try
        {
            var target = update?.ObjOrEmpty("job").Str("to") ?? "";
            var r = await Core.Get(S.Id, "/admin/update");
            update = r;
            // 重启后是新进程：任务回到 idle，当前版本变成目标版本
            if (r.ObjOrEmpty("job").Str("state", "idle") == "idle" && target.Length > 0 && r.Str("current") == target)
            {
                updateNotice.Success(L.T("win.admin.updateDone", "version", target));
                if (await Quiet(Core.Get(S.Id, "/admin/system")) is { } fresh) info = fresh;
                Ui.Run(AppState.RefreshServers);
            }
            infoView.Refresh();
            SyncPoll();
        }
        catch
        {
            // 服务器正在重启：下一轮再看
        }
        finally { polling = false; }
    }
}
