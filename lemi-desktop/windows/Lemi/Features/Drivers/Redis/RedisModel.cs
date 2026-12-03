using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>
/// Redis 键视图与对话框的纯逻辑（同网页版 src/drivers/redis/keyview.ts、syntax.ts 的引号部分）：类型归类、查看命令、
/// 键名写成控制台参数、单元格与字节、图片识别、提交前补全变更、新建键的参数、时长显示。接口约定见 docs/drivers/redis.md §5、§8、§10。
/// </summary>
internal static class RedisModel
{
    private static readonly CultureInfo Inv = CultureInfo.InvariantCulture;

    // ================= 类型 =================

    /// <summary>TYPE 的结果归类：ReJSON-RL 为 json，模块类型等为 other</summary>
    public static string KindOf(string? type) => type switch
    {
        "string" or "hash" or "list" or "set" or "zset" or "stream" => type!,
        "ReJSON-RL" => "json",
        _ => "other",
    };

    /// <summary>有表格（多行）的类型</summary>
    public static bool IsCollection(string kind) => kind is "hash" or "list" or "set" or "zset" or "stream";

    /// <summary>新建键可选的类型（与 /actions new_key 的 type 一致）</summary>
    public static readonly string[] NewKeyTypes = { "string", "hash", "list", "set", "zset", "stream", "ReJSON-RL" };

    /// <summary>类型的显示名（redis.kind.*；模块类型显示原名）</summary>
    public static string KindLabel(string kind, string type) => L.T("redis.kind." + kind, "type", type);

    /// <summary>新建键对话框里类型选项的显示名</summary>
    public static string TypeLabel(string type) => KindLabel(KindOf(type), type);

    /// <summary>在控制台里查看这个键的命令（键名按 §5 的编码写成控制台参数）</summary>
    public static string ReadCommand(string kind, string key)
    {
        var k = KeyArg(key);
        return kind switch
        {
            "string" => "GET " + k,
            "hash" => $"HSCAN {k} 0 COUNT 100",
            "list" => $"LRANGE {k} 0 99",
            "set" => $"SSCAN {k} 0 COUNT 100",
            "zset" => $"ZRANGE {k} 0 99 WITHSCORES",
            "stream" => $"XRANGE {k} - + COUNT 100",
            "json" => $"JSON.GET {k} $",
            _ => "TYPE " + k,
        };
    }

    // ================= 引号（§5、§6.2） =================

    /// <summary>参数是否需要加引号才能在控制台里原样表示</summary>
    public static bool NeedsQuote(string s)
    {
        if (s.Length == 0) return true;
        foreach (var ch in s)
            if (ch <= 0x20 || ch == 0x7f || ch == '"' || ch == '\'' || ch == '\\') return true;
        return false;
    }

    /// <summary>写成 redis-cli 的双引号字符串（只转义必要的字符，中文等原样保留）</summary>
    public static string QuoteRedis(string s)
    {
        var sb = new StringBuilder(s.Length + 2);
        sb.Append('"');
        foreach (var ch in s)
        {
            switch (ch)
            {
                case '\\': sb.Append("\\\\"); break;
                case '"': sb.Append("\\\""); break;
                case '\n': sb.Append("\\n"); break;
                case '\r': sb.Append("\\r"); break;
                case '\t': sb.Append("\\t"); break;
                case (char)7: sb.Append("\\a"); break;
                case (char)8: sb.Append("\\b"); break;
                default:
                    if (ch < 0x20 || ch == 0x7f) sb.Append("\\x").Append(((int)ch).ToString("x2", Inv));
                    else sb.Append(ch);
                    break;
            }
        }
        return sb.Append('"').ToString();
    }

    /// <summary>一个参数在控制台里的写法：需要时加引号</summary>
    public static string QuoteArg(string s) => NeedsQuote(s) ? QuoteRedis(s) : s;

    /// <summary>
    /// 接口里的键名（§5 的编码：原样，或以 " 开头的转义形式）写成控制台参数：转义形式本身就是合法的双引号参数，原样使用；
    /// 其他按需要加引号（例如含空格的键）。
    /// </summary>
    public static string KeyArg(string encoded)
    {
        if (encoded.Length >= 2 && encoded[0] == '"' && encoded[encoded.Length - 1] == '"' && WholeQuoted(encoded)) return encoded;
        return QuoteArg(encoded);
    }

    /// <summary>整段正好是一个双引号参数（闭合引号是最后一个字符，规则同 sdssplitargs）</summary>
    private static bool WholeQuoted(string s)
    {
        var i = 1;
        while (i < s.Length)
        {
            var c = s[i];
            if (c == '\\' && i + 1 < s.Length)
            {
                i += 2;
                continue;
            }
            if (c == '"') return i == s.Length - 1;
            i++;
        }
        return false;
    }

    // ================= 单元格与字节 =================

    private static readonly UTF8Encoding StrictUtf8 = new(false, true);

    public static byte[] Utf8(string s) => Encoding.UTF8.GetBytes(s);

    /// <summary>严格按 UTF-8 解码，不是合法 UTF-8 时返回 null</summary>
    public static string? DecodeUtf8(byte[] b)
    {
        try { return StrictUtf8.GetString(b); }
        catch (DecoderFallbackException) { return null; }
    }

    /// <summary>单元格的字节（字符串按 UTF-8，$bin 解 base64，$trunc 为已有部分）；NULL 等返回 null</summary>
    public static byte[]? CellBytes(object? v) => v switch
    {
        string s => Utf8(s),
        JObj o when o.Has("$bin") => GridModel.SafeB64(o.Str("$bin"), int.MaxValue),
        JObj o when o.Has("$trunc") => Utf8(o.Str("$trunc")),
        _ => null,
    };

    /// <summary>值是否只加载了一部分（被截断的文本，或 $bin 的 len 大于已有字节数）</summary>
    public static bool IsPartial(object? v) => v switch
    {
        JObj o when o.Has("$trunc") => true,
        JObj o when o.Has("$bin") => GridModel.SafeB64(o.Str("$bin"), int.MaxValue).Length < o.Long("len"),
        _ => false,
    };

    /// <summary>值的完整字节数（截断时为服务端给的 len）</summary>
    public static long FullLength(object? v) => v switch
    {
        JObj o when o.Has("$trunc") || o.Has("$bin") => o.Long("len"),
        string s => Encoding.UTF8.GetByteCount(s),
        _ => 0,
    };

    /// <summary>值是不是二进制（$bin 且不是合法 UTF-8：只能按十六进制编辑）</summary>
    public static bool IsBinary(object? v) => v is JObj o && o.Has("$bin") && DecodeUtf8(CellBytes(v) ?? Array.Empty<byte>()) == null;

    /// <summary>字节写成单元格：合法 UTF-8 为字符串，否则 $bin</summary>
    public static object BytesToCell(byte[] b) => DecodeUtf8(b) is { } s ? s : Json.O("$bin", Convert.ToBase64String(b), "len", b.Length);

    /// <summary>十六进制编辑框的内容 → 字节（空白分隔，可带 0x；不是成对的十六进制返回 null）</summary>
    public static byte[]? ParseHex(string text)
    {
        var sb = new StringBuilder(text.Length);
        foreach (var ch in text)
            if (!char.IsWhiteSpace(ch)) sb.Append(ch);
        var h = sb.ToString();
        if (h.StartsWith("0x", StringComparison.OrdinalIgnoreCase)) h = h.Substring(2);
        if (h.Length % 2 != 0) return null;
        var outBytes = new byte[h.Length / 2];
        for (var i = 0; i < outBytes.Length; i++)
        {
            if (!byte.TryParse(h.Substring(i * 2, 2), NumberStyles.HexNumber, Inv, out var x)) return null;
            outBytes[i] = x;
        }
        return outBytes;
    }

    /// <summary>字节写成十六进制编辑框的内容：每 16 字节一行，字节之间空格</summary>
    public static string HexText(byte[] b)
    {
        var sb = new StringBuilder(b.Length * 3);
        for (var i = 0; i < b.Length; i++)
        {
            if (i > 0) sb.Append(i % 16 == 0 ? '\n' : ' ');
            sb.Append(b[i].ToString("X2", Inv));
        }
        return sb.ToString();
    }

    /// <summary>按文件头识别图片（PNG、JPEG、GIF、WebP），不是图片返回空串</summary>
    public static string ImageMime(byte[] b)
    {
        bool At(int i, params byte[] xs)
        {
            if (b.Length < i + xs.Length) return false;
            for (var j = 0; j < xs.Length; j++)
                if (b[i + j] != xs[j]) return false;
            return true;
        }
        if (At(0, 0x89, 0x50, 0x4e, 0x47)) return "image/png";
        if (At(0, 0xff, 0xd8, 0xff)) return "image/jpeg";
        if (At(0, 0x47, 0x49, 0x46, 0x38)) return "image/gif";
        if (At(0, 0x52, 0x49, 0x46, 0x46) && At(8, 0x57, 0x45, 0x42, 0x50)) return "image/webp";
        return "";
    }

    /// <summary>文本是不是 JSON 对象或数组（字符串视图默认是否切到 JSON）</summary>
    public static bool LooksLikeJson(string s)
    {
        var t = s.Trim();
        if (!(t.StartsWith("{", StringComparison.Ordinal) && t.EndsWith("}", StringComparison.Ordinal)) && !(t.StartsWith("[", StringComparison.Ordinal) && t.EndsWith("]", StringComparison.Ordinal))) return false;
        return Json.TryParse(t, out _);
    }

    // ================= 提交 =================

    /// <summary>只有一处修改的变更集</summary>
    public static JArr One(JObj change) => new() { change };

    /// <summary>
    /// 表格编辑生成的变更在提交前按类型补全（同网页版 prepareChanges）：列表的删除按位置进行，带上这一行原来的值让服务端核对
    /// （位置上的元素已经变了就报冲突，不会删错）；值只加载了一部分时不带。
    /// </summary>
    public static JArr PrepareChanges(string kind, JArr changes, IReadOnlyList<GridColumn> cols, IReadOnlyList<object?[]> rows)
    {
        if (kind != "list") return changes;
        var ci = IndexOf(cols, "index");
        var vi = IndexOf(cols, "value");
        if (ci < 0 || vi < 0) return changes;
        var byIndex = new Dictionary<string, object?>(StringComparer.Ordinal);
        foreach (var r in rows)
            if (ci < r.Length && vi < r.Length) byIndex[Json.AsString(r[ci])] = r[vi];
        var outList = new JArr();
        foreach (var x in changes)
        {
            if (x is JObj ch && ch.Str("op") == "delete" && ch.Obj("key") is { } key && byIndex.TryGetValue(Json.AsString(key["index"]), out var old) && !IsPartial(old))
            {
                var c = ch.Clone();
                c["old"] = Json.O("value", Json.Clone(old));
                outList.Add(c);
            }
            else outList.Add(x);
        }
        return outList;
    }

    /// <summary>结果列里某个原始列名的位置</summary>
    public static int IndexOf(IReadOnlyList<GridColumn> cols, string name)
    {
        for (var i = 0; i < cols.Count; i++)
            if (cols[i].EditName == name) return i;
        return -1;
    }

    // ================= 新建键 =================

    /// <summary>值不合法：Message 为文案键</summary>
    internal sealed class InputError : Exception
    {
        public InputError(string key) : base(key) { }
    }

    /// <summary>
    /// 新建键对话框的值 → /actions new_key 的 value（docs/drivers/redis.md §10，同网页版 newKeyValue）：string 原文；
    /// hash、stream 为 JSON 对象；list、set 为 JSON 数组（每行一个，空行跳过）；zset 为 {成员: 分数}；ReJSON 为 JSON 文本。
    /// 值不合法时抛 InputError。
    /// </summary>
    public static string NewKeyValue(string type, string text, IReadOnlyList<(string A, string B)> pairs, string lines)
    {
        switch (type)
        {
            case "string":
                return text;
            case "ReJSON-RL":
                if (!Json.TryParse(text.Trim(), out _)) throw new InputError("redis.newKey.badJson");
                return text.Trim();
            case "hash":
            case "stream":
            {
                var rows = pairs.Where(p => p.A.Length > 0 || p.B.Length > 0).ToList();
                if (rows.Count == 0) throw new InputError("redis.newKey.needValue");
                var o = new JObj();
                foreach (var p in rows)
                {
                    if (p.A.Length == 0) throw new InputError("redis.newKey.needField");
                    o[p.A] = p.B;
                }
                return Json.Stringify(o);
            }
            case "zset":
            {
                var rows = pairs.Where(p => p.A.Length > 0 || p.B.Length > 0).ToList();
                if (rows.Count == 0) throw new InputError("redis.newKey.needValue");
                var o = new JObj();
                foreach (var p in rows)
                {
                    var s = p.B.Trim();
                    if (s.Length == 0 || !double.TryParse(s, NumberStyles.Float, Inv, out var n) || double.IsNaN(n) || double.IsInfinity(n)) throw new InputError("redis.newKey.badScore");
                    o[p.A] = n;
                }
                return Json.Stringify(o);
            }
            case "list":
            case "set":
            {
                var items = lines.Replace("\r\n", "\n").Split('\n').Where(l => l.Length > 0).ToList();
                if (items.Count == 0) throw new InputError("redis.newKey.needValue");
                return Json.Stringify(new JArr(items.Cast<object?>()));
            }
        }
        return text;
    }

    // ================= 显示 =================

    /// <summary>秒数写成 1d 2h 3m 4s 这样的短格式（同网页版 shortDuration）</summary>
    public static string ShortDuration(double sec)
    {
        if (double.IsNaN(sec) || double.IsInfinity(sec) || sec < 0) return "";
        if (sec < 60) return Json.FormatNumber(sec) + "s";
        var t = (long)Math.Floor(sec);
        var d = t / 86400;
        var h = t % 86400 / 3600;
        var m = t % 3600 / 60;
        var s = t % 60;
        var parts = new List<string>();
        if (d != 0) parts.Add(d + "d");
        if (h != 0) parts.Add(h + "h");
        if (m != 0 && d == 0) parts.Add(m + "m");
        if (s != 0 && d == 0 && h == 0) parts.Add(s + "s");
        return string.Join(" ", parts);
    }

    /// <summary>千分位整数（同网页版 toLocaleString）</summary>
    public static string Int(double n) => Math.Round(n).ToString("#,0", Inv);

    /// <summary>TTL 的显示：永不过期，或「3,600 s (1h)」</summary>
    public static string TtlText(long ttl) => ttl < 0 ? L.T("redis.key.noExpire") : Int(ttl) + " s" + (ttl >= 60 ? " (" + ShortDuration(ttl) + ")" : "");

    /// <summary>
    /// 库节点的显示名（同网页版 label：'db' + name）：库号 0 显示为 db0。键数（服务端的 detail「1,204」）由对象树照常作为灰色附注显示在右边，
    /// 合起来就是 drivers.md §3 的「db0 · 1,204 键」；显示名里不再重复键数。控制台库下拉、备份选库用同一个显示名。
    /// </summary>
    public static string? DbLabel(JObj node) => node.Str("kind") == "database" ? "db" + node.Str("name") : null;
}

/// <summary>
/// JSON 树编辑的纯逻辑（ReJSON 键视图与字符串的树形查看用，同网页版 jsonedit.ts）：按路径读写、改键名、删除、追加、换类型、展平成可见行。
/// 文档的值是 Json 的六种：null、bool、double、string、JObj、JArr；路径段为字段名（string）或数组下标（int）。
/// </summary>
internal static class RedisJson
{
    public static readonly string[] Kinds = { "object", "array", "string", "number", "boolean", "null" };

    public static string KindOf(object? v) => v switch
    {
        null => "null",
        JArr => "array",
        JObj => "object",
        double => "number",
        bool => "boolean",
        _ => "string",
    };

    public static object? GetAt(object? doc, IReadOnlyList<object> path)
    {
        var cur = doc;
        foreach (var p in path)
        {
            switch (cur)
            {
                case JObj o when p is string k: cur = o[k]; break;
                case JArr a when p is int i: cur = i >= 0 && i < a.Count ? a[i] : null; break;
                default: return null;
            }
        }
        return cur;
    }

    /// <summary>在副本上按路径设置值，返回新文档（根路径直接替换）</summary>
    public static object? SetAt(object? doc, IReadOnlyList<object> path, object? value)
    {
        if (path.Count == 0) return value;
        var outDoc = Json.Clone(doc);
        var parent = GetAt(outDoc, path.Take(path.Count - 1).ToList());
        var last = path[path.Count - 1];
        switch (parent)
        {
            case JObj o when last is string k: o[k] = value; break;
            case JArr a when last is int i && i >= 0 && i < a.Count: a[i] = Json.Normalize(value); break;
        }
        return outDoc;
    }

    /// <summary>删除对象的字段或数组的元素</summary>
    public static object? RemoveAt(object? doc, IReadOnlyList<object> path)
    {
        if (path.Count == 0) return null;
        var outDoc = Json.Clone(doc);
        var parent = GetAt(outDoc, path.Take(path.Count - 1).ToList());
        var last = path[path.Count - 1];
        switch (parent)
        {
            case JArr a when last is int i && i >= 0 && i < a.Count: a.RemoveAt(i); break;
            case JObj o when last is string k: o.Remove(k); break;
        }
        return outDoc;
    }

    /// <summary>改对象字段的名字（保持字段顺序）；新名字已存在时返回 false</summary>
    public static bool RenameAt(object? doc, IReadOnlyList<object> path, string name, out object? result)
    {
        result = doc;
        var parentPath = path.Take(path.Count - 1).ToList();
        if (GetAt(doc, parentPath) is not JObj parent || path.Count == 0 || path[path.Count - 1] is not string old) return false;
        if (name == old) return true;
        if (parent.Has(name)) return false;
        var next = new JObj();
        foreach (var kv in parent) next[kv.Key == old ? name : kv.Key] = Json.Clone(kv.Value);
        result = SetAt(doc, parentPath, next);
        return true;
    }

    /// <summary>往对象里加字段（名字自动避开已有的）或往数组末尾加元素，返回新文档与新节点的路径</summary>
    public static (object? Doc, List<object> Path) AppendAt(object? doc, IReadOnlyList<object> path, string baseName = "field")
    {
        var target = GetAt(doc, path);
        if (target is JArr a)
        {
            var next = (JArr)Json.Clone(a)!;
            next.Add(null);
            return (SetAt(doc, path, next), path.Concat(new object[] { next.Count - 1 }).ToList());
        }
        if (target is JObj o)
        {
            var name = baseName;
            for (var i = 2; o.Has(name); i++) name = baseName + i;
            var next = o.Clone();
            next[name] = null;
            return (SetAt(doc, path, next), path.Concat(new object[] { name }).ToList());
        }
        return (doc, path.ToList());
    }

    /// <summary>换类型时的默认值（能保留的尽量保留：数字 ↔ 字符串）</summary>
    public static object? Convert(object? v, string kind)
    {
        switch (kind)
        {
            case "object": return v is JObj ? v : new JObj();
            case "array": return v is JArr ? v : new JArr();
            case "string": return v is null or JObj or JArr ? "" : v is double d ? Json.FormatNumber(d) : Json.AsString(v);
            case "number":
                if (v is double n) return n;
                if (v is bool b) return b ? 1.0 : 0.0;
                if (v is string s && s.Trim().Length > 0 && double.TryParse(s.Trim(), NumberStyles.Float, CultureInfo.InvariantCulture, out var x) && !double.IsNaN(x) && !double.IsInfinity(x)) return x;
                return 0.0;
            case "boolean": return v is true || v is string t && t == "true";
        }
        return null;
    }

    /// <summary>可见的一行</summary>
    internal sealed class Row
    {
        public string Id = "";
        public List<object> Path = new();
        public int Depth;
        /// <summary>字段名（string）、数组下标（int）；根为 null</summary>
        public object? Key;
        public string Kind = "null";
        public object? Value;
        public int Size;
        public bool Open;
    }

    public static string PathId(IReadOnlyList<object> path) => Json.Stringify(new JArr(path.Select(p => p is int i ? (object?)(double)i : p)));

    /// <summary>按展开状态把文档展平成行（根是第一行）；toggled 里记的是与默认（depth &lt; expandDepth 展开）相反的路径</summary>
    public static List<Row> Flatten(object? doc, HashSet<string> toggled, int expandDepth = 2, int max = 5000)
    {
        var outRows = new List<Row>();
        void Walk(object? v, List<object> path, int depth, object? key)
        {
            if (outRows.Count >= max) return;
            var kind = KindOf(v);
            var id = PathId(path);
            var container = kind is "object" or "array";
            var size = v is JArr a ? a.Count : v is JObj o ? o.Count : 0;
            var def = depth < expandDepth;
            var open = container && (toggled.Contains(id) ? !def : def);
            outRows.Add(new Row { Id = id, Path = path, Depth = depth, Key = key, Kind = kind, Value = v, Size = size, Open = open });
            if (!open) return;
            if (v is JArr arr)
                for (var i = 0; i < arr.Count; i++) Walk(arr[i], path.Concat(new object[] { i }).ToList(), depth + 1, i);
            else if (v is JObj obj)
                foreach (var kv in obj) Walk(kv.Value, path.Concat(new object[] { kv.Key }).ToList(), depth + 1, kv.Key);
        }
        Walk(doc, new List<object>(), 0, null);
        return outRows;
    }

    /// <summary>标量的编辑文本</summary>
    public static string ScalarText(object? v) => v switch
    {
        null => "null",
        string s => s,
        double d => Json.FormatNumber(d),
        bool b => b ? "true" : "false",
        _ => Json.Stringify(v),
    };

    /// <summary>编辑框文本 → 值（按原来的类型）；数字不合法时 ok = false</summary>
    public static bool ParseScalar(string kind, string text, out object? value)
    {
        value = null;
        switch (kind)
        {
            case "number":
                var t = text.Trim();
                if (t.Length == 0 || !double.TryParse(t, NumberStyles.Float, CultureInfo.InvariantCulture, out var n) || double.IsNaN(n) || double.IsInfinity(n)) return false;
                value = n;
                return true;
            case "boolean":
                value = text == "true";
                return true;
            case "null":
                return true;
        }
        value = text;
        return true;
    }

    /// <summary>行的预览文字（对象 {n}、数组 [n]、字符串带引号）</summary>
    public static string Preview(Row r) => r.Kind switch
    {
        "array" => "[" + r.Size + "]",
        "object" => "{" + r.Size + "}",
        "string" => Clip(Json.Stringify(r.Value), 2000),
        _ => ScalarText(r.Value),
    };

    private static string Clip(string s, int n) => s.Length > n ? s.Substring(0, n) : s;
}
