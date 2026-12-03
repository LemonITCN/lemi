using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 一次备份的详情（网页版 RunDetail.vue）：概况、实时进度（可取消）、各存储目标上的文件、还原校验结果、警告与错误、备份清单；
/// 操作：下载原文件 / 下载为原始格式（.sql、.db，其他驱动按备份方式声明的扩展名，例如 .lemiredis；先取一次性链接，再由核心下载到本机）、
/// 立即校验、还原、删除。
/// </summary>
internal sealed class BackupRunDetail : Dialog
{
    private readonly BackupData data;
    private readonly string runId;
    private readonly Action changed;
    private JObj? run;
    private string error = "", dlTarget = "", verifyTask = "";
    private bool showTables, verifyStarting;
    private readonly Region view;
    private readonly ProgressBar bar = new() { Visibility = Visibility.Collapsed, Margin = new Thickness(0, 10, 0, 0) };
    private IDisposable? sub;

    public static void Open(BackupData data, string runId, DependencyObject? anchor, Action changed)
    {
        var d = new BackupRunDetail(data, runId, changed);
        BackupUi.OwnTo(d, anchor);
        try { d.ShowModal(); }
        finally { d.sub?.Dispose(); }
    }

    private BackupRunDetail(BackupData data, string runId, Action changed) : base(L.T("backup.run.title"), 820, 660, resizable: true)
    {
        this.data = data;
        this.runId = runId;
        this.changed = changed;
        view = new Region(BuildView);
        SetBody(K.Col(0, view, bar), scroll: true);
        // 这份备份或它的校验结束时重新取详情，并让备份页刷新
        sub = BackupLive.Subscribe((server, p) =>
        {
            if (server != data.Server || run == null || !p.Bool("done")) return;
            var id = p.Str("id");
            if (id != run.Str("id") && id != verifyTask) return;
            if (id == verifyTask) verifyTask = "";
            Ui.Run(Load);
            changed();
        });
        BuildFooter();
        Loaded += (_, _) => Ui.Run(Load);
    }

    private async Task Load()
    {
        try
        {
            run = await Core.Get(data.Server, data.P("/runs/" + runId));
            error = "";
            var ok = OkFiles();
            if (dlTarget.Length == 0 || ok.All(f => f.Str("target_id") != dlTarget)) dlTarget = ok.FirstOrDefault()?.Str("target_id") ?? "";
            // 打开的那一刻正好结束（结束的进度消息已经过去了）：稍后再取一次
            if (run.Str("status") == "running" && BackupLive.Get(data.Server, runId)?.Bool("done") == true) Ui.After(600, () => Ui.Run(Load));
        }
        catch (Exception e) { error = Errors.Text(e); }
        view.Refresh();
        BuildFooter();
    }

    private List<JObj> OkFiles() => (run?.ArrOrEmpty("files").Objs() ?? Enumerable.Empty<JObj>()).Where(f => f.Str("status") == "ok").ToList();

    private UIElement BuildView()
    {
        if (error.Length > 0) return BackupUi.Note("danger", error);
        if (run == null) return K.Margin(K.Center(K.Spin(18)), 0, 40, 0, 40);
        var r = run;
        var st = r.Str("status");
        var col = K.Col(10);

        // 标题：状态、校验结果、连接 · 计划
        var top = K.Row(8, BackupUi.StatusBadge(st), r.Str("verify_status").Length > 0 ? BackupUi.VerifyBadge(r.Str("verify_status")) : null,
            K.Grow(K.Text(r.Str("connection_name") + (r.Str("plan_name").Length > 0 ? " · " + r.Str("plan_name") : ""), 14, TK.Text, FontWeights.SemiBold)));
        col.Children.Add(top);

        // 实时进度（运行中可取消）与校验进度
        if (st == "running")
        {
            var pv = new BackupProgressView(data.Server, r.Str("id"), false, r.Obj("progress"));
            var cancel = data.AtLeast("member") ? K.Button(L.T("backup.cancel"), () => Ui.Run(CancelRun), "stop") : null;
            col.Children.Add(K.Box(K.Row(12, K.Grow(pv), cancel), TK.BgAlt, 6, null, new Thickness(12, 10, 12, 10)));
        }
        if (verifyTask.Length > 0) col.Children.Add(K.Box(new BackupProgressView(data.Server, verifyTask, false), TK.BgAlt, 6, null, new Thickness(12, 10, 12, 10)));

        col.Children.Add(Facts(r));
        if (r.Str("error").Length > 0) col.Children.Add(BackupUi.Note("danger", r.Str("error")));
        var warnings = r.Strs("warnings");
        if (warnings.Count > 0) col.Children.Add(BackupUi.Note("warning", K.Col(2, warnings.Select(w => (UIElement?)K.Selectable("· " + w, 12, TK.Warning)))));

        var files = r.ArrOrEmpty("files").Objs().ToList();
        if (files.Count > 0)
        {
            col.Children.Add(BackupUi.Head(L.T("backup.run.files")));
            var t = new BackupTable(new BackupTable.Col[]
            {
                new(L.T("common.status"), new GridLength(90)),
                new(L.T("backup.form.targets"), new GridLength(170)),
                new(L.T("backup.run.file"), new GridLength(1, GridUnitType.Star)),
            }, scroll: false);
            foreach (var f in files)
            {
                var fs = f.Str("status");
                var badge = K.Badge(BackupUi.Tr("backup.run.fileStatus.", fs), fs == "ok" ? TK.Success : fs == "failed" ? TK.Danger : TK.Text2, fs == "failed" ? TK.DangerSoft : TK.Hover, 11);
                var path = K.Col(2, K.Selectable(f.Str("path"), 11.5, TK.Text2, mono: true, wrap: false), f.Str("error").Length > 0 ? K.Text(f.Str("error"), 11.5, TK.Danger, wrap: true) : null);
                t.Add(new UIElement?[] { badge, K.Text(data.TargetName(f.Str("target_id")), 12, TK.Text), path });
            }
            col.Children.Add(K.Box(t, null, 6, TK.Border));
        }

        if (r.Obj("verify") is { } v) col.Children.Add(VerifyResult(v));

        // 备份清单：每张表的行数与内容哈希（表多时用表格控件，滚动流畅）
        var tables = new List<object?[]>();
        foreach (var d in r.ObjOrEmpty("manifest").ArrOrEmpty("databases").Objs())
            foreach (var tb in d.ArrOrEmpty("Tables").Objs())
                tables.Add(new object?[] { d.Str("Name") + "." + tb.Str("Name"), Json.FormatNumber(tb.Num("Rows")), tb.Str("Hash").Length > 0 ? tb.Str("Hash") : "—" });
        if (tables.Count > 0)
        {
            var toggle = new Btn { Padding = new Thickness(2, 2, 6, 2), CornerRadius = new CornerRadius(4), NormalKey = null, HorizontalAlignment = HorizontalAlignment.Left, Margin = new Thickness(0, 6, 0, 0) };
            toggle.Child = K.Row(4, K.Icon(showTables ? "chevron-down" : "chevron-right", 13, TK.Text2), K.Text(L.T("backup.run.manifest") + " · " + tables.Count, 12.5, TK.Text, FontWeights.SemiBold));
            toggle.UpdateLook();
            toggle.Click += () =>
            {
                showTables = !showTables;
                view.Refresh();
            };
            col.Children.Add(toggle);
            if (showTables)
            {
                var grid = new DataGridView();
                grid.SetData(new List<GridColumn>
                {
                    new() { Name = L.T("backup.run.tables"), Kind = "string" },
                    new() { Name = L.T("backup.run.rows"), Kind = "int" },
                    new() { Name = L.T("backup.run.hash"), Kind = "string" },
                }, tables, editable: false);
                var host = K.Box(grid, null, 6, TK.Border);
                host.Height = Math.Min(320, 34 + tables.Count * Settings.RowHeight);
                host.ClipToBounds = true;
                col.Children.Add(host);
            }
        }
        return col;
    }

    /// <summary>概况：文件、方式与工具、服务器版本、库、大小、压缩与加密、开始、耗时、触发、SHA-256</summary>
    private static FrameworkElement Facts(JObj r)
    {
        var g = new Grid { Margin = new Thickness(0, 4, 0, 0) };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var row = -1;
        var col = 2;
        void Put(string label, UIElement value, bool wide = false)
        {
            if (wide || col == 2)
            {
                row++;
                col = 0;
                g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            }
            var l = K.Text(label, 12, TK.Text3);
            l.Margin = new Thickness(0, 3, 14, 3);
            l.VerticalAlignment = VerticalAlignment.Top;
            Grid.SetRow(l, row);
            Grid.SetColumn(l, col);
            g.Children.Add(l);
            Region.Detach(value);
            if (value is FrameworkElement fe) fe.Margin = new Thickness(0, 3, 18, 3);
            Grid.SetRow(value, row);
            Grid.SetColumn(value, col + 1);
            if (wide) Grid.SetColumnSpan(value, 3);
            g.Children.Add(value);
            col = wide ? 2 : col + 2;
        }
        UIElement Val(string s, bool mono = false) => K.Selectable(s.Length > 0 ? s : "—", 12.5, TK.Text, mono);
        UIElement ValFaint(string main, string faint) => K.Row(6, K.Text(main, 12.5, TK.Text), faint.Length > 0 ? K.Text(faint, 12, TK.Text3) : null);

        Put(L.T("backup.run.file"), Val(r.Str("file_name"), true), wide: true);
        Put(L.T("backup.run.method"), ValFaint(BackupUi.Method(r.Str("method")), r.Str("tool").Length > 0 ? "· " + r.Str("tool") : ""));
        Put(L.T("backup.run.server"), Val(r.Str("server_version")));
        Put(L.T("backup.run.databases"), Val(BackupDrivers.DbLabels(r.Str("driver"), r.Strs("databases"))));
        Put(L.T("backup.run.size"), ValFaint(BackupFmt.Bytes(r.Num("size")), "· " + L.T("backup.run.rawSize") + " " + BackupFmt.Bytes(r.Num("raw_size"))));
        var comp = K.Row(8, K.Text(r.Str("compression").Length > 0 ? r.Str("compression") : "—", 12.5, TK.Text),
            r.Bool("encrypted") ? K.Row(3, K.Icon("lock", 12, TK.Text2), K.Text(L.T("backup.passphraseSet"), 12, TK.Text2)) : null);
        Put(L.T("backup.run.compression"), comp);
        Put(L.T("backup.run.started"), Val(BackupFmt.Date(r.Num("started_at"))));
        Put(L.T("backup.run.duration"), Val(r.Num("finished_at") > 0 ? BackupFmt.Duration(r.Num("finished_at") - r.Num("started_at")) : "—"));
        Put(L.T("backup.run.trigger"), Val(BackupUi.Tr("backup.trigger.", r.Str("trigger")) + (r.Int("attempt") > 0 ? " #" + r.Int("attempt") : "")));
        if (r.Str("sha256").Length > 0) Put(L.T("backup.run.sha256"), Val(r.Str("sha256"), true), wide: true);
        return g;
    }

    /// <summary>还原校验结果：比对的表与行数、是否比对内容哈希、完整性检查、临时库清理、不一致的表</summary>
    private static FrameworkElement VerifyResult(JObj v)
    {
        var ok = v.Bool("ok");
        var col = K.Col(4,
            K.Text(L.T("backup.run.tablesChecked", "n", v.Num("tables_checked"), "r", BackupFmt.Num(v.Num("rows_checked"))) + " · " +
                (v.Bool("hash_checked") ? L.T("backup.run.hashChecked") : L.T("backup.run.countOnly")), 12.5, TK.Text, wrap: true));
        if (v.Str("integrity").Length > 0) col.Children.Add(K.Text(L.T("backup.run.integrity") + "：" + v.Str("integrity"), 12, TK.Text2, wrap: true));
        var temps = v.Strs("temp_databases");
        if (temps.Count > 0)
            col.Children.Add(K.Text(L.T("backup.run.tempDb") + "：" + string.Join(", ", temps) + " · " +
                (v.Bool("temp_db_dropped") ? L.T("backup.run.tempDropped") : L.T("backup.run.tempLeft", "e", string.Join("；", v.Strs("temp_drop_errors")))), 12, TK.Text2, wrap: true));
        if (v.Str("error").Length > 0) col.Children.Add(K.Selectable(v.Str("error"), 12, TK.Danger));
        var mm = v.ArrOrEmpty("mismatches").Objs().ToList();
        if (mm.Count > 0)
        {
            var t = new BackupTable(new BackupTable.Col[]
            {
                new(L.T("backup.run.tables"), new GridLength(1.4, GridUnitType.Star)),
                new(L.T("backup.run.expected"), new GridLength(90), Right: true),
                new(L.T("backup.run.got"), new GridLength(90), Right: true),
                new("", new GridLength(1, GridUnitType.Star)),
            }, scroll: false);
            foreach (var m in mm)
            {
                var why = m.Str("error").Length > 0 ? m.Str("error") : m.Str("expected_hash") != m.Str("got_hash") ? L.T("backup.run.hash") : "";
                t.Add(new UIElement?[]
                {
                    K.Text(m.Str("database") + "." + m.Str("table"), 12, TK.Text, mono: true), K.Text(Json.FormatNumber(m.Num("expected_rows")), 12, TK.Text),
                    K.Text(Json.FormatNumber(m.Num("got_rows")), 12, TK.Text), K.Text(why, 12, TK.Danger),
                });
            }
            col.Children.Add(K.Margin(K.Box(t, TK.Bg, 4, TK.Border), 0, 4, 0, 0));
        }
        return K.Col(0, BackupUi.Head(L.T("backup.run.verifyResult")), BackupUi.Note(ok ? "success" : "danger", col));
    }

    /// <summary>底部按钮：成功的备份可以下载（多个目标时选从哪里读）、校验、还原、删除；失败或取消的只能删除</summary>
    private void BuildFooter()
    {
        Footer.Children.Clear();
        var r = run;
        if (r == null)
        {
            AddButton(L.T("common.close"), Cancel);
            return;
        }
        var st = r.Str("status");
        var member = data.AtLeast("member");
        var admin = data.AtLeast("admin");
        if (st == "success")
        {
            var ok = OkFiles();
            if (ok.Count > 1)
                Footer.Children.Add(K.Tip(K.Combo(ok.Select(f => (f.Str("target_id"), data.TargetName(f.Str("target_id")))), dlTarget, v => dlTarget = v, 150), L.T("backup.run.downloadFrom")));
            AddButton(L.T("backup.run.downloadRaw"), () => Ui.Run(() => Download(data, runId, "raw", dlTarget, bar)), BtnKind.Secondary, "download");
            AddButton(BackupDrivers.DownloadPlainLabel(r), () => Ui.Run(() => Download(data, runId, "sql", dlTarget, bar)), BtnKind.Secondary, "download");
            Footer.Children.Add(K.Margin(K.VLine(), 4, 2, 4, 2));
            if (member)
            {
                if (r.Str("verify_status") == "running" || verifyStarting) Footer.Children.Add(BackupUi.BusyButton(L.T("backup.run.verifyNow")));
                else AddButton(L.T("backup.run.verifyNow"), () => Ui.Run(Verify), BtnKind.Secondary, "check");
                AddButton(L.T("backup.run.restore") + "…", () => BackupRestoreWizard.Open(data, r, this, () => { changed(); Ui.Run(Load); }), BtnKind.Primary, "history");
            }
            if (admin) AddButton(L.T("common.delete"), () => Ui.Run(Remove), BtnKind.DangerGhost, "trash");
        }
        else if (st != "running" && admin) AddButton(L.T("common.delete"), () => Ui.Run(Remove), BtnKind.DangerGhost, "trash");
        AddButton(L.T("common.close"), Cancel);
    }

    /// <summary>下载：先取一次性链接（5 分钟有效），再选保存位置由核心下载到本机（desktop.md §7）</summary>
    public static async Task Download(BackupData data, string runId, string format, string targetId, ProgressBar? bar)
    {
        try
        {
            var body = Json.O("format", format);
            if (targetId.Length > 0) body["target_id"] = targetId;
            var r = await Core.Post(data.Server, data.P($"/runs/{runId}/download"), body);
            var path = await FileOps.SaveDownload(data.Server, r.Str("url"), r.Str("filename", "backup"), bar);
            if (path != null) Toast.Success(L.T("client.file.download_done", "path", path));
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            if (bar != null) bar.Visibility = Visibility.Collapsed;
        }
    }

    private async Task Verify()
    {
        verifyStarting = true;
        BuildFooter();
        try
        {
            var r = await Core.Post(data.Server, data.P($"/runs/{runId}/verify"));
            verifyTask = r.Str("task_id");
            if (run != null) run["verify_status"] = "running";
            Toast.Info(L.T("backup.run.verifyStarted"));
            // 小库的校验可能在接口返回之前就结束了（结束的进度消息先到）：直接重新取详情
            if (BackupLive.Get(data.Server, verifyTask)?.Bool("done") == true)
            {
                verifyTask = "";
                await Load();
                changed();
            }
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            verifyStarting = false;
            view.Refresh();
            BuildFooter();
        }
    }

    private async Task CancelRun()
    {
        try
        {
            await Core.Post(data.Server, data.P($"/runs/{runId}/cancel"));
            Toast.Info(L.T("backup.canceling"));
        }
        catch (Exception e) { ShowError(e); }
    }

    private async Task Remove()
    {
        if (!Dialogs.Confirm(L.T("backup.run.deleteRun"), L.T("backup.run.deleteConfirm"), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(data.Server, data.P("/runs/" + runId));
            Toast.Success(L.T("backup.run.deleted"));
            changed();
            Accept();
        }
        catch (Exception e) { ShowError(e); }
    }
}
