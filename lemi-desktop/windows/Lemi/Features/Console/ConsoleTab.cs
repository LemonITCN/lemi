using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 查询控制台（spec §8、网页版 modules/console）：编辑器 + 服务端会话（手动事务、取消、续取）+ 多结果标签；
/// 执行全部 / 当前语句 / 选中内容、EXPLAIN 树、历史与收藏、打开 / 保存 .sql 文件；结果是单表且带键时可直接改。
/// 非关系库（docs/drivers.md §4）：文档结果（model = document）可切换「表格 / JSON / 树」（默认视图取 LanguageSpec.DocView），
/// kind=doc 的命令结果用 JSON 查看器、kind=text 显示文本；行菜单有「查看整篇文档」与驱动追加的项。
/// 有 catalog 层（PostgreSQL）且连接设置了「显示全部数据库」时有数据库下拉，换数据库开新会话（有未提交的事务先确认）。
/// 执行前按 lang.classify 分类：禁止的语句一律不执行；危险语句 SQL 在生产库确认，其他语言在任何环境都确认（网页版 LanguageSpec.danger）。
/// </summary>
internal sealed class ConsoleTab : TabPage
{
    public override string Kind => "console";
    public override string Icon => "terminal";
    public string InitialSql = "";
    public bool Autorun;
    public string FilePath = "";
    private string savedText = "";
    /// <summary>打开的文件原来带 UTF-8 BOM：保存时照原样写回</summary>
    public bool FileBom;
    private double split = 0.5;

    public SqlEditor Editor = null!;
    private ConnInfo? conn;
    private string sid = "";
    private int sidGen;
    private bool readOnly, inTx, running;
    private List<JObj> results = new();
    private List<(int Start, int End)> stmtRanges = new();
    private int runOffset;
    private int activeResult;
    private JObj? explain;
    private DataGridView? grid;
    private int gridChanges;
    private readonly List<string> dbs = new();
    /// <summary>可切换的数据库（catalog）；只有 PostgreSQL 设置了「显示全部数据库」时有</summary>
    private readonly List<string> catalogs = new();
    /// <summary>会话所在的数据库（catalog 为空时由服务端给出默认数据库的名字）</summary>
    private string sessionCatalog = "";
    /// <summary>文档类结果的视图：table / json / tree（空 = 按语言的默认视图）</summary>
    private string docView = "";
    private Region toolbar = null!, resultTabs = null!, statusBar = null!;
    private readonly Border resultBody = new();
    private Border drawer = null!;
    private string drawerMode = "";
    private TaskCompletionSource<bool>? ready;

    protected override FrameworkElement Build()
    {
        Editor = new SqlEditor(InitialSql, PlaceholderFor(AppState.Conn(ServerId, ConnectionId))) { Server = ServerId, ConnectionId = ConnectionId, Db = Db, Catalog = Catalog };
        savedText = FilePath.Length > 0 ? InitialSql : "";
        Editor.RunRequested += all => Ui.Run(() => Run(all));
        Editor.SaveRequested += () => { if (gridChanges > 0) Ui.Run(SubmitResult); else SaveFile(); };
        Editor.TextChangedDebounced += () =>
        {
            InitialSql = Editor.Text;
            UpdateDirty();
            Workbench.Current?.Persist();
        };
        toolbar = new Region(BuildToolbar);
        resultTabs = new Region(BuildResultTabs);
        statusBar = new Region(BuildStatus);

        var split1 = new Grid();
        var r0 = new RowDefinition { Height = new GridLength(split, GridUnitType.Star), MinHeight = 60 };
        var r1 = new RowDefinition { Height = new GridLength(1 - split, GridUnitType.Star), MinHeight = 60 };
        split1.RowDefinitions.Add(r0);
        split1.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        split1.RowDefinitions.Add(r1);
        split1.Children.Add(Editor);
        var splitter = new GridSplitter { Height = 5, HorizontalAlignment = HorizontalAlignment.Stretch, ResizeDirection = GridResizeDirection.Rows, ResizeBehavior = GridResizeBehavior.PreviousAndNext };
        splitter.SetResourceReference(GridSplitter.BackgroundProperty, TK.Border);
        splitter.DragCompleted += (_, _) =>
        {
            var total = r0.ActualHeight + r1.ActualHeight;
            if (total > 0) split = r0.ActualHeight / total;
            Workbench.Current?.Persist();
        };
        Grid.SetRow(splitter, 1);
        split1.Children.Add(splitter);
        var results = new Grid();
        results.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        results.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        results.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        results.Children.Add(resultTabs);
        Grid.SetRow(resultBody, 1);
        results.Children.Add(resultBody);
        Grid.SetRow(statusBar, 2);
        results.Children.Add(statusBar);
        Grid.SetRow(results, 2);
        split1.Children.Add(results);

        drawer = new Border { Width = 300, Visibility = Visibility.Collapsed, BorderThickness = new Thickness(1, 0, 0, 0) };
        drawer.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        drawer.SetResourceReference(Border.BackgroundProperty, TK.BgAlt);
        var main = new Grid();
        main.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        main.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        main.Children.Add(split1);
        Grid.SetColumn(drawer, 1);
        main.Children.Add(drawer);

        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(toolbar);
        Grid.SetRow(main, 1);
        root.Children.Add(main);
        ShowResult();
        ready = new TaskCompletionSource<bool>();
        Ui.Run(Init);
        return root;
    }

    /// <summary>编辑器的占位：SQL 语言为写 SQL 的提示，其他语言带驱动描述里的示例写法</summary>
    private static string PlaceholderFor(ConnInfo? c)
    {
        if (c == null || NavRules.IsSql(c)) return L.T("console.placeholder");
        var ex = c.DriverInfo?.Console.Str("example") ?? "";
        return ex.Length > 0 ? L.T("console.placeholderOther", "example", ex.Split('\n')[0]) : L.T("console.placeholderPlain");
    }

    private async Task Init()
    {
        try
        {
            conn = await AppState.FindConn(ServerId, ConnectionId);
            if (conn == null)
            {
                resultBody.Child = Message(L.T("ddl.connMissing"), true);
                return;
            }
            await AppState.Drivers(ServerId);
            Editor.QueryLanguage = conn.Language;
            if (NavRules.HasCatalogs(conn))
            {
                // 有 catalog 层的驱动（PostgreSQL）里连接设置的 database 是数据库（catalog）而不是模式：误当作库传进来时清掉，
                // 由会话给出当前模式
                if (Catalog.Length == 0 && Db.Length > 0 && Db == conn.Params.Str("database"))
                {
                    Db = "";
                    SetTitle(NavRules.ConsoleTitle(conn, Catalog, ""));
                }
            }
            else if (Db.Length == 0) Db = conn.DefaultDb;
            Editor.Db = Db;
            toolbar.Refresh();
            Changed.Notify();
            _ = LoadDatabases();
            try { await OpenSession(); }
            catch (Exception e) { Toast.Error(e); }
            if (Autorun)
            {
                Autorun = false;
                await Run(true);
            }
        }
        finally { ready?.TrySetResult(true); }
    }

    private async Task LoadDatabases()
    {
        if (conn == null) return;
        try
        {
            dbs.Clear();
            if (NavRules.HasCatalogs(conn))
            {
                // 库下拉是当前数据库里的模式；连接设置了「显示全部数据库」时另有数据库下拉（对象树根层的 catalog 节点）
                var d = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases", Catalog.Length > 0 ? Json.O("catalog", Catalog) : null);
                dbs.AddRange(d.ArrOrEmpty("databases").Objs().Select(x => x.Str("name")));
                catalogs.Clear();
                if (conn.Params.Bool("show_all_databases"))
                {
                    var root = await Core.Get(ServerId, $"/connections/{ConnectionId}/nav", Json.O("path", "[]"));
                    catalogs.AddRange(root.ArrOrEmpty("nodes").Objs().Where(n => n.Str("kind") == "catalog").Select(n => n.ObjOrEmpty("ref").Str("catalog", n.Str("name"))));
                }
                toolbar.Invalidate();
                return;
            }
            JObj r;
            try { r = await Core.Get(ServerId, $"/connections/{ConnectionId}/nav", Json.O("path", "[]")); }
            catch (CoreError e) when (e.Status == 404)
            {
                var old = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases");
                dbs.AddRange(old.ArrOrEmpty("databases").Objs().Select(d => d.Str("name")));
                toolbar.Invalidate();
                return;
            }
            dbs.AddRange(r.ArrOrEmpty("nodes").Objs().Where(n => n.Str("kind") is "database").Select(n => n.ObjOrEmpty("ref").Str("db", n.Str("name"))));
            toolbar.Invalidate();
        }
        catch { }
    }

    // ================= 会话 =================

    private async Task OpenSession()
    {
        var body = Json.O("db", Db);
        if (Catalog.Length > 0) body["catalog"] = Catalog;
        var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/sessions", body);
        sid = r.Str("id");
        sidGen = Core.Generation;
        readOnly = r.Bool("read_only");
        inTx = false;
        sessionCatalog = r.Str("catalog");
        if (r.Str("database").Length > 0 && Db.Length == 0)
        {
            Db = r.Str("database");
            Editor.Db = Db;
        }
        toolbar.Invalidate();
    }

    /// <summary>当前的数据库（catalog）：标签指定的，否则会话所在的默认数据库</summary>
    private string CurrentCatalog => Catalog.Length > 0 ? Catalog : sessionCatalog.Length > 0 ? sessionCatalog : conn?.Params.Str("database") ?? "";

    /// <summary>换数据库（catalog）：结束当前会话（未提交的事务先确认，结束会话会回滚），之后的语句在新数据库的会话里执行</summary>
    private async Task SwitchCatalog(string cat)
    {
        if (conn == null || cat.Length == 0 || cat == CurrentCatalog) return;
        if (inTx && !Dialogs.Confirm(L.T("console.switchCatalogTitle"), L.T("console.switchCatalogHint"), L.T("common.confirm"), true))
        {
            toolbar.Invalidate();
            return;
        }
        var old = sid;
        sid = "";
        inTx = false;
        if (old.Length > 0) _ = Core.Delete(ServerId, $"/sessions/{old}").ContinueWith(_ => { }, TaskScheduler.Default);
        Catalog = cat;
        Db = "";
        Editor.Catalog = cat;
        Editor.Db = "";
        toolbar.Invalidate();
        await LoadDatabases();
        try { await OpenSession(); }
        catch (Exception e) { Toast.Error(e); }
        SetTitle(NavRules.ConsoleTitle(conn, Catalog, Db));
        Workbench.Current?.Persist();
    }

    private async Task<JObj> WithSession(Func<Task<JObj>> fn)
    {
        if (sid.Length == 0 || sidGen != Core.Generation) await OpenSession();
        try { return await fn(); }
        catch (CoreError e) when (e.Code is "session_gone" or "not_found" && e.Status is 404 or 410 || e.Code == "session_gone")
        {
            if (inTx) Toast.Error(L.T("console.txLost"));
            await OpenSession();
            return await fn();
        }
    }

    // ================= 执行 =================

    private static readonly Regex DangerRe = new(@"^\s*(drop|truncate)\b", RegexOptions.IgnoreCase);
    private static readonly Regex WriteRe = new(@"^\s*(update|delete)\b", RegexOptions.IgnoreCase);
    private static readonly Regex WhereRe = new(@"\bwhere\b", RegexOptions.IgnoreCase);

    public async Task<List<JObj>?> Run(bool all, string? sqlOverride = null)
    {
        if (running || conn == null) return null;
        string sql;
        int start = 0, end;
        if (sqlOverride != null)
        {
            sql = sqlOverride;
            end = sql.Length;
        }
        else (sql, start, end) = await Editor.RunTarget(all);
        if (sql.Trim().Length == 0) return null;
        // 语句切分与分类（结果与编辑器位置对应，§8.8 lang.classify）：禁止的语句一律不执行；危险语句 SQL 在生产库确认，
        // 其他语言（删库、删集合、删索引、FLUSHALL…）在任何环境都确认（网页版 LanguageSpec.danger）
        stmtRanges = new List<(int, int)>();
        try
        {
            // 原因按界面语言给（lang 参数，缺省也是核心当前的界面语言）
            var cl = await Core.Obj("lang.classify", Json.O("language", Editor.QueryLanguage, "text", sql, "lang", L.IsZh ? "zh-CN" : "en"));
            var stmts = cl.ArrOrEmpty("statements").Objs().ToList();
            foreach (var st in stmts) stmtRanges.Add((st.Int("start"), st.Int("end")));
            if (stmts.FirstOrDefault(st => st.Bool("forbidden")) is { } bad)
            {
                // 不发给服务器（服务端也会拒绝）：结果区显示原因，编辑器标出这一条
                var s0 = Math.Max(0, Math.Min(sql.Length, bad.Int("start")));
                var e0 = Math.Max(s0, Math.Min(sql.Length, bad.Int("end", sql.Length)));
                runOffset = sqlOverride != null ? -1 : start;
                stmtRanges = new List<(int, int)> { (s0, e0) };
                explain = null;
                results = new List<JObj>
                {
                    Json.O("statement", sql.Substring(s0, e0 - s0), "kind", "error", "error", L.T("win.console.forbidden", "reason", bad.Str("reason", bad.Str("keyword"))),
                        "affected", 0, "duration_ms", 0),
                };
                activeResult = 0;
                MarkErrors();
                ShowResult();
                toolbar.Invalidate();
                resultTabs.Invalidate();
                statusBar.Invalidate();
                return results;
            }
            // 要确认的语句：以核心分类为准（禁止 > 危险 / 必须确认，原因按界面语言）；分类没标、驱动登记的规则
            // （网页版 LanguageSpec.danger）要确认的也确认，原因用驱动的
            var sqlLang = NavRules.IsSql(conn);
            var hook = sqlLang ? null : DriverUi.Language(Editor.QueryLanguage)?.Danger;
            var reasonList = new List<string>();
            var needConfirm = false;
            foreach (var st in stmts)
            {
                if (st.Bool("dangerous") || st.Bool("confirm"))
                {
                    needConfirm = true;
                    reasonList.Add(st.Str("reason", st.Str("keyword")));
                    continue;
                }
                if (hook == null) continue;
                var s0 = Math.Max(0, Math.Min(sql.Length, st.Int("start")));
                var e0 = Math.Max(s0, Math.Min(sql.Length, st.Int("end", sql.Length)));
                if (hook(sql.Substring(s0, e0 - s0)) is { Length: > 0 } why)
                {
                    needConfirm = true;
                    reasonList.Add(why);
                }
            }
            if (needConfirm)
            {
                var reasons = string.Join(L.IsZh ? "；" : "; ", reasonList.Where(x => x.Length > 0).Distinct());
                if (sqlLang)
                {
                    if (conn.IsProd && !Dialogs.Confirm(L.T("console.prodDanger"), L.T("console.prodDangerHint", "name", conn.Name) + (reasons.Length > 0 ? "\n\n" + reasons : ""),
                            L.T("console.runAnyway"), true)) return null;
                }
                else if (!Dialogs.Confirm(L.T("console.dangerTitle"), L.T("console.dangerHint", "name", conn.Name, "reasons", reasons), L.T("console.runAnyway"), true)) return null;
            }
        }
        catch (Exception e)
        {
            Log.Error("lang.classify 失败：" + e.Message);
            // 分不了类时生产库照样要确认：按分号粗切检查（宁可多问一次）
            if (conn.IsProd && sql.Split(';').Any(s => DangerRe.IsMatch(s) || WriteRe.IsMatch(s) && !WhereRe.IsMatch(s))
                && !Dialogs.Confirm(L.T("console.prodDanger"), L.T("console.prodDangerHint", "name", conn.Name), L.T("console.runAnyway"), true)) return null;
        }
        runOffset = sqlOverride != null ? -1 : start;
        if (sqlOverride == null) Editor.Flash(start, end);
        running = true;
        explain = null;
        toolbar.Invalidate();
        resultTabs.Invalidate();
        resultBody.Child = K.Center(K.Row(8, K.Spin(16), K.Muted(L.T("win.console.running"))));
        try
        {
            var r = await WithSession(() => Core.Post(ServerId, $"/sessions/{sid}/execute", Json.O("sql", sql, "text", sql, "max_rows", 500)));
            results = r.ArrOrEmpty("results").Objs().ToList();
            inTx = r.Bool("in_tx");
            if (r.Str("database").Length > 0 && r.Str("database") != Db) SetDb(r.Str("database"), false);
            activeResult = Math.Max(0, results.FindIndex(x => x.Str("kind") is "rows" or "error" or "doc" or "text"));
            // DDL 成功后让补全缓存失效
            if (results.Any(x => x.Str("kind") == "exec" && x.ObjOrEmpty("class").Str("kind") is "ddl"))
                _ = Core.Call("lang.invalidate", Json.O("server", ServerId, "connection_id", ConnectionId)).ContinueWith(_ => { }, TaskScheduler.Default);
        }
        catch (Exception e)
        {
            results = new List<JObj> { Json.O("statement", sql, "kind", "error", "error", Errors.Text(e), "affected", 0, "duration_ms", 0) };
            activeResult = 0;
        }
        finally
        {
            running = false;
        }
        MarkErrors();
        ShowResult();
        toolbar.Invalidate();
        resultTabs.Invalidate();
        statusBar.Invalidate();
        return results;
    }

    private void MarkErrors()
    {
        if (runOffset < 0) return;
        for (var i = 0; i < results.Count && i < stmtRanges.Count; i++)
            if (results[i].Str("kind") == "error")
            {
                Editor.MarkError(runOffset + stmtRanges[i].Start, runOffset + stmtRanges[i].End);
                break;
            }
    }

    private async Task Cancel()
    {
        if (sid.Length == 0) return;
        try { await Core.Post(ServerId, $"/sessions/{sid}/cancel"); }
        catch (Exception e) { Toast.Error(e); }
    }

    private async Task FetchMore()
    {
        if (activeResult >= results.Count) return;
        var r = results[activeResult];
        if (!r.Bool("has_more")) return;
        try
        {
            var m = await WithSession(() => Core.Post(ServerId, $"/sessions/{sid}/fetch", Json.O("n", 1000)));
            var rows = r.ArrOrEmpty("rows");
            foreach (var row in m.ArrOrEmpty("rows")) rows.Add(row);
            r["has_more"] = m.Bool("has_more");
            // 文档结果的 JSON / 树视图：整个重画；表格视图追加行
            if (IsDocRows(r) && DocViewMode != "table") ShowResult();
            else grid?.AppendRows(m.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()));
            statusBar.Invalidate();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private async Task Explain()
    {
        var (sql, _, _) = await Editor.RunTarget(false);
        if (sql.Trim().Length == 0) return;
        try
        {
            explain = await WithSession(() => Core.Post(ServerId, $"/sessions/{sid}/explain", Json.O("sql", sql)));
            ShowResult();
            resultTabs.Invalidate();
            statusBar.Invalidate();
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private void SetDb(string db, bool callServer = true)
    {
        Db = db;
        Editor.Db = db;
        SetTitle(conn != null ? NavRules.ConsoleTitle(conn, Catalog, db) : Title.Split('·')[0].Trim() + (db.Length > 0 ? " · " + db : ""));
        toolbar.Invalidate();
        if (callServer && sid.Length > 0)
            Ui.Run(async () =>
            {
                try { await Core.Post(ServerId, $"/sessions/{sid}/use", Json.O("db", db)); }
                catch (Exception e) { Toast.Error(e); }
            });
    }

    private async Task SubmitResult()
    {
        if (grid == null || activeResult >= results.Count || conn == null) return;
        var r = results[activeResult];
        var ed = r.ObjOrEmpty("editable");
        if (!ed.Bool("ok") || grid.ChangeCount == 0) return;
        if (conn.IsProd && !Dialogs.Confirm(L.T("table.prodTitle"), L.T("table.prodHint", "n", grid.ChangeCount, "name", conn.Name), L.T("table.submit"), true)) return;
        try
        {
            var changes = await GridSubmit.Changes(grid, ed.Str("db"), ed.Str("table"));
            var body = Json.O("db", ed.Str("db"), "table", ed.Str("table"), "key", Json.A(grid.Model.KeyCols), "changes", changes, "session", sid);
            if (Catalog.Length > 0) body["catalog"] = Catalog;
            var a = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/apply", body);
            if (a.Int("failed_at", -1) >= 0)
            {
                // 非关系库不能保证在同一事务里（atomic = false）：前面几处已生效时重新执行查询显示真实数据
                var atomic = !a.Has("atomic") || a.Bool("atomic");
                if (!atomic && a.Int("applied") > 0)
                {
                    Toast.Error(L.T("table.applyFailedPartial", "n", a.Int("failed_at") + 1, "applied", a.Int("applied"), "err", a.Str("error")));
                    await Run(false, r.Str("statement"));
                }
                else Toast.Error(L.T(atomic ? "table.applyFailed" : "table.applyFailedNone", "n", a.Int("failed_at") + 1, "err", a.Str("error")));
                return;
            }
            Toast.Success(L.T("table.applied", "n", a.Int("applied")));
            await Run(false, r.Str("statement"));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>连接、会话准备好（自动执行的也已执行完）</summary>
    public Task Ready => ready?.Task ?? Task.CompletedTask;

    // ================= 智能体：workspace_run_sql =================

    public async Task<JObj> RunForAgent(string sql)
    {
        if (ready != null) await ready.Task;
        Editor.Text = sql;
        var list = await Run(true, sql);
        if (list == null) throw new InvalidOperationException(L.T("wstools.busy"));
        return Json.O("results", new JArr(results.Select((r, i) => (object?)ResultSummary(r, 20))), "in_tx", inTx, "db", Db);
    }

    private static JObj ResultSummary(JObj r, int sample)
    {
        var cols = r.ArrOrEmpty("columns").Objs().Select(c => (object?)c.Str("name")).ToList();
        var rows = r.ArrOrEmpty("rows");
        var o = Json.O("kind", r.Str("kind"), "statement", r.Str("statement"), "columns", new JArr(cols), "rows_loaded", rows.Count, "affected", r.Num("affected"),
            "error", r.Str("error").Length > 0 ? r.Str("error") : null, "duration_ms", r.Num("duration_ms"),
            "sample", new JArr(rows.Take(sample).Select(x => (object?)new JArr(((x as JArr) ?? new JArr()).Select(v => (object?)GridModel.Plain(v, "NULL", 500))))));
        // 非关系库的命令结果：文本回复与 JSON（截到 4000 个字符）
        if (r.Str("kind") == "text") o["text"] = r.Str("text");
        if (r.Str("kind") == "doc")
        {
            var doc = Json.Stringify(r["doc"]);
            o["doc"] = doc.Length > 4000 ? doc.Substring(0, 4000) + "…" : doc;
        }
        return o;
    }

    public override JObj ReadState(int maxRows)
    {
        var st = base.ReadState(maxRows);
        st["db"] = Db;
        st["sql"] = Editor?.Text ?? InitialSql;
        st["in_tx"] = inTx;
        st["results"] = new JArr(results.Select(r => (object?)ResultSummary(r, 0)));
        var shown = results.FirstOrDefault(x => x.Str("kind") == "rows");
        if (shown != null)
        {
            var s = ResultSummary(shown, maxRows);
            st["visible_rows_sample"] = Json.O("columns", s["columns"], "rows", s["sample"]);
        }
        st["total_loaded"] = results.Sum(r => r.ArrOrEmpty("rows").Count);
        if (grid != null) st["selection"] = grid.SelectionJson(maxRows);
        if (conn != null && !NavRules.Relational(conn))
        {
            st["language"] = Editor?.QueryLanguage ?? conn.Language;
            if (Catalog.Length > 0) st["catalog"] = Catalog;
        }
        return st;
    }

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var items = new List<UIElement?>
        {
            K.Tip(K.Button(L.T("console.run"), () => Ui.Run(() => Run(false)), "play", BtnKind.Primary, !running && conn != null), L.T("console.runHint")),
            K.IconButton("play-all", L.T("console.runAll") + " (Ctrl+Shift+Enter)", () => Ui.Run(() => Run(true))),
            Disabled(K.IconButton("stop", L.T("console.cancel"), () => Ui.Run(Cancel)), !running),
        };
        if (conn?.DriverInfo?.SupportsExplain != false) items.Add(K.IconButton("explain", L.T("console.explain"), () => Ui.Run(Explain)));
        items.Add(K.IconButton("format", L.T("console.format"), () => Ui.Run(Editor.Format)));
        items.Add(K.VLine());
        // 数据库（catalog）下拉：PostgreSQL 设置了「显示全部数据库」时，换数据库会开新的会话
        if (catalogs.Count > 1)
        {
            var cur = CurrentCatalog;
            var opts = catalogs.Select(x => (x, x)).ToList();
            var cb = K.Combo(opts, cur, v => Ui.Run(() => SwitchCatalog(v)), 120);
            cb.MaxWidth = 200;
            K.Tip(cb, L.T("console.catalog"));
            items.Add(cb);
        }
        if (dbs.Count > 1 || dbs.Count == 1 && dbs[0] != Db)
        {
            var opts = new List<(string, string)> { ("", L.T("console.noDb")) };
            // 库的显示名按驱动（Redis 的 0 显示为 db0）
            opts.AddRange(dbs.Select(d => (d, conn != null ? NavRules.DbLabel(conn, d) : d)));
            var cb = K.Combo(opts, Db, v => SetDb(v), 140);
            cb.MaxWidth = 220;
            K.Tip(cb, L.T("win.console.database"));
            items.Add(cb);
        }
        if (!readOnly && conn?.DriverInfo?.SupportsTransactions != false)
        {
            items.Add(K.VLine());
            if (!inTx) items.Add(K.ToolButton(L.T("console.begin"), "commit", () => Ui.Run(() => Run(false, "BEGIN"))));
            else
            {
                items.Add(K.Badge(L.T("console.inTx"), TK.Warning, TK.WarningSoft));
                items.Add(K.ToolButton(L.T("console.commit"), "check", () => Ui.Run(() => Run(false, "COMMIT"))));
                items.Add(K.ToolButton(L.T("console.rollback"), "rollback", () => Ui.Run(() => Run(false, "ROLLBACK"))));
            }
        }
        items.Add(K.Spacer());
        if (readOnly) items.Add(K.Tip(K.Badge(L.T("table.readOnly")), L.T("console.readOnlyHint")));
        if (conn?.IsProd == true) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        items.Add(K.IconButton("history", L.T("win.console.history"), () => ToggleDrawer("history"), 16, 26, drawerMode == "history"));
        items.Add(K.IconButton("star", L.T("win.saved.title"), () => ToggleDrawer("saved"), 16, 26, drawerMode == "saved"));
        items.Add(K.IconButton("file", L.T("menu.open_file") + " (Ctrl+O)", OpenFile));
        items.Add(K.IconButton("save", L.T("menu.save_file") + " (Ctrl+S)", () => SaveFile()));
        var row = K.Row(4, items);
        row.Margin = new Thickness(8, 4, 8, 4);
        var b = K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
        return b;
    }

    private static T Disabled<T>(T e, bool disabled) where T : UIElement
    {
        e.IsEnabled = !disabled;
        return e;
    }

    private UIElement BuildResultTabs()
    {
        var items = new List<UIElement?>();
        if (explain != null)
        {
            items.Add(ResultTab(L.T("console.explain"), "explain", true, false, () => { }));
            items.Add(K.Spacer());
            items.Add(K.IconButton("close", L.T("common.close"), () => { explain = null; ShowResult(); resultTabs.Invalidate(); statusBar.Invalidate(); }, 13, 24));
        }
        else
        {
            for (var i = 0; i < results.Count; i++)
            {
                var r = results[i];
                var k = r.Str("kind");
                var label = k switch
                {
                    "rows" or "doc" or "text" => L.T("console.result") + " " + (i + 1),
                    "error" => L.T("console.error"),
                    _ => L.T("console.exec") + " " + (i + 1),
                };
                var idx = i;
                var icon = k switch { "rows" => "table", "error" => "error", "doc" => "code", "text" => "text", _ => "check" };
                items.Add(ResultTab(label, icon, i == activeResult, k == "error", () =>
                {
                    if (grid != null && gridChanges > 0 && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", gridChanges), L.T("table.discard"), true)) return;
                    activeResult = idx;
                    ShowResult();
                    resultTabs.Invalidate();
                    statusBar.Invalidate();
                }));
            }
            items.Add(K.Spacer());
        }
        var row = K.Row(0, items);
        var sv = new ScrollViewer { Content = row, HorizontalScrollBarVisibility = ScrollBarVisibility.Hidden, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled, Focusable = false };
        var b = K.Box(sv, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
        b.Height = 30;
        b.Visibility = results.Count > 0 || explain != null ? Visibility.Visible : Visibility.Collapsed;
        return b;
    }

    private static FrameworkElement ResultTab(string text, string icon, bool active, bool error, Action click)
    {
        var b = new Btn
        {
            Padding = new Thickness(12, 0, 12, 0), Height = 29, CornerRadius = new CornerRadius(0), NormalKey = active ? TK.Bg : null, BorderThickness = new Thickness(0, 0, 1, 0),
            Child = K.Row(5, K.Icon(icon, 13), K.Label(text, 12, active ? FontWeights.SemiBold : FontWeights.Normal)),
        };
        b.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        b.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, error ? TK.Danger : active ? TK.Text : TK.Text2);
        b.UpdateLook();
        b.Click += click;
        return b;
    }

    private UIElement BuildStatus()
    {
        if (explain != null || activeResult >= results.Count) return new Border { Height = 0 };
        var r = results[activeResult];
        var items = new List<UIElement?>();
        if (r.Str("kind") == "rows")
        {
            var n = r.ArrOrEmpty("rows").Count;
            items.Add(K.Text($"{n}{(r.Bool("has_more") ? "+" : "")} {L.T("table.rows")}", 12, TK.Text2));
            if (r.Bool("has_more")) items.Add(K.Link(L.T("console.fetchMore"), () => Ui.Run(FetchMore)));
        }
        items.Add(K.Text("· " + Fmt.Ms(r.Num("duration_ms")), 12, TK.Text2));
        var ed = r.ObjOrEmpty("editable");
        if (r.Str("kind") == "rows" && !ed.Bool("ok") && ed.Str("reason").Length > 0)
        {
            var reason = K.Text("· " + ed.Str("reason"), 12, TK.Text3);
            reason.MaxWidth = 420;
            items.Add(reason);
        }
        items.Add(K.Spacer());
        if (r.Str("kind") == "rows" && conn != null)
            items.Add(K.IconButton("download", L.T("table.export"), () => ExportDialog.OpenQuery(conn, Db, r.Str("statement"), Catalog), 15, 24));
        if (gridChanges > 0)
        {
            items.Add(K.IconButton("undo", L.T("table.revertAll"), () => grid?.RevertAll(), 15, 24));
            items.Add(K.Button(L.T("table.submit") + " " + gridChanges, () => Ui.Run(SubmitResult), "check", BtnKind.Primary, height: 22));
        }
        var row = K.Row(6, items);
        row.Margin = new Thickness(12, 0, 8, 0);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 1, 0, 0));
        b.Height = 30;
        return b;
    }

    private void ShowResult()
    {
        grid = null;
        gridChanges = 0;
        UpdateDirty();
        if (explain != null)
        {
            resultBody.Child = new ExplainView(explain, Editor.QueryLanguage);
            return;
        }
        if (activeResult >= results.Count)
        {
            var hint = K.Col(6, K.Center(K.Muted(L.T("console.emptyHint"))),
                K.Center(K.Faint("Ctrl+Enter " + L.T("console.run") + "  ·  Ctrl+Shift+Enter " + L.T("console.runAll") + "  ·  Ctrl+Space " + L.T("win.console.complete"))));
            hint.VerticalAlignment = VerticalAlignment.Center;
            resultBody.Child = hint;
            return;
        }
        var r = results[activeResult];
        switch (r.Str("kind"))
        {
            case "rows":
            {
                if (!IsDocRows(r))
                {
                    grid = BuildGrid(r);
                    resultBody.Child = grid;
                    break;
                }
                // 文档结果：表格 / JSON / 树
                var mode = DocViewMode;
                var seg = new Segmented(new[] { ("table", L.T("console.viewTable")), ("json", "JSON"), ("tree", L.T("console.viewTree")) }, mode);
                seg.Changed += m =>
                {
                    if (grid != null && gridChanges > 0 && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", gridChanges), L.T("table.discard"), true))
                    {
                        seg.Value = DocViewMode;
                        return;
                    }
                    docView = m;
                    Workbench.Current?.Persist();
                    ShowResult();
                    statusBar.Invalidate();
                };
                FrameworkElement content;
                if (mode == "table")
                {
                    grid = BuildGrid(r);
                    content = grid;
                }
                else
                {
                    var names = r.ArrOrEmpty("columns").Objs().Select(c => c.Str("name")).ToList();
                    var docs = DocCells.RowsToDocs(names, r.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()));
                    if (mode == "json")
                    {
                        var ed = new SqlEditor(Json.Pretty(docs)) { QueryLanguage = "json" };
                        ed.Editor.IsReadOnly = true;
                        content = ed;
                    }
                    else content = new JsonTreeView(docs, 0);
                }
                var bar = K.Box(K.Row(8, seg), TK.Bg, 0, TK.Border, new Thickness(8, 5, 8, 5), new Thickness(0, 0, 0, 1));
                var host = new Grid();
                host.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
                host.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
                host.Children.Add(bar);
                Grid.SetRow(content, 1);
                host.Children.Add(content);
                resultBody.Child = host;
                break;
            }
            case "doc":
                // 命令返回的 JSON（Mongo 命令结果、ES 响应、Redis 复杂回复）：树 / 文本
                resultBody.Child = new JsonDocView(r["doc"], DocViewMode == "json" ? "text" : "tree");
                break;
            case "text":
            {
                var tb = K.Selectable(r.Str("text"), 12.5, TK.Text, mono: true, wrap: false);
                tb.Margin = new Thickness(12, 10, 12, 10);
                resultBody.Child = K.Scroll(tb, true);
                break;
            }
            case "error":
                resultBody.Child = Message(r.Str("error"), true, r.Str("statement"));
                break;
            default:
            {
                var msg = L.T("console.affected", "n", r.Num("affected")) + (r.Num("last_insert_id") > 0 ? " · LAST_INSERT_ID = " + Json.FormatNumber(r.Num("last_insert_id")) : "");
                resultBody.Child = Message(msg, false, r.Str("statement"));
                break;
            }
        }
    }

    // ================= 文档结果 =================

    /// <summary>行来自文档（model = document）：可切换「表格 / JSON / 树」</summary>
    private static bool IsDocRows(JObj r) => r.Str("kind") == "rows" && r.Str("model") == "document";

    /// <summary>文档结果的视图：标签记住的选择，否则按语言的默认视图（mongo、es 为 json）</summary>
    private string DocViewMode => docView.Length > 0 ? docView : DriverUi.Language(Editor?.QueryLanguage ?? conn?.Language ?? "")?.DocView is { Length: > 0 } v ? v : "table";

    /// <summary>服务端只认当前结果集（最后一个返回行的结果）：整篇文档只能取这个结果里的行</summary>
    private int LastRowsResult => results.FindLastIndex(x => x.Str("kind") == "rows");

    /// <summary>表格的数据模型：结果标明了就按结果，否则关系库为 relational、其余按连接的模型</summary>
    private string GridModelOf(JObj r) => r.Str("model") is { Length: > 0 } m ? m : NavRules.ModelOf(conn);

    private DataGridView BuildGrid(JObj r)
    {
        var g = new DataGridView { QueryLanguage = Editor.QueryLanguage, DataModel = GridModelOf(r) };
        var ed = r.ObjOrEmpty("editable");
        var cols = r.ArrOrEmpty("columns").Objs().Select(GridColumn.From).ToList();
        var rows = r.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()).ToList();
        g.SetData(cols, rows, ed.Bool("ok") && conn?.CanWrite == true && !readOnly, ed.Strs("key"), ed.Str("table"), ed.Str("db"));
        g.ChangesChanged += n =>
        {
            gridChanges = n;
            UpdateDirty();
            statusBar.Invalidate();
        };
        g.SubmitRequested += () => Ui.Run(SubmitResult);
        if (ed.Bool("ok"))
            g.LoadFull = async (row, col) =>
            {
                var key = new JObj();
                foreach (var k in g.Model.KeyCols)
                {
                    var i = g.Model.Columns.FindIndex(c => c.EditName == k);
                    key[k] = i >= 0 ? g.Model.Original(row, i) : null;
                }
                var body = Json.O("db", ed.Str("db"), "table", ed.Str("table"), "column", g.Model.Columns[col].EditName, "key", key);
                if (Catalog.Length > 0) body["catalog"] = Catalog;
                var v = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/cell", body);
                return v["value"];
            };
        // 非关系库：行菜单有「查看整篇文档」与驱动追加的项
        if (conn != null && !NavRules.Relational(conn)) g.ExtraMenu = (row, _) => DocRowMenu(r, row);
        return g;
    }

    private IEnumerable<MenuSpec?> DocRowMenu(JObj r, int row)
    {
        var items = new List<MenuSpec?>();
        var rows = r.ArrOrEmpty("rows");
        if (conn == null || row < 0 || row >= rows.Count) return items;
        var idx = results.IndexOf(r);
        var current = idx >= 0 && idx == LastRowsResult;
        if (IsDocRows(r) && current) items.Add(new MenuSpec(L.T("console.viewDocument"), () => Ui.Run(() => ShowDocument(row)), "code"));
        if (DriverUi.For(conn)?.RowMenu is { } hook)
        {
            var ed = r.ObjOrEmpty("editable");
            var cols = r.ArrOrEmpty("columns").Objs().Select(c => c.Str("name")).ToList();
            var cells = (rows[row] as JArr) ?? new JArr();
            var dict = new Dictionary<string, object?>(StringComparer.Ordinal);
            for (var i = 0; i < cols.Count; i++) dict[cols[i]] = i < cells.Count ? cells[i] : null;
            var statement = r.Str("statement");
            var ctx = new RowContext
            {
                Conn = conn, Db = ed.Str("db", Db), Table = ed.Str("table"), Catalog = Catalog, Row = dict, KeyCols = ed.Strs("key"),
                Editable = ed.Bool("ok") && conn.CanWrite && !readOnly,
                FullDocument = () => current ? FetchDocument(row) : Task.FromResult<JObj?>(null),
                Reload = () => Ui.Run(() => Run(false, statement)),
            };
            try { items.AddRange(hook(ctx)); }
            catch (Exception e) { Log.Error("驱动行菜单出错：" + e.Message); }
        }
        return items;
    }

    /// <summary>当前结果集第 row 行的整篇文档（GET /sessions/{sid}/document?row=，顶层值按单元格编码）</summary>
    private async Task<JObj?> FetchDocument(int row)
    {
        if (sid.Length == 0) return null;
        var r = await Core.Get(ServerId, $"/sessions/{sid}/document", Json.O("row", row.ToString(System.Globalization.CultureInfo.InvariantCulture)));
        return r["document"] as JObj ?? (r.Has("document") ? Json.O("value", r["document"]) : null);
    }

    private async Task ShowDocument(int row)
    {
        try
        {
            var doc = await FetchDocument(row);
            JsonDocView.ShowDialog(L.T("console.document"), DocCells.CellsToDoc(doc));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private static FrameworkElement Message(string text, bool error, string statement = "")
    {
        var stmt = statement.Length > 400 ? statement.Substring(0, 400) + "…" : statement;
        var col = K.Col(8,
            stmt.Length > 0 ? K.Text(stmt, 12, TK.Text2, mono: true, wrap: true) : null,
            K.Selectable(text, 12.5, error ? TK.Danger : TK.Text, mono: true));
        var box = K.Box(col, error ? TK.DangerSoft : TK.BgAlt, 6, null, new Thickness(14, 12, 14, 12));
        box.Margin = new Thickness(12);
        box.VerticalAlignment = VerticalAlignment.Top;
        return K.Scroll(box);
    }

    private void UpdateDirty() => Dirty = gridChanges > 0 || FilePath.Length > 0 && (Editor?.Text ?? InitialSql) != savedText;

    // ================= 历史与收藏 =================

    private void ToggleDrawer(string mode)
    {
        drawerMode = drawerMode == mode ? "" : mode;
        drawer.Visibility = drawerMode.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        toolbar.Invalidate();
        if (drawerMode == "history") drawer.Child = new HistoryPanel(this);
        else if (drawerMode == "saved") drawer.Child = new SavedPanel(this);
    }

    /// <summary>把一段 SQL 放进编辑器：编辑器是空的就替换，否则插到光标处另起一行</summary>
    public void InsertSql(string sql)
    {
        var doc = Editor.Editor.Document;
        if (doc.TextLength == 0 || Editor.Text.Trim().Length == 0) Editor.Text = sql;
        else
        {
            var at = Editor.Editor.CaretOffset;
            var prefix = at > 0 && doc.GetCharAt(at - 1) != '\n' ? "\n" : "";
            doc.Insert(at, prefix + sql + "\n");
        }
        Editor.FocusEditor();
    }

    private sealed class HistoryPanel : Border
    {
        private readonly ConsoleTab tab;
        private readonly Field search = new("", "");
        private readonly StackPanel list = new();

        public HistoryPanel(ConsoleTab tab)
        {
            this.tab = tab;
            search.Placeholder = L.T("common.search");
            search.Changed += _ => Ui.Coalesce(this, () => Ui.Run(Load));
            var head = K.Row(6, K.Semi(L.T("win.console.history")), K.Spacer(), K.IconButton("close", L.T("common.close"), () => tab.ToggleDrawer("history"), 13, 22));
            head.Margin = new Thickness(10, 6, 6, 6);
            search.Margin = new Thickness(10, 0, 10, 6);
            var g = new Grid();
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
            g.Children.Add(head);
            Grid.SetRow(search, 1);
            g.Children.Add(search);
            var sv = K.Scroll(list);
            Grid.SetRow(sv, 2);
            g.Children.Add(sv);
            Child = g;
            Ui.Run(Load);
        }

        private async Task Load()
        {
            try
            {
                var r = await Core.Get(tab.ServerId, $"/connections/{tab.ConnectionId}/history", Json.O("q", search.Text.Trim(), "limit", "100"));
                list.Children.Clear();
                foreach (var h in r.ArrOrEmpty("history").Objs())
                {
                    var sql = h.Str("sql");
                    var line = sql.Replace('\n', ' ').Replace('\r', ' ');
                    var meta = K.Row(6, K.Dot(h.Bool("ok") ? Theme.Success : Theme.Danger, 6), K.Faint(Fmt.Relative(h.Num("at")), 11), K.Faint(Fmt.Ms(h.Num("duration_ms")), 11),
                        h.Str("database").Length > 0 ? K.Faint(h.Str("database"), 11) : null);
                    var text = K.Text(line.Length > 200 ? line.Substring(0, 200) : line, 12, TK.Text, mono: true);
                    var b = new Btn { Padding = new Thickness(10, 6, 10, 6), CornerRadius = new CornerRadius(5), Margin = new Thickness(4, 0, 4, 0), Child = K.Col(3, text, meta) };
                    K.Tip(b, (sql.Length > 1200 ? sql.Substring(0, 1200) + "…" : sql) + (h.Str("error").Length > 0 ? "\n\n" + h.Str("error") : ""));
                    b.Click += () => tab.InsertSql(sql);
                    b.ContextMenu = K.Menu(new MenuSpec?[]
                    {
                        new(L.T("win.console.insert"), () => tab.InsertSql(sql), "plus"),
                        new(L.T("common.copy"), () => Clipboard2.SetText(sql), "copy"),
                        new(L.T("win.console.saveFavorite"), () => Ui.Run(() => SavedPanel.Save(tab, sql)), "star"),
                    });
                    list.Children.Add(b);
                }
                if (list.Children.Count == 0) list.Children.Add(K.Margin(K.Faint(L.T("common.empty")), 12));
            }
            catch (Exception e) { list.Children.Add(K.Margin(K.Error(Errors.Text(e)), 12)); }
        }
    }

    private sealed class SavedPanel : Border
    {
        private readonly ConsoleTab tab;
        private readonly StackPanel list = new();

        public SavedPanel(ConsoleTab tab)
        {
            this.tab = tab;
            var head = K.Row(6, K.Semi(L.T("win.saved.title")), K.Spacer(),
                K.IconButton("plus", L.T("win.console.saveFavorite"), () => Ui.Run(async () => { await Save(tab, tab.Editor.Text); await Load(); }), 14, 22),
                K.IconButton("close", L.T("common.close"), () => tab.ToggleDrawer("saved"), 13, 22));
            head.Margin = new Thickness(10, 6, 6, 6);
            var g = new Grid();
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
            g.Children.Add(head);
            var sv = K.Scroll(list);
            Grid.SetRow(sv, 1);
            g.Children.Add(sv);
            Child = g;
            Ui.Run(Load);
        }

        public static async Task Save(ConsoleTab tab, string sql)
        {
            if (sql.Trim().Length == 0) return;
            var name = Dialogs.Prompt(L.T("win.console.saveFavorite"), L.T("common.name"), sql.Trim().Split('\n')[0].Trim().TrimEnd(';'));
            if (name == null) return;
            try
            {
                await Core.Post(tab.ServerId, $"/workspaces/{tab.WorkspaceId}/saved-queries", Json.O("name", name, "sql", sql, "connection_id", tab.ConnectionId, "folder", "", "shared", false));
                Toast.Success(L.T("common.saved"));
            }
            catch (Exception e) { Toast.Error(e); }
        }

        private async Task Load()
        {
            try
            {
                var r = await Core.Get(tab.ServerId, $"/workspaces/{tab.WorkspaceId}/saved-queries");
                list.Children.Clear();
                foreach (var q in r.ArrOrEmpty("queries").Objs().Where(q => q.Str("connection_id").Length == 0 || q.Str("connection_id") == tab.ConnectionId))
                {
                    var sql = q.Str("sql");
                    var b = new Btn
                    {
                        Padding = new Thickness(10, 6, 10, 6), CornerRadius = new CornerRadius(5), Margin = new Thickness(4, 0, 4, 0),
                        Child = K.Col(2, K.Row(6, K.Icon(q.Bool("shared") ? "users" : "star", 12, TK.Text3), K.Text(q.Str("name"), 12, TK.Text, FontWeights.Medium)),
                            K.Text(sql.Replace('\n', ' '), 11.5, TK.Text3, mono: true)),
                    };
                    K.Tip(b, sql.Length > 1200 ? sql.Substring(0, 1200) + "…" : sql);
                    b.Click += () => tab.InsertSql(sql);
                    var id = q.Str("id");
                    b.ContextMenu = K.Menu(new MenuSpec?[]
                    {
                        new(L.T("win.console.insert"), () => tab.InsertSql(sql), "plus"),
                        new(L.T("common.copy"), () => Clipboard2.SetText(sql), "copy"),
                        MenuSpec.Sep,
                        new(L.T("common.delete"), () => Ui.Run(async () =>
                        {
                            try
                            {
                                await Core.Delete(tab.ServerId, $"/workspaces/{tab.WorkspaceId}/saved-queries/{id}");
                                await Load();
                            }
                            catch (Exception e) { Toast.Error(e); }
                        }), "trash", Danger: true),
                    });
                    list.Children.Add(b);
                }
                if (list.Children.Count == 0) list.Children.Add(K.Margin(K.Faint(L.T("common.empty")), 12));
            }
            catch (Exception e) { list.Children.Add(K.Margin(K.Error(Errors.Text(e)), 12)); }
        }
    }

    // ================= 文件 =================

    private void OpenFile()
    {
        var dlg = new Microsoft.Win32.OpenFileDialog { Filter = "SQL|*.sql;*.txt|*.*|*.*" };
        if (dlg.ShowDialog() != true) return;
        Ui.Run(async () =>
        {
            var r = await Core.Obj("file.read_text", Json.O("path", dlg.FileName));
            Editor.Text = r.Str("text");
            FileBom = r.Bool("bom");
            FilePath = dlg.FileName;
            savedText = Editor.Text;
            SetTitle(IOPath.GetFileName(FilePath));
            UpdateDirty();
        });
    }

    public void SaveFile(bool saveAs = false)
    {
        var path = FilePath;
        if (path.Length == 0 || saveAs)
        {
            var dlg = new Microsoft.Win32.SaveFileDialog { Filter = "SQL|*.sql|*.*|*.*", FileName = path.Length > 0 ? IOPath.GetFileName(path) : ChartBlock.SafeName(Title) + ".sql" };
            if (dlg.ShowDialog() != true) return;
            path = dlg.FileName;
        }
        var text = Editor.Text;
        Ui.Run(async () =>
        {
            await Core.Call("file.write_text", Json.O("path", path, "text", text, "bom", FileBom));
            FilePath = path;
            savedText = text;
            SetTitle(IOPath.GetFileName(path));
            UpdateDirty();
            Toast.Success(L.T("common.saved"));
        });
    }

    // ================= 生命周期 =================

    public override JObj Persist()
    {
        var o = base.Persist();
        var text = Editor?.Text ?? InitialSql;
        o["sql"] = text.Length > 256 * 1024 ? text.Substring(0, 256 * 1024) : text;
        o["split"] = split;
        o["file"] = FilePath;
        o["bom"] = FileBom;
        if (docView.Length > 0) o["doc_view"] = docView;
        return o;
    }

    public override void Restore(JObj o)
    {
        InitialSql = o.Str("sql");
        split = Math.Max(0.15, Math.Min(0.85, o.Num("split", 0.5)));
        FilePath = o.Str("file");
        FileBom = o.Bool("bom");
        docView = o.Str("doc_view");
    }

    public override string? Pending => inTx ? L.T("client.console.pending_tx_short") : gridChanges > 0 ? L.T("table.pending", "n", gridChanges) : null;

    public override bool ConfirmClose()
    {
        if (inTx && !Dialogs.Confirm(L.T("client.console.close_tx_title"), L.T("client.console.close_tx_hint"), L.T("console.rollback"), true)) return false;
        if (gridChanges > 0 && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", gridChanges), L.T("table.discard"), true)) return false;
        if (FilePath.Length > 0 && Editor != null && Editor.Text != savedText && !Dialogs.Confirm(L.T("win.console.unsavedTitle"), L.T("win.console.unsavedHint", "name", IOPath.GetFileName(FilePath)), L.T("table.discard"), true)) return false;
        return true;
    }

    public override void OnClosed()
    {
        if (sid.Length > 0) _ = Core.Delete(ServerId, $"/sessions/{sid}").ContinueWith(_ => { }, TaskScheduler.Default);
    }

    public override void OnActivated()
    {
        if (HasView) Ui.Post(() => Editor.FocusEditor(), System.Windows.Threading.DispatcherPriority.Input);
    }

    public override void OnKey(KeyEventArgs e)
    {
        if (Keyboard.Modifiers == (ModifierKeys.Control | ModifierKeys.Shift) && e.Key == System.Windows.Input.Key.S)
        {
            e.Handled = true;
            SaveFile(true);
        }
        else if (Keyboard.Modifiers == ModifierKeys.Control && e.Key == System.Windows.Input.Key.S && gridChanges > 0)
        {
            e.Handled = true;
            Ui.Run(SubmitResult);
        }
    }
}

/// <summary>表格提交：grid.changeset 组装变更集；核心不认识这个方法时退回本地组装（spec §9.2）</summary>
internal static class GridSubmit
{
    public static async Task<JArr> Changes(DataGridView grid, string db, string table)
    {
        var m = grid.Model;
        try
        {
            var r = await Core.Obj("grid.changeset", Json.O("db", db, "table", table, "key", Json.A(m.KeyCols), "columns", m.ColumnsJson(), "edits", m.EditsForCore()));
            if (r.Arr("changes") is { } ch) return ch;
            if (r["$value"] is JArr arr) return arr;
            return m.BuildChangesLocal();
        }
        catch (CoreError e) when (e.Code is "not_implemented" || e.Code == "bad_request" && e.Message.IndexOf("grid.changeset", StringComparison.OrdinalIgnoreCase) >= 0)
        {
            Log.Info("核心没有 grid.changeset，退回本地组装变更集");
            return m.BuildChangesLocal();
        }
    }
}
