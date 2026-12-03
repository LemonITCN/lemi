using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MySQL 账号页（网页版 dbusers/DbUsersTab.vue）：左侧账号列表（搜索、锁定标记、个数），右侧所选账号的授权语句与操作。
/// 新建账号、只读账号向导、授权、回收权限、改口令、锁定 / 解锁、删除都先让服务端生成语句预览（POST /users/sql，口令打码），
/// 确认后执行；生产连接执行前再确认一次，只读连接只能预览。只对连接管理者开放。
/// </summary>
internal sealed class DbUsersMySqlView : Grid, DbUsersTab.IPage
{
    private readonly DbUsersTab tab;
    private readonly List<JObj> users = new();
    private bool listLoading, listLoaded;
    private string listError = "";
    private int listSeq;
    private readonly Field search = new("", "");
    private readonly Region toolbar, list, foot, detail;
    private readonly Dictionary<string, Btn> rows = new();
    private List<string> grants = new();
    private string grantsFor = "";
    private bool grantsLoading;
    private string grantsError = "";
    private int grantsSeq;
    private readonly DbUsersCode grantsView = new();
    private List<string>? dbs;
    private string bodyState = "";
    private UIElement? bodyCache;

    public DbUsersMySqlView(DbUsersTab tab)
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
    internal string QueryLang => Conn?.Language ?? "sql:mysql";

    // 这个页面只用于 MySQL（其他驱动由标签换成通用页面）
    private bool Supported => Conn is { Driver: "mysql" } c && c.DriverInfo?.Has("users") == true;
    internal bool CanManage => Conn?.CanManage == true;
    internal bool ReadOnlyConn => Conn?.ReadOnly == true;
    internal bool IsProd => Conn?.IsProd == true;

    private static string KeyOf(JObj u) => u.Str("user") + "@" + u.Str("host");
    private JObj? SelectedUser => users.FirstOrDefault(u => KeyOf(u) == tab.Selected);

    // ================= 数据 =================

    public void Reload()
    {
        if (!Supported || !CanManage) return;
        Ui.Run(async () =>
        {
            await LoadUsers();
            await LoadGrants();
        });
    }

    private async Task LoadUsers()
    {
        var my = ++listSeq;
        listLoading = true;
        listError = "";
        toolbar.Invalidate();
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/users");
            if (my != listSeq) return;
            users.Clear();
            users.AddRange(r.ArrOrEmpty("users").Objs());
            listLoaded = true;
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
        // 恢复的选中账号出现在列表里时取它的授权
        if (my == listSeq && SelectedUser is { } u && grantsFor != KeyOf(u)) await LoadGrants();
    }

    private async Task LoadGrants()
    {
        var u = SelectedUser;
        var key = u == null ? "" : KeyOf(u);
        if (key != grantsFor)
        {
            grants = new List<string>();
            grantsFor = key;
        }
        grantsError = "";
        if (u == null)
        {
            detail.Invalidate();
            return;
        }
        var n = ++grantsSeq;
        grantsLoading = true;
        detail.Invalidate();
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/users", Json.O("user", u.Str("user"), "host", u.Str("host")));
            if (n == grantsSeq) grants = r.Strs("grants");
        }
        catch (Exception e)
        {
            if (n == grantsSeq) grantsError = Errors.Text(e);
        }
        finally
        {
            if (n == grantsSeq)
            {
                grantsLoading = false;
                detail.Invalidate();
            }
        }
    }

    /// <summary>选中一个账号：只改行的高亮，不重建列表（右键时菜单正挂在这一行上）</summary>
    private void Select(JObj u)
    {
        var key = KeyOf(u);
        if (tab.Selected == key) return;
        if (rows.TryGetValue(tab.Selected, out var old)) old.Active = false;
        if (rows.TryGetValue(key, out var now)) now.Active = true;
        tab.SetSelected(key);
        Ui.Run(LoadGrants);
    }

    /// <summary>授权对话框用的库列表（取不到时只能选全部库）</summary>
    internal async Task<List<string>> Databases()
    {
        if (dbs != null) return dbs;
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/databases");
            dbs = r.ArrOrEmpty("databases").Objs().Select(d => d.Str("name")).Where(x => x.Length > 0).ToList();
            return dbs;
        }
        catch { return new List<string>(); }
    }

    internal async Task<List<string>> Tables(string db)
    {
        try
        {
            var r = await Core.Get(Server, $"/connections/{Cid}/databases/{Uri.EscapeDataString(db)}/objects");
            return r.ArrOrEmpty("tables").Objs().Select(t => t.Str("name")).Where(x => x.Length > 0).ToList();
        }
        catch { return new List<string>(); }
    }

    /// <summary>操作执行成功后：删除的清掉选中，新建的选中新账号；重新取列表与授权</summary>
    internal async Task AfterOp(string op, string account)
    {
        if (op == "drop") tab.SetSelected("");
        if (op is "create" or "readonly") tab.SetSelected(account);
        // 新建的账号由 LoadUsers 顺带取授权；其余操作选中的账号没变，这里重新取
        await LoadUsers();
        if (op is not ("drop" or "create" or "readonly")) await LoadGrants();
    }

    private void OpenOp(string op)
    {
        var c = Conn;
        if (c == null) return;
        new DbUsersMySqlOp(this, c, op, SelectedUser).Show();
    }

    // ================= 界面 =================

    private UIElement BuildToolbar()
    {
        var actions = new List<UIElement?>();
        if (Supported && CanManage)
        {
            actions.Add(K.ToolButton(L.T("dbusers.op.readonly"), "shield", () => OpenOp("readonly")));
            actions.Add(K.Button(L.T("dbusers.op.create"), () => OpenOp("create"), "plus"));
            if (listLoading) actions.Add(K.Spin(13));
            var r = K.IconButton("refresh", L.T("common.refresh") + " (F5)", Reload);
            r.IsEnabled = !listLoading;
            actions.Add(r);
        }
        return DbUsersUi.Toolbar(Conn, L.T("dbusers.title"), actions);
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
        if (state == "ok" && !listLoaded && !listLoading) Ui.Run(LoadUsers);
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
        left.Width = 280;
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
        if (!listLoaded) return K.Margin(K.Faint(L.T("common.loading"), 12.5), 14, 8, 14, 8);
        var q = search.Text.Trim().ToLowerInvariant();
        var shown = q.Length == 0 ? users : users.Where(u => KeyOf(u).ToLowerInvariant().Contains(q)).ToList();
        if (shown.Count == 0) return K.Margin(K.Faint(L.T(users.Count > 0 ? "dbusers.noMatch" : "dbusers.noUsers"), 12.5), 14, 8, 14, 8);
        var col = new StackPanel { Margin = new Thickness(0, 0, 0, 6) };
        foreach (var u in shown)
        {
            var b = RowOf(u);
            rows[KeyOf(u)] = b;
            col.Children.Add(b);
        }
        return col;
    }

    private Btn RowOf(JObj u)
    {
        var name = new TextBlock { FontSize = 12.5, TextTrimming = TextTrimming.CharacterEllipsis, VerticalAlignment = VerticalAlignment.Center };
        name.SetResourceReference(TextBlock.ForegroundProperty, TK.Text);
        name.Inlines.Add(new Run(u.Str("user").Length > 0 ? u.Str("user") : L.T("dbusers.anonymous")) { FontWeight = FontWeights.Medium });
        var host = new Run("@" + u.Str("host"));
        host.SetResourceReference(TextElement.ForegroundProperty, TK.Text3);
        name.Inlines.Add(host);
        var content = K.Row(6, K.Grow(name), u.Bool("locked") ? K.Icon("lock", 13, TK.Warning) : null);
        var b = DbUsersUi.Row(content, KeyOf(u) == tab.Selected, () => Select(u), () => Menu(u, true));
        AutomationProperties2.SetName(b, KeyOf(u));
        return b;
    }

    private UIElement? BuildFoot()
    {
        if (!listLoaded) return null;
        var t = K.Faint(L.T("dbusers.count", "n", users.Count), 11.5);
        return K.Box(t, null, 0, TK.Border, new Thickness(14, 6, 14, 6), new Thickness(0, 1, 0, 0));
    }

    private IEnumerable<MenuSpec?> Menu(JObj u, bool withGrant)
    {
        if (withGrant)
        {
            yield return new MenuSpec(L.T("dbusers.op.grant") + "…", () => OpenOp("grant"), "plus");
            yield return new MenuSpec(L.T("dbusers.op.revoke") + "…", () => OpenOp("revoke"), "minus");
            yield return MenuSpec.Sep;
        }
        yield return new MenuSpec(L.T("dbusers.op.password") + "…", () => OpenOp("password"), "key");
        yield return u.Bool("locked")
            ? new MenuSpec(L.T("dbusers.op.unlock") + "…", () => OpenOp("unlock"), "unlock")
            : new MenuSpec(L.T("dbusers.op.lock") + "…", () => OpenOp("lock"), "lock");
        var mine = grantsFor == KeyOf(u) && grants.Count > 0;
        yield return new MenuSpec(L.T("dbusers.copyGrants"), () => DbUsersUi.Copy(DbUsersUi.Statements(grants)), "copy", Enabled: mine);
        yield return MenuSpec.Sep;
        yield return new MenuSpec(L.T("dbusers.op.drop") + "…", () => OpenOp("drop"), "trash", Danger: true);
    }

    private UIElement BuildDetail()
    {
        var u = SelectedUser;
        if (u == null) return DbUsersUi.State("user", L.T("dbusers.pick"));
        var acct = K.Text($"'{u.Str("user")}'@'{u.Str("host")}'", 14, TK.Text, FontWeights.SemiBold, mono: true);
        K.Tip(acct, KeyOf(u));
        var badges = K.Row(6,
            u.Bool("locked") ? K.Badge(L.T("dbusers.locked"), TK.Warning, TK.WarningSoft) : null,
            u.Str("plugin").Length > 0 ? K.Badge(u.Str("plugin")) : null);
        var who = K.Col(4, acct, badges.Children.Count > 0 ? K.Left(badges) : null);
        Btn? more = null;
        more = K.IconButton("more", L.T("common.more"), () => K.ShowMenuBelow(more!, Menu(u, false)), 16, 26);
        var head = K.Row(8, K.Grow(who), K.Button(L.T("dbusers.op.grant"), () => OpenOp("grant"), "plus"),
            K.Button(L.T("dbusers.op.revoke"), () => OpenOp("revoke"), "minus", BtnKind.Ghost), more);
        var headBox = K.Box(head, null, 0, TK.Border, new Thickness(16, 12, 12, 12), new Thickness(0, 0, 0, 1));

        UIElement content;
        if (grantsError.Length > 0) content = DbUsersUi.ErrorBox(grantsError);
        else if (grantsLoading && grants.Count == 0) content = K.Faint(L.T("common.loading"), 12.5);
        else if (grants.Count == 0) content = K.Faint(L.T("dbusers.noGrants"), 12.5);
        else
        {
            grantsView.Set(DbUsersUi.Statements(grants), QueryLang);
            grantsView.Opacity = grantsLoading ? 0.55 : 1;
            content = grantsView;
        }
        var block = K.Col(8, DbUsersUi.BlockHead(L.T("dbusers.grants"), () => Ui.Run(LoadGrants), grantsLoading), content);
        block.Margin = new Thickness(16, 12, 16, 24);
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(headBox);
        var sv = K.Scroll(block);
        SetRow(sv, 1);
        g.Children.Add(sv);
        return g;
    }
}

/// <summary>账号操作的对话框：执行中不能关（关了就看不到新账号的口令）</summary>
internal sealed class DbUsersDialog : Dialog
{
    public bool Busy;

    public DbUsersDialog(string title, double width) : base(title, width) { }

    protected override bool CanCancel() => !Busy;
}

/// <summary>
/// MySQL 账号操作：表单 → 预览语句 → 执行 →（新建账号、只读账号时）完成页显示账号与口令（只显示这一次）。
/// 授权 / 回收按范围（全局、库、表）限制可选的权限（同服务端 privWhitelist）。
/// </summary>
internal sealed class DbUsersMySqlOp
{
    // MySQL 权限分组（与服务端 driver/mysql/admin.go 的 privWhitelist 一致）
    private static readonly (string Key, string[] Privs)[] Groups =
    {
        ("data", new[] { "SELECT", "INSERT", "UPDATE", "DELETE" }),
        ("structure", new[] { "CREATE", "DROP", "ALTER", "INDEX", "REFERENCES", "CREATE VIEW", "SHOW VIEW", "TRIGGER" }),
        ("routine", new[] { "EXECUTE", "CREATE ROUTINE", "ALTER ROUTINE", "EVENT" }),
        ("other", new[] { "LOCK TABLES", "CREATE TEMPORARY TABLES", "PROCESS", "RELOAD", "SHOW DATABASES", "REPLICATION CLIENT", "REPLICATION SLAVE" }),
    };

    // 只能全局授予的权限（ON *.*）
    private static readonly HashSet<string> GlobalOnly = new() { "PROCESS", "RELOAD", "SHOW DATABASES", "REPLICATION CLIENT", "REPLICATION SLAVE" };

    // 表级允许的权限
    private static readonly HashSet<string> TableOk = new()
    {
        "ALL PRIVILEGES", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER", "INDEX", "REFERENCES", "CREATE VIEW", "SHOW VIEW", "TRIGGER",
    };

    private const string AllPrivileges = "ALL PRIVILEGES";

    private readonly DbUsersMySqlView page;
    private readonly ConnInfo conn;
    private readonly string op;
    private readonly DbUsersDialog d;
    private string step;
    private List<string> statements = new();
    private string error = "", fieldErr = "";
    private bool busy;
    private readonly Field user, host;
    private readonly DbUsersPassword password = new();
    private readonly ComboBox dbBox = new() { MinWidth = 200 }, tableBox = new() { MinWidth = 200 };
    private string database = "*", table = "";
    private List<string> dbList = new(), tableList = new();
    private bool filling;
    private int tablesSeq;
    private readonly List<string> privileges = new();
    private bool withGrant;
    private readonly Region body, privs;
    private string createdAccount = "", createdPassword = "";

    public DbUsersMySqlOp(DbUsersMySqlView page, ConnInfo conn, string op, JObj? selected)
    {
        this.page = page;
        this.conn = conn;
        this.op = op;
        var editKey = op is "create" or "readonly";
        user = new Field(!editKey && selected != null ? selected.Str("user") : "", "", mono: true);
        host = new Field(!editKey && selected != null ? selected.Str("host") : "%", "%", mono: true);
        user.IsEnabled = editKey;
        host.IsEnabled = editKey;
        user.Submitted += () => Ui.Run(Preview);
        host.Submitted += () => Ui.Run(Preview);
        password.Submitted += () => Ui.Run(Preview);
        step = NeedsForm ? "form" : "preview";
        d = new DbUsersDialog(L.T("dbusers.op." + op), op is "grant" or "revoke" ? 620 : 480);
        privs = new Region(BuildPrivileges, false);
        body = new Region(BuildBody, false);
        dbBox.SelectionChanged += (_, _) =>
        {
            if (filling) return;
            SetDatabase(K.ComboValue(dbBox));
        };
        tableBox.SelectionChanged += (_, _) =>
        {
            if (filling) return;
            table = K.ComboValue(tableBox);
            ScopeChanged();
        };
        FillDatabases();
        FillTables();
        body.Refresh();
        d.SetBody(body);
        RenderFooter();
        d.Closed += (_, _) =>
        {
            password.Password = "";
            createdPassword = "";
        };
        d.Loaded += (_, _) =>
        {
            if (op is "grant" or "revoke" or "readonly") Ui.Run(LoadDatabases);
            if (!NeedsForm) Ui.Run(Preview);
            else if (editKey) user.FocusInput();
            else if (op == "password") password.FocusInput();
        };
    }

    public void Show() => d.ShowModal();

    private bool NeedsForm => op is "create" or "password" or "grant" or "revoke" or "readonly";
    private bool DangerOp => op is "drop" or "revoke" or "lock";
    private bool CanExec => page.CanManage && !page.ReadOnlyConn;
    private bool All => privileges.Contains(AllPrivileges);

    private static string ScopeOf(string db, string tbl) => db.Length == 0 || db == "*" ? "global" : tbl.Length > 0 ? "table" : "db";

    private static bool AllowedAt(string priv, string scope) => scope switch
    {
        "global" => true,
        "db" => !GlobalOnly.Contains(priv),
        _ => TableOk.Contains(priv),
    };

    private string Scope => ScopeOf(database, table);

    // ================= 库与表 =================

    private async Task LoadDatabases()
    {
        dbList = await page.Databases();
        FillDatabases();
    }

    private void FillDatabases()
    {
        filling = true;
        dbBox.Items.Clear();
        var items = new List<(string, string)> { ("*", L.T("dbusers.allDatabases")) };
        items.AddRange(dbList.Select(x => (x, x)));
        foreach (var (v, label) in items)
        {
            var it = new ComboBoxItem { Content = label, Tag = v };
            dbBox.Items.Add(it);
            if (v == database) dbBox.SelectedItem = it;
        }
        filling = false;
    }

    private void FillTables()
    {
        filling = true;
        tableBox.Items.Clear();
        var items = new List<(string, string)> { ("", L.T("dbusers.allTables")) };
        items.AddRange(tableList.Select(x => (x, x)));
        foreach (var (v, label) in items)
        {
            var it = new ComboBoxItem { Content = label, Tag = v };
            tableBox.Items.Add(it);
            if (v == table) tableBox.SelectedItem = it;
        }
        tableBox.IsEnabled = database != "*";
        filling = false;
    }

    private void SetDatabase(string db)
    {
        database = db.Length == 0 ? "*" : db;
        table = "";
        tableList = new List<string>();
        FillTables();
        ScopeChanged();
        if (database == "*") return;
        var my = ++tablesSeq;
        Ui.Run(async () =>
        {
            var list = await page.Tables(database);
            if (my != tablesSeq) return;
            tableList = list;
            FillTables();
        });
    }

    /// <summary>范围变了：去掉这个范围不允许的权限</summary>
    private void ScopeChanged()
    {
        var s = Scope;
        privileges.RemoveAll(p => !AllowedAt(p, s));
        privs.Invalidate();
    }

    private void TogglePriv(string p, bool on)
    {
        privileges.Remove(p);
        if (on) privileges.Add(p);
        if (p == AllPrivileges) privs.Invalidate();
    }

    // ================= 预览与执行 =================

    private JObj Params()
    {
        var p = Json.O("user", user.Text.Trim(), "host", host.Text.Trim().Length > 0 ? host.Text.Trim() : "%");
        switch (op)
        {
            case "create":
            case "password":
                p["password"] = password.Password;
                break;
            case "readonly":
                p["password"] = password.Password;
                p["database"] = database == "*" ? "" : database;
                break;
            case "grant":
                p["privileges"] = All ? new List<string> { AllPrivileges } : privileges.ToList();
                p["database"] = database;
                p["table"] = table;
                p["with_grant"] = withGrant;
                break;
            case "revoke":
                p["privileges"] = All ? new List<string> { AllPrivileges } : privileges.ToList();
                p["database"] = database;
                p["table"] = table;
                break;
        }
        return p;
    }

    private string Check()
    {
        if (user.Text.Trim().Length == 0) return L.T("dbusers.err.user");
        if (op is "create" or "password" && password.Password.Length < 8) return L.T("dbusers.err.password", "n", 8);
        if (op == "readonly" && password.Password.Length < 12) return L.T("dbusers.err.password", "n", 12);
        if (op is "grant" or "revoke" && privileges.Count == 0) return L.T("dbusers.err.privs");
        return "";
    }

    private async Task Preview()
    {
        if (busy || step == "done") return;
        fieldErr = NeedsForm ? Check() : "";
        if (fieldErr.Length > 0)
        {
            body.Refresh();
            return;
        }
        SetBusy(true);
        error = "";
        try
        {
            var r = await Core.Post(page.Server, $"/connections/{page.Cid}/users/sql", Json.O("op", op, "params", Params(), "execute", false));
            statements = r.Strs("statements");
            step = "preview";
        }
        catch (Exception e)
        {
            if (NeedsForm) fieldErr = Errors.Text(e);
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
        var p = Params();
        var account = p.Str("user") + "@" + p.Str("host");
        var done = false;
        try
        {
            await Core.Post(page.Server, $"/connections/{page.Cid}/users/sql", Json.O("op", op, "params", p, "execute", true));
            Toast.Success(L.T("dbusers.done." + op));
            done = true;
            if (op is "create" or "readonly")
            {
                createdAccount = $"'{p.Str("user")}'@'{p.Str("host")}'";
                createdPassword = password.Password;
                step = "done";
            }
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally { SetBusy(false); }
        if (!done) return;
        if (step != "done") d.Accept();
        await page.AfterOp(op, account);
    }

    private void SetBusy(bool on)
    {
        busy = on;
        d.Busy = on;
        body.Refresh();
        RenderFooter();
    }

    // ================= 界面 =================

    private UIElement BuildBody() => step switch
    {
        "form" => BuildForm(),
        "preview" => BuildPreview(),
        _ => BuildDone(),
    };

    private UIElement BuildForm()
    {
        var rows = new List<UIElement?>
        {
            K.FormRow(L.T("dbusers.user"), user, null, 96),
            K.FormRow(L.T("dbusers.host"), host, L.T("dbusers.hostTip"), 96),
        };
        if (op is "create" or "password" or "readonly")
            rows.Add(K.FormRow(L.T(op == "password" ? "dbusers.newPassword" : "dbusers.password"), password, null, 96));
        if (op is "grant" or "revoke" or "readonly")
        {
            rows.Add(K.FormRow(L.T("dbusers.database"), K.Left(dbBox), op == "readonly" ? L.T("dbusers.readonlyNote") : null, 96));
            if (op != "readonly") rows.Add(K.FormRow(L.T("dbusers.table"), K.Left(tableBox), null, 96));
        }
        if (op is "grant" or "revoke")
        {
            privs.Refresh();
            rows.Add(K.HLine());
            rows.Add(K.Margin(privs, 0, 10, 0, 0));
        }
        if (fieldErr.Length > 0) rows.Add(K.Margin(DbUsersUi.ErrorBox(fieldErr), 0, 6, 0, 0));
        return K.Col(0, rows);
    }

    private UIElement BuildPrivileges()
    {
        var scope = Scope;
        var all = All;
        var col = new List<UIElement?>();
        var allBox = new CheckBox { IsChecked = all, Content = K.Text(AllPrivileges, 12, TK.Text, FontWeights.SemiBold, mono: true), VerticalAlignment = VerticalAlignment.Center };
        allBox.Checked += (_, _) => TogglePriv(AllPrivileges, true);
        allBox.Unchecked += (_, _) => TogglePriv(AllPrivileges, false);
        col.Add(K.Left(allBox));
        foreach (var (key, list) in Groups)
        {
            var wrap = new WrapPanel();
            foreach (var p in list)
            {
                var allowed = AllowedAt(p, scope);
                var cb = new CheckBox
                {
                    IsChecked = privileges.Contains(p), IsEnabled = allowed && !all, Width = 184, Margin = new Thickness(0, 2, 0, 2),
                    Content = K.Text(p, 12, allowed ? TK.Text : TK.Text3, mono: true), VerticalAlignment = VerticalAlignment.Center,
                };
                var priv = p;
                cb.Checked += (_, _) => TogglePriv(priv, true);
                cb.Unchecked += (_, _) => TogglePriv(priv, false);
                if (!allowed)
                {
                    K.Tip(cb, L.T("dbusers.notAtScope"));
                    ToolTipService.SetShowOnDisabled(cb, true);
                }
                wrap.Children.Add(cb);
            }
            col.Add(K.Col(3, K.Text(L.T("dbusers.group." + key), 11.5, TK.Text3, FontWeights.SemiBold), wrap));
        }
        if (op == "grant")
        {
            var sw = new ToggleSwitch(withGrant);
            sw.Changed += v => withGrant = v;
            col.Add(K.Left(K.Row(8, sw, K.Text("WITH GRANT OPTION", 12, TK.Text, mono: true), K.Info(L.T("dbusers.withGrantTip")))));
        }
        return K.Col(10, col);
    }

    private UIElement BuildPreview()
    {
        var items = new List<UIElement?>();
        if (busy && statements.Count == 0 && error.Length == 0) items.Add(K.Faint(L.T("common.loading"), 12.5));
        if (op == "drop" && statements.Count > 0) items.Add(DbUsersUi.Note("warning", L.T("dbusers.dropWarn"), TK.Danger));
        if (statements.Count > 0)
        {
            var code = new DbUsersCode { MaxHeight = 320 };
            code.Set(DbUsersUi.Statements(statements), page.QueryLang);
            items.Add(code);
        }
        if (!CanExec) items.Add(DbUsersUi.Note("info", L.T(page.ReadOnlyConn ? "dbusers.readOnlyConn" : "dbusers.needManage")));
        if (error.Length > 0) items.Add(DbUsersUi.ErrorBox(error));
        return K.Col(10, items);
    }

    private UIElement BuildDone()
    {
        FrameworkElement Cred(string label, string value)
        {
            var v = K.Selectable(value, 13, TK.Text, mono: true);
            var row = K.Row(6, K.Grow(v), K.IconButton("copy", L.T("common.copy"), () => DbUsersUi.Copy(value), 15, 24));
            return K.Col(4, K.Text(label, 12, TK.Text2), K.Box(row, TK.BgAlt, 5, TK.Border, new Thickness(10, 4, 4, 4)));
        }
        var hint = K.Row(8, K.Top(K.Icon("success", 16, TK.Success)), K.Grow(K.Text(L.T("dbusers.createdHint"), 12.5, TK.Text2, wrap: true)));
        return K.Col(12, hint, Cred(L.T("dbusers.account"), createdAccount), Cred(L.T("dbusers.password"), createdPassword));
    }

    private void RenderFooter()
    {
        d.Footer.Children.Clear();
        if (busy) d.Footer.Children.Add(K.Spin(14));
        switch (step)
        {
            case "form":
                d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
                d.AddButton(L.T("dbusers.previewSql"), () => Ui.Run(Preview), BtnKind.Primary).IsEnabled = !busy;
                break;
            case "preview":
                if (NeedsForm)
                    d.AddButton(L.T("common.back"), () =>
                    {
                        step = "form";
                        error = "";
                        body.Refresh();
                        RenderFooter();
                    }, BtnKind.Ghost, "chevron-left").IsEnabled = !busy;
                d.AddButton(L.T("common.cancel"), d.Cancel).IsEnabled = !busy;
                if (CanExec && statements.Count > 0)
                    d.AddButton(L.T("dbusers.execute"), () => Ui.Run(Execute), DangerOp || conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play").IsEnabled = !busy;
                break;
            default:
                d.AddButton(L.T("common.done"), d.Accept, BtnKind.Primary);
                break;
        }
    }
}
