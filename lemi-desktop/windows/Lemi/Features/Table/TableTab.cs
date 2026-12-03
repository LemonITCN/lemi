using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 表格页（spec §9、网页版 modules/table）：打开一张表的数据，WHERE / ORDER BY（带补全）筛选、分页、精确计数，
/// 像 Excel 一样编辑后一次提交（grid.changeset + /data/apply，提交前可看将执行的 SQL），外键跳转、导出导入、设计表、DDL。
/// 非关系库（docs/drivers.md §5）：筛选与排序按数据模型解释（文档：过滤器 / 排序 JSON 与投影；搜索：Query DSL 或 query string），
/// 响应里没有表结构；有 cursor 时按 cursor 翻页（ES 深分页）；Redis 键在表格上方显示键信息；修改不在同一事务里时预览与报错都会标出；
/// 行菜单追加驱动的项（DriverUi.RowMenu），「在控制台打开」用驱动登记的浏览查询，工具栏的结构按钮打开结构标签。
/// </summary>
internal sealed class TableTab : TabPage
{
    public override string Kind => "table";
    public override string Icon => "table";
    public string Table = "";
    public override string ObjectName => Table;
    public string Where = "", OrderBy = "";
    /// <summary>文档库的投影 JSON（只取哪些字段）</summary>
    public string Projection = "";
    public List<string>? OnlyColumns;
    private int limit = Settings.PageSize;
    private int offset;
    /// <summary>非关系库按 cursor 翻页：当前页的 cursor 与之前各页的 cursor（上一页时弹出）</summary>
    private string cursor = "";
    private readonly Stack<string> cursorStack = new();
    private string sortCol = "", sortDir = "";
    private ConnInfo? conn;
    private JObj? result, info, keyInfo;
    private bool loading;
    private string error = "";
    private long? total;
    private bool counting;
    private int changes;
    private DataGridView grid = null!;
    private SqlLine whereBox = null!, orderBox = null!, projBox = null!;
    private Region toolbar = null!, status = null!, filterBar = null!, keyBar = null!;
    private readonly Border body = new();
    private int loadSeq;
    private TaskCompletionSource<bool> loaded = new();

    public Task Loaded => loaded.Task;
    public DataGridView ResultGrid => grid;

    /// <summary>数据模型：relational | document | keyvalue | search</summary>
    private string Model => NavRules.ModelOf(conn);
    private bool Relational => Model == "relational";

    protected override FrameworkElement Build()
    {
        grid = new DataGridView();
        grid.SortRequested = (col, dir) =>
        {
            sortCol = dir.Length > 0 ? col : "";
            sortDir = dir;
            OrderBy = "";
            orderBox.Text = "";
            Ui.Run(() => Load(false));
        };
        grid.FilterRequested = cond =>
        {
            Where = DocCells.MergeFilter(Model, Where, cond);
            whereBox.Text = Where;
            Ui.Run(() => Load(false));
        };
        grid.SubmitRequested = () => Ui.Run(() => Apply(false));
        grid.ChangesChanged += n =>
        {
            changes = n;
            Dirty = n > 0;
            toolbar.Invalidate();
            status.Invalidate();
        };
        grid.ExtraMenu = RowMenu;
        grid.LoadFull = LoadFull;
        CreateBoxes("relational");
        toolbar = new Region(BuildToolbar);
        status = new Region(BuildStatus);
        filterBar = new Region(BuildFilters);
        keyBar = new Region(BuildKeyBar);
        body.Child = grid;
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.Children.Add(toolbar);
        Grid.SetRow(filterBar, 1);
        root.Children.Add(filterBar);
        Grid.SetRow(keyBar, 2);
        root.Children.Add(keyBar);
        Grid.SetRow(body, 3);
        root.Children.Add(body);
        Grid.SetRow(status, 4);
        root.Children.Add(status);
        Ui.Run(Init);
        return root;
    }

    /// <summary>筛选输入框：标签、占位按数据模型（示例里的花括号不能写进文案，作为参数传入）</summary>
    private void CreateBoxes(string model)
    {
        var (wherePh, orderPh) = model switch
        {
            "document" => (L.T("table.examplePh", "example", "{\"age\": {\"$gt\": 18}}"), L.T("table.exampleShort", "example", "{\"age\": -1}")),
            "search" => (L.T("table.esWherePh", "example", "status:paid AND amount:>100"), L.T("table.exampleShort", "example", "created_at:desc")),
            _ => (L.T("table.wherePh"), ""),
        };
        whereBox = new SqlLine(Where, wherePh);
        orderBox = new SqlLine(OrderBy, orderPh);
        projBox = new SqlLine(Projection, L.T("table.exampleShort", "example", "{\"name\": 1, \"age\": 1}"));
        whereBox.Submitted += () => { Where = whereBox.Text; Ui.Run(() => Load(false)); };
        orderBox.Submitted += () => { OrderBy = orderBox.Text; sortCol = ""; Ui.Run(() => Load(false)); };
        projBox.Submitted += () => { Projection = projBox.Text; Ui.Run(() => Load(false)); };
    }

    private static FrameworkElement FilterField(string kw, SqlLine box)
    {
        var label = K.Text(kw, 10.5, null, FontWeights.SemiBold, mono: true);
        label.Foreground = Theme.BrushOf(Theme.Syntax("keyword"));
        var lb = K.Box(K.Center(label), TK.BgAlt, 0, TK.Border, new Thickness(8, 0, 8, 0), new Thickness(0, 0, 1, 0));
        var g = new Grid { Height = 28 };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(lb);
        Region.Detach(box);
        Grid.SetColumn(box, 1);
        g.Children.Add(box);
        var outer = K.Box(g, TK.Input, 4, TK.BorderStrong);
        outer.ClipToBounds = true;
        return outer;
    }

    private UIElement BuildFilters()
    {
        var model = Model;
        // 键值库（Redis 键）没有筛选条件
        if (model == "keyvalue") return new Border { Height = 0 };
        var (kwWhere, kwOrder) = model switch
        {
            "document" => (L.T("table.kw.filter"), L.T("table.kw.sort")),
            "search" => (L.T("table.kw.query"), L.T("table.kw.sort")),
            _ => ("WHERE", "ORDER BY"),
        };
        var fields = new List<UIElement?> { FilterField(kwWhere, whereBox), FilterField(kwOrder, orderBox) };
        if (model == "document") fields.Add(FilterField(L.T("table.kw.projection"), projBox));
        var filters = K.Row(8, fields);
        Flex.SetGrow(filters.Children[0], 3);
        for (var i = 1; i < filters.Children.Count; i++) Flex.SetGrow(filters.Children[i], 2);
        return K.Box(filters, TK.BgAlt, 0, TK.Border, new Thickness(8, 6, 8, 6), new Thickness(0, 0, 0, 1));
    }

    private async Task Init()
    {
        conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            body.Child = K.Margin(K.Error(L.T("ddl.connMissing")), 16);
            loaded.TrySetResult(false);
            return;
        }
        await AppState.Drivers(ServerId);
        var model = Model;
        if (model != "relational")
        {
            // 非关系库：输入框的占位换成该模型的写法；键值库不能按表头排序
            CreateBoxes(model);
            if (model == "keyvalue") grid.SortRequested = null;
        }
        grid.QueryLanguage = conn.Language;
        grid.DataModel = model;
        foreach (var box in new[] { whereBox, orderBox, projBox })
        {
            box.QueryLanguage = conn.Language;
            box.Server = ServerId;
            box.ConnectionId = ConnectionId;
            box.Db = Db;
            box.Catalog = Catalog;
        }
        ConfigureBoxes(model);
        filterBar.Refresh();
        Changed.Notify();
        await Load(true);
    }

    /// <summary>筛选框的着色与补全：关系库按 SELECT 语句的片段；文档库按 shell 的 find / sort 参数；搜索库的 Query DSL 按 JSON 着色</summary>
    private void ConfigureBoxes(string model)
    {
        switch (model)
        {
            case "document":
            {
                var coll = IsIdent(Table) ? "db." + Table : "db.getCollection(" + Json.Stringify(Table) + ")";
                whereBox.Prefix = () => coll + ".find(";
                orderBox.Prefix = () => coll + ".find({}).sort(";
                projBox.Prefix = () => coll + ".find({}, ";
                break;
            }
            case "search":
                foreach (var box in new[] { whereBox, orderBox })
                {
                    var b = box;
                    void Lang() => b.QueryLanguage = b.Text.TrimStart().StartsWith("{", StringComparison.Ordinal) ? "json" : "text";
                    b.Editor.TextChanged += (_, _) => Lang();
                    Lang();
                    b.ConnectionId = "";
                }
                break;
            case "keyvalue":
                break;
            default:
            {
                var q = SqlText.Qualified(conn!.Language, Db, Table);
                whereBox.Prefix = () => $"SELECT * FROM {q} WHERE ";
                orderBox.Prefix = () => $"SELECT * FROM {q} ORDER BY ";
                break;
            }
        }
    }

    private static bool IsIdent(string s) => s.Length > 0 && (char.IsLetter(s[0]) || s[0] is '_' or '$') && s.All(ch => char.IsLetterOrDigit(ch) || ch is '_' or '$');

    private string EffectiveOrder()
    {
        if (OrderBy.Trim().Length > 0) return OrderBy.Trim();
        if (sortCol.Length == 0 || conn == null) return "";
        return Model switch
        {
            "document" => Json.Stringify(Json.O(sortCol, sortDir == "desc" ? -1 : 1)),
            "search" => $"{sortCol}:{sortDir}",
            "keyvalue" => "",
            _ => $"{SqlText.Quote(conn.Language, sortCol)} {sortDir.ToUpperInvariant()}",
        };
    }

    public async Task Load(bool force, bool keepOffset = false)
    {
        if (conn == null) return;
        if (changes > 0 && !force && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", changes), L.T("table.discard"), true)) return;
        if (!keepOffset)
        {
            offset = 0;
            cursor = "";
            cursorStack.Clear();
        }
        var seq = ++loadSeq;
        loading = true;
        error = "";
        if (loaded.Task.IsCompleted) loaded = new TaskCompletionSource<bool>();
        toolbar.Invalidate();
        status.Invalidate();
        Workbench.Current?.Persist();
        try
        {
            var body = Json.O("db", Db, "table", Table, "where", Where, "order_by", EffectiveOrder(), "limit", limit, "offset", offset);
            if (Catalog.Length > 0) body["catalog"] = Catalog;
            if (!Relational)
            {
                if (Model == "document" && Projection.Trim().Length > 0) body["projection"] = Projection;
                if (cursor.Length > 0) body["cursor"] = cursor;
            }
            var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/query", body);
            if (seq != loadSeq) return;
            result = r.Obj("result") ?? new JObj();
            info = r.Obj("table");
            keyInfo = r.Obj("key_info");
            keyBar.Invalidate();
            ShowGrid();
        }
        catch (Exception e)
        {
            if (seq != loadSeq) return;
            error = Errors.Text(e);
            this.body.Child = K.Margin(K.Box(K.Row(8, K.Top(K.Icon("error", 16, TK.Danger)), K.Grow(K.Selectable(error, 12.5, TK.Danger, mono: true))), TK.DangerSoft, 6, null, new Thickness(12)), 16);
        }
        finally
        {
            if (seq == loadSeq)
            {
                loading = false;
                loaded.TrySetResult(error.Length == 0);
                toolbar.Invalidate();
                status.Invalidate();
            }
        }
    }

    private void ShowGrid()
    {
        if (result == null) return;
        var cols = result.ArrOrEmpty("columns").Objs().Select(GridColumn.From).ToList();
        var tcols = info?.ArrOrEmpty("columns").Objs().ToDictionary(c => c.Str("name"), c => c) ?? new Dictionary<string, JObj>();
        foreach (var c in cols)
        {
            if (!tcols.TryGetValue(c.EditName, out var tc)) continue;
            c.ReadOnly = tc.Str("generated").Length > 0;
            c.Nullable = tc.Bool("nullable", c.Nullable);
            if (tc.Str("kind") == "enum" && tc.Arr("enum_values") is { Count: > 0 } ev) c.EnumValues = ev.Strs();
        }
        var ed = result.ObjOrEmpty("editable");
        var key = ed.Strs("key");
        if (key.Count == 0 && info != null) key = info.Strs("key");
        var rows = result.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()).ToList();
        grid.RowOffset = offset;
        grid.SortColumn = sortCol;
        grid.SortDir = sortDir;
        grid.DataModel = Model;
        grid.SetData(cols, rows, ed.Bool("ok") && conn?.CanWrite == true, key, Table, Db);
        if (OnlyColumns is { Count: > 0 }) grid.ShowOnly(OnlyColumns);
        body.Child = grid;
        changes = 0;
        Dirty = false;
    }

    private async Task<object?> LoadFull(int r, int c)
    {
        var key = new JObj();
        foreach (var k in grid.Model.KeyCols)
        {
            var i = grid.Model.Columns.FindIndex(x => x.EditName == k);
            key[k] = i >= 0 ? grid.Model.Original(r, i) : null;
        }
        var body = Json.O("db", Db, "table", Table, "column", grid.Model.Columns[c].EditName, "key", key);
        if (Catalog.Length > 0) body["catalog"] = Catalog;
        var v = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/cell", body);
        return v["value"];
    }

    private async Task Count()
    {
        counting = true;
        status.Invalidate();
        try
        {
            var body = Json.O("db", Db, "table", Table, "where", Where);
            if (Catalog.Length > 0) body["catalog"] = Catalog;
            total = (await Core.Post(ServerId, $"/connections/{ConnectionId}/data/count", body)).Long("count");
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            counting = false;
            status.Invalidate();
        }
    }

    private async Task Apply(bool dry)
    {
        if (conn == null || grid.ChangeCount == 0) return;
        if (!dry && conn.IsProd && !Dialogs.Confirm(L.T("table.prodTitle"), L.T("table.prodHint", "n", grid.ChangeCount, "name", conn.Name), L.T("table.submit"), true)) return;
        try
        {
            var list = await GridSubmit.Changes(grid, Db, Table);
            var body = Json.O("db", Db, "table", Table, "key", Json.A(grid.Model.KeyCols), "changes", list, "dry_run", dry);
            if (Catalog.Length > 0) body["catalog"] = Catalog;
            var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/apply", body);
            // 关系库的变更集总在一个事务里；非关系库不能保证时 atomic = false
            var atomic = !r.Has("atomic") || r.Bool("atomic");
            if (dry)
            {
                ShowPreview(r.Strs("statements"), atomic);
                return;
            }
            if (r.Int("failed_at", -1) >= 0)
            {
                if (!atomic && r.Int("applied") > 0)
                {
                    // 前面几处已经生效、不会撤销：重新加载显示真实数据
                    Toast.Error(L.T("table.applyFailedPartial", "n", r.Int("failed_at") + 1, "applied", r.Int("applied"), "err", r.Str("error")));
                    await Load(true, keepOffset: true);
                }
                else Toast.Error(L.T(atomic ? "table.applyFailed" : "table.applyFailedNone", "n", r.Int("failed_at") + 1, "err", r.Str("error")));
                return;
            }
            Toast.Success(L.T("table.applied", "n", r.Int("applied")));
            await Load(true, keepOffset: true);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private void ShowPreview(List<string> statements, bool atomic)
    {
        var d = new Dialog(Relational ? L.T("table.previewSQL") : L.T("table.previewCmd"), 760, 480, resizable: true);
        var text = Relational ? string.Join("\n", statements.Select(s => s.TrimEnd().TrimEnd(';') + ";")) : string.Join("\n", statements);
        var ed = new SqlEditor(text) { QueryLanguage = conn?.Language ?? "sql:mysql" };
        ed.Editor.IsReadOnly = true;
        var box = K.Box(ed, null, 6, TK.Border);
        if (!atomic && statements.Count > 1)
        {
            // 不在同一事务里：中途失败时已执行的部分不会撤销
            var warn = K.Row(6, K.Top(K.Icon("warning", 14, TK.Warning)), K.Grow(K.Text(L.T("table.nonAtomic"), 12.5, TK.Warning, wrap: true)));
            warn.Margin = new Thickness(0, 0, 0, 10);
            var g = new Grid();
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
            g.Children.Add(warn);
            Grid.SetRow(box, 1);
            g.Children.Add(box);
            d.SetBody(g);
        }
        else d.SetBody(box);
        d.AddButton(L.T("common.copy"), () => Clipboard2.SetText(text), BtnKind.Ghost);
        d.AddButton(L.T("common.close"), d.Cancel);
        d.AddButton(L.T("table.submit"), () => { d.Accept(); Ui.Run(() => Apply(false)); }, BtnKind.Primary);
        d.ShowModal();
    }

    // ================= 行菜单 =================

    /// <summary>格子的右键追加项：关系库为外键跳转，非关系库为驱动的行菜单（例如编辑整篇文档）</summary>
    private IEnumerable<MenuSpec?> RowMenu(int r, int c) => Relational ? FkMenu(r, c) : DriverRowMenu(r);

    private IEnumerable<MenuSpec?> DriverRowMenu(int r)
    {
        var hook = conn != null ? DriverUi.For(conn)?.RowMenu : null;
        if (hook == null || result == null || r < 0 || r >= grid.Model.OrigCount) return Array.Empty<MenuSpec?>();
        var row = new Dictionary<string, object?>(StringComparer.Ordinal);
        for (var i = 0; i < grid.Model.Columns.Count; i++) row[grid.Model.Columns[i].Name] = grid.Model.Original(r, i);
        var ctx = new RowContext
        {
            Conn = conn!, Db = Db, Table = Table, Catalog = Catalog, Row = row, KeyCols = grid.Model.KeyCols.ToList(), Editable = grid.Model.Editable,
            FullDocument = () => FullDocument(r), Reload = () => Ui.Run(() => Load(true, true)),
        };
        try { return hook(ctx).ToList(); }
        catch (Exception e)
        {
            Log.Error("驱动行菜单出错：" + e.Message);
            return Array.Empty<MenuSpec?>();
        }
    }

    /// <summary>整篇文档（顶层值按单元格编码）：由这一行的原值拼回，没有的字段省略，被截断的值取完整值</summary>
    private async Task<JObj?> FullDocument(int r)
    {
        if (r >= grid.Model.OrigCount) return null;
        var doc = new JObj();
        for (var i = 0; i < grid.Model.Columns.Count; i++)
        {
            var v = grid.Model.Original(r, i);
            if (DocCells.IsNone(v)) continue;
            if (v is JObj o && (o.Has("$trunc") || o.Has("$bin") && GridModel.SafeB64(o.Str("$bin"), int.MaxValue).Length < o.Long("len")))
            {
                try { v = await LoadFull(r, i); }
                catch (Exception e) { Log.Error("取完整值失败：" + e.Message); }
            }
            doc[grid.Model.Columns[i].EditName] = v;
        }
        return doc;
    }

    /// <summary>外键跳转：跳到外键引用的行；查看引用此行的行（spec §9.1 单元格右键）</summary>
    private IEnumerable<MenuSpec?> FkMenu(int r, int c)
    {
        if (info == null || conn == null) yield break;
        var col = grid.Model.Columns[c].EditName;
        foreach (var fk in info.ArrOrEmpty("foreign_keys").Objs())
        {
            var cols = fk.Strs("columns");
            if (!cols.Contains(col)) continue;
            var refTable = fk.Str("ref_table");
            var refDb = fk.Str("ref_database", Db);
            var refCols = fk.Strs("ref_columns");
            var values = cols.Select(x => grid.Model.Value(r, grid.Model.Columns.FindIndex(y => y.EditName == x))).ToList();
            yield return new MenuSpec(L.T("client.table.goto_ref", "table", refTable), () => Ui.Run(() => OpenFiltered(refDb.Length > 0 ? refDb : Db, refTable, refCols, values)), "link");
        }
        var refs = info.ArrOrEmpty("referenced_by").Objs().ToList();
        if (refs.Count == 0) yield break;
        var sub = new List<MenuSpec>();
        foreach (var fk in refs)
        {
            var fromTable = fk.Str("table");
            var fromCols = fk.Strs("columns");
            var myCols = fk.Strs("ref_columns");
            var values = myCols.Select(x => grid.Model.Value(r, grid.Model.Columns.FindIndex(y => y.EditName == x))).ToList();
            var label = $"{fromTable} ({string.Join(", ", fromCols)})";
            sub.Add(new MenuSpec(label, () => Ui.Run(() => OpenFiltered(fk.Str("database", Db), fromTable, fromCols, values)), "table"));
        }
        yield return new MenuSpec(L.T("client.table.referencing"), Icon: "relation", Sub: sub);
    }

    /// <summary>打开另一张表并按「列 = 值」筛选（条件由核心 grid.copy 的 where 格式生成）</summary>
    private async Task OpenFiltered(string db, string table, List<string> cols, List<object?> values)
    {
        if (conn == null) return;
        var colsJson = new JArr(cols.Select(n => (object?)Json.O("name", n, "origin", n, "kind", "string")));
        var r = await Core.Obj("grid.copy", Json.O("format", "where", "columns", colsJson, "rows", Json.A(new JArr(values)), "table", table, "db", db,
            "dialect", conn.Language.StartsWith("sql:", StringComparison.Ordinal) ? conn.Language.Substring(4) : conn.Language, "language", conn.Language));
        MainWindow.OpenTable(conn, db, table, Catalog, r.Str("text"));
    }

    /// <summary>「在控制台打开」：关系库为 SELECT 语句；非关系库用驱动登记的浏览查询（LanguageSpec.BrowseTemplate），没有时打开空白控制台</summary>
    private void OpenInConsole()
    {
        if (conn == null) return;
        var title = NavRules.ConsoleTitle(conn, Catalog, Db);
        if (Relational && NavRules.IsSql(conn))
        {
            MainWindow.OpenConsole(conn, Db, Catalog, $"SELECT * FROM {SqlText.Qualified(conn.Language, Db, Table)}{(Where.Trim().Length > 0 ? " WHERE " + Where.Trim() : "")};", title: title);
            return;
        }
        var sql = "";
        if (DriverUi.Language(conn.Language)?.BrowseTemplate is { } tpl)
        {
            try { sql = tpl(Table, Where.Trim()); }
            catch (Exception e) { Log.Error("浏览查询模板出错：" + e.Message); }
        }
        MainWindow.OpenConsole(conn, Db, Catalog, sql, title: title);
    }

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var editable = result?.ObjOrEmpty("editable").Bool("ok") == true && conn?.CanWrite == true;
        var relational = Relational;
        var model = Model;
        var items = new List<UIElement?> { K.IconButton("refresh", L.T("common.refresh") + " (F5)", () => Ui.Run(() => Load(false, true))) };
        if (editable)
        {
            items.Add(K.VLine());
            items.Add(K.IconButton("row-add", L.T("grid.addRow") + " (Alt+Insert)", () => grid.AddRow()));
            items.Add(K.IconButton("row-remove", L.T("grid.deleteRows") + " (Alt+Delete)", grid.DeleteSelected));
            var undo = K.IconButton("undo", L.T("table.revertAll"), grid.RevertAll);
            undo.IsEnabled = changes > 0;
            items.Add(undo);
            var pv = K.IconButton("code", relational ? L.T("table.previewSQL") : L.T("table.previewCmd"), () => Ui.Run(() => Apply(true)));
            pv.IsEnabled = changes > 0;
            items.Add(pv);
            items.Add(K.Button(L.T("table.submit") + (changes > 0 ? " " + changes : ""), () => Ui.Run(() => Apply(false)), "check", changes > 0 ? BtnKind.Primary : BtnKind.Secondary, changes > 0));
        }
        items.Add(K.VLine());
        items.Add(K.IconButton("transpose", L.T("client.grid.transpose") + " (Ctrl+Shift+T)", grid.ToggleTranspose, 16, 26, grid.Transposed));
        if (loading) items.Add(K.Spin(14));
        items.Add(K.Spacer());
        if (conn?.IsProd == true) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        if (result != null && !editable) items.Add(K.Tip(K.Badge(L.T("table.readOnly")), result.ObjOrEmpty("editable").Str("reason")));
        if (conn != null)
        {
            items.Add(K.IconButton("download", L.T("table.export"), () => ExportDialog.Open(conn, Db, Table, Catalog, Where, EffectiveOrder(), Model == "document" ? Projection : "")));
            var canImport = conn.CanWrite && (relational ? info?.Str("kind") != "view" : model != "keyvalue");
            if (canImport) items.Add(K.IconButton("upload", L.T("table.import"), () => { if (ImportDialog.Open(conn, Db, Table, Catalog)) Ui.Run(() => Load(true)); }));
            if (relational)
            {
                if (conn.DriverInfo?.Has("ddl") == true && info?.Str("kind") != "view") items.Add(K.IconButton("columns", L.T("table.design"), () => MainWindow.OpenDesigner(conn, Db, Table, Catalog)));
                items.Add(K.IconButton("code", L.T("table.ddl"), () => MainWindow.OpenDdl(conn, Db, info?.Str("kind") == "view" ? "view" : "table", Table, Catalog)));
            }
            else items.Add(K.IconButton("columns", L.T("structure.title"), () => DriverHosts.OpenStructure(conn, Catalog, Db, Table)));
            if (!relational || NavRules.IsSql(conn)) items.Add(K.IconButton("terminal", L.T("table.openConsole"), OpenInConsole));
        }
        var row = K.Row(4, items);
        row.Margin = new Thickness(8, 4, 8, 4);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    /// <summary>键信息条（Redis 键）：类型、TTL、编码、内存、长度与类型特有的信息</summary>
    private UIElement BuildKeyBar()
    {
        var k = keyInfo;
        if (k == null) return new Border { Height = 0 };
        var facts = new List<(string, string)>
        {
            (L.T("table.key.ttl"), k.Num("ttl") < 0 ? L.T("table.key.noExpire") : L.T("table.key.seconds", "n", k.Num("ttl"))),
        };
        if (k.Str("encoding").Length > 0) facts.Add((L.T("table.key.encoding"), k.Str("encoding")));
        if (k.Num("memory") > 0) facts.Add((L.T("table.key.memory"), Fmt.Bytes(k.Num("memory"))));
        facts.Add((L.T("table.key.length"), Json.FormatNumber(k.Num("length"))));
        foreach (var kv in k.ObjOrEmpty("extra"))
        {
            var v = kv.Value is string s ? s : Json.Stringify(kv.Value);
            facts.Add((kv.Key, v.Length > 120 ? v.Substring(0, 120) + "…" : v));
        }
        var items = new List<UIElement?> { K.Badge(k.Str("type"), TK.Accent, TK.AccentSoft) };
        foreach (var (name, value) in facts) items.Add(K.Row(4, K.Faint(name, 12), K.Text(value, 12, TK.Text, mono: true)));
        var row = K.Row(14, items);
        row.Margin = new Thickness(12, 5, 12, 5);
        return K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private UIElement BuildStatus()
    {
        var n = result?.ArrOrEmpty("rows").Count ?? 0;
        var range = n == 0 ? "0" : $"{offset + 1}–{offset + n}";
        var items = new List<UIElement?> { K.Text($"{range}{(result?.Bool("has_more") == true ? "+" : "")} {L.T("table.rows")}", 12, TK.Text2) };
        // 键值库（Redis 键视图）的行数是键的长度，不另外统计
        if (Model != "keyvalue")
        {
            if (total is { } t) items.Add(K.Text("· " + L.T("table.total", "n", t), 12, TK.Text2));
            else items.Add(counting ? K.Spin(11) : K.Link(L.T("table.count"), () => Ui.Run(Count)));
        }
        if (result != null) items.Add(K.Text("· " + Fmt.Ms(result.Num("duration_ms")), 12, TK.Text3));
        if (changes > 0) items.Add(K.Text("· " + L.T("table.pending", "n", changes), 12, TK.Warning));
        var reason = result?.ObjOrEmpty("editable").Str("reason") ?? "";
        if (reason.Length > 0 && result?.ObjOrEmpty("editable").Bool("ok") != true)
        {
            var rt = K.Text("· " + reason, 12, TK.Text3);
            rt.MaxWidth = 360;
            items.Add(rt);
        }
        items.Add(K.Spacer());
        var sizes = new[] { 100, 500, 1000, 5000 }.Select(x => (x.ToString(), x.ToString())).ToList();
        items.Add(K.Combo(sizes, limit.ToString(), v => { limit = int.Parse(v); Ui.Run(() => Load(false)); }, 70));
        var prev = K.IconButton("chevron-left", L.T("table.prev"), () => Page(-1), 15, 24);
        prev.IsEnabled = offset > 0;
        var next = K.IconButton("chevron-right", L.T("table.next"), () => Page(1), 15, 24);
        next.IsEnabled = result?.Bool("has_more") == true;
        items.Add(prev);
        items.Add(next);
        var row = K.Row(6, items);
        row.Margin = new Thickness(12, 0, 6, 0);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 1, 0, 0));
        b.Height = 30;
        return b;
    }

    /// <summary>翻页：非关系库有 cursor 时按 cursor 续取（ES 超过 1 万条后的 search_after），上一页弹出之前的 cursor</summary>
    private void Page(int dir)
    {
        if (!Relational)
        {
            if (dir > 0 && result?.Str("cursor") is { Length: > 0 } nextCursor)
            {
                cursorStack.Push(cursor);
                cursor = nextCursor;
            }
            else if (dir < 0) cursor = cursorStack.Count > 0 ? cursorStack.Pop() : "";
        }
        offset = Math.Max(0, offset + dir * limit);
        Ui.Run(() => Load(false, true));
    }

    // ================= 工作区工具（spec §16.5.1） =================

    /// <summary>智能体或外部改条件：有未提交的改动时拒绝</summary>
    public async Task Update(string? where, string? orderBy, int? scrollToRow)
    {
        if (changes > 0) throw new InvalidOperationException(L.T("table.pendingBlocked", "n", changes));
        if (where != null) { Where = where; if (HasView) whereBox.Text = where; }
        if (orderBy != null) { OrderBy = orderBy; sortCol = ""; if (HasView) orderBox.Text = orderBy; }
        if (!HasView) _ = View;
        if (where != null || orderBy != null) await Load(true);
        else await Loaded;
        if (scrollToRow is { } row) grid.ScrollToRow(row);
    }

    public void ApplyFilter(string? where, string? orderBy) => Ui.Run(() => Update(where, orderBy, null));

    public override JObj ReadState(int maxRows)
    {
        var st = base.ReadState(maxRows);
        st["db"] = Db;
        st["table"] = Table;
        st["where"] = Where;
        st["order_by"] = EffectiveOrder();
        st["offset"] = offset;
        st["has_more"] = result?.Bool("has_more") ?? false;
        st["pending_changes"] = changes;
        st["total_loaded"] = result?.ArrOrEmpty("rows").Count ?? 0;
        if (conn != null && !Relational)
        {
            st["model"] = Model;
            if (Catalog.Length > 0) st["catalog"] = Catalog;
        }
        if (error.Length > 0) st["error"] = error;
        if (result != null)
        {
            var cols = result.ArrOrEmpty("columns").Objs().Select(c => (object?)c.Str("name")).ToList();
            var rows = result.ArrOrEmpty("rows").Take(maxRows).Select(x => (object?)new JArr(((x as JArr) ?? new JArr()).Select(v => (object?)GridModel.Plain(v, "NULL", 500))));
            st["columns"] = new JArr(cols);
            st["visible_rows_sample"] = Json.O("columns", new JArr(cols), "rows", new JArr(rows));
        }
        if (HasView) st["selection"] = grid.SelectionJson(maxRows);
        return st;
    }

    /// <summary>workspace_open_table / workspace_update_view 的返回</summary>
    public JObj Summary(IEnumerable<string>? want = null)
    {
        var st = ReadState(20);
        var cols = st.ObjOrEmpty("visible_rows_sample").ArrOrEmpty("columns").Strs();
        var sample = st.ObjOrEmpty("visible_rows_sample").ArrOrEmpty("rows");
        var wanted = want?.ToList();
        if (wanted is { Count: > 0 })
        {
            var idx = wanted.Select(w => cols.FindIndex(c => string.Equals(c, w, StringComparison.OrdinalIgnoreCase))).Where(i => i >= 0).ToList();
            if (idx.Count > 0)
            {
                cols = idx.Select(i => cols[i]).ToList();
                sample = new JArr(sample.Select(r => (object?)new JArr(idx.Select(i => ((JArr)r!)[i]))));
            }
        }
        var o = Json.O("tab_id", Id, "connection_id", ConnectionId, "db", Db, "table", Table, "where", Where, "order_by", EffectiveOrder());
        if (error.Length > 0)
        {
            o["rows_loaded"] = 0;
            o["error"] = error;
            return o;
        }
        o["offset"] = offset;
        o["rows_loaded"] = result?.ArrOrEmpty("rows").Count ?? 0;
        o["has_more"] = result?.Bool("has_more") ?? false;
        o["columns"] = Json.A(cols);
        o["sample"] = sample;
        return o;
    }

    // ================= 生命周期 =================

    public override JObj Persist()
    {
        var o = base.Persist();
        o["table"] = Table;
        o["where"] = Where;
        o["order_by"] = OrderBy;
        o["limit"] = limit;
        if (Projection.Length > 0) o["projection"] = Projection;
        return o;
    }

    public override void Restore(JObj o)
    {
        Table = o.Str("table");
        Where = o.Str("where");
        OrderBy = o.Str("order_by");
        Projection = o.Str("projection");
        limit = o.Int("limit", Settings.PageSize);
    }

    public override string? Pending => changes > 0 ? L.T("table.pending", "n", changes) : null;

    public override bool ConfirmClose() => changes == 0 || Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", changes), L.T("table.discard"), true);

    public override void OnKey(KeyEventArgs e)
    {
        var ctrl = Keyboard.Modifiers == ModifierKeys.Control;
        if (ctrl && e.Key == System.Windows.Input.Key.S)
        {
            e.Handled = true;
            Ui.Run(() => Apply(false));
        }
        else if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None)
        {
            e.Handled = true;
            Ui.Run(() => Load(false, true));
        }
    }
}
