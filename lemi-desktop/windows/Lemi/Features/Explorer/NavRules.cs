namespace Lemi;

/// <summary>
/// 通用对象树的规则（网页版 lib/nav.ts，docs/drivers.md §3）：数据模型判断、动作词表的分组与权限过滤、危险 / 管理 / 结构动作、
/// 节点图标、分组文件夹的本地化名称、灰色附注、库的显示名与控制台标题。对象树、管理动作对话框、控制台与表格页共用。
/// </summary>
internal static class NavRules
{
    /// <summary>数据模型：relational | document | keyvalue | search（驱动描述还没取到时按关系库）</summary>
    public static string ModelOf(ConnInfo? c) => c?.DriverInfo?.Model is { Length: > 0 } m ? m : "relational";

    public static bool Relational(ConnInfo? c) => ModelOf(c) == "relational";

    /// <summary>有 catalog 层（PostgreSQL：catalog 是数据库，库是模式）</summary>
    public static bool HasCatalogs(ConnInfo? c) => (c?.DriverInfo?.Levels.Str("catalog") ?? "").Length > 0;

    /// <summary>打开控制台时的默认库（有 catalog 层的驱动给空，见 ConnInfo.DefaultDb）</summary>
    public static string DefaultDb(ConnInfo c) => c.DefaultDb;

    /// <summary>SQL 系查询语言</summary>
    public static bool IsSql(ConnInfo c) => c.Language.StartsWith("sql", StringComparison.Ordinal);

    /// <summary>关系库旧对象树就有的节点类型：菜单与双击沿用原来的写法（PostgreSQL 另有的物化视图、分区、序列等按动作词表出菜单）</summary>
    public static readonly HashSet<string> LegacyKinds = new(StringComparer.Ordinal) { "database", "folder", "table", "view", "procedure", "function", "trigger", "event" };

    public static bool Legacy(ConnInfo c, JObj nav) => Relational(c) && LegacyKinds.Contains(nav.Str("kind"));

    /// <summary>右键菜单的分组与顺序（组间加分隔线）；不在这里的词（关系库专用的 erd、dump、run_sql_file）忽略</summary>
    public static readonly string[][] ActionGroups =
    {
        new[] { "data", "console", "ddl" },
        new[] { "design", "indexes", "mapping", "settings", "stats" },
        new[] { "export", "import" },
        new[] { "new_table", "new_collection", "new_key", "new_index", "create_database" },
        new[] { "rename", "ttl" },
        new[] { "monitor", "users", "backup" },
        new[] { "copy_name", "refresh" },
        new[] { "truncate", "delete_keys", "flush", "drop", "drop_database" },
    };

    /// <summary>危险动作：要输入对象名二次确认</summary>
    public static readonly HashSet<string> DangerActions = new(StringComparer.Ordinal) { "drop", "truncate", "flush", "delete_keys", "drop_database" };

    /// <summary>走 POST /connections/{cid}/actions（先预览、后执行）的管理动作</summary>
    public static readonly HashSet<string> AdminActions = new(StringComparer.Ordinal)
    {
        "new_table", "new_collection", "new_key", "new_index", "create_database", "rename", "ttl", "truncate", "delete_keys", "flush", "drop", "drop_database",
    };

    /// <summary>查看结构的动作 → 结构标签定位到的分区</summary>
    public static readonly Dictionary<string, string> StructureActions = new(StringComparer.Ordinal)
    {
        ["design"] = "fields", ["indexes"] = "indexes", ["mapping"] = "mapping", ["settings"] = "settings", ["stats"] = "stats",
    };

    /// <summary>要写权限的动作（只读连接、只读成员看不到）</summary>
    public static bool NeedsWrite(string a) => AdminActions.Contains(a) || a == "import";

    /// <summary>动作的图标</summary>
    public static readonly Dictionary<string, string> ActionIcons = new(StringComparer.Ordinal)
    {
        ["data"] = "table", ["console"] = "terminal", ["ddl"] = "code", ["design"] = "columns", ["indexes"] = "index", ["mapping"] = "schema",
        ["settings"] = "settings", ["stats"] = "chart", ["export"] = "download", ["import"] = "upload", ["new_table"] = "plus", ["new_collection"] = "plus",
        ["new_key"] = "plus", ["new_index"] = "plus", ["create_database"] = "plus", ["rename"] = "edit", ["ttl"] = "clock", ["monitor"] = "pulse",
        ["users"] = "users", ["backup"] = "archive", ["copy_name"] = "copy", ["refresh"] = "refresh", ["truncate"] = "filter-x", ["delete_keys"] = "trash",
        ["flush"] = "trash", ["drop"] = "trash", ["drop_database"] = "trash",
    };

    /// <summary>节点右键菜单的动作分组：只留认识的词并按分组排好；没有写权限时去掉写操作，不是连接管理者时去掉账号</summary>
    public static List<List<string>> MenuGroups(JObj nav, bool canWrite, bool canManage)
    {
        var have = new HashSet<string>(nav.Strs("actions"), StringComparer.Ordinal);
        var outList = new List<List<string>>();
        foreach (var g in ActionGroups)
        {
            var list = g.Where(a => have.Contains(a) && (canWrite || !NeedsWrite(a)) && (canManage || a != "users")).ToList();
            if (list.Count > 0) outList.Add(list);
        }
        return outList;
    }

    /// <summary>动作的菜单文字（网页版 explorer.act.&lt;动作&gt;）</summary>
    public static string ActionLabel(string a) => L.Has("explorer.act." + a) ? L.T("explorer.act." + a) : a;

    // ---------- 节点 ----------

    /// <summary>容器节点（catalog、库、分组文件夹）：名称过滤不作用在它们上面</summary>
    public static readonly HashSet<string> ContainerKinds = new(StringComparer.Ordinal) { "catalog", "database", "folder" };

    private static readonly Dictionary<string, string> KindIcons = new(StringComparer.Ordinal)
    {
        ["catalog"] = "catalog", ["database"] = "database", ["folder"] = "folder", ["table"] = "table", ["view"] = "view", ["matview"] = "matview",
        ["partition"] = "partition", ["procedure"] = "procedure", ["function"] = "function", ["trigger"] = "trigger", ["event"] = "event",
        ["sequence"] = "sequence", ["type"] = "datatype", ["extension"] = "extension", ["collection"] = "collection", ["gridfs"] = "gridfs",
        ["index"] = "index", ["datastream"] = "datastream", ["alias"] = "link", ["template"] = "template", ["key"] = "key", ["column"] = "column",
        ["user"] = "user", ["role"] = "shield",
    };

    /// <summary>节点图标：服务端给的图标名在图标集里就用它，否则按节点类型取</summary>
    public static string Icon(JObj nav)
    {
        var icon = nav.Str("icon");
        if (icon.Length > 0 && IconSet.Has(icon)) return icon;
        return KindIcons.TryGetValue(nav.Str("kind"), out var k) && IconSet.Has(k) ? k : "dot";
    }

    /// <summary>关系库旧对象树就有的分组（文案在 explorer.&lt;分组&gt; 下），其余在 explorer.group.&lt;分组&gt; 下</summary>
    private static readonly HashSet<string> LegacyGroups = new(StringComparer.Ordinal) { "tables", "views", "procedures", "functions", "triggers", "events" };

    /// <summary>分组文件夹的本地化名称；没有 group 或没有文案时为空（显示 name）</summary>
    public static string GroupLabel(JObj nav)
    {
        var g = nav.Str("group");
        if (nav.Str("kind") != "folder" || g.Length == 0) return "";
        var key = LegacyGroups.Contains(g) ? "explorer." + g : "explorer.group." + g;
        return L.Has(key) ? L.T(key) : "";
    }

    /// <summary>节点的显示名：驱动登记的 Label（DriverUi.LabelOf）→ 分组的本地化名称 → name</summary>
    public static string Label(ConnInfo c, JObj nav)
    {
        var name = nav.Str("name");
        try
        {
            var s = DriverUi.LabelOf(c, nav);
            if (s.Length > 0 && s != name) return s;
        }
        catch (Exception e) { Log.Error("节点显示名出错：" + e.Message); }
        var g = GroupLabel(nav);
        return g.Length > 0 ? g : name;
    }

    /// <summary>文件夹节点的对象数：count，或者没扫完时 detail 里的「37+」</summary>
    public static int? FolderCount(JObj nav)
    {
        if (nav["count"] is double d) return (int)d;
        var m = System.Text.RegularExpressions.Regex.Match(nav.Str("detail").Trim(), @"^(\d[\d,]*)\+?$");
        return m.Success && int.TryParse(m.Groups[1].Value.Replace(",", ""), out var n) ? n : null;
    }

    /// <summary>灰色附注：分组为对象数，库与 catalog 为大小，其余为服务端给的附注</summary>
    public static string MetaText(JObj nav)
    {
        switch (nav.Str("kind"))
        {
            case "folder":
                return nav["count"] is double cnt ? Json.FormatNumber(cnt) : nav.Str("detail");
            case "database":
            case "catalog":
                return nav.Num("size_bytes") > 0 ? Fmt.Bytes(nav.Num("size_bytes")) : nav.Str("detail");
        }
        return nav.Str("detail");
    }

    /// <summary>复制名称：对象用完整名（ref.table，Redis 键为完整键名），库与文件夹用 name</summary>
    public static string CopyName(JObj nav) => nav.ObjOrEmpty("ref").Str("table") is { Length: > 0 } t ? t : nav.Str("name");

    /// <summary>库（第二级）的显示名：控制台的库下拉、标签标题等不在对象树里的地方用，规则同节点显示名（Redis 的 0 显示为 db0）</summary>
    public static string DbLabel(ConnInfo c, string db)
    {
        if (db.Length == 0) return "";
        var n = Json.O("key", db, "path", Json.A(db), "kind", "database", "name", db, "icon", "database", "expandable", true, "actions", new JArr(),
            "ref", Json.O("db", db, "type", "database"));
        return Label(c, n);
    }

    /// <summary>控制台标签的标题：连接名 · [catalog.]库（SQLite 的 main 与搜索库固定的 _ 不写）</summary>
    public static string ConsoleTitle(ConnInfo c, string catalog, string db)
    {
        var hideDb = db.Length == 0 || c.Driver == "sqlite" && db == "main" || ModelOf(c) == "search" && db == "_";
        var where = hideDb ? catalog : (catalog.Length > 0 ? catalog + "." : "") + DbLabel(c, db);
        return where.Length > 0 ? c.Name + " · " + where : c.Name;
    }
}
