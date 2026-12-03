import AppKit

/// Redis 的专属界面（键视图、新建键、按模式删除、清空库、监控的大键分析与慢日志、库显示名）。
enum RedisUI {
    static func register() {}

    /// 自测：用构造的数据离屏画出专属界面（SelfTest.snapshot / sheetSnapshot），示例库是 SQLite，没有真的 redis 连接
    static func selfTest(_ content: NSView, server: String, ws: String) async {}
}
