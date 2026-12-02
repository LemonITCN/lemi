using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 表格页（spec §9、网页版 modules/table）：打开一张表的数据，WHERE / ORDER BY（带补全）筛选、分页、精确计数，
/// 像 Excel 一样编辑后一次提交（grid.changeset + /data/apply，提交前可看将执行的 SQL），外键跳转、导出导入、设计表、DDL。
/// </summary>
internal sealed class TableTab : TabPage
{
    public override string Kind => "table";
    public override string Icon => "table";
    public string Table = "";
    public string Where = "", OrderBy = "";
    public List<string>? OnlyColumns;
    private int limit = Settings.PageSize;
    private int offset;
    private string sortCol = "", sortDir = "";
    private ConnInfo? conn;
    private JObj? result, info;
    private bool loading;
    private string error = "";
    private long? total;
    private bool counting;
    private int changes;
    private DataGridView grid = null!;
    private SqlLine whereBox = null!, orderBox = null!;
    private Region toolbar = null!, status = null!;
    private readonly Border body = new();
    private int loadSeq;
    private TaskCompletionSource<bool> loaded = new();

    public Task Loaded => loaded.Task;
    public DataGridView ResultGrid => grid;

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
            Where = Where.Trim().Length > 0 ? $"({Where.Trim()}) AND {cond}" : cond;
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
        grid.ExtraMenu = FkMenu;
        grid.LoadFull = LoadFull;
        whereBox = new SqlLine(Where, L.T("table.wherePh"));
        orderBox = new SqlLine(OrderBy, "");
        whereBox.Submitted += () => { Where = whereBox.Text; Ui.Run(() => Load(false)); };
        orderBox.Submitted += () => { OrderBy = orderBox.Text; sortCol = ""; Ui.Run(() => Load(false)); };
        toolbar = new Region(BuildToolbar);
        status = new Region(BuildStatus);
        var filters = K.Row(8, FilterField("WHERE", whereBox), FilterField("ORDER BY", orderBox));
        Flex.SetGrow(filters.Children[0], 3);
        Flex.SetGrow(filters.Children[1], 2);
        var filterBar = K.Box(filters, TK.BgAlt, 0, TK.Border, new Thickness(8, 6, 8, 6), new Thickness(0, 0, 0, 1));
        body.Child = grid;
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.Children.Add(toolbar);
        Grid.SetRow(filterBar, 1);
        root.Children.Add(filterBar);
        Grid.SetRow(body, 2);
        root.Children.Add(body);
        Grid.SetRow(status, 3);
        root.Children.Add(status);
        Ui.Run(Init);
        return root;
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
        Grid.SetColumn(box, 1);
        g.Children.Add(box);
        var outer = K.Box(g, TK.Input, 4, TK.BorderStrong);
        outer.ClipToBounds = true;
        return outer;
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
        grid.QueryLanguage = conn.Language;
        foreach (var box in new[] { whereBox, orderBox })
        {
            box.QueryLanguage = conn.Language;
            box.Server = ServerId;
            box.ConnectionId = ConnectionId;
            box.Db = Db;
            box.Catalog = Catalog;
        }
        var q = SqlText.Qualified(conn.Language, Db, Table);
        whereBox.Prefix = () => $"SELECT * FROM {q} WHERE ";
        orderBox.Prefix = () => $"SELECT * FROM {q} ORDER BY ";
        Changed.Notify();
        await Load(true);
    }

    private bool Relational => conn?.DriverInfo?.Model is null or "" or "relational";

    private string EffectiveOrder()
    {
        if (OrderBy.Trim().Length > 0) return OrderBy.Trim();
        if (sortCol.Length == 0 || conn == null) return "";
        return conn.DriverInfo?.Model switch
        {
            "document" => Json.Stringify(Json.O(sortCol, sortDir == "desc" ? -1 : 1)),
            "search" => $"{sortCol}:{sortDir}",
            _ => $"{SqlText.Quote(conn.Language, sortCol)} {sortDir.ToUpperInvariant()}",
        };
    }

    public async Task Load(bool force, bool keepOffset = false)
    {
        if (conn == null) return;
        if (changes > 0 && !force && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", changes), L.T("table.discard"), true)) return;
        if (!keepOffset) offset = 0;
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
            var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/data/query", body);
            if (seq != loadSeq) return;
            result = r.Obj("result") ?? new JObj();
            info = r.Obj("table");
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
            if (dry)
            {
                ShowPreview(r.Strs("statements"));
                return;
            }
            if (r.Int("failed_at", -1) >= 0)
            {
                Toast.Error(L.T("table.applyFailed", "n", r.Int("failed_at") + 1, "err", r.Str("error")));
                return;
            }
            Toast.Success(L.T("table.applied", "n", r.Int("applied")));
            await Load(true, keepOffset: true);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private void ShowPreview(List<string> statements)
    {
        var d = new Dialog(L.T("table.previewSQL"), 760, 480, resizable: true);
        var text = string.Join("\n", statements.Select(s => s.TrimEnd().TrimEnd(';') + ";"));
        var ed = new SqlEditor(text) { QueryLanguage = conn?.Language ?? "sql:mysql" };
        ed.Editor.IsReadOnly = true;
        d.SetBody(K.Box(ed, null, 6, TK.Border));
        if (conn?.DriverInfo?.Model is "document" or "search" or "keyvalue") d.ShowError(L.T("win.table.noTx"));
        d.AddButton(L.T("common.copy"), () => Clipboard2.SetText(text), BtnKind.Ghost);
        d.AddButton(L.T("common.close"), d.Cancel);
        d.AddButton(L.T("table.submit"), () => { d.Accept(); Ui.Run(() => Apply(false)); }, BtnKind.Primary);
        d.ShowModal();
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
            yield return new MenuSpec(L.T("win.table.gotoRef", "table", refTable), () => Ui.Run(() => OpenFiltered(refDb.Length > 0 ? refDb : Db, refTable, refCols, values)), "link");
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
        yield return new MenuSpec(L.T("win.table.referencedBy"), Icon: "relation", Sub: sub);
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

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var editable = result?.ObjOrEmpty("editable").Bool("ok") == true && conn?.CanWrite == true;
        var items = new List<UIElement?> { K.IconButton("refresh", L.T("common.refresh") + " (F5)", () => Ui.Run(() => Load(false, true))) };
        if (editable)
        {
            items.Add(K.VLine());
            items.Add(K.IconButton("row-add", L.T("grid.addRow") + " (Alt+Insert)", () => grid.AddRow()));
            items.Add(K.IconButton("row-remove", L.T("grid.deleteRows") + " (Alt+Delete)", grid.DeleteSelected));
            var undo = K.IconButton("undo", L.T("table.revertAll"), grid.RevertAll);
            undo.IsEnabled = changes > 0;
            items.Add(undo);
            var pv = K.IconButton("code", L.T("table.previewSQL"), () => Ui.Run(() => Apply(true)));
            pv.IsEnabled = changes > 0;
            items.Add(pv);
            items.Add(K.Button(L.T("table.submit") + (changes > 0 ? " " + changes : ""), () => Ui.Run(() => Apply(false)), "check", changes > 0 ? BtnKind.Primary : BtnKind.Secondary, changes > 0));
        }
        items.Add(K.VLine());
        items.Add(K.IconButton("transpose", L.T("win.grid.transpose") + " (Ctrl+Shift+T)", grid.ToggleTranspose, 16, 26, grid.Transposed));
        if (loading) items.Add(K.Spin(14));
        items.Add(K.Spacer());
        if (conn?.IsProd == true) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        if (result != null && !editable) items.Add(K.Tip(K.Badge(L.T("table.readOnly")), result.ObjOrEmpty("editable").Str("reason")));
        if (conn != null)
        {
            items.Add(K.IconButton("download", L.T("table.export"), () => ExportDialog.Open(conn, Db, Table, Catalog, Where, EffectiveOrder())));
            if (info?.Str("kind") != "view" && conn.CanWrite) items.Add(K.IconButton("upload", L.T("table.import"), () => { if (ImportDialog.Open(conn, Db, Table, Catalog)) Ui.Run(() => Load(true)); }));
            if (conn.DriverInfo?.Has("ddl") == true && info?.Str("kind") != "view") items.Add(K.IconButton("columns", L.T("table.design"), () => MainWindow.OpenDesigner(conn, Db, Table, Catalog)));
            items.Add(K.IconButton("code", L.T("table.ddl"), () => MainWindow.OpenDdl(conn, Db, info?.Str("kind") == "view" ? "view" : "table", Table, Catalog)));
            if (conn.Language.StartsWith("sql", StringComparison.Ordinal))
                items.Add(K.IconButton("terminal", L.T("table.openConsole"), () => MainWindow.OpenConsole(conn, Db, Catalog,
                    $"SELECT * FROM {SqlText.Qualified(conn.Language, Db, Table)}{(Where.Trim().Length > 0 ? " WHERE " + Where.Trim() : "")};")));
        }
        var row = K.Row(4, items);
        row.Margin = new Thickness(8, 4, 8, 4);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private UIElement BuildStatus()
    {
        var n = result?.ArrOrEmpty("rows").Count ?? 0;
        var range = n == 0 ? "0" : $"{offset + 1}–{offset + n}";
        var items = new List<UIElement?> { K.Text($"{range}{(result?.Bool("has_more") == true ? "+" : "")} {L.T("table.rows")}", 12, TK.Text2) };
        if (total is { } t) items.Add(K.Text("· " + L.T("table.total", "n", t), 12, TK.Text2));
        else items.Add(counting ? K.Spin(11) : K.Link(L.T("table.count"), () => Ui.Run(Count)));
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
        var prev = K.IconButton("chevron-left", L.T("table.prev"), () => { offset = Math.Max(0, offset - limit); Ui.Run(() => Load(false, true)); }, 15, 24);
        prev.IsEnabled = offset > 0;
        var next = K.IconButton("chevron-right", L.T("table.next"), () => { offset += limit; Ui.Run(() => Load(false, true)); }, 15, 24);
        next.IsEnabled = result?.Bool("has_more") == true;
        items.Add(prev);
        items.Add(next);
        var row = K.Row(6, items);
        row.Margin = new Thickness(12, 0, 6, 0);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 1, 0, 0));
        b.Height = 30;
        return b;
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
        return o;
    }

    public override void Restore(JObj o)
    {
        Table = o.Str("table");
        Where = o.Str("where");
        OrderBy = o.Str("order_by");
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
