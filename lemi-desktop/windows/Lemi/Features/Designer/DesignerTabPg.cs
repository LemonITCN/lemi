using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 表结构设计器的 PostgreSQL 分支（网页版 modules/designer 的 postgres 分支与 drivers/postgres/ChecksEditor.vue，docs/drivers/postgres.md §9、§10）：
/// identity 列（BY DEFAULT / ALWAYS）与 serial 序列、改类型的 USING、列排序规则与注释、检查约束、索引方法 / INCLUDE / 部分索引与并发创建、
/// 表空间与自增起点；模式、排除约束、存储参数、继承、分区与行级安全只读展示（TableDesign 没有这些字段，改它们要在控制台写语句）。
/// 差异与 DDL 由服务端 POST /designer 生成：修改包在一个事务里，CONCURRENTLY 的索引语句放在事务之后。
/// </summary>
internal sealed partial class DesignerTab
{
    /// <summary>检查约束（Inherited 为从父表继承来的：只读、不提交）</summary>
    private sealed class PgCheckDraft
    {
        public string Name = "", Expr = "";
        public bool NotValid, Inherited;
    }

    private readonly List<PgCheckDraft> checks = new();
    /// <summary>载入时的表结构原样（只读展示：排除约束、分区、继承、行级安全、存储参数）</summary>
    private JObj pgInfo = new();
    private string optTablespace = "";
    /// <summary>索引用 CONCURRENTLY 创建与删除：执行选项，不算草稿改动</summary>
    private bool pgConcurrently;
    /// <summary>当前模式里的序列（默认值候选 nextval(…)）</summary>
    private List<string> pgSequences = new();
    /// <summary>视图打开设计器时「查看 DDL」用的对象种类（PostgreSQL 物化视图为 matview）</summary>
    private string viewKind = "view";

    private bool IsPg => conn?.Driver == "postgres" || conn?.Language == "sql:postgres";

    private const string ExprCol = "(表达式)";
    private static readonly string[] PgTypes =
    {
        "bigint", "integer", "smallint", "numeric(10,2)", "real", "double precision", "boolean", "text", "varchar(255)", "char(36)", "citext", "uuid",
        "date", "timestamp", "timestamptz", "timestamp(3) with time zone", "time", "interval", "jsonb", "json", "bytea", "inet", "cidr", "macaddr",
        "text[]", "integer[]", "bigint[]", "jsonb[]", "int4range", "tstzrange", "daterange", "point", "tsvector", "money", "bit(8)", "xml",
    };
    /// <summary>索引方法（提交大写，同 IndexInfo.type；显示小写，同 USING 的写法）</summary>
    private static readonly string[] PgMethods = { "BTREE", "HASH", "GIN", "GIST", "SPGIST", "BRIN" };
    private static readonly Regex PgTextType = new(@"^\s*(national\s+)?(var)?char\b|^\s*(tiny|medium|long)?text\b|^\s*(enum|set)\s*\(|^\s*character(\s+varying)?\b|^\s*(bpchar|citext|name)\b", RegexOptions.IgnoreCase);
    private static readonly Regex NotValidSuffix = new(@"\bNOT\s+VALID\s*$", RegexOptions.IgnoreCase);
    private static readonly Regex NextvalSeq = new(@"nextval\(\s*'((?:[^']|'')+)'", RegexOptions.IgnoreCase);
    private static readonly Regex PlainIdent = new("^[a-z_][a-z0-9_$]*$");
    private static readonly Regex ConcurrentStmt = new(@"^\s*(CREATE\s+(UNIQUE\s+)?INDEX|DROP\s+INDEX)\s+CONCURRENTLY\b", RegexOptions.IgnoreCase);

    /// <summary>字符串类型（排序规则只对它们有效；同网页版 isTextType）</summary>
    private static bool IsPgTextType(string type) => PgTextType.IsMatch(type);

    // ================= 草稿 =================

    private void PgReset()
    {
        checks.Clear();
        pgInfo = new JObj();
        optTablespace = "";
        viewKind = "view";
    }

    /// <summary>
    /// 网页版 idxFromInfo 的锁定规则：表达式索引、部分索引、带 INCLUDE 的索引、排除约束与 btree / hash 以外方法的索引
    /// 在设计器里只能原样保留（提交原始数据，服务端按定义比较）或删除。
    /// </summary>
    private static string PgLock(JObj ix)
    {
        if (ix.Strs("columns").Contains(ExprCol)) return "expr";
        var type = ix.Str("type").ToUpperInvariant();
        return ix.Str("where").Length > 0 || ix.Strs("include").Count > 0 || ix.Str("constraint") == "x" || type is not ("" or "BTREE" or "HASH") ? "expr" : "";
    }

    private void PgFromTable(JObj t)
    {
        pgInfo = t;
        optTablespace = t.Str("tablespace");
        checks.Clear();
        foreach (var k in t.ArrOrEmpty("checks").Objs())
            checks.Add(new PgCheckDraft { Name = k.Str("name"), Expr = k.Str("expr"), NotValid = k.Bool("not_valid"), Inherited = k.Bool("inherited") });
    }

    /// <summary>列的 PostgreSQL 字段：自增时 identity 方式（空按 by default），USING 表达式（空 = "列"::新类型）</summary>
    private JObj PgColumnDesign(ColDraft c, JObj o)
    {
        if (!IsPg) return o;
        o["identity"] = c.AutoInc ? (c.Identity.Length > 0 ? c.Identity : "by default") : "";
        o["using"] = c.Using.Trim();
        return o;
    }

    /// <summary>可编辑的索引（btree / hash，或新建的）：方法、INCLUDE、WHERE 有值才带上，没改动的索引与网页版提交的一致</summary>
    private static JObj PgIndexDesign(IdxDraft ix)
    {
        var o = Json.O("name", ix.Name.Trim(), "columns", Json.A(ix.Columns.Select(c => c.Name)), "lengths", Json.A(ix.Columns.Select(_ => (object?)0)),
            "unique", ix.Kind == "unique", "primary", false, "type", ix.Method.Length > 0 ? ix.Method : ix.OrigType, "comment", "");
        if (ix.Include.Count > 0) o["include"] = Json.A(ix.Include);
        if (ix.Where.Trim().Length > 0) o["where"] = ix.Where.Trim();
        return o;
    }

    /// <summary>表空间与检查约束（提交时总是带上检查约束：空数组表示删掉全部，同网页版；继承来的不提交）</summary>
    private void PgTableDesign(JObj design)
    {
        design["tablespace"] = optTablespace.Trim();
        // 读回来的约束原文自带 NOT VALID（pg_get_constraintdef）：这时不再让服务端另加，否则改过的约束会写出两个 NOT VALID
        design["checks"] = new JArr(checks.Where(k => !k.Inherited).Select(k => (object?)Json.O("name", k.Name.Trim(), "expr", k.Expr.Trim(),
            "not_valid", k.NotValid && !NotValidSuffix.IsMatch(k.Expr))));
    }

    private static IEnumerable<(string, string)> PgValidateIndex(IdxDraft ix, string label, HashSet<string> colNames)
    {
        foreach (var c in ix.Include.Where(c => !colNames.Contains(c))) yield return ("indexes", L.T("designer.err.idxMissing", "name", label, "col", c));
        if (ix.Kind == "unique" && ix.Method is not ("" or "BTREE")) yield return ("indexes", L.T("win.designer.pg.uniqueBtree", "name", label));
    }

    private IEnumerable<(string, string)> PgValidateChecks()
    {
        foreach (var k in checks.Where(k => !k.Inherited && k.Expr.Trim().Length == 0))
            yield return ("checks", L.T("postgres.designer.checkExpr", "name", k.Name.Trim().Length > 0 ? k.Name.Trim() : "?"));
    }

    /// <summary>改列名时同步索引（含 INCLUDE）与外键里的引用</summary>
    private void PgRename(ColDraft c, string v)
    {
        var old = c.Name;
        c.Name = v;
        foreach (var ix in idx)
        {
            ix.Columns = ix.Columns.Select(x => x.Name == old ? (v, x.Length) : x).ToList();
            ix.Include = ix.Include.Select(x => x == old ? v : x).ToList();
        }
        foreach (var f in fks) f.Pairs = f.Pairs.Select(p => p.Column == old ? (v, p.RefColumn) : p).ToList();
        Edited();
    }

    /// <summary>删除列时移除可编辑索引与外键里的引用（索引列删空的保留，提交前检查会提示）</summary>
    private void PgDropColumn(ColDraft c)
    {
        cols.Remove(c);
        foreach (var ix in idx.Where(x => x.Locked.Length == 0))
        {
            ix.Columns = ix.Columns.Where(x => x.Name != c.Name).ToList();
            ix.Include = ix.Include.Where(x => x != c.Name).ToList();
        }
        foreach (var f in fks) f.Pairs = f.Pairs.Select(p => p.Column == c.Name ? ("", p.RefColumn) : p).ToList();
        Changed2();
    }

    private void PgAddCheck()
    {
        checks.Add(new PgCheckDraft());
        Changed2();
    }

    /// <summary>默认值是 nextval(…)：旧式 serial 列（或手写的序列默认值），服务端不会把它改成 identity</summary>
    private static bool PgIsNextval(ColDraft c) => c.DefMode == "expr" && c.DefValue.TrimStart().StartsWith("nextval(", StringComparison.OrdinalIgnoreCase);

    private static string PgSequenceOf(string expr) => NextvalSeq.Match(expr) is { Success: true } m ? m.Groups[1].Value.Replace("''", "'") : expr;

    /// <summary>
    /// identity 列的序列参数（只读）：TableDesign 改不了它们，取表结构 DDL 里这一列 GENERATED … AS IDENTITY (…) 括号中的部分
    /// （服务端只写与默认值不同的参数；列名在 DDL 里总是加双引号、每列一行）。没有括号时为空 = 全部为默认值。
    /// </summary>
    private string PgIdentityOptions(string column)
    {
        var ddl = pgInfo.Str("ddl");
        if (ddl.Length == 0) return "";
        var m = Regex.Match(ddl, "^\\s*\"" + Regex.Escape(column.Replace("\"", "\"\"")) + "\"\\s.*?\\bAS IDENTITY \\(([^)]*)\\)", RegexOptions.Multiline);
        return m.Success ? m.Groups[1].Value.Trim() : "";
    }

    /// <summary>标识符只在需要时加双引号（同 PostgreSQL 显示 regclass 的写法）</summary>
    private static string PgIdent(string s) => PlainIdent.IsMatch(s) ? s : "\"" + s.Replace("\"", "\"\"") + "\"";

    /// <summary>表达式默认值的候选：常用函数，以及本模式里每个序列的 nextval(…)</summary>
    private List<string> PgDefaultSuggestions()
    {
        var list = new List<string> { "now()", "CURRENT_TIMESTAMP", "CURRENT_DATE", "gen_random_uuid()", "'{}'::jsonb", "'[]'::jsonb" };
        foreach (var s in pgSequences) list.Add("nextval('" + (PgIdent(Db) + "." + PgIdent(s)).Replace("'", "''") + "'::regclass)");
        return list;
    }

    /// <summary>新索引的自动名称（同 PostgreSQL 自己的命名：表_列_idx，唯一索引 表_列_key；索引名在模式里不能重复，所以带上表名）</summary>
    private string PgAutoName(IdxDraft ix)
    {
        var table = optName.Trim().Length > 0 ? optName.Trim() : Table;
        var s = table + "_" + string.Join("_", ix.Columns.Select(c => c.Name)) + (ix.Kind == "unique" ? "_key" : "_idx");
        return s.Length > 63 ? s.Substring(0, 63) : s;
    }

    private void PgAddIndexColumn(IdxDraft ix, string name)
    {
        var auto = ix.Name.Trim().Length == 0 || ix.Name == PgAutoName(ix);
        ix.Columns.Add((name, ""));
        if (auto) ix.Name = PgAutoName(ix);
        Changed2();
    }

    // ================= 界面：公共小件 =================

    /// <summary>工具栏标题：模式.表（还没起名的新表只显示「新建表」）；分区表的分区另带一个标记，说明在悬停提示里</summary>
    private UIElement PgTitle(string title)
    {
        if (IsNew && optName.Trim().Length == 0) return K.Semi(title, 12.5);
        var name = K.Tip(K.Row(0, K.Text(Db + ".", 12.5, TK.Text3), K.Semi(title, 12.5)), Catalog.Length > 0 ? Catalog + " / " + Db + "." + title : null);
        var parent = pgInfo.ObjOrEmpty("partition").Str("parent");
        if (parent.Length == 0) return name;
        var badge = K.Tip(K.Badge(L.T("win.designer.pg.partitionBadge"), TK.Warning, TK.WarningSoft), L.T("win.designer.pg.partitionChild", "parent", parent));
        return K.Row(6, name, badge);
    }

    private static Grid PgHeader(double[] widths, params (string Text, string? Info)[] heads)
    {
        var g = RowGrid(widths);
        for (var i = 0; i < heads.Length; i++)
        {
            var t = K.Text(heads[i].Text, 11.5, TK.Text3, FontWeights.SemiBold);
            UIElement cell = heads[i].Info is { } info ? K.Row(2, t, K.Info(info)) : t;
            Grid.SetColumn(cell, i);
            g.Children.Add(cell);
        }
        g.Margin = new Thickness(0, 0, 0, 4);
        return g;
    }

    /// <summary>下拉框（与 Box 同高：样式里的最小高度是 26）</summary>
    private static ComboBox PgCombo(IEnumerable<(string Value, string Label)> items, string selected, Action<string> changed, double width, bool enabled = true)
    {
        var c = K.Combo(items, selected, changed, width);
        c.Width = width;
        c.Height = 24;
        c.MinHeight = 24;
        c.IsEnabled = enabled;
        return c;
    }

    /// <summary>带占位文字的输入框（与 Box 同高）</summary>
    private static Field PgField(string text, string placeholder, Action<string> changed, double width = double.NaN, bool mono = false)
    {
        var f = new Field(text, placeholder, mono) { Width = width, VerticalAlignment = VerticalAlignment.Center };
        f.Box.Height = 24;
        f.Box.MinHeight = 24;
        f.Changed += changed;
        return f;
    }

    private static Border PgChip(string text, Action? remove)
    {
        var chip = K.Box(K.Row(4, K.Text(text, 12, TK.Text, mono: true), remove == null ? null : K.IconButton("close", L.T("common.remove"), remove, 10, 18)),
            TK.Hover, 4, null, new Thickness(6, 1, remove == null ? 6 : 2, 1));
        chip.Margin = new Thickness(0, 1, 4, 1);
        chip.VerticalAlignment = VerticalAlignment.Center;
        return chip;
    }

    private static FrameworkElement PgStacked(string label, string? info, UIElement control) =>
        K.Col(4, K.Row(4, K.Text(label, 12, TK.Text2), info == null ? null : K.Info(info)), control);

    private static TextBox PgMono(string text, string fg = TK.Text) => K.Selectable(text, 12, fg, mono: true);

    /// <summary>只读信息块：分隔线 + 标题（可带说明气泡）+ 若干行</summary>
    private static FrameworkElement PgBlock(string title, string? tip, IEnumerable<UIElement?> rows)
    {
        var head = K.Row(4, K.Semi(title, 12.5), tip == null ? null : K.Info(tip));
        head.Margin = new Thickness(0, 14, 0, 10);
        var col = K.Col(0, new UIElement?[] { K.HLine(), head }.Concat(rows));
        col.Margin = new Thickness(0, 10, 0, 0);
        return col;
    }

    // ================= 列 =================

    private FrameworkElement PgColumnsPane()
    {
        // # | 名称 | 类型 | 可空 | 主键 | 自增（identity 方式）| 默认值 | 注释 | 操作
        var widths = new double[] { 26, 160, 170, 46, 42, 150, 250, -1, 110 };
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 1110 };
        col.Children.Add(PgHeader(widths, ("#", null), (L.T("designer.col.name"), null), (L.T("designer.col.type"), null), (L.T("designer.col.nullable"), null),
            (L.T("designer.col.pk"), null), (L.T("designer.col.autoInc"), L.T("postgres.designer.autoIncTip")), (L.T("designer.col.default"), null),
            (L.T("designer.col.comment"), null), ("", null)));
        for (var i = 0; i < cols.Count; i++) col.Children.Add(PgColumnRow(cols[i], i, widths));
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("designer.addColumn"), "plus", () => { cols.Add(new ColDraft { Type = "text" }); Changed2(); }), 20, 6, 0, 0)));
        return col;
    }

    private Grid PgColumnRow(ColDraft c, int index, double[] widths)
    {
        // 生成列不在设计器里修改（同网页版：整行锁定，只能删除）
        var locked = c.Generated.Length > 0;
        var isNewCol = c.OrigName.Length == 0;
        var g = RowGrid(widths);
        g.Margin = new Thickness(0, 0, 0, 5);
        Put(g, K.Text((index + 1).ToString(), 11, isNewCol ? TK.Accent : TK.Text3, isNewCol ? FontWeights.SemiBold : FontWeights.Normal), 0);
        var name = Box(c.Name, v => PgRename(c, v));
        name.IsEnabled = !locked;
        Put(g, name, 1);
        if (locked) Put(g, K.Tip(K.Text(c.Type + " · " + L.T("designer.generated"), 12, TK.Text2), c.GenerationExpr), 2);
        else Put(g, Editable(PgTypes, c.Type, v => { c.Type = v; Edited(); }, 164), 2);
        var nullable = K.Check("", c.Nullable && !c.Pk, v => { c.Nullable = v; Edited(); });
        nullable.IsEnabled = !locked && !c.Pk;
        Put(g, nullable, 3);
        var pk = K.Check("", c.Pk, v => { c.Pk = v; if (v) c.Nullable = false; Changed2(); });
        pk.IsEnabled = !locked;
        Put(g, pk, 4);
        Put(g, PgIdentityCell(c, locked), 5);
        Put(g, PgDefaultCell(c, locked), 6);
        var comment = Box(c.Comment, v => { c.Comment = v; Edited(); });
        comment.IsEnabled = !locked;
        Put(g, comment, 7);
        Put(g, K.Row(0,
            PgMoveButton("arrow-up", L.T("designer.moveUp"), index, -1, locked),
            PgMoveButton("arrow-down", L.T("designer.moveDown"), index, 1, locked),
            PgMoreButton(c),
            K.IconButton("trash", L.T("common.delete"), () => PgDropColumn(c), 13, 22, fg: TK.Danger)), 8);
        if (c.OrigName.Length > 0 && c.OrigName != c.Name) g.ToolTip = L.T("designer.renamedFrom", "name", c.OrigName);
        return g;
    }

    private Btn PgMoveButton(string icon, string tip, int index, int delta, bool locked)
    {
        var j = index + delta;
        var b = K.IconButton(icon, tip, () =>
        {
            if (j < 0 || j >= cols.Count) return;
            (cols[index], cols[j]) = (cols[j], cols[index]);
            Changed2();
        }, 13, 22);
        b.IsEnabled = !locked && j >= 0 && j < cols.Count;
        return b;
    }

    /// <summary>自增：勾选后选 identity 方式；默认值是 nextval(…) 的 serial 列只标出序列（服务端保持原样，不改成 identity）</summary>
    private FrameworkElement PgIdentityCell(ColDraft c, bool locked)
    {
        ComboBox? mode = null;
        var ai = K.Check("", c.AutoInc, v =>
        {
            c.AutoInc = v;
            if (mode != null) mode.IsEnabled = v && !locked;
            Edited();
        });
        ai.IsEnabled = !locked;
        if (PgIsNextval(c))
        {
            // 列拥有序列的是 serial；只是默认值引用别的序列的标 nextval
            var badge = K.Badge(c.Sequence.Length > 0 ? "serial" : "nextval");
            return K.Row(6, ai, K.Tip(badge, L.T("win.designer.pg.serialTip", "seq", c.Sequence.Length > 0 ? c.Sequence : PgSequenceOf(c.DefValue))));
        }
        mode = PgCombo(new[] { ("by default", "BY DEFAULT"), ("always", "ALWAYS") }, c.Identity == "always" ? "always" : "by default", v => { c.Identity = v; Edited(); },
            112, c.AutoInc && !locked);
        K.Tip(mode, L.T("postgres.designer.identityTip"));
        ToolTipService.SetShowOnDisabled(mode, true);
        return K.Row(6, ai, mode);
    }

    private FrameworkElement PgDefaultCell(ColDraft c, bool locked)
    {
        var defMode = PgCombo(new[] { ("none", L.T("designer.def.none")), ("null", "NULL"), ("value", L.T("designer.def.value")), ("expr", L.T("designer.def.expr")) }, c.DefMode, v =>
        {
            c.DefMode = v;
            // 同网页版：默认值为 NULL 时列要可空
            if (v == "null") c.Nullable = true;
            Changed2();
        }, 92, !locked);
        defMode.HorizontalAlignment = HorizontalAlignment.Left;
        FrameworkElement value;
        if (c.DefMode == "expr" && !locked)
        {
            // 表达式默认值：可以直接选常用函数或本模式里序列的 nextval(…)（序列默认值）
            var cb = Editable(PgDefaultSuggestions(), c.DefValue, v => { c.DefValue = v; Edited(); }, double.NaN);
            cb.SetResourceReference(Control.FontFamilyProperty, TK.MonoFont);
            // 序列列表在表结构之后才取到：展开时补上
            cb.DropDownOpened += (_, _) =>
            {
                foreach (var s in PgDefaultSuggestions())
                    if (!cb.Items.Contains(s)) cb.Items.Add(s);
            };
            value = cb;
        }
        else
        {
            var box = Box(c.DefValue, v => { c.DefValue = v; Edited(); }, double.NaN, c.DefMode == "expr");
            box.IsEnabled = !locked && (c.DefMode is "value" or "expr");
            value = box;
        }
        var dg = new Grid();
        dg.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(96) });
        dg.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        dg.Children.Add(defMode);
        Grid.SetColumn(value, 1);
        dg.Children.Add(value);
        return dg;
    }

    /// <summary>列的更多属性：排序规则、改类型时的 USING（只对已有列），serial 序列与生成表达式只读</summary>
    private FrameworkElement PgMoreButton(ColDraft c)
    {
        Btn? b = null;
        b = K.IconButton("more", L.T("designer.details"), () =>
        {
            var locked = c.Generated.Length > 0;
            var coll = PgField(c.Collation, "C", v => { c.Collation = v; Edited(); }, double.NaN, true);
            coll.IsEnabled = !locked && IsPgTextType(c.Type);
            var form = K.Col(10,
                PgStacked(L.T("designer.col.collation"), null, coll),
                c.OrigName.Length > 0 && !locked
                    ? PgStacked(L.T("postgres.designer.using"), L.T("postgres.designer.usingTip"), PgField(c.Using, "\"" + c.Name + "\"::" + c.Type, v => { c.Using = v; Edited(); }, double.NaN, true))
                    : null,
                c.Sequence.Length > 0 ? PgStacked(L.T("win.designer.pg.sequence"), null, PgMono(c.Sequence, TK.Text2)) : null,
                PgWasIdentity(c.OrigName) ? PgIdentityOptionsRow(c.OrigName) : null,
                locked ? PgStacked(L.T("designer.generatedExpr") + " (" + c.Generated + ")", null, PgMono(c.GenerationExpr, TK.Text2)) : null);
            var card = K.Box(form, TK.Elevated, 8, TK.Border, new Thickness(14, 12, 14, 14));
            card.Width = 340;
            card.Margin = new Thickness(0, 0, 12, 12);
            card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 14, ShadowDepth = 3, Direction = 270, Opacity = 0.2 };
            var pop = new Popup { PlacementTarget = b, Placement = PlacementMode.Bottom, StaysOpen = false, AllowsTransparency = true, Child = card };
            pop.IsOpen = true;
        }, 13, 22);
        return b;
    }

    /// <summary>载入时这一列已经是 identity 列（新勾选的还没有序列）</summary>
    private bool PgWasIdentity(string origName) =>
        origName.Length > 0 && pgInfo.ArrOrEmpty("columns").Objs().Any(x => x.Str("name") == origName && x.Str("identity").Length > 0);

    /// <summary>已有 identity 列的序列参数（只读；重设当前值用「表选项」的自增起点）</summary>
    private FrameworkElement PgIdentityOptionsRow(string column)
    {
        var opts = PgIdentityOptions(column);
        return PgStacked(L.T("win.designer.pg.seqOptions"), L.T("win.designer.pg.seqOptionsTip"),
            opts.Length > 0 ? PgMono(opts, TK.Text2) : K.Faint(L.T("win.designer.pg.seqDefault"), 12));
    }

    // ================= 索引 =================

    private FrameworkElement PgIndexesPane()
    {
        // 名称 | 类型 | 方法 | 列 | 删除；第二行：可编辑的为 INCLUDE 与 WHERE，锁定的为完整定义
        var widths = new double[] { 200, 96, 96, -1, 40 };
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 900, MaxWidth = 1280, HorizontalAlignment = HorizontalAlignment.Left };
        if (!IsNew)
        {
            var conc = K.Row(4, K.Check(L.T("win.designer.pg.concurrently"), pgConcurrently, v => pgConcurrently = v), K.Info(L.T("win.designer.pg.concurrentlyTip")));
            conc.Margin = new Thickness(0, 0, 0, 12);
            col.Children.Add(K.Left(conc));
        }
        if (idx.Count == 0) col.Children.Add(K.Faint(L.T("designer.noIndexes")));
        else
        {
            col.Children.Add(PgHeader(widths, (L.T("designer.idxName"), null), (L.T("designer.idxType"), null),
                (L.T("win.designer.pg.method"), L.T("win.designer.pg.methodTip")), (L.T("designer.sec.columns"), null), ("", null)));
            col.Children.Add(K.HLine());
        }
        foreach (var ix in idx.ToList()) col.Children.Add(PgIndexBlock(ix, widths));
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("designer.addIndex"), "plus", () => { idx.Add(new IdxDraft { Method = "BTREE" }); Changed2(); }), 0, 8, 0, 0)));
        return col;
    }

    private FrameworkElement PgIndexBlock(IdxDraft ix, double[] widths)
    {
        var locked = ix.Locked.Length > 0;
        var g = RowGrid(widths);
        var name = Box(ix.Name, v => { ix.Name = v; Edited(); }, double.NaN, true);
        name.IsEnabled = !locked;
        Put(g, name, 0);
        var kind = PgCombo(new[] { ("index", L.T("designer.idxKind.index")), ("unique", L.T("designer.idxKind.unique")) }, ix.Kind, v =>
        {
            // 名称还是自动生成的就跟着换后缀
            var auto = ix.Name == PgAutoName(ix);
            ix.Kind = v;
            if (auto && ix.Columns.Count > 0)
            {
                ix.Name = PgAutoName(ix);
                Changed2();
            }
            else Edited();
        }, 90, !locked);
        Put(g, kind, 1);
        Put(g, PgCombo(PgMethods.Select(m => (m, m.ToLowerInvariant())), ix.Method, v => { ix.Method = v; Edited(); }, 90, !locked), 2);
        var chips = new WrapPanel { VerticalAlignment = VerticalAlignment.Center };
        foreach (var c in ix.Columns.ToList())
        {
            var cc = c;
            chips.Children.Add(PgChip(c.Name == ExprCol ? "(" + L.T("designer.def.expr") + ")" : c.Name, locked ? null : () => { ix.Columns.Remove(cc); Changed2(); }));
        }
        if (locked) chips.Children.Add(K.Margin(PgLockBadge(ix), 4, 0, 0, 0));
        else
        {
            Btn? add = null;
            add = K.ToolButton(L.T("designer.addIdxColumn"), "plus", () => K.ShowMenuBelow(add!, cols
                .Where(c => c.Name.Trim().Length > 0 && ix.Columns.All(x => x.Name != c.Name))
                .Select(c => (MenuSpec?)new MenuSpec(c.Name, () => PgAddIndexColumn(ix, c.Name)))));
            chips.Children.Add(add);
        }
        Put(g, chips, 3);
        Put(g, K.IconButton("trash", L.T("common.delete"), () => { idx.Remove(ix); Changed2(); }, 13, 22, fg: TK.Danger), 4);

        FrameworkElement detail;
        if (locked)
        {
            // 锁定的索引只读显示完整定义（pg_get_indexdef）
            var def = PgMono(ix.Raw?.Str("definition") ?? "", TK.Text3);
            def.FontSize = 11.5;
            def.MaxWidth = 900;
            def.HorizontalAlignment = HorizontalAlignment.Left;
            detail = def;
        }
        else
        {
            var include = new WrapPanel { VerticalAlignment = VerticalAlignment.Center };
            foreach (var n in ix.Include.ToList())
            {
                var nn = n;
                include.Children.Add(PgChip(n, () => { ix.Include.Remove(nn); Changed2(); }));
            }
            Btn? addInc = null;
            addInc = K.IconButton("plus", L.T("designer.addIdxColumn"), () => K.ShowMenuBelow(addInc!, cols
                .Where(c => c.Name.Trim().Length > 0 && ix.Include.All(x => x != c.Name) && ix.Columns.All(x => x.Name != c.Name))
                .Select(c => (MenuSpec?)new MenuSpec(c.Name, () => { ix.Include.Add(c.Name); Changed2(); }))), 13, 22);
            include.Children.Add(addInc);
            var where = PgField(ix.Where, "deleted_at IS NULL", v => { ix.Where = v; Edited(); }, double.NaN, true);
            detail = K.Row(4,
                K.Text("INCLUDE", 11, TK.Text3, FontWeights.SemiBold), K.Info(L.T("win.designer.pg.includeTip")), include, K.Gap(14),
                K.Text("WHERE", 11, TK.Text3, FontWeights.SemiBold), K.Info(L.T("win.designer.pg.whereTip")), K.Grow(where));
        }
        var g2 = RowGrid(widths);
        g2.Margin = new Thickness(0, 5, 0, 0);
        Grid.SetColumn(detail, 1);
        Grid.SetColumnSpan(detail, 3);
        g2.Children.Add(detail);
        return K.Box(K.Col(0, g, g2), null, 0, TK.Border, new Thickness(0, 7, 0, 8), new Thickness(0, 0, 0, 1));
    }

    private static FrameworkElement PgLockBadge(IdxDraft ix)
    {
        if (ix.Raw?.Str("constraint") == "x") return K.Tip(K.Badge(L.T("win.designer.pg.idxExclude")), L.T("win.designer.pg.idxExcludeTip"));
        if (ix.Columns.Any(c => c.Name == ExprCol)) return K.Tip(K.Badge(L.T("designer.idxExpr")), L.T("designer.idxExprTip"));
        return K.Tip(K.Badge(L.T("win.designer.pg.idxLocked")), L.T("win.designer.pg.idxLockedTip"));
    }

    // ================= 约束 =================

    private FrameworkElement PgChecksPane()
    {
        var widths = new double[] { 220, -1, 100, 40 };
        var col = new StackPanel { Margin = new Thickness(12, 10, 12, 16), MinWidth = 760, MaxWidth = 1200, HorizontalAlignment = HorizontalAlignment.Left };
        var head = K.Row(4, K.Semi(L.T("postgres.designer.checks"), 12.5), K.Info(L.T("win.designer.pg.checksTip")));
        head.Margin = new Thickness(0, 0, 0, 10);
        col.Children.Add(head);
        if (checks.Count == 0) col.Children.Add(K.Faint(L.T("postgres.designer.noChecks")));
        else col.Children.Add(PgHeader(widths, (L.T("common.name"), null), (L.T("designer.def.expr"), null), ("", null), ("", null)));
        foreach (var k in checks.ToList())
        {
            var g = RowGrid(widths);
            g.Margin = new Thickness(0, 0, 0, 5);
            var name = PgField(k.Name, L.T("postgres.designer.checkName"), v => { k.Name = v; Edited(); }, double.NaN, true);
            name.IsEnabled = !k.Inherited;
            Put(g, name, 0);
            var expr = PgField(k.Expr, "price > 0", v => { k.Expr = v; Edited(); }, double.NaN, true);
            expr.IsEnabled = !k.Inherited;
            Put(g, expr, 1);
            if (k.Inherited) Put(g, K.Left(K.Badge(L.T("postgres.designer.inherited"))), 2);
            else if (k.NotValid) Put(g, K.Left(K.Badge("NOT VALID", TK.Warning, TK.WarningSoft)), 2);
            var del = K.IconButton("trash", L.T("common.delete"), () => { checks.Remove(k); Changed2(); }, 13, 22, fg: TK.Danger);
            del.IsEnabled = !k.Inherited;
            Put(g, del, 3);
            col.Children.Add(g);
        }
        col.Children.Add(K.Left(K.Margin(K.ToolButton(L.T("postgres.designer.addCheck"), "plus", PgAddCheck), 0, 4, 0, 0)));

        var excludes = pgInfo.ArrOrEmpty("excludes").Objs().ToList();
        if (excludes.Count > 0)
        {
            var eh = K.Row(4, K.Semi(L.T("win.designer.pg.excludes"), 12.5), K.Info(L.T("win.designer.pg.excludesTip")));
            eh.Margin = new Thickness(0, 14, 0, 10);
            col.Children.Add(K.Margin(K.HLine(), 0, 16, 0, 0));
            col.Children.Add(eh);
            foreach (var x in excludes)
            {
                var g = RowGrid(widths);
                g.Margin = new Thickness(0, 0, 0, 8);
                Put(g, K.Margin(K.Text(x.Str("name"), 12, TK.Text, mono: true), 7, 0, 6, 0), 0);
                Put(g, PgMono(x.Str("expr"), TK.Text2), 1);
                if (x.Bool("inherited")) Put(g, K.Left(K.Badge(L.T("postgres.designer.inherited"))), 2);
                col.Children.Add(g);
            }
        }
        return col;
    }

    // ================= 表选项 =================

    private FrameworkElement PgOptionsPane()
    {
        const double lw = 210;
        var col = new StackPanel { Margin = new Thickness(16, 14, 16, 16), MaxWidth = 800, HorizontalAlignment = HorizontalAlignment.Left };
        // 固定宽度的输入框靠左（Stretch 加固定宽度在格子里会居中）
        col.Children.Add(K.FormRow(L.T("designer.opt.name"), K.Left(Box(optName, v => { optName = v; Edited(); toolbar.Invalidate(); }, 320, true)), null, lw));
        if (Catalog.Length > 0) col.Children.Add(K.FormRow(L.T("win.designer.pg.catalog"), PgMono(Catalog), null, lw));
        col.Children.Add(K.FormRow(L.T("win.designer.pg.schema"), PgMono(Db), null, lw));
        col.Children.Add(K.FormRow(L.T("designer.opt.comment"), K.Left(Box(optComment, v => { optComment = v; Edited(); }, 420)), null, lw));
        col.Children.Add(K.FormRow(L.T("postgres.designer.tablespace"), K.Left(PgField(optTablespace, "pg_default", v => { optTablespace = v; Edited(); }, 220, true)), null, lw));
        col.Children.Add(K.FormRow(L.T("postgres.designer.restart"), K.Left(Box(optAutoInc, v => { optAutoInc = v; Edited(); }, 160)), L.T("postgres.designer.restartTip"), lw));
        if (!IsNew)
        {
            col.Children.Add(PgStorageBlock(lw));
            if (pgInfo.Obj("partition") is { } part) col.Children.Add(PgPartitionBlock(part, lw));
            col.Children.Add(PgRlsBlock(lw));
        }
        return col;
    }

    private FrameworkElement PgStorageBlock(double lw)
    {
        var opts = pgInfo.ObjOrEmpty("options");
        var kind = opts.Str("relkind") switch
        {
            "partitioned" => L.T("win.designer.pg.kindPartitioned"),
            "foreign" => L.T("win.designer.pg.kindForeign"),
            _ => L.T("win.designer.pg.kindTable"),
        };
        var storage = opts.Keys.Where(k => k is not ("relkind" or "persistence" or "access_method")).Select(k => k + "=" + opts.Str(k)).ToList();
        var inherits = pgInfo.Strs("inherits");
        return PgBlock(L.T("win.designer.pg.storage"), L.T("win.designer.pg.storageTip"), new UIElement?[]
        {
            K.FormRow(L.T("win.designer.pg.tableKind"), K.Text(kind, 12), null, lw),
            opts.Str("access_method").Length > 0 ? K.FormRow(L.T("win.designer.pg.accessMethod"), PgMono(opts.Str("access_method")), null, lw) : null,
            opts.Str("persistence") == "unlogged"
                ? K.FormRow(L.T("win.designer.pg.persistence"), K.Left(K.Row(4, K.Badge("UNLOGGED", TK.Warning, TK.WarningSoft), K.Info(L.T("win.designer.pg.unloggedTip")))), null, lw)
                : null,
            inherits.Count > 0 ? K.FormRow(L.T("win.designer.pg.inherits"), PgMono(string.Join(", ", inherits)), null, lw) : null,
            K.FormRow(L.T("win.designer.pg.storageParams"), storage.Count > 0 ? PgMono(string.Join(", ", storage)) : K.Faint(L.T("common.none"), 12), null, lw),
        });
    }

    private static FrameworkElement PgPartitionBlock(JObj part, double lw)
    {
        const int max = 30;
        var rows = new List<UIElement?>();
        if (part.Str("key").Length > 0) rows.Add(K.FormRow(L.T("win.designer.pg.partitionKey"), PgMono(part.Str("key")), null, lw));
        if (part.Str("parent").Length > 0) rows.Add(K.FormRow(L.T("win.designer.pg.partitionOf"), PgMono(part.Str("parent")), null, lw));
        if (part.Str("bound").Length > 0) rows.Add(K.FormRow(L.T("win.designer.pg.partitionBound"), PgMono(part.Str("bound")), null, lw));
        if (part.Str("key").Length > 0)
        {
            // 分区表：列出子分区与边界（很多时只列前 30 个）
            var children = part.ArrOrEmpty("children").Objs().ToList();
            var list = K.Col(4, children.Take(max).Select(ch =>
            {
                var g = new Grid();
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(190) });
                g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
                g.Children.Add(K.Tip(K.Text(ch.Str("name"), 12, TK.Text, mono: true), ch.Str("name")));
                var bound = PgMono(ch.Str("detail"), TK.Text2);
                Grid.SetColumn(bound, 1);
                g.Children.Add(bound);
                return (UIElement?)g;
            }));
            if (children.Count > max) list.Children.Add(K.Faint(L.T("win.designer.pg.more", "n", children.Count - max), 12));
            rows.Add(K.FormRow(L.T("win.designer.pg.partitions", "n", children.Count), children.Count > 0 ? list : K.Faint(L.T("common.none"), 12), null, lw, children.Count > 0));
        }
        return PgBlock(L.T("win.designer.pg.partition"), L.T("win.designer.pg.partitionTip"), rows);
    }

    private FrameworkElement PgRlsBlock(double lw)
    {
        var on = pgInfo.Bool("rls");
        var policies = pgInfo.ArrOrEmpty("policies").Objs().ToList();
        var state = K.Row(6, K.Text(on ? L.T("common.enabled") : L.T("common.disabled"), 12, on ? TK.Text : TK.Text2),
            pgInfo.Bool("force_rls") ? K.Tip(K.Badge("FORCE"), L.T("win.designer.pg.forceTip")) : null);
        var rows = new List<UIElement?> { K.FormRow(L.T("common.status"), K.Left(state), null, lw) };
        if (policies.Count > 0) rows.Add(K.FormRow(L.T("win.designer.pg.policies"), K.Col(10, policies.Select(p => (UIElement?)PgPolicy(p))), null, lw, true));
        else if (on) rows.Add(K.FormRow(L.T("win.designer.pg.policies"), K.Text(L.T("win.designer.pg.noPolicies"), 12, TK.Warning, wrap: true), null, lw));
        return PgBlock(L.T("win.designer.pg.rls"), L.T("win.designer.pg.rlsTip"), rows);
    }

    private static FrameworkElement PgPolicy(JObj p)
    {
        var roles = p.Strs("roles").Select(r => r == "public" ? "PUBLIC" : r).ToList();
        var head = K.Row(6, K.Text(p.Str("name"), 12, TK.Text, FontWeights.SemiBold, mono: true), K.Badge(p.Str("command", "ALL")),
            K.Badge(p.Bool("permissive", true) ? "PERMISSIVE" : "RESTRICTIVE"), K.Text("TO " + (roles.Count > 0 ? string.Join(", ", roles) : "PUBLIC"), 11.5, TK.Text3, mono: true));
        return K.Col(3, K.Left(head),
            p.Str("using").Length > 0 ? PgMono("USING (" + p.Str("using") + ")", TK.Text2) : null,
            p.Str("with_check").Length > 0 ? PgMono("WITH CHECK (" + p.Str("with_check") + ")", TK.Text2) : null);
    }

    // ================= 预览 =================

    /// <summary>预览对话框的内容：事务说明、CONCURRENTLY 提醒 + 撑满其余空间的只读 SQL</summary>
    private static UIElement PgPreviewBody(UIElement editor, List<string> statements)
    {
        if (statements.Count == 0) return K.Center(K.Faint(L.T("designer.noChanges"), 12.5));
        var tx = statements.Any(s => s.TrimStart().StartsWith("BEGIN", StringComparison.OrdinalIgnoreCase));
        var concurrent = statements.Any(s => ConcurrentStmt.IsMatch(s));
        var hints = K.Col(4, tx ? PgHint("info", L.T("postgres.designer.txHint"), TK.Text2) : null,
            concurrent ? PgHint("warning", L.T("win.designer.pg.concurrentHint"), TK.Warning) : null);
        hints.Margin = new Thickness(0, 0, 0, tx || concurrent ? 8 : 0);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(hints);
        Region.Detach(editor);
        Grid.SetRow(editor, 1);
        g.Children.Add(editor);
        return g;
    }

    private static FrameworkElement PgHint(string icon, string text, string fg)
    {
        var i = K.Icon(icon, 13, fg);
        i.VerticalAlignment = VerticalAlignment.Top;
        i.Margin = new Thickness(0, 1, 0, 0);
        return K.Row(6, i, K.Grow(K.Text(text, 12, fg, wrap: true)));
    }

    // ================= 自测样例 =================

    /// <summary>
    /// 离屏自测用的样例视图（PostgresUi.SelfTestPages）：用写死的表结构构造设计器（table 为空时是新建表），不访问网络。
    /// edits 里带 columns / indexes / checks 时在草稿上做几处示例修改（显示「未保存」、新索引、新约束等状态）。
    /// </summary>
    internal static FrameworkElement PgSample(ConnInfo c, string db, JObj? table, string section, string edits = "")
    {
        var t = new DesignerTab
        {
            ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Table = table?.Str("name") ?? "", Section = section,
        };
        t.conn = c;
        t.tables = new List<string> { "users", "orders", "events" };
        t.pgSequences = new List<string> { "counter" };
        if (table != null) t.FromTable(table);
        else t.NewDraft();
        t.origAutoInc = t.optAutoInc;
        t.snapshot = t.Snapshot();
        var root = t.BuildRoot();
        if (edits.Length == 0) return root;
        t.PgSampleEdits(edits);
        t.UpdateDirty();
        t.toolbar.Refresh();
        t.content.Refresh();
        return root;
    }

    private void PgSampleEdits(string edits)
    {
        if (edits.Contains("columns"))
        {
            if (cols.FirstOrDefault(x => x.Name == "name") is { } n) PgRename(n, "display_name");
            if (cols.FirstOrDefault(x => x.Name == "price") is { } p)
            {
                p.Type = "numeric(12,2)";
                p.Using = "round(price, 2)";
            }
            cols.Add(new ColDraft { Name = "nickname", Type = "varchar(64)" });
        }
        if (edits.Contains("indexes"))
        {
            idx.Add(new IdxDraft { Name = "users_st_created_idx", Method = "BTREE", Columns = { ("st", ""), ("created", "") }, Include = { "email" }, Where = "price > 0" });
            pgConcurrently = true;
        }
        if (edits.Contains("checks")) checks.Add(new PgCheckDraft { Name = "total_nonneg", Expr = "total >= 0" });
    }

    /// <summary>离屏自测：预览对话框的内容（不显示窗口，取出 Root）</summary>
    internal static FrameworkElement PgPreviewSample(ConnInfo c, string db, string table, List<string> statements)
    {
        var t = new DesignerTab { ServerId = c.Server.Id, WorkspaceId = c.WorkspaceId, ConnectionId = c.Id, Db = db, Table = table };
        t.conn = c;
        var d = t.BuildPreview(statements, true);
        var root = d.Root;
        if (d.Content is Border frame) frame.Child = null;
        try { d.Close(); }
        catch (InvalidOperationException) { }
        return root;
    }
}
