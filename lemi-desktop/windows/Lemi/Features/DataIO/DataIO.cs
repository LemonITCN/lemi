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
/// 导出表数据或查询结果（CSV / TSV / Excel / JSON / SQL INSERT / Markdown）：服务端流式生成一次性下载链接，核心下载到本机文件。
/// 表格页带着当前的条件、排序与投影（文档库只取哪些字段，同网页版 ExportDialog 的 projection）；「按当前条件」时一起提交
/// </summary>
internal sealed class ExportDialog : Dialog
{
    private static readonly string[] Formats = { "csv", "tsv", "xlsx", "json", "sql", "markdown" };

    public static void Open(ConnInfo c, string db, string table, string catalog, string where = "", string orderBy = "", string projection = "") =>
        new ExportDialog(c, db, table, catalog, where, orderBy, projection, null).ShowModal();
    public static void OpenQuery(ConnInfo c, string db, string sql, string catalog) => new ExportDialog(c, db, "", catalog, "", "", "", sql).ShowModal();

    private ExportDialog(ConnInfo c, string db, string table, string catalog, string where, string orderBy, string projection, string? sql)
        : base(table.Length > 0 && sql == null ? L.T("dataio.exportTitle", "name", table) : L.T("dataio.exportResultTitle"), 520)
    {
        var remembered = UiState.Section("export").Str("format", "csv");
        var format = Formats.Contains(remembered) ? remembered : "csv";
        var fmt = new Segmented(Formats.Select(f => (f, L.T("dataio.formats." + f))), format);
        var hasFilter = sql == null && table.Length > 0 && (where.Trim().Length > 0 || orderBy.Trim().Length > 0 || projection.Trim().Length > 0);
        var scope = new Segmented(new[] { ("filtered", L.T("dataio.scopeFiltered")), ("all", L.T("dataio.scopeAll")) }, "filtered");
        var header = K.Check(L.T("dataio.header"), true);
        var nullText = new Field("", L.T("dataio.nullTextPh"));
        var sqlTable = new Field(table, "");
        var maxRows = new Field("", L.T("dataio.maxRowsPh"));
        var filename = new Field("", L.T("dataio.filenamePh"));
        var bar = new ProgressBar { Visibility = Visibility.Collapsed, Margin = new Thickness(0, 4, 0, 0) };
        var sqlRow = K.FormRow(L.T("dataio.sqlTable"), sqlTable);
        void Sync() => sqlRow.Visibility = fmt.Value == "sql" ? Visibility.Visible : Visibility.Collapsed;
        fmt.Changed += _ => Sync();
        Sync();
        SetBody(K.Col(0,
            K.FormRow(L.T("dataio.format"), fmt),
            hasFilter ? K.FormRow(L.T("dataio.scope"), scope) : null,
            K.FormRow("", header),
            K.FormRow(L.T("dataio.nullText"), nullText),
            sqlRow,
            K.FormRow(L.T("dataio.maxRows"), K.Width(maxRows, 140)),
            K.FormRow(L.T("dataio.filename"), filename, L.T("dataio.exportHint")),
            bar));
        AddButton(L.T("common.cancel"), Cancel);
        Btn? go = null;
        go = AddButton(L.T("table.export"), () => Ui.Run(async () =>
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

/// <summary>导入 CSV / TSV / Excel 到表：选文件（核心上传到 import/preview）→ 列映射与选项 → import/run → 结果</summary>
internal sealed class ImportDialog : Dialog
{
    private bool imported;
    private bool busy;

    public static bool Open(ConnInfo c, string db, string table, string catalog)
    {
        var d = new ImportDialog(c, db, table, catalog);
        d.ShowModal();
        return d.imported;
    }

    protected override bool CanCancel() => !busy;

    private ImportDialog(ConnInfo c, string db, string table, string catalog) : base(L.T("dataio.importTitle", "name", table), 780, 620, resizable: true)
    {
        var file = "";
        JObj? preview = null;
        var sheet = "";
        var columns = new List<JObj>();
        var mapping = new Dictionary<string, int>();
        var header = K.Check(L.T("dataio.hasHeader"), true);
        var emptyAsNull = K.Check(L.T("dataio.emptyAsNull"), true);
        var nullMarker = new Field("", L.T("dataio.nullMarkerPh"));
        var policy = new Segmented(new[] { ("rollback", L.T("dataio.rollbackAll")), ("skip", L.T("dataio.skipBadRows")) }, "rollback");
        var bar = new ProgressBar { Visibility = Visibility.Collapsed };
        var body = new Border();
        var step = 1;
        Btn? go = null;

        List<JArr> Sample() => preview?.ArrOrEmpty("sample").Select(x => x as JArr ?? new JArr()).ToList() ?? new List<JArr>();
        int FileCols() => Sample().Select(r => r.Count).DefaultIfEmpty(0).Max();
        string FileColLabel(int i)
        {
            var s = Sample();
            return header.IsChecked == true && s.Count > 0 && i < s[0].Count && Json.AsString(s[0][i]).Length > 0 ? Json.AsString(s[0][i]) : L.T("dataio.colN", "n", i + 1);
        }
        static string Norm(string s) => new string(s.Trim().ToLowerInvariant().Where(ch => !char.IsWhiteSpace(ch) && ch is not ('_' or '-' or '.')).ToArray());
        void AutoMap()
        {
            mapping.Clear();
            var names = columns.Where(x => x.Str("generated").Length == 0).Select(x => x.Str("name")).ToList();
            var s = Sample();
            var n = FileCols();
            if (header.IsChecked != true)
            {
                for (var i = 0; i < names.Count; i++) mapping[names[i]] = i < n ? i : -1;
                return;
            }
            var head = s.Count > 0 ? s[0].Select(x => Json.AsString(x)).ToList() : new List<string>();
            var used = new HashSet<int>();
            foreach (var name in names) mapping[name] = -1;
            foreach (Func<string, string> key in new Func<string, string>[] { x => x.Trim().ToLowerInvariant(), Norm })
                foreach (var name in names)
                {
                    if (mapping[name] >= 0) continue;
                    var i = head.FindIndex(h => !used.Contains(head.IndexOf(h)) && key(h) == key(name));
                    if (i >= 0 && !used.Contains(i)) { mapping[name] = i; used.Add(i); }
                }
        }
        async Task Upload()
        {
            busy = true;
            ClearError();
            try
            {
                preview = await FileOps.Upload(c.Server.Id, $"/connections/{c.Id}/import/preview", file, sheet.Length > 0 ? Json.O("sheet", sheet) : null, "file", bar);
                if (sheet.Length == 0 && preview.Strs("sheets").Count > 0) sheet = preview.Strs("sheets")[0];
                AutoMap();
                step = 2;
            }
            catch (Exception e) { ShowError(e); }
            finally
            {
                busy = false;
                bar.Visibility = Visibility.Collapsed;
                Render();
            }
        }
        void Render()
        {
            go!.Visibility = step == 3 ? Visibility.Collapsed : Visibility.Visible;
            go.IsEnabled = step == 2 && preview != null && mapping.Values.Any(v => v >= 0);
            if (step == 1)
            {
                var pick = K.Button(L.T("dataio.chooseFile"), () =>
                {
                    var dlg = new OpenFileDialog { Filter = "CSV / TSV / Excel|*.csv;*.tsv;*.txt;*.xlsx|*.*|*.*" };
                    if (dlg.ShowDialog() != true) return;
                    file = dlg.FileName;
                    sheet = "";
                    Ui.Run(Upload);
                }, "upload", BtnKind.Primary);
                body.Child = K.Col(12, K.Row(6, K.Text(L.T("dataio.file"), 12, TK.Text2), K.Info(L.T("dataio.importFileTypes"))), K.Left(pick), bar);
                return;
            }
            if (step == 3) return;
            var sheets = preview!.Strs("sheets");
            var top = K.Row(10, K.Faint(IOPath.GetFileName(file)), K.Link(L.T("dataio.reupload"), () => { step = 1; preview = null; Render(); }),
                sheets.Count > 1 ? K.Combo(sheets.Select(s => (s, s)), sheet, v => { sheet = v; Ui.Run(Upload); }, 140) : null,
                header, K.Link(L.T("dataio.autoMap"), () => { AutoMap(); Render(); }));
            // 预览
            var s = Sample();
            var start = header.IsChecked == true ? 1 : 0;
            var pv = new Grid();
            var n = FileCols();
            for (var i = 0; i < n; i++) pv.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            var rows = s.Skip(start).Take(8).ToList();
            for (var r = 0; r <= rows.Count; r++) pv.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            for (var i = 0; i < n; i++)
            {
                var h = K.Text(FileColLabel(i), 11.5, TK.Text, FontWeights.SemiBold);
                h.Margin = new Thickness(6, 2, 10, 2);
                Grid.SetColumn(h, i);
                pv.Children.Add(h);
                for (var r = 0; r < rows.Count; r++)
                {
                    var t = K.Text(i < rows[r].Count ? GridModel.Plain(rows[r][i], "NULL", 60) : "", 11.5, TK.Text2);
                    t.Margin = new Thickness(6, 1, 10, 1);
                    Grid.SetColumn(t, i);
                    Grid.SetRow(t, r + 1);
                    pv.Children.Add(t);
                }
            }
            var pvBox = K.Box(K.Scroll(pv, true), TK.Input, 5, TK.Border, new Thickness(4));
            pvBox.MaxHeight = 170;
            // 映射
            var map = new StackPanel();
            var opts = new List<(string, string)> { ("-1", L.T("dataio.skipColumn")) };
            for (var i = 0; i < n; i++) opts.Add((i.ToString(), FileColLabel(i)));
            foreach (var col in columns)
            {
                var name = col.Str("name");
                var generated = col.Str("generated").Length > 0;
                var cb = K.Combo(opts, mapping.TryGetValue(name, out var v) ? v.ToString() : "-1", x => { mapping[name] = int.Parse(x); go!.IsEnabled = mapping.Values.Any(m => m >= 0); }, 200);
                cb.IsEnabled = !generated;
                var row = K.Row(8, K.Width(K.Text(name, 12, TK.Text, mono: true), 180), K.Width(K.Faint(col.Str("type"), 11), 120), cb, generated ? K.Badge(L.T("dataio.generated")) : null);
                row.Margin = new Thickness(0, 0, 0, 4);
                map.Children.Add(row);
            }
            var mapBox = K.Box(K.Scroll(map), null, 0, null, new Thickness(0));
            mapBox.MaxHeight = 220;
            body.Child = K.Col(10, top, K.Text(L.T("dataio.preview", "n", rows.Count), 12, TK.Text2), pvBox,
                K.Row(8, K.Text(L.T("dataio.mapping"), 12, TK.Text2), K.Faint(L.T("dataio.tableColumn") + " → " + L.T("dataio.fileColumn"), 11)), mapBox,
                K.Row(16, emptyAsNull, K.Row(6, K.Text(L.T("dataio.nullMarker"), 12, TK.Text2), K.Width(nullMarker, 120))),
                K.Row(8, K.Text(L.T("dataio.errorPolicy"), 12, TK.Text2), policy));
        }
        SetBody(body);
        AddButton(L.T("common.close"), Cancel);
        go = AddButton(L.T("dataio.doImport"), () => Ui.Run(async () =>
        {
            if (preview == null) return;
            if (!mapping.Values.Any(v => v >= 0))
            {
                ShowError(L.T("dataio.noMapping"));
                return;
            }
            busy = true;
            go!.IsEnabled = false;
            ClearError();
            try
            {
                var m = new JObj();
                foreach (var kv in mapping.Where(x => x.Value >= 0)) m[kv.Key] = kv.Value;
                var p = Json.O("import_id", preview.Str("import_id"), "db", db, "table", table, "sheet", sheet, "header", header.IsChecked == true, "mapping", m,
                    "empty_as_null", emptyAsNull.IsChecked == true, "null_text", nullMarker.Text, "skip_errors", policy.Value == "skip");
                if (catalog.Length > 0) p["catalog"] = catalog;
                var r = await Core.Post(c.Server.Id, $"/connections/{c.Id}/import/run", p);
                imported = true;
                step = 3;
                var failed = r.Num("failed");
                var col = K.Col(8,
                    K.Row(8, K.Icon("success", 18, TK.Success), K.Semi(failed > 0 ? L.T("dataio.importedWithFailed", "n", r.Num("inserted"), "f", failed) : L.T("dataio.imported", "n", r.Num("inserted")), 13)),
                    K.Faint(L.T("dataio.duration", "ms", r.Num("duration_ms"))));
                foreach (var e in r.ArrOrEmpty("errors").Objs().Take(50))
                    col.Children.Add(K.Text($"{L.T("dataio.errLine")} {e.Str("row", e.Str("line"))} · {e.Str("error")}", 12, TK.Danger, wrap: true));
                body.Child = K.Scroll(col);
                Render();
            }
            catch (Exception e)
            {
                ShowError(e);
                if (Errors.Code(e) == "import_expired")
                {
                    preview = null;
                    step = 1;
                    Render();
                }
            }
            finally
            {
                busy = false;
                if (step == 2) go!.IsEnabled = true;
            }
        }), BtnKind.Primary, "upload");
        Render();
        Loaded += (_, _) => Ui.Run(async () =>
        {
            try
            {
                var t = await Core.Get(c.Server.Id, $"/connections/{c.Id}/databases/{Uri.EscapeDataString(db)}/tables/{Uri.EscapeDataString(table)}", catalog.Length > 0 ? Json.O("catalog", catalog) : null);
                columns = t.ArrOrEmpty("columns").Objs().ToList();
            }
            catch (Exception e) { ShowError(e); }
        });
    }
}
