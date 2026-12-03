import AppKit

/// Elasticsearch 的专属界面（docs/drivers/elasticsearch.md §12，同网页版 src/drivers/elasticsearch/ui.ts）：
/// - 结构标签 ESStructureTab（概览、映射、设置、别名、模板定义）；
/// - 动作 new_index 换成新建索引对话框（在模板文件夹上为新建模板）；
/// - 对象树菜单：索引的打开 / 关闭、刷新、落盘、强制合并、清缓存、重建、添加别名，数据流与有写索引的别名的滚动，模板文件夹的新建模板；
/// - 表格与控制台结果的行菜单「编辑文档（JSON）」/「查看文档（JSON）」。
/// 修改一律走 POST /designer 或 /actions 先预览后执行（PlanSheet）。
enum ESUI {
    static func register() {
        DriverUIRegistry.register("elasticsearch", DriverUI(
            structure: { ESStructureTab(tab: $0) },
            menu: { nodeMenu($0) },
            actions: ["new_index": { newIndex($0) }],
            rowMenu: { rowMenu($0) }
        ))
    }

    /// 动作的对象：库（ES 固定为 _）、对象名（节点的 ref.table）、显示名
    struct Target {
        var db: String
        var table: String
        var name: String
    }

    // MARK: 先预览后执行

    /// 预览并执行一个 /designer 或 /actions 请求；onDone 收到执行响应（取消或失败不调用）
    static func openPlan(server: String, conn: Conn, window: NSWindow?, title: String, path: String, body: JSON, danger: Bool = false, confirmName: String = "",
                         onDone: @escaping (JSON) -> Void) {
        PlanSheet(server: server, conn: conn, title: title, path: path, body: body, danger: danger, confirmName: confirmName, onDone: onDone)
            .present(on: window, size: NSSize(width: 620, height: 460))
    }

    /// 对象（索引、别名、数据流）上的驱动动作：有参数时先填表单，再预览执行（同网页版 runEsAction）
    static func runAction(server: String, conn: Conn, window: NSWindow?, target: Target, action: String, fields: [ESField] = [], onDone: @escaping () -> Void) {
        let title = tr("es.act." + action, ["name": target.name.isEmpty ? target.table : target.name])
        // 关闭索引后不能读写：按危险操作（执行按钮标红，要输入索引名确认）
        let danger = action == "es_close"
        let go = { (params: JSON, win: NSWindow?) in
            openPlan(server: server, conn: conn, window: win, title: title, path: "/actions",
                     body: ["action": JSON(action), "db": JSON(target.db.isEmpty ? "_" : target.db), "table": JSON(target.table), "params": params],
                     danger: danger, confirmName: "") { _ in onDone() }
        }
        if fields.isEmpty {
            go([:], window)
            return
        }
        ESActionSheet(title: title, fields: fields) { params, win in go(params, win) }.present(on: window, size: ESActionSheet.size(fields))
    }

    // MARK: 动作参数（同网页版 reindexFields / aliasFields / forcemergeFields）

    static func reindexFields() -> [ESField] {
        [ESField(key: "dest", label: tr("es.field.dest"), type: "text", required: true),
         ESField(key: "query", label: tr("es.field.query"), type: "json", placeholder: #"{"match_all": {}}"#),
         ESField(key: "op_type", label: tr("es.field.op_type"), type: "select", value: "index",
                 options: [("index", tr("es.field.opIndex")), ("create", tr("es.field.opCreate"))])]
    }

    static func aliasFields() -> [ESField] {
        [ESField(key: "name", label: tr("es.field.name"), type: "text", required: true),
         ESField(key: "body", label: tr("es.field.body"), type: "json", placeholder: #"{"filter": {"term": {"status": "active"}}, "is_write_index": false}"#)]
    }

    static func forcemergeFields() -> [ESField] {
        [ESField(key: "max_num_segments", label: tr("es.field.max_num_segments"), type: "number", placeholder: "1")]
    }

    // MARK: 对象树

    /// 索引、数据流、别名节点与模板文件夹的额外菜单（同网页版 nodeMenu）；没有写权限时没有
    static func nodeMenu(_ ctx: NodeContext, canWrite: Bool? = nil) -> [NSMenuItem] {
        guard canWrite ?? ctx.canWrite else { return [] }
        let n = ctx.node
        let ref = n["ref"]["table"].str
        let target = Target(db: n["ref"]["db"].str.isEmpty ? "_" : n["ref"]["db"].str, table: ref.isEmpty ? n["name"].str : ref, name: n["name"].str)
        func act(_ action: String, _ fields: [ESField] = []) -> () -> Void {
            { runAction(server: ctx.server, conn: ctx.conn, window: ctx.window, target: target, action: action, fields: fields) { ctx.refresh() } }
        }
        let kind = n["kind"].str
        if kind == "folder" && n["group"].str == "templates" {
            return [menuItem(tr("es.menu.newTemplate"), icon: "plus") { newTemplate(ctx) }]
        }
        if kind == "index" {
            let closed = n["badge"].str == "closed"
            return [
                closed ? menuItem(tr("es.menu.open"), icon: "unlock", act("es_open")) : menuItem(tr("es.menu.close"), icon: "lock", act("es_close")),
                menuItem(tr("es.menu.refresh"), icon: "refresh", enabled: !closed, act("es_refresh")),
                menuItem(tr("es.menu.flush"), icon: "save", enabled: !closed, act("es_flush")),
                menuItem(tr("es.menu.forcemerge"), icon: "collapse", enabled: !closed, act("es_forcemerge", forcemergeFields())),
                menuItem(tr("es.menu.clearCache"), icon: "filter-x", enabled: !closed, act("es_clear_cache")),
                menuItem(tr("es.menu.reindex"), icon: "duplicate", enabled: !closed, act("es_reindex", reindexFields())),
                menuItem(tr("es.menu.addAlias"), icon: "link", act("es_add_alias", aliasFields())),
            ]
        }
        // 数据流，以及有写索引的别名（badge「写」）可以滚动
        if kind == "datastream" || (kind == "alias" && !n["badge"].str.isEmpty) {
            return [menuItem(tr("es.menu.rollover"), icon: "redo", act("es_rollover"))]
        }
        return []
    }

    /// 动作 new_index：索引文件夹上新建索引，模板文件夹上新建模板
    static func newIndex(_ ctx: NodeContext) {
        if ctx.node["kind"].str == "folder" && ctx.node["group"].str == "templates" {
            newTemplate(ctx)
            return
        }
        ESCreateIndexSheet(server: ctx.server, conn: ctx.conn) { ctx.refresh() }.present(on: ctx.window, size: ESCreateIndexSheet.size)
    }

    static func newTemplate(_ ctx: NodeContext) {
        ESTemplateSheet(server: ctx.server, conn: ctx.conn) { ctx.refresh() }.present(on: ctx.window, size: ESTemplateSheet.size)
    }

    // MARK: 行菜单

    /// 表格与控制台结果的行菜单：编辑（或查看）整篇文档；键用 _id、_index、_routing（同网页版 rowMenu）
    static func rowMenu(_ ctx: RowContext) -> [NSMenuItem] {
        guard !ctx.table.isEmpty, ctx.row["_id"] != nil, let key = ESForms.rowKey(ctx.row, keyCols: ctx.keyCols) else { return [] }
        return [menuItem(tr(ctx.editable ? "es.menu.editDoc" : "es.menu.viewDoc"), icon: "code") {
            ESDocSheet(server: ctx.server, conn: ctx.conn, db: ctx.db.isEmpty ? "_" : ctx.db, table: ctx.table, catalog: ctx.catalog, key: key,
                       editable: ctx.editable) { ctx.reload() }
                .present(on: ctx.window, size: ESDocSheet.size)
        }]
    }
}
