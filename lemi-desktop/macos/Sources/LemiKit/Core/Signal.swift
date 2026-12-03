import Foundation

/// 极简的观察者：订阅方以自身为 owner，owner 释放后自动失效（主线程使用）。
public final class Signal<T> {
    // 订阅项用类而不是结构体：Xcode 26.6（Swift 6.3.3）在 -O 下给「泛型类里含 weak 引用的嵌套结构体数组」
    // 生成析构时，EarlyPerfInliner 会崩溃（signal 11）；换成类后析构只是释放引用，不再触发
    private final class Sub {
        weak var owner: AnyObject?
        let fn: (T) -> Void
        init(owner: AnyObject, fn: @escaping (T) -> Void) { self.owner = owner; self.fn = fn }
    }
    private var subs: [Sub] = []

    public init() {}

    public func on(_ owner: AnyObject, _ fn: @escaping (T) -> Void) {
        subs.removeAll { $0.owner == nil }
        subs.append(Sub(owner: owner, fn: fn))
    }

    public func off(_ owner: AnyObject) {
        subs.removeAll { $0.owner == nil || $0.owner === owner }
    }

    public func emit(_ v: T) {
        let list = subs
        for s in list where s.owner != nil { s.fn(v) }
    }
}

public extension Signal where T == Void {
    func emit() { emit(()) }
}

/// 防抖 / 节流：主线程上延迟执行最后一次调用。
public final class Debouncer {
    private var task: Task<Void, Never>?
    private let ms: Int
    public init(ms: Int) { self.ms = ms }

    public func call(_ fn: @escaping () -> Void) {
        task?.cancel()
        let delay = UInt64(ms) * 1_000_000
        task = Task { @MainActor in
            try? await Task.sleep(nanoseconds: delay)
            if Task.isCancelled { return }
            fn()
        }
    }

    public func cancel() { task?.cancel(); task = nil }
}

/// 节流：第一次立即执行，之后间隔内的调用合并为结尾一次。
public final class Throttler {
    private var last: TimeInterval = 0
    private var pending: Task<Void, Never>?
    private let interval: TimeInterval
    private var latest: (() -> Void)?
    public init(ms: Int) { interval = Double(ms) / 1000 }

    public func call(_ fn: @escaping () -> Void) {
        latest = fn
        let now = ProcessInfo.processInfo.systemUptime
        if now - last >= interval, pending == nil {
            last = now
            latest = nil
            fn()
            return
        }
        guard pending == nil else { return }
        let wait = max(0, interval - (now - last))
        pending = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(wait * 1e9))
            guard let self else { return }
            self.pending = nil
            self.last = ProcessInfo.processInfo.systemUptime
            let f = self.latest
            self.latest = nil
            f?()
        }
    }
}

/// 在主线程上异步执行（后台线程回调切回主线程用）。
nonisolated public func onMain(_ fn: @escaping @MainActor @Sendable () -> Void) {
    DispatchQueue.main.async { MainActor.assumeIsolated { fn() } }
}
