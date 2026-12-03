using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Input;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 健康检查标签（网页版 health/HealthView.vue，spec §14、§23.3）：每个服务器 + 工作空间一个。
/// 左边连接列表（状态、延迟、上次检查），右边所选连接的状态与立即检查、色块时间线（今天 / 7 天 / 30 天）、可用率等汇总、
/// 延迟曲线、检查设置（管理员可改）、最近的检查记录（只看失败、加载更多）。实时消息 health 更新列表与记录，并在 1.5 秒后刷新时间线。
/// </summary>
internal sealed class HealthTab : TabPage
{
    public override string Kind => "health";
    public override string Icon => "pulse";

    /// <summary>选中的连接，随标签保存</summary>
    public string Selected = "";
    private string range = "day";

    private readonly List<JObj> items = new();
    private bool loaded, listLoading;
    private string listError = "";
    private JObj? tl;
    private bool tlLoading;
    private string tlError = "";
    private readonly List<JObj> checks = new();
    private string cursor = "";
    private bool checksLoaded, moreLoading, onlyFailed;
    private string checksError = "";
    private JObj? cfg;
    private bool cfgCustom, saving, checking;
    private string saveError = "", actionError = "";
    private int listSeq, tlSeq, checksSeq, cfgSeq;
    /// <summary>正在显示（或正在取）哪个连接的详情</summary>
    private string detailFor = "";
    private readonly object connsKey = new();

    private Region navList = null!, detail = null!, head = null!, timeline = null!, config = null!, recent = null!;
    private ScrollViewer detailScroll = null!;
    private HealthTimelineBar bar = null!;
    private HealthLatencyChart chart = null!;
    private ToggleSwitch? cfgEnabled;
    private Field? cfgInterval, cfgTimeout, cfgThreshold;
    private HealthChannelPicker? cfgChannels;
    private IDisposable? eventSub, stateSub;
    private DispatcherTimer? tlTimer;
    private bool closed;

    private WorkspaceInfo? Ws => AppState.Workspace(ServerId, WorkspaceId);
    private bool AtLeast(string role) => Ws?.AtLeast(role) == true;
    private string Base => $"/workspaces/{WorkspaceId}/health";
    private JObj? Current => Selected.Length == 0 ? null : items.FirstOrDefault(x => x.Str("connection_id") == Selected);

    protected override FrameworkElement Build()
    {
        bar = new HealthTimelineBar { Describe = Describe };
        chart = new HealthLatencyChart();
        head = new Region(BuildHead);
        timeline = new Region(BuildTimeline);
        config = new Region(BuildConfig);
        recent = new Region(BuildRecent);
        var column = K.Col(0, head, timeline, config, recent);
        column.Margin = new Thickness(32, 22, 32, 48);
        column.MaxWidth = 1040;
        column.HorizontalAlignment = HorizontalAlignment.Left;
        detailScroll = K.Scroll(column);
        detail = new Region(BuildDetail);
        navList = new Region(BuildNavList);

        // 切换主题：图例小方块、状态徽标的浅底色跟着换
        Theme.Changed.Watch(timeline, timeline.Invalidate);
        Theme.Changed.Watch(head, head.Invalidate);
        // 连接增删改后列表跟着变
        AppState.ConnsChanged.Watch(navList, () => Ui.Coalesce(connsKey, () => Ui.Run(LoadList)));
        // 服务器信息更新（重新登录、角色变化）：「立即检查」与设置能不能改跟着变
        AppState.ServersChanged.Watch(head, () =>
        {
            head.Invalidate();
            if (cfg != null && cfgEnabled != null && cfgEnabled.IsEnabled != AtLeast("admin"))
            {
                BuildConfigControls();
                config.Invalidate();
            }
        });
        eventSub = Core.On("server.event", OnEvent);
        stateSub = Core.On("server.state", OnServerState);

        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(BuildNav());
        Grid.SetColumn(detail, 1);
        g.Children.Add(detail);
        Ui.Run(async () =>
        {
            await LoadList();
            if (Current != null && detailFor != Selected) await LoadDetail();
        });
        return g;
    }

    // ================= 数据 =================

    private async Task LoadList()
    {
        if (closed) return;
        var my = ++listSeq;
        listLoading = true;
        navList.Invalidate();
        try
        {
            var r = await Core.Get(ServerId, Base);
            if (my != listSeq) return;
            items.Clear();
            items.AddRange(r.ArrOrEmpty("connections").Objs());
            listError = "";
            if (Selected.Length == 0 && items.Count > 0)
            {
                Selected = items[0].Str("connection_id");
                Workbench.Current?.Persist();
                if (detailFor != Selected) Ui.Run(LoadDetail);
            }
        }
        catch (Exception e)
        {
            if (my == listSeq) listError = Errors.Text(e);
        }
        finally
        {
            if (my == listSeq)
            {
                loaded = true;
                listLoading = false;
                navList.Invalidate();
                detail.Invalidate();
                head.Invalidate();
            }
        }
    }

    private async Task LoadDetail()
    {
        detailFor = Selected;
        tl = null;
        tlError = "";
        checks.Clear();
        cursor = "";
        checksLoaded = false;
        checksError = "";
        cfg = null;
        actionError = "";
        saveError = "";
        head.Invalidate();
        timeline.Invalidate();
        config.Invalidate();
        recent.Invalidate();
        if (Selected.Length == 0 || closed) return;
        await Task.WhenAll(LoadTimeline(), LoadChecks(true), LoadConfig());
    }

    private async Task LoadTimeline()
    {
        var id = Selected;
        if (id.Length == 0 || closed) return;
        var my = ++tlSeq;
        tlLoading = true;
        timeline.Invalidate();
        try
        {
            var q = Json.O("range", range);
            // 按本机时区分「今天」与自然日：tz 取 core.hello 的 timezone（IANA 名，本机内核与远程服务器都认）；
            // 核心取不到本机时区（timezone_guessed）时不传，由服务器按自己的时区分格；服务器不认这个名字时去掉 tz 再取一次
            var tz = Core.Hello.Bool("timezone_guessed") ? "" : Core.Hello.Str("timezone");
            if (tz.Length > 0) q["tz"] = tz;
            JObj r;
            try { r = await Core.Get(ServerId, $"{Base}/{id}/timeline", q); }
            catch (CoreError e) when (tz.Length > 0 && e.Code == "bad_request")
            {
                q.Remove("tz");
                r = await Core.Get(ServerId, $"{Base}/{id}/timeline", q);
            }
            if (my != tlSeq || id != Selected) return;
            tl = r;
            tlError = "";
            var buckets = r.ArrOrEmpty("buckets").Objs().ToList();
            bar.SetBuckets(buckets);
            // 曲线的点用本机墙上时间的文字（核心按字面显示，§8.5），刻度与提示因此是本机时间
            chart.SetData(
                buckets.Select(b => HealthUi.Date(b.Num("start"), true)).ToList(),
                buckets.Select(b => HealthUi.N(b, "avg_latency_ms")).ToList(),
                buckets.Select(b => HealthUi.N(b, "p95_latency_ms")).ToList(),
                r.Str("step") == "hour");
        }
        catch (Exception e)
        {
            if (my == tlSeq && id == Selected)
            {
                tl = null;
                tlError = Errors.Text(e);
            }
        }
        finally
        {
            if (my == tlSeq)
            {
                tlLoading = false;
                timeline.Invalidate();
            }
        }
    }

    private async Task LoadChecks(bool reset)
    {
        var id = Selected;
        if (id.Length == 0 || closed) return;
        var my = ++checksSeq;
        if (!reset) moreLoading = true;
        recent.Invalidate();
        try
        {
            var q = Json.O("limit", "30");
            if (onlyFailed) q["failed"] = "1";
            if (!reset && cursor.Length > 0) q["cursor"] = cursor;
            var r = await Core.Get(ServerId, $"{Base}/{id}/checks", q);
            if (my != checksSeq || id != Selected) return;
            if (reset) checks.Clear();
            checks.AddRange(r.ArrOrEmpty("checks").Objs());
            cursor = r.Str("next_cursor");
            if (cursor == "0") cursor = "";
            checksLoaded = true;
            checksError = "";
        }
        catch (Exception e)
        {
            if (my == checksSeq && id == Selected) checksError = Errors.Text(e);
        }
        finally
        {
            if (my == checksSeq)
            {
                moreLoading = false;
                recent.Invalidate();
            }
        }
    }

    private async Task LoadConfig()
    {
        var id = Selected;
        if (id.Length == 0 || closed) return;
        var my = ++cfgSeq;
        try
        {
            var r = await Core.Get(ServerId, $"{Base}/{id}/config");
            if (my != cfgSeq || id != Selected) return;
            cfg = (r.Obj("config") ?? new JObj()).Clone();
            cfgCustom = r.Bool("custom");
            BuildConfigControls();
        }
        catch (Exception e)
        {
            // 没有读权限等：不显示设置块（同网页版）
            Log.Error("取健康检查设置失败：" + e.Message);
            if (my == cfgSeq && id == Selected) cfg = null;
        }
        finally
        {
            if (my == cfgSeq) config.Invalidate();
        }
    }

    private async Task CheckNow()
    {
        var id = Selected;
        if (id.Length == 0 || checking) return;
        checking = true;
        actionError = "";
        head.Invalidate();
        try
        {
            await Core.Post(ServerId, $"{Base}/{id}/check");
            await Task.WhenAll(LoadList(), LoadChecks(true), LoadTimeline());
        }
        catch (Exception e) { actionError = Errors.Text(e); }
        finally
        {
            checking = false;
            head.Invalidate();
        }
    }

    private async Task SaveConfig()
    {
        var id = Selected;
        if (cfg == null || id.Length == 0 || saving) return;
        saving = true;
        saveError = "";
        config.Invalidate();
        try
        {
            var body = Json.O(
                "enabled", cfgEnabled?.IsOn ?? cfg.Bool("enabled", true),
                "interval_sec", NumOf(cfgInterval),
                "timeout_sec", NumOf(cfgTimeout),
                "fail_threshold", NumOf(cfgThreshold),
                "channels", cfgChannels?.Selected ?? cfg.Strs("channels"));
            var r = await Core.Put(ServerId, $"{Base}/{id}/config", body);
            Toast.Success(L.T("common.saved"));
            if (id == Selected)
            {
                cfgCustom = true;
                if (r.Obj("config") is { } c) cfg = c.Clone();
            }
            await LoadList();
            PushTreeHealth();
        }
        catch (Exception e) { saveError = Errors.Text(e); }
        finally
        {
            saving = false;
            config.Invalidate();
        }
    }

    private static double NumOf(Field? f) =>
        f != null && double.TryParse(f.Text.Trim(), System.Globalization.NumberStyles.Float, System.Globalization.CultureInfo.InvariantCulture, out var n) ? n : 0;

    /// <summary>对象树连接上的状态点跟着更新（同网页版保存设置后的 loadHealth）</summary>
    private void PushTreeHealth()
    {
        foreach (var it in items)
        {
            var cid = it.Str("connection_id");
            var st = it.Str("status");
            if (cid.Length > 0 && st.Length > 0) AppState.Health[cid] = st;
        }
        AppState.HealthChanged.Notify();
    }

    private void RefreshAll()
    {
        Ui.Run(async () =>
        {
            await LoadList();
            if (Current != null) await Task.WhenAll(LoadTimeline(), LoadChecks(true));
        });
    }

    /// <summary>选中一个连接（对象树「健康状态」打开时也走这里）</summary>
    public void Select(string id)
    {
        if (id.Length == 0 || id == Selected) return;
        Selected = id;
        Workbench.Current?.Persist();
        if (!HasView) return;
        navList.Invalidate();
        detail.Invalidate();
        Ui.Run(LoadDetail);
    }

    // ================= 实时消息 =================

    /// <summary>server.event 的 health：{workspace_id, connection_id, at, ok, latency_ms, error, status, fails, manual}</summary>
    private void OnEvent(JObj p)
    {
        if (closed || p.Str("server") != ServerId || p.Str("t") != "health") return;
        var d = p.ObjOrEmpty("d");
        if (d.Str("workspace_id") is { Length: > 0 } w && w != WorkspaceId) return;
        var id = d.Str("connection_id");
        var ok = d.Bool("ok");
        if (items.FirstOrDefault(x => x.Str("connection_id") == id) is { } it)
        {
            it["status"] = d.Str("status");
            it["fails"] = d["fails"];
            it["last_check_at"] = d["at"];
            if (ok) it["last_latency_ms"] = d["latency_ms"];
            it["last_error"] = ok ? "" : d.Str("error");
            navList.Invalidate();
            if (id == Selected) head.Invalidate();
        }
        if (id != Selected || id.Length == 0) return;
        // 同一次检查可能已经在刚取回的记录里（立即检查之后），按时间去重
        var at = d.Num("at");
        if ((!onlyFailed || !ok) && !checks.Any(c => c.Num("at") == at && c.Bool("ok") == ok))
        {
            checks.Insert(0, Json.O("id", d["at"], "at", d["at"], "ok", ok, "latency_ms", d["latency_ms"], "error", d.Str("error"), "status", d.Str("status"), "manual", d.Bool("manual")));
            if (checks.Count > 200) checks.RemoveRange(200, checks.Count - 200);
            checksLoaded = true;
            recent.Invalidate();
        }
        tlTimer?.Stop();
        tlTimer = Ui.After(1500, () => Ui.Run(LoadTimeline));
    }

    /// <summary>实时通道断开重连后可能错过了状态变化：重新读一次</summary>
    private void OnServerState(JObj p)
    {
        if (closed || p.Str("server") != ServerId || p.Str("state") != "connected") return;
        RefreshAll();
    }

    // ================= 界面 =================

    private FrameworkElement BuildNav()
    {
        var refresh = K.IconButton("refresh", L.T("common.refresh") + " (F5)", RefreshAll, 15, 24);
        var top = K.Row(4, K.Semi(L.T("health.title"), 12.5), K.Info(L.T("health.intro")), K.Spacer(), refresh);
        top.Height = 38;
        top.Margin = new Thickness(12, 0, 6, 0);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(top);
        var sv = K.Scroll(navList);
        Grid.SetRow(sv, 1);
        g.Children.Add(sv);
        var box = K.Box(g, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 1, 0));
        box.Width = 270;
        return box;
    }

    private UIElement BuildNavList()
    {
        var col = new StackPanel { Margin = new Thickness(0, 0, 0, 8) };
        if (listLoading && !loaded) col.Children.Add(K.Margin(K.Spin(14), 14, 6, 0, 6));
        if (listError.Length > 0) col.Children.Add(K.Margin(K.Error(listError), 12, 4, 12, 8));
        foreach (var it in items) col.Children.Add(NavItem(it));
        if (loaded && items.Count == 0 && listError.Length == 0) col.Children.Add(K.Margin(K.Faint(L.T("health.empty"), 12), 14, 6, 14, 6));
        return col;
    }

    private FrameworkElement NavItem(JObj it)
    {
        var id = it.Str("connection_id");
        var st = HealthUi.StatusOf(it);
        var sub = L.TOr("health.status." + st, "health.status.unknown");
        if (it.Bool("enabled", true) && it.Num("last_check_at") > 0)
        {
            if (it.Str("status") == "up") sub += " · " + HealthUi.Ms(it.Num("last_latency_ms"));
            sub += " · " + Fmt.Relative(it.Num("last_check_at"));
        }
        var content = K.Row(10, HealthUi.Dot(st, 8), K.Grow(K.Col(1, K.Text(it.Str("name"), 12.5, TK.Text), K.Faint(sub, 11.5))));
        var b = new Btn
        {
            Child = content, Padding = new Thickness(8, 5, 8, 5), Margin = new Thickness(6, 0, 6, 1), CornerRadius = new CornerRadius(5),
            ActiveKey = TK.AccentSoft, Active = id == Selected,
        };
        b.UpdateLook();
        b.Click += () => Select(id);
        AutomationProperties2.SetName(b, it.Str("name"));
        return b;
    }

    private UIElement BuildDetail()
    {
        if (Current != null) return detailScroll;
        if (!loaded) return EmptyState(null, L.T("common.loading"));
        return EmptyState("pulse", L.T(items.Count > 0 ? "health.pick" : "health.empty"));
    }

    /// <summary>右侧的空状态（没选连接、空间里没有连接）</summary>
    private static FrameworkElement EmptyState(string? icon, string text)
    {
        FrameworkElement mark;
        if (icon == null) mark = K.Spin(18);
        else
        {
            var i = K.Icon(icon, 28, TK.Text3);
            i.Stroke = 1.3;
            mark = i;
        }
        mark.HorizontalAlignment = HorizontalAlignment.Center;
        var t = K.Text(text, 12.5, TK.Text3, wrap: true);
        t.TextAlignment = TextAlignment.Center;
        t.HorizontalAlignment = HorizontalAlignment.Center;
        var col = K.Col(10, mark, t);
        col.HorizontalAlignment = HorizontalAlignment.Center;
        col.VerticalAlignment = VerticalAlignment.Center;
        return col;
    }

    private UIElement? BuildHead()
    {
        if (Current is not { } it) return null;
        var st = HealthUi.StatusOf(it);
        var title = K.Text(it.Str("name"), 18, TK.Text, FontWeights.SemiBold);
        title.MaxWidth = 560;
        K.Tip(title, it.Str("name"));
        // 状态徽标：在线为绿字浅绿底、下线为红字浅红底（颜色表 success_soft / danger_soft），其余为中性
        var badge = K.Badge(L.TOr("health.status." + st, "health.status.unknown"), st == "up" ? TK.Success : st == "down" ? TK.Danger : TK.Text2,
            st == "down" ? TK.DangerSoft : TK.Hover, 11);
        if (st == "up") badge.Background = Theme.BrushOf(Theme.SuccessSoft);
        Btn? check = null;
        if (AtLeast("member"))
        {
            check = K.Button(L.T(checking ? "health.checking" : "health.checkNow"), () => Ui.Run(CheckNow), "pulse");
            check.IsEnabled = !checking;
        }
        var row = K.Row(8, HealthUi.Dot(st, 10), title, badge, K.Spacer(), checking ? K.Spin(13) : null, check);

        var facts = new WrapPanel { Margin = new Thickness(18, 0, 0, 0) };
        void Fact(UIElement e)
        {
            if (e is FrameworkElement fe) fe.Margin = new Thickness(0, 0, 16, 2);
            facts.Children.Add(e);
        }
        var at = it.Num("last_check_at");
        Fact(K.Text(at > 0 ? L.T("health.lastCheck", "t", Fmt.Relative(at)) : L.T("health.never"), 12.5, TK.Text2));
        if (at > 0 && it.Str("status") == "up") Fact(K.Text(L.T("health.latency") + " " + HealthUi.Ms(it.Num("last_latency_ms")), 12.5, TK.Text2));
        if (it.Str("last_error") is { Length: > 0 } err)
        {
            var e = K.Text(err, 12.5, TK.Danger);
            e.MaxWidth = 640;
            K.Tip(e, err);
            Fact(e);
        }
        if (actionError.Length > 0)
        {
            var e = K.Text(actionError, 12.5, TK.Danger, wrap: true);
            e.MaxWidth = 640;
            Fact(e);
        }
        var col = K.Col(8, row, facts);
        col.Margin = new Thickness(0, 0, 0, 22);
        return col;
    }

    /// <summary>
    /// 色块的悬停提示：时间（按小时带时分）；可用率前的色点是该段的状态色（health.*），平均与 P95 延迟前的色点与延迟曲线同色（chart.monitor）
    /// </summary>
    private (string Title, List<HealthUi.TipRow> Rows) Describe(JObj b)
    {
        var hourly = tl?.Str("step") == "hour";
        var when = HealthUi.Date(b.Num("start"), hourly);
        var status = HealthUi.BucketStatus(b);
        if (b.Num("checks") <= 0) return (when, new List<HealthUi.TipRow> { new(Theme.Health("none"), L.T("health.bucket.none"), "") });
        return (when, new List<HealthUi.TipRow>
        {
            new(Theme.Health(status), L.T("health.uptime"), HealthUi.Pct(HealthUi.N(b, "uptime"))),
            new(null, L.T("health.checks"), Json.FormatNumber(b.Num("checks"))),
            new(null, L.T("health.failures"), Json.FormatNumber(b.Num("failures"))),
            new(HealthUi.Monitor(0), L.T("health.avgLatency"), HealthUi.Ms(HealthUi.N(b, "avg_latency_ms"))),
            new(HealthUi.Monitor(1), L.T("health.p95"), HealthUi.Ms(HealthUi.N(b, "p95_latency_ms"))),
        });
    }

    private UIElement? BuildTimeline()
    {
        if (Current == null) return null;
        var seg = new Segmented(new[] { ("day", L.T("health.range.day")), ("7d", L.T("health.range.7d")), ("30d", L.T("health.range.30d")) }, range);
        seg.Changed += v =>
        {
            range = v;
            Workbench.Current?.Persist();
            Ui.Run(LoadTimeline);
        };
        var items2 = new List<UIElement?> { K.Row(8, K.Semi(L.T("health.timeline"), 13.5), tlLoading ? K.Spin(12) : null, K.Spacer(), seg) };
        if (tl != null)
        {
            var buckets = tl.ArrOrEmpty("buckets").Objs().ToList();
            var hourly = tl.Str("step") == "hour";
            items2.Add(Summary(tl.ObjOrEmpty("summary")));
            var first = buckets.Count > 0 ? HealthUi.Date(buckets[0].Num("start")).Substring(5) : "";
            var last = buckets.Count > 0 ? HealthUi.Date(buckets[buckets.Count - 1].Num("start")).Substring(5) : "";
            var axis = new Grid();
            var a1 = K.Text(hourly ? "00:00" : first, 11, TK.Text3);
            var a2 = K.Text(hourly ? "23:00" : last, 11, TK.Text3);
            a1.HorizontalAlignment = HorizontalAlignment.Left;
            a2.HorizontalAlignment = HorizontalAlignment.Right;
            axis.Children.Add(a1);
            axis.Children.Add(a2);
            var legend = new WrapPanel { Margin = new Thickness(0, 4, 0, 0) };
            foreach (var s in new[] { "up", "partial", "down", "none" })
            {
                var sq = new Border { Width = 10, Height = 10, CornerRadius = new CornerRadius(2), Background = Theme.BrushOf(Theme.Health(s)), VerticalAlignment = VerticalAlignment.Center };
                var entry = K.Row(5, sq, K.Text(L.T("health.bucket." + s), 11.5, TK.Text2));
                entry.Margin = new Thickness(0, 0, 14, 0);
                legend.Children.Add(entry);
            }
            items2.Add(K.Col(4, bar, axis, legend));
            items2.Add(K.Margin(K.Semi(L.T("health.latencyChart"), 13.5), 0, 10, 0, 0));
            items2.Add(K.Box(chart, null, 6, TK.Border, new Thickness(10, 10, 10, 6)));
        }
        else if (tlError.Length > 0) items2.Add(K.Error(tlError, 12.5));
        else items2.Add(K.Faint(L.T("common.loading"), 12.5));
        var col = K.Col(10, items2);
        col.Margin = new Thickness(0, 0, 0, 28);
        return col;
    }

    /// <summary>汇总：可用率、检查次数、失败次数、平均延迟、P95 延迟</summary>
    private static FrameworkElement Summary(JObj s)
    {
        var g = new UniformGrid { Columns = 5 };
        void Cell(string label, string value, bool bad = false)
        {
            var v = K.Text(value, 15, bad ? TK.Danger : TK.Text, FontWeights.SemiBold);
            var c = K.Box(K.Col(2, K.Faint(label, 11.5), v), null, 6, TK.Border, new Thickness(10, 8, 10, 8));
            c.Margin = new Thickness(0, 0, g.Children.Count < 4 ? 8 : 0, 0);
            g.Children.Add(c);
        }
        Cell(L.T("health.uptime"), HealthUi.Pct(HealthUi.N(s, "uptime")));
        Cell(L.T("health.checks"), Json.FormatNumber(s.Num("checks")));
        Cell(L.T("health.failures"), Json.FormatNumber(s.Num("failures")), s.Num("failures") > 0);
        Cell(L.T("health.avgLatency"), HealthUi.Ms(HealthUi.N(s, "avg_latency_ms")));
        Cell(L.T("health.p95"), HealthUi.Ms(HealthUi.N(s, "p95_latency_ms")));
        return g;
    }

    private void BuildConfigControls()
    {
        if (cfg == null) return;
        var admin = AtLeast("admin");
        Field Num(double v)
        {
            var f = new Field(Json.FormatNumber(v)) { Width = 140, HorizontalAlignment = HorizontalAlignment.Left, IsEnabled = admin };
            f.Box.PreviewTextInput += (_, e) => e.Handled = !e.Text.All(char.IsDigit);
            f.Submitted += () => Ui.Run(SaveConfig);
            return f;
        }
        cfgEnabled = new ToggleSwitch(cfg.Bool("enabled", true)) { IsEnabled = admin };
        cfgInterval = Num(cfg.Num("interval_sec", 60));
        cfgTimeout = Num(cfg.Num("timeout_sec", 10));
        cfgThreshold = Num(cfg.Num("fail_threshold", 3));
        cfgChannels = new HealthChannelPicker(ServerId, WorkspaceId, cfg.Strs("channels"), admin) { IsEnabled = admin, HorizontalAlignment = HorizontalAlignment.Left, MinWidth = 260 };
    }

    private UIElement? BuildConfig()
    {
        if (Current == null || cfg == null || cfgEnabled == null || cfgInterval == null || cfgTimeout == null || cfgThreshold == null || cfgChannels == null) return null;
        var admin = AtLeast("admin");
        var title = K.Row(6, K.Semi(L.T("health.config"), 13.5),
            cfgCustom ? null : K.Badge(L.T("win.health.default")), cfgCustom ? null : K.Info(L.T("health.defaultHint")));
        var enabled = K.Row(8, cfgEnabled, K.Text(L.T("health.enabled"), 12.5, TK.Text));
        const double lw = 196;
        var form = K.Col(0,
            K.FormRow(L.T("health.interval"), cfgInterval, L.T("health.intervalHelp"), lw),
            K.FormRow(L.T("health.timeout"), cfgTimeout, L.T("health.timeoutHelp"), lw),
            K.FormRow(L.T("health.threshold"), cfgThreshold, null, lw),
            K.FormRow(L.T("health.channels"), cfgChannels, null, lw));
        Flex? save = null;
        if (admin)
        {
            var b = K.Primary(L.T("common.save"), () => Ui.Run(SaveConfig), "check");
            b.IsEnabled = !saving;
            var err = saveError.Length > 0 ? K.Error(saveError, 12.5) : null;
            if (err != null) err.MaxWidth = 560;
            save = K.Row(8, b, saving ? K.Spin(13) : null, err);
            save.HorizontalAlignment = HorizontalAlignment.Left;
            save.Margin = new Thickness(lw, 2, 0, 0);
        }
        var col = K.Col(10, title, enabled, form, save);
        col.Margin = new Thickness(0, 0, 0, 28);
        return col;
    }

    private UIElement? BuildRecent()
    {
        if (Current == null) return null;
        var sw = new ToggleSwitch(onlyFailed);
        sw.Changed += v =>
        {
            onlyFailed = v;
            Ui.Run(() => LoadChecks(true));
        };
        var top = K.Row(8, K.Semi(L.T("health.recent"), 13.5), K.Spacer(), sw, K.Text(L.T("health.onlyFailed"), 12, TK.Text2));
        UIElement body;
        if (checks.Count == 0)
        {
            UIElement msg = checksError.Length > 0 ? K.Error(checksError, 12.5) : K.Faint(L.T(checksLoaded ? "health.noData" : "common.loading"), 12.5);
            body = K.Box(msg, null, 6, TK.Border, new Thickness(14, 12, 14, 12));
        }
        else
        {
            var list = new StackPanel();
            for (var i = 0; i < checks.Count; i++)
            {
                if (i > 0) list.Children.Add(K.HLine());
                list.Children.Add(CheckRow(checks[i]));
            }
            if (cursor.Length > 0)
            {
                list.Children.Add(K.HLine());
                var more = K.Button(L.T("health.loadMore"), () => Ui.Run(() => LoadChecks(false)), null, BtnKind.Ghost);
                more.IsEnabled = !moreLoading;
                more.HorizontalAlignment = HorizontalAlignment.Center;
                more.Margin = new Thickness(0, 6, 0, 6);
                list.Children.Add(more);
            }
            if (checksError.Length > 0) list.Children.Add(K.Margin(K.Error(checksError, 12.5), 12, 6, 12, 8));
            body = K.Box(list, null, 6, TK.Border);
        }
        return K.Col(10, top, body);
    }

    private static FrameworkElement CheckRow(JObj c)
    {
        var ok = c.Bool("ok");
        var when = K.Text(HealthUi.Date(c.Num("at"), true), 12, TK.Text2);
        var lat = K.Text(ok ? HealthUi.Ms(c.Num("latency_ms")) : L.T("health.fail"), 12, TK.Text);
        lat.Width = 72;
        TextBlock? err = null;
        if (c.Str("error") is { Length: > 0 } e)
        {
            err = K.Text(e, 12, TK.Danger);
            K.Tip(err, e);
        }
        var row = K.Row(10, HealthUi.Dot(ok ? "up" : "down", 8), when, lat, c.Bool("manual") ? K.Badge(L.T("health.manual")) : null, err == null ? null : K.Grow(err));
        row.Margin = new Thickness(12, 7, 12, 7);
        return row;
    }

    // ================= 生命周期 =================

    public override JObj Persist()
    {
        var o = base.Persist();
        o["selected"] = Selected;
        o["range"] = range;
        return o;
    }

    public override void Restore(JObj o)
    {
        Selected = o.Str("selected");
        range = o.Str("range", "day") is "day" or "7d" or "30d" ? o.Str("range", "day") : "day";
    }

    public override void OnClosed()
    {
        closed = true;
        eventSub?.Dispose();
        stateSub?.Dispose();
        tlTimer?.Stop();
    }

    public override void OnKey(KeyEventArgs e)
    {
        if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None && HasView)
        {
            e.Handled = true;
            RefreshAll();
        }
    }
}
