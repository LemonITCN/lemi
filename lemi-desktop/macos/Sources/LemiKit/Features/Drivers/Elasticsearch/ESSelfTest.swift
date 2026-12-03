import AppKit

// 自测：示例库是 SQLite，没有真的 Elasticsearch 连接，用构造的结构与文档离屏出图（页名 22-es-…），不发请求。

extension ESUI {
    /// 自测：结构页（概览、映射、追加字段、设置、别名、别名与数据流的概览、模板定义、深色映射）、新建索引、模板、动作表单、文档编辑器
    static func selfTest(_ content: NSView, server: String, ws: String) async {
        let conn = Conn(["id": "selftest-es", "name": "ES 8.17", "driver": "elasticsearch", "access": "manage", "env": "dev"])
        func tab(_ name: String, _ section: String) -> WorkspaceTab {
            WorkspaceTab(id: "selftest-es-" + section, kind: "structure", title: name, server: server, workspace: ws, connectionId: conn.id, key: nil,
                         params: ["database": "_", "name": JSON(name), "table": JSON(name), "section": JSON(section)])
        }
        let page = NSSize(width: 1180, height: 760)
        guard let index = fixture(ESFixtures.index), let alias = fixture(ESFixtures.alias), let stream = fixture(ESFixtures.stream),
              let template = fixture(ESFixtures.template), let doc = fixture(ESFixtures.doc) else { return }

        // 结构页
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("logs-2026.12", "fields"), fixture: (conn, index)), size: page, name: "22-es-overview", wait: 900)
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("logs-2026.12", "mapping"), fixture: (conn, index)), size: page, name: "22-es-mapping", wait: 900)
        let adding = ESStructureTab(tab: tab("logs-2026.12", "mapping"), fixture: (conn, index))
        adding.preset(addRows: [.init(path: "order.id", type: "keyword", params: ""), .init(path: "order.amount", type: "scaled_float", params: #"{"scaling_factor": 100}"#)])
        await SelfTest.sheetSnapshot(adding, size: page, name: "22-es-mapping-add", wait: 900)
        let editing = ESStructureTab(tab: tab("logs-2026.12", "settings"), fixture: (conn, index))
        editing.preset(edits: [("index.refresh_interval", "30s"), ("index.number_of_replicas", "2"), ("index.max_inner_result_window", "500")])
        await SelfTest.sheetSnapshot(editing, size: page, name: "22-es-settings", wait: 900)
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("logs-2026.12", "aliases"), fixture: (conn, index)), size: page, name: "22-es-aliases", wait: 700)
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("logs-current", "fields"), fixture: (conn, alias)), size: page, name: "22-es-alias-overview", wait: 700)
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("metrics-app", "fields"), fixture: (conn, stream)), size: page, name: "22-es-datastream", wait: 700)
        await SelfTest.sheetSnapshot(ESStructureTab(tab: tab("_index_template/logs", ""), fixture: (conn, template)), size: page, name: "22-es-template-def", wait: 1200)
        await darkSnapshot(ESStructureTab(tab: tab("logs-2026.12", "mapping"), fixture: (conn, index)), size: page, name: "22-es-mapping-dark")

        // 对话框
        await SelfTest.sheetSnapshot(ESCreateIndexSheet(server: server, conn: conn, known: ["logs-2026.11", "logs-2026.12", "metrics-app", "orders"]) {},
                                     size: ESCreateIndexSheet.size, name: "22-es-new-index", wait: 1000)
        await SelfTest.sheetSnapshot(ESTemplateSheet(server: server, conn: conn) {}, size: ESTemplateSheet.size, name: "22-es-new-template", wait: 1000)
        await SelfTest.sheetSnapshot(ESTemplateSheet(server: server, conn: conn, kind: "index_template", name: "logs", table: "_index_template/logs",
                                                     template: template["extra"]["template"]) {},
                                     size: ESTemplateSheet.size, name: "22-es-edit-template", wait: 1000)
        let reindex = reindexFields()
        await SelfTest.sheetSnapshot(ESActionSheet(title: tr("es.act.es_reindex", ["name": "logs-2026.12"]), fields: reindex) { _, _ in },
                                     size: ESActionSheet.size(reindex), name: "22-es-reindex", wait: 800)
        let key = JSONObject([("_id", "AZOq3x8BvYkX1mW2"), ("_index", "logs-2026.12"), ("_routing", "u-10293")])
        let sheet = ESDocSheet(server: server, conn: conn, db: "_", table: "logs-*", key: key, editable: true, preset: doc) {}
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: ESDocSheet.size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.contentViewController = sheet
        sheet.showStatements(["POST logs-2026.12/_update/AZOq3x8BvYkX1mW2?if_primary_term=<读取时>&if_seq_no=<读取时>&refresh=wait_for&routing=u-10293\n{\"doc\":{\"level\":\"error\",\"tags\":[\"payment\",\"retry\",\"alert\"]}}"])
        win.setContentSize(ESDocSheet.size)
        await SelfTest.settle(1200)
        if let v = win.contentView { _ = SelfTest.snapshot(v, "22-es-doc") }
        win.contentViewController = nil
        await SelfTest.sheetSnapshot(ESDocSheet(server: server, conn: conn, db: "_", table: "logs-*", key: key, editable: false, preset: doc) {},
                                     size: ESDocSheet.size, name: "22-es-doc-readonly", wait: 1000)
    }

    /// 解析构造的数据（写错时记一页失败，不让自测崩掉）
    private static func fixture(_ text: String) -> JSON? {
        do { return try JSON.parse(text) } catch {
            SelfTest.record("22-es-fixture", ok: false, error: errorText(error))
            return nil
        }
    }

    /// 深色外观的离屏取图：先给窗口设外观，转几圈运行循环（控件在外观变化后的下一轮才重画），再取图
    private static func darkSnapshot(_ vc: NSViewController, size: NSSize, name: String) async {
        let win = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled], backing: .buffered, defer: true)
        win.isReleasedWhenClosed = false
        win.appearance = NSAppearance(named: .darkAqua)
        win.contentViewController = vc
        win.setContentSize(size)
        await SelfTest.settle(1200)
        if let v = win.contentView { _ = SelfTest.snapshot(v, name, dark: true) }
        win.contentViewController = nil
    }
}

/// 自测用的构造数据（形状同 GET /connections/{cid}/databases/_/tables/{name} 与 /data/cell 的返回）
private enum ESFixtures {
    static let dynamic = #"""
    ["index.number_of_replicas", "index.auto_expand_replicas", "index.refresh_interval", "index.max_result_window", "index.max_inner_result_window",
     "index.max_rescore_window", "index.routing.allocation.*", "index.blocks.*", "index.search.slowlog.*", "index.indexing.slowlog.*", "index.lifecycle.*",
     "index.mapping.total_fields.limit", "index.translog.durability", "index.merge.*", "index.priority", "index.default_pipeline", "index.query.default_field"]
    """#

    static let mapping = #"""
    {"dynamic": "strict", "_source": {"excludes": ["debug.*"]},
     "properties": {
      "@timestamp": {"type": "date", "format": "strict_date_optional_time||epoch_millis"},
      "message": {"type": "text", "analyzer": "standard", "fields": {"keyword": {"type": "keyword", "ignore_above": 256}}},
      "level": {"type": "keyword"},
      "service": {"properties": {"name": {"type": "keyword"}, "version": {"type": "version"}, "env": {"type": "constant_keyword", "value": "prod"}}},
      "http": {"properties": {"method": {"type": "keyword"}, "status": {"type": "short"}, "latency_ms": {"type": "float"}, "path": {"type": "wildcard"}}},
      "user": {"type": "nested", "properties": {"id": {"type": "keyword"}, "email": {"type": "keyword", "index": false}}},
      "client_ip": {"type": "ip"},
      "geo": {"type": "geo_point"},
      "tags": {"type": "keyword"},
      "trace_id": {"type": "keyword", "doc_values": false}
     }}
    """#

    static let index = #"""
    {"kind": "index", "name": "logs-2026.12", "db": "_", "key": ["_id"],
     "mapping": \#(mapping),
     "settings": {"index": {"number_of_shards": "3", "number_of_replicas": "1", "refresh_interval": "5s", "uuid": "k3Jx0bQ8TgOq9w1vR7nYdA",
       "creation_date": "1795829400000", "provided_name": "logs-2026.12", "codec": "best_compression", "max_result_window": "20000",
       "version": {"created": "8170499"}, "routing": {"allocation": {"include": {"_tier_preference": "data_content"}}},
       "query": {"default_field": ["message", "service.name"]}, "blocks": {"read_only_allow_delete": "false"}}},
     "aliases": ["logs-current", "logs-errors"],
     "stats": {"count": 1284503, "size": 912345678, "storage_size": 456172839},
     "extra": {"health": "green", "status": "open", "uuid": "k3Jx0bQ8TgOq9w1vR7nYdA", "primaries": "3", "replicas": "1", "creation_date": "1795829400000",
       "docs_deleted": 1520, "dynamic_settings": \#(dynamic),
       "alias_defs": {"logs-current": {"is_write_index": true}, "logs-errors": {"filter": {"term": {"level": "error"}}, "index_routing": "1"}}}}
    """#

    static let alias = #"""
    {"kind": "alias", "name": "logs-current", "db": "_", "mapping": \#(mapping),
     "stats": {"count": 2401877, "size": 1712345678, "storage_size": 856172839},
     "extra": {"indices": [{"index": "logs-2026.11", "is_write_index": false},
                           {"index": "logs-2026.12", "is_write_index": true, "filter": {"term": {"service.env": "prod"}}, "index_routing": "1"}]}}
    """#

    static let stream = #"""
    {"kind": "datastream", "name": "metrics-app", "db": "_", "mapping": {"properties": {"@timestamp": {"type": "date"}, "host": {"properties": {"name": {"type": "keyword"}}},
       "cpu": {"properties": {"pct": {"type": "scaled_float", "scaling_factor": 1000}}}}},
     "stats": {"count": 48200311, "size": 9876543210, "storage_size": 4938271605},
     "extra": {"template": "metrics-app", "timestamp_field": "@timestamp", "generation": 7, "status": "green",
       "backing_indices": [".ds-metrics-app-2026.11.27-000001", ".ds-metrics-app-2026.11.28-000002", ".ds-metrics-app-2026.11.29-000003",
         ".ds-metrics-app-2026.11.30-000004", ".ds-metrics-app-2026.12.01-000005", ".ds-metrics-app-2026.12.02-000006", ".ds-metrics-app-2026.12.03-000007"]}}
    """#

    static let template = #"""
    {"kind": "template", "name": "_index_template/logs", "db": "_", "aliases": ["logs-read"],
     "extra": {"template_kind": "index_template", "name": "logs", "template": {
       "index_patterns": ["logs-*"], "priority": 200, "composed_of": ["logs-mappings", "logs-settings"],
       "template": {"settings": {"index.number_of_shards": 3, "index.refresh_interval": "5s"},
         "mappings": {"dynamic": "strict", "properties": {"@timestamp": {"type": "date"}, "message": {"type": "text"}, "level": {"type": "keyword"}}},
         "aliases": {"logs-read": {}}},
       "_meta": {"owner": "platform", "description": "应用日志"}}}}
    """#

    static let doc = #"""
    {"$json": {"@timestamp": "2026-12-03T08:15:02.481Z", "level": "warn", "message": "upstream timeout after 3000 ms",
      "service": {"name": "checkout", "version": "2.14.1", "env": "prod"},
      "http": {"method": "POST", "status": 504, "latency_ms": 3012.5, "path": "/api/orders"},
      "user": {"id": "u-10293"}, "client_ip": "10.20.3.41", "tags": ["payment", "retry"], "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"}}
    """#
}
