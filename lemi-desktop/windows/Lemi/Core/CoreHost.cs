using System.IO;
using System.Windows;
using System.Windows.Media;
using System.Windows.Threading;

namespace Lemi;

/// <summary>
/// 公共核心的生命周期与调用入口（docs/desktop.md §2、§4）：
/// 启动 lemi-core.exe desktop --rpc stdio → core.hello 握手 → 取文案、图标、颜色表；崩溃时状态变为 Exited，界面提供「重新启动」；
/// 退出时 core.shutdown，再关标准输入，等不到就结束进程（作业对象兜底）。
/// </summary>
internal static class Core
{
    public enum Phase { Stopped, Starting, Ready, Exited, Failed }

    public static Phase State = Phase.Stopped;
    public static string? Problem;
    public static readonly Observable StateChanged = new();

    private static CoreProcess? proc;
    private static RpcClient? rpc;
    private static int generation;

    public static JObj Hello = new();
    public static string Version => Hello.Str("version");
    public static string DataDir => Hello.Str("data_dir");
    /// <summary>--data 指定的数据目录（自测用临时目录）</summary>
    public static string? DataOverride;
    /// <summary>核心第几次启动（重启后各页面据此重开会话）</summary>
    public static int Generation => generation;

    private static readonly Dictionary<string, List<Action<JObj>>> Handlers = new(StringComparer.Ordinal);

    /// <summary>订阅核心事件（界面线程上调用）；返回值 Dispose 取消订阅</summary>
    public static IDisposable On(string ev, Action<JObj> handler)
    {
        if (!Handlers.TryGetValue(ev, out var list)) Handlers[ev] = list = new List<Action<JObj>>();
        list.Add(handler);
        return new Unsub(() => list.Remove(handler));
    }

    private sealed class Unsub : IDisposable
    {
        private Action? a;
        public Unsub(Action a) { this.a = a; }
        public void Dispose() { a?.Invoke(); a = null; }
    }

    private static void Dispatch(string ev, JObj p)
    {
        if (!Handlers.TryGetValue(ev, out var list)) return;
        foreach (var h in list.ToArray())
        {
            try { h(p); }
            catch (Exception e) { Log.Error($"事件 {ev} 处理出错：{e}"); }
        }
    }

    /// <summary>核心路径：环境变量 LEMI_CORE，否则界面程序同目录的 lemi-core.exe</summary>
    public static string ExePath()
    {
        var env = Environment.GetEnvironmentVariable("LEMI_CORE");
        if (!string.IsNullOrEmpty(env)) return env!;
        return IOPath.Combine(AppDomain.CurrentDomain.BaseDirectory, "lemi-core.exe");
    }

    public static string ProcessOutput => proc?.StderrText() ?? "";

    /// <summary>启动并握手。失败时 State = Failed、Problem 为原因（不抛异常）。</summary>
    public static async Task<bool> StartAsync(string lang, bool dark)
    {
        State = Phase.Starting;
        Problem = null;
        StateChanged.Notify();
        var exe = ExePath();
        if (!File.Exists(exe))
        {
            Fail(L.T("client.core.not_found_path", "path", exe));
            return false;
        }
        try
        {
            var args = new List<string> { "desktop", "--rpc", "stdio", "--lang", lang };
            if (!string.IsNullOrEmpty(DataOverride)) { args.Add("--data"); args.Add(DataOverride!); }
            var p = new CoreProcess(exe, args);
            var r = new RpcClient(p, Ui.Dispatcher);
            var gen = Interlocked.Increment(ref generation);
            r.Event += Dispatch;
            p.Exited += code => Ui.Post(() => OnExited(gen, code));
            proc = p;
            rpc = r;
            Log.Info($"核心已启动（pid {p.Pid}）：{exe}");
            var helloParams = Json.O(
                "ui", "windows",
                "ui_version", AppInfo.Version,
                "os_version", AppInfo.OsVersion,
                "lang", lang,
                "theme", dark ? "dark" : "light",
                "metrics", Metrics());
            // 安装方式（在线升级据此选安装包与安装办法，§11.4）；开发运行不报告
            if (Updates.InstallKind() is { } kind) helloParams["install_kind"] = kind;
            var hello = await WithTimeout(r.Call("core.hello", helloParams), 30000, "core.hello");
            Hello = hello as JObj ?? new JObj();
            var proto = Hello.Int("protocol", 1);
            if (proto != 1) Log.Info("核心协议版本 " + proto + "，界面按 1 处理");
            await LoadResources(lang, dark);
            State = Phase.Ready;
            StateChanged.Notify();
            return true;
        }
        catch (Exception e)
        {
            // 本机内核启动失败时 core.hello 回 core_not_ready，核心不退出：取最近的日志一起显示（§2.1）
            var detail = "";
            try
            {
                var logs = await WithTimeout(rpc?.Call("core.logs", Json.O("tail", 40)) ?? Task.FromResult<object?>(null), 3000, "core.logs") as JObj;
                detail = string.Join("\n", (logs?.ArrOrEmpty("lines") ?? new JArr()).Objs().Select(l => l.Str("text")));
            }
            catch { }
            if (detail.Length == 0) detail = proc?.StderrText(12) ?? "";
            Fail(e.Message + (string.IsNullOrWhiteSpace(detail) ? "" : "\n\n" + detail));
            try { proc?.Dispose(); }
            catch { }
            return false;
        }
    }

    /// <summary>文案、图标、颜色表（握手后与切换语言、主题时）</summary>
    public static async Task LoadResources(string lang, bool dark)
    {
        var ts = Call("core.strings", Json.O("lang", lang));
        var ti = Call("core.icons", new JObj());
        var tp = Call("core.palette", Json.O("theme", dark ? "dark" : "light"));
        try
        {
            var s = await ts as JObj;
            L.Load(s?.Str("lang", lang) ?? lang, s?.Obj("strings") ?? new JObj());
        }
        catch (Exception e) { Log.Error("取文案失败：" + e.Message); }
        try { IconSet.Load(await ti as JObj ?? new JObj()); }
        catch (Exception e) { Log.Error("取图标失败：" + e.Message); }
        try { Theme.Apply(await tp as JObj, dark); }
        catch (Exception e)
        {
            Log.Error("取颜色表失败：" + e.Message);
            Theme.Apply(null, dark);
        }
    }

    public static async Task ReloadPalette(bool dark)
    {
        try
        {
            await Call("core.set_theme", Json.O("theme", dark ? "dark" : "light", "metrics", Metrics()));
            Theme.Apply(await Call("core.palette", Json.O("theme", dark ? "dark" : "light")) as JObj, dark);
        }
        catch (Exception e)
        {
            Log.Error("切换主题失败：" + e.Message);
            Theme.Apply(null, dark);
        }
    }

    private static void Fail(string why)
    {
        Problem = why;
        State = Phase.Failed;
        Log.Error("核心启动失败：" + why);
        StateChanged.Notify();
    }

    private static void OnExited(int gen, int code)
    {
        if (gen != generation || State is Phase.Stopped or Phase.Failed) return;
        var wasReady = State == Phase.Ready;
        State = Phase.Exited;
        Problem = $"exit {code}" + (proc?.StderrText(20) is { Length: > 0 } t ? "\n\n" + t : "");
        Log.Error("核心已退出：" + Problem);
        if (wasReady || State == Phase.Exited) StateChanged.Notify();
    }

    private static async Task<object?> WithTimeout(Task<object?> t, int ms, string what)
    {
        var done = await Task.WhenAny(t, Task.Delay(ms));
        if (done != t) throw new TimeoutException(what + " 超时");
        return await t;
    }

    /// <summary>这个构建的核心还没实现的方法（回过 not_implemented 的），自测报告与诊断用</summary>
    public static readonly HashSet<string> NotImplemented = new(StringComparer.Ordinal);
    public static int NotImplementedHits;

    /// <summary>调用核心方法</summary>
    public static async Task<object?> Call(string method, object? p = null, CancellationToken ct = default)
    {
        var r = rpc;
        if (r == null || State is Phase.Exited or Phase.Failed or Phase.Stopped && method != "core.shutdown")
            throw new CoreError("core_not_ready", L.T("client.core.exited"));
        try { return await r.Call(method, p, ct); }
        catch (CoreError e) when (e.Code == "not_implemented")
        {
            lock (NotImplemented)
            {
                NotImplemented.Add(method);
                NotImplementedHits++;
            }
            throw;
        }
    }

    public static async Task<JObj> Obj(string method, object? p = null, CancellationToken ct = default)
        => await Call(method, p, ct) as JObj ?? new JObj();

    /// <summary>对某台服务器发 REST 请求（§4.5），返回响应体（非对象时放在 $value 里）</summary>
    public static async Task<JObj> Api(string server, string method, string path, object? body = null, JObj? query = null, CancellationToken ct = default, int timeoutMs = 0)
    {
        var v = await ApiRaw(server, method, path, body, query, ct, timeoutMs);
        return v as JObj ?? new JObj { ["$value"] = v };
    }

    public static async Task<object?> ApiRaw(string server, string method, string path, object? body = null, JObj? query = null, CancellationToken ct = default, int timeoutMs = 0)
    {
        var p = Json.O("server", server, "method", method, "path", path.StartsWith("/api/", StringComparison.Ordinal) ? path : "/api/v1" + path);
        if (query != null && query.Count > 0) p["query"] = query;
        if (body != null) p["body"] = body;
        if (timeoutMs > 0) p["timeout_ms"] = timeoutMs;
        var r = await Call("api", p, ct) as JObj;
        return r?["body"];
    }

    public static Task<JObj> Get(string server, string path, JObj? query = null, CancellationToken ct = default) => Api(server, "GET", path, null, query, ct);
    public static Task<JObj> Post(string server, string path, object? body = null, CancellationToken ct = default) => Api(server, "POST", path, body ?? new JObj(), null, ct);
    public static Task<JObj> Put(string server, string path, object? body = null, CancellationToken ct = default) => Api(server, "PUT", path, body ?? new JObj(), null, ct);
    public static Task<JObj> Patch(string server, string path, object? body = null, CancellationToken ct = default) => Api(server, "PATCH", path, body ?? new JObj(), null, ct);
    public static Task<JObj> Delete(string server, string path, object? body = null, CancellationToken ct = default) => Api(server, "DELETE", path, body, null, ct);

    /// <summary>退出：core.shutdown → 关标准输入 → 等最多 5 秒 → 结束进程</summary>
    public static async Task ShutdownAsync()
    {
        var p = proc;
        if (p == null) return;
        State = Phase.Stopped;
        try { await Task.WhenAny(rpc?.Call("core.shutdown", new JObj()) ?? Task.FromResult<object?>(null), Task.Delay(3000)); }
        catch { }
        p.CloseInput();
        await Task.Run(() =>
        {
            if (!p.WaitForExit(5000)) p.Kill();
        });
        p.Dispose();
        proc = null;
        rpc = null;
    }

    /// <summary>同步退出（窗口已关、消息循环即将结束时用）</summary>
    public static void ShutdownBlocking()
    {
        var p = proc;
        if (p == null) return;
        State = Phase.Stopped;
        try { rpc?.Call("core.shutdown", new JObj()).Wait(3000); }
        catch { }
        p.CloseInput();
        if (!p.WaitForExit(5000)) p.Kill();
        p.Dispose();
        proc = null;
        rpc = null;
    }

    /// <summary>崩溃后重新启动（重新握手、重新取资源）</summary>
    public static async Task<bool> RestartAsync(string lang, bool dark)
    {
        try { proc?.Dispose(); }
        catch { }
        proc = null;
        rpc = null;
        return await StartAsync(lang, dark);
    }

    // ---------- 字体度量（§4.3 metrics）：核心排版图表、Mermaid、ER、Markdown 表格时用 ----------

    public static JObj Metrics()
    {
        var size = Theme.UiSize;
        var m = Json.O("font", "Segoe UI", "size", size);
        try
        {
            var tf = new Typeface(Theme.UiFont, FontStyles.Normal, FontWeights.Normal, FontStretches.Normal);
            if (tf.TryGetGlyphTypeface(out var gt))
            {
                m["line_height"] = Math.Round(Theme.UiFont.LineSpacing * size, 2);
                m["ascent"] = Math.Round(gt.Baseline * size, 2);
                m["descent"] = Math.Round((gt.Height - gt.Baseline) * size, 2);
                var ascii = new JArr();
                double sum = 0;
                for (var c = 32; c <= 126; c++)
                {
                    var w = gt.CharacterToGlyphMap.TryGetValue(c, out var gi) ? gt.AdvanceWidths[gi] * size : size * 0.55;
                    sum += w;
                    ascii.Add(Math.Round(w, 3));
                }
                m["ascii"] = ascii;
                m["default"] = Math.Round(sum / 95, 3);
            }
            m["cjk"] = Math.Round(MeasureText("中", Theme.UiFont, size), 3);
            var mono = new Typeface(Theme.MonoFont, FontStyles.Normal, FontWeights.Normal, FontStretches.Normal);
            var monoName = mono.TryGetGlyphTypeface(out var mgt) ? mgt.FamilyNames.Values.FirstOrDefault() ?? "Consolas" : "Consolas";
            m["mono"] = Json.O("font", monoName, "char", Math.Round(MeasureText("0", Theme.MonoFont, size), 3));
        }
        catch (Exception e) { Log.Error("测量字体失败：" + e.Message); }
        return m;
    }

    private static double MeasureText(string s, FontFamily family, double size)
    {
        var ft = new FormattedText(s, System.Globalization.CultureInfo.InvariantCulture, FlowDirection.LeftToRight,
            new Typeface(family, FontStyles.Normal, FontWeights.Normal, FontStretches.Normal), size, Brushes.Black, 1.0);
        return ft.WidthIncludingTrailingWhitespace;
    }
}
