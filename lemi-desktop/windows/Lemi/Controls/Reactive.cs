using System.Runtime.CompilerServices;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Threading;

namespace Lemi;

/// <summary>
/// 可观察的界面状态。界面区域用 Watch(owner, action) 订阅：只弱引用 owner，owner 被丢弃后订阅自动失效。Notify 在界面线程调用。
/// </summary>
internal class Observable
{
    private static readonly ConditionalWeakTable<object, Dictionary<Observable, List<Action>>> Handlers = new();
    private readonly List<WeakReference> watchers = new();

    public void Watch(object owner, Action onChange)
    {
        var map = Handlers.GetOrCreateValue(owner);
        if (!map.TryGetValue(this, out var list))
        {
            list = new List<Action>();
            map[this] = list;
            watchers.Add(new WeakReference(owner));
        }
        if (!list.Contains(onChange)) list.Add(onChange);
    }

    public void Unwatch(object owner)
    {
        if (Handlers.TryGetValue(owner, out var map)) map.Remove(this);
    }

    public void Notify()
    {
        if (watchers.Count == 0) return;
        var alive = new List<object>(watchers.Count);
        watchers.RemoveAll(w =>
        {
            var o = w.Target;
            if (o == null) return true;
            alive.Add(o);
            return false;
        });
        foreach (var o in alive)
        {
            if (!Handlers.TryGetValue(o, out var map) || !map.TryGetValue(this, out var list)) continue;
            foreach (var a in list.ToArray())
            {
                try { a(); }
                catch (Exception e) { Log.Error("界面刷新出错：" + e); }
            }
        }
    }
}

/// <summary>界面线程工具：投递、合并刷新、延时、异步任务出错提示、自测时抽空处理消息。</summary>
internal static class Ui
{
    public static Dispatcher Dispatcher = Dispatcher.CurrentDispatcher;
    private static readonly HashSet<object> Pending = new();

    /// <summary>异步动作里未处理的异常显示到这里（主窗口设置；没有时只记日志）</summary>
    public static Action<Exception>? ErrorSink;

    public static void Init()
    {
        Dispatcher = Dispatcher.CurrentDispatcher;
        SynchronizationContext.SetSynchronizationContext(new DispatcherSynchronizationContext(Dispatcher));
    }

    public static bool OnUiThread => Dispatcher.CheckAccess();

    public static void Post(Action a, DispatcherPriority priority = DispatcherPriority.Normal)
    {
        Dispatcher.BeginInvoke(priority, new Action(() =>
        {
            try { a(); }
            catch (Exception e) { Log.Error("界面回调出错：" + e); }
        }));
    }

    /// <summary>同一 key 在下一次处理前只执行一次</summary>
    public static void Coalesce(object key, Action a, DispatcherPriority priority = DispatcherPriority.Background)
    {
        lock (Pending)
        {
            if (!Pending.Add(key)) return;
        }
        Dispatcher.BeginInvoke(priority, new Action(() =>
        {
            lock (Pending) Pending.Remove(key);
            try { a(); }
            catch (Exception e) { Log.Error("界面刷新出错：" + e); }
        }));
    }

    public static DispatcherTimer After(int ms, Action a)
    {
        var t = new DispatcherTimer(DispatcherPriority.Normal, Dispatcher) { Interval = TimeSpan.FromMilliseconds(Math.Max(1, ms)) };
        t.Tick += (_, _) =>
        {
            t.Stop();
            try { a(); }
            catch (Exception e) { Log.Error("定时回调出错：" + e); }
        };
        t.Start();
        return t;
    }

    public static DispatcherTimer Every(int ms, Action a)
    {
        var t = new DispatcherTimer(DispatcherPriority.Background, Dispatcher) { Interval = TimeSpan.FromMilliseconds(ms) };
        t.Tick += (_, _) =>
        {
            try { a(); }
            catch (Exception e) { Log.Error("定时回调出错：" + e); }
        };
        t.Start();
        return t;
    }

    /// <summary>界面线程上跑一个异步动作；未处理的异常交给 ErrorSink（就地提示）</summary>
    public static async void Run(Func<Task> f)
    {
        try { await f(); }
        catch (OperationCanceledException) { }
        catch (Exception e)
        {
            Log.Error("异步动作出错：" + e.Message);
            ErrorSink?.Invoke(e);
        }
    }

    /// <summary>处理完当前排队的消息（自测用）</summary>
    public static void DoEvents()
    {
        var frame = new DispatcherFrame();
        Dispatcher.BeginInvoke(DispatcherPriority.ContextIdle, new DispatcherOperationCallback(f =>
        {
            ((DispatcherFrame)f).Continue = false;
            return null;
        }), frame);
        Dispatcher.PushFrame(frame);
    }

    public static void Pump(int ms)
    {
        var end = DateTime.UtcNow.AddMilliseconds(ms);
        do
        {
            DoEvents();
            Thread.Sleep(5);
        } while (DateTime.UtcNow < end);
        DoEvents();
    }

    public static bool WaitFor(Func<bool> cond, int timeoutMs)
    {
        var end = DateTime.UtcNow.AddMilliseconds(timeoutMs);
        while (DateTime.UtcNow < end)
        {
            DoEvents();
            if (cond()) return true;
            Thread.Sleep(10);
        }
        DoEvents();
        return cond();
    }

    /// <summary>在界面线程上同步等待一个任务（自测用：期间照常处理消息）</summary>
    public static T Wait<T>(Task<T> t, int timeoutMs = 30000)
    {
        WaitFor(() => t.IsCompleted, timeoutMs);
        if (!t.IsCompleted) throw new TimeoutException("等待超时");
        return t.GetAwaiter().GetResult();
    }

    public static void Wait(Task t, int timeoutMs = 30000)
    {
        WaitFor(() => t.IsCompleted, timeoutMs);
        if (!t.IsCompleted) throw new TimeoutException("等待超时");
        t.GetAwaiter().GetResult();
    }
}

/// <summary>按需重建内容的区域：Build 返回当前状态对应的子元素，Invalidate 合并到下一次消息处理时重建。</summary>
internal sealed class Region : Border
{
    private readonly Func<UIElement?> build;

    public Region(Func<UIElement?> build, bool immediate = true)
    {
        this.build = build;
        if (immediate) Refresh();
    }

    public void Refresh()
    {
        UIElement? c;
        try { c = build(); }
        catch (Exception e)
        {
            Log.Error("区域构建出错：" + e);
            c = new TextBlock { Text = e.Message, TextWrapping = TextWrapping.Wrap, Margin = new Thickness(8) };
        }
        Detach(c);
        Child = c;
    }

    public void Invalidate() => Ui.Coalesce(this, Refresh);

    /// <summary>重建时常驻控件会挂到新的父元素，先从旧父元素上摘下来</summary>
    public static void Detach(UIElement? e)
    {
        if (e is not FrameworkElement fe || fe.Parent == null) return;
        switch (fe.Parent)
        {
            case Panel p: p.Children.Remove(fe); break;
            case Decorator d: d.Child = null; break;
            case ContentControl cc: cc.Content = null; break;
            case ContentPresenter cp: cp.Content = null; break;
        }
    }

    public Region On(params Observable?[] sources)
    {
        foreach (var s in sources) s?.Watch(this, Invalidate);
        return this;
    }
}
