using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 表结构设计器（spec §10、网页版 modules/designer）：读表结构成草稿，分区编辑列 / 索引 / 外键 / 表选项；
/// 提交给 POST /designer 由服务端按差异生成 ALTER（或 SQLite 重建表流程），执行前预览。草稿规则与网页版 design.ts 相同。
/// PostgreSQL 的专属部分（identity、USING、检查约束、索引方法与 INCLUDE / WHERE、表空间，只读的分区、存储参数与行级安全）在 DesignerTabPg.cs。
/// </summary>
internal sealed partial class DesignerTab : TabPage
{
    public override string Kind => "designer";
    public override string Icon => "columns";
    public string Table = "";
    public override string ObjectName => Table;
    public string Section = "columns";

    private sealed class ColDraft
    {
        public string OrigName = "", Name = "", Type = "", DefMode = "none", DefValue = "", Comment = "", Charset = "", Collation = "", OnUpdate = "", Generated = "", GenerationExpr = "", Extra = "";
        public bool Nullable = true, AutoInc, Pk, Invisible;
        /// <summary>PostgreSQL：identity 方式（by default / always）、改类型时的 USING 表达式、serial 列拥有的序列（只读）</summary>
        public string Identity = "", Using = "", Sequence = "";
    }

    private sealed class IdxDraft
    {
        public string OrigName = "", Name = "", Kind = "index", Comment = "", OrigType = "", Locked = "";
        public List<(string Name, string Length)> Columns = new();
        public JObj? Raw;
        /// <summary>PostgreSQL：索引方法（BTREE / HASH / GIN …，同 IndexInfo.type）、INCLUDE 列、部分索引条件</summary>
        public string Method = "", Where = "";
        public List<string> Include = new();
    }

    private sealed class FkDraft
    {
        public string OrigName = "", Name = "", RefDatabase = "", RefTable = "", OnDelete = "", OnUpdate = "";
        public List<(string Column, string RefColumn)> Pairs = new();
    }

    private readonly List<ColDraft> cols = new();
    private readonly List<IdxDraft> idx = new();
    private readonly List<FkDraft> fks = new();
    private string optName = "", optComment = "", optEngine = "", optCharset = "", optCollation = "", optAutoInc = "";
    private List<string> pkOrder = new();
    private string origAutoInc = "";
    private string snapshot = "";
    private ConnInfo? conn;
    private bool loading;
    private string error = "";
    private List<string> problems = new();
    private List<string> tables = new();
    private Region toolbar = null!, content = null!;

    private bool IsMy => conn?.Driver == "mysql" || conn?.Language == "sql:mysql";
    private bool IsNew => Table.Length == 0;

    private static readonly string[] MysqlTypes =
    {
        "int", "int unsigned", "bigint", "bigint unsigned", "tinyint", "tinyint(1)", "smallint", "mediumint", "decimal(10,2)", "float", "double", "bit(1)",
        "varchar(255)", "varchar(64)", "char(36)", "text", "mediumtext", "longtext", "json", "enum('a','b')", "set('a','b')",
        "date", "datetime", "datetime(3)", "timestamp", "time", "year", "blob", "mediumblob", "longblob", "binary(16)", "varbinary(255)", "geometry", "point",
    };
    private static readonly string[] SqliteTypes = { "INTEGER", "TEXT", "REAL", "NUMERIC", "BLOB", "BOOLEAN", "DATE", "DATETIME", "VARCHAR(255)", "DECIMAL(10,2)" };
    private static readonly string[] Engines = { "InnoDB", "MyISAM", "MEMORY", "ARCHIVE", "CSV", "Aria" };
    private static readonly string[] Charsets = { "utf8mb4", "utf8mb3", "utf8", "latin1", "ascii", "binary", "gbk", "gb18030", "big5" };
    private static readonly string[] Collations =
    {
        "utf8mb4_0900_ai_ci", "utf8mb4_0900_as_cs", "utf8mb4_general_ci", "utf8mb4_unicode_ci", "utf8mb4_unicode_520_ci", "utf8mb4_bin",
        "utf8mb3_general_ci", "utf8mb3_unicode_ci", "utf8mb3_bin", "utf8_general_ci", "utf8_unicode_ci", "utf8_bin", "latin1_swedish_ci", "latin1_bin",
        "ascii_general_ci", "ascii_bin", "binary", "gbk_chinese_ci", "gbk_bin", "gb18030_chinese_ci", "big5_chinese_ci",
    };

    protected override FrameworkElement Build()
    {
        var root = BuildRoot();
        Ui.Run(Load);
        return root;
    }

    /// <summary>工具栏 + 内容区（自测的样例视图不经 Load，直接用它）</summary>
    private Grid BuildRoot()
    {
        toolbar = new Region(BuildToolbar);
        content = new Region(BuildContent);
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(toolbar);
        Grid.SetRow(content, 1);
        root.Children.Add(content);
        return root;
    }

    // ================= 载入 =================

    private async Task Load()
    {
        conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            error = L.T("designer.connMissing");
            content.Refresh();
            return;
        }
        loading = true;
        error = "";
        toolbar.Refresh();
        content.Refresh();
        try
        {
            cols.Clear();
            idx.Clear();
            fks.Clear();
            PgReset();
            if (!IsNew)
            {
                var q = Catalog.Length > 0 ? Json.O("catalog", Catalog) : null;
                var t = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases/{Uri.EscapeDataString(Db)}/tables/{Uri.EscapeDataString(Table)}", q);
                if (t.Str("kind") == "view")
                {
                    // PostgreSQL 的物化视图（options.relkind = matview）在 DDL 接口里是 matview
                    viewKind = IsPg && t.ObjOrEmpty("options").Str("relkind") == "matview" ? "matview" : "view";
                    error = L.T("designer.isView");
                    return;
                }
                FromTable(t);
            }
            else NewDraft();
            origAutoInc = optAutoInc;
            snapshot = Snapshot();
            problems.Clear();
            _ = LoadTables();
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally
        {
            loading = false;
            toolbar.Refresh();
            content.Refresh();
            UpdateDirty();
        }
    }

    private async Task LoadTables()
    {
        try
        {
            // PostgreSQL 的表在 catalog（数据库）下：带上它，否则列的是连接默认库里同名模式的表
            var r = await Core.Get(ServerId, $"/connections/{ConnectionId}/databases/{Uri.EscapeDataString(Db)}/objects", Catalog.Length > 0 ? Json.O("catalog", Catalog) : null);
            tables = r.ArrOrEmpty("tables").Objs().Select(o => o.Str("name")).ToList();
            pgSequences = r.ArrOrEmpty("sequences").Objs().Select(o => o.Str("name")).ToList();
        }
        catch
        {
            tables = new List<string>();
            pgSequences = new List<string>();
        }
    }

    private void FromTable(JObj t)
    {
        foreach (var c in t.ArrOrEmpty("columns").Objs())
        {
            var d = new ColDraft
            {
                OrigName = c.Str("name"), Name = c.Str("name"), Type = c.Str("type"), Nullable = c.Bool("nullable"), AutoInc = c.Bool("auto_increment"),
                Pk = c.Bool("primary_key"), Comment = c.Str("comment"), Charset = c.Str("charset"), Collation = c.Str("collation"), OnUpdate = c.Str("on_update"),
                Invisible = c.Bool("invisible"), Generated = c.Str("generated"), GenerationExpr = c.Str("generation_expr"), Extra = c.Str("extra"),
                Identity = c.Str("identity"), Sequence = c.Str("sequence"),
            };
            if (c["default"] == null) d.DefMode = "none";
            else if (c.Bool("default_is_expr")) { d.DefMode = "expr"; d.DefValue = c.Str("default"); }
            else if (c.Str("default").ToUpperInvariant() == "NULL") d.DefMode = "null";
            else { d.DefMode = "value"; d.DefValue = c.Str("default"); }
            cols.Add(d);
        }
        JObj? pk = null;
        foreach (var ix in t.ArrOrEmpty("indexes").Objs())
        {
            if (ix.Bool("primary")) { pk = ix; continue; }
            var type = ix.Str("type").ToUpperInvariant();
            var locked = IsPg ? PgLock(ix)
                : !IsMy && ix.Str("name").StartsWith("sqlite_autoindex_", StringComparison.Ordinal) ? "auto" : ix.Strs("columns").Contains("(表达式)") ? "expr" : "";
            var lengths = ix.ArrOrEmpty("lengths");
            var d = new IdxDraft
            {
                OrigName = ix.Str("name"), Name = ix.Str("name"), Kind = type == "FULLTEXT" ? "fulltext" : type == "SPATIAL" ? "spatial" : ix.Bool("unique") ? "unique" : "index",
                Comment = ix.Str("comment"), OrigType = ix.Str("type"), Locked = locked, Raw = locked.Length > 0 ? ix : null,
                Columns = ix.Strs("columns").Select((c, i) => (c, i < lengths.Count && Json.AsNumber(lengths[i]) > 0 ? Json.FormatNumber(Json.AsNumber(lengths[i])) : "")).ToList(),
            };
            if (IsPg)
            {
                d.Method = type.Length > 0 ? type : "BTREE";
                d.Include = ix.Strs("include");
                d.Where = ix.Str("where");
            }
            idx.Add(d);
        }
        foreach (var f in t.ArrOrEmpty("foreign_keys").Objs())
        {
            var fc = f.Strs("columns");
            var rc = f.Strs("ref_columns");
            fks.Add(new FkDraft
            {
                OrigName = f.Str("name"), Name = f.Str("name"), RefDatabase = f.Str("ref_database"), RefTable = f.Str("ref_table"),
                OnDelete = f.Str("on_delete").ToUpperInvariant(), OnUpdate = f.Str("on_update").ToUpperInvariant(),
                Pairs = fc.Select((c, i) => (c, i < rc.Count ? rc[i] : "")).ToList(),
            });
        }
        optName = t.Str("name");
        optComment = t.Str("comment");
        optEngine = t.Str("engine");
        optCharset = t.Str("charset");
        optCollation = t.Str("collation");
        optAutoInc = t.Num("auto_increment") > 0 ? Json.FormatNumber(t.Num("auto_increment")) : "";
        pkOrder = pk != null ? pk.Strs("columns") : cols.Where(c => c.Pk).Select(c => c.Name).ToList();
        if (IsPg) PgFromTable(t);
    }

    private void NewDraft()
    {
        cols.Add(new ColDraft { Name = "id", Type = IsMy ? "bigint unsigned" : IsPg ? "bigint" : "INTEGER", Nullable = false, Pk = true, AutoInc = true });
        optName = "";
        optComment = "";
        optEngine = IsMy ? "InnoDB" : "";
        optCharset = IsMy ? "utf8mb4" : "";
        optCollation = "";
        optAutoInc = "";
        pkOrder = new List<string>();
    }

    // ================= 草稿 → TableDesign =================

    private List<string> PkColumns()
    {
        var outList = new List<string>();
        var used = new HashSet<ColDraft>();
        foreach (var o in pkOrder)
        {
            var c = cols.FirstOrDefault(x => x.OrigName == o && x.OrigName.Length > 0);
            if (c != null && c.Pk) { outList.Add(c.Name); used.Add(c); }
        }
        foreach (var c in cols) if (c.Pk && !used.Contains(c)) outList.Add(c.Name);
        return outList;
    }

    private static bool IsTextType(string type) => System.Text.RegularExpressions.Regex.IsMatch(type, @"^\s*(national\s+)?(var)?char\b|^\s*(tiny|medium|long)?text\b|^\s*(enum|set)\s*\(", System.Text.RegularExpressions.RegexOptions.IgnoreCase);

    private JObj Design()
    {
        var pk = PkColumns();
        var indexes = new JArr();
        if (pk.Count > 0) indexes.Add(Json.O("name", "PRIMARY", "columns", Json.A(pk), "unique", true, "primary", true));
        foreach (var ix in idx)
        {
            if (ix.Locked == "auto") continue;
            if (ix.Locked == "expr" && ix.Raw != null) { indexes.Add(ix.Raw); continue; }
            if (IsPg) { indexes.Add(PgIndexDesign(ix)); continue; }
            var o = ix.OrigType.ToUpperInvariant();
            var type = ix.Kind == "fulltext" ? "FULLTEXT" : ix.Kind == "spatial" ? "SPATIAL" : o is "FULLTEXT" or "SPATIAL" ? "BTREE" : ix.OrigType;
            indexes.Add(Json.O("name", ix.Name.Trim(), "columns", Json.A(ix.Columns.Select(c => c.Name)),
                "lengths", Json.A(ix.Columns.Select(c => (object?)(IsMy && int.TryParse(c.Length, out var n) ? n : 0))),
                "unique", ix.Kind == "unique", "primary", false, "type", type, "comment", IsMy ? ix.Comment : ""));
        }
        var autoInc = optAutoInc.Trim();
        var design = Json.O(
            "name", optName.Trim(), "comment", optComment, "engine", IsMy ? optEngine.Trim() : "", "charset", IsMy ? optCharset.Trim() : "",
            "collation", IsMy ? optCollation.Trim() : "",
            "auto_increment", autoInc.Length > 0 && autoInc != origAutoInc && long.TryParse(autoInc, out var ai) ? Math.Max(0, ai) : 0,
            "columns", new JArr(cols.Select(c => (object?)PgColumnDesign(c, Json.O(
                "orig_name", c.OrigName, "name", c.Name.Trim(), "type", c.Type.Trim(), "nullable", !c.Pk && c.Nullable,
                "default", c.DefMode switch { "null" => "NULL", "value" => c.DefValue, "expr" => c.DefValue.Trim(), _ => null },
                "default_is_expr", c.DefMode == "expr", "auto_increment", c.AutoInc, "comment", IsMy || IsPg ? c.Comment : "",
                "charset", IsMy && IsTextType(c.Type) ? c.Charset.Trim() : "",
                "collation", IsMy && IsTextType(c.Type) || IsPg && IsPgTextType(c.Type) ? c.Collation.Trim() : "",
                "primary_key", c.Pk, "on_update", IsMy ? c.OnUpdate.Trim() : "", "invisible", IsMy && c.Invisible, "generated", c.Generated, "generation_expr", c.GenerationExpr)))),
            "indexes", indexes,
            "foreign_keys", new JArr(fks.Select(f => (object?)Json.O("name", f.Name.Trim(), "table", "", "columns", Json.A(f.Pairs.Select(p => p.Column)),
                "ref_database", f.RefDatabase, "ref_table", f.RefTable, "ref_columns", Json.A(f.Pairs.Select(p => p.RefColumn)), "on_delete", f.OnDelete, "on_update", f.OnUpdate))));
        if (IsPg) PgTableDesign(design);
        return design;
    }

    private string Snapshot() => Json.Stringify(Design()) + "|" + optAutoInc;

    private void UpdateDirty() => Dirty = snapshot.Length > 0 && Snapshot() != snapshot;

    /// <summary>提交前的本地检查（服务端还会再查一遍），返回文案</summary>
    private List<(string Section, string Text)> Validate()
    {
        var outList = new List<(string, string)>();
        if (optName.Trim().Length == 0) outList.Add(("options", L.T("designer.err.tableName")));
        if (cols.Count == 0) outList.Add(("columns", L.T("designer.err.noColumns")));
        var seen = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        for (var i = 0; i < cols.Count; i++)
        {
            var n = cols[i].Name.Trim();
            if (n.Length == 0) outList.Add(("columns", L.T("designer.err.colName", "n", i + 1)));
            else if (!seen.Add(n)) outList.Add(("columns", L.T("designer.err.colDup", "name", n)));
            if ((IsMy || IsPg) && cols[i].Type.Trim().Length == 0) outList.Add(("columns", L.T("designer.err.colType", "name", n.Length > 0 ? n : (i + 1).ToString())));
            if (cols[i].DefMode == "expr" && cols[i].DefValue.Trim().Length == 0) outList.Add(("columns", L.T("designer.err.colExpr", "name", n.Length > 0 ? n : (i + 1).ToString())));
        }
        var colNames = new HashSet<string>(cols.Select(c => c.Name.Trim()));
        var ixSeen = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        for (var i = 0; i < idx.Count; i++)
        {
            var ix = idx[i];
            if (ix.Locked.Length > 0) continue;
            var n = ix.Name.Trim();
            if (n.Length == 0) outList.Add(("indexes", L.T("designer.err.idxName", "n", i + 1)));
            else if (!ixSeen.Add(n)) outList.Add(("indexes", L.T("designer.err.idxDup", "name", n)));
            if (ix.Columns.Count == 0) outList.Add(("indexes", L.T("designer.err.idxCols", "name", n.Length > 0 ? n : (i + 1).ToString())));
            foreach (var c in ix.Columns.Where(c => !colNames.Contains(c.Name))) outList.Add(("indexes", L.T("designer.err.idxMissing", "name", n, "col", c.Name)));
            if (IsPg) outList.AddRange(PgValidateIndex(ix, n.Length > 0 ? n : (i + 1).ToString(), colNames));
        }
        for (var i = 0; i < fks.Count; i++)
        {
            var f = fks[i];
            var n = f.Name.Trim().Length > 0 ? f.Name.Trim() : (i + 1).ToString();
            if (IsMy && f.Name.Trim().Length == 0) outList.Add(("fks", L.T("designer.err.fkName", "n", i + 1)));
            if (f.RefTable.Length == 0) outList.Add(("fks", L.T("designer.err.fkRef", "name", n)));
            if (f.Pairs.Count == 0 || f.Pairs.Any(p => p.Column.Length == 0 || p.RefColumn.Length == 0)) outList.Add(("fks", L.T("designer.err.fkCols", "name", n)));
            foreach (var p in f.Pairs.Where(p => p.Column.Length > 0 && !colNames.Contains(p.Column))) outList.Add(("fks", L.T("designer.err.fkMissing", "name", n, "col", p.Column)));
        }
        if (IsPg) outList.AddRange(PgValidateChecks());
        return outList;
    }

    // ================= 预览与执行 =================

    private async Task Preview(bool forExec)
    {
        if (conn == null) return;
        var bad = Validate();
        problems = bad.Select(x => x.Text).ToList();
        if (bad.Count > 0)
        {
            Section = bad[0].Section;
            toolbar.Refresh();
            content.Refresh();
            return;
        }
        problems.Clear();
        toolbar.Refresh();
        try
        {
            var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/designer", Payload(false));
            var st = r.Strs("statements");
            if (forExec && st.Count == 0)
            {
                Toast.Info(L.T("designer.noChanges"));
                return;
            }
            ShowPreview(st, forExec);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private JObj Payload(bool execute)
    {
        var design = Design();
        // PostgreSQL：索引用 CONCURRENTLY 创建与删除是执行选项，不算草稿改动（不进 Snapshot）；新建表时服务端不用它
        if (IsPg && pgConcurrently && !IsNew) design["concurrently"] = true;
        var p = Json.O("db", Db, "table", Table, "design", design, "execute", execute);
        if (Catalog.Length > 0) p["catalog"] = Catalog;
        return p;
    }

    private void ShowPreview(List<string> statements, bool forExec) => BuildPreview(statements, forExec).ShowModal();

    private Dialog BuildPreview(List<string> statements, bool forExec)
    {
        var sql = string.Join("\n\n", statements.Select(s => s.Trim().TrimEnd(';') + ";"));
        var d = new Dialog(forExec ? L.T("designer.confirmExec") : L.T("designer.previewSql"), 760, 500, resizable: true);
        var ed = new SqlEditor(sql) { QueryLanguage = conn?.Language ?? "sql:mysql" };
        ed.Editor.IsReadOnly = true;
        if (IsPg) d.SetBody(PgPreviewBody(K.Box(ed, null, 6, TK.Border), statements));
        else
        {
            var rebuild = statements.Any(s => s.IndexOf("_lemi_new", StringComparison.OrdinalIgnoreCase) >= 0 || s.IndexOf("__temp__", StringComparison.OrdinalIgnoreCase) >= 0);
            d.SetBody(K.Col(8, rebuild && !IsMy ? K.Text(L.T("designer.rebuildHint"), 12, TK.Warning, wrap: true) : null, K.Height(K.Box(ed, null, 6, TK.Border), 360)));
        }
        // PostgreSQL 同网页版：没有语句时只显示「没有需要执行的修改」，不给复制、在控制台打开与执行
        var any = statements.Count > 0 || !IsPg;
        if (any) d.AddButton(L.T("common.copy"), () => Clipboard2.SetText(sql), BtnKind.Ghost);
        if (any) d.AddButton(L.T("designer.toConsole"), () => { if (conn != null) MainWindow.OpenConsole(conn, Db, Catalog, sql); d.Accept(); }, BtnKind.Ghost);
        d.AddButton(L.T("common.close"), d.Cancel);
        if (conn?.CanWrite == true && any)
        {
            Btn? exec = null;
            exec = d.AddButton(L.T("designer.execute"), () => Ui.Run(async () =>
            {
                if (conn.IsProd && !Dialogs.Confirm(L.T("designer.prodTitle"), L.T("designer.prodHint", "name", conn.Name), L.T("designer.execute"), true)) return;
                exec!.IsEnabled = false;
                d.ClearError();
                try
                {
                    var r = await Core.Post(ServerId, $"/connections/{ConnectionId}/designer", Payload(true));
                    var results = r.ArrOrEmpty("results").Objs().ToList();
                    var bad = results.FindIndex(x => x.Str("kind") == "error");
                    MainWindow.Instance?.Explorer.ReloadConnection(ServerId, ConnectionId, Db);
                    _ = Core.Call("lang.invalidate", Json.O("server", ServerId, "connection_id", ConnectionId)).ContinueWith(_ => { }, TaskScheduler.Default);
                    if (bad >= 0)
                    {
                        d.ShowError(L.T("designer.execFailed", "n", bad + 1, "error", results[bad].Str("error")));
                        return;
                    }
                    Toast.Success(L.T("designer.execOk"));
                    d.Accept();
                    var newName = optName.Trim();
                    if (newName.Length > 0 && newName != Table)
                    {
                        Table = newName;
                        Key = $"designer:{ServerId}:{ConnectionId}:{Catalog}:{Db}:{Table}";
                        SetTitle(Table + " · " + L.T("designer.design"));
                    }
                    await Load();
                }
                catch (Exception e) { d.ShowError(e); }
                finally { exec!.IsEnabled = true; }
            }), conn.IsProd ? BtnKind.Danger : BtnKind.Primary);
        }
        return d;
    }

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var options = new List<(string, string)> { ("columns", L.T("designer.sec.columns")), ("indexes", L.T("designer.sec.indexes")), ("fks", L.T("designer.sec.fks")) };
        // PostgreSQL 另有「约束」分区：检查约束（可编辑）与排除约束（只读）
        if (IsPg) options.Add(("checks", L.T("win.designer.pg.constraints")));
        options.Add(("options", L.T("designer.sec.options")));
        var sections = new Segmented(options, Section);
        // 「新增」按钮跟着分区变，换分区时工具栏也要重建
        sections.Changed += s => { Section = s; content.Refresh(); toolbar.Invalidate(); Workbench.Current?.Persist(); };
        var add = Section switch
        {
            "columns" => K.ToolButton(L.T("designer.addColumn"), "plus", () => { cols.Add(new ColDraft { Type = IsMy ? "varchar(255)" : IsPg ? "text" : "TEXT" }); Changed2(); }),
            "indexes" => K.ToolButton(L.T("designer.addIndex"), "plus", () => { idx.Add(new IdxDraft { Method = IsPg ? "BTREE" : "" }); Changed2(); }),
            "fks" => K.ToolButton(L.T("designer.addFk"), "plus", () => { fks.Add(new FkDraft { RefDatabase = Db, Pairs = { ("", "") } }); Changed2(); }),
            "checks" when IsPg => K.ToolButton(L.T("postgres.designer.addCheck"), "plus", PgAddCheck),
            _ => null,
        };
        var title = IsNew ? (optName.Length > 0 ? optName : L.T("designer.newTable")) : Table;
        var items = new List<UIElement?>
        {
            K.Icon("columns", 15, TK.Text2), IsPg ? PgTitle(title) : K.Semi(title, 12.5),
            IsNew ? K.Badge(L.T("designer.newBadge"), TK.Accent, TK.AccentSoft) : null,
            Dirty ? K.Badge(L.T("designer.unsaved"), TK.Warning, TK.WarningSoft) : null,
            K.Gap(8), sections, add, loading ? K.Spin(14) : null, K.Spacer(),
            K.IconButton("refresh", L.T("common.refresh"), () => { if (!Dirty || Dialogs.Confirm(L.T("designer.discardTitle"), L.T("designer.discardHint"), L.T("designer.discard"), true)) Ui.Run(Load); }),
            K.IconButton("undo", L.T("designer.resetChanges"), () => { if (Dialogs.Confirm(L.T("designer.discardTitle"), L.T("designer.discardHint"), L.T("designer.discard"), true)) Ui.Run(Load); }),
            K.ToolButton(L.T("designer.previewSql"), "code", () => Ui.Run(() => Preview(false))),
            K.Button(L.T("designer.execute"), () => Ui.Run(() => Preview(true)), "play", BtnKind.Primary, conn?.CanWrite == true && error.Length == 0),
        };
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 5, 8, 5);
        var col = K.Col(0, row);
        if (problems.Count > 0)
        {
            var text = string.Join("；", problems.Take(3)) + (problems.Count > 3 ? "  " + L.T("designer.moreProblems", "n", problems.Count - 3) : "");
            col.Children.Add(K.Box(K.Row(6, K.Icon("warning", 13, TK.Danger), K.Grow(K.Text(text, 12, TK.Danger, wrap: true))), TK.DangerSoft, 0, null, new Thickness(12, 5, 12, 5)));
        }
        return K.Box(col, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private void Changed2()
    {
        UpdateDirty();
        toolbar.Invalidate();
        content.Invalidate();
    }

    private void Edited()
    {
        var was = Dirty;
        UpdateDirty();
        if (was != Dirty) toolbar.Invalidate();
    }

    private UIElement BuildContent()
    {
        if (error.Length > 0)
            return K.Margin(K.Col(10, K.Error(error), error == L.T("designer.isView") && conn != null ? K.Left(K.Button(L.T("designer.viewDdl"), () => MainWindow.OpenDdl(conn, Db, viewKind, Table, Catalog), "code")) : null), 16);
        if (loading && cols.Count == 0) return K.Center(K.Spin(18));
        FrameworkElement body = Section switch
        {
            "indexes" => IsPg ? PgIndexesPane() : IndexesPane(),
            "fks" => FksPane(),
            "checks" when IsPg => PgChecksPane(),
            "options" => IsPg ? PgOptionsPane() : OptionsPane(),
            _ => IsPg ? PgColumnsPane() : ColumnsPane(),
        };
        var sv = K.Scroll(body, true);
        sv.SetResourceReference(ScrollViewer.BackgroundProperty, TK.Bg);
        return sv;
    }

    private static TextBox Box(string text, Action<string> changed, double width = double.NaN, bool mono = false)
    {
        var t = new TextBox { Text = text, Width = width, MinHeight = 24, Height = 24 };
        if (mono) t.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        t.TextChanged += (_, _) => changed(t.Text);
        return t;
    }

    private static ComboBox Editable(IEnumerable<string> options, string text, Action<string> changed, double width)
    {
        var c = new ComboBox { IsEditable = true, Width = width, Height = 24, MinHeight = 24, Text = text, Padding = new Thickness(0, 0, 24, 0) };
        foreach (var o in options) c.Items.Add(o);
        c.Text = text;
        c.AddHandler(System.Windows.Controls.Primitives.TextBoxBase.TextChangedEvent, new TextChangedEventHandler((_, _) => changed(c.Text)));
        c.SelectionChanged += (_, _) => { if (c.SelectedItem is string s) changed(s); };
        return c;
    }

    private static Grid Header(params (string Text, double Width)[] cols)
    {
        var g = RowGrid(cols.Select(c => c.Width).ToArray());
        for (var i = 0; i < cols.Length; i++)
        {
            var t = K.Text(cols[i].Text, 11.5, TK.Text3, FontWeights.SemiBold);
            Grid.SetColumn(t, i);
            g.Children.Add(t);
        }
        g.Margin = new Thickness(0, 0, 0, 4);
        return g;
    }

    private static Grid RowGrid(double[] widths)
    {
        var g = new Grid();
        foreach (var w in widths) g.ColumnDefinitions.Add(new ColumnDefinition { Width = w < 0 ? new GridLength(1, GridUnitType.Star) : new GridLength(w) });
        return g;
    }

    private static void Put(Grid g, UIElement e, int col)
    {
        if (e is FrameworkElement fe && fe.Margin == default) fe.Margin = new Thickness(0, 0, 6, 0);
        Grid.SetColumn(e, col);
        g.Children.Add(e);
    }

    // ---------- 列 ----------

    private FrameworkElement ColumnsPane()
    {
        var widths = new double[] { 26, 170, 170, 56, 46, 56, 210, -1, 110 };
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 1000 };
        col.Children.Add(Header(("#", 26), (L.T("designer.col.name"), 170), (L.T("designer.col.type"), 170), (L.T("designer.col.nullable"), 56), (L.T("designer.col.pk"), 46),
            (L.T("designer.col.autoInc"), 56), (L.T("designer.col.default"), 210), (L.T("designer.col.comment"), -1), ("", 110)));
        var types = IsMy ? MysqlTypes : SqliteTypes;
        for (var i = 0; i < cols.Count; i++)
        {
            var c = cols[i];
            var index = i;
            var g = RowGrid(widths);
            g.Margin = new Thickness(0, 0, 0, 5);
            Put(g, K.Faint((i + 1).ToString(), 11), 0);
            Put(g, Box(c.Name, v =>
            {
                var old = c.Name;
                c.Name = v;
                // 改列名时同步索引与外键里的引用
                foreach (var ix in idx) ix.Columns = ix.Columns.Select(x => x.Name == old ? (v, x.Length) : x).ToList();
                foreach (var f in fks) f.Pairs = f.Pairs.Select(p => p.Column == old ? (v, p.RefColumn) : p).ToList();
                Edited();
            }), 1);
            if (c.Generated.Length > 0) Put(g, K.Tip(K.Text(c.Type + " · " + L.T("designer.generated"), 12, TK.Text2), c.GenerationExpr), 2);
            else Put(g, Editable(types, c.Type, v => { c.Type = v; Edited(); }, 164), 2);
            Put(g, K.Check("", c.Nullable && !c.Pk, v => { c.Nullable = v; Edited(); }), 3);
            Put(g, K.Check("", c.Pk, v => { c.Pk = v; if (v) c.Nullable = false; Changed2(); }), 4);
            var ai = K.Check("", c.AutoInc, v => { c.AutoInc = v; Edited(); });
            if (!IsMy) K.Tip(ai, L.T("designer.sqliteAutoIncTip"));
            Put(g, ai, 5);
            var defMode = K.Combo(new[] { ("none", L.T("designer.def.none")), ("null", "NULL"), ("value", L.T("designer.def.value")), ("expr", L.T("designer.def.expr")) }, c.DefMode, v => { c.DefMode = v; Changed2(); }, 80);
            defMode.Width = 80;
            defMode.Height = 24;
            var defVal = Box(c.DefValue, v => { c.DefValue = v; Edited(); }, double.NaN, c.DefMode == "expr");
            defVal.IsEnabled = c.DefMode is "value" or "expr";
            var dg = new Grid();
            dg.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(84) });
            dg.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            dg.Children.Add(defMode);
            Grid.SetColumn(defVal, 1);
            dg.Children.Add(defVal);
            Put(g, dg, 6);
            var comment = Box(c.Comment, v => { c.Comment = v; Edited(); });
            comment.IsEnabled = IsMy;
            Put(g, comment, 7);
            var actions = K.Row(0,
                K.IconButton("arrow-up", L.T("designer.moveUp"), () => { if (index > 0) { (cols[index - 1], cols[index]) = (cols[index], cols[index - 1]); Changed2(); } }, 13, 22),
                K.IconButton("arrow-down", L.T("designer.moveDown"), () => { if (index < cols.Count - 1) { (cols[index + 1], cols[index]) = (cols[index], cols[index + 1]); Changed2(); } }, 13, 22),
                MoreButton(c),
                K.IconButton("trash", L.T("common.delete"), () =>
                {
                    cols.RemoveAt(index);
                    foreach (var ix in idx.Where(x => x.Locked.Length == 0)) ix.Columns = ix.Columns.Where(x => x.Name != c.Name).ToList();
                    foreach (var f in fks) f.Pairs = f.Pairs.Select(p => p.Column == c.Name ? ("", p.RefColumn) : p).ToList();
                    Changed2();
                }, 13, 22, fg: TK.Danger));
            Put(g, actions, 8);
            if (c.OrigName.Length > 0 && c.OrigName != c.Name) g.ToolTip = L.T("designer.renamedFrom", "name", c.OrigName);
            col.Children.Add(g);
        }
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("designer.addColumn"), "plus", () => { cols.Add(new ColDraft { Type = IsMy ? "varchar(255)" : "TEXT" }); Changed2(); }), 20, 6, 0, 0)));
        return col;
    }

    /// <summary>列的更多属性：字符集、排序规则、ON UPDATE、不可见</summary>
    private FrameworkElement MoreButton(ColDraft c)
    {
        Btn? b = null;
        b = K.IconButton("more", L.T("designer.details"), () =>
        {
            var pop = new Popup { PlacementTarget = b, Placement = PlacementMode.Bottom, StaysOpen = false, AllowsTransparency = true };
            var form = K.Col(0,
                K.FormRow(L.T("designer.col.charset"), Editable(Charsets, c.Charset, v => { c.Charset = v; Edited(); }, 200), null, 110),
                K.FormRow(L.T("designer.col.collation"), Editable(Collations.Where(x => c.Charset.Length == 0 || x == c.Charset || x.StartsWith(c.Charset + "_", StringComparison.Ordinal)), c.Collation, v => { c.Collation = v; Edited(); }, 200), L.T("designer.collationTip"), 110),
                K.FormRow("ON UPDATE", Box(c.OnUpdate, v => { c.OnUpdate = v; Edited(); }, 200, true), L.T("designer.onUpdateTip"), 110),
                K.FormRow(L.T("designer.col.invisible"), K.Check("", c.Invisible, v => { c.Invisible = v; Edited(); }), L.T("designer.invisibleTip"), 110),
                c.Generated.Length > 0 ? K.FormRow(L.T("designer.generatedExpr"), K.Selectable(c.GenerationExpr, 12, TK.Text2, mono: true), null, 110) : null);
            form.IsEnabled = IsMy;
            var card = K.Box(form, TK.Elevated, 8, TK.Border, new Thickness(14, 12, 14, 4));
            card.Width = 360;
            card.Margin = new Thickness(0, 0, 12, 12);
            card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 14, ShadowDepth = 3, Direction = 270, Opacity = 0.2 };
            pop.Child = card;
            pop.IsOpen = true;
        }, 13, 22);
        return b;
    }

    // ---------- 索引 ----------

    private FrameworkElement IndexesPane()
    {
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 900 };
        if (idx.Count == 0) col.Children.Add(K.Faint(L.T("designer.noIndexes")));
        else col.Children.Add(Header((L.T("designer.idxName"), 180), (L.T("designer.idxType"), 110), (L.T("designer.sec.columns"), -1), (L.T("designer.col.comment"), 200), ("", 40)));
        var kinds = IsMy ? new[] { ("index", L.T("designer.idxKind.index")), ("unique", L.T("designer.idxKind.unique")), ("fulltext", L.T("designer.idxKind.fulltext")), ("spatial", L.T("designer.idxKind.spatial")) }
            : new[] { ("index", L.T("designer.idxKind.index")), ("unique", L.T("designer.idxKind.unique")) };
        for (var i = 0; i < idx.Count; i++)
        {
            var ix = idx[i];
            var index = i;
            var g = RowGrid(new double[] { 180, 110, -1, 200, 40 });
            g.Margin = new Thickness(0, 0, 0, 6);
            var locked = ix.Locked.Length > 0;
            var name = Box(ix.Name, v => { ix.Name = v; Edited(); });
            name.IsEnabled = !locked;
            Put(g, name, 0);
            var kind = K.Combo(kinds, ix.Kind, v => { ix.Kind = v; Edited(); }, 100);
            kind.Height = 24;
            kind.IsEnabled = !locked;
            Put(g, kind, 1);
            var chips = new WrapPanel();
            foreach (var c in ix.Columns.ToList())
            {
                var cc = c;
                var len = IsMy && !locked ? Box(c.Length, v => { var k = ix.Columns.IndexOf(cc); if (k >= 0) { ix.Columns[k] = (cc.Name, v); cc = ix.Columns[k]; } Edited(); }, 40) : null;
                if (len != null) K.Tip(len, L.T("designer.prefixLen"));
                var chip = K.Box(K.Row(4, K.Text(c.Name, 12, TK.Text, mono: true), len,
                    locked ? null : K.IconButton("close", L.T("common.remove"), () => { ix.Columns.Remove(cc); Changed2(); }, 10, 18)), TK.Hover, 4, null, new Thickness(6, 1, 2, 1));
                chip.Margin = new Thickness(0, 0, 4, 2);
                chips.Children.Add(chip);
            }
            if (!locked)
            {
                Btn? addCol = null;
                addCol = K.ToolButton(L.T("designer.addIdxColumn"), "plus", () =>
                    K.ShowMenuBelow(addCol!, cols.Where(c => c.Name.Length > 0 && ix.Columns.All(x => x.Name != c.Name)).Select(c => (MenuSpec?)new MenuSpec(c.Name, () => { ix.Columns.Add((c.Name, "")); Changed2(); }))));
                chips.Children.Add(addCol);
            }
            Put(g, chips, 2);
            var comment = Box(ix.Comment, v => { ix.Comment = v; Edited(); });
            comment.IsEnabled = IsMy && !locked;
            Put(g, comment, 3);
            if (ix.Locked == "auto") Put(g, K.Tip(K.Badge(L.T("designer.idxAuto")), L.T("designer.idxAutoTip")), 4);
            else Put(g, K.IconButton("trash", L.T("common.delete"), () => { idx.RemoveAt(index); Changed2(); }, 13, 22, fg: TK.Danger), 4);
            if (ix.Locked == "expr") g.ToolTip = L.T("designer.idxExprTip");
            col.Children.Add(g);
        }
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("designer.addIndex"), "plus", () => { idx.Add(new IdxDraft()); Changed2(); }), 0, 6, 0, 0)));
        return col;
    }

    // ---------- 外键 ----------

    private FrameworkElement FksPane()
    {
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 960 };
        if (fks.Count == 0) col.Children.Add(K.Faint(L.T("designer.noFks")));
        else col.Children.Add(Header((L.T("designer.fkName"), 170), (L.T("designer.refTable"), 170), (L.T("designer.fkColumn") + " → " + L.T("designer.refColumn"), -1), ("ON DELETE", 120), ("ON UPDATE", 120), ("", 40)));
        var actions = IsMy ? new[] { "RESTRICT", "CASCADE", "SET NULL", "NO ACTION" } : new[] { "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT" };
        var actOpts = new List<(string, string)> { ("", L.T("designer.fkDefault")) };
        actOpts.AddRange(actions.Select(a => (a, a)));
        for (var i = 0; i < fks.Count; i++)
        {
            var f = fks[i];
            var index = i;
            var g = RowGrid(new double[] { 170, 170, -1, 120, 120, 40 });
            g.Margin = new Thickness(0, 0, 0, 8);
            Put(g, Box(f.Name, v => { f.Name = v; Edited(); }), 0);
            Put(g, Editable(tables, f.RefTable, v => { if (f.RefTable == v) return; f.RefTable = v; Edited(); }, 164), 1);
            var pairs = new StackPanel();
            for (var p = 0; p < f.Pairs.Count; p++)
            {
                var pi = p;
                var pr = K.Row(4,
                    K.Width(K.Combo(cols.Where(c => c.Name.Length > 0).Select(c => (c.Name, c.Name)), f.Pairs[p].Column, v => { f.Pairs[pi] = (v, f.Pairs[pi].RefColumn); Edited(); }, 130), 140),
                    K.Icon("arrow-right", 12, TK.Text3),
                    K.Width(Box(f.Pairs[p].RefColumn, v => { f.Pairs[pi] = (f.Pairs[pi].Column, v); Edited(); }), 140),
                    f.Pairs.Count > 1 ? K.IconButton("close", L.T("common.remove"), () => { f.Pairs.RemoveAt(pi); Changed2(); }, 10, 18) : null);
                pr.Margin = new Thickness(0, 0, 0, 3);
                pairs.Children.Add(pr);
            }
            pairs.Children.Add(K.Left(K.Link(L.T("designer.addPair"), () => { f.Pairs.Add(("", "")); Changed2(); })));
            Put(g, pairs, 2);
            var od = K.Combo(actOpts, f.OnDelete, v => { f.OnDelete = v; Edited(); }, 110);
            od.Height = 24;
            od.VerticalAlignment = VerticalAlignment.Top;
            Put(g, od, 3);
            var ou = K.Combo(actOpts, f.OnUpdate, v => { f.OnUpdate = v; Edited(); }, 110);
            ou.Height = 24;
            ou.VerticalAlignment = VerticalAlignment.Top;
            Put(g, ou, 4);
            var del = K.IconButton("trash", L.T("common.delete"), () => { fks.RemoveAt(index); Changed2(); }, 13, 22, fg: TK.Danger);
            del.VerticalAlignment = VerticalAlignment.Top;
            Put(g, del, 5);
            col.Children.Add(g);
        }
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("designer.addFk"), "plus", () => { fks.Add(new FkDraft { RefDatabase = Db, Pairs = { ("", "") } }); Changed2(); }), 0, 6, 0, 0)));
        return col;
    }

    // ---------- 表选项 ----------

    private FrameworkElement OptionsPane()
    {
        var col = new StackPanel { Margin = new Thickness(16, 14, 16, 16), MaxWidth = 640, HorizontalAlignment = HorizontalAlignment.Left };
        col.Children.Add(K.FormRow(L.T("designer.opt.name"), Box(optName, v => { optName = v; Edited(); toolbar.Invalidate(); }, 320)));
        if (!IsMy)
        {
            col.Children.Add(K.Faint(L.T("designer.sqliteOptions"), 12, true));
            return col;
        }
        col.Children.Add(K.FormRow(L.T("designer.opt.engine"), Editable(Engines, optEngine, v => { optEngine = v; Edited(); }, 200)));
        col.Children.Add(K.FormRow(L.T("designer.opt.charset"), Editable(Charsets, optCharset, v => { optCharset = v; Edited(); }, 200)));
        col.Children.Add(K.FormRow(L.T("designer.opt.collation"), Editable(Collations.Where(x => optCharset.Length == 0 || x == optCharset || x.StartsWith(optCharset + "_", StringComparison.Ordinal)), optCollation, v => { optCollation = v; Edited(); }, 260), L.T("designer.collationTip")));
        col.Children.Add(K.FormRow(L.T("designer.opt.comment"), Box(optComment, v => { optComment = v; Edited(); }, 420)));
        col.Children.Add(K.FormRow(L.T("designer.opt.autoInc"), Box(optAutoInc, v => { optAutoInc = v; Edited(); }, 160), L.T("designer.autoIncTip")));
        return col;
    }

    // ================= 生命周期 =================

    public override JObj Persist()
    {
        var o = base.Persist();
        o["table"] = Table;
        o["section"] = Section;
        return o;
    }

    public override void Restore(JObj o)
    {
        Table = o.Str("table");
        Section = o.Str("section", "columns");
    }

    public override string? Pending => Dirty ? L.T("designer.unsaved") : null;

    public override bool ConfirmClose() => !Dirty || Dialogs.Confirm(L.T("designer.discardTitle"), L.T("designer.discardHint"), L.T("designer.discard"), true);

    public override JObj ReadState(int maxRows)
    {
        var st = base.ReadState(maxRows);
        st["table"] = Table;
        return st;
    }
}
