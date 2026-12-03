using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 活动栏「报告」侧栏（网页版 ReportsPanel）：当前工作空间的报告列表、筛选、新建（成员及以上）。
/// 工作空间跟随当前上下文（当前标签 → 对象树选择 → 本机第一个空间），也可以在面板里切换；当前打开的报告高亮。
/// </summary>
internal sealed class ReportsPanel : Border
{
    private readonly MainWindow main;
    private string server = "", ws = "";
    private List<JObj> list = new();
    private bool loaded, wasConnected;
    private string error = "";
    private readonly Field search = new("", "");
    private readonly Region head, items;
    private readonly object serversKey = new();
    private int seq;

    public ReportsPanel(MainWindow main)
    {
        this.main = main;
        SetResourceReference(BackgroundProperty, TK.Chrome);
        var (s, w) = Modules.Context(main);
        server = s?.Id ?? "";
        ws = w?.Id ?? "";
        wasConnected = s?.Connected == true;
        search.Placeholder = L.T("reports.filter");
        search.Changed += _ => items?.Invalidate();
        search.Escaped += () => search.Text = "";
        search.Margin = new Thickness(8, 0, 8, 6);
        head = new Region(BuildHead);
        items = new Region(BuildItems);
        // 合并键用单独的对象（Region.Invalidate 用 Region 自己当键，共用会互相吞掉）
        AppState.ServersChanged.Watch(this, () => Ui.Coalesce(serversKey, OnServersChanged));
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(head);
        Grid.SetRow(search, 1);
        g.Children.Add(search);
        var sv = ReportsModule.Scroll(items);
        Grid.SetRow(sv, 2);
        g.Children.Add(sv);
        Child = g;
        main.Workbench.ActiveChanged.Watch(this, () => Ui.Coalesce(this, FollowContext));
        main.Explorer.SelectionChanged.Watch(this, () => Ui.Coalesce(this, FollowContext));
        ReportsModule.Changed.Watch(this, () =>
        {
            if (ReportsModule.LastServer.Length == 0 || ReportsModule.LastServer == server) Ui.Run(Load);
        });
        Loaded += (_, _) => Ui.Run(Load);
    }

    private ServerInfo? Server => AppState.Server(server);
    private WorkspaceInfo? Ws => AppState.Workspace(server, ws);

    /// <summary>当前上下文换了工作空间：列表跟着换</summary>
    private void FollowContext()
    {
        var (s, w) = Modules.Context(main);
        if (s == null || w == null)
        {
            items.Invalidate();
            return;
        }
        if (s.Id == server && w.Id == ws)
        {
            if (!loaded && s.Connected) Ui.Run(Load);
            else items.Invalidate();
            return;
        }
        Switch(s.Id, w.Id);
    }

    /// <summary>
    /// 服务器清单或状态变了（登录成功、重连、空间增减）：打开面板时还没有空间的现在补上；
    /// 服务器刚连上而列表还没取过时取一次；其余只重排顶栏与列表
    /// </summary>
    private void OnServersChanged()
    {
        if (Ws == null)
        {
            var (s, w) = Modules.Context(main);
            if (s != null && w != null && (s.Id != server || w.Id != ws))
            {
                Switch(s.Id, w.Id);
                return;
            }
        }
        head.Refresh();
        var connected = Server?.Connected == true;
        // 刚连上（登录成功、断线重连）或还没取过：重新取
        if (connected && (!loaded || !wasConnected)) Ui.Run(Load);
        else items.Invalidate();
        wasConnected = connected;
    }

    private void Switch(string s, string w)
    {
        server = s;
        ws = w;
        wasConnected = Server?.Connected == true;
        list = new List<JObj>();
        loaded = false;
        error = "";
        head.Refresh();
        items.Refresh();
        Ui.Run(Load);
    }

    /// <summary>取列表（后发起的请求为准，先回来的旧结果丢弃）</summary>
    private async Task Load()
    {
        if (server.Length == 0 || ws.Length == 0 || Server?.Connected != true)
        {
            items.Refresh();
            return;
        }
        var my = ++seq;
        try
        {
            var r = await Core.Get(server, $"/workspaces/{ws}/reports");
            if (my != seq) return;
            list = r.ArrOrEmpty("reports").Objs().ToList();
            error = "";
        }
        catch (Exception e)
        {
            if (my != seq) return;
            error = Errors.Text(e);
        }
        loaded = true;
        items.Refresh();
    }

    // ================= 顶栏 =================

    private UIElement BuildHead()
    {
        var w = Ws;
        var canCreate = w != null && w.AtLeast("member") && Server?.Connected == true;
        var row = K.Row(2,
            K.Margin(K.Semi(L.T("reports.title"), 12, TK.Text2), 4, 0, 0, 0), K.Spacer(),
            canCreate ? K.IconButton("plus", L.T("reports.new"), () => Ui.Run(Create), 15) : null,
            K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(Load), 15));
        row.Height = 34;
        row.Margin = new Thickness(8, 0, 6, 0);
        // 不止一个可用的工作空间时，可以切换列表所在的空间
        var spaces = AppState.Servers.Where(x => x.Connected).SelectMany(x => x.Workspaces).ToList();
        if (spaces.Count <= 1) return row;
        var s = Server;
        Btn? ctx = null;
        ctx = K.ToolButton(w == null || s == null ? "—" : s.IsLocal ? w.Name : s.DisplayLabel + " · " + w.Name, "folder", () =>
        {
            var menu = new List<MenuSpec?>();
            foreach (var srv in AppState.Servers.Where(x => x.Connected))
                foreach (var sp in srv.Workspaces)
                {
                    var (sid, wid) = (srv.Id, sp.Id);
                    menu.Add(new MenuSpec(srv.DisplayLabel + " · " + sp.Name, () => Switch(sid, wid), Checked: sid == server && wid == ws));
                }
            K.ShowMenuBelow(ctx!, menu);
        }, L.T("win.ai.context"));
        if (ctx.Child is Flex f && f.Children.Count > 1 && f.Children[1] is TextBlock tb) tb.MaxWidth = 200;
        ctx.HorizontalAlignment = HorizontalAlignment.Left;
        ctx.Margin = new Thickness(6, 0, 6, 6);
        return K.Col(0, row, ctx);
    }

    // ================= 列表 =================

    private UIElement BuildItems()
    {
        var s = Server;
        var w = Ws;
        if (s == null || w == null) return ReportsModule.Empty(L.T("win.shell.noWorkspace"));
        if (!s.Connected) return ReportsModule.Empty(L.T("win.settings.serverOffline"));
        if (error.Length > 0)
        {
            var col = K.Col(8, K.Error(error), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(Load))));
            col.Margin = new Thickness(12);
            return col;
        }
        if (!loaded) return K.Margin(K.Center(K.Spin(16)), 0, 18, 0, 0);
        var q = search.Text.Trim();
        var shown = list.Where(r => q.Length == 0 || r.Str("title").IndexOf(q, StringComparison.OrdinalIgnoreCase) >= 0).ToList();
        if (shown.Count == 0) return ReportsModule.Empty(L.T("reports.empty"));
        var active = main.Workbench.Active as ReportTab;
        var col2 = K.Col(0);
        foreach (var r in shown)
        {
            var id = r.Str("id");
            var title = r.Str("title");
            var on = active != null && active.ServerId == server && active.ReportId == id;
            var row = K.Row(7,
                K.Icon("report", 14, on ? TK.Accent : TK.Text2),
                K.Grow(K.Text(title, 12.5, on ? TK.Accent : TK.Text, on ? FontWeights.SemiBold : FontWeights.Normal)),
                r.Bool("shared") ? K.Tip(K.Icon("link", 12, TK.Text3), L.T("reports.shared")) : null,
                K.Faint(Fmt.Relative(r.Num("updated_at")), 11));
            var b = ReportsModule.ListItem(row, on, () => ReportsModule.OpenReport(s, w.Id, id, title));
            K.Tip(b, title);
            var report = r;
            b.ContextMenu = K.Menu(new MenuSpec?[]
            {
                new(L.T("common.open"), () => ReportsModule.OpenReport(s, w.Id, id, title), "report"),
                ReportsModule.CanManage(s, w, report) ? MenuSpec.Sep : null,
                ReportsModule.CanManage(s, w, report) ? new MenuSpec(L.T("common.delete"), () => Ui.Run(() => Delete(report)), "trash", Danger: true) : null,
            });
            col2.Children.Add(b);
        }
        col2.Margin = new Thickness(0, 0, 0, 8);
        return col2;
    }

    private async Task Create()
    {
        var s = Server;
        var w = Ws;
        if (s == null || w == null) return;
        var title = Dialogs.Prompt(L.T("reports.new"), L.T("reports.titleLabel"), "", L.T("common.create"));
        if (title == null) return;
        try
        {
            var r = await Core.Post(s.Id, $"/workspaces/{w.Id}/reports", Json.O("title", title, "body", ""));
            var rep = r.ObjOrEmpty("report");
            // 通知列表（本面板也在其中）重新取
            ReportsModule.RaiseChanged(s.Id, "");
            ReportsModule.OpenReport(s, w.Id, rep.Str("id"), rep.Str("title", title));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private async Task Delete(JObj report)
    {
        var s = Server;
        if (s == null) return;
        if (!Dialogs.Confirm(L.T("reports.deleteTitle"), L.T("reports.deleteConfirm", "name", report.Str("title")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(s.Id, "/reports/" + report.Str("id"));
            if (main.Workbench.Find(ReportTab.KeyOf(s.Id, report.Str("id"))) is { } tab) main.Workbench.Close(tab, true);
            ReportsModule.RaiseChanged(s.Id, "");
        }
        catch (Exception e) { Toast.Error(e); }
    }
}
