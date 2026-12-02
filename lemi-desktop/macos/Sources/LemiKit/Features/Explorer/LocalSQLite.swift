import AppKit

/// 本机 SQLite 文件（docs/desktop.md §5.3）：像 Navicat 一样直接打开这台电脑上任意位置的 .sqlite/.db，就地读写、不复制。
/// 「打开 SQLite 文件」菜单、拖进窗口或程序坞图标、系统「打开方式」都走这里：建（或复用同路径的）本机连接
/// `{driver: sqlite, params: {file_mode: "local_path", path: 绝对路径}}`，然后在对象树里选中并展开。
/// 这类连接只能由本机所有者经进程内通道创建，所以只建在「本机」服务器下。
enum LocalSQLite {
    static let extensions = ["sqlite", "sqlite3", "db", "db3"]

    /// 按扩展名或文件头（`SQLite format 3\0`）判断是不是 SQLite 数据库文件。
    static func looksLikeSQLite(_ path: String) -> Bool {
        if extensions.contains((path as NSString).pathExtension.lowercased()) { return true }
        guard let h = FileHandle(forReadingAtPath: path) else { return false }
        defer { try? h.close() }
        return h.readData(ofLength: 16) == Data("SQLite format 3\u{0}".utf8)
    }

    /// 文件路径规范化（解析符号链接），用来判断「同一个文件」。
    static func canonical(_ path: String) -> String {
        URL(fileURLWithPath: path).standardizedFileURL.resolvingSymlinksInPath().path
    }

    /// 连接是不是本机 SQLite 文件连接。
    static func isLocalFile(_ c: Conn) -> Bool { c.driver == "sqlite" && c.params["file_mode"].str == "local_path" }

    /// 菜单「打开 SQLite 文件…」：可多选。
    static func choose(window: NSWindow?) {
        let p = NSOpenPanel()
        p.allowsMultipleSelection = true
        p.canChooseDirectories = false
        p.allow(extensions: extensions)
        let done: (NSApplication.ModalResponse) -> Void = { r in
            guard r == .OK else { return }
            let paths = p.urls.map { $0.path }
            MainActor.assumeIsolated { Task { for f in paths { await open(f, window: window) } } }
        }
        if let w = window { p.beginSheetModal(for: w, completionHandler: done) } else { done(p.runModal()) }
    }

    /// 建（或复用同路径的）本机连接并在对象树里展开。
    static func open(_ path: String, window: NSWindow?) async {
        do {
            let r = try await ensureConnection(path)
            ClientSettings.shared.addRecentFile(canonical(path))
            await reveal("local", r.ws, r.id)
        } catch {
            Toast.error(error, in: window)
        }
    }

    /// 找到指向同一个文件的本机连接，没有就新建（放在当前选中的本机工作空间，没有就放第一个）。
    static func ensureConnection(_ path: String) async throws -> (ws: String, id: String, created: Bool) {
        let st = Store.shared
        guard let local = st.local, local.isConnected else { throw CoreError(code: "core_not_ready", message: tr("errors.core_not_ready")) }
        let real = canonical(path)
        for w in local.workspaces {
            let list = try await st.loadConns(local.id, w.id)
            if let c = list.first(where: { isLocalFile($0) && canonical($0.params["path"].str) == real }) { return (w.id, c.id, false) }
        }
        guard let ws = (st.context?.server == local.id ? st.context?.ws : nil) ?? local.workspaces.first?.id else {
            throw CoreError(code: "not_found", message: tr("mac.tree.noWorkspace"))
        }
        let c = try await API.post(local.id, "/workspaces/\(ws)/connections", [
            "name": JSON((real as NSString).lastPathComponent),
            "driver": "sqlite",
            "params": ["file_mode": "local_path", "path": JSON(real)],
        ])
        _ = try? await st.loadConns(local.id, ws, force: true)
        return (ws, c["id"].str, true)
    }

    private static func reveal(_ server: String, _ ws: String, _ connId: String) async {
        guard let main = LemiApp.delegate?.main else { return }
        main.showWindow(nil)
        await main.sidebar.reveal(server: server, ws: ws, connId: connId, expand: true)
    }
}
