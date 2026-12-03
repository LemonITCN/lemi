using System.Collections;
using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>
/// JSON 对象：保持键的插入顺序（回写给核心的表单、设置原样保序）。值只有六种：null、bool、double、string、JObj、JArr。
/// 取值用带默认值的类型化读取，协议里缺字段、类型不符都不抛异常（服务端比客户端新时会多出不认识的字段）。
/// </summary>
internal sealed class JObj : IEnumerable<KeyValuePair<string, object?>>
{
    private readonly List<string> keys = new();
    private readonly Dictionary<string, object?> map = new(StringComparer.Ordinal);

    public JObj() { }

    public int Count => keys.Count;
    public IReadOnlyList<string> Keys => keys;

    public object? this[string k]
    {
        get => map.TryGetValue(k, out var v) ? v : null;
        set
        {
            if (!map.ContainsKey(k)) keys.Add(k);
            map[k] = Json.Normalize(value);
        }
    }

    public bool Has(string k) => map.ContainsKey(k);

    public bool Remove(string k)
    {
        if (!map.Remove(k)) return false;
        keys.Remove(k);
        return true;
    }

    public JObj Set(string k, object? v)
    {
        this[k] = v;
        return this;
    }

    /// <summary>值不为 null / 空串时才写入（组装可选参数用）</summary>
    public JObj SetIf(string k, object? v)
    {
        if (v == null || v is string s && s.Length == 0) return this;
        this[k] = v;
        return this;
    }

    public string Str(string k, string def = "") => Json.AsString(this[k], def);
    public double Num(string k, double def = 0) => Json.AsNumber(this[k], def);
    public long Long(string k, long def = 0) => (long)Math.Round(Json.AsNumber(this[k], def));
    public int Int(string k, int def = 0) => (int)Math.Max(int.MinValue, Math.Min(int.MaxValue, Math.Round(Json.AsNumber(this[k], def))));
    public bool Bool(string k, bool def = false) => Json.AsBool(this[k], def);
    public JObj? Obj(string k) => this[k] as JObj;
    public JArr? Arr(string k) => this[k] as JArr;
    public JObj ObjOrEmpty(string k) => this[k] as JObj ?? new JObj();
    public JArr ArrOrEmpty(string k) => this[k] as JArr ?? new JArr();
    public List<string> Strs(string k) => (this[k] as JArr)?.Strs() ?? new List<string>();

    /// <summary>深拷贝</summary>
    public JObj Clone() => (JObj)Json.Clone(this)!;

    public IEnumerator<KeyValuePair<string, object?>> GetEnumerator()
    {
        foreach (var k in keys) yield return new KeyValuePair<string, object?>(k, map[k]);
    }

    IEnumerator IEnumerable.GetEnumerator() => GetEnumerator();

    public override string ToString() => Json.Stringify(this);
}

/// <summary>JSON 数组</summary>
internal sealed class JArr : List<object?>
{
    public JArr() { }
    public JArr(IEnumerable<object?> items) : base(items.Select(Json.Normalize)) { }

    public List<string> Strs() => this.Select(x => Json.AsString(x, "")).ToList();
    public IEnumerable<JObj> Objs() => this.OfType<JObj>();

    public JArr Push(object? v)
    {
        Add(Json.Normalize(v));
        return this;
    }

    public override string ToString() => Json.Stringify(this);
}

/// <summary>NDJSON 协议用的 JSON 解析与生成（自写：.NET Framework 没有快速的内置实现，结果集一条消息可能几 MB）。</summary>
internal static class Json
{
    /// <summary>快速构造对象：J.O("a", 1, "b", "x")</summary>
    public static JObj O(params object?[] kv)
    {
        var o = new JObj();
        for (var i = 0; i + 1 < kv.Length; i += 2) o[(string)kv[i]!] = kv[i + 1];
        return o;
    }

    public static JArr A(params object?[] items) => new(items);

    public static JArr A<T>(IEnumerable<T> items) => new(items.Cast<object?>());

    // 单个字符串 / 对象 / 数组也只算一个元素：没有这三个重载时它们会走上面的 IEnumerable 重载，
    // 字符串被拆成一个个字符、对象被拆成键值对、数组被摊平一层
    public static JArr A(string item) => new(new object?[] { item });

    public static JArr A(JObj item) => new(new object?[] { item });

    public static JArr A(JArr item) => new(new object?[] { item });

    /// <summary>把常见 .NET 值统一成 JSON 的六种值</summary>
    public static object? Normalize(object? v)
    {
        switch (v)
        {
            case null: return null;
            case string or bool or double or JObj or JArr: return v;
            case int i: return (double)i;
            case long l: return (double)l;
            case float f: return (double)f;
            case decimal d: return (double)d;
            case short s: return (double)s;
            case byte b: return (double)b;
            case uint ui: return (double)ui;
            case ulong ul: return (double)ul;
            case Enum e: return e.ToString();
            case IDictionary<string, object?> dict:
            {
                var o = new JObj();
                foreach (var kv in dict) o[kv.Key] = kv.Value;
                return o;
            }
            case IDictionary<string, string> sdict:
            {
                var o = new JObj();
                foreach (var kv in sdict) o[kv.Key] = kv.Value;
                return o;
            }
            case IEnumerable<string> strs: return new JArr(strs.Cast<object?>());
            case IEnumerable e2 when v is not string:
            {
                var a = new JArr();
                foreach (var x in e2) a.Add(Normalize(x));
                return a;
            }
            default: return v.ToString();
        }
    }

    public static string AsString(object? v, string def = "") => v switch
    {
        null => def,
        string s => s,
        bool b => b ? "true" : "false",
        double d => FormatNumber(d),
        _ => Stringify(v),
    };

    public static double AsNumber(object? v, double def = 0) => v switch
    {
        double d => d,
        bool b => b ? 1 : 0,
        string s when double.TryParse(s, NumberStyles.Float, CultureInfo.InvariantCulture, out var d2) => d2,
        _ => def,
    };

    public static bool AsBool(object? v, bool def = false) => v switch
    {
        bool b => b,
        double d => d != 0,
        string s => s == "true" || s == "1",
        _ => def,
    };

    public static object? Clone(object? v) => v switch
    {
        JObj o => CloneObj(o),
        JArr a => new JArr(a.Select(Clone)),
        _ => v,
    };

    private static JObj CloneObj(JObj o)
    {
        var r = new JObj();
        foreach (var kv in o) r[kv.Key] = Clone(kv.Value);
        return r;
    }

    public static bool DeepEquals(object? a, object? b)
    {
        if (a == null || b == null) return a == null && b == null;
        switch (a)
        {
            case string s: return b is string t && s == t;
            case double d: return b is double e && d.Equals(e);
            case bool x: return b is bool y && x == y;
            case JArr aa:
                if (b is not JArr bb || aa.Count != bb.Count) return false;
                for (var i = 0; i < aa.Count; i++) if (!DeepEquals(aa[i], bb[i])) return false;
                return true;
            case JObj oa:
                if (b is not JObj ob || oa.Count != ob.Count) return false;
                foreach (var kv in oa)
                {
                    if (!ob.Has(kv.Key) || !DeepEquals(kv.Value, ob[kv.Key])) return false;
                }
                return true;
        }
        return Equals(a, b);
    }

    // ---------- 生成 ----------

    public static string FormatNumber(double d)
    {
        if (double.IsNaN(d) || double.IsInfinity(d)) return "null";
        if (Math.Abs(d) < 1e15 && Math.Floor(d) == d) return ((long)d).ToString(CultureInfo.InvariantCulture);
        return d.ToString("R", CultureInfo.InvariantCulture);
    }

    public static string Stringify(object? v)
    {
        var sb = new StringBuilder(256);
        Write(sb, Normalize(v));
        return sb.ToString();
    }

    /// <summary>带缩进的 JSON（值面板、复制用）</summary>
    public static string Pretty(object? v)
    {
        var sb = new StringBuilder(256);
        WritePretty(sb, Normalize(v), 0);
        return sb.ToString();
    }

    private static void Write(StringBuilder sb, object? v)
    {
        switch (v)
        {
            case null: sb.Append("null"); break;
            case bool b: sb.Append(b ? "true" : "false"); break;
            case double d: sb.Append(FormatNumber(d)); break;
            case string s: WriteString(sb, s); break;
            case JObj o:
            {
                sb.Append('{');
                var first = true;
                foreach (var kv in o)
                {
                    if (!first) sb.Append(',');
                    first = false;
                    WriteString(sb, kv.Key);
                    sb.Append(':');
                    Write(sb, kv.Value);
                }
                sb.Append('}');
                break;
            }
            case JArr a:
            {
                sb.Append('[');
                for (var i = 0; i < a.Count; i++)
                {
                    if (i > 0) sb.Append(',');
                    Write(sb, a[i]);
                }
                sb.Append(']');
                break;
            }
            default: Write(sb, Normalize(v)); break;
        }
    }

    private static void WritePretty(StringBuilder sb, object? v, int indent)
    {
        switch (v)
        {
            case JObj o when o.Count > 0:
            {
                sb.Append("{\n");
                var i = 0;
                foreach (var kv in o)
                {
                    sb.Append(' ', (indent + 1) * 2);
                    WriteString(sb, kv.Key);
                    sb.Append(": ");
                    WritePretty(sb, kv.Value, indent + 1);
                    if (++i < o.Count) sb.Append(',');
                    sb.Append('\n');
                }
                sb.Append(' ', indent * 2).Append('}');
                break;
            }
            case JArr a when a.Count > 0:
            {
                sb.Append("[\n");
                for (var i = 0; i < a.Count; i++)
                {
                    sb.Append(' ', (indent + 1) * 2);
                    WritePretty(sb, a[i], indent + 1);
                    if (i < a.Count - 1) sb.Append(',');
                    sb.Append('\n');
                }
                sb.Append(' ', indent * 2).Append(']');
                break;
            }
            default: Write(sb, v); break;
        }
    }

    private static void WriteString(StringBuilder sb, string s)
    {
        sb.Append('"');
        var start = 0;
        for (var i = 0; i < s.Length; i++)
        {
            var c = s[i];
            string? esc = c switch
            {
                '"' => "\\\"",
                '\\' => "\\\\",
                '\n' => "\\n",
                '\r' => "\\r",
                '\t' => "\\t",
                '\b' => "\\b",
                '\f' => "\\f",
                _ when c == (char)0x2028 => "\\u2028",
                _ when c == (char)0x2029 => "\\u2029",
                _ => c < 0x20 ? "\\u" + ((int)c).ToString("x4", CultureInfo.InvariantCulture) : null,
            };
            if (esc == null) continue;
            if (i > start) sb.Append(s, start, i - start);
            sb.Append(esc);
            start = i + 1;
        }
        if (start < s.Length) sb.Append(s, start, s.Length - start);
        sb.Append('"');
    }

    // ---------- 解析 ----------

    public static object? Parse(string s)
    {
        var p = new Parser(s);
        p.SkipWs();
        var v = p.Value(0);
        p.SkipWs();
        if (p.Pos != s.Length) throw new JsonFormatException(p.Pos, "trailing");
        return v;
    }

    public static bool TryParse(string s, out object? v)
    {
        try
        {
            v = Parse(s);
            return true;
        }
        catch
        {
            v = null;
            return false;
        }
    }

    private sealed class Parser
    {
        private readonly string s;
        public int Pos;
        private StringBuilder? sb;

        public Parser(string s) { this.s = s; }

        public void SkipWs()
        {
            while (Pos < s.Length)
            {
                var c = s[Pos];
                if (c == ' ' || c == '\t' || c == '\n' || c == '\r') Pos++;
                else break;
            }
        }

        private JsonFormatException Err(string reason, string arg = "") => new(Pos, reason, arg);

        public object? Value(int depth)
        {
            if (depth > 512) throw Err("depth");
            if (Pos >= s.Length) throw Err("eof");
            var c = s[Pos];
            switch (c)
            {
                case '{': return Object(depth);
                case '[': return Array(depth);
                case '"': return String();
                case 't': Expect("true"); return true;
                case 'f': Expect("false"); return false;
                case 'n': Expect("null"); return null;
                default:
                    if (c == '-' || (c >= '0' && c <= '9')) return Number();
                    throw Err("char", c.ToString());
            }
        }

        private void Expect(string word)
        {
            if (string.CompareOrdinal(s, Pos, word, 0, word.Length) != 0) throw Err("expected", word);
            Pos += word.Length;
        }

        private JObj Object(int depth)
        {
            Pos++;
            var o = new JObj();
            SkipWs();
            if (Pos < s.Length && s[Pos] == '}')
            {
                Pos++;
                return o;
            }
            while (true)
            {
                SkipWs();
                if (Pos >= s.Length || s[Pos] != '"') throw Err("key");
                var k = String();
                SkipWs();
                if (Pos >= s.Length || s[Pos] != ':') throw Err("colon");
                Pos++;
                SkipWs();
                o[k] = Value(depth + 1);
                SkipWs();
                if (Pos >= s.Length) throw Err("object_end");
                var c = s[Pos++];
                if (c == ',') continue;
                if (c == '}') return o;
                throw Err("comma_brace");
            }
        }

        private JArr Array(int depth)
        {
            Pos++;
            var a = new JArr();
            SkipWs();
            if (Pos < s.Length && s[Pos] == ']')
            {
                Pos++;
                return a;
            }
            while (true)
            {
                SkipWs();
                a.Add(Value(depth + 1));
                SkipWs();
                if (Pos >= s.Length) throw Err("array_end");
                var c = s[Pos++];
                if (c == ',') continue;
                if (c == ']') return a;
                throw Err("comma_bracket");
            }
        }

        private string String()
        {
            Pos++;
            var start = Pos;
            while (Pos < s.Length)
            {
                var c = s[Pos];
                if (c == '"')
                {
                    var r = s.Substring(start, Pos - start);
                    Pos++;
                    return r;
                }
                if (c == '\\') break;
                Pos++;
            }
            sb ??= new StringBuilder();
            sb.Clear();
            sb.Append(s, start, Pos - start);
            while (Pos < s.Length)
            {
                var c = s[Pos++];
                if (c == '"') return sb.ToString();
                if (c != '\\')
                {
                    sb.Append(c);
                    continue;
                }
                if (Pos >= s.Length) break;
                var e = s[Pos++];
                switch (e)
                {
                    case '"': sb.Append('"'); break;
                    case '\\': sb.Append('\\'); break;
                    case '/': sb.Append('/'); break;
                    case 'b': sb.Append('\b'); break;
                    case 'f': sb.Append('\f'); break;
                    case 'n': sb.Append('\n'); break;
                    case 'r': sb.Append('\r'); break;
                    case 't': sb.Append('\t'); break;
                    case 'u':
                        if (Pos + 4 > s.Length) throw Err("unicode");
                        sb.Append((char)int.Parse(s.Substring(Pos, 4), NumberStyles.HexNumber, CultureInfo.InvariantCulture));
                        Pos += 4;
                        break;
                    default: throw Err("escape", e.ToString());
                }
            }
            throw Err("string_end");
        }

        private double Number()
        {
            var start = Pos;
            if (s[Pos] == '-') Pos++;
            while (Pos < s.Length)
            {
                var c = s[Pos];
                if ((c >= '0' && c <= '9') || c == '.' || c == 'e' || c == 'E' || c == '+' || c == '-') Pos++;
                else break;
            }
            if (!double.TryParse(s.Substring(start, Pos - start), NumberStyles.Float, CultureInfo.InvariantCulture, out var d)) throw Err("number");
            return d;
        }
    }
}

/// <summary>
/// JSON 解析错误：Position 是出错处的字符下标，Reason 是原因（文案键 win.json.err.&lt;原因&gt;）。消息按界面语言给出，
/// 用到时才取文案（TryParse 丢掉的异常不取）；界面文案还没载入时（核心握手前）是键名
/// </summary>
internal sealed class JsonFormatException : FormatException
{
    public int Position { get; }
    public string Reason { get; }
    private readonly string arg;
    private string? message;

    public JsonFormatException(int position, string reason, string arg = "")
    {
        Position = position;
        Reason = reason;
        this.arg = arg;
    }

    public override string Message => message ??= L.T("win.json.error", "pos", Position, "reason", L.T("win.json.err." + Reason, "arg", arg));
}
