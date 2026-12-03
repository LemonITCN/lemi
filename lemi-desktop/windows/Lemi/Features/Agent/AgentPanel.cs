using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 右侧 AI 智能体面板（spec §16、网页版 modules/agent）：会话列表与新建、流式消息（Markdown 原生渲染）、思考过程、工具卡片、
/// 图表 / Mermaid / 结果表引用块、审批与提问卡片、计划清单、插话与排队、停止、用量圆环、模型与思考档位、计划模式。
/// 面板对应「当前服务器 + 工作空间」（随当前标签或对象树选择，也可手动切换）。
/// </summary>
internal sealed class AgentPanel : Border
{
    private readonly MainWindow main;
    private readonly Dictionary<string, AgentStore> stores = new();
    private AgentStore? store;
    public readonly Observable RunningChanged = new();
    private bool showList;
    private string listFilter = "";
    private bool todoOpen = true;
    private readonly Region top, content;
    private readonly MessageList messages;
    private readonly ScrollViewer scroller;
    private readonly Region bottom;
    private readonly Composer composer;
    private bool stick = true;

    public bool IsRunning => stores.Values.Any(s => s.Running);

    public AgentPanel(MainWindow main)
    {
        this.main = main;
        SetResourceReference(BackgroundProperty, TK.Bg);
        messages = new MessageList(this);
        scroller = new ScrollViewer { Content = messages, VerticalScrollBarVisibility = ScrollBarVisibility.Auto, HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled, Focusable = false };
        K.ForwardWheel(scroller);
        scroller.ScrollChanged += (_, e) =>
        {
            if (e.ExtentHeightChange != 0 && stick) scroller.ScrollToEnd();
            else if (e.VerticalChange != 0) stick = scroller.VerticalOffset >= scroller.ScrollableHeight - 60;
        };
        composer = new Composer(this);
        top = new Region(BuildTop);
        content = new Region(BuildContent);
        bottom = new Region(BuildBottom);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.Children.Add(top);
        Grid.SetRow(content, 1);
        g.Children.Add(content);
        Grid.SetRow(bottom, 2);
        g.Children.Add(bottom);
        Child = g;
        Core.On("server.event", OnServerEvent);
        main.Workbench.ActiveChanged.Watch(this, () => Ui.Coalesce(this, () => { if (IsVisible) SyncContext(); }));
    }

    public AgentStore? Store => store;

    /// <summary>当前上下文的服务器与空间：当前标签 → 对象树选择 → 本机第一个空间</summary>
    private (ServerInfo? S, WorkspaceInfo? W) ContextWs()
    {
        if (main.Workbench.Active is { } t && AppState.Workspace(t.ServerId, t.WorkspaceId) is { } w1) return (w1.Server, w1);
        var (s, w) = main.Explorer.ContextWorkspace();
        if (w != null) return (s, w);
        var local = AppState.Local;
        return (local, local?.Workspaces.FirstOrDefault());
    }

    public void OnShown() => SyncContext();

    private void SyncContext()
    {
        var (s, w) = ContextWs();
        if (s == null || w == null) return;
        if (store != null && store.Server == s.Id && store.Ws == w.Id) return;
        SwitchTo(s, w);
    }

    private void SwitchTo(ServerInfo s, WorkspaceInfo w)
    {
        var key = s.Id + "/" + w.Id;
        if (!stores.TryGetValue(key, out var st))
        {
            st = new AgentStore(s.Id, w.Id);
            stores[key] = st;
            st.Changed.Watch(this, OnStoreChanged);
            Ui.Run(async () =>
            {
                if (!w.AtLeast("member")) return;
                var t1 = st.LoadList();
                var t2 = st.LoadModels();
                await st.Restore();
                await Task.WhenAll(t1, t2);
            });
        }
        store = st;
        showList = false;
        messages.Reset();
        Refresh();
    }

    private bool wasRunning;

    private void OnStoreChanged()
    {
        top.Invalidate();
        content.Invalidate();
        bottom.Invalidate();
        if (IsRunning != wasRunning)
        {
            wasRunning = IsRunning;
            RunningChanged.Notify();
        }
    }

    private void Refresh()
    {
        top.Refresh();
        content.Refresh();
        bottom.Refresh();
    }

    private void OnServerEvent(JObj p)
    {
        if (p.Str("t") != "run_event") return;
        var d = p.ObjOrEmpty("d");
        foreach (var st in stores.Values.Where(x => x.Server == p.Str("server"))) st.OnRunEvent(d);
    }

    // ================= 顶栏 =================

    private UIElement BuildTop()
    {
        var st = store;
        var title = showList ? L.T("agent.history") : st?.Conv?.Str("title") is { Length: > 0 } t ? t : L.T("agent.newChat");
        var items = new List<UIElement?>
        {
            K.IconButton(showList ? "chevron-left" : "list", L.T("agent.history"), () => { showList = !showList; if (showList && st != null) Ui.Run(st.LoadList); Refresh(); }, 16, 28, showList),
            K.Grow(K.Text(title, 12.5, TK.Text, FontWeights.SemiBold)),
        };
        if (!showList && st?.Settings.Str("mode") == "plan") items.Add(K.Badge(L.T("agent.planMode"), TK.Accent, TK.AccentSoft));
        // 上下文：服务器 · 空间
        var (s, w) = (AppState.Server(st?.Server ?? ""), AppState.Workspace(st?.Server ?? "", st?.Ws ?? ""));
        Btn? ctx = null;
        ctx = K.ToolButton(w == null ? "—" : (s!.IsLocal ? w.Name : s.DisplayLabel + " · " + w.Name), "folder", () =>
        {
            var menu = new List<MenuSpec?>();
            foreach (var srv in AppState.Servers.Where(x => x.Connected))
                foreach (var ws in srv.Workspaces)
                {
                    var (ss, ww) = (srv, ws);
                    menu.Add(new MenuSpec(srv.DisplayLabel + " · " + ws.Name, () => SwitchTo(ss, ww), Checked: st?.Server == srv.Id && st.Ws == ws.Id));
                }
            K.ShowMenuBelow(ctx!, menu);
        }, L.T("win.ai.context"));
        if (ctx.Child is Flex f && f.Children.Count > 1 && f.Children[1] is TextBlock tb) tb.MaxWidth = 140;
        items.Add(ctx);
        if (!showList && st?.Conv != null)
        {
            Btn? more = null;
            more = K.IconButton("more", L.T("common.more"), () => K.ShowMenuBelow(more!, new MenuSpec?[]
            {
                new(L.T("common.rename"), () => Ui.Run(Rename), "edit"),
                new(L.T("agent.archive"), () => Ui.Run(async () => { await st.Patch(st.ConvId, Json.O("archived", true)); st.NewChat(true); }), "archive"),
                MenuSpec.Sep,
                new(L.T("common.delete"), () => Ui.Run(async () =>
                {
                    if (Dialogs.Confirm(L.T("agent.deleteTitle"), L.T("agent.deleteConfirm", "name", st.Conv?.Str("title") ?? ""), L.T("common.delete"), true)) await st.Remove(st.ConvId);
                }), "trash", Danger: true),
            }), 16, 28);
            items.Add(more);
        }
        items.Add(K.IconButton("plus", L.T("agent.newChat"), () => { showList = false; store?.NewChat(true); Refresh(); composer.FocusInput(); }, 16, 28));
        items.Add(K.IconButton("close", L.T("common.close") + " (Ctrl+J)", () => main.ToggleAgent(false), 14, 28));
        var row = K.Row(2, items);
        row.Margin = new Thickness(6, 4, 6, 4);
        return K.Box(row, TK.Chrome, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    private async Task Rename()
    {
        if (store?.Conv == null) return;
        var name = Dialogs.Prompt(L.T("common.rename"), "", store.Conv.Str("title"));
        if (name != null) await store.Patch(store.ConvId, Json.O("title", name));
    }

    // ================= 内容 =================

    private UIElement BuildContent()
    {
        var st = store;
        var ws = st == null ? null : AppState.Workspace(st.Server, st.Ws);
        if (st == null || ws == null) return Blocked("assistant", L.T("win.ai.noWorkspace"));
        if (!ws.AtLeast("member")) return Blocked("lock", L.T("agent.needMember"));
        if (!st.Configured) return Blocked("plug", L.T("agent.notConfigured"));
        if (showList) return ConversationList(st);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        if (st.Todos.Count > 0) g.Children.Add(TodoBox(st));
        messages.Sync(st);
        Region.Detach(scroller);
        var host = new Grid();
        host.Children.Add(scroller);
        if (!stick && st.Messages.Count > 0)
        {
            var jump = K.IconButton("arrow-down", L.T("agent.jumpLatest"), () => { stick = true; scroller.ScrollToEnd(); content.Invalidate(); }, 14, 30);
            jump.SetResourceReference(Border.BackgroundProperty, TK.Elevated);
            jump.BorderThickness = new Thickness(1);
            jump.SetResourceReference(Border.BorderBrushProperty, TK.Border);
            jump.CornerRadius = new CornerRadius(15);
            jump.HorizontalAlignment = HorizontalAlignment.Center;
            jump.VerticalAlignment = VerticalAlignment.Bottom;
            jump.Margin = new Thickness(0, 0, 0, 10);
            host.Children.Add(jump);
        }
        Grid.SetRow(host, 1);
        g.Children.Add(host);
        if (stick) Ui.Post(() => scroller.ScrollToEnd(), System.Windows.Threading.DispatcherPriority.Loaded);
        return g;
    }

    private static FrameworkElement Blocked(string icon, string text)
    {
        var col = K.Col(10, K.Center(K.Icon(icon, 30, TK.Text3)), K.Center(K.Text(text, 12.5, TK.Text2, wrap: true)));
        col.VerticalAlignment = VerticalAlignment.Center;
        col.Margin = new Thickness(24);
        return col;
    }

    private FrameworkElement ConversationList(AgentStore st)
    {
        var search = new Field(listFilter, L.T("agent.searchChats"));
        search.Changed += v => { listFilter = v; content.Invalidate(); };
        var list = new StackPanel();
        foreach (var c in st.Conversations.Where(c => listFilter.Length == 0 || c.Str("title").IndexOf(listFilter, StringComparison.OrdinalIgnoreCase) >= 0))
        {
            var id = c.Str("id");
            var b = new Btn
            {
                Padding = new Thickness(10, 7, 10, 7), Margin = new Thickness(6, 0, 6, 1), CornerRadius = new CornerRadius(5), Active = id == st.ConvId,
                Child = K.Row(6, K.Grow(K.Text(c.Str("title").Length > 0 ? c.Str("title") : L.T("agent.untitled"), 12.5, TK.Text)),
                    c.Bool("running") ? K.Dot(Theme.Accent, 6) : null, K.Faint(Fmt.Relative(c.Num("updated_at")), 11)),
            };
            b.UpdateLook();
            b.Click += () => { showList = false; messages.Reset(); Ui.Run(() => st.Open(id)); Refresh(); };
            list.Children.Add(b);
        }
        if (st.ListLoaded && list.Children.Count == 0) list.Children.Add(K.Margin(K.Faint(L.T("agent.noChats")), 16));
        search.Margin = new Thickness(8);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(search);
        var sv = K.Scroll(list);
        Grid.SetRow(sv, 1);
        g.Children.Add(sv);
        return g;
    }

    private FrameworkElement TodoBox(AgentStore st)
    {
        var done = st.Todos.Count(x => x.Str("status") == "completed");
        if (done == st.Todos.Count && todoOpen && !st.Running) todoOpen = false;
        var head = new Btn
        {
            Padding = new Thickness(10, 6, 10, 6), CornerRadius = new CornerRadius(0),
            Child = K.Row(6, K.Icon("list-check", 14, TK.Text2), K.Text(L.T("agent.plan"), 12, TK.Text, FontWeights.SemiBold), K.Badge($"{done}/{st.Todos.Count}"), K.Spacer(), K.Icon(todoOpen ? "chevron-up" : "chevron-down", 12, TK.Text3)),
        };
        head.Click += () => { todoOpen = !todoOpen; content.Invalidate(); };
        var col = K.Col(0, head);
        if (todoOpen)
        {
            var list = K.Col(3);
            foreach (var t in st.Todos)
            {
                var status = t.Str("status");
                var mark = status switch
                {
                    "completed" => K.Icon("check", 12, TK.Success),
                    "in_progress" => (UIElement)K.Spin(10),
                    "cancelled" => K.Icon("minus", 12, TK.Text3),
                    _ => K.Width(K.Height(K.Box(null, null, 3, TK.BorderStrong), 11), 11),
                };
                var text = K.Text(t.Str("content"), 12, status is "completed" or "cancelled" ? TK.Text3 : TK.Text, status == "in_progress" ? FontWeights.SemiBold : FontWeights.Normal, wrap: true);
                if (status == "cancelled") text.TextDecorations = TextDecorations.Strikethrough;
                list.Children.Add(K.Row(8, K.Top(K.Margin(K.Width(K.Center((FrameworkElement)mark), 14), 0, 2, 0, 0)), K.Grow(text)));
            }
            list.Margin = new Thickness(14, 0, 12, 8);
            col.Children.Add(list);
        }
        return K.Box(col, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
    }

    // ================= 底部：状态、交互卡片、输入框 =================

    private UIElement BuildBottom()
    {
        var st = store;
        var ws = st == null ? null : AppState.Workspace(st.Server, st.Ws);
        if (st == null || ws == null || !ws.AtLeast("member") || !st.Configured || showList) return new Border();
        var col = K.Col(0);
        // 子智能体、运行状态
        foreach (var s in st.Subagents.Where(x => !x.Done))
        {
            var last = s.Steps.Count > 0 ? (s.Steps[s.Steps.Count - 1].Title.Length > 0 ? s.Steps[s.Steps.Count - 1].Title : s.Steps[s.Steps.Count - 1].Name) : "";
            col.Children.Add(K.Margin(K.Row(6, K.Spin(11), K.Grow(K.Text(s.Description, 12, TK.Text2)), K.Badge(s.Type), K.Faint(last, 11)), 12, 4, 12, 0));
        }
        if (st.Running && st.Pending.Count == 0)
        {
            var text = st.Compacting ? L.T("agent.compacting")
                : st.Retrying is { } r ? L.T("agent.retrying", "n", r.Num("attempt"), "s", Math.Round(r.Num("wait_ms") / 1000), "why", r.Str("label"))
                : L.T("agent.working");
            col.Children.Add(K.Margin(K.Row(6, K.Spin(12), K.Text(text, 12, TK.Text2)), 12, 6, 12, 2));
        }
        if (st.Notice is { } n) col.Children.Add(K.Margin(K.Text(n.Str("text") == "compacted" ? L.T("agent.compacted") : n.Str("text"), 12, n.Str("level") == "warn" ? TK.Warning : TK.Text3, wrap: true), 12, 4, 12, 0));
        if (st.RunState == "stopped") col.Children.Add(K.Margin(K.Faint(L.T("agent.stopped"), 12), 12, 4, 12, 0));
        if (st.RunError.Length > 0) col.Children.Add(K.Margin(K.Row(6, K.Top(K.Icon("error", 14, TK.Danger)), K.Grow(K.Error(st.RunError))), 12, 4, 12, 0));
        foreach (var q in st.QueuedTexts) col.Children.Add(K.Margin(K.Row(6, K.Icon("clock", 12, TK.Text3), K.Grow(K.Text(q, 12, TK.Text3))), 12, 2, 12, 0));
        foreach (var p in st.Pending) col.Children.Add(new InteractionCard(st, p));
        composer.Sync(st);
        Region.Detach(composer);
        col.Children.Add(composer);
        return col;
    }

    // ================= 消息列表 =================

    /// <summary>消息列表：按项的 key 复用已有的界面（流式更新只改变化的那一项）</summary>
    private sealed class MessageList : StackPanel
    {
        private readonly AgentPanel panel;
        private readonly Dictionary<string, (FrameworkElement El, string Sig)> cache = new();

        public MessageList(AgentPanel panel)
        {
            this.panel = panel;
            Margin = new Thickness(12, 10, 12, 12);
        }

        public void Reset()
        {
            Children.Clear();
            cache.Clear();
        }

        public void Sync(AgentStore st)
        {
            var items = st.Items();
            if (items.Count == 0 && !st.Running)
            {
                Reset();
                if (st.Loading) Children.Add(K.Center(K.Spin(16)));
                else
                {
                    var empty = K.Col(8, K.Center(K.Icon("assistant", 30, TK.Text3)), K.Center(K.Semi(L.T("agent.emptyTitle"), 13.5)), K.Center(K.Text(L.T("agent.emptyDesc"), 12, TK.Text2, wrap: true)));
                    empty.Margin = new Thickness(12, 60, 12, 0);
                    Children.Add(empty);
                }
                return;
            }
            var keep = new HashSet<string>();
            var ordered = new List<FrameworkElement>();
            if (st.Summary.Length > 0 && st.Messages.Count > 0)
                ordered.Add(Get("checkpoint", "x", () => K.Margin(K.Row(6, K.Icon("archive", 13, TK.Text3), K.Faint(L.T("agent.checkpoint"), 11.5)), 0, 0, 0, 10), null, keep));
            foreach (var it in items)
            {
                var sig = it.Kind + "|" + it.Text.Length + "|" + (it.Result == null ? "" : Json.Stringify(it.Result).GetHashCode().ToString()) + "|" + it.Live;
                ordered.Add(Get(it.Key, sig, () => Build(st, it), el => Update(el, st, it), keep));
            }
            foreach (var k in cache.Keys.Where(k => !keep.Contains(k)).ToList()) cache.Remove(k);
            // 只在顺序或成员变化时重排子元素
            var same = ordered.Count == Children.Count && !ordered.Where((e, i) => !ReferenceEquals(Children[i], e)).Any();
            if (!same)
            {
                Children.Clear();
                foreach (var e in ordered)
                {
                    Region.Detach(e);
                    Children.Add(e);
                }
            }
        }

        private FrameworkElement Get(string key, string sig, Func<FrameworkElement> build, Action<FrameworkElement>? update, HashSet<string> keep)
        {
            keep.Add(key);
            if (cache.TryGetValue(key, out var c))
            {
                if (c.Sig != sig)
                {
                    if (update != null) update(c.El);
                    else
                    {
                        var el = build();
                        cache[key] = (el, sig);
                        return el;
                    }
                    cache[key] = (c.El, sig);
                }
                return c.El;
            }
            var e = build();
            cache[key] = (e, sig);
            return e;
        }

        private FrameworkElement Build(AgentStore st, AgentItem it)
        {
            switch (it.Kind)
            {
                case "user":
                {
                    var t = K.Selectable(it.Text, 12.5, TK.Text);
                    var b = K.Box(t, TK.AccentSoft, 10, null, new Thickness(12, 8, 12, 8));
                    b.HorizontalAlignment = HorizontalAlignment.Right;
                    b.MaxWidth = 520;
                    b.Margin = new Thickness(40, 4, 0, 10);
                    if (it.Steer) b.ToolTip = L.T("agent.steer");
                    return b;
                }
                case "text":
                {
                    var md = new MarkdownView { Server = st.Server, LemiBlock = blk => LemiBlock(st, blk) };
                    md.SetMarkdown(it.Text);
                    md.Margin = new Thickness(0, 2, 0, 10);
                    return md;
                }
                case "reasoning":
                    return new ReasoningBlock(it.Text, it.Live);
                case "tool":
                    return new ToolCard(st, it.Call!, it.Result);
                default:
                    return K.Margin(K.Row(6, K.Top(K.Icon("error", 14, TK.Danger)), K.Grow(K.Error(it.Text))), 0, 2, 0, 10);
            }
        }

        private void Update(FrameworkElement el, AgentStore st, AgentItem it)
        {
            switch (el)
            {
                case MarkdownView md: md.SetMarkdown(it.Text); break;
                case ReasoningBlock rb: rb.Set(it.Text, it.Live); break;
                case ToolCard tc: tc.Set(it.Call!, it.Result); break;
            }
        }

        public static FrameworkElement? LemiBlock(AgentStore st, JObj blk)
        {
            var id = blk.Str("id");
            if (id.Length == 0) return null;
            return blk.Str("kind") switch
            {
                "chart" => new ChartBlock(st.Server, id),
                "diagram" => new DiagramBlock(st.Server, id, ""),
                "table" => new ResultTableBlock(st.Server, id, blk.Str("caption")),
                _ => null,
            };
        }
    }

    /// <summary>思考过程（流式时展开，结束后收起）</summary>
    private sealed class ReasoningBlock : Border
    {
        private readonly TextBlock text = K.Text("", 12, TK.Text3, wrap: true);
        private readonly Btn head;
        private bool open;
        private bool userToggled;

        public ReasoningBlock(string t, bool live)
        {
            head = new Btn { Padding = new Thickness(0, 2, 0, 2), NormalKey = null, HoverKey = null, PressedKey = null };
            head.Click += () => { open = !open; userToggled = true; Render(); };
            Child = K.Col(4, head, text);
            Margin = new Thickness(0, 0, 0, 8);
            Set(t, live);
        }

        public void Set(string t, bool live)
        {
            text.Text = t;
            if (!userToggled) open = live;
            head.Child = K.Row(6, live ? K.Spin(11) : K.Icon("sparkle", 13, TK.Text3), K.Text(live ? L.T("agent.thinking") : L.T("agent.thought"), 12, TK.Text3),
                K.Icon(open ? "chevron-up" : "chevron-down", 11, TK.Text3));
            Render();
        }

        private void Render()
        {
            text.Visibility = open ? Visibility.Visible : Visibility.Collapsed;
            text.Margin = new Thickness(18, 0, 0, 0);
        }
    }

    // ================= 输入框 =================

    internal sealed class Composer : Border
    {
        private readonly AgentPanel panel;
        private readonly TextBox box;
        private readonly Region bar;
        private AgentStore? st;
        private bool sending;

        public Composer(AgentPanel panel)
        {
            this.panel = panel;
            Margin = new Thickness(10, 6, 10, 10);
            CornerRadius = new CornerRadius(8);
            BorderThickness = new Thickness(1);
            SetResourceReference(BorderBrushProperty, TK.BorderStrong);
            SetResourceReference(BackgroundProperty, TK.Input);
            box = new TextBox
            {
                AcceptsReturn = true, TextWrapping = TextWrapping.Wrap, BorderThickness = new Thickness(0), Background = Brushes.Transparent, MinHeight = 44, MaxHeight = 200,
                VerticalScrollBarVisibility = ScrollBarVisibility.Auto, Padding = new Thickness(8, 6, 8, 2), VerticalContentAlignment = VerticalAlignment.Top, FontSize = 12.5,
            };
            box.PreviewKeyDown += OnKey;
            AutomationProperties2.SetName(box, L.T("agent.placeholder"));
            bar = new Region(BuildBar);
            var hint = K.Text("", 12.5, TK.Text3);
            hint.IsHitTestVisible = false;
            hint.Margin = new Thickness(11, 7, 8, 0);
            hint.VerticalAlignment = VerticalAlignment.Top;
            box.TextChanged += (_, _) => hint.Visibility = box.Text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
            var g = new Grid();
            g.Children.Add(box);
            g.Children.Add(hint);
            placeholder = hint;
            Child = K.Col(0, g, bar);
            box.GotKeyboardFocus += (_, _) => SetResourceReference(BorderBrushProperty, TK.Accent);
            box.LostKeyboardFocus += (_, _) => SetResourceReference(BorderBrushProperty, TK.BorderStrong);
        }

        private readonly TextBlock placeholder;

        public void FocusInput() => Ui.Post(() => { box.Focus(); Keyboard.Focus(box); });

        public void Sync(AgentStore s)
        {
            st = s;
            placeholder.Text = s.Running ? L.T("agent.placeholderRunning") : L.T("agent.placeholder");
            bar.Refresh();
        }

        private JObj? Model()
        {
            if (st == null) return null;
            var want = st.Settings.Str("model");
            return st.Models.FirstOrDefault(m => m.Str("ref") == (want.Length > 0 ? want : st.DefaultModel)) ?? st.Models.FirstOrDefault(m => m.Str("ref") == st.DefaultModel);
        }

        private UIElement BuildBar()
        {
            if (st == null) return new Border();
            var s = st;
            var model = Model();
            Btn? modelBtn = null;
            modelBtn = K.ToolButton(model?.Str("name") ?? (s.ModelsLoading ? L.T("agent.loadingModels") : L.T("agent.model")), null, () =>
            {
                var menu = new List<MenuSpec?>();
                var prov = "";
                foreach (var m in s.Models)
                {
                    if (m.Str("provider_name") != prov)
                    {
                        prov = m.Str("provider_name");
                        menu.Add(MenuSpec.Head(prov));
                    }
                    var mref = m.Str("ref");
                    menu.Add(new MenuSpec(m.Str("name"), () => Ui.Run(() => s.SetSetting("model", mref)), Gesture: m.Num("context") > 0 ? Math.Round(m.Num("context") / 1000) + "K" : null, Checked: mref == model?.Str("ref")));
                }
                if (menu.Count == 0)
                {
                    menu.Add(new MenuSpec(s.ModelsLoading ? L.T("agent.loadingModels") : L.T("agent.noModels"), Enabled: false));
                    foreach (var e in s.ModelErrors) menu.Add(new MenuSpec(e, Enabled: false));
                    menu.Add(MenuSpec.Sep);
                    menu.Add(new MenuSpec(L.T("agent.reloadModels"), () => Ui.Run(s.LoadModels), "refresh"));
                }
                K.ShowMenuBelow(modelBtn!, menu);
            }, L.T("agent.model"));
            var efforts = model?.Strs("efforts").Where(e => e != "default").ToList() ?? new List<string>();
            Btn? effortBtn = null;
            var effort = s.Settings.Str("effort");
            effortBtn = K.ToolButton(effort.Length > 0 ? L.TOr("agent.effort." + effort, "agent.effort.label") : L.T("agent.effort.default"), "sparkle", () =>
            {
                var menu = new List<MenuSpec?> { new(L.T("agent.effort.default"), () => Ui.Run(() => s.SetSetting("effort", "")), Checked: effort.Length == 0) };
                menu.AddRange(efforts.Select(e => (MenuSpec?)new MenuSpec(L.TOr("agent.effort." + e, "agent.effort.label"), () => Ui.Run(() => s.SetSetting("effort", e)), Checked: e == effort)));
                K.ShowMenuBelow(effortBtn!, menu);
            }, L.T("agent.effort.label"));
            effortBtn.Visibility = efforts.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
            var plan = s.Settings.Str("mode") == "plan";
            var planBtn = K.IconButton("list-check", L.T("agent.planMode") + "：" + L.T("agent.planModeHint"), () => Ui.Run(() => s.SetSetting("mode", plan ? "normal" : "plan")), 15, 26, plan);
            var send = s.Running && box.Text.Trim().Length == 0
                ? K.IconButton("stop", L.T("agent.stop"), () => Ui.Run(s.Stop), 15, 28, fg: TK.Danger)
                : K.IconButton("send", L.T("agent.send"), () => Ui.Run(() => Submit("steer")), 15, 28, fg: TK.Accent);
            var row = K.Row(2, modelBtn, effortBtn, planBtn, K.Spacer(), new UsageRing(s, model), send);
            row.Margin = new Thickness(4, 0, 4, 4);
            return row;
        }

        private void OnKey(object sender, KeyEventArgs e)
        {
            var key = e.Key == Key.System ? e.SystemKey : e.Key;
            if (key == Key.Enter && !Keyboard.Modifiers.HasFlag(ModifierKeys.Shift))
            {
                e.Handled = true;
                var queue = Keyboard.Modifiers.HasFlag(ModifierKeys.Alt) && st?.Running == true;
                Ui.Run(() => Submit(queue ? "queue" : "steer"));
            }
        }

        private async Task Submit(string delivery)
        {
            var v = box.Text.Trim();
            if (v.Length == 0 || sending || st == null) return;
            sending = true;
            try
            {
                await st.Send(v, delivery);
                box.Text = "";
            }
            catch (Exception e) { Toast.Error(e); }
            finally
            {
                sending = false;
                FocusInput();
            }
        }
    }

    /// <summary>上下文用量圆环（悬停看详细数字）</summary>
    private sealed class UsageRing : FrameworkElement
    {
        private readonly double pct;

        public UsageRing(AgentStore s, JObj? model)
        {
            Width = 20;
            Height = 20;
            Margin = new Thickness(4, 0, 4, 0);
            var u = s.Usage;
            var win = model?.Num("context") is > 0 and var w ? w : u?.Num("window") ?? 0;
            var ctx = u?.Num("context") ?? 0;
            var limit = u?.Num("limit") is > 0 and var l ? l : Math.Max(win - Math.Max(win * 0.15, 16000), win * 0.75);
            pct = ctx > 0 && limit > 0 ? Math.Min(1, ctx / limit) : 0;
            var total = s.Conv?.ObjOrEmpty("usage") ?? new JObj();
            string N(double n) => n >= 10000 ? (n / 1000).ToString("0") + "K" : n.ToString("N0");
            ToolTip = new TextBlock
            {
                TextWrapping = TextWrapping.Wrap, MaxWidth = 300,
                Text = L.T("agent.usage.context", "pct", Math.Round(pct * 100), "n", N(ctx)) + "\n" +
                       L.T("agent.usage.total", "i", N(total.Num("input")), "o", N(total.Num("output")), "c", N(total.Num("cache_read")), "r", total.Num("requests")) + "\n" + L.T("agent.usage.hint"),
            };
            Visibility = ctx > 0 ? Visibility.Visible : Visibility.Collapsed;
        }

        protected override void OnRender(DrawingContext dc)
        {
            var c = new Point(10, 10);
            dc.DrawEllipse(null, Theme.PenOf(Colors2.WithAlpha(Theme.Text, 0.15), 2.5), c, 7, 7);
            if (pct <= 0) return;
            var color = pct > 0.85 ? Theme.Danger : pct > 0.65 ? Theme.Warning : Theme.Accent;
            var a = pct * 2 * Math.PI;
            var end = new Point(c.X + 7 * Math.Sin(a), c.Y - 7 * Math.Cos(a));
            var g = new StreamGeometry();
            using (var ctx = g.Open())
            {
                ctx.BeginFigure(new Point(c.X, c.Y - 7), false, false);
                if (pct >= 0.999) ctx.ArcTo(new Point(c.X - 0.01, c.Y - 7), new Size(7, 7), 0, true, SweepDirection.Clockwise, true, false);
                else ctx.ArcTo(end, new Size(7, 7), 0, pct > 0.5, SweepDirection.Clockwise, true, false);
            }
            dc.DrawGeometry(null, new Pen(Theme.BrushOf(color), 2.5) { StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round }, g);
        }
    }
}
