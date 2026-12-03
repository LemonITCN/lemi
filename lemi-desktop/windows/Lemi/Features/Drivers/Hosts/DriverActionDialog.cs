using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 对象树上的管理动作（网页版 explorer/ActionDialog.vue，docs/drivers.md §3、§12.8）：填参数 → POST /connections/{cid}/actions
/// 预览将执行的命令（不在同一事务里、提醒、影响的对象数）→ 确认后执行；执行失败时报告第几步失败、前面几步已执行。
/// 没有参数的动作打开就预览。危险动作（删除、清空、按模式删键、清空库）在执行前输入对象名确认，生产库再确认一次。
/// 执行完成后的 result（新建 API Key 的密钥等）由调用方交给 DriverHosts.ShowPlanResult 显示一次。
/// </summary>
internal sealed class DriverActionDialog : Dialog
{
    private readonly NodeContext ctx;
    private readonly string action;
    private readonly List<ActionField> fields;
    private readonly Dictionary<string, Func<string>> values = new(StringComparer.Ordinal);
    private readonly bool danger;
    private readonly Border host = new();
    private FrameworkElement? form;
    private string step;
    private JObj? plan;
    private JObj parameters = new();
    private bool busy, executing;

    /// <summary>执行成功（调用方据此刷新对象树）</summary>
    public bool Done { get; private set; }
    /// <summary>执行响应里的 result（只给这一次看）</summary>
    public object? PlanResult { get; private set; }

    public DriverActionDialog(NodeContext ctx, string action, List<ActionField> fields)
        : base(TitleOf(ctx, action), 600)
    {
        this.ctx = ctx;
        this.action = action;
        this.fields = fields;
        danger = NavRules.DangerActions.Contains(action);
        step = fields.Count > 0 ? "form" : "preview";
        if (fields.Count > 0) form = BuildForm();
        SetBody(host);
        Render();
        if (step == "preview") Loaded += (_, _) => Ui.Run(Preview);
    }

    /// <summary>对话框标题（网页版 explorer.actTitle.&lt;动作&gt;，没有时用菜单文字）</summary>
    private static string TitleOf(NodeContext ctx, string action)
    {
        var key = "explorer.actTitle." + action;
        return L.Has(key) ? L.T(key, "name", ctx.Node.Str("name")) : NavRules.ActionLabel(action).TrimEnd('…');
    }

    private static string FieldLabel(ActionField f)
    {
        var key = f.Label.Length > 0 ? f.Label : "explorer.actField." + f.Key;
        return L.Has(key) ? L.T(key) : f.Key;
    }

    // ---------- 参数表单 ----------

    private FrameworkElement BuildForm()
    {
        var col = K.Col(0);
        foreach (var f in fields)
        {
            UIElement control;
            switch (f.Type)
            {
                case "select":
                {
                    var opts = f.Options.Select(o => (o, o)).ToList();
                    var cb = K.Combo(opts, f.Value.Length > 0 ? f.Value : f.Options.FirstOrDefault() ?? "");
                    values[f.Key] = () => K.ComboValue(cb);
                    control = cb;
                    break;
                }
                case "textarea":
                case "json":
                {
                    var box = new Field(f.Value, f.Placeholder, mono: true, multiline: true) { Height = f.Type == "json" ? 120 : 96 };
                    box.Box.AcceptsTab = true;
                    values[f.Key] = () => box.Text;
                    control = box;
                    break;
                }
                default:
                {
                    var box = new Field(f.Value, f.Placeholder, mono: true) { Height = 28 };
                    box.Submitted += () => Ui.Run(Preview);
                    values[f.Key] = () => box.Text;
                    control = box;
                    break;
                }
            }
            col.Children.Add(K.FormRow(FieldLabel(f) + (f.Required ? " *" : ""), control, null, 128, f.Type is "textarea" or "json"));
        }
        Loaded += (_, _) =>
        {
            if (col.Children.Count > 0 && col.Children[0] is Grid g && g.Children.OfType<Field>().FirstOrDefault() is { } first) first.FocusInput();
        };
        return col;
    }

    // ---------- 预览与执行 ----------

    private JObj RequestBody(bool execute)
    {
        var r = ctx.Node.ObjOrEmpty("ref");
        var b = Json.O("action", action, "db", r.Str("db"), "table", r.Str("table"), "params", parameters, "execute", execute);
        if (r.Str("catalog").Length > 0) b["catalog"] = r.Str("catalog");
        return b;
    }

    private async Task Preview()
    {
        if (busy) return;
        ClearError();
        try
        {
            parameters = ActionField.Params(fields, values.ToDictionary(kv => kv.Key, kv => kv.Value()));
        }
        catch (ArgumentException e)
        {
            var f = fields.FirstOrDefault(x => x.Key == e.Message);
            ShowError(L.T("explorer.actFieldBad", "field", f != null ? FieldLabel(f) : e.Message));
            return;
        }
        busy = true;
        Render();
        try
        {
            plan = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", RequestBody(false));
            step = "preview";
        }
        catch (Exception e)
        {
            // 有参数时停在表单上改参数
            ShowError(e);
            if (fields.Count == 0) step = "preview";
        }
        finally { busy = false; }
        Render();
    }

    private List<string> Statements => plan?.Strs("statements") ?? new List<string>();

    private bool CanRun => plan != null && Statements.Count > 0 && !busy;

    private async Task Execute()
    {
        if (!CanRun) return;
        var c = ctx.Conn;
        if (danger)
        {
            // 输入对象名确认（同网页版 confirmNameOf：节点的 name）
            var name = ctx.Node.Str("name");
            var shown = Statements.Take(12).ToList();
            var text = string.Join("\n", shown) + (Statements.Count > shown.Count ? "\n…" : "");
            if (!Dialogs.TypeToConfirm(Title, L.T("win.driver.dangerHint") + "\n\n" + text, name, NavRules.ActionLabel(action).TrimEnd('…'),
                    L.T("explorer.actTypeName", "name", name))) return;
            if (c.IsProd && !Dialogs.Confirm(L.T("dataio.prodDangerTitle"), L.T("explorer.actProdHint", "conn", c.Name), L.T("common.confirm"), true)) return;
        }
        busy = executing = true;
        ClearError();
        Render();
        try
        {
            var r = await Core.Post(c.Server.Id, $"/connections/{c.Id}/actions", RequestBody(true));
            if (r.Int("failed_at", -1) >= 0)
            {
                ShowError(L.T("explorer.actFailed", "n", r.Int("failed_at") + 1, "applied", r.Int("applied"), "err", r.Str("error")));
                // 前面几步已经执行：完成后照样刷新对象树
                if (r.Int("applied") > 0) Done = true;
                return;
            }
            Done = true;
            PlanResult = r["result"];
            Toast.Success(L.T("explorer.actDone", "name", ctx.Node.Str("name")));
            busy = executing = false;
            Accept();
        }
        catch (Exception e) { ShowError(e); }
        finally
        {
            busy = executing = false;
            if (IsLoaded) Render();
        }
    }

    protected override bool CanCancel() => !executing;

    // ---------- 界面 ----------

    private void Render()
    {
        Footer.Children.Clear();
        if (step == "form")
        {
            host.Child = form;
            AddButton(L.T("common.cancel"), Cancel);
            var pv = AddButton(L.T("explorer.actPreview"), () => Ui.Run(Preview), BtnKind.Primary);
            pv.IsEnabled = !busy;
            return;
        }
        host.Child = PreviewBody();
        if (fields.Count > 0)
        {
            var back = AddButton(L.T("common.back"), () => { step = "form"; ClearError(); Render(); }, BtnKind.Ghost, "chevron-left");
            back.IsEnabled = !busy;
        }
        AddButton(L.T("common.cancel"), Cancel).IsEnabled = !executing;
        var run = AddButton(L.T("explorer.actRun"), () => Ui.Run(Execute), danger || ctx.Conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play");
        run.IsEnabled = CanRun;
    }

    private static FrameworkElement Line(string icon, string iconFg, string text, string fg)
    {
        var t = K.Text(text, 12.5, fg, wrap: true);
        var row = K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, iconFg), 0, 2, 0, 0)), K.Grow(t));
        return row;
    }

    private FrameworkElement PreviewBody()
    {
        var items = new List<UIElement?>();
        if (busy && plan == null) items.Add(K.Row(8, K.Spin(14), K.Muted(L.T("common.loading"))));
        if (plan != null)
        {
            foreach (var w in plan.Strs("warnings")) items.Add(Line("warning", TK.Warning, w, TK.Warning));
            if (plan["count"] is double count) items.Add(Line("info", TK.Text2, L.T("explorer.actCount", "n", count), TK.Text2));
            var stmts = Statements;
            if (!plan.Bool("atomic") && stmts.Count > 1) items.Add(Line("warning", TK.Warning, L.T("table.nonAtomic"), TK.Warning));
            if (stmts.Count > 0)
            {
                var text = string.Join("\n", stmts);
                var ed = new SqlEditor(text) { QueryLanguage = ctx.Conn.Language };
                ed.Editor.IsReadOnly = true;
                ed.Editor.WordWrap = true;
                var lines = text.Count(ch => ch == '\n') + 1;
                items.Add(K.Box(K.Height(ed, Math.Max(60, Math.Min(300, lines * 19 + 14))), null, 6, TK.Border));
            }
            else if (!busy) items.Add(Line("info", TK.Text2, L.T("explorer.actNothing"), TK.Text2));
            if (executing) items.Add(K.Row(8, K.Spin(14), K.Muted(L.T("common.loading"))));
        }
        return K.Col(10, items);
    }
}

/// <summary>
/// Plan 执行后的结果（新建 API Key 的密钥、reindex 的后台任务 ID…）：只显示这一次，每项可复制（网页版 dbusers 的执行结果窗）。
/// 只有后台任务 ID 时提示到监控里看进度。
/// </summary>
internal sealed class DriverPlanResultDialog : Dialog
{
    public DriverPlanResultDialog(object result) : base(L.T("dbusers.resultTitle"), 560)
    {
        var rows = new List<(string Key, string Value)>();
        if (result is JObj o) rows.AddRange(o.Select(kv => (kv.Key, kv.Value is string s ? s : Json.Stringify(kv.Value))));
        else rows.Add(("", result is string s2 ? s2 : Json.Pretty(result)));
        var taskOnly = result is JObj t && t.Count == 1 && t.Has("task");
        var hint = taskOnly
            ? K.Row(6, K.Top(K.Icon("info", 14, TK.Text2)), K.Grow(K.Text(L.T("es.plan.task", "task", ((JObj)result).Str("task")), 12.5, TK.Text2, wrap: true)))
            : K.Row(6, K.Top(K.Icon("warning", 14, TK.Warning)), K.Grow(K.Text(L.T("dbusers.resultHint"), 12.5, TK.Warning, wrap: true)));
        var g = new Grid { Margin = new Thickness(0, 12, 0, 0) };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        for (var i = 0; i < rows.Count; i++)
        {
            var (k, v) = rows[i];
            g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            var key = K.Text(k, 12, TK.Text3);
            key.Margin = new Thickness(0, 6, 12, 6);
            key.VerticalAlignment = VerticalAlignment.Top;
            var val = K.Selectable(v, 12.5, TK.Text, mono: true);
            var box = K.Box(val, TK.Hover, 4, null, new Thickness(6, 4, 6, 4));
            box.Margin = new Thickness(0, 3, 6, 3);
            var copy = K.IconButton("copy", L.T("common.copy"), () => { if (Clipboard2.SetText(v)) Toast.Success(L.T("common.copied")); }, 14, 24);
            copy.VerticalAlignment = VerticalAlignment.Top;
            copy.Margin = new Thickness(0, 3, 0, 3);
            Grid.SetRow(key, i);
            Grid.SetRow(box, i);
            Grid.SetColumn(box, 1);
            Grid.SetRow(copy, i);
            Grid.SetColumn(copy, 2);
            g.Children.Add(key);
            g.Children.Add(box);
            g.Children.Add(copy);
        }
        var sv = K.Scroll(g);
        sv.MaxHeight = 420;
        SetBody(K.Col(0, hint, sv));
        AddButton(L.T("common.done"), Accept, BtnKind.Primary);
    }
}
