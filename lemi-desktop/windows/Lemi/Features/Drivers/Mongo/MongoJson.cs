using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>JSON 语法错误：Pos 为出错位置（UTF-16 下标），行列从 1 起（网页版 ordered.ts 的 JSONSyntaxError）</summary>
internal sealed class MongoJsonError : Exception
{
    public readonly int Pos, Line, Col;

    public MongoJsonError(string message, string text, int pos) : base(message)
    {
        Pos = Math.Max(0, Math.Min(pos, text.Length));
        var line = 1;
        var lastBreak = -1;
        for (var i = 0; i < Pos; i++)
        {
            if (text[i] != '\n') continue;
            line++;
            lastBreak = i;
        }
        Line = line;
        Col = Pos - lastBreak;
    }
}

/// <summary>对象的一个字段：字段名原文（带引号）、字段名、值</summary>
internal sealed class MongoJsonField
{
    public readonly string RawKey, Key;
    public readonly MongoJson Value;

    public MongoJsonField(string rawKey, string key, MongoJson value)
    {
        RawKey = rawKey;
        Key = key;
        Value = value;
    }
}

/// <summary>
/// 保序的 JSON（网页版 drivers/mongodb/ordered.ts）：解析成语法树，对象的字段顺序、数字与字符串的原文都不变，再按缩进打印。
/// 整篇文档、校验规则、集合选项都用它：JObj 把数字读成 double（1.0 会变成 1、超过 2^53 的整数丢精度），而 Extended JSON relaxed
/// 按数字原文区分 int32 / int64 / double，格式化与回写都不能改动原文。只认标准 JSON（$oid、$date、$numberLong 等包装照常是对象）。
/// </summary>
internal sealed class MongoJson
{
    public enum Kind { Object, Array, String, Number, Literal }

    public readonly Kind Type;
    /// <summary>字符串（带引号）、数字、true / false / null 的原文</summary>
    public readonly string Raw;
    public readonly List<MongoJsonField> Fields;
    public readonly List<MongoJson> Items;

    private static readonly List<MongoJsonField> NoFields = new();
    private static readonly List<MongoJson> NoItems = new();

    private MongoJson(Kind type, string raw, List<MongoJsonField>? fields, List<MongoJson>? items)
    {
        Type = type;
        Raw = raw;
        Fields = fields ?? NoFields;
        Items = items ?? NoItems;
    }

    public static MongoJson Obj(IEnumerable<MongoJsonField>? fields = null) => new(Kind.Object, "", fields == null ? new List<MongoJsonField>() : fields.ToList(), null);
    public static MongoJson Arr(IEnumerable<MongoJson>? items = null) => new(Kind.Array, "", null, items == null ? new List<MongoJson>() : items.ToList());
    public static MongoJson Str(string value) => new(Kind.String, Quote(value), null, null);
    public static MongoJson Num(string raw) => new(Kind.Number, raw, null, null);
    public static MongoJson Lit(string raw) => new(Kind.Literal, raw, null, null);

    /// <summary>对象追加一个字段（组装用），返回自己</summary>
    public MongoJson Add(string key, MongoJson value)
    {
        Fields.Add(new MongoJsonField(Quote(key), key, value));
        return this;
    }

    /// <summary>单个字段的包装对象，例如 {"$oid": "…"}</summary>
    public static MongoJson Wrap(string key, MongoJson value) => Obj().Add(key, value);

    public bool IsObject => Type == Kind.Object;

    /// <summary>顶层字段（对象时）；没有返回 null</summary>
    public MongoJson? Field(string key) => Type == Kind.Object ? Fields.FirstOrDefault(f => f.Key == key)?.Value : null;

    /// <summary>去掉某个字段后的对象（复制为新文档时去掉 _id）</summary>
    public MongoJson Without(string key) => Type == Kind.Object ? Obj(Fields.Where(f => f.Key != key)) : this;

    // ================= 解析 =================

    /// <summary>解析标准 JSON；不合法时抛 MongoJsonError（带行列）</summary>
    public static MongoJson Parse(string text) => new Parser(text).Run();

    private sealed class Parser
    {
        private static readonly string[] Literals = { "true", "false", "null" };
        private readonly string s;
        private int i;

        public Parser(string s) { this.s = s; }

        public MongoJson Run()
        {
            var v = Value(0);
            Ws();
            if (i < s.Length) throw Fail(L.T("client.mongo.json_err.trailing"));
            return v;
        }

        private MongoJsonError Fail(string message) => new(message, s, i);
        private MongoJsonError FailAt(string message, int pos) => new(message, s, pos);

        private void Ws()
        {
            while (i < s.Length && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r')) i++;
        }

        private MongoJson Value(int depth)
        {
            if (depth > 200) throw Fail(L.T("client.mongo.json_err.deep"));
            Ws();
            if (i >= s.Length) throw Fail(L.T("client.mongo.json_err.incomplete"));
            var c = s[i];
            if (c == '{') return ReadObject(depth);
            if (c == '[') return ReadArray(depth);
            if (c == '"') return new MongoJson(Kind.String, ReadString(), null, null);
            foreach (var lit in Literals)
            {
                if (string.CompareOrdinal(s, i, lit, 0, lit.Length) != 0) continue;
                i += lit.Length;
                return Lit(lit);
            }
            var start = i;
            if (ReadNumber()) return Num(s.Substring(start, i - start));
            throw Fail(L.T("client.mongo.json_err.value"));
        }

        private MongoJson ReadObject(int depth)
        {
            i++;
            var fields = new List<MongoJsonField>();
            Ws();
            if (i < s.Length && s[i] == '}')
            {
                i++;
                return Obj(fields);
            }
            while (true)
            {
                Ws();
                if (i >= s.Length) throw Fail(L.T("client.mongo.json_err.incomplete"));
                if (s[i] != '"') throw Fail(L.T("client.mongo.json_err.key"));
                var raw = ReadString();
                Ws();
                if (i >= s.Length) throw Fail(L.T("client.mongo.json_err.incomplete"));
                if (s[i] != ':') throw Fail(L.T("client.mongo.json_err.colon"));
                i++;
                var v = Value(depth + 1);
                fields.Add(new MongoJsonField(raw, Unquote(raw), v));
                Ws();
                if (i < s.Length && s[i] == ',')
                {
                    i++;
                    continue;
                }
                if (i < s.Length && s[i] == '}')
                {
                    i++;
                    return Obj(fields);
                }
                throw Fail(i >= s.Length ? L.T("client.mongo.json_err.incomplete") : L.T("client.mongo.json_err.object_sep"));
            }
        }

        private MongoJson ReadArray(int depth)
        {
            i++;
            var items = new List<MongoJson>();
            Ws();
            if (i < s.Length && s[i] == ']')
            {
                i++;
                return Arr(items);
            }
            while (true)
            {
                items.Add(Value(depth + 1));
                Ws();
                if (i < s.Length && s[i] == ',')
                {
                    i++;
                    continue;
                }
                if (i < s.Length && s[i] == ']')
                {
                    i++;
                    return Arr(items);
                }
                throw Fail(i >= s.Length ? L.T("client.mongo.json_err.incomplete") : L.T("client.mongo.json_err.array_sep"));
            }
        }

        /// <summary>字符串（返回带引号的原文）：没结束时指向开头的引号，控制字符与错误的转义指向出错的字符</summary>
        private string ReadString()
        {
            var start = i;
            var p = i + 1;
            while (true)
            {
                if (p >= s.Length) throw FailAt(L.T("client.mongo.json_err.string"), start);
                var c = s[p];
                if (c == '"')
                {
                    i = p + 1;
                    return s.Substring(start, i - start);
                }
                if (c < 0x20) throw FailAt(L.T("client.mongo.json_err.string"), p);
                if (c != '\\')
                {
                    p++;
                    continue;
                }
                if (p + 1 >= s.Length) throw FailAt(L.T("client.mongo.json_err.string"), start);
                var e = s[p + 1];
                if (e is '"' or '\\' or '/' or 'b' or 'f' or 'n' or 'r' or 't')
                {
                    p += 2;
                    continue;
                }
                if (e == 'u' && p + 5 < s.Length && IsHex(s[p + 2]) && IsHex(s[p + 3]) && IsHex(s[p + 4]) && IsHex(s[p + 5]))
                {
                    p += 6;
                    continue;
                }
                throw FailAt(L.T("client.mongo.json_err.string"), p);
            }
        }

        /// <summary>-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?；不是数字时返回 false、位置不动</summary>
        private bool ReadNumber()
        {
            var p = i;
            if (p < s.Length && s[p] == '-') p++;
            if (p >= s.Length || !IsDigit(s[p])) return false;
            if (s[p] == '0') p++;
            else
                while (p < s.Length && IsDigit(s[p])) p++;
            if (p + 1 < s.Length && s[p] == '.' && IsDigit(s[p + 1]))
            {
                p += 2;
                while (p < s.Length && IsDigit(s[p])) p++;
            }
            if (p < s.Length && (s[p] == 'e' || s[p] == 'E'))
            {
                var q = p + 1;
                if (q < s.Length && (s[q] == '+' || s[q] == '-')) q++;
                if (q < s.Length && IsDigit(s[q]))
                {
                    while (q < s.Length && IsDigit(s[q])) q++;
                    p = q;
                }
            }
            i = p;
            return true;
        }
    }

    private static bool IsDigit(char c) => c >= '0' && c <= '9';
    private static bool IsHex(char c) => IsDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F');

    /// <summary>是不是一个完整的 JSON 数字</summary>
    public static bool IsJsonNumber(string s)
    {
        if (s.Length == 0) return false;
        try
        {
            var n = Parse(s);
            return n.Type == Kind.Number;
        }
        catch (MongoJsonError) { return false; }
    }

    // ================= 打印 =================

    /// <summary>按缩进打印（indent 为空串时紧凑，与 JSON.stringify 不带空格的写法相同）；短的标量数组写在一行</summary>
    public string Print(string indent = "  ")
    {
        var sb = new StringBuilder(256);
        Write(sb, this, indent, 0);
        return sb.ToString();
    }

    private static void Write(StringBuilder sb, MongoJson n, string indent, int level)
    {
        switch (n.Type)
        {
            case Kind.Object:
                if (n.Fields.Count == 0)
                {
                    sb.Append("{}");
                    return;
                }
                sb.Append('{');
                for (var k = 0; k < n.Fields.Count; k++)
                {
                    if (k > 0) sb.Append(',');
                    Pad(sb, indent, level + 1);
                    sb.Append(n.Fields[k].RawKey).Append(indent.Length > 0 ? ": " : ":");
                    Write(sb, n.Fields[k].Value, indent, level + 1);
                }
                Pad(sb, indent, level);
                sb.Append('}');
                return;
            case Kind.Array:
                if (n.Items.Count == 0)
                {
                    sb.Append("[]");
                    return;
                }
                if (indent.Length > 0 && n.Items.All(x => x.Type is not (Kind.Object or Kind.Array)))
                {
                    var flat = "[" + string.Join(", ", n.Items.Select(x => x.Raw)) + "]";
                    if (flat.Length <= 60)
                    {
                        sb.Append(flat);
                        return;
                    }
                }
                sb.Append('[');
                for (var k = 0; k < n.Items.Count; k++)
                {
                    if (k > 0) sb.Append(',');
                    Pad(sb, indent, level + 1);
                    Write(sb, n.Items[k], indent, level + 1);
                }
                Pad(sb, indent, level);
                sb.Append(']');
                return;
            default:
                sb.Append(n.Raw);
                return;
        }
    }

    private static void Pad(StringBuilder sb, string indent, int level)
    {
        if (indent.Length == 0) return;
        sb.Append('\n');
        for (var k = 0; k < level; k++) sb.Append(indent);
    }

    /// <summary>写在一行、带空格（表格单元格里用）：{"age": 1, "name": -1}</summary>
    public string Inline()
    {
        var sb = new StringBuilder(64);
        WriteInline(sb, this);
        return sb.ToString();
    }

    private static void WriteInline(StringBuilder sb, MongoJson n)
    {
        switch (n.Type)
        {
            case Kind.Object:
                sb.Append('{');
                for (var k = 0; k < n.Fields.Count; k++)
                {
                    if (k > 0) sb.Append(", ");
                    sb.Append(n.Fields[k].RawKey).Append(": ");
                    WriteInline(sb, n.Fields[k].Value);
                }
                sb.Append('}');
                return;
            case Kind.Array:
                sb.Append('[');
                for (var k = 0; k < n.Items.Count; k++)
                {
                    if (k > 0) sb.Append(", ");
                    WriteInline(sb, n.Items[k]);
                }
                sb.Append(']');
                return;
            default:
                sb.Append(n.Raw);
                return;
        }
    }

    // ================= 与 JObj / 单元格互转 =================

    /// <summary>
    /// 转成 JObj 等（请求体用）：数字变成 double，与网页版 JSON.parse 一致（1.0 写回成 1、超过 2^53 的整数丢精度）；
    /// 要原样保留数字时请直接传 JSON 原文（文档编辑的 args.doc / args.old、管理动作 raw 字段）。
    /// </summary>
    public object? ToValue()
    {
        switch (Type)
        {
            case Kind.Object:
            {
                var o = new JObj();
                foreach (var f in Fields) o[f.Key] = f.Value.ToValue();
                return o;
            }
            case Kind.Array: return new JArr(Items.Select(x => x.ToValue()));
            case Kind.String: return Unquote(Raw);
            case Kind.Number: return double.TryParse(Raw, NumberStyles.Float, CultureInfo.InvariantCulture, out var d) ? d : Raw;
            default: return Raw == "true" ? true : Raw == "false" ? false : null;
        }
    }

    /// <summary>JObj 等（核心解析出的 JSON）→ 语法树；数字按往返精确的最短写法（与 JavaScript 的数字转文本相同）</summary>
    public static MongoJson FromValue(object? v)
    {
        switch (v)
        {
            case null: return Lit("null");
            case bool b: return Lit(b ? "true" : "false");
            case double d: return double.IsNaN(d) || double.IsInfinity(d) ? Lit("null") : Num(NumberText(d));
            case string s: return Str(s);
            case JObj o: return Obj(o.Select(kv => new MongoJsonField(Quote(kv.Key), kv.Key, FromValue(kv.Value))));
            case JArr a: return Arr(a.Select(FromValue));
            default: return FromValue(Json.Normalize(v));
        }
    }

    /// <summary>
    /// 顶层值按单元格编码的整篇文档（GET /sessions/{sid}/document、表格行）→ Lemi 文档 JSON（Extended JSON v2 relaxed，
    /// 写法与服务端 /data/cell 取整篇时相同，docs/drivers/mongodb.md §4）。没有这个字段（$none）的跳过；被截断的值抛异常。
    /// </summary>
    public static MongoJson FromCells(JObj doc)
    {
        var o = Obj();
        foreach (var kv in doc)
        {
            if (kv.Value is JObj c && c.Has("$none")) continue;
            o.Fields.Add(new MongoJsonField(Quote(kv.Key), kv.Key, FromCell(kv.Value)));
        }
        return o;
    }

    /// <summary>一个单元格 → Lemi 文档 JSON 的值</summary>
    public static MongoJson FromCell(object? v)
    {
        if (v is not JObj o) return FromValue(v);
        if (o.Has("$json")) return FromValue(o["$json"]);
        if (o["$ext"] is string type) return FromExt(type, o.Str("v"));
        if (o["$bin"] is string b64)
        {
            if (o.Has("len") && Base64Length(b64) < o.Long("len")) throw new InvalidOperationException(L.T("win.mongo.doc.truncated"));
            return Binary(b64, "00");
        }
        if (o.Has("$trunc")) throw new InvalidOperationException(L.T("win.mongo.doc.truncated"));
        if (o["$hex"] is string hex && HexBytes(hex) is { } bytes) return Binary(Convert.ToBase64String(bytes), "00");
        return FromValue(o);
    }

    private static MongoJson FromExt(string type, string v)
    {
        switch (type)
        {
            case "Int32":
                return IsJsonNumber(v) ? Num(v) : Wrap("$numberInt", Str(v));
            case "Int64":
                return Wrap("$numberLong", Str(v));
            case "Double":
                // 有限且带小数部分的写成 JSON 数，整数值与 NaN、±Infinity、-0 包装（同服务端 modeExact）
                if (IsJsonNumber(v) && double.TryParse(v, NumberStyles.Float, CultureInfo.InvariantCulture, out var d) && !double.IsInfinity(d) && Math.Floor(d) != d) return Num(v);
                return Wrap("$numberDouble", Str(v.IndexOfAny(new[] { '.', 'e', 'E', 'n', 'N' }) >= 0 ? v : v + ".0"));
            case "Decimal128":
                return Wrap("$numberDecimal", Str(v));
            case "ObjectId":
                return Wrap("$oid", Str(v));
            case "Date":
                return IsInteger(v) ? Wrap("$date", Wrap("$numberLong", Str(v))) : Wrap("$date", Str(v));
            case "UUID":
                return UuidBytes(v) is { } uuid ? Binary(Convert.ToBase64String(uuid), "04") : Wrap("$uuid", Str(v));
            case "MinKey":
                return Wrap("$minKey", Num("1"));
            case "MaxKey":
                return Wrap("$maxKey", Num("1"));
            case "Code":
                return Wrap("$code", Str(v));
        }
        // Timestamp、Binary、Regex：v 本身就是 Extended JSON 文本
        try
        {
            var n = Parse(v);
            if (n.IsObject) return n;
        }
        catch (MongoJsonError) { }
        return Wrap("$" + char.ToLowerInvariant(type[0]) + type.Substring(1), Str(v));
    }

    private static MongoJson Binary(string base64, string subType) => Wrap("$binary", Obj().Add("base64", Str(base64)).Add("subType", Str(subType)));

    private static bool IsInteger(string s)
    {
        var start = s.StartsWith("-", StringComparison.Ordinal) ? 1 : 0;
        if (s.Length <= start) return false;
        for (var k = start; k < s.Length; k++)
            if (!IsDigit(s[k])) return false;
        return true;
    }

    private static long Base64Length(string b64)
    {
        var n = b64.TrimEnd('=').Length;
        return n * 3L / 4;
    }

    private static byte[]? UuidBytes(string text)
    {
        var hex = text.Replace("-", "");
        return hex.Length == 32 ? HexBytes(hex) : null;
    }

    private static byte[]? HexBytes(string hex)
    {
        if (hex.StartsWith("0x", StringComparison.OrdinalIgnoreCase)) hex = hex.Substring(2);
        if (hex.Length % 2 != 0) return null;
        var bytes = new byte[hex.Length / 2];
        for (var k = 0; k < bytes.Length; k++)
        {
            if (!byte.TryParse(hex.Substring(k * 2, 2), NumberStyles.HexNumber, CultureInfo.InvariantCulture, out var b)) return null;
            bytes[k] = b;
        }
        return bytes;
    }

    // ================= 文本 =================

    /// <summary>JSON 字符串（带引号；与 JSON.stringify 相同的转义，另把 U+2028 / U+2029 写成转义）</summary>
    public static string Quote(string s)
    {
        var sb = new StringBuilder(s.Length + 2);
        sb.Append('"');
        foreach (var c in s)
        {
            switch (c)
            {
                case '"': sb.Append("\\\""); break;
                case '\\': sb.Append("\\\\"); break;
                case '\n': sb.Append("\\n"); break;
                case '\r': sb.Append("\\r"); break;
                case '\t': sb.Append("\\t"); break;
                case '\b': sb.Append("\\b"); break;
                case '\f': sb.Append("\\f"); break;
                // 行分隔符、段分隔符在编辑器里看不见，写成转义
                case '\u2028': sb.Append("\\u2028"); break;
                case '\u2029': sb.Append("\\u2029"); break;
                default:
                    if (c < 0x20) sb.Append("\\u").Append(((int)c).ToString("x4", CultureInfo.InvariantCulture));
                    else sb.Append(c);
                    break;
            }
        }
        sb.Append('"');
        return sb.ToString();
    }

    /// <summary>带引号的 JSON 字符串原文 → 字符串（原文已经校验过）</summary>
    public static string Unquote(string raw)
    {
        if (raw.Length < 2) return raw;
        var sb = new StringBuilder(raw.Length);
        for (var k = 1; k < raw.Length - 1; k++)
        {
            var c = raw[k];
            if (c != '\\' || k + 1 >= raw.Length - 1)
            {
                sb.Append(c);
                continue;
            }
            var e = raw[++k];
            switch (e)
            {
                case 'b': sb.Append('\b'); break;
                case 'f': sb.Append('\f'); break;
                case 'n': sb.Append('\n'); break;
                case 'r': sb.Append('\r'); break;
                case 't': sb.Append('\t'); break;
                case 'u' when k + 4 < raw.Length && int.TryParse(raw.Substring(k + 1, 4), NumberStyles.HexNumber, CultureInfo.InvariantCulture, out var code):
                    sb.Append((char)code);
                    k += 4;
                    break;
                default: sb.Append(e); break;
            }
        }
        return sb.ToString();
    }

    /// <summary>
    /// double 的文本：往返精确的最短十进制，写法与 JavaScript 的 Number#toString 相同（1e21 起与 1e-7 以下用指数），
    /// 与服务端写出的原文一致（.NET Framework 的 "R" 格式在少数值上不是最短、也不保证往返，不用它）。
    /// </summary>
    public static string NumberText(double d)
    {
        if (double.IsNaN(d) || double.IsInfinity(d)) return "null";
        if (d == 0) return "0";
        string? e = null;
        for (var p = 15; p <= 17 && e == null; p++)
        {
            var s = d.ToString("E" + (p - 1), CultureInfo.InvariantCulture);
            if (double.TryParse(s, NumberStyles.Float, CultureInfo.InvariantCulture, out var back) && back == d) e = s;
        }
        e ??= d.ToString("E16", CultureInfo.InvariantCulture);
        var neg = e[0] == '-';
        if (neg) e = e.Substring(1);
        var ePos = e.IndexOf('E');
        var digits = e.Substring(0, ePos).Replace(".", "").TrimEnd('0');
        if (digits.Length == 0) digits = "0";
        var exp = int.Parse(e.Substring(ePos + 1), NumberStyles.AllowLeadingSign, CultureInfo.InvariantCulture);
        var k = digits.Length;
        var n = exp + 1;
        string r;
        if (k <= n && n <= 21) r = digits + new string('0', n - k);
        else if (0 < n && n <= 21) r = digits.Substring(0, n) + "." + digits.Substring(n);
        else if (-6 < n && n <= 0) r = "0." + new string('0', -n) + digits;
        else
        {
            var x = n - 1;
            r = digits.Substring(0, 1) + (k > 1 ? "." + digits.Substring(1) : "") + "e" + (x >= 0 ? "+" : "-") + Math.Abs(x).ToString(CultureInfo.InvariantCulture);
        }
        return neg ? "-" + r : r;
    }
}

/// <summary>单元格的显示文本（网页版 modules/grid/model.ts 的 displayText）：结构页的示例值、文档编辑器标题里的 _id</summary>
internal static class MongoCells
{
    private static readonly HashSet<string> NumericExt = new(StringComparer.Ordinal) { "Int32", "Int64", "Double", "Decimal128" };

    public static string Display(object? v)
    {
        switch (v)
        {
            case null: return "NULL";
            case string s:
                if (s.Length > 300) s = s.Substring(0, 300);
                return s.Replace("\r\n", " ↵ ").Replace("\n", " ↵ ").Replace("\r", " ↵ ").Replace("\t", " ");
            case bool b: return b ? "true" : "false";
            case double d: return MongoJson.NumberText(d);
            case JObj o:
                if (o["$bin"] is string b64)
                {
                    var bytes = Bytes(b64);
                    var len = o.Long("len", bytes.Length);
                    var shown = bytes.Take(16).Select(x => x.ToString("X2", CultureInfo.InvariantCulture));
                    return "0x" + string.Concat(shown) + (len > 16 ? "… (" + len.ToString(CultureInfo.InvariantCulture) + " B)" : "");
                }
                if (o["$trunc"] is string t) return Cut(t).Replace("\r\n", " ↵ ").Replace("\n", " ↵ ") + "…";
                if (o.Has("$default")) return "DEFAULT";
                if (o["$hex"] is string hex) return "0x" + (hex.StartsWith("0x", StringComparison.OrdinalIgnoreCase) ? hex.Substring(2) : hex).ToUpperInvariant();
                if (o.Has("$json")) return Clip(MongoJson.FromValue(o["$json"]).Print(""));
                if (o["$ext"] is string type) return ExtText(type, o.Str("v"));
                if (o.Has("$none")) return "";
                return Clip(MongoJson.FromValue(o).Print(""));
            default: return Clip(Json.AsString(v));
        }
    }

    /// <summary>特殊类型：类型("文本")；数值类只显示数字；MinKey / MaxKey 为 MinKey()</summary>
    public static string ExtText(string type, string v)
    {
        if (type is "MinKey" or "MaxKey") return type + "()";
        if (NumericExt.Contains(type)) return v;
        return type + "(" + MongoJson.Quote(v) + ")";
    }

    private static string Cut(string s) => s.Length > 300 ? s.Substring(0, 300) : s;
    private static string Clip(string s) => s.Length > 300 ? s.Substring(0, 300) + "…" : s;

    private static byte[] Bytes(string b64)
    {
        try { return Convert.FromBase64String(b64); }
        catch { return Array.Empty<byte>(); }
    }
}
