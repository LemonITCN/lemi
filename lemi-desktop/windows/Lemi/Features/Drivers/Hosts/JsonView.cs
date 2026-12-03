using System.Collections.ObjectModel;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 可折叠的 JSON 树（网页版 components/json/JsonTree.vue）：根的下一层直接列出（对象的字段、数组的元素），折叠的对象与数组带一行预览；
/// Extended JSON 的单键对象（{"$oid": …}、{"$date": …}）写成 ObjectId("…") 这样的简写。每层先显示 200 项，其余点「显示更多」。
/// 用虚拟化列表画行，几百篇文档也流畅；展开状态按路径记住。右键复制值或路径。
/// </summary>
internal sealed class JsonTreeView : Border
{
    private const int Page = 200;
    private object? value;
    private readonly int expandDepth;
    private readonly HashSet<string> toggled = new(StringComparer.Ordinal);
    private readonly Dictionary<string, int> limits = new(StringComparer.Ordinal);
    private readonly ObservableCollection<JsonLine> lines = new();
    private readonly ListBox list = new();

    public JsonTreeView(object? value, int expandDepth = 1)
    {
        this.value = value;
        this.expandDepth = expandDepth;
        SetResourceReference(BackgroundProperty, TK.Bg);
        list.ItemsSource = lines;
        var f = new FrameworkElementFactory(typeof(JsonRow));
        var t = new DataTemplate { VisualTree = f };
        t.Seal();
        list.ItemTemplate = t;
        var s = new Style(typeof(ListBoxItem), Application.Current?.TryFindResource(typeof(ListBoxItem)) as Style);
        s.Setters.Add(new Setter(PaddingProperty, new Thickness(0)));
        list.ItemContainerStyle = s;
        list.BorderThickness = new Thickness(0);
        list.Background = Brushes.Transparent;
        list.Padding = new Thickness(0, 4, 0, 12);
        VirtualizingPanel.SetIsVirtualizing(list, true);
        VirtualizingPanel.SetVirtualizationMode(list, VirtualizationMode.Recycling);
        ScrollViewer.SetHorizontalScrollBarVisibility(list, ScrollBarVisibility.Auto);
        list.PreviewKeyDown += OnKey;
        AutomationProperties2.SetName(list, "json");
        Child = list;
        Rebuild();
    }

    /// <summary>换一个值（展开状态清空）</summary>
    public void SetValue(object? v)
    {
        value = v;
        toggled.Clear();
        limits.Clear();
        Rebuild();
    }

    // ---------- 展平 ----------

    internal static string KindOf(object? v) => v switch
    {
        null => "null",
        JArr => "array",
        JObj o => ExtLabel(o) != null ? "ext" : "object",
        string => "string",
        double => "number",
        bool => "boolean",
        _ => "string",
    };

    private static readonly Dictionary<string, Func<string, string>> ExtLabels = new(StringComparer.Ordinal)
    {
        ["$oid"] = v => "ObjectId(" + Json.Stringify(v) + ")",
        ["$date"] = v => "Date(" + Json.Stringify(v) + ")",
        ["$numberLong"] = v => v,
        ["$numberInt"] = v => v,
        ["$numberDouble"] = v => v,
        ["$numberDecimal"] = v => v,
        ["$uuid"] = v => "UUID(" + Json.Stringify(v) + ")",
        ["$code"] = v => "Code(" + Json.Stringify(v) + ")",
        ["$minKey"] = _ => "MinKey()",
        ["$maxKey"] = _ => "MaxKey()",
    };

    /// <summary>Extended JSON 的单键对象在树里的简写；不是时返回 null</summary>
    internal static string? ExtLabel(JObj o)
    {
        if (o.Count != 1) return null;
        var k = o.Keys[0];
        if (!ExtLabels.TryGetValue(k, out var f)) return null;
        var v = o[k];
        if (v is not (string or double)) return null;
        return f(Json.AsString(v));
    }

    internal static string Scalar(object? v, int max = 300)
    {
        switch (KindOf(v))
        {
            case "null": return "null";
            case "ext": return ExtLabel((JObj)v!)!;
            case "string":
            {
                var s = Json.Stringify(v);
                return s.Length > max ? s.Substring(0, max) + "…\"" : s;
            }
        }
        return Json.AsString(v);
    }

    /// <summary>折叠时的一行预览：{ a: 1, b: "x", … } / [1, 2, …]</summary>
    internal static string Preview(object? v, int max = 110)
    {
        var parts = new List<string>();
        var len = 0;
        bool Add(string s)
        {
            parts.Add(s);
            len += s.Length + 2;
            return len < max;
        }
        string Short(object? x) => KindOf(x) switch { "object" => "{…}", "array" => "[…]", _ => Scalar(x, 40) };
        if (v is JArr a)
        {
            foreach (var x in a) if (!Add(Short(x))) break;
            return "[" + string.Join(", ", parts) + (parts.Count < a.Count ? ", …" : "") + "]";
        }
        var o = (JObj)v!;
        foreach (var kv in o) if (!Add(kv.Key + ": " + Short(kv.Value))) break;
        return "{ " + string.Join(", ", parts) + (parts.Count < o.Count ? ", …" : "") + " }";
    }

    private bool IsOpen(string path, int depth)
    {
        var def = depth < expandDepth;
        return toggled.Contains(path) ? !def : def;
    }

    private void Rebuild()
    {
        var outList = new List<JsonLine>();
        void Walk(object? v, string path, int depth)
        {
            var entries = v is JArr arr
                ? arr.Select((x, i) => (Key: i.ToString(System.Globalization.CultureInfo.InvariantCulture), Value: x, Index: true)).ToList()
                : ((JObj)v!).Select(kv => (Key: kv.Key, Value: kv.Value, Index: false)).ToList();
            var limit = limits.TryGetValue(path, out var l) ? l : Page;
            foreach (var (k, x, index) in entries.Take(limit))
            {
                var p = path + "/" + k.Replace("~", "~0").Replace("/", "~1");
                var kind = KindOf(x);
                if (kind is "object" or "array")
                {
                    var size = x is JArr xa ? xa.Count : ((JObj)x!).Count;
                    var open = size > 0 && IsOpen(p, depth);
                    outList.Add(new JsonLine { Path = p, Depth = depth, Key = k, Index = index, Kind = kind, Size = size, Open = open, Preview = open ? "" : Preview(x), Value = x });
                    if (open) Walk(x, p, depth + 1);
                }
                else outList.Add(new JsonLine { Path = p, Depth = depth, Key = k, Index = index, Kind = kind, Text = Scalar(x), Value = x });
            }
            if (entries.Count > limit) outList.Add(new JsonLine { Path = path + "#more", Depth = depth, More = entries.Count - limit, Parent = path });
        }
        var rk = KindOf(value);
        if (rk is "object" or "array") Walk(value, "", 0);
        else outList.Add(new JsonLine { Path = "", Kind = rk, Text = Scalar(value, 100000), Value = value, Root = true });
        // 只替换变了的一段（前后相同的行不动），展开 / 收起时列表不跳回顶部
        static bool Same(JsonLine a, JsonLine b) => a.Path == b.Path && a.Open == b.Open && a.More == b.More && a.Kind == b.Kind && a.Text == b.Text && ReferenceEquals(a.Value, b.Value);
        var start = 0;
        while (start < lines.Count && start < outList.Count && Same(lines[start], outList[start])) start++;
        int endOld = lines.Count - 1, endNew = outList.Count - 1;
        while (endOld >= start && endNew >= start && Same(lines[endOld], outList[endNew]))
        {
            endOld--;
            endNew--;
        }
        for (var i = endOld; i >= start; i--) lines.RemoveAt(i);
        for (var i = start; i <= endNew; i++) lines.Insert(i, outList[i]);
    }

    private void Toggle(JsonLine l)
    {
        if (l.More > 0)
        {
            limits[l.Parent] = (limits.TryGetValue(l.Parent, out var n) ? n : Page) + Page * 5;
            Rebuild();
            return;
        }
        if (l.Size == 0) return;
        if (!toggled.Remove(l.Path)) toggled.Add(l.Path);
        var keep = l.Path;
        Rebuild();
        list.SelectedItem = lines.FirstOrDefault(x => x.Path == keep);
    }

    private void OnKey(object sender, KeyEventArgs e)
    {
        if (list.SelectedItem is not JsonLine l) return;
        switch (e.Key)
        {
            case Key.Enter:
            case Key.Space:
            case Key.Right when l.Size > 0 && !l.Open:
            case Key.Left when l.Size > 0 && l.Open:
                e.Handled = true;
                Toggle(l);
                break;
        }
    }

    private ContextMenu MenuFor(JsonLine l) => K.Menu(new MenuSpec?[]
    {
        new(L.T("common.copy"), () => Clipboard2.SetText(l.Kind is "object" or "array" ? Json.Pretty(l.Value) : l.Value is string s ? s : Json.Stringify(l.Value)), "copy"),
        l.Root ? null : new MenuSpec(L.T("win.json.copyPath"), () => Clipboard2.SetText(DotPath(l.Path)), "link"),
    });

    /// <summary>路径写成点号形式（a.b[0].c），复制用</summary>
    private static string DotPath(string path)
    {
        var sb = new System.Text.StringBuilder();
        foreach (var seg in path.Split(new[] { '/' }, StringSplitOptions.RemoveEmptyEntries))
        {
            var k = seg.Replace("~1", "/").Replace("~0", "~");
            if (k.All(char.IsDigit) && k.Length > 0) sb.Append('[').Append(k).Append(']');
            else sb.Append(sb.Length > 0 ? "." : "").Append(k);
        }
        return sb.ToString();
    }

    /// <summary>树的一行（虚拟化列表回收复用：DataContext 变了就重画）</summary>
    private sealed class JsonLine
    {
        public string Path = "", Key = "", Kind = "null", Text = "", Preview = "", Parent = "";
        public int Depth, Size, More;
        public bool Index, Open, Root;
        public object? Value;
    }

    private sealed class JsonRow : Border
    {
        public JsonRow()
        {
            Height = 22;
            Background = Brushes.Transparent;
            DataContextChanged += (_, _) => Render();
            MouseLeftButtonUp += (_, e) =>
            {
                if (DataContext is JsonLine l && (l.Size > 0 || l.More > 0) && Owner is { } o)
                {
                    e.Handled = true;
                    o.Toggle(l);
                }
            };
        }

        private JsonTreeView? Owner
        {
            get
            {
                DependencyObject? d = this;
                while (d != null)
                {
                    if (d is JsonTreeView v) return v;
                    d = VisualTreeHelper.GetParent(d);
                }
                return null;
            }
        }

        private static TextBlock Mono(string s, string fg, Color? color = null)
        {
            var t = K.Text(s, 12.5, fg, mono: true);
            if (color is { } c) t.Foreground = Theme.BrushOf(c);
            return t;
        }

        private void Render()
        {
            if (DataContext is not JsonLine l)
            {
                Child = null;
                return;
            }
            var items = new List<UIElement?>();
            if (l.More > 0)
            {
                items.Add(new Border { Width = 14 });
                items.Add(K.Text(L.T("common.showMore", "n", l.More), 12, TK.Accent));
                Cursor = Cursors.Hand;
            }
            else
            {
                Cursor = l.Size > 0 ? Cursors.Hand : null;
                if (l.Kind is "object" or "array")
                {
                    var chevron = K.Icon(l.Open ? "chevron-down" : "chevron-right", 12, TK.Text3);
                    if (l.Size == 0) chevron.Visibility = Visibility.Hidden;
                    items.Add(chevron);
                }
                else items.Add(new Border { Width = 12 });
                if (!l.Root)
                {
                    var key = Mono(l.Key, l.Index ? TK.Text3 : TK.Text);
                    var colon = Mono(":", TK.Text3);
                    items.Add(K.Row(0, key, colon));
                }
                if (l.Kind is "object" or "array")
                {
                    items.Add(K.Text(l.Kind == "array" ? "[" + l.Size + "]" : "{" + l.Size + "}", 11, TK.Text3, mono: true));
                    if (!l.Open) items.Add(Mono(l.Preview, TK.Text2));
                }
                else
                {
                    var color = l.Kind switch
                    {
                        "string" => Theme.Syntax("string"),
                        "number" => Theme.Syntax("number"),
                        "ext" => Theme.Syntax("type"),
                        _ => Theme.Syntax("keyword"),
                    };
                    items.Add(Mono(l.Text, TK.Text, color));
                }
            }
            var row = K.Row(6, items);
            row.Margin = new Thickness(8 + l.Depth * 16, 0, 12, 0);
            Child = row;
            ContextMenu = null;
        }

        protected override void OnContextMenuOpening(ContextMenuEventArgs e)
        {
            base.OnContextMenuOpening(e);
            if (DataContext is not JsonLine l || l.More > 0 || Owner is not { } o)
            {
                e.Handled = true;
                return;
            }
            ContextMenu = o.MenuFor(l);
        }
    }
}

/// <summary>
/// JSON 查看器（网页版 components/json/JsonView.vue）：树（可折叠）/ 文本（格式化、只读、可查找）两种视图，可复制。
/// 控制台的命令结果、整篇文档、结构页的校验规则 / 映射 / 设置共用。
/// </summary>
internal sealed class JsonDocView : Grid
{
    private readonly object? value;
    private readonly Border body = new();
    private readonly int expandDepth;
    private string mode;
    private JsonTreeView? tree;
    private SqlEditor? text;

    /// <param name="initial">tree 或 text</param>
    /// <param name="tools">工具栏左侧追加的控件（可空）</param>
    public JsonDocView(object? value, string initial = "tree", int expandDepth = 1, UIElement? tools = null)
    {
        this.value = value;
        this.expandDepth = expandDepth;
        mode = initial == "text" ? "text" : "tree";
        var seg = new Segmented(new[] { ("tree", L.T("json.tree")), ("text", L.T("json.text")) }, mode);
        seg.Changed += m =>
        {
            mode = m;
            Show();
        };
        var bar = K.Row(8, seg, tools, K.Spacer(), K.IconButton("copy", L.T("common.copy"), Copy, 15));
        var head = K.Box(bar, TK.Bg, 0, TK.Border, new Thickness(12, 5, 8, 5), new Thickness(0, 0, 0, 1));
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        Children.Add(head);
        SetRow(body, 1);
        Children.Add(body);
        Show();
    }

    /// <summary>格式化的 JSON 文本</summary>
    public string Text => Json.Pretty(value);

    private void Show()
    {
        if (mode == "tree")
        {
            tree ??= new JsonTreeView(value, expandDepth);
            body.Child = tree;
            return;
        }
        if (text == null)
        {
            text = new SqlEditor(Text) { QueryLanguage = "json" };
            text.Editor.IsReadOnly = true;
        }
        body.Child = text;
    }

    private void Copy()
    {
        if (Clipboard2.SetText(Text)) Toast.Success(L.T("common.copied"));
    }

    /// <summary>在对话框里显示一个 JSON 值（整篇文档等）</summary>
    public static void ShowDialog(string title, object? value, int expandDepth = 2)
    {
        var d = new Dialog(title, 720, 560, resizable: true);
        var view = new JsonDocView(value, "tree", expandDepth);
        d.Body.Padding = new Thickness(0);
        d.SetBody(K.Box(view, null, 0, TK.Border, null, new Thickness(0, 1, 0, 0)));
        d.AddButton(L.T("common.close"), d.Accept, BtnKind.Primary);
        d.ShowModal();
    }
}
