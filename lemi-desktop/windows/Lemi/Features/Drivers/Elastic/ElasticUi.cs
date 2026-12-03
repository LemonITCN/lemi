using System.Windows;

namespace Lemi;

/// <summary>
/// Elasticsearch（网页版 src/drivers/elasticsearch）：索引结构页（映射、设置、别名、模板）、新建索引 / 模板、整篇 _source 编辑。
/// 接入：Register 里调 DriverUi.Register("elasticsearch", spec) 与 DriverUi.RegisterLanguage(…)（docs/drivers.md §11.1）。
/// 控制台语言 es 的着色、切分、当前请求、格式化、分类、补全都在核心（lang.*），这里只登记界面约定。
/// </summary>
internal static class ElasticUi
{
    public static void Register()
    {
        var spec = new DriverUi.Spec
        {
            Structure = ctx => new EsStructureView(ctx),
            Menu = EsUi.NodeMenu,
            RowMenu = EsUi.RowMenu,
            ActionFields = EsUi.ActionFields,
        };
        // 索引文件夹的「新建索引」用自己的对话框（名称、分片、映射、别名、设置），不用通用的参数表单
        spec.Actions["new_index"] = EsUi.NewIndex;
        DriverUi.Register(EsUi.DriverId, spec);
        // 结果区默认表格（网页版 es 没有设 docView）；执行前确认同网页版 dangerOf
        DriverUi.RegisterLanguage("es", new DriverUi.LanguageSpec { BrowseTemplate = EsDevTools.BrowseRequest, Danger = EsDevTools.Danger });
    }

    // ================= 离屏自测 =================

    /// <summary>
    /// 离屏自测的页面：用写死的样例数据（映射、设置、别名、模板、一篇 _source）构造结构页与文档编辑器，不访问网络
    /// （着色仍调核心 lang.tokens）。对话框的页面是对话框内容（标题栏、内容、底部按钮），窗口本身不显示。
    /// </summary>
    public static IEnumerable<(string Name, double Width, double Height, Func<FrameworkElement> Build)> SelfTestPages()
    {
        yield return ("es-structure-overview", 1100, 600, () => Structure("books", "overview", IndexInfo()));
        yield return ("es-structure-mapping", 1100, 640, () => Structure("books", "mapping", IndexInfo()));
        yield return ("es-structure-add-fields", 1100, 640, () =>
        {
            var v = Structure("books", "mapping", IndexInfo());
            v.SelfTestAddFields(("isbn13", "keyword", ""), ("author.birth", "date", "{\"format\": \"yyyy-MM-dd\"}"));
            return v;
        });
        yield return ("es-structure-settings", 1100, 640, () =>
        {
            var v = Structure("books", "settings", IndexInfo());
            v.SelfTestEditSetting("index.number_of_replicas", "2");
            v.SelfTestEditSetting("index.max_result_window", "50000");
            return v;
        });
        yield return ("es-structure-aliases", 1100, 480, () => Structure("books", "aliases", IndexInfo()));
        yield return ("es-structure-alias", 1100, 520, () => Structure("books-read", "overview", Sample(SampleAlias)));
        yield return ("es-structure-datastream", 1100, 520, () => Structure("logs-app", "overview", Sample(SampleDataStream)));
        yield return ("es-structure-template", 1100, 640, () => Structure("_index_template/logs", "", Sample(SampleTemplate)));
        yield return ("es-doc-editor", 760, 620, () =>
            new EsDocEditor(SampleConn(), "_", "books", "", Json.O("_id", "b-1001", "_index", "books"), true, null, Sample(SampleSource)).DetachForPreview());
        yield return ("es-doc-viewer", 760, 620, () =>
            new EsDocEditor(SampleConn(), "_", "logs-*", "", Json.O("_id", "Qm9vay0x", "_index", "logs-2026.12", "_routing", "u-17"), false, null, Sample(SampleSource)).DetachForPreview());
        yield return ("es-create-index", 640, 700, () => new EsCreateIndexDialog(SampleConn(), new[] { "books", "books-archive-2025", "logs-2026.12" }).DetachForPreview());
    }

    private static EsStructureView Structure(string table, string section, JObj info) =>
        new(new StructureContext { Conn = SampleConn(), Db = "_", Table = table, Section = section, Tab = null! }, info);

    private static JObj Sample(string json) => Json.Parse(json) as JObj ?? new JObj();

    private static ConnInfo SampleConn() => new()
    {
        Server = AppState.Local ?? new ServerInfo { Id = "local", Kind = "local" },
        WorkspaceId = "selftest", Id = "selftest-es", Name = "es-demo", Driver = EsUi.DriverId, Access = "manage",
    };

    private const string SampleMapping = """
        {"dynamic": "strict", "_source": {"enabled": true}, "properties": {
          "title": {"type": "text", "analyzer": "standard", "fields": {"keyword": {"type": "keyword", "ignore_above": 256}}},
          "isbn": {"type": "keyword"},
          "price": {"type": "scaled_float", "scaling_factor": 100},
          "published": {"type": "date", "format": "yyyy-MM-dd"},
          "tags": {"type": "keyword"},
          "stock": {"type": "integer"},
          "author": {"properties": {"name": {"type": "text"}, "country": {"type": "keyword"}}},
          "reviews": {"type": "nested", "properties": {"user": {"type": "keyword"}, "rating": {"type": "byte"}, "body": {"type": "text", "index_options": "offsets"}}}
        }}
        """;

    private const string SampleIndex = """
        {"kind": "index", "name": "books", "db": "_", "key": ["_id"],
         "mapping": MAPPING,
         "settings": {"index": {"number_of_shards": "3", "number_of_replicas": "1", "refresh_interval": "1s", "max_result_window": "20000",
           "uuid": "Jx3pQm1nS9e2bF0dLk7aWg", "creation_date": "1764720000000", "provided_name": "books", "version": {"created": "8521000"},
           "routing": {"allocation": {"include": {"_tier_preference": "data_content"}}}, "analysis": {"analyzer": {"default": {"type": "standard", "stopwords": ["_english_"]}}}}},
         "aliases": ["books-read", "books-write"],
         "stats": {"count": 128934, "size": 87654321, "storage_size": 43827160},
         "extra": {"health": "green", "status": "open", "uuid": "Jx3pQm1nS9e2bF0dLk7aWg", "primaries": "3", "replicas": "1", "creation_date": "1764720000000", "docs_deleted": 214,
           "dynamic_settings": ["index.number_of_replicas", "index.auto_expand_replicas", "index.refresh_interval", "index.max_result_window", "index.routing.allocation.*",
             "index.blocks.*", "index.default_pipeline", "index.search.slowlog.*", "index.mapping.total_fields.limit", "index.translog.durability"],
           "alias_defs": {"books-read": {"filter": {"term": {"status": "published"}}}, "books-write": {"is_write_index": true}}}}
        """;

    private const string SampleAlias = """
        {"kind": "alias", "name": "books-read", "db": "_", "key": ["_id"],
         "mapping": {"properties": {"title": {"type": "text"}, "isbn": {"type": "keyword"}, "price": {"type": "scaled_float", "scaling_factor": 100}}},
         "stats": {"count": 131022, "size": 90112233, "storage_size": 45056100},
         "extra": {"indices": [{"index": "books", "is_write_index": true, "filter": {"term": {"status": "published"}}},
           {"index": "books-archive-2025", "is_write_index": false, "index_routing": "r1", "search_routing": "r1"}]}}
        """;

    private const string SampleDataStream = """
        {"kind": "datastream", "name": "logs-app", "db": "_", "key": ["_id"],
         "mapping": {"properties": {"@timestamp": {"type": "date"}, "message": {"type": "match_only_text"}, "level": {"type": "keyword"}}},
         "stats": {"count": 5120344, "size": 2147483648, "storage_size": 1073741824},
         "extra": {"template": "logs", "timestamp_field": "@timestamp", "generation": 4, "status": "green",
           "backing_indices": [".ds-logs-app-2026.11.01-000001", ".ds-logs-app-2026.11.08-000002", ".ds-logs-app-2026.11.15-000003", ".ds-logs-app-2026.11.22-000004"]}}
        """;

    private const string SampleTemplate = """
        {"kind": "template", "name": "_index_template/logs", "db": "_", "aliases": ["logs"],
         "mapping": {"properties": {"@timestamp": {"type": "date"}, "message": {"type": "match_only_text"}, "level": {"type": "keyword"}}},
         "settings": {"index.number_of_shards": 1, "index.refresh_interval": "5s"},
         "extra": {"template_kind": "index_template", "name": "logs", "template": {"index_patterns": ["logs-*"], "priority": 200, "composed_of": ["logs-mappings"],
           "data_stream": {}, "template": {"settings": {"index.number_of_shards": 1, "index.refresh_interval": "5s"},
           "mappings": {"properties": {"@timestamp": {"type": "date"}, "message": {"type": "match_only_text"}, "level": {"type": "keyword"}}}, "aliases": {"logs": {}}}}}}
        """;

    private const string SampleSource = """
        {"title": "深入理解 Elasticsearch", "isbn": "978-7-111-62000-1", "price": 89.5, "published": "2025-06-01", "tags": ["search", "database"], "stock": 42,
         "author": {"name": "张三", "country": "CN"}, "reviews": [{"user": "li", "rating": 5, "body": "讲得很清楚"}]}
        """;

    /// <summary>样例索引（映射单独写在 SampleMapping 里）</summary>
    private static JObj IndexInfo() => Sample(SampleIndex.Replace("MAPPING", SampleMapping));
}

/// <summary>ES 界面的公共入口：对象树节点的驱动菜单与动作、结果行菜单、动作参数</summary>
internal static class EsUi
{
    public const string DriverId = "elasticsearch";

    /// <summary>自测：不显示窗口，把对话框内容（标题栏、内容、底部按钮）取下来；没显示过的窗口随即关掉（不留在应用的窗口清单里）</summary>
    public static FrameworkElement DetachRoot(Dialog d)
    {
        if (d.Content is System.Windows.Controls.Border b) b.Child = null;
        try { d.Close(); }
        catch (InvalidOperationException) { }
        return d.Root;
    }

    // ---------- 动作参数（同网页版 ui.ts 的 reindexFields / aliasFields / forcemergeFields） ----------

    public static List<EsField> ReindexFields() => new()
    {
        new EsField { Key = "dest", Label = L.T("es.field.dest"), Required = true },
        new EsField { Key = "query", Label = L.T("es.field.query"), Type = "json", Placeholder = "{\"match_all\": {}}" },
        new EsField
        {
            Key = "op_type", Label = L.T("es.field.op_type"), Type = "select", Value = "index",
            Options = { ("index", L.T("es.field.opIndex")), ("create", L.T("es.field.opCreate")) },
        },
    };

    public static List<EsField> AliasFields() => new()
    {
        new EsField { Key = "name", Label = L.T("es.field.name"), Required = true },
        new EsField { Key = "body", Label = L.T("es.field.body"), Type = "json", Placeholder = "{\"filter\": {\"term\": {\"status\": \"active\"}}, \"is_write_index\": false}" },
    };

    public static List<EsField> ForcemergeFields() => new()
    {
        new EsField { Key = "max_num_segments", Label = L.T("es.field.max_num_segments"), Type = "number", Placeholder = "1" },
    };

    /// <summary>
    /// 通用管理动作对话框（DriverHosts.RunAction）用的参数字段：es_* 动作与 new_index（参数约定见 docs/drivers/elasticsearch.md §8.2）。
    /// 对象树与结构页上的这些动作走自己的表单（EsActionForm，带选项名与 JSON 编辑器）；这里保证别处经通用入口调用时字段也对。
    /// </summary>
    public static List<ActionField>? ActionFields(string action, JObj node) => action switch
    {
        "new_index" => new()
        {
            new ActionField { Key = "name", Required = true },
            new ActionField { Key = "body", Type = "json", Placeholder = "{\"settings\": {\"index.number_of_shards\": 1}, \"mappings\": {\"properties\": {}}, \"aliases\": {}}" },
        },
        "es_reindex" => new()
        {
            new ActionField { Key = "dest", Required = true, Label = "es.field.dest" },
            new ActionField { Key = "query", Type = "json", Label = "es.field.query", Placeholder = "{\"match_all\": {}}" },
            new ActionField { Key = "op_type", Type = "select", Label = "es.field.op_type", Options = new() { "index", "create" }, Value = "index" },
        },
        "es_add_alias" => new()
        {
            new ActionField { Key = "name", Required = true, Label = "es.field.name" },
            new ActionField { Key = "body", Type = "json", Label = "es.field.body", Placeholder = "{\"filter\": {\"term\": {\"status\": \"active\"}}}" },
        },
        "es_remove_alias" => new() { new ActionField { Key = "name", Required = true, Label = "es.field.name" } },
        "es_forcemerge" => new() { new ActionField { Key = "max_num_segments", Type = "number", Label = "es.field.max_num_segments", Placeholder = "1" } },
        "es_open" or "es_close" or "es_refresh" or "es_flush" or "es_clear_cache" or "es_rollover" => new(),
        _ => null,
    };

    /// <summary>
    /// 对象（索引、别名、数据流）上的驱动动作：有参数时先填表单，再预览执行（POST /actions）。
    /// 返回执行响应（取消为 null；是否成功用 EsPlan.Succeeded / Touched 判断）。
    /// </summary>
    public static JObj? RunEsAction(ConnInfo conn, string db, string table, string display, string action, List<EsField>? fields = null)
    {
        var title = L.T("es.act." + action, "name", display.Length > 0 ? display : table);
        var p = new JObj();
        if (fields is { Count: > 0 })
        {
            if (EsActionForm.Open(title, fields) is not { } filled) return null;
            p = filled;
        }
        // 关闭索引后不能读写：执行按钮按危险操作显示
        return EsPlan.Open(conn, title, "/actions", Json.O("action", action, "db", db.Length > 0 ? db : "_", "table", table, "params", p), action == "es_close");
    }

    // ---------- 对象树 ----------

    /// <summary>
    /// 节点的驱动菜单（同网页版 nodeMenu）：模板文件夹「新建索引模板」；索引的打开 / 关闭（按 badge 是否 closed）、刷新、落盘、
    /// 强制合并、清缓存、重建到另一个索引、添加别名；数据流与有写索引的别名（badge 非空）「滚动」。只给有写权限的人。
    /// </summary>
    public static IEnumerable<MenuSpec?> NodeMenu(NodeContext ctx)
    {
        if (!ctx.CanWrite) return Array.Empty<MenuSpec?>();
        var n = ctx.Node;
        var kind = n.Str("kind");
        var badge = n.Str("badge");
        var db = ctx.Db.Length > 0 ? ctx.Db : "_";
        var table = ctx.Table.Length > 0 ? ctx.Table : n.Str("name");
        var display = n.Str("name");
        Action Act(string action, List<EsField>? fields = null) => () =>
        {
            if (EsPlan.Touched(RunEsAction(ctx.Conn, db, table, display, action, fields))) ctx.Refresh();
        };
        if (kind == "folder" && n.Str("group") == "templates")
            return new MenuSpec?[] { new(L.T("es.menu.newTemplate"), () => { if (EsTemplateDialog.Open(ctx.Conn)) ctx.Refresh(); }, "plus") };
        if (kind == "index")
        {
            var closed = badge == "closed";
            return new MenuSpec?[]
            {
                closed ? new MenuSpec(L.T("es.menu.open"), Act("es_open"), "unlock") : new MenuSpec(L.T("es.menu.close"), Act("es_close"), "lock"),
                new(L.T("es.menu.refresh"), Act("es_refresh"), "refresh", Enabled: !closed),
                new(L.T("es.menu.flush"), Act("es_flush"), "save", Enabled: !closed),
                new(L.T("es.menu.forcemerge"), Act("es_forcemerge", ForcemergeFields()), "collapse", Enabled: !closed),
                new(L.T("es.menu.clearCache"), Act("es_clear_cache"), "filter-x", Enabled: !closed),
                new(L.T("es.menu.reindex"), Act("es_reindex", ReindexFields()), "duplicate", Enabled: !closed),
                new(L.T("es.menu.addAlias"), Act("es_add_alias", AliasFields()), "link"),
            };
        }
        // 数据流，以及有写索引的别名（badge「写」）可以滚动
        if (kind == "datastream" || kind == "alias" && badge.Length > 0)
            return new MenuSpec?[] { new(L.T("es.menu.rollover"), Act("es_rollover"), "redo") };
        return Array.Empty<MenuSpec?>();
    }

    /// <summary>接管 new_index：模板文件夹上是新建模板，其余是新建索引；成功后刷新节点</summary>
    public static void NewIndex(NodeContext ctx)
    {
        var n = ctx.Node;
        var ok = n.Str("kind") == "folder" && n.Str("group") == "templates" ? EsTemplateDialog.Open(ctx.Conn) : EsCreateIndexDialog.Open(ctx.Conn);
        if (ok) ctx.Refresh();
    }

    // ---------- 结果行 ----------

    /// <summary>行的键：_id、_index、_routing（单元格是文本时才带上）；没有 _id 时为 null</summary>
    public static JObj? RowKey(IReadOnlyDictionary<string, object?> row, IReadOnlyList<string> keyCols)
    {
        var key = new JObj();
        foreach (var k in keyCols.Count > 0 ? keyCols : new[] { "_id", "_index" })
            if (row.TryGetValue(k, out var v) && v is string s) key[k] = s;
        return key.Str("_id").Length > 0 ? key : null;
    }

    /// <summary>表格与控制台结果的行菜单：编辑（或查看）整篇文档；保存后重新加载结果</summary>
    public static IEnumerable<MenuSpec?> RowMenu(RowContext ctx)
    {
        if (ctx.Table.Length == 0 || !ctx.Row.ContainsKey("_id")) return Array.Empty<MenuSpec?>();
        if (RowKey(ctx.Row, ctx.KeyCols) is not { } key) return Array.Empty<MenuSpec?>();
        return new MenuSpec?[]
        {
            new(L.T(ctx.Editable ? "es.menu.editDoc" : "es.menu.viewDoc"), () =>
            {
                var ed = new EsDocEditor(ctx.Conn, ctx.Db, ctx.Table, ctx.Catalog, key, ctx.Editable, ctx.FullDocument);
                if (ed.Show()) ctx.Reload();
            }, "code"),
        };
    }
}
