using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 对象树库节点与文件夹节点的「新建键」（网页版 NewKeyDialog.vue，docs/drivers/redis.md §10）：键名（文件夹预填它的前缀）、类型、按类型的值、TTL；
/// 先 /actions 预览将执行的命令，确认后执行，完成后刷新对象树并打开新键。
/// </summary>
internal sealed class RedisNewKeyDialog
{
    private readonly NodeContext ctx;
    private readonly RedisDialog d;
    private readonly Field name;
    private readonly ComboBox type;
    private readonly Field text, lines, ttl;
    private readonly RedisPairsEditor pairs;
    private readonly Region body;
    private string step = "form", err = "";
    private JObj? plan;
    private JObj paramsSent = new();
    private bool busy;

    /// <summary>建好的键（对话框关闭后）：库号与键名</summary>
    public (string Db, string Key)? Created;

    private string Db => ctx.Db.Length > 0 ? ctx.Db : ctx.Node.Str("name");

    public RedisNewKeyDialog(NodeContext ctx)
    {
        this.ctx = ctx;
        // 文件夹节点：键名预填它的前缀（path 第二段，例如 user:）
        var prefix = ctx.Node.Str("kind") == "folder" && ctx.Node.ArrOrEmpty("path").Count > 1 ? Json.AsString(ctx.Node.ArrOrEmpty("path")[1]) : "";
        name = new Field(prefix, "", mono: true);
        type = K.Combo(RedisModel.NewKeyTypes.Select(t => (t, RedisModel.TypeLabel(t))), "string", _ => Ui.Post(OnType), 150);
        text = new Field("", "", mono: true, multiline: true) { Height = 140 };
        lines = new Field("", L.T("redis.newKey.linesPh"), mono: true, multiline: true) { Height = 140 };
        pairs = new RedisPairsEditor(L.T("redis.newKey.fieldPh"), L.T("redis.newKey.valuePh"), L.T("redis.newKey.addRow"));
        ttl = new Field("", L.T("redis.newKey.ttlPh"), mono: true);
        d = new RedisDialog(L.T("redis.newKey.title", "db", "db" + Db), 600);
        body = new Region(Build);
        d.SetBody(body);
        name.Submitted += () => Ui.Run(Preview);
        ttl.Submitted += () => Ui.Run(Preview);
        Footer();
        d.Loaded += (_, _) =>
        {
            name.FocusInput();
            name.Box.CaretIndex = name.Text.Length;
            name.Box.SelectionLength = 0;
        };
    }

    public bool Show() => d.ShowModal() && Created != null;

    /// <summary>自测：对话框的内容（不弹窗）</summary>
    public FrameworkElement Root => d.Root;

    private string Type => K.ComboValue(type);

    private void OnType()
    {
        pairs.SetPlaceholders(Type == "zset" ? L.T("redis.newKey.memberPh") : L.T("redis.newKey.fieldPh"), Type == "zset" ? L.T("redis.newKey.scorePh") : L.T("redis.newKey.valuePh"));
        text.Placeholder = Type == "ReJSON-RL" ? "{\"name\": \"alice\"}" : "";
        err = "";
        body.Refresh();
    }

    private UIElement Build()
    {
        if (step == "preview") return PreviewView();
        var top = new Grid();
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1.6, GridUnitType.Star) });
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(12) });
        top.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        var n = RedisKit.Labeled(L.T("redis.newKey.name"), name);
        var t = RedisKit.Labeled(L.T("redis.newKey.type"), type);
        top.Children.Add(n);
        Grid.SetColumn(t, 2);
        top.Children.Add(t);
        UIElement value = Type switch
        {
            "string" or "ReJSON-RL" => RedisKit.Labeled(L.T("redis.newKey.value"), text),
            "list" or "set" => RedisKit.Labeled(L.T("redis.newKey.value"), lines),
            _ => RedisKit.Labeled(L.T("redis.newKey.value"), pairs),
        };
        return K.Col(14, top, value, RedisKit.Labeled(L.T("redis.newKey.ttl"), ttl), err.Length > 0 ? RedisKit.ErrorBox(err) : null);
    }

    private UIElement PreviewView()
    {
        var items = new List<UIElement?>();
        if (plan != null)
        {
            foreach (var w in plan.Strs("warnings")) items.Add(RedisKit.Note("warning", w, TK.Warning));
            var st = plan.Strs("statements");
            if (!plan.Bool("atomic", true) && st.Count > 1) items.Add(RedisKit.Note("warning", L.T("table.nonAtomic"), TK.Warning));
            if (st.Count > 0) items.Add(RedisKit.Code(st, ctx.Conn.Language, 260));
        }
        if (err.Length > 0) items.Add(RedisKit.ErrorBox(err));
        return K.Col(10, items);
    }

    private void Footer()
    {
        d.Footer.Children.Clear();
        if (busy) d.Footer.Children.Add(K.Spin(14));
        if (step == "form")
        {
            d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
            d.AddButton(L.T("explorer.actPreview"), () => Ui.Run(Preview), BtnKind.Primary, "code").IsEnabled = !busy;
            return;
        }
        d.AddButton(L.T("common.back"), () =>
        {
            step = "form";
            err = "";
            body.Refresh();
            Footer();
        }, BtnKind.Ghost, "chevron-left").IsEnabled = !busy;
        d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
        var run = d.AddButton(L.T("redis.newKey.create"), () => Ui.Run(Run), ctx.Conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play");
        run.IsEnabled = !busy && plan != null && plan.Strs("statements").Count > 0;
    }

    private void SetBusy(bool on)
    {
        busy = on;
        d.Busy = on;
        body.Refresh();
        Footer();
    }

    /// <summary>表单 → /actions 的参数；不合法时设 err 返回 null</summary>
    private JObj? Params()
    {
        if (name.Text.Length == 0)
        {
            err = L.T("redis.newKey.needName");
            return null;
        }
        string value;
        try { value = RedisModel.NewKeyValue(Type, text.Text, pairs.Pairs, lines.Text); }
        catch (RedisModel.InputError e)
        {
            err = L.T(e.Message);
            return null;
        }
        var p = Json.O("name", name.Text, "type", Type, "value", value);
        var s = ttl.Text.Trim();
        if (s.Length > 0)
        {
            if (!long.TryParse(s, out var n) || n <= 0 && n != -1)
            {
                err = L.T("redis.key.badTtl");
                return null;
            }
            if (n > 0) p["ttl"] = n;
        }
        return p;
    }

    private JObj Body(bool execute) => Json.O("action", "new_key", "db", Db, "table", ctx.Table, "params", paramsSent, "execute", execute);

    private async Task Preview()
    {
        if (busy || step != "form") return;
        err = "";
        var p = Params();
        if (p == null)
        {
            body.Refresh();
            return;
        }
        paramsSent = p;
        SetBusy(true);
        try
        {
            plan = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(false));
            step = "preview";
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
    }

    private async Task Run()
    {
        if (busy || plan == null) return;
        if (!RedisKit.ProdOk(ctx.Conn)) return;
        SetBusy(true);
        err = "";
        var ok = false;
        try
        {
            var r = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(true));
            if (RedisKit.PlanFailure(r) is { } f) err = f;
            else
            {
                Toast.Success(L.T("redis.newKey.created", "name", paramsSent.Str("name")));
                Created = (Db, paramsSent.Str("name"));
                ok = true;
            }
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
        if (ok) d.Accept();
    }
}

/// <summary>
/// 按模式删除键（网页版 DeleteKeysDialog.vue，docs/drivers/redis.md §10）：先 /actions 预览统计匹配数量与示例键，
/// 输入匹配数量确认后执行（SCAN + UNLINK 逐批，不在同一事务里）；生产库再确认一次。改了模式要重新统计。
/// </summary>
internal sealed class RedisDeleteKeysDialog
{
    private readonly NodeContext ctx;
    private readonly RedisDialog d;
    private readonly Field pattern, typed;
    private readonly Btn scan;
    private readonly Region body;
    private JObj? plan;
    private string counted = "", err = "";
    private bool busy, done;

    private string Db => ctx.Db.Length > 0 ? ctx.Db : ctx.Node.Str("name");
    private long Count => plan?.Long("count") ?? 0;
    private bool CanRun => plan != null && Count > 0 && counted == pattern.Text && typed.Text.Trim() == Count.ToString();

    public RedisDeleteKeysDialog(NodeContext ctx)
    {
        this.ctx = ctx;
        // 文件夹节点：模式预填它自己的键模式（ref.table）
        pattern = new Field(ctx.Node.Str("kind") == "folder" ? ctx.Table : "", L.T("redis.deleteKeys.patternPh"), mono: true);
        typed = new Field("", "", mono: true);
        scan = K.Button(L.T("redis.deleteKeys.scan"), () => Ui.Run(Scan), "search");
        d = new RedisDialog(L.T("redis.deleteKeys.title", "db", "db" + Db), 600);
        body = new Region(Build);
        pattern.Changed += _ =>
        {
            // 改了模式：之前的统计作废（模式输入框不在重建的区域里，输入不会丢焦点）
            if (plan == null && err.Length == 0) return;
            plan = null;
            err = "";
            typed.Text = "";
            body.Refresh();
            Footer();
        };
        pattern.Submitted += () => Ui.Run(Scan);
        typed.Changed += _ => Footer();
        typed.Submitted += () => Ui.Run(Run);
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.Children.Add(RedisKit.Labeled(L.T("redis.deleteKeys.pattern"), pattern));
        scan.Margin = new Thickness(8, 0, 0, 0);
        scan.VerticalAlignment = VerticalAlignment.Bottom;
        Grid.SetColumn(scan, 1);
        g.Children.Add(scan);
        d.SetBody(K.Col(12, g, body));
        Footer();
        d.Loaded += (_, _) => pattern.FocusInput();
    }

    public bool Show() => d.ShowModal() && done;

    private UIElement? Build()
    {
        var items = new List<UIElement?>();
        if (plan != null)
        {
            var n = Count;
            items.Add(n > 0
                ? RedisKit.Note("warning", L.T("redis.deleteKeys.count", "n", RedisModel.Int(n)), TK.Warning, 13.5, true)
                : RedisKit.Note("info", L.T("redis.deleteKeys.none"), TK.Text2, 13));
            foreach (var w in plan.Strs("warnings"))
            {
                var t = K.Text(w, 12.5, TK.Text2, wrap: true);
                items.Add(t);
            }
            var st = plan.Strs("statements");
            if (n > 0 && st.Count > 0) items.Add(RedisKit.Code(st, ctx.Conn.Language, 160));
            if (n > 0) items.Add(RedisKit.Labeled(L.T("redis.deleteKeys.confirm", "n", n), typed));
        }
        if (err.Length > 0) items.Add(RedisKit.ErrorBox(err));
        return items.Count == 0 ? null : K.Col(12, items);
    }

    private void Footer()
    {
        d.Footer.Children.Clear();
        if (busy) d.Footer.Children.Add(K.Spin(14));
        d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
        d.AddButton(L.T("redis.deleteKeys.run"), () => Ui.Run(Run), BtnKind.Danger, "trash").IsEnabled = !busy && CanRun;
    }

    private JObj Body(bool execute) => Json.O("action", "delete_keys", "db", Db, "table", ctx.Table, "params", Json.O("pattern", pattern.Text), "execute", execute);

    private void SetBusy(bool on)
    {
        busy = on;
        d.Busy = on;
        scan.IsEnabled = !on;
        pattern.IsEnabled = !on;
        body.Refresh();
        Footer();
    }

    private async Task Scan()
    {
        if (busy) return;
        err = "";
        if (pattern.Text.Trim().Length == 0)
        {
            err = L.T("redis.deleteKeys.needPattern");
            body.Refresh();
            return;
        }
        SetBusy(true);
        try
        {
            var p = pattern.Text;
            plan = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(false));
            counted = p;
            typed.Text = "";
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
        if (Count > 0) Ui.Post(() => typed.FocusInput(), System.Windows.Threading.DispatcherPriority.Input);
    }

    private async Task Run()
    {
        if (busy || !CanRun) return;
        if (!RedisKit.ProdOk(ctx.Conn)) return;
        SetBusy(true);
        err = "";
        try
        {
            var r = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(true));
            if (RedisKit.PlanFailure(r) is { } f) err = f;
            else
            {
                Toast.Success(L.T("redis.deleteKeys.done"));
                done = true;
            }
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
        if (done) d.Accept();
    }
}

/// <summary>
/// 清空逻辑库（网页版 FlushDialog.vue，docs/drivers/redis.md §10）：先 /actions 预览得到键数与将执行的 FLUSHDB，
/// 输入 db&lt;库号&gt; 确认后执行；生产库再确认一次。
/// </summary>
internal sealed class RedisFlushDialog
{
    private readonly NodeContext ctx;
    private readonly RedisDialog d;
    private readonly Field typed;
    private readonly Region body;
    private JObj? plan;
    private string err = "";
    private bool busy, done;

    private string Db => ctx.Db.Length > 0 ? ctx.Db : ctx.Node.Str("name");
    private string Label => "db" + Db;
    private bool CanRun => plan != null && plan.Strs("statements").Count > 0 && typed.Text.Trim() == Label;

    public RedisFlushDialog(NodeContext ctx)
    {
        this.ctx = ctx;
        typed = new Field("", "", mono: true);
        typed.Changed += _ => Footer();
        typed.Submitted += () => Ui.Run(Run);
        d = new RedisDialog(L.T("redis.flush.title", "db", Label), 520);
        body = new Region(Build);
        d.SetBody(body);
        Footer();
        d.Loaded += (_, _) => Ui.Run(Preview);
    }

    public bool Show() => d.ShowModal() && done;

    private UIElement Build()
    {
        var items = new List<UIElement?>();
        if (busy && plan == null) items.Add(K.Row(8, K.Spin(14), K.Faint(L.T("common.loading"), 12.5)));
        if (plan != null)
        {
            items.Add(RedisKit.Note("warning", L.T("redis.flush.keys", "db", Label, "n", RedisModel.Int(plan.Long("count"))), TK.Danger, 13.5, true));
            foreach (var w in plan.Strs("warnings")) items.Add(K.Text(w, 12.5, TK.Text2, wrap: true));
            var st = plan.Strs("statements");
            if (st.Count > 0) items.Add(RedisKit.Code(st, ctx.Conn.Language, 140));
            items.Add(RedisKit.Labeled(L.T("redis.flush.confirm", "db", Label), typed));
        }
        if (err.Length > 0) items.Add(RedisKit.ErrorBox(err));
        return K.Col(12, items);
    }

    private void Footer()
    {
        d.Footer.Children.Clear();
        if (busy && plan != null) d.Footer.Children.Add(K.Spin(14));
        d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
        d.AddButton(L.T("redis.flush.run"), () => Ui.Run(Run), BtnKind.Danger, "trash").IsEnabled = !busy && CanRun;
    }

    private JObj Body(bool execute) => Json.O("action", "flush", "db", Db, "table", "", "execute", execute);

    private void SetBusy(bool on)
    {
        busy = on;
        d.Busy = on;
        body.Refresh();
        Footer();
    }

    private async Task Preview()
    {
        SetBusy(true);
        try { plan = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(false)); }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
        if (plan != null) Ui.Post(() => typed.FocusInput(), System.Windows.Threading.DispatcherPriority.Input);
    }

    private async Task Run()
    {
        if (busy || !CanRun) return;
        if (!RedisKit.ProdOk(ctx.Conn)) return;
        SetBusy(true);
        err = "";
        try
        {
            var r = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", Body(true));
            if (RedisKit.PlanFailure(r) is { } f) err = f;
            else
            {
                Toast.Success(L.T("redis.flush.done", "db", Label));
                done = true;
            }
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetBusy(false); }
        if (done) d.Accept();
    }
}
