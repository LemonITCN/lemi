using System.Windows;

namespace Lemi;

/// <summary>
/// Redis（网页版 src/drivers/redis，docs/drivers/redis.md §15）：
///   - 表格标签换成键视图（RedisKeyView：键信息 + 按类型编辑，string / hash / list / set / zset / stream / ReJSON）；
///   - 对象树：库节点显示为 db0（带键数时「db0 · 1,204 键」），新建键、按模式删除、清空库用专用对话框；
///   - 监控：大键分析（bigkeys）与慢日志（slow）的专用面板；
///   - 查询语言 redis：「浏览」生成 TYPE &lt;键&gt;（着色、切分、分类、补全都在核心）。
/// 接入：Register 里调 DriverUi.Register("redis", spec) 与 DriverUi.RegisterLanguage("redis", …)（docs/drivers.md §11.1）。
/// </summary>
internal static class RedisUi
{
    public static void Register()
    {
        var spec = new DriverUi.Spec
        {
            Label = RedisModel.DbLabel,
            DataView = ctx => new RedisKeyView(ctx),
        };
        spec.Actions["new_key"] = NewKey;
        spec.Actions["delete_keys"] = ctx =>
        {
            if (new RedisDeleteKeysDialog(ctx).Show()) ctx.Refresh();
        };
        spec.Actions["flush"] = ctx =>
        {
            if (new RedisFlushDialog(ctx).Show()) ctx.Refresh();
        };
        spec.MonitorPanels["bigkeys"] = ctx => new RedisBigKeysPanel(ctx);
        spec.MonitorPanels["slow"] = ctx => new RedisSlowLogPanel(ctx);
        DriverUi.Register("redis", spec);
        // 表格页「在控制台打开」：键视图自己按类型生成查看命令，这里只给类型
        DriverUi.RegisterLanguage("redis", new DriverUi.LanguageSpec { BrowseTemplate = (table, _) => "TYPE " + RedisModel.KeyArg(table) });
    }

    /// <summary>新建键：完成后刷新节点所在的层，并打开新键的键视图</summary>
    private static void NewKey(NodeContext ctx)
    {
        var d = new RedisNewKeyDialog(ctx);
        if (!d.Show() || d.Created is not { } k) return;
        ctx.Refresh();
        DriverHosts.OpenData(ctx.Conn, "", k.Db, k.Key);
    }

    // ================= 自测 =================

    /// <summary>
    /// 离屏自测的页面（负责人在自测里截图）：用写死的样例数据构造，不访问网络——hash、string（JSON）、stream、ReJSON 键视图，
    /// 大键分析与慢日志面板，新建键对话框。
    /// </summary>
    public static IEnumerable<(string Name, double Width, double Height, Func<FrameworkElement> Build)> SelfTestPages()
    {
        yield return ("redis-key-hash", 1100, 620, () => RedisKeyView.Sample(SampleData("user:1001"), Sample(HashPage)));
        yield return ("redis-key-string-json", 1100, 620, () => RedisKeyView.Sample(SampleData("config:app"), Sample(StringJsonPage)));
        yield return ("redis-key-stream", 1100, 620, () => RedisKeyView.Sample(SampleData("events:login"), Sample(StreamPage)));
        yield return ("redis-key-rejson", 1100, 620, () => RedisKeyView.Sample(SampleData("doc:1"), Sample(JsonPage)));
        yield return ("redis-monitor-bigkeys", 1100, 620, () => RedisBigKeysPanel.Sample(SampleMonitor("bigkeys"), Sample(BigKeysResponse), new List<string> { "0", "3" }));
        yield return ("redis-monitor-slowlog", 1100, 620, () => RedisSlowLogPanel.Sample(SampleMonitor("slow"), Sample(SlowResponse)));
        yield return ("redis-dialog-newkey", 600, 480, () =>
        {
            var root = new RedisNewKeyDialog(new NodeContext { Conn = SampleConn(), Node = Sample(FolderNode), CanWrite = true, CanManage = true }).Root;
            Region.Detach(root);
            return root;
        });
    }

    private static JObj Sample(string json) => Json.Parse(json) as JObj ?? new JObj();

    private static ConnInfo SampleConn() => new()
    {
        Server = AppState.Local ?? new ServerInfo { Id = "local" }, Id = "selftest-redis", Name = "redis-sample", Driver = "redis", Access = "manage",
    };

    private static DataViewContext SampleData(string key) => new() { Conn = SampleConn(), Db = "0", Table = key };

    private static MonitorPanelContext SampleMonitor(string section) => new()
    {
        Conn = SampleConn(), CanManage = true,
        Section = Sample(section == "slow"
            ? "{\"id\":\"slow\",\"label\":\"慢日志\",\"label_en\":\"Slow log\",\"kind\":\"table\",\"manage\":true,\"row_key\":\"id\",\"actions\":[{\"id\":\"reset\",\"label\":\"清空慢日志\",\"label_en\":\"Reset slow log\",\"danger\":true}]}"
            : "{\"id\":\"bigkeys\",\"label\":\"大键分析\",\"label_en\":\"Big keys\",\"kind\":\"table\"}"),
    };

    // 样例数据取自真实服务器（Redis Stack 7.4）的 /data/query 与 /monitor 响应

    private const string HashPage = """
        {"result":{"kind":"rows","columns":[{"name":"field","kind":"text","table":"user:1001","db":"0","origin":"field","pk":true},{"name":"value","kind":"text","table":"user:1001","db":"0","origin":"value"}],
         "rows":[["name","alice"],["email","alice@example.com"],["age","31"],["plan","pro"],["city","Shanghai"],["last_login","2026-12-02T09:41:07Z"],["avatar",{"$bin":"/9j/4AAQSkZJRgABAQ==","len":12}]],
         "duration_ms":1,"editable":{"ok":true,"db":"0","table":"user:1001","key":["field"]}},
         "key_info":{"type":"hash","ttl":86323,"encoding":"listpack","memory":168,"length":7}}
        """;

    private const string StringJsonPage = """
        {"result":{"kind":"rows","columns":[{"name":"value","kind":"text","table":"config:app","db":"0","origin":"value"}],
         "rows":[["{\n  \"theme\": \"dark\",\n  \"features\": {\n    \"beta\": true,\n    \"limit\": 20\n  },\n  \"tags\": [\"a\", \"b\"],\n  \"owner\": null\n}"]],
         "duration_ms":0,"editable":{"ok":true,"db":"0","table":"config:app"}},
         "key_info":{"type":"string","ttl":-1,"encoding":"raw","memory":152,"length":118}}
        """;

    private const string StreamPage = """
        {"result":{"kind":"rows","columns":[{"name":"id","kind":"string","table":"events:login","db":"0","origin":"id","pk":true},{"name":"fields","kind":"json","table":"events:login","db":"0","origin":"fields"}],
         "rows":[["1764633600000-0",{"$json":{"uid":"1","ip":"10.0.0.1"}}],["1764633601000-0",{"$json":{"uid":"2","ip":"10.0.0.2"}}],["1764633602000-0",{"$json":{"uid":"3","ip":"10.0.0.3","agent":"ios"}}]],
         "duration_ms":1,"editable":{"ok":true,"db":"0","table":"events:login","key":["id"]}},
         "key_info":{"type":"stream","ttl":-1,"encoding":"stream","memory":8150,"length":3,"extra":{"entries_added":3,"first_id":"1764633600000-0","last_id":"1764633602000-0",
          "groups":[{"name":"workers","consumers":1,"pending":2,"last_delivered_id":"1764633601000-0","entries_read":2,"lag":1,"consumer_list":[{"name":"c1","pending":2,"idle_ms":76591,"inactive_ms":76591}]},
                    {"name":"audit","consumers":0,"pending":0,"last_delivered_id":"1764633602000-0","entries_read":null,"lag":0,"consumer_list":[]}]}}}
        """;

    private const string JsonPage = """
        {"result":{"kind":"rows","columns":[{"name":"json","kind":"json","table":"doc:1","db":"0","origin":"json"}],
         "rows":[[{"$json":{"name":"alice","age":31,"tags":["x","y"],"address":{"city":"Shanghai","zip":"200000"},"active":true,"score":null}}]],
         "duration_ms":0,"editable":{"ok":true,"db":"0","table":"doc:1"}},
         "key_info":{"type":"ReJSON-RL","ttl":-1,"encoding":"raw","memory":561,"length":114,"extra":{"json_type":"object"}}}
        """;

    private const string BigKeysResponse = """
        {"at":1764633700000,"data":{"columns":[],
         "rows":[{"bytes":200752,"db":"0","key":"big:text","length":200000,"ttl":-1,"type":"string"},{"bytes":8150,"db":"0","key":"events:login","length":3,"ttl":-1,"type":"stream"},
                 {"bytes":561,"db":"0","key":"doc:1","length":0,"ttl":-1,"type":"ReJSON-RL"},{"bytes":168,"db":"0","key":"user:1001","length":4,"ttl":86323,"type":"hash"},
                 {"bytes":152,"db":"0","key":"img:dot","length":70,"ttl":-1,"type":"string"},{"bytes":120,"db":"0","key":"board:score","length":4,"ttl":-1,"type":"zset"},
                 {"bytes":104,"db":"0","key":"tags:hot","length":4,"ttl":-1,"type":"set"},{"bytes":104,"db":"0","key":"queue:jobs","length":4,"ttl":3600,"type":"list"}],
         "values":{"by_type":"{\"ReJSON-RL\":{\"count\":1,\"bytes\":561},\"hash\":{\"count\":1,\"bytes\":168},\"list\":{\"count\":1,\"bytes\":104},\"set\":{\"count\":1,\"bytes\":104},\"stream\":{\"count\":1,\"bytes\":8150},\"string\":{\"count\":35,\"bytes\":203128},\"zset\":{\"count\":1,\"bytes\":120}}",
          "db":"0","error":"","finished_at":"1764633650187","scanned":"41","started_at":"1764633650185","state":"done","total":"41"}},"generic":true}
        """;

    private const string SlowResponse = """
        {"at":1764633700000,"data":{"rows":[
          {"id":"331","time":1764633690,"duration":12.84,"command":"KEYS session:*","client":"10.0.3.17:52114","client_name":"api-worker"},
          {"id":"330","time":1764633672,"duration":4.3,"command":"HGETALL user:1001","client":"10.0.3.17:52114","client_name":"api-worker"},
          {"id":"329","time":1764633610,"duration":2.105,"command":"ZRANGE board:score 0 -1 WITHSCORES","client":"172.17.0.1:60792","client_name":"lemi"},
          {"id":"328","time":1764633555,"duration":1.02,"command":"SCAN 0 MATCH k:* COUNT 1000","client":"172.17.0.1:60792","client_name":"lemi"},
          {"id":"327","time":1764633401,"duration":0.98,"command":"XRANGE events:login - + COUNT 100","client":"10.0.3.21:40870","client_name":""}]},"generic":true}
        """;

    private const string FolderNode = """
        {"key":"0/user:","path":["0","user:"],"kind":"folder","name":"user","icon":"folder","expandable":true,"count":37,"actions":["refresh","new_key","delete_keys","copy_name"],
         "ref":{"db":"0","table":"user:*","type":"folder"}}
        """;
}
