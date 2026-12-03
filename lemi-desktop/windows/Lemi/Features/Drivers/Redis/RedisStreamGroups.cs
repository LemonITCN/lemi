using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// Stream 的消费组侧栏（网页版 StreamGroups.vue）：每个组的待确认数、消费者数、积压、已读、最后投递的 ID，点开看消费者
/// （key_info.extra.groups，docs/drivers/redis.md §8.1）。可写时可以新建与删除消费组（/data/apply 的 xgroup_create / xgroup_destroy）。
/// </summary>
internal sealed class RedisStreamGroups : Border
{
    private readonly Region body;
    private List<JObj> groups = new();
    private bool editable;
    /// <summary>展开了消费者列表的组（重新加载后保持）</summary>
    private readonly HashSet<string> open = new(StringComparer.Ordinal);
    public event Action? CreateRequested;
    public event Action<string>? DestroyRequested;

    public RedisStreamGroups()
    {
        Width = 268;
        BorderThickness = new Thickness(1, 0, 0, 0);
        SetResourceReference(BorderBrushProperty, TK.Border);
        SetResourceReference(BackgroundProperty, TK.BgAlt);
        body = new Region(Build);
        Child = body;
    }

    public void Set(IEnumerable<JObj> list, bool canEdit)
    {
        groups = list.ToList();
        editable = canEdit;
        body.Invalidate();
    }

    private static string Num(object? v) => v == null || v is string { Length: 0 } ? "—" : MonitorFmt.NumOrNull(v) is { } n ? RedisModel.Int(n) : Json.AsString(v);

    private static string Idle(object? v) => MonitorFmt.NumOrNull(v) is { } ms && ms >= 0 ? RedisModel.ShortDuration(Math.Floor(ms / 1000)) is { Length: > 0 } s ? s : "0s" : "—";

    private UIElement Build()
    {
        var head = K.Row(6, K.Semi(L.T("redis.groups.title"), 12.5), K.Faint(groups.Count.ToString(), 11.5), K.Spacer(),
            editable ? K.IconButton("plus", L.T("redis.groups.create"), () => CreateRequested?.Invoke(), 14, 24) : null);
        var headBox = K.Box(head, TK.BgAlt, 0, TK.Border, new Thickness(12, 0, 6, 0), new Thickness(0, 0, 0, 1));
        headBox.Height = 34;
        var items = new List<UIElement?>();
        if (groups.Count == 0) items.Add(K.Margin(K.Faint(L.T("redis.groups.empty"), 12), 12, 12, 12, 12));
        foreach (var g in groups) items.Add(Group(g));
        var g2 = new Grid();
        g2.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g2.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g2.Children.Add(headBox);
        var scroll = K.Scroll(K.Col(0, items));
        Grid.SetRow(scroll, 1);
        g2.Children.Add(scroll);
        return g2;
    }

    private UIElement Group(JObj g)
    {
        var name = g.Str("name");
        var isOpen = open.Contains(name);
        var title = K.Text(name, 12.5, TK.Text, FontWeights.SemiBold, mono: true);
        K.Tip(title, name);
        var headRow = K.Row(4, K.Icon(isOpen ? "chevron-down" : "chevron-right", 12, TK.Text3), K.Grow(title),
            editable ? K.IconButton("trash", L.T("redis.groups.destroy"), () => DestroyRequested?.Invoke(name), 13, 22) : null);
        var header = new Btn { Height = 26, CornerRadius = new CornerRadius(4), NormalKey = null, Padding = new Thickness(2, 0, 2, 0), Child = headRow };
        header.Click += () =>
        {
            if (!open.Remove(name)) open.Add(name);
            body.Invalidate();
        };
        header.UpdateLook();
        AutomationProperties2.SetName(header, name);

        var facts = new Grid { Margin = new Thickness(18, 4, 0, 0) };
        facts.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        facts.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        for (var i = 0; i < 3; i++) facts.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        void Fact(string label, string value, int row, int col, int span = 1, bool mono = false)
        {
            var v = K.Text(value, 12, TK.Text, mono: mono);
            if (span > 1) v.TextWrapping = TextWrapping.Wrap;
            var c = K.Col(1, K.Faint(label, 11), v);
            c.Margin = new Thickness(0, 0, 8, 6);
            Grid.SetRow(c, row);
            Grid.SetColumn(c, col);
            Grid.SetColumnSpan(c, span);
            facts.Children.Add(c);
        }
        Fact(L.T("redis.groups.pending"), Num(g["pending"]), 0, 0);
        Fact(L.T("redis.groups.consumers"), Num(g["consumers"]), 0, 1);
        Fact(L.T("redis.groups.lag"), Num(g["lag"]), 1, 0);
        Fact(L.T("redis.groups.entriesRead"), Num(g["entries_read"]), 1, 1);
        Fact(L.T("redis.groups.lastId"), g.Str("last_delivered_id") is { Length: > 0 } id ? id : "—", 2, 0, 2, true);

        var parts = new List<UIElement?> { header, facts };
        if (isOpen)
        {
            var cons = g.ArrOrEmpty("consumer_list").Objs().ToList();
            var list = new List<UIElement?>();
            if (cons.Count == 0) list.Add(K.Faint(L.T("redis.groups.noConsumers"), 12));
            foreach (var c in cons)
            {
                var cname = K.Text(c.Str("name"), 12, TK.Text, mono: true);
                K.Tip(cname, c.Str("name"));
                list.Add(K.Row(8, K.Grow(cname), K.Faint(L.T("redis.groups.pending") + " " + Num(c["pending"]), 11.5), K.Faint(L.T("redis.groups.idle") + " " + Idle(c["idle_ms"]), 11.5)));
            }
            var consBox = K.Col(4, list);
            consBox.Margin = new Thickness(18, 2, 4, 2);
            parts.Add(consBox);
        }
        var box = K.Box(K.Col(0, parts), null, 0, TK.Border, new Thickness(6, 6, 6, 6), new Thickness(0, 0, 0, 1));
        return box;
    }
}
