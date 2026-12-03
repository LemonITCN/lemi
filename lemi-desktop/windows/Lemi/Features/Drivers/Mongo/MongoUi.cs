using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// MongoDB（驱动 mongodb，查询语言 mongo；网页版 src/drivers/mongodb 的 index.ts 与 ui.ts，docs/drivers/mongodb.md §7.3）：
///   - 结构页（MongoStructureView）：字段类型分布、索引、校验规则与级别动作、集合选项，改完预览命令再执行；
///   - 表格与控制台结果的行菜单：编辑（只读时查看）整篇文档、复制为新文档（MongoDocEditor）；
///   - 集合节点的菜单：用 JSON 新增文档；
///   - 接管新建库、新建集合（MongoCreateDialog）；通用管理动作对话框的参数（新建索引的键按 JSON 原文传，复合索引的键顺序有意义）；
///   - 语言 mongo：文档结果默认 JSON 视图，「浏览」生成 db.&lt;集合&gt;.find(&lt;条件&gt;)。
/// </summary>
internal static class MongoUi
{
    public const string DriverId = "mongodb";

    public static void Register()
    {
        var spec = new DriverUi.Spec
        {
            Structure = ctx => new MongoStructureView(ctx),
            Menu = NodeMenu,
            RowMenu = RowMenu,
            ActionFields = ActionFields,
        };
        spec.Actions["create_database"] = ctx => MongoCreateDialog.Open(ctx, "create_database");
        spec.Actions["new_collection"] = ctx => MongoCreateDialog.Open(ctx, "new_collection");
        DriverUi.Register(DriverId, spec);
        DriverUi.RegisterLanguage("mongo", new() { DocView = "json", BrowseTemplate = BrowseTemplate, Danger = MongoDanger.Reason });
    }

    // ================= 语言 =================

    /// <summary>库方法名（这些名字的集合不能写成 db.&lt;名字&gt;，同网页版 lang.ts 的 DB_METHODS）</summary>
    private static readonly HashSet<string> DbMethods = new(StringComparer.Ordinal)
    {
        "getCollection", "getSiblingDB", "getCollectionNames", "getCollectionInfos", "stats", "getName", "version", "serverStatus", "hostInfo", "serverBuildInfo",
        "serverCmdLineOpts", "hello", "currentOp", "getProfilingStatus", "getLogComponents", "aggregate", "getUsers", "getUser", "getRoles", "getRole",
        "createCollection", "createView", "dropDatabase", "createUser", "updateUser", "changeUserPassword", "grantRolesToUser", "revokeRolesFromUser", "dropUser",
        "createRole", "updateRole", "grantPrivilegesToRole", "revokePrivilegesFromRole", "grantRolesToRole", "revokeRolesFromRole", "dropRole", "killOp",
        "setProfilingLevel", "fsyncLock", "fsyncUnlock", "runCommand", "adminCommand",
    };

    private static readonly Regex Ident = new("^[A-Za-z_$][A-Za-z0-9_$]*$", RegexOptions.CultureInvariant);

    /// <summary>集合在 shell 里的写法：合法标识符且不与库方法重名时用 db.&lt;集合&gt;，否则 db.getCollection("…")（同网页版 collRef）</summary>
    public static string CollRef(string name) => Ident.IsMatch(name) && !DbMethods.Contains(name) ? "db." + name : "db.getCollection(" + MongoJson.Quote(name) + ")";

    /// <summary>表格页「在控制台打开」的查询（filter 为表格页的过滤器原文）</summary>
    public static string BrowseTemplate(string table, string filter) => CollRef(table) + ".find(" + (filter.Trim().Length > 0 ? filter.Trim() : "{}") + ")";

    // ================= 菜单 =================

    /// <summary>
    /// 表格与控制台结果的行菜单：来自某个集合、有 _id 的行可以编辑（只读时查看）整篇文档、复制为新文档；
    /// 不对应集合的结果（聚合等）只能查看结果里的整篇文档（RowContext.FullDocument）。改完重新加载结果。
    /// </summary>
    public static IEnumerable<MenuSpec?> RowMenu(RowContext ctx)
    {
        var hasId = ctx.Row.TryGetValue("_id", out var id) && !(id is JObj o && o.Has("$none"));
        var key = hasId ? Json.O("_id", id) : null;
        void Open(MongoDocEditor.Mode mode)
        {
            if (MongoDocEditor.Open(ctx.Conn, ctx.Db, ctx.Table, ctx.Catalog, mode, key, ctx.FullDocument)) ctx.Reload();
        }
        if (ctx.Table.Length == 0 || !hasId) return new MenuSpec?[] { new(L.T("mongodb.doc.view"), () => Open(MongoDocEditor.Mode.View), "code") };
        if (!ctx.Editable) return new MenuSpec?[] { new(L.T("mongodb.doc.view"), () => Open(MongoDocEditor.Mode.View), "code") };
        return new MenuSpec?[]
        {
            new(L.T("mongodb.doc.edit"), () => Open(MongoDocEditor.Mode.Edit), "code"),
            new(L.T("mongodb.doc.copy"), () => Open(MongoDocEditor.Mode.Copy), "duplicate"),
        };
    }

    /// <summary>集合节点的菜单：用 JSON 新增文档（可写连接上的非系统集合）</summary>
    public static IEnumerable<MenuSpec?> NodeMenu(NodeContext ctx)
    {
        var n = ctx.Node;
        if (!ctx.CanWrite || n.Str("kind") != "collection" || n.Bool("system") || ctx.Table.Length == 0) return Array.Empty<MenuSpec?>();
        return new MenuSpec?[]
        {
            new(L.T("mongodb.doc.insert"), () =>
            {
                if (MongoDocEditor.Open(ctx.Conn, ctx.Db, ctx.Table, ctx.Catalog, MongoDocEditor.Mode.Insert)) ctx.Refresh();
            }, "new-page"),
        };
    }

    /// <summary>通用管理动作对话框的参数（与服务端 PlanAction 的约定一致，同网页版 mongoActionFields）；其余动作用通用字段</summary>
    public static List<ActionField>? ActionFields(string action, JObj node) => action switch
    {
        "create_database" => new()
        {
            new() { Key = "name", Required = true },
            new() { Key = "collection", Required = true, Label = "mongodb.act.collection" },
        },
        "new_collection" => new()
        {
            new() { Key = "name", Required = true },
            new() { Key = "options", Type = "json", Raw = true, Label = "mongodb.act.options", Placeholder = "{\"capped\": true, \"size\": 1048576}" },
        },
        "new_index" => new()
        {
            new() { Key = "body", Type = "json", Raw = true, Required = true, Label = "mongodb.act.indexKeys", Placeholder = "{\"age\": 1}" },
            new() { Key = "name", Label = "mongodb.act.indexName" },
        },
        _ => null,
    };

    // ================= 小部件 =================

    /// <summary>代码框的外框（圆角细边，内缩 2 像素免得方角露出圆角外）</summary>
    public static Border Framed(UIElement child, string border = TK.BorderStrong) => K.Box(child, TK.Bg, 6, border, new Thickness(2));

    // ================= 自测 =================

    /// <summary>离屏自测的页面：用写死的样例数据构造视图（不访问网络），负责人的自测按名字截图</summary>
    public static IEnumerable<(string Name, double Width, double Height, Func<FrameworkElement> Build)> SelfTestPages()
    {
        yield return ("mongo-structure-indexes", 1180, 560, () => SampleStructure("indexes"));
        yield return ("mongo-structure-validator", 1180, 560, () => SampleStructure("validator"));
        yield return ("mongo-structure-options", 1180, 560, () => SampleStructure("settings", SampleCapped));
        yield return ("mongo-structure-fields", 1180, 560, () => SampleStructure("fields"));
        yield return ("mongo-structure-readonly", 1180, 560, () => SampleStructure("indexes", write: false));
        yield return ("mongo-doc-editor", 780, 620, () => DialogContent(new MongoDocEditor(SampleConn(true), "shop", "orders", "", MongoDocEditor.Mode.Edit,
            Json.O("_id", Json.O("$ext", "ObjectId", "v", "65a1b2c3d4e5f60718293a4b")), null, (JObj)Json.Parse(SampleDoc)!)));
        yield return ("mongo-new-collection", 600, 470, () => DialogContent(new MongoCreateDialog(SampleNode(), "new_collection",
            (Json.O("name", "logs", "options", "{\"capped\": true, \"size\": 1048576}"),
             Json.O("statements", new JArr { "db.getSiblingDB(\"shop\").createCollection(\"logs\", {\"capped\":true,\"size\":1048576})" }, "warnings", new JArr(), "atomic", false)))));
        yield return ("mongo-new-database", 600, 330, () => DialogContent(new MongoCreateDialog(SampleNode(), "create_database",
            (Json.O("name", "reporting", "collection", "events"),
             Json.O("statements", new JArr { "db.getSiblingDB(\"reporting\").createCollection(\"events\")" }, "warnings", new JArr(), "atomic", false)))));
    }

    private static FrameworkElement DialogContent(Dialog d)
    {
        var content = (FrameworkElement)d.Content;
        d.Content = null;
        return content;
    }

    private static ConnInfo SampleConn(bool write) => new()
    {
        Server = new ServerInfo { Id = "local", Kind = "local" }, Id = "selftest-mongo", Name = "mongo-dev", Driver = DriverId, Access = write ? "manage" : "read",
    };

    private static NodeContext SampleNode() => new()
    {
        Conn = SampleConn(true), Node = Json.O("kind", "database", "name", "shop", "ref", Json.O("db", "shop", "type", "database")), CanWrite = true, CanManage = true,
    };

    private static FrameworkElement SampleStructure(string section, string? sample = null, bool write = true)
    {
        var info = (JObj)Json.Parse(sample ?? SampleOrders)!;
        var ctx = new StructureContext { Conn = SampleConn(write), Db = "shop", Table = info.Str("name"), Section = section };
        return new MongoStructureView(ctx, info);
    }

    private const string SampleOrders = """
        {"kind": "collection", "name": "orders", "db": "shop", "sampled": 1000, "key": ["_id"],
         "fields": [
          {"name": "_id", "types": {"objectId": 1}, "count": 1000, "sample": {"$ext": "ObjectId", "v": "65a1b2c3d4e5f60718293a4b"}},
          {"name": "user", "types": {"string": 1}, "count": 1000, "sample": "u-10293"},
          {"name": "status", "types": {"string": 0.97, "null": 0.03}, "count": 1000, "sample": "paid"},
          {"name": "total", "types": {"decimal": 0.82, "double": 0.18}, "count": 1000, "sample": {"$ext": "Decimal128", "v": "128.50"}},
          {"name": "items", "types": {"array": 1}, "count": 1000, "sample": {"$json": [{"sku": "A-1", "qty": 2}]}},
          {"name": "items.sku", "types": {"string": 1}, "count": 1000, "sample": "A-1"},
          {"name": "items.qty", "types": {"int": 1}, "count": 1000, "sample": {"$ext": "Int32", "v": "2"}},
          {"name": "address", "types": {"object": 0.64}, "count": 640, "sample": {"$json": {"city": "上海", "zip": "200000"}}},
          {"name": "address.city", "types": {"string": 0.64}, "count": 640, "sample": "上海"},
          {"name": "created", "types": {"date": 1}, "count": 1000, "sample": {"$ext": "Date", "v": "2026-11-30T08:12:45.120Z"}},
          {"name": "views", "types": {"long": 1}, "count": 1000, "sample": {"$ext": "Int64", "v": "9007199254740993"}}
         ],
         "indexes": [
          {"name": "_id_", "keys": {"_id": 1}, "unique": false, "sparse": false, "ttl": null, "partial": null},
          {"name": "user_1_created_-1", "keys": {"user": 1, "created": -1}, "unique": false, "sparse": false, "ttl": null, "partial": null},
          {"name": "created_ttl", "keys": {"created": 1}, "unique": false, "sparse": false, "ttl": 7776000, "partial": null},
          {"name": "status_paid", "keys": {"status": 1}, "unique": false, "sparse": false, "ttl": null, "partial": {"status": {"$eq": "paid"}}, "options": {"hidden": true}},
          {"name": "user_zh", "keys": {"user": 1}, "unique": true, "sparse": true, "ttl": null, "partial": null, "options": {"collation": {"locale": "zh", "strength": 2}}}
         ],
         "validator": {"$jsonSchema": {"bsonType": "object", "required": ["user", "status", "total"],
           "properties": {"user": {"bsonType": "string"}, "status": {"enum": ["new", "paid", "shipped", "done"]}, "total": {"bsonType": ["decimal", "double"], "minimum": 0}}}},
         "settings": {"validationLevel": "moderate", "validationAction": "warn"},
         "stats": {"count": 1284033, "size": 512348160, "storage_size": 188743680, "index_size": 61865984},
         "extra": {"type": "collection", "read_only": false}}
        """;

    private const string SampleCapped = """
        {"kind": "collection", "name": "audit_log", "db": "shop", "sampled": 0, "key": ["_id"], "fields": [],
         "indexes": [{"name": "_id_", "keys": {"_id": 1}, "unique": false, "sparse": false, "ttl": null, "partial": null}],
         "settings": {"capped": true, "size": 104857600, "max": 500000, "collation": {"locale": "zh", "strength": 2}, "changeStreamPreAndPostImages": {"enabled": true}},
         "stats": {"count": 0, "size": 0, "storage_size": 4096, "index_size": 4096}}
        """;

    private const string SampleDoc = """
        {"_id": {"$oid": "65a1b2c3d4e5f60718293a4b"}, "user": "u-10293", "status": "paid", "total": {"$numberDecimal": "128.50"},
         "items": [{"sku": "A-1", "qty": 2, "price": 19.9}, {"sku": "B-7", "qty": 1, "price": {"$numberDouble": "89.0"}}],
         "address": {"city": "上海", "zip": "200000", "tags": ["home", "default"]},
         "created": {"$date": "2026-11-30T08:12:45.120Z"}, "views": {"$numberLong": "9007199254740993"}, "flags": null, "vip": true}
        """;
}
