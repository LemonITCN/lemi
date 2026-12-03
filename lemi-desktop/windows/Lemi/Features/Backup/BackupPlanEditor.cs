using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建 / 编辑备份计划（网页版 PlanEditor.vue）：连接、方式（按 GET /backups/methods 的驱动方式；不可用时显示原因与警告，说明按驱动）、
/// 范围（接口说能选库时选库、模式或逻辑库，显示名按驱动）、压缩与级别、加密（备份密码只写不读）、存储目标（可以就地新建）、执行时间、保留、
/// 还原校验（接口说需要时选本驱动在空间里共用的校验连接）、成功 / 失败通知。修改要空间管理员。
/// 输入框、计划编辑器等控件常驻，局部区域按需重画，不会丢掉正在输入的内容。
/// </summary>
internal sealed class BackupPlanEditor : Dialog
{
    private readonly BackupData data;
    private readonly JObj? plan;
    private readonly Action saved;

    // 表单状态（字段与网页版一一对应）
    private string connId, method, compression;
    private List<JObj> methods = new();
    private bool methodsLoading, dbsLoading, allDbs, encrypt, afterBackup, enabled, saving;
    private List<string> dbs, dbChoices = new(), targets;
    private int level;
    private readonly JObj spec, verifySpec, retention;
    private string verifyConn = "", verifyConnOrig = "";
    /// <summary>空间备份设置里各驱动的校验连接（打开时取一次，保存后更新）</summary>
    private BackupVerifyConns verifySettings = new();
    /// <summary>连接的方式信息：0 读取中、1 已取到、2 取失败（取到之前不显示范围与校验连接，也不能保存，免得按错的范围保存）</summary>
    private int infoState;
    /// <summary>GET /backups/methods：计划能否选库（MySQL 的库、PostgreSQL 的模式、MongoDB 的库、Redis 的逻辑库）、校验是否需要校验连接（SQLite 不需要）</summary>
    private bool selectDbs, needVerifyConn;
    private int infoSeq;

    // 常驻控件
    private readonly Field nameBox;
    private readonly PasswordField pass1 = new(), pass2 = new();
    private readonly TextBlock passErrorText = K.Error("");
    private readonly ToggleSwitch encryptSwitch, enabledSwitch;
    private readonly CheckBox afterBox;
    private readonly BackupScheduleEditor schedule, verifySchedule;
    private readonly BackupChannelPicker notifyOk, notifyFail;
    private readonly Region connRow, detail, methodsView, scopeView, compressionView, passView, targetsView, retentionView, verifyHead, verifyConnView;
    private readonly Btn saveBtn;

    public static void Open(BackupData data, JObj? plan, string connectionId, DependencyObject? anchor, Action saved)
    {
        var d = new BackupPlanEditor(data, plan, connectionId, saved);
        BackupUi.OwnTo(d, anchor);
        d.ShowModal();
    }

    private BackupPlanEditor(BackupData data, JObj? plan, string connectionId, Action saved)
        : base(plan == null ? L.T("backup.newPlan") : L.T("backup.editPlan"), 800, 700, resizable: true)
    {
        this.data = data;
        this.plan = plan;
        this.saved = saved;
        connId = plan?.Str("connection_id") ?? connectionId;
        method = plan?.Str("method") ?? "";
        dbs = plan?.Strs("databases") ?? new List<string>();
        allDbs = plan == null || dbs.Count == 0;
        compression = plan?.Str("compression") is { Length: > 0 } c ? c : "zstd";
        level = plan != null && plan.Int("compression_level") > 0 ? plan.Int("compression_level") : 5;
        encrypt = plan?.Bool("encrypt") ?? false;
        targets = plan != null ? plan.Strs("targets") : data.Targets.Count == 1 ? new List<string> { data.Targets[0].Str("id") } : new List<string>();
        // 新建计划默认用本机时区：core.hello 的 timezone（核心按系统设置换成 IANA 名，取不到时为 UTC，docs/desktop.md §4.3）
        spec = plan != null
            ? Merge(Json.O("minute", 0, "weekdays", Json.A(1), "day", 1, "cron", "0 3 * * *", "time", "03:00", "timezone", ""), plan.ObjOrEmpty("schedule"))
            : Json.O("kind", "daily", "time", "03:00", "minute", 0, "weekdays", Json.A(1), "day", 1, "cron", "0 3 * * *", "timezone", Core.Hello.Str("timezone"));
        retention = Merge(Json.O("count", 7, "days", 30, "hourly", 0, "daily", 7, "weekly", 4, "monthly", 6, "yearly", 1), plan?.Obj("retention") ?? Json.O("mode", "count"));
        if (plan == null) retention["mode"] = "count";
        afterBackup = plan?.ObjOrEmpty("verify").Bool("after_backup") ?? false;
        verifySpec = Merge(Json.O("kind", "manual", "time", "04:00", "weekdays", Json.A(0), "day", 1, "minute", 0, "cron", "0 4 * * 0", "timezone", ""),
            plan?.ObjOrEmpty("verify").Obj("schedule") ?? new JObj());
        enabled = plan?.Bool("enabled", true) ?? true;

        nameBox = new Field(plan?.Str("name") ?? "", L.T("backup.form.namePh"));
        nameBox.Changed += _ => Validate();
        pass1.Box.PasswordChanged += (_, _) => Validate();
        pass2.Box.PasswordChanged += (_, _) => Validate();
        passErrorText.Visibility = Visibility.Collapsed;
        encryptSwitch = new ToggleSwitch(encrypt);
        enabledSwitch = new ToggleSwitch(enabled);
        enabledSwitch.Changed += v => enabled = v;
        afterBox = K.Check(L.T("backup.form.afterBackup"), afterBackup, v => afterBackup = v);
        schedule = new BackupScheduleEditor(spec);
        verifySchedule = new BackupScheduleEditor(verifySpec, new[] { "manual", "daily", "weekly", "monthly" }, L.T("backup.verifySched.none"));
        notifyOk = new BackupChannelPicker(data, plan?.Strs("notify_success") ?? new List<string>());
        notifyFail = new BackupChannelPicker(data, plan?.Strs("notify_failure") ?? new List<string>());

        methodsView = new Region(BuildMethods);
        scopeView = new Region(BuildScope);
        compressionView = new Region(BuildCompression);
        passView = new Region(BuildPass);
        targetsView = new Region(BuildTargets);
        retentionView = new Region(BuildRetention);
        verifyHead = new Region(BuildVerifyHead);
        verifyConnView = new Region(BuildVerifyConn);
        connRow = new Region(BuildConnRow);
        detail = new Region(BuildDetail);
        encryptSwitch.Changed += v =>
        {
            encrypt = v;
            passView.Refresh();
            Validate();
        };
        SetBody(K.Col(0, K.FormRow(L.T("backup.form.name"), nameBox, null, 150), connRow, detail), scroll: true);

        Footer.Children.Add(K.Row(8, enabledSwitch, K.Text(L.T("backup.form.enabled"), 12, TK.Text)));
        Footer.Children.Add(K.Gap(8));
        AddButton(L.T("common.cancel"), Cancel);
        saveBtn = AddButton(L.T("common.save"), () => Ui.Run(Save), BtnKind.Primary);
        Validate();
        Loaded += (_, _) => Ui.Run(LoadAll);
    }

    private static JObj Merge(JObj defaults, JObj over)
    {
        var o = defaults.Clone();
        foreach (var kv in over) o[kv.Key] = Json.Clone(kv.Value);
        return o;
    }

    private ConnInfo? Conn => data.Conn(connId);
    private string Driver => Conn?.Driver ?? "";
    private bool IsMySQL => Driver == "mysql";

    // ================= 加载 =================

    private async Task LoadAll()
    {
        try
        {
            await AppState.Connections(data.Server, data.Ws);
            verifySettings = BackupVerifyConns.From(await Core.Get(data.Server, data.P("/settings")));
        }
        catch (Exception e) { ShowError(e); }
        var choices = data.BackupConns;
        if (connId.Length == 0 && choices.Count == 1) connId = choices[0].Id;
        connRow.Refresh();
        _ = LoadChannels();
        await LoadConnInfo(false);
    }

    private async Task LoadChannels()
    {
        try
        {
            var k = Core.Get(data.Server, $"/workspaces/{data.Ws}/notify/kinds");
            var c = Core.Get(data.Server, $"/workspaces/{data.Ws}/notify/channels");
            var kinds = (await k).ArrOrEmpty("kinds").Objs().ToList();
            var channels = (await c).ArrOrEmpty("channels").Objs().ToList();
            notifyOk.SetChannels(channels, kinds);
            notifyFail.SetChannels(channels, kinds);
        }
        catch (Exception e) { Log.Error("取通知渠道失败：" + e.Message); }
    }

    /// <summary>
    /// 换了连接（或打开时）：取这个连接的备份方式（选默认）、能否选库、要不要校验连接；能选库时再取库清单。
    /// 校验连接取空间设置里这个驱动的那一项（MySQL 为 verify_connection_id）。换连接时清掉方式与选的库
    /// </summary>
    private async Task LoadConnInfo(bool changed)
    {
        var my = ++infoSeq;
        methods = new List<JObj>();
        dbChoices = new List<string>();
        infoState = 0;
        selectDbs = needVerifyConn = false;
        if (changed)
        {
            method = "";
            dbs = new List<string>();
            allDbs = true;
        }
        verifyConn = verifyConnOrig = verifySettings.For(Driver);
        detail.Refresh();
        if (connId.Length == 0)
        {
            Validate();
            return;
        }
        methodsLoading = true;
        methodsView.Refresh();
        try
        {
            var r = await Core.Get(data.Server, data.P("/methods"), Json.O("connection", connId));
            if (my != infoSeq) return;
            methods = r.ArrOrEmpty("methods").Objs().ToList();
            // 旧版服务器没有这两项：按原来的固定规则（只有 MySQL 能选库、要校验连接）
            selectDbs = r.Has("select_databases") ? r.Bool("select_databases") : IsMySQL;
            needVerifyConn = r.Has("verify_connection") ? r.Bool("verify_connection") : IsMySQL;
            infoState = 1;
            if (method.Length == 0)
                method = (methods.FirstOrDefault(m => m.Bool("default") && m.Bool("available")) ?? methods.FirstOrDefault(m => m.Bool("available")))?.Str("id") ?? "";
        }
        catch (Exception e)
        {
            if (my != infoSeq) return;
            infoState = 2;
            // 取不到方式信息时 MySQL、SQLite 照原来的固定规则（MySQL 能选库、要校验连接，SQLite 都不要），其他驱动不让保存
            if (Driver is "mysql" or "sqlite")
            {
                infoState = 1;
                selectDbs = needVerifyConn = IsMySQL;
            }
            ShowError(e);
        }
        finally
        {
            if (my == infoSeq)
            {
                methodsLoading = false;
                methodsView.Refresh();
                scopeView.Refresh();
                verifyHead.Refresh();
                verifyConnView.Refresh();
                Validate();
            }
        }
        if (my != infoSeq || !selectDbs || Conn is not { } c) return;
        dbsLoading = true;
        scopeView.Refresh();
        try
        {
            var list = await LoadDbChoices(c);
            if (my != infoSeq) return;
            dbChoices = list;
        }
        catch (Exception e)
        {
            if (my == infoSeq) ShowError(e);
        }
        finally
        {
            if (my == infoSeq)
            {
                dbsLoading = false;
                scopeView.Refresh();
            }
        }
    }

    /// <summary>
    /// 可选的库（同网页版）：关系库按 /databases（PostgreSQL 为默认数据库里的模式），不含系统库；
    /// 非关系库没有 /databases，按对象树根层的库节点（MongoDB 的库、Redis 有键的逻辑库），不含系统库
    /// </summary>
    private async Task<List<string>> LoadDbChoices(ConnInfo c)
    {
        if (c.DriverInfo?.Model is null or "" or "relational")
        {
            var r = await Core.Get(data.Server, $"/connections/{c.Id}/databases");
            return r.ArrOrEmpty("databases").Objs().Where(d => !d.Bool("system")).Select(d => d.Str("name")).ToList();
        }
        var nav = await Core.Get(data.Server, $"/connections/{c.Id}/nav", Json.O("path", "[]"));
        return nav.ArrOrEmpty("nodes").Objs().Where(n => n.Str("kind") == "database" && !n.Bool("system"))
            .Select(n => n.ObjOrEmpty("ref").Str("db") is { Length: > 0 } db ? db : n.Str("name"))
            .Where(n => n.Length > 0).Distinct(StringComparer.Ordinal).ToList();
    }

    // ================= 界面 =================

    private UIElement BuildConnRow()
    {
        var items = new List<(string, string)> { ("", L.T("backup.form.pickConn")) };
        items.AddRange(data.BackupConns.Select(c => (c.Id, c.Name)));
        var cb = K.Combo(items, connId, v =>
        {
            if (v.Length == 0 || v == connId) return;
            connId = v;
            Ui.Post(() => Ui.Run(() => LoadConnInfo(true)));
        }, 280);
        // 第一项只是占位提示，不能选
        if (cb.Items.Count > 0 && cb.Items[0] is ComboBoxItem first && Equals(first.Tag, "")) first.IsEnabled = false;
        // 不能改所属连接
        cb.IsEnabled = plan == null;
        return K.FormRow(L.T("backup.form.connection"), K.Left(cb), null, 150);
    }

    private UIElement? BuildDetail()
    {
        if (Conn == null) return null;
        return K.Col(0,
            BackupUi.Head(L.T("backup.form.method")), methodsView,
            BackupUi.Head(L.T("backup.form.scope")), scopeView,
            BackupUi.Head(L.T("backup.form.compression")), compressionView,
            K.Margin(K.Row(8, encryptSwitch, K.Text(L.T("backup.form.encrypt"), 12.5, TK.Text), K.Info(L.T("backup.form.passphraseHelp"))), 0, 12, 0, 0),
            passView,
            BackupUi.Head(L.T("backup.form.targets")), targetsView,
            BackupUi.Head(L.T("backup.form.schedule")), schedule,
            BackupUi.Head(L.T("backup.form.retention"), L.T("backup.form.retHelp")), retentionView,
            verifyHead,
            afterBox,
            K.Margin(K.FormRow(L.T("backup.form.verifySchedule"), verifySchedule, null, 150, top: true), 0, 10, 0, 0),
            verifyConnView,
            BackupUi.Head(L.T("backup.form.notify")),
            K.FormRow(L.T("backup.form.notifySuccess"), notifyOk, null, 150),
            K.FormRow(L.T("backup.form.notifyFailure"), notifyFail, null, 150));
    }

    /// <summary>备份方式：单选卡片；不可用的灰掉并给原因，有警告的列出来（例如 MariaDB 建议用自研导出器）</summary>
    private UIElement BuildMethods()
    {
        if (methodsLoading && methods.Count == 0) return K.Row(6, K.Spin(12), K.Faint(L.T("common.loading"), 12));
        var grid = new UniformGrid2(Math.Max(1, Math.Min(3, methods.Count)));
        var group = "method" + GetHashCode();
        foreach (var m in methods)
        {
            var id = m.Str("id");
            var avail = m.Bool("available");
            var on = method == id;
            var help = BackupDrivers.MethodHelp(id, Driver);
            // 产出文件的扩展名（不含压缩与加密后缀）
            var ext = m.Str("ext");
            var head = K.Row(6, K.Text(BackupUi.Method(id), 12.5, TK.Text, FontWeights.SemiBold),
                ext.Length > 0 ? K.Badge(ext, TK.Text3, TK.Hover, 10.5) : null,
                !avail ? K.Badge(L.T("backup.unavailable")) : help != null ? K.Info(help) : null);
            var col = K.Col(4, head);
            if (!avail && m.Str("reason").Length > 0) col.Children.Add(K.Text(m.Str("reason"), 12, TK.Text3, wrap: true));
            foreach (var w in m.Strs("warnings"))
                col.Children.Add(K.Row(4, K.Top(K.Margin(K.Icon("warning", 12, TK.Warning), 0, 2, 0, 0)), K.Grow(K.Text(w, 12, TK.Warning, wrap: true))));
            var rb = new RadioButton { GroupName = group, IsChecked = on, IsEnabled = avail, Content = col };
            rb.Checked += (_, _) =>
            {
                method = id;
                methodsView.Invalidate();
                Validate();
            };
            var box = K.Box(rb, on ? TK.AccentSoft : null, 6, on ? TK.Accent : TK.Border, new Thickness(10, 8, 10, 8));
            box.Margin = new Thickness(0, 0, 8, 8);
            grid.Children.Add(box);
        }
        if (methods.Count == 0) return K.Faint("—", 12);
        return grid;
    }

    /// <summary>
    /// 范围（同网页版）：接口说能选库时为「全部 / 选择」+ 库清单（叫法按驱动：PostgreSQL 为模式、Redis 为逻辑库；显示名按驱动，例如 db0）；
    /// 不能选库时说明备份的是什么（SQLite 整个文件、Elasticsearch 全部索引…）
    /// </summary>
    private UIElement BuildScope()
    {
        if (infoState == 0) return K.Row(6, K.Spin(12), K.Faint(L.T("common.loading"), 12));
        if (infoState == 2) return K.Faint("—", 12);
        if (!selectDbs) return K.Text(BackupDrivers.WholeScope(Driver), 12, TK.Text2, wrap: true);
        var word = BackupDrivers.DbWord(Conn);
        var generic = IsMySQL || word.Length == 0;
        var group = "scope" + GetHashCode();
        var all = new RadioButton { GroupName = group, IsChecked = allDbs, Content = generic ? L.T("backup.form.allDbs") : L.T("backup.form.allOf", "what", word) };
        var some = new RadioButton { GroupName = group, IsChecked = !allDbs, Content = generic ? L.T("backup.form.someDbs") : L.T("backup.form.someOf", "what", word) };
        all.Checked += (_, _) => { allDbs = true; scopeView.Invalidate(); Validate(); };
        some.Checked += (_, _) => { allDbs = false; scopeView.Invalidate(); Validate(); };
        var col = K.Col(8, K.Row(20, all, some));
        if (allDbs) return col;
        // 计划里已选、但现在不在清单里的库（例如 Redis 里已经没有键的逻辑库）也列出来，免得看不见却照样保存
        var choices = dbChoices.Concat(dbs.Where(d => !dbChoices.Contains(d))).ToList();
        if (dbsLoading) col.Children.Add(K.Row(6, K.Spin(12), K.Faint(L.T("backup.form.loadingDbs"), 12)));
        else if (choices.Count == 0) col.Children.Add(K.Faint(L.T("backup.form.noDbs"), 12));
        else
        {
            var wrap = new WrapPanel();
            foreach (var d in choices)
            {
                var name = d;
                var cb = K.Check("", dbs.Contains(d), v =>
                {
                    if (v && !dbs.Contains(name)) dbs.Add(name);
                    if (!v) dbs.Remove(name);
                    Validate();
                });
                cb.Content = K.Row(5, K.Icon("database", 13, TK.Text2), K.Text(BackupDrivers.DbLabel(Driver, d), 12, TK.Text));
                cb.Margin = new Thickness(0, 0, 18, 6);
                wrap.Children.Add(cb);
            }
            col.Children.Add(wrap);
        }
        return col;
    }

    /// <summary>压缩：zstd（默认 5 级，1–19）/ gzip（默认 6 级，1–9）/ 不压缩</summary>
    private UIElement BuildCompression()
    {
        var combo = K.Combo(new[] { ("zstd", L.T("backup.form.zstd")), ("gzip", L.T("backup.form.gzip")), ("none", L.T("backup.form.none")) }, compression, v =>
        {
            compression = v;
            level = v == "gzip" ? 6 : 5;
            compressionView.Invalidate();
        }, 170);
        if (compression == "none") return K.Left(combo);
        var max = compression == "gzip" ? 9 : 19;
        var lv = K.Combo(Enumerable.Range(1, max).Select(n => (n.ToString(), n.ToString())), Math.Min(max, level).ToString(), v => level = int.Parse(v), 64);
        return K.Row(18, combo, K.Row(6, K.Text(L.T("backup.form.level"), 12, TK.Text2), lv));
    }

    private UIElement? BuildPass()
    {
        if (!encrypt) return null;
        // 已经设过备份密码：留空即保持不变
        pass1.Placeholder = plan != null && plan.Bool("passphrase_set") && plan.Bool("encrypt") ? L.T("backup.form.passphraseKept") : "";
        return K.Margin(K.Col(0,
            K.FormRow(L.T("backup.form.passphrase"), K.Width(pass1, 300), null, 150),
            K.FormRow(L.T("backup.form.passphraseRepeat"), K.Width(pass2, 300), null, 150),
            K.Margin(passErrorText, 150, -4, 0, 6)), 0, 10, 0, 0);
    }

    /// <summary>存储目标：可以多选；管理员可以就地新建（建好后自动勾上）</summary>
    private UIElement BuildTargets()
    {
        var col = K.Col(6);
        if (data.Targets.Count == 0) col.Children.Add(K.Faint(L.T("backup.form.noTargets"), 12));
        var wrap = new WrapPanel();
        foreach (var tg in data.Targets)
        {
            var id = tg.Str("id");
            var cb = K.Check("", targets.Contains(id), v =>
            {
                if (v && !targets.Contains(id)) targets.Add(id);
                if (!v) targets.Remove(id);
                Validate();
            });
            cb.Content = K.Row(5, K.Icon(BackupUi.KindIcon(tg.Str("kind")), 13, TK.Text2), K.Text(tg.Str("name"), 12, TK.Text));
            cb.Margin = new Thickness(0, 0, 18, 6);
            wrap.Children.Add(cb);
        }
        col.Children.Add(wrap);
        if (data.AtLeast("admin")) col.Children.Add(K.Left(K.Button(L.T("backup.form.addTarget"), NewTarget, "plus", BtnKind.Ghost)));
        return col;
    }

    private void NewTarget()
    {
        BackupTargetEditor.Open(data, null, this, t =>
        {
            var id = t.Str("id");
            if (id.Length > 0 && !targets.Contains(id)) targets.Add(id);
            Ui.Run(async () =>
            {
                await data.Load();
                targetsView.Refresh();
                Validate();
            });
        });
    }

    /// <summary>保留：全部 / 最近 N 份 / N 天 / GFS（时、日、周、月、年各保留几份，取并集）</summary>
    private UIElement BuildRetention()
    {
        var mode = retention.Str("mode");
        var combo = K.Combo(new[] { "", "count", "days", "gfs" }.Select(m => (m, L.T("backup.form.retMode." + m))), mode, v =>
        {
            retention["mode"] = v;
            retentionView.Invalidate();
        }, 190);
        Field Num(string key, double width)
        {
            var f = new Field(Json.FormatNumber(retention.Num(key)), "") { Width = width };
            f.Changed += v => retention[key] = double.TryParse(v.Trim(), System.Globalization.NumberStyles.Integer, System.Globalization.CultureInfo.InvariantCulture, out var n) ? n : 0;
            return f;
        }
        switch (mode)
        {
            case "count": return K.Row(8, combo, Num("count", 72), K.Faint(L.T("backup.form.retCount"), 12));
            case "days": return K.Row(8, combo, Num("days", 72), K.Faint(L.T("backup.form.retDays"), 12));
            case "gfs":
                var row = new WrapPanel();
                foreach (var k in new[] { "hourly", "daily", "weekly", "monthly", "yearly" })
                    row.Children.Add(K.Margin(K.Row(6, K.Text(L.T("backup.form.gfs." + k), 12, TK.Text2), Num(k, 56)), 0, 0, 18, 6));
                return K.Col(10, K.Left(combo), row);
        }
        return K.Left(combo);
    }

    /// <summary>只留当前保留方式需要的字段，数值不小于 0（同网页版 cleanRetention）</summary>
    private static JObj CleanRetention(JObj r)
    {
        double N(string k) => Math.Max(0, Math.Round(r.Num(k)));
        return r.Str("mode") switch
        {
            "count" => Json.O("mode", "count", "count", N("count")),
            "days" => Json.O("mode", "days", "days", N("days")),
            "gfs" => Json.O("mode", "gfs", "hourly", N("hourly"), "daily", N("daily"), "weekly", N("weekly"), "monthly", N("monthly"), "yearly", N("yearly")),
            _ => Json.O("mode", ""),
        };
    }

    /// <summary>还原校验的标题：不需要校验连接时（SQLite）说明在哪里校验</summary>
    private UIElement BuildVerifyHead() => BackupUi.Head(L.T("backup.form.verify"), infoState == 1 && !needVerifyConn ? L.T("backup.form.sqliteVerify") : null);

    /// <summary>
    /// 校验连接（接口说需要时）：本驱动在空间里共用一个（MySQL 为 verify_connection_id，其他驱动在 verify_connections），
    /// 候选为同类型、非只读的连接，说明按驱动；只有空间管理员能改，保存计划时一起保存
    /// </summary>
    private UIElement? BuildVerifyConn()
    {
        if (infoState != 1 || !needVerifyConn || Conn == null) return null;
        var admin = data.AtLeast("admin");
        var cb = K.Combo(BackupVerifyConns.Choices(data.Conns, Driver, verifyConn), verifyConn, v => verifyConn = v, 260);
        cb.IsEnabled = admin;
        if (!admin)
        {
            K.Tip(cb, L.T("backup.form.verifyConnAdminOnly"));
            ToolTipService.SetShowOnDisabled(cb, true);
        }
        return K.FormRow(L.T("backup.form.verifyConn"), K.Left(cb), BackupDrivers.VerifyConnHelp(Driver), 150);
    }

    // ================= 校验与保存 =================

    /// <summary>备份密码：新加密或之前没设过时必填，至少 12 个字符，两次一致；已设过时留空即保持</summary>
    private string PassError()
    {
        if (!encrypt) return "";
        var need = plan == null || !plan.Bool("passphrase_set") || !plan.Bool("encrypt");
        var p = pass1.Password;
        if (p.Length == 0 && !need) return "";
        if (p.Length - p.Count(char.IsLowSurrogate) < 12) return L.T("backup.form.passphraseShort");
        if (p != pass2.Password) return L.T("backup.form.passphraseMismatch");
        return "";
    }

    private void Validate()
    {
        var err = PassError();
        passErrorText.Text = err;
        passErrorText.Visibility = err.Length > 0 && (pass1.Password.Length > 0 || pass2.Password.Length > 0) ? Visibility.Visible : Visibility.Collapsed;
        var info = methods.FirstOrDefault(m => m.Str("id") == method);
        // 方式信息没取到时不能保存：不知道能不能选库，按错的范围保存会把计划的选库清掉
        var ok = nameBox.Text.Trim().Length > 0 && connId.Length > 0 && infoState == 1 && method.Length > 0 && (info == null || info.Bool("available", true))
                 && targets.Count > 0 && (allDbs || !selectDbs || dbs.Count > 0) && err.Length == 0;
        saveBtn.IsEnabled = ok && !saving;
    }

    private async Task Save()
    {
        if (saving) return;
        saving = true;
        ClearError();
        Validate();
        try
        {
            // 校验连接改了：先存空间设置（本驱动的那一项，见 BackupVerifyConns.Save）
            if (needVerifyConn && Conn != null && data.AtLeast("admin") && verifyConn != verifyConnOrig)
            {
                verifySettings = await BackupVerifyConns.Save(data.Server, data.Ws, Driver, verifyConn);
                verifyConnOrig = verifyConn;
            }
            var vs = verifySpec.Str("kind") == "manual" ? null : BackupSchedule.Clean(verifySpec);
            var body = Json.O(
                "connection_id", connId, "name", nameBox.Text.Trim(), "enabled", enabled, "method", method,
                "databases", selectDbs && !allDbs ? Json.A(dbs) : new JArr(), "compression", compression,
                "compression_level", compression == "none" ? 0 : level, "encrypt", encrypt, "targets", Json.A(targets),
                "schedule", BackupSchedule.Clean(spec), "retention", CleanRetention(retention),
                "verify", Json.O("after_backup", afterBackup, "schedule", vs),
                "notify_success", Json.A(notifyOk.Selected), "notify_failure", Json.A(notifyFail.Selected));
            if (encrypt && pass1.Password.Length > 0) body["passphrase"] = pass1.Password;
            if (plan != null) await Core.Put(data.Server, data.P("/plans/" + plan.Str("id")), body);
            else await Core.Post(data.Server, data.P("/plans"), body);
            Toast.Success(L.T("common.saved"));
            saved();
            Accept();
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            saving = false;
            Validate();
        }
    }
}

/// <summary>
/// 计划表达式编辑（网页版 ScheduleFields.vue）：每小时 / 每天 / 每周 / 每月 / cron / 仅手动 + 时区，下面一行是按界面语言生成的描述。
/// 直接改传入的 JObj（保存时由 BackupSchedule.Clean 只留当前类型需要的字段）。
/// </summary>
internal sealed class BackupScheduleEditor : Border
{
    private readonly JObj spec;
    private readonly string? manualLabel;
    private readonly Region fields;
    private readonly TextBlock preview = K.Text("", 12, TK.Text2, wrap: true);
    private readonly Border previewBox;

    public BackupScheduleEditor(JObj spec, string[]? kinds = null, string? manualLabel = null)
    {
        this.spec = spec;
        this.manualLabel = manualLabel;
        var ks = kinds ?? BackupSchedule.Kinds;
        if (!ks.Contains(spec.Str("kind"))) spec["kind"] = ks[0];
        var seg = new Segmented(ks.Select(k => (k, k == "manual" && manualLabel != null ? manualLabel : L.T("tasks.kind." + k))), spec.Str("kind"));
        fields = new Region(BuildFields);
        seg.Changed += k =>
        {
            spec["kind"] = k;
            fields.Refresh();
            Update();
        };
        previewBox = K.Box(preview, TK.BgAlt, 4, null, new Thickness(8, 4, 8, 4));
        previewBox.HorizontalAlignment = HorizontalAlignment.Left;
        Child = K.Col(8, K.Left(seg), fields, previewBox);
        Update();
    }

    private UIElement? BuildFields()
    {
        var kind = spec.Str("kind");
        if (kind == "manual") return null;
        var wrap = new WrapPanel();
        void Pair(string label, UIElement control, string? info = null)
        {
            var r = K.Row(6, K.Text(label, 12, TK.Text2), info == null ? null : K.Info(info), control);
            r.Margin = new Thickness(0, 0, 20, 6);
            wrap.Children.Add(r);
        }
        if (kind == "hourly")
            Pair(L.T("tasks.minute"), K.Combo(Enumerable.Range(0, 60).Select(n => (n.ToString(), n.ToString("00"))), Math.Max(0, Math.Min(59, spec.Int("minute"))).ToString(), v =>
            {
                spec["minute"] = int.Parse(v);
                Update();
            }, 64));
        if (kind == "monthly")
            Pair(L.T("tasks.day"), K.Combo(Enumerable.Range(1, 31).Select(n => (n.ToString(), L.T("tasks.dayN", "n", n))), Math.Max(1, Math.Min(31, spec.Int("day", 1))).ToString(), v =>
            {
                spec["day"] = int.Parse(v);
                Update();
            }, 80), L.T("tasks.dayHint"));
        if (kind == "weekly") Pair(L.T("tasks.weekdays"), Weekdays());
        if (kind is "daily" or "weekly" or "monthly") Pair(L.T("tasks.time"), TimePicker());
        if (kind == "cron")
        {
            var f = new Field(spec.Str("cron"), "0 3 * * *", mono: true) { Width = 180 };
            f.Changed += v =>
            {
                spec["cron"] = v;
                Update();
            };
            Pair(L.T("tasks.cron"), f, L.T("tasks.cronHint"));
        }
        var zones = new List<(string, string)> { ("", L.T("tasks.serverTz")) };
        // 当前值不在清单里时（例如核心给的本机时区用 IANA 现行写法 Asia/Kolkata，浏览器清单里是 Asia/Calcutta）排在「服务器时区」之后
        var current = spec.Str("timezone");
        if (current.Length > 0 && !BackupTimeZones.All.Contains(current)) zones.Add((current, current));
        zones.AddRange(BackupTimeZones.All.Select(z => (z, z)));
        var tz = K.Combo(zones, spec.Str("timezone"), v =>
        {
            spec["timezone"] = v;
            Update();
        }, 220);
        tz.MaxDropDownHeight = 360;
        Pair(L.T("tasks.timezone"), tz);
        return wrap;
    }

    /// <summary>星期：一到日的切换按钮（可多选）</summary>
    private FrameworkElement Weekdays()
    {
        var row = K.Row(4);
        foreach (var d in new[] { 1, 2, 3, 4, 5, 6, 0 })
        {
            var day = d;
            var text = K.Text(L.T("tasks.wd." + d), 12, TK.Text2);
            var b = new Btn { Height = 24, MinWidth = 42, Padding = new Thickness(8, 0, 8, 0), CornerRadius = new CornerRadius(4), BorderThickness = new Thickness(1), HoverKey = TK.Hover, Child = K.Center(text) };
            void Look()
            {
                var on = BackupSchedule.Weekdays(spec).Contains(day);
                b.NormalKey = on ? TK.AccentSoft : TK.Elevated;
                b.BorderKey = on ? TK.Accent : TK.BorderStrong;
                text.SetResourceReference(TextBlock.ForegroundProperty, on ? TK.Accent : TK.Text2);
                b.UpdateLook();
            }
            b.Click += () =>
            {
                var set = BackupSchedule.Weekdays(spec);
                if (!set.Remove(day)) set.Add(day);
                spec["weekdays"] = Json.A(set);
                Look();
                Update();
            };
            Look();
            row.Children.Add(b);
        }
        return row;
    }

    /// <summary>时间：时、分两个下拉（HH:mm）</summary>
    private FrameworkElement TimePicker()
    {
        var parts = spec.Str("time", "03:00").Split(':');
        var h = parts.Length > 0 && int.TryParse(parts[0], out var hh) ? Math.Max(0, Math.Min(23, hh)) : 3;
        var m = parts.Length > 1 && int.TryParse(parts[1], out var mm) ? Math.Max(0, Math.Min(59, mm)) : 0;
        void Set()
        {
            spec["time"] = h.ToString("00") + ":" + m.ToString("00");
            Update();
        }
        var hb = K.Combo(Enumerable.Range(0, 24).Select(n => (n.ToString(), n.ToString("00"))), h.ToString(), v => { h = int.Parse(v); Set(); }, 58);
        var mb = K.Combo(Enumerable.Range(0, 60).Select(n => (n.ToString(), n.ToString("00"))), m.ToString(), v => { m = int.Parse(v); Set(); }, 58);
        return K.Row(4, hb, K.Text(":", 12.5, TK.Text2), mb);
    }

    private void Update()
    {
        preview.Text = BackupSchedule.Describe(BackupSchedule.Clean(spec));
        previewBox.Visibility = spec.Str("kind") != "manual" || manualLabel == null ? Visibility.Visible : Visibility.Collapsed;
    }
}

/// <summary>
/// 选通知渠道（网页版 notify/ChannelPicker.vue，多选）：下拉显示已选渠道；菜单里勾选，右侧是渠道类型；
/// 还没有渠道时管理员可以去设置里建。渠道清单由计划编辑框统一取一次后交进来。
/// </summary>
internal sealed class BackupChannelPicker : Btn
{
    private readonly BackupData data;
    private readonly List<string> selected;
    private readonly TextBlock text = K.Text("", 12, TK.Text);
    private List<JObj> channels = new(), kinds = new();

    public BackupChannelPicker(BackupData data, IEnumerable<string> initial)
    {
        this.data = data;
        selected = initial.ToList();
        Height = 28;
        CornerRadius = new CornerRadius(4);
        BorderThickness = new Thickness(1);
        Padding = new Thickness(8, 0, 8, 0);
        NormalKey = TK.Input;
        BorderKey = TK.BorderStrong;
        HoverBorderKey = TK.Accent;
        HoverKey = TK.Input;
        PressedKey = TK.Input;
        Child = K.Row(6, K.Icon("bell", 13, TK.Text3), K.Grow(text), K.Icon("chevron-down", 13, TK.Text3));
        UpdateLook();
        Click += ShowMenu;
        UpdateText();
    }

    public List<string> Selected => selected;

    public void SetChannels(List<JObj> list, List<JObj> kindList)
    {
        channels = list;
        kinds = kindList;
        UpdateText();
    }

    private void UpdateText()
    {
        text.Text = selected.Count == 0 ? L.T("notify.none") : string.Join("、", selected.Select(id => channels.FirstOrDefault(c => c.Str("id") == id)?.Str("name") ?? id));
        text.SetResourceReference(TextBlock.ForegroundProperty, selected.Count == 0 ? TK.Text3 : TK.Text);
    }

    private string KindName(string id) => kinds.FirstOrDefault(k => k.Str("id") == id) is { } k ? BackupUi.KindName(k) : id;

    private void ShowMenu()
    {
        var m = new ContextMenu { PlacementTarget = this, Placement = PlacementMode.Bottom, MinWidth = Math.Max(220, ActualWidth) };
        if (channels.Count == 0)
        {
            m.Items.Add(new MenuItem { Header = L.T("notify.noChannels"), IsEnabled = false });
            if (data.AtLeast("admin"))
            {
                var manage = new MenuItem { Header = L.T("notify.manageChannels"), Icon = K.Icon("settings", 14, TK.Text2) };
                manage.Click += (_, _) => Ui.Post(() => SettingsWindow.Open("notify-channels", data.Server, data.Ws));
                m.Items.Add(manage);
            }
        }
        foreach (var c in channels)
        {
            var id = c.Str("id");
            var mi = new MenuItem
            {
                Header = c.Str("name"), IsCheckable = true, IsChecked = selected.Contains(id), StaysOpenOnClick = true, InputGestureText = KindName(c.Str("kind")),
            };
            if (!c.Bool("enabled", true)) mi.SetResourceReference(MenuItem.ForegroundProperty, TK.Text3);
            mi.Checked += (_, _) =>
            {
                if (!selected.Contains(id)) selected.Add(id);
                UpdateText();
            };
            mi.Unchecked += (_, _) =>
            {
                selected.Remove(id);
                UpdateText();
            };
            m.Items.Add(mi);
        }
        m.IsOpen = true;
    }
}
