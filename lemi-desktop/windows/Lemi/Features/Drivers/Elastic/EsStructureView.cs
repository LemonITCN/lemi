using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// Elasticsearch 连接的结构标签（替换通用结构页；同网页版 IndexStructure.vue，docs/drivers/elasticsearch.md §7、§8、§12）：
///   索引：概览、映射（字段树，追加字段）、设置（动态设置可以直接改）、别名（添加、去掉）；
///   别名：指向的索引与合并的映射；数据流：后备索引、模板、时间字段与映射；模板：定义（可编辑）。
/// 修改一律走 POST /designer 或 /actions 先预览再执行（EsPlan）；有没执行的修改时标签标为未保存，刷新前确认。
/// 构造时传入已经取到的结构（GET /databases/{db}/tables/{name} 的 CollectionInfo）则不再请求（自测）。
/// </summary>
internal sealed class EsStructureView : Grid
{
    private static readonly Dictionary<string, string> SectionOf = new(StringComparer.Ordinal)
    {
        ["fields"] = "overview", ["stats"] = "overview", ["indexes"] = "overview", ["mapping"] = "mapping", ["settings"] = "settings",
    };

    private readonly StructureContext ctx;
    private readonly ConnInfo conn;
    private readonly string db, name, catalog;
    private readonly (string Kind, string Name)? tpl;
    private readonly bool offline;
    private JObj? info;
    private bool loading;
    private string error = "";
    private string section;
    private readonly Region toolbar, subbar, body;

    // 映射
    private string mapView = "tree";
    private readonly HashSet<string> collapsed = new(StringComparer.Ordinal);
    private List<EsForms.MappingNode> tree = new();
    private bool adding, addRaw;
    private List<EsForms.FieldRow> fieldRows = new() { new EsForms.FieldRow() };
    private const string RawSkeleton = "{\n  \"properties\": {\n  }\n}";
    private readonly SqlEditor rawFields = EsKit.JsonEditor(RawSkeleton);
    private string addErr = "";
    private readonly EsTable mappingTable;
    private SqlEditor? mappingJson;

    // 设置
    private Dictionary<string, string> flat = new(StringComparer.Ordinal);
    private readonly Dictionary<string, string> edits = new(StringComparer.Ordinal);
    private readonly Field setFilter = new("", "", fontSize: 12);
    private readonly EsTable settingsTable;
    private readonly Region settingsCap;
    private ComboBox? newKeyBox;
    private readonly Field newVal = new("", "", mono: true);
    private string newKey = "";

    // 别名
    private readonly EsTable aliasTable, aliasIndexTable;

    // 模板
    private readonly SqlEditor tplEditor = EsKit.JsonEditor("");
    private string tplOriginal = "";
    private string tplErr = "";

    public EsStructureView(StructureContext ctx, JObj? preloaded = null)
    {
        this.ctx = ctx;
        conn = ctx.Conn;
        db = ctx.Db.Length > 0 ? ctx.Db : "_";
        name = ctx.Table;
        catalog = ctx.Catalog;
        tpl = EsForms.TemplateRef(name);
        offline = preloaded != null;
        section = tpl != null ? "definition" : SectionOf.TryGetValue(ctx.Section, out var s) ? s : ctx.Section.Length > 0 ? ctx.Section : "overview";
        SetResourceReference(BackgroundProperty, TK.Bg);

        mappingTable = new EsTable(new[] { (L.T("structure.field"), -2.0), (L.T("es.st.type"), 150.0), (L.T("es.st.params"), -3.0) }, 28, L.T("es.st.noMapping"));
        settingsTable = new EsTable(new[] { (L.T("es.st.settingKey"), -1.2), (L.T("es.st.settingValue"), -1.5), ("", 120.0) }, 30, L.T("es.st.noSettings"));
        aliasTable = new EsTable(new[] { (L.T("es.st.aliasName"), -1.0), (L.T("es.st.writeIndex"), 90.0), (L.T("es.st.filter"), -2.0), ("", 40.0) }, 30, L.T("es.st.noAliases"));
        aliasIndexTable = new EsTable(new[] { (L.T("es.st.kind.index"), -1.2), (L.T("es.st.writeIndex"), 90.0), (L.T("es.st.routing"), 140.0), (L.T("es.st.filter"), -2.0) }, 30);
        settingsCap = new Region(BuildSettingsCap);
        setFilter.Placeholder = L.T("es.st.filterSettings");
        setFilter.Changed += _ => RenderSettingsRows();
        newVal.Placeholder = L.T("es.st.settingValue");
        newVal.Submitted += AddSetting;
        rawFields.TextChangedDebounced += UpdateDirty;
        tplEditor.TextChangedDebounced += UpdateDirty;
        tplEditor.SaveRequested += () => { if (CanWrite) SaveTemplate(); };

        toolbar = new Region(BuildToolbar);
        subbar = new Region(BuildSubbar);
        body = new Region(BuildBody);
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        Children.Add(toolbar);
        SetRow(subbar, 1);
        Children.Add(subbar);
        SetRow(body, 2);
        Children.Add(body);
        // 映射的类型列用语法色：换主题时重画
        Theme.Changed.Watch(this, () =>
        {
            if (section == "mapping" && mapView == "tree") RenderMappingRows(true);
        });
        ctx.SectionRequested += GoToSection;

        if (preloaded != null) Apply(preloaded);
        else Ui.Run(Load);
    }

    /// <summary>标签已开着时又从对象树打开了某个分区（例如「映射」「设置」）：切过去（模板只有定义一页）</summary>
    private void GoToSection(string s)
    {
        if (tpl != null) return;
        section = SectionOf.TryGetValue(s, out var mapped) ? mapped : s.Length > 0 ? s : "overview";
        if (info != null)
        {
            var list = Sections();
            if (!list.Any(x => x.Value == section)) section = list[0].Value;
        }
        toolbar.Refresh();
        subbar.Refresh();
        body.Refresh();
    }

    // ================= 自测 =================

    /// <summary>自测：打开「追加字段」并填上几行</summary>
    internal void SelfTestAddFields(params (string Path, string Type, string Params)[] rows)
    {
        adding = true;
        fieldRows = rows.Select(r => new EsForms.FieldRow { Path = r.Path, Type = r.Type, Params = r.Params }).ToList();
        body.Refresh();
        UpdateDirty();
    }

    /// <summary>自测：改一项设置（显示改过的样子）</summary>
    internal void SelfTestEditSetting(string key, string value)
    {
        edits[key] = value;
        AfterEdit();
        RenderSettingsRows();
    }

    // ================= 状态 =================

    private bool CanWrite => conn.CanWrite && (conn.DriverInfo?.Has("ddl") ?? true);
    private JObj Extra => info?.ObjOrEmpty("extra") ?? new JObj();
    private string Kind => info?.Str("kind") is { Length: > 0 } k ? k : tpl != null ? "template" : "index";
    private string Title => tpl?.Name ?? name;
    private bool CanAddFields => CanWrite && Kind is "index" or "alias" or "datastream";
    private bool CanEditSettings => CanWrite && Kind == "index";
    private List<string> DynamicList => Extra.Strs("dynamic_settings");
    private string TplKind => Extra.Str("template_kind") is { Length: > 0 } k ? k : tpl?.Kind ?? "index_template";

    private bool AddDirty => adding && (addRaw ? rawFields.Text.Trim() != RawSkeleton.Trim() : fieldRows.Any(r => r.Path.Trim().Length > 0 || r.Params.Trim().Length > 0));
    private bool TplDirty => Kind == "template" && info != null && tplEditor.Text != tplOriginal;
    private bool Dirty => edits.Count > 0 || AddDirty || TplDirty;

    private void UpdateDirty()
    {
        if (ctx.Tab != null) ctx.Tab.Dirty = Dirty;
    }

    private List<(string Value, string Label)> Sections()
    {
        (string, string) O(string v) => (v, L.T("es.st." + v));
        return Kind switch
        {
            "template" => new() { O("definition") },
            "alias" => new() { O("overview"), O("mapping") },
            "datastream" => new() { O("overview"), O("mapping"), O("settings") },
            "index" => new() { O("overview"), O("mapping"), O("settings"), O("aliases") },
            _ => new() { O("mapping"), O("settings") },
        };
    }

    // ================= 载入 =================

    private async Task Load()
    {
        loading = true;
        error = "";
        toolbar.Refresh();
        if (info == null) body.Refresh();
        try
        {
            var q = catalog.Length > 0 ? Json.O("catalog", catalog) : null;
            var r = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/databases/{Uri.EscapeDataString(db)}/tables/{Uri.EscapeDataString(name)}", q);
            Apply(r);
        }
        catch (CoreError e) when (e.Status == 404 || e.Code == "not_found")
        {
            info = null;
            error = L.T("es.st.notFound");
        }
        catch (Exception e)
        {
            info = null;
            error = Errors.Text(e);
        }
        finally
        {
            loading = false;
            toolbar.Refresh();
            subbar.Refresh();
            body.Refresh();
        }
    }

    /// <summary>套用取到的结构（重置修改状态由调用方决定）</summary>
    private void Apply(JObj r)
    {
        info = r;
        error = "";
        tree = EsForms.MappingTree(r["mapping"]);
        flat = EsForms.FlattenSettings(r.Obj("settings") ?? new JObj());
        tplOriginal = Extra.Has("template") ? Json.Pretty(Extra["template"]) : "";
        tplEditor.Editor.IsReadOnly = false;
        tplEditor.Text = tplOriginal;
        tplEditor.Editor.IsReadOnly = !CanWrite;
        tplErr = "";
        if (mappingJson != null) mappingJson.Text = Json.Pretty(r.Obj("mapping") ?? new JObj());
        var list = Sections();
        if (!list.Any(x => x.Value == section)) section = list[0].Value;
        toolbar.Refresh();
        subbar.Refresh();
        body.Refresh();
        UpdateDirty();
    }

    /// <summary>刷新：有没执行的修改时先确认，确认后丢掉修改</summary>
    private void Reload()
    {
        if (offline) return;
        if (Dirty && !EsDialog.ConfirmDiscard()) return;
        DiscardEdits();
        Ui.Run(Load);
    }

    private void DiscardEdits()
    {
        edits.Clear();
        adding = false;
        addErr = "";
        tplErr = "";
        tplEditor.Editor.IsReadOnly = false;
        tplEditor.Text = tplOriginal;
        tplEditor.Editor.IsReadOnly = !CanWrite;
        UpdateDirty();
    }

    /// <summary>ES 的四个分组文件夹（/nav 的 path 为 ["_", 分组]）</summary>
    private static readonly string[] TreeGroups = { "indexes", "aliases", "datastreams", "templates" };

    /// <summary>改了别名等之后刷新对象树里这个连接已经加载的 ES 分组（索引、别名、数据流、模板；同网页版 refreshTree）</summary>
    private void RefreshTree()
    {
        if (!offline) MainWindow.Instance?.Explorer.ReloadNavLevels(conn.Server.Id, conn.Id, TreeGroups.Select(g => (IReadOnlyList<string>)new[] { "_", g }));
    }

    private JObj? Plan(string label, JObj spec)
    {
        var b = Json.O("db", db, "table", name, "spec", spec);
        if (catalog.Length > 0) b["catalog"] = catalog;
        return EsPlan.Open(conn, label, "/designer", b);
    }

    private void OpenObject(string n)
    {
        if (!offline) DriverHosts.OpenStructure(conn, catalog, db, n);
    }

    // ================= 工具栏 =================

    private UIElement BuildToolbar()
    {
        var kind = Kind;
        var icon = kind switch { "template" => "template", "alias" => "link", "datastream" => "datastream", _ => "index" };
        var kindLabel = L.Has("es.st.kind." + kind) ? L.T("es.st.kind." + kind) : kind;
        var items = new List<UIElement?>
        {
            K.Icon(icon, 15, TK.Text2), K.Semi(Title, 12.5), K.Badge(kindLabel), EsKit.Health(Extra.Str("health")),
            loading ? K.Spin(14) : null, K.Spacer(),
        };
        var menu = ActionMenu();
        if (menu.Count > 0)
        {
            Btn? more = null;
            more = K.IconButton("more", L.T("es.menu.more"), () => K.ShowMenuBelow(more!, ActionMenu()));
            items.Add(more);
        }
        if (kind != "template")
        {
            items.Add(K.IconButton("table", L.T("explorer.openData"), () => { if (!offline) DriverHosts.OpenData(conn, catalog, db, name); }));
            items.Add(K.IconButton("terminal", L.T("explorer.newConsole"), () => { if (!offline) MainWindow.OpenConsole(conn, db, catalog); }));
        }
        var refresh = K.IconButton("refresh", L.T("common.refresh"), Reload);
        refresh.IsEnabled = !loading;
        items.Add(refresh);
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 5, 8, 5);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    /// <summary>索引操作菜单（与对象树上索引节点的驱动菜单相同）</summary>
    private List<MenuSpec?> ActionMenu()
    {
        if (info == null || Kind == "template") return new List<MenuSpec?>();
        var x = Extra;
        var badge = x.Str("status") is "close" or "closed" ? "closed"
            : Kind == "alias" && x.ArrOrEmpty("indices").Objs().Any(i => i.Bool("is_write_index")) ? "w" : "";
        var node = Json.O("key", name, "path", Json.A("_", name), "kind", Kind, "name", name, "badge", badge, "ref", Json.O("db", db, "table", name));
        var nc = new NodeContext
        {
            Conn = conn, Node = node, CanWrite = CanWrite, CanManage = conn.CanManage,
            Refresh = () =>
            {
                if (offline) return;
                Ui.Run(Load);
                RefreshTree();
            },
        };
        return EsUi.NodeMenu(nc).ToList();
    }

    private UIElement? BuildSubbar()
    {
        if (info == null) return null;
        var seg = new Segmented(Sections(), section);
        seg.Changed += v =>
        {
            section = v;
            ctx.Section = v;
            Workbench.Current?.Persist();
            body.Refresh();
        };
        var items = new List<UIElement?> { seg, K.Spacer() };
        foreach (var a in info.Strs("aliases").Take(8)) items.Add(K.Badge(a, TK.Accent, TK.AccentSoft));
        var row = K.Row(6, items);
        row.Margin = new Thickness(12, 6, 12, 6);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    // ================= 内容 =================

    private UIElement BuildBody()
    {
        if (error.Length > 0) return K.Margin(K.Top(EsKit.ErrorBox(error)), 16);
        if (info == null) return K.Center(K.Spin(18));
        return section switch
        {
            "mapping" => MappingPane(),
            "settings" => SettingsPane(),
            "aliases" => AliasesPane(),
            "definition" => DefinitionPane(),
            _ => OverviewPane(),
        };
    }

    /// <summary>分区的布局：标题行 + 若干固定高度的块 + 撑满的主体</summary>
    private static Grid Pane(UIElement? cap, IEnumerable<UIElement?> fixedParts, UIElement? main, UIElement? foot = null)
    {
        var g = new Grid { Margin = new Thickness(16, 10, 16, 12) };
        var row = 0;
        void Add(UIElement? e, bool star, double gap)
        {
            if (e == null) return;
            g.RowDefinitions.Add(new RowDefinition { Height = star ? new GridLength(1, GridUnitType.Star) : GridLength.Auto });
            Region.Detach(e);
            if (e is FrameworkElement fe && row > 0) fe.Margin = new Thickness(fe.Margin.Left, gap, fe.Margin.Right, fe.Margin.Bottom);
            SetRow(e, row++);
            g.Children.Add(e);
        }
        Add(cap, false, 0);
        foreach (var p in fixedParts) Add(p, false, 10);
        Add(main, true, 10);
        Add(foot, false, 8);
        return g;
    }

    private static Border Card(UIElement content)
    {
        if (content is EsTable t) t.HeaderRadius = 5;
        return K.Box(content, TK.Bg, 6, TK.Border);
    }

    // ---------- 概览 ----------

    private UIElement OverviewPane()
    {
        var i = info!;
        var x = Extra;
        var facts = new List<(string, string)>();
        void Add(string k, object? v)
        {
            if (v == null || v is string { Length: 0 }) return;
            facts.Add((L.T("es.st." + k), v switch { string s => s, double d => EsForms.Int(d), _ => EsForms.Compact(v, 200) }));
        }
        Add("status", x["status"]);
        if (i.Obj("stats") is { } st)
        {
            Add("docs", EsForms.Int(st["count"]));
            Add("size", EsForms.Bytes(st["size"]));
            if (st.Num("storage_size") > 0) Add("storage", EsForms.Bytes(st["storage_size"]));
        }
        Add("shards", x["primaries"]);
        Add("replicas", x["replicas"]);
        Add("template", x["template"]);
        Add("timestampField", x["timestamp_field"]);
        Add("generation", x["generation"]);
        Add("uuid", x["uuid"]);
        if (x.Has("creation_date")) Add("created", EsForms.Date(x["creation_date"]));

        var wrap = new WrapPanel();
        foreach (var (k, v) in facts)
        {
            var g = new Grid { Width = 250, Height = 30, Margin = new Thickness(0, 0, 18, 0) };
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            g.Children.Add(K.Faint(k, 12));
            var val = K.Text(v, 12, TK.Text, mono: true);
            val.HorizontalAlignment = HorizontalAlignment.Right;
            val.Margin = new Thickness(12, 0, 0, 0);
            K.Tip(val, v);
            SetColumn(val, 1);
            g.Children.Add(val);
            wrap.Children.Add(K.Box(g, null, 0, TK.Border, null, new Thickness(0, 0, 0, 1)));
        }
        var col = new List<UIElement?> { wrap };
        if (Kind == "alias")
        {
            var idx = x.ArrOrEmpty("indices").Select(v => v is string s ? Json.O("index", s) : v as JObj).Where(v => v != null).Cast<JObj>().ToList();
            aliasIndexTable.SetRows(idx.Select(a => new EsTable.Row
            {
                Cells = () => new UIElement?[]
                {
                    EsKit.LinkText(a.Str("index"), () => OpenObject(a.Str("index"))),
                    a.Bool("is_write_index") ? K.Text(L.T("common.yes"), 12) : null,
                    K.Text(a.Str("routing").Length > 0 ? a.Str("routing") : a.Str("index_routing"), 12, TK.Text2, mono: true),
                    a["filter"] != null ? K.Tip(K.Text(EsForms.Compact(a["filter"], 200), 12, TK.Text2, mono: true), Json.Stringify(a["filter"])) : null,
                },
                Menu = () => new MenuSpec?[] { new(L.T("explorer.copyName"), () => EsKit.Copy(a.Str("index")), "copy") },
            }));
            col.Add(K.Margin(K.Semi(L.T("es.st.indices"), 12.5), 0, 14, 0, 0));
            col.Add(Card(aliasIndexTable));
        }
        if (Kind == "datastream")
        {
            var backing = x.ArrOrEmpty("backing_indices").Select(v => v is JObj o ? o.Str("index_name", o.Str("index")) : Json.AsString(v)).Where(v => v.Length > 0).ToList();
            if (backing.Count > 0)
            {
                var chips = new WrapPanel();
                foreach (var b in backing)
                {
                    var chip = K.Box(EsKit.LinkText(b, () => OpenObject(b)), TK.Bg, 11, TK.Border, new Thickness(10, 2, 10, 3));
                    chip.Margin = new Thickness(0, 0, 6, 6);
                    chips.Children.Add(chip);
                }
                col.Add(K.Margin(K.Semi(L.T("es.st.backing"), 12.5), 0, 14, 0, 0));
                col.Add(chips);
            }
        }
        var content = K.Col(8, col);
        content.Margin = new Thickness(16, 12, 16, 24);
        return K.Scroll(content);
    }

    // ---------- 映射 ----------

    private UIElement MappingPane()
    {
        var segView = new Segmented(new[] { ("tree", L.T("es.st.tree")), ("json", L.T("es.st.raw")) }, mapView);
        segView.Changed += v =>
        {
            mapView = v;
            body.Refresh();
        };
        var cap = K.Row(8, K.Muted(L.T("es.st.fieldCount", "n", EsForms.CountFields(tree))), K.Spacer(), segView,
            CanAddFields && !adding ? K.Button(L.T("es.st.addFields"), StartAdd, "plus") : null);
        var parts = new List<UIElement?>();
        if (adding) parts.Add(AddBox());
        var meta = EsForms.MappingMeta(info!["mapping"]);
        if (mapView == "tree" && meta.Count > 0)
        {
            var mw = new WrapPanel();
            foreach (var kv in meta)
            {
                var v = kv.Value is string s ? s : EsForms.Compact(kv.Value, 120);
                var item = K.Row(4, K.Faint(kv.Key, 12), K.Text(v, 12, TK.Text, mono: true));
                item.Margin = new Thickness(0, 0, 16, 2);
                K.Tip(item, kv.Key + " " + Json.Stringify(kv.Value));
                mw.Children.Add(item);
            }
            parts.Add(mw);
        }
        UIElement main;
        if (mapView == "tree")
        {
            RenderMappingRows();
            main = Card(mappingTable);
        }
        else
        {
            if (mappingJson == null)
            {
                mappingJson = EsKit.JsonEditor(Json.Pretty(info!.Obj("mapping") ?? new JObj()), "", true);
            }
            main = EsKit.Framed(mappingJson, double.NaN);
        }
        return Pane(cap, parts, main);
    }

    private void RenderMappingRows(bool keepScroll = false)
    {
        var list = new List<(EsForms.MappingNode N, int Depth)>();
        void Walk(IEnumerable<EsForms.MappingNode> nodes, int depth)
        {
            foreach (var n in nodes)
            {
                if (list.Count >= 5000) return;
                list.Add((n, depth));
                if (n.Children.Count > 0 && !collapsed.Contains(n.Key)) Walk(n.Children, depth + 1);
            }
        }
        Walk(tree, 0);
        var typeBrush = Theme.BrushOf(Theme.Syntax("type"));
        mappingTable.SetRows(list.Select(r => new EsTable.Row
        {
            Cells = () => MappingCells(r.N, r.Depth, typeBrush),
            Menu = () => new MenuSpec?[]
            {
                new(L.T("win.es.copyPath"), () => EsKit.Copy(r.N.Path), "copy"),
                r.N.Params.Count > 0 ? new MenuSpec(L.T("win.es.copyValue"), () => EsKit.Copy(Json.Stringify(r.N.Params)), "code") : null,
            },
        }), keepScroll);
    }

    private UIElement?[] MappingCells(EsForms.MappingNode n, int depth, Brush typeBrush)
    {
        UIElement twisty;
        if (n.Children.Count > 0)
        {
            var open = !collapsed.Contains(n.Key);
            var b = K.IconButton(open ? "chevron-down" : "chevron-right", "", () =>
            {
                if (!collapsed.Remove(n.Key)) collapsed.Add(n.Key);
                RenderMappingRows(true);
            }, 12, 18, fg: TK.Text3);
            twisty = b;
        }
        else twisty = new Border { Width = 18 };
        var label = K.Text(n.Name, 12, n.Multi ? TK.Text2 : TK.Text, mono: true);
        if (n.Multi) label.FontStyle = FontStyles.Italic;
        K.Tip(label, n.Path);
        var field = K.Row(2, twisty, K.Grow(label));
        field.Margin = new Thickness(depth * 16, 0, 8, 0);
        var type = K.Text(n.Type, 12, null, mono: true);
        type.Foreground = typeBrush;
        UIElement? ps = null;
        if (n.Params.Count > 0) ps = K.Tip(K.Text(EsForms.Compact(n.Params, 300), 11.5, TK.Text2, mono: true), Json.Stringify(n.Params));
        return new[] { field, n.Type.Length > 0 ? type : null, ps };
    }

    private void StartAdd()
    {
        adding = true;
        addErr = "";
        fieldRows = new List<EsForms.FieldRow> { new() };
        focusLastRow = true;
        body.Refresh();
    }

    /// <summary>重建追加字段的表格后把焦点放到最后一行的字段路径（刚加的一行）</summary>
    private bool focusLastRow;

    private UIElement AddBox()
    {
        var toggle = K.Link(addRaw ? L.T("es.st.formMode") : L.T("es.st.rawMode"), () =>
        {
            addRaw = !addRaw;
            body.Refresh();
            UpdateDirty();
        });
        var head = K.Row(4, K.Semi(L.T("es.st.addFields"), 12.5), K.Info(L.T("es.st.addFieldsHint")), K.Spacer(), toggle);
        var col = new List<UIElement?> { head };
        if (addRaw) col.Add(EsKit.Framed(rawFields, 180));
        else
        {
            var lines = new List<UIElement?>();
            for (var i = 0; i < fieldRows.Count; i++)
            {
                var r = fieldRows[i];
                var g = new Grid();
                foreach (var w in new[] { 1.2, 0.8, 1.6 }) g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(w, GridUnitType.Star) });
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
                var path = new Field(r.Path, L.T("es.st.fieldPath"), mono: true) { Margin = new Thickness(0, 0, 6, 0) };
                path.Changed += v => { r.Path = v; UpdateDirty(); };
                var type = EsKit.EditableCombo(EsForms.FieldTypes, r.Type, v => { r.Type = v; UpdateDirty(); });
                type.Margin = new Thickness(0, 0, 6, 0);
                K.Tip(type, L.T("es.st.fieldType"));
                var ps = new Field(r.Params, L.T("es.st.fieldParams"), mono: true) { Margin = new Thickness(0, 0, 6, 0) };
                ps.Changed += v => { r.Params = v; UpdateDirty(); };
                var remove = K.IconButton("minus", L.T("common.remove"), () =>
                {
                    fieldRows.Remove(r);
                    body.Refresh();
                    UpdateDirty();
                }, 14, 26);
                remove.IsEnabled = fieldRows.Count > 1;
                SetColumn(type, 1);
                SetColumn(ps, 2);
                SetColumn(remove, 3);
                g.Children.Add(path);
                g.Children.Add(type);
                g.Children.Add(ps);
                g.Children.Add(remove);
                lines.Add(g);
                if (focusLastRow && i == fieldRows.Count - 1)
                {
                    focusLastRow = false;
                    Ui.Post(path.FocusInput, System.Windows.Threading.DispatcherPriority.Loaded);
                }
            }
            // 行多时这一块自己滚动，下面的字段表不至于被挤没
            var scroll = K.Scroll(K.Col(6, lines));
            scroll.MaxHeight = 236;
            col.Add(scroll);
            col.Add(K.Left(K.ToolButton(L.T("es.st.addRow"), "plus", () =>
            {
                fieldRows.Add(new EsForms.FieldRow());
                focusLastRow = true;
                body.Refresh();
            })));
        }
        if (addErr.Length > 0) col.Add(K.Error(addErr));
        col.Add(K.Row(8, K.Spacer(), K.Button(L.T("common.cancel"), () =>
        {
            if (AddDirty && !EsDialog.ConfirmDiscard()) return;
            adding = false;
            addErr = "";
            body.Refresh();
            UpdateDirty();
        }), K.Button(L.T("es.st.previewChange"), PreviewFields, null, BtnKind.Primary)));
        return K.Box(K.Col(8, col), TK.BgAlt, 6, TK.Border, new Thickness(12, 10, 12, 10));
    }

    private void PreviewFields()
    {
        addErr = "";
        JObj addFields;
        if (addRaw)
        {
            if (!EsForms.TryParseObject(rawFields.Text, false, out var o) || o == null)
            {
                addErr = L.T("es.create.jsonBad", "field", L.T("es.st.addFields"));
                body.Refresh();
                return;
            }
            addFields = o.Has("properties") ? o : Json.O("properties", o);
        }
        else
        {
            var r = EsForms.BuildProperties(fieldRows, out var bad, out var reason);
            if (r == null)
            {
                addErr = L.T(reason == "field" ? "es.st.fieldBad" : "es.st.paramsBad", "n", bad);
                body.Refresh();
                return;
            }
            if (r.ObjOrEmpty("properties").Count == 0)
            {
                addErr = L.T("es.st.fieldBad", "n", 1);
                body.Refresh();
                return;
            }
            addFields = r;
        }
        body.Refresh();
        var res = Plan(L.T("es.st.addFields") + " · " + Title, Json.O("add_fields", addFields));
        if (EsPlan.Succeeded(res))
        {
            adding = false;
            rawFields.Text = RawSkeleton;
            UpdateDirty();
        }
        if (EsPlan.Touched(res)) Ui.Run(Load);
        else body.Refresh();
    }

    // ---------- 设置 ----------

    private UIElement SettingsPane()
    {
        var cap = K.Row(8, K.Width(setFilter, 280), CanEditSettings ? K.Info(L.T("es.st.settingsHint")) : null, K.Spacer(), settingsCap);
        RenderSettingsRows();
        UIElement? foot = null;
        if (CanEditSettings)
        {
            var addable = DynamicList.Where(d => !d.EndsWith("*", StringComparison.Ordinal) && !flat.ContainsKey(d)).ToList();
            newKeyBox = EsKit.EditableCombo(addable, newKey, v => { newKey = v; UpdateAddButton(); });
            K.Tip(newKeyBox, L.T("es.st.settingKey"));
            var g = new Grid();
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1.4, GridUnitType.Star) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            newKeyBox.Margin = new Thickness(0, 0, 6, 0);
            newVal.Margin = new Thickness(0, 0, 6, 0);
            addSettingBtn = K.Button(L.T("es.st.addSetting"), AddSetting, "plus");
            SetColumn(newVal, 1);
            SetColumn(addSettingBtn, 2);
            g.Children.Add(newKeyBox);
            g.Children.Add(newVal);
            g.Children.Add(addSettingBtn);
            UpdateAddButton();
            foot = g;
        }
        return Pane(cap, Array.Empty<UIElement?>(), Card(settingsTable), foot);
    }

    private Btn? addSettingBtn;

    private void UpdateAddButton()
    {
        if (addSettingBtn != null) addSettingBtn.IsEnabled = newKey.Trim().Length > 0;
    }

    private UIElement? BuildSettingsCap()
    {
        if (edits.Count == 0) return null;
        return K.Row(6, K.Faint(L.T("es.st.edited", "n", edits.Count), 12),
            K.Button(L.T("es.st.revert"), RevertSettings, null, BtnKind.Ghost),
            K.Button(L.T("es.st.previewChange"), PreviewSettings, null, BtnKind.Primary));
    }

    private void RenderSettingsRows(bool keepScroll = false)
    {
        var q = setFilter.Text.Trim().ToLowerInvariant();
        var dyn = DynamicList;
        var canEdit = CanEditSettings;
        var rows = new List<EsTable.Row>();
        foreach (var k in flat.Keys.OrderBy(k => k, StringComparer.Ordinal))
        {
            var v = flat[k];
            if (q.Length > 0 && k.ToLowerInvariant().IndexOf(q, StringComparison.Ordinal) < 0 && v.ToLowerInvariant().IndexOf(q, StringComparison.Ordinal) < 0) continue;
            var isDyn = EsForms.IsDynamic(k, dyn);
            var key = k;
            rows.Add(new EsTable.Row
            {
                Cells = () => SettingCells(key, v, isDyn, canEdit),
                Tint = () => edits.ContainsKey(key) ? TK.WarningSoft : null,
                Menu = () => new MenuSpec?[]
                {
                    new(L.T("explorer.copyName"), () => EsKit.Copy(key), "copy"),
                    new(L.T("win.es.copyValue"), () => EsKit.Copy(edits.TryGetValue(key, out var e) ? e : v), "code"),
                },
            });
        }
        // 新加的设置（不在现有设置里）
        foreach (var k in edits.Keys.Where(k => !flat.ContainsKey(k)).ToList())
        {
            var key = k;
            rows.Add(new EsTable.Row
            {
                Cells = () => new UIElement?[]
                {
                    K.Text(key, 12, TK.Text, mono: true),
                    K.Text(edits.TryGetValue(key, out var e) ? e : "", 12, TK.Text, mono: true),
                    K.IconButton("minus", L.T("common.remove"), () =>
                    {
                        edits.Remove(key);
                        AfterEdit();
                        RenderSettingsRows(true);
                    }, 14, 24),
                },
                Tint = () => TK.WarningSoft,
            });
        }
        settingsTable.SetRows(rows, keepScroll);
    }

    private UIElement?[] SettingCells(string k, string v, bool isDyn, bool canEdit)
    {
        var keyText = K.Text(k, 12, TK.Text, mono: true);
        K.Tip(keyText, k);
        UIElement value;
        if (canEdit && isDyn)
        {
            TextBox? box = null;
            box = EsKit.Input(edits.TryGetValue(k, out var e) ? e : v, text =>
            {
                if (text == v) edits.Remove(k);
                else edits[k] = text;
                AfterEdit();
                if (box != null) RepaintRow(box);
            });
            value = box;
        }
        else
        {
            var t = K.Text(v, 12, TK.Text, mono: true);
            K.Tip(t, canEdit ? v + "\n" + L.T("es.st.static") : v);
            value = t;
        }
        return new UIElement?[] { keyText, value, isDyn ? K.Left(K.Badge(L.T("es.st.dynamic"))) : null };
    }

    /// <summary>改了一项设置：更新标题行的计数与标签的未保存标记</summary>
    private void AfterEdit()
    {
        settingsCap.Refresh();
        UpdateDirty();
    }

    private static void RepaintRow(DependencyObject d)
    {
        for (var x = d; x != null; x = VisualTreeHelper.GetParent(x))
            if (x is EsTable.RowView rv)
            {
                rv.Paint();
                return;
            }
    }

    private void AddSetting()
    {
        var k = (newKeyBox?.Text ?? newKey).Trim();
        if (k.Length == 0) return;
        edits[k] = newVal.Text;
        newKey = "";
        if (newKeyBox != null) newKeyBox.Text = "";
        newVal.Text = "";
        AfterEdit();
        RenderSettingsRows(true);
        UpdateAddButton();
    }

    private void RevertSettings()
    {
        edits.Clear();
        AfterEdit();
        RenderSettingsRows(true);
    }

    private void PreviewSettings()
    {
        var s = new JObj();
        foreach (var kv in edits) s[kv.Key] = EsForms.SettingValue(kv.Value, flat.TryGetValue(kv.Key, out var o) ? o : null);
        var res = Plan(L.T("es.st.settings") + " · " + Title, Json.O("settings", s));
        if (EsPlan.Succeeded(res))
        {
            edits.Clear();
            AfterEdit();
        }
        if (EsPlan.Touched(res)) Ui.Run(Load);
    }

    // ---------- 别名 ----------

    private UIElement AliasesPane()
    {
        var defs = Extra.ObjOrEmpty("alias_defs");
        var list = info!.Strs("aliases");
        aliasTable.SetRows(list.Select(a =>
        {
            var def = defs.Obj(a);
            return new EsTable.Row
            {
                Cells = () => new UIElement?[]
                {
                    EsKit.LinkText(a, () => OpenObject(a)),
                    def?.Bool("is_write_index") == true ? K.Text(L.T("common.yes"), 12) : null,
                    def?["filter"] != null ? K.Tip(K.Text(EsForms.Compact(def["filter"], 200), 12, TK.Text2, mono: true), Json.Stringify(def["filter"])) : null,
                    CanWrite ? K.IconButton("trash", L.T("es.st.removeAlias"), () => RemoveAlias(a), 14, 24, fg: TK.Danger) : null,
                },
                Menu = () => new MenuSpec?[]
                {
                    new(L.T("explorer.copyName"), () => EsKit.Copy(a), "copy"),
                    CanWrite ? new MenuSpec(L.T("es.st.removeAlias"), () => RemoveAlias(a), "trash", Danger: true) : null,
                },
            };
        }));
        var cap = K.Row(8, K.Muted(L.T("es.st.aliases")), K.Spacer(), CanWrite ? K.Button(L.T("es.st.addAlias"), AddAlias, "plus") : null);
        return Pane(cap, Array.Empty<UIElement?>(), Card(aliasTable));
    }

    private void AddAlias()
    {
        var r = EsUi.RunEsAction(conn, db, name, Title, "es_add_alias", EsUi.AliasFields());
        if (EsPlan.Touched(r))
        {
            Ui.Run(Load);
            RefreshTree();
        }
    }

    private void RemoveAlias(string a)
    {
        var b = Json.O("action", "es_remove_alias", "db", db, "table", name, "params", Json.O("name", a));
        var r = EsPlan.Open(conn, L.T("es.act.es_remove_alias", "name", Title) + " · " + a, "/actions", b);
        if (EsPlan.Touched(r))
        {
            Ui.Run(Load);
            RefreshTree();
        }
    }

    // ---------- 模板定义 ----------

    private UIElement DefinitionPane()
    {
        var cap = K.Row(8, K.Badge(L.T("es.template." + TplKind)), K.Spacer(),
            CanWrite ? K.Button(L.T("es.template.save"), SaveTemplate, null, BtnKind.Primary) : null);
        return Pane(cap, Array.Empty<UIElement?>(), EsKit.Framed(tplEditor, double.NaN), tplErr.Length > 0 ? K.Error(tplErr) : null);
    }

    private void SaveTemplate()
    {
        tplErr = "";
        if (!EsForms.TryParseObject(tplEditor.Text, false, out var o) || o == null)
        {
            tplErr = L.T("es.template.bodyBad");
            body.Refresh();
            return;
        }
        body.Refresh();
        var res = Plan(L.T("es.template.editTitle") + " · " + Title, Json.O("kind", TplKind, "name", tpl?.Name ?? Title, "template", o));
        if (!EsPlan.Touched(res)) return;
        tplOriginal = tplEditor.Text;
        UpdateDirty();
        Ui.Run(Load);
    }
}
