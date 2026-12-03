using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>监控表格的一列：原始行（接口返回的对象）→ 显示值；数值列右对齐、按数值排序</summary>
internal sealed class MonitorCol
{
    public readonly string Key, Label;
    public readonly bool Numeric;
    public readonly Func<JObj, object?> Cell;
    /// <summary>按数值排序的键（缺省取原值转成数；数值列与 ID 之类的列用）</summary>
    public readonly Func<JObj, double>? SortNum;

    public MonitorCol(string key, string label, Func<JObj, object?> cell, bool numeric = false, Func<JObj, double>? sortNum = null)
    {
        Key = key;
        Label = label;
        Cell = cell;
        Numeric = numeric;
        SortNum = sortNum;
    }

    /// <summary>原值文字，空为「—」</summary>
    public static object Text(JObj r, string key) => MonitorFmt.Blank(r[key]) ? MonitorFmt.None : Json.AsString(r[key]);

    /// <summary>千分位整数，空为「—」</summary>
    public static object Int(JObj r, string key) => MonitorFmt.Blank(r[key]) ? MonitorFmt.None : MonitorFmt.Int(r[key]);

    /// <summary>毫秒耗时，空为「—」</summary>
    public static object Ms(JObj r, string key) => MonitorFmt.Blank(r[key]) ? MonitorFmt.None : MonitorFmt.Ms(r[key]);
}

/// <summary>
/// 监控的只读表格（DataGridView）：保留原始行，按筛选与排序（表头点击，客户端排序）得到显示的行；
/// 自动刷新时只换数据，列宽、滚动位置不变，选中的行按行键跟着走（进程排序变了仍选中同一个进程）。
/// 右键菜单在表格自带的复制、查看值之后追加行动作；没有行时显示空状态文字。
/// </summary>
internal sealed class MonitorTable
{
    public readonly DataGridView Grid = new();
    public readonly Border Host = new();
    private List<MonitorCol> cols;
    private List<GridColumn>? gridCols;
    private bool shown;
    private string sortKey = "", sortDir = "";

    /// <summary>接口返回的全部行</summary>
    public List<JObj> All = new();
    /// <summary>筛选、排序后显示的行（与表格行号一一对应）</summary>
    public List<JObj> Rows = new();
    public Func<JObj, bool>? Filter;
    /// <summary>没点表头排序时的顺序（例如进程按耗时降序）</summary>
    public Func<IEnumerable<JObj>, IEnumerable<JObj>>? DefaultOrder;
    /// <summary>行键（刷新后保持选中同一行）</summary>
    public Func<JObj, string>? RowKey;
    public Func<JObj, IEnumerable<MenuSpec?>>? Menu;
    public Func<string> EmptyText = () => L.T("common.empty");

    /// <summary>选中的行或数据变了（详情区、状态栏跟着刷新）</summary>
    public event Action? Changed;

    public MonitorTable(List<MonitorCol> cols, string language = "")
    {
        this.cols = cols;
        if (language.Length > 0) Grid.QueryLanguage = language;
        Grid.SortRequested = (key, dir) =>
        {
            sortKey = dir.Length > 0 ? key : "";
            sortDir = dir;
            Render(false);
        };
        Grid.ExtraMenu = (r, c) => r >= 0 && r < Rows.Count && Menu != null ? Menu(Rows[r]) : Enumerable.Empty<MenuSpec?>();
        Grid.SelectionChanged += () => Changed?.Invoke();
        Host.Child = Grid;
    }

    public IReadOnlyList<MonitorCol> Columns => cols;

    /// <summary>焦点所在的行</summary>
    public JObj? Selected
    {
        get
        {
            if (!shown) return null;
            var r = Grid.FocusCell.R;
            return r >= 0 && r < Rows.Count ? Rows[r] : null;
        }
    }

    /// <summary>换列（通用监控的列由接口返回，列变了才换）</summary>
    public void SetColumns(List<MonitorCol> list)
    {
        cols = list;
        gridCols = null;
        shown = false;
        if (sortKey.Length > 0 && list.All(c => c.Key != sortKey))
        {
            sortKey = "";
            sortDir = "";
        }
    }

    public void SetRows(List<JObj> rows, bool resetView = false)
    {
        All = rows;
        Render(resetView);
    }

    /// <summary>重新筛选、排序并显示；resetView 时回到顶部（改了筛选条件）</summary>
    public void Render(bool resetView)
    {
        var prevKey = RowKey != null && Selected is { } sel ? RowKey(sel) : "";
        Rows = Order(Filter == null ? All : All.Where(Filter)).ToList();
        var data = Rows.Select(r => cols.Select(c => c.Cell(r)).ToArray()).ToList();
        Grid.SortColumn = sortKey;
        Grid.SortDir = sortDir;
        if (gridCols == null || !shown || resetView)
        {
            gridCols ??= cols.Select(MakeColumn).ToList();
            Grid.SetData(gridCols, data, false);
            shown = true;
        }
        else
        {
            Grid.Model.Reset(gridCols, data);
            if (prevKey.Length > 0)
            {
                var i = Rows.FindIndex(r => RowKey!(r) == prevKey);
                if (i >= 0 && i != Grid.FocusCell.R) Grid.ScrollToRow(i);
            }
        }
        if (Rows.Count == 0) Host.Child = MonitorUi.Message(EmptyText());
        else if (!ReferenceEquals(Host.Child, Grid)) Host.Child = Grid;
        Changed?.Invoke();
    }

    private static GridColumn MakeColumn(MonitorCol c)
    {
        // 显示的是格式化后的文字：复制时按文字处理；数值列只为右对齐
        var g = GridColumn.From(Json.O("name", c.Label, "origin", c.Key, "kind", "string"));
        if (c.Numeric) g.Kind = "int";
        return g;
    }

    private IEnumerable<JObj> Order(IEnumerable<JObj> q)
    {
        var col = sortKey.Length > 0 ? cols.FirstOrDefault(c => c.Key == sortKey) : null;
        if (col == null) return DefaultOrder?.Invoke(q) ?? q;
        if (col.Numeric || col.SortNum != null)
        {
            Func<JObj, double> num = col.SortNum ?? (r => MonitorFmt.NumOrNull(r[col.Key]) ?? double.NegativeInfinity);
            return sortDir == "desc" ? q.OrderByDescending(num) : q.OrderBy(num);
        }
        var cmp = StringComparer.CurrentCultureIgnoreCase;
        Func<JObj, string> text = r => Json.AsString(r[col.Key]);
        return sortDir == "desc" ? q.OrderByDescending(text, cmp) : q.OrderBy(text, cmp);
    }

    /// <summary>不区分大小写的包含（同网页版 toLowerCase().includes）</summary>
    public static bool Has(string text, string q) => text.IndexOf(q, StringComparison.OrdinalIgnoreCase) >= 0;
}

/// <summary>可搜索的键值表（同网页版 KvTable：变量、编译选项、全部状态值、通用监控的设置）：按键名排序，键或值包含搜索词即显示</summary>
internal sealed class MonitorKvTable
{
    public readonly MonitorTable Table;
    public readonly Field Search;
    /// <summary>行数（筛选时为「显示 / 全部」）</summary>
    public readonly TextBlock Count = K.Text("", 12, TK.Text3);

    public MonitorKvTable(string keyLabel, string placeholder)
    {
        Table = new MonitorTable(new List<MonitorCol>
        {
            new("k", keyLabel, r => r.Str("k")),
            new("v", L.T("client.monitor.value"), r => r.Str("v").Length == 0 ? MonitorFmt.None : r.Str("v")),
        });
        Search = MonitorUi.Search(placeholder, () => Table.Render(true), 260);
        Table.RowKey = r => r.Str("k");
        Table.DefaultOrder = q => q.OrderBy(r => r.Str("k"), StringComparer.OrdinalIgnoreCase);
        Table.Filter = r =>
        {
            var s = Search.Text.Trim();
            return s.Length == 0 || MonitorTable.Has(r.Str("k"), s) || MonitorTable.Has(r.Str("v"), s);
        };
        Table.EmptyText = () => Table.All.Count > 0 ? L.T("monitor.noMatch") : L.T("common.empty");
        Table.Changed += () => Count.Text = Search.Text.Trim().Length > 0 ? $"{Table.Rows.Count} / {Table.All.Count}" : Table.All.Count.ToString();
    }

    public int Total => Table.All.Count;
    public int Shown => Table.Rows.Count;

    public void SetValues(JObj? values)
    {
        var rows = new List<JObj>();
        if (values != null)
            foreach (var kv in values)
                rows.Add(Json.O("k", kv.Key, "v", Json.AsString(kv.Value)));
        Table.SetRows(rows);
    }

    /// <summary>嵌在页面里（全部状态值、全部值）：搜索行 + 固定高度的表格</summary>
    public FrameworkElement Embedded(double height)
    {
        var bar = K.Row(10, Search, Count);
        Table.Host.Height = height;
        var box = K.Box(Table.Host, TK.Bg, 6, TK.Border);
        box.ClipToBounds = true;
        return K.Col(8, bar, box);
    }
}
