using System.Reflection;
using System.Runtime.InteropServices;
using Microsoft.Win32;

namespace Lemi;

/// <summary>程序版本、系统版本、目录</summary>
internal static class AppInfo
{
    public static string Version
    {
        get
        {
            var v = Assembly.GetExecutingAssembly().GetCustomAttribute<AssemblyInformationalVersionAttribute>()?.InformationalVersion;
            return string.IsNullOrEmpty(v) ? "0.1.0" : v!;
        }
    }

    public static string BaseDir => AppDomain.CurrentDomain.BaseDirectory;

    /// <summary>例如 Windows 11 23H2 (22631) ARM64</summary>
    public static string OsVersion
    {
        get
        {
            try
            {
                using var k = Registry.LocalMachine.OpenSubKey(@"SOFTWARE\Microsoft\Windows NT\CurrentVersion");
                var build = k?.GetValue("CurrentBuildNumber") as string ?? Environment.OSVersion.Version.Build.ToString();
                var display = k?.GetValue("DisplayVersion") as string ?? k?.GetValue("ReleaseId") as string ?? "";
                var name = int.TryParse(build, out var b) && b >= 22000 ? "Windows 11" : "Windows 10";
                return $"{name} {display} ({build}) {Arch}".Replace("  ", " ").Trim();
            }
            catch { return Environment.OSVersion.VersionString; }
        }
    }

    public static string Arch => RuntimeInformation.OSArchitecture switch
    {
        Architecture.Arm64 => "ARM64",
        Architecture.X64 => "x64",
        Architecture.X86 => "x86",
        _ => RuntimeInformation.OSArchitecture.ToString(),
    };

    /// <summary>默认数据目录（§2.3）：%LOCALAPPDATA%\LemiDesktop；核心握手后以核心给的为准</summary>
    public static string DefaultDataDir => IOPath.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "LemiDesktop");
}
