import AppKit

/// 客户端在线升级（docs/desktop.md §11.4）。状态放在这里，「偏好设置 → 关于」与菜单「检查更新…」共用：
/// - 检查：启动后与打开「关于」时 update.check {}（设置 check_update 开着才调；核心按 6 小时节流、失败不报错），
///   「检查更新」按钮 update.check {refresh: true}（失败显示原因）；
/// - 下载：update.download {op}，进度来自 file.progress，可取消；签名 / 哈希不对回 update_bad_signature；check 带回 downloaded 时跳过下载；
/// - 安装：先做退出前的确认，再 update.apply {path, pid}，回 quit 立即退出（替换程序已由核心启动，界面不再启动它）；
///   回 manual（deb / rpm）时显示命令。
final class Updater {
    static let shared = Updater()
    let changed = Signal<Void>()

    /// update.check 的结果
    private(set) var info: JSON = .null
    private(set) var checking = false
    /// 手动检查失败的原因
    private(set) var checkError = ""
    private(set) var downloading = false
    private(set) var done: Double = 0
    private(set) var total: Double = -1
    private(set) var downloadError = ""
    private(set) var badSignature = false
    /// 已下载并校验过的安装包路径（可以直接安装）
    private(set) var downloaded = ""
    /// update.apply 回 manual 时的 {command, message}
    private(set) var manual: JSON = .null
    private(set) var applying = false
    private var op = ""
    private var downloadTask: Task<Void, Never>?
    private var attached = false
    private var shownHello = Set<String>()

    var newer: Bool { info["newer"].boolValue }
    var percent: Int? { total > 0 ? min(100, Int((done / total * 100).rounded(.down))) : nil }

    func attach() {
        guard !attached else { return }
        attached = true
        Store.shared.fileProgress.on(self) { [weak self] p in
            guard let self, !self.op.isEmpty, p["op"].str == self.op else { return }
            self.done = p["done"].double ?? 0
            if let t = p["total"].double, t > 0 { self.total = t }
            self.changed.emit(())
        }
    }

    /// 自动检查：设置开着才调（不带 refresh，核心决定要不要联网）
    func autoCheck() {
        guard ClientSettings.shared.checkUpdate, !checking else { return }
        Task { await check(refresh: false) }
    }

    func check(refresh: Bool) async {
        attach()
        checking = true
        if refresh { checkError = "" }
        changed.emit(())
        do {
            let r = try await Core.shared.call("update.check", refresh ? ["refresh": true] : [:])
            info = r
            if !r["downloaded"].str.isEmpty { downloaded = r["downloaded"].str }
        } catch {
            if refresh { checkError = errorText(error) }
        }
        checking = false
        changed.emit(())
    }

    func download() {
        guard !downloading, info["can_install"].boolValue else { return }
        attach()
        if !info["downloaded"].str.isEmpty {
            downloaded = info["downloaded"].str
            changed.emit(())
            return
        }
        op = "update-" + UUID().uuidString
        downloading = true
        done = 0
        total = info["asset"]["size"].double ?? -1
        downloadError = ""
        badSignature = false
        manual = .null
        changed.emit(())
        let op = self.op
        downloadTask = Task { [weak self] in
            var path = "", failure = "", bad = false
            do {
                let r = try await Core.shared.call("update.download", ["op": JSON(op)])
                path = r["path"].str
            } catch let e as CoreError where e.code == "update_bad_signature" {
                bad = true
            } catch let e as CoreError where e.code == "canceled" {
            } catch is CancellationError {
            } catch {
                failure = errorText(error)
            }
            guard let self else { return }
            self.downloaded = path
            self.badSignature = bad
            self.downloadError = failure
            self.downloading = false
            self.op = ""
            self.changed.emit(())
        }
    }

    /// 取消下载：取消请求（核心回 canceled，不留半截文件）
    func cancelDownload() { downloadTask?.cancel() }

    /// 安装：自动替换的先确认退出（未提交的改动等），再交给核心；收到 quit 立即退出
    func install(in window: NSWindow?) {
        guard !downloaded.isEmpty, !applying else { return }
        Task {
            let restart = info["action"].str != "manual"
            if restart {
                guard await LemiApp.delegate?.confirmQuitForUpdate(in: window) ?? true else { return }
            }
            applying = true
            downloadError = ""
            changed.emit(())
            do {
                let r = try await Core.shared.call("update.apply", ["path": JSON(downloaded), "pid": JSON(Int(ProcessInfo.processInfo.processIdentifier))])
                if r["action"].str == "quit" {
                    await LemiApp.delegate?.quitForUpdate()
                    return
                }
                manual = r
            } catch let e as CoreError where e.code == "update_bad_signature" {
                badSignature = true
                downloaded = ""
            } catch {
                downloadError = errorText(error)
            }
            applying = false
            changed.emit(())
        }
    }

    /// core.hello 带回的上次更新结果：成功「已更新到 x」，失败「上次更新没有完成：原因」（同一结果只提示一次）
    func helloNotice(in window: NSWindow?) {
        let h = Core.shared.hello
        let ok = h["updated"], bad = h["update_error"]
        if ok.isObject, shownHello.insert("ok:" + ok["at"].str).inserted {
            Toast.success(tr("client.update.updated", ["version": ok["to"].str]), in: window)
        }
        if bad.isObject, shownHello.insert("err:" + bad["at"].str).inserted {
            Toast.show(tr("client.update.install_failed", ["error": bad["message"].str]), kind: "error", in: window)
        }
    }

    /// 自测用：直接套一份检查结果（不联网），画出「有新版本」的样子
    func preview(_ r: JSON) {
        info = r
        changed.emit(())
    }

    /// 「检查更新」按钮的文字：菜单项「检查更新…」去掉省略号（按钮不开对话框）
    static var checkTitle: String {
        var t = tr("menu.check_update")
        while let last = t.last, last == "…" || last == "." { t.removeLast() }
        return t
    }
}

/// 更新内容（发布说明，Markdown 经 md.parse）：固定宽度，超过 220pt 在框里滚动
final class ReleaseNotesView: NSView {
    private let md = MarkdownView()
    private let scroll = NSScrollView()
    private var height: NSLayoutConstraint!
    private let width: CGFloat

    init(width: CGFloat) {
        self.width = width
        super.init(frame: .zero)
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.documentView = md
        pin(scroll)
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: width).isActive = true
        height = heightAnchor.constraint(equalToConstant: 20)
        height.isActive = true
        md.compact = true
        md.onHeightChange = { [weak self] in self?.relayout() }
    }
    required init?(coder: NSCoder) { fatalError() }

    func set(_ text: String) { md.setMarkdown(text) }

    private func relayout() {
        let w = width - 14
        let h = md.measure(width: w)
        md.frame = NSRect(x: 0, y: 0, width: w, height: h)
        height.constant = min(max(h, 16), 220)
    }
}
