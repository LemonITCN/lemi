using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 还原向导（网页版 RestoreWizard.vue）：① 选目标连接、读取的存储目标、还原方式（按备份方式：mysqldump 用 mysql 或自研导入器，pg_dump 用 psql
/// 或自研导入器，mongodump 用 mongorestore 或自研归档还原，Redis 命令文本执行命令…）与库名映射（MySQL 库、PostgreSQL 模式（只有自研导入器能改）、
/// MongoDB 库、Redis 逻辑库号）→ ② 预检（目标不是空的要输入库名或连接名确认覆盖）→ ③ 执行（实时进度，可取消）→ 结果。
/// Elasticsearch：映射按索引、数据流与别名逐个填写（取自备份清单，模板按原名还原），预检按对象列出，已有的同名对象统一输入连接名确认。
/// 能否改名按服务端 /methods 里还原方式的 rename。只能还原到同一空间、同类型、有写权限且不是只读的连接。各驱动的差异见 BackupDrivers。
/// </summary>
internal sealed class BackupRestoreWizard : Dialog
{
    private readonly BackupData data;
    private readonly JObj run;
    private readonly Action done;
    private int step = 1;
    private string connId = "", source = "", method = "", error = "";
    private readonly Dictionary<string, string> mapping = new(StringComparer.Ordinal);
    /// <summary>Elasticsearch：能改名的对象（取自备份清单，带类型）与名称到类型的对照</summary>
    private readonly List<BackupEsRestore.Obj> esObjs;
    private readonly Dictionary<string, string> esKinds = new(StringComparer.Ordinal);
    /// <summary>Elasticsearch：目标上已有同名对象时统一输入一次连接名</summary>
    private string esConfirm = "";
    /// <summary>自测：不访问网络，目标连接用给的样例</summary>
    private readonly List<ConnInfo>? sampleConns;
    private readonly Dictionary<string, string> confirm = new(StringComparer.Ordinal);
    private List<JObj> items = new();
    private bool busy;
    private JObj? rec;
    private readonly Region view;
    private Btn? startBtn;
    private IDisposable? sub;

    public static void Open(BackupData data, JObj run, DependencyObject? anchor, Action done)
    {
        var d = new BackupRestoreWizard(data, run, done);
        BackupUi.OwnTo(d, anchor);
        try { d.ShowModal(); }
        finally { d.sub?.Dispose(); }
    }

    private BackupRestoreWizard(BackupData data, JObj run, Action done, List<ConnInfo>? sampleConns = null) : base(L.T("backup.restore.title"), 660)
    {
        this.data = data;
        this.run = run;
        this.done = done;
        this.sampleConns = sampleConns;
        var choices = Choices();
        var def = run.Str("connection_id");
        connId = choices.Any(c => c.Id == def) ? def : choices.FirstOrDefault()?.Id ?? "";
        method = MethodOptions()[0];
        esObjs = IsEs ? BackupEsRestore.MappableObjects(run.Obj("manifest")) : new List<BackupEsRestore.Obj>();
        foreach (var o in esObjs) esKinds[o.Name] = o.Kind;
        // 映射的初值是原名：ES 按对象，其他按库
        if (IsEs) foreach (var o in esObjs) mapping[o.Name] = o.Name;
        else foreach (var d in run.Strs("databases")) mapping[d] = d;
        view = new Region(BuildView);
        SetBody(view);
        if (sampleConns != null)
        {
            Render();
            return;
        }
        Ui.Run(LoadRestoreMethods);
        // 还原结束：取最终记录（结果、保留的原文件名）
        sub = BackupLive.Subscribe((server, p) =>
        {
            var cur = rec;
            if (server != data.Server || cur == null || p.Str("id") != cur.Str("id") || !p.Bool("done")) return;
            Ui.Run(async () =>
            {
                try { rec = await Core.Get(data.Server, data.P("/restores/" + cur.Str("id"))); }
                catch
                {
                    cur["status"] = p.Str("status", "failed");
                    cur["error"] = p.Str("error");
                }
                done();
                Render();
            });
        });
        Render();
    }

    private string Driver => run.Str("driver");
    /// <summary>当前还原方式能不能改库名（PostgreSQL 随还原方式变）</summary>
    private bool IsEs => Driver == "elasticsearch";

    /// <summary>当前还原方式能不能改名：服务端按各驱动的还原方式给出 rename（PostgreSQL 的 psql 不能、自研导入器能），旧版服务器按内置规则</summary>
    private bool CanMap => restoreMethods?.FirstOrDefault(x => x.Str("id") == method) is { } m && m.Has("rename") ? m.Bool("rename") : BackupDrivers.CanMap(Driver, method);

    private List<ConnInfo> Choices() => (sampleConns ?? data.Conns).Where(c => c.Driver == Driver && !c.ReadOnly && c.Access is "write" or "manage")
        .OrderBy(c => c.Name, StringComparer.CurrentCultureIgnoreCase).ToList();

    private List<JObj> OkFiles() => run.ArrOrEmpty("files").Objs().Where(f => f.Str("status") == "ok").ToList();

    /// <summary>
    /// 这种备份能用的还原方式（GET /methods 里这个备份方式的 restore_methods，按优先顺序，带本平台能否用与原因）；
    /// 旧版服务器没有这一项时为 null，按 BackupDrivers.RestoreOptions 的对照表
    /// </summary>
    private List<JObj>? restoreMethods;

    private async Task LoadRestoreMethods()
    {
        var conn = connId.Length > 0 ? connId : run.Str("connection_id");
        if (conn.Length == 0) return;
        try
        {
            var r = await Core.Get(data.Server, data.P("/methods"), Json.O("connection", conn));
            var m = r.ArrOrEmpty("methods").Objs().FirstOrDefault(x => x.Str("id") == run.Str("method"));
            if (m?.Arr("restore_methods") is not { Count: > 0 } list) return;
            restoreMethods = list.Objs().ToList();
            var opts = MethodOptions();
            if (!opts.Contains(method)) method = opts[0];
            if (step == 1) view.Refresh();
        }
        catch (Exception e) { Log.Error("取还原方式失败：" + e.Message); }
    }

    /// <summary>可选的还原方式（第一项为默认）：服务端给了就只列本平台能用的，都不能用时列第一个（预检会说明原因）</summary>
    private string[] MethodOptions()
    {
        if (restoreMethods is not { Count: > 0 } list) return BackupDrivers.RestoreOptions(run.Str("method"));
        var ok = list.Where(x => x.Bool("available")).Select(x => x.Str("id")).ToArray();
        return ok.Length > 0 ? ok : new[] { list[0].Str("id") };
    }

    /// <summary>还原方式的名称：已知的用网页版文案，服务端新加的用它给的名称</summary>
    private string MethodLabel(string id)
    {
        var label = BackupUi.RestoreMethod(id);
        if (label != id || restoreMethods?.FirstOrDefault(x => x.Str("id") == id) is not { } m) return label;
        return L.IsZh ? m.Str("name", id) : m.Str("name_en", m.Str("name", id));
    }

    private bool Finished => rec != null && rec.Str("status") != "running";

    /// <summary>预检里要确认的条目</summary>
    private List<JObj> Pending => items.Where(it => it.Bool("need_confirm")).ToList();

    /// <summary>都确认了：ES 统一输入一次连接名，其他按库逐个输入</summary>
    private bool Confirmed => IsEs
        ? Pending.All(it => esConfirm.Trim() == it.Str("confirm_text"))
        : items.All(it => !it.Bool("need_confirm") || (confirm.TryGetValue(it.Str("target"), out var v) ? v : "").Trim() == it.Str("confirm_text"));

    private JObj RequestBody()
    {
        var map = new JObj();
        if (CanMap)
            foreach (var kv in mapping) map[kv.Key] = kv.Value.Trim();
        var conf = new JObj();
        if (IsEs)
            foreach (var it in Pending) conf[it.Str("target")] = esConfirm.Trim();
        else
            foreach (var kv in confirm) conf[kv.Key] = kv.Value;
        return Json.O("connection_id", connId, "database_map", map, "method", method, "target_id", source, "confirm", conf);
    }

    private void Render()
    {
        view.Refresh();
        Footer.Children.Clear();
        startBtn = null;
        if (step == 1)
        {
            AddButton(L.T("common.cancel"), Cancel);
            if (busy) Footer.Children.Add(BackupUi.BusyButton(L.T("backup.restore.prechecking")));
            else AddButton(L.T("backup.restore.precheck"), () => Ui.Run(Precheck), BtnKind.Primary).IsEnabled = connId.Length > 0;
        }
        else if (step == 2)
        {
            AddButton(L.T("backup.restore.back"), () => { step = 1; error = ""; Render(); }, BtnKind.Ghost);
            if (busy) Footer.Children.Add(BackupUi.BusyButton(L.T("backup.restore.start")));
            else
            {
                // 要覆盖已有数据时用危险色
                startBtn = AddButton(L.T("backup.restore.start"), () => Ui.Run(Start), items.Any(i => i.Bool("need_confirm")) ? BtnKind.Danger : BtnKind.Primary, "history");
                startBtn.IsEnabled = Confirmed;
            }
        }
        else if (!Finished) AddButton(L.T("backup.cancel"), () => Ui.Run(CancelRestore), BtnKind.Secondary, "stop");
        else AddButton(L.T("common.done"), Accept, BtnKind.Primary);
    }

    private UIElement BuildView()
    {
        var col = K.Col(12, Steps());
        if (step == 1) col.Children.Add(StepTarget());
        else if (step == 2) col.Children.Add(StepPrecheck());
        else col.Children.Add(StepRun());
        if (error.Length > 0) col.Children.Add(BackupUi.Note("danger", error));
        return col;
    }

    /// <summary>步骤条：当前步骤强调色，已完成的浅色</summary>
    private FrameworkElement Steps()
    {
        var row = K.Row(18);
        for (var n = 1; n <= 3; n++)
        {
            var on = step == n;
            var doneStep = step > n;
            var num = K.Text(n.ToString(), 11, on ? TK.AccentText : doneStep ? TK.Accent : TK.Text2, FontWeights.SemiBold);
            num.HorizontalAlignment = HorizontalAlignment.Center;
            var circle = new Border { Width = 20, Height = 20, CornerRadius = new CornerRadius(10), Child = num };
            circle.SetResourceReference(Border.BackgroundProperty, on ? TK.Accent : doneStep ? TK.AccentSoft : TK.Hover);
            row.Children.Add(K.Row(6, circle, K.Text(L.T("backup.restore.step." + n), 12.5, on ? TK.Text : TK.Text3, on ? FontWeights.SemiBold : FontWeights.Normal)));
        }
        row.Margin = new Thickness(0, 0, 0, 6);
        return row;
    }

    private FrameworkElement StepTarget()
    {
        var col = K.Col(0);
        var choices = Choices();
        var conn = K.Combo(choices.Select(c => (c.Id, c.Name + (c.IsProd ? " · PROD" : ""))), connId, v => { connId = v; Ui.Post(Render); }, 260);
        col.Children.Add(K.FormRow(L.T("backup.restore.target"), choices.Count > 0 ? K.Left(conn) : K.Text(L.T("backup.restore.noTarget"), 12, TK.Warning, wrap: true),
            L.T("backup.restore.targetHelp"), 150));
        var ok = OkFiles();
        if (ok.Count > 1)
        {
            var sources = new List<(string, string)> { ("", L.T("backup.restore.auto")) };
            sources.AddRange(ok.Select(f => (f.Str("target_id"), data.TargetName(f.Str("target_id")))));
            col.Children.Add(K.FormRow(L.T("backup.restore.source"), K.Left(K.Combo(sources, source, v => source = v, 220)), null, 150));
        }
        var opts = MethodOptions();
        // 换还原方式可能改变能不能改名（PostgreSQL：psql 不能、自研导入器能），重画这一步
        var m = K.Combo(opts.Select(x => (x, MethodLabel(x))), method, v =>
        {
            if (v == method) return;
            method = v;
            Ui.Post(Render);
        }, 220);
        m.IsEnabled = opts.Length > 1;
        // 本平台用不了的还原方式（例如没有 psql 客户端）：原因放在说明气泡里
        var unavailable = (restoreMethods ?? new List<JObj>()).Where(x => !x.Bool("available"))
            .Select(x => MethodLabel(x.Str("id")) + (x.Str("reason").Length > 0 ? (L.IsZh ? "：" : ": ") + x.Str("reason") : "")).ToList();
        col.Children.Add(K.FormRow(L.T("backup.restore.method"), K.Left(K.Row(6, m, unavailable.Count > 0 ? K.Info(string.Join("\n\n", unavailable)) : null)), null, 150));
        if (CanMap && IsEs)
        {
            // ES 的名称映射：左边是类型标签与备份里的索引、数据流、别名，右边填还原到的名称；行多时滚动（模板按原名还原，不在这里）
            if (esObjs.Count > 0) col.Children.Add(K.FormRow(L.T("backup.restore.mappingEs"), EsMapping(), L.T("backup.restore.mappingHelpEs"), 150, top: true));
        }
        else if (CanMap)
        {
            // 库名映射：左边是备份里的库（显示名按驱动，例如 Redis 的 db0），右边是还原到的库、模式或逻辑库号
            var map = K.Col(6);
            foreach (var d in run.Strs("databases"))
            {
                var db = d;
                var to = new Field(mapping.TryGetValue(db, out var cur) ? cur : db, "", mono: true);
                to.Changed += v => mapping[db] = v;
                var g = new Grid();
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(28) });
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1.2, GridUnitType.Star) });
                var src = K.Text(BackupDrivers.DbLabel(Driver, db), 12, TK.Text, mono: true);
                var arrow = K.Center(K.Icon("arrow-right", 14, TK.Text3));
                Grid.SetColumn(arrow, 1);
                Grid.SetColumn(to, 2);
                g.Children.Add(src);
                g.Children.Add(arrow);
                g.Children.Add(to);
                map.Children.Add(g);
            }
            col.Children.Add(K.FormRow(BackupDrivers.MappingLabel(Driver), map, BackupDrivers.MappingHelp(Driver), 150, top: true));
        }
        // 不能改名：SQLite 文件快照替换整个文件；其他按原名还原
        else if (method == "sqlite_file") col.Children.Add(BackupUi.Note("warning", K.Text(L.T("backup.restore.sqliteReplace"), 12, TK.Text, wrap: true)));
        else col.Children.Add(BackupUi.Note("info", K.Text(L.T("backup.restore.noRename"), 12, TK.Text, wrap: true)));
        return col;
    }

    /// <summary>ES 的名称映射行：类型标签、备份里的名称 → 还原到的名称（等宽，过长省略并悬停显示全名）</summary>
    private FrameworkElement EsMapping()
    {
        var list = K.Col(6);
        foreach (var o in esObjs)
        {
            var name = o.Name;
            var to = new Field(mapping.TryGetValue(name, out var cur) ? cur : name, "", mono: true);
            to.Changed += v => mapping[name] = v;
            var g = new Grid();
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(28) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1.2, GridUnitType.Star) });
            var src = K.Row(6, KindTag(o.Kind), K.Grow(Mono(name)));
            src.VerticalAlignment = VerticalAlignment.Center;
            var arrow = K.Center(K.Icon("arrow-right", 14, TK.Text3));
            Grid.SetColumn(arrow, 1);
            Grid.SetColumn(to, 2);
            g.Children.Add(src);
            g.Children.Add(arrow);
            g.Children.Add(to);
            list.Children.Add(g);
        }
        var scroll = K.Scroll(list);
        scroll.MaxHeight = 300;
        return scroll;
    }

    /// <summary>类型标签（细边框的小字）</summary>
    private static Border KindTag(string kind)
    {
        var b = new Border { CornerRadius = new CornerRadius(4), BorderThickness = new Thickness(1), Padding = new Thickness(5, 0, 5, 1), VerticalAlignment = VerticalAlignment.Center };
        b.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        b.Child = K.Text(BackupEsRestore.KindLabel(kind), 11, TK.Text3);
        return b;
    }

    /// <summary>等宽的名称，过长时省略并悬停显示全名</summary>
    private static TextBlock Mono(string text, string fg = TK.Text)
    {
        var t = K.Text(text, 12.5, fg, mono: true);
        t.TextTrimming = TextTrimming.CharacterEllipsis;
        t.ToolTip = text;
        return t;
    }

    /// <summary>
    /// 预检结果（同网页版）：MySQL、PostgreSQL、MongoDB、Redis 按库列出（显示名按驱动），确认时输入库名（Redis 为 db&lt;号&gt;）；
    /// SQLite、Elasticsearch 按整个连接，确认时输入连接名
    /// </summary>
    private FrameworkElement StepPrecheck()
    {
        if (IsEs) return EsPrecheck();
        var col = K.Col(8);
        var connName = data.Conn(connId)?.Name ?? connId;
        var perDb = BackupDrivers.PerDatabase(Driver);
        foreach (var it in items)
        {
            var need = it.Bool("need_confirm");
            var target = it.Str("target");
            var state = !it.Bool("exists") ? L.T("backup.restore.notExists") : it.Num("tables") > 0 ? L.T("backup.restore.tables", "n", it.Num("tables")) : L.T("backup.restore.empty");
            var inner = K.Col(8, K.Row(8, K.Icon(need ? "warning" : "success", 15, need ? TK.Warning : TK.Success),
                K.Text(perDb ? BackupDrivers.DbLabel(Driver, target) : connName, 12.5, TK.Text, FontWeights.SemiBold, mono: perDb), K.Faint(state, 12)));
            if (need)
            {
                var text = it.Str("confirm_text");
                inner.Children.Add(K.Text(perDb ? L.T("backup.restore.needConfirm", "name", text) : L.T("backup.restore.sqliteConfirm", "name", text), 12, TK.Text2, wrap: true));
                var f = new Field(confirm.TryGetValue(target, out var cur) ? cur : "", L.T("backup.restore.confirmPh", "name", text), mono: true);
                f.Changed += v =>
                {
                    confirm[target] = v;
                    if (startBtn != null) startBtn.IsEnabled = Confirmed;
                };
                f.Submitted += () => { if (Confirmed) Ui.Run(Start); };
                inner.Children.Add(f);
            }
            col.Children.Add(K.Box(inner, need ? TK.WarningSoft : null, 6, need ? TK.Warning : TK.Border, new Thickness(12, 10, 12, 10)));
        }
        if (items.Count == 0) col.Children.Add(K.Faint(L.T("common.empty"), 12));
        return col;
    }

    /// <summary>
    /// ES 的预检（同网页版）：按对象列出目标名（改了名的附原名）、目标上是否已有与现有文档数，要确认的排在前面；
    /// 有要确认的时统一输入一次连接名
    /// </summary>
    private FrameworkElement EsPrecheck()
    {
        if (items.Count == 0) return K.Faint(L.T("common.empty"), 12);
        var col = K.Col(10);
        var list = new StackPanel();
        foreach (var it in items.OrderByDescending(x => x.Bool("need_confirm")))
        {
            var need = it.Bool("need_confirm");
            var (kind, _) = BackupEsRestore.ItemOf(it.Str("source"), esKinds);
            var (_, targetName) = BackupEsRestore.ItemOf(it.Str("target"), esKinds);
            var state = !it.Bool("exists") ? L.T("backup.restore.notExists")
                : it.Num("tables") > 0 ? L.T("backup.restore.docs", "n", BackupFmt.Num(it.Num("tables"))) : L.T("backup.restore.exists");
            var name = K.Row(4, Mono(targetName), it.Str("source") != it.Str("target") ? Mono("← " + it.Str("source"), TK.Text3) : null);
            var row = K.Row(8, K.Icon(need ? "warning" : "success", 14, need ? TK.Warning : TK.Success), KindTag(kind), K.Grow(name), K.Faint(state, 12));
            var line = new Border { Child = row, Padding = new Thickness(10, 6, 10, 6), BorderThickness = new Thickness(0, list.Children.Count == 0 ? 0 : 1, 0, 0) };
            line.SetResourceReference(Border.BorderBrushProperty, TK.Border);
            if (need) line.SetResourceReference(Border.BackgroundProperty, TK.WarningSoft);
            list.Children.Add(line);
        }
        var box = K.Box(K.Scroll(list), null, 6, TK.Border, new Thickness(0));
        box.MaxHeight = 340;
        col.Children.Add(box);
        var pending = Pending;
        if (pending.Count > 0)
        {
            var connName = pending[0].Str("confirm_text");
            col.Children.Add(K.Text(L.T("backup.restore.esConfirm", "n", pending.Count, "name", connName), 12.5, TK.Text2, wrap: true));
            var f = new Field(esConfirm, L.T("backup.restore.confirmPh", "name", connName), mono: true);
            f.Changed += v =>
            {
                esConfirm = v;
                if (startBtn != null) startBtn.IsEnabled = Confirmed;
            };
            f.Submitted += () => { if (Confirmed) Ui.Run(Start); };
            col.Children.Add(f);
        }
        return col;
    }

    private FrameworkElement StepRun()
    {
        if (rec == null) return K.Faint(L.T("backup.restore.running"), 12.5);
        if (!Finished)
        {
            var pv = new BackupProgressView(data.Server, rec.Str("id"), false, rec.Obj("progress"));
            // 第一条进度到达之前先显示「正在还原」，有进度后换成进度条
            var wait = K.Row(8, K.Spin(13), K.Text(L.T("backup.restore.running"), 12.5, TK.Text2));
            void Sync() => wait.Visibility = pv.Current == null ? Visibility.Visible : Visibility.Collapsed;
            BackupLive.Changed.Watch(wait, Sync);
            Sync();
            return K.Col(8, pv, wait);
        }
        var ok = rec.Str("status") == "success";
        var col = K.Col(4, K.Text(ok ? L.T("backup.restore.done") : L.T("backup.restore.failed"), 13, TK.Text, FontWeights.SemiBold));
        if (rec.Str("error").Length > 0) col.Children.Add(K.Selectable(rec.Str("error"), 12, TK.Danger));
        if (rec.ObjOrEmpty("result").Obj("import") is { } imp)
        {
            var stmts = imp.Has("Statements") ? imp.Num("Statements") : imp.Num("statements");
            var errs = imp.Has("Errors") ? imp.Num("Errors") : imp.Num("errors");
            col.Children.Add(K.Faint(L.T("backup.restore.statements", "n", BackupFmt.Num(stmts)) + (errs > 0 ? " · " + L.T("backup.restore.errors", "n", errs) : ""), 12));
        }
        var prev = rec.ObjOrEmpty("result").Str("previous_file");
        if (prev.Length > 0) col.Children.Add(K.Selectable(L.T("backup.restore.previous", "f", prev), 12, TK.Text2));
        var note = BackupUi.Note(ok ? "success" : "danger", col);
        // 还原工具给出的提示（mysql、psql 客户端成功时的输出，MongoDB 还原跳过的集合等）
        var warns = rec.ObjOrEmpty("result").Strs("warnings").Where(w => w.Trim().Length > 0).ToList();
        if (warns.Count == 0) return note;
        return K.Col(8, note, BackupUi.Note("warning", K.Col(2, warns.Select(w => (UIElement?)K.Selectable("· " + w, 12, TK.Warning)))));
    }

    private async Task Precheck()
    {
        busy = true;
        error = "";
        Render();
        try
        {
            var r = await Core.Post(data.Server, data.P($"/runs/{run.Str("id")}/restore/precheck"), RequestBody());
            items = r.ArrOrEmpty("items").Objs().ToList();
            if (r.Str("method_error").Length > 0) error = r.Str("method_error");
            step = 2;
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally
        {
            busy = false;
            Render();
        }
    }

    private async Task Start()
    {
        if (busy || !Confirmed) return;
        busy = true;
        error = "";
        Render();
        try
        {
            var started = await Core.Post(data.Server, data.P($"/runs/{run.Str("id")}/restore"), RequestBody());
            rec = started;
            step = 3;
            done();
            // 小库可能在接口返回之前就还原完了（结束的进度消息先到）：直接取最终记录
            if (BackupLive.Get(data.Server, started.Str("id"))?.Bool("done") == true)
            {
                try { rec = await Core.Get(data.Server, data.P("/restores/" + started.Str("id"))); }
                catch { }
            }
        }
        catch (Exception e)
        {
            error = Errors.Text(e);
            // 目标在预检之后变了（409 restore_confirm_required）：重新预检拿到最新的确认要求
            if (Errors.Code(e) == "restore_confirm_required")
            {
                try { items = (await Core.Post(data.Server, data.P($"/runs/{run.Str("id")}/restore/precheck"), RequestBody())).ArrOrEmpty("items").Objs().ToList(); }
                catch { }
            }
        }
        finally
        {
            busy = false;
            Render();
        }
    }

    private async Task CancelRestore()
    {
        if (rec == null) return;
        try { await Core.Post(data.Server, data.P($"/tasks/{rec.Str("id")}/cancel")); }
        catch (Exception e)
        {
            error = Errors.Text(e);
            Render();
        }
    }

    // ================= 自测 =================

    /// <summary>自测：Elasticsearch 备份的还原向导（名称映射、预检），用构造的备份清单与预检结果，不访问网络</summary>
    public static IEnumerable<(string Name, double Width, double Height, Func<FrameworkElement> Build)> SelfTestPages()
    {
        yield return ("es-restore-mapping", 660, 0, () => Sample(false));
        yield return ("es-restore-precheck", 660, 0, () => Sample(true));
    }

    private static FrameworkElement Sample(bool precheck)
    {
        var server = AppState.Local ?? new ServerInfo { Id = "local", Kind = "local" };
        var conn = new ConnInfo { Server = server, WorkspaceId = "selftest", Id = "selftest-es", Name = "search-prod", Driver = "elasticsearch", Access = "manage", Env = "prod" };
        var run = Json.Parse(SampleRun) as JObj ?? new JObj();
        var d = new BackupRestoreWizard(new BackupData(server.Id, "selftest"), run, () => { }, new List<ConnInfo> { conn });
        // 两个对象改了名
        d.mapping["books"] = "books-restored";
        d.mapping["logs-app"] = "logs-app-restored";
        if (precheck)
        {
            d.items = (Json.Parse(SamplePrecheck) as JArr ?? new JArr()).Objs().ToList();
            d.step = 2;
        }
        d.Render();
        // 不显示窗口：把对话框内容取下来，没显示过的窗口随即关掉
        if (d.Content is Border b) b.Child = null;
        try { d.Close(); }
        catch (InvalidOperationException) { }
        return d.Root;
    }

    private const string SampleRun = """
        {"id": "selftest-run", "driver": "elasticsearch", "method": "lemi", "connection_id": "selftest-es",
         "databases": ["_", "_data_stream", "_alias", "_component_template", "_index_template"], "files": [{"target_id": "t1", "status": "ok"}],
         "manifest": {"databases": [
           {"Name": "_", "Tables": [{"Name": "books", "Rows": 12840}, {"Name": "books-archive-2025", "Rows": 98213},
             {"Name": "orders-2026.11", "Rows": 1840233}, {"Name": "orders-2026.12", "Rows": 402118}]},
           {"Name": "_data_stream", "Tables": [{"Name": "logs-app", "Rows": 5203311}, {"Name": "metrics-host", "Rows": 880412}]},
           {"Name": "_alias", "Tables": [{"Name": "books-read", "Rows": 0}, {"Name": "orders", "Rows": 0}]},
           {"Name": "_component_template", "Tables": [{"Name": "logs-mappings", "Rows": 0}]},
           {"Name": "_index_template", "Tables": [{"Name": "logs", "Rows": 0}]}]}}
        """;

    private const string SamplePrecheck = """
        [{"source": "books", "target": "books-restored", "exists": false, "tables": 0, "need_confirm": false},
         {"source": "books-archive-2025", "target": "books-archive-2025", "exists": true, "tables": 98213, "need_confirm": true, "confirm_text": "search-prod"},
         {"source": "orders-2026.11", "target": "orders-2026.11", "exists": false, "tables": 0, "need_confirm": false},
         {"source": "orders-2026.12", "target": "orders-2026.12", "exists": true, "tables": 402118, "need_confirm": true, "confirm_text": "search-prod"},
         {"source": "logs-app", "target": "logs-app-restored", "exists": false, "tables": 0, "need_confirm": false},
         {"source": "metrics-host", "target": "metrics-host", "exists": true, "tables": 880412, "need_confirm": true, "confirm_text": "search-prod"},
         {"source": "books-read", "target": "books-read", "exists": true, "tables": 0, "need_confirm": true, "confirm_text": "search-prod"},
         {"source": "orders", "target": "orders", "exists": false, "tables": 0, "need_confirm": false},
         {"source": "_component_template/logs-mappings", "target": "_component_template/logs-mappings", "exists": true, "tables": 0, "need_confirm": true, "confirm_text": "search-prod"},
         {"source": "_index_template/logs", "target": "_index_template/logs", "exists": false, "tables": 0, "need_confirm": false}]
        """;
}
