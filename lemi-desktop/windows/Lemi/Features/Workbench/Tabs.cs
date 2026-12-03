using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 主工作区的一个标签（docs/desktop.md §9.2）：控制台、表格、表结构设计、DDL、ER 图……
/// 每个标签带服务器、工作空间、连接、库；界面在第一次显示时才建（懒建），关闭前问未保存的改动。
/// </summary>
internal abstract class TabPage
{
    private static int seq;
    public string Id = "t" + DateTime.UtcNow.Ticks.ToString("x") + (++seq).ToString("x");
    public abstract string Kind { get; }
    public string Title = "";
    public string Key = "";
    public string ServerId = "local";
    public string WorkspaceId = "";
    public string ConnectionId = "";
    public string Db = "";
    public string Catalog = "";
    public bool FromAI;
    private bool dirty;
    public readonly Observable Changed = new();
    private FrameworkElement? view;

    public virtual string Icon => "page";
    public ConnInfo? Conn => ConnectionId.Length == 0 ? null : AppState.Conn(ServerId, ConnectionId);
    public bool IsProd => Conn?.IsProd ?? false;
    public ServerInfo? Server => AppState.Server(ServerId);

    public bool Dirty
    {
        get => dirty;
        set
        {
            if (dirty == value) return;
            dirty = value;
            Changed.Notify();
        }
    }

    public bool HasView => view != null;
    public FrameworkElement View => view ??= SafeBuild();

    private FrameworkElement SafeBuild()
    {
        try { return Build(); }
        catch (Exception e)
        {
            Log.Error($"标签 {Kind} 构建失败：{e}");
            return K.Margin(K.Error(Errors.Text(e)), 16);
        }
    }

    protected abstract FrameworkElement Build();

    public void SetTitle(string t)
    {
        if (Title == t) return;
        Title = t;
        Changed.Notify();
        Workbench.Current?.Persist();
    }

    /// <summary>保存到 ui-windows.json 的内容（重启后恢复）</summary>
    public virtual JObj Persist() => Json.O("kind", Kind, "title", Title, "key", Key, "server", ServerId, "ws", WorkspaceId, "conn", ConnectionId, "db", Db, "catalog", Catalog);

    public virtual void Restore(JObj o) { }

    /// <summary>关闭前确认（未提交的修改、未提交的事务）；返回 false 表示不关</summary>
    public virtual bool ConfirmClose() => true;

    public virtual void OnClosed() { }
    public virtual void OnActivated() { }

    /// <summary>退出程序前列出的未完成事项（未提交的表格改动、未提交的事务）</summary>
    public virtual string? Pending => null;

    /// <summary>标签页自己的快捷键（Ctrl+S 提交等）</summary>
    public virtual void OnKey(KeyEventArgs e) { }

    /// <summary>智能体看到的标签类型（读视图状态与上下文里的 kind）；数据视图标签在网页版里就是表格标签，报 table</summary>
    public virtual string AgentKind => Kind;

    /// <summary>workspace_read_view 读到的状态（spec §16.5.1）</summary>
    public virtual JObj ReadState(int maxRows) => Json.O("tab_id", Id, "kind", AgentKind, "title", Title, "connection_id", ConnectionId.Length > 0 ? ConnectionId : null,
        "db", Db.Length > 0 ? Db : null, "table", null, "where", null, "order_by", null, "sql", null,
        "selection", Json.O("rows", new JArr(), "columns", new JArr(), "cells", new JArr()), "visible_rows_sample", Json.O("columns", new JArr(), "rows", new JArr()), "total_loaded", 0);

    /// <summary>标签对应的对象名（表、集合、键、索引；表格、设计、结构、数据视图标签有），给智能体的上下文用</summary>
    public virtual string ObjectName => "";

    /// <summary>智能体的上下文（打开的标签）</summary>
    public JObj ContextJson() => Json.O("id", Id, "kind", AgentKind, "connection_id", ConnectionId, "db", Db, "table", ObjectName, "title", Title);
}

/// <summary>标签清单：打开（同 key 只开一个）、关闭、排序、激活、按服务器与空间保存与恢复</summary>
internal sealed class Workbench
{
    public static Workbench? Current;
    public readonly List<TabPage> Tabs = new();
    public TabPage? Active { get; private set; }
    public readonly Observable Changed = new();
    public readonly Observable ActiveChanged = new();
    private bool restoring;

    /// <summary>按 kind 恢复标签的工厂（各功能注册）</summary>
    public static readonly Dictionary<string, Func<TabPage>> Factories = new()
    {
        ["console"] = () => new ConsoleTab(),
        ["table"] = () => new TableTab(),
        ["designer"] = () => new DesignerTab(),
        ["ddl"] = () => new DdlTab(),
        ["erd"] = () => new ErdTab(),
    };

    public Workbench() { Current = this; }

    public T Open<T>(T tab, bool activate = true) where T : TabPage
    {
        if (tab.Key.Length > 0 && Tabs.FirstOrDefault(t => t.Key == tab.Key) is T existing)
        {
            if (tab.FromAI) existing.FromAI = true;
            if (activate) Activate(existing);
            return existing;
        }
        var idx = Active == null ? Tabs.Count : Tabs.IndexOf(Active) + 1;
        Tabs.Insert(Math.Max(0, Math.Min(idx, Tabs.Count)), tab);
        tab.Changed.Watch(this, () => Changed.Notify());
        Changed.Notify();
        if (activate || Active == null) Activate(tab);
        Persist();
        return tab;
    }

    public TabPage? Find(string key) => Tabs.FirstOrDefault(t => t.Key == key);
    public TabPage? ById(string id) => Tabs.FirstOrDefault(t => t.Id == id);

    public void Activate(TabPage? tab)
    {
        if (Active == tab) return;
        Active = tab;
        tab?.OnActivated();
        ActiveChanged.Notify();
        Changed.Notify();
        Persist();
    }

    public bool Close(TabPage tab, bool force = false)
    {
        if (!force && !tab.ConfirmClose()) return false;
        var i = Tabs.IndexOf(tab);
        if (i < 0) return true;
        Tabs.RemoveAt(i);
        try { tab.OnClosed(); }
        catch (Exception e) { Log.Error("关闭标签出错：" + e.Message); }
        if (Active == tab) Activate(Tabs.Count == 0 ? null : Tabs[Math.Min(i, Tabs.Count - 1)]);
        Changed.Notify();
        Persist();
        return true;
    }

    public void CloseOthers(TabPage keep)
    {
        foreach (var t in Tabs.Where(t => t != keep).ToList()) if (!Close(t)) return;
        Activate(keep);
    }

    public void CloseRight(TabPage from)
    {
        var i = Tabs.IndexOf(from);
        foreach (var t in Tabs.Skip(i + 1).ToList()) if (!Close(t)) return;
    }

    public void CloseAll()
    {
        foreach (var t in Tabs.ToList()) if (!Close(t)) return;
    }

    /// <summary>连接被删除：关掉它的标签（不再询问）</summary>
    public void CloseForConnection(string server, string connId)
    {
        foreach (var t in Tabs.Where(t => t.ServerId == server && t.ConnectionId == connId).ToList()) Close(t, true);
    }

    public void Move(TabPage tab, int to)
    {
        var from = Tabs.IndexOf(tab);
        if (from < 0) return;
        to = Math.Max(0, Math.Min(Tabs.Count - 1, to));
        if (from == to) return;
        Tabs.RemoveAt(from);
        Tabs.Insert(to, tab);
        Changed.Notify();
        Persist();
    }

    public void Next(int dir)
    {
        if (Tabs.Count == 0) return;
        var i = Active == null ? 0 : Tabs.IndexOf(Active);
        Activate(Tabs[((i + dir) % Tabs.Count + Tabs.Count) % Tabs.Count]);
    }

    /// <summary>按「服务器/工作空间」分组保存到客户端设置的 tabs（§9.6），每项带全局顺序 pos；当前标签记在 ui.workbench</summary>
    public void Persist()
    {
        if (restoring) return;
        var groups = new Dictionary<string, JArr>();
        for (var i = 0; i < Tabs.Count; i++)
        {
            var t = Tabs[i];
            JObj o;
            try { o = t.Persist(); }
            catch { continue; }
            o["pos"] = i;
            var key = t.ServerId + "/" + t.WorkspaceId;
            if (!groups.TryGetValue(key, out var list)) groups[key] = list = new JArr();
            list.Add(o);
        }
        UiState.SetTabs(groups);
        UiState.Section("workbench")["active"] = Active == null ? -1 : Tabs.IndexOf(Active);
        UiState.Changed();
    }

    /// <summary>启动时恢复上次的标签（设置里的 restore_tabs）</summary>
    public void Restore()
    {
        restoring = true;
        try
        {
            var all = new List<JObj>();
            foreach (var kv in UiState.Tabs)
                if (kv.Value is JArr a) all.AddRange(a.Objs());
            foreach (var o in all.OrderBy(x => x.Num("pos")))
            {
                if (!Factories.TryGetValue(o.Str("kind"), out var make)) continue;
                var t = make();
                t.Title = o.Str("title");
                t.Key = o.Str("key");
                t.ServerId = o.Str("server", "local");
                t.WorkspaceId = o.Str("ws");
                t.ConnectionId = o.Str("conn");
                t.Db = o.Str("db");
                t.Catalog = o.Str("catalog");
                t.Restore(o);
                Tabs.Add(t);
                t.Changed.Watch(this, () => Changed.Notify());
            }
            var ai = UiState.Section("workbench").Int("active", -1);
            Active = ai >= 0 && ai < Tabs.Count ? Tabs[ai] : Tabs.FirstOrDefault();
        }
        finally { restoring = false; }
        Changed.Notify();
        ActiveChanged.Notify();
    }

    /// <summary>退出前要确认的未完成事项</summary>
    public List<string> PendingWork() => Tabs.Select(t => t.Pending is { } p ? $"{t.Title}：{p}" : null).Where(x => x != null).Cast<string>().ToList();
}

/// <summary>标签栏：拖动排序、右键菜单、中键关闭、有改动的圆点、AI 标记、生产连接红色标记、溢出时的标签列表</summary>
internal sealed class TabStrip : Border
{
    private readonly Workbench wb;
    private readonly StackPanel strip = new() { Orientation = Orientation.Horizontal };
    private readonly ScrollViewer scroller;
    private TabPage? dragging;
    private Point dragStart;
    private bool dragMoved;

    public TabStrip(Workbench wb)
    {
        this.wb = wb;
        Height = 34;
        SetResourceReference(BackgroundProperty, TK.Chrome);
        BorderThickness = new Thickness(0, 0, 0, 1);
        SetResourceReference(BorderBrushProperty, TK.Border);
        scroller = new ScrollViewer
        {
            Content = strip, HorizontalScrollBarVisibility = ScrollBarVisibility.Hidden, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled, Focusable = false,
        };
        scroller.PreviewMouseWheel += (_, e) =>
        {
            scroller.ScrollToHorizontalOffset(scroller.HorizontalOffset - e.Delta / 2.0);
            e.Handled = true;
        };
        var list = K.IconButton("chevron-down", L.T("win.tabs.list"), ShowList, 14, 28);
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.Children.Add(scroller);
        Grid.SetColumn(list, 1);
        list.Margin = new Thickness(2, 0, 4, 0);
        g.Children.Add(list);
        Child = g;
        wb.Changed.Watch(this, () => Ui.Coalesce(this, Rebuild));
        Rebuild();
    }

    private void Rebuild()
    {
        strip.Children.Clear();
        foreach (var t in wb.Tabs) strip.Children.Add(TabView(t));
        if (wb.Active != null)
        {
            var i = wb.Tabs.IndexOf(wb.Active);
            if (i >= 0 && i < strip.Children.Count && strip.Children[i] is FrameworkElement fe) Ui.Post(() => fe.BringIntoView(), System.Windows.Threading.DispatcherPriority.Loaded);
        }
    }

    private FrameworkElement TabView(TabPage t)
    {
        var active = wb.Active == t;
        var title = K.Text(t.Title, 12, active ? TK.Text : TK.Text2, active ? FontWeights.SemiBold : FontWeights.Normal);
        title.MaxWidth = 220;
        var icon = K.Icon(t.Icon, 14, t.IsProd ? TK.Danger : active ? TK.Accent : TK.Text3);
        var ai = t.FromAI ? K.Tip(K.Badge("AI", TK.Accent, TK.AccentSoft, 9.5), L.T("shell.fromAI")) : null;
        var dot = new Border { Width = 7, Height = 7, CornerRadius = new CornerRadius(3.5), VerticalAlignment = VerticalAlignment.Center };
        dot.SetResourceReference(Border.BackgroundProperty, TK.Text2);
        var close = K.IconButton("close", L.T("shell.closeTab") + " (Ctrl+W)", () => wb.Close(t), 12, 20);
        var closeHost = new Grid { Width = 20, Height = 20 };
        closeHost.Children.Add(dot);
        closeHost.Children.Add(close);
        dot.Visibility = t.Dirty ? Visibility.Visible : Visibility.Collapsed;
        close.Visibility = t.Dirty ? Visibility.Collapsed : active ? Visibility.Visible : Visibility.Hidden;
        var body = K.Row(6, icon, title, ai, closeHost);
        var b = new Btn
        {
            Child = body, Padding = new Thickness(10, 0, 4, 0), Height = 33, CornerRadius = new CornerRadius(0), NormalKey = active ? TK.Bg : null,
            HoverKey = active ? TK.Bg : TK.Hover, PressedKey = active ? TK.Bg : TK.Pressed, BorderThickness = new Thickness(0, t.IsProd ? 2 : active ? 2 : 0, 1, 0),
        };
        b.SetResourceReference(BorderBrushProperty, t.IsProd ? TK.Prod : active ? TK.Accent : TK.Border);
        // 右边框只要竖线：用左右不同的颜色画不出来，改成整体边框 + 顶部强调线
        if (!t.IsProd && !active) b.BorderThickness = new Thickness(0, 0, 1, 0);
        b.UpdateLook();
        K.Tip(b, t.Title + (t.Conn is { } c ? $"\n{c.Server.DisplayLabel} · {c.Name}{(t.Db.Length > 0 ? " · " + t.Db : "")}" : ""));
        b.MouseEnter += (_, _) => { if (!t.Dirty) close.Visibility = Visibility.Visible; };
        b.MouseLeave += (_, _) => { if (!t.Dirty && wb.Active != t) close.Visibility = Visibility.Hidden; };
        b.PreviewMouseLeftButtonDown += (_, e) =>
        {
            if (IsInside(e.OriginalSource as DependencyObject, close)) return;
            wb.Activate(t);
            dragging = t;
            dragStart = e.GetPosition(strip);
            dragMoved = false;
        };
        b.PreviewMouseMove += (_, e) =>
        {
            if (dragging != t || e.LeftButton != MouseButtonState.Pressed) return;
            var p = e.GetPosition(strip);
            if (!dragMoved && Math.Abs(p.X - dragStart.X) < 6) return;
            dragMoved = true;
            // 鼠标所在位置对应的下标
            double x = 0;
            var to = wb.Tabs.Count - 1;
            for (var i = 0; i < strip.Children.Count; i++)
            {
                var w = ((FrameworkElement)strip.Children[i]).ActualWidth;
                if (p.X < x + w / 2) { to = i; break; }
                x += w;
            }
            var from = wb.Tabs.IndexOf(t);
            if (to > from) to = Math.Max(from, to - 1);
            if (to != from) wb.Move(t, to);
        };
        b.PreviewMouseLeftButtonUp += (_, _) => dragging = null;
        b.MouseDown += (_, e) =>
        {
            if (e.ChangedButton == MouseButton.Middle)
            {
                e.Handled = true;
                wb.Close(t);
            }
        };
        b.ContextMenu = K.Menu(new MenuSpec?[]
        {
            new(L.T("shell.closeTab"), () => wb.Close(t), "close", "Ctrl+W"),
            new(L.T("shell.closeOthers"), () => wb.CloseOthers(t), Enabled: wb.Tabs.Count > 1),
            new(L.T("win.tabs.closeRight"), () => wb.CloseRight(t), Enabled: wb.Tabs.IndexOf(t) < wb.Tabs.Count - 1),
            new(L.T("shell.closeAll"), wb.CloseAll),
            MenuSpec.Sep,
            new(L.T("win.tabs.copyTitle"), () => Clipboard2.SetText(t.Title), "copy"),
        });
        AutomationProperties2.SetName(b, t.Title);
        return b;
    }

    private static bool IsInside(DependencyObject? d, DependencyObject target)
    {
        while (d != null)
        {
            if (d == target) return true;
            d = VisualTreeHelper.GetParent(d);
        }
        return false;
    }

    private void ShowList()
    {
        var items = wb.Tabs.Select(t => (MenuSpec?)new MenuSpec(t.Title, () => wb.Activate(t), t.Icon, Checked: t == wb.Active)).ToList();
        if (items.Count == 0) items.Add(new MenuSpec(L.T("common.empty"), Enabled: false));
        K.ShowMenuBelow((FrameworkElement)((Grid)Child).Children[1], items);
    }
}
