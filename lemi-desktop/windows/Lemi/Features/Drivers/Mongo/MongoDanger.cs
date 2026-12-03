namespace Lemi;

/// <summary>
/// 控制台执行前要用户确认的 mongo shell 语句（网页版 drivers/mongodb/danger.ts，LanguageSpec.Danger，任何环境都确认）：删库、删集合、
/// 删索引、无条件的批量删改、删用户与角色、终止操作、主节点退位、锁写入、改名时覆盖目标集合，以及 runCommand / adminCommand 里的同类命令。
/// 只看记号（字符串、注释里的字样不算）；服务端的分类照样会检查，这里只是执行前的确认。分词同网页版 format.ts 的 tokenize。
/// </summary>
internal static class MongoDanger
{
    private enum T { Str, Regex, Num, Word, Op, Comment }

    private readonly record struct Tok(T Kind, string Text);

    private static readonly string[] Ops3 = { "===", "!==", ">>>", "...", "**=" };
    private static readonly string[] Ops2 = { "==", "!=", "<=", ">=", "&&", "||", "??", "?.", "=>", "++", "--", "**", "+=", "-=", "*=", "/=", "%=", "<<", ">>" };

    private static readonly Dictionary<string, string> ByCommand = new(StringComparer.Ordinal)
    {
        ["dropDatabase"] = "dropDatabase", ["drop"] = "drop", ["dropIndexes"] = "dropIndex", ["deleteIndexes"] = "dropIndex", ["dropUser"] = "dropUser",
        ["dropAllUsersFromDatabase"] = "dropUser", ["dropRole"] = "dropRole", ["dropAllRolesFromDatabase"] = "dropRole", ["killOp"] = "killOp",
        ["replSetStepDown"] = "stepDown", ["fsync"] = "fsync", ["delete"] = "deleteDocs", ["renameCollection"] = "renameCmd",
    };

    /// <summary>确认的原因（mongodb.danger.* 文案），不需要确认时为空串</summary>
    public static string Reason(string stmt) => Of(stmt) is { Length: > 0 } d ? L.T("mongodb.danger." + d) : "";

    /// <summary>危险类别（文案键 mongodb.danger.&lt;类别&gt;），不危险时为空串</summary>
    public static string Of(string stmt)
    {
        var toks = Tokenize(stmt);
        if (toks == null) return "";
        var list = toks.Where(x => x.Kind != T.Comment).ToList();
        Tok? At(int i) => i >= 0 && i < list.Count ? list[i] : null;
        bool IsOp(int i, string s) => At(i) is { Kind: T.Op } x && x.Text == s;
        string Word(int i) => At(i) is { Kind: T.Word } x ? x.Text : "";
        // i 处是 ( 时，第一个参数是不是空对象或没有参数
        bool EmptyFirstArg(int i) => IsOp(i + 1, ")") || IsOp(i + 1, "{") && IsOp(i + 2, "}");
        // i 处是 ( 时，第一个参数对象的第一个键
        string FirstKey(int i)
        {
            if (!IsOp(i + 1, "{") || At(i + 2) is not { } k) return "";
            return k.Kind switch
            {
                T.Word => k.Text,
                T.Str => k.Text.Length >= 2 ? k.Text.Substring(1, k.Text.Length - 2) : "",
                _ => "",
            };
        }
        for (var i = 1; i + 1 < list.Count; i++)
        {
            if (!IsOp(i - 1, ".") || !IsOp(i + 1, "(")) continue;
            var m = Word(i);
            var owner = Word(i - 2);
            switch (m)
            {
                case "dropDatabase": return "dropDatabase";
                case "drop": return "drop";
                case "dropIndex" or "dropIndexes": return "dropIndex";
                case "deleteMany" or "remove":
                    if (EmptyFirstArg(i + 1)) return "deleteAll";
                    break;
                case "updateMany":
                    if (EmptyFirstArg(i + 1)) return "updateAll";
                    break;
                case "dropUser" or "dropAllUsers": return "dropUser";
                case "dropRole" or "dropAllRoles": return "dropRole";
                case "killOp": return "killOp";
                case "fsyncLock": return "fsyncLock";
                case "stepDown":
                    if (owner == "rs") return "stepDown";
                    break;
                case "renameCollection":
                {
                    // renameCollection(新名, true)：覆盖已有的目标集合
                    var depth = 0;
                    for (var j = i + 1; j < list.Count; j++)
                    {
                        var x = list[j];
                        if (x.Kind == T.Op && x.Text is "(" or "[" or "{") depth++;
                        else if (x.Kind == T.Op && x.Text is ")" or "]" or "}")
                        {
                            if (--depth == 0) break;
                        }
                        else if (depth == 1 && IsOp(j, ",") && Word(j + 1) == "true") return "renameDrop";
                    }
                    break;
                }
                case "runCommand" or "adminCommand":
                    if (ByCommand.TryGetValue(FirstKey(i + 1), out var d)) return d;
                    break;
            }
        }
        return "";
    }

    // ---------- 分词（不含空白；遇到没闭合的字符串等返回 null） ----------

    private static bool IsWordChar(char c) => c == '_' || c == '$' || c is >= 'a' and <= 'z' or >= 'A' and <= 'Z' or >= '0' and <= '9' || c >= 0x80;

    private static bool IsDigit(char c) => c is >= '0' and <= '9';

    private static List<Tok>? Tokenize(string text)
    {
        var o = new List<Tok>();
        var n = text.Length;
        var i = 0;
        var prevValue = false;
        while (i < n)
        {
            var c = text[i];
            if (c is ' ' or '\t' or '\r' or '\n' or '\f' or '\v')
            {
                i++;
                continue;
            }
            if (c == '/' && i + 1 < n && text[i + 1] == '/')
            {
                var e = text.IndexOf('\n', i);
                var end = e < 0 ? n : e;
                o.Add(new Tok(T.Comment, text.Substring(i, end - i)));
                i = end;
                continue;
            }
            if (c == '/' && i + 1 < n && text[i + 1] == '*')
            {
                var e = text.IndexOf("*/", i + 2, StringComparison.Ordinal);
                if (e < 0) return null;
                o.Add(new Tok(T.Comment, text.Substring(i, e + 2 - i)));
                i = e + 2;
                continue;
            }
            if (c is '"' or '\'' or '`')
            {
                var j = SkipQuoted(text, i);
                if (j > n || text[j - 1] != c || j == i + 1) return null;
                o.Add(new Tok(T.Str, text.Substring(i, j - i)));
                i = j;
                prevValue = true;
                continue;
            }
            if (c == '/' && !prevValue)
            {
                var j = SkipRegex(text, i);
                if (j < 0) return null;
                o.Add(new Tok(T.Regex, text.Substring(i, j - i)));
                i = j;
                prevValue = true;
                continue;
            }
            if (IsWordChar(c) || c == '.' && i + 1 < n && IsDigit(text[i + 1]))
            {
                var j = i + 1;
                if (IsDigit(c) || c == '.')
                {
                    // 数字：含小数点与指数（1e-5）
                    var hex = c == '0' && i + 1 < n && text[i + 1] is 'x' or 'X';
                    while (j < n && (IsWordChar(text[j]) || text[j] == '.' || text[j] is '-' or '+' && text[j - 1] is 'e' or 'E' && !hex)) j++;
                    o.Add(new Tok(T.Num, text.Substring(i, j - i)));
                }
                else
                {
                    while (j < n && IsWordChar(text[j])) j++;
                    o.Add(new Tok(T.Word, text.Substring(i, j - i)));
                }
                i = j;
                prevValue = true;
                continue;
            }
            var three = i + 3 <= n ? text.Substring(i, 3) : "";
            var two = i + 2 <= n ? text.Substring(i, 2) : "";
            var op = Ops3.Contains(three) ? three
                : Ops2.Contains(two) && !(two == "?." && i + 2 < n && IsDigit(text[i + 2])) ? two
                : c.ToString();
            o.Add(new Tok(T.Op, op));
            i += op.Length;
            prevValue = op is ")" or "]" or "}";
        }
        return o;
    }

    /// <summary>跳过以 text[i] 为引号的字符串；单、双引号不跨行（未闭合时停在行尾），模板字符串可以跨行。返回结束位置</summary>
    private static int SkipQuoted(string text, int i)
    {
        var q = text[i];
        var n = text.Length;
        i++;
        while (i < n)
        {
            var c = text[i];
            if (c == '\\' && i + 1 < n)
            {
                i += 2;
                continue;
            }
            if (c == q) return i + 1;
            if (c == '\n' && q != '`') return i;
            i++;
        }
        return n;
    }

    /// <summary>跳过以 text[i] 为 / 的正则字面量（含字符组与标志），不跨行；不是完整的正则时返回 -1</summary>
    private static int SkipRegex(string text, int i)
    {
        var n = text.Length;
        var j = i + 1;
        if (j >= n || text[j] is '\n' or '*' or '/') return -1;
        var inClass = false;
        while (j < n)
        {
            var c = text[j];
            if (c == '\n') return -1;
            if (c == '\\' && j + 1 < n)
            {
                if (text[j + 1] == '\n') return -1;
                j += 2;
                continue;
            }
            if (c == '[') inClass = true;
            else if (c == ']') inClass = false;
            else if (c == '/' && !inClass)
            {
                j++;
                while (j < n && IsWordChar(text[j]) && text[j] < 0x80) j++;
                return j;
            }
            j++;
        }
        return -1;
    }
}
