import AppKit

/// Elasticsearch 的专属界面（索引结构页、新建索引与模板、整篇 _source 编辑、索引菜单）。
enum ESUI {
    static func register() {}

    /// 自测：用构造的数据离屏画出专属界面（SelfTest.snapshot / sheetSnapshot），示例库是 SQLite，没有真的 elasticsearch 连接
    static func selfTest(_ content: NSView, server: String, ws: String) async {}
}
