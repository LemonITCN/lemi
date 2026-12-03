import AppKit

/// PostgreSQL 的专属界面。
enum PostgresUI {
    static func register() {}

    /// 自测：用构造的数据离屏画出专属界面（SelfTest.snapshot / sheetSnapshot），示例库是 SQLite，没有真的 postgres 连接
    static func selfTest(_ content: NSView, server: String, ws: String) async {}
}
