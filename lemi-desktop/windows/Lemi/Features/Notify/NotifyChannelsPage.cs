using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 设置 → 通知渠道（网页版 notify/ChannelsPage.vue，spec §15、§23.4）：渠道列表（启停、测试发送、编辑、删除）与发送记录（分页加载）。
/// 查看要空间查看者，修改要空间管理员。
/// </summary>
internal sealed class NotifyChannelsPage : Border
{
    private readonly ServerInfo server;
    private readonly WorkspaceInfo ws;
    private readonly NotifyChannels store;
    private readonly Region listView, logsView;
    private List<JObj> logs = new();
    private string cursor = "", logsError = "", testing = "";
    private bool logsLoaded, logsLoading;

    /// <summary>设置窗口里的页面：服务器没连上时只显示说明</summary>
    public static FrameworkElement Create(SettingsWindow w)
    {
        var s = w.CurrentServer;
        var ws = w.CurrentWs;
        if (s == null || !s.Connected || ws == null) return K.Faint(L.T("win.settings.serverOffline"), 12, true);
        return new NotifyChannelsPage(s, ws);
    }

    private NotifyChannelsPage(ServerInfo server, WorkspaceInfo ws)
    {
        this.server = server;
        this.ws = ws;
        store = NotifyChannels.For(server.Id, ws.Id);
        listView = new Region(BuildList).On(store.Changed);
        logsView = new Region(BuildLogs);
        var canEdit = ws.AtLeast("admin");
        var channelsHead = K.Row(6,
            K.Semi(L.T("notify.channels"), 13),
            K.Info(L.T("notify.channelsIntro") + "\n\n" + L.T("notify.personal")),
            K.Spacer(),
            canEdit ? K.Primary(L.T("notify.new"), () => Edit(null), "plus") : null);
        var logsHead = K.Row(6, K.Semi(L.T("notify.logs"), 13), K.Spacer(), K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(() => LoadLogs(true)), 15));
        var channels = K.Col(10, channelsHead, listView);
        channels.Margin = new Thickness(0, 0, 0, 26);
        Child = K.Col(0, channels, K.Col(10, logsHead, logsView));
        Ui.Run(() => store.Load(true));
        Ui.Run(() => LoadLogs(true));
    }

    private bool CanEdit => ws.AtLeast("admin");

    // ================= 渠道 =================

    private UIElement BuildList()
    {
        if (store.Error.Length > 0 && store.List.Count == 0)
            return K.Col(6, K.Error(store.Error), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(() => store.Load(true)))));
        if (!store.Loaded) return K.Left(K.Spin(16));
        if (store.List.Count == 0) return Card(ReportsModule.Empty(L.T("notify.empty"), "bell"));
        var col = K.Col(0);
        foreach (var c in store.List)
        {
            if (col.Children.Count > 0) col.Children.Add(K.HLine());
            col.Children.Add(Row(c));
        }
        return Card(col);
    }

    private static Border Card(UIElement content)
    {
        var b = K.Box(content, TK.Bg, 7, TK.Border);
        b.ClipToBounds = true;
        return b;
    }

    private FrameworkElement Row(JObj c)
    {
        var id = c.Str("id");
        var on = c.Bool("enabled", true);
        var sub = string.Join(" · ", new[] { NotifyChannels.NameOf(store.Kind(c.Str("kind"))), c.Str("url_host"), store.EventsText(c) }.Where(x => x.Length > 0));
        var items = new List<UIElement?>
        {
            K.Icon(NotifyChannels.IconOf(c.Str("kind")), 16, TK.Text2),
            K.Grow(K.Col(2, K.Text(c.Str("name"), 13, on ? TK.Text : TK.Text3, FontWeights.SemiBold), K.Faint(sub, 11.5))),
        };
        if (CanEdit)
        {
            var sw = new ToggleSwitch(on);
            sw.Changed += v => Ui.Run(() => Toggle(c, v));
            AutomationProperties2.SetName(sw, L.T("common.enabled"));
            K.Tip(sw, on ? L.T("common.enabled") : L.T("common.disabled"));
            items.Add(sw);
            var test = K.Button(L.T("notify.test"), () => Ui.Run(() => Test(c)), kind: BtnKind.Ghost);
            if (testing == id)
            {
                test.Child = K.Row(6, K.Spin(12), K.Label(L.T("notify.testing")));
                test.IsEnabled = false;
            }
            items.Add(test);
            items.Add(K.IconButton("edit", L.T("common.edit"), () => Edit(c), 15));
            items.Add(K.IconButton("trash", L.T("common.delete"), () => Ui.Run(() => Remove(c)), 15));
        }
        var row = K.Row(10, items);
        row.Margin = new Thickness(12, 9, 8, 9);
        return row;
    }

    private void Edit(JObj? c)
    {
        if (NotifyChannelEditor.Open(store, c, this)) Ui.Run(() => LoadLogs(true));
    }

    private async Task Toggle(JObj c, bool on)
    {
        try
        {
            await Core.Put(server.Id, $"/workspaces/{ws.Id}/notify/channels/{c.Str("id")}",
                Json.O("name", c.Str("name"), "kind", c.Str("kind"), "enabled", on, "config", c.ObjOrEmpty("config").Clone()));
        }
        catch (Exception e) { Toast.Error(e); }
        await store.Load(true);
    }

    private async Task Test(JObj c)
    {
        var id = c.Str("id");
        if (testing.Length > 0) return;
        testing = id;
        listView.Refresh();
        try
        {
            var r = await Core.Post(server.Id, $"/workspaces/{ws.Id}/notify/channels/{id}/test");
            Toast.Success(L.T("notify.testOk", "ms", r.Num("latency_ms")));
        }
        catch (Exception e) { Toast.Error(L.T("notify.testFailed", "e", Errors.Text(e))); }
        finally
        {
            testing = "";
            listView.Refresh();
            await LoadLogs(true);
        }
    }

    private async Task Remove(JObj c)
    {
        if (!Dialogs.Confirm(L.T("common.delete"), L.T("notify.deleteConfirm", "name", c.Str("name")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(server.Id, $"/workspaces/{ws.Id}/notify/channels/{c.Str("id")}");
            await store.Load(true);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 发送记录 =================

    private async Task LoadLogs(bool reset)
    {
        if (logsLoading && !reset) return;
        logsLoading = true;
        if (!reset) logsView.Refresh();
        try
        {
            var q = Json.O("limit", "30");
            if (!reset && cursor.Length > 0) q["cursor"] = cursor;
            var r = await Core.Get(server.Id, $"/workspaces/{ws.Id}/notify/logs", q);
            var page = r.ArrOrEmpty("logs").Objs().ToList();
            logs = reset ? page : logs.Concat(page).ToList();
            cursor = r.Str("next_cursor");
            logsError = "";
        }
        catch (Exception e) { logsError = Errors.Text(e); }
        logsLoading = false;
        logsLoaded = true;
        logsView.Refresh();
    }

    private UIElement BuildLogs()
    {
        if (logsError.Length > 0 && logs.Count == 0) return K.Col(6, K.Error(logsError), K.Left(K.Link(L.T("common.retry"), () => Ui.Run(() => LoadLogs(true)))));
        if (!logsLoaded) return K.Left(K.Spin(16));
        if (logs.Count == 0) return Card(ReportsModule.Empty(L.T("notify.logsEmpty")));
        var col = K.Col(0);
        foreach (var l in logs)
        {
            if (col.Children.Count > 0) col.Children.Add(K.HLine());
            var status = l.Str("status");
            var (fg, bg) = status switch
            {
                "ok" => (TK.Success, TK.Hover),
                "failed" => (TK.Danger, TK.DangerSoft),
                _ => (TK.Accent, TK.AccentSoft),
            };
            var badge = K.Badge(L.Has("notify.logStatus." + status) ? L.T("notify.logStatus." + status) : status, fg, bg);
            badge.VerticalAlignment = VerticalAlignment.Top;
            badge.Margin = new Thickness(0, 2, 0, 0);
            var attempts = l.Int("attempts");
            var sub = l.Str("channel_name") + " · " + ReportsModule.Date(l.Num("created_at"), true) + (attempts > 1 ? " · " + L.T("notify.attempts", "n", attempts) : "");
            var main = K.Col(2,
                K.Text(l.Str("title"), 12.5, TK.Text),
                K.Faint(sub, 11.5),
                l.Str("error").Length > 0 ? K.Text(l.Str("error"), 12, TK.Danger, wrap: true) : null);
            if (l.Str("message").Length > 0) K.Tip(main, l.Str("message"));
            var row = K.Row(10, badge, K.Grow(main));
            row.Margin = new Thickness(12, 9, 12, 9);
            col.Children.Add(row);
        }
        if (cursor.Length > 0)
        {
            var more = logsLoading
                ? (UIElement)K.Center(K.Spin(14))
                : K.Center(K.Button(L.T("backup.runs.loadMore"), () => Ui.Run(() => LoadLogs(false)), kind: BtnKind.Ghost));
            col.Children.Add(K.HLine());
            col.Children.Add(K.Margin((FrameworkElement)more, 0, 6, 0, 6));
        }
        return Card(col);
    }
}
