using System.Text.RegularExpressions;

namespace Lemi;

/// <summary>
/// 备份按驱动的差异（网页版 PlanEditor.vue、RestoreWizard.vue、RunDetail.vue、RestoresPane.vue 里按驱动分支的地方，docs/drivers.md §8、§12.10）：
/// 哪些连接能备份、库的叫法与显示名、方式说明、范围说明、校验连接的说明、还原方式与能否改名、「下载为原始格式」的文字。
/// 计划能否选库、校验要不要校验连接以接口为准（GET /backups/methods 的 select_databases、verify_connection），这里只管文案与界面分支。
/// </summary>
internal static class BackupDrivers
{
    /// <summary>驱动描述里的备份方式（Info.methods，与 /backups/methods 的方式一致）</summary>
    public static List<string> Methods(DriverInfo d) => d.Raw.Strs("methods");

    /// <summary>
    /// 能做备份的连接（同网页版：驱动描述里有备份方式）。还没取到驱动描述、或连的是驱动描述里还没有 methods 的旧版服务器时，
    /// 按原来的规则只有 MySQL 与 SQLite
    /// </summary>
    public static bool Backupable(ConnInfo c) => c.DriverInfo is { } d && d.Raw.Has("methods") ? Methods(d).Count > 0 : c.Driver is "mysql" or "sqlite";

    /// <summary>
    /// 库（第二级）的显示名（网页版 dbDisplayName）：驱动登记了 DriverUi.Label 时按它显示（Redis 的逻辑库 0 显示为 db0），否则原名。
    /// 不在对象树里的地方（计划选库、还原映射与预检、备份详情、计划与还原记录）都用它。
    /// </summary>
    public static string DbLabel(string driver, string db)
    {
        if (db.Length == 0 || DriverUi.For(driver)?.Label is not { } label) return db;
        // path 是只含库名的数组（不能写 Json.A(db)：字符串会按 IEnumerable<char> 拆成字符）
        var node = Json.O("key", db, "path", Json.A((object)db), "kind", "database", "name", db, "icon", "database", "expandable", true,
            "actions", new JArr(), "ref", Json.O("db", db, "type", "database"));
        try { return label(node) is { Length: > 0 } s ? s : db; }
        catch (Exception e)
        {
            Log.Error("库显示名出错：" + e.Message);
            return db;
        }
    }

    public static string DbLabels(string driver, IEnumerable<string> dbs) => string.Join(", ", dbs.Select(d => DbLabel(driver, d)));

    /// <summary>「库」在这个驱动里的叫法（PostgreSQL 为模式、Redis 为逻辑库，按界面语言）；驱动没说时为空</summary>
    public static string DbWord(ConnInfo? c) => c?.DriverInfo?.LevelName("db") ?? "";

    /// <summary>
    /// 方式说明：有驱动专用的说明时用它（网页版的 backup.methodHelp.&lt;方式&gt;_&lt;驱动&gt;；网页版还没有的 PostgreSQL、Elasticsearch
    /// 自研导出器用 Windows 端的同名键），否则用通用的；都没有时为 null（服务端新增的方式）
    /// </summary>
    public static string? MethodHelp(string id, string driver)
    {
        foreach (var key in new[] { $"backup.methodHelp.{id}_{driver}", $"win.backup.methodHelp.{id}_{driver}", "backup.methodHelp." + id })
            if (L.Has(key)) return L.T(key);
        return null;
    }

    /// <summary>计划不能选库时的范围说明（SQLite 整个文件；Elasticsearch 全部索引、数据流与模板）</summary>
    public static string WholeScope(string driver) => driver switch
    {
        "sqlite" => L.T("backup.form.sqliteScope"),
        "elasticsearch" => L.T("win.backup.scopeEs"),
        _ => L.T("win.backup.scopeWhole"),
    };

    /// <summary>校验连接的说明（同网页版按驱动选；网页版没有 Elasticsearch 的，用 Windows 端的；其他驱动用通用说法）</summary>
    public static string VerifyConnHelp(string driver) => driver switch
    {
        "mysql" => L.T("backup.form.verifyConnHelp"),
        "postgres" => L.T("backup.form.verifyConnHelpPg"),
        "mongodb" => L.T("backup.form.verifyConnHelpMongo"),
        "redis" => L.T("backup.form.verifyConnHelpRedis"),
        "elasticsearch" => L.T("win.backup.verifyConnHelpEs"),
        _ => L.T("win.backup.verifyConnHelpGeneric"),
    };

    /// <summary>某种备份可选的还原方式（同网页版 RestoreWizard 的 methodOptions，第一项为默认）</summary>
    public static string[] RestoreOptions(string backupMethod) => backupMethod switch
    {
        "mysqldump" => new[] { "mysql", "lemi" },
        "pg_dump" => new[] { "psql", "lemi" },
        "mongodump" => new[] { "mongorestore", "lemi" },
        "sqlite_file" => new[] { "sqlite_file" },
        "commands" => new[] { "commands" },
        _ => new[] { "lemi" },
    };

    /// <summary>
    /// 还原时能不能改库名（同网页版 canMap）：MySQL 的库、MongoDB 的库、Redis 的逻辑库号能改；PostgreSQL 的模式只有自研导入器能改，
    /// psql 还原 pg_dump 的备份时不能；SQLite、Elasticsearch 不能
    /// </summary>
    public static bool CanMap(string driver, string restoreMethod) => driver is "mysql" or "mongodb" or "redis" || driver == "postgres" && restoreMethod == "lemi";

    /// <summary>预检按库列出（库、模式、逻辑库，确认时输入库名）；SQLite、Elasticsearch 按整个连接（确认时输入连接名）</summary>
    public static bool PerDatabase(string driver) => driver is "mysql" or "postgres" or "mongodb" or "redis";

    public static string MappingLabel(string driver) => driver == "postgres" ? L.T("backup.restore.mappingPg") : L.T("backup.restore.mapping");

    public static string MappingHelp(string driver) => driver switch
    {
        "postgres" => L.T("backup.restore.mappingHelpPg"),
        "redis" => L.T("win.backup.restore.mappingHelpRedis"),
        _ => L.T("backup.restore.mappingHelp"),
    };

    /// <summary>不能改名时的说明：按原名还原、会替换或覆盖什么</summary>
    public static string NoMapHint(string driver) => driver switch
    {
        "sqlite" => L.T("backup.restore.sqliteReplace"),
        "postgres" => L.T("win.backup.restore.psqlNoMap"),
        "elasticsearch" => L.T("win.backup.restore.esReplace"),
        _ => L.T("win.backup.restore.noMap"),
    };

    /// <summary>
    /// 「下载为原始格式」的文字（同网页版 RunDetail 的 downloadLabel）：SQLite 文件快照为 .db，MySQL / SQLite 为 .sql；其他驱动取备份文件名
    /// 去掉加密（.lemienc）与压缩（.zst / .gz）后缀后的扩展名（由备份方式的 MethodInfo 声明，例如 .lemiredis、.archive、.lemies）
    /// </summary>
    public static string DownloadPlainLabel(JObj run)
    {
        if (run.Str("method") == "sqlite_file") return L.T("backup.run.downloadDb");
        if (run.Str("driver") is "" or "mysql" or "sqlite") return L.T("backup.run.downloadSql");
        var plain = Regex.Replace(Regex.Replace(run.Str("file_name"), @"\.lemienc$", ""), @"\.(zst|gz)$", "");
        var m = Regex.Match(plain, @"(\.[A-Za-z0-9]+)$");
        return m.Success ? L.T("backup.run.downloadPlain", "ext", m.Groups[1].Value) : L.T("backup.run.downloadSql");
    }

    /// <summary>驱动的显示名（驱动描述的 name；取不到时用 ID）</summary>
    public static string DriverName(string server, string driver) => AppState.Driver(server, driver)?.Name is { Length: > 0 } n ? n : driver;

    /// <summary>驱动图标（有驱动图标用驱动图标，否则文件 / 服务器）</summary>
    public static string DriverIcon(string server, string driver) =>
        IconSet.Has(driver) ? driver : AppState.Driver(server, driver)?.FileBased == true || driver == "sqlite" ? "file" : "server";
}

/// <summary>
/// 空间备份设置里的校验连接（GET / PUT /workspaces/{ws}/backups/settings，docs/drivers.md §8、spec §23.1）：MySQL 用 verify_connection_id，
/// 其他驱动在 verify_connections（驱动 ID → 连接 ID）。都必须是本空间同类型、非只读的连接，只有空间管理员能改。
/// 服务端每次 PUT 都会改写 MySQL 那一项（只发 verify_connections 会把它清空），而只发 verify_connection_id 时不动其他驱动；
/// 所以改 MySQL 只发 verify_connection_id，改其他驱动时先取最新设置、合并后两项一起发。
/// </summary>
internal sealed class BackupVerifyConns
{
    public string MySql = "";
    public readonly Dictionary<string, string> Others = new(StringComparer.Ordinal);

    /// <summary>某个驱动的校验连接 ID（没设时为空串）</summary>
    public string For(string driver) => driver == "mysql" ? MySql : Others.TryGetValue(driver, out var id) ? id : "";

    public static BackupVerifyConns From(JObj s)
    {
        var v = new BackupVerifyConns { MySql = s.Str("verify_connection_id") };
        foreach (var kv in s.ObjOrEmpty("verify_connections"))
            if (Json.AsString(kv.Value) is { Length: > 0 } id && kv.Key != "mysql") v.Others[kv.Key] = id;
        return v;
    }

    private static string Path(string ws) => $"/workspaces/{ws}/backups/settings";

    public static async Task<BackupVerifyConns> Load(string server, string ws) => From(await Core.Get(server, Path(ws)));

    /// <summary>设置一个驱动的校验连接（空串 = 不设），返回保存后的设置</summary>
    public static async Task<BackupVerifyConns> Save(string server, string ws, string driver, string connId)
    {
        if (driver == "mysql") return From(await Core.Put(server, Path(ws), Json.O("verify_connection_id", connId)));
        var cur = await Load(server, ws);
        if (connId.Length > 0) cur.Others[driver] = connId;
        else cur.Others.Remove(driver);
        var map = new JObj();
        foreach (var kv in cur.Others) map[kv.Key] = kv.Value;
        return From(await Core.Put(server, Path(ws), Json.O("verify_connection_id", cur.MySql, "verify_connections", map)));
    }

    /// <summary>
    /// 选校验连接的下拉项：「未设置」、本空间同类型非只读的连接；已设的连接不在其中（被删除、改成只读或看不到）时标出来，
    /// 免得显示一串 ID
    /// </summary>
    public static List<(string Value, string Label)> Choices(IEnumerable<ConnInfo> conns, string driver, string current)
    {
        var cands = conns.Where(c => c.Driver == driver && !c.ReadOnly).OrderBy(c => c.Name, StringComparer.CurrentCultureIgnoreCase).ToList();
        var items = new List<(string, string)> { ("", L.T("backup.form.verifyConnNone")) };
        if (current.Length > 0 && cands.All(c => c.Id != current)) items.Add((current, L.T("win.backup.verifyMissing")));
        items.AddRange(cands.Select(c => (c.Id, c.Name)));
        return items;
    }
}
