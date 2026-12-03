using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建索引（同网页版 CreateIndexDialog.vue，docs/drivers/elasticsearch.md §8.1）：名称、主分片与副本、映射（可从已有索引复制）、
/// 别名、其他设置 → POST /designer {db: "_", table: "", spec: {kind: "index", name, mappings, settings, aliases}} 先预览再执行。
/// </summary>
internal sealed class EsCreateIndexDialog
{
    private const string MappingSkeleton = "{\n  \"properties\": {\n  }\n}";
    private readonly ConnInfo conn;
    private readonly EsDialog d;
    private readonly Field name = new("", "logs-2026.12", mono: true);
    private readonly Field shards = new("1", "", mono: true);
    private readonly Field replicas = new("1", "", mono: true);
    private readonly SqlEditor mappings = EsKit.JsonEditor(MappingSkeleton);
    private readonly Field aliases = new("", "logs-read, logs-current", mono: true);
    private readonly SqlEditor settings = EsKit.JsonEditor("", "{\"index.refresh_interval\": \"30s\"}");
    private readonly ComboBox copyFrom;
    private bool ok, busy;

    /// <summary>known 不为 null 时不再去取已有索引的清单（自测用）</summary>
    public EsCreateIndexDialog(ConnInfo conn, IList<string>? known = null)
    {
        this.conn = conn;
        d = new EsDialog(L.T("es.create.title"), 640);
        copyFrom = K.Combo(new[] { ("", L.T("es.create.copyNone")) }, "", null, 200);
        copyFrom.MaxWidth = 260;
        if (known != null) FillKnown(known);
        copyFrom.SelectionChanged += (_, _) => Ui.Run(CopyMapping);
        name.Submitted += Submit;

        var counts = new Grid();
        counts.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        counts.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(12) });
        counts.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var a = EsKit.Labeled(L.T("es.create.shards"), shards);
        var b = EsKit.Labeled(L.T("es.create.replicas"), replicas);
        Grid.SetColumn(b, 2);
        counts.Children.Add(a);
        counts.Children.Add(b);

        d.SetBody(K.Col(12,
            EsKit.Labeled(L.T("es.create.name"), name, true),
            counts,
            EsKit.Labeled(L.T("es.create.mappings"), EsKit.Framed(mappings, 200), trailing: K.Row(8, K.Faint(L.T("es.create.copyFrom"), 12), copyFrom)),
            EsKit.Labeled(L.T("es.create.aliases"), aliases),
            EsKit.Labeled(L.T("es.create.settings"), EsKit.Framed(settings, 96))));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(L.T("explorer.actPreview"), Submit, BtnKind.Primary);
        d.CloseGuard = () => !busy && (!Dirty || EsDialog.ConfirmDiscard());
        d.Loaded += (_, _) =>
        {
            name.FocusInput();
            if (known == null) Ui.Run(LoadKnown);
        };
    }

    private bool Dirty => name.Text.Trim().Length > 0 || aliases.Text.Trim().Length > 0 || settings.Text.Trim().Length > 0
        || mappings.Text.Trim() != MappingSkeleton.Trim();

    /// <summary>新建索引；成功返回 true</summary>
    public static bool Open(ConnInfo conn) => new EsCreateIndexDialog(conn).Show();

    public bool Show()
    {
        d.ShowModal();
        return ok;
    }

    /// <summary>自测：不显示窗口，把对话框内容取下来</summary>
    public FrameworkElement DetachForPreview() => EsUi.DetachRoot(d);

    private void FillKnown(IEnumerable<string> list)
    {
        foreach (var k in list) copyFrom.Items.Add(new ComboBoxItem { Content = k, Tag = k });
    }

    private async Task LoadKnown()
    {
        try
        {
            var r = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/databases/_/completion");
            FillKnown(r.ObjOrEmpty("tables").Keys.OrderBy(k => k, StringComparer.Ordinal));
        }
        catch (Exception e) { Log.Info("取索引清单失败（不影响新建）：" + e.Message); }
    }

    private async Task CopyMapping()
    {
        var from = K.ComboValue(copyFrom);
        if (from.Length == 0) return;
        d.ClearError();
        try
        {
            var ci = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/databases/_/tables/{Uri.EscapeDataString(from)}");
            mappings.Text = Json.Pretty(ci.Obj("mapping") ?? Json.O("properties", new JObj()));
        }
        catch (Exception e) { d.ShowError(L.T("es.create.loadMapping", "err", Errors.Text(e))); }
    }

    private void Submit()
    {
        if (busy) return;
        d.ClearError();
        var n = name.Text.Trim();
        if (!EsForms.IndexNameOK(n))
        {
            d.ShowError(L.T("es.create.nameBad"));
            return;
        }
        if (!EsForms.TryParseObject(mappings.Text, true, out var m))
        {
            d.ShowError(L.T("es.create.jsonBad", "field", L.T("es.create.mappings")));
            return;
        }
        if (!EsForms.TryParseObject(settings.Text, true, out var extra))
        {
            d.ShowError(L.T("es.create.jsonBad", "field", L.T("es.create.settings")));
            return;
        }
        var s = extra?.Clone() ?? new JObj();
        if (int.TryParse(shards.Text.Trim(), out var sh) && sh > 0) s["index.number_of_shards"] = sh;
        if (int.TryParse(replicas.Text.Trim(), out var rp) && rp >= 0) s["index.number_of_replicas"] = rp;
        var spec = Json.O("kind", "index", "name", n, "mappings", m ?? new JObj(), "settings", s);
        var al = EsForms.SplitNames(aliases.Text);
        if (al.Count > 0)
        {
            var ao = new JObj();
            foreach (var x in al) ao[x] = new JObj();
            spec["aliases"] = ao;
        }
        busy = true;
        try
        {
            var r = EsPlan.Open(conn, L.T("es.create.title") + " · " + n, "/designer", Json.O("db", "_", "table", "", "spec", spec));
            if (EsPlan.Succeeded(r))
            {
                ok = true;
                d.Accept();
            }
        }
        finally { busy = false; }
    }
}

/// <summary>
/// 新建或编辑模板（同网页版 TemplateDialog.vue，§8.1）：类型（索引模板 / 组件模板）、名称、定义 JSON →
/// POST /designer {db: "_", table: ""（新建）或 "_index_template/&lt;名&gt;" 等, spec: {kind, name, template}} 先预览再执行。
/// </summary>
internal sealed class EsTemplateDialog
{
    private static readonly Dictionary<string, JObj> Skeletons = new(StringComparer.Ordinal)
    {
        ["index_template"] = Json.O("index_patterns", Json.A("logs-*"), "priority", 100,
            "template", Json.O("settings", Json.O("index.number_of_shards", 1), "mappings", Json.O("properties", new JObj()), "aliases", new JObj())),
        ["component_template"] = Json.O("template", Json.O("settings", new JObj(), "mappings", Json.O("properties", new JObj()))),
    };

    private readonly ConnInfo conn;
    private readonly EsDialog d;
    private readonly bool editing;
    private readonly string table;
    private readonly Field name;
    private readonly ComboBox kind;
    private readonly SqlEditor body;
    private string initial;
    private bool ok, busy;

    /// <summary>name 为空是新建；table 为编辑时的对象名（_index_template/&lt;名&gt; 等）</summary>
    public EsTemplateDialog(ConnInfo conn, string kindValue = "index_template", string templateName = "", string table = "", object? template = null)
    {
        this.conn = conn;
        this.table = table;
        editing = templateName.Length > 0;
        d = new EsDialog(L.T(editing ? "es.template.editTitle" : "es.template.newTitle"), 680);
        var kinds = new List<(string, string)> { ("index_template", L.T("es.template.index_template")), ("component_template", L.T("es.template.component_template")) };
        if (editing && kindValue == "legacy_template") kinds.Add(("legacy_template", L.T("es.template.legacy_template")));
        kind = K.Combo(kinds, kindValue, null, 180);
        kind.IsEnabled = !editing;
        name = new Field(templateName, "", mono: true);
        name.Box.IsEnabled = !editing;
        initial = Json.Pretty(template ?? (Skeletons.TryGetValue(kindValue, out var sk) ? sk : new JObj()));
        body = EsKit.JsonEditor(initial);
        body.SaveRequested += Submit;
        kind.SelectionChanged += (_, _) =>
        {
            if (editing) return;
            // 定义还没改过时换成新类型的骨架（改过的不动）
            var next = Json.Pretty(Skeletons.TryGetValue(K.ComboValue(kind), out var s) ? s : new JObj());
            if (body.Text.Trim() == initial.Trim()) body.Text = next;
            initial = next;
        };
        var top = new Grid();
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(200) });
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(12) });
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        top.Children.Add(EsKit.Labeled(L.T("es.template.kind"), kind));
        var nm = EsKit.Labeled(L.T("es.template.name"), name, true);
        Grid.SetColumn(nm, 2);
        top.Children.Add(nm);
        d.SetBody(K.Col(12, top, EsKit.Labeled(L.T("es.template.body"), EsKit.Framed(body, 360))));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(L.T("es.template.save"), Submit, BtnKind.Primary);
        d.CloseGuard = () => !busy && (body.Text.Trim() == initial.Trim() && (editing || name.Text.Trim().Length == 0) || EsDialog.ConfirmDiscard());
        d.Loaded += (_, _) =>
        {
            if (editing) body.FocusEditor();
            else name.FocusInput();
        };
    }

    /// <summary>新建索引模板；成功返回 true</summary>
    public static bool Open(ConnInfo conn) => new EsTemplateDialog(conn).Show();

    public bool Show()
    {
        d.ShowModal();
        return ok;
    }

    private void Submit()
    {
        if (busy) return;
        d.ClearError();
        var n = name.Text.Trim();
        if (n.Length == 0)
        {
            d.ShowError(L.T("es.template.nameBad"));
            return;
        }
        if (!EsForms.TryParseObject(body.Text, false, out var tpl) || tpl == null)
        {
            d.ShowError(L.T("es.template.bodyBad"));
            return;
        }
        busy = true;
        try
        {
            var title = L.T(editing ? "es.template.editTitle" : "es.template.newTitle") + " · " + n;
            var r = EsPlan.Open(conn, title, "/designer", Json.O("db", "_", "table", table, "spec", Json.O("kind", K.ComboValue(kind), "name", n, "template", tpl)));
            if (EsPlan.Succeeded(r))
            {
                ok = true;
                d.Accept();
            }
        }
        finally { busy = false; }
    }
}

/// <summary>
/// 整篇文档编辑器（同网页版 DocEditor.vue，docs/drivers/elasticsearch.md §6）：取整篇 _source → JSON 编辑 → 与原文按顶层字段比较，
/// 改动的字段放进 set（原值放进 old），删掉的字段为 {"$none": true} → POST /data/apply 先预览再提交。乐观并发由服务端做：
/// 先按 old 比较当前文档，再带读到的 if_seq_no / if_primary_term 写入，冲突报「已被别人修改」，这时用「读取最新版本」重新取。
/// 文档来源：控制台结果优先用行上下文的整篇文档（不用再请求），拿不到或值被截断时按 _id 实时读（POST /data/cell，列 _source）。
/// </summary>
internal sealed class EsDocEditor
{
    private readonly ConnInfo conn;
    private readonly string db, table, catalog;
    private readonly JObj key;
    private readonly bool editable;
    private readonly Func<Task<JObj?>>? fullDocument;
    private readonly EsDialog d;
    private readonly SqlEditor editor;
    private readonly Region content;
    private JObj? original;
    private string originalText = "";
    private string loadError = "";
    private bool loading = true, busy, saved;
    private List<string>? statements;
    private string previewedText = "";
    private SqlEditor? preview;
    private Btn? previewBtn, submitBtn;

    /// <summary>key 为 {_id, _index?, _routing?}；source 不为 null 时直接用它（自测）</summary>
    public EsDocEditor(ConnInfo conn, string db, string table, string catalog, JObj key, bool editable, Func<Task<JObj?>>? fullDocument = null, JObj? source = null)
    {
        this.conn = conn;
        this.db = db.Length > 0 ? db : "_";
        this.table = table;
        this.catalog = catalog;
        this.key = key;
        this.editable = editable;
        this.fullDocument = fullDocument;
        d = new EsDialog(L.T("es.doc.title", "id", key.Str("_id")), 760, 620, resizable: true);
        editor = EsKit.JsonEditor("", "", !editable);
        content = new Region(BuildContent);
        editor.SaveRequested += () => { if (editable && !busy) Ui.Run(Submit); };
        editor.TextChangedDebounced += () =>
        {
            // 预览之后文本又改了：之前预览的请求不再对应
            if (statements == null || editor.Text == previewedText) return;
            statements = null;
            content.Refresh();
        };

        var index = key.Str("_index").Length > 0 ? key.Str("_index") : table;
        var where = string.Join(" · ", new[] { index, key.Str("_routing").Length > 0 ? "routing=" + key.Str("_routing") : "" }.Where(x => x.Length > 0));
        var head = K.Row(6, K.Grow(K.Text(where, 12, TK.Text3, mono: true)),
            K.IconButton("refresh", L.T("win.es.doc.reload"), () => Ui.Run(() => Reload(true)), 14, 24));
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(K.Margin(head, 0, 0, 0, 8));
        Grid.SetRow(content, 1);
        root.Children.Add(content);
        d.SetBody(root);
        d.AddButton(L.T(editable ? "common.cancel" : "common.close"), d.Cancel);
        if (editable)
        {
            previewBtn = d.AddButton(L.T("es.doc.preview"), () => Ui.Run(Preview), BtnKind.Secondary, "code");
            submitBtn = d.AddButton(L.T("es.doc.submit"), () => Ui.Run(Submit), conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "check");
        }
        d.CloseGuard = () => !busy && (!Dirty || EsDialog.ConfirmDiscard());
        if (source != null) SetOriginal(source);
        else d.Loaded += (_, _) => Ui.Run(() => Reload(false));
        UpdateButtons();
    }

    private bool Dirty => editable && original != null && editor.Text != originalText;

    /// <summary>打开文档编辑器；保存成功返回 true</summary>
    public bool Show()
    {
        d.ShowModal();
        return saved;
    }

    /// <summary>自测：不显示窗口，把对话框内容取下来</summary>
    public FrameworkElement DetachForPreview() => EsUi.DetachRoot(d);

    private void UpdateButtons()
    {
        var can = editable && original != null && !busy;
        if (previewBtn != null) previewBtn.IsEnabled = can;
        if (submitBtn != null) submitBtn.IsEnabled = can;
    }

    private UIElement BuildContent()
    {
        if (loading) return K.Center(K.Spin(18));
        if (original == null) return K.Top(EsKit.ErrorBox(loadError.Length > 0 ? loadError : L.T("es.doc.notObject")));
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star), MinHeight = 120 });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        if (!editable) g.Children.Add(K.Margin(EsKit.Note("lock", L.T("es.doc.readOnly")), 0, 0, 0, 8));
        var framed = K.Box(editor, TK.Bg, 4, TK.BorderStrong);
        framed.ClipToBounds = true;
        Grid.SetRow(framed, 1);
        g.Children.Add(framed);
        if (statements is { Count: > 0 } st)
        {
            var text = string.Join("\n\n", st);
            if (preview == null) preview = EsKit.CodeView(text);
            else preview.Text = text;
            var box = EsKit.Framed(preview, 120);
            box.Margin = new Thickness(0, 8, 0, 0);
            Grid.SetRow(box, 2);
            g.Children.Add(box);
        }
        return g;
    }

    private void SetOriginal(JObj src)
    {
        original = src;
        originalText = Json.Pretty(src);
        editor.Editor.IsReadOnly = false;
        editor.Text = originalText;
        editor.Editor.IsReadOnly = !editable;
        loading = false;
        loadError = "";
        statements = null;
        content.Refresh();
        UpdateButtons();
    }

    private JObj Body(JObj extra)
    {
        var b = Json.O("db", db, "table", table);
        if (catalog.Length > 0) b["catalog"] = catalog;
        foreach (var kv in extra) b[kv.Key] = kv.Value;
        return b;
    }

    /// <summary>取文档：live 为 false 时先用行上下文的整篇文档（控制台结果），否则按 _id 实时读</summary>
    private async Task Reload(bool live)
    {
        if (busy) return;
        if (live && Dirty && !EsDialog.ConfirmDiscard()) return;
        d.ClearError();
        loading = true;
        content.Refresh();
        UpdateButtons();
        try
        {
            if (!live && fullDocument != null)
            {
                JObj? doc = null;
                try { doc = await fullDocument(); }
                catch (Exception e) { Log.Info("取整篇文档失败，改按 _id 读取：" + e.Message); }
                // 接口原样返回的 {document: …} 也认；_id 对不上（结果已经换了）时不用它
                if (doc is { Count: 1 } && doc.Obj("document") is { } inner) doc = inner;
                if (doc != null && doc.Str("_id") == key.Str("_id") && EsDocDiff.SourceOf(doc) is { } src)
                {
                    SetOriginal(src);
                    return;
                }
            }
            var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/cell", Body(Json.O("column", "_source", "key", key)));
            var v = r["value"];
            if (v is JObj o && o.Count == 1 && o.Obj("$json") is { } doc2) SetOriginal(doc2);
            else
            {
                original = null;
                loadError = v is JObj t && t.Has("$trunc") ? L.T("es.doc.tooLarge") : L.T("es.doc.notObject");
            }
        }
        catch (Exception e)
        {
            original = null;
            loadError = Errors.Text(e);
        }
        finally
        {
            loading = false;
            content.Refresh();
            UpdateButtons();
        }
    }

    /// <summary>解析编辑后的文本并算出修改；不合法或没有修改时给出错误并返回 null</summary>
    private (JObj Set, JObj Old)? Changes()
    {
        d.ClearError();
        if (!Json.TryParse(editor.Text, out var next))
        {
            d.ShowError(L.T("es.doc.invalid"));
            return null;
        }
        if (next is not JObj nextObj)
        {
            d.ShowError(L.T("es.doc.notObject"));
            return null;
        }
        var ch = EsDocDiff.Changes(original ?? new JObj(), nextObj);
        if (ch == null) d.ShowError(L.T("es.doc.noChange"));
        return ch;
    }

    private JObj Change((JObj Set, JObj Old) ch) => Json.O("op", "update", "key", key.Clone(), "set", ch.Set, "old", ch.Old);

    private async Task Preview()
    {
        if (busy || original == null || Changes() is not { } ch) return;
        busy = true;
        UpdateButtons();
        try
        {
            var text = editor.Text;
            var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/apply", Body(Json.O("changes", Json.A(Change(ch)), "dry_run", true)));
            statements = r.Strs("statements");
            previewedText = text;
            content.Refresh();
        }
        catch (Exception e) { d.ShowError(e); }
        finally
        {
            busy = false;
            UpdateButtons();
        }
    }

    private async Task Submit()
    {
        if (busy || original == null || Changes() is not { } ch) return;
        if (conn.IsProd && !Dialogs.Confirm(L.T("table.prodTitle"), L.T("table.prodHint", "n", 1, "name", conn.Name), L.T("table.submit"), true)) return;
        busy = true;
        UpdateButtons();
        try
        {
            var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/data/apply", Body(Json.O("changes", Json.A(Change(ch)))));
            if (r.Int("failed_at", -1) >= 0)
            {
                d.ShowError(r.Str("error").Length > 0 ? r.Str("error") : L.T("table.applyFailedNone", "n", 1, "err", ""));
                return;
            }
            saved = true;
            Toast.Success(L.T("es.doc.saved"));
            d.Accept();
        }
        catch (Exception e) { d.ShowError(e); }
        finally
        {
            busy = false;
            UpdateButtons();
        }
    }
}
