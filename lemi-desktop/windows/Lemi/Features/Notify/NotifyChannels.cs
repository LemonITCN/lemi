using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 一个工作空间的通知渠道缓存（网页版 notify/store.ts）：渠道清单、渠道类型描述（kinds，按类型渲染表单）、事件清单、是否配置了系统邮件服务器。
/// 通知渠道设置页、定时任务的通知渠道选择共用；备份计划、健康检查选渠道也可以用 NotifyChannelPicker。
/// </summary>
internal sealed class NotifyChannels
{
    private static readonly Dictionary<string, NotifyChannels> All = new();

    public static NotifyChannels For(string server, string ws)
    {
        var key = server + "/" + ws;
        if (!All.TryGetValue(key, out var s)) All[key] = s = new NotifyChannels(server, ws);
        return s;
    }

    public readonly string Server, Ws;
    public readonly Observable Changed = new();
    public List<JObj> List = new();
    public List<JObj> Kinds = new();
    public List<JObj> Events = new();
    public bool SystemSmtp, Loaded;
    public string Error = "";
    private Task? loading;

    private NotifyChannels(string server, string ws)
    {
        Server = server;
        Ws = ws;
    }

    /// <summary>取渠道类型与渠道清单（已经取过且不强制时直接用缓存）；出错时记在 Error 里，不抛异常</summary>
    public Task Load(bool force = false)
    {
        if (!force && Loaded) return Task.CompletedTask;
        if (!force && loading != null) return loading;
        // DoLoad 可能同步就结束（核心没就绪时请求立即失败）：那时它的 finally 已经先跑过，不能再把结束了的任务记成「进行中」
        var t = DoLoad();
        loading = t.IsCompleted ? null : t;
        return t;
    }

    private async Task DoLoad()
    {
        try
        {
            var tk = Core.Get(Server, $"/workspaces/{Ws}/notify/kinds");
            var tc = Core.Get(Server, $"/workspaces/{Ws}/notify/channels");
            await Task.WhenAll(tk, tc);
            var k = tk.Result;
            Kinds = k.ArrOrEmpty("kinds").Objs().ToList();
            Events = k.ArrOrEmpty("events").Objs().ToList();
            SystemSmtp = k.Bool("system_smtp");
            List = tc.Result.ArrOrEmpty("channels").Objs().ToList();
            Loaded = true;
            Error = "";
        }
        catch (Exception e) { Error = Errors.Text(e); }
        finally
        {
            loading = null;
            Changed.Notify();
        }
    }

    public JObj? Kind(string id) => Kinds.FirstOrDefault(k => k.Str("id") == id);
    public JObj? ById(string id) => List.FirstOrDefault(c => c.Str("id") == id);

    /// <summary>渠道类型、事件的名称按界面语言（服务端给中英两个名称）</summary>
    public static string NameOf(JObj? o) => o == null ? "" : L.IsZh ? o.Str("name") : o.Str("name_en", o.Str("name"));

    public static string IconOf(string kind) => kind switch { "email" => "mail", "webhook" => "link", _ => "bell" };

    /// <summary>渠道订阅的事件（空 = 全部事件）</summary>
    public string EventsText(JObj channel)
    {
        var ids = channel.Strs("events");
        if (ids.Count == 0) return L.T("notify.eventsAll");
        return string.Join(L.IsZh ? "、" : ", ", ids.Select(id => Events.FirstOrDefault(e => e.Str("id") == id) is { } e ? NameOf(e) : id));
    }
}

/// <summary>
/// 选择通知渠道（多选，网页版 notify/ChannelPicker.vue）：显示已选渠道，点开勾选；还没有渠道时空间管理员可以去设置里新建。
/// 已经不存在（或看不到）的渠道 ID 也列出来，可以取消勾选。
/// </summary>
internal sealed class NotifyChannelPicker : Btn
{
    private readonly NotifyChannels store;
    private readonly List<string> value;
    private readonly Popup popup = new() { StaysOpen = false, AllowsTransparency = true, Placement = PlacementMode.Bottom, PopupAnimation = PopupAnimation.Fade, VerticalOffset = 2 };
    private DateTime closedAt;
    public event Action? Changed;

    public NotifyChannelPicker(NotifyChannels store, IEnumerable<string> selected)
    {
        this.store = store;
        value = selected.Where(x => x.Length > 0).Distinct().ToList();
        CornerRadius = new CornerRadius(5);
        BorderThickness = new Thickness(1);
        Padding = new Thickness(6, 3, 6, 3);
        MinHeight = 28;
        NormalKey = TK.Input;
        HoverKey = TK.Input;
        PressedKey = TK.Input;
        BorderKey = TK.BorderStrong;
        HoverBorderKey = TK.Text3;
        popup.PlacementTarget = this;
        popup.Closed += (_, _) => closedAt = DateTime.UtcNow;
        Click += Open;
        AutomationProperties2.SetName(this, L.T("notify.pickChannels"));
        store.Changed.Watch(this, Render);
        Render();
        Ui.Run(() => store.Load());
    }

    public List<string> Value => value.ToList();

    private void Render()
    {
        var chips = new WrapPanel { VerticalAlignment = VerticalAlignment.Center };
        foreach (var id in value)
        {
            var c = store.ById(id);
            var chip = K.Box(K.Row(4, K.Icon("bell", 11, TK.Text2), K.Text(c?.Str("name") ?? id, 11.5, c == null ? TK.Text3 : TK.Text, mono: c == null)),
                TK.Hover, 10, null, new Thickness(7, 1, 8, 2));
            chip.Margin = new Thickness(0, 1, 4, 1);
            chips.Children.Add(chip);
        }
        if (value.Count == 0) chips.Children.Add(K.Text(L.T("notify.none"), 12, TK.Text3));
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.Children.Add(chips);
        var caret = K.Icon("chevron-down", 13, TK.Text3);
        caret.Margin = new Thickness(6, 0, 0, 0);
        Grid.SetColumn(caret, 1);
        g.Children.Add(caret);
        Child = g;
        UpdateLook();
    }

    private void Toggle(string id, bool on)
    {
        if (on && !value.Contains(id)) value.Add(id);
        else if (!on) value.Remove(id);
        Render();
        Changed?.Invoke();
    }

    private void Open()
    {
        if (popup.IsOpen || (DateTime.UtcNow - closedAt).TotalMilliseconds < 250) return;
        var col = K.Col(1);
        if (store.List.Count == 0)
        {
            var empty = K.Col(6, K.Text(store.Error.Length > 0 ? store.Error : L.T("notify.noChannels"), 12, store.Error.Length > 0 ? TK.Danger : TK.Text3, wrap: true));
            if (AppState.Workspace(store.Server, store.Ws)?.AtLeast("admin") == true)
                empty.Children.Add(K.Left(K.Link(L.T("notify.manageChannels"), () =>
                {
                    popup.IsOpen = false;
                    SettingsWindow.Open("notify-channels", store.Server, store.Ws);
                })));
            empty.Margin = new Thickness(6, 4, 6, 4);
            col.Children.Add(empty);
        }
        foreach (var c in store.List)
        {
            var id = c.Str("id");
            col.Children.Add(Option(id, c.Str("name"), NotifyChannels.NameOf(store.Kind(c.Str("kind"))), c.Bool("enabled", true)));
        }
        // 已选但清单里没有的（已删除或看不到）
        foreach (var id in value.Where(v => store.ById(v) == null).ToList()) col.Children.Add(Option(id, id, "", false));
        var sv = K.Scroll(col);
        sv.MaxHeight = 300;
        var card = K.Box(sv, TK.Elevated, 6, TK.Border, new Thickness(4));
        card.MinWidth = Math.Max(240, ActualWidth);
        card.MaxWidth = 420;
        card.Margin = new Thickness(0, 0, 8, 8);
        card.Effect = new System.Windows.Media.Effects.DropShadowEffect { BlurRadius = 12, ShadowDepth = 2, Direction = 270, Opacity = 0.18, Color = Colors.Black };
        card.LayoutTransform = new ScaleTransform(Theme.Zoom, Theme.Zoom);
        card.SetResourceReference(TextBlock.FontFamilyProperty, TK.UiFont);
        popup.Child = card;
        popup.IsOpen = true;
    }

    private FrameworkElement Option(string id, string name, string kind, bool enabled)
    {
        var cb = new CheckBox
        {
            IsChecked = value.Contains(id), VerticalAlignment = VerticalAlignment.Center,
            Content = K.Text(name, 12.5, enabled ? TK.Text : TK.Text3, mono: name == id),
        };
        cb.Checked += (_, _) => Toggle(id, true);
        cb.Unchecked += (_, _) => Toggle(id, false);
        var row = K.Row(8, K.Grow(cb), kind.Length > 0 ? K.Faint(kind, 11) : null);
        var b = new Btn { Padding = new Thickness(8, 5, 8, 5), CornerRadius = new CornerRadius(4), Child = row };
        b.UpdateLook();
        b.Click += () => cb.IsChecked = cb.IsChecked != true;
        return b;
    }
}
