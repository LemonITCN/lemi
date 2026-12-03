using System.Diagnostics;
using System.IO;

namespace Lemi;

/// <summary>
/// 客户端在线升级（docs/desktop.md §11.4）：查新版本、下载并验签、安装并重启都由核心做，这里只管状态与界面流程。
/// 安装方式（install_kind）由界面在 core.hello 里报告；替换程序由核心启动，界面收到 action=quit 后立即退出，不自己启动任何程序。
/// </summary>
internal static class Updates
{
    /// <summary>update.check 的最近结果（还没查过为 null）</summary>
    public static JObj? Last;
    public static bool Checking;
    /// <summary>用户点「检查更新」失败的原因（自动检查失败不打扰，原因在 Last.error 里）</summary>
    public static string CheckError = "";
    public static bool Downloading;
    public static double Done, Total;
    /// <summary>已下载并校验过的安装包（update.download 的 path，或 update.check 的 downloaded）</summary>
    public static string DownloadedPath = "";
    public static string DownloadError = "";
    public static bool BadSignature;
    /// <summary>deb / rpm 那样需要手动执行的命令（Windows 上不会出现，按协议照样显示）</summary>
    public static string ManualCommand = "";
    public static readonly Observable Changed = new();
    private static CancellationTokenSource? cts;

    /// <summary>
    /// 安装方式：程序目录里有 Inno Setup 的卸载程序 → installer；没有调试符号且核心在旁边（免安装 zip 解压出来的目录）→ portable；
    /// 其他（开发时直接从编译目录运行）不报告，核心据此不提供在线安装。
    /// </summary>
    public static string? InstallKind()
    {
        try
        {
            var dir = AppInfo.BaseDir;
            if (Directory.GetFiles(dir, "unins*.exe").Length > 0) return "installer";
            if (File.Exists(IOPath.Combine(dir, "Lemi.pdb"))) return null;
            return File.Exists(IOPath.Combine(dir, "lemi-core.exe")) ? "portable" : null;
        }
        catch { return null; }
    }

    public static bool Newer => Last?.Bool("newer") == true;
    public static string Latest => Last?.Str("latest") ?? "";

    /// <summary>查新版本：refresh 为用户点「检查更新」（联网，失败显示原因）；否则是启动与打开「关于」时的自动检查（核心按设置与间隔决定联网与否）</summary>
    public static async Task Check(bool refresh)
    {
        if (Checking) return;
        Checking = true;
        if (refresh) CheckError = "";
        Changed.Notify();
        try
        {
            Last = await Core.Obj("update.check", refresh ? Json.O("refresh", true) : new JObj());
            if (Last.Str("downloaded").Length > 0) DownloadedPath = Last.Str("downloaded");
        }
        catch (Exception e)
        {
            if (refresh) CheckError = Errors.Text(e);
            else Log.Info("自动检查更新失败：" + e.Message);
        }
        finally
        {
            Checking = false;
            Changed.Notify();
        }
    }

    /// <summary>下载并验签（进度经 file.progress，可取消）；签名或哈希不对时核心删掉文件并回 update_bad_signature</summary>
    public static async Task Download()
    {
        if (Downloading) return;
        if (DownloadedPath.Length > 0) return;
        Downloading = true;
        DownloadError = "";
        BadSignature = false;
        Done = Total = 0;
        cts = new CancellationTokenSource();
        Changed.Notify();
        var op = FileOps.NewOp();
        try
        {
            using var sub = FileOps.Progress(op, (d, t) =>
            {
                Done = d;
                Total = t;
                Ui.Coalesce(Changed, Changed.Notify);
            });
            var r = await Core.Obj("update.download", Json.O("op", op), cts.Token);
            DownloadedPath = r.Str("path");
        }
        catch (OperationCanceledException) { }
        catch (CoreError e) when (e.IsCanceled) { }
        catch (CoreError e) when (e.Code == "update_bad_signature") { BadSignature = true; }
        catch (Exception e) { DownloadError = Errors.Text(e); }
        finally
        {
            Downloading = false;
            cts = null;
            Changed.Notify();
        }
    }

    public static void Cancel() => cts?.Cancel();

    /// <summary>
    /// 安装并重启：先做退出前的确认（未提交的修改、事务、运行中的任务），再调 update.apply；
    /// 收到 quit 立即退出（不再确认），由核心启动的替换程序等界面与核心退出后安装并重新打开。
    /// </summary>
    public static async Task Apply()
    {
        if (DownloadedPath.Length == 0) return;
        if (!AppHost.ConfirmQuit()) return;
        try
        {
            var r = await Core.Obj("update.apply", Json.O("path", DownloadedPath, "pid", Process.GetCurrentProcess().Id));
            if (r.Str("action") == "quit")
            {
                Log.Info("在线升级：退出，交给替换程序安装 " + r.Str("version"));
                AppHost.QuitNow();
                return;
            }
            ManualCommand = r.Str("command");
            Changed.Notify();
        }
        catch (Exception e)
        {
            DownloadError = Errors.Text(e);
            Changed.Notify();
        }
    }

    /// <summary>启动后：上次「安装并重启」的结果提示，设置开着时自动检查一次</summary>
    public static void AfterStart()
    {
        var hello = Core.Hello;
        if (hello.Obj("updated") is { } up) Toast.Success(L.T("client.update.updated", "version", up.Str("to")));
        if (hello.Obj("update_error") is { } ue) Toast.Error(L.T("client.update.install_failed", "error", ue.Str("message")));
        if (Settings.Data.Bool("check_update", true)) Ui.Run(() => Check(false));
    }
}
