import AppKit
import Foundation

/// 核心或服务端返回的错误（docs/desktop.md §4.1：code / message / status / extra）。
public struct CoreError: Error, Sendable, CustomStringConvertible {
    public let code: String
    public let message: String
    public let status: Int
    public let extra: JSON

    public init(code: String, message: String, status: Int = 0, extra: JSON = .null) {
        self.code = code
        self.message = message
        self.status = status
        self.extra = extra
    }

    init(json e: JSON) {
        self.init(code: e["code"].str.isEmpty ? "error" : e["code"].str, message: e["message"].str, status: e["status"].intValue, extra: e["extra"])
    }

    public var description: String { message.isEmpty ? code : message }
    public var isCanceled: Bool { code == "canceled" }
}

/// 把任意错误变成给人看的一句话：英文界面优先用 errors.<code> 词条，其余用服务端说明（同网页版 errorText）。
public func errorText(_ e: Error) -> String {
    if let c = e as? CoreError {
        let key = "errors." + c.code
        if L10n.lang == "en", L10n.has(key) { return tr(key) }
        if !c.message.isEmpty { return c.message }
        return L10n.has(key) ? tr(key) : c.code
    }
    if e is CancellationError { return tr("errors.canceled") }
    return (e as NSError).localizedDescription
}

// MARK: - 管道读写（后台线程）

nonisolated final class PipeWriter: @unchecked Sendable {
    private let queue = DispatchQueue(label: "cn.lemonit.lemi.core.writer")
    private var handle: FileHandle?
    private let lock = NSLock()
    /// 取消请求的 id：核心只认正整数 id（0 会被当作非法请求忽略），取消可能发生在任意线程，
    /// 所以单独从 2^40 起编号，与主线程分配的普通请求 id 不会撞上
    private var cancelID: Int64 = 1 << 40

    func attach(_ h: FileHandle?) { queue.sync { self.handle = h } }

    /// 取消一个进行中的请求：{"id": <新 id>, "m": "cancel", "p": {"target": <请求 id>}}
    func sendCancel(target: Int) {
        lock.lock()
        cancelID += 1
        let id = cancelID
        lock.unlock()
        send(Data("{\"id\":\(id),\"m\":\"cancel\",\"p\":{\"target\":\(target)}}\n".utf8))
    }

    func send(_ data: Data) {
        queue.async {
            guard let h = self.handle else { return }
            do { try h.write(contentsOf: data) } catch { self.handle = nil }
        }
    }
}

nonisolated final class LineReader: @unchecked Sendable {
    private let fd: Int32
    private let onLine: @Sendable ([UInt8]) -> Void
    private let onEOF: @Sendable () -> Void

    init(fd: Int32, onLine: @escaping @Sendable ([UInt8]) -> Void, onEOF: @escaping @Sendable () -> Void) {
        self.fd = fd
        self.onLine = onLine
        self.onEOF = onEOF
    }

    func start(name: String) {
        let t = Thread { [self] in self.run() }
        t.name = name
        t.qualityOfService = .userInitiated
        t.start()
    }

    private func run() {
        var buf = [UInt8](repeating: 0, count: 1 << 16)
        var acc: [UInt8] = []
        while true {
            let n = buf.withUnsafeMutableBytes { read(fd, $0.baseAddress, $0.count) }
            if n < 0 && errno == EINTR { continue }
            if n <= 0 { break }
            var start = 0
            for k in 0..<n where buf[k] == 0x0A {
                if acc.isEmpty {
                    onLine(Array(buf[start..<k]))
                } else {
                    acc.append(contentsOf: buf[start..<k])
                    onLine(acc)
                    acc.removeAll(keepingCapacity: true)
                }
                start = k + 1
            }
            if start < n { acc.append(contentsOf: buf[start..<n]) }
        }
        if !acc.isEmpty { onLine(acc) }
        onEOF()
    }
}

/// 标准错误的最后若干行（核心崩溃时给人看原因）。
nonisolated final class TailBuffer: @unchecked Sendable {
    private let lock = NSLock()
    private var lines: [String] = []
    func add(_ s: String) {
        lock.lock(); defer { lock.unlock() }
        lines.append(s)
        if lines.count > 200 { lines.removeFirst(lines.count - 200) }
    }
    func text(last n: Int) -> String {
        lock.lock(); defer { lock.unlock() }
        return lines.suffix(n).joined(separator: "\n")
    }
}

// MARK: - 核心进程与 RPC

/// 公共核心 lemi-core 的进程管理与 NDJSON RPC 客户端（docs/desktop.md §2、§4）。
/// 后台线程读核心输出并解析 JSON，切回主线程派发；请求一律 async/await，Task 取消即发 cancel。
public final class Core {
    public static let shared = Core()

    public enum State: Equatable {
        case idle, starting, ready
        case failed(String)   // 找不到核心或握手失败
        case exited(String)   // 运行中意外退出
    }

    public private(set) var state: State = .idle
    public let stateChanged = Signal<State>()
    /// core.hello 的返回：version、data_dir、servers、settings…
    public private(set) var hello: JSON = .null
    public private(set) var dataDir: String?
    public private(set) var binaryPath: String?
    public private(set) var stderrTail = ""

    private var process: Process?
    /// 核心进程号（诊断信息与联调测试用）
    public var pid: Int32? { process?.processIdentifier }
    private let writer = PipeWriter()
    private let tail = TailBuffer()
    private var nextID = 1
    private var pending: [Int: CheckedContinuation<JSON, Error>] = [:]
    private var handlers: [String: [(owner: WeakBox, fn: (JSON) -> Void)]] = [:]
    private var expectingExit = false
    private var launchArgs: (dataDir: String?, lang: String) = (nil, "zh-CN")

    private struct WeakBox { weak var o: AnyObject? }

    private init() {}

    // MARK: 启动

    /// 找核心程序：LEMI_CORE 环境变量 → Lemi.app/Contents/Helpers/lemi-core → 与界面程序同目录的 lemi-core。
    public static func locateBinary() -> String? {
        let fm = FileManager.default
        if let p = ProcessInfo.processInfo.environment["LEMI_CORE"], !p.isEmpty, fm.isExecutableFile(atPath: p) { return p }
        let helpers = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/lemi-core").path
        if fm.isExecutableFile(atPath: helpers) { return helpers }
        if let exe = Bundle.main.executableURL?.deletingLastPathComponent().appendingPathComponent("lemi-core").path,
           fm.isExecutableFile(atPath: exe) { return exe }
        return nil
    }

    /// 拉起核心并握手；之后加载文案、图标、颜色表。
    public func start(dataDir: String?, lang: String) async throws {
        launchArgs = (dataDir, lang)
        setState(.starting)
        guard let bin = Core.locateBinary() else {
            let msg = tr("client.core.not_found")
            setState(.failed(msg))
            throw CoreError(code: "core_not_ready", message: msg)
        }
        binaryPath = bin
        var args = ["desktop", "--rpc", "stdio", "--lang", lang]
        if let d = dataDir { args += ["--data", d] }
        try launch(bin, args)
        do {
            var p: JSON = [
                "ui": "macos",
                "ui_version": JSON(AppInfo.version),
                "os_version": JSON(ProcessInfo.processInfo.operatingSystemVersionString),
                "lang": JSON(lang),
                "theme": JSON(Theme.isDark ? "dark" : "light"),
                "metrics": Metrics.current(),
            ]
            if let k = AppInfo.installKind { p["install_kind"] = JSON(k) }
            hello = try await call("core.hello", p)
            self.dataDir = hello["data_dir"].string ?? dataDir
            setState(.ready)
        } catch {
            let msg = errorText(error)
            setState(.failed(msg))
            throw error
        }
    }

    /// 核心崩溃后「重新启动」：重新握手，由调用方重新加载服务器与界面数据。
    public func restart() async throws {
        stopProcess()
        try await start(dataDir: launchArgs.dataDir, lang: launchArgs.lang)
    }

    private func launch(_ bin: String, _ args: [String]) throws {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: bin)
        p.arguments = args
        var env = ProcessInfo.processInfo.environment
        env["LEMI_DESKTOP_UI"] = "macos"
        p.environment = env
        let inPipe = Pipe(), outPipe = Pipe(), errPipe = Pipe()
        p.standardInput = inPipe
        p.standardOutput = outPipe
        p.standardError = errPipe
        let tail = self.tail
        p.terminationHandler = { proc in
            let status = proc.terminationStatus
            onMain { Core.shared.processExited(status: status) }
        }
        expectingExit = false
        try p.run()
        process = p
        writer.attach(inPipe.fileHandleForWriting)
        LineReader(fd: outPipe.fileHandleForReading.fileDescriptor, onLine: { bytes in
            guard !bytes.isEmpty else { return }
            let msg: JSON
            do {
                msg = try bytes.withUnsafeBufferPointer { try JSON.parse(bytes: $0) }
            } catch {
                tail.add("[界面] 无法解析核心输出：\(error)")
                return
            }
            onMain { Core.shared.dispatch(msg) }
        }, onEOF: {}).start(name: "lemi.core.stdout")
        LineReader(fd: errPipe.fileHandleForReading.fileDescriptor, onLine: { bytes in
            let s = String(decoding: bytes, as: UTF8.self)
            tail.add(s)
            FileHandle.standardError.write(Data((s + "\n").utf8))
        }, onEOF: {}).start(name: "lemi.core.stderr")
    }

    private func processExited(status: Int32) {
        process = nil
        writer.attach(nil)
        stderrTail = tail.text(last: 30)
        let err = CoreError(code: "core_not_ready", message: tr("client.core.exited"))
        let waiting = pending
        pending.removeAll()
        for (_, c) in waiting { c.resume(throwing: err) }
        if expectingExit { setState(.idle); return }
        setState(.exited(tr("client.core.exited_desc", ["code": String(status)])))
    }

    private func stopProcess() {
        expectingExit = true
        writer.attach(nil)
        process?.terminate()
        process = nil
    }

    /// 正常退出：通知核心关闭（停止对外服务、回滚未提交事务、写快照），最多等 timeout 秒。
    public func shutdown(timeout: Double = 3) async {
        guard process != nil, state == .ready else { stopProcess(); return }
        expectingExit = true
        _ = try? await withTimeout(timeout) { try await self.call("core.shutdown") }
        let deadline = Date().addingTimeInterval(timeout)
        while process?.isRunning == true, Date() < deadline {
            try? await Task.sleep(nanoseconds: 50_000_000)
        }
        stopProcess()
    }

    private func setState(_ s: State) {
        state = s
        stateChanged.emit(s)
    }

    // MARK: 请求

    /// 调用一个核心方法。Task 被取消时发 cancel（核心回 canceled）。
    @discardableResult
    public func call(_ method: String, _ params: JSON = [:]) async throws -> JSON {
        if Task.isCancelled { throw CancellationError() }
        guard process != nil else { throw CoreError(code: "core_not_ready", message: tr("errors.core_not_ready")) }
        let id = nextID
        nextID += 1
        var req: JSON = ["id": JSON(id), "m": JSON(method)]
        req["p"] = params
        var data = req.encodedData()
        data.append(0x0A)
        let writer = self.writer
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (c: CheckedContinuation<JSON, Error>) in
                pending[id] = c
                writer.send(data)
            }
        } onCancel: {
            writer.sendCancel(target: id)
        }
    }

    private func dispatch(_ msg: JSON) {
        if let ev = msg["ev"].string {
            let p = msg["p"]
            if var list = handlers[ev] {
                list.removeAll { $0.owner.o == nil }
                handlers[ev] = list
                for h in list { h.fn(p) }
            }
            return
        }
        guard let id = msg["id"].int, let c = pending.removeValue(forKey: id) else { return }
        let e = msg["e"]
        if !e.isNull { c.resume(throwing: CoreError(json: e)) } else { c.resume(returning: msg["r"]) }
    }

    /// 订阅核心事件（server.state、server.event、file.progress、service.state、core.log），owner 释放后自动失效。
    public func on(_ event: String, owner: AnyObject, _ fn: @escaping (JSON) -> Void) {
        handlers[event, default: []].append((WeakBox(o: owner), fn))
    }

    public var isRunning: Bool { process != nil }
}

/// 给异步操作加超时。
public func withTimeout<T: Sendable>(_ seconds: Double, _ op: @escaping @Sendable () async throws -> T) async throws -> T {
    try await withThrowingTaskGroup(of: T.self) { g in
        g.addTask { try await op() }
        g.addTask {
            try await Task.sleep(nanoseconds: UInt64(seconds * 1e9))
            throw CoreError(code: "timeout", message: "timeout")
        }
        let v = try await g.next()!
        g.cancelAll()
        return v
    }
}

/// 界面程序自身的信息。
public enum AppInfo {
    /// 本机的 IANA 时区（core.hello 的 timezone，定时备份、健康检查等时区设置的默认值）；核心取不到时（timezone_guessed）用系统时区
    public static var timezone: String {
        let h = Core.shared.hello
        if let tz = h["timezone"].string, !tz.isEmpty, !h["timezone_guessed"].boolValue { return tz }
        return TimeZone.current.identifier
    }
    public static var version: String {
        (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String) ?? "0.0.0-dev"
    }
    public static var build: String {
        (Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String) ?? "dev"
    }
    /// 在线升级的安装方式（docs/desktop.md §11.4）：从 Lemi.app 运行、用的是包里自带的核心时为 app_bundle；
    /// 开发运行（swift run、.build 里的程序、LEMI_CORE 指定核心）不报，核心据此不提供在线安装。
    public static var installKind: String? {
        guard Bundle.main.bundleURL.pathExtension == "app", ProcessInfo.processInfo.environment["LEMI_CORE"] == nil,
              Core.locateBinary() == Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/lemi-core").path else { return nil }
        return "app_bundle"
    }
}
