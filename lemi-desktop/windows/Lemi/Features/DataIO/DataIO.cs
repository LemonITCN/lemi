using System.Windows;
using System.Windows.Controls;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 文件操作（docs/desktop.md §7）：文件一律由核心在本机磁盘上读写，界面只给路径（系统打开/保存对话框选）。
/// 带 op 的操作进行中核心发 file.progress，这里转成进度条。
/// </summary>
internal static class FileOps
{
    private static int opSeq;

    public static string NewOp() => "op" + Interlocked.Increment(ref opSeq) + "-" + DateTime.UtcNow.Ticks.ToString("x");

    /// <summary>订阅某个操作的进度（done, total）；返回值 Dispose 取消订阅</summary>
    public static IDisposable Progress(string op, Action<double, double> onProgress)
        => Core.On("file.progress", p =>
        {
            if (p.Str("op") == op) onProgress(p.Num("done"), p.Num("total"));
        });

    /// <summary>服务端给的一次性下载链接 → 让用户选保存位置 → file.download</summary>
    public static async Task<string?> SaveDownload(string server, string url, string suggested, ProgressBar? bar = null, CancellationToken ct = default)
    {
        var ext = IOPath.GetExtension(suggested);
        var dlg = new SaveFileDialog { FileName = suggested, Filter = ext.Length > 0 ? $"*{ext}|*{ext}|*.*|*.*" : "*.*|*.*" };
        if (dlg.ShowDialog() != true) return null;
        var op = NewOp();
        using var sub = bar == null ? null : Progress(op, (d, t) => { bar.Visibility = Visibility.Visible; bar.Maximum = Math.Max(1, t); bar.Value = t > 0 ? d : 0; });
        var r = await Core.Obj("file.download", Json.O("server", server, "url", url, "dest", dlg.FileName, "op", op), ct);
        return r.Str("path", dlg.FileName);
    }

    public static async Task<JObj> Upload(string server, string apiPath, string file, JObj? form = null, string field = "file", ProgressBar? bar = null, CancellationToken ct = default)
    {
        var op = NewOp();
        using var sub = bar == null ? null : Progress(op, (d, t) => { bar.Visibility = Visibility.Visible; bar.Maximum = Math.Max(1, t); bar.Value = d; });
        var p = Json.O("server", server, "path", apiPath.StartsWith("/api/", StringComparison.Ordinal) ? apiPath : "/api/v1" + apiPath, "file", file, "field", field, "op", op);
        if (form != null) p["form"] = form;
        var r = await Core.Call("file.upload", p, ct);
        return r as JObj ?? new JObj { ["$value"] = r };
    }
}

/// <summary>
/// 导出表数据或查询结果（网页版 ExportDialog）：CSV / TSV / Excel / JSON / SQL INSERT / Markdown，服务端流式生成一次性下载链接，
/// 核心下载到本机文件。非关系库没有 SQL INSERT，另有 NDJSON（每行一篇文档）。表格页带着当前的条件、排序与投影
/// （文档库只取哪些字段）；「按当前条件」时一起提交
/// </summary>
internal sealed class ExportDialog : Dialog
{
    private static readonly string[] RelationalFormats = { "csv", "tsv", "xlsx", "json", "sql", "markdown" };
    private static readonly string[] DocFormats = { "csv", "tsv", "xlsx", "json", "ndjson", "markdown" };

    public static void Open(ConnInfo c, string db, string table, string catalog, string where = "", string orderBy = "", string projection = "") =>
        new ExportDialog(c, db, table, catalog, where, orderBy, projection, null).ShowModal();
    public static void OpenQuery(ConnInfo c, string db, string sql, string catalog) => new ExportDialog(c, db, "", catalog, "", "", "", sql).ShowModal();

    private ExportDialog(ConnInfo c, string db, string table, string catalog, string where, string orderBy, string projection, string? sql)
        : base(table.Length > 0 && sql == null ? L.T("dataio.exportTitle", "name", table) : L.T("dataio.exportResultTitle"), 520)
    {
        var relational = NavRules.Relational(c);
        var formats = relational ? RelationalFormats : DocFormats;
        // 记住上次的格式；这种库没有它时关系库用 CSV、非关系库用 JSON
        var remembered = UiState.Section("export").Str("format");
        var format = formats.Contains(remembered) ? remembered : relational ? "csv" : "json";
        var fmt = new Segmented(formats.Select(f => (f, L.T("dataio.formats." + f))), format);
        var hasFilter = sql == null && table.Length > 0 && (where.Trim().Length > 0 || orderBy.Trim().Length > 0 || projection.Trim().Length > 0);
        var scope = new Segmented(new[] { ("filtered", L.T("dataio.scopeFiltered")), ("all", L.T("dataio.scopeAll")) }, "filtered");
        // 按当前条件导出时显示条件原文（关系库带 WHERE）
        var cond = K.Text((relational ? "WHERE " : "") + where.Trim(), 12, TK.Text2, mono: true);
        cond.TextTrimming = TextTrimming.CharacterEllipsis;
        var header = K.Check(L.T("dataio.header"), true);
        var nullText = new Field("", L.T("dataio.nullTextPh"), mono: true);
        var sqlTable = new Field(table, "", mono: true);
        var maxRows = new Field("", L.T("dataio.maxRowsPh"));
        var filename = new Field("", L.T("dataio.filenamePh"));
        var bar = new ProgressBar { Visibility = Visibility.Collapsed, Margin = new Thickness(0, 4, 0, 0) };
        var headerRow = K.FormRow("", header);
        var nullRow = K.FormRow(L.T("dataio.nullText"), nullText);
        var sqlRow = K.FormRow(L.T("dataio.sqlTable"), sqlTable);
        var condRow = K.FormRow("", cond);
        // 同网页版：表头只对 CSV / TSV / Excel，空值写法不用于 JSON / NDJSON / SQL，SQL 表名只对 SQL INSERT
        void Sync()
        {
            var f = fmt.Value;
            headerRow.Visibility = f is "csv" or "tsv" or "xlsx" ? Visibility.Visible : Visibility.Collapsed;
            nullRow.Visibility = f is "json" or "sql" or "ndjson" ? Visibility.Collapsed : Visibility.Visible;
            sqlRow.Visibility = f == "sql" ? Visibility.Visible : Visibility.Collapsed;
            condRow.Visibility = hasFilter && scope.Value == "filtered" && where.Trim().Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        }
        fmt.Changed += _ => Sync();
        scope.Changed += _ => Sync();
        Sync();
        SetBody(K.Col(0,
            K.FormRow(L.T("dataio.format"), fmt, L.T("dataio.exportHint")),
            hasFilter ? K.FormRow(L.T("dataio.scope"), scope) : null,
            hasFilter ? condRow : null,
            headerRow,
            nullRow,
            sqlRow,
            K.FormRow(L.T("dataio.maxRows"), K.Width(maxRows, 140)),
            K.FormRow(L.T("dataio.filename"), filename),
            bar));
        AddButton(L.T("common.cancel"), Cancel);
        Btn? go = null;
        go = AddButton(L.T("common.download"), () => Ui.Run(async () =>
        {
            go!.IsEnabled = false;
            ClearError();
            UiState.Section("export")["format"] = fmt.Value;
            UiState.Changed();
            try
            {
                var body = Json.O("db", db, "format", fmt.Value, "header", header.IsChecked == true, "null_text", nullText.Text);
                if (catalog.Length > 0) body["catalog"] = catalog;
                // 查询文本：text 是现在的字段，sql 是旧字段（旧版服务器只认它；两个都给时服务端用 text）
                if (sql != null)
                {
                    body["text"] = sql;
                    body["sql"] = sql;
                }
                else
                {
                    body["table"] = table;
                    if (scope.Value == "filtered")
                    {
                        body["where"] = where;
                        body["order_by"] = orderBy;
                        if (projection.Trim().Length > 0) body["projection"] = projection;
                    }
                }
                if (fmt.Value == "sql") body["sql_table"] = sqlTable.Text.Trim().Length > 0 ? sqlTable.Text.Trim() : table.Length > 0 ? table : "result";
                if (int.TryParse(maxRows.Text.Trim(), out var n) && n > 0) body["max_rows"] = n;
                if (filename.Text.Trim().Length > 0) body["filename"] = filename.Text.Trim();
                var r = await Core.Post(c.Server.Id, $"/connections/{c.Id}/export", body);
                var path = await FileOps.SaveDownload(c.Server.Id, r.Str("url"), r.Str("filename", "export." + fmt.Value), bar);
                if (path == null) return;
                Toast.Success(L.T("client.file.download_done", "path", path));
                Accept();
            }
            catch (Exception e) { ShowError(e); }
            finally { go!.IsEnabled = true; }
        }), BtnKind.Primary, "download");
    }
}

/// <summary>整库或部分表导出 SQL 文件（自研导出器，spec §11）</summary>
internal sealed class DumpExportDialog : Dialog
{
    public static void Open(ConnInfo c, string db, List<string>? tables) => new DumpExportDialog(c, db, tables).ShowModal();

    private DumpExportDialog(ConnInfo c, string db, List<string>? pre) : base(L.T("dataio.dumpTitle", "db", db), 580, 600, resizable: true)
    {
        var mysql = c.Language == "sql:mysql";
        var content = new Segmented(new[] { ("both", L.T("dataio.both")), ("structure", L.T("dataio.structureOnly")), ("data", L.T("dataio.dataOnly")) }, "both");
        var objects = new List<(string Name, bool View)>();
        var picked = new HashSet<string>();
        var filter = new Field("", L.T("common.search"));
        var list = new StackPanel();
        var count = K.Faint("");
        void Render()
        {
            list.Children.Clear();
            foreach (var o in objects.Where(o => filter.Text.Length == 0 || o.Name.IndexOf(filter.Text, StringComparison.OrdinalIgnoreCase) >= 0))
            {
                var name = o.Name;
                var cb = K.Check(o.Name + (o.View ? "  (" + L.T("explorer.views") + ")" : ""), picked.Contains(o.Name), v => { if (v) picked.Add(name); else picked.Remove(name); count.Text = L.T("dataio.selectedN", "n", picked.Count, "total", objects.Count); });
                cb.Margin = new Thickness(4, 2, 4, 2);
                list.Children.Add(cb);
            }
            count.Text = L.T("dataio.selectedN", "n", picked.Count, "total", objects.Count);
        }
        filter.Changed += _ => Render();
        var extended = K.Check(L.T("dataio.extendedInsert"), true);
        var drop = K.Check(L.T("dataio.includeDrop"), true);
        var createDb = K.Check(L.T("dataio.createDatabase"), false);
        var keepDefiner = K.Check(L.T("dataio.keepDefiner"), false);
        var gzip = K.Check(L.T("dataio.gzip"), false);
        var bar = new ProgressBar { Visibility = Visibility.Collapsed };
        var objHead = K.Row(8, K.Text(L.T("dataio.objects"), 12, TK.Text2), K.Info(L.T("dataio.allObjectsHint")), count, K.Spacer(),
            K.Link(L.T("dataio.selectAll"), () => { foreach (var o in objects) picked.Add(o.Name); Render(); }),
            K.Link(L.T("dataio.selectNone"), () => { picked.Clear(); Render(); }));
        var listBox = K.Box(K.Scroll(list), TK.Input, 5, TK.Border, new Thickness(4));
        listBox.Height = 220;
        SetBody(K.Col(10,
            K.FormRow(L.T("dataio.content"), content, null, 100),
            objHead, filter, listBox,
            K.Row(4, extended, K.Info(L.T("dataio.extendedInsertHelp"))),
            K.Row(4, drop, K.Info(L.T("dataio.includeDropHelp"))),
            mysql ? createDb : null,
            mysql ? K.Row(4, keepDefiner, K.Info(L.T("dataio.keepDefinerHelp"))) : null,
            gzip, bar));
        AddButton(L.T("common.cancel"), Cancel);
        Btn? go = null;
        go = AddButton(L.T("table.export"), () => Ui.Run(async () =>
        {
            if (picked.Count == 0)
            {
                ShowError(L.T("dataio.mustSelect"));
                return;
            }
            go!.IsEnabled = false;
            ClearError();
            try
            {
                var body = Json.O("databases", Json.A(mysql ? db : db.Length > 0 ? db : "main"), "no_data", content.Value == "structure", "no_structure", content.Value == "data",
                    "no_drop", drop.IsChecked != true, "extended_insert", extended.IsChecked == true, "gzip", gzip.IsChecked == true);
                if (mysql)
                {
                    body["create_database"] = createDb.IsChecked == true;
                    body["keep_definer"] = keepDefiner.IsChecked == true;
                }
                if (picked.Count < objects.Count) body["tables"] = Json.A(objects.Where(o => picked.Contains(o.Name)).Select(o => o.Name));
                var r = await Core.Post(c.Server.Id, $"/connections/{c.Id}/dump/export", body);
                var path = await FileOps.SaveDownload(c.Server.Id, r.Str("url"), r.Str("filename", db + ".sql"), bar);
                if (path == null) return;
                Toast.Success(L.T("client.file.download_done", "path", path));
                Accept();
            }
            catch (Exception e) { ShowError(e); }
            finally { go!.IsEnabled = true; }
        }), BtnKind.Primary, "download");
        Loaded += (_, _) => Ui.Run(async () =>
        {
            try
            {
                var o = await Core.Get(c.Server.Id, $"/connections/{c.Id}/databases/{Uri.EscapeDataString(db)}/objects");
                objects.AddRange(o.ArrOrEmpty("tables").Objs().Select(x => (x.Str("name"), false)));
                objects.AddRange(o.ArrOrEmpty("views").Objs().Select(x => (x.Str("name"), true)));
                foreach (var n in pre is { Count: > 0 } ? pre.Where(p => objects.Any(x => x.Name == p)) : objects.Select(x => x.Name)) picked.Add(n);
                Render();
                if (objects.Count == 0) list.Children.Add(K.Faint(L.T("dataio.noObjects")));
            }
            catch (Exception e) { ShowError(e); }
        });
    }
}

/// <summary>运行 SQL 文件（.sql / .sql.gz，Lemi、Navicat、mysqldump 导出的都认）：核心以 multipart 上传，服务端边读边执行，实时进度</summary>
internal sealed class RunSqlFileDialog : Dialog
{
    private bool running;
    private CancellationTokenSource? cts;

    public static void Open(ConnInfo c, string db) => new RunSqlFileDialog(c, db).ShowModal();

    protected override bool CanCancel() => !running;

    private RunSqlFileDialog(ConnInfo c, string db) : base(L.T("dataio.runTitle"), 620)
    {
        var mysql = c.Language == "sql:mysql";
        var file = "";
        var fileText = K.Faint(L.T("dataio.chooseFile"));
        var pick = K.Button(L.T("dataio.chooseFile"), () =>
        {
            var dlg = new OpenFileDialog { Filter = "SQL|*.sql;*.sql.gz;*.gz|*.*|*.*" };
            if (dlg.ShowDialog() != true) return;
            file = dlg.FileName;
            var size = new System.IO.FileInfo(file).Length;
            fileText.Text = IOPath.GetFileName(file) + "  ·  " + Fmt.Bytes(size);
            fileText.SetResourceReference(TextBlock.ForegroundProperty, TK.Text);
        }, "file");
        var target = K.Combo(new[] { (db, db) }, db, null, 200);
        var policy = new Segmented(new[] { ("stop", L.T("dataio.stopOnError")), ("continue", L.T("dataio.continueOnError")) }, "stop");
        var bar = new ProgressBar { Visibility = Visibility.Collapsed };
        var progress = K.Faint("");
        var result = new Border();
        SetBody(K.Col(0,
            K.FormRow(L.T("dataio.file"), K.Row(8, pick, K.Grow(fileText)), L.T("dataio.fileTypes")),
            mysql ? K.FormRow(L.T("dataio.targetDb"), K.Left(target), L.T("dataio.targetDbHelp")) : null,
            K.FormRow(L.T("dataio.onError"), K.Left(policy)),
            bar, progress, result));
        if (mysql)
            Loaded += (_, _) => Ui.Run(async () =>
            {
                try
                {
                    var r = await Core.Get(c.Server.Id, $"/connections/{c.Id}/databases");
                    target.Items.Clear();
                    foreach (var d in r.ArrOrEmpty("databases").Objs().Where(d => !d.Bool("system")))
                    {
                        var item = new ComboBoxItem { Content = d.Str("name"), Tag = d.Str("name") };
                        target.Items.Add(item);
                        if (d.Str("name") == db) target.SelectedItem = item;
                    }
                }
                catch { }
            });
        AddButton(L.T("common.close"), Cancel);
        Btn? go = null;
        go = AddButton(L.T("dataio.run"), () => Ui.Run(async () =>
        {
            if (running)
            {
                cts?.Cancel();
                return;
            }
            if (file.Length == 0) return;
            if (c.IsProd && !Dialogs.Confirm(L.T("dataio.prodRunTitle"), L.T("dataio.prodRunHint", "name", c.Name), L.T("dataio.run"), true)) return;
            running = true;
            ((TextBlock)((Flex)go!.Child).Children[1]).Text = L.T("dataio.cancelRun");
            ClearError();
            result.Child = null;
            cts = new CancellationTokenSource();
            var size = new System.IO.FileInfo(file).Length;
            var gz = file.EndsWith(".gz", StringComparison.OrdinalIgnoreCase);
            using var sub = Core.On("server.event", p =>
            {
                if (p.Str("server") != c.Server.Id || p.Str("t") != "dump_import_progress") return;
                var d = p.ObjOrEmpty("d");
                if (d.Str("connection_id") != c.Id) return;
                bar.Visibility = Visibility.Visible;
                var total = d.Num("total", gz ? 0 : size);
                bar.Maximum = Math.Max(1, total);
                bar.Value = Math.Min(bar.Maximum, d.Num("bytes"));
                progress.Text = L.T("dataio.statements", "n", d.Num("statements")) + (d.Num("errors") > 0 ? " · " + L.T("dataio.errorsN", "n", d.Num("errors")) : "") +
                                (d.Str("table").Length > 0 ? " · " + L.T("dataio.currentTable", "t", d.Str("table")) : "");
            });
            try
            {
                var form = Json.O("db", mysql ? K.ComboValue(target) : "", "continue_on_error", policy.Value == "continue" ? "true" : "false", "size", size.ToString());
                var r = await FileOps.Upload(c.Server.Id, $"/connections/{c.Id}/dump/import", file, form, "file", bar, cts.Token);
                ShowResult(result, r);
                var errors = r.Num("errors", r.Num("Errors"));
                var stmts = r.Num("statements", r.Num("Statements"));
                if (errors > 0) Toast.Info(L.T("dataio.doneWithErrors", "n", stmts, "e", errors));
                else Toast.Success(L.T("dataio.doneOk", "n", stmts));
            }
            catch (OperationCanceledException) { ShowError(L.T("dataio.aborted")); }
            catch (CoreError e) when (e.Code == "canceled") { ShowError(L.T("dataio.aborted")); }
            catch (Exception e)
            {
                ShowError(e);
                if (e is CoreError ce && ce.Extra != null) ShowResult(result, ce.Extra);
            }
            finally
            {
                running = false;
                ((TextBlock)((Flex)go!.Child).Children[1]).Text = L.T("dataio.run");
                MainWindow.Instance?.Explorer.ReloadConnection(c.Server.Id, c.Id);
            }
        }), BtnKind.Primary, "play");
    }

    private static void ShowResult(Border host, JObj r)
    {
        object? G(string a, string b) => r.Has(a) ? r[a] : r[b];
        var errs = (G("error_list", "ErrorList") as JArr ?? new JArr()).Objs().ToList();
        var fmt = Json.AsString(G("format", "Format"), "unknown");
        var col = K.Col(6,
            K.Text(L.T("dataio.statements", "n", Json.AsNumber(G("statements", "Statements"))) + " · " + L.T("dataio.sourceFormat") + "：" + L.TOr("dataio.formatNames." + fmt, "dataio.formatNames.unknown"), 12.5, TK.Text),
            !Json.AsBool(G("complete", "Complete"), true) ? K.Text(L.T("dataio.incomplete"), 12, TK.Warning) : null,
            Json.AsNumber(G("skipped", "Skipped")) > 0 ? K.Faint(L.T("dataio.skipped", "n", Json.AsNumber(G("skipped", "Skipped")))) : null);
        foreach (var e in errs.Take(50))
        {
            object? E(string a, string b) => e.Has(a) ? e[a] : e[b];
            col.Children.Add(K.Text($"{L.T("dataio.errLine")} {Json.AsString(E("line", "Line"))} · {Json.AsString(E("error", "Error"))}", 12, TK.Danger, wrap: true));
        }
        host.Child = K.Box(K.Scroll(col), TK.BgAlt, 6, null, new Thickness(12, 10, 12, 10));
        host.MaxHeight = 260;
        host.Margin = new Thickness(0, 10, 0, 0);
    }
}

/// <summary>
/// 导入到表或集合（网页版 ImportDialog）：三步向导——选择文件与预览（表头、工作表）→ 列映射与选项 → 完成。
/// 关系库导入 CSV / TSV / Excel 到表的列，分批事务，可整体回滚或跳过出错的行。非关系库另外接受 JSON（文档数组）与 NDJSON
/// （每行一篇），文档原样写入、不需要映射；表格文件按字段映射，字段是集合里已有的顶层字段加上文件表头。
/// 文档库一般不能整体撤销：出错时停止（已导入的保留）或跳过出错的文档。
/// </summary>
internal sealed class ImportDialog : Dialog
{
    /// <summary>导入目标的一列（关系库的列 / 文档的字段）</summary>
    private sealed record Target(string Name, string Type, bool Generated);

    private readonly ConnInfo c;
    private readonly string db, table, catalog;
    private readonly bool relational;
    private int step = 1;
    private string file = "", sheet = "";
    private long fileSize;
    /// <summary>import/preview 的返回：{import_id, format, sheets?, sample, docs?, fields?}</summary>
    private JObj? pv;
    private List<Target> columns = new();
    private readonly Dictionary<string, int> mapping = new(StringComparer.Ordinal);
    private bool header = true, emptyAsNull = true, skipErrors, busy, uploading, imported;
    private readonly Field nullText = new("", L.T("dataio.nullMarkerPh"), mono: true);
    private JObj? result;
    private readonly Border body = new();
    private readonly ProgressBar bar = new() { Visibility = Visibility.Collapsed, Height = 3, Margin = new Thickness(0, 4, 0, 0) };

    public static bool Open(ConnInfo c, string db, string table, string catalog)
    {
        var d = new ImportDialog(c, db, table, catalog);
        d.ShowModal();
        return d.imported;
    }

    protected override bool CanCancel() => !busy;

    private ImportDialog(ConnInfo c, string db, string table, string catalog) : base(L.T("dataio.importTitle", "name", table), 760, 600, resizable: true)
    {
        this.c = c;
        this.db = db;
        this.table = table;
        this.catalog = catalog;
        relational = NavRules.Relational(c);
        SetBody(body);
        Render();
        Loaded += (_, _) => Ui.Run(LoadColumns);
    }

    /// <summary>导入目标：关系库为表的列；文档库为集合里已有的顶层字段（新集合或取不到结构时为空，按文件表头新建字段）</summary>
    private async Task LoadColumns()
    {
        try
        {
            var t = await Core.Get(c.Server.Id, $"/connections/{c.Id}/databases/{Uri.EscapeDataString(db)}/tables/{Uri.EscapeDataString(table)}",
                catalog.Length > 0 ? Json.O("catalog", catalog) : null);
            columns = relational
                ? t.ArrOrEmpty("columns").Objs().Select(x => new Target(x.Str("name"), x.Str("type"), x.Str("generated").Length > 0)).ToList()
                : t.ArrOrEmpty("fields").Objs().Where(f => !f.Str("name").Contains('.'))
                    .Select(f => new Target(f.Str("name"), string.Join(" | ", f.ObjOrEmpty("types").Select(kv => kv.Key)), false)).ToList();
            if (pv != null) AutoMap();
            Render();
        }
        catch (Exception e)
        {
            if (relational) ShowError(e);
        }
    }

    // ================= 文件与预览 =================

    /// <summary>上传的是 JSON / NDJSON 文档（原样写入，不需要映射）</summary>
    private bool IsDocFile => pv?.Str("format") is "json" or "ndjson";

    private List<JArr> Sample() => pv?.ArrOrEmpty("sample").Select(x => x as JArr ?? new JArr()).ToList() ?? new List<JArr>();

    private List<string> HeaderRow() => header && Sample() is { Count: > 0 } s ? s[0].Select(x => Json.AsString(x)).ToList() : new List<string>();

    /// <summary>文件的列（文档文件为字段）</summary>
    private List<string> FileCols()
    {
        if (IsDocFile) return pv!.Strs("fields");
        var s = Sample();
        var n = s.Select(r => r.Count).DefaultIfEmpty(0).Max();
        var head = HeaderRow();
        return Enumerable.Range(0, n).Select(i => i < head.Count && head[i].Length > 0 ? head[i] : L.T("dataio.colN", "n", i + 1)).ToList();
    }

    /// <summary>预览的前 8 行（文档文件按字段列出，嵌套的值写成紧凑 JSON）</summary>
    private List<List<string>> SampleRows()
    {
        if (IsDocFile)
        {
            var fields = pv!.Strs("fields");
            return pv.ArrOrEmpty("docs").Take(8).Select(d => fields.Select(f => d is JObj o && o.Has(f) ? Cell(o[f]) : "").ToList()).ToList();
        }
        return Sample().Skip(header ? 1 : 0).Take(8).Select(r => r.Select(x => Json.AsString(x)).ToList()).ToList();
    }

    private static string Cell(object? v)
    {
        var s = v as string ?? Json.Stringify(v);
        return s.Length > 200 ? s.Substring(0, 200) + "…" : s;
    }

    /// <summary>映射目标：关系库为表的列；文档库为已有字段加上文件表头里的新字段</summary>
    private List<Target> Targets()
    {
        if (relational) return columns;
        var outList = new List<Target>(columns);
        foreach (var h in HeaderRow().Select(x => x.Trim()).Where(x => x.Length > 0))
            if (outList.All(x => x.Name != h)) outList.Add(new Target(h, "", false));
        return outList;
    }

    private int MappedCount => mapping.Values.Count(v => v >= 0);

    /// <summary>自动对应（同网页版 autoMapping）：有表头时按名称（先忽略大小写，再忽略空白、下划线、连字符与点），没有表头时按位置</summary>
    private void AutoMap()
    {
        mapping.Clear();
        if (IsDocFile) return;
        var names = Targets().Where(x => !x.Generated).Select(x => x.Name).ToList();
        var n = FileCols().Count;
        foreach (var name in names) mapping[name] = -1;
        if (!header)
        {
            for (var i = 0; i < names.Count && i < n; i++) mapping[names[i]] = i;
            return;
        }
        var head = HeaderRow();
        var used = new HashSet<int>();
        static string Norm(string s) => new(s.Trim().ToLowerInvariant().Where(ch => !char.IsWhiteSpace(ch) && ch is not ('_' or '-' or '.')).ToArray());
        foreach (var key in new Func<string, string>[] { x => x.Trim().ToLowerInvariant(), Norm })
            foreach (var name in names)
            {
                if (mapping[name] >= 0) continue;
                var k = key(name);
                var i = head.FindIndex(h => key(h) == k);
                while (i >= 0 && used.Contains(i)) i = head.FindIndex(i + 1, h => key(h) == k);
                if (i < 0) continue;
                mapping[name] = i;
                used.Add(i);
            }
    }

    private void Pick()
    {
        var filter = relational ? "CSV / TSV / Excel|*.csv;*.tsv;*.txt;*.xlsx|*.*|*.*"
            : "JSON / NDJSON / CSV / TSV / Excel|*.json;*.ndjson;*.jsonl;*.csv;*.tsv;*.txt;*.xlsx|*.*|*.*";
        var dlg = new OpenFileDialog { Filter = filter };
        if (dlg.ShowDialog() != true) return;
        file = dlg.FileName;
        try { fileSize = new System.IO.FileInfo(file).Length; }
        catch { fileSize = 0; }
        sheet = "";
        Ui.Run(Upload);
    }

    private async Task Upload()
    {
        if (file.Length == 0) return;
        uploading = true;
        ClearError();
        Render();
        try
        {
            pv = await FileOps.Upload(c.Server.Id, $"/connections/{c.Id}/import/preview", file, sheet.Length > 0 ? Json.O("sheet", sheet) : null, "file", bar);
            if (sheet.Length == 0 && pv.Strs("sheets").Count > 0) sheet = pv.Strs("sheets")[0];
            AutoMap();
        }
        catch (Exception e)
        {
            pv = null;
            ShowError(e);
        }
        finally
        {
            uploading = false;
            bar.Visibility = Visibility.Collapsed;
            Render();
        }
    }

    private async Task Run()
    {
        if (pv == null) return;
        if (!IsDocFile && MappedCount == 0)
        {
            ShowError(L.T("dataio.noMapping"));
            return;
        }
        busy = true;
        ClearError();
        Render();
        try
        {
            var m = new JObj();
            foreach (var kv in mapping.Where(x => x.Value >= 0)) m[kv.Key] = kv.Value;
            var p = Json.O("import_id", pv.Str("import_id"), "db", db, "table", table, "sheet", sheet, "header", header, "mapping", m,
                "empty_as_null", emptyAsNull, "null_text", nullText.Text, "skip_errors", skipErrors);
            if (catalog.Length > 0) p["catalog"] = catalog;
            result = await Core.Post(c.Server.Id, $"/connections/{c.Id}/import/run", p);
            imported = true;
            step = 3;
        }
        catch (Exception e)
        {
            ShowError(e);
            if (Errors.Code(e) == "import_expired")
            {
                pv = null;
                step = 1;
            }
        }
        finally
        {
            busy = false;
            Render();
        }
    }

    // ================= 界面 =================

    private void Render()
    {
        var col = K.Col(14, Steps());
        col.Children.Add(step switch
        {
            1 => StepFile(),
            2 when IsDocFile => StepDocOptions(),
            2 => StepMapping(),
            _ => StepDone(),
        });
        body.Child = col;
        Footer.Children.Clear();
        if (step == 1)
        {
            AddButton(L.T("common.cancel"), Cancel);
            AddButton(L.T("common.next"), () =>
            {
                step = 2;
                ClearError();
                Render();
            }, BtnKind.Primary).IsEnabled = pv != null && !uploading;
        }
        else if (step == 2)
        {
            AddButton(L.T("common.back"), () =>
            {
                step = 1;
                Render();
            }).IsEnabled = !busy;
            // 进行中：按钮显示「正在导入…」并且不能再点
            if (busy) AddButton(L.T("dataio.importing"), () => { }, BtnKind.Primary, "upload").IsEnabled = false;
            else AddButton(L.T("dataio.doImport"), () => Ui.Run(Run), BtnKind.Primary, "upload").IsEnabled = IsDocFile || MappedCount > 0;
        }
        else AddButton(L.T("common.done"), Accept, BtnKind.Primary);
    }

    /// <summary>步骤条：当前步骤强调色，已完成的打勾</summary>
    private FrameworkElement Steps()
    {
        var row = K.Row(18);
        var names = new[] { "stepFile", IsDocFile ? "stepOptions" : "stepMap", "stepDone" };
        for (var i = 0; i < names.Length; i++)
        {
            var n = i + 1;
            var on = step == n;
            var done = step > n;
            UIElement mark = done ? K.Icon("check", 11, TK.Accent) : K.Text(n.ToString(), 11, on ? TK.AccentText : TK.Text2, FontWeights.SemiBold);
            if (mark is FrameworkElement fe) fe.HorizontalAlignment = HorizontalAlignment.Center;
            var circle = new Border { Width = 18, Height = 18, CornerRadius = new CornerRadius(9), Child = mark };
            circle.SetResourceReference(Border.BackgroundProperty, on ? TK.Accent : done ? TK.AccentSoft : TK.Hover);
            row.Children.Add(K.Row(6, circle, K.Text(L.T("dataio." + names[i]), 12.5, on ? TK.Text : done ? TK.Text2 : TK.Text3, on ? FontWeights.SemiBold : FontWeights.Normal)));
        }
        return row;
    }

    private UIElement StepFile()
    {
        var col = K.Col(12);
        var types = relational ? L.T("dataio.importFileTypes") : L.T("dataio.importFileTypesDocs");
        var picker = K.Row(10, K.Icon("upload", 18, TK.Text2),
            file.Length > 0 ? K.Grow(K.Text(IOPath.GetFileName(file), 13, TK.Text, FontWeights.SemiBold)) : K.Grow(K.Faint(L.T("dataio.chooseFile"), 13)),
            file.Length > 0 && fileSize > 0 ? K.Faint(Fmt.Bytes(fileSize), 12) : null,
            uploading ? K.Spin(14) : null);
        // 点整块选文件（同网页版的选择框）
        var pickBtn = new Btn
        {
            Child = picker, Padding = new Thickness(12, 10, 12, 10), CornerRadius = new CornerRadius(6), NormalKey = TK.Input, BorderKey = TK.BorderStrong,
            BorderThickness = new Thickness(1), IsEnabled = !uploading,
        };
        pickBtn.UpdateLook();
        pickBtn.Click += Pick;
        col.Children.Add(K.Col(6, K.Row(4, K.Text(L.T("dataio.file"), 12, TK.Text2), K.Info(types)), pickBtn, bar));
        if (pv == null) return col;
        if (!IsDocFile)
        {
            var headerCheck = K.Check(L.T("dataio.hasHeader"), header, v =>
            {
                header = v;
                AutoMap();
                Render();
            });
            var sheets = pv.Strs("sheets");
            col.Children.Add(K.Row(16, headerCheck,
                sheets.Count > 0 ? K.Row(6, K.Text(L.T("dataio.sheet"), 12, TK.Text2), K.Combo(sheets.Select(s => (s, s)), sheet, v =>
                {
                    if (v == sheet) return;
                    sheet = v;
                    Ui.Run(Upload);
                }, 180)) : null));
        }
        var rows = SampleRows();
        col.Children.Add(K.Text(L.T("dataio.preview", "n", rows.Count), 12, TK.Text2));
        col.Children.Add(PreviewTable(FileCols(), rows));
        return col;
    }

    /// <summary>预览表：表头加最多 8 行，单元格等宽字体、超长截断</summary>
    private static FrameworkElement PreviewTable(List<string> cols, List<List<string>> rows)
    {
        var g = new Grid();
        for (var i = 0; i < cols.Count; i++) g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        for (var r = 0; r <= rows.Count; r++) g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        for (var i = 0; i < cols.Count; i++)
        {
            var h = K.Text(cols[i], 11.5, TK.Text2, FontWeights.SemiBold, mono: true);
            h.Margin = new Thickness(8, 4, 12, 4);
            h.MaxWidth = 220;
            h.TextTrimming = TextTrimming.CharacterEllipsis;
            Grid.SetColumn(h, i);
            g.Children.Add(h);
            for (var r = 0; r < rows.Count; r++)
            {
                var t = K.Text(i < rows[r].Count ? rows[r][i] : "", 11.5, TK.Text, mono: true);
                t.Margin = new Thickness(8, 2, 12, 2);
                t.MaxWidth = 220;
                t.TextTrimming = TextTrimming.CharacterEllipsis;
                Grid.SetColumn(t, i);
                Grid.SetRow(t, r + 1);
                g.Children.Add(t);
            }
        }
        var box = K.Box(K.Scroll(g, true), TK.BgAlt, 6, TK.Border, new Thickness(2));
        box.MaxHeight = 240;
        return box;
    }

    private UIElement StepDocOptions() => K.Col(14,
        K.Row(6, K.Top(K.Margin(K.Icon("info", 14, TK.Text2), 0, 2, 0, 0)), K.Grow(K.Text(L.T("dataio.docsAsIs"), 13, TK.Text2, wrap: true))),
        K.FormRow(L.T("dataio.errorPolicy"), K.Left(DocPolicy()), null, 150));

    private Segmented DocPolicy()
    {
        var s = new Segmented(new[] { ("stop", L.T("dataio.stopOnErrorDocs")), ("skip", L.T("dataio.skipBadDocs")) }, skipErrors ? "skip" : "stop");
        s.Changed += v => skipErrors = v == "skip";
        return s;
    }

    private UIElement StepMapping()
    {
        var col = K.Col(10);
        col.Children.Add(K.Row(8, K.Text(L.T("dataio.mapping"), 12, TK.Text2), K.Spacer(), K.Link(L.T("dataio.autoMap"), () =>
        {
            AutoMap();
            Render();
        })));
        var fileCols = FileCols();
        var opts = new List<(string, string)> { ("-1", L.T("dataio.skipColumn")) };
        for (var i = 0; i < fileCols.Count; i++) opts.Add((i.ToString(), fileCols[i]));
        var list = new StackPanel();
        foreach (var t in Targets())
        {
            var name = t.Name;
            var g = new Grid { Margin = new Thickness(10, 5, 10, 5) };
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(28) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            var typeText = t.Type + (t.Generated ? " · " + L.T("dataio.generated") : "");
            var left = K.Col(1, K.Text(name, 12.5, TK.Text, mono: true), typeText.Length > 0 ? K.Faint(typeText, 11) : null);
            var arrow = K.Center(K.Icon("arrow-left", 14, TK.Text3));
            var cb = K.Combo(opts, mapping.TryGetValue(name, out var v) ? v.ToString() : "-1", x =>
            {
                mapping[name] = int.Parse(x);
                Render();
            }, 0);
            cb.HorizontalAlignment = HorizontalAlignment.Stretch;
            cb.IsEnabled = !t.Generated;
            Grid.SetColumn(arrow, 1);
            Grid.SetColumn(cb, 2);
            g.Children.Add(left);
            g.Children.Add(arrow);
            g.Children.Add(cb);
            list.Children.Add(g);
            list.Children.Add(K.HLine());
        }
        if (list.Children.Count > 0) list.Children.RemoveAt(list.Children.Count - 1);
        var box = K.Box(K.Scroll(list), null, 6, TK.Border, new Thickness(0));
        box.MaxHeight = 300;
        col.Children.Add(box);
        var emptyCheck = K.Check(L.T("dataio.emptyAsNull"), emptyAsNull, v => emptyAsNull = v);
        Segmented policy;
        if (relational)
        {
            policy = new Segmented(new[] { ("rollback", L.T("dataio.rollbackAll")), ("skip", L.T("dataio.skipBadRows")) }, skipErrors ? "skip" : "rollback");
            policy.Changed += v => skipErrors = v == "skip";
        }
        else policy = DocPolicy();
        col.Children.Add(K.Col(8,
            K.FormRow("", emptyCheck, null, 150),
            K.FormRow(L.T("dataio.nullMarker"), K.Width(nullText, 200), null, 150),
            K.FormRow(L.T("dataio.errorPolicy"), K.Left(policy), null, 150)));
        return col;
    }

    private UIElement StepDone()
    {
        var col = K.Col(10);
        if (result == null) return col;
        var failed = result.Num("failed");
        var inserted = result.Num("inserted");
        var title = relational
            ? failed > 0 ? L.T("dataio.importedWithFailed", "n", inserted, "f", failed) : L.T("dataio.imported", "n", inserted)
            : failed > 0 ? L.T("dataio.importedDocsWithFailed", "n", inserted, "f", failed) : L.T("dataio.importedDocs", "n", inserted);
        col.Children.Add(K.Row(12, K.Icon(failed > 0 ? "warning" : "success", 22, failed > 0 ? TK.Warning : TK.Success),
            K.Col(2, K.Text(title, 15, TK.Text, FontWeights.SemiBold), K.Faint(L.T("dataio.duration", "ms", result.Num("duration_ms")), 12))));
        // 出错的行：服务端给文字（旧版为 {row, error}）
        var errs = result.ArrOrEmpty("errors").Select(e => e switch
        {
            string s => s,
            JObj o => $"{L.T("dataio.errLine")} {o.Str("row", o.Str("line"))} · {o.Str("error")}",
            _ => Json.AsString(e),
        }).Where(s => s.Length > 0).Take(200).ToList();
        if (errs.Count > 0)
        {
            col.Children.Add(K.Text(L.T("dataio.importErrors"), 12, TK.Text2));
            var list = K.Col(2);
            foreach (var e in errs) list.Children.Add(K.Selectable(e, 12, TK.Danger, mono: true));
            var box = K.Box(K.Scroll(list), TK.BgAlt, 6, TK.Border, new Thickness(10, 6, 10, 6));
            box.MaxHeight = 200;
            col.Children.Add(box);
        }
        return col;
    }
}
