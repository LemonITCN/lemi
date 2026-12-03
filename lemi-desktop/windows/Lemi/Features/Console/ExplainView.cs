using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 执行计划（网页版 components/code/ExplainTree.vue）：POST /sessions/{sid}/explain 的结果交给核心 explain.parse
/// 统一成计划树（docs/desktop.md §8.11：MySQL / MariaDB JSON 与表格、SQLite QUERY PLAN、PostgreSQL JSON），这里只负责画；
/// 「原始」视图显示 raw。认不出的计划 nodes 为空，直接显示原始内容。
/// </summary>
internal sealed class ExplainView : Border
{
    private readonly JObj response;
    private readonly string language;
    private readonly Border body = new();
    private JObj? parsed;
    private string mode = "tree";

    public ExplainView(JObj response, string language)
    {
        this.response = response;
        this.language = language;
        var modes = new Segmented(new[] { ("tree", L.T("explain.tree")), ("raw", L.T("explain.raw")) }, "tree");
        modes.Changed += m =>
        {
            mode = m;
            Show();
        };
        var head = K.Row(8, K.Semi(L.T("console.explain"), 12.5), K.Spacer(), modes);
        head.Margin = new Thickness(12, 8, 12, 8);
        Child = K.Col(0, head, K.HLine(), K.Grow(body));
        body.Child = K.Center(K.Spin(16));
        Ui.Run(Parse);
    }

    private async Task Parse()
    {
        try
        {
            parsed = await Core.Obj("explain.parse", Json.O("language", language, "format", response.Str("format"), "plan", response["result"] ?? response));
        }
        catch (Exception e)
        {
            body.Child = K.Margin(K.Error(Errors.Text(e)), 12);
            return;
        }
        Show();
    }

    private void Show()
    {
        if (parsed == null) return;
        var nodes = parsed.ArrOrEmpty("nodes").Objs().ToList();
        if (mode == "raw" || nodes.Count == 0)
        {
            var tb = K.Selectable(parsed.Str("raw"), 12, TK.Text, mono: true, wrap: false);
            tb.Margin = new Thickness(12);
            body.Child = K.Scroll(tb, true);
            return;
        }
        var col = new StackPanel { Margin = new Thickness(12, 8, 12, 12) };
        foreach (var n in nodes) col.Children.Add(Line(n));
        body.Child = K.Scroll(col, true);
    }

    private static FrameworkElement Line(JObj n)
    {
        var kind = n.Str("kind");
        var access = n.Str("access");
        var items = new List<UIElement?>
        {
            K.Icon(kind switch { "table" => "table", "query_block" or "select" => "play", "nested_loop" or "join" => "relation", "step" => "chevron-right", _ => "sort" }, 13, TK.Text3),
            K.Text(n.Str("label"), 12.5, TK.Text, kind is "query_block" or "select" ? FontWeights.SemiBold : FontWeights.Normal),
        };
        if (access.Length > 0) items.Add(K.Badge(access, access == "ALL" ? TK.Danger : TK.Text2, access == "ALL" ? TK.DangerSoft : TK.Hover));
        var warnings = n.Strs("warnings");
        if (warnings.Count == 0 && n.Str("warning").Length > 0) warnings.Add(n.Str("warning"));
        foreach (var w in warnings) items.Add(K.Badge(L.TOr("explain.warn." + w, "common.unknown"), TK.Warning, TK.WarningSoft));
        void Stat(string key, string value)
        {
            if (value.Length == 0 && key != "using_index") return;
            // 网页版只有 MySQL / SQLite 的几项文案；实际行数、耗时是三端通用的 client.explain.*，PostgreSQL 的另几项放在 win.explain.*，
            // 都没有时显示键名（§8.11）
            var label = L.Has("explain.stat." + key) ? L.T("explain.stat." + key)
                : L.Has("client.explain." + key) ? L.T("client.explain." + key)
                : L.Has("win.explain." + key) ? L.T("win.explain." + key) : key;
            items.Add(K.Row(3, K.Faint(label, 11), value.Length > 0 ? K.Text(value, 11.5, TK.Text2, mono: true) : null));
        }
        if (n.Has("cost")) Stat("cost", Json.FormatNumber(n.Num("cost")));
        if (n.Has("rows")) Stat("rows", Json.FormatNumber(n.Num("rows")));
        if (n.Has("actual_rows")) Stat("actual_rows", Json.FormatNumber(n.Num("actual_rows")));
        if (n.Has("time_ms")) Stat("time_ms", Json.FormatNumber(Math.Round(n.Num("time_ms"), 3)) + " ms");
        foreach (var kv in n.ArrOrEmpty("stats"))
            if (kv is JArr pair && pair.Count >= 2) Stat(Json.AsString(pair[0]), Json.AsString(pair[1]));
        var detail = n.Str("detail");
        var col = K.Col(2, K.Row(6, items), detail.Length > 0 ? K.Margin(K.Text(detail, 11.5, TK.Text3, mono: true, wrap: true), 19, 0, 0, 0) : null);
        col.Margin = new Thickness(n.Int("depth") * 20, 3, 0, 3);
        return col;
    }
}
