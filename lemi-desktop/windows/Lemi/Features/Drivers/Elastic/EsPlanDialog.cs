using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 先预览后执行（同网页版 PlanDialog.vue，docs/drivers/elasticsearch.md §8）：打开即用 execute=false 预览将执行的请求，
/// 确认后 execute=true 执行（服务端重新生成计划、逐步执行、逐步记审计，遇错即停）。执行结果里有 result
/// （reindex 的任务 ID 等）时在这里显示一次。危险操作的执行按钮为红色，可以要求输入对象名确认；生产库执行前再确认一次。
/// </summary>
internal static class EsPlan
{
    /// <summary>执行完全成功</summary>
    public static bool Succeeded(JObj? r) => r != null && r.Int("failed_at", -1) < 0;

    /// <summary>至少执行了一步（部分失败时也要刷新界面）</summary>
    public static bool Touched(JObj? r) => r != null && (r.Int("failed_at", -1) < 0 || r.Int("applied") > 0);

    /// <summary>
    /// 预览并执行 POST /connections/{cid}{path}（path 为 /designer 或 /actions，body 不含 execute）。
    /// 返回最后一次执行的响应（没执行为 null；是否成功用 Succeeded / Touched 判断）。
    /// </summary>
    public static JObj? Open(ConnInfo conn, string title, string path, JObj body, bool danger = false, string? confirmName = null)
    {
        var d = new EsDialog(title, 640);
        var url = $"/connections/{conn.Id}{path}";
        JObj? plan = null, finished = null, result = null;
        var busy = false;
        var loadError = "";
        SqlEditor? code = null;
        var typed = new Field("", confirmName ?? "", mono: true);
        Btn? run = null;
        Region content = null!;

        bool CanRun() => plan != null && plan.ArrOrEmpty("statements").Count > 0 && finished == null && !busy
            && (confirmName == null || typed.Text.Trim() == confirmName);

        void Update()
        {
            if (run != null) run.IsEnabled = CanRun();
        }

        UIElement Build()
        {
            if (result != null) return ResultView(result);
            if (plan == null)
                return loadError.Length > 0 ? EsKit.ErrorBox(loadError) : K.Row(8, K.Spin(14), K.Muted(L.T("common.loading")));
            var col = new List<UIElement?>();
            foreach (var w in plan.Strs("warnings")) col.Add(EsKit.Note("warning", w, TK.Warning));
            if (plan.Has("count") && plan["count"] != null) col.Add(EsKit.Note("info", L.T("explorer.actCount", "n", EsForms.Int(plan["count"]))));
            var st = plan.Strs("statements");
            if (!plan.Bool("atomic") && st.Count > 1) col.Add(EsKit.Note("warning", L.T("table.nonAtomic"), TK.Warning));
            if (st.Count > 0)
            {
                var text = string.Join("\n\n", st);
                if (code == null) code = EsKit.CodeView(text);
                var lines = text.Count(ch => ch == '\n') + 1;
                col.Add(EsKit.Framed(code, Math.Min(360, Math.Max(40, lines * 18 + 14))));
                if (confirmName != null)
                    col.Add(K.Col(5, K.Text(L.T("explorer.actTypeName", "name", confirmName), 12, TK.Text2), typed));
            }
            else col.Add(EsKit.Note("info", L.T("explorer.actNothing")));
            return K.Col(10, col);
        }

        UIElement ResultView(JObj r)
        {
            var taskOnly = r.Count == 1 && r.Has("task");
            var rows = new List<UIElement?>
            {
                EsKit.Note("info", taskOnly ? L.T("es.plan.task", "task", r.Str("task")) : L.T("es.plan.resultHint")),
            };
            foreach (var kv in r)
            {
                var v = kv.Value is string s ? s : Json.Stringify(kv.Value);
                var value = K.Box(K.Selectable(v, 12, TK.Text, mono: true), TK.CodeBg, 4, null, new Thickness(6, 4, 6, 4));
                rows.Add(K.Row(10, K.Width(K.Faint(kv.Key, 12), 110), K.Grow(value), K.IconButton("copy", L.T("common.copy"), () => EsKit.Copy(v), 14, 24)));
            }
            return K.Col(10, rows);
        }

        async Task Preview()
        {
            busy = true;
            Update();
            try
            {
                var b = body.Clone();
                b["execute"] = false;
                plan = await Core.Post(conn.Server.Id, url, b);
            }
            catch (Exception e) { loadError = Errors.Text(e); }
            finally
            {
                busy = false;
                content.Refresh();
                Update();
                if (confirmName != null && plan != null) Ui.Post(() => typed.FocusInput(), System.Windows.Threading.DispatcherPriority.Loaded);
            }
        }

        async Task Execute()
        {
            if (!CanRun()) return;
            if (conn.IsProd && !Dialogs.Confirm(L.T("dataio.prodDangerTitle"), L.T("explorer.actProdHint", "conn", conn.Name), L.T("common.confirm"), true)) return;
            busy = true;
            Update();
            d.ClearError();
            try
            {
                var b = body.Clone();
                b["execute"] = true;
                var r = await Core.Post(conn.Server.Id, url, b);
                finished = r;
                if (Touched(r)) _ = Core.Call("lang.invalidate", Json.O("server", conn.Server.Id, "connection_id", conn.Id)).ContinueWith(_ => { }, TaskScheduler.Default);
                if (!Succeeded(r))
                {
                    d.ShowError(L.T("explorer.actFailed", "n", r.Int("failed_at") + 1, "applied", r.Int("applied"), "err", r.Str("error")));
                    return;
                }
                if (r.Obj("result") is { Count: > 0 } res)
                {
                    // 只给执行者看一次的结果：换成「完成」
                    result = res;
                    d.Footer.Children.Clear();
                    d.AddButton(L.T("common.done"), d.Accept, BtnKind.Primary);
                    content.Refresh();
                    return;
                }
                Toast.Success(L.T("explorer.actDone", "name", title));
                d.Accept();
            }
            catch (Exception e) { d.ShowError(e); }
            finally
            {
                busy = false;
                Update();
            }
        }

        content = new Region(Build);
        typed.Changed += _ => Update();
        typed.Submitted += () => { if (CanRun()) Ui.Run(Execute); };
        d.SetBody(content);
        d.AddButton(L.T("common.copy"), () => { if (plan != null) EsKit.Copy(string.Join("\n\n", plan.Strs("statements"))); }, BtnKind.Ghost, "copy");
        d.AddButton(L.T("common.cancel"), d.Cancel);
        run = d.AddButton(L.T("explorer.actRun"), () => Ui.Run(Execute), danger || conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play");
        run.IsEnabled = false;
        d.CloseGuard = () => !busy || plan == null;
        d.GrowFromCenter();
        d.Loaded += (_, _) => Ui.Run(Preview);
        d.ShowModal();
        return finished;
    }
}

/// <summary>驱动动作（/actions 的 es_* 动作）的一个参数（同网页版 ActionFormDialog 的 FormSpec）</summary>
internal sealed class EsField
{
    public string Key = "", Label = "", Type = "text", Value = "", Placeholder = "";
    public bool Required;
    /// <summary>select 的选项（值、显示名）</summary>
    public List<(string Value, string Label)> Options = new();
}

/// <summary>驱动动作的参数表单（同网页版 ActionFormDialog.vue）：数字字段转数字、JSON 字段解析；取消返回 null</summary>
internal static class EsActionForm
{
    public static JObj? Open(string title, IReadOnlyList<EsField> fields)
    {
        var d = new EsDialog(title, 560);
        var getters = new List<(EsField Field, Func<string> Get)>();
        var rows = new List<UIElement?>();
        UIElement? first = null;
        JObj? result = null;

        void Submit()
        {
            d.ClearError();
            var o = new JObj();
            foreach (var (f, get) in getters)
            {
                var raw = get().Trim();
                if (raw.Length == 0)
                {
                    if (f.Required)
                    {
                        d.ShowError(L.T("explorer.actFieldBad", "field", f.Label));
                        return;
                    }
                    continue;
                }
                switch (f.Type)
                {
                    case "number":
                        if (!double.TryParse(raw, System.Globalization.NumberStyles.Float, System.Globalization.CultureInfo.InvariantCulture, out var n) || double.IsNaN(n) || double.IsInfinity(n))
                        {
                            d.ShowError(L.T("explorer.actFieldBad", "field", f.Label));
                            return;
                        }
                        o[f.Key] = n;
                        break;
                    case "json":
                        if (!Json.TryParse(raw, out var v))
                        {
                            d.ShowError(L.T("explorer.actFieldBad", "field", f.Label));
                            return;
                        }
                        o[f.Key] = v;
                        break;
                    default:
                        o[f.Key] = raw;
                        break;
                }
            }
            result = o;
            d.Accept();
        }

        foreach (var f in fields)
        {
            switch (f.Type)
            {
                case "select":
                {
                    var c = K.Combo(f.Options, f.Value.Length > 0 ? f.Value : f.Options.FirstOrDefault().Value ?? "");
                    getters.Add((f, () => K.ComboValue(c)));
                    rows.Add(EsKit.Labeled(f.Label, c, f.Required));
                    break;
                }
                case "json":
                {
                    var ed = EsKit.JsonEditor(f.Value, f.Placeholder);
                    getters.Add((f, () => ed.Text));
                    rows.Add(EsKit.Labeled(f.Label, EsKit.Framed(ed, 120), f.Required));
                    first ??= ed;
                    break;
                }
                default:
                {
                    var fl = new Field(f.Value, f.Placeholder, mono: true);
                    fl.Submitted += Submit;
                    getters.Add((f, () => fl.Text));
                    rows.Add(EsKit.Labeled(f.Label, fl, f.Required));
                    first ??= fl;
                    break;
                }
            }
        }
        d.SetBody(K.Col(12, rows));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        d.AddButton(L.T("explorer.actPreview"), Submit, BtnKind.Primary);
        d.Loaded += (_, _) =>
        {
            if (first is Field fl) fl.FocusInput();
            else if (first is SqlEditor ed) ed.FocusEditor();
        };
        d.ShowModal();
        return result;
    }
}
