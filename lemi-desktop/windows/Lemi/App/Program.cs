namespace Lemi;

/// <summary>
/// 入口。
///   Lemi.exe [文件 …]                    正常运行（单实例；.sqlite/.db 文件就地打开为本机连接，.sql 文件在控制台打开）
///   Lemi.exe --data &lt;目录&gt;               用指定的数据目录（开发）
///   Lemi.exe --selftest &lt;输出目录&gt; [--lang zh-CN|en] [--scale 1.5] [--only 名称片段]
///                                        用临时数据目录启动真实核心，离屏渲染各页面为 PNG 并写 report.json（docs/desktop.md §10）
///   --after &lt;pid&gt;                      重启时先等旧进程退出
/// 环境变量 LEMI_CORE 指定核心程序路径（默认同目录的 lemi-core.exe）。
/// </summary>
internal static class Program
{
    [STAThread]
    private static int Main(string[] args)
    {
        var selftest = Array.IndexOf(args, "--selftest");
        if (selftest >= 0)
        {
            var dir = selftest + 1 < args.Length && !args[selftest + 1].StartsWith("--", StringComparison.Ordinal) ? args[selftest + 1] : "selftest";
            return SelfTest.Run(dir, args);
        }
        return AppHost.Run(args);
    }
}
