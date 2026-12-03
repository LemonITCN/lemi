using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 对象树右键菜单与动作（docs/drivers.md §3 的 actions 词表；不认识的词忽略）。
/// 关系库旧对象树就有的节点（MySQL、SQLite 与 PostgreSQL 的库、分组、表、视图、例程、触发器、事件）沿用原来的菜单：
/// data console design new_table ddl erd export import dump run_sql_file truncate drop rename copy_name refresh create_database drop_database。
/// 其余节点（非关系库的全部节点、PostgreSQL 另有的 catalog / 物化视图 / 分区 / 序列 / 类型 / 扩展）按 /nav 的动作词表与网页版 ACTION_GROUPS
/// 分组生成（NavRules）：没有写权限去掉写操作、不是连接管理者去掉账号；驱动追加的菜单项插在危险操作之前，驱动登记的同名动作接管处理。
/// </summary>
internal static class TreeActions
{
    private static readonly string[] Order =
    {
        "data", "console", "|", "design", "new_table", "ddl", "erd", "|", "export", "import", "dump", "run_sql_file", "|",
        "copy_name", "rename", "refresh", "|", "create_database", "truncate", "drop", "drop_database",
    };

    public static IEnumerable<MenuSpec?> Menu(Explorer ex, TreeNode n)
    {
        switch (n.Type)
        {
            case "server": return ServerMenu(ex, n);
            case "ws": return WsMenu(ex, n);
            case "folder":
                return new MenuSpec?[]
                {
                    new(L.T("explorer.newConnection"), () => ConnectionDialog.Open(n.Server!, n.Ws!.Id, null, n.Folder), "plus", Enabled: n.Ws!.AtLeast("admin")),
                    new(L.T("common.refresh"), () => ex.ReloadNode(n.Parent!), "refresh"),
                };
            case "conn": return ConnMenu(ex, n);
            case "nav": return NavRules.Legacy(n.Conn!, n.Nav!) ? NavMenu(ex, n) : DriverNavMenu(ex, n);
        }
        return Array.Empty<MenuSpec?>();
    }

    private static IEnumerable<MenuSpec?> ServerMenu(Explorer ex, TreeNode n)
    {
        var s = n.Server!;
        var items = new List<MenuSpec?>();
        if (s.State == "auth_required") items.Add(new MenuSpec(L.T("auth.login") + "…", () => ServerDialogs.Login(s), "key"));
        if (!s.IsLocal && s.State is "offline" or "error" or "connecting")
            items.Add(new MenuSpec(L.T("server.reconnect"), () => Ui.Run(() => ServerDialogs.Reconnect(s)), "refresh"));
        if (s.Connected)
        {
            items.Add(new MenuSpec(L.T("common.refresh"), () => ex.ReloadNode(n), "refresh"));
            items.Add(new MenuSpec(L.T("settings.wsNew") + "…", () => Ui.Run(() => SettingsWindow.CreateWorkspace(s)), "plus"));
        }
        items.Add(MenuSpec.Sep);
        if (s.IsLocal) items.Add(new MenuSpec(L.T("service.title") + "…", () => SettingsWindow.Open("service"), "globe"));
        items.Add(new MenuSpec(L.T("common.settings") + "…", () => SettingsWindow.Open("account", s.Id), "settings", "Ctrl+,", s.Connected));
        if (!s.IsLocal)
        {
            items.Add(new MenuSpec(L.T("server.edit") + "…", () => ServerDialogs.Edit(s), "edit"));
            items.Add(MenuSpec.Sep);
            if (s.Connected || s.State == "auth_required") items.Add(new MenuSpec(L.T("auth.logout"), () => Ui.Run(() => ServerDialogs.Logout(s)), "logout"));
            items.Add(new MenuSpec(L.T("server.remove"), () => Ui.Run(() => ServerDialogs.Remove(s)), "trash", Danger: true));
        }
        return items;
    }

    private static IEnumerable<MenuSpec?> WsMenu(Explorer ex, TreeNode n)
    {
        var ws = n.Ws!;
        return new MenuSpec?[]
        {
            new(L.T("explorer.newConnection") + "…", () => ConnectionDialog.Open(ws.Server, ws.Id, null), "plus", Enabled: ws.AtLeast("admin")),
            new(L.T("common.refresh"), () => ex.ReloadNode(n), "refresh"),
            MenuSpec.Sep,
            new(L.T("shell.workspaceSettings") + "…", () => SettingsWindow.Open("workspace", ws.Server.Id, ws.Id), "settings"),
        };
    }

    private static IEnumerable<MenuSpec?> ConnMenu(Explorer ex, TreeNode n)
    {
        var c = n.Conn!;
        var items = new List<MenuSpec?>
        {
            new(L.T("explorer.newConsole"), () => MainWindow.OpenConsole(c, NavRules.DefaultDb(c), ""), "terminal", "Ctrl+T"),
            new(L.T("common.refresh"), () => ex.ReloadNode(n), "refresh"),
            new(L.T("explorer.test"), () => Ui.Run(() => TestConnection(c)), "plug"),
        };
        if (c.DriverInfo?.Has("introspect") == true && c.Driver == "sqlite")
            items.Add(new MenuSpec(L.T("erd.open"), () => MainWindow.OpenErd(c, "main", ""), "erd"));
        // 功能模块追加的项（备份、健康检查、监控、数据库账号……）
        var extra = new List<MenuSpec?>();
        foreach (var f in Modules.ConnectionMenus)
        {
            try { extra.AddRange(f(c).Where(x => x != null)); }
            catch (Exception e) { Log.Error("连接菜单项出错：" + e.Message); }
        }
        if (extra.Count > 0)
        {
            items.Add(MenuSpec.Sep);
            items.AddRange(extra);
        }
        if (c.CanManage)
        {
            items.Add(MenuSpec.Sep);
            items.Add(new MenuSpec(L.T("common.edit") + "…", () => ConnectionDialog.Open(c.Server, c.WorkspaceId, c), "edit"));
            items.Add(new MenuSpec(L.T("common.delete"), () => Ui.Run(() => DeleteConnection(c)), "trash", Danger: true));
        }
        items.Add(MenuSpec.Sep);
        items.Add(new MenuSpec(L.T("explorer.copyName"), () => Clipboard2.SetText(c.Name), "copy"));
        return items;
    }

    private static IEnumerable<MenuSpec?> NavMenu(Explorer ex, TreeNode n)
    {
        var acts = new HashSet<string>(n.Actions);
        var items = new List<MenuSpec?>();
        foreach (var a in Order)
        {
            if (a == "|") { items.Add(MenuSpec.Sep); continue; }
            if (!acts.Contains(a)) continue;
            if (Item(ex, n, a) is { } m) items.Add(m);
        }
        return items;
    }

    private static MenuSpec? Item(Explorer ex, TreeNode n, string a)
    {
        var c = n.Conn!;
        var tableLike = n.NavKind is "table" or "view" or "matview" or "collection" or "partition";
        var write = c.CanWrite;
        return a switch
        {
            "data" => new MenuSpec(L.T("explorer.openData"), () => Run(ex, n, a), "table"),
            "console" => new MenuSpec(tableLike ? L.T("console.selectInConsole") : L.T("explorer.newConsole"), () => Run(ex, n, a), "terminal"),
            "design" => new MenuSpec(L.T("designer.design"), () => Run(ex, n, a), "columns", Enabled: write),
            "new_table" => new MenuSpec(L.T("designer.newTable"), () => Run(ex, n, a), "plus", Enabled: write),
            "ddl" => new MenuSpec(L.T("ddl.view"), () => Run(ex, n, a), "code"),
            "erd" => new MenuSpec(L.T("erd.open"), () => Run(ex, n, a), "erd"),
            "export" => new MenuSpec(L.T("dataio.exportData"), () => Run(ex, n, a), "download"),
            "import" => new MenuSpec(L.T("dataio.importData"), () => Run(ex, n, a), "upload", Enabled: write),
            "dump" => new MenuSpec(L.T("dataio.exportSqlFile"), () => Run(ex, n, a), "file"),
            "run_sql_file" => new MenuSpec(L.T("dataio.runSqlFile"), () => Run(ex, n, a), "play", Enabled: write),
            "copy_name" => new MenuSpec(L.T("explorer.copyName"), () => Run(ex, n, a), "copy"),
            "rename" => n.NavKind == "table" ? new MenuSpec(L.T("common.rename") + "…", () => Run(ex, n, a), "edit", Enabled: write) : null,
            "refresh" => new MenuSpec(L.T("common.refresh"), () => Run(ex, n, a), "refresh", "F5"),
            "create_database" => c.Language.StartsWith("sql", StringComparison.Ordinal) ? new MenuSpec(L.T("win.tree.createDatabase") + "…", () => Run(ex, n, a), "plus", Enabled: write) : null,
            "truncate" => c.Language.StartsWith("sql", StringComparison.Ordinal) ? new MenuSpec(L.T("dataio.truncate"), () => Run(ex, n, a), "filter-x", Enabled: write, Danger: true) : null,
            "drop" => c.Language.StartsWith("sql", StringComparison.Ordinal) ? new MenuSpec(L.T("win.tree.drop") + "…", () => Run(ex, n, a), "trash", Enabled: write, Danger: true) : null,
            "drop_database" => c.Language.StartsWith("sql", StringComparison.Ordinal) ? new MenuSpec(L.T("win.tree.dropDatabase") + "…", () => Run(ex, n, a), "trash", Enabled: write, Danger: true) : null,
            _ => null,
        };
    }

    // ================= 非关系库节点（动作词表） =================

    /// <summary>
    /// 按动作词表与网页版 ACTION_GROUPS 分组生成的菜单（组间分隔线）：没有写权限时去掉写操作，不是连接管理者时去掉账号；
    /// 驱动追加的菜单项（DriverUi.Menu）插在危险操作那一组之前，没有危险操作时放在最后。
    /// </summary>
    private static IEnumerable<MenuSpec?> DriverNavMenu(Explorer ex, TreeNode n)
    {
        var c = n.Conn!;
        var groups = NavRules.MenuGroups(n.Nav!, c.CanWrite, c.CanManage);
        var extra = new List<MenuSpec?>();
        if (DriverUi.For(c)?.Menu is { } menu)
        {
            try { extra.AddRange(menu(Context(ex, n, "")).Where(x => x != null)); }
            catch (Exception e) { Log.Error("驱动菜单项出错：" + e.Message); }
        }
        var dangerLast = groups.Count > 0 && groups[groups.Count - 1].All(NavRules.DangerActions.Contains);
        var items = new List<MenuSpec?>();
        for (var i = 0; i < groups.Count; i++)
        {
            if (dangerLast && i == groups.Count - 1 && extra.Count > 0)
            {
                items.Add(MenuSpec.Sep);
                items.AddRange(extra);
            }
            items.Add(MenuSpec.Sep);
            foreach (var a in groups[i])
            {
                var act = a;
                items.Add(new MenuSpec(NavRules.ActionLabel(act), () => RunNav(ex, n, act), NavRules.ActionIcons.TryGetValue(act, out var ic) ? ic : null,
                    act == "refresh" ? "F5" : null, Danger: NavRules.DangerActions.Contains(act)));
            }
        }
        if (!dangerLast && extra.Count > 0)
        {
            items.Add(MenuSpec.Sep);
            items.AddRange(extra);
        }
        return items;
    }

    /// <summary>驱动界面扩展用的节点上下文；Refresh 刷新节点所在的层（节点展开着时连同它的下一层），删除、改名后关掉这个对象的标签</summary>
    public static NodeContext Context(Explorer ex, TreeNode n, string action) => new()
    {
        Conn = n.Conn!, Node = n.Nav!, CanWrite = n.Conn!.CanWrite, CanManage = n.Conn.CanManage,
        Refresh = () => AfterAction(ex, n, action),
    };

    private static void AfterAction(Explorer ex, TreeNode n, string action)
    {
        if (n.Parent is { Type: "conn" or "nav" } p) ex.ReloadNode(p);
        else if (n.Expandable) ex.ReloadNode(n);
        if (action is not ("drop" or "rename" or "drop_database")) return;
        var c = n.Conn!;
        var cat = n.RefCatalog;
        var db = n.RefDb;
        var name = n.Ref.Str("table");
        if (Workbench.Current is not { } wb) return;
        foreach (var t in wb.Tabs.Where(t => t.ConnectionId == c.Id && t.ServerId == c.Server.Id && t.Catalog == cat && t.Db == db).ToList())
        {
            var obj = t switch { TableTab tt => tt.Table, DriverStructureTab st => st.Table, DriverDataTab dt => dt.Table, _ => null };
            if (obj == null) continue;
            if (action == "drop_database" || obj == name) wb.Close(t, true);
        }
    }

    /// <summary>
    /// 执行动作词表里的一个动作（非关系库节点的菜单与双击）：驱动接管了的交给驱动；结构类动作打开结构标签，data 打开数据，
    /// console 打开控制台并预填浏览查询，管理动作走通用的 /actions 对话框（危险动作在执行前输入对象名确认）。
    /// </summary>
    public static void RunNav(Explorer ex, TreeNode n, string action)
    {
        var c = n.Conn;
        if (c == null || n.Nav == null) return;
        if (DriverUi.For(c)?.Actions.TryGetValue(action, out var custom) == true && custom != null)
        {
            try { custom(Context(ex, n, action)); }
            catch (Exception e) { Toast.Error(e); }
            return;
        }
        var db = n.RefDb;
        var cat = n.RefCatalog;
        var table = n.Ref.Str("table");
        switch (action)
        {
            case "data":
                DriverHosts.OpenData(c, cat, db, table.Length > 0 ? table : n.Name);
                return;
            case "console":
                OpenNavConsole(c, n);
                return;
            case "ddl":
                MainWindow.OpenDdl(c, db, n.Ref.Str("type", n.NavKind), table.Length > 0 ? table : n.Name, cat);
                return;
            case "copy_name":
                if (Clipboard2.SetText(NavRules.CopyName(n.Nav))) Toast.Success(L.T("common.copied"));
                return;
            case "refresh":
                if (n.Expandable) ex.ReloadNode(n);
                else if (n.Parent is { Type: "conn" or "nav" } p) ex.ReloadNode(p);
                return;
            case "export":
                ExportDialog.Open(c, db, table, cat);
                return;
            case "import":
                if (ImportDialog.Open(c, db, table.Length > 0 ? table : n.Name, cat) && n.Parent is { Type: "conn" or "nav" } ip) ex.ReloadNode(ip);
                return;
            case "monitor":
                MonitorModule.Open(c);
                return;
            case "users":
                DbUsersModule.Open(c);
                return;
            case "backup":
                if (MainWindow.Instance is { } w && AppState.Workspace(c.Server.Id, c.WorkspaceId) is { } ws) BackupModule.OpenIn(w, ws, "plans", c.Id);
                return;
        }
        if (NavRules.StructureActions.TryGetValue(action, out var section))
        {
            DriverHosts.OpenStructure(c, cat, db, table.Length > 0 ? table : n.Name, section);
            return;
        }
        if (NavRules.AdminActions.Contains(action)) DriverHosts.RunAction(Context(ex, n, action), action);
    }

    /// <summary>
    /// 节点的「新建查询控制台」：定位到节点所在的库（与 catalog）；对象节点预填驱动登记的浏览查询（LanguageSpec.BrowseTemplate），
    /// SQL 系语言的表类对象沿用关系库的写法（SELECT … LIMIT 100 并执行）
    /// </summary>
    private static void OpenNavConsole(ConnInfo c, TreeNode n)
    {
        var db = n.RefDb;
        var cat = n.RefCatalog;
        var table = n.Ref.Str("table");
        var title = NavRules.ConsoleTitle(c, cat, db);
        if (table.Length > 0 && NavRules.IsSql(c) && n.NavKind is "table" or "view" or "matview" or "partition")
        {
            MainWindow.OpenConsole(c, db, cat, $"SELECT * FROM {SqlText.Qualified(c.Language, db, table)} LIMIT 100;", autorun: true, title: title);
            return;
        }
        var sql = "";
        if (table.Length > 0 && n.NavKind is not ("folder" or "database" or "catalog") && DriverUi.Language(c.Language)?.BrowseTemplate is { } tpl)
        {
            try { sql = tpl(table, ""); }
            catch (Exception e) { Log.Error("浏览查询模板出错：" + e.Message); }
        }
        MainWindow.OpenConsole(c, db, cat, sql, title: title);
    }

    // ================= 关系库节点（原来的菜单） =================

    /// <summary>执行一个动作（右键菜单、双击默认动作共用）：关系库旧有的节点按原来的写法，其余按动作词表</summary>
    public static void Run(Explorer ex, TreeNode n, string action)
    {
        if (n.Conn == null || n.Nav == null) return;
        if (NavRules.Legacy(n.Conn, n.Nav)) RunLegacy(ex, n, action);
        else RunNav(ex, n, action);
    }

    private static void RunLegacy(Explorer ex, TreeNode n, string action)
    {
        var c = n.Conn;
        if (c == null) return;
        var db = n.RefDb.Length > 0 ? n.RefDb : NavRules.DefaultDb(c);
        var cat = n.RefCatalog;
        var name = n.RefTable;
        switch (action)
        {
            case "data":
                MainWindow.OpenTable(c, db, name, cat);
                break;
            case "console":
                if (n.NavKind is "table" or "view" or "matview" or "partition" && c.Language.StartsWith("sql", StringComparison.Ordinal))
                    MainWindow.OpenConsole(c, db, cat, $"SELECT * FROM {SqlText.Qualified(c.Language, db, name)} LIMIT 100;", autorun: true);
                else MainWindow.OpenConsole(c, db, cat);
                break;
            case "design":
                MainWindow.OpenDesigner(c, db, name, cat);
                break;
            case "rename":
                MainWindow.OpenDesigner(c, db, name, cat, "options");
                break;
            case "new_table":
                MainWindow.OpenDesigner(c, db, "", cat);
                break;
            case "ddl":
                MainWindow.OpenDdl(c, db, n.Ref.Str("type", n.NavKind), name, cat);
                break;
            case "erd":
                MainWindow.OpenErd(c, db, cat);
                break;
            case "export":
                ExportDialog.Open(c, db, name, cat);
                break;
            case "import":
                ImportDialog.Open(c, db, name, cat);
                break;
            case "dump":
                DumpExportDialog.Open(c, db, n.NavKind is "table" or "view" ? new List<string> { name } : null);
                break;
            case "run_sql_file":
                RunSqlFileDialog.Open(c, db);
                break;
            case "copy_name":
                Clipboard2.SetText(n.Name);
                break;
            case "refresh":
                ex.ReloadNode(n);
                break;
            case "create_database":
            {
                var nm = Dialogs.Prompt(L.T("win.tree.createDatabase"), L.T("common.name"));
                if (nm != null) Ui.Run(() => ExecuteDdl(ex, c, "", $"CREATE DATABASE {SqlText.Quote(c.Language, nm)}", nm, null));
                break;
            }
            case "truncate":
            case "drop":
            case "drop_database":
                Ui.Run(() => DangerOp(ex, n, action));
                break;
        }
    }

    private static async Task DangerOp(Explorer ex, TreeNode n, string op)
    {
        var c = n.Conn!;
        var db = n.RefDb;
        var name = op == "drop_database" ? db : n.RefTable;
        var kind = op == "drop_database" ? "database" : n.Ref.Str("type", n.NavKind);
        var sql = op switch
        {
            "truncate" => (c.Driver == "sqlite" ? "DELETE FROM " : "TRUNCATE TABLE ") + SqlText.Qualified(c.Language, db, name),
            "drop_database" => "DROP DATABASE " + SqlText.Quote(c.Language, db),
            _ => $"DROP {SqlText.KindKeyword(kind)} {SqlText.Qualified(c.Language, db, name)}",
        };
        var title = op == "truncate" ? L.T("dataio.truncateTitle", "name", name) : L.T("dataio.dropTitle", "name", name);
        var hint = op == "truncate" ? L.T("dataio.truncateHint") : L.T("dataio.dropHint");
        // 表以外的对象（库、视图、函数等）提示里不说「表名」
        var prompt = kind == "table" || op == "truncate" ? null : L.T("explorer.actTypeName", "name", name);
        if (!Dialogs.TypeToConfirm(title, hint + "\n\n" + sql, name, op == "truncate" ? L.T("dataio.truncate").TrimEnd('…') : L.T("win.tree.drop"), prompt)) return;
        if (c.IsProd && !Dialogs.Confirm(L.T("dataio.prodDangerTitle"), L.T("dataio.prodDangerHint", "conn", c.Name, "sql", sql), L.T("common.confirm"), true)) return;
        await ExecuteDdl(ex, c, op == "drop_database" ? "" : db, sql, name, op == "truncate" ? L.T("dataio.truncated", "name", name) : L.T("dataio.dropped", "name", name), n.RefCatalog);
        if (op != "truncate")
            foreach (var t in Workbench.Current!.Tabs.Where(t => t.ConnectionId == c.Id && t.Catalog == n.RefCatalog && t.Db == db
                                                                 && (op == "drop_database" || t is TableTab tt && tt.Table == name || t is DesignerTab dt && dt.Table == name)).ToList())
                Workbench.Current.Close(t, true);
    }

    /// <summary>在临时会话里执行一条结构语句（清空、删除、建库），完成后刷新对象树；catalog 为有 catalog 层的驱动（PostgreSQL）的数据库</summary>
    public static async Task ExecuteDdl(Explorer ex, ConnInfo c, string db, string sql, string name, string? okText, string catalog = "")
    {
        var sid = "";
        try
        {
            var body = Json.O("db", db);
            if (catalog.Length > 0) body["catalog"] = catalog;
            sid = (await Core.Post(c.Server.Id, $"/connections/{c.Id}/sessions", body)).Str("id");
            var r = await Core.Post(c.Server.Id, $"/sessions/{sid}/execute", Json.O("sql", sql, "text", sql));
            var bad = r.ArrOrEmpty("results").Objs().FirstOrDefault(x => x.Str("kind") == "error");
            if (bad != null) throw new CoreError("sql_error", bad.Str("error"));
            Toast.Success(okText ?? L.T("common.done"));
            ex.ReloadConnection(c.Server.Id, c.Id, db.Length > 0 ? db : null);
            if (db.Length == 0) ex.ReloadConnection(c.Server.Id, c.Id);
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            if (sid.Length > 0) _ = Core.Delete(c.Server.Id, $"/sessions/{sid}").ContinueWith(_ => { }, TaskScheduler.Default);
        }
    }

    public static async Task TestConnection(ConnInfo c)
    {
        try
        {
            var r = await Core.Post(c.Server.Id, $"/connections/{c.Id}/test");
            var srv = r.ObjOrEmpty("server");
            Toast.Success(L.T("explorer.testOk", "product", srv.Str("product"), "version", srv.Str("version"), "ms", r.Num("latency_ms")));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    private static async Task DeleteConnection(ConnInfo c)
    {
        if (!Dialogs.Confirm(L.T("explorer.deleteTitle", "name", c.Name), L.T("explorer.deleteHint"), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(c.Server.Id, $"/connections/{c.Id}");
            Workbench.Current?.CloseForConnection(c.Server.Id, c.Id);
            AppState.InvalidateConns(c.Server.Id, c.WorkspaceId);
        }
        catch (Exception e) { Toast.Error(e); }
    }
}

/// <summary>
/// SQL 标识符引用（对象树的清空、删除、建库与「在控制台查询」模板用；与网页版 lib/sql.ts 同一规则）：
/// MySQL 反引号，其余（SQLite、PostgreSQL）双引号；SQLite 的 main 库省略库名。
/// </summary>
internal static class SqlText
{
    public static string Quote(string language, string name)
        => language == "sql:mysql" ? "`" + name.Replace("`", "``") + "`" : "\"" + name.Replace("\"", "\"\"") + "\"";

    public static string Qualified(string language, string db, string name)
    {
        if (db.Length == 0 || language == "sql:sqlite" && db == "main") return Quote(language, name);
        return Quote(language, db) + "." + Quote(language, name);
    }

    public static string KindKeyword(string kind) => kind switch
    {
        "view" => "VIEW",
        "matview" => "MATERIALIZED VIEW",
        "procedure" => "PROCEDURE",
        "function" => "FUNCTION",
        "trigger" => "TRIGGER",
        "event" => "EVENT",
        "sequence" => "SEQUENCE",
        "type" => "TYPE",
        "database" => "DATABASE",
        _ => "TABLE",
    };
}
