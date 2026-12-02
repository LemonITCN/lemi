using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 执行计划树（/sessions/{sid}/explain 返回 {format: json|table, result}）：MySQL EXPLAIN FORMAT=JSON 与 SQLite EXPLAIN QUERY PLAN 画成树，
/// 全表扫描、全索引扫描、临时表、文件排序标出来；可切回原始内容。树的整理规则与网页版 lib/explain.ts 相同。
/// </summary>
internal sealed class ExplainView : Border
{
    private sealed class PlanNode
    {
        public string Kind = "", Label = "", Access = "", Condition = "";
        public readonly List<(string Key, string Value)> Stats = new();
        public readonly List<string> Warn = new();
        public readonly List<PlanNode> Children = new();
    }

    private static readonly Dictionary<string, string> Ops = new()
    {
        ["ordering_operation"] = "ORDER BY", ["grouping_operation"] = "GROUP BY", ["duplicates_removal"] = "DISTINCT", ["windowing"] = "WINDOW",
        ["nested_loop"] = "NESTED LOOP", ["union_result"] = "UNION", ["buffer_result"] = "BUFFER",
    };

    private readonly string format;
    private readonly JObj result;
    private readonly Border body = new();

    public ExplainView(JObj r)
    {
        format = r.Str("format");
        result = r.Obj("result") ?? new JObj();
        var modes = new Segmented(new[] { ("tree", L.T("explain.tree")), ("raw", L.T("explain.raw")) }, "tree");
        modes.Changed += m => Show(m);
        var head = K.Row(8, K.Semi(L.T("console.explain"), 12.5), K.Spacer(), modes);
        head.Margin = new Thickness(12, 8, 12, 8);
        Child = K.Col(0, head, K.HLine(), K.Grow(body));
        Show("tree");
    }

    private List<JArr> Rows => result.ArrOrEmpty("rows").Select(x => x as JArr ?? new JArr()).ToList();

    private void Show(string mode)
    {
        if (mode == "raw")
        {
            string raw;
            if (format == "json")
            {
                var s = Rows.Count > 0 && Rows[0].Count > 0 ? GridModel.Plain(Rows[0][0]) : "";
                raw = Json.TryParse(s, out var v) ? Json.Pretty(v) : s;
            }
            else raw = string.Join("\n", Rows.Select(r => string.Join("  ", r.Select(x => GridModel.Plain(x, "NULL")))));
            var tb = K.Selectable(raw, 12, TK.Text, mono: true, wrap: false);
            tb.Margin = new Thickness(12);
            body.Child = K.Scroll(tb, true);
            return;
        }
        var roots = new List<PlanNode>();
        if (format == "json")
        {
            var s = Rows.Count > 0 && Rows[0].Count > 0 ? GridModel.Plain(Rows[0][0]) : "";
            if (Json.TryParse(s, out var v) && v is JObj j && j.Obj("query_block") is { } qb) roots.Add(QueryBlock(qb));
        }
        else roots.AddRange(SqlitePlan(Rows));
        var col = new StackPanel { Margin = new Thickness(12, 8, 12, 12) };
        void Walk(List<PlanNode> ns, int depth)
        {
            foreach (var n in ns)
            {
                col.Children.Add(Line(n, depth));
                Walk(n.Children, depth + 1);
            }
        }
        Walk(roots, 0);
        if (roots.Count == 0) col.Children.Add(K.Faint(L.T("common.empty")));
        body.Child = K.Scroll(col, true);
    }

    private static FrameworkElement Line(PlanNode n, int depth)
    {
        var items = new List<UIElement?>
        {
            K.Icon(n.Kind switch { "table" => "table", "query_block" => "play", "nested_loop" => "relation", "step" => "chevron-right", _ => "sort" }, 13, TK.Text3),
            K.Text(n.Label, 12.5, TK.Text, n.Kind == "query_block" ? FontWeights.SemiBold : FontWeights.Normal),
        };
        if (n.Access.Length > 0) items.Add(K.Badge(n.Access, n.Access == "ALL" ? TK.Danger : TK.Text2, n.Access == "ALL" ? TK.DangerSoft : TK.Hover));
        foreach (var w in n.Warn) items.Add(K.Badge(L.T("explain.warn." + w), TK.Warning, TK.WarningSoft));
        foreach (var (k, v) in n.Stats)
            items.Add(K.Row(3, K.Faint((L.Has("explain.stat." + k) ? L.T("explain.stat." + k) : k), 11), v.Length > 0 ? K.Text(v, 11.5, TK.Text2, mono: true) : null));
        var col = K.Col(2, K.Row(6, items), n.Condition.Length > 0 ? K.Margin(K.Text(n.Condition, 11.5, TK.Text3, mono: true, wrap: true), 19, 0, 0, 0) : null);
        col.Margin = new Thickness(depth * 20, 3, 0, 3);
        return col;
    }

    private static string Num(object? v) => v == null ? "" : Json.AsString(v);

    private static PlanNode TableNode(JObj t)
    {
        var n = new PlanNode { Kind = "table", Label = t.Str("table_name", "?"), Access = t.Str("access_type") };
        if (t.Str("key").Length > 0) n.Stats.Add(("key", t.Str("key") + (t.Arr("used_key_parts") is { Count: > 0 } kp ? $"({string.Join(", ", kp.Strs())})" : "")));
        else if (t.Arr("possible_keys") is { Count: > 0 } pk) n.Stats.Add(("possible_keys", string.Join(", ", pk.Strs())));
        if (t.Arr("ref") is { Count: > 0 } rf) n.Stats.Add(("ref", string.Join(", ", rf.Strs())));
        if (t.Has("rows_examined_per_scan")) n.Stats.Add(("rows", Num(t["rows_examined_per_scan"])));
        if (t.Has("filtered")) n.Stats.Add(("filtered", Num(t["filtered"]) + "%"));
        if (t.Obj("cost_info")?.Has("prefix_cost") == true) n.Stats.Add(("cost", Num(t.Obj("cost_info")!["prefix_cost"])));
        if (t.Bool("using_index")) n.Stats.Add(("using_index", ""));
        n.Condition = t.Str("attached_condition");
        if (n.Access == "ALL") n.Warn.Add("full_scan");
        if (n.Access == "index" && n.Condition.Length == 0 && !t.Bool("using_index")) n.Warn.Add("full_index");
        if (t.Obj("materialized_from_subquery")?.Obj("query_block") is { } mq) n.Children.Add(QueryBlock(mq));
        foreach (var k in new[] { "attached_subqueries", "optimized_away_subqueries" })
            foreach (var q in t.ArrOrEmpty(k).Objs())
                if (q.Obj("query_block") is { } qb) n.Children.Add(QueryBlock(qb));
        return n;
    }

    private static void Expand(JObj? o, List<PlanNode> into)
    {
        if (o == null) return;
        if (o.Obj("table") is { } t) into.Add(TableNode(t));
        if (o.Arr("nested_loop") is { } nl)
        {
            var n = new PlanNode { Kind = "nested_loop", Label = Ops["nested_loop"] };
            foreach (var x in nl.Objs()) Expand(x, n.Children);
            into.Add(n);
        }
        foreach (var k in new[] { "ordering_operation", "grouping_operation", "duplicates_removal", "windowing", "buffer_result" })
        {
            if (o.Obj(k) is not { } v) continue;
            var n = new PlanNode { Kind = k, Label = Ops[k] };
            if (v.Bool("using_temporary_table")) n.Warn.Add("temporary");
            if (v.Bool("using_filesort")) n.Warn.Add("filesort");
            Expand(v, n.Children);
            into.Add(n);
        }
        if (o.Obj("union_result") is { } u)
        {
            var n = new PlanNode { Kind = "union_result", Label = Ops["union_result"] + (u.Str("table_name").Length > 0 ? " " + u.Str("table_name") : "") };
            if (u.Bool("using_temporary_table")) n.Warn.Add("temporary");
            foreach (var q in u.ArrOrEmpty("query_specifications").Objs())
                if (q.Obj("query_block") is { } qb) n.Children.Add(QueryBlock(qb));
            into.Add(n);
        }
        foreach (var k in new[] { "optimized_away_subqueries", "select_list_subqueries", "having_subqueries" })
            foreach (var q in o.ArrOrEmpty(k).Objs())
                if (q.Obj("query_block") is { } qb) into.Add(QueryBlock(qb));
    }

    private static PlanNode QueryBlock(JObj qb)
    {
        var n = new PlanNode { Kind = "query_block", Label = qb.Has("select_id") ? "SELECT #" + Num(qb["select_id"]) : "QUERY" };
        if (qb.Obj("cost_info")?.Has("query_cost") == true) n.Stats.Add(("cost", Num(qb.Obj("cost_info")!["query_cost"])));
        if (qb.Str("message").Length > 0) n.Stats.Add(("message", qb.Str("message")));
        Expand(qb, n.Children);
        return n;
    }

    private static List<PlanNode> SqlitePlan(List<JArr> rows)
    {
        var byId = new Dictionary<string, PlanNode>();
        var roots = new List<PlanNode>();
        foreach (var r in rows)
        {
            string Cell(int i) => i < r.Count ? GridModel.Plain(r[i]) : "";
            var id = Cell(0);
            var parent = Cell(1);
            var d = Cell(3);
            var n = new PlanNode { Kind = "step", Label = d };
            if (System.Text.RegularExpressions.Regex.IsMatch(d, @"^SCAN\b", System.Text.RegularExpressions.RegexOptions.IgnoreCase)
                && !System.Text.RegularExpressions.Regex.IsMatch(d, @"\bUSING\b.*\bINDEX\b", System.Text.RegularExpressions.RegexOptions.IgnoreCase)) n.Warn.Add("full_scan");
            if (d.IndexOf("USE TEMP B-TREE", StringComparison.OrdinalIgnoreCase) >= 0) n.Warn.Add("temporary");
            byId[id] = n;
            if (parent != "0" && byId.TryGetValue(parent, out var p)) p.Children.Add(n);
            else roots.Add(n);
        }
        return roots;
    }
}
