using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>结果列（spec §8.5 columns 的一项）＋界面状态（宽度、隐藏）</summary>
internal sealed class GridColumn
{
    public string Name = "", Type = "", Kind = "", Table = "", Db = "", Origin = "";
    public bool Pk, Nullable = true, ReadOnly;
    public List<string>? EnumValues;
    public double Width;
    public bool Hidden;
    public JObj Raw = new();

    public static readonly HashSet<string> NumericKinds = new() { "int", "decimal", "float", "bit", "year", "bool" };
    public bool Numeric => NumericKinds.Contains(Kind);
    /// <summary>表里的列名（结果列有别名时取原名）</summary>
    public string EditName => Origin.Length > 0 ? Origin : Name;
    /// <summary>来自某张表的列才能编辑（表达式列不行）</summary>
    public bool FromTable => Origin.Length > 0 || Table.Length > 0;

    public static GridColumn From(JObj o) => new()
    {
        Raw = o, Name = o.Str("name"), Type = o.Str("type"), Kind = o.Str("kind", "string"), Table = o.Str("table"), Db = o.Str("db"),
        Origin = o.Str("origin"), Pk = o.Bool("pk"), Nullable = o.Bool("nullable", true),
    };
}

internal enum RowState { None, Modified, Inserted, Deleted }

/// <summary>
/// 表格数据与本地改动（像 Excel 一样改，提交前都在本地）：原始行、单元格改动、新行、待删除行、撤销栈。
/// 提交格式不在这里拼：交给核心 grid.changeset（核心不认识时退回本地按 spec §9.2 组装）。
/// 非关系库的结果（DataModel 不是 relational）按文档处理（docs/drivers.md §4、§5）：列不需要来源标注、新行的空格子是
/// 「没有这个字段」（$none）、原有行的键（_id）不能改。
/// </summary>
internal sealed class GridModel
{
    public List<GridColumn> Columns = new();
    public List<object?[]> Rows = new();
    public readonly List<object?[]> Added = new();
    public readonly Dictionary<int, Dictionary<int, object?>> Edits = new();
    public readonly HashSet<int> Deleted = new();
    public bool Editable;
    public List<string> KeyCols = new();
    public string Db = "", Table = "";
    /// <summary>数据模型：relational（默认）/ document / search / keyvalue</summary>
    public string DataModel = "relational";

    /// <summary>文档类结果（非关系库）</summary>
    public bool DocMode => DataModel.Length > 0 && DataModel != "relational";

    private abstract record UndoOp;
    private sealed record CellUndo(int R, int C, bool Had, object? Prev) : UndoOp;
    private sealed record AddUndo(int Index) : UndoOp;
    private sealed record DeleteUndo(int[] Rows, bool[] Was) : UndoOp;
    private sealed record GroupUndo(List<UndoOp> Ops) : UndoOp;
    private readonly Stack<UndoOp> undo = new();
    private List<UndoOp>? group;

    public event Action? Changed;

    public int OrigCount => Rows.Count;
    public int RowCount => Rows.Count + Added.Count;

    public static readonly JObj DefaultCell = Json.O("$default", true);
    /// <summary>文档没有这个字段（文档类结果新行的空格子；作为修改值表示删掉这个字段）</summary>
    public static readonly JObj NoneCell = Json.O("$none", true);

    /// <summary>新行的空格子：关系库为 DEFAULT，文档为「没有这个字段」</summary>
    public JObj BlankCell => DocMode ? NoneCell : DefaultCell;

    /// <summary>新行里不写的值：DEFAULT；文档类结果另有「没有这个字段」</summary>
    private bool SkipOnInsert(object? v) => v is JObj o && (o.Has("$default") || DocMode && o.Has("$none"));

    public void Reset(List<GridColumn> cols, List<object?[]> rows)
    {
        Columns = cols;
        Rows = rows;
        Added.Clear();
        Edits.Clear();
        Deleted.Clear();
        undo.Clear();
        Changed?.Invoke();
    }

    /// <summary>追加行（控制台「加载更多」）：不清掉已有改动</summary>
    public void Append(IEnumerable<object?[]> rows)
    {
        // 新行的下标要往后挪：先记下新行与它们的改动
        Rows.AddRange(rows);
        Changed?.Invoke();
    }

    public object? Value(int r, int c)
    {
        if (r < 0 || c < 0) return null;
        if (r < Rows.Count)
        {
            if (Edits.TryGetValue(r, out var m) && m.TryGetValue(c, out var v)) return v;
            var row = Rows[r];
            return c < row.Length ? row[c] : null;
        }
        var a = r - Rows.Count;
        if (a < Added.Count && c < Added[a].Length) return Added[a][c];
        return null;
    }

    public object? Original(int r, int c) => r < Rows.Count && c < Rows[r].Length ? Rows[r][c] : null;

    public bool IsEdited(int r, int c) => r < Rows.Count && Edits.TryGetValue(r, out var m) && m.ContainsKey(c);

    public RowState State(int r)
    {
        if (r >= Rows.Count) return RowState.Inserted;
        if (Deleted.Contains(r)) return RowState.Deleted;
        if (Edits.TryGetValue(r, out var m) && m.Count > 0) return RowState.Modified;
        return RowState.None;
    }

    public bool ColEditable(int c)
    {
        if (!Editable || c < 0 || c >= Columns.Count) return false;
        var col = Columns[c];
        // 关系库只有来自某张表的列能改（表达式列不行）；文档的字段都能改
        if (!DocMode && !col.FromTable) return false;
        return !col.ReadOnly;
    }

    /// <summary>单元格能否编辑：待删除的行不能改；文档的键（_id）只有新行可以指定</summary>
    public bool CanEdit(int r, int c) => ColEditable(c) && !Deleted.Contains(r) && !(DocMode && r < Rows.Count && KeyCols.Contains(Columns[c].EditName));

    public int ChangeCount
    {
        get
        {
            var n = Added.Count + Deleted.Count;
            foreach (var kv in Edits) if (kv.Value.Count > 0 && !Deleted.Contains(kv.Key)) n++;
            return n;
        }
    }

    /// <summary>把几次改动合成撤销栈里的一步（粘贴、置 NULL 一片单元格）</summary>
    public void Batch(Action a)
    {
        var outer = group == null;
        if (outer) group = new List<UndoOp>();
        try { a(); }
        finally
        {
            if (outer)
            {
                var g = group!;
                group = null;
                if (g.Count == 1) undo.Push(g[0]);
                else if (g.Count > 1) undo.Push(new GroupUndo(g));
                Changed?.Invoke();
            }
        }
    }

    private void Record(UndoOp op)
    {
        if (group != null) group.Add(op);
        else undo.Push(op);
    }

    public void SetValue(int r, int c, object? v, bool record = true)
    {
        if (!CanEdit(r, c)) return;
        if (r < Rows.Count)
        {
            if (!Edits.TryGetValue(r, out var m)) Edits[r] = m = new Dictionary<int, object?>();
            var had = m.TryGetValue(c, out var prev);
            if (record) Record(new CellUndo(r, c, had, prev));
            if (Json.DeepEquals(Original(r, c), v)) m.Remove(c);
            else m[c] = v;
            if (m.Count == 0) Edits.Remove(r);
        }
        else
        {
            var row = Added[r - Rows.Count];
            if (record) Record(new CellUndo(r, c, true, row[c]));
            row[c] = v;
        }
        if (group == null) Changed?.Invoke();
    }

    public void RevertCell(int r, int c)
    {
        if (r < Rows.Count && IsEdited(r, c)) SetValue(r, c, Original(r, c));
    }

    public int AddRow(int? copyFrom = null)
    {
        var row = new object?[Columns.Count];
        for (var c = 0; c < row.Length; c++)
        {
            var isKey = KeyCols.Contains(Columns[c].EditName);
            row[c] = copyFrom is { } src && !isKey ? Json.Clone(Value(src, c)) : BlankCell;
        }
        Added.Add(row);
        Record(new AddUndo(Added.Count - 1));
        if (group == null) Changed?.Invoke();
        return RowCount - 1;
    }

    /// <summary>切换待删除（已在待删除里的取消删除）；新行直接去掉</summary>
    public void ToggleDelete(IEnumerable<int> rows)
    {
        var list = rows.Distinct().OrderByDescending(x => x).ToList();
        var orig = list.Where(r => r < Rows.Count).ToArray();
        var was = orig.Select(r => Deleted.Contains(r)).ToArray();
        foreach (var r in orig)
        {
            if (!Deleted.Remove(r)) Deleted.Add(r);
        }
        if (orig.Length > 0) Record(new DeleteUndo(orig, was));
        foreach (var r in list.Where(r => r >= Rows.Count)) Added.RemoveAt(r - Rows.Count);
        if (group == null) Changed?.Invoke();
    }

    public bool CanUndo => undo.Count > 0;

    /// <summary>撤销一步；返回被撤销的单元格（定位用），没有时为 null</summary>
    public (int R, int C)? Undo()
    {
        if (undo.Count == 0) return null;
        var op = undo.Pop();
        var at = Apply(op);
        Changed?.Invoke();
        return at;
    }

    private (int R, int C)? Apply(UndoOp op)
    {
        switch (op)
        {
            case CellUndo cu:
                if (cu.R < Rows.Count)
                {
                    if (!Edits.TryGetValue(cu.R, out var m)) Edits[cu.R] = m = new Dictionary<int, object?>();
                    if (cu.Had) m[cu.C] = cu.Prev;
                    else m.Remove(cu.C);
                    if (m.Count == 0) Edits.Remove(cu.R);
                }
                else if (cu.R - Rows.Count < Added.Count) Added[cu.R - Rows.Count][cu.C] = cu.Prev;
                return (cu.R, cu.C);
            case AddUndo au:
                if (au.Index < Added.Count) Added.RemoveAt(au.Index);
                return null;
            case DeleteUndo du:
                for (var i = 0; i < du.Rows.Length; i++)
                {
                    if (du.Was[i]) Deleted.Add(du.Rows[i]);
                    else Deleted.Remove(du.Rows[i]);
                }
                return du.Rows.Length > 0 ? (du.Rows[du.Rows.Length - 1], 0) : null;
            case GroupUndo gu:
                (int R, int C)? last = null;
                for (var i = gu.Ops.Count - 1; i >= 0; i--) last = Apply(gu.Ops[i]) ?? last;
                return last;
        }
        return null;
    }

    public void RevertAll()
    {
        Edits.Clear();
        Added.Clear();
        Deleted.Clear();
        undo.Clear();
        Changed?.Invoke();
    }

    // ---------- 提交 ----------

    /// <summary>grid.changeset 的 edits（本端只记录改动；变更集格式由核心统一生成）</summary>
    public JArr EditsForCore()
    {
        var a = new JArr();
        foreach (var kv in Edits.OrderBy(x => x.Key))
        {
            if (Deleted.Contains(kv.Key) || kv.Value.Count == 0) continue;
            var set = new JObj();
            foreach (var cv in kv.Value.OrderBy(x => x.Key)) set[cv.Key.ToString(CultureInfo.InvariantCulture)] = cv.Value;
            a.Add(Json.O("op", "update", "row", new JArr(Rows[kv.Key]), "set", set));
        }
        foreach (var row in Added)
        {
            var values = new JObj();
            for (var c = 0; c < row.Length; c++)
            {
                if (SkipOnInsert(row[c])) continue;
                values[c.ToString(CultureInfo.InvariantCulture)] = row[c];
            }
            a.Add(Json.O("op", "insert", "values", values));
        }
        foreach (var r in Deleted.OrderBy(x => x)) a.Add(Json.O("op", "delete", "row", new JArr(Rows[r])));
        return a;
    }

    public JArr ColumnsJson() => new(Columns.Select(c => (object?)c.Raw));

    /// <summary>本地组装 spec §9.2 的 changes（核心不支持 grid.changeset 时的退路，规则与网页版 buildChanges 相同）</summary>
    public JArr BuildChangesLocal()
    {
        var idx = new Dictionary<string, int>();
        for (var i = 0; i < Columns.Count; i++) idx[Columns[i].EditName] = i;
        JObj KeyOf(object?[] row)
        {
            var k = new JObj();
            foreach (var name in KeyCols) k[name] = idx.TryGetValue(name, out var i) && i < row.Length ? Wire(row[i]) : null;
            return k;
        }
        var outList = new JArr();
        foreach (var kv in Edits.OrderBy(x => x.Key))
        {
            if (Deleted.Contains(kv.Key) || kv.Value.Count == 0) continue;
            var set = new JObj();
            var old = new JObj();
            foreach (var cv in kv.Value)
            {
                var col = Columns[cv.Key];
                if (!DocMode && !col.FromTable) continue;
                set[col.EditName] = Wire(cv.Value);
                old[col.EditName] = Rows[kv.Key][cv.Key];
            }
            if (set.Count > 0) outList.Add(Json.O("op", "update", "key", KeyOf(Rows[kv.Key]), "set", set, "old", old));
        }
        foreach (var row in Added)
        {
            var values = new JObj();
            for (var c = 0; c < row.Length && c < Columns.Count; c++)
            {
                if (SkipOnInsert(row[c])) continue;
                values[Columns[c].EditName] = Wire(row[c]);
            }
            outList.Add(Json.O("op", "insert", "values", values));
        }
        foreach (var r in Deleted.OrderBy(x => x)) outList.Add(Json.O("op", "delete", "key", KeyOf(Rows[r])));
        return outList;
    }

    private static object? Wire(object? v) => v is JObj o && o.Has("$hex") ? Json.O("$hex", o.Str("$hex")) : v;

    // ---------- 显示 ----------

    /// <summary>单元格在表格里显示的一行文字（只用于绘制；编辑文本与提交值由核心 grid.cell_text / grid.parse_value 转换）</summary>
    public static string Display(object? v, string nullText)
    {
        switch (v)
        {
            case null: return nullText;
            case string s:
                if (s.Length > 300) s = s.Substring(0, 300);
                if (s.IndexOf('\n') >= 0 || s.IndexOf('\r') >= 0) s = s.Replace("\r\n", " ↵ ").Replace('\n', ' ').Replace('\r', ' ');
                return s;
            case JObj o:
                if (o.Has("$bin"))
                {
                    var bytes = SafeB64(o.Str("$bin"), 16);
                    var len = o.Long("len", bytes.Length);
                    var hex = Hex(bytes, 16);
                    return "0x" + hex + (len > 16 ? $"… ({len} B)" : "");
                }
                if (o.Has("$trunc")) return Display(o.Str("$trunc"), nullText) + "…";
                if (o.Has("$json")) return Clip(Json.Stringify(o["$json"]));
                if (o["$ext"] is string ext) return Clip(DocCells.ExtDisplay(ext, o.Str("v")));
                if (o.Has("$none")) return "—";
                if (o.Has("$default")) return "DEFAULT";
                if (o.Has("$hex")) return "0x" + o.Str("$hex").ToUpperInvariant().TrimStart('0', 'X');
                return Clip(Json.Stringify(o));
            case double d: return Json.FormatNumber(d);
            case bool b: return b ? "true" : "false";
            default: return Clip(Json.Stringify(v));
        }
    }

    /// <summary>纯文本（复制兜底、工作区工具的样本）：NULL 用 nullText，二进制写成 0x 十六进制，单元格最长 maxChars</summary>
    public static string Plain(object? v, string nullText = "", int maxChars = int.MaxValue)
    {
        string s = v switch
        {
            null => nullText,
            string str => str,
            JObj o when o.Has("$bin") => "0x" + Hex(SafeB64(o.Str("$bin"), int.MaxValue), int.MaxValue),
            JObj o when o.Has("$trunc") => o.Str("$trunc"),
            JObj o when o.Has("$json") => Json.Stringify(o["$json"]),
            JObj o when o.Has("$ext") => o.Str("v"),
            JObj o when o.Has("$none") => "",
            JObj o when o.Has("$default") => "",
            JObj o when o.Has("$hex") => "0x" + o.Str("$hex"),
            _ => Json.AsString(v),
        };
        return s.Length > maxChars ? s.Substring(0, maxChars) + "…" : s;
    }

    /// <summary>值是不是「特殊值」（灰色显示）</summary>
    public static bool IsSpecial(object? v) => v == null || v is JObj o && (o.Has("$default") || o.Has("$none"));

    private static string Clip(string s) => s.Length > 300 ? s.Substring(0, 300) : s;

    public static byte[] SafeB64(string b64, int maxBytes)
    {
        try
        {
            var bytes = Convert.FromBase64String(b64);
            if (bytes.Length <= maxBytes) return bytes;
            var r = new byte[maxBytes];
            Array.Copy(bytes, r, maxBytes);
            return r;
        }
        catch { return Array.Empty<byte>(); }
    }

    public static string Hex(byte[] b, int max)
    {
        var n = Math.Min(b.Length, max);
        var sb = new StringBuilder(n * 2);
        for (var i = 0; i < n; i++) sb.Append(b[i].ToString("X2", CultureInfo.InvariantCulture));
        return sb.ToString();
    }

    /// <summary>与 Excel 兼容的 TSV（核心 grid.copy 不可用时的兜底）</summary>
    public static string Tsv(IEnumerable<IEnumerable<string>> rows)
        => string.Join("\r\n", rows.Select(r => string.Join("\t", r.Select(f => f.IndexOfAny(new[] { '\t', '\n', '\r', '"' }) >= 0 ? "\"" + f.Replace("\"", "\"\"") + "\"" : f))));
}
