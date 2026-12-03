using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Threading;
using ICSharpCode.AvalonEdit;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// ReJSON 文档编辑（网页版 JsonDocEditor.vue）：树（改值、改字段名、换类型、增删字段与元素）/ 文本（整篇 JSON）两种方式，
/// 保存时整篇写回（JSON.SET k $，带原文档让服务端核对）。文档超过单元格上限时先只有截断的文本，「加载完整值」取完整文档后才能编辑。
/// </summary>
internal sealed class RedisJsonEditor : Border
{
    /// <summary>保存：新文档与原值（$json 单元格）</summary>
    public event Action<object?, object?>? SaveRequested;
    public event Action<bool>? DirtyChanged;
    public Func<Task<object?>>? LoadFull;

    private object? baseValue, doc;
    private string origText = "null", mode = "tree", textError = "";
    private bool editable, saving, loadingFull, dirty, suppress;
    private readonly TextEditor editor = RedisKit.TextArea();
    private readonly RedisJsonTree tree = new(true);
    private readonly Region bar, partialStrip, foot;
    private readonly Border area = new();
    private readonly TextBlock errText;
    private readonly Border errBox;

    public RedisJsonEditor()
    {
        bar = new Region(BuildBar);
        partialStrip = new Region(BuildPartial);
        foot = new Region(BuildFoot);
        errText = K.Text("", 12, TK.Danger, mono: true);
        errBox = K.Box(errText, TK.Bg, 0, TK.Border, new Thickness(12, 4, 12, 4), new Thickness(0, 1, 0, 0));
        errBox.Visibility = Visibility.Collapsed;
        editor.WordWrap = false;
        editor.TextChanged += (_, _) =>
        {
            if (!suppress) Ui.Coalesce(this, UpdateDirty, DispatcherPriority.Input);
        };
        tree.Changed += d =>
        {
            doc = d;
            UpdateDirty();
        };
        var g = new Grid();
        for (var i = 0; i < 5; i++) g.RowDefinitions.Add(new RowDefinition { Height = i == 2 ? new GridLength(1, GridUnitType.Star) : GridLength.Auto });
        void Add(UIElement e, int row)
        {
            Grid.SetRow(e, row);
            g.Children.Add(e);
        }
        Add(bar, 0);
        Add(partialStrip, 1);
        Add(area, 2);
        Add(errBox, 3);
        Add(foot, 4);
        Child = g;
    }

    private bool Partial => baseValue is JObj o && o.Has("$trunc");
    public bool Dirty => dirty;

    public void SetValue(object? value, bool canEdit)
    {
        baseValue = value;
        editable = canEdit;
        Reset();
    }

    public bool Saving
    {
        set
        {
            if (saving == value) return;
            saving = value;
            foot.Invalidate();
        }
    }

    private void Reset()
    {
        doc = baseValue is JObj o && o.Has("$json") ? Json.Clone(o["$json"]) : null;
        origText = Json.Stringify(doc);
        SetText(Json.Pretty(doc));
        tree.Editable = editable;
        tree.Doc = doc;
        UpdateDirty();
        Render();
    }

    private void SetText(string text)
    {
        suppress = true;
        try { editor.Document.Text = text; }
        finally { suppress = false; }
    }

    /// <summary>文本规范化后比较（格式不同、内容相同不算改动）</summary>
    private static string Normalized(string s) => Json.TryParse(s, out var v) ? Json.Stringify(v) : "\u0000invalid";

    private void UpdateDirty()
    {
        textError = mode == "text" ? RedisStringEditor.JsonError(editor.Text) is { Length: > 0 } e ? e : editor.Text.Trim().Length == 0 ? L.T("client.value.json_invalid") : "" : "";
        errText.Text = textError;
        errBox.Visibility = textError.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        var d = mode == "text" ? Normalized(editor.Text) != origText : Json.Stringify(doc) != origText;
        if (d != dirty)
        {
            dirty = d;
            DirtyChanged?.Invoke(d);
        }
        foot.Invalidate();
    }

    private void SwitchMode(string m)
    {
        if (m == mode) return;
        if (m == "tree")
        {
            if (!Json.TryParse(editor.Text.Trim(), out var v))
            {
                Toast.Error(L.T("redis.json.badJson", "err", RedisStringEditor.JsonError(editor.Text)));
                bar.Invalidate();
                return;
            }
            doc = v;
            tree.Doc = doc;
        }
        else SetText(Json.Pretty(doc));
        mode = m;
        UpdateDirty();
        Render();
    }

    private async Task LoadAll()
    {
        if (LoadFull == null || loadingFull) return;
        loadingFull = true;
        partialStrip.Invalidate();
        try
        {
            baseValue = await LoadFull();
            Reset();
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            loadingFull = false;
            partialStrip.Invalidate();
        }
    }

    public void Revert() => Reset();

    public void Save()
    {
        if (!editable || Partial || !dirty || saving) return;
        var outDoc = doc;
        if (mode == "text")
        {
            if (!Json.TryParse(editor.Text.Trim(), out var v))
            {
                Toast.Error(L.T("redis.json.badJson", "err", textError));
                return;
            }
            outDoc = v;
        }
        SaveRequested?.Invoke(outDoc, baseValue);
    }

    private void Copy()
    {
        if (Clipboard2.SetText(mode == "text" ? editor.Text : Json.Pretty(doc))) Toast.Success(L.T("common.copied"));
    }

    private void Render()
    {
        RedisKit.SetReadOnly(editor, !editable);
        bar.Invalidate();
        partialStrip.Invalidate();
        foot.Invalidate();
        if (Partial)
        {
            var raw = RedisKit.TextArea();
            raw.Document.Text = (baseValue as JObj)?.Str("$trunc") ?? "";
            RedisKit.SetReadOnly(raw, true);
            area.Child = raw;
            return;
        }
        area.Child = mode == "text" ? editor : tree;
    }

    private UIElement BuildBar()
    {
        var seg = new Segmented(new[] { ("tree", L.T("redis.json.tree")), ("text", L.T("redis.json.text")) }, mode);
        seg.Changed += SwitchMode;
        seg.IsEnabled = !Partial;
        var row = K.Row(4, seg, K.Spacer(), K.IconButton("copy", L.T("common.copy"), Copy, 15));
        return K.Box(row, TK.Bg, 0, TK.Border, new Thickness(12, 5, 8, 5), new Thickness(0, 0, 0, 1));
    }

    private UIElement? BuildPartial()
    {
        if (!Partial) return null;
        var items = new List<UIElement?> { K.Icon("warning", 14, TK.Warning), K.Text(L.T("redis.json.partial"), 12.5, TK.Warning) };
        if (LoadFull != null)
        {
            var b = K.Button(L.T("redis.string.loadFull"), () => Ui.Run(LoadAll), loadingFull ? null : "download", height: 24);
            b.IsEnabled = !loadingFull;
            items.Add(b);
            if (loadingFull) items.Add(K.Spin(13));
        }
        return K.Box(K.Row(8, items), TK.WarningSoft, 0, TK.Border, new Thickness(12, 5, 12, 5), new Thickness(0, 0, 0, 1));
    }

    private UIElement? BuildFoot()
    {
        if (!editable || Partial) return null;
        var revert = K.Button(L.T("redis.string.revert"), Revert, "undo", BtnKind.Ghost);
        revert.IsEnabled = dirty && !saving;
        var save = K.Button(L.T("redis.string.save"), Save, "check", BtnKind.Primary);
        save.IsEnabled = dirty && !saving && !(mode == "text" && textError.Length > 0);
        K.Tip(save, L.T("redis.string.save") + " (Ctrl+S)");
        var row = K.Row(8, revert, K.Spacer(), saving ? K.Spin(14) : null, save);
        return K.Box(row, TK.BgAlt, 0, TK.Border, new Thickness(10, 5, 10, 5), new Thickness(0, 1, 0, 0));
    }
}

/// <summary>
/// JSON 树（ReJSON 编辑与字符串的树形查看共用）：按展开状态展平成行，虚拟化列表显示（大文档也流畅）。
/// 可编辑时：双击字段名改名（对象）、双击值改值（字符串、数字），布尔值下拉，悬停一行出现「换类型 / 添加 / 删除」，右键菜单同样的操作。
/// </summary>
internal sealed class RedisJsonTree : Border
{
    /// <summary>用户改了文档（参数为新文档）</summary>
    public event Action<object?>? Changed;
    public bool Editable;

    private object? doc;
    private readonly HashSet<string> toggled = new(StringComparer.Ordinal);
    private readonly ListBox list = new();
    private List<Item> items = new();
    /// <summary>正在编辑：行 ID、字段（key / value）、文字</summary>
    internal (string Id, string Field, string Text)? Editing;

    /// <summary>虚拟化列表里的一项：行 + 所属的树</summary>
    internal sealed class Item
    {
        public RedisJsonTree Owner = null!;
        public RedisJson.Row Row = null!;
    }

    public RedisJsonTree(bool editable)
    {
        Editable = editable;
        var t = new DataTemplate { VisualTree = new FrameworkElementFactory(typeof(RedisJsonRowView)) };
        t.Seal();
        list.ItemTemplate = t;
        list.BorderThickness = new Thickness(0);
        list.Padding = new Thickness(0, 4, 0, 16);
        list.SetResourceReference(BackgroundProperty, TK.Bg);
        list.SetResourceReference(ListBox.BackgroundProperty, TK.Bg);
        list.SetResourceReference(ListBox.ForegroundProperty, TK.Text);
        list.SetResourceReference(ListBox.FontFamilyProperty, TK.MonoFont);
        list.FontSize = 12.5;
        VirtualizingPanel.SetIsVirtualizing(list, true);
        VirtualizingPanel.SetVirtualizationMode(list, VirtualizationMode.Recycling);
        ScrollViewer.SetHorizontalScrollBarVisibility(list, ScrollBarVisibility.Disabled);
        var style = new Style(typeof(ListBoxItem), Application.Current?.TryFindResource(typeof(ListBoxItem)) as Style);
        style.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(0)));
        style.Setters.Add(new Setter(Control.HorizontalContentAlignmentProperty, HorizontalAlignment.Stretch));
        style.Setters.Add(new Setter(UIElement.FocusableProperty, false));
        list.ItemContainerStyle = style;
        AutomationProperties2.SetName(list, "json");
        Child = list;
    }

    public object? Doc
    {
        get => doc;
        set
        {
            doc = value;
            Editing = null;
            Rebuild(false);
        }
    }

    /// <summary>按文档与展开状态重排行；keepScroll 时保留滚动位置（编辑后）</summary>
    private void Rebuild(bool keepScroll)
    {
        var sv = keepScroll ? FindScroll(list) : null;
        var offset = sv?.VerticalOffset ?? 0;
        items = RedisJson.Flatten(doc, toggled).Select(r => new Item { Owner = this, Row = r }).ToList();
        list.ItemsSource = items;
        if (sv != null && offset > 0) Ui.Post(() => sv.ScrollToVerticalOffset(offset), DispatcherPriority.Loaded);
    }

    private static ScrollViewer? FindScroll(DependencyObject d)
    {
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(d); i++)
        {
            var c = VisualTreeHelper.GetChild(d, i);
            if (c is ScrollViewer sv) return sv;
            if (FindScroll(c) is { } found) return found;
        }
        return null;
    }

    private void Apply(object? next)
    {
        doc = next;
        Rebuild(true);
        Changed?.Invoke(doc);
    }

    // ================= 操作（行视图调用） =================

    internal void Toggle(RedisJson.Row r)
    {
        if (!toggled.Remove(r.Id)) toggled.Add(r.Id);
        Rebuild(true);
    }

    internal void StartEdit(RedisJson.Row r, string field)
    {
        if (!Editable) return;
        if (field == "value" && r.Kind is "object" or "array" or "null" or "boolean") return;
        if (field == "key" && r.Key is not string) return;
        Editing = (r.Id, field, field == "key" ? (string)r.Key! : RedisJson.ScalarText(r.Value));
        Rebuild(true);
    }

    internal void CancelEdit()
    {
        if (Editing == null) return;
        Editing = null;
        Rebuild(true);
        list.Focus();
    }

    internal void Commit(RedisJson.Row r, string text)
    {
        if (Editing is not { } e || e.Id != r.Id) return;
        Editing = null;
        if (e.Field == "key")
        {
            if (text == (string)r.Key!)
            {
                Rebuild(true);
                return;
            }
            if (!RedisJson.RenameAt(doc, r.Path, text, out var next))
            {
                Toast.Error(L.T("redis.json.dupKey", "name", text));
                Rebuild(true);
                return;
            }
            Apply(next);
            return;
        }
        if (!RedisJson.ParseScalar(r.Kind, text, out var v))
        {
            Toast.Error(L.T("redis.json.badNumber"));
            Rebuild(true);
            return;
        }
        Apply(RedisJson.SetAt(doc, r.Path, v));
    }

    internal void SetKind(RedisJson.Row r, string kind)
    {
        if (kind == r.Kind) return;
        Apply(RedisJson.SetAt(doc, r.Path, RedisJson.Convert(r.Value, kind)));
    }

    internal void SetBool(RedisJson.Row r, bool v) => Apply(RedisJson.SetAt(doc, r.Path, v));

    internal void Remove(RedisJson.Row r) => Apply(RedisJson.RemoveAt(doc, r.Path));

    internal void Add(RedisJson.Row r)
    {
        var (next, path) = RedisJson.AppendAt(doc, r.Path);
        // 父节点保持展开（toggled 记的是与默认相反的状态），然后编辑新字段的名字（对象）
        if (!r.Open && !toggled.Remove(r.Id)) toggled.Add(r.Id);
        doc = next;
        var id = RedisJson.PathId(path);
        var nr = RedisJson.Flatten(doc, toggled).FirstOrDefault(x => x.Id == id);
        Editing = nr == null ? null : r.Kind == "object" ? (id, "key", (string)nr.Key!) : null;
        Rebuild(true);
        Changed?.Invoke(doc);
        var idx = items.FindIndex(x => x.Row.Id == id);
        if (idx >= 0) list.ScrollIntoView(items[idx]);
    }

    internal IEnumerable<MenuSpec?> MenuFor(RedisJson.Row r)
    {
        if (!Editable) yield return new MenuSpec(L.T("common.copy"), () => Clipboard2.SetText(r.Kind is "object" or "array" ? Json.Pretty(r.Value) : RedisJson.ScalarText(r.Value)), "copy");
        if (!Editable) yield break;
        if (r.Kind is "object" or "array") yield return new MenuSpec(r.Kind == "object" ? L.T("redis.json.addField") : L.T("redis.json.addItem"), () => Add(r), "plus");
        if (r.Key is string) yield return new MenuSpec(L.T("redis.key.rename"), () => StartEdit(r, "key"), "edit");
        if (r.Kind is "string" or "number") yield return new MenuSpec(L.T("grid.edit"), () => StartEdit(r, "value"), "edit");
        yield return new MenuSpec(L.T("redis.json.type"), Icon: "datatype", Sub: RedisJson.Kinds.Select(k => new MenuSpec(L.T("redis.json.kinds." + k), () => SetKind(r, k), Checked: k == r.Kind)).ToList());
        yield return MenuSpec.Sep;
        yield return new MenuSpec(L.T("common.copy"), () => Clipboard2.SetText(r.Kind is "object" or "array" ? Json.Pretty(r.Value) : RedisJson.ScalarText(r.Value)), "copy");
        if (r.Path.Count > 0) yield return new MenuSpec(L.T("redis.json.remove"), () => Remove(r), "trash", Danger: true);
    }
}

/// <summary>JSON 树的一行（虚拟化列表回收复用：DataContext 变了就重画）</summary>
internal sealed class RedisJsonRowView : Border
{
    private RedisJsonTree.Item? item;
    private FrameworkElement? tools;

    public RedisJsonRowView()
    {
        Height = 24;
        Background = Brushes.Transparent;
        DataContextChanged += (_, _) => Render();
        Theme.Changed.Watch(this, Render);
        MouseEnter += (_, _) => { if (tools != null) tools.Visibility = Visibility.Visible; };
        MouseLeave += (_, _) =>
        {
            if (tools != null && !tools.IsKeyboardFocusWithin && !(tools is Panel p && p.Children.OfType<ComboBox>().Any(c => c.IsDropDownOpen))) tools.Visibility = Visibility.Hidden;
        };
        ContextMenu = new ContextMenu();
        ContextMenuOpening += (_, e) =>
        {
            ContextMenu.Items.Clear();
            if (item != null) K.Fill(ContextMenu.Items, item.Owner.MenuFor(item.Row));
            if (ContextMenu.Items.Count == 0) e.Handled = true;
        };
    }

    private void Render()
    {
        item = DataContext as RedisJsonTree.Item;
        tools = null;
        if (item == null)
        {
            Child = null;
            return;
        }
        var t = item.Owner;
        var r = item.Row;
        var editing = t.Editing is { } e && e.Id == r.Id ? e : ((string Id, string Field, string Text)?)null;
        var parts = new List<UIElement?>();
        // 展开 / 收起
        if (r.Kind is "object" or "array")
        {
            var tw = new Btn { Width = 16, Height = 16, CornerRadius = new CornerRadius(3), NormalKey = null, Child = K.Icon(r.Open ? "chevron-down" : "chevron-right", 12) };
            tw.SetResourceReference(System.Windows.Documents.TextElement.ForegroundProperty, TK.Text3);
            tw.Click += () => t.Toggle(r);
            tw.UpdateLook();
            parts.Add(tw);
        }
        else parts.Add(new Border { Width = 16 });
        // 字段名 / 下标
        if (r.Key != null)
        {
            if (editing is { Field: "key" } ek) parts.Add(Editor(t, r, ek.Text, 180));
            else
            {
                var k = Mono(r.Key is int i ? i.ToString() : (string)r.Key);
                if (r.Key is int) k.SetResourceReference(TextBlock.ForegroundProperty, TK.Text3);
                else k.Foreground = Theme.BrushOf(Theme.Syntax("field"));
                if (t.Editable && r.Key is string)
                {
                    k.Cursor = Cursors.IBeam;
                    k.MouseLeftButtonDown += (_, ev) =>
                    {
                        if (ev.ClickCount != 2) return;
                        ev.Handled = true;
                        t.StartEdit(r, "key");
                    };
                }
                parts.Add(k);
            }
            var colon = Mono(":");
            colon.SetResourceReference(TextBlock.ForegroundProperty, TK.Text3);
            colon.Margin = new Thickness(0, 0, 4, 0);
            parts.Add(colon);
        }
        // 值
        UIElement value;
        if (editing is { Field: "value" } ev2) value = Editor(t, r, ev2.Text, 360);
        else if (r.Kind == "boolean" && t.Editable)
        {
            var cb = K.Combo(new[] { ("true", "true"), ("false", "false") }, r.Value is true ? "true" : "false", v => t.SetBool(r, v == "true"), 70);
            cb.Height = 22;
            cb.FontSize = 11.5;
            value = cb;
        }
        else
        {
            var v = Mono(RedisJson.Preview(r));
            v.Foreground = r.Kind switch
            {
                "string" => Theme.BrushOf(Theme.Syntax("string")),
                "number" => Theme.BrushOf(Theme.Syntax("number")),
                "boolean" => Theme.BrushOf(Theme.Syntax("keyword")),
                _ => Theme.BrushOf(Theme.Text3),
            };
            if (t.Editable && r.Kind is "string" or "number")
            {
                v.Cursor = Cursors.IBeam;
                v.MouseLeftButtonDown += (_, ev) =>
                {
                    if (ev.ClickCount != 2) return;
                    ev.Handled = true;
                    t.StartEdit(r, "value");
                };
            }
            value = v;
        }
        parts.Add(K.Grow(value));
        // 换类型、添加、删除（悬停时出现）
        if (t.Editable && editing == null)
        {
            var kind = K.Combo(RedisJson.Kinds.Select(k => (k, L.T("redis.json.kinds." + k))), r.Kind, k => t.SetKind(r, k), 84);
            kind.Height = 22;
            kind.FontSize = 11.5;
            AutomationProperties2.SetName(kind, L.T("redis.json.type"));
            var bar = K.Row(2, kind,
                r.Kind is "object" or "array" ? K.IconButton("plus", r.Kind == "object" ? L.T("redis.json.addField") : L.T("redis.json.addItem"), () => t.Add(r), 13, 22) : null,
                r.Path.Count > 0 ? K.IconButton("close", L.T("redis.json.remove"), () => t.Remove(r), 13, 22) : null);
            bar.Visibility = IsMouseOver ? Visibility.Visible : Visibility.Hidden;
            tools = bar;
            parts.Add(bar);
        }
        var row = K.Row(4, parts);
        row.Margin = new Thickness(8 + r.Depth * 16, 0, 8, 0);
        Child = row;
    }

    private static TextBlock Mono(string s)
    {
        var t = new TextBlock { Text = s, VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis };
        t.SetResourceReference(TextBlock.FontFamilyProperty, TK.MonoFont);
        return t;
    }

    /// <summary>行内编辑框：Enter 提交、Esc 取消、失去焦点提交</summary>
    private static TextBox Editor(RedisJsonTree t, RedisJson.Row r, string text, double width)
    {
        var box = new TextBox { Text = text, Width = width, Height = 22, MinHeight = 0, Padding = new Thickness(4, 0, 4, 0), VerticalContentAlignment = VerticalAlignment.Center, BorderThickness = new Thickness(1.5) };
        box.SetResourceReference(TextBox.FontFamilyProperty, TK.MonoFont);
        box.SetResourceReference(TextBox.BorderBrushProperty, TK.Accent);
        var done = false;
        box.PreviewKeyDown += (_, e) =>
        {
            if (e.Key == Key.Enter)
            {
                e.Handled = true;
                done = true;
                t.Commit(r, box.Text);
            }
            else if (e.Key == Key.Escape)
            {
                e.Handled = true;
                done = true;
                t.CancelEdit();
            }
        };
        box.LostKeyboardFocus += (_, _) =>
        {
            if (done) return;
            done = true;
            t.Commit(r, box.Text);
        };
        box.Loaded += (_, _) =>
        {
            box.Focus();
            Keyboard.Focus(box);
            box.SelectAll();
        };
        return box;
    }
}
