using System.Globalization;
using System.Text.RegularExpressions;

namespace Lemi;

/// <summary>
/// 监控页的数值格式化，与网页版 modules/monitor/format.ts、generic.ts 以及 lib/meta 的 formatBytes 逐条对应：
/// 千分位整数、紧凑数值（1.3K）、每秒字节、毫秒耗时、运行时长、时刻，通用监控按指标单位与列类型格式化。
/// 表格里显示「—」的格子用 None（灰色显示，复制时为空）。
/// </summary>
internal static class MonitorFmt
{
    private static readonly CultureInfo Inv = CultureInfo.InvariantCulture;
    public const string Dash = "—";

    /// <summary>表格里的「—」（DataGridView 按特殊值灰色显示，复制为空）</summary>
    public static readonly JObj None = Json.O("$none", true);

    /// <summary>取数（同 generic.ts 的 num）：空、不是有限数时为 null</summary>
    public static double? NumOrNull(object? v)
    {
        switch (v)
        {
            case double d: return double.IsNaN(d) || double.IsInfinity(d) ? null : d;
            case bool b: return b ? 1 : 0;
            case string s:
                if (s.Trim().Length == 0) return null;
                return double.TryParse(s, NumberStyles.Float, Inv, out var x) && !double.IsNaN(x) && !double.IsInfinity(x) ? x : null;
        }
        return null;
    }

    /// <summary>取数（同 format.ts 的 num）：不是有限数时为 0</summary>
    public static double Num(object? v) => NumOrNull(v) ?? 0;

    /// <summary>JS 的 Math.round（.5 向上）</summary>
    public static double Round(double x) => Math.Floor(x + 0.5);

    /// <summary>JS 的 toFixed</summary>
    public static string Fixed(double x, int digits) => x.ToString("F" + Math.Max(0, digits), Inv);

    /// <summary>JS 的 String(number)</summary>
    public static string Plain(double x) => Json.FormatNumber(x);

    /// <summary>值为空（null 或空串）</summary>
    public static bool Blank(object? v) => v == null || v is string s && s.Length == 0;

    /// <summary>千分位整数（表格列用）：1,284；空为「—」</summary>
    public static string Int(object? v)
    {
        if (Blank(v)) return Dash;
        var n = NumOrNull(v);
        if (n == null) return Json.AsString(v);
        return Round(n.Value).ToString("#,0", Inv);
    }

    /// <summary>紧凑数值（坐标轴与卡片用）：1,284 → 1.3K，4.2M</summary>
    public static string Compact(double v, int digits = 1)
    {
        var a = Math.Abs(v);
        if (a < 1000) return a < 10 && a % 1 != 0 ? Fixed(v, digits) : Plain(Round(v * 10) / 10);
        string[] units = { "K", "M", "B", "T" };
        var x = v;
        var i = -1;
        while (Math.Abs(x) >= 1000 && i < units.Length - 1)
        {
            x /= 1000;
            i++;
        }
        return (Math.Abs(x) < 10 ? Fixed(x, digits) : Plain(Round(x))) + units[i];
    }

    /// <summary>每秒字节：512 B/s、1.2 KB/s</summary>
    public static string Rate(double bytesPerSec)
    {
        string[] u = { "B/s", "KB/s", "MB/s", "GB/s" };
        var v = bytesPerSec;
        var i = 0;
        while (Math.Abs(v) >= 1024 && i < u.Length - 1)
        {
            v /= 1024;
            i++;
        }
        return (i == 0 ? Plain(Round(v)) : Fixed(v, v < 10 ? 1 : 0)) + " " + u[i];
    }

    /// <summary>字节数：512 B、2.0 KB（同 lib/meta 的 formatBytes）；不是有限数时为空串</summary>
    public static string Bytes(double n)
    {
        if (double.IsNaN(n) || double.IsInfinity(n)) return "";
        string[] u = { "B", "KB", "MB", "GB", "TB" };
        var v = n;
        var i = 0;
        while (Math.Abs(v) >= 1024 && i < u.Length - 1)
        {
            v /= 1024;
            i++;
        }
        return (i == 0 ? Plain(v) : Fixed(v, v < 10 ? 1 : 0)) + " " + u[i];
    }

    /// <summary>毫秒耗时：850 ms / 1.20 s / 3.5 min / 2.1 h</summary>
    public static string Ms(object? v)
    {
        var ms = Num(v);
        if (ms < 1) return ms != 0 ? Fixed(ms, 2) + " ms" : "0 ms";
        if (ms < 1000) return (ms < 10 ? Fixed(ms, 1) : Plain(Round(ms))) + " ms";
        var s = ms / 1000;
        if (s < 60) return Fixed(s, s < 10 ? 2 : 1) + " s";
        if (s < 3600) return Fixed(s / 60, 1) + " min";
        return Fixed(s / 3600, 1) + " h";
    }

    /// <summary>秒数 → 运行时长（3 天 4 小时）</summary>
    public static string Uptime(object? sec)
    {
        var s = (long)Math.Floor(Num(sec));
        var d = s / 86400;
        var h = s % 86400 / 3600;
        var m = s % 3600 / 60;
        if (d != 0) return L.T("monitor.uptimeDH", "d", d, "h", h);
        if (h != 0) return L.T("monitor.uptimeHM", "h", h, "m", m);
        return L.T("monitor.uptimeMS", "m", m, "s", s % 60);
    }

    /// <summary>毫秒时间戳 → 本地时刻 HH:mm:ss</summary>
    public static string Clock(double ms, bool seconds = true)
    {
        if (ms <= 0) return "";
        var t = DateTimeOffset.FromUnixTimeMilliseconds((long)ms).ToLocalTime();
        return t.ToString(seconds ? "HH:mm:ss" : "HH:mm", Inv);
    }

    /// <summary>缓冲池命中率（同网页版状态页的 fmtPct）</summary>
    public static string Pct(double v) => Fixed(v, v >= 99.95 || v < 10 ? 1 : 2) + "%";

    /// <summary>performance_schema 的 2026-11-26 10:20:30.123456 只保留到秒</summary>
    public static string LastSeen(object? v)
    {
        var s = Json.AsString(v);
        if (s.Length == 0) return Dash;
        return Regex.Replace(s.Replace('T', ' '), @"\.\d+$", "");
    }

    /// <summary>按指标单位格式化（count、bytes、percent、ms、ops、bytes_rate）；rate 的计数器按每秒显示</summary>
    public static string Metric(string unit, bool rate, double? v)
    {
        if (v is not { } x || double.IsNaN(x) || double.IsInfinity(x)) return Dash;
        switch (unit)
        {
            case "bytes": return rate ? Rate(x) : Bytes(x);
            case "bytes_rate": return Rate(x);
            case "percent": return (Math.Abs(x) < 10 && x % 1 != 0 ? Fixed(x, 1) : Plain(Round(x * 10) / 10)) + "%";
            case "ms": return Ms(x);
            case "ops": return Compact(x) + "/s";
        }
        return rate ? Compact(x) + "/s" : Compact(x);
    }

    /// <summary>通用表格分区的单元格（按列的 kind）：空值为 None</summary>
    public static object Cell(string kind, object? v)
    {
        if (Blank(v)) return None;
        switch (kind)
        {
            case "int": return Int(v);
            case "bytes":
            {
                var n = NumOrNull(v);
                return n is { } b ? Bytes(b) : Json.AsString(v);
            }
            case "ms": return Ms(v);
            case "datetime":
                if (v is double d)
                {
                    var ms = d > 1e12 ? d : d * 1000;
                    try { return DateTimeOffset.FromUnixTimeMilliseconds((long)ms).ToLocalTime().ToString("yyyy-MM-dd HH:mm:ss", Inv); }
                    catch (ArgumentOutOfRangeException) { return Json.AsString(v); }
                }
                return Json.AsString(v);
        }
        return Json.AsString(v);
    }

    /// <summary>数值列右对齐、按数值排序</summary>
    public static bool NumericColumn(string kind) => kind is "int" or "bytes" or "ms";

    /// <summary>驱动元数据的名称按界面语言取（英文缺省时用中文，drivers.md §12.9）</summary>
    public static string Loc(JObj o, string key = "label")
    {
        var en = o.Str(key + "_en");
        return !L.IsZh && en.Length > 0 ? en : o.Str(key);
    }

    /// <summary>颜色 → #rrggbbaa（交给核心画图）</summary>
    public static string Hex(System.Windows.Media.Color c) => "#" + c.R.ToString("x2", Inv) + c.G.ToString("x2", Inv) + c.B.ToString("x2", Inv) + c.A.ToString("x2", Inv);
}
