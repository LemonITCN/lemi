using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 通用账号页（网页版 dbusers/GenericAccounts.vue，docs/drivers.md §12.9 AccountAdmin）：MySQL 以外有账号能力的驱动按 GET /accounts 的元数据渲染。
/// 左侧账号列表（键列连成名字，其他列作摘要），右侧选中账号的属性与授权 / 规则（GET /accounts/detail）；
/// 列表操作（新建、一键只读账号）与行操作（授权、改口令、删除）按 fields 生成表单，先 POST /accounts/plan 预览（口令打码），确认后执行。
/// 只对连接管理者开放。
/// </summary>
internal sealed class DbUsersGenericView : Grid, DbUsersTab.IPage
{
    private readonly DbUsersTab tab;
    private JObj? info;
    private readonly List<JObj> accounts = new();
    private bool listLoading;
    private string listError = "";
    private int listSeq;
    private readonly Field search = new("", "");
    private readonly Region toolbar, list, foot, detail;
    private readonly Dictionary<string, Btn> rows = new();
    private JObj? detailData;
    private string detailFor = "";
    private bool detailLoading;
    private string detailError = "";
    private int detailSeq;
    private readonly DbUsersCode detailView = new();
    private string bodyState = "";
    private UIElement? bodyCache;

    public DbUsersGenericView(DbUsersTab tab)
    {
        this.tab = tab;
        toolbar = new Region(BuildToolbar);
        list = new Region(BuildList);
        foot = new Region(BuildFoot);
        detail = new Region(BuildDetail);
        search.Placeholder = L.T("dbusers.search");
        search.Changed += _ => list.Invalidate();
        search.Escaped += () => search.Text = "";
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        Children.Add(toolbar);
        var body = new Region(BuildBody);
        SetRow(body, 1);
        Children.Add(body);
        // 连接的名称、环境、权限改了：工具栏与主体跟着变
        AppState.ConnsChanged.Watch(body, () =>
        {
            toolbar.Invalidate();
            body.Invalidate();
        });
    }

    internal ConnInfo? Conn => tab.CurrentConn;
    internal string Server => tab.ServerId;
    internal string Cid => tab.ConnectionId;
    internal string QueryLang => Conn?.Language ?? "";
    private bool Supported => Conn?.DriverInfo?.Has("users") == true;
    internal bool CanManage => Conn?.CanManage == true;
    internal bool ReadOnlyConn => Conn?.ReadOnly == true;

    private List<string> KeyCols => info?.Strs("key") ?? new List<string>();
    private IEnumerable<JObj> Columns => info?.ArrOrEmpty("columns").Objs() ?? Enumerable.Empty<JObj>();
    private IEnumerable<JObj> Ops(string scope) => (info?.ArrOrEmpty("ops").Objs() ?? Enumerable.Empty<JObj>()).Where(o => o.Str("scope") == scope);

    /// <summary>定位账号的键：键列的值（都转成文字）组成的 JSON 对象，同网页版</summary>
    private string KeyOf(JObj a)
    {
        var o = new JObj();
        foreach (var k in KeyCols) o[k] = Json.AsString(a[k]);
        return Json.Stringify(o);
    }

    private string NameOf(JObj a) => string.Join("@", KeyCols.Select(k => Json.AsString(a[k])));

    /// <summary>列表第二行：其他列的值（布尔列为真时显示列名）</summary>
    private string SummaryOf(JObj a)
    {
        var keys = new HashSet<string>(KeyCols);
        var parts = new List<string>();
        foreach (var c in Columns.Where(c => !keys.Contains(c.Str("key"))))
        {
            var v = a[c.Str("key")];
            if (v is true) parts.Add(DbUsersUi.Loc(c));
            else if (v is null or false or string { Length: 0 }) continue;
            else parts.Add(DbUsersUi.Cell(c.Str("kind"), v));
        }
        return string.Join(" · ", parts);
    }

    private JObj? SelectedAccount => accounts.FirstOrDefault(a => KeyOf(a) == tab.Selected);

    private string Title => info == null ? L.T("dbusers.title") : !L.IsZh && info.Str("title_en").Length > 0 ? info.Str("title_en") : info.Str("title");

    // ================= 数据 =================

    public void Reload()
    {
        if (!Supported || !CanManage) return;
        Ui.Run(async () =>
        {
            await LoadAccounts();
            await LoadDetail();
        });
    }

    private async Task LoadAccounts()
    {
        var my = ++listSeq;
        listLoading = true;
        listError = "";
        toolbar.Invalidate();
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/accounts");
            if (my != listSeq) return;
            info = r.Obj("info") ?? new JObj();
            accounts.Clear();
            accounts.AddRange(r.ArrOrEmpty("accounts").Objs());
        }
        catch (Exception e)
        {
            if (my == listSeq) listError = Errors.Text(e);
        }
        finally
        {
            if (my == listSeq)
            {
                listLoading = false;
                toolbar.Invalidate();
                list.Invalidate();
                foot.Invalidate();
                detail.Invalidate();
            }
        }
        if (my == listSeq && SelectedAccount != null && detailFor != tab.Selected) await LoadDetail();
    }

    private async Task LoadDetail()
    {
        var a = SelectedAccount;
        var key = a == null ? "" : tab.Selected;
        if (key != detailFor)
        {
            detailData = null;
            detailFor = key;
        }
        detailError = "";
        if (a == null)
        {
            detail.Invalidate();
            return;
        }
        var n = ++detailSeq;
        detailLoading = true;
        detail.Invalidate();
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/accounts/detail", Json.O("key", key));
            if (n == detailSeq) detailData = r;
        }
        catch (Exception e)
        {
            if (n == detailSeq) detailError = Errors.Text(e);
        }
        finally
        {
            if (n == detailSeq)
            {
                detailLoading = false;
                detail.Invalidate();
            }
        }
    }

    private void Select(JObj a)
    {
        var key = KeyOf(a);
        if (tab.Selected == key) return;
        if (rows.TryGetValue(tab.Selected, out var old)) old.Active = false;
        if (rows.TryGetValue(key, out var now)) now.Active = true;
        tab.SetSelected(key);
        Ui.Run(LoadDetail);
    }

    /// <summary>操作执行完：重新取列表；选中的账号没了就清掉选中，否则重新取详情</summary>
    internal async Task AfterOp()
    {
        await LoadAccounts();
        if (SelectedAccount == null) tab.SetSelected("");
        else await LoadDetail();
        detail.Invalidate();
    }

    /// <summary>行操作自动带上选中账号的键</summary>
    internal JObj KeyParams(JObj op)
    {
        var p = new JObj();
        if (op.Str("scope") == "row" && SelectedAccount is { } a)
            foreach (var k in KeyCols) p[k] = Json.Clone(a[k]);
        return p;
    }

    private void OpenOp(JObj op)
    {
        var c = Conn;
        if (c == null) return;
        new DbUsersGenericOp(this, c, op).Show();
    }

    private string DetailText => string.Join("\n", detailData?.Strs("lines") ?? new List<string>());

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var actions = new List<UIElement?>();
        if (Supported && CanManage && info != null)
        {
            var i = 0;
            foreach (var o in Ops("list").ToList())
            {
                var op = o;
                actions.Add(i++ == 0 ? K.Button(DbUsersUi.Loc(op), () => OpenOp(op), "plus") : K.ToolButton(DbUsersUi.Loc(op), "shield", () => OpenOp(op)));
            }
        }
        if (Supported && CanManage)
        {
            if (listLoading) actions.Add(K.Spin(13));
            var r = K.IconButton("refresh", L.T("common.refresh") + " (F5)", Reload);
            r.IsEnabled = !listLoading;
            actions.Add(r);
        }
        return DbUsersUi.Toolbar(Conn, Title, actions);
    }

    /// <summary>页面主体：不支持 / 没有管理权限时是状态占位，否则左右分栏（建一次，连接设置变了才可能换）</summary>
    private UIElement BuildBody()
    {
        var state = !Supported ? "unsupported" : !CanManage ? "manage" : "ok";
        if (state == bodyState && bodyCache != null) return bodyCache;
        bodyState = state;
        bodyCache = state switch
        {
            "unsupported" => DbUsersUi.State("users", L.T("dbusers.unsupported")),
            "manage" => DbUsersUi.State("lock", L.T("dbusers.needManage")),
            _ => BuildSplit(),
        };
        if (state == "ok" && info == null && !listLoading) Ui.Run(LoadAccounts);
        return bodyCache;
    }

    private UIElement BuildSplit()
    {
        search.Margin = new Thickness(8, 8, 8, 6);
        var pane = new Grid();
        pane.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        pane.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        pane.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        Region.Detach(search);
        pane.Children.Add(search);
        var sv = K.Scroll(list);
        SetRow(sv, 1);
        pane.Children.Add(sv);
        SetRow(foot, 2);
        Region.Detach(foot);
        pane.Children.Add(foot);
        var left = K.Box(pane, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 0, 1, 0));
        left.Width = 300;
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(left);
        SetColumn(detail, 1);
        Region.Detach(detail);
        g.Children.Add(detail);
        return g;
    }

    private UIElement BuildList()
    {
        rows.Clear();
        if (listError.Length > 0) return K.Margin(K.Error(listError, 12.5), 12, 6, 12, 6);
        if (info == null) return K.Margin(K.Faint(L.T("common.loading"), 12.5), 14, 8, 14, 8);
        var q = search.Text.Trim().ToLowerInvariant();
        var shown = q.Length == 0 ? accounts : accounts.Where(a => Json.Stringify(a).ToLowerInvariant().Contains(q)).ToList();
        if (shown.Count == 0) return K.Margin(K.Faint(L.T(accounts.Count > 0 ? "dbusers.noMatch" : "dbusers.noUsers"), 12.5), 14, 8, 14, 8);
        var col = new StackPanel { Margin = new Thickness(0, 0, 0, 6) };
        foreach (var a in shown)
        {
            var key = KeyOf(a);
            var name = NameOf(a);
            var title = K.Text(name.Length > 0 ? name : L.T("dbusers.anonymous"), 12.5, TK.Text, FontWeights.Medium);
            var sum = SummaryOf(a);
            var content = K.Col(1, title, sum.Length > 0 ? K.Faint(sum, 11.5) : null);
            var acc = a;
            var b = DbUsersUi.Row(content, key == tab.Selected, () => Select(acc), () => Menu(true));
            AutomationProperties2.SetName(b, name);
            rows[key] = b;
            col.Children.Add(b);
        }
        return col;
    }

    private UIElement? BuildFoot()
    {
        if (info == null) return null;
        var t = K.Faint(L.T("dbusers.count", "n", accounts.Count), 11.5);
        return K.Box(t, null, 0, TK.Border, new Thickness(14, 6, 14, 6), new Thickness(0, 1, 0, 0));
    }

    /// <summary>选中账号的「更多」菜单：第一个行操作是按钮，其余非危险操作、复制、危险操作（右键菜单把第一个也放进来）</summary>
    private IEnumerable<MenuSpec?> Menu(bool withFirst)
    {
        var rowOps = Ops("row").ToList();
        var rest = withFirst ? rowOps : rowOps.Skip(1).ToList();
        foreach (var o in rest.Where(x => !x.Bool("danger")))
        {
            var op = o;
            yield return new MenuSpec(DbUsersUi.Loc(op) + "…", () => OpenOp(op), "edit");
        }
        var text = DetailText;
        yield return new MenuSpec(L.T("dbusers.copyDetail"), () => DbUsersUi.Copy(text), "copy", Enabled: text.Length > 0 && detailFor == tab.Selected);
        var danger = rest.Where(x => x.Bool("danger")).ToList();
        if (danger.Count > 0)
        {
            yield return MenuSpec.Sep;
            foreach (var o in danger)
            {
                var op = o;
                yield return new MenuSpec(DbUsersUi.Loc(op) + "…", () => OpenOp(op), "trash", Danger: true);
            }
        }
    }

    private UIElement BuildDetail()
    {
        var a = SelectedAccount;
        if (a == null) return DbUsersUi.State("user", L.T("dbusers.pick"));
        var name = K.Text(NameOf(a), 14, TK.Text, FontWeights.SemiBold, mono: true);
        K.Tip(name, NameOf(a));
        var first = Ops("row").FirstOrDefault();
        Btn? more = null;
        more = K.IconButton("more", L.T("common.more"), () => K.ShowMenuBelow(more!, Menu(false)), 16, 26);
        var head = K.Row(8, K.Grow(name),
            first != null ? K.Button(DbUsersUi.Loc(first), () => OpenOp(first), null, first.Bool("danger") ? BtnKind.Danger : BtnKind.Secondary) : null, more);
        var headBox = K.Box(head, null, 0, TK.Border, new Thickness(16, 12, 12, 12), new Thickness(0, 0, 0, 1));

        // 属性：每项一行（标签在左、值在右），按宽度自动排成几列
        var props = new WrapPanel { Margin = new Thickness(16, 10, 0, 0) };
        foreach (var c in Columns)
        {
            var v = K.Text(DbUsersUi.Prop(c.Str("kind"), a[c.Str("key")]), 12.5, TK.Text);
            v.TextAlignment = TextAlignment.Right;
            K.Tip(v, v.Text.Length > 30 ? v.Text : null);
            var cell = new Grid { Width = 248, Margin = new Thickness(0, 0, 16, 0) };
            cell.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            cell.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            var k = K.Text(DbUsersUi.Loc(c), 12.5, TK.Text3);
            k.Margin = new Thickness(0, 0, 12, 0);
            cell.Children.Add(k);
            SetColumn(v, 1);
            cell.Children.Add(v);
            props.Children.Add(K.Box(cell, null, 0, TK.Border, new Thickness(0, 5, 0, 5), new Thickness(0, 0, 0, 1)));
        }

        UIElement content;
        var text = DetailText;
        if (detailError.Length > 0) content = DbUsersUi.ErrorBox(detailError);
        else if (detailLoading && detailData == null) content = K.Faint(L.T("common.loading"), 12.5);
        else if (text.Length == 0) content = K.Faint(L.T("dbusers.noDetail"), 12.5);
        else
        {
            var lang = detailData?.Str("language") is { Length: > 0 } l ? l : QueryLang;
            detailView.Set(text, lang);
            detailView.Opacity = detailLoading ? 0.55 : 1;
            content = detailView;
        }
        var block = K.Col(8, DbUsersUi.BlockHead(L.T("dbusers.detail"), () => Ui.Run(LoadDetail), detailLoading), content);
        block.Margin = new Thickness(16, 12, 16, 24);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(headBox);
        var sv = K.Scroll(K.Col(0, props.Children.Count > 0 ? props : null, block));
        SetRow(sv, 1);
        g.Children.Add(sv);
        return g;
    }
}

/// <summary>
/// 通用账号操作：按 fields 生成表单（与连接表单同一种描述）→ 预览步骤（警告、非原子提示）→ 执行；
/// 执行到一半失败时显示第几步失败、前几步已经执行。
/// </summary>
internal sealed class DbUsersGenericOp
{
    private readonly DbUsersGenericView page;
    private readonly ConnInfo conn;
    private readonly JObj op;
    private readonly DbUsersDialog d;
    private readonly List<FormField> fields;
    private readonly FormView? form;
    private string step;
    private List<string> statements = new(), warnings = new();
    private bool atomic = true, busy;
    private string error = "", fieldErr = "";
    private readonly Region body;

    public DbUsersGenericOp(DbUsersGenericView page, ConnInfo conn, JObj op)
    {
        this.page = page;
        this.conn = conn;
        this.op = op;
        fields = op.ArrOrEmpty("fields").Objs().Select(FormField.From).ToList();
        if (fields.Count > 0)
        {
            form = new FormView(fields, new JObj()) { LabelWidth = 120 };
            form.Custom = f => f.Type == "list" ? ListField(f) : null;
            form.Build();
        }
        step = fields.Count > 0 ? "form" : "preview";
        d = new DbUsersDialog(DbUsersUi.Loc(op), 520);
        body = new Region(BuildBody);
        d.SetBody(body);
        RenderFooter();
        d.Loaded += (_, _) =>
        {
            if (fields.Count == 0) Ui.Run(Preview);
        };
    }

    public void Show() => d.ShowModal();

    private bool Danger => op.Bool("danger");
    private bool CanExec => page.CanManage && !page.ReadOnlyConn;

    /// <summary>列表字段（多行，每行一项；也可用逗号、分号分隔）</summary>
    private FrameworkElement ListField(FormField f)
    {
        var values = form?.Values ?? new JObj();
        var cur = values[f.Key] is JArr a ? string.Join("\n", a.Strs()) : Json.AsString(values[f.Key]);
        var t = new Field(cur, f.Placeholder, multiline: true) { Height = 64 };
        t.Changed += v => values[f.Key] = v.Split(new[] { '\n', ',', '，', ';', '；' }, StringSplitOptions.RemoveEmptyEntries)
            .Select(x => x.Trim()).Where(x => x.Length > 0).ToList();
        return t;
    }

    private JObj Params()
    {
        var p = page.KeyParams(op);
        if (form != null)
            foreach (var kv in form.Collect()) p[kv.Key] = kv.Value;
        return p;
    }

    private async Task Preview()
    {
        if (busy) return;
        fieldErr = form?.Missing() is { } miss ? L.T("dbusers.err.field", "field", miss.DisplayLabel) : "";
        if (fieldErr.Length > 0)
        {
            body.Refresh();
            return;
        }
        SetBusy(true);
        error = "";
        try
        {
            var r = await Core.Post(page.Server, $"/connections/{page.Cid}/accounts/plan", Json.O("op", op.Str("id"), "params", Params(), "execute", false));
            statements = r.Strs("statements");
            warnings = r.Strs("warnings");
            atomic = r.Bool("atomic", true);
            step = "preview";
        }
        catch (Exception e)
        {
            if (fields.Count > 0) fieldErr = Errors.Text(e);
            else
            {
                error = Errors.Text(e);
                step = "preview";
            }
        }
        finally { SetBusy(false); }
    }

    private async Task Execute()
    {
        if (busy || !CanExec || statements.Count == 0) return;
        if (conn.IsProd && !Dialogs.Confirm(L.T("dbusers.prodTitle"), L.T("dbusers.prodHint", "name", conn.Name), L.T("dbusers.execute"), true)) return;
        SetBusy(true);
        error = "";
        var ok = false;
        var reload = false;
        try
        {
            var r = await Core.Post(page.Server, $"/connections/{page.Cid}/accounts/plan", Json.O("op", op.Str("id"), "params", Params(), "execute", true));
            if (r.Int("failed_at", -1) >= 0)
            {
                error = L.T("dbusers.stepFailed", "n", r.Int("failed_at") + 1, "applied", r.Int("applied"), "err", r.Str("error"));
                reload = true;
            }
            else
            {
                Toast.Success(L.T("dbusers.opDone", "op", DbUsersUi.Loc(op)));
                ok = true;
            }
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally { SetBusy(false); }
        if (ok) d.Accept();
        if (ok || reload) await page.AfterOp();
    }

    private void SetBusy(bool on)
    {
        busy = on;
        d.Busy = on;
        body.Refresh();
        RenderFooter();
    }

    private UIElement BuildBody()
    {
        if (step == "form")
            return K.Col(10, form, fieldErr.Length > 0 ? DbUsersUi.ErrorBox(fieldErr) : null);
        var items = new List<UIElement?>();
        if (busy && statements.Count == 0 && error.Length == 0) items.Add(K.Faint(L.T("common.loading"), 12.5));
        foreach (var w in warnings) items.Add(DbUsersUi.Note("warning", w, TK.Warning));
        if (!atomic && statements.Count > 1) items.Add(DbUsersUi.Note("warning", L.T("table.nonAtomic"), TK.Warning));
        if (statements.Count > 0)
        {
            var code = new DbUsersCode { MaxHeight = 320 };
            code.Set(string.Join("\n", statements), page.QueryLang);
            items.Add(code);
        }
        if (!CanExec) items.Add(DbUsersUi.Note("info", L.T(page.ReadOnlyConn ? "dbusers.readOnlyConn" : "dbusers.needManage")));
        if (error.Length > 0) items.Add(DbUsersUi.ErrorBox(error));
        return K.Col(10, items);
    }

    private void RenderFooter()
    {
        d.Footer.Children.Clear();
        if (busy) d.Footer.Children.Add(K.Spin(14));
        if (step == "form")
        {
            d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
            d.AddButton(L.T("dbusers.previewSql"), () => Ui.Run(Preview), BtnKind.Primary).IsEnabled = !busy;
            return;
        }
        if (fields.Count > 0)
            d.AddButton(L.T("common.back"), () =>
            {
                step = "form";
                error = "";
                body.Refresh();
                RenderFooter();
            }, BtnKind.Ghost, "chevron-left").IsEnabled = !busy;
        d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
        if (CanExec && statements.Count > 0)
            d.AddButton(L.T("dbusers.execute"), () => Ui.Run(Execute), Danger || conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play").IsEnabled = !busy;
    }
}
