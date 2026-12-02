using System.IO;
using System.Text;

namespace Lemi;

/// <summary>界面日志：写 &lt;数据目录&gt;\logs\ui-windows.log（核心日志由核心自己写），保留最近 2 MB。</summary>
internal static class Log
{
    private static readonly object Lock = new();
    public static string? FilePath;
    public static int ErrorCount;
    private static readonly LinkedList<string> Recent = new();

    public static void Info(string s) => Write("INFO", s);

    private static readonly List<string> Errors = new();

    public static void Error(string s)
    {
        lock (Lock)
        {
            ErrorCount++;
            Errors.Add(s);
            if (Errors.Count > 500) Errors.RemoveAt(0);
        }
        Write("ERROR", s);
    }

    /// <summary>第 from 条（从 0 数）之后记下的错误（自测按页面统计用）</summary>
    public static List<string> ErrorsSince(int from)
    {
        lock (Lock)
        {
            var first = ErrorCount - Errors.Count;
            return Errors.Skip(Math.Max(0, from - first)).ToList();
        }
    }

    public static string RecentText()
    {
        lock (Lock) return string.Join(Environment.NewLine, Recent);
    }

    private static void Write(string level, string s)
    {
        var line = $"{DateTime.Now:yyyy-MM-dd HH:mm:ss.fff} {level} {s}";
        lock (Lock)
        {
            Recent.AddLast(line);
            while (Recent.Count > 300) Recent.RemoveFirst();
            if (FilePath == null) return;
            try
            {
                var fi = new FileInfo(FilePath);
                if (fi.Exists && fi.Length > 2 * 1024 * 1024)
                {
                    var old = FilePath + ".1";
                    if (File.Exists(old)) File.Delete(old);
                    File.Move(FilePath, old);
                }
                File.AppendAllText(FilePath, line + Environment.NewLine, new UTF8Encoding(false));
            }
            catch { }
        }
    }
}
