using System.Globalization;
using System.Text;

namespace Lemi;

/// <summary>
/// 界面文案（docs/desktop.md §8.1）：全部来自核心 core.strings。查找顺序：带 .windows 后缀的键 → 原键。
/// 占位符 {name} 由界面替换：L.T("table.total", "n", 12)。核心起不来时只有启动失败页的几条内置文案可用。
/// </summary>
internal static class L
{
    private static Dictionary<string, string> map = new(StringComparer.Ordinal);
    public static string Lang = DefaultLang();
    public static readonly HashSet<string> Missing = new(StringComparer.Ordinal);
    public static readonly Observable Changed = new();

    public static bool IsZh => Lang.StartsWith("zh", StringComparison.OrdinalIgnoreCase);

    public static int Count => map.Count;

    public static string DefaultLang() => CultureInfo.CurrentUICulture.Name.StartsWith("zh", StringComparison.OrdinalIgnoreCase) ? "zh-CN" : "en";

    public static void Load(string lang, JObj strings)
    {
        var m = new Dictionary<string, string>(StringComparer.Ordinal);
        foreach (var kv in strings)
            if (kv.Value is string s) m[kv.Key] = s;
        map = m;
        Lang = lang;
        Changed.Notify();
    }

    public static string? Find(string key)
    {
        if (map.TryGetValue(key + ".windows", out var w)) return w;
        if (map.TryGetValue(key, out var v)) return v;
        return Bootstrap(key);
    }

    public static bool Has(string key) => Find(key) != null;

    /// <summary>取文案并替换占位符；kv 为名称、值交替</summary>
    public static string T(string key, params object?[] kv)
    {
        var s = Find(key);
        if (s == null)
        {
            lock (Missing) Missing.Add(key);
            s = key;
        }
        return kv.Length == 0 ? s : Format(s, kv);
    }

    /// <summary>键不存在时用备用文本（核心旧版本没有新键时不显示键名）</summary>
    public static string TOr(string key, string fallbackKey, params object?[] kv) => Find(key) != null ? T(key, kv) : T(fallbackKey, kv);

    public static string Format(string s, params object?[] kv)
    {
        if (kv.Length < 2 || s.IndexOf('{') < 0) return s;
        var sb = new StringBuilder(s);
        for (var i = 0; i + 1 < kv.Length; i += 2)
        {
            var v = kv[i + 1] switch
            {
                null => "",
                double d => Json.FormatNumber(d),
                IFormattable f => f.ToString(null, CultureInfo.CurrentCulture),
                var o => o.ToString() ?? "",
            };
            sb.Replace("{" + kv[i] + "}", v);
        }
        return sb.ToString();
    }

    /// <summary>核心起不来时启动失败页用的内置文案（只有这几条，其余一律来自核心）</summary>
    private static string? Bootstrap(string key)
    {
        var zh = IsZh;
        return key switch
        {
            "client.core.start_failed" => zh ? "本机内核启动失败" : "Lemi core failed to start",
            "client.core.exited" => zh ? "核心已退出" : "Lemi core has exited",
            "client.core.restart" => zh ? "重新启动" : "Restart",
            "client.core.starting" => zh ? "正在启动…" : "Starting…",
            "win.boot.quit" => zh ? "退出" : "Quit",
            "win.boot.notFound" => zh ? "没有找到 lemi-core.exe：{path}" : "lemi-core.exe not found: {path}",
            "win.boot.locked" => zh ? "数据目录正被另一个 Lemi 使用" : "The data directory is in use by another Lemi",
            "win.boot.details" => zh ? "详细信息" : "Details",
            "win.boot.copy" => zh ? "复制" : "Copy",
            _ => null,
        };
    }
}
