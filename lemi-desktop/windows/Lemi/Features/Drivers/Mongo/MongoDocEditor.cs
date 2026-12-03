using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MongoDB 整篇文档编辑器（网页版 drivers/mongodb/DocEditor.vue，docs/drivers/mongodb.md §7.3）。四种用法：
///   编辑：按 _id 经 POST /data/cell（column 为空）取库里当前的整篇（Lemi 文档 JSON = Extended JSON v2 relaxed，字段顺序、数字原文都不变），
///         保存提交 replace（args.old 为取回时的紧凑原文，服务端整篇比较做乐观并发，别人改过就报冲突）；
///   查看：只读；复制：取回后去掉 _id，按新增保存；新增：空文档。新增提交 insert 的 args.doc（JSON 原文，字段顺序保留）。
/// 取文档：有集合与 _id 时一律按 _id 取（同网页版）；结果里的那份（RowContext.FullDocument）可能带投影、已经过时，表格页由各列拼回时
/// 字段顺序也不一定与库里相同，整篇比较对不上就必然报冲突，所以只在查看、复制时兜底（聚合等不对应集合的结果、库里已经取不到）。
/// 编辑器只认标准 JSON（$oid、$date、$numberLong 等包装照常写），不合法时标出行列。
/// </summary>
internal sealed class MongoDocEditor : Dialog
{
    public enum Mode { Edit, View, Copy, Insert }

    private readonly ConnInfo conn;
    private readonly string db, table, catalog;
    private readonly Mode mode;
    /// <summary>定位文档的键 {_id: 单元格}；没有 _id 时为 null</summary>
    private readonly JObj? key;
    private readonly Func<Task<JObj?>>? fullDocument;
    private readonly MongoCodeEditor editor;
    private readonly MongoCodeEditor preview;
    private readonly Border previewBox, errorBox, loadingBox;
    private readonly TextBlock errorText;
    private readonly Btn? saveBtn, previewBtn;
    private readonly FrameworkElement formatBtn;
    private string initialText = "", oldText = "";
    private bool loading, loaded, saving, previewing, saved, discardConfirmed;

    private bool Inserting => mode is Mode.Insert or Mode.Copy;
    private bool Dirty => mode != Mode.View && !loading && editor.Text != initialText;
    private bool CanFetchById => key != null && table.Length > 0;

    /// <summary>打开编辑器；保存成功返回 true（调用方据此刷新结果或对象树）</summary>
    public static bool Open(ConnInfo conn, string db, string table, string catalog, Mode mode, JObj? key = null, Func<Task<JObj?>>? fullDocument = null)
    {
        var d = new MongoDocEditor(conn, db, table, catalog, mode, key, fullDocument);
        d.ShowModal();
        return d.saved;
    }

    /// <param name="preloaded">已取到的文档（Lemi 文档 JSON 的对象，或顶层按单元格编码的整篇）：自测用，不再访问网络</param>
    public MongoDocEditor(ConnInfo conn, string db, string table, string catalog, Mode mode, JObj? key = null, Func<Task<JObj?>>? fullDocument = null, JObj? preloaded = null)
        : base(TitleOf(mode, key), 780, 620, resizable: true)
    {
        this.conn = conn;
        this.db = db;
        this.table = table;
        this.catalog = catalog;
        this.mode = mode;
        this.key = key;
        this.fullDocument = fullDocument;
        MinWidth = 520;
        MinHeight = 360;

        editor = new MongoCodeEditor("json", "", readOnly: mode == Mode.View);
        editor.Changed += () =>
        {
            HidePreview();
            HideErr();
        };
        editor.SaveRequested += () => Ui.Run(Save);
        editor.FormatRequested += Format;
        preview = new MongoCodeEditor("mongo", "", readOnly: true, lineNumbers: false);
        previewBox = MongoUi.Framed(preview, TK.Border);
        previewBox.MaxHeight = 150;
        previewBox.Margin = new Thickness(0, 8, 0, 0);
        previewBox.Visibility = Visibility.Collapsed;
        errorText = K.Text("", 12, TK.Danger, wrap: true);
        errorBox = K.Box(K.Row(6, K.Top(K.Margin(K.Icon("error", 14, TK.Danger), 0, 1, 0, 0)), K.Grow(errorText)), TK.DangerSoft, 6, null, new Thickness(10, 7, 10, 7));
        errorBox.Margin = new Thickness(0, 8, 0, 0);
        errorBox.Visibility = Visibility.Collapsed;
        loadingBox = K.Box(K.Center(K.Row(8, K.Spin(16), K.Muted(L.T("common.loading")))), TK.Bg, 6);
        loadingBox.Visibility = Visibility.Collapsed;

        // 上方一行：集合与格式化、复制
        formatBtn = K.ToolButton(L.T("mongodb.doc.format"), "format", Format, L.T("mongodb.doc.format") + " (Ctrl+Shift+F)");
        formatBtn.Visibility = mode == Mode.View ? Visibility.Collapsed : Visibility.Visible;
        var head = K.Row(6, K.Icon("collection", 14, TK.Text3), K.Faint(db.Length > 0 && table.Length > 0 ? db + "." + table : table, 12),
            Inserting ? K.Badge(L.T("designer.newBadge"), TK.Accent, TK.AccentSoft) : null, K.Spacer(), formatBtn,
            K.IconButton("copy", L.T("common.copy"), () => { if (Clipboard2.SetText(editor.Text)) Toast.Success(L.T("common.copied")); }, 15));
        head.Margin = new Thickness(0, 0, 0, 6);

        var editorHost = new Grid();
        editorHost.Children.Add(MongoUi.Framed(editor));
        editorHost.Children.Add(loadingBox);
        loadingBox.Margin = new Thickness(1);

        var body = new Grid();
        body.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        body.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star), MinHeight = 120 });
        body.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        body.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        body.Children.Add(head);
        Grid.SetRow(editorHost, 1);
        body.Children.Add(editorHost);
        Grid.SetRow(previewBox, 2);
        body.Children.Add(previewBox);
        Grid.SetRow(errorBox, 3);
        body.Children.Add(errorBox);
        SetBody(body);

        if (mode == Mode.View) AddButton(L.T("common.close"), Cancel);
        else
        {
            AddButton(L.T("common.cancel"), Cancel);
            previewBtn = AddButton(L.T("table.previewCmd"), () => Ui.Run(Preview), BtnKind.Secondary, "code");
            saveBtn = AddButton(L.T("common.save"), () => Ui.Run(Save), conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "check");
        }

        if (mode == Mode.Insert)
        {
            Apply(null);
            Loaded += (_, _) => editor.Goto(2, 3);
        }
        else if (preloaded != null)
        {
            try
            {
                var doc = MongoJson.FromCells(preloaded["$json"] is JObj j ? j : preloaded);
                Apply(mode == Mode.Copy ? doc.Without("_id") : doc);
            }
            catch (Exception e) { ShowErr(Errors.Text(e)); }
        }
        else
        {
            loading = true;
            Loaded += (_, _) => Ui.Run(Load);
        }
        Sync();
        Closing += (_, e) =>
        {
            // Alt+F4 等不经过 Cancel 的关闭：保存中不让关，有改动先问
            if (saving && !saved)
            {
                e.Cancel = true;
                return;
            }
            if (saved || discardConfirmed || !Dirty) return;
            if (ConfirmDiscard()) discardConfirmed = true;
            else e.Cancel = true;
        };
    }

    private static string TitleOf(Mode mode, JObj? key)
    {
        var id = key == null ? "" : MongoCells.Display(key["_id"]);
        return mode switch
        {
            Mode.Edit => L.T("mongodb.doc.editTitle", "id", id),
            Mode.View => L.T("mongodb.doc.viewTitle", "id", id),
            _ => L.T("mongodb.doc.insertTitle"),
        };
    }

    // ================= 取文档 =================

    private async Task Load()
    {
        try
        {
            var doc = await Fetch();
            if (mode == Mode.Copy) doc = doc.Without("_id");
            Apply(doc);
        }
        catch (Exception e) { ShowErr(Errors.Text(e)); }
        finally
        {
            loading = false;
            Sync();
        }
        if (loaded) editor.FocusEditor();
    }

    private async Task<MongoJson> Fetch()
    {
        // 有集合与 _id 时按 _id 取库里当前的整篇：字段顺序、数字原文与库里一致（编辑的整篇比较必须以它为准）
        Exception? failed = null;
        if (CanFetchById)
        {
            try { return await FetchById(); }
            catch (Exception e) when (mode != Mode.Edit && fullDocument != null)
            {
                Log.Error("按 _id 取整篇文档失败，改用结果里的这一行：" + e.Message);
                failed = e;
            }
        }
        // 不对应集合或没有 _id 的结果（聚合等），以及查看、复制时库里已经取不到：用结果里的整篇（RowContext.FullDocument）
        if (mode != Mode.Edit && fullDocument != null && await fullDocument() is { } d) return MongoJson.FromCells(d);
        if (failed != null) throw failed;
        throw new InvalidOperationException(L.T("win.mongo.doc.unavailable"));
    }

    /// <summary>POST /data/cell（column 为空）：整篇文档的 Lemi 文档 JSON（$json）</summary>
    private async Task<MongoJson> FetchById()
    {
        var body = Base();
        body["column"] = "";
        body["key"] = key;
        var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/cell", body);
        var v = r["value"];
        if (v is JObj o && o.Has("$json")) v = o["$json"];
        if (v is not JObj doc) throw new InvalidOperationException(L.T("mongodb.doc.notObject"));
        return MongoJson.FromValue(doc);
    }

    /// <summary>显示取到的文档；null 为新增的空文档</summary>
    private void Apply(MongoJson? doc)
    {
        var text = doc == null ? "{\n  \n}" : doc.Print();
        oldText = doc == null ? "" : doc.Print("");
        initialText = text;
        editor.SetText(text);
        loaded = true;
    }

    private JObj Base()
    {
        var b = Json.O("db", db, "table", table);
        if (catalog.Length > 0) b["catalog"] = catalog;
        return b;
    }

    // ================= 校验、预览、保存 =================

    /// <summary>校验并生成变更；不合法时就地显示错误并定位，返回 null</summary>
    private JObj? Change()
    {
        HideErr();
        var text = editor.Text;
        try
        {
            if (!MongoJson.Parse(text).IsObject)
            {
                ShowErr(L.T("mongodb.doc.notObject"));
                return null;
            }
        }
        catch (MongoJsonError e)
        {
            ShowSyntax(e);
            return null;
        }
        if (Inserting) return Json.O("op", "insert", "args", Json.O("doc", text));
        return Json.O("op", "replace", "key", key, "args", Json.O("doc", text, "old", oldText));
    }

    private JObj ApplyBody(JObj change, bool dryRun)
    {
        var b = Base();
        b["changes"] = new JArr { change };
        if (dryRun) b["dry_run"] = true;
        return b;
    }

    private void Format()
    {
        if (mode == Mode.View || loading) return;
        try
        {
            editor.ReplaceAll(MongoJson.Parse(editor.Text).Print());
            HideErr();
        }
        catch (MongoJsonError e) { ShowSyntax(e); }
    }

    private async Task Preview()
    {
        if (!CanSubmit || previewing) return;
        var ch = Change();
        if (ch == null) return;
        previewing = true;
        Sync();
        try
        {
            var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/apply", ApplyBody(ch, true));
            preview.SetText(string.Join("\n", r.Strs("statements")));
            previewBox.Visibility = Visibility.Visible;
            if (r.Int("failed_at", -1) >= 0) ShowErr(r.Str("error"));
        }
        catch (Exception e) { ShowErr(Errors.Text(e)); }
        finally
        {
            previewing = false;
            Sync();
        }
    }

    private async Task Save()
    {
        if (!CanSubmit || saving) return;
        var ch = Change();
        if (ch == null) return;
        if (conn.IsProd && !Dialogs.Confirm(L.T("table.prodTitle"), L.T("table.prodHint", "n", 1, "name", conn.Name), L.T("table.submit"), true)) return;
        saving = true;
        Sync();
        try
        {
            var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/apply", ApplyBody(ch, false));
            if (r.Int("failed_at", -1) >= 0)
            {
                ShowErr(r.Str("error"));
                return;
            }
            saved = true;
            Toast.Success(L.T("common.saved"));
            Accept();
        }
        catch (Exception e) { ShowErr(Errors.Text(e)); }
        finally
        {
            saving = false;
            if (!saved) Sync();
        }
    }

    /// <summary>能提交：不是查看、已经取到文档（编辑时没取到旧文档就不能做整篇比较，不允许保存）</summary>
    private bool CanSubmit => mode != Mode.View && !loading && loaded;

    // ================= 界面状态 =================

    private void Sync()
    {
        loadingBox.Visibility = loading ? Visibility.Visible : Visibility.Collapsed;
        formatBtn.IsEnabled = !loading && loaded;
        if (previewBtn != null) previewBtn.IsEnabled = CanSubmit && !previewing && !saving;
        if (saveBtn != null) saveBtn.IsEnabled = CanSubmit && !saving;
    }

    private void ShowSyntax(MongoJsonError e)
    {
        ShowErr(L.T("mongodb.doc.syntax", "line", e.Line, "col", e.Col, "msg", e.Message));
        editor.MarkError(e.Pos);
    }

    private void ShowErr(string? message)
    {
        errorText.Text = message ?? "";
        errorBox.Visibility = string.IsNullOrEmpty(message) ? Visibility.Collapsed : Visibility.Visible;
    }

    private void HideErr() => ShowErr(null);

    private void HidePreview() => previewBox.Visibility = Visibility.Collapsed;

    // ================= 关闭 =================

    protected override bool CanCancel()
    {
        if (saving) return false;
        if (saved || discardConfirmed || !Dirty) return true;
        if (!ConfirmDiscard()) return false;
        discardConfirmed = true;
        return true;
    }

    private static bool ConfirmDiscard() => Dialogs.Confirm(L.T("designer.discardTitle"), L.T("win.mongo.doc.discardHint"), L.T("designer.discard"), true);
}
