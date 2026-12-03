using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 监控标签（网页版 modules/monitor/MonitorTab.vue），每个连接一个。
/// 先取 GET /connections/{id}/monitor：generic = false（MySQL / SQLite）用专门页面——MySQL 分进程 / 状态 / 变量 / 表大小 / 慢查询
/// （进程与慢查询含其他会话的语句原文，只给连接管理者），SQLite 分文件状态 / 编译选项 / 表大小；
/// generic = true 时按驱动返回的分区元数据通用渲染（docs/drivers.md §12.9）。MySQL / SQLite 在元数据取回之前就按专门页面显示。
/// 分区只在显示时挂载；第一次切到前台才开始取数，自动刷新的分区在标签切到后台时暂停。
/// </summary>
internal sealed class MonitorTab : TabPage
{
    public override string Kind => "monitor";
    public override string Icon => "pulse";

    /// <summary>同网页版 tab.params：section、gsection、procInterval、hideSleep、interval:&lt;分区&gt;；另有 detail（详情区开关）</summary>
    public JObj Params = new();

    public ConnInfo? Connection { get; private set; }
    private bool missing, everActive, closed;
    private JObj? meta;
    private string metaError = "";
    private bool metaLoading;
    private Region header = null!;
    private readonly Border body = new();
    private MonitorPane? pane;
    private string paneKey = "";

    public bool CanManage => Connection?.CanManage == true;
    public bool Sqlite => Connection != null && MonitorModule.IsSqlite(Connection);
    public bool ProdConn => Connection?.IsProd == true;
    private bool IsActive => Workbench.Current?.Active == this;

    /// <summary>专门页面（MySQL / SQLite）还是通用渲染：以接口为准，取回之前按驱动判断</summary>
    private bool Classic => meta != null ? !meta.Bool("generic") : Connection?.Driver is "mysql" or "sqlite";

    protected override FrameworkElement Build()
    {
        header = new Region(BuildHeader);
        body.SetResourceReference(Border.BackgroundProperty, TK.Bg);
        body.Child = MonitorUi.Loading();
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(header);
        Grid.SetRow(body, 1);
        root.Children.Add(body);
        Workbench.Current?.ActiveChanged.Watch(this, OnActiveChanged);
        AppState.ConnsChanged.Watch(this, OnConnsChanged);
        everActive = IsActive;
        Ui.Run(Init);
        return root;
    }

    private async Task Init()
    {
        ConnInfo? c = null;
        try { c = await AppState.FindConn(ServerId, ConnectionId); }
        catch (Exception e) { Log.Error("监控：找连接失败：" + e.Message); }
        if (closed) return;
        if (c == null)
        {
            missing = true;
            Update();
            return;
        }
        Connection = c;
        try { await AppState.Drivers(ServerId); }
        catch (Exception e) { Log.Error("监控：取驱动失败：" + e.Message); }
        if (closed) return;
        SetTitle(MonitorModule.TitleFor(c));
        Update();
        if (everActive) LoadMeta();
    }

    // ================= 取数 =================

    /// <summary>GET /connections/{id}/monitor/{what}</summary>
    public Task<JObj> Fetch(string what, JObj? query = null) =>
        Core.Get(ServerId, $"/connections/{ConnectionId}/monitor/{Uri.EscapeDataString(what)}", query);

    public void SetParam(string key, object? value)
    {
        Params[key] = value;
        Workbench.Current?.Persist();
    }

    private void LoadMeta()
    {
        if (closed || Connection == null || meta != null || metaLoading) return;
        metaLoading = true;
        metaError = "";
        if (!Classic) Update();
        Ui.Run(async () =>
        {
            try { meta = await Core.Get(ServerId, $"/connections/{ConnectionId}/monitor"); }
            catch (Exception e) { metaError = Errors.Text(e); }
            finally { metaLoading = false; }
            if (!closed) Update();
        });
    }

    // ================= 分区 =================

    /// <summary>专门页面的分区（同网页版：进程与慢查询只给连接管理者）</summary>
    private List<(string Value, string Label)> ClassicSections()
    {
        if (Sqlite)
            return new List<(string, string)>
            {
                ("status", L.T("monitor.sec.file")), ("variables", L.T("monitor.sec.compile")), ("tables", L.T("monitor.sec.tables")),
            };
        var list = new List<(string, string)>();
        if (CanManage) list.Add(("processes", L.T("monitor.sec.processes")));
        list.Add(("status", L.T("monitor.sec.status")));
        list.Add(("variables", L.T("monitor.sec.variables")));
        list.Add(("tables", L.T("monitor.sec.tables")));
        if (CanManage) list.Add(("slow", L.T("monitor.sec.slow")));
        return list;
    }

    private List<JObj> GenericSections() => meta?.ArrOrEmpty("sections").Objs().Where(s => s.Str("id").Length > 0).ToList() ?? new List<JObj>();

    private string CurrentClassic(List<(string Value, string Label)> secs)
    {
        var s = Params.Str("section");
        return secs.Any(x => x.Value == s) ? s : secs[0].Value;
    }

    private string CurrentGeneric(List<JObj> secs)
    {
        var s = Params.Str("gsection");
        if (s.Length == 0) s = Params.Str("section");
        return secs.Any(x => x.Str("id") == s) ? s : secs[0].Str("id");
    }

    /// <summary>打开到指定分区（同网页版 openMonitor(conn, section) 的 params.section；通用监控也认它）</summary>
    public void ShowSection(string id)
    {
        if (closed) return;
        Params["section"] = id;
        if (meta != null && !Classic) Params["gsection"] = id;
        Workbench.Current?.Persist();
        if (HasView) Update();
    }

    /// <summary>分区切换（标题栏的分段按钮）：专门页面记 section，通用监控记 gsection（同网页版）</summary>
    private void SelectSection(string id)
    {
        if (closed) return;
        Params[Classic ? "section" : "gsection"] = id;
        Workbench.Current?.Persist();
        Update();
    }

    /// <summary>按连接、元数据、当前分区决定内容（重复调用时同一个分区不重建）</summary>
    private void Update()
    {
        if (closed) return;
        header.Invalidate();
        if (missing)
        {
            Unmount();
            body.Child = MonitorUi.Message(L.T("monitor.connMissing"), "plug");
            return;
        }
        if (Connection == null || !everActive)
        {
            if (pane == null) body.Child = MonitorUi.Loading();
            return;
        }
        if (Classic)
        {
            var s = CurrentClassic(ClassicSections());
            Mount("c:" + s, () => CreateClassic(s));
            return;
        }
        if (meta != null)
        {
            var list = GenericSections();
            if (list.Count == 0)
            {
                Unmount();
                body.Child = MonitorUi.Message(L.T("monitor.noSections"), "pulse");
                return;
            }
            var id = CurrentGeneric(list);
            var sec = list.First(x => x.Str("id") == id);
            Mount("g:" + id, () => CreateGeneric(sec));
            return;
        }
        Unmount();
        body.Child = metaError.Length > 0 ? MonitorUi.Message(metaError, "error", L.T("common.retry"), LoadMeta) : MonitorUi.Loading();
    }

    private MonitorPane CreateClassic(string section) => section switch
    {
        "processes" => new MonitorProcessesPane(this),
        "status" => Sqlite ? new MonitorSqliteStatusPane(this) : new MonitorStatusPane(this),
        "variables" => new MonitorVariablesPane(this),
        "tables" => new MonitorTableSizesPane(this),
        _ => new MonitorSlowPane(this),
    };

    /// <summary>通用分区：驱动登记了这个分区的专属面板时用它（DriverUi.Spec.MonitorPanels，例如 Redis 的大键分析、慢日志），否则按 kind 通用渲染</summary>
    private MonitorPane CreateGeneric(JObj sec) => MonitorDriverPane.TryCreate(this, sec) ?? sec.Str("kind") switch
    {
        "table" => new MonitorGenericTablePane(this, sec),
        "metrics" => new MonitorGenericMetricsPane(this, sec),
        _ => new MonitorGenericKvPane(this, sec),
    };

    private void Mount(string key, Func<MonitorPane> make)
    {
        if (pane == null || paneKey != key)
        {
            Unmount();
            paneKey = key;
            pane = make();
        }
        if (!ReferenceEquals(body.Child, pane.View)) body.Child = pane.View;
        pane.SetActive(IsActive);
    }

    private void Unmount()
    {
        pane?.Dispose();
        pane = null;
        paneKey = "";
    }

    // ================= 标题栏 =================

    /// <summary>连接名、生产标记、页面类型，右边是分区切换（通用监控的分区说明放在 i 气泡里）</summary>
    private UIElement BuildHeader()
    {
        var c = Connection;
        var name = K.Semi(c?.Name ?? "", 12.5);
        name.MaxWidth = 280;
        var items = new List<UIElement?> { K.Icon("pulse", 15, TK.Text2), name };
        if (c?.IsProd == true) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        if (c != null) items.Add(K.Faint(L.T(Sqlite ? "monitor.titleSqlite" : "monitor.title"), 12));
        var options = new List<(string Value, string Label)>();
        var current = "";
        var help = "";
        if (c != null && !missing && everActive)
        {
            if (Classic)
            {
                options = ClassicSections();
                current = CurrentClassic(options);
            }
            else if (meta != null && GenericSections() is { Count: > 0 } secs)
            {
                options = secs.Select(s => (s.Str("id"), MonitorFmt.Loc(s))).ToList();
                current = CurrentGeneric(secs);
                var sec = secs.First(s => s.Str("id") == current);
                help = !L.IsZh && sec.Str("help_en").Length > 0 ? sec.Str("help_en") : sec.Str("help");
            }
        }
        if (options.Count > 0)
        {
            items.Add(K.Margin(K.VLine(), 4, 4, 4, 4));
            var seg = new Segmented(options, current);
            seg.Changed += SelectSection;
            AutomationProperties2.SetName(seg, L.T(Sqlite ? "monitor.titleSqlite" : "monitor.title"));
            items.Add(seg);
            if (help.Length > 0) items.Add(K.Info(help));
        }
        items.Add(K.Spacer());
        var row = K.Row(8, items);
        row.Margin = new Thickness(10, 4, 8, 4);
        var box = K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
        box.MinHeight = 38;
        return box;
    }

    // ================= 生命周期 =================

    private void OnActiveChanged()
    {
        if (closed) return;
        var a = IsActive;
        if (a && !everActive)
        {
            everActive = true;
            Update();
            LoadMeta();
            return;
        }
        pane?.SetActive(a);
    }

    /// <summary>
    /// 连接改了（改名、改环境、权限变化）：标题与分区跟着变；连接清单正在重新加载时不动。
    /// 打开时没找到连接（例如远程服务器还没连上）、之后连接清单里又有了，就接着显示。
    /// </summary>
    private void OnConnsChanged()
    {
        if (closed) return;
        var c = AppState.Conn(ServerId, ConnectionId);
        if (c == null || ReferenceEquals(c, Connection)) return;
        var first = Connection == null;
        missing = false;
        Connection = c;
        SetTitle(MonitorModule.TitleFor(c));
        Update();
        if (first && everActive) LoadMeta();
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["params"] = Params.Clone();
        return o;
    }

    public override void Restore(JObj o) => Params = o.ObjOrEmpty("params").Clone();

    public override void OnKey(KeyEventArgs e)
    {
        if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None)
        {
            e.Handled = true;
            pane?.Refresh();
        }
        else if (e.Key == System.Windows.Input.Key.F && Keyboard.Modifiers == ModifierKeys.Control && pane != null && HasView && View.IsKeyboardFocusWithin
                 && Keyboard.FocusedElement is not ICSharpCode.AvalonEdit.Editing.TextArea)
        {
            // 焦点在这个标签里（详情区的语句查看器除外，它自己有查找）：聚焦筛选框
            e.Handled = true;
            pane.FocusSearch();
        }
    }

    public override void OnClosed()
    {
        closed = true;
        Unmount();
        Workbench.Current?.ActiveChanged.Unwatch(this);
        AppState.ConnsChanged.Unwatch(this);
    }
}
