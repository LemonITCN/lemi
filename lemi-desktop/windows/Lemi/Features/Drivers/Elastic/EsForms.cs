using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>
/// 结构页与对话框用的纯函数（同网页版 drivers/elasticsearch/forms.ts）：索引名校验、JSON 对象解析、设置展开与可改判断、
/// 追加字段的映射、映射树、模板引用；另有几个显示用的格式化。
/// </summary>
internal static class EsForms
{
    /// <summary>新建字段时可选的类型（可以手填别的）</summary>
    public static readonly string[] FieldTypes =
    {
        "keyword", "text", "match_only_text", "long", "integer", "short", "byte", "double", "float", "half_float", "scaled_float", "unsigned_long",
        "boolean", "date", "date_nanos", "ip", "geo_point", "geo_shape", "object", "nested", "flattened", "binary", "wildcard", "version", "constant_keyword",
        "search_as_you_type", "dense_vector", "alias",
    };

    /// <summary>模板名的前缀 → 模板类型</summary>
    public static readonly (string Prefix, string Kind)[] TemplatePrefixes =
    {
        ("_index_template", "index_template"), ("_component_template", "component_template"), ("_template", "legacy_template"),
    };

    /// <summary>索引名（ES 规则的常见部分）：小写；不含 \ / * ? " &lt; &gt; | 空白 , # :；不以 - _ + 开头；不是 . 或 ..；不超过 255 字节</summary>
    public static bool IndexNameOK(string n)
    {
        if (string.IsNullOrEmpty(n) || n == "." || n == ".." || n[0] is '-' or '_' or '+') return false;
        if (n != n.ToLowerInvariant()) return false;
        foreach (var c in n)
            if (c is '\\' or '/' or '*' or '?' or '"' or '<' or '>' or '|' or ',' or '#' or ':' || char.IsWhiteSpace(c)) return false;
        return Encoding.UTF8.GetByteCount(n) <= 255;
    }

    /// <summary>逗号或空白分隔的名称</summary>
    public static List<string> SplitNames(string s) =>
        s.Split(new[] { ',', ' ', '\t', '\r', '\n' }, StringSplitOptions.RemoveEmptyEntries).Select(x => x.Trim()).Where(x => x.Length > 0).ToList();

    /// <summary>解析 JSON 对象：空文本且 allowEmpty 时 obj 为 null 并返回 true；不是对象或不合法时返回 false</summary>
    public static bool TryParseObject(string text, bool allowEmpty, out JObj? obj)
    {
        obj = null;
        var s = text.Trim();
        if (s.Length == 0) return allowEmpty;
        if (!Json.TryParse(s, out var v) || v is not JObj o) return false;
        obj = o;
        return true;
    }

    /// <summary>设置展开成「点号路径 → 文本」（嵌套与扁平两种写法都接受；数组与对象值写成 JSON）</summary>
    public static Dictionary<string, string> FlattenSettings(object? v)
    {
        var outMap = new Dictionary<string, string>(StringComparer.Ordinal);
        Flatten(v, "", outMap);
        return outMap;
    }

    private static void Flatten(object? v, string prefix, Dictionary<string, string> outMap)
    {
        if (v is not JObj o)
        {
            if (prefix.Length > 0) outMap[prefix] = v is string s ? s : Json.Stringify(v);
            return;
        }
        foreach (var kv in o)
        {
            var p = prefix.Length > 0 ? prefix + "." + kv.Key : kv.Key;
            if (kv.Value is JObj) Flatten(kv.Value, p, outMap);
            else outMap[p] = kv.Value is string s ? s : Json.Stringify(kv.Value);
        }
    }

    /// <summary>设置能不能在线修改：名单里的名称精确匹配，或以 * 结尾的前缀匹配</summary>
    public static bool IsDynamic(string key, IEnumerable<string> list) =>
        list.Any(d => d.EndsWith("*", StringComparison.Ordinal) ? key.StartsWith(d.Substring(0, d.Length - 1), StringComparison.Ordinal) : d == key);

    /// <summary>设置的新值：原值是数组（JSON）时按 JSON 解析，其余按文本</summary>
    public static object? SettingValue(string text, string? orig)
    {
        if (orig != null && orig.StartsWith("[", StringComparison.Ordinal) && Json.TryParse(text, out var v)) return v;
        return text;
    }

    /// <summary>追加字段的一行（字段路径、类型、其他参数 JSON）</summary>
    internal sealed class FieldRow
    {
        public string Path = "", Type = "keyword", Params = "";
        public bool IsBlank => Path.Trim().Length == 0 && Type.Trim().Length == 0 && Params.Trim().Length == 0;
    }

    /// <summary>
    /// 追加字段的表格行转成 {properties: …}（点号路径展开成对象的 properties）；出错时 badRow 为出错的行号（从 1 起），
    /// reason 为 field（路径或类型没填）或 params（参数不是 JSON 对象）。
    /// </summary>
    public static JObj? BuildProperties(IReadOnlyList<FieldRow> rows, out int badRow, out string reason)
    {
        badRow = 0;
        reason = "";
        var props = new JObj();
        for (var i = 0; i < rows.Count; i++)
        {
            var r = rows[i];
            var path = r.Path.Trim();
            var type = r.Type.Trim();
            if (path.Length == 0 && type.Length == 0 && r.Params.Trim().Length == 0) continue;
            var parts = path.Split('.');
            if (path.Length == 0 || type.Length == 0 || parts.Any(p => p.Length == 0))
            {
                badRow = i + 1;
                reason = "field";
                return null;
            }
            JObj? extra = null;
            if (r.Params.Trim().Length > 0 && !TryParseObject(r.Params, false, out extra))
            {
                badRow = i + 1;
                reason = "params";
                return null;
            }
            var cur = props;
            for (var j = 0; j < parts.Length - 1; j++)
            {
                if (cur.Obj(parts[j]) is not { } node)
                {
                    node = Json.O("properties", new JObj());
                    cur[parts[j]] = node;
                }
                if (node.Obj("properties") is not { } sub)
                {
                    sub = new JObj();
                    node["properties"] = sub;
                }
                cur = sub;
            }
            var def = Json.O("type", type);
            if (extra != null)
                foreach (var kv in extra) def[kv.Key] = kv.Value;
            cur[parts[parts.Length - 1]] = def;
        }
        return Json.O("properties", props);
    }

    /// <summary>映射树的一行</summary>
    internal sealed class MappingNode
    {
        public string Name = "", Path = "", Type = "";
        public JObj Params = new();
        public List<MappingNode> Children = new();
        /// <summary>多字段（fields 里的 title.keyword 之类）</summary>
        public bool Multi;
        public string Key => Path + (Multi ? "#m" : "");
    }

    /// <summary>映射（{properties: …}，或包在 mappings 里）转成树：对象 / nested 的 properties 为子节点，多字段（fields）也作为子节点</summary>
    public static List<MappingNode> MappingTree(object? mapping)
    {
        var m = Unwrap(mapping);
        return m?.Obj("properties") is { } props ? Walk(props, "") : new List<MappingNode>();
    }

    private static JObj? Unwrap(object? mapping)
    {
        var m = mapping as JObj;
        if (m?.Obj("mappings") is { } inner) m = inner;
        return m;
    }

    private static List<MappingNode> Walk(JObj props, string prefix)
    {
        var outList = new List<MappingNode>();
        foreach (var name in props.Keys.OrderBy(k => k, StringComparer.Ordinal))
        {
            var def = props.Obj(name) ?? new JObj();
            var path = prefix.Length > 0 ? prefix + "." + name : name;
            var ps = new JObj();
            foreach (var kv in def)
                if (kv.Key is not ("type" or "properties" or "fields")) ps[kv.Key] = kv.Value;
            var node = new MappingNode { Name = name, Path = path, Params = ps, Type = def.Str("type") };
            if (def.Obj("properties") is { } sub)
            {
                node.Children.AddRange(Walk(sub, path));
                if (node.Type.Length == 0) node.Type = "object";
            }
            if (def.Obj("fields") is { } fields)
            {
                foreach (var f in fields.Keys.OrderBy(k => k, StringComparer.Ordinal))
                {
                    var fd = fields.Obj(f) ?? new JObj();
                    var fp = new JObj();
                    foreach (var kv in fd)
                        if (kv.Key != "type") fp[kv.Key] = kv.Value;
                    node.Children.Add(new MappingNode { Name = f, Path = path + "." + f, Type = fd.Str("type"), Params = fp, Multi = true });
                }
            }
            outList.Add(node);
        }
        return outList;
    }

    /// <summary>树里的字段总数</summary>
    public static int CountFields(IEnumerable<MappingNode> nodes) => nodes.Sum(x => 1 + CountFields(x.Children));

    /// <summary>映射里除 properties 以外的顶层参数（dynamic、_source、_routing…）</summary>
    public static JObj MappingMeta(object? mapping)
    {
        var rest = new JObj();
        if (Unwrap(mapping) is not { } m) return rest;
        foreach (var kv in m)
            if (kv.Key != "properties") rest[kv.Key] = kv.Value;
        return rest;
    }

    /// <summary>结构页的对象名是不是模板（_index_template/&lt;名&gt; 等），是时返回类型与名称</summary>
    public static (string Kind, string Name)? TemplateRef(string table)
    {
        var i = table.IndexOf('/');
        if (i <= 0) return null;
        var prefix = table.Substring(0, i);
        foreach (var (p, kind) in TemplatePrefixes)
            if (p == prefix) return (kind, table.Substring(i + 1));
        return null;
    }

    // ---------- 显示 ----------

    /// <summary>紧凑 JSON，超过 max 个字符截断加省略号（同网页版 compactJSON）</summary>
    public static string Compact(object? v, int max = 200)
    {
        var s = v is string str ? str : Json.Stringify(v);
        return s.Length > max ? s.Substring(0, max) + "…" : s;
    }

    /// <summary>千分位整数；不是数时原样</summary>
    public static string Int(object? v)
    {
        if (v is double d && !double.IsNaN(d) && !double.IsInfinity(d)) return Math.Round(d).ToString("#,0", CultureInfo.CurrentCulture);
        if (v is string s && long.TryParse(s, NumberStyles.Integer, CultureInfo.InvariantCulture, out var n)) return n.ToString("#,0", CultureInfo.CurrentCulture);
        return Json.AsString(v);
    }

    /// <summary>字节数（同网页版 formatBytes）</summary>
    public static string Bytes(object? n)
    {
        var v0 = Json.AsNumber(n, double.NaN);
        if (double.IsNaN(v0) || double.IsInfinity(v0)) return "";
        var units = new[] { "B", "KB", "MB", "GB", "TB" };
        var i = 0;
        var v = v0;
        while (Math.Abs(v) >= 1024 && i < units.Length - 1)
        {
            v /= 1024;
            i++;
        }
        return (i == 0 ? Json.FormatNumber(v) : v.ToString(v < 10 ? "0.0" : "0", CultureInfo.InvariantCulture)) + " " + units[i];
    }

    /// <summary>毫秒时间戳（数字或数字文本）→ 本地时间；不是时间戳时原样</summary>
    public static string Date(object? v)
    {
        double ms;
        if (v is double d) ms = d;
        else if (v is string s && s.Length > 0 && s.All(char.IsDigit) && double.TryParse(s, NumberStyles.Integer, CultureInfo.InvariantCulture, out var p)) ms = p;
        else return v == null ? "" : Json.AsString(v);
        try { return DateTimeOffset.FromUnixTimeMilliseconds((long)ms).ToLocalTime().ToString("yyyy-MM-dd HH:mm:ss", CultureInfo.InvariantCulture); }
        catch { return Json.AsString(v); }
    }
}

/// <summary>
/// 整篇文档编辑器的修改计算（同网页版 docdiff.ts）：与原文按顶层字段比较，生成 /data/apply 的 update（set + old，单元格编码）。
/// 字符串原样，null 为 null，其余（数字、布尔、对象、数组）为 {"$json": 值}；删掉的字段在 set 里为 {"$none": true}，
/// 新加的字段在 old 里为 {"$none": true}（服务端按 old 比较当前值，再按读到的 if_seq_no / if_primary_term 写入）。
/// </summary>
internal static class EsDocDiff
{
    /// <summary>搜索结果的元数据列；_source 顶层字段与它们重名时，列名要写成 _source.&lt;名&gt;（服务端的约定）</summary>
    public static readonly HashSet<string> MetaCols = new(StringComparer.Ordinal) { "_id", "_index", "_score", "_routing" };

    /// <summary>普通 JSON 值 → 单元格编码</summary>
    public static object? CellOf(object? v) => v switch
    {
        null => null,
        string s => s,
        _ => Json.O("$json", Json.Clone(v)),
    };

    /// <summary>单元格编码 → 普通 JSON 值；$none 返回 false（没有这个字段），$trunc 抛异常（值不完整）</summary>
    public static bool TryValueOf(object? cell, out object? value)
    {
        value = null;
        switch (cell)
        {
            case null: return true;
            case string s:
                value = s;
                return true;
            case JObj o when o.Has("$trunc"): throw new InvalidOperationException("truncated");
            case JObj o when o.Bool("$none") && o.Count == 1: return false;
            case JObj o when o.Has("$json") && o.Count == 1:
                value = o["$json"];
                return true;
            default:
                value = cell;
                return true;
        }
    }

    /// <summary>字段名 → /data/apply 里的列名（与元数据重名的写成 _source.&lt;名&gt;）</summary>
    public static string ColumnOf(string field) => MetaCols.Contains(field) ? "_source." + field : field;

    /// <summary>原文与编辑后的文档的差异；没有变化返回 null</summary>
    public static (JObj Set, JObj Old)? Changes(JObj orig, JObj next)
    {
        var set = new JObj();
        var old = new JObj();
        foreach (var kv in next)
        {
            if (orig.Has(kv.Key) && Json.DeepEquals(orig[kv.Key], kv.Value)) continue;
            var col = ColumnOf(kv.Key);
            set[col] = CellOf(kv.Value);
            old[col] = orig.Has(kv.Key) ? CellOf(orig[kv.Key]) : Json.O("$none", true);
        }
        foreach (var k in orig.Keys)
        {
            if (next.Has(k)) continue;
            var col = ColumnOf(k);
            set[col] = Json.O("$none", true);
            old[col] = CellOf(orig[k]);
        }
        return set.Count > 0 ? (set, old) : null;
    }

    /// <summary>
    /// 整篇文档（控制台结果的 GET /sessions/{sid}/document：_id、_index、_score、_routing 与 _source 顶层字段，单元格编码）→ _source。
    /// 有被截断的值时返回 null（改为按 _id 实时读取）。
    /// </summary>
    public static JObj? SourceOf(JObj document)
    {
        var src = new JObj();
        try
        {
            foreach (var kv in document)
            {
                if (MetaCols.Contains(kv.Key)) continue;
                var name = kv.Key.StartsWith("_source.", StringComparison.Ordinal) && MetaCols.Contains(kv.Key.Substring(8)) ? kv.Key.Substring(8) : kv.Key;
                if (TryValueOf(kv.Value, out var v)) src[name] = v;
            }
        }
        catch (InvalidOperationException) { return null; }
        return src;
    }
}

/// <summary>控制台语言 es 在客户端用到的部分（同网页版 devtools.ts；切分、着色、格式化、分类在核心）</summary>
internal static class EsDevTools
{
    private static readonly string[] Methods = { "GET", "POST", "PUT", "DELETE", "HEAD", "PATCH" };

    /// <summary>
    /// 执行前要用户确认的请求（任何环境都确认，同网页版 dangerOf + es.danger.* 文案）：删除索引 / 数据流 / 模板 / 别名、按条件删除、
    /// 关闭索引、改集群设置、安全与快照的写操作。返回确认的原因，不需要确认时为空串（登记为 LanguageSpec.Danger，
    /// 控制台与核心 lang.classify 的 dangerous 合在一起确认）。
    /// </summary>
    public static string Danger(string stmt)
    {
        var nl = stmt.IndexOf('\n');
        var first = (nl < 0 ? stmt : stmt.Substring(0, nl)).Trim();
        var parts = first.Split(new[] { ' ', '\t' }, 3, StringSplitOptions.RemoveEmptyEntries);
        if (parts.Length == 0) return "";
        var method = parts[0].ToUpperInvariant();
        if (!Methods.Contains(method) || method is "GET" or "HEAD") return "";
        var raw = parts.Length > 1 ? parts[1] : "";
        if (raw.StartsWith("#", StringComparison.Ordinal) || raw.StartsWith("//", StringComparison.Ordinal)) raw = "";
        var q = raw.IndexOf('?');
        var path = q < 0 ? raw : raw.Substring(0, q);
        var segs = path.Split(new[] { '/' }, StringSplitOptions.RemoveEmptyEntries).Select(Uri.UnescapeDataString).ToList();
        var all = segs.Count;
        // 7.x 的 _xpack/security/… 按 _security/… 处理
        if (segs.Count > 1 && segs[0] == "_xpack") segs = new[] { "_" + segs[1] }.Concat(segs.Skip(2)).ToList();
        var index = segs.Count > 0 && (!segs[0].StartsWith("_", StringComparison.Ordinal) || segs[0] == "_all") ? segs[0] : "";
        var api = index.Length > 0 ? segs.Skip(1).ToList() : segs;
        var a0 = api.Count > 0 ? api[0] : "";
        var a1 = api.Count > 1 ? api[1] : "";
        string Reason(string kind, string target) => L.T("es.danger." + kind, "target", target.Length > 0 ? target : "*");
        if (a0 == "_security" || a0 is "_plugins" or "_opendistro" && a1 == "_security")
        {
            var readPost = method == "POST" && (api.Contains("_query") || api.Contains("_has_privileges"));
            return readPost ? "" : Reason("security", string.Join("/", api));
        }
        if (a0 == "_snapshot") return Reason("snapshot", string.Join("/", api.Skip(1)));
        if (method == "PUT" && a0 == "_cluster" && a1 == "settings") return Reason("cluster_settings", "");
        if (method == "DELETE")
        {
            if (index.Length > 0 && api.Count == 0 && all == 1) return Reason("delete_index", index);
            if (index.Length > 0 && a0 is "_alias" or "_aliases") return Reason("delete_alias", a1.Length > 0 ? a1 : index);
            if (index.Length == 0 && a0 == "_data_stream" && a1.Length > 0) return Reason("delete_datastream", a1);
            if (index.Length == 0 && a0 is "_index_template" or "_component_template" or "_template" && a1.Length > 0) return Reason("delete_template", a1);
        }
        if (method is "POST" or "PUT" && api.Contains("_delete_by_query")) return Reason("delete_by_query", index.Length > 0 ? index : "*");
        if (method == "POST" && a0 == "_close") return Reason("close_index", index);
        return "";
    }

    /// <summary>表格页的筛选条件转成一条 _search 请求：以 { 开头按 Query DSL（只有 query 一个键时取它），否则按 query_string</summary>
    public static string BrowseRequest(string table, string filter)
    {
        var f = filter.Trim();
        object? query = Json.O("match_all", new JObj());
        if (f.StartsWith("{", StringComparison.Ordinal))
        {
            if (!Json.TryParse(f, out var parsed)) return $"GET {table}/_search\n{{\n  \"query\": {f}\n}}";
            query = parsed is JObj o && o.Count == 1 && o.Has("query") ? o["query"] : parsed;
        }
        else if (f.Length > 0) query = Json.O("query_string", Json.O("query", f));
        return $"GET {table}/_search\n" + Json.Pretty(Json.O("query", query, "size", 100));
    }
}
