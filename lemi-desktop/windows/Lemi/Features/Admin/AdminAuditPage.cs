using System.Windows;
using System.Windows.Controls;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 审计日志（网页版 settings/AuditPage，spec §5.6）：实例级（「全局审计」，/admin/audit）与空间级（/workspaces/{ws}/audit，空间管理员）。
/// 按关键字（目标与详情）、来源、操作类别筛选，每次 100 条，「更多」按游标往前翻。
/// 导出 CSV 用同样的条件（服务端按时间倒序最多 10 万行、UTF-8 带 BOM），由核心把接口响应直接写进用户选的文件（file.api_to_file）。
/// 本机文件连接的记录对网络会话不可见由服务端处理（desktop.md §5.3），这里照常显示返回的数据。
/// </summary>
internal sealed class AdminAuditPage : AdminPage
{
    private static readonly string[] Sources = { "ui", "grid", "agent", "mcp", "task", "system", "cli" };
    private const int PageSize = 100;
    /// <summary>不用展开就能看全的详情长度</summary>
    private const int ShortDetail = 160;

    private readonly bool instance;
    private readonly string ws;
    private readonly List<JObj> entries = new();
    private readonly Field search;
    private readonly ComboBox sourceBox, actionBox;
    private readonly Region list;
    private DispatcherTimer? debounce;
    private bool done = true, loadingMore;
    /// <summary>筛选变了以后，早先发出的请求结果作废</summary>
    private int generation;

    public AdminAuditPage(SettingsWindow w, bool instance) : base(w)
    {
        this.instance = instance;
        ws = w.CurrentWs?.Id ?? "";
        search = new Field("", L.T("common.search"));
        search.Changed += _ =>
        {
            debounce?.Stop();
            debounce = Ui.After(300, () => Ui.Run(() => Fetch(false)));
        };
        var sources = new List<(string, string)> { ("", L.T("settings.allSources")) };
        sources.AddRange(Sources.Select(x => (x, L.T("settings.sources." + x))));
        sourceBox = K.Combo(sources, "", _ => Ui.Run(() => Fetch(false)), 120);
        actionBox = K.Combo(new[]
        {
            ("", L.T("settings.allActions")), ("sql.", "SQL"), ("auth.", L.T("settings.actAuth")), ("connection.", L.T("settings.actConn")),
            ("backup.", L.T("settings.actBackup")), ("user.", L.T("settings.actUser")), ("workspace.", L.T("settings.actWs")),
        }, "", _ => Ui.Run(() => Fetch(false)), 120);
        list = new Region(BuildList, immediate: false);
        Unloaded += (_, _) => debounce?.Stop();
    }

    private string ApiPath => instance ? "/admin/audit" : $"/workspaces/{ws}/audit";

    /// <summary>当前的筛选条件（检索与导出共用）</summary>
    private JObj Filters()
    {
        var p = new JObj();
        p.SetIf("q", search.Text.Trim());
        p.SetIf("source", K.ComboValue(sourceBox));
        p.SetIf("action", K.ComboValue(actionBox));
        return p;
    }

    protected override Task Load() => Page(false);

    /// <summary>取一页：more 为 false 时从头取</summary>
    private async Task Page(bool more)
    {
        var gen = more ? generation : ++generation;
        var p = Filters();
        p["limit"] = PageSize;
        // 游标是整数 ID，按整数文本传（服务端不认 1.0 这种写法）
        if (more && entries.Count > 0) p["before"] = entries[entries.Count - 1].Str("id");
        var got = (await Core.Get(S.Id, ApiPath, p)).ArrOrEmpty("entries").Objs().ToList();
        if (gen != generation) return;
        if (!more) entries.Clear();
        entries.AddRange(got);
        done = got.Count < PageSize;
    }

    /// <summary>筛选变了、刷新、更多：只重建列表（筛选框保持焦点）</summary>
    private async Task Fetch(bool more)
    {
        if (more)
        {
            if (loadingMore) return;
            loadingMore = true;
            list.Refresh();
        }
        Notice.Clear();
        try { await Page(more); }
        catch (Exception e) { Notice.Error(e); }
        finally { loadingMore = false; }
        list.Refresh();
    }

    protected override UIElement Build()
    {
        list.Refresh();
        Btn? export = null;
        export = K.Button(L.T("client.audit.export_csv"), () => Ui.Run(() => AdminUi.Busy(export!, Export)), "download");
        return K.Col(10,
            K.Row(8, K.Width(search, 220), sourceBox, actionBox, K.Spacer(),
                K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(() => Fetch(false)), 15, 26),
                export),
            list);
    }

    private UIElement BuildList()
    {
        UIElement content;
        if (entries.Count == 0) content = K.Margin(K.Center(K.Faint(L.T("common.empty"), 12)), 12, 16, 12, 16);
        else
        {
            var rows = K.Col(0);
            for (var i = 0; i < entries.Count; i++) rows.Children.Add(Row(entries[i], i > 0));
            content = rows;
        }
        var card = K.Box(content, TK.Bg, 6, TK.Border);
        UIElement? more = done ? null : K.Center(loadingMore ? K.Spin(16) : (FrameworkElement)K.Button(L.T("common.more"), () => Ui.Run(() => Fetch(true))));
        return K.Col(10, card, more);
    }

    /// <summary>一条记录：时间、来源、操作、目标、用户、IP；详情（SQL 或其余字段）；错误。失败的记录淡红底（同网页版）</summary>
    private UIElement Row(JObj e, bool separator)
    {
        var src = e.Str("source");
        var srcKey = "settings.sources." + src;
        var target = e.Str("target");
        var top = K.Row(8,
            K.Text(AdminUi.Stamp(e.Num("at")), 11.5, TK.Text3),
            K.Badge(L.Has(srcKey) ? L.T(srcKey) : src),
            K.Semi(e.Str("action"), 12),
            K.Grow(K.Tip(K.Text(target, 12, TK.Text2), target)),
            K.Text(e.Str("username") is { Length: > 0 } un ? un : "—", 11.5, TK.Text3),
            K.Text(e.Str("ip"), 11.5, TK.Text3, mono: true));
        var parts = new List<UIElement?> { top };
        var detail = Detail(e.Str("detail"));
        if (detail.Length > 0) parts.Add(DetailView(detail));
        if (e.Str("error").Length > 0) parts.Add(K.Text(e.Str("error"), 12, TK.Danger, wrap: true));
        return K.Box(K.Col(4, parts.ToArray()), e.Bool("ok") ? null : TK.DangerSoft, 0, separator ? TK.Border : null,
            new Thickness(12, 7, 12, 7), new Thickness(0, 1, 0, 0));
    }

    /// <summary>详情：SQL 记录显示语句，其余显示 JSON（同网页版）</summary>
    private static string Detail(string raw)
    {
        if (raw.Length == 0 || !Json.TryParse(raw, out var v) || v is not JObj o) return "";
        if (o.Str("sql") is { Length: > 0 } sql) return sql;
        return o.Count > 0 ? Json.Stringify(o) : "";
    }

    /// <summary>短详情直接显示；长的先显示一行，点开看全文（可选中复制）</summary>
    private static UIElement DetailView(string text)
    {
        if (text.Length <= ShortDetail && text.IndexOf('\n') < 0) return AdminUi.Selectable(text, 11.5, TK.Text2, mono: true);
        var host = new Border();
        var expanded = false;
        void Render()
        {
            if (!expanded)
            {
                var line = text.Replace("\r", "").Replace('\n', ' ');
                var b = new Btn { CornerRadius = new CornerRadius(3), Padding = new Thickness(0, 1, 4, 1), NormalKey = null,
                    Child = K.Row(4, K.Icon("chevron-right", 12, TK.Text3), K.Grow(K.Text(line, 11.5, TK.Text2, mono: true))) };
                b.UpdateLook();
                b.Click += () => { expanded = true; Render(); };
                host.Child = K.Tip(b, L.T("win.admin.expand"));
            }
            else
            {
                var collapse = K.IconButton("chevron-down", L.T("win.admin.collapse"), () => { expanded = false; Render(); }, 12, 18, fg: TK.Text3);
                host.Child = K.Row(4, K.Top(collapse), K.Grow(AdminUi.Selectable(text, 11.5, TK.Text2, mono: true)));
            }
        }
        Render();
        return host;
    }

    /// <summary>按当前筛选导出 CSV：选保存位置 → 核心调用导出接口并写文件</summary>
    private async Task Export()
    {
        Notice.Clear();
        var dlg = new Microsoft.Win32.SaveFileDialog
        {
            FileName = "lemi-audit-" + DateTime.Now.ToString("yyyyMMdd-HHmmss", System.Globalization.CultureInfo.InvariantCulture) + ".csv",
            Filter = "CSV|*.csv|*.*|*.*",
            DefaultExt = ".csv",
            OverwritePrompt = true,
        };
        if (dlg.ShowDialog(Window.GetWindow(this)) != true) return;
        try
        {
            var r = await Core.Obj("file.api_to_file", Json.O("server", S.Id, "method", "GET", "path", "/api/v1" + ApiPath + "/export.csv", "query", Filters(), "dest", dlg.FileName));
            Notice.Success(L.T("client.file.download_done", "path", r.Str("path", dlg.FileName)));
        }
        catch (Exception e) { Notice.Error(e); }
    }
}
