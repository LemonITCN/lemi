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
    /// <summary>显示名（驱动的 Label、分组文件夹的本地化名称）；空时显示 Name</summary>
    public string Label = "";
    /// <summary>取 Children 时传给服务端的名称过滤（非关系库的非根层，docs/drivers.md §3 filter）</summary>
    public string LevelFilter = "";

    public string DisplayName => Label.Length > 0 ? Label : Name;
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
/// 名称过滤：关系库在本地过滤；非关系库的非根层把过滤条件（防抖 300 毫秒）传给 /nav（Redis 为键模式），换了条件时已展开的层按新条件重新取。
/// 服务端已经带来下一层（children）的节点不再为这一层发请求，这样的分组文件夹默认展开（用户收起过的记住不再展开，同网页版）；
/// 「加载更多」把下一页并进这一层（同键的文件夹合并对象数）。
/// </summary>
internal sealed class Explorer : Border
{
    private readonly MainWindow main;
    private readonly ListBox list = new();
    private readonly ObservableCollection<TreeNode> flat = new();
    private readonly List<TreeNode> roots = new();
    private readonly Field search = new("", "");
    private readonly HashSet<string> expanded;
    /// <summary>默认展开（带着下一层的分组文件夹）但用户收起过的节点</summary>
    private readonly HashSet<string> collapsed;
    /// <summary>传给服务端的名称过滤（防抖后的过滤框内容，只用于非关系库的非根层）</summary>
    private string navFilter = "";
    private System.Windows.Threading.DispatcherTimer? filterTimer;
    public TreeNode? Selected => list.SelectedItem as TreeNode;
    public readonly Observable SelectionChanged = new();

    public Explorer(MainWindow main)
    {
        this.main = main;
        SetResourceReference(BackgroundProperty, TK.Chrome);
        expanded = new HashSet<string>(UiState.Section("tree").Strs("expanded"));
        collapsed = new HashSet<string>(UiState.Section("tree").Strs("collapsed"));
        search.Placeholder = L.T("explorer.filter");
        search.Changed += _ =>
        {
            Ui.Coalesce(flat, Refresh);
            filterTimer?.Stop();
            filterTimer = Ui.After(300, ApplyNavFilter);
        };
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
        if (expand)
        {
            expanded.Add(n.Key);
            collapsed.Remove(n.Key);
        }
        else
        {
            expanded.Remove(n.Key);
            if (DefaultExpanded(n)) collapsed.Add(n.Key);
        }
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
        UiState.Section("tree")["collapsed"] = Json.A(collapsed.Take(500));
        UiState.Changed();
    }

    /// <summary>默认展开的节点：服务端带来了下一层（children）的分组文件夹（同网页版 lib/nav.ts 的 defaultExpanded）</summary>
    private static bool DefaultExpanded(TreeNode n) => n.Type == "nav" && n.NavKind == "folder" && n.Nav?.Arr("children") != null;

    /// <summary>该展开的节点：展开过的，或默认展开而没被收起的</summary>
    private bool WantExpanded(TreeNode n) => expanded.Contains(n.Key) || DefaultExpanded(n) && !collapsed.Contains(n.Key);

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
                    n.Children = await NavChildren(n, new JArr(), null, "");
                    n.LevelFilter = "";
                    break;
                case "nav":
                {
                    // 非关系库的非根层按当前的名称过滤取（服务端过滤，Redis 为键模式）
                    var filter = ServerFiltered(n) ? navFilter : "";
                    n.Children = await NavChildren(n, n.Nav!.ArrOrEmpty("path"), null, filter);
                    n.LevelFilter = filter;
                    break;
                }
            }
            await RestoreExpanded(n);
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
        // 取的过程中过滤条件又变了：按新条件重新取（收起的下次展开时再取）
        if (ServerFiltered(n) && n.Children != null && n.LevelFilter != navFilter)
        {
            if (n.Expanded) await LoadChildren(n);
            else n.Children = null;
        }
    }

    /// <summary>
    /// 记住的展开状态：下一层里展开过的节点接着展开，带着下一层的分组文件夹默认展开（用户收起过的除外）；
    /// 服务端已经带来下一层（children）的直接往下走，不再发请求
    /// </summary>
    private async Task RestoreExpanded(TreeNode n)
    {
        if (n.Children == null) return;
        foreach (var c in n.Children.Where(c => c.Expandable && WantExpanded(c) && c.Type is "conn" or "nav" or "folder").ToList())
        {
            c.Expanded = true;
            if (c.Children == null)
            {
                if (c.Type != "folder") await LoadChildren(c);
            }
            else await RestoreExpanded(c);
        }
    }

    // ================= 名称过滤（非关系库由服务端过滤） =================

    /// <summary>这个节点的下一层由服务端按名称过滤：非关系库连接的非根层（docs/drivers.md §3 filter）</summary>
    private static bool ServerFiltered(TreeNode n) => n.Type == "nav" && n.Conn != null && !NavRules.Relational(n.Conn) && n.Nav!.ArrOrEmpty("path").Count > 0;

    /// <summary>过滤框停顿 300 毫秒后：按别的条件取的层重新取（展开着的立即取，收起的清掉、下次展开时再取）</summary>
    private void ApplyNavFilter()
    {
        var f = search.Text.Trim();
        if (f == navFilter) return;
        navFilter = f;
        void Walk(TreeNode n)
        {
            if (n.Children == null) return;
            if (ServerFiltered(n) && n.LevelFilter != navFilter)
            {
                if (n.Expanded) Ui.Run(() => LoadChildren(n));
                else n.Children = null;
                return;
            }
            foreach (var c in n.Children.ToList()) Walk(c);
        }
        foreach (var r in roots) Walk(r);
        Refresh();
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

    /// <summary>
    /// 取 /nav 的一层（docs/drivers.md §3）；filter 为传给服务端的名称过滤（非关系库的非根层）。服务器还没有 /nav 时退回旧的 /databases、/objects
    /// </summary>
    private async Task<List<TreeNode>> NavChildren(TreeNode parent, JArr path, string? cursor, string filter)
    {
        var conn = parent.Conn ?? throw new CoreError("not_found", "");
        var q = Json.O("path", Json.Stringify(path), "limit", "500");
        if (parent.Type == "nav" && parent.RefCatalog.Length > 0) q["catalog"] = parent.RefCatalog;
        if (cursor != null) q["cursor"] = cursor;
        if (filter.Length > 0) q["filter"] = filter;
        JObj r;
        try { r = await Core.Get(conn.Server.Id, $"/connections/{conn.Id}/nav", q); }
        catch (CoreError e) when (e.Status == 404 && e.Code is "not_found" or "http_404" && path.Count <= 2)
        {
            r = await LegacyNav(conn, path);
        }
        var nodes = r.ArrOrEmpty("nodes").Objs().Select(o => NavNode(o, conn, parent, filter)).ToList();
        var next = r.Str("next_cursor");
        if (next.Length > 0)
            nodes.Add(new TreeNode
            {
                Type = "more", Key = parent.Key + "/more:" + next, Name = L.T("win.explorer.loadMore"), Icon = "more", Cursor = next, Conn = conn, Parent = parent,
                Depth = parent.Depth + 1, Nav = new JObj { ["path"] = path }, LevelFilter = filter,
            });
        if (nodes.Count == 0) nodes.Add(EmptyNode(parent));
        return nodes;
    }

    /// <summary>/nav 的一个节点；带着下一层（children）时一起建好，展开时不再请求</summary>
    private TreeNode NavNode(JObj o, ConnInfo conn, TreeNode parent, string filter)
    {
        var n = new TreeNode
        {
            Type = "nav", Key = $"n:{conn.Server.Id}/{conn.Id}/{o.Str("key", Json.Stringify(o["path"]))}", Nav = o, Name = o.Str("name"), Label = NavRules.Label(conn, o),
            Icon = NavRules.Icon(o), Expandable = o.Bool("expandable"), Detail = o.Str("detail"), Badge = o.Str("badge"), Comment = o.Str("comment"),
            Conn = conn, Server = conn.Server, Ws = parent.Ws, Parent = parent, Depth = parent.Depth + 1,
        };
        if (n.Expandable && o.Arr("children") is { } kids)
        {
            n.Children = kids.Objs().Select(k => NavNode(k, conn, n, filter)).ToList();
            if (n.Children.Count == 0) n.Children.Add(EmptyNode(n));
            n.LevelFilter = filter;
        }
        return n;
    }

    private static TreeNode EmptyNode(TreeNode parent) =>
        new() { Type = "msg", Key = parent.Key + "/empty", Name = L.T("common.empty"), Depth = parent.Depth + 1, Parent = parent };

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
        var raw = search.Text.Trim();
        var q = raw.ToLowerInvariant();
        var sel = Selected?.Key;
        var outList = new List<TreeNode>();
        bool NameMatch(TreeNode n) => n.Name.ToLowerInvariant().Contains(q) || n.Label.ToLowerInvariant().Contains(q) || n.Comment.ToLowerInvariant().Contains(q);
        // 非关系库：服务端已按当前条件过滤过的层整层算匹配；库与分组文件夹（容器）不按名称过滤
        bool NonRel(TreeNode n) => n.Type is "nav" or "more" or "msg" && n.Parent?.Conn is { } c && !NavRules.Relational(c);
        bool ServerMatched(TreeNode n) => n.Parent is { } p && p.LevelFilter.Length > 0 && p.LevelFilter == raw;
        bool Container(TreeNode n) => n.Type == "nav" && NavRules.ContainerKinds.Contains(n.NavKind);
        bool Matches(TreeNode n) => NonRel(n) ? n.Type == "nav" && (ServerMatched(n) || !Container(n) && NameMatch(n)) : NameMatch(n);
        bool AnyMatch(TreeNode n) => Matches(n) || (n.Children?.Any(AnyMatch) ?? false);
        void Add(TreeNode n, int depth)
        {
            n.Depth = depth;
            var shown = q.Length == 0 || n.Type is "server" or "ws" || NonRel(n) && (Container(n) || ServerMatched(n)) || AnyMatch(n)
                        || n.Parent != null && Matches(n.Parent) && n.Parent.Type != "server";
            if (!shown) return;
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
        collapsed.Clear();
        void Walk(TreeNode n)
        {
            n.Expanded = false;
            // 默认展开的分组文件夹也算收起过：下次加载时不再自动展开
            if (DefaultExpanded(n)) collapsed.Add(n.Key);
            if (n.Children != null) foreach (var c in n.Children) Walk(c);
        }
        foreach (var r in roots) Walk(r);
        SaveExpanded();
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

    /// <summary>
    /// 刷新连接下指定的几层（同网页版 conns.refreshNav）：paths 是每一层的父节点在 /nav 里的 path。只刷已经加载过的层：
    /// 展开着的立即重新取（沿用这一层的过滤条件），收起的清掉、下次展开再取
    /// </summary>
    public void ReloadNavLevels(string server, string connId, IEnumerable<IReadOnlyList<string>> paths)
    {
        var keys = new HashSet<string>(paths.Select(p => string.Join("\u0001", p)), StringComparer.Ordinal);
        foreach (var n in AllNodes().Where(n => n.Type == "nav" && n.Children != null && n.Conn?.Id == connId && n.Server?.Id == server).ToList())
        {
            if (!keys.Contains(string.Join("\u0001", n.Nav?.Strs("path") ?? new List<string>()))) continue;
            if (n.Expanded) ReloadNode(n);
            else n.Children = null;
        }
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

    /// <summary>
    /// 「加载更多」：取这一层的下一页（沿用这一层的过滤条件）并进来。同一个键的节点只留一个；分页扫描的文件夹（Redis 键前缀）会在后面的页里
    /// 再次出现，它的对象数按各页累加：还有下一页时写成「N+」，扫描完毕后为准确的数（网页版 mergeNodes）。
    /// </summary>
    private async Task LoadMore(TreeNode more)
    {
        var parent = more.Parent;
        if (parent?.Children == null || more.Loading) return;
        more.Loading = true;
        Refresh();
        try
        {
            var nodes = await NavChildren(parent, more.Nav!.ArrOrEmpty("path"), more.Cursor, more.LevelFilter);
            var i = parent.Children.IndexOf(more);
            // 期间这一层被重新取过（换了过滤条件、刷新）：丢弃这一页
            if (i < 0) return;
            parent.Children.RemoveAt(i);
            var hasMore = nodes.Any(x => x.Type == "more");
            var byKey = new Dictionary<string, TreeNode>(StringComparer.Ordinal);
            foreach (var x in parent.Children) byKey[x.Key] = x;
            var add = new List<TreeNode>();
            foreach (var x in nodes)
            {
                if (x.Type == "msg") continue;
                if (x.Type != "nav" || !byKey.TryGetValue(x.Key, out var old))
                {
                    byKey[x.Key] = x;
                    add.Add(x);
                    continue;
                }
                if (old.NavKind != "folder" || x.NavKind != "folder") continue;
                if (NavRules.FolderCount(old.Nav!) is not { } a || NavRules.FolderCount(x.Nav!) is not { } b) continue;
                if (hasMore)
                {
                    old.Nav!.Remove("count");
                    old.Nav["detail"] = (a + b) + "+";
                }
                else
                {
                    old.Nav!["count"] = a + b;
                    old.Nav["detail"] = "";
                }
                old.Detail = old.Nav.Str("detail");
            }
            parent.Children.InsertRange(Math.Min(i, parent.Children.Count), add);
        }
        catch (Exception e) { Toast.Error(e); }
        finally { more.Loading = false; }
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
                {
                    var nav = n.Nav!;
                    // 系统库 / 系统对象淡色显示
                    var faint = n.NavKind is "folder" || nav.Bool("system");
                    items.Add(K.Icon(n.Icon, n.NavKind is "database" or "catalog" ? 15 : 14, TK.Text2));
                    items.Add(K.Grow(K.Text(n.DisplayName, 12, faint ? TK.Text2 : TK.Text)));
                    if (!n.Expandable && n.Comment.Length > 0)
                    {
                        var cm = K.Faint(n.Comment, 11);
                        cm.MaxWidth = 140;
                        items.Add(cm);
                    }
                    // 灰色附注：分组为对象数，库为大小，其余为服务端给的附注（例如函数的参数、键的数量）
                    var meta = NavRules.MetaText(nav);
                    if (meta.Length > 0)
                    {
                        var mt = K.Faint(meta, 11);
                        mt.MaxWidth = 170;
                        items.Add(mt);
                    }
                    if (n.Badge.Length > 0) items.Add(NavBadge(n.Badge));
                    break;
                }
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
                "nav" => NavTip(n),
                "server" => n.Server!.Error.Length > 0 ? n.Server.Error : n.Server.Url.Length > 0 ? n.Server.Url : null,
                "conn" => n.Conn!.Notes.Length > 0 ? n.Conn.Notes : null,
                _ => n.Error,
            };
            ToolTip = tip == null ? null : new TextBlock { Text = tip, TextWrapping = TextWrapping.Wrap, MaxWidth = 380 };
            ContextMenu = null;
            AutomationProperties2.SetName(this, n.DisplayName);
        }

        /// <summary>节点的悬停提示：完整的名称、附注（函数的参数等）与注释（行里放不下时看全）</summary>
        private static string? NavTip(TreeNode n)
        {
            var lines = new List<string>();
            if (n.Detail.Length > 0 && n.NavKind != "folder") lines.Add(n.Detail);
            if (n.Comment.Length > 0) lines.Add(n.Comment);
            if (lines.Count == 0 && n.DisplayName == n.Name) return null;
            lines.Insert(0, n.Name);
            return string.Join("\n", lines);
        }

        /// <summary>右侧小标（Redis 键类型、PG 分区数、ES 健康状态）</summary>
        private static Border NavBadge(string text)
        {
            var b = new Border
            {
                CornerRadius = new CornerRadius(7), Padding = new Thickness(5, 0, 5, 0), Height = 15, VerticalAlignment = VerticalAlignment.Center,
                Child = K.Text(text, 10.5, TK.Text2, mono: true),
            };
            b.SetResourceReference(Border.BackgroundProperty, TK.Hover);
            return b;
        }

        protected override void OnContextMenuOpening(ContextMenuEventArgs e)
        {
            base.OnContextMenuOpening(e);
            if (node == null || Owner is not { } o || node.Type is "msg" or "more")
            {
                e.Handled = true;
                return;
            }
            var m = o.MenuFor(node);
            // 没有可做的动作（只读成员看到的分组文件夹等）：不弹空菜单
            if (m.Items.Count == 0)
            {
                e.Handled = true;
                return;
            }
            ContextMenu = m;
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
