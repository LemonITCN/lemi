using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 结构标签（非关系库的集合 / 索引 / 键，docs/drivers.md §7）：驱动登记了 Structure 时承载驱动的结构页，否则显示通用的只读结构页
/// （DriverStructurePage）。每个对象一个标签（Key 去重），重启后按 Persist / Restore 恢复；驱动页面改了没提交时设 Dirty，关闭前确认。
/// </summary>
internal sealed class DriverStructureTab : TabPage
{
    public override string Kind => "structure";
    public override string Icon => "columns";
    public string Table = "";
    public override string ObjectName => Table;
    /// <summary>打开时要显示的分区：fields / indexes / validator / mapping / settings / stats</summary>
    public string Section = "";
    private readonly Border host = new();
    private DriverStructurePage? page;
    private StructureContext? ctx;

    public static string KeyOf(ConnInfo c, string catalog, string db, string table) => $"structure:{c.Server.Id}:{c.Id}:{catalog}:{db}:{table}";

    protected override FrameworkElement Build()
    {
        host.Child = K.Center(K.Spin(16));
        Ui.Run(Init);
        return host;
    }

    private async Task Init()
    {
        var conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            host.Child = K.Margin(K.Error(L.T("ddl.connMissing")), 16);
            return;
        }
        await AppState.Drivers(ServerId);
        if (DriverUi.For(conn)?.Structure is { } custom)
        {
            try
            {
                ctx = new StructureContext { Conn = conn, Catalog = Catalog, Db = Db, Table = Table, Section = Section, Tab = this };
                host.Child = custom(ctx);
                return;
            }
            catch (Exception e)
            {
                // 驱动的结构页出错：退回通用的只读结构页
                ctx = null;
                Log.Error("驱动结构页出错：" + e);
                Toast.Error(e);
            }
        }
        page = new DriverStructurePage(this, conn);
        host.Child = page;
    }

    /// <summary>切到某个分区（再次打开同一对象的结构时）</summary>
    public void ShowSection(string section)
    {
        Section = section;
        if (ctx != null) ctx.RequestSection(section);
        else page?.Select(section);
        Workbench.Current?.Persist();
    }

    /// <summary>当前分区：驱动页切换后写回 ctx.Section，以它为准</summary>
    private string CurrentSection => ctx?.Section is { Length: > 0 } s ? s : Section;

    public override JObj Persist()
    {
        var o = base.Persist();
        o["table"] = Table;
        o["section"] = CurrentSection;
        return o;
    }

    public override void Restore(JObj o)
    {
        Table = o.Str("table");
        Section = o.Str("section");
    }

    public override string? Pending => Dirty ? L.T("shell.unsaved") : null;

    public override bool ConfirmClose() => !Dirty || Dialogs.Confirm(L.T("table.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true);

    public override JObj ReadState(int maxRows)
    {
        var st = base.ReadState(maxRows);
        st["table"] = Table;
        if (Catalog.Length > 0) st["catalog"] = Catalog;
        return st;
    }

    public override void OnKey(KeyEventArgs e)
    {
        if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None && page != null)
        {
            e.Handled = true;
            Ui.Run(page.Load);
        }
    }
}

/// <summary>
/// 通用的只读结构页（网页版 modules/structure/StructureTab.vue）：GET /connections/{cid}/databases/{db}/tables/{name} 返回的 CollectionInfo——
/// 字段（抽样推断的类型分布）、索引、校验规则、映射、设置、统计；别名与统计数字放在分区栏右侧。
/// </summary>
internal sealed class DriverStructurePage : Grid
{
    private readonly DriverStructureTab tab;
    private readonly ConnInfo conn;
    private JObj? info;
    private string error = "";
    private bool loading;
    private string section;
    private readonly Region toolbar, subbar;
    private readonly Border body = new();

    public DriverStructurePage(DriverStructureTab tab, ConnInfo conn)
    {
        this.tab = tab;
        this.conn = conn;
        section = tab.Section.Length > 0 ? tab.Section : "fields";
        toolbar = new Region(BuildToolbar);
        subbar = new Region(BuildSubbar);
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        Children.Add(toolbar);
        SetRow(subbar, 1);
        Children.Add(subbar);
        SetRow(body, 2);
        Children.Add(body);
        body.Child = K.Center(K.Spin(16));
        Ui.Run(Load);
    }

    public async Task Load()
    {
        if (loading) return;
        loading = true;
        error = "";
        toolbar.Invalidate();
        try
        {
            var q = tab.Catalog.Length > 0 ? Json.O("catalog", tab.Catalog) : null;
            info = await Core.Get(tab.ServerId, $"/connections/{tab.ConnectionId}/databases/{Uri.EscapeDataString(tab.Db)}/tables/{Uri.EscapeDataString(tab.Table)}", q);
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally { loading = false; }
        if (info != null && !Sections().Any(s => s.Id == section)) section = "fields";
        toolbar.Invalidate();
        subbar.Invalidate();
        ShowBody();
    }

    public void Select(string s)
    {
        section = s.Length > 0 ? s : "fields";
        if (info != null && !Sections().Any(x => x.Id == section)) section = "fields";
        subbar.Invalidate();
        ShowBody();
    }

    private List<(string Id, string Label)> Sections()
    {
        var outList = new List<(string, string)> { ("fields", L.T("structure.fields")), ("indexes", L.T("structure.indexes")) };
        if (info == null) return outList;
        if (info["validator"] != null) outList.Add(("validator", L.T("structure.validator")));
        if (info["mapping"] != null) outList.Add(("mapping", L.T("structure.mapping")));
        if (info["settings"] != null) outList.Add(("settings", L.T("structure.settings")));
        if (info.Obj("stats") != null || info.Obj("extra") is { Count: > 0 }) outList.Add(("stats", NavRules.ActionLabel("stats")));
        return outList;
    }

    // ---------- 栏 ----------

    private UIElement BuildToolbar()
    {
        var dbLabel = NavRules.ModelOf(conn) == "search" && tab.Db == "_" ? "" : NavRules.DbLabel(conn, tab.Db);
        var where = string.Join(" · ", new[] { tab.Catalog, dbLabel }.Where(x => x.Length > 0));
        var title = K.Semi(tab.Table, 13);
        title.MaxWidth = 420;
        var items = new List<UIElement?>
        {
            K.Icon("columns", 16, TK.Text2), title,
            info?.Str("kind") is { Length: > 0 } kind ? K.Badge(kind) : null,
            where.Length > 0 ? K.Faint(where, 12) : null,
            K.Spacer(),
            loading ? K.Spin(14) : null,
            K.IconButton("table", L.T("explorer.openData"), () => DriverHosts.OpenData(conn, tab.Catalog, tab.Db, tab.Table)),
            K.IconButton("terminal", L.T("explorer.newConsole"), () => MainWindow.OpenConsole(conn, tab.Db, tab.Catalog, title: NavRules.ConsoleTitle(conn, tab.Catalog, tab.Db))),
            K.IconButton("refresh", L.T("common.refresh") + " (F5)", () => Ui.Run(Load)),
        };
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 4, 8, 4);
        return K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private UIElement BuildSubbar()
    {
        if (info == null) return new Border { Height = 0 };
        var seg = new Segmented(Sections(), section);
        seg.Changed += s =>
        {
            section = s;
            tab.Section = s;
            Workbench.Current?.Persist();
            ShowBody();
        };
        var items = new List<UIElement?> { seg, K.Spacer() };
        foreach (var (k, v) in StatFacts()) items.Add(K.Row(4, K.Faint(k, 12), K.Text(v, 12, TK.Text)));
        foreach (var a in info.Strs("aliases")) items.Add(K.Badge(a, TK.Accent, TK.AccentSoft));
        var row = K.Row(12, items);
        row.Margin = new Thickness(12, 6, 12, 6);
        return K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private static string Int(double n) => n.ToString("N0", CultureInfo.CurrentCulture);

    /// <summary>统计数字：文档数、数据、存储、索引大小</summary>
    private List<(string, string)> StatFacts()
    {
        var s = info?.Obj("stats");
        var outList = new List<(string, string)>();
        if (s == null) return outList;
        outList.Add((L.T("structure.count"), Int(s.Num("count"))));
        outList.Add((L.T("structure.size"), Fmt.Bytes(s.Num("size")) is { Length: > 0 } b ? b : "0 B"));
        if (s.Num("storage_size") > 0) outList.Add((L.T("structure.storage"), Fmt.Bytes(s.Num("storage_size"))));
        if (s.Num("index_size") > 0) outList.Add((L.T("structure.indexSize"), Fmt.Bytes(s.Num("index_size"))));
        return outList;
    }

    // ---------- 内容 ----------

    private void ShowBody()
    {
        if (error.Length > 0)
        {
            var box = K.Box(K.Row(8, K.Top(K.Icon("error", 16, TK.Danger)), K.Grow(K.Selectable(error, 12.5, TK.Danger, mono: true))), TK.DangerSoft, 6, null, new Thickness(12));
            body.Child = K.Margin(box, 16);
            return;
        }
        if (info == null)
        {
            body.Child = K.Center(K.Spin(16));
            return;
        }
        body.Child = section switch
        {
            "indexes" => Indexes(),
            "validator" => new JsonDocView(info["validator"], "tree", 2),
            "mapping" => new JsonDocView(info["mapping"], "tree", 2),
            "settings" => new JsonDocView(info["settings"], "tree", 2),
            "stats" => Stats(),
            _ => Fields(),
        };
    }

    private static string Pct(double x) => (x >= 0.995 || x == 0 ? Math.Round(x * 100).ToString(CultureInfo.InvariantCulture) : (Math.Round(x * 1000) / 10).ToString("0.#", CultureInfo.InvariantCulture)) + "%";

    private static FrameworkElement Empty(string text) => K.Margin(K.Faint(text, 12.5), 16, 14, 16, 14);

    /// <summary>字段：名称、类型分布（多于一种时带占比）、出现比例（抽样）或文档数、示例值</summary>
    private FrameworkElement Fields()
    {
        var fields = info!.ArrOrEmpty("fields").Objs().ToList();
        var sampled = info.Num("sampled");
        var caption = K.Row(4, K.Text(L.T("structure.fieldCount", "n", fields.Count), 12, TK.Text2), sampled > 0 ? K.Info(L.T("structure.sampled", "n", sampled)) : null);
        caption.Margin = new Thickness(12, 8, 12, 6);
        FrameworkElement content;
        if (fields.Count == 0) content = Empty(L.T("structure.noFields"));
        else
        {
            var cols = new List<GridColumn>
            {
                new() { Name = L.T("structure.field"), Kind = "string" },
                new() { Name = L.T("structure.types"), Kind = "string" },
                new() { Name = L.T("structure.present"), Kind = "decimal" },
                new() { Name = L.T("structure.sample"), Kind = "other" },
            };
            var rows = fields.Select(f =>
            {
                var types = f.ObjOrEmpty("types").OrderByDescending(kv => Json.AsNumber(kv.Value)).ToList();
                var typeText = string.Join("   ", types.Select(kv => types.Count > 1 ? kv.Key + " " + Pct(Json.AsNumber(kv.Value)) : kv.Key));
                var present = sampled > 0 ? Pct(f.Num("count") / sampled) : Int(f.Num("count"));
                return new object?[] { f.Str("name"), typeText, present, f.Has("sample") ? f["sample"] : Json.O("$none", true) };
            }).ToList();
            var g = new DataGridView { DataModel = "document" };
            g.SetData(cols, rows, false);
            content = g;
        }
        return Stack(caption, content);
    }

    /// <summary>索引：名称、键（有序）、属性（UNIQUE / SPARSE / TTL / PARTIAL）</summary>
    private FrameworkElement Indexes()
    {
        var list = info!.ArrOrEmpty("indexes").Objs().ToList();
        if (list.Count == 0) return Empty(L.T("structure.noIndexes"));
        var cols = new List<GridColumn>
        {
            new() { Name = L.T("structure.indexName"), Kind = "string" },
            new() { Name = L.T("structure.keys"), Kind = "string" },
            new() { Name = L.T("structure.props"), Kind = "string" },
        };
        var rows = list.Select(ix =>
        {
            var keysText = string.Join(", ", ix.ObjOrEmpty("keys").Select(kv => kv.Key + ": " + (kv.Value is string s ? s : Json.Stringify(kv.Value))));
            var props = new List<string>();
            if (ix.Bool("unique")) props.Add("UNIQUE");
            if (ix.Bool("sparse")) props.Add("SPARSE");
            if (ix["ttl"] is double ttl) props.Add("TTL " + Json.FormatNumber(ttl) + "s");
            if (ix["partial"] != null) props.Add("PARTIAL " + Json.Stringify(ix["partial"]));
            return new object?[] { ix.Str("name"), keysText, string.Join(" · ", props) };
        }).ToList();
        var g = new DataGridView();
        g.SetData(cols, rows, false);
        return g;
    }

    /// <summary>统计与驱动特有的信息（键的类型、编码等）</summary>
    private FrameworkElement Stats()
    {
        var facts = StatFacts();
        foreach (var kv in info!.ObjOrEmpty("extra")) facts.Add((kv.Key, kv.Value is string s ? s : Json.Stringify(kv.Value)));
        if (info.Str("comment").Length > 0) facts.Add((L.T("common.description"), info.Str("comment")));
        if (facts.Count == 0) return Empty(L.T("common.empty"));
        var g = new Grid { Margin = new Thickness(16, 12, 16, 16) };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        for (var i = 0; i < facts.Count; i++)
        {
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            var k = K.Text(facts[i].Item1, 12, TK.Text2);
            k.Margin = new Thickness(0, 3, 24, 3);
            k.VerticalAlignment = VerticalAlignment.Top;
            var v = K.Selectable(facts[i].Item2, 12.5, TK.Text, mono: true);
            v.Margin = new Thickness(0, 3, 0, 3);
            SetRow(k, i);
            SetRow(v, i);
            SetColumn(v, 1);
            g.Children.Add(k);
            g.Children.Add(v);
        }
        return K.Scroll(g);
    }

    private static FrameworkElement Stack(UIElement head, FrameworkElement content)
    {
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(head);
        SetRow(content, 1);
        g.Children.Add(content);
        return g;
    }
}
