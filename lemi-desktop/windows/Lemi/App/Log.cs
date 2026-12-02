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

    public static void Error(string s)
    {
        Interlocked.Increment(ref ErrorCount);
        Write("ERROR", s);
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
