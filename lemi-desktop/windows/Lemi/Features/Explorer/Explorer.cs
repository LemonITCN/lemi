using System.Collections.ObjectModel;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>对象树的一个节点：服务器 / 工作空间 / 连接文件夹 / 连接 / 通用对象树节点（/nav）/ 加载更多 / 提示</summary>
internal sealed class TreeNode
{
    public string Type = "";
    public string Key = "";
    public string Name = "";
    public string Icon = "dot";
    public string Detail = "";
    public string Badge = "";
    public string Comment = "";
    public int Depth;
    public bool Expandable;
    public bool Expanded;
    public bool Loading;
    public string? Error;
    public List<TreeNode>? Children;
    public TreeNode? Parent;
    public ServerInfo? Server;
    public WorkspaceInfo? Ws;
    public ConnInfo? Conn;
    public string Folder = "";
    public JObj? Nav;
    public string? Cursor;

    public string NavKind => Nav?.Str("kind") ?? "";
    public JObj Ref => Nav?.ObjOrEmpty("ref") ?? new JObj();
    public List<string> Actions => Nav?.Strs("actions") ?? new List<string>();
    public string RefDb => Ref.Str("db");
    public string RefTable => Ref.Str("table", Name);
    public string RefCatalog => Ref.Str("catalog");
}

/// <summary>
/// 左侧对象树（docs/desktop.md §9.2、docs/drivers.md §3）：服务器 → 工作空间 → 连接（按文件夹分组）→ /nav 懒加载的库、模式、表……
/// 搜索过滤、右键菜单按 actions 词表、双击执行默认动作、拖动连接改文件夹与拖动服务器排序、对象拖进编辑器插入名称、健康状态点。
/// </summary>
internal sealed class Explorer : Border
{
    private readonly MainWindow main;
    private readonly ListBox list = new();
    private readonly ObservableCollection<TreeNode> flat = new();
    private readonly List<TreeNode> roots = new();
    private readonly Field search = new("", "");
    private readonly HashSet<string> expanded;
    public TreeNode? Selected => list.SelectedItem as TreeNode;
    public readonly Observable SelectionChanged = new();

    public Explorer(MainWindow main)
    {
        this.main = main;
        SetResourceReference(BackgroundProperty, TK.Chrome);
        expanded = new HashSet<string>(UiState.Section("tree").Strs("expanded"));
        search.Placeholder = L.T("explorer.filter");
        search.Changed += _ => Ui.Coalesce(flat, Refresh);
        search.Escaped += () => search.Text = "";
        var head = K.Row(2,
            K.Margin(K.Semi(L.T("explorer.title"), 12, TK.Text2), 4, 0, 0, 0), K.Spacer(),
            K.IconButton("server", L.T("server.add"), () => ServerDialogs.Add(), 15),
            K.IconButton("plus", L.T("explorer.newConnection"), NewConnectionHere, 15),
            K.IconButton("refresh", L.T("common.refresh"), RefreshAll, 15),
            K.IconButton("collapse", L.T("win.explorer.collapseAll"), CollapseAll, 15));
        head.Height = 34;
        head.Margin = new Thickness(8, 0, 6, 0);
        search.Margin = new Thickness(8, 0, 8, 6);
        list.SetResourceReference(ListBox.ForegroundProperty, TK.Text);
        list.ItemsSource = flat;
        list.ItemTemplate = RowTemplate();
        list.ItemContainerStyle = ContainerStyle();
        VirtualizingPanel.SetIsVirtualizing(list, true);
        VirtualizingPanel.SetVirtualizationMode(list, VirtualizationMode.Recycling);
        ScrollViewer.SetHorizontalScrollBarVisibility(list, ScrollBarVisibility.Disabled);
        list.SelectionChanged += (_, _) => SelectionChanged.Notify();
        list.PreviewKeyDown += OnKey;
        list.AllowDrop = true;
        AutomationProperties2.SetName(list, L.T("explorer.title"));
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(head);
        Grid.SetRow(search, 1);
        g.Children.Add(search);
        Grid.SetRow(list, 2);
        g.Children.Add(list);
        Child = g;
        AppState.ServersChanged.Watch(this, () => Ui.Coalesce(roots, SyncServers));
        AppState.ConnsChanged.Watch(this, () => Ui.Coalesce(list, ReloadWorkspaces));
        AppState.HealthChanged.Watch(this, () => Ui.Coalesce(flat, Refresh));
        SyncServers();
    }

    // ================= 数据 =================

    private void SyncServers()
    {
        var old = roots.ToDictionary(r => r.Key);
        roots.Clear();
        foreach (var s in AppState.Servers)
        {
            var key = "s:" + s.Id;
            if (!old.TryGetValue(key, out var n)) n = new TreeNode { Type = "server", Key = key };
            n.Server = s;
            n.Name = s.DisplayLabel;
            n.Icon = s.IsLocal ? "monitor" : "server";
            n.Expandable = true;
            n.Detail = s.IsLocal ? "" : s.Url;
            n.Error = s.State is "error" or "offline" && s.Error.Length > 0 ? s.Error : null;
            if (!s.Connected)
            {
                n.Children = null;
                if (s.State == "auth_required") n.Expanded = false;
            }
            else if (n.Children == null || n.Children.Count == 0 || n.Children[0].Type != "ws" || n.Children.Count != s.Workspaces.Count) n.Children = null;
            roots.Add(n);
            // 记住的展开状态
            if (s.Connected && expanded.Contains(key) && !n.Expanded) Ui.Run(() => Expand(n, true));
        }
        Refresh();
    }

    /// <summary>连接清单变了（新建、编辑、删除连接）：已展开的空间重新取</summary>
    private void ReloadWorkspaces()
    {
        foreach (var s in roots)
        {
            if (s.Children == null) continue;
            foreach (var ws in s.Children.Where(x => x.Type == "ws" && x.Expanded && x.Ws != null))
            {
                var cached = AppState.CachedConns(ws.Ws!.Server.Id, ws.Ws.Id);
                if (cached == null) Ui.Run(() => LoadChildren(ws));
                else BuildWsChildren(ws, cached);
            }
        }
        Refresh();
    }

    private async Task Expand(TreeNode n, bool expand)
    {
        if (!n.Expandable) return;
        n.Expanded = expand;
        if (expand) expanded.Add(n.Key);
        else expanded.Remove(n.Key);
        SaveExpanded();
        if (expand && n.Children == null) await LoadChildren(n);
        Refresh();
    }

    /// <summary>展开节点（已经展开且载入过的不动）</summary>
    public Task ExpandNode(TreeNode n) => n.Expanded && n.Children != null ? Task.CompletedTask : Expand(n, true);

    public IReadOnlyList<TreeNode> Roots => roots;

    /// <summary>展开到某个连接并选中（打开本机 SQLite 文件后、自测）；expandConn 时连接本身也展开</summary>
    public async Task<TreeNode?> RevealConnection(string server, string ws, string connId, bool expandConn = true)
    {
        var s = roots.FirstOrDefault(r => r.Key == "s:" + server);
        if (s == null) return null;
        await ExpandNode(s);
        var w = s.Children?.FirstOrDefault(c => c.Key == $"w:{server}/{ws}");
        if (w == null) return null;
        await ExpandNode(w);
        var key = $"c:{server}/{connId}";
        TreeNode? Find() => w.Children?.SelectMany(x => x.Type == "folder" ? x.Children ?? new List<TreeNode>() : new List<TreeNode> { x }).FirstOrDefault(x => x.Key == key);
        var c = Find();
        if (c == null)
        {
            // 刚建的连接：空间的清单可能还没重新取
            await LoadChildren(w);
            c = Find();
        }
        if (c == null) return null;
        if (c.Parent is { Type: "folder" } f) await ExpandNode(f);
        if (expandConn) await ExpandNode(c);
        Refresh();
        list.SelectedItem = c;
        list.ScrollIntoView(c);
        return c;
    }

    private void SaveExpanded()
    {
        UiState.Section("tree")["expanded"] = Json.A(expanded.Take(500));
        UiState.Changed();
    }

    private async Task LoadChildren(TreeNode n)
    {
        n.Loading = true;
        n.Error = null;
        Refresh();
        try
        {
            switch (n.Type)
            {
                case "server":
                {
                    var s = n.Server!;
                    if (!s.Connected)
                    {
                        n.Children = new List<TreeNode>();
                        if (s.State == "auth_required") ServerDialogs.Login(s);
                        break;
                    }
                    n.Children = s.Workspaces.Select(w => new TreeNode
                    {
                        Type = "ws", Key = $"w:{s.Id}/{w.Id}", Name = w.Name, Icon = "folder", Expandable = true, Server = s, Ws = w, Parent = n, Depth = 1,
                    }).ToList();
                    foreach (var c in n.Children.Where(c => expanded.Contains(c.Key))) await Expand(c, true);
                    // 只有一个空间：默认展开
                    if (n.Children.Count == 1 && !expanded.Contains(n.Children[0].Key) && !UiState.Section("tree").Has("touched:" + n.Children[0].Key))
                        await Expand(n.Children[0], true);
                    break;
                }
                case "ws":
                {
                    var wc = await AppState.Connections(n.Ws!.Server.Id, n.Ws.Id);
                    BuildWsChildren(n, wc);
                    break;
                }
                case "folder":
                    break;
                case "conn":
                    n.Children = await NavChildren(n, new JArr(), null);
                    break;
                case "nav":
                    n.Children = await NavChildren(n, n.Nav!.ArrOrEmpty("path"), null);
                    break;
            }
            if (n.Children != null)
                foreach (var c in n.Children.Where(c => c.Expandable && expanded.Contains(c.Key) && c.Type is "conn" or "nav" or "folder").ToList())
                {
                    c.Expanded = true;
                    if (c.Children == null && c.Type != "folder") await LoadChildren(c);
                }
        }
        catch (Exception e)
        {
            n.Error = Errors.Text(e);
            n.Children = null;
            n.Expanded = false;
            var code = Errors.Code(e);
            if (n.Conn != null && code is "ssh_host_key_unknown" or "ssh_host_key_mismatch" && n.Conn.CanManage) ConnectionDialog.Open(n.Conn.Server, n.Conn.WorkspaceId, n.Conn);
        }
        finally
        {
            n.Loading = false;
            Refresh();
        }
    }

    private void BuildWsChildren(TreeNode ws, WsConns wc)
    {
        var old = (ws.Children ?? new List<TreeNode>()).SelectMany(c => c.Type == "folder" ? (c.Children ?? new List<TreeNode>()).Prepend(c) : new[] { c }).ToDictionary(c => c.Key);
        var list = new List<TreeNode>();
        var folders = wc.List.Select(c => c.Folder).Where(f => f.Length > 0).Distinct().OrderBy(f => f, StringComparer.CurrentCultureIgnoreCase).ToList();
        foreach (var f in folders)
        {
            var key = $"f:{ws.Ws!.Key}/{f}";
            if (!old.TryGetValue(key, out var fn)) fn = new TreeNode { Type = "folder", Key = key, Expanded = !UiState.Section("tree").Has("closed:" + key) };
            fn.Name = f;
            fn.Folder = f;
            fn.Icon = "folder";
            fn.Expandable = true;
            fn.Ws = ws.Ws;
            fn.Server = ws.Server;
            fn.Parent = ws;
            fn.Depth = ws.Depth + 1;
            fn.Children = wc.List.Where(c => c.Folder == f).OrderBy(c => c.Name, StringComparer.CurrentCultureIgnoreCase).Select(c => ConnNode(c, fn, old)).ToList();
            list.Add(fn);
        }
        list.AddRange(wc.List.Where(c => c.Folder.Length == 0).OrderBy(c => c.Name, StringComparer.CurrentCultureIgnoreCase).Select(c => ConnNode(c, ws, old)));
        if (list.Count == 0) list.Add(new TreeNode { Type = "msg", Key = ws.Key + "/empty", Name = L.T("explorer.empty"), Depth = ws.Depth + 1, Parent = ws, Ws = ws.Ws, Server = ws.Server });
        ws.Children = list;
    }

    private TreeNode ConnNode(ConnInfo c, TreeNode parent, Dictionary<string, TreeNode> old)
    {
        var key = $"c:{c.Server.Id}/{c.Id}";
        if (!old.TryGetValue(key, out var n)) n = new TreeNode { Type = "conn", Key = key };
        n.Conn = c;
        n.Server = c.Server;
        n.Ws = parent.Ws;
        n.Name = c.Name;
        n.Icon = c.Driver;
        n.Expandable = true;
        n.Parent = parent;
        n.Depth = parent.Depth + 1;
        return n;
    }

    private static string NavIcon(JObj nav)
    {
        var icon = nav.Str("icon");
        if (icon.Length > 0 && IconSet.Has(icon)) return icon;
        return nav.Str("kind") switch
        {
            "catalog" or "database" => "database",
            "folder" => "folder",
            "table" or "partition" => "table",
            "view" or "matview" => "view",
            "procedure" => "procedure",
            "function" => "function",
            "trigger" => "trigger",
            "event" => "event",
            "collection" => "table",
            "index" => "index",
            "key" => "key",
            "column" => "column",
            "user" or "role" => "user",
            _ => icon.Length > 0 ? icon : "dot",
        };
    }

    /// <summary>取 /nav 的一层（docs/drivers.md §3）；服务器还没有 /nav 时退回旧的 /databases、/objects</summary>
    private async Task<List<TreeNode>> NavChildren(TreeNode parent, JArr path, string? cursor)
    {
        var conn = parent.Conn ?? throw new CoreError("not_found", "");
        var q = Json.O("path", Json.Stringify(path), "limit", "500");
        if (parent.Type == "nav" && parent.RefCatalog.Length > 0) q["catalog"] = parent.RefCatalog;
        if (cursor != null) q["cursor"] = cursor;
        JObj r;
        try { r = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/nav", q); }
        catch (CoreError e) when (e.Status == 404 && e.Code is "not_found" or "http_404" && path.Count <= 2)
        {
            r = await LegacyNav(conn, path);
        }
        var nodes = new List<TreeNode>();
        foreach (var o in r.ArrOrEmpty("nodes").Objs())
        {
            var key = $"n:{conn.Server.Id}/{conn.Id}/{o.Str("key", Json.Stringify(o["path"]))}";
            nodes.Add(new TreeNode
            {
                Type = "nav", Key = key, Nav = o, Name = o.Str("name"), Icon = NavIcon(o), Expandable = o.Bool("expandable"), Detail = o.Str("detail"),
                Badge = o.Str("badge"), Comment = o.Str("comment"), Conn = conn, Server = conn.Server, Ws = parent.Ws, Parent = parent, Depth = parent.Depth + 1,
            });
        }
        var next = r.Str("next_cursor");
        if (next.Length > 0)
            nodes.Add(new TreeNode { Type = "more", Key = parent.Key + "/more:" + next, Name = L.T("win.explorer.loadMore"), Icon = "more", Cursor = next, Conn = conn, Parent = parent, Depth = parent.Depth + 1, Nav = new JObj { ["path"] = path } });
        if (nodes.Count == 0)
            nodes.Add(new TreeNode { Type = "msg", Key = parent.Key + "/empty", Name = L.T("common.empty"), Depth = parent.Depth + 1, Parent = parent });
        return nodes;
    }

    /// <summary>旧服务器（还没有 /nav）的关系库适配：库 → 分组文件夹 → 对象</summary>
    private static async Task<JObj> LegacyNav(ConnInfo conn, JArr path)
    {
        var s = conn.Server.Id;
        var nodes = new JArr();
        if (path.Count == 0)
        {
            var r = await Core.Get(s, $"/connections/{conn.Id}/databases");
            var def = conn.Params.Str("database");
            foreach (var d in r.ArrOrEmpty("databases").Objs())
            {
                var name = d.Str("name");
                if (def.Length > 0 && name != def) continue;
                nodes.Add(Json.O("key", name, "path", Json.A(name), "kind", "database", "name", name, "icon", "database", "expandable", true,
                    "detail", d.Has("size_bytes") ? Fmt.Bytes(d.Num("size_bytes")) : "", "open", "console",
                    "actions", Json.A("console", "new_table", "erd", "dump", "run_sql_file", "refresh"), "ref", Json.O("db", name)));
            }
            return Json.O("nodes", nodes);
        }
        var db = Json.AsString(path[0]);
        var objs = await Core.Get(s, $"/connections/{conn.Id}/databases/{Uri.EscapeDataString(db)}/objects");
        var groups = new[] { ("tables", "table", "explorer.tables"), ("views", "view", "explorer.views"), ("procedures", "procedure", "explorer.procedures"), ("functions", "function", "explorer.functions"), ("triggers", "trigger", "explorer.triggers"), ("events", "event", "explorer.events") };
        if (path.Count == 1)
        {
            foreach (var (key, kind, label) in groups)
            {
                var items = objs.ArrOrEmpty(key);
                if (items.Count == 0) continue;
                nodes.Add(Json.O("key", db + "/" + key, "path", Json.A(db, key), "kind", "folder", "name", L.T(label), "icon", "folder", "expandable", true,
                    "badge", items.Count.ToString(), "actions", Json.A("refresh"), "ref", Json.O("db", db)));
            }
            return Json.O("nodes", nodes);
        }
        var group = Json.AsString(path[1]);
        var g = groups.FirstOrDefault(x => x.Item1 == group);
        foreach (var o in objs.ArrOrEmpty(group).Objs())
        {
            var name = o.Str("name");
            var isTable = g.Item2 is "table" or "view";
            var actions = g.Item2 switch
            {
                "table" => Json.A("data", "console", "design", "ddl", "export", "import", "dump", "copy_name", "rename", "refresh", "truncate", "drop"),
                "view" => Json.A("data", "console", "ddl", "export", "dump", "copy_name", "drop"),
                _ => Json.A("ddl", "copy_name", "drop"),
            };
            nodes.Add(Json.O("key", db + "/" + group + "/" + name, "path", Json.A(db, group, name), "kind", g.Item2, "name", name, "icon", g.Item2, "expandable", false,
                "comment", o.Str("comment"), "detail", o.Has("rows") ? Fmt.Count(o.Num("rows")) : "", "open", isTable ? "data" : "ddl", "actions", actions,
                "ref", Json.O("db", db, "table", name, "type", g.Item2)));
        }
        return Json.O("nodes", nodes);
    }

    // ================= 展平与过滤 =================

    public void Refresh()
    {
        var q = search.Text.Trim().ToLowerInvariant();
        var sel = Selected?.Key;
        var outList = new List<TreeNode>();
        bool Matches(TreeNode n) => n.Name.ToLowerInvariant().Contains(q) || n.Comment.ToLowerInvariant().Contains(q);
        bool AnyMatch(TreeNode n) => Matches(n) || (n.Children?.Any(AnyMatch) ?? false);
        void Add(TreeNode n, int depth)
        {
            n.Depth = depth;
            if (q.Length > 0 && n.Type is not ("server" or "ws") && !AnyMatch(n) && !(n.Parent != null && Matches(n.Parent) && n.Parent.Type != "server")) return;
            outList.Add(n);
            if (n.Error != null && !n.Expanded)
                outList.Add(new TreeNode { Type = "msg", Key = n.Key + "/err", Name = n.Error, Icon = "error", Depth = depth + 1, Parent = n, Error = n.Error });
            if ((n.Expanded || q.Length > 0 && n.Children != null && n.Type is not "server") && n.Children != null)
                foreach (var c in n.Children) Add(c, depth + 1);
        }
        foreach (var r in roots) Add(r, 0);
        // 尽量少动 ObservableCollection（虚拟化列表不闪）
        var same = outList.Count == flat.Count && !outList.Where((t, i) => !ReferenceEquals(t, flat[i])).Any();
        if (!same)
        {
            flat.Clear();
            foreach (var n in outList) flat.Add(n);
        }
        else
        {
            foreach (var c in VisibleRows()) c.Render();
        }
        if (sel != null && Selected?.Key != sel) list.SelectedItem = flat.FirstOrDefault(n => n.Key == sel);
    }

    private IEnumerable<TreeRow> VisibleRows()
    {
        for (var i = 0; i < flat.Count; i++)
            if (list.ItemContainerGenerator.ContainerFromIndex(i) is ListBoxItem item && FindRow(item) is { } row) yield return row;
    }

    private static TreeRow? FindRow(DependencyObject d)
    {
        if (d is TreeRow r) return r;
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(d); i++)
            if (FindRow(VisualTreeHelper.GetChild(d, i)) is { } x) return x;
        return null;
    }

    private void RefreshAll()
    {
        foreach (var s in AppState.Servers) AppState.InvalidateServer(s.Id);
        foreach (var r in roots)
        {
            r.Children = null;
            if (r.Expanded) Ui.Run(() => LoadChildren(r));
        }
        Ui.Run(AppState.RefreshServers);
    }

    private void CollapseAll()
    {
        expanded.Clear();
        SaveExpanded();
        void Walk(TreeNode n)
        {
            n.Expanded = false;
            if (n.Children != null) foreach (var c in n.Children) Walk(c);
        }
        foreach (var r in roots) Walk(r);
        Refresh();
    }

    public void ReloadNode(TreeNode n)
    {
        n.Children = null;
        if (n.Type == "ws" && n.Ws != null) AppState.InvalidateConns(n.Ws.Server.Id, n.Ws.Id);
        n.Expanded = true;
        expanded.Add(n.Key);
        Ui.Run(() => LoadChildren(n));
    }

    /// <summary>某个连接下的节点重新加载（DDL 执行后、导入后）</summary>
    public void ReloadConnection(string server, string connId, string? db = null)
    {
        foreach (var n in AllNodes().Where(n => n.Conn?.Id == connId && n.Server?.Id == server && (n.Type == "conn" && db == null || n.Type == "nav" && db != null && n.NavKind is "database" && n.RefDb == db)).ToList())
            if (n.Expanded) ReloadNode(n);
            else n.Children = null;
    }

    private IEnumerable<TreeNode> AllNodes()
    {
        var stack = new Stack<TreeNode>(roots);
        while (stack.Count > 0)
        {
            var n = stack.Pop();
            yield return n;
            if (n.Children != null) foreach (var c in n.Children) stack.Push(c);
        }
    }

    // ================= 交互 =================

    private void OnKey(object sender, KeyEventArgs e)
    {
        var n = Selected;
        if (n == null) return;
        switch (e.Key)
        {
            case Key.Right when n.Expandable && !n.Expanded:
                e.Handled = true;
                Ui.Run(() => Expand(n, true));
                break;
            case Key.Left when n.Expanded:
                e.Handled = true;
                Ui.Run(() => Expand(n, false));
                break;
            case Key.Left when n.Parent != null:
                e.Handled = true;
                list.SelectedItem = n.Parent;
                list.ScrollIntoView(n.Parent);
                break;
            case Key.Enter:
                e.Handled = true;
                Activate(n);
                break;
            case Key.Apps:
                e.Handled = true;
                if (list.ItemContainerGenerator.ContainerFromItem(n) is FrameworkElement fe)
                {
                    var m = MenuFor(n);
                    m.PlacementTarget = fe;
                    m.Placement = System.Windows.Controls.Primitives.PlacementMode.Bottom;
                    m.IsOpen = true;
                }
                break;
            case Key.F5:
                e.Handled = true;
                ReloadNode(n);
                break;
        }
    }

    public void Toggle(TreeNode n) => Ui.Run(() => Expand(n, !n.Expanded));

    /// <summary>双击 / 回车：执行默认动作（nav.open），没有时展开收起</summary>
    public void Activate(TreeNode n)
    {
        switch (n.Type)
        {
            case "server" when n.Server is { State: "auth_required" } s:
                ServerDialogs.Login(s);
                return;
            case "nav" when n.Nav!.Str("open").Length > 0:
                TreeActions.Run(this, n, n.Nav!.Str("open"));
                return;
            case "more":
                Ui.Run(() => LoadMore(n));
                return;
        }
        if (n.Expandable) Toggle(n);
    }

    private async Task LoadMore(TreeNode more)
    {
        var parent = more.Parent;
        if (parent?.Children == null) return;
        more.Loading = true;
        Refresh();
        try
        {
            var nodes = await NavChildren(parent, more.Nav!.ArrOrEmpty("path"), more.Cursor);
            var i = parent.Children.IndexOf(more);
            parent.Children.RemoveAt(i);
            parent.Children.InsertRange(i, nodes.Where(x => x.Type != "msg"));
        }
        catch (Exception e) { Toast.Error(e); }
        Refresh();
    }

    public ContextMenu MenuFor(TreeNode n) => K.Menu(TreeActions.Menu(this, n));

    /// <summary>当前选中节点所在的连接与库（Ctrl+T 新控制台、窗口标题）</summary>
    public (ConnInfo? Conn, string Db, string Catalog) Context()
    {
        var n = Selected;
        if (n == null) return (null, "", "");
        var db = "";
        var catalog = "";
        for (var x = n; x != null; x = x.Parent)
        {
            if (x.Type == "nav" && db.Length == 0 && x.RefDb.Length > 0) db = x.RefDb;
            if (x.Type == "nav" && catalog.Length == 0 && x.RefCatalog.Length > 0) catalog = x.RefCatalog;
        }
        return (n.Conn, db, catalog);
    }

    public (ServerInfo? Server, WorkspaceInfo? Ws) ContextWorkspace()
    {
        var n = Selected;
        for (var x = n; x != null; x = x.Parent)
            if (x.Ws != null) return (x.Ws.Server, x.Ws);
        return (n?.Server, null);
    }

    private void NewConnectionHere()
    {
        var (s, ws) = ContextWorkspace();
        s ??= AppState.Local;
        if (s == null) return;
        ws ??= s.Workspaces.FirstOrDefault(w => w.AtLeast("admin")) ?? s.Workspaces.FirstOrDefault();
        if (ws == null) return;
        ConnectionDialog.Open(s, ws.Id, null);
    }

    // ================= 行视图 =================

    private DataTemplate RowTemplate()
    {
        var f = new FrameworkElementFactory(typeof(TreeRow));
        var t = new DataTemplate { VisualTree = f };
        t.Seal();
        return t;
    }

    private Style ContainerStyle()
    {
        var s = new Style(typeof(ListBoxItem), Application.Current?.TryFindResource(typeof(ListBoxItem)) as Style);
        s.Setters.Add(new EventSetter(Control.MouseDoubleClickEvent, new MouseButtonEventHandler((o, e) =>
        {
            if (((ListBoxItem)o).DataContext is TreeNode n && e.ChangedButton == MouseButton.Left)
            {
                e.Handled = true;
                Activate(n);
            }
        })));
        s.Setters.Add(new EventSetter(PreviewMouseRightButtonDownEvent, new MouseButtonEventHandler((o, _) => ((ListBoxItem)o).IsSelected = true)));
        return s;
    }

    /// <summary>树的一行（虚拟化列表回收复用：DataContext 变了就重画）</summary>
    internal sealed class TreeRow : Border
    {
        private TreeNode? node;
        private Point downAt;
        private bool down;

        public TreeRow()
        {
            Height = 24;
            Background = Brushes.Transparent;
            DataContextChanged += (_, _) => Render();
            AllowDrop = true;
        }

        private Explorer? Owner
        {
            get
            {
                DependencyObject? d = this;
                while (d != null)
                {
                    if (d is Explorer e) return e;
                    d = VisualTreeHelper.GetParent(d);
                }
                return null;
            }
        }

        public void Render()
        {
            node = DataContext as TreeNode;
            if (node == null)
            {
                Child = null;
                return;
            }
            var n = node;
            var indent = n.Depth * 14 + 4;
            UIElement chevron = n.Expandable
                ? K.Icon(n.Expanded ? "chevron-down" : "chevron-right", 12, TK.Text3)
                : new Border { Width = 12 };
            if (n.Loading) chevron = K.Spin(11);
            var chevronHost = new Border { Child = chevron, Width = 16, Background = Brushes.Transparent, Cursor = Cursors.Arrow };
            chevronHost.MouseLeftButtonDown += (_, e) =>
            {
                if (!n.Expandable) return;
                e.Handled = true;
                Owner?.Toggle(n);
            };
            var items = new List<UIElement?> { chevronHost };
            switch (n.Type)
            {
                case "server":
                {
                    var s = n.Server!;
                    var color = s.State switch { "connected" => Theme.Success, "connecting" or "offline" or "auth_required" => Theme.Warning, "error" => Theme.Danger, _ => Theme.Text3 };
                    items.Add(K.Icon(n.Icon, 15, TK.Text2));
                    items.Add(K.Grow(K.Text(n.Name, 12, TK.Text, FontWeights.SemiBold)));
                    if (s.IsLocal && AppState.Service.Bool("enabled")) items.Add(K.Tip(K.Icon("globe", 12, TK.Accent), L.T("service.enabled")));
                    if (s.State == "auth_required") items.Add(K.Badge(L.T("server.state.auth_required"), TK.Warning, TK.WarningSoft));
                    items.Add(K.Tip(K.Dot(color, 7), L.T("server.state." + s.State)));
                    break;
                }
                case "ws":
                    items.Add(K.Icon("folder", 15, TK.Text3));
                    items.Add(K.Grow(K.Text(n.Name, 12, TK.Text, FontWeights.Medium)));
                    if (n.Ws!.MyRole.Length > 0) items.Add(K.Faint(L.T("settings.roles." + n.Ws.MyRole), 11));
                    break;
                case "folder":
                    items.Add(K.Icon("folder", 15, TK.Text3));
                    items.Add(K.Grow(K.Text(n.Name, 12, TK.Text, FontWeights.Medium)));
                    items.Add(K.Faint((n.Children?.Count ?? 0).ToString(), 11));
                    break;
                case "conn":
                {
                    var c = n.Conn!;
                    var bar = new Border { Width = 3, Height = 14, CornerRadius = new CornerRadius(1.5), VerticalAlignment = VerticalAlignment.Center };
                    if (c.Color.Length > 0) bar.Background = Theme.BrushOf(Colors2.Parse(c.Color));
                    else bar.SetResourceReference(Border.BackgroundProperty, TK.Border);
                    items.Add(bar);
                    items.Add(K.Icon(IconSet.Has(c.Driver) ? c.Driver : c.DriverInfo?.FileBased == true ? "file" : "server", 15, TK.Text2));
                    items.Add(K.Grow(K.Text(n.Name, 12, TK.Text)));
                    if (c.Env.Length > 0)
                        items.Add(K.Badge(L.T("explorer.env." + c.Env), c.Env == "prod" ? TK.Danger : c.Env == "test" ? TK.Warning : TK.Success,
                            c.Env == "prod" ? TK.DangerSoft : c.Env == "test" ? TK.WarningSoft : TK.Hover));
                    if (c.LocalOnly) items.Add(K.Tip(K.Badge(L.T("conn.local_only"), TK.Text2, TK.Hover), L.T("conn.local_only_help")));
                    if (c.ReadOnly || c.Access == "read") items.Add(K.Tip(K.Icon("lock", 12, TK.Text3), L.T("table.readOnly")));
                    if (AppState.Health.TryGetValue(c.Id, out var h)) items.Add(K.Tip(K.Dot(Theme.Health(h), 7), L.TOr("health.status." + h, "health.status.unknown")));
                    break;
                }
                case "nav":
                    items.Add(K.Icon(n.Icon, 14, TK.Text2));
                    items.Add(K.Grow(K.Text(n.Name, 12, n.NavKind is "folder" ? TK.Text2 : TK.Text)));
                    if (n.Badge.Length > 0) items.Add(K.Faint(n.Badge, 11));
                    if (n.Detail.Length > 0) items.Add(K.Faint(n.Detail, 11));
                    else if (n.Comment.Length > 0)
                    {
                        var cm = K.Faint(n.Comment, 11);
                        cm.MaxWidth = 140;
                        items.Add(cm);
                    }
                    break;
                case "more":
                    items.Add(K.Icon("more", 14, TK.Accent));
                    items.Add(K.Grow(K.Text(n.Name, 12, TK.Accent)));
                    break;
                default:
                    if (n.Error != null) items.Add(K.Icon("error", 13, TK.Danger));
                    items.Add(K.Grow(K.Text(n.Name, 11.5, n.Error != null ? TK.Danger : TK.Text3)));
                    break;
            }
            var row = K.Row(5, items);
            row.Margin = new Thickness(indent, 0, 8, 0);
            Child = row;
            var tip = n.Type switch
            {
                "nav" => n.Comment.Length > 0 ? $"{n.Name}\n{n.Comment}" : null,
                "server" => n.Server!.Error.Length > 0 ? n.Server.Error : n.Server.Url.Length > 0 ? n.Server.Url : null,
                "conn" => n.Conn!.Notes.Length > 0 ? n.Conn.Notes : null,
                _ => n.Error,
            };
            ToolTip = tip == null ? null : new TextBlock { Text = tip, TextWrapping = TextWrapping.Wrap, MaxWidth = 380 };
            ContextMenu = null;
            AutomationProperties2.SetName(this, n.Name);
        }

        protected override void OnContextMenuOpening(ContextMenuEventArgs e)
        {
            base.OnContextMenuOpening(e);
            if (node == null || Owner is not { } o || node.Type is "msg" or "more")
            {
                e.Handled = true;
                return;
            }
            ContextMenu = o.MenuFor(node);
        }

        protected override void OnPreviewMouseLeftButtonDown(MouseButtonEventArgs e)
        {
            base.OnPreviewMouseLeftButtonDown(e);
            down = true;
            downAt = e.GetPosition(this);
        }

        protected override void OnPreviewMouseLeftButtonUp(MouseButtonEventArgs e)
        {
            base.OnPreviewMouseLeftButtonUp(e);
            down = false;
        }

        protected override void OnMouseMove(MouseEventArgs e)
        {
            base.OnMouseMove(e);
            if (!down || e.LeftButton != MouseButtonState.Pressed || node == null) return;
            var p = e.GetPosition(this);
            if (Math.Abs(p.X - downAt.X) < 6 && Math.Abs(p.Y - downAt.Y) < 6) return;
            down = false;
            var data = new DataObject();
            data.SetData("lemi/tree-node", node.Key);
            var text = node.Type == "nav" ? node.Name : node.Type == "conn" ? node.Conn!.Name : null;
            if (text != null) data.SetData(DataFormats.UnicodeText, text);
            dragged = node;
            try { DragDrop.DoDragDrop(this, data, DragDropEffects.Copy | DragDropEffects.Move); }
            finally { dragged = null; }
        }

        private static TreeNode? dragged;

        protected override void OnDragOver(DragEventArgs e)
        {
            base.OnDragOver(e);
            e.Effects = CanDrop(dragged, node) ? DragDropEffects.Move : DragDropEffects.None;
            SetResourceReference(BackgroundProperty, e.Effects == DragDropEffects.None ? TK.Hover : TK.AccentSoft);
            e.Handled = true;
        }

        protected override void OnDragLeave(DragEventArgs e)
        {
            base.OnDragLeave(e);
            Background = Brushes.Transparent;
        }

        protected override void OnDrop(DragEventArgs e)
        {
            base.OnDrop(e);
            Background = Brushes.Transparent;
            var src = dragged;
            var dst = node;
            if (!CanDrop(src, dst) || src == null || dst == null) return;
            e.Handled = true;
            if (src.Type == "server") Ui.Run(() => ServerDialogs.Reorder(src.Server!, dst.Server!));
            else if (src.Type == "conn") Ui.Run(() => ConnectionDialog.MoveToFolder(src.Conn!, dst.Type == "folder" ? dst.Folder : ""));
        }

        private static bool CanDrop(TreeNode? src, TreeNode? dst)
        {
            if (src == null || dst == null || src == dst) return false;
            if (src.Type == "server") return dst.Type == "server";
            if (src.Type == "conn" && src.Conn!.CanManage)
                return dst.Type is "folder" or "ws" && dst.Ws?.Key == src.Ws?.Key && (dst.Type == "ws" ? src.Conn.Folder.Length > 0 : dst.Folder != src.Conn.Folder);
            return false;
        }
    }
}

/// <summary>格式化：大小、行数、时间</summary>
internal static class Fmt
{
    public static string Bytes(double n)
    {
        if (n <= 0) return "";
        string[] u = { "B", "KB", "MB", "GB", "TB" };
        var i = 0;
        while (n >= 1024 && i < u.Length - 1) { n /= 1024; i++; }
        return (i == 0 ? n.ToString("0") : n.ToString(n < 10 ? "0.0" : "0")) + " " + u[i];
    }

    public static string Count(double n)
    {
        if (n < 10000) return n.ToString("0");
        if (L.IsZh) return n >= 1e8 ? (n / 1e8).ToString("0.#") + " 亿" : (n / 1e4).ToString("0.#") + " 万";
        return n >= 1e6 ? (n / 1e6).ToString("0.#") + "M" : (n / 1e3).ToString("0.#") + "K";
    }

    public static string Ms(double ms) => ms < 1000 ? $"{ms:0} ms" : $"{ms / 1000:0.0} s";

    public static string Time(double unixMs)
    {
        if (unixMs <= 0) return "";
        var t = DateTimeOffset.FromUnixTimeMilliseconds((long)unixMs).ToLocalTime();
        return t.ToString(t.Date == DateTime.Today ? "HH:mm:ss" : "yyyy-MM-dd HH:mm");
    }

    public static string Relative(double unixMs)
    {
        if (unixMs <= 0) return "";
        var d = DateTimeOffset.UtcNow - DateTimeOffset.FromUnixTimeMilliseconds((long)unixMs);
        if (d.TotalMinutes < 1) return L.T("win.time.justNow");
        if (d.TotalHours < 1) return L.T("win.time.minutes", "n", (int)d.TotalMinutes);
        if (d.TotalDays < 1) return L.T("win.time.hours", "n", (int)d.TotalHours);
        if (d.TotalDays < 30) return L.T("win.time.days", "n", (int)d.TotalDays);
        return Time(unixMs);
    }
}
