using System.Collections.Concurrent;
using System.Diagnostics;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using System.Windows.Threading;

namespace Lemi;

/// <summary>核心或服务端返回的错误（docs/desktop.md §4.1：code / message / status / extra）</summary>
internal sealed class CoreError : Exception
{
    public string Code { get; }
    public int Status { get; }
    public JObj? Extra { get; }
    /// <summary>extra 的原始值（有的错误附加的是数组，例如 restore_confirm_required 的确认要求）</summary>
    public object? ExtraRaw { get; private set; }

    public CoreError(string code, string message, int status = 0, JObj? extra = null) : base(message)
    {
        Code = code;
        Status = status;
        Extra = extra;
        ExtraRaw = extra;
    }

    public static CoreError From(JObj e) =>
        new(e.Str("code", "error"), e.Str("message", e.Str("code", "error")), e.Int("status"), e.Obj("extra")) { ExtraRaw = e["extra"] };

    public bool IsCanceled => Code == "canceled";
}

/// <summary>
/// 核心子进程：隐藏窗口启动、重定向三个标准流、加入「随界面关闭而结束」的作业对象（界面崩溃也不留孤儿进程）。
/// 标准输出按行（NDJSON）交给 LineReceived（在读线程上）；写入走独立的写线程，界面线程永不阻塞在管道上。
/// </summary>
internal sealed class CoreProcess : IDisposable
{
    private readonly Process proc;
    private readonly BlockingCollection<byte[]> outbox = new(new ConcurrentQueue<byte[]>());
    private readonly Stream stdin;
    private IntPtr job;
    private int exited;
    private static readonly UTF8Encoding Utf8 = new(false);

    /// <summary>收到一行（读线程上调用）</summary>
    public event Action<string>? LineReceived;

    /// <summary>进程结束或标准输出关闭（只触发一次，读线程或等待线程上调用）</summary>
    public event Action<int>? Exited;

    public int Pid => proc.Id;

    /// <summary>标准错误最后约 200 行（「核心已退出」时显示原因、诊断面板用）</summary>
    public readonly LinkedList<string> StderrTail = new();

    public CoreProcess(string exe, IEnumerable<string> args)
    {
        var psi = new ProcessStartInfo
        {
            FileName = exe,
            Arguments = string.Join(" ", args.Select(QuoteArg)),
            UseShellExecute = false,
            CreateNoWindow = true,
            RedirectStandardInput = true,
            RedirectStandardOutput = true,
            RedirectStandardError = true,
            StandardErrorEncoding = Utf8,
            StandardOutputEncoding = Utf8,
            WorkingDirectory = IOPath.GetDirectoryName(exe) ?? Environment.CurrentDirectory,
            WindowStyle = ProcessWindowStyle.Hidden,
        };
        proc = new Process { StartInfo = psi, EnableRaisingEvents = true };
        proc.Start();
        AttachJob();
        stdin = proc.StandardInput.BaseStream;
        new Thread(ReadLoop) { IsBackground = true, Name = "lemi-core-stdout" }.Start();
        new Thread(WriteLoop) { IsBackground = true, Name = "lemi-core-stdin" }.Start();
        new Thread(ErrLoop) { IsBackground = true, Name = "lemi-core-stderr" }.Start();
        // 进程结束后给读线程一点时间读完缓冲区里最后的输出，再通知
        proc.Exited += (_, _) => Task.Delay(1500).ContinueWith(_ => RaiseExited(), TaskScheduler.Default);
    }

    public bool HasExited
    {
        get
        {
            try { return proc.HasExited; }
            catch { return true; }
        }
    }

    /// <summary>发送一行（自动补换行）</summary>
    public void Send(string line)
    {
        if (exited != 0) return;
        var bytes = Utf8.GetBytes(line + "\n");
        try { outbox.Add(bytes); }
        catch (InvalidOperationException) { }
    }

    /// <summary>关闭标准输入（核心读到 EOF 立即退出）</summary>
    public void CloseInput()
    {
        try { outbox.CompleteAdding(); }
        catch { }
    }

    public bool WaitForExit(int ms)
    {
        try { return proc.WaitForExit(ms); }
        catch { return true; }
    }

    public void Kill()
    {
        try { if (!proc.HasExited) proc.Kill(); }
        catch { }
    }

    public void Dispose()
    {
        CloseInput();
        Kill();
        if (job != IntPtr.Zero)
        {
            CloseHandle(job);
            job = IntPtr.Zero;
        }
        try { proc.Dispose(); }
        catch { }
    }

    private void RaiseExited()
    {
        if (Interlocked.Exchange(ref exited, 1) != 0) return;
        var code = -1;
        try { if (proc.HasExited) code = proc.ExitCode; }
        catch { }
        try { outbox.CompleteAdding(); }
        catch { }
        Exited?.Invoke(code);
    }

    private void ReadLoop()
    {
        var s = proc.StandardOutput.BaseStream;
        var buf = new byte[64 * 1024];
        var line = new MemoryStream(64 * 1024);
        try
        {
            while (true)
            {
                var n = s.Read(buf, 0, buf.Length);
                if (n <= 0) break;
                var start = 0;
                for (var i = 0; i < n; i++)
                {
                    if (buf[i] != (byte)'\n') continue;
                    line.Write(buf, start, i - start);
                    start = i + 1;
                    Deliver(line);
                }
                if (start < n) line.Write(buf, start, n - start);
            }
        }
        catch (Exception e) { Log.Error("读取核心输出失败：" + e.Message); }
        if (line.Length > 0) Deliver(line);
        RaiseExited();
    }

    private void Deliver(MemoryStream line)
    {
        var len = (int)line.Length;
        if (len > 0 && line.GetBuffer()[len - 1] == (byte)'\r') len--;
        if (len > 0)
        {
            var text = Utf8.GetString(line.GetBuffer(), 0, len);
            try { LineReceived?.Invoke(text); }
            catch (Exception e) { Log.Error("处理核心消息出错：" + e); }
        }
        line.SetLength(0);
    }

    private void WriteLoop()
    {
        try
        {
            foreach (var b in outbox.GetConsumingEnumerable())
            {
                stdin.Write(b, 0, b.Length);
                if (outbox.Count == 0) stdin.Flush();
            }
        }
        catch (Exception e)
        {
            if (exited == 0) Log.Error("写入核心失败：" + e.Message);
        }
        try { stdin.Close(); }
        catch { }
    }

    private void ErrLoop()
    {
        try
        {
            var r = proc.StandardError;
            string? l;
            while ((l = r.ReadLine()) != null)
            {
                lock (StderrTail)
                {
                    StderrTail.AddLast(l);
                    while (StderrTail.Count > 200) StderrTail.RemoveFirst();
                }
            }
        }
        catch { }
    }

    public string StderrText(int lines = 40)
    {
        lock (StderrTail) return string.Join("\n", StderrTail.Skip(Math.Max(0, StderrTail.Count - lines)));
    }

    private static string QuoteArg(string a)
    {
        if (a.Length > 0 && a.IndexOfAny(new[] { ' ', '\t', '"' }) < 0) return a;
        var sb = new StringBuilder("\"");
        var slashes = 0;
        foreach (var c in a)
        {
            if (c == '\\') { slashes++; continue; }
            if (c == '"') { sb.Append('\\', slashes * 2 + 1); slashes = 0; sb.Append('"'); continue; }
            sb.Append('\\', slashes);
            slashes = 0;
            sb.Append(c);
        }
        sb.Append('\\', slashes * 2);
        return sb.Append('"').ToString();
    }

    // ---------- 作业对象：界面进程结束（包括崩溃、被结束）时系统结束核心 ----------

    private void AttachJob()
    {
        try
        {
            job = CreateJobObject(IntPtr.Zero, null);
            if (job == IntPtr.Zero) return;
            var info = new JobExtendedLimit();
            info.Basic.LimitFlags = 0x2000; // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
            if (!SetInformationJobObject(job, 9, ref info, (uint)Marshal.SizeOf(typeof(JobExtendedLimit))))
                Log.Error("设置作业对象失败：" + Marshal.GetLastWin32Error());
            else if (!AssignProcessToJobObject(job, proc.Handle))
                Log.Error("核心加入作业对象失败：" + Marshal.GetLastWin32Error());
        }
        catch (Exception e) { Log.Error("作业对象不可用：" + e.Message); }
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct JobBasicLimit
    {
        public long PerProcessUserTimeLimit;
        public long PerJobUserTimeLimit;
        public uint LimitFlags;
        public UIntPtr MinimumWorkingSetSize;
        public UIntPtr MaximumWorkingSetSize;
        public uint ActiveProcessLimit;
        public UIntPtr Affinity;
        public uint PriorityClass;
        public uint SchedulingClass;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct IoCounters
    {
        public ulong ReadOperationCount, WriteOperationCount, OtherOperationCount, ReadTransferCount, WriteTransferCount, OtherTransferCount;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct JobExtendedLimit
    {
        public JobBasicLimit Basic;
        public IoCounters Io;
        public UIntPtr ProcessMemoryLimit;
        public UIntPtr JobMemoryLimit;
        public UIntPtr PeakProcessMemoryUsed;
        public UIntPtr PeakJobMemoryUsed;
    }

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern IntPtr CreateJobObject(IntPtr attrs, string? name);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool SetInformationJobObject(IntPtr job, int infoClass, ref JobExtendedLimit info, uint length);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool AssignProcessToJobObject(IntPtr job, IntPtr process);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool CloseHandle(IntPtr handle);
}

/// <summary>
/// NDJSON RPC（docs/desktop.md §4.1）：请求带递增 id，响应可乱序；cancel 取消；事件（ev）切回界面线程按到达顺序派发。
/// 响应在读线程上解析（几 MB 的结果集不卡界面），await 的后续代码回到调用方的界面线程。
/// </summary>
internal sealed class RpcClient
{
    private readonly CoreProcess proc;
    private readonly Dispatcher dispatcher;
    private readonly Dictionary<long, TaskCompletionSource<object?>> pending = new();
    private long nextId;
    private bool closed;

    /// <summary>事件（界面线程上）：名称、参数</summary>
    public event Action<string, JObj>? Event;

    public RpcClient(CoreProcess proc, Dispatcher dispatcher)
    {
        this.proc = proc;
        this.dispatcher = dispatcher;
        proc.LineReceived += OnLine;
        proc.Exited += _ => FailAll(new CoreError("core_exited", "核心已退出"));
    }

    public Task<object?> Call(string method, object? p = null, CancellationToken ct = default)
    {
        var tcs = new TaskCompletionSource<object?>(TaskCreationOptions.RunContinuationsAsynchronously);
        long id;
        lock (pending)
        {
            if (closed) return Task.FromException<object?>(new CoreError("core_not_ready", "核心未就绪"));
            // 请求与取消帧共用一个计数器、都用 Interlocked 分配：id 一律是正整数且互不重复（核心只认正整数 id，0 会被当成非法请求忽略）
            id = Interlocked.Increment(ref nextId);
            pending[id] = tcs;
        }
        var msg = new JObj { ["id"] = (double)id, ["m"] = method };
        if (p != null) msg["p"] = p;
        proc.Send(Json.Stringify(msg));
        if (ct.CanBeCanceled)
        {
            var reg = ct.Register(() =>
            {
                bool had;
                lock (pending) had = pending.Remove(id);
                if (!had) return;
                proc.Send(Json.Stringify(Json.O("id", (double)Interlocked.Increment(ref nextId), "m", "cancel", "p", Json.O("target", (double)id))));
                tcs.TrySetCanceled();
            });
            tcs.Task.ContinueWith(_ => reg.Dispose(), TaskScheduler.Default);
        }
        return tcs.Task;
    }

    private void OnLine(string line)
    {
        object? parsed;
        try { parsed = Json.Parse(line); }
        catch (Exception e)
        {
            Log.Error("核心输出不是 JSON：" + e.Message + " · " + (line.Length > 200 ? line.Substring(0, 200) : line));
            return;
        }
        if (parsed is not JObj m) return;
        if (m.Has("ev"))
        {
            var name = m.Str("ev");
            var p = m.Obj("p") ?? new JObj();
            dispatcher.BeginInvoke(DispatcherPriority.Normal, new Action(() =>
            {
                try { Event?.Invoke(name, p); }
                catch (Exception e) { Log.Error($"处理事件 {name} 出错：{e}"); }
            }));
            return;
        }
        var id = m.Long("id", -1);
        TaskCompletionSource<object?>? tcs;
        lock (pending)
        {
            if (!pending.TryGetValue(id, out tcs)) return;
            pending.Remove(id);
        }
        if (m.Obj("e") is { } err) tcs.TrySetException(CoreError.From(err));
        else tcs.TrySetResult(m["r"]);
    }

    private void FailAll(CoreError e)
    {
        List<TaskCompletionSource<object?>> list;
        lock (pending)
        {
            closed = true;
            list = pending.Values.ToList();
            pending.Clear();
        }
        foreach (var t in list) t.TrySetException(e);
    }
}
