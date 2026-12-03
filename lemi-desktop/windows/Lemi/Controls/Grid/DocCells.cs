using System.Globalization;
using System.Text;
using System.Text.RegularExpressions;

namespace Lemi;

/// <summary>
/// 非关系库的单元格扩展编码（docs/drivers.md §4）：{"$json": 任意}、{"$ext": 类型, "v": 文本}、{"$none": true}。
/// 判断、显示与编辑文本、还原成普通 JSON（控制台的 JSON / 树视图、复制为 JSON、整篇文档）、特殊类型的校验、
/// 粘贴时保持类型，以及表格页「按此值筛选」的条件与合并。规则同网页版 lib/cells.ts 与 modules/grid/model.ts，
/// 显示文本同核心 grid.DisplayText（三端一致）。
/// </summary>
internal static class DocCells
{
    /// <summary>数值类特殊类型（表格里右对齐）</summary>
    public static readonly HashSet<string> NumericExt = new(StringComparer.Ordinal) { "Int32", "Int64", "Double", "Decimal128" };

    public static bool IsJson(object? v) => v is JObj o && o.Has("$json");
    public static bool IsExt(object? v) => v is JObj o && o["$ext"] is string;
    public static bool IsNone(object? v) => v is JObj o && o.Has("$none");

    /// <summary>数值单元格：$json 是数字，或数值类特殊类型</summary>
    public static bool IsNumeric(object? v) => v is JObj o && (o.Has("$json") && o["$json"] is double || o["$ext"] is string t && NumericExt.Contains(t));

    /// <summary>特殊类型的显示（同核心 extDisplay，接近 mongosh 的写法）</summary>
    public static string ExtDisplay(string type, string v) => type switch
    {
        "ObjectId" => "ObjectId('" + v + "')",
        "UUID" => "UUID('" + v + "')",
        "Timestamp" => "Timestamp(" + v + ")",
        "Binary" => "Binary(" + v + ")",
        "Code" => "Code(" + v + ")",
        "MinKey" or "MaxKey" => type,
        _ => v,
    };

    /// <summary>行内编辑框的初始文字：特殊类型只编辑 v，$json 编辑紧凑 JSON，没有的字段、DEFAULT、NULL 从空开始</summary>
    public static string EditText(object? v) => v switch
    {
        null => "",
        string s => s,
        JObj o when o.Has("$ext") => o.Str("v"),
        JObj o when o.Has("$json") => Json.Stringify(o["$json"]),
        JObj o when o.Has("$none") || o.Has("$default") => "",
        _ => GridModel.Plain(v),
    };

    /// <summary>特殊类型写成 MongoDB Extended JSON 的对象形式（JSON 视图、复制为 JSON 用）</summary>
    public static object? ExtJson(string type, string v)
    {
        switch (type)
        {
            case "ObjectId": return Json.O("$oid", v);
            case "Date": return Json.O("$date", v);
            case "Decimal128": return Json.O("$numberDecimal", v);
            case "Int64": return Json.O("$numberLong", v);
            case "Int32": return Json.O("$numberInt", v);
            case "Double": return Json.O("$numberDouble", v);
            case "MinKey": return Json.O("$minKey", 1);
            case "MaxKey": return Json.O("$maxKey", 1);
            case "Code": return Json.O("$code", v);
            case "UUID": return Json.O("$uuid", v);
        }
        // Timestamp、Binary、Regex 等的 v 本身就是 Extended JSON 文本
        if (Json.TryParse(v, out var parsed)) return parsed;
        return Json.O("$" + (type.Length > 0 ? char.ToLowerInvariant(type[0]) + type.Substring(1) : type), v);
    }

    /// <summary>
    /// 单元格还原成普通 JSON 值：$json 展开、$ext 写成 Extended JSON、$bin 写成 {"$binary": …}、截断的值取已有部分；
    /// $none 返回 false（文档里省略这个字段）。
    /// </summary>
    public static bool PlainJson(object? v, out object? value)
    {
        value = null;
        switch (v)
        {
            case null: return true;
            case JObj o when o.Has("$none"): return false;
            case JObj o when o.Has("$json"): value = Json.Clone(o["$json"]); return true;
            case JObj o when o["$ext"] is string t: value = ExtJson(t, o.Str("v")); return true;
            case JObj o when o["$trunc"] is string s: value = s; return true;
            case JObj o when o["$bin"] is string b64: value = Json.O("$binary", Json.O("base64", b64, "subType", "00")); return true;
            default: value = Json.Clone(v); return true;
        }
    }

    /// <summary>按列名把结果行还原成文档数组（控制台的 JSON / 树视图、复制为 JSON）</summary>
    public static JArr RowsToDocs(IReadOnlyList<string> names, IEnumerable<object?[]> rows)
    {
        var docs = new JArr();
        foreach (var r in rows)
        {
            var d = new JObj();
            for (var i = 0; i < names.Count; i++)
                if (PlainJson(i < r.Length ? r[i] : null, out var x)) d[names[i]] = x;
            docs.Add(d);
        }
        return docs;
    }

    /// <summary>整篇文档（GET /sessions/{sid}/document 的返回，顶层值按单元格编码）还原成普通 JSON</summary>
    public static object? CellsToDoc(object? doc)
    {
        if (doc is not JObj o || o.Has("$json") || o.Has("$ext")) return PlainJson(doc, out var v) ? v : null;
        var outDoc = new JObj();
        foreach (var kv in o)
            if (PlainJson(kv.Value, out var x)) outDoc[kv.Key] = x;
        return outDoc;
    }

    private static readonly Regex IsoRe = new(@"^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?)?(?:Z|[+-]\d{2}:?\d{2})?$");
    private static readonly Regex IntRe = new(@"^[+-]?\d+$");
    private static readonly Regex Int64Re = new(@"^[+-]?\d{1,19}$");
    private static readonly Regex NumRe = new(@"^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$");
    private static readonly Regex SpecialNumRe = new(@"^[+-]?(Infinity|NaN)$");
    private static readonly Regex ObjectIdRe = new(@"^[0-9a-fA-F]{24}$");
    private static readonly Regex UuidRe = new(@"^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$");

    /// <summary>编辑特殊类型的文本时的校验：通过返回空串，否则返回错误类别（文案键 grid.extErr.&lt;类别&gt;）</summary>
    public static string ValidateExt(string type, string text)
    {
        var s = text.Trim();
        switch (type)
        {
            case "Date":
                return IsoRe.IsMatch(s) && DateTime.TryParse(s.Replace(' ', 'T'), CultureInfo.InvariantCulture, DateTimeStyles.AdjustToUniversal, out _) ? "" : "date";
            case "Int32":
                return IntRe.IsMatch(s) && long.TryParse(s, NumberStyles.AllowLeadingSign, CultureInfo.InvariantCulture, out var n) && n >= int.MinValue && n <= int.MaxValue ? "" : "int";
            case "Int64":
                return Int64Re.IsMatch(s) ? "" : "int";
            case "Double":
            case "Decimal128":
                return NumRe.IsMatch(s) || SpecialNumRe.IsMatch(s) ? "" : "number";
            case "ObjectId":
                return ObjectIdRe.IsMatch(s) ? "" : "objectId";
            case "UUID":
                return UuidRe.IsMatch(s) ? "" : "uuid";
        }
        return "";
    }

    /// <summary>
    /// 粘贴进文档单元格的值：特殊类型只改 v、类型不变（不合法时返回 false，调用方跳过并计数），$json 按 JSON 解析，
    /// 其余（含没有的字段）按文字写入。
    /// </summary>
    public static bool PasteValue(object? cur, string text, out object? value)
    {
        value = text;
        if (cur is JObj o && o["$ext"] is string type)
        {
            if (ValidateExt(type, text).Length > 0) return false;
            value = Json.O("$ext", type, "v", text.Trim());
            return true;
        }
        if (IsJson(cur))
        {
            if (!Json.TryParse(text, out var parsed)) return false;
            value = Json.O("$json", parsed);
        }
        return true;
    }

    // ---------- 按此值筛选 ----------

    /// <summary>文档库：按此值筛选的过滤器 JSON；没有这个字段时为 {"字段": {"$exists": false}}</summary>
    public static string DocFilterFor(string name, object? v)
    {
        if (IsNone(v)) return Json.Stringify(Json.O(name, Json.O("$exists", false)));
        PlainJson(v, out var x);
        return Json.Stringify(Json.O(name, x));
    }

    private static readonly Regex EsSpecial = new(@"[+\-=&|><!(){}\[\]^""~*?:\\/\s]");

    /// <summary>搜索库：按此值筛选的 query string（字段:"值"）；空值或没有这个字段时为 !_exists_:字段</summary>
    public static string SearchFilterFor(string name, object? v)
    {
        var n = EsSpecial.Replace(name, m => "\\" + m.Value);
        if (v == null || IsNone(v)) return "!_exists_:" + n;
        var text = GridModel.Plain(v);
        var sb = new StringBuilder(text.Length + 2);
        foreach (var ch in text)
        {
            if (ch is '"' or '\\') sb.Append('\\');
            sb.Append(ch);
        }
        return n + ":\"" + sb + "\"";
    }

    /// <summary>
    /// 把「按此值筛选」得到的条件并进现有的筛选条件（网页版 mergeFilter）：关系库与搜索库的 query string 用 AND 连接；
    /// 文档库的过滤器字段不冲突时合并成一个对象，否则用 $and；搜索库现有条件是 Query DSL 时放进 bool.filter。现有条件不合法时用新条件代替。
    /// </summary>
    public static string MergeFilter(string model, string where, string cond)
    {
        var w = where.Trim();
        if (w.Length == 0) return cond;
        if (model == "document")
        {
            if (Json.TryParse(w, out var a) && Json.TryParse(cond, out var b) && a is JObj ao && b is JObj bo)
            {
                bool Ops(JObj o) => o.Keys.Any(k => k.StartsWith("$", StringComparison.Ordinal));
                if (!Ops(ao) && !Ops(bo) && !bo.Keys.Any(ao.Has))
                {
                    var merged = ao.Clone();
                    foreach (var kv in bo) merged[kv.Key] = kv.Value;
                    return Json.Stringify(merged);
                }
                return Json.Stringify(Json.O("$and", Json.A(ao, bo)));
            }
            return cond;
        }
        if (model == "search" && w.StartsWith("{", StringComparison.Ordinal))
        {
            if (!Json.TryParse(w, out var a)) return cond;
            var qs = Json.O("query_string", Json.O("query", cond));
            if (a is JObj ao && ao.Count == 1 && ao["query"] is JObj inner)
                return Json.Stringify(Json.O("query", Json.O("bool", Json.O("filter", Json.A(inner, qs)))));
            return Json.Stringify(Json.O("bool", Json.O("filter", Json.A(a, qs))));
        }
        return $"({w}) AND {cond}";
    }
}
