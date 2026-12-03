using System.Windows;

namespace Lemi;

/// <summary>
/// 驱动专属界面的登记（同网页版 lemi-console/src/drivers/registry.ts 的 registerDriverUI / registerLanguage 里与界面有关的部分，
/// docs/drivers.md §11.1）。每个驱动在 Features/Drivers/&lt;驱动&gt;/ 里实现并在自己的 Register 里登记；主界面按连接的驱动取用，
/// 没有登记的走通用实现。
/// </summary>
internal static class DriverUi
{
    /// <summary>驱动专属界面（字段含义同网页版 DriverUI）</summary>
    internal sealed class Spec
    {
        /// <summary>结构标签的内容（非关系库的索引 / 校验规则 / 映射页），替换通用的只读结构页</summary>
        public Func<StructureContext, FrameworkElement>? Structure { get; set; }
        /// <summary>对象树节点右键菜单的追加项（插在危险操作之前）</summary>
        public Func<NodeContext, IEnumerable<MenuSpec?>>? Menu { get; set; }
        /// <summary>接管 /nav 动作词表里的动作（例如 Redis 的 new_key 用自己的对话框代替通用的参数表单）</summary>
        public readonly Dictionary<string, Action<NodeContext>> Actions = new(StringComparer.Ordinal);
        /// <summary>表格与控制台结果行右键菜单的追加项（例如「编辑整篇文档」「复制为新文档」）</summary>
        public Func<RowContext, IEnumerable<MenuSpec?>>? RowMenu { get; set; }
        /// <summary>通用管理动作对话框（POST /actions）的参数字段；返回 null 用通用字段（ActionField.Generic）</summary>
        public Func<string, JObj, List<ActionField>?>? ActionFields { get; set; }
        /// <summary>对象树节点的显示名（返回 null 或空时显示 name），例如 Redis 的库节点 0 显示为 db0；控制台库下拉、备份选库也按它显示</summary>
        public Func<JObj, string?>? Label { get; set; }
        /// <summary>表格标签整个换成驱动的视图（例如 Redis 的键视图）</summary>
        public Func<DataViewContext, FrameworkElement>? DataView { get; set; }
        /// <summary>通用监控页里按分区 ID 换成驱动的面板（例如 Redis 的大键分析、慢日志）</summary>
        public readonly Dictionary<string, Func<MonitorPanelContext, FrameworkElement>> MonitorPanels = new(StringComparer.Ordinal);
    }

    /// <summary>查询语言的界面约定（网页版 LanguageSpec 里客户端用得到的部分；着色、切分、分类、格式化都在核心）</summary>
    internal sealed class LanguageSpec
    {
        /// <summary>model=document 的结果区默认视图：table / json / tree（同网页版：mongo 为 json，其余为 table）</summary>
        public string DocView { get; set; } = "table";
        /// <summary>「在控制台打开 / 浏览」生成的查询（table 为对象名，filter 为表格页的条件框内容，可空）</summary>
        public Func<string, string, string>? BrowseTemplate { get; set; }
        /// <summary>
        /// 执行前要用户确认的语句（网页版 LanguageSpec.danger）：返回确认的原因，不需要时为空串。控制台在任何环境都确认，
        /// 与核心 lang.classify 的 dangerous 合在一起（两边的清单不完全一致时宁可多问一次）；SQL 系语言不用它
        /// </summary>
        public Func<string, string>? Danger { get; set; }
    }

    private static readonly Dictionary<string, Spec> Specs = new(StringComparer.Ordinal);
    private static readonly Dictionary<string, LanguageSpec> Languages = new(StringComparer.Ordinal);

    public static void Register(string driverId, Spec spec) => Specs[driverId] = spec;
    public static Spec? For(string driverId) => Specs.TryGetValue(driverId, out var s) ? s : null;
    public static Spec? For(ConnInfo c) => For(c.Driver);

    public static void RegisterLanguage(string language, LanguageSpec spec) => Languages[language] = spec;
    public static LanguageSpec? Language(string language) => Languages.TryGetValue(language, out var s) ? s : null;

    /// <summary>对象树节点的显示名：驱动登记了 Label 且返回非空时用它，否则用 name</summary>
    public static string LabelOf(ConnInfo c, JObj node) => For(c)?.Label?.Invoke(node) is { Length: > 0 } s ? s : node.Str("name");

    /// <summary>驱动的界面在这里统一登记（主窗口建好前调用一次，见 Modules.RegisterAll）</summary>
    public static void RegisterAll()
    {
        foreach (var register in new Action[] { DriverHosts.Register, PostgresUi.Register, MongoUi.Register, RedisUi.Register, ElasticUi.Register })
        {
            try { register(); }
            catch (Exception e) { Log.Error("驱动界面登记失败：" + e); }
        }
    }
}

/// <summary>对象树节点的上下文（网页版 DriverNodeContext）</summary>
internal sealed class NodeContext
{
    public ConnInfo Conn { get; set; } = null!;
    /// <summary>/nav 的节点原样数据（key、path、kind、name、ref、actions、group…）</summary>
    public JObj Node { get; set; } = new();
    /// <summary>节点的 ref.catalog / ref.db / ref.table（取不到为空）</summary>
    public string Catalog => Node.ObjOrEmpty("ref").Str("catalog");
    public string Db => Node.ObjOrEmpty("ref").Str("db");
    public string Table => Node.ObjOrEmpty("ref").Str("table");
    /// <summary>用户能写这个连接（不是只读连接、也不是只读成员）</summary>
    public bool CanWrite { get; set; }
    /// <summary>用户是连接管理者</summary>
    public bool CanManage { get; set; }
    /// <summary>动作完成后刷新节点所在的层与节点的下一层</summary>
    public Action Refresh { get; set; } = () => { };
}

/// <summary>表格与控制台结果行的上下文（网页版 DriverRowContext）</summary>
internal sealed class RowContext
{
    public ConnInfo Conn { get; set; } = null!;
    public string Db { get; set; } = "";
    public string Table { get; set; } = "";
    public string Catalog { get; set; } = "";
    /// <summary>这一行：列名 → 单元格（服务端编码的原始值，不含未提交的修改）</summary>
    public Dictionary<string, object?> Row { get; set; } = new(StringComparer.Ordinal);
    /// <summary>定位这一行的键列（结果的 editable.key）</summary>
    public List<string> KeyCols { get; set; } = new();
    /// <summary>结果可以编辑（用户有写权限、会话不是只读）</summary>
    public bool Editable { get; set; }
    /// <summary>取这一行的整篇文档（控制台结果经 GET /sessions/{sid}/document?row=；拿不到时为 null）</summary>
    public Func<Task<JObj?>> FullDocument { get; set; } = () => Task.FromResult<JObj?>(null);
    /// <summary>修改提交后重新加载结果</summary>
    public Action Reload { get; set; } = () => { };
}

/// <summary>结构标签的上下文（非关系库的集合 / 索引结构页）</summary>
internal sealed class StructureContext
{
    public ConnInfo Conn { get; set; } = null!;
    public string Catalog { get; set; } = "";
    public string Db { get; set; } = "";
    public string Table { get; set; } = "";
    /// <summary>
    /// 打开时要显示的分区：fields / indexes / mapping / settings / stats（对应动作 design / indexes / mapping / settings / stats）。
    /// 驱动页切换分区时写回这里（标签保存的是它），驱动自己的分区名也可以
    /// </summary>
    public string Section { get; set; } = "";
    /// <summary>所在的标签（改未提交时设 Dirty，关闭前确认用 Tab.ConfirmClose 的约定）</summary>
    public TabPage Tab { get; set; } = null!;

    /// <summary>标签已经开着时又从对象树打开了某个分区（例如先「结构」后「索引」）：驱动页切过去</summary>
    public event Action<string>? SectionRequested;

    public void RequestSection(string section)
    {
        Section = section;
        SectionRequested?.Invoke(section);
    }
}

/// <summary>驱动数据视图的上下文（例如 Redis 键视图：Table 为键名，Db 为逻辑库号）</summary>
internal sealed class DataViewContext
{
    public ConnInfo Conn { get; set; } = null!;
    public string Catalog { get; set; } = "";
    public string Db { get; set; } = "";
    public string Table { get; set; } = "";
    public TabPage Tab { get; set; } = null!;
    /// <summary>
    /// 智能体读视图状态（workspace_read_view，网页版 registerTabState 的取值函数）：驱动视图登记，参数为样例最多几行；
    /// 返回的字段并进标签的状态（tab_id、title 等由宿主给）
    /// </summary>
    public Func<int, JObj>? ReadState { get; set; }
    /// <summary>智能体改视图（workspace_update_view，网页版 registerTabState 的 update）：工具参数原样给（where、order_by、scroll_to_row 等）</summary>
    public Func<JObj, Task>? UpdateView { get; set; }
}

/// <summary>监控面板的上下文（通用监控页里换成驱动面板的分区）</summary>
internal sealed class MonitorPanelContext
{
    public ConnInfo Conn { get; set; } = null!;
    /// <summary>GET /monitor 返回的分区元数据（id、title、kind、columns…）</summary>
    public JObj Section { get; set; } = new();
    public bool CanManage { get; set; }
    public bool Prod { get; set; }
    public TabPage Tab { get; set; } = null!;
}

/// <summary>管理动作对话框的一个字段（网页版 lib/nav.ts 的 ActionField）</summary>
internal sealed class ActionField
{
    public string Key { get; set; } = "";
    /// <summary>text / number / select / json / textarea</summary>
    public string Type { get; set; } = "text";
    public bool Required { get; set; }
    public List<string> Options { get; set; } = new();
    public string Value { get; set; } = "";
    public string Placeholder { get; set; } = "";
    /// <summary>json 字段：校验是合法 JSON 后按原文传（字段顺序有意义时，例如 MongoDB 的复合索引键）</summary>
    public bool Raw { get; set; }
    /// <summary>标签的文案键（没有时用 explorer.actField.&lt;key&gt;）</summary>
    public string Label { get; set; } = "";

    /// <summary>通用的参数字段（同网页版 actionFields，参数约定见 docs/drivers.md §12.8）</summary>
    public static List<ActionField> Generic(string action, JObj node)
    {
        var name = node.ObjOrEmpty("ref").Str("table") is { Length: > 0 } t ? t : node.Str("name");
        return action switch
        {
            "rename" => new() { new() { Key = "new_name", Required = true, Value = name } },
            "new_table" or "new_collection" or "create_database" => new() { new() { Key = "name", Required = true } },
            "new_index" => new() { new() { Key = "name", Required = true }, new() { Key = "body", Type = "json", Placeholder = "{\"age\": 1}" } },
            "new_key" => new()
            {
                new() { Key = "name", Required = true },
                new() { Key = "type", Type = "select", Options = new() { "string", "hash", "list", "set", "zset", "stream" }, Value = "string" },
                new() { Key = "value", Type = "textarea" },
                new() { Key = "ttl", Type = "number", Placeholder = "-1" },
            },
            "ttl" => new() { new() { Key = "ttl", Type = "number", Required = true, Placeholder = "-1" } },
            "delete_keys" => new() { new() { Key = "pattern", Placeholder = "user:*" } },
            _ => new(),
        };
    }

    /// <summary>
    /// 表单值转成 params（同网页版 actionParams）：数字字段转数字，JSON 字段解析（raw 时按原文传），空的可选字段不传。
    /// 必填为空或格式不对时抛 ArgumentException（Message 为字段键）。
    /// </summary>
    public static JObj Params(IEnumerable<ActionField> fields, IReadOnlyDictionary<string, string> values)
    {
        var o = new JObj();
        foreach (var f in fields)
        {
            var text = values.TryGetValue(f.Key, out var v) ? v : "";
            var trimmed = text.Trim();
            if (trimmed.Length == 0)
            {
                if (f.Required) throw new ArgumentException(f.Key);
                continue;
            }
            switch (f.Type)
            {
                case "number":
                    if (!double.TryParse(trimmed, System.Globalization.NumberStyles.Float, System.Globalization.CultureInfo.InvariantCulture, out var n)) throw new ArgumentException(f.Key);
                    o[f.Key] = n;
                    break;
                case "json":
                    if (!Json.TryParse(trimmed, out var parsed)) throw new ArgumentException(f.Key);
                    o[f.Key] = f.Raw ? trimmed : parsed;
                    break;
                default:
                    o[f.Key] = f.Type == "textarea" ? text : trimmed;
                    break;
            }
        }
        return o;
    }
}
