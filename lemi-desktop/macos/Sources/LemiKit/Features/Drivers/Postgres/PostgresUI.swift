import AppKit

/// PostgreSQL 的专属界面：没有单独登记的视图（对象树的新分组、分区展开、函数重载走通用 /nav；
/// 控制台的数据库下拉、设计器的 identity / USING / 排序规则 / 表空间 / 自增起点 / 检查约束在通用代码里按方言处理）。
enum PostgresUI {
    static func register() {}

    /// 自测：用构造的表结构离屏画出设计器的 PostgreSQL 字段（示例库是 SQLite，没有真的 postgres 连接，不发请求）
    static func selfTest(_ content: NSView, server: String, ws: String) async {
        let conn = Conn(["id": "selftest-pg", "workspace_id": JSON(ws), "name": "PostgreSQL 17", "driver": "postgres", "access": "manage", "env": "dev"])
        let info = sampleTable()
        func tab(_ section: String) -> DesignerTab {
            let t = WorkspaceTab(id: "selftest-pg-design-" + section, kind: "designer", title: "orders", server: server, workspace: ws, connectionId: conn.id, key: nil,
                                 params: ["database": "public", "table": "orders", "section": JSON(section)])
            return DesignerTab.preview(tab: t, conn: conn, info: info)
        }
        let size = NSSize(width: 1180, height: 520)
        await SelfTest.sheetSnapshot(tab("columns"), size: size, name: "25-pg-designer-columns", wait: 900)
        await SelfTest.sheetSnapshot(tab("options"), size: size, name: "25-pg-designer-options", wait: 900)
    }

    /// 构造的表结构：identity 列、带表达式默认值的列、唯一与普通索引、外键、表空间、自增起点、三种检查约束（普通、NOT VALID、继承来的）
    private static func sampleTable() -> JSON {
        func col(_ name: String, _ type: String, nullable: Bool = true, def: JSON = .null, expr: Bool = false, pk: Bool = false,
                 identity: String = "", comment: String = "", collation: String = "") -> JSON {
            ["name": JSON(name), "type": JSON(type), "nullable": JSON(nullable), "default": def, "default_is_expr": JSON(expr), "primary_key": JSON(pk),
             "auto_increment": JSON(!identity.isEmpty), "identity": JSON(identity), "comment": JSON(comment), "collation": JSON(collation)]
        }
        return [
            "name": "orders", "kind": "table", "comment": "订单主表", "tablespace": "fast_ssd", "auto_increment": 1205,
            "columns": [
                col("id", "bigint", nullable: false, pk: true, identity: "always", comment: "订单号"),
                col("order_no", "character varying(32)", nullable: false, comment: "对外单号"),
                col("customer_id", "bigint", nullable: false),
                col("status", "text", nullable: false, def: "pending", collation: "C"),
                col("total", "numeric(12,2)", nullable: false, def: "0"),
                col("tags", "text[]"),
                col("created_at", "timestamp with time zone", nullable: false, def: "now()", expr: true),
                col("note", "text"),
            ],
            "indexes": [
                ["name": "orders_pkey", "columns": ["id"], "unique": true, "primary": true],
                ["name": "orders_order_no_key", "columns": ["order_no"], "unique": true, "type": "UNIQUE"],
                ["name": "orders_customer_id_idx", "columns": ["customer_id"], "unique": false, "type": "BTREE"],
            ],
            "foreign_keys": [
                ["name": "orders_customer_id_fkey", "columns": ["customer_id"], "ref_table": "customers", "ref_columns": ["id"], "on_delete": "RESTRICT", "on_update": "NO ACTION"],
            ],
            "checks": [
                ["name": "orders_total_check", "expr": "total >= 0"],
                ["name": "orders_status_check", "expr": "status = ANY (ARRAY['pending', 'paid', 'shipped', 'cancelled'])", "not_valid": true],
                ["name": "base_created_check", "expr": "created_at IS NOT NULL", "inherited": true],
            ],
        ]
    }
}
