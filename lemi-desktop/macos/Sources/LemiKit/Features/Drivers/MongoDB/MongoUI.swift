import AppKit

/// MongoDB 的专属界面（整篇文档编辑、行菜单、集合菜单、结构页、新建库与集合的参数）。
enum MongoUI {
    static func register() {}

    /// 自测：用构造的数据离屏画出专属界面（SelfTest.snapshot / sheetSnapshot），示例库是 SQLite，没有真的 mongodb 连接
    static func selfTest(_ content: NSView, server: String, ws: String) async {}
}
