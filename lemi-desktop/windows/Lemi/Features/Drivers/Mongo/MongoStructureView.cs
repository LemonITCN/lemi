using System.Globalization;
using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MongoDB 集合的结构页（网页版 drivers/mongodb/StructurePage.vue，替换通用的只读结构页）：字段（抽样推断的类型分布）、索引、
/// 校验规则（级别与动作）、集合选项。改了以后先预览将执行的命令（POST /designer：服务端比对现状，只生成需要的 createIndex /
/// dropIndex / collMod；spec 只放改了的部分，docs/drivers/mongodb.md §8），确认后执行，要删除索引时另外确认一次。
/// 视图、GridFS 桶与只读连接只能查看。数据可以在构造时直接给（自测用），否则按 StructureContext 去取。
/// </summary>
internal sealed class MongoStructureView : Grid
{
    /// <summary>索引表的一行（编辑中的文字，与网页版 IndexRow 相同）</summary>
    private sealed class IndexRow
    {
        public string Name = "", Keys = "", Ttl = "", Partial = "", Options = "";
        public bool Unique, Sparse, Hidden, Existing;
        public bool IsId => Name == "_id_";
        public string Snapshot => string.Join("\u0001", Name, Keys, Unique, Sparse, Hidden, Ttl, Partial, Options);
    }

    /// <summary>提交前本地检查出的问题（文案已经是给用户看的）</summary>
    private sealed class MongoSpecError : Exception
    {
        public MongoSpecError(string message) : base(message) { }
    }

    /// <summary>对象树动作对应的分区（同网页版 SECTION_OF）</summary>
    private static readonly Dictionary<string, string> SectionOf = new(StringComparer.Ordinal) { ["settings"] = "options", ["stats"] = "fields", ["mapping"] = "fields" };
    private static readonly Regex DropIndexRe = new("\\.dropIndex\\((\"(?:[^\"\\\\]|\\\\.)*\")\\)\\s*$", RegexOptions.CultureInvariant);

    private readonly StructureContext ctx;
    private readonly ConnInfo conn;
    private readonly Region toolbar, subbar, notice, body;
    private readonly MongoCodeEditor validatorEditor, optionsEditor;
    private readonly List<IndexRow> rows = new();
    private JObj? info;
    private string section;
    private string error = "", formErr = "";
    private bool loading, busy, initing, dirty;
    private string level = "strict", action = "error";
    private string origIndexes = "", origValidator = "", origLevel = "strict", origAction = "error", origOptions = "";

    /// <param name="preloaded">已取到的 CollectionInfo（GET /databases/{db}/tables/{集合} 的返回）：自测用，不访问网络</param>
    public MongoStructureView(StructureContext ctx, JObj? preloaded = null)
    {
        this.ctx = ctx;
        conn = ctx.Conn;
        section = SectionOf.TryGetValue(ctx.Section, out var mapped) ? mapped : ctx.Section.Length > 0 ? ctx.Section : "fields";
        validatorEditor = new MongoCodeEditor("json", "", "{\"$jsonSchema\": {\"bsonType\": \"object\", \"required\": [\"name\"]}}");
        optionsEditor = new MongoCodeEditor("json", "", "{}");
        validatorEditor.Changed += UpdateDirty;
        optionsEditor.Changed += UpdateDirty;
        if (preloaded != null)
        {
            info = preloaded;
            InitEdit(preloaded);
        }
        else loading = true;

        SetResourceReference(BackgroundProperty, TK.Bg);
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        toolbar = new Region(BuildToolbar);
        subbar = new Region(BuildSubbar);
        notice = new Region(BuildNotice);
        body = new Region(BuildBody);
        Children.Add(toolbar);
        SetRow(subbar, 1);
        Children.Add(subbar);
        SetRow(notice, 2);
        Children.Add(notice);
        SetRow(body, 3);
        Children.Add(body);
        ctx.SectionRequested += GoToSection;
        if (preloaded == null) Ui.Run(() => Load(true));
    }

    /// <summary>标签已开着时又从对象树打开了某个分区（例如「索引」）：切过去</summary>
    private void GoToSection(string s)
    {
        section = SectionOf.TryGetValue(s, out var mapped) ? mapped : s.Length > 0 ? s : "fields";
        if (info != null && Sections().All(x => x.Value != section)) section = "fields";
        RefreshAll();
    }

    private string Kind => info?.Str("kind") ?? "";

    /// <summary>能不能改：可写连接上的普通集合与时序集合</summary>
    private bool CanEdit => info != null && conn.CanWrite && Kind is "collection" or "timeseries";

    // ================= 载入与编辑状态 =================

    private async Task Load(bool force)
    {
        if (dirty && !force && !Dialogs.Confirm(L.T("table.discardTitle"), L.T("mongodb.st.discardHint"), L.T("table.discard"), true)) return;
        loading = true;
        error = "";
        RefreshAll();
        try
        {
            var q = ctx.Catalog.Length > 0 ? Json.O("catalog", ctx.Catalog) : null;
            var r = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/databases/{Uri.EscapeDataString(ctx.Db)}/tables/{Uri.EscapeDataString(ctx.Table)}", q);
            info = r;
            InitEdit(r);
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally
        {
            loading = false;
            RefreshAll();
        }
    }

    /// <summary>按 CollectionInfo 回填编辑状态：索引原样回填（不改动时提交不产生任何命令），hidden 从 options 里拿出来</summary>
    private void InitEdit(JObj ci)
    {
        initing = true;
        try
        {
            rows.Clear();
            foreach (var ix in ci.ArrOrEmpty("indexes").Objs())
            {
                var opts = ix.Obj("options");
                var rest = new JObj();
                if (opts != null)
                    foreach (var kv in opts)
                        if (kv.Key != "hidden") rest[kv.Key] = kv.Value;
                rows.Add(new IndexRow
                {
                    Name = ix.Str("name"), Keys = Inline(ix["keys"]), Unique = ix.Bool("unique"), Sparse = ix.Bool("sparse"), Hidden = opts?.Bool("hidden") ?? false,
                    Ttl = ix["ttl"] is double ttl ? MongoJson.NumberText(ttl) : "", Partial = Inline(ix["partial"]), Options = rest.Count > 0 ? Inline(rest) : "", Existing = true,
                });
            }
            var st = ci.Obj("settings") ?? new JObj();
            validatorEditor.SetText(Pretty(ci["validator"]));
            level = st["validationLevel"] is string l ? l : "strict";
            action = st["validationAction"] is string a ? a : "error";
            var options = new JObj();
            foreach (var kv in st)
                if (kv.Key is not ("validationLevel" or "validationAction")) options[kv.Key] = kv.Value;
            optionsEditor.SetText(options.Count > 0 ? Pretty(options) : "");
            validatorEditor.ReadOnly = !CanEdit;
            optionsEditor.ReadOnly = !CanEdit;
            origIndexes = RowsSnapshot();
            origValidator = validatorEditor.Text;
            origLevel = level;
            origAction = action;
            origOptions = optionsEditor.Text;
        }
        finally { initing = false; }
        formErr = "";
        if (Sections().All(x => x.Value != section)) section = "fields";
        UpdateDirty();
    }

    private static string Inline(object? v) => v == null ? "" : MongoJson.FromValue(v).Inline();
    private static string Pretty(object? v) => v == null ? "" : MongoJson.FromValue(v).Print();

    private string RowsSnapshot() => string.Join("\u0002", rows.Select(r => r.Snapshot));

    private bool IndexesChanged => RowsSnapshot() != origIndexes;
    private bool ValidatorChanged => validatorEditor.Text.Trim() != origValidator.Trim();
    private bool LevelChanged => level != origLevel;
    private bool ActionChanged => action != origAction;
    private bool OptionsChanged => optionsEditor.Text.Trim() != origOptions.Trim();
    private bool Dirty => info != null && (IndexesChanged || ValidatorChanged || LevelChanged || ActionChanged || OptionsChanged);

    private void UpdateDirty()
    {
        if (initing) return;
        var d = Dirty;
        if (d != dirty)
        {
            dirty = d;
            toolbar?.Invalidate();
        }
        // 关闭标签前由宿主按 Dirty 确认（TabPage.ConfirmClose 的约定）
        if (ctx.Tab != null) ctx.Tab.Dirty = d;
    }

    private void Revert()
    {
        if (info == null) return;
        InitEdit(info);
        RefreshAll();
    }

    private void RefreshAll()
    {
        toolbar.Refresh();
        subbar.Refresh();
        notice.Refresh();
        body.Refresh();
    }

    // ================= 生成 spec =================

    /// <summary>JSON 对象（空为 null）；不合法时抛出带名称的错误</summary>
    private static JObj? ObjOf(string text, string what, bool required = false)
    {
        var s = text.Trim();
        if (s.Length == 0)
        {
            if (required) throw new MongoSpecError(L.T("mongodb.st.required", "what", what));
            return null;
        }
        MongoJson v;
        try { v = MongoJson.Parse(s); }
        catch (MongoJsonError) { throw new MongoSpecError(L.T("mongodb.st.badJSON", "what", what)); }
        if (!v.IsObject) throw new MongoSpecError(L.T("mongodb.st.badJSON", "what", what));
        return v.ToValue() as JObj;
    }

    /// <summary>只把改了的部分放进 spec（同网页版）；索引是期望的全部索引（不含 _id_），不在里面的现有索引会被删除</summary>
    private JObj Spec()
    {
        var o = new JObj();
        if (IndexesChanged)
        {
            var names = new HashSet<string>(StringComparer.Ordinal);
            var list = new JArr();
            var n = 0;
            foreach (var r in rows.Where(x => !x.IsId))
            {
                n++;
                var name = r.Name.Trim();
                var what = name.Length > 0 ? name : L.T("mongodb.st.indexN", "n", n);
                var keysWhat = L.T("mongodb.st.keysOf", "name", what);
                var keys = ObjOf(r.Keys, keysWhat, true);
                if (keys == null || keys.Count == 0) throw new MongoSpecError(L.T("mongodb.st.required", "what", keysWhat));
                if (name.Length > 0 && !names.Add(name)) throw new MongoSpecError(L.T("mongodb.st.dupName", "name", name));
                object? ttl = null;
                if (r.Ttl.Trim().Length > 0)
                {
                    if (!double.TryParse(r.Ttl.Trim(), NumberStyles.Float, CultureInfo.InvariantCulture, out var t) || t < 0 || Math.Floor(t) != t || t > 9e15)
                        throw new MongoSpecError(L.T("mongodb.st.badTTL", "name", what));
                    ttl = t;
                }
                list.Add(Json.O("name", name, "keys", keys, "unique", r.Unique, "sparse", r.Sparse, "hidden", r.Hidden, "ttl", ttl,
                    "partial", ObjOf(r.Partial, L.T("mongodb.st.partialOf", "name", what)), "options", ObjOf(r.Options, L.T("mongodb.st.optionsOf", "name", what))));
            }
            o["indexes"] = list;
        }
        if (ValidatorChanged) o["validator"] = ObjOf(validatorEditor.Text, L.T("structure.validator"));
        if (LevelChanged || ValidatorChanged) o["validation_level"] = level;
        if (ActionChanged || ValidatorChanged) o["validation_action"] = action;
        if (OptionsChanged) o["options"] = ObjOf(optionsEditor.Text, L.T("mongodb.st.options")) ?? new JObj();
        return o;
    }

    private JObj Payload(bool execute, JObj spec)
    {
        var p = Json.O("db", ctx.Db, "table", ctx.Table, "spec", spec, "execute", execute);
        if (ctx.Catalog.Length > 0) p["catalog"] = ctx.Catalog;
        return p;
    }

    // ================= 预览与执行 =================

    private async Task Preview()
    {
        if (busy || info == null || !dirty) return;
        formErr = "";
        JObj spec;
        try { spec = Spec(); }
        catch (MongoSpecError e)
        {
            formErr = e.Message;
            notice.Refresh();
            return;
        }
        busy = true;
        toolbar.Refresh();
        notice.Refresh();
        JObj r;
        try { r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/designer", Payload(false, spec)); }
        catch (Exception e)
        {
            formErr = Errors.Text(e);
            notice.Refresh();
            return;
        }
        finally
        {
            busy = false;
            toolbar.Refresh();
        }
        ShowPlan(spec, r.Strs("statements"), r.Strs("warnings"));
    }

    /// <summary>将执行的命令（含警告），确认后执行；要删除索引时另外确认，生产库再确认一次</summary>
    private void ShowPlan(JObj spec, List<string> statements, List<string> warnings)
    {
        var d = statements.Count > 0 ? new Dialog(L.T("table.previewCmd"), 760, 480, resizable: true) : new Dialog(L.T("table.previewCmd"), 460);
        var notes = new List<UIElement?>();
        foreach (var w in warnings) notes.Add(Note("warning", w, TK.Warning));
        if (statements.Count > 1) notes.Add(Note("warning", L.T("table.nonAtomic"), TK.Warning));
        if (statements.Count == 0)
        {
            d.SetBody(K.Col(8, notes.Concat(new UIElement?[] { Note("info", L.T("mongodb.st.noChanges"), TK.Text2) })));
            d.AddButton(L.T("common.close"), d.Cancel, BtnKind.Primary);
            d.ShowModal();
            return;
        }
        var text = string.Join("\n", statements);
        var code = MongoUi.Framed(new MongoCodeEditor("mongo", text, readOnly: true, lineNumbers: false), TK.Border);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        var top = K.Col(6, notes);
        top.Margin = new Thickness(0, 0, 0, notes.Count > 0 ? 8 : 0);
        g.Children.Add(top);
        SetRow(code, 1);
        g.Children.Add(code);
        d.SetBody(g);
        d.AddButton(L.T("common.copy"), () => Clipboard2.SetText(text), BtnKind.Ghost, "copy");
        d.AddButton(L.T("common.cancel"), d.Cancel);
        Btn? run = null;
        run = d.AddButton(L.T("designer.execute"), () => Ui.Run(async () =>
        {
            var drops = statements.Select(s => DropIndexRe.Match(s)).Where(m => m.Success).Select(m => MongoJson.Unquote(m.Groups[1].Value)).ToList();
            if (drops.Count > 0 && !Dialogs.Confirm(L.T("win.mongo.st.dropTitle", "n", drops.Count), L.T("win.mongo.st.dropHint", "names", string.Join(L.IsZh ? "、" : ", ", drops)), L.T("designer.execute"), true)) return;
            if (conn.IsProd && !Dialogs.Confirm(L.T("table.prodTitle"), L.T("mongodb.st.prodHint", "name", conn.Name), L.T("designer.execute"), true)) return;
            run!.IsEnabled = false;
            d.ClearError();
            try
            {
                var r = await Core.Post(conn.Server.Id, $"/connections/{conn.Id}/designer", Payload(true, spec));
                var failedAt = r.Int("failed_at", -1);
                if (failedAt >= 0)
                {
                    d.ShowError(L.T("explorer.actFailed", "n", failedAt + 1, "applied", r.Int("applied"), "err", r.Str("error")));
                    return;
                }
                Toast.Success(L.T("mongodb.st.applied", "n", r.Int("applied")));
                // 补全里的字段与索引缓存作废
                _ = Core.Call("lang.invalidate", Json.O("server", conn.Server.Id, "connection_id", conn.Id)).ContinueWith(_ => { }, TaskScheduler.Default);
                d.Accept();
                await Load(true);
            }
            catch (Exception e) { d.ShowError(e); }
            finally { run!.IsEnabled = true; }
        }), conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play");
        d.ShowModal();
    }

    private static FrameworkElement Note(string icon, string text, string fg) =>
        K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, fg), 0, 1, 0, 0)), K.Grow(K.Text(text, 12, fg, wrap: true)));

    private void OpenConsole()
    {
        if (MainWindow.Instance == null) return;
        MainWindow.OpenConsole(conn, ctx.Db, ctx.Catalog, "db.getCollection(" + MongoJson.Quote(ctx.Table) + ").getIndexes()");
    }

    // ================= 界面 =================

    private List<(string Value, string Label)> Sections()
    {
        var list = new List<(string, string)> { ("fields", L.T("structure.fields")) };
        if (info != null && Kind != "view") list.Add(("indexes", L.T("structure.indexes")));
        if (info != null && (Kind == "collection" || info["validator"] != null)) list.Add(("validator", L.T("structure.validator")));
        list.Add(("options", L.T("mongodb.st.options")));
        return list;
    }

    private UIElement BuildToolbar()
    {
        var items = new List<UIElement?>
        {
            K.Icon("columns", 15, TK.Text2), K.Semi(ctx.Table, 12.5), Kind.Length > 0 ? K.Badge(Kind) : null, K.Faint(ctx.Db, 12),
            dirty ? K.Badge(L.T("designer.unsaved"), TK.Warning, TK.WarningSoft) : null, loading || busy ? K.Spin(14) : null, K.Spacer(),
        };
        if (CanEdit && section != "fields")
        {
            var undo = K.IconButton("undo", L.T("designer.resetChanges"), Revert);
            undo.IsEnabled = dirty && !busy;
            items.Add(undo);
            items.Add(K.Button(L.T("table.previewCmd"), () => Ui.Run(Preview), "code", dirty ? BtnKind.Primary : BtnKind.Secondary, dirty && !busy));
            items.Add(K.Margin(K.VLine(), 4, 4, 4, 4));
        }
        items.Add(K.IconButton("table", L.T("explorer.openData"), () => DriverHosts.OpenData(conn, ctx.Catalog, ctx.Db, ctx.Table)));
        items.Add(K.IconButton("terminal", L.T("explorer.newConsole"), OpenConsole));
        var refresh = K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(() => Load(false)));
        refresh.IsEnabled = !loading && !busy;
        items.Add(refresh);
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 5, 8, 5);
        row.MinHeight = 26;
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private UIElement? BuildSubbar()
    {
        if (info == null) return null;
        var seg = new Segmented(Sections(), section);
        seg.Changed += s =>
        {
            section = s;
            ctx.Section = s;
            Workbench.Current?.Persist();
            toolbar.Invalidate();
            body.Refresh();
        };
        var items = new List<UIElement?> { seg, K.Spacer() };
        foreach (var (label, value) in Stats()) items.Add(K.Row(4, K.Faint(label, 11.5), K.Text(value, 12)));
        var row = K.Row(14, items);
        row.Margin = new Thickness(10, 6, 14, 6);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private List<(string, string)> Stats()
    {
        var s = info?.Obj("stats");
        var list = new List<(string, string)>();
        if (s == null) return list;
        list.Add((L.T("structure.count"), Count(s.Num("count"))));
        list.Add((L.T("structure.size"), Bytes(s.Num("size"))));
        if (s.Num("storage_size") > 0) list.Add((L.T("structure.storage"), Bytes(s.Num("storage_size"))));
        if (s.Num("index_size") > 0) list.Add((L.T("structure.indexSize"), Bytes(s.Num("index_size"))));
        return list;
    }

    private UIElement? BuildNotice()
    {
        if (formErr.Length == 0) return null;
        var box = K.Box(Note("error", formErr, TK.Danger), TK.DangerSoft, 6, null, new Thickness(10, 7, 10, 7));
        box.Margin = new Thickness(14, 10, 14, 0);
        return box;
    }

    private UIElement BuildBody()
    {
        if (error.Length > 0)
        {
            var box = K.Box(Note("error", error, TK.Danger), TK.DangerSoft, 6, null, new Thickness(12, 10, 12, 10));
            box.Margin = new Thickness(16);
            return K.Top(box);
        }
        if (info == null) return K.Center(K.Spin(18));
        return section switch
        {
            "indexes" => IndexesPane(),
            "validator" => ValidatorPane(),
            "options" => OptionsPane(),
            _ => FieldsPane(),
        };
    }

    // ---------- 字段 ----------

    private FrameworkElement FieldsPane()
    {
        var fields = info!.ArrOrEmpty("fields").Objs().ToList();
        var sampled = info.Int("sampled");
        var keyCols = new HashSet<string>(info.Strs("key"), StringComparer.Ordinal);
        var col = new StackPanel { Margin = new Thickness(14, 12, 14, 24) };
        var cap = K.Row(4, K.Muted(L.T("structure.fieldCount", "n", fields.Count), 12.5), sampled > 0 ? K.Info(L.T("structure.sampled", "n", sampled)) : null);
        cap.Margin = new Thickness(0, 0, 0, 8);
        col.Children.Add(cap);
        if (fields.Count == 0)
        {
            col.Children.Add(K.Faint(L.T("structure.noFields"), 12));
            return K.Scroll(col);
        }
        var rowsView = fields.Select(f =>
        {
            var name = f.Str("name");
            var isKey = keyCols.Contains(name);
            var types = f.ObjOrEmpty("types").Select(kv => (Type: kv.Key, Share: Json.AsNumber(kv.Value))).OrderByDescending(x => x.Share).ToList();
            var typeView = new WrapPanel();
            foreach (var (type, share) in types)
            {
                var t = K.Row(3, K.Text(type, 12, TK.Text, mono: true), types.Count > 1 ? K.Faint(Pct(share), 11.5) : null);
                t.Margin = new Thickness(0, 1, 10, 1);
                typeView.Children.Add(t);
            }
            var count = f.Num("count");
            var sample = f.Has("sample") ? MongoCells.Display(f["sample"]) : "";
            var nameView = K.Row(4, isKey ? K.Icon("key", 11, TK.Warning) : null,
                K.Text(name, 12, name.IndexOf('.') >= 0 ? TK.Text2 : TK.Text, isKey ? FontWeights.SemiBold : FontWeights.Normal, mono: true));
            return new FrameworkElement?[]
            {
                nameView, typeView, K.Text(sampled > 0 ? Pct(count / sampled) : Count(count), 12, TK.Text2),
                K.Tip(K.Text(sample, 12, TK.Text2, mono: true), sample.Length > 40 ? sample : null),
            };
        });
        col.Children.Add(Table(new[] { -1.2, -1.4, 72, -1.6 }, new[] { L.T("structure.field"), L.T("structure.types"), L.T("structure.present"), L.T("structure.sample") },
            rowsView, right: 2));
        return K.Scroll(col);
    }

    // ---------- 索引 ----------

    private FrameworkElement IndexesPane()
    {
        var canEdit = CanEdit;
        var col = new StackPanel { Margin = new Thickness(14, 12, 14, 24), MinWidth = 1000 };
        var widths = canEdit ? new[] { 170, -2.0, 54, 54, 54, 86, -1.4, -1.6, 36 } : new[] { 170, -2.0, 54, 54, 54, 86, -1.4, -1.6 };
        var heads = new List<string>
        {
            L.T("structure.indexName"), L.T("structure.keys"), L.T("mongodb.st.unique"), L.T("mongodb.st.sparse"), L.T("mongodb.st.hidden"),
            L.T("mongodb.st.ttl"), L.T("mongodb.st.partial"), L.T("mongodb.st.more"),
        };
        if (canEdit) heads.Add("");
        var views = rows.Select(r =>
        {
            var locked = !canEdit || r.IsId;
            var cells = new List<FrameworkElement?>
            {
                Cell(r.Name, v => { r.Name = v; UpdateDirty(); }, !canEdit || r.Existing, L.T("mongodb.st.autoName")),
                Cell(r.Keys, v => { r.Keys = v; UpdateDirty(); }, locked, "{\"age\": 1}"),
                Check(r.Unique, v => { r.Unique = v; UpdateDirty(); }, !locked),
                Check(r.Sparse, v => { r.Sparse = v; UpdateDirty(); }, !locked),
                Check(r.Hidden, v => { r.Hidden = v; UpdateDirty(); }, !locked),
                Cell(r.Ttl, v => { r.Ttl = v; UpdateDirty(); }, locked, ""),
                Cell(r.Partial, v => { r.Partial = v; UpdateDirty(); }, locked, "{\"status\": \"active\"}"),
                Cell(r.Options, v => { r.Options = v; UpdateDirty(); }, locked, "{\"collation\": {\"locale\": \"zh\"}}"),
            };
            if (canEdit)
                cells.Add(r.IsId ? null : K.IconButton("trash", L.T("common.delete"), () =>
                {
                    rows.Remove(r);
                    UpdateDirty();
                    body.Refresh();
                }, 13, 22, fg: TK.Danger));
            return cells.ToArray();
        }).ToList();
        col.Children.Add(Table(widths, heads.ToArray(), views, center: new[] { 2, 3, 4 }, highlight: i => !rows[i].Existing, cellPad: new Thickness(4, 3, 4, 3)));
        if (canEdit)
        {
            var add = K.ToolButton(L.T("mongodb.st.addIndex"), "plus", () =>
            {
                rows.Add(new IndexRow());
                UpdateDirty();
                body.Refresh();
            });
            add.HorizontalAlignment = HorizontalAlignment.Left;
            add.Margin = new Thickness(0, 8, 0, 0);
            col.Children.Add(add);
        }
        return K.Scroll(col, horizontal: true);
    }

    private static FrameworkElement Cell(string text, Action<string> changed, bool readOnly, string placeholder)
    {
        var f = new Field(text, readOnly ? "" : placeholder, mono: true);
        f.Box.Height = 24;
        f.Box.MinHeight = 0;
        if (readOnly)
        {
            f.Box.IsReadOnly = true;
            f.Box.BorderThickness = new Thickness(0);
            f.Box.Background = Brushes.Transparent;
            f.Box.SetResourceReference(TextBox.ForegroundProperty, TK.Text2);
            if (text.Length > 24) K.Tip(f, text);
        }
        f.Changed += changed;
        return f;
    }

    private static FrameworkElement Check(bool value, Action<bool> changed, bool enabled)
    {
        var c = K.Check("", value, changed);
        c.IsEnabled = enabled;
        c.HorizontalAlignment = HorizontalAlignment.Center;
        return c;
    }

    // ---------- 校验规则 ----------

    private FrameworkElement ValidatorPane()
    {
        var canEdit = CanEdit;
        var levels = new[]
        {
            ("strict", "strict · " + L.T("mongodb.st.levelOf.strict")), ("moderate", "moderate · " + L.T("mongodb.st.levelOf.moderate")),
            ("off", "off · " + L.T("mongodb.st.levelOf.off")),
        };
        var actions = new[]
        {
            ("error", "error · " + L.T("mongodb.st.actionOf.error")), ("warn", "warn · " + L.T("mongodb.st.actionOf.warn")),
            ("errorAndLog", "errorAndLog · " + L.T("mongodb.st.actionOf.errorAndLog")),
        };
        var levelBox = K.Combo(levels, level, v => { level = v; UpdateDirty(); }, 250);
        var actionBox = K.Combo(actions, action, v => { action = v; UpdateDirty(); }, 250);
        levelBox.IsEnabled = canEdit;
        actionBox.IsEnabled = canEdit;
        var head = K.Row(16, Labeled(L.T("mongodb.st.level"), levelBox), Labeled(L.T("mongodb.st.action"), actionBox));
        head.HorizontalAlignment = HorizontalAlignment.Left;
        head.Margin = new Thickness(0, 0, 0, 10);
        return EditorPane(head, MongoUi.Framed(validatorEditor));
    }

    private static FrameworkElement Labeled(string label, FrameworkElement control) => K.Col(4, K.Text(label, 11.5, TK.Text2), control);

    // ---------- 集合选项 ----------

    private FrameworkElement OptionsPane()
    {
        if (CanEdit)
        {
            var cap = K.Row(4, K.Muted(L.T("mongodb.st.options"), 12.5), K.Info(L.T("mongodb.st.optionsHint")));
            cap.Margin = new Thickness(0, 0, 0, 8);
            return EditorPane(cap, MongoUi.Framed(optionsEditor));
        }
        if (info?["settings"] is JObj st && st.Count > 0)
            return EditorPane(null, MongoUi.Framed(new MongoCodeEditor("json", MongoJson.FromValue(st).Print(), readOnly: true)));
        return K.Margin(K.Faint(L.T("mongodb.st.noOptions"), 12), 16, 14, 16, 0);
    }

    /// <summary>上面一行控件、下面的编辑器占满剩余高度</summary>
    private static FrameworkElement EditorPane(FrameworkElement? head, FrameworkElement editor)
    {
        var g = new Grid { Margin = new Thickness(14, 12, 14, 14) };
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star), MinHeight = 120 });
        if (head != null) g.Children.Add(head);
        SetRow(editor, 1);
        g.Children.Add(editor);
        return g;
    }

    // ---------- 表格 ----------

    /// <summary>
    /// 简单表格：widths 正数为固定宽度、负数为按比例分剩余宽度；表头浅底色，行间细线，外框圆角。
    /// right / center 为右对齐、居中的列，highlight 为要高亮的行（新增的索引）。
    /// </summary>
    private static FrameworkElement Table(double[] widths, string[] heads, IEnumerable<FrameworkElement?[]> rowCells, int right = -1, int[]? center = null,
        Func<int, bool>? highlight = null, Thickness? cellPad = null)
    {
        var pad = cellPad ?? new Thickness(8, 5, 8, 5);
        var stack = new StackPanel();
        var head = RowView(widths, heads.Select(h => (FrameworkElement?)K.Text(h, 11.5, TK.Text3, FontWeights.SemiBold)).ToArray(), right, center,
            new Thickness(Math.Max(8, pad.Left + 4), 6, Math.Max(8, pad.Right + 4), 6));
        head.SetResourceReference(Border.BackgroundProperty, TK.BgAlt);
        head.CornerRadius = new CornerRadius(5, 5, 0, 0);
        stack.Children.Add(head);
        var list = rowCells.ToList();
        for (var i = 0; i < list.Count; i++)
        {
            var r = RowView(widths, list[i], right, center, pad);
            if (i == list.Count - 1)
            {
                r.BorderThickness = new Thickness(0);
                r.CornerRadius = new CornerRadius(0, 0, 5, 5);
            }
            if (highlight?.Invoke(i) == true) r.SetResourceReference(Border.BackgroundProperty, TK.AccentSoft);
            stack.Children.Add(r);
        }
        return K.Box(stack, null, 6, TK.Border);
    }

    private static Border RowView(double[] widths, FrameworkElement?[] cells, int right, int[]? center, Thickness pad)
    {
        var g = new Grid();
        foreach (var w in widths)
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = w < 0 ? new GridLength(-w, GridUnitType.Star) : new GridLength(w), MinWidth = w < 0 ? 90 : 0 });
        for (var c = 0; c < cells.Length && c < widths.Length; c++)
        {
            var e = cells[c];
            if (e == null) continue;
            Region.Detach(e);
            if (c == right) e.HorizontalAlignment = HorizontalAlignment.Right;
            else if (center != null && Array.IndexOf(center, c) >= 0) e.HorizontalAlignment = HorizontalAlignment.Center;
            e.VerticalAlignment = VerticalAlignment.Center;
            var cell = new Border { Padding = pad, Child = e };
            SetColumn(cell, c);
            g.Children.Add(cell);
        }
        var row = new Border { Child = g, BorderThickness = new Thickness(0, 0, 0, 1), SnapsToDevicePixels = true };
        row.SetResourceReference(Border.BorderBrushProperty, TK.Border);
        return row;
    }

    // ---------- 数字 ----------

    private static string Count(double n) => Math.Round(n, MidpointRounding.AwayFromZero).ToString("N0", CultureInfo.InvariantCulture);

    private static string Pct(double x)
    {
        var v = x >= 0.995 || x == 0 ? Math.Round(x * 100, MidpointRounding.AwayFromZero) : Math.Round(x * 1000, MidpointRounding.AwayFromZero) / 10;
        return v.ToString(CultureInfo.InvariantCulture) + "%";
    }

    /// <summary>字节数（同网页版 formatBytes）</summary>
    public static string Bytes(double n)
    {
        string[] units = { "B", "KB", "MB", "GB", "TB" };
        var i = 0;
        var v = n;
        while (Math.Abs(v) >= 1024 && i < units.Length - 1)
        {
            v /= 1024;
            i++;
        }
        return (i == 0 ? v.ToString(CultureInfo.InvariantCulture) : v.ToString(v < 10 ? "0.0" : "0", CultureInfo.InvariantCulture)) + " " + units[i];
    }
}
